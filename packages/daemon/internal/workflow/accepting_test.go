package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

const acceptingCheck = "ci"

func seedAccepting(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Accepting, Generation: 1, Status: "needs_review", Rank: "U"}, phase.Accepting)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head",
		CheckedHead: "head", CheckRuns: []record.AttemptRun{{Name: acceptingCheck, ID: 1}}, Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "implement-1"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1", HandoffVersion: 1, Summary: "reviewed",
		Decision: &record.ReviewDecision{State: "approved", Head: "head"}})
}

func TestAnApprovalMovesTheIssueIntoAcceptingStartingNobody(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Reviewing)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1", HandoffVersion: 1, Summary: "looks right"})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}})

	engine := testEngine(config.DesignGateRootIssues, nil)
	const reviewID = 42
	applyRefusingNothing(t, pool, engine,
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: reviewID, State: "approved", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})
	assertPhase(t, pool, phase.Reviewing)
	if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || pr.ReviewSeen.ID != reviewID {
		t.Fatalf("the review observation was not stored: %+v", pr)
	}
	assertOutboxKinds(t, pool, nil)
	row := reviewerRow(t, pool)
	if row.Decision != nil || row.HandoffRecord != "review-1" || row.HandoffVersion != 1 {
		t.Fatalf("the review observation rewrote the accepted handoff: %+v", row)
	}
	row.Decision = &record.ReviewDecision{State: "approved", Head: headOne, ReviewID: reviewID, Body: "ship it"}
	move(t, pool, engine, "LEGION-208", TriggerReviewApproved, record.TaskPlace{}, row)

	assertPhase(t, pool, phase.Accepting)
	var status string
	if err := pool.QueryRow(context.Background(), "select status from issues where key = 'LEGION-208'").Scan(&status); err != nil || status != "in_progress" {
		t.Fatalf("status = %q, %v; want in_progress kept", status, err)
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
	if back := ownerStepSendBack(t, pool, "LEGION-208"); back != (workerevent.Event{}) {
		t.Fatalf("the publication of the owner-step of a forward entry records the send_back %+v, want none", back)
	}
}

func TestSignOffIsRefusedOutsideAccepting(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Reviewing, phase.Merging} {
		t.Run(string(at), func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: at, Generation: 1, Status: PhaseStatus(at), Rank: "U"}, at)
			engine := testEngine(config.DesignGateRootIssues, nil)
			result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "signoff", rootsSignOff(t, pool, engine, "LEGION-208"), engine, admissionStub{})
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
	assertOutboxKinds(t, pool, []string{"supervise"})
	task := startTask(t, pool, claim.RoleImplementer)
	for _, want := range []string{"Phase: retro.", "Pull request: sjawhar/legion#42."} {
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

func TestTheArchitectsCompletionInAcceptingIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAccepting(t, pool)
	engine := testEngine(config.DesignGateRootIssues, nil)
	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "architect-complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleArchitect, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleArchitect), Summary: "accepted", Commit: "head"},
		completion(pool, engine, "architect-complete"), engine, admissionStub{})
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

func TestTheArchitectsBackwardMoveFromAcceptingStartsThePhaseAndCountsAPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		to     phase.Phase
		role   claim.Role
		status string
	}{
		{phase.Implementing, claim.RoleImplementer, "in_progress"},
		{phase.Testing, claim.RoleTester, "in_progress"},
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
			var statusRows int
			if err := pool.QueryRow(context.Background(), "select count(*) from outbox where kind = 'dispatch_status' and issue = 'LEGION-208'").Scan(&statusRows); err != nil || statusRows != 0 {
				t.Fatalf("status rows = %d, %v; want none: Dispatch's status stands and the reason goes as its own message", statusRows, err)
			}
			var bodies []string
			messages, err := pool.Query(context.Background(), "select payload->>'body' from outbox where kind = $1 and issue = 'LEGION-208' order by id",
				string(record.OutboxKindDispatchMessage))
			if err != nil {
				t.Fatalf("read the message rows: %v", err)
			}
			for messages.Next() {
				var body string
				if err := messages.Scan(&body); err != nil {
					t.Fatalf("scan a message row: %v", err)
				}
				bodies = append(bodies, body)
			}
			messages.Close()
			if want := "Legion moved this issue from accepting back to " + string(tc.to) +
				" at the architect's request: the evidence does not cover the migration."; len(bodies) != 1 || bodies[0] != want {
				t.Fatalf("the message rows = %q, want the one reason %q", bodies, want)
			}
			task := startTask(t, pool, tc.role)
			for _, want := range []string{"Phase: " + string(tc.to) + ".", "Reason: the evidence does not cover the migration.", "Pull request: sjawhar/legion#42."} {
				if !strings.Contains(task, want) {
					t.Fatalf("the %s's task %q does not carry %q", tc.role, task, want)
				}
			}
			if started := superviseRequests(t, pool, "start"); len(started) != 1 || started["LEGION-208/"+string(tc.role)] != 1 {
				t.Fatalf("starts = %v, want the %s once and nobody else", started, tc.role)
			}
			if pass := implementerPass(t, pool); pass != 1 {
				t.Fatalf("implementer pass = %d, want the send-back counted as one pass", pass)
			}
			var rows int
			if err := pool.QueryRow(context.Background(), "select count(*) from phases where issue = 'LEGION-208' and role = 'architect'").Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("architect phase rows = %d, %v; want none", rows, err)
			}
		})
	}
}

func TestAPlannersBackwardMoveFromAcceptingIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAccepting(t, pool)
	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "planner-backward",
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
			result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", string(requester)+"-backward", move, engine, admissionStub{})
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

func TestABackwardMoveOntoAcceptingKeepsAnActiveStatus(t *testing.T) {
	t.Parallel()
	for _, from := range []phase.Phase{phase.Retro, phase.Merging} {
		t.Run(string(from), func(t *testing.T) {
			pool := migratedPool(t)
			role := recordtest.LineRole(from)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: from, Generation: 1, Status: "retro", Rank: "U"}, from)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: claim.Token(string(role) + "-claim")})
			applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil),
				intake.BackwardMove{Issue: "LEGION-208", Requester: role, To: phase.Accepting, Reason: "the architect should look again"})
			assertPhase(t, pool, phase.Accepting)
			var status string
			if err := pool.QueryRow(context.Background(), "select status from issues where key = 'LEGION-208'").Scan(&status); err != nil || status != "in_progress" {
				t.Fatalf("status = %q, %v; want in_progress", status, err)
			}
			var statusRows int
			if err := pool.QueryRow(context.Background(), "select count(*) from outbox where kind = 'dispatch_status'").Scan(&statusRows); err != nil || statusRows != 0 {
				t.Fatalf("status rows = %d, %v; want none: the daemon writes no display stage", statusRows, err)
			}
			if started := superviseRequests(t, pool, "start"); len(started) != 0 {
				t.Fatalf("the move onto accepting started %v, want nobody", started)
			}
			want := workerevent.Event{Kind: workerevent.SendBack, Issue: "LEGION-208", Role: string(role), From: string(from),
				To: string(phase.Accepting), Reason: "backward"}
			if back := ownerStepSendBack(t, pool, "LEGION-208"); back != want {
				t.Fatalf("the publication of the owner-step records the send_back %+v, want %+v", back, want)
			}
			if again := ownerStepSendBack(t, pool, "LEGION-208"); again != (workerevent.Event{}) {
				t.Fatalf("a second owner-step of the run records the send_back %+v, want none: the move is taken once", again)
			}
		})
	}
}

func ownerStepSendBack(t *testing.T, pool *pgxpool.Pool, key string) workerevent.Event {
	t.Helper()
	ctx := context.Background()
	var notice record.Notice
	if err := pool.QueryRow(ctx, "select payload from outbox where kind = 'notice' and issue = $1 and payload->>'kind' = $2",
		key, string(record.OwnerStepNotice)).Scan(&notice); err != nil {
		t.Fatalf("read the owner-step of %s: %v", key, err)
	}
	if notice.OwnerStep == nil {
		t.Fatalf("the owner-step of %s names no run: %+v", key, notice)
	}
	var back workerevent.Event
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		back, err = record.TakeOwnerSendBack(ctx, tx, key, notice.Role, *notice.OwnerStep)
		return err
	}); err != nil {
		t.Fatalf("take the move bound to the owner-step of %s: %v", key, err)
	}
	return back
}

func seedAcceptingChild(t *testing.T, pool *pgxpool.Pool, key, parent string, at phase.Phase, status string) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent, Phase: at, Generation: 1, Status: status, Rank: "U"}, at)
}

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

func TestSignOffOnAChildIsAcceptedWhileItsRootRuns(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedAcceptingChild(t, pool, "LEGION-209", "LEGION-208", phase.Accepting, "needs_review")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleReviewer, Claim: "review-claim", HandoffCommit: "review-1", Summary: "reviewed",
		Decision: &record.ReviewDecision{State: "approved", Head: "head"}})

	engine := testEngine(config.DesignGateRootIssues, nil)
	applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, "LEGION-209"))

	if got := issueAt(t, pool, "LEGION-209"); got != phase.Retro {
		t.Fatalf("the child is in phase %s, want retro", got)
	}
}
