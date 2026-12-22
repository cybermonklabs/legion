package workflow

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// phaseHeldLine records an architect's escalation of an existing hold (retryOrEscalate).
const phaseHeldLine = "workflow: a phase is held"

// claimFailed tries one fresh session for an eligible phase worker before giving a final
// failure to the workflow core. A final failure does not put a hold on the task or the issue.
// The tree architect's branch comes before the lingering tree's guard: a failed architect
// holds nothing itself, and its own worker-died is told while its root lingers as well.
//
// A worker-died names the failure the fact carries (noticeFailure). A role that does not
// work the issue's phase keeps its own notice. The tree architect's controller copy tells
// the controller what killed it, including the plain sentence of its last death's cause
// (supervise's deathCause,
// dispatch://INFRA-1117 R9), as the operator who relaunches it reads the claim's own record
// (api.ClaimFailureView). That copy carries the failure record, whose `detail` is the
// supervisor's sentence and whose `death` is the runtime's account, opening with the plain
// sentence where the daemon has one, so its reason is the pod end alone, when the claim holds
// one. The row to the architect's own role carries no failure record, so its reason carries the
// supervisor's sentence instead, with the pod end when the claim holds one, or else, for a claim
// that failed because its process died, the first line of the runtime's account of that death
// (deathReason). Where the daemon starts a failed root owner again, both rows' reasons end with
// the sentence that says so (rootRestartSentence). Neither row says the sentence or the account
// twice.
//
// A child's own architect works no phase but its child's acceptance (accepting), where no worker
// runs: the daemon starts it with the child's first phase (StartFirstPhase). Its claim failing
// holds nothing, even at accepting, since its branch below comes before any read of the phase, and
// is told as a worker-died of the architect on the child, which reaches the architect above it,
// since the owner walk starts at the child's parent for an architect's own worker-died
// (record.OwningArchitect). That architect takes the child's notices from then on, because the
// failed claim no longer holds its role, until the child's architect runs again: the daemon starts
// it again at the child's next phase start (start), and so do a re-admission of the tree while the
// child stands in a phase (admit's startMidPhaseMembers), an operator's retry and the retry of an
// architect above it through the agent door (api's retryAgent). At the child's acceptance, which
// is that architect's own step and which no phase start follows while the child waits, the daemon
// starts it again at once, in this transaction, each time it fails (restartFailedOwner). The
// worker-died names the failure, as a finished role's does, so the architect above it reads why the
// child's architect stopped, and its reason says what the daemon does next; no controller copy goes
// with it, since an architect inside the tree is left to act on it. A child that left the workflow
// or a member of a lingering tree tells nobody, as below.
//
// A phase role that finished its phase stays live until its issue closes, so its claim can fail
// while another role works the issue's phase, or while the issue waits on a person: the architect
// is told in a worker-died of that role, its reason saying the role does not work the issue's phase,
// and nothing is held, since the phase is not that role's. A later start of the role relaunches its
// session (the outbox executor's retry of a failed claim). An issue that left the workflow
// suspended its claims (a parked child) or closed them (a child closed as done), and a lingering
// tree holds its members where they stood, so neither tells anyone.
//
// The checking role of a closed issue failing inside a look of its production check ends that look
// as a report of pending would (endFailedLook): a done issue has no phase to hold, and the look's
// next wake starts the claim again, a backoff out that doubles with each failed look in a row. A
// failure of that role between looks counts the same (failedBetweenLooks), and either is told.
func (e *Engine) claimFailed(ctx context.Context, tx pgx.Tx, fact intake.ClaimFailed) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	// An owner that failed at its acceptance is told the acceptance again at the ready of the
	// launch that follows, whatever session that launch resumes (forgetOwnerTold).
	if fact.Role == claim.RoleArchitect {
		if err := e.forgetOwnerTold(ctx, tx, *issue); err != nil {
			return intake.Result{}, err
		}
	}
	if claim.IsTreeArchitect(fact.Role, issue.Key, issue.Tree) {
		// The two rows differ, so this writes them itself rather than through noticeWithController:
		// the failure record goes to the controller alone, and each row's reason leaves out what
		// its failure record already says (deathReason's failureCarried). A done root's architect
		// is told alone: no controller acts on it.
		died := record.Notice{Kind: "worker-died", Role: fact.Role, Phase: issue.Phase, Reason: deathReason(fact, false)}
		if issue.Phase == phase.Done {
			return intake.Result{}, e.notice(ctx, tx, issue.Key, died)
		}
		// A root's own architect is the owner of the root's acceptance as a child's is of the
		// child's, so its failure there starts it again at once, each time, and the controller is
		// told each time, with the failure's cause and how it stops the owner; both rows say so.
		restart, err := e.restartFailedOwner(ctx, tx, *issue)
		if err != nil {
			return intake.Result{}, err
		}
		restarted := rootRestartSentence(*issue, restart)
		died.Reason += restarted
		if err := e.notice(ctx, tx, issue.Key, died); err != nil {
			return intake.Result{}, err
		}
		failure := noticeFailure(fact)
		died.Failure, died.Reason = failure, strings.TrimPrefix(deathReason(fact, failure != nil)+restarted, " ")
		return intake.Result{}, e.enqueue(ctx, tx, issue.Key, record.ControllerNotice(died))
	}
	if fact.Role == claim.RoleArchitect {
		if !record.InWorkflow(*issue) {
			return intake.Result{}, nil
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			return intake.Result{}, err
		}
		failed := record.Notice{Kind: "worker-died", Role: fact.Role, Phase: issue.Phase, Failure: noticeFailure(fact)}
		restart, err := e.restartFailedOwner(ctx, tx, *issue)
		switch {
		case err != nil:
			return intake.Result{}, err
		case restart == ownerStopped:
			// The architect above stopped the child's task at its acceptance (stop_task), which is
			// how it stops an owner that fails at each start: a later failure starts nothing and
			// tells nothing.
			e.logOnCommit(ctx, "workflow: the owner of a stopped acceptance failed; nothing starts it", "issue", issue.Key, "tree", issue.Tree)
			return intake.Result{}, nil
		}
		failed.Reason = childRestartReason(*issue, restart)
		return intake.Result{}, e.notice(ctx, tx, issue.Key, failed)
	}
	// The failure of the role an open check records ends the look of its merged issue's production
	// check, as its bound would, and counts it a failed look, so the next look is named a backoff
	// out that doubles with each failed look in a row (endFailedLook). Which role that is the check's
	// own row says (record.ProductionCheck.Role, the role it opened under), never the setting as it
	// stands now, so a check opened before the project changed its `production_check` still ends its
	// look on its own role's failure. A failure after the look ended, with none open, counts the same
	// and names the next look the same backoff out, from the failure, where no later wake stands
	// (failedBetweenLooks). Unlike an ordinary pending report, nobody remains to report the look or
	// wait for the next wake, so the architect is told now, in either case, with the cause, how the
	// last process ended, and when the next look retries the claim and how
	// (checkRoleFailedReason). A bound reassessment of the next change the issue works
	// (record.ProductionCheck.Reassesses) takes this path beside that change's phase. An ordinary
	// rerun takes the live-phase path below, and its earlier run's look ends at its own bound.
	running := record.RunsAgain(*issue)
	named := fact.PendingLook != nil && fact.PendingLook.Look > 0
	if !running || record.OnNextChange(*issue) {
		check, err := e.chargedCheck(ctx, tx, *issue, fact, running, named)
		if err != nil {
			return intake.Result{}, err
		}
		if check != nil {
			lost := fmt.Sprintf("production check look %d lost its %s", check.Looks, check.Role)
			if check.LookOpen {
				err = e.endFailedLook(ctx, tx, check)
			} else {
				lost = fmt.Sprintf("production check of %s lost its %s after look %d ended", issue.Key, check.Role, check.Looks)
				err = e.failedBetweenLooks(ctx, tx, check)
			}
			if err != nil {
				return intake.Result{}, err
			}
			return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{
				Kind: "worker-died", Role: fact.Role, Reason: lost + ": " + checkRoleFailedReason(fact, *check),
			})
		}
	}
	if issue.Phase == phase.Done {
		return intake.Result{}, nil
	}
	token, err := claimOf(*issue, fact.Role, fact.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	key := workerFailureKey(fact, token)
	if fact.Launch != 0 {
		if done, err := e.store.Processed(ctx, tx, "worker-failure", key); err != nil || done {
			return intake.Result{}, err
		}
	}
	// A legacy linger can still suppress a non-worker's notice. It cannot stop an active
	// child from recovering or from recording the exact outcome of its failed worker.
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	// On an issue working its next change, a failure naming a look it does not charge
	// (chargedCheck) holds no phase the claim took since. An ordinary rerun keeps the phase path
	// below for an earlier run's look.
	if named && record.OnNextChange(*issue) {
		if lingers {
			return intake.Result{}, nil
		}
		look := fact.PendingLook
		reason := fmt.Sprintf("the %s's claim failed while it held look %d of the production check opened at %s, which is not a current look this claim works on %s; the failure ends no look and holds no phase",
			fact.Role, look.Look, look.OpenedAt.UTC().Format(time.RFC3339Nano), issue.Key)
		return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: issue.Phase,
			Failure: noticeFailure(fact), Reason: reason})
	}
	// The failure is of the step of the claim that failed (scopeOfRole), whatever the plan's count
	// of tasks: that step's task, read where it stands (TaskScope.standing). A role that runs no step
	// of the plan and stands at no held or stopped one is read on the task that stands where the
	// issue stands (scopeOfRole's standingScopeOn), whose phase the role works or not.
	s, err := e.scopeOfRole(ctx, tx, *issue, fact.Role, fact.Claim)
	if err != nil {
		return intake.Result{}, err
	}
	at, working := s.at(), s.standsAt()
	if s.plan == nil {
		at, working = issue.Phase, record.StandsAt(*issue)
	}
	failure := noticeFailure(fact)
	works, err := e.worksAt(ctx, tx, s, working, fact.Role)
	if err != nil {
		return intake.Result{}, err
	}
	if !works {
		if lingers {
			return intake.Result{}, nil
		}
		// A merge owed to the role whose claim failed is asked again at the ready of that role's
		// next launch (askAgainAtLaunch), and the notice its failure sends says so (owedAskClause),
		// after the role's own clauses, and only for the claim that failed.
		owed, err := e.owedAskClause(ctx, tx, s, fact.Role, fact.Claim)
		if err != nil {
			return intake.Result{}, err
		}
		reason := fmt.Sprintf("the %s does not work %s's phase %s; nothing is held", fact.Role, issue.Key, working)
		return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: at, Failure: failure,
			Reason: reason + owed})
	}
	// Of two claims of one role, only the claim of the step's run can fail that step.
	if works, err := e.claimWorksOn(ctx, tx, s, fact.Role, fact.Claim); err != nil || !works {
		if err != nil {
			return intake.Result{}, err
		}
		if lingers {
			return intake.Result{}, nil
		}
		reason := fmt.Sprintf("%s, a claim of the %s, does not work %s's phase %s, and nothing is held", token, fact.Role, issue.Key, working)
		return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: at, Failure: failure,
			Reason: reason})
	}
	if at == phase.Held || s.walk.State == record.TaskStopped {
		return intake.Result{}, nil
	}
	run, found, err := e.failedWorkerRun(ctx, tx, s, fact, token)
	if err != nil {
		return intake.Result{}, err
	}
	// Identity from a live claim can never be reassigned to a newer run or launch.
	if fact.Launch != 0 {
		if !found {
			return intake.Result{}, nil
		}
		live, err := e.failedLaunchHere(ctx, tx, run, fact.Launch)
		if err != nil || !live {
			return intake.Result{}, err
		}
	}
	hold, err := e.workerRecoveryHold(ctx, tx, *issue)
	if err != nil {
		return intake.Result{}, err
	}
	if fact.Launch != 0 && eligibleWorkerRecovery(fact) {
		mark, found, err := e.store.RecoveryMark(ctx, tx, token, record.RecoveryFailedWorker)
		if err != nil {
			return intake.Result{}, err
		}
		switch record.FailedWorkerDue(mark, found, fact.Launch) {
		case record.DueNothing:
			return intake.Result{}, nil
		case record.DueStep:
			if !hold.Held() && run.Entry.Entry > 0 {
				return intake.Result{}, record.EnqueueRecovery(ctx, tx, e.store, *issue, run.Claim, run.Role,
					record.RecoveryFailedWorker, 1, fact.Launch, e.now(),
					record.FailedWorkerBinding{PlanTask: s.taskID.String(), Entry: run.Entry.Entry})
			}
		}
	}
	if found {
		if fact.Launch == 0 {
			fact.Run, fact.Entry = run.Ref.Generation(), run.Entry.Entry
		}
		return intake.Result{}, e.finishWorkerFailure(ctx, tx, token, fact, hold.Held(), "",
			func(context.Context, pgx.Tx) (record.Issue, record.Run, error) { return *issue, run, nil })
	}
	// An old failure fact without a counted run can still name the worker's cause, but
	// it cannot identify a run for the core to end.
	return intake.Result{}, e.notice(ctx, tx, issue.Key, workerFailureNotice(fact, at, ""))
}

func eligibleWorkerRecovery(fact intake.ClaimFailed) bool {
	return fact.Cause == supervise.CauseProviderError || fact.Cause == supervise.CausePromptRetiresExhausted
}

func workerFailureKey(fact intake.ClaimFailed, token claim.Token) string {
	if fact.Launch == 0 {
		return fmt.Sprintf("worker-failed:%s:entry:%d:%d", token, fact.Run, fact.Entry)
	}
	return fmt.Sprintf("worker-failed:%s:%d", token, fact.Launch)
}

func (e *Engine) workerRecoveryHold(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.RecoveryHold, error) {
	members, err := e.store.TreeIssues(ctx, tx, issue.Tree)
	if err != nil {
		return record.RecoveryHold{}, err
	}
	hold := record.RecoveryHeld(issue, members, e.cfg.RecoveryStops)
	if hold.MissingRoot != "" && e.cfg.RecoveryRootMissing != nil {
		e.cfg.RecoveryRootMissing(issue.Key, hold.MissingRoot)
	}
	return hold, nil
}

func (e *Engine) failedWorkerRun(ctx context.Context, tx pgx.Tx, s TaskScope, fact intake.ClaimFailed, token claim.Token) (record.Run, bool, error) {
	if fact.Run != 0 && fact.Run != s.issue.Generation {
		return record.Run{}, false, nil
	}
	if s.plan == nil {
		return unplannedRecoveryRun(ctx, tx, e.store, s.issue, token, fact.Role, fact.Entry)
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{s.issue.Key})
	if err != nil {
		return record.Run{}, false, err
	}
	place, placed := s.walk.runPlace(fact.Role)
	var exact record.Run
	for _, run := range runs {
		if run.Ref.Generation() != s.issue.Generation || s.plan != nil && run.Ref.Task() != s.taskID || run.Claim != token || run.Role != fact.Role {
			continue
		}
		if placed && run.Ref.Place() != place {
			continue
		}
		if fact.Entry != 0 && run.Entry.Entry != fact.Entry {
			continue
		}
		if exact.Mark == record.RunOpen {
			return record.Run{}, false, nil
		}
		exact = run
	}
	return exact, exact.Mark == record.RunOpen, nil
}

func (e *Engine) failedLaunchHere(ctx context.Context, tx pgx.Tx, run record.Run, launch uint64) (bool, error) {
	claims, err := e.store.RoleClaims(ctx, tx, []claim.Token{run.Claim})
	if err != nil {
		return false, err
	}
	held := claims[run.Claim]
	if held == nil || !held.RunsNothing() || held.Launch != launch {
		return false, nil
	}
	given := held.GivenEntryOf(run.Role)
	return given == 0 || run.Entry.Entry == 0 || given == run.Entry.Entry, nil
}

// An unplanned worker's numbered entry is the legacy role row's. Look up the
// matching run for the core without requiring an attached task scope.
func unplannedRecoveryRun(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue,
	token claim.Token, role claim.Role, expected int64) (record.Run, bool, error) {
	if issue.Phase == phase.Held || !issue.RunsAt(record.StandsAt(issue), role) {
		return record.Run{}, false, nil
	}
	rows, err := records.Phases(ctx, tx, issue.Key)
	if err != nil {
		return record.Run{}, false, err
	}
	row := record.RoleRowOfNoStep(rows, role)
	if row.Entry <= 0 || expected != 0 && row.Entry != expected {
		return record.Run{}, false, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return record.Run{}, false, err
	}
	worker, err := record.ClaimOrOwn(project, issue.Key, role, row.Claim)
	if err != nil || worker != token {
		return record.Run{}, false, err
	}
	run, found, err := records.RunOfEntry(ctx, tx, issue.Key, issue.Generation, token, role, row.Entry)
	return run, found && run.Mark == record.RunOpen, err
}

// RecoveryWorkerRun reads the exact numbered run of the failed worker. A pointer to an
// empty task requires no recorded plan; nil is for a direct RecoveryRefused fact that
// supplies the exact claim and entry but did not go through the outbox.
func RecoveryWorkerRun(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue,
	token claim.Token, role claim.Role, task *string, entry int64) (record.Run, bool, error) {
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return record.Run{}, false, err
	}
	var boundTask record.TaskID
	if task != nil {
		if (*task == "") != (stored == nil) {
			return record.Run{}, false, nil
		}
		if stored != nil {
			row, found := stored.TaskOf(*task)
			if !found {
				return record.Run{}, false, nil
			}
			boundTask = row.ID
		}
	}
	if stored == nil {
		return unplannedRecoveryRun(ctx, tx, records, issue, token, role, entry)
	}
	runs, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return record.Run{}, false, err
	}
	var exact record.Run
	for _, run := range runs {
		if run.Ref.Generation() != issue.Generation || run.Claim != token || run.Role != role ||
			run.Entry.Entry != entry || boundTask.String() != "" && run.Ref.Task() != boundTask {
			continue
		}
		if exact.Mark == record.RunOpen {
			return record.Run{}, false, nil
		}
		exact = run
	}
	if exact.Mark != record.RunOpen {
		return record.Run{}, false, nil
	}
	s, found := scopeOn(issue, stored, exact.Ref.Task().String())
	if !found {
		return record.Run{}, false, nil
	}
	place, placed := recoveryRolePlace(s, role)
	return exact, placed && exact.Ref.Place() == place, nil
}

func recoveryRolePlace(s TaskScope, role claim.Role) (record.StepPlace, bool) {
	if s.at() == phase.Held || s.walk.State == record.TaskStopped || !s.issue.RunsAt(s.standsAt(), role) {
		return record.StepPlace{}, false
	}
	return s.walk.runPlace(role)
}

// namedRecoveryWorkerRun uses the same task reader as other named workflow facts.
// For a joined role, its own place can differ from the scope's main attached run.
func (e *Engine) namedRecoveryWorkerRun(ctx context.Context, tx pgx.Tx, issue record.Issue, token claim.Token,
	task string, fact *intake.RecoveryRefused) (record.Run, bool, error) {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return record.Run{}, false, err
	}
	if s.taskID.String() != task || fact.PlanTask != (record.TaskID{}) && fact.PlanTask != s.taskID {
		return record.Run{}, false, nil
	}
	fact.PlanTask = s.taskID
	failed := fact.Failed
	place, ok := recoveryRolePlace(s, failed.Role)
	if !ok {
		return record.Run{}, false, nil
	}
	var run record.Run
	var found bool
	if s.run.Place() == place {
		run, found, err = e.store.Run(ctx, tx, s.run)
	} else {
		run, found, err = e.failedWorkerRun(ctx, tx, s, failed, token)
	}
	if err != nil || !found {
		return record.Run{}, false, err
	}
	return run, run.Mark == record.RunOpen && run.Ref.Task() == fact.PlanTask && run.Ref.Place() == place &&
		run.Claim == token && run.Role == failed.Role && run.Entry.Entry == failed.Entry, nil
}

// recoveryRefused runs only after a real effect refuses. If the exact failure no longer
// stands, the executor must not finish the row as a settled refusal.
func (e *Engine) recoveryRefused(ctx context.Context, tx pgx.Tx, fact intake.RecoveryRefused) error {
	failed := fact.Failed
	stale := fmt.Errorf("cannot apply recovery refusal for %s's %s at launch %d, run %d, entry %d: no exact live failed worker",
		failed.Issue, failed.Role, failed.Launch, failed.Run, failed.Entry)
	if fact.Refusal == "" || failed.Launch == 0 || failed.Run == 0 || failed.Entry <= 0 || !eligibleWorkerRecovery(failed) {
		return stale
	}
	if fact.Complete != nil && (failed.Claim == "" || fact.Tree == "") {
		return stale
	}
	token := failed.Claim
	if token == "" {
		hint, err := e.store.Issue(ctx, tx, failed.Issue)
		if err != nil {
			return err
		}
		if hint == nil {
			return stale
		}
		token, err = claimOf(*hint, failed.Role, failed.Claim)
		if err != nil {
			return err
		}
	}
	prepare := func(ctx context.Context, tx pgx.Tx) (record.Issue, record.Run, error) {
		issue, err := e.store.Issue(ctx, tx, failed.Issue)
		if err != nil {
			return record.Issue{}, record.Run{}, err
		}
		if issue == nil || issue.Generation != failed.Run || fact.Tree != "" && issue.Tree != fact.Tree {
			return record.Issue{}, record.Run{}, stale
		}
		bound, err := claimOf(*issue, failed.Role, token)
		if err != nil {
			return record.Issue{}, record.Run{}, err
		}
		if claimIssue, valid := token.IssueKey(); bound != token || !valid || claimIssue != issue.Key {
			return record.Issue{}, record.Run{}, stale
		}
		taskName := fact.QueuedPlanTask
		if fact.Complete == nil && taskName == "" {
			taskName = fact.PlanTask.String()
		}
		var run record.Run
		var found bool
		if taskName != "" {
			run, found, err = e.namedRecoveryWorkerRun(ctx, tx, *issue, token, taskName, &fact)
			if err != nil {
				return record.Issue{}, record.Run{}, fmt.Errorf("%w: %w", stale, err)
			}
		} else {
			var task *string
			if fact.Complete != nil {
				// An empty task on a row means no plan, not a search of all plan tasks.
				task = &fact.QueuedPlanTask
			}
			run, found, err = RecoveryWorkerRun(ctx, tx, e.store, *issue, token, failed.Role, task, failed.Entry)
			if err != nil {
				return record.Issue{}, record.Run{}, err
			}
		}
		if !found {
			return record.Issue{}, record.Run{}, stale
		}
		hold, err := e.workerRecoveryHold(ctx, tx, *issue)
		if err != nil {
			return record.Issue{}, record.Run{}, err
		}
		if hold.Held() {
			return record.Issue{}, record.Run{}, stale
		}
		project, _ := token.Project() // claimOf checked the project above.
		state, found, err := record.LockRecoveryClaim(ctx, tx, token, project, issue.Key, issue.Tree, failed.Role, failed.Launch)
		if err != nil {
			return record.Issue{}, record.Run{}, err
		}
		if !found || !supervise.RunsNothingState(state) {
			return record.Issue{}, record.Run{}, stale
		}
		if fact.Complete != nil {
			if err := fact.Complete(ctx, tx); err != nil {
				return record.Issue{}, record.Run{}, err
			}
		}
		e.logOnCommit(ctx, "workflow: recovery refusal recorded", "issue", failed.Issue, "claim", token, "launch", failed.Launch)
		return *issue, run, nil
	}
	return e.finishWorkerFailure(ctx, tx, token, failed, false, fact.Refusal, prepare)
}

func (e *Engine) finishWorkerFailure(ctx context.Context, tx pgx.Tx, token claim.Token, failed intake.ClaimFailed, stopped bool,
	refusal string, prepare func(context.Context, pgx.Tx) (record.Issue, record.Run, error)) error {
	key := workerFailureKey(failed, token)
	reason := deathReason(failed, false)
	if refusal != "" {
		reason = strings.TrimPrefix(reason+"; fresh session refused: "+deathSentence(refusal), "; ")
	}
	var issue record.Issue
	var run record.Run
	decided, err := e.coreEvents.WorkerFailed(ctx, tx, failed.Issue, key, stopped, reason,
		func(ctx context.Context, tx pgx.Tx) (record.Issue, record.Run, error) {
			var err error
			issue, run, err = prepare(ctx, tx)
			return issue, run, err
		})
	if err != nil || !decided {
		if err == nil && refusal != "" {
			err = fmt.Errorf("workflow core did not apply recovery refusal %s", key)
		}
		return err
	}
	if stopped {
		runs, err := factRunsOf(ctx)
		if err != nil {
			return err
		}
		runs.workerStops = append(runs.workerStops, issue.Key)
	}
	if _, err := e.store.MarkProcessed(ctx, tx, "worker-failure", key); err != nil {
		return err
	}
	at, ok := run.Phase()
	if !ok {
		at = issue.Phase
	}
	notice := workerFailureNotice(failed, at, refusal)
	return e.notice(ctx, tx, issue.Key, notice)
}

func workerFailureNotice(failed intake.ClaimFailed, at phase.Phase, refusal string) record.Notice {
	failure := noticeFailure(failed)
	reason := deathReason(failed, failure != nil)
	if refusal != "" {
		reason = strings.TrimPrefix(reason+"; fresh session refused: "+deathSentence(refusal), "; ")
	}
	return record.Notice{Kind: "worker-died", Role: failed.Role, Phase: at, Failure: failure, Reason: reason}
}

// chargedCheck is the open production check whose look the failure of fact's claim charges
// (claimFailed), nil where it charges none. The look a failure charges is the one the claim's
// pending task names (PendingLook), else the check the claim served (OpenedAt). A named look is
// charged alone, and only while it is the current look of its open check, which on an issue that
// runs again must be the reassessment: a delayed failure of an earlier look never charges a newer
// one. A pending task of no look (a phase's, an operator's or a resume) owns the failure on an
// issue that runs again, and on a verifying or done issue leaves the served check charged. With no
// pending task, a served reassessment owns the failure only while the claim works no phase step,
// since ServingCheck outlives the phase tasks that follow a look. Only the failure of the claim of
// the worker on the check role's step charges its look (checksOn).
func (e *Engine) chargedCheck(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.ClaimFailed, running, named bool) (*record.ProductionCheck, error) {
	check, err := e.checkNamedOrNewest(ctx, tx, issue.Key, fact.OpenedAt)
	if err != nil || check == nil || !check.Open() || fact.Role != check.Role {
		return nil, err
	}
	charged := true
	if named || running {
		pending := fact.PendingLook
		switch {
		case named:
			charged = pending.Look == check.Looks && check.NamedBy(pending.OpenedAt) && (!running || check.Reassesses(issue))
		case pending != nil || fact.OpenedAt.IsZero() || !check.Reassesses(issue):
			charged = false
		default:
			s, err := e.scopeOfRole(ctx, tx, issue, fact.Role, fact.Claim)
			if err != nil {
				return nil, err
			}
			works, err := e.worksAt(ctx, tx, s, s.standsAt(), fact.Role)
			if err == nil && works {
				works, err = e.claimWorksOn(ctx, tx, s, fact.Role, fact.Claim)
			}
			if err != nil {
				return nil, err
			}
			charged = !works
		}
	}
	if !charged {
		return nil, nil
	}
	works, err := e.checksOn(ctx, tx, issue, *check, fact.Claim)
	if err != nil || !works {
		return nil, err
	}
	return check, nil
}

// deathReason is what a worker-died notice says of how a claim ended: the whole reason on the two
// paths that build none of their own — the tree architect's and the held phase's — and the start
// of the checking role's (checkRoleFailedReason), which adds what the check does next. It names
// the supervisor's own sentence (supervise.Claim.Failure, intake.ClaimFailed.Reason), then what
// ended the process: the pod end it was last observed to have died of (supervise.Claim.PodEnd),
// which is the cause no role chose — an eviction for ephemeral storage above all — or, where the
// claim holds no pod end and failed because its process died, the first line of the runtime's
// account of that death
// (supervise.Claim.LastDeathCause, intake.ClaimFailed.Death). They are joined with "; ", and any
// of them the fact does not hold is left out. The sentence is made one line (deathSentence) and
// the death's first line is taken without its log tail (deathFirstLine), and each is written
// quoted and cut to a bound (quoteBounded), so neither a provider's message nor a role's log
// writes a line of its own into the reason, nor a tab, an escape or a clause that reads as this
// function's own — `; the pod ended: Evicted: …` at the end of a provider's message stays inside
// the sentence's quotes — and the reason's size is one this package chose; the pod end is the
// kubelet's reason and message, bounded where it is built (runtime.PodEnd). All three are
// persisted on the claim, so the boot's replay of a failure no daemon applied says the same thing
// (the daemon's replayTerminal).
//
// The death is named only where there is no pod end, because on a pod the cluster ended it is
// the runtime's whole detail (sandbox's Runtime.ended): the pod's reason and the kubelet's
// message, which are the pod end, and after them a tail of the role's log and the container's.
// Its first line holds that reason and message too, so beside the pod end it would name the
// kubelet's message twice. The death begins with the verdict the runtime reached (supervise's
// deathCause), `gone` above all, so it is written after "the process was last found "
// (deathFirstLine); where the runtime read a cause the daemon tells in plain words, the death
// opens instead with that plain sentence, and "The runtime's detail: " then introduces the
// verdict (dispatch://INFRA-1117 R9), so the quoted first line carries both.
//
// It is named only where the fact's cause is supervise.CauseDied, too: the death is written at
// every death of the claim and cleared by nothing (supervise's died), so a claim that died, was
// launched again and then failed for something else — its provider's refusals, its prompt
// retirements, an agent that never registered — still holds the account of the earlier death,
// and beside that failure the reason would name an end that did not cause it: an old eviction
// beside a provider error, which reads as the cluster's fault. A fact whose cause is "" or
// `unrecorded` does not say the process's death failed it either, so it names no death. The pod
// end needs no such test: each launch clears it (supervise's launchNow), so a fact that carries
// one failed with no launch since the death that wrote it.
//
// failureCarried says the notice carries a failure record beside this reason, as the held
// phase's does whenever the fact names a cause, and as the controller's copy of the tree
// architect's does (claimFailed). That record's `detail` already carries the sentence and its
// `death` the runtime's account (noticeFailure), so such a reason is the pod end alone, and empty
// when there is none, since repeating either would say one thing twice. The row to the tree
// architect's own role carries no failure record, and neither does a held phase's whose fact
// names no cause, so their reason carries the sentence and the pod end, and the tree
// architect's, where there is no pod end and its claim failed because it died, the death: without
// them the notice would say nothing of why the claim failed. A held phase's fact that names no
// cause does not name `died` either, so its reason names no death.
//
// A role that does not work the issue's phase keeps a reason of its own, the daemon's words alone,
// since what its failure means for that issue is more than this says. A checking role of a closed
// issue writes this after the look and the role it names (claimFailed), with failureCarried false
// since that notice carries no failure record, and where this says nothing, a sentence of the
// daemon's own; then the cause and the look that retries the claim.
func deathReason(fact intake.ClaimFailed, failureCarried bool) string {
	said := make([]string, 0, 2)
	if !failureCarried && fact.Reason != "" {
		said = append(said, deathSentence(fact.Reason))
	}
	switch {
	case fact.PodEnd != "":
		said = append(said, "the pod ended: "+fact.PodEnd)
	case !failureCarried && fact.Cause == supervise.CauseDied && fact.Death != "":
		said = append(said, "the process was last found "+quoteBounded(deathFirstLine(fact.Death), false))
	}
	return strings.Join(said, "; ")
}

// deathReasonCut follows the closing quote of a part of a worker-died's reason that quoteBounded
// cut, so a reader sees both where the quoted text ends and that it was cut.
const deathReasonCut = "… (cut)"

// deathSentence is the supervisor's sentence as a worker-died's reason carries it: each run of
// line breaks between two pieces of its text written as " / " and any at either end dropped, then
// quoted and cut as quoteBounded writes it. A failure an earlier daemon wrote for a run of refused
// turns holds the provider's message as the role's own plugin posted it (the turn-outcome route),
// which can run to a mebibyte over many lines; the claim and a failure record's `detail` keep it
// whole (noticeFailure). The sentence is cut at runtime.PodEndRunes runes before its line breaks
// are written, so no more of a mebibyte is read than the bound keeps.
func deathSentence(sentence string) string {
	cut := false
	if at := runeOffset(sentence, runtime.PodEndRunes); at < len(sentence) {
		sentence, cut = sentence[:at], true
	}
	return quoteBounded(strings.Join(strings.FieldsFunc(sentence, isLineBreak), " / "), cut)
}

// quoteBounded is one part of a worker-died's reason that the daemon did not write itself — the
// supervisor's sentence, the first line of the runtime's account of a death — as the reason
// carries it: quoted with %q, so a line break, a tab, an escape or a quote in it is written
// escaped and nothing in it reads as the reason's own words, and cut to runtime.PodEndRunes
// runes, the bound the pod end beside it is cut to, where it was longer or cut says it was cut
// already: the text is then cut to that bound less deathReasonCut's runes, quoted, and followed
// by deathReasonCut after its closing quote.
func quoteBounded(text string, cut bool) string {
	if !cut && runeOffset(text, runtime.PodEndRunes) == len(text) {
		return strconv.Quote(text)
	}
	keep := runtime.PodEndRunes - utf8.RuneCountInString(deathReasonCut)
	return strconv.Quote(text[:runeOffset(text, keep)]) + deathReasonCut
}

// isLineBreak is whether r ends a line where the reason is read: a line feed, a carriage return,
// a vertical tab, a form feed, a next line, or Unicode's line and paragraph separators.
func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', '\u0085', '\u2028', '\u2029':
		return true
	}
	return false
}

// runeOffset is the byte offset of the rune n runes into s, and len(s) where s holds n runes or
// fewer.
func runeOffset(s string, n int) int {
	at := 0
	for ; n > 0 && at < len(s); n-- {
		_, size := utf8.DecodeRuneInString(s[at:])
		at += size
	}
	return at
}

// deathFirstLine is the part of a death the worker-died's reason carries: its first line — the
// verdict and the start of the runtime's account — without the header of a log tail that ends
// it. The sandbox runtime ends that line with "; last lines of <role>:" and writes the tail of
// the role's log and of the container's on the lines after it, among them lines a role wrote:
// carried whole, each of those became a line of the architect's notice. The whole account stays
// on the claim (supervise.Claim.LastDeathCause), where an operator reads it, and in the `death`
// of the failure record a notice carries when the fact names a cause (noticeFailure). The line
// itself can run long — for a pod left unscheduled past the boot timeout it holds the
// scheduler's message and the pod's events joined (sandbox's Runtime.verdict) — so it is quoted
// and cut where it is written (deathReason, quoteBounded), and whatever else is in it stays
// inside the reason's one line.
func deathFirstLine(death string) string {
	first, _, cut := strings.Cut(death, "\n")
	if at := strings.LastIndex(first, "; last lines of "); cut && at >= 0 && strings.HasSuffix(first, ":") {
		first = first[:at]
	}
	return first
}

// noticeFailure is the failure record the notices of fact carry: the cause the site that failed
// the claim chose, the sentence it wrote beside that word, and the four counts the failure left,
// each against the limit it ran out at (record.NoticeFailure). Deaths are measured against the
// launch failure limit, as the supervisor measures them (supervise.Limits).
//
// The hold and the worker-died are built from this one value, so the two cannot name the same
// failure differently. It is nil for a fact carrying no cause — a failure recorded before the
// daemon kept one, replayed at a boot — and such a notice carries no failure record at all rather
// than a record of zeroes, which would read as a claim that failed with every budget untouched.
func noticeFailure(fact intake.ClaimFailed) *record.NoticeFailure {
	if fact.Cause == "" {
		return nil
	}
	return &record.NoticeFailure{
		Cause:          string(fact.Cause),
		Detail:         fact.Reason,
		LaunchFailures: record.FailureBudget{Count: fact.Budgets.LaunchFailures, Limit: fact.Limits.LaunchFailures},
		Deaths:         record.FailureBudget{Count: fact.Budgets.Deaths, Limit: fact.Limits.LaunchFailures},
		PromptFailures: record.FailureBudget{Count: fact.Budgets.PromptFailures, Limit: fact.Limits.PromptFailures},
		PromptRetires:  record.FailureBudget{Count: fact.Budgets.PromptRetires, Limit: fact.Limits.PromptRetires},
		// What the runtime and the launcher last said of this claim, each where it recorded one:
		// the cause word says which ended it, and these say what the two events were (R6).
		Death:        fact.Death,
		StartFailure: fact.StartFailure,
	}
}
