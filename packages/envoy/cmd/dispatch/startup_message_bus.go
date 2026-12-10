package main

import (
	"context"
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
	// INFRA-555: every NATS client of the server connects in the background (serverBus), so a bus
	// that is down or refuses the credential at boot leaves the process serving everything that
	// does not need the bus, and connected once the bus answers; only a configuration error (an
	// unusable seed or proxy setting, a server that is not this machine's) ends the boot here.
	var natsClient *bus.Client
	var deployed *dispatchTopology
	if boot.NATSDisabled {
		slog.Info("dispatch: NATS publisher disabled")
	} else {
		var err error
		natsClient, err = bus.ConnectOwningStream(envoyConfig.Envoy.NatsURLs, serverClient(dispatchStreamOptions(boot, env)...)...)
		if err != nil {
			slog.Error("dispatch: connect NATS", "error", err)
			os.Exit(1)
		}
		closeNATS = func() { closeNATSOnExit("publisher", natsClient.Close) }
		deployed = state.readTopologyAtStart(natsClient)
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
	state.topology = deployed
	state.agentStream = agentStream
	state.agentPublisher = agentPublisher
	returned = true
	return closeStream, closeNATS
}

// readTopologyAtStart reads the deployed topology once and starts the reader that reads it again
// every dispatchTopologyInterval until the process's context ends (dispatchTopology.observe).
// The redelivery bucket is among the stores read where the sweep runs: with NATS, as here, and
// the GitHub App's private key (webhookSweeper).
//
// Beside the NATS auth service (ENVOY_STREAMS_OPERATOR_MADE=1) this server makes no stream, so a
// bus that answers that ENVOY_NOTIFICATIONS does not exist ends the start, naming the stream; the
// read first waits up to dispatchTopologyReadTimeout for the background connection, and a bus that
// does not answer within it, or answers the read with anything but the stream's absence, leaves
// the start going. Otherwise the publisher makes the stream at its first connection
// (bus.ConnectOwningStream), in a hook this read can come before, so the start read only reports,
// and runs beside the boot rather than ahead of it.
func (state *startupState) readTopologyAtStart(natsClient *bus.Client) *dispatchTopology {
	ctx, clk := state.ctx, clock.Real()
	deployed := newDispatchTopology(dispatchTopologyStores(state.appCfg != nil && state.appCfg.PEM != ""))
	stores := clientStreamInfo{client: natsClient}
	// The client's constructor has already refused a value it cannot read, naming it.
	raw, _ := state.env.lookup(bus.StreamsOperatorMadeEnvVar)
	if operatorMade, _ := bus.ParseStreamsOperatorMade(raw); !operatorMade {
		go func() {
			deployed.read(ctx, stores, clk)
			deployed.observe(ctx, clk, stores)
		}()
		return deployed
	}
	awaitConnected(ctx, clk, natsClient, dispatchTopologyReadTimeout)
	if err := checkDispatchStartTopology(ctx, clk, stores, deployed); err != nil {
		slog.Error("dispatch: the notification stream is missing, and beside the NATS auth service (ENVOY_STREAMS_OPERATOR_MADE=1) this server makes no stream: the deployment's provisioning step makes it",
			"stream", topology.Stream, "error", err)
		natsClient.Close()
		os.Exit(1)
	}
	go deployed.observe(ctx, clk, stores)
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

// dispatchStreamOptions are the options the Dispatch server's publisher connects with, the
// stream's other owner (bus.ConnectOwningStream): its name, the settings table's lookup for NATS's
// reach and nkey, the deployment's replica count and byte limit from boot, and the webhook
// redelivery bucket, the one bucket Dispatch opens at that count (webhookSweeper) and its NATS
// grant covers, which the client's keeper raises back to it when a concurrent start or an
// operator lowered it (bus.WithKeptBuckets). A server with no App key opens no such bucket, and
// the keeper skips one that does not exist. main and the tests that start Dispatch's stream both
// take them from here.
func dispatchStreamOptions(boot bootConfig, env settingValues) []bus.ConnectOption {
	return []bus.ConnectOption{
		bus.WithEnvironment(env.lookup),
		bus.WithName("dispatch"),
		bus.WithReplicas(boot.NATSReplicas),
		bus.WithStreamMaxBytes(boot.StreamMaxBytes),
		bus.WithKeptBuckets(bus.WebhookRedeliveryBucket),
	}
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
