package paneuser

import (
	"crypto/rand"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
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
// A writer applies two things, because neither the mkdir nor the write of a replacement can
// write them itself: the mode, with an explicit chmod, since the process umask clears bits of
// the mode a mkdir and an open are given, and a replacement makes its temporary file 0600
// whatever mode its reader needs; and the group, which changes nothing when there is no pane
// user. The makers here apply both themselves (MakeDir, MakeDirForPaneUser, MakeDirIfMissing,
// WriteFile), so that a writer cannot leave one out; without a pane user the two makers that
// leave a directory that stands as it is are the os.MkdirAll alone their writers have always
// called, whose mode the umask narrows.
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

// SharedFile is the mode of a file the pane user writes as well as reads, which the daemon made
// or a process of the daemon's own user wrote before the deployment named a pane user — a Claude
// Code transcript that pane appends to (ShareTheDaemonsTree): 0660 under a pane user, and 0600
// without one.
func (m Modes) SharedFile() fs.FileMode {
	if !m.paneUser {
		return 0o600
	}
	return 0o660
}

// Root is the mode of the state directory itself: 0710 under a pane user and 0700 without one.
// The group passes through it to the directories it is told — its own state directory, the
// secret files it is pointed at, the worker stream socket, its workspace — and does not list it,
// which would show it the daemon's own directories.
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
// caller read off this value: the group first, because a chown can clear the setgid bit a chmod
// has just set, and the mode after it, which is also the order that never widens a path before
// it belongs to the group. The makers of a directory a pane uses apply the two themselves
// (MakeDir, MakeDirForPaneUser, MakeDirIfMissing); what is left here is the two paths none of
// them makes — the state directory, which stands where the operator's `state_dir` names and is
// made with the directories above it (PrepareStateDir), and the worker stream's unix socket,
// which no open takes (internal/stream's Listen).
//
// It changes neither through the path. It opens path itself, following no symlink at any step of
// it, and changes the group and the mode through that descriptor (applyNoFollow); where a symlink
// stands at any element, it changes nothing and refuses, naming that element and saying the
// daemon makes no symlink there. That is what keeps a pane user from pointing the daemon at
// another directory: the directories such a user writes are 02770 of its group with no sticky bit
// (SharedDir), so it may put a symlink of its own where the daemon made `panes/credentials`,
// `claude/<claim>`, `repos/github.com` or its own workspace, and os.Chown and os.Chmod would give
// what that symlink names to its group, writable.
//
// Under a pane user, then, no element of a path handed here may be a symlink, the state
// directory's own ancestors included, and what stands at the last element is a directory or that
// socket and nothing else (applyUnder). The socket is the one path of these that cannot be opened
// at all, so its group and mode are changed by its name under the descriptor of the daemon's own
// `<state_dir>`, which the pane user cannot write (applySocketNoFollow).
//
// Without a pane user it does nothing at all. Every mode Legion writes without one is the mode
// the writer itself gave the path — a maker's, a replacement's, the kernel's for a socket — so a
// deployment that names no pane user keeps exactly the modes it had, no path an operator widened
// on purpose is narrowed behind their back, and no symlink of an operator's own anywhere in its
// state directory is refused.
func (m Modes) Apply(path string, mode fs.FileMode) error {
	if !m.paneUser {
		return nil
	}
	return applyNoFollow(path, m.group, mode)
}

// MakeDir makes the directory at path and gives it mode and the group a pane reads it by,
// whether this call made it or an earlier run did, under a pane user and without. It is the
// maker of each directory that holds a secret or a program a pane reads or runs — the secret
// files' directory and the provider keys' below it, a claim's gh bundle and each owner's
// directory in it, the launcher directory — whose writers have always brought it back to its
// mode at every write, so that none of them is left at another mode by a writer that forgot to
// apply one.
//
// The mode is applied whether or not this call made the directory: without a pane user it
// brings one an operator widened back to 0700, as those writers always have, and a deployment
// that names a pane user after a run without one finds every one of these standing at the mode
// the earlier run wrote, and a pane that cannot enter them reads nothing. Every other directory
// a pane uses is made by a maker that leaves one that stands as it is, in a deployment with no
// pane user (MakeDirForPaneUser) or in both (MakeDirIfMissing).
//
// Under a pane user the directory is made under a descriptor of the directory above it, opened
// following no symlink at any step of the path, and takes its group and mode through a
// descriptor of itself (makeAndApplyDirNoFollow): nothing is made or changed where a symlink
// that user put at an element leads, and the directory is never owner-only for a moment of its
// making, so a pane reading its own files while a launch or a refresh writes them again is never
// refused. The directories above it must stand already, as the boot's own maker leaves them
// (PrepareStateDir).
//
// Without a pane user it is os.MkdirAll and the chmod every writer of these made: the
// directories above path are made as well, the path is resolved through every link in it, as an
// operator's own state directory may be reached through one, and the mode is the 0700 Legion has
// always written.
func (m Modes) MakeDir(path string, mode fs.FileMode) error {
	if m.paneUser {
		return makeAndApplyDirNoFollow(path, m.group, mode)
	}
	if err := os.MkdirAll(path, mode); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

// MakeDirForPaneUser makes the directory at path, and gives one that stands the mode and the
// group a pane reads it by where the deployment names a pane user, and leaves it exactly as it
// is where it names none: it is MakeDir under a pane user and MakeDirIfMissing without one. It is
// the maker of each directory a pane works or keeps its own data in that the daemon makes — a
// pane's working directory (the controller's, and an issue's where the project names no
// repository), and the `claude` directory and a claim's own Claude Code directory in it — each of
// which a deployment with no pane user has always made with os.MkdirAll alone.
//
// Without a pane user, then, one that stands keeps its mode and its owner: a directory an
// operator widened on purpose stays widened, and one another user owns fails no launch with a
// chmod the kernel refuses. Under a pane user one an earlier run without a pane user left
// owner-only is brought to the mode a pane enters it by, since a pane that cannot enter its
// working directory or its Claude Code directory cannot run as it must.
func (m Modes) MakeDirForPaneUser(path string, mode fs.FileMode) error {
	if m.paneUser {
		return m.MakeDir(path, mode)
	}
	return m.MakeDirIfMissing(path, mode)
}

// MakeDirIfMissing makes the directory at path where nothing stands there and gives what it made
// mode and the group a pane reads it by; a directory that stands keeps its mode and its group,
// under a pane user and without. It is the maker of the layout above a clone and a workspace
// (internal/daemon's ensureLayout), which an operator may have widened on
// purpose and which the workspace helper makes its own directories under as the pane user: a
// chown of one that user made would be refused, and the provision with it.
//
// Under a pane user it makes the directory through the walk MakeDir makes one through, following
// no symlink at any step of the path, and gives only what it made the group and the mode
// (makeDirIfMissingNoFollow). Without a pane user it is the os.MkdirAll alone every provision has
// made these with: the directories above path are made as well, and the process umask narrows
// the mode of each one it makes.
func (m Modes) MakeDirIfMissing(path string, mode fs.FileMode) error {
	if m.paneUser {
		return makeDirIfMissingNoFollow(path, m.group, mode)
	}
	return os.MkdirAll(path, mode)
}

// WriteFile writes content as the file at path, at mode and in the group a pane reads it by: it
// is how the daemon writes every file a pane reads — the secret files and the Claude Code MCP
// configuration, the gh bundle's files, the provider keys' and the launcher scripts. A file is
// written whole or not at all: a temporary file of this writer's
// own in path's directory takes the content, the group and the mode, and is then renamed over
// path, so a reader of path opens the old file or the new one and never a half-written one, at
// the mode its reader needs and never at the 0600 the temporary file is made with; and a fifo, a
// link or anything else a pane left at path is replaced without being opened, followed or waited
// on. The temporary file is removed when any step fails.
//
// The content is synced before the rename, so a file that is there after a crash holds what the
// write put in it and not a tail of zeros. A program — a file whose mode gives any execute bit:
// the launcher's wrappers — is written under syscall.ForkLock from
// the open of its temporary file to its close, for the reason programfile.Write holds it: a pane
// runs it the moment the rename lands, and Linux refuses to run a file that another process
// holds open for writing, which every fork of this one does until its own exec. The content is
// in memory, so no fork waits on a read of its own. No process runs any other file written here
// — a secret file, the MCP configuration, a gh file, a provider key, the system prompt — so its
// write and its sync hold no lock, and no git, jj or tmux the daemon starts waits for one to
// reach the disk (heldWhileOpen).
//
// Under a pane user it writes through no symlink at any step of path (replaceNoFollow), because
// some of those files stand in directories that user writes: `<state_dir>/claude/<claim>`, which
// every Claude Code launch writes the MCP configuration into, is 02770 of its group with no
// sticky bit, so it may rename the file or the directory away and put a symlink of its own in
// the place of either. A write by name — os.CreateTemp and os.Rename, which this was — resolves
// every link of the path it is given, so the daemon's own file would be made, as the daemon's
// user, wherever the pane pointed: its home, the directory its legion.yaml stands in.
//
// Without a pane user it is the temporary file and the rename Legion has always written, the
// path resolved by the kernel through every link in it: a deployment that names no pane user has
// no user to guard a path against, and an operator's own symlink — a state directory reached
// through one — keeps working exactly as it did, as it does for Apply. The group is left as it
// is, and the mode is the owner-only one the writer asks for.
func (m Modes) WriteFile(path string, mode fs.FileMode, content string) error {
	return m.replaceFile(path, heldWhileOpen(mode), func(file *os.File) error {
		if _, err := file.WriteString(content); err != nil {
			return err
		}
		if atSync != nil {
			atSync(path)
		}
		if err := file.Sync(); err != nil {
			return err
		}
		// The group first, as Apply changes the two in that order, and only where there is a
		// pane user: without one the group a chown would name is -1, and the file keeps the
		// daemon's own.
		if m.paneUser {
			if err := file.Chown(-1, m.group); err != nil {
				return fmt.Errorf("give %s to group %d: %w", path, m.group, err)
			}
		}
		if err := file.Chmod(mode); err != nil {
			return fmt.Errorf("set the mode of %s to %04o: %w", path, mode, err)
		}
		return nil
	})
}

// atSync is nil but in a test, which stands in a slow sync at the point WriteFile syncs the
// content of the file at path, under whatever the write holds across its sync.
var atSync func(path string)

// heldWhileOpen is what a write of a file at mode holds from the open of its temporary file to
// its close: syscall.ForkLock's read side where mode gives any execute bit, which makes the file
// a program a pane may run the moment its rename lands, and nothing for any other file, so that
// no fork waits on its write or on its sync.
func heldWhileOpen(mode fs.FileMode) sync.Locker {
	if mode&0o111 != 0 {
		return syscall.ForkLock.RLocker()
	}
	return holdsNothing{}
}

// holdsNothing is what the write of a file no process runs holds while it is open (heldWhileOpen).
type holdsNothing struct{}

func (holdsNothing) Lock()   {}
func (holdsNothing) Unlock() {}

// replaceFile is WriteFile's temporary file and rename: write fills a temporary file of this
// writer's own in path's directory, which is then renamed over path. write is handed the open
// file and gives it the group and the mode its reader needs through that handle, before the
// rename, and held is held from the file's open to its close (fill).
func (m Modes) replaceFile(path string, held sync.Locker, write func(*os.File) error) error {
	if m.paneUser {
		return replaceNoFollow(path, held, write)
	}
	temporary := filepath.Join(filepath.Dir(path), temporaryName(filepath.Base(path)))
	made, err := fill(held, func() (*os.File, error) {
		return os.OpenFile(temporary, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	}, write)
	if !made {
		return err
	}
	if err == nil {
		err = os.Rename(temporary, path)
	}
	if err != nil {
		// The write's own error is the whole answer, and the removal's is dropped: a caller
		// logs the innermost cause of what it is handed (internal/daemon's instructionsCopy's
		// refused, which logs a refusal that stands once), and a second error joined here would
		// end that unwrap at the join and put this file's name, which is a new one at each try,
		// in every line.
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

// fill opens a temporary file with open, hands it to write and closes it, holding held from the
// open to the close, and answers whether open made the file: its caller removes the file where
// any step after the open fails, and leaves alone a name it never made.
func fill(held sync.Locker, open func() (*os.File, error), write func(*os.File) error) (bool, error) {
	held.Lock()
	defer held.Unlock()
	file, err := open()
	if err != nil {
		return false, err
	}
	err = write(file)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return true, err
}

// temporaryName is what a replacement of the file name calls the file it writes before the
// rename: a hidden name of its own in the same directory, so the rename stays within one
// filesystem and no reader of the directory takes the half-written file for the real one. The
// name ends in the random text crypto/rand makes, as the launcher directory names its own
// temporary script (internal/runtime/workerbin's installScript), so no two writers of one path
// meet and no reader of the directory can make the name first.
func temporaryName(name string) string { return "." + name + "." + rand.Text() }
