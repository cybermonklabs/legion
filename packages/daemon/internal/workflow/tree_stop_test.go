package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestABacklogOfTheRootStopsTheCheckerOfItsVerifyingChild(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	rig.mergeChild()
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-after", waitChildMerge)))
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
	before := superviseRequests(t, rig.pool, "suspend")[checker]

	rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"})

	if got := superviseRequests(t, rig.pool, "suspend")[checker]; got <= before {
		t.Fatalf("suspend rows of the verifying child's checker after the root's backlog = %d, want more than %d: a stop reaches every open descendant's local work", got, before)
	}
}

func TestABacklogOfAVerifyingRootStopsItsOwnChecker(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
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
	before := superviseRequests(t, rig.pool, "suspend")[checker]

	rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"})

	if got := rig.issue(waitRoot).Status; got != "backlog" {
		t.Fatalf("the root's status after the person's backlog = %q, want backlog", got)
	}
	if got := superviseRequests(t, rig.pool, "suspend")[checker]; got <= before {
		t.Fatalf("suspend rows of the verifying root's own checker after a person's backlog = %d, want more than %d: a stop reaches the issue's own local work", got, before)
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

	if got := superviseRequests(t, rig.pool, "suspend")[checker]; got != 0 {
		t.Fatalf("suspend rows of the closed child's checker after the root's backlog = %d, want none: a closed child's production check is its own and goes on", got)
	}
	if check := productionCheck(t, rig.pool, "LEGION-209"); check == nil || !check.Open() {
		t.Fatalf("the closed child's check after the root's backlog = %+v, want it still open", check)
	}
}
