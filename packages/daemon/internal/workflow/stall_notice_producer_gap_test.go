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

func stallGapNoMergeMessages(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if got := mergeForwardMessages(t, pool); len(got) != 0 {
		t.Fatalf("merge-forward messages = %+v, want none", got)
	}
	if got := noticeCount(t, pool, "checks-red"); got != 0 {
		t.Fatalf("architect checks-red rows = %d, want none", got)
	}
}

func TestStallProducerEarlyBaseAnswerKeepsOriginalFirstRead(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	read := conflictingRead(&record.BaseRules{Required: []string{"ci"}})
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
	if pr.ConflictingHead != "" || pr.ConflictNotice != nil || pr.MergeForward != nil {
		t.Fatalf("early base answer confirmed %q, assigned %+v, asked %+v; want none", pr.ConflictingHead, pr.ConflictNotice, pr.MergeForward)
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
	stallGapNoMergeMessages(t, pool)

	applyRefusingNothing(t, pool, readsAfter(time.Minute), read)
	if got := recordedPR(t, pool, stallGapIssue); got.ConflictingHead != conflictHead || got.ConflictRead != nil {
		t.Fatalf("minute answer: confirmed head %q, first read %+v; want %s confirmed", got.ConflictingHead, got.ConflictRead, conflictHead)
	}
	assertPhase(t, pool, phase.Testing)
	stallGapAssertNotices(t, pool, stallGapNotice(t, claim.RoleTester, phase.Testing, conflictHead))
	stallGapNoMergeMessages(t, pool)
}

func TestStallProducerWithdrawsImplementerAskOnTesting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rules  *record.BaseRules
		why    record.ConflictWhy
		checks []string
	}{
		{"missing_ci", &record.BaseRules{Required: []string{"ci"}}, record.ConflictCheckNotGreen, []string{"ci"}},
		{"strict_only", &record.BaseRules{Strict: true}, record.ConflictRequiresCurrent, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := plannedConflictIssue(t, phase.Implementing, settledGreen("lint"), "implementer", "tester")
			confirmsConflict(t, pool, tc.rules)
			askedOnce(t, pool, phase.Implementing, "in_progress", tc.why, "", tc.checks...)
			stallGapAssertNotices(t, pool)
			ask := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: conflictHead,
				Base: "main", Phase: phase.Implementing, Repo: "sjawhar/legion", PullRequest: 42, Why: tc.why, Checks: tc.checks}

			completesImplementingAt(t, pool)
			assertPhase(t, pool, phase.Testing)
			pr := recordedPR(t, pool, stallGapIssue)
			if pr.ConflictingHead != conflictHead || pr.MergeForward == nil || !pr.MergeForward.Withdrawn ||
				pr.MergeForward.Head != conflictHead || pr.MergeForward.Asked() != claim.RoleImplementer || pr.MergeForward.Phase != phase.Implementing {
				t.Fatalf("after entry to testing: conflict %q, merge forward %+v; want the original withdraw-marked ask", pr.ConflictingHead, pr.MergeForward)
			}
			want := []record.MergeForwardMessage{ask, withdrawnIn(phase.Testing, tc.why)}
			if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
				t.Fatalf("merge-forward rows = %+v, want only %+v", got, want)
			}
			stallGapAssertNotices(t, pool, stallGapNotice(t, claim.RoleTester, phase.Testing, conflictHead))
			if got := noticeCount(t, pool, "checks-red"); got != 0 {
				t.Fatalf("architect checks-red rows = %d, want none", got)
			}
		})
	}
}

func TestStallProducerPlannerAfterImplementer(t *testing.T) {
	t.Parallel()
	pool := plannedConflictIssue(t, phase.Planning, settledGreen("lint"), "implementer", "planner", "tester")
	if pr := recordedPR(t, pool, stallGapIssue); pr.MergeForward != nil || pr.ConflictingHead != "" {
		t.Fatalf("before confirmation: ask = %+v, conflict = %q; want neither", pr.MergeForward, pr.ConflictingHead)
	}
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	askedOnce(t, pool, phase.Planning, "in_progress", record.ConflictCheckNotGreen, claim.RolePlanner, "ci")
	stallGapAssertNotices(t, pool)
	want := "the head " + conflictHead + " conflicts with main (required-check-not-green): the implementer is asked to merge main forward, and the issue stays in planning"
	if reason, at := checksRedNotice(t, pool); reason != want || at != phase.Planning {
		t.Fatalf("checks-red phase %s reason %q, want planning: %q", at, reason, want)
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
	rules := &record.BaseRules{Required: []string{"ci"}}
	confirmsConflict(t, pool, rules)
	check(phase.Implementing, heads[0], record.MergeabilityConflicting, true)
	completesImplementingAt(t, pool)
	check(phase.Testing, heads[0], record.MergeabilityConflicting, true)
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.ClaimReady{Issue: stallGapIssue, Role: claim.RoleTester, Launch: 1},
		conflictingRead(rules))
	stallGapAssertNotices(t, pool, stallGapNotice(t, claim.RoleTester, phase.Testing, heads[0]))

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
			read := conflictingRead(rules)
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
	read := conflictingRead(rules)
	read.HeadSHA = heads[3]
	applyRefusingNothing(t, pool, engine, read)
	applyRefusingNothing(t, pool, readsAfter(4*time.Hour+time.Minute), read)
	check(phase.Testing, heads[3], record.MergeabilityConflicting, true)
	testerRows := []record.RoleMessage{
		stallGapNotice(t, claim.RoleTester, phase.Testing, heads[0]),
		stallGapNotice(t, claim.RoleTester, phase.Testing, heads[1]),
		stallGapNotice(t, claim.RoleTester, phase.Testing, heads[3]),
	}
	stallGapAssertNotices(t, pool, testerRows...)

	applyRefusingNothing(t, pool, readsAfter(4*time.Hour+2*time.Minute), stallGapTesterReport(t, heads[3], "fail"))
	check(phase.Implementing, heads[3], record.MergeabilityConflicting, true)
	stallGapAssertNotices(t, pool, append(testerRows, stallGapNotice(t, claim.RoleImplementer, phase.Implementing, heads[3]))...)
	want := []record.MergeForwardMessage{
		withChecks(implementerAsked(phase.Implementing, record.ConflictCheckNotGreen), "ci"),
		withdrawnIn(phase.Testing, record.ConflictCheckNotGreen),
	}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("undrained incident's merge-forward rows = %+v, want %+v", got, want)
	}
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
	stallGapNoMergeMessages(t, pool)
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
		pr.ConflictRead != nil || pr.ConflictingHead != "" || pr.MergeForward != nil || pr.ConflictNotice != nil {
		t.Fatalf("record after held merge does not stand merged at %s (%s) without conflict state: %+v", conflictHead, mergeSHA, pr)
	}
	stallGapAssertNotices(t, pool)
	stallGapNoMergeMessages(t, pool)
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
	stallGapNoMergeMessages(t, pool)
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
			pending := stallGapCleanRead(conflictHead, 0)
			pending.MergeState, pending.HeadChecks = record.MergeStateBlocked, record.HeadChecksRunning
			applyRefusingNothing(t, pool, readsAfter(0), pending)
			approvesAsTheReviewer(t, pool, readsAfter(time.Minute), conflictHead)
			assertPhase(t, pool, phase.Reviewing)
			read := conflictingRead(&record.BaseRules{Required: []string{"ci"}})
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
			// The workflow core alone judges the approval gate (INFRA-3570 S3, where classify's
			// MergeOutcomeOf is gone): after the newer answer the approved round waits on GitHub's merge
			// state (waitsOnGitHub), and no notice goes out (stallGapAssertNotices below).
			if !waitsOnGitHub(t, pool) {
				t.Fatalf("approval gate after newer %s: the core's round does not wait on GitHub's merge state, want a quiet wait", tc.name)
			}
			if decision := reviewerDecision(t, pool); decision == nil || decision.Head != conflictHead || decision.State != "approved" {
				t.Fatalf("approval = %+v, want the completion's approval waiting on the read", decision)
			}
			stallGapAssertNotices(t, pool)
			stallGapNoMergeMessages(t, pool)
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), stallGapCleanRead(conflictHead, 3*time.Minute))
			assertPhase(t, pool, phase.Accepting)
		})
	}
}

func TestStallProducerAsksAfterTechnicalReviewBeforeConfirmation(t *testing.T) {
	t.Parallel()
	pr := record.PullRequest{Mergeability: record.MergeabilityUnknown, MergeState: record.MergeStateUnknown}
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", pr)
	approvesAsTheReviewer(t, pool, readsAfter(-time.Minute), conflictHead)
	assertPhase(t, pool, phase.Reviewing)
	stallGapNoMergeMessages(t, pool)
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	stallGapAssertReviewedAsk(t, pool)
	stallGapAssertNotices(t, pool)
}

func stallGapAssertReviewedAsk(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	assertPhase(t, pool, phase.Reviewing)
	pr := recordedPR(t, pool, stallGapIssue)
	ask := pr.MergeForward
	if pr.ConflictingHead != conflictHead || pr.HeadChecks != record.HeadChecksConcluded || ask == nil ||
		ask.Head != conflictHead || ask.Asked() != claim.RoleImplementer || ask.Phase != phase.Reviewing ||
		ask.Why != record.ConflictCheckNotGreen || !reflect.DeepEqual(ask.Checks, []string{"ci"}) {
		t.Fatalf("review conflict = %q, rollup = %s, ask = %+v; want the implementer's missing-ci ask of confirmed %s",
			pr.ConflictingHead, pr.HeadChecks, ask, conflictHead)
	}
	want := []record.MergeForwardMessage{
		withChecks(implementerAsked(phase.Reviewing, record.ConflictCheckNotGreen), "ci"),
		withChecks(heldIn(claim.RoleReviewer, phase.Reviewing, record.ConflictCheckNotGreen), "ci"),
	}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("review merge-forward rows = %+v, want exactly %+v", got, want)
	}
	if got := noticeCount(t, pool, "checks-red"); got != 1 {
		t.Fatalf("architect checks-red rows = %d, want one", got)
	}
	wantReason := "the head " + conflictHead + " conflicts with main (required-check-not-green): the implementer is asked to merge main forward, and the issue stays in reviewing"
	if reason, at := checksRedNotice(t, pool); reason != wantReason || at != phase.Reviewing {
		t.Fatalf("checks-red phase %s reason %q, want reviewing: %q", at, reason, wantReason)
	}
}

func TestStallProducerConcludedRedCheckDoesNotAskAfterReview(t *testing.T) {
	t.Parallel()
	pr := settledGreen("ci")
	pr.CheckRuns[0].Conclusion, pr.Failing = record.RunFailed, []string{"ci"}
	pr.Mergeability, pr.MergeState = record.MergeabilityUnknown, record.MergeStateUnknown
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", pr)
	approvesAsTheReviewer(t, pool, readsAfter(-time.Minute), conflictHead)
	applyRefusingNothing(t, pool, readsAfter(-time.Minute), basePushOntoMain)
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	assertPhase(t, pool, phase.Reviewing)
	got := recordedPR(t, pool, stallGapIssue)
	if got.ConflictingHead != conflictHead || got.MergeForward != nil || got.HeadChecks != record.HeadChecksConcluded ||
		len(got.CheckRuns) != 1 || got.CheckRuns[0].Name != "ci" || got.CheckRuns[0].Head != conflictHead || got.CheckRuns[0].Conclusion != record.RunFailed {
		t.Fatalf("reviewed conflict = %q, ask = %+v, rollup = %s, runs = %+v; want confirmed %s, failed ci result, no ask",
			got.ConflictingHead, got.MergeForward, got.HeadChecks, got.CheckRuns, conflictHead)
	}
	stallGapNoMergeMessages(t, pool)
	stallGapAssertNotices(t, pool, stallGapNotice(t, claim.RoleReviewer, phase.Reviewing, conflictHead))
}

func TestStallProducerOwedAskConsumesDeferredReview(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", settledGreen("lint"))
	rules := &record.BaseRules{Required: []string{"ci"}}
	read := conflictingRead(rules)
	read.HeadChecks = record.HeadChecksUnread
	applyRefusingNothing(t, pool, readsAfter(0), read)
	applyRefusingNothing(t, pool, readsAfter(time.Minute), read)
	stallGapNoMergeMessages(t, pool)
	notice := stallGapNotice(t, claim.RoleReviewer, phase.Reviewing, conflictHead)
	stallGapAssertNotices(t, pool, notice)
	var requested []PullRequestKey
	engine := readsAfter(2 * time.Minute)
	engine.cfg.ReadMergeState = func(key PullRequestKey) { requested = append(requested, key) }
	approvesAsTheReviewer(t, pool, engine, conflictHead)
	if !reflect.DeepEqual(requested, []PullRequestKey{{Repo: "sjawhar/legion", Number: 42}}) {
		t.Fatalf("technical handoff asked for reads of %v, want one for sjawhar/legion#42", requested)
	}
	decision := reviewerDecision(t, pool)
	if decision == nil || decision.DeferredStuck == nil || decision.DeferredStuck.Head != conflictHead ||
		decision.DeferredStuck.Repo != "sjawhar/legion" || decision.DeferredStuck.Number != 42 ||
		decision.DeferredStuck.HandoffRecord != "review-1" || decision.DeferredStuck.HandoffVersion != 1 {
		t.Fatalf("review decision before the decisive read = %+v, want deferred notice of review-1 at %s", decision, conflictHead)
	}
	if got := noticeCount(t, pool, "review-stuck"); got != 0 {
		t.Fatalf("before the decisive read, review-stuck rows = %d, want none", got)
	}

	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), conflictingRead(rules))
	stallGapAssertReviewedAsk(t, pool)
	stallGapAssertNotices(t, pool, notice)
	if decision := reviewerDecision(t, pool); decision != nil && decision.DeferredStuck != nil {
		t.Fatalf("owed ask retained deferred review: %+v", decision.DeferredStuck)
	}
	if got := noticeCount(t, pool, "review-stuck"); got != 0 {
		t.Fatalf("the owed ask also queued %d review-stuck notices, want none", got)
	}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute+classify.NullMergeableTellAfter), intake.EntrySweep{})
	if got := noticeCount(t, pool, "review-stuck"); got != 0 {
		t.Fatalf("the deadline sweep queued %d review-stuck notices after the ask consumed the wait", got)
	}
}
