package daemon

// A pod whose drift only drains (its image, among others) is replaced at a quiet moment: no turn
// of the issue runs, every claim with a process in the pod reports nothing of its own running
// since its last turn began, and no machine is deciding. Its workspace is saved first, through a
// role's shim, and the replacement goes through the round's own call (replaceForRound): its record,
// its last word under the pod's launch turn, and its finish. A save that fails keeps the pod.

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// quietRig is a rig of two ready workers of one pod drifted on its image alone, a kind that
// drains, with each worker's session reporting nothing of its own running unless quiet names a
// role whose report it leaves out.
func quietRig(t *testing.T, roles ...podUpdateRole) *podUpdateRig {
	t.Helper()
	if len(roles) == 0 {
		roles = []podUpdateRole{readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester)}
	}
	rig := newPodUpdateRig(t, roles...)
	rig.driftsBy(driftOf(runtime.DriftImage))
	return rig
}

// methodsOf is the method of each runtime call the rig's fake recorded that is one of methods, in
// the order the calls were made.
func (r *podUpdateRig) methodsOf(methods ...string) []string {
	var of []string
	for _, call := range r.rt.Calls() {
		if slices.Contains(methods, call.Method) {
			of = append(of, call.Method)
		}
	}
	return of
}

// wantSavedThenReplaced holds the rig to one save of the issue's workspace, through a claim with a
// process in the pod, followed by one replacement of the pod, with no round recorded on any claim
// and no ask queued: a quiet replacement asks no role anything.
func (r *podUpdateRig) wantSavedThenReplaced(what string) {
	r.t.Helper()
	got := r.methodsOf("SaveWorkspaceWork", "ReplacePod")
	if !slices.Equal(got, []string{"SaveWorkspaceWork", "ReplacePod"}) {
		r.t.Fatalf("%s: the runtime was called %v, want one save of the workspace and then one replacement of the pod", what, got)
	}
	saves := r.rt.CallsOf("SaveWorkspaceWork")
	if saves[0].Issue != podUpdateIssue || saves[0].Token != r.tokens[claim.RoleImplementer] && saves[0].Token != r.tokens[claim.RoleTester] {
		r.t.Fatalf("%s: the save went %+v, want the issue's save through a claim with a process in the pod", what, saves[0])
	}
	if asks := r.asks(); len(asks) > 0 {
		r.t.Fatalf("%s: the sweep queued %d update asks, want none: %+v", what, len(asks), asks)
	}
}

// wantUntouched holds the rig to no save and no replacement.
func (r *podUpdateRig) wantUntouched(what string) {
	r.t.Helper()
	if got := r.methodsOf("SaveWorkspaceWork", "ReplacePod"); len(got) > 0 {
		r.t.Fatalf("%s: the runtime was called %v, want no save and no replacement", what, got)
	}
}

// Once every worker of the pod is between turns and reports nothing of its own running, the
// sweep saves the workspace and replaces the pod, at once and with no ask.
func TestAQuietPodOnAnOlderImageIsSavedThenReplaced(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.sweepsSettled(1)
	rig.wantSavedThenReplaced("a sweep over a quiet pod drifted on its image")
}

// A turn that runs holds the replacement: nothing is saved and the pod stays, however many sweeps
// read it. Once the turn ends and its session reports nothing running, the next sweep saves the
// workspace and replaces the pod.
func TestADriftedPodWithARunningTurnIsReplacedOnlyOnceTheTurnEnds(t *testing.T) {
	t.Parallel()
	working := podUpdateRole{role: claim.RoleImplementer, state: supervise.StateWorking, session: true, inPod: true,
		contract: api.DaemonAPIVersion()}
	rig := quietRig(t, working, readyWorker(claim.RoleTester))
	rig.reportsNothingRunning(claim.RoleTester)
	rig.sweepsSettled(3)
	rig.wantUntouched("three sweeps while the implementer's turn runs")

	rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: rig.tokens[claim.RoleImplementer]})
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.sweepsSettled(1)
	rig.wantSavedThenReplaced("the sweep after the implementer's turn ended")
}

// A session that reports background work of its own running is a writer in the pod: nothing is
// saved and the pod stays while it reports so. A session that has sent no report since its last
// turn began holds it too, since that turn can have started work the report does not name. Once
// the report says nothing runs, the next sweep saves and replaces.
func TestADriftedPodWithABackgroundWriterIsReplacedOnlyOnceTheWriterStops(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.sweepsSettled(2)
	rig.wantUntouched("two sweeps while the implementer has sent no report")

	rig.reportsBackgroundWork(claim.RoleImplementer, "async-job")
	rig.sweepsSettled(2)
	rig.wantUntouched("two sweeps while the implementer reports an async job")

	rig.clock.advance(time.Minute)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.sweepsSettled(1)
	rig.wantSavedThenReplaced("the sweep after the implementer reported nothing running")
}

// A save that fails keeps the pod: the save is asked through each role in the pod, the pod is not
// replaced, and the sweeps after it ask no second save while no role of the issue has started or
// run a turn since.
func TestAFailedSaveKeepsTheDriftedPod(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.rt.FailSaveWorkspaceWork(podUpdateIssue, errors.New("the branch legion-saved/LEGION-1/legion-1 holds saved work no restore put back"))
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.sweepsSettled(1)
	first := rig.methodsOf("SaveWorkspaceWork", "ReplacePod")
	if len(first) == 0 || slices.Contains(first, "ReplacePod") {
		t.Fatalf("a sweep over a quiet drifted pod whose save fails called the runtime %v, want a save and no replacement", first)
	}
	rig.sweepsSettled(2)
	if got := rig.methodsOf("SaveWorkspaceWork", "ReplacePod"); !slices.Equal(got, first) {
		t.Fatalf("the two sweeps after a failed save called the runtime %v in all, want %v: the keep holds the next save back", got, first)
	}
}

// A save that pushed work marks the issue's current generation as the one whose saved work its
// next launch restores (record.Issue.SavedWorkGeneration, runtime.SpawnSpec.RestoreSavedWork), so
// the roles started in the pod that replaces this one stand on the work they left.
func TestAQuietReplacementThatSavedWorkHasItRestoredInTheNextPod(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.rt.ScriptSavedWork(podUpdateIssue, []shimwire.SavedRef{{Ref: "refs/heads/legion-saved/" + podUpdateIssue + "/legion-1",
		Commit: "0123456789abcdef0123456789abcdef01234567"}})
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.sweepsSettled(1)
	rig.wantSavedThenReplaced("a sweep over a quiet pod whose save pushed work")
	var generation int64
	if err := rig.pool.QueryRow(rig.ctx, `select saved_work_generation from issues where key = $1`, podUpdateIssue).Scan(&generation); err != nil {
		t.Fatalf("read the saved work generation of %s: %v", podUpdateIssue, err)
	}
	if generation != 1 {
		t.Fatalf("after a save that pushed work the issue's saved work generation is %d, want 1, the generation its next launch restores", generation)
	}
}
