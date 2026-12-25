// Package check holds the alert rules' expression tests. They read a fresh render of
// packages/envoy/alerts/delivery.rules.yaml with Prometheus's own PromQL parser, of the release
// whose promtool runs the rule tests, and the rule tests and their parts. packages/envoy/alerts/
// README.md, "The check module", says why they are a module of their own, and
// packages/envoy/alerts/test-rules.sh runs the five of them by name with GOWORK=off.
package check

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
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
	"github.com/sjawhar/envoy/listenerwire/native"
)

var (
	rulesFile        = filepath.Join("..", "delivery.rules.yaml")
	ruleTestsFile    = filepath.Join("..", "delivery.rules.test.yaml")
	horizonTestsFile = filepath.Join("..", "delivery.rules.test-horizon.yaml")
	ruleTestParts    = filepath.Join("..", "rule-test-parts.txt")
	ciTools          = filepath.Join("..", "..", "..", "..", ".github", "ci-tools.yaml")
)

const renderedFile = "delivery.rules.test-stack.yaml"

// testStack is the stack of renderedFile.
var testStack = alertrules.Stack{
	ProjectID:         "test-project",
	Cluster:           "test-cluster",
	Namespace:         "test-namespace",
	CatchupDeployment: "test-catchup",
}

const evaluationInterval = 30 * time.Second

// program is a program whose series the rules read: its served-series list, which its own test
// writes under -update, and the interval at which its PodMonitoring scrapes it.
type program struct {
	name, file string
	interval   time.Duration
}

var programs = []program{
	{"the listener", filepath.Join("..", "..", "cmd", "listener", "testdata", "served-series.txt"), time.Minute},
	{"the probe", filepath.Join("..", "..", "cmd", "envoy-probe", "testdata", "served-series.txt"), 10 * time.Second},
	{"fan-out", filepath.Join("..", "..", "internal", "fanout", "service", "testdata", "served-series.txt"), 30 * time.Second},
}

// waitingSeries are the series a rule reads that their program does not serve yet, each with the
// program that will serve it and the piece it waits on. The checks read each as that program's,
// and TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter skips its check that the
// program serves it, naming the piece.
var waitingSeries = map[string]struct{ program, piece string }{
	"envoy_fanout_partition_lag_seconds": {"fan-out", "INFRA-8633's gauge envoy_fanout_partition_lag_seconds, which fan-out's service does not export yet"},
}

var targetLabels = []string{"pod", "instance"}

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
	group, err := file.RenderForStack(nil, testStack)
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

// servedSeries are the sample names each program serves, by its list, and each waiting series as
// its program's.
func servedSeries(t *testing.T) map[string]program {
	t.Helper()
	series := make(map[string]program)
	for _, p := range programs {
		raw, err := os.ReadFile(p.file)
		if err != nil {
			t.Fatalf("read %s: %v", p.file, err)
		}
		for line := range strings.Lines(string(raw)) {
			if line = strings.TrimSpace(line); line == "" || !strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) != 4 || fields[0] != "#" || fields[1] != "TYPE" {
				t.Fatalf("%s: %q is no `# TYPE <name> <type>` line", p.file, line)
			}
			names := []string{fields[2]}
			if fields[3] == "histogram" {
				names = []string{fields[2] + "_bucket", fields[2] + "_sum", fields[2] + "_count"}
			}
			for _, name := range names {
				series[name] = p
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(waitingSeries)) {
		if p, ok := series[name]; ok {
			t.Fatalf("%s now serves %s (%s), which waitingSeries still lists: delete its entry", p.name, name, p.file)
		}
		i := slices.IndexFunc(programs, func(p program) bool { return p.name == waitingSeries[name].program })
		series[name] = programs[i]
	}
	return series
}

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

// Each series a rule's expression names is one a program serves, and each rule's thresholds are its
// parameters, each compared at its production value; a comparison of two series, with no number,
// is no threshold. The check that a program serves each of waitingSeries is skipped, naming the
// piece it waits on.
func TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter(t *testing.T) {
	t.Parallel()
	for _, name := range slices.Sorted(maps.Keys(waitingSeries)) {
		t.Run(name+" is served", func(t *testing.T) {
			t.Skipf("waits on %s", waitingSeries[name].piece)
		})
	}
	for _, row := range []struct {
		name, expr string
		thresholds []string
		problem    string
	}{
		{"a comparison of two series, with no threshold, beside one with a parameter", "count(count by (partition) (last_over_time(a[24h]))) < max(last_over_time(b[24h])) or max(a) > ${n}", []string{"n"}, ""},
		{"a number written into the expression", "max(a) > 5 or max(b) > ${n}", []string{"n"}, "a number written into the expression"},
	} {
		t.Run(row.name, func(t *testing.T) {
			file, err := alertrules.Parse([]byte("rules:\n  - name: row\n    summary: A row.\n    expr: '" + row.expr + "'\n    for: 0s\n    params:\n      n:\n        value: 1\n        reason: A row's threshold.\n"))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			group, err := file.Render(nil)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			expr, err := promql.ParseExpr(group.Rules[0].Expr)
			if err != nil {
				t.Fatalf("%s does not parse: %v", group.Rules[0].Expr, err)
			}
			found, problems := thresholds(file, rule{source: file.Rules[0], expr: expr})
			var params []string
			for _, th := range found {
				params = append(params, th.param)
			}
			if !slices.Equal(params, row.thresholds) {
				t.Errorf("thresholds of %s are those of %q, and want %q", row.expr, params, row.thresholds)
			}
			if got := strings.Join(problems, "\n"); row.problem == "" && got != "" || !strings.Contains(got, row.problem) {
				t.Errorf("thresholds of %s reports %q, and wants a report naming %q", row.expr, got, row.problem)
			}
		})
	}
	file, rules := freshRender(t)
	served := servedSeries(t)
	var problems []string
	for _, r := range rules {
		served := unowned
		if r.source.Owner == catchupOwner {
			served = catchup
		}
		parser.Inspect(r.expr, func(node parser.Node, _ []parser.Node) error {
			vs, ok := node.(*parser.VectorSelector)
			if !ok {
				return nil
			}
			name := metricName(vs)
			switch _, ok := served[name]; {
			case name == "":
				problems = append(problems, fmt.Sprintf("%s: the selector %s names no series", r.source.Name, vs))
			case !ok && r.source.Owner == catchupOwner:
				problems = append(problems, fmt.Sprintf("%s: it names the series %s, which neither catch-up (%s) nor Cipher (%s) serves, the contracts do not declare for fan-out, and is not %s", r.source.Name, name, catchupSeries, cipherSeries, deploymentSeries))
			case !ok:
				problems = append(problems, fmt.Sprintf("%s: it names the series %s, which no program's served-series list holds (%s)", r.source.Name, name, servedLists()))
			}
			return nil
		})
	}
	return problems
}

// Each series a rule's expression names is one its sources serve: the listener's or the probe's
// for a rule without an owner, and catch-up's sources for a rule with catchupOwner. Each rule's
// thresholds are its parameters, each compared at its production value.
func TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter(t *testing.T) {
	t.Parallel()
	file, rules := freshRender(t)
	problems := seriesProblems(rules, servedSeries(t), catchupServedSeries(t))
	for _, r := range rules {
		_, thresholdProblems := thresholds(file, r)
		problems = append(problems, thresholdProblems...)
	}
	if len(problems) > 0 {
		t.Fatalf("the rules of %s:\n%s", rulesFile, strings.Join(problems, "\n"))
	}
}

func servedLists() string {
	lists := make([]string, len(programs))
	for i, p := range programs {
		lists[i] = p.name + ": " + p.file
	}
	return strings.Join(lists, ", ")
}

// Each rule's expression aggregates away the scrape's target labels: no result of it carries pod
// or instance, as far as targetLabelsKept can show from the expression's syntax. A row for each
// form the rules write shows that targetLabelsKept reads it, and a row beside it that it refuses
// the same form where a target label survives.
func TestEveryRuleAggregatesAwayTargetLabels(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		form, expr string
		keeps      bool
	}{
		{"and on () between two aggregated vectors", `max(absent_over_time(a[10m])) and on () max(count_over_time(a[20h]))`, false},
		{"and on () with one side not aggregated", `absent_over_time(a[10m]) and on () count_over_time(a[20h])`, true},
		{"the guard term, and on () under an aggregation", `max(absent_over_time(a[10m]) and on () count_over_time(a[20h]))`, false},
		{"or between two aggregated comparisons", `sum(a) > 0 or sum(b) > 0`, false},
		{"count_over_time of a selector under an aggregation", `max(count_over_time(a[20h]))`, false},
		{"count_over_time of a selector alone", `count_over_time(a[20h])`, true},
		{"a subquery of timestamp of a selector under an aggregation by partition", `max by (partition) (max_over_time(timestamp(a)[24h55m:1m]))`, false},
		{"a subquery of timestamp of a selector alone", `max_over_time(timestamp(a)[24h55m:1m])`, true},
		{"last_over_time of a selector under an aggregation by partition", `max by (partition) (last_over_time(a[24h55m]) + time())`, false},
		{"last_over_time of a selector alone", `last_over_time(a[24h55m]) + time()`, true},
		{"a comparison on (partition) group_left against an aggregation by partition, under one", `max by (partition) (a and (n == on (partition) group_left max by (partition) (n)))`, false},
		{"a comparison on (partition) group_left against an aggregation by partition alone", `n == on (partition) group_left max by (partition) (n)`, true},
		{"count of a count by (partition) compared with max of another series", `count(count by (partition) (last_over_time(a[24h]))) < max(last_over_time(b[24h]))`, false},
		{"a count by pod compared with max of another series", `count by (pod) (last_over_time(a[24h])) < max(last_over_time(b[24h]))`, true},
		{"absent_over_time of a selector with no guard", `absent_over_time(a[24h])`, false},
		{"absent_over_time of a selector that names a pod", `absent_over_time(a{pod="envoy-fanout-0"}[24h])`, true},
	} {
		t.Run(row.form, func(t *testing.T) {
			expr, err := promql.ParseExpr(row.expr)
			if err != nil {
				t.Fatalf("%s does not parse: %v", row.expr, err)
			}
			if kept := targetLabelsKept(expr); (kept != nil) != row.keeps {
				t.Errorf("targetLabelsKept(%s) = %v, and wants a refusal %v", row.expr, kept, row.keeps)
			}
		})
	}
	_, rules := freshRender(t)
	if problems := aggregationProblems(rules); len(problems) > 0 {
		t.Fatalf("the rules of %s:\n%s", rulesFile, strings.Join(problems, "\n"))
	}
}

// aggregationProblems names each rule whose result targetLabelsKept cannot show to drop the target
// labels, but the session-hold rule that carries catchupOwner.
func aggregationProblems(rules []rule) []string {
	var problems []string
	for _, r := range rules {
		if r.source.Name == sessionHoldRule && r.source.Owner == catchupOwner {
			continue
		}
		if kept := targetLabelsKept(r.expr); kept != nil {
			problems = append(problems, fmt.Sprintf("%s: this test cannot show that no result of %s carries %s: aggregate them away with sum, min, max, avg, count or group by labels that name neither", r.source.Name, kept, strings.Join(targetLabels, " or ")))
		}
	}
	return problems
}

// The rule tests name the test stack's render and evaluate every 30 s, each group gives one
// program's series at that program's scrape interval, and each rule has a group whose input passes
// its production threshold, where its alert fires after an empty alert list at every evaluation
// before, and a group whose input stands at that threshold, where its alert list is empty. A group
// shows where its input stands by a promql_expr_test of the expression the rule compares with its
// threshold, at the evaluation its alert_rule_test names.
func TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot(t *testing.T) {
	t.Parallel()
	file, rules := freshRender(t)
	served, catchup := servedSeries(t), catchupServedSeries(t)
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
		problems = append(problems, fmt.Sprintf("its rule_files are %q, and the rule tests run on the test stack's committed render alone, %s", tests.RuleFiles, renderedFile))
	}
	if d, err := duration(tests.EvaluationInterval); err != nil || d != evaluationInterval {
		problems = append(problems, fmt.Sprintf("its evaluation_interval is %q, and the rules are evaluated every %s", tests.EvaluationInterval, evaluationInterval))
	}
	sources := make(map[string]alertrules.Rule, len(rules))
	for _, r := range rules {
		sources[r.source.Name] = r.source
	}
	groups := make([]testGroup, len(tests.Tests))
	for i, g := range tests.Tests {
		var groupProblems []string
		groups[i], groupProblems = readGroup(g, served, catchup, sources)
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

// Each group of the rule tests, of delivery.rules.test.yaml and of the horizon groups'
// delivery.rules.test-horizon.yaml, runs in exactly one part of rule-test-parts.txt, a part of its
// file whose regular expression of promtool's --run matches its name as promtool matches it, and
// each part runs a group, so running the rule tests as parts leaves no group out and runs none twice.
func TestEveryRuleTestGroupRunsInOnePart(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(ruleTestParts)
	if err != nil {
		t.Fatalf("read %s: %v", ruleTestParts, err)
	}
	files := []string{ruleTestsFile, horizonTestsFile}
	type part struct {
		name, file string
		run        *regexp.Regexp
	}
	var parts []part
	var problems []string
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, rest, ok := strings.Cut(line, " ")
		file, expr, ok2 := strings.Cut(rest, " ")
		run, err := regexp.Compile(expr)
		switch {
		case !ok || !ok2:
			problems = append(problems, fmt.Sprintf("%q is no `<part> <rule-test file> <regular expression>` line", line))
		case !slices.ContainsFunc(files, func(f string) bool { return filepath.Base(f) == file }):
			problems = append(problems, fmt.Sprintf("part %s names the file %s, and the rule-test files are %q", name, file, files))
		case err != nil:
			problems = append(problems, fmt.Sprintf("part %s: %q is no regular expression: %v", name, expr, err))
		case slices.ContainsFunc(parts, func(p part) bool { return p.name == name }):
			problems = append(problems, fmt.Sprintf("two parts are named %s", name))
		default:
			parts = append(parts, part{name, file, run})
		}
	}
	runs := make(map[string]int, len(parts))
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		var tests ruleTests
		if err := yaml.Unmarshal(raw, &tests); err != nil {
			t.Fatalf("decode %s: %v", file, err)
		}
		for _, g := range tests.Tests {
			var in []string
			for _, p := range parts {
				if p.file == filepath.Base(file) && p.run.MatchString(g.Name) {
					in = append(in, p.name)
					runs[p.name]++
				}
			}
			if len(in) != 1 {
				problems = append(problems, fmt.Sprintf("group %q of %s runs in the parts %q, and a group runs in exactly one part", g.Name, file, in))
			}
		}
	}
	for _, p := range parts {
		if runs[p.name] == 0 {
			problems = append(problems, fmt.Sprintf("part %s runs no group", p.name))
		}
	}
	if len(problems) > 0 {
		t.Fatalf("the parts of the rule tests in %s:\n%s", ruleTestParts, strings.Join(problems, "\n"))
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
	group, err := file.RenderForStack(alertrules.Values{name: markers}, testStack)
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

func readGroup(g ruleTestGroup, served map[string]program, ruleNames map[string]bool) (testGroup, []string) {
	group := testGroup{name: g.Name, alerts: map[string]map[time.Duration]bool{}, values: map[string]map[time.Duration][]float64{}}
	var problems []string
	given := map[string]program{}
	for _, s := range g.InputSeries {
		series, _, err := promql.ParseSeriesDesc(s.Series + " " + s.Values)
		if err != nil {
			problems = append(problems, fmt.Sprintf("group %q: the input series %s %q does not parse: %v", g.Name, s.Series, s.Values, err))
			continue
		}
		name := series.Get(labels.MetricName)
		p, ok := served[name]
		if !ok {
			problems = append(problems, fmt.Sprintf("group %q: its input series %s is in no program's served-series list (%s)", g.Name, name, servedLists()))
			continue
		}
		given[p.name] = p
	}
	interval, err := duration(g.Interval)
	switch {
	case err != nil:
		problems = append(problems, fmt.Sprintf("group %q: its interval %q is no duration: %v", g.Name, g.Interval, err))
	case len(given) != 1:
		problems = append(problems, fmt.Sprintf("group %q: its input series are those of %q, and a group gives one program's series, at that program's scrape interval", g.Name, slices.Sorted(maps.Keys(given))))
	default:
		for _, p := range given {
			if interval != p.interval {
				problems = append(problems, fmt.Sprintf("group %q: it gives %s's series every %s, and %s is scraped every %s", g.Name, p.name, model.Duration(interval), p.name, model.Duration(p.interval)))
			}
		}
	}
	for _, a := range g.AlertRuleTests {
		at, err := duration(a.EvalTime)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("group %q: the eval_time %q of %s is no duration: %v", g.Name, a.EvalTime, a.Alertname, err))
			continue
		case at%evaluationInterval != 0:
			problems = append(problems, fmt.Sprintf("group %q: it lists %s at %s, which is no evaluation: the rules are evaluated every %s", g.Name, a.Alertname, a.EvalTime, model.Duration(evaluationInterval)))
		case sources[a.Alertname].Name == "":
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
