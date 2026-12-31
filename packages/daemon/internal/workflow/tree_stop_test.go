package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestABacklogOfTheRootStopsTheCheckerOfItsVerifyingChild(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	takeMergeAndOpenCheck(t, rig, waitChild, waitChildNumber, waitChildMerge, headTwo)
	if check := rig.check(waitChild); !check.Open() {
		t.Fatalf("the child's check after its first read = %+v, want it open", check)
	}
	if got := rig.issue(waitChild).Phase; got != phase.Verifying {
		t.Fatalf("the child before the stop stands in %s, want verifying: merged, still open", got)
	}
	checker := waitChild + "/" + string(claim.RoleTester)
	if got := superviseRequests(t, rig.pool, "start")[checker]; got == 0 {
		t.Fatalf("start rows of the child's checker before the stop = %d, want its look started", got)
	}
	before := checkerStops(t, rig.pool, waitChild)

	rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U", PersonActor: "smoke", StatusChanged: true})

	if got := checkerStops(t, rig.pool, waitChild); got <= before {
		t.Fatalf("releasing session ends of the verifying child's checker after the root's backlog = %d, want more than %d: a stop reaches every open descendant's local work", got, before)
	}
}

func TestABacklogOfAVerifyingRootStopsItsOwnChecker(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	takeMergeAndOpenCheck(t, rig, waitRoot, waitRootNumber, waitRootMerge, headOne)
	if check := rig.check(waitRoot); !check.Open() {
		t.Fatalf("the root's check after its first read = %+v, want it open", check)
	}
	if got := rig.issue(waitRoot).Phase; got != phase.Verifying {
		t.Fatalf("the root before the stop stands in %s, want verifying", got)
	}
	checker := waitRoot + "/" + string(claim.RoleTester)
	if got := superviseRequests(t, rig.pool, "start")[checker]; got == 0 {
		t.Fatalf("start rows of the root's checker before the stop = %d, want its look started", got)
	}
	before := checkerStops(t, rig.pool, waitRoot)

	rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U", PersonActor: "smoke", StatusChanged: true})

	if got := checkerStops(t, rig.pool, waitRoot); got <= before {
		t.Fatalf("releasing session ends of the verifying root's own checker after a person's backlog = %d, want more than %d: a stop reaches the issue's own local work", got, before)
	}
}

func TestABacklogOfTheRootKeepsTheCheckerOfItsClosedChild(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	if child := storedIssue(t, rig.pool, "LEGION-209"); child.Phase != phase.Done {
		t.Fatalf("the child before the stop stands in %s, want done: closed, its production check open", child.Phase)
	}
	checker := "LEGION-209/" + string(claim.RoleTester)
	if got := superviseRequests(t, rig.pool, "start")[checker]; got == 0 {
		t.Fatalf("start rows of the closed child's checker before the stop = %d, want its look started", got)
	}

	rig.apply("parked", intake.DispatchIssue{Key: "LEGION-208", Seq: 3, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"})

	if root := storedIssue(t, rig.pool, "LEGION-208"); root.Phase != phase.Done || !root.Lingers() {
		t.Fatalf("the root after its backlog stands in %s, lingering %t, want it done and lingering: the case's premise is a stop of the tree", root.Phase, root.Lingers())
	}
	if got := superviseRequests(t, rig.pool, "end_session")[checker]; got != 0 {
		t.Fatalf("session ends of the closed child's checker after the root's backlog = %d, want none: a closed child's production check is its own and goes on", got)
	}
	if check := productionCheck(t, rig.pool, "LEGION-209"); check == nil || !check.Open() {
		t.Fatalf("the closed child's check after the root's backlog = %+v, want it still open", check)
	}
}

// checkerStops counts the session ends of issue's checking role that release its process: the
// form the stop of a tree takes for each member's claims it does not keep.
func checkerStops(t *testing.T, pool *pgxpool.Pool, issue string) int {
	t.Helper()
	stops := 0
	for _, row := range superviseRowsOf(t, pool, issue, "end_session") {
		if row.Role == claim.RoleTester && row.Release {
			stops++
		}
	}
	return stops
}
