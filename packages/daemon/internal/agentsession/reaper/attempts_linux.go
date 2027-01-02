package reaper

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

// Attempts are kept beside the socket, one JSON line per transition, appended and fsynced before
// the transition is answered or acted on: a claim, an abort, the mark that a clone is about to be
// made and the leaf it is made into, the child the clone became, and an exec that failed inside
// the clone with what its leaf read afterwards. A reaper that restarts on this socket reads them
// back, so it answers for every right it ever held.
//
// Memory alone is not enough. A restarted reaper that forgot a claim would answer ErrNoClaim for
// a right it may already have used, and a tombstone it then wrote for that attempt would be a
// false proof that nothing was cloned.
const attemptsName = "attempts.jsonl"

// The transitions an attempt's line can record.
const (
	opClaim   = "claim"
	opAbort   = "abort"
	opCloned  = "cloned"
	opStarted = "started"
	opFailed  = "failed"
)

type attemptLine struct {
	AttemptID uuid.UUID `json:"attempt_id"`
	Op        string    `json:"op"`
	// Child is the process a clone became, on a started line.
	Child *Child `json:"child,omitempty"`
	// ExecError is why the clone's exec failed, on a failed line.
	ExecError string `json:"exec_error,omitempty"`
	// LeafID is the kernel id of the call leaf the clone was made into, on a cloned line, and of
	// the leaf that was read, on a failed line. Zero is no leaf: a standalone reaper has none.
	LeafID uint64 `json:"leaf_id,omitempty"`
	// LeafEmpty says, on a failed line, that the leaf named by LeafID read populated 0 through
	// its pinned descriptor after Start had reaped the clone.
	LeafEmpty bool `json:"leaf_empty,omitempty"`
}

func attemptsPath(socket string) string { return filepath.Join(filepath.Dir(socket), attemptsName) }

// ErrJournalBroken is a transition refused because an earlier append to the attempts journal
// failed and the journal could not be cut back to where it was. A line appended after a torn one
// would join it into a line nobody can read, and a restart would then refuse the whole journal, so
// nothing more is kept, or acted on, by this process.
var ErrJournalBroken = errors.New("reaper: the attempts journal could not be repaired after a failed append")

// ErrJournalLost is a claim or a tombstone refused by a restarted reaper whose generation record
// says the generation forked and whose attempts journal is gone. What that journal held is
// unknown, not empty: a right it held may have been claimed and cloned, so no right is granted
// again and no abort is made into a proof that nothing was cloned.
var ErrJournalLost = errors.New("reaper: this generation forked and its attempts journal is gone")

// keepAttempt appends one transition durably. The caller holds s.mu. The first append also syncs
// the directory, so the journal's name survives a crash as well as its lines.
//
// An append that fails or falls short, or whose sync fails, is cut back off the file, which is
// synced again, so the journal ends on its last whole line and the next append starts a line of
// its own. When that repair fails too, the journal is broken for this process: every later
// transition is refused with ErrJournalBroken and none is acted on.
func (s *Supervisor) keepAttempt(line attemptLine) error {
	if s.journalBroken != nil {
		return fmt.Errorf("reaper: keep attempt %s: %w", line.AttemptID, s.journalBroken)
	}
	f, err := os.OpenFile(s.attemptsPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("reaper: keep attempt %s: %w", line.AttemptID, err)
	}
	body, err := json.Marshal(line)
	if err != nil {
		return errors.Join(fmt.Errorf("reaper: keep attempt %s: %w", line.AttemptID, err), f.Close())
	}
	info, err := f.Stat()
	if err != nil {
		return errors.Join(fmt.Errorf("reaper: keep attempt %s: %w", line.AttemptID, err), f.Close())
	}
	if err := s.appendSynced(f, append(body, '\n')); err != nil {
		failed := fmt.Errorf("reaper: keep attempt %s: %w", line.AttemptID, err)
		if repairErr := cutBack(f, info.Size()); repairErr != nil {
			s.journalBroken = fmt.Errorf("%w: the append failed (%v) and cutting it back failed (%v)", ErrJournalBroken, err, repairErr)
			failed = fmt.Errorf("reaper: keep attempt %s: %w", line.AttemptID, s.journalBroken)
		}
		return errors.Join(failed, f.Close())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("reaper: keep attempt %s: %w", line.AttemptID, err)
	}
	if !s.attemptsSynced {
		if err := syncDir(filepath.Dir(s.attemptsPath)); err != nil {
			return fmt.Errorf("reaper: keep attempt %s: %w", line.AttemptID, err)
		}
		s.attemptsSynced = true
	}
	return nil
}

// appendSynced writes one whole line at the end of the journal and syncs it. A write that
// reports fewer bytes than the line, with or without an error, is a failed append.
func (s *Supervisor) appendSynced(f *os.File, line []byte) error {
	write := (*os.File).Write
	if s.writeJournal != nil {
		write = s.writeJournal
	}
	n, err := write(f, line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return err
	}
	return f.Sync()
}

// cutBack truncates the journal to the size it had before a failed append and syncs it, so the
// part of the line that reached the file, if any, is gone from the disk as well.
func cutBack(f *os.File, size int64) error {
	if err := f.Truncate(size); err != nil {
		return err
	}
	return f.Sync()
}

// readAttempts reads back every attempt an earlier reaper on this socket held.
//
// A last line with no newline is an append a crash cut short, and it is dropped. Nothing rested
// on it: every line is synced before its transition is answered, and a clone follows only a
// synced cloned line, so a transition whose line never completed was never acted on. The torn
// tail is cut off the file too, so the next append starts a line of its own rather than
// completing the torn one into a line nobody can read.
func readAttempts(path string) (map[uuid.UUID]*attempt, error) {
	held := map[uuid.UUID]*attempt{}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return held, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reaper: read attempts: %w", err)
	}
	defer f.Close()
	lines := bufio.NewReader(f)
	var whole int64
	for {
		line, err := lines.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if len(line) > 0 {
				if err := f.Truncate(whole); err != nil {
					return nil, fmt.Errorf("reaper: cut the torn attempt line: %w", err)
				}
				if err := f.Sync(); err != nil {
					return nil, fmt.Errorf("reaper: cut the torn attempt line: %w", err)
				}
			}
			return held, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reaper: read attempts: %w", err)
		}
		whole += int64(len(line))
		var entry attemptLine
		if err := json.Unmarshal(line, &entry); err != nil {
			return nil, fmt.Errorf("reaper: read attempts: %w", err)
		}
		if entry.AttemptID == uuid.Nil {
			return nil, errors.New("reaper: a kept attempt names no attempt")
		}
		at, known := held[entry.AttemptID]
		if !known {
			// The first line of an attempt is its claim, or the tombstone of an abort that came
			// before any claim: either way the attempt is held from here on.
			at = &attempt{state: StateClaimed}
			held[entry.AttemptID] = at
		}
		switch entry.Op {
		case opClaim:
		case opAbort:
			// Abort refuses an attempt that cloned, so an abort line after a clone is never
			// written; if one is found anyway, the clone is what the record keeps.
			if at.state == StateClaimed && !at.cloned {
				at.state, at.abortKept = StateAborted, true
			}
		case opCloned:
			at.cloned, at.leafID = true, entry.LeafID
		case opStarted:
			at.cloned, at.state = true, StateStarted
			if entry.Child != nil {
				at.child = *entry.Child
			}
		case opFailed:
			at.cloned, at.state, at.execError = true, StateFailed, entry.ExecError
			// The reading counts only for the leaf the clone line named before the clone was made:
			// a failed line that names no leaf, or another one, proves nothing of this clone.
			at.leafEmpty = entry.LeafEmpty && entry.LeafID != 0 && entry.LeafID == at.leafID
		default:
			return nil, fmt.Errorf("reaper: a kept attempt records the unknown transition %q", entry.Op)
		}
	}
}

// repinLeaves pins again the call leaf of every attempt that cloned, for a reaper that restarted:
// a leaf that still exists may hold a call's processes, and only a pinned leaf is killed and read
// by the drain. Only the leaf the cloned line named is pinned: the directory at the leaf's path
// must carry that line's kernel id. A leaf that is gone, or replaced by a cgroup of another id,
// was removed while unpopulated (attempt.leafGone says why that covers it), and nothing at its
// name is pinned, so the drain never kills or reads a cgroup that is not this attempt's. A leaf
// that cannot be read keeps why on the attempt, and callsEnded refuses to answer while it does.
// pin is Pin in production; a test passes a pin that reads an ordinary directory as a leaf.
func repinLeaves(instance *Instance, held map[uuid.UUID]*attempt, pin func(string) (*Instance, error)) {
	if instance == nil {
		return
	}
	for id, at := range held {
		if !at.cloned || at.leafID == 0 {
			continue
		}
		path := filepath.Join(instance.Path(), callLeafPrefix+id.String())
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			at.leafGone = true
			continue
		} else if err != nil {
			at.leafUnread = fmt.Errorf("reaper: read the leaf %s of attempt %s: %w", path, id, err)
			continue
		}
		leaf, err := pin(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			at.leafGone = true
		case err != nil:
			at.leafUnread = fmt.Errorf("reaper: pin the leaf %s of attempt %s: %w", path, id, err)
		case leaf.KernelID != at.leafID:
			_ = leaf.Close()
			at.leafGone = true
		default:
			at.leaf = leaf
		}
	}
}
