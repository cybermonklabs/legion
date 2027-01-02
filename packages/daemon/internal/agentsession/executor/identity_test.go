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
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/credentialtest/identityprobe"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// credentialToolIdentity resolves the identity legion-harness configures for the tool account the
// container launcher created: toolwrap.NewIdentity over the account's UID, primary GID and groups.
func credentialToolIdentity(t *testing.T) *toolwrap.Identity {
	t.Helper()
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
	groupIDs, err := account.GroupIds()
	if err != nil {
		t.Fatal(err)
	}
	identity, err := toolwrap.NewIdentity(account.Uid, account.Gid, groupIDs)
	if err != nil {
		t.Fatalf("the tool account %s: %v", name, err)
	}
	return identity
}

// A tool process runs as the identity legion-harness configures for the tool account
// (toolwrap.NewIdentity over the account's UID, primary GID and groups). The kernel reports that
// UID and GID as the tool's real, effective, saved and filesystem IDs and exactly the account's
// groups; the tool sees the session's token; and it reads files by those IDs alone. In one run,
// through the same identity path, it reads its own file and a file of each of its primary and
// supplementary groups, and gets exactly "Permission denied" for the executor's credential and for
// a root-group file. A read that fails for any other reason fails the test, so a broken probe
// cannot pass as a refusal. The control runs the same probe as the executor's own user, which
// must read every file. The executor runs as root in the test's container, which creates the tool
// account with one supplementary group.
func TestToolIdentity(t *testing.T) {
	identity := credentialToolIdentity(t)
	var supplementary []uint32
	for _, g := range identity.Groups {
		if g != identity.GID {
			supplementary = append(supplementary, g)
		}
	}
	if len(supplementary) == 0 {
		t.Fatalf("the tool account %s has no supplementary group (groups %v), so a lost one would go unseen", os.Getenv("LEGION_TEST_TOOL_USER"), identity.Groups)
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
	file := func(name string, uid, gid uint32, mode os.FileMode, readable bool) identityprobe.File {
		path, content := filepath.Join(open, name), "the-"+name+"-file"
		if err := os.WriteFile(path, []byte(content+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(path, int(uid), int(gid)); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return identityprobe.File{Name: name, Path: path, Content: content, Readable: readable}
	}
	credential := file("credential", 0, 0, 0o600, false)
	group := file("supplementary-group", 0, supplementary[0], 0o640, true)
	rootGroup := file("root-group", 0, 0, 0o640, false)
	files := []identityprobe.File{
		credential,
		file("own", identity.UID, identity.GID, 0o600, true),
		file("primary-group", 0, identity.GID, 0o640, true),
		group,
		rootGroup,
	}
	executorGroups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	executor := identityprobe.Want{UID: uint32(os.Getuid()), GID: uint32(os.Getgid())}
	for _, g := range executorGroups {
		executor.Groups = append(executor.Groups, uint32(g))
	}
	for _, f := range files {
		f.Readable = true
		executor.Files = append(executor.Files, f)
	}
	const token = "the-session's-identity"
	for _, tc := range []struct {
		name string
		user *toolwrap.Identity
		want identityprobe.Want
	}{
		{"the tool user", identity, identityprobe.Want{UID: identity.UID, GID: identity.GID, Groups: identity.Groups, Files: files}},
		{"control: the executor's own user", nil, executor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRigIn(t, open, tc.user)
			run := r.command("identity", shellArgs{Command: identityprobe.Script})
			for k, v := range identityprobe.Env(token, files) {
				run.Env[k] = v
			}
			if err := r.e.Run(testwait.Context(t), run); err != nil {
				t.Fatal(err)
			}
			tc.want.Token = token
			for _, problem := range identityprobe.Problems(text(r.result("identity")), tc.want) {
				t.Error(problem)
			}
		})
	}
	t.Run("file tools use the tool identity", func(t *testing.T) {
		workspace := filepath.Join(open, "workspace")
		if err := os.Mkdir(workspace, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(workspace, int(identity.UID), int(identity.GID)); err != nil {
			t.Fatal(err)
		}
		r := newRigIn(t, workspace, identity)
		run := func(name, call string, args map[string]string) event.ToolResult {
			t.Helper()
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			r.log.plan(t, r.sid, call)
			if err := r.e.Run(testwait.Context(t), Run{Session: r.sid, Epoch: r.epoch, Call: call, Name: name, Dir: r.work, Args: raw, Reply: 1}); err != nil {
				t.Fatal(err)
			}
			return r.result(call)
		}
		for _, f := range []identityprobe.File{credential, rootGroup} {
			res := run("read", "read-"+f.Name, map[string]string{"path": f.Path})
			if res.ExitCode == nil || *res.ExitCode != 1 || !strings.Contains(text(res), "permission denied") || strings.Contains(text(res), f.Content) {
				t.Errorf("%s read = %+v, text %q; want a permission refusal at exit 1", f.Name, res, text(res))
			}
		}
		res := run("read", "read-"+group.Name, map[string]string{"path": group.Path})
		if res.ExitCode == nil || *res.ExitCode != 0 || !strings.Contains(text(res), group.Content) {
			t.Errorf("%s read = %+v, text %q; want its content at exit 0", group.Name, res, text(res))
		}
		res = run("write", "write-owned-file", map[string]string{"path": "owned", "content": "x"})
		if res.ExitCode == nil || *res.ExitCode != 0 {
			t.Fatalf("write = %+v, text %q; want exit 0", res, text(res))
		}
		info, err := os.Stat(r.file("owned"))
		if err != nil {
			t.Fatal(err)
		}
		if st := info.Sys().(*syscall.Stat_t); st.Uid != identity.UID || st.Gid != identity.GID {
			t.Fatalf("file owner = %d:%d; want %d:%d", st.Uid, st.Gid, identity.UID, identity.GID)
		}
	})
	t.Run("a held child refuses capabilities", func(t *testing.T) {
		for _, tc := range []struct {
			mode string
			args []string
			json string
		}{
			{toolwrap.ModeExec, []string{"sh", "-c", "touch ran"}, ""},
			{toolwrap.ModeFile, []string{"write", "unused-receipt", "1"}, `{"path":"ran","content":"x"}`},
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
