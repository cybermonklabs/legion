package api

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The expected rewrite wording is written independently of the event tree visitor.
func TestEventWalkExpectsRewriteOriginal(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	response.Body.WriteString(`{"type":"ask.rewriting","payload":{"rewrite":{"original":{"body":"Original **question**","options":[{"label":"Ship *it*","description":"Today"}]}}}}`)
	path := storedTextPath{steps: []string{"payload"}, entry: storedTextField{form: treeEventEnvelope}}
	places := readStoredTexts(t, response, path)
	want := map[string]json.RawMessage{
		"payload.rewrite.original.body":                  sameShape(t, pmdoc.DisplayJSON("Original **question**", pmdoc.DisplayLatest)),
		"payload.rewrite.original.options.0.label":       sameShape(t, pmdoc.DisplayJSON("Ship *it*", pmdoc.DisplayLatest)),
		"payload.rewrite.original.options.0.description": sameShape(t, pmdoc.DisplayJSON("Today", pmdoc.DisplayLatest)),
	}
	if len(places) != 1 {
		t.Fatalf("the rewrite payload has %d places, want 1 with its original wording", len(places))
	}
	if !reflect.DeepEqual(places[0].want, want) {
		t.Errorf("the rewrite's expected trees = %v, want %v", places[0].want, want)
	}
}

// Each seeded event type has its own expectation, including types whose payload has no stored
// text. The inputs include misleading fields so an overly broad reason or body rule also fails.
func TestEventWalkExpectsEachSeededEventType(t *testing.T) {
	t.Parallel()
	tree := func(text string, mode pmdoc.DisplayMode) json.RawMessage {
		return sameShape(t, pmdoc.DisplayJSON(text, mode))
	}
	for _, group := range []struct {
		kinds   []string
		payload map[string]any
		want    map[string]json.RawMessage
	}{
		{
			kinds: []string{"ask.opened", "ask.answered", "ask.edited", "ask.resolved", "ask.rewriting", "ask.rewrite_failed"},
			payload: map[string]any{
				"question": "Question", "options": []any{map[string]any{"label": "Choice", "description": "Detail"}},
				"answer":          map[string]any{"text": "Answer", "selected": []any{"Choice"}},
				"resolution":      map[string]any{"reason": "Reason"},
				"previous":        map[string]any{"question": "Previous"},
				"previous_answer": map[string]any{"text": "Old", "selected": []any{"Old choice"}},
			},
			want: map[string]json.RawMessage{
				"payload.question":                   tree("Question", pmdoc.DisplayLatest),
				"payload.options.0.label":            tree("Choice", pmdoc.DisplayLatest),
				"payload.options.0.description":      tree("Detail", pmdoc.DisplayLatest),
				"payload.answer.text":                tree("Answer", pmdoc.DisplayLatest),
				"payload.resolution.reason":          tree("Reason", pmdoc.DisplayLatest),
				"payload.previous.question":          tree("Previous", pmdoc.DisplayLatest),
				"payload.previous_answer.text":       tree("Old", pmdoc.DisplayLatest),
				"payload.previous_answer.selected.0": tree("Old choice", pmdoc.DisplayLatest),
			},
		},
		{
			kinds:   []string{"comment.created", "comment.edited"},
			payload: map[string]any{"body": "Note", "ask_question": "Asked"},
			want: map[string]json.RawMessage{
				"payload.body":         tree("Note", pmdoc.DisplayBody),
				"payload.ask_question": tree("Asked", pmdoc.DisplayLatest),
			},
		},
		{
			kinds:   []string{"message.answered", "message.created", "message.delivery", "message.edited"},
			payload: map[string]any{"body": "Message", "ask_question": "Not a message text"},
			want:    map[string]json.RawMessage{"payload.body": tree("Message", pmdoc.DisplayBody)},
		},
		{
			kinds: []string{
				"architecture.synced", "artifact.approved", "artifact.changes_requested", "artifact.created",
				"artifact.version", "handoff.recorded", "issue.closed", "issue.created",
				"issue.pull_request_attribution_changed", "issue.role_holders_changed", "issue.updated",
				"priority.updated", "project.created", "project.updated", "result.recorded",
				"settings.architecture_source.updated", "settings.project_default_assignee.updated",
				"settings.spec_source.updated", "user_agent_state.updated", "user_state.updated",
			},
			payload: map[string]any{"body": "Not a stored text", "reason": "A reason word"},
			want:    map[string]json.RawMessage{},
		},
	} {
		for _, kind := range group.kinds {
			t.Run(kind, func(t *testing.T) {
				got := expectedEventTrees(t, map[string]any{"type": kind, "payload": group.payload})
				if !reflect.DeepEqual(got, group.want) {
					t.Errorf("trees = %v, want %v", got, group.want)
				}
			})
		}
	}
}
