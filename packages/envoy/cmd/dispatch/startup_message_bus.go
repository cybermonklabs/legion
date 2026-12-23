//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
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

	boot, env, envoyConfig := state.boot, state.env, state.envoyConfig
	var natsClient *bus.Client
	var presence *streamPresence
	if boot.NATSDisabled {
		slog.Info("dispatch: NATS publisher disabled")
	} else {
		var err error
		options := serverClient(bus.WithEnvironment(env.lookup), bus.WithName("dispatch"))
		if boot.StreamKeepPeriod > 0 {
			options = append(options, bus.WithKeepInterval(boot.StreamKeepPeriod))
		}
		natsClient, err = bus.Connect(envoyConfig.Envoy.NatsURLs, options...)
		if err != nil {
			slog.Error("dispatch: connect NATS", "error", err)
			state.exitBoot()
		}
		clk, logger := clock.Real(), slog.Default()
		streamState := checkStreamAtStart(state.ctx, natsClient, clk, logger)
		if streamState == streamMissing {
			natsClient.Close()
			state.exitBoot()
		}
		closeNATS = func() { closeNATSOnExit(clk, "publisher", natsClient.Close) }
		presence = newStreamPresence(streamState)
		go presence.follow(state.ctx, natsClient, clk, logger)
	}

	if _, err := startPprof(state.ctx, boot.PprofAddr); err != nil {
		slog.Error("dispatch: pprof", "error", err)
		state.exitBoot()
	}

	var agentStream agentstream.Source
	if natsClient == nil {
		if boot.TestHooksEnabled {
			agentStream = agentstream.NewMemory()
			slog.Info("dispatch: agent conversation relay served from the test hook")
		} else {
			slog.Info("dispatch: agent conversation relay off: it needs NATS")
		}
	} else {
		streamConn, err := bus.Dial("dispatch-agent-stream", envoyConfig.Envoy.NatsURLs, env.lookup, serverBus()...)
		if err != nil {
			slog.Error("dispatch: connect the agent conversation relay", "error", err)
			state.exitBoot()
		}
		closeStream = func() { closeNATSOnExit(clock.Real(), "agent-stream", streamConn.Close) }
		agentStream = agentstream.NewNATS(streamConn)
	}

	var servedReader api.ServedReader
	if natsClient != nil && boot.NativeRemovalStep {
		read := api.NewBusServedReader(func() (*envoybus.CatchupServedReader, error) {
			return envoybus.ConnectCatchupServed("dispatch-catchup-served", envoyConfig.Envoy.NatsURLs, env.lookup)
		})
		if err := read.Connect(); err != nil {
			slog.Error("dispatch: connect the read of catch-up's served key; the repair of a restore of the native removal step's turn-on record connects again at each read", "error", err)
		}
		servedReader = read
		closeAgentStream := closeStream
		// Closed beside the agent-stream connection, within that close's bound, so
		// shutdownExitReserve still covers every NATS close.
		closeStream = func() {
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				closeNATSOnExit(clock.Real(), "catchup-served", func() { _ = read.Close() })
			}()
			closeAgentStream()
			<-closed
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
	state.servedReader = servedReader
	returned = true
	return closeStream, closeNATS
}

func serverBus() []bus.DialOption {
	return []bus.DialOption{bus.WithConnectInBackground(), bus.WithSilentCutDetection()}
}

func serverClient(extra ...bus.ConnectOption) []bus.ConnectOption {
	for _, option := range serverBus() {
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
