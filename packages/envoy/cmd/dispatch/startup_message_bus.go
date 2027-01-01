package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const outboxDialFailedMessage = "dispatch: connect the outbox's reply path"

var outboxSendBuckets = func() []float64 {
	var bounds []float64
	for bound := 0.001; bound < 0.05; bound *= 1.25 {
		bounds = append(bounds, bound)
	}
	return append(bounds, 0.05, 0.075, 0.1, 0.25, 0.5, 1, 2.5, 5)
}()

func (state *startupState) connectMessageBus() (closeStream, closeNATS func()) {
	var closes []func()
	closeStream = func() {}
	closeNATS = func() { closeTogether(closes...) }
	returned := false
	defer func() {
		if !returned {
			defer closeNATS()
			defer closeStream()
		}
	}()

	boot, runner := state.boot, &state.runner
	var natsClient *bus.Client
	var replyPath *bus.ReplyPath
	var presence *streamPresence
	if boot.NATSDisabled {
		slog.Info("dispatch: NATS publisher disabled")
	} else if runner.allows(jobNATSStreamPresence) {
		var outboxDialed <-chan outboxDial
		if runner.allows(jobOutboxPublisher) {
			outboxDialed = state.startOutboxDial()
		}
		var err error
		natsClient, err = state.connectNATS("dispatch", bus.WithKeepInterval(boot.StreamKeepPeriod), state.natsTries.First())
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
		exit := &publisherExit{clk: clk, client: natsClient}
		closes = append(closes, exit.close)
		state.publisherExit = exit
		presence = newStreamPresence(streamState, bus.MissingStore(bus.Stream, natsClient.StreamsOperatorMade(), false, natsgo.ErrStreamNotFound))
		runner.recordJob(jobNATSStreamPresence)
		state.followStreamPresence(natsClient, presence, clk, logger)
		if outboxDialed != nil {
			outbox := <-outboxDialed
			if outbox.err != nil {
				slog.Error(outboxDialFailedMessage, "error", outbox.err)
				natsClient.Close()
				state.exitBoot()
			}
			replyPath = outbox.path
			outboxExit := &clientExit{clk: clk, name: "outbox", client: replyPath}
			closes = append(closes, outboxExit.close)
			state.outboxExit = outboxExit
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
			relay, err := state.openAgentStream(natsClient)
			if err != nil {
				slog.Error("dispatch: connect the agent conversation relay", "error", err)
				state.exitBoot()
			}
			closeAgentStream := closeAgentStreamOnExit(clock.Real(), relay)
			closeStream = func() {
				relay.ArmExit(time.Now().Add(natsExitCloseBound))
				closeAgentStream()
			}
			agentStream = relay
			state.armAgentStream = relay.ArmExit
			state.closeAgentStream = closeAgentStream
		}
	}

	if boot.RoleDelivery == roleDeliveryService && runner.allows(jobOutboxPublisher) {
		client, err := connectRoleService(boot.RoleCaller, state.envoyConfig.Envoy.NatsURLs, state.env.lookup, boot.NATSCredential)
		if err != nil {
			slog.Error("dispatch: connect the role service", "error", err)
			state.exitBoot()
		}
		clk, logger := clock.Real(), slog.Default()
		exit := &clientExit{clk: clk, name: "role-service", client: client}
		closes = append(closes, exit.close)
		state.roleServiceExit = exit
		access := natsAccesses{{name: roleServiceReplies, right: client}}
		access.awaitStart(state.ctx, clk)
		runner.startJob(jobNATSAccess, func() { access.follow(state.ctx, clk, logger) })
		state.natsAccess = access
		state.roleSender = dispatchenvoy.NewRoleSender(boot.RoleCaller, client, clk, logger)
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
	return closeStream, closeNATS
}

func (state *startupState) followStreamPresence(publisher *bus.Client, presence *streamPresence, clk clock.Clock, log *slog.Logger) {
	ctx := state.ctx
	state.publisherProducers.Go(func() { presence.follow(ctx, publisher, clk, log) })
}

type publisherExit struct {
	once   sync.Once
	clk    clock.Clock
	client *bus.Client
}

func (p *publisherExit) close() {
	p.once.Do(func() { closeNATSOnExit(p.clk, natsExitClient{"publisher", p.client.Close}) })
}

func (p *publisherExit) closeCaptured() {
	p.once.Do(func() {
		p.client.EndEvents()
		closeCapturedOnExit(p.clk, "publisher", p.client.CaptureClose)
	})
}

func closeCapturedOnExit(clk clock.Clock, client string, capture func() (closeIt, release, joinTransport func())) {
	slog.Info("dispatch: capturing the NATS connection at exit", "client", client)
	closeIt, release, joinTransport := capture()
	for _, closed := range closeNATSOnExit(clk, natsExitClient{client, closeIt}) {
		release()
		<-closed
	}
	joinTransport()
}

type agentRelay interface {
	agentstream.Source
	ArmExit(by time.Time)
	CloseTransport()
	Close()
}

func closeAgentStreamOnExit(clk clock.Clock, source agentRelay) func() {
	return sync.OnceFunc(func() {
		closeNATSOnExit(clk, natsExitClient{"agent-stream", source.CloseTransport})
		source.Close()
	})
}

func (state *startupState) openAgentStream(publisher *bus.Client) (agentRelay, error) {
	conn, err := dialAgentStream("dispatch-agent-stream", state.envoyConfig.Envoy.NatsURLs, state.env.lookup, state.boot.NATSCredential, state.natsTries.After(publisher))
	if err != nil {
		return nil, err
	}
	first := agentstream.NewNATS(conn)
	if len(state.boot.NativeNATSURLs) == 0 {
		return first, nil
	}
	native, err := dialAgentStream("dispatch-agent-stream-native", state.boot.NativeNATSURLs, state.env.lookup, state.boot.NATSCredential, state.natsTries.First())
	if err != nil {
		first.Close()
		return nil, fmt.Errorf("%s: %w", config.NativeNATSURLsVariable, err)
	}
	return agentstream.NewPair(clock.Real(), first, agentstream.NewNATS(native)), nil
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
	go func() {
		path, err := dialOutbox(state.envoyConfig.Envoy.NatsURLs, state.env.lookup, state.boot.NATSCredential, inbox, func(d time.Duration) { sends.Observe(d.Seconds()) }, state.natsTries.First())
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

func dialOutbox(urls []string, lookup func(string) (string, bool), credential natscred.Credential, inbox string, observe func(time.Duration), extra ...bus.ConnectOption) (*bus.ReplyPath, error) {
	options, err := serverClient("dispatch-outbox", lookup, credential, extra...)
	if err != nil {
		return nil, err
	}
	return bus.DialReplyPath(urls, inbox, observe, options...)
}

func dialAgentStream(name string, urls []string, lookup func(string) (string, bool), credential natscred.Credential, extra ...bus.DialOption) (*natsgo.Conn, error) {
	options, err := serverBus(credential)
	if err != nil {
		return nil, err
	}
	return bus.Dial(name, urls, lookup, append(options, extra...)...)
}

func (state *startupState) connectNATS(name string, extra ...bus.ConnectOption) (*bus.Client, error) {
	options, err := serverClient(name, state.env.lookup, state.boot.NATSCredential, extra...)
	if err != nil {
		return nil, err
	}
	return bus.Connect(state.envoyConfig.Envoy.NatsURLs, options...)
}

func serverBus(credential natscred.Credential) ([]bus.DialOption, error) {
	handed, err := bus.WithProcessCredential(credential)
	if err != nil {
		return nil, err
	}
	return []bus.DialOption{handed, bus.WithConnectInBackground(), bus.WithSilentCutDetection()}, nil
}

func serverClient(name string, lookup func(string) (string, bool), credential natscred.Credential, extra ...bus.ConnectOption) ([]bus.ConnectOption, error) {
	shared, err := serverBus(credential)
	if err != nil {
		return nil, err
	}
	options := []bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(lookup)}
	for _, option := range shared {
		options = append(options, option)
	}
	return append(options, extra...), nil
}

func subcommandBusCredential(env settingValues) (bus.DialOption, error) {
	credential, _, err := resolveNATSCredential(env)
	if err != nil {
		return nil, err
	}
	return bus.WithProcessCredential(credential)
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
