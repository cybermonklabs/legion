package tmux

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// A resume under a pane user carries no file of the daemon's own that is not a session its own
// panes kept. The file a claim records is the one its agent registered
// (claim.RegisterRequest.OmpSessionFile, which the supervisor takes when it is a clean path), and
// under a pane user that agent is the pane user: a pane that registers the path of the daemon's
// legion.yaml, its ~/.pgpass or its NATS seed, where the pane user cannot even stat it, has the
// next launch of its claim read that file as the daemon and write it, through carry-session, into
// the pane user's own sessions directory, where the pane reads it (dispatch://INFRA-3930 R4: a
// pane cannot read the daemon's own keys). The tester found this on INFRA-3930. D16's carry is
// for a session this daemon's panes kept before the deployment named a pane user; a recorded path
// under no sessions directory of this daemon's panes is not one, and is resumed from nowhere.
func TestAResumeUnderAPaneUserCarriesNoKeyThePaneRegisteredAsItsSession(t *testing.T) {
	// What stands in the daemon's legion.yaml. It is written with no password in it, so the line
	// itself carries no credential; the file is the daemon's key all the same (config.DaemonKeyFiles).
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
	// The daemon's own legion.yaml, where an operator keeps it: under the daemon's home, which no
	// pane searches and the pane user cannot read.
	key := filepath.Join(p.stateDir, "daemon-home", ".config", "legion", "legion.yaml")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte(dsn), 0o600); err != nil {
		t.Fatal(err)
	}

	// The claim's next launch, resuming what its agent registered. Whether it refuses or starts a
	// fresh agent is the runtime's to decide.
	_ = p.resume(t, key, "")

	if slices.Contains(host.ops, paneuser.OpCarrySession) {
		t.Errorf("the launch carried %s, a file the pane registered as its session, into the pane user's sessions directory (%+v): the pane reads the daemon's database URL", key, host.carries)
	}
	if command := openedCommand(p.fakeServerRuntime); strings.Contains(command, "legion.yaml") {
		t.Errorf("the pane's command = %q, which resumes the daemon's legion.yaml", command)
	}
}
