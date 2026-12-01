package workflow

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A fix is the first implementation step of a task started again beside the task's other steps,
// because a check that a CI job runs failed at the task's head (record.TaskFix). The fix rule
// (fixRule) is the one place that decides what a failure of such a check does: it runs at the
// tail of every fact that names an issue (apply), over the check states the daemon holds
// (checkState), so a failure is judged once, in the transaction of the fact that made it known.

// taskHead is where the task of pr's issue stands: the repository and the head of its open pull
// request, which the task's checks are read at, and "" where the issue has no open pull request.
func taskHead(pr *record.PullRequest) (repo, head string) {
	if pr == nil || pr.State != record.PullRequestOpen {
		return "", ""
	}
	return pr.Repo, pr.HeadSHA
}

// failedChecks is each check of head's set that fails there by the rule of a CI check
// (record.CIVerdict's CIFailed), in the set's order, with its state. A set not held fails nothing.
func failedChecks(head record.HeadStates) []record.CheckState {
	var failed []record.CheckState
	for _, check := range head.Checks {
		state, held := head.States[check]
		if record.CIVerdict(state, held) == record.CIFailed {
			failed = append(failed, state)
		}
	}
	return failed
}

// firstImplementation is the place of the first step of w's task whose recorded type is
// implementation (record.PlanStep.Type), which a fix runs again; false for a task with none.
func firstImplementation(w Walk) (int, bool) {
	for i, step := range w.Steps {
		if step.Type == plan.TypeImplementation {
			return i + 1, true
		}
	}
	return 0, false
}

// taskRuns says whether the task of w's run stands running: a task of a stored walk in
// record.TaskRunning, and the task of a run with no plan rows while its issue is in the workflow.
func taskRuns(issue record.Issue, w Walk) bool {
	if w.Stored {
		return w.State == record.TaskRunning
	}
	return InWorkflow(issue)
}

// atTaskEnd says whether issue stands at its task's end: held before its retro for its fix or
// for its CI. A hold for the fix from a step before the end (besideFix) is no end.
func atTaskEnd(issue record.Issue) bool {
	return fixOrCIHold(issue) && issue.Hold.From == phase.Retro
}

// fixPass is what one run of the fix rule read of an issue: its record, its walk, its pull request
// (nil for none), its task's head, the task's open fix (nil for none) and whether its run takes a
// fix.
type fixPass struct {
	issue   record.Issue
	w       Walk
	pr      *record.PullRequest
	head    string
	open    *record.TaskFix
	fixesCI bool
}

// fixRule is the one place a failure of a check that a CI job runs at the task's head is decided,
// applied at the tail of every fact that names the issue key. It takes each failure at the head
// (fixFailures), then reads again the end of a task held before its retro (releaseRetroHold),
// which the fact's failures, its states and its fix's end can all change.
func (e *Engine) fixRule(ctx context.Context, tx pgx.Tx, key string) error {
	if err := e.fixFailures(ctx, tx, key); err != nil {
		return err
	}
	return e.releaseRetroHold(ctx, tx, key)
}

// fixFailures takes the failures at the head of the issue key's task. It returns where the task
// does not run (taskRuns) or has no head (taskHead), and otherwise takes each check that fails at
// the head (failedChecks), in the set's order, to the first of these that applies, by the check's
// failure row at that head (record.CIFailure), which says whom the failure went to:
//
//   - a fix of the task is open (reading its job or running), wherever the task stands: the
//     failure joins that fix, and the implementer gets it as a repair assignment of its fix where
//     the fix runs (assignRepair; a fix still reading its job names it in its task). A failure
//     some fix took already needs nothing. No second fix starts while one is open.
//   - the task stands at its retro or its merge: the failure goes to the merger, which reads
//     GitHub, and nothing else is done.
//   - the task is held at its end (atTaskEnd): where no fix ran for the check at that head and
//     the task takes a fix and has an implementation step, a fix starts (openFix); else its owner
//     is told once (endFailure).
//   - before the task's end, for a task that takes a fix (a stored walk, record.PlanTask.FixesCI),
//     a failure no one was given yet: where the task's implementation step runs, it goes to that
//     step, whose implementer gets it as a repair assignment of that step (assignRepair); where a
//     step after the task's first implementation step runs or waits, a fix starts (openFix);
//     before the first implementation step nothing is written, and that step's start names the
//     failure.
//
// So a failure is assigned once for each check at each head, by the fix's start or by one
// assignment row, whichever of Dispatch's state and the listener's settlement came first: the
// settlement's report assigns nothing (reportRuns).
//
// A task that takes no fix gets nothing of this rule before its end, and its CI settlements are
// told as before (tellChecks).
func (e *Engine) fixFailures(ctx context.Context, tx pgx.Tx, key string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	pr, err := e.store.PullRequest(ctx, tx, key)
	if err != nil {
		return err
	}
	repo, head := taskHead(pr)
	if head == "" {
		return nil
	}
	held, err := e.store.HeadStates(ctx, tx, key, repo, head)
	if err != nil {
		return err
	}
	failed := failedChecks(held)
	if len(failed) == 0 {
		return nil
	}
	w, err := e.walk(ctx, tx, *issue)
	if err != nil || !taskRuns(*issue, w) {
		return err
	}
	pass := &fixPass{issue: *issue, w: w, pr: pr, head: head}
	if w.Stored {
		if pass.open, err = e.store.RunningFix(ctx, tx, key, issue.Generation, w.Task); err != nil {
			return err
		}
		if pass.fixesCI, err = e.store.RunFixesCI(ctx, tx, key, issue.Generation); err != nil {
			return err
		}
	}
	for _, state := range failed {
		if err := e.fixFailure(ctx, tx, pass, state); err != nil {
			return err
		}
	}
	return nil
}

// fixFailure takes the failure of state's check at the pass's head to the first branch of the
// fix rule that applies (fixFailures).
func (e *Engine) fixFailure(ctx context.Context, tx pgx.Tx, pass *fixPass, state record.CheckState) error {
	issue, w := pass.issue, pass.w
	row, err := e.store.CIFailureAt(ctx, tx, issue.Key, issue.Generation, w.Task, state.Check, pass.head)
	if err != nil {
		return err
	}
	failure := record.CIFailure{Issue: issue.Key, Generation: issue.Generation, Task: w.Task, Check: state.Check, Head: pass.head, At: e.now()}
	switch {
	case pass.open != nil:
		return e.joinFix(ctx, tx, pass, state, row, failure)
	case record.StandsIn(issue, phase.Retro, phase.Merging) && !atTaskEnd(issue):
		if row != nil {
			return nil
		}
		failure.WentTo = record.CIFailureToMerger
		_, err := e.store.PutCIFailure(ctx, tx, failure)
		return err
	case atTaskEnd(issue):
		return e.endFailure(ctx, tx, pass, state, row, failure)
	case !w.Stored || !pass.fixesCI || row != nil:
		return nil
	}
	first, hasImplementation := firstImplementation(w)
	role, typ, _ := stepOfWalk(w, w.Place)
	switch {
	case typ == plan.TypeImplementation:
		readers, err := e.ciReaders(ctx, tx, issue, w)
		if err != nil {
			return err
		}
		reader := stepReaderOf(readers, roleRecipient{issue: issue.Key, role: claim.Role(role)})
		if reader == nil {
			return nil
		}
		failure.WentTo = record.CIFailureToImplementer
		if _, err := e.store.PutCIFailure(ctx, tx, failure); err != nil {
			return err
		}
		return e.assignRepair(ctx, tx, pass, state, *reader, " Fix it in this step.")
	case hasImplementation && w.Place.Kind == record.PlaceStep && w.Place.Position > first:
		return e.openFix(ctx, tx, pass, first, failure, nil)
	}
	return nil
}

// endFailure is the fix rule's branch of a task held at its end (atTaskEnd) with no fix open,
// row being the failure's row at the head, nil for none. A fix runs once for each check at each
// head, and the end is judged by the row's fix and whether its owner was told, never by whether a
// row exists, so a row of the implementer's or the merger's blocks neither: where no fix ran for
// the check at the head (no row, or a row of no fix) and the task takes a fix and has an
// implementation step, a fix starts there (openFix), the row taking its number; else its owner is
// told once, by one ci-failed notice (record.Store.TellOwnerOnce, ciFailedNotice), the row the
// owner's where none was written. A row that says its owner was told asks nothing more of the
// store: the tell would change no row and answer false.
func (e *Engine) endFailure(ctx context.Context, tx pgx.Tx, pass *fixPass, state record.CheckState, row *record.CIFailure, failure record.CIFailure) error {
	issue, w := pass.issue, pass.w
	fixed := row != nil && row.Fix > 0
	if first, hasImplementation := firstImplementation(w); !fixed && w.Stored && pass.fixesCI && hasImplementation {
		return e.openFix(ctx, tx, pass, first, failure, row)
	}
	switch {
	case row == nil:
		failure.WentTo = record.CIFailureToOwner
		if _, err := e.store.PutCIFailure(ctx, tx, failure); err != nil {
			return err
		}
	case row.OwnerTold:
		return nil
	}
	told, err := e.store.TellOwnerOnce(ctx, tx, issue.Key, issue.Generation, w.Task, state.Check, pass.head)
	if err != nil || !told {
		return err
	}
	e.logOnCommit(ctx, "workflow: a failed CI check at a task's end that no fix takes is told to its owner", "issue", issue.Key, "task", w.Task,
		"check", state.Check, "head", pass.head, "fixEnded", fixed)
	acts, err := e.ciActsOf(ctx, tx, issue, w)
	if err != nil {
		return err
	}
	why := "no fix takes it"
	if fixed {
		why += ": its one fix ended"
	}
	return e.notice(ctx, tx, issue.Key, ciFailedNotice(issue, w, state.Check, pass.head, why, acts))
}

// ciFailedNotice is the ci-failed notice to the owner of issue, on w, the walk of its run, of
// check failing at head where no fix takes it, why saying what keeps a fix from it: what failed,
// and the owner's acts (acts, ciActsOf): the move back, and the stop of its task only where that
// stop is taken.
func ciFailedNotice(issue record.Issue, w Walk, check, head, why string, acts ciActs) record.Notice {
	return record.Notice{Kind: "ci-failed", Role: claim.RoleArchitect, Phase: record.StandsAt(issue), Reason: fmt.Sprintf(
		"Check %s fails at %s of task %s of %s, and %s. Decide with the person: %s.", check, head, w.Task, issue.Key, why, acts.decide())}
}

// stepEntry is the open entry of role's phases row of issue, one raised that its completion has
// not ended, and 0 where the row holds none: whether role's step runs, and the work it runs.
func (e *Engine) stepEntry(ctx context.Context, tx pgx.Tx, issue string, role claim.Role) (int64, error) {
	row, err := e.phaseRow(ctx, tx, issue, role)
	if err != nil || row.Completed() {
		return 0, err
	}
	return row.Entry, nil
}

// joinFix is the fix rule's branch of an open fix of the task, pass.open: a failure that no fix
// took (no row, or a row of the implementer, the merger or the owner) joins it, and the
// implementer gets its repair assignment for the fix where the fix runs (assignRepair). A failure
// some fix took already needs nothing.
func (e *Engine) joinFix(ctx context.Context, tx pgx.Tx, pass *fixPass, state record.CheckState, row *record.CIFailure, failure record.CIFailure) error {
	fix := pass.open
	switch {
	case row != nil && row.Fix > 0:
		return nil
	case row == nil:
		failure.WentTo, failure.Fix = record.CIFailureToFix, fix.Fix
		if _, err := e.store.PutCIFailure(ctx, tx, failure); err != nil {
			return err
		}
	default:
		if err := e.store.MarkCIFailureFix(ctx, tx, failure.Issue, failure.Generation, failure.Task, failure.Check, failure.Head, fix.Fix); err != nil {
			return err
		}
	}
	if fix.State != record.FixRunning {
		return nil
	}
	return e.assignRepair(ctx, tx, pass, state, *fixReader(*fix), " It is part of your fix.")
}

// openFix starts fix of the task of the pass for failure's check at the pass's head, at place, the
// task's first implementation step: the fix reads its failed job first (record.FixReading), the
// failure names it, its row written, or row, the one there already, given the fix's number
// (record.Store.MarkCIFailureFix), and one read of the job is queued (record.FixJobRead), whose
// answer starts the fix's step. A task held at its end for its CI is held for its fix from then
// on, from retro still. Each other check that fails at the head in the same pass joins it
// (joinFix), since the pass now holds it open. A merge forward of the head the implementer owes
// does not delay it: the fix takes that merge as its own first work (takeOwedMerge). A fix whose own
// branch cannot be named (claim.BesideBranch) opens not at all: the owner is told once instead
// (refuseFixName), and every other fact of the issue goes on.
func (e *Engine) openFix(ctx context.Context, tx pgx.Tx, pass *fixPass, place int, failure record.CIFailure, row *record.CIFailure) error {
	issue, w, check := pass.issue, pass.w, failure.Check
	latest, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil {
		return err
	}
	// The last fix ended while a step beside it runs, and the way after it waits for that step's
	// end (afterFix). A fix opened now could not take that step's commits, which stay on its
	// branch beside the last fix until its run ends, so the failure waits with no row written: the
	// fix rule reads it again at the fact that takes the way.
	if latest != nil && latest.State == record.FixEnded && latest.Way == 0 {
		e.logOnCommit(ctx, "workflow: a failed CI check waits for the way after the last fix", "issue", issue.Key, "task", w.Task,
			"fix", latest.Fix, "check", check, "head", pass.head)
		return nil
	}
	number := 1
	if latest != nil {
		number = latest.Fix + 1
	}
	_, err = claim.BesideBranch(issue.Key, issue.Generation, w.Task, number, claim.RoleImplementer)
	if err != nil {
		return e.refuseFixName(ctx, tx, pass, failure, row, err)
	}
	fix := record.TaskFix{Issue: issue.Key, Generation: issue.Generation, Task: w.Task, Fix: number, State: record.FixReading,
		Check: check, Head: pass.head, Place: place}
	if err := e.store.PutFix(ctx, tx, fix); err != nil {
		return err
	}
	if err := e.takeOwedMerge(ctx, tx, pass, number); err != nil {
		return err
	}
	if row != nil {
		if err := e.store.MarkCIFailureFix(ctx, tx, issue.Key, issue.Generation, w.Task, check, pass.head, number); err != nil {
			return err
		}
	} else {
		failure.WentTo, failure.Fix = record.CIFailureToFix, number
		if _, err := e.store.PutCIFailure(ctx, tx, failure); err != nil {
			return err
		}
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.FixJobRead{Generation: issue.Generation, Task: w.Task, Fix: number, Check: check, Head: pass.head}); err != nil {
		return err
	}
	if record.HeldFor(issue, record.HoldForCI) {
		hold := *issue.Hold
		hold.Reason = record.HoldForFix
		issue.Hold = &hold
		if err := e.WriteIssue(ctx, tx, issue); err != nil {
			return err
		}
		pass.issue = issue
	}
	pass.open = &fix
	e.logOnCommit(ctx, "workflow: a failed CI check starts a fix beside the task's steps", "issue", issue.Key, "task", w.Task,
		"fix", number, "check", check, "head", pass.head, "place", place, "phase", issue.Phase)
	return nil
}

// ciFailureSentence is the sentence that names a failure of state's check at head: the check, the
// head and how its CI job ended (its ci_case). The daemon holds no name of the job before a fix
// reads it, so the job is the check's.
func ciFailureSentence(state record.CheckState, head string) string {
	return fmt.Sprintf("Check %s fails at %s: CI job of the check ended %s.", state.Check, head, state.CICase)
}

// assignRepair gives the implementer its one repair assignment of the failure of state's check at
// the pass's head (record.CINewsAssignment), for reader, the implementer's current work: the fix
// it runs (record.CIReader.Fix), or its own implementation step, fix 0. The assignment's
// sentence names the failure (ciFailureSentence) and ends with act. It is the fix rule's one way
// to assign a repair besides the fix's own start task, so a failure is assigned once for each
// check at each head, whichever of Dispatch's state and the listener's settlement came first.
func (e *Engine) assignRepair(ctx context.Context, tx pgx.Tx, pass *fixPass, state record.CheckState, reader record.CIReader, act string) error {
	issue := pass.issue
	addressed, err := e.addressRoles(issue.Project, []roleRecipient{{issue: issue.Key, role: claim.RoleImplementer, row: issue.Key}}, nil)
	if err != nil {
		return err
	}
	for _, to := range addressed {
		if err := e.enqueue(ctx, tx, to.issue, record.CINews{Purpose: record.CINewsAssignment, Role: string(to.token), Generation: issue.Generation,
			Task: pass.w.Task, Repo: pass.pr.Repo, PullRequest: pass.pr.Number, Head: pass.head, Reader: &reader,
			Assigned: &record.CIAssigned{Check: state.Check, Head: pass.head, CICase: state.CICase, Fix: reader.Fix},
			Body:     ciFailureSentence(state, pass.head) + act}); err != nil {
			return err
		}
	}
	return nil
}

// fixRunsAt says whether the run at place is the run of the step the running fix of issue's task
// runs again (Issue.RunningFix): that run stands beside the issue's own step while the fix runs,
// and the fix's end ends it (endFix). A fix still reading its job has started no run.
func (e *Engine) fixRunsAt(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, place record.StepPlace) (bool, error) {
	if issue.RunningFix == 0 || !w.Stored || place.Kind != record.PlaceStep || place.Task != w.Task {
		return false, nil
	}
	fix, err := e.store.RunningFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil || fix == nil {
		return false, err
	}
	return fix.State == record.FixRunning && fix.Place == place.Place, nil
}

// fixBranchOf is the fix's own branch F (claim.BesideBranch of the implementer) that every start and
// resume of fix carries (startMarks.fixBranch), whether or not a push of it is recorded: the shim
// reads origin for it, and makes the fix's working copy at its head where origin holds it, so a fix
// that pushed at an update round's ask goes on from its own commits on a new pod.
func (e *Engine) fixBranchOf(issue record.Issue, fix record.TaskFix) string {
	branch, _ := e.besideBranchOf(issue, fix.Task, fix.Fix, claim.RoleImplementer)
	return branch
}

// refuseFixName refuses to open a fix of the task of pass for failure's check, failing at the
// pass's head, where the name of the fix's own branch cannot be made (claim.BesideBranch's err):
// the failure is the owner's, its row written where none was, and the owner is told once for the
// check at that head, by one ci-failed notice naming the task and the error; no fix opens, nothing
// of a fix is delivered, and the fact goes on.
func (e *Engine) refuseFixName(ctx context.Context, tx pgx.Tx, pass *fixPass, failure record.CIFailure, row *record.CIFailure, err error) error {
	issue, w, check := pass.issue, pass.w, failure.Check
	e.log.Error("workflow: a fix of this task cannot be opened: no branch beside it can be named", "issue", issue.Key,
		"generation", issue.Generation, "task", w.Task, "check", check, "head", pass.head, "error", err)
	if row == nil {
		failure.WentTo = record.CIFailureToOwner
		if _, err := e.store.PutCIFailure(ctx, tx, failure); err != nil {
			return err
		}
	}
	told, err2 := e.store.TellOwnerOnce(ctx, tx, issue.Key, issue.Generation, w.Task, check, pass.head)
	if err2 != nil || !told {
		return err2
	}
	acts, err2 := e.ciActsOf(ctx, tx, issue, w)
	if err2 != nil {
		return err2
	}
	why := fmt.Sprintf("no fix of task %s can run: Legion cannot name a branch beside it (%v)", w.Task, err)
	return e.notice(ctx, tx, issue.Key, ciFailedNotice(issue, w, check, pass.head, why, acts))
}

// besideStepSentence is what the task of a step that starts beside a fix says of it (fixLines),
// from the start's facts (startFacts): the fix runs, its failure is the fix's, and, where the step
// has a branch of its own (facts.Branch, "" for the reviewer, which creates no commit), that it
// pushes only there, names that branch and its commits in its report, records each result at the
// pull request's head, and what it does where GitHub refuses the push; and, where the daemon holds a
// push of that branch (facts.Pushed), where those commits stand for a new pod. No text names a ref
// the daemon holds no push of.
func besideStepSentence(facts startFacts) string {
	sentence := fmt.Sprintf(" A fix of this task runs: check %s failed at %s. Leave that failure to the fix.", facts.Check, facts.Head)
	if facts.Branch == "" {
		return sentence
	}
	sentence += pushBesideSentence(facts.Branch) + recordAtHead(facts.Head)
	if facts.Pushed != "" {
		sentence += fmt.Sprintf(" Your pushed commits are on %s at %s: on a new pod, run jj -R \"$LEGION_WORKSPACE\" git fetch --remote origin --branch %s first and go on at %s@origin.",
			facts.Branch, facts.Pushed, facts.Branch, facts.Branch)
	}
	return sentence
}

// fixLines is what the task of a start of a step of issue's task, standing in issue.Phase on w,
// says of a fix and of the task's CI (startFacts): beside a fix that reads its job or runs, that
// the failure is the fix's and where the step pushes until it ends (besideStepSentence); and, for
// an implementation step of a task that takes a fix, each check that a CI job runs and that fails
// at the task's head, each of which goes to that step (record.CIFailureToImplementer), so the fix
// rule tells its implementer of it no second time. Every other start says nothing more, the fix's
// own among them, whose task is the fix's (fixTask).
func (e *Engine) fixLines(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (string, error) {
	facts, err := e.startFacts(ctx, tx, issue, w)
	switch {
	case err != nil || facts.Own:
		return "", err
	case facts.Kept:
		return keptSentence(facts, claim.IssueBranch(issue.Key)), nil
	case facts.Fix > 0:
		return besideStepSentence(facts), nil
	case len(facts.Failed) == 0:
		return "", nil
	}
	for _, check := range facts.Failed {
		failure := record.CIFailure{Issue: issue.Key, Generation: issue.Generation, Task: w.Task, Check: check, Head: facts.Head,
			WentTo: record.CIFailureToImplementer, At: e.now()}
		if _, err := e.store.PutCIFailure(ctx, tx, failure); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf(" Failed CI checks at %s: %s.", facts.Head, strings.Join(facts.Failed, ", ")), nil
}

// ownFacts is what fix's own start is told of the fix itself (startFacts), ciCase being how the
// check's CI job ended at the fix's head (CICase): its number, check, head, job, and page or the
// read's failure, its own branch F and the directory of its own working copy.
func (e *Engine) ownFacts(issue record.Issue, fix record.TaskFix, ciCase string) startFacts {
	facts := startFacts{Fix: fix.Fix, Own: true, Check: fix.Check, Head: fix.Head, CICase: ciCase,
		Job: fix.JobName, Page: fix.JobURL, ReadFailed: fix.ReadFailed}
	facts.Branch, _ = e.besideBranchOf(issue, fix.Task, fix.Fix, claim.RoleImplementer)
	if dir := fixDirOf(e.cfg.WorkspaceDir); dir != nil {
		facts.FixDir = dir(issue)
	}
	return facts
}

// unboundFacts is besideFacts of a start that no branch is bound to yet: the fix's number, check
// and head, and, for a role whose step pushes beside a fix, its own branch beside open and the head
// the daemon holds of a push of that branch.
func (e *Engine) unboundFacts(issue record.Issue, w Walk, place int, open record.TaskFix) startFacts {
	facts := startFacts{Fix: open.Fix, Check: open.Check, Head: open.Head}
	role := RoleFor(w.steps()[place-1])
	if branch, ok := e.besideBranchOf(issue, w.Task, open.Fix, role); ok {
		facts.Branch, facts.Pushed = branch, open.Pushed[string(role)]
	}
	return facts
}

// fixTaskText is the task of fix composed from what fixTask reads: fixing, the issue standing in
// the phase of the fix's step, the walk w of its run, its phases rows, its pull request (nil for
// none) and the start's facts. Its working copy line names the fix's own working copy
// (facts.FixDir). The sentences of the fix come after the line that follows it, the `Continue …
// Phase: …` line (taskOpening), and ahead of the step's own lines, which open with its `Task:`
// line; each is built from the start's facts alone: what it fixes (fixSentence), each other check
// it holds, the merge forward its implementer owes, which the fix makes first
// (owedMergeSentence), and how it pushes (fixPushSentence). FixTask composes a world's fix task
// with it too.
func fixTaskText(fixing record.Issue, w Walk, rows []record.PhaseRow, pr *record.PullRequest, fix record.TaskFix, facts startFacts) (string, error) {
	dirOf := func(string, ghrepo.Repository) string { return facts.FixDir }
	standing, err := standingText(fixing, dirOf, w, rows)
	if err != nil {
		return "", err
	}
	sentences := fixSentence(fixing.Key, facts)
	for _, check := range facts.Failed {
		sentences += fmt.Sprintf(" Check %s failed at %s too: CI job of the check ended %s.", check, facts.Head, facts.Cases[check])
	}
	// The reports of the steps that failed to the fix's own step before it started wait on its row
	// (record.TaskFix.Reports, besideFix): this task is the first thing that can name the entry its
	// start raises, so it speaks them, in the words a running fix's message carries.
	sentences += fix.Reports + owedMergeSentence(facts) + fixPushSentence(fixing, fix, facts.Branch, facts.FixDir)
	standing.lines = sentences + standing.lines
	return task(fixing, standing, record.PhaseRow{}, pr, ""), nil
}

// fixJobRead applies the answer of the read of a fix's failed job (record.FixJobRead): the fix
// keeps the job the read found, or the read's error where it found none, and starts (startFix). A
// fact whose fix no longer reads its job — it ended, or the issue left the run it was of — changes
// nothing, which the log says.
func (e *Engine) fixJobRead(ctx context.Context, tx pgx.Tx, fact intake.FixJobRead) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	fix, err := e.store.RunningFix(ctx, tx, fact.Key, fact.Generation, fact.Task)
	if err != nil {
		return intake.Result{}, err
	}
	if issue.Generation != fact.Generation || fix == nil || fix.Fix != fact.Fix || fix.State != record.FixReading {
		e.logOnCommit(ctx, "workflow: the read of a fix's job changes nothing: the fix no longer reads its job", "issue", fact.Key,
			"generation", fact.Generation, "task", fact.Task, "fix", fact.Fix)
		return intake.Result{}, nil
	}
	fix.JobName, fix.JobURL, fix.ReadFailed = fact.Name, fact.URL, fact.ReadFailed
	if err := e.store.UpdateFix(ctx, tx, *fix); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.startFix(ctx, tx, *issue, *fix)
}

// fixReader is the work the implementer reads its task's CI news for while fix runs: the fix and
// its entry. It is the one form of that reader, which ciReaders, the repair assignment of a failure
// that joins the fix (joinFix) and a step's report to the fix (reportToFix) each carry.
func fixReader(fix record.TaskFix) *record.CIReader {
	return &record.CIReader{Fix: fix.Fix, Entry: fix.Entry}
}

// stepReaderOf is the work to reads its task's CI news for at a step, among readers (ciReaders),
// nil where to's step is no current reader. It never answers a fix's reader, which is the
// implementer's work for the fix, not for a step of its own.
func stepReaderOf(readers []ciReader, to roleRecipient) *record.CIReader {
	for _, r := range readers {
		if r.role == to.role && r.issue == to.issue && r.reader.Fix == 0 {
			reader := r.reader
			return &reader
		}
	}
	return nil
}

// ciReaders is the current readers of issue's task, w being the walk of its run: the role of the
// step the issue stands in where that step runs (its phases row holds an open entry), with that
// entry, the implementer in the retro and the merger in merging among them; the owner where the
// issue stands in accepting, whose acceptance starts no worker, so its work is the acceptance
// alone; and the implementer where a fix of the task runs, with the fix's number and entry
// (fixReader). A task held at its end runs no step, so a hold for its CI or its fix prompts no
// retro that was never made: the hold's own release decides. A released claim is a reader all the
// same, which the row wakes. It is the one owner of who reads a task's CI news and for which work:
// a settlement's receivers (ciReceivers, readerOf), the fix rule's repair assignment in a step
// (fixFailure) and the fix-started rows (tellStepsOfFix, stepReaderOf) each take their reader from
// it.
func (e *Engine) ciReaders(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) ([]ciReader, error) {
	var readers []ciReader
	standsAt := record.StandsAt(issue)
	switch role := RoleFor(standsAt); {
	case atTaskEnd(issue):
	case standsAt == phase.Accepting:
		owner, err := e.owningArchitect(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		readers = append(readers, ciReader{role: claim.RoleArchitect, issue: owner, reader: record.CIReader{Phase: phase.Accepting}})
	case role != "" && role != claim.RoleArchitect:
		entry, err := e.stepEntry(ctx, tx, issue.Key, role)
		if err != nil {
			return nil, err
		}
		if entry > 0 {
			readers = append(readers, ciReader{role: role, issue: issue.Key, reader: record.CIReader{Phase: standsAt, Entry: entry}})
		}
	}
	if !w.Stored {
		return readers, nil
	}
	fix, err := e.store.RunningFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil {
		return nil, err
	}
	if fix != nil && fix.State == record.FixRunning {
		readers = append(readers, ciReader{role: claim.RoleImplementer, issue: issue.Key, reader: *fixReader(*fix)})
	}
	return readers, nil
}

// copyMoveAfterFix is the head a start of a step of w's task moves the task's working copy to, and
// the task's latest fix whose move that start carries, nil for none, which start marks carried
// (record.TaskFix.MoveCarried) in the transaction that writes the start. The fix pushes from a
// working copy of its own, so the task's copy stands where the fix started until a start after the
// fix moves it; a later start finds the copy there or past it, where a move could take it back from
// a commit made since. So one start carries each fix's move, and the fix's mark, not any moment,
// records which: the way's own start, which moves the copy to the head the way chose (moveToOf, the
// first two ways), and otherwise the first start after the fix ended with commits of its own (its
// end is not the head it started at), which moves the copy to where the branch stands after it
// (headAfterFix). That is a restart of the task after a stop, a leave or a new generation ended the
// fix (wayNone), the retro, the merge or a step after a way that left each step its result (wayOn),
// and a start while the way is pending.
// A start after the one that carried the move answers "", and so does every start of a task that
// has had no fix, or whose latest fix is open or ended with no commit of its own outside a way's
// start.
func (e *Engine) copyMoveAfterFix(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (string, *record.TaskFix, error) {
	moveTo := moveToOf(ctx)
	if !w.Stored {
		return moveTo, nil, nil
	}
	fix, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	switch {
	case err != nil || fix == nil || fix.State != record.FixEnded:
		return moveTo, nil, err
	case fix.MoveCarried:
		return "", nil, nil
	case moveTo != "":
		return moveTo, fix, nil
	case !fixMadeCommits(*fix):
		return "", nil, nil
	}
	pr, err := e.store.PullRequest(ctx, tx, issue.Key)
	if err != nil {
		return "", nil, err
	}
	return headAfterFix(*fix, pr), fix, nil
}

// fixCompleted ends fix, which the implementer's completion fact ended: the fix passed, at the
// commit the completion reports, or, for one that names none, at the task's head as it stands
// (taskHead), since only the fix pushes while it runs. Its run ends with the completion's report.
func (e *Engine) fixCompleted(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, fix *record.TaskFix, fact intake.HandoffComplete, pr *record.PullRequest) error {
	endHead := fact.Commit
	if endHead == "" {
		_, endHead = taskHead(pr)
	}
	return e.endFix(ctx, tx, issue, w, fix, StepEnd{Result: ResultPassed, Report: fact.HandoffRecord}, endHead)
}

// fixNamed is the walk of issue's run and its task's fix number n where that fix runs, nil where
// it does not (runningFixOf).
func (e *Engine) fixNamed(ctx context.Context, tx pgx.Tx, issue record.Issue, n int) (Walk, *record.TaskFix, error) {
	w, err := e.walk(ctx, tx, issue)
	if err != nil || !w.Stored || issue.RunningFix != n {
		return w, nil, err
	}
	fix, err := e.store.RunningFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil || fix == nil || fix.Fix != n || fix.State != record.FixRunning {
		return w, nil, err
	}
	return w, fix, nil
}

// runningFixOf is the walk of issue's run and its task's fix number n, where that fix runs (the
// fix the issue record names, record.Issue.RunningFix, with its entry raised): the fix a
// completion or a move back of the implementer's claim names ends it. A fix that reads its job
// still, has ended, or was never run is no fix a completion ends: the completion is refused as one
// of an entry the issue has moved past (HANDOFF_STALE_ENTRY), changing nothing.
func (e *Engine) runningFixOf(ctx context.Context, tx pgx.Tx, issue record.Issue, n int) (Walk, *record.TaskFix, *intake.Refusal, error) {
	w, fix, err := e.fixNamed(ctx, tx, issue, n)
	if err != nil || fix != nil {
		return w, fix, nil, err
	}
	return w, nil, refused("HANDOFF_STALE_ENTRY", fmt.Sprintf("the implementer's completion of fix %d of task %s of %s is of a fix that runs no more; this completion changed nothing",
		n, w.Task, issue.Key)).Refusal, nil
}

// fixClaimFailed takes the failure of the implementer's claim while the fix the issue record names
// runs (record.Issue.RunningFix), and answers whether it did: the fix ends stopped with the
// failure (TaskFix.ClaimFailed), at the task's head as it stands, since only the fix pushes while
// it runs, and its end decides what runs next by the three ways (endFix, afterFix). The issue is
// not held, since the step beside the fix goes on, and no second fix starts for the check at that
// head. The owner is told by one worker-died notice naming the fix, its check and head, the
// failure, what runs next, and the move back that starts the implementer again.
func (e *Engine) fixClaimFailed(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.ClaimFailed) (bool, error) {
	if fact.Role != claim.RoleImplementer || issue.RunningFix == 0 {
		return false, nil
	}
	w, fix, err := e.fixNamed(ctx, tx, issue, issue.RunningFix)
	if err != nil || fix == nil {
		return false, err
	}
	pr, err := e.store.PullRequest(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	_, head := taskHead(pr)
	failure := deathReason(fact, false)
	fix.ClaimFailed = failure
	if err := e.endFix(ctx, tx, issue, w, fix, StepEnd{Result: ResultStopped}, head); err != nil {
		return false, err
	}
	ended, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil || ended == nil {
		return false, err
	}
	next := "The step beside it goes on, and what runs next is decided when it ends."
	switch ended.Way {
	case wayReturn:
		next = fmt.Sprintf("The task returns to step %d.", ended.ReturnTo)
	case wayAfterFix:
		next = fmt.Sprintf("The steps after the fix run again at %s.", head)
	case wayOn:
		next = "Each step keeps its result."
	}
	return true, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: issue.Phase, Failure: noticeFailure(fact),
		Reason: fmt.Sprintf("The implementer's claim failed while it ran fix %d of task %s (check %s at %s): %s. "+
			"The fix ended, and Legion starts no second fix for this check at this head.%s %s "+
			"Where the check still fails at the task's end you are told; send the task back with request_backward_move to start the implementer again.",
			fix.Fix, fix.Task, fix.Check, fix.Head, failure, besideWorkSentence(issue.Key, issue.Generation, fix.Task, fix.Fix), next)})
}

// besideBranchOf is the branch beside fix of task in issue's generation that role's step pushes to
// (claim.BesideBranch), and true. A role whose step pushes nothing beside a fix (pushesBesideFix)
// has none, and answers false. Where no such name can be made, which only an issue key and a
// generation beyond Dispatch's key rule can cause, it logs that one task by name with the error
// and answers false, and the caller gives that task nothing of the branch, so every other fact of
// the issue goes on. The fix rule refuses to open such a task's fix at all (openFix), so no fix
// that runs meets this.
func (e *Engine) besideBranchOf(issue record.Issue, task string, fix int, role claim.Role) (string, bool) {
	if !pushesBesideFix(role) {
		return "", false
	}
	branch, err := claim.BesideBranch(issue.Key, issue.Generation, task, fix, role)
	if err != nil {
		e.log.Error("workflow: no branch beside a fix can be named for this task, which gets none", "issue", issue.Key,
			"generation", issue.Generation, "task", task, "fix", fix, "role", role, "error", err)
		return "", false
	}
	return branch, true
}

// keptSentence is what the task of a step that a way 2 runs again says of its kept branch beside
// the fix (fixLines), from the start's facts (startFacts, Kept): the fix ended, and the commits the
// step pushed to its own branch while the fix ran stay there, at the pushed head, kept by the way.
// The step takes first, by ancestry, those of them that the task's branch taskBranch does not hold
// (workspace.KeptTakeCommands), since the fix's end push took some as they are, and a take run
// again on a resumed turn takes nothing more; then it pushes to the task's branch as its task says.
func keptSentence(facts startFacts, taskBranch string) string {
	return fmt.Sprintf(" Fix %d of this task ended at %s, and the steps after it run again. Your own branch %s keeps the commits you pushed there beside the fix, at %s. "+
		"Take first those of them that the branch of the task does not hold: run %s. "+
		"That puts them under your working copy as they are, and a run of it again changes nothing; never rebase or rewrite one. Then push to the branch of the task as this task says.",
		facts.Fix, facts.Head, facts.Branch, facts.Pushed, strings.Join(workspace.KeptTakeCommands(facts.Branch, taskBranch), ", then "))
}

// recordAtHead is the two sentences a step beside a fix that pushes is told of where it records
// and what it does where GitHub refuses its push: each result, and its head, at head, the pull
// request's, never at a commit of its own branch.
func recordAtHead(head string) string {
	return fmt.Sprintf(" Record each result, and name your head, at %s, the head of the pull request, never at a commit of your own branch, where a result counts for nothing.", head) +
		refusedPushSentence
}

// pushBesideSentence is the sentence that tells a step beside a fix where it pushes until its step
// ends: to branch, its own branch beside the fix, with the command that pushes there
// (workspace.BesidePushCommand), never to the task's branch, naming that branch and each commit in
// its report.
func pushBesideSentence(branch string) string {
	return fmt.Sprintf(" Until your step ends, push nothing to the branch of the task: push your commits to your own branch %s with %s, and name that branch and each commit in your report.",
		branch, workspace.BesidePushCommand(branch))
}

// fixDirOf is fixDirAt of dir for an issue, on the repository its record holds (WorkingCopy):
// nil stays none, and an issue whose record holds no repository that parses, which no launch can
// work either, has none.
func fixDirOf(dir func(key string, repo ghrepo.Repository) string) func(record.Issue) string {
	at := fixDirAt(dir)
	if at == nil {
		return nil
	}
	return func(issue record.Issue) string {
		repo, err := issue.Repository()
		if err != nil {
			return ""
		}
		return at(issue.Key, repo)
	}
}

// fixPushSentence is how fix pushes, which its task says after the failures it holds: from its own
// working copy at dir, its work in progress only to its own branch own (F), never to the task's
// branch; once, when it ends, to the task's branch, then it completes. Before that push it takes the
// commits each step beside it pushed to a branch of its own, and the head of the task's branch
// where it moved (workspace.BesideTakeCommands): a rebase of its own commits onto them, which
// rewrites none of theirs and which a run again leaves as it stands, so the commit under its working
// copy, `@-`, which the push and the completion read, holds each of them once. A commit a step names
// by its id and could not push is copied under the working copy (`--insert-before @`), so it becomes
// `@-`; a copy `--onto @-` would be a sibling of `@`. A fix whose own branch cannot be named, which
// the fix rule refuses to open (refuseFixName), pushes to the task's branch alone.
func fixPushSentence(issue record.Issue, fix record.TaskFix, own, dir string) string {
	if dir == "" {
		dir = "."
	}
	taskBranch := claim.IssueBranch(issue.Key)
	prefix, err := claim.BesideFixPrefix(issue.Key, issue.Generation, fix.Task, fix.Fix)
	if own == "" || err != nil {
		return " Push only from this working copy, to the branch of the task, once, when your fix ends, then complete; before you push, fetch the branch and rebase your commits onto its head where it moved. " +
			"A commit a step beside you names in its report is in this clone by its id: copy it onto your head with jj duplicate <commit> --insert-before @, and never rebase or rewrite it."
	}
	return fmt.Sprintf(" Push only from this working copy. Until your fix ends, push your commits only to your own branch %s, never to the branch of the task: run %s, then %s. "+
		"When your fix ends, push it to the branch of the task once, then complete. "+
		"Before that push, take the commits of the steps beside you and the head of the branch of the task where it moved: %s. "+
		"That puts their commits under yours as they are and rebases only yours, and a run of it again changes nothing; never rebase or rewrite one of their commits, since another working copy may stand on it. "+
		"A commit that a step names by its id and could not push is in this clone by that id: copy it under your working copy once, with jj duplicate <commit> --insert-before @.",
		own, shellprefix.Command([]string{"jj", "-R", dir, "bookmark", "set", own, "-r", "@-"}),
		shellprefix.Command([]string{"jj", "-R", dir, "git", "push", "--remote", "origin", "--bookmark", own}),
		strings.Join(workspace.BesideTakeCommands(dir, prefix, own, taskBranch), ", then "))
}

// owedMergeSentence is what a fix's task says of the merge forward its implementer owes
// (startFacts' MergeHead and MergeBase): the fix makes it first, in its own working copy, and
// pushes it with its one end push; "" where none is owed.
func owedMergeSentence(facts startFacts) string {
	if facts.MergeHead == "" {
		return ""
	}
	return fmt.Sprintf(" Legion already asked you to merge %s into the task's branch at %s. Make that merge your first act in this fix's copy. "+
		"Include it in your fix's one end push, and push nothing from the task's shared copy.", facts.MergeBase, facts.MergeHead)
}

// startFix starts fix, whose job's read has answered, in one transaction: the implementer's row
// raises an entry at the fix's place with the fix's task (enterAt), whose start writes the start
// of a new run of that step naming the fix's check; the fix runs at that entry, so the issue
// record names it (Issue.RunningFix) and the fences of a start and of a delivery hold its task
// (record.PhaseHolds); and its start is queued for the phase of its step, beside the line of
// starts that wait for a slot, with its working copy made at the fix's head, or at the head of the
// fix's own branch where origin holds it (started, fixBranchOf). The issue stays where it stands,
// and each other step of the task that was handed work in this run is told of the fix
// (tellStepsOfFix).
func (e *Engine) startFix(ctx context.Context, tx pgx.Tx, issue record.Issue, fix record.TaskFix) error {
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return err
	}
	if !w.Stored || fix.Place < 1 || fix.Place > len(w.Steps) {
		return fmt.Errorf("start fix %d of task %s of %s: its place %d is no step of the task", fix.Fix, fix.Task, issue.Key, fix.Place)
	}
	at := w.steps()[fix.Place-1]
	role := RoleFor(at)
	task, err := e.fixTask(ctx, tx, issue, w, fix, at)
	if err != nil {
		return err
	}
	entry, sent, err := e.enterAt(ctx, tx, issue, &w, role, at, task, "", false, nil, fix.Check)
	if err != nil {
		return err
	}
	now := e.now()
	fix.State, fix.Entry, fix.StartedAt = record.FixRunning, entry, &now
	if err := e.store.UpdateFix(ctx, tx, fix); err != nil {
		return err
	}
	fixing := issue
	fixing.Phase, fixing.Hold = at, nil
	marks := startMarks{stored: true, fix: fix.Fix, fixFrom: fix.Head, fixBranch: e.fixBranchOf(issue, fix)}
	if err := e.started(ctx, tx, fixing, role, sent, entry, marks); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a fix starts beside the task's steps", "issue", issue.Key, "task", fix.Task, "fix", fix.Fix,
		"check", fix.Check, "head", fix.Head, "job", fix.JobName, "readFailed", fix.ReadFailed, "phase", issue.Phase)
	return e.tellStepsOfFix(ctx, tx, issue, w, fix)
}

// besideWorkSentence is what the owner is told of the work beside fix of task, at a stop that
// ends the fix (dropFixWay) and at a failed claim of the fix (fixClaimFailed): where the commits of
// the fix and of each step beside it are, the fix's own branch, and that Legion keeps them until no
// step of the task can run again, which is so, since neither end deletes a branch. A task whose
// branches cannot be named says so instead.
func besideWorkSentence(issue string, generation uint64, task string, fix int) string {
	prefix, err := claim.BesideFixPrefix(issue, generation, task, fix)
	if err != nil {
		return fmt.Sprintf(" No branch beside fix %d of task %s can be named (%v), so its work stands only where its working copies hold it.", fix, task, err)
	}
	own, err := claim.BesideBranch(issue, generation, task, fix, claim.RoleImplementer)
	if err != nil {
		return fmt.Sprintf(" No branch beside fix %d of task %s can be named (%v), so its work stands only where its working copies hold it.", fix, task, err)
	}
	return fmt.Sprintf(" The commits of fix %d and of each step beside it, where they pushed them, are on the branches under %s on GitHub. The fix's own is %s. "+
		"Legion keeps them until no step of the task can run again.", fix, prefix, own)
}

// startFacts is what a start of a step of issue's task, standing in issue.Phase on w, is told of a
// fix and of the task's CI, as typed values; each sentence such a start's task says of them is
// built from these alone (fixTask, fixLines):
//
//   - the start of a fix (Own), the step at the place of the task's open fix: its number, its
//     check, the head it failed at with its job's case, its job, the job's page or the read's
//     failure, each other check it holds that fails at that head (Failed, with Cases), and the
//     head and base of the merge forward its implementer owes there, which the fix took as its own
//     first work (owedMerge, takeOwedMerge);
//   - a start of another step while a fix reads its job or runs: the fix's number, check and head,
//     and, for each role but the reviewer, which creates no commit, the step's own branch beside
//     the fix (Branch) and the head the daemon holds of a push of it (Pushed, record.TaskFix.Pushed);
//     a start whose step is bound to a branch already keeps that one (record.StepStart.PushBranch),
//     and so does a resume of a step that still runs after its fix ended with its way pending;
//   - a start of an implementation step of a task that takes a fix, with no fix open: the head and
//     each check a CI job runs that fails there (Failed).
//
// The fix's own start holds its own branch F as Branch, and the directory of its own working copy
// beside the task's (FixDir: workspace.FixDir of the directory the runtime gives the issue's working
// copy, Config.WorkspaceDir, "" where the runtime names none), which its task's working copy line
// and its push commands name. Every other start holds none.
type startFacts struct {
	Fix                                        int
	Own                                        bool
	Check, Head, CICase, Job, Page, ReadFailed string
	Branch, Pushed, FixDir                     string
	// Kept is a start of a step that a way 2 runs again after fix Fix ended, whose branch beside
	// that fix (Branch) the daemon holds a push of (Pushed): the way keeps that branch, and the step
	// takes its commits from it.
	Kept                 bool
	MergeHead, MergeBase string
	Failed               []string
	// Cases is the ci_case of each check of Failed that a fix holds.
	Cases map[string]string
}

// fixSentence is the sentence of a fix's task that names what it fixes, from its start facts: its
// check, the head the check failed at, and its CI job as the read found it: its name, how it ended
// (CICase) and its page; its name and how to find its run where Dispatch holds no page; and the
// read's error and how to find the run where the read found no job. The job's name and page are a
// CI system's, and the read's error can carry Dispatch's own answer, so each is quoted, as other
// writers' text inside a sentence of the daemon's is (quotedList): it stays one value on one line,
// and nothing in it reads as the daemon's own words.
func fixSentence(key string, facts startFacts) string {
	find := fmt.Sprintf("find its run from %s with dispatch results --issue %s", facts.Head, key)
	switch {
	case facts.Job == "" && facts.ReadFailed != "":
		return fmt.Sprintf(" This is a fix: check %s failed at %s (Dispatch could not be read for its job: %q; %s).", facts.Check, facts.Head, facts.ReadFailed, find)
	case facts.Page == "":
		return fmt.Sprintf(" This is a fix: check %s failed at %s (CI job %s; Dispatch holds no address of its page, so %s).", facts.Check, facts.Head,
			jobOf(record.TaskFix{JobName: facts.Job}), find)
	}
	return fmt.Sprintf(" This is a fix: check %s failed at %s (CI job %s ended %s, page %q).", facts.Check, facts.Head,
		jobOf(record.TaskFix{JobName: facts.Job}), facts.CICase, facts.Page)
}

// ciReader is one current reader of a task's CI news: the role, the issue whose role it is (the
// owning architect's for the owner), and the work it reads for (record.CIReader), which a row
// carries so that the outbox finishes it undelivered once that work is no longer current.
type ciReader struct {
	role   claim.Role
	issue  string
	reader record.CIReader
}

// fixMadeCommits says whether fix ended with commits of its own: it has an end
// (record.TaskFix.EndHead), and that end is not the head it started at.
func fixMadeCommits(fix record.TaskFix) bool {
	return fix.EndHead != "" && fix.EndHead != fix.Head
}

// headAfterFix is where the task's branch stands after fix, which made commits of its own (its end
// is not the head it started at): the copy follows the branch from the fix's end by the moves the
// record holds, and stands at the fix's end where no move leads from it to the record's head.
// Only the two commits' ancestry says which holds the other, and the engine reads no repository,
// so it reads the record's moves (record.PullRequest.Moves): each the two heads of one push of the
// task's branch, recorded as the push and its synchronize arrive, the last classify.maxMoves of
// them.
//
// What that gives, case by case. A push over the fix's end moves the copy to it, and it holds the
// fix's commits. A reset or a force push to a commit before the fix's end moves the copy there
// too, and the fix's commits are gone from it: that is the branch, and a step that started at the
// fix's end would push them back. The fix's own completion can reach the engine before the
// synchronize of its end push, so the record's head can be a commit pushed before that end — a
// person's push the fix's take rebased onto — and no move leads from the end to it, so the copy
// stands at the end, which holds both. A synchronize that waits for its push makes no move
// (classify's advance), so a start in that window stands at the fix's end as well, and the step
// meets that push when it pushes.
func headAfterFix(fix record.TaskFix, pr *record.PullRequest) string {
	if _, head := taskHead(pr); head != "" && movedFrom(pr.Moves, fix.EndHead, head) {
		return head
	}
	return fix.EndHead
}

// endFix is the one writer of a fix's end: the fix row ends (record.FixEnded) with end's result,
// at endHead, the commit the fix's own completion reports, or the task's head where its end
// reports none. EndHead against Head is one of the two readings of new commits that the way after
// the fix counts, the fix's own (fixWayOf); the other is the task's head against Head, a push the
// fix did not make. A fix that failed returns the task to the earlier of the step a step beside it
// returned the task to and the step the fix's own report names (earlierReturn). The run of the
// step the fix ran again ends with end (endRun), its report and its return among it. The fix's own
// end decides what runs after it (afterFix), which waits while another step of the task runs.
func (e *Engine) endFix(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, fix *record.TaskFix, end StepEnd, endHead string) error {
	now := e.now()
	fix.State, fix.Result, fix.EndHead, fix.EndedAt = record.FixEnded, string(end.Result), endHead, &now
	end.Commit = endHead
	if end.Result == ResultFailed {
		fix.Failed = true
		if end.ReturnedTo != nil {
			fix.ReturnTo = earlierReturn(fix.ReturnTo, *end.ReturnedTo)
		}
	}
	if err := e.store.UpdateFix(ctx, tx, *fix); err != nil {
		return err
	}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: fix.Place}
	if role, typ, ok := stepOfWalk(w, place); ok && recordsSteps(issue) {
		at := place.StepPlace(w.Task)
		drawn, err := e.variantOf(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		if _, err := e.endRun(ctx, tx, issue.Key, at, end, func(start record.StepStart) record.StepRecord {
			return stepWrite(issue, drawn, at, role, typ, start.Agent, start.Starts)
		}); err != nil {
			return err
		}
	}
	e.logOnCommit(ctx, "workflow: a fix ends", "issue", issue.Key, "task", fix.Task, "fix", fix.Fix, "result", fix.Result,
		"check", fix.Check, "head", fix.Head, "endHead", fix.EndHead, "returnTo", fix.ReturnTo, "phase", issue.Phase)
	return e.afterFix(ctx, tx, issue, w, nil)
}

// afterFix takes the way after the latest fix of w's task once (R7a's three ways): only where that
// fix has ended, its way is not taken (Way 0, never wayNone), and no step of the task runs; it
// does nothing otherwise, and the end of the last step running beside the fix calls it again
// (besideFix). It writes the way on the fix row in the transaction of its act, so the way is taken
// once. The first two ways return the task, held or not, by the one move out of a hold
// (moveFromHold), at the head the started step's working copy moves to: the task's head, or where
// the fix made commits, where the branch stands after it (headAfterFix). The third
// makes pending, the move of the table transition took no row for, where there is one. After the
// way's act, in its transaction, the conflict that waited while the fix held the task's branch is
// read again (mergeForwardAfterFix).
func (e *Engine) afterFix(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, pending *rowMove) error {
	if !w.Stored {
		return nil
	}
	fix, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil || fix == nil || fix.State != record.FixEnded || fix.Way != 0 {
		return err
	}
	if runs, err := e.taskStepRuns(ctx, tx, issue, w); err != nil || runs {
		return err
	}
	pr, err := e.store.PullRequest(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	_, head := taskHead(pr)
	way, place := fixWayOf(*fix, len(w.Steps), head)
	fix.Way = way
	if err := e.store.UpdateFix(ctx, tx, *fix); err != nil {
		return err
	}
	// The head the started step's working copy moves to: the task's head, and where the fix made
	// commits of its own, where the branch stands after it (headAfterFix), which is that head
	// where the record's moves lead to it from the fix's end and the fix's end otherwise. No guard
	// on an empty head: headAfterFix answers the fix's end there, which is the head the copy must
	// move to, and the log below names it.
	moveTo := head
	if fixMadeCommits(*fix) {
		moveTo = headAfterFix(*fix, pr)
	}
	e.logOnCommit(ctx, "workflow: the way after a fix is taken", "issue", issue.Key, "task", w.Task, "fix", fix.Fix, "way", way,
		"place", place, "moveTo", moveTo)
	if way == wayOn {
		if pending != nil {
			if err := e.transition(context.WithValue(ctx, wayMoveKey{}, wayMove{}), tx, issue, pending.trigger, pending.target, pending.handoff, pending.pr, pending.why); err != nil {
				return err
			}
		}
		return e.mergeForwardAfterFix(ctx, tx, issue.Key)
	}
	ctx = context.WithValue(context.WithValue(ctx, wayMoveKey{}, wayMove{moveTo: moveTo}), moverKey{}, mover{fix: fix.Fix})
	handoff, err := e.phaseRow(ctx, tx, issue.Key, claim.RoleImplementer)
	if err != nil {
		return err
	}
	steps := w.steps()
	reason := fmt.Sprintf("fix %d of task %s, for check %s failed at %s, ended at %s", fix.Fix, w.Task, fix.Check, fix.Head, fix.EndHead)
	if err := e.moveFromHold(ctx, tx, issue, w, steps[place-1], steps[fix.Place-1], handoff, pr, reason); err != nil {
		return err
	}
	return e.mergeForwardAfterFix(ctx, tx, issue.Key)
}

// movedFrom says whether the moves lead from the head from to the head to: to is from, or a chain
// of moves, each from the head the one before it moved to, goes from from to to.
func movedFrom(moves []record.Move, from, to string) bool {
	reached := map[string]bool{to: true}
	for grew := true; grew && !reached[from]; {
		grew = false
		for _, move := range moves {
			if reached[move.SHA] && !reached[move.Before] {
				reached[move.Before], grew = true, true
			}
		}
	}
	return reached[from]
}

// earlierReturn is the earlier of two places a task returns to, by place from 1, where 0 is none.
func earlierReturn(stored, reported int) int {
	if stored == 0 || (reported > 0 && reported < stored) {
		return reported
	}
	return stored
}

// pushesBesideFix says whether role's step pushes commits of its own while a fix of its task runs,
// and so has a branch beside the fix: every role of a step but the reviewer, which reads the task's
// head and creates no commit. It is the one owner of that rule: besideBranchOf names no branch for
// any other role, so no start, binding, fix-started row or update ask names one.
func pushesBesideFix(role claim.Role) bool {
	return role != "" && role != claim.RoleReviewer
}

// tellStepsOfFix tells each other step of w's task that runs or was handed work in this run (its
// phases row holds the task of an entry), and the owner where the issue stands in the owner's
// acceptance, of fix, by one fix-started row each (record.CINewsFixStarted, tellFixStarted): the fix
// runs, the failure is the fix's, and, for each role but the reviewer, which creates no commit, that
// until its step ends it pushes only to its own branch beside the fix, which the row names and the
// step's open start is bound to here (toldBranch). Each row is for the step's current work, its
// entry where its step runs, or the owner's acceptance, so the outbox wakes a released reader and
// finishes a row whose work is no longer current undelivered.
//
// A step whose current start named this fix (toldByStart: it started while the fix read its job)
// was told by its own start's task, and the owner by the row of its move into accepting
// (tellOwnerOfFix), so each is told once. A step that has not started is told by its start (task).
// No step's report fails for this check, since the testing step judges no check a CI job runs
// (judgeStates), and a step that fails beside a fix for another cause moves nothing until the way
// after the fix (besideFix).
//
// Each other step's open start is marked as one the fix runs beside (record.StepStart.BesideFix),
// whether or not its step is told: what ReviewBesideFix reads of a review step that started before
// the fix, never the clock. toldByStart judges the start as it was read before the mark, as its own
// start left it.
func (e *Engine) tellStepsOfFix(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, fix record.TaskFix) error {
	news, err := e.fixStartedOf(ctx, tx, issue, w, fix)
	if err != nil {
		return err
	}
	// Who reads the task's CI news, and for which work, is ciReaders' alone: a step told here is
	// told for its current work where it is a current reader, and for none otherwise.
	readers, err := e.ciReaders(ctx, tx, issue, w)
	if err != nil {
		return err
	}
	for i, at := range w.steps() {
		role := RoleFor(at)
		if i+1 == fix.Place || role == "" {
			continue
		}
		place := record.StepPlace{Task: w.Task, Kind: record.PlaceStep, Place: i + 1}
		start, err := e.store.StepStarts(ctx, tx, issue.Key, place)
		if err != nil {
			return err
		}
		if start.Run == record.RunOpen && start.BesideFix != fix.Fix {
			if err := e.store.MarkStepBesideFix(ctx, tx, issue.Key, place, start.Starts, fix.Fix); err != nil {
				return err
			}
		}
		to := roleRecipient{issue: issue.Key, role: role, row: issue.Key}
		if role == claim.RoleArchitect {
			// The owner's acceptance is no worker's step: the owner is told while the issue
			// stands in it, the acceptance being its work.
			if record.StandsAt(issue) != at || start.Run != record.RunOpen {
				continue
			}
			if to.issue, err = e.owningArchitect(ctx, tx, issue); err != nil {
				return err
			}
		} else {
			row, err := e.phaseRow(ctx, tx, issue.Key, role)
			if err != nil {
				return err
			}
			if row.Entry == 0 || row.EntryTask == "" {
				continue
			}
		}
		reader := stepReaderOf(readers, to)
		if e.toldByStart(start, fix) {
			continue
		}
		branch, err := e.toldBranch(ctx, tx, issue, place, start, fix, role)
		if err != nil {
			return err
		}
		if err := e.tellFixStarted(ctx, tx, issue, w, news, to, reader, branch); err != nil {
			return err
		}
	}
	return nil
}

// refusedPushSentence is what a step beside a fix does where GitHub refuses the push to its own
// branch: it pushes nothing else, and names each commit by its id, with GitHub's answer.
const refusedPushSentence = " If GitHub refuses that push, push nothing else, and name each commit by its id, with GitHub's answer, in your report."

// fixDirAt is dir, the directory the runtime gives the working copy of the issue key on a
// repository (Config.WorkspaceDir), as the directory of a fix's own working copy beside it
// (workspace.FixDir, which owns the rule): nil stays none, and so does a key and a repository dir
// gives none for.
func fixDirAt(dir func(key string, repo ghrepo.Repository) string) func(key string, repo ghrepo.Repository) string {
	if dir == nil {
		return nil
	}
	return func(key string, repo ghrepo.Repository) string { return workspace.FixDir(dir(key, repo)) }
}

// fixTask is the task of fix, a run of the step that runs as at: the task a start of that step
// is told (task), in that step's phase, composed from the store's records of issue (fixTaskText):
// its phases rows, the start's typed facts (startFacts) and its pull request.
func (e *Engine) fixTask(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, fix record.TaskFix, at phase.Phase) (string, error) {
	fixing := issue
	fixing.Phase, fixing.Hold = at, nil
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return "", err
	}
	facts, err := e.startFacts(ctx, tx, fixing, w)
	if err != nil {
		return "", err
	}
	if !facts.Own || facts.Fix != fix.Fix {
		return "", fmt.Errorf("compose the task of fix %d of task %s of %s: the start at its place stands beside fix %d", fix.Fix, fix.Task, issue.Key, facts.Fix)
	}
	pr, err := e.store.PullRequest(ctx, tx, issue.Key)
	if err != nil {
		return "", err
	}
	return fixTaskText(fixing, w, rows, pr, fix, facts)
}

// jobOf is the name of fix's CI job, quoted, since a CI system names it (fixSentence), or "of the
// check" where the read found none.
func jobOf(fix record.TaskFix) string {
	if fix.JobName == "" {
		return "of the check"
	}
	return strconv.Quote(fix.JobName)
}

// fixStartedOf is the fixStarted of fix, a fix of w's task of issue.
func (e *Engine) fixStartedOf(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, fix record.TaskFix) (fixStarted, error) {
	pr, err := e.store.PullRequest(ctx, tx, issue.Key)
	if err != nil {
		return fixStarted{}, err
	}
	news := fixStarted{fix: fix, repo: prRepo(issue, pr)}
	if pr != nil {
		news.number = pr.Number
	}
	held, err := e.store.HeadStates(ctx, tx, issue.Key, news.repo, fix.Head)
	if err != nil {
		return fixStarted{}, err
	}
	news.ciCase = held.States[fix.Check].CICase
	if words := plan.Words(record.NamedSteps(w.Steps)); fix.Place >= 1 && fix.Place <= len(words) {
		news.step = words[fix.Place-1]
	}
	return news, nil
}

// tellFixStarted writes the fix-started row of news to to, a step beside the fix or the owner, for
// reader, its current work, nil where its step does not run, with branch, the branch beside the fix
// it pushes to, "" for the reviewer, which creates no commit. The row names the fix's check, head,
// job's case and number (Assigned) and that branch, which a test reads; its body
// (fixStartedBody) is built from the same values.
func (e *Engine) tellFixStarted(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, news fixStarted, to roleRecipient,
	reader *record.CIReader, branch string) error {
	addressed, err := e.addressRoles(issue.Project, []roleRecipient{to}, nil)
	if err != nil {
		return err
	}
	fix := news.fix
	for _, a := range addressed {
		if err := e.enqueue(ctx, tx, a.issue, record.CINews{Purpose: record.CINewsFixStarted, Role: string(a.token), Generation: issue.Generation,
			Task: w.Task, Repo: news.repo, PullRequest: news.number, Head: fix.Head, Reader: reader, Branch: branch,
			Assigned: &record.CIAssigned{Check: fix.Check, Head: fix.Head, CICase: news.ciCase, Fix: fix.Fix},
			Body:     fixStartedBody(issue.Key, news, to.role, branch)}); err != nil {
			return err
		}
	}
	return nil
}

// toldByStart says whether start, the latest start of a step beside fix, told that step of fix
// already: it named fix (record.StepStart.BesideFix, written in the transaction that counted the
// start), so the fix's start sends that step no fix-started row. A start before the fix opened, in
// an earlier fact or earlier in the fact that opened it, named none; the fix's start marks it beside
// the fix only after this has read it (tellStepsOfFix). It reads no clock: under a fixed clock, or
// with the start and the fix's opening in one microsecond, a start before the fix reads as one after.
func (e *Engine) toldByStart(start record.StepStart, fix record.TaskFix) bool {
	return start.BesideFix == fix.Fix
}

// toldBranch is the branch beside fix that role's step at place pushes to, which the fix-started row
// to it names, "" for a role whose step pushes none (besideBranchOf): the branch the step's open
// start is bound to already, which a later fix's start keeps, else the step's branch beside fix,
// which the open start is bound to here (SetStepPushBranch). A step whose run has ended is bound to
// nothing.
func (e *Engine) toldBranch(ctx context.Context, tx pgx.Tx, issue record.Issue, place record.StepPlace, start record.StepStart, fix record.TaskFix,
	role claim.Role) (string, error) {
	open := start.Run == record.RunOpen
	if open && start.PushBranch != "" {
		return start.PushBranch, nil
	}
	branch, ok := e.besideBranchOf(issue, place.Task, fix.Fix, role)
	if !ok || !open {
		return branch, nil
	}
	return branch, e.store.SetStepPushBranch(ctx, tx, issue.Key, place, start.Starts, branch)
}

// moveFromHold is the one move that returns a held task, and the move of the way after a fix
// (afterFix): where issue is held for its fix or its CI (fixOrCIHold), the phase the hold stands
// in is put back and the hold cleared in one write; then, where target is another phase than
// that one, the task moves back to target on TriggerBackward, which transition counts as a return
// by the pair of the two phases, firing the deployment's hooks there. Where target is the phase
// the issue stands in, no row moves the task: the step there starts again as a return to it, its
// task naming handoff's report, and the return is counted by the pair (rerunFrom, target), the act
// that sends the task back being the fix's, out of its step into the step after it.
func (e *Engine) moveFromHold(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, target, rerunFrom phase.Phase, handoff record.PhaseRow,
	pr *record.PullRequest, reason string) error {
	current, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil || current == nil {
		return err
	}
	issue = *current
	// The phase the start below moves the issue from: held, where the hold is put back, as a
	// release of a hold that raises an entry writes it (record.PhaseRow.EntryFrom).
	from := issue.Phase
	if fixOrCIHold(issue) {
		issue.Phase, issue.Hold = record.StandsAt(issue), nil
		if err := e.WriteIssue(ctx, tx, issue); err != nil {
			return err
		}
	}
	if target != issue.Phase {
		return e.transition(ctx, tx, issue, TriggerBackward, target, handoff, pr, moveWhy{Reason: reason})
	}
	if err := e.recordPass(ctx, tx, issue, w.Task, rerunFrom, target, pr, false); err != nil {
		return err
	}
	role := RoleFor(target)
	if err := e.clearHandoff(ctx, tx, issue.Key, role); err != nil {
		return err
	}
	if err := e.start(ctx, tx, issue, w, role, func(at Standing) string { return task(issue, at, handoff, pr, reason) }, from, true); err != nil {
		return err
	}
	return e.queueMovedNews(ctx, tx, issue)
}

// fixWayOf is the way fix's end takes (R7a's three ways) on a task of steps steps, and the place
// of the step the task returns to for the first two. taskHead is the head of the task's branch
// when the way is taken, "" where the record holds none.
//
// The commits the way counts are the task's, not the fix's own alone: a branch that no longer
// stands at the head the fix's check failed at carries work the steps after the fix have not
// seen, whether the fix pushed it or anyone else did while the fix ran. Two readings say so, and
// either is enough. The fix's own end (EndHead) answers before the synchronize of its end push
// has moved the record's head, and taskHead, the head of the task's branch when the way is taken
// ("" where the record holds none), answers for a push the fix did not make. The first way: the
// fix failed, or a step beside it failed to a step other than the fix's, so the task returns to
// the earliest such step, or, where the branch holds new commits, to the step after the fix where
// that is earlier. The second: the branch holds new commits, or the fix got a failed step's
// report, so the steps after it run again. The third, in each other case, and where no step comes
// after the fix's: each step keeps its result.
func fixWayOf(fix record.TaskFix, steps int, taskHead string) (way, place int) {
	next := fix.Place + 1
	madeCommits := fixMadeCommits(fix) || (taskHead != "" && taskHead != fix.Head)
	switch {
	case fix.Failed || fix.ReturnTo > 0:
		place = fix.ReturnTo
		if place == 0 || (madeCommits && next < place) {
			place = next
		}
		way = wayReturn
	case madeCommits || fix.GotReport:
		way, place = wayAfterFix, next
	}
	if way == 0 || place > steps {
		return wayOn, 0
	}
	return way, place
}

// taskStepRuns says whether a step of w's task runs: the latest run of one of its places is open.
func (e *Engine) taskStepRuns(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (bool, error) {
	for place := range w.Steps {
		start, err := e.store.StepStarts(ctx, tx, issue.Key, record.StepPlace{Task: w.Task, Kind: record.PlaceStep, Place: place + 1})
		if err != nil || start.Run == record.RunOpen {
			return err == nil, err
		}
	}
	return false, nil
}

// wayMoveKey is the context key of a wayMove.
type wayMoveKey struct{}

// wayMove is a move the way after a fix makes (afterFix), which its context carries: moveTo is the
// head the working copy of the task moves to before the started step's task (moveToOf), for the
// first two ways the task's head or, where the fix made commits, where the branch stands after it
// (headAfterFix), and none for the third; its presence marks the move as the way's own, which
// besideFix lets through.
type wayMove struct{ moveTo string }

// rowMove is a move of the table that transition took no row for while a fix's way was pending
// (besideFix): afterFix makes it where the way leaves each step its result.
type rowMove struct {
	trigger TriggerKind
	target  phase.Phase
	handoff record.PhaseRow
	pr      *record.PullRequest
	why     moveWhy
}

// fixStarted is what every fix-started row of fix carries beside its receiver: the repository and
// the number of the task's pull request, how the fix's check's CI job ended at the fix's head, and
// the word of the step the fix runs again in the task's plan.
type fixStarted struct {
	fix    record.TaskFix
	repo   string
	number int
	ciCase string
	step   string
}

// fixStartedBody is the body of the fix-started row to role, a step beside the fix of news, or the
// owner for the architect, branch being its branch beside the fix ("" for the reviewer): the fix,
// its check, head and job, and the step it runs again in its own working copy; that the failure is
// the fix's, so the step's report does not fail for it (the testing step leaves each check a CI job
// runs to its task's end); and how it pushes until its step ends, where it records each result and
// what it does where GitHub refuses its push. The owner is told what it accepts on instead of where
// it records.
func fixStartedBody(key string, news fixStarted, role claim.Role, branch string) string {
	fix := news.fix
	body := fmt.Sprintf("A fix of task %s of %s runs: check %s failed at %s (CI job %s). It is step %d (%s) again, in a working copy of its own.",
		fix.Task, key, fix.Check, fix.Head, jobOf(fix), fix.Place, news.step)
	body += " Leave that failure to the fix: your report does not fail for it, and you run its job no more."
	if branch == "" {
		return body + " Until your step ends, push nothing to the branch of the task."
	}
	body += pushBesideSentence(branch)
	if role == claim.RoleArchitect {
		return body + fmt.Sprintf(" Accept only where each check but %s reads yes at the head of the pull request. %s is the fix's, and it does not hold your acceptance. "+
			"A result at a commit of your own branch counts for nothing.", fix.Check, fix.Check) + refusedPushSentence
	}
	return body + recordAtHead(fix.Head)
}

// prRepo is the repository of issue's pull request on record, or the issue's own where it has none.
func prRepo(issue record.Issue, pr *record.PullRequest) string {
	if pr != nil {
		return pr.Repo
	}
	return issue.Repo
}

// moveToOf is the head the start of a step moves the task's working copy to: the head the first
// two ways after a fix chose (wayMove), "" for every other start.
func moveToOf(ctx context.Context) string {
	move, _ := ctx.Value(wayMoveKey{}).(wayMove)
	return move.moveTo
}

// The ways a fix's end takes (record.TaskFix.Way), after R7a's three: wayReturn returns the task
// to an earlier step, wayAfterFix runs again the steps after the fix's own, and wayOn leaves each
// step its result.
const (
	wayReturn   = 1
	wayAfterFix = 2
	wayOn       = 3
)

// startFacts is the typed facts of a start of the step of issue's task standing in issue.Phase on w
// (the type's doc).
func (e *Engine) startFacts(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (startFacts, error) {
	place, ok := w.PlaceOf(issue.Phase)
	if !w.Stored || !ok || place.Kind != record.PlaceStep || place.Position > len(w.Steps) {
		return startFacts{}, nil
	}
	open, err := e.store.RunningFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil {
		return startFacts{}, err
	}
	if open != nil && open.Place != place.Position {
		return e.besideFacts(ctx, tx, issue, w, place.Position, *open)
	}
	if open == nil {
		if facts, bound, err := e.boundFacts(ctx, tx, issue, w, place.Position); err != nil || bound {
			return facts, err
		}
		if facts, kept, err := e.keptFacts(ctx, tx, issue, w, place.Position); err != nil || kept {
			return facts, err
		}
	}
	pr, err := e.store.PullRequest(ctx, tx, issue.Key)
	if err != nil {
		return startFacts{}, err
	}
	if open != nil {
		return e.fixFacts(ctx, tx, issue, w, *open, pr)
	}
	if w.Steps[place.Position-1].Type != plan.TypeImplementation {
		return startFacts{}, nil
	}
	fixesCI, err := e.store.RunFixesCI(ctx, tx, issue.Key, issue.Generation)
	if err != nil || !fixesCI {
		return startFacts{}, err
	}
	repo, head := taskHead(pr)
	if head == "" {
		return startFacts{}, nil
	}
	held, err := e.store.HeadStates(ctx, tx, issue.Key, repo, head)
	if err != nil {
		return startFacts{}, err
	}
	facts := startFacts{Head: head}
	for _, state := range failedChecks(held) {
		facts.Failed = append(facts.Failed, state.Check)
	}
	return facts, nil
}

// fixFacts is the start facts of fix's own start (startFacts), pr being issue's pull request on
// record: ownFacts, with the case of the check's CI job at the fix's head that Dispatch published,
// each other check failing there that the fix holds, and the merge forward its implementer owes.
func (e *Engine) fixFacts(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, fix record.TaskFix, pr *record.PullRequest) (startFacts, error) {
	held, err := e.store.HeadStates(ctx, tx, issue.Key, prRepo(issue, pr), fix.Head)
	if err != nil {
		return startFacts{}, err
	}
	facts := e.ownFacts(issue, fix, held.States[fix.Check].CICase)
	for _, state := range failedChecks(held) {
		if state.Check == fix.Check {
			continue
		}
		row, err := e.store.CIFailureAt(ctx, tx, issue.Key, issue.Generation, fix.Task, state.Check, fix.Head)
		if err != nil {
			return startFacts{}, err
		}
		if row != nil && row.Fix == fix.Fix {
			if facts.Cases == nil {
				facts.Cases = map[string]string{}
			}
			facts.Failed, facts.Cases[state.Check] = append(facts.Failed, state.Check), state.CICase
		}
	}
	ours := record.MergeForwardFix{Generation: issue.Generation, Task: w.Task, Number: fix.Fix}
	if owed := owedMerge(pr, fix.Head); owed != nil && (owed.Fix == nil || *owed.Fix == ours) {
		facts.MergeHead, facts.MergeBase = owed.Head, owed.Base
	}
	return facts, nil
}

// boundFacts is the start facts of a step at place of w's task of issue whose open start is bound
// to a branch beside a fix that no longer reads its job or runs (startFacts, while no fix of the task
// is open): a resume of a step that still runs after its fix ended with its way pending, told of
// that fix and of its branch until its step ends. false where the start is bound to none.
func (e *Engine) boundFacts(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, place int) (startFacts, bool, error) {
	bound, pushed, fix, err := e.boundBranch(ctx, tx, issue, w, place)
	if err != nil || fix == nil {
		return startFacts{}, false, err
	}
	return startFacts{Fix: fix.Fix, Check: fix.Check, Head: fix.Head, Branch: bound, Pushed: pushed}, true, nil
}

// keptFacts is the start facts of a step at place of w's task of issue that a way 2 runs again
// after the task's latest fix ended (startFacts, while no fix of the task is open): where the
// daemon holds a push of the step's own branch beside that fix (record.TaskFix.Pushed), the way kept
// that branch, as every way keeps the branches beside its fix (queueBesideDelete), and the start
// takes its commits from it (Kept). The fix's Way, which afterFix writes before the way's start, is
// the record that the way ran, so no step start's moment is read: no step of the task runs when the
// way is taken (taskStepRuns), so every start and resume of a step after the fix's place from then
// on comes after the fix's end. The way's own start is among them, and its task is composed before
// that start is counted (start, stepStanding), when the step's latest start is still its start from
// before the fix ended. The role is the role of the step's phase, a phase of a step of the plan,
// which admitted never is; the implementer's branch beside the fix is the fix's own, which its end
// push took whole. false for every other start.
func (e *Engine) keptFacts(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, place int) (startFacts, bool, error) {
	fix, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil || fix == nil || fix.Way != wayAfterFix || place <= fix.Place {
		return startFacts{}, false, err
	}
	role := RoleFor(w.steps()[place-1])
	pushed := fix.Pushed[string(role)]
	if role == claim.RoleImplementer || pushed == "" {
		return startFacts{}, false, nil
	}
	branch, ok := e.besideBranchOf(issue, w.Task, fix.Fix, role)
	if !ok {
		return startFacts{}, false, nil
	}
	return startFacts{Fix: fix.Fix, Check: fix.Check, Head: fix.EndHead, Branch: branch, Pushed: pushed, Kept: true}, true, nil
}

// besideFacts is the start facts of a step at place, a step of w's task of issue other than the
// fix's own, while open, a fix of the task, reads its job or runs (startFacts): the fix's number,
// check and head, and, for a role whose step pushes beside a fix (besideBranchOf, which names the
// reviewer none), the step's branch: the one its open start is bound to already
// (record.StepStart.PushBranch), which a later fix's start keeps, else its own branch beside open,
// which its start binds (bindBesideFix); and the head the daemon holds of a push of that branch,
// read from the fix the branch is of. The role is the role of the step's phase, a phase of a step of
// the plan, which admitted never is.
func (e *Engine) besideFacts(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, place int, open record.TaskFix) (startFacts, error) {
	bound, pushed, _, err := e.boundBranch(ctx, tx, issue, w, place)
	if err != nil {
		return startFacts{}, err
	}
	if bound != "" {
		return startFacts{Fix: open.Fix, Check: open.Check, Head: open.Head, Branch: bound, Pushed: pushed}, nil
	}
	return e.unboundFacts(issue, w, place, open), nil
}

// boundBranch is the branch beside a fix that the open start of the step at place of w's task of
// issue is bound to (record.StepStart.PushBranch), "" for none, the fix the branch names
// (record.Store.FixAt), nil for none, and the head the daemon holds of a push of the branch, read
// from that fix (record.TaskFix.Pushed), "" for none.
func (e *Engine) boundBranch(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, place int) (branch, pushed string, fix *record.TaskFix, err error) {
	start, err := e.store.StepStarts(ctx, tx, issue.Key, record.StepPlace{Task: w.Task, Kind: record.PlaceStep, Place: place})
	if err != nil || start.Run != record.RunOpen || start.PushBranch == "" {
		return "", "", nil, err
	}
	_, _, _, number, role, ok := claim.MatchBesideBranch(start.PushBranch, []string{w.Task})
	if !ok {
		return start.PushBranch, "", nil, nil
	}
	fix, err = e.store.FixAt(ctx, tx, issue.Key, issue.Generation, w.Task, number)
	if err != nil || fix == nil {
		return start.PushBranch, "", nil, err
	}
	return start.PushBranch, fix.Pushed[string(role)], fix, nil
}
