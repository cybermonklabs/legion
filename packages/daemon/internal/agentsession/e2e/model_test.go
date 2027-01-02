package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// mockModel serves a loopback scenario and can record the requests it answers.
type mockModel struct {
	url    string
	record string
}

func (r *rig) startMockModel(scenario string, record bool) *mockModel {
	t, dir := r.t, r.dir
	t.Helper()
	if scenario == "" {
		scenario = filepath.Join("testdata", "scenario.yaml")
	}
	scenario, err := filepath.Abs(scenario)
	if err != nil {
		t.Fatal(err)
	}
	m := &mockModel{}
	logPath := filepath.Join(dir, "mockmodel.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--scenario", scenario, "--listen", "127.0.0.1:0", "--hold-dir", filepath.Join(dir, "model-holds")}
	if record {
		m.record = filepath.Join(dir, "model-requests.jsonl")
		args = append(args, "--record", m.record)
	}
	cmd := exec.Command(binary(t, "mockmodel"), args...)
	stdout, writer, err := os.Pipe()
	if err != nil {
		_ = logFile.Close()
		t.Fatal(err)
	}
	defer stdout.Close()
	if deadline, ok := r.ctx.Deadline(); ok {
		if err := stdout.SetReadDeadline(deadline); err != nil {
			_ = writer.Close()
			_ = logFile.Close()
			t.Fatal(err)
		}
	}
	cmd.Stdout = writer
	cmd.Stderr = logFile
	r.startProc("mockmodel", cmd, logPath, writer, logFile)
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("the mock model printed no URL: %v\n%s", err, tail(logPath))
	}
	m.url = strings.TrimSpace(line)
	return m
}

type modelRequest struct {
	N            int             `json:"n"`
	Received     time.Time       `json:"received"`
	Answered     time.Time       `json:"answered"`
	Delay        time.Duration   `json:"delay_ns"`
	Model        string          `json:"model"`
	Prompt       string          `json:"prompt"`
	Step         int             `json:"step"`
	Rule         string          `json:"rule"`
	Fail         string          `json:"fail"`
	Calls        []string        `json:"calls"`
	Request      json.RawMessage `json:"request"`
	RequestBytes []byte          `json:"request_bytes"`
	Headers      http.Header     `json:"headers"`
	Canceled     bool            `json:"canceled"`
}

// requests returns the records written so far, including canceled requests.
func (m *mockModel) requests(t *testing.T) []modelRequest {
	t.Helper()
	return readModelRequests(t, m.record)
}

func readModelRequests(t *testing.T, path string) []modelRequest {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []modelRequest
	complete := data[:bytes.LastIndexByte(data, '\n')+1]
	for _, line := range bytes.Split(complete, []byte("\n")) {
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

func (r *rig) waitModelStart(prompt string) modelRequest {
	r.t.Helper()
	var started modelRequest
	testwait.WithinPolling(r.t, forkTestBound, testwait.Poll, "model request for "+prompt+" to start", func() bool {
		for _, req := range readModelRequests(r.t, r.model.record+".started") {
			if req.Prompt == prompt || strings.HasSuffix(req.Prompt, "\n"+prompt) {
				started = req
				return true
			}
		}
		return false
	})
	return started
}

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
	items   []resultItem
	text    string
}

type resultItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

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
