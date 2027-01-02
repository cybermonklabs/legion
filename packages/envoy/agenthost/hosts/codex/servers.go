package codex

import (
	"context"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsession"
)

// ServerOptions is what one Codex MCP connection needs.
type ServerOptions struct {
	Version      string
	Lookup       agentsession.Lookup
	DispatchTool *mcp.Tool
	Dispatch     func(thread string) mcp.ToolHandler
}

// Server is the MCP server of one Codex connection.
type Server struct{ front *mcp.Server }

// NewServer makes the server of one Codex connection.
func NewServer(o ServerOptions) (*Server, error) {
	return &Server{front: mcp.NewServer(&mcp.Implementation{Name: "envoy", Version: o.Version}, nil)}, nil
}

// Run serves the connection on t until it ends.
func (s *Server) Run(ctx context.Context, t mcp.Transport) error { return s.front.Run(ctx, t) }

// ThreadSocket is the agent socket of one Codex thread.
func ThreadSocket(thread string, getenv func(string) string) (string, error) {
	return "", errors.New("not yet")
}
