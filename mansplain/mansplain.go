package mansplain

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const MaxLines = 4000

type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

type Server struct {
	run    Runner
	mcpSrv *server.MCPServer
}

func New(run Runner) *Server {
	s := &Server{run: run}
	s.mcpSrv = server.NewMCPServer(
		"mansplain",
		"0.1.0",
		server.WithToolCapabilities(true),
		server.WithResourceCapabilities(true, false),
	)
	s.mcpSrv.AddTool(ManLookupTool(), s.HandleManLookup)
	s.mcpSrv.AddTool(ManSearchTool(), s.HandleManSearch)
	s.mcpSrv.AddTool(TldrLookupTool(), s.HandleTldrLookup)
	s.mcpSrv.AddTool(InfoLookupTool(), s.HandleInfoLookup)
	s.mcpSrv.AddTool(EclassLookupTool(), s.HandleEclassLookup)
	s.mcpSrv.AddResourceTemplate(
		mcp.NewResourceTemplate(
			"man://{page}/{section_name}",
			"Man page section",
			mcp.WithTemplateMIMEType("text/plain"),
			mcp.WithTemplateDescription("A specific section of a man page"),
		),
		s.handleManResource,
	)
	return s
}

func (s *Server) MCPServer() *server.MCPServer {
	return s.mcpSrv
}

var sectionPattern = regexp.MustCompile(`^[0-9][a-z]*$`)

func ManLookupTool() mcp.Tool {
	return mcp.NewTool("man_lookup",
		mcp.WithDescription(
			"Look up a man page by name. For large pages, returns NAME + SYNOPSIS "+
				"and a table of available sections. Use the `sections` parameter to "+
				"request specific sections by name."),
		mcp.WithString("page", mcp.Description("Man page name"), mcp.Required()),
		mcp.WithString("section", mcp.Description("Man page section number (e.g. 1, 3, 3p, 5, 8, n)")),
		mcp.WithArray("sections",
			mcp.Description("Specific man page sections to include (e.g. OPTIONS, DESCRIPTION). "+
				"If omitted and the page is large, returns a table of contents instead."),
			mcp.Items(map[string]any{"type": "string"}),
		),
	)
}

func ManSearchTool() mcp.Tool {
	return mcp.NewTool("man_search",
		mcp.WithDescription("Search for man pages matching a query (via apropos)"),
		mcp.WithString("query", mcp.Description("Search query"), mcp.Required()),
	)
}

func TldrLookupTool() mcp.Tool {
	return mcp.NewTool("tldr_lookup",
		mcp.WithDescription("Get a concise tldr summary for a command (requires tldr to be installed)"),
		mcp.WithString("command", mcp.Description("Command name"), mcp.Required()),
	)
}

func InfoLookupTool() mcp.Tool {
	return mcp.NewTool("info_lookup",
		mcp.WithDescription("Look up a GNU info page by topic"),
		mcp.WithString("topic", mcp.Description("Info page topic"), mcp.Required()),
		mcp.WithString("node", mcp.Description("Specific info node to display")),
	)
}

func EclassLookupTool() mcp.Tool {
	return mcp.NewTool("eclass_lookup",
		mcp.WithDescription("Look up Gentoo eclass documentation. Returns the `# @TAG` doc comments from the eclass file."),
		mcp.WithString("eclass", mcp.Description("Eclass name (e.g. cargo, go-module, python-r1)"), mcp.Required()),
	)
}

func (s *Server) HandleManLookup(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	page, _ := args["page"].(string)
	if page == "" {
		return mcp.NewToolResultError("page is required"), nil
	}
	section, _ := args["section"].(string)

	cmdArgs := []string{"-P", "cat"}
	if section != "" {
		if !sectionPattern.MatchString(section) {
			return mcp.NewToolResultError("invalid section: " + section), nil
		}
		cmdArgs = append(cmdArgs, section)
	}
	cmdArgs = append(cmdArgs, page)

	out, err := s.run(ctx, "man", cmdArgs...)
	if err != nil {
		return mcp.NewToolResultError("man page not found: " + page), nil
	}

	text := StripANSI(string(out))
	sections := ParseSections(text)

	requestedSections := toStringSlice(args["sections"])

	if len(requestedSections) > 0 {
		return mcp.NewToolResultText(FilterSections(sections, requestedSections)), nil
	}

	lineCount := strings.Count(text, "\n")
	if lineCount > MaxLines {
		return mcp.NewToolResultText(BuildTOC(sections)), nil
	}

	return mcp.NewToolResultText(text), nil
}

func (s *Server) HandleManSearch(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	query, _ := args["query"].(string)
	if query == "" {
		return mcp.NewToolResultError("query is required"), nil
	}

	out, err := s.run(ctx, "apropos", query)
	if err != nil {
		text := string(out)
		if strings.Contains(text, "nothing appropriate") || strings.TrimSpace(text) == "" {
			return mcp.NewToolResultError(
				"no results for: " + query +
					"\n\nThe man-db index may not be built. " +
					"Ask the user to run: sudo mandb",
			), nil
		}
		return mcp.NewToolResultError("no results for: " + query), nil
	}

	return mcp.NewToolResultText(string(out)), nil
}

func (s *Server) HandleTldrLookup(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	command, _ := args["command"].(string)
	if command == "" {
		return mcp.NewToolResultError("command is required"), nil
	}

	out, err := s.run(ctx, "tldr", command)
	if err != nil {
		return mcp.NewToolResultError("tldr page not found for: " + command), nil
	}

	return mcp.NewToolResultText(StripANSI(string(out))), nil
}

func (s *Server) HandleInfoLookup(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	topic, _ := args["topic"].(string)
	if topic == "" {
		return mcp.NewToolResultError("topic is required"), nil
	}

	cmdArgs := []string{"--output=-"}
	node, _ := args["node"].(string)
	if node != "" {
		cmdArgs = append(cmdArgs, "--node="+node)
	}
	cmdArgs = append(cmdArgs, topic)

	out, err := s.run(ctx, "info", cmdArgs...)
	if err != nil {
		return mcp.NewToolResultError("info page not found for: " + topic), nil
	}

	return mcp.NewToolResultText(string(out)), nil
}

var eclassNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func (s *Server) HandleEclassLookup(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	name, _ := args["eclass"].(string)
	if name == "" {
		return mcp.NewToolResultError("eclass is required"), nil
	}
	if !eclassNamePattern.MatchString(name) {
		return mcp.NewToolResultError("invalid eclass name: " + name), nil
	}
	if !strings.HasSuffix(name, ".eclass") {
		name += ".eclass"
	}

	out, err := s.run(context.Background(), "cat", "/var/db/repos/gentoo/eclass/"+name)
	if err != nil {
		return mcp.NewToolResultError("eclass not found: " + name), nil
	}

	docs := extractEclassDocs(string(out))
	if docs == "" {
		return mcp.NewToolResultError("no documentation found in: " + name), nil
	}

	return mcp.NewToolResultText(docs), nil
}

func extractEclassDocs(source string) string {
	var b strings.Builder
	lines := strings.Split(source, "\n")
	inDoc := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# @") {
			inDoc = true
			b.WriteString(trimmed[2:])
			b.WriteByte('\n')
		} else if inDoc && strings.HasPrefix(trimmed, "#") {
			b.WriteString(strings.TrimPrefix(trimmed, "# "))
			b.WriteByte('\n')
		} else {
			if inDoc {
				b.WriteByte('\n')
			}
			inDoc = false
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func (s *Server) handleManResource(ctx context.Context, req mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
	uri := req.Params.URI
	// parse man://{page}/{section_name}
	trimmed := strings.TrimPrefix(uri, "man://")
	parts := strings.SplitN(trimmed, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil, fmt.Errorf("invalid URI: %s (expected man://page/SECTION_NAME)", uri)
	}
	page := parts[0]
	sectionName := strings.ToUpper(parts[1])

	out, err := s.run(ctx, "man", "-P", "cat", page)
	if err != nil {
		return nil, fmt.Errorf("man page not found: %s", page)
	}

	text := StripANSI(string(out))
	sections := ParseSections(text)

	for _, sec := range sections {
		if sec.Name == sectionName {
			return []mcp.ResourceContents{
				mcp.TextResourceContents{
					URI:      uri,
					MIMEType: "text/plain",
					Text:     sec.Name + "\n" + sec.Body,
				},
			}, nil
		}
	}

	return nil, fmt.Errorf("section %s not found in %s. Available: %s", sectionName, page, SectionNames(sections))
}

type Section struct {
	Name string
	Body string
}

func ParseSections(text string) []Section {
	lines := strings.Split(text, "\n")
	var sections []Section
	var current *Section

	for _, line := range lines {
		if IsSectionHeading(line) {
			if current != nil {
				current.Body = strings.TrimRight(current.Body, "\n")
				sections = append(sections, *current)
			}
			current = &Section{Name: strings.TrimSpace(line)}
			continue
		}
		if current != nil {
			current.Body += line + "\n"
		}
	}
	if current != nil {
		current.Body = strings.TrimRight(current.Body, "\n")
		sections = append(sections, *current)
	}
	return sections
}

var manPageIDPattern = regexp.MustCompile(`\w+\(\d\w*\)`)

func IsSectionHeading(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	if line[0] == ' ' || line[0] == '\t' {
		return false
	}
	if strings.ContainsFunc(trimmed, unicode.IsLower) {
		return false
	}
	if !strings.ContainsFunc(trimmed, unicode.IsUpper) {
		return false
	}
	if manPageIDPattern.MatchString(trimmed) {
		return false
	}
	return true
}

func BuildTOC(sections []Section) string {
	var b strings.Builder

	for _, s := range sections {
		if s.Name == "NAME" || s.Name == "SYNOPSIS" {
			fmt.Fprintf(&b, "%s\n%s\n\n", s.Name, s.Body)
		}
	}

	b.WriteString("This man page is large. Available sections:\n\n")
	for _, s := range sections {
		lines := strings.Count(s.Body, "\n") + 1
		fmt.Fprintf(&b, "  - %s (%d lines)\n", s.Name, lines)
	}
	b.WriteString("\nCall man_lookup again with the `sections` parameter to read specific sections.")
	return b.String()
}

func FilterSections(sections []Section, requested []string) string {
	want := make(map[string]bool, len(requested))
	for _, r := range requested {
		want[strings.ToUpper(strings.TrimSpace(r))] = true
	}

	var b strings.Builder
	for _, s := range sections {
		if want[s.Name] {
			fmt.Fprintf(&b, "%s\n%s\n\n", s.Name, s.Body)
		}
	}

	result := strings.TrimRight(b.String(), "\n")
	if result == "" {
		return "No matching sections found. Available: " + SectionNames(sections)
	}
	return result
}

func SectionNames(sections []Section) string {
	names := make([]string, len(sections))
	for i, s := range sections {
		names[i] = s.Name
	}
	return strings.Join(names, ", ")
}

func toStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	result := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			result = append(result, s)
		}
	}
	return result
}

func StripANSI(s string) string {
	result := make([]byte, 0, len(s))
	i := 0
	for i < len(s) {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 'A' || s[j] > 'Z') && (s[j] < 'a' || s[j] > 'z') {
				j++
			}
			if j < len(s) {
				j++
			}
			i = j
			continue
		}
		if s[i] == '\b' {
			if len(result) > 0 {
				result = result[:len(result)-1]
			}
			i++
			continue
		}
		result = append(result, s[i])
		i++
	}
	return string(result)
}
