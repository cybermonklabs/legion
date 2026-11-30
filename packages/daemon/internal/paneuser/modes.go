package paneuser

import "io/fs"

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

// Dir is the mode of a directory a pane enters and reads: 02750 under a pane user, so the group
// reads it and every file made in it keeps that group, and 0700 without one.
func (m Modes) Dir() fs.FileMode {
	if !m.paneUser {
		return 0o700
	}
	return 0o750 | fs.ModeSetgid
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
