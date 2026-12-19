package daemon

// The three acts that delete an issue pod's disk after they read its workspace — the idle release,
// the close of a left pod and an update round over a drift that does not break the pod — each end
// by one rule for a pod whose role shims cannot answer the read: a clean read, through the shim or
// the fallback reader the runtime chose in the same pod, lets the act go on; a read that finds work
// keeps the pod; and a read that finds no path of the pod that can read it
// (runtime.ErrNoWorkspaceReader) keeps the pod, records the read and its two notices once, and
// waits for a person's confirmation. A round over a drift that breaks the pod is the control: it
// replaces the pod whatever the read found. Each act here is driven through its own rig, and the
// fake runtime is scripted with the outcome of the read (fake.Runtime.ScriptWorkspaceWork,
// FailWorkspaceWork): the fallback itself is internal/runtime/sandbox's, and is not copied here.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	// readerPod is the pod an idle rig's runtime holds for the issue while a test reads it
	// (fake.Runtime.ScriptIssuePod), and readerOtherPod the pod that takes its place.
	readerPod      = "pod-a"
	readerOtherPod = "pod-b"
)

// noReaderRead is the runtime's answer to a read of issue's workspace in pod where no reader of
// the pod can read it: the shim of a role refused the read by its frame (ShimRefused), and the
// pod's launcher said nothing of reading a workspace.
func noReaderRead(issue, pod string) *runtime.NoWorkspaceReaderError {
	return &runtime.NoWorkspaceReaderError{Issue: issue, PodUID: pod, ShimRefused: true, Evidence: []string{
		fmt.Sprintf("the shim of legion-legion-%s-planner sent the read on to Oh My Pi, which refused it: %q",
			strings.ToLower(issue), "Unknown command: workspace-work"),
		"the launcher legion-launcher-" + pod + " of the pod said nothing of reading a workspace",
	}}
}

// launcherNoReaderRead is the runtime's answer to a read of issue's workspace in pod through the
// pod's launchers alone, where no role process runs: no shim was asked, and the pod's launcher
// said nothing of reading a workspace (sandbox's noLauncherRead with no shim evidence).
func launcherNoReaderRead(issue, pod string) *runtime.NoWorkspaceReaderError {
	return &runtime.NoWorkspaceReaderError{Issue: issue, PodUID: pod, Evidence: []string{
		"launcher legion-launcher-" + pod + " of pod " + pod + " did not say in its hello that it reads a workspace",
	}}
}

// readerRead scripts the answer every read of issue's workspace in pod gets.
type readerRead func(rt *fake.Runtime, issue, pod string)

// readsClean is a read that found nothing origin lacks, answered by a reader of pod that names
// it, as the fallback read of a shim that cannot read answers (sandbox's podWorkspaceWork).
func readsClean(rt *fake.Runtime, issue, pod string) {
	rt.FailWorkspaceWork(issue, nil)
	rt.ScriptWorkspaceWork(issue, runtime.WorkspaceWork{Head: idleRigUnpushed.Head, PodUID: pod})
}

// readsUnpushed is the same read finding one commit origin does not hold.
func readsUnpushed(rt *fake.Runtime, issue, pod string) {
	rt.FailWorkspaceWork(issue, nil)
	work := idleRigUnpushed
	work.PodUID = pod
	rt.ScriptWorkspaceWork(issue, work)
}

// readsNoReader is a read that found no reader of pod (noReaderRead).
func readsNoReader(rt *fake.Runtime, issue, pod string) {
	rt.FailWorkspaceWork(issue, noReaderRead(issue, pod))
}

// readerOutcome is what one act did after its read: whether it deleted or replaced the pod, the
// decline on record (its reason and pod, "" where none stands), and the records of reads that
// found no reader and of confirmations (store.Store.WorkspaceReleaseRecords).
type readerOutcome struct {
	acted   bool
	reason  string
	pod     string
	records store.WorkspaceReleaseRecords
}

// readerOutcomeOf reads the outcome of an act over issue whose deletion or replacement acted
// says.
func readerOutcomeOf(t *testing.T, pool *store.Pool, st *store.Store, issue string, acted bool) readerOutcome {
	t.Helper()
	ctx := context.Background()
	out := readerOutcome{acted: acted}
	err := pool.QueryRow(ctx, `select reason, pod_uid from idle_release_declines where issue = $1`, issue).Scan(&out.reason, &out.pod)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the decline of %s: %v", issue, err)
	}
	if out.records, err = st.WorkspaceReleaseRecords(ctx, "legion", issue); err != nil {
		t.Fatalf("read the workspace release records of %s: %v", issue, err)
	}
	return out
}

// suspendedPods is how many teardowns or suspensions the store authorized and the rig's runtime
// carried out.
func suspendedPods(rig *idleRig) int {
	_, suspended := rig.rt.reads()
	return suspended
}

// idleReleaseOverRead is the idle release of a pod a live role runs in (newIdleRig), the runtime
// holding readerPod, after read: one pass and a drain.
func idleReleaseOverRead(t *testing.T, read readerRead) (*idleRig, readerOutcome) {
	t.Helper()
	rig := newIdleRig(t)
	rig.rt.ScriptIssuePod(rig.issue.Key, readerPod)
	read(rig.rt.Runtime, rig.issue.Key, readerPod)
	rig.w.releaseIdlePods(context.Background())
	rig.drain(t)
	if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 1 || reads[0].Token != mustClaimToken(t, rig.issue.Key, claim.RoleImplementer) {
		t.Fatalf("the release read the workspace %+v, want once through its live implementer", reads)
	}
	return rig, readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, suspendedPods(rig) > 0)
}

// unownedReleaseOverRead is the release of a pod no claim owns (noRoleRig), which its launcher
// reads, the runtime holding readerPod.
func unownedReleaseOverRead(t *testing.T, read readerRead) readerOutcome {
	t.Helper()
	rig, _ := noRoleRig(t, false)
	rig.rt.ScriptIssuePod(rig.issue.Key, readerPod)
	read(rig.rt.Runtime, rig.issue.Key, readerPod)
	rig.w.releaseUnownedPods(context.Background())
	rig.drain(t)
	if launcher, role := launcherReads(rig), roleReads(rig); launcher != 1 || role != 0 {
		t.Fatalf("the release read %d times through the launcher and %d through a role, want once through the launcher", launcher, role)
	}
	return readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, suspendedPods(rig) > 0)
}

// unusedReleaseOverRead is the release of an unused pod a project's pause held, after the pause
// ended (pausedUnusedPod): the launcher reads every head of its disk.
func unusedReleaseOverRead(t *testing.T, read readerRead) readerOutcome {
	t.Helper()
	rig := newIdleRig(t)
	pausedUnusedPod(t, rig)
	rig.rt.ScriptIssuePod(rig.issue.Key, readerPod)
	read(rig.rt.Runtime, rig.issue.Key, readerPod)
	rig.w.releaseUnownedPods(context.Background())
	rig.drain(t)
	if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 1 || !reads[0].AllHeads {
		t.Fatalf("the post-pause release read %+v, want one read of every head through the launcher", reads)
	}
	return readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, suspendedPods(rig) > 0)
}

// leftPodCloseRig is the child, its tree's root in backlog or icebox, whose planner an operator's resume brought back, live in a
// pod built again (TestALeftPodWithALiveRoleIsReadBeforeItsClose), the runtime holding readerPod,
// before any pass decides its close.
func leftPodCloseRig(t *testing.T) *idleRig {
	t.Helper()
	rig := newLeftPodRig(t, false)
	moveChildToBacklog(t, rig)
	rig.drain(t)
	leftPodGone(rig)
	resumeAsOperator(t, rig)
	rig.rt.ScriptIssuePod(rig.issue.Key, readerPod)
	return rig
}

// leftPodCloseOverRead is the close of leftPodCloseRig's pod through its live planner, after read:
// the passes and a drain. It acted where the store authorized a suspension past the move to backlog's.
func leftPodCloseOverRead(t *testing.T, read readerRead) (*idleRig, readerOutcome) {
	t.Helper()
	rig := leftPodCloseRig(t)
	suspendedBefore := suspendedPods(rig)
	read(rig.rt.Runtime, rig.issue.Key, readerPod)
	idlePasses(rig)
	rig.drain(t)
	if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 1 || reads[0].Token != mustClaimToken(t, rig.issue.Key, claim.RolePlanner) {
		t.Fatalf("the close read the workspace %+v, want once through its live planner", reads)
	}
	return rig, readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, suspendedPods(rig) > suspendedBefore)
}

// launcherCloseOverRead is the close of a left pod with no live claim (noRoleRig), which its
// launcher reads, the runtime holding readerPod.
func launcherCloseOverRead(t *testing.T, read readerRead) readerOutcome {
	t.Helper()
	rig, _ := noRoleRig(t, true)
	rig.rt.ScriptIssuePod(rig.issue.Key, readerPod)
	read(rig.rt.Runtime, rig.issue.Key, readerPod)
	idlePasses(rig)
	rig.drain(t)
	if launcher, role := launcherReads(rig), roleReads(rig); launcher != 1 || role != 0 {
		t.Fatalf("the close read %d times through the launcher and %d through a role, want once through the launcher", launcher, role)
	}
	return readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, suspendedPods(rig) > 0)
}

// roundActed is whether a round's pod was replaced, through a process, by issue or by a launch.
func roundActed(rig *podUpdateRig) bool {
	return len(rig.replacements())+len(rig.issueReplacements())+len(rig.rt.CallsOf("ReplaceRoundPodAtLaunch")) > 0
}

// roundEnded sweeps until role's claim records no round.
func (r *podUpdateRig) roundEnded(role claim.Role) {
	r.t.Helper()
	r.awaitSwept(role, "the round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
}

// controllersRoundOverRead is the round the project's controller asks for over a pod an
// implementer and a tester run in, after read: both answer, and the round reads the workspace
// through a process of the pod and ends.
func controllersRoundOverRead(t *testing.T, read readerRead) (*podUpdateRig, readerOutcome) {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	read(rig.rt, podUpdateIssue, podUpdatePod)
	rig.answerControllersRound(claim.RoleImplementer, claim.RoleTester)
	rig.roundEnded(claim.RoleImplementer)
	return rig, readerOutcomeOf(t, rig.pool, rig.st, podUpdateIssue, roundActed(rig))
}

// reviewersRoundOverRead is the controller's round over a pod the reviewer alone runs in: the
// round reads the issue workspace through the reviewer, whose own clone holds none of it, so the
// runtime answers through another reader of the pod (sandbox's WorkspaceWork).
func reviewersRoundOverRead(t *testing.T, read readerRead) readerOutcome {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleReviewer))
	read(rig.rt, podUpdateIssue, podUpdatePod)
	rig.answerControllersRound(claim.RoleReviewer)
	rig.roundEnded(claim.RoleReviewer)
	reviewer := mustClaimToken(t, podUpdateIssue, claim.RoleReviewer)
	for _, call := range rig.rt.CallsOf("WorkspaceWork") {
		if call.Token != reviewer {
			t.Fatalf("the round read the workspace through %s, want the reviewer, the one process of the pod", call.Token)
		}
	}
	return readerOutcomeOf(t, rig.pool, rig.st, podUpdateIssue, roundActed(rig))
}

// launchRoundOverRead is the controller's round whose pod no role runs in, ended by a launch into
// it (round_unread_disk_test.go's "at the launch"): the pod's launcher reads the workspace under
// the launch turn, and the launch replaces the pod or keeps it.
func launchRoundOverRead(t *testing.T, read readerRead) readerOutcome {
	t.Helper()
	const launching = claim.RoleTester
	rig := newPodUpdateRig(t, controllers(releasedUnasked(launching)), controllers(answeredThenSuspended(claim.RoleImplementer)),
		controllers(podlessMember(claim.RoleReviewer, supervise.StateSuspended, supervise.SuspendedByReleased, false)))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	read(rig.rt, podUpdateIssue, podUpdatePod)
	rig.intoRoundPod(launching)
	rig.handle(launching, rig.lookStart(launching))
	rig.awaitClaim(launching, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
	if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 1 {
		t.Fatalf("the launcher read the workspace %d times, want once before the launch decided", len(reads))
	}
	return readerOutcomeOf(t, rig.pool, rig.st, podUpdateIssue, roundActed(rig))
}

// heldWaitingLaunchRig is the pod a project's pause held, which only the implementer's launch
// waits on, its round over a drift a launch into it is refused for
// (TestAHeldPodItsWaitingLaunchNeedsIsKeptOnceAndTheControllerIsTold): the round reads every head
// of its disk through its launcher. read is scripted before the round opens.
func heldWaitingLaunchRig(t *testing.T, read readerRead) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	read(rig.rt, podUpdateIssue, podUpdatePod)
	rig.drifts(podUpdateExchangeDrift)
	rig.refuseUntilReplaced(claim.RoleImplementer)
	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(-time.Hour))
	holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart.Add(-time.Hour))
	endLegionPause(t, rig.pool, pause, podUpdateStart.Add(-time.Minute))
	rig.diesRefused(claim.RoleImplementer)
	return rig
}

// heldRoundOverRead is heldWaitingLaunchRig's round, swept until it read the disk and ended.
func heldRoundOverRead(t *testing.T, read readerRead) readerOutcome {
	t.Helper()
	rig := heldWaitingLaunchRig(t, read)
	rig.tick()
	rig.awaitSwept(claim.RoleImplementer, "the round to read the held pod's disk and end",
		func(c supervise.Claim) bool {
			return len(rig.rt.CallsOf("PodWorkspaceWork")) == 1 && c.UpdateRound == ""
		})
	if reads := rig.rt.CallsOf("PodWorkspaceWork"); !reads[0].AllHeads {
		t.Fatalf("the held pod's disk was read %+v, want a read of every head", reads)
	}
	return readerOutcomeOf(t, rig.pool, rig.st, podUpdateIssue, roundActed(rig))
}

// breakingRoundOverRead is a round over a drift that breaks the pod, answered by both its
// workers: the control, which replaces the pod whatever the read found.
func breakingRoundOverRead(t *testing.T, read readerRead) readerOutcome {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	read(rig.rt, podUpdateIssue, podUpdatePod)
	rig.answerRound(podUpdateDrift, claim.RoleImplementer, claim.RoleTester)
	rig.roundEnded(claim.RoleImplementer)
	return readerOutcomeOf(t, rig.pool, rig.st, podUpdateIssue, roundActed(rig))
}

// wantNoReaderKept holds out to a pod kept for a read that found no reader of pod, made by act: the
// pod not deleted, the decline workspace_no_reader of pod, and one record of that read with both
// of its notices queued.
func wantNoReaderKept(t *testing.T, out readerOutcome, pod string, act store.PodReleaseAct) {
	t.Helper()
	if out.acted || out.reason != pods.DeclineWorkspaceNoReader || out.pod != pod {
		t.Fatalf("the act deleted the pod %t, and the decline reads %q of pod %q; want the pod kept under %s of pod %s",
			out.acted, out.reason, out.pod, pods.DeclineWorkspaceNoReader, pod)
	}
	observed := out.records.Observations
	if len(observed) != 1 || observed[0].PodUID != pod || observed[0].Operation != act || len(observed[0].Evidence) == 0 ||
		observed[0].Architect.OutboxID == 0 || observed[0].Controller.OutboxID == 0 {
		t.Fatalf("the records of reads that found no reader are %+v, want one of pod %s by %s, with its evidence and both notices", observed, pod, act)
	}
}

// The inventory of every path that reads an issue pod's workspace before it deletes or replaces
// the pod's disk, each row a path and each case one read of it:
//
//   - clean: the read, through the role's shim or the reader the runtime fell back to, names the
//     pod and finds nothing origin lacks: the act deletes or replaces the pod, and nothing is
//     declined or recorded;
//   - unpushed_work: the read finds a commit origin lacks: the act keeps the pod with the decline
//     unpushed_work, and no record of a pod no path can read;
//   - no_reader: no reader of the pod can read it: the act keeps the pod with the decline
//     workspace_no_reader of that pod and one record of the read with its two notices.
//
// The round over a drift that breaks the pod is the control: it replaces the pod in every case,
// and records no pod no path can read.
func TestWorkspaceReaderLifecycleInventory(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		act      store.PodReleaseAct
		pod      string
		breaking bool
		run      func(t *testing.T, read readerRead) readerOutcome
	}{
		{name: "idle_release_through_a_role", act: store.PodReleaseIdleRelease, pod: readerPod,
			run: func(t *testing.T, read readerRead) readerOutcome { _, out := idleReleaseOverRead(t, read); return out }},
		{name: "idle_release_through_a_launcher_with_no_role", act: store.PodReleaseIdleRelease, pod: readerPod, run: unownedReleaseOverRead},
		{name: "left_pod_close_through_a_role", act: store.PodReleaseLeftPodClose, pod: readerPod,
			run: func(t *testing.T, read readerRead) readerOutcome { _, out := leftPodCloseOverRead(t, read); return out }},
		{name: "left_pod_close_through_a_launcher", act: store.PodReleaseLeftPodClose, pod: readerPod, run: launcherCloseOverRead},
		{name: "nonbreaking_controller_round_through_a_role", act: store.PodReleaseUpdateRound, pod: podUpdatePod,
			run: func(t *testing.T, read readerRead) readerOutcome {
				_, out := controllersRoundOverRead(t, read)
				return out
			}},
		{name: "nonbreaking_round_through_a_launcher_for_a_waiting_launch", act: store.PodReleaseUpdateRound, pod: podUpdatePod, run: launchRoundOverRead},
		{name: "unused_post_pause_all_heads_release", act: store.PodReleaseIdleRelease, pod: readerPod, run: unusedReleaseOverRead},
		{name: "unused_post_pause_all_heads_round", act: store.PodReleaseUpdateRound, pod: podUpdatePod, run: heldRoundOverRead},
		{name: "the_reviewer_selecting_the_issue_workspace", act: store.PodReleaseUpdateRound, pod: podUpdatePod, run: reviewersRoundOverRead},
		{name: "control:_a_breaking_round", act: store.PodReleaseUpdateRound, pod: podUpdatePod, breaking: true, run: breakingRoundOverRead},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			t.Run("clean", func(t *testing.T) {
				t.Parallel()
				out := row.run(t, readsClean)
				if !out.acted || out.reason != "" || len(out.records.Observations) != 0 {
					t.Fatalf("after a clean read the act deleted the pod %t, the decline reads %q and the records are %+v; want the pod gone and nothing declined or recorded",
						out.acted, out.reason, out.records.Observations)
				}
			})
			t.Run("unpushed_work", func(t *testing.T) {
				t.Parallel()
				out := row.run(t, readsUnpushed)
				if len(out.records.Observations) != 0 {
					t.Fatalf("a read that found work recorded %+v, want no record of a pod no path can read", out.records.Observations)
				}
				if row.breaking {
					if !out.acted {
						t.Fatal("the breaking round kept a pod whose disk holds work, want it replaced as roundKeeps decides")
					}
					return
				}
				if out.acted || out.reason != pods.DeclineUnpushedWork {
					t.Fatalf("the act deleted the pod %t and the decline reads %q, want the pod kept under %s", out.acted, out.reason, pods.DeclineUnpushedWork)
				}
			})
			t.Run("no_reader", func(t *testing.T) {
				t.Parallel()
				out := row.run(t, readsNoReader)
				if row.breaking {
					if !out.acted || len(out.records.Observations) != 0 {
						t.Fatalf("the breaking round replaced the pod %t and recorded %+v, want it replaced with no record of a pod no path can read",
							out.acted, out.records.Observations)
					}
					return
				}
				wantNoReaderKept(t, out, row.pod, row.act)
			})
		})
	}
}

// A clean read that came through the fallback of a shim that cannot read — an answer of another
// reader of the same pod, which names that pod — is a clean read: the idle release goes on and its
// teardown takes the pod. A daemon that took the named pod for another pod, or the fallback for a
// failed read, would keep the pod.
func TestIdleReleaseDeletesAfterCompatibleFallback(t *testing.T) {
	t.Parallel()
	rig, out := idleReleaseOverRead(t, readsClean)
	if !out.acted || out.reason != "" {
		t.Fatalf("the release deleted the pod %t and the decline reads %q, want the pod released over the clean fallback read", out.acted, out.reason)
	}
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"ReleaseIssue"}) {
		t.Fatalf("teardowns asked = %v, want the release's", asked)
	}
}

// The close of a left pod through its live planner, over the same clean fallback read, queues its
// stop and its suspension and the suspension takes the pod.
func TestLeftPodCloseDeletesAfterCompatibleFallback(t *testing.T) {
	t.Parallel()
	rig, out := leftPodCloseOverRead(t, readsClean)
	if !out.acted || out.reason != "" {
		t.Fatalf("the close suspended the pod %t and the decline reads %q, want the pod closed over the clean fallback read", out.acted, out.reason)
	}
	if got := rig.machine.Claim(); got.State != supervise.StateSuspended {
		t.Fatalf("the planner = %s, want it stopped by the close", got.State)
	}
}

// The controller's round over a drift that does not break the pod, over the same clean fallback
// read, replaces the pod.
func TestNonbreakingRoundDeletesAfterCompatibleFallback(t *testing.T) {
	t.Parallel()
	rig, out := controllersRoundOverRead(t, readsClean)
	if !out.acted || out.reason != "" {
		t.Fatalf("the round replaced the pod %t and the decline reads %q, want the pod replaced over the clean fallback read", out.acted, out.reason)
	}
	if calls := rig.replacements(); len(calls) != 1 {
		t.Fatalf("the pod was replaced %+v, want once through a process", calls)
	}
}

// The fallback read that finds a commit origin does not hold keeps the pod of each act as any read
// that finds work does: the idle release, the close of a left pod and the round over a drift that
// does not break the pod each record the decline unpushed_work and delete nothing.
func TestIdleReleaseKeepsFallbackUnpushedWork(t *testing.T) {
	t.Parallel()
	_, out := idleReleaseOverRead(t, readsUnpushed)
	if out.acted || out.reason != pods.DeclineUnpushedWork || out.pod == "" {
		t.Fatalf("the release deleted the pod %t and the decline reads %q of pod %q, want the pod kept under %s", out.acted, out.reason, out.pod, pods.DeclineUnpushedWork)
	}
}

// The close of a left pod through its live planner keeps the pod over the same fallback read that
// finds work.
func TestLeftPodCloseKeepsFallbackUnpushedWork(t *testing.T) {
	t.Parallel()
	_, out := leftPodCloseOverRead(t, readsUnpushed)
	if out.acted || out.reason != pods.DeclineUnpushedWork {
		t.Fatalf("the close suspended the pod %t and the decline reads %q, want the pod kept under %s", out.acted, out.reason, pods.DeclineUnpushedWork)
	}
}

// The controller's round over a drift that does not break the pod keeps the pod over the same
// fallback read that finds work.
func TestNonbreakingRoundKeepsFallbackUnpushedWork(t *testing.T) {
	t.Parallel()
	_, out := controllersRoundOverRead(t, readsUnpushed)
	if out.acted || out.reason != pods.DeclineUnpushedWork || out.pod != podUpdatePod {
		t.Fatalf("the round replaced the pod %t and the decline reads %q of pod %q, want the pod kept under %s", out.acted, out.reason, out.pod, pods.DeclineUnpushedWork)
	}
}
