package bus

import (
	"strings"
	"testing"
)

func TestAClosedStopEndsRecoveryWithoutLeavingItsStopAdapter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		stopClosed bool
	}{
		{name: "stop closed", stopClosed: true},
		{name: "already healthy with stop open"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var client *Client
			if row.stopClosed {
				stop := make(chan struct{})
				close(stop)
				client = &Client{stopCh: stop}
			} else {
				client = sharedServerClient(t)
				if !client.subscriptionsHealthy() || client.hooksDue() {
					t.Fatal("the connected client is not already healthy")
				}
			}
			stranded := stopAdaptersLeftBy(t, "recovery", client.recoverUntilHealthy)
			if !row.stopClosed && client.stopped() {
				t.Fatal("the client's stop closed before its recovery's adapter was checked")
			}
			if len(stranded) != 0 {
				t.Fatalf("recovery returned with a stranded stop adapter:\n%s", strings.Join(stranded, "\n"))
			}
		})
	}
}
