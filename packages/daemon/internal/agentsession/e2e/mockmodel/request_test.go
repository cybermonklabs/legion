package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMockRejectsUnpairedToolCall(t *testing.T) {
	const call = `{"type":"tool_use","name":"read","id":"toolu_one","input":{}}`
	const history = `{"model":"test","messages":[{"role":"user","content":"run"},{"role":"assistant","content":[` + call + `]}REPLY]}`
	for _, tc := range []struct {
		reply  string
		status int
	}{
		{"", http.StatusBadRequest},
		{`,{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_one","content":"done"}]}`, http.StatusOK},
	} {
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(strings.Replace(history, "REPLY", tc.reply, 1)))
		w := httptest.NewRecorder()
		(&mock{}).ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("mock returned %d, want %d: %s", w.Code, tc.status, w.Body.String())
		}
	}
}

func TestMockNegotiatesOnlyInlineToolChanges(t *testing.T) {
	const (
		beta      = "inline-tools-2026-09-15"
		user      = `{"role":"user","content":"run"}`
		assistant = `{"role":"assistant","content":"done"}`
		remove    = `{"type":"tool_removal","tool":{"type":"tool_reference","name":"read"}}`
		add       = `{"type":"tool_addition","tool":{"type":"tool_reference","name":"read"}}`
		change    = `{"role":"system","content":[` + remove + `]}`
		call      = `{"role":"assistant","content":[{"type":"tool_use","name":"read","id":"toolu_one","input":{}}]}`
		result    = `{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_one","content":"done"}]}`
	)
	for _, tc := range []struct {
		name, beta, messages string
		status               int
	}{
		{"negotiated", "other-beta, " + beta, user + "," + change, http.StatusOK},
		{"between turns and after tool results", beta, user + "," + change + "," + call + "," + result +
			`,{"role":"system","content":[` + add + `]},` + assistant, http.StatusOK},
		{"missing beta", "", user + "," + change, http.StatusBadRequest},
		{"not the exact beta", beta + "-other", user + "," + change, http.StatusBadRequest},
		{"not a tool change", beta, user + `,{"role":"system","content":[` + remove + `,{"type":"text","text":"directive"}]}`, http.StatusBadRequest},
		{"not a tool reference", beta, user + `,{"role":"system","content":[{"type":"tool_removal","tool":{"type":"tool_reference"}}]}`, http.StatusBadRequest},
		{"before a tool result", beta, user + "," + call + "," + change + "," + result, http.StatusBadRequest},
		{"unpaired call after a valid change", beta, user + "," + change + "," + call, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"model":"test","tools":[{"name":"read","input_schema":{"type":"object"}}],"messages":[` + tc.messages + `]}`
			r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			if tc.beta != "" {
				r.Header.Add("anthropic-beta", "first-beta")
				r.Header.Add("anthropic-beta", tc.beta)
			}
			w := httptest.NewRecorder()
			(&mock{}).ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("mock returned %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
		})
	}
}
