package supervise

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// A key's claim holds tester when no store holds its session. The missing resume starts one fresh
// agent on that same claim and reports the loss once. After registration, a return to implementer
// must resume the fresh session by file and id, never the lost session or a second fresh agent.
func TestALostSessionOfAKeyedAgentStartsItFreshForItsKey(t *testing.T) {
	const freshSession, freshFile = "ses_fresh", "/sessions/ses_fresh.jsonl"
	h := newBareHarness(t)
	var reported []Claim
	h.deps.SessionLost = func(c Claim, _ SessionLoss, _ string) { reported = append(reported, c) }
	keyed := queuedClaim()
	keyed.Role = claim.RoleTester
	h.store.PutClaim(h.ctx, keyed)
	h.start(keyed)
	h.reach(StateIdle)
	h.rt.ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: no OMP session anywhere", testToken, runtime.ErrSessionFileMissing)})

	h.observe(runtime.Gone)

	fresh := h.wantCalls("Spawn", 2)[1]
	if fresh.Spec.Claim != testToken || fresh.Spec.Role != claim.RoleTester || fresh.Spec.ResumeSessionFile != "" || fresh.Spec.ResumeSessionID != "" {
		t.Fatalf("fresh start = %+v, want %s as tester resuming nothing", fresh.Spec, testToken)
	}
	if len(reported) != 1 || reported[0].Token != testToken {
		t.Fatalf("session loss reports = %+v, want once with %s", reported, testToken)
	}
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: freshSession, SessionFile: freshFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: freshSession})
	if c := h.claim(); c.Session != freshSession || c.SessionFile != freshFile {
		t.Fatalf("registered claim = %+v, want fresh session %s at %s", c, freshSession, freshFile)
	}

	h.must(RequestSuspend{Claim: testToken, By: SuspendedByDaemon})
	if err := h.m.Rerole(stepStands(context.Background()), claim.RoleImplementer); err != nil {
		t.Fatalf("re-role the key's claim: %v", err)
	}
	h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase"})
	resumed := h.wantCalls("Resume", 2)[1]
	if resumed.Spec.Claim != testToken || resumed.Spec.Role != claim.RoleImplementer || resumed.Spec.ResumeSessionFile != freshFile || resumed.Spec.ResumeSessionID != freshSession {
		t.Fatalf("key's next step = %+v, want %s as implementer resuming %s at %s", resumed.Spec, testToken, freshSession, freshFile)
	}
	if spawns := h.calls("Spawn"); len(spawns) != 2 {
		t.Fatalf("spawns = %d, want no second fresh agent", len(spawns))
	}
	if len(reported) != 1 {
		t.Fatalf("session loss reported %d times, want once", len(reported))
	}
}
