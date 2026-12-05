package workflow

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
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
// that works it and the issue's generation, as Generation and as OpenedGeneration, which tells a
// later leave whether the issue ran again since: ranAgain), the check_bound row due at that bound,
// then the look (startLook). A project whose `production_check` is off has no role to work a check
// (checkRole), and opens nothing at all: no record, no bound row and no look, only the line saying
// it had nothing to check.
// wake is only how the open is logged: a lingering tree's member has its claims suspended,
// so the look's start row is a wake of the checking role's claim, where a running tree's is a task
// handed to that role's live session; the rows are the same, since the start resumes either.
// One check for each generation and merge (D6): where the issue's check is of its generation and of
// this merge (checkOfMerge), open or closed, nothing opens. A check of another merge or of an
// earlier generation,
// one closed recorded included, is replaced, whatever its outcome, and its bound row defers to the
// new check's bound (checkBound). An earlier check still open closes first, as not run
// (markCheckClosed: its look's task ends with it, and no claim is closed and nothing suspended,
// since the merge's own close decides those and the new check's look starts the same role), and its
// close's line names the merge that replaced it, written before the line of the new check's open. It
// closes so in a project that checks nothing too, since the merge it waited for is superseded
// either way. The check's OpenedAt is its identity (record.ProductionCheck.ID), so it is the clock
// truncated to the microsecond, Postgres's timestamptz precision: the value the rows and facts of
// this transaction carry equals the one every later read of the record returns. Its BoundAt is
// truncated the same way, so the first look's task names the bound every later look reads
// (CheckLook): a bound that is no whole count of microseconds would otherwise read one way at the
// merge's look and another after the record is read back, and one under a microsecond would read
// as none.
func (e *Engine) openCheck(ctx context.Context, tx pgx.Tx, issue record.Issue, merge record.Merge, wake bool) error {
	existing, err := e.store.ProductionCheck(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	same := e.checkOfMerge(existing, issue.Generation, merge)
	if existing != nil && existing.Open() && !same {
		if err := e.markCheckClosed(ctx, tx, existing, record.CheckNotRun, merge.SHA); err != nil {
			return err
		}
	}
	role := e.checkRole()
	if role == "" {
		e.logOnCommit(ctx, "workflow: no production check: this project checks nothing in production", "issue", issue.Key,
			"mergeCommit", merge.SHA, "pullRequest", merge.Number)
		return nil
	}
	if same {
		state := "open"
		if !existing.Open() {
			state = "closed as " + string(existing.Outcome)
		}
		e.logOnCommit(ctx, "workflow: production check not opened again: the issue's check is of this generation and merge", "issue", issue.Key,
			"generation", issue.Generation, "mergeCommit", merge.SHA, "check", existing.OpenedAt, "state", state)
		return nil
	}
	now := e.now().Truncate(time.Microsecond)
	check := record.ProductionCheck{
		Issue: issue.Key, Project: issue.Project, Tree: issue.Tree, Repo: merge.Repo, Number: merge.Number, MergeSHA: merge.SHA,
		OpenedAt: now, BoundAt: now.Add(e.cfg.ProductionCheckBound).Truncate(time.Microsecond), Role: role, Generation: issue.Generation,
		OpenedGeneration: issue.Generation,
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.CheckBound{}, check.BoundAt); err != nil {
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

// mergeOf is the merge a merged issue's check reads: the merge snapshot on the issue's row, or
// where an issue merged before the snapshot was kept, its merged pull request's row.
func mergeOf(issue record.Issue, pr record.PullRequest) record.Merge {
	if issue.Merge.Merged() {
		return issue.Merge
	}
	return record.Merge{Number: pr.Number, Head: pr.HeadSHA, SHA: pr.MergeSHA, Base: pr.Base, Repo: pr.Repo}
}

// carriedMerge is the merge a check reads where carrier is the merged pull request whose merge
// carries issue's change into a base that is not another issue's branch, the default branch or a
// base of the project's own (stackedCheckPath.carrier): the issue's own merge (mergeOf) where
// carrier is the issue's own pull request, which merged into such a base, and carrier's merge
// where a later merge of a base the issue merged into carried it there.
func carriedMerge(issue record.Issue, carrier record.PullRequest) record.Merge {
	if carrier.Issue == issue.Key {
		return mergeOf(issue, carrier)
	}
	return record.Merge{Number: carrier.Number, Head: carrier.HeadSHA, SHA: carrier.MergeSHA, Base: carrier.Base, Repo: carrier.Repo,
		MergedAt: carrier.MergedAt}
}

// checksMerge says whether check is the check of merge: the same pull request of the same
// repository, at the same merge commit where both name one. A check opened before the merge commit
// was recorded names none, and is that pull request's merge's.
func (e *Engine) checksMerge(check record.ProductionCheck, merge record.Merge) bool {
	return e.sameRepository(check.Repo, merge.Repo) && check.Number == merge.Number &&
		(check.MergeSHA == "" || merge.SHA == "" || check.MergeSHA == merge.SHA)
}

// checkOfMerge says whether check is the issue's check of generation and of merge, open or closed,
// so that no other check of that merge opens over it (D6): the check of merge (checksMerge) that
// opened at generation, or at none. A check bound to no generation (OpenedGeneration 0) is one an
// older binary opened that the boot gave none, since the boot gives one to an open check alone
// (RepairOpenChecks), so a check that closed before this release keeps 0: the merge alone decides
// it, as ranAgain reads 0 as no run since. openCheck asks it, and so do a read that would open the
// check (openCheckAtRead) and a leave that frees the pod once the check of its merge has closed.
// The close's reads of the check of the issue's generation (productionTerm, the stored wait's item
// of the check, lookAfterNotRun) take Generation instead, which is 0 for an older binary's check,
// and so is OpenedGeneration where that check closed before this release. The two answer alike
// for the check of the merge an issue in verifying waits on, so a check this rule takes and the
// close's term does not never leaves such an issue waiting on an opening that nothing makes. A
// check of generation 0 is of a pull request that merged under an older binary, and a pull
// request merges once. A re-entry and a re-admission delete the merged pull request rows, so the
// new run's merge is another. The one way back to the same merge at a new generation, a next
// change that ends with no pull request (endChange), comes after a stay in verifying under this
// release, whose check this release opened with both fields.
func (e *Engine) checkOfMerge(check *record.ProductionCheck, generation uint64, merge record.Merge) bool {
	return check != nil && (check.OpenedGeneration == 0 || check.OpenedGeneration == generation) && e.checksMerge(*check, merge)
}

// ranAgain says whether issue ran again since check opened: its generation is above the one the
// check opened at (record.ProductionCheck.OpenedGeneration). A child's re-entry raises it
// (ReenterChild), and so does a root's re-admission (admit's readmit), while neither close_root
// nor a transition changes it, and a root's re-admission leaves the generation of every member of
// its tree as it was, a done one included. So it is read from the generations rather than from the
// phase a leave sees (close_root and transition move the issue out of the workflow before they
// call leave) or from the pull request (a root's re-admission deletes the merged pull request of
// every member of its tree, record.Store.ClearTreeGeneration). A check with no generation, one an
// older binary opened, reads as not run again; the boot gives each open check its generation
// before any leave reads it.
func ranAgain(issue record.Issue, check record.ProductionCheck) bool {
	return check.OpenedGeneration != 0 && issue.Generation > check.OpenedGeneration
}

// closeEarlierCheck closes, as issue's merge stands it in verifying (mergedEntry), the check an
// earlier run of the issue left open (ranAgain): a re-entered child's, or a re-admitted root's.
// That run's merge replaces it, so it closes as not run naming the merge that replaced it
// (markCheckClosed: its look's task ends with it, and no claim is closed and nothing suspended),
// and no look of it runs while the issue waits: its wake starts nothing, and no report of a fail
// on it starts a next change from its own merge. The check of this merge opens later, at the first
// read that counts (openCheckAtRead).
func (e *Engine) closeEarlierCheck(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	check, err := e.earlierRunsOpenCheck(ctx, tx, issue)
	if err != nil || check == nil {
		return err
	}
	return e.markCheckClosed(ctx, tx, check, record.CheckNotRun, issue.Merge.SHA)
}

// earlierRunsOpenCheck is issue's check where it is open and the issue ran again since it opened
// (ranAgain), nil otherwise: the check an earlier run left open, which a merge of the run closes
// (closeEarlierCheck) and so does the run's leave with no merge (closeCheckOfARunThatLeft).
func (e *Engine) earlierRunsOpenCheck(ctx context.Context, tx pgx.Tx, issue record.Issue) (*record.ProductionCheck, error) {
	check, err := e.store.ProductionCheck(ctx, tx, issue.Key)
	if err != nil || check == nil || !check.Open() || !ranAgain(issue, *check) {
		return nil, err
	}
	return check, nil
}

// startLook starts the next look of issue's check, woken by cause with detail, last marking the
// bound's look: the record counts the look open from now with that wake and no wake standing —
// the row this look starts from is spent, and only a pending report names the next one — and
// holds the look's own look id (giveLookID). The check's role (record.ProductionCheck.Role, the
// role the check opened with, never the setting as it stands now) is started on the check task
// (lookStart), the one text that gives the role that id, with each check the look runs, from the
// issue's newest read (lookChecks), and a check_look row due at the look bound, naming the check and
// the look, ends the look should nobody report it. The log line names the look by its number alone:
// no line carries the id or the task (R3 of dispatch://INFRA-3518).
func (e *Engine) startLook(ctx context.Context, tx pgx.Tx, issue record.Issue, check *record.ProductionCheck, cause, detail string, last bool) error {
	now := e.now()
	checks, err := e.lookChecks(ctx, tx, issue.Key)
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
	if err := e.enqueue(ctx, tx, issue.Key, lookStart(issue, *check, checks)); err != nil {
		return err
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.CheckLook{Look: check.Looks, OpenedAt: check.OpenedAt}, now.Add(CheckLookBound)); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: production check look started", "issue", issue.Key, "mergeCommit", check.MergeSHA, "look", check.Looks,
		"role", check.Role, "cause", cause, "detail", detail, "last", last, "checks", checks)
	return nil
}

// lookChecks is each check a look runs (D5): each check block of the issue's newest read whose
// `when` is after_merge or default_branch and that names no ci_check, nil where no read decodes.
func (e *Engine) lookChecks(ctx context.Context, tx pgx.Tx, issue string) ([]dispatch.CheckBlock, error) {
	read, err := e.store.NewestCheckRead(ctx, tx, issue)
	if err != nil || read == nil || read.Failure != "" || len(read.Answer) == 0 {
		return nil, err
	}
	var answer record.CheckReadAnswer
	if err := json.Unmarshal(read.Answer, &answer); err != nil {
		return nil, nil
	}
	var checks []dispatch.CheckBlock
	for _, block := range answer.Results.Checks {
		if (block.When == dispatch.CheckAfterMerge || block.When == dispatch.CheckDefaultBranch) && block.CICheck == "" {
			checks = append(checks, block)
		}
	}
	return checks, nil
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
// from the record's last wake (lastWakeCause, LastWakeDetail), its last mark (Last) and each check
// the look runs (checks, lookChecks). startLook queues it for each look it starts, and the boot
// queues it, marked LookReissue, as the new task of an open look it gives an id
// (RepairOpenChecks), so both tell the cause the look started under.
func lookStart(issue record.Issue, check record.ProductionCheck, checks []dispatch.CheckBlock) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role,
		Generation: issue.GenerationOf("start", check.Role), CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.LookID,
		Task: checkTask(issue, check, lastWakeCause(check), check.LastWakeDetail, check.Last, checks)}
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
	look := texts.CheckLookRecord{Issue: issue.Key, Title: issue.Title, Kind: texts.CheckLook, ViewOf: issue.ViewOf, Look: check.Looks,
		CheckOpenedAt: check.OpenedAt.UTC().Format(time.RFC3339Nano), LookID: check.LookID, Last: last,
		NotMetRequirement: texts.LookNotMetRequirement, UnobservedRequirement: texts.LookUnobservedRequirement,
		PullRequest: texts.PullRequestRef(check.Repo, check.Number), MergeCommit: check.MergeSHA, NoChecks: len(checks) == 0}
	for _, block := range checks {
		look.Checks = append(look.Checks, texts.LookCheck{Check: block.BlockID, When: block.When, ResultAt: resultAt(block)})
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
func checkTask(issue record.Issue, check record.ProductionCheck, cause, detail string, last bool, checks []dispatch.CheckBlock) string {
	return taskText(CheckLook(issue, check, cause, detail, last, checks))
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

// checkReported records the checking agent's report on a look (intake.CheckReport). A report on an
// issue with no open check is refused (CHECK_NOT_OPEN), and so is one that names a check instance
// a later merge replaced (CHECK_NOT_OPEN: record.ProductionCheck.NamedBy, the fact's OpenedAt), one
// naming a look that is not the check's current one (CHECK_LOOK_NOT_OPEN: the report is of an
// earlier look), and one carrying no verdict of pass, pending or fail (CHECK_VERDICT_REQUIRED).
// The route reads the check, holds the report's look id to the current look and sends that look
// and the check's OpenedAt (api's checkReport), so the refusals of a replaced check and of an
// earlier look answer a report that a later merge or a new look overtook between the route's read
// and this transaction: the report of the replaced check or of the ended look is never recorded
// on the check or the look after it. Each says that a report gives check_opened_at and look_id
// from the task of its look, in the route's own words for that rule (intake.LookIDRule), and
// neither holds a look id. The route always sets the fact's OpenedAt. A zero OpenedAt names only a
// check of generation 0, one an older binary opened (record.ProductionCheck.NamedBy,
// intake.CheckReport.OpenedAt): an older daemon applied its own reports, which carried none, in
// the transaction of their request, so no such fact waits to be applied here.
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
	check, err := e.store.ProductionCheck(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if check == nil || !check.Open() {
		return refused("CHECK_NOT_OPEN", fmt.Sprintf("%s has no open production check; this report changed nothing", fact.Issue)), nil
	}
	if !check.NamedBy(fact.OpenedAt) {
		return refused("CHECK_NOT_OPEN", fmt.Sprintf("This report names the production check of %s that opened at %s. A later merge replaced that check with the check that opened at %s. The current look of that check is look %d. This report changed nothing. %s",
			fact.Issue, fact.OpenedAt.UTC().Format(time.RFC3339Nano), check.OpenedAt.UTC().Format(time.RFC3339Nano), check.Looks, intake.LookIDRule)), nil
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
	if err != nil || issue == nil || issue.Phase != phase.Verifying {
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
	if err := e.store.DropUnfencedCheckWakes(ctx, tx, check.Issue); err != nil {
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
// supervise.RequestRetry.OneAttemptLeft) or starts a fresh run, the failure having spent none. A
// claim that failed on OpenAI's cyber-policy refusal is retried by no look, since no start of the
// daemon's own launches its agent again (supervise.ErrHeldForCyberPolicy), so its notice says only
// that it does not start again by itself (NoStartOfItsOwn) where the look would be named.
func checkRoleFailed(died *texts.WorkerDiedRecord, fact intake.ClaimFailed, check record.ProductionCheck) {
	if !check.Open() {
		died.ClosedAs = string(check.Outcome)
		return
	}
	died.FailedLooks = check.FailedLooks
	if noStartOfItsOwn(fact) {
		died.NoStartOfItsOwn = true
		return
	}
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

// checkClosed ends the checking role's part in check, which markCheckClosed closed with outcome:
// its claim is closed (issue_close: retired, its session kept), and the issue's Sandbox is
// suspended and deleted with the pod it ran in, whether the issue is a child whose tree runs on or
// a root, or a child, of a lingering tree whose close would delete it anyway. A tree lingering past
// its deadline waited for this check (lingerExpired): once no check of the tree its close waits on
// is open (checksTheLingerWaitsOn) its close is re-armed with a LingerClose row due now, a
// duplicate of the waiting row's event, so applying both is harmless. An issue whose work runs
// again (record.RunsAgain), a re-entered child among them, retires nobody and suspends nothing: the
// claims and the pod are the run's. A checking role that is also the agent of the issue's open
// retro after its close (retroHoldsRole) is not closed: the retro's end closes it
// (finishRetroAfterClose), and the suspension waits while it holds the pod.
// An issue that waits in verifying (D6) has only the checking role's claim closed, and nothing of
// its pod is deleted, since its leave at its close queues that suspension (leave). The production
// term of its close changed, so its checks are read again (askCloseRead), and the owning architect
// is told once of a close as not run, or of checks still without a pass at the close, with each
// check and its state (closeWaitNoResult, D5). Its close still re-arms a lingering tree's close, as
// any member's does.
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
	retro, err := e.retroHoldsRole(ctx, tx, issue, check.Role)
	if err != nil {
		return err
	}
	if !retro {
		if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "issue_close", Tree: issue.Tree, Role: check.Role,
			Generation: issue.Generation, Reason: fmt.Sprintf("%s's production check closed as %s", issue.Key, outcome)}); err != nil {
			return err
		}
	}
	if issue.Phase == phase.Verifying {
		if err := e.closeWaitNoResult(ctx, tx, issue, *check); err != nil {
			return err
		}
		if err := e.askCloseRead(ctx, tx, issue); err != nil {
			return err
		}
	} else if err := e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.TreeRun()}); err != nil {
		return err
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
// a close at a replacement and at a run's leave with no merge want (openCheck, closeEarlierCheck,
// leave); every other close adds the end of the checking role's part in the check (checkClosed),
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
	return e.enqueue(ctx, tx, check.Issue, record.SuperviseRequest{Op: "retire_look", Tree: check.Tree, Role: check.Role,
		CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, Reported: reported})
}

// RetireOpenLook ends the task of the current look of key's open production check (retireLook,
// unreported) for an issue that runs again while its check stays open: a done child set back to
// todo (ReenterChild), and a root, or a member that becomes a root of its own, re-admitted at a
// new generation (admit's readmit). The check waits while the run holds the issue
// (endLookPending, checkWakeDue), but the look's task would reach the run's worker on the same
// claim, so it goes now. An issue with no open check queues nothing.
func (e *Engine) RetireOpenLook(ctx context.Context, tx pgx.Tx, key string) error {
	check, err := e.store.ProductionCheck(ctx, tx, key)
	if err != nil || check == nil || !check.Open() {
		return err
	}
	return e.retireLook(ctx, tx, *check, false)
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
// (endLook); a look already ended, or a check closed, changes nothing, and so does a look of a
// check a later merge has replaced, one the fact does not name (record.ProductionCheck.NamedBy),
// whose look 1 the current check's would otherwise be taken for, logged.
func (e *Engine) checkLookEnded(ctx context.Context, tx pgx.Tx, fact intake.CheckLookEnded) (intake.Result, error) {
	check, err := e.store.ProductionCheck(ctx, tx, fact.Issue)
	if err != nil || check == nil || !check.Open() || !check.LookOpen || check.Looks != fact.Look {
		return intake.Result{}, err
	}
	if !check.NamedBy(fact.OpenedAt) {
		e.logOnCommit(ctx, "workflow: production check look end ignored: it names a check a later merge replaced", "issue", check.Issue, "mergeCommit", check.MergeSHA,
			"check", check.OpenedAt, "named", fact.OpenedAt, "look", fact.Look, "cause", fact.Cause)
		return intake.Result{}, nil
	}
	return intake.Result{}, e.endLook(ctx, tx, check, fact.Cause, e.lookRetry())
}

// checkWakeDue is a check's wake coming due (intake.CheckWakeDue, the check_wake row nameWake
// queued at ProductionCheck.WakeAt: the time the checking agent named for itself on a pending
// report, or the retry of a look nobody reported). The next look starts, woken by the row's
// reason. Five guards stand before that, in this order, and only the last queues the row again:
//
//   - no check, or one closed since: the row is spent.
//   - a check a later merge of the same issue replaced, which the row does not name
//     (record.ProductionCheck.NamedBy), and whose look 1 this row's would otherwise be taken for.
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
	check, err := e.store.ProductionCheck(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	var why string
	switch {
	case check == nil:
		why = "the issue has no production check"
	case !check.Open():
		why = fmt.Sprintf("the check closed as %s", check.Outcome)
	case !check.NamedBy(fact.OpenedAt):
		why = fmt.Sprintf("the check it names was replaced by the one opened %s", check.OpenedAt.UTC().Format(time.RFC3339))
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

// checkBound is the check's bound coming due (intake.CheckBound, the check_bound row at its
// bound_at). A closed check, or one whose last look has started, changes nothing. A row that comes
// due before the check's bound is an earlier check's of the same issue, replaced by a later merge
// (openCheck), and is deferred to this check's bound. A look open at the bound defers it by the
// look bound: the look's own bound ends the look first. An issue back in the workflow — a root
// reopened inside its linger — closes the check as not run, since no look can run while its
// implementer works the new run, and the run's own merge opens its own. Otherwise the last look
// starts, told that it is the last and the check's own bound (BoundAt less OpenedAt, which a later
// change of the project's bound leaves alone) counted from the check's own opening (openCheck):
// the fresh read in verifying that leaves nothing in the way of the close (openCheckAtRead), or
// the merged issue's leave of the workflow (leave, openCheckIfMerged). Both come after the merge,
// and later still where the merge waited on the issues beneath it. The look is told nothing of
// why the looks before it were pending, which the daemon does not know: production not carrying
// the merge yet, or a merge it carries with a requirement only the deploy can show still
// unobserved.
func (e *Engine) checkBound(ctx context.Context, tx pgx.Tx, fact intake.CheckBound) (intake.Result, error) {
	check, err := e.store.ProductionCheck(ctx, tx, fact.Issue)
	if err != nil || check == nil || !check.Open() || check.Last {
		return intake.Result{}, err
	}
	now := e.now()
	if now.Before(check.BoundAt) {
		e.logOnCommit(ctx, "workflow: a production check bound of an earlier check came due; deferred to the check's own", "issue", check.Issue, "bound", check.BoundAt)
		return intake.Result{}, e.enqueueAt(ctx, tx, check.Issue, record.CheckBound{}, check.BoundAt)
	}
	if check.LookOpen {
		e.logOnCommit(ctx, "workflow: production check bound deferred while a look is open", "issue", check.Issue, "mergeCommit", check.MergeSHA, "look", check.Looks)
		return intake.Result{}, e.enqueueAt(ctx, tx, check.Issue, record.CheckBound{}, now.Add(CheckLookBound))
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
