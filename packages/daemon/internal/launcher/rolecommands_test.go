package launcher

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func commandManager(t *testing.T) *manager {
	t.Helper()
	var out, errs bytes.Buffer
	return &manager{role: "a", log: &roleLog{stdout: &out, stderr: &errs}, requests: map[string]request{}}
}

func TestACommandOfTheRoleWritesWhereItsCallerSays(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	var said, complained bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := m.Run(ctx, roleCommand{
		Argv:   []string{"/bin/sh", "-c", "echo out; echo err 1>&2"},
		Env:    []string{"PATH=/usr/bin:/bin"},
		Stdout: &said, Stderr: &complained,
	})
	if err != nil {
		t.Fatalf("a command of the role: %v", err)
	}
	if strings.TrimSpace(said.String()) != "out" || strings.TrimSpace(complained.String()) != "err" {
		t.Fatalf("the command wrote stdout %q and stderr %q, want %q and %q", said.String(), complained.String(), "out", "err")
	}
}

func TestACommandOfTheRoleEndsWithItsContext(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	mark := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		ended <- m.Run(ctx, roleCommand{Argv: []string{"/bin/sh", "-c", "echo $$ > " + mark + "; sleep 120"}})
	}()
	pid := 0
	for range 600 {
		body, err := os.ReadFile(mark)
		if err == nil && len(bytes.TrimSpace(body)) > 0 {
			pid = readPID(t, body)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("the command never wrote its pid, so the test cannot tell whether it was ended")
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the command's process %d is not there before the context ends: %v", pid, err)
	}
	cancel()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled command returned %v, want %v", err, context.Canceled)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("a cancelled command did not return")
	}
	gone := false
	for range 600 {
		if err := syscall.Kill(pid, 0); err != nil {
			gone = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !gone {
		t.Fatalf("the command's process %d still ran after the context ended", pid)
	}
}

func TestAStopEndsEveryCommandTheLauncherRunsForTheRole(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	ended := make(chan error, 1)
	go func() {
		ended <- m.Run(context.Background(), roleCommand{Argv: []string{"/bin/sh", "-c", "sleep 120"}})
	}()
	for range 600 {
		m.mu.Lock()
		held := len(m.roleCommands)
		m.mu.Unlock()
		if held == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.endRoleCommands(0)
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the command of a stopped role returned %v, want %v", err, context.Canceled)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("a stop did not end the command the launcher ran for the role")
	}
}

func TestACommandBesideTheProgramNeedsAProgram(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	if err := m.Beside(context.Background(), roleCommand{Argv: []string{"/bin/true"}}); !errors.Is(err, errNoRoleProgram) {
		t.Fatalf("a command beside no program returned %v, want %v", err, errNoRoleProgram)
	}
}

func TestACommandOfTheRoleRunsInNamespacesOfItsOwn(t *testing.T) {
	t.Parallel()
	cfg := RoleInitConfig{Role: "a", Generation: 7, StatusFD: roleStatusFD, Argv: []string{"/bin/true"}, OwnHome: true}
	argv, err := RoleInitArgv(cfg)
	if err != nil {
		t.Fatalf("the argv of a command's role-init: %v", err)
	}
	if !slices.Contains(argv, "--"+OwnHomeFlag) {
		t.Fatalf("the argv of a command's role-init is %q, want it to carry --%s", argv, OwnHomeFlag)
	}
	cfg.OwnHome = false
	argv, err = RoleInitArgv(cfg)
	if err != nil {
		t.Fatalf("the argv of the program's role-init: %v", err)
	}
	if slices.Contains(argv, "--"+OwnHomeFlag) {
		t.Fatalf("the argv of the program's role-init is %q, want no --%s in it", argv, OwnHomeFlag)
	}
}

func readPID(t *testing.T, body []byte) int {
	t.Helper()
	pid := 0
	for _, digit := range bytes.TrimSpace(body) {
		if digit < '0' || digit > '9' {
			t.Fatalf("the command wrote %q, want a pid", body)
		}
		pid = pid*10 + int(digit-'0')
	}
	return pid
}
