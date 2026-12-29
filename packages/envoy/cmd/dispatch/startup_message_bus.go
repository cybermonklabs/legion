//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"log/slog"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/listenerwire"
)

func (state *startupState) connectMessageBus() (closeStream, closeNATS func()) {
	closeStream = func() {}
	closeNATS = func() {}
	returned := false
	defer func() {
		if !returned {
			defer closeNATS()
			defer closeStream()
		}
	}()

	boot, env, envoyConfig, runner := state.boot, state.env, state.envoyConfig, &state.runner
	var natsClient *bus.Client
	var presence *streamPresence
	if boot.NATSDisabled {
		slog.Info("dispatch: NATS publisher disabled")
	} else if runner.allows(jobNATSStreamPresence) {
		var err error
		options := boot.serverClient(bus.WithEnvironment(env.lookup), bus.WithName("dispatch"))
		if boot.StreamKeepPeriod > 0 {
			options = append(options, bus.WithKeepInterval(boot.StreamKeepPeriod))
		}
		natsClient, err = bus.Connect(envoyConfig.Envoy.NatsURLs, options...)
		if err != nil {
			slog.Error("dispatch: connect NATS", "error", err)
			state.exitBoot()
		}
		clk, logger := clock.Real(), slog.Default()
		streamState, notFound := checkStreamAtStart(state.ctx, natsClient, clk, logger)
		if streamState == streamMissing {
			slog.Error("dispatch: refusing the start", "stream", bus.Stream, "error", bus.MissingStore(bus.Stream, natsClient.StreamsOperatorMade(), false, notFound))
			state.cancel()
			natsClient.Close()
			state.exitBoot()
		}
		closeNATS = func() { closeNATSOnExit(clk, "publisher", natsClient.Close) }
		presence = newStreamPresence(streamState, bus.MissingStore(bus.Stream, natsClient.StreamsOperatorMade(), false, natsgo.ErrStreamNotFound))
		runner.startJob(jobNATSStreamPresence, func() { presence.follow(state.ctx, natsClient, clk, logger) })
	}

	if runner.allows(jobPprof) && boot.PprofAddr != "" {
		if _, err := startPprof(state.ctx, boot.PprofAddr); err != nil {
			slog.Error("dispatch: pprof", "error", err)
			state.exitBoot()
		}
		runner.recordJob(jobPprof)
	}

	var agentStream agentstream.Source
	if boot.Roles.Has(dispatchroles.API) {
		if natsClient == nil {
			if boot.TestHooksEnabled {
				agentStream = agentstream.NewMemory()
				slog.Info("dispatch: agent conversation relay served from the test hook")
			} else {
				slog.Info("dispatch: agent conversation relay off: it needs NATS")
			}
		} else {
			streamConn, err := bus.Dial("dispatch-agent-stream", envoyConfig.Envoy.NatsURLs, env.lookup, boot.serverBus()...)
			if err != nil {
				slog.Error("dispatch: connect the agent conversation relay", "error", err)
				state.exitBoot()
			}
			closeStream = func() { closeNATSOnExit(clock.Real(), "agent-stream", streamConn.Close) }
			agentStream = agentstream.NewNATS(streamConn)
		}
	}

	var agentPublisher api.AgentPublisher
	switch {
	case natsClient != nil:
		agentPublisher = natsClient
	case boot.TestHooksEnabled:
		agentPublisher = api.NewAgentPublishRecorder()
		slog.Info("dispatch: targeted messages for a session no store holds go to the test hook's recorder")
	default:
		slog.Info("dispatch: a targeted message to a session no store holds fails: queueing it needs NATS")
	}
	state.natsClient = natsClient
	state.presence = presence
	state.agentStream = agentStream
	state.agentPublisher = agentPublisher
	returned = true
	return closeStream, closeNATS
}

// natsConnectTimeout bounds each dial and handshake of a deployment's NATS connections.
const natsConnectTimeout = bus.ConnectTimeout

// serverBus is the options of each NATS connection the server makes. A test process's
// DISPATCH_TEST_NATS_CONNECT_TIMEOUT bounds each dial and handshake in place of natsConnectTimeout.
func (boot bootConfig) serverBus() []bus.DialOption {
	return []bus.DialOption{bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithConnectTimeout(boot.NATSConnectTimeout)}
}

func (boot bootConfig) serverClient(extra ...bus.ConnectOption) []bus.ConnectOption {
	for _, option := range boot.serverBus() {
		extra = append(extra, option)
	}
	return extra
}

func busGitHubRate(client *bus.Client) githubRateStore {
	return func(ctx context.Context, envelope listenerwire.Envelope) (bool, error) {
		ack, err := client.PublishGithubRate(ctx, envelope)
		return ack.Duplicate, err
	}
}

func busGitHubRateReady(client *bus.Client) githubrateevents.Ready {
	return client.ClickHouseDurableReads
}
