package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A pod in which a project's pause stopped a role goes after the pause, at each removal the daemon
// makes of it, where its working copy stands on the final head of the issue's squash-merged pull
// request: GitHub deletes such a pull request's branch, so its final head is on no branch of origin,
// while the pod's clone keeps it visible. Each removal reads every head of the pod's disk through
// the pod's launcher (roundClock.needsAllHeads, idleReleaseRows, unownedReleaseRows), and each such
// read is sent the merged heads the issue's record names (readWithMergedHeads), which it leaves out
// with their ancestors.
//
// In each case the issue's record names the merge snapshot's head (snapshotHead,
// recordMergeSnapshot), and P's disk holds that head as its one commit that origin lacks, which the
// read of every head counts unless the read was sent it (podDisk.counted). The read is sent the
// head, finds nothing, and P goes. The control puts beside it a commit that is no merged head
// (stoppedPodCommit), which the same read still counts, and P stays.
//
// Where the read of every head is sent no merged heads, the read counts the merged head as work,
// and P stays in every case.

// wantNamesTheMergedHead holds line, a logged line of an act on P, to naming the merge snapshot's
// head among the merged heads its read was sent (workspaceMergedHeads, workspaceRead.attrs).
func wantNamesTheMergedHead(t *testing.T, what string, line map[string]any) {
	t.Helper()
	if heads := fmt.Sprint(line["workspaceMergedHeads"]); !strings.Contains(heads, snapshotHead) {
		t.Errorf("%s names the merged heads sent %s, want the merge snapshot's head %s", what, heads, snapshotHead)
	}
}

// wantEveryHeadSentTheMergedHead holds the rig's runtime to the launcher's read of every head of P's
// disk, made at least once, each such read sent the merge snapshot's head and no other head.
func (r *podUpdateRig) wantEveryHeadSentTheMergedHead() {
	r.t.Helper()
	calls := r.rt.CallsOf("PodWorkspaceWork")
	if len(calls) == 0 {
		r.t.Fatal("the round made no read through P's launcher, want the read of every head of its disk")
	}
	for _, call := range calls {
		if !call.AllHeads || !slices.Equal(call.MergedHeads, []string{snapshotHead}) {
			r.t.Fatalf("the launcher's reads of P = %+v, want each a read of every head sent the merged head %s", calls, snapshotHead)
		}
	}
}

// (g) over a squash-merged head: each of the round's three replacements of P, through a process,
// by issue and at a launch, over a drift that breaks the pod, has the launcher read every head of
// P's disk, sent the merged head the issue's record names. The disk's one commit that origin lacks
// is that head, so the read finds nothing and the replacement goes on: its line names P's uid, the
// scope allHeads, the clean result and the merged head the read was sent. The control's commit that
// is no merged head keeps P, and the keep's line names that commit and not the merged head.
func TestARoundReplacesAPodAPauseStoppedARoleInOnTheSquashMergedHeadOverTheReadOfEveryHead(t *testing.T) {
	t.Parallel()
	for _, route := range stoppedPodRoutes {
		for _, control := range []bool{false, true} {
			name := route.name + ", the squash-merged head alone"
			if control {
				name = route.name + ", control: a commit that is no merged head beside it"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				floor := floorDrift(t)
				rig, disk := newStoppedPodRig(t, podUpdateRigOptions{}, floor, route.members(floor)...)
				recordMergeSnapshot(t, rig.pool, rig.records, podUpdateIssue, 7, snapshotHead)
				rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
				disk.holdUnbookmarked(podUpdatePod, snapshotHead)
				if control {
					disk.holdUnbookmarked(podUpdatePod, stoppedPodCommit)
				}
				route.drive(rig)
				rig.wantEveryHeadSentTheMergedHead()
				if control {
					kept := rig.wantStoppedPodKept("found work", "launcher, every head")
					if commits := fmt.Sprint(kept["workspaceCommits"]); !strings.Contains(commits, stoppedPodCommit) || strings.Contains(commits, snapshotHead) {
						t.Errorf("the keep's line names the commits %s, want the commit that is no merged head, %s, and not the merged head %s", commits, stoppedPodCommit, snapshotHead)
					}
					wantNamesTheMergedHead(t, "the keep's line", kept)
					return
				}
				if made := rig.podDeletions(); !slices.Equal(made, []string{route.deletion}) {
					t.Fatalf("the runtime deleted the pod by %q, want one %s over the read of every head, which leaves the merged head out", made, route.deletion)
				}
				if got := rig.readScopes(); !slices.Equal(got, []string{"launcher, every head"}) {
					t.Errorf("the pod's workspace was read %q, want the launcher's read of every head", got)
				}
				replaced := loggedMessages(t, rig.logs.String(), route.line)
				if len(replaced) != 1 {
					t.Fatalf("the replacement's line was logged %d times, want once: %+v", len(replaced), replaced)
				}
				wantRead(t, "the replacement's line", replaced[0], podUpdatePod, "allHeads", "found no work")
				wantNamesTheMergedHead(t, "the replacement's line", replaced[0])
			})
		}
	}
}

// squashMergedReleaseCases are the disks of the releases' cases over a squash-merged head: the
// merge snapshot's head alone, and the control, with a commit that is no merged head beside it.
var squashMergedReleaseCases = []stoppedReleaseCase{
	{name: "the squash-merged head alone", mergedHead: true},
	{name: "control: a commit that is no merged head beside it", mergedHead: true, unbookmarked: true},
}

// releaseOverASquashMergedHead runs c's release of P, the idle release, or the release of a pod no
// claim owns where unowned, after every claim of P stopped again: the pass marks the launcher's read
// of every head of P, the read is made once and sent the merge snapshot's head, and P goes over the
// clean read, the check's line naming the head, or, for the control, stays, the decline's line
// naming it.
func releaseOverASquashMergedHead(t *testing.T, c stoppedReleaseCase, unowned bool) {
	t.Helper()
	rig := newIdleRig(t)
	logs := stoppedInReleasePod(t, rig, c)
	teardown := idleRigIdleTeardown
	if unowned {
		rig.stopEveryClaim(t)
		rig.w.releaseUnownedPods(context.Background())
		teardown = idleRigUnownedTeardown
	} else {
		rig.w.releaseIdlePods(context.Background())
	}
	rig.wantEveryHeadMarked(t)

	rig.drain(t)

	rig.wantReadOnceWhole(t)
	if sent := mergedHeadsSent(rig.rt, "PodWorkspaceWork"); len(sent) != 1 || !slices.Equal(sent[0], []string{snapshotHead}) {
		t.Errorf("the launcher's reads of P were sent the merged heads %q, want one read sent the merge snapshot's head %s", sent, snapshotHead)
	}
	if c.keeps() {
		rig.wantKeptAfterEveryHead(t, logs, c, unowned)
		if declined := loggedMessages(t, logs.String(), releaseDeclinedLine); len(declined) == 1 {
			wantNamesTheMergedHead(t, "the decline's line", declined[0])
		}
		return
	}
	rig.wantReleasedAfterEveryHead(t, logs, teardown)
	if checked := loggedMessages(t, logs.String(), releaseCheckCleanLine); len(checked) == 1 {
		wantNamesTheMergedHead(t, "the check's line", checked[0])
	}
	if !unowned {
		if got := rig.machine.Claim(); !got.Released() {
			t.Errorf("the implementer = %s by %s, want it released with P", got.State, got.SuspendedBy)
		}
	}
}

// (h) over a squash-merged head, the idle release: the implementer is ready in P since the pause's
// stop, the release's check is P's launcher's read of every head, sent the merged head, and P goes.
func TestTheIdleReleaseLetsAPodAPauseStoppedARoleInOnTheSquashMergedHeadGo(t *testing.T) {
	t.Parallel()
	for _, c := range squashMergedReleaseCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			releaseOverASquashMergedHead(t, c, false)
		})
	}
}

// (h) over a squash-merged head, the release of a pod no claim owns: P's hold ended at the
// implementer's ready and every claim of P stopped again, so only the stop covers P; the release's
// check is P's launcher's read of every head, sent the merged head, and P goes.
func TestTheUnownedReleaseLetsAPodAPauseStoppedARoleInOnTheSquashMergedHeadGo(t *testing.T) {
	t.Parallel()
	for _, c := range squashMergedReleaseCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			releaseOverASquashMergedHead(t, c, true)
		})
	}
}
