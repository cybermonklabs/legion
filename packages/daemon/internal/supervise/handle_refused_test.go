package supervise

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestAStaleRuntimeHandleEndsOnceWithoutCharging(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refusal error
		want    []string
	}{
		{"stale", runtime.ErrStaleHandle, []string{"failed/stale_handle"}},
		{"current", nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHarnessOf(t, rootClaim())
			var facts []string
			h.m.deps.RecordEngineEnd = func(_ context.Context, _ Claim, status, cause string) error {
				facts = append(facts, status+"/"+cause)
				return nil
			}
			if row.refusal != nil {
				h.rt.ScriptSpawn(fake.SpawnResult{Err: row.refusal})
			}
			if err := h.handle(RequestSpawn{Claim: rootToken}); !errors.Is(err, row.refusal) {
				t.Fatalf("spawn error = %v, want %v", err, row.refusal)
			}
			if !reflect.DeepEqual(facts, row.want) {
				t.Fatalf("terminal facts = %v, want %v", facts, row.want)
			}
			if row.refusal != nil {
				h.wantState(StateFailed)
			}
			h.wantCalls("Spawn", 1)
			h.wantBudgets(Budgets{})
		})
	}
}

func TestCheckoutMismatchIsReported(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	var facts []string
	h.m.deps.RecordEngineEnd = func(_ context.Context, _ Claim, status, cause string) error {
		facts = append(facts, status+"/"+cause)
		return nil
	}
	refusal := fmt.Errorf("commit is not in the ref: %w", runtime.ErrCheckoutMismatch)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: refusal})
	if err := h.handle(RequestSpawn{Claim: rootToken}); !errors.Is(err, refusal) {
		t.Fatalf("spawn error = %v, want %v", err, refusal)
	}
	if !reflect.DeepEqual(facts, []string{"failed/checkout_mismatch"}) {
		t.Fatalf("terminal facts = %v, want failed/checkout_mismatch", facts)
	}
	h.wantState(StateFailed)
	h.wantCalls("Spawn", 1)
	if got := h.m.claim.LastStartFailure; got != refusal.Error() {
		t.Fatalf("failure detail = %q, want %q", got, refusal)
	}
}

func TestCheckoutMismatchObservedAfterSandboxStart(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	var facts []string
	h.m.deps.RecordEngineEnd = func(_ context.Context, _ Claim, status, cause string) error {
		facts = append(facts, status+"/"+cause)
		return nil
	}
	h.launch()
	const detail = "commit is not reachable from the requested ref"
	h.must(RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), At: h.clock.Now(), Kind: runtime.Gone, CheckoutMismatch: true, Detail: detail,
	}})
	if !reflect.DeepEqual(facts, []string{"failed/checkout_mismatch"}) {
		t.Fatalf("terminal facts = %v, want failed/checkout_mismatch", facts)
	}
	h.wantState(StateFailed)
	h.wantCalls("Spawn", 1)
	if got := h.m.claim.LastStartFailure; got != detail {
		t.Fatalf("failure detail = %q, want %q", got, detail)
	}
}
