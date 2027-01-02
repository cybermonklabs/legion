package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAnthropicInlineToolChangePlacement(t *testing.T) {
	const (
		user       = `{"role":"user","content":"a question"}`
		assistant  = `{"role":"assistant","content":"an answer"}`
		call       = `{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"read","input":{}}]}`
		result     = `{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"a result"}]}`
		paused     = `{"role":"assistant","content":[{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[]}]}`
		remove     = `{"role":"system","content":[{"type":"tool_removal","tool":{"type":"tool_reference","name":"read"}}]}`
		addUnknown = `{"role":"system","content":[{"type":"tool_addition","tool":{"type":"tool_reference","name":"unknown"}}]}`
		beta       = "inline-tools-2026-09-15"
	)
	for _, tc := range []struct {
		name     string
		messages []string
		betas    []string
		status   int
		code     string
	}{
		{name: "first", messages: []string{remove, user}, status: 400},
		{name: "after assistant", messages: []string{user, assistant, remove}, status: 400},
		{name: "before user", messages: []string{user, remove, user}, status: 400},
		{name: "before tool result", messages: []string{user, call, remove, result}, status: 400},
		{name: "call still open", messages: []string{user, call, user, remove}, status: 400},
		{name: "after pause", messages: []string{user, paused, remove}, status: 400},
		{name: "unknown tool", messages: []string{user, addUnknown}, status: 400, code: "tool_reference_unresolved"},
		{name: "missing beta", messages: []string{user, remove}, betas: []string{}, status: 400},
		{name: "wrong beta", messages: []string{user, remove}, betas: []string{"inline-tools-2026-09-15-extra"}, status: 400},
		{name: "after tool result", messages: []string{user, call, result, remove, assistant}, betas: []string{"another-beta", "other, " + beta}, status: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"model":"mock-model","tools":[{"name":"read"}],"messages":[` + strings.Join(tc.messages, ",") + `]}`
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			if tc.betas == nil {
				req.Header.Set("anthropic-beta", beta)
			}
			for _, v := range tc.betas {
				req.Header.Add("anthropic-beta", v)
			}
			w := httptest.NewRecorder()
			(&mock{}).ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			if tc.code != "" {
				var response struct {
					Error struct {
						Details struct {
							Code string `json:"error_code"`
						} `json:"details"`
					} `json:"error"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Error.Details.Code != tc.code {
					t.Errorf("error code %q, want %q (%v): %s", response.Error.Details.Code, tc.code, err, w.Body)
				}
			}
		})
	}
}
