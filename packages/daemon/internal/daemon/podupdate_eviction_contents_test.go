package daemon

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
