package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const stallGapIssue = "LEGION-208"

func stallGapConflictRows(t *testing.T, pool *pgxpool.Pool) []record.RoleMessage {
	t.Helper()
	var rows []record.RoleMessage
	for _, row := range queuedRows(t, pool) {
		if msg, ok := row.payload.(record.RoleMessage); ok && msg.Conflict != nil {
			if row.issue != stallGapIssue {
				t.Fatalf("conflict message %+v queued on %s, want %s", msg, row.issue, stallGapIssue)
			}
			rows = append(rows, msg)
		}
	}
	return rows
}

func stallGapAssertNotices(t *testing.T, pool *pgxpool.Pool, want ...record.RoleMessage) {
	t.Helper()
	if got := stallGapConflictRows(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("ordinary conflict rows = %+v, want %+v", got, want)
	}
}

func stallGapNotice(t *testing.T, to claim.Role, at phase.Phase, head string) record.RoleMessage {
	t.Helper()
	return record.RoleMessage{
		Role:     treeRoleToken(t, stallGapIssue, to),
		Body:     record.ConflictNotice(&record.PullRequest{Repo: "sjawhar/legion", Number: 42, HeadSHA: head, Base: "main"}),
		Conflict: &record.ConflictDelivery{Generation: 1, Phase: at, Repo: "sjawhar/legion", Number: 42, Head: head},
	}
}

func stallGapNoChecksRedNotice(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if got := noticeCount(t, pool, "checks-red"); got != 0 {
		t.Fatalf("architect checks-red rows = %d, want none", got)
	}
}

func TestStallProducerEarlyBaseAnswerKeepsOriginalFirstRead(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	read := conflictingRead()
	applyRefusingNothing(t, pool, readsAfter(0), read)
	var baseReads []string
	engine := readingEngine(&baseReads)
	engine.cfg.Clock = func() time.Time { return firstConflictRead.Add(30 * time.Second) }
	applyRefusingNothing(t, pool, engine, basePushOntoMain, read)
	if !reflect.DeepEqual(baseReads, []string{"sjawhar/legion#42"}) {
		t.Fatalf("base push asked for reads of %v, want [sjawhar/legion#42]", baseReads)
	}
	pr := recordedPR(t, pool, stallGapIssue)
	if first := pr.ConflictRead; first == nil || first.Head != conflictHead || first.Base != "main" || !first.At.Equal(firstConflictRead) {
		t.Fatalf("first read after early base answer = %+v, want original read of %s on main at %s", first, conflictHead, firstConflictRead)
	}
	if pr.ConflictingHead != "" || pr.ConflictNotice != nil {
		t.Fatalf("early base answer confirmed %q and assigned %+v; want neither", pr.ConflictingHead, pr.ConflictNotice)
	}
	if due := conflictConfirms(t, pool); len(due) != 1 || !due[0].Equal(firstConflictRead.Add(time.Minute)) {
		t.Fatalf("confirmation due at %v, want only the original minute deadline", due)
	}
	var confirms []record.ConflictConfirm
	for _, row := range queuedRows(t, pool) {
		if confirm, ok := row.payload.(record.ConflictConfirm); ok {
			confirms = append(confirms, confirm)
		}
	}
	if len(confirms) != 1 || confirms[0].Head != conflictHead || confirms[0].Number != 42 || !confirms[0].FirstReadAt.Equal(firstConflictRead) {
		t.Fatalf("confirmation rows = %+v, want one tied to the original read of #42 at %s", confirms, conflictHead)
	}
	stallGapAssertNotices(t, pool)
	stallGapNoChecksRedNotice(t, pool)

	applyRefusingNothing(t, pool, readsAfter(time.Minute), read)
	if got := recordedPR(t, pool, stallGapIssue); got.ConflictingHead != conflictHead || got.ConflictRead != nil {
		t.Fatalf("minute answer: confirmed head %q, first read %+v; want %s confirmed", got.ConflictingHead, got.ConflictRead, conflictHead)
	}
	assertPhase(t, pool, phase.Testing)
	stallGapAssertNotices(t, pool, stallGapNotice(t, claim.RoleTester, phase.Testing, conflictHead))
	stallGapNoChecksRedNotice(t, pool)
}

func TestAConflictNoticeFollowsTheWorkIntoTesting(t *testing.T) {
	t.Parallel()
	pool := plannedConflictIssue(t, phase.Implementing, settledGreen("lint"), "implementer", "tester")
	confirmsConflict(t, pool)
	implementer := stallGapNotice(t, claim.RoleImplementer, phase.Implementing, conflictHead)
	stallGapAssertNotices(t, pool, implementer)

	completesImplementingAt(t, pool)
	assertPhase(t, pool, phase.Testing)
	if pr := recordedPR(t, pool, stallGapIssue); pr.ConflictingHead != conflictHead {
		t.Fatalf("after entry to testing, conflict = %q, want %s", pr.ConflictingHead, conflictHead)
	}
	stallGapAssertNotices(t, pool, implementer, stallGapNotice(t, claim.RoleTester, phase.Testing, conflictHead))
	stallGapNoChecksRedNotice(t, pool)
}

func TestStallProducerPlannerAfterImplementer(t *testing.T) {
	t.Parallel()
	pool := plannedConflictIssue(t, phase.Planning, settledGreen("lint"), "implementer", "planner", "tester")
	if pr := recordedPR(t, pool, stallGapIssue); pr.ConflictingHead != "" {
		t.Fatalf("before confirmation, conflict = %q, want none", pr.ConflictingHead)
	}
	confirmsConflict(t, pool)
	stallGapAssertNotices(t, pool, stallGapNotice(t, claim.RolePlanner, phase.Planning, conflictHead))
	stallGapNoChecksRedNotice(t, pool)
	if pr := recordedPR(t, pool, stallGapIssue); pr.ConflictingHead != conflictHead {
		t.Fatalf("after confirmation, conflict = %q, want %s", pr.ConflictingHead, conflictHead)
	}
}

func TestStallProducerAttempt8CurrentPolicy(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	standsIn(t, pool, phase.Implementing, "in_progress")
	heads := []string{conflictHead, forwardHead, headThree, strings.Repeat("4", 40)}
	check := func(at phase.Phase, head string, answer record.Mergeability, confirmed bool) {
		t.Helper()
		assertPhase(t, pool, at)
		pr := recordedPR(t, pool, stallGapIssue)
		if pr.HeadSHA != head || pr.Mergeability != answer || (pr.ConflictingHead == head) != confirmed {
			t.Fatalf("in %s: head %q, answer %s, conflict %q; want %s, %s, current conflict %t",
				at, pr.HeadSHA, pr.Mergeability, pr.ConflictingHead, head, answer, confirmed)
		}
		if pr.ConflictNotice != nil && (pr.ConflictNotice.Delivered || pr.ConflictNotice.SentLaunch != 0) {
			t.Fatalf("undrained replay recorded delivery: %+v", pr.ConflictNotice)
		}
	}
	open := intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: claim.IssueBranch(stallGapIssue),
		Base: "main", HeadSHA: heads[0], UpdatedAt: firstConflictRead.Add(-time.Minute)}
	applyRefusingNothing(t, pool, readsAfter(0), open)
	if pr := recordedPR(t, pool, stallGapIssue); pr.HeadSHA != heads[0] || pr.State != record.PullRequestOpen {
		t.Fatalf("opened pull request = %+v, want open at %s", pr, heads[0])
	}
	confirmsConflict(t, pool)
	check(phase.Implementing, heads[0], record.MergeabilityConflicting, true)
	completesImplementingAt(t, pool)
	check(phase.Testing, heads[0], record.MergeabilityConflicting, true)
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.ClaimReady{Issue: stallGapIssue, Role: claim.RoleTester, Launch: 1},
		conflictingRead())
	implementer := stallGapNotice(t, claim.RoleImplementer, phase.Implementing, heads[0])
	stallGapAssertNotices(t, pool, implementer, stallGapNotice(t, claim.RoleTester, phase.Testing, heads[0]))

	for i, head := range heads[1:] {
		elapsed := time.Duration(i+1) * time.Hour
		applyRefusingNothing(t, pool, readsAfter(elapsed), intake.PullRequestSynchronized{
			Repo: open.Repo, Number: open.Number, Branch: open.Branch, Base: open.Base,
			HeadSHA: head, Before: heads[i], Sender: "legion-tester[bot]", UpdatedAt: firstConflictRead.Add(elapsed),
		})
		if got := recordedPR(t, pool, stallGapIssue).HeadSHA; got != head {
			t.Fatalf("synchronize %d recorded head %q, want %s", i+1, got, head)
		}
		if i == 0 {
			read := conflictingRead()
			read.HeadSHA = head
			applyRefusingNothing(t, pool, readsAfter(elapsed+time.Second), read)
			applyRefusingNothing(t, pool, readsAfter(elapsed+time.Second+time.Minute), read)
			check(phase.Testing, head, record.MergeabilityConflicting, true)
		} else {
			applyRefusingNothing(t, pool, readsAfter(elapsed+time.Second), stallGapCleanRead(head, elapsed+time.Second))
			check(phase.Testing, head, record.MergeabilityMergeable, false)
		}
	}

	var baseReads []string
	engine := readingEngine(&baseReads)
	engine.cfg.Clock = func() time.Time { return firstConflictRead.Add(4 * time.Hour) }
	applyRefusingNothing(t, pool, engine, basePushOntoMain)
	if !reflect.DeepEqual(baseReads, []string{"sjawhar/legion#42"}) {
		t.Fatalf("base-only push asked for reads of %v, want [sjawhar/legion#42]", baseReads)
	}
	read := conflictingRead()
	read.HeadSHA = heads[3]
	applyRefusingNothing(t, pool, engine, read)
	applyRefusingNothing(t, pool, readsAfter(4*time.Hour+time.Minute), read)
	check(phase.Testing, heads[3], record.MergeabilityConflicting, true)
	notices := []record.RoleMessage{
		implementer,
		stallGapNotice(t, claim.RoleTester, phase.Testing, heads[0]),
		stallGapNotice(t, claim.RoleTester, phase.Testing, heads[1]),
		stallGapNotice(t, claim.RoleTester, phase.Testing, heads[3]),
	}
	stallGapAssertNotices(t, pool, notices...)

	applyRefusingNothing(t, pool, readsAfter(4*time.Hour+2*time.Minute), stallGapTesterReport(t, heads[3], "fail"))
	check(phase.Implementing, heads[3], record.MergeabilityConflicting, true)
	stallGapAssertNotices(t, pool, append(notices, stallGapNotice(t, claim.RoleImplementer, phase.Implementing, heads[3]))...)
	if got := noticeCount(t, pool, "checks-red"); got != 0 {
		t.Fatalf("undrained incident queued %d architect checks-red rows, want none", got)
	}
	if issue := storedIssue(t, pool, stallGapIssue); issue.Hold != nil {
		t.Fatalf("after tester failure: issue hold = %+v, want none", issue.Hold)
	}
}

func stallGapCleanRead(head string, elapsed time.Duration) intake.PullRequestMergeability {
	return intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: head,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: firstConflictRead.Add(elapsed)}
}

func stallGapTesterReport(t *testing.T, head, verdict string) intake.HandoffComplete {
	t.Helper()
	return intake.HandoffComplete{Generation: 1, Issue: stallGapIssue,
		Role: claim.RoleTester, Claim: seededClaim(t, claim.RoleTester), Summary: "tested", Verdict: verdict,
		Commit: head, HandoffRecord: "test-1", HandoffVersion: 1}
}

func TestStallProducerTestingReportBeforePullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		verdict string
		want    phase.Phase
	}{{"pass", phase.Reviewing}, {"fail", phase.Implementing}} {
		t.Run(tc.verdict, func(t *testing.T) {
			pool := migratedPool(t)
			standsIn(t, pool, phase.Testing, "testing")
			stallGapAssertNoPullRequest(t, pool)
			applyRefusingNothing(t, pool, readsAfter(time.Minute), stallGapTesterReport(t, conflictHead, tc.verdict))
			assertPhase(t, pool, tc.want)
			stallGapAssertNoPullRequest(t, pool)
		})
	}
}

func TestStallProducerOwnerSignsOffBeforePullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	standsIn(t, pool, phase.Accepting, "needs_review")
	stallGapAssertNoPullRequest(t, pool)
	engine := readsAfter(time.Minute)
	fact := rootsSignOff(t, pool, engine, stallGapIssue)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		refusal, accepts, err := engine.SignOffRefusal(t.Context(), tx, fact)
		if err != nil || refusal != nil || !accepts {
			t.Fatalf("sign-off gate = %t, refusal %+v, error %v; want acceptance without a pull request", accepts, refusal, err)
		}
		return nil
	})
	applyRefusingNothing(t, pool, engine, fact)
	assertPhase(t, pool, phase.Retro)
	stallGapAssertNoPullRequest(t, pool)
}

func stallGapAssertNoPullRequest(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from pull_requests where issue = $1`, stallGapIssue).Scan(&count); err != nil || count != 0 {
		t.Fatalf("pull requests of %s = %d, error %v; want none", stallGapIssue, count, err)
	}
	stallGapAssertNotices(t, pool)
	stallGapNoChecksRedNotice(t, pool)
}

func TestStallProducerHeldMergeClearsHoldAndVerifies(t *testing.T) {
	t.Parallel()
	pr := settledGreen("ci")
	pr.Mergeability, pr.MergeState, pr.HeadChecks = record.MergeabilityMergeable, record.MergeStateClean, record.HeadChecksConcluded
	pool := seedConflictIssue(t, phase.Merging, "retro", pr)
	holdFrom(t, pool, stallGapIssue, phase.Merging)
	assertPhase(t, pool, phase.Held)
	if issue := storedIssue(t, pool, stallGapIssue); issue.Hold == nil || issue.Hold.From != phase.Merging {
		t.Fatalf("before merge: hold = %+v, want held from merging", issue.Hold)
	}
	const mergeSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	engine := readsAfter(time.Minute)
	engine.cfg.ProductionCheckRole = ""
	applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42,
		HeadSHA: conflictHead, MergeSHA: mergeSHA, MergedAt: engine.now()})
	assertPhase(t, pool, phase.Verifying)
	if pr := recordedPR(t, pool, stallGapIssue); pr.State != record.PullRequestMerged || pr.HeadSHA != conflictHead || pr.MergeSHA != mergeSHA ||
		pr.ConflictRead != nil || pr.ConflictingHead != "" || pr.ConflictNotice != nil {
		t.Fatalf("record after held merge does not stand merged at %s (%s) without conflict state: %+v", conflictHead, mergeSHA, pr)
	}
	stallGapAssertNotices(t, pool)
	stallGapNoChecksRedNotice(t, pool)
	if issue := storedIssue(t, pool, stallGapIssue); issue.Hold != nil {
		t.Fatalf("the merge entered verifying with a hold: %+v", issue.Hold)
	}

	engine = readsAfter(2 * time.Minute)
	engine.cfg.ProductionCheckRole = ""
	applyRefusingNothing(t, pool, engine, intake.CloseChecksRead{Issue: stallGapIssue, Generation: 1, ReadAt: engine.now(),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: stallGapIssue}}})
	assertPhase(t, pool, phase.Done)
	if issue := storedIssue(t, pool, stallGapIssue); issue.Hold != nil {
		t.Fatalf("terminal issue retains hold: %+v", issue.Hold)
	}
	stallGapAssertNotices(t, pool)
	stallGapNoChecksRedNotice(t, pool)
}

func TestStallProducerApprovalWaitsForDecisiveSameHeadRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		value record.Mergeability
		state record.MergeState
	}{{"unknown", record.MergeabilityUnknown, record.MergeStateUnknown}, {"first_conflicting", record.MergeabilityConflicting, record.MergeStateDirty}} {
		t.Run(tc.name, func(t *testing.T) {
			pool := seedConflictIssue(t, phase.Reviewing, "needs_review", settledGreen("ci"))
			applyRefusingNothing(t, pool, readsAfter(0), stallGapCleanRead(conflictHead, 0))
			applyRefusingNothing(t, pool, readsAfter(time.Minute), reviewerCompletesAt(conflictHead))
			assertPhase(t, pool, phase.Reviewing)
			read := conflictingRead()
			read.Mergeable, read.MergeState, read.ReadAt = tc.value, tc.state, firstConflictRead.Add(2*time.Minute)
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), read)
			pr := recordedPR(t, pool, stallGapIssue)
			if pr.HeadSHA != conflictHead || pr.Mergeability != tc.value || pr.MergeState != tc.state ||
				!pr.StateReadAt.Equal(read.ReadAt) || !pr.EvidenceReadAt.Equal(read.ReadAt) || pr.ConflictingHead != "" {
				t.Fatalf("after newer %s: head %q, mergeability %s, state %s, read %s, evidence %s, confirmed %q",
					tc.name, pr.HeadSHA, pr.Mergeability, pr.MergeState, pr.StateReadAt, pr.EvidenceReadAt, pr.ConflictingHead)
			}
			if tc.name == "first_conflicting" {
				if first := pr.ConflictRead; first == nil || first.Head != conflictHead || first.Base != "main" || !first.At.Equal(read.ReadAt) {
					t.Fatalf("first conflicting read = %+v, want %s on main at %s", first, conflictHead, read.ReadAt)
				}
			} else if pr.ConflictRead != nil {
				t.Fatalf("unknown answer made a first conflict read: %+v", pr.ConflictRead)
			}
			if reviewer := phaseRowOf(t, pool, claim.RoleReviewer); reviewer.HandoffRecord != "review-1" || reviewer.HandoffVersion != 1 || reviewer.HandoffCommit != conflictHead {
				t.Fatalf("newer read changed the reviewer's technical handoff: %+v", reviewer)
			}
			assertPhase(t, pool, phase.Reviewing)
			if outcome := classify.MergeOutcomeOf(pr, read.ReadAt); outcome != classify.MergeWaitsQuietly {
				t.Fatalf("GitHub's merge outcome after newer %s = %v, want a quiet wait", tc.name, outcome)
			}
			approvesAsTheReviewer(t, pool, readsAfter(2*time.Minute+time.Second), 1, conflictHead, read.ReadAt.Add(time.Second))
			assertPhase(t, pool, phase.Reviewing)
			if decision := reviewerDecision(t, pool); decision == nil || decision.Head != conflictHead || decision.State != "approved" {
				t.Fatalf("approval = %+v, want a recorded approval waiting for Dispatch", decision)
			}
			stallGapAssertNotices(t, pool)
			stallGapNoChecksRedNotice(t, pool)
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), stallGapCleanRead(conflictHead, 3*time.Minute))
			assertPhase(t, pool, phase.Reviewing)
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), heldAnswer(1, statesRepo, conflictHead, "ci", dispatchPassed, "ci"))
			assertPhase(t, pool, phase.Accepting)
		})
	}
}

func TestAFailedCheckRemainsRecordedWhenAReviewHeadConflicts(t *testing.T) {
	t.Parallel()
	pr := settledGreen("ci")
	pr.CheckRuns[0].Conclusion, pr.Failing = record.RunFailed, []string{"ci"}
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", pr)
	applyRefusingNothing(t, pool, readsAfter(-time.Minute), reviewerCompletesAt(conflictHead), basePushOntoMain)
	confirmsConflict(t, pool)
	assertPhase(t, pool, phase.Reviewing)
	got := recordedPR(t, pool, stallGapIssue)
	if got.ConflictingHead != conflictHead || len(got.CheckRuns) != 1 || got.CheckRuns[0].Name != "ci" ||
		got.CheckRuns[0].Head != conflictHead || got.CheckRuns[0].Conclusion != record.RunFailed {
		t.Fatalf("reviewed conflict = %q, runs = %+v; want confirmed %s and failed ci on that head",
			got.ConflictingHead, got.CheckRuns, conflictHead)
	}
	stallGapNoChecksRedNotice(t, pool)
	stallGapAssertNotices(t, pool, stallGapNotice(t, claim.RoleReviewer, phase.Reviewing, conflictHead))
}
