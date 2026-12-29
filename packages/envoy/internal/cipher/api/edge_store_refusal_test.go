package api_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
)

func TestALoginHintTheStoreCannotHoldIsRefusedNotAServerError(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t, ciphertest.WithEdge())
	for _, hint := range []string{"nul@outside.example\x00", "a\x00@outside.example"} {
		status, body := postEdge(t, rig.EdgeURL, "/v1/oauth/device_authorization", edgeDeviceForm(t, rig.EdgeURL, hint),
			map[string]string{"X-Forwarded-For": forwardedFor("", "203.0.113.90")})
		if status != http.StatusBadRequest || body["code"] != "REQUEST_INVALID" {
			t.Errorf("an edge login naming %q = %d %v, want 400 REQUEST_INVALID", hint, status, body)
		}
		status, body = postEdge(t, rig.URL, "/v1/oauth/device_authorization", edgeDeviceForm(t, rig.URL, hint), nil)
		if status != http.StatusBadRequest || body["code"] != "REQUEST_INVALID" {
			t.Errorf("a login on the broker's own address naming %q = %d %v, want 400 REQUEST_INVALID", hint, status, body)
		}
	}
	if rows := loginRows(t, rig); rows != 0 {
		t.Fatalf("the refused logins wrote %d rows, want none", rows)
	}
}
