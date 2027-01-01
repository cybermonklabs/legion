package eventline_test

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

var kinds = []struct {
	name  string
	write func()
	event string
	keys  map[string]any
}{
	{
		name: "one message's delivery",
		write: func() {
			eventline.NewDelivery(42, "notifications.agent.INFRA.ses_a", eventline.RecipientSession, "ses_a", eventline.DeliveryReceived, 1).Write()
		},
		event: "envoy.delivery",
		keys: map[string]any{
			"stream_seq": 42.0, "subject_family": "agent", "recipient_kind": "session", "recipient": "ses_a",
			"outcome": "received", "delivery_count": 1.0,
		},
	},
	{
		name: "one message's expiry",
		write: func() {
			eventline.NewDelivery(43, "notifications.envoy.kept.role.legion-infra-tester", eventline.RecipientRole, "legion-infra-tester", eventline.ExpiredKeptHour, 2).Write()
		},
		event: "envoy.delivery",
		keys: map[string]any{
			"stream_seq": 43.0, "subject_family": "envoy_kept", "recipient_kind": "role", "recipient": "legion-infra-tester",
			"outcome": "expired", "reason": "kept_hour", "delivery_count": 2.0,
		},
	},
	{
		name:  "many messages' delivery",
		write: func() { eventline.NewDeliveries("ses_b", 5, eventline.DeliveryGap).Write() },
		event: "envoy.delivery",
		keys:  map[string]any{"messages": 5.0, "recipient_kind": "session", "recipient": "ses_b", "outcome": "gap"},
	},
	{
		name:  "many messages' expiry",
		write: func() { eventline.NewDeliveries("ses_b", 17, eventline.ExpiredSessionGone).Write() },
		event: "envoy.delivery",
		keys: map[string]any{
			"messages": 17.0, "recipient_kind": "session", "recipient": "ses_b", "outcome": "expired", "reason": "session_gone",
		},
	},
	{
		name: "a durable's acknowledgement",
		write: func() {
			metadata := &jetstream.MsgMetadata{Sequence: jetstream.SequencePair{Stream: 44, Consumer: 9}, NumDelivered: 5}
			eventline.NewDurableAck("clickhouse-notifications", "notifications.github.acme.widgets.push", metadata, eventline.AckGiveUp).Write()
		},
		event: "envoy.durable_ack",
		keys: map[string]any{
			"durable": "clickhouse-notifications", "stream_seq": 44.0, "subject_family": "github", "outcome": "give_up",
			"delivery_count": 5.0,
		},
	},
	{
		name: "a webhook",
		write: func() {
			eventline.NewWebhook(eventline.RouteSlack, "message", "", "", eventline.WebhookStored, 812).Write()
		},
		event: "envoy.webhook",
		keys: map[string]any{
			"route": "slack", "webhook_event": "message", "action": "", "hook": "", "result": "stored", "body_bytes": 812.0,
		},
	},
	{
		name: "a check run the listener records",
		write: func() {
			eventline.NewCheckRunWebhook("completed", "4021", eventline.WebhookStored, 4096, eventline.ObservationChange).Write()
		},
		event: "envoy.webhook",
		keys: map[string]any{
			"route": "github", "webhook_event": "check_run", "action": "completed", "hook": "4021", "result": "stored",
			"body_bytes": 4096.0, "observation": "change",
		},
	},
	{
		name: "a deregistration",
		write: func() {
			eventline.NewDeregistration(eventline.DeregistrationKeptLaterRegistration, eventline.DeregistrationByDaemonCleanStop, false).Write()
		},
		event: "envoy.deregistration",
		keys:  map[string]any{"result": "kept_later_registration", "caller": "daemon_clean_stop", "caller_gone": false},
	},
	{
		name: "a deregistration whose caller had gone before its answer",
		write: func() {
			eventline.NewDeregistration(eventline.DeregistrationDeleted, eventline.DeregistrationBySession, true).Write()
		},
		event: "envoy.deregistration",
		keys:  map[string]any{"result": "deleted", "caller": "session", "caller_gone": true},
	},
	{
		name:  "a session start",
		write: func() { eventline.NewSessionStart("ses_c").Write() },
		event: "envoy.session_start",
		keys:  map[string]any{"session": "ses_c", "how": "registered"},
	},
	{
		name:  "a session end",
		write: func() { eventline.NewSessionEnd("ses_c", eventline.SessionEndReaped).Write() },
		event: "envoy.session_end",
		keys:  map[string]any{"session": "ses_c", "how": "reaped"},
	},
	{
		name: "a role send",
		write: func() {
			eventline.NewRoleSend(eventline.ViaCoreLane, "legion-infra-tester", eventline.CallerCoreUnverified, "ses_d").Write()
		},
		event: "envoy.role_send",
		keys:  map[string]any{"path": "core_lane", "role": "legion-infra-tester", "caller_class": "core_unverified", "caller": "ses_d"},
	},
	{
		name:  "an outbox role send",
		write: func() { eventline.NewOutboxRoleSend("legion-infra-tester", "evt_1", "person-a").Write() },
		event: "envoy.role_send",
		keys: map[string]any{
			"path": "outbox", "role": "legion-infra-tester", "caller_class": "dispatch", "caller": "dispatch",
			"event_id": "evt_1", "role_route": "role:legion-infra-tester", "actor": "person-a",
		},
	},
	{
		name:  "a JetStream API error",
		write: func() { eventline.APIErrorCode("bus.consumerInfo", "CONSUMER.INFO", 10014) },
		event: "envoy.jetstream_api_error",
		keys:  map[string]any{"family": "CONSUMER.INFO", "code": 10014.0, "caller": "bus.consumerInfo"},
	},
}

// Each kind writes its stamp, its event name and its own keys, each with its value, and no other
// key.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestEachKindWritesItsPinnedKeys(t *testing.T) {
	for _, kind := range kinds {
		t.Run(kind.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.IntakeReceiver, "replica-k", time.Hour)
			kind.write()
			entries := lines.Entries(t)
			if len(entries) != 2 {
				t.Fatalf("the Log wrote %v; want its mark at the install, then the line", entries)
			}
			want := map[string]any{
				"time": entries[1]["time"], "severity": "INFO", "message": kind.event, "event": kind.event,
				"program": "intake-receiver", "replica": "replica-k",
				"lifetime_id": entries[0]["lifetime_id"], "lifetime_start": entries[0]["lifetime_start"], "line": 2.0,
			}
			maps.Copy(want, kind.keys)
			if !maps.Equal(entries[1], want) {
				t.Errorf("the line = %v\nwant %v", entries[1], want)
			}
		})
	}
}

// A durable_ack line takes its stream sequence and delivery count from the delivery's metadata in
// either of its forms, nats.go's or jetstream's, and from metadata that did not parse, nil, 0 and
// 0, with the durable as given.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestADurableAckTakesItsNumbersFromEitherFormOfMetadata(t *testing.T) {
	const subject = "notifications.agent.INFRA.ses_a"
	for _, row := range []struct {
		name                string
		write               func()
		streamSeq, delivery float64
	}{
		{"nats.go's metadata", func() {
			metadata := &nats.MsgMetadata{Sequence: nats.SequencePair{Stream: 71, Consumer: 3}, NumDelivered: 2}
			eventline.NewDurableAck("delivery-events", subject, metadata, eventline.AckNak).Write()
		}, 71, 2},
		{"jetstream's metadata", func() {
			metadata := &jetstream.MsgMetadata{Sequence: jetstream.SequencePair{Stream: 72, Consumer: 4}, NumDelivered: 3}
			eventline.NewDurableAck("delivery-events", subject, metadata, eventline.AckNak).Write()
		}, 72, 3},
		{"nats.go's metadata that did not parse", func() {
			eventline.NewDurableAck("delivery-events", subject, (*nats.MsgMetadata)(nil), eventline.AckNak).Write()
		}, 0, 0},
		{"jetstream's metadata that did not parse", func() {
			eventline.NewDurableAck("delivery-events", subject, (*jetstream.MsgMetadata)(nil), eventline.AckNak).Write()
		}, 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Daemon, "replica-d", time.Hour)
			row.write()
			entries := lines.Entries(t)
			if len(entries) != 2 {
				t.Fatalf("the Log wrote %v; want its mark, then the line", entries)
			}
			got := entries[1]
			if got["durable"] != "delivery-events" || got["stream_seq"] != row.streamSeq || got["delivery_count"] != row.delivery ||
				got["subject_family"] != "agent" || got["outcome"] != "nak" {
				t.Errorf("the line = %v, want durable delivery-events, stream_seq %v, delivery_count %v, subject_family agent, outcome nak", got, row.streamSeq, row.delivery)
			}
		})
	}
}

// A webhook line's event and hook come from headers no signature covers, so a signed body sent
// again with other headers chooses them, and its action is whatever the body says: each is written
// in a fixed form, an event or an action of lower-case letters, digits and _ of at most 64 bytes,
// and a hook empty, none or of at most 20 digits, and any other value as other.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAWebhookLineWritesItsEventActionAndHookInAFixedForm(t *testing.T) {
	longest := strings.Repeat("a", 64)
	for _, row := range []struct {
		name                            string
		write                           func()
		wantEvent, wantAction, wantHook string
	}{
		{"GitHub's event and hook", func() {
			eventline.NewWebhook(eventline.RouteGitHub, "pull_request_review", "ready_for_review", "12345678901234567890", eventline.WebhookStored, 1).Write()
		}, "pull_request_review", "ready_for_review", "12345678901234567890"},
		{"no event, no action and no hook", func() {
			eventline.NewWebhook(eventline.RouteGitHub, "", "", "", eventline.WebhookStored, 1).Write()
		}, "", "", ""},
		{"the hook none, and an event and an action of 64 bytes", func() {
			eventline.NewWebhook(eventline.RouteGitHub, longest, longest, "none", eventline.WebhookStored, 1).Write()
		}, longest, longest, "none"},
		{"an event and an action of 65 bytes, and a hook of 21 digits", func() {
			eventline.NewWebhook(eventline.RouteGitHub, longest+"a", longest+"a", "123456789012345678901", eventline.WebhookStored, 1).Write()
		}, "other", "other", "other"},
		{"an event, an action and a hook with other characters", func() {
			eventline.NewWebhook(eventline.RouteGitHub, `Push "x"`, "opened\n", "12a", eventline.WebhookStored, 1).Write()
		}, "other", "other", "other"},
		{"a check run's action and hook with other characters", func() {
			eventline.NewCheckRunWebhook("Completed", "hook=1", eventline.WebhookStored, 1, eventline.ObservationNew).Write()
		}, "check_run", "other", "other"},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "replica-w", time.Hour)
			row.write()
			entries := lines.Entries(t)
			if len(entries) != 2 {
				t.Fatalf("the Log wrote %v; want its mark, then the line", entries)
			}
			if got := entries[1]; got["webhook_event"] != row.wantEvent || got["action"] != row.wantAction || got["hook"] != row.wantHook {
				t.Errorf("the line = %v, want webhook_event %q, action %q and hook %q", got, row.wantEvent, row.wantAction, row.wantHook)
			}
		})
	}
}

func TestASlackLineNamesAMentionAndCallsEveryOtherEventAMessage(t *testing.T) {
	t.Parallel()
	for eventType, want := range map[string]string{"app_mention": "mention", "message": "message", "reaction_added": "message", "": "message"} {
		if got := eventline.SlackKind(eventType); got != want {
			t.Errorf("SlackKind(%q) = %q, want %q", eventType, got, want)
		}
	}
}

// Each typed value is written as the line keys name it, so a query reads the same word the
// program meant.
func TestEachValueIsTheContractsName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ got, want string }{
		{string(eventline.Listener), "listener"},
		{string(eventline.Dispatch), "dispatch"},
		{string(eventline.IntakeReceiver), "intake-receiver"},
		{string(eventline.RoleService), "role-service"},
		{string(eventline.Daemon), "daemon"},

		{string(eventline.RecipientSession), "session"},
		{string(eventline.RecipientRole), "role"},
		{string(eventline.DeliverySent), "sent"},
		{string(eventline.DeliveryReceived), "received"},
		{string(eventline.DeliveryDone), "done"},
		{string(eventline.DeliveryNak), "nak"},
		{string(eventline.DeliveryRedelivered), "redelivered"},
		{string(eventline.DeliveryRefused), "refused"},
		{string(eventline.DeliveryDeadLetter), "dead_letter"},
		{string(eventline.DeliveryGap), "gap"},
		{string(eventline.ExpiredKeptHour), "kept_hour"},
		{string(eventline.ExpiredStreamRemoved), "stream_removed"},
		{string(eventline.ExpiredSessionGone), "session_gone"},

		{string(eventline.AckAck), "ack"},
		{string(eventline.AckNak), "nak"},
		{string(eventline.AckTerm), "term"},
		{string(eventline.AckGiveUp), "give_up"},

		{string(eventline.RouteGitHub), "github"},
		{string(eventline.RouteSlack), "slack"},
		{string(eventline.WebhookStored), "stored"},
		{string(eventline.WebhookDuplicate), "duplicate"},
		{string(eventline.WebhookRefused), "refused"},
		{string(eventline.WebhookIgnored), "ignored"},
		{string(eventline.ObservationNew), "new"},
		{string(eventline.ObservationChange), "change"},
		{string(eventline.ObservationRedelivery), "redelivery"},

		{string(eventline.DeregistrationDeleted), "deleted"},
		{string(eventline.DeregistrationKeptAnotherInstance), "kept_another_instance"},
		{string(eventline.DeregistrationKeptLaterRegistration), "kept_later_registration"},
		{string(eventline.DeregistrationKeptLostRace), "kept_lost_race"},
		{string(eventline.DeregistrationRefused), "refused"},
		{string(eventline.DeregistrationUnavailable), "unavailable"},
		{string(eventline.DeregistrationByDaemonCleanStop), "daemon_clean_stop"},
		{string(eventline.DeregistrationBySession), "session"},

		{string(eventline.SessionEndCleanStop), "clean_stop"},
		{string(eventline.SessionEndReaped), "reaped"},
		{string(eventline.SessionEndLapsed), "lapsed"},

		{string(eventline.ViaPublish), "publish"},
		{string(eventline.ViaSend), "send"},
		{string(eventline.ViaCoreLane), "core_lane"},
		{string(eventline.ViaRoleService), "role_service"},
		{string(eventline.CallerSession), "session"},
		{string(eventline.CallerDaemon), "daemon"},
		{string(eventline.CallerDispatch), "dispatch"},
		{string(eventline.CallerService), "service"},
		{string(eventline.CallerSharedToken), "shared_token"},
		{string(eventline.CallerCoreUnverified), "core_unverified"},
		{string(eventline.CallerOther), "other"},
	} {
		if row.got != row.want {
			t.Errorf("a value written as %q, want %q", row.got, row.want)
		}
	}
}
