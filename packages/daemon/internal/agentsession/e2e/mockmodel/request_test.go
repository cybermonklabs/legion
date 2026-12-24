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
