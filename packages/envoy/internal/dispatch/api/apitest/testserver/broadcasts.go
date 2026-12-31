//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func AwaitBroadcastDeliveries(t *testing.T, handler http.Handler, id string) apitest.BroadcastResponse {
	t.Helper()
	RelayBesideServing(t, handler)
	return testwait.Until(t, "every recipient of the broadcast to hold a settled attempt (the broadcast last read)", func() (apitest.BroadcastResponse, bool) {
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/broadcasts/"+id, nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read broadcast: status=%d body=%s", read.Code, read.Body.String())
		}
		stored := apitest.DecodeBody[apitest.BroadcastResponse](t, read)
		settled := len(stored.Recipients) > 0
		for _, recipient := range stored.Recipients {
			if len(recipient.Message.Deliveries) == 0 || recipient.Message.Deliveries[0].State == "pending" {
				settled = false
			}
		}
		return stored, settled
	})
}
