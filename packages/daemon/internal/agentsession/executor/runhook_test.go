package executor

import (
	"bytes"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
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
