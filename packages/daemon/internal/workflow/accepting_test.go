package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const acceptingCheck = "ci"

// seedAccepting seeds LEGION-208 in accepting on an open pull request at head, its implementer's,
// reviewer's and merger's phase rows as the review round left them: the reviewer's round completed
// and approved at head.
func seedAccepting(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Accepting, Generation: 1, Status: "needs_review", Rank: "U"})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head",
		CheckedHead: "head", CheckRuns: []record.AttemptRun{{Name: acceptingCheck, ID: 1}}, Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "implement-1"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1", HandoffVersion: 1, Summary: "reviewed",
		Decision: &record.ReviewDecision{State: "approved", Head: "head"}})
}

// R2: the reviewer's approval moves the issue to its task's next step, accepting in the default
// steps this issue walks, and starts no worker, though accepting is a phase phase.RoleFor answers
// the architect for. The board already reads needs_review, so no status is written; the
// architect that owns the issue is already live, so no worker is started, no architect phases row
// is written and no entry is raised (a start is what raises one); the reviewer's phase-finished
// goes to the architect as before, and beside it the one owner-step that tells the owner its
// acceptance (TestTheOwnersAcceptanceIsToldOnceAsAnOwnerStep).
func TestAnApprovalMovesTheIssueIntoAcceptingStartingNobody(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1", HandoffVersion: 1, Summary: "looks right"})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}})

	applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil),
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp, Body: reviewBody("ship it", headOne)})

	assertPhase(t, pool, phase.Accepting)
	var status string
	if err := pool.QueryRow(context.Background(), "select status from issues where key = 'LEGION-208'").Scan(&status); err != nil || status != "needs_review" {
		t.Fatalf("status = %q, %v; want needs_review kept", status, err)
	}
	assertOutboxKinds(t, pool, []string{"notice", "notice"})
	if got := noticeKinds(t, pool, "LEGION-208"); !slices.Equal(got, []record.NoticeKind{record.OwnerStepNotice, "phase-finished"}) {
		t.Fatalf("the move into accepting told %v, want the owner-step and the reviewer's phase-finished", got)
	}
	var kind, role, from, summary string
	if err := pool.QueryRow(context.Background(), "select payload->>'kind', payload->>'role', payload->>'phase', payload->>'summary' from outbox where kind = 'notice' and payload->>'kind' = 'phase-finished'").Scan(&kind, &role, &from, &summary); err != nil {
		t.Fatalf("read the notice: %v", err)
	}
	if kind != "phase-finished" || role != string(claim.RoleReviewer) || from != string(phase.Reviewing) || summary != "looks right" {
		t.Fatalf("notice = %s %s %s %q, want the reviewer's phase-finished for reviewing with its summary", kind, role, from, summary)
	}
	var architectRows int
	if err := pool.QueryRow(context.Background(),
		"select count(*) from phases where issue = 'LEGION-208' and role = $1", string(claim.RoleArchitect)).Scan(&architectRows); err != nil {
		t.Fatalf("read the architect's phase rows: %v", err)
	}
	if architectRows != 0 {
		t.Fatalf("the move into accepting wrote %d architect phase rows, want none: nothing starts the architect, so nothing raises its entry", architectRows)
	}
}

// sign_off is the architect's acceptance, taken in accepting alone: elsewhere it changes nothing
// and says so.
func TestSignOffIsRefusedOutsideAccepting(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Reviewing, phase.Merging} {
		t.Run(string(at), func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: at, Generation: 1, Status: PhaseStatus(at), Rank: "U"})
			engine := testEngine(config.DesignGateRootIssues, nil)
			result, err := intake.ApplyFact(context.Background(), pool, "api", "signoff", rootsSignOff(t, pool, engine, "LEGION-208"), engine, admissionStub{})
			if err != nil || result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "SIGNOFF_OUTSIDE_ACCEPTING" {
				t.Fatalf("sign-off in %s = %+v, %v; want 409 SIGNOFF_OUTSIDE_ACCEPTING", at, result.Refusal, err)
			}
			if want := "LEGION-208 is in phase " + string(at) + ", not accepting"; !strings.Contains(result.Refusal.Message, want) {
				t.Fatalf("refusal %q does not say %q", result.Refusal.Message, want)
			}
			assertPhase(t, pool, at)
			assertOutboxKinds(t, pool, []string{})
		})
	}
}

// A person's backlog takes an issue in accepting out of Legion's work and keeps its phase (R20 of
// dispatch://INFRA-3320), so the architect's sign-off then finds it in accepting. No step of an
// issue out of Legion's work moves, so the sign-off is refused as one outside accepting, naming
// the status the issue stands at, as backward refuses its move there, and it changes nothing.
// Negative control, run when this was written and then reverted: without the refusal the
// sign-off answered no refusal.
func TestSignOffOfAnIssueOutOfLegionsWorkIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAccepting(t, pool)
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	if result := apply("backlog", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: 1, Type: "issue.updated",
		Status: "backlog", Title: "root", Rank: "U"}); result.Refusal != nil {
		t.Fatalf("the person's backlog was refused: %+v", result.Refusal)
	}
	rows := outboxRowsOf(t, pool, "LEGION-208")

	result := apply("signoff", rootsSignOff(t, pool, engine, "LEGION-208"))

	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "SIGNOFF_OUTSIDE_ACCEPTING" ||
		result.Refusal.Message != "LEGION-208 is out of Legion's work (backlog), so the architect's sign-off changed nothing" {
		t.Fatalf("the sign-off of the issue on the backlog = %+v, want 409 SIGNOFF_OUTSIDE_ACCEPTING naming its status", result.Refusal)
	}
	assertPhase(t, pool, phase.Accepting)
	if got := outboxRowsOf(t, pool, "LEGION-208"); got != rows {
		t.Fatalf("the refused sign-off queued %d outbox rows, want none", got-rows)
	}
}

// The architect's sign_off in accepting moves the issue to retro, since the acceptance is the
// last step of the default steps this issue walks, with the status retro and starts the
// implementer there, its task naming the phase, the review's handoff record (the reviewer's
// completion seeded here reported no commit) and the pull request; the architect that just acted
// is told nothing.
func TestSignOffInAcceptingStartsRetro(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAccepting(t, pool)
	engine := testEngine(config.DesignGateRootIssues, nil)
	applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-208"))
	assertPhase(t, pool, phase.Retro)
	var status string
	if err := pool.QueryRow(context.Background(), "select status from issues where key = 'LEGION-208'").Scan(&status); err != nil || status != "retro" {
		t.Fatalf("status = %q, %v; want retro", status, err)
	}
	assertOutboxKinds(t, pool, []string{"dispatch_status", "supervise"})
	var written string
	if err := pool.QueryRow(context.Background(), "select payload->>'status' from outbox where kind = 'dispatch_status'").Scan(&written); err != nil || written != "retro" {
		t.Fatalf("status write = %q, %v; want retro", written, err)
	}
	task := startTask(t, pool, claim.RoleImplementer)
	for _, want := range []string{"Phase: retro.", "Pull request: #42."} {
		if !strings.Contains(task, want) {
			t.Fatalf("the implementer's retro task %q does not carry %q", task, want)
		}
	}
	assertNamesTheHandoff(t, task, "LEGION-208", "review", 1)
	if strings.Contains(task, "Handoff commit:") || strings.Contains(task, "Where a later version") {
		t.Fatalf("the implementer's retro task %q names a commit the seeded reviewer's completion never reported", task)
	}
	if pass := implementerPass(t, pool); pass != 0 {
		t.Fatalf("acceptance counted the implementer %d passes, want none: nothing went back", pass)
	}
}

// The architect accepts with sign_off: its handoff_complete in accepting is refused and records
// nothing, before the phase gate that phase.RoleFor(accepting) would let it through.
func TestTheArchitectsCompletionInAcceptingIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAccepting(t, pool)
	result, err := intake.ApplyFact(context.Background(), pool, "api", "architect-complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleArchitect, Claim: "architect-claim", Summary: "accepted", Commit: "head"},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{})
	if err != nil || result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "ACCEPTANCE_IS_SIGN_OFF" {
		t.Fatalf("the architect's completion = %+v, %v; want 409 ACCEPTANCE_IS_SIGN_OFF", result.Refusal, err)
	}
	assertPhase(t, pool, phase.Accepting)
	assertOutboxKinds(t, pool, []string{})
	var rows int
	if err := pool.QueryRow(context.Background(), "select count(*) from phases where issue = 'LEGION-208' and role = 'architect'").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("architect phase rows = %d, %v; want none recorded", rows, err)
	}
}

// The send-back from accepting to implementing or testing, the phases of two earlier steps of
// the default steps this issue walks, by the architect that owns the issue, is a backward move it
// requests: that phase's role is started with the reason, and the implementer is counted a pass,
// as every move back to an earlier step of the task counts one. The review rounds are untouched,
// since no review requested changes. The move writes no architect phase row.
func TestTheArchitectsBackwardMoveFromAcceptingStartsThePhaseAndCountsAPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		to     phase.Phase
		role   claim.Role
		status string
	}{
		{phase.Implementing, claim.RoleImplementer, "in_progress"},
		{phase.Testing, claim.RoleTester, "testing"},
	} {
		t.Run(string(tc.to), func(t *testing.T) {
			pool := migratedPool(t)
			seedAccepting(t, pool)
			engine := testEngine(config.DesignGateRootIssues, nil)
			applyRefusingNothing(t, pool, engine, rootsMoveBack(t, pool, engine, "LEGION-208", tc.to, "the evidence does not cover the migration"))
			assertPhase(t, pool, tc.to)
			var status string
			if err := pool.QueryRow(context.Background(), "select status from issues where key = 'LEGION-208'").Scan(&status); err != nil || status != tc.status {
				t.Fatalf("status = %q, %v; want %s", status, err, tc.status)
			}
			// A backward move reaches the daemon's API and no Dispatch record, so its status write
			// posts who asked and why on the issue before the status changes.
			var posted string
			if err := pool.QueryRow(context.Background(),
				"select coalesce(payload->>'reason', '') from outbox where kind = 'dispatch_status' and issue = 'LEGION-208'").Scan(&posted); err != nil {
				t.Fatalf("read the status write: %v", err)
			}
			if want := "Legion moved this issue from accepting back to " + string(tc.to) +
				" at the architect's request: the evidence does not cover the migration."; posted != want {
				t.Fatalf("the status write posts %q on the issue, want %q", posted, want)
			}
			task := startTask(t, pool, tc.role)
			for _, want := range []string{"Phase: " + string(tc.to) + ".", "Reason: the evidence does not cover the migration.", "Pull request: #42."} {
				if !strings.Contains(task, want) {
					t.Fatalf("the %s's task %q does not carry %q", tc.role, task, want)
				}
			}
			if started := superviseRequests(t, pool, "start"); len(started) != 1 || started["LEGION-208/"+string(tc.role)] != 1 {
				t.Fatalf("starts = %v, want the %s once and nobody else", started, tc.role)
			}
			if pass, rounds := implementerPass(t, pool), implementerRounds(t, pool); pass != 1 || rounds != 0 {
				t.Fatalf("implementer pass = %d, rounds = %d; want the send-back counted as one pass and no review round", pass, rounds)
			}
			var rows int
			if err := pool.QueryRow(context.Background(), "select count(*) from phases where issue = 'LEGION-208' and role = 'architect'").Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("architect phase rows = %d, %v; want none", rows, err)
			}
		})
	}
}

// Accepting is the architect's phase: a planner's backward move from it is refused, moving and
// counting nothing.
func TestAPlannersBackwardMoveFromAcceptingIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAccepting(t, pool)
	result, err := intake.ApplyFact(context.Background(), pool, "api", "planner-backward",
		intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RolePlanner, To: phase.Planning, Reason: "replan"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{})
	if err != nil || refusalCode(result) != "BACKWARD_REFUSED" {
		t.Fatalf("the planner's move = %+v, %v; want BACKWARD_REFUSED", result.Refusal, err)
	}
	assertPhase(t, pool, phase.Accepting)
	if pass := implementerPass(t, pool); pass != 0 {
		t.Fatalf("implementer pass = %d, want none", pass)
	}
	assertOutboxKinds(t, pool, []string{})
}

// R2: a backward move asked while the issue stands at admitted is refused whoever asks for it,
// the architect included, and moves, starts and counts nothing. Admitted is the architect's own
// phase (phase.RoleFor), so the guard's reading of which role runs the phase (backwardRefusal)
// would let the architect's move through, but that reading is never reached there: admitted is
// no phase of the working line (phase.Order), so no backward row serves a move out of it, and
// the refusal names that missing row for both roles.
func TestArchitectUnchangedByABackwardMoveFromAdmitted(t *testing.T) {
	t.Parallel()
	for _, requester := range []claim.Role{claim.RoleArchitect, claim.RolePlanner} {
		t.Run(string(requester), func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
			engine := testEngine(config.DesignGateRootIssues, nil)
			move := intake.BackwardMove{Issue: "LEGION-208", Requester: requester, To: phase.Planning, Reason: "replan"}
			if requester == claim.RoleArchitect {
				move = rootsMoveBack(t, pool, engine, "LEGION-208", phase.Planning, "replan")
			}
			result, err := intake.ApplyFact(context.Background(), pool, "api", string(requester)+"-backward", move, engine, admissionStub{})
			if err != nil || refusalCode(result) != "BACKWARD_REFUSED" {
				t.Fatalf("the %s's move = %+v, %v; want BACKWARD_REFUSED", requester, result.Refusal, err)
			}
			if !strings.Contains(result.Refusal.Message, "no backward row of admitted") {
				t.Fatalf("the %s's move was refused with %q, want the refusal of a move no backward row serves", requester, result.Refusal.Message)
			}
			assertPhase(t, pool, phase.Admitted)
			var rows int
			if err := pool.QueryRow(context.Background(), "select count(*) from phases where issue = 'LEGION-208'").Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("phase rows = %d, %v; want none: a refused move counts no pass", rows, err)
			}
			assertOutboxKinds(t, pool, []string{})
		})
	}
}

// A backward move onto accepting from a later phase writes needs_review, the status the board shows
// for the phase, and starts nobody.
func TestABackwardMoveOntoAcceptingWritesNeedsReview(t *testing.T) {
	t.Parallel()
	for _, from := range []phase.Phase{phase.Retro, phase.Merging} {
		t.Run(string(from), func(t *testing.T) {
			pool := migratedPool(t)
			role := phase.RoleFor(from)
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: from, Generation: 1, Status: "retro", Rank: "U"})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: claim.Token(string(role) + "-claim")})
			applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil),
				intake.BackwardMove{Issue: "LEGION-208", Requester: role, To: phase.Accepting, Reason: "the architect should look again"})
			assertPhase(t, pool, phase.Accepting)
			var status, written string
			if err := pool.QueryRow(context.Background(), "select status from issues where key = 'LEGION-208'").Scan(&status); err != nil || status != "needs_review" {
				t.Fatalf("status = %q, %v; want needs_review", status, err)
			}
			if err := pool.QueryRow(context.Background(), "select payload->>'status' from outbox where kind = 'dispatch_status'").Scan(&written); err != nil || written != "needs_review" {
				t.Fatalf("status write = %q, %v; want needs_review", written, err)
			}
			if started := superviseRequests(t, pool, "start"); len(started) != 0 {
				t.Fatalf("the move onto accepting started %v, want nobody", started)
			}
		})
	}
}

// seedAcceptingChild seeds an issue of LEGION-208's tree under parent, in the phase and status
// given.
func seedAcceptingChild(t *testing.T, pool *pgxpool.Pool, key, parent string, at phase.Phase, status string) {
	t.Helper()
	seedIssue(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent, Phase: at, Generation: 1, Status: status, Rank: "U"})
}

// A sign-off of an issue with nothing beneath it is taken whatever the rest of the tree does: a
// child done, a child parked, a sibling elsewhere. The rule that nothing beneath an issue held
// its acceptance is gone (dispatch://INFRA-980, "A parent is accepted after its children"): an
// issue beneath whose work has still to happen now refuses the sign-off
// (TestSignOffIsRefusedWhileAnIssueBeneathIsInTheWorkflow, record.WorkBeneath), since a parent is
// accepted only once the work of every issue beneath it has happened, and once its checks pass on
// a base commit that carries its children's merges.
func TestSignOffIsAcceptedWhenNothingBeneathIsInTheWorkflow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, pool *pgxpool.Pool)
	}{
		{"nothing beneath at all", func(*testing.T, *pgxpool.Pool) {}},
		{"a child done", func(t *testing.T, pool *pgxpool.Pool) {
			seedAcceptingChild(t, pool, "LEGION-209", "LEGION-208", phase.Done, "done")
		}},
		{"a child parked in backlog", func(t *testing.T, pool *pgxpool.Pool) {
			seedAcceptingChild(t, pool, "LEGION-209", "LEGION-208", phase.Implementing, "backlog")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAccepting(t, pool)
			tc.seed(t, pool)
			engine := testEngine(config.DesignGateRootIssues, nil)
			applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-208"))
			assertPhase(t, pool, phase.Retro)
		})
	}
}

// A child is accepted while its own root is still running, as any issue is whatever surrounds it.
func TestSignOffOnAChildIsAcceptedWhileItsRootRuns(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
	seedAcceptingChild(t, pool, "LEGION-209", "LEGION-208", phase.Accepting, "needs_review")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleReviewer, Claim: "review-claim", HandoffCommit: "review-1", Summary: "reviewed",
		Decision: &record.ReviewDecision{State: "approved", Head: "head"}})

	engine := testEngine(config.DesignGateRootIssues, nil)
	applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-209"))

	if got := issueAt(t, pool, "LEGION-209"); got != phase.Retro {
		t.Fatalf("the child is in phase %s, want retro", got)
	}
}
