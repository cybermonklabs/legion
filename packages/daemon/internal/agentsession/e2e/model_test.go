package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// mockModel is the mockmodel command serving a test scenario on loopback, optionally recording
// its requests.
type mockModel struct {
	url    string
	record string
}

func startMockModel(t *testing.T, dir, scenario string, record bool) *mockModel {
	t.Helper()
	if scenario == "" {
		path, err := filepath.Abs(filepath.Join("testdata", "scenario.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		scenario = path
	}
	m := &mockModel{}
	logFile, err := os.Create(filepath.Join(dir, "mockmodel.log"))
	if err != nil {
		t.Fatal(err)
	}
	// The Foundry SDK permits plain HTTP only for localhost and literal 127.0.0.1.
	args := []string{"--scenario", scenario, "--listen", "127.0.0.1:0"}
	if record {
		m.record = filepath.Join(dir, "model-requests.jsonl")
		args = append(args, "--record", m.record)
	}
	cmd := exec.Command(binary(t, "mockmodel"), args...)
	cmd.Stderr = logFile
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
		_ = logFile.Close()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	if err != nil {
		t.Fatalf("the mock model printed no URL: %v", err)
	}
	m.url = strings.TrimSpace(line)
	return m
}

// modelRequest is one request the mock model recorded.
type modelRequest struct {
	N            int             `json:"n"`
	Received     time.Time       `json:"received"`
	Answered     time.Time       `json:"answered"`
	Delay        time.Duration   `json:"delay_ns"`
	Model        string          `json:"model"`
	Prompt       string          `json:"prompt"`
	Step         int             `json:"step"`
	Rule         string          `json:"rule"`
	Calls        []string        `json:"calls"`
	Request      json.RawMessage `json:"request"`
	RequestBytes []byte          `json:"request_bytes"`
	Canceled     bool            `json:"canceled"`
}

// requests returns the records written so far, including canceled requests.
func (m *mockModel) requests(t *testing.T) []modelRequest {
	t.Helper()
	data, err := os.ReadFile(m.record)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []modelRequest
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var r modelRequest
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("the mock model's record: %v", err)
		}
		out = append(out, r)
	}
	return out
}

// forRule is the requests rule answered.
func (m *mockModel) forRule(t *testing.T, rule string) []modelRequest {
	t.Helper()
	var out []modelRequest
	for _, r := range m.requests(t) {
		if r.Rule == rule {
			out = append(out, r)
		}
	}
	return out
}

// toolResults is each tool_result block of the request's messages: the call it answers, whether it
// is an error, and its text.
func (r modelRequest) toolResults() []toolResultBlock {
	var req struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(r.Request, &req)
	var out []toolResultBlock
	for _, m := range req.Messages {
		var blocks []struct {
			Type      string          `json:"type"`
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(m.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type != "tool_result" {
				continue
			}
			out = append(out, toolResultBlock{call: b.ToolUseID, isError: b.IsError, text: blockText(b.Content)})
		}
	}
	return out
}

type toolResultBlock struct {
	call    string
	isError bool
	text    string
}

// blockText is a tool_result's content as text: a string, or its text blocks joined.
func blockText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &blocks)
	var parts []string
	for _, b := range blocks {
		parts = append(parts, b.Text)
	}
	return strings.Join(parts, "\n")
}

func pgxConnect(ctx context.Context, dsn string) (*pgx.Conn, error) {
	return pgx.Connect(ctx, dsn)
}
