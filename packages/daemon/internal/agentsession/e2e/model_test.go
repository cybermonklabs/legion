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

// mockModel is the mockmodel command serving testdata/scenario.yaml on a loopback port, recording
// each request it answers.
type mockModel struct {
	url    string
	record string
}

func startMockModel(t *testing.T, dir string, record bool) *mockModel {
	t.Helper()
	scenario, err := filepath.Abs(filepath.Join("testdata", "scenario.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m := &mockModel{}
	logFile, err := os.Create(filepath.Join(dir, "mockmodel.log"))
	if err != nil {
		t.Fatal(err)
	}
	// The Foundry SDK permits plain HTTP only for localhost and literal 127.0.0.1.
	args := []string{"--scenario", scenario, "--listen", "127.0.0.1:0", "--hold-dir", filepath.Join(dir, "model-holds")}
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
	N        int             `json:"n"`
	Received time.Time       `json:"received"`
	Answered time.Time       `json:"answered"`
	Delay    time.Duration   `json:"delay_ns"`
	Model    string          `json:"model"`
	Prompt   string          `json:"prompt"`
	Step     int             `json:"step"`
	Rule     string          `json:"rule"`
	Fail     string          `json:"fail"`
	Calls    []string        `json:"calls"`
	Request  json.RawMessage `json:"request"`
}

// requests is every request the mock model answered so far, in the order it answered them.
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
// is an error, its content items and their text.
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
			items := blockItems(b.Content)
			texts := make([]string, 0, len(items))
			for _, item := range items {
				texts = append(texts, item.Text)
			}
			out = append(out, toolResultBlock{call: b.ToolUseID, isError: b.IsError, items: items, text: strings.Join(texts, "\n")})
		}
	}
	return out
}

type toolResultBlock struct {
	call    string
	isError bool
	// items is the block's content, every item of any type; text joins their texts.
	items []resultItem
	text  string
}

// resultItem is one item of a tool_result's content: its type and its text, if any.
type resultItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// blockItems is a tool_result's content as items: a string is one text item.
func blockItems(raw json.RawMessage) []resultItem {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []resultItem{{Type: "text", Text: s}}
	}
	var items []resultItem
	_ = json.Unmarshal(raw, &items)
	return items
}

func pgxConnect(ctx context.Context, dsn string) (*pgx.Conn, error) {
	return pgx.Connect(ctx, dsn)
}
