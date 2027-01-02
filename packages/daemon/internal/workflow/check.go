package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	wakeMerge  = "merge"
	wakeNamed  = "check wake"
	wakeResult = "result"
	wakeRead   = "read"
)

func (e *Engine) checkRole() claim.Role { return e.cfg.ProductionCheckRole }

func (e *Engine) closeEarlierChecks(ctx context.Context, tx pgx.Tx, checks []record.ProductionCheck, generation uint64, replacedBy string) error {
	for _, check := range checks {
		if check.Open() && ofRunBefore(check, generation) {
			if err := e.markCheckClosed(ctx, tx, &check, record.CheckNotRun, replacedBy); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) checkNamedOrNewest(ctx context.Context, tx pgx.Tx, issue string, openedAt time.Time) (*record.ProductionCheck, error) {
	if openedAt.IsZero() {
		return e.store.NewestProductionCheck(ctx, tx, issue)
	}
	return e.store.ProductionCheckAt(ctx, tx, issue, openedAt)
}

func (e *Engine) mergeOf(issue record.Issue, pr record.PullRequest) record.Merge {
	if issue.Merge.Merged() && issue.Merge.Number == pr.Number && e.sameRepository(issue.Merge.Repo, pr.Repo) {
		return issue.Merge
	}
	return pr.MergeSnapshot()
}

func checkWorker(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, check record.ProductionCheck) (claim.Token, error) {
	return record.CheckWorker(ctx, store, tx, issue.Key, issue.Project, check)
}

func (e *Engine) checkWorkerNamed(ctx context.Context, tx pgx.Tx, issue record.Issue, check record.ProductionCheck) (claim.Token, error) {
	worker, err := checkWorker(ctx, e.store, tx, issue, check)
	if err != nil || worker == "" {
		return "", err
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return record.SuperviseClaimNamed(project, issue.Key, check.Role, worker)
}

func (e *Engine) checksOn(ctx context.Context, tx pgx.Tx, issue record.Issue, check record.ProductionCheck, named claim.Token) (bool, error) {
	of, err := claimOf(issue, check.Role, named)
	if err != nil {
		return false, err
	}
	worker, err := checkWorker(ctx, e.store, tx, issue, check)
	return err == nil && worker == of, err
}

func ofRunBefore(check record.ProductionCheck, generation uint64) bool {
	opened := record.CheckGeneration(check)
	return opened != 0 && opened < generation
}

func ranAgain(issue record.Issue, check record.ProductionCheck) bool {
	return ofRunBefore(check, issue.Generation)
}

// checkReported applies a report on a look that a release before SAMI-1 started. Each report
// closes the check: a pass as recorded, a fail as a defect of the next change, and a pending as not
// run. No report names a wake, since the daemon starts no further look.
func (e *Engine) checkReported(ctx context.Context, tx pgx.Tx, fact intake.CheckReport) (intake.Result, error) {
	check, err := e.checkNamedOrNewest(ctx, tx, fact.Issue, fact.OpenedAt)
	if err != nil {
		return intake.Result{}, err
	}
	if check == nil || !check.Open() {
		message := fmt.Sprintf("%s has no open production check at the opening named by this report; this report changed nothing", fact.Issue)
		newest, err := e.store.NewestOpenProductionCheck(ctx, tx, fact.Issue)
		if err != nil {
			return intake.Result{}, err
		}
		if newest != nil {
			message += ". " + intake.AnotherCheckOpen(newest.Looks)
		}
		return refused("CHECK_NOT_OPEN", message), nil
	}
	if fact.Look != check.Looks {
		return refused("CHECK_LOOK_NOT_OPEN", fmt.Sprintf("Look %d of %s's production check is not the current look. The current look of the check is look %d. This report changed nothing. %s",
			fact.Look, fact.Issue, check.Looks, intake.LookIDRule)), nil
	}
	var outcome record.CheckOutcome
	switch fact.Verdict {
	case "pass":
		outcome = record.CheckRecorded
	case "fail":
		outcome = record.CheckDefect
	case "pending":
		outcome = record.CheckNotRun
	default:
		return refused("CHECK_VERDICT_REQUIRED", fmt.Sprintf("a production check report names a verdict of pass, pending or fail, not %q; this report changed nothing", fact.Verdict)), nil
	}
	check.ResultFloor = max(check.ResultFloor, fact.ResultFloor)
	if err := e.retireLook(ctx, tx, *check, true, fact.Claim); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: production check look reported", "issue", check.Issue, "mergeCommit", check.MergeSHA, "look", check.Looks,
		"cause", check.LastWakeKind, "verdict", fact.Verdict)
	if err := e.markCheckClosed(ctx, tx, check, outcome, ""); err != nil {
		return intake.Result{}, err
	}
	if outcome == record.CheckDefect {
		if err := e.productionFail(ctx, tx, check, fact.Summary); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, e.checkClosed(ctx, tx, check)
}

func (e *Engine) productionFail(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, summary string) error {
	issue, err := e.store.Issue(ctx, tx, check.Issue)
	if err != nil || issue == nil || issue.Generation != check.Generation || !check.CanRunIn(*issue) {
		return err
	}
	if issue.Phase != phase.Verifying && (!record.RunsAgain(*issue) || check.Reassesses(*issue)) {
		return nil
	}
	id, err := e.store.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: issue.Generation, Kind: record.DefectKindProduction,
		Text: summary, Role: check.Role, Head: check.MergeSHA, ReportedAt: e.now()})
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a production check's fail is a reason of the next change", "issue", issue.Key,
		"generation", issue.Generation, "mergeCommit", check.MergeSHA, "defect", id)
	return nil
}

func checkRoleFailedReason(fact intake.ClaimFailed, check record.ProductionCheck) string {
	said := deathReason(fact, false)
	if said == "" {
		said = fmt.Sprintf("the %s's claim failed before it reported the look", check.Role)
	}
	if fact.Cause != "" {
		said += "; its cause is " + string(fact.Cause)
	}
	return said + "; the check closed as not run, since Legion starts no production look"
}

func (e *Engine) closeCheck(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, outcome record.CheckOutcome) error {
	if err := e.markCheckClosed(ctx, tx, check, outcome, ""); err != nil {
		return err
	}
	return e.checkClosed(ctx, tx, check)
}

// checkClosed applies the close of a check to its issue and tree. The look's task is retired from
// its claim (markCheckClosed), and the claim keeps the issue's other work: a check's close ends no
// claim, and releases none of the team's Dispatch tasks.
func (e *Engine) checkClosed(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck) error {
	issue, root, err := e.checkIssue(ctx, tx, *check)
	if err != nil {
		return err
	}
	openChecks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if check.Repo != "" && check.Number > 0 && check.MergeSHA != "" && !slices.ContainsFunc(openChecks, func(open record.ProductionCheck) bool {
		return open.MergeSHA == check.MergeSHA && open.Number == check.Number && e.sameRepository(open.Repo, check.Repo)
	}) {
		if err := e.enqueue(ctx, tx, issue.Key, record.OutstandingDeliveryCheckRead{
			Repository: check.Repo, PullRequest: check.Number, MergeCommit: check.MergeSHA,
		}); err != nil {
			return err
		}
	}
	if record.RunsAgain(issue) {
		e.logOnCommit(ctx, "workflow: production check closed while its issue runs again; its claims and pod are the run's", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "phase", issue.Phase)
		return e.closeTreePastLinger(ctx, tx, root)
	}
	if issue.Phase == phase.Verifying {
		if record.Lingering(root, e.now()) && !claim.IsTreeRoot(issue.Key, issue.Tree) && len(openChecks) == 0 {
			retro, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			spared, err := e.store.SparedThroughLinger(ctx, tx, root)
			if err != nil {
				return err
			}
			// A member the root's park left running keeps its pod: a suspension releases every
			// Dispatch task of its team (the custody fence of beginLinger's spared members).
			if retro == nil && !spared[issue.Key] {
				if err := e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.TreeRun()}); err != nil {
					return err
				}
			}
		}
	} else if len(openChecks) == 0 {
		if err := e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.TreeRun()}); err != nil {
			return err
		}
	}
	return e.closeTreePastLinger(ctx, tx, root)
}

// closeTreePastLinger closes again a tree past its linger once no check of the tree is open: a
// release before SAMI-1 put that close off to an open check's bound (closeTreesPastLinger).
func (e *Engine) closeTreePastLinger(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	if root.LingerUntil == nil || e.now().Before(*root.LingerUntil) {
		return nil
	}
	open, err := e.store.OpenProductionChecksOfTree(ctx, tx, root.Tree)
	if err != nil || len(open) > 0 {
		return err
	}
	return e.closeTreesPastLinger(ctx, tx, &root)
}

// closeOpenChecks closes as not run, at each boot, every open production check of the project. Only
// a release before SAMI-1 opened one: the daemon opens, starts and resumes no production look. Such a
// check holds nothing; a tree its open check kept past its linger closes again (checkClosed). Each
// check closes in a savepoint of its own, as handBackRefusedStarts hands back each issue: a check
// whose close fails stays open and is logged, and the boot goes on with the project's other checks.
func (e *Engine) closeOpenChecks(ctx context.Context, tx pgx.Tx) error {
	open, err := e.store.OpenProductionChecks(ctx, tx)
	if err != nil {
		return err
	}
	for i := range open {
		check := &open[i]
		if check.Project != e.cfg.Project {
			continue
		}
		if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			return e.closeOpenCheck(ctx, tx, *check)
		}); err != nil {
			pg.OnCommit(ctx, func() {
				e.log.Error("workflow: the boot leaves open a production check an earlier release opened, since its close failed; the boot goes on with the project's other checks",
					"issue", check.Issue, "mergeCommit", check.MergeSHA, "look", check.Looks, "error", err)
			})
		}
	}
	return nil
}

// closeTreesPastLinger makes due the saved close of the tree of root past its linger, or, with no
// root, of each tree of the project past its linger, as each boot does. It makes due only a close
// that a release before SAMI-1 put off to a production check's bound, which it did also for a check
// that later closed while its issue ran again; a close that waits for another reason, as a retry,
// keeps its time. It queues a close only for a root with no saved close of its tree at its
// generation: a second close would share the saved one's event and run it ahead of its time.
func (e *Engine) closeTreesPastLinger(ctx context.Context, tx pgx.Tx, root *record.Issue) error {
	if root == nil {
		moved, err := e.store.ExpediteLingerClosesPastLinger(ctx, tx, e.cfg.Project, e.now())
		if err != nil || len(moved) == 0 {
			return err
		}
		e.logOnCommit(ctx, "workflow: the boot made due the close of each tree past its linger that an earlier release put off", "trees", moved)
		return nil
	}
	moved, saved, err := e.store.ExpediteLingerCloseOf(ctx, tx, root.Key, e.now())
	if err != nil {
		return err
	}
	if moved {
		e.logOnCommit(ctx, "workflow: the last open production check of a tree past its linger closed; the close an earlier release put off is due", "tree", root.Key,
			"generation", root.Generation)
	}
	if saved {
		return nil
	}
	e.logOnCommit(ctx, "workflow: the last open production check of a tree past its linger closed; the tree's close is re-armed", "tree", root.Key,
		"generation", root.Generation)
	return e.enqueue(ctx, tx, root.Key, record.LingerClose{Generation: root.Generation})
}

func (e *Engine) closeOpenCheck(ctx context.Context, tx pgx.Tx, check record.ProductionCheck) error {
	e.logOnCommit(ctx, "workflow: the boot closed as not run an open production check an earlier release opened",
		"issue", check.Issue, "mergeCommit", check.MergeSHA, "look", check.Looks, "bound", check.BoundAt)
	if err := e.markCheckClosed(ctx, tx, &check, record.CheckNotRun, ""); err != nil {
		return err
	}
	if issue, err := e.store.Issue(ctx, tx, check.Issue); err != nil || issue == nil {
		return err
	}
	return e.checkClosed(ctx, tx, &check)
}

func (e *Engine) markCheckClosed(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, outcome record.CheckOutcome, replacedBy string) error {
	now := e.now()
	check.ClosedAt, check.Outcome, check.LookOpen = &now, outcome, false
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return err
	}
	e.retireLookOrLog(ctx, tx, *check)
	args := []any{"issue", check.Issue, "mergeCommit", check.MergeSHA, "outcome", outcome, "looks", check.Looks}
	if replacedBy != "" {
		args = append(args, "replacedBy", replacedBy)
	}
	e.logOnCommit(ctx, "workflow: production check closed", args...)
	return nil
}

// retireLookOrLog retires the task of a check's look from its claim, in a savepoint of its own. A
// retirement that fails, as for a check whose look's worker cannot be named, is logged and leaves
// the task to its claim's end: the check's close, the issue's or tree's close that closes it, and
// the issue's re-admission do not wait on the old worker.
func (e *Engine) retireLookOrLog(ctx context.Context, tx pgx.Tx, check record.ProductionCheck) {
	if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
		return e.retireLook(ctx, tx, check, false, "")
	}); err != nil {
		pg.OnCommit(ctx, func() {
			e.log.Error("workflow: the task of a production check's look stays with its claim, since its retirement failed",
				"issue", check.Issue, "mergeCommit", check.MergeSHA, "look", check.Looks, "role", check.Role, "error", err)
		})
	}
}

func (e *Engine) retireLook(ctx context.Context, tx pgx.Tx, check record.ProductionCheck, reported bool, token claim.Token) error {
	if check.Looks <= 0 {
		return nil
	}
	issue := record.Issue{Key: check.Issue, Project: check.Project}
	var named claim.Token
	var err error
	if token == "" {
		named, err = e.checkWorkerNamed(ctx, tx, issue, check)
	} else {
		var project string
		project, err = claim.ProjectToken(check.Project)
		if err == nil {
			named, err = record.SuperviseClaimNamed(project, check.Issue, check.Role, token)
		}
	}
	if err != nil {
		return err
	}
	return e.enqueue(ctx, tx, check.Issue, record.SuperviseRequest{Op: "retire_look", Tree: check.Tree, Role: check.Role, Claim: named,
		CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, Reported: reported})
}

func (e *Engine) RetireOpenLook(ctx context.Context, tx pgx.Tx, key string) error {
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, key)
	if err != nil {
		return err
	}
	for _, check := range checks {
		e.retireLookOrLog(ctx, tx, check)
	}
	return nil
}

func (e *Engine) checkIssue(ctx context.Context, tx pgx.Tx, check record.ProductionCheck) (record.Issue, record.Issue, error) {
	issue, err := e.store.Issue(ctx, tx, check.Issue)
	if err != nil {
		return record.Issue{}, record.Issue{}, err
	}
	if issue == nil {
		return record.Issue{}, record.Issue{}, fmt.Errorf("production check of %s: its issue is not recorded", check.Issue)
	}
	root, err := e.store.Issue(ctx, tx, check.Tree)
	if err != nil {
		return record.Issue{}, record.Issue{}, err
	}
	if root == nil {
		return record.Issue{}, record.Issue{}, fmt.Errorf("production check of %s: its tree root %s is not recorded", check.Issue, check.Tree)
	}
	return *issue, *root, nil
}

// checkLookEnded applies the end of a look that nobody reported: the check closes as not run, since
// the daemon starts no further look.
func (e *Engine) checkLookEnded(ctx context.Context, tx pgx.Tx, fact intake.CheckLookEnded) (intake.Result, error) {
	check, err := e.store.ProductionCheckAt(ctx, tx, fact.Issue, fact.OpenedAt)
	if err != nil || check == nil || !check.Open() || !check.LookOpen || check.Looks != fact.Look {
		return intake.Result{}, err
	}
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	e.logOnCommit(ctx, "workflow: a production check look ended without a report; the check closes as not run", "issue", check.Issue,
		"mergeCommit", check.MergeSHA, "look", check.Looks, "cause", fact.Cause)
	return intake.Result{}, e.closeCheck(ctx, tx, check, record.CheckNotRun)
=======
	first, err := e.store.MarkProcessed(ctx, tx, string(record.ProductionCheckHeldNotice), check.Issue+":"+check.ID())
	if err != nil {
		return intake.Result{}, err
	}
	if first {
		issue, err := e.store.Issue(ctx, tx, check.Issue)
		if err != nil {
			return intake.Result{}, err
		}
		parked := issue != nil && record.VerificationParked(*issue)
		next := "The check closes as not run."
		switch {
		case parked && check.Last:
			next = "The issue is parked, so the check stays open, and its last look starts again when the issue resumes."
		case !check.Last:
			next = fmt.Sprintf("Legion checks again at its ordinary retry time and starts %s if it can run. The final look is due at %s.",
				check.Role, check.BoundAt.UTC().Format(time.RFC3339))
			if parked {
				next += " While the issue is parked no look starts, and the next one waits for its resume."
			}
		}
		notice := record.Notice{Kind: record.ProductionCheckHeldNotice, Role: check.Role,
			Reason: fmt.Sprintf("Production check of %s#%d on %s: %s %s",
				check.Repo, check.Number, check.Issue, fact.Cause, next)}
		if err := e.enqueue(ctx, tx, check.Issue, notice); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, e.endLook(ctx, tx, check, fact.Cause, time.Time{}, true)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
}

// checkWakeDue applies a look's wake that a release before SAMI-1 queued. The daemon starts no
// production look, so the wake closes its open check as not run.
func (e *Engine) checkWakeDue(ctx context.Context, tx pgx.Tx, fact intake.CheckWakeDue) (intake.Result, error) {
	if fact.LegacyRowID != 0 {
		if err := e.store.LockCheckWakeLease(ctx, tx, fact.Issue, fact.LegacyRowID, fact.LegacyLeaseToken, e.now()); err != nil {
			return intake.Result{}, err
		}
	}
	check, err := e.store.ProductionCheckAt(ctx, tx, fact.Issue, fact.OpenedAt)
	if err != nil || check == nil || !check.Open() {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: a production check's wake starts no look; the check closes as not run", "issue", fact.Issue,
		"mergeCommit", check.MergeSHA, "look", fact.Look, "reason", fact.Reason)
	return intake.Result{}, e.closeCheck(ctx, tx, check, record.CheckNotRun)
}

// checkBound applies a bound row that a release before SAMI-1 queued. A check has no bound and no
// last look now, so the row starts nothing.
func (e *Engine) checkBound(ctx context.Context, _ pgx.Tx, fact intake.CheckBound) (intake.Result, error) {
	e.logOnCommit(ctx, "workflow: a production check bound queued by an earlier release starts nothing", "issue", fact.Issue,
		"openedAt", fact.OpenedAt)
	return intake.Result{}, nil
}

// resumeChecks closes as not run each open production check of an issue that resumes: the daemon
// starts and resumes no production look.
func (e *Engine) resumeChecks(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for i := range checks {
		check := &checks[i]
		e.logOnCommit(ctx, "workflow: the issue resumed and its production check starts no look; the check closes as not run",
			"issue", issue.Key, "mergeCommit", check.MergeSHA, "look", check.Looks)
		if err := e.closeCheck(ctx, tx, check, record.CheckNotRun); err != nil {
			return err
		}
	}
	return nil
}
