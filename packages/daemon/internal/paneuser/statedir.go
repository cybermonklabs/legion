package paneuser

import (
	"fmt"
	"io/fs"
	"log/slog"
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

// daemonUID is the uid of the user the daemon runs as, which owns every directory of the state
// directory's layout the daemon itself made: one standing under a directory the pane user writes
// whose uid is another is that user's own and not the daemon's (PrepareStateDir). It is a
// variable because this host has one user: a test stands a second owner in by moving the uid the
// daemon compares against, as the tests of this package stand a pane user in with an account
// whose uid is not this process's.
var daemonUID = os.Getuid()

// PrepareStateDir makes the state directory and, under a pane user, every directory below it
// that a pane reaches, each with the mode and group of the table of decision D14: it is the
// boot's one maker of them, so that a pane never meets one of these directories made by chance,
// at the mode and the group of whichever writer happened to reach it first.
//
// A pane cannot stop a boot with an entry of its own. Two of these directories stand inside a
// directory the pane user writes — `panes/credentials` and `repos/github.com`, and any later row
// below one that is 02770 of that user's group (Modes.SharedDir) — so that user may rename away
// the name the daemon made and leave a symlink, a file or a directory of its own there. What
// stands at such a name is read with no symlink followed, and anything but a directory the
// daemon owns is renamed aside in the same directory as `<name>.pane-<UTC time>`, after which
// the daemon's own directory is made under the same open parent and given its mode and group
// through a descriptor of itself (makeDirNoFollow); the boot logs one line naming both paths and
// goes on. Nothing the pane left is deleted, read or written through: the rename moves the entry
// itself, so what a symlink names keeps its mode, its group and its contents, and an operator
// finds what the pane left under the aside name (dispatch://INFRA-3930 R4).
//
// The boot still refuses a symlink at an element of `state_dir`'s own path and at the
// directories directly in it. `<state_dir>` is 0710 (Modes.Root), which the pane user passes
// through and cannot write, so a symlink there is the operator's own and no pane's doing: it is
// named in the refusal rather than renamed aside, since what the operator provisioned is not the
// daemon's to move (Modes.Apply).
//
// Without a pane user it makes the state directory alone, 0700, as every boot before this
// release did: the directories below it stay their own writers' to make, at their own modes.
//
// The relative names are written here because this package is a leaf — it imports neither the
// runtime, nor the configuration, nor the workspace package, each of which would import it — so
// the one tie between these names and the packages that own them is the boot test that reads
// each of them back through its owner (internal/daemon's
// TestAPaneUserBootGivesTheStateDirectoryToTheGroup).
//
// log is the boot's own logger, which the one line goes to. It is variadic because a caller with
// no logger of its own — a test rig that prepares a state directory as a boot would — calls this
// with the two arguments it always did, and its line goes to slog.Default(), which cmd/legion's
// main sets to the daemon's own logger.
func PrepareStateDir(stateDir string, modes Modes, log ...*slog.Logger) error {
	if err := makeDir(stateDir, 0o700); err != nil {
		return err
	}
	if err := modes.Apply(stateDir, modes.Root()); err != nil {
		return err
	}
	if !modes.paneUser {
		return nil
	}
	// The directories of the table the pane user writes in, filled as the table is walked: a row
	// below one of them is a name that user can rename away, and is made the way that answers an
	// entry it left there. The table lists each directory before the ones below it, so a row's
	// parent is known by the time the row is reached, and a row added below `panes`, `claude`,
	// `workspaces`, `repos` or `reviews` is made that way without a line of its own here.
	paneWrites, boot := map[string]bool{}, bootLog(log)
	for _, dir := range []struct {
		path string
		mode fs.FileMode
	}{
		// The secret files every pane is pointed at (internal/runtime's SecretsDir) and the
		// launcher directory its PATH leads with (internal/runtime/workerbin's LauncherDir): the
		// daemon writes both and a pane only reads them.
		{filepath.Join(stateDir, "secrets"), modes.Dir()},
		{filepath.Join(stateDir, "bin"), modes.Dir()},
		// The reviewer's git, whose shim a reviewer pane runs off its PATH before any other git
		// (internal/workspace's ReviewGitDir and InstallReviewGit): the daemon writes the shim
		// at every reviewer launch and a pane only runs it.
		{filepath.Join(stateDir, "review-git"), modes.Dir()},
		{filepath.Join(stateDir, "review-git", "bin"), modes.Dir()},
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
		if paneWrites[filepath.Dir(dir.path)] {
			if err := makeDirUnderPaneWritable(dir.path, dir.mode, modes, boot); err != nil {
				return err
			}
		} else if err := modes.MakeDir(dir.path, dir.mode); err != nil {
			return err
		}
		if dir.mode == modes.SharedDir() {
			paneWrites[dir.path] = true
		}
	}
	return nil
}

// makeDirUnderPaneWritable makes one directory of the table that stands inside a directory the
// pane user writes, renaming aside whatever that user left at the name (makeDirNoFollow), and
// logs the boot's one line for it: the path the daemon made and the name what stood there now
// stands at, with the kind it was, so an operator can look at it and remove it.
func makeDirUnderPaneWritable(path string, mode fs.FileMode, modes Modes, log *slog.Logger) error {
	aside, stood, err := makeDirNoFollow(path, daemonUID, modes.Group(), mode)
	if err != nil {
		return err
	}
	if aside == "" {
		return nil
	}
	log.Warn("legion daemon: a pane left an entry where the daemon makes a directory of its own; it is renamed aside and the daemon's directory made, so the boot goes on. Look at what is under the aside name and remove it (docs/deployment.md, \"Running panes as their own user\")",
		"path", path, "aside", aside, "stood", stood)
	return nil
}

// bootLog is the logger PrepareStateDir writes its one line to: the boot's own, where it is
// handed one, and slog.Default() where it is not, which cmd/legion's main sets to the daemon's
// own logger.
func bootLog(log []*slog.Logger) *slog.Logger {
	if len(log) == 0 || log[0] == nil {
		return slog.Default()
	}
	return log[0]
}

// makeDir makes the state directory and every directory above it at mode, which the process
// umask narrows, as the mode of a directory a boot makes has always been narrowed; the mode it
// keeps is the one Modes.Apply gives it next, which no umask touches.
//
// The state directory's own path is the operator's: it stands where `state_dir` names, above
// everything the pane user can reach, so the directories above it are made as every boot made
// them and a symlink anywhere in it is the operator's own. os.MkdirAll takes such a symlink for
// the directory and makes nothing, and the Apply that follows refuses the path, naming it,
// rather than give the directory the symlink names to the pane user's group (Modes.Apply); the
// boot then fails with that error and deletes nothing. Every directory below it is made by a
// maker that follows no symlink (Modes.MakeDir), or, below one the pane user writes, by the one
// that renames a pane's own entry aside rather than let it stop the boot (makeDirNoFollow).
func makeDir(path string, mode fs.FileMode) error {
	if err := os.MkdirAll(path, mode); err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	return nil
}
