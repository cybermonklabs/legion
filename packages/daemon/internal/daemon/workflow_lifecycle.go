package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon/intakelimit"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"golang.org/x/sync/errgroup"
)

func (w *workflowRuntime) connect(ctx context.Context, cfg config.Config, nc natsConnection) (err error) {
	conn, err := w.dial(cfg, nc, natsauth.ConnectionName("legion-daemon "+cfg.Project, cfg.Revision))
	if err != nil {
		return fmt.Errorf("connect Envoy NATS: %w", err)
	}
	w.conn.Store(conn)
	var handoffs *intake.Handoffs
	defer func() {
		if err != nil {
			conn.Close()
			w.conn.Store(nil)
			w.consumers.Close()
			w.consumers = nil
			handoffs.Close()
		}
	}()
	natsFailure := func(err error) error {
		return natsauth.WithLastError(err, conn)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return fmt.Errorf("open Envoy JetStream: %w", natsFailure(err))
	}
	w.log.Info("legion workflow boot stage", "stage", "intake")
	intakelimit.LogIntakeHandlerLimit(ctx, w.log, cfg)
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return w.refreshCacheRepositories(ctx, tx)
	}); err != nil {
		return err
	}

	servesNone := len(w.repositories.liveNames()) == 0

	spec := intake.ConsumerSpec{
		Project:  cfg.Project,
		AckWait:  cfg.WorkerRPCTimeout,
		NakDelay: time.Second, Logger: w.log, Clock: daemonIntakeClock{now: w.clockNow},
		PrepareRepository: w.prepareRepository, PrepareArtifact: w.prepareArtifact,
		WakeOutbox: w.wakeOutbox, DispatchGivenUp: w.wakeIssueReconcile, DispatchGap: w.wakeIssueRelist,
		RankWatch: w.admission.RankWatch,
		Scoped:    cfg.ScopedNATSIntake,
	}

	if w.engine != nil {
		spec.KnowsSession = w.engine.KnowsSession
	}
	if w.dispatch != nil {
		spec.ReadDispatchEvent = w.dispatch.IssueEvent
		spec.ReadDispatchProjectEvent = w.dispatch.ProjectEvent
	}
	if w.taskIssues != nil {
		w.taskIssues.configureIntake(&spec)
		spec.HandoffIssue = func(ctx context.Context, hint intake.IssueHint, complete func(error)) bool {
			return w.offerIssueWithVerification(ctx, hint, nil, complete)
		}
		spec.ReplayIssue = w.offerIssueWithVerification
	}
	spec.OwnerFaultsFile = intake.OwnerFaultsFileFromEnv()
	w.consumers, err = intake.OpenConsumers(ctx, js, w.pool, spec)
	if err != nil {
		return natsFailure(err)
	}
	if w.answers != nil {
		handoffs, err = intake.OpenHandoffs(ctx, js, w.pool, spec)
		if err != nil {
			return natsFailure(err)
		}
	}
	if w.taskIssues != nil {
		if err := w.consumers.StartDispatch(w.life, w.consumerHandlers()...); err != nil {
			return fmt.Errorf("start the Dispatch task receiver: %w", err)
		}
	}
	w.watchRepositoryCache(conn)
	if servesNone {
		w.log.Info("workflow: no live record of the project names a repository, so the daemon serves no repository until an issue names one",
			"project", cfg.Project)
	}
	if w.answers != nil {
		w.answers.handoffs = handoffs
	}
	w.bootID = fmt.Sprintf("%d", time.Now().UnixNano())
	return nil
}

func (w *workflowRuntime) offerIssueWithVerification(ctx context.Context, hint intake.IssueHint, guard func() error, complete func(error)) bool {
	if (hint.Kind != "result.recorded" && hint.Kind != intake.PullRequestFinalizedEventType) || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return w.taskIssues.offerIssue(ctx, hint, guard, complete)
	}
	return w.taskIssues.offerIssue(ctx, hint, func() error {
		if guard != nil {
			if err := guard(); err != nil {
				return err
			}
		}
		return w.applyVerificationEvent(pg.ForConcurrentWorker(ctx), hint)
	}, complete)
}

func (w *workflowRuntime) applyVerificationEvent(ctx context.Context, hint intake.IssueHint) error {
	read := func(ctx context.Context, issue string, event int64) (json.RawMessage, bool, error) {
		raw, found, err := w.dispatch.IssueEvent(ctx, issue, event)
		if err == nil && !found {
			err = &intake.DispatchEventNotStoredError{Issue: issue, Event: event, Revision: hint.Revision}
		}
		return raw, found, err
	}
	fact, err := intake.ReadTaskIssueFact(ctx, read, hint)
	if err != nil {
		return err
	}
	var source string
	switch fact := fact.(type) {
	case intake.DispatchResultChanged:
		if !fact.DirectVerification {
			return nil
		}
		source = "direct-verification-result"
	case intake.DispatchPullRequestFinalized:
		source = "verification-pull-finalized"
	default:
		return nil
	}
	_, err = intake.ApplyFact(ctx, w.pool, source, intake.DispatchEventID(hint.Event), fact, w.engine)
	if err == nil {
		w.wakeOutbox(hint.Issue, record.OutboxKindOutstandingDeliveryCheckRead)
	}
	return err
}

type daemonIntakeClock struct{ now func() time.Time }

func (c daemonIntakeClock) Now() time.Time { return c.now() }

func (daemonIntakeClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

func (w *workflowRuntime) dial(cfg config.Config, nc natsConnection, name string) (*nats.Conn, error) {
	options := []nats.Option{natsauth.LogEvents(w.log), natsauth.ReconnectForever()}
	if nc.credential.Source() == natsauth.SourceServiceToken {
		file, setting, account := nc.credential.ServiceToken()
		if cfg.ScopedNATSIntake {
			options = append(options, nats.CustomInboxPrefix(natsgrant.InboxPrefix(account)))
		}
		return natsauth.ConnectService(cfg.NatsURLs, file, setting, name, options...)
	}
	return natsauth.Connect(cfg.NatsURLs, nc.seed, name, options...)
}

func (w *workflowRuntime) consumerHandlers() []intake.Handler {
	if w.dropConsumedEvent == nil {
		return w.handlers
	}
	return []intake.Handler{droppingHandlers{handlers: w.handlers, drop: w.dropConsumedEvent}}
}

type droppingHandlers struct {
	handlers []intake.Handler
	drop     func(intake.Fact) bool
}

func (h droppingHandlers) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if h.drop(fact) {
		return intake.Result{}, nil
	}
	return intake.ApplyHandlers(ctx, tx, fact, h.handlers)
}

func (h droppingHandlers) OpenFact(ctx context.Context) context.Context {
	for _, handler := range h.handlers {
		if settler, ok := handler.(intake.Settler); ok {
			ctx = settler.OpenFact(ctx)
		}
	}
	return ctx
}

func (h droppingHandlers) SettleFact(ctx context.Context, tx pgx.Tx) error {
	for _, handler := range h.handlers {
		if settler, ok := handler.(intake.Settler); ok {
			if err := settler.SettleFact(ctx, tx); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *workflowRuntime) run(ctx context.Context) error {
	if w.endLife != nil {
		defer w.endLife()
	}
	group, running := errgroup.WithContext(ctx)
	if w.taskIssues != nil {
		close(w.taskReady)
		group.Go(func() error {
			w.consumers.WatchTaskDispatchConnection(running)
			return nil
		})
		group.Go(func() error {
			w.taskIssues.runRoster(pg.Worker(running, pg.ClassSupervise))
			return nil
		})
	}

	group.Go(func() error {
		if err := w.consumers.Run(pg.Worker(running, pg.ClassSupervise), w.consumerHandlers()...); err != nil {
			return fmt.Errorf("workflow intake stopped: %w", natsauth.WithLastError(err, w.conn.Load()))
		}
		return nil
	})
	group.Go(func() error {
		w.outbox.Run(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.runDeliveredEndRecovery(pg.Worker(running, pg.ClassFacts), record.LateCountKept)
		return nil
	})
	if w.answers != nil {
		group.Go(func() error {
			return w.answers.run(running, func(err error) error { return natsauth.WithLastError(err, w.conn.Load()) })
		})
	}
	if w.startFailures != nil {
		group.Go(func() error {
			w.startFailures.run(pg.Worker(running, pg.ClassSupervise))
			return nil
		})
	}
	group.Go(func() error {
		w.pollHoldRelease(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.refreshRepositories(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.reconnectWatchdog(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.tickController(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.tickWorkerLane(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	if w.rates != nil {
		group.Go(func() error {
			w.rates.run(running)
			return nil
		})
	}
	if w.receipts != nil {
		group.Go(func() error {
			w.receipts.Run(running)
			return nil
		})
	}
	group.Go(func() error {
		w.wakeAtLingerDeadlines(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.wakeForOwedPasses(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.relistDroppedListings(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.readDeliveryRank(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.tickIdle(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.releaseReadied(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		select {
		case err := <-w.failed:
			return fmt.Errorf("workflow supervision fact: %w", err)
		case <-running.Done():
			return nil
		}
	})
	return group.Wait()
}

const defaultReconnectPollInterval = 10 * time.Second

const defaultReconnectWarnEvery = 3 * time.Minute

type connStatus interface {
	IsConnected() bool
	IsClosed() bool
	LastError() error
}

func (w *workflowRuntime) reconnectWatchdog(ctx context.Context) {
	if conn := w.conn.Load(); conn != nil {
		w.reconnectWatchdogWith(ctx, conn, conn.Opts.Name)
	}
}

func (w *workflowRuntime) reconnectWatchdogWith(ctx context.Context, conn connStatus, name string) {
	interval := w.reconnectPollInterval
	if interval <= 0 {
		interval = defaultReconnectPollInterval
	}
	warnEvery := w.reconnectWarnEvery
	if warnEvery <= 0 {
		warnEvery = defaultReconnectWarnEvery
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var disconnectedSince, warnedAt time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if conn.IsClosed() {
			return
		}
		if conn.IsConnected() {
			disconnectedSince, warnedAt = time.Time{}, time.Time{}
			continue
		}
		if disconnectedSince.IsZero() {
			disconnectedSince = time.Now()
		}
		downtime := time.Since(disconnectedSince)
		if downtime < warnEvery || (!warnedAt.IsZero() && time.Since(warnedAt) < warnEvery) {
			continue
		}

		w.log.Warn("NATS has not reconnected", "connection", name, "downtime", downtime.Round(time.Second).String(), "error", natsconn.ConnectionClass(conn.LastError()))
		warnedAt = time.Now()
	}
}

func (w *workflowRuntime) closeNATS() {
	if w == nil {
		return
	}
	w.consumers.Close()
	if conn := w.conn.Load(); conn != nil {
		conn.Close()
	}
	if w.answers != nil {
		w.answers.handoffs.Close()
	}
}

func (w *workflowRuntime) stopGatewayClassMarks() {
	if w == nil {
		return
	}
	if w.stopLaunchMarks != nil {
		w.stopLaunchMarks()
	}
	if w.stopGatewayClassLane != nil {
		w.stopGatewayClassLane()
	}
}

func (w *workflowRuntime) stop() {
	if w == nil {
		return
	}
	w.stopGatewayClassMarks()
	w.stampRecordedBoot()
	w.closeNATS()
	if closer, ok := w.tokens.(interface{ Close() }); ok {
		closer.Close()
	}
	if w.ownsTransport {
		githubrest.SetTransport(nil)
		w.receipts.Close()
	}
}
