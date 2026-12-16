package daemon

// A pod on an older image whose drift breaks nothing is replaced at a quiet moment: no turn of the
// issue runs, every claim with a process in the pod reports nothing of its own running since its
// last turn began, and no machine is deciding. Its workspace is saved first, through a role's
// shim, or through the pod's launcher where no role process runs, and the replacement goes through
// the round's own call (replaceForRound): its record, its last word under the pod's launch turn,
// and its finish. A save that fails keeps the pod. Every other kind of drift that drains waits for
// the pod to be next made.

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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
	if saves[0].Issue != podUpdateIssue || !slices.Contains(slices.Collect(maps.Values(r.tokens)), saves[0].Token) {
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

// A quiet pod whose drift is of a kind that drains other than its image is not replaced: only a
// new image is what the quiet replacement brings a running pod. Each such kind is iterated as data
// (kindsThat), so a trigger that replaces the pod for any one of them fails here for that kind.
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
			rig.reportsNothingRunning(claim.RoleImplementer)
			rig.reportsNothingRunning(claim.RoleTester)
			rig.sweepsSettled(2)
			rig.wantUntouched("two sweeps over a quiet pod drifted on " + string(kind))
			rig.wantNoRound("two sweeps over a quiet pod drifted on " + string(kind))
		})
	}
}

// The reviewer works in the issue workspace as every other role does, so a pod whose one process
// is the reviewer's is saved through the reviewer's shim and replaced.
func TestAQuietPodWhoseOnlyProcessIsTheReviewersIsSavedThroughIt(t *testing.T) {
	t.Parallel()
	rig := quietRig(t, readyWorker(claim.RoleReviewer))
	rig.reportsNothingRunning(claim.RoleReviewer)
	rig.sweepsSettled(1)
	rig.wantSavedThenReplaced("a sweep over a quiet pod whose one process is the reviewer's")
	if saved := rig.rt.CallsOf("SaveWorkspaceWork")[0].Token; saved != rig.tokens[claim.RoleReviewer] {
		t.Fatalf("the save went through %s, want the reviewer's claim %s", saved, rig.tokens[claim.RoleReviewer])
	}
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

// A save that fails keeps the pod: the save is asked through each role in the pod, in token order,
// the pod is not replaced, the architect is told what the save hit and when the daemon saves again,
// and the sweeps after it ask no second save while no role of the issue has started or run a turn
// since.
func TestAFailedSaveKeepsTheDriftedPod(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.rt.FailSaveWorkspaceWork(podUpdateIssue, errors.New("the branch legion-saved/LEGION-1/legion-1 holds saved work no restore put back"))
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.sweepsSettled(1)
	first := rig.methodsOf("SaveWorkspaceWork", "ReplacePod")
	if slices.Contains(first, "ReplacePod") {
		t.Fatalf("a sweep over a quiet drifted pod whose save fails called the runtime %v, want no replacement", first)
	}
	var asked []claim.Token
	for _, call := range rig.rt.CallsOf("SaveWorkspaceWork") {
		asked = append(asked, call.Token)
	}
	want := []claim.Token{rig.tokens[claim.RoleImplementer], rig.tokens[claim.RoleTester]}
	slices.Sort(want)
	if !slices.Equal(asked, want) {
		t.Fatalf("the failed save asked %v, want each role of the pod once in token order, %v", asked, want)
	}
	notice := rig.keptNotice()
	for _, part := range []string{"that save failed", "holds saved work no restore put back", "starts or runs a turn, or one hour after this failure"} {
		if !strings.Contains(notice, part) {
			t.Fatalf("the architect's notice of the failed save is %q, want it to hold %q", notice, part)
		}
	}
	if strings.Contains(notice, "round") {
		t.Fatalf("the architect's notice of the failed save is %q, which names a round no claim was in", notice)
	}
	rig.sweepsSettled(2)
	if got := rig.methodsOf("SaveWorkspaceWork", "ReplacePod"); !slices.Equal(got, first) {
		t.Fatalf("the two sweeps after a failed save called the runtime %v in all, want %v: the keep holds the next save back", got, first)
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

// savedWorkGeneration is the generation the issue's record marks as restoring saved work.
func (r *podUpdateRig) savedWorkGeneration() int64 {
	r.t.Helper()
	var generation int64
	if err := r.pool.QueryRow(r.ctx, `select saved_work_generation from issues where key = $1`, podUpdateIssue).Scan(&generation); err != nil {
		r.t.Fatalf("read the saved work generation of %s: %v", podUpdateIssue, err)
	}
	return generation
}

// recordDeletes has the rig's supervision record each saved branch it deletes
// (supervision.deleteSavedRefs) in place of GitHub's delete.
func (r *podUpdateRig) recordDeletes() *[]string {
	var deleted []string
	r.s.deleteSavedRefs = func(_ context.Context, _ string, refs []string) error {
		deleted = append(deleted, refs...)
		return nil
	}
	return &deleted
}

// savedRef is the one saved branch the quiet tests script a save to push.
var savedRef = shimwire.SavedRef{Ref: "refs/heads/legion-saved/" + podUpdateIssue + "/legion-1", Commit: "0123456789abcdef0123456789abcdef01234567"}

// turnDuringSave is the rig's runtime with a turn of a role started while the save runs: during
// runs once the fake has answered the save, before the save returns to the sweep.
type turnDuringSave struct {
	*fake.Runtime
	during func()
}

func (r turnDuringSave) SaveWorkspaceWork(ctx context.Context, issue string, token claim.Token, mergedHeads []string) (runtime.SavedWork, error) {
	saved, err := r.Runtime.SaveWorkspaceWork(ctx, issue, token, mergedHeads)
	r.during()
	return saved, err
}

// A turn that starts while the save runs refuses the replacement at its last word: nothing is
// replaced, the issue's record keeps no mark that would restore the save at a later launch, and the
// branch the save pushed is deleted. The control is the same save with no turn, which marks and
// deletes nothing (TestAQuietReplacementThatSavedWorkHasItRestoredInTheNextPod).
func TestATurnDuringTheSaveLeavesNoMarkAndNoSavedBranch(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.rt.ScriptSavedWork(podUpdateIssue, []shimwire.SavedRef{savedRef})
	deleted := rig.recordDeletes()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.s.runtime = turnDuringSave{Runtime: rig.rt, during: func() {
		rig.clock.advance(time.Second)
		rig.envoyTurn(claim.RoleTester)
	}}
	rig.tick()
	if replaced := rig.replacements(); len(replaced) != 0 {
		t.Fatalf("a turn that started during the save left the replacements %+v, want none", replaced)
	}
	if generation := rig.savedWorkGeneration(); generation != 0 {
		t.Fatalf("a refused quiet replacement left the saved work generation %d, want no mark", generation)
	}
	if !slices.Equal(*deleted, []string{savedRef.Ref}) {
		t.Fatalf("a refused quiet replacement deleted the branches %v, want the one its save pushed, %s", *deleted, savedRef.Ref)
	}
}

// The reviewer's shim is asked last: beside the tester, whose token sorts after the reviewer's
// (…-reviewer before …-tester), the save goes through the tester's shim. Token order alone would
// pick the reviewer, so only the reviewer-last rule passes this.
func TestTheQuietSaveAsksTheReviewerAfterAnotherRole(t *testing.T) {
	t.Parallel()
	rig := quietRig(t, readyWorker(claim.RoleReviewer), readyWorker(claim.RoleTester))
	if reviewer, tester := rig.tokens[claim.RoleReviewer], rig.tokens[claim.RoleTester]; reviewer >= tester {
		t.Fatalf("premise: the reviewer's token %s sorts after the tester's %s", reviewer, tester)
	}
	rig.reportsNothingRunning(claim.RoleReviewer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.sweepsSettled(1)
	rig.wantSavedThenReplaced("a sweep over a quiet pod of the reviewer and the tester")
	if saved := rig.rt.CallsOf("SaveWorkspaceWork")[0].Token; saved != rig.tokens[claim.RoleTester] {
		t.Fatalf("the save went through %s, want the tester's claim %s before the reviewer's", saved, rig.tokens[claim.RoleTester])
	}
}

// A project's pause holds a quiet pod: nothing is saved or replaced while the pause stands.
func TestAPauseHoldsTheQuietReplacement(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: func() (int64, bool) { return 1, true }},
		readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.driftsBy(driftOf(runtime.DriftImage))
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.sweepsSettled(2)
	rig.wantUntouched("two sweeps over a quiet pod of a paused project")
}

// A reading whose repository record could not be read decides nothing: the issue may have left the
// pod's repository, so the pod is neither saved nor replaced.
func TestAnUnreadRepositoryRecordHoldsTheQuietReplacement(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.s.plan.recordedRepository = func(context.Context, string) (string, error) {
		return "", errors.New("the store did not answer")
	}
	rig.sweepsSettled(2)
	rig.wantUntouched("two sweeps whose read of the issue's repository failed")
}

// Each quiet replacement takes one of the sweep's openings: under pod_update_rounds_per_minute 1,
// a sweep over two quiet pods on an older image replaces one.
func TestQuietReplacementsAreChargedToTheRoundsPerMinute(t *testing.T) {
	t.Parallel()
	keys := []string{"LEGION-1", "LEGION-2"}
	rig := newLimitRig(t, keys...)
	for _, key := range keys {
		rig.driftsBy(key, driftOf(runtime.DriftImage))
		c := rig.claimOf(key, claim.RoleArchitect)
		if known, err := rig.sup.store.PutClaimActivity(rig.ctx, c.Token, c.Generation, claim.SessionActivity{At: rig.clock.Now().UTC()}); err != nil || !known {
			t.Fatalf("report that nothing of %s's architect runs: known %v, %v", key, known, err)
		}
	}
	rig.s.cfg.PodUpdateRoundsPerMinute = new(1)
	rig.tick()
	if replaced := rig.rt.CallsOf("ReplacePod"); len(replaced) != 1 {
		t.Fatalf("a sweep over two quiet pods under one opening a minute replaced %d pods, want one", len(replaced))
	}
}

// A save that pushed work marks the issue's current generation as the one whose saved work its
// next launch restores (record.Issue.SavedWorkGeneration), so the role started in the pod that
// replaces this one is launched to stand on the work it left (runtime.SpawnSpec.RestoreSavedWork),
// and no branch the save pushed is deleted.
func TestAQuietReplacementThatSavedWorkHasItRestoredInTheNextPod(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.rt.ScriptSavedWork(podUpdateIssue, []shimwire.SavedRef{savedRef})
	deleted := rig.recordDeletes()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.sweepsSettled(1)
	rig.wantSavedThenReplaced("a sweep over a quiet pod whose save pushed work")
	if generation := rig.savedWorkGeneration(); generation != 1 {
		t.Fatalf("after a save that pushed work the issue's saved work generation is %d, want 1, the generation its next launch restores", generation)
	}
	if len(*deleted) != 0 {
		t.Fatalf("a quiet replacement that took the pod deleted the saved branches %v, which the next pod's launches restore", *deleted)
	}
	rig.displacedInto(claim.RoleImplementer, podUpdateReplacementPod)
	if launch := lastLaunch(t, rig.rt, rig.tokens[claim.RoleImplementer]); !launch.RestoreSavedWork {
		t.Fatalf("the implementer's launch into the pod that replaced the saved one is %+v, want it to restore the saved work", launch)
	}
}

// busyActs is the rig's runtime with the pod's launch turn held by another act, so each read of a
// recorded act answers runtime.ErrTurnBusy.
type busyActs struct{ *fake.Runtime }

func (busyActs) ReadAct(context.Context, string, runtime.RecordedAct, func(context.Context, runtime.ActState) error) error {
	return runtime.ErrTurnBusy
}

// A quiet replacement whose record stands holds its issue: while the read of its act cannot be
// made, the sweeps after it save nothing and replace nothing again. Read as a round's record, whose
// round no claim records, the record would hold nothing, and each later sweep would save again.
func TestAStandingQuietReplacementRecordHoldsItsIssue(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.rt.FailReplacePod(errors.New("the cluster refused the suspension"))
	rig.sweepsSettled(1)
	want := []string{"SaveWorkspaceWork", "ReplacePod"}
	if got := rig.methodsOf("SaveWorkspaceWork", "ReplacePod"); !slices.Equal(got, want) {
		t.Fatalf("premise: the first sweep called the runtime %v, want %v, the replacement call failing", got, want)
	}
	rig.rt.FailReplacePod(nil)
	rig.s.runtime = busyActs{rig.rt}
	rig.sweepsSettled(2)
	if got := rig.methodsOf("SaveWorkspaceWork", "ReplacePod"); !slices.Equal(got, want) {
		t.Fatalf("two sweeps while the quiet replacement's record stands called the runtime %v in all, want nothing after %v", got, want)
	}
}

// A quiet replacement whose call finds the pod gone before it asks its last word replaced nothing,
// and the pod its save ran in is gone: the branches the save pushed are marked for the issue's next
// launch, not deleted, and the log says the pod was gone, not that it was replaced.
func TestAQuietReplacementThatFindsThePodGoneMarksItsSave(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.rt.ScriptSavedWork(podUpdateIssue, []shimwire.SavedRef{savedRef})
	deleted := rig.recordDeletes()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.rt.FindNoPodToReplace(true)
	rig.sweepsSettled(1)
	if gone := rig.rt.CallsOf("ReplacePodNoPod"); len(gone) != 1 {
		t.Fatalf("premise: the sweep's call found the pod gone %d times, want once", len(gone))
	}
	if generation := rig.savedWorkGeneration(); generation != 1 {
		t.Fatalf("after a save whose pod was gone before the call the saved work generation is %d, want 1, the generation the next launch restores", generation)
	}
	if len(*deleted) != 0 {
		t.Fatalf("a save whose pod was gone before the call deleted %v, which may be the only copy of the work", *deleted)
	}
	if logs := rig.logs.String(); !strings.Contains(logs, quietGoneLine) || strings.Contains(logs, quietReplacedLine) {
		t.Fatalf("the sweep logged %q, want the line that the pod was gone and not the line that it was replaced", logs)
	}
}

// refuseSavedWorkMark has the rig's store refuse every write of an issue's saved work generation
// (store.Store.MarkSavedWork) until the returned func runs.
func (r *podUpdateRig) refuseSavedWorkMark() func() {
	r.t.Helper()
	for _, statement := range []string{
		`create function refuse_saved_work_mark() returns trigger language plpgsql as $$ begin raise exception 'the mark is refused'; end $$`,
		`create trigger refuse_saved_work_mark before update of saved_work_generation on issues for each row execute function refuse_saved_work_mark()`,
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			r.t.Fatalf("refuse the saved work mark: %v", err)
		}
	}
	return func() {
		r.t.Helper()
		if _, err := r.pool.Exec(r.ctx, `drop trigger refuse_saved_work_mark on issues`); err != nil {
			r.t.Fatalf("take the refusal of the saved work mark away: %v", err)
		}
	}
}

// A mark that cannot be written refuses the quiet replacement in its last word: nothing is
// replaced, the branches the save pushed are deleted, and the claims the last word held are let go,
// so once the mark can be written the next quiet sweep replaces the pod.
func TestAMarkThatCannotBeWrittenRefusesTheQuietReplacement(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.rt.ScriptSavedWork(podUpdateIssue, []shimwire.SavedRef{savedRef})
	deleted := rig.recordDeletes()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	allow := rig.refuseSavedWorkMark()
	rig.sweepsSettled(1)
	if replaced := rig.rt.CallsOf("ReplacePod"); len(replaced) != 0 {
		t.Fatalf("a quiet replacement whose mark was refused replaced the pod %d times, want none", len(replaced))
	}
	if generation := rig.savedWorkGeneration(); generation != 0 {
		t.Fatalf("a refused mark left the saved work generation %d, want none", generation)
	}
	if !slices.Equal(*deleted, []string{savedRef.Ref}) {
		t.Fatalf("a quiet replacement whose mark was refused deleted %v, want the branch its save pushed, %s", *deleted, savedRef.Ref)
	}
	allow()
	rig.sweepsSettled(1)
	if replaced := rig.rt.CallsOf("ReplacePod"); len(replaced) != 1 {
		t.Fatalf("the sweep after the mark could be written again replaced the pod %d times, want once: the refused last word let its held claims go", len(replaced))
	}
}

// A quiet replacement whose call failed leaves its record, and the next sweep reads its act as not
// made: the record is forgotten and the branches its save pushed are deleted. The later saves of
// that sweep fail, so they push nothing a later delete could be about.
func TestAQuietReplacementReadAsNotMadeDeletesItsSavedBranches(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.rt.ScriptSavedWork(podUpdateIssue, []shimwire.SavedRef{savedRef})
	deleted := rig.recordDeletes()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.rt.FailReplacePod(errors.New("the cluster refused the suspension"))
	rig.sweepsSettled(1)
	if len(*deleted) != 0 {
		t.Fatalf("premise: the failed call deleted %v, want nothing while its record stands", *deleted)
	}
	rig.rt.FailReplacePod(nil)
	rig.rt.FailSaveWorkspaceWork(podUpdateIssue, errors.New("the shim could not reach origin"))
	rig.sweepsSettled(1)
	if !slices.Equal(*deleted, []string{savedRef.Ref}) {
		t.Fatalf("the sweep that read the quiet replacement's act as not made deleted %v, want the branch its save pushed, %s", *deleted, savedRef.Ref)
	}
}
