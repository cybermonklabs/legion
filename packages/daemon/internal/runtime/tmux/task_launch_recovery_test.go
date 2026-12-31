package tmux

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestRealTmuxFindsOnlyTheExactTaskProcessAfterDaemonRestart(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	spec := r.spec("LEGION-4", "LEGION-4", claim.RoleImplementer)
	spec.Generation = 17
	original, err := r.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	sibling := r.spec("LEGION-4", "LEGION-4", claim.RoleTester)
	sibling.Generation = spec.Generation
	if _, err := r.rt.Spawn(ctx, sibling); err != nil {
		t.Fatal(err)
	}
	restarted := r.newRuntime()
	finder, ok := any(restarted).(interface {
		FindTaskProcess(context.Context, claim.Token, uint64) (runtime.Locator, bool, error)
	})
	if !ok {
		t.Fatal("the restarted tmux runtime cannot find a task process without a locator")
	}
	found, live, err := finder.FindTaskProcess(ctx, spec.Claim, spec.Generation)
	if err != nil || !live || found.Incarnation != original.Incarnation || found.Tmux == nil || *found.Tmux != *original.Tmux {
		t.Fatalf("recover generation %d = %+v, %t, %v, want %+v", spec.Generation, found, live, err, original)
	}
	if wrong, live, err := finder.FindTaskProcess(ctx, spec.Claim, spec.Generation-1); err != nil || live {
		t.Fatalf("wrong generation recovered %+v, %t, %v", wrong, live, err)
	}
}
