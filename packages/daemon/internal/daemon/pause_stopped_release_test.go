package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// R7 of dispatch://INFRA-6576 for the two release passes (check c-stopped-work, case (h)): after a
// pause, the idle release and the release of a pod no claim owns remove a pod in which a project's
// pause stopped a role only over the pod's launcher's read of every head of its disk that finds
// nothing origin lacks (idleReleaseRows, unownedReleaseRows), whether or not the pause's hold of the
// pod still stands. A commit that no working copy and no bookmark reaches keeps the pod, and so
// does a launcher that does not affirm the read of every head; a clean read lets the pod go, and
// the lines of the release's check and of its teardown name the pod's uid, the read's scope and
// what it found (checkRead, teardownRead).
//
// In each case an ended pause of LEGION stopped the implementer in the issue's pod P
// (stoppedReleasePod), as the stop transaction records it, naming P, and P's hold ended at a role's
// ready (store.PausePodHoldReady). Each case counts the reads of P's workspace by scope and the
// teardowns the runtime was asked for.

// stoppedReleasePod is the issue's pod P, in which a project's pause stopped the implementer.
const stoppedReleasePod = "3e8b1f6c-9a2d-4c57-b0e4-7d5a6c2f1e98"

// The lines of a release's check and of its decline (checkIssueWorkspace, declineRelease).
const (
	releaseCheckCleanLine = "outbox: the release read the issue's workspace and found nothing that no branch or tag on origin holds; the release goes on"
	releaseDeclinedLine   = "outbox: the release of an issue's pod is declined, and the pod stays with its workspace"
)

// stoppedReleaseRuntime is the idle rig's runtime with what P's disk holds where no working copy and
// no bookmark reaches it (podDisk): only the launcher's read of every head counts it.
type stoppedReleaseRuntime struct {
	*releaseRuntime
	disk *podDisk
}

// PodWorkspaceWork is the rig's read through the pod's launcher, with every commit the disk holds
// unbookmarked on the pod the read names counted where the read is of every head and was made.
func (r stoppedReleaseRuntime) PodWorkspaceWork(ctx context.Context, issue string, allHeads bool) (runtime.WorkspaceWork, error) {
	work, err := r.releaseRuntime.PodWorkspaceWork(ctx, issue, allHeads)
	if err != nil || !allHeads {
		return work, err
	}
	r.disk.mu.Lock()
	defer r.disk.mu.Unlock()
	commits := r.disk.unbookmarked[work.PodUID]
	work.Commits = append(work.Commits, commits...)
	work.Count += len(commits)
	return work, nil
}

// stoppedReleaseCase is one disk P can hold at the release's check: a commit no bookmark names
// (unbookmarked), a launcher that does not affirm the read of every head (unaffirmed), or neither.
type stoppedReleaseCase struct {
	name         string
	unbookmarked bool
	unaffirmed   bool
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
// the pause held P, its stop row names P as the stop transaction writes it
// (store.RecordPauseStoppedTx), the pause ended, and P's hold ended at a role's ready. The runtime
// holds P as the issue's pod, its disk read through a podDisk, and logs of the outbox's acts go to
// the buffer it answers. The case puts its disk on P.
func stoppedInReleasePod(t *testing.T, rig *idleRig, c stoppedReleaseCase) *syncBuffer {
	t.Helper()
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	pause := openLegionPause(t, rig.pool, at)
	holdLegionPod(t, rig.st, pause, rig.issue.Key, at)
	if _, err := rig.pool.Exec(ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as, pod_uid)
		values ($1, 'LEGION', $2, $3, $4, $5, $5, $6, $7)`, pause, string(rig.token), rig.issue.Key, string(claim.RoleImplementer),
		at.Add(time.Minute), string(store.PauseStopStopped), stoppedReleasePod); err != nil {
		t.Fatalf("record the pause's stop of the implementer in P: %v", err)
	}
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
	if c.unaffirmed {
		rig.rt.FailWorkspaceWork(rig.issue.Key, errNotAffirmed)
	}
	logs := &syncBuffer{}
	rig.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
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
	if teardown.PodUID != stoppedReleasePod || teardown.ReadScope != record.ReadScopeAllHeads {
		t.Errorf("the marked teardown = %+v, want it to take P or nothing, after the read of every head", teardown)
	}
}

// wantReadOnceWhole holds the drained release to one read of P's workspace, the launcher's read
// of every head, and no read through a role's shim.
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

// wantKeptAfterEveryHead holds the drained release of P to its decline: no teardown asked, the
// decline on record naming P and what the read found, P held under c's hold (unowned: the unowned_
// names, where no role runs in P), and one decline line that names P, the read of every head and
// what it found, and told nobody.
func (r *idleRig) wantKeptAfterEveryHead(t *testing.T, logs *syncBuffer, c stoppedReleaseCase, unowned bool) {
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
// found nothing origin lacks.
func (r *idleRig) wantReleasedAfterEveryHead(t *testing.T, logs *syncBuffer, line string) {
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
}

// rtSuspended is how many pods the rig's runtime took down.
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
			if _, err := rig.pool.Exec(context.Background(), `update claims set state = 'suspended', suspended_by = 'released', locator = null,
				updated_at = now() - interval '30 minutes' where issue = $1`, rig.issue.Key); err != nil {
				t.Fatalf("stop every claim of P: %v", err)
			}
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
// add it to the stops the store's rows name (supervision.issueOwedStops, withOwedStops). The tester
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
			if _, err := rig.pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes',
				activity_at = now() - interval '25 minutes', activity_background = false,
				activity_kinds = '', activity_next_reminder_at = null where issue = $1`, rig.issue.Key); err != nil {
				t.Fatalf("backdate the pod: %v", err)
			}
			var stops int
			if err := rig.pool.QueryRow(ctx, `select count(*) from project_pause_stops where issue = $1 and ended_as = 'stopped'`,
				rig.issue.Key).Scan(&stops); err != nil || stops != 0 {
				t.Fatalf("the store holds %d stopped rows of the issue, %v; want none: the stop is owed", stops, err)
			}
			if wired {
				rig.w.idleOwedStops = (&supervision{supervisor: rig.sup}).issueOwedStops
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
					teardown.ReadScope != record.ReadScopeAllHeads {
					t.Errorf("the marked check = %+v and teardown = %+v, want the launcher's read of every head of P and a teardown of P alone",
						check, teardown)
				}
				return
			}
			if check.Launcher || check.AllHeads || check.Role == "" || teardown.PodUID != "" || teardown.ReadScope != record.ReadScopeOrdinary {
				t.Errorf("control: the marked check = %+v and teardown = %+v, want a role's ordinary read and a teardown bound to no pod",
					check, teardown)
			}
		})
	}
}
