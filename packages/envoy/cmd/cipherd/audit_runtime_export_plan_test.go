//go:build multiprocess

package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// The statement is the current lag sampler's actual branch for the durable
// cursor. No planner setting, hint or fake EXPLAIN result changes its choice.
func exportLagPlan(t *testing.T, r *exportRig, generation audit.SourceGeneration) (bool, map[string]any) {
	t.Helper()
	if _, err := r.db.Exec(r.ctx, "vacuum analyze audit"); err != nil {
		t.Fatal("prepare real backlog visibility statistics: ", err)
	}
	cursor := r.cursor(generation)
	query := `select least(
	(select min(at) from (select at from audit where source_generation = $1 and xact_id is null and id > $2 order by id offset 0) as legacy),
	(select min(at) from (select at from audit where source_generation = $1 and xact_id is not null order by xact_id, id offset 0) as xact))`
	arg := any(cursor.AuditID)
	args := []any{generation.String(), arg}
	if cursor.Phase == audit.CursorXact {
		query = `select min(at) from (select at from audit
	where source_generation = $1 and xact_id is not null and (xact_id, id) > ($2::text::xid8, $3) order by xact_id, id offset 0) as tail`
		args = []any{generation.String(), strconv.FormatUint(cursor.XactID, 10), cursor.AuditID}
	}
	var raw []byte
	if err := r.db.QueryRow(r.ctx, "explain (analyze,buffers,format json) "+query, args...).Scan(&raw); err != nil {
		t.Fatal("read the actual backlog lag plan: ", err)
	}
	var plans []struct {
		Plan      map[string]any `json:"Plan"`
		Execution float64        `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatal("PostgreSQL EXPLAIN did not return one plan")
	}
	indexOnly, noSort := false, true
	indexRows := float64(0)
	nodes := []string{}
	var visit func(map[string]any)
	visit = func(node map[string]any) {
		kind, _ := node["Node Type"].(string)
		nodes = append(nodes, kind)
		if kind == "Index Only Scan" {
			indexOnly = true
			rows, _ := node["Actual Rows"].(float64)
			indexRows += rows
		}
		if strings.Contains(kind, "Sort") || kind == "Seq Scan" || kind == "Bitmap Heap Scan" {
			noSort = false
		}
		if children, ok := node["Plans"].([]any); ok {
			for _, child := range children {
				if child, ok := child.(map[string]any); ok {
					visit(child)
				}
			}
		}
	}
	visit(plans[0].Plan)
	return indexOnly && noSort && indexRows >= 25000, map[string]any{"node_types": nodes, "index_rows_observed": indexRows, "execution_ms": plans[0].Execution, "plan_sha256": exportDigest(raw), "actual_plan": json.RawMessage(raw), "index_only": indexOnly, "no_sort_or_heap_scan": noSort}
}
