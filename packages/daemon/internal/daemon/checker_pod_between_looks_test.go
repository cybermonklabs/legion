package daemon

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAWaitingCheckersPodIsNotTornDownBetweenLooks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newIdleRig(t)
	checker := mustClaimToken(t, rig.issue.Key, claim.RoleTester)
	if _, err := rig.st.PutClaim(ctx, supervise.Claim{Token: checker, Project: "legion", Tree: rig.issue.Tree,
		Issue: rig.issue.Key, Role: claim.RoleTester, TreeEpoch: 1, Generation: 1,
		State: supervise.StateQueued, Session: "ses-checker"}); err != nil {
		t.Fatalf("store the waiting checker: %v", err)
	}
	check := openCheck(rig.issue, "a-merged-commit")
	check.Role, check.LookOpen = claim.RoleTester, false
	wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	check.WakeAt = &wake
	putProductionCheck(t, rig.pool, rig.issues, check)
	before := readCheckOpenedAt(t, rig.pool, rig.issues, check)
	rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, runtime.WorkspaceWork{Head: "f2f134541b30dfa5160a5d1ce5e17b76c967c661"})

	if err := rig.machine.Handle(ctx, supervise.StreamTurnStart{Claim: rig.token}); err != nil {
		t.Fatalf("start the independent role's turn: %v", err)
	}
	rig.machine.Wait()
	if queued := rig.queuedBy(t, func() { rig.w.idlePass(ctx) }); len(queued) != 0 {
		t.Fatalf("an idle pass during a live role's turn queued %v, want nothing", queued)
	}
	rig.drain(t)
	if asked := rig.rt.teardownsAsked(); len(asked) != 0 {
		t.Fatalf("a live role's pod was taken: teardowns %v", asked)
	}
	if c, found, err := rig.st.ReadClaim(ctx, rig.token); err != nil || !found || c.State != supervise.StateWorking || c.Locator == nil {
		t.Fatalf("the independent role is %+v (found %t, %v), want it live in its pod", c, found, err)
	}
	if err := rig.machine.Handle(ctx, supervise.StreamTurnEnd{Claim: rig.token}); err != nil {
		t.Fatalf("end the independent role's turn: %v", err)
	}
	rig.machine.Wait()

	if _, err := rig.pool.Exec(ctx, `update claims set state = 'failed', locator = null, updated_at = now() - interval '30 minutes'
		where token = $1`, string(rig.token)); err != nil {
		t.Fatalf("stop the independent role: %v", err)
	}
	if _, err := rig.pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes' where token = $1`,
		string(checker)); err != nil {
		t.Fatalf("leave the waiting checker quiet: %v", err)
	}
	for pass := range 3 {
		if queued := rig.queuedBy(t, func() { rig.w.idlePass(ctx) }); len(queued) != 0 {
			t.Fatalf("idle pass %d between the checker's looks queued %v, want nothing: no pass tears a pod down between production checks (R36)",
				pass+1, queued)
		}
		rig.drain(t)
	}
	if asked := rig.rt.teardownsAsked(); len(asked) != 0 {
		t.Fatalf("teardowns between the checker's looks = %v, want none: the waiting checker's pod stays", asked)
	}
	if got := readCheckOpenedAt(t, rig.pool, rig.issues, check); !reflect.DeepEqual(got, before) {
		t.Fatalf("the idle passes changed the waiting check: %+v -> %+v", before, got)
	}
	if c, found, err := rig.st.ReadClaim(ctx, checker); err != nil || !found || c.State != supervise.StateQueued || c.Session != "ses-checker" {
		t.Fatalf("the waiting checker is %+v (found %t, %v), want it queued with its session kept", c, found, err)
	}
}
