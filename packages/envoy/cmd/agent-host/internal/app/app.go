package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/agenthost/tmuxpane"
	"github.com/sjawhar/envoy/agenthost/transport"
	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/cmd/agent-host/internal/hook"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/internal/buildversion"
)

func Run(ctx context.Context, args []string, lookup agentsession.Lookup, streams Streams) int {
	settings := clikit.NewSettings(lookup)
	version := buildversion.String()
	program := newProgram(version, streams, commands{
		detectHost: func() agentsession.Harness {
			return agentsession.Detect(nil, agentsession.ProcessAncestry).Harness
		},
		serve: func(ctx context.Context, host agentsession.Harness) error {
			config, err := envoysettings.Load(settings.Lookup, "")
			if err != nil || !config.Enabled {
				return serveTools(ctx, "", version, settings.Lookup, streams)
			}
			inbound := transport.Config{Settings: config, Lookup: settings.Lookup, Build: version}
			if _, err := transport.Select(inbound, nil); errors.Is(err, transport.ErrInboundOff) {
				return serveTools(ctx, "", version, settings.Lookup, streams)
			} else if err != nil {
				return clikit.Failure(clikit.Problem{Code: "FAILED", Detail: err.Error(), Applied: clikit.AppliedNo})
			}
			return fmt.Errorf("%s host components are unavailable", host)
		},
		hook: func(ctx context.Context, args []string, host agentsession.Harness) error {
			return hook.Run(ctx, args, host, settings.Lookup, streams.In, streams.Out, streams.Err, tmuxpane.DisplayMessage)
		},
	})
	program.Settings = settings
	program.Build = buildversion.Current()
	return program.Run(ctx, args)
}
