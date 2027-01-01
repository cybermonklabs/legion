package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/nats-io/nats.go"
)

func TestAFullStreamIsAnsweredAsFullNotAsABusThatDidNotAnswer(t *testing.T) {
	t.Parallel()
	subject := contracts.RoleTopicPrefix + "reviewer"
	full := fmt.Errorf("%w: %w", bus.ErrStreamFull,
		&nats.APIError{Code: http.StatusServiceUnavailable, ErrorCode: 10077, Description: "maximum bytes exceeded"})

	for _, route := range []struct {
		name    string
		line    string
		laneKey string
		lane    string
	}{
		{"publish", "listener publish", "topic", subject},
		{"send", "listener send", "target_session", "ses_full_target"},
	} {
		for _, failure := range []struct {
			name string
			err  error
		}{
			{"the publish refused", full},
		} {
			t.Run(route.name+"/"+failure.name, func(t *testing.T) {
				recorder, record := serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc {
					return func(w http.ResponseWriter, r *http.Request) {
						rec := &requestRecord{logger: logger, line: route.line, laneKey: route.laneKey, lane: route.lane}
						rec.refuseBusUnavailable(w, failure.err)
					}
				}, postJSON("/v1/messages/publish", "{}"))
				if recorder.Code != http.StatusServiceUnavailable {
					t.Fatalf("status = %d, want 503: a full stream takes the retry once it has room; body = %s", recorder.Code, recorder.Body.String())
				}
				if got := recorder.Header().Get("Retry-After"); got == "" {
					t.Fatalf("Retry-After is unset, want one: the same send is taken once the stream has room")
				}
				var refusal listenerwire.APIError
				if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
					t.Fatalf("decode the refusal %s: %v", recorder.Body.String(), err)
				}
				if strings.HasPrefix(refusal.Error, busUnansweredPrefix) {
					t.Fatalf("the refusal reads %q: it says the bus did not answer, but the bus answered that the stream is full", refusal.Error)
				}
				if !strings.HasPrefix(refusal.Error, streamFullPrefix) {
					t.Fatalf("the refusal reads %q, want it to open with %q", refusal.Error, streamFullPrefix)
				}
				if !strings.Contains(refusal.Error, bus.ErrStreamFull.Error()) {
					t.Fatalf("the refusal reads %q, want it to name %q", refusal.Error, bus.ErrStreamFull)
				}
				if refusal.Code != listenerwire.CodeStreamFull {
					t.Fatalf("the refusal's code is %q, want %q: a client tells a full stream from a bus that did not answer by its code", refusal.Code, listenerwire.CodeStreamFull)
				}
				if record["outcome"] != "stream_full" {
					t.Fatalf("the request record's outcome is %v, want stream_full: a full stream answered, and bus_unavailable reads as a bus that did not answer; record = %v", record["outcome"], record)
				}
			})
		}
	}
}
