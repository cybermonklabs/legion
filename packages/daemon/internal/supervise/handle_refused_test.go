package supervise

import (
	"context"
	"errors"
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
