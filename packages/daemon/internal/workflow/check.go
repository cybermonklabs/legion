package workflow

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/timewords"
)

const CheckLookBound = 2 * time.Hour

const CheckWakeFloor = time.Minute

const (
	wakeMerge  = "merge"
	wakeBound  = "bound"
	wakeNamed  = "check wake"
	wakeResult = "result"
	wakeRead   = "read"
)

func (e *Engine) checkRole() claim.Role { return e.cfg.ProductionCheckRole }

func (e *Engine) openCheck(ctx context.Context, tx pgx.Tx, issue record.Issue, merge record.Merge, wake bool) error {
	return e.openCheckWithSeq(ctx, tx, issue, merge, wake, 0, wakeMerge, merge.SHA)
}

func (e *Engine) openCheckWithSeq(ctx context.Context, tx pgx.Tx, issue record.Issue, merge record.Merge, wake bool, seq int64, cause, detail string) error {
	checks, err := e.store.ProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if err := e.closeEarlierChecks(ctx, tx, checks, issue.Generation, merge.SHA); err != nil {
		return err
	}
	role := e.checkRole()
	if role == "" {
		e.logOnCommit(ctx, "workflow: no production check: this project checks nothing in production", "issue", issue.Key,
			"mergeCommit", merge.SHA, "pullRequest", merge.Number)
		return nil
	}
	for i := range checks {
		existing := &checks[i]
		if e.checkStands(issue, *existing, merge) {
			state := "open"
			if !existing.Open() {
				state = "closed as " + string(existing.Outcome)
			}
			e.logOnCommit(ctx, "workflow: production check already opened for this merge", "issue", issue.Key,
				"generation", issue.Generation, "mergeCommit", merge.SHA, "state", state, "check", existing.OpenedAt)
			return nil
		}
	}
	now := e.now().Truncate(time.Microsecond)
	for _, existing := range checks {
		if existing.OpenedAt.After(now) {
			break
		}
		if now.Equal(existing.OpenedAt) {
			now = now.Add(time.Microsecond)
		}
	}
	task, err := e.mergingTask(ctx, tx, issue)
	if err == nil && merge.Number > 0 {
		if pr, readErr := e.pullRequest(ctx, tx, merge.Repo, merge.Number); readErr != nil {
			return readErr
		} else if pr != nil && pr.Task != "" {
			task = pr.Task
		}
	}
	if err != nil {
		return err
	}
	check := record.ProductionCheck{
		Issue: issue.Key, Project: issue.Project, Tree: issue.Tree, Repo: merge.Repo, Number: merge.Number, MergeSHA: merge.SHA,
		OpenedAt: now, BoundAt: now.Add(e.cfg.ProductionCheckBound), Role: role, Generation: issue.Generation, OpenedGeneration: issue.Generation,
		Task: task, RelookSeq: seq,
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.CheckBound{OpenedAt: check.OpenedAt}, check.BoundAt); err != nil {
		return err
	}
	first := "live"
	if wake {
		first = "wake"
	}
	e.logOnCommit(ctx, "workflow: production check opened", "issue", issue.Key, "generation", issue.Generation, "mergeCommit", merge.SHA,
		"pullRequest", merge.Number, "role", role, "bound", check.BoundAt, "firstLook", first)
	return e.startLook(ctx, tx, issue, &check, cause, detail, false)
}

func (e *Engine) closeOpenChecksBefore(ctx context.Context, tx pgx.Tx, issue string, generation uint64, replacedBy string) error {
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue)
	if err != nil {
		return err
	}
	return e.closeEarlierChecks(ctx, tx, checks, generation, replacedBy)
}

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

func (e *Engine) checksMerge(check record.ProductionCheck, merge record.Merge) bool {
	return e.sameRepository(check.Repo, merge.Repo) && check.Number == merge.Number &&
		(check.MergeSHA == "" || merge.SHA == "" || check.MergeSHA == merge.SHA)
}

func (e *Engine) checkStands(issue record.Issue, check record.ProductionCheck, merge record.Merge) bool {
	if issue.Phase == phase.Verifying || record.OnNextChange(issue) {
		return check.CountsFor(issue.Generation, merge)
	}
	return e.checkOfMerge(check, issue.Generation, merge)
}

func (e *Engine) checkOfMerge(check record.ProductionCheck, generation uint64, merge record.Merge) bool {
	opened := record.CheckGeneration(check)
	return (opened == 0 || opened == generation) && e.checksMerge(check, merge)
}

func (e *Engine) mergingTask(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return "", err
	}
	task, _ := stored.MergingTask()
	return task, nil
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

func (e *Engine) closeEarlierCheck(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for i := range checks {
		check := &checks[i]
		if ofRunBefore(*check, issue.Generation) || check.ReplacedAssessment(issue) {
			if err := e.markCheckClosed(ctx, tx, check, record.CheckNotRun, issue.Merge.SHA); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) earlierRunsOpenChecks(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.ProductionCheck, error) {
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(checks, func(check record.ProductionCheck) bool { return !ranAgain(issue, check) }), nil
}

func (e *Engine) startLook(ctx context.Context, tx pgx.Tx, issue record.Issue, check *record.ProductionCheck, cause, detail string, last bool) error {
	now := e.now()
	checks, unread, target, err := e.lookChecks(ctx, tx, issue, *check)
	if err != nil {
		return err
	}
	check.Looks++
	check.LookOpen, check.LookWakeAt = true, &now
	check.LastWakeKind, check.LastWakeDetail, check.LastWakeAt = cause, detail, &now
	check.WakeAt, check.Last = nil, last
	giveLookID(check)
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return err
	}
	start, err := e.lookStart(ctx, tx, issue, *check, checks, unread, target)
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
		return err
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.CheckLook{Look: check.Looks, OpenedAt: check.OpenedAt}, now.Add(CheckLookBound)); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: production check look started", "issue", issue.Key, "mergeCommit", check.MergeSHA, "look", check.Looks,
		"role", check.Role, "cause", cause, "detail", detail, "last", last, "checks", checks, "unread", unread)
	return nil
}

func (e *Engine) lookChecks(ctx context.Context, tx pgx.Tx, issue record.Issue, check record.ProductionCheck) ([]dispatch.CheckBlock, string, string, error) {
	read, err := e.store.NewestCheckRead(ctx, tx, issue.Key)
	if err != nil {
		return nil, "", "", err
	}
	checks, unread, answer := lookChecksOf(read)
	if unread != "" {
		if err := e.askCloseRead(ctx, tx, issue); err != nil {
			return nil, "", "", err
		}
	}
	target := check.MergeSHA
	if unread == "" && issue.Merge.SHA != "" && check.CountsFor(issue.Generation, issue.Merge) &&
		strings.EqualFold(check.Repo, issue.Merge.Repo) {
		stored, err := storedWaitOf(issue)
		if err != nil {
			return nil, "", "", err
		}
		if readCounted(read, stored, issue.Generation) {
			facts, err := record.CloseCheckFacts(ctx, e.store, tx, issue, e.cfg.RepositoryRenames, answer.Results.Checks)
			if err != nil {
				return nil, "", "", err
			}
			target = facts.LookTarget(answer)
		}
	}
	return checks, unread, target, nil
}

func lookChecksOf(read *record.CheckRead) (checks []dispatch.CheckBlock, unread string, answer record.CheckReadAnswer) {
	switch {
	case read == nil:
		return nil, noReadCause, answer
	case read.Failure != "":
		return nil, readFailedCause(read.Failure), answer
	}
	var ok bool
	if answer, ok = record.DecodeCheckAnswer(read.Answer); !ok {
		return nil, undecodedReadCause, record.CheckReadAnswer{}
	}
	for _, block := range answer.Results.Checks {
		if lookRunsCheck(&block) {
			checks = append(checks, block)
		}
	}
	return checks, "", answer
}

func lookRunsCheck(block *dispatch.CheckBlock) bool {
	return (block.When == dispatch.CheckAfterMerge || block.When == dispatch.CheckDefaultBranch) && block.CICheck == ""
}

func giveLookID(check *record.ProductionCheck) {
	check.LookID, check.LookIDLook, check.LookIDOpenedAt = rand.Text(), check.Looks, check.OpenedAt
}

func (e *Engine) lookStart(ctx context.Context, tx pgx.Tx, issue record.Issue, check record.ProductionCheck, checks []dispatch.CheckBlock, unread, target string) (record.SuperviseRequest, error) {
	named, err := e.checkWorkerNamed(ctx, tx, issue, check)
	if err != nil {
		return record.SuperviseRequest{}, err
	}
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role, Claim: named,
		Generation: issue.GenerationOf("start", check.Role), CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.LookID,
		Task: checkTask(issue, check, check.LookID, check.LastWakeKind, check.LastWakeDetail, check.Last, checks, unread, target)}, nil
}

const checkTaskLead = "Production check of "

func checkTask(issue record.Issue, check record.ProductionCheck, lookID, cause, detail string, last bool, checks []dispatch.CheckBlock, unread, target string) string {
	merge := check.MergeSHA
	if merge == "" {
		merge = "unknown, read it from the pull request on GitHub"
	}
	if target == "" {
		target = merge
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%s%s: %s.\n", checkTaskLead, issue.Key, issue.Title)
	if view := viewSentence(issue); view != "" {
		text.WriteString(view + "\n")
	}
	fmt.Fprintf(&text, "Repository %s, pull request %s, merge commit %s. Look %d, woken by %s.", check.Repo, prName(check.Repo, check.Number), merge, check.Looks, wokenBy(cause, detail))
	openedAt := check.OpenedAt.UTC().Format(time.RFC3339Nano)
	fmt.Fprintf(&text, " The check opened at `%s`: your report names it with check_opened_at `%s`.",
		openedAt, openedAt)
	if last {
		text.WriteString(" This is the last look: no look follows.")
	}
	if !strings.EqualFold(target, merge) {
		fmt.Fprintf(&text, "\nProduction target: merge commit %s, which contains the recorded merge.", target)
	}
	text.WriteByte('\n')
	text.WriteString(intake.LookIDLine(lookID))
	reassessment := check.ReassessmentReasons(issue)
	if len(reassessment) > 0 {
		fmt.Fprintf(&text, "\nReassess these carried production failures of next change %d at its retained merge:", issue.NextChange)
		for _, reason := range reassessment {
			fmt.Fprintf(&text, "\n- Failure %d, reported at %s: %s", reason.ID, reason.Since.UTC().Format(time.RFC3339Nano), reason.Text)
		}
		text.WriteString("\nA pending or failed assessment leaves this change and its child work open.")
	}
	switch {
	case unread != "":
		fmt.Fprintf(&text, "\nThe newest read of the Verification document is not usable, so this task lists no check. The cause: %s.", unread)
		fmt.Fprintf(&text, " The daemon asked for a fresh read of the checks. Read the checks yourself with `dispatch results --issue %s`.", issue.Key)
		text.WriteString(" Run each after_merge or default_branch check it lists that names no ci_check in production, and record each result with dispatch result.")
		fmt.Fprintf(&text, " Record a production or graph check's result at %s.", resultCommit(dispatch.CheckBlock{Subject: dispatch.CheckSubjectProduction}, merge))
		fmt.Fprintf(&text, " Record any other check's result at %s.", resultCommit(dispatch.CheckBlock{}, merge))
	case len(checks) == 0:
		text.WriteString("\nThe newest read of the Verification document names no check for this look to run. Record no result, and name the gap.")
	default:
		text.WriteString("\nRun each check below in production, and record each result with dispatch result.")
	}
	for _, block := range checks {
		basis := lookResultBasis(block, merge, target)
		if basis == "" {
			fmt.Fprintf(&text, "\nCheck %s, when %s: Dispatch names no applicable merge in %s. Read its checks again before recording a result.",
				block.BlockID, block.When, block.CIRepo)
			continue
		}
		fmt.Fprintf(&text, "\nCheck %s, when %s: record its result at %s.", block.BlockID, block.When, resultCommit(block, basis))
	}
	text.WriteString("\nDo what the deployment instructions say to reach production and read whether production carries the merge. " +
		"A production or graph check reads the current program deploy shown by dispatch results. " +
		"Its newest eligible observation decides, including fail after pass. " +
		"Keep earlier valid observations: supersession needs no retraction. Correct false evidence with a retraction. " +
		"A new deployment or changed observation input needs a new live observation. " +
		"Record missing deploy evidence as a failed live result only for a production or graph check. Dispatch reads it as not known. " +
		"For any other check, missing deploy evidence is no result: run it at the commit its line names and record what you observed. " +
		"The look can still be pending. " +
		"Do not invent a behaviour failure that nobody observed. " +
		"Then report with the legion tool's handoff_complete, check_opened_at and look_id from this task and a verdict, committing nothing. " +
		"Report pass once each check you run has a result that passes at its commit. " +
		"Report fail for a requirement observed as not met, and record that check's result as a fail with dispatch result. " +
		"A production or graph check's fail goes at the merge commit where dispatch results names no deploy of its program. " +
		"It goes there too where that deploy does not hold the merge. " +
		"Dispatch then reads that check as not known, and your report carries the fail. ")
	if len(reassessment) > 0 {
		text.WriteString("A fail leaves this next change open for its corrective work. Send it to no controller. ")
	} else {
		text.WriteString("A fail starts the next change of this issue, so send it to no controller. ")
	}
	text.WriteString("A defect outside this issue goes as your role prompt says for a defect outside the change. " +
		"An upgrade of Legion or another tool needs no window from a person, also when it restarts or replaces a daemon, running sessions or pods. It takes no ask.")
	if last {
		text.WriteString(" Report pending for a requirement still unobserved. " +
			"Keep a production or graph check's failed live result for missing deploy evidence, but record no invented behaviour result. " +
			"This last look's pending carries no wake_at and closes the check as not run. " +
			"Before reporting it, write on the pull request why the check did not run within the bound.")
	} else {
		text.WriteString(" Report pending when production does not carry the merge yet, or a requirement is still unobserved. " +
			"Name what is missing in the summary. " +
			"Keep a production or graph check's failed live result for missing deploy evidence, but record no invented behaviour result. " +
			"A pending report also carries wake_at, an RFC 3339 time: when you want your next look. " +
			"Besides it, only the look at the check's bound and the retry of a look nobody reported start one. " +
			"A time less than a minute ahead is moved out to a minute. " +
			"A time at or after the check's own bound starts no look of its own. " +
			"The session remains reachable between looks while its process is running. " +
			"A message does not start a look. " +
			"Your next look gives it a task naming the summary you gave as what woke it.")
	}
	text.WriteString(" Wait for nothing in this session: end the turn with the report.")
	return text.String()
}

func lookResultBasis(block dispatch.CheckBlock, merge, target string) string {
	if strings.TrimSpace(block.CIRepo) != "" {
		for _, compared := range block.ComparedWith {
			if compared.Kind == dispatch.CheckBasisBranch && compared.MergeCommit != "" {
				return compared.MergeCommit
			}
		}
		return ""
	}
	if block.When == dispatch.CheckAfterMerge {
		return target
	}
	return merge
}

func resultCommit(block dispatch.CheckBlock, merge string) string {
	switch block.Subject {
	case dispatch.CheckSubjectProduction, dispatch.CheckSubjectGraph:
		return "the commit dispatch results names as its program's deploy, which must hold merge commit " + merge
	default:
		return "a commit of the default branch that holds merge commit " + merge
	}
}

func wokenBy(cause, detail string) string {
	switch cause {
	case wakeMerge:
		return "the merge"
	case wakeBound:
		return "the bound: " + detail
	case wakeNamed:
		return "the wake named at the last look — " + detail
	case wakeResult:
		return "a result of check " + detail
	case wakeRead:
		return "a read of the checks " + detail
	default:
		return cause + " " + detail
	}
}

func boundText(bound time.Duration) string {
	switch {
	case bound == 24*time.Hour:
		return "1 day"
	case bound > 0 && bound%(24*time.Hour) == 0:
		return fmt.Sprintf("%d days", bound/(24*time.Hour))
	default:
		return timewords.Words(bound)
	}
}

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
	default:
		return refused("CHECK_VERDICT_REQUIRED", fmt.Sprintf("a production check report names a verdict of pass, pending or fail, not %q; this report changed nothing", fact.Verdict)), nil
	}
	check.LookOpen, check.FailedLooks = false, 0
	check.ResultFloor = max(check.ResultFloor, fact.ResultFloor)
	if outcome == "" {
		var wake time.Time
		if fact.WakeAt == nil {
			wake = e.lookRetry()
		} else {
			wake = *fact.WakeAt
		}
		check.WakeAt = e.clampWake(*check, wake)
	}
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return intake.Result{}, err
	}
	if err := e.retireLook(ctx, tx, *check, true, fact.Claim); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: production check look reported", "issue", check.Issue, "mergeCommit", check.MergeSHA, "look", check.Looks,
		"cause", check.LastWakeKind, "verdict", fact.Verdict)
	if outcome == "" {
		if err := e.endLookPending(ctx, tx, check, fact.Summary); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.judgeCheckIssue(ctx, tx, check.Issue)
	}
	if err := e.markCheckClosed(ctx, tx, check, outcome, ""); err != nil {
		return intake.Result{}, err
	}
	if outcome == record.CheckDefect {
		if err := e.productionFail(ctx, tx, check, fact.Summary); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, e.checkClosed(ctx, tx, check, outcome)
}

func (e *Engine) judgeCheckIssue(ctx context.Context, tx pgx.Tx, key string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	if record.OnNextChange(*issue) {
		return e.judgeOpenChange(ctx, tx, *issue, nil, false)
	}
	if issue.Phase != phase.Verifying {
		return nil
	}
	return e.judgeClose(ctx, tx, *issue)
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
	_, err = e.startChangeIfDue(ctx, tx, issue.Key)
	return err
}

func (e *Engine) endLook(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, cause string, at time.Time, startHeld bool) error {
	check.LookOpen = false
	if startHeld {
		check.WakeAt = nil
	} else {
		check.WakeAt = e.clampWake(*check, at)
	}
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return err
	}
	if !check.Last {
		if err := e.retireLook(ctx, tx, *check, false, ""); err != nil {
			return err
		}
	}
	e.logOnCommit(ctx, "workflow: production check look ended without a report", "issue", check.Issue, "mergeCommit", check.MergeSHA,
		"look", check.Looks, "cause", cause, "failedLooks", check.FailedLooks, "wake", check.WakeAt)
	var err error
	if startHeld && !check.Last {
		err = e.nameHoldRecheck(ctx, tx, check)
	} else {
		err = e.endLookPending(ctx, tx, check, "the retry of a look nobody reported: "+cause)
	}
	if err != nil {
		return err
	}
	return e.judgeCheckIssue(ctx, tx, check.Issue)
}

func (e *Engine) endFailedLook(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck) error {
	check.FailedLooks++
	return e.endLook(ctx, tx, check, failedLookCause(check.FailedLooks), e.failedLookRetry(*check), false)
}

func failedLookCause(failed int) string {
	if failed <= 1 {
		return "claim failed"
	}
	return fmt.Sprintf("claim failed, %d looks in a row", failed)
}

func (e *Engine) failedLookRetry(check record.ProductionCheck) time.Time {
	wait := CheckLookBound
	for failed := 1; failed < check.FailedLooks && e.now().Add(wait).Before(check.BoundAt); failed++ {
		wait *= 2
	}
	return e.now().Add(wait)
}

func (e *Engine) failedBetweenLooks(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck) error {
	check.FailedLooks++
	moved := false
	if at := e.failedLookRetry(*check); check.WakeAt != nil && at.After(*check.WakeAt) {
		check.WakeAt, moved = e.clampWake(*check, at), true
	}
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: production check role's claim failed between looks", "issue", check.Issue, "mergeCommit", check.MergeSHA,
		"look", check.Looks, "role", check.Role, "failedLooks", check.FailedLooks, "wake", check.WakeAt, "moved", moved)
	if !moved {
		return nil
	}
	if err := e.store.DropUnfencedCheckWakes(ctx, tx, *check); err != nil {
		return err
	}
	if err := e.nameWake(ctx, tx, check, "the retry of a look nobody reported: "+failedLookCause(check.FailedLooks)+" after the look ended"); err != nil {
		return err
	}
	return e.judgeCheckIssue(ctx, tx, check.Issue)
}

func checkRoleFailedReason(fact intake.ClaimFailed, check record.ProductionCheck, parked bool) string {
	said := deathReason(fact, false)
	if said == "" {
		said = fmt.Sprintf("the %s's claim failed before it reported the look", check.Role)
	}
	if fact.Cause != "" {
		said += "; its cause is " + string(fact.Cause)
	}
	if !check.Open() {
		return said + "; that was the check's last look, so the check closed as " + string(check.Outcome)
	}
	how := "with a fresh run, since its failure spent no budget"
	if fact.Budgets.Spent(fact.Limits) {
		how = "with one attempt left of the budget its failure spent"
	}
	var next string
	switch {
	case parked && check.Last:
		next = "the issue is parked, so the check's last look retries the claim when the issue resumes, " + how
	case check.WakeAt != nil:
		next = fmt.Sprintf("look %d retries the claim at %s %s", check.Looks+1, check.WakeAt.UTC().Format(time.RFC3339), how)
	default:
		next = fmt.Sprintf("the check's last look retries the claim at its bound, %s, %s", check.BoundAt.UTC().Format(time.RFC3339), how)
	}
	if parked && !check.Last {
		next += "; while the issue is parked no look starts, and the next one waits for its resume"
	}
	return fmt.Sprintf("%s; %s (failed looks in a row: %d)", said, next, check.FailedLooks)
}

func (e *Engine) endLookPending(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, reason string) error {
	if !check.Last {
		return e.nameWake(ctx, tx, check, reason)
	}
	issue, err := e.store.Issue(ctx, tx, check.Issue)
	if err != nil {
		return err
	}
	if issue != nil && record.VerificationParked(*issue) {
		e.logOnCommit(ctx, "workflow: the last look of a production check ended while its issue is parked; the check stays open and the resume starts that look again",
			"issue", check.Issue, "mergeCommit", check.MergeSHA, "look", check.Looks, "status", issue.Status, "reason", reason)
		return nil
	}
	return e.closeCheck(ctx, tx, check, record.CheckNotRun)
}

func (e *Engine) clampWake(check record.ProductionCheck, at time.Time) *time.Time {
	if floor := e.now().Add(CheckWakeFloor); at.Before(floor) {
		at = floor
	}
	if !at.Before(check.BoundAt) {
		return nil
	}
	at = at.Truncate(time.Microsecond)
	return &at
}

func (e *Engine) lookRetry() time.Time { return e.now().Add(CheckLookBound) }

func (e *Engine) nameWake(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, reason string) error {
	if check.WakeAt == nil {
		e.logOnCommit(ctx, "workflow: production check names no wake: it falls at or past the check's bound", "issue", check.Issue,
			"mergeCommit", check.MergeSHA, "look", check.Looks, "bound", check.BoundAt, "reason", reason)
		return nil
	}
	if err := e.enqueueAt(ctx, tx, check.Issue, record.CheckWakeDue{Look: check.Looks, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt, Reason: reason}, *check.WakeAt); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: production check wake named", "issue", check.Issue, "mergeCommit", check.MergeSHA, "look", check.Looks,
		"wake", *check.WakeAt, "reason", reason)
	return nil
}

func (e *Engine) nameHoldRecheck(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck) error {
	at := e.clampWake(*check, e.lookRetry())
	if at == nil {
		return nil
	}
	if err := e.enqueueAt(ctx, tx, check.Issue, record.CheckWakeDue{Look: check.Looks, OpenedAt: check.OpenedAt,
		Reason: "the production check's start hold cleared", RecheckHold: true}, *at); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: production check queues a held recheck", "issue", check.Issue,
		"mergeCommit", check.MergeSHA, "look", check.Looks, "recheck", *at)
	return nil
}

func (e *Engine) closeCheck(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, outcome record.CheckOutcome) error {
	if err := e.markCheckClosed(ctx, tx, check, outcome, ""); err != nil {
		return err
	}
	return e.checkClosed(ctx, tx, check, outcome)
}

func (e *Engine) checkClosed(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, outcome record.CheckOutcome) error {
	issue, root, err := e.checkIssue(ctx, tx, *check)
	if err != nil {
		return err
	}
	if record.RunsAgain(issue) {
		e.logOnCommit(ctx, "workflow: production check closed while its issue runs again; its claims and pod are the run's", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "phase", issue.Phase)
		if check.Reassesses(issue) {
			return e.askCloseRead(ctx, tx, issue)
		}
		return nil
	}
	openChecks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	named, err := e.checkWorkerNamed(ctx, tx, issue, *check)
	if err != nil {
		return err
	}
	if slot := check.FreshWorkerSlot(); slot == "" || tokenAgent(named) != slot {
		sharesWorker := false
		for _, open := range openChecks {
			if open.Role != check.Role {
				continue
			}
			sharesWorker, err = e.checksOn(ctx, tx, issue, open, named)
			if err != nil {
				return err
			}
			if sharesWorker {
				break
			}
		}
		retro, err := e.retroHoldsCheck(ctx, tx, issue, *check)
		if err != nil {
			return err
		}
		if !retro && !sharesWorker {
			if err := e.stopCheckWorker(ctx, tx, issue, *check, named); err != nil {
				return err
			}
		}
	}
	if issue.Phase == phase.Verifying {
		stored, err := storedWaitOf(issue)
		if err != nil {
			return err
		}
		check.OwedCloses = append(check.OwedCloses, record.OwedClose{ClosedAt: *check.ClosedAt, Outcome: check.Outcome,
			Generation: check.Generation, MergeSHA: check.MergeSHA, Entered: stored.Entered})
		if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
			return err
		}
		if err := e.askCloseRead(ctx, tx, issue); err != nil {
			return err
		}
		if record.Lingering(root, e.now()) && !claim.IsTreeRoot(issue.Key, issue.Tree) && len(openChecks) == 0 {
			retro, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			if retro == nil {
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
	if root.LingerUntil == nil || e.now().Before(*root.LingerUntil) {
		return nil
	}
	open, err := e.checksTheLingerWaitsOn(ctx, tx, root.Tree)
	if err != nil || len(open) > 0 {
		return err
	}
	e.logOnCommit(ctx, "workflow: the last open production check of a tree past its linger closed; the tree's close is re-armed", "tree", root.Key,
		"generation", root.Generation)
	return e.enqueue(ctx, tx, root.Key, record.LingerClose{Generation: root.Generation})
}

func (e *Engine) markCheckClosed(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, outcome record.CheckOutcome, replacedBy string) error {
	now := e.now()
	check.ClosedAt, check.Outcome, check.LookOpen = &now, outcome, false
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return err
	}
	if err := e.retireLook(ctx, tx, *check, false, ""); err != nil {
		return err
	}
	if slot := check.FreshWorkerSlot(); slot != "" {
		issue, err := e.store.Issue(ctx, tx, check.Issue)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("production check of %s: its issue is not recorded", check.Issue)
		}
		named, err := e.checkWorkerNamed(ctx, tx, *issue, *check)
		if err != nil {
			return err
		}
		if tokenAgent(named) == slot {
			if err := e.stopCheckWorker(ctx, tx, *issue, *check, named); err != nil {
				return err
			}
		}
	}
	args := []any{"issue", check.Issue, "mergeCommit", check.MergeSHA, "outcome", outcome, "looks", check.Looks}
	if replacedBy != "" {
		args = append(args, "replacedBy", replacedBy)
	}
	e.logOnCommit(ctx, "workflow: production check closed", args...)
	return nil
}

func (e *Engine) stopCheckWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, check record.ProductionCheck, named claim.Token) error {
	return e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "issue_close", Tree: check.Tree, Role: check.Role, Claim: named,
		Generation: issue.Generation, Reason: fmt.Sprintf("%s's production check closed as %s", issue.Key, check.Outcome)})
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
		if err := e.retireLook(ctx, tx, check, false, ""); err != nil {
			return err
		}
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

func (e *Engine) checkLookEnded(ctx context.Context, tx pgx.Tx, fact intake.CheckLookEnded) (intake.Result, error) {
	check, err := e.store.ProductionCheckAt(ctx, tx, fact.Issue, fact.OpenedAt)
	if err != nil || check == nil || !check.Open() || !check.LookOpen || check.Looks != fact.Look {
		return intake.Result{}, err
	}
	if fact.StartHeld {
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
			}
			if parked && !check.Last {
				next += " While the issue is parked no look starts, and the next one waits for its resume."
			}
			notice := record.ControllerNotice{Kind: record.ProductionCheckHeldNotice, Role: check.Role,
				Reason: fmt.Sprintf("Production check of %s#%d on %s: %s %s",
					check.Repo, check.Number, check.Issue, fact.Cause, next)}
			if err := e.enqueue(ctx, tx, check.Issue, notice); err != nil {
				return intake.Result{}, err
			}
		}
		return intake.Result{}, e.endLook(ctx, tx, check, fact.Cause, time.Time{}, true)
	}
	return intake.Result{}, e.endLook(ctx, tx, check, fact.Cause, e.lookRetry(), false)
}

func (e *Engine) checkWakeDue(ctx context.Context, tx pgx.Tx, fact intake.CheckWakeDue) (intake.Result, error) {
	check, err := e.store.ProductionCheckAt(ctx, tx, fact.Issue, fact.OpenedAt)
	if err != nil {
		return intake.Result{}, err
	}
	var why string
	var issue record.Issue
	switch {
	case check == nil:
		why = "the row names no recorded production check"
	case !check.Open():
		why = fmt.Sprintf("the check closed as %s", check.Outcome)
	case check.Looks != fact.Look:
		why = fmt.Sprintf("the check is at look %d", check.Looks)
	case check.LookOpen:
		why = fmt.Sprintf("look %d is open", check.Looks)
	case fact.RecheckHold && !check.CanRecheckHold(fact.Look, e.now()):
		why = "the held look no longer waits for a recheck"
	case !fact.WakeAt.IsZero() && (check.WakeAt == nil || !check.WakeAt.Equal(fact.WakeAt)):
		why = fmt.Sprintf("the check no longer names the wake at %s", fact.WakeAt.UTC().Format(time.RFC3339))
	}
	if why == "" {
		if issue, _, err = e.checkIssue(ctx, tx, *check); err != nil {
			return intake.Result{}, err
		}
		if record.VerificationParked(issue) {
			why = "its issue is parked in " + issue.Status
		}
	}
	if why != "" {
		e.logOnCommit(ctx, "workflow: production check wake starts no look", "issue", fact.Issue, "look", fact.Look,
			"reason", fact.Reason, "why", why)
		return intake.Result{}, nil
	}
	if !check.CanRunIn(issue) {
		e.logOnCommit(ctx, "workflow: production check wake deferred while its issue runs again", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "look", check.Looks, "phase", issue.Phase, "reason", fact.Reason)
		if fact.RecheckHold {
			return intake.Result{}, e.nameHoldRecheck(ctx, tx, check)
		}
		check.WakeAt = e.clampWake(*check, e.lookRetry())
		if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.nameWake(ctx, tx, check, fact.Reason)
	}
	return intake.Result{}, e.startLook(ctx, tx, issue, check, wakeNamed, fact.Reason, false)
}

func (e *Engine) checkBound(ctx context.Context, tx pgx.Tx, fact intake.CheckBound) (intake.Result, error) {
	check, err := e.checkNamedOrNewest(ctx, tx, fact.Issue, fact.OpenedAt)
	if err != nil || check == nil || !check.Open() || check.Last {
		return intake.Result{}, err
	}
	issue, _, err := e.checkIssue(ctx, tx, *check)
	if err != nil {
		return intake.Result{}, err
	}
	if record.VerificationParked(issue) {
		e.logOnCommit(ctx, "workflow: production check bound queues and starts nothing while its issue is parked", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "status", issue.Status, "look", check.Looks, "lookOpen", check.LookOpen)
		return intake.Result{}, nil
	}
	now := e.now()
	if now.Before(check.BoundAt) {
		e.logOnCommit(ctx, "workflow: a production check bound of an earlier check came due; deferred to the check's own", "issue", check.Issue, "bound", check.BoundAt)
		return intake.Result{}, e.enqueueAt(ctx, tx, check.Issue, record.CheckBound{OpenedAt: check.OpenedAt}, check.BoundAt)
	}
	if check.LookOpen {
		e.logOnCommit(ctx, "workflow: production check bound deferred while a look is open", "issue", check.Issue, "mergeCommit", check.MergeSHA, "look", check.Looks)
		return intake.Result{}, e.enqueueAt(ctx, tx, check.Issue, record.CheckBound{OpenedAt: check.OpenedAt}, now.Add(CheckLookBound))
	}
	if !check.CanRunIn(issue) {
		e.logOnCommit(ctx, "workflow: production check bound came due while its issue runs again", "issue", issue.Key, "mergeCommit", check.MergeSHA, "phase", issue.Phase)
		return intake.Result{}, e.closeCheck(ctx, tx, check, record.CheckNotRun)
	}
	return intake.Result{}, e.startBoundLook(ctx, tx, issue, check)
}

func (e *Engine) startBoundLook(ctx context.Context, tx pgx.Tx, issue record.Issue, check *record.ProductionCheck) error {
	return e.startLook(ctx, tx, issue, check, wakeBound,
		fmt.Sprintf("%s since the check opened", boundText(check.BoundAt.Sub(check.OpenedAt))), true)
}

func (e *Engine) resumeChecks(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	now := e.now()
	for i := range checks {
		check := &checks[i]
		if !check.CanRunIn(issue) {
			continue
		}
		switch {
		case check.LookOpen:
			if err := e.resumeOpenLook(ctx, tx, issue, check, now); err != nil {
				return err
			}
		case check.Last:
			if err := e.startLook(ctx, tx, issue, check, check.LastWakeKind, check.LastWakeDetail, true); err != nil {
				return err
			}
		case !now.Before(check.BoundAt):
			if err := e.startBoundLook(ctx, tx, issue, check); err != nil {
				return err
			}
		case check.WakeAt == nil || !check.WakeAt.After(now):
			check.WakeAt = e.clampWake(*check, now)
			if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
				return err
			}
			if err := e.nameWake(ctx, tx, check, "the issue resumed after a park that dropped this wake"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) resumeOpenLook(ctx context.Context, tx pgx.Tx, issue record.Issue, check *record.ProductionCheck, now time.Time) error {
	if !check.Last && !now.Before(check.BoundAt) {
		if err := e.enqueue(ctx, tx, issue.Key, record.CheckBound{OpenedAt: check.OpenedAt}); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: the issue resumed with a look open past the check's bound; the bound its park dropped is due now",
			"issue", issue.Key, "mergeCommit", check.MergeSHA, "look", check.Looks)
	}
	runs, err := e.lookHasChecker(ctx, tx, issue, *check)
	if err != nil || runs {
		return err
	}
	checks, unread, target, err := e.lookChecks(ctx, tx, issue, *check)
	if err != nil {
		return err
	}
	start, err := e.lookStart(ctx, tx, issue, *check, checks, unread, target)
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the issue resumed with a look open and no checker on it; the look's start is queued again",
		"issue", issue.Key, "mergeCommit", check.MergeSHA, "look", check.Looks, "role", check.Role)
	return nil
}

func (e *Engine) lookHasChecker(ctx context.Context, tx pgx.Tx, issue record.Issue, check record.ProductionCheck) (bool, error) {
	_, root, err := e.checkIssue(ctx, tx, check)
	if err != nil {
		return false, err
	}
	worker, err := checkWorker(ctx, e.store, tx, issue, check)
	if err != nil || worker == "" {
		return false, err
	}
	run, err := e.store.RoleRun(ctx, tx, worker, issue, check.Role)
	if err != nil {
		return false, err
	}
	stop := ActingStop(run, root)
	for _, queued := range run.Queued {
		start := queued.Request
		if queued.ID > stop && start.Op == "start" &&
			record.LookHolds(&issue, &check, start.Role, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID) {
			return true, nil
		}
	}
	held := run.Claim
	return stop == 0 && held != nil && !held.RunsNothing() && held.Pending != nil &&
		record.LookHolds(&issue, &check, held.Role, held.Pending.CheckLook, held.Pending.LookID), nil
}
