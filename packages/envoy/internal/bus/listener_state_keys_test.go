package bus_test

import (
	"errors"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Every key of the listener state bucket, a machine's lease key (ListenerLeaseKey) and the keys
// under its durable's ledger, hand-back and standby prefixes (ListenerLedgerPrefix,
// ListenerHandBackPrefix, ListenerStandbyPrefix),
// is a key nats.go takes, whatever the machine id. A durable writes each dot of a dotted id as
// %2E (ListenerDurable), and nats.go refuses a key holding a '%', so the bucket's spelling writes
// that '%' as /25, and the dot's escape is /252E there: a token that kept the '%' would leave a
// machine whose id is a fully qualified host name unable to write or read its lease, its ledger or
// its hand-back marks. A plain id's keys keep its durable as it is, and an id with an '@', which
// the durable keeps, has it written as /40. Each full key is put into a bucket and read back, and
// the dotted id's durable put as a lease key with its '%' as it is, which nats.go must refuse, is
// the control that the key check this test rests on is live.
func TestEveryListenerStateKeyIsAKeyNATSTakes(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const bucket = "listener_state_keys"
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket %s: %v", bucket, err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	for _, row := range []struct{ machineID, lease, ledger, handBack, standby string }{
		{"example-host", "lease.listener-example-host", "delivery.listener-example-host.", "handback.listener-example-host.", "standby.listener-example-host."},
		{"host.internal.example", "lease.listener-host/252Einternal/252Eexample", "delivery.listener-host/252Einternal/252Eexample.", "handback.listener-host/252Einternal/252Eexample.", "standby.listener-host/252Einternal/252Eexample."},
		{"box@corp", "lease.listener-box/40corp", "delivery.listener-box/40corp.", "handback.listener-box/40corp.", "standby.listener-box/40corp."},
	} {
		t.Run(row.machineID, func(t *testing.T) {
			durable := bus.ListenerDurable(row.machineID)
			lease, ledger, handBack, standby := bus.ListenerLeaseKey(row.machineID), bus.ListenerLedgerPrefix(durable), bus.ListenerHandBackPrefix(durable), bus.ListenerStandbyPrefix(durable)
			for _, key := range []struct{ call, got, want string }{
				{"ListenerLeaseKey", lease, row.lease},
				{"ListenerLedgerPrefix", ledger, row.ledger},
				{"ListenerHandBackPrefix", handBack, row.handBack},
				{"ListenerStandbyPrefix", standby, row.standby},
			} {
				if key.got != key.want {
					t.Errorf("%s of %q = %q, want %q", key.call, row.machineID, key.got, key.want)
				}
				if strings.Contains(key.got, "%") {
					t.Errorf("%s of %q = %q, which holds a '%%' nats.go refuses in a key", key.call, row.machineID, key.got)
				}
			}

			for _, key := range []string{lease, ledger + "abc123.ses_1", handBack + "7", standby + "0123456789abcdef"} {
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
