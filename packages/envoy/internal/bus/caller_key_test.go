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

func TestAProgramsKeyMeetsNoOtherMessagesKey(t *testing.T) {
	t.Parallel()
	const (
		lane = "notifications.team.program."
		uuid = "3f2a9c1e-5b7d-4e8f-9a0b-1c2d3e4f5a6b"
	)
	envelope := func(source, topic, key string) contracts.Envelope {
		return contracts.Envelope{Source: source, Topic: topic, DedupeKey: key, SourceEventID: uuid, PayloadSummary: "summary", Payload: `{"a":1}`}
	}
	own := func(key string) contracts.Envelope { return envelope("program", lane+"deploys", key) }
	for _, row := range []struct {
		name           string
		program, other contracts.Envelope
	}{
		{"Dispatch's event", own("dispatch-4711"), envelope("dispatch", "notifications.dispatch.issue.INFRA.INFRA-1.updated", "dispatch-4711")},
		{"GitHub's delivery", own("github." + uuid), envelope("github", "notifications.github.acme.widgets.push", "github."+uuid)},
		{"Slack's delivery", own("slack." + uuid), envelope("slack", "notifications.slack.T1.C1.message", "slack."+uuid)},
		{"a daemon's outbox row with the same text", own("legion-outbox:17"), envelope("agent", "notifications.role.reviewer", "legion-outbox:17")},
		{"a daemon's update ask", own("legion-update-ask:7"), envelope("agent", "notifications.role.reviewer", "legion-update-ask:7")},
		{"a daemon's own source", own("legion-daemon.k"), envelope("legion-daemon", "notifications.envoy.github_rate._app.1", "legion-daemon.k")},
		{"an agent's publish", own("publish." + uuid), envelope("agent", "notifications.team.linux-owners", "publish."+uuid)},
		{"an agent's send", own("agent.ses_a." + uuid), envelope("agent", "notifications.agent.ses_b", "agent.ses_a."+uuid)},
		{"an agent under a program's own base", own("k"), envelope("agent", "notifications.team.linux-owners", bus.MsgIDKey(own("k")).String())},
		{"another program under the same key", own("k"), envelope("program", lane+"backups", "k")},
		{"another program whose topic ends where this key begins", envelope("program", lane+"a", "b:c"), envelope("program", lane+"a:b", "c")},
		{"another program whose topic holds this topic", envelope("program", lane+"a", "b.c"), envelope("program", lane+"a.b", "c")},
	} {
		if program, other := bus.MsgIDKey(row.program), bus.MsgIDKey(row.other); program == other {
			t.Errorf("%s: MsgIDKey gives it and the program's message one base %q", row.name, program)
		}
	}
	again := own("k")
	again.EventID, again.PayloadSummary = "another-event-id", "other"
	if bus.MsgIDKey(own("k")) != bus.MsgIDKey(again) {
		t.Errorf("MsgIDKey gives a program's repeat under one key and topic another base")
	}
}
