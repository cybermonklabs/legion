package admit

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAnA2RootPastTheGateBoundGetsNoA1DesignGateReminder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode string
		notices    int
	}{
		{name: "control: an a1 root past the bound", mode: "a1", notices: 1},
		{name: "an a2 root past the bound", mode: "a2", notices: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := quiet(t, 1)
			const root = "LEGION-830"
			fixture := architectWakeRoot(root)
			since := fixedNow.Add(-workflow.ArchitectGateWake - 2*time.Minute)
			fixture.admittedAt, fixture.raisedAt, fixture.queuedAt = since, since, since
			seedArchitectWakeRoot(t, pool, fixture)
			if _, err := pool.Exec(context.Background(), `update issues set mode = $2 where key = $1`, root, tc.mode); err != nil {
				t.Fatalf("set %s's mode to %s: %v", root, tc.mode, err)
			}
			if got := issue(t, pool, root).Engine.Mode; got != tc.mode {
				t.Fatalf("%s reads mode %q after the update, want %q: this case proves nothing", root, got, tc.mode)
			}
			applySweep(t, pool, admission, "a2-stall-1")
			applySweep(t, pool, admission, "a2-stall-2")
			notices := gateNotices(t, pool, root, record.DesignGateOverdueNotice)
			if len(notices) != tc.notices {
				t.Fatalf("%s in mode %s, %v past admission with no design gate, queued %d DesignGateOverdueNotice (%+v), want %d",
					root, tc.mode, workflow.ArchitectGateWake+2*time.Minute, len(notices), notices, tc.notices)
			}
		})
	}
}
