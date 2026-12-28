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
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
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

	boot, env, envoyConfig, runner := state.boot, state.env, state.envoyConfig, &state.runner
	var natsClient *bus.Client
	var replyPath *bus.ReplyPath
	var presence *streamPresence
	if boot.NATSDisabled {
		slog.Info("dispatch: NATS publisher disabled")
	} else if runner.allows(jobNATSStreamPresence) {
		options, err := dispatchPublisherOptions(boot, env)
		if err != nil {
			slog.Error("dispatch: connect NATS", "error", err)
			state.exitBoot()
		}
		var outboxDialed <-chan outboxDial
		if runner.allows(jobOutboxPublisher) {
			outboxDialed = state.startOutboxDial()
		}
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
		runner.startJob(jobNATSStreamPresence, func() { presence.follow(state.ctx, natsClient, clk, logger) })
		if outboxDialed != nil {
			outbox := <-outboxDialed
			if outbox.err != nil {
				slog.Error("dispatch: connect the outbox's reply path", "error", outbox.err)
				natsClient.Close()
				state.exitBoot()
			}
			replyPath = outbox.path
			closePublisher := closeNATS
			closeNATS = func() {
				outboxClosed := make(chan struct{})
				go func() {
					defer close(outboxClosed)
					closeNATSOnExit(clk, "outbox", replyPath.Close)
				}()
				closePublisher()
				<-outboxClosed
			}
		}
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
			options, err := dispatchRelayOptions(boot)
			if err != nil {
				slog.Error("dispatch: connect the agent conversation relay", "error", err)
				state.exitBoot()
			}
			streamConn, err := bus.Dial("dispatch-agent-stream", envoyConfig.Envoy.NatsURLs, env.lookup, options...)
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

func (state *startupState) startOutboxDial() <-chan outboxDial {
	sends := state.met.NewHistogram("envoy_dispatch_outbox_send_seconds",
		"Seconds from each acknowledged send's hand-off to NATS to its answer, a fast batch's first message and its commit each one send", outboxSendBuckets)
	inbox, laneWindow := outboxReplies(state.boot.MachineID, state.boot.OutboxLaneWindow)
	state.outboxLaneWindow = laneWindow
	dialed := make(chan outboxDial, 1)
	credential, err := busCredential(state.boot.NATSCredential)
	if err != nil {
		dialed <- outboxDial{err: err}
		return dialed
	}
	go func() {
		path, err := dialOutbox(state.envoyConfig.Envoy.NatsURLs, state.env.lookup, credential, inbox, func(d time.Duration) { sends.Observe(d.Seconds()) })
		dialed <- outboxDial{path, err}
	}()
	return dialed
}

func outboxReplies(machineID string, laneWindow int) (inbox string, window int) {
	if machineID != "" {
		return natsgrant.DispatchOutboxInbox(machineID), laneWindow
	}
	slog.Warn("dispatch: " + machineIDSetting + " is unset, so the outbox takes NATS's answers under _INBOX. and sends one publish at a time, with no fast batch")
	return bus.SharedInbox(), 1
}

func dialOutbox(urls []string, lookup func(string) (string, bool), credential bus.DialOption, inbox string, observe func(time.Duration), extra ...bus.ConnectOption) (*bus.ReplyPath, error) {
	options := append(serverClient(bus.WithEnvironment(lookup), credential, bus.WithName("dispatch-outbox")), extra...)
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

func dispatchPublisherOptions(boot bootConfig, env settingValues) ([]bus.ConnectOption, error) {
	credential, err := busCredential(boot.NATSCredential)
	if err != nil {
		return nil, err
	}
	return serverClient(bus.WithEnvironment(env.lookup), credential, bus.WithName("dispatch")), nil
}

func dispatchRelayOptions(boot bootConfig) ([]bus.DialOption, error) {
	credential, err := busCredential(boot.NATSCredential)
	if err != nil {
		return nil, err
	}
	return append(serverBus(), credential), nil
}

func busCredential(c natscred.Credential) (bus.DialOption, error) {
	option, keeper, err := c.Option()
	if err != nil {
		return nil, err
	}
	return bus.WithCredential(option, keeper), nil
}

func subcommandBusCredential(env settingValues) (bus.DialOption, error) {
	credential, err := resolveNATSCredential(env)
	if err != nil {
		return nil, err
	}
	return busCredential(credential)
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
