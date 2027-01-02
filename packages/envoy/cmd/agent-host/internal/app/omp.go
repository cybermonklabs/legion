package app

import (
	"context"
	"errors"
	"log/slog"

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
	return omp.Session{}, errors.New("not implemented")
}
