package admit

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func capMember(t *testing.T, pool *pgxpool.Pool, root, key string, stands phase.Phase, status, rank string) {
	t.Helper()
	parent := root
	putIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: key, Tree: root, Parent: &parent, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status, Rank: rank, LastDispatchSeq: 2})
}

func acceptingRoot(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	root := issue(t, pool, key)
	root.Phase, root.Status, root.DispatchStatus = phase.Accepting, "needs_review", "needs_review"
	putIssue(t, pool, root)
}

func oweMemberStart(t *testing.T, pool *pgxpool.Pool, root, key string, stands phase.Phase) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), key, record.SuperviseRequest{Op: "start",
			Tree: root, Role: recordtest.LineRole(stands), Generation: 1, Phase: stands, Task: "Continue " + key + ".",
			Entry: 1}, fixedNow); err != nil {
			t.Fatalf("owe %s a start: %v", key, err)
		}
	})
}

func claimableStart(t *testing.T, pool *pgxpool.Pool, issue string) bool {
	t.Helper()
	for _, start := range startsOf(t, pool, issue) {
		if start.task != "" && start.claimable {
			return true
		}
	}
	return false
}

func closeTree(t *testing.T, pool *pgxpool.Pool, admission *Admission, id, key, rank string) {
	t.Helper()
	apply(t, pool, admission, id, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.closed", Status: "done", Title: key, Rank: rank, HandedOver: true}, admission.engine)
}

func TestAnOpenedGateStartsTheFirstPhaseWithNoNewRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedSlotted(t, pool, "LEGION-100", "A")
	var reads []string
	admission.UseTaskReader(func(key string) { reads = append(reads, key) })
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-1", LatestVersion: 1})
	before := slots(t, pool)

	applyFact(t, pool, admission, "approved", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactApproved, Version: 1, Mark: record.EventMark{Seq: 4, At: reviewedAt}, Actor: alice})

	if got := issue(t, pool, "LEGION-100"); got.Status != "in_progress" || !slices.Contains(reads, got.Key) {
		t.Fatalf("the root at its gate's opening = %#v with Dispatch reads %v, want it in progress and ready for its selected work", got, reads)
	}
	assertSlots(t, pool, before)
}

func TestAFinishedPhaseStartsTheNextOneWithNoNewRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedSlotted(t, pool, "LEGION-100", "A")
	capMember(t, pool, "LEGION-100", "LEGION-101", phase.Implementing, "in_progress", "A1")
	takeSlot(t, pool, "LEGION-101")
	seedWaiting(t, pool, "LEGION-200", "B")

	member := issue(t, pool, "LEGION-101")
	member.Phase, member.Status, member.DispatchStatus = phase.Testing, "testing", "testing"
	putIssue(t, pool, member)
	oweMemberStart(t, pool, "LEGION-100", "LEGION-101", phase.Testing)

	tick(t, pool, admission, "tick")

	if !claimableStart(t, pool, "LEGION-101") {
		t.Fatalf("the starts of LEGION-101 = %#v, want its tester's task claimable: the row it holds releases the start",
			startsOf(t, pool, "LEGION-101"))
	}
	assertRowHolders(t, pool, "LEGION-100", "LEGION-101")
	assertWaiting(t, pool, []string{"LEGION-200"})
}

func TestAReleasedChildWaitsForAFreeRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedSlotted(t, pool, "LEGION-100", "A")
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-1", LatestVersion: 1, ApprovedVersion: new(1)})
	acceptingRoot(t, pool, "LEGION-100")
	capMember(t, pool, "LEGION-100", "LEGION-101", phase.Admitted, "todo", "A1")
	seedSlotted(t, pool, "LEGION-200", "B")

	tick(t, pool, admission, "tick")

	if got := issue(t, pool, "LEGION-101"); got.Phase != phase.Admitted {
		t.Fatalf("the released child under a full cap = %#v, want it still at admitted", got)
	}
	assertRowHolders(t, pool, "LEGION-200")
	assertWaiting(t, pool, []string{"LEGION-101"})

	closeTree(t, pool, admission, "second-closed", "LEGION-200", "B")
	tickWithChildAdmissions(t, pool, admission, "current-child", childAdmissionFixture{"LEGION-101", "LEGION-100", 2})

	if got := issue(t, pool, "LEGION-101"); got.Status != "in_progress" || architectStarts(t, pool, got.Key) != 1 {
		t.Fatalf("the released child once a row freed = %#v, want it active with one architect", got)
	}
	assertRowHolders(t, pool, "LEGION-101")
	assertWaitingForSlot(t, pool, nil)
}

func TestAnIssueThatHoldsNoRowWaitsOnceAfterTheChange(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedSlotted(t, pool, "LEGION-100", "A")
	capMember(t, pool, "LEGION-100", "LEGION-101", phase.Accepting, "needs_review", "A1")
	seedSlotted(t, pool, "LEGION-200", "B")

	member := issue(t, pool, "LEGION-101")
	member.Phase, member.Status, member.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
	putIssue(t, pool, member)
	oweMemberStart(t, pool, "LEGION-100", "LEGION-101", phase.Implementing)

	tick(t, pool, admission, "cap-full")

	if claimableStart(t, pool, "LEGION-101") {
		t.Fatalf("the starts of LEGION-101 = %#v, want none claimable: it holds no row and the cap has none to give",
			startsOf(t, pool, "LEGION-101"))
	}
	assertRowHolders(t, pool, "LEGION-100", "LEGION-200")
	assertWaiting(t, pool, []string{"LEGION-101"})

	closeTree(t, pool, admission, "second-closed", "LEGION-200", "B")

	if !claimableStart(t, pool, "LEGION-101") {
		t.Fatalf("the starts of LEGION-101 = %#v, want its implementer's task claimable once a row freed",
			startsOf(t, pool, "LEGION-101"))
	}
	assertRowHolders(t, pool, "LEGION-100", "LEGION-101")

	back := issue(t, pool, "LEGION-101")
	back.Phase, back.Status, back.DispatchStatus = phase.Reviewing, "needs_review", "needs_review"
	putIssue(t, pool, back)

	tick(t, pool, admission, "back-in-reviewing")

	assertRowHolders(t, pool, "LEGION-100", "LEGION-101")
}

func TestAMergingIssueStartsItsMerger(t *testing.T) {
	t.Parallel()
	const root, key = "LEGION-820", "LEGION-821"
	pool := migratedPool(t)
	seedTreeAndMember(t, pool, root, key, phase.Merging, 1, false)
	token := putWorkerClaim(t, pool, root, key, claim.RoleMerger, 1, supervise.StateQueued)
	seedStandingEntry(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleMerger, Claim: token}, seededEntry, seededEntryTask(key), fixedNow)

	seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "approved-spec", LatestVersion: 1, ApprovedVersion: new(1)})
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutSlot(t.Context(), tx, record.Slot{Issue: root, Index: 0, AdmittedAt: fixedNow}); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `insert into task_issue_custody (issue) values ($1), ($2)`, root, key); err != nil {
			t.Fatal(err)
		}
	})
	if got := issue(t, pool, key); got.LiveSlotBinding() != nil {
		t.Fatalf("the retained merge has a positional slot binding: %+v", got)
	}
	var readsWithSlot []string
	pass := func(cap int) {
		t.Helper()
		admission := quiet(t, cap)
		admission.UseTaskReader(func(issue string) {
			if issue == key && holdsSlot(t, pool, key) {
				readsWithSlot = append(readsWithSlot, issue)
			}
		})
		admission.UseTaskAdmission(func(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
			view := dispatch.WorkflowSnapshot{Issue: issue, Project: testProject, Revision: 2, Status: "in_progress",
				Open: true, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true}}
			if issue == key {
				view.Parent = &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "retained-child"}
				view.Tasks = []dispatch.WorkflowTaskSlot{{Key: "merge", Role: "merger", Ready: true}}
			}
			return view, nil
		}, func(string) {})
		admission.UseTaskWorkReadiness(func(_ context.Context, view dispatch.WorkflowSnapshot) (bool, error) {
			return len(view.Tasks) == 1 && view.Tasks[0].Role == "merger" && view.Tasks[0].Ready, nil
		})
		ctx := admission.ReadTaskAdmission(t.Context(), []string{root, key})
		if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedNoRankRoute(t, pool)
	pass(1)
	assertRowHolders(t, pool, root)
	if len(readsWithSlot) != 0 || claimableStart(t, pool, key) {
		t.Fatalf("the queued merger ran at capacity: reads %v, starts %v", readsWithSlot, startsOf(t, pool, key))
	}
	pass(2)
	assertRowHolders(t, pool, root, key)
	if !slices.Contains(readsWithSlot, key) || claimableStart(t, pool, key) {
		t.Fatalf("the native admission gave Dispatch reads %v and positional starts %v, want the merger refreshed after it got its slot",
			readsWithSlot, startsOf(t, pool, key))
	}
}

func TestAnIssueSentBackFromItsMergeStandsAtTheFrontOfTheLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedSlotted(t, pool, "LEGION-100", "A")
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-1", LatestVersion: 1, ApprovedVersion: new(1)})
	acceptingRoot(t, pool, "LEGION-100")
	capMember(t, pool, "LEGION-100", "LEGION-101", phase.Implementing, "in_progress", "A1")
	oweMemberStart(t, pool, "LEGION-100", "LEGION-101", phase.Implementing)
	capMember(t, pool, "LEGION-100", "LEGION-102", phase.Admitted, "todo", "A0")
	seedSlotted(t, pool, "LEGION-200", "B")

	assertWaiting(t, pool, []string{"LEGION-101", "LEGION-102"})

	tick(t, pool, admission, "cap-full")

	assertRowHolders(t, pool, "LEGION-200")
	assertWaiting(t, pool, []string{"LEGION-101", "LEGION-102"})

	closeTree(t, pool, admission, "second-closed", "LEGION-200", "B")

	assertRowHolders(t, pool, "LEGION-101")
	if !claimableStart(t, pool, "LEGION-101") {
		t.Fatalf("the starts of LEGION-101 = %#v, want its implementer's task claimable on the row it took",
			startsOf(t, pool, "LEGION-101"))
	}
	assertWaiting(t, pool, []string{"LEGION-102"})
}

func TestAHeldIssueOwesNoStartSoTheLineOffersItNoRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	seedSlotted(t, pool, "LEGION-100", "A")
	capMember(t, pool, "LEGION-100", "LEGION-101", phase.Implementing, "in_progress", "A1")
	held := issue(t, pool, "LEGION-101")
	held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Implementing}
	putIssue(t, pool, held)
	oweMemberStart(t, pool, "LEGION-100", "LEGION-101", phase.Implementing)
	if owed := owedStarts(t, pool, "LEGION-101"); len(owed) != 1 {
		t.Fatalf("the starts LEGION-101 owes before the pass = %#v, want the one its fixture wrote", owed)
	}

	tick(t, pool, admission, "tick")

	if owed := owedStarts(t, pool, "LEGION-101"); len(owed) != 0 {
		t.Fatalf("the starts LEGION-101 owes after the pass = %#v, want none: the fence repair ends a start whose phase the issue has moved past", owed)
	}
	if claimableStart(t, pool, "LEGION-101") {
		t.Fatalf("the starts of LEGION-101 = %#v, want no worker started for an issue standing in held", startsOf(t, pool, "LEGION-101"))
	}
	if holdsSlot(t, pool, "LEGION-101") {
		t.Fatalf("rows = %#v, want none for LEGION-101: it owes no start, so the line never offers it one", slots(t, pool))
	}
	assertWaiting(t, pool, nil)
}
