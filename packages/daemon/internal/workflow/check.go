package workflow

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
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

// The causes a look is woken by: what the check's record names as its last wake, and what the
// check task tells the checking agent woke it. wakeRetry is a check_wake row of the retry of a look
// nobody reported (queuedRetry), which the task names as such (CheckLook); the record names it as
// a check wake (startLook), as it named every check_wake row before, since the state's last wake
// lists `check wake` for both.
const (
	wakeMerge = "merge"
	wakeBound = "bound"
	wakeNamed = "check wake"
	wakeRetry = "check retry"
)

// checkRole is Config.ProductionCheckRole read in one place, so no two sites can disagree on who
// a check is for.
func (e *Engine) checkRole() claim.Role { return e.cfg.ProductionCheckRole }

// openCheck opens issue's production check on its merged pull request pr and starts its first
// look, woken by the merge: the record (record.ProductionCheck, bound at the project's
// ProductionCheckBound from now, carrying the role that works it), the check_bound row due at
// that bound, then the look (startLook). A project whose `production_check` is off has no role to
// work a check (checkRole), and opens nothing at all: no record, no bound row and no look, only
// the line saying the close had nothing to check.
// wake is only how the open is logged: a lingering tree's member has its claims suspended,
// so the look's start row is a wake of the checking role's claim, where a running tree's is a task
// handed to that role's live session; the rows are the same, since the start resumes either. One check
// per issue: a second merge of the same issue — a rerun's, after a re-entry closed the first —
// replaces the earlier record, whose bound row the new check then defers to its own bound
// (checkBound); the same merge seen again — a done child a person parks and sets done again, each
// move a leave — opens nothing, since the check it has, open or recorded, is that merge's. The
// check's OpenedAt is its identity (record.ProductionCheck.ID), so it is the clock truncated to the
// microsecond, Postgres's timestamptz precision: the value the rows and facts of this transaction
// carry equals the one every later read of the record returns. Its BoundAt is truncated the same
// way, so the first look's task names the bound every later look reads (CheckLook): a bound that
// is no whole count of microseconds would otherwise read one way at the merge's look and another
// after the record is read back, and one under a microsecond would read as none.
func (e *Engine) openCheck(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest, wake bool) error {
	role := e.checkRole()
	if role == "" {
		e.logOnCommit(ctx, "workflow: no production check: this project checks nothing in production", "issue", issue.Key,
			"mergeCommit", pr.MergeSHA, "pullRequest", pr.Number)
		return nil
	}
	existing, err := e.store.ProductionCheck(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if existing != nil && e.sameRepository(existing.Repo, pr.Repo) && existing.Number == pr.Number && (existing.MergeSHA == "" || pr.MergeSHA == "" || existing.MergeSHA == pr.MergeSHA) {
		state := "open"
		if !existing.Open() {
			state = "closed as " + string(existing.Outcome)
		}
		e.logOnCommit(ctx, "workflow: production check not opened again: the issue's check is this merge's", "issue", issue.Key,
			"mergeCommit", pr.MergeSHA, "pullRequest", pr.Number, "check", existing.OpenedAt, "state", state)
		return nil
	}
	now := e.now().Truncate(time.Microsecond)
	check := record.ProductionCheck{
		Issue: issue.Key, Project: issue.Project, Tree: issue.Tree, Repo: pr.Repo, Number: pr.Number, MergeSHA: pr.MergeSHA,
		OpenedAt: now, BoundAt: now.Add(e.cfg.ProductionCheckBound).Truncate(time.Microsecond), Role: role,
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.CheckBound{}, check.BoundAt); err != nil {
		return err
	}
	first := "live"
	if wake {
		first = "wake"
	}
	e.logOnCommit(ctx, "workflow: production check opened", "issue", issue.Key, "mergeCommit", pr.MergeSHA, "pullRequest", pr.Number,
		"role", role, "bound", check.BoundAt, "firstLook", first)
	return e.startLook(ctx, tx, issue, &check, wakeMerge, pr.MergeSHA, false)
}

// startLook starts the next look of issue's check, woken by cause with detail, last marking the
// bound's look: the record counts the look open from now with that wake and no wake standing —
// the row this look starts from is spent, and only a pending report names the next one — the
// check's role (record.ProductionCheck.Role, the role the check opened with, never the setting as
// it stands now) is started on the check task — a start with no phase, fenced on the check and its
// look (record.SuperviseRequest.CheckLook and CheckOpenedAt) rather than on the generation, and
// stamped with the generation the issue holds as the delivery's run — and a check_look row due at
// the look bound, naming the check and the look, ends the look should nobody report it.
func (e *Engine) startLook(ctx context.Context, tx pgx.Tx, issue record.Issue, check *record.ProductionCheck, cause, detail string, last bool) error {
	now := e.now()
	check.Looks++
	check.LookOpen, check.LookWakeAt = true, &now
	kind := cause
	if cause == wakeRetry {
		kind = wakeNamed
	}
	check.LastWakeKind, check.LastWakeDetail, check.LastWakeAt = kind, detail, &now
	check.WakeAt, check.Last = nil, last
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role,
		Generation: issue.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, Task: checkTask(issue, *check, cause, detail, last)}); err != nil {
		return err
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.CheckLook{Look: check.Looks, OpenedAt: check.OpenedAt}, now.Add(CheckLookBound)); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: production check look started", "issue", issue.Key, "mergeCommit", check.MergeSHA, "look", check.Looks,
		"role", check.Role, "cause", cause, "detail", detail, "last", last)
	return nil
}

// retryOfLook opens the reason the daemon writes on the wake that retries a look nobody reported
// (endLook), whose row it marks as a retry (record.CheckWakeDue.Retry). The look that wake starts
// names the rest as why (CheckLook). The mark, not these words, says that a wake this release
// queued is a retry: a pending report's summary is the checking role's own words and may open with
// them too. A row an earlier release queued has no mark, and its words are read (queuedRetry).
const retryOfLook = "the retry of a look nobody reported: "

// earlierRetryCause is whether cause is one an earlier release's endLook wrote after retryOfLook
// on the wake of a retry, which it did not mark: main's endLook at d46ec4e0, c03d3afe and
// b32d942f, whose callers name a look's bound, an operator's or the controller's hold on its
// start, and its role's failed claim (failedLookCause: the first, and each after it with the count
// of looks in a row), the failed claim also as the look after it ended (afterTheLookEnded).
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

// CheckLook is what the check's role is told at a look of the closed issue's production check, as
// the record of its kind. The session it reaches may be fresh — a woken pod after a lost volume —
// so the task stands on its own. Its first line is word for word the line every look task opens
// with (texts.CheckLookRecord.Lead), the issue and its title, since the legion tool's description
// names it and a resumed session tells the check from its last phase task by it. Then the facts of
// the look: the look, what woke it, whether it is the last, the pull request, the merge commit
// (left out where the record holds none, which the reader then reads from GitHub), and the
// check's bound with the time of the look at that bound, the last. The bound is BoundAt less
// OpenedAt, both whole microseconds as Postgres keeps them (openCheck), so every look names the
// same bound. It is in whole days where it is whole days, and otherwise as Go writes the
// duration, main's form of such a bound (boundText), exact to the nanosecond: cut to whole days
// it would name no bound the check has, or none at all, and a decimal number of hours names most
// short bounds only nearly. A bound of 0s, a check bound at its own open, is named as such.
//
// Every look states the rule of its verdict as dispatch://INFRA-4533's R1 has it state
// dispatch://INFRA-904's R7, as main's task said it on every look ("a requirement observed as not
// met, or still unobserved when no look follows this one, whether or not production carries the
// merge, is a defect"): a requirement only the deploy can show that the look observes as not met
// is a fail (not_met_requirement), and one still unobserved at the last look is a fail
// (unobserved_requirement), which INFRA-4533's R3 holds for the task of each look before the last
// too. The last look also states, in two fields beside them and last, that its pending is only for
// an issue with no such requirement (pending), and that a last look nobody reported closes the
// check as not run (unreported), R7's second sentence, which main's last look said of its pending
// ("closes the check as not run").
//
// What woke it is the cause (texts.WokenByMerge and the others): the merge that opened the check
// (wakeMerge), its bound (wakeBound), a check_wake row of the retry of a look nobody reported
// (wakeRetry, endLook; queuedRetry reads the row's mark, or the words of a row an earlier release
// queued), whose reason the daemon wrote and whose words after retryOfLook name why, or any other
// check_wake row (wakeNamed), the checking agent's own wake, whose reason is the summary its
// pending report gave (checkReported), whatever words it opens with, carried in the summary block
// by the checking role at the time the daemon recorded that report
// (record.ProductionCheck.ReportedAt; a check an earlier release recorded holds none, and its block
// then names no time). The look names the moment the check opened (check_opened_at,
// record.ProductionCheck.OpenedAt, in RFC 3339 with its fraction as the store keeps it), which the
// report names back so the report is read against the check it was asked by, and, for an issue
// whose spec is a view on an ancestor's requirements, that ancestor (view_of, record.Issue.ViewOf),
// as every phase task of the issue does. The rest of the rules of the check — each requirement only
// the deploy can show observed as it names it, the three verdicts and what each asks of the pull
// request, where a defect goes, the wake a pending names, and nothing to wait for in the session —
// are the checking role's prompt's, which also says what the fields of the rule name.
func CheckLook(issue record.Issue, check record.ProductionCheck, cause, detail string, last bool) texts.CheckLookRecord {
	look := texts.CheckLookRecord{Issue: issue.Key, Title: issue.Title, Kind: texts.CheckLook, ViewOf: issue.ViewOf, Look: check.Looks,
		CheckOpenedAt: check.OpenedAt.UTC().Format(time.RFC3339Nano), Last: last,
		NotMetRequirement: texts.LookNotMetRequirement, UnobservedRequirement: texts.LookUnobservedRequirement,
		PullRequest: texts.PullRequestRef(check.Repo, check.Number), MergeCommit: check.MergeSHA}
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
	default:
		look.WokenBy = cause
	}
	return look
}

// checkTask is CheckLook's record as the checking role reads it.
func checkTask(issue record.Issue, check record.ProductionCheck, cause, detail string, last bool) string {
	return taskText(CheckLook(issue, check, cause, detail, last))
}

// boundText is the check's bound as the bound's wake records it (record.ProductionCheck
// LastWakeDetail): whole days or hours as such, any other duration as Go prints it.
func boundText(bound time.Duration) string {
	switch {
	case bound > 0 && bound%(24*time.Hour) == 0:
		return fmt.Sprintf("%d days", bound/(24*time.Hour))
	case bound > 0 && bound%time.Hour == 0:
		return fmt.Sprintf("%d hours", bound/time.Hour)
	default:
		return bound.String()
	}
}

// checkReported records the checking agent's report on a look (intake.CheckReport). A report on an
// issue with no open check is refused (CHECK_NOT_OPEN), and so is one naming a look that is not
// the check's current one (CHECK_LOOK_NOT_OPEN: the report is of an earlier look) or carrying no
// verdict of pass, pending or fail (CHECK_VERDICT_REQUIRED). The look ends;
// pass closes the check as recorded and fail as a defect (closeCheck), and pending ends the look
// as one with nothing to show (endLookPending), named for the next look at the time the report
// carries (intake.CheckReport.WakeAt, which the route holds a pending to), clamped into the
// record with the look's close, and the summary as its reason, which the route requires of every
// report (api.handoffComplete, before it reaches its checkReport); the record keeps the moment it
// recorded the report (record.ProductionCheck.ReportedAt), which the look that wake starts names as
// the time of the summary. A pending that names no time is woken as a look nobody reported is, a
// look bound out, so the check is never left with no row to wake it. A report of any verdict ends
// the role's run of failed looks (record.ProductionCheck.FailedLooks): the role came up, so a later
// failure of its claim is named a look bound out again (failedLookRetry).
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
	if fact.Look != check.Looks {
		return refused("CHECK_LOOK_NOT_OPEN", fmt.Sprintf("look %d of %s's production check is not the look to report: the check is at look %d; this report changed nothing",
			fact.Look, fact.Issue, check.Looks)), nil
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
	e.logOnCommit(ctx, "workflow: production check look reported", "issue", check.Issue, "mergeCommit", check.MergeSHA, "look", check.Looks,
		"cause", check.LastWakeKind, "verdict", fact.Verdict)
	if outcome == "" {
		return intake.Result{}, e.endLookPending(ctx, tx, check, fact.Summary, false)
	}
	return intake.Result{}, e.closeCheck(ctx, tx, check, outcome)
}

// endLook ends the open look of a check nobody reported — its bound came due, the outbox met a
// suspension of the operator's or the controller's held over its start (checkLookEnded, which
// names the next look a look bound out, lookRetry), or its checking role's claim failed in it
// (endFailedLook) — as a report of pending would (endLookPending), and names the next look at at,
// clamped (clampWake), the retry with cause as its reason, on a wake row marked as a retry
// (record.CheckWakeDue.Retry). No report named that wake, so the record keeps no report's time for
// it (record.ProductionCheck.ReportedAt). cause is why, for the log and the look the retry starts.
func (e *Engine) endLook(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, cause string, at time.Time) error {
	check.LookOpen = false
	check.WakeAt, check.ReportedAt = e.clampWake(*check, at), nil
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: production check look ended without a report", "issue", check.Issue, "mergeCommit", check.MergeSHA,
		"look", check.Looks, "cause", cause, "failedLooks", check.FailedLooks, "wake", check.WakeAt)
	return e.endLookPending(ctx, tx, check, retryOfLook+cause, true)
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
// one attempt left (the daemon's outbox), so the next failure is named a longer backoff out.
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
	return e.nameWake(ctx, tx, check, retryOfLook+failedLookCause(check.FailedLooks)+afterTheLookEnded, true)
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
// requirement only the deploy can show still unobserved. The checking role's prompt gives the last
// look's pending only for an issue with no such requirement. The last look, reported pending or not
// reported, closes the check as not run. Every other look names when the check is next looked at
// (nameWake: the clamped wake the record already carries, with reason as what wakes it and retry
// saying whether it is the retry of a look nobody reported or the checking role's own wake),
// which is the one thing that starts the look after this one — nothing else reads production any
// more. An issue back in the workflow — a root reopened inside its linger, whose implementer now
// works the new run — writes that row and suspends nobody: the check waits, its wake row defers
// itself while the run holds the issue (checkWakeDue), and the check closes with the run's next
// merge (openCheck) or at its bound (checkBound).
// The claim of the check's role is then suspended, its session kept, and the issue's Sandbox is
// deleted with the pod it ran in (record.IssueSuspend): both rows follow the look's start row, so
// the suspension's fences find no later start and wait for the suspend (store.IssueSuspension),
// and the pod goes until the next wake, whose launch makes the Sandbox again. Where the check's
// role is also the agent of the issue's open retro after its close (retroHoldsRole), its claim is
// the retro's and is not suspended; the suspension waits while that claim holds the pod. retry says
// the wake is the retry of a look nobody reported, which nameWake marks.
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
	if record.InWorkflow(issue) {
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
	if err := e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.Generation}); err != nil {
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

// closeCheck closes the check with outcome (markCheckClosed) and ends the checking role's part in it:
// its claim is closed (issue_close: retired, its session kept), and the issue's Sandbox is
// suspended and deleted with the pod it ran in, whether the issue is a child whose tree runs on or
// a root, or a child, of a lingering tree whose close would delete it anyway. A tree lingering past
// its deadline waited for this check (lingerExpired): once no check of the tree is open its close
// is re-armed with a LingerClose row due now, a duplicate of the waiting row's event, so applying
// both is harmless. An issue back in the workflow — a root reopened inside its linger — retires
// nobody and suspends nothing: the claims and the pod are the new run's. A checking role that is
// also the agent of the issue's open retro after its close (retroHoldsRole) is not closed: the
// retro's end closes it (finishRetroAfterClose), and the suspension waits while it holds the pod.
func (e *Engine) closeCheck(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, outcome record.CheckOutcome) error {
	if err := e.markCheckClosed(ctx, tx, check, outcome); err != nil {
		return err
	}
	issue, root, err := e.checkIssue(ctx, tx, *check)
	if err != nil {
		return err
	}
	if record.InWorkflow(issue) {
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
	if err := e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.Generation}); err != nil {
		return err
	}
	if root.LingerUntil == nil || e.now().Before(*root.LingerUntil) {
		return nil
	}
	open, err := e.store.OpenProductionChecksOfTree(ctx, tx, root.Tree)
	if err != nil || len(open) > 0 {
		return err
	}
	e.logOnCommit(ctx, "workflow: the last open production check of a tree past its linger closed; the tree's close is re-armed", "tree", root.Key,
		"generation", root.Generation)
	return e.enqueue(ctx, tx, root.Key, record.LingerClose{Generation: root.Generation})
}

// markCheckClosed writes the check closed now with outcome, its look closed with it, and logs the
// close with the issue and the merge commit.
func (e *Engine) markCheckClosed(ctx context.Context, tx pgx.Tx, check *record.ProductionCheck, outcome record.CheckOutcome) error {
	now := e.now()
	check.ClosedAt, check.Outcome, check.LookOpen = &now, outcome, false
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: production check closed", "issue", check.Issue, "mergeCommit", check.MergeSHA, "outcome", outcome, "looks", check.Looks)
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
	if record.InWorkflow(issue) {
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
// change of the project's bound leaves alone) counted from the issue's close, which opened the
// check (openCheck) and comes after the merge for a merge that waited on the issues beneath it
// (closeMerged), and nothing of why the looks before it were pending, which the daemon does not
// know: production not carrying the merge yet, or a merge it carries with a requirement only the
// deploy can show still unobserved.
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
	if record.InWorkflow(issue) {
		e.logOnCommit(ctx, "workflow: production check bound came due while its issue runs again", "issue", issue.Key, "mergeCommit", check.MergeSHA, "phase", issue.Phase)
		return intake.Result{}, e.closeCheck(ctx, tx, check, record.CheckNotRun)
	}
	return intake.Result{}, e.startLook(ctx, tx, issue, check, wakeBound,
		fmt.Sprintf("%s since the issue closed", boundText(check.BoundAt.Sub(check.OpenedAt))), true)
}
