package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The count of a large issue remains bounded after pgx's fifth execution, when a connection
// can otherwise replace its custom plan with the generic plan. auto_explain records the plan
// that actually ran, rather than a second execution made solely for the test.
func TestIssueReadCountKeepsItsCustomPlan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	plans := &explainedStatements{}
	single, backend := explainingConnection(t, database, plans)
	handler, _, _ := newTestServer(t, testServerOptions{store: single, identity: headerIdentity(database), settle: time.Hour})
	fixture := buildFullIssueRead(t, handler)
	ctx := context.Background()
	var originalWorkMem string
	if err := single.Pool.QueryRow(ctx, `show work_mem`).Scan(&originalWorkMem); err != nil {
		t.Fatal(err)
	}
	var comment string
	if err := database.Pool.QueryRow(ctx, `insert into comments (issue_key,author,body)
		values ($1,'{"kind":"user","id":"alice"}','Cost fixture') returning id::text`, fixture.key).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
		 select $1::uuid,'b'||n,$1::text||'#b'||n,n,'paragraph','sha','excerpt',1,now() from generate_series(1,3000) n where $2 <> ''`,
		`insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
		 select $1::uuid,'b'||n,$1::text||'#b'||n,'issue',$2,'mentions' from generate_series(1,3000) n`,
		`insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
		 select $1::uuid,'noise'||n,$1::text||'#noise'||n,'issue','NOISE-'||n,'mentions' from generate_series(1,10000) n where $2 <> ''`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, comment, fixture.key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `analyze comment_blocks,comment_block_refs,graph_nodes`); err != nil {
		t.Fatal(err)
	}
	plans.take(t)
	controlReq := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+fixture.key, nil)
	controlReq.Header.Set("Authorization", "Bearer agent-token")
	controlReq = controlReq.WithContext(refs.WithCountStatement(controlReq.Context(), beforeIssueCountChanges(t)))
	control := httptest.NewRecorder()
	handler.ServeHTTP(control, controlReq)
	if control.Code != http.StatusOK {
		t.Fatalf("pre-change control: status %d: %s", control.Code, control.Body.String())
	}
	foundControl := false
	for _, plan := range plans.take(t) {
		if strings.HasPrefix(plan.text, "select to_id, count(*)::int from (") && strings.Contains(plan.text, "r.to_kind = 'issue'") {
			if foundControl || plan.backend != backend {
				t.Fatal("the pre-change control counted the issue more than once or on another connection")
			}
			foundControl = true
			t.Logf("pre-change control: issue backlink count touched %.0f shared buffers", plan.buffers)
			if plan.buffers <= 1500 {
				t.Errorf("pre-change control touched %.0f shared buffers, within the 1500 bound", plan.buffers)
			}
		}
	}
	if !foundControl {
		t.Fatal("the pre-change control reported no issue backlink plan")
	}
	first := bytes.Clone(control.Body.Bytes())
	for i := range 7 {
		plans.take(t)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+fixture.key, nil)
		req.Header.Set("Authorization", "Bearer agent-token")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("read %d: status %d: %s", i+1, response.Code, response.Body.String())
		}
		if !bytes.Equal(first, response.Body.Bytes()) {
			t.Fatalf("read %d changed the pre-change answer", i+1)
		}
		found := false
		for _, plan := range plans.take(t) {
			if strings.HasPrefix(plan.text, "select to_id, count(*)::int from (") && strings.Contains(plan.text, "r.to_kind = 'issue'") {
				if found || plan.backend != backend {
					t.Fatalf("read %d counted the issue more than once or on another connection", i+1)
				}
				found = true
				t.Logf("read %d: issue backlink count touched %.0f shared buffers", i+1, plan.buffers)
				if plan.buffers > 1500 {
					t.Errorf("read %d: issue count touched %.0f shared buffers, want at most 1500", i+1, plan.buffers)
				}
			}
		}
		if !found {
			t.Fatalf("read %d reported no issue backlink plan", i+1)
		}
	}
	var generic, custom int64
	err := single.Pool.QueryRow(ctx, `select generic_plans, custom_plans from pg_prepared_statements
		where statement like 'select to_id, count(*)::int from (%' and position('with links as materialized' in statement) > 0`).Scan(&generic, &custom)
	if err != nil {
		t.Fatalf("read the issue count's prepared plans: %v", err)
	}
	if generic != 0 || custom < 7 {
		t.Errorf("the issue count ran %d generic and %d custom plans, want 0 generic and at least 7 custom", generic, custom)
	}
	var mode string
	if err := single.Pool.QueryRow(ctx, `show plan_cache_mode`).Scan(&mode); err != nil || mode != "auto" {
		t.Errorf("connection plan mode = %q, error %v; want auto", mode, err)
	}
	var workMem string
	if err := single.Pool.QueryRow(ctx, `show work_mem`).Scan(&workMem); err != nil || workMem != originalWorkMem {
		t.Errorf("connection work_mem = %q, error %v; want original %q", workMem, err, originalWorkMem)
	}
}
