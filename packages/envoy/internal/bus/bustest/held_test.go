//go:build unix

package bustest_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// natsGosDefaultTimeout is nats.go's own default timeout of a jetstream handle opened with no
// option (jetstream.New's defaultAPITimeout, nats.go v1.55.0 jetstream.go:481), which nats.go does
// not export, and which the bus replaces with the owning client's request wait on every handle it
// opens (bus's jetStreamOptions).
const natsGosDefaultTimeout = 5 * time.Second

// A held client (HeldClient) gives each jetstream handle the bus opens on its connection the time
// left to the test's give-up as the bound of a request whose context names no deadline
// (bus.WithJetStreamDefaultTimeout), a write's acknowledgement among them, read when the client is
// made; a client made with no option of the test's (Client) keeps its own request wait
// (bus.RequestTimeout), as every deployed client does. Under -timeout 0 the held client keeps that
// wait too. The row reads the bound off each handle's jetstream context, so it waits out neither.
func TestAHeldClientsHandlesWaitToTheGiveUpAndAPlainClientsItsRequestWait(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	end, bounded := testwait.GiveUpAt(t)
	for _, row := range []struct {
		name   string
		bucket string
		client func(t *testing.T) *bus.Client
		held   bool
	}{
		{name: "a held client", bucket: "held_client", client: func(t *testing.T) *bus.Client { return bustest.HeldClient(t, uri) }, held: true},
		{name: "a client with no option of the test's", bucket: "plain_client", client: func(t *testing.T) *bus.Client { return bustest.Client(t, uri) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before := time.Until(end)
			client := row.client(t)
			after := time.Until(end)
			kv, err := bus.EnsureKeyValue(testwait.Context(t), client.Connection(), client.JS(), &natsgo.KeyValueConfig{Bucket: row.bucket, Storage: natsgo.MemoryStorage})
			if err != nil {
				t.Fatalf("open the bucket: %v", err)
			}
			got := kv.Streams().Options().DefaultTimeout
			if bus.RequestTimeout == natsGosDefaultTimeout {
				t.Fatalf("control: the client's request wait is nats.go's own %s, so no row here can tell the bus's default from nats.go's", natsGosDefaultTimeout)
			}
			if !row.held || !bounded {
				if got != bus.RequestTimeout {
					t.Fatalf("the handle's jetstream default timeout = %s, want the client's request wait %s", got, bus.RequestTimeout)
				}
				return
			}
			if got > before || got < after {
				t.Fatalf("the handle's jetstream default timeout = %s, want the time left to the give-up when the client was made, between %s and %s", got, after, before)
			}
		})
	}
}
