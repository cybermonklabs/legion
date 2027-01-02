//go:build e2e

package daemon

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const compactHandoffMarker = "Write a handoff document for another instance of yourself."

const compactSummaryMarker = "Summarize user"

func startTask(role claim.Role) string {
	return "Say the word START-" + strings.ToUpper(string(role)) + " and nothing else."
}

type turnAnswer int

const (
	turnAnswers turnAnswer = iota
	turnErrors
	turnFails
	turnHolds
)

type summaryAnswer int

const (
	summaryAnswers summaryAnswer = iota
	summaryHolds
	summaryRefuses
)

type paneStandin struct {
	*modelStandin

	mu         sync.Mutex
	turn       turnAnswer
	summary    summaryAnswer
	held       time.Duration
	release    chan struct{}
	turnBodies []string
	summaries  int
}

func newPaneStandin(t *testing.T, name string) *paneStandin {
	t.Helper()
	s := &paneStandin{modelStandin: &modelStandin{name: name}}
	s.serve(t, s)
	t.Cleanup(s.releaseTurn)
	return s
}

func (s *paneStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, ok := s.take(w, req)
	if !ok {
		return
	}
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	if strings.Contains(body, compactHandoffMarker) || strings.Contains(body, compactSummaryMarker) {
		s.mu.Lock()
		s.summaries++
		mode, held := s.summary, s.held
		s.mu.Unlock()
		switch mode {
		case summaryHolds:
			time.Sleep(held)
		case summaryRefuses:
			writeInvalidRequest(w, anthropicRefusal("the summarizer refuses this request"))
			return
		case summaryAnswers:
		}
		streamAnthropicText(w, s.name, "The session so far, written as text: the task, the decisions and what is still open.")
		return
	}
	if isSideQuestion(body) {
		streamAnthropicText(w, s.name, "PROCEEDING")
		return
	}
	s.mu.Lock()
	s.turnBodies = append(s.turnBodies, body)
	mode, release := s.turn, s.release
	s.mu.Unlock()
	switch mode {
	case turnErrors:
		writeOverloaded(w)
	case turnFails:
		writeInvalidRequest(w, anthropicRefusal("messages: unexpected role"))
	case turnHolds:
		if release != nil {
			select {
			case <-release:
			case <-req.Context().Done():
				return
			}
		}
		streamAnthropicText(w, s.name, "HELD-TURN-OVER")
	case turnAnswers:
		streamAnthropicText(w, s.name, "ANSWERED")
	}
}

func (s *paneStandin) releaseTurn() {
	s.mu.Lock()
	release := s.release
	s.turn, s.release = turnAnswers, nil
	s.mu.Unlock()
	if release != nil {
		close(release)
	}
}

func (s *paneStandin) turns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.turnBodies)
}

func (s *paneStandin) turnsHolding(marker string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := 0
	for _, body := range s.turnBodies {
		if strings.Contains(body, marker) {
			held++
		}
	}
	return held
}

func isSideQuestion(body string) bool {
	var request struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if json.Unmarshal([]byte(body), &request) != nil {
		return false
	}
	for i := len(request.Messages) - 1; i >= 0; i-- {
		var message struct {
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(request.Messages[i], &message) == nil && isDateCwdReminder(message.Content) {
			continue
		}
		return strings.Contains(string(request.Messages[i]), "<btw>")
	}
	return false
}

var dateCwdReminder = regexp.MustCompile(`^<system-reminder>\nToday: [^\n]*\n</system-reminder>$`)

func isDateCwdReminder(content json.RawMessage) bool {
	var plain string
	if json.Unmarshal(content, &plain) == nil {
		return dateCwdReminder.MatchString(plain)
	}
	var blocks []struct {
		Type string  `json:"type"`
		Text *string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil || len(blocks) == 0 {
		return false
	}
	var text strings.Builder
	for _, block := range blocks {
		if block.Type != "text" || block.Text == nil {
			return false
		}
		text.WriteString(*block.Text)
	}
	return dateCwdReminder.MatchString(text.String())
}
