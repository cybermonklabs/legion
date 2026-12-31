package agentrun_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestAChangedRoleTextReachesARunningConversation runs each real agent program, behind its real adapter where it
// has one, against a model that only keeps what the program asks: a release changes the text of a role, and the
// next start goes on in the same conversation, before and after a compaction. A program asks another model for
// the conversation's title, and that request has no role text. Each program is skipped without the variable that
// names its adapter or, for Oh My Pi, its program (TestOwnTurnsOnCodex).
func TestAChangedRoleTextReachesARunningConversation(t *testing.T) {
	for name, tc := range map[string]struct {
		adapter, model string
		live           func(t *testing.T, install, gateway, token, model string) *liveRun
	}{
		"Claude_Code": {"LEGION_TEST_CLAUDE_ACP", "claude-opus-5-6", liveClaude},
		"Codex":       {"LEGION_TEST_CODEX_ACP", "gpt-5.4-nano", liveCodex},
		"Oh_My_Pi":    {"LEGION_TEST_OMP", "stand-in-model", liveOmp},
	} {
		t.Run(name, func(t *testing.T) {
			install := os.Getenv(tc.adapter)
			if install == "" {
				t.Skipf("%s names no adapter", tc.adapter)
			}
			model := &listeningModel{}
			server := httptest.NewServer(model)
			t.Cleanup(server.Close)
			r := tc.live(t, install, server.URL, "no-key", tc.model)
			texts := []string{"You are the implementer."}
			answers := func(question string) {
				t.Helper()
				ends := len(r.daemon.ends())
				r.liveTurn(t, question)
				eventually(t, time.Minute, "the turn did not end", func() bool { return len(r.daemon.ends()) > ends })
			}
			reads := func(question string) (request, answer string) {
				t.Helper()
				answers(question)
				request, answer = model.asked(tc.model, question)
				if request == "" {
					t.Fatalf("%s asked the model nothing with the question %q in it", name, question)
				}
				for i, text := range texts {
					if got, want := strings.Contains(request, text), i == len(texts)-1; got != want {
						t.Errorf("the model got the role's text of start %d with the question %q: %t, want %t", i+1, question, got, want)
					}
				}
				return request, answer
			}
			next := func() {
				t.Helper()
				r.close(t)
				texts = append(texts, fmt.Sprintf("You are the implementer of release %d.", len(texts)))
				r.writes(t, "role.md", texts[len(texts)-1])
				r.open(t)
			}

			_, first := reads("This is question 1.")
			next()
			if request, _ := reads("This is question 2."); !strings.Contains(request, "This is question 1.") || !strings.Contains(request, first) {
				t.Fatalf("the second start does not go on in the conversation of the first: %s", request)
			}
			answers("/compact")
			if request, _ := reads("This is question 3."); strings.Contains(request, first) {
				t.Fatalf("the conversation was not compacted: %s", request)
			}
			next()
			reads("This is question 4.")
		})
	}
}

// listeningModel is a model that keeps each request and answers all of them with a sentence.
type listeningModel struct {
	mu       sync.Mutex
	requests []string
}

func modelAnswer(request int) string { return fmt.Sprintf("This is answer %d.", request) }

func (m *listeningModel) asked(model, question string) (last, answer string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, request := range m.requests {
		var to struct {
			Model string
			Tools []json.RawMessage
		}
		if json.Unmarshal([]byte(request), &to) == nil && to.Model == model && len(to.Tools) > 0 && strings.Contains(request, question) {
			last, answer = request, modelAnswer(i)
		}
	}
	return last, answer
}

func (m *listeningModel) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	path := request.URL.Path
	if request.Method != http.MethodPost || !strings.HasSuffix(path, "/messages") && !strings.HasSuffix(path, "/responses") {
		http.NotFound(w, request)
		return
	}
	body, err := io.ReadAll(request.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	says := modelAnswer(len(m.requests))
	m.requests = append(m.requests, string(body))
	m.mu.Unlock()
	events := []string{
		`{"type":"response.created","response":{"id":"r"}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"` + says + `"}]}}`,
		`{"type":"response.completed","response":{"id":"r","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	}
	if strings.HasSuffix(path, "/messages") {
		var asked struct {
			Model  string
			Stream bool
		}
		if err := json.Unmarshal(body, &asked); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		message := func(content, end string) string {
			return `{"id":"m","type":"message","role":"assistant","model":"` + asked.Model + `","content":[` + content + `],"stop_reason":` + end + `,"stop_sequence":null,"usage":{"input_tokens":1000,"output_tokens":1}}`
		}
		if !asked.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, message(`{"type":"text","text":"`+says+`"}`, `"end_turn"`))
			return
		}
		events = []string{
			`{"type":"message_start","message":` + message("", "null") + `}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + says + `"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":9}}`,
			`{"type":"message_stop"}`,
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		var kind struct{ Type string }
		_ = json.Unmarshal([]byte(event), &kind)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind.Type, event)
	}
}
