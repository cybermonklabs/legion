package claudebridge

import (
	"fmt"
	"io/fs"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
)

// Only /proc's positive answer ends the wait for an earlier Claude Code: no process with its pid,
// one of another identity, or one that exited and that no parent has reaped. A read of /proc that
// fails otherwise, or a stat this bridge cannot read, says nothing.
func TestAProcessIsGoneOnlyOnProcsPositiveAnswer(t *testing.T) {
	const pid = 4242
	const boot = "11111111-2222-4333-8444-555555555555"
	stat := []byte("4242 (claude (code)) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 777 19 20\n")
	denied := &fs.PathError{Op: "open", Path: "/proc", Err: fs.ErrPermission}
	missing := &fs.PathError{Op: "open", Path: "/proc", Err: fs.ErrNotExist}
	for _, row := range []struct {
		name    string
		bootErr error
		stat    []byte
		statErr error
		start   string
		lives   bool
		unknown bool
	}{
		{name: "the same process", stat: stat, start: boot + ":777", lives: true},
		{name: "no such process", statErr: missing, start: boot + ":777"},
		{name: "reaped between open and read", statErr: &fs.PathError{Op: "read", Path: "/proc/4242/stat", Err: syscall.ESRCH}, start: boot + ":777"},
		{name: "a reused pid", stat: stat, start: boot + ":776"},
		{name: "another boot", stat: stat, start: "00000000-0000-4000-8000-000000000000:777"},
		{name: "exited, not yet reaped", stat: []byte("4242 (claude (code)) Z 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 777 19 20\n"), start: boot + ":777"},
		{name: "being reaped", stat: []byte("4242 (claude (code)) X 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 777 19 20\n"), start: boot + ":777"},
		{name: "boot id denied", bootErr: denied, stat: stat, start: boot + ":777", unknown: true},
		{name: "boot id missing", bootErr: missing, stat: stat, start: boot + ":777", unknown: true},
		{name: "stat denied", statErr: denied, start: boot + ":777", unknown: true},
		{name: "malformed stat", stat: []byte("4242 (claude) S 1 2\n"), start: boot + ":777", unknown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := Config{readProc: func(path string) ([]byte, error) {
				switch path {
				case "/proc/sys/kernel/random/boot_id":
					return []byte(boot + "\n"), row.bootErr
				case "/proc/4242/stat":
					return row.stat, row.statErr
				}
				t.Fatalf("read %s", path)
				return nil, nil
			}}
			lives, err := cfg.processLives(pid, row.start)
			if (err != nil) != row.unknown || lives != row.lives {
				t.Fatalf("processLives = %v, %v; want lives %v, unknown %v", lives, err, row.lives, row.unknown)
			}
		})
	}
}

// A restart whose read of the earlier Claude Code's identity fails waits, as for a live one, and
// decides once /proc shows the process gone.
func TestARestartWaitsWhileTheEarlierProcessIsUnknown(t *testing.T) {
	const pid = 4242
	var gone atomic.Bool
	readProc := func(path string) ([]byte, error) {
		if path != fmt.Sprintf("/proc/%d/stat", pid) {
			return os.ReadFile(path)
		}
		if gone.Load() {
			return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
		}
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
	}
	seed, _ := earlierHandover(t, nil, nil, func(h *JournalRecord) {
		h.ClaudePID, h.ClaudeStart = pid, "boot:1"
	})
	clock := &stopClock{}
	files := &journalFiles{}
	r := startRigWith(t, readAhead, clock, func(cfg *Config) {
		cfg.journalFile, cfg.readProc = files.open, readProc
		seedJournal(t, *cfg, seed)
	}, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	r.logged("still runs is unknown")
	inbox.noAnswer()
	gone.Store(true)
	clock.raise(rereadDelay)
	inbox.undecidedAnswer("send")
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("the restart handed the frame over %d times", n)
	}
}
