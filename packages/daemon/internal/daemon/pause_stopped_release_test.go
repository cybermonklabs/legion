package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// After a pause, the release of a pod no claim owns removes a pod in which a project's pause
// stopped a role only over the pod's launcher's read of every head of its disk that finds nothing
// origin lacks (unownedReleaseRows). A commit that no working copy and no bookmark reaches keeps
// the pod, and so does a launcher that does not affirm the read of every head; a clean read lets
// the pod go, and the lines of the release's check and of its teardown name the pod's uid, the
// read's scope and what it found (checkRead, teardownRead).
//
// In each case an ended pause of LEGION stopped the implementer in the issue's pod P
// (stoppedReleasePod), its stop row bound to P. Each case counts the reads of P's workspace and
// the teardowns the runtime was asked for.

// stoppedReleasePod is the issue's pod P, in which a project's pause stopped the implementer.
const stoppedReleasePod = "3e8b1f6c-9a2d-4c57-b0e4-7d5a6c2f1e98"

// The lines of a release's check and of its decline (checkIssueWorkspace, declineRelease).
const (
	releaseCheckCleanLine = "outbox: the release read the issue's workspace and found nothing that no branch or tag on origin holds; the release goes on"
	releaseDeclinedLine   = "outbox: the release of an issue's pod is declined, and the pod stays with its workspace"
)

// stoppedReleaseRuntime is the idle rig's runtime with what P's disk holds where no working copy and
// no bookmark reaches it (podDisk): only the launcher's read, which counts every head, counts it.
type stoppedReleaseRuntime struct {
	*releaseRuntime
	disk *podDisk
}

// PodWorkspaceWork is the rig's read through the pod's launcher, with every commit the disk holds
// unbookmarked on the pod the read names counted where the read was made, but those among the
// merged heads the read was sent: on A every launcher read counts every head of the disk.
func (r stoppedReleaseRuntime) PodWorkspaceWork(ctx context.Context, issue string, mergedHeads []string) (runtime.WorkspaceWork, error) {
	work, err := r.releaseRuntime.PodWorkspaceWork(ctx, issue, mergedHeads)
	if err != nil {
		return work, err
	}
	return r.disk.counted(work, mergedHeads), nil
}

// stoppedReleaseCase is one disk P can hold at the release's check: a commit no bookmark names
// (unbookmarked), a launcher that does not affirm the read of every head (unaffirmed), or neither.
// With mergedHead the issue's record names the merge snapshot's head too, and the disk holds that
// head, a squash-merged pull request's final head that origin lacks, which the read of every head
// counts unless the read was sent it among its merged heads (podDisk.counted).
type stoppedReleaseCase struct {
	name         string
	unbookmarked bool
	unaffirmed   bool
	mergedHead   bool
}

// keeps is whether the case's read keeps P, and found is what the read's lines say it found
// (workspaceRead.attrs).
func (c stoppedReleaseCase) keeps() bool { return c.unbookmarked || c.unaffirmed }

func (c stoppedReleaseCase) found() string {
	switch {
	case c.unaffirmed:
		return "failed"
	case c.unbookmarked:
		return "found work"
	}
	return "found no work"
}

var stoppedReleaseCases = []stoppedReleaseCase{
	{name: "a commit no bookmark names", unbookmarked: true},
	{name: "a launcher that does not affirm the read of every head", unaffirmed: true},
	{name: "a clean read of every head"},
}

// stoppedInReleasePod is the rig's issue after a pause of LEGION that stopped the implementer in P:
// its stop row ends `stopped`, bound to P (recordPauseStopped), and the pause ended. The runtime
// holds P as the issue's pod, its disk read through a podDisk, and logs of the outbox's acts go to
// the buffer it answers. The case puts its disk on P.
func stoppedInReleasePod(t *testing.T, rig *idleRig, c stoppedReleaseCase) *syncBuffer {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	pause := openLegionPause(t, rig.pool, at)
	recordPauseStopped(t, rig.st, pause, rig.token, rig.issue.Key, claim.RoleImplementer, stoppedReleasePod, at.Add(time.Minute))
	endLegionPause(t, rig.pool, pause, at.Add(10*time.Minute))
	rig.rt.ScriptIssuePod(rig.issue.Key, stoppedReleasePod)
	disk := newPodDisk()
	rig.sup.deps.Runtime = stoppedReleaseRuntime{releaseRuntime: rig.rt, disk: disk}
	if c.unbookmarked {
		disk.holdUnbookmarked(stoppedReleasePod, stoppedPodCommit)
	}
	if c.mergedHead {
		recordMergeSnapshot(t, rig.pool, rig.issues, rig.issue.Key, 7, snapshotHead)
		disk.holdUnbookmarked(stoppedReleasePod, snapshotHead)
	}
	if c.unaffirmed {
		rig.rt.FailWorkspaceWork(rig.issue.Key, errNotAffirmed)
	}
	logs := &syncBuffer{}
	rig.runner.log = jsonLogger(logs)
	return logs
}

// queuedPayload decodes the payload of the one queued outbox row of kind of the rig's issue into
// into.
func (r *idleRig) queuedPayload(t *testing.T, kind record.OutboxKind, into any) {
	t.Helper()
	var payload []byte
	if err := r.pool.QueryRow(context.Background(), `select payload from outbox where issue = $1 and kind = $2`,
		r.issue.Key, string(kind)).Scan(&payload); err != nil {
		t.Fatalf("read the queued %s row: %v", kind, err)
	}
	if err := json.Unmarshal(payload, into); err != nil {
		t.Fatalf("decode the queued %s row: %v", kind, err)
	}
}

// wantEveryHeadMarked holds the release the pass marked to the launcher's read of every head of P
// and a teardown that takes P or nothing, with the read's scope on it.
func (r *idleRig) wantEveryHeadMarked(t *testing.T) {
	t.Helper()
	var check record.IssueWorkspaceCheck
	r.queuedPayload(t, record.OutboxKindIssueBundle, &check)
	if !check.Launcher || !check.AllHeads || check.PodUID != stoppedReleasePod || check.Role != "" {
		t.Errorf("the marked check = %+v, want the launcher's read of every head of P, naming no role", check)
	}
	var teardown record.IssueRelease
	r.queuedPayload(t, record.OutboxKindIssueRelease, &teardown)
	if teardown.PodUID != stoppedReleasePod || teardown.ReadScope != shimwire.ReadScopeAllHeads {
		t.Errorf("the marked teardown = %+v, want it to take P or nothing, after the read of every head", teardown)
	}
}

// wantReadOnceWhole holds the drained release to one read of P's workspace, the launcher's read,
// which counts every head, and no read through a role's shim.
func (r *idleRig) wantReadOnceWhole(t *testing.T) {
	t.Helper()
	whole := r.rt.CallsOf("PodWorkspaceWork")
	if len(whole) != 1 {
		t.Errorf("the launcher's reads of P's workspace = %+v, want one", whole)
	}
	if roles, _ := r.rt.reads(); len(roles) != 0 {
		t.Errorf("P's workspace was read through the roles %v, want no ordinary read through a role's shim", roles)
	}
}

// wantKeptAfterEveryHead holds the drained release of P to its decline: no teardown asked, the
// decline on record naming P and what the read found, P held under c's hold (unowned: the unowned_
// names, where no role runs in P), and one decline line that names P, the read of every head and
// what it found, and told nobody. It returns that decline line.
func (r *idleRig) wantKeptAfterEveryHead(t *testing.T, logs *syncBuffer, c stoppedReleaseCase, unowned bool) map[string]any {
	t.Helper()
	hold := c.hold(unowned)
	if asked := r.rt.teardownsAsked(); len(asked) != 0 {
		t.Fatalf("the runtime was asked for the teardowns %v, want P kept: a project's pause stopped a role in it", asked)
	}
	if r.marked(t) {
		t.Error("the declined release left its mark behind")
	}
	var reason, pod string
	if err := r.pool.QueryRow(context.Background(), `select reason, pod_uid from idle_release_declines where issue = $1`,
		r.issue.Key).Scan(&reason, &pod); err != nil {
		t.Fatalf("read the decline of the release: %v", err)
	}
	if reason != c.declineReason() || pod != stoppedReleasePod {
		t.Errorf("the decline on record = %s of pod %s, want %s of P", reason, pod, c.declineReason())
	}
	var held string
	if err := r.pool.QueryRow(context.Background(), `select reason from pod_holds where issue = $1 and not ended`,
		r.issue.Key).Scan(&held); err != nil {
		t.Fatalf("read P's hold streak: %v", err)
	}
	if held != hold.String() {
		t.Errorf("P is held as %q, want %q", held, hold)
	}
	declined := loggedMessages(t, logs.String(), releaseDeclinedLine)
	if len(declined) != 1 {
		t.Fatalf("the decline was logged %d times, want once: %+v", len(declined), declined)
	}
	wantRead(t, "the decline's line", declined[0], stoppedReleasePod, "allHeads", c.found())
	if declined[0]["told"] != false || declined[0]["hold"] != hold.String() {
		t.Errorf("the decline's line = %+v, want hold %s, telling nobody", declined[0], hold)
	}
	if publisher, ok := r.runner.notices.(*outboxPublisher); ok && len(publisher.publishes()) != 0 {
		t.Errorf("the decline published %+v, want nothing: the read of every head tells no role", publisher.publishes())
	}
	return declined[0]
}

// declineReason is the reason the decline of c's read records (declineOf).
func (c stoppedReleaseCase) declineReason() string {
	if c.unaffirmed {
		return pods.DeclineWorkspaceUnread
	}
	return pods.DeclineUnpushedWork
}

// hold is the hold c's decline keeps P under: the idle release's names where live roles run in P,
// the unowned_ names where none does (declineHold).
func (c stoppedReleaseCase) hold(unowned bool) workflow.IdleHold {
	switch {
	case c.unaffirmed && unowned:
		return workflow.IdleHoldUnownedWorkspaceUnread
	case c.unaffirmed:
		return workflow.IdleHoldWorkspaceUnread
	case unowned:
		return workflow.IdleHoldUnownedUnpushedWork
	}
	return workflow.IdleHoldUnpushedWork
}

// wantReleasedAfterEveryHead holds the drained release of P to its teardown, once, and to the
// lines of its check and of its teardown, line, each naming P, the read of every head and that it
// found nothing origin lacks. It returns the check's line.
func (r *idleRig) wantReleasedAfterEveryHead(t *testing.T, logs *syncBuffer, line string) map[string]any {
	t.Helper()
	if asked, suspended := r.rt.teardownsAsked(), r.rtSuspended(); !slices.Equal(asked, []string{"ReleaseIssue"}) || suspended != 1 {
		t.Fatalf("the runtime was asked for the teardowns %v and took %d pods, want P's one release", asked, suspended)
	}
	checked := loggedMessages(t, logs.String(), releaseCheckCleanLine)
	if len(checked) != 1 {
		t.Fatalf("the clean check was logged %d times, want once: %+v", len(checked), checked)
	}
	wantRead(t, "the check's line", checked[0], stoppedReleasePod, "allHeads", "found no work")
	released := loggedMessages(t, logs.String(), line)
	if len(released) != 1 {
		t.Fatalf("the release was logged %d times, want once: %+v", len(released), released)
	}
	wantRead(t, "the release's line", released[0], stoppedReleasePod, "allHeads", "found no work")
	return checked[0]
}

// rtSuspended is how many pods the rig's runtime took down.
func (r *idleRig) rtSuspended() int {
	_, suspended := r.rt.reads()
	return suspended
}

// The release of P once no claim owns it: the pause stopped the implementer in P and ended, and
// every claim of P stopped again. The release's check is P's launcher's read of every head, since
// the pause's stop covers P, and the teardown takes P or nothing, with the read's scope on it.
func TestTheUnownedReleaseReadsEveryHeadOfAPodAPauseStoppedARoleIn(t *testing.T) {
	t.Parallel()
	for _, c := range stoppedReleaseCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newIdleRig(t)
			logs := stoppedInReleasePod(t, rig, c)
			rig.stopEveryClaim(t)

			queued := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(context.Background()) })
			if want := []string{"issue_bundle", "issue_release"}; !slices.Equal(queued, want) {
				t.Fatalf("queued rows = %v, want the workspace check and the teardown", queued)
			}
			rig.wantEveryHeadMarked(t)

			rig.drain(t)

			rig.wantReadOnceWhole(t)
			if c.keeps() {
				rig.wantKeptAfterEveryHead(t, logs, c, true)
				return
			}
			rig.wantReleasedAfterEveryHead(t, logs, idleRigUnownedTeardown)
		})
	}
}

// The stops read again at a release's teardown: the pass that marks a release reads the
// stops of the project's pauses before it chooses its check's read, and a pause that begins after
// that reading can stop a role in the pod while the check reads it, before the release's own role
// stop reaches the pod. The check then made the ordinary read, which cannot count a commit the
// stopped role left on a head that no working copy and no bookmark reaches. So the teardown reads
// the stops again under the runtime's pod lock, as the release passes read them, owed on the
// claims' views first and then the store's rows in the transaction that commits the release, and
// where one now covers the pod it cancels the release rather than take the pod
// (outbox.releaseIssue, store.Store.CommitIssueRelease): the runtime takes nothing, no read
// commits the release, the mark goes, the hold is workflow.IdleHoldPauseStoppedAfterCheck, and one
// line names the issue, the pod, the check's scope and that hold. The next pass decides the pod
// afresh, and since the stop covers it, marks the pod's launcher's read of every head.

// stoppedReleaseOtherPod is a pod Q of the issue other than P, which the control's stop names.
const stoppedReleaseOtherPod = "8a6d2c4e-1f3b-4e7a-9c5d-0b2e4f6a8c1d"

// wireStopReads has the rig's daemon read the stops of the project's pauses as attachIdleRelease
// wires it: the outbox's one reading of the claims' machines (outbox.pauseStopViews), which the
// teardown and the idle pass (workflowRuntime.outbox) both read, a supervision's over the rig's
// supervisor, store and runtime.
func (r *idleRig) wireStopReads() {
	s := &supervision{cfg: config.Config{Project: "LEGION"}, supervisor: r.sup, runtime: r.rt, log: quietLogger()}
	r.runner.pauseStopViews, r.w.outbox = s.issueStopViews, r.runner
}

// stopRowIn has a pause of LEGION stop the tester in pod as A records it (recordPauseStopped): the
// pause opens, its row of the tester ends `stopped` bound to pod, and the pause ends.
func (r *idleRig) stopRowIn(t *testing.T, pod string) {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	pause := openLegionPause(t, r.pool, at)
	recordPauseStopped(t, r.st, pause, mustClaimToken(t, r.issue.Key, claim.RoleTester), r.issue.Key, claim.RoleTester, pod, at)
	endLegionPause(t, r.pool, pause, at.Add(time.Second))
}

// stopEveryClaim stops every claim of the rig's issue half an hour ago: queued, its session kept and
// recording no process, so no claim owns the pod.
func (r *idleRig) stopEveryClaim(t *testing.T) {
	t.Helper()
	if _, err := r.pool.Exec(context.Background(), `update claims set state = 'queued', locator = null,
		updated_at = now() - interval '30 minutes' where issue = $1`, r.issue.Key); err != nil {
		t.Fatalf("stop every claim of P: %v", err)
	}
}

// owedStopDuringCheck stages a stop of a pause of LEGION in P during the release's check, as A
// has it: the pause opens and asks its stop of the tester (askPauseStop), bound to P, and the stop
// is still open while the release runs, so its row covers P (store's pauseStopPodsQuery) as a stop
// the pause's `pause_stop` row has not run yet. sg6 staged a stop the tester's machine owed the
// store; A has no machine-side stop transaction, and an open row is the stop the store holds that
// no executor has ended. It answers the stop, to run while the release's check reads P.
func owedStopDuringCheck(t *testing.T, rig *idleRig) func() {
	t.Helper()
	tester := mustClaimToken(t, rig.issue.Key, claim.RoleTester)
	return func() {
		at := time.Now().UTC().Truncate(time.Microsecond)
		pause := openLegionPause(t, rig.pool, at)
		askPauseStop(t, rig.st, pause, tester, rig.issue.Key, claim.RoleTester, at)
		if err := rig.st.BindPauseStopPods(context.Background(), "LEGION", rig.issue.Key, stoppedReleasePod); err != nil {
			t.Fatalf("bind the open stop of the tester to P: %v", err)
		}
	}
}

// duringCheck has during run once, while the release's check reads the pod's workspace
// (fake.Runtime.OnWorkspaceWork): after the pass chose the check's read, before the read answers.
func (r *idleRig) duringCheck(during func()) {
	var once sync.Once
	r.rt.OnWorkspaceWork(func() { once.Do(during) })
}

// stopReadRig is the idle rig over P with the daemon's readings of the stops wired
// (wireStopReads), its outbox's acts logged as JSON to the buffer it answers, and each commit of a
// release under the pod lock counted (commitWatch).
func stopReadRig(t *testing.T) (*idleRig, *syncBuffer, *commitWatch) {
	t.Helper()
	rig := newIdleRig(t)
	rig.rt.ScriptIssuePod(rig.issue.Key, stoppedReleasePod)
	rig.wireStopReads()
	logs := &syncBuffer{}
	rig.runner.log = jsonLogger(logs)
	watch := &commitWatch{outboxTrees: rig.st}
	rig.runner.trees = watch
	return rig, logs, watch
}

// wantCancelledAfterCheck holds the drained release of P to the teardown's cancel for a stop made
// after its check (store.ReleaseCausePauseStopped): the runtime asked once and refused, so it took
// nothing; no read under the pod lock committed the release; the mark gone, no release recorded,
// and the one hold recorded workflow.IdleHoldPauseStoppedAfterCheck; one line naming the issue, P,
// the check's scope and that hold; and the cancel's own line, cancelled, naming that hold.
func (r *idleRig) wantCancelledAfterCheck(t *testing.T, logs *syncBuffer, watch *commitWatch, scope, cancelled string) {
	t.Helper()
	if asked := r.rt.teardownsAsked(); !slices.Equal(asked, []string{"ReleaseIssue"}) || r.rt.refusals() != 1 || r.rtSuspended() != 0 {
		t.Fatalf("the runtime was asked for the teardowns %v, refused %d and took %d pods; want P's teardown asked once and refused: a pause stopped a role in P after the release's check",
			asked, r.rt.refusals(), r.rtSuspended())
	}
	if commits := watch.commits.Load(); commits != 0 {
		t.Errorf("the runtime's read committed the release %d times, want none: the release was cancelled", commits)
	}
	if r.marked(t) {
		t.Error("the cancelled release left its mark behind")
	}
	hold := workflow.IdleHoldPauseStoppedAfterCheck
	if records := r.records(t); len(records.Releases) != 0 || len(records.Holds) != 1 || records.Holds[0].Reason != hold.String() {
		t.Errorf("releases = %+v and holds = %+v, want no release and the one %s", records.Releases, records.Holds, hold)
	}
	lines := loggedMessages(t, logs.String(), pauseStoppedAfterCheckLine)
	if len(lines) != 1 {
		t.Fatalf("the teardown logged %d lines %q, want one: %+v", len(lines), pauseStoppedAfterCheckLine, lines)
	}
	if line := lines[0]; line["issue"] != r.issue.Key || line["pod"] != stoppedReleasePod || line["workspaceReadScope"] != scope ||
		line["hold"] != hold.String() {
		t.Errorf("the teardown's line = %+v, want issue %s, pod P, the check's scope %s and the hold %s", line, r.issue.Key, scope, hold)
	}
	if lines := loggedMessages(t, logs.String(), cancelled); len(lines) != 1 || lines[0]["hold"] != hold.String() {
		t.Errorf("the cancel logged %+v, want one line %q naming the hold %s", lines, cancelled, hold)
	}
}

// The release of P once no claim owns it: every claim of P stopped, no hold of a pause stands on P
// and no stop of a pause covers it, so the pass marks the pod's launcher's ordinary read and a
// teardown of P alone. While the launcher reads P, a stop row naming P lands (stopRowIn). No role
// process runs in such a pod, so in a deployment no pause stops a role there: the rig writes the
// row by hand, as any stop's record that names P and that the store takes after the check. The
// teardown reads it as the idle release's teardown does and cancels the release, and the next pass
// marks the launcher's read of every head of P.
func TestAPauseStopAfterTheUnownedReleasesCheckCancelsItsTeardown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig, logs, watch := stopReadRig(t)
	rig.stopEveryClaim(t)
	rig.duringCheck(func() { rig.stopRowIn(t, stoppedReleasePod) })

	queued := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(ctx) })
	if want := []string{"issue_bundle", "issue_release"}; !slices.Equal(queued, want) {
		t.Fatalf("queued rows = %v, want the workspace check and the teardown", queued)
	}
	var check record.IssueWorkspaceCheck
	rig.queuedPayload(t, record.OutboxKindIssueBundle, &check)
	var teardown record.IssueRelease
	rig.queuedPayload(t, record.OutboxKindIssueRelease, &teardown)
	if !check.Launcher || check.AllHeads || check.PodUID != stoppedReleasePod || teardown.PodUID != stoppedReleasePod ||
		teardown.ReadScope != shimwire.ReadScopeOrdinary {
		t.Fatalf("the marked check = %+v and teardown = %+v, want the launcher's ordinary read of P and a teardown of P alone: no stop covered P at the pass",
			check, teardown)
	}

	rig.drain(t)

	if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 1 {
		t.Fatalf("the launcher's reads of P's workspace = %+v, want its one read", reads)
	}
	rig.wantCancelledAfterCheck(t, logs, watch, shimwire.ReadScopeOrdinary, idleRigUnownedCancel)

	queued = rig.queuedBy(t, func() { rig.w.releaseUnownedPods(ctx) })
	if want := []string{"issue_bundle", "issue_release"}; !slices.Equal(queued, want) {
		t.Fatalf("the next pass queued the rows %v, want the workspace check and the teardown", queued)
	}
	rig.wantEveryHeadMarked(t)
}
