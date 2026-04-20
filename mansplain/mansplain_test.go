package mansplain_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"bennypowers.dev/mansplain/mansplain"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/mcptest"
)

func fakeRunner(responses map[string]string) mansplain.Runner {
	return func(_ context.Context, name string, args ...string) ([]byte, error) {
		key := name + " " + strings.Join(args, " ")
		if out, ok := responses[key]; ok {
			return []byte(out), nil
		}
		return nil, fmt.Errorf("command not found: %s", key)
	}
}

func execRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

func setupServer(t *testing.T, run mansplain.Runner) *mcptest.Server {
	t.Helper()
	s := mansplain.New(run)
	ts := mcptest.NewUnstartedServer(t)
	ts.AddTool(mansplain.ManLookupTool(), s.HandleManLookup)
	ts.AddTool(mansplain.ManSearchTool(), s.HandleManSearch)
	ts.AddTool(mansplain.TldrLookupTool(), s.HandleTldrLookup)
	ts.AddTool(mansplain.InfoLookupTool(), s.HandleInfoLookup)
	ts.AddTool(mansplain.EclassLookupTool(), s.HandleEclassLookup)
	if err := ts.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ts.Close)
	return ts
}

func callTool(t *testing.T, ts *mcptest.Server, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := ts.Client().CallTool(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      name,
			Arguments: args,
		},
	})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	return result
}

func resultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatal("expected content, got none")
	}
	tc, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", result.Content[0])
	}
	return tc.Text
}

// man_lookup tests

func TestManLookup(t *testing.T) {
	run := fakeRunner(map[string]string{
		"man -P cat ls": "LS(1)\n\nNAME\n    ls - list directory contents\n",
	})
	ts := setupServer(t, run)

	t.Run("basic lookup", func(t *testing.T) {
		result := callTool(t, ts, "man_lookup", map[string]any{"page": "ls"})
		text := resultText(t, result)
		if !strings.Contains(text, "list directory contents") {
			t.Errorf("expected man page content, got: %s", text)
		}
		if result.IsError {
			t.Error("unexpected error result")
		}
	})

	t.Run("not found", func(t *testing.T) {
		result := callTool(t, ts, "man_lookup", map[string]any{"page": "nonexistent_xyz"})
		text := resultText(t, result)
		if !strings.Contains(text, "not found") {
			t.Errorf("expected not found error, got: %s", text)
		}
		if !result.IsError {
			t.Error("expected IsError=true")
		}
	})

	t.Run("missing page arg", func(t *testing.T) {
		result := callTool(t, ts, "man_lookup", map[string]any{})
		if !result.IsError {
			t.Error("expected IsError=true for missing page")
		}
	})
}

func TestManLookupInvalidSection(t *testing.T) {
	run := fakeRunner(map[string]string{
		"man -P cat ls":    "LS(1)\n\nNAME\n    ls\n",
		"man -P cat 3 ls":  "LS(3)\n\nNAME\n    ls\n",
		"man -P cat 3p ls": "LS(3p)\n\nNAME\n    ls\n",
	})
	ts := setupServer(t, run)

	tests := []struct {
		name    string
		section string
		wantErr bool
	}{
		{"valid numeric", "3", false},
		{"valid with suffix", "3p", false},
		{"flag injection", "--pager=evil", true},
		{"path traversal", "../etc/passwd", true},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := map[string]any{"page": "ls"}
			if tt.section != "" {
				args["section"] = tt.section
			}
			result := callTool(t, ts, "man_lookup", args)
			if tt.wantErr && !result.IsError {
				t.Error("expected IsError=true for invalid section")
			}
		})
	}
}

func TestManLookupWithSection(t *testing.T) {
	run := fakeRunner(map[string]string{
		"man -P cat 3 printf": "PRINTF(3)\n\nNAME\n    printf - formatted output\n",
	})
	ts := setupServer(t, run)

	result := callTool(t, ts, "man_lookup", map[string]any{"page": "printf", "section": "3"})
	text := resultText(t, result)
	if !strings.Contains(text, "PRINTF(3)") {
		t.Errorf("expected section 3 man page, got: %s", text)
	}
}

func TestManLookupStripsANSI(t *testing.T) {
	run := fakeRunner(map[string]string{
		"man -P cat ls": "\x1b[1mLS\x1b[0m(1)\n\nNAME\n    ls - list\n",
	})
	ts := setupServer(t, run)

	result := callTool(t, ts, "man_lookup", map[string]any{"page": "ls"})
	text := resultText(t, result)
	if strings.Contains(text, "\x1b") {
		t.Error("output still contains ANSI escape codes")
	}
	if strings.Contains(text, "\b") {
		t.Error("output still contains backspace characters")
	}
	if !strings.Contains(text, "NAME") {
		t.Errorf("expected cleaned text, got: %q", text)
	}
}

const bigManPage = `BIGPAGE(1)                  General Commands Manual                 BIGPAGE(1)

NAME
    bigpage - a very large man page

SYNOPSIS
    bigpage [OPTIONS]

DESCRIPTION
%s
OPTIONS
    -a  do something
    -b  do something else

SEE ALSO
    smallpage(1)
`

func TestManLookupLargePageReturnsTOC(t *testing.T) {
	filler := strings.Repeat("    This is a line of description.\n", 5000)
	page := fmt.Sprintf(bigManPage, filler)

	run := fakeRunner(map[string]string{
		"man -P cat bigpage": page,
	})
	ts := setupServer(t, run)

	result := callTool(t, ts, "man_lookup", map[string]any{"page": "bigpage"})
	text := resultText(t, result)

	if !strings.Contains(text, "NAME") {
		t.Error("TOC should include NAME section content")
	}
	if !strings.Contains(text, "SYNOPSIS") {
		t.Error("TOC should include SYNOPSIS section content")
	}
	if !strings.Contains(text, "DESCRIPTION") {
		t.Error("TOC should list DESCRIPTION as available section")
	}
	if !strings.Contains(text, "OPTIONS") {
		t.Error("TOC should list OPTIONS as available section")
	}
	if !strings.Contains(text, "`sections`") {
		t.Error("TOC should tell user to use sections parameter")
	}
	if strings.Contains(text, "This is a line of description") {
		t.Error("TOC should NOT include full DESCRIPTION body")
	}
}

func TestManLookupFilterSections(t *testing.T) {
	page := `MYPAGE(1)                   General Commands Manual                  MYPAGE(1)

NAME
    mypage - test page

SYNOPSIS
    mypage [OPTIONS]

DESCRIPTION
    This does stuff.

OPTIONS
    -v  verbose
    -q  quiet

SEE ALSO
    otherpage(1)
`
	run := fakeRunner(map[string]string{
		"man -P cat mypage": page,
	})
	ts := setupServer(t, run)

	result := callTool(t, ts, "man_lookup", map[string]any{
		"page":     "mypage",
		"sections": []any{"OPTIONS", "SEE ALSO"},
	})
	text := resultText(t, result)

	if !strings.Contains(text, "-v  verbose") {
		t.Error("should contain OPTIONS content")
	}
	if !strings.Contains(text, "otherpage") {
		t.Error("should contain SEE ALSO content")
	}
	if strings.Contains(text, "This does stuff") {
		t.Error("should NOT contain DESCRIPTION content")
	}
}

func TestManLookupFilterSectionsNotFound(t *testing.T) {
	page := "MYPAGE(1)\n\nNAME\n    mypage - test\n"
	run := fakeRunner(map[string]string{
		"man -P cat mypage": page,
	})
	ts := setupServer(t, run)

	result := callTool(t, ts, "man_lookup", map[string]any{
		"page":     "mypage",
		"sections": []any{"NONEXISTENT"},
	})
	text := resultText(t, result)
	if !strings.Contains(text, "No matching sections") {
		t.Errorf("expected no matching sections message, got: %s", text)
	}
}

// man_search tests

func TestManSearch(t *testing.T) {
	run := fakeRunner(map[string]string{
		"apropos firewall": "iptables (8)         - administration tool for IPv4 packet filtering\nnftables (8)         - nftables administration tool\n",
	})
	ts := setupServer(t, run)

	t.Run("basic search", func(t *testing.T) {
		result := callTool(t, ts, "man_search", map[string]any{"query": "firewall"})
		text := resultText(t, result)
		if !strings.Contains(text, "iptables") {
			t.Errorf("expected search results, got: %s", text)
		}
	})

	t.Run("no results", func(t *testing.T) {
		result := callTool(t, ts, "man_search", map[string]any{"query": "xyznotarealquery"})
		if !result.IsError {
			t.Error("expected IsError=true for no results")
		}
	})

	t.Run("missing query", func(t *testing.T) {
		result := callTool(t, ts, "man_search", map[string]any{})
		if !result.IsError {
			t.Error("expected IsError=true for missing query")
		}
	})
}

func TestManSearchNothingAppropriate(t *testing.T) {
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		return []byte("foo: nothing appropriate."), fmt.Errorf("exit status 1")
	}
	ts := setupServer(t, run)

	result := callTool(t, ts, "man_search", map[string]any{"query": "foo"})
	text := resultText(t, result)
	if !strings.Contains(text, "sudo mandb") {
		t.Errorf("expected mandb suggestion, got: %s", text)
	}
}

// tldr_lookup tests

func TestTldrLookup(t *testing.T) {
	run := fakeRunner(map[string]string{
		"tldr rsync": "rsync\n\nTransfer files.\n\n- Sync files:\n  rsync src dest\n",
	})
	ts := setupServer(t, run)

	t.Run("basic lookup", func(t *testing.T) {
		result := callTool(t, ts, "tldr_lookup", map[string]any{"command": "rsync"})
		text := resultText(t, result)
		if !strings.Contains(text, "Transfer files") {
			t.Errorf("expected tldr content, got: %s", text)
		}
	})

	t.Run("not found", func(t *testing.T) {
		result := callTool(t, ts, "tldr_lookup", map[string]any{"command": "notreal"})
		if !result.IsError {
			t.Error("expected IsError=true")
		}
	})

	t.Run("missing command", func(t *testing.T) {
		result := callTool(t, ts, "tldr_lookup", map[string]any{})
		if !result.IsError {
			t.Error("expected IsError=true for missing command")
		}
	})
}

// info_lookup tests

func TestInfoLookup(t *testing.T) {
	run := fakeRunner(map[string]string{
		"info --output=- coreutils": "GNU Coreutils\n*************\n\nThis manual documents version 9.10\n",
	})
	ts := setupServer(t, run)

	t.Run("basic lookup", func(t *testing.T) {
		result := callTool(t, ts, "info_lookup", map[string]any{"topic": "coreutils"})
		text := resultText(t, result)
		if !strings.Contains(text, "GNU Coreutils") {
			t.Errorf("expected info content, got: %s", text)
		}
		if result.IsError {
			t.Error("unexpected error result")
		}
	})

	t.Run("not found", func(t *testing.T) {
		result := callTool(t, ts, "info_lookup", map[string]any{"topic": "nonexistent_xyz"})
		if !result.IsError {
			t.Error("expected IsError=true")
		}
	})

	t.Run("missing topic", func(t *testing.T) {
		result := callTool(t, ts, "info_lookup", map[string]any{})
		if !result.IsError {
			t.Error("expected IsError=true for missing topic")
		}
	})
}

func TestInfoLookupWithNode(t *testing.T) {
	run := fakeRunner(map[string]string{
		"info --output=- --node=ls coreutils": "ls invocation\n*************\n\nList directory contents.\n",
	})
	ts := setupServer(t, run)

	result := callTool(t, ts, "info_lookup", map[string]any{"topic": "coreutils", "node": "ls"})
	text := resultText(t, result)
	if !strings.Contains(text, "List directory contents") {
		t.Errorf("expected node content, got: %s", text)
	}
}

// StripANSI tests

func TestStripANSI(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"plain text", "hello world", "hello world"},
		{"escape codes", "\x1b[1mBOLD\x1b[0m", "BOLD"},
		{"color codes", "\x1b[31mred\x1b[0m", "red"},
		{"backspace overstrike", "H\bHe\bel\bll\blo\bo", "Hello"},
		{"underline overstrike", "_\bH_\be_\bl_\bl_\bo", "Hello"},
		{"mixed", "\x1b[1mH\bHi\x1b[0m", "Hi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mansplain.StripANSI(tt.input)
			if got != tt.want {
				t.Errorf("StripANSI(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// Section parsing tests

func TestParseSections(t *testing.T) {
	text := "NAME\n    ls - list\n\nSYNOPSIS\n    ls [OPTION]\n\nDESCRIPTION\n    List info.\n"
	sections := mansplain.ParseSections(text)
	if len(sections) != 3 {
		t.Fatalf("expected 3 sections, got %d", len(sections))
	}
	if sections[0].Name != "NAME" {
		t.Errorf("expected NAME, got %s", sections[0].Name)
	}
	if sections[1].Name != "SYNOPSIS" {
		t.Errorf("expected SYNOPSIS, got %s", sections[1].Name)
	}
	if sections[2].Name != "DESCRIPTION" {
		t.Errorf("expected DESCRIPTION, got %s", sections[2].Name)
	}
}

func TestIsSectionHeading(t *testing.T) {
	tests := []struct {
		line string
		want bool
	}{
		{"NAME", true},
		{"SEE ALSO", true},
		{"ENVIRONMENT OPTIONS", true},
		{"    indented text", false},
		{"lowercase text", false},
		{"", false},
		{"EBUILDS, TBZ2S, SETS AND ATOMS", true},
		{"HIGH-LEVEL COMMANDS (PORCELAIN)", true},
		// header/footer lines with man page identifiers
		{"LS(1)                            User Commands                            LS(1)", false},
		{"MAKE.CONF(5)                        Portage                        MAKE.CONF(5)", false},
		{"GNU coreutils 9.10               February 2026                            LS(1)", false},
		{"OPENSSL(1ossl)                      OpenSSL                      OPENSSL(1ossl)", false},
		{"Portage 3.0.77                      Nov 2025                       MAKE.CONF(5)", false},
		{"GIT(1)                             Git Manual                            GIT(1)", false},
		// bare numeric/punctuation lines must not match
		{"2026", false},
		{"---", false},
		{"12345", false},
	}
	for _, tt := range tests {
		t.Run(tt.line, func(t *testing.T) {
			if got := mansplain.IsSectionHeading(tt.line); got != tt.want {
				t.Errorf("IsSectionHeading(%q) = %v, want %v", tt.line, got, tt.want)
			}
		})
	}
}

// eclass_lookup tests

const fakeEclass = `# Copyright 2025 Gentoo Authors
# Distributed under the terms of the GNU General Public License v2

# @ECLASS: test.eclass
# @MAINTAINER:
# test@gentoo.org
# @BLURB: A test eclass for unit testing
# @DESCRIPTION:
# This eclass provides test functionality.

# @ECLASS_VARIABLE: TEST_VAR
# @DEFAULT_UNSET
# @DESCRIPTION:
# A test variable.

# @FUNCTION: test_src_compile
# @DESCRIPTION:
# Compiles test sources.
test_src_compile() {
	echo "compiling"
}
`

func TestEclassLookup(t *testing.T) {
	run := fakeRunner(map[string]string{
		"cat /var/db/repos/gentoo/eclass/test.eclass": fakeEclass,
	})
	ts := setupServer(t, run)

	t.Run("basic lookup", func(t *testing.T) {
		result := callTool(t, ts, "eclass_lookup", map[string]any{"eclass": "test"})
		text := resultText(t, result)
		if !strings.Contains(text, "@BLURB") {
			t.Errorf("expected eclass docs, got: %.200s", text)
		}
		if !strings.Contains(text, "@FUNCTION: test_src_compile") {
			t.Errorf("expected function doc, got: %.200s", text)
		}
		if result.IsError {
			t.Error("unexpected error")
		}
	})

	t.Run("with .eclass suffix", func(t *testing.T) {
		result := callTool(t, ts, "eclass_lookup", map[string]any{"eclass": "test.eclass"})
		text := resultText(t, result)
		if !strings.Contains(text, "@BLURB") {
			t.Errorf("expected eclass docs, got: %.200s", text)
		}
	})

	t.Run("not found", func(t *testing.T) {
		result := callTool(t, ts, "eclass_lookup", map[string]any{"eclass": "nonexistent"})
		if !result.IsError {
			t.Error("expected IsError=true")
		}
	})

	t.Run("missing arg", func(t *testing.T) {
		result := callTool(t, ts, "eclass_lookup", map[string]any{})
		if !result.IsError {
			t.Error("expected IsError=true for missing eclass")
		}
	})

	t.Run("invalid name", func(t *testing.T) {
		result := callTool(t, ts, "eclass_lookup", map[string]any{"eclass": "../etc/passwd"})
		if !result.IsError {
			t.Error("expected IsError=true for path traversal")
		}
	})
}

// Integration tests

func TestIntegrationManLookup(t *testing.T) {
	if _, err := exec.LookPath("man"); err != nil {
		t.Skip("man not available")
	}

	ts := setupServer(t, execRunner)

	result := callTool(t, ts, "man_lookup", map[string]any{"page": "ls"})
	text := resultText(t, result)
	if !strings.Contains(text, "ls") {
		t.Errorf("expected ls man page content, got: %.200s", text)
	}
	if strings.Contains(text, "\x1b") {
		t.Error("output contains ANSI escape codes")
	}
	if strings.Contains(text, "\b") {
		t.Error("output contains backspace characters")
	}
}

func TestIntegrationManSearch(t *testing.T) {
	if _, err := exec.LookPath("apropos"); err != nil {
		t.Skip("apropos not available")
	}
	if out, err := exec.Command("apropos", "ls").CombinedOutput(); err != nil {
		t.Skipf("apropos database not populated: %s", strings.TrimSpace(string(out)))
	}

	ts := setupServer(t, execRunner)

	result := callTool(t, ts, "man_search", map[string]any{"query": "ls"})
	text := resultText(t, result)
	if !strings.Contains(text, "ls") {
		t.Errorf("expected 'ls' in apropos results, got: %.200s", text)
	}
}

func TestIntegrationLargeManPage(t *testing.T) {
	if _, err := exec.LookPath("man"); err != nil {
		t.Skip("man not available")
	}

	ts := setupServer(t, execRunner)

	result := callTool(t, ts, "man_lookup", map[string]any{"page": "emerge"})
	text := resultText(t, result)
	if !strings.Contains(text, "NAME") {
		t.Error("expected NAME in output")
	}
}

func TestIntegrationSectionFilter(t *testing.T) {
	if _, err := exec.LookPath("man"); err != nil {
		t.Skip("man not available")
	}

	ts := setupServer(t, execRunner)

	result := callTool(t, ts, "man_lookup", map[string]any{
		"page":     "ls",
		"sections": []any{"DESCRIPTION"},
	})
	text := resultText(t, result)
	if !strings.Contains(text, "DESCRIPTION") {
		t.Errorf("expected DESCRIPTION section, got: %.200s", text)
	}
}

func TestIntegrationInfoLookup(t *testing.T) {
	if _, err := exec.LookPath("info"); err != nil {
		t.Skip("info not available")
	}

	ts := setupServer(t, execRunner)

	result := callTool(t, ts, "info_lookup", map[string]any{"topic": "coreutils"})
	text := resultText(t, result)
	if !strings.Contains(text, "GNU") {
		t.Errorf("expected GNU in info output, got: %.200s", text)
	}
}

func TestIntegrationEclassLookup(t *testing.T) {
	if _, err := os.Stat("/var/db/repos/gentoo/eclass/cargo.eclass"); err != nil {
		t.Skip("gentoo eclass repo not available")
	}

	ts := setupServer(t, execRunner)

	result := callTool(t, ts, "eclass_lookup", map[string]any{"eclass": "cargo"})
	text := resultText(t, result)
	if !strings.Contains(text, "@ECLASS: cargo.eclass") {
		t.Errorf("expected cargo eclass docs, got: %.200s", text)
	}
}
