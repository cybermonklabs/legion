package tmux

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestRealTmuxThePrivateServerReadsNoTmuxConfigOfTheOperators(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	home := filepath.Join(r.dir, "operator")
	ran := filepath.Join(r.dir, "operator-config-ran")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	conf := "set -g @legion_test_operator_config read\nrun-shell 'touch " + ran + "'\n"
	if err := os.WriteFile(filepath.Join(home, ".tmux.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	r.environ = append(r.environ, "HOME="+home)
	rt := r.newRuntime()
	if _, err := rt.Spawn(ctx, r.spec("LEGION-8", "LEGION-8", claim.RoleArchitect)); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if got := r.mustTmux("show-options", "-gqv", "@legion_test_operator_config"); got != "" {
		t.Errorf("the private server's @legion_test_operator_config is %q: it read the operator's ~/.tmux.conf", got)
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Errorf("the operator's ~/.tmux.conf ran a command on the private server (stat %s: %v)", ran, err)
	}
}
