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
		name     string
		refusal  error
		want     []ClaimEndKind
		relaunch bool
	}{
		{"stale", runtime.ErrStaleHandle, []ClaimEndKind{ClaimEndStaleHandle}, false},
		{"stale after relaunch", runtime.ErrStaleHandle, []ClaimEndKind{ClaimEndStaleHandle}, true},
		{"current", nil, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := rootClaim()
			previous := runtime.Locator{Claim: rootToken, Runtime: runtime.RuntimeTmux, Incarnation: "4242:77",
				Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%2"}}
			if row.relaunch {
				c.Locator = &previous
			}
			h := newHarnessOf(t, c)
			var facts []ClaimEndKind
			h.m.deps.RecordClaimEnd = func(_ context.Context, _ Claim, kind ClaimEndKind) error {
				facts = append(facts, kind)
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
			if row.relaunch {
				if got := h.wantCalls("Suspend", 1)[0].Locator; !reflect.DeepEqual(got, previous) {
					t.Fatalf("stopped %+v, want previous process %+v", got, previous)
				}
			} else {
				h.wantCalls("Suspend", 0)
			}
			h.wantBudgets(Budgets{})
		})
	}
}
