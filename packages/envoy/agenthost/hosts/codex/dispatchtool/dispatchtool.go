// Package dispatchtool is Codex's MCP tool dispatch: it runs the Go dispatch binary that ships
// beside agent-host as the calling Codex thread, outside Codex's sandbox.
package dispatchtool

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Runner runs the dispatch tool for one Codex thread.
type Runner struct {
	Thread     string
	Binary     string
	Environ    []string
	ConfigFile string
	Home       string
	Transcript string
	Cwd        string
	Timeout    time.Duration
}

// Tool is the definition of the dispatch tool.
func Tool() *mcp.Tool { return nil }

// Handle runs one call of the dispatch tool.
func (r Runner) Handle(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return nil, nil
}

func refusal(args []string) string { return "" }

func latestTurnCwd(path string) string { return "" }

func timeoutOf(r Runner) time.Duration { return 0 }
