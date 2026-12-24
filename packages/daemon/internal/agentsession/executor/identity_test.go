package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// identityScript prints the tool's user, the session's token from its environment, and the
// executor's credential, or why it cannot read it.
const identityScript = `id -u; printf '%s\n' "$LEGION_SESSION_TOKEN"; cat "$CREDENTIAL" 2>&1 || true`

// A tool process runs as the configured tool user: it sees the session's
// identity and token, but cannot read the executor's credential file. The
// control runs the same tool as the executor's own user and must read that
// file, so a failed read alone cannot make the test pass. The executor runs
// as root in the test's container, which creates the tool user.
func TestToolIdentity(t *testing.T) {
	name := os.Getenv("LEGION_TEST_TOOL_USER")
	if name == "" {
		t.Skip("run via the executor_test container launcher")
	}
	if os.Geteuid() != 0 {
		t.Fatalf("the credential scenario runs as UID %d, want root", os.Geteuid())
	}
	account, err := user.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	uid, uidErr := strconv.ParseUint(account.Uid, 10, 32)
	gid, gidErr := strconv.ParseUint(account.Gid, 10, 32)
	if uidErr != nil || gidErr != nil || uid == 0 || gid == 0 {
		t.Fatalf("the tool user requires a non-root UID and GID, got %q and %q", account.Uid, account.Gid)
	}
	toolUID, toolGID := uint32(uid), uint32(gid)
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
		{"the tool user", account.Uid, &toolwrap.Identity{UID: toolUID, GID: toolGID}, false},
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
		if err := os.Chown(workspace, int(toolUID), int(toolGID)); err != nil {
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
			if err := r.e.Run(testwait.Context(t), Run{Session: r.sid, Epoch: r.epoch, Call: call, Name: name, Dir: r.work, Args: raw}); err != nil {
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
			{toolwrap.ModeFile, []string{"write", "b35d365e-8dd1-4a0a-9632-7dada9b68b9c"}, `{"path":"ran","content":"x"}`},
		} {
			t.Run(tc.mode, func(t *testing.T) {
				gate, goLine, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer gate.Close()
				defer goLine.Close()
				ready, report, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer ready.Close()
				defer report.Close()
				dir := t.TempDir()
				cmd := exec.CommandContext(testwait.Context(t), toolwrapBin, append([]string{tc.mode, toolwrap.FlagUnprivileged, dir}, tc.args...)...)
				cmd.Dir = dir
				cmd.ExtraFiles = []*os.File{gate, report}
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
