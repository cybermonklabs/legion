package workflow

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Every deployment takes a wake time at most this far after the daemon's declaration stamp, the
// bound inclusive. A wake time under a minute ahead is taken, and so is one at or before the
// declaration: its timer is due at the declaration, so its time comes at once (waitDeclared).
const MaxWaitAhead = 24 * time.Hour

// StandingWait reads the declaration of the claim's current stored run. Session replacement,
// task holds and run ends take effect immediately, before a reconciler records their cause.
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
	if fact.WakeAt.Sub(fact.At) > MaxWaitAhead {
		return refused("WAIT_TOO_FAR", "wakeAt must be at most 24 hours after the declaration")
	}
	wait := record.RunWait{ID: fact.ID, WaitingOn: strings.TrimSpace(fact.WaitingOn), WakeAt: fact.WakeAt,
		DeclaredAt: fact.At, Session: fact.Session, TakenEntry: fact.TakenEntry, TakenDelivery: fact.TakenDelivery}
	if fact.ArchitectIssue != "" {
		owner, err := e.declareArchitectWait(ctx, tx, fact.ArchitectIssue, fact.Claim, wait)
		if err != nil {
			return intake.Result{}, err
		}
		if owner == nil {
			return refused("WAIT_NOT_OPEN_PHASE", "this session is not the architect of an open issue")
		}
		return intake.Result{ArchitectWait: owner}, nil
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
	if err := e.store.PutRunWait(ctx, tx, run.Ref, fact.Claim, wait); err != nil {
		return intake.Result{}, err
	}
	if err := e.queueWaitTime(ctx, tx, issue.Key, wait); err != nil {
		return intake.Result{}, err
	}
	run.Wait = &wait
	e.logOnCommit(ctx, "wait: declared", "issue", issue.Key, "task", run.Ref.Task().String(), "attempt", run.Ref.Starts(),
		"claim", run.Claim, "wait", wait.ID, "wake_at", wait.WakeAt, "taken_entry", wait.TakenEntry, "taken_delivery", wait.TakenDelivery)
	return intake.Result{Wait: &run}, nil
}

func (e *Engine) queueWaitTime(ctx context.Context, tx pgx.Tx, issue string, wait record.RunWait) error {
	// A time that had already passed is due at declaration.
	due := wait.WakeAt
	if due.Before(wait.DeclaredAt) {
		due = wait.DeclaredAt
	}
	return e.enqueueAt(ctx, tx, issue, record.WaitDue{ID: wait.ID}, due)
}

// waitNews reads the wait the news names by the reporting claim and the whole id together, so the
// news of one claim never reads another claim's wait, whatever either id holds.
func (e *Engine) waitNews(ctx context.Context, tx pgx.Tx, fact intake.WaitNews) (intake.Result, error) {
	run, found, err := e.store.RunOfClaimWait(ctx, tx, fact.Issue, fact.Claim, fact.ID)
	if err != nil {
		return intake.Result{}, err
	}
	if !found {
		return e.architectWaitNews(ctx, tx, fact)
	}
	if run.Wait == nil || run.Wait.Session != fact.Session {
		return intake.Result{}, nil
	}
	ended, err := endRunWait(ctx, tx, e.store, run, "news reached the session", "news:"+fact.ID, e.now())
	return intake.Result{WaitEnded: ended}, err
}

func (e *Engine) waitDue(ctx context.Context, tx pgx.Tx, fact intake.WaitDue) (intake.Result, error) {
	run, found, err := e.store.RunOfWait(ctx, tx, fact.Issue, fact.ID)
	if err != nil {
		return intake.Result{}, err
	}
	if !found {
		return intake.Result{}, e.architectWaitDue(ctx, tx, fact)
	}
	if run.Wait == nil || run.Wait.EndedAt != nil {
		return intake.Result{}, nil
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
	ended, err := endRunWait(ctx, tx, e.store, run, "its time came", "wait-due:"+fact.ID, e.now())
	if err != nil || !ended {
		return intake.Result{}, err
	}
	return intake.Result{}, e.wakeDeclaredWait(ctx, tx, issue, run.Claim, run.Role, *run.Wait, &run)
}

func (e *Engine) wakeDeclaredWait(ctx context.Context, tx pgx.Tx, issue *record.Issue, token claim.Token, role claim.Role, wait record.RunWait, run *record.Run) error {
	text := fmt.Sprintf("The time of your wait %s came.\nYou waited on this: %s\nContinue the work as it stands. If you must wait more, declare a new wait.", wait.ID, wait.WaitingOn)
	if e.cfg.Pods != nil {
		released, found, err := e.cfg.Pods.ReleasedClaimOfToken(ctx, tx, issue.Key, token)
		if err != nil {
			return err
		}
		if found {
			woken, err := e.wakeReleased(ctx, tx, issue, released, pods.WakeWaitTime, text, wait.ID)
			if err != nil || woken {
				return err
			}
		}
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, role, token)
	if err != nil {
		return err
	}
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree,
		Role: role, Claim: named, Generation: issue.GenerationOf("start", role), Task: text, WaitID: wait.ID}
	if run == nil {
		return e.enqueue(ctx, tx, issue.Key, start)
	}
	if run.Branch != claim.IssueBranch(issue.Key) {
		start.Branch = run.Branch
	}
	// The time of a wait of the retro of no phase is a task of that retro, fenced on its open
	// retro as the retro's own start is (the outbox's retroHolds), so it reaches the retro's agent
	// after the merge and the close too.
	if retro, err := record.RetroOfNoPhase(ctx, e.store, tx, *run); err != nil {
		return err
	} else if retro {
		start.RetroRun = run.Ref.Generation()
	}
	return e.enqueue(ctx, tx, issue.Key, start)
}

// WaitReconciler runs after workflow and admission in the same fact transaction.
// A daemon restart, same-session relaunch, release or update round changes none of these terms.
type WaitReconciler struct{ Engine *Engine }

// Apply leaves reconciliation to settlement, after the engine has ended runs and admission
// has completed its deferred writes. A handler pass alone cannot observe that final state.
func (r WaitReconciler) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func (r WaitReconciler) OpenFact(ctx context.Context) context.Context { return ctx }

func (r WaitReconciler) SettleFact(ctx context.Context, tx pgx.Tx) error {
	runs, err := r.Engine.store.WaitingRuns(ctx, tx, r.Engine.cfg.Project)
	if err != nil {
		return err
	}
	for _, run := range runs {
		issue, err := r.Engine.store.Issue(ctx, tx, run.Ref.Issue())
		if err != nil {
			return err
		}
		cause := "issue no longer recorded"
		if issue != nil {
			cause, err = record.WaitEndCause(ctx, r.Engine.store, tx, *issue, run)
			if err != nil {
				return err
			}
		}
		if cause != "" {
			if _, err := endRunWait(ctx, tx, r.Engine.store, run, cause, "fact settlement", r.Engine.now()); err != nil {
				return err
			}
		}
	}
	return nil
}

// HandsNoNewWork identifies repeats of work taken before the declaration. A resume without
// an entry and an interrupted delivery also repeat old work; an operator's new task does not.
func HandsNoNewWork(wait record.RunWait, entry int64, resume, interrupted bool) bool {
	return resume && entry == 0 || interrupted || entry != 0 && entry <= wait.TakenEntry
}

// WaitHoldsSend is asked only after the machine's other send guards permit delivery. The task the
// declaration took is no new work when it is sent again, whatever entry it carries: a task of no
// entry has no entry the declaration could compare.
func (e *Engine) WaitHoldsSend(ctx context.Context, tx pgx.Tx, c supervise.Claim, d supervise.Delivery) (string, bool, error) {
	issue, err := e.store.Issue(ctx, tx, c.Issue)
	if err != nil || issue == nil {
		return "", false, err
	}
	if c.Role == claim.RoleArchitect {
		wait, found, err := e.store.ArchitectWaitOfClaim(ctx, tx, c.Token)
		if err != nil || !found || wait.EndedAt != nil || wait.Session != c.Session || !wait.Applies(*issue) {
			return "", false, err
		}
		return wait.ID, waitHoldsDelivery(wait.RunWait, d), nil
	}
	run, stands, err := StandingWait(ctx, e.store, tx, *issue, c.Token)
	if err != nil || !stands {
		return "", false, err
	}
	return run.Wait.ID, waitHoldsDelivery(*run.Wait, d), nil
}

func waitHoldsDelivery(wait record.RunWait, d supervise.Delivery) bool {
	taken := wait.TakenDelivery != "" && d.ID == wait.TakenDelivery
	return d.Relaunch() || taken || HandsNoNewWork(wait, d.Entry, false, d.Interrupted)
}

// EndWaitAtSend compares the declaration id observed by the send guard before it ends new work.
func (e *Engine) EndWaitAtSend(ctx context.Context, tx pgx.Tx, c supervise.Claim, d supervise.Delivery, id string) error {
	if c.Role == claim.RoleArchitect {
		wait, found, err := e.store.ArchitectWaitOfClaim(ctx, tx, c.Token)
		if err != nil || !found || wait.ID != id || wait.Session != c.Session {
			return err
		}
		_, err = e.store.EndArchitectWait(ctx, tx, wait, "new work: delivery "+d.ID, "send:"+d.ID, e.now())
		return err
	}
	run, found, err := e.store.RunOfWait(ctx, tx, c.Issue, id)
	if err != nil || !found || run.Claim != c.Token {
		return err
	}
	_, err = endRunWait(ctx, tx, e.store, run, "new work: delivery "+d.ID, "send:"+d.ID, e.now())
	return err
}

// WaitTaskCurrent refuses a delayed timer task after its run, session or declaration changed.
func (e *Engine) WaitTaskCurrent(ctx context.Context, tx pgx.Tx, c supervise.Claim, id string) (bool, error) {
	if c.Role == claim.RoleArchitect {
		return ArchitectWaitTimeCurrent(ctx, e.store, tx, c.Issue, c.Token, c.Session, id)
	}
	run, found, err := e.store.RunOfWait(ctx, tx, c.Issue, id)
	if err != nil || !found || run.Wait == nil || run.Claim != c.Token || run.Wait.Session != c.Session || run.Wait.EndCause != "its time came" {
		return false, err
	}
	issue, err := e.store.Issue(ctx, tx, c.Issue)
	if err != nil || issue == nil {
		return false, err
	}
	cause, err := record.WaitEndCause(ctx, e.store, tx, *issue, run)
	return cause == "" && err == nil, err
}

// endWaitForStart runs only when a start is actually queued, not while its row is composed.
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
