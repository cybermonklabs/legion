package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/clock"
	dispatchroles "github.com/sjawhar/envoy/dispatchsettings/roles"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/acpview"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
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

func (state *startupState) connectMessageBus() (closeNATS func()) {
	var clients []natsExitClient
	closeNATS = func() { closeNATSOnExit(clock.Real(), clients...) }
	returned := false
	defer func() {
		if !returned {
			closeNATS()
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
		clients = append(clients, natsExitClient{"publisher", natsClient.Close})
		presence = newStreamPresence(streamState, bus.MissingStore(bus.Stream, natsClient.StreamsOperatorMade(), false, natsgo.ErrStreamNotFound))
		runner.startJob(jobNATSStreamPresence, func() { presence.follow(state.ctx, natsClient, clk, logger) })
		if outboxDialed != nil {
			outbox := <-outboxDialed
			if outbox.err != nil {
				slog.Error(outboxDialFailedMessage, "error", outbox.err)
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
			source, closeConnections, setsUp, err := state.openAgentStream(natsClient)
			if err != nil {
				slog.Error("dispatch: connect the agent conversation relay", "error", err)
				state.exitBoot()
			}
			clients = append(clients, natsExitClient{"agent-stream", closeConnections})
			views, closeViews, err := agentViews(boot, state.envoyConfig.Envoy.NatsURLs, setsUp, state.env, cmp.Or(state.natsLog, slog.Default()))
			if err != nil {
				slog.Error("dispatch: connect the views of agents", "error", err)
				state.exitBoot()
			}
			clients = append(clients, natsExitClient{"agent-views", closeViews})
			agentStream = source
			state.agentRelay = views
		}
	}

	clk, logger := clock.Real(), slog.Default()
	asksEnvoyOfSessions := boot.SessionDelivery == sessionDeliveryEnvoy && runner.allows(jobNATSAccess)
	if boot.RoleDelivery == roleDeliveryService && (runner.allows(jobOutboxPublisher) || asksEnvoyOfSessions) {
		client, err := connectRoleService(boot.RoleCaller, state.envoyConfig.Envoy.NatsURLs, state.env.lookup, boot.NATSCredential)
		if err != nil {
			slog.Error("dispatch: connect the role service", "error", err)
			state.exitBoot()
		}
		clients = append(clients, natsExitClient{"role-service", client.Close})
		state.natsAccess = append(state.natsAccess, natsAccess{name: roleServiceReplies, right: client})
		sender, holders := dispatchenvoy.NewRoleClients(boot.RoleCaller, client, clk, logger)
		if runner.allows(jobOutboxPublisher) {
			state.roleSender = sender
		}
		if asksEnvoyOfSessions {
			state.roleHolders = holders
		}
	}
	if asksEnvoyOfSessions {
		sessions, sends, err := connectSessions(boot.MachineID, state.envoyConfig.Envoy.NatsURLs, state.env.lookup, boot.NATSCredential, state.natsLogger())
		if err != nil {
			slog.Error("dispatch: connect Envoy's endpoints for sessions", "error", err)
			state.exitBoot()
		}
		clients = append(clients, natsExitClient{"sessions", sessions.Close}, natsExitClient{"session-sends", sends.Close})
		state.natsAccess = append(state.natsAccess,
			natsAccess{name: sessionEndpointReplies, right: sessions},
			natsAccess{name: sessionPresence, right: presenceRight{sessions}, check: sessions.CheckPresence})
		followers := dispatchenvoy.WithNativeFollowers(boot.NativeFollowers)
		state.envoyDirectory = func(client *dispatchenvoy.Client) dispatchenvoy.Directory {
			return dispatchenvoy.NewDirect(client, sessions, sends, state.roleHolders, followers)
		}
		state.holderSessions = dispatchenvoy.NewHolderSessions(sessions, clk, logger, followers)
		state.privateCopyRefusal = func(ctx context.Context, session, project string) (string, error) {
			return dispatchenvoy.PrivateCopyRefusal(ctx, sessions, session, project)
		}
	}
	if access := state.natsAccess; len(access) > 0 {
		access.awaitStart(state.ctx, clk)
		runner.startJob(jobNATSAccess, func() { access.follow(state.ctx, clk, logger) })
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

func (state *startupState) openAgentStream(publisher *bus.Client) (source agentstream.Source, closeConnections func(), up []func() bool, err error) {
	conn, err := dialAgentStream("dispatch-agent-stream", state.envoyConfig.Envoy.NatsURLs, state.env.lookup, state.boot.NATSCredential, state.natsLogger(), state.natsTries.After(publisher))
	if err != nil {
		return nil, nil, nil, err
	}
	first := agentstream.NewNATS(conn)
	if len(state.boot.NativeNATSURLs) == 0 {
		return first, conn.Close, nil, nil
	}
	native, err := dialAgentStream("dispatch-agent-stream-native", state.boot.NativeNATSURLs, state.env.lookup, state.boot.NATSCredential, state.natsTries.First())
	if err != nil {
		conn.Close()
		return nil, nil, nil, fmt.Errorf("%s: %w", config.NativeNATSURLsVariable, err)
	}
	pair := agentstream.NewPair(clock.Real(), first, agentstream.NewNATS(native))
	return pair, func() {
		var closing sync.WaitGroup
		closing.Go(conn.Close)
		closing.Go(native.Close)
		closing.Wait()
	}, []func() bool{func() bool { return pair.Up(0) }, func() bool { return pair.Up(1) }}, nil
}

type outboxDial struct {
	path *bus.ReplyPath
	err  error
}

func (state *startupState) startOutboxDial() <-chan outboxDial {
	state.outboxRoundTrips = outbox.NewRoundTrips(state.met, outboxSendBuckets)
	inbox, laneWindow := outboxReplies(state.boot.MachineID, state.boot.OutboxLaneWindow)
	state.outboxLaneWindow = laneWindow
	dialed := make(chan outboxDial, 1)
	go func() {
		path, err := dialOutbox(state.envoyConfig.Envoy.NatsURLs, state.env.lookup, state.boot.NATSCredential, inbox, state.outboxRoundTrips.Observe, state.natsLogger(), state.natsTries.First())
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

func dialOutbox(urls []string, lookup func(string) (string, bool), credential natscred.Credential, inbox string, observe func(bus.AcknowledgedSend), extra ...bus.ConnectOption) (*bus.ReplyPath, error) {
	options, err := serverClient("dispatch-outbox", lookup, credential, extra...)
	if err != nil {
		return nil, err
	}
	path, err := bus.DialReplyPath(urls, inbox, options...)
	if err != nil {
		return nil, err
	}
	path.ObserveSends(observe)
	return path, nil
}

func dialAgentStream(name string, urls []string, lookup func(string) (string, bool), credential natscred.Credential, extra ...bus.DialOption) (*natsgo.Conn, error) {
	options, err := serverBus(credential)
	if err != nil {
		return nil, err
	}
	return bus.Dial(name, urls, lookup, append(options, extra...)...)
}

func (state *startupState) connectNATS(name string, extra ...bus.ConnectOption) (*bus.Client, error) {
	options, err := serverClient(name, state.env.lookup, state.boot.NATSCredential, append([]bus.ConnectOption{state.natsLogger()}, extra...)...)
	if err != nil {
		return nil, err
	}
	// arch: sends id=dispatch-broker-nats-admission in="Dispatch server" to="Secrets broker" via="NATS (authorization callout)" crosses="Dispatch service credentials and the broker's access decision" direction="two-way" when="NATS_SERVICE_TOKEN_FILE or NATS_SERVICE_GOOGLE_AUDIENCE"
	return bus.Connect(state.envoyConfig.Envoy.NatsURLs, options...)
}

func agentViews(boot bootConfig, urls []string, up []func() bool, env settingValues, log *slog.Logger) (dial acpview.Dial, closeViews func(), err error) {
	first, err := dispatchViews("dispatch-views", boot, urls, env, log)
	if err != nil {
		return nil, nil, err
	}
	if len(boot.NativeNATSURLs) == 0 {
		return first.Dial, first.Close, nil
	}
	if len(up) != 2 {
		first.Close()
		return nil, nil, fmt.Errorf("the plugins' stream tells of %d sets of NATS servers, want 2", len(up))
	}
	native, err := dispatchViews("dispatch-views-native", boot, boot.NativeNATSURLs, env, log)
	if err != nil {
		first.Close()
		return nil, nil, fmt.Errorf("%s: %w", config.NativeNATSURLsVariable, err)
	}
	return acpview.OnEachSet(acpview.WhileUp(up[0], first.Dial), acpview.WhileUp(up[1], native.Dial)), func() {
		var closing sync.WaitGroup
		closing.Go(first.Close)
		closing.Go(native.Close)
		closing.Wait()
	}, nil
}

func dispatchViews(name string, boot bootConfig, urls []string, env settingValues, log *slog.Logger) (*acprelay.Dialer, error) {
	credential, err := bus.WithProcessCredential(boot.NATSCredential)
	if err != nil {
		return nil, err
	}
	var refused sync.Once
	return &acprelay.Dialer{Connect: func() (*natsgo.Conn, error) {
		conn, err := bus.Dial(name, urls, env.lookup, credential, bus.WithLogger(log), bus.WithSilentCutDetection(), bus.WithSilentCutPingInterval(5*time.Second))
		if err != nil {
			return nil, err
		}
		others := conn.ErrorHandler()
		conn.SetErrorHandler(func(conn *natsgo.Conn, in *natsgo.Subscription, err error) {
			if !errors.Is(err, natsgo.ErrPermissionViolation) {
				others(conn, in, err)
				return
			}
			refused.Do(func() {
				log.Warn("dispatch: its NATS login may not reach agents over ACP, so their pages say that they do not answer", "error", err)
			})
			conn.Close()
		})
		return conn, nil
	}}, nil
}

func (state *startupState) natsLogger() bus.DialOption {
	return bus.WithLogger(state.natsLog)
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
