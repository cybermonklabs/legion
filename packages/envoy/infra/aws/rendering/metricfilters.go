package rendering

import (
	"fmt"
	"unicode/utf8"
)

// The log metric filters both components register, and the alarms the listener pages with on its
// filters' metrics.

// MetricFilter is one log metric filter a component registers on its log group: the pattern of
// the log lines it counts and the metric it counts them into. `envoy-infra render metric-filters
// --json` prints a component's filters under these fields' JSON names.
type MetricFilter struct {
	LogicalName     string `json:"logicalName"`
	Pattern         string `json:"pattern"`
	MetricName      string `json:"metricName"`
	MetricNamespace string `json:"metricNamespace"`
}

// natsMetricFilters are the nats-server log lines a NatsService counts: each filter's name between
// the prefix and -filter, its pattern and the metric it counts into.
var natsMetricFilters = []struct{ name, pattern, metric string }{
	{"route-disconnect", `"Router connection closed"`, "RouteDisconnections"},
	{"slow-consumer", `"Slow Consumer Detected"`, "SlowConsumers"},
	{"jetstream-error", `?"JetStream out of" ?"JetStream failed to store" ?"JetStream being DISABLED" ?"NO quorum, stalled"`, "JetStreamErrors"},
	// nats-server's own log text for a refused credential and a denied subject.
	{"auth-error", `?"authentication error" ?"Subscription Violation" ?"Publish Violation"`, "AuthErrors"},
}

// NatsMetricFilters returns the log metric filters a NatsService whose
// metricFilterLogicalNamePrefix is prefix and whose metricNamespace is namespace registers, in the
// order it registers them: <prefix>-route-disconnect-filter, <prefix>-slow-consumer-filter,
// <prefix>-jetstream-error-filter and <prefix>-auth-error-filter.
func NatsMetricFilters(prefix, namespace string) []MetricFilter {
	filters := make([]MetricFilter, len(natsMetricFilters))
	for i, f := range natsMetricFilters {
		filters[i] = MetricFilter{
			LogicalName: prefix + "-" + f.name + "-filter", Pattern: f.pattern, MetricName: f.metric, MetricNamespace: namespace,
		}
	}
	return filters
}

// LogSignal is one kind of listener log line that pages: its filters count the line's shapes into
// one metric, and one alarm pages on that metric.
type LogSignal struct {
	alarm, metric string // the alarm is named after the component's name: <name>-<alarm>
	filters       []struct{ name, pattern string }
	description   string // the log group's name is written at %s
}

const (
	// MaxListenerLogGroupName is the most characters a WebhookListener's logGroupName holds: each
	// alarm's description names the log group, and with a name this long the longest of them,
	// reconnect-hooks-stalled's, still fits MaxAlarmDescription.
	MaxListenerLogGroupName = 100
	// MaxAlarmDescription is the most characters CloudWatch takes in an alarm's description
	// (PutMetricAlarm's AlarmDescription, 0 to 1024).
	MaxAlarmDescription = 1024
)

// ListenerLogSignals are the listener's log lines that page. Each alarm pages on one matching line
// in five minutes and delivers the OK transition too, so the channel sees the signal stop: the
// next period is 0 (lines arrived, none matched, the filters' default value) or missing (no lines,
// not breaching), and either clears it. A stopped listener is not these alarms' signal. Each
// description names the log group and fits MaxAlarmDescription with a name of
// MaxListenerLogGroupName characters.
//
// The JSON lines are matched by field selectors and the plain lines are anchored on their date and
// time: a quoted or unanchored term would also match an INFO line whose payload quotes the phrase.
// CloudWatch Logs takes at most five filters whose patterns hold a regular expression (`%…%`) on
// one log group and refuses a sixth, and the listener's filters share one log group, so at most
// five of them hold one.
var ListenerLogSignals = []LogSignal{
	{
		// A JetStream publish that did not complete: the delivery path's slog JSON line
		// (cmd/listener/delivery.go) and a webhook handler's plain log line
		// (internal/webhook/webhook.go, deliveryFailed). A GitHub delivery logs that line at its
		// first failure in each listener task and `redelivery <delivery>: …` at each later one,
		// whose third word no filter takes as a source.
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
		// A delivery NATS can never take, answered 422 (internal/webhook/webhook.go's refusal
		// branch), matching `refused*` where a failure says `failed`: `<source> publish refused`
		// by its fields, and the CI record's refusals by one regular expression with a branch for
		// each, each anchored on the line's date and time. The branches match the lines the
		// listener logs, `github ci record refused` and `github ci suite record refused`, and
		// `github ci head record refused`, which an older listener logged. CloudWatch's regular
		// expressions have no parentheses, so the union repeats the anchor in each branch, and \s+
		// splits the words on any run of whitespace, as a field pattern does. A GitHub delivery's
		// refusals after its first in a listener task are logged `redelivery <delivery>: …`,
		// which no filter matches. A held CI write, of a check run or suite that names no pull
		// request, logs `github ci record refused` (a run) or `github ci suite record refused` (a
		// suite) for a record past its bound and goes on: the refusal alone does not fail the
		// delivery. A later failure of it, such as a failed envelope publish, still answers 503 and
		// Dispatch asks for it again; the refusal it meets then is logged `redelivery <delivery>: …`
		// and not counted (internal/webhook/github.go).
		alarm:  "webhook-refused",
		metric: "WebhookRefusals",
		filters: []struct{ name, pattern string }{
			{"webhook-publish-refused-filter", `[date=%^\d{4}/\d{2}/\d{2}$%, time=%^\d{2}:\d{2}:\d{2}$%, source=github||source=slack, verb=publish, result=refused*, ...]`},
			{"ci-record-refused-filter", `%^\s*\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+github\s+ci\s+record\s+refused` +
				`|^\s*\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+github\s+ci\s+head\s+record\s+refused` +
				`|^\s*\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+github\s+ci\s+suite\s+record\s+refused%`},
		},
		description: "Envoy listener refused a webhook delivery (`<source> publish refused`, `github ci record refused` " +
			"or `github ci suite record refused`, answered 422), so every attempt is refused. A GitHub delivery " +
			"is counted at its first refusal in each listener task; Dispatch's redelivery sweep asks for it again " +
			"for 72 hours, each later refusal logged `redelivery <delivery>: <action> refused` and not counted. " +
			"A refused CI record leaves its commit overflowed, never settling. Read %s for the reason. An " +
			"envelope past what NATS takes or a CI record past its bound needs a cap in legion's normalizer or " +
			"a CI bound deployed within those hours, not larger NATS limits. `X-GitHub-Delivery is no GUID` " +
			"means a signed body was replayed under a forged header: if the GitHub App's recent deliveries " +
			"hold none at that time, rotate the webhook secret. A held CI refusal counts too; the refusal " +
			"alone does not fail its delivery.",
	},
	{
		// A rebuild of the listener's KV watches that has not succeeded within bus.RepairGrace of
		// a NATS reconnect: the ERROR the bus logs through Go's default handler
		// (internal/bus/recovery.go, reportHookFailure), so date, time and level anchor it. The
		// WARN the same call writes below the grace, `envoy nats reconnect hook failed; it is
		// retried`, is repaired by the next run and does not page, so the level and the plural
		// `hooks` both keep it out.
		alarm:  "reconnect-hooks-stalled",
		metric: "ReconnectHooksStalled",
		filters: []struct{ name, pattern string }{
			{"reconnect-hooks-stalled-filter", `[date=%^\d{4}/\d{2}/\d{2}$%, time=%^\d{2}:\d{2}:\d{2}$%, level=ERROR, w1=envoy, w2=nats, w3=reconnect, w4=hooks, w5=have, w6=not, w7=succeeded, ...]`},
		},
		description: "An Envoy listener's KV watch rebuild has not succeeded for a minute after a NATS " +
			"reconnect (`envoy nats reconnect hooks have not succeeded`): its interest, role-claim, " +
			"session and CI caches no longer follow their buckets and serve what they last held, and " +
			"`/healthz` reports this as 200 `degraded` naming `KV watch rebuild` — deliberately not a " +
			"503, which would replace the only task into the same failing rebuild with empty caches. " +
			"The bus keeps retrying the rebuild with backoff. Read the line's `error` in %s for the " +
			"failing bucket read: typically a JetStream that refuses or does not answer consumer " +
			"creation for the KV streams. The stall may instead be the fixed naming mode's read of " +
			"the cutover marker (`envoy.bucket` in `envoy_session_consumers`), which runs after the " +
			"rebuild, so the caches are then current: `/healthz` names which, `KV watch rebuild` or " +
			"`cutover marker read` with that bucket and key.",
	},
	{
		// A start that dropped another deployment's overlapping stream subject: the WARN the bus
		// logs through Go's default handler (internal/bus/stream.go), so date, time and level
		// anchor it.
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
		// A start that refused its durable consumer, or whose grant NATS refused a request of the
		// durable, and exits (cmd/listener/main.go, durableRefused).
		alarm:  "durable-refused",
		metric: "DurableRefusals",
		filters: []struct{ name, pattern string }{
			{"durable-refused-filter", `{ $.level = "ERROR" && $.msg = "subscribe refused, shutting down" }`},
		},
		description: "An Envoy listener start refused its durable consumer (`subscribe refused, shutting " +
			"down`), so every replacement task exits 1 while the old task keeps serving, until the " +
			"circuit breaker rolls the deployment back and the apply fails. Read the line's `error` in " +
			"%s: a durable carrying an idle heartbeat or an ack policy other than explicit, which NATS " +
			"cannot change in place, is recreated by the recipe in cybermonklabs/legion " +
			"packages/envoy/deploy/README.md (Recreating a listener's durable), which keeps its cursor; " +
			"`bus: NATS denied the publish to \"<subject>\"` is the listener's NATS grant refusing the " +
			"durable's read, create or update, which the grant must allow.",
	},
	{
		// A start that gave up binding its durable subscription and exits (cmd/listener/main.go,
		// after cmd/listener/durable.go's deadline).
		alarm:  "subscribe-exhausted",
		metric: "SubscribesExhausted",
		filters: []struct{ name, pattern string }{
			{"subscribe-exhausted-filter", `{ $.level = "ERROR" && $.msg = "subscribe failed after max attempts, shutting down" }`},
		},
		description: "An Envoy listener start gave up setting up its durable subscription 135 s after its first " +
			"attempt (`subscribe failed after max attempts, shutting down`). ECS had already stopped the " +
			"old task, so every replacement exits 1 the same way once its own bind gives up. Read the " +
			"line's `error` in %s: `consumer is already bound to a subscription` " +
			"means something still holds the durable's push binding (find it with `nats consumer " +
			"info ENVOY_NOTIFICATIONS listener-<machine id>`, push_bound, and stop it); any other " +
			"error is JetStream failing the consumer lookup, create or update.",
	},
	{
		// A copied KV bucket a listener found missing (cmd/listener/missing_buckets.go): the ERROR
		// it logs at each check, every 30 s while the bucket stays missing, from the start's wait
		// and from the self-health monitor alike, so the alarm stays raised until the bucket is back.
		//
		// The known-session bucket is the one a listener serves without, so the listener logs that
		// bucket missing at WARN, once per start, and the alarm raises on that line too. Missing at
		// the start, the line is the known-session store's own WARN at its open
		// (internal/session/known_open.go), whose `error` says the bucket is missing; the same line
		// for a grant that does not yet cover the bucket carries the server's refusal and raises
		// nothing. Lost later, it is the listener's WARN `listener KV bucket is missing; the
		// listener serves without it ...` (optionalBucketMissingLine). A line logged once keeps the
		// alarm raised for its five-minute period only, and it clears while that bucket stays missing.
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
			"Run `envoy-infra buckets create`, with `--break-glass` until the auth service's cutover, " +
			"as described in packages/envoy/infra/README.md#envoy-infra-buckets. Read %s for the bucket.",
	},
	{
		// A session consumer's filter a listener held rather than rebuild from a missing interest
		// row: the ERROR a rebuild logs when the session's row is missing while the session is not
		// gone (cmd/listener/interest_row_held.go, interestRowHeldLine). The listener logs it at
		// the held rebuild and again each minute for each session it still holds, until a re-check
		// from the buckets' leaders finds the row stored or the session gone, or a relay restart of
		// the session finds the row stored on the interest bucket's leader, so the alarm stays raised
		// while any session is held.
		alarm:  "interest-row-held",
		metric: "InterestRowsHeld",
		filters: []struct{ name, pattern string }{
			{"interest-row-held-filter", `{ $.level = "ERROR" && $.msg = "listener held a session consumer filter: the session's interest row is missing" }`},
		},
		description: "An Envoy listener held a session consumer's filter (`listener held a session consumer " +
			"filter: the session's interest row is missing`): its rebuild found the session's row in " +
			"envoy_interests missing while the session is not gone, so the consumer keeps the filter it " +
			"had and starts no pull, skipping no followed-topic message. The line is logged at the held " +
			"rebuild and each minute while the session stays held, so the alarm stays raised meanwhile. " +
			"The hold ends within two heartbeats, or when the session is gone. Many sessions at once mean " +
			"envoy_interests lost rows (a restore, an expiry, damage); during a rolling release a listener " +
			"of the earlier build deletes the row at a deregistration, holding that session until its next " +
			"registration, or until it is gone after an unclean stop. Read the session's registration " +
			"errors and the interest bucket's health, and %s for the line's session_id, writer and cause.",
	},
	{
		// A role handover a listener held because the replaced session has no known-session
		// record while its subject holds unread messages: the ERROR a handover pass logs
		// (cmd/listener/role_handover.go, handoverPendingLine) at each five-minute pass that finds
		// the mail waiting, or whose check for it did not finish in time
		// (cmd/listener/role_takeover.go), so the alarm stays raised while the handover is pending.
		alarm:  "handover-pending",
		metric: "HandoversPending",
		filters: []struct{ name, pattern string }{
			{"handover-pending-filter", `{ $.level = "ERROR" && $.msg = "listener held a handover: the replaced session has no known-session record" }`},
		},
		description: "An Envoy listener held a role handover (`listener held a handover: the replaced session " +
			"has no known-session record`): a role claim replaced a session with no envoy_known_sessions " +
			"record while its subject holds unread messages. Nothing verifies that both sessions are one " +
			"principal, so the messages wait until the handover record ends or the replaced session " +
			"registers again as the successor's principal; the successor was told once. Each five-minute " +
			"pass that finds mail logs it again, so the alarm stays raised; mail_check \"did not finish\" " +
			"means the pass could not read the subject in time: mail may wait, or a long subject with none " +
			"repeats it until the record ends. Find why envoy_known_sessions lost the record, and write no " +
			"known-session record by hand: nothing verifies that a written copy is the session's last " +
			"registration. Read %s for the line's role, session ids, record_ends_at and mail_check.",
	},
}

// AlarmName is the signal's alarm's logical name in a WebhookListener named name.
func (s LogSignal) AlarmName(name string) string { return name + "-" + s.alarm }

// MetricName is the metric the signal's filters count into and its alarm pages on.
func (s LogSignal) MetricName() string { return s.metric }

// Description is the alarm's description for a listener logging to the log group logGroup.
func (s LogSignal) Description(logGroup string) string { return fmt.Sprintf(s.description, logGroup) }

// CheckListenerLogGroup refuses logGroup, a listener's log group name, when an alarm's description
// naming it (Description) would be longer than CloudWatch takes (MaxAlarmDescription), naming the
// alarm and the length. CloudWatch takes a log group name of up to 512 characters, so a name it
// takes can still make the longest description, reconnect-hooks-stalled's, too long: CloudWatch
// would refuse that alarm at the apply, after the rest of the listener's resources. A
// WebhookListener's validate holds logGroupName to MaxListenerLogGroupName before it, a length
// every description fits with, so this refuses a name validate reaches only once a description
// grows past that fit.
func CheckListenerLogGroup(logGroup string) error {
	for _, s := range ListenerLogSignals {
		if n := utf8.RuneCountInString(s.Description(logGroup)); n > MaxAlarmDescription {
			return fmt.Errorf("the listener log group name %q makes the %s alarm's description %d characters, past CloudWatch's %d",
				logGroup, s.alarm, n, MaxAlarmDescription)
		}
	}
	return nil
}

// MetricFilters returns the signal's filters as a WebhookListener named name, whose
// metricNamespace is namespace, registers them: <name>-<filter's name>.
func (s LogSignal) MetricFilters(name, namespace string) []MetricFilter {
	filters := make([]MetricFilter, len(s.filters))
	for i, f := range s.filters {
		filters[i] = MetricFilter{LogicalName: name + "-" + f.name, Pattern: f.pattern, MetricName: s.metric, MetricNamespace: namespace}
	}
	return filters
}

// ListenerMetricFilters returns the log metric filters a WebhookListener named name, whose
// metricNamespace is namespace, registers, in the order it registers them.
func ListenerMetricFilters(name, namespace string) []MetricFilter {
	var filters []MetricFilter
	for _, s := range ListenerLogSignals {
		filters = append(filters, s.MetricFilters(name, namespace)...)
	}
	return filters
}
