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

// The files the tests read, by their paths from this directory.
var (
	rulesFile      = filepath.Join("..", "delivery.rules.yaml")
	ruleTestsFile  = filepath.Join("..", "delivery.rules.test.yaml")
	listenerSeries = filepath.Join("..", "..", "cmd", "listener", "testdata", "served-series.txt")
	probeSeries    = filepath.Join("..", "..", "cmd", "envoy-probe", "testdata", "served-series.txt")
	ciTools        = filepath.Join("..", "..", "..", "..", ".github", "ci-tools.yaml")
)

// renderedFile is the committed render, which the rule tests name in their rule_files.
const renderedFile = "delivery.rules.rendered.yaml"

// The rule tests' evaluation interval, and the input interval of a group of the probe's series and
// of a group of the listener's: each program's scrape interval in production.
const (
	evaluationInterval = 30 * time.Second
	probeInterval      = 10 * time.Second
	listenerInterval   = time.Minute
)

// The labels a scrape adds to each series of its target, which every rule aggregates away so that
// one alert stands for the whole fleet.
var targetLabels = []string{"pod", "instance"}

// prometheusModule is the module of the PromQL parser.
const prometheusModule = "github.com/prometheus/prometheus"

// promql parses as promtool does when it is given no feature flag.
var promql = parser.NewParser(parser.Options{})

// rule is one rule of the rules file with its expression as a render with the production values
// writes it, parsed.
type rule struct {
	source alertrules.Rule
	expr   parser.Expr
}

// freshRender loads the rules file and renders it with its production values, so each test reads
// the source and not the committed render alone. It answers the file too, for a render with other
// values.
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

// servedBy is the program that serves a series and the file that lists what it serves.
type servedBy struct {
	program, file string
}

// servedSeries is every series the listener and the probe serve, by name: the family of each
// # TYPE line of their lists, and for a histogram the _bucket, _sum and _count series its samples
// carry.
func servedSeries(t *testing.T) map[string]servedBy {
	t.Helper()
	series := make(map[string]servedBy)
	for _, list := range []servedBy{{"listener", listenerSeries}, {"probe", probeSeries}} {
		raw, err := os.ReadFile(list.file)
		if err != nil {
			t.Fatalf("read %s: %v", list.file, err)
		}
		for line := range strings.Lines(string(raw)) {
			if line = strings.TrimSpace(line); line == "" {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) != 4 || fields[0] != "#" || fields[1] != "TYPE" {
				t.Fatalf("%s: %q is no `# TYPE <name> <type>` line", list.file, line)
			}
			names := []string{fields[2]}
			if fields[3] == "histogram" {
				names = append(names, fields[2]+"_bucket", fields[2]+"_sum", fields[2]+"_count")
			}
			for _, name := range names {
				series[name] = list
			}
		}
	}
	return series
}

// metricName is the series a selector names: its name, or the value of its __name__ equality
// matcher, and "" for a selector that names none.
func metricName(vs *parser.VectorSelector) string {
	if vs.Name != "" {
		return vs.Name
	}
	for _, m := range vs.LabelMatchers {
		if m.Name == labels.MetricName && m.Type == labels.MatchEqual {
			return m.Value
		}
	}
	return ""
}

// Each series a rule's expression names is one the listener or the probe serves, and each rule's
// thresholds are its parameters, each compared at its production value.
func TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter(t *testing.T) {
	t.Parallel()
	file, rules := freshRender(t)
	served := servedSeries(t)
	var problems []string
	for _, r := range rules {
		parser.Inspect(r.expr, func(node parser.Node, _ []parser.Node) error {
			vs, ok := node.(*parser.VectorSelector)
			if !ok {
				return nil
			}
			name := metricName(vs)
			switch _, ok := served[name]; {
			case name == "":
				problems = append(problems, fmt.Sprintf("%s: the selector %s names no series", r.source.Name, vs))
			case !ok:
				problems = append(problems, fmt.Sprintf("%s: it names the series %s, which neither the listener (%s) nor the probe (%s) serves", r.source.Name, name, listenerSeries, probeSeries))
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

// The rule tests name the committed render and evaluate every 30 s, each group gives the listener's
// series every 60 s or the probe's every 10 s, and each rule has a group whose input passes its
// production threshold, where its alert fires after an empty alert list at every evaluation
// before, and a group whose input stands at that threshold, where its alert list is empty. A
// group shows where its input stands by a promql_expr_test of the expression the rule compares
// with its threshold, at the evaluation its alert_rule_test names.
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

// promtoolVersion is the version of the promtool row of .github/ci-tools.yaml.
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

// threshold is one comparison of a rule's expression with one of its parameters: the parameter,
// its production value, and the comparison, written `compared op value`.
type threshold struct {
	param    string
	value    float64
	op       parser.ItemType
	compared parser.Expr
}

// comparison is a comparison of an expression with a number, written with the number on its right.
type comparison struct {
	number   float64
	op       parser.ItemType
	compared parser.Expr
}

// comparisons are the comparisons of expr with a number, in the order Inspect meets them.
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

// thresholds pairs each comparison of the rule's production render with the parameter it came
// from, by a second render in which each parameter of the rule holds a marker, a value of its own
// that no threshold of these rules takes. It answers the problems it finds: a number compared
// that is no parameter, a parameter compared with nothing, and a production render that compares
// with another value than the parameter's.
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

// unparen is e without the parentheses around it.
func unparen(e parser.Expr) parser.Expr {
	for {
		p, ok := e.(*parser.ParenExpr)
		if !ok {
			return e
		}
		e = p.Expr
	}
}

// flipped is the comparison operator that reads the same with its two sides swapped.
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

// compare is `a op b`.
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

// targetLabelsKept is the part of e whose results this test cannot show to carry neither target
// label, or nil where no result of e carries one. It reads the few forms the rules write, and any
// other form shows nothing and is answered as kept: a number and time() carry no label; sum, min,
// max, avg, count and group by labels that name neither keep those labels alone; absent and
// absent_over_time of a selector keep the labels of its equality matchers alone; an operation of
// a vector with a scalar keeps the vector's labels, and `or` the labels of both its sides.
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
		if n.Op == parser.LOR || n.LHS.Type() == parser.ValueTypeScalar || n.RHS.Type() == parser.ValueTypeScalar {
			if kept := targetLabelsKept(n.LHS); kept != nil {
				return kept
			}
			return targetLabelsKept(n.RHS)
		}
	}
	return e
}

// isTargetLabel is whether a label is one a scrape adds to each series of its target.
func isTargetLabel(name string) bool { return slices.Contains(targetLabels, name) }

// ruleTests is the rule tests' file, the fields these tests read of what promtool reads.
type ruleTests struct {
	RuleFiles          []string        `yaml:"rule_files"`
	EvaluationInterval string          `yaml:"evaluation_interval"`
	Tests              []ruleTestGroup `yaml:"tests"`
}

// ruleTestGroup is one group of the rule tests' file, as promtool reads it.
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

// testGroup is one group of the rule tests as these tests read it: for each alert it lists,
// whether it lists it firing at each evaluation, and for each expression it evaluates, by its
// parsed form, the values it expects at each evaluation.
type testGroup struct {
	name   string
	alerts map[string]map[time.Duration]bool
	values map[string]map[time.Duration][]float64
}

// readGroup reads one group of the rule tests, and answers what is wrong with it: input series
// neither program serves, or of both programs, or at another interval than their program's
// scrape; an alert no rule has, listed twice at one evaluation, or at a time that is no
// evaluation; and a time or an expression that does not parse.
func readGroup(g ruleTestGroup, served map[string]servedBy, ruleNames map[string]bool) (testGroup, []string) {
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
			problems = append(problems, fmt.Sprintf("group %q: its input series %s is served by neither the listener nor the probe", g.Name, name))
			continue
		}
		programs[by.program] = true
	}
	interval, err := duration(g.Interval)
	switch {
	case err != nil:
		problems = append(problems, fmt.Sprintf("group %q: its interval %q is no duration: %v", g.Name, g.Interval, err))
	case len(programs) != 1:
		problems = append(problems, fmt.Sprintf("group %q: its input series are those of %q, and a group gives one program's series, at that program's scrape interval", g.Name, slices.Sorted(maps.Keys(programs))))
	case programs["probe"] && interval != probeInterval:
		problems = append(problems, fmt.Sprintf("group %q: it gives the probe's series every %s, and the probe is scraped every %s", g.Name, model.Duration(interval), model.Duration(probeInterval)))
	case programs["listener"] && interval != listenerInterval:
		problems = append(problems, fmt.Sprintf("group %q: it gives the listener's series every %s, and the listener is scraped every %s", g.Name, model.Duration(interval), model.Duration(listenerInterval)))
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

// firstFiring is the first evaluation at which listed lists the alert firing, and false where it
// lists it firing at none.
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

// duration reads a Prometheus duration, as promtool reads an interval or an eval_time.
func duration(text string) (time.Duration, error) {
	d, err := model.ParseDuration(text)
	return time.Duration(d), err
}
