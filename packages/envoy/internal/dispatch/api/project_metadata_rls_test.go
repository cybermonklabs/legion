package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestProjectListsFilterRowsAndTotals(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	seedExec(t, f.database, "project list markers", `
		insert into projects (key, name, default_assignee) values
			('ALLOWED', 'visible project marker', $1), ('HIDDEN', 'hidden project marker', $1)`, accessOwner)
	seedExec(t, f.database, "project list rank settings", `insert into project_rank_orders (project_key) values ('ALLOWED'), ('HIDDEN')`)
	seedExec(t, f.database, "limited reader's visible project", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('ALLOWED', 'person', $1, '{"kind":"user","id":"owner@example.com"}')`, accessRestricted)
	for _, path := range []string{"/api/v1/projects", "/api/v2/projects?include=default_assignee", "/api/v1/settings/project-default-assignees"} {
		public := f.send(t, http.MethodGet, path, nil, accessFull)
		requireTaken(t, "all-public project list", public, http.StatusOK)
		if !strings.Contains(public.Body.String(), "ALLOWED") || !strings.Contains(public.Body.String(), "HIDDEN") {
			t.Fatalf("all-public %s omitted a project: %s", path, public.Body)
		}
	}
	f.makePrivate(t, "HIDDEN")
	for _, login := range []string{accessFull, accessRestricted} {
		paths := []string{"/api/v1/projects", "/api/v2/projects?include=default_assignee", "/api/v1/settings/project-default-assignees"}
		if login == accessRestricted {
			paths = paths[:2]
			refused := f.send(t, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, login)
			wantAccess(t, "/api/v1/settings/project-default-assignees as "+login, refused, http.StatusForbidden, apicode.RestrictedMember)
		}
		for _, path := range paths {
			response := f.send(t, http.MethodGet, path, nil, login)
			requireTaken(t, "visible project list as "+login, response, http.StatusOK)
			if !strings.Contains(response.Body.String(), "ALLOWED") || strings.Contains(response.Body.String(), "HIDDEN") || strings.Contains(response.Body.String(), "hidden project marker") {
				t.Errorf("%s as %s did not filter projects: %s", path, login, response.Body)
			}
			if strings.HasPrefix(path, "/api/v2/") {
				listed := decodeBody[page[projectV2]](t, response)
				if listed.Total != 1 || len(listed.Items) != 1 || listed.Items[0].Key != "ALLOWED" {
					t.Errorf("filtered pagination as %s: %+v", login, listed)
				}
			}
		}
<<<<<<< 05a4f6ee
		for path, want := range directories {
			response := f.send(t, http.MethodGet, path, nil, login)
			if login == accessRestricted {
				if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != "RESTRICTED_MEMBER" {
					t.Errorf("%s as limited member = %d %s, want 403 RESTRICTED_MEMBER", path, response.Code, response.Body)
				}
				if strings.Contains(response.Body.String(), accessOwner) || strings.Contains(response.Body.String(), accessFull) {
					t.Errorf("%s as limited member disclosed a person identity: %s", path, response.Body)
				}
				continue
			}
			requireTaken(t, "project-independent directory as "+login, response, http.StatusOK)
			if response.Body.String() != want {
				t.Errorf("%s changed with project visibility: %s; want %s", path, response.Body, want)
			}
		}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		for path, want := range directories {
			response := f.send(t, http.MethodGet, path, nil, login)
			requireTaken(t, "project-independent directory as "+login, response, http.StatusOK)
			if response.Body.String() != want {
				t.Errorf("%s changed with project visibility or member kind: %s; want %s", path, response.Body, want)
			}
		}
=======
>>>>>>> origin/legion/i19-e812
	}
	after := f.send(t, http.MethodGet, "/api/v2/projects?limit=1&offset=1", nil, accessFull)
	requireTaken(t, "offset after the sole visible project", after, http.StatusOK)
	if got := decodeBody[page[projectV2]](t, after); got.Total != 1 || len(got.Items) != 0 {
		t.Fatalf("hidden project changed page boundaries: %s", after.Body)
	}
	owner := f.send(t, http.MethodGet, "/api/v2/projects", nil, accessOwner)
	requireTaken(t, "owner's complete project list", owner, http.StatusOK)
	if got := decodeBody[page[projectV2]](t, owner); got.Total != 2 || len(got.Items) != 2 {
		t.Fatalf("owner lost an authorized project: %s", owner.Body)
	}
}

func TestThePeopleListsAnswerNoLimitedMember(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	const named, name = "jordan.blake@example.com", "Jordan Blake"
	seedExec(t, f.database, "a person with a name", `insert into people (email, name) values ($1, $2)`, named, name)
	f.project(t, "HIDDEN")
	paths := []string{"/api/v1/people", "/api/v1/users", "/api/v2/users"}
	lists := map[string]string{}
	for _, path := range paths {
		public := f.send(t, http.MethodGet, path, nil, accessFull)
		requireTaken(t, path+" while every project is public", public, http.StatusOK)
		lists[path] = public.Body.String()
		for _, email := range []string{accessOwner, accessAdmin, accessFull, accessRestricted, named} {
			if !strings.Contains(lists[path], `"`+email+`"`) {
				t.Errorf("%s as a full member leaves out %s: %s", path, email, lists[path])
			}
		}
	}
	if !strings.Contains(lists["/api/v1/people"], name) {
		t.Errorf("/api/v1/people as a full member leaves out the name: %s", lists["/api/v1/people"])
	}
	f.makePrivate(t, "HIDDEN")
	for _, path := range paths {
		full := f.send(t, http.MethodGet, path, nil, accessFull)
		requireTaken(t, path+" as a full member who does not see a project", full, http.StatusOK)
		if full.Body.String() != lists[path] {
			t.Errorf("%s as a full member changed with a project's visibility: %s; want %s", path, full.Body, lists[path])
		}
		limited := f.send(t, http.MethodGet, path, nil, accessRestricted)
		wantAccess(t, path+" as a limited member", limited, http.StatusForbidden, apicode.RestrictedMember)
		if body := limited.Body.String(); strings.Contains(body, "@") || strings.Contains(body, name) {
			t.Errorf("%s names a person to a limited member: %s", path, body)
		}
	}
}

func TestRestoredProjectMetadataRowsRunUnderDispatchApp(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	seedExec(t, f.database, "restored project metadata markers", `
		insert into projects (key, name, default_assignee) values
			('ALLOWED', 'allowed-marker', $1), ('HIDDEN', 'hidden-marker', $1)`, accessOwner)
	seedExec(t, f.database, "restored project rank and controller markers", `
		insert into project_rank_orders (project_key) values ('ALLOWED'), ('HIDDEN');
		insert into project_controllers (project_key, session)
		values ('ALLOWED', 'allowed-controller-marker'), ('HIDDEN', 'hidden-controller-marker');
		insert into project_role_holder_marks (project_key) values ('ALLOWED'), ('HIDDEN') on conflict do nothing`)
	seedExec(t, f.database, "restored project preparations", `
		insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		values ('ALLOWED', 1, 'preparing', $1, now()), ('HIDDEN', 1, 'preparing', $1, now())`, accessOwner)
	seedExec(t, f.database, "restored project acknowledgement markers", `
		insert into project_privacy_acks (project_key, revision, store, held, acked_at)
		values ('ALLOWED', 1, 'archive', 'held', now()), ('HIDDEN', 1, 'archive', 'held', now())`)
	for _, key := range []string{"ALLOWED", "HIDDEN"} {
		response := f.send(t, http.MethodPut, "/api/v2/projects/"+key+"/access/persons/"+accessRestricted, nil, accessOwner)
		requireTaken(t, "record access marker for "+key, response, http.StatusOK)
	}
	f.makePrivate(t, "HIDDEN")
	requests := storetest.Request(t, f.database)
	for _, c := range []struct {
		name   string
		viewer store.Viewer
		want   []string
	}{
		{"partial", store.Viewer{Open: true, Sees: []string{"ALLOWED"}}, []string{"ALLOWED"}},
		{"authorized", store.Viewer{Open: true, Sees: []string{"ALLOWED", "HIDDEN"}}, []string{"ALLOWED", "HIDDEN"}},
		{"no viewer", store.Viewer{}, []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := store.WithViewer(t.Context(), c.viewer)
			tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var role string
			if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
				t.Fatalf("raw metadata reader role = %q (%v)", role, err)
			}
			for _, table := range []string{"projects", "project_access", "project_access_changes", "project_controllers", "project_privacy_acks", "project_privacy_preparations", "project_rank_orders", "project_role_holder_marks"} {
				key := "project_key"
				if table == "projects" {
					key = "key"
				}
				rows, err := tx.Query(ctx, `select distinct `+pgx.Identifier{key}.Sanitize()+` from `+pgx.Identifier{table}.Sanitize()+` where `+pgx.Identifier{key}.Sanitize()+` in ('ALLOWED', 'HIDDEN') order by 1`)
				if err != nil {
					t.Fatalf("read %s: %v", table, err)
				}
				got, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil || !slices.Equal(got, c.want) {
					t.Errorf("dispatch_app %s as %s = %v (%v), want %v", table, c.name, got, err, c.want)
				}
			}
		})
	}
}

func TestProjectMetadataHiddenTargetsMatchMissingBeforeMalformedKeyedBodies(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	seedExec(t, f.database, "hidden metadata project", `insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'hidden-marker', $1, 'private')`, accessOwner)
	for _, c := range []struct{ method, suffix string }{
		{http.MethodGet, "/access"}, {http.MethodPut, "/access"},
		{http.MethodPut, "/access/persons/not-an-email"}, {http.MethodDelete, "/access/persons/not-an-email"},
		{http.MethodGet, "/controller"}, {http.MethodPut, "/controller"},
		{http.MethodGet, "/privacy-state"}, {http.MethodPut, "/privacy-state/acks/archive"},
		{http.MethodPut, "/default-assignee"},
	} {
		for _, version := range []string{"v1", "v2"} {
			if version == "v2" && c.suffix == "/default-assignee" {
				continue
			}
			t.Run(version+"/"+c.method+c.suffix, func(t *testing.T) {
				send := func(key string) *httptest.ResponseRecorder {
					r := httptest.NewRequest(c.method, "/api/"+version+"/projects/"+key+c.suffix, strings.NewReader(`{`))
					r.Header.Set("X-Dispatch-User", accessFull)
					r.Header.Set("Content-Type", "application/json")
					r.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
					return serveAnswer(t, f.handler, r)
				}
				hidden, missing := send("HIDDEN"), send("ABSENT")
				wantAccess(t, "hidden metadata target", hidden, http.StatusNotFound, apicode.ProjectNotFound)
				if hidden.Code != missing.Code || hidden.Body.String() != strings.ReplaceAll(missing.Body.String(), "ABSENT", "HIDDEN") {
					t.Errorf("hidden and missing differ: %d %s; %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
				}
			})
		}
	}
	for _, key := range []string{"HIDDEN", "ABSENT"} {
		r := httptest.NewRequest(http.MethodPatch, "/api/v2/projects/"+key, strings.NewReader(`{`))
		r.Header.Set("X-Dispatch-User", accessFull)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		wantAccess(t, "hidden or missing project patch", serveAnswer(t, f.handler, r), http.StatusNotFound, apicode.ProjectNotFound)
	}
}

func TestControllerSnapshotConsumesItsBoundaryViewerExactlyOnce(t *testing.T) {
	t.Parallel()
	hook := &afterTheViewerRead{}
	rig := newControllerAPIRig(t, testServerOptions{tracer: hook})
	seedSnapshotReader(t, rig.database)
	rig.publishRevision(t, brokerTestProject, new("controller-before-revoke"), 1)
	awaitBackgroundWrites(t, rig.served)
	hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, brokerTestProject) }
	before, snapshots := hook.reads.Load(), hook.snapshots.Load()
	hook.armed.Store(true)
	response := dispatchRequest(t, rig.handler, http.MethodGet, controllerAPIPath(brokerTestProject), nil, snapshotReader)
	wantAccess(t, "controller reader revoked before snapshot", response, http.StatusNotFound, apicode.ProjectNotFound)
	if !hook.ran.Load() || hook.reads.Load()-before != 2 || hook.snapshots.Load()-snapshots != 1 {
		t.Fatalf("controller revoke read %d grants across %d snapshots, revoke ran=%t; want ordinary + one boundary", hook.reads.Load()-before, hook.snapshots.Load()-snapshots, hook.ran.Load())
	}
	request := withPerson(brokerRequest(t, http.MethodGet, controllerAPIPath(brokerTestProject), nil, "", ""), brokerTestPerson)
	actor, _, err := rig.served.optionalActor(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withRequestViewer(rig.served.requestContext(t.Context()), actor)
	if _, err := rig.served.requestViewer(ctx); err != nil {
		t.Fatal(err)
	}
	before = hook.reads.Load()
	tx, err := rig.served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for range 2 {
		var viewer model.Viewer
		ctx, viewer, err = snapshotViewerOf(ctx, tx)
		if err != nil || !slices.Contains(viewer.Sees, brokerTestProject) {
			t.Fatalf("boundary viewer: %+v (%v)", viewer, err)
		}
	}
	if reads := hook.reads.Load() - before; reads != 1 {
		t.Fatalf("consuming one snapshot resolved grants %d times, want 1", reads)
	}
	state, err := readProjectController(ctx, tx, brokerTestProject)
	if err != nil || state.Session == nil || *state.Session != "controller-before-revoke" {
		t.Fatalf("authorized stored controller: %+v (%v)", state, err)
	}
	if _, err := access.Resolve(ctx, tx, actor); err != nil {
		t.Fatal(err)
	}
	if reads := hook.reads.Load() - before; reads != 2 {
		t.Fatalf("duplicate-resolution control counted %d reads, want 2", reads)
	}
}
