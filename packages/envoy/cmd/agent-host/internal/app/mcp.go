package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/slackpost"
)

func serveTools(ctx context.Context, socketPath, version string, lookup agentsession.Lookup, streams Streams) error {
	server, err := newToolServer(socketPath, version, lookup)
	if err != nil {
		return err
	}
	err = server.Run(ctx, &mcp.IOTransport{Reader: streams.In, Writer: streams.Out})
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func newToolServer(socketPath, version string, lookup agentsession.Lookup) (*mcp.Server, error) {
	toolLookup := func(key string) (string, bool) {
		switch key {
		case agentsession.SocketVar:
			return socketPath, socketPath != ""
		case agentsession.SocketKindVar:
			return "terminal", socketPath != ""
		default:
			return lookup(key)
		}
	}
	var slack slackpost.Environment
	slack.Lookup = toolLookup
	if executable, err := os.Executable(); err == nil {
		slack.Poster = slackpost.PosterCommand(filepath.Join(filepath.Dir(executable), "envoy"))
	}
	return envoytools.NewServer(envoytools.Options{
		Config: envoyops.Config{
			Lookup: toolLookup, Ancestry: agentsession.ProcessAncestry,
			UserAgent: "agent-host/" + strings.Fields(version)[0],
		},
		Slack: slack, Version: version,
	})
}
