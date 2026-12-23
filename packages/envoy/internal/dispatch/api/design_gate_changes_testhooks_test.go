//go:build testhooks

package api

import (
	"testing"
	"time"
)

func init() {
	readRowDrives["GET /api/v2/design-gate-changes"] = rowDrive{
		target:    "/api/v2/design-gate-changes?day=" + sightDesignGateDay,
		statement: statementOf(`\bfrom\s+design_gate_changes\s+c\b`),
	}
	sightWalkSeeds = append(sightWalkSeeds, seedHiddenDesignGateChange)
}

// seedHiddenDesignGateChange records a design-gate change of HIDDEN's issue on sightDesignGateDay,
// the row writeDesignGates leaves, so GET /api/v2/design-gate-changes answers a viewer that sees
// HIDDEN that change, which names HIDDEN's issue, and a viewer that does not none of it.
func seedHiddenDesignGateChange(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	seedExec(t, tour.database, "record a design-gate change of HIDDEN's issue", `insert into design_gate_changes (issue, changed_at) values ($1, $2)`,
		f.hidden.issue, time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC))
}
