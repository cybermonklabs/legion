package cipher

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/oauth2call/oauth2calltest"
)

// The box print test of this package's holders (oauth2calltest.PrintTest): each holds the probe in
// every box field, and its twins have the same shape with the probe as a string there.
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	type apiErrorTwin = struct {
		Status  int
		Code    string
		Message string
		said    string
	}
	type apiErrorExported = struct {
		Status  int
		Code    string
		Message string
		Said    string
	}
	outage := &APIError{Status: 503, said: oauth2calltest.Said(oauth2calltest.Words)}
	gate := routeGate{until: time.Unix(1762560000, 0).UTC(), outage: outage}
	client := &Client{URL: "http://broker.example", gates: map[string]routeGate{"/v1/pod-sessions": gate}}
	for _, h := range []oauth2calltest.Holder{
		{
			Name:     "cipher.APIError",
			Kind:     "struct",
			Boxed:    APIError{said: oauth2calltest.Said(oauth2calltest.Words)},
			Same:     apiErrorTwin{said: oauth2calltest.Words},
			Exported: apiErrorExported{Said: oauth2calltest.Words},
		},
		// The rest hold the broker's refusal only behind a pointer below their top level, which no
		// printer follows, so their rows use their kind's own twins.
		{Name: "cipher.routeGate", Kind: "struct", Boxed: gate},
		{Name: "cipher.notBeforeError", Kind: "error", Boxed: &notBeforeError{method: "POST", path: "/v1/pod-sessions", left: time.Second, outage: outage}},
		{Name: "cipher.Client", Kind: "pointer", Boxed: client},
		{Name: "cipher.podSessionKeeper", Kind: "pointer", Boxed: &podSessionKeeper{client: client}},
	} {
		t.Run(h.Name, func(t *testing.T) { oauth2calltest.PrintTest(t, h) })
	}
}
