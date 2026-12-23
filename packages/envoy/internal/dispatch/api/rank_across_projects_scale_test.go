package api

// Subtests (f) and (p) of TestRankAcrossProjects: the plan of a page of the one board order at
// 221,230 issues, and the one order's key term in byte order on a database whose key comparison
// weighs punctuation last.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// scalePlanIssues and scalePlanProjects are (f)'s fixture: ten times today's issues, in 24
// projects.
const (
	scalePlanIssues   = 221230
	scalePlanProjects = 24
	scalePlanPage     = 250
)

// (f) On 221,230 issues in 24 projects, the plan of a page of 250 in the order rank, read at the
// present, sorts no more than 250 rows: with no project it reads issues_rank_order, and with one
// project issues_project_rank_order, in that order. Both the plan made for the request's values
// and the generic plan a prepared statement settles on are read.
func testCrossRankScalePlan(t *testing.T) {
	trace := newCrossRankTrace(nil)
	r := newCrossRankRig(t, trace)
	ctx := context.Background()
	projects := make([]string, scalePlanProjects)
	for i := range projects {
		projects[i] = "SC" + string(rune('A'+i))
		createTestProject(t, r.h, projects[i])
	}
	// The issues are written with the triggers off, as a restore writes them: the plan of the
	// page reads issues alone, and the derived tables the triggers fill do not change it.
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`insert into issues (key, project_key, number, title, created_by, rank, created_at, route)
		select p.key || '-' || ((g - 1) / $2 + 1), p.key, (g - 1) / $2 + 1, 'Scale issue ' || g,
		       '{"kind":"user","id":"alice"}', lpad(((g * 7919) % 1000003)::text, 7, '0'),
		       timestamptz '2026-01-01' + g * interval '1 second',
		       case when g % 10 = 0 then 'role:infra' end
		from generate_series(1, $1::int) g
		join unnest($3::text[]) with ordinality as p(key, n) on p.n = (g - 1) % $2 + 1`,
	} {
		args := []any{}
		if strings.Contains(statement, "$1") {
			args = []any{scalePlanIssues, scalePlanProjects, projects}
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed the scale fixture: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Pool.Exec(ctx, `analyze issues`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		target, index string
	}{
		{"/api/v1/issues?order=rank&limit=250", "issues_rank_order"},
		{"/api/v1/issues?order=rank&project=" + projects[3] + "&limit=250", "issues_project_rank_order"},
		{"/api/v2/issues?sort=rank&limit=250", "issues_rank_order"},
		{"/api/v2/issues?sort=rank&project=" + projects[3] + "&limit=250", "issues_project_rank_order"},
		// A tenth of the issues are routed, and the test server has no listener, so each of them
		// reads unknown: a route_status page is cut in SQL and reads the index to its limit.
		{"/api/v1/issues?order=rank&route_status=unknown&limit=250", "issues_rank_order"},
		{"/api/v2/issues?sort=rank&route_status=unknown&limit=250", "issues_rank_order"},
	} {
		t.Run(strings.TrimPrefix(row.target, "/api/"), func(t *testing.T) {
			requestCtx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			response := requireCrossRank(t, row.target, r.send(requestCtx, row.target, http.MethodGet, row.target, nil), http.StatusOK)
			if rows, _ := crossRankListed(t, response); len(rows) != scalePlanPage {
				t.Fatalf("%s listed %d rows, want a page of %d", row.target, len(rows), scalePlanPage)
			}
			var page *crossRankStatement
			for _, statement := range trace.of(row.target) {
				if strings.Contains(statement.SQL, "page as materialized") {
					page = &statement
				}
			}
			if page == nil {
				t.Fatalf("%s sent no page statement", row.target)
			}
			custom := explaintest.AnalyzedPlanUnder(t, ctx, r.db.Pool, page.SQL, nil, page.Args...)
			requireRankPagePlan(t, "the plan for the request's values", custom, row.index, true)
			requireRankPagePlan(t, "the generic plan", genericPlanOf(t, ctx, r, page.SQL), row.index, false)
		})
	}
}

// requireRankPagePlan holds plan to reading the page in index's order: the page's CTE ("CTE
// page") reads issues through index, with no sort between that scan and the top of the CTE, in the
// generic plan as in the plan for the request's values; and, where the plan was run (analyzed),
// no sort anywhere in the plan takes more rows into it than a page holds (the rows its input nodes
// produced, which a top-N sort under a limit reports as more than the rows it emits). A sort of
// the outer query, above the CTE, sorts the page's rows, not the issues.
func requireRankPagePlan(t *testing.T, subject string, plan json.RawMessage, index string, analyzed bool) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	sorts := func(node explaintest.Node) bool { return node.Type == "Sort" || node.Type == "Incremental Sort" }
	var scans []string
	ordered := false
	for at, node := range nodes {
		if node.Relation != "issues" || node.Index == "" {
			continue
		}
		// The subplan a node runs in is named by the node that begins it (SubplanName); a CTE's
		// nodes carry no Subplan of their own.
		sorted, within := false, node.SubplanName
		for cur := nodes[at].Parent; cur >= 0 && within == ""; cur = nodes[cur].Parent {
			if sorts(nodes[cur]) {
				sorted = true
			}
			within = nodes[cur].SubplanName
		}
		scans = append(scans, node.Index+" in "+within)
		ordered = ordered || (node.Index == index && within == "CTE page" && !sorted)
	}
	if !ordered {
		t.Errorf("%s reads the page's CTE through no unsorted scan of %s (its index scans of issues: %v):\n%s",
			subject, index, scans, explaintest.Outline(t, plan))
	}
	if !analyzed {
		return
	}
	for at, node := range nodes {
		if !sorts(node) {
			continue
		}
		input := 0.0
		for _, child := range nodes {
			// An init plan or subplan hangs under the node that uses it and begins with a name of
			// its own; only the unnamed child is the sort's input.
			if child.Parent == at && child.SubplanName == "" {
				input += child.Rows * max(child.Loops, 1)
			}
		}
		if input > scalePlanPage {
			t.Errorf("%s takes %.0f rows into %s, more than a page of %d:\n%s", subject, input, node, scalePlanPage, explaintest.Outline(t, plan))
		}
	}
}

// genericPlanOf is the generic plan of statement, its parameters unbound
// (EXPLAIN (GENERIC_PLAN)), which is the plan a prepared statement settles on once it stops
// planning for each request's values. It is sent as a simple query, so no value is bound.
func genericPlanOf(t *testing.T, ctx context.Context, r *crossRankRig, statement string) json.RawMessage {
	t.Helper()
	connection, err := r.db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	results, err := connection.Conn().PgConn().Exec(ctx, "explain (generic_plan, format json) "+statement).ReadAll()
	if err != nil {
		t.Fatalf("explain the generic plan: %v", err)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("explain the generic plan answered %d results", len(results))
	}
	return explaintest.OnePlan(t, results[0].Rows[0][0])
}

// (p) On a database whose comparison of issue keys weighs punctuation last, as production's libc
// en_US.UTF8 collation does, issues tied on rank and creation time list in byte order of their
// keys (AB-11, AB-12, AB-2, AB1-1) with the order rank, on both routes, with no project and with
// one; a move between AB-2 and AB1-1 lands between them; a read with no order lists them in the
// database's own order, and sort=-status is exactly the reverse of sort=status; and both indexes
// of the one order hold their key term in the C collation. The fixture uses the production
// collation; a database that orders these keys by byte order cannot distinguish the two orders.
func testCrossRankKeyCollation(t *testing.T) {
	ctx := context.Background()
	database := deploymentCollationStore(t)
	var lettersFirst bool
	if err := database.Pool.QueryRow(ctx, `select 'AB1-1'::text < 'AB-2'::text`).Scan(&lettersFirst); err != nil {
		t.Fatal(err)
	}
	if !lettersFirst {
		t.Fatal("the database's collation does not put AB1-1 before AB-2, so it is not the order this subtest turns on")
	}
	handler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour, store: database})
	r := &crossRankRig{t: t, h: handler, db: database, projects: map[string]bool{}}
	var keys []string
	for n := 1; n <= 12; n++ {
		rank, ordinal := "zz", 50+n
		if n == 2 || n == 11 || n == 12 {
			rank, ordinal = "M", 1
		}
		keys = append(keys, r.issue("AB", rank, ordinal))
	}
	other := r.issue("AB1", "M", 1)
	tied := []string{"AB-11", "AB-12", "AB-2", "AB1-1"}
	if !slices.Contains(keys, "AB-11") || other != "AB1-1" {
		t.Fatalf("fixture keys %v and %s, want AB-1 to AB-12 and AB1-1", keys, other)
	}
	moved := r.issue("MV", "zzz", 90)
	ofTied := func(rows []string, want []string) []string {
		var out []string
		for _, key := range rows {
			if slices.Contains(want, key) {
				out = append(out, key)
			}
		}
		return out
	}
	for _, row := range []struct {
		target string
		want   []string
	}{
		{"/api/v1/issues?order=rank", tied},
		{"/api/v1/issues?order=rank&project=AB", tied[:3]},
		{"/api/v2/issues?sort=rank", tied},
		{"/api/v2/issues?sort=rank&project=AB", tied[:3]},
	} {
		if got := ofTied(crossRankRowKeys(crossRankPages(t, r.h, row.target)), row.want); !slices.Equal(got, row.want) {
			t.Errorf("%s lists the tied keys %v, want byte order %v", row.target, got, row.want)
		}
	}
	// With no order, issues tied on status, rank and creation time keep main's order: the key in
	// the database's own collation.
	rows, err := r.db.Pool.Query(ctx, `select key from issues where key = any($1) order by key`, tied)
	if err != nil {
		t.Fatal(err)
	}
	var databaseOrder []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		databaseOrder = append(databaseOrder, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	tiedWithoutMoved := []string{"AB-11", "AB-12", "AB-2", "AB1-1"}
	if got := ofTied(crossRankRowKeys(crossRankPages(t, r.h, "/api/v1/issues")), tiedWithoutMoved); !slices.Equal(got, databaseOrder) {
		t.Errorf("the default order lists the tied keys %v, want the database's own order %v", got, databaseOrder)
	}
	status := crossRankRowKeys(crossRankPages(t, r.h, "/api/v2/issues?sort=status"))
	reverse := crossRankRowKeys(crossRankPages(t, r.h, "/api/v2/issues?sort=-status"))
	slices.Reverse(reverse)
	if !slices.Equal(status, reverse) {
		t.Errorf("sort=-status is not the reverse of sort=status:\n%v\n%v", reverse, status)
	}
	r.move(moved, "AB-2", "AB1-1")
	withMoved := []string{"AB-11", "AB-12", "AB-2", moved, "AB1-1"}
	if got := ofTied(crossRankRowKeys(crossRankPages(t, r.h, "/api/v1/issues?order=rank")), withMoved); !slices.Equal(got, withMoved) {
		t.Errorf("after the move the order rank lists %v, want %v", got, withMoved)
	}
	for _, index := range []string{"issues_rank_order", "issues_project_rank_order"} {
		var definition string
		if err := r.db.Pool.QueryRow(ctx, `select indexdef from pg_indexes where indexname = $1`, index).Scan(&definition); err != nil {
			t.Fatalf("read %s: %v", index, err)
		}
		if !strings.Contains(definition, `key COLLATE "C"`) {
			t.Errorf("%s holds its key term in another collation: %s", index, definition)
		}
	}
}

// deploymentCollationStore clones the migrated fixture when it already has production's encoding
// and libc collation. Other local test servers need a database made from template0 and migrated
// separately, because their default collation cannot exercise this case.
func deploymentCollationStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	adminURL := os.Getenv(storetest.DatabaseURLEnv)
	if override := os.Getenv(os.Getenv(storetest.DatabaseURLFromEnv)); override != "" {
		adminURL = override
	}
	if adminURL == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL must name the test server")
	}
	adminURL = testdb.WithConnectDeadline(t, adminURL)
	server, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal("the admin URL of the Postgres server does not parse")
	}
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect to the test server on %s: %v", server.Host, err)
	}
	defer admin.Close(ctx)
	// storetest's migrated template is a copy of template1. Check its locale before
	// choosing which database to create, so the fallback does not also pay for a clone.
	var deploymentLocale bool
	if err := admin.QueryRow(ctx, `
		select pg_encoding_to_char(encoding) = 'UTF8' and datlocprovider = 'c'
		   and datcollate in ('en_US.UTF8', 'en_US.utf8', 'en_US.UTF-8')
		   and datctype in ('en_US.UTF8', 'en_US.utf8', 'en_US.UTF-8')
		from pg_database where datname = 'template1'`).Scan(&deploymentLocale); err != nil {
		t.Fatalf("read the template database's locale: %v", err)
	}
	if deploymentLocale {
		return storetest.Open(t)
	}
	name, err := testdb.NewDatabaseName("dispatch_en_us")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+
		" template template0 strategy file_copy encoding 'UTF8' lc_collate 'en_US.UTF8' lc_ctype 'en_US.UTF8'"); err != nil {
		t.Fatalf("make a database of production's collation en_US.UTF8 on %s: %v", server.Host, err)
	}
	testcleanup.Add(t, func() {
		dropCtx, cancel := testdb.DropContext(t)
		defer cancel()
		drop, err := pgx.Connect(dropCtx, adminURL)
		if err != nil {
			t.Errorf("connect to drop %s: %v", name, err)
			return
		}
		defer drop.Close(dropCtx)
		if err := testdb.Drop(dropCtx, drop, name); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		t.Fatalf("turn JIT off in %s: %v", name, err)
	}
	database, err := store.Open(ctx, testdb.DatabaseURL(*server, name))
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	testcleanup.Add(t, func() {
		testwait.Returns(t, "every connection of the en_US database's pool to come back, so the pool closes", database.Pool.Close)
	})
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate %s: %v", name, err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes of %s: %v", name, err)
	}
	return database
}
