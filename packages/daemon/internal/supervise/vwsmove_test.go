package supervise

import (
	"context"
	"errors"
	"testing"
)

func TestMoveWaitsForIdleRoles(t *testing.T) {
	t.Parallel()
	idle, busy := newHarness(t), newHarness(t)
	idle.reach(StateReady)
	busy.reach(StateWorking)
	calls := 0
	move := func(context.Context) error { calls++; return nil }
	machines := []*Machine{idle.m, busy.m}
	granted, err := WithWorkspaceMove(idle.ctx, machines, move)
	if err != nil || granted || calls != 0 {
		t.Fatalf("busy window = %t, %v, calls %d", granted, err, calls)
	}
	busy.reach(StateIdle)
	granted, err = WithWorkspaceMove(idle.ctx, machines, move)
	if err != nil || !granted || calls != 1 {
		t.Fatalf("idle window = %t, %v, calls %d", granted, err, calls)
	}
	idle.relaunched()
	busy.relaunched()
	for _, h := range []*harness{idle, busy} {
		resumes := h.wantCalls("Resume", 1)
		if resumes[0].Spec.ResumeSessionFile != sessionFile {
			t.Fatalf("resume = %+v", resumes[0])
		}
	}
}

func TestMoveRefusalStillResumesRoles(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	refused := errors.New("BUSY: holder pid 812")
	granted, err := WithWorkspaceMove(h.ctx, []*Machine{h.m}, func(context.Context) error { return refused })
	if !granted || !errors.Is(err, refused) {
		t.Fatalf("refused window = %t, %v", granted, err)
	}
	h.wantCalls("Resume", 1)
}

func TestMoveHoldsEveryRoleDecisionUntilCompletion(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	granted, err := WithWorkspaceMove(h.ctx, []*Machine{h.m}, func(context.Context) error {
		if h.m.mu.TryLock() {
			h.m.mu.Unlock()
			t.Fatal("claim decisions can start during the move")
		}
		if len(h.rt.CallsOf("Resume")) != 0 {
			t.Fatal("role resumed before workspace_moved")
		}
		return nil
	})
	if err != nil || !granted {
		t.Fatalf("window = %t, %v", granted, err)
	}
	h.wantCalls("Resume", 1)
}

func TestMoveDoesNotWaitForUnstartedRoles(t *testing.T) {
	t.Parallel()
	idle, unstarted := newHarness(t), newHarness(t)
	idle.reach(StateReady)
	calls := 0
	granted, err := WithWorkspaceMove(idle.ctx, []*Machine{idle.m, unstarted.m}, func(context.Context) error { calls++; return nil })
	if !granted || err != nil || calls != 1 {
		t.Fatalf("idle pod with unstarted role = %t, %v, calls %d", granted, err, calls)
	}
	idle.wantCalls("Resume", 1)
	if calls := unstarted.rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("unstarted role launched by base move: %v", calls)
	}
}

func TestMoveWaitsForDeliveredPromptToTakeItsTurn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	called := false
	granted, err := WithWorkspaceMove(h.ctx, []*Machine{h.m}, func(context.Context) error { called = true; return nil })
	if granted || called || err != nil {
		t.Fatalf("prompt awaiting its turn = %t, called %t, %v", granted, called, err)
	}
}
