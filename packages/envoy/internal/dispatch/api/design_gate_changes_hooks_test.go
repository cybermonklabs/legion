//go:build testhooks

package api

import (
	"testing"
	"time"
)

func init() { sightWalkSeeds = append(sightWalkSeeds, seedHiddenDesignGateChange) }

func seedHiddenDesignGateChange(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	seedExec(t, tour.database, "record a design-gate change of HIDDEN's issue", `insert into design_gate_changes (issue, changed_at) values ($1, $2)`,
		f.hidden.issue, time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC))
}
