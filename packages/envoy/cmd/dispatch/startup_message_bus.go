package main

import (
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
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
		natsClient, err = bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(bus.WithEnvironment(env.lookup), bus.WithName("dispatch"))...)
		if err != nil {
			slog.Error("dispatch: connect NATS", "error", err)
			os.Exit(1)
		}
		clk, logger := clock.Real(), slog.Default()
		streamState := checkStreamAtStart(state.ctx, natsClient, clk, logger)
		if streamState == streamMissing {
			natsClient.Close()
			os.Exit(1)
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
		os.Exit(1)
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
		streamConn, err := bus.Dial("dispatch-agent-stream", envoyConfig.Envoy.NatsURLs, env.lookup, serverBus()...)
		if err != nil {
			slog.Error("dispatch: connect the agent conversation relay", "error", err)
			os.Exit(1)
		}
		closeStream = func() { closeNATSOnExit("agent-stream", streamConn.Close) }
		agentStream = agentstream.NewNATS(streamConn)
	}

	// The latch's repair of a restore reads catch-up's served key over a connection of its own,
	// which envoybus.ConnectCatchupServed makes in the foreground, so only a process whose setting
	// is on, the only one that repairs, opens it. A connect that fails, as against a bus that does
	// not answer at boot, leaves the process serving with no connection: each later read connects
	// again within its own bound (api.BusServedReader), and reports read_failed until one does. The
	// connection closes beside the agent-stream connection, within that close's bound
	// (closeNATSOnExit), so shutdown's exit reserve still holds.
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
		closeStream = func() {
			closed := make(chan struct{})
			// Per-process shutdown worker.
			go func() {
				defer close(closed)
				closeNATSOnExit("catchup-served", func() { _ = read.Close() })
			}()
			closeAgentStream()
			<-closed
		}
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
	state.servedReader = servedReader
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
