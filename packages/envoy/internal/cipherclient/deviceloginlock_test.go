package cipherclient

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDeviceLoginLockChild(t *testing.T) {
	path := os.Getenv("TEST_DEVICE_LOGIN_LOCK_PATH")
	if path == "" {
		t.Fatal("TEST_DEVICE_LOGIN_LOCK_PATH is unset: this child runs only in the copy its parent test starts")
	}
	stale, err := time.ParseDuration(os.Getenv("TEST_DEVICE_LOGIN_LOCK_STALE"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := withDeviceLoginLock(ctx, path, stale, func(held func() (bool, error)) error {
		fmt.Println("locked")
		if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
			return err
		}
		mine, err := held()
		if err == nil {
			fmt.Printf("held=%t\n", mine)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

type deviceLoginLockChild struct {
	cmd    *exec.Cmd
	input  io.WriteCloser
	output *bufio.Scanner
}

func startDeviceLoginLockChild(t *testing.T, path string, stale time.Duration) *deviceLoginLockChild {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDeviceLoginLockChild$")
	cmd.Env = append(os.Environ(), "TEST_DEVICE_LOGIN_LOCK_PATH="+path, "TEST_DEVICE_LOGIN_LOCK_STALE="+stale.String())
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewScanner(output)
	t.Cleanup(func() {
		input.Close()
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	})
	if !reader.Scan() || reader.Text() != "locked" {
		t.Fatalf("child did not acquire the login lock: %s", reader.Text())
	}
	return &deviceLoginLockChild{cmd: cmd, input: input, output: reader}
}

func (c *deviceLoginLockChild) release(t *testing.T, wantHeld bool) {
	t.Helper()
	if _, err := io.WriteString(c.input, "release\n"); err != nil {
		t.Fatal(err)
	}
	if !c.output.Scan() || c.output.Text() != "held="+strconv.FormatBool(wantHeld) {
		t.Fatalf("child's lock check = %q, want held=%t", c.output.Text(), wantHeld)
	}
	if err := c.cmd.Wait(); err != nil {
		t.Fatalf("child failed to release: %v", err)
	}
}

func TestDeviceLoginLockExcludesAnotherProcessAndBeats(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "device-login.json")
	const stale = 900 * time.Millisecond
	child := startDeviceLoginLockChild(t, path, stale)
	data, err := os.ReadFile(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	pattern := `^` + strconv.Itoa(child.cmd.Process.Pid) + ` [0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\n$`
	if !regexp.MustCompile(pattern).Match(data) {
		t.Fatal("the lock does not hold its owner's PID and UUID")
	}
	first, err := os.Stat(path + ".lock")
	if err != nil || first.Mode().Perm() != 0o600 {
		t.Fatalf("lock is not 0600: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), stale+300*time.Millisecond)
	defer cancel()
	err = withDeviceLoginLock(ctx, path, stale, func(func() (bool, error)) error {
		t.Error("second process acquired a lock with a live heartbeat")
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting for held lock = %v, want deadline exceeded", err)
	}
	next, err := os.Stat(path + ".lock")
	if err != nil || !next.ModTime().After(first.ModTime()) || !os.SameFile(first, next) {
		t.Fatalf("child did not update the original lock heartbeat: %v", err)
	}
	child.release(t, true)
	if _, err := os.Stat(path + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("child's lock was left after release: %v", err)
	}
}

func TestDeviceLoginLockTakesOverAndFormerOwnerCannotReleaseIt(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "device-login.json")
	child := startDeviceLoginLockChild(t, path, 15*time.Second)
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(path+".lock", old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".lock.steal", []byte("1 abandoned\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path+".lock.steal", old, old); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := withDeviceLoginLock(ctx, path, 15*time.Second, func(held func() (bool, error)) error {
		child.release(t, false)
		if yes, err := held(); err != nil || !yes {
			t.Fatalf("former owner removed its successor's lock: %v", err)
		}
		if _, err := os.Stat(path + ".lock.steal"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("take-over lock remains after acquisition: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("take over the stale lock: %v", err)
	}
}

func TestDeviceLoginSaveChecksTheLockBeforeRename(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "device-login.json")
	old := deviceLoginFileCases(t)[0].Text
	writeDeviceLoginTestFile(t, path, old)
	other := deviceLoginRecordFromCorpus(t, deviceLoginFileCases(t)[1].Saved)
	err := saveDeviceLogin(path, other, func() (bool, error) {
		matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".device-login-*.json.tmp"))
		if err != nil || len(matches) != 1 {
			t.Errorf("held check ran without exactly one temporary file: %v", err)
		}
		return false, nil
	})
	if !errors.Is(err, errDeviceLoginLockLost) || strings.ContainsAny(err.Error(), "\r\n") || !strings.Contains(err.Error(), DeviceLoginFileVar) {
		t.Errorf("save with a lost lock = %v; want a one-line refusal that is errDeviceLoginLockLost and names %s", err, DeviceLoginFileVar)
	}
	if text, err := os.ReadFile(path); err != nil || string(text) != old {
		t.Errorf("save replaced the existing login without holding its lock: %v", err)
	}
	if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 1 || files[0].Name() != filepath.Base(path) {
		t.Errorf("the directory holds %d entries after a lost lock, want the login file alone: %v", len(files), err)
	}
}

func TestDeviceLoginLockTimesAgreeWithTheTypeScriptClient(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile("../../../cipher-client/src/device-login-lock.ts")
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]time.Duration{}
	for _, m := range regexp.MustCompile(`(?m)^(?:export )?const ([A-Z_]+) = ([0-9_]+);$`).FindAllStringSubmatch(string(source), -1) {
		ms, err := strconv.Atoi(strings.ReplaceAll(m[2], "_", ""))
		if err != nil {
			t.Fatalf("device-login-lock.ts declares %s = %s: %v", m[1], m[2], err)
		}
		declared[m[1]] = time.Duration(ms) * time.Millisecond
	}
	for name, want := range map[string]time.Duration{
		"DEVICE_LOGIN_STALE_LOCK_MS": deviceLoginLockStale,
		"LOCK_HEARTBEAT_MS":          deviceLoginLockHeartbeat(deviceLoginLockStale),
		"STEAL_STALE_MS":             deviceLoginStealStale,
	} {
		if got, ok := declared[name]; !ok || got != want {
			t.Errorf("device-login-lock.ts declares %s as %v (declared: %t); the Go client uses %v", name, got, ok, want)
		}
	}
}
