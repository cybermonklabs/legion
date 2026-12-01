package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// A write under a pane user writes nothing a pane user's symlink leads to. ReplaceFile is how the
// daemon writes every file a pane reads — the secret files, the Claude Code MCP configuration a
// launch writes into the claim's own directory — and some of those directories are the pane
// user's to write: `<state_dir>/claude` and `claude/<claim>` are 02770 of that user's group with
// no sticky bit, so a pane may rename away a name the daemon made and put a symlink of its own
// in its place, at the file's own name or at a directory above it. os.CreateTemp and os.Rename
// resolve the path they are given through every link in it, so the daemon's own file would be
// made wherever the pane pointed, as the daemon's user (dispatch://INFRA-3930 R4, the
// architect's rule for writes). The write may refuse, but nothing of the daemon's is written
// where the symlink leads.
func TestAWriteUnderAPaneUserWritesNowhereAPaneUsersSymlinkLeadsTo(t *testing.T) {
	for _, tc := range []struct {
		name string
		// plant puts the pane user's symlink in the claim's directory and answers the path the
		// daemon writes and the path under the daemon's own directory the symlink leads to.
		plant func(t *testing.T, claimDir, daemons string) (path, led string)
	}{
		{"a symlink at the file's own name", func(t *testing.T, claimDir, daemons string) (string, string) {
			led := filepath.Join(daemons, "legion.yaml")
			path := filepath.Join(claimDir, "mcp.json")
			if err := os.Symlink(led, path); err != nil {
				t.Fatal(err)
			}
			return path, led
		}},
		{"a symlink at a directory above it", func(t *testing.T, claimDir, daemons string) (string, string) {
			through := filepath.Join(claimDir, "below")
			if err := os.Symlink(daemons, through); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(through, "legion.yaml"), filepath.Join(daemons, "legion.yaml")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The pane user's group is this process's own: a process may give a path only to a
			// group it is in, and this pod has one user.
			modes := paneuser.ModesFor(paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
			root := t.TempDir()
			claimDir := filepath.Join(root, "claude", "legion-acme-7-implementer")
			if err := os.MkdirAll(claimDir, 0o770); err != nil {
				t.Fatal(err)
			}
			// A directory of the daemon's own, outside the state directory: the directory its
			// legion.yaml stands in, which holds its database URL.
			daemons := filepath.Join(root, "daemons-own")
			if err := os.Mkdir(daemons, 0o700); err != nil {
				t.Fatal(err)
			}
			const held = "postgres_dsn: postgres://db.internal.example/legion?sslmode=verify-full\n"
			if err := os.WriteFile(filepath.Join(daemons, "legion.yaml"), []byte(held), 0o600); err != nil {
				t.Fatal(err)
			}
			path, led := tc.plant(t, claimDir, daemons)

			err := ReplaceFile(path, "the daemon's own file\n", modes)

			if err == nil || !strings.Contains(err.Error(), "is a symlink") {
				t.Errorf("ReplaceFile at %s, which a pane user's symlink leads out of the claim's directory from, = %v, want it refused as a symlink", path, err)
			}
			if body, readErr := os.ReadFile(led); readErr != nil || string(body) != held {
				t.Errorf("%s, where the pane user's symlink leads, is %q (%v) after the write, want it as the daemon left it", led, body, readErr)
			}
		})
	}
}
