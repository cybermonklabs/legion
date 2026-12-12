package daemon

import (
	"fmt"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheHeapOfAMachineIsMeasured(t *testing.T) {
	// Not parallel: runtime.GC and runtime.ReadMemStats measure the process heap.
	r := newIssueRig(t)
	goruntime.GC()
	var before goruntime.MemStats
	goruntime.ReadMemStats(&before)
	const n = 1000
	for i := range n {
		issue := fmt.Sprintf("LEGION-%d", 10000+i)
		token, err := claim.NewToken(r.project, issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		c := supervise.Claim{
			Token: token, Project: r.project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
			State: supervise.StateIdle, Session: fmt.Sprintf("session-%d", i),
			Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:1", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}},
			Pending: &supervise.Delivery{ID: fmt.Sprintf("delivery-%d", i), Task: strings.Repeat("x", 4096), QueuedAt: time.Now()},
		}
		m, err := supervise.NewMachine(r.ctx, r.sup.deps, c)
		if err != nil {
			t.Fatal(err)
		}
		r.sup.mu.Lock()
		r.sup.add(token, m)
		r.sup.mu.Unlock()
	}
	goruntime.GC()
	var after goruntime.MemStats
	goruntime.ReadMemStats(&after)
	if after.HeapInuse <= before.HeapInuse {
		t.Fatalf("heap in use did not grow: before %d, after %d", before.HeapInuse, after.HeapInuse)
	}
	perMachine := (after.HeapInuse - before.HeapInuse) / n
	t.Logf("heap per machine: %d bytes", perMachine)
	if perMachine == 0 || perMachine >= 4<<20 {
		t.Fatalf("heap per machine %d is outside (0, 4 MiB)", perMachine)
	}
	goruntime.KeepAlive(r.sup)
}
