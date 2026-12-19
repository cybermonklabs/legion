package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// readyReleaseTimeout bounds one release of ready architects' waiting notices
// (outbox.releaseWaiting): a read of a project's waiting notices and their trees, then one update,
// each well under a second. A release that runs this long holds a database that stopped answering;
// it is logged, and the notices it would have released still go on their schedule.
const readyReleaseTimeout = 30 * time.Second

// sweptFact is one fact a sweep of supervision read and the id it is applied under. It is held
// here, beside the two that use it, because the sweep that mints them and applySweepFacts are
// both this package's (silence.go's tellSilentPhaseWorkers).
type sweptFact struct {
	ID   string
	Fact intake.Fact
}

// applySweepFacts applies each fact of one sweep of supervision that this daemon has not
// applied already, and is the whole of what supervision is given of the workflow for that
// (supervision.applySweepFacts), as enqueueOutbox above is the whole of what it is given of the
// outbox. Every such fact is read off the supervisor's claims, so all of them are applied under
// the source a claim's own terminal facts take (terminalSource); their ids share none of its
// ids, and processed_events is keyed on the pair. Each fact is applied on its own, as every
// fact applies, and the first error is returned once every other fact of the batch has had its
// turn: one silence the store refused is no reason to leave the rest of the sweep unapplied.
//
// Which ids are applied already is read first, in one read-only transaction outside the fact lock
// (intake.Applied), and that read is the point of taking the batch rather than one fact at a
// time. A sweep runs every minute over every claim, and a claim that is silent and stays silent
// mints the same id at every sweep for ever, since the id is the claim token and a last step
// that does not move. Without this read the pass would open a transaction for each silent claim
// every minute on the one advisory lock every fact of the daemon takes (intake.ApplyFact), each
// one only to be told the fact was applied already.
//
// A failure of that read takes the whole sweep down with it, no fact of it applied, so it is
// logged here in the register the failure of one apply below is logged in: its caller discards
// the error (tellSilentPhaseWorkers) on the strength of every failure being logged where it
// failed, and a sweep that vanished without a line would make that false.
func (w *workflowRuntime) applySweepFacts(ctx context.Context, facts []sweptFact) error {
	ids := make([]string, 0, len(facts))
	for _, fact := range facts {
		ids = append(ids, fact.ID)
	}
	applied, err := intake.Applied(ctx, w.pool, terminalSource, ids)
	if err != nil {
		w.log.Warn("the workflow could not read which facts of a sweep of supervision are applied already; none of the sweep is applied and it is read again at the next sweep",
			"facts", len(facts), "error", err)
		return err
	}
	var first error
	for _, fact := range facts {
		if applied[fact.ID] {
			continue
		}
		if _, err := intake.ApplyFact(ctx, w.pool, terminalSource, fact.ID, fact.Fact, w.handlers...); err != nil {
			w.log.Warn("the workflow could not apply a fact a sweep of supervision read; it is read again at the next sweep",
				"id", fact.ID, "error", err)
			if first == nil {
				first = err
			}
		}
	}
	return first
}

// openRuns is, for each of issues that holds one, the run of a step that started and has not
// ended whose start wrote the latest moment, read in one read-only transaction: what the silence
// sweep keys an idle owner's fact on (supervision.openRuns, ownersSilent).
func (w *workflowRuntime) openRuns(ctx context.Context, issues []string) (map[string]record.Run, error) {
	open := make(map[string]record.Run, len(issues))
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := w.records.OpenRuns(ctx, tx, issues)
		if err != nil {
			return err
		}
		for _, run := range runs {
			issue := run.Ref.Issue()
			if kept, ok := open[issue]; !ok || run.StartedAt.After(kept.StartedAt) {
				open[issue] = run
			}
		}
		return nil
	})
	return open, err
}

// messageMarked is workflow.Config.MessageMarked: the claim token's machine is told the mark a
// listener's report left on it in the store, so that a wake of the claim waiting in the pacing's
// second queue moves to the message queue (supervise.MessageMarked). It reaches the supervisor
// attach stored, and nothing before attach: a report applied before then is one the boot's own
// read of the claim finds marked.
func (w *workflowRuntime) messageMarked(token claim.Token, mark time.Time) {
	if r := w.outboxWake.Load(); r != nil {
		r.supervisor.post(token, supervise.MessageMarked{Claim: token, At: mark})
	}
}

// terminal applies a claim's ready or failure as it happens, on a context the daemon's stop does
// not end: the fact is the supervisor's observation of a claim that has already reached that
// state, so it is worth landing even while the daemon is going down, and nothing of the stop can
// make it untrue.
//
// No deadline ends it either: the fact waits its turn on the fact serializer (intake.ApplyFact's
// one advisory lock) for as long as the facts queued ahead of it take, and is applied once the
// serializer is free. That lock is a queue behind every fact, and intake gives a message at least
// ten minutes for the same wait (intake.HandlerLimitFor), so a wait of tens of seconds is load and
// not a fault, and a bound would turn a slow queue into a fact left unapplied. The wait still ends
// when the real work ahead of it ends. By default the pool's connections carry the idle bound
// (internal/store's idleBound, 30 s), so a holder of the serializer that sits in its transaction
// with no statement running loses its connection, and the lock with it. A DSN can override or
// disable that default (store.Open).
// The boot's bound stays the boot's own:
// replayTerminal gives each fact it replays a budget (bootTimeout, daemon.go), since a boot that
// waits on a Postgres that never answers would hang with nothing logged.
//
// A bounded attempt retried until it lands, as runBooted applies the boot's fact, was the other
// way, and a safe one: the fact's event id (terminalEventID) makes a retry whose first attempt
// committed a duplicate that applies nothing (ApplyFact's MarkProcessed). It was not taken for two
// reasons. Only a timeout could be retried, so the retry would have to sort what pgx returns into
// a deadline's errors and the rest; with no deadline, every error this call returns is a real
// failure. And an attempt
// that gives up leaves the lock's queue, so its retry waits behind every fact that came in the
// meantime, and a queue that stays longer than one attempt would never let the fact through.
func (w *workflowRuntime) terminal(c supervise.Claim, state supervise.ClaimState) {
	// A machine calls this inside its own decision, on its own goroutine and beside its siblings,
	// so the fact is applied under a hold mark of this call's own (pg.Worker). The
	// context carries no deadline and no cancellation, for the reasons above.
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	if err := w.applyTerminal(ctx, c, state); err != nil {
		w.terminalUnapplied(ctx, c, state, err)
	}
}

// terminalUnappliedLine and launchUnappliedLine are the lines at ERROR of a claim's ready or
// failure, and of its launch, that the daemon could not apply (factUnapplied).
const (
	terminalUnappliedLine = "legion daemon left a claim's terminal fact unapplied; the next boot applies it again"
	launchUnappliedLine   = "legion daemon left a claim's launch fact unapplied; the next boot applies it again"
)

// terminalFactFailedAlert and launchFactFailedAlert are the kinds of the alerts factUnapplied
// raises (alertline.Alert.Kind).
const (
	terminalFactFailedAlert = "terminal-fact-failed"
	launchFactFailedAlert   = "launch-fact-failed"
)

// supervisionFact is one fact a claim's machine reports, as factUnapplied names it: its claim,
// issue, role ("" where the fact names none), launch (the claim's generation), what it is (the
// claim's state, or "launch") and its event id, the one ApplyFact records it under.
type supervisionFact struct {
	claim  claim.Token
	issue  string
	role   claim.Role
	launch uint64
	what   string
	event  string
}

// terminalUnapplied is factUnapplied for a claim's ready or failure (state), live (terminal) or at
// the boot's replay (replayTerminal).
func (w *workflowRuntime) terminalUnapplied(ctx context.Context, c supervise.Claim, state supervise.ClaimState, cause error) {
	w.factUnapplied(ctx, terminalUnappliedLine, terminalFactFailedAlert, supervisionFact{claim: c.Token, issue: c.Issue, role: c.Role,
		launch: c.Generation, what: string(state), event: terminalEventID(c, state)}, cause)
}

// launchUnapplied is factUnapplied for a claim's launch (fact), live (launchStarted, which names its
// role) or at the boot's replay (replayLaunches, which names none).
func (w *workflowRuntime) launchUnapplied(ctx context.Context, fact intake.ClaimLaunched, role claim.Role, cause error) {
	w.factUnapplied(ctx, launchUnappliedLine, launchFactFailedAlert, supervisionFact{claim: fact.Claim, issue: fact.Issue, role: role,
		launch: fact.Generation, what: "launch", event: launchEventID(fact.Claim, fact.Generation)}, cause)
}

// factUnapplied is what the daemon does with a fact of a claim's machine whose apply failed with
// cause: it goes on without it. One stored fact that fails to apply must not stop a project's
// daemon at every start, as the ready of INFRA-8856's planner stopped INFRA's on 2026-12-19. The
// fact's transaction rolled back, so it holds no processed_events row, and the next boot's replay
// applies it again. The daemon logs it at ERROR (line) with the claim, its launch and the error
// each time, and raises one alert of kind for each fact and boot (alertedFacts) to the deployment's
// alert route (alertline.Route): a fact that fails is a defect of the daemon, which the people who
// run it file, and no work of the controller's. An alert the route cannot deliver is logged at
// ERROR too.
func (w *workflowRuntime) factUnapplied(ctx context.Context, line, kind string, f supervisionFact, cause error) {
	w.log.Error(line, "claim", f.claim, "issue", f.issue, "role", f.role, "launch", f.launch, "state", f.what, "event", f.event, "error", cause)
	if _, raised := w.alertedFacts.LoadOrStore(f.event, struct{}{}); raised {
		return
	}
	issue := f.issue
	if issue == "" {
		issue = w.dispatchProject
	}
	at := time.Now().UTC()
	alert := alertline.Alert{Project: w.dispatchProject, Kind: kind, Issue: issue, Role: string(f.role),
		Key: f.event + "/" + at.Format(time.RFC3339Nano),
		Text: fmt.Sprintf("The daemon could not apply the %s fact of claim %s at launch %d: %v. It goes on without it: the fact stays "+
			"unapplied, and the next boot applies it again. A fact that fails at each boot is a defect of the daemon: file it with "+
			"this text and the daemon's log around the line %q.", f.what, f.claim, f.launch, cause, line)}
	if err := w.alerts.Deliver(ctx, alert); err != nil && !errors.Is(err, alertline.ErrNoTopic) {
		w.log.Error("legion daemon could not raise the alert of a claim's fact it left unapplied", "claim", f.claim,
			"event", f.event, "error", err)
	}
}

// claimDurableState is the daemon's one durable-state callback, because a supervisor keeps one
// (supervisor.OnDurableState): a claim's ready and its failure are workflow facts (terminal), and
// the same transitions measure a released pod's resume — its replacement pod is up at the first
// ready, and the woken role took its work at the first turn (podResume).
func (w *workflowRuntime) claimDurableState(c supervise.Claim, state supervise.ClaimState) {
	w.podResume(c, state)
	if state == supervise.StateReady || state == supervise.StateFailed {
		w.terminal(c, state)
	}
}

// applyTerminal applies a claim's ready or failure as a workflow fact. The daemon's own controller
// (`controller: daemon`) holds a claim on no issue, so neither is a workflow fact for it: its
// relaunch is the controller keeper's (controllerKeeper).
//
// The ready carries the sentence the claim's untold record of what its last let-go ended is told
// in (supervise.RelaunchSentence, intake.ClaimReady.Relaunch), read from the claim the ready
// wrote, so an architect's catch-up opens with it (workflow's QueueCatchUp). A record that
// still tells here beside an abandoned session still to tell is one of the fresh session's own
// processes (supervise's forgetStored), and the catch-up opens with its sentence as it would for
// any claim. The boot's replay of a ready reads the stored claim, whose record is persisted, and
// carries what is still untold.
//
// The failure carries what a notice of it says beside the sentence: the cause the site that
// failed the claim chose, the claim's budgets as that failure left them, and the limits those
// budgets ran out against, which this runtime took from the supervisor at attach. The boot's
// replay of a failure no daemon applied builds the fact here too (replayTerminal), from the
// stored claim, which carries its cause and its counters across the restart.
func (w *workflowRuntime) applyTerminal(ctx context.Context, c supervise.Claim, state supervise.ClaimState) error {
	if c.Role == claim.RoleController {
		return nil
	}
	var fact intake.Fact
	switch state {
	case supervise.StateReady:
		ready := intake.ClaimReady{Issue: c.Issue, Role: c.Role, Claim: intake.NamedClaim(c), Launch: c.Generation}
		if c.EndedWork.Tells() {
			ready.Relaunch = supervise.RelaunchSentence(c.EndedWork)
		}
		fact = ready
	case supervise.StateFailed:
		// Everything the claim persists about its end (intake.ClaimFailedOf).
		fact = intake.ClaimFailedOf(c, w.limits)
	default:
		return fmt.Errorf("claim %s has non-terminal workflow state %s", c.Token, state)
	}
	_, err := intake.ApplyFact(ctx, w.pool, terminalSource, terminalEventID(c, state), fact, w.handlers...)
	if err != nil {
		return fmt.Errorf("apply %s for %s: %w", state, c.Token, err)
	}
	return nil
}

// terminalSource is the source a claim's ready or failure fact is applied under, and
// terminalEventID its event: one per launch (the claim's generation) and state, so the live apply
// and every boot's replay of the same terminal state are one fact.
const terminalSource = "supervise"

func terminalEventID(c supervise.Claim, state supervise.ClaimState) string {
	return fmt.Sprintf("supervise:%s:%d:%s", c.Token, c.Generation, state)
}

// claimReady records an architect whose claim is ready, for releaseReadied to release the notices
// waiting for a later attempt that it owns (outbox.releaseWaiting): a relaunched architect is told
// what it missed at once, ahead of what follows. The ready route calls it before it answers the
// agent, so it only records the claim and wakes the release.
func (w *workflowRuntime) claimReady(c supervise.Claim) {
	if c.Role != claim.RoleArchitect {
		return
	}
	w.readied.add(c.Token)
}

// taskConfirmed applies the fact that a role's agent took the work the daemon gave it
// (supervise's Deps.TaskConfirmed): admission owes a pass on it, and that owed pass, within one
// rest, decides whether a root whose architect owed that task now waits on a person (workflow's
// ReconcileAwaiting), which otherwise waits for the next tick. The machine calls it inside its
// own decision, so the fact is applied on a goroutine of its own, bounded by readyReleaseTimeout;
// a failure is logged and not the daemon's end, since the tick decides the same thing again.
func (w *workflowRuntime) taskConfirmed(c supervise.Claim) {
	if c.Issue == "" || c.Role == claim.RoleController {
		return
	}
	go func() {
		// This goroutine runs beside the machine that started it and every other, so it takes a
		// hold mark of its own (pg.Worker).
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		fact := intake.TaskConfirmed{Issue: c.Issue, Role: c.Role, Generation: c.Generation}
		id, delivery := fmt.Sprintf("task-confirmed:%s:%d", c.Token, c.Generation), ""
		if p := c.Pending; p != nil {
			id, delivery = fmt.Sprintf("task-confirmed:%s:%s", c.Token, p.ID), p.ID
		}
		_, err := intake.ApplyFact(ctx, w.pool, "supervise", id, fact, w.handlers...)
		if err != nil {
			w.log.Warn("apply the confirmation of a task", "claim", c.Token, "error", err)
		}
		if w.taskConfirmedApplied != nil {
			w.taskConfirmedApplied(c.Token, delivery, err)
		}
	}()
}

// sessionLost applies the fact that a claim forgot its recorded session, for cause (supervise's
// Deps.SessionLost): the workflow tells the issue and its architect. The machine tells it at the
// forget, before it spawns the fresh agent that takes the session's place, with the claim as the
// forget left it, so c.Abandoned.Session is the session forgotten, which the fact carries. The
// event id names that session, so one forget of a session is one fact, however many launches
// forget it: the forget is in memory alone until the fresh agent's launch writes the claim, and a
// daemon stop between the two — a fresh spawn waiting on its pod, say — leaves the claim recording
// the session, which the next boot's launch forgets again at a generation of its own. That second
// fact is marked applied already (intake.ApplyFact), so nobody is told twice. Telling only after
// the claim is written would not do: the fact commits on a goroutine of its own
// (applySessionFact), so a stop between the write and the tell would tell nobody at all.
func (w *workflowRuntime) sessionLost(c supervise.Claim, cause supervise.SessionLoss, detail string) {
	w.applySessionFact(c, fmt.Sprintf("session-lost:%s:%s", c.Token, c.Abandoned.Session),
		intake.SessionLost{Issue: c.Issue, Role: c.Role, Claim: intake.NamedClaim(c), Detail: detail, Cause: cause, Session: c.Abandoned.Session},
		"apply a claim's lost session", false)
}

// sessionStoreFault applies the fact that a start could not reach the session store at all
// (supervise's Deps.SessionStoreFault): the workflow tells the issue and the controller. The
// machine decides how often this is called — at the first such start, then hourly — so each call
// is a report, and the event id names the moment rather than the launch.
func (w *workflowRuntime) sessionStoreFault(c supervise.Claim, detail string) {
	w.applySessionFact(c, fmt.Sprintf("session-store-fault:%s:%d", c.Token, time.Now().UnixNano()),
		intake.SessionStoreFault{Issue: c.Issue, Role: c.Role, Detail: detail}, "apply a session store fault", false)
}

// claimWriteRefused applies the fact that the store refused a claim write for good (supervise's
// Deps.ClaimWriteRefused): the workflow tells the architect that providerErrorRunReached's rule
// names and the controller (workflow's claimWriteRefused). The machine tells it inside the refused
// decision, once for each refusal, with the claim as memory held it; the event id names the claim,
// the refused claim's generation, the SQLSTATE and the constraint, so a second refusal with the
// same key, made again at the next window or by the next boot's machine over the same row, tells
// nobody. A claim whose every write is refused makes that second refusal at each probe interval, so
// it is read as applied first (intake.Applied) and opens no fact transaction, which would wait on
// the daemon's one fact lock only to skip it. A refusal the store made in Go has no SQLSTATE, and
// its rule word stands in the constraint's place (supervise.RowRefusedError.Rule), so its id has an
// empty SQLSTATE between two colons. The controller's own claim and a claim with no issue are told
// to nobody (applySessionFact): the refusal's line in the machine's log is the whole of its record.
func (w *workflowRuntime) claimWriteRefused(r supervise.WriteRefusal) {
	c := r.Claim
	w.applySessionFact(c, fmt.Sprintf("claim-write-refused:%s:%d:%s:%s", c.Token, c.Generation, r.SQLState, r.Constraint),
		intake.ClaimWriteRefused{Issue: c.Issue, Role: c.Role, Tree: c.Tree, Store: r.Store, Stored: r.Stored, Refused: c.State,
			Generation: c.Generation, SQLState: r.SQLState, Constraint: r.Constraint},
		"apply a claim write the store refused", true)
}

// applySessionFact applies one of the facts a machine tells inside its own decision — the two
// session facts and a refused claim write — on a goroutine of its own, bounded by
// readyReleaseTimeout, so none of them waits for the database. A failure is logged and is not the
// daemon's end — the report is a report, and what it describes has already been decided. A claim
// on no issue, the daemon's own controller, has nobody to tell. repeats is a fact whose id the
// machine tells again and again: one already applied is read so first (intake.Applied), outside
// the fact lock, and not applied again.
func (w *workflowRuntime) applySessionFact(c supervise.Claim, id string, fact intake.Fact, what string, repeats bool) {
	if c.Issue == "" || c.Role == claim.RoleController {
		return
	}
	go func() {
		// This goroutine runs beside the machine that started it and every other, so it takes a
		// hold mark of its own (pg.Worker).
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		// A read that fails decides nothing: the apply below skips an applied id under the lock.
		if repeats {
			if applied, err := intake.Applied(ctx, w.pool, "supervise", []string{id}); err == nil && applied[id] {
				return
			}
		}
		if _, err := intake.ApplyFact(ctx, w.pool, "supervise", id, fact, w.handlers...); err != nil {
			w.log.Warn(what, "claim", c.Token, "error", err)
		}
	}()
}

// providerErrorRunReached tells who must know that a role's turns keep ending in a provider error
// (supervise's Deps.ProviderErrorRunReached), and it is one of the two places that say who that is,
// with the provider-errors paragraph of docs/site/src/content/docs/legion/troubleshooting.md, which
// changes with it:
//
//   - a run of a phase worker's claim tells the architect that owns the issue and the project's
//     controller;
//   - a run of the tree root's architect's own claim tells the controller alone (tellsArchitect);
//   - a run of a child's own architect's claim tells the architect above that child
//     (record.NoticeStartsAtParent) and the controller.
//
// The machine counts the run and decides when to tell, and this names the notice kind, since
// supervise records nothing of internal/record. An architect is told in a notice row, which the
// notice executor delivers, waking it where its pod was released (deliverNotice,
// wakeForDelivery): narrowing the work the provider keeps refusing is the architect's. The
// controller is told in a row of its own, since compacting the agent's session or starting that
// agent in a fresh session is the controller's; admission's own check stops a second controller
// notice while one still waits in the outbox (TellController). The two rows are one transaction.
// The machine calls it inside its own decision, so the notices are queued on a goroutine of their
// own, bounded by readyReleaseTimeout; a failure is logged and is not the daemon's end, since the
// run goes on and the task is sent again either way.
func (w *workflowRuntime) providerErrorRunReached(c supervise.Claim, reason string) {
	if c.Issue == "" || w.admission == nil {
		return
	}
	notice := record.Notice{Kind: record.ProviderErrorsNotice, Role: c.Role, Reason: reason}
	// The tree root's architect's own run tells no architect. The architect copy would reach the
	// failing claim itself, since no architect stands above the root (OwningIssue's walk from the
	// root ends at the root). Waking a session whose provider keeps refusing it adds one more
	// failing turn, and compacting or refreshing that session is the controller's work, which the
	// controller's notice already carries. A child's own architect's run does tell an architect:
	// the notice's walk starts at the child's parent (record.NoticeStartsAtParent), so the
	// architect above the child hears it, which is who can narrow that child's work.
	tellsArchitect := !claim.IsTreeArchitect(c.Role, c.Issue, c.Tree)
	// The controller's notice is keyed by this claim, not by another agent of its role.
	told := record.ControllerNotice(notice)
	told.Claim = intake.NamedClaim(c)
	go func() {
		// This goroutine runs beside the machine that started it and every other, so it takes a
		// hold mark of its own (pg.Worker). The notices are their own transaction,
		// so it owns the commit hook their writes register (projectRecords, pg.OnCommit), as
		// ApplyFact does for a fact's rows: each row's lane is woken once the two commit.
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			if tellsArchitect {
				row, err := record.NewOutboxRow(c.Issue, notice, time.Now().UTC())
				if err != nil {
					return err
				}
				if err := w.records.Enqueue(ctx, tx, row); err != nil {
					return err
				}
			}
			return w.admission.TellController(ctx, tx, told, c.Issue)
		}); err != nil {
			w.log.Warn("queue the provider-errors notices of a run of provider errors", "claim", c.Token, "tellsArchitect", tellsArchitect, "error", err)
		}
	}()
}

// releaseReadied releases, until ctx ends, the waiting notices of the architects claimReady
// recorded: each wake takes every architect recorded since the last one, in one release.
func (w *workflowRuntime) releaseReadied(ctx context.Context) {
	for {
		architects, ok := w.readied.take(ctx)
		if !ok {
			return
		}
		if len(architects) == 0 {
			continue
		}
		release, cancel := context.WithTimeout(ctx, readyReleaseTimeout)
		err := w.outbox.releaseWaiting(release, architects...)
		cancel()
		if err != nil && ctx.Err() == nil {
			w.log.Error("release the notices waiting for ready architects", "architects", architects, "error", err)
		}
	}
}
