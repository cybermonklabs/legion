//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type AnalyzedNode struct {
	NodeType         string         `json:"Node Type"`
	JoinType         string         `json:"Join Type,omitempty"`
	Relationship     string         `json:"Parent Relationship,omitempty"`
	SubplanName      string         `json:"Subplan Name,omitempty"`
	RelationName     string         `json:"Relation Name,omitempty"`
	Alias            string         `json:"Alias,omitempty"`
	IndexName        string         `json:"Index Name,omitempty"`
	CTEName          string         `json:"CTE Name,omitempty"`
	FunctionName     string         `json:"Function Name,omitempty"`
	ScanDirection    string         `json:"Scan Direction,omitempty"`
	IndexCond        string         `json:"Index Cond,omitempty"`
	Filter           string         `json:"Filter,omitempty"`
	SortKey          []string       `json:"Sort Key,omitempty"`
	Rows             float64        `json:"Actual Rows"`
	Loops            float64        `json:"Actual Loops"`
	TotalTime        float64        `json:"Actual Total Time,omitempty"`
	HeapFetches      float64        `json:"Heap Fetches,omitempty"`
	RemovedByFilter  float64        `json:"Rows Removed by Filter,omitempty"`
	RemovedByJoin    float64        `json:"Rows Removed by Join Filter,omitempty"`
	RemovedByRecheck float64        `json:"Rows Removed by Index Recheck,omitempty"`
	SharedHitBlocks  float64        `json:"Shared Hit Blocks,omitempty"`
	SharedReadBlocks float64        `json:"Shared Read Blocks,omitempty"`
	TempReadBlocks   float64        `json:"Temp Read Blocks,omitempty"`
	TempWriteBlocks  float64        `json:"Temp Written Blocks,omitempty"`
	Plans            []AnalyzedNode `json:"Plans,omitempty"`
}

func (node AnalyzedNode) Name() string {
	described := node.NodeType
	if node.RelationName != "" {
		described += " on " + node.RelationName
	}
	if node.IndexName != "" {
		described += " using " + node.IndexName
	}
	return described
}

func (node AnalyzedNode) EveryNode() []AnalyzedNode {
	nodes := []AnalyzedNode{node}
	for _, child := range node.Plans {
		nodes = append(nodes, child.EveryNode()...)
	}
	return nodes
}

func AnalyzePlan(t *testing.T, database *store.Store, statement string, arguments ...any) (AnalyzedNode, string) {
	t.Helper()
	return analyzePlanOn(t, context.Background(), database.Pool, statement, arguments...)
}

func analyzePlanOn(t *testing.T, ctx context.Context, pool *store.Pool, statement string, arguments ...any) (AnalyzedNode, string) {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(ctx, "explain (analyze, format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the statement: %v", err)
	}
	return analyzedPlanOf(t, raw)
}

func analyzedPlanOf(t *testing.T, raw []byte) (AnalyzedNode, string) {
	t.Helper()
	var plans []struct {
		Plan AnalyzedNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the explain answer (%v): %s", err, raw)
	}
	return plans[0].Plan, string(raw)
}
