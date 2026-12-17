package entitlement_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheReceiverOverHTTP: mounted on a server, the receiver answers a push Google sends 200,
// refuses a method other than POST with 405 and a body that is no activity with 400, refuses a
// body past a mebibyte with 413, and reads nothing for any of the three. The oversized body goes
// to the handler itself: a server that answers before it has read a body may reset the
// connection under a client still writing it.
func TestTheReceiverOverHTTP(t *testing.T) {
	t.Parallel()
	r := start(t, fixtureGoogle(t))
	server := httptest.NewServer(http.HandlerFunc(r.view.Receive))
	t.Cleanup(server.Close)
	skip := len(r.google.received())
	send := func(method string, body []byte) int {
		t.Helper()
		request, err := http.NewRequestWithContext(testwait.Context(t), method, server.URL, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Goog-Channel-Token", channelToken)
		request.Header.Set("X-Goog-Resource-State", "exists")
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		_ = response.Body.Close()
		return response.StatusCode
	}
	remove := fixture(t, "push/admin-remove-group-member.json")
	if status := send(http.MethodGet, nil); status != http.StatusMethodNotAllowed {
		t.Errorf("a GET was answered %d, want 405", status)
	}
	if status := r.push(channelToken, "exists", append(bytes.Repeat([]byte(" "), 1<<20), remove...)); status != http.StatusRequestEntityTooLarge {
		t.Errorf("a body past a mebibyte was answered %d, want 413", status)
	}
	if status := send(http.MethodPost, []byte("not an activity")); status != http.StatusBadRequest {
		t.Errorf("a body that is no activity was answered %d, want 400", status)
	}
	if status := send(http.MethodPost, fixture(t, "push/groups-enterprise-add-member.json")); status != http.StatusOK {
		t.Fatalf("a push naming engineering@ was answered %d, want 200", status)
	}
	testwait.Until(t, "engineering@ to be read again", func() (int, bool) {
		n := len(r.google.membershipReads(t, skip, engineering))
		return n, n > 0
	})
	if reads := r.google.membershipReads(t, skip, trial); len(reads) != 0 {
		t.Fatalf("a refused push read trial@ %d times, want none", len(reads))
	}
}
