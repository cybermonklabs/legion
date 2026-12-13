//go:build testhooks

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The route can spend its budget before entering the envelope transport. An oversized message
// still belongs to the caller to fix (413); the same spent budget on a fitting message remains
// the bus's 503. The transport hook spends the budget without wall-clock waits or route changes.
func TestThePublishRouteKeepsItsPayloadRefusalAfterItsBudgetEnds(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.payload-after-budget"
	fake := clocktest.New(time.Now())
	var spend bool
	var deadline time.Time
	client := setupPublishTestClient(t, bus.WithAfterPublishTransport(func(string, bool) {
		if spend {
			fake.Set(deadline)
		}
	}))
	state := budgetRouteDeps(t, client, fake)
	handler := publishHandler(state, logging.New("test"))
	info, err := client.JS().StreamInfo(bus.Stream, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the initial stream: %v", err)
	}
	sequence := info.State.LastSeq
	limit := client.Connection().MaxPayload()
	oversized := strings.Repeat("m", int(limit)+1)
	for _, row := range []struct {
		name    string
		message string
		spend   bool
		want    int
	}{
		{"live-fitting", "a fitting message", false, http.StatusOK},
		{"spent-fitting", "a fitting message", true, http.StatusServiceUnavailable},
		{"spent-oversized", oversized, true, http.StatusRequestEntityTooLarge},
		{"live-oversized", oversized, false, http.StatusRequestEntityTooLarge},
	} {
		t.Run(row.name, func(t *testing.T) {
			spend = row.spend
			deadline = fake.Now().Add(listenerSendRequestBudget)
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, postJSON("/v1/messages/publish", sendBody(map[string]any{
				"topic": topic, "message": row.message,
			})))
			if answer.Code != row.want {
				t.Fatalf("status = %d, want %d; body = %.300s", answer.Code, row.want, answer.Body.String())
			}
			switch row.want {
			case http.StatusServiceUnavailable:
				wantWriteBusUnanswered(t, "fitting publish after its budget", answer)
			case http.StatusRequestEntityTooLarge:
				if want := fmt.Sprintf("max payload of %d bytes", limit); !strings.Contains(answer.Body.String(), want) {
					t.Fatalf("size refusal = %.300s, want %q", answer.Body.String(), want)
				}
				if retry := answer.Header().Get("Retry-After"); retry != "" {
					t.Fatalf("size refusal has Retry-After %q, want none", retry)
				}
			}

			// The marker's acknowledgement orders any publish made by the route before it. Its
			// sequence advances only for the live fitting request and for these markers.
			if row.want == http.StatusOK {
				sequence++
			}
			marker, err := client.JS().Publish(topic, []byte("marker:"+row.name), nats.Context(testwait.Context(t)))
			if err != nil {
				t.Fatalf("store the ordered marker: %v", err)
			}
			sequence++
			if marker.Sequence != sequence {
				t.Fatalf("marker stored at %d, want %d; the route published behind a refusal", marker.Sequence, sequence)
			}
		})
	}
}
