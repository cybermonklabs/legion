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
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/listenerwire"
)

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
	var presence *streamPresence
	if boot.NATSDisabled {
		slog.Info("dispatch: NATS publisher disabled")
	} else if runner.allows(jobNATSStreamPresence) {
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
			streamConn, err := bus.Dial("dispatch-agent-stream", envoyConfig.Envoy.NatsURLs, env.lookup, serverBus()...)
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
		client, err := connectRoleService(boot.RoleCaller, envoyConfig.Envoy.NatsURLs, env.lookup)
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
	return closeNATS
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
