package check

import (
	"fmt"
	"strings"
	"testing"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// containsAbsence is whether expr calls absent or absent_over_time at any depth.
func containsAbsence(expr parser.Expr) bool {
	found := false
	parser.Inspect(expr, func(node parser.Node, _ []parser.Node) error {
		if call, ok := node.(*parser.Call); ok && (call.Func.Name == "absent" || call.Func.Name == "absent_over_time") {
			found = true
		}
		return nil
	})
	return found
}

// matchesOnNothing is whether a binary operation matches on an empty label list, `on ()`.
func matchesOnNothing(b *parser.BinaryExpr) bool {
	return b.VectorMatching != nil && b.VectorMatching.On && len(b.VectorMatching.MatchingLabels) == 0
}

// absenceJoinProblems names each binary operation between two instant vectors, other than `or`,
// with an absence operand at any depth, that matches other than `on ()`: Managed Prometheus gives
// an absence no selector labels, so such a join matches nothing there, while promtool keeps the
// labels and fires it.
func absenceJoinProblems(rules []rule) []string {
	var problems []string
	for _, r := range rules {
		parser.Inspect(r.expr, func(node parser.Node, _ []parser.Node) error {
			b, ok := node.(*parser.BinaryExpr)
			if !ok || b.Op == parser.LOR || b.LHS.Type() != parser.ValueTypeVector || b.RHS.Type() != parser.ValueTypeVector {
				return nil
			}
			if (containsAbsence(b.LHS) || containsAbsence(b.RHS)) && !matchesOnNothing(b) {
				problems = append(problems, fmt.Sprintf("%s: %s joins an absence other than on (), which matches nothing in Managed Prometheus", r.source.Name, b))
			}
			return nil
		})
	}
	return problems
}

// Every join on an absence matches on an empty label list.
func TestEveryJoinOnAnAbsenceMatchesOnAnEmptyLabelList(t *testing.T) {
	t.Parallel()
	_, rules := freshRender(t)
	if problems := absenceJoinProblems(rules); len(problems) > 0 {
		t.Fatalf("the rules of %s:\n%s", rulesFile, strings.Join(problems, "\n"))
	}
}

// selectsExactly is whether vs selects label by one equality matcher on value and no other
// matcher of that label.
func selectsExactly(vs *parser.VectorSelector, label, value string) bool {
	found := false
	for _, m := range vs.LabelMatchers {
		if m.Name != label {
			continue
		}
		if m.Type != labels.MatchEqual || m.Value != value {
			return false
		}
		found = true
	}
	return found
}

// isDeployment is whether expr is a selector of the Deployment gauge.
func isDeployment(expr parser.Expr) bool {
	vs, ok := unparen(expr).(*parser.VectorSelector)
	return ok && metricName(vs) == deploymentSeries
}

// joinsDeployment is whether every result of expr needs catch-up's Deployment present: an
// aggregation of such an expression, a join `and on ()` to the Deployment, or an `or` of two such
// expressions.
func joinsDeployment(expr parser.Expr) bool {
	switch n := unparen(expr).(type) {
	case *parser.AggregateExpr:
		return joinsDeployment(n.Expr)
	case *parser.BinaryExpr:
		switch n.Op {
		case parser.LAND:
			return isDeployment(n.RHS) && matchesOnNothing(n)
		case parser.LOR:
			return joinsDeployment(n.LHS) && joinsDeployment(n.RHS)
		}
	}
	return false
}

// stackProblems names what breaks the stack's selection in each rule with catchupOwner: a
// catch-up, fan-out, Cipher or Deployment selector that selects the stack's project, cluster or
// namespace other than by one equality matcher; a Deployment selector of another Deployment; an
// operation on the Deployment other than a join `and on ()` with it on the right, such as a
// comparison of its replicas, which would stay silent at 0 replicas; a rule on catch-up's own
// series that can match on absence and is not joined to the Deployment; and a session-hold rule
// that needs catch-up's Deployment.
func stackProblems(rules []rule) []string {
	stack := []struct{ label, value string }{
		{"project_id", testStack.ProjectID},
		{"cluster", testStack.Cluster},
		{"namespace", testStack.Namespace},
	}
	var problems []string
	for _, r := range rules {
		if r.source.Owner != catchupOwner {
			continue
		}
		ownSeries, deployment := false, false
		parser.Inspect(r.expr, func(node parser.Node, _ []parser.Node) error {
			if b, ok := node.(*parser.BinaryExpr); ok && (isDeployment(b.LHS) || isDeployment(b.RHS)) && (b.Op != parser.LAND || !isDeployment(b.RHS) || !matchesOnNothing(b)) {
				problems = append(problems, fmt.Sprintf("%s: %s joins the Deployment other than `and on ()` on its right", r.source.Name, b))
			}
			vs, ok := node.(*parser.VectorSelector)
			if !ok {
				return nil
			}
			name := metricName(vs)
			ownSeries = ownSeries || strings.HasPrefix(name, "envoy_catchup_")
			if strings.HasPrefix(name, "envoy_catchup_") || strings.HasPrefix(name, "envoy_fanout_") || strings.HasPrefix(name, "cipher_") || name == deploymentSeries {
				for _, s := range stack {
					if !selectsExactly(vs, s.label, s.value) {
						problems = append(problems, fmt.Sprintf("%s: %s selects %s other than by one equality matcher on the stack's value", r.source.Name, vs, s.label))
					}
				}
			}
			if name != deploymentSeries {
				return nil
			}
			deployment = true
			if !selectsExactly(vs, "deployment", testStack.CatchupDeployment) {
				problems = append(problems, fmt.Sprintf("%s: %s selects another Deployment than catch-up's", r.source.Name, vs))
			}
			return nil
		})
		if ownSeries && containsAbsence(r.expr) && !joinsDeployment(r.expr) {
			problems = append(problems, fmt.Sprintf("%s: it can match on absence and is not joined `and on ()` to catch-up's Deployment, so it fires on a stack with no catch-up", r.source.Name))
		}
		if r.source.Name == sessionHoldRule && deployment {
			problems = append(problems, fmt.Sprintf("%s: it reads catch-up's Deployment, and a hold past its bound is a stall whether or not catch-up is deployed", r.source.Name))
		}
	}
	return problems
}

// Every catch-up, fan-out and Cipher selector of catch-up's rules selects the stack by equality,
// and each of catch-up's rules that can match on absence needs catch-up's Deployment present.
func TestEveryCatchupSelectorUsesExactStackMatchersAndAbsenceUsesItsDeployment(t *testing.T) {
	t.Parallel()
	_, rules := freshRender(t)
	if problems := stackProblems(rules); len(problems) > 0 {
		t.Fatalf("the rules of %s:\n%s", rulesFile, strings.Join(problems, "\n"))
	}
}
