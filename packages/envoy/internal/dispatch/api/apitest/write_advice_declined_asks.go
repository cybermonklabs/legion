//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func DeclinedAsksOf(t *testing.T, what, responseBody string) ([]displaymodel.AdviceDeclinedAsk, bool) {
	t.Helper()
	raw, carried := RawAdviceFields(t, what, responseBody)["declined_asks"]
	if !carried {
		return nil, false
	}
	var items []displaymodel.AdviceDeclinedAsk
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("decode %s declined_asks: %v body=%s", what, err, responseBody)
	}
	return items, true
}

func RequireNamesTheDeclinedAsk(t *testing.T, what, responseBody string, want displaymodel.AdviceDeclinedAsk) {
	t.Helper()
	items, carried := DeclinedAsksOf(t, what, responseBody)
	if !carried {
		t.Fatalf("%s carried no declined_asks: %s", what, responseBody)
	}
	if len(items) != 1 || items[0] != want {
		t.Fatalf("%s declined_asks = %#v, want the one declined ask %#v", what, items, want)
	}
}

func DeclineTheAsk(t *testing.T, handler http.Handler, askID, note string) {
	t.Helper()
	declined := DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/decline", map[string]any{
		"note": note,
	}, "alice")
	if declined.Code != http.StatusOK {
		t.Fatalf("decline ask %s: status=%d body=%s", askID, declined.Code, declined.Body.String())
	}
}
