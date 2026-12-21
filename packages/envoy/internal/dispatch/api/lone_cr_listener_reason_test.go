package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/lonecr"
)

func TestListenerReasonViewKeepsRetryAndPinPredicates(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name, raw, shown string
	}{
		{"ordinary", "ordinary refusal", "ordinary refusal"},
		{"lf", "first\nsecond", "first\nsecond"},
		{"crlf", "first\r\nsecond", "first\r\nsecond"},
		{"literal backslash r", `first\rsecond`, `first\rsecond`},
		{"unreachable prefix", "envoy listener: first\rsecond", "envoy listener: " + lonecr.LoneCRWords},
		{"account prefix", "envoy listener account token: first\rsecond", "envoy listener account token: " + lonecr.LoneCRWords},
		{"space sensitive no session", "no live session first\rsecond", "no live session " + lonecr.LoneCRWords},
		{"bare no session", "no live session\rfirst", "no live session: " + lonecr.LoneCRWords},
		{"tab after no session", "no live session\tfirst\rsecond", "no live session: " + lonecr.LoneCRWords},
		{"opaque", "first\rsecond", lonecr.LoneCRWords},
		{"answered is not a retry prefix", "envoy listener answered: first\rsecond", lonecr.LoneCRWords},
		{"mixed", "envoy listener: first\r\nsecond\rthird", "envoy listener: " + lonecr.LoneCRWords},
	} {
		t.Run(form.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
					t.Error("projection changed the listener request")
				}
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": form.raw})
			}))
			defer listener.Close()
			_, _, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL})
			_, err := deps.Envoy.Send(t.Context(), envoy.SendInput{TargetSession: "target", IdempotencyKey: "reason-projection"})
			if err == nil || err.Error() != form.shown {
				t.Fatal("NewDeps did not install the qualified listener reason view")
			}
			shown := deliveryErrorText(err)
			if shown != form.shown || retryableDeliveryFailure(shown) != retryableDeliveryFailure(form.raw) {
				t.Fatal("projection changed the live or recorded-text retry predicate")
			}
			before := resolvedMention("session:target", "steer", deliveryTarget{sessionID: "target", resolveError: form.raw})
			after := resolvedMention("session:target", "steer", deliveryTarget{sessionID: "target", resolveError: shown})
			if (before.SessionID == nil) != (after.SessionID == nil) || before.attemptSessionID != after.attemptSessionID {
				t.Fatal("projection changed the session pin or its exact identity")
			}
		})
	}
}
