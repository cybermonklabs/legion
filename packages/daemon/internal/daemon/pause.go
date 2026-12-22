package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The daemon's half of a project's pause. The pause's records and its two transactions are the
// store's (internal/store/pause.go, and the stop records' operations in
// internal/store/pause_stops.go), its flag and its acts the pause service's (internal/pause), and
// what a machine does while the project is paused the supervisor's (internal/supervise/pause.go).
// What is the daemon's is what joins them:
//
//   - what runs after a pause or a resume commits (projectPause.Paused and projectPause.Resumed,
//     the service's Effects);
//   - the boot's read of the flag before any claim is restored, and its pass over the claims a
//     restart finds live while paused (supervision.start);
//   - the outbox's `pause_stop` executor (outbox.pauseStop);
//   - the flag the Kubernetes runtime's repository cache sweep reads, which keeps no cache while
//     the project is paused (pauseFlag, sandbox.Options.Paused).
//
// A pause ends each live role's session, keeping it (supervise.RequestEnd), and leaves the claim
// queued. It leaves the issue's pod as it is and arms nothing: no stored stop keeps a role down,
// and the resume starts what the project's desired state wants, as the boot does.

// pauseStopWait is how long a `pause_stop` row waits before it asks its claim again while the
// claim is in a turn (supervise.ErrInTurn), whose end the pause does not cut short. The end of the
// turn makes the row due at once (turnOver), so the pause stops the role at that end; the wait is
// the bound for a turn whose end no machine reports, such as one that ends while no daemon runs
// until the next boot asks again. It is bounded rather than the backoff's minute, so a turn of an
// hour asks six times and logs no warning a minute.
const pauseStopWait = 10 * time.Minute

// turnOverStopBound bounds turnOver's write, which runs on the goroutine that made the claim's
// decision, so a store that does not answer holds the claim's next decision no longer than this.
const turnOverStopBound = 30 * time.Second

// startPausedReason is the reason of the pause a boot under `start_paused` opens
// (openStartPause), which the operator ends with `legion project resume`.
const startPausedReason = "the daemon started with start_paused set"

// openStartPause opens the project's pause by the operator that `start_paused` asks for, where no
// pause stands. The boot calls it before the listing's reconcile, which is its first admission
// pass, and before any claim is restored, so a daemon on an empty database starts nothing until
// the operator's resume. A pause that stands already, whoever made it, is the one the boot keeps.
func (p *projectPause) openStartPause(ctx context.Context) error {
	_, err := p.service.Pause(ctx, store.PauseActor{Kind: store.PauseByOperator}, startPausedReason)
	if standing := (*store.AlreadyPausedError)(nil); errors.As(err, &standing) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open the pause start_paused asks for: %w", err)
	}
	return nil
}

// projectPause is the daemon's half of its project's pause: the service, which holds the flag and
// makes each act, and what the service hands the daemon to do (pause.Effects). It is built only
// with the workflow (run): a daemon with no workflow has no outbox to run a pause's stops, so it
// neither pauses nor reads a pause, and its machines are handed no flag (nil Deps.Paused, never
// paused).
type projectPause struct {
	service *pause.Service
	store   *store.Store
	// project is the project's Dispatch key ("LEGION"), the spelling of project_pauses and of the
	// issues table.
	project string
	now     func() time.Time
	log     *slog.Logger
	// workflow is the runtime this half belongs to, whose outbox lanes and admission pass the
	// resume wakes and applies. supervisor is set by openSupervision before any machine exists:
	// the catch-up reads its machines and the resume posts to them. The API, the only caller of
	// the service's acts and so of the Effects, is served after both are set.
	workflow   *workflowRuntime
	supervisor *supervisor
}

// newProjectPause builds the daemon's pause over st for cfg's project, and binds flag, the holder
// the Kubernetes runtime's repository cache sweep reads the pause through (pauseFlag), to the
// pause's flag; a daemon whose runtime keeps no repository cache hands it nil. Its flag reads no
// pause until the boot loads it (supervision.start).
func newProjectPause(cfg config.Config, st *store.Store, w *workflowRuntime, clock supervise.Clock, log *slog.Logger, flag *pauseFlag) (*projectPause, error) {
	p := &projectPause{store: st, project: cfg.Project, now: clock.Now, log: log, workflow: w}
	// The service reads the rows the pause holds and whether a controller is registered, and no
	// issue record, so it reads the store as it is (pause.Options.Records).
	var err error
	if p.service, err = pause.New(pause.Options{Store: st, Records: record.NewStore(), Project: cfg.Project,
		Effects: p, Log: log, Now: clock.Now}); err != nil {
		return nil, err
	}
	if flag != nil {
		flag.bind(p.service.Paused)
	}
	return p, nil
}

// pauseFlag is the seam between the Kubernetes runtime, which prepareSandbox builds before the
// workflow opens, and the pause's flag (pause.Service.Paused), which exists only once the pause is
// built with the workflow (newProjectPause): prepareSandbox makes one and hands its paused to the
// runtime (sandbox.Options.Paused), whose repository cache sweep keeps no cache while the project
// is paused, and the boot hands it to newProjectPause, which fills it the moment the pause is built
// (plan.pauseFlag, daemon.run). A holder nothing filled reads the project as running, as a daemon
// with no workflow, which has no pause, always runs.
//
// It is filled once, in the boot's own goroutine, before the runtime is built and so before any
// sweep reads it: there is nothing to lock, and nothing ever replaces what was filled.
type pauseFlag struct {
	read func() (int64, bool)
}

// bind gives the holder the pause service's flag.
func (f *pauseFlag) bind(read func() (int64, bool)) { f.read = read }

// paused is the runtime's Options.Paused: the open pause and true while the project is paused, 0
// and false while it runs or while nothing filled the holder.
func (f *pauseFlag) paused() (int64, bool) {
	if f.read == nil {
		return 0, false
	}
	return f.read()
}

// Paused is the catch-up once a pause has committed and the flag is set (pause.Effects): every
// live role of the project's machines that held stops (pausable, the controller's only under an
// operator's pause) and that the pause's
// transaction did not name — a launch that passed the gate before the flag was set, a claim the
// store held queued while its machine was already bringing it back — is asked to stop through
// the store, a stop row and a `pause_stop` row each (store.Store.AskPauseStops), so a restart
// keeps the ask. Then the lifecycle lane of every stop's row is woken, under the row's own key
// (pause.StopKey), so the stops run now rather than at the next sweep. The catch-up's line and the
// wakes of the rows it queued are the hook of its commit. A failed ask is logged: the gate still
// holds every launch, and the next boot's pass asks what this one could not.
//
// It reads each claim's published view (supervise.Machine.View), never Machine.Claim, which would
// hold the catch-up for a launch's whole start in the runtime. A launch that passed the gate before
// the flag was set and whose first write was published before this read is read launching and
// asked to stop. One whose first write was not published yet is read as the claim stood before it.
// A claim that stood gone (supervise.Claim.Gone) is asked nothing: its launch checks the pause
// again after its first write, which comes after this read and so after the flag was set, and the
// pause's gate holds it there (supervise's launchTries). A claim that stood queued (a spawn) or
// live (a relaunch) reads not gone and is asked to stop, as any live role is.
func (p *projectPause) Paused(ctx context.Context, held store.Pause, asked []store.PauseStopClaim) {
	named := make(map[claim.Token]bool, len(asked))
	lanes := map[string]bool{}
	for _, stop := range asked {
		named[stop.Claim], lanes[pause.StopKey(held, stop.Issue)] = true, true
	}
	var missed []store.PauseStopClaim
	for _, m := range p.supervisor.supervised() {
		c := m.Published()
		if named[c.Token] || !pausable(c, held) {
			continue
		}
		missed = append(missed, pauseStopClaimOf(c))
	}
	if len(missed) > 0 {
		if err := store.Transact(ctx, p.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			caught, err := p.store.AskPauseStops(ctx, held.ID, missed, p.now().UTC(), pause.StopRow)
			if err != nil || len(caught) == 0 {
				return err
			}
			pg.OnCommit(ctx, func() {
				p.log.Info("pause: the catch-up asked the stop of live roles the pause's transaction did not name",
					"pause", held.ID, "claims", stopTokens(caught))
				for _, stop := range caught {
					p.workflow.wakeOutbox(pause.StopKey(held, stop.Issue), record.OutboxKindSupervise)
				}
			})
			return nil
		}); err != nil {
			p.log.Error("pause: could not ask the stop of the live roles the pause's transaction did not name; the gate holds their launches, and the next boot asks them",
				"pause", held.ID, "claims", stopTokens(missed), "error", err)
		}
	}
	for key := range lanes {
		p.workflow.wakeOutbox(key, record.OutboxKindSupervise)
	}
}

// Resumed is what follows a resume's commit once the flag is cleared (pause.Effects), in its
// order: every machine of the project is posted the end of the pause (supervise.ResumePause),
// which lets a launch its gate held go on and sends the task the claim holds where it may now go;
// the resume's fact is applied (applyResumePass), whose workflow handler queues the start of each
// queued owner of an open step in a running tree, as the boot does (workflow's projectResumed),
// and whose admission handler runs one pass; and every outbox lane of the project with a row is
// woken, so the starts just queued and the rows the pause held run now (outbox.wakeUnfinished).
// No record of what the pause stopped decides what starts. Every launch goes through the wake
// pacing.
func (p *projectPause) Resumed(ctx context.Context, ended store.Pause) {
	for _, m := range p.supervisor.supervised() {
		token := m.Published().Token
		p.supervisor.post(token, supervise.ResumePause{Claim: token, Pause: ended.ID})
	}
	p.applyResumePass(ctx, ended, fmt.Sprintf("project-resumed:%s:%d", p.project, ended.ID))
	if r := p.workflow.outboxWake.Load(); r != nil {
		r.wakeUnfinished(ctx)
	}
}

// applyResumePass applies the resume's fact through the workflow's handlers and admission.
func (p *projectPause) applyResumePass(ctx context.Context, ended store.Pause, eventID string) {
	w := p.workflow
	if _, err := intake.ApplyFact(ctx, w.pool, "pause", eventID, intake.ProjectResumed{Pause: ended.ID}, w.handlers...); err != nil {
		p.log.Error("pause: the resume's fact failed; the next admission pass promotes the line",
			"pause", ended.ID, "error", err)
	}
}

// askBootStops is the boot's pass while the project is paused: once every
// claim is restored, each live claim of the project that the open pause stops (the controller's
// under an operator's pause alone) and has asked no stop of — a role an earlier daemon launched before the pause reached it, or whose stop
// it never queued — is asked to stop (store.Store.AskLivePauseStops). Its rows run once the
// outbox's boot sweep starts the lanes, and the relaunches and the stale-plugin pass of this boot
// meet the gate meanwhile, so the boot launches nothing the pause holds.
//
// The stops the pause still waits on are asked again at once as well (store.Store.ExpeditePauseStops):
// a stop its claim answered in a turn waits on its row's bounded retry, up to pauseStopWait out,
// and that turn may have ended while no daemon ran.
//
// Each of the two writes logs what it did as the hook of its own commit, and runs on a bound of its
// own, the context claimCall makes for it of ctx (plan.claimCall at boot).
func (p *projectPause) askBootStops(ctx context.Context, open store.Pause, claimCall func(context.Context, string) (context.Context, context.CancelFunc)) error {
	at := p.now().UTC()
	asking, endAsking := claimCall(ctx, askLivePauseStopsCall)
	err := store.Transact(asking, p.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		asked, err := p.store.AskLivePauseStops(ctx, open.ID, at, pause.StopRow)
		if err != nil || len(asked) == 0 {
			return err
		}
		pg.OnCommit(ctx, func() {
			p.log.Info("pause: the boot asked the stop of the live roles the project's pause has not stopped",
				"pause", open.ID, "claims", stopTokens(asked))
		})
		return nil
	})
	endAsking()
	if err != nil {
		return err
	}
	expediting, endExpediting := claimCall(ctx, expeditePauseStopsCall)
	defer endExpediting()
	return store.Transact(expediting, p.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		again, err := p.store.ExpeditePauseStops(ctx, open.ID, at)
		if err != nil || again == 0 {
			return err
		}
		pg.OnCommit(ctx, func() {
			p.log.Info("pause: the boot asks again, at once, the stops the project's pause still waits on", "pause", open.ID, "stops", again)
		})
		return nil
	})
}

// pausable is whether held stops c: a claim that is not gone (supervise.Claim.Gone) and is not
// the controller's, unless held holds the controller too (store.Pause.HoldsController: an
// operator's pause). The store's liveClaimsOf reads the same rule.
func pausable(c supervise.Claim, held store.Pause) bool {
	return !c.Gone() && (held.HoldsController() || !claim.IsController(c.Role, c.Issue, c.Tree))
}

// stopTokens is the claims of stops, for a log line.
func stopTokens(stops []store.PauseStopClaim) []string {
	tokens := make([]string, len(stops))
	for i, stop := range stops {
		tokens[i] = string(stop.Claim)
	}
	return tokens
}

// pauseStopClaimOf is c as a pause's stop names it (store.PauseStopClaim).
func pauseStopClaimOf(c supervise.Claim) store.PauseStopClaim {
	return store.PauseStopClaim{Claim: c.Token, Tree: c.Tree, Issue: c.Issue, Role: c.Role, Generation: c.Generation}
}

// turnOver is the machines' word that a claim's turn is over (supervise.Deps.TurnOver), told the
// claim's identity alone. Where the project's pause holds the claim — any open pause, the
// controller's claim only under one that holds the controller too (pausable) — the pause's
// `pause_stop` row of the claim, which waits on its bounded retry since the claim answered its stop
// in that turn (supervise.ErrInTurn, pauseStopWait), is made due at once
// (store.Store.ExpeditePauseStopOf) and its lane woken, so the pause stops the role at the end of
// its turn, and a turn the agent starts after the pause puts the stop off no later than that
// turn's end. A claim whose stop has run, or that the pause asked no stop of, has no row waiting,
// and nothing moves. Nor does a row whose run holds it now, its due moment already past: that run
// reads the claim's turn again once its retry stands (pauseStopInTurn). The row is made due by
// the wall clock, which is the clock the outbox judges a row due by (newOutbox's now) and the one
// the row's wait was set on. A write that fails is logged, and the row asks again at its retry.
func (p *projectPause) turnOver(c supervise.TurnOverClaim) {
	paused := p.service.Paused
	if claim.IsController(c.Role, c.Issue, c.Tree) {
		paused = p.service.ControllerPaused
	}
	id, open := paused()
	if !open || id == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(pg.Worker(p.supervisor.ctx, pg.ClassSupervise), turnOverStopBound)
	defer cancel()
	stop := store.PauseStopClaim{Claim: c.Token, Tree: c.Tree, Issue: c.Issue, Role: c.Role, Generation: c.Generation}
	moved, err := p.store.ExpeditePauseStopOf(ctx, id, stop, time.Now().UTC(), pause.StopRow)
	if err != nil {
		p.log.Error("pause: could not ask the stop of a claim again at the end of its turn; its row asks again at its retry",
			"pause", id, "claim", c.Token, "error", err)
		return
	}
	if !moved {
		return
	}
	p.log.Info(pauseStopAskedAtTurnEndLine, "pause", id, "claim", c.Token, "issue", c.Issue)
	p.workflow.wakeOutbox(pause.StopKey(store.Pause{ID: id, Project: p.project}, c.Issue), record.OutboxKindSupervise)
}

// pauseStopAskedAtTurnEndLine is the line turnOver writes once it has made a claim's stop due.
const pauseStopAskedAtTurnEndLine = "pause: the claim's turn is over; the pause asks its stop again now"

// pauseStop is the `pause_stop` executor: one role's stop for one pause. A row whose
// pause has ended finishes without acting, since the resume ended what it asked. Otherwise the
// claim's session is ended for that pause, keeping it (supervise.RequestEnd with the pause's id),
// and the row ends the pause's stop row with what the claim answers:
//
//   - nil: the claim is ended, and the stop row ends by what the claim holds now
//     (pauseStopAnswered); an end that landed after its pause's resume is followed by that
//     resume's start pass again (resumeAfterALateEnd);
//   - the pause has ended (supervise.ErrPauseEnded): the resume committed after this row read its
//     pause open and before the machine decided the end, so nothing was ended, and the row
//     finishes without acting, as a row that reads its pause ended does;
//   - in a turn (supervise.ErrInTurn): the turn runs on, and the row asks again once the turn is
//     over (turnOver, and pauseStopInTurn for a turn that ends while this run holds the row), or
//     after pauseStopWait where no machine reports that end;
//   - no machine at all: the stop row ends `failed`.
//
// A claim that runs nothing already (claimToStop) is asked nothing, and its stop row ends by what
// it holds (pauseStopAnswered).
//
// The claim is the row's claim (record.SuperviseRequest.ClaimOf): the claim it names, else its
// role's own token, on the claim's issue (SuperviseRequest.ClaimIssue), which on a row keyed by the
// project is the issue its payload names (pause.StopKey). Each line the executor writes names the
// claim's issue.
func (r *outbox) pauseStop(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) error {
	if r.trees == nil {
		return errors.New("pause stop executor has no store")
	}
	issue := payload.ClaimIssue(row.Issue)
	held, err := r.trees.PauseByID(ctx, payload.Pause)
	if err != nil {
		return err
	}
	if held.Ended() {
		r.pauseStopEnded(row, issue, payload.Role, held.ID)
		return nil
	}
	// The controller's claim, which an operator's pause stops, has no issue and so no slot; its
	// token is the project's controller token.
	token := claim.ControllerToken(r.project)
	if payload.Role != claim.RoleController {
		if token, err = payload.ClaimOf(r.project, issue); err != nil {
			return fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
		}
	}
	machine, release, found, err := r.supervisor.MachineOf(ctx, token)
	if err != nil {
		return fmt.Errorf("read claim %s for pause %d: %w", token, held.ID, err)
	}
	if !found {
		return r.endPauseStop(ctx, row, issue, held, token, store.PauseStopFailed, "the daemon supervises no claim of the role")
	}
	defer release()
	// The read before the stop is claimToStop's. The read after it is the published view
	// (supervise.Machine.View), which never waits: what the end's own decision left.
	if c, stoppable := claimToStop(machine); !stoppable {
		return r.pauseStopAnswered(ctx, row, held, c)
	}
	err = machine.Handle(ctx, supervise.RequestEnd{Claim: token, Reason: payload.Reason, Pause: held.ID})
	switch {
	case err == nil:
		ended := machine.View().Claim
		r.resumeAfterALateEnd(ctx, held.ID, ended)
		return r.pauseStopAnswered(ctx, row, held, ended)
	case errors.Is(err, supervise.ErrPauseEnded):
		r.pauseStopEnded(row, issue, payload.Role, held.ID)
		return nil
	case errors.Is(err, supervise.ErrInTurn):
		return &pauseStopInTurn{
			error: wait.Until(r.now().UTC().Add(pauseStopWait),
				fmt.Sprintf("pause %d's stop of %s waits for the claim's turn to end", held.ID, token)),
			recheck: func(ctx context.Context) { r.askStopAgainOnceTurnOver(ctx, row, held.ID, token, machine) },
		}
	default:
		return fmt.Errorf("stop claim %s for pause %d: %w", token, held.ID, err)
	}
}

// pauseStopInTurn is the wait of a `pause_stop` row whose claim answered that it is in a turn
// (supervise.ErrInTurn), with what the row's run does once that wait's retry has committed
// (settle, retryFollowUp). The turn can end between the claim's answer and that commit: its end's
// word (turnOver) then finds the row held by this run, its due moment already past, and moves
// nothing, and the retry writes pauseStopWait out over it. So the run reads the claim's turn again
// once the retry stands (askStopAgainOnceTurnOver). A turn that ends after that read is one whose
// word finds the row free and makes it due itself.
type pauseStopInTurn struct {
	error
	recheck func(ctx context.Context)
}

func (w *pauseStopInTurn) Unwrap() error { return w.error }

func (w *pauseStopInTurn) afterRetry(ctx context.Context) { w.recheck(ctx) }

// askStopAgainOnceTurnOver makes row, the `pause_stop` row of pause whose claim token answered in
// its turn, due at once where machine reads that turn over by now (supervise.Machine.InTurn,
// written before the turn's end tells turnOver), and wakes its lane, by the outbox's clock as the
// retry it follows was written. A claim still in its turn, or in a new one, is left to that turn's
// end. A write that fails is logged, and the row asks again at its retry.
func (r *outbox) askStopAgainOnceTurnOver(ctx context.Context, row record.OutboxRow, pause int64, token claim.Token, machine *supervise.Machine) {
	if machine.InTurn() {
		return
	}
	var moved bool
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		moved, err = r.records.ExpediteOutbox(ctx, tx, row, r.now().UTC())
		return err
	}); err != nil {
		r.log.Error("outbox pause stop could not ask its claim again once its turn was over; it asks again at its retry",
			"row", row.ID, "issue", row.Issue, "pause", pause, "claim", token, "error", err)
		return
	}
	if !moved {
		return
	}
	r.log.Info(pauseStopAskedAtTurnEndLine, "pause", pause, "claim", token, "issue", row.Issue, "row", row.ID)
	r.wake(row.Issue, row.Kind)
}

// pauseStopEnded logs a `pause_stop` row that finishes without acting because its pause has ended:
// read ended by the row, or found ended by the machine that decided the end. issue is the claim's.
func (r *outbox) pauseStopEnded(row record.OutboxRow, issue string, role claim.Role, pause int64) {
	r.log.Info("outbox pause stop finished without acting: its pause has ended", "row", row.ID, "issue", issue,
		"role", role, "pause", pause)
}

// resumeAfterALateEnd runs the resume's start pass again for c, a claim a pause's end has just
// left queued, where that pause has ended by now. The end was decided while the pause stood, and
// its runtime call ran across the resume (supervise's endSession; supervise's
// TestAResumeWhileAPausesEndRuntimeCallRunsStillEndsTheSession), so the resume's pass
// (workflow's projectResumed) read the claim still running and queued no start of it, and the
// claim would stand queued with nothing to start it. The pass runs under an event of this end of
// its own, so it is applied once for it, and starts c as it starts every queued owner of an open
// step in a running tree; a start the resume already covers gets no second (workflow.StartFor).
// The project's lanes are woken after it, as Resumed wakes them.
func (r *outbox) resumeAfterALateEnd(ctx context.Context, pauseID int64, c supervise.Claim) {
	if c.State != supervise.StateQueued {
		return
	}
	now, err := r.trees.PauseByID(ctx, pauseID)
	if err != nil {
		r.log.Error("outbox pause stop could not read its pause after the end; the next resume or boot starts the claim",
			"pause", pauseID, "claim", c.Token, "error", err)
		return
	}
	if !now.Ended() {
		return
	}
	eventID := fmt.Sprintf("project-resumed:%s:%d:late:%s", r.project, pauseID, c.Token)
	if _, err := intake.ApplyFact(ctx, r.pool, "pause", eventID, intake.ProjectResumed{Pause: pauseID}, r.handlers...); err != nil {
		r.log.Error("outbox pause stop could not start a claim its end left queued after the resume; the next boot starts it",
			"pause", pauseID, "claim", c.Token, "error", err)
		return
	}
	r.log.Info("outbox pause stop's end landed after its pause's resume; the resume's start pass ran again for the claim",
		"pause", pauseID, "claim", c.Token, "issue", c.Issue)
	r.wakeUnfinished(ctx)
}

// pauseStopAnswered ends the pause's stop row of a claim by what the claim holds now: `stopped`
// for a queued claim, which runs nothing and has no launch under way (one the pause ended, or one
// whose start the pause holds), `failed` for a failed one. A claim that runs again by then is asked
// again after pauseStopWait.
func (r *outbox) pauseStopAnswered(ctx context.Context, row record.OutboxRow, held store.Pause, c supervise.Claim) error {
	switch {
	case c.State == supervise.StateFailed:
		return r.endPauseStop(ctx, row, c.Issue, held, c.Token, store.PauseStopFailed, "the claim has failed")
	case c.State != supervise.StateQueued:
		return wait.Until(r.now().UTC().Add(pauseStopWait),
			fmt.Sprintf("pause %d's stop of %s was answered while the claim is %s", held.ID, c.Token, c.State))
	default:
		return r.endPauseStop(ctx, row, c.Issue, held, c.Token, store.PauseStopStopped,
			"the claim runs nothing and no launch is under way")
	}
}

// endPauseStop ends held's open stop of token, a claim of issue, as end, logging why where one was
// open, as the hook of the end's commit: none is open once a resume cancelled it.
func (r *outbox) endPauseStop(ctx context.Context, row record.OutboxRow, issue string, held store.Pause, token claim.Token, end store.PauseStopEnd, why string) error {
	return store.Transact(ctx, r.trees.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		ended, err := r.trees.EndPauseStop(ctx, held.ID, token, end, r.now().UTC())
		if err != nil || !ended {
			return err
		}
		pg.OnCommit(ctx, func() {
			r.log.Info("outbox pause stop ended its stop row", "row", row.ID, "issue", issue, "claim", string(token),
				"pause", held.ID, "end", string(end), "why", why)
		})
		return nil
	})
}
