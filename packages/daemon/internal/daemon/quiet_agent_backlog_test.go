package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// Two agents of an issue still in the workflow sit idle between turns, quiet far beyond the
// retired idle and backstop timers. The idle pass ends neither of them, even when it reaches their
// pod. A person's Backlog move then ends both launches and keeps both sessions.
func TestTheIdlePassLeavesAQuietAgentAndItsSiblingRunningUntilTheBacklogMove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newLeftPodRig(t, false)
	if !record.InWorkflow(rig.issue) {
		t.Fatalf("premise: %s must be in the workflow, stands %s at %s", rig.issue.Key, rig.issue.Phase, rig.issue.Status)
	}

	sibling := mustClaimToken(t, rig.issue.Key, claim.RoleImplementer)
	locator, err := rig.rt.Spawn(ctx, runtime.SpawnSpec{Claim: sibling, Role: claim.RoleImplementer})
	if err != nil {
		t.Fatalf("mint the sibling's locator: %v", err)
	}
	stored := supervise.Claim{Token: sibling, Project: "legion", Tree: rig.issue.Tree, Issue: rig.issue.Key,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
		State: supervise.StateIdle, Locator: &locator, Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl",
		PluginContract: api.DaemonAPIVersion()}
	if _, err := rig.st.PutClaim(ctx, stored); err != nil {
		t.Fatalf("seed the sibling implementer: %v", err)
	}
	if _, err := rig.sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatalf("restore the sibling implementer: %v", err)
	}
	siblingMachine, ok := rig.sup.Machine(sibling)
	if !ok {
		t.Fatalf("no machine for %s", sibling)
	}
	agents := map[claim.Token]*supervise.Machine{rig.token: rig.machine, sibling: siblingMachine}
	sessions := map[claim.Token]string{rig.token: "ses-planner", sibling: "ses-implementer"}

	// Quiet for 50 hours: past the retired idle release, its backstop and every retired worker timer.
	if _, err := rig.pool.Exec(ctx, `update claims set updated_at = now() - interval '50 hours',
		activity_at = now() - interval '50 hours', activity_background = false,
		activity_kinds = '', activity_next_reminder_at = null where issue = $1`, rig.issue.Key); err != nil {
		t.Fatalf("leave both agents quiet: %v", err)
	}
	queued := rig.queuedBy(t, func() {
		for range 3 {
			idlePasses(rig)
			rig.w.closeLeftPod(ctx, rig.issue.Key)
		}
	})
	if len(queued) != 0 {
		t.Fatalf("idle passes over the quiet agents of %s, an issue in the workflow, queued %v; want nothing", rig.issue.Key, queued)
	}
	rig.drain(t)
	for token, machine := range agents {
		if got := machine.Claim(); (got.State != supervise.StateIdle && got.State != supervise.StateReady) || got.Locator == nil || got.Session != sessions[token] {
			t.Fatalf("%s after the idle passes is %s with process %+v on %q; want it live between turns on %q",
				token, got.State, got.Locator, got.Session, sessions[token])
		}
		if got := rig.storedClaim(t, token); got.State == supervise.StateQueued || got.Locator == nil {
			t.Fatalf("stored %s after the idle passes is %s with process %+v; want it live", token, got.State, got.Locator)
		}
	}
	if asked := rig.rt.teardownsAsked(); len(asked) != 0 {
		t.Fatalf("teardowns asked before the Backlog move = %v, want none", asked)
	}
	for _, method := range []string{"Stop", "Release"} {
		if calls := rig.rt.CallsOf(method); len(calls) != 0 {
			t.Fatalf("runtime %s calls before the Backlog move = %d, want none", method, len(calls))
		}
	}

	parkChild(t, rig)
	rig.drain(t)
	for token, machine := range agents {
		if got := machine.Claim(); got.State != supervise.StateQueued || got.Locator != nil || got.Session != sessions[token] {
			t.Fatalf("%s after the Backlog move is %s with process %+v on %q; want its launch ended and its session %q kept",
				token, got.State, got.Locator, got.Session, sessions[token])
		}
		if got := rig.storedClaim(t, token); got.State != supervise.StateQueued || got.Locator != nil || got.Session != sessions[token] {
			t.Fatalf("stored %s after the Backlog move is %s with process %+v on %q; want it queued with no process and its session kept",
				token, got.State, got.Locator, got.Session)
		}
	}
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue"}) {
		t.Fatalf("teardowns asked by the Backlog move = %v, want its one Sandbox suspension", asked)
	}
}
