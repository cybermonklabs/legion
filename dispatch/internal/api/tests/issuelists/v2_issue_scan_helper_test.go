//go:build testhooks

package issuelists_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
)

const (
	issuesTable    = "issues"
	lastEventTable = "issue_last_event"
)

type issueScanPart string

const (
	issueScanStart        issueScanPart = "start"
	issueScanChain        issueScanPart = "chain"
	issueScanPageItem     issueScanPart = "page_item"
	issueScanUnclassified issueScanPart = "unclassified"
)

type issueScanRecord struct {
	PlanKind  string
	Statement int
	Relation  string
	Part      issueScanPart
	CTE       string
	Index     string
	IndexCond string
	Node      explaintest.Node
	RowsRead  float64
}

func (r issueScanRecord) String() string {
	return fmt.Sprintf("[%s stmt#%d %s part=%s cte=%q index=%q alias=%q %s cond=%q filter=%q loops=%.0f rows=%.0f remFilter=%.0f remRecheck=%.0f heap=%.0f => read=%.0f]",
		r.PlanKind, r.Statement, r.Relation, r.Part, r.CTE, r.Index, r.Node.Alias, r.Node.String(),
		r.Node.IndexCond, r.Node.Filter, r.Node.Loops, r.Node.Rows,
		r.Node.RowsRemovedByFilter, r.Node.RowsRemovedByIndexRecheck, r.Node.HeapFetches, r.RowsRead)
}

type issueScanReport struct {
	Statements []apitest.SpeedStatement
	Custom     []issueScanRecord
	Generic    []issueScanRecord
	Examined   []examinedRecord
	Outlines   []string
}

type examinedRecord struct {
	PlanKind  string
	Statement int
	Rows      float64
}

func (rep issueScanReport) statementRows(planKind string, statement int, relation string, part issueScanPart) float64 {
	scans := rep.Custom
	if planKind == "generic" {
		scans = rep.Generic
	}
	total := 0.0
	for _, s := range scans {
		if s.Statement == statement && s.Relation == relation && s.Part == part {
			total += s.RowsRead
		}
	}
	return total
}

func (rep issueScanReport) maxStatementRows(planKind string, part issueScanPart) float64 {
	return rep.maxStatementRowsOf(planKind, issuesTable, part)
}

func (rep issueScanReport) maxStatementRowsOf(planKind, relation string, part issueScanPart) float64 {
	most := 0.0
	for statement := range rep.Statements {
		most = max(most, rep.statementRows(planKind, statement+1, relation, part))
	}
	return most
}

func (rep issueScanReport) maxExamined() (float64, bool) {
	most := 0.0
	for _, record := range rep.Examined {
		most = max(most, record.Rows)
	}
	return most, len(rep.Examined) > 0
}

func (rep issueScanReport) rowsByPart(planKind string) map[issueScanPart]float64 {
	return rep.rowsByPartOf(planKind, issuesTable)
}

func (rep issueScanReport) rowsByPartOf(planKind, relation string) map[issueScanPart]float64 {
	scans := rep.Custom
	if planKind == "generic" {
		scans = rep.Generic
	}
	totals := map[issueScanPart]float64{}
	for _, s := range scans {
		if s.Relation == relation {
			totals[s.Part] += s.RowsRead
		}
	}
	return totals
}

func (rep issueScanReport) unclassified() []issueScanRecord {
	var bad []issueScanRecord
	for _, s := range rep.Custom {
		if s.Part == issueScanUnclassified {
			bad = append(bad, s)
		}
	}
	for _, s := range rep.Generic {
		if s.Part == issueScanUnclassified {
			bad = append(bad, s)
		}
	}
	return bad
}

func (rep issueScanReport) summary() string {
	var b strings.Builder
	for _, s := range rep.Custom {
		b.WriteString("  ")
		b.WriteString(s.String())
		b.WriteByte('\n')
	}
	for _, s := range rep.Generic {
		b.WriteString("  ")
		b.WriteString(s.String())
		b.WriteByte('\n')
	}
	return b.String()
}

type v2IssueScanRig struct {
	database       *store.Store
	handler        http.Handler
	sent           *storetest.SentStatements
	trace          *testserver.SpeedTrace
	disableSeqScan bool
}

func newV2IssueScanRig(t *testing.T, database *store.Store, extra testserver.TestServerOptions, disableSeqScan bool) *v2IssueScanRig {
	t.Helper()
	sent := &storetest.SentStatements{}
	trace := &testserver.SpeedTrace{}
	extra.Store = storetest.SentStore(t, database, sent)
	extra.Tracer = trace
	handler, _, _ := testserver.NewTestServer(t, extra)
	return &v2IssueScanRig{
		database:       database,
		handler:        handler,
		sent:           sent,
		trace:          trace,
		disableSeqScan: disableSeqScan,
	}
}

func (rig *v2IssueScanRig) measureRequest(t *testing.T, req *http.Request) (*httptest.ResponseRecorder, issueScanReport) {
	t.Helper()
	response, statements := rig.sendRequest(t, req)
	return response, analyzeStatementsIssuesScans(t, rig.database, statements, rig.disableSeqScan)
}

func (rig *v2IssueScanRig) measureRequestThatMayReadNothing(t *testing.T, req *http.Request) (*httptest.ResponseRecorder, issueScanReport) {
	t.Helper()
	response, statements := rig.sendRequestThatMayReadNothing(t, req)
	return response, analyzeStatementsIssuesScans(t, rig.database, statements, rig.disableSeqScan)
}

func (rig *v2IssueScanRig) sendRequest(t *testing.T, req *http.Request) (*httptest.ResponseRecorder, []apitest.SpeedStatement) {
	t.Helper()
	return rig.Send(t, req, false)
}

func (rig *v2IssueScanRig) sendRequestThatMayReadNothing(t *testing.T, req *http.Request) (*httptest.ResponseRecorder, []apitest.SpeedStatement) {
	t.Helper()
	return rig.Send(t, req, true)
}

func (rig *v2IssueScanRig) Send(t *testing.T, req *http.Request, mayReadNothing bool) (*httptest.ResponseRecorder, []apitest.SpeedStatement) {
	t.Helper()
	rig.trace.Take()
	beforeSent := len(rig.sent.Statements())
	ctx := context.WithValue(req.Context(), apitest.CountedRead{}, true)
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	rig.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s: status=%d body=%s", req.Method, req.URL.RequestURI(), rec.Code, rec.Body.String())
	}
	if blind := rig.sent.Blind(); len(blind) > 0 {
		t.Fatalf("SentStatements could not read connections: %v", blind)
	}
	wireStmts := rig.sent.Statements()[beforeSent:]
	traced, _ := rig.trace.Take()

	var measured []apitest.SpeedStatement
	tracedIdx := 0
	for _, ws := range wireStmts {
		if ws.Failed {
			t.Fatalf("wire statement failed (%s): %s", ws.Code, ws.SQL)
		}
		trimmed := strings.TrimSpace(ws.SQL)
		if trimmed == "" || trimmed == storetest.PoolPing || isTxControlSQL(trimmed) {
			continue
		}
		measures := v2IssueScanMeasures(strings.ToLower(trimmed))
		matched := false
		for j := tracedIdx; j < len(traced); j++ {
			if strings.TrimSpace(traced[j].Sql) == trimmed {
				if measures {
					measured = append(measured, traced[j])
				}
				tracedIdx = j + 1
				matched = true
				break
			}
		}
		if !matched && measures {
			t.Fatalf("untraced wire statement touched issues or a relation of an item's summary: %q (traced had %d entries)", trimmed, len(traced))
		}
	}
	if len(measured) == 0 && !mayReadNothing {
		t.Fatalf("%s %s sent no SQL statements", req.Method, req.URL.RequestURI())
	}
	return rec, measured
}

func v2IssueScanMeasures(statement string) bool {
	names := func(name string) bool { return strings.Contains(statement, name) }
	if names(issuesTable) || names(lastEventTable) {
		return true
	}
	findsTheEventHorizon := names("event_horizon") || names("pg_current_xact_id")
	return slices.ContainsFunc(v2PageRelations, func(relation v2PageRelation) bool {
		return names(relation.name) && (relation.name != "events" || !findsTheEventHorizon)
	})
}

func isTxControlSQL(trimmed string) bool {
	upper := strings.ToUpper(trimmed)
	for _, prefix := range []string{"BEGIN", "COMMIT", "ROLLBACK", "SET ", "DEALLOCATE ", "DISCARD "} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

func analyzeStatementsIssuesScans(t *testing.T, database *store.Store, stmts []apitest.SpeedStatement, disableSeqScan bool) issueScanReport {
	t.Helper()
	ctx := t.Context()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire explain connection: %v", err)
	}
	defer conn.Release()

	var settings []string
	if disableSeqScan {
		settings = []string{"set local enable_seqscan = off"}
	}

	report := issueScanReport{Statements: stmts}
	for i, stmt := range stmts {
		customPlan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, stmt.Sql, settings, stmt.Arguments...)
		report.Custom = append(report.Custom, collectIssueScans(t, "custom", i+1, stmt.Sql, customPlan)...)
		report.Examined = append(report.Examined, collectExamined(t, "custom", i+1, customPlan)...)
		report.Outlines = append(report.Outlines, fmt.Sprintf("custom stmt#%d:\n%s", i+1, explaintest.Outline(t, customPlan)))

		if len(stmt.Arguments) > 0 {
			params, literals := sqlParamsAndLiterals(t, stmt.Arguments)
			name := fmt.Sprintf("v2_scan_generic_%d", i+1)
			genericPlan := explaintest.AnalyzedGenericPlan(t, ctx, conn, name, stmt.Sql, params, literals, settings...)
			report.Generic = append(report.Generic, collectIssueScans(t, "generic", i+1, stmt.Sql, genericPlan)...)
			report.Examined = append(report.Examined, collectExamined(t, "generic", i+1, genericPlan)...)
			report.Outlines = append(report.Outlines, fmt.Sprintf("generic stmt#%d:\n%s", i+1, explaintest.Outline(t, genericPlan)))
		} else {
			report.Generic = append(report.Generic, collectIssueScans(t, "generic", i+1, stmt.Sql, customPlan)...)
		}
	}
	return report
}

func collectExamined(t *testing.T, planKind string, stmtNum int, planJSON json.RawMessage) []examinedRecord {
	t.Helper()
	var records []examinedRecord
	for _, node := range explaintest.Nodes(t, planJSON) {
		if node.SubplanName == "CTE changed_candidates" {
			records = append(records, examinedRecord{PlanKind: planKind, Statement: stmtNum, Rows: math.Round(node.Loops * node.Rows)})
		}
	}
	return records
}

func collectIssueScans(t *testing.T, planKind string, stmtNum int, sqlText string, planJSON json.RawMessage) []issueScanRecord {
	t.Helper()
	nodes := explaintest.Nodes(t, planJSON)
	cteOf := func(idx int) string {
		for cur := idx; cur >= 0; cur = nodes[cur].Parent {
			if name, ok := strings.CutPrefix(nodes[cur].SubplanName, "CTE "); ok {
				return name
			}
			if name, ok := strings.CutPrefix(nodes[cur].Subplan, "CTE "); ok {
				return name
			}
		}
		return ""
	}

	var scans []issueScanRecord
	for idx, node := range nodes {
		if node.Relation != issuesTable && node.Relation != lastEventTable {
			continue
		}
		rowsRead := math.Round(node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck))
		if node.Relation == issuesTable {
			rowsRead += node.HeapFetches
		}
		cte := cteOf(idx)
		index, indexCond := scanIndex(nodes, idx)
		part := classifyIssueScan(sqlText, cte, node, index, indexCond)
		scans = append(scans, issueScanRecord{
			PlanKind:  planKind,
			Statement: stmtNum,
			Relation:  node.Relation,
			Part:      part,
			CTE:       cte,
			Index:     index,
			IndexCond: indexCond,
			Node:      node,
			RowsRead:  rowsRead,
		})
	}
	return scans
}

func scanIndex(nodes []explaintest.Node, idx int) (name, cond string) {
	if nodes[idx].Type == "Bitmap Heap Scan" {
		for _, childIdx := range explaintest.Children(nodes)[idx] {
			if child := nodes[childIdx]; child.Type == "Bitmap Index Scan" && child.Index != "" {
				return child.Index, child.IndexCond
			}
		}
	}
	return nodes[idx].Index, nodes[idx].IndexCond
}

func classifyIssueScan(sqlText, cte string, node explaintest.Node, indexName, indexCond string) issueScanPart {
	switch node.Type {
	case "Seq Scan":
		return issueScanUnclassified
	case "Index Scan", "Index Only Scan", "Bitmap Index Scan", "Bitmap Heap Scan":
		if indexCond == "" && node.RecheckCond == "" {
			return issueScanUnclassified
		}
	default:
		return issueScanUnclassified
	}

	if node.Relation == lastEventTable {
		return classifyLastEventScan(cte, node, indexName)
	}

	if strings.TrimSpace(sqlText) == core.IssueHeldQuery && indexName == "issues_pkey" {
		return issueScanStart
	}
	if (node.Alias == "named_parent" || strings.HasPrefix(node.Alias, "named_parent_")) && indexName == "issues_pkey" {
		return issueScanChain
	}

	switch cte {
	case "ancestor_walk":
		if indexName == "issues_parent_key" || indexName == "issues_pkey" {
			return issueScanStart
		}
		return issueScanUnclassified
	case "candidates", "matched", "changed_candidates":
		if indexName == "issues_pkey" {
			return issueScanStart
		}
		return issueScanUnclassified
	case "anchor_chain", "subjects_chain", "filter_chain", "priority_resolved_chain", "advances_chain", "repo_chain", "comp_chain":
		if indexName == "issues_pkey" {
			return issueScanChain
		}
		return issueScanUnclassified
	case "page_targets":
		if indexName == "issues_pkey" {
			return issueScanPageItem
		}
		return issueScanUnclassified
	case "priority_descent", "advances_spread", "advances_above":
		return issueScanUnclassified
	}

	if cte == "" {
		if (node.Alias == "c" || strings.HasPrefix(node.Alias, "c_")) && indexName == "issues_parent_key" {
			return issueScanPageItem
		}
		if (node.Alias == "i" || strings.HasPrefix(node.Alias, "i_")) && indexName == "issues_pkey" {
			return issueScanPageItem
		}
	}

	return issueScanUnclassified
}

func classifyLastEventScan(cte string, node explaintest.Node, indexName string) issueScanPart {
	switch cte {
	case "changed_candidates":
		if indexName == "issue_last_event_last_event_id" || indexName == "issue_last_event_project_last_event_id" {
			return issueScanStart
		}
	case "candidates":
		if indexName == "issue_last_event_pkey" {
			return issueScanStart
		}
	case "":
		if (node.Alias == "l" || strings.HasPrefix(node.Alias, "l_")) && indexName == "issue_last_event_pkey" {
			return issueScanPageItem
		}
	}
	return issueScanUnclassified
}

func sqlParamsAndLiterals(t *testing.T, arguments []any) (params []string, literals []string) {
	t.Helper()
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	params = make([]string, 0, len(arguments))
	literals = make([]string, 0, len(arguments))
	for i, arg := range arguments {
		switch v := arg.(type) {
		case string:
			params = append(params, "text")
			literals = append(literals, quote(v))
		case *string:
			params = append(params, "text")
			if v == nil {
				literals = append(literals, "null")
			} else {
				literals = append(literals, quote(*v))
			}
		case bool:
			params = append(params, "boolean")
			if v {
				literals = append(literals, "true")
			} else {
				literals = append(literals, "false")
			}
		case int:
			params = append(params, "integer")
			literals = append(literals, fmt.Sprintf("%d", v))
		case int64:
			params = append(params, "bigint")
			literals = append(literals, fmt.Sprintf("%d", v))
		case []byte:
			params = append(params, "jsonb")
			if v == nil {
				literals = append(literals, "null")
			} else {
				literals = append(literals, quote(string(v))+"::jsonb")
			}
		case []string:
			params = append(params, "text[]")
			if v == nil {
				literals = append(literals, "null")
			} else if len(v) == 0 {
				literals = append(literals, "'{}'::text[]")
			} else {
				elems := make([]string, 0, len(v))
				for _, e := range v {
					elems = append(elems, quote(e))
				}
				literals = append(literals, "array["+strings.Join(elems, ", ")+"]::text[]")
			}
		case []int16:
			params = append(params, "smallint[]")
			if v == nil {
				literals = append(literals, "null")
			} else if len(v) == 0 {
				literals = append(literals, "'{}'::smallint[]")
			} else {
				elems := make([]string, 0, len(v))
				for _, e := range v {
					elems = append(elems, fmt.Sprintf("%d", e))
				}
				literals = append(literals, "array["+strings.Join(elems, ", ")+"]::smallint[]")
			}
		case time.Time:
			params = append(params, "timestamptz")
			literals = append(literals, quote(v.UTC().Format(time.RFC3339Nano))+"::timestamptz")
		case *time.Time:
			params = append(params, "timestamptz")
			if v == nil {
				literals = append(literals, "null")
			} else {
				literals = append(literals, quote(v.UTC().Format(time.RFC3339Nano))+"::timestamptz")
			}
		default:
			t.Fatalf("sqlParamsAndLiterals: unsupported argument #%d of type %T", i+1, arg)
		}
	}
	return params, literals
}
