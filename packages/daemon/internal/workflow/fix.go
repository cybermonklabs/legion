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
func failedChecks(head record.HeadStates) []record.HeldCheckState {
	var failed []record.HeldCheckState
	for _, check := range head.Checks {
		state, held := head.States[check]
		if record.CIVerdict(state, held) == record.CIFailed {
			failed = append(failed, state)
		}
	}
	return failed
}

// taskRuns says whether the task of w's run stands running: a task of a stored walk in
// record.TaskRunning, or held for its fix or its CI on its own standing (record.StandingOfTask, as
// TaskScope.standing reads a stored walk), and the task of a run with no plan rows while its issue
// is in the workflow.
func taskRuns(issue record.Issue, w Walk) bool {
	if w.Stored {
		return w.State == record.TaskRunning || w.State == record.TaskHeld && fixOrCIHoldOf(record.StandingOfTask(issue, w.planTask(), w.Line))
	}
	return InWorkflow(issue)
}

// atTaskEndOf says whether a task standing at with hold, its own standing (TaskScope.standing),
// stands at its end: held before its retro for its fix or for its CI. A hold for the fix from a
// step before the end (besideFix) is no end.
func atTaskEndOf(at phase.Phase, hold *record.Hold) bool {
	return fixOrCIHoldOf(at, hold) && (hold.From == phase.Retro || hold.From == phase.Merging)
}

// walkScope is the scope of w's task of issue as far as where that task stands goes
// (TaskScope.standing: the task's own place, state and hold over the issue's own states, never the
// issue's copy of its phase and hold), for the readers of a fix that hold an issue and the walk of
// its task rather than its scope. It reads no plan and names no run.
func walkScope(issue record.Issue, w Walk) TaskScope {
	return TaskScope{issue: issue, walk: w}
}

// stepEntry is the entry role's step stands on where w's task of issue stands, the entry of the run
// whose start raised it (entryRunOn: a phase worker's entry is its run's), while the step's phases
// row records no completion of it, and 0 where it stands on none or its completion is written:
// whether role's step runs, and the work it runs.
func (e *Engine) stepEntry(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role) (int64, error) {
	row, err := e.phaseRowOn(ctx, tx, issue, w, role)
	if err != nil || row.Completed() {
		return 0, err
	}
	run, err := e.entryRunOn(ctx, tx, issue, w, role)
	if err != nil {
		return 0, err
	}
	return run.Entry.Entry, nil
}

// fixBranchOf is the fix's own branch F (claim.BesideBranch of the implementer) that every start and
// resume of fix carries (startMarks.fixBranch), whether or not a push of it is recorded: the shim
// reads origin for it, and makes the fix's working copy at its head where origin holds it, so a fix
// that pushed at an update round's ask goes on from its own commits on a new pod.
func (e *Engine) fixBranchOf(issue record.Issue, fix record.TaskFix) string {
	branch, _ := e.besideBranchOf(issue, fix.Task, fix.Fix, claim.RoleImplementer)
	return branch
}

// besideStepSentence is what the task of a step that starts beside a fix says of it (fixLines),
// from the start's facts (startFacts): the fix runs, its failure is the fix's, and, where the step
// has a branch of its own (facts.Branch, "" for the reviewer, which creates no commit), that it
// pushes only there, names that branch and its commits in its report, records each result at the
// pull request's head, and what it does where GitHub refuses the push; and, where the daemon holds a
// push of that branch (facts.Pushed), where those commits stand for a new pod. No text names a ref
// the daemon holds no push of. The check is Dispatch's text read into an agent's prompt, so it is
// quoted as a Go string (strconv.Quote), as tellChecks quotes a check's name.
func besideStepSentence(facts startFacts) string {
	sentence := fmt.Sprintf(" A fix of this task runs: check %s failed at %s. Leave that failure to the fix.", strconv.Quote(facts.Check), facts.Head)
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

// fixLines is what the task of a start of a step of issue's task, standing at w's place on w,
// says of a fix and of the task's CI (startFacts): beside a fix that reads its job or runs, that
// the failure is the fix's and where the step pushes until it ends (besideStepSentence); and, for
// an implementation step of a task that takes a fix, each check that a CI job runs and that fails
// at the task's head, each of which goes to that step (record.CIFailureToImplementer), so the fix
// rule tells its implementer of it no second time (failedChecksSentence). Every other start says
// nothing more, the fix's own among them, whose task is the fix's (fixTask).
func (e *Engine) fixLines(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (string, error) {
	facts, err := e.startFacts(ctx, tx, issue, w)
	switch {
	case err != nil || facts.Own:
		return "", err
	case facts.Kept:
		return keptSentence(facts, w.Branch), nil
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
	return failedChecksSentence(facts.Head, facts.Failed), nil
}

// failedChecksSentence is the sentence an implementation step's start says of the checks a CI job
// runs that fail at head (fixLines), each quoted (quotedList).
func failedChecksSentence(head string, failed []string) string {
	return fmt.Sprintf(" Failed CI checks at %s: %s.", head, quotedList(failed))
}

// ownFacts is what fix's own start is told of the fix itself (startFacts), ciCase being how the
// check's CI job ended at the fix's head (CICase): its number, check, head, job, and page or the
// read's failure, its own branch F and the directory of its own working copy.
func (e *Engine) ownFacts(issue record.Issue, w Walk, fix record.TaskFix, ciCase string) startFacts {
	facts := startFacts{Fix: fix.Fix, Own: true, Check: fix.Check, Head: fix.Head, CICase: ciCase,
		Job: fix.JobName, Page: fix.JobURL, ReadFailed: fix.ReadFailed}
	facts.Branch, _ = e.besideBranchOf(issue, fix.Task, fix.Fix, claim.RoleImplementer)
	if dir := fixDirAt(e.cfg.WorkspaceDir); dir != nil {
		if repo, err := issue.Repository(); err == nil {
			name := issue.Key
			if w.Branch != "" {
				name, _ = workingCopyName(issue.Key, w.Branch)
			}
			facts.FixDir = dir(name, repo)
		}
	}
	return facts
}

// unboundFacts is besideFacts of a start that no branch is bound to yet: the fix's number, check
// and head, and, for a role whose step pushes beside a fix, its own branch beside open and the head
// the daemon holds of a push of that branch.
func (e *Engine) unboundFacts(issue record.Issue, w Walk, place int, open record.TaskFix) startFacts {
	facts := startFacts{Fix: open.Fix, Check: open.Check, Head: open.Head}
	role := w.stepRole(place)
	if branch, ok := e.besideBranchOf(issue, w.Task, open.Fix, role); ok {
		facts.Branch, facts.Pushed = branch, open.Pushed[string(role)]
	}
	return facts
}

// fixTaskText is the task of fix composed from what fixTask reads: fixing, the issue, the walk w of
// its task standing at the fix's step, its phases rows, told, what the issue's plan tells the task
// (planTold), its pull request (nil for none) and the start's facts. Its working copy line names
// the fix's own working copy (facts.FixDir). The sentences of the fix come after the line that
// follows it, the `Continue … Phase: …` line (taskOpening), and ahead of the step's own lines,
// which open with its `Task:` line; each is built from the start's facts alone: what it fixes
// (fixSentence), each other check it holds (alsoFailedSentence), the merge forward its implementer
// owes, which the fix makes first (owedMergeSentence), and how it pushes (fixPushSentence). Its
// line of pull requests names the task's own alone (standingText). FixTask composes a world's fix
// task with it too.
func fixTaskText(fixing record.Issue, w Walk, rows []record.PhaseRow, told planTold, pr *record.PullRequest, fix record.TaskFix, facts startFacts) (string, error) {
	dirOf := func(string, ghrepo.Repository) string { return facts.FixDir }
	standing, err := standingText(fixing, dirOf, w, rows, told, pr)
	if err != nil {
		return "", err
	}
	sentences := fixSentence(fixing.Key, facts)
	for _, check := range facts.Failed {
		sentences += alsoFailedSentence(check, facts.Head, facts.Cases[check])
	}
	// The reports of the steps that failed to the fix's own step before it started wait on its row
	// (record.TaskFix.Reports, besideFix): this task is the first thing that can name the entry its
	// start raises, so it speaks them, in the words a running fix's message carries.
	sentences += fix.Reports + owedMergeSentence(facts) + fixPushSentence(fixing, fix, facts.Branch, facts.FixDir, w.Branch)
	standing.lines = sentences + standing.lines
	return task(fixing, standing, record.PhaseRow{}, ""), nil
}

// alsoFailedSentence is the sentence a fix's task says of another check whose failure at head the
// fix holds, its job having ended in ciCase (fixTaskText): the check and the case quoted, as
// fixSentence quotes the fix's.
func alsoFailedSentence(check, head, ciCase string) string {
	return fmt.Sprintf(" Check %s failed at %s too: CI job of the check ended %s.", strconv.Quote(check), head, strconv.Quote(ciCase))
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
	if _, err := e.store.MarkProcessed(ctx, tx, "fix-job-ready", fmt.Sprintf("%s:%d:%s:%d", issue.Key, issue.Generation, fact.Task, fact.Fix)); err != nil {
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

// readerOf is the work to reads its task's CI news for, among readers (ciReaders), nil where to is
// no current reader. ofStep says whether only the work of a step answers: a start told of a fix
// (tellStepsOfFix's reader) and a repair assigned to an implementation step take the step's own
// work, never a fix's reader, which is the implementer's work for the fix (fixReader); a report of
// the runs (reportRuns) goes to whatever work to reads for, the fix's among them.
func readerOf(readers []ciReader, to roleRecipient, ofStep bool) *record.CIReader {
	for _, r := range readers {
		if r.role == to.role && r.issue == to.issue && (!ofStep || r.reader.Fix == 0) {
			reader := r.reader
			return &reader
		}
	}
	return nil
}

// ciReaders is the current readers of issue's task, w being the walk of its run, where that task
// stands (walkScope, never the issue's copy of its phase): the role of the step the task stands in
// (Walk.endingRole) where that step runs (its run raised an entry its completion has not ended,
// stepEntry), with that entry, the implementer in the retro and the merger in merging among them;
// the owner where the task stands in accepting, whose acceptance starts no worker, so its work is
// the acceptance alone; and the implementer where a fix of the task runs, with the fix's number and
// entry (fixReader). A task held at its end runs no step, so a hold for its CI or its fix prompts no
// retro that was never made: the hold's own release decides. A released claim is a reader all the
// same, which the row wakes. It is the one owner of who reads a task's CI news and for which work:
// a settlement's receivers (ciReceivers), the fix rule's repair assignment in a step (fixFailure)
// and the fix-started rows (tellStepsOfFix) each take their reader from it, through readerOf.
func (e *Engine) ciReaders(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) ([]ciReader, error) {
	var readers []ciReader
	at, hold := walkScope(issue, w).standing()
	standsAt := record.StandsAtOf(at, hold)
	switch role := w.endingRole(standsAt); {
	case atTaskEndOf(at, hold):
	case standsAt == phase.Accepting:
		readers = append(readers, ciReader{role: claim.RoleArchitect, issue: issue.Key, reader: record.CIReader{Phase: phase.Accepting}})
	case role != "" && role != claim.RoleArchitect:
		entry, err := e.stepEntry(ctx, tx, issue, w, role)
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
func fixPushSentence(issue record.Issue, fix record.TaskFix, own, dir, taskBranch string) string {
	if dir == "" {
		dir = "."
	}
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
// raises an entry at the fix's place with the fix's task (enterAt), on the scope of the fix's task
// standing at the fix's step, running and held nowhere (as FixWorker reads it), whose start
// inserts a new run of that step naming the fix's check and the task's own pull request; the fix
// runs at that entry, so the issue record names it (Issue.RunningFix); and its start is queued for
// the phase of its step, beside the line of starts that wait for a slot, with its working copy made
// at the fix's head, or at the head of the fix's own branch where origin holds it (started,
// fixBranchOf). The task stays where it stands, and each other step of the task that was handed
// work in this run is told of the fix (tellStepsOfFix).
func (e *Engine) startFix(ctx context.Context, tx pgx.Tx, issue record.Issue, fix record.TaskFix) error {
	s, err := e.scopeOf(ctx, tx, issue, fix.Task)
	if err != nil {
		return err
	}
	w := s.walk
	if !w.Stored || fix.Place < 1 || fix.Place > len(w.Steps) {
		return fmt.Errorf("start fix %d of task %s of %s: its place %d is no step of the task", fix.Fix, fix.Task, issue.Key, fix.Place)
	}
	fixing := s
	fixing.walk.Place = record.TaskPlace{Kind: record.PlaceStep, Position: fix.Place}
	fixing.walk.State, fixing.walk.Wait, fixing.walk.HoldReason = record.TaskRunning, record.StepWaitNone, ""
	// The task's open run is the run of the step the task stands at, never the fix's: the step the
	// fix runs again ended its run when the task moved past it, so the fix's start inserts its own.
	fixing.run = record.StepRef{}
	running, err := e.running(ctx, tx, s)
	if err != nil {
		return err
	}
	agents, named := stepAgentsAt(fixing.walk)
	if _, busy := agentBusyIn(running, issue, s.plan, agents, w.Task); named && busy {
		e.logOnCommit(ctx, "workflow: a fix waits for its implementation agent", "issue", issue.Key, "task", w.Task, "fix", fix.Fix, "agent", agents.name())
		return nil
	}
	role := fixing.walk.endingRole(fixing.walk.placePhase())
	task, pr, err := e.fixTask(ctx, tx, fixing, fix)
	if err != nil {
		return err
	}
	entry, sent, err := e.enterAt(ctx, tx, &fixing, role, task, "", false, nil, decidedPull(pr), fix.Check)
	if err != nil {
		return err
	}
	now := e.now()
	fix.State, fix.Entry, fix.StartedAt = record.FixRunning, entry, &now
	if err := e.store.UpdateFix(ctx, tx, fix); err != nil {
		return err
	}
	marks := startMarks{roundNamed: true, fix: fix.Fix, fixFrom: fix.Head, fixBranch: e.fixBranchOf(issue, fix)}
	if err := e.started(ctx, tx, fixing, role, sent, entry, marks); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a fix starts beside the task's steps", "issue", issue.Key, "task", fix.Task, "fix", fix.Fix,
		"check", fix.Check, "head", fix.Head, "job", fix.JobName, "readFailed", fix.ReadFailed, "phase", s.at())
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

// startFacts is what a start of a step of issue's task, standing at w's place on w, is told of a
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
//     a start whose step is bound to a branch already keeps that one (record.Run.PushBranch),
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
// read's error and how to find the run where the read found no job. The check and the case its job
// ended in are Dispatch's, the job's name and page a CI system's, and the read's error can carry
// Dispatch's own answer, so each is quoted, as other writers' text inside a sentence of the
// daemon's is (quotedList): it stays one value on one line, and nothing in it reads as the
// daemon's own words.
func fixSentence(key string, facts startFacts) string {
	find := fmt.Sprintf("find its run from %s with dispatch results --issue %s", facts.Head, key)
	check := strconv.Quote(facts.Check)
	switch {
	case facts.Job == "" && facts.ReadFailed != "":
		return fmt.Sprintf(" This is a fix: check %s failed at %s (Dispatch could not be read for its job: %q; %s).", check, facts.Head, facts.ReadFailed, find)
	case facts.Page == "":
		return fmt.Sprintf(" This is a fix: check %s failed at %s (CI job %s; Dispatch holds no address of its page, so %s).", check, facts.Head,
			jobOf(record.TaskFix{JobName: facts.Job}), find)
	}
	return fmt.Sprintf(" This is a fix: check %s failed at %s (CI job %s ended %s, page %q).", check, facts.Head,
		jobOf(record.TaskFix{JobName: facts.Job}), strconv.Quote(facts.CICase), facts.Page)
}

// ciReader is one current reader of a task's CI news: the role, the issue whose role it is (the
// owning architect's for the owner), and the work it reads for (record.CIReader), which a row
// carries so that the outbox finishes it undelivered once that work is no longer current.
type ciReader struct {
	role   claim.Role
	issue  string
	reader record.CIReader
}

// pushesBesideFix says whether role's step pushes commits of its own while a fix of its task runs,
// and so has a branch beside the fix: every role of a step but the reviewer, which reads the task's
// head and creates no commit. It is the one owner of that rule: besideBranchOf names no branch for
// any other role, so no start, binding, fix-started row or update ask names one.
func pushesBesideFix(role claim.Role) bool {
	return role != "" && role != claim.RoleReviewer
}

// tellStepsOfFix tells each other step of w's task that runs or was handed work in this run (the
// run of its place that raised its entry carries that entry's task), and the owner where the task
// stands in the owner's acceptance, of fix, by one fix-started row each (record.CINewsFixStarted,
// tellFixStarted): the fix runs, the failure is the fix's, and, for each role but the reviewer,
// which creates no commit, that until its step ends it pushes only to its own branch beside the
// fix, which the row names and the step's open run is bound to here (toldBranch). Each row is for
// the step's current work, its entry where its step runs, or the owner's acceptance, so the outbox
// wakes a released reader and finishes a row whose work is no longer current undelivered.
//
// A step whose current start named this fix (toldByStart: it started while the fix read its job)
// was told by its own start's task, and the owner by the row of its move into accepting
// (tellOwnerOfFix), so each is told once. A step that has not started is told by its start (task).
// No step's report fails for this check, since the testing step judges no check a CI job runs
// (judgeStates), and a step that fails beside a fix for another cause moves nothing until the way
// after the fix (besideFix).
//
// Each other step's open run is marked as one the fix runs beside (record.Run.BesideFix,
// record.Store.MarkStepBesideFix), whether or not its step is told: what ReviewBesideFix reads of a
// review step that started before the fix, never the clock. toldByStart judges the run as it was
// read before the mark, as its own start left it.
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
	standsAt := walkScope(issue, w).standsAt()
	for i, at := range w.steps() {
		role := w.stepRole(i + 1)
		if i+1 == fix.Place || role == "" {
			continue
		}
		place := record.StepPlace{Task: w.Task, Kind: record.PlaceStep, Place: i + 1}
		run, _, err := e.store.LatestRun(ctx, tx, issue.Key, place)
		if err != nil {
			return err
		}
		open := run.Mark == record.RunOpen
		if open && run.BesideFix != fix.Fix {
			if err := e.store.MarkStepBesideFix(ctx, tx, run.Ref, fix.Fix); err != nil {
				return err
			}
		}
		to := roleRecipient{issue: issue.Key, role: role, row: issue.Key}
		if role == claim.RoleArchitect {
			// The owner's acceptance is no worker's step: the owner is told while the task
			// stands in it, the acceptance being its work.
			if standsAt != at || !open {
				continue
			}
			if to.issue, err = e.owningArchitect(ctx, tx, issue); err != nil {
				return err
			}
		} else {
			stepWalk := w
			stepWalk.Place = record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}
			handed, err := e.entryRunOn(ctx, tx, issue, stepWalk, role)
			if err != nil {
				return err
			}
			if handed.Entry.Entry == 0 || handed.Entry.Task == "" {
				continue
			}
		}
		reader := readerOf(readers, to, true)
		if e.toldByStart(run, fix) {
			continue
		}
		branch, err := e.toldBranch(ctx, tx, issue, place, run, fix, role)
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
func fixDirAt(dir WorkspaceDir) WorkspaceDir {
	if dir == nil {
		return nil
	}
	return func(key string, repo ghrepo.Repository) string {
		return workspace.FixDir(dir(key, repo))
	}
}

// fixTask is the task of fix on fixing, the scope of the fix's task standing at the fix's step
// (startFix): the task a start of that step is told (task), in that step's phase, composed from the
// store's records of the issue (fixTaskText): its phases rows, the start's typed facts
// (startFacts), what the issue's plan tells the task (planToldOf) and the task's own pull request
// (record.Store.PullRequestOfTask), which it answers beside the task, so the fix's start names the
// pull request its task names.
func (e *Engine) fixTask(ctx context.Context, tx pgx.Tx, fixing TaskScope, fix record.TaskFix) (string, *record.PullRequest, error) {
	issue, w := fixing.issue, fixing.walk
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return "", nil, err
	}
	facts, err := e.startFacts(ctx, tx, issue, w)
	if err != nil {
		return "", nil, err
	}
	if !facts.Own || facts.Fix != fix.Fix {
		return "", nil, fmt.Errorf("compose the task of fix %d of task %s of %s: the start at its place stands beside fix %d", fix.Fix, fix.Task, issue.Key, facts.Fix)
	}
	told, err := planToldOf(issue, fixing.plan, w.Task)
	if err != nil {
		return "", nil, err
	}
	pr, err := e.store.PullRequestOfTask(ctx, tx, w.ID)
	if err != nil {
		return "", nil, err
	}
	text, err := fixTaskText(issue, w, rows, told, pr, fix, facts)
	return text, pr, err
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
	pr, err := e.store.PullRequestOfTask(ctx, tx, w.ID)
	if err != nil {
		return fixStarted{}, err
	}
	news := fixStarted{fix: fix, repo: prRepo(issue, pr)}
	if pr != nil {
		news.number = pr.Number
	}
	held, err := e.store.HeadStates(ctx, tx, issue.Key, e.cfg.RepositoryRenames.CanonicalKey(news.repo), fix.Head)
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
	addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{to}, nil, nil)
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

// toldByStart says whether run, the latest run of a step beside fix, told that step of fix
// already: its start named fix (record.Run.BesideFix, written in the transaction that started the
// run, bindBesideFix), so the fix's start sends that step no fix-started row. A run started before
// the fix opened, in an earlier fact or earlier in the fact that opened it, named none; the fix's
// start marks it beside the fix only after this has read it (tellStepsOfFix). It reads no clock:
// under a fixed clock, or with the start and the fix's opening in one microsecond, a start before
// the fix reads as one after.
func (e *Engine) toldByStart(run record.Run, fix record.TaskFix) bool {
	return run.BesideFix == fix.Fix
}

// toldBranch is the branch beside fix that role's step at place pushes to, which the fix-started row
// to it names, "" for a role whose step pushes none (besideBranchOf): the branch run, the step's
// latest run, is bound to already where it is open, which a later fix's start keeps, else the
// step's branch beside fix, which the open run is bound to here (SetStepPushBranch). A step whose
// run has ended, or that has none, is bound to nothing.
func (e *Engine) toldBranch(ctx context.Context, tx pgx.Tx, issue record.Issue, place record.StepPlace, run record.Run, fix record.TaskFix,
	role claim.Role) (string, error) {
	open := run.Mark == record.RunOpen
	if open && run.PushBranch != "" {
		return run.PushBranch, nil
	}
	branch, ok := e.besideBranchOf(issue, place.Task, fix.Fix, role)
	if !ok || !open {
		return branch, nil
	}
	return branch, e.store.SetStepPushBranch(ctx, tx, run.Ref, branch)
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
// it records. The check is quoted at each mention, as fixSentence quotes it.
func fixStartedBody(key string, news fixStarted, role claim.Role, branch string) string {
	fix := news.fix
	check := strconv.Quote(fix.Check)
	body := fmt.Sprintf("A fix of task %s of %s runs: check %s failed at %s (CI job %s). It is step %d (%s) again, in a working copy of its own.",
		fix.Task, key, check, fix.Head, jobOf(fix), fix.Place, news.step)
	body += " Leave that failure to the fix: your report does not fail for it, and you run its job no more."
	if branch == "" {
		return body + " Until your step ends, push nothing to the branch of the task."
	}
	body += pushBesideSentence(branch)
	if role == claim.RoleArchitect {
		return body + fmt.Sprintf(" Accept only where each check but %s reads yes at the head of the pull request. %s is the fix's, and it does not hold your acceptance. "+
			"A result at a commit of your own branch counts for nothing.", check, check) + refusedPushSentence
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

// fixWay is the way a fix's end takes, which record.TaskFix.Way stores as its number (the
// fix_beside_steps migration holds the column to 0 through 4): each read of a fix's way converts
// the stored number to it, and each write converts it back, so the code names a way by these alone.
type fixWay int

const (
	// wayPending is the way of a fix whose end has not decided one yet: the zero value, which a
	// fix holds from its start until its end takes one of R7a's three or a stop takes wayNone.
	wayPending fixWay = 0
	// wayReturn returns the task to an earlier step.
	wayReturn fixWay = 1
	// wayAfterFix runs again the steps after the fix's own.
	wayAfterFix fixWay = 2
	// wayOn leaves each step its result.
	wayOn fixWay = 3
	// wayNone is the way of a fix a stop, a leave or a new generation ended: it takes none of
	// R7a's three, and no later end of a step takes one for it (afterFix, besideFix).
	wayNone fixWay = 4
)

// startFacts is the typed facts of a start of the step of issue's task standing at w's place on w
// (the type's doc): the place w's task stands at where it works (Walk.workPhase), the step its
// start's text names (standingText), never the issue's copy of its phase.
func (e *Engine) startFacts(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (startFacts, error) {
	place, ok := w.placeIn(w.workPhase(issue))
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
	pr, err := e.store.PullRequestOfTask(ctx, tx, w.ID)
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
	held, err := e.store.HeadStates(ctx, tx, issue.Key, e.cfg.RepositoryRenames.CanonicalKey(repo), head)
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
	held, err := e.store.HeadStates(ctx, tx, issue.Key, e.cfg.RepositoryRenames.CanonicalKey(prRepo(issue, pr)), fix.Head)
	if err != nil {
		return startFacts{}, err
	}
	facts := e.ownFacts(issue, w, fix, held.States[fix.Check].CICase)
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
// before the fix ended. The role is the step's own (Walk.stepRole): the role of the step's phase,
// a phase of a step of the plan, which admitted never is, and at step the role the plan names; the
// implementer's branch beside the fix is the fix's own, which its end push took whole. false for
// every other start.
func (e *Engine) keptFacts(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, place int) (startFacts, bool, error) {
	fix, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil || fix == nil || fixWay(fix.Way) != wayAfterFix || place <= fix.Place {
		return startFacts{}, false, err
	}
	role := w.stepRole(place)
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
// reviewer none), the step's branch: the one its open run is bound to already
// (record.Run.PushBranch), which a later fix's start keeps, else its own branch beside open,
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

// boundBranch is the branch beside a fix that the open run of the step at place of w's task of
// issue is bound to (record.Run.PushBranch), "" for none, the fix the branch names
// (record.Store.FixAt), nil for none, and the head the daemon holds of a push of the branch, read
// from that fix (record.TaskFix.Pushed), "" for none.
func (e *Engine) boundBranch(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, place int) (branch, pushed string, fix *record.TaskFix, err error) {
	run, _, err := e.store.LatestRun(ctx, tx, issue.Key, record.StepPlace{Task: w.Task, Kind: record.PlaceStep, Place: place})
	if err != nil || run.Mark != record.RunOpen || run.PushBranch == "" {
		return "", "", nil, err
	}
	_, _, _, number, role, ok := claim.MatchBesideBranch(run.PushBranch, []string{w.Task})
	if !ok {
		return run.PushBranch, "", nil, nil
	}
	fix, err = e.store.FixAt(ctx, tx, issue.Key, issue.Generation, w.Task, number)
	if err != nil || fix == nil {
		return run.PushBranch, "", nil, err
	}
	return run.PushBranch, fix.Pushed[string(role)], fix, nil
}

// stepStanding is where the work of the worker of s's task stands (standingPart, from rows, the
// issue's phases rows where the caller read them, and pull, the task's pull request as the caller
// read it), with the daemon's lines of a fix and of the task's CI after the standing's own
// (fixLines): a step beside a fix that reads its job or runs is told the fix's, and an
// implementation step of a task that takes a fix the checks that fail at the head. A transition's
// start (start), a held phase's retry (restart) and every resume (resumeTaskOn) compose their task
// from it, so each of those starts of a step beside a fix carries the same lines. A parent's return
// out of awaiting_children (ReturnFromChildren) composes its task from standingPart alone, so it
// carries none of them.
func (e *Engine) stepStanding(ctx context.Context, tx pgx.Tx, s TaskScope, rows []record.PhaseRow, pull taskPull) (Standing, error) {
	at, err := e.standingPart(ctx, tx, s, rows, pull)
	if err != nil {
		return Standing{}, err
	}
	beside, err := e.fixLines(ctx, tx, s.issue, s.walk)
	if err != nil {
		return Standing{}, err
	}
	at.lines += beside
	return at, nil
}
