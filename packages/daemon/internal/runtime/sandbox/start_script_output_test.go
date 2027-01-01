package sandbox

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
)

func TestTheStartOfARunOfTheNewWayKeepsTheStartScript(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := agentOrderSpec(t)
	spec.Plugins = testPlugins()
	start := launcherCommand(launchOf(t, r, spec), r)
	if start.Argv[0] != "/bin/sh" || start.Argv[1] != "-c" || start.Argv[3] != wantStartName {
		t.Fatalf("the argv of a run of the new way is %q, want the start script around the adapter", start.Argv)
	}
	if !strings.Contains(start.Argv[2], launcher.RoleStateHome("implementer")+"/legion-claude-code") {
		t.Errorf("the start script of a run of the new way installs no Claude Code:\n%s", start.Argv[2])
	}
	spec.Plugins = nil
	if plain := launcherCommand(launchOf(t, r, spec), r); plain.Argv[0] != "/bin/sh" {
		t.Errorf("a run of the new way without a plugin pair is not wrapped: %q", plain.Argv)
	}
}
