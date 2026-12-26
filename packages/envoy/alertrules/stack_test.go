package alertrules_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/alertrules"
)

// testStack is the stack the rule tests' render selects.
var testStack = alertrules.Stack{
	ProjectID:         "test-project",
	Cluster:           "test-cluster",
	Namespace:         "test-namespace",
	CatchupDeployment: "test-catchup",
}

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
