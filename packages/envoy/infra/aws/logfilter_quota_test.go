package aws_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// subscriptionFilterType is a log subscription filter, which counts against the regex quota beside
// the metric filters.
const subscriptionFilterType = "aws:cloudwatch/logSubscriptionFilter:LogSubscriptionFilter"

// regexTerm is a regular expression in a CloudWatch Logs filter pattern: text between two `%`.
var regexTerm = regexp.MustCompile(`%[^%]+%`)

// maxRegexFilters is how many filter patterns holding a regular expression CloudWatch Logs takes
// on one log group, metric and subscription filters together: it refuses the next with
// LimitExceededException ("Quotas" in
// https://docs.aws.amazon.com/AmazonCloudWatch/latest/logs/FilterAndPatternSyntax.html).
const maxRegexFilters = 5

// regexFiltersByLogGroup is the filters of children holding a regular expression, by the log group
// each is on, and how many filters children holds in all.
func regexFiltersByLogGroup(t *testing.T, children map[string]pulumitest.Registration) (map[string][]string, int) {
	t.Helper()
	held, filters := map[string][]string{}, 0
	for name, c := range children {
		var group, pattern string
		switch c.Type {
		case metricFilterType:
			group, pattern = c.Inputs["logGroupName"].StringValue(), c.Inputs["pattern"].StringValue()
		case subscriptionFilterType:
			group, pattern = c.Inputs["logGroup"].StringValue(), c.Inputs["filterPattern"].StringValue()
		default:
			continue
		}
		require.NotEmpty(t, group, "%s names its log group", name)
		require.NotEmpty(t, pattern, "%s has a pattern", name)
		filters++
		if regexTerm.MatchString(pattern) {
			held[group] = append(held[group], name)
		}
	}
	return held, filters
}

// No AWS component puts more filter patterns holding a regular expression on one log group than
// CloudWatch Logs takes, since the apply's create of the next one fails. Each component is rendered
// from its defaults, from inputs that turn on every filter it can register (Dispatch's broker
// filter is the one optional filter), and from its oracle where it has one. No component takes a
// filter from the operator, so these renders are every filter a component can put on a log group.
// The listener's group holds five, which leaves no room for a filter an operator adds there that
// holds a regular expression.
func TestNoComponentPutsMoreRegexFiltersOnALogGroupThanCloudWatchTakes(t *testing.T) {
	for _, row := range []struct {
		name   string
		render func(t *testing.T) map[string]pulumitest.Registration
	}{
		{"aws:NatsService defaults", func(t *testing.T) map[string]pulumitest.Registration {
			_, children := runNats(t, minimalNatsArgs())
			return children
		}},
		{"aws:NatsService every input", func(t *testing.T) map[string]pulumitest.Registration {
			_, children := runNats(t, exampleArgs())
			return children
		}},
		{"aws:WebhookListener defaults", func(t *testing.T) map[string]pulumitest.Registration {
			return runListenerWithRandom(t, minimalListenerArgs())
		}},
		{"aws:WebhookListener every webhook", func(t *testing.T) map[string]pulumitest.Registration {
			children, _ := runListenerOK(t, exampleListenerArgs())
			return children
		}},
		{"aws:Dispatch defaults", func(t *testing.T) map[string]pulumitest.Registration {
			children, err := runDefaultDispatch(t, minimalDispatchArgs())
			require.NoError(t, err)
			return children
		}},
		{"aws:Dispatch every optional piece, the broker filter among them", func(t *testing.T) map[string]pulumitest.Registration {
			children, err := runDefaultDispatch(t, listenerDispatchArgs())
			require.NoError(t, err)
			return children
		}},
		{"aws:Dispatch oracle", func(t *testing.T) map[string]pulumitest.Registration {
			m := newDispatchMocks(t, "oracle/dispatch.values.json")
			c := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
			c.args.Adopt = true
			require.NoError(t, runDispatch(t, m, c.args, true))
			return componentChildren(t, m)
		}},
		{"aws:SecretsBroker defaults", func(t *testing.T) map[string]pulumitest.Registration {
			children, err := runDefaultBroker(t, minimalBrokerArgs())
			require.NoError(t, err)
			return children
		}},
		{"aws:SecretsBroker oracle", func(t *testing.T) map[string]pulumitest.Registration {
			m := newBrokerMocks(t)
			args, _ := brokerArgsFromValues(t)
			args.Adopt = true
			require.NoError(t, runBroker(t, m, args))
			return brokerChildren(t, m)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			held, filters := regexFiltersByLogGroup(t, row.render(t))
			require.NotZero(t, filters, "the render registers its log filters")
			for group, names := range held {
				slices.Sort(names)
				t.Logf("%s: %d of %d filter patterns holding a regular expression: %s", group, len(names), maxRegexFilters, strings.Join(names, ", "))
				require.LessOrEqual(t, len(names), maxRegexFilters,
					"the filters on %s whose patterns hold a regular expression, past the %d CloudWatch Logs takes on one log group: %s",
					group, maxRegexFilters, strings.Join(names, ", "))
			}
		})
	}
}
