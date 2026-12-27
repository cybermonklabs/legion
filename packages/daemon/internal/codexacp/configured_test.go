package codexacp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type recordedStream struct {
	io.Reader
	io.WriteCloser
}

func TestTheLaunchsOwnSettingsGovernThePinnedCodex(t *testing.T) {
	t.Parallel()
	codex := pinnedCodex(t)
	root := t.TempDir()
	asked := make(chan string, 8)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		asked <- string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"response.created","response":{"id":"r"}}`,
			`{"type":"response.output_item.done","item":{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"done","annotations":[]}]}}`,
			`{"type":"response.completed","response":{"id":"r","usage":{"input_tokens":1,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":2}}}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	t.Cleanup(model.Close)

	cfg := launchFixture(t, root, codex, model.URL+"/v1")
	prepared, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatal(err)
	}

	var said bytes.Buffer
	cfg.start = func(ctx context.Context) (io.ReadWriteCloser, error) {
		stream, err := cfg.startAppServer(ctx)
		if err != nil {
			return nil, err
		}
		return recordedStream{io.TeeReader(stream, &said), stream}, nil
	}
	native, err := startNative(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method string, params map[string]any) {
		t.Helper()
		if _, err := native.call(method, params); err != nil {
			t.Fatal(err)
		}
	}
	turnEnds := func() {
		t.Helper()
		for native.lines.Scan() {
			var m nativeMessage
			if json.Unmarshal(native.lines.Bytes(), &m) == nil && m.Method == "turn/completed" {
				return
			}
		}
		t.Fatalf("Codex ended before its turn: %v", native.lines.Err())
	}
	call("initialize", map[string]any{
		"clientInfo": map[string]string{"name": "legion", "version": "1"}, "capabilities": map[string]bool{"experimentalApi": true},
	})
	call("thread/resume", map[string]any{"threadId": prepared.ThreadID, "config": map[string]any{"mcp_servers.legion.enabled": false}})
	call("turn/start", map[string]any{"threadId": prepared.ThreadID, "input": []any{map[string]string{"type": "text", "text": "hello"}}})
	if turn := <-asked; !strings.Contains(turn, "hello") || strings.Contains(turn, runtime.CompactInstructions) {
		t.Fatalf("an ordinary turn asked the model %s", turn)
	}
	turnEnds()
	call("thread/compact/start", map[string]any{"threadId": prepared.ThreadID})
	if compaction := <-asked; !strings.Contains(compaction, runtime.CompactInstructions) {
		t.Errorf("a compaction asks the model without Legion's instructions: %s", compaction)
	}
	turnEnds()
	if _, err := native.call("thread/goal/set", map[string]any{"threadId": prepared.ThreadID, "objective": "carry on"}); err == nil {
		t.Error("Codex took a goal, for which it starts turns that no message asked for")
	}
	if err := native.stop(); err != nil {
		t.Error(err)
	}
	if strings.Contains(said.String(), "Under-development features") {
		t.Error("Codex warns of the features that Legion turned on, and the adapter passes that on as the agent's words")
	}
}

func launchFixture(t *testing.T, root, codex, base string) Config {
	t.Helper()
	plugin, private, checkout := filepath.Join(root, "plugin"), filepath.Join(root, "private"), filepath.Join(root, "checkout")
	hook := `[{"hooks":[{"type":"command","command":"true"}]}]`
	files := map[string]string{
		filepath.Join(plugin, ".codex-plugin", "plugin.json"): `{"name":"codex-envoy","version":"1.0.0","description":"fixture"}`,
		filepath.Join(plugin, "hooks", "hooks.json"):          `{"hooks":{"SessionStart":` + hook + `,"SessionEnd":` + hook + `,"PostToolUse":` + hook + `,"Stop":` + hook + `}}`,
		filepath.Join(plugin, "dist", "envoy-channel.js"):     "\n",
		filepath.Join(root, "role.js"):                        "\n",
		filepath.Join(root, "prompt.md"):                      "Test the change.\n",
		filepath.Join(root, "token"):                          "fixture\n",
		filepath.Join(private, "boot-token"):                  "fixture\n",
		filepath.Join(checkout, "README.md"):                  "fixture\n",
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFixture(t, path, body)
	}
	legion := filepath.Join(root, "legion")
	if err := os.WriteFile(legion, []byte("#!/bin/sh\nprintf %s \"$LEGION_CODEX_MARKETPLACE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	selected, err := runtime.ResolveCodexModel(base, "openai/gpt-5.5")
	if err != nil {
		t.Fatal(err)
	}
	spec := runtime.SpawnSpec{Generation: 7, CodexFreshGeneration: 7}
	home, err := runtime.CodexHome(filepath.Join(root, "claim"), spec)
	if err != nil {
		t.Fatal(err)
	}
	install := runtime.CodexInstall{Binary: codex, Bun: "/bin/true", Plugin: plugin, RoleEntry: filepath.Join(root, "role.js")}
	token := filepath.Join(root, "token")
	argv := install.Argv(legion, base, selected, filepath.Join(root, "prompt.md"), token)
	launch := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	launch.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + root}, install.Environment(home, filepath.Join(root, "prompt.md"), spec)...)
	launch.Stderr = os.Stderr
	marketplace, err := launch.Output()
	if err != nil {
		t.Fatalf("the launch script: %v", err)
	}
	if _, err := runtime.CodexShellPolicy(home, private, filepath.Join(private, "boot-token"), token); err != nil {
		t.Fatal(err)
	}
	return Config{
		Codex: codex, Dir: checkout, Env: launch.Env, Marketplace: string(marketplace), Title: "Legion tester",
		ThreadFile: filepath.Join(home, "thread-7.json"),
	}
}
