package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestReplayTheListenerModelsCalls plays the calls of testdata/model-conformance-calls.json through
// the listener's routes and logs each answer with the rows it left, for
// packages/envoy-client/test/conformance/compare.py to hold against the TypeScript model's.
func TestReplayTheListenerModelsCalls(t *testing.T) {
	var scenarios []struct {
		Name     string
		Sessions []string
		Steps    []struct {
			Method, Path string
			Body         json.RawMessage
		}
	}
	calls, err := os.ReadFile("testdata/model-conformance-calls.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(calls, &scenarios); err != nil {
		t.Fatal(err)
	}
	warm, _, clock := stillRouteListeners(t)
	startListenerDelivery(t, warm)
	mux := http.NewServeMux()
	registerV1Routes(mux, warm, rigMachineID, listenerRigLogger(t, "replayed listener"))
	for _, scenario := range scenarios {
		for index, step := range scenario.Steps {
			clock.Advance(time.Millisecond)
			request := httptest.NewRequestWithContext(testwait.Context(t), step.Method, step.Path, strings.NewReader(string(step.Body)))
			request.Host = "127.0.0.1:9020"
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, request)
			rows := map[string][]string{}
			for _, sessionID := range scenario.Sessions {
				row, err := warm.registry.Get(testwait.Context(t), sessionID)
				if errors.Is(err, nats.ErrKeyNotFound) {
					continue
				}
				if err != nil {
					t.Fatalf("read the row of %s: %v", sessionID, err)
				}
				rows[sessionID] = row.Topics
			}
			line, err := json.Marshal(map[string]any{"scenario": scenario.Name, "step": index, "status": recorder.Code, "body": strings.TrimSpace(recorder.Body.String()), "rows": rows})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("REPLAY %s", line)
		}
	}
}
