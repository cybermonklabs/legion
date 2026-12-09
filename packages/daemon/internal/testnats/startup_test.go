package testnats

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Startup owns its Docker commands only until they return. Each stand-in records its pid and
// becomes a sleep of about a day, so the row observes a running command before it cancels startup;
// no sleep ending on its own is proof of cancellation. Receiving the startup result follows the
// command's Wait, so the row also waits for the exact process it started to be reaped.
func TestContainerStartupFollowsItsCaller(t *testing.T) {
	// Not parallel: the executable stand-in replaces docker on this process's PATH.
	if _, err := os.ReadFile("/proc/self/cmdline"); err != nil {
		t.Fatalf("/proc does not answer (%v): this row reads whether its Docker stand-in is still running", err)
	}
	writeDocker := func(t *testing.T, script string) {
		t.Helper()
		dir := t.TempDir()
		if err := execfile.Write(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	// holds ends a stand-in's script: it writes its pid to pidFile whole, by a rename, and becomes
	// `sleep <seconds>` under that pid. Each path is one literal shell word.
	holds := func(pidFile, seconds string) string {
		return "echo $$ >" + shellprefix.Literal(pidFile+".new") + "\nmv " + shellprefix.Literal(pidFile+".new") + " " + shellprefix.Literal(pidFile) + "\nexec sleep " + seconds + "\n"
	}
	// sleeping says whether pid is still a stand-in's `sleep <seconds>`, read from /proc, so a pid
	// the kernel has since given to another process does not count.
	sleeping := func(pid int, seconds string) bool {
		raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
		return err == nil && strings.ReplaceAll(strings.TrimRight(string(raw), "\x00"), "\x00", " ") == "sleep "+seconds
	}
	// recorded is the pid a stand-in wrote to pidFile, and whether that pid is still its sleep. A
	// file not written yet is no stand-in.
	recorded := func(pidFile, seconds string) (int, bool) {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return 0, false
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		return pid, err == nil && sleeping(pid, seconds)
	}
	startControlled := func(ctx context.Context, o startOptions) (*Container, error) {
		return startAt(ctx, Image, o, "legion.testnats.startup=controlled", "127.0.0.1", clientPort, monitorPort)
	}
	type result struct {
		container *Container
		err       error
	}
	startContainer := func(t *testing.T, o startOptions, pidFile, seconds string) (<-chan result, context.CancelFunc) {
		t.Helper()
		ctx, cancel := context.WithCancel(testwait.Context(t))
		answered, ended := make(chan result, 1), make(chan struct{})
		// Register the wait first: the exact-pid cleanup below must kill a stand-in even if
		// cancellation is broken, before this cleanup waits for the startup's own Cmd.Wait.
		t.Cleanup(func() {
			cancel()
			<-ended
		})
		t.Cleanup(func() {
			if pid, running := recorded(pidFile, seconds); running {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		})
		go func() {
			defer close(ended)
			container, err := startControlled(ctx, o)
			answered <- result{container: container, err: err}
		}()
		return answered, cancel
	}
	t.Run("a blocked create stops with its caller", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "create.pid")
		const seconds = "86397"
		writeDocker(t, "[ \"$1\" = create ] || exit 1\n"+holds(pidFile, seconds))
		answered, cancel := startContainer(t, startOptions{}, pidFile, seconds)
		pid := testwait.Until(t, "Docker create to be running before its caller ends", func() (int, bool) {
			return recorded(pidFile, seconds)
		})
		cancel()
		got := testwait.Receive(t, "startup to return after its caller cancels a blocked Docker create", answered)
		if got.err == nil || got.container != nil {
			t.Fatalf("startup after canceling Docker create = (%v, %v), want no container and an error", got.container, got.err)
		}
		if sleeping(pid, seconds) {
			t.Errorf("Docker create (pid %d) is still running after startup returned", pid)
		}
	})
	t.Run("an ended caller starts no Docker process", func(t *testing.T) {
		ran := filepath.Join(t.TempDir(), "docker-ran")
		writeDocker(t, ": >"+shellprefix.Literal(ran)+"\nexit 1\n")
		ctx, cancel := context.WithCancel(testwait.Context(t))
		cancel()
		container, err := startControlled(ctx, startOptions{})
		if container != nil || !errors.Is(err, context.Canceled) {
			t.Errorf("startup under an ended caller = (%v, %v), want no container and context.Canceled", container, err)
		}
		if _, err := os.Stat(ran); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Docker ran (%v) even though its caller had already ended", err)
		}
	})
	t.Run("canceling log readiness still removes the created container", func(t *testing.T) {
		dir := t.TempDir()
		pidFile, resource := filepath.Join(dir, "logs.pid"), filepath.Join(dir, "container-resource")
		const id, seconds = "caller-owned-container", "86396"
		writeDocker(t, "case \"$1\" in\n"+
			"create) : >"+shellprefix.Literal(resource)+" || exit 1\nprintf '%s\\n' "+shellprefix.Literal(id)+" ;;\n"+
			"start) [ \"$#\" -eq 2 ] && [ \"$2\" = "+shellprefix.Literal(id)+" ] ;;\n"+
			"logs)\n[ \"$#\" -eq 3 ] && [ \"$2\" = --follow ] && [ \"$3\" = "+shellprefix.Literal(id)+" ] || exit 1\n"+
			holds(pidFile, seconds)+
			";;\nrm)\ncase \"$#:$2:$3:$4\" in\n"+
			"4:--force:--volumes:"+shellprefix.Literal(id)+"|4:--volumes:--force:"+shellprefix.Literal(id)+") rm -- "+shellprefix.Literal(resource)+" ;;\n"+
			"*) exit 1 ;;\nesac ;;\n"+
			"*) exit 1 ;;\nesac\n")
		// The log-readiness timer must not end the wait in place of caller cancellation.
		answered, cancel := startContainer(t, startOptions{ready: readyLine, within: 24 * time.Hour}, pidFile, seconds)
		pid := testwait.Until(t, "Docker logs to follow the identified container before its caller ends", func() (int, bool) {
			return recorded(pidFile, seconds)
		})
		if _, err := os.Stat(resource); err != nil {
			t.Fatalf("the identified container has no owned resource before cancellation: %v", err)
		}
		cancel()
		got := testwait.Receive(t, "startup and independent removal to finish after log readiness loses its caller", answered)
		if got.container == nil || got.container.id != id {
			t.Fatalf("startup returned container %v, want the identified container %s", got.container, id)
		}
		if !errors.Is(got.err, context.Canceled) {
			t.Errorf("startup after canceling log readiness = %v, want caller cancellation rather than a log-readiness timeout", got.err)
		}
		if sleeping(pid, seconds) {
			t.Errorf("Docker logs (pid %d) is still running after startup returned", pid)
		}
		if _, err := os.Stat(resource); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the identified container's owned resource remains after caller cancellation: %v", err)
		}
	})
}
