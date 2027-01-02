package launcher

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

// ActorAgentSettings runs the agent settings of an actor's launcher of role for start, as far as
// they go with a fixed root of the test's own: the launcher's state home is the role's, as in an
// actor, whose launcher names no StateHome. The role's view of its own files lies under that fixed
// root, so a start that names the files under /var/run/legion is refused at its text of the role,
// the step after the state home check, and nothing is written under /legion.
func ActorAgentSettings(t *testing.T, role string, start shimwire.LauncherStart) error {
	t.Helper()
	m := agentManager(t)
	m.role, m.cfg.Actor, m.namespaced, m.cfg.roleFixedRoot = role, true, true, t.TempDir()
	dir := generationDir(m.private, start.Generation)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, _, err := m.agentSettings(start, start.Env, dir, "")
	return err
}
