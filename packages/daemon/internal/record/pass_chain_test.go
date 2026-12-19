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
)

// One pass walks one chain (chainOf): the children-first cycle (childWaits) and the issues beneath
// a parent held before its retro (retroHoldsOf) are two walks of the same records, so the map they
// walk is built in one place. It holds the pass's own records and the records above them that its
// read leaves out (LineFacts.Parents), which is what lets either walk cross an ancestor already
// done; the pass's own records stay a map of their own, since what runs and what an issue ranks
// against is read from those alone.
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
	// The walk over the chain crosses the done parent to the issue above it, which is the whole
	// reason the records above the pass are in the map at all.
	keys := func(issues []Issue) []string {
		named := make([]string, len(issues))
		for i, issue := range issues {
			named[i] = issue.Key
		}
		return named
	}
	if got := keys(Ancestors(child, chain)); !slices.Equal(got, []string{doneParent.Key, merging.Key, root.Key}) {
		t.Fatalf("the ancestors of %s over the pass's chain = %v, want %s, %s and %s", child.Key, got, doneParent.Key, merging.Key, root.Key)
	}
	if got := keys(Ancestors(child, byKey(issues))); !slices.Equal(got, []string{root.Key}) {
		t.Fatalf("the ancestors of %s over the pass's own records alone = %v, want %s alone: that walk stops at the parent they leave out", child.Key, got, root.Key)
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

// One pass builds its parent chain once (passChain), and every walk of the pass reads that one
// map. The pass here reads it in each place passChain names, as the admission pass, the state and
// the controller's tick read it (blockers.JudgeLine, admit's tickRows, projection's HeldList). A
// started root and a root held before its retro, each with a child filed under it that no tree
// records, give ReadLineFacts its walks: the cycle of each child and the issues beneath the held
// root. The line (Waiting) and the held list (HeldList) read the pass's own records from the same
// chain object, and build no chain of their own.
//
// Nothing of a build shows outside the pass but its cost, so the builds are counted by their bytes.
// The records above the pass are many (aboveRecords, which the read of them answers), each a done
// tree of its own that no walk climbs, so one copy of them outweighs everything else the pass,
// its line and its held list allocate. Their bytes, less those of the read of those records
// (ReadParents, which ReadLineFacts makes as it is) and of the one walk that lists every record of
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
		aboveRecords = 4000
	)
	ctx := context.Background()
	st := migratedStore(t)
	heldRoot := planHeld(held, held, nil, phase.Retro, HoldForChildren)
	issues := []Issue{chainIssue(started, started, filedUnder, phase.Implementing, "in_progress"), heldRoot}
	above := []Issue{chainIssue(filedUnder, filedUnder, "", phase.Done, DoneStatus)}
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
		var facts LineFacts
		var line []LineEntry
		var dropped, heldRows []HeldIssue
		var err error
		pass := allocated(func() {
			if facts, err = ReadLineFacts(ctx, tx, records, "LEGION", issues, nil); err != nil {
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
