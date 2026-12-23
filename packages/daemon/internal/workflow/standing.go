package workflow

import (
	"context"
	"fmt"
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
	workingCopy, lines, owners  string
	offer                       string
	phase                       phase.Phase
	pull, own, pullNotes, links string
	where                       string
	reports                     priorReports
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

func workingCopyOffer(branch, name string) string {
	return workingCopyOfferOpening(branch) + " makes this task's working copy where it is not there yet and prints its directory." +
		" With a `legion` that has no working-copy command: `" + taskCopyFallback(branch, name) + "`." + workingCopyEnd
}

func workingCopyOfferOpening(branch string) string {
	return "`legion working-copy --branch " + branch + "`"
}

func taskCopyFallback(branch, name string) string {
	dir := shellprefix.Word(strings.ToLower(name))
	at, origin, row := shellprefix.Word(branch), shellprefix.Word(branch+"@origin"), shellprefix.Word(jjrevset.OneOrigin(branch))
	return `(c=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir) && d="$(dirname "$LEGION_WORKSPACE")"/` + dir +
		` && { test -d "$d" || { cd "${c%/*}" && jj --ignore-working-copy git fetch --config=git.abandon-unreachable-commits=false --branch ` + at +
		` && jj --ignore-working-copy log --no-graph -r ` + row + ` -T commit_id >/dev/null && jj --ignore-working-copy bookmark track ` + origin +
		` && jj workspace add "$d" --name ` + dir + ` --revision ` + at + ` --sparse-patterns full; }; })`
}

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

func workingCopyOf(issue record.Issue, at phase.Phase, name string, dir WorkspaceDir) Standing {
	repo, err := issue.Repository()
	if err != nil {
		return Standing{workingCopy: workingCopyLineOf(name, ""), phase: at}
	}
	where := workingCopyWhere(name, repo, dir)
	return Standing{workingCopy: workingCopyLineOf(name, where), where: where, phase: at}
}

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

func workingCopyAt(name string, repo ghrepo.Repository, dir WorkspaceDir) string {
	return workingCopyLineOf(name, workingCopyWhere(name, repo, dir))
}

func workingCopyWhere(name string, repo ghrepo.Repository, dir WorkspaceDir) string {
	if dir == nil {
		return ""
	}
	return dir(name, repo)
}

func workingCopyLineOf(name, where string) string {
	if where == "" {
		return workingCopyOpening(name) + "."
	}
	return workingCopyOpening(name) + workingCopyDirectory + where + "."
}

func workingCopyOpening(name string) string {
	return workingCopyBranch + claim.IssueBranch(name)
}

const workingCopyBranch = workingCopyLabel + ": branch "

const workingCopyDirectory = ", directory "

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

// WithTaskPreface keeps the working-copy line where WorkingCopyAtSend can find it, and the offer
// that follows that line in a task on a branch of its own (workingCopyOffer) next to it.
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
		if name != key && strings.HasPrefix(before[at:], workingCopyOfferOpening(claim.IssueBranch(name))) {
			if offer, _, found := strings.Cut(before[at:], workingCopyEnd); found {
				at += len(offer) + len(workingCopyEnd)
			}
		}
		return task[:at] + preface + task[at:]
	}
	if !ok {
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

const ownersOpening = " " + taskTextLabel + ": the text of the task's block, which the owner of the issue wrote in its plan"

func ownersText(text string) string {
	fence := strings.Repeat("`", fenceLength(text))
	return ownersSentence + fence + "\n" + text + "\n" + fence + "\n"
}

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

type taskPull struct {
	row     *record.PullRequest
	read    bool
	decided bool
	legacy  bool
	first   bool
}

func readPull(row *record.PullRequest) taskPull { return taskPull{row: row, read: true} }

func decidedPull(row *record.PullRequest) taskPull {
	return taskPull{row: row, read: true, decided: true}
}

func startPullFrom(s TaskScope, row *record.PullRequest) taskPull {
	if s.run != (record.StepRef{}) {
		return decidedPull(row)
	}
	return taskPull{}
}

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
		pr = &record.PullRequest{Repo: saved.Repo, Number: saved.Number}
	}
	return decidedPull(pr), nil
}

var firstStartPull = taskPull{read: true, first: true}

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

type planTold struct {
	base      string
	join      string
	conflicts []joinConflict
	unmerged  bool
}

type joinConflict struct {
	task, branch string
}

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

func standingText(issue record.Issue, dir WorkspaceDir, w Walk, rows []record.PhaseRow, told planTold, pr *record.PullRequest) (Standing, error) {
	works := w.workPhase(issue)
	at, err := taskWorkingCopy(issue, works, w.Branch, dir)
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
	if w.Steps[place.Position-1].Type == plan.TypeImplementation {
		lines += pullRequestBase(told.base)
	}
	lines += reportsBefore(rows, w, words, place.Position)
	at.lines, at.owners, at.reports = lines, ownersText(strings.TrimSpace(w.Text)), priorReports{task: w.Task, place: place.Position}
	return at, nil
}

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

func pullRequestBase(base string) string {
	if base == "" {
		return ""
	}
	return fmt.Sprintf(" Open the pull request of this task against %s: gh pr create --base %s.", base, base)
}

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

const linkedPullRequestsLabel = "Linked pull requests"

func linkedPart(at phase.Phase, pulls scopedPulls) string {
	named := linkedNames(at, pulls)
	if len(named) == 0 {
		return ""
	}
	return fmt.Sprintf(" %s: %s.", linkedPullRequestsLabel, strings.Join(named, "; "))
}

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

func approvalStands(pr record.PullRequest) bool {
	d := pr.ReviewDecision
	return d != nil && d.State == "approved" && classify.ApprovalStands(pr, d.Head)
}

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

func startsFrom(needs []string) string {
	switch len(needs) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf(" This task starts from the work of task %s.", needs[0])
	}
	return fmt.Sprintf(" This task starts from the joined work of tasks %s.", strings.Join(needs, ", "))
}

func reportsBefore(rows []record.PhaseRow, w Walk, words []string, place int) string {
	var text strings.Builder
	for j := 1; j < place; j++ {
		step := w.Steps[j-1]
		role := record.PlaceRole(record.PlaceStep, step)
		if role == "" || role == claim.RoleArchitect {
			continue
		}
		row, _ := record.StepRowOf(rows, role, w.Task, j)
		if claim.IsDeploymentRole(role) {
			if row.Verdict != "" {
				text.WriteString(deploymentStepReport(j, words[j-1], row.Verdict, row.Summary))
			}
		} else if _, _, writes := phase.Handoff(plan.RunsAs(step.Role)); writes && row.HandoffRecord != "" {
			fmt.Fprintf(&text, " Step %d (%s) %s: %s version %d.", j, words[j-1], reportedLabel, handoffWord(role), row.HandoffVersion)
		}
	}
	return text.String()
}

type priorReports struct {
	task  string
	place int
}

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
