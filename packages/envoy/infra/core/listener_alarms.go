package core

import "time"

// ListenerLogAlarmWindow is the interval over which one matching listener record opens an alarm.
const ListenerLogAlarmWindow = 5 * time.Minute

// ListenerLogAlarmOccurrences is the number of matching records needed to open an alarm.
const ListenerLogAlarmOccurrences = 1

// ListenerLogRecord matches a structured level and message.
type ListenerLogRecord struct{ Level, Message string }

// ListenerLogAlarm describes the listener records that count toward one alarm.
type ListenerLogAlarm struct {
	Name, Metric, Summary string
	Line                  *ListenerLogRecord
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
			Summary:              "The Envoy listener could not publish a webhook delivery to JetStream.",
			WebhookPublishResult: "failed",
		},
		{
			Name: "webhook-refused", Metric: "WebhookRefusals",
			Summary:              "The Envoy listener refused a webhook delivery or a GitHub CI record write.",
			WebhookPublishResult: "refused",
			CIRefusals: []string{
				"github ci record refused", "github ci suite record refused",
				"github ci suite event record refused", "github ci status record refused",
				"github CI job attempt refused", "github dropped CI run note refused",
			},
		},
		{
			Name: "reconnect-hooks-stalled", Metric: "ReconnectHooksStalled",
			Summary:        "A NATS reconnect hook has failed for at least a minute. Check /healthz for the stalled rebuild and its error.",
			Line:           &ListenerLogRecord{Level: "ERROR", Message: "envoy nats reconnect hooks have not succeeded"},
			LegacySlogText: true,
		},
		{
			Name: "stream-subject-dropped", Metric: "StreamSubjectsDropped",
			Summary:        "The listener replaced a notification stream subject that overlaps one of its own. Read the dropped and kept subjects and reconcile the deployments' subject lists.",
			Line:           &ListenerLogRecord{Level: "WARN", Message: "envoy nats stream subject replaced by an overlapping one"},
			LegacySlogText: true,
		},
		{
			Name: "bucket-missing", Metric: "BucketsMissing",
			Summary: "A copied key-value bucket is missing. Check /healthz and the log for its name, then provision the missing bucket.",
			Line:    &ListenerLogRecord{Level: "ERROR", Message: "listener KV bucket is missing"},
		},
	}
}
