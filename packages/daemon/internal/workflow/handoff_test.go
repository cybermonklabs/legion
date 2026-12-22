package workflow

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A rework round ends with that round's own implementer handoff. The implementer's pushes during
// the round only synchronize the pull request: before this held, round 1's handoff commit stayed
// on the implementer's row, so the first push of every later round moved the issue to testing and
// started the tester on the old commit. Its handoff record is cleared with its commit when the
// round starts, so neither reads as the new round's completion; the tester's task then names the
// round's record with the command that reads that version, the commit the implementer reported
// with it and the report itself.
func TestReworkRoundAdvancesOnlyOnThatRoundsHandoff(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}, phase.Reviewing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}})
	implementer := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, HandoffCommit: "round-0", HandoffRecord: "implement-0", HandoffVersion: 1})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, HandoffRecord: "review-1", HandoffVersion: 1})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	engine := testEngine(config.DesignGateRootIssues, nil)

	apply := func(eventID string, fact intake.Fact) {
		t.Helper()
		result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "fact", eventID, fact, completion(pool, engine, eventID), engine, admissionStub{})
		if err != nil {
			t.Fatalf("ApplyFact %s: %v", eventID, err)
		}
		if result.Refusal != nil {
			t.Fatalf("ApplyFact %s refused: %+v", eventID, *result.Refusal)
		}
	}
	apply("changes-requested", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "changes_requested", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp, Body: "fix the widget", Submitted: reviewerSubmitted(headOne)})
	assertPhase(t, pool, phase.Implementing)

	apply("rework-push", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headTwo})
	assertPhase(t, pool, phase.Implementing)

	if _, err := pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("clear outbox: %v", err)
	}
	apply("round-1-handoff", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, Commit: "round-1", HandoffRecord: "implement-1", HandoffVersion: 2})
	assertPhase(t, pool, phase.Testing)
	var task string
	if err := pool.QueryRow(ctx, "select payload->>'task' from outbox where kind = 'supervise' and payload->>'op' = 'start' and coalesce(payload->>'task', '') <> ''").Scan(&task); err != nil {
		t.Fatalf("read the tester's start task: %v", err)
	}
	assertNamesTheHandoff(t, task, "LEGION-208", "implement", 2)
	// The daemon writes each record from its completion's report, so no worker writes a later
	// version that could name another head: the task names the round's commit, its report and no
	// such version.
	if want := "\n```json implementer's report\n{\"head\":\"round-1\"}\n```\n Handoff commit: round-1."; !strings.Contains(task, want) || strings.Contains(task, "later version") {
		t.Fatalf("tester task %q, want it to carry %q and name no later version", task, want)
	}
}

// phase.Handoff's writer of each phase with a handoff is the role the workflow starts on it, the
// role of that phase's step on today's line (recordtest.LineRole), so the route reads a record from
// that role's completion alone, and the task line names each role's word (handoffWord).
func TestTheHandoffWriterOfEachPhaseIsTheRoleTheWorkflowStartsOnIt(t *testing.T) {
	t.Parallel()
	handoffs := 0
	for _, p := range phase.All {
		word, writer, ok := phase.Handoff(p)
		if !ok {
			continue
		}
		handoffs++
		if writer != recordtest.LineRole(p) || handoffWord(writer) != word {
			t.Errorf("phase %s: phase.Handoff names %q written by %q; recordtest.LineRole names %q, and handoffWord(%q) is %q", p, word, writer, recordtest.LineRole(p), writer, handoffWord(writer))
		}
	}
	if handoffs != 4 {
		t.Errorf("phase.Handoff names %d phases with a handoff, want planning, implementing, testing and reviewing", handoffs)
	}
}

// A completion the workflow does not act on is refused, not answered as though it applied: a role
// the daemon has never started on the issue - no claim of its own, and no handoff on its row -
// reporting a phase of it, and a file-backed phase's completion that carries no report, so names
// no record the route wrote, which is refused unspent so the same completion with its report
// applies. A role the issue has moved on without is the other case, and its completion is
// recorded instead (the workflow core's leftItsPhase).
func TestIgnoredCompletionsAreRefused(t *testing.T) {
	t.Parallel()
	// Each completion carries the claim of the worker the seed's runs name (seedAt), so it is
	// judged by the phase and the record it reports, never refused as another claim's.
	implementer, tester := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	for _, tc := range []struct {
		name    string
		current phase.Phase
		fact    intake.HandoffComplete
		status  int
		code    string
		unspent bool
	}{
		{
			name: "role no longer owns the phase", current: phase.Testing,
			fact:   intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, Commit: "late", HandoffRecord: "implement-late", HandoffVersion: 3},
			status: 409, code: "HANDOFF_NOT_CURRENT_PHASE",
		},
		{
			name: "tester carrying no report", current: phase.Testing,
			fact:   intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester, Verdict: "pass"},
			status: 400, code: "HANDOFF_REPORT_REQUIRED", unspent: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: tc.current, Generation: 1, Status: PhaseStatus(tc.current), Rank: "U"}, tc.current)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact", LatestVersion: 1, ApprovedVersion: new(1)})
			engine := testEngine(config.DesignGateRootIssues, nil)
			result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", tc.name, tc.fact, completion(pool, engine, tc.name), engine, admissionStub{})
			if err != nil {
				t.Fatalf("ApplyFact: %v", err)
			}
			if result.Refusal == nil || result.Refusal.Status != tc.status || result.Refusal.Code != tc.code || result.Unspent != tc.unspent {
				t.Fatalf("refusal = %+v, unspent %t; want %d %s, unspent %t", result.Refusal, result.Unspent, tc.status, tc.code, tc.unspent)
			}
			assertPhase(t, pool, tc.current)
			assertOutboxKinds(t, pool, []string{})
			var rows int
			if err := pool.QueryRow(t.Context(), "select count(*) from phases where issue = 'LEGION-208' and (handoff_commit <> '' or handoff_record <> '')").Scan(&rows); err != nil {
				t.Fatalf("count recorded handoffs: %v", err)
			}
			if rows != 0 {
				t.Fatalf("a refused completion recorded %d handoff rows", rows)
			}
		})
	}
}

// R2: a worker's completion that arrives while its issue stands at admitted is refused and
// records nothing, though the daemon started that worker on the issue and its row holds no
// handoff, which is what records the completion of a worker the issue moved on without
// (the workflow core's leftItsPhase). Admitted is the architect's own phase, which no step of a task's line
// before every phase a worker works, so no worker's phase there is one the issue left, and
// leftItsPhase records no completion while the issue stands there. The control is the same
// completion with the issue in implementing, a phase the planner has left, where it is recorded.
func TestArchitectUnchangedByAWorkersCompletionAtAdmitted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		at       phase.Phase
		recorded bool
	}{
		{name: "the issue stands at admitted", at: phase.Admitted},
		{name: "the control, the issue has moved on to implementing", at: phase.Implementing, recorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: tc.at, Generation: 1, Status: "in_progress", Rank: "U"}, tc.at)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact", LatestVersion: 1, ApprovedVersion: new(1)})
			token := seedPhaseWorker(t, pool, "LEGION-208", claim.RolePlanner, "")
			// The planner's ended run keeps its stored task identity even where the task now
			// waits at admitted with no open run.
			if tc.at == phase.Admitted {
				seedDefaultPlan(t, pool, "LEGION-208", 1)
			}
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RolePlanner, Claim: token})
			seedRunAt(t, pool, "LEGION-208", 1, record.StepPlace{Task: defaultTask, Kind: record.PlaceStep, Place: 1}, token,
				record.RunEntry{Entry: 1, Task: "plan this change"}, stepClock, false)

			engine := testEngine(config.DesignGateRootIssues, nil)
			result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", "planner-late", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
				Role: claim.RolePlanner, Claim: token, Commit: "late", HandoffRecord: "plan", HandoffVersion: 2},
				completion(pool, engine, "planner-late"), engine, admissionStub{})
			if err != nil {
				t.Fatalf("ApplyFact: %v", err)
			}
			assertPhase(t, pool, tc.at)
			var rows int
			if err := pool.QueryRow(t.Context(), "select count(*) from phases where issue = 'LEGION-208' and role = 'planner' and handoff_record <> ''").Scan(&rows); err != nil {
				t.Fatalf("count the planner's recorded handoff: %v", err)
			}
			if !tc.recorded {
				if result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
					t.Fatalf("refusal = %+v, want 409 HANDOFF_NOT_CURRENT_PHASE", result.Refusal)
				}
				if rows != 0 {
					t.Fatalf("the refused completion recorded the planner's handoff on %d rows", rows)
				}
				return
			}
			if result.Refusal != nil || rows != 1 {
				t.Fatalf("refusal = %+v and %d planner rows hold the handoff, want the completion recorded on the planner's row", result.Refusal, rows)
			}
		})
	}
}

// A role's completion of a file-backed phase is taken whether it names a commit or not: the planner, the
// tester and the reviewer send one only when their record names a head, so a taken completion
// can hold a record and no commit. Such a role has reported its phase. Once the issue has left
// that phase, a further completion of the role - here the reviewer's, naming a newer record after
// the request for changes moved the issue to implementing - is refused HANDOFF_NOT_CURRENT_PHASE,
// and the row keeps the completion that was taken (the workflow core's leftItsPhase).
func TestAFurtherCompletionOfALeftPhaseWhoseTakenCompletionNamedNoCommitIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	applyRefusingNothing(t, pool, engine,
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1},
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "changes_requested", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp, Body: "rename the widget", Submitted: reviewerSubmitted(headOne)})
	assertPhase(t, pool, phase.Implementing)
	taken := phaseRowOf(t, pool, claim.RoleReviewer)
	if taken.HandoffRecord != "review-1" || taken.HandoffCommit != "" {
		t.Fatalf("the reviewer's row = %+v, want its taken completion naming review-1 and no commit", taken)
	}

	result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", "review-again", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer,
		Claim: reviewClaim, Summary: "reviewed again", HandoffRecord: "review-2", HandoffVersion: 2}, completion(pool, engine, "review-again"), engine, admissionStub{})
	if err != nil {
		t.Fatalf("ApplyFact: %v", err)
	}
	if result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
		t.Fatalf("the reviewer's further completion = %+v, want HANDOFF_NOT_CURRENT_PHASE: its completion of reviewing was taken", result.Refusal)
	}
	if row := phaseRowOf(t, pool, claim.RoleReviewer); !reflect.DeepEqual(row, taken) {
		t.Fatalf("the reviewer's row after the refusal = %+v, want it unchanged, %+v", row, taken)
	}
	assertPhase(t, pool, phase.Implementing)
}

func assertPhase(t *testing.T, pool *pgxpool.Pool, want phase.Phase) {
	t.Helper()
	var got string
	if err := pool.QueryRow(t.Context(), "select phase from issues where key = 'LEGION-208'").Scan(&got); err != nil {
		t.Fatalf("read phase: %v", err)
	}
	if got != string(want) {
		t.Fatalf("phase = %q, want %q", got, want)
	}
}

// The reviewer usually approves the head it was just shown, before CI settles on it. The approval
// ends the round all the same, and the settlement that follows finds the issue in accepting and
// moves nothing (dispatch://INFRA-714/spec R1).
func TestAnApprovalBeforeTheChecksSettleAdvancesWithoutThem(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}, phase.Reviewing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1", HandoffVersion: 1})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	engine := testEngine(config.DesignGateRootIssues, nil)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "approved", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact approval: %v", err)
	}
	assertPhase(t, pool, phase.Accepting)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "checks-green", intake.PullRequestChecks{
		Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1, Snapshot: "green-1", Failing: []string{},
	}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact checks: %v", err)
	}
	assertPhase(t, pool, phase.Accepting)
}

// toSecondReviewRound takes LEGION-208, seeded in its first review round (seedReviewOf at head),
// through that round by record — its reviewer's request for changes and completion — and through
// implementing and testing, each completed by record, into its second review round, whose reviewer
// has not completed. The implementer's push to head-2 arrives with its synchronize, so no head run
// holds a red at head-2. The reviewer's row then holds no handoff record, report or session.
func toSecondReviewRound(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	applyRefusingNothing(t, pool, engine,
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "changes_requested", CommitID: headOne, Author: testReviewApp, Body: "rename the widget", Submitted: reviewerSubmitted(headOne)},
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
	assertPhase(t, pool, phase.Implementing)
	applyRefusingNothing(t, pool, engine,
		pushedFromTo(headOne, headTwo, "legion-implementer[bot]"),
		intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headTwo},
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), Summary: "renamed", Commit: "round-2", HandoffRecord: "implement-2", HandoffVersion: 2})
	assertPhase(t, pool, phase.Testing)
	applyRefusingNothing(t, pool, engine,
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester), Summary: "tested", Verdict: "pass", HandoffRecord: "test-2", HandoffVersion: 1})
	assertPhase(t, pool, phase.Reviewing)
	reviewer := phaseRowOf(t, pool, claim.RoleReviewer)
	if reviewer.Completed() || reviewer.HandoffVersion != 0 || reviewer.HandoffReport != "" || reviewer.HandoffSession != "" {
		t.Fatalf("the round-2 reviewer's row = %+v, want no handoff", reviewer)
	}
}

// phaseRowOf is LEGION-208's row of role.
func phaseRowOf(t *testing.T, pool *pgxpool.Pool, role claim.Role) record.PhaseRow {
	t.Helper()
	var row record.PhaseRow
	seedRecord(t, pool, func(tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(t.Context(), tx, "LEGION-208")
		for _, r := range rows {
			if r.Role == role {
				row = r
			}
		}
		return err
	})
	return row
}

// A reviewer whose first round completed by record starts its second round not completed: the
// record its first completion named is cleared with the round, and the round's own record is what
// its second completion names. The push to head-2 took GitHub's answer with it, as every head move
// does, so the approval of head-2 waits on the daemon's read of the merge state for that head and
// the round ends there rather than at either completion.
func TestASecondReviewRoundIsNotCompletedByTheFirstRoundsRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	toSecondReviewRound(t, pool, engine)
	applyRefusingNothing(t, pool, engine,
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headTwo, HeadSHA: headTwo, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headTwo)})
	assertPhase(t, pool, phase.Reviewing)
	applyRefusingNothing(t, pool, engine,
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-2", HandoffVersion: 2})
	if reviewer := phaseRowOf(t, pool, claim.RoleReviewer); !reviewer.Completed() || reviewer.HandoffRecord != "review-2" || reviewer.HandoffVersion != 2 {
		t.Fatalf("the round-2 reviewer's row = %+v, want it completed at its own record review-2 version 2", reviewer)
	}
	assertPhase(t, pool, phase.Reviewing)
	applyRefusingNothing(t, pool, engine,
		intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headTwo,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	assertPhase(t, pool, phase.Accepting)
}

// A tester whose first run completed by record is started again not completed: the record, its
// report and its session are cleared with the run.
func TestARerunTesterIsNotCompletedByItsLastRunsRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
	implementer, tester := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, HandoffRecord: "implement-1", HandoffVersion: 1})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester})
	engine := testEngine(config.DesignGateRootIssues, nil)
	applyRefusingNothing(t, pool, engine,
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester, Summary: "two scenarios fail", Verdict: "fail", HandoffRecord: "test-1", HandoffVersion: 1})
	assertPhase(t, pool, phase.Implementing)
	applyRefusingNothing(t, pool, engine,
		intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, Summary: "fixed", Commit: "head", HandoffRecord: "implement-2", HandoffVersion: 2})
	assertPhase(t, pool, phase.Testing)
	if tester := phaseRowOf(t, pool, claim.RoleTester); tester.Completed() || tester.HandoffReport != "" {
		t.Fatalf("the re-run tester's row = %+v, want no handoff", tester)
	}
}

// The implementer's completion never moves its issue on a pull request closed without merging: it
// is no pull request a tester can test, so the completion is refused HANDOFF_NO_PULL_REQUEST with
// that reason, records nothing, and leaves the issue where it is, with no worker started and the
// status unchanged.
func TestAnImplementerHandoffOnAPullRequestClosedWithoutMergingLeavesTheIssueInImplementing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestClosed, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "handoff-0", Failing: []string{}})
	engine := testEngine(config.DesignGateRootIssues, nil)
	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "implement-0", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), Commit: "handoff-0", HandoffRecord: "implement-record-0", HandoffVersion: 1}, completion(pool, engine, "implement-0"), engine, admissionStub{})
	if err != nil {
		t.Fatalf("ApplyFact handoff: %v", err)
	}
	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "HANDOFF_NO_PULL_REQUEST" ||
		!strings.Contains(result.Refusal.Message, "sjawhar/legion#42") || !strings.Contains(result.Refusal.Message, "is closed without merging") {
		t.Fatalf("handoff answered %+v, want 409 HANDOFF_NO_PULL_REQUEST naming sjawhar/legion#42 closed without merging", result.Refusal)
	}
	assertPhase(t, pool, phase.Implementing)
	assertOutboxKinds(t, pool, []string{})
	var recorded int
	if err := pool.QueryRow(ctx, "select count(*) from phases where issue = 'LEGION-208' and role = 'implementer' and handoff_commit <> ''").Scan(&recorded); err != nil {
		t.Fatalf("read the implementer's handoff: %v", err)
	}
	if recorded != 0 {
		t.Fatalf("implementer rows with a handoff commit = %d, want none: the refusal records nothing", recorded)
	}
}

// A pull request merged can change no more, so it holds no completion: the implementer's completion at
// another head than the merged one is refused HANDOFF_NO_PULL_REQUEST with words that name the merged
// head, records nothing, and leaves the issue in implementing, with no worker started.
func TestAnImplementerHandoffAtAnotherHeadThanTheMergedOneLeavesTheIssueInImplementing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "merged-0", Failing: []string{}})
	engine := testEngine(config.DesignGateRootIssues, nil)
	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "implement-0", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), Commit: "handoff-0", HandoffRecord: "implement-record-0", HandoffVersion: 1}, completion(pool, engine, "implement-0"), engine, admissionStub{})
	if err != nil {
		t.Fatalf("ApplyFact handoff: %v", err)
	}
	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "HANDOFF_NO_PULL_REQUEST" ||
		!strings.Contains(result.Refusal.Message, "is merged at head merged-0, not at this completion's commit handoff-0") {
		t.Fatalf("handoff answered %+v, want 409 HANDOFF_NO_PULL_REQUEST naming the merged head merged-0", result.Refusal)
	}
	assertPhase(t, pool, phase.Implementing)
	assertOutboxKinds(t, pool, []string{})
}

// A held completion is held only while its pull request can still change. The implementer's
// completion before any pull request is held. When the pull request then merges to main at another
// head, the hold ends by applying the task's step as work on main: the issue moves to testing, the
// task's passed head is the merged head, and the implementer's row keeps the held commit, on no
// merged head, for the close's unmerged heads. A merge at the completion's own head applies it. A
// close without merging ends the hold as the refusal the completion would have had, closed without
// merging: the issue stays in implementing and the implementer is started again with those words.
func TestAHeldCompletionEndsWhenItsPullRequestMergesOrCloses(t *testing.T) {
	t.Parallel()
	const handoff = "handoff"
	at := time.Date(2026, 12, 18, 16, 0, 0, 0, time.UTC)
	held := func(t *testing.T) (*pgxpool.Pool, *Engine, func() int) {
		t.Helper()
		implementer := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
		pool := migratedPool(t)
		seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
			Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer})
		engine := testEngine(config.DesignGateRootIssues, nil)
		starts := func() int {
			t.Helper()
			var n int
			if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'supervise' and issue = 'LEGION-208'
				and payload->>'op' = 'start' and payload->>'role' = 'implementer'`).Scan(&n); err != nil {
				t.Fatalf("count the implementer's starts: %v", err)
			}
			return n
		}
		applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer,
			Claim: implementer, Summary: "implemented", Commit: handoff, HandoffRecord: "implement-1", HandoffVersion: 1})
		assertPhase(t, pool, phase.Implementing)
		return pool, engine, starts
	}
	opened := intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: "opened-head", UpdatedAt: at}
	merged := func(head string) intake.PullRequestMerged {
		return intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge", HeadSHA: head, Base: "main", MergedAt: at.Add(time.Minute)}
	}
	t.Run("merged to main at another head", func(t *testing.T) {
		t.Parallel()
		pool, engine, _ := held(t)
		applyRefusingNothing(t, pool, engine, opened, merged("merged-head"))
		assertPhase(t, pool, phase.Testing)
		var commit string
		if err := pool.QueryRow(t.Context(), "select coalesce(handoff_commit, '') from phases where issue = 'LEGION-208' and role = 'implementer'").Scan(&commit); err != nil {
			t.Fatalf("read the implementer's row: %v", err)
		}
		if commit != handoff {
			t.Fatalf("after the merge to main at merged-head the implementer's row holds commit %q, want %q, the held commit on no merged head", commit, handoff)
		}
	})
	t.Run("merged at the completion's own head", func(t *testing.T) {
		t.Parallel()
		pool, engine, _ := held(t)
		applyRefusingNothing(t, pool, engine, opened, merged(handoff))
		assertPhase(t, pool, phase.Testing)
	})
	t.Run("closed without merging", func(t *testing.T) {
		t.Parallel()
		pool, engine, starts := held(t)
		before := starts()
		applyRefusingNothing(t, pool, engine, opened,
			intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42, HeadSHA: "opened-head", UpdatedAt: at.Add(time.Minute), ClosedAt: at.Add(time.Minute)})
		assertPhase(t, pool, phase.Implementing)
		if after := starts(); after != before+1 {
			t.Fatalf("after #42 closed the implementer was started %d times, %d before the close; want once more: the close ends the hold of the completion at %s",
				after, before, handoff)
		}
		var task string
		if err := pool.QueryRow(t.Context(), `select coalesce(payload->>'task', '') from outbox where kind = 'supervise' and issue = 'LEGION-208'
			and payload->>'op' = 'start' and payload->>'role' = 'implementer' order by id desc limit 1`).Scan(&task); err != nil {
			t.Fatalf("read the implementer's start: %v", err)
		}
		if want := "sjawhar/legion#42 of task default is closed without merging"; !strings.Contains(task, want) {
			t.Fatalf("the implementer's start says %q, want it to say %q", task, want)
		}
	})
}

// A pull request merged while its issue is in implementing tells the architect (pr-merged), and
// the workflow runs on: the implementer's completion that follows moves the issue to testing on
// the merged record, where holding it for an open pull request would stall it on a branch whose
// pull request can never open again.
func TestAnImplementerHandoffAfterAMergeInImplementingMovesTheIssueToTesting(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "handoff-0", Failing: []string{}})
	engine := testEngine(config.DesignGateRootIssues, nil)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge"}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact merged: %v", err)
	}
	if kinds := noticeKinds(t, pool, "LEGION-208"); !slices.Equal(kinds, []record.NoticeKind{"pr-merged"}) {
		t.Fatalf("after the merge in implementing the notices are %v, want pr-merged", kinds)
	}
	assertPhase(t, pool, phase.Implementing)

	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "implement-0", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), Commit: "handoff-0", HandoffRecord: "implement-record-0", HandoffVersion: 1}, completion(pool, engine, "implement-0"), engine, admissionStub{})
	if err != nil {
		t.Fatalf("ApplyFact handoff: %v", err)
	}
	if result.Refusal != nil {
		t.Fatalf("handoff refused: %+v", *result.Refusal)
	}
	assertPhase(t, pool, phase.Testing)
}

// Two claims of one issue can hold the tester's role: key a's agent, `…-implementer`, which the
// tester's open run names, and the tester's own claim of an earlier version of the plan. A
// completion from the tester's own claim is no report of the step: it is refused, unspent, and
// moves nothing; the phases row still names key a's agent, unreported, and the run keeps that
// worker. Key a's agent's own completion is not refused for it.
func TestACompletionFromAClaimThatDoesNotWorkTheStepIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	const keyed, own = claim.Token("legion-legion-legion-208-implementer"), claim.Token("legion-legion-legion-208-tester")
	run := seedEntry(t, pool, "LEGION-208", claim.RoleTester, record.RunEntry{Entry: 1}, stepClock)
	nameClaimOnRoleRuns(t, pool, "LEGION-208", claim.RoleTester, string(keyed))
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: keyed,
		StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position()})
	engine := testEngine(config.DesignGateRootIssues, nil)
	report := func(token claim.Token) intake.HandoffComplete {
		return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: token, Summary: "tested", Verdict: "pass",
			HandoffRecord: "test-1", HandoffVersion: 1}
	}

	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "own", report(own), completion(pool, engine, "own"), engine, admissionStub{})
	if err != nil || result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_THE_STEPS_WORKER" || !result.Unspent {
		t.Fatalf("the tester's own completion = %+v (unspent %t), %v; want HANDOFF_NOT_THE_STEPS_WORKER, unspent", result.Refusal, result.Unspent, err)
	}
	assertPhase(t, pool, phase.Testing)
	if row := phaseRowOf(t, pool, claim.RoleTester); row.Claim != keyed || row.Completed() {
		t.Fatalf("the tester's row = %+v, want it naming %s, unreported", row, keyed)
	}

	result, err = intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "keyed", report(keyed), completion(pool, engine, "keyed"), engine, admissionStub{})
	if err != nil || result.Refusal != nil && result.Refusal.Code == "HANDOFF_NOT_THE_STEPS_WORKER" {
		t.Fatalf("key a's agent's completion = %+v, %v; want it not refused as another claim's", result.Refusal, err)
	}
}

// testerCompletes seeds both row shapes at testing with the tester's row as row and, for a step
// row, its actual run holding the entry and worker. It checks the phase before reporting by token.
func testerCompletes(t *testing.T, row record.PhaseRow, token claim.Token) intake.Result {
	t.Helper()
	pool := migratedPool(t)
	issue := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}
	seedAt(t, pool, issue, phase.Testing)
	if row.StepTask != "" {
		run := seedEntry(t, pool, issue.Key, claim.RoleTester, record.RunEntry{Entry: row.Entry}, stepClock)
		worker := row.Claim
		if worker == "" {
			worker = token
		}
		nameClaimOnRoleRuns(t, pool, issue.Key, claim.RoleTester, string(worker))
		row.StepTask, row.StepPlace, row.Entry = run.Ref.Task().String(), run.Ref.Position(), 0
	}
	seedPhase(t, pool, row)
	assertPhase(t, pool, phase.Testing)
	engine := testEngine(config.DesignGateRootIssues, nil)
	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "tester", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: token, Summary: "tested", Verdict: "pass", HandoffRecord: "test-1", HandoffVersion: 1},
		completion(pool, engine, "tester"), engine, admissionStub{})
	if err != nil {
		t.Fatalf("apply the tester's completion: %v", err)
	}
	return result
}

// A phases row that names no claim on a step does not override the tester's own run claim. A row
// that runs no step names no worker. In both cases the tester's own claim completes testing.
func TestACompletionOnARowThatNamesNoClaimIsJudgedByItsRole(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]record.PhaseRow{
		"a step row that names no claim": {Issue: "LEGION-208", Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Entry: 1},
		"a row that runs no step":        {Issue: "LEGION-208", Role: claim.RoleTester, Claim: "legion-legion-legion-208-implementer"},
	} {
		if result := testerCompletes(t, row, "legion-legion-legion-208-tester"); result.Refusal != nil {
			t.Fatalf("%s: the tester's completion = %+v, want it taken by its role", name, result.Refusal)
		}
	}
}

// The role's own claim, where the run names it on its step, works the step: its completion is
// not refused.
func TestTheRolesOwnClaimTheRowNamesCompletesItsStep(t *testing.T) {
	t.Parallel()
	const own = claim.Token("legion-legion-legion-208-tester")
	row := record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: own, StepTask: "a", StepPlace: 2, Entry: 1}
	if result := testerCompletes(t, row, own); result.Refusal != nil {
		t.Fatalf("the tester's own claim's completion of the step its row names it on = %+v, want it taken", result.Refusal)
	}
}

func TestAHandoffCompletionsResultNamesTheStartItQueued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		role   claim.Role
		want   []claim.Role
		child  bool
		busy   bool
		waits  bool
		merged bool
	}{
		{name: "the planner queues the implementer", at: phase.Planning, role: claim.RolePlanner, want: []claim.Role{claim.RoleImplementer}},
		{name: "the implementer queues the tester", at: phase.Implementing, role: claim.RoleImplementer, want: []claim.Role{claim.RoleTester}},
		{name: "the tester queues the reviewer", at: phase.Testing, role: claim.RoleTester, want: []claim.Role{claim.RoleReviewer}},
		{name: "a review round still waits", at: phase.Reviewing, role: claim.RoleReviewer},
		{name: "a child architect revival is not the next worker", at: phase.Reviewing, role: claim.RoleReviewer, child: true},
		{name: "the next step waits for its busy agent", at: phase.Planning, role: claim.RolePlanner, busy: true},
		{name: "the default task saves the retro start for its open child", at: phase.Testing, role: claim.RoleTester, waits: true},
		{name: "a merged pull request skips the merger despite an open child", at: phase.Retro, role: claim.RoleImplementer, merged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			key := reviveRoot
			if tc.child {
				key = reviveChild
				seedReviveTree(t, pool, phase.Implementing)
				seedIssuesArchitect(t, pool, key, "failed", "")
			}
			token := wakeTokenOf(t, key, tc.role)
			if tc.waits || tc.busy {
				stepRoot(t, pool, tc.at)
			} else {
				seedAt(t, pool, reviveIssue(key, tc.at, PhaseStatus(tc.at)), tc.at)
			}
			if tc.waits {
				seedAt(t, pool, reviveIssue(reviveChild, phase.Implementing, "in_progress"), phase.Implementing)
				seedKeyed(t, pool, key, 1,
					keyedTask{id: "a", steps: []string{"implementer", "tester"}, state: record.TaskRunning, place: stepPlace(2)})
				useDefaultPlanSource(t, pool, key, 1)
				seedRunAt(t, pool, key, 1, stepPlace(2).StepPlace("a"), token,
					record.RunEntry{Entry: 1}, stepClock, true)
			}
			if tc.busy {
				// z, needing x and y and not started, is the plan's one task that no task needs,
				// as intake requires (record.HoldPlanSinks).
				seedKeyed(t, pool, key, 1,
					keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					keyedTask{id: "y", steps: []string{"planner", "implementer:k"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					keyedTask{id: "z", steps: []string{"implementer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
				seedRunAt(t, pool, key, 1, stepPlace(1).StepPlace("y"), token,
					record.RunEntry{Entry: 1}, stepClock, true)
			}
			run := claimRunOf(t, pool, key, 1, token)
			// A PR write names only the open runs on its branch, so use the stored run's branch.
			pr := record.PullRequest{Issue: key, Repo: "sjawhar/legion", Number: 42, Branch: run.Branch, State: record.PullRequestOpen, HeadSHA: headOne}
			if tc.merged {
				pr.State, pr.MergeSHA = record.PullRequestMerged, "merged"
				seedMirrorChild(t, pool, reviveChild, "backlog", key)
			}
			seedPR(t, pool, pr)
			row := record.PhaseRow{Issue: key, Role: tc.role, Claim: run.Claim,
				StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position()}
			if tc.child {
				row.Decision = &record.ReviewDecision{State: "approved", Head: pr.HeadSHA}
			}
			seedPhase(t, pool, row)
			engine := testEngine(config.DesignGateRootIssues, nil)
			got := complete(t, pool, engine, "completed", intake.HandoffComplete{
				Generation: run.Ref.Generation(), Issue: key, Task: run.Ref.Task().String(), Role: tc.role, Claim: run.Claim, Entry: run.Entry.Entry,
				Commit: pr.HeadSHA, Verdict: "pass", HandoffRecord: "handoff", HandoffVersion: 1,
			})
			if got.Refusal != nil {
				t.Fatalf("completion refused: %+v", got.Refusal)
			}
			if !slices.Equal(got.Started, tc.want) {
				t.Errorf("completion started = %v, want %v", got.Started, tc.want)
			}
			starts := superviseRowsOf(t, pool, key, "start")
			if len(tc.want) != 0 {
				if len(starts) != 1 || starts[0].Role != tc.want[0] || starts[0].Task == "" {
					t.Fatalf("queued starts = %+v, want the next worker %s's task", starts, tc.want)
				}
			} else if tc.merged {
				if len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].CheckLook != 1 || starts[0].Task == "" {
					t.Fatalf("queued starts = %+v, want only the production check's first look and no merger", starts)
				}
				check := checkOfEachMerge(t, pool, key, "the completion that takes the already merged pull request",
					record.Merge{Repo: pr.Repo, Number: pr.Number, SHA: pr.MergeSHA})[0]
				if !check.Open() || !check.LookOpen || !starts[0].CheckOpenedAt.Equal(check.OpenedAt) {
					t.Fatalf("check at the merge take = %+v, want the open check named by the queued start", check)
				}
			} else if tc.child {
				if len(starts) != 1 || starts[0].Role != claim.RoleArchitect || starts[0].Task != "" {
					t.Fatalf("queued starts = %+v, want only the child's architect revival", starts)
				}
			} else if len(starts) != 0 {
				t.Fatalf("waiting completion queued starts: %+v", starts)
			}
			if tc.busy {
				if got := tasksOf(t, pool, engine, key)["y"]; got.StepWait != record.StepWaitAgent {
					t.Fatalf("next step = %+v, want it waiting for its busy agent", got)
				}
			}
			if tc.waits {
				assertTerminalChildrenWait(t, pool, engine, key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, reviveChild)
			}
			if tc.merged {
				issue := issueOf(t, pool, engine, key)
				if issue.Phase != phase.Verifying || issue.Hold != nil || issue.ChildrenWait != nil {
					t.Fatalf("merged issue stands in %s with hold %+v and wait %+v, want verifying without a hold or wait", issue.Phase, issue.Hold, issue.ChildrenWait)
				}
			}
		})
	}
}
