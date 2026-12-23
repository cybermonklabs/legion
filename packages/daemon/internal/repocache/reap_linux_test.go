//go:build linux

package repocache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// reapExited reaps the orphans a process is handed as their subreaper.
// A separate helper becomes a subreaper so no other test's processes are in reach.
// A fixed one-second wait could make the reap pass before a delayed orphan exited.
// The helper holds the grandchild alive until the outer shell exits and adoption is complete.
// It then releases the orphan, observes zombie state Z and makes exactly one production reapExited pass.
// Holding the child until adoption keeps the outer shell from reaping it first.
func TestReapExitedReapsOrphans(t *testing.T) {
	if os.Getenv("REPOCACHE_REAP_HELPER") == "1" {
		const prSetChildSubreaper = 36
		if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0); errno != 0 {
			t.Fatalf("setup: prctl: %v", errno)
		}
		// Remaining fails by name when a finite deadline leaves at most the fixed 30-second margin.
		// Call it before Context for that failure, not to choose the context's duration.
		// With -timeout 0 there is no deadline, so Remaining does not fail.
		testwait.Remaining(t)
		ctx := testwait.Context(t)
		held, release, err := os.Pipe()
		if err != nil {
			t.Fatalf("setup: hold orphan: %v", err)
		}
		defer held.Close()
		defer release.Close()
		stop := context.AfterFunc(ctx, func() { _ = release.Close() })
		defer stop()

		// ExtraFiles[0] becomes fd 3 in the outer shell. Only the read end is inherited.
		// The write end stays private to this helper. EOF releases even a child that reaches read late.
		// The redirects keep the orphan off Output's pipes and override a background job's
		// default /dev/null stdin. Output returns after the outer shell exits, before release.
		command := exec.CommandContext(ctx, "/bin/sh", "-c", "/bin/sh -c 'read hold' <&3 >/dev/null 2>&1 & echo $!")
		command.ExtraFiles = []*os.File{held}
		printed, err := command.Output()
		_ = held.Close()
		if ctx.Err() != nil {
			t.Fatalf("unknown: helper context ended before release: %v", ctx.Err())
		}
		if err != nil {
			t.Fatalf("setup: spawn orphan: %v", err)
		}
		orphan, err := strconv.Atoi(strings.TrimSpace(string(printed)))
		if err != nil {
			t.Fatalf("setup: the shell printed %q, not the orphan's pid: %v", printed, err)
		}
		fmt.Printf("orphan=%d\n", orphan)
		state, err := orphanState(orphan)
		if err != nil {
			t.Fatalf("setup: orphan %d before release: %v", orphan, err)
		}
		if state == "Z" || state == "X" || state == "x" {
			t.Fatalf("setup: orphan %d is not live before release: state=%s", orphan, state)
		}
		fmt.Printf("orphan-held=%s\n", state)
		if err := release.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Fatalf("release orphan %d: %v", orphan, err)
		}

		// Observe the released orphan's zombie state before the single reap pass.
		poll := time.NewTicker(envoytestwait.Poll)
		defer poll.Stop()
		for {
			if ctx.Err() != nil {
				t.Fatalf("waiting for orphan %d to become a zombie: %v", orphan, ctx.Err())
			}
			state, err = orphanState(orphan)
			if err != nil {
				t.Fatalf("waiting for orphan %d to become a zombie: %v", orphan, err)
			}
			if state == "Z" {
				break
			}
			if state == "X" || state == "x" {
				t.Fatalf("orphan %d ended without a zombie observation: state=%s", orphan, state)
			}
			select {
			case <-ctx.Done():
				t.Fatalf("waiting for orphan %d to become a zombie: %v", orphan, ctx.Err())
			case <-poll.C:
			}
		}
		fmt.Println("orphan-ended=zombie")
		reaped, err := reapExited()
		fmt.Printf("reaped=%d err=%v\n", reaped, err)
		// Return runs the helper's defers and prevents entry into the parent re-execution path.
		return
	}
	// The child runs under testwait.Context, and its -test.timeout ends five seconds before that
	// context does, truncated to whole seconds and floored at one second (-test.timeout=0s would be
	// no bound): the child's own alarm prints its goroutines, and those five seconds leave the
	// parent time to report the result.
	run := testwait.Context(t)
	end, _ := run.Deadline()
	left := time.Until(end.Add(-5 * time.Second)).Truncate(time.Second)
	args := []string{"-test.run=^TestReapExitedReapsOrphans$", "-test.timeout=" + max(left, time.Second).String()}
	command := exec.CommandContext(run, os.Args[0], args...)
	command.Env = append(os.Environ(), "REPOCACHE_REAP_HELPER=1")
	out, err := command.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("the helper failed: %v", err)
	}
	if !strings.Contains(string(out), "reaped=1 err=<nil>") {
		t.Fatal("want one orphan reaped")
	}
}

// orphanState reads the state letter after the last ')' in /proc/<pid>/stat.
// Command names can contain ')'.
// Missing or unusable stat is an error, not an exit observation.
// Only the subreaper's single production reapExited pass may collect the adopted orphan.
func orphanState(pid int) (string, error) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", err
	}
	text := string(stat)
	end := strings.LastIndexByte(text, ')')
	if end < 0 {
		return "", errors.New("unusable orphan stat: no command terminator")
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) == 0 || len(fields[0]) != 1 || !strings.Contains("RSDTtZXxKWPI", fields[0]) {
		return "", errors.New("unusable orphan stat: missing or unknown state")
	}
	return fields[0], nil
}
