package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestActualStartFailureIsRecordedBeforeBackoff(t *testing.T) {
	h := newHarness(t)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom})
	identity := StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 2, Kind: "step", Subject: "LEGION-208/a/1/tester/1", Episode: 17}
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	var recorded StartObligation
	var recordedErr string
	h.m.deps.RecordStartFailure = func(_ context.Context, token claim.Token, got StartObligation, _ uint64, text string) (bool, error) {
		if token != testToken {
			t.Errorf("claim = %s, want %s", token, testToken)
		}
		recorded, recordedErr = got, text
		return true, nil
	}
	h.store.onPut = func(c Claim) {
		if c.Budgets.LaunchFailures == 1 {
			if recorded != identity || recordedErr != errBoom.Error() {
				t.Errorf("before backoff recorded %+v %q, want %+v %q", recorded, recordedErr, identity, errBoom)
			}
			cancel()
		}
	}
	_ = h.m.Handle(ctx, RequestSpawn{Claim: testToken, From: WorkflowLaunch(1),
		Start: StartWork{Phase: phase.Implementing, Generation: 1, Obligation: identity}})
	if recorded != identity || recordedErr != errBoom.Error() {
		t.Fatalf("recorded %+v %q, want the actual failure of %+v", recorded, recordedErr, identity)
	}
}

func TestStartFailureRecorderIgnoresSuccessWaitAndMissingIdentity(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failure  error
		identity StartObligation
	}{
		{"successful start", nil, StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 1, Kind: "step", Subject: "LEGION-208/a/1/tester/1", Episode: 17}},
		{"spec wait", ErrLaunchWaits, StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 1, Kind: "step", Subject: "LEGION-208/a/1/tester/1", Episode: 17}},
		{"unidentified failure", errBoom, StartObligation{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if errors.Is(tc.failure, ErrLaunchWaits) {
				h.specs.err = tc.failure
			} else if tc.failure != nil {
				h.rt.ScriptSpawn(fake.SpawnResult{Err: tc.failure}, fake.SpawnResult{Err: tc.failure}, fake.SpawnResult{Err: tc.failure})
			}
			calls := 0
			h.m.deps.RecordStartFailure = func(context.Context, claim.Token, StartObligation, uint64, string) (bool, error) {
				calls++
				return true, nil
			}
			_ = h.m.Handle(h.ctx, RequestSpawn{Claim: testToken, From: WorkflowLaunch(1),
				Start: StartWork{Phase: phase.Implementing, Generation: 1, Obligation: tc.identity}})
			if calls != 0 {
				t.Fatalf("recorded %d start failures, want none", calls)
			}
		})
	}
}

func TestUnavailableFailureRecordDoesNotBlockNextLaunch(t *testing.T) {
	h := newHarness(t)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom})
	identity := StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 2, Kind: "step", Subject: "LEGION-208/a/1/tester/1", Episode: 17}
	h.m.deps.RecordStartFailure = func(context.Context, claim.Token, StartObligation, uint64, string) (bool, error) {
		return false, errors.New("the failure store is unavailable")
	}
	err := h.m.Handle(h.ctx, RequestSpawn{Claim: testToken, From: WorkflowLaunch(1),
		Start: StartWork{Phase: phase.Implementing, Generation: 1, Obligation: identity}})
	starts := 0
	for _, call := range h.rt.Calls() {
		if call.Method == "Spawn" || call.Method == "Resume" {
			starts++
		}
	}
	if err != nil || starts != 2 {
		t.Fatalf("launch after unavailable diagnostic store = %v, starts %d; want a successful second start", err, starts)
	}
}
