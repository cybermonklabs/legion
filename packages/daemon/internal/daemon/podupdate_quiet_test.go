package daemon

// A pod on an older image whose drift breaks nothing is marked at the daemon's start and replaced
// at a quiet moment, at an event of one of its claims (podquiet.go): no turn of the issue runs,
// every claim with a process in the pod reports nothing of its own running since its last turn
// began, and no machine is deciding. The replacement reads the workspace and saves nothing: a read
// that finds work origin does not hold keeps the pod. It goes through the round's own call
// (replaceForRound): its record, its last word under the pod's launch turn, and its finish. No
// test here runs the minute walk (reconcilePodUpdates). Every other kind of drift that drains waits
// for the pod to be next made.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// quietRig is a rig of two ready workers of one pod drifted on its image alone, a kind that
// drains, whose store hands each committed write of a claim to the quiet replacements
// (claimEvent), as the daemon's start wires it.
func quietRig(t *testing.T, roles ...podUpdateRole) *podUpdateRig {
	t.Helper()
	if len(roles) == 0 {
		roles = []podUpdateRole{readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester)}
	}
	rig := newPodUpdateRig(t, roles...)
	rig.driftsBy(driftOf(runtime.DriftImage))
	rig.wiresQuietEvents()
	return rig
}

// wiresQuietEvents gives the rig's supervision the quiet replacements and has the store hand them
// each claim event, as the daemon's start does.
func (r *podUpdateRig) wiresQuietEvents() {
	r.s.quiet = newQuietMarks()
	r.st.TrackClaimEvents(r.s.claimEvent)
	r.t.Cleanup(func() { r.st.TrackClaimEvents(nil) })
}

// startsWithANewImage is the daemon's start marking the pods on an older image (markOldImagePods)
// and its first pass over them.
func (r *podUpdateRig) startsWithANewImage() {
	r.t.Helper()
	r.s.markOldImagePods(r.ctx)
	r.s.replaceMarkedPods(r.ctx)
}

// passes is one pass of the quiet replacements over the issues the events since the last named
// (replaceMarkedPods), as the daemon's loop makes it once a claim event wakes it.
func (r *podUpdateRig) passes() {
	r.t.Helper()
	r.s.replaceMarkedPods(r.ctx)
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

// quietCalls is the runtime calls a quiet replacement makes: a save (which it never makes), the
// read of the workspace, and the replacement.
var quietCalls = []string{"SaveWorkspaceWork", "WorkspaceWork", "ReplacePod"}

// wantReadThenReplaced holds the rig to one read of the issue's workspace followed by one
// replacement of the pod, no save, and no ask queued: a quiet replacement asks no role anything.
func (r *podUpdateRig) wantReadThenReplaced(what string) {
	r.t.Helper()
	if got := r.methodsOf(quietCalls...); !slices.Equal(got, []string{"WorkspaceWork", "ReplacePod"}) {
		r.t.Fatalf("%s: the runtime was called %v, want one read of the workspace, no save, and one replacement of the pod", what, got)
	}
	if asks := r.asks(); len(asks) > 0 {
		r.t.Fatalf("%s: the replacement queued %d update asks, want none: %+v", what, len(asks), asks)
	}
}

// wantUntouched holds the rig to no read, no save and no replacement.
func (r *podUpdateRig) wantUntouched(what string) {
	r.t.Helper()
	if got := r.methodsOf(quietCalls...); len(got) > 0 {
		r.t.Fatalf("%s: the runtime was called %v, want no read, no save and no replacement", what, got)
	}
}

// keptNotice is the body of the one workspace-kept notice the rig's issue's outbox holds.
func (r *podUpdateRig) keptNotice() string {
	r.t.Helper()
	var reason string
	if err := r.pool.QueryRow(r.ctx, `select coalesce(payload->>'reason', '') from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'workspace-kept'`,
		podUpdateIssue).Scan(&reason); err != nil {
		r.t.Fatalf("read the workspace-kept notice of %s: %v", podUpdateIssue, err)
	}
	return reason
}

// The start marks the pod, which is not quiet yet: neither worker has reported since its last
// turn. Each report is an event of its claim; the pass after the first leaves the pod, since the
// tester still has not reported, and the pass after the second reads the workspace, saves nothing
// and replaces the pod. No minute walk runs.
func TestAPodTheStartMarkedIsReplacedAtItsLastQuietEvent(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.startsWithANewImage()
	rig.wantUntouched("the start's pass over a pod whose workers have not reported")
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.passes()
	rig.wantUntouched("the pass after the implementer's report, the tester's still missing")
	rig.reportsNothingRunning(claim.RoleTester)
	rig.passes()
	rig.wantReadThenReplaced("the pass after the tester's report")
}

// A pass names only the issues an event named: with no claim event after the start, a pod that
// grows quiet without a write of any claim is not read again, and the first event replaces it.
func TestAQuietPassReadsOnlyTheIssuesAnEventNamed(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.startsWithANewImage()
	rig.passes()
	rig.wantUntouched("a pass no event named the issue for")
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.passes()
	rig.wantReadThenReplaced("the pass after the two reports")
}

// A pod whose image drifted only after the daemon's start is not marked: a new image reaches the
// daemon only with its start, so nothing replaces such a pod at a quiet moment.
func TestAPodOnTheStartsOwnImageIsNotMarked(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.wiresQuietEvents()
	rig.startsWithANewImage()
	rig.driftsBy(driftOf(runtime.DriftImage))
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.passes()
	rig.wantUntouched("a quiet pod the start did not mark")
}

// A quiet pod whose drift is of a kind that drains other than its image is not marked: only a new
// image is what the quiet replacement brings a running pod. Each such kind is iterated as data
// (kindsThat), so a mark of any one of them fails here for that kind.
func TestAQuietPodDriftedOnAnotherKindIsNotReplaced(t *testing.T) {
	t.Parallel()
	for _, kind := range kindsThat(true) {
		if kind == runtime.DriftImage {
			continue
		}
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.driftsBy(driftOf(kind))
			rig.wiresQuietEvents()
			rig.startsWithANewImage()
			rig.reportsNothingRunning(claim.RoleImplementer)
			rig.reportsNothingRunning(claim.RoleTester)
			rig.passes()
			rig.wantUntouched("a quiet pod drifted on " + string(kind))
			rig.wantNoRound("a quiet pod drifted on " + string(kind))
		})
	}
}

// A turn that runs holds the replacement, however many events come. Once the turn ends and its
// session reports nothing running, the next pass replaces the pod.
func TestADriftedPodWithARunningTurnIsReplacedOnlyOnceTheTurnEnds(t *testing.T) {
	t.Parallel()
	working := podUpdateRole{role: claim.RoleImplementer, state: supervise.StateWorking, session: true, inPod: true,
		contract: api.DaemonAPIVersion()}
	rig := quietRig(t, working, readyWorker(claim.RoleTester))
	rig.startsWithANewImage()
	rig.reportsNothingRunning(claim.RoleTester)
	rig.passes()
	rig.wantUntouched("a pass while the implementer's turn runs")

	rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: rig.tokens[claim.RoleImplementer]})
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.passes()
	rig.wantReadThenReplaced("the pass after the implementer's turn ended")
}

// A session that reports background work of its own running is a writer in the pod: the pod
// stays while it reports so. Once the report says nothing runs, the next pass replaces the pod.
func TestADriftedPodWithABackgroundWriterIsReplacedOnlyOnceTheWriterStops(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.startsWithANewImage()
	rig.reportsNothingRunning(claim.RoleTester)
	rig.reportsBackgroundWork(claim.RoleImplementer, "async-job")
	rig.passes()
	rig.wantUntouched("a pass while the implementer reports an async job")

	rig.clock.advance(time.Minute)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.passes()
	rig.wantReadThenReplaced("the pass after the implementer reported nothing running")
}

// The replacement saves nothing: each role pushes its own work at the end of its turn. A read
// that finds work origin does not hold keeps the pod and asks the worker of its open step to push
// what the read found; the events after it read nothing while no role of the issue has started or
// run a turn since.
func TestAReadThatFindsUnpushedWorkKeepsTheQuietPod(t *testing.T) {
	t.Parallel()
	rig := quietRig(t, silentWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.assigns(claim.RoleImplementer, silenceEntry)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: "0123456789abcdef", Changed: true})
	rig.startsWithANewImage()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.passes()
	if got := rig.methodsOf(quietCalls...); !slices.Equal(got, []string{"WorkspaceWork"}) {
		t.Fatalf("a quiet pod whose read found unpushed work called the runtime %v, want one read, no save and no replacement", got)
	}
	told := rig.roleMessagesTo(claim.RoleImplementer)
	if len(told) != 1 {
		t.Fatalf("the keep told the implementer %d messages, want the one that asks it to push: %+v", len(told), told)
	}
	for _, part := range []string{"found work that no branch or tag on origin holds", "starts or runs a turn, or one hour after this read", "older image"} {
		if !strings.Contains(told[0], part) {
			t.Fatalf("the implementer's message of the kept pod is %q, want it to hold %q", told[0], part)
		}
	}
	if strings.Contains(told[0], "round") {
		t.Fatalf("the implementer's message of the kept pod is %q, which names a round no claim was in", told[0])
	}
	rig.reportsNothingRunning(claim.RoleTester)
	rig.passes()
	if got := rig.methodsOf(quietCalls...); !slices.Equal(got, []string{"WorkspaceWork"}) {
		t.Fatalf("an event after the keep called the runtime %v in all, want the one read: the keep holds the next read back", got)
	}
}

// turnDuringRead is the rig's runtime with a turn of a role started while the read of the
// workspace runs: during runs once the fake has answered the read, before the read returns.
type turnDuringRead struct {
	*fake.Runtime
	during func()
}

func (r turnDuringRead) WorkspaceWork(ctx context.Context, issue string, token claim.Token, mergedHeads []string) (runtime.WorkspaceWork, error) {
	work, err := r.Runtime.WorkspaceWork(ctx, issue, token, mergedHeads)
	r.during()
	return work, err
}

// A turn that starts while the workspace is read refuses the replacement at its last word.
func TestATurnDuringTheReadRefusesTheQuietReplacement(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.startsWithANewImage()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.s.runtime = turnDuringRead{Runtime: rig.rt, during: func() {
		rig.clock.advance(time.Second)
		rig.envoyTurn(claim.RoleTester)
	}}
	rig.passes()
	if replaced := rig.rt.CallsOf("ReplacePod"); len(replaced) != 0 {
		t.Fatalf("a turn that started during the read left the replacements %+v, want none", replaced)
	}
	if refused := rig.rt.CallsOf("ReplacePodNotDue"); len(refused) != 1 {
		t.Fatalf("the last word refused %d calls, want the one the turn made no longer due", len(refused))
	}
}

// A project's pause holds a quiet pod: nothing is read or replaced while the pause stands.
func TestAPauseHoldsTheQuietReplacement(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: func() (int64, bool) { return 1, true }},
		readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.driftsBy(driftOf(runtime.DriftImage))
	rig.wiresQuietEvents()
	rig.startsWithANewImage()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.passes()
	rig.wantUntouched("a quiet pod of a paused project")
}

// Each quiet replacement takes one of the minute's replacements: under pod_update_rounds_per_minute
// 1, a pass over two quiet pods on an older image replaces one, and answers how long until the
// minute frees the next.
func TestQuietReplacementsAreChargedToTheRoundsPerMinute(t *testing.T) {
	t.Parallel()
	keys := []string{"LEGION-1", "LEGION-2"}
	rig := newLimitRig(t, keys...)
	rig.s.quiet = newQuietMarks()
	for _, key := range keys {
		rig.driftsBy(key, driftOf(runtime.DriftImage))
		c := rig.claimOf(key, claim.RoleArchitect)
		if known, err := rig.sup.store.PutClaimActivity(rig.ctx, c.Token, c.Generation, claim.SessionActivity{At: rig.clock.Now().UTC()}); err != nil || !known {
			t.Fatalf("report that nothing of %s's architect runs: known %v, %v", key, known, err)
		}
	}
	rig.s.cfg.PodUpdateRoundsPerMinute = new(1)
	rig.s.markOldImagePods(rig.ctx)
	wait := rig.s.replaceMarkedPods(rig.ctx)
	if replaced := rig.rt.CallsOf("ReplacePod"); len(replaced) != 1 {
		t.Fatalf("a pass over two quiet pods under one replacement a minute replaced %d pods, want one", len(replaced))
	}
	if wait <= 0 || wait > time.Minute {
		t.Fatalf("the pass answered a wait of %s, want the rest of the minute", wait)
	}
}

// A quiet replacement whose record stands holds its issue: while the record stands, the events
// after it read nothing and replace nothing again.
func TestAStandingQuietReplacementRecordHoldsItsIssue(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.startsWithANewImage()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.rt.FailReplacePod(errors.New("the cluster refused the suspension"))
	rig.passes()
	want := []string{"WorkspaceWork", "ReplacePod"}
	if got := rig.methodsOf(quietCalls...); !slices.Equal(got, want) {
		t.Fatalf("premise: the first pass called the runtime %v, want %v, the replacement call failing", got, want)
	}
	rig.rt.FailReplacePod(nil)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.passes()
	if got := rig.methodsOf(quietCalls...); !slices.Equal(got, want) {
		t.Fatalf("a pass while the quiet replacement's record stands called the runtime %v in all, want nothing after %v", got, want)
	}
}

// A quiet replacement whose call finds the pod gone before it asks its last word replaced nothing:
// the log says the pod was gone, not that it was replaced.
func TestAQuietReplacementThatFindsThePodGoneSaysSo(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.startsWithANewImage()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.rt.FindNoPodToReplace(true)
	rig.passes()
	if gone := rig.rt.CallsOf("ReplacePodNoPod"); len(gone) != 1 {
		t.Fatalf("premise: the pass's call found the pod gone %d times, want once", len(gone))
	}
	if logs := rig.logs.String(); !strings.Contains(logs, quietGoneLine) || strings.Contains(logs, quietReplacedLine) {
		t.Fatalf("the pass logged %q, want the line that the pod was gone and not the line that it was replaced", logs)
	}
}
