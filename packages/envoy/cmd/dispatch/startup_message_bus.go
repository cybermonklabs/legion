package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/topology"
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	var presence *streamPresence
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	var deployed *dispatchTopology
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if boot.NATSDisabled {
		slog.Info("dispatch: NATS publisher disabled")
	} else {
		var err error
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		natsClient, err = bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(bus.WithEnvironment(env.lookup), bus.WithName("dispatch"))...)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		natsClient, err = bus.ConnectOwningStream(envoyConfig.Envoy.NatsURLs, serverClient(dispatchStreamOptions(boot, env)...)...)
=======
		natsClient, err = bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(dispatchClientOptions(env)...)...)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		presence = newStreamPresence(streamState)
		// Timer that stays while connected, also woken by connection changes.
		go presence.follow(state.ctx, natsClient, clk, logger)
	}

	// The profiler binds after the publisher's start check, so a missing stream refuses the
	// start before any port binds. It still binds before migrations and the rest of boot.
	if _, err := startPprof(state.ctx, boot.PprofAddr); err != nil {
		slog.Error("dispatch: pprof", "error", err)
		os.Exit(1)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
		deployed = state.readTopologyAtStart(natsClient)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	state.presence = presence
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	state.topology = deployed
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	state.agentStream = agentStream
	state.agentPublisher = agentPublisher
	returned = true
	return closeStream, closeNATS
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// dispatchStreamOptions are the options the Dispatch server's publisher connects with, the
// stream's other owner (bus.ConnectOwningStream): its name, the settings table's lookup for NATS's
// reach and nkey, the deployment's replica count and byte limit from boot, and the webhook
// redelivery bucket, the one bucket Dispatch opens at that count (webhookSweeper) and its NATS
// grant covers, which the client's keeper raises back to it when a concurrent start or an
// operator lowered it (bus.WithKeptBuckets). The keeper makes a pass every 30 s (bus's
// defaultKeepInterval); a pass whose raise of the bucket fails, refused or unanswered as
// redeliverWebhooks describes, logs the WARN `envoy nats keeper could not raise a bucket` with that
// error, and the next pass tries again. A server with no App key opens no such bucket, and the
// keeper skips one that does not exist. main and the tests that start Dispatch's stream both take
// them from here.
func dispatchStreamOptions(boot bootConfig, env settingValues) []bus.ConnectOption {
	return []bus.ConnectOption{
		bus.WithEnvironment(env.lookup),
		bus.WithName("dispatch"),
		bus.WithReplicas(boot.NATSReplicas),
		bus.WithStreamMaxBytes(boot.StreamMaxBytes),
		bus.WithKeptBuckets(bus.WebhookRedeliveryBucket),
	}
}

=======
// readTopologyAtStart reads the deployed topology and starts the reader that reads it again every
// dispatchTopologyInterval until the process's context ends (dispatchTopology.observe). The
// redelivery bucket is among the stores read where the sweep runs: with NATS, as here, and the
// GitHub App's private key (webhookSweeper).
//
// No serving program makes or changes a stream, so a bus that answers that ENVOY_NOTIFICATIONS
// does not exist ends the start, naming the stream: the start check every serving program runs
// (bus.StreamPresent, bus.ErrStreamMissing), here once the background connection is up. It first
// waits up to dispatchTopologyReadTimeout for that connection, and a bus that does not connect
// within it, or answers the read with anything but the stream's absence, leaves the start going:
// the topology read reports the stores it finds on /healthz.
func (state *startupState) readTopologyAtStart(natsClient *bus.Client) *dispatchTopology {
	ctx, clk := state.ctx, clock.Real()
	deployed := newDispatchTopology(dispatchTopologyStores(state.appCfg != nil && state.appCfg.PEM != ""))
	stores := clientStreamInfo{client: natsClient}
	awaitConnected(ctx, clk, natsClient, dispatchTopologyReadTimeout)
	if natsClient.Connected() {
		if err := bus.StreamPresent(natsClient, clk, dispatchTopologyReadTimeout); errors.Is(err, bus.ErrStreamMissing) {
			slog.Error("dispatch: the notification stream is missing, and no serving program makes it: the deployment's provisioning step does",
				"stream", topology.Stream, "error", err)
			natsClient.Close()
			os.Exit(1)
		}
	}
	go func() {
		deployed.read(ctx, stores, clk)
		deployed.observe(ctx, clk, stores)
	}()
	return deployed
}

// awaitConnected waits until client is connected, ctx ends or bound passes on clk.
func awaitConnected(ctx context.Context, clk clock.Clock, client *bus.Client, bound time.Duration) {
	waitCtx, cancel := clk.WithTimeout(ctx, bound)
	defer cancel()
	for {
		// Taken before the status read, so a connection made between the two still wakes the wait.
		changed := client.ConnectionChanged()
		if client.Connected() {
			return
		}
		select {
		case <-changed:
		case <-waitCtx.Done():
			return
		}
	}
}

// clientStreamInfo reads a store's stream on the publisher's JetStream context, taken afresh at
// each read since the client replaces it with each new connection. The topology read is the only
// caller (topology_health.go), and Envoy publishes no read of a store's configuration it could
// make instead.
type clientStreamInfo struct{ client *bus.Client }

func (s clientStreamInfo) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return s.client.JS().StreamInfo(stream, opts...)
}

// dispatchClientOptions are the options the Dispatch server's publisher connects with: its name
// and the settings table's lookup for NATS's reach and nkey. The client makes and changes no store:
// the provisioning step makes every stream and bucket. main and the tests that start Dispatch's
// publisher both take them from here.
func dispatchClientOptions(env settingValues) []bus.ConnectOption {
	return []bus.ConnectOption{
		bus.WithEnvironment(env.lookup),
		bus.WithName("dispatch"),
	}
}

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

// warnRetiredSettings writes one WARN at the server's start for each setting of the retired owning
// mode the environment still sets (bus.RetiredServingSettings), to any value - an empty one too,
// since an operator still sets it - naming it, saying why it changes nothing
// (bus.RetiredServingSettingReason) and asking for its removal from the deployment, as
// envoy-listener's line for the same settings does. resolveBootConfig has already refused an
// ENVOY_STREAMS_OPERATOR_MADE that asks for the owning mode (bus.CheckStreamsOperatorMade).
func warnRetiredSettings(env settingValues) {
	for _, name := range bus.RetiredServingSettings() {
		if value, set := env.lookup(name); set {
			slog.Warn("dispatch: "+name+" is set and ignored: "+bus.RetiredServingSettingReason+"; remove it from the deployment", "value", value)
		}
	}
}
