package check

import (
	"go/ast"
	goparser "go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/alertrules"
)

// The files of this directory's parent that the tests below read.
var (
	readmeFile = filepath.Join("..", "README.md")
	scriptFile = filepath.Join("..", "test-rules.sh")
)

// catchupAlertNames are the alert names of catch-up's rules, each a name that a rule without the
// owner field may also take.
var catchupAlertNames = []string{
	"envoy_catchup_read_refusals",
	"envoy_catchup_no_slot",
	"EnvoyCatchupCollectionPassUnfinished",
	"EnvoySessionHoldOver15Minutes",
	"EnvoyCatchupContextHoldOverdue",
	"EnvoyCatchupBudgetOvercharge",
	"EnvoyCatchupRetirementRecordFault",
	"envoy_catchup_lease_store_refused",
	"envoy_catchup_iat_offset",
	"envoy_catchup_peer_inactive",
	"envoy_catchup_clock_offset",
	"envoy_catchup_context_cap_refusal",
	"envoy_catchup_read_miss_persisting",
	"envoy_catchup_stream_lost_messages",
	"envoy_catchup_undecided_copy_wait",
	"EnvoyCatchupTransferLatchWrittenBack",
	"EnvoyCatchupTransferKeyMissing",
}

// joinedRule compares a series that keeps pod and joins the comparison to the Deployment outside
// any aggregation, so its result keeps pod.
const joinedRule = `rules:
  - name: EnvoyCatchupJoinedFixture
    owner: catchup
    summary: A joined comparison keeps pod.
    expr: 'envoy_catchup_slots_held{pod="a"} > ${count} and on () kube_deployment_spec_replicas'
    for: 0s
    params:
      count:
        value: 0
        reason: The fixture's bound.
`

// sessionHoldFixture is the session-hold rule with the owner field, reading each series alone.
const sessionHoldFixture = `rules:
  - name: EnvoySessionHoldOver15Minutes
    owner: catchup
    summary: A session hold passed its bound.
    expr: 'envoy_fanout_hold_seconds > ${seconds}'
    for: 0s
    params:
      seconds:
        value: 900
        reason: The fixture's bound.
`

// mixedProgramsGroup tests the alert named NAME alone and gives both the listener's and the
// probe's series.
const mixedProgramsGroup = `name: mixed programs
interval: 1m
input_series:
  - series: 'envoy_sessions_without_consumer{pod="a",instance="a"}'
    values: '0 1'
  - series: 'envoy_probe_overdue_messages_total{path="direct",pod="b",instance="b"}'
    values: '0 1'
alert_rule_test:
  - eval_time: 1m
    alertname: NAME
    exp_alerts: []
`

// parseRules parses a rules file written in a test and renders it for the test stack, as
// freshRender does the rules file.
func parseRules(t *testing.T, file string) []rule {
	t.Helper()
	f, err := alertrules.Parse([]byte(file))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	group, err := f.RenderForStack(nil, testStack)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	rules := make([]rule, len(group.Rules))
	for i, r := range group.Rules {
		expr, err := promql.ParseExpr(r.Expr)
		if err != nil {
			t.Fatalf("%s: %q does not parse: %v", r.Alert, r.Expr, err)
		}
		rules[i] = rule{source: f.Rules[i], expr: expr}
	}
	return rules
}

// parseExprRule is one rule with catchupOwner, named name, whose rendered expression is expr.
func parseExprRule(t *testing.T, name, expr string) rule {
	t.Helper()
	e, err := promql.ParseExpr(expr)
	if err != nil {
		t.Fatalf("%q does not parse: %v", expr, err)
	}
	return rule{source: alertrules.Rule{Name: name, Owner: catchupOwner}, expr: e}
}

// A join does not aggregate: a rule with the owner field whose comparison keeps pod and stands
// joined to the Deployment outside any aggregation keeps pod, and the aggregation check refuses it.
func TestTheAggregationCheckRefusesAJoinedComparisonThatKeepsPod(t *testing.T) {
	t.Parallel()
	if problems := aggregationProblems(parseRules(t, joinedRule)); len(problems) == 0 {
		t.Fatal("the aggregation check passes a joined comparison that keeps pod")
	}
}

// The exemption needs both the session-hold rule's name and the owner field: the name without the
// field, or the field under another catch-up name, keeps the check.
func TestTheAggregationCheckExemptsOnlyTheSessionHoldRuleThatCarriesTheField(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, file string
		refused    bool
	}{
		{"the session-hold name without the field", strings.Replace(sessionHoldFixture, "    owner: catchup\n", "", 1), true},
		{"the field under another catch-up name", strings.Replace(sessionHoldFixture, sessionHoldRule, "EnvoyCatchupContextHoldOverdue", 1), true},
		{"the session-hold rule with the field", sessionHoldFixture, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if refused := len(aggregationProblems(parseRules(t, row.file))) > 0; refused != row.refused {
				t.Fatalf("the aggregation check refuses it: %t, and wants %t", refused, row.refused)
			}
		})
	}
}

// The one-program check is lifted by the owner field alone: a group that tests a rule without the
// field, whatever catch-up name or prefix the rule takes, and gives two programs' series, is
// refused.
func TestTheOneProgramCheckAppliesToEveryRuleWithoutTheField(t *testing.T) {
	t.Parallel()
	served := servedSeries(t)
	for _, name := range append([]string{"envoy_catchup_fixture", "EnvoyCatchupFixture", "EnvoySessionFixture"}, catchupAlertNames...) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var g ruleTestGroup
			if err := yaml.Unmarshal([]byte(strings.Replace(mixedProgramsGroup, "NAME", name, 1)), &g); err != nil {
				t.Fatalf("decode: %v", err)
			}
			_, problems := readGroup(g, served, nil, map[string]alertrules.Rule{name: {Name: name}})
			if !strings.Contains(strings.Join(problems, "\n"), "one program's series") {
				t.Fatalf("the one-program check passes a group of two programs that tests %s without the field: %q", name, problems)
			}
		})
	}
}

// A group that tests a rule with the owner field reads catch-up's sources, so a stack case that
// mixes programs passes.
func TestTheOneProgramCheckUsesTheOwnerField(t *testing.T) {
	t.Parallel()
	served := servedSeries(t)
	var g ruleTestGroup
	if err := yaml.Unmarshal([]byte(strings.Replace(mixedProgramsGroup, "NAME", "fixture", 1)), &g); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, problems := readGroup(g, served, served, map[string]alertrules.Rule{"fixture": {Name: "fixture", Owner: catchupOwner}}); len(problems) > 0 {
		t.Fatalf("the one-program check refuses a group that tests a rule with the field: %q", problems)
	}
}

// A rule with the owner field names only catch-up's sources, and a rule without it only the
// listener's and the probe's, so a series neither registers nor declares is refused.
func TestTheSeriesCheckUsesOnlyTheOwnersDeclaredSources(t *testing.T) {
	t.Parallel()
	catchup := map[string]servedBy{"envoy_fanout_hold_seconds": {"fanout", "fixture"}}
	owned := parseRules(t, sessionHoldFixture)
	if problems := seriesProblems(owned, nil, catchup); len(problems) > 0 {
		t.Fatalf("the series check refuses a declared series: %q", problems)
	}
	if problems := seriesProblems(parseRules(t, strings.Replace(sessionHoldFixture, "envoy_fanout_hold_seconds", "envoy_catchup_undeclared_seconds", 1)), nil, catchup); len(problems) == 0 {
		t.Fatal("the series check passes a catch-up rule whose series no source declares")
	}
	unowned := parseRules(t, strings.Replace(sessionHoldFixture, "    owner: catchup\n", "", 1))
	if problems := seriesProblems(unowned, nil, catchup); len(problems) == 0 {
		t.Fatal("the series check passes a rule without the field that names a series only catch-up's sources declare")
	}
}

// Managed Prometheus drops an absence's selector labels, so a join to an absence on any label
// matches nothing there while promtool still fires it.
func TestTheAbsenceJoinCheckReadsNestedOperandsAndIgnoresScalars(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		expr    string
		refused bool
	}{
		{`absent(up) > 0`, false},
		{`absent(up) or up`, false},
		{`sum(absent(up)) and on () up`, false},
		{`absent(up) and on (namespace) up`, true},
		{`sum(absent(up)) and on (namespace) up`, true},
		{`absent_over_time(up[1m]) and up`, true},
		{`(absent(up) and on (namespace) label_replace(vector(1), "namespace", "a", "", "")) and on () up`, true},
	} {
		t.Run(row.expr, func(t *testing.T) {
			t.Parallel()
			if refused := len(absenceJoinProblems([]rule{parseExprRule(t, "fixture", row.expr)})) > 0; refused != row.refused {
				t.Fatalf("the absence-join check refuses it: %t, and wants %t", refused, row.refused)
			}
		})
	}
}

// Each catch-up or fan-out selector names the stack by equality, and a catch-up rule that can
// match on absence joins the Deployment of catch-up's own name, whatever its replicas.
func TestTheStackCheckRequiresExactSelectorsAndTheCatchupDeployment(t *testing.T) {
	t.Parallel()
	const peer = `max((max(max_over_time(envoy_catchup_notifications_peer_inactive_seconds{project_id="test-project",cluster="test-cluster",namespace="test-namespace"}[60s])) > 60 or absent_over_time(envoy_catchup_notifications_peer_inactive_seconds{project_id="test-project",cluster="test-cluster",namespace="test-namespace"}[60s])) and on () kube_deployment_spec_replicas{project_id="test-project",cluster="test-cluster",namespace="test-namespace",deployment="test-catchup"})`
	for _, row := range []struct {
		name, expr string
		refused    bool
	}{
		{"the peer rule", peer, false},
		{"a namespace by regular expression", strings.ReplaceAll(peer, `namespace="test-namespace"`, `namespace=~"test-namespace"`), true},
		{"a project by inequality", strings.ReplaceAll(peer, `project_id="test-project"`, `project_id!="other-project"`), true},
		{"no cluster", strings.ReplaceAll(peer, `cluster="test-cluster",`, ""), true},
		{"another Deployment", strings.Replace(peer, `deployment="test-catchup"`, `deployment="test-listener"`, 1), true},
		{"replicas above 0", strings.Replace(peer, `deployment="test-catchup"}`, `deployment="test-catchup"} > 0`, 1), true},
		{"no Deployment join", `max(absent(envoy_catchup_notifications_peer_inactive_seconds{project_id="test-project",cluster="test-cluster",namespace="test-namespace"}))`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if refused := len(stackProblems([]rule{parseExprRule(t, "envoy_catchup_peer_inactive", row.expr)})) > 0; refused != row.refused {
				t.Fatalf("the stack check refuses it: %t, and wants %t", refused, row.refused)
			}
		})
	}
	t.Run("the session-hold rule joined to the Deployment", func(t *testing.T) {
		t.Parallel()
		joined := parseExprRule(t, sessionHoldRule, `envoy_fanout_hold_seconds{project_id="test-project",cluster="test-cluster",namespace="test-namespace"} > 900 and on () kube_deployment_spec_replicas{project_id="test-project",cluster="test-cluster",namespace="test-namespace",deployment="test-catchup"}`)
		if len(stackProblems([]rule{joined})) == 0 {
			t.Fatal("the stack check passes a session-hold rule that needs catch-up's Deployment")
		}
	})
}

// Each rule-built policy links to the README heading of its rule's alert name, and the file-store
// policy to hub-file-store-errors.
func TestEveryCatchupRuleHasARunbookHeading(t *testing.T) {
	t.Parallel()
	_, rules := freshRender(t)
	raw, err := os.ReadFile(readmeFile)
	if err != nil {
		t.Fatalf("read %s: %v", readmeFile, err)
	}
	headings := map[string]bool{}
	for line := range strings.Lines(string(raw)) {
		if heading, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "### "); ok {
			headings[heading] = true
		}
	}
	names := []string{"hub-file-store-errors"}
	for _, r := range rules {
		if r.source.Owner == catchupOwner {
			names = append(names, r.source.Name)
		}
	}
	for _, name := range names {
		if !headings[name] {
			t.Errorf("%s has no heading %q, the runbook its policy links to", readmeFile, name)
		}
	}
}

// An operator who meets a refused item finds it by its log line and learns that it is no damaged
// record and what fixes it.
func TestTheReadMissRunbookNamesARefusedItemByItsLogLine(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(readmeFile)
	if err != nil {
		t.Fatalf("read %s: %v", readmeFile, err)
	}
	_, section, ok := strings.Cut(string(raw), "\n### envoy_catchup_read_miss_persisting\n")
	if !ok {
		t.Fatalf("%s has no heading envoy_catchup_read_miss_persisting", readmeFile)
	}
	section, _, _ = strings.Cut(section, "\n#")
	for _, want := range []string{
		"catch-up ends a read before a stored item its frame builder refuses",
		"`headers`",
		"not a damaged record",
		"release that frames the item",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("the runbook of envoy_catchup_read_miss_persisting does not say %q", want)
		}
	}
}

// test-rules.sh runs the check module's tests by the names in CHECKS, so a test left out of it
// would run in no target.
func TestTheScriptRunsEveryTestOfThisModule(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(scriptFile)
	if err != nil {
		t.Fatalf("read %s: %v", scriptFile, err)
	}
	match := regexp.MustCompile(`(?m)^CHECKS='([^']+)'$`).FindSubmatch(raw)
	if match == nil {
		t.Fatalf("%s sets no CHECKS", scriptFile)
	}
	checks, err := regexp.Compile(string(match[1]))
	if err != nil {
		t.Fatalf("%s's CHECKS: %v", scriptFile, err)
	}
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatalf("list the test files: %v", err)
	}
	tests := 0
	for _, path := range files {
		file, err := goparser.ParseFile(token.NewFileSet(), path, nil, goparser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			tests++
			if !checks.MatchString(fn.Name.Name) {
				t.Errorf("%s's CHECKS leaves out %s (%s)", scriptFile, fn.Name.Name, path)
			}
		}
	}
	if tests == 0 {
		t.Fatal("this directory holds no test")
	}
}
