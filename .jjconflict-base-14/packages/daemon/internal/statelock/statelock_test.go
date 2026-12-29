package statelock

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestASecondAcquireIsHeldErrorNamingTheHolder(t *testing.T) {
	dir := t.TempDir()
	first := Holder{PID: os.Getpid(), ProcessStart: "start-1", Project: "FIRST"}
	lock, err := Acquire(dir, first)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	_, err = Acquire(dir, Holder{PID: 42, Project: "SECOND"})
	var held *HeldError
	if !errors.As(err, &held) {
		t.Fatalf("second acquire: got %v, want HeldError", err)
	}
	if held.Holder != first || held.Path != filepath.Join(dir, FileName) || !strings.Contains(err.Error(), "FIRST") {
		t.Fatalf("second acquire: got %#v, %v", held, err)
	}
}

func TestTheLockIsFreedWhenItsHolderDies(t *testing.T) {
	if dir := os.Getenv("LEGION_STATELOCK_TEST_CHILD"); dir != "" {
		lock, err := Acquire(dir, Holder{PID: os.Getpid(), Project: "CHILD"})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("locked")
		_, _ = io.Copy(io.Discard, os.Stdin)
		runtime.KeepAlive(lock)
		return
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestTheLockIsFreedWhenItsHolderDies$")
	cmd.Env = append(os.Environ(), "LEGION_STATELOCK_TEST_CHILD="+dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = stdin.Close(); _ = cmd.Wait() })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatalf("child readiness = %q, %v", line, err)
	}
	if lock, err := Acquire(dir, Holder{PID: os.Getpid(), Project: "NEXT"}); err == nil {
		_ = lock.Release()
		t.Fatal("acquired a lock while its holder was alive")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	lock, err := Acquire(dir, Holder{PID: os.Getpid(), Project: "NEXT"})
	if err != nil {
		t.Fatalf("acquire after child exit: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
}
