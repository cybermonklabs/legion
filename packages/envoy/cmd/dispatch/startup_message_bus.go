//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"log/slog"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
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

func (state *startupState) connectMessageBus() (closeNATS func()) {
	var clients []natsExitClient
	closeNATS = func() { closeNATSOnExit(clock.Real(), clients...) }
	returned := false
	defer func() {
		if !returned {
			closeNATS()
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
		streamState, notFound := checkStreamAtStart(state.ctx, natsClient, clk, logger)
		if streamState == streamMissing {
			slog.Error("dispatch: refusing the start", "stream", bus.Stream, "error", bus.MissingStore(bus.Stream, natsClient.StreamsOperatorMade(), false, notFound))
			state.cancel()
			natsClient.Close()
			state.exitBoot()
		}
		clients = append(clients, natsExitClient{"publisher", natsClient.Close})
		presence = newStreamPresence(streamState, bus.MissingStore(bus.Stream, natsClient.StreamsOperatorMade(), false, natsgo.ErrStreamNotFound))
		runner.startJob(jobNATSStreamPresence, func() { presence.follow(state.ctx, natsClient, clk, logger) })
		if outboxDialed != nil {
			outbox := <-outboxDialed
			if outbox.err != nil {
				slog.Error("dispatch: connect the outbox's reply path", "error", outbox.err)
				natsClient.Close()
				state.exitBoot()
			}
			replyPath = outbox.path
			clients = append(clients, natsExitClient{"outbox", replyPath.Close})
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
			agentStream = testHookAgentStream()
			if agentStream == nil {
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
			clients = append(clients, natsExitClient{"agent-stream", streamConn.Close})
			agentStream = agentstream.NewNATS(streamConn)
		}
	}

	if boot.RoleDelivery == roleDeliveryListener && !boot.NATSDisabled && runner.allows(jobNATSAccess) {
		state.checkWhoServesRoles()
	}
	if boot.RoleDelivery == roleDeliveryService && runner.allows(jobNATSAccess) {
		client, err := connectRoleService(boot.RoleCaller, envoyConfig.Envoy.NatsURLs, env.lookup, boot.NATSCredential)
		if err != nil {
			slog.Error("dispatch: connect the role service", "error", err)
			state.exitBoot()
		}
		clients = append(clients, natsExitClient{"role-service", client.Close})
		clk, logger := clock.Real(), slog.Default()
		access := natsAccesses{{name: roleServiceReplies, right: client}}
		access.awaitStart(state.ctx, clk)
		runner.startJob(jobNATSAccess, func() { access.follow(state.ctx, clk, logger) })
		state.natsAccess = access
		state.roleHolders = dispatchenvoy.NewRoleReader(boot.RoleCaller, client, clk, logger)
		if runner.allows(jobOutboxPublisher) {
			state.roleSender = dispatchenvoy.NewRoleSender(boot.RoleCaller, client, clk, logger)
		}
	}

	var agentPublisher core.AgentPublisher
	if natsClient != nil {
		agentPublisher = natsClient
	} else {
		agentPublisher = testHookAgentPublisher()
	}
	if agentPublisher == nil {
		slog.Info("dispatch: a targeted message to a session no store holds fails: queueing it needs NATS")
	}
	state.natsClient = natsClient
	state.replyPath = replyPath
	state.presence = presence
	state.agentStream = agentStream
	state.agentPublisher = agentPublisher
	returned = true
	return closeNATS
}

type outboxDial struct {
	path *bus.ReplyPath
	err  error
}

func (state *startupState) startOutboxDial() <-chan outboxDial {
	sends := state.met.NewHistogram("envoy_dispatch_outbox_publish_round_trip_seconds",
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
		path, err := dialOutbox(state.envoyConfig.Envoy.NatsURLs, state.env.lookup, inbox, func(d time.Duration) { sends.Observe(d.Seconds()) }, credential)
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
	return bus.WithProcessCredential(c)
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
