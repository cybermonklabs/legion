package bus_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheReadOfAKeptCopyTellsACopyThatReachesNobodyFromOneThatIsGone(t *testing.T) {
	t.Parallel()
	const role = "kept-read-lead"
	client := keptClient(t)
	item := keptEnvelope(role, "evt_kept_read")
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	stores := func(t *testing.T, subject string) uint64 {
		t.Helper()
		ack, err := client.JS().Publish(subject, data, natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		return ack.Sequence
	}
	for _, row := range []struct {
		name, subject string
		reaches       bool
	}{
		{"on the role's lane", bus.KeptRoleSubject(role), true},
		{"on a keep-time lane of the role", bus.KeptRoleForSubject(time.Hour, role), true},
		{"on another role's lane", bus.KeptRoleSubject(role + "-other"), false},
		{"on a session's subject", contracts.LegacyAgentSubject("ses_kept_read_holder"), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			seq := stores(t, row.subject)
			kept, err := client.KeptCopyAt(testwait.Context(t), role, seq)
			if err != nil || kept.Stored.Sequence != seq || kept.Stored.Subject != row.subject {
				t.Fatalf("the read at %d = %+v, %v; want the message on %s", seq, kept, err, row.subject)
			}
			if (kept.Refused == nil) != row.reaches || row.reaches && kept.Item.EventID != item.EventID {
				t.Fatalf("the read at %d answers the copy of %q, refused %v; want it to reach the role: %t", seq, kept.Item.EventID, kept.Refused, row.reaches)
			}
		})
	}
	removed := stores(t, bus.KeptRoleSubject(role))
	if err := client.JS().DeleteMsg(bus.Stream, removed, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("remove the copy at %d: %v", removed, err)
	}
	for name, seq := range map[string]uint64{"no sequence": 0, "a removed copy": removed, "a sequence past the stream's end": removed + 1} {
		if kept, err := client.KeptCopyAt(testwait.Context(t), role, seq); !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Errorf("the read of %s, at %d = %+v, %v; want nats.ErrMsgNotFound", name, seq, kept, err)
		}
	}
}
