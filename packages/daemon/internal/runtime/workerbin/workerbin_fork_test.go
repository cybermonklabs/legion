package workerbin

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"

	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheScriptsInstallWritesRunWhileTheProcessForks(t *testing.T) {
	legion, err := exec.LookPath("true")
	if err != nil {
		t.Fatalf("no true command for the scripts to exec: %v", err)
	}
	root := t.TempDir()
	names := []string{"jj", "git", "gh", "legion"}
	const installs = 150
	ctx := testwait.Context(t)
	testexec.RunsBeside(t, len(names)*installs, func(i int) error {
		if i%len(names) == 0 {
			if err := Install(root, legion, "", paneuser.Modes{}); err != nil {
				return fmt.Errorf("Install: %w", err)
			}
		}
		name := names[i%len(names)]
		if err := exec.CommandContext(ctx, filepath.Join(LauncherDir(root), name)).Run(); err != nil {
			return fmt.Errorf("run the installed %s: %w", name, err)
		}
		return nil
	})
}
