package paneuser

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// PaneStateDir is the state directory a pane of a deployment with a pane user is given as its
// LEGION_STATE_DIR: `<state_dir>/panes`, which that user writes in, in place of the daemon's own
// state directory, which it may pass through and not write (departure P5 of the plan of
// dispatch://INFRA-3930). A pane writes its stall-exit records and its attribution files there.
func PaneStateDir(stateDir string) string { return filepath.Join(stateDir, "panes") }

// CredentialsDir is where a provisioning credential's own directory is made under a pane user:
// `<state_dir>/panes/credentials`. The helper runs as the pane user and makes a 0700 directory
// of its own in it per provisioning, so no other user reads the token file it holds.
func CredentialsDir(stateDir string) string {
	return filepath.Join(PaneStateDir(stateDir), "credentials")
}

// PrepareStateDir makes the state directory and, under a pane user, every directory below it
// that a pane reaches, each with the mode and group of the table of decision D14: it is the
// boot's one maker of them, so that a pane never meets one of these directories made by chance,
// at the mode and the group of whichever writer happened to reach it first.
//
// Without a pane user it makes the state directory alone, 0700, as every boot before this
// release did: the directories below it stay their own writers' to make, at their own modes.
//
// The relative names are written here because this package is a leaf — it imports neither the
// runtime, nor the configuration, nor the workspace package, each of which would import it — so
// the one tie between these names and the packages that own them is the boot test that reads
// each of them back through its owner (internal/daemon's
// TestAPaneUserBootGivesTheStateDirectoryToTheGroup).
func PrepareStateDir(stateDir string, modes Modes) error {
	if err := makeDir(stateDir, 0o700); err != nil {
		return err
	}
	if err := modes.Apply(stateDir, modes.Root()); err != nil {
		return err
	}
	if !modes.paneUser {
		return nil
	}
	for _, dir := range []struct {
		path string
		mode fs.FileMode
	}{
		// The secret files every pane is pointed at (internal/runtime's SecretsDir) and the
		// launcher directory its PATH leads with (internal/runtime/workerbin's LauncherDir): the
		// daemon writes both and a pane only reads them.
		{filepath.Join(stateDir, "secrets"), modes.Dir()},
		{filepath.Join(stateDir, "bin"), modes.Dir()},
		// A Claude Code pane writes its own transcripts under its claim's directory
		// (internal/runtime/tmux's ClaudeConfigDir), and a pane writes its own state directory
		// and the directory its provisioning credential is made in, so the pane user writes
		// these three.
		{filepath.Join(stateDir, "claude"), modes.SharedDir()},
		{PaneStateDir(stateDir), modes.SharedDir()},
		{CredentialsDir(stateDir), modes.SharedDir()},
		// The layout above every clone and workspace (internal/workspace's Location and
		// CloneRoot) and above every reviewer's own clone of an issue (ReviewRoot), which the
		// helper makes its own directories under as the pane user.
		{filepath.Join(stateDir, "workspaces"), modes.SharedDir()},
		{filepath.Join(stateDir, "repos"), modes.SharedDir()},
		{filepath.Join(stateDir, "repos", "github.com"), modes.SharedDir()},
		{filepath.Join(stateDir, "reviews"), modes.SharedDir()},
	} {
		if err := makeDir(dir.path, 0o700); err != nil {
			return err
		}
		if err := modes.Apply(dir.path, dir.mode); err != nil {
			return err
		}
	}
	return nil
}

// makeDir makes path and every directory above it at mode, which the process umask narrows, as
// the mode of a directory a boot makes has always been narrowed. The mode each of these
// directories keeps is the one Modes.Apply gives it next, which no umask touches.
//
// os.MkdirAll follows a symlink: where a pane user has put one in the place of a name the daemon
// made under a directory it writes (`panes/credentials`, `repos/github.com`), this makes nothing
// and answers nothing, and the Apply that follows it refuses the path, naming it, rather than
// give the directory the symlink names to that user's group (Modes.Apply). The boot then fails
// with that error and deletes nothing: what the pane user left standing is for an operator to
// look at.
func makeDir(path string, mode fs.FileMode) error {
	if err := os.MkdirAll(path, mode); err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	return nil
}
