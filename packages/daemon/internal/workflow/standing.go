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
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// Standing is where a started worker's work stands, as standingPart reads it, in the two parts a
// task places apart. Its facts are the daemon's (texts.Standing): the working copy for every
// start, and for an issue with plan rows the task, the worker's step in it, the task's steps and
// the report of each earlier step, which a task states as its fields. Its text is a step worker's
// and the retro's: the text of the task's block, which the owner of the issue wrote in a version
// of the plan document, and which a task carries last, in a block of its own after its fields, by
// the architect claim that gave that version (texts.PhaseAssignmentRecord.TaskText), so no line of
// that text is read as the daemon's. It has a type of its own, so a caller of task passes the one
// reader's part and no other value in its place. A package outside this one gets a value of it
// from WorkingCopy or StandingOf alone.
type Standing struct {
	facts            texts.Standing
	text             *texts.Words
	pullRequest      string
	pullRequestState string
}

// Facts is the daemon's part of the standing, the fields a task states: for a reader that holds a
// standing alone, such as a test of WorkingCopy.
func (s Standing) Facts() texts.Standing { return s.facts }

// WorkingCopy is the standing of a start of an issue with no plan rows, its working copy alone:
// the issue's branch (claim.IssueBranch), which its workspace's bookmark names, and the directory
// dir gives the issue's key on the repository its record holds, shared by every role. Where the
// record holds no valid repository or dir gives none, the standing names only the branch.
// A task on a branch of its own names that task's working copy (taskWorkingCopy).
// The working copy a task is composed with is the record's at the composing, and the task is kept
// as composed (record.PhaseRow.EntryTask, the claim's pending delivery) and sent later. So every
// send writes the working copy again for the process the task goes to (Engine.WorkingCopyAtSend),
// from the repository that process was launched on (supervise's Claim.WorkingRepository),
// by the same writer (workingCopyAt): a correction of the issue's repository
// (record.Store.CorrectIssueRepository) moves the record at once and the process only at its next
// launch, so the recipient is told the workspace it is in, and its next launch moves the directory.
func WorkingCopy(issue record.Issue, dir WorkspaceDir) Standing {
	return workingCopyOf(issue, issue.Key, dir)
}

// taskWorkingCopy is the standing of a start of issue's task on branch (Walk.Branch), its working
// copy alone: WorkingCopy's for "" and for the issue's own branch, the working copy of today, and
// for the branch of a task of its own that branch, legion/<KEY>.<part>, with the directory dir
// gives the name of that task's working copy, <KEY>.<part> (workingCopyName), on the repository
// the issue's record holds: the directory the runtime places that working copy at, beside the
// issue's in the same directory of workspaces (workspace.Location), for every role, the reviewer
// included. A branch of another issue, or of no task, is refused: record.Store.AssignTaskBranch
// gives each task a name of its own issue's.
func taskWorkingCopy(issue record.Issue, branch string, dir WorkspaceDir) (Standing, error) {
	if branch == "" {
		return WorkingCopy(issue, dir), nil
	}
	name, ok := workingCopyName(issue.Key, branch)
	if !ok {
		return Standing{}, fmt.Errorf("its branch %q is of no task of %s", branch, issue.Key)
	}
	return workingCopyOf(issue, name, dir), nil
}

// workingCopyOf names the working copy on the issue's recorded repository, or the branch alone
// when that repository cannot be parsed.
func workingCopyOf(issue record.Issue, name string, dir WorkspaceDir) Standing {
	repo, err := issue.Repository()
	if err != nil {
		return Standing{facts: workingCopyAt(name, ghrepo.Repository{}, nil)}
	}
	return Standing{facts: workingCopyAt(name, repo, dir)}
}

// workingCopyName is the name of the working copy of the issue key on branch, which the working
// copy names (workingCopyAt) and the runtime places (Config.WorkspaceDir): key for the issue's own
// branch, and <KEY>.<part>, the branch without legion/, for the branch of a task of its own
// (claim.BranchName), so claim.IssueBranch of the name is the branch again. False for a branch of
// another issue or of no task of one. The issue's own branch is read as claim.IssueBranch writes
// it, whatever the key's form, as WorkingCopy names it: only a task's branch is parsed.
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

// workingCopyAt is the working copy name's branch and directory, shared by every role.
func workingCopyAt(name string, repo ghrepo.Repository, dir WorkspaceDir) texts.Standing {
	at := texts.Standing{Branch: claim.IssueBranch(name)}
	if dir != nil {
		at.Directory = dir(name, repo)
	}
	return at
}

// WorkingCopyAtSend is task, a worker's task as this package composed it (task, PhaseResume) and
// as it is kept until its send, with the working copy of the issue key written again from repo,
// the repository the process the task goes to works (the daemon's workingCopy), the zero
// Repository for a launch that named none: the working copy the task names (keptWorkingCopy),
// the issue's own or, for a task on a branch of its own, that task's, never the issue's in its
// place, under the directory this engine names (Config.WorkspaceDir) on that repository, in place
// of the one the task holds. Every other byte of the task is sent as it was kept. It is the one
// place a kept task's working copy is found and replaced, and the daemon asks it at every send of
// a worker's task (supervise's Deps.WorkingCopy).
// A task a record drew (texts.Drawn) holds the working copy as its branch and directory fields
// (workingCopyFields); a task an earlier release composed holds it as a line of prose
// (workingCopyLine). A task in which neither is found is answered as it is: a task a release before
// that line composed holds none, and so is a task whose working copy is already the one repo gives.
func (e *Engine) WorkingCopyAtSend(task, key string, repo ghrepo.Repository) string {
	name := keptWorkingCopy(task, key)
	at := workingCopyAt(name, repo, e.cfg.WorkspaceDir)
	if texts.Drawn(task) {
		return workingCopyFields(task, at)
	}
	line := proseWorkingCopy(name, at)
	start, end, ok := workingCopyLine(task, name, line)
	if !ok || task[start:end] == line {
		return task
	}
	return task[:start] + line + task[end:]
}

// branchField is how a task record's branch field opens (texts.Standing.Branch).
const branchField = "branch: "

// directoryField is how a task record's directory field opens (texts.Standing.Directory).
const directoryField = "directory: "

// workingCopyFields is task, a task a record drew, with its working copy fields written as at
// gives them: its branch field, and the directory field right after it where at names a
// directory, as Render writes the two (texts.Standing). The branch field is the first line of the
// task that is the field of at's branch: every field stands on one line of its own ahead of the
// blocks, the issue's title among them, and the working copy follows the kind, the issue, the
// title and the phase, so no earlier line is that field. The directory field, where the task holds
// one, is the line right after it, and is replaced, written or taken away as at says. Render chose
// the tags of the task's blocks against the fields it wrote, so a directory that holds a < is not
// written, and the task is sent as it was kept, as the earlier prose shape leaves a line it cannot
// end (earlierLine).
func workingCopyFields(task string, at texts.Standing) string {
	fields, err := texts.Render(texts.Standing{Branch: at.Branch, Directory: at.Directory})
	if err != nil || strings.Contains(fields, "<") {
		return task
	}
	branch, _, _ := strings.Cut(fields, "\n")
	start := lineAt(task, branch)
	if start < 0 {
		return task
	}
	end := start + len(branch)
	if strings.HasPrefix(task[end:], "\n"+directoryField) {
		next := strings.IndexByte(task[end+1:], '\n')
		if next < 0 {
			end = len(task)
		} else {
			end += 1 + next
		}
	}
	if task[start:end] == fields {
		return task
	}
	return task[:start] + fields + task[end:]
}

// The words of the prose a task an earlier release composed holds: such tasks
// (record.PhaseRow.EntryTask, a claim's pending delivery, an outbox start row) are kept across the
// upgrade, and their send still writes their working copy line (WorkingCopyAtSend) and the text of
// their task's block (WithTaskText).
const (
	// workingCopyLabel opens the working copy line (workingCopyBranch).
	workingCopyLabel = "Working copy"
	// workingCopyBranch is how every working copy line begins, up to its branch (workingCopyOpening,
	// keptWorkingCopy).
	workingCopyBranch = workingCopyLabel + ": branch "
	// workingCopyDirectory is what stands between the branch and the directory in a working copy
	// line that names one.
	workingCopyDirectory = ", directory "
	// workingCopyEnd is what ended the working copy line of a task the release before this one
	// composed, which opened the task with that line: the line could hold no other, so the line's
	// end is found without reading the directory or the title after it.
	workingCopyEnd = "\n"
	// continueOpening is how the continue line began, and so how a task a release before that
	// opened with it began (earlierWorkingCopy).
	continueOpening = "Continue "
	// taskTextLabel labels the owners part of a step's task (ownersPart).
	taskTextLabel = "Task text"
)

// proseWorkingCopy is the working copy line at gives the working copy name (workingCopyName), in
// the prose of a task an earlier release composed: `Working copy: branch legion/<KEY>, directory
// <dir>.`, or `Working copy: branch legion/<KEY>.` where at names no directory.
func proseWorkingCopy(name string, at texts.Standing) string {
	if at.Directory == "" {
		return workingCopyOpening(name) + "."
	}
	return workingCopyOpening(name) + workingCopyDirectory + at.Directory + "."
}

// workingCopyOpening is how the working copy line of the working copy name begins, up to its
// branch, claim.IssueBranch(name): legion/<KEY> for an issue key, and a task's own branch,
// legion/<KEY>.<part> (claim.TaskBranch), for its <KEY>.<part>. It is the part proseWorkingCopy
// writes and workingCopyLine finds the same way, whatever the directory.
func workingCopyOpening(name string) string {
	return workingCopyBranch + claim.IssueBranch(name)
}

// continueEnding is what the continue line of the issue key held between its title and its phase,
// in a task a release before the working copy line opened tasks composed (earlierWorkingCopy).
func continueEnding(key string) string {
	return ". Issue: " + key + ". Phase: "
}

// keptWorkingCopy is the name of the working copy (workingCopyName) that task, a task kept until
// its send, names: <KEY>.<part> where a release composed it for a task of the issue key on a
// branch of its own (taskWorkingCopy), so a send writes that task's working copy again; key for
// every other task: one that names the issue's own branch, one an earlier release composed, which
// opened with its continue line and named the issue's branch, since no task had a branch of its
// own then, and one that names no branch (keptBranch).
func keptWorkingCopy(task, key string) string {
	branch, ok := keptBranch(task)
	if !ok {
		return key
	}
	if name, ok := workingCopyName(key, branch); ok {
		return name
	}
	return key
}

// keptBranch is the branch task names as its working copy's, false where it names none. A task a
// record drew names it in its branch field (branchField), the first line of its fields that opens
// so; a task an earlier release composed in prose opens with the working copy line, the task's
// first line (workingCopyEnd), and its branch stands right after workingCopyBranch, up to `,
// directory ` or, where it names no directory, up to the line's full stop.
func keptBranch(task string) (string, bool) {
	if texts.Drawn(task) {
		fields, _ := texts.FirstRecord(task)
		for line := range strings.SplitSeq(task[:fields], "\n") {
			if branch, ok := strings.CutPrefix(line, branchField); ok {
				return branch, true
			}
		}
		return "", false
	}
	line, _, ok := strings.Cut(task, workingCopyEnd)
	if !ok {
		return "", false
	}
	branch, ok := strings.CutPrefix(line, workingCopyBranch)
	if !ok {
		return "", false
	}
	if named, _, ok := strings.Cut(branch, workingCopyDirectory); ok {
		return named, true
	}
	return strings.TrimSuffix(branch, "."), true
}

// workingCopyLine returns the byte range of the working copy line of the working copy key in task,
// a task an earlier release composed in prose (workingCopyName: an issue key, or <KEY>.<part> for
// a task an earlier release composed on a branch of its own, keptWorkingCopy), including its full
// stop, for a send that writes line, the line of the process the task goes to, in its place
// (WorkingCopyAtSend).
//
// The release before this one opened every task with that line and ended it with workingCopyEnd,
// so the line runs from byte 0 up to the task's first workingCopyEnd, which the line cannot hold.
// No words a person wrote stand before it, so no title can move it or be read in its place, and
// neither a title nor a directory decides where it ends. The opening of the line
// (workingCopyOpening) must be followed by the full stop of a line that names the branch alone, or
// by `, directory `, so the line of a longer key that begins with key, such as LEGION-2080's for
// LEGION-208, is not read as key's. A task that opens with the line but holds no line break has
// no line here, and a send leaves it as it was kept.
//
// A task a release before that composed is read too (earlierLine). The two shapes cannot be
// confused: one opens with `Working copy:`, the other with `Continue `, and no title stands at
// byte 0 of either. A task that opens with neither stays as it was composed, as one a release
// before the line existed holds none.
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

// earlierLine is workingCopyLine for a task that opened with the continue line and held the
// working copy line of the issue key after it, with a space after the line rather than a line
// break. The line starts where earlierWorkingCopy finds it, and nothing but its words marks where
// it ends, so it ends at the full stop right after the branch, or, where it names a directory, at
// the first full stop after `, directory ` that is followed by a space, a line end or the end of
// the task.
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
// (workingCopyOpening), starts in a task that opened with the continue line and held the line right
// after it, after a space, and earlierLine reads where the line ends. It reads from the first place
// the continue line's ending (continueEnding) stands, which is where the title ends unless the
// title holds those words too: a title that does can still hide the line, in such a task only. A
// task that does not open with the continue line, or holds no line of key's branch right after the
// first such ending's phase, has none here.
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

// carriedTaskWords is the words of the text of its task's block that a task carries, as the version
// of the plan gives it: the text of a version an owner gave (record.PlanVersion.Givers), trimmed,
// named as the block that carries them names them: by the giver the store added last, at the time
// that giver first gave the version (record.PlanVersion.GivenAt). A version no owner gave carries
// no words, the zero Words. Version 0 of a default plan holds Legion's text, the same words for
// every such task, which names its task (defaultTask) and its steps in its fields and is given by
// no owner, so a run on it carries no text; a later version the owner gave an issue of a group that
// runs the default steps holds the owner's, which it carries.
func carriedTaskWords(version record.PlanVersion, text string) texts.Words {
	givers := version.Givers()
	text = strings.TrimSpace(text)
	if len(givers) == 0 || text == "" {
		return texts.Words{}
	}
	words := texts.Words{Text: text, By: string(givers[0])}
	if !version.GivenAt.IsZero() {
		words.At = version.GivenAt.UTC()
	}
	return words
}

// ownersText is the text part of a step's or the retro's standing (Standing): carriedTaskWords of
// the version in force, carried whole in a block of its own by the giver the store added last, at
// the time that giver first gave the version (w.Version).
func ownersText(w Walk) *texts.Words {
	words := carriedTaskWords(w.Version, w.Text)
	if words.Text == "" {
		return nil
	}
	return &words
}

// WithTaskText is task, a start's task as a store keeps it, with the text of its task's block
// holding text, the text of the task's block as the plan in force gives it now in version, in place
// of the text it was composed with. It is the one rewrite of a start's task whose task's text a
// later version of the plan changed while the task ran (plan.RunningChange takes such a version): a
// task a claim holds, rewritten at its send (the daemon's send-time read of a held task,
// supervise's Deps.TaskText), which every start task sent after the version passes, the stored task
// of an owed entry (record.PhaseRow.EntryTask) among them; the task of the owner's acceptance an
// owner-step notice carries as its reason (tellOwner), rewritten at the outbox's publish of the
// notice; and a task a send reads by its own plan task (SentTask), which gives it the text of that
// task alone. A task a record drew carries the text in
// its task_text block (taskTextBlock), added after its last block where the task was composed on
// text no owner gave (carriedTaskWords) and holds none, as every task of a phase worker's plan task
// does (carriesTaskText), and drawn with the giver and the time of the version that gives it
// (carriedTaskWords), as a composing draws it (ownersText); a task an earlier release composed in
// prose carries it in its owners part (ownersPart), which is written again with today's opening
// sentence and names no giver or time, so it takes the trimmed text alone, and what stands before
// that part and the daemon's line after it (ownersPart) stay as they are. A task that holds the
// words already, with the giver and the time, as a task composed after the version does, and a task
// that holds no such block or part and carries none (HoldsTaskText), are answered as they are, with
// no copy made.
func WithTaskText(task string, version record.PlanVersion, text string) string {
	if texts.Drawn(task) {
		return withTaskTextBlock(task, carriedTaskWords(version, text))
	}
	text = strings.TrimSpace(text)
	before, held, after, ok := ownersPart(task)
	if !ok || text == held {
		return task
	}
	return before + proseOwnersText(text) + after
}

// HoldsTaskText says whether task carries, or can carry, the text of its task's block, the text
// WithTaskText rewrites: a task_text block in a task a record drew (taskTextBlock), or a task a
// record drew that names a task of the plan with no such block yet (carriesTaskText), or an owners
// part at the end of a task an earlier release composed in prose (ownersPart). It is false for a
// task that names no task's text, which a later version of the plan never changes: the task of an
// issue with no plan rows, of the merge, of an architect, and every task an operator wrote.
func HoldsTaskText(task string) bool {
	if texts.Drawn(task) {
		_, ok := taskTextBlock(task)
		return ok || carriesTaskText(task)
	}
	_, _, _, ok := ownersPart(task)
	return ok
}

// taskTextName is the name of the block that carries the text of a task's block in a task a
// record drew: the json name of texts.PhaseAssignmentRecord.TaskText and
// texts.PhaseResumeRecord.TaskText.
const taskTextName = "task_text"

// taskTextBlock finds the task_text block of task, a start's own task a record drew, among the
// blocks of its record (texts.FirstRecord). It is the last block of a phase worker's task
// (texts.PhaseAssignmentRecord, texts.PhaseResumeRecord).
func taskTextBlock(task string) (texts.Span, bool) {
	_, blocks := texts.FirstRecord(task)
	for _, block := range blocks {
		if block.Name() == taskTextName {
			return block, true
		}
	}
	return texts.Span{}, false
}

// carriesTaskText says whether task, a task a record drew, is a phase worker's of a task of the
// plan, which can carry the text of that task's block: its record names its `task` field, and is
// not the merge's, which runs no step of the task and carries no text.
func carriesTaskText(task string) bool {
	fields, _ := texts.FirstRecord(task)
	named, merging := false, false
	for line := range strings.SplitSeq(task[:fields], "\n") {
		named = named || strings.HasPrefix(line, "task: ")
		merging = merging || line == "phase: "+string(phase.Merging)
	}
	return named && !merging
}

// withTaskTextBlock is WithTaskText for a task a record drew: its task_text block holding words,
// by their giver at their time, or task as it is where it holds that block already or carries
// none. A block that holds the same text under another giver or time is drawn again with these,
// under the tag it has. A version whose text is empty takes the block away, as a composing carries
// none (ownersText). A task that holds no block gets one on a line of its own after the last block
// of its record, or after its fields where it has none, and ahead of the two sentences that end a
// reviewer's task (reviewround.Split).
func withTaskTextBlock(task string, words texts.Words) string {
	if block, held := taskTextBlock(task); held {
		if words.Text == "" {
			return task[:block.Start-1] + task[block.End:]
		}
		tag := block.Tag
		if block.Words != words.Text {
			tag = texts.BlockTag(taskTextName, words, task[:block.Start], task[block.End:])
		}
		drawn := texts.BlockUnder(tag, words)
		if task[block.Start:block.End] == drawn {
			return task
		}
		return task[:block.Start] + drawn + task[block.End:]
	}
	if words.Text == "" || !carriesTaskText(task) {
		return task
	}
	body, ending, _ := reviewround.Split(task)
	at := texts.RecordEnd(body)
	return body[:at] + "\n" + texts.BlockUnder(texts.BlockTag(taskTextName, words, task), words) + body[at:] + ending
}

// ownersOpening is how the owners part of a step's task an earlier release composed in prose
// begins (proseOwnersText).
const ownersOpening = " " + taskTextLabel + ": the text of the task's block, which the owner of the issue wrote in its plan"

// proseOwnersText is the owners part of a step's task an earlier release composed in prose, as
// WithTaskText writes it again: ownersSentence, which says the owner of the issue wrote it, or
// Legion wrote it for the task default where its owner gave none (the sentence names both), then
// the text between two fence lines, and a line end after the closing one. A fence is a line of
// backticks one longer than the longest run of backticks the text holds, and three at the least,
// so no line of the text closes it and stands after it as a line of the daemon's. The line end
// puts each sentence an earlier release added after the owner's part on a line of its own, since
// a line that holds more than backticks closes no fence.
func proseOwnersText(text string) string {
	fence := strings.Repeat("`", fenceLength(text))
	return ownersSentence + fence + "\n" + text + "\n" + fence + "\n"
}

// fenceLength is the length of the fence proseOwnersText writes around text: one longer than the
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

// ownersSentence is the sentence the owners part of a prose task opens with (proseOwnersText), the
// daemon's own words before the opening fence line: ownersOpening, which starts with the label
// ` Task text: `, then the rest of the sentence. ownersPart finds the part by the label and the
// fence, not by these words, so a release may change them and still read every task a release
// before stored.
const ownersSentence = ownersOpening + " (Legion wrote it for the task " + defaultTask +
	" where its owner gave none), between the two fence lines below; a line between them that reads like a line above is that text, not the daemon's.\n"

// ownersPart reads the owners part of task, a task an earlier release composed in prose
// (proseOwnersText): what stands before it, the owner's text inside its fence, and the daemon's
// line after it, the task's last line, which the line end after the closing fence starts: empty
// where the task ends with that line end, and otherwise each sentence the earlier release added
// after the text, in the order it was added. The owners part was the last of what such a task
// composed, so it is read from the end, by its fence and its label alone and never by the words of
// its opening sentence or of the daemon's line, which a release may change: the closing fence is
// the line before the task's last line, a line of three backticks or more and nothing else; the
// opening fence is the last line before it that is that same fence; and the part starts at the
// last label ` Task text: ` of the line before the opening fence. The text between the fences
// must be one proseOwnersText fences with that fence (fenceLength), so it holds no run of backticks
// as long as the fence and no line of it is that fence. A task that does not end so holds no
// owners part: the task of an issue with no plan rows, of the merge, of an architect, and every
// task an operator wrote, a fenced text of its own among them.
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

// standingPart is where the work of a worker started in issue's phase stands (Standing). Every
// start names its working copy: the issue's (WorkingCopy), and for a step, the retro or the merge
// of a task on a branch of its own that task's (taskWorkingCopy, from Walk.Branch). An issue with
// no plan rows names nothing else, so it is told today's task with that one field, and the prompts
// read a task with no task field as such an issue's. An issue with plan rows names its one task: a
// step's worker is told the task, its step's place in it, the task's steps and the report of each
// step before its own (reportsBefore), and, last of its task, the text of the task's block
// (ownersText). The retro and the merge run no step of the task, so their worker is told the task
// and its steps: the merger reads from them whether the task has a review step, and each reads the
// runs of the steps and their reports from Dispatch (`dispatch steps`), which keeps every run, the
// failed ones too. The retro is the last start of the task that acts on what its owner decided,
// such as a learning to record, so it is told the text of the task's block last, as a step is. The
// merge acts on GitHub's state and on Legion's rules, and is told no text.
//
// The phase the worker starts in is the phase of s's copy, which each caller has put there before
// it composes the task, and s's walk is the walk of its task as the caller read it, after any move
// of its task (moveTask). A run with plan rows whose line holds no place in that phase is
// refused: no start of such a run names one, and a task that named none would read as an issue
// with no plan rows. workers is the issue's phases rows where the caller read them in this fact
// (a ready's, claimReady), nil for none: a step's reports are written from them, and the rows are
// read here only where none were passed.
func (e *Engine) standingPart(ctx context.Context, tx pgx.Tx, s TaskScope, workers *stepWorkers) (Standing, error) {
	issue, w := s.issue, s.walk
	var rows []record.PhaseRow
	if place, _ := w.placeIn(issue.Phase); w.Stored && place.Kind == record.PlaceStep {
		if workers != nil {
			rows = workers.rows
		} else {
			var err error
			if rows, err = e.store.Phases(ctx, tx, issue.Key); err != nil {
				return Standing{}, err
			}
		}
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return Standing{}, err
	}
	at, err := standingText(issue, e.cfg.WorkspaceDir, w, rows)
	if err != nil {
		return Standing{}, err
	}
	return e.withPullRequests(ctx, tx, s, pr, at)
}

// withPullRequests keeps starts and retries on the same scoped own/linked PR facts.
func (e *Engine) withPullRequests(ctx context.Context, tx pgx.Tx, s TaskScope, own *record.PullRequest, at Standing) (Standing, error) {
	if own != nil && own.Number != 0 {
		at.pullRequest = pullRequestRef(*own)
		at.pullRequestState = string(own.State)
	}
	if !worksLinks(s) {
		return at, nil
	}
	pulls, err := e.issuePullRequests(ctx, tx, s.issue, own)
	if err != nil {
		return Standing{}, err
	}
	at.facts.LinkedPullRequests = linkedPullRequestFacts(s.issue, pulls)
	at.facts.NoOwnPullRequest = at.pullRequest == "" && len(at.facts.LinkedPullRequests) > 0
	return at, nil
}

// linkedPullRequestFacts names each open linked pull request and each holding link whose row
// cannot be read. Merging additionally names whether approval stands at each open head.
func linkedPullRequestFacts(issue record.Issue, pulls scopedPulls) []texts.LinkedPullRequest {
	var named []texts.LinkedPullRequest
	for _, linked := range pulls.scoped {
		item := texts.LinkedPullRequest{PullRequest: pullRequestRef(linked), Head: linked.HeadSHA}
		if issue.Phase == phase.Merging {
			approved := approvalStands(linked)
			item.Approval = &approved
		}
		named = append(named, item)
	}
	for _, held := range pulls.holding {
		named = append(named, texts.LinkedPullRequest{PullRequest: prName(held.link.Repo, held.link.Number), Hold: string(held.hold())})
	}
	return named
}

func approvalStands(pr record.PullRequest) bool {
	d := pr.ReviewDecision
	return d != nil && d.State == "approved" && classify.ApprovalStands(pr, d.Head)
}

// acceptancePart names each open pull request of the issue's set at its head, own first, and
// every link holding the close whose row cannot be read.
func (e *Engine) acceptancePart(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) ([]texts.AcceptancePullRequest, error) {
	set, err := e.pullRequestSet(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	at := func(pr record.PullRequest) texts.AcceptancePullRequest {
		return texts.AcceptancePullRequest{PullRequest: pullRequestRef(pr), Head: pr.HeadSHA, Linked: pr.Linked}
	}
	var named []texts.AcceptancePullRequest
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
			named = append(named, texts.AcceptancePullRequest{PullRequest: prName(held.link.Repo, held.link.Number), Linked: true, Hold: string(held.hold())})
		}
	}
	return named, nil
}

// standingText is standingPart's standing for the worker of issue's phase, from the walk w of its
// run, the directory dir gives each working copy, and its phases rows, which only a step's standing
// reads.
func standingText(issue record.Issue, dir WorkspaceDir, w Walk, rows []record.PhaseRow) (Standing, error) {
	at, err := taskWorkingCopy(issue, w.Branch, dir)
	if err != nil {
		return Standing{}, fmt.Errorf("the task of a start of %s in %s: task %s: %w", issue.Key, issue.Phase, w.Task, err)
	}
	if !w.Stored {
		return at, nil
	}
	place, ok := w.placeIn(issue.Phase)
	if !ok {
		return Standing{}, fmt.Errorf("the task of a start of %s in %s: its task %s has no step, retro or merge in %s", issue.Key, issue.Phase, w.Task, issue.Phase)
	}
	words := plan.Words(record.NamedSteps(w.Steps))
	at.facts.Task, at.facts.Steps = w.Task, words
	switch place.Kind {
	case record.PlaceMerge:
		return at, nil
	case record.PlaceRetro:
		at.text = ownersText(w)
		return at, nil
	}
	at.facts.Step = place.Position
	at.facts.Reported = reportsBefore(rows, w, words, place.Position)
	at.text = ownersText(w)
	return at, nil
}

// StandingOf is standingText for a reader outside this package that holds a walk and its phases
// rows itself: internal/daemon's golden samples of a step's, a retro's and a merge's task, which
// compose the standing the way standingPart does without a store.
func StandingOf(issue record.Issue, dir WorkspaceDir, w Walk, rows []record.PhaseRow) (Standing, error) {
	return standingText(issue, dir, w, rows)
}

// reportsBefore is one report for each step of w's task before the step at place whose row holds
// a handoff record: the step's place, its word of words (plan.Words), as its plan writes it, and
// the record that role's completion of that step named, by its phase word and its version, which
// `dispatch handoff-read --phase <word> --version <v>` reads. The run of each step keeps a row of
// its own, its role's row of its task's step at its place (record.StepRowOf, which reads a role's
// row of no step, one that ran before the plan's rows, as its step's until the step's own row
// stands), and each step before a running one completed in the run that led to it: a step that
// runs again after a return writes its new record on its row before the step after it starts. A
// step whose role writes no handoff record has no report: the owner's acceptance, the architect's,
// and a step of a role the deployment defines, which runs as step, the phase RoleFor names no role
// for.
func reportsBefore(rows []record.PhaseRow, w Walk, words []string, place int) []texts.StepReport {
	var reports []texts.StepReport
	for j := 1; j < place; j++ {
		role := phase.RoleFor(w.Line[j-1])
		if role == "" || role == claim.RoleArchitect {
			continue
		}
		if row, _ := record.StepRowOf(rows, role, w.Task, j); row.HandoffRecord != "" {
			reports = append(reports, texts.StepReport{Step: j, Role: words[j-1], HandoffPhase: handoffWord(role), HandoffVersion: row.HandoffVersion})
		}
	}
	return reports
}
