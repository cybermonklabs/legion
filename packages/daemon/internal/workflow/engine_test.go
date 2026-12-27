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
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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

func TestAPhaseFinishedNoticeCarriesTheWorkersSummaryAndItsVerdict(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	tester := wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester})

	engine := testEngine(config.DesignGateRootIssues, nil)
	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "tester-passed", intake.HandoffComplete{
		Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester, Generation: 1, Summary: "twelve scenarios pass against the head", Verdict: "pass", HandoffRecord: "test-handoff", HandoffVersion: 1,
	}, completion(pool, engine, "tester-passed"), engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("ApplyFact tester completion = %+v, %v; want it taken", result.Refusal, err)
	}
	var payload []byte
	if err := pool.QueryRow(ctx, "select payload from outbox where kind = 'notice' and payload->>'kind' = 'phase-finished'").Scan(&payload); err != nil {
		t.Fatalf("read the phase-finished notice: %v", err)
	}
	var notice map[string]any
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode notice %s: %v", payload, err)
	}
	if notice["role"] != "tester" || notice["phase"] != "testing" || notice["summary"] != "twelve scenarios pass against the head" || notice["verdict"] != "pass" {
		t.Fatalf("phase-finished notice = %s, want the tester's summary and its verdict pass", payload)
	}
}

<<<<<<< HEAD
||||||| merged common ancestors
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
	assertOutboxCount(t, pool, "dispatch_status", 0)

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "child-merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the child's merge: %v", err)
	}
	read("LEGION-209", 3)
	closeAskedThenClosed(t, pool, applyFacts(t, pool, engine), "LEGION-209")
	assertPhase(t, pool, phase.Verifying)
	read("LEGION-208", 7)
	assertPhase(t, pool, phase.Done)
	closeAskedThenClosed(t, pool, applyFacts(t, pool, engine), "LEGION-208")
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
	assertOutboxCount(t, pool, "dispatch_status", 0)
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

=======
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
	assertOutboxCount(t, pool, "dispatch_status", 0)

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", "child-merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the child's merge: %v", err)
	}
	read("LEGION-209", 3)
	closeAskedThenClosed(t, pool, applyFacts(t, pool, engine), "LEGION-209")
	assertPhase(t, pool, phase.Verifying)
	read("LEGION-208", 7)
	assertPhase(t, pool, phase.Done)
	closeAskedThenClosed(t, pool, applyFacts(t, pool, engine), "LEGION-208")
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
	var closes int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'dispatch_status' and payload->>'kind' = 'close'`).Scan(&closes); err != nil || closes != 2 {
		t.Fatalf("close requests = %d, %v; want the child's and the root's, kept beside Dispatch's close", closes, err)
	}
	assertOutboxCount(t, pool, "dispatch_status", 2)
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
	assertOutboxCount(t, pool, "dispatch_status", 2)
	var other int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where (kind = 'workspace_remove' or (kind = 'supervise' and payload->>'op' = 'tree_close'))
		and payload->>'linger' is distinct from '7'`).Scan(&other); err != nil || other != 0 {
		t.Fatalf("expiry rows naming another linger than the root's generation 7 = %d, %v; want none", other, err)
	}
}

>>>>>>> d4c493a1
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
				if suspended := superviseRequests(t, pool, "end_session"); len(suspended) != 0 {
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
	assertOutboxCount(t, pool, string(record.OutboxKindDispatchStatus), 0)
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
