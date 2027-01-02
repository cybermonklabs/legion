package bustest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ServeHistoricalMailFloor connects a client to uri that answers Dispatch's historical mailbox
// floor request, as a cluster listener does, until the test ends.
func ServeHistoricalMailFloor(t testing.TB, uri string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client := Client(t, uri, options...)
	sub, err := client.ServeHistoricalMailFloor(t.Context())
	if err != nil {
		t.Fatalf("serve the historical mailbox floor: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the historical mailbox floor subscription: %v", err)
	}
	return client
}
