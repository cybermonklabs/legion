package admit

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// If this test fails because it is brittle, delete it.
func TestAParentHeldForAChildNeverReleasedStartsItsRetroWhenDispatchClosesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	spSeedParent(t, pool, spParent, phase.Retro, false, nil)
	planByOwner(t, pool, spParent, record.TaskPlace{Kind: record.PlaceRetro})
	held := issue(t, pool, spParent)
	held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
	putIssue(t, pool, held)
	seedMirrorChild(t, pool, spChild, "backlog", spParent)

	spPass(t, pool, admission)
	spPass(t, pool, admission)

	assertHeldForChildren(t, pool, spParent, "while "+spChild+" is open in Dispatch")
	want := []record.Notice{{Kind: "retro-held", Role: claim.RoleImplementer, Phase: phase.Retro, Reason: spParent + " passed its last step, and Legion holds it before its retro " +
		"while these Dispatch children of it are open: " + spChild + " (backlog). " +
		"A parent is accepted after its children, a child that runs as a tree of its own included: run each one to done. " +
		"For a child you manage in triage that has neither started nor been paused, register its plan with register_plan, then set it to todo in Dispatch. " +
		"A child of another project is not yours to end: it runs as the top of a tree of its own, in its own project, once it has the legion label, and its own architect or a person moves it. " +
		"A child that runs as a tree of its own is moved by its own architect or a person. " +
		"Legion starts its merger and its retro together, or its retro alone on a run that started before this release, " +
		"by itself once nothing holds it any longer: no issue beneath it is still in the workflow and not in verifying, " +
		"no root that rests on its approval is still in the workflow, and no Dispatch child of it is open. " +
		record.EndChildRule + " " + record.StatusNotTakenYet}}
	if got := gateNotices(t, pool, spParent, "retro-held"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the retro-held notices after two passes = %+v, want %+v", got, want)
	}

	spMirror(t, pool, spChild, "done", spParent, 2)
	spPass(t, pool, admission)

	assertRetroStarted(t, pool, spParent, "once Dispatch closed "+spChild)
	if got := gateNotices(t, pool, spParent, "retro-held"); len(got) != 1 {
		t.Fatalf("%s was told %d retro-held notices in all, want the one", spParent, len(got))
	}
}

func TestTheHeldRetroMemoryHoldsOnlyHeldParentsAndNoLateRead(t *testing.T) {
	t.Parallel()
	const kept, released, late = "LEGION-310", "LEGION-311", "LEGION-312"
	pool := migratedPool(t)
	admission := quiet(t, 2)
	read := retroHeldRead{moved: fixedNow, holds: record.RetroHolds{Open: []string{"LEGION-319"}}}
	remember := func(pass uint64, key string) {
		t.Helper()
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, _ pgx.Tx) error {
			admission.rememberHeldRetro(ctx, pass, key, read)
			return nil
		}); err != nil {
			t.Fatalf("commit the pass that read %s: %v", key, err)
		}
	}
	remembered := func() []string { return slices.Sorted(maps.Keys(admission.retroHeldReads)) }

	first := admission.forgetRetroHeldReads(map[string]record.RetroHolds{kept: read.holds, released: read.holds})
	remember(first, kept)
	remember(first, released)
	if got := remembered(); !slices.Equal(got, []string{kept, released}) {
		t.Fatalf("the first pass's commit left the reads of %v, want %s and %s", got, kept, released)
	}

	admission.forgetRetroHeldReads(map[string]record.RetroHolds{kept: read.holds, late: read.holds})
	remember(first, late)
	if got := remembered(); !slices.Equal(got, []string{kept}) {
		t.Fatalf("after the second pass and the first pass's late hook the memory holds the reads of %v, want %s alone: %s is held no longer, and the hook of %s ran after a later pass began",
			got, kept, released, late)
	}
}
