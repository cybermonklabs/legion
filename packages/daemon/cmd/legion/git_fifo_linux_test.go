package main

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// checkFIFOWriters runs when the test that called fifoWriter ends, over each writer its shells
// recorded in record. Each shell has killed and waited for its own writer by then, so a recorded
// writer that still runs outlived its git run: the test fails naming it, and the writer is killed
// (endFIFOWriter). Each recorded writer's own copy of its command line must then hold marker as
// one whole argument (requireFIFOWriterCommandLines), which shows that each pid a shell recorded
// and killed was the writer it started, a writer that ended long before this included.
func checkFIFOWriters(t *testing.T, record, marker string) {
	t.Helper()
	pids, err := fifoWriterPIDs(record)
	if err != nil {
		t.Error(err)
	}
	for _, pid := range pids {
		ended, err := endFIFOWriter(pid, marker, procCmdline)
		if ended {
			t.Errorf("FIFO writer %d outlived its git run; the test killed it", pid)
		}
		if err != nil {
			t.Error(err)
		}
	}
	requireFIFOWriterCommandLines(t, marker, pids)
}

// fifoWriterPIDs is each pid record holds, one a line, and none where there is no record, as for
// a command that never ran. Each line that is no pid is an error.
func fifoWriterPIDs(record string) ([]int, error) {
	data, err := os.ReadFile(record)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the FIFO writers' record: %w", err)
	}
	var pids []int
	var bad []error
	for _, word := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(word)
		if err != nil || pid <= 0 {
			bad = append(bad, fmt.Errorf("the FIFO writers' record %s holds %q, which is no pid", record, word))
			continue
		}
		pids = append(pids, pid)
	}
	return pids, errors.Join(bad...)
}

// endFIFOWriter sends SIGKILL to the process pid names once it holds that process by a pidfd and
// a reading of its command line made after the open (read, /proc/<pid>/cmdline) holds marker as
// one whole argument, and answers whether it found such a writer. It orders the open, the reading
// and the signal as internal/launcher's signalThroughPidfd does: the pidfd names the process that
// had the pid at the open and no other, so what the reading finds is that process, or one that
// took the pid after it exited, which a signal through the pidfd cannot reach. A process gone
// before the open or the reading, one whose command line is empty, as a zombie's is, and one
// whose command line holds no such argument are no writer of marker's and get no signal; nor does
// one it cannot hold or read, which it answers as an error, as it does a refused signal. Every
// pidfd it opens is closed. It holds the process by a pidfd of its own because os.FindProcess
// names a process by its number alone where it gets no pidfd.
func endFIFOWriter(pid int, marker string, read func(pid int) ([]byte, error)) (bool, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("hold FIFO writer %d by a pidfd: %w", pid, err)
	}
	defer func() { _ = unix.Close(fd) }()
	cmdline, err := read(pid)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, unix.ESRCH):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read the command line of FIFO writer %d: %w", pid, err)
	case !slices.Contains(strings.Split(string(cmdline), "\x00"), marker):
		return false, nil
	}
	if err := unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
		return true, fmt.Errorf("kill FIFO writer %d: %w", pid, err)
	}
	return true, nil
}

// procCmdline is the command line of the process pid names, each argument ended by a NUL, as
// /proc/<pid>/cmdline shows it.
func procCmdline(pid int) ([]byte, error) {
	return os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
}

// requireFIFOWriterCommandLines fails t unless each writer of pids left a copy of its command
// line that holds marker as one whole argument, and every copy beside marker's record is of a
// writer of pids. Each writer copied its own /proc/<pid>/cmdline as its first act, before its
// shell let the command go on (fifoWriterScript), so a writer that ended long before t did left
// one too, and a pid its shell recorded that is not the writer's own has none. t logs each copy.
func requireFIFOWriterCommandLines(t *testing.T, marker string, pids []int) {
	t.Helper()
	dir, prefix := filepath.Dir(marker), filepath.Base(marker)+"."
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Errorf("list the FIFO writers' copies of their command lines: %v", err)
		return
	}
	copies := map[int][]string{}
	for _, entry := range entries {
		rest, ok := strings.CutPrefix(entry.Name(), prefix)
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(rest)
		if err != nil {
			t.Errorf("a FIFO writer's copy of its command line, %s, names no pid", entry.Name())
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Errorf("read FIFO writer %d's copy of its command line: %v", pid, err)
			continue
		}
		copies[pid] = strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	}
	recorded := map[int]bool{}
	for _, pid := range pids {
		recorded[pid] = true
		argv, ok := copies[pid]
		switch {
		case !ok:
			t.Errorf("FIFO writer %d left no copy of its command line: the pid its shell recorded is not the writer's own", pid)
		case !slices.Contains(argv, marker):
			t.Errorf("FIFO writer %d's command line %q holds no argument %q", pid, argv, marker)
		default:
			t.Logf("FIFO writer %d: /proc/%d/cmdline was %q", pid, pid, argv)
		}
	}
	for _, pid := range slices.Sorted(maps.Keys(copies)) {
		if !recorded[pid] {
			t.Errorf("a FIFO writer, pid %d, ran as %q, and its shell recorded no such pid", pid, copies[pid])
		}
	}
}
