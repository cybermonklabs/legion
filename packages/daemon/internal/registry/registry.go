// Package registry is the Go daemon's record of the legions running on this box: which team each
// one coordinates, the configuration it started from, and where to reach it.
//
// The file is `legions.json` in the state home (xdgstate.StateHome): `$XDG_STATE_HOME/legion`, or
// `~/.local/state/legion` where that variable is unset or relative.
package registry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/xdgstate"
)

// FileName is the registry's name under `<state home>/legion/`.
const FileName = "legions.json"

// Entry records one daemon and the identity of the process that registered it.
// The state directory is also protected by a lock held by that process.
type Entry struct {
	Team       string `json:"team"`
	ConfigPath string `json:"configPath"`
	PID        int    `json:"pid"`
	Port       int    `json:"port"`
	Bind       string `json:"bind"`
	// StateDir is the absolute, cleaned state directory: the worker stream socket, the panes'
	// secret files, and their home all live under it, so two live legions never share one.
	StateDir     string    `json:"stateDir"`
	StartedAt    time.Time `json:"startedAt"`
	ProcessStart string    `json:"-"`
	Control      string    `json:"-"`
	Revision     string    `json:"-"`
}

// Path is where the registry lives: `legion/legions.json` under the state home every Go reader of
// one takes (xdgstate.StateHome), with home as HOME: `$XDG_STATE_HOME/legion/legions.json`, and
// `<home>/.local/state/legion/legions.json` where that variable is unset or relative. A nil env
// reads the process environment.
func Path(env func(string) string, home string) string {
	if env == nil {
		env = os.Getenv
	}
	stateHome := xdgstate.StateHome(func(name string) string {
		if name == "HOME" {
			return home
		}
		return env(name)
	})
	return filepath.Join(stateHome, "legion", FileName)
}

// UserPath is the current user's registry path.
func UserPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the home directory the legions registry lives under: %w", err)
	}
	return Path(nil, home), nil
}

// Read is every legion the registry records, in team order. A registry no legion has written yet
// is no legions, not an error; a registry of another shape is refused by name, because this file
// is the Go daemon's alone and a foreign shape in it is a bug to read out loud.
func Read(path string) ([]Entry, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the legions registry at %s: %w", path, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var entries []Entry
	if err := decoder.Decode(&entries); err != nil {
		return nil, fmt.Errorf("read the legions registry at %s: %w", path, err)
	}
	for i := range entries {
		readIdentity(&entries[i])
	}
	return entries, nil
}

// Find is the entry for one team, and whether the registry has one.
func Find(path, team string) (Entry, bool, error) {
	entries, err := Read(path)
	if err != nil {
		return Entry{}, false, err
	}
	for _, e := range entries {
		if e.Team == team {
			return e, true, nil
		}
	}
	return Entry{}, false, nil
}

// Claim records a starting legion, and only while no live process holds the team or the state
// directory. The check and the write are one critical section: two starts that read, checked and
// then wrote would both pass the check, and the loser's release would delete the winner's claim —
// leaving a serving daemon with no record at all. Returns the entry that holds the team and false
// when one does, and the caller's own entry and true when it took it. A team whose entry names a
// pid nothing holds is reclaimed, which is how a crashed daemon's record is replaced.
//
// A live legion of another team on the same state directory is refused with an error naming both
// teams and the directory: the directory is where a legion's worker stream socket, its panes'
// secret files, and their home live, so a second daemon on it would take over the first's socket
// and prune the files its panes read. A daemon on the same database also holds its project there.
//
// The read-modify-write is inlined rather than delegated: `withLock` is a flock per call and
// flock is per open file description, so a Claim that took the lock and called another locking
// function would wait for itself.
func Claim(path string, entry Entry) (Entry, bool, error) {
	var held Entry
	var mine bool
	err := withLock(path, func() error {
		entries, err := Read(path)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.PID == entry.PID || !Alive(e) {
				continue
			}
			if e.Team == entry.Team {
				held, mine = e, false
				return nil
			}
			if e.StateDir == entry.StateDir {
				return fmt.Errorf("%s cannot start on state directory %s: legion %s is running on it (pid %d)",
					entry.Team, entry.StateDir, e.Team, e.PID)
			}
		}
		if entry.ProcessStart != "" {
			if err := writeIdentity(entry); err != nil {
				return err
			}
		}
		entries = slices.DeleteFunc(entries, func(e Entry) bool { return e.Team == entry.Team })
		held, mine = entry, true
		return write(path, append(entries, entry))
	})
	if err != nil {
		return Entry{}, false, err
	}
	return held, mine, nil
}

// RemoveIf removes only the process incarnation in want, preserving any replacement.
func RemoveIf(path string, want Entry) error {
	return withLock(path, func() error {
		entries, err := Read(path)
		if err != nil {
			return err
		}
		kept := slices.DeleteFunc(entries, func(e Entry) bool {
			return e.Team == want.Team && e.PID == want.PID && e.ProcessStart == want.ProcessStart
		})
		if len(kept) == len(entries) {
			return nil
		}
		return write(path, kept)
	})
}

// ProcessStart identifies a process by its kernel-recorded start.
func ProcessStart(pid int) (string, error) {
	start, _, err := readProcessStart(pid)
	return start, err
}

func processMatches(pid int, want string) bool {
	start, live, err := readProcessStart(pid)
	return err == nil && live && start == want
}

func readProcessStart(pid int) (string, bool, error) {
	if pid <= 0 {
		return "", false, fmt.Errorf("invalid pid %d", pid)
	}
	return readKernelProcessStart(pid)
}

// Alive reports whether the process still matches the identity in the entry.
func Alive(entry Entry) bool {
	pid := entry.PID
	if pid <= 0 {
		return false
	}
	if !fault.ProcProbeExists(syscall.Kill(pid, 0)) {
		return false
	}
	if entry.ProcessStart != "" {
		return processMatches(pid, entry.ProcessStart)
	}
	// kept for one release: registry-legacy-process-identity
	cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return true
	}
	argv0, _, _ := bytes.Cut(cmdline, []byte{0})
	name := filepath.Base(string(argv0))
	return name == "legion" || name == "legiond"
}

// write replaces the registry by rename, so a reader sees the whole file or the previous one,
// never a half-written list of the legions running on this box.
func write(path string, entries []Entry) error {
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Team, b.Team) })
	if entries == nil {
		entries = []Entry{}
	}
	encoded, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the legions registry: %w", err)
	}
	encoded = append(encoded, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make the legions registry directory %s: %w", dir, err)
	}
	temp, err := os.CreateTemp(dir, ".legions-*.json")
	if err != nil {
		return fmt.Errorf("write the legions registry at %s: %w", path, err)
	}
	defer os.Remove(temp.Name())

	if _, err := temp.Write(encoded); err != nil {
		temp.Close()
		return fmt.Errorf("write the legions registry at %s: %w", path, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("write the legions registry at %s: %w", path, err)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return fmt.Errorf("replace the legions registry at %s: %w", path, err)
	}
	return nil
}

// withLock serializes the read-modify-write, because two legions starting at once are two
// processes rewriting one file and the loser's entry would be the one that vanished. The lock is
// its own file: the registry's inode changes on every write, so a lock held on it would lock
// nothing. A process that dies holding the lock releases it — the kernel closes the descriptor.
func withLock(path string, change func() error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make the legions registry directory %s: %w", dir, err)
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open the legions registry lock for %s: %w", path, err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock the legions registry at %s: %w", path, err)
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	return change()
}
