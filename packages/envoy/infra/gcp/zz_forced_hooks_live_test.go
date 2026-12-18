//go:build natslive

package gcp_test

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The forcing hooks of INFRA-8088's controls of #7844 (plan v107, ## Proof surfaces): this tree's
// side and measurement, and the hooks the forced tests call. Never part of the change.

const (
	forcedSide = "head"
	forcedM    = 2
)

var forcedState = struct {
	sync.Mutex
	first map[string]time.Time
	once  map[string]bool
}{first: map[string]time.Time{}, once: map[string]bool{}}

// forcedLine prints one forcing line that names the control, this tree's side and its measurement.
func forcedLine(control, format string, args ...any) {
	fmt.Fprintf(os.Stdout, "forcing: %s %s m=%d: "+format+"\n", append([]any{control, forcedSide, forcedM}, args...)...)
}

// forcedStart prints the control's line at the start of the forced test, before any assertion.
func forcedStart(t *testing.T, control string) {
	forcedLine(control, "start of %s", t.Name())
}

// forcedNotYet is true until d has passed since its first call for key.
func forcedNotYet(control, key string, d time.Duration) bool {
	forcedState.Lock()
	defer forcedState.Unlock()
	first, ok := forcedState.first[key]
	if !ok {
		first = time.Now()
		forcedState.first[key] = first
		forcedLine(control, "%q answers not yet for %s", key, d)
	}
	return time.Since(first) < d
}

// forcedHoldOnce sleeps d the first time it is called for key.
func forcedHoldOnce(control, key string, d time.Duration) {
	forcedState.Lock()
	done := forcedState.once[key]
	forcedState.once[key] = true
	forcedState.Unlock()
	if done {
		return
	}
	forcedLine(control, "%s held %s", key, d)
	time.Sleep(d)
	forcedLine(control, "%s released after %s", key, d)
}

// forcedStall sleeps d at each call.
func forcedStall(control, what string, d time.Duration) {
	forcedLine(control, "%s stalled %s", what, d)
	time.Sleep(d)
}

// forcedStop stops each process with SIGSTOP and continues it d later, on a goroutine of its own.
func forcedStop(control, what string, d time.Duration, pids ...int) {
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGSTOP)
	}
	forcedLine(control, "%s stopped (SIGSTOP) for %s: pids %v", what, d, pids)
	go func() {
		time.Sleep(d)
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGCONT)
		}
		forcedLine(control, "%s continued (SIGCONT) after %s", what, d)
	}()
}

// forcedAwaitStopped waits, until the test's deadline, for the kernel to report s's nats-server
// stopped (state T in /proc/<pid>/stat), so the check after it reads a server the stop has
// reached. Where /proc cannot be read, it waits instead until s's /jsz no longer answers.
func forcedAwaitStopped(t *testing.T, control string, s *hubServer) {
	t.Helper()
	pid := s.proc.Cmd.Process.Pid
	deadline, bounded := t.Deadline()
	for {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err == nil {
			text := string(raw)
			if fields := strings.Fields(text[strings.LastIndexByte(text, ')')+1:]); len(fields) > 0 && fields[0] == "T" {
				forcedLine(control, "the follower %s (pid %d) is stopped", s.name, pid)
				return
			}
		} else if _, _, jszErr := s.metaCluster(); jszErr != nil {
			forcedLine(control, "the follower %s (pid %d) is stopped: /proc unread (%v), its /jsz no longer answers (%v)", s.name, pid, err, jszErr)
			return
		}
		if bounded && time.Now().After(deadline) {
			t.Fatalf("forcing: %s: the follower %s (pid %d) was not stopped by the test's deadline", control, s.name, pid)
		}
		time.Sleep(time.Millisecond)
	}
}
