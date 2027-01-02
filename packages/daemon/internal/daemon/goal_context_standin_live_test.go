//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const archArchitectAPI = "arch-architect"

type archRequest struct {
	n      int
	pane   string
	kind   string
	at     time.Time
	bytes  int
	first  string
	last   string
	recent string
	calls  []string
	answer string
}

func (req *archRequest) called(tool string) int {
	n := 0
	for _, call := range req.calls {
		if call == tool {
			n++
		}
	}
	return n
}

type archAnswer struct {
	text  string
	tool  string
	input map[string]any
}

func archSay(text string) archAnswer { return archAnswer{text: text} }

type archStandin struct {
	t      *testing.T
	url    string
	dir    string
	mu     sync.Mutex
	seen   []*archRequest
	policy map[string]func(*archRequest) archAnswer
}

func newArchStandin(t *testing.T, dir string) *archStandin {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s := &archStandin{t: t, dir: dir, policy: map[string]func(*archRequest) archAnswer{}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the stand-in: %v", err)
	}
	server := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); s.writeIndex() })
	s.url = "http://" + listener.Addr().String()
	return s
}

func (s *archStandin) provider(name, path string) string {
	return standinProviderEntry(name, s.url+"/"+path, true)
}

func (s *archStandin) set(pane string, policy func(*archRequest) archAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policy[pane] = policy
}

func (s *archStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	pane, rest, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/"), "/")
	body, _ := io.ReadAll(req.Body)
	if req.Method != http.MethodPost || !strings.HasSuffix(rest, "v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		if req.Method == http.MethodPost {
			_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		} else {
			_, _ = io.WriteString(w, `{"data":[]}`)
		}
		return
	}
	got := parseArchRequest(pane, body)
	s.mu.Lock()
	got.n = len(s.seen) + 1
	s.seen = append(s.seen, got)
	policy := s.policy[pane]
	s.mu.Unlock()
	if err := os.WriteFile(filepath.Join(s.dir, fmt.Sprintf("%04d-%s-%s.json", got.n, pane, got.kind)), body, 0o600); err != nil {
		s.t.Errorf("keep the stand-in's request %d: %v", got.n, err)
	}
	answer := archSay("DONE")
	switch {
	case got.kind == "summary":
		// Oh My Pi keeps a handoff only when one line is "## Goal" alone
		// (19.9.0, compaction/handoff.ts); a summary takes the same text.
		answer = archSay("## Goal\nRun the scratch check's steps.\n\n" +
			"## Progress\nThe turns before this one ran the scratch check's steps.")
	case got.kind == "side":
		answer = archSay("PROCEEDING")
	case got.kind == "aux":
		answer = archSay("ANSWERED")
	case got.kind == "probe":
		answer = archSay("391")
	case policy != nil:
		answer = policy(got)
	}
	provider := "arch-" + pane
	written := answer.text
	switch {
	case answer.tool != "":
		streamAnthropicToolUse(w, provider, fmt.Sprintf("toolu_arch_%d", got.n), answer.tool, answer.input)
		encoded, _ := json.Marshal(answer.input)
		written = answer.tool + " " + string(encoded)
	default:
		streamAnthropicText(w, provider, answer.text)
	}
	s.mu.Lock()
	got.answer = written
	s.mu.Unlock()
}

// archThinkingProbe is the question Oh My Pi 19.9.0 asks a model whose thinking support it has not
// verified, before the pane's first turn (packages/ai/src/prompts/thinking-probe.md). Such a probe
// is no turn of the agent: it carries no prompt, no tools and no goal context.
const archThinkingProbe = "What is 17 times 23? Answer with only the number."

func parseArchRequest(pane string, body []byte) *archRequest {
	got := &archRequest{pane: pane, at: time.Now(), bytes: len(body), kind: "turn"}
	switch {
	case bytes.Contains(body, []byte(compactHandoffMarker)) || bytes.Contains(body, []byte(compactSummaryMarker)):
		got.kind = "summary"
	case isSideQuestion(string(body)):
		got.kind = "side"
	case bytes.Contains(body, []byte("The agent under review runs with this system prompt")) || bytes.Contains(body, []byte("Compress into one routing hint")):
		got.kind = "aux"
	case bytes.Contains(body, []byte(archThinkingProbe)):
		got.kind = "probe"
	}
	var request struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &request) != nil {
		return got
	}
	replied := false
	var opening, recent []string
	for _, message := range request.Messages {
		var blocks []struct {
			Type    string          `json:"type"`
			Text    string          `json:"text"`
			Name    string          `json:"name"`
			Content json.RawMessage `json:"content"`
		}
		var text strings.Builder
		var plain string
		if json.Unmarshal(message.Content, &plain) == nil {
			text.WriteString(plain)
		} else {
			_ = json.Unmarshal(message.Content, &blocks)
		}
		for _, block := range blocks {
			switch block.Type {
			case "text":
				text.WriteString(block.Text)
			case "tool_use":
				got.calls = append(got.calls, strings.TrimLeft(block.Name, "_"))
			case "tool_result":
				result, _ := contentText(block.Content)
				text.WriteString(result)
			}
		}
		if message.Role != "user" {
			replied, recent = true, nil
			continue
		}
		got.last = text.String()
		if got.last == "" {
			continue
		}
		if !replied {
			opening = append(opening, got.last)
		}
		recent = append(recent, got.last)
	}
	got.first, got.recent = strings.Join(opening, "\n\n"), strings.Join(recent, "\n\n")
	return got
}

func (s *archStandin) seenOf(pane string) []*archRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*archRequest
	for _, got := range s.seen {
		if got.pane == pane {
			out = append(out, got)
		}
	}
	return out
}

func (s *archStandin) writeIndex() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lines bytes.Buffer
	for _, got := range s.seen {
		line, _ := json.Marshal(map[string]any{"n": got.n, "pane": got.pane, "kind": got.kind, "at": got.at.UTC().Format(time.RFC3339Nano),
			"bytes": got.bytes, "first": archHead(got.first, 200), "last": archHead(got.last, 300), "answer": archHead(got.answer, 300)})
		lines.Write(append(line, '\n'))
	}
	if err := os.WriteFile(filepath.Join(s.dir, "index.jsonl"), lines.Bytes(), 0o600); err != nil {
		s.t.Errorf("keep the stand-in's request index: %v", err)
	}
}

func archHead(text string, n int) string {
	text = strings.TrimSpace(text)
	if len(text) > n {
		text = text[:n]
	}
	return text
}
