package gcp_test

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
)

func webhookIntakeRoutedConditions(t *testing.T, alarm pulumitest.Registration, severity, route string) []resource.PropertyValue {
	t.Helper()
	require.True(t, alarm.Inputs["enabled"].BoolValue(), alarm.Name)
	require.Equal(t, severity, alarm.Inputs["severity"].StringValue(), alarm.Name)
	channels := alarm.Inputs["notificationChannels"].ArrayValue()
	input := webhookIntakeTestInputs()[route].AsArray().AsSlice()
	require.Len(t, channels, len(input), alarm.Name)
	for i, channel := range input {
		require.Equal(t, channel.AsString(), channels[i].StringValue(), alarm.Name)
	}
	conditions := alarm.Inputs["conditions"]
	require.True(t, conditions.IsArray(), alarm.Name)
	return conditions.ArrayValue()
}

func webhookIntakeRoutedCondition(t *testing.T, alarm pulumitest.Registration, severity, route string) resource.PropertyMap {
	t.Helper()
	conditions := webhookIntakeRoutedConditions(t, alarm, severity, route)
	require.Len(t, conditions, 1, alarm.Name)
	require.True(t, conditions[0].IsObject(), alarm.Name)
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

func TestWebhookIntakeBacklogPagesUseNativePubSubMetrics(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntake(t, nil)
	require.NoError(t, err)

	const metric = "pubsub.googleapis.com/subscription/num_unacked_messages_by_region"
	project := webhookIntakeTestInputs()["project"].AsString()
	lanes := []struct {
		name      string
		threshold float64
	}{
		{"ci", 1000},
		{"other", 20},
	}
	for _, lane := range lanes {
		t.Run(lane.name, func(t *testing.T) {
			name := "example-" + lane.name
			alarm := m.Named(t, webhookIntakeTestAlertPolicy, name+"-backlog")
			require.Equal(t, resource.NewProperty("Webhook intake "+lane.name+" backlog"), alarm.Inputs["displayName"])
			native := webhookIntakeRoutedCondition(t, alarm, "CRITICAL", "pageNotificationChannels")["conditionThreshold"]
			require.True(t, native.IsObject(), "%s must page on a native metric threshold", alarm.Name)
			threshold := native.ObjectValue()

			subscription := m.Named(t, webhookIntakeTestSubscription, name)
			physicalName := webhookIntakePhysicalName(subscription.Name, "subscriptions")
			require.Equal(t, resource.NewProperty(project), alarm.Inputs["project"])
			filter := threshold["filter"]
			require.True(t, filter.IsString())
			require.ElementsMatch(t, intakeSubscriptionFilterTerms(metric, project, physicalName), strings.Split(filter.StringValue(), " AND "))
			require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, subscription))
			require.Equal(t, resource.NewProperty("COMPARISON_GT"), threshold["comparison"])
			require.Equal(t, resource.NewProperty(lane.threshold), threshold["thresholdValue"])
			require.Equal(t, resource.NewProperty("120s"), threshold["duration"])
			require.Equal(t, resource.NewProperty("EVALUATION_MISSING_DATA_NO_OP"), threshold["evaluationMissingData"])
			require.True(t, alarm.Inputs["alertStrategy"].IsNull(), "the lane uses the provider's default alert strategy")

			requireIntakeRegionalTotal(t, threshold["aggregations"])
		})
	}

	t.Run("missing_metric", func(t *testing.T) {
		blind := m.Named(t, webhookIntakeTestAlertPolicy, "example-backlog-blind")
		require.Equal(t, resource.NewProperty("Webhook intake backlog measurement unavailable"), blind.Inputs["displayName"])
		require.Equal(t, resource.NewProperty(project), blind.Inputs["project"])
		require.Equal(t, resource.NewProperty("OR"), blind.Inputs["combiner"])
		conditions := webhookIntakeRoutedConditions(t, blind, "CRITICAL", "pageNotificationChannels")
		var observed [][]string
		for _, condition := range conditions {
			require.True(t, condition.IsObject(), blind.Name)
			absence := condition.ObjectValue()["conditionAbsent"]
			require.True(t, absence.IsObject(), "%s must page on native metric absence", blind.Name)
			absent := absence.ObjectValue()
			require.Equal(t, resource.NewProperty("300s"), absent["duration"])
			requireIntakeRegionalTotal(t, absent["aggregations"])
			filter := absent["filter"]
			require.True(t, filter.IsString())
			terms := strings.Split(filter.StringValue(), " AND ")
			slices.Sort(terms)
			observed = append(observed, terms)
		}
		require.Len(t, conditions, len(lanes))
		var expected [][]string
		for _, lane := range lanes {
			subscription := m.Named(t, webhookIntakeTestSubscription, "example-"+lane.name)
			require.Contains(t, blind.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, subscription))
			physicalName := webhookIntakePhysicalName(subscription.Name, "subscriptions")
			terms := intakeSubscriptionFilterTerms(metric, project, physicalName)
			slices.Sort(terms)
			expected = append(expected, terms)
		}
		require.ElementsMatch(t, expected, observed)
	})
}

func intakeSubscriptionFilterTerms(metric, project, subscription string) []string {
	return []string{
		fmt.Sprintf(`metric.type = %q`, metric),
		`resource.type = "pubsub_subscription"`,
		fmt.Sprintf(`resource.labels.project_id = %q`, project),
		fmt.Sprintf(`resource.labels.subscription_id = %q`, subscription),
	}
}

func requireIntakeRegionalTotal(t *testing.T, aggregations resource.PropertyValue) {
	t.Helper()
	require.True(t, aggregations.IsArray())
	stages := aggregations.ArrayValue()
	require.Len(t, stages, 1)
	require.True(t, stages[0].IsObject())
	regions := stages[0].ObjectValue()
	require.Equal(t, resource.NewProperty("60s"), regions["alignmentPeriod"])
	require.Equal(t, resource.NewProperty("ALIGN_MIN"), regions["perSeriesAligner"])
	require.Equal(t, resource.NewProperty("REDUCE_SUM"), regions["crossSeriesReducer"])
	groups := regions["groupByFields"]
	require.True(t, groups.IsNull() || (groups.IsArray() && len(groups.ArrayValue()) == 0),
		"all regions contribute to one subscription total")
}

func TestWebhookIntakeFailedSubscriptionNotifiesOnFirstMessage(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntake(t, nil)
	require.NoError(t, err)

	subscription := m.Named(t, webhookIntakeTestSubscription, "example-failed")
	alarm := m.Named(t, webhookIntakeTestAlertPolicy, "example-failed-backlog")
	native := webhookIntakeRoutedCondition(t, alarm, "WARNING", "failedNotificationChannels")["conditionThreshold"]
	require.True(t, native.IsObject())
	condition := native.ObjectValue()
	filter := condition["filter"]
	require.True(t, filter.IsString())
	require.ElementsMatch(t, intakeSubscriptionFilterTerms(
		"pubsub.googleapis.com/subscription/num_undelivered_messages",
		webhookIntakeTestInputs()["project"].AsString(),
		webhookIntakePhysicalName(subscription.Name, "subscriptions"),
	), strings.Split(filter.StringValue(), " AND "))
	require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, subscription))
	require.Equal(t, "COMPARISON_GT", condition["comparison"].StringValue())
	require.Equal(t, "0s", condition["duration"].StringValue())
	threshold := condition["thresholdValue"]
	if threshold.IsNull() {
		threshold = resource.NewNumberProperty(0)
	}
	require.False(t, 0 > threshold.NumberValue(), "an empty failed subscription stays quiet")
	require.True(t, 1 > threshold.NumberValue(), "the first failed copy sends a notice")
	aggregations := condition["aggregations"].ArrayValue()
	require.Len(t, aggregations, 1)
	require.Equal(t, resource.NewProperty("ALIGN_MAX"), aggregations[0].ObjectValue()["perSeriesAligner"])
}

type intakePredicate func(map[string]string) bool

var intakeToken = regexp.MustCompile(`^\s*(==|>=|<=|=~|"(?:[^"\\]|\\.)*"|'[^']*'|[A-Za-z_][A-Za-z0-9_.]*|[0-9]+|[=><(),])`)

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

func (p *intakeClause) expression() intakePredicate {
	return p.join("AND", true, func() intakePredicate {
		return p.join("OR", false, p.term)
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

func (p *intakeClause) term() intakePredicate {
	if p.accept("(") {
		matches := p.expression()
		p.expect(")")
		return matches
	}
	field := p.take()
	if field == "log_id" {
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
	require.NotEqual(p.t, "==", operator, "Cloud Logging uses = for equality")
	if operator == "=" && p.accept("(") {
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
	return p.comparison(field, operator, p.value(), true)
}

func (p *intakeClause) comparison(field, operator, value string, logging bool) intakePredicate {
	p.t.Helper()
	switch operator {
	case "=":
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
	matches := p.expression()
	require.Empty(t, p.tokens, "unconsumed log filter tokens")
	return matches
}

func intakeRowWith(row map[string]string, field, value string) map[string]string {
	clone := maps.Clone(row)
	clone[field] = value
	return clone
}

var intakePromQLSeries = regexp.MustCompile(`\{[^{}]*\}`)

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
