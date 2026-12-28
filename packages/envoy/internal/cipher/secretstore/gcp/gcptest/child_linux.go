//go:build linux && (amd64 || arm64)

package gcptest

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

const gcloudChildFile = "AGENT_SECRETS_TEST_GCLOUD_CHILD"

type GcloudChild struct {
	PidFile string
	EnvFile string
}

func GcloudStubIn(t *testing.T, dir, last string) (string, GcloudChild) {
	t.Helper()
	return GcloudStubWatchingIn(t, dir, last, os.Getpid())
}

func GcloudStubWatchingIn(t *testing.T, dir, last string, watch int) (string, GcloudChild) {
	t.Helper()
	child := GcloudChild{PidFile: filepath.Join(dir, "child.pid")}
	t.Setenv(gcloudChildFile, child.PidFile)
	script := "#!/bin/sh\n" +
		`/bin/sh -c 'echo $$ >"$` + gcloudChildFile + `"; while kill -0 ` + strconv.Itoa(watch) + ` 2>/dev/null; do sleep 1; done' &` + "\n" +
		last + "\n"
	path := filepath.Join(dir, "gcloud")
	if err := testexec.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { child.CleanUp(t) })
	return path, child
}

func (c GcloudChild) CleanUp(t *testing.T) {
	t.Helper()
	pid := c.Pid()
	if pid == 0 && !testwait.HeldBeforeGiveUp(t, func() bool { pid = c.Pid(); return pid != 0 }) {
		t.Errorf("the stub gcloud's child never named itself in %s: where it started, it may still run", c.PidFile)
		return
	}
	c.Kill(t, pid)
}

func (c GcloudChild) Pid() int {
	data, err := os.ReadFile(c.PidFile)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func (c GcloudChild) Runs(pid int) (bool, error) {
	state, err := procState(pid)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return state != 'Z' && state != 'X', nil
}

func procState(pid int) (byte, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 || end+2 >= len(data) {
		return 0, fmt.Errorf("/proc/%d/stat has no state after the command name", pid)
	}
	return data[end+2], nil
}

func (c GcloudChild) ours(t *testing.T, pid int) (bool, error) {
	marker := c.PidFile
	if c.EnvFile != "" {
		marker = c.EnvFile
	}
	var answer bool
	var readErr error
	testwait.Holds(testwait.UntilGiveUp(t), testwait.Poll, func() bool {
		environ, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
		switch {
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH):
			answer, readErr = false, nil
		case err != nil:
			readErr = err
			return false
		default:
			answer, readErr = slices.Contains(strings.Split(string(environ), "\x00"), gcloudChildFile+"="+marker), nil
		}
		return true
	})
	return answer, readErr
}

func (c GcloudChild) Kill(t *testing.T, pid int) {
	t.Helper()
	process, err := os.FindProcess(pid)
	if err != nil {
		t.Errorf("the stub gcloud's child, pid %d, may still run: %v", pid, err)
		return
	}
	defer process.Release()
	running, err := c.Runs(pid)
	if err == nil && running {
		var mine bool
		if mine, err = c.ours(t, pid); err == nil && mine {
			if err := process.Signal(syscall.SIGKILL); err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Errorf("kill the stub gcloud's child, pid %d: %v", pid, err)
			}
		}
	}
	if err != nil {
		t.Errorf("the stub gcloud's child, pid %d, may still run: %v", pid, err)
	}
}

func (c GcloudChild) CallEnds(t *testing.T, what string, after time.Duration, release func(), call func() error) error {
	t.Helper()
	done, finished := make(chan error, 1), make(chan struct{})
	meter := testwait.StartStallMeter(t)
	go func() {
		defer close(finished)
		done <- call()
	}()
	t.Cleanup(func() {
		select {
		case <-finished:
			return
		default:
		}
		release()
		c.CleanUp(t)
		select {
		case <-finished:
		case <-time.After(testwait.CleanupShare()):
			t.Errorf("%s was still waiting on gcloud %s after its release, in its test's cleanup", what, testwait.CleanupShare())
		}
	})
	giveUp := time.NewTimer(testwait.UntilGiveUp(t))
	defer giveUp.Stop()
	poll := time.NewTicker(testwait.Poll)
	defer poll.Stop()
	for seen := false; !seen; {
		select {
		case err := <-done:
			t.Fatalf("%s ended (%v) before it was released, with the stub gcloud's child unseen", what, err)
		case <-giveUp.C:
			t.Fatalf("the stub gcloud's child was never seen running while %s ran, %s before the test binary's deadline; its pid file %s holds %d", what, testwait.Margin(), c.PidFile, c.Pid())
		case <-poll.C:
			if pid := c.Pid(); pid != 0 {
				running, err := c.Runs(pid)
				if err != nil {
					t.Fatalf("reading the stub gcloud's child, pid %d: %v", pid, err)
				}
				seen = running
			}
		}
	}
	start := time.Now()
	release()
	return testwait.EndsByItsDeadline(t, meter, what, start, after, done)
}

func (c GcloudChild) RequireGone(t *testing.T) {
	t.Helper()
	pid := c.Pid()
	var readErr error
	gone := testwait.HeldBeforeGiveUp(t, func() bool {
		running, err := c.Runs(pid)
		readErr = err
		return err != nil || !running
	})
	if readErr != nil {
		t.Fatalf("reading the stub gcloud's child, pid %d: %v", pid, readErr)
	}
	if !gone {
		t.Fatalf("the stub gcloud's child, pid %d, still runs after the call that started it ended, %s before the test binary's deadline", pid, testwait.Margin())
	}
}
