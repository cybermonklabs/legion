package admit

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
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

func TestArchitectDesignReminderDoesNotRequireAController(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const root = "LEGION-820"
	fixture := architectWakeRoot(root)
	since := fixedNow.Add(-workflow.ArchitectGateWake - 2*time.Minute)
	fixture.admittedAt, fixture.raisedAt, fixture.queuedAt = since, since, since
	seedArchitectWakeRoot(t, pool, fixture)

	want := []record.ArchitectStallArm{record.ArchitectSlowBeforeGate}
	if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, want) {
		t.Fatalf("state stall arms for %s = %v, want %v", root, arms, want)
	}
	if !entrySweepGateOpens(t, pool, admission) {
		t.Error("the entry sweep did not open for the overdue design gate")
	}
	applySweep(t, pool, admission, "overdue-design-1")
	applySweep(t, pool, admission, "overdue-design-2")

	notices := gateNotices(t, pool, root, "design-gate-overdue")
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
		t.Fatalf("notices for %s = %+v, want one overdue design gate reminder for its architect", root, notices)
	}
	if !strings.HasPrefix(notices[0].Reason, root+" has waited more than 90 minutes (since "+since.UTC().Format(time.RFC3339)+")") {
		t.Errorf("reminder reason for %s = %q, want the admission time and the root", root, notices[0].Reason)
	}
	if entrySweepGateOpens(t, pool, admission) {
		t.Error("the entry sweep still opens after the reminder was queued")
	}
}
