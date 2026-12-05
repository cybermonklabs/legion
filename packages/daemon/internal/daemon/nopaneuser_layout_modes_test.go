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

// A deployment that names no pane user leaves each directory of the layout above a clone, a
// workspace and a reviewer's own clone at the mode the provision has always left it at: one that
// stands keeps its mode, an operator's widening included, and one made fresh is the 0700, less
// the umask, of the os.MkdirAll that has always made it. The row sets the umask itself, so the
// mode a fresh directory takes is the one it reads.
func TestWithNoPaneUserTheWorkspaceLayoutKeepsTheModeItsWriterAlwaysLeft(t *testing.T) {
	// Not parallel: it sets the process umask, which every file and directory made beside it would take.
	previous := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(previous) })
	repo := ghrepo.MustParse("acme/widgets")
	const issue = "WIDGETS-42"
	for _, row := range []struct {
		name string
		dir  func(t *testing.T, stateDir string) string
		make func(t *testing.T, stateDir string) error
	}{
		{"workspaces/<owner>", func(t *testing.T, stateDir string) string {
			return filepath.Dir(filepath.Dir(workspaceOf(t, stateDir, repo, issue).Dir))
		}, provisionLayout(repo, issue)},
		{"workspaces/<owner>/<repo>", func(t *testing.T, stateDir string) string {
			return filepath.Dir(workspaceOf(t, stateDir, repo, issue).Dir)
		}, provisionLayout(repo, issue)},
		{"repos/github.com/<owner>", func(t *testing.T, stateDir string) string {
			return filepath.Dir(workspaceOf(t, stateDir, repo, issue).Clone)
		}, provisionLayout(repo, issue)},
		{"reviews/<owner>", func(t *testing.T, stateDir string) string {
			return filepath.Dir(filepath.Dir(reviewCloneOf(t, stateDir, repo, issue)))
		}, reviewLayout(repo, issue)},
		{"reviews/<owner>/<repo>", func(t *testing.T, stateDir string) string {
			return filepath.Dir(reviewCloneOf(t, stateDir, repo, issue))
		}, reviewLayout(repo, issue)},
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
					if err := row.make(t, stateDir); err != nil {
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

// reviewCloneOf is the issue's reviewer clone under stateDir, as a review provision locates it.
func reviewCloneOf(t *testing.T, stateDir string, repo ghrepo.Repository, issue string) string {
	t.Helper()
	review, err := workspace.ReviewLocation(stateDir, repo, issue)
	if err != nil {
		t.Fatal(err)
	}
	return review
}

// provisionLayout makes the layout above the issue's clone and workspace as a provision with no
// pane user makes it (ownActs.Provision).
func provisionLayout(repo ghrepo.Repository, issue string) func(*testing.T, string) error {
	return func(t *testing.T, stateDir string) error {
		return ensureLayout(workspaceOf(t, stateDir, repo, issue), paneuser.Modes{})
	}
}

// reviewLayout makes the layout above the issue's reviewer clone as a review provision with no
// pane user makes it (ownActs.ProvisionReview).
func reviewLayout(repo ghrepo.Repository, issue string) func(*testing.T, string) error {
	return func(t *testing.T, stateDir string) error {
		return ensureReviewLayout(reviewCloneOf(t, stateDir, repo, issue), paneuser.Modes{})
	}
}
