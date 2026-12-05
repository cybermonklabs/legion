package pgplan

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// planNode is what the walks read of one "Plan" node of `EXPLAIN (FORMAT JSON)`. The walk is the
// one envoy's internal/explaintest descends (its planNode, nodesUnder), written again here because
// the daemon module cannot import that package (module github.com/sjawhar/envoy), with the fields
// these walks read that explaintest does not: a bitmap heap scan's lossy blocks, a Gather's
// workers, an index scan's searches, and an insert's arbiter indexes and conflicting rows.
type planNode struct {
	NodeType                  string            `json:"Node Type"`
	RelationName              string            `json:"Relation Name"`
	IndexName                 string            `json:"Index Name"`
	IndexCond                 *string           `json:"Index Cond"`
	Filter                    string            `json:"Filter"`
	RecheckCond               string            `json:"Recheck Cond"`
	ParentRelationship        string            `json:"Parent Relationship"`
	SubplanName               string            `json:"Subplan Name"`
	Operation                 string            `json:"Operation"`
	ActualLoops               float64           `json:"Actual Loops"`
	ActualRows                float64           `json:"Actual Rows"`
	RowsRemovedByFilter       float64           `json:"Rows Removed by Filter"`
	RowsRemovedByIndexRecheck float64           `json:"Rows Removed by Index Recheck"`
	ExactHeapBlocks           float64           `json:"Exact Heap Blocks"`
	LossyHeapBlocks           float64           `json:"Lossy Heap Blocks"`
	IndexSearches             float64           `json:"Index Searches"`
	WorkersPlanned            float64           `json:"Workers Planned"`
	WorkersLaunched           float64           `json:"Workers Launched"`
	SingleCopy                bool              `json:"Single Copy"`
	ConflictArbiterIndexes    []string          `json:"Conflict Arbiter Indexes"`
	ConflictingTuples         float64           `json:"Conflicting Tuples"`
	TuplesInserted            float64           `json:"Tuples Inserted"`
	SharedHitBlocks           float64           `json:"Shared Hit Blocks"`
	SharedReadBlocks          float64           `json:"Shared Read Blocks"`
	Plans                     []json.RawMessage `json:"Plans"`
}

// Node is one node of a plan as the walks answer it: its type, the relation and index it names,
// its index condition (empty where it carries none), its filter and recheck condition, the
// position of the node it is directly under (-1 for the root), and what an analyzed plan measured
// of it, each per loop where EXPLAIN prints a per-loop figure (Rows, RowsRemovedByFilter,
// RowsRemovedByIndexRecheck) and a total over its loops where PostgreSQL 18 prints one (Index
// Searches). A Bitmap Index Scan names no relation in its plan; the walk gives it the relation of
// the Bitmap Heap Scan whose bitmap it builds, so a scan of a relation's index is that relation's.
type Node struct {
	Type, Relation, Index        string
	IndexCond, Filter, Recheck   string
	HasIndexCond                 bool
	Parent                       int
	Operation                    string
	Loops, Rows                  float64
	RowsRemovedByFilter          float64
	RowsRemovedByIndexRecheck    float64
	ExactHeapBlocks, LossyBlocks float64
	IndexSearches                float64
	WorkersPlanned               float64
	WorkersLaunched              float64
	SingleCopy                   bool
	ConflictArbiters             []string
	ConflictingTuples            float64
	TuplesInserted               float64
	SharedHitBlocks              float64
	SharedReadBlocks             float64
}

// String names the node as a failure cites it.
func (n Node) String() string {
	parts := []string{n.Type}
	if n.Relation != "" {
		parts = append(parts, "on "+n.Relation)
	}
	if n.Index != "" {
		parts = append(parts, "using "+n.Index)
	}
	if n.IndexCond != "" {
		parts = append(parts, "("+n.IndexCond+")")
	}
	return strings.Join(parts, " ")
}

// OnePlan is the one "Plan" node of raw, an `EXPLAIN (FORMAT JSON)` answer. A statement explains to
// a top-level array of one plan; any other number is refused with the whole answer printed.
func OnePlan(t testing.TB, raw []byte) json.RawMessage {
	t.Helper()
	plan, err := onePlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func onePlan(raw []byte) (json.RawMessage, error) {
	var plans []struct {
		Plan json.RawMessage `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil {
		return nil, fmt.Errorf("decode the explain answer: %w", err)
	}
	if len(plans) != 1 {
		return nil, fmt.Errorf("explain answered %d plans; want one:\n%s", len(plans), raw)
	}
	return plans[0].Plan, nil
}

// Nodes is every node of plan, one "Plan" node of `EXPLAIN (FORMAT JSON)`, each before its
// children, in the order the plan lists them.
func Nodes(t testing.TB, plan json.RawMessage) []Node {
	t.Helper()
	nodes, err := nodesOf(plan)
	if err != nil {
		t.Fatal(err)
	}
	return nodes
}

func nodesOf(plan json.RawMessage) ([]Node, error) {
	nodes, err := nodesUnder(plan, -1, nil)
	if err != nil {
		return nil, err
	}
	for i := range nodes {
		if nodes[i].Type != "Bitmap Index Scan" {
			continue
		}
		for up := nodes[i].Parent; up >= 0; up = nodes[up].Parent {
			if nodes[up].Type == "Bitmap Heap Scan" {
				nodes[i].Relation = nodes[up].Relation
				break
			}
		}
	}
	return nodes, nil
}

func nodesUnder(raw json.RawMessage, parent int, nodes []Node) ([]Node, error) {
	var node planNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil, fmt.Errorf("decode plan node: %w", err)
	}
	found := Node{
		Type: node.NodeType, Relation: node.RelationName, Index: node.IndexName,
		Filter: node.Filter, Recheck: node.RecheckCond, Parent: parent, Operation: node.Operation,
		Loops: node.ActualLoops, Rows: node.ActualRows,
		RowsRemovedByFilter: node.RowsRemovedByFilter, RowsRemovedByIndexRecheck: node.RowsRemovedByIndexRecheck,
		ExactHeapBlocks: node.ExactHeapBlocks, LossyBlocks: node.LossyHeapBlocks,
		IndexSearches: node.IndexSearches, WorkersPlanned: node.WorkersPlanned, WorkersLaunched: node.WorkersLaunched,
		SingleCopy: node.SingleCopy, ConflictArbiters: node.ConflictArbiterIndexes,
		ConflictingTuples: node.ConflictingTuples, TuplesInserted: node.TuplesInserted,
		SharedHitBlocks: node.SharedHitBlocks, SharedReadBlocks: node.SharedReadBlocks,
	}
	if node.IndexCond != nil {
		found.IndexCond, found.HasIndexCond = *node.IndexCond, true
	}
	position := len(nodes)
	nodes = append(nodes, found)
	for _, child := range node.Plans {
		var err error
		if nodes, err = nodesUnder(child, position, nodes); err != nil {
			return nil, err
		}
	}
	return nodes, nil
}

// SeqScans is every sequential scan of relation in plan, a parallel one included.
func SeqScans(t testing.TB, plan json.RawMessage, relation string) []Node {
	t.Helper()
	var scans []Node
	for _, node := range Nodes(t, plan) {
		if (node.Type == "Seq Scan" || node.Type == "Parallel Seq Scan") && node.Relation == relation {
			scans = append(scans, node)
		}
	}
	return scans
}

// isIndexScan reports whether a node of this type reads a relation through an index, and so can
// carry an Index Cond.
func isIndexScan(nodeType string) bool {
	switch nodeType {
	case "Index Scan", "Index Only Scan", "Bitmap Index Scan":
		return true
	}
	return false
}

// IndexScans is every index scan of relation in plan: each Index Scan, Index Only Scan and Bitmap
// Index Scan that reads one of its indexes, with the index and its condition. A Bitmap Heap Scan
// is not one: its rows come from the Bitmap Index Scans under it, which are.
func IndexScans(t testing.TB, plan json.RawMessage, relation string) []Node {
	t.Helper()
	var scans []Node
	for _, node := range Nodes(t, plan) {
		if isIndexScan(node.Type) && node.Relation == relation {
			scans = append(scans, node)
		}
	}
	return scans
}

// Scans is every scan of relation in plan that reads its rows or its index entries: its
// sequential scans and its index scans (IndexScans). A Bitmap Heap Scan counts through the Bitmap
// Index Scans under it, so a bitmap over one index is one scan.
func Scans(t testing.TB, plan json.RawMessage, relation string) []Node {
	t.Helper()
	return append(SeqScans(t, plan, relation), IndexScans(t, plan, relation)...)
}

// LossyScans is each Bitmap Heap Scan of relation in plan whose bitmap went lossy (Lossy Heap
// Blocks above zero) or whose recheck removed rows: such a scan reads rows its index condition does
// not hold, and EXPLAIN's per-loop average of the rows it removed cannot count them.
func LossyScans(t testing.TB, plan json.RawMessage, relation string) []Node {
	t.Helper()
	var lossy []Node
	for _, node := range Nodes(t, plan) {
		if node.Type == "Bitmap Heap Scan" && node.Relation == relation && (node.LossyBlocks > 0 || node.RowsRemovedByIndexRecheck > 0) {
			lossy = append(lossy, node)
		}
	}
	return lossy
}

// ParallelNodes is each Gather or Gather Merge node of plan, with its Workers Launched.
func ParallelNodes(t testing.TB, plan json.RawMessage) []Node {
	t.Helper()
	var gathers []Node
	for _, node := range Nodes(t, plan) {
		if node.Type == "Gather" || node.Type == "Gather Merge" {
			gathers = append(gathers, node)
		}
	}
	return gathers
}

// WorkersLaunched is the workers plan's Gather and Gather Merge nodes launched, summed.
func WorkersLaunched(t testing.TB, plan json.RawMessage) int64 {
	t.Helper()
	var workers float64
	for _, gather := range ParallelNodes(t, plan) {
		workers += gather.WorkersLaunched
	}
	return int64(workers)
}

// ConflictArbiters is the Conflict Arbiter Indexes of each ModifyTable node of plan that inserts
// with `on conflict`, in the order the plan lists them.
func ConflictArbiters(t testing.TB, plan json.RawMessage) []string {
	t.Helper()
	var arbiters []string
	for _, node := range Nodes(t, plan) {
		if node.Type == "ModifyTable" {
			arbiters = append(arbiters, node.ConflictArbiters...)
		}
	}
	return arbiters
}

// ConflictingTuples is the Conflicting Tuples of each ModifyTable node of plan, summed: the rows an
// `insert ... on conflict` found already stored.
func ConflictingTuples(t testing.TB, plan json.RawMessage) int64 {
	t.Helper()
	var conflicting float64
	for _, node := range Nodes(t, plan) {
		if node.Type == "ModifyTable" {
			conflicting += node.ConflictingTuples
		}
	}
	return int64(conflicting)
}

// Blocks is the shared buffers a plan hit in the cache and read into it.
type Blocks struct {
	Hit, Read int64
}

// SharedBlocks is the shared buffers plan's root, and so its whole tree, hit and read, as an
// analyzed plan with BUFFERS reports them: in a parallel plan they count its workers' too.
func SharedBlocks(t testing.TB, plan json.RawMessage) Blocks {
	t.Helper()
	nodes := Nodes(t, plan)
	if len(nodes) == 0 {
		return Blocks{}
	}
	return Blocks{Hit: int64(nodes[0].SharedHitBlocks), Read: int64(nodes[0].SharedReadBlocks)}
}

// indexSearchesOf is the Index Searches plan's index scans report for the indexes named in
// indexes, each a total over the scan's loops (PostgreSQL 18), and the probes an `insert ... on
// conflict` into relation makes of its arbiter indexes outside any scan node: one of each arbiter
// for each row the insert handles, the rows it inserted and the rows it found conflicting.
func indexSearchesOf(nodes []Node, relation string, indexes map[string]bool) int64 {
	var searches float64
	for _, node := range nodes {
		if isIndexScan(node.Type) && indexes[node.Index] {
			searches += node.IndexSearches
		}
		if node.Type == "ModifyTable" && node.Operation == "Insert" && node.Relation == relation && len(node.ConflictArbiters) > 0 {
			searches += float64(len(node.ConflictArbiters)) * (node.TuplesInserted + node.ConflictingTuples)
		}
	}
	return int64(searches)
}
