package mcpclient

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient/testserver"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The credential container runs the Manager as root. The control starts it without ToolCred as
// that same user; the protected case starts it under a different Unix user.
func TestStdioCredential(t *testing.T) {
	t.Parallel()
	name := os.Getenv("LEGION_TEST_TOOL_USER")
	if name == "" {
		t.Skip("run with the Bazel credential container target")
	}
	if os.Geteuid() != 0 {
		t.Fatal("the MCP credential scenario must run as container root")
	}
	account, err := user.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil || uid == 0 {
		t.Fatalf("invalid tool UID %q: %v", account.Uid, err)
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		t.Fatalf("invalid tool GID %q: %v", account.Gid, err)
	}
	// Straight under the temporary root, which every user may cross: the directories t.TempDir makes
	// are 0700 under a 0700 parent that root owns, and Bazel's runfiles sit under its output base.
	// The tool user writes its record here, runs the server's copy from here, and starts here.
	open, err := os.MkdirTemp("", "mcp-credential-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(open) })
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	server, err := os.ReadFile(serverBinary(t))
	if err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(open, "mcptestserver")
	if err := os.WriteFile(command, server, 0o755); err != nil {
		t.Fatal(err)
	}
	const fixtureText = "executor-owned credential fixture"
	credentialPath := filepath.Join(open, "credential")
	if err := os.WriteFile(credentialPath, []byte(fixtureText), 0o600); err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(map[string]string{"path": credentialPath})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, record string
		cred         *syscall.Credential
		uid          int
	}{
		{"control: no tool user", "control.jsonl", nil, 0},
		{"the tool user", "tool.jsonl", &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}, int(uid)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := filepath.Join(open, tc.record)
			s := stdioSpec(t, "srv", nil, record)
			s.Command = command
			s.Args = append(s.Args, "--tools", "cat")
			k := ConnKey{Server: s.Name, Workspace: open}
			m := newManager(t, Options{ToolCred: tc.cred})
			if got := m.List(testwait.Context(t), k, s); got.Status != StatusOK {
				t.Fatalf("List = %+v; want ok", got.ServerStatus)
			}
			out, err := m.Call(testwait.Context(t), k, s, "cat", args, Meta{Session: rootID, Root: rootID})
			if out.Result == nil || len(out.Result.Content) != 1 {
				t.Fatalf("cat did not return the credential read outcome: %+v, %v", out, err)
			}
			content, ok := out.Result.Content[0].(*mcp.TextContent)
			if !ok {
				t.Fatalf("cat returned %T, want text", out.Result.Content[0])
			}
			if tc.cred == nil {
				if err != nil || out.Status != StatusOK || content.Text != fixtureText {
					t.Fatalf("without ToolCred, cat must read the credential fixture: %+v, %v", out, err)
				}
			} else if out.Status != StatusError || !out.Result.IsError ||
				!strings.Contains(content.Text, "permission denied") || strings.Contains(content.Text, fixtureText) {
				t.Fatalf("with ToolCred, cat must not read the credential fixture: %q (%s, %v)", content.Text, out.Status, err)
			}
			if started := linesOf(readRecord(t, record), testserver.KindStarted, ""); len(started) != 1 || started[0].UID != tc.uid {
				t.Fatalf("started lines %+v; want one with uid %d", started, tc.uid)
			}
		})
	}
	t.Run("ambient capabilities stay with the host", func(t *testing.T) {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		helper := filepath.Join(open, "mcp-ambient-host")
		if err := os.WriteFile(helper, data, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(testwait.Context(t), helper, "-test.run=^TestStdioAmbientHost$")
		cmd.Env = append(os.Environ(), "LEGION_TEST_STDIO_AMBIENT_HOST="+strconv.FormatUint(uid, 10))
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential:  &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)},
			AmbientCaps: []uintptr{unix.CAP_DAC_OVERRIDE, unix.CAP_SETUID, unix.CAP_SETGID},
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ambient host: %v\n%s", err, out)
		}
	})
}

func TestStdioAmbientHost(t *testing.T) {
	hostUID := os.Getenv("LEGION_TEST_STDIO_AMBIENT_HOST")
	if hostUID == "" {
		t.Skip("run by TestStdioCredential")
	}
	if os.Getuid() == 0 || strconv.Itoa(os.Geteuid()) != hostUID {
		t.Fatalf("ambient host uid=%d euid=%d; want non-root uid %s", os.Getuid(), os.Geteuid(), hostUID)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// A plain launch must inherit CAP_DAC_OVERRIDE from the non-root host; otherwise
	// the clean launch would not distinguish stripping ambient caps from doing nothing.
	wantDAC := uint64(1 << unix.CAP_DAC_OVERRIDE)
	readStatus := func(data []byte, field string) uint64 {
		t.Helper()
		for line := range strings.Lines(string(data)) {
			if value, ok := strings.CutPrefix(line, field+":"); ok {
				n, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
		}
		t.Fatalf("process did not report %s", field)
		return 0
	}
	plain := func() {
		t.Helper()
		out, err := exec.CommandContext(testwait.Context(t), "/bin/cat", "/proc/self/status").Output()
		if err != nil || readStatus(out, "CapAmb")&wantDAC == 0 {
			t.Fatalf("plain launch from uid %s did not inherit CAP_DAC_OVERRIDE: %v\n%s", hostUID, err, out)
		}
	}
	plain()
	// Different non-root UID and GID, with no supplementary groups.
	target := &syscall.Credential{Uid: uint32(os.Getuid()) + 1, Gid: uint32(os.Getgid()) + 1}
	m := newManager(t, Options{ToolCred: target})
	p, err := m.start(ConnKey{Workspace: "/"}, ServerSpec{Command: "/bin/cat", Args: []string{"/proc/self/status"}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.stop()
	out, err := io.ReadAll(p.stdout)
	if err != nil {
		t.Fatal(err)
	}
	_, ids, found := strings.Cut(string(out), "\nUid:")
	line, _, _ := strings.Cut(ids, "\n")
	uids := strings.Fields(line)
	if !found || len(uids) != 4 || uids[1] != strconv.FormatUint(uint64(target.Uid), 10) {
		t.Fatalf("MCP server did not start as uid %d: %q", target.Uid, line)
	}
	if got := readStatus(out, "CapEff") | readStatus(out, "CapPrm") | readStatus(out, "CapAmb"); got != 0 {
		t.Fatalf("MCP server inherited host capabilities: %#x", got)
	}
	plain()
}
