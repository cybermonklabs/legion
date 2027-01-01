package rendering

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/infra/core"
)

type MetricFilter struct {
	LogicalName     string `json:"logicalName"`
	Pattern         string `json:"pattern"`
	MetricName      string `json:"metricName"`
	MetricNamespace string `json:"metricNamespace"`
	// Dimensions names each dimension that the filter counts its line under, with the token of the
	// line's field that gives its value. A filter with dimensions has no default value.
	Dimensions map[string]string `json:"dimensions,omitempty"`
}

var natsMetricFilters = []struct{ name, pattern, metric string }{
	{"route-disconnect", `"Router connection closed"`, "RouteDisconnections"},
	{"slow-consumer", `"Slow Consumer Detected"`, "SlowConsumers"},
	{"jetstream-error", `?"JetStream out of" ?"JetStream failed to store" ?"JetStream being DISABLED" ?"NO quorum, stalled" ?"JetStream file resource limits exceeded for server"`, "JetStreamErrors"},
	{"auth-error", `?"authentication error" ?"Subscription Violation" ?"Publish Violation"`, "AuthErrors"},
}

func NatsMetricFilters(prefix, namespace string) []MetricFilter {
	filters := make([]MetricFilter, len(natsMetricFilters))
	for i, f := range natsMetricFilters {
		filters[i] = MetricFilter{
			LogicalName: prefix + "-" + f.name + "-filter", Pattern: f.pattern, MetricName: f.metric, MetricNamespace: namespace,
		}
	}
	return filters
}

type LogSignal struct {
	alarm, metric string
	filters       []struct{ name, pattern string }
	description   string
}

const (
	MaxListenerLogGroupName = 100
	MaxAlarmDescription     = 1024
)

var listenerCloudWatchDescriptions = map[string]string{
	"publish-failure": "Envoy listener could not publish to JetStream (`listener exception publish failed` or " +
		"`<webhook> publish failed`, e.g. `nats: no response from stream`) — a delivery from the " +
		"Dispatch GitHub App (legion-envoy) waits for Dispatch's redelivery sweep, a Slack event is " +
		"retried by Slack three times with backoff and lost only if every attempt fails, any other " +
		"GitHub sender's delivery answered 503 is lost, and delivery-exception notices are lost. A GitHub " +
		"delivery is counted at its first failure in each listener task; a later failure of it is logged " +
		"`redelivery <delivery>: github publish failed` and not counted. Read %s for the nats error.",
	"webhook-refused": "Envoy listener refused a webhook delivery (`<source> publish refused`, answered 422, so " +
		"every attempt is refused) or a CI write (`github ci record refused`, its `suite`, `suite event`, " +
		"`status` or `head` form, or `github CI job attempt` or `github dropped CI run note` refused). " +
		"A CI record past its bound once packed overflows, never settles and is answered 200. " +
		"A GitHub delivery is counted at its first refusal in each listener task; " +
		"Dispatch's redelivery sweep asks for a 422 again for 72 hours, each later refusal logged " +
		"`redelivery <delivery>: <action> refused` and not counted. Read " +
		"%s for the reason. An envelope past what NATS takes needs a cap in legion's normalizer, not larger " +
		"NATS limits. `X-GitHub-Delivery is no GUID` means a signed body was replayed under a forged header: " +
		"if the GitHub App's recent deliveries hold none at that time, rotate the webhook secret.",
	"reconnect-hooks-stalled": "A NATS connection of an Envoy listener has reconnect hooks that have not all succeeded for " +
		"a minute (`envoy nats reconnect hooks have not succeeded`). `/healthz` names what failed: " +
		"`KV watch rebuild`, `cutover marker read`, or both. While the rebuild fails, the interest, " +
		"role-claim, session and CI caches no longer follow their buckets and serve what they last held. " +
		"The marker read is the fixed naming mode's read of `envoy.bucket` in `envoy_session_consumers`, " +
		"on the session consumers' own connection. `/healthz` stays 200 `degraded`, " +
		"deliberately not a 503, which would replace the only task into the same failure with empty " +
		"caches. The bus keeps retrying the failed hooks with backoff. Read the line's `error` in %s for " +
		"each failing bucket read: typically a JetStream that refuses or does not answer consumer " +
		"creation for the KV streams.",
	"stream-subject-dropped": "An Envoy listener start dropped another deployment's `ENVOY_NOTIFICATIONS` subject " +
		"because it overlaps one of its own (`envoy nats stream subject replaced by an " +
		"overlapping one`) — that deployment receives nothing on the dropped subject until " +
		"it starts again; read %s for the dropped and kept subjects, then " +
		"reconcile the subject lists across the deployments.",
	"durable-refused": "An Envoy listener start refused its durable consumer (`subscribe refused, shutting " +
		"down`): the durable carries an idle heartbeat or an ack policy other than explicit, " +
		"which NATS cannot change in place, so every replacement task exits 1 while the old task " +
		"keeps serving, until the circuit breaker rolls the deployment back and the apply fails. " +
		"Read %s for the " +
		"durable and the setting, then recreate the durable by the recipe in cybermonklabs/legion " +
		"packages/envoy/deploy/README.md (Recreating a listener's durable), which keeps its cursor.",
	"subscribe-exhausted": "An Envoy listener cannot decide delivery (`lease holder cannot deliver from the durable`): " +
		"135 s, again every 5 min, or at an earlier monitor exit. Read `reason` and `waited_ms` in %s. " +
		"A pod and lease call name a failed read, take or renewal; a never-read copy also alarms, " +
		"although agent messages still flow. A standby can alarm while another pod delivers. " +
		"Check `/healthz` and the NATS grant for `envoy_listener`. Reason " +
		"`another subscriber holds the durable's push binding`: usually a build from before the lease. " +
		"Find it with `nats consumer info ENVOY_NOTIFICATIONS listener-<machine id>` " +
		"(push_bound) and stop it. Other reasons name a failed durable call. " +
		"The holder gives the lease up unless the NATS grant refuses the call.",
	"bucket-missing": "ERROR `listener KV bucket is missing`: writes that need the bucket return 503; " +
		"`/healthz` lists `missing_buckets` and returns 503 `waiting` at startup. " +
		"For `envoy_known_sessions`, the listener serves without it and logs a missing WARN once per start; " +
		"the alarm clears after one five-minute period even if it is still missing. " +
		"Run `envoy-infra buckets create`, with `--break-glass` until the auth service's cutover. Read %s for the bucket.",
	"interest-row-held": "An Envoy listener held a session consumer's filter (`listener held a session consumer " +
		"filter: the session's interest row is missing`): its rebuild found the session's row in " +
		"envoy_interests missing while the session is not gone, so the consumer keeps the filter it " +
		"had and starts no pull, skipping no followed-topic message. The line is logged at the held " +
		"rebuild and each minute while the session stays held. " +
		"The hold ends once the row is stored or the session is gone. Many sessions at once can mean " +
		"envoy_interests lost rows (a restore, an expiry, damage); during a rolling release a listener " +
		"of the earlier build deletes the row at a deregistration, holding that session until its next " +
		"registration, or until it is gone after an unclean stop. Read the session's registration " +
		"errors and the interest bucket's health, and %s for the line's session_id, writer and cause.",
	"handover-pending": "An Envoy listener held a role handover (`listener held a handover: the replaced session " +
		"has no known-session record`): a role claim replaced a session with no envoy_known_sessions " +
		"record while its subject holds unread mail, its mail check times out or it returns ErrUnreadableSubject. Nothing verifies " +
		"that both sessions are one principal, so the mail waits until the handover record ends or " +
		"the replaced session registers again as the successor's principal. The successor was told once. " +
		"Each five-minute pass logs again on unread mail or either check failure while its parent context is active. " +
		"Find why envoy_known_sessions lost the record. Write no known-session " +
		"record by hand: nothing verifies that a written copy is the session's last registration. " +
		"Read %s for the line's role, session ids, " +
		"record_ends_at and mail_check.",
}

var ListenerLogSignals = listenerCloudWatchSignals()

func listenerCloudWatchSignals() []LogSignal {
	alarms := core.ListenerLogAlarms()
	signals := make([]LogSignal, 0, len(alarms))
	for _, alarm := range alarms {
		signal := LogSignal{alarm: alarm.Name, metric: alarm.Metric, description: listenerCloudWatchDescriptions[alarm.Name]}
		if len(alarm.JSON) != 0 {
			pattern := listenerCloudWatchJSON(alarm.JSON)
			if alarm.LegacySlogText {
				pattern = listenerCloudWatchSlogText(alarm.JSON[0])
			}
			signal.addFilter(alarm.Name+"-filter", pattern)
		}
		if alarm.WebhookPublishResult != "" {
			name := "webhook-publish-refused-filter"
			if alarm.WebhookPublishResult == "failed" {
				name = "webhook-publish-failure-filter"
			}
			signal.addFilter(name, listenerCloudWatchWebhook(alarm.WebhookPublishResult))
		}
		if len(alarm.CIRefusals) != 0 {
			signal.addFilter("ci-record-refused-filter", listenerCloudWatchCIRefusals(alarm.CIRefusals))
		}
		signals = append(signals, signal)
	}
	return signals
}

func (s *LogSignal) addFilter(name, pattern string) {
	s.filters = append(s.filters, struct{ name, pattern string }{name, pattern})
}

func listenerCloudWatchJSON(records []core.ListenerLogRecord) string {
	parts := make([]string, 0, len(records))
	for _, record := range records {
		msg := record.Message
		if record.MessagePrefix {
			msg += "*"
		}
		clause := fmt.Sprintf(`$.level = %q && $.msg = %q`, record.Level, msg)
		if record.ErrorSubstring != "" {
			clause += fmt.Sprintf(` && $.error = %q`, "*"+record.ErrorSubstring+"*")
		}
		if len(records) > 1 {
			clause = "(" + clause + ")"
		}
		parts = append(parts, clause)
	}
	return "{ " + strings.Join(parts, " || ") + " }"
}

const listenerCloudWatchDateTime = `date=%^\d{4}/\d{2}/\d{2}$%, time=%^\d{2}:\d{2}:\d{2}$%`

func listenerCloudWatchSlogText(record core.ListenerLogRecord) string {
	fields := []string{listenerCloudWatchDateTime, "level=" + record.Level}
	for i, word := range strings.Fields(record.Message) {
		fields = append(fields, fmt.Sprintf("w%d=%s", i+1, word))
	}
	return "[" + strings.Join(fields, ", ") + ", ...]"
}

func listenerCloudWatchWebhook(result string) string {
	sources := strings.Join(core.ListenerWebhookSources(), "||source=")
	return fmt.Sprintf(`[%s, source=%s, verb=publish, result=%s*, ...]`, listenerCloudWatchDateTime, sources, result)
}

func listenerCloudWatchCIRefusals(lines []string) string {
	patterns := make([]string, 0, len(lines))
	for _, line := range lines {
		patterns = append(patterns, `^\s*\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+`+strings.ReplaceAll(line, " ", `\s+`))
	}
	return "%" + strings.Join(patterns, "|") + "%"
}

func (s LogSignal) AlarmName(name string) string { return name + "-" + s.alarm }

func (s LogSignal) MetricName() string { return s.metric }

func (s LogSignal) Description(logGroup string) string { return fmt.Sprintf(s.description, logGroup) }

func CheckListenerLogGroup(logGroup string) error {
	for _, s := range ListenerLogSignals {
		if n := utf8.RuneCountInString(s.Description(logGroup)); n > MaxAlarmDescription {
			return fmt.Errorf("the listener log group name %q makes the %s alarm's description %d characters, past CloudWatch's %d",
				logGroup, s.alarm, n, MaxAlarmDescription)
		}
	}
	return nil
}

func (s LogSignal) MetricFilters(name, namespace string) []MetricFilter {
	filters := make([]MetricFilter, len(s.filters))
	for i, f := range s.filters {
		filters[i] = MetricFilter{LogicalName: name + "-" + f.name, Pattern: f.pattern, MetricName: s.metric, MetricNamespace: namespace}
	}
	return filters
}

func ListenerMetricFilters(name, namespace string) []MetricFilter {
	var filters []MetricFilter
	for _, s := range ListenerLogSignals {
		filters = append(filters, s.MetricFilters(name, namespace)...)
	}
	return filters
}

// byRepository counts a line of the merge bot under the dimension Repository, from the line's repo:
// the whole field repo=<owner>/<name> of the text form, whose space-delimited fields cannot be split
// further, and the value of the JSON form. The text form's pattern finds that field with the wildcard
// repo*, not a regular expression: CloudWatch Logs refuses a pattern with more than two, and its level
// and message take two.
var (
	byRepositoryText = map[string]string{"Repository": "$repo"}
	byRepositoryJSON = map[string]string{"Repository": "$.repo"}
)

var dispatchMetricFilters = []struct {
	name, pattern, metric string
	broker                bool
	dimensions            map[string]string
}{
	{
		name:    "stream-subject-dropped-filter",
		pattern: "[t, l=%^level=WARN$%, m=%^msg=.envoy$%, w2=nats, w3=stream, w4=subject, w5=replaced, w6=by, w7=an, w8=overlapping, w9=one*, ...]",
		metric:  "StreamSubjectsDropped",
	},
	{
		name:    "stream-subject-dropped-json-filter",
		pattern: `{ $.severity = "WARNING" && $.message = "envoy nats stream subject replaced by an overlapping one" }`,
		metric:  "StreamSubjectsDropped",
	},
	{
		name:    "nested-pool-acquire-filter",
		pattern: "[t, l=%^level=ERROR$%, m=%^msg=.dispatch:$%, w2=second, w3=pooled, w4=connection, w5=requested, w6=while, w7=one, w8=is, w9=held*, ...]",
		metric:  "NestedPoolAcquire",
	},
	{
		name:    "nested-pool-acquire-json-filter",
		pattern: `{ $.severity = "ERROR" && $.message = "dispatch: second pooled connection requested while one is held" }`,
		metric:  "NestedPoolAcquire",
	},
	{
		name:       "merge-bot-standstill-filter",
		pattern:    "[t, l=%^level=WARN$%, m=%^msg=.dispatch:$%, w2=merge, w3=bot:, w4=landing, w5=stands, w6=still*, repo=repo*, ...]",
		metric:     "MergeBotStandstill",
		dimensions: byRepositoryText,
	},
	{
		name:       "merge-bot-standstill-json-filter",
		pattern:    `{ $.severity = "WARNING" && $.message = "dispatch: merge bot: landing stands still" }`,
		metric:     "MergeBotStandstill",
		dimensions: byRepositoryJSON,
	},
	{
		name:       "merge-bot-untested-tree-filter",
		pattern:    "[t, l=%^level=ERROR$%, m=%^msg=.dispatch:$%, w2=merge, w3=bot:, w4=a, w5=merge, w6=gave, w7=an, w8=untested, w9=tree*, repo=repo*, ...]",
		metric:     "MergeBotUntestedTree",
		dimensions: byRepositoryText,
	},
	{
		name:       "merge-bot-untested-tree-json-filter",
		pattern:    `{ $.severity = "ERROR" && $.message = "dispatch: merge bot: a merge gave an untested tree" }`,
		metric:     "MergeBotUntestedTree",
		dimensions: byRepositoryJSON,
	},
	{name: "broker-caller-token-written-filter", pattern: `"dispatch-broker-caller: token written"`, metric: "BrokerCallerTokenWritten", broker: true},
}

// DispatchMetricFilters returns the log metric filters an aws:Dispatch named name, whose
// metricNamespace is namespace, registers, in the order it registers them:
// <name>-stream-subject-dropped-filter and <name>-stream-subject-dropped-json-filter,
// <name>-nested-pool-acquire-filter and <name>-nested-pool-acquire-json-filter,
// <name>-merge-bot-standstill-filter and <name>-merge-bot-standstill-json-filter,
// <name>-merge-bot-untested-tree-filter and <name>-merge-bot-untested-tree-json-filter, and, when broker
// (the component's broker input is set), <name>-broker-caller-token-written-filter. Each line of
// Dispatch's server has a filter for its slog text form and one for the JSON form of a build
// whose server writes through logging.NewCloudHandler, both counting into the same metric. The
// merge bot's filters count under the dimension Repository, so that each repository pages alone.
func DispatchMetricFilters(name, namespace string, broker bool) []MetricFilter {
	var filters []MetricFilter
	for _, f := range dispatchMetricFilters {
		if f.broker && !broker {
			continue
		}
		filters = append(filters, MetricFilter{LogicalName: name + "-" + f.name, Pattern: f.pattern, MetricName: f.metric, MetricNamespace: namespace, Dimensions: f.dimensions})
	}
	return filters
}
