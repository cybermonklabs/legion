package paneuser

import (
	"fmt"
	"io/fs"
	"os"
)

// Modes is what every writer of a file or a directory that a pane reads gives it: its mode and
// its group. The zero Modes is no pane user — the modes Legion has always written, owner-only,
// and no group to change — so a writer handed one by a deployment that names no pane user keeps
// doing exactly what it did.
//
// Under a pane user the daemon still owns what it writes and the pane user reads it as a member
// of the account's own group (Group): a file is 0640, a directory the pane user enters and reads
// is 02750, and one the pane user writes in as well is 02770 (SharedDir). The setgid bit is what
// makes the group hold: a file the pane user creates in such a directory takes the directory's
// group rather than that user's own, so the daemon reads it back.
//
// A writer applies three things, because neither os.MkdirAll nor os.CreateTemp can write them
// itself: the mode, with an explicit os.Chmod, since the process umask clears bits of the mode
// os.Mkdir and os.OpenFile are given, and os.CreateTemp writes 0600 whatever it is told; and the
// group, with os.Chown(path, -1, modes.Group()), which changes nothing when there is no pane
// user, since -1 is the uid and gid os.Chown leaves alone.
type Modes struct {
	// group is the pane user's own group, and paneUser is whether there is a pane user at all:
	// an account could have the group 0, and a Modes is read by its accessors alone, so the two
	// fields keep the zero value meaning no pane user rather than meaning the root group.
	group    int
	paneUser bool
}

// ModesFor is the modes a deployment whose panes run as account writes under: the zero Modes for
// the zero Account, which is a deployment with no pane user.
func ModesFor(account Account) Modes {
	if account == (Account{}) {
		return Modes{}
	}
	return Modes{group: account.GID, paneUser: true}
}

// Group is the group every file and directory a pane reads is given: the pane user's own group,
// and -1 without a pane user, which is what os.Chown takes for a group to leave as it is.
func (m Modes) Group() int {
	if !m.paneUser {
		return -1
	}
	return m.group
}

// File is the mode of a file a pane reads: 0640 under a pane user, whose group reads it, and
// 0600 without one.
func (m Modes) File() fs.FileMode {
	if !m.paneUser {
		return 0o600
	}
	return 0o640
}

// DirMode is the mode of a directory a pane enters and reads under a pane user: 02750, so the
// pane user's group reads it and every file made in it keeps that group. It is named apart from
// Modes.Dir because a writer that runs as the pane user itself has no Modes of its own to read
// it off (cmd/legion's shareWithTheDaemon, which gives the daemon back what it provisioned).
const DirMode = 0o750 | fs.ModeSetgid

// Dir is the mode of a directory a pane enters and reads: DirMode under a pane user, and 0700
// without one.
func (m Modes) Dir() fs.FileMode {
	if !m.paneUser {
		return 0o700
	}
	return DirMode
}

// SharedDir is the mode of a directory the pane user writes in as well as reads — the pane's own
// state directory, its Claude Code directory, the workspace layout the helper provisions into:
// 02770 under a pane user, and 0700 without one, where only the daemon writes anywhere.
func (m Modes) SharedDir() fs.FileMode {
	if !m.paneUser {
		return 0o700
	}
	return 0o770 | fs.ModeSetgid
}

// Root is the mode of the state directory itself: 0710 under a pane user and 0700 without one.
// The group passes through it to the directories it is told — its own state directory, the
// secret files it is pointed at, the worker stream socket, its workspace — and does not list it,
// which would show it the daemon's own directories (departure P6 of the plan of
// dispatch://INFRA-3930).
func (m Modes) Root() fs.FileMode {
	if !m.paneUser {
		return 0o700
	}
	return 0o710
}

// Program is the mode of a script a pane runs: 0750 under a pane user, whose group runs it, and
// 0700 without one. It is the launcher directory's own scripts (internal/runtime/workerbin),
// which a pane's PATH leads with, and the one mode here that File would get wrong: a pane that
// cannot execute its legion, gh, git and jj wrappers runs the host's own programs instead.
func (m Modes) Program() fs.FileMode {
	if !m.paneUser {
		return 0o700
	}
	return 0o750
}

// Socket is the mode of the worker stream's unix socket, which every pane's shim dials: 0660
// under a pane user, so the group connects, and 0600 without one. Without a pane user nothing
// applies it (Apply), and the socket keeps the mode the kernel made it under the daemon's own
// umask, which is what it has always had.
func (m Modes) Socket() fs.FileMode {
	if !m.paneUser {
		return 0o600
	}
	return 0o660
}

// Apply gives path the group every file and directory a pane reads belongs to and the mode its
// caller read off this value, and is how every writer of such a path applies the two: the group
// first, because a chown can clear the setgid bit a chmod has just set, and the mode after it,
// which is also the order that never widens a path before it belongs to the group.
//
// It changes neither through the path. It opens path itself, following no symlink at any step of
// it, and changes the group and the mode through that descriptor (applyNoFollow); where a symlink
// stands at any element, it changes nothing and refuses, naming that element and saying the
// daemon makes no symlink there. That is what keeps a pane user from pointing the daemon at
// another directory: the directories such a user writes are 02770 of its group with no sticky bit
// (SharedDir), so it may put a symlink of its own where the daemon made `panes/credentials`,
// `claude/<claim>`, `repos/github.com` or its own workspace, and os.Chown and os.Chmod would give
// what that symlink names to its group, writable (dispatch://INFRA-3930 R4). A caller that makes a
// directory and then applies its mode is covered by the same refusal, since os.MkdirAll takes a
// symlink to a directory for the directory itself and makes nothing: the refusal is then the
// boot's error or the launch's, naming the path, and nothing is deleted.
//
// Under a pane user, then, no element of a path handed here may be a symlink, the state
// directory's own ancestors included. The one path of these that cannot be opened at all is the
// worker stream's unix socket, whose group and mode are changed by its name under the descriptor
// of the daemon's own `<state_dir>`, which the pane user cannot write (applySocketNoFollow).
//
// Without a pane user it does nothing at all. Every mode Legion writes without one is the mode
// the writer itself gave the path — os.MkdirAll's, os.CreateTemp's 0600, the kernel's for a
// socket — so a deployment that names no pane user keeps exactly the modes it had, no path an
// operator widened on purpose is narrowed behind their back, and no symlink of an operator's own
// anywhere in its state directory is refused.
func (m Modes) Apply(path string, mode fs.FileMode) error {
	if !m.paneUser {
		return nil
	}
	return applyNoFollow(path, m.group, mode)
}

// ApplyTo is Apply on an open file: the temporary file a writer renames over the path it is
// replacing, which takes its mode and its group here, before the rename, so that no reader ever
// opens it at os.CreateTemp's 0600. A file under a directory the pane user can write — the gh
// bundle's, the Claude Code configuration — must be changed through the open file and not
// through its path, since that user can swap the path for one of its own between any two calls.
func (m Modes) ApplyTo(file *os.File, mode fs.FileMode) error {
	if !m.paneUser {
		return nil
	}
	if err := file.Chown(-1, m.group); err != nil {
		return fmt.Errorf("give %s to group %d: %w", file.Name(), m.group, err)
	}
	if err := file.Chmod(mode); err != nil {
		return fmt.Errorf("set the mode of %s to %04o: %w", file.Name(), mode, err)
	}
	return nil
}
