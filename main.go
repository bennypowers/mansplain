package main

import (
	"context"
	"log"
	"os"
	"os/exec"
	"time"

	"bennypowers.dev/mansplain/mansplain"
	"github.com/mark3labs/mcp-go/server"
)

const commandTimeout = 30 * time.Second

func main() {
	s := mansplain.New(execRun)
	stdio := server.NewStdioServer(s.MCPServer())
	if err := stdio.Listen(context.Background(), os.Stdin, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func execRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output()
}
