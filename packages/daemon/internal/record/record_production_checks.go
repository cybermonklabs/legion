package record

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ProductionCheck is the check of an issue's merge. Its recorded role drives the merged change
// in production and reports what it saw. The record is keyed by issue and OpenedAt (ID).
// Checks of one generation can remain open together, and each counts its looks from one, so
// rows and reports name the check as well as the look. The check copies the repository, pull
// request number and merge commit. Its work is fenced on the check and look, not on the tree
// generation, so clearing the tree's pull requests does not remove the check or its identity.
// Looks counts the checking role's looks, each a wake of its session that ends with a report
// (pass, pending or fail) or at its bound. LookOpen says whether the latest look is running,
// and LookWakeAt says when it woke. Role is written once when the check opens (the project's
// production_check setting) and never read from the configuration again, so a setting changed
// mid-check leaves the open check with the role it started under. LastWakeKind and
// LastWakeDetail are what woke the latest look (the merge, the bound, the agent's own wake) and
// LastWakeAt when; WakeAt is when the check is next looked at — the time the checking agent
// named on a pending report, or the retry of a look nobody reported — and is nil when neither
// stands. Last marks the bound's look, after which no look starts. A closed check has ClosedAt
// and its Outcome. FailedLooks counts the looks in a row whose checking role's claim failed, in
// the look or after it ended, since the role last reported a look: what the next look's backoff
// doubles by (workflow.failedLookRetry), and 0 again once a look is reported.
type ProductionCheck struct {
	Issue   string
	Project string
	Tree    string
	Repo    string
	Number  int
	// MergeSHA is the merge commit the check's agent looks for in production, copied from the
	// pull request's record. It is empty for a pull request merged before the daemon recorded
	// merge commits, and nothing fills it later: the look's task says the commit is unknown and
	// the agent reads it from GitHub (workflow.checkTask).
	MergeSHA string
	OpenedAt time.Time
	// BoundAt is when the whole check is bound: the check's last look starts then
	// (config.Config.ProductionCheckBound after OpenedAt).
	BoundAt        time.Time
	Role           claim.Role
	Looks          int
	LookOpen       bool
	LookWakeAt     *time.Time
	LastWakeKind   string
	LastWakeDetail string
	LastWakeAt     *time.Time
	WakeAt         *time.Time
	Last           bool
	ClosedAt       *time.Time
	Outcome        CheckOutcome
	FailedLooks    int
	// RelookSeq is the Dispatch sequence of the newest result event the check spent, 0 for none,
	// so a redelivered event of that sequence, or of an earlier one, opens no look. Above 0 it
	// marks a check a result opened or reopened, the term by which ReplacedAssessment tells a
	// result-triggered assessment of the followed pull request.
	RelookSeq int64
	// ResultFloor is the report prefix of the check's newest closing report: the Dispatch sequence
	// its issue's event log had reached when the report route read it (dispatch.Issue.LastSeq),
	// after the checking agent's acknowledged result writes and before the report was applied
	// (intake.CheckReport.ResultFloor). A fail report carries one, and so does a last-look pending
	// report that closes a retained-merge assessment as not_run. Each such report raises it and
	// none lowers it. A result event of the check's issue at or below the floor of any check of
	// the merge an open next change retained was recorded before such a report, so it requests no
	// assessment (workflow's reassessAfterResult); one above it may, once. The floor is a causal
	// prefix, not the moment of the local close: a result another writer committed after the read
	// and before the close lands above it. 0 is unknown: a check no such report closed, a row of
	// an older release, or a report of an older fact, which fences nothing. It is not RelookSeq,
	// which counts the events a check spent and marks a result-opened assessment.
	ResultFloor int64
	// Generation is the issue generation the check belongs to. A hand-over that carries the
	// run moves its checks to the new generation but preserves OpenedGeneration. Zero binds
	// no generation: a check opened before this column runs as it did then but never meets
	// the close's production term.
	Generation uint64
	// Task is the task whose merge opened the check, empty when no task is recorded.
	Task string
	// Worker is the claim assigned when the check opens. Older rows resolve the worker from Task.
	Worker claim.Token
	// LookID is the secret id of the current look: only the look's own task gives it to the
	// checking role, and the role's report of the look gives it back (workflow's startLook makes
	// it with crypto/rand's Text). LookIDLook and LookIDOpenedAt are the look number and the check
	// instance (OpenedAt) the id was made for. An older binary writes none of the three, so its
	// write of a later look, or of the check a later merge opens, leaves them as they were: the id
	// names the current look only while both still name it (CurrentLookID).
	LookID         string
	LookIDLook     int
	LookIDOpenedAt time.Time
	// OpenedGeneration is the issue's generation when workflow.openCheck opened the check. It is
	// the fallback where Generation is 0: CheckGeneration reads Generation first and
	// this field only for a check with none, so after a hand-over that carried the run it still
	// names the run the check opened in. It is zero for a check an older binary opened or wrote,
	// until RepairOpenChecks gives an open check one; a closed check of that binary keeps zero.
	OpenedGeneration uint64
	// OwedCloses is each close of the check whose close-wait-no-result judgement is still owed,
	// oldest first: workflow's checkClosed appends one at each close while the check's issue waits
	// in verifying. workflow's closeNoResultAtRead takes a close out at the first usable read made
	// after it, in the transaction that queues its notice where one is due, and drops, unjudged, a
	// close made in an earlier entry into verifying than the issue's newest. A further look that
	// reopens the check (workflow's lookAfterNotRun, lookAfterNotRunRead) leaves the list as it
	// stands, and that look's own close appends its own. An older binary names no such column: it
	// judged each of its own closes when the close happened, its write of a check leaves the
	// column as it stands, and a check it inserts has none.
	OwedCloses []OwedClose
}

// OwedClose is one close of a production check whose close-wait-no-result judgement is still owed
// (ProductionCheck.OwedCloses), with the facts that judgement reads, kept apart from the check's
// ClosedAt and Outcome, which a further look clears: when the check closed, its outcome, and the
// generation and merge commit it closed at, which the notice names. Entered is the issue's entry
// into verifying the close was made in (StoredWait.Entered): only a read of that same entry
// judges the close.
type OwedClose struct {
	ClosedAt   time.Time    `json:"closedAt"`
	Outcome    CheckOutcome `json:"outcome"`
	Generation uint64       `json:"generation"`
	MergeSHA   string       `json:"merge,omitempty"`
	Entered    time.Time    `json:"entered"`
}

// Open says whether the check is still open: no look has closed it.
func (c ProductionCheck) Open() bool { return c.ClosedAt == nil }

// OfMerge says whether the check is of merge. Legacy snapshots can omit the commit.
func (c ProductionCheck) OfMerge(merge Merge) bool {
	if c.MergeSHA != "" && merge.SHA != "" {
		return sameCommit(c.MergeSHA, merge.SHA)
	}
	return c.MergeSHA == merge.SHA && c.Number == merge.Number
}

// CountsFor says whether the check is the check of merge on run generation that the close's
// production term counts (productionTerm): one of that generation, never 0, which binds none, and
// of that merge (OfMerge). The workflow's opening of the check of an issue in verifying, whose
// close waits on that term, passes over only such a check (workflow's checkStands). The two read
// this one rule, so a check the opening passes over is one the term counts, and the close never
// waits on an opening that nothing makes.
func (c ProductionCheck) CountsFor(generation uint64, merge Merge) bool {
	return c.Generation != 0 && c.Generation == generation && c.OfMerge(merge)
}

// Reassesses says whether this check assesses a carried production failure of the current change.
// A check row alone grants no delivery rights: the stored change must name a failure at its merge.
func (c ProductionCheck) Reassesses(issue Issue) bool {
	return len(c.ReassessmentReasons(issue)) > 0
}

// ReassessmentReasons reads the carried failures from the change's durable stored wait.
// The workflow writes that wait with each carry and withdrawal, in the same transaction.
// Unknown generations, merges and failure identities cannot authorize an assessment. The merge
// the change follows is named by its repository and its number (nextChangeFollows), so a linked merge
// of another repository that shares the number authorizes nothing.
func (c ProductionCheck) ReassessmentReasons(issue Issue) []WaitReason {
	if !OnNextChange(issue) || c.Issue != issue.Key || !issue.nextChangeFollows(issue.Merge.Repo, issue.Merge.Number) ||
		c.Number != issue.Merge.Number || !strings.EqualFold(c.Repo, issue.Merge.Repo) ||
		!c.CountsFor(issue.Generation, issue.Merge) || !sameCommit(c.MergeSHA, issue.Merge.SHA) {
		return nil
	}
	// Decode only the carry: other stored-wait sections can contain many unrelated checks.
	var wait struct {
		NextChange *WaitChange `json:"nextChange"`
	}
	if json.Unmarshal(issue.CloseWait, &wait) != nil || wait.NextChange == nil ||
		wait.NextChange.Generation != issue.NextChange {
		return nil
	}
	reasons := wait.NextChange.Reasons[:0]
	for _, reason := range wait.NextChange.Reasons {
		if reason.ID > 0 && reason.Kind == DefectKindProduction && sameCommit(reason.Head, c.MergeSHA) {
			reasons = append(reasons, reason)
		}
	}
	return reasons
}

// ReplacedAssessment identifies a result-triggered assessment of the merge a next change
// followed, after that generation has merged a different pull request. NextChangeFollows
// survives the change's end. No ordinary merge check of that generation is of the followed
// pull request: its merge predates the generation. RelookSeq proves the result trigger.
// The row keeps its actual outcome, but nothing schedules or counts it for the new merge.
// Both the check's pull request and the newer merge are judged against the followed merge by
// repository and number (nextChangeFollows). The close's production term asks the same rule over
// its facts (replacedAssessment).
func (c ProductionCheck) ReplacedAssessment(issue Issue) bool {
	return c.Issue == issue.Key && replacedAssessment(c, issue.Generation, issue.Merge, issue.NextChangeFollows, issue.NextChangeFollowsRepo)
}

// replacedAssessment is ReplacedAssessment of check, of an issue at generation whose newest merge
// is merge and whose newest next change follows the pull request number of followsRepo
// (Issue.NextChangeFollows, 0 for none): the one rule the production term leaves an assessment out
// by (Cores/Close/Rules.lean, Facts.replaced).
func replacedAssessment(c ProductionCheck, generation uint64, merge Merge, follows int, followsRepo string) bool {
	followed := func(repo string, number int) bool {
		return follows != 0 && number == follows && strings.EqualFold(repo, followsRepo)
	}
	return c.Generation != 0 && c.Generation == generation && c.RelookSeq > 0 && followed(c.Repo, c.Number) &&
		merge.Number != 0 && !followed(merge.Repo, merge.Number)
}

// nextChangeFollows says whether repo and number name the merge issue's newest next change follows
// (NextChangeFollows, NextChangeFollowsRepo): a pull request is named by both, and the repository
// is compared without case.
func (issue Issue) nextChangeFollows(repo string, number int) bool {
	return issue.NextChangeFollows != 0 && number == issue.NextChangeFollows && strings.EqualFold(repo, issue.NextChangeFollowsRepo)
}

// ID is the check instance's identity as an event id spells it: OpenedAt as microseconds since
// the Unix epoch. OpenedAt rather than a counter because the record has no other field a later
// merge of the same issue does not reuse (the looks start at one again, the pull request may be
// the same); microseconds because that is the precision Postgres keeps a timestamptz at, so the
// value the engine opened the check with (workflow.openCheck truncates its clock to it) and the
// one every later read returns spell the same id, whatever location either carries.
func (c ProductionCheck) ID() string { return strconv.FormatInt(c.OpenedAt.UnixMicro(), 10) }

// NamedBy reports whether openedAt identifies this check. A zero opening from an older look
// can identify only an unbound check, of generation zero.
func (c ProductionCheck) NamedBy(openedAt time.Time) bool {
	if openedAt.IsZero() {
		return c.Generation == 0
	}
	return openedAt.Equal(c.OpenedAt)
}

// CurrentLookID is the look id of the check's current look: LookID when it was made for this look
// of this check instance (LookIDLook is Looks, and LookIDOpenedAt is the instant OpenedAt is, as
// NamedBy compares them), and "" otherwise. An older binary writes none of the look id's columns,
// so after a rollback (docs/rollbacks/20261127171352_production_check_look_id.md, "Rolling back the release whose look report gives its
// look id") the record can hold the id of a look that a later look replaced, or of the check that
// a later merge replaced. Such an id names no look (R6 of dispatch://INFRA-3518): the look has no
// id of its own, and workflow.Engine.RepairOpenChecks says when the boot gives it one.
func (c ProductionCheck) CurrentLookID() string {
	if c.LookID == "" || c.LookIDLook != c.Looks || !c.LookIDOpenedAt.Equal(c.OpenedAt) {
		return ""
	}
	return c.LookID
}

// CheckOutcome is how a production check closed; "" while it is open.
type CheckOutcome string

const (
	// CheckRecorded is a look's pass: the check's own role drove the change in production and
	// recorded it on the pull request.
	CheckRecorded CheckOutcome = "recorded"
	// CheckDefect is a look's fail: the change misbehaved in production, asked about in a Dispatch ask.
	CheckDefect CheckOutcome = "defect"
	// CheckNotRun is a check that closed with no look that could see the change in production:
	// the last look reported pending, or a look could not run.
	CheckNotRun CheckOutcome = "not_run"
)

// OfCurrentTaskMerge identifies a check opened for a task's merge in the current run.
// Another task can still run in that generation; a check left by an earlier run is different.
func (c ProductionCheck) OfCurrentTaskMerge(issue Issue) bool {
	return c.Task != "" && c.Number > 0 && c.Generation != 0 && c.Generation == issue.Generation && c.OpenedGeneration == c.Generation
}

// LookHolds says whether a production check look's task (look, lookID) still holds against issue
// and check: lookFails finds no reason. It holds while the issue and check exist, the check is
// open, it is the check look names (NamedBy), look is its current look (Looks) and is open
// (LookOpen), the issue's work does not run again unless this is its retained-merge reassessment
// (Reassesses), and lookID is non-empty and equal to
// check.CurrentLookID(). A delivery carrying no look id — one an older daemon queued — never
// holds. It is the one definition of that question: the daemon answers supervise's Deps.LookHolds
// with it (daemon's workflowRuntime.lookHolds, through ReadLookHolds). It formats no reason.
// Only a bound next change reads its stored failure binding.
func LookHolds(issue *Issue, check *ProductionCheck, look supervise.CheckLook, lookID string) bool {
	return lookFails(issue, check, look, lookID) == lookHoldsNoFailure
}

// LookGivesAnotherID says whether a production check look's task (look, lookID) is a task of the
// check's current look that gives no look id or one that is not the check's current one: lookFails
// finds lookNoID or lookOtherID, so the task fails on its look id alone. The boot asks it of the
// tasks of an open look (workflow.Engine.RepairOpenChecks), beside LookHolds. Like LookHolds, it
// formats no reason.
func LookGivesAnotherID(issue *Issue, check *ProductionCheck, look supervise.CheckLook, lookID string) bool {
	failure := lookFails(issue, check, look, lookID)
	return failure == lookNoID || failure == lookOtherID
}

// lookFailure is the first reason a look's task does not hold (lookFails), which
// WhyLookDoesNotHold words; lookHoldsNoFailure is a task that holds.
type lookFailure uint8

const (
	lookHoldsNoFailure lookFailure = iota
	lookNoIssue
	lookNoCheck
	lookIssueRunsAgain
	lookCheckClosed
	lookCheckReplaced
	lookNoLook
	lookNotCurrent
	lookEnded
	lookNoID
	lookOtherID
)

// lookFails is the first reason a look's task (look, lookID) does not hold against issue and
// check, in this order: no recorded issue, no check, the issue's work running again (RunsAgain), a closed check, a
// check look does not name, no look, a look that is not the check's current one, a look that has
// ended, no look id, and a look id that is not the check's current one.
func lookFails(issue *Issue, check *ProductionCheck, look supervise.CheckLook, lookID string) lookFailure {
	switch {
	case issue == nil:
		return lookNoIssue
	case check == nil:
		return lookNoCheck
	case RunsAgain(*issue) && !check.OfCurrentTaskMerge(*issue) && !check.Reassesses(*issue):
		return lookIssueRunsAgain
	case !check.Open():
		return lookCheckClosed
	case !check.NamedBy(look.OpenedAt):
		return lookCheckReplaced
	case look.Look <= 0:
		return lookNoLook
	case check.Looks != look.Look:
		return lookNotCurrent
	case !check.LookOpen:
		return lookEnded
	case lookID == "":
		return lookNoID
	case lookID != check.CurrentLookID():
		return lookOtherID
	default:
		return lookHoldsNoFailure
	}
}

// WhyLookDoesNotHold words the first reason a production check look's task (look, lookID) does
// not hold against issue and check (lookFails, LookHolds), and is "" for a task that holds. The
// words are the outbox's log of a check start row that finishes without acting (daemon's
// checkLookHolds), which passes a recorded issue and a look above 0.
func WhyLookDoesNotHold(issue *Issue, check *ProductionCheck, look supervise.CheckLook, lookID string) string {
	switch lookFails(issue, check, look, lookID) {
	case lookNoIssue:
		return "the issue is not recorded"
	case lookNoCheck:
		return "the issue has no production check"
	case lookIssueRunsAgain:
		return fmt.Sprintf("the issue runs again (%s, %s)", issue.Phase, issue.Status)
	case lookCheckClosed:
		return fmt.Sprintf("the check closed as %s", check.Outcome)
	case lookCheckReplaced:
		return fmt.Sprintf("the check it names was replaced by the one opened %s", check.OpenedAt.UTC().Format(time.RFC3339))
	case lookNoLook:
		return "the task names no look"
	case lookNotCurrent:
		return fmt.Sprintf("the check is at look %d", check.Looks)
	case lookEnded:
		return "the look has ended"
	case lookNoID:
		return "the row gives no look id: an older daemon queued it"
	case lookOtherID:
		return "the row's look id is not the id the check holds for the look"
	default:
		return ""
	}
}

// ReadLookHolds reads key's issue and production check in tx and answers LookHolds over them.
// Each caller keeps its own transaction and its own wrapping of a failed read: the daemon's look
// fence (daemon's workflowRuntime.lookHolds) and the fresh session's test of the task it owes
// (api's owesTask).
func ReadLookHolds(ctx context.Context, store Store, tx pgx.Tx, key string, look supervise.CheckLook, lookID string) (bool, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil {
		return false, err
	}
	check, err := store.ProductionCheckAt(ctx, tx, key, look.OpenedAt)
	if err != nil {
		return false, err
	}
	return LookHolds(issue, check, look, lookID), nil
}
