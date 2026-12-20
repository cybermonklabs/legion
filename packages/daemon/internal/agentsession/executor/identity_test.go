package executor

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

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
	if err := toolwrapCopyRefusal(); err != nil {
		t.Fatal(err)
	}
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
	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(open), 0o755); err != nil {
		t.Fatal(err)
	}
	credential := filepath.Join(open, "credential")
	if err := os.WriteFile(credential, []byte("the-executor's-credential\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, uid string
		user      *Identity
		readable  bool
	}{
		{"the tool user", "65534", &Identity{UID: toolUID, GID: toolGID}, false},
		{"control: the executor's own user", "0", &Identity{UID: 0, GID: 0}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newIdentityRig(t, tc.user, open)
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
}

// newIdentityRig is a rig whose tools run as user, in a workspace that user may enter.
func newIdentityRig(t *testing.T, user *Identity, work string) *rig {
	t.Helper()
	r := &rig{t: t, log: newTestLog(t), dir: t.TempDir(), work: work, sid: uuid.New(), epoch: 1, user: user}
	r.log.lease(t, r.sid, r.epoch)
	r.e = r.open()
	return r
}
