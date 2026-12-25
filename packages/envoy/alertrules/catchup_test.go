package alertrules_test

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/alertrules"
)

// catchupRules are the alert names of the rules whose policies the deployment builds by their
// `owner: catchup` annotation.
var catchupRules = []string{
	"envoy_catchup_read_refusals",
	"envoy_catchup_no_slot",
	"EnvoyCatchupCollectionPassUnfinished",
	"EnvoySessionHoldOver15Minutes",
	"EnvoyCatchupContextHoldOverdue",
	"EnvoyCatchupBudgetOvercharge",
	"EnvoyCatchupRetirementRecordFault",
	"EnvoyCatchupDeadLetterBadRequest",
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

// testStack is the stack the rule tests' render selects.
var testStack = alertrules.Stack{
	ProjectID:         "test-project",
	Cluster:           "test-cluster",
	Namespace:         "test-namespace",
	CatchupDeployment: "test-catchup",
}

// ownedTwoRules is twoRules with its first rule owned by catch-up.
var ownedTwoRules = strings.Replace(twoRules, "  - name: first\n", "  - name: first\n    owner: catchup\n", 1)

// stackRule is a catch-up rule whose selectors carry the four stack placeholders.
const stackRule = `rules:
  - name: stack
    owner: catchup
    summary: The stack's series passed its bound.
    expr: 'sum(stack_total{project_id="${project_id}",cluster="${cluster}",namespace="${namespace}"} and on () kube_deployment_spec_replicas{project_id="${project_id}",cluster="${cluster}",namespace="${namespace}",deployment="${catchup_deployment}"}) > ${count}'
    for: 0s
    params:
      count:
        value: 0
        reason: One event is a fault.
`

// The deployment selects catch-up's policies by this annotation, so a render that leaves it off a
// rule, or puts it on a rule without the field, builds the wrong policies.
func TestTheRenderWritesTheOwnerAnnotation(t *testing.T) {
	t.Parallel()
	f, err := alertrules.Parse([]byte(ownedTwoRules))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	g, err := f.Render(nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	for i, want := range []map[string]string{
		{"summary": "The first rule's series passed its bounds.", "owner": "catchup"},
		{"summary": "The second rule's series passed its bound."},
	} {
		if !reflect.DeepEqual(g.Rules[i].Annotations, want) {
			t.Errorf("rule %s renders the annotations %v, and wants %v", g.Rules[i].Alert, g.Rules[i].Annotations, want)
		}
	}
}

// Exactly catch-up's rules carry the field in the rules file and the annotation in the committed
// production render, which the deployment reads.
func TestExactlyCatchupsRulesCarryTheOwnerField(t *testing.T) {
	t.Parallel()
	f, err := alertrules.Load(rulesFile)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	var owned []string
	for _, r := range f.Rules {
		if r.Owner == "catchup" {
			owned = append(owned, r.Name)
		}
	}
	requireCatchupRules(t, rulesFile, owned)

	raw, err := os.ReadFile(renderedFile)
	if err != nil {
		t.Fatalf("read %s: %v", renderedFile, err)
	}
	var rendered struct {
		Groups []alertrules.Group `yaml:"groups"`
	}
	if err := yaml.Unmarshal(raw, &rendered); err != nil {
		t.Fatalf("decode %s: %v", renderedFile, err)
	}
	owned = nil
	for _, g := range rendered.Groups {
		for _, r := range g.Rules {
			if r.Annotations["owner"] == "catchup" {
				owned = append(owned, r.Alert)
			}
		}
	}
	requireCatchupRules(t, renderedFile, owned)
}

// requireCatchupRules fails t unless got names catchupRules, in any order.
func requireCatchupRules(t *testing.T, source string, got []string) {
	t.Helper()
	want := slices.Sorted(slices.Values(catchupRules))
	got = slices.Sorted(slices.Values(got))
	if !slices.Equal(got, want) {
		t.Errorf("%s gives owner catchup to %q, and wants %q", source, got, want)
	}
}

// A catch-up policy's duration is a whole number of minutes, so a `for` such as 90s is refused by
// the rule's name, while a rule without the field keeps any Prometheus duration.
func TestEveryCatchupRulesForIsAWholeNumberOfMinutes(t *testing.T) {
	t.Parallel()
	for _, d := range []string{"90s", "1m30s", "-1m", "nonsense"} {
		t.Run("refuses "+d, func(t *testing.T) {
			t.Parallel()
			_, err := alertrules.Parse([]byte(strings.Replace(ownedTwoRules, "for: 5m", "for: "+d, 1)))
			requireRefused(t, err, "first", d)
		})
	}
	for _, d := range []string{"0s", "1m", "10m", "120s"} {
		t.Run("accepts "+d, func(t *testing.T) {
			t.Parallel()
			if _, err := alertrules.Parse([]byte(strings.Replace(ownedTwoRules, "for: 5m", "for: "+d, 1))); err != nil {
				t.Fatalf("parse: %v", err)
			}
		})
	}
	t.Run("a rule without the field keeps 90s", func(t *testing.T) {
		t.Parallel()
		if _, err := alertrules.Parse([]byte(strings.Replace(twoRules, "for: 5m", "for: 90s", 1))); err != nil {
			t.Fatalf("parse: %v", err)
		}
	})
}

// The production render leaves the four stack placeholders for each policy to fill, a render for a
// stack fills them, and no parameter may take a placeholder's name.
func TestTheProductionRenderKeepsTheStackPlaceholders(t *testing.T) {
	t.Parallel()
	f, err := alertrules.Parse([]byte(stackRule))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	g, err := f.Render(nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	const production = `sum(stack_total{project_id="${project_id}",cluster="${cluster}",namespace="${namespace}"} and on () kube_deployment_spec_replicas{project_id="${project_id}",cluster="${cluster}",namespace="${namespace}",deployment="${catchup_deployment}"}) > 0`
	if g.Rules[0].Expr != production {
		t.Errorf("the production render is %q, and wants %q", g.Rules[0].Expr, production)
	}
	g, err = f.RenderForStack(nil, testStack)
	if err != nil {
		t.Fatalf("render for the test stack: %v", err)
	}
	const stack = `sum(stack_total{project_id="test-project",cluster="test-cluster",namespace="test-namespace"} and on () kube_deployment_spec_replicas{project_id="test-project",cluster="test-cluster",namespace="test-namespace",deployment="test-catchup"}) > 0`
	if g.Rules[0].Expr != stack {
		t.Errorf("the test stack's render is %q, and wants %q", g.Rules[0].Expr, stack)
	}
	for _, name := range []string{"project_id", "cluster", "namespace", "catchup_deployment"} {
		t.Run("refuses a parameter named "+name, func(t *testing.T) {
			t.Parallel()
			param := "      " + name + ":\n        value: 1\n        reason: A stack's name.\n      count:\n"
			_, err := alertrules.Parse([]byte(strings.Replace(stackRule, "      count:\n", param, 1)))
			requireRefused(t, err, "stack", name, "stack placeholder")
		})
	}
}

// A stack value goes between a matcher's quotes as it is, so a value that could end the matcher or
// leave a placeholder is refused by its placeholder's name.
func TestTheStackRenderRefusesAValueAQuotedLabelCannotHold(t *testing.T) {
	t.Parallel()
	f, err := alertrules.Parse([]byte(stackRule))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for _, row := range []struct {
		name string
		set  func(*alertrules.Stack, string)
	}{
		{"project_id", func(s *alertrules.Stack, v string) { s.ProjectID = v }},
		{"cluster", func(s *alertrules.Stack, v string) { s.Cluster = v }},
		{"namespace", func(s *alertrules.Stack, v string) { s.Namespace = v }},
		{"catchup_deployment", func(s *alertrules.Stack, v string) { s.CatchupDeployment = v }},
	} {
		for _, value := range []string{"", `a"b`, `a\b`, "a\nb", "a\x00b", "${namespace}"} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				stack := testStack
				row.set(&stack, value)
				_, err := f.RenderForStack(nil, stack)
				requireRefused(t, err, row.name)
			})
		}
	}
}
