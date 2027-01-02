package workflow

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func failedClaim(issue string, role claim.Role) intake.ClaimFailed {
	return intake.ClaimFailed{Issue: issue, Role: role, Cause: supervise.CauseNeverRegistered,
		Budgets: supervise.Budgets{LaunchFailures: 3},
		Limits:  supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2}}
}

var checkOpened = time.Date(2026, 10, 19, 4, 0, 0, 0, time.UTC)

type checkClock struct{ now time.Time }

func (c *checkClock) Now() time.Time { return c.now }

type checkRig struct {
	pool   *pgxpool.Pool
	engine *Engine
	clock  *checkClock
	logged *bytes.Buffer
	apply  func(id string, fact intake.Fact) intake.Result
}

func newCheckRig(t *testing.T) checkRig {
	t.Helper()
	pool := migratedPool(t)
	clock := &checkClock{now: checkOpened}
	logged := &bytes.Buffer{}
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ProductionCheckRole: claim.RoleTester, Clock: clock.Now},
		slog.New(slog.NewTextHandler(logged, nil)), testCore)
	return checkRig{pool: pool, engine: engine, clock: clock, logged: logged, apply: applyFacts(t, pool, engine)}
}

// childCheckRig merges the child and then opens its check at look 1 (openLook).
func childCheckRig(t *testing.T) checkRig {
	t.Helper()
	rig := newCheckRig(t)
	seedMergingChild(t, rig.pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	takeMergeOf(t, rig, "LEGION-209", 43, "merge-43")
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		child, err := rig.engine.store.Issue(ctx, tx, waitChild)
		if err != nil {
			return err
		}
		return rig.engine.openLook(ctx, tx, *child, record.Merge{Repo: waitRepo, Number: 43, SHA: "merge-43"})
	})
	return rig
}

func nativeChildCheckRig(t *testing.T) checkRig {
	t.Helper()
	rig := newCheckRig(t)
	until := rig.clock.now.Add(30 * 24 * time.Hour)
	seedMergingChild(t, rig.pool, record.Issue{
		Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot,
		Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 7,
		Status: "done", DispatchStatus: "done", Rank: "U", LastDispatchSeq: 1, LingerUntil: &until,
	})
	takeMergeAt(t, rig, waitChild, 43, "merge-43", true)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		child, err := rig.engine.store.Issue(ctx, tx, waitChild)
		if err != nil {
			return err
		}
		if child == nil || child.Phase != phase.Verifying {
			t.Fatalf("the child after the merge = %+v, want verifying", child)
		}
		return rig.engine.openLook(ctx, tx, *child, record.Merge{Repo: waitRepo, Number: 43, SHA: "merge-43"})
	})
	return rig
}

func nativeChildVerifiedClose(t *testing.T, rig checkRig) intake.DispatchIssue {
	t.Helper()
	check := productionCheck(t, rig.pool, waitChild)
	if check == nil || check.Open() || check.Outcome != record.CheckRecorded {
		t.Fatalf("Dispatch needs a standing production pass before verified close, got %+v", check)
	}
	close := readLingeringMemberClose(t, 2, rig.clock.now, "verified", false)
	mustTake(t, "the current verified child close", rig.apply("child-verified-close", close))
	return close
}

func (r checkRig) closeChild() {
	r.apply("child-closed", intake.DispatchIssue{Key: "LEGION-209", Seq: 2, Type: "issue.closed", Status: "done", Title: "child", Parent: "LEGION-208", Rank: "V"})
}

// rootCheckRig opens the check of the root's merge while the root is in verifying.
func rootCheckRig(t *testing.T) checkRig {
	t.Helper()
	rig := newCheckRig(t)
	seedAt(t, rig.pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Verifying, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Verifying)
	parent := "LEGION-208"
	seedAt(t, rig.pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Implementing, Generation: 3, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}, phase.Implementing)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: "head", MergeSHA: "merge", Failing: []string{}})
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		root, err := rig.engine.store.Issue(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		return rig.engine.openLook(ctx, tx, *root, record.Merge{Repo: "sjawhar/legion", Number: 42, SHA: "merge"})
	})
	if check := productionCheck(t, rig.pool, "LEGION-208"); check == nil || !check.Open() || check.Looks != 1 || !check.LookOpen {
		t.Fatalf("premise: the root's check after its merge = %+v, want it open at look 1", check)
	}
	return rig
}

// openLook stores the open check of the issue's merge with look 1 open and queues that look's start:
// the state a check stands in while a look runs. Where production_check is off it stores nothing. No release of the daemon opens a check or starts a
// look now (SAMI-1); this state keeps under test what a look's report, end and failed claim do.
func (e *Engine) openLook(ctx context.Context, tx pgx.Tx, issue record.Issue, merge record.Merge) error {
	if e.checkRole() == "" {
		return nil
	}
	task := ""
	if pr, err := e.pullRequest(ctx, tx, merge.Repo, merge.Number); err != nil {
		return err
	} else if pr != nil {
		task = pr.Task
	}
	checks, err := e.store.ProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	now := e.now().Truncate(time.Microsecond)
	for _, existing := range checks {
		if !existing.OpenedAt.Before(now) {
			now = existing.OpenedAt.Add(time.Microsecond)
		}
	}
	check := record.ProductionCheck{Issue: issue.Key, Project: issue.Project, Tree: issue.Tree, Repo: merge.Repo, Number: merge.Number,
		MergeSHA: merge.SHA, OpenedAt: now, BoundAt: now, Role: e.checkRole(), Generation: issue.Generation, OpenedGeneration: issue.Generation,
		Task: task, Looks: 1, LookOpen: true, LookWakeAt: &now, LastWakeKind: wakeMerge, LastWakeDetail: merge.SHA, LastWakeAt: &now,
		LookID: rand.Text(), LookIDLook: 1, LookIDOpenedAt: now}
	if err := e.store.PutProductionCheck(ctx, tx, check); err != nil {
		return err
	}
	named, err := e.checkWorkerNamed(ctx, tx, issue, check)
	if err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role, Claim: named,
		Generation: issue.GenerationOf("start", check.Role), CheckLook: 1, CheckOpenedAt: now, LookID: check.LookID,
		Task: "Production check of " + issue.Key + ", look 1, look id " + check.LookID + "."})
}

func TestACheckReportOfAVerifyingRootIsRecorded(t *testing.T) {
	t.Parallel()
	rig := rootCheckRig(t)
	if result := rig.apply("pass", intake.CheckReport{Issue: "LEGION-208", Claim: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleTester)), Look: 1, Verdict: "pass", Summary: "driven in production"}); result.Refusal != nil {
		t.Fatalf("the report = %+v, want it recorded", result.Refusal)
	}
	if check := productionCheck(t, rig.pool, "LEGION-208"); check == nil || check.Open() || check.Outcome != record.CheckRecorded || check.LookOpen {
		t.Fatalf("the root's check = %+v, want it closed as recorded", check)
	}
}

// A pending report closes the check as not run and names no wake: the daemon starts no further
// look. The look's task is retired from the tester, whose claim ends with the issue's.
func TestAPendingReportClosesTheCheckAsNotRunAndNamesNoWake(t *testing.T) {
	t.Parallel()
	rig := nativeChildCheckRig(t)
	starts := issueOutboxOf(t, rig.pool, "LEGION-209", "supervise")
	start := starts[len(starts)-1]
	if decodeSupervise(t, start).CheckLook != 1 {
		t.Fatalf("the newest supervise row before the report = %s, want the check's look 1 start", start.payload)
	}
	if result := rig.apply("pending", intake.CheckReport{Issue: waitChild, Look: 1, Verdict: "pending", Summary: "not deployed yet"}); result.Refusal != nil {
		t.Fatalf("the pending report = %+v, want it applied", result.Refusal)
	}
	check := productionCheck(t, rig.pool, "LEGION-209")
	if check == nil || check.Open() || check.Outcome != record.CheckNotRun || check.Looks != 1 || check.LookOpen || check.WakeAt != nil {
		t.Fatalf("the check after pending = %+v, want it closed as not run at look 1 with no wake", check)
	}
	if wakes := checkWakeRows(t, rig.pool, "LEGION-209"); len(wakes) != 0 {
		t.Fatalf("check_wake rows after pending = %+v, want none: no look follows a report", wakes)
	}
	if closes := superviseRequests(t, rig.pool, "issue_close"); len(closes) != 0 {
		t.Fatalf("issue_close rows = %v, want none: a check's close ends no claim", closes)
	}
	retired := superviseRowsOf(t, rig.pool, "LEGION-209", "retire_look")
	if len(retired) == 0 || retired[0].CheckLook != 1 || !retired[0].Reported {
		t.Fatalf("retired look tasks = %+v, want the reported first look retired first", retired)
	}
}

func TestAPassOrFailOfAChildsCheckClosesItAndDeletesItsSandbox(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		verdict string
		outcome record.CheckOutcome
	}{{"pass", record.CheckRecorded}, {"fail", record.CheckDefect}} {
		t.Run(tc.verdict, func(t *testing.T) {
			rig := nativeChildCheckRig(t)
			rig.apply("report", intake.CheckReport{Issue: "LEGION-209", Look: 1, Verdict: tc.verdict, Summary: "seen"})
			check := productionCheck(t, rig.pool, "LEGION-209")
			if check == nil || check.Open() || check.Outcome != tc.outcome || check.LookOpen || !check.ClosedAt.Equal(checkOpened) {
				t.Fatalf("the check after %s = %+v, want it closed as %s", tc.verdict, check, tc.outcome)
			}
			if closed := superviseRequests(t, rig.pool, "issue_close"); len(closed) != 0 {
				t.Fatalf("issue_close rows = %v, want none: a check's close ends no claim, and the issue's suspension ends its pod", closed)
			}
			if got := issueSuspensions(t, rig.pool, "LEGION-209"); len(got) != 1 || got[0].Generation != 7 || got[0].TreeGeneration != 7 {
				t.Fatalf("issue suspensions = %+v, want one row of the check's run", got)
			}
			assertOutboxCount(t, rig.pool, "linger_close", 0)
			if tc.verdict == "pass" {
				nativeChildVerifiedClose(t, rig)
			}
		})
	}
}

func TestAPassOfAVerifyingRootsCheckClosesItAndHoldsNothing(t *testing.T) {
	t.Parallel()
	rig := rootCheckRig(t)
	rig.apply("pass", intake.CheckReport{Issue: "LEGION-208", Look: 1, Verdict: "pass", Summary: "seen"})
	if check := productionCheck(t, rig.pool, "LEGION-208"); check == nil || check.Open() || check.Outcome != record.CheckRecorded {
		t.Fatalf("the root's check after the pass = %+v, want it closed as recorded", check)
	}
	if got := superviseRequests(t, rig.pool, "issue_close"); len(got) != 0 {
		t.Fatalf("issue_close rows = %v, want none: a check's close ends no claim of the verifying root, whose team keeps its tasks", got)
	}
	if retired := superviseRowsOf(t, rig.pool, "LEGION-208", "retire_look"); len(retired) == 0 || retired[0].Role != claim.RoleTester || retired[0].CheckLook != 1 {
		t.Fatalf("retire_look rows = %+v, want the tester's look 1 retired", retired)
	}
	if got := issueSuspensions(t, rig.pool, "LEGION-208"); len(got) != 0 {
		t.Fatalf("the root's issue suspensions = %+v, want none: the root in verifying keeps its pod for its close", got)
	}
	assertOutboxCount(t, rig.pool, "linger_close", 0)
}

func TestACheckReportIsRefusedWhereNoLookIsOpenToIt(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	if got := refusalCode(rig.apply("no-check", intake.CheckReport{Issue: "LEGION-208", Look: 1, Verdict: "pass"})); got != "CHECK_NOT_OPEN" {
		t.Fatalf("a report on an issue with no check = %q, want CHECK_NOT_OPEN", got)
	}
	if got := refusalCode(rig.apply("bad-verdict", intake.CheckReport{Issue: "LEGION-209", Look: 1, Verdict: "maybe"})); got != "CHECK_VERDICT_REQUIRED" {
		t.Fatalf("a report with verdict maybe = %q, want CHECK_VERDICT_REQUIRED", got)
	}
	if got := refusalCode(rig.apply("wrong-look", intake.CheckReport{Issue: "LEGION-209", Look: 2, Verdict: "pass"})); got != "CHECK_LOOK_NOT_OPEN" {
		t.Fatalf("a report naming look 2 while the check is at look 1 = %q, want CHECK_LOOK_NOT_OPEN", got)
	}
	if check := productionCheck(t, rig.pool, "LEGION-209"); check == nil || !check.Open() || !check.LookOpen || check.Looks != 1 {
		t.Fatalf("the check after the refused reports = %+v, want it untouched at look 1 open", check)
	}
	rig.apply("pass", intake.CheckReport{Issue: "LEGION-209", Look: 1, Verdict: "pass"})
	if got := refusalCode(rig.apply("closed", intake.CheckReport{Issue: "LEGION-209", Look: 1, Verdict: "pass"})); got != "CHECK_NOT_OPEN" {
		t.Fatalf("a report on a closed check = %q, want CHECK_NOT_OPEN", got)
	}
}

const heldStartCause = "Legion cannot start tester because the issue's tree has no open lifecycle."

func TestAHeldStartClosesTheCheckOfTheLookItHolds(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	rig.apply("stale-look", intake.CheckLookEnded{Issue: "LEGION-209", Look: 2, Cause: heldStartCause, OpenedAt: checkOpened})
	if check := productionCheck(t, rig.pool, "LEGION-209"); !check.Open() || !check.LookOpen {
		t.Fatalf("the check after a held start of a look it has not reached = %+v, want look 1 still open", check)
	}
	rig.apply("held", intake.CheckLookEnded{Issue: "LEGION-209", Look: 1, Cause: heldStartCause, OpenedAt: checkOpened})
	check := productionCheck(t, rig.pool, "LEGION-209")
	if check.Open() || check.Outcome != record.CheckNotRun || check.Looks != 1 || check.LookOpen || check.WakeAt != nil {
		t.Fatalf("the check after its look's held start = %+v, want it closed as not run at look 1 with no wake", check)
	}
	if wakes := checkWakeRows(t, rig.pool, "LEGION-209"); len(wakes) != 0 {
		t.Fatalf("check_wake rows after the held start = %+v, want none: nothing rechecks the hold", wakes)
	}
	notices := outboxStrings(t, rig.pool, `select payload->>'reason' from outbox where kind = 'controller_notice' and issue = $1
		and payload->>'kind' = '`+string(record.ProductionCheckHeldNotice)+`' order by id`, "LEGION-209")
	if len(notices) != 0 {
		t.Fatalf("held notices = %q, want none: the controller gets no notice of a held production check", notices)
	}
	if got := superviseRequests(t, rig.pool, "end_session"); len(got) != 0 {
		t.Fatalf("suspend rows = %v, want none", got)
	}
	if got := superviseRequests(t, rig.pool, "issue_close"); len(got) != 0 {
		t.Fatalf("issue_close rows = %v, want none: a check's close ends no claim", got)
	}
	rig.apply("held-again", intake.CheckLookEnded{Issue: "LEGION-209", Look: 1, Cause: heldStartCause})
	if after := productionCheck(t, rig.pool, "LEGION-209"); after.Open() || !after.ClosedAt.Equal(*check.ClosedAt) {
		t.Fatalf("the check after a second held start = %+v, want it closed as before", after)
	}
}

func TestAReportThatANewLookOvertookNamesTheCurrentLookAndTheRule(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	first := productionCheck(t, rig.pool, "LEGION-209")
	later := *first
	wake := checkOpened.Add(time.Hour)
	later.Looks, later.LookOpen, later.WakeAt, later.LookWakeAt = 2, true, nil, &wake
	later.LookID, later.LookIDLook, later.LookIDOpenedAt = "LOOKTWOIDOFTHESECONDLOOKAB", 2, later.OpenedAt
	putProductionCheck(t, rig.pool, later)
	second := productionCheck(t, rig.pool, "LEGION-209")
	if second == nil || second.Looks != 2 || !second.LookOpen || second.CurrentLookID() == "" || second.CurrentLookID() == first.LookID {
		t.Fatalf("premise: the check = %+v, want look 2 open with a look id of its own", second)
	}

	result := rig.apply("overtaken", intake.CheckReport{Issue: "LEGION-209", Look: 1, OpenedAt: checkOpened, Verdict: "pass", Summary: "driven in production"})
	if got := refusalCode(result); got != "CHECK_LOOK_NOT_OPEN" {
		t.Fatalf("the report of look 1 after look 2 started = %q, want CHECK_LOOK_NOT_OPEN", got)
	}
	for _, want := range []string{"current look of the check is look 2", intake.LookIDRule} {
		if !strings.Contains(result.Refusal.Message, want) {
			t.Fatalf("the refusal is %q, want it to say %q", result.Refusal.Message, want)
		}
	}
	for _, id := range []string{first.LookID, second.LookID} {
		if strings.Contains(result.Refusal.Message, id) {
			t.Fatalf("the refusal is %q, which holds a look id", result.Refusal.Message)
		}
	}
	if after := productionCheck(t, rig.pool, "LEGION-209"); !reflect.DeepEqual(after, second) {
		t.Fatalf("the check after the overtaken report = %+v, want it unchanged: %+v", after, second)
	}
}

func TestTheTestersFailedClaimClosesTheCheckOfItsLook(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	merged := storedIssue(t, rig.pool, "LEGION-209").Phase
	rig.apply("implementer-failed", failedClaim("LEGION-209", claim.RoleImplementer))
	if check := productionCheck(t, rig.pool, "LEGION-209"); !check.Open() || !check.LookOpen {
		t.Fatalf("the check after the implementer's claim failed = %+v, want look 1 still open", check)
	}
	rig.apply("tester-failed", failedClaim("LEGION-209", claim.RoleTester))
	check := productionCheck(t, rig.pool, "LEGION-209")
	if check.Open() || check.Outcome != record.CheckNotRun || check.Looks != 1 || check.LookOpen || check.WakeAt != nil {
		t.Fatalf("the check after the tester's claim failed = %+v, want it closed as not run at look 1 with no wake", check)
	}
	if wakes := checkWakeRows(t, rig.pool, "LEGION-209"); len(wakes) != 0 {
		t.Fatalf("check_wake rows after the failed claim = %+v, want none: no look retries the claim", wakes)
	}
	retired := superviseRowsOf(t, rig.pool, "LEGION-209", "retire_look")
	if len(retired) != 1 || retired[0].Role != claim.RoleTester || retired[0].CheckLook != 1 || !retired[0].CheckOpenedAt.Equal(checkOpened) || retired[0].Reported {
		t.Fatalf("retire_look rows = %+v, want one, unreported, of the tester's look 1 of the check opened at %s", retired, checkOpened)
	}
	if suspends, closes := superviseRowsOf(t, rig.pool, "LEGION-209", "end_session"), superviseRequests(t, rig.pool, "issue_close")["LEGION-209/tester"]; len(suspends) != 0 || closes != 0 {
		t.Fatalf("suspend rows %+v and %d issue_close rows of the tester, want neither: the failed look ends its task, not the tester's claim", suspends, closes)
	}
	if got := issueSuspensions(t, rig.pool, "LEGION-209"); len(got) != 1 || got[0].Generation != 7 || got[0].TreeGeneration != 7 {
		t.Fatalf("issue suspensions = %+v, want one row of the check's run: its last check closed, as a report's close of it does", got)
	}
	if got := storedIssue(t, rig.pool, "LEGION-209").Phase; got != merged {
		t.Fatalf("the child's phase = %s; want %s, as the merge left it: the failed look holds nothing", got, merged)
	}
	died := noticesOfKind(t, rig.pool, "LEGION-209", "worker-died")
	if len(died) != 1 || containsNotice(noticeKinds(t, rig.pool, "LEGION-209"), "held") {
		t.Fatalf("worker-died notices %+v, want one and no held notice for a check look", died)
	}
	for _, want := range []string{"production check look 1 lost its tester: ", "its cause is never_registered",
		"the check closed as not run, since Legion starts no production look"} {
		if !strings.Contains(died[0].Reason, want) {
			t.Errorf("the worker-died notice reads %q, want it to say %q", died[0].Reason, want)
		}
	}
	if strings.Contains(died[0].Reason, "retries") {
		t.Errorf("the worker-died notice reads %q, which promises a retry", died[0].Reason)
	}
}

func TestACheckRecordingTheImplementerTakesItsReport(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	seedAt(t, rig.pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
	parent := "LEGION-208"
	seedAt(t, rig.pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Verifying, Generation: 7, Status: "in_progress", Rank: "V", LastDispatchSeq: 2}, phase.Verifying)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209", HeadSHA: "head-43", MergeSHA: "merge-43", Failing: []string{}})
	opened := checkOpened
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(t.Context(), tx, record.ProductionCheck{
			Issue: "LEGION-209", Project: "LEGION", Tree: "LEGION-208", Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43",
			OpenedAt: opened, BoundAt: opened, Role: claim.RoleImplementer, Looks: 1, LookOpen: true, LookWakeAt: &opened,
			LastWakeKind: wakeMerge, LastWakeDetail: "merge-43", LastWakeAt: &opened,
		})
	})

	rig.clock.now = checkOpened.Add(time.Hour)
	rig.apply("pass", intake.CheckReport{Issue: "LEGION-209", Look: 1, Verdict: "pass", Summary: "seen in production"})
	check := productionCheck(t, rig.pool, "LEGION-209")
	if check.Open() || check.Outcome != record.CheckRecorded {
		t.Fatalf("the check after the implementer's pass = %+v, want it closed as recorded", check)
	}
	if retired := superviseRowsOf(t, rig.pool, "LEGION-209", "retire_look"); len(retired) == 0 || retired[0].Role != claim.RoleImplementer {
		t.Fatalf("retire_look rows = %+v, want the implementer's look retired: the check's own role is the implementer", retired)
	}
	if got := superviseRequests(t, rig.pool, "issue_close"); len(got) != 0 {
		t.Fatalf("issue_close rows = %v, want none: a check's close ends no claim", got)
	}
}

func TestAReopenedRootsCheckStartsNoLookWhileItRunsAgain(t *testing.T) {
	t.Parallel()
	rig := rootCheckRig(t)
	if _, err := rig.pool.Exec(context.Background(), "update issues set generation = 8, phase = 'admitted', issue_state = 'admitted', status = 'todo', linger_until = null where key = 'LEGION-208'"); err != nil {
		t.Fatal(err)
	}
	before := len(superviseRowsOf(t, rig.pool, "LEGION-208", "end_session"))
	suspensions := len(issueSuspensions(t, rig.pool, "LEGION-208"))

	rig.apply("implementer-failed", failedClaim("LEGION-208", claim.RoleImplementer))
	if check := productionCheck(t, rig.pool, "LEGION-208"); !check.Open() || !check.LookOpen {
		t.Fatalf("the check after the implementer's claim failed while the root runs again = %+v, want its look still open", check)
	}
	if containsNotice(noticeKinds(t, rig.pool, "LEGION-208"), "worker-died") {
		t.Fatalf("notices %v after the implementer's claim failed, want no worker-died: the run stands at admitted, which the implementer does not work", noticeKinds(t, rig.pool, "LEGION-208"))
	}

	rig.apply("pending", intake.CheckReport{Issue: "LEGION-208", Look: 1, OpenedAt: checkOpened, Verdict: "pending", Summary: "not deployed yet"})
	check := productionCheck(t, rig.pool, "LEGION-208")
	if check.Open() || check.Outcome != record.CheckNotRun || check.Looks != 1 || check.LookOpen {
		t.Fatalf("the check after its look's pending = %+v, want it closed as not run at look 1", check)
	}
	if got := len(superviseRowsOf(t, rig.pool, "LEGION-208", "end_session")); got != before {
		t.Fatalf("suspend rows = %d, want %d: the look's end suspends nothing of a run", got, before)
	}
	if got := len(issueSuspensions(t, rig.pool, "LEGION-208")); got != suspensions {
		t.Fatalf("issue suspensions = %d, want %d: the pod is the run's", got, suspensions)
	}

	if got := superviseRequests(t, rig.pool, "issue_close"); got["LEGION-208/implementer"] != 0 {
		t.Fatalf("issue_close rows = %v, want none for the implementer the run reuses", got)
	}
}

func TestADoneChildSetDoneAgainKeepsItsChecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		left               string
		opened, generation uint64
	}{
		{name: "a check this release opened and recorded", opened: 7, generation: 7},
		{name: "a recorded check the release before this one opened, with no generation of this release", left: "generation = 0", opened: 7},
		{name: "a recorded check an older binary opened and closed before this release",
			left: "opened_generation = null, look_id = null, look_id_look = null, look_id_opened_at = null, generation = 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := nativeChildCheckRig(t)
			rig.apply("report", intake.CheckReport{Issue: "LEGION-209", Look: 1, Verdict: "pass", Summary: "seen"})
			close := nativeChildVerifiedClose(t, rig)
			before := lastOutboxID(t, rig.pool)
			mustTake(t, "the same verified close again", rig.apply("child-verified-close-replay", close))
			if got := supervisesSince(t, rig.pool, waitChild, before); len(got) != 0 {
				t.Fatalf("replaying the verified close queued supervision %+v", got)
			}
			if tc.left != "" {
				if _, err := rig.pool.Exec(context.Background(), "update production_checks set "+tc.left+" where issue = 'LEGION-209'"); err != nil {
					t.Fatal(err)
				}
			}
			recorded := productionCheck(t, rig.pool, "LEGION-209")
			if recorded.Open() || recorded.OpenedGeneration != tc.opened || recorded.Generation != tc.generation {
				t.Fatalf("the recorded check = %+v, want it closed at opened generation %d and generation %d", recorded, tc.opened, tc.generation)
			}
			bounds := outboxKindCount(t, rig.pool, "LEGION-209", record.OutboxKindCheckBound)

			rig.apply("parked", intake.DispatchIssue{Key: "LEGION-209", Seq: 3, Type: "issue.updated", Status: "backlog", Title: "child", Parent: "LEGION-208", Rank: "V"})
			if _, err := rig.pool.Exec(context.Background(), "update issues set status = 'backlog', dispatch_status = 'backlog', last_dispatch_seq = 3 where key = 'LEGION-209'"); err != nil {
				t.Fatal(err)
			}
			suspended := len(issueSuspensions(t, rig.pool, "LEGION-209"))
			plannerCloses := superviseRequests(t, rig.pool, "issue_close")["LEGION-209/planner"]
			rig.apply("done-again", intake.DispatchIssue{Key: "LEGION-209", Seq: 4, Type: "issue.updated", Status: "done", Title: "child", Parent: "LEGION-208", Rank: "V"})
			if got := superviseRequests(t, rig.pool, "issue_close"); got["LEGION-209/planner"] != plannerCloses+1 {
				t.Fatalf("issue_close rows = %v, want the new done after backlog to queue exactly one additional planner close", got)
			}
			check := productionCheck(t, rig.pool, "LEGION-209")
			if check.Open() || check.Outcome != recorded.Outcome || !check.OpenedAt.Equal(recorded.OpenedAt) || check.Looks != recorded.Looks {
				t.Fatalf("the check after the child was set done again = %+v, want the recorded one kept: %+v", check, recorded)
			}
			if got := outboxKindCount(t, rig.pool, "LEGION-209", record.OutboxKindCheckBound); got != bounds {
				t.Fatalf("check_bound rows = %d, want %d: no second check was opened", got, bounds)
			}
			if starts := superviseRowsOf(t, rig.pool, "LEGION-209", "start"); len(starts) != 1 {
				t.Fatalf("start rows = %+v, want look 1's alone", starts)
			}
			if got := issueSuspensions(t, rig.pool, "LEGION-209")[suspended:]; len(got) != 1 {
				t.Fatalf("issue suspensions of the second done = %+v, want one: the check of its merge has closed, so the pod is free", got)
			}
		})
	}
}

func TestReenterChildKeepsItsOpenCheckAndItsLook(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	before := productionCheck(t, rig.pool, "LEGION-209")
	retires := len(superviseRowsOf(t, rig.pool, "LEGION-209", "retire_look"))
	looks := len(lookStarts(t, rig.pool, "LEGION-209"))
	reenterChild(t, rig)
	check := productionCheck(t, rig.pool, "LEGION-209")
	if check == nil || !check.Open() || !check.OpenedAt.Equal(before.OpenedAt) || check.Looks != 1 || !check.LookOpen ||
		check.CurrentLookID() == "" || check.CurrentLookID() != before.CurrentLookID() {
		t.Fatalf("the re-entered child's check = %+v, want the check opened at %s open at look 1, its look open with the same look id", check, before.OpenedAt)
	}
	var generation uint64
	var childPhase phase.Phase
	if err := rig.pool.QueryRow(context.Background(), "select generation, phase from issues where key = 'LEGION-209'").Scan(&generation, &childPhase); err != nil || generation != 8 || childPhase != phase.Admitted {
		t.Fatalf("the re-entered child = generation %d in %s, %v; want generation 8 admitted", generation, childPhase, err)
	}
	if got := superviseRowsOf(t, rig.pool, "LEGION-209", "retire_look")[retires:]; len(got) != 1 || got[0].Role != claim.RoleTester ||
		got[0].CheckLook != 1 || !got[0].CheckOpenedAt.Equal(before.OpenedAt) || got[0].Reported {
		t.Fatalf("retire_look rows of the re-entry = %+v, want one, unreported, of the tester's look 1 of the check opened at %s", got, before.OpenedAt)
	}
	if got := superviseRequests(t, rig.pool, "issue_close"); got["LEGION-209/tester"] != 0 {
		t.Fatalf("issue_close rows = %v, want none for the tester the rerun reuses", got)
	}
	if got := len(lookStarts(t, rig.pool, "LEGION-209")); got != looks {
		t.Fatalf("look start rows after the re-entry = %d, want %d: the re-entry starts no look", got, looks)
	}

	if suspends := superviseRowsOf(t, rig.pool, "LEGION-209", "end_session"); len(suspends) != 0 {
		t.Fatalf("suspend rows = %+v, want none while the child is back in the workflow", suspends)
	}
	if got := issueSuspensions(t, rig.pool, "LEGION-209"); len(got) != 0 {
		t.Fatalf("issue suspensions = %+v, want none: the pod is the new run's", got)
	}
}

func handOverReadmits(t *testing.T, rig checkRig) {
	t.Helper()
	child := issueRecord(t, rig.pool, "LEGION-209")
	child.Tree, child.Generation, child.Phase = "LEGION-209", child.Generation+1, phase.Admitted
	child.Status, child.DispatchStatus, child.HandedOver, child.HandedOverFrom = "todo", "todo", true, "LEGION-208"
	child.LingerUntil, child.LastDispatchSeq = nil, 5
	seedIssue(t, rig.pool, *child)
	if _, err := rig.pool.Exec(context.Background(), "delete from handovers where issue = 'LEGION-209'"); err != nil {
		t.Fatal(err)
	}
	seedSlot(t, rig.pool, record.Slot{Issue: "LEGION-209", Index: 1})
}

func reenterChild(t *testing.T, rig checkRig) {
	t.Helper()
	seedSlot(t, rig.pool, record.Slot{Issue: "LEGION-208", Index: 0})
	child := issueRecord(t, rig.pool, "LEGION-209")
	applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.ReenterChild(ctx, tx, *child, intake.DispatchIssue{Key: "LEGION-209", Seq: 3, Type: "issue.updated", Status: "todo", StatusChanged: true,
			Title: "child", Parent: "LEGION-208", Rank: "V"})
	})
}

func lookStarts(t *testing.T, pool *pgxpool.Pool, issue string) []record.SuperviseRequest {
	t.Helper()
	var looks []record.SuperviseRequest
	for _, start := range superviseRowsOf(t, pool, issue, "start") {
		if start.CheckLook > 0 {
			looks = append(looks, start)
		}
	}
	return looks
}

func lastOutboxID(t *testing.T, q outboxReader) int64 {
	t.Helper()
	var id int64
	if err := q.QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox").Scan(&id); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	return id
}

func closeAndSuspendRows(t *testing.T, pool *pgxpool.Pool, after int64) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select issue || ' ' || kind || ' ' || payload::text from outbox where id > $1
		and (kind in ('issue_suspend', 'dispatch_status') or (kind = 'supervise' and payload->>'op' in ('issue_close', 'end_session')))
		order by id`, after)
	if err != nil {
		t.Fatalf("read the close and suspend rows: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect the close and suspend rows: %v", err)
	}
	return got
}

func checkCloseLines(journal, issue string) []string {
	var closes []string
	for _, line := range strings.Split(journal, "\n") {
		if strings.Contains(line, `msg="workflow: production check closed" issue=`+issue+" ") {
			closes = append(closes, line)
		}
	}
	return closes
}

func outboxKindCount(t *testing.T, pool *pgxpool.Pool, issue string, kind record.OutboxKind) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind = $2", issue, string(kind)).Scan(&count); err != nil {
		t.Fatalf("count outbox rows of kind %s for %s: %v", kind, issue, err)
	}
	return count
}

func takeMergeOf(t *testing.T, rig checkRig, issue string, number int, mergeSHA string) {
	t.Helper()
	takeMergeAt(t, rig, issue, number, mergeSHA, false)
}

func takeMergeAt(t *testing.T, rig checkRig, issue string, number int, mergeSHA string, final bool) {
	t.Helper()
	if _, err := rig.pool.Exec(t.Context(), `update pull_requests set state = 'merged', merge_sha = $3 where repo = 'sjawhar/legion' and number = $1 and issue = $2`,
		number, issue, mergeSHA); err != nil {
		t.Fatalf("record the merge of #%d: %v", number, err)
	}
	if err := store.TransactScoped(rig.engine.OpenFact(t.Context()), testpg.ForProject(rig.pool), "the test's merge take", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Issue(ctx, tx, issue)
		if err != nil || stored == nil {
			return fmt.Errorf("read %s: %v", issue, err)
		}
		return rig.engine.TakeMerge(ctx, tx, *stored, "default", "sjawhar/legion", number, final)
	}); err != nil {
		t.Fatalf("take the merge of #%d for %s: %v", number, issue, err)
	}
}
