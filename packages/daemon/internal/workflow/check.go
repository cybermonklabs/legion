package workflow

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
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
// than this far ahead is moved out to it (clampWake). A look costs a pod launch and an agent
// turn, so a report naming its own moment would spend both faster than a look takes to start.
const CheckWakeFloor = time.Minute

// The causes a look is woken by: what the check's record names as its last wake (record
// ProductionCheck.LastWakeKind), and what the check task tells the checking agent woke it.
// wakeRetry is a check_wake row of the retry of a look nobody reported (queuedRetry), which the
// task names as such (CheckLook); the state shows it as a check wake, as it shows every check_wake
// row (record.ProductionCheck.WakeKindShown).
const (
	wakeMerge  = "merge"
	wakeBound  = "bound"
	wakeNamed  = record.WakeNamed
	wakeRetry  = record.WakeRetry
	wakeResult = "result"
	wakeRead   = "read"
)

// checkRole is Config.ProductionCheckRole read in one place, so no two sites can disagree on who
// a check is for.
func (e *Engine) checkRole() claim.Role { return e.cfg.ProductionCheckRole }

// openCheck opens issue's production check on its merge and starts its first look: the record
// (record.ProductionCheck, bound at the project's ProductionCheckBound from now, carrying the role
// that works it and the issue's generation, as Generation and as OpenedGeneration: the run the
// check belongs to (checkGeneration), which tells a later leave whether the issue ran again since
// (ranAgain)), the check_bound row due at that bound,
// then the look (startLook). A project whose `production_check` is off has no role to work a check
// (checkRole), and opens nothing at all: no record, no bound row and no look, only the line saying
// it had nothing to check.
// wake is only how the open is logged: a lingering tree's member has its claims suspended,
// so the look's start row is a wake of the checking role's claim, where a running tree's is a task
// handed to that role's live session; the rows are the same, since the start resumes either.
// merge is the merge of one pull request of the issue's set whose check this is: the snapshot the
// move into verifying wrote (keepMergeOfRun) or another merge of the run, which the read in
// verifying and the end of a next change hand it (openChecksInVerifying), a merge of the run a
// leave reads (mergesOfRun, through carriedMerge), or the later merge that carries a stacked merge
// on (openStackedChecks).
// Each generation keeps one check per merge: a check that stands for the merge (checkStands) is
// passed over. Other checks of this generation stay open; earlier runs' open checks close as not
// run and keep their rows (closeEarlierChecks). The opening is truncated to Postgres's
// microsecond precision. If that microsecond is occupied, take the next free one.
func (e *Engine) openCheck(ctx context.Context, tx pgx.Tx, issue record.Issue, merge record.Merge, wake bool) error {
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
	check := record.ProductionCheck{
		Issue: issue.Key, Project: issue.Project, Tree: issue.Tree, Repo: merge.Repo, Number: merge.Number, MergeSHA: merge.SHA,
		OpenedAt: now, BoundAt: now.Add(e.cfg.ProductionCheckBound).Truncate(time.Microsecond), Role: role, Generation: issue.Generation,
		OpenedGeneration: issue.Generation,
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
	return e.startLook(ctx, tx, issue, &check, wakeMerge, merge.SHA, false)
}

// closeOpenChecksBefore closes as not run each open check of issue of a run before generation
// (closeEarlierChecks), naming replacedBy, the merge commit that replaced them, "" for none: the
// checks of a run the issue has left, at its next change (StartNextChange) or at the new run's
// entry into verifying (closeEarlierCheck). It retires no claim the new run can use.
func (e *Engine) closeOpenChecksBefore(ctx context.Context, tx pgx.Tx, issue string, generation uint64, replacedBy string) error {
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue)
	if err != nil {
		return err
	}
	return e.closeEarlierChecks(ctx, tx, checks, generation, replacedBy)
}

// closeEarlierChecks closes as not run each open check of checks that belongs to a run before
// generation (ofRunBefore), naming replacedBy, the merge commit that replaced it, "" for none. Its
// callers are an opening (openCheck), and a next change's and a new run's entry into verifying
// (closeOpenChecksBefore); a run that left the workflow closes its earlier run's checks in its own
// loop (closeCheckOfARunThatLeft, through earlierRunsOpenChecks). A check of this generation stays
// open, so the checks of two merges of one run stand side by side.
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
// (podFree). Where issue waits in verifying, its close waits on the production term, and only a
// check the term counts stands (record.ProductionCheck.CountsFor): the opening and the term read
// one rule, or a check this rule took and the term did not, one of generation 0 or one that names
// no merge commit, would leave the issue waiting on an opening that nothing makes. Where no close
// waits on the term, as for an issue a leave took out of the workflow, a check of the merge an
// older release opened with no generation stands too (checkOfMerge), so a done child set done
// again opens no second check.
func (e *Engine) checkStands(issue record.Issue, check record.ProductionCheck, merge record.Merge) bool {
	if issue.Phase == phase.Verifying {
		return check.CountsFor(issue.Generation, merge)
	}
	return e.checkOfMerge(check, issue.Generation, merge)
}

// checkOfMerge says whether check is the check of merge (checksMerge) of run generation, or of no
// run: checkGeneration 0, a check an older binary opened that no boot gave a generation. It is
// checkStands's rule where no close waits on the production term; in verifying the term's own
// rule decides (record.ProductionCheck.CountsFor).
func (e *Engine) checkOfMerge(check record.ProductionCheck, generation uint64, merge record.Merge) bool {
	opened := checkGeneration(check)
	return (opened == 0 || opened == generation) && e.checksMerge(check, merge)
}

// checkGeneration is the run the check belongs to: its Generation, and where that is 0, its
// OpenedGeneration, the generation RepairOpenChecks gives an open check that has no Generation.
// It is 0 for a check that has neither.
func checkGeneration(check record.ProductionCheck) uint64 {
	if check.Generation != 0 {
		return check.Generation
	}
	return check.OpenedGeneration
}

// ofRunBefore says whether check belongs to a run before generation: its checkGeneration is below
// it. A check with none (checkGeneration 0) is one an older binary opened that the boot has not
// given a generation (RepairOpenChecks' OpenedGeneration); it reads as of no earlier run, so no
// close of an earlier run's checks takes it.
func ofRunBefore(check record.ProductionCheck, generation uint64) bool {
	opened := checkGeneration(check)
	return opened != 0 && opened < generation
}

// ranAgain says whether issue moved to a new run after check's run (ofRunBefore).
func ranAgain(issue record.Issue, check record.ProductionCheck) bool {
	return ofRunBefore(check, issue.Generation)
}

// closeEarlierCheck closes earlier runs' checks when the new merge enters verifying.
func (e *Engine) closeEarlierCheck(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	return e.closeOpenChecksBefore(ctx, tx, issue.Key, issue.Generation, issue.Merge.SHA)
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
		if read.ReadAt.After(stored.Entered) {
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
	if err := json.Unmarshal(read.Answer, &answer); err != nil {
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
// look runs, why the read is not usable and its production target (checks, unread and target,
// lookChecks). The named claim works the check's role's step (workerNamed); a row of the role's
// own claim names none. The claim may be a second agent's, so the look runs on the agent that
// did the step. Its retirement (retireLook) and the check's close (closeCheck) reach that same
// claim. startLook queues it for each look it starts, and the boot queues it, marked LookReissue,
// as the new task of an open look it gives an id (RepairOpenChecks).
func (e *Engine) lookStart(ctx context.Context, tx pgx.Tx, issue record.Issue, check record.ProductionCheck, checks []dispatch.CheckBlock, unread, target string) (record.SuperviseRequest, error) {
	named, err := e.workerNamed(ctx, tx, issue, check.Role, nil)
	if err != nil {
		return record.SuperviseRequest{}, err
	}
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role, Claim: named,
		Generation: issue.GenerationOf("start", check.Role), CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.LookID,
		Task: checkTask(issue, check, check.LookID, lastWakeCause(check), check.LastWakeDetail, check.Last, checks, unread, target)}, nil
}

// lastWakeCause is the cause check's current look started under, from the record: startLook
// records it as LastWakeKind. A check an earlier release recorded holds a check wake for the retry
// of a look nobody reported too, with no time of a pending report (ReportedAt, which that release
// did not write) and the reason its endLook wrote, the words queuedRetry reads on a row of that
// release: such a wake is the retry. A check wake of this release holds the time of the report
// that named it, so a pending report's summary that opens with those words is no retry.
func lastWakeCause(check record.ProductionCheck) string {
	if check.LastWakeKind == wakeNamed && check.ReportedAt == nil {
		if cause, found := strings.CutPrefix(check.LastWakeDetail, retryOfLook); found && earlierRetryCause(cause) {
			return wakeRetry
		}
	}
	return check.LastWakeKind
}

// retryOfLook opens the reason the daemon writes on the wake that retries a look nobody reported
// (endLook), whose row it marks as a retry (record.CheckWakeDue.Retry). The look that wake starts
// names the rest as why (CheckLook). The mark, not these words, says that a wake this release
// queued is a retry: a pending report's summary is the checking role's own words and may open with
// them too. A row an earlier release queued has no mark, and its words are read (queuedRetry).
const retryOfLook = "the retry of a look nobody reported: "

// earlierRetryCause is whether cause is one an earlier release's endLook wrote after retryOfLook
// on the wake of a retry, which it did not mark: its callers name a look's bound, an operator's or
// the controller's hold on its start, and its role's failed claim (failedLookCause: the first, and
// each after it with the count of looks in a row), the failed claim also as the look after it
// ended (afterTheLookEnded).
func earlierRetryCause(cause string) bool {
	switch cause {
	case "look bound", "operator hold", "controller hold":
		return true
	}
	failed, _ := strings.CutSuffix(cause, afterTheLookEnded)
	count, counted := strings.CutPrefix(failed, "claim failed, ")
	if !counted {
		return failed == failedLookCause(1)
	}
	looks, err := strconv.Atoi(strings.TrimSuffix(count, " looks in a row"))
	return err == nil && looks >= 2 && failed == failedLookCause(looks)
}

// afterTheLookEnded ends the cause of the retry that follows a look whose checking role's claim
// failed after the look had ended (failedBetweenLooks).
const afterTheLookEnded = " after the look ended"

// queuedRetry is whether the check_wake row fact is the retry of a look nobody reported. A row this
// release queued says which it is by its one mark (nameWake): Retry for the retry its endLook
// queued, Pending for the checking role's own wake, whose reason is the summary of its pending
// report whatever words it opens with. A row an earlier release queued carries neither mark, and
// it is a retry exactly where its reason is word for word the sentence that release's endLook
// wrote, retryOfLook and one of earlierRetryCause's, as the checking role's prompt of that release
// told them apart: its retry's reason was that sentence, and its pending's the role's own
// summary, which is read as a retry only where the role wrote that sentence word for word as its
// whole summary.
func queuedRetry(fact intake.CheckWakeDue) bool {
	switch {
	case fact.Retry:
		return true
	case fact.Pending:
		return false
	}
	cause, found := strings.CutPrefix(fact.Reason, retryOfLook)
	return found && earlierRetryCause(cause)
}

// CheckLook is what the check's role is told at a look of an issue's production check, which runs
// after its merge while its close waits for the checks of its goal, as the record of its kind. The
// session it reaches may be fresh — a woken pod after a lost volume — so the task stands on its
// own. Its first line is word for word the line every look task opens with
// (texts.CheckLookRecord.Lead), the issue and its title, since the legion tool's description names
// it and a resumed session tells the check from its last phase task by it. Then the facts of the
// look: the look, what woke it, whether it is the last, the pull request, the merge commit (left
// out where the record holds none, which the reader then reads from GitHub), each check the look
// runs (checks, lookChecks) with where its result is recorded (D5, fact 8 of the shared contract:
// resultAt), or that the newest read names none (no_checks), and the check's bound with the time
// it comes due (last_look), at which the last look starts or, while a look is still open then, a
// look's bound later each time (checkBound). The bound is BoundAt less OpenedAt, both whole
// microseconds as Postgres keeps them (openCheck), so every look names the same bound. It is in
// whole days where it is whole days, and otherwise as Go writes the duration (bound_duration),
// exact to the nanosecond: cut to whole days it would name no bound the check has, or none at all,
// and a decimal number of hours names most short bounds only nearly. A bound of 0s, a check bound
// at its own open, is named as such.
//
// Every look states the rule of its verdict: a requirement only the deploy can show that the look
// observes as not met is a fail (not_met_requirement), whose reason starts the next change of the
// issue (productionFail) and goes to no controller, and one still unobserved is a pending
// (unobserved_requirement, D6 fact 10). The last look also states, in two fields beside them and
// last, that its pending closes the check as not run (pending) and that a last look nobody
// reported closes the check as not run (unreported).
//
// What woke it is the cause (texts.WokenByMerge and the others): the merge that opened the check
// (wakeMerge), its bound (wakeBound), a check_wake row of the retry of a look nobody reported
// (wakeRetry, endLook; queuedRetry reads the row's mark, or the words of a row an earlier release
// queued), whose reason the daemon wrote and whose words after retryOfLook name why, any other
// check_wake row (wakeNamed), the checking agent's own wake, whose reason is the summary its
// pending report gave (checkReported), whatever words it opens with, carried in the summary block
// by the checking role at the time the daemon recorded that report
// (record.ProductionCheck.ReportedAt; a check an earlier release recorded holds none, and its block
// then names no time), a result of a check recorded after the check closed as not run (wakeResult,
// lookAfterNotRun, which names the check: result_of), or a read of the checks after that close in
// which each check passes (wakeRead, lookAfterNotRunRead). The look names the moment the check
// opened (check_opened_at, record.ProductionCheck.OpenedAt, in RFC 3339 with its fraction as the
// store keeps it) and its own id (look_id, record.ProductionCheck.LookID, the id giveLookID made
// for this look), which the report names back so the report is read against the check and the look
// it was asked by, and, for an issue whose spec is a view on an ancestor's requirements, that
// ancestor (view_of, record.Issue.ViewOf), as every phase task of the issue does. This task is the
// one text that gives the role the look id (R3 of dispatch://INFRA-3518): the id is a secret, so no
// log line carries the task. The rest of the rules of the check — each check run in production and
// its result recorded, the three verdicts and what each asks of the pull request, where a defect
// outside the issue goes, the wake a pending names, and nothing to wait for in the session — are
// the checking role's prompt's, which also says what the fields of the rule name.
func CheckLook(issue record.Issue, check record.ProductionCheck, cause, detail string, last bool, checks []dispatch.CheckBlock) texts.CheckLookRecord {
	return CheckLookWithRead(issue, check, cause, detail, last, checks, "", "")
}

// CheckLookWithRead also names an unusable read and the applicable merge of each check without
// changing the production check's recorded identity.
func CheckLookWithRead(issue record.Issue, check record.ProductionCheck, cause, detail string, last bool, checks []dispatch.CheckBlock,
	unread, target string) texts.CheckLookRecord {
	look := texts.CheckLookRecord{Issue: issue.Key, Title: issue.Title, Kind: texts.CheckLook, ViewOf: issue.ViewOf, Look: check.Looks,
		CheckOpenedAt: check.OpenedAt.UTC().Format(time.RFC3339Nano), LookID: check.LookID, Last: last,
		NotMetRequirement: texts.LookNotMetRequirement, UnobservedRequirement: texts.LookUnobservedRequirement,
		PullRequest: texts.PullRequestRef(check.Repo, check.Number), MergeCommit: check.MergeSHA, NoChecks: unread == "" && len(checks) == 0}
	if target == "" {
		target = check.MergeSHA
	}
	if !strings.EqualFold(target, check.MergeSHA) {
		look.ProductionTarget = target
	}
	if unread != "" {
		look.UnreadChecks, look.FreshReadAsked = wordsOf(unread, texts.ByDaemon, time.Time{}), true
	}
	for _, block := range checks {
		basis := check.MergeSHA
		if block.When == dispatch.CheckAfterMerge {
			basis = target
		}
		scoped := strings.TrimSpace(block.CIRepo) != ""
		if scoped {
			basis = ""
			for _, compared := range block.ComparedWith {
				if compared.Kind == dispatch.CheckBasisBranch && compared.MergeCommit != "" {
					basis = compared.MergeCommit
					break
				}
			}
		}
		look.Checks = append(look.Checks, texts.LookCheck{Check: block.BlockID, When: block.When, ResultAt: resultAt(block),
			Repository: block.CIRepo, ResultBasis: basis, NoApplicableMerge: scoped && basis == ""})
	}
	if last {
		look.Pending, look.Unreported = texts.LastLookPending, texts.LastLookUnreported
	}
	if bound := check.BoundAt.Sub(check.OpenedAt); !check.BoundAt.IsZero() && bound >= 0 {
		look.LastLook = check.BoundAt.UTC()
		if day := 24 * time.Hour; bound > 0 && bound%day == 0 {
			look.BoundDays = int(bound / day)
		} else {
			look.BoundDuration = bound.String()
		}
	}
	switch cause {
	case wakeMerge:
		look.WokenBy = texts.WokenByMerge
	case wakeBound:
		look.WokenBy = texts.WokenByBound
	case wakeRetry:
		look.WokenBy, look.RetryOf = texts.WokenByRetry, strings.TrimPrefix(detail, retryOfLook)
	case wakeNamed:
		look.WokenBy = texts.WokenByNamed
		if detail != "" {
			look.Summary = &texts.Words{Text: detail, By: string(check.Role)}
			if check.ReportedAt != nil {
				look.Summary.At = *check.ReportedAt
			}
		}
	case wakeResult:
		look.WokenBy, look.ResultOf = texts.WokenByResult, strings.TrimSuffix(detail, resultAfterNotRun)
	case wakeRead:
		look.WokenBy = texts.WokenByRead
	default:
		look.WokenBy = cause
	}
	return look
}

// checkTask is CheckLook's record as the checking role reads it.
func checkTask(issue record.Issue, check record.ProductionCheck, lookID, cause, detail string, last bool, checks []dispatch.CheckBlock, unread, target string) string {
	check.LookID = lookID
	return taskText(CheckLookWithRead(issue, check, cause, detail, last, checks, unread, target))
}

// resultAt is where a check's result is recorded (D5, fact 8): a check of the code at a commit of
// the merge's branch that holds the merge (texts.ResultAtMergeBranch), and a check of production or
// of the graph at the commit of the build the live system runs, which holds the merge
// (texts.ResultAtLiveBuild).
func resultAt(block dispatch.CheckBlock) string {
	switch block.Subject {
	case dispatch.CheckSubjectProduction, dispatch.CheckSubjectGraph:
		return texts.ResultAtLiveBuild
	default:
		return texts.ResultAtMergeBranch
	}
}

// boundText is the check's bound as the bound's wake records it (record.ProductionCheck
// LastWakeDetail, which the check's view shows), in the words a sentence says it in: one day as
// "1 day", any other whole number of days as "<n> days", and every other bound through
// timewords.Words ("36 hours", "60 minutes", "90 minutes"), since production_check_hours takes a
// decimal number of hours.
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
// of every report (api.handoffComplete, before it reaches its checkReport); the record keeps the
// moment it recorded the report (record.ProductionCheck.ReportedAt), which the look that wake
// starts names as the time of the summary. A pending that names no time is woken as a look nobody
// reported is, a look bound out, so the check is never left with no row to wake it. A report of
// any verdict ends the role's run of failed looks (record.ProductionCheck.FailedLooks): the role
// came up, so a later failure of its claim is named a look bound out again (failedLookRetry). The
// report ends the look's task too, as served: its retirement is queued marked reported
// (retireLook), and a pass or a fail queues the close's own beside it (markCheckClosed), which
// leaves the claim as the reported one does in either order.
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
	if outcome == "" {
		var wake time.Time
		if fact.WakeAt == nil {
			wake = e.lookRetry()
		} else {
			wake = *fact.WakeAt
		}
		check.WakeAt = e.clampWake(*check, wake)
		reported := e.now()
		check.ReportedAt = &reported
	}
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return intake.Result{}, err
	}
	if err := e.retireLook(ctx, tx, *check, true); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: production check look reported", "issue", check.Issue, "mergeCommit", check.MergeSHA, "look", check.Looks,
		"cause", check.LastWakeKind, "verdict", fact.Verdict)
	if outcome == "" {
		if err := e.endLookPending(ctx, tx, check, fact.Summary, false); err != nil {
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

// judgeCheckIssue judges the close of the check's issue where it waits in verifying (judgeClose),
// so the stored wait shows the production check as it stands now: its next look after a pending,
// its outcome after its close.
func (e *Engine) judgeCheckIssue(ctx context.Context, tx pgx.Tx, key string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Phase != phase.Verifying {
		return err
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
	if err != nil || issue == nil || issue.Phase != phase.Verifying || issue.Generation != check.Generation {
		return err
	}
	id, err := e.store.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: issue.Generation, Kind: record.DefectKindProduction,
		Text: summary, Role: check.Role, Head: check.MergeSHA, ReportedAt: e.now()})
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a production check's fail is a reason of the next change", "issue", issue.Key,
		"generation", issue.Generation, "mergeCommit", check.MergeSHA, "defect", id)
	_, err = e.startChangeIfDue(ctx, tx, issue.Key)
	return err
}

// endLook ends the open look of a check nobody reported — its bound came due, the outbox met a
// suspension of the operator's or the controller's held over its start (checkLookEnded, which
// names the next look a look bound out, lookRetry), or its checking role's claim failed in it
// (endFailedLook) — as a report of pending would (endLookPending), and names the next look at at,
// clamped (clampWake), the retry with cause as its reason, on a wake row marked as a retry
// (record.CheckWakeDue.Retry). No report named that wake, so the record keeps no report's time for
// it (record.ProductionCheck.ReportedAt). cause is why, for the log and the look the retry starts.
// The look's task ends with the look, unreported (retireLook), so no send, ready or resume of the
// checking role's claim carries it after this. The last look's end closes the check
// (endLookPending), whose close queues that same row (markCheckClosed), so endLook queues it only
// for a look before the last. The close of an issue that waits in verifying is judged again
// (judgeCheckIssue), as after a pending report, so its stored wait shows that next look at once.
func (e *Engine) endLook(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, cause string, at time.Time) error {
	check.LookOpen = false
	check.WakeAt, check.ReportedAt = e.clampWake(*check, at), nil
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return err
	}
	if !check.Last {
		if err := e.retireLook(ctx, tx, *check, false); err != nil {
			return err
		}
	}
	e.logOnCommit(ctx, "workflow: production check look ended without a report", "issue", check.Issue, "mergeCommit", check.MergeSHA,
		"look", check.Looks, "cause", cause, "failedLooks", check.FailedLooks, "wake", check.WakeAt)
	if err := e.endLookPending(ctx, tx, check, retryOfLook+cause, true); err != nil {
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
	if err := e.nameWake(ctx, tx, check, retryOfLook+failedLookCause(check.FailedLooks)+afterTheLookEnded, true); err != nil {
		return err
	}
	return e.judgeCheckIssue(ctx, tx, check.Issue)
}

// checkRoleFailed puts on died, the worker-died of the checking role's failed claim (claimFailed),
// which already names how the claim ended (diedOf) and the cause its failure record carries, what
// the check does next, from check as the failure left it. Once the check's last look lost its role,
// that is the outcome the check closed as (ClosedAs, not run). Otherwise it is the count of failed
// looks in a row (FailedLooks), which is what the backoff doubles by (failedLookRetry), and the look
// that retries the claim and when (RetryLook, RetryAt), or the check's bound where no wake stands
// before it, which the last look retries the claim at (RetryAtBound, RetryAt), and whether that
// retry has one attempt left of the budget the failure spent (OneAttemptLeft: the daemon's outbox,
// supervise.RequestRetry.OneAttemptLeft) or starts a fresh run, the failure having spent none.
func checkRoleFailed(died *texts.WorkerDiedRecord, fact intake.ClaimFailed, check record.ProductionCheck) {
	if !check.Open() {
		died.ClosedAs = string(check.Outcome)
		return
	}
	died.FailedLooks = check.FailedLooks
	died.OneAttemptLeft = fact.Budgets.Spent(fact.Limits)
	if check.WakeAt != nil {
		died.RetryLook, died.RetryAt = check.Looks+1, check.WakeAt.UTC()
		return
	}
	died.RetryAtBound, died.RetryAt = true, check.BoundAt.UTC()
}

// endLookPending is what follows a look that ended pending, reported so or with no report
// (endLook). A look before the last pends a merge production does not carry yet, or carries with a
// requirement only the deploy can show still unobserved. The last look, reported pending or not
// reported, closes the check as not run. Every other look names when the check is next looked at
// (nameWake: the clamped wake the record already carries, with reason as what wakes it and retry
// saying whether it is the retry of a look nobody reported or the checking role's own wake),
// which is the one thing that starts the look after this one — nothing else reads production any
// more. An issue whose work runs again (record.RunsAgain: a root reopened inside its linger, whose
// own roles work it now, or a done child set back to todo, ReenterChild) writes that row and
// suspends nobody: the check waits, its wake row defers itself while the run holds the issue
// (checkWakeDue), and the check closes with the run's next merge (closeEarlierCheck), at the run's
// leave with no merge (leave), or at its bound (checkBound). A next change's start closes the open
// check as not run (StartNextChange), so no look waits for a next change.
// The claim of the check's role is then suspended, its session kept. Where the check's role is also
// the agent of the issue's open retro after its close (retroHoldsRole), its claim is the retro's
// and is not suspended; the suspension waits while that claim holds the pod. Where the issue is
// closed, the issue's Sandbox is deleted with the pod it ran in (record.IssueSuspend): both rows
// follow the look's start row, so the suspension's fences find no later start and wait for the
// suspend (store.IssueSuspension), and the pod goes until the next wake, whose launch makes the
// Sandbox again. Where the issue waits in verifying, nothing of its pod is deleted (D6): the
// architect's claim lives in the same pod, and the merger's completion can still be owed, so the
// idle release frees the pod. retry says the wake is the retry of a look nobody reported, which
// nameWake marks.
func (e *Engine) endLookPending(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, reason string, retry bool) error {
	if check.Last {
		return e.closeCheck(ctx, tx, check, record.CheckNotRun)
	}
	if err := e.nameWake(ctx, tx, check, reason, retry); err != nil {
		return err
	}
	issue, root, err := e.checkIssue(ctx, tx, *check)
	if err != nil {
		return err
	}
	if record.RunsAgain(issue) {
		e.logOnCommit(ctx, "workflow: production check waits while its issue runs again", "issue", issue.Key, "mergeCommit", check.MergeSHA,
			"look", check.Looks, "phase", issue.Phase)
		return nil
	}
	open, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(open, func(c record.ProductionCheck) bool { return c.LookOpen }) {
		return nil
	}
	retro, err := e.retroHoldsRole(ctx, tx, issue, check.Role)
	if err != nil {
		return err
	}
	if !retro {
		if err := e.suspend(ctx, tx, issue, check.Role, fmt.Sprintf("%s's production check waits for its next look", issue.Key)); err != nil {
			return err
		}
	}
	if issue.Phase == phase.Verifying {
		e.logOnCommit(ctx, "workflow: production check waits, its issue's pod kept", "issue", issue.Key, "mergeCommit", check.MergeSHA, "look", check.Looks)
		return nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.TreeRun()}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: production check waits", "issue", issue.Key, "mergeCommit", check.MergeSHA, "look", check.Looks)
	return nil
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
// named for, that moment, reason, which the look it starts is woken by, and exactly one mark of
// what the wake is (record.CheckWakeDue): Retry where retry is set, the retry of a look nobody
// reported, and Pending where it is not, the checking role's own wake. A wake at or past the
// check's bound is no wake: WakeAt is unset and no row is written, so the record holds whichever
// row stands and nothing else.
func (e *Engine) nameWake(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, reason string, retry bool) error {
	if check.WakeAt == nil {
		e.logOnCommit(ctx, "workflow: production check names no wake: it falls at or past the check's bound", "issue", check.Issue,
			"mergeCommit", check.MergeSHA, "look", check.Looks, "bound", check.BoundAt, "reason", reason)
		return nil
	}
	due := record.CheckWakeDue{Look: check.Looks, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt, Reason: reason, Retry: retry, Pending: !retry}
	if err := e.enqueueAt(ctx, tx, check.Issue, due, *check.WakeAt); err != nil {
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
// reaches the claim the looks ran on, the one that works the checking role's step (lookStart,
// workerNamed). The role stays if it serves a retro or is needed by another check; if no look is
// active, a role still needed for a check waits suspended. A new run keeps its own claims and pod.
// A verifying issue stays in its pod and asks for a new read, and its close owes the
// close-wait-no-result judgement to the first usable read made after the close
// (closeNoResultAtRead): the newest stored read can be older than a pass recorded just before the
// close. The close keeps what that judgement reads (record.OwedClose) on the check's list of the
// closes it owes, with the entry into verifying it was made in, so a further look that reopens
// the check before that read leaves the judgement owed. A tree past its linger can close after its
// last blocking check ends.
func (e *Engine) checkClosed(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, outcome record.CheckOutcome) error {
	issue, root, err := e.checkIssue(ctx, tx, *check)
	if err != nil {
		return err
	}
	if record.RunsAgain(issue) {
		e.logOnCommit(ctx, "workflow: production check closed while its issue runs again; its claims and pod are the run's", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "phase", issue.Phase)
		return nil
	}
	openChecks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	roleStillChecks := slices.ContainsFunc(openChecks, func(c record.ProductionCheck) bool { return c.Role == check.Role })
	idleRole := roleStillChecks && !slices.ContainsFunc(openChecks, func(c record.ProductionCheck) bool { return c.LookOpen })
	retro, err := e.retroHoldsRole(ctx, tx, issue, check.Role)
	if err != nil {
		return err
	}
	if !retro {
		if !roleStillChecks {
			named, err := e.workerNamed(ctx, tx, issue, check.Role, nil)
			if err != nil {
				return err
			}
			if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "issue_close", Tree: issue.Tree, Role: check.Role, Claim: named,
				Generation: issue.Generation, Reason: fmt.Sprintf("%s's production check closed as %s", issue.Key, outcome)}); err != nil {
				return err
			}
		} else if idleRole {
			if err := e.suspend(ctx, tx, issue, check.Role, fmt.Sprintf("%s's production check waits for its next look", issue.Key)); err != nil {
				return err
			}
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
	} else if len(openChecks) == 0 || idleRole {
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
	if err := e.retireLook(ctx, tx, *check, false); err != nil {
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
// child's re-entry and a root's re-admission). The outbox runs the row through the claim of the
// check's role (supervise.Machine.RetireLookTask), whose look fence alone decides what goes: the
// task of that look goes once its look no longer holds, and every other task stays. reported says
// the look ended with the role's report, so the claim counts that look served and its prompt
// budgets start again. The row names no generation, since an issue that runs again is at a later
// one and its look's task must still end. A check that started no look holds no task to end, and
// queues nothing.
func (e *Engine) retireLook(ctx context.Context, tx pgx.Tx, check record.ProductionCheck, reported bool) error {
	if check.Looks <= 0 {
		return nil
	}
	issue := record.Issue{Key: check.Issue, Project: check.Project}
	// The look's task ends on the claim that worked the check's role's step, which may be a second
	// agent's rather than the role's own (record.WorkerClaim), as the look's start and the check's
	// close reach it (lookStart, closeCheck, workerNamed). A row names it only where it is not the
	// role's own token (record.SuperviseRequest.Claim); the executor reads a row that names none as
	// that token (ClaimOf).
	named, err := e.workerNamed(ctx, tx, issue, check.Role, nil)
	if err != nil {
		return err
	}
	return e.enqueue(ctx, tx, check.Issue, record.SuperviseRequest{Op: "retire_look", Tree: check.Tree, Role: check.Role, Claim: named,
		CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, Reported: reported})
}

// RetireOpenLook retires the look tasks of all open checks without closing their rows.
// A child re-entering or an issue re-admitted to a new run must not deliver the previous run's
// look task to the worker of the new run.
func (e *Engine) RetireOpenLook(ctx context.Context, tx pgx.Tx, key string) error {
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, key)
	if err != nil {
		return err
	}
	for _, check := range checks {
		if err := e.retireLook(ctx, tx, check, false); err != nil {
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
//
// The first four change nothing and are logged with why; without them the last one's queue
// would make an orphan row immortal. Whether the row is the retry of a look nobody reported is
// read once (queuedRetry), so the look it starts names a retry or the checking role's own wake,
// and a row queued again carries the mark it was read by: an earlier release's unmarked row is
// queued again marked.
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
	retry := queuedRetry(fact)
	issue, _, err := e.checkIssue(ctx, tx, *check)
	if err != nil {
		return intake.Result{}, err
	}
	if record.RunsAgain(issue) {
		e.logOnCommit(ctx, "workflow: production check wake deferred while its issue runs again", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "look", check.Looks, "phase", issue.Phase, "reason", fact.Reason)
		check.WakeAt = e.clampWake(*check, e.lookRetry())
		if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.nameWake(ctx, tx, check, fact.Reason, retry)
	}
	cause := wakeNamed
	if retry {
		cause = wakeRetry
	}
	return intake.Result{}, e.startLook(ctx, tx, issue, check, cause, fact.Reason, false)
}

// checkBound starts the named check's last look when its whole-check bound comes due.
// A closed check or one whose last look already started changes nothing. An old unnamed row
// still reads the newest check and, if early, defers to that check's own bound. A look open
// at the bound defers it by a look bound so the look's own row can end it first.
// An issue back in the workflow closes the check as not run: no look can use the role while
// it works that run, and the new run's merge opens its own check.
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
	if record.RunsAgain(issue) {
		e.logOnCommit(ctx, "workflow: production check bound came due while its issue runs again", "issue", issue.Key, "mergeCommit", check.MergeSHA, "phase", issue.Phase)
		return intake.Result{}, e.closeCheck(ctx, tx, check, record.CheckNotRun)
	}
	return intake.Result{}, e.startLook(ctx, tx, issue, check, wakeBound,
		fmt.Sprintf("%s since the check opened", boundText(check.BoundAt.Sub(check.OpenedAt))), true)
}
