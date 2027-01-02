//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TextRead(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func AwaitIndexedAskBlock(t *testing.T, handler http.Handler, artifactID, blockID, question string) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("ask block %q on %s to be indexed (the inbox's ask blocks)", blockID, artifactID), func() ([]string, bool) {
		inbox := DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
		if inbox.Code != http.StatusOK {
			t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
		}
		var listed []string
		for _, ask := range DecodeBody[[]model.Ask](t, inbox) {
			if ask.BlockID == nil {
				continue
			}
			listed = append(listed, *ask.BlockID)
			if *ask.BlockID != blockID || ask.BlockArtifact == nil || ask.BlockArtifact.ID != artifactID {
				continue
			}
			if ask.Question != question || ask.State != "open" {
				t.Fatalf("indexed ask = %#v", ask)
			}
			return listed, true
		}
		return listed, false
	})
}

var askServerAttributes = [...]string{"state", "answered_by", "answered_at", "selected", "answer", "invalid", "copied_from", "copied_from_document"}

func AgentText(t *testing.T, handler http.Handler, document string) string {
	t.Helper()
	read := DecodeBody[struct {
		Markdown string          `json:"markdown"`
		Asks     []model.TextAsk `json:"asks"`
	}](t, TextRead(t, handler, "/api/v2/artifacts/"+document+"?include=text"))
	for _, line := range strings.Split(read.Markdown, "\n") {
		kind, attrs, opens := pmdoc.ParseTypedDirectiveOpen(strings.TrimLeft(line, " \t>"))
		if !opens || kind != "ask" {
			continue
		}
		for _, name := range askServerAttributes {
			if _, held := attrs[name]; held {
				t.Fatalf("the text of %s an agent reads carries the server-owned ask attribute %s:\n%s", document, name, read.Markdown)
			}
		}
	}
	return read.Markdown + "\nasks:\n" + AskLines(read.Asks)
}

func ServedAskState(t *testing.T, handler http.Handler, document, block string) string {
	t.Helper()
	read := DecodeBody[struct {
		Asks []model.TextAsk `json:"asks"`
	}](t, TextRead(t, handler, "/api/v2/artifacts/"+document+"?include=text"))
	for _, entry := range read.Asks {
		if entry.BlockID == block {
			return entry.State
		}
	}
	return "no question " + block
}

func AskLines(entries []model.TextAsk) string {
	var lines strings.Builder
	for _, entry := range entries {
		lines.WriteString("#" + entry.BlockID)
		if entry.State != "" {
			lines.WriteString(` state="` + entry.State + `"`)
		}
		if entry.AnsweredBy != "" {
			lines.WriteString(` answered_by="` + entry.AnsweredBy + `"`)
		}
		if entry.AnsweredAt != "" {
			lines.WriteString(` answered_at="` + entry.AnsweredAt + `"`)
		}
		if entry.Selected != nil {
			selected, _ := json.Marshal(*entry.Selected)
			lines.WriteString(" selected=" + string(selected))
		}
		if entry.Answer != nil {
			lines.WriteString(` answer="` + *entry.Answer + `"`)
		}
		if entry.CopiedFrom != "" {
			lines.WriteString(` copied_from="` + entry.CopiedFrom + `"`)
		}
		if entry.CopiedFromDocument != "" {
			lines.WriteString(` copied_from_document="` + entry.CopiedFromDocument + `"`)
		}
		lines.WriteString("\n")
	}
	return lines.String()
}

func AwaitTextShows(t *testing.T, handler http.Handler, document, what string, holds, refused func(string) bool) string {
	t.Helper()
	return testwait.Until(t, "the document's text to show "+what, func() (string, bool) {
		text := AgentText(t, handler, document)
		if refused != nil && refused(text) {
			t.Fatalf("the document's text showed what it must not while waiting for %s:\n%s", what, text)
		}
		return text, holds(text)
	})
}

func Contains(parts ...string) func(string) bool {
	return func(text string) bool {
		for _, part := range parts {
			if !strings.Contains(text, part) {
				return false
			}
		}
		return true
	}
}

type askBlockEventPayload struct {
	BlockID *string         `json:"block_id"`
	Options json.RawMessage `json:"options"`
}

func AwaitAskBlockEvent(t *testing.T, handler http.Handler, issueKey, eventType, blockID string) askBlockEventPayload {
	t.Helper()
	var found askBlockEventPayload
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("a %s event for ask block %q (the event types the issue's last 50 events held)", eventType, blockID), func() ([]string, bool) {
		events := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events?limit=50", nil, "alice")
		if events.Code != http.StatusOK {
			t.Fatalf("read events: status=%d body=%s", events.Code, events.Body.String())
		}
		var types []string
		for _, event := range DecodeBody[[]struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}](t, events) {
			types = append(types, event.Type)
			if event.Type != eventType {
				continue
			}
			var payload askBlockEventPayload
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatalf("decode %s payload: %v", eventType, err)
			}
			if payload.BlockID != nil && *payload.BlockID == blockID {
				found = payload
				return types, true
			}
		}
		return types, false
	})
	return found
}
