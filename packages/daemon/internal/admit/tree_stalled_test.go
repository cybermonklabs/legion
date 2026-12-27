package admit

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func quietRootRecord(key, rank string, standing phase.Phase) record.Issue {
	issue := record.Issue{Key: key, Tree: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: key, Phase: standing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: rank, HandedOver: true}
	switch standing {
	case phase.Held:
		issue.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}
	case phase.AwaitingPerson:
		issue.Awaiting = &record.Awaiting{Ask: "ask-" + key, Since: record.EventMark{Seq: 9}}
	case phase.AwaitingChildren:
		waited := fixedNow.Add(-time.Hour)
		issue.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: "Continue " + key + ". Issue: " + key + ". Phase: implementing.",
			Reason: "a review asked for changes, while a Dispatch child of " + key + " was open", Since: waited}
		issue.ChildrenWaitedAt = &waited
	}
	return issue
}

func seedUnslottedRoot(t *testing.T, pool *pgxpool.Pool, key, rank string, standing phase.Phase) record.Issue {
	t.Helper()
	issue := quietRootRecord(key, rank, standing)
	putIssue(t, pool, issue)
	seedLifecycle(t, pool, key)
	return issue
}

func seedQuietRoot(t *testing.T, pool *pgxpool.Pool, key, rank string, standing phase.Phase) record.Issue {
	t.Helper()
	issue := seedUnslottedRoot(t, pool, key, rank, standing)
	if record.KeepsSlot(issue) {
		takeSlot(t, pool, key)
	}
	return issue
}

func seedQuietChild(t *testing.T, pool *pgxpool.Pool, root, key, rank string, standing phase.Phase, status string) record.Issue {
	t.Helper()
	issue := record.Issue{Key: key, Tree: root, Parent: new(root), Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: testProject, Title: key, Phase: standing, Generation: 1,
		Status: status, DispatchStatus: status, Rank: rank}
	putIssue(t, pool, issue)
	return issue
}

func passFacts(t *testing.T, pool *pgxpool.Pool) (record.LineFacts, []record.Slot) {
	t.Helper()
	var facts record.LineFacts
	var slots []record.Slot
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		issues, err := records.LiveIssues(ctx, tx, testProject)
		if err != nil {
			t.Fatalf("list the live issues: %v", err)
		}
		if slots, err = records.Slots(ctx, tx); err != nil {
			t.Fatalf("list the slots: %v", err)
		}
		if facts, err = record.ReadLineFacts(ctx, tx, records, testProject, issues, nil); err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		if _, facts, _, _, err = blockers.JudgeLine(ctx, tx, records, testProject, issues, slots, facts, nil, fixedNow); err != nil {
			t.Fatalf("judge the waiting line: %v", err)
		}
	})
	return facts, slots
}

func passWords(t *testing.T, pool *pgxpool.Pool, facts record.LineFacts, slots []record.Slot) map[string]record.HeldReason {
	t.Helper()
	words := make(map[string]record.HeldReason)
	inTx(t, pool, func(tx pgx.Tx) {
		issues, err := record.NewStore().LiveIssues(context.Background(), tx, testProject)
		if err != nil {
			t.Fatalf("list the live issues: %v", err)
		}
		_, dropped := record.Waiting(issues, slots, facts)
		for _, row := range dropped {
			if _, seen := words[row.Issue]; !seen {
				words[row.Issue] = row.Reason
			}
		}
	})
	return words
}

func seedPullRequest(t *testing.T, pool *pgxpool.Pool, issue string, number int, state record.PullRequestState) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		pr := record.PullRequest{Issue: issue, Repo: "acme/widgets", Number: number, Branch: "legion/" + issue,
			HeadSHA: fmt.Sprintf("head-%d", number), Generation: 1, State: state}
		if err := record.NewStore().PutPullRequest(context.Background(), tx, pr); err != nil {
			t.Fatalf("record the pull request of %s: %v", issue, err)
		}
	})
}

func claimStore(t *testing.T, pool *pgxpool.Pool) *store.Store {
	t.Helper()
	records, err := testpg.OpenStore(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(func() { records.Close() })
	return records
}

func seedClaim(t *testing.T, records *store.Store, tree, issue string, role claim.Role, state supervise.ClaimState) {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", testProject, err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatalf("%s token of %s: %v", role, issue, err)
	}
	if _, err := records.PutClaim(context.Background(), supervise.Claim{Token: token, Project: project, Tree: tree,
		Issue: issue, Role: role, TreeEpoch: 1, Generation: 1, State: state}); err != nil {
		t.Fatalf("record the %s claim of %s in state %s: %v", role, issue, state, err)
	}
}

func settleMovements(t *testing.T, pool *pgxpool.Pool, keys ...string) time.Time {
	t.Helper()
	var newest time.Time
	if err := pool.QueryRow(context.Background(), "select max(moved_at) from issues").Scan(&newest); err != nil {
		t.Fatalf("read the newest movement of the fixture: %v", err)
	}
	settled := newest.Add(time.Minute).UTC()
	for _, key := range keys {
		markMoved(t, pool, key, settled)
	}
	return settled
}

func TestAQuietTreeWakesTheControllerWithoutLosingItsSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	admission.UseStalledTreeNotice(6*time.Hour, 30*time.Minute)
	registerController(t, pool)
	const root = "LEGION-401"
	seedQuietRoot(t, pool, root, "A", phase.Implementing)
	seedClaim(t, claimStore(t, pool), root, root, claim.RoleArchitect, supervise.StateIdle)
	lastMove := settleMovements(t, pool, root)
	admission.now = func() time.Time { return lastMove.Add(7 * time.Hour) }

	tick(t, pool, admission, "quiet-tree")

	notices := controllerNotices(t, pool)
	if len(notices) != 1 {
		t.Fatalf("controller notices = %+v, want exactly one", notices)
	}
	if notice, ok := notices[0].payload.(record.ControllerNotice); !ok || notice.Kind != record.TreeStalledNotice || notices[0].issue != root {
		t.Fatalf("controller notice = %+v, want a tree-stalled notice for %s", notices[0], root)
	}
	if !holdsSlot(t, pool, root) {
		t.Fatalf("%s lost its slot on reconciliation", root)
	}
}

func TestReconciliationKeepsRootAndChildWaitingForChecks(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	const root, child = "LEGION-900", "LEGION-901"
	seedQuietRoot(t, pool, root, "A", phase.Verifying)
	seedQuietChild(t, pool, root, child, "A1", phase.Verifying, "in_progress")
	seedPullRequest(t, pool, root, 90, record.PullRequestMerged)
	seedPullRequest(t, pool, child, 91, record.PullRequestMerged)

	tick(t, pool, admission, "verifying")

	for _, key := range []string{root, child} {
		if got := issue(t, pool, key); got.Phase != phase.Verifying || !record.InWorkflow(got) {
			t.Fatalf("%s stands at %s/%s after reconciliation, want it still waiting in verifying", key, got.Phase, got.Status)
		}
		if holdsSlot(t, pool, key) {
			t.Fatalf("%s acquired a slot while waiting for checks", key)
		}
	}
}

func TestAChildTakesTheSlotItsWaitingParentGivesBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	const awaiting, parent, child = "LEGION-800", "LEGION-810", "LEGION-811"
	seedQuietRoot(t, pool, awaiting, "A", phase.AwaitingPerson)
	seedQuietRoot(t, pool, parent, "B", phase.Admitted)
	seedGate(t, pool, record.DesignGate{Issue: parent, ArtifactID: "artifact-810", LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	seedQuietChild(t, pool, parent, child, "B1", phase.Admitted, "todo")
	seedMirror(t, pool, parent, "in_progress")
	seedMirrorChild(t, pool, child, "todo", parent)
	records := claimStore(t, pool)
	seedClaim(t, records, awaiting, awaiting, claim.RoleArchitect, supervise.StateIdle)
	seedClaim(t, records, parent, parent, claim.RoleArchitect, supervise.StateIdle)

	if !holdsSlot(t, pool, awaiting) || !holdsSlot(t, pool, parent) || holdsSlot(t, pool, child) {
		t.Fatalf("the two roots must hold both slots before reconciliation, and %s must be waiting", child)
	}
	settled := settleMovements(t, pool, awaiting, parent, child)
	admission.now = func() time.Time { return settled.Add(7 * time.Hour) }
	admission.engine = workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGate("").Steps(), Clock: admission.now}, nil, workflowtest.Core)
	seedFixtureRank(t, pool, admission)
	tick(t, pool, admission, "release-a-slot-for-a-child")

	if got := issue(t, pool, parent); got.ReleasedForWaitAt == nil || holdsSlot(t, pool, parent) {
		t.Fatalf("%s holds a slot %t and has release time %v, want it to have given back its slot", parent, holdsSlot(t, pool, parent), got.ReleasedForWaitAt)
	}
	if !holdsSlot(t, pool, awaiting) || !holdsSlot(t, pool, child) {
		t.Fatalf("%s must keep its slot and %s must take the released slot", awaiting, child)
	}
}

func TestAStartedIssueThatGivesItsSlotBackForAWaitStaysInLine(t *testing.T) {
	t.Parallel()
	const (
		released = "LEGION-701"
		pastRev  = "LEGION-710"
		blocker  = "LEGION-709"
	)
	pool := migratedPool(t)
	admission := quiet(t, 4)
	records := claimStore(t, pool)

	seedMirror(t, pool, blocker, "in_progress")
	seedQuietRoot(t, pool, released, "A", phase.Implementing)
	seedMirror(t, pool, released, "in_progress", blocker)
	seedClaim(t, records, released, released, claim.RoleImplementer, supervise.StateIdle)
	seedQuietRoot(t, pool, pastRev, "B", phase.Merging)
	seedMirror(t, pool, pastRev, "in_progress", blocker)
	seedClaim(t, records, pastRev, pastRev, claim.RoleMerger, supervise.StateIdle)

	settled := settleMovements(t, pool, released, pastRev)
	admission.now = func() time.Time { return settled }
	tick(t, pool, admission, "release")

	if at := issue(t, pool, released).ReleasedForWaitAt; at == nil || !at.Equal(settled) || holdsSlot(t, pool, released) {
		t.Fatalf("%s = %+v holding a slot %t, want it released for its wait at %v and holding none", released,
			issue(t, pool, released), holdsSlot(t, pool, released), settled)
	}
	if marked := issue(t, pool, pastRev).ReleasedForWaitAt; marked != nil || holdsSlot(t, pool, pastRev) {
		t.Fatalf("%s carries a release for a wait at %v and holds a slot %t, want neither: the unbound issue needs no slot",
			pastRev, marked, holdsSlot(t, pool, pastRev))
	}
	facts, slots := passFacts(t, pool)
	kinds := map[string]record.LineKind{}
	inTx(t, pool, func(tx pgx.Tx) {
		issues, err := record.NewStore().LiveIssues(context.Background(), tx, testProject)
		if err != nil {
			t.Fatalf("list the live issues: %v", err)
		}
		line, _ := record.Waiting(issues, slots, facts)
		for _, entry := range line {
			kinds[entry.Issue.Key] = entry.Kind
		}
	})
	if kinds[released] != record.LineWaitingOnIssue {
		t.Fatalf("%s stands in the line as %v, want %v: the started issue that gave its row back waits there for one", released,
			kinds[released], record.LineWaitingOnIssue)
	}
	if kind, stands := kinds[pastRev]; stands {
		t.Fatalf("%s stands in the line as %v, want it in no line: an issue in merging needs no slot", pastRev, kind)
	}
}

func TestABlockedByWaitCanReleaseItsSlotAcrossProjects(t *testing.T) {
	t.Parallel()
	const waiter = "LEGION-901"
	for _, tc := range []struct {
		name, blocker, project string
		standing               phase.Phase
	}{
		{name: "blocker in another project", blocker: "OTHER-9", project: "OTHER", standing: phase.Implementing},
		{name: "blocker in this project", blocker: "LEGION-920", project: testProject, standing: phase.Implementing},
		{name: "held waiter", blocker: "OTHER-9", project: "OTHER", standing: phase.Held},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			seedQuietRoot(t, pool, waiter, "A", tc.standing)
			seedMirror(t, pool, waiter, "in_progress", tc.blocker)
			seedMirrorIn(t, pool, tc.project, tc.blocker, "in_progress")
			seedClaim(t, claimStore(t, pool), waiter, waiter, claim.RoleImplementer, supervise.StateIdle)
			assertSlotReleasedForWait(t, pool, admission, waiter)
		})
	}
}

func assertSlotReleasedForWait(t *testing.T, pool *pgxpool.Pool, admission *Admission, waiter string) {
	t.Helper()
	if !holdsSlot(t, pool, waiter) {
		t.Fatalf("%s holds no slot before reconciliation", waiter)
	}
	tick(t, pool, admission, "release")
	if at := issue(t, pool, waiter).ReleasedForWaitAt; at == nil || holdsSlot(t, pool, waiter) {
		t.Fatalf("%s holds a slot %t and has release time %v, want it to have given back its slot", waiter, holdsSlot(t, pool, waiter), at)
	}
}

func TestAFullCapWithAHandedOverRootPastItsReviewStillMoves(t *testing.T) {
	t.Parallel()
	const (
		awaiting = "LEGION-930"
		carried  = "LEGION-940"
	)
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedQuietRoot(t, pool, awaiting, "A", phase.AwaitingPerson)
	carriedRoot(t, pool, carried, phase.Accepting, "B")

	if !holdsSlot(t, pool, awaiting) {
		t.Fatalf("%s holds no slot: the premise is that it fills the cap of one", awaiting)
	}
	assertWaiting(t, pool, []string{carried})

	settled := settleMovements(t, pool, awaiting)
	admission.now = func() time.Time { return settled.Add(7 * time.Hour) }
	tick(t, pool, admission, "measure")

	if !treeOpen(t, pool, carried) {
		t.Fatalf("the tree of %s is closed after the pass: the premise is that its promotion opens it under the full cap", carried)
	}
}
