package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// identityHelperEnv marks this test binary run as root by TestToolIdentity, for
// TestToolIdentityHelper alone; every other test of such a run returns at once.
const identityHelperEnv = "LEGION_EXECUTOR_TEST_IDENTITY"

// toolUID and toolGID are the tool user of TestToolIdentity: nobody's ids, which need no entry of
// the machine's own users.
const toolUID, toolGID = 65534, 65534

// identityScript prints the tool's user, the session's token from its environment, and the
// executor's credential, or why it cannot read it.
const identityScript = `id -u; printf '%s\n' "$LEGION_SESSION_TOKEN"; cat "$CREDENTIAL" 2>&1 || true`

// A tool process runs as the configured tool user: it sees the session's identity, its
// environment's token, and cannot read the executor's credential, a file only the executor's user
// may read. The control runs the same tool as the executor's own user, and the credential is
// readable: the check of the tool's read can see a credential that leaked. Switching users needs
// root, so the test runs its helper through `sudo -n`. A machine that refuses it skips the test,
// and CI, which allows it, fails it instead.
func TestToolIdentity(t *testing.T) {
	t.Parallel()
	if out, err := exec.Command("sudo", "-n", "true").CombinedOutput(); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("TestToolIdentity needs sudo -n: %v: %s", err, out)
		}
		t.Skipf("TestToolIdentity needs sudo -n, which this machine refuses: %v: %s", err, bytes.TrimSpace(out))
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), "sudo", "-n", "/usr/bin/env", "-i", "PATH=/usr/bin:/bin", identityHelperEnv+"=1",
		"LEGION_TEST_PG_DSN="+os.Getenv("LEGION_TEST_PG_DSN"), toolwrapBinEnv+"="+toolwrapBin,
		self, "-test.run=^TestToolIdentityHelper$", "-test.v", "-test.count=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("--- PASS: TestToolIdentityHelper")) {
		t.Fatalf("TestToolIdentityHelper as root: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}

// TestToolIdentityHelper is TestToolIdentity's run as root: the executor runs as root, whose
// credential is a 0600 file, and its tools as toolUID.
func TestToolIdentityHelper(t *testing.T) {
	// Not parallel: a helper that TestToolIdentity runs as root in a process of its own; here it
	// returns at once.
	if os.Getenv(identityHelperEnv) != "1" {
		return
	}
	if os.Getuid() != 0 {
		t.Fatalf("the helper runs as uid %d, want root", os.Getuid())
	}
	// Straight under the temporary root, which every user may cross: the directories t.TempDir
	// makes are 0700, and the tool user enters this one as its working directory.
	open, err := os.MkdirTemp("", "tool-identity-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(open) })
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	credential := filepath.Join(open, "credential")
	if err := os.WriteFile(credential, []byte("the-executor's-credential\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, uid string
		user      *toolwrap.Identity
		readable  bool
	}{
		{"the tool user", "65534", &toolwrap.Identity{UID: toolUID, GID: toolGID}, false},
		{"control: the executor's own user", "0", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRigIn(t, open, tc.user)
			run := r.command("identity", shellArgs{Command: identityScript})
			run.Env["LEGION_SESSION_TOKEN"] = "the-session's-identity"
			run.Env["CREDENTIAL"] = credential
			if err := r.e.Run(testwait.Context(t), run); err != nil {
				t.Fatal(err)
			}
			got := text(r.result("identity"))
			lines := strings.SplitN(got, "\n", 3)
			if len(lines) < 3 || lines[0] != tc.uid || lines[1] != "the-session's-identity" {
				t.Fatalf("the tool printed %q; want uid %s and the session's token", got, tc.uid)
			}
			if read := strings.Contains(lines[2], "the-executor's-credential"); read != tc.readable {
				t.Fatalf("the tool as uid %s read the credential: %v, want %v; it printed %q", tc.uid, read, tc.readable, lines[2])
			}
		})
	}
	t.Run("file tools use the tool identity", func(t *testing.T) {
		workspace := filepath.Join(open, "workspace")
		if err := os.Mkdir(workspace, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(workspace, toolUID, toolGID); err != nil {
			t.Fatal(err)
		}
		r := newRigIn(t, workspace, &toolwrap.Identity{UID: toolUID, GID: toolGID})
		run := func(name, call string, args map[string]string) {
			t.Helper()
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			r.log.plan(t, r.sid, call)
			if err := r.e.Run(testwait.Context(t), Run{Session: r.sid, Epoch: r.epoch, Workdir: workspace, Call: call, Name: name, Args: raw}); err != nil {
				t.Fatal(err)
			}
		}
		run("read", "read-credential", map[string]string{"path": credential})
		res := r.result("read-credential")
		if res.ExitCode == nil || *res.ExitCode != 1 || !strings.Contains(text(res), "permission denied") {
			t.Errorf("credential read = %+v, text %q; want a permission refusal at exit 1", res, text(res))
		}
		run("write", "write-owned-file", map[string]string{"path": "owned", "content": "x"})
		res = r.result("write-owned-file")
		if res.ExitCode == nil || *res.ExitCode != 0 {
			t.Fatalf("write = %+v, text %q; want exit 0", res, text(res))
		}
		info, err := os.Stat(r.file("owned"))
		if err != nil {
			t.Fatal(err)
		}
		if uid := info.Sys().(*syscall.Stat_t).Uid; uid != toolUID {
			t.Fatalf("file owner = %d; want %d", uid, toolUID)
		}
	})
	t.Run("a held child refuses capabilities", func(t *testing.T) {
		for _, tc := range []struct {
			mode string
			args []string
			json string
		}{
			{toolwrap.ModeExec, []string{"sh", "-c", "touch ran"}, ""},
			{toolwrap.ModeFile, []string{"write"}, `{"path":"ran","content":"x"}`},
		} {
			t.Run(tc.mode, func(t *testing.T) {
				gate, goLine, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer gate.Close()
				defer goLine.Close()
				cmd := exec.CommandContext(testwait.Context(t), toolwrapBin, append([]string{tc.mode, toolwrap.FlagUnprivileged}, tc.args...)...)
				cmd.Dir = t.TempDir()
				cmd.ExtraFiles = []*os.File{gate}
				cmd.Stdin = strings.NewReader(tc.json)
				var stderr bytes.Buffer
				cmd.Stderr = &stderr
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(goLine, "\n"); err != nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					t.Fatal(err)
				}
				_ = goLine.Close()
				if err := cmd.Wait(); cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 126 ||
					!strings.Contains(stderr.String(), "CapEff") || !strings.Contains(stderr.String(), "CapPrm") {
					t.Errorf("held child: %v, stderr %q; want exit 126 naming both capability sets", err, &stderr)
				}
				if _, err := os.Stat(filepath.Join(cmd.Dir, "ran")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("tool ran with capabilities: stat: %v", err)
				}
			})
		}
	})
}
