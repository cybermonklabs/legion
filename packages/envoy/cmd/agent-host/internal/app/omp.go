package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/hosts/omp"
	"github.com/sjawhar/envoy/agentsession"
)

type sessionParts func(ctx context.Context, host agentsession.Harness, registration abi.Registration, seenEventIDs []string, sink abi.Sink) (sessionConfig, sessionComponents, error)

func serveOhMyPi(ctx context.Context, streams Streams, version string, lookup agentsession.Lookup, parts sessionParts) error {
	log := slog.New(slog.NewTextHandler(streams.Err, nil))
	return omp.Serve(ctx, streams.In, streams.Out, omp.Options{
		Open: func(ctx context.Context, spec omp.Spec, sink abi.Sink) (omp.Session, error) {
			return openOhMyPiSession(ctx, spec, sink, parts, log)
		},
		Tools: func(socketPath string) (*mcp.Server, error) {
			return newToolServer(socketPath, version, lookup)
		},
		Log: log,
	})
}

func openOhMyPiSession(ctx context.Context, spec omp.Spec, sink abi.Sink, parts sessionParts, log *slog.Logger) (omp.Session, error) {
	config, components, err := parts(ctx, agentsession.OhMyPi, abi.Registration{
		SessionID: spec.SessionID, Dir: spec.Dir, Title: spec.Title, Capabilities: slices.Clone(spec.Capabilities),
	}, spec.SeenEventIDs, sink)
	if err != nil {
		return omp.Session{}, fmt.Errorf("build session %s: %w", spec.SessionID, err)
	}
	var mu sync.Mutex
	current := config.registration
	var registrar abi.Registrar
	socket := components.socket
	components.socket = func(ctx context.Context, path, sessionID string, r abi.Registrar, recent func(int) []abi.Message) error {
		mu.Lock()
		registrar = r
		mu.Unlock()
		return socket(ctx, path, sessionID, r, recent)
	}
	ready := make(chan string, 1)
	components.serve = func(ctx context.Context, socketPath string) error {
		ready <- socketPath
		<-ctx.Done()
		return ctx.Err()
	}
	done := make(chan struct{})
	ended := make(chan error, 1)
	go func() {
		defer close(done)
		ended <- runSession(ctx, config, components)
	}()
	select {
	case socketPath := <-ready:
		go func() {
			if err := <-ended; err != nil {
				log.Warn("an Oh My Pi session ended", "session", spec.SessionID, "error", err)
			}
		}()
		return omp.Session{SocketPath: socketPath, Done: done, Rebind: func(ctx context.Context, next omp.Spec) error {
			mu.Lock()
			current.Dir, current.Title, current.Capabilities = next.Dir, next.Title, slices.Clone(next.Capabilities)
			update, r := current, registrar
			mu.Unlock()
			_, err := r.Register(ctx, update)
			return err
		}}, nil
	case err := <-ended:
		if err == nil {
			err = errors.New("the session ended before its socket was up")
		}
		return omp.Session{}, fmt.Errorf("start session %s: %w", spec.SessionID, err)
	}
}
