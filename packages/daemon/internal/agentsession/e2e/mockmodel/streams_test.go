package main

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStreamFollowsGatewayCapture(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ fixture, endpoint, request string }{
		{"anthropic-stream.sse", "/v1/messages", `{"model":"mock-model","stream":true,"messages":[{"role":"user","content":"record the word"}]}`},
		{"openai-responses-stream.sse", "/v1/responses", `{"model":"mock-model","stream":true,"input":"record the word"}`},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			upstream, err := os.ReadFile(filepath.Join("testdata", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			m := mock{scenario: Scenario{Default: []Step{{Text: "Ready", Calls: []Call{{Name: "record_word", Input: map[string]any{"word": "hello"}}}}}}}
			w := httptest.NewRecorder()
			m.ServeHTTP(w, httptest.NewRequest(http.MethodPost, tc.endpoint, strings.NewReader(tc.request)))
			if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" {
				t.Fatalf("%s: status %d, headers %v: %s", tc.endpoint, w.Code, w.Header(), w.Body)
			}
			want, got := streamEvents(t, string(upstream)), streamEvents(t, w.Body.String())
			if !slices.Equal(got, want) {
				t.Errorf("%s stream event sequence was %v; capture has %v", tc.endpoint, got, want)
			}
		})
	}
}

// Chunk size and keepalives vary with transport, unlike the order in which a provider opens and
// closes a message, content block, or tool call.
func streamEvents(t *testing.T, stream string) []string {
	t.Helper()
	var kinds []string
	lines := bufio.NewScanner(strings.NewReader(stream))
	for lines.Scan() {
		payload, ok := strings.CutPrefix(lines.Text(), "data: ")
		if !ok {
			continue
		}
		kind := payload
		if payload != "[DONE]" {
			var ev struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal([]byte(payload), &ev); err != nil || ev.Type == "" {
				t.Fatalf("bad stream frame %s: %v", payload, err)
			}
			kind = ev.Type
		}
		if kind != "ping" && (len(kinds) == 0 || kinds[len(kinds)-1] != kind) {
			kinds = append(kinds, kind)
		}
	}
	if err := lines.Err(); err != nil || len(kinds) == 0 {
		t.Fatalf("stream did not have a frame: %v", err)
	}
	return kinds
}
