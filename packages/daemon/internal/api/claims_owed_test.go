package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func askOwed(h *harness, req OwedRequest) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/claims/owed", req, nil)
}

func (c liveClaim) owed(t *testing.T) OwedResponse {
	t.Helper()
	recorder := askOwed(c.h, OwedRequest{ClaimToken: c.token, SessionID: c.session, Secret: c.secret})
	if recorder.Code != http.StatusOK {
		t.Fatalf("owed for %s = %d, want 200; body %s", c.token, recorder.Code, recorder.Body)
	}
	var answer OwedResponse
	decodeInto(t, recorder, &answer)
	return answer
}

func (c liveClaim) owes(t *testing.T, want string) {
	t.Helper()
	if got := c.owed(t); !got.Owes || got.Work != want || got.WorkID == "" {
		t.Fatalf("%s owes %+v, want it to owe %q under a workId", c.token, got, want)
	}
}

func (c liveClaim) owesNothing(t *testing.T) {
	t.Helper()
	if got := c.owed(t); got.Owes || got.Work != "" || got.WorkID != "" {
		t.Fatalf("%s owes %+v, want nothing, no work named and no workId", c.token, got)
	}
}

func withoutWorkID(t *testing.T, got OwedResponse) OwedResponse {
	t.Helper()
	if got.Owes != (got.WorkID != "") {
		t.Fatalf("the answer %+v owes %t and carries the workId %q, want a workId exactly when work is owed", got, got.Owes, got.WorkID)
	}
	got.WorkID = ""
	return got
}

func (c liveClaim) claimNow(t *testing.T) supervise.Claim {
	t.Helper()
	return machineOf(t, c).Claim()
}

func machineOf(t *testing.T, c liveClaim) *supervise.Machine {
	t.Helper()
	machine, ok := c.h.supervisor.Machine(c.token)
	if !ok {
		t.Fatalf("no machine for %s", c.token)
	}
	return machine
}

func TestClaimOwedFollowsThePhaseAsTheWorkflowMovesTheIssue(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	ctx := context.Background()
	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
		Project: testProject, Title: "LEGION-208", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head", CheckedHead: "head", Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}

	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	implementer.owes(t, "the implementing phase of LEGION-208")

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}))
	assertIssuePhase(t, h, phase.Testing)
	implementer.owesNothing(t)

	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)
	tester.owes(t, "the testing phase of LEGION-208")

	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}))
	assertIssuePhase(t, h, phase.Reviewing)
	tester.owesNothing(t)
	implementer.owesNothing(t)

	tester.secret = h.registered(h.relaunch(tester.token), tester.session).Secret
	tester.owesNothing(t)

	reviewer := newLiveClaim(t, h, "LEGION-208", claim.RoleReviewer)
	takeStart(t, h, reviewer.token, "LEGION-208", claim.RoleReviewer)
	reviewer.owes(t, "the reviewing phase of LEGION-208")

	completion(t, h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "reviewed",
		Report: reviewer.report("review", 1)}))
	assertIssuePhase(t, h, phase.Reviewing)
	reviewer.owesNothing(t)
}

// If this test fails because it is brittle, delete it.
func TestClaimOwedIsNothingWhileTheClaimIsBehindItsEntry(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	ctx := context.Background()
	seedIssueAt(t, h, "LEGION-208", phase.Reviewing)
	reviewer := newLiveClaim(t, h, "LEGION-208", claim.RoleReviewer)
	seedEntry(t, h, "LEGION-208", claim.RoleReviewer, 1)
	takeTask(t, h, reviewer.token, "outbox:entry-1", "review entry 1", 1, 1)
	reviewer.owes(t, "the reviewing phase of LEGION-208")

	if _, err := h.store.Pool().Exec(ctx, `update phases set handoff_commit = 'reviewed'
		where issue = 'LEGION-208' and role = $1`, string(claim.RoleReviewer)); err != nil {
		t.Fatalf("record the reviewer's completion: %v", err)
	}
	reviewer.owesNothing(t)

	seedEntryRun(t, h, "LEGION-208", claim.RoleReviewer, record.RunEntry{Entry: 2, Task: "work this phase entry"})
	if serving := reviewer.claimNow(t).ServingEntry(claim.RoleReviewer); serving != 1 {
		t.Fatalf("the reviewer serves entry %d, want 1: the case's own premise", serving)
	}
	reviewer.owesNothing(t)

	queueTask(t, h, reviewer.token, "outbox:entry-2", "review entry 2", 2, 1)
	if now := reviewer.claimNow(t); now.GivenEntry != 2 || now.ServingEntry(claim.RoleReviewer) != 1 {
		t.Fatalf("the reviewer was given entry %d and serves entry %d, want given 2 and serving 1: the task of entry 2 is queued and unconfirmed",
			now.GivenEntry, now.ServingEntry(claim.RoleReviewer))
	}
	reviewer.owesNothing(t)
}

func TestAReportOnAMergeableHeadOwesNoMergeOfTheBase(t *testing.T) {
	t.Parallel()
	h, engine, _ := newEntryHarness(t)
	owedIssue(t, h)
	_, tester := implemented(t, h)
	ctx := t.Context()
	seeded, err := h.store.Pool().Exec(ctx, `update pull_requests set merge_forward =
		jsonb_build_object('head', head_sha, 'base', 'main', 'role', 'implementer',
			'phase', 'testing', 'why', 'base-rules-unread', 'askedAt', now())
		where repo = 'acme/widgets' and number = 42 and issue = 'LEGION-208' and head_sha = $1`, headSHA)
	if err != nil || seeded.RowsAffected() != 1 {
		t.Fatalf("seed the legacy base merge request for %s: %s (%v)", headSHA, seeded, err)
	}
	applyEntryFact(t, h, engine, "github-read", intake.PullRequestMergeability{
		Repo: "acme/widgets", Number: 42, Base: "main", HeadSHA: headSHA,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: time.Now(),
	})
	tester.owes(t, "the testing phase of LEGION-208")
	reviewer := tested(t, h, tester)
	reviewer.owes(t, "the reviewing phase of LEGION-208")
	completion(t, h.complete(completionOf(t, reviewer, "review", headSHA, 1)))
	var queued int
	if err := h.store.Pool().QueryRow(ctx, `select count(*) from outbox
		where issue = 'LEGION-208' and kind = 'merge_forward'`).Scan(&queued); err != nil {
		t.Fatalf("count automatic base merge messages: %v", err)
	}
	if queued != 0 {
		t.Fatalf("the daemon queued %d automatic base merge messages for a mergeable head, want none", queued)
	}
}

// If this test fails because it is brittle, delete it.
func TestClaimOwedIsOwedOnlyWhereTheCompletionRouteTakesACompletion(t *testing.T) {
	t.Parallel()
	t.Run("moved on", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		implementer, _ := implemented(t, h)
		implementer.owesNothing(t)
		refused(t, h.complete(completionOf(t, implementer, "implement", headSHA, 1)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	})

	t.Run("completion recorded", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		reviewer := tested(t, h, tester)
		completion(t, h.complete(completionOf(t, reviewer, "review", headSHA, 1)))
		assertIssuePhase(t, h, phase.Reviewing)
		reviewer.owesNothing(t)
		refused(t, h.complete(completionOf(t, reviewer, "review", headSHA, 1)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	})

	t.Run("the implementer still owes its phase after conflict confirmation", func(t *testing.T) {
		t.Parallel()
		h, engine, _ := newEntryHarness(t)
		owedIssue(t, h)
		implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
		first := time.Now()
		for i, readAt := range []time.Time{first, first.Add(time.Minute)} {
			applyEntryFact(t, h, engine, fmt.Sprintf("conflict-read-%d", i), intake.PullRequestMergeability{
				Repo: "acme/widgets", Number: 42, Base: "main", HeadSHA: headSHA,
				Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, ReadAt: readAt,
			})
		}
		_, _, pr := handoffRecord(t, h, "LEGION-208")
		if pr == nil || pr.ConflictingHead != headSHA {
			t.Fatalf("the pull request after two conflicting reads = %+v, want a confirmed conflict of %s", pr, headSHA)
		}
		implementer.owes(t, "the implementing phase of LEGION-208")
		completion(t, h.complete(completionOf(t, implementer, "implement", headSHA, 1)))
		assertIssuePhase(t, h, phase.Testing)
	})

	t.Run("the merger starts after retro with a legacy base merge request", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		seeded, err := h.store.Pool().Exec(t.Context(), `update pull_requests set merge_forward =
			jsonb_build_object('head', head_sha, 'base', 'main', 'role', 'implementer',
				'phase', 'reviewing', 'why', 'base-rules-unread', 'askedAt', now())
			where repo = 'acme/widgets' and number = 42 and issue = 'LEGION-208' and head_sha = $1`, headSHA)
		if err != nil || seeded.RowsAffected() != 1 {
			t.Fatalf("seed the legacy base merge request for %s: %s (%v)", headSHA, seeded, err)
		}
		merger := retroIntoMerging(t, h)
		merger.owes(t, "the merging phase of LEGION-208")
		completion(t, h.complete(mergerCompletion(t, merger, headSHA)))
	})

	t.Run("own backward move", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		reviewer := tested(t, h, tester)
		reviewer.owes(t, "the reviewing phase of LEGION-208")
		movesBack(t, h, reviewer, phase.Implementing)
		assertIssuePhase(t, h, phase.Implementing)
		reviewer.owesNothing(t)
		completion(t, h.complete(completionOf(t, reviewer, "review", headSHA, 1)))
	})

	t.Run("round ended by its own review", func(t *testing.T) {
		t.Parallel()
		h, engine := newOwedHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		reviewer := tested(t, h, tester)
		reviewer.owes(t, "the reviewing phase of LEGION-208")
		reviewersOwnReview(t, h, engine, reviewer, time.Now())
		assertIssuePhase(t, h, phase.Implementing)
		reviewer.owesNothing(t)
		completion(t, h.complete(completionOf(t, reviewer, "review", headSHA, 1)))
	})

	t.Run("pending task with no phase", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		planner := planned(t, h)
		queueTask(t, h, planner.token, "outbox:no-phase", "Read the review of your plan.", 0, 1)
		if pending := planner.claimNow(t).Pending; pending == nil || pending.Phase != "" || !pending.ConfirmedAt.IsZero() {
			t.Fatalf("the planner holds %+v, want a task of no phase, unconfirmed: the case's own premise", pending)
		}
		planner.owesNothing(t)
		refused(t, h.complete(completionOf(t, planner, "plan", "", 1)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	})

	t.Run("serves no run of this generation", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		seedIssueAt(t, h, "LEGION-208", phase.Testing)
		seedEntry(t, h, "LEGION-208", claim.RoleTester, 1)
		tester := untaskedClaim(t, h, "LEGION-208", claim.RoleTester)
		holdingTask(t, h, tester, supervise.RequestDeliver{Task: "Look at the flaky test.", ID: "outbox:no-phase", Generation: 1})
		tester.owesNothing(t)
		refused(t, h.complete(completionOf(t, tester, "test", headSHA, 1)), http.StatusConflict, "HANDOFF_NO_RUN")
	})

	t.Run("handoff record newer than the last completion", func(t *testing.T) {
		t.Parallel()
		h, engine := newOwedHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		reviewer := tested(t, h, tester)
		completion(t, h.complete(completionOf(t, reviewer, "review", headSHA, 1)))
		reviewersOwnReview(t, h, engine, reviewer, time.Now().Add(time.Minute))
		assertIssuePhase(t, h, phase.Implementing)
		reviewer.report("review", 2)
		reviewer.owesNothing(t)
		refused(t, h.complete(completionOf(t, reviewer, "review", headSHA, 2)), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
	})

	t.Run("work outside the phase", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		planner := planned(t, h)
		turnOfItsOwn(t, planner)
		planner.owesNothing(t)
		refused(t, h.complete(completionOf(t, planner, "plan", "", 1)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	})

	t.Run("a phase no role works", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		heldByStop(t, h, "LEGION-208", phase.Testing)
		assertIssuePhase(t, h, phase.Held)
		tester.owesNothing(t)
		refused(t, h.complete(completionOf(t, tester, "test", headSHA, 1)), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
	})

	t.Run("behind the entry", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		reviewer := tested(t, h, tester)
		movesBack(t, h, reviewer, phase.Testing)
		assertIssuePhase(t, h, phase.Testing)
		if run := entryRunOf(t, h, "LEGION-208", claim.RoleTester); run.Entry.Entry != 2 || !run.Entry.MovedBack {
			t.Fatalf("the tester's run = %+v, want entry 2 raised by a move back: the case's own premise", run.Entry)
		}
		if serving := tester.claimNow(t).ServingEntry(claim.RoleTester); serving != 1 {
			t.Fatalf("the tester serves entry %d, want 1: the case's own premise", serving)
		}
		tester.owesNothing(t)
		refused(t, h.complete(completionOf(t, tester, "test", headSHA, 2)), http.StatusConflict, "HANDOFF_STALE_ENTRY")
	})

	t.Run("an open entry with no completion", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		tester.owes(t, "the testing phase of LEGION-208")
		completion(t, h.complete(completionOf(t, tester, "test", headSHA, 1)))
		assertIssuePhase(t, h, phase.Reviewing)
	})

	for _, status := range record.OutOfWorkflowStatuses {
		if status == record.DoneStatus {
			continue
		}
		t.Run("moved out of the workflow to "+status, func(t *testing.T) {
			t.Parallel()
			h, engine, _ := newEntryHarness(t)
			parent := "LEGION-208"
			h.recordIssue(record.Issue{Key: parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parent,
				Project: testProject, Title: parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress"})
			h.recordIssue(record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parent, Parent: &parent,
				Project: testProject, Title: "LEGION-209", Phase: phase.Testing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress"})
			tester := newLiveClaimIn(t, h, parent, "LEGION-209", claim.RoleTester)
			tester.owes(t, "the testing phase of LEGION-209")
			applyEntryFact(t, h, engine, "moved-out-of-the-workflow", intake.DispatchIssue{Key: "LEGION-209", Status: status, Title: "LEGION-209",
				Parent: parent, ResolvedRepo: "acme/widgets"})
			if child := readIssue(t, h, "LEGION-209"); child == nil || child.Phase != phase.Done {
				t.Fatalf("the child moved out of the workflow to %s = %+v, want it in done: the case's own premise", status, child)
			}
			tester.owesNothing(t)
			refused(t, h.complete(completionOf(t, tester, "test", headSHA, 1)), http.StatusConflict, "CHECK_LOOK_NOT_SERVED")
		})
	}

	t.Run("tree closed", func(t *testing.T) {
		t.Parallel()
		h, engine, _ := newEntryHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		applyEntryFact(t, h, engine, "closed", intake.DispatchIssue{Key: "LEGION-208", Status: "done", Title: "LEGION-208", ResolvedRepo: "acme/widgets"})
		if root := readIssue(t, h, "LEGION-208"); root == nil || !root.Lingers() {
			t.Fatalf("the closed root = %+v, want its tree lingering: the case's own premise", root)
		}
		tester.owesNothing(t)
		refused(t, h.complete(completionOf(t, tester, "test", headSHA, 1)), http.StatusConflict, "CHECK_LOOK_NOT_SERVED")
	})
}

const owedReviewApp = "legion-review[bot]"

func newOwedHarness(t *testing.T) (*harness, *workflow.Engine) {
	t.Helper()
	h, engine, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewAppLogin: owedReviewApp})
	return h, engine
}

func owedIssue(t *testing.T, h *harness) {
	t.Helper()
	ctx := context.Background()
	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
		Project: testProject, Title: "LEGION-208", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress"})
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: headSHA, CheckedHead: headSHA, Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}
}

func retroIntoMerging(t *testing.T, h *harness) liveClaim {
	t.Helper()
	setIssue(t, h, "LEGION-208", func(issue *record.Issue) { issue.Phase = phase.Retro })
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "retro done", Commit: headSHA,
		PlanRating: new(3), PlanReason: new("The plan fit the work.")}))
	assertIssuePhase(t, h, phase.Merging)
	merger := newLiveClaim(t, h, "LEGION-208", claim.RoleMerger)
	takeStart(t, h, merger.token, "LEGION-208", claim.RoleMerger)
	return merger
}

func mergerCompletion(t *testing.T, merger liveClaim, commit string) HandoffCompleteRequest {
	t.Helper()
	return HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged", Commit: commit}
}

func completionOf(t *testing.T, c liveClaim, word, commit string, version int) HandoffCompleteRequest {
	t.Helper()
	request := HandoffCompleteRequest{GrantID: c.grant(t), Summary: word + " done", Commit: commit,
		Report: c.report(word, version)}
	if word == "test" {
		request.Verdict = "pass"
	}
	return request
}

func implemented(t *testing.T, h *harness) (implementer, tester liveClaim) {
	t.Helper()
	implementer = newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	completion(t, h.complete(completionOf(t, implementer, "implement", headSHA, 1)))
	assertIssuePhase(t, h, phase.Testing)
	tester = newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)
	return implementer, tester
}

func tested(t *testing.T, h *harness, tester liveClaim) liveClaim {
	t.Helper()
	completion(t, h.complete(completionOf(t, tester, "test", headSHA, 1)))
	assertIssuePhase(t, h, phase.Reviewing)
	reviewer := newLiveClaim(t, h, "LEGION-208", claim.RoleReviewer)
	takeStart(t, h, reviewer.token, "LEGION-208", claim.RoleReviewer)
	return reviewer
}

func planned(t *testing.T, h *harness) liveClaim {
	t.Helper()
	seedIssueAt(t, h, "LEGION-208", phase.Planning)
	planner := newLiveClaim(t, h, "LEGION-208", claim.RolePlanner)
	planner.owes(t, "the planning phase of LEGION-208")
	completion(t, h.complete(completionOf(t, planner, "plan", "", 1)))
	assertIssuePhase(t, h, phase.Implementing)
	return planner
}

func turnOfItsOwn(t *testing.T, c liveClaim) {
	t.Helper()
	machine := machineOf(t, c)
	ctx := context.Background()
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: c.token}); err != nil {
		t.Fatalf("end the turn of %s: %v", c.token, err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: c.token}); err != nil {
		t.Fatalf("start a turn of %s's own: %v", c.token, err)
	}
}

func movesBack(t *testing.T, h *harness, c liveClaim, to phase.Phase) {
	t.Helper()
	recorder := h.request(http.MethodPost, "/legion/v1/phase/backward",
		PhaseBackwardRequest{GrantID: c.grant(t), To: to, Reason: "the fix does not cover the empty list"}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the move back of %s to %s = %d: %s", c.token, to, recorder.Code, recorder.Body)
	}
}

func reviewersOwnReview(t *testing.T, h *harness, engine *workflow.Engine, reviewer liveClaim, submitted time.Time) {
	t.Helper()
	applyEntryFact(t, h, engine, "review-changes-requested", intake.PullRequestReview{Repo: "acme/widgets", Number: 42, ID: 1, SubmittedAt: submitted,
		State: "changes_requested", CommitID: headSHA, HeadSHA: headSHA, Author: owedReviewApp, Body: "The empty list is not covered.",
		Submitted: &record.SubmittedReview{Issue: "LEGION-208", Repo: "acme/widgets", Number: 42, Head: headSHA, Event: record.ReviewRequestChanges,
			Claim: reviewer.token, Session: reviewer.session, Entry: roleEntry(t, h, "LEGION-208", claim.RoleReviewer), ReviewID: 1, SubmittedAt: submitted}})
}

func TestClaimOwedIsNothingForARoleWhosePhaseAnotherRoleWorks(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	for _, tc := range []struct {
		issue string
		at    phase.Phase
		role  claim.Role
	}{
		{issue: "LEGION-301", at: phase.Reviewing, role: claim.RoleTester},
		{issue: "LEGION-302", at: phase.Done, role: claim.RoleMerger},
		{issue: "LEGION-303", at: phase.Accepting, role: claim.RoleImplementer},
		{issue: "LEGION-304", at: phase.Accepting, role: claim.RoleArchitect},
		{issue: "LEGION-305", at: phase.Done, role: claim.RoleImplementer},
		{issue: "LEGION-306", at: phase.Admitted, role: claim.RoleArchitect},
	} {
		t.Run(string(tc.role)+" in "+string(tc.at), func(t *testing.T) {
			seedIssueAt(t, h, tc.issue, tc.at)
			c := newLiveClaim(t, h, tc.issue, tc.role)
			if tc.role == claim.RoleArchitect {
				if got := c.owed(t); got != (OwedResponse{}) {
					t.Fatalf("the ordinary architect in %s is told %+v, want nothing and no architect named", tc.at, got)
				}
			} else {
				c.owesNothing(t)
			}
		})
	}
}

// The owed answer names a wait an architect declared on its run while the wait stands, as it names
// a phase worker's: the daemon ends a wait with a prompt of its own that no news report answers, so
// the architect's plugin learns of that end from this answer alone (owedCheck in
// packages/pi-shared/src/phase-reminder.ts). The architect of an issue in accepting runs the open
// run of the owner's acceptance, on which it declares the wait. Its control: once the wait has
// ended, the answer names none. Its plant (prs1-plant-arch-wait.patch, run off-box): the route
// reading no wait for an architect, under which the first read names none.
func TestClaimOwedNamesAnArchitectsStandingWait(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Accepting)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	generation := issueGeneration(t, h, architect.issue)
	var runs bool
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
		_, runs, err = record.NewStore().RunOfClaim(ctx, tx, architect.issue, generation, architect.token)
		return err
	}); err != nil {
		t.Fatalf("read the run of %s: %v", architect.token, err)
	}
	if !runs {
		t.Fatalf("the architect of LEGION-208 in accepting runs no run at generation %d, so no wait stands on one: this test proves nothing", generation)
	}
	run := standingRunWait(t, h, architect, "wait-architect", time.Now().UTC().Add(time.Hour))
	if got := architect.owed(t).Wait; got == nil || got.ID != "wait-architect" {
		t.Fatalf("the architect whose wait stands is told the wait %+v, want wait-architect", got)
	}

	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().EndRunWait(ctx, tx, run.Ref, "wait-architect", "news", "test-news", time.Now().UTC())
		return err
	}); err != nil {
		t.Fatalf("end the wait: %v", err)
	}
	if got := architect.owed(t).Wait; got != nil {
		t.Fatalf("the architect whose wait ended is told the wait %+v, want none", got)
	}
}

func TestTheOwedRouteAtAStepOwesTheRunningStepsRoleItsWork(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()})
	seedCheckerStep(t, h, key)
	seedIssueAt(t, h, key, phase.Step)
	seedEntry(t, h, key, "checker", 1)
	architect := newLiveClaim(t, h, key, claim.RoleArchitect)
	for _, tc := range []struct {
		role claim.Role
		owes bool
	}{{"checker", true}, {"critic", false}} {
		t.Run(string(tc.role), func(t *testing.T) {
			worker := newLiveClaim(t, h, key, tc.role)
			takeTask(t, h, worker.token, "outbox:77", "the step of "+key, 1, 1)

			got := worker.owed(t)

			if got.Owes != tc.owes || (got.Work != "") != tc.owes || (got.WorkID != "") != tc.owes || got.Architect != architect.token {
				t.Fatalf("the %s at the checker's running step is told %+v; want owes %t, work and workId named exactly when owed, and the architect %s",
					tc.role, got, tc.owes, architect.token)
			}
		})
	}
}

func issueReadAt(key string, p phase.Phase, generation uint64) *record.Issue {
	issue := record.Issue{Key: key, Phase: p, Generation: generation}
	issue.Running = record.RunningOf(record.PhaseCopy{Phase: p}, false, nil)
	return &issue
}

func positionOf(issue *record.Issue) completionPosition {
	return completionPosition{issue: issue, phase: issue.Phase, hold: issue.Hold}
}

func TestClaimOwedIsTheMergeUntilTheMergersPullRequestIsMerged(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Merging)
	recordPullRequest(t, h, record.PullRequestOpen)

	merger := newLiveClaim(t, h, "LEGION-208", claim.RoleMerger)
	merger.owes(t, "the merging phase of LEGION-208")

	recordPullRequest(t, h, record.PullRequestMerged)
	assertIssuePhase(t, h, phase.Merging)
	merger.owesNothing(t)
}

func TestClaimOwedIsNothingOnceTheDaemonHasFailedTheClaim(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	tester.owes(t, "the testing phase of LEGION-208")

	recorder, answer := h.turnOutcome(claim.TurnOutcomeRequest{
		ClaimToken: tester.token, SessionID: tester.session, Secret: tester.secret,
		Generation: h.stored(tester.token).Generation, Sequence: 1, Outcome: claim.TurnRefused,
		Message: "400 the provider refused the reminder's turn", HTTPStatus: http.StatusBadRequest, Unprompted: true,
	})
	if recorder.Code != http.StatusOK || !answer.Failed {
		t.Fatalf("the refused reminder's turn = %d %+v, want 200 with the claim failed; body %s", recorder.Code, answer, recorder.Body)
	}
	if state := h.stored(tester.token).State; state != supervise.StateFailed {
		t.Fatalf("the refused reminder's turn left %s %s, want it failed", tester.token, state)
	}
	request := OwedRequest{ClaimToken: tester.token, SessionID: tester.session, Secret: tester.secret}
	recorder = askOwed(h, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("owed for failed %s = %d, want 200; body %s", tester.token, recorder.Code, recorder.Body)
	}
	var owed OwedResponse
	decodeInto(t, recorder, &owed)
	if owed != (OwedResponse{}) {
		t.Fatalf("owed for failed %s = %+v, want no work or architect", tester.token, owed)
	}
	request.Secret = "not-the-secret"
	wantRefusal(t, askOwed(h, request), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
}

func TestClaimOwedIsTheProductionCheckLookItsTesterHolds(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleTester, false, false)
	tester := newCheckLookClaim(t, h, "LEGION-208", claim.RoleTester, 2)
	tester.owes(t, "the production check of LEGION-208")

	seedCheck(t, h, "LEGION-208", claim.RoleTester, true, false)
	tester.owesNothing(t)
}

type owedLookAfterTaskDispatch struct {
	*taskRegistrationDispatch
	dispatch.TaskWorkflowClient
	launch  claim.TaskLaunch
	proof   claim.TaskLaunchProof
	session string
	reads   int
}

func (d *owedLookAfterTaskDispatch) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return d.taskRegistrationDispatch.WorkflowSnapshot(ctx, issue)
}

func (d *owedLookAfterTaskDispatch) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	d.reads++
	if launch != d.launch || session != d.session || proof != d.proof {
		return false, errors.New("the prior task eligibility read did not carry the exact launch")
	}
	return false, nil
}

func TestClaimOwedIsNoLookItsTesterHasNotTaken(t *testing.T) {
	t.Parallel()
	var authority *owedLookAfterTaskDispatch
	h, _, tester, machine := mergedCloseBehindATestingTurn(t, func(options *Options) {
		authority = &owedLookAfterTaskDispatch{taskRegistrationDispatch: options.Dispatch.(*taskRegistrationDispatch)}
		options.Dispatch = authority
	})
	pending := machine.Claim().Pending
	if pending == nil || pending.TaskLaunch == nil || pending.ConfirmedAt.IsZero() {
		t.Fatalf("want the confirmed testing delivery before the look; held %+v", pending)
	}
	authority.launch, authority.proof, authority.session = *pending.TaskLaunch, pending.TaskLaunchProof, tester.session
	tester.owesNothing(t)
	if authority.reads != 1 {
		t.Fatalf("before a look is taken, read prior task eligibility %d times, want one", authority.reads)
	}

	retireClosedTaskDelivery(t, tester, machine)
	tester.worksLook(t, 1, recordedCheck(t, h, "LEGION-209").OpenedAt)
	first, repeated := tester.owed(t), tester.owed(t)
	if !first.Owes || first.Work != "the production check of LEGION-209" || first.WorkID == "" || repeated.WorkID != first.WorkID {
		t.Fatalf("held look answered %+v and %+v, want the same production look identity", first, repeated)
	}
	if authority.reads != 1 {
		t.Fatalf("the confirmed look read the prior task's eligibility again: %d total reads", authority.reads)
	}
}

func TestClaimOwedReadsTheRelaunchDeliveryAsNoWork(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	for _, confirmed := range []time.Time{{}, opened.Add(time.Hour)} {
		relaunch := &supervise.Delivery{ID: "relaunch:owed", Task: "Your previous process ended because the process died.", ConfirmedAt: confirmed}
		if !relaunch.Relaunch() || supervise.HoldsTask(relaunch) {
			t.Fatalf("%s reads as a task of the claim's, want the daemon's own delivery of a relaunch's record", relaunch.ID)
		}
		serving := supervise.Claim{Role: claim.RoleTester, Pending: relaunch, ServingCheckLook: supervise.CheckLook{Look: 2, OpenedAt: opened}}
		done := positionOf(&record.Issue{Key: "LEGION-208", Phase: phase.Done})
		done.check = &record.ProductionCheck{Issue: "LEGION-208", OpenedAt: opened, Role: claim.RoleTester, Looks: 2, LookOpen: true}
		if got, want := withoutWorkID(t, owedBy(serving, done, "")), (OwedResponse{Owes: true, Work: "the production check of LEGION-208"}); got != want {
			t.Errorf("a tester serving a look and holding %s (confirmed %v) owes %+v, want %+v", relaunch.ID, !confirmed.IsZero(), got, want)
		}
		working := supervise.Claim{Role: claim.RoleTester, Pending: relaunch}
		inPhase := positionOf(issueReadAt("LEGION-208", phase.Testing, 1))
		if serving := working.ServingRun(); serving != 0 {
			t.Fatalf("a tester holding %s (confirmed %v) serves run %d, want none: the case's own premise", relaunch.ID, !confirmed.IsZero(), serving)
		}
		if got := owedBy(working, inPhase, ""); got != (OwedResponse{}) {
			t.Errorf("a tester in its open phase holding %s (confirmed %v) and serving no run owes %+v, want nothing", relaunch.ID, !confirmed.IsZero(), got)
		}
	}
}

func TestClaimOwedIsThePhaseOnceTheCheckHasLeftTheLookItsTesterServed(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	closed := opened.Add(2 * time.Hour)
	testing := &supervise.Delivery{ID: "testing:3", Task: "Test the change.", Generation: 2, Entry: 3, ConfirmedAt: opened.Add(3 * time.Hour)}
	tester := supervise.Claim{Role: claim.RoleTester, Pending: testing, GivenEntry: 3,
		ServingCheckLook: supervise.CheckLook{Look: 2, OpenedAt: opened}}
	if served := tester.ServingCheck(); served.Look != 2 {
		t.Fatalf("the tester's confirmed testing task serves look %d, want the look it served before, 2, kept in place", served.Look)
	}
	h := newHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedEntryRun(t, h, "LEGION-208", claim.RoleTester, record.RunEntry{Entry: 3})
	entries := entryRunsOf(t, h, "LEGION-208")
	check := func(closedAt *time.Time) completionPosition {
		position := positionOf(issueReadAt("LEGION-208", phase.Testing, 2))
		position.entries = entries
		position.check = &record.ProductionCheck{Issue: "LEGION-208", OpenedAt: opened, ClosedAt: closedAt, Role: claim.RoleTester, Looks: 2, LookOpen: closedAt == nil}
		return position
	}
	phaseOwed, kind := owedOf(tester, check(&closed), "")
	if got := withoutWorkID(t, phaseOwed); got != (OwedResponse{Owes: true, Work: "the testing phase of LEGION-208"}) || kind != owedPhase {
		t.Errorf("a tester whose served look's check closed, holding a confirmed testing task in testing, owes %+v of kind %d, want the testing phase, of kind %d", got, kind, owedPhase)
	}
	lookOwed, kind := owedOf(tester, check(nil), "")
	if got := withoutWorkID(t, lookOwed); got != (OwedResponse{Owes: true, Work: "the production check of LEGION-208"}) || kind != owedLook {
		t.Errorf("a tester whose served look the check still holds open owes %+v of kind %d, want the production check, of kind %d", got, kind, owedLook)
	}
	if phaseOwed.WorkID == lookOwed.WorkID {
		t.Errorf("the testing phase and the production check the tester owes share the workId %q, want one of each", phaseOwed.WorkID)
	}
}

func TestClaimOwedRefusesACallerThatCannotProveItsClaim(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	tester.owes(t, "the testing phase of LEGION-208")

	for _, tc := range []struct {
		name string
		req  OwedRequest
	}{
		{name: "another claim's token", req: OwedRequest{ClaimToken: tester.token, SessionID: implementer.session, Secret: implementer.secret}},
		{name: "a wrong secret", req: OwedRequest{ClaimToken: tester.token, SessionID: tester.session, Secret: "not-the-secret"}},
		{name: "a wrong session", req: OwedRequest{ClaimToken: tester.token, SessionID: implementer.session, Secret: tester.secret}},
		{name: "a claim the daemon does not hold", req: OwedRequest{ClaimToken: "legion-legion-legion-999-tester", SessionID: tester.session, Secret: tester.secret}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantRefusal(t, askOwed(h, tc.req), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
		})
	}
	t.Run("a body naming no claim", func(t *testing.T) {
		wantRefusal(t, askOwed(h, OwedRequest{SessionID: tester.session, Secret: tester.secret}), http.StatusBadRequest, "claimToken is required")
	})
}

type unreadableIssues struct{ record.Store }

func (unreadableIssues) Issue(context.Context, pgx.Tx, string) (*record.Issue, error) {
	return nil, errors.New("the database refused the read")
}

// claim owes nothing.
func TestClaimOwedIsAFailureWhereTheDaemonCannotReadTheIssueRecord(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	serveOwedOver(h, h.store.Pool(), unreadableIssues{record.NewStore()})
	recorder := askOwed(h, OwedRequest{ClaimToken: tester.token, SessionID: tester.session, Secret: tester.secret})
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("owed on a daemon whose issue read fails = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
}

func TestClaimOwedResponseGolden(t *testing.T) {
	t.Parallel()
	position := positionOf(issueReadAt("LEGION-208", phase.Testing, 1))
	golden(t, "owed.json", owedBy(supervise.Claim{Role: claim.RoleTester, ServingGeneration: 1}, position, "legion-legion-legion-208-architect"))
}

func TestClaimOwedNamesTheArchitectThatOwnsTheClaim(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedTree(t, h, "LEGION-208", "LEGION-209")
	rootArchitect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	childArchitect := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
	planner := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RolePlanner)
	tester := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleTester)

	planning := "the planning phase of LEGION-209"
	first := planner.owed(t)
	if got, want := withoutWorkID(t, first), (OwedResponse{Owes: true, Work: planning, Architect: childArchitect.token}); got != want {
		t.Fatalf("the child's planner is told %+v, want %+v", got, want)
	}
	if got, want := tester.owed(t), (OwedResponse{Architect: childArchitect.token}); got != want {
		t.Fatalf("the child's tester is told %+v, want %+v", got, want)
	}
	if got := childArchitect.owed(t); got != (OwedResponse{}) {
		t.Fatalf("the child's architect is told %+v, want nothing at all", got)
	}

	machine, ok := h.supervisor.Machine(childArchitect.token)
	if !ok {
		t.Fatalf("no machine for %s", childArchitect.token)
	}
	if err := machine.Handle(h.ctx, supervise.RequestStop{Claim: childArchitect.token, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("stop %s: %v", childArchitect.token, err)
	}
	if stopped := h.stored(childArchitect.token); stopped.State != supervise.StateQueued || stopped.Session == "" {
		t.Fatalf("the stopped child architect is %s on session %q, want it queued with its session kept: the case's own premise",
			stopped.State, stopped.Session)
	}
	later := planner.owed(t)
	if got, want := withoutWorkID(t, later), (OwedResponse{Owes: true, Work: planning, Architect: rootArchitect.token}); got != want {
		t.Fatalf("the child's planner, its architect stopped and so queued with no start of it queued, is told %+v, want %+v", got, want)
	}
	if later.WorkID != first.WorkID {
		t.Fatalf("the child's planner, its architect stopped, is told the workId %q, want its planning's first %q: its work did not change", later.WorkID, first.WorkID)
	}
	start, err := record.NewOutboxRow("LEGION-209", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect,
		Generation: treeGeneration, Task: "plan the child"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var startRow int64
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
		startRow, err = record.NewStore().EnqueueID(ctx, tx, start)
		return err
	}); err != nil {
		t.Fatalf("queue a start of the stopped child architect: %v", err)
	}
	if got, want := withoutWorkID(t, planner.owed(t)), (OwedResponse{Owes: true, Work: planning, Architect: childArchitect.token}); got != want {
		t.Fatalf("the child's planner, its stopped architect's start queued, is told %+v, want %+v", got, want)
	}
	if _, err := h.store.Pool().Exec(h.ctx, `delete from outbox where id = $1`, startRow); err != nil {
		t.Fatalf("finish the queued start of the child architect: %v", err)
	}

	refused := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	h.runtime.ScriptResume(refused, refused, refused)
	if err := machine.Handle(h.ctx, supervise.RequestSpawn{Claim: childArchitect.token}); err == nil {
		t.Fatal("the starts the runtime refused answered no error")
	}
	if state := h.stored(childArchitect.token).State; state != supervise.StateFailed {
		t.Fatalf("the child architect whose every start was refused is %s, want failed: the case's own premise", state)
	}
	if got, want := withoutWorkID(t, planner.owed(t)), (OwedResponse{Owes: true, Work: planning, Architect: rootArchitect.token}); got != want {
		t.Fatalf("the child's planner, its architect failed, is told %+v, want %+v", got, want)
	}
	if got := rootArchitect.owed(t); got != (OwedResponse{}) {
		t.Fatalf("the root's architect is told %+v, want nothing at all", got)
	}

	stray := newLiveClaim(t, h, "LEGION-999", claim.RoleImplementer)
	if got := stray.owed(t); got != (OwedResponse{}) {
		t.Fatalf("a worker on an unrecorded issue is told %+v, want nothing at all", got)
	}
}

func TestClaimOwedIsThePhaseOfTheClaimThatWorksTheStepAlone(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _, _ := newEntryHarness(t)
	keyed, err := claim.NewToken(testProject, key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	runsStep(t, h, key, "a", []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 2, keyed, 2)
	seedIssueAt(t, h, key, phase.Testing)
	putTesterRow := func(stepTask string, place int) {
		t.Helper()
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			if stepTask == "" {
				runs, err := records.OpenRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				if run, found := recordtest.RunOfRole(runs, key, claim.RoleTester); found {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
			}
			if _, err := tx.Exec(ctx, `delete from phases where issue = $1 and role = $2`, key, string(claim.RoleTester)); err != nil {
				return err
			}
			return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester,
				StepTask: stepTask, StepPlace: place})
		}); err != nil {
			t.Fatalf("seed the tester's row of %s: %v", key, err)
		}
	}
	putTesterRow("a", 2)
	own := newLiveClaim(t, h, key, claim.RoleTester)
	worker := liveClaimOnRole(t, h, key, keyed, claim.RoleTester)

	worker.owes(t, "the testing phase of "+key)
	own.owesNothing(t)

	putTesterRow("", 0)
	worker.owes(t, "the testing phase of "+key)
	own.owes(t, "the testing phase of "+key)
}

func TestClaimOwedWhenTheStepRowNamesNoClaimIsThePhaseOfTheRolesOwn(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, key, phase.Implementing)
	run := seedEntryRun(t, h, key, claim.RoleImplementer, record.RunEntry{Entry: 2, Task: "Implement the change."})
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer,
			StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position()})
	}); err != nil {
		t.Fatalf("seed the implementer's row of %s: %v", key, err)
	}
	own := newLiveClaim(t, h, key, claim.RoleImplementer)
	numbered, err := claim.AgentToken(testProject, key, claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber))
	if err != nil {
		t.Fatal(err)
	}
	second := liveClaimOnRole(t, h, key, numbered, claim.RoleImplementer)

	own.owes(t, "the implementing phase of "+key)
	second.owesNothing(t)
}

func TestACompletionWorkerReadsOnlyItsGenerationsRun(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, generation := range []uint64{1, 2} {
		t.Run(fmt.Sprintf("generation %d", generation), func(t *testing.T) {
			h, _, _ := newEntryHarness(t)
			keyed, err := claim.NewToken(testProject, key, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			runsStep(t, h, key, "a", []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 2, keyed, 2)
			seedIssueAt(t, h, key, phase.Testing)
			want := keyed
			if generation == 2 {
				want, err = claim.NewToken(testProject, key, claim.RoleTester)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				issue, err := records.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				stored, err := records.Plan(ctx, tx, key, issue.Generation)
				if err != nil {
					return err
				}
				if generation == 2 {
					if err := records.CarryPlan(ctx, tx, key, issue.Generation, generation, true); err != nil {
						return err
					}
					issue.Generation = generation
					if err := records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Testing}); err != nil {
						return err
					}
					stored, err = records.Plan(ctx, tx, key, generation)
					if err != nil {
						return err
					}
				}
				entries, err := records.EntryRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				task := stored.Tasks[0]
				position := positionOf(issue)
				position.task, position.at, position.steps, position.merges, position.entries = task.Task, task.Place, stored.Steps[task.Task], true, entries
				if entry := position.roleEntry(claim.RoleTester); entry.Ref.Generation() != 1 || entry.Claim != keyed {
					t.Fatalf("the tester's entry at generation %d = %+v, want generation 1's run under %s", generation, entry, keyed)
				}
				got, err := position.stepWorker(testProject, claim.RoleTester)
				if err != nil {
					return err
				}
				if got != want {
					t.Fatalf("the checking step's worker = %s at generation %d, want %s", got, generation, want)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func liveClaimOnRole(t *testing.T, h *harness, issue string, token claim.Token, role claim.Role) liveClaim {
	t.Helper()
	m, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{Token: token, Project: testProject, Tree: issue, Issue: issue, Role: role,
		State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	if err := m.Handle(h.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn %s: %v", token, err)
	}
	session := "ses_" + string(token)
	registration := h.registered(h.bootToken(token), session)
	working(t, h, token, issue)
	return liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: issue, issue: issue}
}

type owedWire struct {
	Owes      bool            `json:"owes"`
	Work      string          `json:"work"`
	WorkID    json.RawMessage `json:"workId"`
	Architect claim.Token     `json:"architect"`
	Wait      *WaitView       `json:"wait"`
}

func (c liveClaim) owedOnTheWire(t *testing.T) owedWire {
	t.Helper()
	recorder := askOwed(c.h, OwedRequest{ClaimToken: c.token, SessionID: c.session, Secret: c.secret})
	if recorder.Code != http.StatusOK {
		t.Fatalf("owed for %s = %d, want 200; body %s", c.token, recorder.Code, recorder.Body)
	}
	var answer owedWire
	decodeInto(t, recorder, &answer)
	return answer
}

func (c liveClaim) owedWorkID(t *testing.T, work string) string {
	t.Helper()
	got := c.owedOnTheWire(t)
	if !got.Owes || got.Work != work {
		t.Fatalf("%s owes %t and names the work %q, want it to owe %q: the case's own premise", c.token, got.Owes, got.Work, work)
	}
	if len(got.WorkID) == 0 {
		t.Fatalf("%s owes %q and its answer carries no workId, want a nonempty workId that names this work", c.token, work)
	}
	var id string
	if err := json.Unmarshal(got.WorkID, &id); err != nil || id == "" {
		t.Fatalf("%s owes %q and its answer carries the workId %s, want a nonempty string", c.token, work, got.WorkID)
	}
	return id
}

func (c liveClaim) owesNoWorkID(t *testing.T) {
	t.Helper()
	got := c.owedOnTheWire(t)
	if got.Owes || got.Work != "" {
		t.Fatalf("%s owes %t and names the work %q, want nothing owed: the case's own premise", c.token, got.Owes, got.Work)
	}
	if len(got.WorkID) != 0 {
		t.Fatalf("%s owes nothing and its answer carries the workId %s, want no workId at all", c.token, got.WorkID)
	}
}

func TestClaimOwedNamesTheSameWorkByOneWorkIDAndItsReplacementByAnother(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	t.Run("a phase entry", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		seedIssueAt(t, h, key, phase.Reviewing)
		reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
		seedEntry(t, h, key, claim.RoleReviewer, 1)
		takeTask(t, h, reviewer.token, "outbox:entry-1", "review entry 1", 1, 1)
		work := "the reviewing phase of " + key

		first := reviewer.owedWorkID(t, work)
		if again := reviewer.owedWorkID(t, work); again != first {
			t.Fatalf("a second answer on entry 1 names the workId %q, want the first answer's %q", again, first)
		}
		turnOfItsOwn(t, reviewer)
		if later := reviewer.owedWorkID(t, work); later != first {
			t.Fatalf("an answer after a turn of the reviewer's own names the workId %q, want entry 1's %q", later, first)
		}
		h.supervisor.restart(t, reviewer.token)
		if restarted := reviewer.owedWorkID(t, work); restarted != first {
			t.Fatalf("an answer after the reviewer's claim restarted names the workId %q, want entry 1's %q", restarted, first)
		}

		seedEntryRun(t, h, key, claim.RoleReviewer, record.RunEntry{Entry: 2, Task: "work this phase entry"})
		if serving := reviewer.claimNow(t).ServingEntry(claim.RoleReviewer); serving != 1 {
			t.Fatalf("the reviewer serves entry %d, want 1: the case's own premise", serving)
		}
		reviewer.owesNoWorkID(t)

		takeTask(t, h, reviewer.token, "outbox:entry-2", "review entry 2", 2, 1)
		if replacement := reviewer.owedWorkID(t, work); replacement == first {
			t.Fatalf("entry 2 replaced entry 1 under the same work %q and its answer names entry 1's workId %q, want another", work, first)
		}

		recorded, err := h.store.Pool().Exec(t.Context(), `update phases set handoff_commit = 'reviewed'
			where issue = $1 and role = $2`, key, string(claim.RoleReviewer))
		if err != nil || recorded.RowsAffected() != 1 {
			t.Fatalf("record the reviewer's completion: %s (%v)", recorded, err)
		}
		reviewer.owesNoWorkID(t)
	})

	t.Run("a production check look", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		seedIssueAt(t, h, key, phase.Done)
		seedCheck(t, h, key, claim.RoleTester, false, false)
		tester := newCheckLookClaim(t, h, key, claim.RoleTester, 2)
		work := "the production check of " + key

		first := tester.owedWorkID(t, work)
		if again := tester.owedWorkID(t, work); again != first {
			t.Fatalf("a second answer on look 2 names the workId %q, want the first answer's %q", again, first)
		}

		check := recordedCheck(t, h, key)
		check.Looks, check.LookID, check.LookIDLook = 3, "SEEDEDLOOKIDOFLOOKTHREEABC", 3
		if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutProductionCheck(ctx, tx, check)
		}); err != nil {
			t.Fatalf("open look 3 of the production check of %s: %v", key, err)
		}
		tester.owesNoWorkID(t)

		tester.worksLook(t, 3, checkOpenedAt)
		if replacement := tester.owedWorkID(t, work); replacement == first {
			t.Fatalf("look 3 replaced look 2 under the same work %q and its answer names look 2's workId %q, want another", work, first)
		}
	})

	t.Run("a retro run", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newEntryHarness(t)
		implementer, run := newRetroAfterCloseClaim(t, h)
		work := "the retro after the close of " + key

		first := implementer.owedWorkID(t, work)
		if again := implementer.owedWorkID(t, work); again != first {
			t.Fatalf("a second answer on retro run %d names the workId %q, want the first answer's %q", run, again, first)
		}

		if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := record.NewStore().EndRetroAfterClose(ctx, tx, key, run, retroStepStartedAt.Add(workflow.RetroAfterCloseBound),
				record.RetroOutcomeStopped, record.RetroEndBound)
			return err
		}); err != nil {
			t.Fatalf("end the retro after the close of %s at its bound: %v", key, err)
		}
		implementer.owesNoWorkID(t)
	})
}

func TestClaimOwedKeepsARetrosWorkIDAcrossTheCloseAndGivesTheNextRunsRetroAnother(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	agent := claim.Token("legion-legion-legion-208-implementer")
	opened := time.Date(2026, 11, 25, 8, 1, 0, 0, time.UTC)
	owedAt := func(p phase.Phase, run uint64, entry int64) OwedResponse {
		t.Helper()
		position := positionOf(issueReadAt(key, p, run))
		position.retro = &record.RunRetro{Issue: key, Generation: run, OpenedAt: &opened, Agent: agent, Entry: entry}
		got, kind := owedOf(supervise.Claim{Token: agent, Role: claim.RoleImplementer, ServingRetroRun: supervise.RetroRun(run)}, position, "")
		if kind != owedRetro || !got.Owes || got.WorkID == "" {
			t.Fatalf("the agent of run %d's open retro in %s owes %+v of kind %d, want the retro, of kind %d, under a workId: the case's own premise",
				run, p, got, kind, owedRetro)
		}
		return got
	}
	beside, closed := owedAt(phase.Merging, 1, 3), owedAt(phase.Done, 1, 3)
	if beside.Work != "the retro beside the merge of "+key || closed.Work != "the retro after the close of "+key {
		t.Fatalf("run 1's retro is %q before the close and %q after it, want beside the merge, then after the close: the case's own premise",
			beside.Work, closed.Work)
	}
	if closed.WorkID != beside.WorkID {
		t.Errorf("run 1's retro after the close carries the workId %q, want the one it carried beside the merge, %q", closed.WorkID, beside.WorkID)
	}
	next := owedAt(phase.Done, 2, 3)
	if next.Work != closed.Work {
		t.Fatalf("run 2's retro is %q, want %q, run 1's label: the case's own premise", next.Work, closed.Work)
	}
	if next.WorkID == closed.WorkID {
		t.Errorf("run 2's retro after the close carries run 1's workId %q under the same work %q, want another", next.WorkID, closed.Work)
	}
}

func TestClaimOwedKeepsTheWorkIDOfARetrosTurnKeptAtClose(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const entry = 3
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, key, phase.Retro)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	run := issueGeneration(t, h, key)
	seedEntry(t, h, key, claim.RoleImplementer, entry)
	implementer.worksTask(t, supervise.RequestDeliver{
		ID: "outbox:in-phase-retro", Task: retroTaskOf(key), Phase: phase.Retro, Generation: run, Entry: entry,
	})
	before := implementer.owedWorkID(t, "the retro phase of "+key)

	seedIssueAt(t, h, key, phase.Done)
	if kept := seedRetroAfterClose(t, h, key, implementer.token, entry); kept != run {
		t.Fatalf("the close kept the retro of run %d, want run %d", kept, run)
	}
	if after := implementer.owedWorkID(t, "the retro after the close of "+key); after != before {
		t.Fatalf("the close kept the same retro turn under a new work ID %q, want %q", after, before)
	}
}
