package tmux

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A pane gets no URL that carries a password, wherever in the URL the password stands
// (dispatch://INFRA-3930 R1 point 1: a pane gets the daemon's environment less "URLs with a
// password"). A database URL takes its password in the query as well as in the userinfo —
// libpq's `postgres://host/db?password=…`, which pgx reads too — and the rule the pane
// environment applies (runtime's urlPassword) reads the userinfo alone, so an operator's
// DATABASE_URL of that shape reaches every pane, and through the scrub and the -e pairs it stands
// on tmux's command line, where every process on the host reads it. The tester found this on
// INFRA-3930.
func TestAPaneGetsNoURLWhosePasswordIsInItsQuery(t *testing.T) {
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
