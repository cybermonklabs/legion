package daemon

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A deployment that names no pane user leaves each directory of the layout above a clone and a
// workspace at the mode the provision has always left it at: one that
// stands keeps its mode, an operator's widening included, and one made fresh is the 0700, less
// the umask, of the os.MkdirAll that has always made it. The row sets the umask itself, so the
// mode a fresh directory takes is the one it reads.
//
//nolint:paralleltest // it sets the process umask, which every file and directory made beside it would take.
func TestWithNoPaneUserTheWorkspaceLayoutKeepsTheModeItsWriterAlwaysLeft(t *testing.T) {
	previous := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(previous) })
	repo := ghrepo.MustParse("acme/widgets")
	const issue = "WIDGETS-42"
	for _, row := range []struct {
		name string
		dir  func(t *testing.T, stateDir string) string
	}{
		{"workspaces/<owner>", func(t *testing.T, stateDir string) string {
			return filepath.Dir(filepath.Dir(workspaceOf(t, stateDir, repo, issue).Dir))
		}},
		{"workspaces/<owner>/<repo>", func(t *testing.T, stateDir string) string {
			return filepath.Dir(workspaceOf(t, stateDir, repo, issue).Dir)
		}},
		{"repos/github.com/<owner>", func(t *testing.T, stateDir string) string {
			return filepath.Dir(workspaceOf(t, stateDir, repo, issue).Clone)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, stood := range []struct {
				name         string
				before, want uint32
			}{
				{name: "standing at 0755", before: 0o755, want: 0o755},
				{name: "made fresh", want: 0o700},
			} {
				t.Run(stood.name, func(t *testing.T) {
					stateDir := filepath.Join(t.TempDir(), "state")
					dir := row.dir(t, stateDir)
					if stood.before != 0 {
						if err := os.MkdirAll(dir, os.FileMode(stood.before)); err != nil {
							t.Fatal(err)
						}
						if err := os.Chmod(dir, os.FileMode(stood.before)); err != nil {
							t.Fatal(err)
						}
					}
					// The layout as a provision with no pane user makes it (ownActs.Provision).
					if err := ensureLayout(workspaceOf(t, stateDir, repo, issue), paneuser.Modes{}); err != nil {
						t.Fatalf("make the layout with no pane user: %v", err)
					}
					info, err := os.Stat(dir)
					if err != nil {
						t.Fatal(err)
					}
					if mode := uint32(info.Sys().(*syscall.Stat_t).Mode) & 0o7777; mode != stood.want {
						t.Errorf("with no pane user, %s is %04o after the layout was made, want %04o", dir, mode, stood.want)
					}
				})
			}
		})
	}
}

// workspaceOf is the issue's workspace under stateDir, as a provision locates it.
func workspaceOf(t *testing.T, stateDir string, repo ghrepo.Repository, issue string) workspace.Workspace {
	t.Helper()
	working, err := workspace.Location(stateDir, repo, issue)
	if err != nil {
		t.Fatal(err)
	}
	return working
}
