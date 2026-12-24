package workflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type admissionStub struct{}

func (admissionStub) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func TestGateRegistrationWithDesignGateOffStartsPlanningAndSeedsApprovalRead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	store := record.NewStore()
	ctx := context.Background()
	seedIssue(t, pool, record.Issue{
		Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "Workflow table", Phase: phase.Admitted,
		Generation: 1, Status: "in_progress", Rank: "U",
	})
	seedTreeLifecycle(t, pool, "LEGION-208")

	engine := New(store, Config{
		Project: "LEGION",
		Steps:   config.DesignGateOff.Steps(),
		Linger:  time.Hour,
		Clock:   func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) },
	}, nil, testCore)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "gate-registration", intake.GateRegistered{
		Issue: "LEGION-208", ArtifactID: "artifact-208", Version: 4,
	}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact: %v", err)
	}
	startUnblockedChildren(t, pool, engine)

	var gotPhase string
	if err := pool.QueryRow(ctx, "select phase from issues where key = $1", "LEGION-208").Scan(&gotPhase); err != nil {
		t.Fatalf("read issue phase: %v", err)
	}
	if gotPhase != string(phase.Planning) {
		t.Fatalf("issue phase = %q, want %q", gotPhase, phase.Planning)
	}

	var latest int
	var approved *int
	if err := pool.QueryRow(ctx, "select latest_version, approved_version from design_gates where issue = $1", "LEGION-208").Scan(&latest, &approved); err != nil {
		t.Fatalf("read gate: %v", err)
	}
	if latest != 4 || approved == nil || *approved != 4 {
		t.Fatalf("gate = latest %d approved %v, want version 4 open", latest, approved)
	}

	assertOutboxKinds(t, pool, []string{"design_gates_publish", "gate_seed", "notice", "plan_record", "notice", "supervise"})
}

func TestRegisteredOpenGateRecordsChildAndStartsPlanningAtItsSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 4, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})

	engine := testEngine(config.DesignGateRootIssues, nil)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "dispatch", "child-todo", intake.DispatchIssue{
		Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 1, Type: "issue.updated", Status: "todo", Title: "child", Parent: "LEGION-208", Rank: "V",
	}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact: %v", err)
	}
	startUnblockedChildren(t, pool, engine)

	var tree, gotPhase string
	if err := pool.QueryRow(ctx, "select tree, phase from issues where key = $1", "LEGION-209").Scan(&tree, &gotPhase); err != nil {
		t.Fatalf("read child: %v", err)
	}
	if tree != "LEGION-208" || gotPhase != string(phase.Planning) {
		t.Fatalf("child tree/phase = %q/%q, want LEGION-208/planning", tree, gotPhase)
	}
	assertOutboxKinds(t, pool, []string{"supervise", "dispatch_status", "plan_record", "notice", "supervise"})
	assertPlannerStart(t, pool, "LEGION-209", 4)
}

func TestAReopenedPullRequestTakesItsNewHeadAndKeepsItsReview(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{
		Issue: "LEGION-208", Repo: "acme/widgets", Number: 7, Branch: "legion/LEGION-208", HeadSHA: "old",
		HeadUpdatedAt: time.Date(2026, 9, 24, 0, 0, 0, 0, time.UTC), Failing: []string{},
		ReviewSeen: record.ReviewOrder{ID: 91, SubmittedAt: time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)},
		State:      record.PullRequestOpen,
	})
	engine := testEngine(config.DesignGateRootIssues, nil)

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "reopened", intake.PullRequestOpened{
		Repo: "acme/widgets", Number: 7, Branch: "legion/LEGION-208", HeadSHA: "new",
		UpdatedAt: time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC), Reopened: true,
	}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact reopened: %v", err)
	}

	var head string
	var review int64
	if err := pool.QueryRow(ctx, "select head_sha, review_seen from pull_requests where issue = $1", "LEGION-208").Scan(&head, &review); err != nil {
		t.Fatalf("read the reopened pull request: %v", err)
	}
	if head != "new" {
		t.Fatalf("reopened pull request head = %q, want the head the reopen named", head)
	}
	if review != 91 {
		t.Fatalf("reopened pull request review seen = %d, want the 91 it carried", review)
	}
}

func TestDecisionsDocumentLeavesDesignGateOpen(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4})
	engine := testEngine(config.DesignGateRootIssues, nil)

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "dispatch", "approval-4", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 4, Actor: askPerson}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact approval 4: %v", err)
	}
	approved := recordedGate(t, pool)
	if approved == nil || approved.ApprovedVersion == nil || *approved.ApprovedVersion != 4 {
		t.Fatalf("gate after the approval = %#v, want the spec approved at version 4", approved)
	}

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "dispatch", "decisions-version-5", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "decisions-208", Kind: intake.DispatchArtifactVersion, Version: 5}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the decisions document's version: %v", err)
	}

	gate := recordedGate(t, pool)
	if gate == nil || gate.ApprovedVersion == nil || *gate.ApprovedVersion != 4 || gate.LatestVersion != 4 {
		t.Fatalf("gate after the decisions document's version = %#v, want it open at the spec's approved version 4", gate)
	}
	if gate.ArtifactID != "artifact-208" {
		t.Fatalf("gate document = %q, want the spec's", gate.ArtifactID)
	}
}

func TestImplementationReachesTestingWhenHandoffAndPullRequestArriveInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, handoffFirst := range []bool{true, false} {
		name := "pull-request-first"
		if handoffFirst {
			name = "handoff-first"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			implementer := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer})
			engine := testEngine(config.DesignGateRootIssues, nil)
			handoff := func() {
				if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "handoff", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, Commit: "head", HandoffRecord: "implement-1", HandoffVersion: 1, Verdict: "pass"}, completion(pool, engine, "handoff"), engine, admissionStub{}); err != nil {
					t.Fatalf("ApplyFact handoff: %v", err)
				}
			}
			pullRequest := func() {
				if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "opened", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"}, engine, admissionStub{}); err != nil {
					t.Fatalf("ApplyFact pull request: %v", err)
				}
			}
			if handoffFirst {
				handoff()
				pullRequest()
			} else {
				pullRequest()
				handoff()
			}
			var gotPhase string
			if err := pool.QueryRow(ctx, "select phase from issues where key = $1", "LEGION-208").Scan(&gotPhase); err != nil {
				t.Fatalf("read issue: %v", err)
			}
			if gotPhase != string(phase.Testing) {
				t.Fatalf("issue phase = %q, want testing", gotPhase)
			}
			assertOutboxKinds(t, pool, []string{"dispatch_status", "supervise", "notice"})
		})
	}
}

func TestCapturedArtifactVersionAndApprovalFlowThroughConsume(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedIssue(t, pool, record.Issue{Key: "CAPTURE-4", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "CAPTURE-4", Project: "CAPTURE", Title: "captured gate", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	engine := New(record.NewStore(), Config{Project: "CAPTURE", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Repositories: testRepositories, Clock: func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) }}, nil, testCore)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "register-captured-gate", intake.GateRegistered{Issue: "CAPTURE-4", ArtifactID: "0544d460-0931-4374-b20b-790408519edd", Version: 1}, engine, admissionStub{}); err != nil {
		t.Fatalf("register gate: %v", err)
	}
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "dispatch", "approve-v1", intake.DispatchArtifact{Key: "CAPTURE-4", ArtifactID: "0544d460-0931-4374-b20b-790408519edd", Kind: intake.DispatchArtifactApproved, Version: 1, Actor: askPerson}, engine, admissionStub{}); err != nil {
		t.Fatalf("approve v1: %v", err)
	}

	js := testJetStream(t)
	stop := startConsume(t, js, pool, engine, nil)
	defer stop()
	publishCaptured(t, js, "notifications.dispatch.issue.CAPTURE-4.artifact.version", "../intake/testdata/dispatch/artifact-version.json")
	testwait.Eventually(t, "captured version closes gate", func() bool {
		gate := gateState(t, pool, "CAPTURE-4")
		return gate.LatestVersion == 2 && gate.ApprovedVersion != nil && *gate.ApprovedVersion == 1
	})
	publishCaptured(t, js, "notifications.dispatch.issue.CAPTURE-4.artifact.approved", "../intake/testdata/dispatch/artifact-approved.json")
	testwait.Eventually(t, "captured approval opens gate", func() bool {
		gate := gateState(t, pool, "CAPTURE-4")
		return gate.LatestVersion == 2 && gate.ApprovedVersion != nil && *gate.ApprovedVersion == 2
	})
}

func TestCapturedApprovedReviewFlowsThroughConsumeToAccepting(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "captured review", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}, phase.Reviewing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head-captured", CheckedHead: "head-captured", Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim", HandoffCommit: "head-captured"})
	var mu sync.Mutex
	var asked []string
	writers := func(_ context.Context, review intake.PullRequestReview) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, review.Repo+" "+review.Author)
		return review.Repo == "sjawhar/legion" && review.Author == "reviewer", nil
	}
	js := testJetStream(t)
	stop := startConsume(t, js, pool, testEngine(config.DesignGateRootIssues, nil), writers)
	defer stop()
	publishCaptured(t, js, "notifications.github.sjawhar.legion.pr.42.review", "../intake/testdata/github/review.json")
	testwait.Eventually(t, "captured approval reaches accepting", func() bool {
		var gotPhase, status string
		if err := pool.QueryRow(ctx, "select phase, status from issues where key = $1", "LEGION-208").Scan(&gotPhase, &status); err != nil {
			return false
		}
		return gotPhase == string(phase.Accepting) && status == "needs_review"
	})
	assertOutboxKinds(t, pool, []string{"notice", "notice"})
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"sjawhar/legion reviewer"}; !slices.Equal(asked, want) {
		t.Fatalf("the consumer asked GitHub about %v, want %v", asked, want)
	}
}

// phaseFinishedPayload is the payload of key's one phase-finished notice, as raw JSON keys and as
// the architect decodes it.
func phaseFinishedPayload(t *testing.T, pool *pgxpool.Pool, key string) (map[string]any, record.Notice) {
	t.Helper()
	var payloads [][]byte
	rows, err := pool.Query(t.Context(), "select payload from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'phase-finished'", key)
	if err != nil {
		t.Fatalf("read the phase-finished notices: %v", err)
	}
	if payloads, err = pgx.CollectRows(rows, pgx.RowTo[[]byte]); err != nil || len(payloads) != 1 {
		t.Fatalf("read %d phase-finished notices of %s (%v), want one", len(payloads), key, err)
	}
	var keys map[string]any
	if err := json.Unmarshal(payloads[0], &keys); err != nil {
		t.Fatalf("decode notice %s: %v", payloads[0], err)
	}
	sent, err := record.DecodeNotice(payloads[0])
	if err != nil {
		t.Fatalf("decode notice %s as the architect receives it: %v", payloads[0], err)
	}
	return keys, sent
}

// The architect learns what a phase produced from its phase-finished notice: the worker's own
// summary, and, for the tester's move back by the check states, the tested head and each check
// that does not pass there, as fields of the notice. The record keeps no tester's verdict, so no
// tester's notice carries one, whether its verdict or the states decided the step, and no notice
// carries the verdict of a role the issue's plan defines with the type testing (checker) either.
// The control is such a role of another type (critic), whose notice of its step carries that
// step's pass beside its summary, under the key verdict as the release before queues it.
func TestAPhaseFinishedNoticeCarriesTheWorkersSummaryAndNoTestersVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		report  func(r *statesRig)
		summary string
		head    string
		failing []record.FailingCheck
	}{
		{name: "the tester's pass by its verdict", report: func(r *statesRig) {
			r.apply("api", "tester-passed", intake.HandoffComplete{Issue: "LEGION-208", Role: claim.RoleTester, Claim: r.tester, Generation: 1,
				Summary: "twelve scenarios pass against the head", Verdict: "pass", HandoffRecord: "test-handoff", HandoffVersion: 1})
		}, summary: "twelve scenarios pass against the head"},
		{name: "the tester's pass by the check states", report: func(r *statesRig) {
			r.states(headOne, 1, passOf("k1", "tester"))
			r.complete(headOne, 1)
		}, summary: "Every check passes."},
		{name: "the tester's move back by the check states", report: func(r *statesRig) {
			r.states(headOne, 1, stateOf("k1", "no", "fail"))
			r.complete(headOne, 1)
		}, summary: "Every check passes.", head: headOne, failing: []record.FailingCheck{{Check: "k1", State: "no", Reason: "fail"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			tc.report(r)
			keys, sent := phaseFinishedPayload(t, r.pool, "LEGION-208")
			if _, ok := keys["verdict"]; ok {
				t.Fatalf("the tester's phase-finished notice %v carries a verdict, want none", keys)
			}
			if sent.Role != claim.RoleTester || sent.Phase != phase.Testing || sent.Summary != tc.summary || sent.Verdict != "" ||
				sent.Head != tc.head || !slices.Equal(sent.Failing, tc.failing) {
				t.Fatalf("phase-finished notice = %+v, want the tester's summary %q, no verdict, the head %q and failing %+v", sent, tc.summary, tc.head, tc.failing)
			}
		})
	}
	for _, tc := range []struct {
		role, typ string
		verdict   any
	}{
		{role: "checker", typ: "testing"},
		{role: "critic", typ: "review", verdict: "pass"},
	} {
		t.Run("a plan role's step of the type "+tc.typ, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Step)
			seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{tc.role: tc.typ}, "implementer", tc.role)
			stepVerdict(t, pool, engine, root.Key, claim.Role(tc.role), "pass", "All clear.")
			keys, sent := phaseFinishedPayload(t, pool, root.Key)
			if keys["verdict"] != tc.verdict || keys["step_verdict"] != nil || sent.Role != claim.Role(tc.role) || sent.Phase != phase.Step ||
				sent.Summary != "All clear." {
				t.Fatalf("the %s's phase-finished notice = %v, want its summary and the verdict %v under the key verdict", tc.role, keys, tc.verdict)
			}
		})
	}
}

func TestTheCloseLingersOnceAndExpiryStopsTreeAndRemovesEveryWorkspace(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	now := time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 7, Status: "retro", Rank: "U"}, phase.Merging)
	parent := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Merging, Generation: 3, Status: "retro", Rank: "V", LastDispatchSeq: 1}, phase.Merging)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleMerger, Claim: "merger", HandoffCommit: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleImplementer, Claim: "child-implementer"})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head", Failing: []string{}})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209", HeadSHA: "head-43", Failing: []string{}})
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Repositories: testRepositories, Clock: func() time.Time { return now }}, nil, testCore)
	read := func(issue string, generation uint64) {
		t.Helper()
		if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "outbox", "read:"+issue, intake.CloseChecksRead{Issue: issue, Generation: generation, ReadAt: now.Add(time.Second),
			Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: issue}}}, engine, admissionStub{}); err != nil {
			t.Fatalf("ApplyFact the read of %s's checks: %v", issue, err)
		}
	}

	merged := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge"}
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "merged", merged, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact merged: %v", err)
	}
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "merged-echo", merged, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact merged echo: %v", err)
	}
	assertPhase(t, pool, phase.Verifying)
	assertOutboxCount(t, pool, "linger_close", 0)
	assertOutboxCount(t, pool, "dispatch_status", 1)

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "child-merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the child's merge: %v", err)
	}
	read("LEGION-209", 3)
	assertPhase(t, pool, phase.Verifying)
	read("LEGION-208", 7)
	assertPhase(t, pool, phase.Done)
	var lingerUntil time.Time
	if err := pool.QueryRow(ctx, "select linger_until from issues where key = $1", "LEGION-208").Scan(&lingerUntil); err != nil {
		t.Fatalf("read linger deadline: %v", err)
	}
	if !lingerUntil.Equal(now.Add(time.Hour)) {
		t.Fatalf("LingerUntil = %s, want %s", lingerUntil, now.Add(time.Hour))
	}
	everyClaim := map[string]int{}
	for _, issue := range []string{"LEGION-208", "LEGION-209"} {
		for _, role := range claim.Roles {
			everyClaim[issue+"/"+string(role)]++
		}
	}
	suspended := superviseRequests(t, pool, "suspend")
	if !sameCounts(suspended, everyClaim) {
		t.Fatalf("linger suspended %v, want each tree claim once: %v", suspended, everyClaim)
	}
	assertOutboxCount(t, pool, "linger_close", 1)
	assertOutboxCount(t, pool, "dispatch_status", 4)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "timer", "linger-current", intake.LingerExpired{Issue: "LEGION-208", Generation: 7}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact current linger expiry: %v", err)
	}
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "timer", "linger-stale", intake.LingerExpired{Issue: "LEGION-208", Generation: 6}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact stale linger expiry: %v", err)
	}
	if stopped := superviseRequests(t, pool, "tree_close"); !sameCounts(stopped, everyClaim) {
		t.Fatalf("linger expiry stopped %v, want each tree claim once: %v", stopped, everyClaim)
	}
	assertOutboxCount(t, pool, "workspace_remove", 2)
	var handedOver int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'dispatch_status' and payload->>'kind' = 'hand-over'`).Scan(&handedOver); err != nil || handedOver != 0 {
		t.Fatalf("hand-over writes = %d, %v; want none: the close waited until no child was running", handedOver, err)
	}
	assertOutboxCount(t, pool, "dispatch_status", 4)
	var other int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where (kind = 'workspace_remove' or (kind = 'supervise' and payload->>'op' = 'tree_close'))
		and payload->>'linger' is distinct from '7'`).Scan(&other); err != nil || other != 0 {
		t.Fatalf("expiry rows naming another linger than the root's generation 7 = %d, %v; want none", other, err)
	}
}

func superviseRequests(t *testing.T, pool *pgxpool.Pool, op string) map[string]int {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select issue, payload->>'role' from outbox
		where kind = 'supervise' and payload->>'op' = $1`, op)
	if err != nil {
		t.Fatalf("read %s requests: %v", op, err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var issue, role string
		if err := rows.Scan(&issue, &role); err != nil {
			t.Fatalf("scan %s request: %v", op, err)
		}
		counts[issue+"/"+role]++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s requests: %v", op, err)
	}
	return counts
}

func sameCounts(got, want map[string]int) bool {
	for key, n := range got {
		if n != want[key] {
			return false
		}
	}
	for key, n := range want {
		if n != got[key] {
			return false
		}
	}
	return true
}

func assertOutboxCount(t *testing.T, pool *pgxpool.Pool, kind string, want int) {
	t.Helper()
	var got int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = $1`, kind).Scan(&got); err != nil {
		t.Fatalf("count %s rows: %v", kind, err)
	}
	if got != want {
		t.Fatalf("%s rows = %d, want %d", kind, got, want)
	}
}

func TestRemainingForwardRowsApplyThroughIntake(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		current    phase.Phase
		role       claim.Role
		setup      func(t *testing.T, pool *pgxpool.Pool)
		fact       func(t *testing.T, pool *pgxpool.Pool) intake.Fact
		wantPhase  phase.Phase
		wantStatus string
		wantOutbox []string
	}{
		{
			name: "planner completion", current: phase.Planning, role: claim.RolePlanner,
			fact: func(t *testing.T, _ *pgxpool.Pool) intake.Fact {
				return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RolePlanner, Claim: wakeTokenOf(t, "LEGION-208", claim.RolePlanner), HandoffRecord: "plan", HandoffVersion: 1}
			},
			wantPhase: phase.Implementing, wantStatus: "in_progress", wantOutbox: []string{"supervise", "notice"},
		},
		{
			name: "tester pass", current: phase.Testing, role: claim.RoleTester,
			fact: func(t *testing.T, _ *pgxpool.Pool) intake.Fact {
				return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester), Verdict: "pass", HandoffRecord: "test", HandoffVersion: 1}
			},
			wantPhase: phase.Reviewing, wantStatus: "needs_review", wantOutbox: []string{"dispatch_status", "supervise", "notice"},
		},
		{
			name: "tester fail", current: phase.Testing, role: claim.RoleTester,
			fact: func(t *testing.T, _ *pgxpool.Pool) intake.Fact {
				return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester), Verdict: "fail", HandoffRecord: "test", HandoffVersion: 1}
			},
			wantPhase: phase.Implementing, wantStatus: "in_progress", wantOutbox: []string{"dispatch_status", "supervise", "notice"},
		},
		{
			name: "approved review", current: phase.Reviewing, role: claim.RoleReviewer,
			setup: func(t *testing.T, pool *pgxpool.Pool) {
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "claim", HandoffRecord: "review-1", HandoffVersion: 1})
				seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}})
			},
			fact: func(*testing.T, *pgxpool.Pool) intake.Fact {
				return intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)}
			},
			wantPhase: phase.Accepting, wantStatus: "needs_review", wantOutbox: []string{"notice", "notice"},
		},
		{
			name: "retro completion", current: phase.Retro, role: claim.RoleImplementer,
			fact: func(t *testing.T, _ *pgxpool.Pool) intake.Fact {
				return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), Commit: "retro"}
			},
			wantPhase: phase.Merging, wantStatus: "retro", wantOutbox: []string{"supervise", "notice"},
		},
		{
			name: "sign-off", current: phase.Accepting,
			fact: func(t *testing.T, pool *pgxpool.Pool) intake.Fact {
				return rootsSignOff(t, pool, testEngine(config.DesignGateRootIssues, nil), "LEGION-208")
			},
			wantPhase: phase.Retro, wantStatus: "retro", wantOutbox: []string{"dispatch_status", "supervise"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "row", Phase: tc.current, Generation: 1, Status: PhaseStatus(tc.current), Rank: "U"}, tc.current)
			if tc.role != "" {
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: tc.role, Claim: "claim"})
			}
			if tc.setup != nil {
				tc.setup(t, pool)
			}
			engine := testEngine(config.DesignGateRootIssues, nil)
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "fact", tc.name, tc.fact(t, pool), completion(pool, engine, tc.name), engine, admissionStub{}); err != nil {
				t.Fatalf("ApplyFact: %v", err)
			}
			var gotPhase, gotStatus string
			if err := pool.QueryRow(t.Context(), "select phase, status from issues where key = $1", "LEGION-208").Scan(&gotPhase, &gotStatus); err != nil {
				t.Fatalf("read row: %v", err)
			}
			if gotPhase != string(tc.wantPhase) || gotStatus != tc.wantStatus {
				t.Fatalf("phase/status = %q/%q, want %q/%q", gotPhase, gotStatus, tc.wantPhase, tc.wantStatus)
			}
			assertOutboxKinds(t, pool, tc.wantOutbox)
			if suspended := superviseRequests(t, pool, "suspend"); len(suspended) != 0 {
				t.Fatalf("the %s suspended %v, want no worker stopped by a phase change", tc.name, suspended)
			}
			assertStartTasksNamePhase(t, pool, tc.wantPhase)
		})
	}
}

func assertStartTasksNamePhase(t *testing.T, pool *pgxpool.Pool, want phase.Phase) {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload->>'task' from outbox where kind = 'supervise' and payload->>'op' = 'start' and coalesce(payload->>'task', '') <> ''")
	if err != nil {
		t.Fatalf("read start requests: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var task string
		if err := rows.Scan(&task); err != nil {
			t.Fatalf("scan start task: %v", err)
		}
		if !strings.Contains(task, "Phase: "+string(want)+".") {
			t.Fatalf("start task %q does not name phase %s", task, want)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate start requests: %v", err)
	}
}

func TestEveryBackwardEdgeAppliesThroughIntake(t *testing.T) {
	t.Parallel()
	for _, from := range []phase.Phase{phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging} {
		for _, to := range requiredBackwardTargets(phase.Order, from) {
			t.Run(string(from)+"-to-"+string(to), func(t *testing.T) {
				pool := migratedPool(t)
				role := recordtest.LineRole(from)
				seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "backward", Phase: from, Generation: 1, Status: "in_progress", Rank: "U"}, from)
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: "claim"})
				engine := testEngine(config.DesignGateRootIssues, nil)
				move := intake.BackwardMove{Issue: "LEGION-208", Requester: role, To: to, Reason: "correct"}
				if role == claim.RoleArchitect {
					move = rootsMoveBack(t, pool, engine, "LEGION-208", to, "correct")
				}
				if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", string(from)+"-"+string(to), move, engine, admissionStub{}); err != nil {
					t.Fatalf("ApplyFact backward: %v", err)
				}
				if got, pass := issuePhase(t, pool), implementerPass(t, pool); got != to || pass != 1 {
					t.Fatalf("phase = %q, pass %d; want %q and one pass", got, pass, to)
				}
				if suspended := superviseRequests(t, pool, "suspend"); len(suspended) != 0 {
					t.Fatalf("the move back from %s to %s suspended %v, want the requesting %s left running", from, to, suspended, role)
				}
				started := superviseRequests(t, pool, "start")
				if recordtest.LineRole(to) == claim.RoleArchitect {
					if len(started) != 0 {
						t.Fatalf("the move back to %s started %v, want nobody started for the architect's phase", to, started)
					}
					return
				}
				if started["LEGION-208/"+string(recordtest.LineRole(to))] != 1 {
					t.Fatalf("the move back to %s started %v, want its %s started once", to, started, recordtest.LineRole(to))
				}
			})
		}
	}
}

func TestAMoveBackIntoPlanningWritesInProgress(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "backward", Phase: phase.Reviewing, Generation: 1, Status: PhaseStatus(phase.Reviewing), Rank: "U"}, phase.Reviewing)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim"})
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "reviewing-planning", intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleReviewer, To: phase.Planning, Reason: "the plan is wrong"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact backward: %v", err)
	}
	var gotPhase, gotStatus string
	if err := pool.QueryRow(t.Context(), "select phase, status from issues where key = $1", "LEGION-208").Scan(&gotPhase, &gotStatus); err != nil {
		t.Fatalf("read the row: %v", err)
	}
	if gotPhase != string(phase.Planning) || gotStatus != "in_progress" {
		t.Fatalf("phase/status = %q/%q, want planning/in_progress", gotPhase, gotStatus)
	}
	var status, observed string
	if err := pool.QueryRow(t.Context(), "select payload->>'status', payload->>'observedStatus' from outbox where kind = $1", string(record.OutboxKindDispatchStatus)).Scan(&status, &observed); err != nil {
		t.Fatalf("read the status write the move queued: %v", err)
	}
	if status != "in_progress" || observed != "needs_review" {
		t.Fatalf("the queued write sets %q over %q, want in_progress over needs_review", status, observed)
	}
}

func TestABackwardMoveNoRowServesIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		from      phase.Phase
		requester claim.Role
		to        phase.Phase
	}{
		{"accepting by the implementer", phase.Accepting, claim.RoleImplementer, phase.Implementing},
		{"implementing to implementing", phase.Implementing, claim.RoleImplementer, phase.Implementing},
		{"testing to a later phase", phase.Testing, claim.RoleTester, phase.Reviewing},
		{"by a role that does not run the phase", phase.Testing, claim.RoleReviewer, phase.Implementing},
		{"to no phase", phase.Testing, claim.RoleTester, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "backward", Phase: tc.from, Generation: 1, Status: PhaseStatus(tc.from), Rank: "U"}, tc.from)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
			result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "backward", intake.BackwardMove{Issue: "LEGION-208", Requester: tc.requester, To: tc.to, Reason: "probe"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{})
			if err != nil || refusalCode(result) != "BACKWARD_REFUSED" {
				t.Fatalf("the move = %+v, %v; want BACKWARD_REFUSED", result.Refusal, err)
			}
			if got, pass := issuePhase(t, pool), implementerPass(t, pool); got != tc.from || pass != 0 {
				t.Fatalf("phase = %q, pass %d; want %q and no pass", got, pass, tc.from)
			}
			assertOutboxKinds(t, pool, []string{})
		})
	}
}

func seedIssue(t *testing.T, pool *pgxpool.Pool, issue record.Issue) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin seed transaction: %v", err)
	}
	defer tx.Rollback(t.Context())
	if err := recordtest.WriteIssue(t.Context(), tx, record.NewStore(), issue); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit seed issue: %v", err)
	}
}

func seedGate(t *testing.T, pool *pgxpool.Pool, gate record.DesignGate) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutGate(t.Context(), tx, gate) })
}

func seedSlot(t *testing.T, pool *pgxpool.Pool, slot record.Slot) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutSlot(t.Context(), tx, slot) })
	seedTreeLifecycle(t, pool, slot.Issue)
}

func seedPhase(t *testing.T, pool *pgxpool.Pool, row record.PhaseRow) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutPhase(t.Context(), tx, row) })
}

func seedPR(t *testing.T, pool *pgxpool.Pool, pr record.PullRequest) {
	t.Helper()
	if pr.MergeState == record.MergeStateUnread {
		pr.MergeState = record.MergeStateClean
	}
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutPullRequest(t.Context(), tx, pr) })
}

func seedRecord(t *testing.T, pool *pgxpool.Pool, put func(pgx.Tx) error) {
	t.Helper()
	tx, err := testpg.ForProject(pool).BeginTx(pg.InClass(t.Context(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin seed transaction: %v", err)
	}
	defer tx.Rollback(t.Context())
	if err := put(tx); err != nil {
		t.Fatalf("seed record: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit seed record: %v", err)
	}
}

const testReviewApp = "legion-reviewer[bot]"

func testEngine(policy config.DesignGate, log *slog.Logger) *Engine {
	return New(record.NewStore(), Config{
		Project: "LEGION", Steps: policy.Steps(), Linger: time.Hour, ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) },
	}, log, testCore)
}

func assertOutboxKinds(t *testing.T, pool *pgxpool.Pool, want []string) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select kind from outbox where kind <> all($1) order by id`,
		[]string{string(record.OutboxKindStepRecord), string(record.OutboxKindCorePoint)})
	if err != nil {
		t.Fatalf("read outbox: %v", err)
	}
	defer rows.Close()
	got := []string{}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatalf("scan outbox kind: %v", err)
		}
		got = append(got, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate outbox kinds: %v", err)
	}
	if !sameStrings(got, want) {
		t.Fatalf("outbox kinds = %v, want %v", got, want)
	}
}

func gateState(t *testing.T, pool *pgxpool.Pool, issue string) record.DesignGate {
	t.Helper()
	var gate *record.DesignGate
	seedRecord(t, pool, func(tx pgx.Tx) error {
		gates, err := record.NewStore().GatesOf(t.Context(), tx, issue)
		gate = record.SpecGate(gates)
		return err
	})
	if gate == nil {
		t.Fatalf("gate %s is missing", issue)
	}
	return *gate
}

func testJetStream(t *testing.T) jetstream.JetStream {
	t.Helper()
	js := testnats.JetStream(t)
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	return js
}

func startConsume(t *testing.T, js jetstream.JetStream, pool *pgxpool.Pool, engine *Engine, permission func(context.Context, intake.PullRequestReview) (bool, error)) func() {
	t.Helper()
	consumers, err := intake.OpenConsumers(t.Context(), js, testpg.ForProject(pool), intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}, AckWait: time.Second, NakDelay: time.Millisecond,
		Logger: slog.Default(), ReviewPermission: permission, ReadDispatchEvent: capturedDispatchEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the workflow's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- consumers.Run(ctx, engine, admissionStub{}) }()
	return func() {
		cancel()
		if err := testwait.Receive(t, "the consumers' Run to end", done); err != nil {
			t.Errorf("Run: %v", err)
		}
	}
}

func publishCaptured(t *testing.T, js jetstream.JetStream, subject, path string) {
	t.Helper()
	captured, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read captured event %s: %v", path, err)
	}
	if _, err := js.Publish(t.Context(), subject, captured); err != nil {
		t.Fatalf("publish captured event %s: %v", path, err)
	}
}

func capturedDispatchEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	files, err := filepath.Glob(filepath.Join("..", "intake", "testdata", "dispatch", "*.json"))
	if err != nil {
		return nil, false, err
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, false, err
		}
		var envelope struct {
			EventID string `json:"event_id"`
			Payload string `json:"payload"`
		}
		var event struct {
			IssueKey string `json:"issue_key"`
		}
		if json.Unmarshal(data, &envelope) != nil || envelope.EventID != fmt.Sprintf("dispatch-%d", id) ||
			json.Unmarshal([]byte(envelope.Payload), &event) != nil || event.IssueKey != key {
			continue
		}
		return json.RawMessage(envelope.Payload), true, nil
	}
	return nil, false, nil
}

func sameStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func migratedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testpg.ClonePool(t, "legion_workflow_test")
	if _, err := pool.Exec(t.Context(), "alter table run_retros alter column task_attestations set default false"); err != nil {
		t.Fatalf("start the runs of the clone in legacy mode: %v", err)
	}
	return pool
}

func attestationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testpg.ClonePool(t, "legion_workflow_test")
}

func randomSuffix(t *testing.T) string {
	t.Helper()
	var bytes [8]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		t.Fatalf("random suffix: %v", err)
	}
	return hex.EncodeToString(bytes[:])
}

func TestABackwardMovesTaskNamesThePullRequestAndTheReason(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "backward", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Merging)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleMerger, Claim: "claim"})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208"})
	reason := "the head GitHub shows is not the head this merger read"
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "merging-reviewing", intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleMerger, To: phase.Reviewing, Reason: reason}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact backward: %v", err)
	}
	task := startTask(t, pool, claim.RoleReviewer)
	for _, want := range []string{"Phase: reviewing.", "Pull request: sjawhar/legion#42.", "Reason: " + reason + "."} {
		if !strings.Contains(task, want) {
			t.Fatalf("task = %q, want it to carry %q", task, want)
		}
	}
}

func TestABackwardMoveOfAMergedIssueIsRefused(t *testing.T) {
	t.Parallel()
	const reason = "its pull request has merged; a merged change never moves back"
	for _, tc := range []struct {
		name    string
		from    phase.Phase
		to      phase.Phase
		state   record.PullRequestState
		base    string
		refused bool
	}{
		{"the merger's on a root in merging whose pull request merged", phase.Merging, phase.Reviewing, record.PullRequestMerged, "", true},
		{"the reviewer's on an issue in reviewing whose pull request merged early", phase.Reviewing, phase.Implementing, record.PullRequestMerged, "", true},
		{"the architect's on an issue in accepting whose pull request merged", phase.Accepting, phase.Implementing, record.PullRequestMerged, "", true},
		{"the merger's on an issue in merging whose pull request is open", phase.Merging, phase.Reviewing, record.PullRequestOpen, "", false},
		{"the architect's on an issue in accepting whose pull request is open", phase.Accepting, phase.Implementing, record.PullRequestOpen, "", false},
		{"the merger's on a root in merging whose pull request merged into another issue's branch", phase.Merging, phase.Reviewing, record.PullRequestMerged, "legion/LEGION-300", true},
		{"the reviewer's on an issue in reviewing whose pull request merged into another issue's branch", phase.Reviewing, phase.Implementing, record.PullRequestMerged, "legion/LEGION-300", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			role := recordtest.LineRole(tc.from)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "backward", Phase: tc.from, Generation: 1, Status: PhaseStatus(tc.from), Rank: "U"}, tc.from)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: claim.Token(string(role) + "-claim")})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
			pr := record.PullRequest{State: tc.state, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: tc.base, HeadSHA: headOne, Failing: []string{}}
			if tc.state == record.PullRequestMerged {
				pr.MergeSHA = "merge-42"
			}
			seedPR(t, pool, pr)
			engine := testEngine(config.DesignGateRootIssues, nil)
			move := intake.BackwardMove{Issue: "LEGION-208", Requester: role, To: tc.to, Reason: "the spec changed"}
			if role == claim.RoleArchitect {
				move = rootsMoveBack(t, pool, engine, "LEGION-208", tc.to, "the spec changed")
			}
			result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "backward", move, engine, admissionStub{})
			if err != nil {
				t.Fatalf("ApplyFact backward: %v", err)
			}
			if !tc.refused {
				if result.Refusal != nil {
					t.Fatalf("the move = %+v, want it applied: the pull request is open", result.Refusal)
				}
				if got, pass := issuePhase(t, pool), implementerPass(t, pool); got != tc.to || pass != 1 {
					t.Fatalf("phase = %q, pass %d; want %q and one pass", got, pass, tc.to)
				}
				if started := superviseRequests(t, pool, "start"); started["LEGION-208/"+string(recordtest.LineRole(tc.to))] != 1 {
					t.Fatalf("the move back to %s started %v, want its %s started once", tc.to, started, recordtest.LineRole(tc.to))
				}
				return
			}
			if refusalCode(result) != "BACKWARD_REFUSED" || !strings.Contains(result.Refusal.Message, reason) {
				t.Fatalf("the move = %+v; want BACKWARD_REFUSED saying %q", result.Refusal, reason)
			}
			if got, pass := issuePhase(t, pool), implementerPass(t, pool); got != tc.from || pass != 0 {
				t.Fatalf("phase = %q, pass %d; want %q and no pass", got, pass, tc.from)
			}
			assertOutboxKinds(t, pool, []string{})
		})
	}
}

func TestABackwardMovesNoticeNamesTheMoveAndItsReason(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "test-claim"})

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "tester-back", intake.BackwardMove{
		Issue: "LEGION-208", Requester: claim.RoleTester, To: phase.Implementing, Reason: "the harness needs a fixture the plan does not name",
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the tester's backward move: %v", err)
	}
	var payload []byte
	if err := pool.QueryRow(ctx, "select payload from outbox where kind = 'notice' and payload->>'kind' = 'phase-finished'").Scan(&payload); err != nil {
		t.Fatalf("read the phase-finished notice: %v", err)
	}
	var notice map[string]any
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode notice %s: %v", payload, err)
	}
	want := "moved back to implementing by the tester: the harness needs a fixture the plan does not name"
	if notice["role"] != "tester" || notice["phase"] != "testing" || notice["reason"] != want {
		t.Fatalf("the backward move's notice = %s, want the tester's phase-finished for testing reading %q", payload, want)
	}
	if notice["summary"] != nil || notice["verdict"] != nil {
		t.Fatalf("the backward move's notice = %s, want no summary and no verdict: the row a move writes is empty", payload)
	}
}
