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
//   - the stop transaction a machine's pause suspension ends in (projectPause.stopped,
//     supervise.Deps.PauseStopped);
//   - what runs after a pause or a resume commits (projectPause.Paused and projectPause.Resumed,
//     the service's Effects);
//   - the boot's read of the flag before any claim is restored, and its pass over the claims a
//     restart finds live while paused (supervision.start);
//   - the outbox's `pause_stop` executor (outbox.pauseStop);
//   - the flag the Kubernetes runtime's repository cache sweep reads, which keeps no cache while
//     the project is paused (pauseFlag, sandbox.Options.Paused).
//
// A pause stops each live role's process and keeps its session, as the daemon's own suspension
// (supervise.SuspendedByDaemon). It leaves the issue's pod as it is and arms nothing: the resume
// starts each claim the pause stopped whose issue still stands in the workflow.

// pauseStopWait is how long a `pause_stop` row waits before it asks its claim again while the
// claim holds the stop for its turn or its launch (ErrSuspendHeld), or a launch whose outcome is
// uncertain stands. The wait is bounded rather than the backoff's minute, so a turn of an hour
// asks six times and logs no warning a minute; what ends it sooner is the stop
// transaction, which makes the row due at once when it records the claim stopped
// (store.ExpeditePauseStopRowsTx) and wakes its lane.
const pauseStopWait = 10 * time.Minute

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

// stopped is the stop transaction (supervise.Deps.PauseStopped): the claim write a pause's
// suspension ends in, with the pause's records, in one store transaction, whose context carries
// the machine's claim-write deadline. In order:
//
//   - the issue's lock (store.LockIssueForPause), so two stops of one issue's roles run one after
//     another; then the row of the suspension's pause for share (store.LockPauseTx), open or
//     ended, so a resume of it waits; and where that pause has ended, the project's open pause for
//     share too (store.LockOpenPauseTx), taken before anything is written so a later pause's
//     resume waits for this transaction rather than meeting it halfway;
//   - the claim, and its pending delivery where it holds one, as the plain write writes them
//     (store.PutClaimTx, store.PutClaimAndDeliveryTx);
//   - the stop's record, with the launch the machine says the role is owed
//     (store.RecordPauseStoppedTx); then the claim's `pause_stop` rows made due at once
//     (store.ExpeditePauseStopRowsTx), so a stop that waited for this turn's end ends now. Once
//     the transaction commits, the lifecycle lane of each row it made due is woken, under the
//     row's own key (pause.StopKey).
//
// A stop that commits after its pause has ended, with no later pause open, stopped a role the
// resume did not see stopped: the machine decided it while the resume's transaction was in flight,
// with the flag still set, and this transaction waited on the pause's row until the resume
// committed. Once it commits, the resume's start of the claims the pause stopped runs again
// (resumeLateStop). A stop under a later open pause is left to that pause's resume.
//
// It is safe to make again: the machine owes a stop whose commit's answer was lost and makes it
// again with its next claim write, store.RecordPauseStoppedTx keeps one record of it, and a resume
// by rule of a claim that already runs does nothing. It writes no log line of the stop itself:
// the machine writes supervise.PauseRoleStoppedMessage once it lands.
func (p *projectPause) stopped(ctx context.Context, c supervise.Claim, stop supervise.PauseStop) error {
	at := p.now().UTC()
	if err := store.Transact(ctx, p.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		made, err := p.stopTx(ctx, tx, c, stop, at)
		if err != nil {
			return err
		}
<<<<<<< ours
		pg.OnCommit(ctx, func() { p.stopCommitted(c, stop, made) })
||||||| base
		store.OnCommit(ctx, func() { p.stopCommitted(c, stop, made) })
=======
		store.OnCommit(ctx, func() { p.stopCommitted(c.Token, made) })
>>>>>>> theirs
		return nil
	}); err != nil {
		return fmt.Errorf("write %s stopped for pause %d: %w", c.Token, stop.Pause, err)
	}
	return nil
}

// pauseStopMade is what one stop transaction wrote that its caller acts on once it commits: the
// keys of the claim's `pause_stop` rows it made due (expedited), whose lanes are woken, and the
// stop's pause where it had ended with no later pause open (ended), nil otherwise.
type pauseStopMade struct {
	expedited []string
	ended     *store.Pause
}

// stopCommitted is what a committed stop transaction of token owes (pauseStopMade). It runs inside
// the machine's decision, so the late stop's resume reads the store on a goroutine of its own.
func (p *projectPause) stopCommitted(token claim.Token, made pauseStopMade) {
	for _, key := range made.expedited {
		p.workflow.wakeOutbox(key, record.OutboxKindSupervise)
	}
	if made.ended != nil {
		go p.resumeLateStop(*made.ended, token)
	}
}

// stopTx is stopped's transaction.
func (p *projectPause) stopTx(ctx context.Context, tx pgx.Tx, c supervise.Claim, stop supervise.PauseStop, at time.Time) (pauseStopMade, error) {
	var made pauseStopMade
	if err := store.LockIssueForPause(ctx, tx, c.Issue); err != nil {
		return made, err
	}
	held, err := store.LockPauseTx(ctx, tx, stop.Pause)
	if err != nil {
		return made, err
	}
	later := false
	if held.Ended() {
		if _, later, err = store.LockOpenPauseTx(ctx, tx, held.Project); err != nil {
			return made, err
		}
	}
	if c.Pending != nil {
		err = p.store.PutClaimAndDeliveryTx(ctx, tx, supervise.StoredClaim(c), *c.Pending)
	} else {
		err = p.store.PutClaimTx(ctx, tx, c)
	}
	if err != nil {
		return made, err
	}
	if _, err := store.RecordPauseStoppedTx(ctx, tx, held, pauseStopClaimOf(c), at, stop.LaunchOwed); err != nil {
		return made, err
	}
	if made.expedited, err = store.ExpeditePauseStopRowsTx(ctx, tx, p.project, c.Issue, c.Role, at); err != nil {
		return made, err
	}
	if c.State == supervise.StateSuspended && held.Ended() && !later {
		made.ended = &held
	}
	return made, nil
}

<<<<<<< ours
// pauseStopRefused types err as the stop's own records refused in Go (supervise.RulePauseStop)
// where it is one of the two refusals a read or a write of the stop's transaction makes in Go and
// meets again for as long as the rows hold what they hold: a stored issue record no daemon can act
// on (record.ErrIssueUnreadable) and an outbox row keyed by another project's issue
// (claim.ErrKeyOfAnotherProject). The claim write the stop ends then reads it as refused
// (supervise's rule), and errors.Is still finds the sentinel through it. Every other error is
// returned as it is, for the rule to read: a failure of the database is owed.
func pauseStopRefused(err error) error {
	if errors.Is(err, record.ErrIssueUnreadable) || errors.Is(err, claim.ErrKeyOfAnotherProject) {
		return &supervise.RowRefusedError{Rule: supervise.RulePauseStop, Err: err}
	}
	return err
}

// wakeLetOut is supervise.Deps.WakeLetOut (decision 14): the moment a launch of the claim token
// stops waiting for the wake pacing — the pacer's let-out of its place, an operator's request that
// runs it now, or the end of a wait that no let-out ended — becomes the stuck clock of its role's
// open resume, and that clock runs from it (store.Store.SetResumeClock, which never moves a clock
// back), so a launch that waited its turn in a long queue is not warned stuck for the wait. The
// machine calls it inside its decision, so the write runs on a goroutine of its own
// (writeResumeClock).
func (p *projectPause) wakeLetOut(token claim.Token, issue string, role claim.Role, at time.Time) {
	p.writeResumeClock(token, issue, role, "start the stuck clock of its resume", func(ctx context.Context) error {
		_, err := p.store.SetResumeClock(ctx, p.token, issue, token, at)
		return err
	})
}

// wakeQueued is supervise.Deps.WakeQueued: a paced launch of the claim token has begun to wait in
// the wake pacing's queue, and the stuck clock of its role's open resume stops until the wait ends
// (store.Store.SetResumeQueued, wakeLetOut). A place in the queue has no moment until the pacer
// lets it out, so there is no moment to set the clock to while it waits
// (dispatch://INFRA-5682 R1).
func (p *projectPause) wakeQueued(token claim.Token, issue string, role claim.Role) {
	p.writeResumeClock(token, issue, role, "stop the stuck clock of its resume", func(ctx context.Context) error {
		return p.store.SetResumeQueued(ctx, p.token, issue, token)
	})
}

// writeResumeClock makes one write of the stuck clock of the open resume of issue's role, the
// claim token's, on a goroutine of its own under a hold mark of its own, as podResume's stamp is
// made: the machine calls from inside its decision. The writes of one claim are made in the
// order the machine asked for them (clockWrites), and a write that fails is made again until it
// lands or the daemon stops (writeAgainUntilMade). Both are for the stop: a start lost, or made
// before the stop it follows, would leave the clock stopped, and a resume whose clock is stopped
// is passed over by the stuck warning and the stranded report. The next daemon starts every clock
// this one left stopped (startStoppedResumeClocks).
func (p *projectPause) writeResumeClock(token claim.Token, issue string, role claim.Role, what string, write func(context.Context) error) {
	if issue == "" || role == claim.RoleController {
		return
	}
	done := make(chan struct{})
	p.clockMu.Lock()
	if p.clockWrites == nil {
		p.clockWrites = make(map[claim.Token]chan struct{})
	}
	before := p.clockWrites[token]
	p.clockWrites[token] = done
	p.clockMu.Unlock()
	go func() {
		defer func() {
			p.clockMu.Lock()
			if p.clockWrites[token] == done {
				delete(p.clockWrites, token)
			}
			p.clockMu.Unlock()
			close(done)
		}()
		if before != nil {
			<-before
		}
		bounded := func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), readyReleaseTimeout)
			defer cancel()
			return write(ctx)
		}
		retry := cmp.Or(p.retry, wakeWriteRetry)
		failed := func(err error) {
			p.log.Warn("wake: could not "+what+"; trying again", "claim", token, "in", retry, "error", err)
		}
		if err := bounded(p.ctx); err != nil && p.ctx.Err() == nil {
			failed(err)
			writeAgainUntilMade(p.ctx, retry, bounded, failed)
		}
	}()
}

// startStoppedResumeClocks starts, at the boot, the stuck clock of every open resume the previous
// daemon left stopped for a launch waiting in its pacing's queue (store.Store.StartQueuedResumeClocks).
// That queue went with that daemon, so none of those launches waits in one now. It runs before a
// claim is restored, so a machine that parks one of those launches again stops its clock again
// after this (wakeQueued), and a resume whose launch this boot does not raise again is not left
// with a clock that never runs.
func (p *projectPause) startStoppedResumeClocks(ctx context.Context) error {
	started, err := p.store.StartQueuedResumeClocks(ctx, p.token, p.now())
	if err != nil {
		return err
	}
	if started > 0 {
		p.log.Info("wake: started the stuck clocks the previous daemon left stopped for launches waiting in its pacing", "resumes", started)
	}
	return nil
||||||| base
// pauseStopRefused types err as the stop's own records refused in Go (supervise.RulePauseStop)
// where it is one of the two refusals a read or a write of the stop's transaction makes in Go and
// meets again for as long as the rows hold what they hold: a stored issue record no daemon can act
// on (record.ErrIssueUnreadable) and an outbox row keyed by another project's issue
// (claim.ErrKeyOfAnotherProject). The claim write the stop ends then reads it as refused
// (supervise's rule), and errors.Is still finds the sentinel through it. Every other error is
// returned as it is, for the rule to read: a failure of the database is owed.
func pauseStopRefused(err error) error {
	if errors.Is(err, record.ErrIssueUnreadable) || errors.Is(err, claim.ErrKeyOfAnotherProject) {
		return &supervise.RowRefusedError{Rule: supervise.RulePauseStop, Err: err}
	}
	return err
}

// wakeLetOut is supervise.Deps.WakeLetOut (decision 14): the moment a launch of the claim token
// stops waiting for the wake pacing — the pacer's let-out of its place, an operator's request that
// runs it now, or the end of a wait that no let-out ended — becomes the stuck clock of its role's
// open resume, and that clock runs from it (store.Store.SetResumeClock, which never moves a clock
// back), so a launch that waited its turn in a long queue is not warned stuck for the wait. The
// machine calls it inside its decision, so the write runs on a goroutine of its own
// (writeResumeClock).
func (p *projectPause) wakeLetOut(token claim.Token, issue string, role claim.Role, at time.Time) {
	p.writeResumeClock(token, issue, role, "start the stuck clock of its resume", func(ctx context.Context) error {
		_, err := p.store.SetResumeClock(ctx, p.token, issue, token, at)
		return err
	})
}

// wakeQueued is supervise.Deps.WakeQueued: a paced launch of the claim token has begun to wait in
// the wake pacing's queue, and the stuck clock of its role's open resume stops until the wait ends
// (store.Store.SetResumeQueued, wakeLetOut). A place in the queue has no moment until the pacer
// lets it out, so there is no moment to set the clock to while it waits
// (dispatch://INFRA-5682 R1).
func (p *projectPause) wakeQueued(token claim.Token, issue string, role claim.Role) {
	p.writeResumeClock(token, issue, role, "stop the stuck clock of its resume", func(ctx context.Context) error {
		return p.store.SetResumeQueued(ctx, p.token, issue, token)
	})
}

// writeResumeClock makes one write of the stuck clock of the open resume of issue's role, the
// claim token's, on a goroutine of its own under a hold mark of its own, as podResume's stamp is
// made: the machine calls from inside its decision. The writes of one claim are made in the
// order the machine asked for them (clockWrites), and a write that fails is made again until it
// lands or the daemon stops (writeAgainUntilMade). Both are for the stop: a start lost, or made
// before the stop it follows, would leave the clock stopped, and a resume whose clock is stopped
// is passed over by the stuck warning and the stranded report. The next daemon starts every clock
// this one left stopped (startStoppedResumeClocks).
func (p *projectPause) writeResumeClock(token claim.Token, issue string, role claim.Role, what string, write func(context.Context) error) {
	if issue == "" || role == claim.RoleController {
		return
	}
	done := make(chan struct{})
	p.clockMu.Lock()
	if p.clockWrites == nil {
		p.clockWrites = make(map[claim.Token]chan struct{})
	}
	before := p.clockWrites[token]
	p.clockWrites[token] = done
	p.clockMu.Unlock()
	go func() {
		defer func() {
			p.clockMu.Lock()
			if p.clockWrites[token] == done {
				delete(p.clockWrites, token)
			}
			p.clockMu.Unlock()
			close(done)
		}()
		if before != nil {
			<-before
		}
		bounded := func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(store.ForConcurrentWorker(ctx), readyReleaseTimeout)
			defer cancel()
			return write(ctx)
		}
		retry := cmp.Or(p.retry, wakeWriteRetry)
		failed := func(err error) {
			p.log.Warn("wake: could not "+what+"; trying again", "claim", token, "in", retry, "error", err)
		}
		if err := bounded(p.ctx); err != nil && p.ctx.Err() == nil {
			failed(err)
			writeAgainUntilMade(p.ctx, retry, bounded, failed)
		}
	}()
}

// startStoppedResumeClocks starts, at the boot, the stuck clock of every open resume the previous
// daemon left stopped for a launch waiting in its pacing's queue (store.Store.StartQueuedResumeClocks).
// That queue went with that daemon, so none of those launches waits in one now. It runs before a
// claim is restored, so a machine that parks one of those launches again stops its clock again
// after this (wakeQueued), and a resume whose launch this boot does not raise again is not left
// with a clock that never runs.
func (p *projectPause) startStoppedResumeClocks(ctx context.Context) error {
	started, err := p.store.StartQueuedResumeClocks(ctx, p.token, p.now())
	if err != nil {
		return err
	}
	if started > 0 {
		p.log.Info("wake: started the stuck clocks the previous daemon left stopped for launches waiting in its pacing", "resumes", started)
	}
	return nil
=======
// resumeLateStop runs ended's resume again for token, a claim whose stop committed after ended's
// resume read the stopped claims (stopped), under a bound of its own: the resume's fact under an
// event of that late stop, so it is applied once for it (applyResumePass), and the resume by rule
// of the claims the pause stopped (resumeStoppedClaims).
func (p *projectPause) resumeLateStop(ended store.Pause, token claim.Token) {
	ctx, cancel := context.WithTimeout(store.ForConcurrentWorker(context.Background()), readyReleaseTimeout)
	defer cancel()
	p.applyResumePass(ctx, ended, fmt.Sprintf("project-resumed:%s:%d:late:%s", p.project, ended.ID, token))
	p.resumeStoppedClaims(ctx, ended)
>>>>>>> theirs
}

// Paused is the catch-up once a pause has committed and the flag is set (pause.Effects): every
// live role of the project's machines but the controller's that the pause's
// transaction did not name — a launch that passed the gate before the flag was set, a claim the
// store held suspended while its machine was already bringing it back — is asked to stop through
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
// A claim that stood suspended, failed or retired reads gone and is asked nothing: its launch
// checks the pause again after its first write, which comes after this read and so after the flag
// was set, and the pause's gate holds it there (supervise's launchTries). A claim that stood
// queued (a spawn) or live (a relaunch) reads not gone and is asked to stop, as any live role is.
func (p *projectPause) Paused(ctx context.Context, held store.Pause, asked []store.PauseStopClaim) {
	named := make(map[claim.Token]bool, len(asked))
	lanes := map[string]bool{}
	for _, stop := range asked {
		named[stop.Claim], lanes[pause.StopKey(held, stop.Issue)] = true, true
	}
	var missed []store.PauseStopClaim
	for _, m := range p.supervisor.supervised() {
		c := m.Published()
		if named[c.Token] || !pausable(c) {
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
// which drops a hold of that pause, lets a launch its gate held go on and sends the task the claim
// holds where it may now go; the resume's fact is applied (applyResumePass), whose workflow handler
// queues the start of each claim the pause stopped that owns its issue's phase, on that phase's
// work, and whose admission handler runs one pass; each claim the pause stopped is resumed by rule
// where its issue still stands in the workflow, an operator's spawn among them, whose launch no
// start row can carry (resumeStoppedClaims); and every outbox lane of the project with a row is
// woken, so the starts just queued and the rows the pause held run now (outbox.wakeUnfinished).
// Every launch goes through the wake pacing, which paces every resume of the rule.
func (p *projectPause) Resumed(ctx context.Context, ended store.Pause) {
	for _, m := range p.supervisor.supervised() {
		token := m.Published().Token
		p.supervisor.post(token, supervise.ResumePause{Claim: token, Pause: ended.ID})
	}
	p.applyResumePass(ctx, ended, fmt.Sprintf("project-resumed:%s:%d", p.project, ended.ID))
	p.resumeStoppedClaims(ctx, ended)
	if r := p.workflow.outboxWake.Load(); r != nil {
		r.wakeUnfinished(ctx)
	}
}

// resumeStoppedClaims resumes each claim the pause stopped that still stands suspended by it,
// provided its issue remains in the workflow, or it is an operator's spawn owing a launch.
func (p *projectPause) resumeStoppedClaims(ctx context.Context, ended store.Pause) {
	stopped, err := p.store.PauseStoppedClaims(ctx, ended, record.OutOfWorkflowStatuses)
	if err != nil {
		p.log.Error("pause: the resume could not read the claims the pause stopped; each stays suspended until an operator's task or fresh session starts it",
			"pause", ended.ID, "error", err)
		return
	}
	for _, token := range stopped {
		p.supervisor.post(token, supervise.RequestRuleResume{Claim: token,
			Reason: fmt.Sprintf("the project's resume: pause %d stopped it", ended.ID)})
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
// claim is restored, each live claim of the project but the controller's that the open pause has
// asked no stop of — a role an earlier daemon launched before the pause reached it, or whose stop
// it never queued — is asked to stop (store.Store.AskLivePauseStops). Its rows run once the
// outbox's boot sweep starts the lanes, and the relaunches and the stale-plugin pass of this boot
// meet the gate meanwhile, so the boot launches nothing but the controller.
//
// The stops the pause still waits on are asked again at once as well (store.Store.ExpeditePauseStops):
// a stop its claim held for a turn waits on its row's bounded retry, up to pauseStopWait out, and
// the hold itself was in the stopped daemon's memory. Left to that wait, the restarted machine
// holds no suspension, so a turn that ends inside it leaves the role idle and unstopped until the
// row comes due (a restart holds the stop again).
//
// Each of the two writes logs what it did as the hook of its own commit.
func (p *projectPause) askBootStops(ctx context.Context, open store.Pause) error {
	at := p.now().UTC()
	if err := store.Transact(ctx, p.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		asked, err := p.store.AskLivePauseStops(ctx, open.ID, at, pause.StopRow)
		if err != nil || len(asked) == 0 {
			return err
		}
		pg.OnCommit(ctx, func() {
			p.log.Info("pause: the boot asked the stop of the live roles the project's pause has not stopped",
				"pause", open.ID, "claims", stopTokens(asked))
		})
		return nil
	}); err != nil {
		return err
	}
	return store.Transact(ctx, p.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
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

// pausable is whether a pause stops c: a live claim — not gone (supervise.Claim.Gone: suspended,
// failed or retired) — that is not the controller's, which the pause never stops (store's
// liveClaimsOf reads the same rule).
func pausable(c supervise.Claim) bool {
	return !c.Gone() && !claim.IsController(c.Role, c.Issue, c.Tree)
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

// pauseStop is the `pause_stop` executor: one role's stop for one pause. A row whose
// pause has ended finishes without acting, since the resume ended what it asked. Otherwise the
// claim's machine is asked to suspend for the pause (RequestSuspend, By daemon, the pause's id,
// no deadline), and the row ends the pause's stop row with what the claim answers:
//
//   - suspended: the claim is stopped. A stop the pause's suspension made has ended its stop row
//     already, through the stop transaction (projectPause.stopped); a stop row still open is ended
//     `taken_over`, since something else stopped the claim first (pauseStopAnswered);
//   - the pause has ended (supervise.ErrPauseEnded): the resume committed after this row read its
//     pause open and before the machine decided the stop, so nothing was stopped, and the row
//     finishes without acting, as a row that reads its pause ended does;
//   - held for the agent's turn or its launch (supervise.ErrSuspendHeld): the row asks again after
//     pauseStopWait, or as soon as the stop transaction records the claim stopped and makes the
//     row due;
//   - refused as not registered: a queued claim runs nothing and has no launch under way, and the
//     pause holds the start row that would launch it, so its stop row ends `stopped` with no
//     launch owed; a launch whose outcome is uncertain asks again after the same wait, since the
//     boot's relaunch of it meets the pause's gate, whose stop ends the stop row through the stop
//     transaction;
//   - failed or retired, or no machine at all: the stop row ends `failed`.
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
	token, err := payload.ClaimOf(r.project, issue)
	if err != nil {
		return fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
	}
	machine, found := r.supervisor.Machine(token)
	if !found {
		return r.endPauseStop(ctx, row, issue, held, token, store.PauseStopFailed, "the daemon supervises no claim of the role")
	}
	// The read before the stop is claimToStop's. The read after it is the published view
	// (supervise.Machine.View), which never waits: what the stop's own decision left.
	if _, stoppable := claimToStop(machine); !stoppable {
		return r.endPauseStop(ctx, row, issue, held, token, store.PauseStopFailed, "the claim has failed or retired")
	}
	err = machine.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Pause: held.ID, Reason: payload.Reason})
	var refused *supervise.RefusedError
	switch {
	case err == nil:
		return r.pauseStopAnswered(ctx, row, held, machine.View().Claim)
	case errors.Is(err, supervise.ErrPauseEnded):
		r.pauseStopEnded(row, issue, payload.Role, held.ID)
		return nil
	case errors.Is(err, supervise.ErrSuspendHeld):
		return wait.Until(r.now().UTC().Add(pauseStopWait),
			fmt.Sprintf("pause %d's stop of %s is held for the claim's turn or its launch", held.ID, token))
	case errors.As(err, &refused) && refused.State == supervise.StateQueued:
		return r.endPauseStop(ctx, row, issue, held, token, store.PauseStopStopped,
			"the claim is queued: no process runs, no launch is under way, and the pause holds the start that would launch it")
	case errors.As(err, &refused) && refused.State == supervise.StateLaunchUncertain:
		return wait.Until(r.now().UTC().Add(pauseStopWait),
			fmt.Sprintf("pause %d's stop of %s waits for the relaunch of its uncertain launch, which the pause's gate stops", held.ID, token))
	default:
		return fmt.Errorf("stop claim %s for pause %d: %w", token, held.ID, err)
	}
}

// pauseStopEnded logs a `pause_stop` row that finishes without acting because its pause has ended:
// read ended by the row, or found ended by the machine that decided the stop. issue is the
// claim's.
func (r *outbox) pauseStopEnded(row record.OutboxRow, issue string, role claim.Role, pause int64) {
	r.log.Info("outbox pause stop finished without acting: its pause has ended", "row", row.ID, "issue", issue,
		"role", role, "pause", pause)
}

// pauseStopAnswered ends the pause's stop row of a claim that answered its stop with nil, by what
// the claim holds now. A suspended claim's stop row is ended `taken_over` where it is still open:
// one this pause's own suspension stopped was ended by its stop transaction, so what is left open
// was stopped first by a park, a close, the operator or an earlier pause's late stop — or by this
// pause's suspension whose write the machine still owes, whose stop transaction then records the
// stop (store.RecordPauseStoppedTx) when it lands.
func (r *outbox) pauseStopAnswered(ctx context.Context, row record.OutboxRow, held store.Pause, c supervise.Claim) error {
	switch {
	case supervise.FailedOrRetired(c.State):
		return r.endPauseStop(ctx, row, c.Issue, held, c.Token, store.PauseStopFailed, "the claim has failed or retired")
	case c.State != supervise.StateSuspended:
		return wait.Until(r.now().UTC().Add(pauseStopWait),
			fmt.Sprintf("pause %d's stop of %s was answered while the claim is %s", held.ID, c.Token, c.State))
	default:
		return r.endPauseStop(ctx, row, c.Issue, held, c.Token, store.PauseStopTakenOver,
			fmt.Sprintf("a suspension by %s stopped the claim first", c.SuspendedBy))
	}
}

// endPauseStop ends held's open stop of token, a claim of issue, as end, logging why where one was
// open, as the hook of the end's commit: none is open once the stop transaction recorded the stop,
// or once a resume cancelled it.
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
