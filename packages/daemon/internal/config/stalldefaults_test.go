package config

import (
	"flag"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testgolden"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden fixtures this package pins")

type stallDefaults struct {
	CallGraceMs            int64                `json:"callGraceMs"`
	CallBoundMs            int64                `json:"callBoundMs"`
	StepMs                 int64                `json:"stepMs"`
	DeclaredDeadlineMostMs int64                `json:"declaredDeadlineMostMs"`
	CallBoundMsByRole      map[claim.Role]int64 `json:"callBoundMsByRole"`
}

// The numbers a worker's stall watch runs on live once, in `packages/pi-shared/src/stall-limits.ts`
// and `packages/pi-shared/src/stall-watchdog.ts`; this package holds the copies the daemon's own
// backstop floor is computed from (stalldefaults.go). This golden is where they meet: Go writes it
// (`-update`), and `packages/pi-shared/src/stall-limits.test.ts` reads it back and holds it equal
// to DEFAULT_STALL_LIMITS, to the per-role bounds the plugin resolves and to the watchdog's
// DECLARED_DEADLINE_MOST_MS, so a number moved on one side alone fails a test on the other.
func TestStallDefaultsGolden(t *testing.T) {
	byRole := make(map[claim.Role]int64, len(RoleConfigRoles))
	for _, role := range RoleConfigRoles {
		byRole[role] = StallCallBoundFor(role).Milliseconds()
	}
	golden(t, "stall-defaults.json", stallDefaults{
		CallGraceMs:            StallCallGrace.Milliseconds(),
		CallBoundMs:            StallCallBound.Milliseconds(),
		StepMs:                 StallStep.Milliseconds(),
		DeclaredDeadlineMostMs: StallDeclaredDeadlineCap.Milliseconds(),
		CallBoundMsByRole:      byRole,
	})
}

func golden(t *testing.T, name string, value any) {
	t.Helper()
	testgolden.Check(t, filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-api", name), value, *updateGolden,
		"go test ./internal/config/ -update")
}
