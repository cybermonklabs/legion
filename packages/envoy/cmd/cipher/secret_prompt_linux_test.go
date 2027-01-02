//go:build linux && (amd64 || arm64)

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const (
	promptCheckTest    = "TestThePromptsProcessChecksReadThisProcessInAPIDNamespaceOfItsOwn"
	promptCheckRoleVar = "CIPHER_TEST_PROMPT_CHECK_ROLE"
	promptCheckDirVar  = "CIPHER_TEST_PROMPT_CHECK_DIR"
)

type promptCheck struct {
	PID         int
	Orphaned    bool
	OrphanedErr string
	LeaderGone  bool
	LeaderErr   string
}

func TestThePromptsProcessChecksReadThisProcessInAPIDNamespaceOfItsOwn(t *testing.T) {
	if role := os.Getenv(promptCheckRoleVar); role != "" {
		promptCheckRole(t, role, os.Getenv(promptCheckDirVar))
		return
	}
	t.Run("a group whose parent waits in the same session is not orphaned", func(t *testing.T) {
		dir := t.TempDir()
		runPromptCheckParent(t, "group-parent", dir, nil)
		got := waitPromptCheck(t, dir)
		if got.Orphaned || got.OrphanedErr != "" {
			t.Errorf("processGroupOrphaned() = %t, %q in a group of its own whose parent is in the same session; want false and no error", got.Orphaned, got.OrphanedErr)
		}
		if got.LeaderGone || got.LeaderErr != "" {
			t.Errorf("sessionLeaderGone() = %t, %q in this test's session, whose leader runs; want false and no error", got.LeaderGone, got.LeaderErr)
		}
	})
	t.Run("a session whose leader exited has lost its leader", func(t *testing.T) {
		dir := t.TempDir()
		runPromptCheckParent(t, "leader", dir, &syscall.SysProcAttr{Setsid: true})
		if err := os.WriteFile(filepath.Join(dir, "leader-gone"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		got := waitPromptCheck(t, dir)
		if !got.LeaderGone || got.LeaderErr != "" {
			t.Errorf("sessionLeaderGone() = %t, %q after its session's leader exited; want true and no error", got.LeaderGone, got.LeaderErr)
		}
	})
}

func runPromptCheckParent(t *testing.T, role, dir string, attr *syscall.SysProcAttr) {
	t.Helper()
	parent := promptCheckProcess(t, role, dir)
	parent.SysProcAttr = attr
	out, err := parent.CombinedOutput()
	if refused, readErr := os.ReadFile(filepath.Join(dir, "refused")); readErr == nil {
		t.Skipf("this system starts no process in a user and PID namespace of its own: %s", refused)
	}
	if err != nil {
		t.Fatalf("the check's parent (%s): %v: %s", role, err, out)
	}
}

func promptCheckRole(t *testing.T, role, dir string) {
	switch role {
	case "check":
		writePromptCheck(t, dir)
	case "check-after-leader":
		for deadline := time.Now().Add(20 * time.Second); !exists(filepath.Join(dir, "leader-gone")); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the test did not report its session leader's exit within 20 s")
			}
		}
		writePromptCheck(t, dir)
	case "group-parent", "leader":
		log, err := os.Create(filepath.Join(dir, "check.log"))
		if err != nil {
			t.Fatal(err)
		}
		defer log.Close()
		child := "check-after-leader"
		if role == "group-parent" {
			child = "check"
		}
		check := promptCheckProcess(t, child, dir)
		check.SysProcAttr = newPIDNamespace()
		check.SysProcAttr.Setpgid = role == "group-parent"
		check.Stdout, check.Stderr = log, log
		if err := check.Start(); err != nil {
			if err := os.WriteFile(filepath.Join(dir, "refused"), []byte(err.Error()), 0o600); err != nil {
				t.Fatal(err)
			}
			return
		}
		if role == "group-parent" {
			if err := check.Wait(); err != nil {
				out, _ := os.ReadFile(log.Name())
				t.Fatalf("the check in its own PID namespace: %v: %s", err, out)
			}
		}
	default:
		t.Fatalf("unknown role %q", role)
	}
}

func promptCheckProcess(t *testing.T, role, dir string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "tmp-"+role)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^"+promptCheckTest+"$", "-test.count=1")
	cmd.Env = append(os.Environ(), promptCheckRoleVar+"="+role, promptCheckDirVar+"="+dir, "TMPDIR="+tmp)
	return cmd
}

func newPIDNamespace() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
	}
}

func writePromptCheck(t *testing.T, dir string) {
	c := promptCheck{PID: os.Getpid()}
	var err error
	if c.Orphaned, err = processGroupOrphaned(); err != nil {
		c.OrphanedErr = err.Error()
	}
	if c.LeaderGone, err = sessionLeaderGone(); err != nil {
		c.LeaderErr = err.Error()
	}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(dir, "result.partial")
	if err := os.WriteFile(partial, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(partial, filepath.Join(dir, "result.json")); err != nil {
		t.Fatal(err)
	}
}

func waitPromptCheck(t *testing.T, dir string) promptCheck {
	t.Helper()
	result := filepath.Join(dir, "result.json")
	for deadline := time.Now().Add(30 * time.Second); !exists(result); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(dir, "check.log"))
			t.Fatalf("the check wrote no result within 30 s; its log: %q", log)
		}
	}
	data, err := os.ReadFile(result)
	if err != nil {
		t.Fatal(err)
	}
	var got promptCheck
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("result %q: %v", data, err)
	}
	if got.PID != 1 {
		t.Fatalf("the check ran as pid %d in its own view, not as the first process of a PID namespace of its own", got.PID)
	}
	return got
}
