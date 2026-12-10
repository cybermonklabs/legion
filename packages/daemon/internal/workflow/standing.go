package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Standing is the part of a start's task that names where the started worker's work stands, as
// standingPart writes it, in three parts a task places apart. Its working copy line is the daemon's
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
// line, which a resume names (resumeText); links is the second half of that line alone, the links,
// which a start names after the pull request its report names (startReport, taskReported). It has
// a type of its own, so a caller of task passes the one writer's part and no other string in its
// place. A package outside this one gets a value of it from WorkingCopy alone. verdicts are the
// places, from 1, of the earlier steps whose report its lines name by a verdict (reportsBefore):
// the report handed to a task is named once, so a task names no verdict of a step its lines
// already name (task, handedOnce).
type Standing struct {
	workingCopy, lines, pull, links, owners string
	phase                                   phase.Phase
	owner                                   bool
	verdicts                                []int
}

// String is the standing as one text, its working copy line, its lines, its pull requests, then
// its owners part: a task places them apart (task, resumeText), so this is for a reader that holds
// a standing alone, such as a test of WorkingCopy.
func (s Standing) String() string { return s.workingCopy + s.lines + s.pull + s.owners }

// WorkingCopy is the standing of a start of an issue with no plan rows at the phase issue names,
// its working copy line alone: `Working copy: branch legion/<KEY>, directory <dir>.`, with the
// directory dir gives the issue's key on the repository its record holds for the worker of that
// phase (Config.WorkspaceDir, given the role that works it, record.Issue.RunWorkerAt: the
// reviewer's own clone for the reviewer, the issue's workspace for every other role), and
// `Working copy: branch legion/<KEY>.` where dir is nil or gives none, or the record holds no
// repository or one that does not parse: no launch of such a record reaches the runtime (the
// daemon's workerSpawnSpec refuses it), so it has no directory to name. The branch is the issue's
// (claim.IssueBranch), which its workspace's bookmark names. The task that holds the issue's own
// branch is told this line too, and a task on a branch of its own the line of its own working copy
// (taskWorkingCopy).
//
// The line a task is composed with is the record's at the composing, and the task is kept as
// composed (record.PhaseRow.EntryTask, the claim's pending delivery) and sent later. So every send
// writes the line again for the process the task goes to (Engine.WorkingCopyAtSend), from the
// repository that process was launched on (supervise's Claim.WorkingRepository) and its role, and
// the two are the one writer's words: a correction of the issue's repository
// (record.Store.CorrectIssueRepository) moves the record at once and the process only at its next
// launch, so the role is told the workspace it is in, and its next launch moves the directory.
func WorkingCopy(issue record.Issue, dir WorkspaceDir) Standing {
	return workingCopyOf(issue, issue.Phase, issue.Key, dir)
}

// taskWorkingCopy is the standing of a start of issue's task on branch (Walk.Branch), whose worker
// works at, its working copy line alone: WorkingCopy's for "" and for the issue's own branch, the
// line of today, and for the branch of a task of its own `Working copy: branch
// legion/<KEY>.<part>, directory <dir>.`, with the directory dir gives the name of that task's
// working copy, <KEY>.<part> (workingCopyName), on the repository the issue's record holds: the
// directory the runtime places that working copy at, beside the issue's in the same directory of
// workspaces (workspace.Location), for the reviewer too, since the reviewer's adoption of a task's
// branch takes that task's working copy in the issue's clone and nothing is built on the reviewer's
// own clone. A branch of another issue, or of no task, is refused, naming it: no task's row holds
// one, since record.Store.AssignTaskBranch gives each task a name of its own issue's.
func taskWorkingCopy(issue record.Issue, at phase.Phase, branch string, dir WorkspaceDir) (Standing, error) {
	if branch == "" {
		return workingCopyOf(issue, at, issue.Key, dir), nil
	}
	name, ok := workingCopyName(issue.Key, branch)
	if !ok {
		return Standing{}, fmt.Errorf("its branch %q is of no task of %s", branch, issue.Key)
	}
	return workingCopyOf(issue, at, name, dir), nil
}

// workingCopyOf is the standing of a worker that works at whose working copy line names issue's
// working copy name (workingCopyName) under the directory dir gives that worker (the role that
// works at, record.Issue.RunWorkerAt) on the repository issue's record holds, and the branch alone
// where the record holds no repository or one that does not parse (WorkingCopy).
func workingCopyOf(issue record.Issue, at phase.Phase, name string, dir WorkspaceDir) Standing {
	repo, err := issue.Repository()
	if err != nil {
		return Standing{workingCopy: workingCopyAt(name, ghrepo.Repository{}, "", nil), phase: at}
	}
	return Standing{workingCopy: workingCopyAt(name, repo, issue.RunWorkerAt(nil, "", at), dir), phase: at}
}

// workingCopyName is the name of the working copy of the issue key on branch, which the working
// copy line names (workingCopyAt) and the runtime places (Config.WorkspaceDir): key for the
// issue's own branch, and <KEY>.<part>, the branch without legion/, for the branch of a task of its
// own (claim.BranchName), so claim.IssueBranch of the name is the branch again. False for a branch
// of another issue or of no task of one. The issue's own branch is read as claim.IssueBranch
// writes it, whatever the key's form, as WorkingCopy names it: only a task's branch is parsed.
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

// WorkspaceDir is the directory the runtime starts role's process of the issue key in, when it
// works repo (Config.WorkspaceDir), "" where it names none.
type WorkspaceDir func(key string, repo ghrepo.Repository, role claim.Role) string

// workingCopyAt is the working copy line of the working copy name (workingCopyName: an issue key,
// or a task's <KEY>.<part>) under the directory dir gives role's process of that name on repo, and
// the branch alone where dir is nil or gives none: the one writer of the line, for a composing
// (WorkingCopy, taskWorkingCopy) and for a send (Engine.WorkingCopyAtSend).
func workingCopyAt(name string, repo ghrepo.Repository, role claim.Role, dir WorkspaceDir) string {
	where := ""
	if dir != nil {
		where = dir(name, repo, role)
	}
	if where == "" {
		return workingCopyOpening(name) + "."
	}
	return workingCopyOpening(name) + workingCopyDirectory + where + "."
}

// workingCopyOpening is how the working copy line of the working copy name begins, up to its
// branch, claim.IssueBranch(name): legion/<KEY> for an issue key, and a task's own branch,
// legion/<KEY>.<part> (claim.TaskBranch), for its <KEY>.<part>. It is the part workingCopyAt
// writes and workingCopyLine finds the same way, whatever the directory.
func workingCopyOpening(name string) string {
	return workingCopyBranch + claim.IssueBranch(name)
}

// workingCopyBranch is how every working copy line begins, up to its branch (workingCopyOpening,
// keptWorkingCopy).
const workingCopyBranch = workingCopyLabel + ": branch "

// workingCopyDirectory is what stands between the branch and the directory in a working copy line
// that names one (workingCopyAt, workingCopyLine).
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
// as it is kept until its send, with the working copy line of the issue key written again from
// repo, the repository the process the task goes to works (the daemon's workingCopy), the zero
// Repository for a launch that named none, and role, that process's role: the line of the working
// copy the kept line names (keptWorkingCopy), the issue's own or, for a task on a branch of its
// own, that task's, never the issue's in its place, under the directory this engine names
// (Config.WorkspaceDir) for that role's process of that working copy on that repository, the zero
// one included, in the place of the line the task holds (workingCopyLine). Every other byte of the
// task is sent as it was kept. It is the one place a kept task's line is found and replaced, and
// the daemon asks it at every send of a worker's task (supervise's Deps.WorkingCopy). A task in
// which workingCopyLine finds no line is answered as it is: a task a release before that line
// composed holds none, and so is a task whose line is already the one repo gives.
func (e *Engine) WorkingCopyAtSend(task, key string, repo ghrepo.Repository, role claim.Role) string {
	name := keptWorkingCopy(task, key)
	line := workingCopyAt(name, repo, role, e.cfg.WorkspaceDir)
	start, end, ok := workingCopyLine(task, name, line)
	if !ok || task[start:end] == line {
		return task
	}
	return task[:start] + line + task[end:]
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

// standingPart is where the work of a worker started on s's task stands (Standing): the working
// copy line its task opens with and the part of its task after the continue line. Every start names
// its working copy: the issue's (WorkingCopy), and for a step, the retro or the merge of a task on a
// branch of its own that task's (taskWorkingCopy, from Walk.Branch). An issue with no plan rows
// names nothing else, so it is told today's task with that one line, and the prompts read a task
// with no `Task:` line as such an issue's. An issue with plan rows names its one task: a step's
// worker is told ` Task: <id>. Step <i> of <n>: <role>.`, the task's steps (stepsLine) and the
// report of each step before its own (reportsBefore), and, last of its task, the text of the task's
// block inside a fence (ownersText). The retro and the merge run no step of the task, so their
// worker is told ` Task: <id>.` and the task's steps: the merger reads from them whether the task
// has a review step, and each reads the runs of the steps and their reports from Dispatch
// (`dispatch steps`), which keeps every run, the failed ones too. The retro is the last start of
// the task that acts on what its owner decided, such as a learning to record, so it is told the
// text of the task's block last, as a step is. The merge acts on GitHub's state and on Legion's
// rules, and is told no text.
//
// The phase the worker starts in is the phase of the place of s's task (Walk.workPhase), and s's
// walk is the walk of its task as the caller read it, after any move of its task (moveTask). A task
// with plan rows that stands at no place of its line is refused: no start of such a run names one,
// and a task that named none would read as an issue with no plan rows. rows is the issue's phases
// rows where the caller read them in this fact (a ready's, claimReady), nil for none: a step's
// reports are written from them, and the rows are read here only where none were passed.
func (e *Engine) standingPart(ctx context.Context, tx pgx.Tx, s TaskScope, rows []record.PhaseRow) (Standing, error) {
	issue, w := s.issue, s.walk
	if place, _ := w.placeIn(w.workPhase(issue)); w.Stored && place.Kind == record.PlaceStep && rows == nil {
		var err error
		if rows, err = e.store.Phases(ctx, tx, issue.Key); err != nil {
			return Standing{}, err
		}
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return Standing{}, err
	}
	pull, links, err := e.pullRequestText(ctx, tx, s, pr)
	if err != nil {
		return Standing{}, err
	}
	at, err := standingText(issue, e.cfg.WorkspaceDir, w, rows, pull)
	at.links = links
	return at, err
}

// pullRequestText is what a step of s's task is told of its pull requests (pullRequestPart): own,
// the task's own pull request (nil for none), and, for the task that works the issue's links
// (worksLinks), the linked pull requests beside it (issuePullRequests); and links, those linked
// pull requests alone (linkedPart).
func (e *Engine) pullRequestText(ctx context.Context, tx pgx.Tx, s TaskScope, own *record.PullRequest) (pull, links string, err error) {
	works := s.workPhase()
	if !worksLinks(s) {
		return pullRequestPart(works, own, scopedPulls{}), "", nil
	}
	pulls, err := e.issuePullRequests(ctx, tx, s.issue, own)
	if err != nil {
		return "", "", err
	}
	return pullRequestPart(works, own, pulls), linkedPart(works, pulls), nil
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
			named += " (linked on the issue)"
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

// standingText is standingPart's text for the worker of w's task, a task of issue's run, at the
// phase it works there (Walk.workPhase), from the directory dir gives each working copy, its
// phases rows, which only a step's text reads, and pull, what it is told of its pull requests
// (pullRequestPart), "" for none.
func standingText(issue record.Issue, dir WorkspaceDir, w Walk, rows []record.PhaseRow, pull string) (Standing, error) {
	works := w.workPhase(issue)
	at, err := taskWorkingCopy(issue, works, w.Branch, dir)
	if err != nil {
		return Standing{}, fmt.Errorf("the task of a start of %s in %s: task %s: %w", issue.Key, works, w.Task, err)
	}
	if !w.Stored {
		at.pull = pull
		return at, nil
	}
	place, ok := w.placeIn(works)
	if !ok {
		return Standing{}, fmt.Errorf("the task of a start of %s in %s: its task %s has no step, retro or merge in %s", issue.Key, works, w.Task, works)
	}
	lines := taskSentence(w)
	words := plan.Words(record.NamedSteps(w.Steps))
	switch place.Kind {
	case record.PlaceMerge:
		return Standing{workingCopy: at.workingCopy, lines: lines + stepsLine(words, w.RetroBesideMerge), pull: pull, phase: works}, nil
	case record.PlaceRetro:
		return Standing{workingCopy: at.workingCopy, lines: lines + stepsLine(words, w.RetroBesideMerge), pull: pull,
			owners: ownersText(strings.TrimSpace(w.Text)), phase: works, owner: record.OwnerWorksPlace(w.Steps, place)}, nil
	}
	lines += fmt.Sprintf(" Step %d of %d: %s.", place.Position, len(w.Steps), words[place.Position-1])
	reports, verdicts := reportsBefore(rows, w, words, place.Position)
	lines += stepsLine(words, w.RetroBesideMerge) + reports
	return Standing{workingCopy: at.workingCopy, lines: lines, pull: pull, owners: ownersText(strings.TrimSpace(w.Text)), phase: works, verdicts: verdicts}, nil
}

// pullRequestPart is what the worker of a task at phase at is told of its pull requests
// (Standing.pull), pr being its task's own and pulls the linked ones beside it
// (issuePullRequests): each pull request named as owner/name#number (dispatch://INFRA-5910
// decision 21). After its own, or `none of its own` where it has none, come each open linked pull
// request, `(linked on the issue)`, and then each holding link with no open row. In merging, each
// open linked pull request also says whether an approval stands at its head (approvalStands).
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
// the issue links beside the one its report names (linkedPart).
const linkedPullRequestsLabel = "Linked pull requests"

// linkedPart is what a start of a step at phase at tells of pulls, the pull requests its issue
// links beside the task's own, which the start's report names (startReport, Standing.links): each
// of them (linkedNames) after `Linked pull requests:`, "" for none.
func linkedPart(at phase.Phase, pulls scopedPulls) string {
	named := linkedNames(at, pulls)
	if len(named) == 0 {
		return ""
	}
	return fmt.Sprintf(" %s: %s.", linkedPullRequestsLabel, strings.Join(named, "; "))
}

// linkedNames is each of pulls as pullRequestPart names it for a task at phase at: each open
// linked pull request, `(linked on the issue)`, which in merging, the phase of the task's own place
// and never the issue's copy, also says whether an approval stands at its head (approvalStands),
// then each holding link with no open row.
func linkedNames(at phase.Phase, pulls scopedPulls) []string {
	var named []string
	for _, linked := range pulls.scoped {
		clause := "linked on the issue"
		if at == phase.Merging {
			clause += "; no approval stands at its head, so do not merge it"
			if approvalStands(linked) {
				clause = "linked on the issue; an approval stands at its head, so merge it too"
			}
		}
		named = append(named, fmt.Sprintf("%s (%s)", prName(linked.Repo, linked.Number), clause))
	}
	for _, held := range pulls.holding {
		named = append(named, held.named())
	}
	return named
}

// approvalStands says whether the decision pr holds of its own (record.PullRequest.ReviewDecision,
// dispatch://INFRA-5910 decision 7) approves the code at pr's head (classify.ApprovalStands): what
// the merger is told before it merges a linked pull request (pullRequestPart).
func approvalStands(pr record.PullRequest) bool {
	d := pr.ReviewDecision
	return d != nil && d.State == "approved" && classify.ApprovalStands(pr, d.Head)
}

// stepsLine is ` Steps: 1 <role>, 2 <role>, … then Legion's retro and merge.`: each step of a
// task by its place, words, the steps as its plan writes them (plan.Words), in the order they run,
// each at its place from 1 (Walk.Steps), then the retro and the merge Legion runs after them. A
// run of the retro beside the merge (besideMerge) ends it ` then Legion's merge, with Legion's
// retro beside it.`: the last step's pass starts both, and the merge waits for no retro.
func stepsLine(words []string, besideMerge bool) string {
	named := make([]string, len(words))
	for i, word := range words {
		named[i] = fmt.Sprintf("%d %s", i+1, word)
	}
	after := "Legion's retro and merge"
	if besideMerge {
		after = "Legion's merge, with Legion's retro beside it"
	}
	return fmt.Sprintf(" %s: %s then %s.", stepsLabel, strings.Join(named, ", "), after)
}

// reportsBefore is the report of each step of w's task before the step at place, in the order of
// the steps, and the places, from 1, of those it names by a verdict. A step whose row holds a
// handoff record is named by that record, ` Step <j> (<step>) reported: <word> version <v>.`,
// which `dispatch handoff-read --phase <word> --version <v>` reads. A step whose row holds a
// verdict and no record is named by that verdict and its summary (verdictReport): a step of a role
// the deployment or the plan defines, which writes no handoff record, and a step of the type review
// whose verdict ends it because no review on GitHub decides it — the owner's step through
// complete_step (recordOwnersReview), the fresh agent of acceptance and the reviewer of a task with
// no pull request. So a step that reads work in a task with no pull request reads the report of
// each step before it (R5 of dispatch://INFRA-4382/spec). Each step is named as its plan writes
// it, its word of words (plan.Words). The run of each step keeps a row of its own, the row of the
// role its step names at its task's step at its place (record.StepRowOf, which reads a role's row of
// no step, one that ran before the plan's rows, as its step's until the step's own row stands), and
// each step before a running one completed in the run that led to it: a step that runs again after
// a return writes its new report on its row before the step after it starts, and the start of a
// step clears the report its row held (clearHandoff), as the owner's pass of its step writes its
// own verdict and summary over the run's before it (recordOwnersReview). A step not yet reported
// has no line.
func reportsBefore(rows []record.PhaseRow, w Walk, words []string, place int) (string, []int) {
	var (
		text     strings.Builder
		verdicts []int
	)
	for j := 1; j < place && j <= len(w.Steps); j++ {
		role := claim.Role(w.Steps[j-1].Role)
		row, _ := record.StepRowOf(rows, role, w.Task, j)
		switch {
		case row.HandoffRecord != "":
			fmt.Fprintf(&text, " Step %d (%s) %s: %s version %d.", j, words[j-1], reportedLabel, handoffWord(role), row.HandoffVersion)
		case row.Verdict != "":
			text.WriteString(verdictReport(j, words[j-1], row.Verdict, row.Summary))
			verdicts = append(verdicts, j)
		}
	}
	return text.String(), verdicts
}

// verdictReport is how a task names the report of step place (from 1), step its word, by its
// verdict and summary: ` Step <place> (<step>) reported: <verdict>.`, with the summary after it as
// a sentence where it holds one. The reports before a step (reportsBefore) and the report handed to
// a step (startReport) both name a verdict so.
func verdictReport(place int, step, verdict, summary string) string {
	text := fmt.Sprintf(" Step %d (%s) %s: %s.", place, step, reportedLabel, verdict)
	if summary := strings.TrimSpace(summary); summary != "" {
		text += " " + sentence(summary)
	}
	return text
}

// handedOnce is handoff, the row of the step whose end starts the step at w's place, with its
// verdict left out where the reports before that step name it already (reportsBefore): a row of an
// earlier step of w's task that holds a verdict and no handoff record. So a step started by a
// verdict of the step before it is told that verdict once, by the line of the reports before it,
// while a return to an earlier step, the retro and the merge, whose lines name no report of a later
// step, are told it by the report handed to them (startReport).
func handedOnce(handoff record.PhaseRow, w Walk) record.PhaseRow {
	if w.Stored && w.Place.Kind == record.PlaceStep && handoff.HandoffRecord == "" && handoff.StepTask == w.Task &&
		handoff.StepPlace >= 1 && handoff.StepPlace < w.Place.Position {
		handoff.Verdict = ""
	}
	return handoff
}
