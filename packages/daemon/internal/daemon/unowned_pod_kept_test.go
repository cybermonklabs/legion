package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAnIssueWithNoLiveClaimKeepsItsPodPastTheQuietPeriod(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newIdleRig(t)
	if _, err := rig.pool.Exec(ctx, `update claims set state = 'failed', locator = null, updated_at = now() - interval '30 minutes'
		where token = $1`, string(rig.token)); err != nil {
		t.Fatalf("fail the implementer: %v", err)
	}
	rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, runtime.WorkspaceWork{Head: "f2f134541b30dfa5160a5d1ce5e17b76c967c661"})

	for pass := range 3 {
		if queued := rig.queuedBy(t, func() { rig.w.idlePass(ctx) }); len(queued) != 0 {
			t.Fatalf("idle pass %d over a pod no claim owns, quiet for 30 minutes, queued %v, want nothing: no idle pass shuts a pod down (R36)",
				pass+1, queued)
		}
		rig.drain(t)
	}
	if asked := rig.rt.teardownsAsked(); len(asked) != 0 {
		t.Fatalf("teardowns = %v, want none: the pod of an issue in the workflow stays until its issue stops or closes", asked)
	}
	if c, found, err := rig.st.ReadClaim(ctx, rig.token); err != nil || !found || c.State != supervise.StateFailed {
		t.Fatalf("the implementer is %+v (found %t, %v), want it left failed", c, found, err)
	}
}
