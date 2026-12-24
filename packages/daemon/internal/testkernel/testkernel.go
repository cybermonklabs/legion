package testkernel

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func require(t testing.TB, has bool, needs, found string) {
	t.Helper()
	verdict := "has it"
	if !has {
		verdict = "lacks it"
	}
	_, _ = fmt.Fprintf(os.Stderr, "kernel probe: %s needs %s; this kernel %s, so it %s\n", t.Name(), needs, found, verdict)
	if has {
		return
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf("this kernel lacks what the test needs, %s: it %s; CI's runners have it, so this runner is broken", needs, found)
	}
	t.Skipf("this kernel lacks what the test needs, %s: it %s", needs, found)
}

const maskProbe = `trap '' USR1; trap : USR2; cat "/proc/$$/status" || exit 3; exit 0`

var shows = map[string]struct {
	signal syscall.Signal
	name   string
}{
	"SigIgn": {syscall.SIGUSR1, "SIGUSR1"},
	"SigCgt": {syscall.SIGUSR2, "SIGUSR2"},
}

var probeStatus = sync.OnceValues(func() (string, error) {
	out, err := exec.Command("sh", "-c", maskProbe).Output()
	if err != nil {
		var exited *exec.ExitError
		if errors.As(err, &exited) {
			return "", fmt.Errorf("could not read the /proc/<pid>/status of a shell (%v: %s)", err, strings.TrimSpace(string(exited.Stderr)))
		}
		return "", fmt.Errorf("could not read the /proc/<pid>/status of a shell (%v)", err)
	}
	return string(out), nil
})

func RequireSignalMasks(t testing.TB, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if _, ok := shows[line]; !ok {
			t.Fatalf("testkernel: no probe reads the %s line of /proc/<pid>/status", line)
		}
	}
	needs := "/proc/<pid>/status to record what a process does with each signal (its " + strings.Join(lines, " and ") + " line"
	if len(lines) > 1 {
		needs += "s"
	}
	needs += ")"
	has, found := false, ""
	if status, err := probeStatus(); err != nil {
		found = err.Error()
	} else {
		has, found = judge(status, lines)
		found += " in the /proc/<pid>/status of a shell that ignores SIGUSR1 and catches SIGUSR2"
	}
	require(t, has, needs, found)
}

func RequireFlockList(t testing.TB) {
	t.Helper()
	has, found := true, "has a /proc/locks to read"
	if _, err := os.ReadFile("/proc/locks"); err != nil {
		has, found = false, fmt.Sprintf("could not read /proc/locks (%v)", err)
	}
	require(t, has, "the kernel's list of locks, /proc/locks, which shows a process that waits on a flock", found)
}

func judge(status string, lines []string) (bool, string) {
	has := true
	found := make([]string, 0, len(lines))
	for _, line := range lines {
		sig := shows[line]
		bit := uint64(1) << (uint(sig.signal) - 1)
		value, present := field(status, line)
		mask, err := strconv.ParseUint(value, 16, 64)
		switch {
		case !present:
			has = false
			found = append(found, "showed no "+line+" line")
		case err != nil:
			has = false
			found = append(found, fmt.Sprintf("showed %s %q, which is no mask", line, value))
		case mask&bit == 0:
			has = false
			found = append(found, fmt.Sprintf("showed %s %s without %s's bit %#x", line, value, sig.name, bit))
		default:
			found = append(found, fmt.Sprintf("showed %s %s with %s's bit %#x", line, value, sig.name, bit))
		}
	}
	return has, strings.Join(found, ", and ")
}

func field(status, name string) (string, bool) {
	for line := range strings.SplitSeq(status, "\n") {
		if value, ok := strings.CutPrefix(line, name+":"); ok {
			return strings.TrimSpace(value), true
		}
	}
	return "", false
}
