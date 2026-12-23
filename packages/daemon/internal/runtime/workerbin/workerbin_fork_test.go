package workerbin

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// An agent may execute the installed scripts while the daemon replaces them.
// Run jj first in each round because Install writes it last.
func TestTheScriptsInstallWritesRunWhileTheProcessForks(t *testing.T) {
	legion, err := exec.LookPath("true")
	if err != nil {
		t.Fatalf("no true command for the scripts to exec: %v", err)
	}
	root := t.TempDir()
	names := []string{"jj", "git", "legion"}
	const installs = 150
	// One bound for every run: each script execs true at once.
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
