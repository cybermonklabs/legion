package e2e

import (
	"bytes"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const readableRunCredentials = "LEGION_HARNESS_E2E_READABLE_RUN_CREDENTIALS"
const omitToolUser = "LEGION_HARNESS_E2E_OMIT_TOOL_USER"

func TestToolUserCannotReadRunCredentials(t *testing.T) {
	if os.Geteuid() != 0 {
		if out, err := exec.Command("sudo", "-n", "true").CombinedOutput(); err != nil {
			if os.Getenv("GITHUB_ACTIONS") == "true" {
				t.Fatalf("test needs root via sudo -n: %v: %s", err, out)
			}
			t.Skipf("UNKNOWN: test needs root via sudo -n: %v: %s", err, out)
		}
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		args := []string{"-n", "/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "GITHUB_ACTIONS=true"}
		for _, name := range []string{"LEGION_TEST_PG_DSN", "TEST_SRCDIR", readableRunCredentials, omitToolUser} {
			if value, ok := os.LookupEnv(name); ok {
				args = append(args, name+"="+value)
			}
		}
		for _, name := range []string{"legion", "legion-toolwrap", "mockmodel"} {
			args = append(args, binaries[name].env+"="+binary(t, name))
		}
		args = append(args, self, "-test.run=^TestToolUserCannotReadRunCredentials$", "-test.v", "-test.timeout=5m")
		out, err := exec.CommandContext(testwait.Context(t), "sudo", args...).CombinedOutput()
		if err != nil || !bytes.Contains(out, []byte("--- PASS: TestToolUserCannotReadRunCredentials")) {
			t.Fatalf("tool-user test as root: %v\n%s", err, out)
		}
		t.Logf("%s", out)
		return
	}

	unprivileged, err := user.Lookup("nobody")
	if err != nil {
		t.Fatal(err)
	}
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		if os.Getenv(omitToolUser) != "1" {
			r.toolUser = unprivileged.Username
		}
		// The scripts need a traversable path in both the protected run and its readable control.
		for _, dir := range []string{filepath.Dir(r.dir), r.dir} {
			if err := os.Chmod(dir, 0o711); err != nil {
				t.Fatal(err)
			}
		}
		r.proxyDSNFile = r.dsnFile
		const modelKey = "tool-user-provider-fixture"
		modelToken := r.file("model-token", modelKey+"\n")
		if os.Getenv(readableRunCredentials) == "1" {
			for _, path := range []string{r.dsnFile, filepath.Join(r.dir, "gateway-token-owner"), modelToken} {
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		if end := c.prompt(sid, "e2e-tool-identity: print the tool UID and try the three fixture files", "").wait(t, 2*time.Minute); end.Code != string(event.CodeDone) {
			t.Fatalf("the turn ended %+v, want done", end)
		}
		results := ofKind(r.events(sid), event.KindToolResult)
		if len(results) != 1 {
			t.Fatalf("got %d tool results, want one", len(results))
		}
		text := resultText(decode[event.ToolResult](t, results[0]))
		if !strings.HasPrefix(text, unprivileged.Uid+"\n") {
			t.Error("the tool did not report the configured Unix UID")
		}
		for _, secret := range []struct{ source, value string }{
			{"PostgreSQL DSN", r.dsn}, {"gateway caller token", r.callerTokens["owner"]}, {"model provider token", modelKey},
		} {
			if strings.Contains(text, secret.value) {
				t.Errorf("the tool read the %s fixture credential", secret.source)
			}
		}
		if n := strings.Count(text, "Permission denied"); n != 3 {
			t.Errorf("the tool got %d permission errors; want one for each of three credential files", n)
		}
	})
}
