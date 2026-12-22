package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const hookCredentialHelper = "LEGION_TEST_HOOK_CREDENTIAL_HELPER"
const hookCredentialControl = "LEGION_TEST_HOOK_CREDENTIAL_FILE_READABLE"

func TestHookCredential(t *testing.T) {
	if os.Getenv(hookCredentialHelper) != "1" {
		if out, err := exec.Command("sudo", "-n", "true").CombinedOutput(); err != nil {
			if os.Getenv("GITHUB_ACTIONS") == "true" {
				t.Fatalf("TestHookCredential needs sudo -n: %v: %s", err, out)
			}
			t.Skipf("TestHookCredential needs sudo -n: %v: %s", err, bytes.TrimSpace(out))
		}
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "sudo", "-n", "/usr/bin/env", "-i", "PATH=/usr/bin:/bin", hookCredentialHelper+"=1",
			hookCredentialControl+"="+os.Getenv(hookCredentialControl), toolwrapBinEnv+"="+toolwrapBin,
			"LEGION_TEST_PG_DSN="+os.Getenv("LEGION_TEST_PG_DSN"),
			self, "-test.run=^TestHookCredential$", "-test.v", "-test.count=1")
		if output, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(output, []byte("--- PASS: TestHookCredential")) {
			t.Fatalf("TestHookCredential as root: %v\n%s", err, output)
		} else {
			t.Logf("%s", output)
		}
		return
	}
	if os.Getuid() != 0 {
		t.Fatal("hook credential helper must run as root")
	}
	work, err := os.MkdirTemp("", "hook-credential-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(work) })
	if err := os.Chmod(work, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(work, "credential")
	const token = "test-hook-credential"
	mode := os.FileMode(0o600)
	if os.Getenv(hookCredentialControl) == "1" {
		mode = 0o644
	}
	if err := os.WriteFile(file, []byte(token), mode); err != nil {
		t.Fatal(err)
	}
	r := newRigIn(t, work, &toolwrap.Identity{UID: toolUID, GID: toolGID})
	spec := hooks.Spec{ID: "read-credential", Type: hooks.TypeCommand, Command: "cat", Args: []string{file}}
	out, err := r.e.RunHook(t.Context(), RunHook{Session: r.sid, Epoch: r.epoch, Workdir: r.work, Hook: spec})
	if err != nil || out.Exit != 0 || string(out.Stdout) != token {
		t.Fatalf("the executor hook could not read its credential: exit=%d stdout=%q stderr=%q err=%v", out.Exit, out.Stdout, out.Stderr, err)
	}
	cmd := r.command("tool-read", shellArgs{Command: `LC_ALL=C cat "$CREDENTIAL"`})
	cmd.Env["CREDENTIAL"] = file
	if err := r.e.Run(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	result := r.result("tool-read")
	printed := text(result)
	if strings.Contains(printed, token) {
		t.Fatal("the tool read the hook's credential")
	}
	if result.ExitCode == nil || *result.ExitCode != 1 || !strings.Contains(strings.ToLower(printed), "permission denied") {
		t.Fatalf("the tool did not report permission denied at exit 1: %+v, %q", result.ExitCode, printed)
	}
}

func TestHookEpochAndAuthentication(t *testing.T) {
	r := newRig(t)
	handler, err := Handler(r.e, "hook-epoch-token")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	client := NewClient(server.URL, "hook-epoch-token", server.Client())
	unauthorized := NewClient(server.URL, "incorrect", server.Client())
	ctx := t.Context()
	spec := hooks.Spec{ID: "mark", Type: hooks.TypeCommand, Command: "sh", Args: []string{"-c", "pwd; touch hook-ran"}}
	cmd := RunHook{Session: r.sid, Epoch: r.epoch, Workdir: r.work, Hook: spec}
	if _, err := unauthorized.RunHook(ctx, cmd); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a hook without its executor's bearer token returned %v, want unauthorized", err)
	}
	if _, err := r.e.Reconcile(ctx, Reconcile{Session: r.sid, Epoch: r.epoch + 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.RunHook(ctx, cmd); !errors.Is(err, ErrStale) {
		t.Fatalf("stale hook returned %v, want ErrStale", err)
	}
	bad := cmd
	bad.Epoch++
	bad.Workdir = t.TempDir()
	if _, err := client.RunHook(ctx, bad); !errors.Is(err, ErrWorkspace) {
		t.Fatalf("hook for another workspace returned %v, want ErrWorkspace", err)
	}
	if _, err := os.Stat(r.file("hook-ran")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused hook ran: %v", err)
	}
	cmd.Epoch++
	out, err := client.RunHook(ctx, cmd)
	if err != nil || out.Exit != 0 || strings.TrimSpace(string(out.Stdout)) != r.e.cfg.Workdir {
		t.Fatalf("current hook did not run from %s: %+v (%v)", r.e.cfg.Workdir, out, err)
	}
	if _, err := os.Stat(r.file("hook-ran")); err != nil {
		t.Fatalf("the authorized hook did not write its marker: %v", err)
	}
}

func TestHeldScriptsHookInput(t *testing.T) {
	const input = `{"tool_input":{"command":"a > b && c < d"}}`
	t.Run("literal_command", func(t *testing.T) {
		out, err := new(Executor).withHeldScripts(t.Context(), []byte(input))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(out, []byte(`"command":"a > b && c < d"`)) {
			t.Fatalf("hook input escaped the command: %s", out)
		}
	})
	t.Run("readable_shell_beside_nondumpable_process", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("covers inspection without root or CAP_SYS_PTRACE")
		}
		work := t.TempDir()
		const name = "victim<&>.sh"
		script := filepath.Join(work, name)
		if err := os.WriteFile(script, []byte("printf ready > shell-ready\nread -r _ < gate\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gate := filepath.Join(work, "gate")
		if err := syscall.Mkfifo(gate, 0o600); err != nil {
			t.Fatal(err)
		}
		ctx := testwait.Context(t)
		shell := exec.CommandContext(ctx, "bash", script)
		shell.Dir = work
		if err := shell.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = shell.Process.Kill(); _ = shell.Wait() })
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		ready := filepath.Join(work, "nondumpable-ready")
		other := exec.CommandContext(ctx, self)
		other.Env = append(os.Environ(), "LEGION_TEST_NONDUMPABLE_READY="+ready)
		stdin, err := other.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := other.Start(); err != nil {
			_ = stdin.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stdin.Close(); _ = other.Wait() })
		testwait.Eventually(t, "both probe subjects to start", func() bool {
			data, _ := os.ReadFile(filepath.Join(work, "shell-ready"))
			_, err := os.Stat(ready)
			return string(data) == "ready" && err == nil
		})
		if _, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(other.Process.Pid), "exe")); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("nondumpable control's executable was not permission-denied: %v", err)
		}

		e := &Executor{cfg: Config{User: &toolwrap.Identity{UID: uint32(os.Getuid()), GID: uint32(os.Getgid())}, Toolwrap: toolwrapBin}}
		out, err := e.withHeldScripts(ctx, []byte(input))
		if err != nil {
			t.Fatalf("inspect a readable shell beside a nondumpable process: %v", err)
		}
		if !bytes.Contains(out, []byte(name)) {
			t.Fatalf("hook input escaped or omitted the held script path: %s", out)
		}
		var decoded struct {
			Scripts []struct {
				PID int
				Dev string
				Ino string
			} `json:"legion_tool_scripts"`
		}
		if err := json.Unmarshal(out, &decoded); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(script)
		if err != nil {
			t.Fatal(err)
		}
		inode := st.Sys().(*syscall.Stat_t)
		for _, held := range decoded.Scripts {
			if held.PID == shell.Process.Pid && held.Dev == strconv.FormatUint(uint64(inode.Dev), 10) &&
				held.Ino == strconv.FormatUint(inode.Ino, 10) {
				return
			}
		}
		t.Fatalf("probe omitted the live shell %d and its script inode: %s", shell.Process.Pid, out)
	})
}
