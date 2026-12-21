package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestRequestRoleTimings compares both head viewers to the base full viewer. The
// kit must give both checkouts the same rows file, since a slice can add a measurement
// for a route the base already serves. DISPATCH_BENCH_STATS labels the database's
// statistics; this test must not analyze it and turn lagging statistics into good ones.
func TestRequestRoleTimings(t *testing.T) {
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		t.Skip(benchtime.DatabaseURLEnv + " is unset: the timing lane needs the seeded database")
	}
	stats := cmp.Or(os.Getenv("DISPATCH_BENCH_STATS"), "lagging")
	if stats != "lagging" && stats != "good" {
		t.Fatalf("DISPATCH_BENCH_STATS = %q, want lagging or good", stats)
	}
	cellsPath := os.Getenv("DISPATCH_BENCH_CELLS")
	if cellsPath == "" {
		t.Fatal("DISPATCH_BENCH_CELLS must name the output file")
	}
	rowsPath := cmp.Or(os.Getenv("DISPATCH_BENCH_ROWS"), "testdata/request_role_timings.tsv")
	rows, err := readRequestTimingRows(bytes.NewReader(timingFile(t, rowsPath)))
	if err != nil {
		t.Fatalf("read rows from %s: %v", rowsPath, err)
	}
	var base map[requestTimingKey]requestTimingCell
	if path := os.Getenv("DISPATCH_BENCH_BASE_CELLS"); path != "" {
		base, err = readRequestTimingCells(bytes.NewReader(timingFile(t, path)), rows, stats)
		if err != nil {
			t.Fatalf("read base cells from %s: %v", path, err)
		}
	}

	runner := benchtime.Open(t, databaseURL)
	database := benchtime.OpenStore(t, databaseURL)
	projects := prepareRequestTimingDatabase(t, database, rows)
	private := projects[len(projects)-1]
	handler, viewers := newRequestTimingServer(t, database)
	for _, viewer := range viewers {
		requireRequestTimingProjects(t, handler, viewer, projects)
	}
	rows = bindRequestTimingTargets(t, runner.Subjects(), handler, viewers[0], rows)
	cells := make(map[requestTimingKey]requestTimingCell, len(rows)*2*len(requestTimingPlans))
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for _, viewer := range viewers {
				t.Run(viewer.name, func(t *testing.T) {
					capture := new(requestTimingTrace)
					body := viewer.serve(t, handler, row, capture)
					if requestTimingInbox(row) {
						var answer struct {
							Total int `json:"total"`
						}
						if err := json.Unmarshal(body, &answer); err != nil || answer.Total < 1 {
							t.Fatalf("%s as %s: no seeded Inbox threads measured (total %d): %v", row.target, viewer.name, answer.Total, err)
						}
					}
					series, actual := capture.result(t, row.target)
					requireRequestTimingViewer(t, viewer, private, actual)
					// ViewerSettingsSQL (via requestRoleSettings) sets both the local role
					// and all the viewer settings in the measuring transaction.
					series[0].Setup = []string{requestRoleSettings(t, actual)}
					name := row.name + "/" + viewer.name + "/" + stats
					for _, plan := range requestTimingPlans {
						t.Run(plan, func(t *testing.T) {
							var cell requestTimingCell
							switch plan {
							case timingValues:
								cell.median = runner.SideMedian(t, name, "plan for its values", series)
							case timingSeventh:
								cell.median, cell.generic = runner.SeventhExecution(t, name, series)
							case timingGeneric:
								cell.median = runner.GenericMedian(t, name, series)
							}
							key := requestTimingKey{row.name, viewer.name, stats, plan}
							if cell.median <= 0 {
								t.Fatalf("empty measurement: %+v", key)
							}
							cells[key] = cell
							if base != nil {
								before := base[requestTimingKey{row.name, timingViewerFull, stats, plan}].median
								if bound := benchtime.WithinBound(before); cell.median > bound {
									t.Errorf("request timing regression: %s %s: head %s exceeds bound %s from base full %s; head plans above",
										name, plan, cell.median, bound, before)
								}
							}
						})
					}
				})
			}
		})
	}
	var output bytes.Buffer
	if err := writeRequestTimingCells(&output, rows, stats, cells); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cellsPath, output.Bytes(), 0o600); err != nil {
		t.Fatalf("write cells to %s: %v", cellsPath, err)
	}
}

func timingFile(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read timing file %s: %v", path, err)
	}
	return content
}

const (
	benchFull = "bench-full@dispatch.invalid"
	benchHeld = "bench-held@dispatch.invalid"
)

func prepareRequestTimingDatabase(t *testing.T, database *store.Store, rows []requestTimingRow) []string {
	t.Helper()
	ctx := t.Context()
	seedPeople(t, database, benchFull, benchHeld)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var projects []string
	if err := tx.QueryRow(ctx, `select array_agg(key order by key collate "C") from projects`).Scan(&projects); err != nil || len(projects) != 10 {
		t.Fatalf("read the seed projects: got %v, want ten keys: %v", projects, err)
	}
	private := projects[len(projects)-1]
	if _, err := tx.Exec(ctx, `update projects set visibility = 'private' where key = $1 and visibility <> 'private'`, private); err != nil {
		t.Fatalf("make %s private: %v", private, err)
	}
	if _, err := tx.Exec(ctx, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', $2, jsonb_build_object('kind', 'user', 'id', $2::text)) on conflict do nothing`, private, benchFull); err != nil {
		t.Fatalf("list %s on %s: %v", benchFull, private, err)
	}
	for _, row := range rows {
		if !requestTimingInbox(row) {
			continue
		}
		// Give both benchmark logins the same unread threads from the public
		// part of the corpus. Otherwise their Inbox resolves no thread owners.
		if _, err := tx.Exec(ctx, `insert into user_threads
			(login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id)
			select viewer.login, seed.thread_id, seed.kind, seed.project_key, seed.issue_key, seed.artifact_id,
			       seed.read_through, seed.replied_at, seed.last_reply_id
			from (select thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id
			      from user_threads
			      where login = 'seed@dispatch.invalid' and unread and dismissed_at is null and project_key <> $1
			      order by thread_id limit 100) seed
			cross join (values ($2::text), ($3::text)) viewer(login)
			on conflict (login, thread_id) do nothing`, private, benchFull, benchHeld); err != nil {
			t.Fatalf("attach seeded Inbox threads to the timing viewers: %v", err)
		}
		break
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("make the private-project fixture: %v", err)
	}
	for _, row := range rows {
		if strings.Contains(row.target, "{priority_after_100}") {
			// The seeder writes the membership after installing its triggers, but
			// does not run the boot fills that let the route serve a cursor.
			fillPriorityMembers(t, database)
			break
		}
	}
	return projects
}

func requestTimingInbox(row requestTimingRow) bool {
	path, _, _ := strings.Cut(row.target, "?")
	return path == "/api/v2/me/threads" || path == "/api/v1/me/replies"
}

type requestTimingViewer struct {
	name, login string
	cookie      *http.Cookie
}

func newRequestTimingServer(t *testing.T, database *store.Store) (http.Handler, [2]requestTimingViewer) {
	t.Helper()
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	cookieIdentity := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, requestTimingTracer{}, map[string]string{"jit": "off"})}
	requests := storetest.Request(t, traced)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Identity: cookieIdentity, Events: broker, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
	deps, err := NewDeps(DepsInput{Store: requests, System: database, Identity: cookieIdentity,
		AgentTokens: sharedAgentTokens(t, "agent-token"), Docs: documents, Events: broker})
	if err != nil {
		t.Fatalf("build request timing server: %v", err)
	}
	handler := http.NewServeMux()
	testcleanup.Add(t, Register(handler, t.Context(), deps).Wait)
	viewers := [2]requestTimingViewer{{name: timingViewerFull, login: benchFull}, {name: timingViewerHeld, login: benchHeld}}
	for i := range viewers {
		v := &viewers[i]
		generation, err := sessions.EnsureSession(t.Context(), v.login)
		if err != nil {
			t.Fatalf("sign in %s: %v", v.login, err)
		}
		v.cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(v.login, generation, testSigningKey, true))
		if err != nil {
			t.Fatalf("read cookie for %s: %v", v.login, err)
		}
	}
	return handler, viewers
}

const benchPriority = "priority-001"

func bindRequestTimingTargets(t *testing.T, subjects benchtime.Subjects, handler http.Handler, full requestTimingViewer, rows []requestTimingRow) []requestTimingRow {
	t.Helper()
	var cursor string
	for i := range rows {
		row := &rows[i]
		if cursor == "" && strings.Contains(row.target, "{priority_after_100}") {
			page := full.serve(t, handler, requestTimingRow{"priority cursor", http.MethodGet, "/api/v1/issues?advances=" + benchPriority + "&limit=100"}, nil)
			var answer model.IssueSummaryPage
			if err := json.Unmarshal(page, &answer); err != nil || answer.NextAfter == "" || len(answer.Issues) != 100 {
				t.Fatalf("read the priority's 100th member: %d rows, next_after %q: %v", len(answer.Issues), answer.NextAfter, err)
			}
			cursor = answer.NextAfter
		}
		row.target = strings.NewReplacer("{project}", url.PathEscape(subjects.Project), "{issue}", url.PathEscape(subjects.Issue),
			"{document}", url.PathEscape(subjects.AnchoredDocument), "{priority_after_100}", url.QueryEscape(cursor)).Replace(row.target)
		if strings.ContainsAny(row.target, "{}") {
			t.Fatalf("%s: unresolved timing subject in %s", row.name, row.target)
		}
	}
	return rows
}

func (v requestTimingViewer) serve(t *testing.T, handler http.Handler, row requestTimingRow, capture *requestTimingTrace) []byte {
	t.Helper()
	answer := v.request(t.Context(), handler, row, capture)
	if answer.Code != http.StatusOK {
		t.Fatalf("%s %s as %s: status %d, want 200: %s", row.method, row.target, v.name, answer.Code, answer.Body)
	}
	return answer.Body.Bytes()
}

func (v requestTimingViewer) request(ctx context.Context, handler http.Handler, row requestTimingRow, capture *requestTimingTrace) *httptest.ResponseRecorder {
	if capture != nil {
		ctx = context.WithValue(ctx, requestTimingTraceKey{}, capture)
	}
	request := httptest.NewRequestWithContext(ctx, row.method, row.target, nil)
	request.AddCookie(v.cookie)
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	return answer
}

func requireRequestTimingProjects(t *testing.T, handler http.Handler, viewer requestTimingViewer, projects []string) {
	t.Helper()
	private := projects[len(projects)-1]
	for _, project := range projects {
		// The collection route admits all rows before the projects policy flips.
		// A route with a project in its path enforces the viewer on both trees.
		row := requestTimingRow{"viewer project check", http.MethodGet, "/api/v2/projects/" + url.PathEscape(project) + "/artifacts?issue=none&limit=1"}
		want := http.StatusOK
		if viewer.name == timingViewerHeld && project == private {
			want = http.StatusNotFound
		}
		answer := viewer.request(t.Context(), handler, row, nil)
		if answer.Code != want {
			t.Fatalf("%s GET %s: status %d, want %d: %s", viewer.name, row.target, answer.Code, want, answer.Body)
		}
	}
	visible := projects
	if viewer.name == timingViewerHeld {
		visible = projects[:len(projects)-1]
	}
	t.Logf("%s sees %d projects through the project-artifacts route: %v", viewer.name, len(visible), visible)
}

func requireRequestTimingViewer(t *testing.T, credential requestTimingViewer, private string, viewer model.Viewer) {
	t.Helper()
	full := credential.name == timingViewerFull
	want, hidden := 9, []string{private}
	if full {
		want, hidden = 10, nil
	}
	if viewer.Person != credential.login || !viewer.AnyPrivate || !viewer.Open || viewer.Restricted ||
		viewer.EveryProject != full || len(viewer.Sees) != want || slices.Contains(viewer.Sees, private) != full || !slices.Equal(viewer.Hidden, hidden) {
		t.Fatalf("%s as %s: got viewer %+v, want a full member seeing %d projects and hiding %v", credential.name, credential.login, viewer, want, hidden)
	}
}

type requestTimingTraceKey struct{}

type requestTimingTrace struct {
	mu            sync.Mutex
	viewer        model.Viewer
	statements    []benchtime.Statement
	unviewed      string
	changedViewer string
}

func (r *requestTimingTrace) result(t *testing.T, target string) ([]benchtime.Statement, model.Viewer) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unviewed != "" {
		t.Fatalf("%s traced a handler statement without its request viewer: %s", target, r.unviewed)
	}
	if r.changedViewer != "" {
		t.Fatalf("%s changed viewer settings within the measured series at: %s", target, r.changedViewer)
	}
	if len(r.statements) == 0 {
		t.Fatalf("%s sent no handler statements on the request pool", target)
	}
	return slices.Clone(r.statements), r.viewer
}

type requestTimingTracer struct{}

func (requestTimingTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	recordRequestTimingStatement(ctx, data.SQL, data.Args)
	return ctx
}

func (requestTimingTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (requestTimingTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements, _ := store.RequestPipeline(data.Batch)
	for _, statement := range statements {
		recordRequestTimingStatement(ctx, statement.SQL, statement.Arguments)
	}
	return ctx
}

func (requestTimingTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (requestTimingTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func recordRequestTimingStatement(ctx context.Context, sql string, args []any) {
	capture, _ := ctx.Value(requestTimingTraceKey{}).(*requestTimingTrace)
	if capture == nil {
		return
	}
	for word := range strings.FieldsSeq(sql) {
		// Explicit transactions put the viewer settings inside the BEGIN query.
		switch strings.ToLower(strings.TrimSuffix(word, ";")) {
		case "begin", "commit", "rollback", "savepoint", "release":
			return
		}
		break
	}
	viewer, _ := store.ViewerFrom(ctx)
	actual, ok := viewer.(model.Viewer)
	capture.mu.Lock()
	defer capture.mu.Unlock()
	if !ok {
		capture.unviewed = sql
		return
	}
	if len(capture.statements) != 0 && !reflect.DeepEqual(capture.viewer, actual) {
		capture.changedViewer = sql
		return
	}
	capture.viewer = actual
	capture.statements = append(capture.statements, benchtime.Statement{SQL: sql, Args: slices.Clone(dismissedScaleArgs(args))})
}

func TestRequestTimingTraceKeepsHandlerStatements(t *testing.T) {
	viewer := model.Viewer{Person: benchFull}
	capture := new(requestTimingTrace)
	ctx := context.WithValue(store.WithViewer(t.Context(), viewer), requestTimingTraceKey{}, capture)
	tracer := requestTimingTracer{}
	tracer.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "begin read only; select set_config('role', 'dispatch_app', true)"})
	tracer.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "select now()"})
	var batch pgx.Batch
	settings, values := store.ViewerSettingsSQL(viewer)
	batch.Queue("begin")
	batch.Queue(settings, values...)
	batch.Queue("select $1::integer", 20)
	batch.Queue("commit")
	tracer.TraceBatchStart(ctx, nil, pgx.TraceBatchStartData{Batch: &batch})
	tracer.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "rollback"})

	series, actual := capture.result(t, "trace control")
	if actual.Person != benchFull || len(series) != 2 || series[0].SQL != "select now()" ||
		series[1].SQL != "select $1::integer" || len(series[1].Args) != 1 || series[1].Args[0] != 20 {
		t.Fatalf("recorded viewer %q and series %+v, want both handler statements with their bindings and no pool wrappers", actual.Person, series)
	}
}
