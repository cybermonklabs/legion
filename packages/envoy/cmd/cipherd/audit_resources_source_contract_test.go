//go:build multiprocess

package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func resourceNativeSourceContract(t *testing.T, r *resourceRig, e *auditEvidence, p auditPublished) {
	t.Helper()
	var volatility string
	if err := r.admin.QueryRow(r.ctx, `select provolatile::text from pg_proc where oid='audit_projection_spans_v1(xid8,text,uuid,uuid,uuid,text,jsonb,jsonb)'::regprocedure`).Scan(&volatility); err != nil {
		t.Fatal("read the installed span helper's volatility")
	}
	var query string
	prefix := "declare audit_projection_v1 scroll cursor without hold for "
	for _, s := range r.relays[0].Statements() {
		if strings.HasPrefix(s.SQL, prefix) {
			query = strings.TrimPrefix(s.SQL, prefix)
			break
		}
	}
	if query == "" {
		e.judge("native-source-contract", "installed-source", false, "actual deterministic non-VOLATILE native helper and indexed identity selector", map[string]any{"provolatile": volatility, "source_observed": false})
		return
	}
	var plan json.RawMessage
	err := r.admin.QueryRow(r.ctx, "explain (analyze,buffers,format json) "+query, pgx.QueryExecModeDescribeExec, uuid.UUID(p.Identity.SourceGeneration), p.Identity.At, p.Identity.AuditID).Scan(&plan)
	if err != nil {
		e.judge("native-source-contract", "actual-explain", false, "the actual source query has an observed execution plan", map[string]any{"explain_error": true})
		return
	}
	auditFixtureCapture(t, "projection-explain.json", []string{"SQL", "EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON)", "actual relay DECLARE source query, bound generation/time/id"}, string(plan), 0)
	var nodes []map[string]any
	if err := json.Unmarshal(plan, &nodes); err != nil {
		t.Fatal("actual EXPLAIN JSON did not parse")
	}
	auditScans := 0
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if relation, _ := v["Relation Name"].(string); relation == "audit" {
				auditScans++
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	for _, node := range nodes {
		walk(node)
	}
	e.judge("native-source-contract", "actual-explain-and-volatility", (volatility == "s" || volatility == "i") && auditScans == 1, "non-VOLATILE helper and one actual audit identity selection; no incidental topology or one-TOAST-read claim", map[string]any{"provolatile": volatility, "audit_scan_nodes": auditScans, "plan": nodes})
}
