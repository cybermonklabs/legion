package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type relationshipSnapshotRelation struct {
	table, allowed, hidden string
}

type relationshipSnapshotTrace struct {
	afterTheViewerRead
	t           *testing.T
	active      atomic.Bool
	establish   atomic.Bool
	failRefresh atomic.Bool
	protected   atomic.Int64
	probes      atomic.Int64
	checked     atomic.Bool
	snapshot    atomic.Pointer[pgx.Conn]
	afterViewer func(*testing.T)
	beforeGrant func(*testing.T, context.Context, *pgx.Conn)
	beforeRead  func(*testing.T, context.Context, *pgx.Conn)
}

// A fatal probe must not exit pgx before it returns the transaction to its caller.
// A failed subtest instead cancels the statement so the caller's rollback releases its connection.
func (h *relationshipSnapshotTrace) probe(ctx context.Context, name string, check func(*testing.T)) context.Context {
	if h.t.Context().Err() != nil || h.t.Run(name, check) {
		return ctx
	}
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (h *relationshipSnapshotTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = h.afterTheViewerRead.TraceQueryStart(ctx, conn, data)
	lower := strings.ToLower(strings.TrimSpace(data.SQL))
	if h.active.Load() && strings.HasPrefix(lower, "begin") && strings.Contains(lower, "repeatable read") {
		h.snapshot.Store(conn)
		h.checked.Store(false)
	}
	if !h.active.Load() || conn.PgConn().TxStatus() != 'T' || h.snapshot.Load() != conn {
		return ctx
	}
	if isViewerResolve(data.SQL) {
		if h.establish.CompareAndSwap(true, false) {
			ctx = h.probe(ctx, "before snapshot grants", func(t *testing.T) { h.beforeGrant(t, ctx, conn) })
		}
		if h.failRefresh.CompareAndSwap(true, false) {
			_, _ = conn.PgConn().Exec(ctx, `select 1 / 0`).ReadAll()
		}
		return ctx
	}
	if strings.Contains(lower, "set_config(") || strings.HasPrefix(strings.TrimSpace(lower), "begin") ||
		strings.HasPrefix(strings.TrimSpace(lower), "rollback") || strings.HasPrefix(strings.TrimSpace(lower), "commit") ||
		strings.HasPrefix(strings.TrimSpace(lower), "savepoint") || strings.HasPrefix(strings.TrimSpace(lower), "release savepoint") ||
		strings.HasPrefix(strings.TrimSpace(lower), "set ") || strings.HasPrefix(strings.TrimSpace(lower), "reset ") {
		return ctx
	}
	h.protected.Add(1)
	if h.beforeRead != nil && h.checked.CompareAndSwap(false, true) {
		ctx = h.probe(ctx, "before protected snapshot read", func(t *testing.T) {
			h.probes.Add(1)
			h.beforeRead(t, ctx, conn)
		})
	}
	return ctx
}

func (h *relationshipSnapshotTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if h.t.Context().Err() != nil {
		return
	}
	if read, _ := ctx.Value(viewerReadKey{}).(bool); read && h.armed.CompareAndSwap(true, false) {
		h.t.Run("after request viewer read", func(t *testing.T) {
			h.afterViewer(t)
			h.ran.Store(true)
		})
	}
}

func (h *relationshipSnapshotTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		ctx = h.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL, Args: query.Arguments})
	}
	return ctx
}

func (*relationshipSnapshotTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}

func (h *relationshipSnapshotTrace) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	h.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{})
}

func requireRelationshipSnapshotDatabase(t *testing.T) {
	t.Helper()
	name := storetest.DatabaseURLEnv
	if from := os.Getenv(storetest.DatabaseURLFromEnv); from != "" && os.Getenv(from) != "" {
		name = from
	}
	if os.Getenv(name) == "" {
		t.Fatal("relationship snapshot proof requires its PostgreSQL test service; an unset database must not skip it")
	}
}

func relationshipSnapshotSQL(t *testing.T, ctx context.Context, conn *pgx.Conn, statement string) [][][]byte {
	t.Helper()
	results, err := conn.PgConn().Exec(ctx, statement).ReadAll()
	if err != nil {
		t.Fatalf("snapshot probe %s: %v", statement, err)
	}
	if len(results) != 1 {
		t.Fatalf("snapshot probe returned %d statement results, want one", len(results))
	}
	return results[0].Rows
}

func establishRelationshipSnapshot(t *testing.T, ctx context.Context, conn *pgx.Conn) {
	t.Helper()
	rows := relationshipSnapshotSQL(t, ctx, conn, `select pg_current_snapshot()::text,
		set_config('dispatch.viewer_sees', 'STALE', true),
		set_config('dispatch.viewer_open', 'false', true),
		set_config('dispatch.viewer_person', 'stale-person', true),
		set_config('dispatch.viewer_session', 'stale-session', true),
		set_config('dispatch.viewer_project', 'STALE', true),
		set_config('dispatch.viewer_session_proven', 'stale', true)`)
	if len(rows) != 1 || len(rows[0][0]) == 0 {
		t.Fatal("first SQL failed to establish the repeatable-read snapshot")
	}
}

func assertRelationshipSnapshot(t *testing.T, ctx context.Context, conn *pgx.Conn, person, session, heldTo string, open, hiddenVisible bool, relations []relationshipSnapshotRelation) {
	t.Helper()
	rows := relationshipSnapshotSQL(t, ctx, conn, `select current_user::text,
		current_setting('dispatch.viewer_sees'), current_setting('dispatch.viewer_open'),
		current_setting('dispatch.viewer_person'), current_setting('dispatch.viewer_session'),
		current_setting('dispatch.viewer_project'), current_setting('dispatch.viewer_session_proven')`)
	if len(rows) != 1 || len(rows[0]) != 7 {
		t.Fatalf("viewer settings probe returned %v", rows)
	}
	settings := make([]string, 7)
	for i, value := range rows[0] {
		settings[i] = string(value)
	}
	projects := []string{brokerTestProject}
	if hiddenVisible {
		projects = []string{"*", brokerTestProject, privateTestProject}
	}
	if settings[0] != "dispatch_app" || !slices.Equal(strings.Split(settings[1], ","), projects) ||
		settings[2] != strconv.FormatBool(open) || settings[3] != person || settings[4] != session || settings[5] != heldTo ||
		settings[6] != strconv.FormatBool(session != "") {
		t.Errorf("snapshot role and six GUCs = %q, want dispatch_app, %v, %t, %q, %q, %q, %t",
			settings, projects, open, person, session, heldTo, session != "")
	}
	for _, relation := range relations {
		class, assigned := store.RowSecurityClasses[relation.table]
		if !assigned || !class.Keyed() {
			t.Fatalf("reached relation %s has no keyed row-security class: %+v, assigned=%t", relation.table, class, assigned)
		}
		catalog := relationshipSnapshotSQL(t, ctx, conn, `select c.relrowsecurity::text,
			exists (select from pg_catalog.pg_policy p where p.polrelid = c.oid)::text
			from pg_catalog.pg_class c where c.oid = 'public.`+relation.table+`'::regclass`)
		if len(catalog) != 1 || string(catalog[0][0]) != "true" || string(catalog[0][1]) != "true" {
			t.Fatalf("reached relation %s has no enabled row-security policy: %v", relation.table, catalog)
		}
		content := relationshipSnapshotSQL(t, ctx, conn, `select to_jsonb(t)::text from public.`+relation.table+` t`)
		if !hiddenVisible {
			for _, row := range content {
				var stored map[string]any
				if err := json.Unmarshal(row[0], &stored); err != nil {
					t.Fatal(err)
				}
				protected := stored[class.KeyColumn()] == privateTestProject || stored["target_project_key"] == privateTestProject
				for _, column := range []string{"target_project_keys", "copied_project_keys"} {
					if projects, ok := stored[column].([]any); ok {
						protected = protected || slices.Contains(projects, any(privateTestProject))
					}
				}
				if protected {
					t.Errorf("unfiltered %s returned a row protected by %s: %s", relation.table, privateTestProject, row[0])
				}
			}
		}
		var values []string
		for _, row := range content {
			values = append(values, string(row[0]))
		}
		joined := strings.Join(values, "\n")
		if !strings.Contains(joined, relation.allowed) {
			t.Errorf("unfiltered %s lost allowed fixture %q: %s", relation.table, relation.allowed, joined)
		}
		if got := strings.Contains(joined, relation.hidden); got != hiddenVisible {
			t.Errorf("unfiltered %s contains protected fixture %q = %t, want %t: %s",
				relation.table, relation.hidden, got, hiddenVisible, joined)
		}
	}
}

func relationshipSnapshotFixtures(t *testing.T, rig *privateProjectRig) []relationshipSnapshotRelation {
	t.Helper()
	allowed := rig.issue(t, brokerTestProject, "Allowed snapshot content", nil)
	hidden := rig.issue(t, privateTestProject, "Protected snapshot content", nil)
	allowedChild := rig.issue(t, brokerTestProject, "Allowed snapshot dependent", map[string]any{"blocked_by": []string{allowed}})
	hiddenChild := rig.issue(t, privateTestProject, "Protected snapshot dependent", map[string]any{"blocked_by": []string{hidden}})
	seedExec(t, rig.database, "the two repository owners and stack lenders", `
		insert into repo_projects (repo, project, created_by)
		values ('snapshot/allowed', $1, '{"kind":"user","id":"alice"}'),
		       ('snapshot/protected', $2, '{"kind":"user","id":"alice"}')
	`, brokerTestProject, privateTestProject)
	seedExec(t, rig.database, "allowed and protected stack lending", `
		insert into merge_window_stack_lending
			(repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
		values ('snapshot/allowed', 1, $1, 2, $2, 1, 'main', now()),
		       ('snapshot/protected', 1, $3, 2, $4, 1, 'main', now())
	`, allowed, allowedChild, hidden, hiddenChild)
	return []relationshipSnapshotRelation{
		{"projects", `"key": "` + brokerTestProject + `"`, `"key": "` + privateTestProject + `"`},
		{"issues", allowed, hidden},
		{"issue_links", allowedChild, hiddenChild},
		{"merge_window_stack_lending", "snapshot/allowed", "snapshot/protected"},
		{"repo_projects", "snapshot/allowed", "snapshot/protected"},
	}
}

func TestRelationshipSnapshotsInstallAuthoritativeRLSGrants(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	t.Run("new snapshots replace all settings after a request loses a grant", func(t *testing.T) {
		t.Parallel()
		hook := &relationshipSnapshotTrace{t: t}
		rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
		seedSnapshotReader(t, rig.database)
		relations := relationshipSnapshotFixtures(t, rig)
		requireRelationshipSnapshotRoutes(t, rig.served)
		ctx := rig.served.requestContext(withRequestViewer(t.Context(), model.BrowserActor(snapshotReader)))
		initial, err := rig.served.requestViewer(ctx)
		if err != nil || !slices.Contains(initial.Sees, privateTestProject) {
			t.Fatalf("initial request viewer = %+v, %v, want both projects", initial, err)
		}
		takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
		late := rig.issue(t, privateTestProject, "Distinct protected content committed after revocation", nil)
		relations = append(relations, relationshipSnapshotRelation{"issue_resolved", relations[1].allowed, late})
		awaitBackgroundWrites(t, rig.served)
		before := hook.reads.Load()
		for range 2 {
			tx, err := rig.served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			readCtx, viewer, err := snapshotViewerOf(ctx, tx)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(viewer.Sees, privateTestProject) {
				t.Errorf("independent snapshot reused initial grants: %+v", viewer)
			}
			assertRelationshipSnapshot(t, readCtx, tx.Conn(), snapshotReader, "", "", true, false, relations)
			var leaked int
			if err := tx.QueryRow(readCtx, `select count(*) from issues where key = $1`, late).Scan(&leaked); err != nil || leaked != 0 {
				t.Errorf("late protected content count = %d, %v, want zero", leaked, err)
			}
			if err := tx.Rollback(readCtx); err != nil {
				t.Fatal(err)
			}
		}
		if got := hook.reads.Load() - before; got != 2 {
			t.Errorf("two independent RR snapshots resolved grants %d times, want twice and no third Resolve from snapshotViewerOf", got)
		}
	})
	t.Run("an established snapshot resolves its own authoritative grants", func(t *testing.T) {
		t.Parallel()
		hook := &relationshipSnapshotTrace{t: t}
		rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
		seedSnapshotReader(t, rig.database)
		relations := relationshipSnapshotFixtures(t, rig)
		ctx := rig.served.requestContext(withRequestViewer(t.Context(), model.BrowserActor(snapshotReader)))
		if _, err := rig.served.requestViewer(ctx); err != nil {
			t.Fatal(err)
		}
		hook.beforeGrant = func(t *testing.T, ctx context.Context, conn *pgx.Conn) {
			establishRelationshipSnapshot(t, ctx, conn)
			takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
		}
		hook.establish.Store(true)
		hook.active.Store(true)
		tx, err := rig.served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		readCtx, viewer, err := snapshotViewerOf(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		if hook.establish.Load() {
			t.Fatal("snapshot grants were not resolved on the snapshot's transaction")
		}
		if !slices.Contains(viewer.Sees, privateTestProject) {
			t.Errorf("established snapshot lost the pre-revocation grant: %+v", viewer)
		}
		assertRelationshipSnapshot(t, readCtx, tx.Conn(), snapshotReader, "", "", true, true, relations)
		if err := tx.Rollback(readCtx); err != nil {
			t.Fatal(err)
		}
		fresh, err := rig.served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer fresh.Rollback(context.WithoutCancel(ctx))
		freshCtx, next, err := snapshotViewerOf(ctx, fresh)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(next.Sees, privateTestProject) {
			t.Errorf("new independent snapshot retained the revoked grant: %+v", next)
		}
		assertRelationshipSnapshot(t, freshCtx, fresh.Conn(), snapshotReader, "", "", true, false, relations)
	})
	t.Run("ordinary request resolves once and write holds never widen snapshot reads", func(t *testing.T) {
		t.Parallel()
		hook := &relationshipSnapshotTrace{t: t}
		rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
		seedSnapshotReader(t, rig.database)
		relations := relationshipSnapshotFixtures(t, rig)
		takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
		awaitBackgroundWrites(t, rig.served)
		ctx := rig.served.requestContext(withRequestViewer(t.Context(), model.BrowserActor(snapshotReader)))
		before := hook.reads.Load()
		viewer, err := rig.served.requestViewer(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var observed atomic.Int64
		ctx = store.WithRequestViewerObserverForTest(ctx, func(_ context.Context, state store.RequestViewerStateForTest) {
			if state.Role != "dispatch_app" || state.Viewer.Person != snapshotReader || state.Viewer.Session != "" ||
				state.Viewer.HeldTo != "" || !state.Viewer.Open || !slices.Equal(state.Viewer.Sees, []string{brokerTestProject}) {
				t.Errorf("ordinary request installed role=%q viewer=%+v, want its un-widened browser viewer", state.Role, state.Viewer)
			}
			observed.Add(1)
		})
		for range 3 {
			var hidden int
			if err := rig.served.deps.Store.Pool.QueryRow(ctx, `select count(*) from issues where project_key = $1`, privateTestProject).Scan(&hidden); err != nil || hidden != 0 {
				t.Fatalf("ordinary read returned %d hidden rows, error %v", hidden, err)
			}
		}
		if got := observed.Load(); got != 3 {
			t.Errorf("three standalone request statements observed %d installed viewers, want three", got)
		}
		if got := hook.reads.Load() - before; got != 1 {
			t.Errorf("ordinary request with three statements resolved %d times, want once", got)
		}
		holdListedProject(ctx, viewer, privateTestProject)
		if held := viewerFrom(ctx); !slices.Contains(held.Sees, privateTestProject) {
			t.Fatalf("write-only hold was not exercised: %+v", held)
		}
		tx, err := rig.served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		readCtx, own, err := snapshotViewerOf(ctx, tx)
		if err != nil || slices.Contains(own.Sees, privateTestProject) {
			t.Fatalf("snapshot's un-widened viewer = %+v, %v", own, err)
		}
		assertRelationshipSnapshot(t, readCtx, tx.Conn(), snapshotReader, "", "", true, false, relations)
		if got := hook.reads.Load() - before; got != 2 {
			t.Errorf("request plus independent snapshot resolved %d times, want twice", got)
		}
	})
	t.Run("refresh failure prevents protected SQL", func(t *testing.T) {
		t.Parallel()
		hook := &relationshipSnapshotTrace{t: t}
		rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
		seedSnapshotReader(t, rig.database)
		issue := rig.issue(t, brokerTestProject, "Allowed rank failure control", nil)
		awaitBackgroundWrites(t, rig.served)
		hook.afterViewer = func(*testing.T) {
			hook.failRefresh.Store(true)
			hook.active.Store(true)
		}
		hook.armed.Store(true)
		response := rig.serve(withPerson(brokerRequest(t, http.MethodPost, "/api/v2/delivery-rank", deliveryRankOrderRequest{Issues: []string{issue}}, "", ""), snapshotReader))
		hook.active.Store(false)
		if !hook.ran.Load() || hook.failRefresh.Load() {
			t.Fatal("grant-refresh failure was not injected on the real snapshot connection")
		}
		if response.Code != http.StatusInternalServerError || hook.protected.Load() != 0 {
			t.Errorf("failed refresh answered %d %s after %d protected statements, want 500 before any protected read", response.Code, response.Body.String(), hook.protected.Load())
		}
		control := rig.serve(withPerson(brokerRequest(t, http.MethodPost, "/api/v2/delivery-rank", deliveryRankOrderRequest{Issues: []string{issue}}, "", ""), snapshotReader))
		if control.Code != http.StatusOK || !strings.Contains(control.Body.String(), issue) {
			t.Errorf("same route without refresh failure = %d %s, want allowed issue", control.Code, control.Body.String())
		}
	})
	t.Run("shared helper rejects missing and failed request viewers", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateProjectRig(t, testServerOptions{})
		ctx := rig.served.requestContext(t.Context())
		if _, _, err := snapshotViewerOf(ctx, rig.database.Pool); !errors.Is(err, errNoRequestViewer) {
			t.Errorf("missing viewer = %v, want %v", err, errNoRequestViewer)
		}
		failed := errors.New("authoritative grant refresh refused")
		ctx = withReadViewer(ctx, &lazyViewer{caller: model.BrowserActor(snapshotReader), err: failed})
		if _, _, err := snapshotViewerOf(ctx, rig.database.Pool); !errors.Is(err, failed) {
			t.Errorf("failed viewer = %v, want original refresh refusal", err)
		}
	})
	t.Run("held session retains its own six settings", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateProjectRig(t, testServerOptions{})
		seedSnapshotReader(t, rig.database)
		relations := relationshipSnapshotFixtures(t, rig)
		takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
		project, person := brokerTestProject, snapshotReader
		actor := model.Actor{
			Kind: "session", ID: "snapshot-held-session", Owner: &person, Project: &project,
			Credential: &model.Credential{Session: "snapshot-held-session", Projects: []string{brokerTestProject}},
		}
		ctx := rig.served.requestContext(withRequestViewer(t.Context(), actor))
		tx, err := rig.served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		readCtx, _, err := snapshotViewerOf(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		assertRelationshipSnapshot(t, readCtx, tx.Conn(), snapshotReader, actor.ID, project, true, false, relations)
	})
	t.Run("mounted question-map snapshots protect their source and copied rows", testRelationshipQuestionSnapshots)
	t.Run("mounted person and decision snapshots", testRelationshipGraphSnapshots)
	t.Run("mounted person pages count no hidden writing", testPersonPagesCountNoHiddenWriting)
	t.Run("mounted person pages name no hidden reasoning", testPersonPagesNameNoHiddenReasoning)
	t.Run("mounted established delivery-rank snapshots", testRelationshipRankEstablishedSnapshots)
}

func requireRelationshipSnapshotRoutes(t *testing.T, served *server) {
	t.Helper()
	want := map[string]bool{
		"POST /api/v1/delivery-rank":                false,
		"POST /api/v2/delivery-rank":                false,
		"POST /api/v1/projects/{key}/delivery-rank": false,
		"POST /api/v2/projects/{key}/delivery-rank": false,
		"GET /api/v1/references/questions":          false,
		"GET /api/v2/asks":                          false,
		"GET /api/v1/people/{login}/nodes":          false,
		"GET /api/v2/nodes":                         false,
		"GET /api/v1/issues/{key}/decisions":        false,
		"GET /api/v2/issues/{key}/decisions":        false,
	}
	snapshotHandler := func(handler any) bool {
		name := runtime.FuncForPC(reflect.ValueOf(handler).Pointer()).Name()
		for _, suffix := range []string{
			".postDeliveryRank-fm", ".postDeliveryRankOrder-fm", ".getReferenceQuestions", ".getReferenceQuestions-fm",
			".listAsksV2-fm", ".listPersonNodes", ".listPersonNodes-fm", ".listPersonNodesV2-fm",
			".getIssueDecisions", ".getIssueDecisions-fm", ".listIssueDecisionsV2-fm",
		} {
			if strings.HasSuffix(name, suffix) {
				return true
			}
		}
		return false
	}
	mounted := map[string]bool{}
	for _, route := range served.routes() {
		mounted[route.Method+" "+route.Pattern] = true
		if route.columns && snapshotHandler(route.Handler) {
			key := route.Method + " " + route.Pattern
			if _, covered := want[key]; !covered {
				t.Errorf("mounted relationship snapshot route %s has no behavior case", key)
			} else {
				want[key] = true
			}
		}
	}
	for _, declaration := range routeRegistry {
		if !snapshotHandler(declaration.Handler) {
			continue
		}
		key := declaration.Method + " " + declaration.Pattern
		if _, covered := want[key]; !covered || !mounted[key] {
			t.Errorf("declared relationship snapshot route %s has no mounted behavior case", key)
		} else {
			want[key] = true
		}
	}
	for route, reached := range want {
		if !reached {
			t.Errorf("relationship snapshot case %s matches no mounted production handler", route)
		}
	}
}

func testRelationshipQuestionSnapshots(t *testing.T) {
	for _, family := range []string{"references", "asks"} {
		for _, source := range []string{"comment", "ask", "message", "artifact-copy"} {
			for _, established := range []bool{false, true} {
				t.Run(family+"/"+source+"/established="+strconv.FormatBool(established), func(t *testing.T) {
					t.Parallel()
					hook := &relationshipSnapshotTrace{t: t}
					rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
					seedSnapshotReader(t, rig.database)
					seed := func(project, title string) (issue, document, ask, comment, message string) {
						t.Helper()
						issue = rig.issue(t, project, title, map[string]any{
							"spec": questionBlockText(handbookQuestion, title+" question?"),
						})
						document = readDecisionDocument(t, rig.database, issue, "spec").id
						awaitSettled(t, rig.database, document)
						ask = blockAskID(t, rig.handler, issue, handbookQuestion)
						written := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
							map[string]any{"body": title + " source"})
						requireTaken(t, "seed the question-map comment", written, http.StatusCreated)
						comment = decodeBody[model.Comment](t, written).ID
						if err := rig.database.Pool.QueryRow(t.Context(), `
							insert into messages (issue_key, author, body)
							values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text`,
							issue, title+" message source").Scan(&message); err != nil {
							t.Fatal(err)
						}
						return
					}
					allowedIssue, allowedDoc, allowedAsk, allowedComment, allowedMessage := seed(brokerTestProject, "Allowed snapshot")
					hiddenIssue, hiddenDoc, hiddenAsk, hiddenComment, hiddenMessage := seed(privateTestProject, "Protected snapshot")
					kind, allowedSource, hiddenSource := source, allowedComment, hiddenComment
					copied := source == "artifact-copy"
					switch source {
					case "ask":
						allowedSource, hiddenSource = allowedAsk, hiddenAsk
					case "message":
						allowedSource, hiddenSource = allowedMessage, hiddenMessage
					case "artifact-copy":
						kind = "artifact"
						copyDocument := func(ask string) string {
							t.Helper()
							copy := qmNewDocument(t, rig.handler, rig.database, allowedIssue, "snapshot-copy")
							qmInsertVersion(t, rig.database, copy,
								":::ask{#copied copied_from=\""+ask+"\"}\nCopied snapshot question.\n:::\n")
							return copy
						}
						allowedSource, hiddenSource = copyDocument(allowedAsk), copyDocument(hiddenAsk)
					}
					path := func(id string) string {
						if family == "references" {
							return "/api/v1/references/questions?kind=" + kind + "&id=" + id
						}
						return "/api/v2/asks?source=" + kind + ":" + id
					}
					relations := []relationshipSnapshotRelation{
						{"projects", `"key": "` + brokerTestProject + `"`, `"key": "` + privateTestProject + `"`},
						{"issues", allowedIssue, hiddenIssue},
						{"comments", allowedComment, hiddenComment},
						{"messages", allowedMessage, hiddenMessage},
						{"artifacts", allowedDoc, hiddenDoc},
						{"artifact_versions", allowedDoc, hiddenDoc},
						{"asks", allowedAsk, hiddenAsk},
						{"document_blocks", allowedDoc, hiddenDoc},
						{"graph_nodes", allowedIssue, hiddenIssue},
						{"graph_tuples", allowedIssue, hiddenIssue},
					}
					awaitBackgroundWrites(t, rig.served)
					revoke := func(t *testing.T) {
						takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
						seedExec(t, rig.database, "distinct protected words after the revoke",
							`update comments set body = 'Distinct protected words after the revoke' where id = $1::uuid`, hiddenComment)
					}
					hook.afterViewer = func(t *testing.T) {
						if !established {
							revoke(t)
						}
						hook.active.Store(true)
					}
					if copied && family == "references" && !established {
						hook.afterViewer = func(*testing.T) { hook.active.Store(false) }
						rig.served.questionMapHooks = &questionMapReadHooks{beforeCopySnapshot: func() {
							revoke(t)
							hook.active.Store(true)
						}}
					}
					if established {
						hook.establish.Store(true)
						hook.beforeGrant = func(t *testing.T, ctx context.Context, conn *pgx.Conn) {
							establishRelationshipSnapshot(t, ctx, conn)
							revoke(t)
						}
					}
					hook.beforeRead = func(t *testing.T, ctx context.Context, conn *pgx.Conn) {
						assertRelationshipSnapshot(t, ctx, conn, snapshotReader, "", "", true, established, relations)
					}
					hook.armed.Store(true)
					response := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path(hiddenSource), nil, "", ""), snapshotReader))
					hook.active.Store(false)
					rig.served.questionMapHooks = nil
					assertProtectedAbsent := func(label string, answer *httptest.ResponseRecorder) {
						t.Helper()
						body := answer.Body.String()
						if answer.Code == http.StatusNotFound {
							body = strings.ReplaceAll(body, hiddenSource, "")
						}
						for _, secret := range []string{hiddenAsk, hiddenDoc, hiddenIssue, hiddenComment, hiddenMessage,
							"Protected snapshot", "Distinct protected words"} {
							if strings.Contains(body, secret) {
								t.Errorf("%s disclosed protected source content %q: %d %s",
									label, secret, answer.Code, answer.Body.String())
							}
						}
					}
					if !hook.ran.Load() || hook.probes.Load() == 0 || (established && hook.establish.Load()) {
						t.Fatalf("mounted %s did not exercise its scheduled SQL snapshot: %d %s", path(hiddenSource), response.Code, response.Body.String())
					}
					if established {
						if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), hiddenAsk) {
							t.Errorf("established question map lost its granted source: %d %s", response.Code, response.Body.String())
						}
					} else {
						if !copied && response.Code != http.StatusNotFound {
							t.Errorf("revoked question-map source = %d %s, want missing", response.Code, response.Body.String())
						}
						assertProtectedAbsent("revoked question map", response)
					}
					fresh := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path(hiddenSource), nil, "", ""), snapshotReader))
					assertProtectedAbsent("new question-map snapshot", fresh)
					if !copied {
						missing := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path(missingDocument), nil, "", ""), snapshotReader))
						if missing.Code != http.StatusNotFound || decodeBody[refusedAnswer](t, missing).Code != "NOT_FOUND" {
							t.Fatalf("missing question-map source = %d %s, want 404 NOT_FOUND", missing.Code, missing.Body.String())
						}
						asHidden := strings.NewReplacer(missingDocument, hiddenSource)
						for _, difference := range answerDifferences(fresh, missing, asHidden) {
							t.Errorf("new question-map snapshot: %s", difference)
						}
						if !established {
							for _, difference := range answerDifferences(response, missing, asHidden) {
								t.Errorf("revoked question-map snapshot: %s", difference)
							}
						}
					}
					positive := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path(allowedSource), nil, "", ""), snapshotReader))
					if positive.Code != http.StatusOK || !strings.Contains(positive.Body.String(), allowedAsk) {
						t.Errorf("allowed question-map source = %d %s, want seeded question", positive.Code, positive.Body.String())
					}
					owner := rig.asPerson(t, http.MethodGet, path(hiddenSource), nil)
					if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), hiddenAsk) {
						t.Errorf("authorized question-map control = %d %s, want seeded protected question", owner.Code, owner.Body.String())
					}
				})
			}
		}
	}
}

func testRelationshipGraphSnapshots(t *testing.T) {
	for _, route := range []struct {
		name string
		path func(string) string
	}{
		{"v1 person nodes", func(string) string { return "/api/v1/people/alice/nodes" }},
		{"v2 person nodes", func(string) string { return "/api/v2/nodes?person=alice" }},
		{"v1 decisions", func(issue string) string { return "/api/v1/issues/" + issue + "/decisions" }},
		{"v1 spec marks", func(issue string) string { return "/api/v1/issues/" + issue + "/decisions?view=spec-marks" }},
		{"v2 decisions", func(issue string) string { return "/api/v2/issues/" + issue + "/decisions" }},
	} {
		for _, established := range []bool{false, true} {
			t.Run(route.name+"/established="+strconv.FormatBool(established), func(t *testing.T) {
				t.Parallel()
				hook := &relationshipSnapshotTrace{t: t}
				rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
				seedSnapshotReader(t, rig.database)
				allowed := rig.issue(t, brokerTestProject, "Allowed graph snapshot", map[string]any{
					"spec": ":::requirement{#r1}\nAllowed requirement.\n:::\n\n:::decision{#d1 shaped=\"dispatch://BRK-1/spec#b-r1\"}\nAllowed snapshot decision.\n:::\n",
				})
				hidden := rig.issue(t, privateTestProject, "Protected graph snapshot", map[string]any{
					"spec": ":::requirement{#r1}\nProtected requirement.\n:::\n\n:::decision{#d1 shaped=\"dispatch://PRIV-1/spec#b-r1\"}\nProtected snapshot decision.\n:::\n",
				})
				if allowed != brokerTestProject+"-1" || hidden != privateTestProject+"-1" {
					t.Fatalf("fresh project fixture allocated %s and %s, want each project's first issue for its shaped decision", allowed, hidden)
				}
				allowedComment := decodeBody[model.Comment](t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+allowed+"/comments",
					map[string]any{"body": "Allowed graph snapshot comment"})).ID
				hiddenComment := decodeBody[model.Comment](t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+hidden+"/comments",
					map[string]any{"body": "Protected graph snapshot comment"})).ID
				allowedDoc := readDecisionDocument(t, rig.database, allowed, "spec")
				hiddenDoc := readDecisionDocument(t, rig.database, hidden, "spec")
				awaitSettled(t, rig.database, allowedDoc.id, hiddenDoc.id)
				relations := []relationshipSnapshotRelation{
					{"issues", allowed, hidden},
					{"comments", allowedComment, hiddenComment},
					{"artifacts", allowedDoc.id, hiddenDoc.id},
					{"artifact_versions", allowedDoc.id, hiddenDoc.id},
					{"document_blocks", allowedDoc.id, hiddenDoc.id},
					{"graph_nodes", allowed, hidden},
					{"graph_tuples", allowed, hidden},
				}
				awaitBackgroundWrites(t, rig.served)
				revoke := func(t *testing.T) {
					takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
					seedExec(t, rig.database, "a graph row written after revocation",
						`update comments set body = 'Distinct Protected graph snapshot words' where id = $1::uuid`, hiddenComment)
				}
				hook.afterViewer = func(t *testing.T) {
					if !established {
						revoke(t)
					}
					hook.active.Store(true)
				}
				if established {
					hook.establish.Store(true)
					hook.beforeGrant = func(t *testing.T, ctx context.Context, conn *pgx.Conn) {
						establishRelationshipSnapshot(t, ctx, conn)
						revoke(t)
					}
				}
				hook.beforeRead = func(t *testing.T, ctx context.Context, conn *pgx.Conn) {
					assertRelationshipSnapshot(t, ctx, conn, snapshotReader, "", "", true, established, relations)
				}
				hook.armed.Store(true)
				response := rig.serve(withPerson(brokerRequest(t, http.MethodGet, route.path(allowed), nil, "", ""), snapshotReader))
				hook.active.Store(false)
				if !hook.ran.Load() || hook.probes.Load() == 0 || (established && hook.establish.Load()) {
					t.Fatalf("%s did not exercise the scheduled snapshot: %d %s", route.name, response.Code, response.Body.String())
				}
				if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Allowed") {
					t.Errorf("%s lost its seeded allowed answer: %d %s", route.name, response.Code, response.Body.String())
				}
				if !established && (strings.Contains(response.Body.String(), hidden) || strings.Contains(response.Body.String(), hiddenComment) ||
					strings.Contains(response.Body.String(), "Protected") || strings.Contains(response.Body.String(), "Distinct Protected")) {
					t.Errorf("%s disclosed protected graph content: %s", route.name, response.Body.String())
				}
				fresh := rig.serve(withPerson(brokerRequest(t, http.MethodGet, route.path(allowed), nil, "", ""), snapshotReader))
				if fresh.Code != http.StatusOK || strings.Contains(fresh.Body.String(), hiddenComment) || strings.Contains(fresh.Body.String(), "Distinct Protected") {
					t.Errorf("%s's next snapshot retained protected content: %d %s", route.name, fresh.Code, fresh.Body.String())
				}
				owner := rig.asPerson(t, http.MethodGet, route.path(hidden), nil)
				if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), "Protected") {
					t.Errorf("%s authorized control lost seeded content: %d %s", route.name, owner.Code, owner.Body.String())
				}
			})
		}
	}
}

func testPersonPagesCountNoHiddenWriting(t *testing.T) {
	t.Parallel()
	const (
		author     = "dana@example.com"
		hiddenOnly = "erin@example.com"
		nobody     = "nobody@example.com"
	)
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedSnapshotReader(t, rig.database)
	visibleIssue := "/api/v1/issues/" + rig.issue(t, brokerTestProject, "Visible writing", nil)
	hiddenIssue := "/api/v1/issues/" + rig.issue(t, privateTestProject, "Hidden writing", nil)
	rig.makePrivate(t)
	for _, login := range []string{author, hiddenOnly} {
		seedMember(t, rig.database, rig.deps, login, string(model.MemberFull), privateTestProject)
	}
	unprotected := newRLSServer(t, rig.database, false, testServerOptions{})

	type read func(t *testing.T, target string) *httptest.ResponseRecorder
	asOutsider := func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(withPerson(brokerRequest(t, http.MethodGet, target, nil, "", ""), snapshotReader))
	}
	controls := map[string]read{
		"a member of the project": func(t *testing.T, target string) *httptest.ResponseRecorder {
			t.Helper()
			return rig.asPerson(t, http.MethodGet, target, nil)
		},
		"the outsider on the owner's pool": func(t *testing.T, target string) *httptest.ResponseRecorder {
			t.Helper()
			return unprotected.serve(t, withPerson(brokerRequest(t, http.MethodGet, target, nil, "", ""), snapshotReader))
		},
	}
	v1 := func(login, query string) string { return "/api/v1/people/" + login + "/nodes?" + query }
	v2 := func(login, query string) string { return "/api/v2/nodes?person=" + login + "&" + query }
	routes := []struct {
		name          string
		target        func(login, query string) string
		unknownStatus int
	}{
		{"v1", v1, http.StatusNotFound},
		{"v2", v2, http.StatusOK},
	}

	older := commentAs(t, rig.handler, visibleIssue, "An older visible comment", author).ID
	newer := commentAs(t, rig.handler, visibleIssue, "A newer visible comment", author).ID
	windows := []string{"limit=50", "limit=1", "limit=1&offset=1", "limit=2", "limit=2&offset=2"}
	before := map[string]*httptest.ResponseRecorder{}
	for _, route := range routes {
		for _, window := range windows {
			target := route.target(author, window)
			before[target] = asOutsider(t, target)
		}
	}
	hidden := commentAs(t, rig.handler, hiddenIssue, "A hidden comment beside visible ones", author).ID
	only := commentAs(t, rig.handler, hiddenIssue, "A person's one comment, hidden", hiddenOnly).ID

	for _, route := range routes {
		t.Run(route.name+"/the total and the next page leave out a hidden comment", func(t *testing.T) {
			for _, window := range windows {
				target := route.target(author, window)
				for _, difference := range answerDifferences(asOutsider(t, target), before[target], strings.NewReplacer()) {
					t.Errorf("%s with a hidden comment, against the same page before it was written: %s", target, difference)
				}
			}
			// The answer carries no link to a next page: the dashboard asks for one while the offset
			// plus the rows it read is below the total (nextOffsetPage in packages/dispatch/web).
			first, next := route.target(author, "limit=2"), route.target(author, "limit=2&offset=2")
			requirePersonPage(t, "the outsider", first, asOutsider(t, first), author, 2, newer, older)
			for name, control := range controls {
				requirePersonPage(t, name, first, control(t, first), author, 3, hidden, newer)
				requirePersonPage(t, name, next, control(t, next), author, 3, older)
			}
		})
		t.Run(route.name+"/a person with only hidden writing answers as a login nobody has", func(t *testing.T) {
			target := route.target(hiddenOnly, "limit=50")
			unknown := asOutsider(t, route.target(nobody, "limit=50"))
			if unknown.Code != route.unknownStatus {
				t.Fatalf("a login nobody has answers %d %s, want %d", unknown.Code, unknown.Body.String(), route.unknownStatus)
			}
			asHidden := strings.NewReplacer(nobody, hiddenOnly, url.QueryEscape(nobody), url.QueryEscape(hiddenOnly))
			for _, difference := range answerDifferences(asOutsider(t, target), unknown, asHidden) {
				t.Errorf("%s: %s", target, difference)
			}
			for name, control := range controls {
				requirePersonPage(t, name, target, control(t, target), hiddenOnly, 1, only)
			}
		})
	}
	t.Run("v2/a hidden project in the filter answers as a missing one", func(t *testing.T) {
		for _, filter := range []struct {
			query             string
			outsider, control []string
		}{
			{"project=", nil, []string{hidden}},
			{"project=" + brokerTestProject + "&project=", []string{newer, older}, []string{hidden, newer, older}},
		} {
			target, absent := v2(author, filter.query+privateTestProject), v2(author, filter.query+missingProject)
			missing := asOutsider(t, absent)
			requirePersonPage(t, "the outsider", absent, missing, author, len(filter.outsider), filter.outsider...)
			for _, difference := range answerDifferences(asOutsider(t, target), missing, strings.NewReplacer(missingProject, privateTestProject)) {
				t.Errorf("%s: %s", target, difference)
			}
			for name, control := range controls {
				requirePersonPage(t, name, target, control(t, target), author, len(filter.control), filter.control...)
			}
		}
	})
}

func requirePersonPage(t *testing.T, reader, target string, response *httptest.ResponseRecorder, login string, total int, want ...string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Errorf("%s reads %s as %d %s, want 200", reader, target, response.Code, response.Body.String())
		return
	}
	type row struct {
		ID string `json:"id"`
	}
	page := decodeBody[struct {
		Person *string `json:"person"`
		Rows   []row   `json:"rows"`
		Items  []row   `json:"items"`
		Total  int     `json:"total"`
	}](t, response)
	var ids []string
	for _, listed := range append(page.Rows, page.Items...) {
		ids = append(ids, listed.ID)
	}
	if page.Total != total || !slices.Equal(ids, want) {
		t.Errorf("%s reads %s as %v of %d, want %v of %d: %s", reader, target, ids, page.Total, want, total, response.Body.String())
	}
	// Only the v1 answer names the person.
	if page.Person != nil && *page.Person != login {
		t.Errorf("%s reads %s as the page of %q, want %q", reader, target, *page.Person, login)
	}
}

func testPersonPagesNameNoHiddenReasoning(t *testing.T) {
	t.Parallel()
	const (
		author  = "dana@example.com"
		member  = "erin@example.com"
		limited = "frank@example.com"
		secret  = "Secret"
	)
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedSnapshotReader(t, rig.database)
	visibleIssue := rig.issue(t, brokerTestProject, "Visible reasoning", map[string]any{"spec": "# Visible\n"})
	hiddenIssue := rig.issue(t, privateTestProject, "Hidden reasoning", map[string]any{"spec": "# Hidden\n"})
	// A limited member reads an entry of the lens catalogue only once the key fill has reached it.
	if err := rig.database.FillKeys(t.Context(), testServerLogger(t)); err != nil {
		t.Fatal(err)
	}
	rig.makePrivate(t)
	for _, login := range []string{author, member} {
		seedMember(t, rig.database, rig.deps, login, string(model.MemberFull), privateTestProject)
	}
	seedMember(t, rig.database, rig.deps, limited, "restricted", brokerTestProject)
	unprotected := newRLSServer(t, rig.database, false, testServerOptions{})

	type node struct{ kind, title, href string }
	write := func(login, issue, project, words string) map[string]node {
		t.Helper()
		created := func(path string, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+path, body, login)
			requireTaken(t, login+" writes to "+issue+path, response, http.StatusCreated)
			return response
		}
		lens := decodeBody[lensInvoked](t, created("/lenses", map[string]any{
			"on": "dispatch://" + issue + "/spec", "kind": graphstore.LensKindPreMortem,
			"verdict": words + " verdict", "findings": []string{words + " finding"},
		}))
		risk := decodeBody[riskWritten](t, created("/risks", map[string]any{
			"lens": lens.Address, "heading": words + " risk", "early_warning": "A sign", "prevention": "A guard",
		}))
		constraint := decodeBody[constraintRead](t, created("/constraints", map[string]any{
			"standard": words + " standard", "reference": "the service's own target",
		}))
		asked := time.Now()
		run := graphstore.Interaction{
			ID: uuid.NewString(), Author: model.Actor{Kind: "user", ID: login, Proven: true}, Project: project,
			Words: words + " question", At: asked, EndsAt: asked.Add(time.Hour),
		}
		accessWrite(t, rig.database, "record a run of the command bar", func(tx pgx.Tx) error {
			nodes, tuples := graphstore.InteractionFacts(run)
			return graphstore.Write(t.Context(), tx, nodes, tuples)
		})
		href := "/issues/" + issue
		return map[string]node{
			lens.ID:             {graphstore.KindLens, words + " verdict", href},
			lens.Findings[0].ID: {graphstore.KindLensBlock, words + " finding", href},
			risk.ID:             {graphstore.KindRisk, words + " risk", href},
			constraint.ID:       {graphstore.KindConstraint, words + " standard", href},
			run.ID:              {graphstore.KindInteraction, words + " question", ""},
		}
	}
	visible := write(author, visibleIssue, brokerTestProject, "Visible")
	hidden := write(author, hiddenIssue, privateTestProject, secret)
	own := write(limited, visibleIssue, brokerTestProject, "Own")
	every := maps.Clone(visible)
	maps.Copy(every, hidden)
	// A run of the command bar is its author's alone.
	withoutRuns := func(nodes map[string]node) map[string]node {
		kept := maps.Clone(nodes)
		maps.DeleteFunc(kept, func(_ string, held node) bool { return held.kind == graphstore.KindInteraction })
		return kept
	}

	page := func(t *testing.T, handler http.Handler, login, target string) (map[string]node, int, string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
		requireTaken(t, login+" reads "+target, response, http.StatusOK)
		answer := decodeBody[struct {
			Rows  []personNode `json:"rows"`
			Items []personNode `json:"items"`
			Total int          `json:"total"`
		}](t, response)
		nodes := map[string]node{}
		for _, row := range append(answer.Rows, answer.Items...) {
			nodes[row.ID] = node{row.Kind, row.Title, row.Href}
		}
		return nodes, answer.Total, response.Body.String()
	}
	v1, v2 := "/api/v1/people/"+author+"/nodes?", "/api/v2/nodes?person="+author+"&"
	for _, reader := range []struct {
		name           string
		handler        http.Handler
		login          string
		all, inProject map[string]node
		seesProject    bool
	}{
		{"an outsider", rig.handler, snapshotReader, withoutRuns(visible), map[string]node{}, false},
		{"a member of the project", rig.handler, member, withoutRuns(every), withoutRuns(hidden), true},
		{"the author", rig.handler, author, every, hidden, true},
		{"the outsider on the owner's pool", unprotected.handler, snapshotReader, withoutRuns(every), withoutRuns(hidden), true},
	} {
		t.Run(reader.name, func(t *testing.T) {
			for _, read := range []struct {
				target string
				want   map[string]node
			}{
				{v1 + "limit=50", reader.all},
				{v2 + "limit=50", reader.all},
				{v2 + "project=" + privateTestProject, reader.inProject},
			} {
				nodes, total, body := page(t, reader.handler, reader.login, read.target)
				if total != len(read.want) || !maps.Equal(nodes, read.want) {
					t.Errorf("%s answers %v of %d, want %v", read.target, nodes, total, read.want)
				}
				if !reader.seesProject && (strings.Contains(body, secret) || strings.Contains(body, hiddenIssue)) {
					t.Errorf("%s names the hidden issue or its words: %s", read.target, body)
				}
			}
			for _, target := range []string{v1 + "limit=1&offset=1", v2 + "limit=1&offset=1"} {
				if nodes, total, _ := page(t, reader.handler, reader.login, target); len(nodes) != 1 || total != len(reader.all) {
					t.Errorf("%s answers %d rows of %d, want 1 of %d", target, len(nodes), total, len(reader.all))
				}
			}
		})
	}
	// The link from a node to the person who wrote it belongs to that person too, which a limited member may not read.
	t.Run("a limited member", func(t *testing.T) {
		requireTaken(t, "read the person's page", dispatchRequest(t, rig.handler, http.MethodGet, v1+"limit=50", nil, limited), http.StatusNotFound)
		for _, target := range []string{v2 + "limit=50", v2 + "project=" + privateTestProject} {
			if nodes, total, _ := page(t, rig.handler, limited, target); len(nodes) != 0 || total != 0 {
				t.Errorf("%s answers %v of %d, want none", target, nodes, total)
			}
		}
	})
	t.Run("a limited member's own page", func(t *testing.T) {
		for _, target := range []string{
			"/api/v1/people/" + limited + "/nodes?limit=50", "/api/v2/nodes?limit=50&person=" + limited,
			"/api/v2/nodes?limit=50&person=" + limited + "&project=" + brokerTestProject,
		} {
			if nodes, total, _ := page(t, rig.handler, limited, target); total != len(own) || !maps.Equal(nodes, own) {
				t.Errorf("%s answers %v of %d, want %v", target, nodes, total, own)
			}
		}
	})
}

func testRelationshipRankEstablishedSnapshots(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		for _, project := range []bool{false, true} {
			t.Run(version+"/project="+strconv.FormatBool(project), func(t *testing.T) {
				t.Parallel()
				hook := &relationshipSnapshotTrace{t: t}
				rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
				seedSnapshotReader(t, rig.database)
				blocked := rig.issue(t, brokerTestProject, "Allowed established rank", nil)
				lender := rig.issue(t, privateTestProject, "Protected established lender", map[string]any{"blocked_by": []string{blocked}})
				setBoardRank(t, rig.database, blocked, "t")
				setBoardRank(t, rig.database, lender, "a")
				relations := relationshipSnapshotFixtures(t, rig)
				path := "/api/" + version + "/delivery-rank"
				var body any = deliveryRankOrderRequest{Issues: []string{blocked}}
				if project {
					path = "/api/" + version + "/projects/" + brokerTestProject + "/delivery-rank"
					body = deliveryRankRequest{Returned: []string{}, Starting: []string{blocked}}
				}
				awaitBackgroundWrites(t, rig.served)
				hook.afterViewer = func(*testing.T) { hook.active.Store(true) }
				hook.establish.Store(true)
				hook.beforeGrant = func(t *testing.T, ctx context.Context, conn *pgx.Conn) {
					establishRelationshipSnapshot(t, ctx, conn)
					takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
				}
				hook.beforeRead = func(t *testing.T, ctx context.Context, conn *pgx.Conn) {
					assertRelationshipSnapshot(t, ctx, conn, snapshotReader, "", "", true, true, relations)
				}
				hook.armed.Store(true)
				response := rig.serve(withPerson(brokerRequest(t, http.MethodPost, path, body, "", ""), snapshotReader))
				hook.active.Store(false)
				if !hook.ran.Load() || hook.establish.Load() || hook.probes.Load() == 0 {
					t.Fatalf("%s did not establish its snapshot before revocation: %d %s", path, response.Code, response.Body.String())
				}
				if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), lender) {
					t.Errorf("%s's established snapshot lost the granted lender: %d %s", path, response.Code, response.Body.String())
				}
				fresh := rig.serve(withPerson(brokerRequest(t, http.MethodPost, path, body, "", ""), snapshotReader))
				if fresh.Code != http.StatusOK || strings.Contains(fresh.Body.String(), lender) || !strings.Contains(fresh.Body.String(), blocked) {
					t.Errorf("%s's new snapshot retained the revoked lender or lost the allowed issue: %d %s", path, fresh.Code, fresh.Body.String())
				}
			})
		}
	}
}
