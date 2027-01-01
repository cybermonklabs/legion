package core

import "time"

// ListenerLogAlarmWindow is the interval over which one matching listener record opens an alarm.
const ListenerLogAlarmWindow = 5 * time.Minute

// ListenerLogAlarmOccurrences is the number of matching records needed to open an alarm.
const ListenerLogAlarmOccurrences = 1

// ListenerLogRecord matches a structured level and message and, when specified, an error substring.
type ListenerLogRecord struct {
	Level, Message, ErrorSubstring string
	MessagePrefix                  bool
}

// ListenerLogAlarm describes the listener records that count toward one alarm.
type ListenerLogAlarm struct {
	Name, Metric, Summary string
	JSON                  []ListenerLogRecord
	WebhookPublishResult  string
	CIRefusals            []string
	LegacySlogText        bool
}

// ListenerWebhookSources are the webhook names in the listener's publish logs.
func ListenerWebhookSources() []string { return []string{"github", "slack"} }

// ListenerLogAlarms returns the conditions shared by the Amazon and Google listener alarms.
func ListenerLogAlarms() []ListenerLogAlarm {
	return []ListenerLogAlarm{
		{
			Name: "publish-failure", Metric: "PublishFailures",
			Summary:              "The Envoy listener could not publish a webhook delivery or a delivery exception to JetStream.",
			JSON:                 []ListenerLogRecord{{Level: "ERROR", Message: "listener exception publish failed"}},
			WebhookPublishResult: "failed",
		},
		{
			Name: "webhook-refused", Metric: "WebhookRefusals",
			Summary:              "The Envoy listener refused a webhook delivery or a GitHub CI record write.",
			WebhookPublishResult: "refused",
			CIRefusals: []string{
				"github ci record refused", "github ci head record refused", "github ci suite record refused",
				"github ci suite event record refused", "github ci status record refused",
				"github CI job attempt refused", "github dropped CI run note refused",
			},
		},
		{
			Name: "reconnect-hooks-stalled", Metric: "ReconnectHooksStalled",
			Summary:        "A NATS reconnect hook has failed for at least a minute. Check /healthz for a stalled bucket watch rebuild or cutover marker read.",
			JSON:           []ListenerLogRecord{{Level: "ERROR", Message: "envoy nats reconnect hooks have not succeeded"}},
			LegacySlogText: true,
		},
		{
			Name: "stream-subject-dropped", Metric: "StreamSubjectsDropped",
			Summary:        "The listener replaced a notification stream subject that overlaps one of its own. Read the dropped and kept subjects and reconcile the deployments' subject lists.",
			JSON:           []ListenerLogRecord{{Level: "WARN", Message: "envoy nats stream subject replaced by an overlapping one"}},
			LegacySlogText: true,
		},
		{
			Name: "durable-refused", Metric: "DurableRefusals",
			Summary: "The listener stopped because its durable has an idle heartbeat or an acknowledgement policy other than explicit. Recreate it using the procedure that preserves its cursor.",
			JSON:    []ListenerLogRecord{{Level: "ERROR", Message: "subscribe refused, shutting down"}},
		},
		{
			Name: "subscribe-exhausted", Metric: "SubscribesExhausted",
			Summary: "A listener cannot take over its durable or use its delivery lease. Read reason and waited_ms in the listener's log.",
			JSON:    []ListenerLogRecord{{Level: "ERROR", Message: "lease holder cannot deliver from the durable"}},
		},
		{
			Name: "bucket-missing", Metric: "BucketsMissing",
			Summary: "A copied key-value bucket is missing. Check /healthz and the log for its name, then provision the missing bucket.",
			JSON: []ListenerLogRecord{
				{Level: "ERROR", Message: "listener KV bucket is missing"},
				{Level: "WARN", Message: "listener KV bucket is missing; ", MessagePrefix: true},
				{Level: "WARN", Message: "the known-session bucket is not open; ", MessagePrefix: true, ErrorSubstring: "bucket is missing"},
			},
		},
		{
			Name: "interest-row-held", Metric: "InterestRowsHeld",
			Summary: "The listener kept a session's previous consumer filter because its interest row is missing. Check the session's registration and the interest bucket.",
			JSON:    []ListenerLogRecord{{Level: "ERROR", Message: "listener held a session consumer filter: the session's interest row is missing"}},
		},
		{
			Name: "handover-pending", Metric: "HandoversPending",
			Summary: "The listener held a role handover because it could not verify the replaced session's principal. Check its known-session record and the mail check in the log.",
			JSON:    []ListenerLogRecord{{Level: "ERROR", Message: "listener held a handover: the replaced session has no known-session record"}},
		},
	}
}
