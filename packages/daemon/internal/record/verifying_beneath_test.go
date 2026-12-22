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
		{name: "verification pending after the architect wrote done", stands: phase.Verifying, status: "done", beneath: true},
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
