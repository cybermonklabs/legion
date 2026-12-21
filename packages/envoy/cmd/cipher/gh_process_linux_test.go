//go:build linux

// packages/envoy/cmd/cipher/gh_process_linux_test.go
//
// The parent-death signal gh gets on Linux, and the wait for output after the step has reaped gh.
package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestGhDiesWithAStepThatIsKilled: a step killed outright (SIGKILL, which it cannot catch and so
// cannot forward) leaves no gh behind: the kernel sends gh the parent-death signal, and gh, whose
// sleep would otherwise last 300 s, is gone within Eventually's minute. The control is in the same
// run: gh is alive while the step is, which is what makes its death afterwards mean something.
func TestGhDiesWithAStepThatIsKilled(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	c := startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "sleep"), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "run", "watch", "9")...)
	testwait.Until(t, "the fake gh to say it started (what it recorded so far)", func() (string, bool) {
		said := gh.file("signals")
		return said, strings.Contains(said, "started") || c.ended()
	})
	if c.ended() {
		t.Fatalf("the step ended before gh started: stderr %q", c.stderr.String())
	}
	runs := gh.runs(t)
	if len(runs) != 1 || runs[0].pid == 0 {
		t.Fatalf("gh ran %d times and recorded pid %v, want one run with its pid", len(runs), runs)
	}
	alive := func() bool { return processRuns(runs[0].pid) }
	if !alive() {
		t.Fatalf("gh (pid %d) is not alive while the step runs, so its death after the kill would say nothing", runs[0].pid)
	}
	if err := c.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	c.end(t)
	testwait.Eventually(t, "gh to be gone after the step was killed, well before its 300 s sleep ends", func() bool { return !alive() })
}

func TestGhFinishesWithALeftoverOutputWriter(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	for _, row := range []struct {
		name, mode string
		signal     bool
		limit      time.Duration
	}{
		{"idle", "leftover-sleep", false, 5 * time.Second},
		{"signal", "leftover-write", true, 2 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			gh := newFakeGh(t)
			stdout, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { stdout.Close() })
			stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { stderr.Close() })

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			args := ghStepArgs(gh, "/invented/gh-shim", nil, "api", "repos/acme/a")
			cmd := exec.CommandContext(ctx, "env", append([]string{"--default-signal=TERM", binary}, args...)...)
			cmd.Env = append(append(os.Environ(), hostIsolation(t)...), ghStepEnv(gh, row.mode, ghTokenVar+"="+callersOwnToken)...)
			cmd.Stdout, cmd.Stderr = stdout, stderr
			started := time.Now()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			go func() {
				_ = cmd.Wait()
				close(exited)
			}()
			t.Cleanup(func() {
				cancel()
				<-exited
			})

			var leftover int
			testwait.Until(t, "the fake gh to leave a child holding its output", func() (string, bool) {
				pid := gh.file("leftover")
				leftover, _ = strconv.Atoi(strings.TrimSpace(pid))
				return pid, leftover > 0
			})
			t.Cleanup(func() { _ = syscall.Kill(leftover, syscall.SIGKILL) })
			runs := gh.runs(t)
			if len(runs) != 1 || runs[0].pid <= 0 {
				t.Fatalf("gh recorded %d runs, want one with a PID", len(runs))
			}
			testwait.Until(t, "the step to reap gh", func() (error, bool) {
				err := syscall.Kill(runs[0].pid, 0)
				return err, errors.Is(err, syscall.ESRCH)
			})
			if !processRuns(leftover) {
				t.Fatal("the child had already exited, so it cannot hold the pipes open")
			}
			if row.signal {
				started = time.Now()
				if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-exited:
				if cmd.ProcessState.ExitCode() != 3 {
					t.Errorf("step exited %v, want gh's exit status 3", cmd.ProcessState)
				}
			case <-time.After(time.Until(started.Add(row.limit))):
				t.Fatalf("step did not exit within %s with a child holding its output", row.limit)
			}
			if got, err := os.ReadFile(stdout.Name()); err != nil || string(got) != "x\n" {
				t.Errorf("stdout = %q, %v; want x and no error", got, err)
			}
		})
	}
}

func TestGhOutputReadHonorsAnInterruptBetweenReads(t *testing.T) {
	t.Parallel()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if _, err := writer.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}

	output := ghOutputReader{pipe: reader}
	output.setDrainDeadline(false)
	var buf [1]byte
	if n, err := output.Read(buf[:]); n != 1 || err != nil || buf[0] != 'a' {
		t.Fatalf("first read = %d, %q, %v; want one byte a and no error", n, buf[0], err)
	}
	// Interrupt between reads, as when the copy is still writing the first byte to its caller.
	output.setDrainDeadline(true)
	if n, err := output.Read(buf[:]); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read after interrupt = %d, %v; want the expired deadline and no bytes", n, err)
	}
}

// processRuns reports whether pid names a process that has not ended: one that answers signal 0
// and is no zombie, which answers signal 0 until its new parent reaps it.
func processRuns(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// The state follows the command's closing parenthesis: "pid (comm) S ...".
	end := strings.LastIndexByte(string(stat), ')')
	return end < 0 || end+2 >= len(stat) || (stat[end+2] != 'Z' && stat[end+2] != 'X')
}
