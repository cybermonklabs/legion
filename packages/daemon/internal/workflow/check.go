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

// CheckLookBound bounds every look of a production check: a check_look row due this long after
// the look's wake ends a look nobody reported (checkLookEnded). A look that began before the end
// of the project's latest pause counts it instead from the later of that end and its role's last
// ready, and counts nothing while that role's launch is still coming up: its row, due earlier,
// waits until then (internal/daemon's lookBoundAfterPause). A first look publishes to the deploy
// role and reports pending in minutes; a woken look that drives the change in production is one
// agent turn, and the longest production checks measured ran within an hour. Without a bound a
// silent checking agent keeps its pod for the whole of the check's bound, the cost the check after
// the close exists to remove.
const CheckLookBound = 2 * time.Hour

// CheckWakeFloor is the soonest a look may follow the report that named it: a wake named less
// than this far ahead is moved out to it (clampWake). A look costs an agent turn, and a pod launch
// where the idle release has taken the checker's pod since the report; a checker still live
// between looks takes the look in its running session. So a report naming its own moment would
// spend them faster than a look takes to start.
const CheckWakeFloor = time.Minute

// The causes a look is woken by: what the check's record names as its last wake, and what the
// check task tells the checking agent woke it.
const (
	wakeMerge  = "merge"
	wakeBound  = "bound"
	wakeNamed  = "check wake"
	wakeResult = "result"
	wakeRead   = "read"
)

// checkRole is Config.ProductionCheckRole read in one place, so no two sites can disagree on who
// a check is for.
func (e *Engine) checkRole() claim.Role { return e.cfg.ProductionCheckRole }

// openCheck opens issue's production check on its merge and starts its first look: the record
// (record.ProductionCheck, bound at the project's ProductionCheckBound from now, carrying the role
// that works it and the issue's generation, as Generation and as OpenedGeneration: the run the
// check belongs to (record.CheckGeneration), which tells a later leave whether the issue ran again
// since (ranAgain), the task whose merge it reads, and the claim assigned to its looks),
// the check_bound row due at its bound,
// then the look (startLook). A project whose `production_check` is off has no role to work a check
// (checkRole), and opens nothing at all: no record, no bound row and no look, only the line saying
// it had nothing to check.
// wake is only how the open is logged: a lingering tree's member has its claims suspended,
// so the look's start row is a wake of the checking role's claim, where a running tree's is a task
// handed to that role's live session; the rows are the same, since the start resumes either.
// merge is the taken task's merge, or a merge that an issue's close read or leave
// recovers from its records, including a later merge that carried a stacked branch.
// Each generation keeps one check per merge: a check that stands for the merge (checkStands) is
// passed over. Other checks of this generation stay open; earlier runs' open checks close as not
// run and keep their rows (closeEarlierChecks). The opening is truncated to Postgres's
// microsecond precision. If that microsecond is occupied, take the next free one.
func (e *Engine) openCheck(ctx context.Context, tx pgx.Tx, issue record.Issue, merge record.Merge, wake bool) error {
	return e.openTaskCheck(ctx, tx, issue, "", merge, wake)
}

func (e *Engine) openTaskCheck(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, merge record.Merge, wake bool) error {
	return e.openCheckWithSeq(ctx, tx, issue, task, merge, wake, 0, wakeMerge, merge.SHA)
}

func (e *Engine) openTakenMergeCheck(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest, wake bool) error {
	if e.checkRole() == "" {
		return nil
	}
	members, err := e.treeMembers(ctx, tx, s.issue)
	if err != nil || len(record.OpenBeneath(s.issue, members)) != 0 {
		return err
	}
	return e.openTaskCheck(ctx, tx, s.issue, s.pullRequestTask(), e.mergeOf(s.issue, pr), wake)
}

// openCheckWithSeq is openCheck for an opening a recorded result asks (reassessAfterResult): seq,
// the result's event sequence, is kept as the check's RelookSeq, so a redelivery of that result
// opens no second look, and cause and detail are the first look's wake as startLook tells it.
// openCheck opens with seq 0 and the merge as that wake.
func (e *Engine) openCheckWithSeq(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, merge record.Merge, wake bool, seq int64, cause, detail string) error {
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
		// The rows are oldest first, so an opening before now can never collide again.
		if existing.OpenedAt.After(now) {
			break
		}
		if now.Equal(existing.OpenedAt) {
			now = now.Add(time.Microsecond)
		}
	}
	if task == "" {
		task, err = e.mergingTask(ctx, tx, issue)
		if err != nil {
			return err
		}
	}
	check := record.ProductionCheck{
		Issue: issue.Key, Project: issue.Project, Tree: issue.Tree, Repo: merge.Repo, Number: merge.Number, MergeSHA: merge.SHA,
		OpenedAt: now, BoundAt: now.Add(e.cfg.ProductionCheckBound), Role: role, Generation: issue.Generation, OpenedGeneration: issue.Generation,
		Task: task, RelookSeq: seq,
	}
	if seq == 0 {
		check.Worker, err = e.productionCheckWorker(ctx, tx, issue, check, checks)
		if err != nil {
			return err
		}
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

// closeOpenChecksBefore closes as not run each open check of issue of a run before generation
// (closeEarlierChecks), naming replacedBy, the merge commit that replaced them, "" for none: the
// checks of the run the issue left, at its next change (StartNextChange). It retires no claim the
// new run can use.
func (e *Engine) closeOpenChecksBefore(ctx context.Context, tx pgx.Tx, issue string, generation uint64, replacedBy string) error {
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue)
	if err != nil {
		return err
	}
	return e.closeEarlierChecks(ctx, tx, checks, generation, replacedBy)
}

// closeEarlierChecks closes as not run each open check of checks that belongs to a run before
// generation (ofRunBefore), naming replacedBy, the merge commit that replaced it, "" for none. A
// check of this generation stays open, so the checks of two merges of one run stand side by side.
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

// checkNamedOrNewest is the check a fact names for a report, a claim failure or a whole-check
// bound: the check opened at openedAt, and for an older fact that names no opening, the issue's
// newest check, the one check the release before kept, as that release read it.
func (e *Engine) checkNamedOrNewest(ctx context.Context, tx pgx.Tx, issue string, openedAt time.Time) (*record.ProductionCheck, error) {
	if openedAt.IsZero() {
		return e.store.NewestProductionCheck(ctx, tx, issue)
	}
	return e.store.ProductionCheckAt(ctx, tx, issue, openedAt)
}

// mergeOf is the merge a merged issue's check reads of pr, a merged pull request of its set: the
// merge snapshot on the issue's row where it names pr (the same repository, under the configured
// renames, and number), which keeps the merge as its own report gave it, and pr's row otherwise:
// where the issue merged before the snapshot was kept, and where the snapshot names another merge
// of the set, or an earlier run's (dispatch://INFRA-5910 D6), so the check is always pr's.
func (e *Engine) mergeOf(issue record.Issue, pr record.PullRequest) record.Merge {
	if issue.Merge.Merged() && issue.Merge.Number == pr.Number && e.sameRepository(issue.Merge.Repo, pr.Repo) {
		return issue.Merge
	}
	return pr.MergeSnapshot()
}

// carriedMerge is the merge a check reads where carrier is the merged pull request whose merge
// carries issue's change into a base that is not another issue's branch, the default branch or a
// base of the project's own (stackedCheckPath.carrier): the issue's merge of carrier (mergeOf)
// where carrier is a pull request of the issue's set, the issue's own included, which merged into
// such a base, and carrier's merge where a later merge of a base the issue merged into carried it
// there.
func (e *Engine) carriedMerge(issue record.Issue, carrier record.PullRequest) record.Merge {
	if carrier.Issue == issue.Key {
		return e.mergeOf(issue, carrier)
	}
	return carrier.MergeSnapshot()
}

// checksMerge says whether check is the check of merge: the same pull request of the same
// repository, at the same merge commit where both name one. A check opened before the merge commit
// was recorded names none, and is that pull request's merge's.
func (e *Engine) checksMerge(check record.ProductionCheck, merge record.Merge) bool {
	return e.sameRepository(check.Repo, merge.Repo) && check.Number == merge.Number &&
		(check.MergeSHA == "" || merge.SHA == "" || check.MergeSHA == merge.SHA)
}

// checkStands says whether check stands for merge, so an opening of issue's check on that merge
// passes over it (openCheck, openChecksInVerifying) and a leave reads that merge's check as had
// (podFree). In verifying and during an open next change, only a check of this generation and
// merge stands (record.ProductionCheck.CountsFor). An unknown legacy generation must not suppress
// the new assessment. Outside those states, a check of the merge an older release opened with
// no generation stands too (checkOfMerge), so a done child set done again opens no second check.
func (e *Engine) checkStands(issue record.Issue, check record.ProductionCheck, merge record.Merge) bool {
	if issue.Phase == phase.Verifying || record.OnNextChange(issue) {
		return check.CountsFor(issue.Generation, merge)
	}
	return e.checkOfMerge(check, issue.Generation, merge)
}

// checkOfMerge says whether check is the check of merge (checksMerge) of run generation, or of no
// run: record.CheckGeneration 0, a check an older binary opened that no boot gave a generation. It
// is checkStands's rule where no close waits on the production term; in verifying the term's own
// rule decides (record.ProductionCheck.CountsFor).
func (e *Engine) checkOfMerge(check record.ProductionCheck, generation uint64, merge record.Merge) bool {
	opened := record.CheckGeneration(check)
	return (opened == 0 || opened == generation) && e.checksMerge(check, merge)
}

// mergingTask is the task whose merge a production check of issue's run reads, which openCheck
// records on the check and the leave reads before it opens one: the plan's one task that merges by
// itself (record.StoredPlan.MergingTasks), "" for a run with no plan rows, whose one task needs no
// name, and "" where several tasks of the plan merge.
func (e *Engine) mergingTask(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return "", err
	}
	if merging := stored.MergingTasks(); len(merging) == 1 {
		return merging[0], nil
	}
	return "", nil
}

// checkWorker is the claim of check's checking worker, by the one rule of which claim works a
// check's looks (record.CheckWorker), which the outbox's bound of a look a pause held reads too.
// The workflow reads it for the looks' start, retirement and close (checkWorkerNamed), the boot's
// read of the look task that claim holds (lookTaskGivesAnotherID), the claim failure that ends a
// look (checksOn), the claim a retro (retroHoldsCheck, stopIssueAfterRetro), a leave and a linger
// (beginLinger) spare for the check, and the one claim a wake between looks reaches (CheckWakeOf).
func checkWorker(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, check record.ProductionCheck) (claim.Token, error) {
	return record.CheckWorker(ctx, store, tx, issue.Key, issue.Project, check)
}

// checkWorkerNamed is the claim a supervise row for check's checking worker names: checkWorker's,
// none where that is the role's own token (record.SuperviseClaimNamed) or where the key names no
// claim.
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

// checksOn says whether named, a claim of check's role as a fact names it (claimOf: the role's own
// token where it names none), is the claim check's looks run on (checkWorker).
func (e *Engine) checksOn(ctx context.Context, tx pgx.Tx, issue record.Issue, check record.ProductionCheck, named claim.Token) (bool, error) {
	of, err := claimOf(issue, check.Role, named)
	if err != nil {
		return false, err
	}
	worker, err := checkWorker(ctx, e.store, tx, issue, check)
	return err == nil && worker == of, err
}

// ofRunBefore says whether check belongs to a run before generation: its record.CheckGeneration is
// below it. A check with none (record.CheckGeneration 0) is one an older binary opened that the boot
// has not given a generation (RepairOpenChecks' OpenedGeneration); it reads as of no earlier run, so
// no close of an earlier run's checks takes it.
func ofRunBefore(check record.ProductionCheck, generation uint64) bool {
	opened := record.CheckGeneration(check)
	return opened != 0 && opened < generation
}

// ranAgain says whether issue moved to a new run after check's run (ofRunBefore).
func ranAgain(issue record.Issue, check record.ProductionCheck) bool {
	return ofRunBefore(check, issue.Generation)
}

// closeEarlierCheck closes as not run, naming the issue's merge commit, each open check of an
// earlier run (ofRunBefore) and each assessment a corrective merge replaced
// (record.ProductionCheck.ReplacedAssessment), when the issue's merge enters verifying (mergedEntry,
// reenterVerifying). Ordinary checks of this generation stay open, so the checks of two merges of
// one run stand side by side.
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

// earlierRunsOpenChecks is each open check of issue of an earlier run (ranAgain). The new run's
// merge can replace them. If the new run leaves without opening a replacement check,
// closeCheckOfARunThatLeft closes them as not run. A merge into another issue's branch
// (record.PullRequest.MergedIntoIssueBase) replaces them at the leave only where a later merge
// already carried the change out of other issues' branches (checkPathsAtClose).
func (e *Engine) earlierRunsOpenChecks(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.ProductionCheck, error) {
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(checks, func(check record.ProductionCheck) bool { return !ranAgain(issue, check) }), nil
}

// startLook starts the next look of issue's check, woken by cause with detail, last marking the
// bound's look: the record counts the look open from now with that wake and no wake standing —
// the row this look starts from is spent, and only a pending report names the next one — and
// holds the look's own look id (giveLookID). The check's role (record.ProductionCheck.Role, the
// role the check opened with, never the setting as it stands now) is started on the check task
// (lookStart), the one text that gives the role that id. That task lists each check the look runs
// from the issue's newest read of its checks, or says why that read is not usable, and then a
// fresh read is asked for (lookChecks). A check_look row due at the look bound, naming the check
// and the look, ends the look should nobody report it. The log line names the look by its number
// alone: no line carries the id or the task (R3 of dispatch://INFRA-3518).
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

// lookChecks answers the checks a normal look runs, why the read is unusable (lookChecksOf),
// and the production target. The target stays at check.MergeSHA unless the same recorded merge,
// generation and repository have a counted read begun after the newest verifying entry
// (storedWaitOf). It reuses the decoded answer, including checks owned by CI, to select that target.
// An unusable read asks for a fresh one in tx (askCloseRead, which keeps one waiting row for the
// issue), so the checks are read again for the next look and the close of an issue in verifying.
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
	// CountsFor binds the generation and merge SHA, but ancestry also needs the same repository.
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

// lookChecksOf is each check a look runs (D5), from read, the issue's newest read of its checks:
// each check block of its answer that the look runs (lookRunsCheck). unread is "" for an answer
// that decodes, whether it lists such a check or none, and otherwise its cause (noReadCause,
// readFailedCause or undecodedReadCause). The store holds no read with neither an answer nor a
// failure (record.Postgres.PutCheckRead), so an empty answer does not decode.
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

// lookRunsCheck says whether block is a check a production look runs: its when is after_merge or
// default_branch and it names no ci_check.
func lookRunsCheck(block *dispatch.CheckBlock) bool {
	return (block.When == dispatch.CheckAfterMerge || block.When == dispatch.CheckDefaultBranch) && block.CICheck == ""
}

// giveLookID gives check's current look a look id of its own (record.ProductionCheck.LookID:
// crypto/rand's Text, 26 base32 characters, 130 bits, made afresh for each look and never derived
// from the check's OpenedAt, which every state shows) with the look and the check instance it was
// made for (LookIDLook, LookIDOpenedAt), so CurrentLookID names it. startLook gives each look it
// starts one, and the boot gives a new one to each open look that RepairOpenChecks names.
func giveLookID(check *record.ProductionCheck) {
	check.LookID, check.LookIDLook, check.LookIDOpenedAt = rand.Text(), check.Looks, check.OpenedAt
}

// lookStart is the start row of check's current look: a start of the check's role with no phase,
// fenced on the check, its look and the look's id (record.SuperviseRequest.CheckLook,
// CheckOpenedAt and LookID) rather than on the generation, stamped with the generation the issue
// holds as the delivery's run (record.Issue.GenerationOf), and carrying the check task of that look
// from the record's last wake (LastWakeKind, LastWakeDetail), its last mark (Last), each check the
// look runs, why the read is not usable and its production target (lookChecks). The look's start,
// retirement and close address the claim recorded at the check's generation (checkWorkerNamed).
func (e *Engine) lookStart(ctx context.Context, tx pgx.Tx, issue record.Issue, check record.ProductionCheck, checks []dispatch.CheckBlock, unread, target string) (record.SuperviseRequest, error) {
	named, err := e.checkWorkerNamed(ctx, tx, issue, check)
	if err != nil {
		return record.SuperviseRequest{}, err
	}
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role, Claim: named,
		Generation: issue.GenerationOf("start", check.Role), CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.LookID,
		Task: checkTask(issue, check, check.LookID, check.LastWakeKind, check.LastWakeDetail, check.Last, checks, unread, target)}, nil
}

// checkTaskLead opens every check task: a resumed session tells the check from its last phase
// task by this line (the phase tasks open with their `Working copy:` line), and a test pins it.
const checkTaskLead = "Production check of "

// checkTask is what the check's role is told at a look of an issue's production check, which runs
// after its merge while its close waits for the checks of its goal. The session it reaches may be
// fresh — a woken pod after a lost volume — so the text stands on its own: the issue, the
// repository, the pull request, the merge commit, the look and what woke it (wokenBy), the moment
// the check opened, which the report names, whether it is the last, on a line of its own the
// look's id (lookID, the id startLook made for this look: record.ProductionCheck.LookID), which the
// report gives back beside check_opened_at (intake.LookIDLine), and each check the look runs
// (checks, lookChecks) with the commit its result is recorded at (D5, fact 8 of the shared
// contract). Where the issue's newest read of its checks is not usable, unread is why (lookChecks:
// none stored, a read that failed, or an answer that does not decode), and "" otherwise. The task
// then names that cause in place of the checks, says the daemon asked for a fresh read, and tells
// the role to read the checks with dispatch results, run each check a look runs and record each
// result at its commit (resultCommit). It never says such a read names no check, which it says
// only of a decoded read that lists none. A reassessment's task also names each carried production
// failure it assesses (record.ProductionCheck.ReassessmentReasons), with its id, its report time
// and its text. A fail starts a next change for an ordinary check and leaves a reassessment's
// next change open. A pending on the last look closes the check as not run. Each sentence the
// task writes itself holds at most 25 words and no semicolon: the bound does not hold for what it
// quotes verbatim, the issue's title, a wake's detail, a carried failure's text or a failed read's
// diagnostic.
//
// target is the merge production must carry and the unscoped after_merge result basis; ""
// keeps the recorded merge. Unscoped default_branch results still use the recorded merge.
// Scoped checks use their own repository's applicable merge. The production check's identity
// and the recorded pull request and merge named in the task stay unchanged.
//
// For an issue whose spec is a view on an ancestor's requirements, the line after the first says
// so (viewSentence), as every phase task of the issue does. This text is the one place the look
// id reaches the role (R3 of dispatch://INFRA-3518): the id is a secret, so no log line carries
// the text.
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
			"The session stays reachable between looks until ordinary idle release stops its process and frees its pod. " +
			"A message resumes the same saved session after release, without starting a look. " +
			"Your next look gives it a task naming the summary you gave as what woke it.")
	}
	text.WriteString(" Wait for nothing in this session: end the turn with the report.")
	return text.String()
}

// lookResultBasis is the merge commit block's result must hold at a look of the check of merge
// whose production target is target (checkTask): an after_merge check's is the target and every
// other check's the recorded merge, while a check of another repository (CIRepo) takes that
// repository's applicable merge from Dispatch's branch basis, "" where Dispatch names none.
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
		return "a commit of the merge's branch that holds merge commit " + merge
	}
}

// wokenBy names what woke a look, as the check task says it after "woken by".
func wokenBy(cause, detail string) string {
	switch cause {
	case wakeMerge:
		return "the merge"
	case wakeBound:
		return "the bound: " + detail
	case wakeNamed:
		// The wake's detail follows the dash as a sentence of its own, so the text before the dash
		// names who named the wake rather than what it says.
		return "the wake named at the last look — " + detail
	case wakeResult:
		return "a result of check " + detail
	case wakeRead:
		return "a read of the checks " + detail
	default:
		return cause + " " + detail
	}
}

// boundText is the check's bound as the bound's look is told it, in the words a sentence says it
// in, since an agent reads the look's task: one day as "1 day", any other whole number of days as
// "<n> days", and every other bound through timewords.Words ("36 hours", "60 minutes", "90
// minutes"), since production_check_hours takes a decimal number of hours.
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

// checkReported records the checking agent's report on a look (intake.CheckReport). A report that
// finds no open check at the opening it names (checkNamedOrNewest, as a bound and a claim failure
// read the check they name) is refused (CHECK_NOT_OPEN): no check at that opening, or one closed
// since. So is one naming a look that is not the check's current one (CHECK_LOOK_NOT_OPEN: the
// report is of an earlier look), and one carrying no verdict of pass, pending or fail
// (CHECK_VERDICT_REQUIRED). The route reads the check, holds the report's look id to the current
// look and sends that look and the check's OpenedAt (api's checkReport), so these refusals answer a
// report whose check closed, or whose look a new look overtook, between the route's read and this
// transaction: such a report is never recorded on another check or on the look after it.
// CHECK_LOOK_NOT_OPEN says that a report gives check_opened_at and look_id from the task of its
// look, in the route's own words for that rule (intake.LookIDRule); CHECK_NOT_OPEN names that rule
// with the current look of another open check only where one is open (intake.AnotherCheckOpen);
// CHECK_VERDICT_REQUIRED names the verdicts alone. None of them holds a look id. The route always
// sets the fact's OpenedAt: an older daemon applied its own reports, which carried none, in the
// transaction of their request, so no fact that names no opening waits to be applied
// here.
//
// The look ends: pass closes the check as recorded and fail as a defect (markCheckClosed, then the
// end of the role's part in it, checkClosed), a fail's reason of a next change recorded between
// the two (productionFail), so a change it starts finds the check closed; and pending
// ends the look as one with nothing to show (endLookPending), named for the next look at the time
// the report carries (intake.CheckReport.WakeAt, which the route holds a pending to), clamped
// into the record with the look's close, and the summary as its reason, which the route requires
// of every report (api.handoffComplete, before it reaches its checkReport). A pending that names
// no time is woken as a look nobody reported is, a look bound out, so the check is never left with
// no row to wake it. A report of any verdict ends the role's run of failed looks
// (record.ProductionCheck.FailedLooks): the role came up, so a later failure of its claim is named
// a look bound out again (failedLookRetry). The report ends the look's task too, as served: its
// retirement is queued marked reported (retireLook), and a pass or a fail queues the close's own
// beside it (markCheckClosed), which leaves the claim as the reported one does in either order.
// A report that carries a result floor (intake.CheckReport.ResultFloor) raises the check's floor
// to it, in the write that ends the look, so the close and the floor land together; one that
// carries none leaves the floor.
//
// How the current look ended does not matter: a report of it counts while the check is open,
// however that look ended — its bound came due, a hold of the operator's or the controller's met
// its start, or the checking role's claim failed in it (the phase-workflow spec's rule R12). The
// checking agent drove the change in production and its answer is the fact; refusing it threw that
// away and left the check to close as not run. A report refused here leaves its event unmarked, so
// the agent's next send of it applies (intake's ApplyFact).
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
	// The check closes before a fail's reason can start the next change (productionFail), so the
	// start finds it closed and closes it no second time, as not run (StartNextChange), and the end
	// of the role's part reads the issue as that start leaves it.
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

// judgeCheckIssue judges the check's issue in verifying or during its open next change.
// Pending assessments update the wait but cannot resolve a carried production failure.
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

// productionFail is a production check's fail on an issue in verifying (D6): a reason of the next
// change, of kind production, carrying the report's summary, and the next change it starts where
// that change's moment has come (startChangeIfDue, StartNextChange). The look's task sends the
// defect to no controller. A fail on an issue that does not wait in verifying records the check's
// outcome alone, as it did.
func (e *Engine) productionFail(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, summary string) error {
	issue, err := e.store.Issue(ctx, tx, check.Issue)
	if err != nil || issue == nil || !InWorkflow(*issue) || issue.Generation != check.Generation {
		return err
	}
	early := issue.Phase != phase.Verifying
	if early {
		merged, err := e.hasEarlyMerge(ctx, tx, *issue, check.Task)
		if err != nil || check.Task == "" || !merged {
			return err
		}
	}
	id, err := e.store.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: issue.Generation, Kind: record.DefectKindProduction,
		Text: summary, Role: check.Role, Head: check.MergeSHA, ReportedAt: e.now()})
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a production check's fail is a reason of the next change", "issue", issue.Key,
		"generation", issue.Generation, "mergeCommit", check.MergeSHA, "defect", id)
	if early {
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "defect-reported", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
			"The production check after the merge of task %s reported defect %d of %s at %s. It waits until the other tasks finish.",
			check.Task, id, issue.Key, check.MergeSHA)}); err != nil {
			return err
		}
		return e.rememberEarlyCheckWait(ctx, tx, *issue, nil)
	}
	_, err = e.startChangeIfDue(ctx, tx, issue.Key)
	return err
}

// endLook ends the open look of a check nobody reported — its bound came due, the outbox met a
// suspension of the operator's or the controller's held over its start (checkLookEnded, which
// names the next look a look bound out, lookRetry), or its checking role's claim failed in it
// (endFailedLook) — as a report of pending would (endLookPending), and names the next look at at,
// clamped (clampWake), the retry with cause as its reason. cause is why, for the log too. The
// look's task ends with the look, unreported (retireLook), so no send, ready or resume of the
// checking role's claim carries it after this. The last look's end closes the check
// (endLookPending), whose close queues that same row (markCheckClosed), so endLook queues it only
// for a look before the last. The close of an issue that waits in verifying is judged again
// (judgeCheckIssue), as after a pending report, so its stored wait shows that next look at once.
func (e *Engine) endLook(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, cause string, at time.Time) error {
	check.LookOpen = false
	check.WakeAt = e.clampWake(*check, at)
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
	if err := e.endLookPending(ctx, tx, check, "the retry of a look nobody reported: "+cause); err != nil {
		return err
	}
	return e.judgeCheckIssue(ctx, tx, check.Issue)
}

// endFailedLook ends the open look whose checking role's claim failed in it (endLook) and counts
// it a failed look (record.ProductionCheck.FailedLooks), so the next look is named the backoff out
// (failedLookRetry) rather than a look bound: the circuit breaker's open state, after which that
// look retries the claim with one attempt left of the budget its failure spent (the daemon's
// outbox, supervise.RequestRetry.OneAttemptLeft).
func (e *Engine) endFailedLook(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck) error {
	check.FailedLooks++
	return e.endLook(ctx, tx, check, failedLookCause(check.FailedLooks), e.failedLookRetry(*check))
}

// failedLookCause is the cause a look whose checking role's claim failed ends with, the failedth
// such look in a row.
func failedLookCause(failed int) string {
	if failed <= 1 {
		return "claim failed"
	}
	return fmt.Sprintf("claim failed, %d looks in a row", failed)
}

// failedLookRetry is when the look after a failed one is due (record.ProductionCheck.FailedLooks,
// the looks in a row whose checking role's claim failed): a look bound from now for the first,
// doubled for each failed look in a row before it — 2 h, 4 h, 8 h and so on — and back to a look
// bound once a look is reported (checkReported). The doubling stops once the wait reaches the
// check's bound, which clampWake then turns into no wake at all, since the bound's own row starts
// the last look. It is the half-open circuit breaker's growing wait: a role that cannot start is
// tried once at each of these looks rather than at every look bound until the check's bound.
func (e *Engine) failedLookRetry(check record.ProductionCheck) time.Time {
	wait := CheckLookBound
	for failed := 1; failed < check.FailedLooks && e.now().Add(wait).Before(check.BoundAt); failed++ {
		wait *= 2
	}
	return e.now().Add(wait)
}

// failedBetweenLooks counts a failure of the checking role's claim after its look ended, with no
// look open, as a failed look (record.ProductionCheck.FailedLooks): the look before it ended at its
// bound or on a report while the claim was still failing its way through a budget, and its role
// never came up. The next look is then named the backoff out from this failure (failedLookRetry),
// as a failure inside a look names it, unless the wake standing falls later still — a pending
// report's own time — which stays, so the failure only ever puts the next look later. A moved wake
// is a new check_wake row (nameWake), and the row the look's end queued comes due to find the
// check no longer records its wake and starts nothing (checkWakeDue). A row a release before
// check_wake rows carried their wake queued names none and cannot be fenced so, and would start the
// next look at the time the moved wake replaced: it is dropped with the move
// (record.Store.DropUnfencedCheckWakes). No wake standing stays no
// wake: the bound's own row starts the last look. The look the wake starts retries the claim with
// one attempt left (the daemon's outbox), so the next failure is named a longer backoff out. A
// moved wake has the close of an issue in verifying judged again (judgeCheckIssue), so its stored
// wait shows the moved look at once.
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

// checkRoleFailedReason is what a worker-died of the checking role's failed claim says after the
// look it names (claimFailed): how the claim ended — the supervisor's sentence, then the pod's end
// or the first line of the runtime's account of the death (deathReason) — the cause word the
// failure carries, and what the check does next, from check as the failure left it. That is the
// look that retries the claim and when, or the check's bound where no wake stands before it, and
// whether that retry has one attempt left of the budget the failure spent (the daemon's outbox,
// supervise.RequestRetry.OneAttemptLeft) or starts a fresh run, the failure having spent none; or,
// once the check's last look lost its role, that the check closed as not run. The count of failed
// looks in a row closes it, which is what the backoff doubles by (failedLookRetry).
func checkRoleFailedReason(fact intake.ClaimFailed, check record.ProductionCheck) string {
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
	case check.WakeAt != nil:
		next = fmt.Sprintf("look %d retries the claim at %s %s", check.Looks+1, check.WakeAt.UTC().Format(time.RFC3339), how)
	default:
		next = fmt.Sprintf("the check's last look retries the claim at its bound, %s, %s", check.BoundAt.UTC().Format(time.RFC3339), how)
	}
	return fmt.Sprintf("%s; %s (failed looks in a row: %d)", said, next, check.FailedLooks)
}

// endLookPending is what follows a look that ended pending, reported so or with no report
// (endLook). A look before the last pends a merge production does not carry yet, or carries with a
// requirement only the deploy can show still unobserved. The last look's task gives pending only
// for an issue with no such requirement. The last look, reported pending or not reported, closes
// the check as not run. Every other look names when the check is next looked at (nameWake: the
// clamped wake the record already carries, with reason as what wakes it), which is the one thing
// that starts the look after this one — nothing else reads production any more. Ending a look
// retires its task, not its session. The checking role remains live and messageable between
// looks. Ordinary idle release keeps a verifying issue's pod; once the issue leaves verifying,
// the release can free unused compute after checking the workspace and other roles' activity.
func (e *Engine) endLookPending(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, reason string) error {
	if check.Last {
		return e.closeCheck(ctx, tx, check, record.CheckNotRun)
	}
	return e.nameWake(ctx, tx, check, reason)
}

// clampWake is when check's next look is due from a wake named at at, and nil for one that names
// no row at all. Three rules, and one helper for them so that no caller can hold a different set:
// a time less than CheckWakeFloor after now is moved out to that floor, a time at or past the
// check's own bound names nothing, since the check's bound row already stands and starts its last
// look, and the time is cut to the microsecond, Postgres's timestamptz precision, so the wake the
// record returns on every later read equals the one its check_wake row carries (nameWake,
// checkWakeDue).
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

// lookRetry is a look bound out from now: when a check is looked at again after a look nobody
// reported, and when a pending report that named no time of its own is looked at next.
func (e *Engine) lookRetry() time.Time { return e.now().Add(CheckLookBound) }

// nameWake queues the one row that starts check's next look: a check_wake row
// (record.CheckWakeDue) due at the clamped moment the record already carries (clampWake, written
// with the look's close), carrying the look the wake was named at, the check instance it was
// named for, that moment, and reason, which the look it starts is woken by. A wake at or past the
// check's bound is no wake: WakeAt is unset and no row is written, so the record holds whichever
// row stands and nothing else.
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

// closeCheck closes the check with outcome (markCheckClosed) and ends the checking role's part in it
// (checkClosed). A report closes the check in the same two steps, with a fail's reason of a next
// change recorded between them (checkReported).
func (e *Engine) closeCheck(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, outcome record.CheckOutcome) error {
	if err := e.markCheckClosed(ctx, tx, check, outcome, ""); err != nil {
		return err
	}
	return e.checkClosed(ctx, tx, check, outcome)
}

// checkClosed ends the checking role's work after the check has closed. Its close (issue_close)
// reaches the assigned claim. That claim stays live if it serves a retro or another open check,
// including between looks. An unused pod is eligible for ordinary idle release only outside
// verifying. A new run keeps its claims and pod. A verifying issue asks for a new read and owes the
// close-wait-no-result judgement to the first usable read after the production check closes
// (closeNoResultAtRead), since the newest stored read may predate a pass recorded at
// close. The close keeps what that judgement reads (record.OwedClose) on the check's list of the
// closes it owes, with the entry into verifying it was made in, so a further look that reopens
// the check before that read leaves the judgement owed. A tree past its linger can close after its
// last blocking check ends.
//
// A verifying member of a tree inside its linger also has its Sandbox suspended here, where this
// close stops the last claim that works in its pod: no production check of it is still open, whose
// close does it, and no retro of it is open, whose end does it (finishRetroAfterClose). The linger
// stopped every claim of the member but the ones it spared, this check's worker among them, and
// queued no suspension of a pod it spared a claim in (beginLinger). In a running tree the member's
// own close takes the pod, or the idle passes do, but in a lingering tree a member that stays in
// verifying, after a fail, a check closed as not run, or a pass beside a check that has none,
// closes no further, and no idle pass lists a member of a lingering tree whose claims have all
// stopped. Past the linger the tree's close, which the check's close re-arms below, takes the pod.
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
	worker, err := checkWorker(ctx, e.store, tx, issue, *check)
	if err != nil {
		return err
	}
	stillChecks := false
	for _, other := range openChecks {
		if other.Role != check.Role {
			continue
		}
		assigned, err := checkWorker(ctx, e.store, tx, issue, other)
		if err != nil {
			return err
		}
		if stillChecks = worker == assigned; stillChecks {
			break
		}
	}
	retro, err := e.retroHoldsCheck(ctx, tx, issue, *check)
	if err != nil {
		return err
	}
	if !retro && !stillChecks {
		named, err := e.checkWorkerNamed(ctx, tx, issue, *check)
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "issue_close", Tree: issue.Tree, Role: check.Role, Claim: named,
			Generation: issue.Generation, Reason: fmt.Sprintf("%s's production check closed as %s", issue.Key, outcome)}); err != nil {
			return err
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
			retros, err := e.store.OpenTaskRetrosOfIssue(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			if len(retros) == 0 {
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

// checkerRetirementStands reports whether the worker has a close after its last
// start, or already retired. A newer queued start supersedes that retirement.
func checkerRetirementStands(run record.RoleRun) bool {
	var lastStart int64
	var closed bool
	if run.Claim != nil {
		lastStart = run.Claim.LastStartRow
		closed = run.Claim.State == supervise.StateRetired
	}
	for _, row := range run.Queued {
		if row.ID <= lastStart {
			continue
		}
		switch row.Request.Op {
		case "start":
			closed = false
		case "issue_close":
			closed = true
		}
	}
	return closed
}

// markCheckClosed writes the check closed now with outcome, its look closed with it, ends the
// task of that look (retireLook, unreported: a report's own end, when a report closed it, is
// checkReported's), and logs the close with the issue and the merge commit, and with replacedBy,
// the merge commit of the later merge whose check replaces it (openCheck, closeEarlierCheck),
// where one does: "" for every other close. It closes no claim and suspends nothing, which is what
// a replacement or a run's leave without a replacement check needs (openCheck, closeEarlierCheck,
// leave). Every other close adds the end of the checking role's part in the check (checkClosed),
// through closeCheck or, for a report, checkReported itself.
func (e *Engine) markCheckClosed(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, outcome record.CheckOutcome, replacedBy string) error {
	now := e.now()
	check.ClosedAt, check.Outcome, check.LookOpen = &now, outcome, false
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return err
	}
	if err := e.retireLook(ctx, tx, *check, false, ""); err != nil {
		return err
	}
	args := []any{"issue", check.Issue, "mergeCommit", check.MergeSHA, "outcome", outcome, "looks", check.Looks}
	if replacedBy != "" {
		args = append(args, "replacedBy", replacedBy)
	}
	e.logOnCommit(ctx, "workflow: production check closed", args...)
	return nil
}

// retireLook queues the end of the task of check's current look (record.SuperviseRequest, op
// retire_look: the check's role, its look and the check instance) in the transaction that ends
// that task: a report of the look (checkReported, reported true), a look before the last that
// ends with no report (endLook), a close of the check (markCheckClosed, the last look's end with
// no report among them), and an issue that runs again with its check open (RetireOpenLook: a
// child's re-entry and a root's re-admission). The outbox resolves the row's claim, defaulting to
// its role's own token, and retires the task once its look no longer holds
// (supervise.Machine.RetireLookTask). Every other task stays. reported says
// the look ended with the role's report, so the claim counts that look served and its prompt
// budgets start again. The row names no generation, since an issue that runs again is at a later
// one and its look's task must still end. A check that started no look holds no task to end, and
// queues nothing.
//
// A report supplies the claim that ran its look. An unreported end reads the checking run at the
// check's generation, so a re-entry cannot redirect retirement to a newer run's worker.
func (e *Engine) retireLook(ctx context.Context, tx pgx.Tx, check record.ProductionCheck, reported bool, token claim.Token) error {
	if check.Looks <= 0 {
		return nil
	}
	issue := record.Issue{Key: check.Issue, Project: check.Project}
	var named claim.Token
	var err error
	if check.Worker != "" || token == "" {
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

// RetireOpenLook retires the look tasks of all open checks without closing their rows. Re-entry
// must not deliver the previous run's look task to the worker of the new run.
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

// checkIssue is the check's issue and its tree root as recorded.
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

// checkLookEnded is a look ending with no report (intake.CheckLookEnded: the look's bound, or a
// hold of the operator's or the controller's met by its start; a look whose checking role's claim
// failed is claimFailed's): the look it names, still open, ends as a pending report would
// (endLook). An unknown or closed check, an ended look, and a look the check has left each
// change nothing. A look number alone cannot select another check's look.
func (e *Engine) checkLookEnded(ctx context.Context, tx pgx.Tx, fact intake.CheckLookEnded) (intake.Result, error) {
	check, err := e.store.ProductionCheckAt(ctx, tx, fact.Issue, fact.OpenedAt)
	if err != nil || check == nil || !check.Open() || !check.LookOpen || check.Looks != fact.Look {
		return intake.Result{}, err
	}
	return intake.Result{}, e.endLook(ctx, tx, check, fact.Cause, e.lookRetry())
}

// checkWakeDue is a check's wake coming due (intake.CheckWakeDue, the check_wake row nameWake
// queued at ProductionCheck.WakeAt: the time the checking agent named for itself on a pending
// report, or the retry of a look nobody reported). The next look starts, woken by the row's
// reason. These guards stand before that, and only the last queues the row again:
//
//   - no check at the named opening, or one closed since: the row is spent.
//   - a row of a look the check has left, or one whose look is open already: the bound started
//     the last look, or a report or a retry started another.
//   - a row of a wake the check no longer records: a failure of the checking role's claim
//     between looks named the next look later (failedBetweenLooks), whose own row starts it. A
//     row a release before the field queued names no wake (record.CheckWakeDue.WakeAt) and is
//     not fenced so.
//   - an issue back in the workflow — a root reopened inside its linger, whose implementer now
//     works the new run — keeps the wake rather than dropping it: no look can run while the run
//     holds the issue's claims and its pod, so the row is queued again a look bound out
//     (lookRetry, clamped by clampWake, so no row is ever queued past the check's bound), and a
//     check whose issue re-entered the workflow and closed again on the same merge still holds its
//     agent's wake. The check's own bound closes it where the run's next merge does not
//     (checkBound).
//     A current-generation reassessment of an open next change is exempt (Reassesses): it
//     deliberately runs beside that change and keeps the checking agent's named wake.
//
// The guards that spend a row log why. Requeuing such rows could make an orphan row immortal.
func (e *Engine) checkWakeDue(ctx context.Context, tx pgx.Tx, fact intake.CheckWakeDue) (intake.Result, error) {
	check, err := e.store.ProductionCheckAt(ctx, tx, fact.Issue, fact.OpenedAt)
	if err != nil {
		return intake.Result{}, err
	}
	var why string
	switch {
	case check == nil:
		why = "the row names no recorded production check"
	case !check.Open():
		why = fmt.Sprintf("the check closed as %s", check.Outcome)
	case check.Looks != fact.Look:
		why = fmt.Sprintf("the check is at look %d", check.Looks)
	case check.LookOpen:
		why = fmt.Sprintf("look %d is open", check.Looks)
	case !fact.WakeAt.IsZero() && (check.WakeAt == nil || !check.WakeAt.Equal(fact.WakeAt)):
		why = fmt.Sprintf("the check no longer names the wake at %s", fact.WakeAt.UTC().Format(time.RFC3339))
	}
	if why != "" {
		e.logOnCommit(ctx, "workflow: production check wake starts no look", "issue", fact.Issue, "look", fact.Look,
			"reason", fact.Reason, "why", why)
		return intake.Result{}, nil
	}
	issue, _, err := e.checkIssue(ctx, tx, *check)
	if err != nil {
		return intake.Result{}, err
	}
	if record.RunsAgain(issue) && !check.OfCurrentTaskMerge(issue) && !check.Reassesses(issue) {
		e.logOnCommit(ctx, "workflow: production check wake deferred while its issue runs again", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "look", check.Looks, "phase", issue.Phase, "reason", fact.Reason)
		check.WakeAt = e.clampWake(*check, e.lookRetry())
		if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.nameWake(ctx, tx, check, fact.Reason)
	}
	return intake.Result{}, e.startLook(ctx, tx, issue, check, wakeNamed, fact.Reason, false)
}

// checkBound starts the named check's last look when its whole-check bound comes due.
// A closed check or one whose last look already started changes nothing. An old unnamed row
// still reads the newest check and, if early, defers to that check's own bound. A look open
// at the bound defers it by a look bound so the look's own row can end it first.
// An issue back in the workflow closes the check as not run: no look can use the role while
// it works that run, and the new run's merge opens its own check.
// A retained-merge reassessment of the open next change is exempt and gets its last look normally.
// Otherwise the last look is told the elapsed time at the check's own bound (BoundAt less
// OpenedAt). A settings change does not move that bound. It counts from the read in verifying
// that opened the check (openCheckAtRead), or the merged issue's leave (leave, openChecksIfMerged).
// Both doors come after the merge, and later still if the merge waited on issues beneath it.
// The look is told nothing of why earlier looks were pending. The daemon does not know if
// production lacked the merge or if it still lacked evidence of a requirement after the deploy.
func (e *Engine) checkBound(ctx context.Context, tx pgx.Tx, fact intake.CheckBound) (intake.Result, error) {
	check, err := e.checkNamedOrNewest(ctx, tx, fact.Issue, fact.OpenedAt)
	if err != nil || check == nil || !check.Open() || check.Last {
		return intake.Result{}, err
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
	issue, _, err := e.checkIssue(ctx, tx, *check)
	if err != nil {
		return intake.Result{}, err
	}
	if record.RunsAgain(issue) && !check.OfCurrentTaskMerge(issue) && !check.Reassesses(issue) {
		e.logOnCommit(ctx, "workflow: production check bound came due while its issue runs again", "issue", issue.Key, "mergeCommit", check.MergeSHA, "phase", issue.Phase)
		return intake.Result{}, e.closeCheck(ctx, tx, check, record.CheckNotRun)
	}
	return intake.Result{}, e.startLook(ctx, tx, issue, check, wakeBound,
		fmt.Sprintf("%s since the check opened", boundText(check.BoundAt.Sub(check.OpenedAt))), true)
}
