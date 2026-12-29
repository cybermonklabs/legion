package daemon

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

var mergedHeadWork = runtime.WorkspaceWork{Head: snapshotHead, Commits: []string{snapshotHead}, Count: 1}

func madeAt(contract int) sandbox.PodContract {
	return sandbox.PodContract{Pod: podUpdatePod, Recorded: strconv.Itoa(contract), Present: true}
}

var madeWithNoRecord = sandbox.PodContract{Pod: podUpdatePod}

func mergedHeadsRound() string {
	return runtime.BreakingDrift + fmt.Sprintf("pod %s was made before workspace-merged-heads (contract %d), and the issue's record names 1 merged head(s)",
		podUpdatePod, api.DaemonAPIWorkspaceMergedHeads())
}

func TestAPodBelowTheMergedHeadsEntryIsReplacedWhereItsRecordNamesAMergedHead(t *testing.T) {
	t.Parallel()
	entry := api.DaemonAPIWorkspaceMergedHeads()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for _, tc := range []struct {
		name string
		made sandbox.PodContract
	}{
		{name: "recorded below the entry", made: madeAt(entry - 1)},
		{name: "recording no maker", made: madeWithNoRecord},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: tc.made}},
				readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			recordMergeSnapshot(t, rig.pool, rig.records, podUpdateIssue, 7, snapshotHead)
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, mergedHeadWork)
			rig.podAwaited = true

			rig.tick()
			for _, role := range roles {
				if c := rig.awaitRound(role, podUpdateRound); c.UpdateReasons != mergedHeadsRound() || !runtime.Breaks(c.UpdateReasons) {
					t.Errorf("the %s's round records reasons %q, want %q, which breaks the pod", role, c.UpdateReasons, mergedHeadsRound())
				}
			}
			opened := loggedMessages(t, rig.logs.String(), roundOpensLine)
			if len(opened) != 1 || !strings.Contains(fmt.Sprint(opened[0]["kinds"]), string(runtime.DriftMergedHeads)) {
				t.Errorf("the sweep wrote the lines %v that open a round, want one naming the kind %s", opened, runtime.DriftMergedHeads)
			}

			rig.answerAskedRound(roles...)
			rig.awaitReplacement(1, "of a pod below the merged-heads entry whose read answers the merged head as work")
			rig.wantToldOnceNaming("of the replacement over the merged head its read counted", snapshotHead)
			if calls := rig.rt.CallsOf("WorkspaceWork"); len(calls) != 1 || !slices.Equal(calls[0].MergedHeads, []string{snapshotHead}) {
				t.Errorf("the round's reads = %+v, want one sent the merged head %s", calls, snapshotHead)
			}
			if reason, _ := rig.keptReason(); reason != "" {
				t.Errorf("the round recorded a keep %q, want none: it replaced the pod", reason)
			}
		})
	}
}

func TestNoMergedHeadsKindForAPodAtTheEntryOrARecordThatNamesNoMergedHead(t *testing.T) {
	t.Parallel()
	entry := api.DaemonAPIWorkspaceMergedHeads()
	for _, tc := range []struct {
		name   string
		made   sandbox.PodContract
		merged bool
	}{
		{name: "a pod recorded at the entry whose record names a merged head", made: madeAt(entry), merged: true},
		{name: "a pod recorded below the entry whose record names no merged head", made: madeAt(entry - 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: tc.made}},
				readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			if tc.merged {
				recordMergeSnapshot(t, rig.pool, rig.records, podUpdateIssue, 7, snapshotHead)
			}
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, mergedHeadWork)
			rig.podAwaited = true

			rig.sweepsSettled(3)
			rig.wantNoRound("three sweeps over " + tc.name)
			if reads := rig.workspaceReads(); reads != 0 {
				t.Errorf("the workspace was read %d times, want none: no round opened", reads)
			}
		})
	}
}

func (r *podUpdateRig) mergedHeadsUnreadable() func() {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, "alter table pull_requests rename to pull_requests_unreadable"); err != nil {
		r.t.Fatalf("make the merged heads unreadable: %v", err)
	}
	return func() {
		r.t.Helper()
		if _, err := r.pool.Exec(r.ctx, "alter table pull_requests_unreadable rename to pull_requests"); err != nil {
			r.t.Fatalf("make the merged heads readable again: %v", err)
		}
	}
}

func TestAFailedReadOfTheMergedHeadsReadsThePodAsUnread(t *testing.T) {
	t.Parallel()
	entry := api.DaemonAPIWorkspaceMergedHeads()
	const readFailed = "supervise: read the merged heads of this issue's record"

	t.Run("a pod below the entry", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: madeAt(entry - 1)}}, readyWorker(claim.RoleImplementer))
		recordMergeSnapshot(t, rig.pool, rig.records, podUpdateIssue, 7, snapshotHead)
		rig.drifts(podUpdateDrift)
		readable := rig.mergedHeadsUnreadable()

		rig.sweepsSettled(3)
		rig.wantNoRound("three sweeps while the merged heads cannot be read")
		if failed := loggedMessages(t, rig.logs.String(), readFailed); len(failed) == 0 {
			t.Errorf("the sweep logged no line %q", readFailed)
		}

		readable()
		rig.tick()
		c := rig.awaitRound(claim.RoleImplementer, podUpdateRound)
		if !strings.Contains(c.UpdateReasons, podUpdateDrift) || !strings.Contains(c.UpdateReasons, strings.TrimPrefix(mergedHeadsRound(), runtime.BreakingDrift)) {
			t.Errorf("the round once the heads can be read records reasons %q, want the account's and the merged heads'", c.UpdateReasons)
		}
	})

	t.Run("control: a pod at the entry", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: madeAt(entry)}}, readyWorker(claim.RoleImplementer))
		recordMergeSnapshot(t, rig.pool, rig.records, podUpdateIssue, 7, snapshotHead)
		rig.drifts(podUpdateDrift)
		rig.mergedHeadsUnreadable()

		rig.tick()
		if c := rig.awaitRound(claim.RoleImplementer, podUpdateRound); c.UpdateReasons != recordedReasons(podUpdateDrift) {
			t.Errorf("the round over a pod at the entry records reasons %q, want the account's alone, %q", c.UpdateReasons, recordedReasons(podUpdateDrift))
		}
		if failed := loggedMessages(t, rig.logs.String(), readFailed); len(failed) != 0 {
			t.Errorf("the sweep logged %v, want no read of the merged heads for a pod at the entry", failed)
		}
	})
}

func TestABootReadingByIssueGivesAPodBelowTheMergedHeadsEntryItsKind(t *testing.T) {
	t.Parallel()
	member := podlessMember(claim.RoleImplementer, supervise.StateLaunching, false)
	member.round, member.reasons = podUpdateRound, imageDrift
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: madeAt(api.DaemonAPIWorkspaceMergedHeads() - 1)}}, member)
	recordMergeSnapshot(t, rig.pool, rig.records, podUpdateIssue, 7, snapshotHead)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.rt.ScriptIssuePodDrift(podUpdateIssue)

	rig.tick()
	rig.awaitPosted(claim.RoleImplementer)
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateReasons != mergedHeadsRound() {
		t.Errorf("the round after the boot reading = %q reasons %q, want it kept open %q over %q", c.UpdateRound, c.UpdateReasons, podUpdateRound, mergedHeadsRound())
	}
	if asked := rig.byIssueAsks(); len(asked) != 0 {
		t.Errorf("the runtime was asked to replace the pod by issue %+v, want nothing: the round's member holds an unanswered ask", asked)
	}
}

func TestABootReadingByIssueGivesNoMergedHeadsKindWhereTheRecordNamesNone(t *testing.T) {
	t.Parallel()
	member := podlessMember(claim.RoleImplementer, supervise.StateLaunching, false)
	member.round, member.reasons = podUpdateRound, imageDrift
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: madeAt(api.DaemonAPIWorkspaceMergedHeads() - 1)}}, member)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.rt.ScriptIssuePodDrift(podUpdateIssue)

	rig.tick()
	rig.awaitPosted(claim.RoleImplementer)
	if c := rig.claimOf(claim.RoleImplementer); strings.Contains(c.UpdateReasons, "workspace-merged-heads") || runtime.Breaks(c.UpdateReasons) {
		t.Errorf("the round after the boot reading = %q reasons %q, want no merged-heads reason and none that breaks the pod: the issue's record names no merged head", c.UpdateRound, c.UpdateReasons)
	}
	if asked := rig.byIssueAsks(); len(asked) != 0 {
		t.Errorf("the runtime was asked to replace the pod by issue %+v, want nothing: the drift only drains, and the round's member holds an unanswered ask", asked)
	}
}
