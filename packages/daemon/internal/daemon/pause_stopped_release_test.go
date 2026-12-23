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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const stoppedReleasePod = "3e8b1f6c-9a2d-4c57-b0e4-7d5a6c2f1e98"

const (
	releaseCheckCleanLine = "outbox: the release read the issue's workspace and found nothing that no branch or tag on origin holds; the release goes on"
	releaseDeclinedLine   = "outbox: the release of an issue's pod is declined, and the pod stays with its workspace"
)

type stoppedReleaseRuntime struct {
	*releaseRuntime
	disk *podDisk
}

// PodWorkspaceWork is the rig's read through the pod's launcher, with every commit the disk holds
// unbookmarked on the pod the read names counted where the read is of every head and was made, but
// those among the merged heads the read was sent.
func (r stoppedReleaseRuntime) PodWorkspaceWork(ctx context.Context, issue string, allHeads bool, mergedHeads []string) (runtime.WorkspaceWork, error) {
	work, err := r.releaseRuntime.PodWorkspaceWork(ctx, issue, allHeads, mergedHeads)
	if err != nil || !allHeads {
		return work, err
	}
	return r.disk.counted(work, mergedHeads), nil
}

type stoppedReleaseCase struct {
	name         string
	unbookmarked bool
	unaffirmed   bool
	mergedHead   bool
}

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

func stoppedInReleasePod(t *testing.T, rig *idleRig, c stoppedReleaseCase) *syncBuffer {
	t.Helper()
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	pause := openLegionPause(t, rig.pool, at)
	holdLegionPod(t, rig.st, pause, rig.issue.Key, at)
	recordPauseStopped(t, rig.pool, pause, rig.token, rig.issue.Key, claim.RoleImplementer, stoppedReleasePod, at.Add(time.Minute))
	endLegionPause(t, rig.pool, pause, at.Add(10*time.Minute))
	if ended, err := rig.st.EndPausePodHold(ctx, "LEGION", rig.issue.Key, store.PausePodHoldReady, at.Add(15*time.Minute)); err != nil || !ended {
		t.Fatalf("end P's hold at a role's ready = %t, %v; want it ended", ended, err)
	}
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

func (r *idleRig) wantReadOnceWhole(t *testing.T) {
	t.Helper()
	whole := r.rt.CallsOf("PodWorkspaceWork")
	if len(whole) != 1 || !whole[0].AllHeads {
		t.Errorf("the launcher's reads of P's workspace = %+v, want one, of every head", whole)
	}
	if roles, _ := r.rt.reads(); len(roles) != 0 {
		t.Errorf("P's workspace was read through the roles %v, want no ordinary read through a role's shim", roles)
	}
}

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

func (c stoppedReleaseCase) declineReason() string {
	if c.unaffirmed {
		return pods.DeclineWorkspaceUnread
	}
	return pods.DeclineUnpushedWork
}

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

func (r *idleRig) rtSuspended() int {
	_, suspended := r.rt.reads()
	return suspended
}

// The idle release of P, whose implementer is ready in it since the pause's stop: the release's
// check is P's launcher's read of every head rather than the implementer's ordinary read, and the
// teardown takes P or nothing.
func TestTheIdleReleaseReadsEveryHeadOfAPodAPauseStoppedARoleIn(t *testing.T) {
	t.Parallel()
	for _, c := range stoppedReleaseCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newIdleRig(t)
			logs := stoppedInReleasePod(t, rig, c)

			queued := rig.queuedBy(t, func() { rig.w.releaseIdlePods(context.Background()) })
			if want := []string{"issue_bundle", "supervise:release", "issue_release"}; !slices.Equal(queued, want) {
				t.Fatalf("queued rows = %v, want the workspace check, the implementer's stop and the teardown", queued)
			}
			var role string
			if err := rig.pool.QueryRow(context.Background(), `select role from issue_releases where issue = $1`, rig.issue.Key).Scan(&role); err != nil || role != string(claim.RoleImplementer) {
				t.Errorf("the mark names the role %q, %v; want the implementer, the role it tells", role, err)
			}
			rig.wantEveryHeadMarked(t)

			rig.drain(t)

			rig.wantReadOnceWhole(t)
			got := rig.machine.Claim()
			if c.keeps() {
				rig.wantKeptAfterEveryHead(t, logs, c, false)
				if got.State == supervise.StateSuspended {
					t.Errorf("the implementer = %s by %s, want it left running in P", got.State, got.SuspendedBy)
				}
				return
			}
			rig.wantReleasedAfterEveryHead(t, logs, idleRigIdleTeardown)
			if !got.Released() {
				t.Errorf("the implementer = %s by %s, want it released with P", got.State, got.SuspendedBy)
			}
		})
	}
}

// The release of P once no claim owns it: P's hold ended at the implementer's ready, and every
// claim of P stopped again. The pause's hold no longer stands, and the release's check is still
// P's launcher's read of every head, since a stop of the pause covers P.
func TestTheUnownedReleaseReadsEveryHeadOfAPodAPauseStoppedARoleInAfterItsHoldEnded(t *testing.T) {
	t.Parallel()
	for _, c := range stoppedReleaseCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newIdleRig(t)
			logs := stoppedInReleasePod(t, rig, c)
			rig.stopEveryClaim(t)
			if _, stands, err := rig.st.PausePodHoldOf(context.Background(), "LEGION", rig.issue.Key); err != nil || stands {
				t.Fatalf("P's pause hold stands = %t, %v; want it ended, so only the stop covers P", stands, err)
			}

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

// A pause's stop that the claim's machine owes the store covers the pod it stopped its role in
// from the moment the machine makes it (supervise.Machine.OwedPauseStops), so the release passes
// add it to the stops the store's rows name (outbox.stopViewsOf, pods.PauseStopPods.Merge). The tester
// ran in P beside the implementer; the pause's stop of the tester failed with a connection failure,
// so the store holds neither its row nor P's hold, and the pause ended. The idle release then
// reads P whole. The control is the same pass with no reading of the owed stops wired, which reads
// P through the implementer's shim, as the release did before.
func TestAPauseStopOwedToTheStoreCoversThePodTheIdleReleaseReads(t *testing.T) {
	t.Parallel()
	for _, wired := range []bool{true, false} {
		name := "the owed stops read"
		if !wired {
			name = "control: no owed stop read"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newIdleRig(t)
			rig.rt.ScriptIssuePod(rig.issue.Key, stoppedReleasePod)
			flag, stop := &orderPause{}, &owedPauseStop{}
			stop.armed.Store(true)
			rig.sup.deps.Paused, rig.sup.deps.PauseStopped = flag.Paused, stop.stopped
			tester := mustClaimToken(t, rig.issue.Key, claim.RoleTester)
			machine := launchedClaimAs(t, rig.sup, rig.issue.Tree, rig.issue.Key, claim.RoleTester, "ses-tester", tester)

			pause := openLegionPause(t, rig.pool, time.Now().UTC().Add(-50*time.Minute))
			flag.id.Store(pause)
			if err := stopForPause(ctx, machine, tester, pause); err == nil {
				t.Fatal("the pause's stop of the tester answered nil, want the failure of its transaction")
			}
			if owed := machine.OwedPauseStops(); len(owed) != 1 || owed[0].PodUID != stoppedReleasePod {
				t.Fatalf("the tester's machine owes the stops %+v, want the one stop in P", owed)
			}
			endLegionPause(t, rig.pool, pause, time.Now().UTC().Add(-45*time.Minute))
			flag.id.Store(0)
			backdateIdlePod(t, rig.pool, rig.issue.Key)
			var stops int
			if err := rig.pool.QueryRow(ctx, `select count(*) from project_pause_stops where issue = $1 and ended_as = 'stopped'`,
				rig.issue.Key).Scan(&stops); err != nil || stops != 0 {
				t.Fatalf("the store holds %d stopped rows of the issue, %v; want none: the stop is owed", stops, err)
			}
			if wired {
				rig.wireStopReads()
			}

			rig.w.releaseIdlePod(ctx, rig.issue.Key)
			if !rig.marked(t) {
				t.Fatal("the idle pass marked no release of P")
			}
			var check record.IssueWorkspaceCheck
			rig.queuedPayload(t, record.OutboxKindIssueBundle, &check)
			var teardown record.IssueRelease
			rig.queuedPayload(t, record.OutboxKindIssueRelease, &teardown)
			if wired {
				if !check.Launcher || !check.AllHeads || check.PodUID != stoppedReleasePod || teardown.PodUID != stoppedReleasePod ||
					teardown.ReadScope != shimwire.ReadScopeAllHeads {
					t.Errorf("the marked check = %+v and teardown = %+v, want the launcher's read of every head of P and a teardown of P alone",
						check, teardown)
				}
				return
			}
			if check.Launcher || check.AllHeads || check.Role == "" || teardown.PodUID != stoppedReleasePod || teardown.ReadScope != shimwire.ReadScopeOrdinary {
				t.Errorf("control: the marked check = %+v and teardown = %+v, want a role's ordinary read and a teardown bound to P",
					check, teardown)
			}
		})
	}
}

const stoppedReleaseOtherPod = "8a6d2c4e-1f3b-4e7a-9c5d-0b2e4f6a8c1d"

func (r *idleRig) wireStopReads() {
	s := &supervision{cfg: config.Config{Project: "LEGION"}, supervisor: r.sup, runtime: r.rt, log: quietLogger()}
	r.runner.pauseStopViews, r.w.outbox = s.issueStopViews, r.runner
}

func (r *idleRig) stopRowIn(t *testing.T, pod string) {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	pause := openLegionPause(t, r.pool, at)
	recordPauseStopped(t, r.pool, pause, mustClaimToken(t, r.issue.Key, claim.RoleTester), r.issue.Key, claim.RoleTester, pod, at)
	endLegionPause(t, r.pool, pause, at.Add(time.Second))
}

func (r *idleRig) stopEveryClaim(t *testing.T) {
	t.Helper()
	if _, err := r.pool.Exec(context.Background(), `update claims set state = 'suspended', suspended_by = 'released', locator = null,
		updated_at = now() - interval '30 minutes' where issue = $1`, r.issue.Key); err != nil {
		t.Fatalf("stop every claim of P: %v", err)
	}
}

func launchedTesterWith(t *testing.T, rig *idleRig, paused func() (int64, bool),
	stopped func(context.Context, supervise.Claim, supervise.PauseStop) error) (*supervise.Machine, claim.Token) {
	t.Helper()
	deps := rig.sup.deps
	rig.sup.deps.Paused, rig.sup.deps.PauseStopped, rig.sup.deps.Store = paused, stopped, &outboxClaimStore{}
	tester := mustClaimToken(t, rig.issue.Key, claim.RoleTester)
	machine := launchedClaimAs(t, rig.sup, rig.issue.Tree, rig.issue.Key, claim.RoleTester, "ses-tester", tester)
	rig.sup.deps = deps
	return machine, tester
}

func owedStopDuringCheck(t *testing.T, rig *idleRig) func() {
	t.Helper()
	flag, stop := &orderPause{}, &owedPauseStop{}
	stop.armed.Store(true)
	machine, tester := launchedTesterWith(t, rig, flag.Paused, stop.stopped)
	return func() {
		pause := openLegionPause(t, rig.pool, time.Now().UTC())
		flag.id.Store(pause)
		if err := stopForPause(context.Background(), machine, tester, pause); err == nil {
			t.Fatal("the pause's stop of the tester answered nil, want the failure of its transaction")
		}
		if owed := machine.OwedPauseStops(); len(owed) != 1 || owed[0].PodUID != stoppedReleasePod {
			t.Fatalf("the tester's machine owes the stops %+v, want the one stop in P", owed)
		}
		endLegionPause(t, rig.pool, pause, time.Now().UTC())
		flag.id.Store(0)
	}
}

func (r *idleRig) duringCheck(during func()) {
	var once sync.Once
	r.rt.OnWorkspaceWork(func() { once.Do(during) })
}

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

func (r *idleRig) wantNextIdlePassReadsEveryHead(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	readyClaimAs(t, r.sup, r.token, claim.RoleImplementer, "ses-implementer")
	backdateIdlePod(t, r.pool, r.issue.Key)
	queued := r.queuedBy(t, func() { r.w.releaseIdlePods(ctx) })
	if want := []string{"issue_bundle", "supervise:release", "issue_release"}; !slices.Equal(queued, want) {
		t.Fatalf("the next pass queued the rows %v, want the workspace check, the implementer's stop and the teardown", queued)
	}
	r.wantEveryHeadMarked(t)
}

// The idle release of P, which no stop of a pause covered when the pass marked it, so its check is
// the implementer's ordinary read. While the check reads P, a pause of LEGION stops a role in P:
//
// a_stop_row_names_P: the stop's record lands, naming P (stopRowIn).
//
// a_stop_the_tester's_machine_owes_names_P: the stop's transaction fails, so the tester's machine
// owes the stop, naming P, and the store holds no row of it (owedStopDuringCheck).
//
// control:_a_stop_row_names_another_pod: the stop names Q: no stop covers P, and the teardown takes
// P over the ordinary read, as before.
//
// In each case that keeps P, the next idle pass, over the implementer back in P and quiet for the
// idle period again, marks the launcher's read of every head of P.
func TestAPauseStopAfterTheIdleReleasesCheckCancelsItsTeardown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		keeps bool
		stage func(t *testing.T, rig *idleRig) func()
	}{
		{name: "a stop row names P", keeps: true, stage: func(t *testing.T, rig *idleRig) func() {
			return func() { rig.stopRowIn(t, stoppedReleasePod) }
		}},
		{name: "a stop the tester's machine owes names P", keeps: true, stage: owedStopDuringCheck},
		{name: "control: a stop row names another pod", stage: func(t *testing.T, rig *idleRig) func() {
			return func() { rig.stopRowIn(t, stoppedReleaseOtherPod) }
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, logs, watch := stopReadRig(t)
			rig.duringCheck(c.stage(t, rig))

			queued := rig.queuedBy(t, func() { rig.w.releaseIdlePods(ctx) })
			if want := []string{"issue_bundle", "supervise:release", "issue_release"}; !slices.Equal(queued, want) {
				t.Fatalf("queued rows = %v, want the workspace check, the implementer's stop and the teardown", queued)
			}
			var check record.IssueWorkspaceCheck
			rig.queuedPayload(t, record.OutboxKindIssueBundle, &check)
			var teardown record.IssueRelease
			rig.queuedPayload(t, record.OutboxKindIssueRelease, &teardown)
			if check.Launcher || check.AllHeads || check.Role != claim.RoleImplementer || teardown.PodUID != stoppedReleasePod ||
				teardown.ReadScope != shimwire.ReadScopeOrdinary {
				t.Fatalf("the marked check = %+v and teardown = %+v, want the implementer's ordinary read and a teardown bound to P: no stop covered P at the pass",
					check, teardown)
			}

			rig.drain(t)

			if roles, _ := rig.rt.reads(); !slices.Equal(roles, []claim.Role{claim.RoleImplementer}) {
				t.Fatalf("P's workspace was read through the roles %v, want the implementer's one ordinary read", roles)
			}
			if !c.keeps {
				if asked, suspended := rig.rt.teardownsAsked(), rig.rtSuspended(); !slices.Equal(asked, []string{"ReleaseIssue"}) || suspended != 1 {
					t.Fatalf("the runtime was asked for the teardowns %v and took %d pods, want P's one release: the stop covers Q", asked, suspended)
				}
				if lines := loggedMessages(t, logs.String(), pauseStoppedAfterCheckLine); len(lines) != 0 {
					t.Errorf("the teardown logged %+v, want no cancel: no stop covers P", lines)
				}
				released := loggedMessages(t, logs.String(), idleRigIdleTeardown)
				if len(released) != 1 || released[0]["workspaceReadScope"] != shimwire.ReadScopeOrdinary {
					t.Errorf("the release was logged %+v, want once, naming the ordinary read", released)
				}
				return
			}
			rig.wantCancelledAfterCheck(t, logs, watch, shimwire.ReadScopeOrdinary, idleRigIdleCancel)
			rig.wantNextIdlePassReadsEveryHead(t)
		})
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

	if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 1 || reads[0].AllHeads {
		t.Fatalf("the launcher's reads of P's workspace = %+v, want its one ordinary read", reads)
	}
	rig.wantCancelledAfterCheck(t, logs, watch, shimwire.ReadScopeOrdinary, idleRigUnownedCancel)

	queued = rig.queuedBy(t, func() { rig.w.releaseUnownedPods(ctx) })
	if want := []string{"issue_bundle", "issue_release"}; !slices.Equal(queued, want) {
		t.Fatalf("the next pass queued the rows %v, want the workspace check and the teardown", queued)
	}
	rig.wantEveryHeadMarked(t)
}
