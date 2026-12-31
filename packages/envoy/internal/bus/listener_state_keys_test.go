package bus_test

import (
	"errors"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// under its durable's ledger, hand-back and standby prefixes (ListenerLedgerPrefix,
// ListenerHandBackPrefix, ListenerStandbyPrefix),
func TestEveryListenerStateKeyIsAKeyNATSTakes(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const bucket = "listener_state_keys"
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket %s: %v", bucket, err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	for _, row := range []struct{ machineID, lease, ledger, handBack, standby, renewal string }{
		{"example-host", "lease.listener-example-host", "delivery.listener-example-host.", "handback.listener-example-host.", "standby.listener-example-host.", "renewal.listener-example-host."},
		{"host.internal.example", "lease.listener-host/252Einternal/252Eexample", "delivery.listener-host/252Einternal/252Eexample.", "handback.listener-host/252Einternal/252Eexample.", "standby.listener-host/252Einternal/252Eexample.", "renewal.listener-host/252Einternal/252Eexample."},
		{"box@corp", "lease.listener-box/40corp", "delivery.listener-box/40corp.", "handback.listener-box/40corp.", "standby.listener-box/40corp.", "renewal.listener-box/40corp."},
	} {
		t.Run(row.machineID, func(t *testing.T) {
			durable := bus.ListenerDurable(row.machineID)
			lease, ledger, handBack, standby, renewal := bus.ListenerLeaseKey(row.machineID), bus.ListenerLedgerPrefix(durable), bus.ListenerHandBackPrefix(durable), bus.ListenerStandbyPrefix(durable), bus.ListenerRenewalFailurePrefix(durable)
			for _, key := range []struct{ call, got, want string }{
				{"ListenerLeaseKey", lease, row.lease},
				{"ListenerLedgerPrefix", ledger, row.ledger},
				{"ListenerHandBackPrefix", handBack, row.handBack},
				{"ListenerStandbyPrefix", standby, row.standby},
				{"ListenerRenewalFailurePrefix", renewal, row.renewal},
			} {
				if key.got != key.want {
					t.Errorf("%s of %q = %q, want %q", key.call, row.machineID, key.got, key.want)
				}
				if strings.Contains(key.got, "%") {
					t.Errorf("%s of %q = %q, which holds a '%%' nats.go refuses in a key", key.call, row.machineID, key.got)
				}
			}

			for _, key := range []string{lease, ledger + "abc123.ses_1", handBack + "7", standby + "0123456789abcdef", renewal + "0123456789abcdef0123456789abcdef"} {
				value := "value of " + key
				if _, err := kv.Put(key, []byte(value)); err != nil {
					t.Errorf("put the key %q of %q: %v", key, row.machineID, err)
					continue
				}
				entry, err := kv.Get(key)
				if err != nil {
					t.Errorf("get the key %q of %q: %v", key, row.machineID, err)
					continue
				}
				if got := string(entry.Value()); got != value {
					t.Errorf("get the key %q of %q = %q, want %q", key, row.machineID, got, value)
				}
			}
		})
	}

	t.Run("a lease key that keeps the durable's escape is refused", func(t *testing.T) {
		key := "lease." + bus.ListenerDurable("host.internal.example")
		if _, err := kv.Put(key, []byte("refused")); !errors.Is(err, natsgo.ErrInvalidKey) {
			t.Fatalf("put the key %q: %v, want %v", key, err, natsgo.ErrInvalidKey)
		}
	})
}
