// Package omp serves the Oh My Pi engine protocol on one pipe. Every top-level session of one Oh My Pi
// process opens, rebinds and closes over it, receives its frames and commits them, and calls its Envoy
// tools through the MCP server of its own session.
package omp

import (
	"context"
	"errors"
	"io"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agenthost/abi"
)

// Spec is what Oh My Pi states about a session at its open and at each rebind.
type Spec struct {
	SessionID    string
	Dir          string
	Title        string
	SeenEventIDs []string
	Sources      []abi.Source
	Capabilities []string
}

// Session is a running session that Options.Open started.
type Session struct {
	SocketPath string
	Rebind     func(context.Context, Spec) error
	Done       <-chan struct{}
}

// Options are the host components that Serve calls.
type Options struct {
	Open  func(ctx context.Context, spec Spec, sink abi.Sink) (Session, error)
	Tools func(socketPath string) (*mcp.Server, error)
	Log   *slog.Logger
}

// Serve answers the engine protocol and MCP on in and out until in ends or ctx ends.
func Serve(ctx context.Context, in io.Reader, out io.Writer, options Options) error {
	return errors.New("not implemented")
}
