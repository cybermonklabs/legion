package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"golang.org/x/sync/errgroup"
)

// connect opens Envoy's JetStream and this project's durable consumers, so a missing
// notification stream refuses boot rather than leaving a daemon that reads no events. Boot runs it
// before reconcile, whose Dispatch listing covers only what precedes a consumer created now. It
// connects with nc, the credential readBoot chose (natsConnection), through the daemon's one dial
// (dial): the daemon's service token through natsauth.ConnectService, which presents user service
// and the token the file holds at each CONNECT, tries a refused reconnect again rather than
// closing, and reports those refusals at most once a minute; else its seed, or no credential,
// through natsauth.Connect. Either way it logs what the server reports about the connection:
// every permission it refuses at error, every disconnect at warn and every reconnect at info
// (natsauth.LogEvents), under natsauth.ReconnectForever so a reconnect never gives up: a NATS
// outage mid-run never closes the connection for good. A failed attempt here closes whatever it
// opened and clears it, so a later call — this one retried after an unreachable NATS, or after the
// NATS auth service refused the service token (natsauth.Credential.WaitsOut) — starts clean rather
// than leaking the connection this one could not finish setting up. Close comes before
// natsauth.WithLastError on both failure paths, never after: WithLastError only looks once the
// connection reports itself closed, and Close does not clear what the connection last recorded.
func (w *workflowRuntime) connect(ctx context.Context, cfg config.Config, nc natsConnection) error {
	conn, err := w.dial(cfg, nc, natsauth.ConnectionName("legion-daemon "+cfg.Project, cfg.Revision))
	if err != nil {
		return fmt.Errorf("connect Envoy NATS: %w", err)
	}
	w.conn.Store(conn)
	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		w.conn.Store(nil)
		return fmt.Errorf("open Envoy JetStream: %w", natsauth.WithLastError(err, conn))
	}
	w.log.Info("legion workflow boot stage", "stage", "intake")
	logIntakeHandlerLimit(ctx, w.log, cfg)
	heard, err := w.heardAtBoot(ctx)
	if err != nil {
		conn.Close()
		w.conn.Store(nil)
		return err
	}
	// servesNone is whether the live records the boot just read (heardAtBoot) name no repository,
	// as a fresh install's do: the daemon then serves none until an issue names one, and says so
	// once, at info, for an operator to read. It says it once the
	// consumers are open, so an attempt that fails after the read, whose next attempt reads the
	// records again, says nothing.
	servesNone := len(w.repositories.liveNames()) == 0
	// The give-up bound takes intake's production values (ConsumerSpec's defaults), and a give-up's
	// notice wakes its outbox lane through the records' own lane wake once it commits, while a
	// give-up of a Dispatch event wakes the issue reconcile to read that event's issue from Dispatch
	// at once (wakeIssueReconcile), and the Dispatch consumer created past a gap wakes it to read
	// every issue of the project (wakeIssueRelist).
	// The GitHub consumer sends each failed watched run to the alert route, including cancellations
	// with no newer replacement (intake.ConsumerSpec.WatchedWorkflows, watchedRunReplaced).
	spec := intake.ConsumerSpec{
		Project: cfg.Project, Repositories: heard, Renames: cfg.RepositoryRenames,
		WatchedWorkflows: cfg.Projects[cfg.Project].WatchedWorkflows, Alerts: w.alerts,
		WatchedRunReplaced: w.watchedRunReplaced, AckWait: cfg.WorkerRPCTimeout,
		NakDelay: time.Second, Logger: w.log, Clock: daemonIntakeClock{now: w.clockNow}, KeptSweepTicks: w.keptSweepTicks,
		ReviewPermission:  w.reviewerCanWrite,
		PrepareRepository: w.prepareRepository, PrepareArtifact: w.prepareArtifact,
		WakeOutbox: w.wakeOutbox, DispatchGivenUp: w.wakeIssueReconcile, DispatchGap: w.wakeIssueRelist,
		RankWatch: w.admission.RankWatch,
		Names:     cfg.ConsumerNames,
		Connect: func(_ context.Context, name string) (*nats.Conn, error) {
			// A generation's connection name ends in the daemon's build token, as the daemon's own
			// does (natsauth.ConnectionName); its watchdog names it by intake's name.
			generation, err := w.dial(cfg, nc, natsauth.ConnectionName(name, cfg.Revision))
			if err == nil {
				// The generation's connection is closed by the consumers, never by the runtime, so
				// its watch ends when the connection does rather than with a context.
				go w.reconnectWatchdogWith(context.Background(), generation, name)
			}
			return generation, err
		},
	}
	// Every Dispatch fact is read back by the daemon's own Dispatch client before it applies
	// (intake.ConsumerSpec.ReadDispatchEvent and ReadDispatchProjectEvent), and a Dispatch gap is
	// repaired from its global log (ReadDispatchLog). A workflow with no client sets none of the
	// three. OpenConsumers refuses it, naming the missing field.
	if w.dispatch != nil {
		spec.ReadDispatchEvent = w.dispatch.IssueEvent
		spec.ReadDispatchProjectEvent = w.dispatch.ProjectEvent
		spec.ReadDispatchLog = w.dispatch.EventLogPage
	}
	spec.RepairGitHub = w.repairGitHubCoverage
	w.consumers, err = intake.OpenConsumers(ctx, js, w.pool, spec)
	if err != nil {
		conn.Close()
		w.conn.Store(nil)
		return natsauth.WithLastError(err, conn)
	}
	// The decoder's index of the pull requests the issues link is loaded before the consumers run,
	// so no event of a linked pull request on a branch other than legion/<KEY> is decoded as
	// nobody's while the index is empty (decision 17); the links the boot reads from Dispatch
	// change it on commit afterwards (linksTaken).
	if err := w.loadLinksAtBoot(ctx); err != nil {
		conn.Close()
		w.conn.Store(nil)
		return err
	}
	if servesNone {
		w.log.Info("workflow: no live record of the project names a repository, so the daemon serves no repository until an issue names one",
			"project", cfg.Project)
	}
	w.bootID = fmt.Sprintf("%d", time.Now().UnixNano())
	return nil
}

// daemonIntakeClock is the daemon's one clock (clockNow) as intake reads its time
// (intake.ConsumerSpec.Clock). Intake's read bounds stay on the wall clock, since the daemon's
// clock (supervise.Clock) arms no context deadline.
type daemonIntakeClock struct{ now func() time.Time }

func (c daemonIntakeClock) Now() time.Time { return c.now() }

func (daemonIntakeClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

// dial opens a NATS connection named name as nc, the credential readBoot chose: the daemon's
// service token through natsauth.ConnectService, else its seed, or no credential, through
// natsauth.Connect, each with the daemon's options (natsauth.LogEvents, natsauth.ReconnectForever).
// It is the daemon's one dial: its own connection (connect) and each fresh generation's
// (intake.ConsumerSpec.Connect) go through it alone, so every credential and option the daemon's
// connection carries, each generation's carries too.
func (w *workflowRuntime) dial(cfg config.Config, nc natsConnection, name string) (*nats.Conn, error) {
	if w.dialed != nil {
		w.dialed(name)
	}
	options := []nats.Option{natsauth.LogEvents(w.log), natsauth.ReconnectForever()}
	if nc.credential.Source() == natsauth.SourceServiceToken {
		file, setting, _ := nc.credential.ServiceToken()
		return natsauth.ConnectService(cfg.NatsURLs, file, setting, name, options...)
	}
	return natsauth.Connect(cfg.NatsURLs, nc.seed, name, options...)
}

// consumerHandlers are the handlers the intake consumers apply each fact they deliver with: the
// workflow's own, or, under a test's dropConsumedEvent, one handler that asks it once of each fact
// and runs the workflow's own unless it drops the fact. A dropped fact is still applied as a fact —
// acknowledged, and its processed_events row written in its transaction — with no handler acting
// on it, which is how a test reads what the daemon does with an event it missed.
func (w *workflowRuntime) consumerHandlers() []intake.Handler {
	if w.dropConsumedEvent == nil && w.afterFactHandlers == nil {
		return w.handlers
	}
	return []intake.Handler{droppingHandlers{ReviewResolver: w.engine, handlers: w.handlers,
		drop: w.dropConsumedEvent, after: w.afterFactHandlers}}
}

// droppingHandlers runs handlers on each fact drop does not drop, in order, and combines their
// results as intake.ApplyFact combines those of the handlers it is given (intake.ApplyHandlers).
type droppingHandlers struct {
	intake.ReviewResolver
	handlers []intake.Handler
	drop     func(intake.Fact) bool
	after    func(context.Context, intake.Fact)
}

func (h droppingHandlers) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if h.drop != nil && h.drop(fact) {
		return intake.Result{}, nil
	}
	result, err := intake.ApplyHandlers(ctx, tx, fact, h.handlers)
	if err == nil && h.after != nil {
		h.after(ctx, fact)
	}
	return result, err
}

func (h droppingHandlers) KeptFact(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
	if h.drop != nil && h.drop(fact) {
		return nil
	}
	for _, handler := range h.handlers {
		if keeper, ok := handler.(intake.Keeper); ok {
			if err := keeper.KeptFact(ctx, tx, fact); err != nil {
				return err
			}
		}
	}
	if h.after != nil {
		h.after(ctx, fact)
	}
	return nil
}

// OpenFact and SettleFact are intake.Settler's: they open and settle each settler among handlers, as
// intake.OpenSettlers does for the handlers ApplyFact is given, so the wrap hides none of them from a
// fact, dropped or not.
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

// run drains intake and the outbox until ctx ends. Intake ending, or a terminal fact that could not
// be applied, returns its error so serve stops the daemon: a daemon that answers its API while it
// reads no events or has lost a held or worker-died fact looks healthy and does nothing.
func (w *workflowRuntime) run(ctx context.Context) error {
	group, running := errgroup.WithContext(ctx)
	// Every loop below runs beside the others for the life of the process, so each takes a hold
	// mark of its own for the pool (pg.Worker): on one shared mark the first loop
	// to open a transaction would have the pool refuse every other loop its first connection,
	// while on a mark apiece each is refused only the second connection it asks for while holding
	// one (poolguard.ErrNestedAcquire). The intake marks each message it hands a loop of its own
	// (intake's consumeMessage), and the outbox each of its lanes (outbox.runLane).
	group.Go(func() error {
		if err := w.consumers.Run(pg.Worker(running, pg.ClassSupervise), w.consumerHandlers()...); err != nil {
			// A terminal close's cause is the connection's alone (natsauth.WithLastError).
			return fmt.Errorf("workflow intake stopped: %w", natsauth.WithLastError(err, w.conn.Load()))
		}
		return nil
	})
	group.Go(func() error {
		w.outbox.Run(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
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
		w.tickEntrySweep(pg.Worker(running, pg.ClassSupervise))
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
		w.readDeliveryRank(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		// The boot read waits for GitHub intake up to its bound. The repair callback registered
		// in connect shares the reads, not the wait: intake holds its GitHub fetch during repair.
		w.readIssuesAtStart(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.readHandedOff(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.readMergeStates(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.tickIdle(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.tickWakes(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		w.releaseReadied(pg.Worker(running, pg.ClassSupervise))
		return nil
	})
	group.Go(func() error {
		// A notice the listener accepted but could not forward is queued again (outbox.rehold).
		// Each re-hold runs on the subscription's own goroutine, beside every lane of the outbox,
		// so it takes a mark of its own rather than the one this goroutine waits on.
		sub, err := subscribeNoticeExceptions(w.conn.Load(), func(data []byte) {
			if err := w.outbox.rehold(pg.Worker(running, pg.ClassSupervise), data); err != nil {
				w.log.Error("role-lane exception not re-held", "error", err)
			}
		})
		if err != nil {
			return err
		}
		<-running.Done()
		return sub.Unsubscribe()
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

// defaultReconnectPollInterval is reconnectWatchdog's ticker period.
const defaultReconnectPollInterval = 10 * time.Second

// defaultReconnectWarnEvery bounds how often reconnectWatchdog logs while NATS has not
// reconnected. natsauth.ReconnectForever never gives up, and natsauth.LogEvents logs a
// disconnect and a reconnect once each, so a non-auth failure that keeps repeating — a server
// that accepts the TCP connection but never completes the protocol handshake, say — retries
// silently behind that one "NATS connection lost" line, in RECONNECTING, with nothing further to
// say so. A fatal server -ERR still closes the connection and exits loud (natsauth.LogEvents'
// ClosedCB, workflow.connect's own failure path), and so does a seed's, or no credential's,
// repeated authorization failure. The service token's connection retries a repeated authorization
// failure instead (natsauth.ConnectService: natscred.Service sets nats.go's IgnoreAuthErrorAbort),
// since the NATS auth service refuses a token while it cannot read the key set of the token's
// issuer, so it too can go on forever retrying, never closing, never reconnecting, with only its
// refusal report, at most once a minute, to say so. This watchdog covers the case
// ReconnectForever otherwise leaves silent, forever retrying, never closing, never reconnecting,
// and reports the token's refused reconnects while they last as well.
const defaultReconnectWarnEvery = 3 * time.Minute

// connStatus is reconnectWatchdog's only dependency on *nats.Conn: a test substitutes a fake that
// reports disconnected, with a LastError, on demand.
type connStatus interface {
	IsConnected() bool
	IsClosed() bool
	LastError() error
}

// reconnectWatchdog logs a warn once the downtime since conn last connected reaches
// reconnectWarnEvery, and every reconnectWarnEvery after that while conn stays disconnected —
// never on the first poll that merely finds it down, which would log a downtime near zero and
// make this almost as noisy as nats.go's own reconnect wait. Each warn names the connection, the
// downtime so far and conn's own LastError, usually empty during a plain refused dial (nats.go
// clears its own last-seen error on every failed attempt) and naming the failure's own cause while
// a handshake keeps failing (nats.go leaves that one in place across attempts), so an operator
// reading the log sees that NATS has been down, for how long, and why when nats.go has anything to
// say, instead of just the one disconnect line a reconnect that keeps failing never reaches a
// reconnected or a closed line to follow. It watches the daemon's own connection beside Run; each
// fresh generation's connection is watched from its dial until it closes (connect).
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
		// The last error by its class (natsconn.ConnectionClass): a failed redial's names the server
		// by its host and port.
		w.log.Warn("NATS has not reconnected", "connection", name, "downtime", downtime.Round(time.Second).String(), "error", natsconn.ConnectionClass(conn.LastError()))
		warnedAt = time.Now()
	}
}

// closeNATS closes the workflow's Envoy NATS connection, and the connections its consumers opened
// of their own (intake.Consumers.Close, each fresh consumer name's), and nothing else, so run can
// close them at the stop's budget without waiting for the rest of stop. It is safe on a nil
// runtime, as stop is, and safe to call more than once and from any goroutine: nats.Conn.Close and
// Consumers.Close are idempotent, the connection is read through an atomic pointer, and consumers
// is written only by the boot, before any goroutine that calls this starts.
func (w *workflowRuntime) closeNATS() {
	if w == nil {
		return
	}
	w.consumers.Close()
	if conn := w.conn.Load(); conn != nil {
		conn.Close()
	}
}

// stopGatewayClassMarks ends the drainer of the launches' words (launchMarks.bind), where the boot
// bound one, and the boot's own runner of the gateway-class lane, where the boot started one, and
// waits for each to return, the row the runner runs settled first (startGatewayClassLane): the
// drainer's queue is bounded (launchMarksTry), the runner's write (sandbox's markRowBound) and its
// finish too (finishGatewayClass), so the wait is. run calls it before supervision's stop on every
// path that ends the daemon, whose wait has no bound, and once more before the store closes, so no
// write of the mark runs once the daemon has begun to stop, nor after the store closes when run's
// wait for supervision gives up; a launch's word that comes after it is logged at Error, and the
// daemon's next start finds its mark among its differences. It may be called more than once (both
// stops are sync.OnceFuncs), and on a nil workflow.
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

// stop ends the boot's own runner of the gateway-class lane, where it still runs
// (stopGatewayClassMarks), then stamps the boot the runtime still answers for
// (stampRecordedBoot), a boot that returns before it is ready, while the store is still open, then
// closes the workflow's connections (closeNATS) and ends every token_command its token manager
// still runs (appauth.Manager.Close), waiting for each to exit, so a command waiting on a person's
// approval does not outlive the daemon. Each return of run before it takes the boot over
// (takeBoot) calls it before it closes the store.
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
		// An owned counter must not outlive this workflow in a later boot or test.
		githubrest.SetTransport(nil)
		w.receipts.Close()
	}
}
