package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// stalePassReadFailed is the line the stale-plugin pass writes for a claim whose read of whether
// its launch installs a plugin failed (refreshStalePlugins).
const stalePassReadFailed = "supervise: the stale-plugin pass could not read whether this claim's launch installs a plugin, so it decides nothing for the claim; the next sweep reads it again"

// staleProbers are n stale idle probers, each of an issue of its own, with a recorded session and
// a locator: claims the stale-plugin pass reads the plan of under Kubernetes, since prober is none
// of Legion's roles.
func staleProbers(t *testing.T, n int) []supervise.Claim {
	t.Helper()
	project, err := claim.ProjectToken("legion")
	if err != nil {
		t.Fatal(err)
	}
	claims := make([]supervise.Claim, 0, n)
	for i := range n {
		issue := fmt.Sprintf("LEGION-%d", 300+i)
		token, err := claim.NewToken(project, issue, "prober")
		if err != nil {
			t.Fatal(err)
		}
		claims = append(claims, supervise.Claim{
			Token: token, Project: project, Tree: issue, Issue: issue, Role: "prober", Generation: 1,
			State: supervise.StateIdle, Session: "ses_" + issue, PluginContract: api.DaemonAPIVersion() - 1, Locator: pluginTestLocator(token),
		})
	}
	return claims
}

// stalePassSupervision is a supervision over a bare supervisor (newPluginSupervisor) of a
// Kubernetes daemon that cannot relaunch onto a plugin, logging to logs, whose read of a claim's
// harness is read (supervision.backends).
func stalePassSupervision(t *testing.T, logs *syncBuffer, read roleBackend) *supervision {
	t.Helper()
	sup, _ := newPluginSupervisor(t, api.DaemonAPIVersion(), false)
	return &supervision{
		cfg: config.Config{Runtime: config.Runtime{Name: "kubernetes"}}, log: jsonLogger(logs), supervisor: sup,
		plan: plan{pluginRelaunchable: false}, refreshGate: supervise.NewRefreshGate(0), backends: read,
	}
}
