package record

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAFirstRunStartsUnderASignedOffParent(t *testing.T) {
	ctx := context.Background()
	const root, merging, child = "LEGION-700", "LEGION-701", "LEGION-702"
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{
			chainIssue(root, root, "", phase.Implementing, "in_progress"),
			chainIssue(merging, root, root, phase.Merging, "retro"),
			chainIssue(child, root, merging, phase.Admitted, "todo"),
		} {
			seedAt(t, tx, issue, issue.Phase)
		}
		approved := 1
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root, ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: &approved}))
		if _, err := treelifecycle.Open(testpg.Held(t, ctx), tx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the tree of %s: %v", root, err)
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		issues, err := records.LiveIssues(ctx, tx, "LEGION")
		must(t, err)
		facts, err := ReadLineFacts(ctx, tx, records, "LEGION", issues, nil)
		must(t, err)
		line, _ := Waiting(issues, nil, facts)
		if !inLine(line, child) {
			t.Fatalf("%s was not offered a slot while its parent %s awaited merge", child, merging)
		}
	})
}

// A child whose own close waits in verifying holds its parent's close and not its parent's first
// phase: the child's work is on the base already, so the children-first rule reads it as closed
// (ChildOpen) while the issues beneath the parent still name it (OpenBeneath), and the sign-off's
// set leaves it out (WorkBeneath). The controls are the same child at work in implementing, which
// holds all three, and the child done, which holds none.
func TestAChildInVerifyingDoesNotHoldItsParentsFirstPhase(t *testing.T) {
	const parent, child = "LEGION-710", "LEGION-711"
	parentKey := parent
	for _, tc := range []struct {
		name                 string
		stands               phase.Phase
		status               string
		open, beneath, works bool
	}{
		{name: "waiting in verifying", stands: phase.Verifying, status: "testing", beneath: true},
		{name: "verification parked in backlog", stands: phase.Verifying, status: "backlog", beneath: true},
		{name: "verification parked in icebox", stands: phase.Verifying, status: "icebox", beneath: true},
		{name: "control: at work in implementing", stands: phase.Implementing, status: "in_progress", open: true, beneath: true, works: true},
		{name: "control: done", stands: phase.Done, status: "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorded := Issue{Key: child, Tree: parent, Parent: &parentKey, Project: "LEGION", Phase: tc.stands, Generation: 1,
				Status: tc.status, DispatchStatus: tc.status}
			above := Issue{Key: parent, Tree: parent, Project: "LEGION", Phase: phase.Admitted, Generation: 1, Status: "in_progress"}
			members := []Issue{above, recorded}
			if got := ChildOpen(DispatchIssueRow{Key: child, Status: tc.status}, &recorded); got != tc.open {
				t.Errorf("ChildOpen(%s in %s) = %t, want %t", child, tc.stands, got, tc.open)
			}
			want := []string{}
			if tc.beneath {
				want = []string{child}
			}
			if got := OpenBeneath(above, members); !slices.Equal(got, want) {
				t.Errorf("OpenBeneath = %v, want %v: the parent's close waits for a child in verifying", got, want)
			}
			work := []string{}
			if tc.works {
				work = []string{child}
			}
			if got := WorkBeneath(above, members); !slices.Equal(got, work) {
				t.Errorf("WorkBeneath = %v, want %v: the sign-off does not wait for a child in verifying", got, work)
			}
		})
	}
}

func TestOnlyAParentChangingTakeoverMovesLifecycleMembership(t *testing.T) {
	const old, next, parent, child = "LEGION-710", "LEGION-720", "LEGION-721", "LEGION-711"
	ctx, st, records := t.Context(), migratedStore(t), NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{
			{Key: old, Tree: old, Phase: phase.Implementing},
			{Key: next, Tree: next, Phase: phase.Implementing},
			{Key: parent, Tree: next, Parent: ParentOf(next), Phase: phase.Implementing},
			{Key: child, Tree: old, Parent: ParentOf(old), Phase: phase.Verifying},
		} {
			issue.Project, issue.Status, issue.Generation = "LEGION", "in_progress", 1
			issue.Repo, issue.DefaultBranch, issue.GitHubRepo = "acme/widgets", "main", "acme/widgets"
			must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: issue.Phase}))
		}
		manager := Manager{Tree: next, Operation: "3ae6dd72-0c24-4408-b826-fc10ba2f3d93"}
		must(t, records.PutIssueManager(ctx, tx, child, manager))
		check := func(tree, key string, wantClose, wantSignOff []string) {
			t.Helper()
			root, err := records.Issue(ctx, tx, key)
			must(t, err)
			members, err := records.LifecycleIssues(ctx, tx, tree)
			must(t, err)
			if got := OpenBeneath(*root, members); !slices.Equal(got, wantClose) {
				t.Errorf("%s close held by %v, want %v", key, got, wantClose)
			}
			if got := WorkBeneath(*root, members); !slices.Equal(got, wantSignOff) {
				t.Errorf("%s sign-off held by %v, want %v", key, got, wantSignOff)
			}
		}
		check(old, old, []string{child}, nil)
		check(next, parent, nil, nil)

		manager.ManagedAway = true
		must(t, records.PutIssueManager(ctx, tx, child, manager))
		must(t, records.PutTakeoverReading(ctx, tx, child, parent, "in_progress", 2))
		check(old, old, nil, nil)
		check(next, parent, []string{child}, nil)
		check(next, next, []string{child, parent}, []string{parent})
		members, err := records.LifecycleIssues(ctx, tx, next)
		must(t, err)
		formerRoot := Issue{Key: "LEGION-730", Tree: "LEGION-730", Managing: next, ManagedAway: true, Parent: ParentOf(parent)}
		above := Above(formerRoot, members)
		if len(above) != 2 || above[0].Key != parent || above[1].Key != next {
			t.Fatalf("the unjoined former root is beneath %+v, want its new parent %s and lifecycle root %s", above, parent, next)
		}
	})
}

// A parent held before its retro for the issues beneath it (HoldForChildren) is released by the
// workflow's acceptanceHeld, which waits for WorkBeneath (D10): a child whose close waits in
// verifying has merged its work, so it holds the parent's acceptance no longer. The admission
// pass's facts carry the same hold (RetroHolds.Beneath, retroHoldsOf), which the held list and the
// line's word read and which decides whether the pass reads the parent's release
// (admit's readsHeldRetro), so they must name what the workflow waits for and nothing more. Read
// over OpenBeneath, they told the controller that the parent waited on a merged child, and where
// that child's check waits for the root's merge, they named a hold the root's own retro could
// never end. The controls are the child at work, which holds the parent, and the child done.
func TestARetroHeldParentDoesNotWaitOnAChildInVerifying(t *testing.T) {
	const parent, child = "LEGION-720", "LEGION-721"
	parentKey := parent
	for _, tc := range []struct {
		name   string
		stands phase.Phase
		status string
		holds  bool
	}{
		{name: "the child waits in verifying", stands: phase.Verifying, status: "testing"},
		{name: "control: the child at work in implementing", stands: phase.Implementing, status: "in_progress", holds: true},
		{name: "control: the child done", stands: phase.Done, status: "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := Issue{Key: parent, Tree: parent, Project: "LEGION", Phase: phase.Held, Hold: &Hold{From: phase.Retro, Reason: HoldForChildren},
				Generation: 1, Status: "retro"}
			beneath := Issue{Key: child, Tree: parent, Parent: &parentKey, Project: "LEGION", Phase: tc.stands, Generation: 1,
				Status: tc.status, DispatchStatus: tc.status}
			issues := []Issue{held, beneath}
			heldParents := RetroHeldParents(issues)
			if !slices.Equal(heldParents, []string{parent}) {
				t.Fatalf("the parents held before their retro = %v, want %s: the fixture is no such parent", heldParents, parent)
			}
			holds := retroHoldsOf(&passChain{issues: issues}, heldParents, nil, nil)[parent]
			want := []string{}
			if tc.holds {
				want = []string{child}
			}
			if got := append([]string{}, holds.Beneath...); !slices.Equal(got, want) {
				t.Errorf("the pass's hold beneath %s = %v, want %v: it names what the workflow's acceptanceHeld waits for (WorkBeneath)",
					parent, holds.Beneath, want)
			}
		})
	}
}
