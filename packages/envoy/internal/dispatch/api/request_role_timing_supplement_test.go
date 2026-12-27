//go:build requestroletiming

package api

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func requestRoleContentFixture(t *testing.T, database *store.Store, mode, project, output string) map[string]any {
	t.Helper()
	if mode == "public" {
		return nil
	}
	if !store.RowSecuritySurfaceActive("content") {
		t.Fatal("content timing requires the canonical content policies in this build")
	}
	fillLog := requestRoleCreate(t, output, "content-key-fill.jsonl")
	fillStarted := time.Now()
	fillErr := database.FillKeys(t.Context(), slog.New(slog.NewJSONHandler(fillLog, nil)))
	fillFinished := time.Now()
	fillSetup := map[string]any{
		"driver": "store.FillKeys", "started_at": fillStarted.UTC(), "finished_at": fillFinished.UTC(),
		"duration_ns": fillFinished.Sub(fillStarted).Nanoseconds(), "completed": fillErr == nil,
		"log": "content-key-fill.jsonl", "included_in_handler_timings": false,
	}
	if fillErr != nil {
		fillSetup["error"] = fillErr.Error()
	}
	requestRoleJSON(t, output, "content-key-fill-setup.json", fillSetup)
	if fillErr != nil {
		t.Fatalf("complete the canonical content key fill before measurement: %v", fillErr)
	}
	if _, err := database.Pool.Exec(t.Context(), `update key_fill_control set paused = false`); err != nil {
		t.Fatalf("lift the background key fill's pause on the measured corpus: %v", err)
	}
	if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Fatalf("content timing requires the completed canonical FillKeys pass before measurement: done=%t error=%v", done, err)
	}
	if ready, err := database.SearchIndexesReady(t.Context()); err != nil || !ready {
		t.Fatalf("content timing requires all search indexes before measurement: ready=%t error=%v", ready, err)
	}
	readiness := make(map[string]int64)
	for _, name := range slices.Sorted(maps.Keys(store.RowSecurityClasses)) {
		entry := store.RowSecurityClasses[name]
		if entry.Surface != "content" && name != "issues" {
			continue
		}
		if entry.Unkeyed || (entry.Surface == "content" && !entry.Activated) {
			t.Fatalf("content timing requires installed canonical protection for %s", name)
		}
		if entry.View || entry.PartitionOf != "" {
			continue
		}
		metadata, err := store.RowSecurityMetadataFor(store.RowSecurityClasses, name)
		if err != nil || len(metadata.Policies) == 0 {
			t.Fatalf("%s has no canonical row policies: policies=%d error=%v", name, len(metadata.Policies), err)
		}
		requestRoleRequireCanonicalPolicies(t, database, name, metadata.Policies)
		if !entry.Keyed() {
			continue
		}
		if metadata.Complete == "" {
			t.Fatalf("%s has no canonical completeness predicate", name)
		}
		var incomplete int64
		if err := database.Pool.QueryRow(t.Context(), "select count(*) from "+pgx.Identifier{"public", name}.Sanitize()+" t where ("+metadata.Complete+") is distinct from true").Scan(&incomplete); err != nil || incomplete != 0 {
			t.Fatalf("%s has %d incomplete protected rows: %v; finish the canonical keys before measurement", name, incomplete, err)
		}
		readiness[name] = incomplete
	}
	requestRoleJSON(t, output, "content-readiness.json", readiness)
	before := requestRoleProjectState(t, database)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the private fixture setup: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	var selected string
	if err := tx.QueryRow(t.Context(), `select project_key from issues group by project_key order by count(*) desc, project_key limit 1`).Scan(&selected); err != nil || selected != project {
		t.Fatalf("private fixture must be the deterministic largest project: selected=%q bound=%q error=%v", selected, project, err)
	}
	tag, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key = $1 and visibility = 'public'`, project)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make exactly the existing project %s private: affected=%d error=%v", project, tag.RowsAffected(), err)
	}
	tag, err = tx.Exec(t.Context(), `insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', $2, jsonb_build_object('kind', 'user', 'id', (select owner from projects where key = $1)))`, project, requestRolePerson)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give the signed caller an explicit legitimate project grant: affected=%d error=%v", tag.RowsAffected(), err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the private fixture before either role arm: %v", err)
	}
	after := requestRoleProjectState(t, database)
	public, private := 0, 0
	for _, state := range after {
		if state["key"] == project && state["visibility"] == "private" {
			private++
		} else if state["key"] != project && state["visibility"] == "public" {
			public++
		} else {
			t.Fatalf("unexpected fixture project state: %+v", state)
		}
	}
	if private != 1 || public != 9 {
		t.Fatalf("content timing needs exactly one private and nine public projects: private=%d public=%d", private, public)
	}
	var granted bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from project_access where project_key = $1 and principal_kind = 'person' and principal = $2)`, project, requestRolePerson).Scan(&granted); err != nil || !granted {
		t.Fatalf("read the signed caller's stored private-project grant: granted=%t error=%v", granted, err)
	}
	fixture := map[string]any{"project": project, "grant_person": requestRolePerson, "grant_kind": "person", "before": before, "after": after,
		"setup": "one existing project's visibility changes from public to private; one project_access person grant is inserted, attributed to that project's existing owner; no content is removed or replaced",
		"keys":  "canonical KeyFillsDone and every installed content relation's completeness predicate checked before either measured arm"}
	requestRoleJSON(t, output, "private-fixture.json", fixture)
	return fixture
}

func requestRoleRequireCanonicalPolicies(t *testing.T, database *store.Store, name string, policies []store.RowSecurityPolicy) {
	t.Helper()
	relation := pgx.Identifier{"public", name}.Sanitize()
	var enabled, forced bool
	if err := database.Pool.QueryRow(t.Context(), `select relrowsecurity, relforcerowsecurity from pg_class where oid = $1::regclass`,
		relation).Scan(&enabled, &forced); err != nil || !enabled || forced {
		t.Fatalf("%s RLS enabled=%t forced=%t error=%v, want enabled and not forced", name, enabled, forced, err)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		normalized := pgx.Identifier{"pg_temp", name}.Sanitize()
		if _, err := tx.Exec(t.Context(), "create temporary table "+normalized+" (like "+relation+") on commit drop"); err != nil {
			return err
		}
		for _, policy := range policies {
			switch policy.Command {
			case "ALL", "SELECT", "INSERT", "UPDATE", "DELETE":
			default:
				return fmt.Errorf("%s policy %s has invalid canonical command %q", name, policy.Name, policy.Command)
			}
			roles := make([]string, len(policy.Roles))
			for index, role := range policy.Roles {
				if role == "public" {
					roles[index] = "public"
				} else {
					roles[index] = pgx.Identifier{role}.Sanitize()
				}
			}
			mode := "restrictive"
			if policy.Permissive {
				mode = "permissive"
			}
			statement := "create policy " + pgx.Identifier{policy.Name}.Sanitize() + " on " + normalized +
				" as " + mode + " for " + policy.Command + " to " + strings.Join(roles, ", ")
			if policy.Using != "" {
				statement += " using (" + policy.Using + ")"
			}
			if policy.WithCheck != "" {
				statement += " with check (" + policy.WithCheck + ")"
			}
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return fmt.Errorf("normalize canonical %s policy %s: %w", name, policy.Name, err)
			}
		}
		want, err := requestRoleReadPolicies(t.Context(), tx, normalized)
		if err != nil {
			return err
		}
		held, err := requestRoleReadPolicies(t.Context(), tx, relation)
		if err != nil {
			return err
		}
		equal := func(first, second store.RowSecurityPolicy) bool {
			return first.Name == second.Name && first.Command == second.Command && first.Permissive == second.Permissive &&
				slices.Equal(first.Roles, second.Roles) && first.Using == second.Using && first.WithCheck == second.WithCheck
		}
		if !slices.EqualFunc(held, want, equal) {
			return fmt.Errorf("%s installed policies differ from canonical metadata\ninstalled: %+v\ncanonical: %+v", name, held, want)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify canonical policies for %s: %v", name, err)
	}
}

func requestRoleReadPolicies(ctx context.Context, tx pgx.Tx, relation string) ([]store.RowSecurityPolicy, error) {
	rows, err := tx.Query(ctx, `select p.polname::text,
		case p.polcmd when '*' then 'ALL' when 'r' then 'SELECT' when 'a' then 'INSERT' when 'w' then 'UPDATE' when 'd' then 'DELETE' end,
		p.polpermissive,
		array(select case when role = 0 then 'public' else pg_get_userbyid(role)::text end
			from unnest(p.polroles) role order by 1),
		coalesce(pg_get_expr(p.polqual, p.polrelid), ''),
		coalesce(pg_get_expr(p.polwithcheck, p.polrelid), '')
		from pg_policy p where p.polrelid = $1::regclass order by p.polname`, relation)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[store.RowSecurityPolicy])
}

func requestRoleProjectState(t *testing.T, database *store.Store) []map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select key, visibility, owner from projects order by key`)
	if err != nil {
		t.Fatalf("read fixture project state: %v", err)
	}
	states, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (map[string]string, error) {
		var key, visibility, owner string
		err := row.Scan(&key, &visibility, &owner)
		return map[string]string{"key": key, "visibility": visibility, "owner": owner}, err
	})
	if err != nil {
		t.Fatalf("decode fixture project state: %v", err)
	}
	return states
}

type requestRoleEmbedder struct {
	model, query string
	vector       []float32
}

func (e *requestRoleEmbedder) Embed(_ context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind != embed.InputQuery || len(texts) != 1 || texts[0] != e.query {
		return nil, fmt.Errorf("timing embedder accepts only the disclosed single query")
	}
	return [][]float32{e.vector}, nil
}

func (e *requestRoleEmbedder) Identity() string { return e.model }
func (e *requestRoleEmbedder) Limits() embed.Limits {
	return embed.Limits{MaxBatchTexts: 1, MaxBatchBytes: embed.MaxInputRunes}
}

const requestRoleVectorQuery = "requestroletimingvectorprobe"

func requestRoleArms(t *testing.T, mode string, database *store.Store, sessions *peoplestore.PgSessionStore, listener string, clk clock.Clock, logs *os.File, seeded benchtime.Subjects) []*requestRoleArm {
	t.Helper()
	var embedder embed.Embedder
	if mode == "content" {
		var vector []float32
		if err := json.Unmarshal([]byte(seeded.QueryVector), &vector); err != nil || len(vector) != embed.Dimension || seeded.EmbeddingModel == "" {
			t.Fatalf("content timing needs the real seeded query vector and model: dimensions=%d error=%v", len(vector), err)
		}
		embedder = &requestRoleEmbedder{model: seeded.EmbeddingModel, query: requestRoleVectorQuery, vector: vector}
	}
	arms := make([]*requestRoleArm, 0, 2)
	for _, name := range []string{"owner", store.RequestRole} {
		underlying := database
		var capture *requestRoleStatements
		if mode == "content" {
			capture = &requestRoleStatements{}
			underlying = storetest.TracedStore(t, database, capture)
		}
		var requests *store.Store
		if name == "owner" {
			requests = storetest.RequestAsOwner(t, underlying)
		} else {
			requests = storetest.Request(t, underlying)
		}
		arm := newRequestRoleArm(t, name, requests, database, sessions, listener, clk, logs, embedder)
		arm.capture = capture
		arms = append(arms, arm)
	}
	return arms
}

func requestRoleMeasureRow(t *testing.T, row requestRoleRow, responseName string, subjects map[string]string, arms []*requestRoleArm, cookie *http.Cookie, owner string, viewer store.Viewer, output string, raw, summary *csv.Writer) {
	t.Helper()
	durations := [2][]time.Duration{make([]time.Duration, 0, requestRoleSamples), make([]time.Duration, 0, requestRoleSamples)}
	count := ""
	if row.count > 0 {
		count = strconv.FormatInt(row.count, 10)
	}
	for pass := range requestRoleWarmups + requestRoleSamples {
		phase, sample := "warmup", pass
		if pass >= requestRoleWarmups {
			phase, sample = "measured", pass-requestRoleWarmups
		}
		for position := range 2 {
			armIndex := (pass + position) % 2
			arm := arms[armIndex]
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, row.target, nil)
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			before, _ := arm.logs.last()
			started := time.Now()
			arm.server.handler.ServeHTTP(response, request)
			duration := time.Since(started)
			after, logged := arm.logs.last()
			fields := []string{row.pattern, count, arm.name, phase, strconv.Itoa(sample), strconv.Itoa(position),
				strconv.Itoa(response.Code), strconv.FormatInt(duration.Nanoseconds(), 10), strconv.Itoa(response.Body.Len()),
				strconv.FormatInt(logged.dbMS, 10), strconv.FormatInt(logged.dbCalls, 10), strconv.FormatInt(logged.dbWaitMS, 10), strconv.FormatInt(logged.rosterWaitMS, 10)}
			if row.count == 0 {
				fields = append([]string{strings.TrimPrefix(responseName, "supplement-")}, fields...)
			}
			requestRoleRecord(t, raw, fields...)
			if after != before+1 || logged.route != row.pattern || logged.status != response.Code {
				t.Fatalf("%s GET %s: expected one matching access-log record; before=%d after=%d record=%+v", arm.name, row.target, before, after, logged)
			}
			if err := checkRequestRoleAnswer(row, response.Code, response.Body.Bytes(), subjects); err != nil {
				t.Fatalf("%s GET %s %s sample %d: %v", arm.name, row.target, phase, sample, err)
			}
			if pass == requestRoleWarmups {
				requestRoleWriteFile(t, output, responseName+"-"+arm.name+".json", response.Body.Bytes())
			}
			arm.server.awaitWork(t)
			if phase == "measured" {
				durations[armIndex] = append(durations[armIndex], duration)
			}
		}
	}
	for index, arm := range arms {
		if len(durations[index]) != requestRoleSamples {
			t.Fatalf("%s %s has only %d measured requests", arm.name, row.pattern, len(durations[index]))
		}
		median, p99 := requestRolePercentiles(durations[index])
		fields := []string{row.pattern, count, arm.name, strconv.Itoa(len(durations[index])),
			fmt.Sprintf("%.6f", float64(median)/float64(time.Millisecond)), fmt.Sprintf("%.6f", float64(p99)/float64(time.Millisecond))}
		if row.count == 0 {
			fields = append([]string{strings.TrimPrefix(responseName, "supplement-")}, fields...)
		}
		requestRoleRecord(t, summary, fields...)
		t.Logf("%s %s n=%d median=%s p99=%s", arm.name, row.target, len(durations[index]), median, p99)
		want := owner
		if index == 1 {
			want = store.RequestRole
		}
		requestRoleCheckRole(t, arm, viewer, want)
	}
}

func requestRoleMeasureSupplements(t *testing.T, database *store.Store, ranked []requestRoleRow, subjects map[string]string, arms []*requestRoleArm, cookie *http.Cookie, owner string, seeded benchtime.Subjects, output string) int {
	t.Helper()
	cells := []struct {
		name, search string
		row          requestRoleRow
	}{
		{name: "issue-list", row: requestRoleRow{pattern: "/api/v1/issues", target: "/api/v1/issues?" + url.Values{"project": {subjects["project"]}, "limit": {"20"}}.Encode()}},
		{name: "issue-detail", row: requestRoleRow{pattern: "/api/v2/issues/{key}", target: "/api/v2/issues/" + url.PathEscape(subjects["issue"])}},
		{name: "issue-map", row: requestRoleRow{pattern: "/api/v2/issues/{key}/map", target: "/api/v2/issues/" + url.PathEscape(subjects["issue"]) + "/map"}},
		{name: "keyword", search: "keyword", row: requestRoleRow{pattern: "/api/v1/search/results", target: "/api/v1/search/results?" + url.Values{"q": {seeded.RareWord}, "project": {seeded.Project}, "keywords_only": {"true"}}.Encode()}},
		{name: "vector", search: "vector", row: requestRoleRow{pattern: "/api/v1/search/results", target: "/api/v1/search/results?" + url.Values{"q": {requestRoleVectorQuery}, "project": {seeded.Project}, "kind": {"issue"}}.Encode()}},
	}
	raw := csv.NewWriter(requestRoleCreate(t, output, "supplemental-raw.tsv"))
	raw.Comma = '\t'
	defer raw.Flush()
	summary := csv.NewWriter(requestRoleCreate(t, output, "supplemental-summary.tsv"))
	summary.Comma = '\t'
	defer summary.Flush()
	targets := csv.NewWriter(requestRoleCreate(t, output, "supplemental-targets.tsv"))
	targets.Comma = '\t'
	defer targets.Flush()
	requestRoleRecord(t, raw, "cell", "route", "production_count_not_applicable", "arm", "phase", "sample", "order", "status", "duration_ns", "response_bytes", "db_ms", "db_calls", "db_wait_ms", "roster_wait_ms")
	requestRoleRecord(t, summary, "cell", "route", "production_count_not_applicable", "arm", "n", "median_ms", "p99_ms")
	requestRoleRecord(t, targets, "cell", "route", "target", "disposition")
	evidence := csv.NewWriter(requestRoleCreate(t, output, "search-index-evidence.tsv"))
	evidence.Comma = '\t'
	defer evidence.Flush()
	requestRoleRecord(t, evidence, "cell", "arm", "statement", "plan_source", "node", "relation", "index", "method", "actual_loops", "actual_rows", "order_by", "index_cond")
	measured := 0
	for _, cell := range cells {
		if cell.search == "" && slices.ContainsFunc(ranked, func(row requestRoleRow) bool { return row.pattern == cell.row.pattern }) {
			requestRoleRecord(t, targets, cell.name, cell.row.pattern, cell.row.target, "covered by required ranked row")
			continue
		}
		if !sendsItsRow(cell.row.pattern, cell.row.target) {
			t.Fatalf("supplement %s does not reach GET %s", cell.row.target, cell.row.pattern)
		}
		requestRoleRecord(t, targets, cell.name, cell.row.pattern, cell.row.target, "separately measured")
		bound := maps.Clone(subjects)
		bound["search_kind"], bound["vector_issue"] = cell.search, seeded.Issue
		requestRoleMeasureRow(t, cell.row, "supplement-"+cell.name, bound, arms, cookie, owner, arms[0].viewer, output, raw, summary)
		measured++
		if cell.search != "" {
			for _, arm := range arms {
				requestRoleSearchPlans(t, database, cell.name, cell.row, bound, arm, cookie, output, evidence)
			}
		}
	}
	for name, writer := range map[string]*csv.Writer{"raw": raw, "summary": summary, "targets": targets, "index evidence": evidence} {
		writer.Flush()
		if err := writer.Error(); err != nil {
			t.Fatalf("write supplemental %s: %v", name, err)
		}
	}
	return measured
}

type requestRoleStatements struct {
	mu      sync.Mutex
	enabled bool
	sent    []explaintest.Statement
}

func (r *requestRoleStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.record(data.SQL, data.Args)
	return ctx
}

func (*requestRoleStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *requestRoleStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, statement := range data.Batch.QueuedQueries {
		r.record(statement.SQL, statement.Arguments)
	}
	return ctx
}

func (*requestRoleStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*requestRoleStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func (r *requestRoleStatements) record(sql string, args []any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.enabled && (strings.Contains(sql, "public.dispatch_search_items(") || strings.Contains(sql, "<=>")) {
		r.sent = append(r.sent, explaintest.Statement{SQL: sql, Args: slices.Clone(args)})
	}
}

func requestRoleSearchPlans(t *testing.T, database *store.Store, cell string, row requestRoleRow, subjects map[string]string, arm *requestRoleArm, cookie *http.Cookie, output string, evidence *csv.Writer) {
	t.Helper()
	arm.capture.mu.Lock()
	arm.capture.enabled, arm.capture.sent = true, nil
	arm.capture.mu.Unlock()
	var observed []map[string]any
	var observedMu sync.Mutex
	var tableOwner string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_userbyid(relowner) from pg_class where oid = 'issues'::regclass`).Scan(&tableOwner); err != nil {
		t.Fatalf("read the owner for actual search-role observation: %v", err)
	}
	want := tableOwner
	if arm.name == store.RequestRole {
		want = store.RequestRole
	}
	protectedReads := 0
	ctx := store.WithRequestViewerObserverForTest(t.Context(), func(_ context.Context, state store.RequestViewerStateForTest) {
		observedMu.Lock()
		defer observedMu.Unlock()
		observed = append(observed, map[string]any{"role": state.Role, "viewer": state.Viewer, "sql_sha256": requestRoleDigest([]byte(state.SQL))})
		if state.Role == want && state.Viewer.Person == arm.viewer.Person && state.Viewer.Open == arm.viewer.Open &&
			slices.Equal(state.Viewer.Sees, arm.viewer.Sees) && state.Viewer.EveryProject == arm.viewer.EveryProject &&
			state.Viewer.Session == arm.viewer.Session && state.Viewer.HeldTo == arm.viewer.HeldTo {
			protectedReads++
		}
	})
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, row.target, nil)
	request.AddCookie(cookie)
	response := httptest.NewRecorder()
	arm.server.handler.ServeHTTP(response, request)
	arm.server.awaitWork(t)
	arm.capture.mu.Lock()
	arm.capture.enabled = false
	statements := slices.Clone(arm.capture.sent)
	arm.capture.sent = nil
	arm.capture.mu.Unlock()
	if err := checkRequestRoleAnswer(row, response.Code, response.Body.Bytes(), subjects); err != nil {
		t.Fatalf("%s %s plan request: %v", arm.name, cell, err)
	}
	if len(statements) == 0 || protectedReads == 0 {
		t.Fatalf("%s %s captured %d search statements and %d matching actual request viewer states", arm.name, cell, len(statements), protectedReads)
	}
	requestRoleJSON(t, output, "search-"+cell+"-"+arm.name+"-viewers.json", observed)
	foundKeyword, foundVector := false, false
	for index, statement := range statements {
		name := fmt.Sprintf("search-%s-%s-%02d", cell, arm.name, index+1)
		requestRoleJSON(t, output, name+"-statement.json", statement)
		tx, err := arm.requests.Pool.Begin(store.WithViewer(t.Context(), arm.viewer))
		if err != nil {
			t.Fatalf("begin %s plan: %v", name, err)
		}
		func() {
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			settings := searchKeywordScan
			if strings.Contains(statement.SQL, "<=>") {
				settings = searchMeaningScan
			}
			for _, setting := range append(slices.Clone(settings), searchBM25ReadPlanSettings) {
				if _, err := tx.Exec(t.Context(), setting); err != nil {
					t.Fatalf("%s production scan setting: %v", name, err)
				}
			}
			var actual []byte
			if err := tx.QueryRow(t.Context(), "explain (analyze, buffers, format json) "+statement.SQL, statement.Args...).Scan(&actual); err != nil {
				t.Fatalf("explain actual %s statement under %s: %v", cell, arm.name, err)
			}
			requestRoleWriteFile(t, output, name+"-plan.json", actual)
			plans := []struct {
				source string
				raw    []byte
			}{{"statement under " + arm.name, actual}}
			if strings.Contains(statement.SQL, "public.dispatch_search_items(") {
				inner, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatalf("begin the security-definer candidate's inner plan: %v", err)
				}
				defer func() { _ = inner.Rollback(context.WithoutCancel(t.Context())) }()
				if err := store.SetViewer(t.Context(), inner, arm.viewer); err != nil {
					t.Fatalf("install the candidate helper's caller viewer: %v", err)
				}
				if _, err := inner.Exec(t.Context(), searchBM25ReadPlanSettings); err != nil {
					t.Fatalf("install the candidate helper's production scan settings: %v", err)
				}
				expanded := expandSearchCandidateStatements(t, t.Context(), inner, statement.SQL)
				requestRoleWriteFile(t, output, name+"-candidate-owner-expanded.sql", []byte(expanded))
				var candidates []byte
				if err := inner.QueryRow(t.Context(), "explain (analyze, buffers, format json) "+expanded, statement.Args...).Scan(&candidates); err != nil {
					t.Fatalf("explain %s's security-definer keyword candidates: %v", name, err)
				}
				requestRoleWriteFile(t, output, name+"-candidate-owner-plan.json", candidates)
				plans = append(plans, struct {
					source string
					raw    []byte
				}{"expanded candidates as the helper's owner", candidates})
			}
			for _, plan := range plans {
				for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, plan.raw)) {
					if node.Index == "" {
						continue
					}
					var method, relation string
					if err := database.Pool.QueryRow(t.Context(), `select a.amname::text, h.relname::text
						from pg_index i join pg_class c on c.oid = i.indexrelid
						join pg_class h on h.oid = i.indrelid join pg_am a on a.oid = c.relam
						where c.oid = to_regclass($1)`, "public."+node.Index).Scan(&method, &relation); err != nil {
						t.Fatalf("read %s index %s: %v", name, node.Index, err)
					}
					requestRoleRecord(t, evidence, cell, arm.name, name, plan.source, node.Type, relation, node.Index, method,
						strconv.FormatFloat(node.Loops, 'f', -1, 64), strconv.FormatFloat(node.Rows, 'f', -1, 64), node.OrderBy, node.IndexCond)
					foundKeyword = foundKeyword || ((method == "bm25" || method == "gin") && relation == "search_items" && node.Loops > 0)
					foundVector = foundVector || (plan.source == "statement under "+arm.name && method == "hnsw" && strings.Contains(node.OrderBy, "<=>") && node.Loops > 0)
				}
			}
		}()
	}
	if (cell == "keyword" && !foundKeyword) || (cell == "vector" && !foundVector) {
		t.Fatalf("%s %s lost executed indexed search: BM25=%t HNSW=%t; see captured statements, plans and search-index-evidence.tsv", arm.name, cell, foundKeyword, foundVector)
	}
}

func requestRoleDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
