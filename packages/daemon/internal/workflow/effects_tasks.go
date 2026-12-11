package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ReviewerTask is task as the reviewer of issue is given it now: task followed by the daemon's two
// sentences of its review round (namingTheReviewRound), read from the phase the issue stands in and
// the reviewer's phases row as tx holds them. The queue names each reviewer's start it queues
// through it (queuedRow), and the daemon's start executor names a start of the reviewer queued for
// news alone through it, which carries no task for the queue to name and is composed only when it
// runs (the daemon's newsForStart).
func ReviewerTask(ctx context.Context, tx pgx.Tx, store record.Store, issue, task string) (string, error) {
	standing, err := store.Issue(ctx, tx, issue)
	if err != nil {
		return "", err
	}
	// An issue the record does not hold stands in no phase and holds no row, so its reviewer's
	// task names neither a commit nor an entry.
	var standsIn phase.Phase
	var row record.PhaseRow
	if standing != nil {
		rows, err := store.Phases(ctx, tx, issue)
		if err != nil {
			return "", err
		}
		standsIn, row = standing.Phase, record.PhaseRowOf(rows, claim.RoleReviewer)
	}
	return namingTheReviewRound(task, claim.RoleReviewer, standsIn, row), nil
}

// testerVerdictLabel labels the tester's verdict a started worker's task carries. The reviewer's
// prompt names it as the tester's result rather than its own (prompts/go/reviewer.md).
const testerVerdictLabel = "Tester's verdict"

// startTaskOf is what a start of a step (Engine.start) begun tells the worker of issue, s's copy,
// at the standing at, which the start reads itself (standingPart): the task begun holds as written
// (record.WaitedStart.StartTask), the task the return out of awaiting_children hands its start,
// and else the task composed from where the work stands, begun's report, the report of the step
// before and the task's pull request as the move read them (startReport), and begun's reason, the
// move's own (taskReported). A start whose step waits for its agent keeps begun whole on its
// task's row, and the start after the wait is that start again, so a move back keeps its report,
// its reason and its mark through the wait, a move forward the report of the step before, and a
// return from children its task.
func startTaskOf(begun record.WaitedStart, issue record.Issue, at Standing) string {
	if begun.StartTask != "" {
		return begun.StartTask
	}
	return taskReported(issue, at, begun.StartReport, begun.StartReason)
}

// entryWork is the task the worker of row's entry was given for it, as it was composed, before the
// daemon decorated its send: the given task where it was given for that entry in the issue's
// generation (record.PhaseRow.GivenFor; record.PhaseRow.Given, which the raise of the entry and
// each retry of it write, enter and restart), whatever the row's EntryTask holds, so a retry after
// a generation's clear emptied that task is held too. It is what the admission pass holds for a
// start that has not reached its worker and for a phase it stops in the middle (StopForChildren),
// read from the row alone, so it holds the same task whether or not the turn that took it has
// ended, and the return decorates it once.
//
// A row whose given task is of another entry or another generation of the issue, or that holds
// none, was given no task for its entry in this generation by this release, as on the rows the
// upgrade finds, on an entry the release before raised after a rollback, and on a row whose
// generation that release cleared on an issue it gave a new generation, which leaves the given
// task beside the entry it keeps (record.GivenTask.Generation). For such a row the hold is the
// work the entry was raised with (EntryTask), which the release before stored as it was composed
// for every role but the reviewer, since it adds no base-merge sentence; and not the task of a
// retry that release made of the entry, which it kept on its queued start row and the claim's
// pending delivery, neither of which the hold reads. It stored the reviewer's with the two
// sentences of its round, which the return names again for an entry of its own, so the reviewer's
// hold is the phase's resume task at the standing at (resumeText), as is the hold of a row a
// generation's clear left with no task, which a claim behind its entry is sent too
// (sendOwedEntry). The resume task is composed with no base-merge sentence.
func entryWork(issue record.Issue, row record.PhaseRow, at Standing) string {
	if given, ok := row.GivenFor(issue.Generation); ok {
		return given
	}
	if row.EntryTask != "" && row.Role != claim.RoleReviewer {
		return row.EntryTask
	}
	return resumeText(issue, at)
}

// The labels of a started worker's task that a prompt or a skill names to the worker, each the
// text before the colon of one of the task's lines. Every line of the task is built from its
// label here, and TestEachTaskLabelIsALineTheTaskWrites holds each label's text, so a label renamed
// here alone fails there.
// testerVerdictLabel, above, and reviewround's CommitLabel and EntryLabel are three more, tied by
// tests of their own.
const (
	phaseLabel       = "Phase"
	workingCopyLabel = "Working copy"
	planTaskLabel    = "Task"
	stepsLabel       = "Steps"
	taskTextLabel    = "Task text"
	reportedLabel    = "reported"
	handoffLabel     = "Handoff"
	pullRequestLabel = "Pull request"
	reasonLabel      = "Reason"
)

// task is what a started worker is told. It names the phase the worker starts, which the issue
// record already holds: one role runs several phases (the implementer runs implementing and
// retro), and a resumed session cannot otherwise tell a new phase from its last. at is where the
// worker's work stands (standingPart): its working copy line opens the task, on a line of its own
// before the continue line and the Dispatch title it holds, so no words a person wrote stand
// before it (workingCopyLine); its lines are placed right after the continue line, and the text of
// its task's block, which the owner of the issue wrote, last of all (Standing.owners).
// The handoff a phase ended with is a Dispatch handoff record on the issue. The line names it by
// its phase word and the version the daemon accepted, with the command that reads that version,
// because `Handoff commit:` and the verdict are that version's. It also names the command that
// reads the phase's newest version, because a writer may record a correction after the daemon
// accepted its record, and a reader given only the pinned command would never read it
// (dispatch://INFRA-2980); where a commit is named too, the line says that head stands whatever a
// later version names. A commit is named, as `Handoff commit:`, whenever the completion reported
// one: the head the planner's, the implementer's, the tester's or the reviewer's record names, and
// the commit retro and the merger stand on.
// A verdict of one of Legion's roles is always the tester's, since the daemon accepts one from no
// other of them on a phase completion (api/handoff.go, VERDICT_ROLE_FORBIDDEN; the implementer's
// check report is no phase completion and starts nobody), so the line names the tester: the
// reviewer it starts on a pass reads it as the tester's report, never as a field of its own
// completion. A role the deployment defines reports a verdict and writes no handoff record, so its
// report is named by its own step and role, ` Step <i> (<role>) reported: <verdict>.`, with its
// summary after it: <i> is the place of the step the row's entry was raised for (StepPlace).
//
// A merger started in merging at the head a merge forward left (mergedForwardHead) is told that
// this head restarts no phase and how it merges (record.MergedHeadApproval).
// The merger's task is built at the one move into merging, retro's completion, or the pass of the
// task's last step on the line of the retro beside the merge, at that line's release of a parent
// held before its merge and its retro (StartHeldRetro), and at the retry of a held merging
// (retryPhase); each reads the pull request in its own transaction, so pr says what the record
// holds.
//
// The retro of an open issue whose own pull request merged reports an unmet requirement as a defect
// with report_defect, which starts the issue's next change (openMergedFindingsClause). A merge into
// another issue's branch (record.PullRequest.MergedIntoIssueBase) is no merge of the issue, which
// stays in merging and never reaches a next change, so its retro sends an unmet requirement and
// each other defect to the tree's root architect, as a retro after the close does (findingsClause).
// A root architect's topic that cannot be built (rootArchitectTopic) is the task's error.
//
// The task is the work as it was composed, with none of the daemon's decorations of a send: the
// start that sends it ends a testing task of a parent with the base-merge sentence
// (withBaseMergeRun), and a reviewer's with the sentences of its round (namingTheReviewRound).
// So the task a start of a phase keeps as the task its role was given (enter, restart) and the
// task a held start keeps, this task built for the held phase (holdForChildren, retryPhase), carry
// none of them.
func task(issue record.Issue, at Standing, handoff record.PhaseRow, pr *record.PullRequest, reason string) (string, error) {
	report, err := startReport(issue, handoff, pr)
	if err != nil {
		return "", err
	}
	return taskReported(issue, at, report, reason), nil
}

// taskReported is task with what it tells between where the work stands and its reason composed
// already (startReport): the one place a task is put together from its parts, so a start told
// after a wait for its agent, from the report its start kept (record.WaitedStart.StartReport,
// startTaskOf), is told what the start that waited would have been. The report, which names the
// task's own pull request, is followed by the pull requests the issue links that the task works,
// read where the work stands at the start (Standing.links, linkedPart), then the reason.
func taskReported(issue record.Issue, at Standing, report, reason string) string {
	text := taskOpening(issue, at) + at.lines + report + at.links
	if reason != "" {
		text += " " + reasonLabel + ": " + sentence(reason)
	}
	return text + at.owners
}

// startReport is what a start of a step of issue tells between where the work stands and its reason
// (task): the report of the step before it that handoff is the row of (Handoff:, Handoff commit:,
// the tester's verdict or the report of a step of the deployment's), then pr, the task's pull
// request, named as owner/name#number (pullRequestPart), with what a retro and a merge read of it,
// each sentence after a space. It reads issue's key, phase, project and tree and no standing, so the
// start of a step that waits for its agent keeps it as written (Engine.start), and the start after
// the wait tells it in its place. Its one error is the root architect's topic a retro's findings
// name (rootArchitectTopic).
func startReport(issue record.Issue, handoff record.PhaseRow, pr *record.PullRequest) (string, error) {
	var text string
	if handoff.HandoffRecord != "" {
		word := handoffWord(handoff.Role)
		text += fmt.Sprintf(" %[4]s: %[1]s version %[2]d (dispatch handoff-read --issue %[3]s --phase %[1]s --version %[2]d); the newest version of that record: dispatch handoff-read --issue %[3]s --phase %[1]s. A version above %[2]d is a correction its writer recorded after the daemon accepted version %[2]d, so read it too.", word, handoff.HandoffVersion, issue.Key, handoffLabel)
	}
	if handoff.HandoffCommit != "" {
		text += " Handoff commit: " + handoff.HandoffCommit + "."
		if handoff.HandoffRecord != "" {
			text += " Where a later version names another head, the head this task names is still " + handoff.HandoffCommit + "."
		}
	}
	switch {
	case handoff.Verdict == "":
	case claim.IsDeploymentRole(handoff.Role):
		text += fmt.Sprintf(" Step %d (%s) %s: %s.", handoff.StepPlace, handoff.Role, reportedLabel, handoff.Verdict)
		if summary := strings.TrimSpace(handoff.Summary); summary != "" {
			text += " " + sentence(summary)
		}
	default:
		text += " " + testerVerdictLabel + ": " + handoff.Verdict + "."
	}
	text += pullRequestPart(issue, pr, scopedPulls{})
	if issue.Phase == phase.Retro && record.IssueMerged(pr) {
		text += openMergedFindingsClause
	}
	if issue.Phase == phase.Retro && record.MergedIntoIssueBranch(pr) {
		topic, err := rootArchitectTopic(issue)
		if err != nil {
			return "", err
		}
		text += findingsClause(topic)
	}
	if issue.Phase == phase.Merging && pr != nil && mergedForwardHead(*pr) {
		text += fmt.Sprintf(" Head %s is a merge of %s forward, and it restarts no phase.", pr.HeadSHA, pr.MergeForward.Base) +
			record.MergedHeadApproval("head "+pr.HeadSHA)
	}
	return text, nil
}

// sentence is s ended as a sentence: s itself where it already ends with a full stop, a question
// mark or an exclamation mark, as a review's body or a person's reason often does, and s with a
// full stop otherwise, so a reason that ends its own sentence is not given a second stop.
func sentence(s string) string {
	if strings.HasSuffix(s, ".") || strings.HasSuffix(s, "?") || strings.HasSuffix(s, "!") {
		return s
	}
	return s + "."
}

// taskOpening is how every task of a phase worker opens (task, resumeText): the working copy line
// of at, where the work stands (Standing.workingCopy), then workingCopyEnd, which ends the line,
// and the continue line. Every standing holds that line (WorkingCopy writes the branch alone where
// it names no directory). The working copy line comes first, so the Dispatch title, the one part
// of the opening a person wrote, stands after it and can neither move it nor be read in its place
// when a send writes it again (workingCopyLine).
func taskOpening(issue record.Issue, at Standing) string {
	return at.workingCopy + workingCopyEnd + continueLine(issue)
}

// continueOpening is how the continue line begins (continueLine), and so how a task an earlier
// release composed begins, which opened with that line (earlierWorkingCopy).
const continueOpening = "Continue "

// continueLine is the line of a phase worker's task that follows its working copy line
// (taskOpening): the issue's Dispatch title, then its key and the phase the worker starts in
// (continueEnding), and, for an issue whose spec is a view on an ancestor's requirements, the
// sentence that says so (viewSentence).
func continueLine(issue record.Issue) string {
	text := continueOpening + issue.Title + continueEnding(issue.Key) + string(issue.Phase) + "."
	if view := viewSentence(issue); view != "" {
		text += " " + view
	}
	return text
}

// continueEnding is what the continue line of the issue key holds between its title and its
// phase. The title is the one part of that line a person wrote, so the first place these words
// stand in a task is where its title ends, unless the title holds them too. This release's tasks
// put the working copy line before the continue line, so no search for these words finds it; a
// task an earlier release composed, which held that line after them, is read from their first
// place (earlierWorkingCopy), and a title that holds them hides the line in such a task alone.
func continueEnding(key string) string {
	return ". Issue: " + key + ". " + phaseLabel + ": "
}

// viewSentence is the one sentence each task of a phase worker of issue carries when its spec is
// a view on an ancestor's requirements (record.Issue.ViewOf, dispatch://INFRA-3320, R4), and ""
// for any other issue: the issue's requirements are the parts of the ancestor's requirements that
// the Delivers: line of the issue's spec names. It says what Dispatch's Coverage line for the issue
// reads, and why that is no gap. A view holds no requirement block (api's viewOf refuses one,
// VIEW_HOLDS_REQUIREMENT), and Dispatch's coverage of a spec that marks none is the single gap
// line "the spec marks no requirements" (envoy's dispatch/api/coverage.go, noRequirementsGap).
// Every check of a view serves a requirement block of the ancestor's primary document
// (VIEW_SERVES_OUTSIDE_BASIS, VIEW_CHECK_SERVES_NOTHING), the ancestor stands on the issue's
// child_of chain, and the ancestor's coverage counts the check blocks of every issue under it
// that serve its requirements (coverage.go, refs.IssueDescendants and servingBlockCounts), so the
// view's checks count there. The task is built from the record alone, inside the transition, so
// the view fact the last registration of the spec step recorded is what it reads, whether a basis
// or a person's approval opened that step, and no document is read.
func viewSentence(issue record.Issue) string {
	if issue.ViewOf == "" {
		return ""
	}
	return fmt.Sprintf("%[1]s is a view on %[2]s: the requirements of %[1]s are the parts of the requirements of %[2]s that the Delivers: line in the spec of %[1]s names,"+
		" so Dispatch's Coverage line for %[1]s reads \"the spec marks no requirements\", which is no gap in its work: %[1]s's checks count in %[2]s's Coverage.",
		issue.Key, issue.ViewOf)
}

// handoffWord is the word of the Dispatch handoff record role writes (phase.Handoff's writer), ""
// for a role that writes none.
func handoffWord(role claim.Role) string {
	for _, p := range phase.All {
		if word, writer, ok := phase.Handoff(p); ok && writer == role {
			return word
		}
	}
	return ""
}

// resumeText is what a worker started for a phase already under way is told, at the standing at.
// No handoff begins that phase — the run that did is over — so the task names the phase and says
// to carry the work on, which is what a resumed session needs to tell this phase from its last.
// It opens as a start's task does (taskOpening), with the standing's working copy line and then,
// after a line break, the continue line; the standing's lines stand right after the continue line
// and the text of its task's block last, as a start's task places them (task): a worker resumed in
// a fresh session has no earlier task to read them from.
func resumeText(issue record.Issue, at Standing) string {
	return taskOpening(issue, at) + at.lines + at.pull + " Resume the existing phase work." + at.owners
}

// ResumeTask is the resume task of the worker of the step of s's task, standing where the record
// holds its work (standingPart): the working copy the runtime gives it (Config.WorkspaceDir) and,
// for a run with plan rows, its task and its step. It is the one place every resume the engine sends
// is composed: the promotion's start of a mid-phase worker (StartPromotedWorker, through
// resumeTaskOn), an owed entry sent with no task (sendOwedEntry), the boot's resume by rule, the
// cutover's repair of a merger, the catch-up's resume and the silence repair.
//
// It answers the task as a start sends it, with the base-merge sentence where issue is a parent in
// testing (withBaseMergeRun): every testing task of a parent asks for the round on the head merged
// with its base's tip, and the resume task is no exception, since each of those starts hands it to
// a session that may have read none of the task that first asked. It reads the phase issue stands
// in and not the role that works it: the architect's phases, admitted and accepting, are not
// testing, so their resume task takes no sentence. A re-admitted tree's promotion
// (StartPromotedWorker) composes the resume task alone (resumeTaskOn) and its start decorates it
// (enter), and the admission pass's hold of a phase whose row holds no task it can keep
// (entryWork) composes it alone too (resumeText), which the return decorates once.
//
// It is exported for the tests of other packages that hold a start's task to the resume task
// (internal/admit's re-admission cases, internal/daemon's resume, silence and upgrade cases), as
// StartOrOwe is for the rows they queue, so that what those cases expect is the text production
// composes. Production code outside this package adds no caller. It reads the issue's phases rows
// itself where a step's reports need them (standingPart); a caller that has read them in this fact
// hands them over instead (resumeTaskFrom).
func (e *Engine) ResumeTask(ctx context.Context, tx pgx.Tx, s TaskScope) (string, error) {
	return e.resumeTaskFrom(ctx, tx, s, nil)
}

// resumeTaskFrom is ResumeTask over workers, the issue's phases rows where the caller read them in
// this fact (a ready's, claimReady), nil for none, which the step's reports are written from
// (standingPart), so a ready that composes the resume task reads the rows once.
func (e *Engine) resumeTaskFrom(ctx context.Context, tx pgx.Tx, s TaskScope, workers *stepWorkers) (string, error) {
	work, err := e.resumeTaskOn(ctx, tx, s, workers)
	if err != nil {
		return "", err
	}
	return e.withBaseMergeRun(ctx, tx, s.issue, work)
}

// resumeTaskOn is the resume task of the step of s's task, as it is composed: ResumeTask with none
// of a send's decorations. workers is the issue's phases rows where the caller read them, nil for
// none (standingPart).
func (e *Engine) resumeTaskOn(ctx context.Context, tx pgx.Tx, s TaskScope, workers *stepWorkers) (string, error) {
	at, err := e.standingPart(ctx, tx, s, workers)
	if err != nil {
		return "", err
	}
	return resumeText(s.issue, at), nil
}

// baseMergeRun is the tester's rule for every round of a parent (dispatch://INFRA-3320 R12 and
// R14): the head is tested merged with the tip of the pull request's base branch once that tip
// carries each needed child's merge, in a checkout of the tester's own that it never pushes, and
// each result is recorded at the head with the base commit it ran on, which the architect accepts
// the parent on.
const baseMergeRun = "Test the head merged with the tip of the pull request's base branch, read at the round's start once that tip carries each needed child's merge, in a checkout of your own outside the issue's workspace that you never push; record each result at the head with an `--observed` line naming that base commit, a carried pass too; size the round over the whole tested tree's difference."

// withBaseMergeRun is work, the task composed for a start of a phase worker on issue, as the start
// sends it: with the base-merge sentence (baseMergeRun) added at its end where issue is a parent in
// testing, and as it stands otherwise. A parent is an issue with a Dispatch child of any status in
// the daemon's copy of Dispatch (Store.HasDispatchChildren, one exists query), whether or not it
// ever waited on one: every testing task of a parent asks for the round on the head merged with
// the tip of the pull request's base branch. The copy is read only where issue stands in testing,
// so a start of another phase, the admission pass's send of each owed entry among them, reads
// nothing more.
//
// work carries no copy of the sentence: the sentence is a decoration of a send, the one of the
// daemon's two made here, once, by the raise of a phase worker's entry (enter), the retry of one
// (restart) and the send of the phase's resume task (ResumeTask); the reviewer's round
// sentences are the other, written after it (namingTheReviewRound). It is never part of the task
// the record keeps as the one a role was given (record.PhaseRow.Given) or the task a held start
// keeps (record.ChildrenWait.Task), so a release that changes the sentence finds no copy of an
// earlier one in either. An architect's task takes no sentence: enter calls this for a phase
// worker alone, restart starts no architect, and the phases an architect works, admitted and
// accepting, are not testing.
func (e *Engine) withBaseMergeRun(ctx context.Context, tx pgx.Tx, issue record.Issue, work string) (string, error) {
	if issue.Phase != phase.Testing {
		return work, nil
	}
	parent, err := e.store.HasDispatchChildren(ctx, tx, issue.Key)
	if err != nil {
		return "", err
	}
	if !parent {
		return work, nil
	}
	return work + " " + baseMergeRun, nil
}
