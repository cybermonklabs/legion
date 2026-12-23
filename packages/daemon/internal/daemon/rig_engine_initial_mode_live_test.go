//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() { registerEngineContractCase("initial-mode", testEngineInitialMode) }

func testEngineInitialMode(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	old := createScratchDispatchIssue(t, d.base)
	home := t.TempDir()
	person := &http.Request{Header: make(http.Header)}
	r.token("person", "LEGION")(person)
	raw, ok := strings.CutPrefix(person.Header.Get("Authorization"), "Bearer ")
	if !ok || raw == "" {
		t.Fatal("the rig did not supply a personal bearer credential")
	}
	tokenFile := filepath.Join(home, "dispatch-token")
	writeProofFile(t, tokenFile, raw+"\n")
	cli := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), "bun", append([]string{"run", "packages/envoy-client/bin/dispatch.ts"}, args...)...)
		cmd.Dir = r.root
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home,
			"DISPATCH_URL=" + d.base, "DISPATCH_TOKEN_FILE=" + tokenFile, "DISPATCH_HOST=omp",
			"DISPATCH_SESSION_ID=engine-mode-operator", "DISPATCH_STATE_DIR=" + home}
		output, err := cmd.Output()
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				t.Fatalf("dispatch %v: %v\n%s\n%s", args, err, output, exit.Stderr)
			}
			t.Fatalf("dispatch %v: %v", args, err)
		}
		return output
	}
	readMode := func(issue, expected string) {
		t.Helper()
		output := cli("read", "--issue", issue, "--json")
		var facts struct {
			RunEpoch  int64  `json:"run_epoch"`
			Mode      string `json:"mode"`
			ModeEpoch int64  `json:"mode_epoch"`
		}
		if err := json.Unmarshal(output, &facts); err != nil {
			t.Fatalf("decode dispatch read: %v", err)
		}
		if facts.Mode != expected || facts.RunEpoch != 1 || facts.ModeEpoch != 1 {
			t.Errorf("%s: read returned %+v, want mode %s with both epochs 1", issue, facts, expected)
		}
	}
	readMode(old, "a1")
	for _, role := range []string{"architect", "worker"} {
		status, body := dispatchAnswerWith(t, d.base, http.MethodPatch, "/api/v2/projects/LEGION",
			map[string]string{"default_mode": "a2"}, r.token(role, "LEGION"))
		if status != http.StatusForbidden {
			t.Errorf("%s changed project default or reached the wrong refusal: HTTP %d: %s", role, status, body)
		}
	}
	t.Logf("operator update: %s", cli("project-update", "--project", "LEGION", "--default-mode", "a2"))
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(t, d.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LEGION", "title": "First issue under the new default", "force": true,
	}, &created)
	readMode(created.Key, "a2")
	readMode(old, "a1")
}
