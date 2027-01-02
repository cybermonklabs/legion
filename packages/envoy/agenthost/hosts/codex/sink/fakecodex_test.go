package sink

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const fakeCodexVar = "SINK_FAKE_CODEX_DIR"

func TestMain(m *testing.M) {
	if dir := os.Getenv(fakeCodexVar); dir != "" {
		os.Exit(fakeCodex(dir, os.Args[1:]))
	}
	os.Exit(m.Run())
}

type fakeCall struct {
	Args []string `json:"args"`
	Home string   `json:"home"`
}

type fakeQueueRun struct {
	Exit    int    `json:"exit"`
	Stdout  string `json:"stdout"`
	Stderr  string `json:"stderr"`
	SleepMS int    `json:"sleep_ms"`
}

type fakeAppServer struct {
	Pages []json.RawMessage `json:"pages"`
	Error json.RawMessage   `json:"error"`
}

func fakeCodex(dir string, args []string) int {
	if len(args) == 0 {
		return 64
	}
	switch args[0] {
	case "queue":
		if err := appendLine(filepath.Join(dir, "calls.jsonl"), fakeCall{Args: args, Home: os.Getenv("CODEX_HOME")}); err != nil {
			return 70
		}
		var run fakeQueueRun
		if data, err := os.ReadFile(filepath.Join(dir, "queue.json")); err == nil {
			if json.Unmarshal(data, &run) != nil {
				return 70
			}
		}
		time.Sleep(time.Duration(run.SleepMS) * time.Millisecond)
		fmt.Fprint(os.Stdout, run.Stdout)
		fmt.Fprint(os.Stderr, run.Stderr)
		return run.Exit
	case "app-server":
		if !slices.Equal(args, []string{"app-server", "--disable", "plugins", "--disable", "hooks"}) {
			fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
			return 64
		}
		return fakeAppServerRun(dir)
	}
	return 64
}

func fakeAppServerRun(dir string) int {
	var script fakeAppServer
	data, err := os.ReadFile(filepath.Join(dir, "app-server.json"))
	if err != nil || json.Unmarshal(data, &script) != nil {
		return 70
	}
	reply := func(value any) {
		line, _ := json.Marshal(value)
		fmt.Fprintf(os.Stdout, "%s\n", line)
	}
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		var request struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(lines.Bytes(), &request) != nil {
			return 65
		}
		_ = appendLine(filepath.Join(dir, "requests.jsonl"), json.RawMessage(lines.Bytes()))
		switch request.Method {
		case "initialize":
			reply(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{"userAgent": "fake-codex/0.171.0"}})
			reply(map[string]any{"jsonrpc": "2.0", "method": "account/updated", "params": map[string]any{}})
		case "initialized":
		case "thread/queue/list":
			if len(script.Error) > 0 {
				reply(map[string]any{"jsonrpc": "2.0", "id": request.ID, "error": script.Error})
				continue
			}
			var params struct {
				Cursor *string `json:"cursor"`
			}
			_ = json.Unmarshal(request.Params, &params)
			page := 0
			if params.Cursor != nil {
				_, _ = fmt.Sscanf(strings.TrimPrefix(*params.Cursor, "c"), "%d", &page)
			}
			if page >= len(script.Pages) {
				reply(map[string]any{"jsonrpc": "2.0", "id": request.ID, "error": map[string]any{"code": -32600, "message": "no such cursor"}})
				continue
			}
			reply(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": script.Pages[page]})
		default:
			reply(map[string]any{"jsonrpc": "2.0", "id": request.ID, "error": map[string]any{"code": -32601, "message": "unknown method " + request.Method}})
		}
	}
	return 0
}

func appendLine(path string, value any) error {
	line, err := json.Marshal(value)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(line, '\n'))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

func fakeCalls(t *testing.T, dir string) []fakeCall {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "calls.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls []fakeCall
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		var call fakeCall
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, call)
	}
	return calls
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func testExecutable(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}
