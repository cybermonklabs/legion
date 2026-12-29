//go:build testhooks

package apitest

import (
	"strings"
	"testing"
)

func EmbeddingsConjunction(conditions ...string) string {
	var operands []string
	for _, condition := range conditions {
		if condition != "" {
			operands = append(operands, "("+condition+")")
		}
	}
	return strings.Join(operands, " AND ")
}

func (tree SearchPlanTree) BitmapCondition(t *testing.T, at int, catalog *PlanIndexCatalog) string {
	t.Helper()
	node := tree.Nodes[at]
	if node.Type == "Bitmap Index Scan" {
		return EmbeddingsConjunction(node.IndexCond, catalog.Predicate(t, node.Index))
	}
	var children []string
	for _, child := range tree.Children[at] {
		children = append(children, "("+tree.BitmapCondition(t, child, catalog)+")")
	}
	operator := " AND "
	if node.Type == "BitmapOr" {
		operator = " OR "
	}
	return strings.Join(children, operator)
}
