package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const pauseStopWait = 10 * time.Minute

type projectPause struct {
	ctx         context.Context
	service     *pause.Service
	store       *store.Store
	records     projectRecords
	pods        *store.PodRecords
	project     string
	token       string
	backstop    time.Duration
	now         func() time.Time
	log         *slog.Logger
	workflow    *workflowRuntime
	supervisor  *supervisor
	clockMu     sync.Mutex
	clockWrites map[claim.Token]chan struct{}
	retry       time.Duration
}

func newProjectPause(ctx context.Context, cfg config.Config, st *store.Store, token string, w *workflowRuntime, clock supervise.Clock, log *slog.Logger,
	flag *pauseFlag) (*projectPause, error) {
	pods, err := st.PodRecordsOf(cfg.Project)
	if err != nil {
		return nil, err
	}
	p := &projectPause{ctx: ctx, store: st, records: projectRecords{Store: record.NewStore(), project: cfg.Project}, pods: pods, project: cfg.Project,
		token: token, backstop: releaseBackstop(cfg), now: clock.Now, log: log, workflow: w}
	if p.service, err = pause.New(pause.Options{Store: st, Records: record.NewStore(), Project: cfg.Project, Config: cfg,
		Effects: p, Log: log, Now: clock.Now}); err != nil {
		return nil, err
	}
	if flag != nil {
		flag.bind(p.service.Paused)
	}
	return p, nil
}

type pauseFlag struct {
	read func() (int64, bool)
}

func (f *pauseFlag) bind(read func() (int64, bool)) { f.read = read }

func (f *pauseFlag) paused() (int64, bool) {
	if f.read == nil {
		return 0, false
	}
	return f.read()
}

func releaseBackstop(cfg config.Config) time.Duration {
	release, ok := idleRelease(cfg)
	if !ok {
		return 0
	}
	return release.Backstop()
}

func (p *projectPause) stopped(ctx context.Context, c supervise.Claim, stop supervise.PauseStop) error {
	at := p.now().UTC()
	if err := store.Transact(ctx, p.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		made, err := p.stopTx(ctx, tx, c, stop, at)
		if err != nil {
			return err
		}
		pg.OnCommit(ctx, func() { p.stopCommitted(c, stop, made) })
		return nil
	}); err != nil {
		return fmt.Errorf("write %s stopped for pause %d: %w", c.Token, stop.Pause, err)
	}
	return nil
}

func (p *projectPause) stopCommitted(c supervise.Claim, stop supervise.PauseStop, made pauseStopMade) {
	if made.started {
		p.workflow.wakeOutbox(c.Issue, record.OutboxKindSupervise)
	}
	for _, key := range made.expedited {
		p.workflow.wakeOutbox(key, record.OutboxKindSupervise)
	}
	if made.released != 0 {
		p.log.Info(pause.HeldRowReleasedMessage, "pause", stop.Pause, "row", made.released, "kind", string(record.OutboxKindSupervise),
			"issue", c.Issue, "claim", string(c.Token))
	}
	if made.resume {
		p.resumeOwedSpawn(c.Token, stop.Pause)
	}
}

type pauseStopMade struct {
	started   bool
	released  int64
	expedited []string
	resume    bool
}

func (p *projectPause) stopTx(ctx context.Context, tx pgx.Tx, c supervise.Claim, stop supervise.PauseStop, at time.Time) (pauseStopMade, error) {
	var made pauseStopMade
	if err := p.pods.LockReleaseMark(ctx, tx, c.Issue); err != nil {
		return made, err
	}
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
	afterResume := c.Released() && held.Ended() && !later
	owed := stop.LaunchOwed || afterResume
	rec := store.PauseStopRecord{Pause: held, Stop: pauseStopClaimOf(c), At: at, LaunchOwed: owed, PodUID: stop.PodUID}
	var issue *record.Issue
	if c.State == supervise.StateSuspended {
		rec.HoldPod = !held.Ended()
		if !rec.HoldPod {
			live, err := store.IssueHasLiveRoleTx(ctx, tx, p.token, c.Issue)
			if err != nil {
				return made, err
			}
			rec.HoldPod = !live
		}
		if issue, err = p.records.Issue(ctx, tx, c.Issue); err != nil {
			return made, pauseStopRefused(err)
		}
		if !owed && issue != nil && p.backstop > 0 && slices.ContainsFunc(issue.Running, issue.TakesWork) {
			_, verdict, err := getsBackstop(ctx, p.records, tx, *issue, c)
			if err != nil {
				return made, err
			}
			if verdict == backstopArmed {
				rec.Backstop = &store.PodWakeBackstop{Project: p.token, Issue: c.Issue, Claim: c.Token, Role: c.Role, ArmedAt: at, DueAt: at.Add(p.backstop)}
			}
		}
	}
	first, err := store.RecordPauseStopTx(ctx, tx, rec)
	if err != nil {
		return made, err
	}
	if made.expedited, err = store.ExpeditePauseStopRowsTx(ctx, tx, p.project, c.Issue, c.Role, at); err != nil {
		return made, err
	}
	if c.State != supervise.StateSuspended {
		return made, nil
	}
	if first {
		if _, err := store.CloseRoleOpenResumeTx(ctx, tx, p.token, c.Issue, c.Token, at); err != nil {
			return made, err
		}
	}
	if issue == nil {
		made.resume = afterResume
		return made, nil
	}
	if !owed {
		return made, nil
	}
	taken, err := p.pods.TakePodWake(ctx, tx, c.Issue, c.Token, c.Role, pods.WakePause, at, held.ID)
	if err != nil || !taken {
		return made, err
	}
	wake := workflow.PauseWakeRow(*issue, c.Role, held.ID)
	if wake.Claim, err = record.SuperviseClaimNamed(p.token, c.Issue, c.Role, c.Token); err != nil {
		return made, &supervise.RowRefusedError{Rule: supervise.RulePauseStop, Err: err}
	}
	wake.AfterSignOff = c.Role == claim.RoleMerger && c.SignOffMarked()
	row, err := record.NewOutboxRow(c.Issue, wake, at)
	if err != nil {
		return made, &supervise.RowRefusedError{Rule: supervise.RulePauseStop, Err: err}
	}
	id, err := p.records.EnqueueID(ctx, tx, row)
	if err != nil {
		return made, pauseStopRefused(err)
	}
	made.started = true
	if held.Ended() && !later {
		made.released = id
	}
	return made, nil
}

func pauseStopRefused(err error) error {
	if errors.Is(err, record.ErrIssueUnreadable) || errors.Is(err, claim.ErrKeyOfAnotherProject) {
		return &supervise.RowRefusedError{Rule: supervise.RulePauseStop, Err: err}
	}
	return err
}

func (p *projectPause) wakeLetOut(token claim.Token, issue string, role claim.Role, at time.Time) {
	p.writeResumeClock(token, issue, role, "start the stuck clock of its resume", func(ctx context.Context) error {
		_, err := p.store.SetResumeClock(ctx, p.token, issue, token, at)
		return err
	})
}

func (p *projectPause) wakeQueued(token claim.Token, issue string, role claim.Role) {
	p.writeResumeClock(token, issue, role, "stop the stuck clock of its resume", func(ctx context.Context) error {
		return p.store.SetResumeQueued(ctx, p.token, issue, token)
	})
}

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

func (p *projectPause) startStoppedResumeClocks(ctx context.Context) error {
	started, err := p.store.StartQueuedResumeClocks(ctx, p.token, p.now())
	if err != nil {
		return err
	}
	if started > 0 {
		p.log.Info("wake: started the stuck clocks the previous daemon left stopped for launches waiting in its pacing", "resumes", started)
	}
	return nil
}

// Paused is the catch-up once a pause has committed and the flag is set (pause.Effects, decision
// 3): every live role of the project's machines but the controller's that the pause's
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

// Resumed is what follows a resume's commit once the flag is cleared (pause.Effects, decision 22),
// in its order: every machine of the project is posted the end of the pause
// (supervise.ResumePause), which drops a hold of that pause, lets a launch its gate held into the
// wake pacing and sends the task the claim holds where it may now go; each operator's spawn the
// pause stopped owing a launch is resumed by rule (resumeOwedSpawns); the hold of each pod with a
// live role ends (endLiveHolds); every outbox lane of the project with a row is woken, so the rows
// the pause held run now (outbox.wakeUnfinished); and one admission pass is applied
// (applyResumePass). Every launch goes through the pacing: each held row launches its role when
// it runs, and an operator's spawn, whose launch no row can carry, is launched by the rule's
// resume, which the pacing paces as it paces every resume of the rule.
func (p *projectPause) Resumed(ctx context.Context, ended store.Pause) {
	for _, m := range p.supervisor.supervised() {
		token := m.Published().Token
		p.supervisor.post(token, supervise.ResumePause{Claim: token, Pause: ended.ID})
	}
	p.resumeOwedSpawns(ctx, ended)
	p.endLiveHolds(ctx, ended)
	if r := p.workflow.outboxWake.Load(); r != nil {
		r.wakeUnfinished(ctx)
	}
	p.applyResumePass(ctx, ended)
}

func (p *projectPause) resumeOwedSpawns(ctx context.Context, ended store.Pause) {
	owed, err := p.store.OwedLaunchesWithNoIssueRecord(ctx, ended)
	if err != nil {
		p.log.Error("pause: the resume could not read the operator's spawns the pause stopped owing a launch; each stays suspended until the operator resumes it",
			"pause", ended.ID, "error", err)
		return
	}
	for _, token := range owed {
		p.resumeOwedSpawn(token, ended.ID)
	}
}

func (p *projectPause) resumeOwedSpawn(token claim.Token, pause int64) {
	p.supervisor.post(token, supervise.RequestRuleResume{Claim: token,
		Reason: fmt.Sprintf("the project's resume: pause %d stopped it with a launch owed, and its issue has no record a start row could carry", pause)})
}

func (p *projectPause) applyResumePass(ctx context.Context, ended store.Pause) {
	w := p.workflow
	eventID := fmt.Sprintf("project-resumed:%s:%d", p.project, ended.ID)
	if _, err := intake.ApplyFact(ctx, w.pool, "pause", eventID, intake.ProjectResumed{}, w.handlers...); err != nil {
		p.log.Error("pause: the resume's admission pass failed; the next admission pass promotes the line",
			"pause", ended.ID, "error", err)
	}
}

func (p *projectPause) endLiveHolds(ctx context.Context, ended store.Pause) {
	holds, err := p.store.OpenPausePodHolds(ctx, p.project)
	if err != nil {
		p.log.Error("pause: the resume could not read the held pods; each hold stays until a role of its pod becomes ready or something takes the pod",
			"pause", ended.ID, "error", err)
		return
	}
	for _, hold := range holds {
		released, err := p.store.EndLivePausePodHold(ctx, p.token, hold.Issue, store.PausePodHoldResumed, p.now().UTC())
		switch {
		case err != nil:
			p.log.Error("pause: the resume could not end a pod's hold; it stays until a role of the pod becomes ready or something takes the pod",
				"pause", ended.ID, "issue", hold.Issue, "held_by", hold.Pause, "error", err)
		case released:
			p.log.Info("pause: the resume ended a pod's hold; a role of the pod is live",
				"pause", ended.ID, "issue", hold.Issue, "held_by", hold.Pause)
		}
	}
}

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

func pausable(c supervise.Claim) bool {
	return !c.Gone() && !claim.IsController(c.Role, c.Issue, c.Tree)
}

func stopTokens(stops []store.PauseStopClaim) []string {
	tokens := make([]string, len(stops))
	for i, stop := range stops {
		tokens[i] = string(stop.Claim)
	}
	return tokens
}

func pauseStopClaimOf(c supervise.Claim) store.PauseStopClaim {
	return store.PauseStopClaim{Claim: c.Token, Tree: c.Tree, Issue: c.Issue, Role: c.Role, Generation: c.Generation}
}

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
	machine, release, found, err := r.supervisor.MachineOf(ctx, token)
	if err != nil {
		return fmt.Errorf("read claim %s for pause %d: %w", token, held.ID, err)
	}
	if !found {
		return r.endPauseStop(ctx, row, issue, held, token, store.PauseStopFailed, "the daemon supervises no claim of the role")
	}
	defer release()
	if _, stoppable := claimToStop(machine); !stoppable {
		return r.endPauseStop(ctx, row, issue, held, token, store.PauseStopFailed, "the claim has failed or retired")
	}
	err = machine.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByReleased, Pause: held.ID, Reason: payload.Reason})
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

func (r *outbox) pauseStopEnded(row record.OutboxRow, issue string, role claim.Role, pause int64) {
	r.log.Info("outbox pause stop finished without acting: its pause has ended", "row", row.ID, "issue", issue,
		"role", role, "pause", pause)
}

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
