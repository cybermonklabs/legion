package admit

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestArchitectHandshakeStallDoesNotNotifyController(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerController(t, pool)
	admission := quiet(t, 1)
	const root = "LEGION-820"
	fixture := architectWakeRoot(root)
	fixture.queuedAt, fixture.confirmed = fixedNow.Add(-pastTheHandshake), false
	seedArchitectWakeRoot(t, pool, fixture)

	applySweep(t, pool, admission, "stalled-handshake")
	if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, []record.ArchitectStallArm{record.ArchitectTookNothing}) {
		t.Fatalf("state stall arms for %s = %v, want took nothing", root, arms)
	}
	if notices := architectWakes(t, pool, root); len(notices) != 0 {
		t.Fatalf("controller notices for %s = %q, want none", root, notices)
	}
}
