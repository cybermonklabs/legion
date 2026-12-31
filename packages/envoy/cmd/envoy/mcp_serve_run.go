package main

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/spf13/cobra"
)

func runMCPServe(cmd *cobra.Command, _ []string) error {
	slack, err := slackEnvironment()
	if err != nil {
		return opsFailure(err)
	}
	server, err := envoytools.NewServer(envoytools.Options{
		Config:  opsConfig(cmd),
		Slack:   slack,
		Version: cmd.Root().Version,
	})
	if err != nil {
		return opsFailure(err)
	}
	transport := answeredTransport{&mcp.IOTransport{Reader: io.NopCloser(cmd.InOrStdin()), Writer: nopWriteCloser{cmd.OutOrStdout()}}}
	if err := server.Run(cmd.Context(), transport); err != nil && !errors.Is(err, io.EOF) {
		return clikit.Failure(clikit.Problem{Code: "TRANSPORT", Detail: "The MCP connection on stdin and stdout failed: " + err.Error() + "."})
	}
	return nil
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

type answeredTransport struct{ mcp.Transport }

func (t answeredTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &answeredConnection{Connection: conn, pending: map[any]bool{}, changed: make(chan struct{}), closed: make(chan struct{})}, nil
}

type answeredConnection struct {
	mcp.Connection
	mu      sync.Mutex
	pending map[any]bool
	changed chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func (c *answeredConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)
	if err != nil {
		c.waitAnswered(ctx)
		return nil, err
	}
	if req, ok := msg.(*jsonrpc.Request); ok && req.ID.IsValid() {
		c.mu.Lock()
		c.pending[req.ID.Raw()] = true
		c.mu.Unlock()
	}
	return msg, nil
}

func (c *answeredConnection) Write(ctx context.Context, msg jsonrpc.Message) error {
	err := c.Connection.Write(ctx, msg)
	if resp, ok := msg.(*jsonrpc.Response); ok {
		c.mu.Lock()
		delete(c.pending, resp.ID.Raw())
		close(c.changed)
		c.changed = make(chan struct{})
		c.mu.Unlock()
	}
	return err
}

func (c *answeredConnection) waitAnswered(ctx context.Context) {
	for {
		c.mu.Lock()
		waiting, changed := len(c.pending), c.changed
		c.mu.Unlock()
		if waiting == 0 {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		case <-c.closed:
			return
		}
	}
}

func (c *answeredConnection) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Connection.Close()
}
