package tmux

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

func TestAPaneGetsNoURLWhosePasswordIsInItsQuery(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"postgres://db.example/app?password=the-pane-must-not-see-this",
		"postgresql://u@db.example:5432/app?sslmode=require&password=the-pane-must-not-see-this",
	} {
		env := []string{"PATH=/usr/bin", "HOME=/home/operator", "DATABASE_URL=" + value}
		if got, kept := PaneEnvironment(env, "/var/lib/legion")["DATABASE_URL"]; kept {
			t.Errorf("a pane gets DATABASE_URL=%s from the daemon's environment: a URL that carries a password", got)
		}
		if reason := runtime.PaneVariableRefusal("DATABASE_URL", value); reason == "" {
			t.Errorf("runtime.tmux.pane_env may set DATABASE_URL to %s, a URL that carries a password, which then stands on tmux's command line", value)
		}
	}
}
