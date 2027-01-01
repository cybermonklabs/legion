package gcp_test

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func webhookIntakeRoutedCondition(t *testing.T, alarm pulumitest.Registration, severity, route string) resource.PropertyMap {
	t.Helper()
	require.True(t, alarm.Inputs["enabled"].BoolValue(), alarm.Name)
	require.Equal(t, severity, alarm.Inputs["severity"].StringValue(), alarm.Name)
	channels := alarm.Inputs["notificationChannels"].ArrayValue()
	input := webhookIntakeTestInputs()[route].AsArray().AsSlice()
	require.Len(t, channels, len(input), alarm.Name)
	for i, channel := range input {
		require.Equal(t, channel.AsString(), channels[i].StringValue(), alarm.Name)
	}
	conditions := alarm.Inputs["conditions"].ArrayValue()
	require.Len(t, conditions, 1, alarm.Name)
	return conditions[0].ObjectValue()
}

func TestWebhookIntakeRefusalAlarmAcceptsAnUnpropagatedMetric(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntake(t, map[string]property.Value{
		"listenerMember": property.New(webhookIntakeTestListenerEmail),
	})
	require.NoError(t, err)

	alarm := m.Named(t, webhookIntakeTestAlertPolicy, "example-receiver-refusals")
	condition := webhookIntakeRoutedCondition(t, alarm, "CRITICAL", "pageNotificationChannels")["conditionPrometheusQueryLanguage"]
	require.True(t, condition.IsObject(), "the threshold API rejects a new log metric until its descriptor propagates")
	promql := condition.ObjectValue()
	require.True(t, promql["disableMetricValidation"].BoolValue())
	require.Contains(t, promql["query"].StringValue(), `__name__="logging.googleapis.com/user/example-observed-refusal-metric"`)
	requireIntakeRefusalWindow(t, promql["query"].StringValue())

	metric := m.Named(t, "gcp:logging/metric:Metric", "example-receiver-refusals")
	receiver := m.Named(t, webhookIntakeTestService, "example-receiver")
	require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, metric))
	require.Contains(t, metric.RPC.GetPropertyDependencies()["filter"].GetUrns(), webhookIntakeChildURN(t, receiver))
	require.Contains(t, metric.Inputs["filter"].StringValue(),
		fmt.Sprintf(`resource.labels.service_name = %q`, receiver.Inputs["name"].StringValue()))
	filter := intakeLogPredicate(t, metric.Inputs["filter"].StringValue())
	request := map[string]string{
		"resource.type":                "cloud_run_revision",
		"resource.labels.project_id":   receiver.Inputs["project"].StringValue(),
		"resource.labels.location":     receiver.Inputs["location"].StringValue(),
		"resource.labels.service_name": receiver.Inputs["name"].StringValue(),
		"logName":                      "projects/example-intake/logs/run.googleapis.com%2Frequests",
		"httpRequest.requestMethod":    "POST",
		"httpRequest.requestUrl":       "https://receiver.example/webhook/github",
		"httpRequest.status":           "503",
	}
	for _, route := range []string{"github", "slack"} {
		row := intakeRowWith(request, "httpRequest.requestUrl", "https://receiver.example/webhook/"+route+"?delivery=sample")
		for _, status := range []string{"429", "500", "503", "599"} {
			require.True(t, filter(intakeRowWith(row, "httpRequest.status", status)), "%s refuses with %s", route, status)
		}
		for _, status := range []string{"200", "401", "428", "430", "499", "600"} {
			require.False(t, filter(intakeRowWith(row, "httpRequest.status", status)), "%s answers with %s", route, status)
		}
	}
	require.False(t, filter(intakeRowWith(request, "httpRequest.requestMethod", "GET")))
	require.False(t, filter(intakeRowWith(request, "httpRequest.requestUrl", "https://receiver.example/webhook/github/readyz")))
	require.False(t, filter(intakeRowWith(request, "resource.labels.service_name", "foreign-receiver")))
}

var intakeRefusalMinute = regexp.MustCompile(`^\(sum\(sum_over_time\(\{[^{}]+\}\[59s\] offset ([0-9]+)m\)\) > 0\)$`)

func requireIntakeRefusalWindow(t *testing.T, query string) {
	t.Helper()
	var offsets []int
	for _, conjunct := range strings.Split(query, " and ") {
		match := intakeRefusalMinute.FindStringSubmatch(conjunct)
		require.NotEmpty(t, match, "each refusal minute must contribute a positive count")
		offset, err := strconv.Atoi(match[1])
		require.NoError(t, err)
		offsets = append(offsets, offset)
	}
	require.Equal(t, []int{2, 3, 4, 5, 6}, offsets, "five adjacent settled minutes")
	pages := func(counts []int) bool {
		for _, offset := range offsets {
			if counts[offset-1] <= 0 {
				return false
			}
		}
		return true
	}
	require.False(t, pages([]int{100, 1, 1, 1, 1, 0}), "four settled refusal minutes")
	require.False(t, pages([]int{0, 1, 1, 0, 1, 1, 1}), "a quiet minute splits the refusals")
	require.True(t, pages([]int{0, 1, 1, 1, 1, 1}), "five contiguous refusal minutes")
}

func TestWebhookIntakeBacklogAlarmsUseTheEvaluatorAndSeparateMissingState(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntake(t, nil)
	require.NoError(t, err)

	evaluator := m.Named(t, webhookIntakeTestService, "example-backlog")
	service := evaluator.Inputs["name"].StringValue()
	project := evaluator.Inputs["project"].StringValue()
	location := evaluator.Inputs["location"].StringValue()
	metricType := "gcp:logging/metric:Metric"
	state := m.Named(t, metricType, "example-backlog-state")
	count := m.Named(t, metricType, "example-backlog-count")
	filter := state.Inputs["filter"].StringValue()
	require.Equal(t, filter, count.Inputs["filter"].StringValue(), "state and count come from the same reports")
	require.True(t, count.Inputs["valueExtractor"].IsString(), "the count metric reads a value from each report")
	require.Contains(t, filter, fmt.Sprintf(`resource.labels.project_id = %q`, project))
	require.Contains(t, filter, fmt.Sprintf(`resource.labels.service_name = %q`, service))
	require.Contains(t, filter, fmt.Sprintf(`resource.labels.location = %q`, location))
	for _, metric := range []pulumitest.Registration{state, count} {
		require.Contains(t, evaluator.RPC.GetDependencies(), webhookIntakeChildURN(t, metric))
	}

	stateMetric := `__name__="logging.googleapis.com/user/` + state.Name + `-physical"`
	promql := func(policy, severity, route string) string {
		t.Helper()
		alarm := m.Named(t, webhookIntakeTestAlertPolicy, policy)
		condition := webhookIntakeRoutedCondition(t, alarm, severity, route)["conditionPrometheusQueryLanguage"].ObjectValue()
		require.True(t, condition["disableMetricValidation"].BoolValue())
		require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, state))
		query := condition["query"].StringValue()
		for _, term := range []string{
			stateMetric, `monitored_resource="cloud_run_revision"`,
			fmt.Sprintf(`project_id=%q`, project), fmt.Sprintf(`service_name=%q`, service), fmt.Sprintf(`location=%q`, location),
		} {
			require.Contains(t, query, term)
		}
		return query
	}
	for _, lane := range []string{"ci", "other"} {
		alarm := m.Named(t, webhookIntakeTestAlertPolicy, "example-"+lane+"-backlog")
		routed := webhookIntakeRoutedCondition(t, alarm, "CRITICAL", "pageNotificationChannels")
		require.True(t, routed["conditionMonitoringQueryLanguage"].IsObject(),
			"the lane condition must support holding an open incident when data stops")
		condition := routed["conditionMonitoringQueryLanguage"].ObjectValue()
		require.Equal(t, "EVALUATION_MISSING_DATA_NO_OP", condition["evaluationMissingData"].StringValue())
		require.Equal(t, "60s", condition["duration"].StringValue(), "Monitoring applies missing-data handling at a retest of at least 60 seconds")
		strategy := alarm.Inputs["alertStrategy"].ObjectValue()
		require.Equal(t, "604800s", strategy["autoClose"].StringValue())
		require.Equal(t, resource.NewProperty([]resource.PropertyValue{resource.NewProperty("OPENED"), resource.NewProperty("CLOSED")}), strategy["notificationPrompts"])
		require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, state))
		require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, evaluator))
		relay := m.Named(t, webhookIntakeTestService, "example-backlog-relay")
		require.Contains(t, alarm.RPC.GetDependencies(), webhookIntakeChildURN(t, relay),
			"the lane policy needs the state metric to propagate while the evaluator and relay start")
		requireIntakeLaneDecisions(t, condition["query"].StringValue(), state, map[string]string{
			"resource.type":                "cloud_run_revision",
			"resource.labels.project_id":   project,
			"resource.labels.service_name": service,
			"resource.labels.location":     location,
			"logName":                      "projects/" + project + "/logs/run.googleapis.com%2Fstdout",
			"jsonPayload.msg":              "intake backlog state",
			"jsonPayload.lane":             lane,
			"jsonPayload.state":            "open",
			"jsonPayload.measurement":      "current",
			"jsonPayload.count":            "1200",
		})
	}
	blind := promql("example-backlog-blind", "CRITICAL", "pageNotificationChannels")
	require.Contains(t, blind, `lane="ci"`)
	require.Contains(t, blind, `lane="other"`)
	alarm := m.Named(t, webhookIntakeTestAlertPolicy, "example-backlog-blind")
	require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, evaluator))
	requireIntakeTransportLossDecision(t, blind, state, project, service, location)

	warning := promql("example-backlog-unreconciled", "WARNING", "warningNotificationChannels")
	laneWarnings := strings.Split(warning, ") or (")
	require.Len(t, laneWarnings, 2, "one unreconciled lane must suffice for a warning")
	firstLane, secondLane := `lane="ci"`, `lane="other"`
	if strings.Contains(laneWarnings[0], secondLane) {
		firstLane, secondLane = secondLane, firstLane
	}
	require.Contains(t, laneWarnings[0], firstLane)
	require.NotContains(t, laneWarnings[0], secondLane)
	require.Contains(t, laneWarnings[1], secondLane)
	require.NotContains(t, laneWarnings[1], firstLane)

	for _, route := range []struct{ subscription, policy, channel string }{
		{"example-ci", "example-ci-native-backlog", "warningNotificationChannels"},
		{"example-other", "example-other-native-backlog", "warningNotificationChannels"},
		{"example-failed", "example-failed-backlog", "failedNotificationChannels"},
	} {
		subscription := m.Named(t, webhookIntakeTestSubscription, route.subscription)
		alarm := m.Named(t, webhookIntakeTestAlertPolicy, route.policy)
		condition := webhookIntakeRoutedCondition(t, alarm, "WARNING", route.channel)["conditionThreshold"].ObjectValue()
		require.Contains(t, condition["filter"].StringValue(), `metric.type = "pubsub.googleapis.com/subscription/num_undelivered_messages"`)
		require.Contains(t, condition["filter"].StringValue(),
			fmt.Sprintf(`resource.labels.subscription_id = %q`, webhookIntakePhysicalName(subscription.Name, "subscriptions")))
		require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, subscription))
		if route.channel == "failedNotificationChannels" {
			require.Equal(t, "COMPARISON_GT", condition["comparison"].StringValue())
			require.Equal(t, "0s", condition["duration"].StringValue())
			threshold := condition["thresholdValue"]
			if threshold.IsNull() {
				threshold = resource.NewNumberProperty(0)
			}
			require.False(t, 0 > threshold.NumberValue(), "an empty failed subscription stays quiet")
			require.True(t, 1 > threshold.NumberValue(), "the first failed copy sends a notice")
		}
	}
}

func requireIntakeTransportLossDecision(t *testing.T, blind string, state pulumitest.Registration, project, service, location string) {
	t.Helper()
	arm := regexp.MustCompile(`max\(max_over_time\((\{[^{}]*, transport="untrusted"\})\[6m\]\)\) > 0`)
	selector := arm.FindStringSubmatch(blind)
	require.Len(t, selector, 2, "the blind page needs a positive checkpointed transport-loss report")
	pages := intakePromQLSelector(t, selector[1])
	transport := state.Inputs["labelExtractors"].ObjectValue()["transport"]
	require.True(t, transport.IsString(), "the state metric must populate the transport label")
	field := strings.TrimSuffix(strings.TrimPrefix(transport.StringValue(), "EXTRACT("), ")")
	log := map[string]string{"jsonPayload.transport": "untrusted"}
	series := map[string]string{
		"__name__":           "logging.googleapis.com/user/" + state.Name + "-physical",
		"monitored_resource": "cloud_run_revision",
		"project_id":         project,
		"service_name":       service,
		"location":           location,
		"lane":               "other",
		"state":              "closed",
		"measurement":        "unreconciled",
		"transport":          log[field],
	}
	require.True(t, pages(series), "a report of an actual loss opens a blind incident while the evaluator is still reporting")
	require.False(t, pages(intakeRowWith(series, "transport", "")), "healthy unreconciled reports do not page")
	require.False(t, pages(intakeRowWith(series, "service_name", "foreign-evaluator")))
}

type intakePredicate func(map[string]string) bool

var intakeToken = regexp.MustCompile(`^\s*(==|>=|<=|=~|&&|\|\||val\(\)|"(?:[^"\\]|\\.)*"|'[^']*'|[A-Za-z_][A-Za-z0-9_.]*|[0-9]+|[=><(),])`)

type intakeClause struct {
	t      *testing.T
	tokens []string
}

func intakeParse(t *testing.T, text string) *intakeClause {
	t.Helper()
	var tokens []string
	for text = strings.TrimSpace(text); text != ""; text = strings.TrimSpace(text) {
		match := intakeToken.FindStringSubmatch(text)
		require.NotEmpty(t, match, "unsupported predicate syntax at %q", text)
		tokens = append(tokens, match[1])
		text = text[len(match[0]):]
	}
	return &intakeClause{t: t, tokens: tokens}
}

func (p *intakeClause) take() string {
	p.t.Helper()
	require.NotEmpty(p.t, p.tokens, "incomplete predicate")
	word := p.tokens[0]
	p.tokens = p.tokens[1:]
	return word
}

func (p *intakeClause) accept(word string) bool {
	if len(p.tokens) > 0 && p.tokens[0] == word {
		p.tokens = p.tokens[1:]
		return true
	}
	return false
}

func (p *intakeClause) expect(word string) {
	p.t.Helper()
	require.Equal(p.t, word, p.take())
}

func (p *intakeClause) value() string {
	p.t.Helper()
	token := p.take()
	switch token[0] {
	case '\'':
		return token[1 : len(token)-1]
	case '"':
		value, err := strconv.Unquote(token)
		require.NoError(p.t, err)
		return value
	default:
		_, err := strconv.Atoi(token)
		require.NoError(p.t, err, "expected a quoted string or an integer")
		return token
	}
}

func (p *intakeClause) expression(logging bool) intakePredicate {
	if logging {
		return p.join("AND", true, func() intakePredicate {
			return p.join("OR", false, func() intakePredicate { return p.term(true) })
		})
	}
	return p.join("||", false, func() intakePredicate {
		return p.join("&&", true, func() intakePredicate { return p.term(false) })
	})
}

func (p *intakeClause) join(operator string, all bool, parse func() intakePredicate) intakePredicate {
	first := parse()
	for p.accept(operator) {
		left, right := first, parse()
		first = func(row map[string]string) bool {
			if all {
				return left(row) && right(row)
			}
			return left(row) || right(row)
		}
	}
	return first
}

func (p *intakeClause) term(logging bool) intakePredicate {
	if p.accept("(") {
		matches := p.expression(logging)
		p.expect(")")
		return matches
	}
	field := p.take()
	if logging && field == "log_id" {
		p.expect("(")
		id := p.value()
		p.expect(")")
		return func(row map[string]string) bool {
			_, escapedID, found := strings.Cut(row["logName"], "/logs/")
			actual, err := url.PathUnescape(escapedID)
			return found && err == nil && actual == id
		}
	}
	operator := p.take()
	if logging {
		require.NotEqual(p.t, "==", operator, "Cloud Logging uses = for equality")
	} else {
		require.NotEqual(p.t, "=", operator, "Monitoring Query Language uses == for equality")
	}
	if logging && operator == "=" && p.accept("(") {
		values := []string{p.value()}
		for p.accept("OR") {
			values = append(values, p.value())
		}
		p.expect(")")
		return func(row map[string]string) bool {
			actual, found := row[field]
			for _, value := range values {
				if found && strings.EqualFold(actual, value) {
					return true
				}
			}
			return false
		}
	}
	return p.comparison(field, operator, p.value(), logging)
}

func (p *intakeClause) comparison(field, operator, value string, logging bool) intakePredicate {
	p.t.Helper()
	switch operator {
	case "=", "==":
		return func(row map[string]string) bool {
			actual, found := row[field]
			if logging {
				return found && strings.EqualFold(actual, value)
			}
			return found && actual == value
		}
	case "=~":
		expr, err := regexp.Compile(value)
		require.NoError(p.t, err)
		return func(row map[string]string) bool {
			actual, found := row[field]
			return found && expr.MatchString(actual)
		}
	case ">", ">=", "<", "<=":
		bound, err := strconv.Atoi(value)
		require.NoError(p.t, err)
		return func(row map[string]string) bool {
			actual, err := strconv.Atoi(row[field])
			if err != nil {
				return false
			}
			switch operator {
			case ">":
				return actual > bound
			case ">=":
				return actual >= bound
			case "<":
				return actual < bound
			default:
				return actual <= bound
			}
		}
	default:
		p.t.Fatalf("unsupported operator %q", operator)
		return nil
	}
}

func intakeLogPredicate(t *testing.T, text string) intakePredicate {
	t.Helper()
	p := intakeParse(t, text)
	matches := p.expression(true)
	require.Empty(t, p.tokens, "unconsumed log filter tokens")
	return matches
}

func intakeRowWith(row map[string]string, field, value string) map[string]string {
	clone := maps.Clone(row)
	clone[field] = value
	return clone
}

func intakePromQLSelector(t *testing.T, selector string) intakePredicate {
	t.Helper()
	_, labels, ok := strings.Cut(selector, "{")
	require.True(t, ok, "selector has no label block")
	p := intakeParse(t, strings.TrimSuffix(labels, "}"))
	var matchers []intakePredicate
	seen := make(map[string]bool)
	for {
		field := p.take()
		require.NotContains(t, seen, field, "ambiguous selector")
		seen[field] = true
		p.expect("=")
		matchers = append(matchers, p.comparison(field, "=", p.value(), false))
		if !p.accept(",") {
			break
		}
	}
	require.Empty(t, p.tokens, "unconsumed series selector tokens")
	return func(row map[string]string) bool {
		for _, matches := range matchers {
			if !matches(row) {
				return false
			}
		}
		return true
	}
}

var (
	intakeMQLPipe     = regexp.MustCompile(`\s+\|\s+`)
	intakeMQLValue    = regexp.MustCompile(`^value\s*\[\w+\s*:\s*if\((.+),\s*(\d+)\s*,\s*(\d+)\s*\)\s*\]$`)
	intakeMQLGrouping = regexp.MustCompile(`^group_by\s*\[\s*([\w.]+)\s*\]\s*,\s*\[\w+\s*:\s*max\(\s*val\(\)\s*\)\s*\]$`)
)

func requireIntakeLaneDecisions(t *testing.T, query string, state pulumitest.Registration, open map[string]string) {
	t.Helper()
	stages := intakeMQLPipe.Split(strings.TrimSpace(query), -1)
	require.Len(t, stages, 10, "expected the lane condition's fetch, alignment and report-decision stages")
	parseStage := func(stage, keyword string) *intakeClause {
		p := intakeParse(t, stage)
		if keyword != "" {
			p.expect(keyword)
		}
		return p
	}
	fetch := parseStage(stages[0], "fetch")
	resourceType := fetch.take()
	require.Empty(t, fetch.tokens)
	metric := parseStage(stages[1], "metric")
	metricType := metric.value()
	require.Empty(t, metric.tokens)
	predicate := func(stage, keyword string) intakePredicate {
		p := parseStage(stage, keyword)
		match := p.expression(false)
		require.Empty(t, p.tokens)
		return match
	}
	inScope := predicate(stages[2], "filter")
	hasState := predicate(stages[3], "filter")
	require.Regexp(t, `^group_by 1m,\s*\[\w+:\s*sum\(val\(\)\)\]$`, stages[4])
	require.Equal(t, "every 1m", stages[5], "the page reads one-minute report intervals")
	hasReports := predicate(stages[6], "filter")
	value := intakeMQLValue.FindStringSubmatch(stages[7])
	require.NotEmpty(t, value, "expected an open-state value projection")
	isOpen := predicate(value[1], "")
	group := intakeMQLGrouping.FindStringSubmatch(stages[8])
	require.NotEmpty(t, group, "expected a maximum across reports in each group")
	whenOpen, err := strconv.Atoi(value[2])
	require.NoError(t, err)
	whenClosed, err := strconv.Atoi(value[3])
	require.NoError(t, err)
	pages := predicate(stages[9], "condition")

	filterLogs := intakeLogPredicate(t, state.Inputs["filter"].StringValue())
	extractors := make(map[string]string)
	for label, expression := range state.Inputs["labelExtractors"].ObjectValue() {
		field, prefix := strings.CutPrefix(expression.StringValue(), "EXTRACT(")
		field, suffix := strings.CutSuffix(field, ")")
		require.True(t, prefix && suffix && field != "", "unsupported log extractor %q", expression.StringValue())
		extractors["metric."+string(label)] = field
	}
	decideMinute := func(logs ...map[string]string) map[string]bool {
		groups := make(map[string]int)
		for _, record := range logs {
			if !filterLogs(record) {
				continue
			}
			report := map[string]string{
				"metric.type":   "logging.googleapis.com/user/" + state.Name + "-physical",
				"resource.type": record["resource.type"],
				"val()":         "1",
			}
			for key, value := range record {
				if label, ok := strings.CutPrefix(key, "resource.labels."); ok {
					report["resource."+label] = value
				}
			}
			for key, field := range extractors {
				report[key] = record[field]
			}
			if report["resource.type"] != resourceType || report["metric.type"] != metricType ||
				!inScope(report) || !hasState(report) || !hasReports(report) {
				continue
			}
			result := whenClosed
			if isOpen(report) {
				result = whenOpen
			}
			key := report[group[1]]
			if previous, ok := groups[key]; !ok || previous < result {
				groups[key] = result
			}
		}
		decisions := make(map[string]bool)
		for key, result := range groups {
			decisions[key] = pages(map[string]string{"val()": strconv.Itoa(result)})
		}
		return decisions
	}

	lane := open["jsonPayload.lane"]
	openUnreconciled := intakeRowWith(open, "jsonPayload.measurement", "unreconciled")
	closed := intakeRowWith(open, "jsonPayload.state", "closed")
	closed["jsonPayload.count"] = "0"
	closedUnreconciled := intakeRowWith(closed, "jsonPayload.measurement", "unreconciled")
	require.Equal(t, map[string]bool{lane: true}, decideMinute(open), "a committed open report pages")
	require.Equal(t, map[string]bool{lane: true}, decideMinute(openUnreconciled), "unavailable reconciliation does not clear an open incident")
	require.Equal(t, map[string]bool{lane: true}, decideMinute(intakeRowWith(openUnreconciled, "jsonPayload.transport", "untrusted")),
		"a rejected record does not suppress an already-open lane report")
	require.Equal(t, map[string]bool{lane: false}, decideMinute(closed), "a credible close emits a clear decision")
	require.Equal(t, map[string]bool{lane: true}, decideMinute(
		intakeRowWith(openUnreconciled, "resource.labels.revision_name", "revision-one"),
		intakeRowWith(closed, "resource.labels.revision_name", "revision-two")),
		"two revisions still produce one decision, with open taking precedence")
	require.Empty(t, decideMinute(), "silence emits no decision")
	require.Empty(t, decideMinute(closedUnreconciled), "a close without reconciliation emits no decision")
	require.Empty(t, decideMinute(intakeRowWith(open, "jsonPayload.state", "unknown")), "unknown state emits no decision")
	require.Empty(t, decideMinute(intakeRowWith(open, "jsonPayload.count", "-1")), "invalid counts do not produce state reports")
	foreignLane := "ci"
	if lane == "ci" {
		foreignLane = "other"
	}
	for field, foreign := range map[string]string{
		"resource.type":                "k8s_container",
		"logName":                      "projects/example-intake/logs/run.googleapis.com%2Fstderr",
		"resource.labels.project_id":   "other-intake",
		"resource.labels.service_name": "other-evaluator",
		"resource.labels.location":     "europe-west1",
		"jsonPayload.lane":             foreignLane,
	} {
		require.Empty(t, decideMinute(intakeRowWith(open, field, foreign)), "foreign %s", field)
	}
}
