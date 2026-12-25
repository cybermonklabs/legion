package check

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

var scrapeLabels = append([]string{"project_id", "cluster", "namespace"}, targetLabels...)

func startSamples(t *testing.T, file string) map[string][]labels.Labels {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	samples := make(map[string][]labels.Labels)
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		metric, value, ok := strings.Cut(line, " ")
		if !ok || value != "0" {
			t.Fatalf("%s: %q is no sample served at 0", file, line)
		}
		sample, err := promql.ParseMetric(metric)
		if err != nil {
			t.Fatalf("%s: %q does not parse: %v", file, line, err)
		}
		name := sample.Get(labels.MetricName)
		samples[name] = append(samples[name], sample)
	}
	return samples
}

func selectsSample(vs *parser.VectorSelector, sample labels.Labels) bool {
	for _, m := range vs.LabelMatchers {
		if m.Name != labels.MetricName && !slices.Contains(scrapeLabels, m.Name) && !m.Matches(sample.Get(m.Name)) {
			return false
		}
	}
	return true
}

func startProblems(rules []rule, served map[string]servedBy, samples map[string][]labels.Labels) []string {
	var problems []string
	for _, r := range rules {
		if r.source.Owner != catchupOwner {
			continue
		}
		parser.Inspect(r.expr, func(node parser.Node, _ []parser.Node) error {
			call, ok := node.(*parser.Call)
			if !ok || call.Func.Name != "increase" {
				return nil
			}
			for _, arg := range call.Args {
				m, ok := arg.(*parser.MatrixSelector)
				if !ok {
					continue
				}
				vs, ok := m.VectorSelector.(*parser.VectorSelector)
				if !ok {
					continue
				}
				name := metricName(vs)
				if by, ok := served[name]; ok && !slices.ContainsFunc(samples[name], func(sample labels.Labels) bool { return selectsSample(vs, sample) }) {
					problems = append(problems, fmt.Sprintf("%s: it reads the increase of %s, and %s lists no sample of it at the start that the selector matches", r.source.Name, vs, by.file))
				}
			}
			return nil
		})
	}
	return problems
}

// Each series of catch-up's that a catch-up rule reads through increase() is served from
// catch-up's start, at 0, with a sample the rule's selector matches: increase() sees no rise in a
// series whose first sample is already 1, so a rule that alerts at a first count would miss it.
func TestEveryIncreaseACatchupRuleReadsIsServedAtZeroFromTheStart(t *testing.T) {
	t.Parallel()
	_, rules := freshRender(t)
	if problems := startProblems(rules, readServedLists(t, servedBy{"catchup", catchupSeries}), startSamples(t, catchupSeries)); len(problems) > 0 {
		t.Fatalf("the rules of %s:\n%s", rulesFile, strings.Join(problems, "\n"))
	}
}

// The start check takes a sample only where the selector matches it, the scrape's labels set
// aside, and checks only catch-up's rules and its own series.
func TestTheStartCheckNamesAnIncreaseWithNoMatchingStartSample(t *testing.T) {
	t.Parallel()
	served := map[string]servedBy{"envoy_catchup_fixture_total": {"catchup", "fixture"}}
	samples := map[string][]labels.Labels{"envoy_catchup_fixture_total": {labels.FromStrings(labels.MetricName, "envoy_catchup_fixture_total", "kind", "served")}}
	for _, row := range []struct {
		expr  string
		owned bool
		named bool
	}{
		{`sum(increase(envoy_catchup_fixture_total{project_id="test-project",kind="served"}[5m])) > 0`, true, false},
		{`sum(increase(envoy_catchup_fixture_total{kind=~"served|other"}[5m])) > 0`, true, false},
		{`sum(increase(envoy_catchup_fixture_total{kind="other"}[5m])) > 0`, true, true},
		{`sum(increase(envoy_catchup_unlisted_total[5m])) > 0`, true, false},
		{`sum(increase(envoy_catchup_fixture_total{kind="other"}[5m])) > 0`, false, false},
	} {
		r := parseExprRule(t, "EnvoyCatchupStartFixture", row.expr)
		if !row.owned {
			r.source.Owner = ""
		}
		if problems := startProblems([]rule{r}, served, samples); (len(problems) > 0) != row.named {
			t.Errorf("the start check of %q with owner %q names %q, want a problem %t", row.expr, r.source.Owner, problems, row.named)
		}
	}
}
