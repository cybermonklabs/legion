package record

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// Children-first cycle detection walks the pass's records and the records that its live read
// leaves out (LineFacts.Parents), so it can cross a parent already done.
func TestOnePassWalksOneChain(t *testing.T) {
	root := chainIssue("LEGION-900", "LEGION-900", "", phase.Admitted, "in_progress")
	merging := chainIssue("LEGION-901", "LEGION-900", "LEGION-900", phase.Merging, "needs_review")
	doneParent := chainIssue("LEGION-902", "LEGION-900", "LEGION-901", phase.Done, "done")
	child := chainIssue("LEGION-903", "LEGION-900", "LEGION-902", phase.Admitted, "todo")
	issues := []Issue{root, merging, child}
	above := map[string]Issue{doneParent.Key: doneParent}

	chain := chainOf(byKey(issues), above)
	want := map[string]Issue{root.Key: root, merging.Key: merging, child.Key: child, doneParent.Key: doneParent}
	if !reflect.DeepEqual(chain, want) {
		t.Fatalf("the chain of the pass holds %v, want %v: its own records and the records above them",
			slices.Sorted(maps.Keys(chain)), slices.Sorted(maps.Keys(want)))
	}
	descendant := DispatchIssueRow{Key: "LEGION-904", Blockers: []string{merging.Key}}
	if blocker := cycleAncestor(descendant, child, chain); blocker != merging.Key {
		t.Fatalf("the cycle through %s names %s, want %s past the done parent %s", child.Key, blocker, merging.Key, doneParent.Key)
	}
	if blocker := cycleAncestor(descendant, child, byKey(issues)); blocker != "" {
		t.Fatalf("the cycle with no record of %s names %s, want none", doneParent.Key, blocker)
	}
}

// aboveRead is a store whose read of the records above a pass (AncestorsOf) answers above, and
// whose every other read is the store's own.
type aboveRead struct {
	Store
	above []Issue
}

func (s aboveRead) AncestorsOf(context.Context, pgx.Tx, string, []string) ([]Issue, error) {
	return s.above, nil
}

// allocated is the bytes the heap gave out while do ran.
func allocated(do func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	do()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// Cycle detection and the accepting parent's sign-off wait share one parent chain.
// Building the waiting line and the held list must not copy that chain.
//
// The ancestor read returns thousands of unrelated done records so that copying the
// chain costs much more than the rest of the pass. Subtract the bytes of ReadParents
// and compare the remainder with the bytes of one chainOf build. Measure a pass with
// an extra build first to check that the same allocation budget rejects it.
func TestAPassBuildsItsParentChainOnce(t *testing.T) {
	const (
		started      = "LEGION-960" // an accepting parent beneath a done member
		held         = "LEGION-961" // a root waiting on its children (awaiting_children)
		startedChild = "LEGION-963" // filed under the accepting parent, never released
		heldChild    = "LEGION-964" // filed under the waiting root, never released
		acceptedRoot = "LEGION-965" // the root of a running tree, at admitted
		merging      = "LEGION-966" // a member of that tree in merging, so accepted
		doneParent   = "LEGION-967" // done under the merging member: a record above the pass
		readyChild   = "LEGION-968" // admitted under the done parent
		aboveRecords = 4000
	)
	ctx := context.Background()
	st := migratedStore(t)
	heldRoot := linePartIssue(held, held, "in_progress", phase.AwaitingChildren, held)
	tree := []Issue{
		chainIssue(acceptedRoot, acceptedRoot, "", phase.Admitted, "in_progress"),
		chainIssue(merging, acceptedRoot, acceptedRoot, phase.Merging, "needs_review"),
		chainIssue(doneParent, acceptedRoot, merging, phase.Done, DoneStatus),
		chainIssue(readyChild, acceptedRoot, doneParent, phase.Admitted, "todo"),
		chainIssue(started, acceptedRoot, doneParent, phase.Accepting, "in_progress"),
	}
	issues := []Issue{tree[4], heldRoot, tree[0], tree[1], tree[3]}
	above := []Issue{tree[2]}
	for i := len(above); i < aboveRecords; i++ {
		key := fmt.Sprintf("LEGION-%d", 10000+i)
		above = append(above, chainIssue(key, key, "", phase.Done, DoneStatus))
	}
	records := aboveRead{Store: NewStore(), above: above}

	inTx(t, st, func(tx pgx.Tx) {
		for _, reading := range []DispatchReading{
			// Both children have a blocker to check. Only startedChild can reach it:
			// its parent's chain crosses doneParent to reach merging.
			{Key: startedChild, Project: "LEGION", Seq: 1, Status: Carry("backlog"), Parent: Carry(started), Blockers: Carry([]string{merging})},
			{Key: heldChild, Project: "LEGION", Seq: 1, Status: Carry("backlog"), Parent: Carry(held), Blockers: Carry([]string{merging})},
		} {
			must(t, records.PutDispatchIssue(ctx, tx, reading))
		}
		// The merging ancestor's tree runs under an open gate, so the child is eligible.
		for _, issue := range tree {
			seedAt(t, tx, issue, issue.Phase)
		}
		approved := 1
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: acceptedRoot, ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: &approved}))
		if _, err := treelifecycle.Open(testpg.Held(t, ctx), tx, "legion", acceptedRoot, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the tree of %s: %v", acceptedRoot, err)
		}
		var parents map[string]Issue
		var err error
		read := allocated(func() { parents, err = ReadParents(ctx, tx, records, "LEGION", issues) })
		must(t, err)
		own := byKey(issues)
		var chain map[string]Issue
		one := allocated(func() { chain = chainOf(own, parents) })
		wantChainLen := len(issues) + aboveRecords
		if len(chain) != wantChainLen || one == 0 {
			t.Fatalf("the reference chain has %d records and costs %d bytes, want %d records and a nonzero cost", len(chain), one, wantChainLen)
		}

		wantStarted := []OpenChild{{Key: startedChild, Status: "backlog", Cycle: merging}}
		wantHeld := []OpenChild{{Key: heldChild, Status: "backlog"}}
		const minBuilds, maxBuilds = 0.5, 1.5
		for _, extraChain := range []bool{true, false} {
			var facts LineFacts
			var line []LineEntry
			var dropped, heldRows []HeldIssue
			var extra map[string]Issue
			pass := allocated(func() {
				if facts, err = ReadLineFacts(ctx, tx, records, "LEGION", issues, nil); err != nil {
					return
				}
				// The line is handed the children-first waits as blockers.JudgeLine hands them on.
				facts.ChildWaits = ChildWaitsOf(facts)
				line, dropped = Waiting(issues, nil, facts)
				heldRows = HeldList(issues, nil, line, dropped, facts)
				if extraChain {
					extra = chainOf(own, facts.Parents)
				}
			})
			must(t, err)
			if len(facts.Parents) != aboveRecords || len(line)+len(heldRows) != len(issues) {
				t.Fatalf("the pass read %d ancestor records and placed %d issues, want %d records and %d issues",
					len(facts.Parents), len(line)+len(heldRows), aboveRecords, len(issues))
			}
			if got := facts.StartedParentWaits[started].Open; !slices.Equal(got, wantStarted) {
				t.Fatalf("open children of %s = %+v, want %+v", started, got, wantStarted)
			}
			if got := facts.StartedParentWaits[held].Open; !slices.Equal(got, wantHeld) {
				t.Fatalf("open children of %s = %+v, want %+v", held, got, wantHeld)
			}
			if got := facts.SignOffChildWaits[started]; !slices.Equal(got, []string{startedChild}) {
				t.Fatalf("children holding sign-off for %s = %v, want [%s]", started, got, startedChild)
			}
			if !inLine(line, readyChild) || slices.ContainsFunc(heldRows, func(row HeldIssue) bool { return row.Issue == readyChild }) {
				t.Fatalf("%s is not offered a slot under the merging ancestor: line %+v, held rows %+v", readyChild, line, heldRows)
			}
			beyond := int64(pass) - int64(read)
			builds := float64(beyond) / float64(one)
			t.Logf("extra build %t: the pass, its line and its held list allocated %d bytes: %d for the ancestor read and %.2f chains of %d bytes",
				extraChain, pass, read, builds, one)
			if extraChain {
				if len(extra) != wantChainLen || builds <= maxBuilds {
					t.Fatalf("the extra-chain control built a copy with %d records and measured %.2f chains, want %d records and more than %.1f chains",
						len(extra), builds, wantChainLen, maxBuilds)
				}
				continue
			}
			if builds < minBuilds || builds > maxBuilds {
				t.Fatalf("the pass built the parent chain %.2f times (%d bytes beyond its ancestor read, %d bytes a chain), want once", builds, beyond, one)
			}
		}
	})
}
