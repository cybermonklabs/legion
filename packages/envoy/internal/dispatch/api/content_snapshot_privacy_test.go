package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type contentSnapshotProbe struct {
	table, key string
}

var contentSnapshotPolicies = []contentSnapshotProbe{
	{"projects", "key"},
	{"project_access", "project_key"},
	{"project_access_changes", "project_key"},
	{"project_controllers", "project_key"},
	{"project_privacy_preparations", "project_key"},
	{"project_privacy_acks", "project_key"},
	{"project_rank_orders", "project_key"},
	{"project_role_holder_marks", "project_key"},
	{"artifacts", "subject_project"},
	{"artifact_versions", "project_key"},
	{"asks", "project_key"},
	{"comments", "project_key"},
	{"messages", "project_key"},
	{"handoffs", "project_key"},
	{"events", "subject_project"},
	{"legion_settings", "project"},
	{"legion_reads", "project"},
	{"legion_observations", "project"},
	{"legion_current", "project"},
	{"legion_event_cursors", "project"},
	{"legion_event_parts", "project"},
	{"decision_keeps", "project_key"},
	{"design_gates", "project_key"},
	{"design_gate_changes", "project_key"},
	{"design_gate_publications", "project_key"},
	{"core_outage_items", "project"},
	{"core_outage_effects", "project"},
	{"spec_check_results", "project_key"},
	{"spec_check_run_reads", "project_key"},
	{"user_issue_state", "project_key"},
	{"user_threads", "subject_project"},
}

type contentSnapshotCall struct {
	name, method, pattern, target string
	body                          any
	agent                         bool
	plainControl, plainAfterLoss  bool
	beforeSend                    func(t *testing.T)
}

func contentSnapshotCalls(rig *brokerTokenRig, visible projectFixture, handoff, goingRequest string) []contentSnapshotCall {
	var calls []contentSnapshotCall
	add := func(pattern, target string) {
		calls = append(calls, contentSnapshotCall{name: http.MethodGet + " " + pattern, method: http.MethodGet, pattern: pattern, target: target})
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		add(version+"/projects/{key}/controller", version+"/projects/"+visible.key+"/controller")
		add(version+"/projects/{key}/legion/board", version+"/projects/"+visible.key+"/legion/board")
		add(version+"/issues/{key}/decisions", version+"/issues/"+visible.issue+"/decisions")
		add(version+"/issues/{key}/collaborators", version+"/issues/"+visible.issue+"/collaborators")
		add(version+"/issues/{key}/map", version+"/issues/"+visible.issue+"/map")
		add(version+"/agents/{session_id}/messages", version+"/agents/snapshot-visible-session/messages")
		add(version+"/issues", version+"/issues")
	}
	add("/api/v1/inbox", "/api/v1/inbox")
	add("/api/v2/me/inbox", "/api/v2/me/inbox")
	add("/api/v1/me/agreements", "/api/v1/me/agreements")
	add("/api/v1/me/replies", "/api/v1/me/replies?state=inbox")
	add("/api/v2/me/threads", "/api/v2/me/threads?state=inbox")
	add("/api/v1/issues/{key}/legion", "/api/v1/issues/"+visible.issue+"/legion")
	add("/api/v2/issues/{key}", "/api/v2/issues/"+visible.issue+"?include=legion")
	// A reader who sees every project needs no guard of the issue's pull request until one is private.
	calls = append(calls, contentSnapshotCall{name: "GET /api/v1/issues/{key}", method: http.MethodGet, pattern: "/api/v1/issues/{key}", target: "/api/v1/issues/" + visible.issue, plainControl: true})
	add("/api/v1/issues/{key}/results", "/api/v1/issues/"+visible.issue+"/results")
	add("/api/v2/issues/{key}/checks", "/api/v2/issues/"+visible.issue+"/checks")
	add("/api/v2/comments/{id}/body", "/api/v2/comments/"+visible.comment+"/body")
	add("/api/v2/comments/{id}", "/api/v2/comments/"+visible.comment+"?include=blocks")
	add("/api/v2/asks", "/api/v2/asks?project="+visible.key+"&include=thread")
	add("/api/v1/asks/open", "/api/v1/asks/open?project="+visible.key)
	add("/api/v1/issues/{key}/handoffs/bodies", "/api/v1/issues/"+visible.issue+"/handoffs/bodies?ids="+handoff)
	add("/api/v1/projects/{key}/results", "/api/v1/projects/"+visible.key+"/results?commit="+headCommit)
	add("/api/v1/projects/{key}/related", "/api/v1/projects/"+visible.key+"/related?title=Snapshotmarker&text=Snapshotmarker+work")
	add("/api/v2/legion/admission-blocks", "/api/v2/legion/admission-blocks")
	add("/api/v1/search", "/api/v1/search?q=Snapshotmarker")
	add("/api/v1/search/results", "/api/v1/search/results?q=Snapshotmarker")
	add("/api/v2/search-results", "/api/v2/search-results?q=Snapshotmarker")
	add("/api/v1/references/questions", "/api/v1/references/questions?kind=comment&id="+visible.comment)
	add("/api/v2/asks", "/api/v2/asks?source=comment:"+visible.comment)
	calls[len(calls)-1].name += " source"
	add("/api/v2/issues/{key}/tree", "/api/v2/issues/"+visible.issue+"/tree")
	add("/api/v2/projects/{key}/artifacts", "/api/v2/projects/"+visible.key+"/artifacts?include=text,blocks")
	add("/api/v2/issues/{key}/artifacts", "/api/v2/issues/"+visible.issue+"/artifacts?include=text,blocks")
	add("/api/v2/going-requests/{id}/stream", "/api/v2/going-requests/"+goingRequest+"/stream")
	calls = append(calls,
		contentSnapshotCall{name: "POST /api/v2/projects/{key}/related-searches", method: http.MethodPost, pattern: "/api/v2/projects/{key}/related-searches", target: "/api/v2/projects/" + visible.key + "/related-searches", body: map[string]any{"title": "Snapshotmarker", "text": "Snapshotmarker project work", "keywords_only": true}},
		contentSnapshotCall{name: "POST /api/v2/delivery-rank", method: http.MethodPost, pattern: "/api/v2/delivery-rank", target: "/api/v2/delivery-rank", body: deliveryRankOrderRequest{Issues: []string{visible.issue}}},
		contentSnapshotCall{name: "POST /api/v2/projects/{key}/delivery-rank", method: http.MethodPost, pattern: "/api/v2/projects/{key}/delivery-rank", target: "/api/v2/projects/" + visible.key + "/delivery-rank", body: deliveryRankRequest{Returned: []string{}, Starting: []string{visible.issue}}},
		contentSnapshotCall{name: "GET /api/v1/issues/{key}/comments warm", method: http.MethodGet, pattern: "/api/v1/issues/{key}/comments", target: "/api/v1/issues/" + visible.issue + "/comments", plainAfterLoss: true, beforeSend: func(t *testing.T) {
			t.Helper()
			warm := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+visible.issue+"/comments", nil, snapshotReader)
			requireTaken(t, "warm snapshot comment list", warm, http.StatusOK)
			created := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+visible.issue+"/comments", map[string]any{"body": "Snapshot comment list update."})
			requireTaken(t, "mark snapshot comment list update", created, http.StatusCreated)
		}},
	)
	for _, suffix := range []string{"/role-holder-set", "/role-holder-session-set"} {
		path := "/api/v2/issues/" + visible.issue + suffix
		body := map[string]any{"holders": []map[string]string{{"role": "implementer", "session": "snapshot-role-holder"}}, "actor": map[string]string{"kind": "session", "id": legionDaemonSessionOf(visible.issue)}}
		calls = append(calls, contentSnapshotCall{name: "PUT /api/v2/issues/{key}" + suffix + " unchanged", method: http.MethodPut, pattern: "/api/v2/issues/{key}" + suffix, target: path, body: body, agent: true, beforeSend: func(t *testing.T) {
			t.Helper()
			request := brokerRequest(t, http.MethodPut, path, body, "Bearer agent-token", "")
			requireTaken(t, "publish snapshot role holder control", rig.serve(request), http.StatusOK)
		}})
	}
	return calls
}

func contentSnapshotMarkers(t *testing.T, ctx context.Context, q store.Queryer, want []string) {
	t.Helper()
	parts := make([]string, 0, len(contentSnapshotPolicies))
	for _, probe := range contentSnapshotPolicies {
		key := pgx.Identifier{probe.key}.Sanitize()
		parts = append(parts, `select '`+probe.table+`'::text, `+key+`::text from `+pgx.Identifier{probe.table}.Sanitize()+` where `+key+` in ('SNAPA', 'SNAPB') group by `+key)
	}
	rows, err := q.Query(ctx, strings.Join(parts, " union all ")+" order by 1, 2")
	if err != nil {
		t.Errorf("raw snapshot marker read: %v", err)
		return
	}
	defer rows.Close()
	seen := map[string][]string{}
	for rows.Next() {
		var table, project string
		if err := rows.Scan(&table, &project); err != nil {
			t.Errorf("raw snapshot marker scan: %v", err)
			return
		}
		seen[table] = append(seen[table], project)
	}
	if err := rows.Err(); err != nil {
		t.Errorf("raw snapshot marker rows: %v", err)
	}
	for _, probe := range contentSnapshotPolicies {
		if got := seen[probe.table]; !slices.Equal(got, want) {
			t.Errorf("raw snapshot %s markers = %v, want %v", probe.table, got, want)
		}
	}
}

func seedContentSnapshotMetadata(t *testing.T, rig *brokerTokenRig, fixture projectFixture) string {
	t.Helper()
	project := fixture.key
	seedExec(t, rig.database, "snapshot controller marker", `insert into project_controllers (project_key, session) values ($1, $2)`, project, project+"-controller-marker")
	seedExec(t, rig.database, "snapshot rank and role markers", `insert into project_rank_orders (project_key) values ($1) on conflict do nothing`, project)
	seedExec(t, rig.database, "snapshot holder revision marker", `insert into project_role_holder_marks (project_key) values ($1) on conflict do nothing`, project)
	seedExec(t, rig.database, "snapshot privacy preparation marker", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ($1, 1, 'preparing', $2, now())`, project, brokerTestPerson)
	seedExec(t, rig.database, "snapshot privacy acknowledgement marker", `insert into project_privacy_acks (project_key, revision, store, held, acked_at) values ($1, 1, 'archive', 'held', now())`, project)
	accessWrite(t, rig.database, "snapshot access history marker", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, project, brokerTestPerson, model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
	listed := rig.asPerson(t, http.MethodPut, "/api/v2/projects/"+project+"/access/persons/snapshot-listed@example.com", nil)
	requireTaken(t, "snapshot listed access marker", listed, http.StatusOK)
	seedExec(t, rig.database, "snapshot daemon marker", `insert into legion_settings (project, state_url, created_by) values ($1, 'http://snapshot.invalid', '{"kind":"user","id":"alice"}')`, project)
	at := time.Now().UTC().Truncate(time.Microsecond)
	seedLegionObservation(t, rig.database, project, fixture.issue, legion.FieldPhase, `"implementing"`, at)
	seedLegionObservation(t, rig.database, project, legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{"cap":1,"active":[],"waiting":[%q]}`, fixture.issue), at)
	seedLegionRead(t, rig.database, project, at, project+"-daemon-marker")
	seedExec(t, rig.database, "snapshot event cursor marker", `insert into legion_event_cursors (project, state_url) values ($1, 'http://snapshot.invalid') on conflict do nothing`, project)
	seedExec(t, rig.database, "snapshot event part marker", `insert into legion_event_parts (project, first_seq, last_seq, run, state_id, at, bytes, events) values ($1, 1, 1, 'snapshot-run', 'snapshot-state', now(), 2, '[]') on conflict do nothing`, project)
	seedExec(t, rig.database, "snapshot design gate marker", `insert into design_gates (issue, step, artifact_id) values ($1, 'spec', $2) on conflict (issue, step) do update set artifact_id = excluded.artifact_id`, fixture.issue, fixture.document)
	seedExec(t, rig.database, "snapshot gate publication marker", `insert into design_gate_publications (issue, published_at) values ($1, now()) on conflict (issue) do nothing`, fixture.issue)
	seedExec(t, rig.database, "snapshot gate change marker", `insert into design_gate_changes (issue) values ($1)`, fixture.issue)
	seedExec(t, rig.database, "snapshot outage marker", `insert into core_outage_items (project, item, assignee, dispatch_issue) values ($1, 1, $2, $3)`, project, snapshotReader, fixture.issue)
	seedExec(t, rig.database, "snapshot outage effect marker", `insert into core_outage_effects (project, item, effect, operation) values ($1, 1, 1, 'join')`, project)
	seedExec(t, rig.database, "snapshot spec result marker", `insert into spec_check_results (project_key, repository, check_id, commit_sha, procedure_digest, job, leg, check_run_id, run_id, attempt, verdict, attestation, session) values ($1, 'example/snapshot', 'k1', $2, 'digest', 'spec', 'leg', 1, 1, 1, 'pass', '{}', $3)`, project, headCommit, project+"-snapshot-writer")
	seedExec(t, rig.database, "snapshot spec run receipt marker", `insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, results) values ($1, 1, 1, $2, '.github/workflows/ci.yml', 'push', $3, 'recorded', 1)`, "example/"+strings.ToLower(project), project, headCommit)
	seedExec(t, rig.database, "snapshot decision keep marker", `insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by) values ($1::uuid, 'd1', repeat('a', 64), 1, $2) on conflict do nothing`, fixture.document, brokerTestPerson)
	marked := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/issues/"+fixture.issue+"/state", map[string]any{"pinned": true, "last_read_seq": 1}, snapshotReader)
	requireTaken(t, "snapshot issue mark", marked, http.StatusOK)
	seedExec(t, rig.database, "snapshot thread marker", `insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through) values ($1, $2::uuid, 'comment', $3, $4, now()) on conflict (login, thread_id) do nothing`, snapshotReader, fixture.comment, project, fixture.issue)
	var handoff string
	if err := rig.database.Pool.QueryRow(t.Context(), `insert into handoffs (issue_key, phase, version, body, author) values ($1, 'plan', 1, $2, '{"kind":"session","id":"snapshot-writer"}') returning id::text`, fixture.issue, `{"summary":"`+project+`-handoff-marker"}`).Scan(&handoff); err != nil {
		t.Fatal(err)
	}
	return handoff
}

func TestEveryContentSnapshotInstallsItsOwnViewer(t *testing.T) {
	hook := &contentSnapshotTrace{}
	rig := newBrokerTokenRigOn(t, testServerOptions{tracer: hook})
	seedSnapshotReader(t, rig.database)
	visible := seedProject(t, rig, "SNAPA", "Snapshotmarker authorized")
	revoked := seedProject(t, rig, "SNAPB", "Snapshotmarker revoked")
	handoff := seedContentSnapshotMetadata(t, rig, visible)
	seedContentSnapshotMetadata(t, rig, revoked)
	for _, fixture := range []projectFixture{visible, revoked} {
		uploadDocument(t, rig.handler, "/api/v1/issues/"+fixture.issue, "choices.md", keptDocument)
		createProjectDocument(t, rig.handler, fixture.key, "second.md", "# Snapshotmarker second project document")
	}
	seedExec(t, rig.database, "snapshot visible session", `insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys) values ('snapshot-visible-session', 'SNAPA', true, $1, array['SNAPA'])`, snapshotReader)
	goingReq, err := rig.served.recordGoingRequest(store.WithSystemWork(t.Context()), model.Actor{Kind: "user", ID: snapshotReader}, visible.key, "Snapshot going question")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appendGoingEvent(t.Context(), rig.database.Pool, goingReq.ID, going.Text("Snapshot going answer")); err != nil {
		t.Fatal(err)
	}
	if _, err := endGoingRun(t.Context(), rig.database.Pool, goingReq.ID, going.End(2, 1)); err != nil {
		t.Fatal(err)
	}
	awaitSettledDocuments(t, rig.database)
	awaitBackgroundWrites(t, rig.served)
	mounted := map[string]apiRoute{}
	for _, route := range rig.served.routes() {
		mounted[route.Method+" "+route.Pattern] = route
	}
	caseRoutes := map[string]bool{}
	for _, call := range contentSnapshotCalls(rig, visible, handoff, goingReq.ID) {
		caseRoutes[call.method+" "+call.pattern] = true
	}
	t.Run("mounted snapshot discovery", func(t *testing.T) {
		world := newDriveWorld(t)
		caller := world.brokerSend("snapshot discovery writer", world.writer)
		for _, route := range world.rig.served.routes() {
			if route.Method != http.MethodGet || !contentSecurityRoute(route) {
				continue
			}
			name := route.Method + " " + route.Pattern
			drive, held := readRowDrives[name]
			if !held {
				drive, held = getWriteDrives[name]
			}
			if !held || drive.target == "" {
				t.Errorf("allocated mounted read %s has no discovery fixture", name)
				continue
			}
			var boundaries atomic.Int64
			request := caller.request(t, world.fill(t, drive.target))
			request = request.WithContext(store.WithRequestViewerObserverForTest(request.Context(), func(_ context.Context, state store.RequestViewerStateForTest) {
				if strings.Contains(state.SQL, "repeatable read") || strings.Contains(state.SQL, "serializable") {
					boundaries.Add(1)
				}
			}))
			response := world.rig.serve(request)
			awaitBackgroundWrites(t, world.rig.served)
			if boundaries.Load() != 0 && !caseRoutes[name] {
				t.Errorf("mounted route %s opened %d protected snapshots but has no raw-RLS revoke case (status %d)", name, boundaries.Load(), response.Code)
			}
		}
	})
	for _, probe := range contentSnapshotPolicies {
		var enabled bool
		var policies int
		if err := rig.database.Pool.QueryRow(t.Context(), `select c.relrowsecurity, (select count(*) from pg_policy p where p.polrelid = c.oid) from pg_class c where c.oid = $1::regclass`, probe.table).Scan(&enabled, &policies); err != nil || !enabled || policies == 0 {
			t.Errorf("fixed snapshot allocation %s lacks active catalog policy: enabled=%t policies=%d (%v)", probe.table, enabled, policies, err)
		}
	}
	makePublic := func() {
		accessWrite(t, rig.database, "restore snapshot control grant", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, revoked.key, model.ProjectPublic, model.Actor{Kind: "user", ID: brokerTestPerson}, nil)
			return err
		})
	}
	for _, call := range contentSnapshotCalls(rig, visible, handoff, goingReq.ID) {
		name := call.method + " " + call.pattern
		route, exists := mounted[name]
		if !exists {
			t.Errorf("fixed snapshot case %s is not mounted", name)
			continue
		}
		if !contentSecurityRoute(route) && call.pattern != "/api/v1/references/questions" {
			t.Errorf("snapshot consumer %s is outside its allocated content owner", name)
			continue
		}
		t.Run(call.name, func(t *testing.T) {
			makePublic()
			if call.beforeSend != nil {
				call.beforeSend(t)
			}
			awaitBackgroundWrites(t, rig.served)
			var boundaries atomic.Int64
			var afterRevoke atomic.Bool
			observe := func(ctx context.Context, state store.RequestViewerStateForTest) {
				if !strings.Contains(state.SQL, "repeatable read") && !strings.Contains(state.SQL, "serializable") {
					return
				}
				if !strings.Contains(state.SQL, "set transaction snapshot") {
					boundaries.Add(1)
				}
				if state.Queryer == nil {
					t.Error("mounted snapshot observer has no same-transaction Queryer")
					return
				}
				want, wantSees := []string{"SNAPA", "SNAPB"}, "*,SNAPA,SNAPB"
				if afterRevoke.Load() {
					want, wantSees = []string{"SNAPA"}, "SNAPA"
				}
				var role, sees, person, session, project, open string
				err := state.Queryer.QueryRow(ctx, `select current_user::text, current_setting('dispatch.viewer_sees'), current_setting('dispatch.viewer_person'), current_setting('dispatch.viewer_session'), current_setting('dispatch.viewer_project'), current_setting('dispatch.viewer_open')`).Scan(&role, &sees, &person, &session, &project, &open)
				wantPerson := snapshotReader
				if call.agent {
					wantPerson = ""
				}
				if err != nil || role != store.RequestRole || sees != wantSees || person != wantPerson || session != "" || project != "" || open != "true" {
					t.Errorf("same snapshot role/settings = %q %q %q %q %q %q (%v), want dispatch_app %q person=%q empty session/project true", role, sees, person, session, project, open, err, wantSees, wantPerson)
				}
				contentSnapshotMarkers(t, ctx, state.Queryer, want)
			}
			send := func() *httptest.ResponseRecorder {
				request := withPerson(brokerRequest(t, call.method, call.target, call.body, "", ""), snapshotReader)
				if call.agent {
					request.Header.Del("X-Dispatch-User")
					request.Header.Set("Authorization", "Bearer agent-token")
				}
				if call.method != http.MethodGet {
					request.Header.Set("Idempotency-Key", fmt.Sprintf("snapshot-%d", hook.reads.Load()))
				}
				request = request.WithContext(store.WithRequestViewerObserverForTest(request.Context(), observe))
				return rig.serve(request)
			}
			before := hook.reads.Load()
			control := send()
			awaitBackgroundWrites(t, rig.served)
			if control.Code != http.StatusOK {
				t.Fatalf("authorized mounted control: %d %s", control.Code, control.Body)
			}
			if count := boundaries.Load(); (count == 0) != call.plainControl || hook.reads.Load()-before != 1+count {
				t.Fatalf("authorized mounted control resolves %d times across %d snapshots, want one ordinary + independent snapshots (none: %t)", hook.reads.Load()-before, count, call.plainControl)
			}
			if call.beforeSend != nil {
				call.beforeSend(t)
				awaitBackgroundWrites(t, rig.served)
			}
			hook.act = func() {
				takeProjectFromTheReader(t, rig.database, rig.deps.Events, revoked.key)
				afterRevoke.Store(true)
			}
			beforeBoundaries := boundaries.Load()
			hook.takeAttempts()
			hook.ran.Store(false)
			hook.armed.Store(true)
			response := send()
			awaitBackgroundWrites(t, rig.served)
			if !hook.ran.Load() {
				t.Fatal("mounted request did not run the ordinary-resolution revoke boundary")
			}
			if response.Code != http.StatusOK {
				t.Errorf("still-authorized mounted request after unrelated revoke: %d %s", response.Code, response.Body)
			}
			if strings.Contains(response.Body.String(), revoked.key) || strings.Contains(response.Body.String(), revoked.issue) {
				t.Errorf("mounted response exposes revoked marker: %s", response.Body)
			}
			if read := boundaries.Load() != beforeBoundaries; read == call.plainAfterLoss {
				t.Errorf("the revoked request read in a protected snapshot: %t, want %t", read, !call.plainAfterLoss)
			}
			requireOneResolutionPerSnapshot(t, &hook.afterTheViewerRead, "the revoked request")
		})
	}
	t.Run("refresh failure aborts before protected reads", func(t *testing.T) {
		var reached atomic.Int64
		request := withPerson(brokerRequest(t, http.MethodGet, "/api/v2/comments/"+visible.comment+"/body", nil, "", ""), snapshotReader)
		request = request.WithContext(store.WithRequestViewerObserverForTest(request.Context(), func(_ context.Context, state store.RequestViewerStateForTest) {
			if strings.Contains(state.SQL, "repeatable read") {
				reached.Add(1)
			}
		}))
		hook.fail.Store(true)
		response := rig.serve(request)
		hook.fail.Store(false)
		if hook.failed.Load() == 0 || reached.Load() != 0 || response.Code < http.StatusInternalServerError {
			t.Errorf("mounted failed refresh: failures=%d protected boundaries=%d response=%d %s, want failed resolve, no protected read and server error", hook.failed.Load(), reached.Load(), response.Code, response.Body)
		}
	})
}

type contentSnapshotTrace struct {
	afterTheViewerRead
	fail   atomic.Bool
	failed atomic.Int64
}

func (h *contentSnapshotTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = h.afterTheViewerRead.TraceQueryStart(ctx, conn, data)
	if h.fail.Load() && isViewerResolve(data.SQL) && conn.PgConn().TxStatus() == 'T' {
		h.failed.Add(1)
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		return ctx
	}
	return ctx
}

func (h *contentSnapshotTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		ctx = h.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL})
	}
	return ctx
}
