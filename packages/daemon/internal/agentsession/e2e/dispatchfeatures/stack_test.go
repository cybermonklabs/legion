//go:build dispatchstack

package dispatchfeatures

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestHarnessStackSession(t *testing.T) {
	binary, token := os.Getenv("LEGION_HARNESS_BIN"), os.Getenv("DISPATCH_HARNESS_TOKEN_FILE")
	url := os.Getenv("LEGION_HARNESS_URL")
	addr, ok := strings.CutPrefix(url, "tcp://127.0.0.1:")
	if !ok || addr == "" || binary == "" || token == "" {
		t.Fatal("run harness-dispatch-check.sh TestHarnessStackSession for a local gateway and its Dispatch token")
	}
	output, err := exec.CommandContext(t.Context(), binary, "client", "--legion", "--connect", "127.0.0.1:"+addr, "--token-file", token,
		`session/new {"cwd":"/","mcpServers":[],"_meta":{"dev.theorem.legion/workspace":null}}`,
		`_dev.theorem.legion/state {"sessionId":"$1.sessionId"}`,
	).CombinedOutput()
	if err != nil {
		t.Fatalf("create and read a Dispatch session: %v\n%s", err, output)
	}
	lines := bufio.NewScanner(strings.NewReader(string(output)))
	for lines.Scan() {
		var frame struct {
			Result struct {
				Owner     string          `json:"owner"`
				Workspace json.RawMessage `json:"workspace"`
			} `json:"result"`
		}
		if json.Unmarshal(lines.Bytes(), &frame) == nil && frame.Result.Owner != "" {
			if frame.Result.Owner != "service:dispatch" {
				t.Fatalf("session owner = %q, want service:dispatch", frame.Result.Owner)
			}
			if len(frame.Result.Workspace) > 0 && string(frame.Result.Workspace) != "null" {
				t.Fatalf("workspace-free Dispatch session was given workspace %s", frame.Result.Workspace)
			}
			return
		}
	}
	t.Fatalf("the gateway did not report the session owner:\n%s", output)
}
