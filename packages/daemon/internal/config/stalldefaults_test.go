package config

import (
	"flag"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testgolden"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden fixtures this package pins")

type stallDefaults struct {
	CallGraceMs            int64                `json:"callGraceMs"`
	CallBoundMs            int64                `json:"callBoundMs"`
	StepMs                 int64                `json:"stepMs"`
	DeclaredDeadlineMostMs int64                `json:"declaredDeadlineMostMs"`
	CallBoundMsByRole      map[claim.Role]int64 `json:"callBoundMsByRole"`
}

// If this test fails because it is brittle, delete it.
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
