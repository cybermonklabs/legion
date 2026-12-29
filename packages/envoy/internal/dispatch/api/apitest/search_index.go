//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type PlanNode struct {
	NodeType    string     `json:"Node Type"`
	Alias       string     `json:"Alias,omitempty"`
	Relation    string     `json:"Relation Name,omitempty"`
	IndexName   string     `json:"Index Name,omitempty"`
	IndexCond   string     `json:"Index Cond,omitempty"`
	RecheckCond string     `json:"Recheck Cond,omitempty"`
	Filter      string     `json:"Filter,omitempty"`
	JoinFilter  string     `json:"Join Filter,omitempty"`
	SubplanName string     `json:"Subplan Name,omitempty"`
	Plans       []PlanNode `json:"Plans,omitempty"`
}

func (node PlanNode) Conditions() []string {
	return []string{node.IndexCond, node.RecheckCond, node.Filter, node.JoinFilter}
}

func (node *PlanNode) Find(match func(PlanNode) bool) *PlanNode {
	if match(*node) {
		return node
	}
	for i := range node.Plans {
		if found := node.Plans[i].Find(match); found != nil {
			return found
		}
	}
	return nil
}

func (node *PlanNode) PathTo(match func(PlanNode) bool) []PlanNode {
	if match(*node) {
		return []PlanNode{*node}
	}
	for i := range node.Plans {
		if found := node.Plans[i].PathTo(match); found != nil {
			return append([]PlanNode{*node}, found...)
		}
	}
	return nil
}

func StatementLiterals(t *testing.T, connection *pgxpool.Conn, statement string, arguments []any) (types, literals []string) {
	t.Helper()
	ctx := context.Background()
	types = StatementTypes(t, connection, statement)
	if len(types) != len(arguments) {
		t.Fatalf("the statement takes %d parameters and %d arguments were given", len(types), len(arguments))
	}
	if len(types) == 0 {
		return types, nil
	}
	var query strings.Builder
	query.WriteString("select array[")
	for index, typeName := range types {
		if index > 0 {
			query.WriteByte(',')
		}
		fmt.Fprintf(&query, "quote_nullable(($%d::%s)::text)", index+1, typeName)
	}
	query.WriteByte(']')
	if err := connection.QueryRow(ctx, query.String(), arguments...).Scan(&literals); err != nil {
		t.Fatalf("quote the statement's parameters as %v: %v", types, err)
	}
	for index, name := range types {
		literals[index] += "::" + name
	}
	return types, literals
}

func StatementTypes(t *testing.T, connection *pgxpool.Conn, statement string) []string {
	t.Helper()
	ctx := context.Background()
	description, err := connection.Conn().PgConn().Prepare(ctx, "", statement, nil)
	if err != nil {
		t.Fatalf("describe the statement's parameters: %v", err)
	}
	var types []string
	if err := connection.QueryRow(ctx, `
		select array(select format_type(oid, null)
		from unnest($1::oid[]) with ordinality as parameters(oid, n) order by n)`, description.ParamOIDs).Scan(&types); err != nil {
		t.Fatalf("name the statement's parameter types: %v", err)
	}
	return types
}

type PlanIndexCatalog struct {
	Database *store.Store
	Read     map[string][3]string
}

func (c *PlanIndexCatalog) Of(t *testing.T, index string) (table, method string) {
	t.Helper()
	known := c.index(t, index)
	return known[0], known[1]
}

func (c *PlanIndexCatalog) Predicate(t *testing.T, index string) string {
	t.Helper()
	return c.index(t, index)[2]
}

func (c *PlanIndexCatalog) index(t *testing.T, index string) [3]string {
	t.Helper()
	if known, ok := c.Read[index]; ok {
		return known
	}
	var known [3]string
	if err := c.Database.Pool.QueryRow(context.Background(), `
		select i.indrelid::regclass::text, am.amname::text, coalesce(pg_get_expr(i.indpred, i.indrelid), '')
		  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam
		 where i.indexrelid = $1::regclass`, index).Scan(&known[0], &known[1], &known[2]); err != nil {
		t.Fatalf("read the table, access method and predicate of the index %s: %v", index, err)
	}
	c.Read[index] = known
	return known
}

type SearchPlanTree struct {
	Nodes    []explaintest.Node
	Children [][]int
	Plan     json.RawMessage
}

func NewSearchPlanTree(t testing.TB, plan json.RawMessage) SearchPlanTree {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	return SearchPlanTree{Nodes: nodes, Children: explaintest.Children(nodes), Plan: plan}
}

func (tree SearchPlanTree) RelationOf(t *testing.T, at int, catalog *PlanIndexCatalog) string {
	t.Helper()
	node := tree.Nodes[at]
	if node.Relation == "" && node.Index != "" {
		table, _ := catalog.Of(t, node.Index)
		return table
	}
	return node.Relation
}

func (tree SearchPlanTree) Reads(t *testing.T, nodes []int, relation string, catalog *PlanIndexCatalog) bool {
	t.Helper()
	return slices.ContainsFunc(nodes, func(at int) bool { return tree.RelationOf(t, at, catalog) == relation })
}

func (tree SearchPlanTree) UnderRelation(t *testing.T, at int, relation string, catalog *PlanIndexCatalog) bool {
	t.Helper()
	return tree.Above(at, func(above int) bool { return tree.RelationOf(t, above, catalog) == relation })
}

func (tree SearchPlanTree) Above(at int, holds func(above int) bool) bool {
	for above := tree.Nodes[at].Parent; above >= 0; above = tree.Nodes[above].Parent {
		if holds(above) {
			return true
		}
	}
	return false
}

func (tree SearchPlanTree) PhysicalScanOf(t *testing.T, at int, relation string, catalog *PlanIndexCatalog) bool {
	t.Helper()
	return tree.RelationOf(t, at, catalog) == relation &&
		(tree.Nodes[at].Type != "Bitmap Index Scan" || !tree.UnderRelation(t, at, relation, catalog))
}

func (tree SearchPlanTree) kindsArms() ([]int, bool) {
	cte := -1
	for _, name := range []string{"CTE kinds", "CTE ranked_legs", "CTE legs"} {
		if cte = slices.IndexFunc(tree.Nodes, func(node explaintest.Node) bool { return node.SubplanName == name }); cte >= 0 {
			break
		}
	}
	if cte < 0 {
		return nil, false
	}
	for queue := []int{cte}; len(queue) > 0; queue = queue[1:] {
		if tree.Nodes[queue[0]].Type == "Append" {
			return tree.Children[queue[0]], true
		}
		queue = append(queue, tree.Children[queue[0]]...)
	}
	return nil, false
}

var embeddingsKind = regexp.MustCompile(`kind = '([a-z_]+)'`)

func (tree SearchPlanTree) MeaningArms(t *testing.T, catalog *PlanIndexCatalog) (map[string][]int, bool) {
	t.Helper()
	arms, found := tree.kindsArms()
	if !found {
		return nil, false
	}
	meaning := map[string][]int{}
	for _, arm := range arms {
		nodes := explaintest.Subtree(tree.Nodes, arm)
		for _, at := range nodes {
			if tree.RelationOf(t, at, catalog) != "embeddings" {
				continue
			}
			node := tree.Nodes[at]
			tested := node.IndexCond + " " + node.RecheckCond + " " + node.Filter
			if node.Index != "" {
				tested += " " + catalog.Predicate(t, node.Index)
			}
			if kind := embeddingsKind.FindStringSubmatch(tested); kind != nil {
				meaning[kind[1]] = nodes
				break
			}
		}
	}
	return meaning, true
}

func (tree SearchPlanTree) Describe(nodes []int) string {
	lines := make([]string, 0, len(nodes))
	for _, at := range nodes {
		lines = append(lines, tree.Nodes[at].String())
	}
	return strings.Join(lines, "\n")
}
