package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// stoppingLog is a log whose commit notices the test stops.
type stoppingLog struct {
	Log
	notices chan sessionlog.Notice
}

func (l *stoppingLog) Follow(context.Context) (<-chan sessionlog.Notice, error) {
	return l.notices, nil
}

// A gateway whose commit notices stop while it serves ends its serving with ErrNoticesStopped, on
// stdio and on a listener, rather than serving streams that no longer move. Control: a gateway that
// only logs the stop serves on until its context ends, and neither call returns.
func TestAGatewayWhoseNoticesStopEndsItsServing(t *testing.T) {
	t.Parallel()
	person := event.Person("notices@example.com")
	for _, tc := range []struct {
		name string
		// serve readies its endpoint and answers the call that serves it.
		serve func(t *testing.T, g *Gateway) func() error
	}{
		{"stdio", func(t *testing.T, g *Gateway) func() error {
			in, client := io.Pipe()
			t.Cleanup(func() { _ = client.Close() })
			return func() error { return g.ServeStdio(t.Context(), in, io.Discard) }
		}},
		{"listener", func(t *testing.T, g *Gateway) func() error {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			return func() error {
				return g.Serve(t.Context(), ln, []access.Caller{{Actor: person, Token: []byte("notices-token")}})
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := &stoppingLog{notices: make(chan sessionlog.Notice)}
			g, err := New(t.Context(), l, Options{StdioActor: person, Logger: slog.New(slog.DiscardHandler)})
			if err != nil {
				t.Fatal(err)
			}
			serve := tc.serve(t, g)
			served := make(chan error, 1)
			go func() { served <- serve() }()
			close(l.notices)
			select {
			case err := <-served:
				if !errors.Is(err, ErrNoticesStopped) {
					t.Fatalf("serving ended with %v, want ErrNoticesStopped", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the gateway still serves 10 s after its commit notices stopped")
			}
		})
	}
}
