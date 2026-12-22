package eventline_test

import (
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
)

// kinds is one line of each kind a program writes, with its event name and the keys it carries
// besides the stamp: the key sets the query files read, pinned here so a change to one fails a
// test.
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
			eventline.NewDurableAck("clickhouse-notifications", 44, "notifications.github.acme.widgets.push", eventline.AckGiveUp, 5).Write()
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
			eventline.NewDeregistration(eventline.DeregistrationKeptLaterRegistration, eventline.DeregistrationByDaemonCleanStop).Write()
		},
		event: "envoy.deregistration",
		keys:  map[string]any{"result": "kept_later_registration", "caller": "daemon_clean_stop"},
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
		write: func() { eventline.NewOutboxRoleSend("legion-infra-tester", "evt_1", "mention", "person-a").Write() },
		event: "envoy.role_send",
		keys: map[string]any{
			"path": "outbox", "role": "legion-infra-tester", "caller_class": "dispatch", "caller": "dispatch",
			"event_id": "evt_1", "role_route": "mention", "actor": "person-a",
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

// Each typed value is written as the line keys name it, so a query reads the same word the
// program meant.
func TestEachValueIsTheContractsName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ got, want string }{
		{string(eventline.Listener), "listener"},
		{string(eventline.Dispatch), "dispatch"},
		{string(eventline.IntakeReceiver), "intake-receiver"},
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
		{string(eventline.DeregistrationAbandoned), "abandoned"},
		{string(eventline.DeregistrationByDaemonCleanStop), "daemon_clean_stop"},
		{string(eventline.DeregistrationBySession), "session"},

		{string(eventline.SessionEndCleanStop), "clean_stop"},
		{string(eventline.SessionEndReaped), "reaped"},
		{string(eventline.SessionEndLapsed), "lapsed"},

		{string(eventline.ViaPublish), "publish"},
		{string(eventline.ViaSend), "send"},
		{string(eventline.ViaCoreLane), "core_lane"},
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
