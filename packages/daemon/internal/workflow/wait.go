package workflow

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func StandingWait(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token) (record.Run, bool, error) {
	run, found, err := records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, token)
	if err != nil || !found || run.Wait == nil || run.Wait.EndedAt != nil {
		return record.Run{}, false, err
	}
	cause, err := record.WaitEndCause(ctx, records, tx, issue, run)
	return run, cause == "" && err == nil, err
}

func endRunWait(ctx context.Context, tx pgx.Tx, records record.Store, run record.Run, cause, by string, at time.Time) (bool, error) {
	if run.Wait == nil || run.Wait.EndedAt != nil {
		return false, nil
	}
	ended, err := records.EndRunWait(ctx, tx, run.Ref, run.Wait.ID, cause, by, at)
	if err != nil || !ended {
		return ended, err
	}
	pg.OnCommit(ctx, func() {
		slog.Info("wait: ended", "issue", run.Ref.Issue(), "task", run.Ref.Task().String(),
			"attempt", run.Ref.Starts(), "claim", run.Claim, "wait", run.Wait.ID, "cause", cause, "ended_by", by)
	})
	return true, nil
}

func (e *Engine) waitDeclared(ctx context.Context, tx pgx.Tx, fact intake.WaitDeclared) (intake.Result, error) {
	refused := func(code, text string) (intake.Result, error) {
		e.logOnCommit(ctx, "wait: refused", "claim", fact.Claim, "wait", fact.ID, "code", code, "reason", text)
		status := 400
		if code == "WAIT_NOT_OPEN_PHASE" {
			status = 409
		}
		return intake.Result{Refusal: &intake.Refusal{Status: status, Code: code, Message: text + "; nothing was recorded"}}, nil
	}
	if strings.TrimSpace(fact.WaitingOn) == "" {
		return refused("WAIT_TEXT_REQUIRED", "waitingOn must say what you wait for")
	}
	if fact.WakeAt.Sub(fact.At) > wait.MaxWaitAhead {
		return refused("WAIT_TOO_FAR", "wakeAt must be at most 24 hours after the declaration")
	}
	run, found, err := e.store.Run(ctx, tx, fact.Run)
	if err != nil {
		return intake.Result{}, err
	}
	if !found || run.Claim != fact.Claim || run.Role == claim.RoleArchitect {
		return refused("WAIT_NOT_OPEN_PHASE", "this claim does not work that open phase run")
	}
	issue, err := e.store.Issue(ctx, tx, run.Ref.Issue())
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil {
		return refused("WAIT_NOT_OPEN_PHASE", "the issue is no longer recorded")
	}
	session, _, err := e.store.ClaimSession(ctx, tx, run.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	if session == "" || session != fact.Session {
		return refused("WAIT_NOT_OPEN_PHASE", "the claim runs another session")
	}
	if cause, err := record.WaitEndCause(ctx, e.store, tx, *issue, run); err != nil {
		return intake.Result{}, err
	} else if cause != "" && cause != "fresh session" {
		return refused("WAIT_NOT_OPEN_PHASE", cause)
	}
	if _, err := endRunWait(ctx, tx, e.store, run, "replaced", "declaration:"+fact.ID, fact.At); err != nil {
		return intake.Result{}, err
	}
	wait := record.RunWait{ID: fact.ID, WaitingOn: strings.TrimSpace(fact.WaitingOn), WakeAt: fact.WakeAt,
		DeclaredAt: fact.At, Session: fact.Session, TakenEntry: fact.TakenEntry, TakenDelivery: fact.TakenDelivery}
	rows, err := blockers.Load(ctx, tx, e.store, issue.Project, []string{issue.Key})
	if err != nil {
		return intake.Result{}, err
	}
	if blocking := blockers.Unfinished(rows, issue.Key); len(blocking) > 0 {
		wait.Blockers = blocking
	}
	if err := e.store.PutRunWait(ctx, tx, run.Ref, fact.Claim, wait); err != nil {
		return intake.Result{}, err
	}
	due := wait.WakeAt
	if due.Before(fact.At) {
		due = fact.At
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.WaitDue{ID: wait.ID}, due); err != nil {
		return intake.Result{}, err
	}
	run.Wait = &wait
	e.logOnCommit(ctx, "wait: declared", "issue", issue.Key, "task", run.Ref.Task().String(), "attempt", run.Ref.Starts(),
		"claim", run.Claim, "wait", wait.ID, "wake_at", wait.WakeAt, "blockers", wait.Blockers,
		"taken_entry", wait.TakenEntry, "taken_delivery", wait.TakenDelivery)
	return intake.Result{Wait: &run}, nil
}

func (e *Engine) waitNews(ctx context.Context, tx pgx.Tx, fact intake.WaitNews) (intake.Result, error) {
	run, found, err := e.store.RunOfClaimWait(ctx, tx, fact.Issue, fact.Claim, fact.ID)
	if err != nil || !found {
		return intake.Result{}, err
	}
	if run.Wait == nil || run.Wait.Session != fact.Session {
		return intake.Result{}, nil
	}
	ended, err := endRunWait(ctx, tx, e.store, run, "news reached the session", "news:"+fact.ID, e.now())
	return intake.Result{WaitEnded: ended}, err
}

func (e *Engine) waitDue(ctx context.Context, tx pgx.Tx, fact intake.WaitDue) (intake.Result, error) {
	run, found, err := e.store.RunOfWait(ctx, tx, fact.Issue, fact.ID)
	if err != nil || !found || run.Wait == nil || run.Wait.EndedAt != nil {
		return intake.Result{}, err
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	cause, err := record.WaitEndCause(ctx, e.store, tx, *issue, run)
	if err != nil {
		return intake.Result{}, err
	}
	if cause != "" {
		_, err := endRunWait(ctx, tx, e.store, run, cause, "wait-due:"+fact.ID, e.now())
		return intake.Result{}, err
	}
	if e.now().Before(run.Wait.WakeAt) {
		return intake.Result{}, fmt.Errorf("wait %s is not due until %s", fact.ID, run.Wait.WakeAt)
	}
	stopped, err := store.ClaimStopKeepsWait(ctx, tx, run.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	if stopped {
		return intake.Result{}, wait.Routine(wait.Errorf("the time of wait %s came, and the wait stands while the stop of %s holds", fact.ID, run.Claim))
	}
	return intake.Result{}, e.endDueWait(ctx, tx, issue, run)
}

func (e *Engine) endDueWait(ctx context.Context, tx pgx.Tx, issue *record.Issue, run record.Run) error {
	ended, err := endRunWait(ctx, tx, e.store, run, record.WaitTimeCame, "wait-due:"+run.Wait.ID, e.now())
	if err != nil || !ended {
		return err
	}
	text := fmt.Sprintf("The time of your wait %s came.\nYou waited on this: %s\nContinue the work as it stands. If you must wait more, declare a new wait.", run.Wait.ID, run.Wait.WaitingOn)
	return e.wakeFromWait(ctx, tx, issue, run, text)
}

// endDueWaitBeforeStart ends a wait that a stop of its claim kept past its time, once a start that ends the stop is queued.
// The wait's own row of the outbox would look again only after its next delay, and the start can wait for that.
func (e *Engine) endDueWaitBeforeStart(ctx context.Context, tx pgx.Tx, issue *record.Issue, run record.Run) (bool, error) {
	if e.now().Before(run.Wait.WakeAt) {
		return false, nil
	}
	if stopped, err := store.ClaimStopHolds(ctx, tx, run.Claim); err != nil || !stopped {
		return false, err
	}
	if keeps, err := store.ClaimStopKeepsWait(ctx, tx, run.Claim); err != nil || keeps {
		return false, err
	}
	if pause, found, err := store.OpenOrLastPauseTx(ctx, tx, e.cfg.Project); err != nil || found && !pause.Ended() {
		return false, err
	}
	return true, e.endDueWait(ctx, tx, issue, run)
}

func (e *Engine) wakeFromWait(ctx context.Context, tx pgx.Tx, issue *record.Issue, run record.Run, text string) error {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, run.Role, run.Claim)
	if err != nil {
		return err
	}
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree,
		Role: run.Role, Claim: named, Generation: issue.Generation, Task: text, WaitID: run.Wait.ID}
	if run.Branch != claim.IssueBranch(issue.Key) {
		start.Branch = run.Branch
	}
	if retro, err := record.RetroOfNoPhase(ctx, e.store, tx, run); err != nil {
		return err
	} else if retro {
		start.RetroRun = run.Ref.Generation()
	}
	return e.enqueue(ctx, tx, issue.Key, start)
}

type blockedWait struct {
	issue *record.Issue
	run   record.Run
}

func (e *Engine) endFinishedBlockerWaits(ctx context.Context, tx pgx.Tx, waits []blockedWait) (ended bool, err error) {
	if len(waits) == 0 {
		return false, nil
	}
	keys := make([]string, len(waits))
	for i, wait := range waits {
		keys[i] = wait.issue.Key
	}
	rows, err := blockers.Load(ctx, tx, e.store, e.cfg.Project, keys)
	if err != nil {
		return false, err
	}
	finished := slices.DeleteFunc(waits, func(wait blockedWait) bool {
		return slices.ContainsFunc(blockers.Unfinished(rows, wait.issue.Key), func(blocker string) bool {
			return slices.Contains(wait.run.Wait.Blockers, blocker)
		})
	})
	if len(finished) == 0 {
		return false, nil
	}
	if pause, found, err := store.OpenOrLastPauseTx(ctx, tx, e.cfg.Project); err != nil || found && !pause.Ended() {
		return false, err
	}
	for _, wait := range finished {
		stopped, err := store.ClaimStopKeepsWait(ctx, tx, wait.run.Claim)
		if err != nil {
			return ended, err
		}
		if stopped {
			// The wait stands. The fact that queues a start after the stop comes here again (SettleFact).
			continue
		}
		now, err := endRunWait(ctx, tx, e.store, wait.run, record.WaitBlockersFinished, "blockers:"+wait.run.Wait.ID, e.now())
		if err != nil {
			return ended, err
		}
		if !now {
			continue
		}
		ended = true
		text := fmt.Sprintf("Every issue that blocked yours when you declared your wait %s is done or no longer blocks it: %s.\n"+
			"You waited on this: %s\nContinue the work as it stands. If you must wait more, declare a new wait.",
			wait.run.Wait.ID, strings.Join(wait.run.Wait.Blockers, ", "), wait.run.Wait.WaitingOn)
		if err := e.wakeFromWait(ctx, tx, wait.issue, wait.run, text); err != nil {
			return ended, err
		}
	}
	return ended, nil
}

type WaitReconciler struct{ Engine *Engine }

func (r WaitReconciler) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func (r WaitReconciler) OpenFact(ctx context.Context) context.Context { return ctx }

func (r WaitReconciler) SettleFact(ctx context.Context, tx pgx.Tx) error {
	_, err := r.EndWaits(ctx, tx)
	return err
}

// EndWaits ends each declared wait of the project that no longer stands, and says whether it ended one.
func (r WaitReconciler) EndWaits(ctx context.Context, tx pgx.Tx) (bool, error) {
	runs, err := r.Engine.store.WaitingRuns(ctx, tx, r.Engine.cfg.Project)
	if err != nil {
		return false, err
	}
	causes, issues, err := r.Engine.store.WaitEndCauses(ctx, tx, r.Engine.cfg.Project, runs)
	if err != nil {
		return false, err
	}
	endedOne := false
	var blocked []blockedWait
	for _, run := range runs {
		var ended bool
		if cause := causes[run.Ref]; cause != "" {
			ended, err = endRunWait(ctx, tx, r.Engine.store, run, cause, "fact settlement", r.Engine.now())
		} else if ended, err = r.Engine.endDueWaitBeforeStart(ctx, tx, issues[run.Ref.Issue()], run); err == nil && !ended && len(run.Wait.Blockers) > 0 {
			blocked = append(blocked, blockedWait{issue: issues[run.Ref.Issue()], run: run})
		}
		if err != nil {
			return endedOne, err
		}
		endedOne = endedOne || ended
	}
	ended, err := r.Engine.endFinishedBlockerWaits(ctx, tx, blocked)
	return endedOne || ended, err
}

func HandsNoNewWork(wait record.RunWait, entry int64, resume, interrupted bool) bool {
	return resume && entry == 0 || interrupted || entry != 0 && entry <= wait.TakenEntry
}

func (e *Engine) WaitHoldsSend(ctx context.Context, tx pgx.Tx, c supervise.Claim, d supervise.Delivery) (string, bool, error) {
	issue, err := e.store.Issue(ctx, tx, c.Issue)
	if err != nil || issue == nil {
		return "", false, err
	}
	run, stands, err := StandingWait(ctx, e.store, tx, *issue, c.Token)
	if err != nil || !stands {
		return "", false, err
	}
	taken := run.Wait.TakenDelivery != "" && d.ID == run.Wait.TakenDelivery
	return run.Wait.ID, d.Relaunch() || taken || HandsNoNewWork(*run.Wait, d.Entry, false, d.Interrupted), nil
}

func (e *Engine) EndWaitAtSend(ctx context.Context, tx pgx.Tx, c supervise.Claim, d supervise.Delivery, id string) error {
	run, found, err := e.store.RunOfWait(ctx, tx, c.Issue, id)
	if err != nil || !found || run.Claim != c.Token {
		return err
	}
	_, err = endRunWait(ctx, tx, e.store, run, "new work: delivery "+d.ID, "send:"+d.ID, e.now())
	return err
}

func (e *Engine) WaitTaskCurrent(ctx context.Context, tx pgx.Tx, c supervise.Claim, id string) (bool, error) {
	run, found, err := e.store.RunOfWait(ctx, tx, c.Issue, id)
	if err != nil || !found || run.Wait == nil || run.Claim != c.Token || run.Wait.Session != c.Session || !record.WaitEndWakes(run.Wait.EndCause) {
		return false, err
	}
	issue, err := e.store.Issue(ctx, tx, c.Issue)
	if err != nil || issue == nil {
		return false, err
	}
	cause, err := record.WaitEndCause(ctx, e.store, tx, *issue, run)
	return cause == "" && err == nil, err
}

func endWaitForStart(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, start record.SuperviseRequest, at time.Time) error {
	if start.Op != "start" || start.Task == "" || start.Role == claim.RoleArchitect || start.WaitID != "" {
		return nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	token, err := start.ClaimOf(project, issue.Key)
	if err != nil {
		return err
	}
	run, found, err := records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, token)
	if err != nil || !found || run.Wait == nil || run.Wait.EndedAt != nil {
		return err
	}
	if start.Generation != 0 && start.Generation != run.Ref.Generation() {
		return nil
	}
	if !start.News && HandsNoNewWork(*run.Wait, start.Entry, start.ResumeTask, false) {
		return nil
	}
	_, err = endRunWait(ctx, tx, records, run, "new work queued", "start", at)
	return err
}
