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

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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
	if blocker := cycleAncestor(descendant, child, chain, nil); blocker != merging.Key {
		t.Fatalf("the cycle through %s names %s, want %s past the done parent %s", child.Key, blocker, merging.Key, doneParent.Key)
	}
	if blocker := cycleAncestor(descendant, child, byKey(issues), nil); blocker != "" {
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

// The pass must share one parent chain between cycle detection and the lookup of work beneath a
// parent held before retro. Building another copy just to place an issue in admission is waste.
//
// Nothing of a build shows outside the pass but its cost, so the builds are counted by their bytes.
// The records above the pass are many (aboveRecords, which the read of them answers), each a done
// tree of its own that no walk climbs, so one copy of them outweighs everything else the pass,
// its line and its held list allocate. Their bytes, less those of the read of those records
// (ReadParents, which ReadLineFactsUnder makes as it is) and of the one walk that lists every record of
// the chain (openBeneathIn, for the held root), are a whole number of chains, each the bytes of
// one build (chainOf). The band around one catches a walk that builds a copy of its own, which
// adds one chain: a line and a held list that each build their own bring the pass to three.
func TestAPassBuildsItsParentChainOnce(t *testing.T) {
	const (
		started      = "LEGION-960" // a root in implementing, filed under a done issue
		held         = "LEGION-961" // a root held before its retro
		filedUnder   = "LEGION-962" // the done issue the started root was filed under
		startedChild = "LEGION-963" // filed under the started root, never released
		heldChild    = "LEGION-964" // filed under the held root, never released
		acceptedRoot = "LEGION-965" // the root of a running tree, at admitted
		merging      = "LEGION-966" // a member of that tree in merging, so accepted
		doneParent   = "LEGION-967" // done under the merging member: a record above the pass
		readyChild   = "LEGION-968" // admitted under the done parent
		aboveRecords = 4000
	)
	ctx := context.Background()
	st := migratedStore(t)
	heldRoot := planHeld(held, held, nil, phase.Retro, HoldForChildren)
	tree := []Issue{
		chainIssue(acceptedRoot, acceptedRoot, "", phase.Admitted, "in_progress"),
		chainIssue(merging, acceptedRoot, acceptedRoot, phase.Merging, "needs_review"),
		chainIssue(doneParent, acceptedRoot, merging, phase.Done, DoneStatus),
		chainIssue(readyChild, acceptedRoot, doneParent, phase.Admitted, "todo"),
	}
	issues := []Issue{chainIssue(started, started, filedUnder, phase.Implementing, "in_progress"), heldRoot, tree[0], tree[1], tree[3]}
	above := []Issue{chainIssue(filedUnder, filedUnder, "", phase.Done, DoneStatus), tree[2]}
	for i := len(above); i < aboveRecords; i++ {
		key := fmt.Sprintf("LEGION-%d", 10000+i)
		above = append(above, chainIssue(key, key, "", phase.Done, DoneStatus))
	}
	records := aboveRead{Store: NewStore(), above: above}

	inTx(t, st, func(tx pgx.Tx) {
		for _, reading := range []DispatchReading{
			{Key: startedChild, Project: "LEGION", Seq: 1, Status: Carry("backlog"), Parent: Carry(started), Blockers: Carry[[]string](nil)},
			{Key: heldChild, Project: "LEGION", Seq: 1, Status: Carry("backlog"), Parent: Carry(held), Blockers: Carry[[]string](nil)},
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
		var facts LineFacts
		var line []LineEntry
		var dropped, heldRows []HeldIssue
		var err error
		pass := allocated(func() {
			if facts, err = ReadLineFactsUnder(ctx, tx, records, "LEGION", issues, nil, SlotRule{}, ghrepo.Renames{}); err != nil {
				return
			}
			// The line is handed the children-first waits as blockers.JudgeLine hands them on.
			facts.ChildWaits = ChildWaitsOf(facts)
			line, dropped = Waiting(issues, nil, facts)
			heldRows = HeldList(issues, nil, line, dropped, facts)
		})
		must(t, err)
		if len(facts.Parents) != aboveRecords || len(facts.StartedParentWaits[started].Open) != 1 || len(facts.RetroHolds[held].Open) != 1 ||
			len(line)+len(heldRows) != len(issues) {
			t.Fatalf("the pass holds %d records above it, the open children %+v of %s and the holds %+v of %s, and its line and held list place %d of its %d issues; want %d, %s and %s open, and every issue placed: without the pass's walks this test proves nothing",
				len(facts.Parents), facts.StartedParentWaits[started].Open, started, facts.RetroHolds[held], held, len(line)+len(heldRows), len(issues),
				aboveRecords, startedChild, heldChild)
		}
		if !inLine(line, readyChild) || slices.ContainsFunc(heldRows, func(row HeldIssue) bool { return row.Issue == readyChild }) {
			t.Fatalf("%s is not offered a slot under the merging ancestor: line %+v, held rows %+v", readyChild, line, heldRows)
		}
		read := allocated(func() { _, err = ReadParents(ctx, tx, records, "LEGION", issues) })
		must(t, err)
		var chain map[string]Issue
		one := allocated(func() { chain = chainOf(byKey(issues), facts.Parents) })
		listed := allocated(func() { openBeneathIn(heldRoot, chain) })
		beyond := int64(pass) - int64(read) - int64(listed)
		builds := float64(beyond) / float64(one)
		t.Logf("the pass, its line and its held list allocated %d bytes: %d for the read of the records above it, %d for the list of the held root's tree, and %.2f chains of %d bytes",
			pass, read, listed, builds, one)
		if builds < 0.5 || builds > 1.5 {
			t.Fatalf("the pass, its line and its held list built the parent chain %.2f times over (%d bytes beyond the read and the list, %d bytes a chain), want once: every walk reads the pass's one chain (passChain)",
				builds, beyond, one)
		}
	})
}
