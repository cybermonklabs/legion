package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// readProcStat reads the state, parent and start ticks from /proc/<pid>/stat. The command may
// contain spaces and parentheses, so fields are counted after its final ')'.
func readProcStat(pid int, readFile func(string) ([]byte, error)) (state string, parent int, ticks uint64, err error) {
	path := fmt.Sprintf("/proc/%d/stat", pid)
	data, err := readFile(path)
	if err != nil {
		return "", 0, 0, fmt.Errorf("read %s: %w", path, err)
	}
	open, close := bytes.IndexByte(data, '('), bytes.LastIndexByte(data, ')')
	if open < 1 || close <= open {
		return "", 0, 0, fmt.Errorf("malformed %s: no parenthesised command", path)
	}
	statPID, pidErr := strconv.Atoi(strings.TrimSpace(string(data[:open])))
	fields := strings.Fields(string(data[close+1:]))
	if pidErr != nil || statPID != pid || len(fields) < 20 {
		return "", 0, 0, fmt.Errorf("malformed %s: wrong pid or too few fields", path)
	}
	// After the command, field 3 (state) is fields[0], parent is fields[1], and field 22
	// (start ticks) is fields[19]. Zero start ticks are valid for a process born at boot.
	if len(fields[0]) != 1 || !strings.Contains("RSDZTtXxKWPI", fields[0]) {
		return "", 0, 0, fmt.Errorf("malformed %s: invalid state %q", path, fields[0])
	}
	parent, parentErr := strconv.Atoi(fields[1])
	ticks, err = strconv.ParseUint(fields[19], 10, 64)
	if parentErr != nil || parent < 0 || err != nil {
		return "", 0, 0, fmt.Errorf("malformed %s: invalid parent or start ticks", path)
	}
	return fields[0], parent, ticks, nil
}

// staleChildIdentity pins the child before its wake; later reads never follow its PID file.
type staleChildIdentity struct {
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"startTicks"`
}

// readChildStat requires positive start ticks for the interruption witness. ENOENT and ESRCH
// prove disappearance, but a failed or malformed read is unknown, never an ended child.
func readChildStat(pid int, readFile func(string) ([]byte, error)) (ticks uint64, ended bool, err error) {
	state, _, ticks, err := readProcStat(pid, readFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return 0, true, nil
		}
		return 0, false, err
	}
	if ticks == 0 {
		return 0, false, fmt.Errorf("malformed /proc/%d/stat: invalid parent or start ticks", pid)
	}
	return ticks, state == "Z", nil
}

// captureChildIdentity requires a live original child with no marker. An absent stat cannot
// pin an identity and cannot later be used as evidence of an interruption.
func captureChildIdentity(pidFile, markerFile string, readFile func(string) ([]byte, error)) (staleChildIdentity, error) {
	data, err := readFile(pidFile)
	if err != nil {
		return staleChildIdentity{}, fmt.Errorf("read child pid %s: %w", pidFile, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return staleChildIdentity{}, fmt.Errorf("child pid in %s is not a positive integer: %q", pidFile, data)
	}
	ticks, ended, err := readChildStat(pid, readFile)
	if err != nil {
		return staleChildIdentity{}, err
	}
	if ended {
		return staleChildIdentity{}, fmt.Errorf("child's original process %d already ended", pid)
	}
	if _, err := readFile(markerFile); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return staleChildIdentity{}, fmt.Errorf("read child marker %s: %w", markerFile, err)
		}
		return staleChildIdentity{}, fmt.Errorf("child marker %s already exists", markerFile)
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
	ticks, ended, statErr := readChildStat(original.PID, readFile)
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

// appendEvidence appends one JSON line best-effort. Concurrent callers hold their evidence lock.
func appendEvidence(evidence, name string, value any) {
	line, err := json.Marshal(value)
	if err != nil {
		return
	}
	if file, err := os.OpenFile(filepath.Join(evidence, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = file.Write(append(line, '\n'))
		_ = file.Close()
	}
}

// writeInterruptionWitness writes only a confirmed, unmarked end of the pinned original child,
// naming the check whose failure follows it and that child. The write is best-effort; the shell
// reader refuses missing or partial output.
func writeInterruptionWitness(evidence, check, child string, from, to uint64, seen staleChildEnd) {
	if seen.PID <= 0 || seen.StartTicks == 0 || from == 0 || to <= from || seen.ObservedAt.IsZero() ||
		!seen.ChildEnded || !seen.MarkerAbsent || seen.ReadError != "" {
		return
	}
	appendEvidence(evidence, "interrupted-work.jsonl", struct {
		Check string `json:"check"`
		Child string `json:"child"`
		staleChildEnd
		FromGeneration uint64 `json:"fromGeneration"`
		ToGeneration   uint64 `json:"toGeneration"`
	}{
		Check: check, Child: child, staleChildEnd: seen,
		FromGeneration: from, ToGeneration: to,
	})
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
		{name: "running with present marker", stat: running, marker: []byte("finished")},
		{name: "running with empty marker", stat: running, marker: []byte{}},
		{name: "running with marker EACCES", stat: running, markerErr: syscall.EACCES, readError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			evidence := t.TempDir()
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
			writeInterruptionWitness(evidence, "race-child-alive", "R", 7, 8, seen)
			_, err := os.ReadFile(filepath.Join(evidence, "interrupted-work.jsonl"))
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
		evidence := t.TempDir()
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
			writeInterruptionWitness(evidence, "race-child-alive", "R", 7, 8, seen)
			data, err := os.ReadFile(filepath.Join(evidence, "interrupted-work.jsonl"))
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
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got, err := captureChildIdentity("child.pid", "child.marker", func(path string) ([]byte, error) {
					switch path {
					case "child.pid":
						return []byte("4211\n"), nil
					case "child.marker":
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
			if _, err := captureChildIdentity("child.pid", "child.marker", func(string) ([]byte, error) {
				return []byte(pid), nil
			}); err == nil {
				t.Errorf("captured invalid original pid %q", pid)
			}
		}
	})
}

// TestInterruptionWitnessMatchesShellFixture holds the writer to the record the shell reader
// accepts: the fixture is race-child-alive's witness, and boot-hold's is the same record with its
// check and child replaced, as the Bun shell-verdict test replaces them for its accepted row.
func TestInterruptionWitnessMatchesShellFixture(t *testing.T) {
	t.Parallel()
	fixture, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "scripts", "e2e", "lib", "stale-plugin-interruption.fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	decode := func(t *testing.T, data []byte) map[string]any {
		t.Helper()
		var value map[string]any
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
		if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
			t.Fatalf("expected one JSON object, got further content: %v", err)
		}
		return value
	}
	for _, tt := range []struct{ check, child string }{{"race-child-alive", "R"}, {"boot-hold", "B0"}} {
		t.Run(tt.check, func(t *testing.T) {
			t.Parallel()
			evidence := t.TempDir()
			seen := observeChildEnd(staleChildIdentity{PID: 4211, StartTicks: 924000}, "child.marker", func(path string) ([]byte, error) {
				if path != "/proc/4211/stat" && path != "child.marker" {
					t.Fatalf("unexpected observation read %q", path)
				}
				return nil, os.ErrNotExist
			})
			seen.ObservedAt = time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
			writeInterruptionWitness(evidence, tt.check, tt.child, 7, 8, seen)
			data, err := os.ReadFile(filepath.Join(evidence, "interrupted-work.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Count(data, []byte{'\n'}) != 1 {
				t.Fatalf("writer did not emit exactly one JSONL row: %q", data)
			}
			want := decode(t, fixture)
			want["check"], want["child"] = tt.check, tt.child
			if got := decode(t, data); !reflect.DeepEqual(got, want) {
				t.Fatalf("writer and shell fixture disagree:\ngot  %s\nwant %v", data, want)
			}
		})
	}
}
