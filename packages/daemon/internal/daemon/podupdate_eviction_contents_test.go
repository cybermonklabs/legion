package daemon

import (
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// A due update takes the pod whatever its workspace holds. The pod's work is published in one case,
// left uncommitted in the next and committed but unpushed in the last, and a reader that asked would
// see each; the round asks none. In each case it evicts the original pod by the identifier that its
// claim recorded, writes no ask, posts no message and tells the controller nothing.
func TestADueUpdateEvictsAPublishedADirtyAndAnUnpushedPodAlikeAndReadsNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		work runtime.WorkspaceWork
	}{
		{"published work", runtime.WorkspaceWork{}},
		{"uncommitted files", runtime.WorkspaceWork{Changed: true}},
		{"an unpushed commit", runtime.WorkspaceWork{Count: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const role = claim.RoleImplementer
			rig := newPodUpdateRig(t, readyWorker(role))
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, tc.work)
			rig.workers[role].SetUnpushedWork(runtime.UnpushedWork{Commits: tc.work.Count, WorkingCopyChanged: tc.work.Changed})
			rig.drifts(podUpdateDrift)

			rig.tick()
			rig.awaitRound(role, podUpdateRound)
			calls := rig.awaitReplacement(1, "once nothing but the workspace's contents could hold it")
			wantEvictedOriginal(t, calls, rig.tokens[role])
			rig.awaitClaim(role, "its round to end with the eviction", func(c supervise.Claim) bool { return c.UpdateRound == "" })

			wantNoWorkspaceRead(t, rig.rt, rig.workers[role])
			if asks := rig.rows(record.OutboxKindUpdateAsk); len(asks) != 0 {
				t.Errorf("the round queued %d update asks, want none: a due update needs no consent", len(asks))
			}
			if messages := rig.messages(); len(messages) != 0 {
				t.Errorf("the round posted %q, want no message about the pod's contents", messages)
			}
			if notices := rig.notices(); len(notices) != 0 {
				t.Errorf("the round told the controller %+v, want nothing about the pod's contents", notices)
			}
		})
	}
}

// Kubernetes may refuse an eviction, as under a disruption budget. The refused pod stays with its
// round open, and each later sweep that finds the replacement still due asks again for the same pod
// by the same identifier, until an eviction is accepted. Only then does the round end.
func TestARefusedEvictionKeepsTheRoundAndEachRetryNamesTheOriginalPod(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(role))
	rig.rt.FailReplacePod(fmt.Errorf("evict pod legion-legion-484 (%s): a disruption budget holds it: %w", podUpdatePod, runtime.ErrEvictionRefused))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(role, podUpdateRound)
	rig.awaitReplacement(1, "the first eviction, which Kubernetes refuses")
	for range 3 {
		rig.clock.advance(time.Minute)
		rig.settleAll()
		rig.tick()
	}
	if c := rig.claimOf(role); c.UpdateRound != podUpdateRound || podOf(c.Locator) != podUpdatePod {
		t.Fatalf("after the refusals the implementer is in round %q in pod %s, want round %s open over the original pod %s",
			c.UpdateRound, podOf(c.Locator), podUpdateRound, podUpdatePod)
	}
	refused := rig.replacements()
	if len(refused) < 2 {
		t.Fatalf("the sweeps after the refusal asked for %d evictions in all, want each sweep to ask again", len(refused))
	}
	wantEvictedOriginal(t, refused, rig.tokens[role])

	rig.rt.FailReplacePod(nil)
	rig.clock.advance(time.Minute)
	rig.settleAll()
	rig.tick()
	rig.awaitClaim(role, "its round to end once an eviction is accepted", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	accepted := rig.replacements()
	if len(accepted) <= len(refused) {
		t.Fatalf("the round ended after %d evictions, the same as the %d refused ones, want it to end only on an accepted one", len(accepted), len(refused))
	}
	wantEvictedOriginal(t, accepted, rig.tokens[role])
}

// The holds of a planned replacement do not delay a Backlog stop. The round's pod is held by the
// implementer's turn and by the tester's background work, and a Backlog stop of the implementer still
// cuts its turn and ends its process at once. The stop is no eviction: the held pod stays.
func TestABacklogStopEndsAnAgentAtOnceWhileTheRoundsHoldsKeepItsPod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateWorking, session: true, inPod: true, contract: api.DaemonAPIVersion()},
		readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.reportsBackgroundWork(claim.RoleTester, "subagent")
	rig.sweepSettled()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times while a turn and background work held it", len(calls))
	}
	stops := len(rig.rt.CallsOf("Stop"))

	token := rig.tokens[claim.RoleImplementer]
	stop := mustOutboxRow(t, podUpdateIssue, record.SuperviseRequest{Op: "end_session", Tree: podUpdateIssue, Role: claim.RoleImplementer, Claim: token,
		Generation: 1, CutsTurn: true, Reason: podUpdateIssue + " moved to Backlog"}, time.Now())
	if err := rig.lane.execute(rig.ctx, stop); err != nil {
		t.Fatalf("the Backlog stop of the implementer in a held round = %v, want it to end the implementer at once", err)
	}
	ended := rig.awaitClaim(claim.RoleImplementer, "the Backlog stop to end it in its turn", func(c supervise.Claim) bool { return c.State == supervise.StateQueued })
	if !ended.EndedWork.Turn || len(rig.rt.CallsOf("Stop")) != stops+1 {
		t.Fatalf("the implementer after the Backlog stop has ended work %+v and %d new stops, want its turn cut and one stop", ended.EndedWork, len(rig.rt.CallsOf("Stop"))-stops)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the Backlog stop evicted the pod %d times, want the tester's background work to keep it", len(calls))
	}
}

func wantEvictedOriginal(t *testing.T, calls []fake.Call, token claim.Token) {
	t.Helper()
	for i, call := range calls {
		if call.Pod.Claim != token || podOf(call.Pod.Locator) != podUpdatePod {
			t.Fatalf("eviction %d named the process %s in pod %s, want the %s's recorded pod %s", i, call.Pod.Claim, podOf(call.Pod.Locator), token, podUpdatePod)
		}
	}
}

func wantNoWorkspaceRead(t *testing.T, rt *fake.Runtime, conn *fake.Conn) {
	t.Helper()
	direct, launcher, pod := len(conn.UnpushedReads()), len(rt.CallsOf("WorkspaceWork")), len(rt.CallsOf("PodWorkspaceWork"))
	if direct+launcher+pod != 0 {
		t.Errorf("the round read the workspace: %d unpushed-work reads through the agent, %d workspace reads through the launcher for the agent, %d for the pod; want none",
			direct, launcher, pod)
	}
}
