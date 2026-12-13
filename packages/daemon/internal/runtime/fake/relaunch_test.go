package fake

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestDurableStopScriptsKeepTheSavedTargetAndDispatch(t *testing.T) {
	t.Parallel()
	r := NewRuntime()
	ctx := context.Background()
	token := claim.ControllerToken("acme")
	loc, err := r.Spawn(ctx, runtime.SpawnSpec{Claim: token})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := r.PrepareRelaunchStop(ctx, loc, claim.RoleController, 3, runtime.BackendOmp, false, "attempt")
	if err != nil {
		t.Fatal(err)
	}
	plan, err = plan.WithDispatch("nonce", 1)
	if err != nil {
		t.Fatal(err)
	}
	r.ScriptContinueRelaunchStop(ContinueResult{Kind: runtime.RelaunchStopEnded, Observation: runtime.Observation{EndSource: runtime.ProcessEndTerminalPod}})
	finding, err := r.ContinueRelaunchStop(ctx, plan, false)
	if err != nil || finding.Observation.Locator.Incarnation != loc.Incarnation || finding.Observation.EndSource != runtime.ProcessEndTerminalPod {
		t.Fatalf("scripted end = %+v, %v", finding, err)
	}
	calls := r.CallsOf("ContinueRelaunchStop")
	if len(calls) != 1 || calls[0].MaySend || calls[0].DispatchID != "nonce" || calls[0].DispatchSequence != 1 || len(calls[0].Plan) == 0 {
		t.Fatalf("recorded call = %+v", calls)
	}
	r.FailSuspend(errors.New("possible effect"))
	if finding, err := r.ContinueRelaunchStop(ctx, plan, true); err == nil || finding.Kind != runtime.RelaunchStopUnresolved {
		t.Fatalf("failed stop = %+v, %v; want unresolved", finding, err)
	}
}
