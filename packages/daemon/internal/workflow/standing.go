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

type Standing struct {
	workingCopy, lines, owners  string
	offer                       string
	offerCopy                   string
	offerKind                   copyOfferKind
	legacyJoin                  bool
	branchInputs                string
	offerHeader                 string
	phase                       phase.Phase
	pull, own, pullNotes, links string
	mergeScope                  string
	where                       string
	reports                     priorReports
}

func (s Standing) String() string { return s.workingCopy + s.lines + s.pull + s.pullNotes + s.owners }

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
	return workingCopyOf(issue, at, name, dir), nil
}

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

func preparedCopyOffer(branch, name string) string {
	return preparedCopyOpening + taskCopyFallback(branch, name, "", "", false) + "`." +
		" The command keeps an existing copy. If there is no copy, it checks out the branch from origin." + workingCopyEnd
}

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

const issueWorkingCopyArg = `"$LEGION_WORKSPACE"`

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

func (e *Engine) WorkingCopyAtSend(task, key string, repo ghrepo.Repository) string {
	return e.WorkingCopyAtSendIn(task, key, repo, e.cfg.WorkspaceDir)
}

func (e *Engine) WorkingCopyAtSendIn(task, key string, repo ghrepo.Repository, directory WorkspaceDir) string {
	name := keptWorkingCopy(task, key)
	line := workingCopyAt(name, repo, directory)
	start, end, ok := workingCopyLine(task, name)
	if !ok || task[start:end] == line {
		return task
	}
	return task[:start] + line + task[end:]
}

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
	works := s.workPhase()
	place, _ := w.placeIn(works)
	if w.Stored && place.Kind == record.PlaceStep && rows == nil {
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
	if err := readDeliveredInspectionInput(ctx, tx, e.store, e.sameRepository, issue, s.plan, w, place, works, &told); err != nil {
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
	at.mergeScope = mergerScopeText(s)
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
	inputs                 map[string]string
	deliveredInput         string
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
				if stored.RequiresMergedNeed(task, id) {
					continue
				}
				if need, ok := stored.TaskOf(id); ok {
					told.inputRefs[id] = "refs/heads/" + need.BranchOf(issue.Key)
				}
			}
		}
		return told, nil
	}
	return planTold{inputs: of.JoinedInputs}, nil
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

func mergerScopeText(s TaskScope) string {
	if s.workPhase() != phase.Merging {
		return ""
	}
	if s.plan == nil {
		return " Merge scope: issue-wide."
	}
	return " Merge scope: task-owned."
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
	at.pullNotes = pullRequestNotes(works, pr)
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

func taskStepText(w Walk, words []string, place record.TaskPlace) string {
	lines := taskSentence(w)
	if place.Kind == record.PlaceStep {
		lines += fmt.Sprintf(" Step %d of %d: %s.", place.Position, len(w.Steps), words[place.Position-1])
	}
	return lines + stepsLine(words, w.Steps, w.Merges, w.RetroBesideMerge)
}

const readInputsOpening = "Use the issue's working copy for read-only inspection."
const missingInputRevisions = " Ask the architect for the missing input revisions before you continue."

// A separately delivered prerequisite is not a branch join. Read the exact
// protected commit for its consumer's inspection without adding it to JoinedInputs.
func readDeliveredInspectionInput(ctx context.Context, tx pgx.Tx, records record.Store, sameRepo func(string, string) bool,
	issue record.Issue, stored *record.StoredPlan, w Walk, place record.TaskPlace, at phase.Phase, told *planTold) error {
	if stored == nil || stored.Version.Generation != issue.Generation || !readsInputs(w, place, at, *told) || told.implements || len(w.Needs) != 1 {
		return nil
	}
	id := w.Needs[0]
	need, found := stored.TaskOf(id)
	if !found || !stored.RequiresMergedNeed(w.Task, id) || !stored.TaskDelivered(need) {
		return nil
	}
	pr, ran, err := records.PullRequestRowOfLatestRun(ctx, tx, need.ID, need.Place)
	// A pull can reach the protected branch before the merger has a run.
	if err == nil && !ran {
		pr, err = records.PullRequestRowOfTask(ctx, tx, need.ID)
	}
	if err != nil {
		return err
	}
	if pr == nil || !pr.MergedIntoDefaultBranch(issue, sameRepo) {
		return nil
	}
	told.deliveredInput = pr.MergeSHA
	return nil
}

func readsInputs(w Walk, place record.TaskPlace, at phase.Phase, told planTold) bool {
	step, hasStep := record.StepAt(w.Steps, place)
	singleInputCheck := !told.implements && !w.Merges && len(w.Needs) == 1 && at == phase.Step
	return hasStep && step.Type != plan.TypeImplementation && (!told.hasOwnPull || at != phase.Step) &&
		(place.Position < told.implementerAt || singleInputCheck)
}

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
	if readsInputs(w, place, workPhase, told) {
		at := workingCopyOf(issue, workPhase, issue.Key, dir)
		if name == issue.Key && len(needs) == 0 {
			return at, nil
		}
		at.offerCopy, at.offerKind = name, readInputsOffer
		at.offer = readInputsOpening
		if told.deliveredInput != "" {
			at.branchInputs = fmt.Sprintf(" Input revisions: %s at `%s`.", needs[0], told.deliveredInput)
		} else {
			at.branchInputs = inputRevisions(needs, told.inputs)
		}
		if at.branchInputs != "" {
			at.offer += " If an input commit is missing locally, fetch it with `git -C \"$LEGION_WORKSPACE\" fetch --no-tags --no-write-fetch-head --refmap= origin <revision>`." +
				" Replace `<revision>` with the listed commit ID. Inspect the commit with `git -C \"$LEGION_WORKSPACE\" show <revision>`."
		}
		if told.deliveredInput == "" && slices.ContainsFunc(needs, func(id string) bool { return told.inputs[id] == "" }) {
			at.branchInputs += missingInputRevisions
		}
		at.offer += " Do not create or check out the task branch. Leave merges and pushes to the implementer."
		if workPhase == phase.Step {
			if record.AttestingStep(step) {
				at.offer += " In `handoff_complete`, give `report` as JSON text with `head` set to the commit you checked."
			} else {
				at.offer += " In `handoff_complete`, set `commit` to the commit you read."
			}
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

const mergeBranchInputs = " Fetch the input commits from origin. Merge each listed commit the branch does not contain, including any marked `work:`. Resolve conflicts on this branch and push the result."
const keepFirstInput = " Read each ref once. Use the same first input commit for `--from` and the merge."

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
