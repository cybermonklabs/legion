//go:build e2e

// The /proc reads of stale_plugin_background_live_test.go: a process's state, parent and start
// ticks, whether the process started at those ticks still runs, and the Oh My Pi process under a
// pane. Every live proof that drives real panes runs on Linux alone.
package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ---- processes -----------------------------------------------------------------------------------------

// procStat is the state letter and the start ticks of pid, from /proc/<pid>/stat, and whether it
// read. startTicks (localruntime_live_test.go) reads the ticks alone; the state is what tells a
// zombie from a process that runs.
func procStat(pid int) (string, uint64, bool) {
	state, _, ticks, ok := procStatParent(pid)
	return state, ticks, ok
}

// procStatParent is the state letter, the parent and the start ticks of pid, from
// /proc/<pid>/stat, and whether it read: the comm field may hold spaces and parentheses, so the
// fields are counted after its last `)`.
func procStatParent(pid int) (string, int, uint64, bool) {
	if pid <= 0 {
		return "", 0, 0, false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, 0, false
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return "", 0, 0, false
	}
	// After the comm, field 3 of the line (the state) is fields[0], the parent fields[1] and the
	// start ticks, field 22, fields[19].
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 {
		return "", 0, 0, false
	}
	parent, _ := strconv.Atoi(fields[1])
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return "", 0, 0, false
	}
	return fields[0], parent, ticks, true
}

// procRunning is whether pid is the process started at ticks and is no zombie.
func procRunning(pid int, ticks uint64) bool {
	state, started, ok := procStat(pid)
	return ok && state != "Z" && started == ticks
}

// staleChildIdentity pins the child before its wake; later reads never follow its PID file.
type staleChildIdentity struct {
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"startTicks"`
}

// readChildStat differs from procStat only where a negative control needs evidence: ENOENT and
// ESRCH prove disappearance, but a failed or malformed read is unknown, never an ended child.
// Keep the older helpers' boolean semantics for their existing callers.
func readChildStat(pid int, readFile func(string) ([]byte, error)) (state string, ticks uint64, ended bool, err error) {
	path := fmt.Sprintf("/proc/%d/stat", pid)
	data, err := readFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return "", 0, true, nil
		}
		return "", 0, false, fmt.Errorf("read %s: %w", path, err)
	}
	open, close := bytes.IndexByte(data, '('), bytes.LastIndexByte(data, ')')
	if open < 1 || close <= open {
		return "", 0, false, fmt.Errorf("malformed %s: no parenthesised command", path)
	}
	statPID, pidErr := strconv.Atoi(strings.TrimSpace(string(data[:open])))
	fields := strings.Fields(string(data[close+1:]))
	if pidErr != nil || statPID != pid || len(fields) < 20 {
		return "", 0, false, fmt.Errorf("malformed %s: wrong pid or too few fields", path)
	}
	// Count after the final ')', as procStatParent does: state is field 3, start ticks field 22.
	if len(fields[0]) != 1 || !strings.Contains("RSDZTtXxKWPI", fields[0]) {
		return "", 0, false, fmt.Errorf("malformed %s: invalid state %q", path, fields[0])
	}
	parent, parentErr := strconv.Atoi(fields[1])
	ticks, err = strconv.ParseUint(fields[19], 10, 64)
	if parentErr != nil || parent < 0 || err != nil || ticks == 0 {
		return "", 0, false, fmt.Errorf("malformed %s: invalid parent or start ticks", path)
	}
	return fields[0], ticks, fields[0] == "Z", nil
}

// captureChildIdentity requires a live original child with no marker. In particular, an absent
// stat here cannot pin an identity and cannot later be used as evidence of an interruption.
func captureChildIdentity(child *staleChild, readFile func(string) ([]byte, error)) (staleChildIdentity, error) {
	data, err := readFile(child.pidFile)
	if err != nil {
		return staleChildIdentity{}, fmt.Errorf("read child %s's pid: %w", child.name, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return staleChildIdentity{}, fmt.Errorf("child %s's pid is not a positive integer: %q", child.name, data)
	}
	_, ticks, ended, err := readChildStat(pid, readFile)
	if err != nil {
		return staleChildIdentity{}, err
	}
	if ended {
		return staleChildIdentity{}, fmt.Errorf("child %s's original process %d already ended", child.name, pid)
	}
	if _, err := readFile(child.markerFile); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return staleChildIdentity{}, fmt.Errorf("read child %s's marker: %w", child.name, err)
		}
		return staleChildIdentity{}, fmt.Errorf("child %s's marker already exists", child.name)
	}
	return staleChildIdentity{PID: pid, StartTicks: ticks}, nil
}

// staleChildEnd is an explicit observation independent of the lifecycle watch, which may already
// have stopped. ReadError makes an unknown state visible rather than turning it into death.
type staleChildEnd struct {
	staleChildIdentity
	ObservedAt   time.Time `json:"observedAt"`
	ChildEnded   bool      `json:"childEnded"`
	MarkerAbsent bool      `json:"markerAbsent"`
	ReadError    string    `json:"readError,omitempty"`
}

func observeChildEnd(original staleChildIdentity, marker string, readFile func(string) ([]byte, error)) staleChildEnd {
	seen := staleChildEnd{staleChildIdentity: original}
	_, ticks, ended, statErr := readChildStat(original.PID, readFile)
	if statErr == nil {
		seen.ChildEnded = ended || ticks != original.StartTicks
	}
	_, markerErr := readFile(marker)
	seen.MarkerAbsent = errors.Is(markerErr, os.ErrNotExist)
	if seen.MarkerAbsent {
		markerErr = nil
	}
	if err := errors.Join(statErr, markerErr); err != nil {
		seen.ReadError = err.Error()
	}
	seen.ObservedAt = time.Now()
	return seen
}

func TestObservedChildEndNeverCreditsAReadFailure(t *testing.T) {
	t.Parallel()
	original := staleChildIdentity{PID: 4211, StartTicks: 924000}
	stat := func(state, ticks string) []byte {
		return []byte("4211 (child (with) spaces) " + state + " 1" + strings.Repeat(" 0", 17) + " " + ticks)
	}
	running, zombie := stat("S", "924000"), stat("Z", "924000")
	tests := []struct {
		name         string
		stat         []byte
		statErr      error
		marker       []byte
		markerErr    error
		ended        bool
		absent       bool
		readError    bool
		witness      bool
		captureTicks uint64
	}{
		{name: "same identity running", stat: running, markerErr: os.ErrNotExist, absent: true, captureTicks: 924000},
		{name: "zombie", stat: zombie, markerErr: os.ErrNotExist, ended: true, absent: true, witness: true},
		{name: "stat ENOENT", statErr: &os.PathError{Op: "read", Path: "stat", Err: syscall.ENOENT}, markerErr: os.ErrNotExist, ended: true, absent: true, witness: true},
		{name: "stat ESRCH", statErr: fmt.Errorf("stat: %w", syscall.ESRCH), markerErr: os.ErrNotExist, ended: true, absent: true, witness: true},
		{name: "reused pid", stat: stat("S", "924001"), markerErr: os.ErrNotExist, ended: true, absent: true, witness: true, captureTicks: 924001},
		{name: "stat EACCES", statErr: syscall.EACCES, markerErr: os.ErrNotExist, absent: true, readError: true},
		{name: "empty stat", markerErr: os.ErrNotExist, absent: true, readError: true},
		{name: "missing closing parenthesis", stat: []byte("4211 (child S 1"), markerErr: os.ErrNotExist, absent: true, readError: true},
		{name: "short stat", stat: []byte("4211 (child) Z 1"), markerErr: os.ErrNotExist, absent: true, readError: true},
		{name: "bad ticks", stat: stat("Z", "bad"), markerErr: os.ErrNotExist, absent: true, readError: true},
		{name: "zero ticks", stat: stat("Z", "0"), markerErr: os.ErrNotExist, absent: true, readError: true},
		{name: "bad state", stat: stat("?", "924000"), markerErr: os.ErrNotExist, absent: true, readError: true},
		{name: "wrong pid", stat: bytes.Replace(zombie, []byte("4211"), []byte("4212"), 1), markerErr: os.ErrNotExist, absent: true, readError: true},
		{name: "present marker", stat: zombie, marker: []byte("finished"), ended: true},
		{name: "empty marker", stat: zombie, marker: []byte{}, ended: true},
		{name: "marker EACCES", stat: zombie, markerErr: syscall.EACCES, ended: true, readError: true},
		{name: "marker ESRCH is not ENOENT", stat: zombie, markerErr: syscall.ESRCH, ended: true, readError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &staleBackgroundLive{evidence: t.TempDir()}
			seen := observeChildEnd(original, "child.marker", func(path string) ([]byte, error) {
				switch path {
				case "/proc/4211/stat":
					return tt.stat, tt.statErr
				case "child.marker":
					return tt.marker, tt.markerErr
				default:
					t.Fatalf("read %q, not the pinned original process or its marker", path)
					return nil, os.ErrInvalid
				}
			})
			if seen.ChildEnded != tt.ended || seen.MarkerAbsent != tt.absent || (seen.ReadError != "") != tt.readError {
				t.Fatalf("observation = %+v; want ended=%t absent=%t readError=%t", seen, tt.ended, tt.absent, tt.readError)
			}
			r.writeInterruptionWitness(7, 8, seen)
			_, err := os.ReadFile(filepath.Join(r.evidence, "interrupted-work.jsonl"))
			if tt.witness && err != nil {
				t.Fatalf("observed interruption wrote no witness: %v", err)
			}
			if !tt.witness && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unconfirmed interruption wrote a witness (read error %v)", err)
			}
		})
	}
	t.Run("transient read error then valid end", func(t *testing.T) {
		t.Parallel()
		r := &staleBackgroundLive{evidence: t.TempDir()}
		for attempt := range 2 {
			seen := observeChildEnd(original, "child.marker", func(path string) ([]byte, error) {
				if path == "child.marker" {
					return nil, os.ErrNotExist
				}
				if path != "/proc/4211/stat" {
					t.Fatalf("read %q instead of the pinned original", path)
				}
				if attempt == 0 {
					return nil, syscall.EACCES
				}
				return zombie, nil
			})
			r.writeInterruptionWitness(7, 8, seen)
			data, err := os.ReadFile(filepath.Join(r.evidence, "interrupted-work.jsonl"))
			if attempt == 0 {
				if seen.ReadError == "" || !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("transient error credited: observation %+v, witness %q, error %v", seen, data, err)
				}
			} else if seen.ReadError != "" || err != nil || bytes.Count(data, []byte{'\n'}) != 1 {
				t.Fatalf("later valid end not credited once: observation %+v, witness %q, error %v", seen, data, err)
			}
		}
	})
	t.Run("initial capture requires a live identity and absent marker", func(t *testing.T) {
		t.Parallel()
		child := &staleChild{name: "R", pidFile: "child.pid", markerFile: "child.marker"}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got, err := captureChildIdentity(child, func(path string) ([]byte, error) {
					switch path {
					case child.pidFile:
						return []byte("4211\n"), nil
					case child.markerFile:
						return tt.marker, tt.markerErr
					default:
						return tt.stat, tt.statErr
					}
				})
				wantCapture := tt.captureTicks != 0
				want := staleChildIdentity{PID: original.PID, StartTicks: tt.captureTicks}
				if (err == nil) != wantCapture || (wantCapture && got != want) {
					t.Fatalf("capture = %+v, %v; want success=%t, identity=%+v", got, err, wantCapture, want)
				}
			})
		}
		for _, pid := range []string{"", "bad", "0", "-1"} {
			if _, err := captureChildIdentity(child, func(string) ([]byte, error) {
				return []byte(pid), nil
			}); err == nil {
				t.Errorf("captured invalid original pid %q", pid)
			}
		}
	})
}

// ompUnder is the process under the pane process panePID that runs the Oh My Pi binary omp (its
// /proc/<pid>/exe), and that process's start ticks; 0 where none runs.
func ompUnder(omp string, panePID int) (int, uint64) {
	real, err := filepath.EvalSymlinks(omp)
	if err != nil {
		return 0, 0
	}
	children := map[int][]int{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, 0
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if _, parent, _, ok := procStatParent(pid); ok {
			children[parent] = append(children[parent], pid)
		}
	}
	queue := []int{panePID}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil && exe == real {
			_, ticks, _ := procStat(pid)
			return pid, ticks
		}
		queue = append(queue, children[pid]...)
	}
	return 0, 0
}
