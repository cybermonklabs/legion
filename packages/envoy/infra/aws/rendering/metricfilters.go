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
	"publish-failure": "Envoy listener could not publish to JetStream (`<webhook> publish failed`, " +
		"e.g. `nats: no response from stream`). With webhook intake, the delivery stays in its queue and " +
		"the listener tries it again, until the retry limit moves it to the failed queue. Without intake, " +
		"a delivery from the Dispatch GitHub App (legion-envoy) waits for Dispatch's redelivery sweep, a " +
		"Slack event is retried by Slack three times with backoff and lost only if every attempt fails, " +
		"and any other GitHub sender's delivery answered 503 is lost. A GitHub " +
		"delivery is counted at its first failure in each listener task; a later failure of it is logged " +
		"`redelivery <delivery>: github publish failed` and not counted. Read %s for the nats error.",
	"webhook-refused": "Envoy listener refused a webhook delivery (`<source> publish refused`, answered 422: " +
		"every attempt is refused) or a CI write (`github ci record refused`, its `suite`, `suite event` " +
		"or `status` form, or `github CI job attempt` or `github dropped CI run note` refused). " +
		"A CI record past its bound once packed overflows, never settles and is answered 200. " +
		"A GitHub delivery is counted at its first refusal in each listener task; " +
		"with webhook intake a 422 goes to the failed queue, otherwise Dispatch's redelivery " +
		"sweep asks again for 72 hours, each later refusal logged " +
		"`redelivery <delivery>: <action> refused` and not counted. Read " +
		"%s for the reason. An envelope past what NATS takes needs a cap in legion's normalizer, not larger " +
		"NATS limits. `X-GitHub-Delivery is no GUID` means a signed body was replayed under a forged header: " +
		"if the GitHub App's recent deliveries hold none at that time, rotate the webhook secret.",
	"reconnect-hooks-stalled": "A NATS connection of an Envoy listener has reconnect hooks that have not all succeeded for " +
		"a minute (`envoy nats reconnect hooks have not succeeded`). `/healthz` names what failed under " +
		"`KV watch rebuild unavailable`. A hook checks the `ENVOY_NOTIFICATIONS` stream, watches " +
		"`envoy_ci_state` again, reads the CI copies stream's identity, or moves the Legion agent registry " +
		"or the spent-proof bucket to the new connection. While the watch fails, the listener's copy of " +
		"`envoy_ci_state` no longer follows its bucket. For a failed hook `/healthz` stays 200 `degraded`, " +
		"deliberately not a 503, which would replace the only task into the same failure with an empty " +
		"copy. The bus keeps retrying the failed hooks with backoff. Read the line's `error` in %s for " +
		"each failed hook: typically a JetStream that refuses or does not answer a request about a " +
		"stream or a bucket.",
	"stream-subject-dropped": "An Envoy listener start dropped another deployment's `ENVOY_NOTIFICATIONS` subject " +
		"because it overlaps one of its own (`envoy nats stream subject replaced by an " +
		"overlapping one`) — that deployment receives nothing on the dropped subject until " +
		"it starts again; read %s for the dropped and kept subjects, then " +
		"reconcile the subject lists across the deployments.",
	"bucket-missing": "ERROR `listener KV bucket is missing`: writes that need the bucket return 503; " +
		"`/healthz` lists `missing_buckets` and returns 503 `waiting` at startup. " +
		"Run `envoy-infra buckets create`, with `--break-glass` until the auth service's cutover. Read %s for the bucket.",
}

var ListenerLogSignals = listenerCloudWatchSignals()

func listenerCloudWatchSignals() []LogSignal {
	alarms := core.ListenerLogAlarms()
	signals := make([]LogSignal, 0, len(alarms))
	for _, alarm := range alarms {
		signal := LogSignal{alarm: alarm.Name, metric: alarm.Metric, description: listenerCloudWatchDescriptions[alarm.Name]}
		if line := alarm.Line; line != nil {
			pattern := fmt.Sprintf(`{ $.level = %q && $.msg = %q }`, line.Level, line.Message)
			if alarm.LegacySlogText {
				pattern = listenerCloudWatchSlogText(*line)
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

var dispatchMetricFilters = []struct {
	name, pattern, metric string
	broker                bool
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
	{name: "broker-caller-token-written-filter", pattern: `"dispatch-broker-caller: token written"`, metric: "BrokerCallerTokenWritten", broker: true},
}

// DispatchMetricFilters returns the log metric filters an aws:Dispatch named name, whose
// metricNamespace is namespace, registers, in the order it registers them:
// <name>-stream-subject-dropped-filter and <name>-stream-subject-dropped-json-filter,
// <name>-nested-pool-acquire-filter and <name>-nested-pool-acquire-json-filter, and, when broker
// (the component's broker input is set), <name>-broker-caller-token-written-filter. Each line of
// Dispatch's server has a filter for its slog text form and one for the JSON form of a build
// whose server writes through logging.NewCloudHandler, both counting into the same metric.
func DispatchMetricFilters(name, namespace string, broker bool) []MetricFilter {
	var filters []MetricFilter
	for _, f := range dispatchMetricFilters {
		if f.broker && !broker {
			continue
		}
		filters = append(filters, MetricFilter{LogicalName: name + "-" + f.name, Pattern: f.pattern, MetricName: f.metric, MetricNamespace: namespace})
	}
	return filters
}
