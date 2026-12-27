package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// Standing is the part of a start's task that names where the started worker's work stands, as
// standingPart writes it, in four parts a task places apart. Its working copy line is the daemon's
// and every start's, and a task opens with it, ahead of the continue line and the issue's Dispatch
// title (task, resumeText), so no words a person wrote stand before it (workingCopyLine). Its
// lines are the daemon's too: for an issue with plan rows the task, the worker's step in it, the
// task's steps and the report of each earlier step, which a task places right after its continue
// line, each with the space before it. Its owners part is a step worker's and the retro's: the
// text of the task's block, which the owner of the issue wrote in a version of the plan document
// and which a task places last of what it composes, after every line of the daemon's, inside a
// fence (ownersText), so a line of that text shaped like one of the daemon's labels is never read
// as the daemon's; the queue adds the two sentences of a reviewer's round after the fence
// (namingTheReviewRound, queuedRow). Its phase is the phase the started worker works, which the
// continue line names (continueLine): the phase of its task's place, read from the walk
// (Walk.workPhase) and never from the issue's copy, for an issue with plan rows. Its pull requests
// are the task's own and, for the task that works the issue's links, each it links (pull), as one
// line, which a resume names (resumeText); a start names the line of its own pull request alone
// (own), what it is told of that pull request (pullNotes) and then the links alone (links), after
// the report of the step before (taskReported). A start reads them where the work stands when it
// is told, so a start told after a wait names the pull request its task has then. It has a type of
// its own, so a caller of task passes the one writer's part and no other string in its place. A
// package outside this one gets a value of it from WorkingCopy alone.
type Standing struct {
	workingCopy, lines, owners string
	// offer is the line a task on a branch of its own carries right after its working copy line
	// (taskOpening, workingCopyOffer), with its own workingCopyEnd, and "" for a task on the issue's
	// own branch, whose working copy is the issue's workspace.
	offer string
	phase phase.Phase
	// pull is the line that names the pull requests of the worker's task, its own and, for the task
	// that works the issue's links, each it links (pullRequestPart), which a resume names. own is
	// that line of its own pull request alone, pullNotes what a start is told of that pull request
	// after it (pullRequestNotes, and pushesOntoOwnPullRequest for a step of the type implementation
	// where it is open) and links the linked pull requests alone (linkedPart): a start names the
	// three in that order (taskReported). Each is "" where the task has none.
	pull, own, pullNotes, links string
	linkedPullRows              []record.PullRequest
	// where is the directory the working copy line names, "" where it names none (workingCopyOf):
	// the working copy the repair of a join that standingText tells is made in (joinToRepair), and
	// the one a remedy names (WorkingCopyArg). String writes nothing of it.
	where string
	// reports is the step of a task whose earlier steps' reports lines names (reportsBefore), the
	// zero priorReports where it names none, so a start's own report leaves out a deployment step's
	// verdict and summary that lines already holds (deploymentReportInStanding).
	reports priorReports
}

// String is the standing as one text, its working copy line, its lines, its pull requests and
// what a start is told of them, then its owners part: a task places them apart (task, resumeText),
// so this is for a reader that holds a standing alone, such as a test of WorkingCopy.
func (s Standing) String() string { return s.workingCopy + s.lines + s.pull + s.pullNotes + s.owners }

// WorkingCopy is the standing of a start of an issue with no plan rows, its working copy line
// alone: `Working copy: branch legion/<KEY>, directory <dir>.`. If dir gives a directory on the
// issue's recorded repository, the line names it. A task on a distinct branch names its own
// working copy (taskWorkingCopy). Without a directory or a valid repository, name only the branch.
//
// The line a task is composed with is the record's at the composing, and the task is kept as
// composed (record.PhaseRow.EntryTask, the claim's pending delivery) and sent later. So every send
// writes the line again for the process the task goes to (Engine.WorkingCopyAtSend), from the
// repository that process was launched on (supervise's Claim.WorkingRepository), and the two are
// the one writer's words: a correction of the issue's repository
// (record.Store.CorrectIssueRepository) moves the record at once and the process only at its next
// launch, so the recipient is told the workspace it is in, and its next launch moves the directory.
func WorkingCopy(issue record.Issue, dir WorkspaceDir) Standing {
	return workingCopyOf(issue, issue.Phase, issue.Key, dir)
}

// taskWorkingCopy is the standing of a start of issue's task on branch (Walk.Branch) for the
// worker of phase at, its working copy line and, for a task's own branch, the offer after it:
// WorkingCopy's line for "" and for the issue's own branch, and for a task's own branch the line of
// that task's working copy beside the issue's, for every role, the reviewer included, and the
// offer of the command that makes that working copy (workingCopyOffer). A branch of another issue,
// or of no task, is refused.
func taskWorkingCopy(issue record.Issue, at phase.Phase, branch string, dir WorkspaceDir) (Standing, error) {
	if branch == "" {
		return workingCopyOf(issue, at, issue.Key, dir), nil
	}
	name, ok := workingCopyName(issue.Key, branch)
	if !ok {
		return Standing{}, fmt.Errorf("its branch %q is of no task of %s", branch, issue.Key)
	}
	standing := workingCopyOf(issue, at, name, dir)
	if name != issue.Key {
		standing.offer = workingCopyOffer(claim.IssueBranch(name), name)
	}
	return standing, nil
}

// walkWorkingCopy is the working copy of w's task, which taskWorkingCopy gives an ordinary task. A
// task whose work is an existing pull request has a copy of its own named for its Legion branch
// (Walk.copyBranch), checked out at the pull request's head branch, w.Branch, which no agent pushes
// to: its line names that head and its offer the `legion working-copy --ref` that makes the copy.
func walkWorkingCopy(issue record.Issue, at phase.Phase, w Walk, dir WorkspaceDir) (Standing, error) {
	if !w.PullRequestWork {
		return taskWorkingCopy(issue, at, w.Branch, dir)
	}
	branch := w.copyBranch(issue.Key)
	name, ok := workingCopyName(issue.Key, branch)
	if !ok || !claim.LiteralImportedRef(w.Branch) {
		return Standing{}, fmt.Errorf("task %s of %s cannot check out pull request head branch %q", w.Task, issue.Key, w.Branch)
	}
	standing := workingCopyOf(issue, at, name, dir)
	ref := shellprefix.Word(w.Branch)
	standing.workingCopy = workingCopyLineOfRef(ref, standing.where)
	standing.offer = "`legion working-copy --branch " + branch + " --ref " + ref +
		"` checks out the pull request's head in this task's working copy without tracking the branch." + workingCopyEnd
	return standing, nil
}

// workingCopyOffer is the line that offers a task's worker on branch, a branch of the task's own
// whose working copy is named name (<KEY>.<part>, workingCopyName), the command that makes the
// task's working copy: the daemon makes no working copy at a task's send, so the worker makes it in
// its own turn where it is not there yet, with `legion working-copy`, which prints its directory.
// It is offered and not required. For a worker whose image holds a `legion` without that command
// (a pod the release before made), the line gives the same copy in plain jj (taskCopyFallback),
// which finds the copy's directory from the worker's own LEGION_WORKSPACE, so the line names no
// directory of its own beside the one the working copy line names. The line ends with
// workingCopyEnd, so the working copy line before it stays the task's first line
// (workingCopyLine), and a send writes that line again and leaves this one as it was composed.
func workingCopyOffer(branch, name string) string {
	return "`legion working-copy --branch " + branch + "` makes this task's working copy where it is not there yet and prints its directory." +
		" With a `legion` that has no working-copy command: `" + taskCopyFallback(branch, name) + "`." + workingCopyEnd
}

// taskCopyFallback is the working copy named name of the task on branch in plain jj, where it is not
// there yet, as workspace.ProvisionTask makes a new one. Its directory is the one workspace.TaskDir
// derives: name, lower-cased, beside the issue's working copy (LEGION_WORKSPACE), so it is the
// directory the task's working copy line names wherever a send wrote that line. A copy already
// there is left as it is. Every jj command runs in the issue's shared clone, the colocated clone
// whose git directory the issue's working copy shares, and none in the issue's working copy, whose
// edits another role may not have committed: a jj command there would snapshot them. The fetch and
// the track take no snapshot (--ignore-working-copy), and the fetch keeps the commits it leaves
// unreachable (git.abandon-unreachable-commits false, as workspace.StartAtBranch's fetch names it),
// whatever the clone's configuration says. A branch origin does not have is refused before
// anything is added: the fetch and the track exit 0 with a warning, so the line reads origin's row
// first. The workspace is added from the clone, which holds no file, with every file checked out
// (--sparse-patterns full), and named for its directory, as ProvisionTask names it.
func taskCopyFallback(branch, name string) string {
	dir := shellprefix.Word(strings.ToLower(name))
	at, origin, row := shellprefix.Word(branch), shellprefix.Word(branch+"@origin"), shellprefix.Word(jjrevset.OneOrigin(branch))
	return `(c=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir) && d="$(dirname "$LEGION_WORKSPACE")"/` + dir +
		` && { test -d "$d" || { cd "${c%/*}" && jj --ignore-working-copy git fetch --config=git.abandon-unreachable-commits=false --branch ` + at +
		` && jj --ignore-working-copy log --no-graph -r ` + row + ` -T commit_id >/dev/null && jj --ignore-working-copy bookmark track ` + origin +
		` && jj workspace add "$d" --name ` + dir + ` --revision ` + at + ` --sparse-patterns full; }; })`
}

// issueWorkingCopyArg is the issue's own working copy as a jj command the daemon tells a worker
// names it after -R, quoted for the shell: the workspace the runtime gives the issue's process
// (LEGION_WORKSPACE).
const issueWorkingCopyArg = `"$LEGION_WORKSPACE"`

// WorkingCopyArg is the working copy a jj command of a remedy the daemon tells the worker of
// issue's task on branch names after -R, as one shell word: for a task on a branch of its own,
// the directory the working copy line of that task's text names (taskWorkingCopy, under
// Config.WorkspaceDir), since LEGION_WORKSPACE is the issue's working copy, the one the task on the
// issue's own branch works in, rendered as the daemon renders an argument (shellprefix.Word), so
// the shell reads its bytes as they are; and "$LEGION_WORKSPACE" for the issue's own branch
// (claim.IssueBranch), for a run with no plan rows (""), for a task whose line names no directory
// (no WorkspaceDir, or none it gives: no launch reaches such a record) and for a branch of no task
// of the issue, which no plan gives. The api's refusal of a completion and the workflow's notice
// of a pull request at another head both read it, so each names the copy the task text names.
func (e *Engine) WorkingCopyArg(issue record.Issue, branch string) string {
	if branch == "" || branch == claim.IssueBranch(issue.Key) {
		return issueWorkingCopyArg
	}
	at, err := taskWorkingCopy(issue, "", branch, e.cfg.WorkspaceDir)
	if err != nil || at.where == "" {
		return issueWorkingCopyArg
	}
	return shellprefix.Word(at.where)
}

// workingCopyOf composes a directory and branch line for the task's phase.
func workingCopyOf(issue record.Issue, at phase.Phase, name string, dir WorkspaceDir) Standing {
	repo, err := issue.Repository()
	if err != nil {
		return Standing{workingCopy: workingCopyLineOf(name, ""), phase: at}
	}
	where := workingCopyWhere(name, repo, dir)
	return Standing{workingCopy: workingCopyLineOf(name, where), where: where, phase: at}
}

// workingCopyName takes the issue key or the name of one of its task working copies from branch.
func workingCopyName(key, branch string) (string, bool) {
	if branch == claim.IssueBranch(key) {
		return key, true
	}
	issue, name, ok := claim.BranchName(branch)
	if !ok || issue != key {
		return "", false
	}
	return name, true
}

// WorkspaceDir is the directory the runtime gives an issue working copy by repository and key
// (Config.WorkspaceDir), "" where it names none.
type WorkspaceDir func(key string, repo ghrepo.Repository) string

// workingCopyAt formats the working-copy line for an issue key or task name.
func workingCopyAt(name string, repo ghrepo.Repository, dir WorkspaceDir) string {
	return workingCopyLineOf(name, workingCopyWhere(name, repo, dir))
}

// workingCopyWhere is the directory dir gives the working copy name on repo, or "" without dir.
func workingCopyWhere(name string, repo ghrepo.Repository, dir WorkspaceDir) string {
	if dir == nil {
		return ""
	}
	return dir(name, repo)
}

// workingCopyLineOf formats the working copy line for name at directory where, or the branch alone
// when where is empty: the one writer of the line, for a composing (workingCopyOf, under
// WorkingCopy and taskWorkingCopy) and for a send (workingCopyAt).
func workingCopyLineOf(name, where string) string {
	return workingCopyLineOfRef(claim.IssueBranch(name), where)
}

func workingCopyLineOfRef(ref, where string) string {
	line := workingCopyBranch + ref
	if where == "" {
		return line + "."
	}
	return line + workingCopyDirectory + where + "."
}

// workingCopyOpening is how the working copy line of the working copy name begins, up to its
// branch, claim.IssueBranch(name): legion/<KEY> for an issue key, and a task's own branch,
// legion/<KEY>.<part> (claim.TaskBranch), for its <KEY>.<part>. It is the part workingCopyLineOf
// writes and workingCopyLine finds the same way, whatever the directory.
func workingCopyOpening(name string) string {
	return workingCopyBranch + claim.IssueBranch(name)
}

// workingCopyBranch is how every working copy line begins, up to its branch (workingCopyOpening,
// keptWorkingCopy).
const workingCopyBranch = workingCopyLabel + ": branch "

// workingCopyDirectory is what stands between the branch and the directory in a working copy line
// that names one (workingCopyLineOf, workingCopyLine).
const workingCopyDirectory = ", directory "

// workingCopyEnd is what ends the working copy line of a task this release composes: taskOpening
// writes it after the line, and workingCopyLine reads the line up to the first one. The line can
// hold no other: an issue key (claim.IsIssueKey) and a repository's owner and name (ghrepo.Parse)
// hold none, and the directory, the line's one free text, stands under the state directory under
// tmux, whose load refuses a state_dir that holds a line break (config's resolve), and under the
// fixed sandbox.TreeRoot under Kubernetes. So the line's end is found without reading the
// directory or the title after it.
const workingCopyEnd = "\n"

// WorkingCopyAtSend is task, a worker's task as this package composed it (task, resumeText) and
// as it is kept until its send, with the working copy line rewritten from the repository of the
// process the task goes to (the daemon's workingCopy). It preserves the task's named
// working copy and rewrites only its line. A task without that line is returned unchanged.
func (e *Engine) WorkingCopyAtSend(task, key string, repo ghrepo.Repository) string {
	name := keptWorkingCopy(task, key)
	line := workingCopyAt(name, repo, e.cfg.WorkspaceDir)
	start, end, ok := workingCopyLine(task, name, line)
	if !ok || task[start:end] == line {
		return task
	}
	return task[:start] + line + task[end:]
}

// WorkingCopyAtSendForBranch takes the import's directory name from branch, not from the
// Working copy line. That line names the imported pull request's head.
func (e *Engine) WorkingCopyAtSendForBranch(task, key string, repo ghrepo.Repository, branch string) string {
	line, rest, ok := strings.Cut(task, workingCopyEnd)
	if !ok || branch == "" || !strings.HasPrefix(rest, "`legion working-copy --branch "+branch+" --ref ") {
		return e.WorkingCopyAtSend(task, key, repo)
	}
	name, named := workingCopyName(key, branch)
	head, namesHead := strings.CutPrefix(line, workingCopyBranch)
	if !named || !namesHead {
		return task
	}
	ref, _, hasDirectory := strings.Cut(head, workingCopyDirectory)
	if !hasDirectory {
		ref = strings.TrimSuffix(ref, ".")
	}
	sent := workingCopyLineOfRef(ref, workingCopyWhere(name, repo, e.cfg.WorkspaceDir))
	if sent == line {
		return task
	}
	return sent + workingCopyEnd + rest
}

// keptWorkingCopy is the name of the working copy (workingCopyName) whose line task, a task kept
// until its send, opens with: <KEY>.<part> where this release composed that line for a task of the
// issue key on a branch of its own (taskWorkingCopy), so a send writes that task's line again; key
// for every other task: one whose line names the issue's own branch, one an earlier release
// composed, which opened with its continue line and named the issue's branch, since no task had a
// branch of its own then, and one that opens with no line. The line is the task's first line
// (workingCopyEnd), and its branch stands right after workingCopyBranch, up to `, directory ` or,
// where it names no directory, up to the line's full stop.
func keptWorkingCopy(task, key string) string {
	line, _, ok := strings.Cut(task, workingCopyEnd)
	if !ok {
		return key
	}
	branch, ok := strings.CutPrefix(line, workingCopyBranch)
	if !ok {
		return key
	}
	if named, _, ok := strings.Cut(branch, workingCopyDirectory); ok {
		branch = named
	} else {
		branch = strings.TrimSuffix(branch, ".")
	}
	if name, ok := workingCopyName(key, branch); ok {
		return name
	}
	return key
}

// workingCopyLine returns the byte range of the working copy line of the working copy key in task
// (workingCopyName: an issue key, or <KEY>.<part> for a task this release composed on a branch of
// its own, keptWorkingCopy), including its full stop, for a send that writes line, the line of the
// process the task goes to, in its place (WorkingCopyAtSend).
//
// This release's task and resumeText open every task with that line and end it with
// workingCopyEnd (taskOpening), so the line runs from byte 0 up to the task's first
// workingCopyEnd, which the line cannot hold. No words a person wrote stand before it, so no title
// can move it or be read in its place, and neither a title nor a directory decides where it ends.
// The opening of
// the line (workingCopyOpening) must be followed by the full stop of a line that names the branch
// alone, or by `, directory `, so the line of a longer key that begins with key, such as
// LEGION-2080's for LEGION-208, is not read as key's. A task that opens with the line but holds no
// line break has no line here, and a send leaves it as it was kept.
//
// A task an earlier release composed is read too (earlierLine), since such a task is kept across
// the upgrade and its send still writes its line. The two shapes cannot be confused: one opens with
// `Working copy:`, the other with `Continue `, and no title stands at byte 0 of either. A task that
// opens with neither stays as it was composed, as one a release before the line existed holds none.
func workingCopyLine(task, key, line string) (start, end int, ok bool) {
	opening := workingCopyOpening(key)
	if !strings.HasPrefix(task, opening) {
		return earlierLine(task, key, opening, line)
	}
	end = strings.Index(task, workingCopyEnd)
	if end < 0 {
		return 0, 0, false
	}
	if rest := task[len(opening):end]; rest != "." && !strings.HasPrefix(rest, workingCopyDirectory) {
		return 0, 0, false
	}
	return 0, end, true
}

// earlierLine is workingCopyLine for a task an earlier release composed, which opened with the
// continue line and held the working copy line of the issue key after it, with a space after the
// line rather than a line break. The line starts where earlierWorkingCopy finds it, and nothing
// but its words marks where it ends, so it ends at the full stop right after the branch, or, where
// it names a directory, at the first full stop after `, directory ` that is followed by a space, a
// line end or the end of the task.
//
// A directory that holds a full stop followed by a space breaks that rule: the line would end
// inside the directory, and a send would write the new line in front of the rest of the kept
// directory. So a task has no line here when the directory of line, the line the send would
// write, holds a full stop followed by a space, and a send leaves it as it was kept. A kept line
// whose own directory holds the two bytes, sent where the directory of line does not, is still cut
// where they first stand: in this shape nothing marks where such a line ends but its directory.
func earlierLine(task, key, opening, line string) (start, end int, ok bool) {
	start, ok = earlierWorkingCopy(task, key, opening)
	if !ok {
		return 0, 0, false
	}
	if strings.Contains(line[len(opening):], ". ") {
		return 0, 0, false
	}
	rest := start + len(opening)
	if strings.HasPrefix(task[rest:], ".") {
		return start, rest + 1, true
	}
	if !strings.HasPrefix(task[rest:], workingCopyDirectory) {
		return 0, 0, false
	}
	for at := rest + len(workingCopyDirectory); at < len(task); at++ {
		if task[at] == '.' && endsEarlierLine(task, at+1) {
			return start, at + 1, true
		}
	}
	return 0, 0, false
}

// endsEarlierLine reports whether a working copy line of an earlier release's task (earlierLine)
// can end right before byte at of task: at the end of the task, or before a space or a line end.
func endsEarlierLine(task string, at int) bool {
	return at == len(task) || task[at] == ' ' || task[at] == '\n'
}

// earlierWorkingCopy is where the working copy line of the issue key, which opens with opening
// (workingCopyOpening), starts in a task composed before this release, which opened with the
// continue line and held the line right after it, after a space: such tasks
// (record.PhaseRow.EntryTask, a claim's pending delivery, an outbox start row) are kept across the
// upgrade, and earlierLine reads where the line ends. It reads from the first place the continue
// line's ending (continueEnding) stands, which is where the title ends unless the title holds
// those words too: a title that does can still hide the line, in such a task only. A task that
// does not open with the continue line, or holds no line of key's branch right after the first
// such ending's phase, has none here.
func earlierWorkingCopy(task, key, opening string) (int, bool) {
	if !strings.HasPrefix(task, continueOpening) {
		return 0, false
	}
	ending := continueEnding(key)
	phaseAt := strings.Index(task, ending)
	if phaseAt < 0 {
		return 0, false
	}
	phaseAt += len(ending)
	stop := strings.IndexByte(task[phaseAt:], '.')
	if stop < 0 {
		return 0, false
	}
	start := phaseAt + stop + 1
	if !strings.HasPrefix(task[start:], " ") || !strings.HasPrefix(task[start+1:], opening) {
		return 0, false
	}
	return start + 1, true
}

// ownersOpening is how the owner's part of a step's task begins (ownersText).
const ownersOpening = " " + taskTextLabel + ": the text of the task's block, which the owner of the issue wrote in its plan"

// ownersText is the owners part of a step's standing (Standing), the text of its task's block as
// a task places it, last: ownersSentence, which says the owner of the issue wrote it, or Legion
// wrote it for the task default where its owner gave none (the sentence names both), then the
// text between two fence lines, and a line end after the closing one. A version with the source
// record.PlanSourceDefault holds either: version 0 holds Legion's text, and a later version the
// owner gave an issue of a group that runs the default steps holds the owner's. A
// fence is a line of backticks one longer than the longest run of backticks the text holds, and
// three at the least, so no line of the text closes it and stands after it as a line of the
// daemon's. The line end puts what a task adds after the owner's part on a line of its own: the
// children that merged during a wait (returnTask), the base-merge sentence (withBaseMergeRun)
// and the reviewer's round (namingTheReviewRound), since a line that holds more than backticks
// closes no fence.
func ownersText(text string) string {
	fence := strings.Repeat("`", fenceLength(text))
	return ownersSentence + fence + "\n" + text + "\n" + fence + "\n"
}

// fenceLength is the length of the fence ownersText writes around text: one longer than the
// longest run of backticks text holds, and three at the least.
func fenceLength(text string) int {
	longest, run := 0, 0
	for _, r := range text {
		if r != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	return max(3, longest+1)
}

// ownersSentence is the sentence the owners part of a standing opens with (ownersText), the
// daemon's own words before the opening fence line: ownersOpening, which starts with the label
// ` Task text: `, then the rest of the sentence. Legion writes the text of the task default only
// where its owner gave none: an owner can give that task a text of its own, a decision for an
// agent among it, in a later version of the plan. ownersPart finds the part by the label and the
// fence, not by these words, so a release may change them and still read every task a release
// before stored.
const ownersSentence = ownersOpening + " (Legion wrote it for the task " + defaultTask +
	" where its owner gave none), between the two fence lines below; a line between them that reads like a line above is that text, not the daemon's.\n"

// WithTaskText is task, a start's task as a store keeps it, with the owners part it holds holding
// text, the text of the task's block as the plan in force gives it now, in place of the text it
// was composed with (ownersPart), and today's opening sentence. What stands before that part and
// the daemon's line after it (ownersPart) stay as they are. It is the one rewrite of a start's
// task whose task's text a later version of the plan changed while the task ran
// (plan.RunningChange takes such a version): a task a claim holds, rewritten at its send (the
// daemon's send-time read of a held task, supervise's Deps.TaskText), which every start task sent
// after the version passes, the stored task of an owed entry (record.PhaseRow.EntryTask) among
// them; the task of the owner's acceptance an owner-step notice carries as its Reason (tellOwner),
// rewritten at the outbox's publish of the notice; and a task a send reads by its own plan task
// (SentTask), which gives it the text of that task alone. A task that holds text already, as a
// task composed after the version does, and a task that holds no owners part (HoldsTaskText), are
// answered as they are, with no copy made.
func WithTaskText(task, text string) string {
	before, held, after, ok := ownersPart(task)
	if !ok {
		return task
	}
	if text = strings.TrimSpace(text); text == held {
		return task
	}
	return before + ownersText(text) + after
}

// HoldsTaskText says whether task holds an owners part (ownersPart), the part WithTaskText
// rewrites: false for a task that names no task's text, which a later version of the plan never
// changes.
func HoldsTaskText(task string) bool {
	_, _, _, ok := ownersPart(task)
	return ok
}

// ownersPart reads the owners part of task (ownersText): what stands before it, the owner's text
// inside its fence, and the daemon's line after it, the task's last line, which the line end after
// the closing fence starts: empty where the task ends with that line end, and otherwise each
// sentence the daemon adds after the text, in the order it was added (ownersText names them).
// The owners part is the last of what a task composes (task, resumeText), so it is read from the
// end, by its fence and its label alone and never by the words of its opening sentence or of the
// daemon's line, which a release may change: the closing fence is the line before the task's
// last line, a line of three backticks or more and nothing else; the opening fence is the last
// line before it that is that same fence; and the part starts at the last label ` Task text: ` of
// the line before the opening fence. The text between the fences must be one ownersText fences
// with that fence (fenceLength), so it holds no run of backticks as long as the fence and no line
// of it is that fence. A task that does not end so holds no owners part: the task of an issue
// with no plan rows, of the merge, of an architect, and every task an operator wrote, a fenced
// text of its own among them.
func ownersPart(task string) (before, text, after string, ok bool) {
	last := strings.LastIndexByte(task, '\n')
	if last < 0 {
		return "", "", "", false
	}
	closed := task[:last]
	end := strings.LastIndexByte(closed, '\n')
	if end < 0 {
		return "", "", "", false
	}
	fence := closed[end+1:]
	if len(fence) < 3 || strings.Trim(fence, "`") != "" {
		return "", "", "", false
	}
	open := strings.LastIndex(closed[:end+1], "\n"+fence+"\n")
	if start := open + len(fence) + 2; open < 0 || start > end {
		return "", "", "", false
	}
	line := strings.LastIndexByte(closed[:open], '\n') + 1
	label := strings.LastIndex(closed[line:open], " "+taskTextLabel+": ")
	if label < 0 {
		return "", "", "", false
	}
	if text = closed[open+len(fence)+2 : end]; fenceLength(text) != len(fence) {
		return "", "", "", false
	}
	return closed[:line+label], text, task[last+1:], true
}

// standingPart composes the worker's task, its working copy and the inputs it reads.
// A supplied pull request is reused rather than read again.
func (e *Engine) standingPart(ctx context.Context, tx pgx.Tx, s TaskScope, rows []record.PhaseRow, pull taskPull) (Standing, error) {
	issue, w := s.issue, s.walk
	if place, _ := w.placeIn(w.workPhase(issue)); w.Stored && place.Kind == record.PlaceStep && rows == nil {
		var err error
		if rows, err = e.store.Phases(ctx, tx, issue.Key); err != nil {
			return Standing{}, err
		}
	}
	told, err := planToldOf(issue, s.plan, w.Task)
	if err != nil {
		return Standing{}, err
	}
	if pull, err = e.readTaskPull(ctx, tx, s, pull); err != nil {
		return Standing{}, err
	}
	pr := pull.row
	if pull.first && !w.PullRequestWork {
		pr = nil
	}
	at, err := standingText(issue, e.cfg.WorkspaceDir, w, rows, told, pr)
	if err != nil {
		return Standing{}, err
	}
	if err := e.renderPullRequests(ctx, tx, s, &at, pr); err != nil {
		return Standing{}, err
	}
	return at, nil
}

// A historical pull-request read can judge or resume its run, but cannot select a new run.
// First starts omit the own-pull-request line without implying a known absence.
type taskPull struct {
	row     *record.PullRequest
	read    bool
	decided bool
	// legacy keeps the selection rules of saved work composed before snapshots existed.
	legacy bool
	// first marks the pull request of a task's first start (firstStartPull): its standing names
	// none whatever its task has. Until its actual start resolves it (resolvedFirst), it decides
	// nothing and its snapshot is unknown; once resolved, it is decided like any other read.
	first bool

	attestationPulls []record.AttestationPull
}

func readPull(row *record.PullRequest) taskPull { return taskPull{row: row, read: true} }

// decidedPull is one decision shared by a start's text, commit and recorded pull request.
func decidedPull(row *record.PullRequest) taskPull {
	return taskPull{row: row, read: true, decided: true}
}

func startPullFrom(s TaskScope, row *record.PullRequest) taskPull {
	if s.run != (record.StepRef{}) {
		return decidedPull(row)
	}
	return taskPull{}
}

// A restart must select the task's current pull request, not inherit an ended run's selection.
func (e *Engine) startPull(ctx context.Context, tx pgx.Tx, s TaskScope, pull taskPull) (taskPull, error) {
	if pull.decided || pull.first || pull.legacy {
		return pull, nil
	}
	pr, err := e.store.PullRequestRowOfTask(ctx, tx, s.taskID)
	if err != nil {
		return taskPull{}, err
	}
	return decidedPull(pr), nil
}

// snapshot is the identity beside text composed from this read, including a known absence.
// Legacy text keeps an unknown snapshot even when its start has read a pull request. A task's
// first start stays unknown until its actual start resolves it (resolvedFirst), while
// WaitedStart.StartFirst keeps that first-start rule distinct from legacy work through a join or
// agent wait. Once resolved, it saves that row, or a known absence, beside its given task.
func (pull taskPull) snapshot() record.PullRequestSnapshot {
	if !pull.read || pull.legacy || pull.first && !pull.decided {
		return record.PullRequestSnapshot{}
	}
	saved := record.PullRequestSnapshot{Known: true}
	if pull.row != nil {
		saved.Repo, saved.Number = pull.row.Repo, pull.row.Number
	}
	return saved
}

// savedPull uses a kept selection without ranking the branch again. Unknown work uses the
// preceding release's task-row lookup and leaves its run identity to the store.
func (e *Engine) savedPull(ctx context.Context, tx pgx.Tx, s TaskScope, saved record.PullRequestSnapshot) (taskPull, error) {
	if !saved.Known {
		pr, err := e.store.PullRequestRowOfTask(ctx, tx, s.taskID)
		return taskPull{row: pr, read: true, legacy: true}, err
	}
	if saved.Number == 0 {
		return decidedPull(nil), nil
	}
	pr, err := e.store.PullRequestRowByNumber(ctx, tx, saved.Repo, saved.Number)
	if err != nil {
		return taskPull{}, err
	}
	if pr == nil {
		// A missing row has no head, but the saved identity still belongs to this start.
		pr = &record.PullRequest{Repo: saved.Repo, Number: saved.Number}
	}
	return decidedPull(pr), nil
}

// firstStartPull is the pull request a task's first start hands on (startReady): none named and
// none decided until its actual start (taskPull.first, resolvedFirst).
var firstStartPull = taskPull{read: true, first: true}

// resolvedFirst decides an unresolved first start's pull request by the first-start rule, the row
// of s's task (PullRequestRowOfTask), at the actual start, before its task is composed, so the
// given task's snapshot, the start commit and the run use that one row, or a known absence.
// The text still names none (taskPull.first). Any other pull is returned as it is.
func (e *Engine) resolvedFirst(ctx context.Context, tx pgx.Tx, s TaskScope, pull taskPull) (taskPull, error) {
	if !pull.first || pull.decided {
		return pull, nil
	}
	pr, err := e.store.PullRequestRowOfTask(ctx, tx, s.taskID)
	if err != nil {
		return taskPull{}, err
	}
	resolved := decidedPull(pr)
	resolved.first = !s.walk.PullRequestWork
	return resolved, nil
}

// readTaskPull is pull where its caller read it (taskPull.read), else the row of the pull request
// of s's task read once (scopePullRequestRow), handed on as read (readPull) so that no later part
// of the same start reads it again (startWith, standingPart, startStep).
func (e *Engine) readTaskPull(ctx context.Context, tx pgx.Tx, s TaskScope, pull taskPull) (taskPull, error) {
	if pull.read {
		return pull, nil
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return taskPull{}, err
	}
	return readPull(pr), nil
}

// planTold is what a step's task is told from its issue's plan beside the walk of its task
// (standingPart reads it): base, the base of the task's pull request where the plan gives one
// other than the issue's default branch (record.StoredPlan.BaseOf), and "" where it gives that
// branch; join, the task's join branch (record.PlanTask.JoinBranchOf), the branch the join of its
// needs is made on, and "" for a task with fewer than two needs; conflicts, each need whose join
// GitHub refused as a conflict (record.PlanTask.JoinConflicts), with its branch, in the order the
// row holds them; and unmerged, whether GitHub refused as a conflict the merge of the task's join
// branch into its branch (record.PlanTask.JoinUnmerged), false for a task with no join branch.
type planTold struct {
	base      string
	join      string
	conflicts []joinConflict
	unmerged  bool
}

// joinConflict is a need of a task whose join GitHub refused as a conflict, and the need's branch.
type joinConflict struct {
	task, branch string
}

// planToldOf is planTold of task of stored, the plan of issue's run, and nothing for no plan. A
// task or a need the plan does not hold is an error (record.StoredPlan.BaseOf).
func planToldOf(issue record.Issue, stored *record.StoredPlan, task string) (planTold, error) {
	if stored == nil {
		return planTold{}, nil
	}
	base, err := stored.BaseOf(issue, task)
	if err != nil {
		return planTold{}, err
	}
	of, _ := stored.TaskOf(task)
	var told planTold
	if base != issue.DefaultBranch {
		told.base = base
	}
	if len(of.Needs) > 1 {
		told.join = of.JoinBranchOf(issue.Key)
		told.unmerged = of.JoinUnmerged
	}
	for _, need := range of.JoinConflicts {
		row, _ := stored.TaskOf(need)
		told.conflicts = append(told.conflicts, joinConflict{task: need, branch: row.BranchOf(issue.Key)})
	}
	return told, nil
}

func (e *Engine) renderPullRequests(ctx context.Context, tx pgx.Tx, s TaskScope, at *Standing, own *record.PullRequest) error {
	var pulls scopedPulls
	if worksLinks(s) {
		var err error
		pulls, err = e.issuePullRequests(ctx, tx, s.issue, own)
		if err != nil {
			return err
		}
	}
	works := s.workPhase()
	at.pull, at.links = pullRequestPart(works, own, pulls), linkedPart(works, pulls)
	at.linkedPullRows = pulls.scoped
	return nil
}

func attestationPullsAt(s TaskScope, own *record.PullRequest, linked []record.PullRequest) []record.AttestationPull {
	pulls := []record.AttestationPull{}
	add := func(pr *record.PullRequest, head string) {
		repo := strings.ToLower(pr.Repo)
		pull := record.AttestationPull{Repo: repo, Number: pr.Number, Head: head}
		if !pull.Named() {
			return
		}
		if slices.ContainsFunc(pulls, func(held record.AttestationPull) bool {
			return held.Repo == repo && held.Number == pr.Number
		}) {
			return
		}
		if len(pulls) == 0 {
			pulls = make([]record.AttestationPull, 0, len(linked)+1)
		}
		pulls = append(pulls, pull)
	}
	if own != nil {
		task, _ := s.plan.TaskOf(s.walk.Task)
		ownHead := own.HeadSHA
		rerun := task.Place.Kind == record.PlaceMerge && len(task.Reruns) > 0 && task.Reruns[0] == int64(s.walk.Place.Position)
		if !rerun {
			// An ordinary start can precede the synchronize delivery for the head it reads.
			if task.JoinedHead != "" {
				ownHead = task.JoinedHead
			} else if task.PassedHead != "" {
				ownHead = task.PassedHead
			}
		}
		add(own, ownHead)
	}
	for i := range linked {
		if mergesInRound(linked[i], false) {
			add(&linked[i], linked[i].HeadSHA)
		}
	}
	return pulls
}

func attestationPullLine(pulls []record.AttestationPull) string {
	if pulls == nil {
		return ""
	}
	if len(pulls) == 0 {
		return " No pull request heads were recorded at launch."
	}
	var line strings.Builder
	line.WriteString(" Pull request heads at launch: ")
	for i, pr := range pulls {
		if i > 0 {
			line.WriteString("; ")
		}
		fmt.Fprintf(&line, "%s#%d at %s", pr.Repo, pr.Number, pr.Head)
	}
	line.WriteByte('.')
	return line.String()
}

// AcceptancePart is acceptancePart as the workflow core's notice carrier reads it: the core's move
// into the owner's acceptance tells the phase-finished notice that hands the architect its
// acceptance (INFRA-3570 S3), and its `Pull request:` line is the engine's words.
func (e *Engine) AcceptancePart(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) (string, error) {
	return e.acceptancePart(ctx, tx, issue, own)
}

// acceptancePart is the `Pull request:` line of the phase-finished notice that hands the architect
// its acceptance of issue (transition, dispatch://INFRA-5910 decision 21): each open pull request
// of the issue's set (pullRequestSet), each named as owner/name#number at its head, own first where
// it is open, and a pull request the issue links marked so; then each link that holds the issue's
// close with no row to name a head of (setHolds). "" where it names none.
func (e *Engine) acceptancePart(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) (string, error) {
	set, err := e.pullRequestSet(ctx, tx, issue.Key)
	if err != nil {
		return "", err
	}
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return "", err
	}
	at := func(pr record.PullRequest) string {
		named := prName(pr.Repo, pr.Number) + " at " + pr.HeadSHA
		if pr.Linked {
			named += " (" + linkedClause(!mergesInRound(pr, e.roundsOwn(own, pr))) + ")"
		}
		return named
	}
	var named []string
	if own != nil && own.State == record.PullRequestOpen {
		named = append(named, at(*own))
	}
	for _, pr := range set {
		if pr.State == record.PullRequestOpen && (own == nil || !e.samePullRequest(pr, *own)) {
			named = append(named, at(pr))
		}
	}
	for _, held := range holds {
		if held.row == nil {
			named = append(named, held.named())
		}
	}
	if len(named) == 0 {
		return "", nil
	}
	return fmt.Sprintf(" %s: %s.", pullRequestLabel, strings.Join(named, "; ")), nil
}

// copyBranch is the branch that names w's task's working copy: its own branch, or, for a task whose
// work is an existing pull request, the Legion branch of its own copy (record.PullRequestCopyBranch),
// since its own branch is the pull request's head.
func (w Walk) copyBranch(key string) string {
	if w.PullRequestWork {
		return record.PullRequestCopyBranch(key, w.Task)
	}
	return w.Branch
}

// standingText is standingPart's text for the worker of w's task, a task of issue's run, at the
// phase it works there (Walk.workPhase), from the directory dir gives each working copy, its
// phases rows, which only a step's text reads, told, what the issue's plan tells the task of its
// join and of its pull request's base (planTold), and pr, the task's own pull request, nil for
// none: the line that names it (Standing.own) and what a start is told of it (pullRequestNotes). A
// step of the type implementation whose task's own pull request is open is told to push onto it
// (pushesOntoOwnPullRequest) and no base to open one against (pullRequestBase).
// The pull requests the issue links are a read of the store, which standingPart adds
// (pullRequestText); here the line of the task's pull requests names its own alone (Standing.pull).
func standingText(issue record.Issue, dir WorkspaceDir, w Walk, rows []record.PhaseRow, told planTold, pr *record.PullRequest) (Standing, error) {
	works := w.workPhase(issue)
	at, err := walkWorkingCopy(issue, works, w, dir)
	if err != nil {
		return Standing{}, fmt.Errorf("the task of a start of %s in %s: task %s: %w", issue.Key, works, w.Task, err)
	}
	at.own = pullRequestPart(works, pr, scopedPulls{})
	if at.pullNotes, err = pullRequestNotes(issue, works, pr); err != nil {
		return Standing{}, err
	}
	at.pull = at.own
	if !w.Stored {
		return at, nil
	}
	place, ok := w.placeIn(works)
	if !ok {
		return Standing{}, fmt.Errorf("the task of a start of %s in %s: its task %s has no step, retro or merge in %s", issue.Key, works, w.Task, works)
	}
	lines := taskSentence(w)
	if w.PullRequestWork {
		lines += " Existing pull request work."
	}
	words := plan.Words(record.NamedSteps(w.Steps))
	switch place.Kind {
	case record.PlaceMerge:
		at.lines = lines + stepsLine(words, w.Steps, w.Merges, w.RetroBesideMerge)
		return at, nil
	case record.PlaceRetro:
		at.lines, at.owners = lines+stepsLine(words, w.Steps, w.Merges, w.RetroBesideMerge), ownersText(strings.TrimSpace(w.Text))
		return at, nil
	}
	lines += fmt.Sprintf(" Step %d of %d: %s.", place.Position, len(w.Steps), words[place.Position-1])
	lines += stepsLine(words, w.Steps, w.Merges, w.RetroBesideMerge)
	if place.Position == 1 {
		lines += startsFrom(w.Needs) + joinToRepair(issue.Key, w.Branch, at.where, w.Needs, told)
	}
	if step := w.Steps[place.Position-1]; step.Type == plan.TypeImplementation {
		lines += opensOwnPullRequest(step, w.Branch)
		if pr != nil && pr.Number != 0 && pr.State == record.PullRequestOpen {
			at.pullNotes += pushesOntoOwnPullRequest
		} else {
			lines += pullRequestBase(told.base)
		}
	}
	lines += reportsBefore(rows, w, words, place.Position)
	at.lines, at.owners, at.reports = lines, ownersText(strings.TrimSpace(w.Text)), priorReports{task: w.Task, place: place.Position}
	return at, nil
}

// joinToRepair is what the first step of a task is told where GitHub refused part of the join of its
// needs as a conflict (planTold), so that its agent repairs it before its own work, at where, the
// directory the runtime places the task's working copy at, named after `-R` as one shell word
// (shellprefix.Word; `jj` with no `-R` where none is known), each repair a merge commit that names
// what it joins, pushed with the commands that push it, and the agent's own work then starts on a
// new commit, so no push of that work rewrites the pushed repair.
//
// A task with several needs joins them on its join branch (planTold.join), whatever its base: the
// conflicts of its needs are repaired on that join branch and pushed there. Where the join branch
// is the base of the task's pull request (planTold.base), the pull request, against it, shows the
// task's own work alone, and the sentence says so; the task that merges and a task none of whose
// steps implements are based on the default branch and are told the repair alone. The task's own
// work then starts on its branch, whose head the join made at the join branch's unrepaired head,
// from the repaired join: a new commit on the heads of the task's branch and the join branch, which
// is the repaired join alone at a first start and the merge of the two where the branch holds work
// of its own. Where GitHub could not merge the join branch into the task's branch, for the task's
// own work there (planTold.unmerged), the agent merges the join branch, repaired first where its
// needs conflicted, into the task's branch, and the join branch takes none of it. A task with one
// need joins it on its own branch, in its working copy, as its first commit. Nothing for a join
// GitHub ended with no conflict.
func joinToRepair(key, branch, where string, needs []string, told planTold) string {
	if len(told.conflicts) == 0 && !told.unmerged {
		return ""
	}
	jj := "jj"
	if where != "" {
		jj = "jj -R " + shellprefix.Word(where)
	}
	resolve := fmt.Sprintf("repair each path that `%s resolve --list` lists", jj)
	push := func(to string) string {
		return fmt.Sprintf("then `%s bookmark set %s -r @` and `%s git push --bookmark %s`", jj, to, jj, to)
	}
	var joinRev, joinWord string
	if told.join != "" {
		joinRev = jjrevset.OneOrigin(told.join)
		joinWord = shellprefix.Literal(joinRev)
	}
	var lines string
	if len(told.conflicts) > 0 {
		tasks := make([]string, len(told.conflicts))
		heads := make([]string, len(told.conflicts))
		for i, conflict := range told.conflicts {
			tasks[i] = "task " + conflict.task
			heads[i] = jjrevset.OneOriginShell(conflict.branch)
		}
		named := strings.Join(tasks, ", ")
		joins := fmt.Sprintf("%s: join the work of %s", key, named)
		if told.join == "" {
			return fmt.Sprintf(" GitHub could not join the work of %s into this branch: their changes conflict."+
				" Before your own work, join it in your working copy: `%s git fetch`, then `%s new @- %s -m \"%s\"`, %s, %s."+
				" That join is the first commit of your step: start your own work after it with `%s new`.",
				named, jj, jj, strings.Join(heads, " "), joins, resolve, push(branch), jj)
		}
		base, alone := "", ""
		if told.base == told.join {
			base, alone = ", the base of this task's pull request", ", so the pull request shows this task's own work alone"
		}
		lines = fmt.Sprintf(" GitHub could not join the work of %s into the join branch %s%s: their changes conflict."+
			" Before your own work, repair that join on %s%s:"+
			" `%s git fetch`, `%s bookmark track %s@origin`, then `%s new %s %s -m \"%s\"`, %s, %s.",
			named, told.join, base, told.join, alone, jj, jj, told.join, jj, joinWord, strings.Join(heads, " "), joins, resolve, push(told.join))
		if !told.unmerged {
			heads := "heads(" + jjrevset.OneOrigin(branch) + " | " + joinRev + ")"
			return lines + fmt.Sprintf(" Then start your own work on the branch %s from the repaired join: `%s new %s`,"+
				" and %s there; your first commit on %s is from that join.", branch, jj, shellprefix.Literal(heads), resolve, branch)
		}
		lines += " Then merge the repaired join into this branch, which GitHub could not do: its changes conflict with this task's own work:"
	} else {
		lines = fmt.Sprintf(" GitHub could not merge the join branch %s into this branch: its changes conflict with this task's own work."+
			" Before your own work, merge it here: `%s git fetch`, then", told.join, jj)
	}
	return lines + fmt.Sprintf(" `%s new %s %s -m \"%s: join the work of tasks %s\"`, %s, %s."+
		" That merge is the first commit of your step, and the join branch takes none of it: start your own work after it with `%s new`.",
		jj, jjrevset.OneOriginShell(branch), joinWord, key, strings.Join(needs, ", "), resolve, push(branch), jj)
}

// pullRequestBase is what a step of the type implementation is told of the base of its task's
// pull request, base, where the plan gives one other than the issue's default branch
// (planTold.base) and that pull request is not open: the branch to open it against, and the command
// that does, so the review of the task reads its own work alone. Nothing where base is "", the
// issue's default branch.
func pullRequestBase(base string) string {
	if base == "" {
		return ""
	}
	return fmt.Sprintf(" Open the pull request of this task against %s: gh pr create --base %s.", base, base)
}

// opensOwnPullRequest is what a step of the type implementation that a role of the plan runs is told of
// its task's pull request: its pass moves the task on only once that pull request, open from
// branch, stands at the commit the pass reports, so the first step of the type opens it, whatever
// its role. The built-in implementer's role prompt tells it so, and nothing else tells a role the
// plan defines. A later step, whose task's pull request is open, is also told to push onto it
// (pushesOntoOwnPullRequest).
func opensOwnPullRequest(step record.PlanStep, branch string) string {
	if claim.Role(step.Role) == claim.RoleImplementer {
		return ""
	}
	return fmt.Sprintf(" Your pass moves this task on only once its own pull request, open from %s, stands at the commit you report: if none is open, open it, then pass.", branch)
}

// pushesOntoOwnPullRequest is what a step of the type implementation is told right after the line
// that names its task's own pull request where that pull request is open (Standing.pullNotes): an
// earlier step opened it, so this step pushes onto it and opens none.
const pushesOntoOwnPullRequest = " Push your work onto it and open no other pull request."

// pullRequestPart is what the worker of a task at phase at is told of its pull requests
// (Standing.pull), pr being its task's own and pulls the linked ones beside it
// (issuePullRequests): each pull request named as owner/name#number.
// After its own, or `none of its own` where it has none, come the open linked pull
// requests, with drafts marked outside the round, then holding links with no open row. In merging,
// each ready linked pull request also says whether an approval stands at its head (approvalStands).
// With no pulls it is the line of the task's own pull request alone (Standing.own), "" for none.
func pullRequestPart(at phase.Phase, pr *record.PullRequest, pulls scopedPulls) string {
	var named []string
	switch {
	case pr != nil && pr.Number != 0:
		named = append(named, prName(pr.Repo, pr.Number))
	case len(pulls.scoped) > 0 || len(pulls.holding) > 0:
		named = append(named, "none of its own")
	}
	named = append(named, linkedNames(at, pulls)...)
	if len(named) == 0 {
		return ""
	}
	return fmt.Sprintf(" %s: %s.", pullRequestLabel, strings.Join(named, "; "))
}

// linkedPullRequestsLabel is the label of the line of a start's task that names the pull requests
// the issue links beside the task's own (linkedPart).
const linkedPullRequestsLabel = "Linked pull requests"

// linkedPart is what a start of a step at phase at tells of pulls, the pull requests its issue
// links beside the task's own, which the start names before them (Standing.own, Standing.links,
// taskReported): each of them (linkedNames) after `Linked pull requests:`, "" for none.
func linkedPart(at phase.Phase, pulls scopedPulls) string {
	named := linkedNames(at, pulls)
	if len(named) == 0 {
		return ""
	}
	return fmt.Sprintf(" %s: %s.", linkedPullRequestsLabel, strings.Join(named, "; "))
}

// linkedNames keeps drafts visible, but does not tell the merger to merge them.
func linkedNames(at phase.Phase, pulls scopedPulls) []string {
	var named []string
	for _, linked := range pulls.scoped {
		outside := !mergesInRound(linked, false)
		clause := linkedClause(outside)
		if at == phase.Merging {
			switch {
			case outside:
				clause += ", so do not merge it"
			case approvalStands(linked):
				clause += "; an approval stands at its head, so merge it too"
			default:
				clause += "; no approval stands at its head, so do not merge it"
			}
		}
		named = append(named, fmt.Sprintf("%s (%s)", prName(linked.Repo, linked.Number), clause))
	}
	for _, held := range pulls.holding {
		named = append(named, held.named())
	}
	return named
}

func linkedClause(outside bool) string {
	if outside {
		return "linked on the issue; a draft on GitHub, which does not merge in this round"
	}
	return "linked on the issue"
}

// A repository can still show an approval that never passed a Legion review.
func approvalStands(pr record.PullRequest) bool {
	d := pr.ReviewDecision
	return d != nil && d.State == "approved" && d.Entry > 0 && d.Review == 0 && !d.Person &&
		classify.ApprovalStands(pr, d.Head)
}

// stepsLine is ` Steps: 1 <role>, 2 <role>, ….`: each step of a task by its place, words, the steps
// as its plan writes them (plan.Words), in the order they run, each at its place from 1
// (Walk.Steps). The steps that run together, steps' joins (record.PlanStep.Together), are written
// with ` + ` between them in place of the comma, each still at its own place: `3 tester + 4
// reviewer`. Where merges, the task is the one that merges (Walk.Merges), whose line ends with
// Legion's retro and merge after its last step, and so does this line:
// ` Steps: 1 <role>, 2 <role>, … then Legion's retro and merge.` A run of the retro beside the
// merge (besideMerge) ends it ` then Legion's merge, with Legion's retro beside it.`: the last
// step's pass starts both, and the merge waits for no retro. Any other task is done when its last
// step passes, and its line ends there.
func stepsLine(words []string, steps []record.PlanStep, merges, besideMerge bool) string {
	var named strings.Builder
	for i, word := range words {
		switch {
		case i == 0:
		case i < len(steps) && steps[i].Together:
			named.WriteString(" + ")
		default:
			named.WriteString(", ")
		}
		fmt.Fprintf(&named, "%d %s", i+1, word)
	}
	if !merges {
		return fmt.Sprintf(" %s: %s.", stepsLabel, named.String())
	}
	after := "Legion's retro and merge"
	if besideMerge {
		after = "Legion's merge, with Legion's retro beside it"
	}
	return fmt.Sprintf(" %s: %s then %s.", stepsLabel, named.String(), after)
}

// startsFrom tells the first step which needed tasks supply its working copy's starting work
// (Walk.Needs), without claiming those tasks are already attested. Several needs are named in the
// order the task's block gives them, as joined work; one need supplies its work alone. A task
// that needs none gets no sentence. It stands before what the step is told of a join GitHub could
// not make (joinToRepair).
func startsFrom(needs []string) string {
	switch len(needs) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf(" This task starts from the work of task %s.", needs[0])
	}
	return fmt.Sprintf(" This task starts from the joined work of tasks %s.", strings.Join(needs, ", "))
}

// reportsBefore is one report line for each step of w's task before the step at place. A step of
// Legion's own roles that runs as a phase ending with a handoff record (phase.Handoff) is
// ` Step <j> (<step>) reported: <word> version <v>.`, the record its completion named, which
// `dispatch handoff-read --phase <word> --version <v>` reads. A step of a role the issue's plan
// defines runs as step and writes no record, so its line is its verdict and summary
// (deploymentStepReport). Each step is named as its plan writes it, its word of words (plan.Words),
// and its role is the one that works its place (record.PlaceRole). Its report is that role's row of
// the task's step at its place (record.StepRowOf, which reads a role's row of no step, written
// before the plan's rows, as the step's until the step's own row stands), so a later start reads
// that step's report and not another step's or another task's newer report of the same role; each
// step before a running one completed in the run that led to it, and a step that runs again after a
// return writes its new report on its row before the step after it starts. A step with no report
// yet has no line, and neither has the owner's acceptance, the architect's, which writes no report.
// The standing that holds these lines records the step they are written for (Standing.reports), so
// a start's own report leaves out what they already name (deploymentReportInStanding).
func reportsBefore(rows []record.PhaseRow, w Walk, words []string, place int) string {
	var text strings.Builder
	for j := 1; j < place; j++ {
		step := w.Steps[j-1]
		role := record.PlaceRole(record.PlaceStep, step)
		if role == "" || role == claim.RoleArchitect {
			continue
		}
		row, _ := record.StepRowOf(rows, role, w.Task, j)
		if claim.IsPlanRoleName(role) {
			if row.Verdict != "" {
				text.WriteString(deploymentStepReport(j, words[j-1], row.Verdict, row.Summary))
			}
		} else if _, _, writes := phase.Handoff(plan.RunsAs(step.Role)); writes && row.HandoffRecord != "" {
			fmt.Fprintf(&text, " Step %d (%s) %s: %s version %d.", j, words[j-1], reportedLabel, handoffWord(role), row.HandoffVersion)
		}
	}
	return text.String()
}

// priorReports is the step a standing names the earlier reports of (reportsBefore): the task and
// the place of a step of a walk with plan rows. The zero priorReports names none, as the standing
// of a walk with no plan rows, of a retro and of a merge does.
type priorReports struct {
	task  string
	place int
}

// priorReportsOf is the priorReports of the standing a start of w's task composes where w stands
// (standingText, Standing.reports), for a caller that writes the start's report before that
// standing: a move's start, which a step that waits for its agent keeps for the start after the
// wait.
func priorReportsOf(w Walk) priorReports {
	if !w.Stored {
		return priorReports{}
	}
	place, ok := w.placeIn(w.placePhase())
	if !ok || place.Kind != record.PlaceStep {
		return priorReports{}
	}
	return priorReports{task: w.Task, place: place.Position}
}
