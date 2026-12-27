//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

var outboxSendBuckets = func() []float64 {
	var bounds []float64
	for bound := 0.001; bound < 0.05; bound *= 1.25 {
		bounds = append(bounds, bound)
	}
	return append(bounds, 0.05, 0.075, 0.1, 0.25, 0.5, 1, 2.5, 5)
}()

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
	var replyPath *bus.ReplyPath
	var presence *streamPresence
	if boot.NATSDisabled {
		slog.Info("dispatch: NATS publisher disabled")
	} else {
		sends := state.met.NewHistogram("envoy_dispatch_outbox_send_seconds",
			"Seconds from each acknowledged send's hand-off to NATS to its answer, a fast batch's first message and its commit each one send", outboxSendBuckets)
		inbox, laneWindow := outboxReplies(boot.MachineID, boot.OutboxLaneWindow)
		state.outboxLaneWindow = laneWindow
		outboxDialed := make(chan outboxDial, 1)
		go func() {
			path, err := dialOutbox(envoyConfig.Envoy.NatsURLs, env.lookup, inbox, func(d time.Duration) { sends.Observe(d.Seconds()) })
			outboxDialed <- outboxDial{path, err}
		}()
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
		presence = newStreamPresence(streamState)
		go presence.follow(state.ctx, natsClient, clk, logger)
		outbox := <-outboxDialed
		if outbox.err != nil {
			slog.Error("dispatch: connect the outbox's reply path", "error", outbox.err)
			natsClient.Close()
			state.exitBoot()
		}
		replyPath = outbox.path
		closeNATS = func() {
			outboxClosed := make(chan struct{})
			go func() {
				defer close(outboxClosed)
				closeNATSOnExit(clk, "outbox", replyPath.Close)
			}()
			closeNATSOnExit(clk, "publisher", natsClient.Close)
			<-outboxClosed
		}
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
	state.replyPath = replyPath
	state.presence = presence
	state.agentStream = agentStream
	state.agentPublisher = agentPublisher
	returned = true
	return closeStream, closeNATS
}

type outboxDial struct {
	path *bus.ReplyPath
	err  error
}

// outboxReplies decides, from the machine id alone, the inbox the stream's answers to the outbox's
// sends come under and how many of a lane's publishes go in one fast batch. With no machine id there
// is no inbox that only Dispatch's grant admits: the answers come under _INBOX., where a session can
// publish, so each publish goes alone, whatever DISPATCH_OUTBOX_LANE_WINDOW says, and the bus refuses
// a batch there (bus.DialReplyPath).
func outboxReplies(machineID string, laneWindow int) (inbox string, window int) {
	if machineID != "" {
		return natsgrant.DispatchOutboxInbox(machineID), laneWindow
	}
	slog.Warn("dispatch: " + machineIDSetting + " is unset, so the outbox takes NATS's answers under _INBOX. and sends one publish at a time, with no fast batch")
	return bus.SharedInbox(), 1
}

func dialOutbox(urls []string, lookup func(string) (string, bool), inbox string, observe func(time.Duration), extra ...bus.ConnectOption) (*bus.ReplyPath, error) {
	options := append(serverClient(bus.WithEnvironment(lookup), bus.WithName("dispatch-outbox")), extra...)
	return bus.DialReplyPath(urls, inbox, observe, options...)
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
