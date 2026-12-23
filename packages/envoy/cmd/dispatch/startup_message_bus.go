//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"log/slog"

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
	// NATS clients connect in the background (serverBus), so a bus that is down or
	// refuses the credential at boot leaves the process serving everything that needs no bus.
	// Only a configuration error ends boot in the constructor: for example, an unusable seed
	// or proxy setting, or a server on another machine without ENVOY_ALLOW_REMOTE_NATS.
	// The publisher's bounded start check refuses only a definitive answer that the
	// notification stream does not exist.
	var natsClient *bus.Client
	var presence *streamPresence
	if boot.NATSDisabled {
		slog.Info("dispatch: NATS publisher disabled")
	} else {
		var err error
		options := dispatchPublisherOptions(boot, env)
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
		closeNATS = func() { closeNATSOnExit("publisher", natsClient.Close) }
		presence = newStreamPresence(streamState)
		// Timer that stays while connected, also woken by connection changes.
		go presence.follow(state.ctx, natsClient, clk, logger)
	}

	// The profiler binds after the publisher's start check, so a missing stream refuses the
	// start before any port binds. It still binds before migrations and the rest of boot.
	if _, err := startPprof(state.ctx, boot.PprofAddr); err != nil {
		slog.Error("dispatch: pprof", "error", err)
		state.exitBoot()
	}

	// The live agent conversation relay takes a connection of its own: a viewer's core
	// subscription must not be lost to the publisher client replacing a shared one, and this
	// connection never touches JetStream. With test hooks and no NATS it is an in-process
	// source the e2e harness publishes into instead.
	var agentStream agentstream.Source
	if natsClient == nil {
		if boot.TestHooksEnabled {
			agentStream = agentstream.NewMemory()
			slog.Info("dispatch: agent conversation relay served from the test hook")
		} else {
			slog.Info("dispatch: agent conversation relay off: it needs NATS")
		}
	} else {
		streamConn, err := bus.Dial("dispatch-agent-stream", envoyConfig.Envoy.NatsURLs, env.lookup, dispatchRelayOptions(boot)...)
		if err != nil {
			slog.Error("dispatch: connect the agent conversation relay", "error", err)
			state.exitBoot()
		}
		closeStream = func() { closeNATSOnExit("agent-stream", streamConn.Close) }
		agentStream = agentstream.NewNATS(streamConn)
	}

	// A person's targeted message to a session that neither the listener's registry nor its
	// known-session store holds is queued on that session's own subject, published through the
	// NATS client. With test hooks and no NATS it goes to an in-process recorder the e2e harness
	// reads (GET /api/v1/messages/_test/queued) instead, and with neither such a message settles
	// failed. Only a value that is there is put in the interface: a nil *bus.Client in it would
	// read as a publisher.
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

// serverBus is the options every NATS connection of the server is made with: it connects in the
// background (bus.WithConnectInBackground), so a bus that is down at boot or refuses the credential
// leaves the process serving and connects it once the bus answers, and it declares a connection
// whose packets stop coming back lost within seconds (bus.WithSilentCutDetection), so /healthz
// reports a cut bus within seconds of the cut.
func serverBus() []bus.DialOption {
	return []bus.DialOption{bus.WithConnectInBackground(), bus.WithSilentCutDetection()}
}

// serverClient is the options a NATS client of the server connects with: extra, then serverBus's.
func serverClient(extra ...bus.ConnectOption) []bus.ConnectOption {
	for _, option := range serverBus() {
		extra = append(extra, option)
	}
	return extra
}

// dispatchPublisherOptions are the options the server's publisher connects with: the settings
// table's lookup (for the remote-reach and SOCKS5 settings), the credential the boot read once,
// its name and serverBus's.
func dispatchPublisherOptions(boot bootConfig, env settingValues) []bus.ConnectOption {
	return serverClient(bus.WithEnvironment(env.lookup), bus.WithCredential(boot.NATSCredential), bus.WithName("dispatch"))
}

// dispatchRelayOptions are the options the agent conversation relay's bus.Dial connects with:
// serverBus's and the credential the boot read once.
func dispatchRelayOptions(boot bootConfig) []bus.DialOption {
	return append(serverBus(), bus.WithCredential(boot.NATSCredential))
}

// busGitHubRate is client's github_rate publish (bus.Client.PublishGithubRate) as a
// githubRateStore, the store of Dispatch's github_rate messages.
func busGitHubRate(client *bus.Client) githubRateStore {
	return func(ctx context.Context, envelope listenerwire.Envelope) (bool, error) {
		ack, err := client.PublishGithubRate(ctx, envelope)
		return ack.Duplicate, err
	}
}

// busGitHubRateReady is client's check that ClickHouse's durable reads the github_rate lane
// (bus.Client.ClickHouseDurableReads), which each pass of Dispatch's github_rate messages waits
// for (githubrateevents.Config.Ready).
func busGitHubRateReady(client *bus.Client) githubrateevents.Ready {
	return client.ClickHouseDurableReads
}
