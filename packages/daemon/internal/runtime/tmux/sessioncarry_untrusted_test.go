package tmux

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
)

func TestAResumeUnderAPaneUserCarriesNoKeyThePaneRegisteredAsItsSession(t *testing.T) {
	t.Parallel()
	const dsn = "postgres_dsn: postgres://db.internal.example/legion?sslmode=verify-full\n"
	host := &paneUserSessions{find: nothingFound, carry: func(wanted paneuser.CarrySessionRequest) paneuser.ActLine {
		path := filepath.Join(wanted.Dir, wanted.Name)
		if err := os.MkdirAll(wanted.Dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(dsn), 0o600); err != nil {
			t.Fatal(err)
		}
		return paneuser.ActLine{Kind: paneuser.LineDone, Path: path}
	}}
	p := newPaneUserRuntime(t, host, nil)
	key := filepath.Join(p.stateDir, "daemon-home", ".config", "legion", "legion.yaml")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte(dsn), 0o600); err != nil {
		t.Fatal(err)
	}

	_ = p.resume(t, key, "")

	if slices.Contains(host.ops, paneuser.OpCarrySession) {
		t.Errorf("the launch carried %s, a file the pane registered as its session, into the pane user's sessions directory (%+v): the pane reads the daemon's database URL", key, host.carries)
	}
	if command := openedCommand(p.fakeServerRuntime); strings.Contains(command, "legion.yaml") {
		t.Errorf("the pane's command = %q, which resumes the daemon's legion.yaml", command)
	}
}
