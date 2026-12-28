package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var askCountFill func(t *testing.T, database *store.Store)

type askCountCapture struct {
	mu     sync.Mutex
	armed  bool
	follow bool
	bound  int
	sql    string
	args   []any
}

func (c *askCountCapture) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (c *askCountCapture) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *askCountCapture) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (c *askCountCapture) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.armed || c.sql != "" {
		return
	}
	switch {
	case c.follow && data.SQL == store.SaveStatementTimeout:
		c.bound = 1
	case c.follow && c.bound > 0:
		c.bound--
	case c.follow:
		c.sql, c.args = data.SQL, data.Args
	default:
		c.follow = data.SQL == localSettingSQL && len(data.Args) > 0 && data.Args[0] == "plan_cache_mode"
	}
}

func (c *askCountCapture) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func relationRows(node map[string]any, into map[string]float64) {
	if relation, ok := node["Relation Name"].(string); ok {
		number := func(key string) float64 { value, _ := node[key].(float64); return value }
		schema, _ := node["Schema"].(string)
		into[schema+"."+relation] += (number("Actual Rows") + number("Rows Removed by Filter") + number("Rows Removed by Index Recheck")) * number("Actual Loops")
	}
	children, _ := node["Plans"].([]any)
	for _, child := range children {
		relationRows(child.(map[string]any), into)
	}
}

func functionScanRows(node map[string]any, name string) float64 {
	var total float64
	if got, _ := node["Function Name"].(string); got == name {
		rows, _ := node["Actual Rows"].(float64)
		loops, _ := node["Actual Loops"].(float64)
		total += rows * loops
	}
	children, _ := node["Plans"].([]any)
	for _, child := range children {
		total += functionScanRows(child.(map[string]any), name)
	}
	return total
}

func TestTheAskReadAnswersAnExactStoredCountWithoutReadingTheCountedTables(t *testing.T) {
	t.Parallel()
	capture := &askCountCapture{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: capture})
	createReferenceAPIProject(t, handler, "STORED")
	key := createSpecIssue(t, handler, "STORED", "A stored count.").Key
	opened := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": "Which release ships first?",
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	ask := decodeBody[writtenRecord](t, opened).ID
	for _, body := range []string{"The first cites dispatch://" + key + "/ask/" + ask + ".", "So does dispatch://" + key + "/ask/" + ask + "."} {
		if posted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": body}, "alice"); posted.Code != http.StatusCreated {
			t.Fatalf("post a citing comment: status=%d body=%s", posted.Code, posted.Body.String())
		}
	}
	if askCountFill != nil {
		askCountFill(t, database)
	}

	capture.mu.Lock()
	capture.armed = true
	capture.mu.Unlock()
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask, nil, "alice")
	capture.mu.Lock()
	capture.armed = false
	sql, args := capture.sql, capture.args
	capture.mu.Unlock()
	if read.Code != http.StatusOK {
		t.Fatalf("read the ask: status=%d body=%s", read.Code, read.Body.String())
	}
	var answered struct {
		Ask struct {
			ReferencedByCount *int `json:"referenced_by_count"`
		} `json:"ask"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &answered); err != nil {
		t.Fatalf("decode the ask read: %v", err)
	}
	if answered.Ask.ReferencedByCount == nil || *answered.Ask.ReferencedByCount != 2 {
		t.Fatalf("the ask read answers referenced_by_count %v, want 2: %s", answered.Ask.ReferencedByCount, read.Body.String())
	}
	if sql == "" {
		t.Fatal("the ask read sent no statement after its plan setting")
	}

	for _, reader := range []struct {
		name  string
		ctx   context.Context
		pool  *store.Pool
		rules bool
	}{
		{name: "the server", ctx: t.Context(), pool: database.Pool},
		{name: "a request as released", ctx: asRequest(served), pool: served.deps.Store.Pool},
		{name: "a request with row security on", ctx: asRequest(served), pool: served.deps.Store.Pool, rules: true},
	} {
		t.Run(reader.name, func(t *testing.T) {
			if reader.rules {
				storetest.TurnRowSecurityOn(t, database)
				var held bool
				if err := reader.pool.QueryRow(reader.ctx, `select public.dispatch_request_role()`).Scan(&held); err != nil || !held {
					t.Fatalf("the request runs under the policies: %t (%v), want true", held, err)
				}
			}
			var raw []byte
			if err := reader.pool.QueryRow(reader.ctx, "explain (analyze, verbose, format json) "+sql, args...).Scan(&raw); err != nil {
				t.Fatalf("explain the count statement: %v", err)
			}
			var plan []struct {
				Plan map[string]any `json:"Plan"`
			}
			if err := json.Unmarshal(raw, &plan); err != nil {
				t.Fatal(err)
			}
			rows := map[string]float64{}
			relationRows(plan[0].Plan, rows)
			var counted []string
			for relation, read := range rows {
				if read > 0 && !strings.HasPrefix(relation, "pg_catalog.") && !strings.HasPrefix(relation, "public.backlink_") {
					counted = append(counted, fmt.Sprintf("%s %.0f", relation, read))
				}
			}
			sort.Strings(counted)
			if len(counted) != 1 || counted[0] != "public.graph_nodes 1" {
				t.Fatalf("the ask read's count statement reads %v, want only [public.graph_nodes 1] for ask target visibility", counted)
			}
			if hits := functionScanRows(plan[0].Plan, "dispatch_kept_ask_counts_v1"); hits < 1 {
				t.Fatalf("the ask read's count statement got %.0f rows from dispatch_kept_ask_counts_v1; rows: %v", hits, rows)
			}
			t.Logf("the rows the count statement read: %v", rows)
		})
	}

	const callPrefix = "public.dispatch_kept_ask_counts_v1(array[$1::text], '"
	_, rest, ok := strings.Cut(sql, callPrefix)
	if !ok {
		t.Fatalf("the ask read's count statement did not call %s", callPrefix)
	}
	definition, _, ok := strings.Cut(rest, "', $3::jsonb)")
	if !ok {
		t.Fatalf("extracting kept count definition from %q failed", sql)
	}
	var prosrc string
	if err := database.Pool.QueryRow(t.Context(),
		`select prosrc from pg_proc where oid = 'public.dispatch_kept_ask_counts_v1(text[], text, jsonb)'::regprocedure`,
	).Scan(&prosrc); err != nil {
		t.Fatalf("read dispatch_kept_ask_counts_v1 body: %v", err)
	}
	var innerRaw []byte
	if err := database.Pool.QueryRow(t.Context(), "explain (analyze, verbose, format json) "+prosrc, []string{ask}, definition, args[2]).Scan(&innerRaw); err != nil {
		t.Fatalf("explain dispatch_kept_ask_counts_v1 body: %v", err)
	}
	var innerPlan []struct {
		Plan map[string]any `json:"Plan"`
	}
	if err := json.Unmarshal(innerRaw, &innerPlan); err != nil {
		t.Fatal(err)
	}
	innerRows := map[string]float64{}
	relationRows(innerPlan[0].Plan, innerRows)
	var innerCounted []string
	for relation, read := range innerRows {
		if read > 0 && !strings.HasPrefix(relation, "pg_catalog.") && !strings.HasPrefix(relation, "public.backlink_") {
			innerCounted = append(innerCounted, fmt.Sprintf("%s %.0f", relation, read))
		}
	}
	sort.Strings(innerCounted)
	if len(innerCounted) > 0 {
		t.Fatalf("dispatch_kept_ask_counts_v1 read counted tables %v", innerCounted)
	}
	if innerRows["public.backlink_counts"] < 1 {
		t.Fatalf("dispatch_kept_ask_counts_v1 read no stored count; inner rows: %v", innerRows)
	}
	t.Logf("the rows dispatch_kept_ask_counts_v1 read: %v", innerRows)
}
