//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type relationReads struct {
	heap, Entries, scans float64
	Indexes              map[string]bool
	SeqScan              bool
}

type PlanReads map[string]*relationReads

func (p PlanReads) Of(relation string) *relationReads {
	reads := p[relation]
	if reads == nil {
		reads = &relationReads{Indexes: map[string]bool{}}
		p[relation] = reads
	}
	return reads
}

func (p PlanReads) Heap(relation string) int {
	if reads := p[relation]; reads != nil {
		return int(math.Round(reads.heap))
	}
	return 0
}

// String names every table read, with its heap rows, its index entries and the indexes read.
func (p PlanReads) String() string {
	if len(p) == 0 {
		return "no table"
	}
	var parts []string
	for _, relation := range slices.Sorted(maps.Keys(p)) {
		reads := p[relation]
		through := slices.Sorted(maps.Keys(reads.Indexes))
		if reads.SeqScan {
			through = append(through, "a sequential scan")
		}
		parts = append(parts, fmt.Sprintf("%s %d heap rows, %d index entries, %d scans/probes (%s)",
			relation, int(math.Round(reads.heap)), int(math.Round(reads.Entries)), int(math.Round(reads.scans)), strings.Join(through, ", ")))
	}
	return strings.Join(parts, "; ")
}

var heapReadingScans = map[string]bool{
	"Seq Scan": true, "Index Scan": true, "Bitmap Heap Scan": true, "Tid Scan": true, "Tid Range Scan": true, "Sample Scan": true,
}

func CountReads(t testing.TB, plan json.RawMessage, into PlanReads) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	for at := range nodes {
		countPlanRead(nodes, at, into)
	}
}

func countPlanRead(nodes []explaintest.Node, at int, into PlanReads) {
	node := nodes[at]
	switch {
	case heapReadingScans[node.Type]:
		reads := into.Of(node.Relation)
		reads.scans += node.Loops
		reads.heap += (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
		if node.Index != "" {
			reads.Entries += (node.Rows + node.RowsRemovedByFilter) * node.Loops
			reads.Indexes[node.Index] = true
		}
		reads.SeqScan = reads.SeqScan || node.Type == "Seq Scan"
	case node.Type == "Index Only Scan":
		reads := into.Of(node.Relation)
		reads.scans += node.Loops
		reads.heap += node.HeapFetches
		reads.Entries += (node.Rows + node.RowsRemovedByFilter) * node.Loops
		reads.Indexes[node.Index] = true
	case node.Type == "Bitmap Index Scan":
		relation := ""
		for at := node.Parent; at >= 0 && relation == ""; at = nodes[at].Parent {
			if nodes[at].Type == "Bitmap Heap Scan" {
				relation = nodes[at].Relation
			}
		}
		reads := into.Of(relation)
		reads.scans += node.Loops
		reads.Entries += node.Rows * node.Loops
		reads.Indexes[node.Index] = true
	}
}

type statementReads struct {
	Sql                       string
	Skipped                   string
	Custom, Generic           PlanReads
	Answered                  float64
	customNodes, genericNodes []explaintest.Node
}

type RequestReads struct {
	Custom, Generic PlanReads
	Statements      []statementReads
}

func (r RequestReads) Plans() []struct {
	Name  string
	Reads PlanReads
} {
	return []struct {
		Name  string
		Reads PlanReads
	}{{"custom plan", r.Custom}, {"generic plan", r.Generic}}
}

// String is both kinds of plan's reads.
func (r RequestReads) String() string {
	return fmt.Sprintf("custom plan: %s; generic plan: %s", r.Custom, r.Generic)
}

func (r RequestReads) Log(t testing.TB, what string) {
	t.Helper()
	t.Logf("rows read by %s: custom plan: %s", what, r.Custom)
	t.Logf("rows read by %s: generic plan: %s", what, r.Generic)
	for _, statement := range r.Statements {
		if statement.Skipped != "" {
			t.Logf("rows read by %s: not counted, %s: %s", what, statement.Skipped, OneLine(statement.Sql))
		}
	}
}

func StatementVerb(sql string) string {
	text := sql
	for {
		text = strings.TrimSpace(text)
		switch {
		case strings.HasPrefix(text, "--"):
			end := strings.IndexByte(text, '\n')
			if end < 0 {
				return ""
			}
			text = text[end+1:]
		case strings.HasPrefix(text, "/*"):
			end := strings.Index(text, "*/")
			if end < 0 {
				return ""
			}
			text = text[end+2:]
		default:
			return strings.ToLower(leadingWord.FindString(text))
		}
	}
}

var leadingWord = regexp.MustCompile(`^[A-Za-z]+`)

var ReadVerbs = map[string]bool{"select": true, "with": true, "values": true, "table": true}

const SqlstateReadOnly = "25006"

var quotedOrEnd = regexp.MustCompile(`(?s)'[^']*'|"[^"]*"|--[^\n]*|/\*.*?\*/|;`)

func commandTexts(sql string) []string {
	var texts []string
	text, start := sql+"\n;", 0
	for _, at := range quotedOrEnd.FindAllStringIndex(text, -1) {
		if text[at[0]] != ';' {
			continue
		}
		if command := strings.TrimSpace(text[start:at[0]]); command != "" {
			texts = append(texts, command)
		}
		start = at[1]
	}
	return texts
}

// EachCommand is statements, with a text of several commands as one statement for each command. PostgreSQL runs such a
// text only without parameters, and prepares none.
func EachCommand(statements []storetest.SentStatement) []storetest.SentStatement {
	var each []storetest.SentStatement
	for _, statement := range statements {
		texts := commandTexts(statement.SQL)
		if len(texts) < 2 || statement.ArgumentBytes() > 0 {
			each = append(each, statement)
			continue
		}
		for _, text := range texts {
			command := statement
			command.SQL = text
			each = append(each, command)
		}
	}
	return each
}

func MeasureRequest(t testing.TB, database *store.Store, statements []storetest.SentStatement) RequestReads {
	t.Helper()
	ctx := context.Background()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the measure's connection: %v", err)
	}
	defer connection.Release()
	measured := RequestReads{Custom: PlanReads{}, Generic: PlanReads{}}
	for number, statement := range EachCommand(statements) {
		read := statementReads{Sql: statement.SQL, Custom: PlanReads{}, Generic: PlanReads{}}
		switch verb := StatementVerb(statement.SQL); {
		case statement.SQL == storetest.PoolPing:
			continue
		case statement.Failed:
			read.Skipped = "the server refused it (SQLSTATE " + statement.Code + ")"
		case !ReadVerbs[verb]:
			read.Skipped = "no read (" + verb + ")"
		default:
			measureStatement(t, ctx, connection, number, statement, &read)
		}
		if read.Skipped == "" {
			for relation, reads := range read.Custom {
				addReads(measured.Custom.Of(relation), reads)
			}
			for relation, reads := range read.Generic {
				addReads(measured.Generic.Of(relation), reads)
			}
		}
		measured.Statements = append(measured.Statements, read)
	}
	return measured
}

func addReads(into, reads *relationReads) {
	into.heap += reads.heap
	into.Entries += reads.Entries
	into.scans += reads.scans
	into.SeqScan = into.SeqScan || reads.SeqScan
	for index := range reads.Indexes {
		into.Indexes[index] = true
	}
}

func measureStatement(t testing.TB, ctx context.Context, connection *pgxpool.Conn, number int, statement storetest.SentStatement, read *statementReads) {
	t.Helper()
	if statement.SQL == store.RestoreStatementTimeout {
		read.Skipped = "it restores a setting that only the request's own transaction saved"
		return
	}
	conn := connection.Conn().PgConn()
	described, err := conn.Prepare(ctx, "", statement.SQL, nil)
	if err != nil {
		t.Fatalf("prepare a statement the request sent, to measure it: %v\n%s", err, statement.SQL)
	}
	oids := described.ParamOIDs
	values := make([][]byte, len(oids))
	formats := make([]int16, len(oids))
	literals := make([]string, len(oids))
	for index, oid := range oids {
		text, bound := statement.Text(index)
		if !bound {
			literals[index] = "null"
			continue
		}
		values[index] = []byte(text)
		formats[index], literals[index] = BoundLiteral(t, ctx, conn, oid, values[index], statement.SQL, index)
	}
	var typeNames []string
	if err := connection.QueryRow(ctx,
		`select coalesce(array_agg(format_type(type, null) order by position), '{}') from unnest($1::oid[]) with ordinality as p(type, position)`,
		oids).Scan(&typeNames); err != nil {
		t.Fatalf("name the types of a measured statement's parameters: %v", err)
	}

	if _, err := connection.Exec(ctx, "begin transaction read only"); err != nil {
		t.Fatalf("begin the measure's read-only transaction: %v", err)
	}
	result := conn.ExecParams(ctx, "explain (analyze, buffers, verbose, format json) "+statement.SQL, values, oids, formats, []int16{0}).Read()
	if _, err := connection.Exec(ctx, "rollback"); err != nil {
		t.Fatalf("roll the measure's transaction back: %v", err)
	}
	var refused *pgconn.PgError
	switch {
	case errors.As(result.Err, &refused) && refused.Code == SqlstateReadOnly:
		read.Skipped = "a write the read-only transaction refused"
		return
	case result.Err != nil:
		t.Fatalf("explain a statement the request sent: %v\n%s", result.Err, statement.SQL)
	case len(result.Rows) != 1:
		t.Fatalf("explain a statement the request sent answered %d rows, want 1\n%s", len(result.Rows), statement.SQL)
	}
	custom := explaintest.OnePlan(t, result.Rows[0][0])
	read.customNodes = explaintest.Nodes(t, custom)
	CountReads(t, custom, read.Custom)
	if nodes := explaintest.Nodes(t, custom); len(nodes) > 0 {
		read.Answered = nodes[0].Rows * nodes[0].Loops
	}
	if len(oids) == 0 {
		CountReads(t, custom, read.Generic)
		read.genericNodes = read.customNodes
		return
	}
	tx, err := connection.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the generic plan's read-only transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	generic := explaintest.AnalyzedGenericPlan(t, ctx, tx, "list_pages_measured_"+strconv.Itoa(number), statement.SQL, typeNames, literals)
	read.genericNodes = explaintest.Nodes(t, generic)
	CountReads(t, generic, read.Generic)
}

func BoundLiteral(t testing.TB, ctx context.Context, conn *pgconn.PgConn, oid uint32, value []byte, sql string, index int) (int16, string) {
	t.Helper()
	var failures []string
	for _, format := range []int16{0, 1} {
		result := conn.ExecParams(ctx, "select quote_nullable($1)", [][]byte{value}, []uint32{oid}, []int16{format}, []int16{0}).Read()
		if result.Err == nil && len(result.Rows) == 1 {
			return format, string(result.Rows[0][0])
		}
		failures = append(failures, fmt.Sprint(result.Err))
	}
	t.Fatalf("parameter $%d of a measured statement reads in neither format (%s)\n%s", index+1, strings.Join(failures, "; "), sql)
	return 0, ""
}

type RecordedRig struct {
	Handler  http.Handler
	Database *store.Store
	Sent     *storetest.SentStatements
}

func (r RecordedRig) Serve(t testing.TB, request *http.Request) (*httptest.ResponseRecorder, []storetest.SentStatement) {
	t.Helper()
	before := len(r.Sent.Statements())
	response := httptest.NewRecorder()
	r.Handler.ServeHTTP(response, request)
	if blind := r.Sent.Blind(); len(blind) > 0 {
		t.Fatalf("the statement recorder could not read what the server sent: %s", strings.Join(blind, "; "))
	}
	return response, r.Sent.Statements()[before:]
}

func (r RecordedRig) Read(t testing.TB, target, login string) (*httptest.ResponseRecorder, RequestReads) {
	t.Helper()
	response, statements := r.Serve(t, NewDispatchRequest(t, http.MethodGet, target, nil, login))
	return response, MeasureRequest(t, r.Database, statements)
}
