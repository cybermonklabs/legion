package workflow

import (
	"context"
	"fmt"
	"maps"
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
	// offer tells the worker how to use or prepare the working copy named in workingCopy.
	offer string
	// offerCopy names the working copy whose saved branch instructions can be refreshed.
	offerCopy    string
	offerKind    copyOfferKind
	legacyJoin   bool
	branchInputs string
	offerHeader  string
	phase        phase.Phase
	// pull is the line that names the pull requests of the worker's task, its own and, for the task
	// that works the issue's links, each it links (pullRequestPart), which a resume names. own is
	// that line of its own pull request alone, pullNotes what a start is told of that pull request
	// after it (pullRequestNotes) and links the linked pull requests alone (linkedPart): a start
	// names the three in that order (taskReported). Each is "" where the task has none.
	pull, own, pullNotes, links string
	// where is the directory named in the working copy line (WorkingCopyArg).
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

// taskWorkingCopy names the task's workspace. Only branches of this issue have a workspace.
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

// workingCopyOffer renders the start commit or tells the worker which ref supplies it.
func workingCopyOffer(issue record.Issue, branch, name, revision, startRef string) string {
	from := shellprefix.Word(revision)
	var resolve string
	resolveInput := revision == "" && startRef != ""
	if from == "" {
		if startRef == "" {
			startRef = "HEAD"
			if issue.DefaultBranch != "" {
				startRef = "refs/heads/" + issue.DefaultBranch
			}
		}
		from = "<revision>"
		resolve = " First run `git ls-remote --exit-code --heads origin " + shellprefix.Word("refs/heads/"+branch) +
			"`. Exit 0: open the branch without `--from`. Exit 2: run `git ls-remote --exit-code origin " + shellprefix.Word(startRef) +
			"`. Use the commit ID it returns as `<revision>`. If the start lookup returns no commit ID, or the branch check gives another exit code, tell the architect what the command printed and stop."
	}
	offer := "Run " + workingCopyCommand(branch) + " --from " + from + branchPrepareDescription + resolve
	if name != issue.Key {
		offer += " If your `legion` does not support `working-copy --from`, run `" + taskCopyFallback(branch, name, revision, startRef, true) + "`."
		if resolveInput {
			offer += " If that command creates the branch, use the `object.sha` in the creation response as the first input commit for the merge. Do not look up that input ref again."
		}
	}
	return offer + workingCopyEnd
}

const branchPrepareDescription = "` to create the branch on origin if missing and prepare this working copy."
const preparedCopyOpening = "Open this task's working copy: `"
const legacyCheckoutOpening = "` makes this task's working copy where it is not there yet and prints its directory." +
	" With a `legion` that has no working-copy command: `"

// preparedCopyOffer keeps an existing copy or checks out an existing branch from origin.
func preparedCopyOffer(branch, name string) string {
	return preparedCopyOpening + taskCopyFallback(branch, name, "", "", false) + "`." +
		" The command keeps an existing copy. If there is no copy, it checks out the branch from origin." + workingCopyEnd
}

// workingCopyCommand begins a preparation offer and identifies offers from before the cutover.
func workingCopyCommand(branch string) string {
	return "`legion working-copy --branch " + shellprefix.Word(branch)
}

type copyOfferKind uint8

const (
	noCopyOffer copyOfferKind = iota
	branchPrepareOffer
	checkoutCopyOffer
	legacyCheckoutCopyOffer
	keepIssueBranchDeletedOffer
	readInputsOffer
)

func pastCopyOffer(text, name string) (string, copyOfferKind) {
	line, rest, ok := strings.Cut(text, workingCopyEnd)
	if !ok {
		return text, noCopyOffer
	}
	if strings.HasPrefix(line, preparedCopyOpening) {
		return rest, checkoutCopyOffer
	}
	if strings.HasPrefix(line, readInputsOpening) {
		return rest, readInputsOffer
	}
	command := workingCopyCommand(claim.IssueBranch(name))
	switch {
	case strings.HasPrefix(line, "Run "+command+" --from ") && strings.Contains(line, branchPrepareDescription):
		return rest, branchPrepareOffer
	case strings.HasPrefix(line, command+legacyCheckoutOpening) && strings.HasSuffix(line, "`."):
		return rest, legacyCheckoutCopyOffer
	default:
		return text, noCopyOffer
	}
}

// taskCopyFallback runs in the shared clone to avoid snapshotting edits in the issue's workspace.
// For an agent-prepared branch, create the remote ref over REST before fetching it.
func taskCopyFallback(branch, name, revision, startRef string, create bool) string {
	dir := shellprefix.Word(strings.ToLower(name))
	at, origin := shellprefix.Word(branch), shellprefix.Word(branch+"@origin")
	setup := `(c=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir) && d="$(dirname "$LEGION_WORKSPACE")"/` + dir
	checkout := `jj --ignore-working-copy git fetch --config=git.abandon-unreachable-commits=false --branch ` + at +
		` && jj --ignore-working-copy log --no-graph -r ` + shellprefix.Word(jjrevset.OneOrigin(branch)) +
		` -T commit_id >/dev/null && jj --ignore-working-copy bookmark track ` + origin +
		` && jj workspace add "$d" --name ` + dir + ` --revision ` + at + ` --sparse-patterns full; }; })`
	if !create {
		return setup + ` && { test -d "$d" || { cd "${c%/*}" && ` + checkout
	}
	ref := shellprefix.Word("refs/heads/" + branch)
	sha := shellprefix.Word(revision)
	var resolve string
	if revision == "" {
		resolve = `tip=$(git ls-remote --exit-code origin ` + shellprefix.Word(startRef) + `) && `
		sha = `"${tip%%[[:space:]]*}"`
	}
	return setup + ` && cd "${c%/*}" && { if git ls-remote --exit-code --heads origin ` + ref +
		` >/dev/null; then :; else test "$?" -eq 2 && ` + resolve +
		`gh api --method POST 'repos/{owner}/{repo}/git/refs' -f ref=` + ref + ` -f sha=` + sha + `; fi; }` +
		` && { test -d "$d" || { ` + checkout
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
	if where == "" {
		return workingCopyOpening(name) + "."
	}
	return workingCopyOpening(name) + workingCopyDirectory + where + "."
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
	return e.WorkingCopyAtSendIn(task, key, repo, e.cfg.WorkspaceDir)
}

// WorkingCopyAtSendIn rewrites the task using the directory of the process receiving it.
func (e *Engine) WorkingCopyAtSendIn(task, key string, repo ghrepo.Repository, directory WorkspaceDir) string {
	name := keptWorkingCopy(task, key)
	line := workingCopyAt(name, repo, directory)
	start, end, ok := workingCopyLine(task, name)
	if !ok || task[start:end] == line {
		return task
	}
	return task[:start] + line + task[end:]
}

// WithTaskPreface keeps the working-copy line where WorkingCopyAtSend can find it and keeps any
// branch preparation or working-copy offer directly after it.
// The task must hold an owner's part, which marks where the label and fence must stay together.
func WithTaskPreface(task, key, preface string) string {
	if preface == "" {
		return task
	}
	before, _, _, _ := ownersPart(task)
	name := keptWorkingCopy(before, key)
	start, end, ok := workingCopyLine(before, name)
	if ok && start == 0 {
		at := end + len(workingCopyEnd)
		if rest, kind := pastCopyOffer(before[at:], name); kind != noCopyOffer {
			at = len(before) - len(rest)
		}
		return task[:at] + preface + task[at:]
	}
	if !ok {
		// An inline line whose directory end is not unique still opens the task after the continue line.
		if start, ok = earlierWorkingCopy(before, name, workingCopyOpening(name)); !ok {
			return preface + task
		}
	}
	line, _, hasBreak := strings.Cut(before[start:], workingCopyEnd)
	if !hasBreak {
		return before + workingCopyEnd + preface + task[len(before):]
	}
	at := start + len(line) + len(workingCopyEnd)
	return task[:at] + preface + task[at:]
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
// its own, keptWorkingCopy), including its full stop.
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
func workingCopyLine(task, key string) (start, end int, ok bool) {
	opening := workingCopyOpening(key)
	if !strings.HasPrefix(task, opening) {
		return earlierLine(task, key, opening)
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
// line rather than a line break. A directory can contain a full stop followed by a space, so
// its end is the unique directory component on that line that names the issue. Runtime
// workspace directories end in that key. Leave an inline directory without a unique end alone.
func earlierLine(task, key, opening string) (start, end int, ok bool) {
	start, ok = earlierWorkingCopy(task, key, opening)
	if !ok {
		return 0, 0, false
	}
	rest := start + len(opening)
	if strings.HasPrefix(task[rest:], ".") {
		return start, rest + 1, true
	}
	if !strings.HasPrefix(task[rest:], workingCopyDirectory) {
		return 0, 0, false
	}
	pathStart := rest + len(workingCopyDirectory)
	line, _, _ := strings.Cut(task[pathStart:], workingCopyEnd)
	for at := len(key) + 1; at < len(line); at++ {
		keyStart := at - len(key)
		if line[at] != '.' || line[keyStart-1] != '/' || (at+1 < len(line) && line[at+1] != ' ') ||
			!strings.EqualFold(line[keyStart:at], key) {
			continue
		}
		if end != 0 {
			return 0, 0, false
		}
		end = pathStart + at + 1
	}
	return start, end, end != 0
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
	pull, err = e.readTaskPull(ctx, tx, s, pull)
	if err != nil {
		return Standing{}, err
	}
	told.keepIssueBranchDeleted = keepIssueBranchDeleted(issue, w.Branch, pull.row)
	told.hasOwnPull = pull.row != nil
	// A task's first start names no pull request in its text, whatever row its start resolved.
	pr := pull.row
	if pull.first {
		pr = nil
	}
	at, err := standingText(issue, e.cfg.WorkspaceDir, w, rows, told, pr)
	if err != nil {
		return Standing{}, err
	}
	if at.pull, at.links, err = e.pullRequestText(ctx, tx, s, pr); err != nil {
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
	resolved.first = true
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

// planTold carries the task's input snapshot and the steps that can prepare or use its branch.
type planTold struct {
	inputs                 map[string]string
	inputRefs              map[string]string
	implements             bool
	implementerAt          int
	legacyJoin             bool
	hasOwnPull             bool
	keepIssueBranchDeleted bool
}

func planToldOf(issue record.Issue, stored *record.StoredPlan, task string) (planTold, error) {
	if stored == nil {
		return planTold{}, nil
	}
	of, ok := stored.TaskOf(task)
	if !ok {
		return planTold{}, fmt.Errorf("the brief of task %s of %s: its plan holds no such task", task, issue.Key)
	}
	if stored.Implements(task) {
		inputs := of.JoinedInputs
		if len(inputs) == 0 {
			inputs, _ = stored.JoinInputs(task)
		}
		implementerAt := slices.IndexFunc(stored.Steps[task], func(step record.PlanStep) bool {
			return step.Role == string(claim.RoleImplementer)
		}) + 1
		told := planTold{inputs: inputs, implements: true, implementerAt: implementerAt, legacyJoin: of.JoinAttempt != 0}
		if len(inputs) == 0 && !stored.TaskAttestations && len(of.Needs) != 0 {
			told.inputRefs = make(map[string]string, len(of.Needs))
			for _, id := range of.Needs {
				if need, ok := stored.TaskOf(id); ok {
					told.inputRefs[id] = "refs/heads/" + need.BranchOf(issue.Key)
				}
			}
		}
		return told, nil
	}
	return planTold{inputs: of.JoinedInputs}, nil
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

// standingText is standingPart's text for the worker of w's task, a task of issue's run, at the
// phase it works there (Walk.workPhase), from the directory dir gives each working copy, its
// phases rows, the task's input revisions and its own pull request (nil for none).
// The pull requests the issue links are a read of the store, which standingPart adds
// (pullRequestText); here the line of the task's pull requests names its own alone (Standing.pull).
func standingText(issue record.Issue, dir WorkspaceDir, w Walk, rows []record.PhaseRow, told planTold, pr *record.PullRequest) (Standing, error) {
	works := w.workPhase(issue)
	var place record.TaskPlace
	if w.Stored {
		var ok bool
		place, ok = w.placeIn(works)
		if !ok {
			return Standing{}, fmt.Errorf("the task of a start of %s in %s: its task %s has no step, retro or merge in %s", issue.Key, works, w.Task, works)
		}
	}
	at, err := taskBranchStanding(issue, works, dir, w, place, told)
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
	words := plan.Words(record.NamedSteps(w.Steps))
	lines := taskStepText(w, words, place)
	if at.offerKind == readInputsOffer {
		at.offerHeader = lines
	}
	switch place.Kind {
	case record.PlaceMerge:
		at.lines = lines
		return at, nil
	case record.PlaceRetro:
		at.lines, at.owners = lines, ownersText(strings.TrimSpace(w.Text))
		return at, nil
	}
	lines += at.branchInputs
	if !told.implements && at.offerKind != readInputsOffer {
		lines += inputRevisions(w.Needs, told.inputs)
	}
	lines += reportsBefore(rows, w, words, place.Position)
	at.lines, at.owners, at.reports = lines, ownersText(strings.TrimSpace(w.Text)), priorReports{task: w.Task, place: place.Position}
	return at, nil
}

// keepIssueBranchDeleted protects completion at the historical merged head: the plugin can only
// report that head while the issue branch is absent on origin. Another task's or repository's
// merge does not count, and a next change needs the branch again.
func keepIssueBranchDeleted(issue record.Issue, branch string, own *record.PullRequest) bool {
	issueBranch := claim.IssueBranch(issue.Key)
	if (branch != "" && branch != issueBranch) || record.OnNextChange(issue) ||
		!record.IssueMerged(own) || own.Branch != issueBranch {
		return false
	}
	repo := issue.GitHubRepo
	if repo == "" {
		repo = issue.Repo
	}
	return repo == "" || strings.EqualFold(repo, own.Repo)
}

// taskStepText anchors the generated branch instructions before the earlier steps' reports.
func taskStepText(w Walk, words []string, place record.TaskPlace) string {
	lines := taskSentence(w)
	if place.Kind == record.PlaceStep {
		lines += fmt.Sprintf(" Step %d of %d: %s.", place.Position, len(w.Steps), words[place.Position-1])
	}
	return lines + stepsLine(words, w.Steps, w.Merges, w.RetroBesideMerge)
}

const readInputsOpening = "Use the issue's working copy for read-only inspection."
const missingInputRevisions = " Ask the architect for the missing input revisions before you continue."

// Implementation steps prepare the branch. Steps that have neither prepared a branch nor a
// pull request read the pinned inputs in the issue's working copy.
func taskBranchStanding(issue record.Issue, workPhase phase.Phase, dir WorkspaceDir, w Walk, place record.TaskPlace, told planTold) (Standing, error) {
	branch := w.Branch
	if branch == "" {
		branch = claim.IssueBranch(issue.Key)
	}
	name, ok := workingCopyName(issue.Key, branch)
	if !ok {
		return Standing{}, fmt.Errorf("its branch %q is of no task of %s", branch, issue.Key)
	}
	needs := w.Needs
	step, hasStep := record.StepAt(w.Steps, place)
	prepares := hasStep && step.Type == plan.TypeImplementation
	singleInputCheck := !told.implements && !w.Merges && len(needs) == 1 && workPhase == phase.Step
	if hasStep && !prepares && (!told.hasOwnPull || workPhase != phase.Step) && (place.Position < told.implementerAt || singleInputCheck) {
		at := workingCopyOf(issue, workPhase, issue.Key, dir)
		if name == issue.Key && len(needs) == 0 {
			return at, nil
		}
		at.offerCopy, at.offerKind = name, readInputsOffer
		at.offer = readInputsOpening
		at.branchInputs = inputRevisions(needs, told.inputs)
		if at.branchInputs != "" {
			at.offer += " If an input commit is missing locally, fetch it with `git -C \"$LEGION_WORKSPACE\" fetch --no-tags --no-write-fetch-head --refmap= origin <revision>`." +
				" Replace `<revision>` with the listed commit ID. Inspect the commit with `git -C \"$LEGION_WORKSPACE\" show <revision>`."
		}
		if slices.ContainsFunc(needs, func(id string) bool { return told.inputs[id] == "" }) {
			at.branchInputs += missingInputRevisions
		}
		at.offer += " Do not create or check out the task branch. Leave merges and pushes to the implementer."
		if workPhase == phase.Step {
			at.offer += " Call `handoff_complete` with `report` set to a JSON object whose `head` is the commit you checked."
		}
		at.offer += workingCopyEnd
		return at, nil
	}
	at := workingCopyOf(issue, workPhase, name, dir)
	if name != issue.Key {
		at.offerCopy = name
	}
	if !told.implements {
		return at, nil
	}
	if !prepares {
		if name != issue.Key {
			at.offer = preparedCopyOffer(branch, name)
			at.offerKind = checkoutCopyOffer
		}
		return at, nil
	}
	if told.keepIssueBranchDeleted {
		at.offerCopy, at.offerKind = name, keepIssueBranchDeletedOffer
		at.branchInputs = inputRevisions(needs, told.inputs)
		return at, nil
	}
	if len(needs) == 0 {
		at.offer = workingCopyOffer(issue, branch, name, "", "")
	} else if first := needs[0]; told.inputs[first] != "" || told.inputRefs[first] != "" {
		at.offer = workingCopyOffer(issue, branch, name, told.inputs[first], told.inputRefs[first])
	}
	at.branchInputs = startsFrom(needs, told.inputs, told.inputRefs)
	if at.offer != "" {
		at.offerCopy, at.offerKind = name, branchPrepareOffer
	}
	at.legacyJoin = told.legacyJoin
	return at, nil
}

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

// approvalStands says whether the decision pr holds of its own (record.PullRequest.ReviewDecision,
// dispatch://INFRA-5910 decision 7) approves the code at pr's head (classify.ApprovalStands): what
// the merger is told before it merges a linked pull request (pullRequestPart).
func approvalStands(pr record.PullRequest) bool {
	d := pr.ReviewDecision
	return d != nil && d.State == "approved" && classify.ApprovalStands(pr, d.Head)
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

const mergeBranchInputs = " Fetch the input commits from origin. Merge each listed commit the branch does not contain, including any marked `work:`. Resolve conflicts on this branch and push the result."
const keepFirstInput = " Read each ref once. Use the same first input commit for `--from` and the merge."

// startsFrom names the input commits, or the refs of older tasks with no recorded revision.
func startsFrom(needs []string, inputs, refs map[string]string) string {
	if len(needs) == 0 {
		return ""
	}
	var missing strings.Builder
	for _, id := range needs {
		if inputs[id] != "" {
			continue
		}
		ref := refs[id]
		if ref == "" {
			return " Ask the architect for the missing input commits for tasks " + strings.Join(needs, ", ") +
				" before you prepare this branch."
		}
		fmt.Fprintf(&missing, " For task %s, read its input commit with `git ls-remote --exit-code origin %s`.", id, shellprefix.Word(ref))
	}
	if missing.Len() != 0 {
		missing.WriteString(keepFirstInput)
	}
	return inputRevisions(needs, inputs) + missing.String() + mergeBranchInputs
}

func inputRevisions(needs []string, inputs map[string]string) string {
	if len(needs) == 0 || len(inputs) == 0 {
		return ""
	}
	var text strings.Builder
	for _, id := range needs {
		if revision := inputs[id]; revision != "" {
			fmt.Fprintf(&text, " %s at `%s`.", id, revision)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(inputs)) {
		_, carriedWork := strings.CutPrefix(id, "work:")
		if !slices.Contains(needs, id) && (carriedWork || !strings.Contains(id, ":")) && inputs[id] != "" {
			fmt.Fprintf(&text, " %s at `%s`.", id, inputs[id])
		}
	}
	if text.Len() == 0 {
		return ""
	}
	return " Input revisions:" + text.String()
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
