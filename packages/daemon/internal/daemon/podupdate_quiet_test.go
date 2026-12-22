package daemon

// A pod on an older image whose drift breaks nothing is marked at the daemon's start and replaced
// at a quiet moment, at an event of one of its claims (podupdatescheduling.go): no turn of the
// issue runs, every claim with a process in the pod reports nothing of its own running since its
// last turn began, and no machine is deciding. The replacement reads the workspace and saves
// nothing: a read that finds work origin does not hold keeps the pod. It goes through the round's
// own call (replaceForRound), on a goroutine of its own: its record, its last word under the pod's
// launch turn, and its finish. Only the test of two issues' quiet replacements runs the walk of the
// update rounds (reconcilePodUpdates), beside a replacement that waits. Every other kind of drift
// that drains waits for the pod to be next made.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// wiresQuietEvents gives the rig's supervision the quiet replacements' wake and has the store hand
// it each claim event, as the daemon's start does.
func (r *podUpdateRig) wiresQuietEvents() {
	r.s.quietWoken = make(chan struct{}, 1)
	r.st.TrackClaimEvents(r.s.claimEvent)
	r.t.Cleanup(func() { r.st.TrackClaimEvents(nil) })
}

// startsWithANewImage is the daemon's start writing a row for each issue with a live claim
// (startQuietReplacements) and its first pass over the rows due (passes).
func (r *podUpdateRig) startsWithANewImage() {
	r.t.Helper()
	if !r.s.startQuietReplacements(r.ctx) {
		r.t.Fatal("the start did not write its quiet replacement rows")
	}
	r.passes()
}

// passes is one pass of the quiet replacements over the rows due now (wakeDueQuiet), as the
// daemon's loop makes it once a claim event or a row's time wakes it, and the end of each
// replacement the pass started on a goroutine of its own (judgeQuietRow), its finish included.
func (r *podUpdateRig) passes() {
	r.t.Helper()
	r.s.wakeDueQuiet(r.ctx, nil)
	r.s.wg.Wait()
}

// quietRows is how many quiet replacement rows the rig's issue holds, and the due moment of the
// one it holds.
func (r *podUpdateRig) quietRows() (int, time.Time) {
	r.t.Helper()
	var rows int
	var due *time.Time
	if err := r.pool.QueryRow(r.ctx, `select count(*), max(due) from quiet_replacements where issue = $1`, podUpdateIssue).Scan(&rows, &due); err != nil {
		r.t.Fatalf("read the quiet replacement rows of %s: %v", podUpdateIssue, err)
	}
	if due == nil {
		return rows, time.Time{}
	}
	return rows, due.UTC()
}

// quietPod is the pod the rig's issue's quiet replacement row was judged on, "" where it has none.
func (r *podUpdateRig) quietPod() string {
	r.t.Helper()
	var pod string
	if err := r.pool.QueryRow(r.ctx, `select coalesce(max(pod), '') from quiet_replacements where issue = $1`, podUpdateIssue).Scan(&pod); err != nil {
		r.t.Fatalf("read the pod of %s's quiet replacement row: %v", podUpdateIssue, err)
	}
	return pod
}

// A row already judged on a pod keeps it through a relaunch of the issue's only claim: while the
// relaunch is held in its Resume, the claim records no pod and the Sandbox still has it, so the
// row stands a minute on with its pod. Once the claim is back in the pod and quiet, the pod is
// replaced.
func TestAJudgedQuietRowStandsThroughARelaunchAndThenReplaces(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	rig := quietRig(t, readyWorker(worker))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.startsWithANewImage()
	if pod := rig.quietPod(); pod != podUpdatePod {
		t.Fatalf("premise: the start's judgment left the row on pod %q, want %q", pod, podUpdatePod)
	}

	token := rig.tokens[worker]
	died := *rig.claimOf(worker).Locator
	conn := fake.NewConn()
	rig.conns.Register(token, conn)
	rig.workers[worker] = conn
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdatePod)})
	rig.launcherStarts(podUpdatePod)
	entered, release := make(chan struct{}), make(chan struct{})
	releaseMachine := sync.OnceFunc(func() { close(release) })
	rig.rt.HoldResume(func() {
		rig.rt.HoldResume(nil)
		close(entered)
		<-release
	})
	defer releaseMachine()
	handled := make(chan error, 1)
	go func() {
		m, _ := rig.sup.Machine(token)
		handled <- m.Handle(rig.ctx, supervise.RuntimeObservation{
			Observation: runtime.Observation{Locator: died, Kind: runtime.Gone, At: rig.clock.Now(), Detail: "the process ended"},
		})
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the implementer's relaunch never reached the Resume this test holds it in")
	}
	rig.passes()
	if rows, due := rig.quietRows(); rows != 1 || !due.Equal(rig.clock.Now().Add(orphanSweepInterval)) {
		t.Fatalf("mid-relaunch the issue holds %d rows due %s, want its one a minute on", rows, due)
	}
	if pod := rig.quietPod(); pod != podUpdatePod {
		t.Fatalf("mid-relaunch the row is on pod %q, want %q kept", pod, podUpdatePod)
	}
	releaseMachine()
	if err := <-handled; err != nil {
		t.Fatalf("the relaunch: %v", err)
	}
	rig.registerInto(worker, podUpdatePod)
	rig.reportsNothingRunning(worker)
	rig.passes()
	rig.wantReadThenReplaced("the pass after the relaunched worker reported nothing running")
}

// A row judged on a pod whose claims now record another pod is over: the pod went, and nothing is
// read or replaced.
func TestAQuietRowWhoseClaimsRecordAnotherPodIsDeleted(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	rig := quietRig(t, readyWorker(worker))
	rig.startsWithANewImage()
	if pod := rig.quietPod(); pod != podUpdatePod {
		t.Fatalf("premise: the start's judgment left the row on pod %q, want %q", pod, podUpdatePod)
	}
	rig.displacedInto(worker, podUpdateReplacementPod)
	rig.passes()
	if rows, _ := rig.quietRows(); rows != 0 {
		t.Fatalf("with the claim in another pod the issue holds %d rows, want none", rows)
	}
	rig.wantUntouched("a row whose pod went")
}

// An update round a claim records holds the quiet replacement: the round owns the pod, so a quiet
// pod on an older image is neither read nor replaced, and the row is judged again a minute on.
func TestAnUpdateRoundHoldsTheQuietReplacement(t *testing.T) {
	t.Parallel()
	inRound := readyWorker(claim.RoleImplementer)
	inRound.round, inRound.reasons = podUpdateRound, "image"
	rig := quietRig(t, inRound, readyWorker(claim.RoleTester))
	rig.startsWithANewImage()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.passes()
	rig.wantUntouched("a quiet pod whose implementer records an update round")
	if rows, due := rig.quietRows(); rows != 1 || !due.Equal(rig.clock.Now().Add(orphanSweepInterval)) {
		t.Fatalf("with a claim in an update round the issue holds %d rows due %s, want its one a minute on", rows, due)
	}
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

// quietCalls is the runtime calls a quiet replacement makes: the read of the workspace, and the
// replacement.
var quietCalls = []string{"WorkspaceWork", "ReplacePod"}

// wantReadThenReplaced holds the rig to one read of the issue's workspace followed by one
// replacement of the pod, and no ask queued: a quiet replacement asks no role anything.
func (r *podUpdateRig) wantReadThenReplaced(what string) {
	r.t.Helper()
	if got := r.methodsOf(quietCalls...); !slices.Equal(got, []string{"WorkspaceWork", "ReplacePod"}) {
		r.t.Fatalf("%s: the runtime was called %v, want one read of the workspace and one replacement of the pod", what, got)
	}
	if asks := r.asks(); len(asks) > 0 {
		r.t.Fatalf("%s: the replacement queued %d update asks, want none: %+v", what, len(asks), asks)
	}
}

// wantUntouched holds the rig to no read and no replacement.
func (r *podUpdateRig) wantUntouched(what string) {
	r.t.Helper()
	if got := r.methodsOf(quietCalls...); len(got) > 0 {
		r.t.Fatalf("%s: the runtime was called %v, want no read and no replacement", what, got)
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

// A refusal that time ends keeps the row and moves it a retry on: a pause holds the quiet pod at
// the start's pass and at each report's. Once the pause lifts, no claim writes again, and the row is
// not judged before its retry; at its retry the pod is replaced.
func TestARefusedQuietRowIsJudgedAgainARetryOn(t *testing.T) {
	t.Parallel()
	var paused atomic.Bool
	paused.Store(true)
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: func() (int64, bool) { return 1, paused.Load() }},
		readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.driftsBy(driftOf(runtime.DriftImage))
	rig.wiresQuietEvents()
	rig.startsWithANewImage()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.passes()
	rig.wantUntouched("a pass while a pause holds the quiet pod")
	if rows, due := rig.quietRows(); rows != 1 || !due.Equal(rig.clock.Now().Add(orphanSweepInterval)) {
		t.Fatalf("after a pause held the pod the issue holds %d rows due %s, want one due a retry on, %s", rows, due, rig.clock.Now().Add(orphanSweepInterval))
	}
	paused.Store(false)
	rig.passes()
	rig.wantUntouched("a pass before the row's retry")
	rig.clock.advance(orphanSweepInterval)
	rig.passes()
	rig.wantReadThenReplaced("the pass at the row's retry, with no claim write since the pause")
}

// A quiet replacement whose call took nothing tries again with no claim write: the call fails, the
// sweep's finish reads its act as not made and forgets its record, and the row's retry replaces
// the pod.
func TestAQuietReplacementWhoseCallTookNothingTriesAgain(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.startsWithANewImage()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.rt.FailReplacePod(errors.New("the cluster refused the suspension"))
	rig.passes()
	if got := rig.rt.CallsOf("ReplacePod"); len(got) != 1 {
		t.Fatalf("premise: the first pass called ReplacePod %d times, want once", len(got))
	}
	rig.rt.FailReplacePod(nil)
	rig.tick()
	if standing, err := rig.st.PodReplacements(rig.ctx, rig.s.plan.project); err != nil || len(standing) != 0 {
		t.Fatalf("premise: the sweep's finish left the records %+v (%v), want the failed call's forgotten", standing, err)
	}
	rig.clock.advance(orphanSweepInterval)
	rig.passes()
	if got := rig.rt.CallsOf("ReplacePod"); len(got) != 2 {
		t.Fatalf("the pass at the row's retry called ReplacePod %d times in all, want a second call with no claim write", len(got))
	}
}

// A relaunch clears a claim's locator for a while, so claims that record no pod are no evidence
// the pod went: while the Sandbox still has the pod, the row stands and is judged again a retry
// on. Once the Sandbox holds no pod, the row is deleted.
func TestAQuietRowStandsWhileTheSandboxStillHasThePod(t *testing.T) {
	t.Parallel()
	unplaced := podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, contract: api.DaemonAPIVersion()}
	rig := quietRig(t, unplaced)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.startsWithANewImage()
	if rows, due := rig.quietRows(); rows != 1 || !due.Equal(rig.clock.Now().Add(orphanSweepInterval)) {
		t.Fatalf("with claims that record no pod and a Sandbox that holds one, the issue holds %d rows due %s, want one due a retry on", rows, due)
	}
	rig.rt.ScriptIssuePod(podUpdateIssue, "")
	rig.clock.advance(orphanSweepInterval)
	rig.passes()
	if rows, _ := rig.quietRows(); rows != 0 {
		t.Fatalf("with a Sandbox that holds no pod the issue holds %d rows, want none", rows)
	}
}

// The scheduler initializes the quiet deadline rows and replaces the pod after the report
// that makes it quiet. Drive the real wake channel without calling a pass by hand.
func TestTheQuietLoopReplacesAPodAtTheEventThatMakesItQuiet(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	ctx, cancel := context.WithCancel(rig.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise))
	}()
	t.Cleanup(func() { cancel(); <-done; rig.s.wg.Wait() })
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	if !testwait.Holds(30*time.Second, 20*time.Millisecond, func() bool { return len(rig.rt.CallsOf("ReplacePod")) > 0 }) {
		t.Fatalf("the loop replaced nothing within 30 s of the report that made the pod quiet; the runtime was called %v", rig.methodsOf(quietCalls...))
	}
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
	for _, part := range []string{"found work that no branch or tag on origin holds", "After a role of this issue starts or runs a turn, the daemon reads the workspace again", "older image"} {
		if !strings.Contains(told[0], part) {
			t.Fatalf("the implementer's message of the kept pod is %q, want it to hold %q", told[0], part)
		}
	}
	if strings.Contains(told[0], "one hour") {
		t.Fatalf("the implementer's message of the kept pod is %q, which promises a read an hour on that no failed read gives it", told[0])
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

// A turn that starts while the workspace is read refuses the replacement at its last word, by the
// last word's turn check (turnsSince against read.at): the refusal names the role that started a
// turn after the read began. Where the turn still runs at the last word, the quiet reading
// (quietReading) would refuse the replacement too. Where the turn ends before the last word and its
// session reports nothing running, the claim is idle again and the pod reads as quiet, so the turn
// check alone refuses: a last word without it replaces the pod over work the read did not see.
// That case is the control of the turn check.
func TestATurnDuringTheReadRefusesTheQuietReplacement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ends bool
	}{
		{name: "the turn still runs at the last word"},
		{name: "the turn ended before the last word", ends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := quietRig(t)
			rig.startsWithANewImage()
			rig.reportsNothingRunning(claim.RoleImplementer)
			rig.reportsNothingRunning(claim.RoleTester)
			var between supervise.ClaimState
			rig.s.runtime = turnDuringRead{Runtime: rig.rt, during: func() {
				rig.clock.advance(time.Second)
				rig.envoyTurn(claim.RoleTester)
				if tc.ends {
					rig.clock.advance(time.Second)
					rig.handle(claim.RoleTester, supervise.StreamTurnEnd{Claim: rig.tokens[claim.RoleTester]})
					rig.reportsNothingRunning(claim.RoleTester)
				}
				between = rig.claimOf(claim.RoleTester).State
			}}
			rig.passes()
			if idle := between == supervise.StateIdle || between == supervise.StateReady; idle != tc.ends {
				t.Fatalf("the tester was %s before the last word, want it between turns = %t", between, tc.ends)
			}
			if replaced := rig.rt.CallsOf("ReplacePod"); len(replaced) != 0 {
				t.Fatalf("a turn that started during the read left the replacements %+v, want none", replaced)
			}
			if refused := rig.rt.CallsOf("ReplacePodNotDue"); len(refused) != 1 {
				t.Fatalf("the last word refused %d calls, want the one the turn made no longer due", len(refused))
			}
			rig.wantRefusedUnderTurn(quietNotDueLine, string(claim.RoleTester)+" started a turn after the read of the workspace")
		})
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

// The quiet replacements and the walk's openings share one limit: under
// pod_update_rounds_per_minute 1, a pass over two quiet pods on an older image replaces one and
// answers when the window frees the next; and where the walk opened a round inside the window, the
// pass replaces none.
func TestQuietReplacementsAreChargedToTheRoundsPerMinute(t *testing.T) {
	t.Parallel()
	for _, walkFirst := range []bool{false, true} {
		name := "two quiet pods"
		if walkFirst {
			name = "a round the walk opened, then two quiet pods"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			keys := []string{"LEGION-1", "LEGION-2"}
			rig := newLimitRig(t, keys...)
			rig.s.quietWoken = make(chan struct{}, 1)
			for _, key := range keys {
				rig.driftsBy(key, driftOf(runtime.DriftImage))
				c := rig.claimOf(key, claim.RoleArchitect)
				if known, err := rig.sup.store.PutClaimActivity(rig.ctx, c.Token, c.Generation, claim.SessionActivity{At: rig.clock.Now().UTC()}); err != nil || !known {
					t.Fatalf("report that nothing of %s's architect runs: known %v, %v", key, known, err)
				}
			}
			rig.s.cfg.PodUpdateRoundsPerMinute = new(1)
			now := rig.clock.Now()
			if walkFirst {
				rig.s.recordPodUpdateOpening(&podUpdateSweep{}, "LEGION-9", supervise.PodRound("pod-of-another-issue"), "image", now)
			}
			if !rig.s.startQuietReplacements(rig.ctx) {
				t.Fatal("the start did not write its quiet replacement rows")
			}
			next, ok := rig.s.wakeDueQuiet(rig.ctx, nil)
			rig.s.wg.Wait()
			want := 1
			if walkFirst {
				want = 0
			}
			if replaced := rig.rt.CallsOf("ReplacePod"); len(replaced) != want {
				t.Fatalf("the pass replaced %d pods, want %d under one opening a minute", len(replaced), want)
			}
			if frees := now.Add(podUpdateOpeningGap + time.Second); !ok || !next.Equal(frees) {
				t.Fatalf("the pass answered its next judgment at %s (%t), want the moment the window frees, %s", next, ok, frees)
			}
		})
	}
}

// heldReplaceRuntime is the fake runtime with the replacement of held's pod held, outside the
// fake's pod turn as the Sandbox runtime's wait for that turn is, until release closes.
type heldReplaceRuntime struct {
	*fake.Runtime
	held    claim.Token
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *heldReplaceRuntime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	if k.Claim == r.held {
		r.once.Do(func() { close(r.entered) })
		<-r.release
	}
	return r.Runtime.ReplacePod(ctx, k, due)
}

// One issue's quiet replacement holds back no other issue's: while the first issue's call waits
// for its pod's launch turn, the pass replaces the second issue's quiet pod, and a walk beside the
// waiting call leaves the first issue's record standing.
func TestAQuietReplacementHoldsBackNoOtherIssuesReplacement(t *testing.T) {
	t.Parallel()
	keys := []string{"LEGION-1", "LEGION-2"}
	rig := newLimitRig(t, keys...)
	rig.s.quietWoken = make(chan struct{}, 1)
	for _, key := range keys {
		rig.driftsBy(key, driftOf(runtime.DriftImage))
		c := rig.claimOf(key, claim.RoleArchitect)
		if known, err := rig.sup.store.PutClaimActivity(rig.ctx, c.Token, c.Generation, claim.SessionActivity{At: rig.clock.Now().UTC()}); err != nil || !known {
			t.Fatalf("report that nothing of %s's architect runs: known %v, %v", key, known, err)
		}
	}
	held := &heldReplaceRuntime{Runtime: rig.rt, held: rig.token(keys[0], claim.RoleArchitect),
		entered: make(chan struct{}), release: make(chan struct{})}
	rig.s.runtime = held
	if !rig.s.startQuietReplacements(rig.ctx) {
		t.Fatal("the start did not write its quiet replacement rows")
	}
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		rig.s.wakeDueQuiet(pg.Worker(rig.ctx, pg.ClassSupervise), nil)
	}()
	letGo := sync.OnceFunc(func() { close(held.release) })
	t.Cleanup(func() { letGo(); <-passed; rig.s.wg.Wait() })
	testwait.Receive(t, "the first issue's quiet replacement to reach its call", held.entered)
	testwait.Eventually(t, "the second issue's quiet pod to be replaced while the first issue's call waits", func() bool {
		return len(rig.replacementsOf(rig.pods[keys[1]])) == 1
	})
	rig.tick()
	standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(standing, func(r store.PodReplacement) bool { return r.Issue == keys[0] }) {
		t.Fatalf("the walk beside the first issue's waiting call left the records %+v, want that call's record standing", standing)
	}
}

// A read of the workspace that fails keeps the quiet pod and tells the architect, with the hour
// after which the daemon reads again.
func TestAFailedReadKeepsTheQuietPodAndTellsTheArchitect(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.rt.FailWorkspaceWork(podUpdateIssue, errors.New("the launcher could not reach the pod"))
	rig.startsWithANewImage()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.passes()
	if got := rig.methodsOf(quietCalls...); !slices.Equal(got, []string{"WorkspaceWork"}) {
		t.Fatalf("a quiet pod whose read failed called the runtime %v, want one read and no replacement", got)
	}
	notice := rig.keptNotice()
	for _, part := range []string{"The read failed", "the launcher could not reach the pod", "or one hour after this read"} {
		if !strings.Contains(notice, part) {
			t.Fatalf("the architect's notice of the kept pod is %q, want it to hold %q", notice, part)
		}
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
