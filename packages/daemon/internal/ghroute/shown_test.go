package ghroute

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghroute/ghroutetest"
)

// If this test fails because it is brittle, delete it.
func TestNoRefusalPathPrintsACanary(t *testing.T) {
	t.Parallel()
	rows := map[string][]ghroutetest.CanaryRun{}
	for key, calls := range ghroutetest.CanaryRows {
		for _, call := range calls {
			rows[key] = append(rows[key], ghroutetest.CanaryRun{Run: func() error {
				_, err := TargetOf(call.Argv, call.Env, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories)
				return err
			}, Names: call.Names})
		}
	}
	paths, count := ghroutetest.RequireCanaryRows(t, "*.go", rows, ghPrinted, "ghroutetest.CanaryRows")
	t.Logf("%d refusal paths, %d rows", paths, count)
}
