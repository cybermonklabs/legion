package agentrun_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestAChangedRoleTextReachesARunningConversationOfCodex runs the real Codex behind its real adapter against a
// model that only keeps what Codex asks: a release changes the text of a role, and the next start goes on in the
// same conversation. The adapter asks another model for the conversation's title, and that request has no role text.
// It skips without LEGION_TEST_CODEX_ACP (TestOwnTurnsOnCodex).
func TestAChangedRoleTextReachesARunningConversationOfCodex(t *testing.T) {
	install := os.Getenv("LEGION_TEST_CODEX_ACP")
	if install == "" {
		t.Skip("LEGION_TEST_CODEX_ACP names no codex-acp")
	}
	var mu sync.Mutex
	var asked []string
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost {
			http.NotFound(w, request)
			return
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		asked = append(asked, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"response.created","response":{"id":"r"}}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"Yes."}]}}`,
			`{"type":"response.completed","response":{"id":"r","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
		} {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	t.Cleanup(model.Close)
	const own = "gpt-5.4-nano"
	r := liveCodex(t, install, model.URL, "no-key", own)
	role := filepath.Join(r.dir, "role.md")
	first, err := os.ReadFile(role)
	if err != nil {
		t.Fatal(err)
	}
	const second = "You are the implementer of a later release."
	for turn, text := range []string{string(first), second} {
		if turn > 0 {
			r.close(t)
			if err := os.WriteFile(role, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			r.open(t)
		}
		question := fmt.Sprintf("This is question %d.", turn)
		r.liveTurn(t, question)
		eventually(t, time.Minute, "the turn did not end", func() bool { return len(r.daemon.ends()) > turn })
		mu.Lock()
		requests := 0
		for _, request := range asked {
			var to struct{ Model string }
			if err := json.Unmarshal([]byte(request), &to); err != nil {
				t.Fatal(err)
			}
			if to.Model != own || !strings.Contains(request, question) {
				continue
			}
			requests++
			if holds, held := strings.Contains(request, text), turn > 0 && strings.Contains(request, string(first)); !holds || held {
				t.Errorf("start %d: the model got the role's text of this start: %t, and the one of the start before: %t", turn+1, holds, held)
			}
		}
		mu.Unlock()
		if requests == 0 {
			t.Fatalf("start %d: Codex asked the model nothing with the question in it", turn+1)
		}
	}
}
