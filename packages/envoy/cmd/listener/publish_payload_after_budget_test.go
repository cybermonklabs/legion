package main

import (
	"context"
	"errors"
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

// The route's budget can be spent before the route answers. An oversized message still belongs
// to the caller to fix (413): its request arrives with a context whose deadline has already
// passed, so the budget the route takes from it is spent before the route reaches its size
// check. The same spent budget on a fitting message remains the bus's 503: the transport hook
// moves the route's fake clock to the budget's end once the envelope has gone to the transport.
// Neither needs a wall-clock wait or a change to the route.
func TestThePublishRouteKeepsItsPayloadRefusalAfterItsBudgetEnds(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.payload-after-budget"
	fake := clocktest.New(time.Now())
	var spendAfterTransport bool
	var deadline time.Time
	client := setupPublishTestClient(t, bus.WithAfterPublishTransport(func(string, bool) {
		if spendAfterTransport {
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
	// Where the request's budget ends.
	type budgetEnd int
	const (
		// never leaves the budget unspent.
		never budgetEnd = iota
		// afterTransport spends it at the hook after the envelope transport.
		afterTransport
		// beforeArrival spends it before the route reads it: the request's own context has a
		// deadline that has passed.
		beforeArrival
	)
	for _, row := range []struct {
		name    string
		message string
		ends    budgetEnd
		want    int
	}{
		{"live-fitting", "a fitting message", never, http.StatusOK},
		{"spent-fitting", "a fitting message", afterTransport, http.StatusServiceUnavailable},
		{"spent-oversized", oversized, beforeArrival, http.StatusRequestEntityTooLarge},
		{"live-oversized", oversized, never, http.StatusRequestEntityTooLarge},
	} {
		t.Run(row.name, func(t *testing.T) {
			spendAfterTransport = row.ends == afterTransport
			deadline = fake.Now().Add(listenerSendRequestBudget)
			request := postJSON("/v1/messages/publish", sendBody(map[string]any{
				"topic": topic, "message": row.message,
			}))
			if row.ends == beforeArrival {
				spent, cancel := context.WithDeadline(request.Context(), time.Unix(0, 0))
				defer cancel()
				if err := spent.Err(); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("UNKNOWN: the request's context, its deadline passed, reports %v, want %v, so the route would not meet a spent budget", err, context.DeadlineExceeded)
				}
				request = request.WithContext(spent)
			}
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request)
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
