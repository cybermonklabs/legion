package api

import (
	"net/http"
	"testing"
)

func TestAskHandoverRoutesKeepTheNonceOutOfTheResponseCache(t *testing.T) {
	wanted := map[string]bool{
		"/api/v2/ask-handovers":        false,
		"/api/v2/ask-handovers/redeem": false,
	}
	for _, route := range (&server{}).routes() {
		if _, wantedRoute := wanted[route.Pattern]; wantedRoute && route.Method == http.MethodPost && route.Version == apiV2 {
			wanted[route.Pattern] = true
			if route.Pattern == "/api/v2/ask-handovers" && !route.AnswerHoldsSecret {
				t.Error("the nonce response would enter the keyed response cache")
			}
		}
	}
	for path, found := range wanted {
		if !found {
			t.Errorf("POST %s is not mounted", path)
		}
	}
}
