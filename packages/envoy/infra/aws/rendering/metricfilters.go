package rendering

import (
	"fmt"
	"strings"
	"unicode/utf8"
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
	{"jetstream-error", `?"JetStream out of" ?"JetStream failed to store" ?"JetStream being DISABLED" ?"NO quorum, stalled"`, "JetStreamErrors"},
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

var ListenerLogSignals = []LogSignal{
	{
		alarm:  "publish-failure",
		metric: "PublishFailures",
		filters: []struct{ name, pattern string }{
			{"publish-failure-filter", `{ $.level = "ERROR" && $.msg = "listener exception publish failed" }`},
			{"webhook-publish-failure-filter", `[date=%^\d{4}/\d{2}/\d{2}$%, time=%^\d{2}:\d{2}:\d{2}$%, source=github||source=slack, verb=publish, result=failed*, ...]`},
		},
		description: "Envoy listener could not publish to JetStream (`listener exception publish failed` or " +
			"`<webhook> publish failed`, e.g. `nats: no response from stream`) — a delivery from the " +
			"Dispatch GitHub App (legion-envoy) waits for Dispatch's redelivery sweep, a Slack event is " +
			"retried by Slack three times with backoff and lost only if every attempt fails, any other " +
			"GitHub sender's delivery answered 503 is lost, and delivery-exception notices are lost. A GitHub " +
			"delivery is counted at its first failure in each listener task; a later failure of it is logged " +
			"`redelivery <delivery>: github publish failed` and not counted. Read %s for the nats error.",
	},
	{
		alarm:  "webhook-refused",
		metric: "WebhookRefusals",
		filters: []struct{ name, pattern string }{
			{"webhook-publish-refused-filter", `[date=%^\d{4}/\d{2}/\d{2}$%, time=%^\d{2}:\d{2}:\d{2}$%, source=github||source=slack, verb=publish, result=refused*, ...]`},
			{"ci-record-refused-filter", `%^\s*\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+github\s+ci\s+record\s+refused` +
				`|^\s*\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+github\s+ci\s+head\s+record\s+refused` +
				`|^\s*\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+github\s+ci\s+suite\s+record\s+refused` +
				`|^\s*\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+github\s+ci\s+suite\s+event\s+record\s+refused` +
				`|^\s*\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+github\s+ci\s+status\s+record\s+refused` +
				`|^\s*\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+github\s+CI\s+job\s+attempt\s+refused` +
				`|^\s*\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+github\s+dropped\s+CI\s+run\s+note\s+refused%`},
		},
		description: "Envoy listener refused a webhook delivery (`<source> publish refused`, answered 422, so " +
			"every attempt is refused) or a CI write (`github ci record refused`, its `suite`, `suite event`, " +
			"`status` or `head` form, or `github CI job attempt` or `github dropped CI run note` refused). " +
			"A CI record past its bound with nothing to trim overflows, never settles and is answered 200. " +
			"A GitHub delivery is counted at its first refusal in each listener task; " +
			"Dispatch's redelivery sweep asks for a 422 again for 72 hours, each later refusal logged " +
			"`redelivery <delivery>: <action> refused` and not counted. Read " +
			"%s for the reason. An envelope past what NATS takes needs a cap in legion's normalizer, not larger " +
			"NATS limits. `X-GitHub-Delivery is no GUID` means a signed body was replayed under a forged header: " +
			"if the GitHub App's recent deliveries hold none at that time, rotate the webhook secret.",
	},
	{
		alarm:  "reconnect-hooks-stalled",
		metric: "ReconnectHooksStalled",
		filters: []struct{ name, pattern string }{
			{"reconnect-hooks-stalled-filter", `[date=%^\d{4}/\d{2}/\d{2}$%, time=%^\d{2}:\d{2}:\d{2}$%, level=ERROR, w1=envoy, w2=nats, w3=reconnect, w4=hooks, w5=have, w6=not, w7=succeeded, ...]`},
		},
		description: "A NATS connection of an Envoy listener has reconnect hooks that have not all succeeded for " +
			"a minute (`envoy nats reconnect hooks have not succeeded`). `/healthz` names what failed: " +
			"`KV watch rebuild`, `cutover marker read`, or both. While the rebuild fails, the interest, " +
			"role-claim, session and CI caches no longer follow their buckets and serve what they last held. " +
			"The marker read is the fixed naming mode's read of `envoy.bucket` in `envoy_session_consumers`, " +
			"on the session consumers' own connection. `/healthz` stays 200 `degraded`, " +
			"deliberately not a 503, which would replace the only task into the same failure with empty " +
			"caches. The bus keeps retrying the failed hooks with backoff. Read the line's `error` in %s for " +
			"each failing bucket read: typically a JetStream that refuses or does not answer consumer " +
			"creation for the KV streams.",
	},
	{
		alarm:  "stream-subject-dropped",
		metric: "StreamSubjectsDropped",
		filters: []struct{ name, pattern string }{
			{"stream-subject-dropped-filter", `[date=%^\d{4}/\d{2}/\d{2}$%, time=%^\d{2}:\d{2}:\d{2}$%, level=WARN, w1=envoy, w2=nats, w3=stream, w4=subject, w5=replaced, w6=by, w7=an, w8=overlapping, w9=one, ...]`},
		},
		description: "An Envoy listener start dropped another deployment's `ENVOY_NOTIFICATIONS` subject " +
			"because it overlaps one of its own (`envoy nats stream subject replaced by an " +
			"overlapping one`) — that deployment receives nothing on the dropped subject until " +
			"it starts again; read %s for the dropped and kept subjects, then " +
			"reconcile the subject lists across the deployments.",
	},
	{
		alarm:  "durable-refused",
		metric: "DurableRefusals",
		filters: []struct{ name, pattern string }{
			{"durable-refused-filter", `{ $.level = "ERROR" && $.msg = "subscribe refused, shutting down" }`},
		},
		description: "An Envoy listener start refused its durable consumer (`subscribe refused, shutting " +
			"down`): the durable carries an idle heartbeat or an ack policy other than explicit, " +
			"which NATS cannot change in place, so every replacement task exits 1 while the old task " +
			"keeps serving, until the circuit breaker rolls the deployment back and the apply fails. " +
			"Read %s for the " +
			"durable and the setting, then recreate the durable by the recipe in cybermonklabs/legion " +
			"packages/envoy/deploy/README.md (Recreating a listener's durable), which keeps its cursor.",
	},
	{
		alarm:  "subscribe-exhausted",
		metric: "SubscribesExhausted",
		filters: []struct{ name, pattern string }{
			{"subscribe-exhausted-filter", `{ $.level = "ERROR" && $.msg = "lease holder cannot deliver from the durable" }`},
		},
		description: "An Envoy listener cannot decide delivery (`lease holder cannot deliver from the durable`): " +
			"135 s, again every 5 min, or at an earlier monitor exit. Read `reason` and `waited_ms` in %s. " +
			"A pod and lease call name a failed read, take or renewal; a never-read copy also alarms, " +
			"although agent messages still flow. A standby can alarm while another pod delivers. " +
			"Check `/healthz` and the NATS grant for `envoy_listener`. Reason " +
			"`another subscriber holds the durable's push binding`: usually a build from before the lease. " +
			"Find it with `nats consumer info ENVOY_NOTIFICATIONS listener-<machine id>` " +
			"(push_bound) and stop it. Other reasons name a failed durable call. " +
			"The holder gives the lease up unless the NATS grant refuses the call.",
	},
	{
		alarm:  "bucket-missing",
		metric: "BucketsMissing",
		filters: []struct{ name, pattern string }{
			{"bucket-missing-filter", `{ ($.level = "ERROR" && $.msg = "listener KV bucket is missing") || ` +
				`($.level = "WARN" && $.msg = "listener KV bucket is missing; *") || ` +
				`($.level = "WARN" && $.msg = "the known-session bucket is not open; *" && $.error = "*bucket is missing*") }`},
		},
		description: "ERROR `listener KV bucket is missing`: writes that need the bucket return 503; " +
			"`/healthz` lists `missing_buckets` and returns 503 `waiting` at startup. " +
			"For `envoy_known_sessions`, the listener serves without it and logs a missing WARN once per start; " +
			"the alarm clears after one five-minute period even if it is still missing. " +
			"Run `envoy-infra buckets create`, with `--break-glass` until the auth service's cutover. Read %s for the bucket.",
	},
	{
		alarm:  "interest-row-held",
		metric: "InterestRowsHeld",
		filters: []struct{ name, pattern string }{
			{"interest-row-held-filter", `{ $.level = "ERROR" && $.msg = "listener held a session consumer filter: the session's interest row is missing" }`},
		},
		description: "An Envoy listener held a session consumer's filter (`listener held a session consumer " +
			"filter: the session's interest row is missing`): its rebuild found the session's row in " +
			"envoy_interests missing while the session is not gone, so the consumer keeps the filter it " +
			"had and starts no pull, skipping no followed-topic message. The line is logged at the held " +
			"rebuild and each minute while the session stays held. " +
			"The hold ends once the row is stored or the session is gone. Many sessions at once can mean " +
			"envoy_interests lost rows (a restore, an expiry, damage); during a rolling release a listener " +
			"of the earlier build deletes the row at a deregistration, holding that session until its next " +
			"registration, or until it is gone after an unclean stop. Read the session's registration " +
			"errors and the interest bucket's health, and %s for the line's session_id, writer and cause.",
	},
	{
		alarm:  "handover-pending",
		metric: "HandoversPending",
		filters: []struct{ name, pattern string }{
			{"handover-pending-filter", `{ $.level = "ERROR" && $.msg = "listener held a handover: the replaced session has no known-session record" }`},
		},
		description: "An Envoy listener held a role handover (`listener held a handover: the replaced session " +
			"has no known-session record`): a role claim replaced a session with no envoy_known_sessions " +
			"record while its subject holds unread mail, its mail check times out or it returns ErrUnreadableSubject. Nothing verifies " +
			"that both sessions are one principal, so the mail waits until the handover record ends or " +
			"the replaced session registers again as the successor's principal. The successor was told once. " +
			"Each five-minute pass logs again on unread mail or either check failure while its parent context is active. " +
			"Find why envoy_known_sessions lost the record. Write no known-session " +
			"record by hand: nothing verifies that a written copy is the session's last registration. " +
			"Read %s for the line's role, session ids, " +
			"record_ends_at and mail_check.",
	},
}

func (s LogSignal) AlarmName(name string) string { return name + "-" + s.alarm }

// AlarmKey is the part of the alarm name after the deployment's prefix.
func (s LogSignal) AlarmKey() string { return s.alarm }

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

// DispatchErrorLogSignals identifies Dispatch errors that alarm on the first matching line.
var DispatchErrorLogSignals = []LogSignal{
	dispatchLogRecord("nested-pool-acquire", "nested-pool-acquire", "NestedPoolAcquire", "ERROR",
		"dispatch: second pooled connection requested while one is held",
		"A Dispatch caller tried to acquire a second connection from the shared pool while already holding one. "+
			"The pool guard refused the acquire. Read the stack in %s and move the read onto its existing transaction."),
	dispatchLogRecord("index-build-failed", "index-build-failed", "IndexBuildFailed", "ERROR",
		"dispatch: an index build failed",
		"A Dispatch background index build failed for a cause that a retry cannot fix. The worker leaves it alone until another worker starts. "+
			"Read `index`, `table`, `sqlstate` and `error` in %s."),
	dispatchLogRecord("index-build-overdue", "index-build-overdue", "IndexBuildOverdue", "ERROR",
		"dispatch: an index build is overdue",
		"A Dispatch index is still due after six hours. Read `index`, `table`, `owed_since` and `building` in %s. "+
			"Each running Dispatch process checks at startup and then hourly."),
	dispatchLogRecord("outbox-inbox-refused", "outbox-inbox-refused", "OutboxInboxRefused", "ERROR",
		"dispatch outbox: the server refused the outbox's inbox",
		"NATS refused Dispatch's outbox reply subscription. That outbox keeps events unsent until it can reconnect with the corrected grant, "+
			"even if Dispatch stays ready. Check `/healthz` and read `inbox` and `reason` in %s."),
}

// DispatchSearchCoverageLogSignal counts the final line of a completed coverage report.
var DispatchSearchCoverageLogSignal = dispatchLogRecord(
	"search-coverage-silent", "search-coverage-reported", "SearchCoverageReported", "INFO",
	"dispatch embedqueue: search coverage reported",
	"No Dispatch worker logged a complete search coverage report in the alarm's evaluation window. "+
		"One worker normally writes the report every 15 minutes. Check the worker service and read %s for `dispatch embedqueue: search coverage not reported`.",
)

// DispatchBrokerCallerLogSignal counts token refreshes by the EKS broker-caller sidecar.
var DispatchBrokerCallerLogSignal = LogSignal{
	alarm:  "broker-caller-token-stale",
	metric: "BrokerCallerTokenWritten",
	filters: []struct{ name, pattern string }{
		{"broker-caller-token-written-filter", `"dispatch-broker-caller: token written"`},
	},
	description: "Dispatch's `broker-caller` container wrote no service account token in the alarm's evaluation window. " +
		"Calls to the secrets broker fail after the last token expires. Read %s, stream prefix `broker-caller`. " +
		"`aws eks get-token failed` points to the task credentials. HTTP 401 or 403 points to the EKS access entry, " +
		"the Role binding or the Legion daemon guard. A TokenRequest that never completed points to the cluster network path.",
}

func dispatchLogRecord(alarm, name, metric, level, message, description string) LogSignal {
	textMessage := strings.NewReplacer(" ", `\x20`, "'", `\x27`).Replace(message)
	return LogSignal{
		alarm:  alarm,
		metric: metric,
		filters: []struct{ name, pattern string }{
			{name + "-filter", `%^time=\S+\x20level=` + level + `\x20msg=\x22` + textMessage + `\x22\x20%`},
			{name + "-json-filter", fmt.Sprintf(`{ $.severity = %q && $.message = %q }`, level, message)},
		},
		description: description,
	}
}

// DispatchMetricFilters renders the filters of a Dispatch service running all roles.
// The broker flag adds the legacy EKS broker-caller token filter.
func DispatchMetricFilters(name, namespace string, broker bool) []MetricFilter {
	var filters []MetricFilter
	for _, s := range DispatchErrorLogSignals {
		filters = append(filters, s.MetricFilters(name, namespace)...)
	}
	filters = append(filters, DispatchSearchCoverageLogSignal.MetricFilters(name, namespace)...)
	if broker {
		filters = append(filters, DispatchBrokerCallerLogSignal.MetricFilters(name, namespace)...)
	}
	return filters
}
