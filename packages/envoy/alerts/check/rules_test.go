// Package check holds the alert rules' expression tests. Each parses every rule of a fresh render
// of packages/envoy/alerts/delivery.rules.yaml with Prometheus's own PromQL parser, of the release
// whose promtool runs the rule tests. packages/envoy/alerts/README.md, "The check module", says why
// they are a module of their own, and packages/envoy/alerts/test-rules.sh runs the four of them by
// name with GOWORK=off.
package check

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/alertrules"
)

var (
	rulesFile      = filepath.Join("..", "delivery.rules.yaml")
	ruleTestsFile  = filepath.Join("..", "delivery.rules.test.yaml")
	listenerSeries = filepath.Join("..", "..", "cmd", "listener", "testdata", "served-series.txt")
	probeSeries    = filepath.Join("..", "..", "cmd", "envoy-probe", "testdata", "served-series.txt")
	catchupSeries  = filepath.Join("..", "..", "cmd", "catchup", "testdata", "served-series.txt")
<<<<<<< 616ba38d3b96766bd8a7cc5d02dbac222d4d765f
	fanoutSeries   = filepath.Join("..", "..", "cmd", "fanout", "testdata", "served-series.txt")
=======
	roleSeries     = filepath.Join("..", "..", "internal", "roleservice", "server", "testdata", "served-series.txt")
>>>>>>> 482b7d13d1daee8dc0b627815267e551cb4dc0b3
	ciTools        = filepath.Join("..", "..", "..", "..", ".github", "ci-tools.yaml")
)

var deploymentSeries = []string{"kube_deployment_spec_replicas", "kube_deployment_status_replicas_available"}

const kubeStateMetrics = "kube-state-metrics"

const renderedFile = "delivery.rules.rendered.yaml"

<<<<<<< 616ba38d3b96766bd8a7cc5d02dbac222d4d765f
const evaluationInterval = 30 * time.Second

var scrapeIntervals = map[string]time.Duration{
	"listener":       time.Minute,
	"probe":          10 * time.Second,
	"read service":   30 * time.Second,
	"fan-out":        30 * time.Second,
	kubeStateMetrics: 30 * time.Second,
}
=======
const (
	evaluationInterval = 30 * time.Second
	probeInterval      = 10 * time.Second
	listenerInterval   = time.Minute
	catchupInterval    = 30 * time.Second
	roleInterval       = time.Minute
)
>>>>>>> 482b7d13d1daee8dc0b627815267e551cb4dc0b3

var targetLabels = []string{"pod", "instance"}

var labelsTheScrapeAdds = []string{"project_id", "location", "cluster", "namespace", "job", "instance", "pod"}

const prometheusModule = "github.com/prometheus/prometheus"

var promql = parser.NewParser(parser.Options{})

type rule struct {
	source alertrules.Rule
	expr   parser.Expr
}

func freshRender(t *testing.T) (alertrules.File, []rule) {
	t.Helper()
	file, err := alertrules.Load(rulesFile)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	group, err := file.Render(nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	rules := make([]rule, len(group.Rules))
	for i, r := range group.Rules {
		expr, err := promql.ParseExpr(r.Expr)
		if err != nil {
			t.Fatalf("%s: the rendered expression %q does not parse: %v", r.Alert, r.Expr, err)
		}
		rules[i] = rule{source: file.Rules[i], expr: expr}
	}
	return file, rules
}

type servedBy struct {
	program, file string
	samples       []labels.Labels
}

func (by *servedBy) carries(label, value string) bool {
	return slices.ContainsFunc(by.samples, func(s labels.Labels) bool { return s.Get(label) == value })
}

func servedSeries(t *testing.T) map[string]*servedBy {
	t.Helper()
<<<<<<< 616ba38d3b96766bd8a7cc5d02dbac222d4d765f
	series := map[string]*servedBy{}
	for _, name := range deploymentSeries {
		series[name] = &servedBy{program: kubeStateMetrics}
	}
	for _, list := range []servedBy{
		{program: "listener", file: listenerSeries}, {program: "probe", file: probeSeries},
		{program: "read service", file: catchupSeries}, {program: "fan-out", file: fanoutSeries},
	} {
=======
	series := map[string]*servedBy{deploymentSeries: {program: "read service"}}
	for _, list := range []servedBy{{program: "listener", file: listenerSeries}, {program: "probe", file: probeSeries}, {program: "read service", file: catchupSeries}, {program: "role service", file: roleSeries}} {
>>>>>>> 482b7d13d1daee8dc0b627815267e551cb4dc0b3
		raw, err := os.ReadFile(list.file)
		if err != nil {
			t.Fatalf("read %s: %v", list.file, err)
		}
		var samples []labels.Labels
		for line := range strings.Lines(string(raw)) {
			if line = strings.TrimSpace(line); line == "" {
				continue
			}
			if !strings.HasPrefix(line, "#") {
				sample, err := promql.ParseMetric(line)
				if err != nil {
					t.Fatalf("%s: %q is neither a `# TYPE <name> <type>` line nor a sample's series: %v", list.file, line, err)
				}
				samples = append(samples, sample)
				continue
			}
			fields := strings.Fields(line)
			if len(fields) != 4 || fields[0] != "#" || fields[1] != "TYPE" {
				t.Fatalf("%s: %q is no `# TYPE <name> <type>` line", list.file, line)
			}
			names := []string{fields[2]}
			if fields[3] == "histogram" {
				names = []string{fields[2] + "_bucket", fields[2] + "_sum", fields[2] + "_count"}
			}
			for _, name := range names {
				series[name] = &servedBy{program: list.program, file: list.file}
			}
		}
		for _, sample := range samples {
			by, ok := series[sample.Get(labels.MetricName)]
			if !ok || by.file != list.file {
				t.Fatalf("%s: the sample %s is of no series a `# TYPE` line of the file declares", list.file, sample)
			}
			by.samples = append(by.samples, sample)
		}
	}
	return series
}

const (
	outcomeLabel    = "outcome"
	deploymentLabel = "deployment"
)

func metricName(vs *parser.VectorSelector) (string, bool) {
	var named []*labels.Matcher
	for _, m := range vs.LabelMatchers {
		if m.Name == labels.MetricName {
			named = append(named, m)
		}
	}
	if len(named) != 1 || named[0].Type != labels.MatchEqual {
		return "", false
	}
	return named[0].Value, true
}

func selectorProblems(rule string, vs *parser.VectorSelector, served map[string]*servedBy) []string {
	name, named := metricName(vs)
	by, ok := served[name]
	switch {
	case !named:
		return []string{fmt.Sprintf("%s: the selector %s names its series by other than exactly one %s matcher, an equality", rule, vs, labels.MetricName)}
	case !ok:
<<<<<<< 616ba38d3b96766bd8a7cc5d02dbac222d4d765f
		return []string{fmt.Sprintf("%s: it names the series %s, which none of the listener (%s), the probe (%s), the read service (%s) and fan-out (%s) serves", rule, name, listenerSeries, probeSeries, catchupSeries, fanoutSeries)}
	case slices.Contains(deploymentSeries, name):
		return deploymentProblems(rule, vs, name)
=======
		return []string{fmt.Sprintf("%s: it names the series %s, which none of the listener (%s), the probe (%s), the read service (%s) and the role service (%s) serves", rule, name, listenerSeries, probeSeries, catchupSeries, roleSeries)}
	case name == deploymentSeries:
		return deploymentProblems(rule, vs)
>>>>>>> 482b7d13d1daee8dc0b627815267e551cb4dc0b3
	}
	return matcherProblems(rule, vs, name, by)
}

func deploymentProblems(rule string, vs *parser.VectorSelector, name string) []string {
	var problems []string
	for _, m := range vs.LabelMatchers {
		if m.Name != labels.MetricName && m.Name != deploymentLabel && !slices.Contains(labelsTheScrapeAdds, m.Name) {
			problems = append(problems, fmt.Sprintf("%s: its matcher %s reads the label %s of %s, whose labels no list holds: a rule selects that series by %s and the labels the scrape adds alone", rule, m, m.Name, name, deploymentLabel))
		}
	}
	return problems
}

func matcherProblems(rule string, vs *parser.VectorSelector, name string, by *servedBy) []string {
	var problems []string
	for _, m := range vs.LabelMatchers {
		if m.Name == labels.MetricName || slices.Contains(labelsTheScrapeAdds, m.Name) {
			continue
		}
		values := []string{m.Value}
		if m.Type == labels.MatchRegexp || m.Type == labels.MatchNotRegexp {
			if values = m.SetMatches(); values == nil {
				problems = append(problems, fmt.Sprintf("%s: its matcher %s is a regular expression whose values this test cannot list: write each value it selects or excludes in an alternation, a|b", rule, m))
				continue
			}
		}
		for _, v := range values {
			if !by.carries(m.Name, v) {
				problems = append(problems, fmt.Sprintf("%s: its matcher %s names %s=%q, which no sample of %s carries in %s, the %s's scrape", rule, m, m.Name, v, name, by.file, by.program))
			}
		}
	}
	return problems
}

// Each series a rule's expression names, by exactly one __name__ matcher of its selector, an
<<<<<<< 616ba38d3b96766bd8a7cc5d02dbac222d4d765f
// equality, is one the listener, the probe, the read service or fan-out serves, or
// one that kube-state-metrics serves of a Deployment (deploymentSeries). Each value a label matcher
=======
// equality, is one the listener, the probe, the read service or the role service
// serves, or the one that kube-state-metrics serves of the read service's Deployment. Each value a label matcher
>>>>>>> 482b7d13d1daee8dc0b627815267e551cb4dc0b3
// of it selects or excludes is that label's value on a sample the program's list holds for the series,
// from its scrape, where a sample without the label reads "", and each rule's thresholds are its
// parameters, each compared at its production value. A matcher on a label the scrape adds, not the process
// (labelsTheScrapeAdds, Managed Prometheus's target labels), is not read against the list, which
// holds the process's own labels only. No list holds the labels of kube-state-metrics's series, so a
// matcher of it names the label deployment or one the scrape adds, any other label is refused, and no
// value is read. For each other series, a regular expression's values are the strings
// labels.Matcher.SetMatches lists for it, and one whose values it cannot list is refused.
// Control: the selector of a served series by its __name__ equality passes, and so does it with
// namespace="${namespace}"; the same selector with a second __name__ matcher, __name__=~".+",
// fails, and so does a selector of a served series with a value of one of its own labels that no
// sample carries, one with a regular expression on that label whose values cannot be listed, and one
// of the Deployment's series with a matcher on outcome.
func TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter(t *testing.T) {
	t.Parallel()
	file, rules := freshRender(t)
	served := servedSeries(t)
	t.Run("control", func(t *testing.T) {
		t.Parallel()
		name := slices.Min(slices.Collect(maps.Keys(served)))
		labelled, label := servedLabel(t, served)
		for _, control := range []struct {
			selector string
			fails    bool
		}{
			{selector: fmt.Sprintf("{__name__=%q}", name)},
			{selector: fmt.Sprintf("{__name__=%q,namespace=\"${namespace}\"}", name)},
			{selector: fmt.Sprintf("{__name__=%q,__name__=~\".+\"}", name), fails: true},
			{selector: fmt.Sprintf("{__name__=%q,%s=\"no-sample-carries-this\"}", labelled, label), fails: true},
			{selector: fmt.Sprintf("{__name__=%q,%s=~\".+\"}", labelled, label), fails: true},
			{selector: fmt.Sprintf("{__name__=%q,%s=\"unavailable\"}", deploymentSeries[0], outcomeLabel), fails: true},
		} {
			expr, err := promql.ParseExpr(control.selector)
			if err != nil {
				t.Fatalf("the control selector %s does not parse: %v", control.selector, err)
			}
			vs, ok := expr.(*parser.VectorSelector)
			if !ok {
				t.Fatalf("the control selector %s parses as a %T", control.selector, expr)
			}
			if problems := selectorProblems("control", vs, served); (len(problems) > 0) != control.fails {
				t.Errorf("the selector %s finds the problems %q; want it failing: %t", control.selector, problems, control.fails)
			}
		}
	})
	var problems []string
	for _, r := range rules {
		parser.Inspect(r.expr, func(node parser.Node, _ []parser.Node) error {
			if vs, ok := node.(*parser.VectorSelector); ok {
				problems = append(problems, selectorProblems(r.source.Name, vs, served)...)
			}
			return nil
		})
		_, thresholdProblems := thresholds(file, r)
		problems = append(problems, thresholdProblems...)
	}
	if len(problems) > 0 {
		t.Fatalf("the rules of %s:\n%s", rulesFile, strings.Join(problems, "\n"))
	}
}

func servedLabel(t *testing.T, served map[string]*servedBy) (string, string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(served)) {
		for _, sample := range served[name].samples {
			label := ""
			sample.Range(func(l labels.Label) {
				if label == "" && l.Name != labels.MetricName {
					label = l.Name
				}
			})
			if label != "" {
				return name, label
			}
		}
	}
	t.Fatal("no served series carries a label of its own")
	return "", ""
}

// Each rule's expression aggregates away the scrape's target labels: no result of it carries pod
// or instance, as far as targetLabelsKept can show from the expression's syntax.
func TestEveryRuleAggregatesAwayTargetLabels(t *testing.T) {
	t.Parallel()
	_, rules := freshRender(t)
	var problems []string
	for _, r := range rules {
		if kept := targetLabelsKept(r.expr); kept != nil {
			problems = append(problems, fmt.Sprintf("%s: this test cannot show that no result of %s carries %s: aggregate them away with sum, min, max, avg, count or group by labels that name neither", r.source.Name, kept, strings.Join(targetLabels, " or ")))
		}
	}
	if len(problems) > 0 {
		t.Fatalf("the rules of %s:\n%s", rulesFile, strings.Join(problems, "\n"))
	}
}

<<<<<<< 616ba38d3b96766bd8a7cc5d02dbac222d4d765f
// The rule tests name the committed render and evaluate every 30 s, each group gives one program's
// series at that program's scrape interval (scrapeIntervals), and each rule has a
// group whose input passes its production threshold, where its alert fires after an empty alert
// list at every evaluation before, and a group whose input stands at that threshold, where its
// alert list is empty. A group shows where its input stands by a promql_expr_test of the expression
// the rule compares with its threshold, at the evaluation its alert_rule_test names.
=======
// The rule tests name the committed render and evaluate every 30 s, each group gives the listener's
// or the role service's series every 60 s, the probe's every 10 s, or the read service's
// every 30 s, and each rule has a group whose input passes its production threshold, where its alert
// fires after an empty alert list at every evaluation before, and a group whose input stands at that
// threshold, where its alert list is empty. A group shows where its input stands by a
// promql_expr_test of the expression the rule compares with its threshold, at the evaluation its
// alert_rule_test names.
>>>>>>> 482b7d13d1daee8dc0b627815267e551cb4dc0b3
func TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot(t *testing.T) {
	t.Parallel()
	file, rules := freshRender(t)
	served := servedSeries(t)
	raw, err := os.ReadFile(ruleTestsFile)
	if err != nil {
		t.Fatalf("read %s: %v", ruleTestsFile, err)
	}
	var tests ruleTests
	if err := yaml.Unmarshal(raw, &tests); err != nil {
		t.Fatalf("decode %s: %v", ruleTestsFile, err)
	}
	var problems []string
	if !slices.Equal(tests.RuleFiles, []string{renderedFile}) {
		problems = append(problems, fmt.Sprintf("its rule_files are %q, and the rule tests run on the committed render alone, %s", tests.RuleFiles, renderedFile))
	}
	if d, err := duration(tests.EvaluationInterval); err != nil || d != evaluationInterval {
		problems = append(problems, fmt.Sprintf("its evaluation_interval is %q, and the rules are evaluated every %s", tests.EvaluationInterval, evaluationInterval))
	}
	ruleNames := make(map[string]bool, len(rules))
	for _, r := range rules {
		ruleNames[r.source.Name] = true
	}
	groups := make([]testGroup, len(tests.Tests))
	for i, g := range tests.Tests {
		var groupProblems []string
		groups[i], groupProblems = readGroup(g, served, ruleNames)
		problems = append(problems, groupProblems...)
	}

	for _, r := range rules {
		name := r.source.Name
		fires := false
		for _, g := range groups {
			listed := g.alerts[name]
			first, ok := firstFiring(listed)
			if !ok {
				continue
			}
			fires = true
			for at := time.Duration(0); at < first; at += evaluationInterval {
				if _, ok := listed[at]; !ok {
					problems = append(problems, fmt.Sprintf("group %q: %s fires at %s, and lists no empty alert list at %s before it", g.name, name, model.Duration(first), model.Duration(at)))
				}
			}
		}
		if !fires {
			problems = append(problems, fmt.Sprintf("%s: no group lists its alert firing", name))
		}
		found, thresholdProblems := thresholds(file, r)
		problems = append(problems, thresholdProblems...)
		for _, th := range found {
			beyondFires, atQuiet := false, false
			for _, g := range groups {
				for at, values := range g.values[th.compared.String()] {
					fired, listed := g.alerts[name][at]
					if !listed {
						continue
					}
					beyond := slices.ContainsFunc(values, func(v float64) bool { return compare(th.op, v, th.value) })
					beyondFires = beyondFires || beyond && fired
					atQuiet = atQuiet || !beyond && slices.Contains(values, th.value) && !fired
				}
			}
			if !beyondFires {
				problems = append(problems, fmt.Sprintf("%s: no group gives %s a value past its production threshold (%s %v of parameter %s) in a promql_expr_test at an evaluation whose alert_rule_test lists the alert firing", name, th.compared, th.op, th.value, th.param))
			}
			if !atQuiet {
				problems = append(problems, fmt.Sprintf("%s: no group gives %s its production threshold, %v of parameter %s, and no value past it, in a promql_expr_test at an evaluation whose alert_rule_test lists an empty alert list", name, th.compared, th.value, th.param))
			}
		}
	}
	if len(problems) > 0 {
		t.Fatalf("the rule tests of %s:\n%s", ruleTestsFile, strings.Join(problems, "\n"))
	}
}

// The PromQL parser this module links is the release of the promtool the promtool row of
// .github/ci-tools.yaml installs: Prometheus tags its library v0.<minor+300>.<patch> for the
// release v3.<minor>.<patch>, so the tests parse as the rule tests' promtool evaluates.
func TestThePromQLParserIsTheReleaseOfThePromtoolRow(t *testing.T) {
	t.Parallel()
	row := promtoolVersion(t)
	parts := strings.Split(row, ".")
	numbers := make([]int, 0, len(parts))
	for _, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil {
			t.Fatalf("the promtool row of %s names version %q, which is no <major>.<minor>.<patch>", ciTools, row)
		}
		numbers = append(numbers, n)
	}
	if len(numbers) != 3 || numbers[0] != 3 {
		t.Fatalf("the promtool row of %s names Prometheus %s, and the library tag v0.<minor+300>.<patch> is that of a Prometheus 3 release: read the tag of the release's library again", ciTools, row)
	}
	want := fmt.Sprintf("v0.%d.%d", numbers[1]+300, numbers[2])
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("this test binary carries no build information, so it cannot read the version of the parser it links")
	}
	i := slices.IndexFunc(info.Deps, func(m *debug.Module) bool { return m.Path == prometheusModule })
	if i < 0 {
		t.Fatalf("this test binary links no module %s", prometheusModule)
	}
	linked := info.Deps[i]
	if linked.Replace != nil {
		t.Fatalf("%s is replaced by %s %s, which is no release's parser", prometheusModule, linked.Replace.Path, linked.Replace.Version)
	}
	if linked.Version != want {
		t.Fatalf("this module links the PromQL parser of %s %s, and the promtool row of %s names Prometheus %s, whose parser is %s: require %s in go.mod and run GOWORK=off go mod tidy here, or move the row to the parser's release", prometheusModule, linked.Version, ciTools, row, want, want)
	}
}

func promtoolVersion(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(ciTools)
	if err != nil {
		t.Fatalf("read %s: %v", ciTools, err)
	}
	var manifest struct {
		Tools []struct {
			Name    string `yaml:"name"`
			Version string `yaml:"version"`
		} `yaml:"tools"`
	}
	if err := yaml.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode %s: %v", ciTools, err)
	}
	for _, tool := range manifest.Tools {
		if tool.Name == "promtool" {
			return tool.Version
		}
	}
	t.Fatalf("%s holds no promtool row", ciTools)
	return ""
}

type threshold struct {
	param    string
	value    float64
	op       parser.ItemType
	compared parser.Expr
}

type comparison struct {
	number   float64
	op       parser.ItemType
	compared parser.Expr
}

func comparisons(expr parser.Expr) []comparison {
	var found []comparison
	parser.Inspect(expr, func(node parser.Node, _ []parser.Node) error {
		b, ok := node.(*parser.BinaryExpr)
		if !ok || !b.Op.IsComparisonOperator() {
			return nil
		}
		if n, ok := unparen(b.RHS).(*parser.NumberLiteral); ok {
			found = append(found, comparison{number: n.Val, op: b.Op, compared: b.LHS})
		} else if n, ok := unparen(b.LHS).(*parser.NumberLiteral); ok {
			found = append(found, comparison{number: n.Val, op: flipped(b.Op), compared: b.RHS})
		}
		return nil
	})
	return found
}

func thresholds(file alertrules.File, r rule) ([]threshold, []string) {
	name := r.source.Name
	params := slices.Sorted(maps.Keys(r.source.Params))
	markers := make(map[string]float64, len(params))
	markerParam := make(map[float64]string, len(params))
	for i, param := range params {
		marker := 1e6 + float64(i) + 0.5
		markers[param] = marker
		markerParam[marker] = param
	}
	group, err := file.Render(alertrules.Values{name: markers})
	if err != nil {
		return nil, []string{fmt.Sprintf("%s: a render with a marker for each parameter: %v", name, err)}
	}
	i := slices.IndexFunc(group.Rules, func(a alertrules.AlertingRule) bool { return a.Alert == name })
	marked, err := promql.ParseExpr(group.Rules[i].Expr)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s: the render with a marker for each parameter, %q, does not parse: %v", name, group.Rules[i].Expr, err)}
	}
	production, byMarker := comparisons(r.expr), comparisons(marked)
	if len(production) != len(byMarker) {
		return nil, []string{fmt.Sprintf("%s: its production render compares %d times and its render with markers %d times, so no comparison can be paired with its parameter", name, len(production), len(byMarker))}
	}
	var found []threshold
	var problems []string
	used := make(map[string]bool, len(params))
	for j, c := range byMarker {
		param, ok := markerParam[c.number]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: it compares %s with %v, a number written into the expression rather than a parameter", name, c.compared, c.number))
			continue
		}
		used[param] = true
		value := r.source.Params[param].Value
		if production[j].number != value {
			problems = append(problems, fmt.Sprintf("%s: its production render compares %s with %v, and its parameter %s has the production value %v", name, production[j].compared, production[j].number, param, value))
			continue
		}
		found = append(found, threshold{param: param, value: value, op: production[j].op, compared: production[j].compared})
	}
	for _, param := range params {
		if !used[param] {
			problems = append(problems, fmt.Sprintf("%s: its parameter %s is compared with nothing, and a threshold is a number the expression compares with", name, param))
		}
	}
	return found, problems
}

func unparen(e parser.Expr) parser.Expr {
	for {
		p, ok := e.(*parser.ParenExpr)
		if !ok {
			return e
		}
		e = p.Expr
	}
}

func flipped(op parser.ItemType) parser.ItemType {
	switch op {
	case parser.LSS:
		return parser.GTR
	case parser.GTR:
		return parser.LSS
	case parser.LTE:
		return parser.GTE
	case parser.GTE:
		return parser.LTE
	}
	return op
}

func compare(op parser.ItemType, a, b float64) bool {
	switch op {
	case parser.GTR:
		return a > b
	case parser.GTE:
		return a >= b
	case parser.LSS:
		return a < b
	case parser.LTE:
		return a <= b
	case parser.EQLC:
		return a == b
	case parser.NEQ:
		return a != b
	}
	return false
}

func targetLabelsKept(e parser.Expr) parser.Expr {
	switch n := e.(type) {
	case *parser.ParenExpr:
		return targetLabelsKept(n.Expr)
	case *parser.NumberLiteral:
		return nil
	case *parser.AggregateExpr:
		switch n.Op {
		case parser.SUM, parser.MIN, parser.MAX, parser.AVG, parser.COUNT, parser.GROUP:
			if !n.Without && !slices.ContainsFunc(n.Grouping, isTargetLabel) {
				return nil
			}
		}
	case *parser.Call:
		switch n.Func.Name {
		case "time":
			return nil
		case "absent", "absent_over_time":
			arg := n.Args[0]
			if m, ok := arg.(*parser.MatrixSelector); ok {
				arg = m.VectorSelector
			}
			if vs, ok := arg.(*parser.VectorSelector); ok && !slices.ContainsFunc(vs.LabelMatchers, func(m *labels.Matcher) bool {
				return m.Type == labels.MatchEqual && isTargetLabel(m.Name)
			}) {
				return nil
			}
		}
	case *parser.BinaryExpr:
		if kept := targetLabelsKept(n.LHS); kept != nil {
			return kept
		}
		return targetLabelsKept(n.RHS)
	}
	return e
}

func isTargetLabel(name string) bool { return slices.Contains(targetLabels, name) }

type ruleTests struct {
	RuleFiles          []string        `yaml:"rule_files"`
	EvaluationInterval string          `yaml:"evaluation_interval"`
	Tests              []ruleTestGroup `yaml:"tests"`
}

type ruleTestGroup struct {
	Name        string `yaml:"name"`
	Interval    string `yaml:"interval"`
	InputSeries []struct {
		Series string `yaml:"series"`
		Values string `yaml:"values"`
	} `yaml:"input_series"`
	AlertRuleTests []struct {
		EvalTime  string `yaml:"eval_time"`
		Alertname string `yaml:"alertname"`
		ExpAlerts []any  `yaml:"exp_alerts"`
	} `yaml:"alert_rule_test"`
	PromQLExprTests []struct {
		Expr       string `yaml:"expr"`
		EvalTime   string `yaml:"eval_time"`
		ExpSamples []struct {
			Value float64 `yaml:"value"`
		} `yaml:"exp_samples"`
	} `yaml:"promql_expr_test"`
}

type testGroup struct {
	name   string
	alerts map[string]map[time.Duration]bool
	values map[string]map[time.Duration][]float64
}

func readGroup(g ruleTestGroup, served map[string]*servedBy, ruleNames map[string]bool) (testGroup, []string) {
	group := testGroup{name: g.Name, alerts: map[string]map[time.Duration]bool{}, values: map[string]map[time.Duration][]float64{}}
	var problems []string
	programs := map[string]bool{}
	for _, s := range g.InputSeries {
		series, _, err := promql.ParseSeriesDesc(s.Series + " " + s.Values)
		if err != nil {
			problems = append(problems, fmt.Sprintf("group %q: the input series %s %q does not parse: %v", g.Name, s.Series, s.Values, err))
			continue
		}
		name := series.Get(labels.MetricName)
		by, ok := served[name]
		if !ok {
			problems = append(problems, fmt.Sprintf("group %q: no served-series list names its input series %s", g.Name, name))
			continue
		}
		if outcome := series.Get(outcomeLabel); outcome != "" && !by.carries(outcomeLabel, outcome) {
			problems = append(problems, fmt.Sprintf("group %q: the %s serves no outcome %s of its input series %s (%s)", g.Name, by.program, outcome, name, by.file))
		}
		programs[by.program] = true
	}
	if len(programs) > 1 {
		delete(programs, kubeStateMetrics)
	}
	interval, err := duration(g.Interval)
	switch scraped := slices.Sorted(maps.Keys(programs)); {
	case err != nil:
		problems = append(problems, fmt.Sprintf("group %q: its interval %q is no duration: %v", g.Name, g.Interval, err))
<<<<<<< 616ba38d3b96766bd8a7cc5d02dbac222d4d765f
	case len(scraped) != 1:
		problems = append(problems, fmt.Sprintf("group %q: its input series are those of %q, and a group gives one program's series, at that program's scrape interval", g.Name, scraped))
	case interval != scrapeIntervals[scraped[0]]:
		problems = append(problems, fmt.Sprintf("group %q: it gives the series of %s every %s, and they are scraped every %s", g.Name, scraped[0], model.Duration(interval), model.Duration(scrapeIntervals[scraped[0]])))
=======
	case len(programs) != 1:
		problems = append(problems, fmt.Sprintf("group %q: its input series are those of %q, and a group gives one program's series, at that program's scrape interval", g.Name, slices.Sorted(maps.Keys(programs))))
	case programs["probe"] && interval != probeInterval:
		problems = append(problems, fmt.Sprintf("group %q: it gives the probe's series every %s, and the probe is scraped every %s", g.Name, model.Duration(interval), model.Duration(probeInterval)))
	case programs["listener"] && interval != listenerInterval:
		problems = append(problems, fmt.Sprintf("group %q: it gives the listener's series every %s, and the listener is scraped every %s", g.Name, model.Duration(interval), model.Duration(listenerInterval)))
	case programs["read service"] && interval != catchupInterval:
		problems = append(problems, fmt.Sprintf("group %q: it gives the read service's series every %s, and the read service is scraped every %s", g.Name, model.Duration(interval), model.Duration(catchupInterval)))
	case programs["role service"] && interval != roleInterval:
		problems = append(problems, fmt.Sprintf("group %q: it gives the role service's series every %s, and the role service is scraped every %s", g.Name, model.Duration(interval), model.Duration(roleInterval)))
>>>>>>> 482b7d13d1daee8dc0b627815267e551cb4dc0b3
	}
	for _, a := range g.AlertRuleTests {
		at, err := duration(a.EvalTime)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("group %q: the eval_time %q of %s is no duration: %v", g.Name, a.EvalTime, a.Alertname, err))
			continue
		case at%evaluationInterval != 0:
			problems = append(problems, fmt.Sprintf("group %q: it lists %s at %s, which is no evaluation: the rules are evaluated every %s", g.Name, a.Alertname, a.EvalTime, model.Duration(evaluationInterval)))
		case !ruleNames[a.Alertname]:
			problems = append(problems, fmt.Sprintf("group %q: it lists the alert %s, which no rule of %s has", g.Name, a.Alertname, rulesFile))
		}
		listed := group.alerts[a.Alertname]
		if listed == nil {
			listed = map[time.Duration]bool{}
			group.alerts[a.Alertname] = listed
		}
		if _, ok := listed[at]; ok {
			problems = append(problems, fmt.Sprintf("group %q: it lists %s twice at %s", g.Name, a.Alertname, a.EvalTime))
		}
		listed[at] = len(a.ExpAlerts) > 0
	}
	for _, p := range g.PromQLExprTests {
		expr, err := promql.ParseExpr(p.Expr)
		if err != nil {
			problems = append(problems, fmt.Sprintf("group %q: the promql_expr_test %q does not parse: %v", g.Name, p.Expr, err))
			continue
		}
		at, err := duration(p.EvalTime)
		if err != nil {
			problems = append(problems, fmt.Sprintf("group %q: the eval_time %q of %q is no duration: %v", g.Name, p.EvalTime, p.Expr, err))
			continue
		}
		byTime := group.values[expr.String()]
		if byTime == nil {
			byTime = map[time.Duration][]float64{}
			group.values[expr.String()] = byTime
		}
		for _, s := range p.ExpSamples {
			byTime[at] = append(byTime[at], s.Value)
		}
	}
	return group, problems
}

func firstFiring(listed map[time.Duration]bool) (time.Duration, bool) {
	var first time.Duration
	found := false
	for at, fired := range listed {
		if fired && (!found || at < first) {
			first, found = at, true
		}
	}
	return first, found
}

func duration(text string) (time.Duration, error) {
	d, err := model.ParseDuration(text)
	return time.Duration(d), err
}
