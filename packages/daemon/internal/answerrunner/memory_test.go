package answerrunner

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func TestTheWorkingSetSubtractsInactiveFileFromTheRunnersOwnCgroup(t *testing.T) {
	t.Parallel()
	w, _, _ := fakeMemoryWatch(t, "1000", "945", "210")
	path, err := ownCgroup(w.proc, w.cgroupRoot)
	if err != nil {
		t.Fatal(err)
	}
	if use, limit, err := readWorkingSet(path); err != nil || use != 735 || limit != 1000 {
		t.Fatalf("working set = %d of %d, %v; want 735 of 1000", use, limit, err)
	}
}

func TestTheMemoryWatchChoosesTheLargestRunningAnswerGroupByTotalRSS(t *testing.T) {
	t.Parallel()
	w, _, _ := fakeMemoryWatch(t, "1000", "900", "0")
	for _, id := range []int{21, 32, 43, 54} {
		w.track(&os.Process{Pid: id})
	}
	writeProcess(t, w.proc, 21, 21, 70, "R")
	writeProcess(t, w.proc, 32, 32, 40, "S")
	writeProcess(t, w.proc, 33, 32, 40, "S")
	writeProcess(t, w.proc, 43, 43, 500, "Z")
	writeProcess(t, w.proc, 60, 60, 900, "R")
	got, rss, err := largestGroup(w.proc, w.groups)
	if err != nil || got != 32 || rss != 80*1024 {
		t.Fatalf("largest group = %d at %d bytes, %v; want 32 at 81920 bytes", got, rss, err)
	}
}

func TestTheMemoryWatchWaitsTwoSecondsBeforeStoppingAnotherGroup(t *testing.T) {
	t.Parallel()
	w, group, logs := fakeMemoryWatch(t, "1000", "900", "1")
	for _, id := range []int{21, 32} {
		w.track(&os.Process{Pid: id})
		writeProcess(t, w.proc, id, id, id, "R")
	}
	type stop struct {
		pid int
		sig syscall.Signal
	}
	var stops []stop
	w.kill = func(pid int, sig syscall.Signal) error {
		stops = append(stops, stop{pid, sig})
		return nil
	}
	now := time.Unix(100, 0)
	w.now = func() time.Time { return now }
	check := func(label string, want ...stop) {
		t.Helper()
		if err := w.check(group); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(stops, want) {
			t.Fatalf("%s: stops = %v; want %v", label, stops, want)
		}
	}
	check("below 90%")
	writeMemoryFixture(t, filepath.Join(group, "memory.current"), "901\n")
	first := stop{-32, syscall.SIGKILL}
	check("at 90%", first)
	now = now.Add(1999 * time.Millisecond)
	check("inside the two-second pause", first)
	now = now.Add(time.Millisecond)
	check("at the end of the two-second pause", first, stop{-21, syscall.SIGKILL})
	want := "memory watch: stopped group=32 rss_bytes=32768 use_bytes=900 limit_bytes=1000\n" +
		"memory watch: stopped group=21 rss_bytes=21504 use_bytes=900 limit_bytes=1000\n"
	if got := logs.String(); got != want {
		t.Fatalf("stop logs = %q; want %q", got, want)
	}
}

func TestAnUnlimitedMemoryMaxTurnsTheWatchOffAndLogsOnce(t *testing.T) {
	t.Parallel()
	w, _, logs := fakeMemoryWatch(t, "max", "900", "0")
	runMemoryTicks(t, w)
	const want = "memory watch: off reason=memory.max is max\n"
	if got := logs.String(); got != want {
		t.Fatalf("watch log = %q; want %q", got, want)
	}
}

func TestMemoryWatchFalseTurnsTheWatchOffAndLogsOnce(t *testing.T) {
	t.Parallel()
	w, _, logs := fakeMemoryWatch(t, "max", "900", "0")
	WithMemoryWatch(false)(w)
	w.ticks = func(time.Duration) (<-chan time.Time, func()) {
		t.Fatal("the disabled watch started a ticker")
		return nil, nil
	}
	w.run(t.Context())
	const want = "memory watch: off reason=--memory-watch=false\n"
	if got := logs.String(); got != want {
		t.Fatalf("watch log = %q; want %q", got, want)
	}
}

func TestAReadFailureTurnsTheMemoryWatchOffAndLogsItsCauseOnce(t *testing.T) {
	t.Parallel()
	t.Run("no unified cgroup", func(t *testing.T) {
		t.Parallel()
		w, _, logs := fakeMemoryWatch(t, "1000", "900", "0")
		writeMemoryFixture(t, filepath.Join(w.proc, "self", "cgroup"), "6:memory:/legacy\n")
		runMemoryTicks(t, w)
		requireWatchOffCause(t, logs, "no unified cgroup")
	})
	t.Run("missing counter", func(t *testing.T) {
		t.Parallel()
		w, group, logs := fakeMemoryWatch(t, "1000", "900", "0")
		if err := os.Remove(filepath.Join(group, "memory.current")); err != nil {
			t.Fatal(err)
		}
		runMemoryTicks(t, w)
		requireWatchOffCause(t, logs, "memory.current: no such file or directory")
	})
}

// requireWatchOffCause checks that one line both turns off the watch and explains the failure.
func requireWatchOffCause(t *testing.T, logs *testlog.Buffer, cause string) {
	t.Helper()
	got := logs.String()
	if strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, "memory watch: off reason=") || !strings.Contains(got, cause) {
		t.Fatalf("watch log = %q; want one off line naming %q", got, cause)
	}
}

// runMemoryTicks makes several samples available without a wall clock, then closes the ticker.
func runMemoryTicks(t *testing.T, w *memoryWatch) {
	t.Helper()
	w.ticks = func(interval time.Duration) (<-chan time.Time, func()) {
		if interval != 500*time.Millisecond {
			t.Fatalf("ticker interval = %v; want 500 ms", interval)
		}
		ticks := make(chan time.Time, 3)
		for range cap(ticks) {
			ticks <- time.Time{}
		}
		close(ticks)
		return ticks, func() {}
	}
	w.run(t.Context())
}

// fakeMemoryWatch places memory counters in a nested cgroup, not at the mount root.
func fakeMemoryWatch(t *testing.T, limit, use, inactive string) (*memoryWatch, string, *testlog.Buffer) {
	t.Helper()
	dir := t.TempDir()
	logs := new(testlog.Buffer)
	w := newMemoryWatch(func(format string, args ...any) { fmt.Fprintf(logs, format+"\n", args...) })
	w.proc = filepath.Join(dir, "proc")
	w.cgroupRoot = filepath.Join(dir, "cgroup")
	w.kill = func(pid int, sig syscall.Signal) error {
		return fmt.Errorf("unexpected stop of %d with %v", pid, sig)
	}
	group := filepath.Join(w.cgroupRoot, "kubepods", "runner")
	writeMemoryFixture(t, filepath.Join(w.proc, "self", "cgroup"), "6:memory:/legacy\n0::/kubepods/runner\n")
	writeMemoryFixture(t, filepath.Join(group, "memory.max"), limit+"\n")
	writeMemoryFixture(t, filepath.Join(group, "memory.current"), use+"\n")
	writeMemoryFixture(t, filepath.Join(group, "memory.stat"), "anon 33\nfile 53\ninactive_file "+inactive+"\nactive_file 40\n")
	return w, group, logs
}

// writeProcess makes the proc files that describe one process, including ')' in its comm field.
func writeProcess(t *testing.T, proc string, pid, group, rss int, state string) {
	t.Helper()
	dir := filepath.Join(proc, fmt.Sprint(pid))
	writeMemoryFixture(t, filepath.Join(dir, "stat"), fmt.Sprintf("%d (answer ) child) %s 1 %d 1 0 0 0\n", pid, state, group))
	writeMemoryFixture(t, filepath.Join(dir, "status"), fmt.Sprintf("Name:\tanswer\nVmRSS:\t%d kB\nVmData:\t900000 kB\n", rss))
}

// writeMemoryFixture writes a proc or cgroup sample. These files are not executable fixtures.
func writeMemoryFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
