package bus_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func TestMsgIDKeyScopesEveryKeyNoPublisherOwns(t *testing.T) {
	t.Parallel()
	const callerPrefix = "envoy.caller."
	envelope := func(source, key, sourceEventID string) contracts.Envelope {
		return contracts.Envelope{Source: source, DedupeKey: key, SourceEventID: sourceEventID, PayloadSummary: "summary", Payload: `{"a":1}`}
	}

	for _, row := range []struct {
		name string
		item contracts.Envelope
	}{
		{"dispatch's event key", envelope("dispatch", "dispatch-7", "")},
		{"github's delivery key", envelope("github", "github.d-1", "d-1")},
		{"the legion daemon's own source", envelope("legion-daemon", "legion-daemon.k", "")},
		{"slack's delivery key", envelope("slack", "slack.s-1", "s-1")},
		{"the daemon's update ask key", envelope("agent", "legion-update-ask:tok:5:1700000000000000", "")},
		{"the daemon's answer key", envelope("agent", "legion-answer:00ff", "")},
		{"the forward of the daemon's update ask key", envelope("agent", "envoy.role.forward.legion-update-ask:tok:5:1700000000000000", "")},
	} {
		if got := bus.MsgIDKey(row.item).String(); got != row.item.DedupeKey {
			t.Errorf("%s: MsgIDKey(%q from %s) = %q, want the key itself", row.name, row.item.DedupeKey, row.item.Source, got)
		}
	}

	for _, row := range []struct {
		name string
		item contracts.Envelope
	}{
		{"slack key naming another delivery", envelope("slack", "slack.s-1", "s-2")},
		{"agent under dispatch's event key", envelope("agent", "dispatch-7", "")},
		{"envoy under dispatch's event key", envelope("envoy", "dispatch-7", "")},
		{"human under dispatch's event key", envelope("human", "dispatch-7", "")},
		{"agent under dispatch's forward key", envelope("agent", "envoy.role.forward.dispatch-7", "")},
		{"agent under a holder's send key", envelope("agent", "agent.holder.k", "")},
		{"agent under a key already scoped", envelope("agent", "envoy.caller.dispatch-7", "")},
		{"agent under a minted publish key", envelope("agent", "publish.0b1c8c62-5a8e-4f0c-9b1e-4b6e1f0a9d21", "")},
		{"agent under a minted takeover key", envelope("agent", "agent.takeover.0123456789abcdef0123456789abcdef", "")},
	} {
		got := bus.MsgIDKey(row.item).String()
		if want := callerPrefix + row.item.DedupeKey; got != want {
			t.Errorf("%s: MsgIDKey(%q from %s) = %q, want %q", row.name, row.item.DedupeKey, row.item.Source, got, want)
		}
		dispatchs := row.item
		dispatchs.Source = "dispatch"
		dispatchs.SourceEventID = ""
		if bus.MsgIDKey(dispatchs).String() == got {
			t.Errorf("%s: MsgIDKey gives the caller's %q the base of Dispatch's message under the same key", row.name, row.item.DedupeKey)
		}
	}

	outbox := envelope("agent", "legion-outbox:5:1700000000000000", "")
	outboxBase := bus.MsgIDKey(outbox).String()
	if !strings.HasPrefix(outboxBase, outbox.DedupeKey+"#") {
		t.Errorf("MsgIDKey(%q) = %q, want the key, # and a digest of its text", outbox.DedupeKey, outboxBase)
	}
	otherText := outbox
	otherText.PayloadSummary = "other"
	if bus.MsgIDKey(otherText).String() == outboxBase {
		t.Errorf("MsgIDKey gives two notices under %q with other text one base %q", outbox.DedupeKey, outboxBase)
	}
}
