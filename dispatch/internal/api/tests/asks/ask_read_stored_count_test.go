//go:build testhooks

package asks_test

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

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

var askCountFill func(t *testing.T, database *store.Store)

type askCountCapture struct {
	mu       sync.Mutex
	armed    bool
	follow   bool
	bound    int
	sql      string
	args     []any
	restored bool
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
	if !c.armed {
		return
	}
	setsPlan := data.SQL == store.LocalSettingSQL && len(data.Args) > 1 && data.Args[0] == "plan_cache_mode"
	c.restored = data.SQL == store.RestorePlanCacheMode || c.restored && !setsPlan
	if c.sql != "" {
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
		c.follow = setsPlan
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

func TestTheAskReadAnswersAnExactStoredCountWithoutReadingTheCountedTables(t *testing.T) {
	t.Parallel()
	capture := &askCountCapture{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: capture})
	apitest.CreateReferenceAPIProject(t, handler, "STORED")
	key := apitest.CreateSpecIssue(t, handler, "STORED", "A stored count.").Key
	opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+key+"/asks", map[string]any{
		"question": "Which release ships first?",
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	ask := apitest.DecodeBody[apitest.WrittenRecord](t, opened).ID
	for _, body := range []string{"The first cites dispatch://" + key + "/ask/" + ask + ".", "So does dispatch://" + key + "/ask/" + ask + "."} {
		if posted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": body}, "alice"); posted.Code != http.StatusCreated {
			t.Fatalf("post a citing comment: status=%d body=%s", posted.Code, posted.Body.String())
		}
	}
	if askCountFill != nil {
		askCountFill(t, database)
	}

	capture.mu.Lock()
	capture.armed = true
	capture.mu.Unlock()
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask, nil, "alice")
	capture.mu.Lock()
	capture.armed = false
	sql, args, restored := capture.sql, capture.args, capture.restored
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
	if !restored {
		t.Error("the ask read leaves its plan_cache_mode to the rest of its transaction, want the one before it back")
	}

	var raw []byte
	if err := database.Pool.QueryRow(t.Context(), "explain (analyze, verbose, format json) "+sql, args...).Scan(&raw); err != nil {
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
	if len(counted) > 0 {
		t.Fatalf("the ask read's count statement reads %v: it computed the count instead of answering the exact stored row", counted)
	}
	if rows["public.backlink_counts"] < 1 {
		t.Fatalf("the ask read's count statement read no stored count; the rows it read: %v", rows)
	}
	t.Logf("the rows the count statement read: %v", rows)
}
