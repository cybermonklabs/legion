package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	everyProjectMessage = "7c1d0f52-6b0e-4c55-9a41-2d1f8f0a1001"
	ownProjectMessage   = "7c1d0f52-6b0e-4c55-9a41-2d1f8f0a1002"
	everyProjectKey     = "needs-every-project"
	everyProjectSees    = "*," + brokerTestProject + "," + privateTestProject
)

func newEveryProjectRig(t *testing.T) *privateProjectRig {
	t.Helper()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedSnapshotReader(t, rig.database)
	takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
	seedExec(t, rig.database, "a message that needs every project beside one that needs its own", `
		insert into messages (id, target, author, body, copied_project_keys) values
			($1::uuid, 'person:alice', jsonb_build_object('kind', 'user', 'id', 'alice', 'project', $3::text), 'Needs every project.', array[$3::text, '*']),
			($2::uuid, 'person:alice', jsonb_build_object('kind', 'user', 'id', 'alice', 'project', $3::text), 'Needs its own project.', array[$3::text])
	`, everyProjectMessage, ownProjectMessage, brokerTestProject)
	var marked, own []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select
		(select target_project_keys from messages where id = $1::uuid),
		(select target_project_keys from messages where id = $2::uuid)`, everyProjectMessage, ownProjectMessage).Scan(&marked, &own); err != nil {
		t.Fatal(err)
	}
	slices.Sort(marked)
	if !slices.Equal(marked, []string{"*", brokerTestProject}) || !slices.Equal(own, []string{brokerTestProject}) {
		t.Fatalf("fixture targets = %v and %v, want the reserved key beside %s, and %s alone", marked, own, brokerTestProject, brokerTestProject)
	}
	return rig
}

func scopedSnapshotReader(project string) model.Actor {
	return model.Actor{
		Kind: "session", ID: "every-project-session", Owner: new(snapshotReader), Project: new(project),
		Credential: &model.Credential{Session: "every-project-session", Projects: []string{project}},
	}
}

func requireEveryProjectRead(t *testing.T, ctx context.Context, q store.Queryer, what, settings string, marked bool) {
	t.Helper()
	var role, gotSettings string
	var gotMarked, own bool
	if err := q.QueryRow(ctx, `select current_user::text, current_setting('dispatch.viewer_sees'),
		exists (select from messages where id = $1::uuid), exists (select from messages where id = $2::uuid)`,
		everyProjectMessage, ownProjectMessage).Scan(&role, &gotSettings, &gotMarked, &own); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if role != store.RequestRole || gotSettings != settings || gotMarked != marked || !own {
		t.Errorf("%s ran as %s with viewer_sees %q, reads the row that needs every project %t and its own project's row %t; want %s, %q, %t and true",
			what, role, gotSettings, gotMarked, own, store.RequestRole, settings, marked)
	}
}

func beginEveryProjectSnapshot(t *testing.T, ctx context.Context, pool *store.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	return tx
}

func TestTheRequestSettingsNameTheReservedTargetForAViewerOfEveryProjectAlone(t *testing.T) {
	t.Parallel()
	rig := newEveryProjectRig(t)
	pool := rig.served.deps.Store.Pool
	for _, row := range []struct {
		name     string
		caller   model.Actor
		sees     []string
		settings string
		marked   bool
	}{
		{"a viewer of every project", model.BrowserActor(brokerTestPerson), []string{brokerTestProject, privateTestProject}, everyProjectSees, true},
		{"a full member who misses one project", model.BrowserActor(snapshotReader), []string{brokerTestProject}, brokerTestProject, false},
		{"a token listing the missed project", scopedSnapshotReader(privateTestProject), []string{brokerTestProject}, brokerTestProject, false},
		{"a token listing the reserved key", scopedSnapshotReader("*"), []string{brokerTestProject}, brokerTestProject, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := rig.served.requestContext(withRequestViewer(t.Context(), row.caller))
			viewer, err := rig.served.requestViewer(ctx)
			if err != nil || !slices.Equal(viewer.Sees, row.sees) {
				t.Fatalf("resolved projects = %v, %v, want the real projects %v", viewer.Sees, err, row.sees)
			}
			requireEveryProjectRead(t, ctx, pool, "an ordinary statement", row.settings, row.marked)
			tx := beginEveryProjectSnapshot(t, ctx, pool)
			requireEveryProjectRead(t, ctx, tx, "a repeatable-read snapshot", row.settings, row.marked)
			if snapshot := viewerFrom(store.TransactionContext(tx)); !slices.Equal(snapshot.Sees, row.sees) {
				t.Errorf("the snapshot's projects = %v, want the real projects %v", snapshot.Sees, row.sees)
			}
		})
	}

	t.Run("a mounted read", func(t *testing.T) {
		issue := rig.issue(t, brokerTestProject, "Read on a mounted route", nil)
		for login, settings := range map[string]string{brokerTestPerson: everyProjectSees, snapshotReader: brokerTestProject} {
			var snapshots atomic.Int64
			request := newDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+issue+"/tree?kind=issue", nil, login)
			request = request.WithContext(store.WithRequestViewerObserverForTest(request.Context(), func(ctx context.Context, state store.RequestViewerStateForTest) {
				if !strings.Contains(state.SQL, "repeatable read") {
					return
				}
				snapshots.Add(1)
				requireEveryProjectRead(t, ctx, state.Queryer, "the mounted snapshot of "+login, settings, login == brokerTestPerson)
			}))
			requireTaken(t, "the tree as "+login, rig.serve(request), http.StatusOK)
			awaitBackgroundWrites(t, rig.served)
			if snapshots.Load() == 0 {
				t.Errorf("the tree as %s opened no observed snapshot", login)
			}
		}
	})
}

func TestAWriteHoldNeverGivesTheReservedTarget(t *testing.T) {
	t.Parallel()
	rig := newEveryProjectRig(t)
	pool := rig.served.deps.Store.Pool
	hold := func(listed string) context.Context {
		t.Helper()
		ctx := rig.served.requestContext(withRequestViewer(t.Context(), scopedSnapshotReader(listed)))
		viewer, err := rig.served.requestViewer(ctx)
		if err != nil {
			t.Fatal(err)
		}
		holdListedProject(ctx, viewer, listed)
		return ctx
	}

	t.Run("a hold that completes the project list", func(t *testing.T) {
		ctx := hold(privateTestProject)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		requireEveryProjectRead(t, ctx, tx, "the held write", brokerTestProject+","+privateTestProject, false)
	})
	t.Run("a hold on the reserved key", func(t *testing.T) {
		ctx := hold("*")
		tx, err := pool.Begin(ctx)
		if err != nil {
			return
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		var marked bool
		if err := tx.QueryRow(ctx, `select exists (select from messages where id = $1::uuid)`, everyProjectMessage).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		if marked {
			t.Error("a write whose token lists the reserved key reads the row that needs every project")
		}
	})
}

func TestASnapshotKeepsItsCoverageAndALaterSnapshotResolvesItAgain(t *testing.T) {
	t.Parallel()
	rig := newEveryProjectRig(t)
	pool := rig.served.deps.Store.Pool
	caller := model.BrowserActor(brokerTestPerson)
	sees := []string{brokerTestProject, privateTestProject}
	uncovered := strings.Join(sees, ",")
	ctx := rig.served.requestContext(withRequestViewer(t.Context(), caller))
	opened := beginEveryProjectSnapshot(t, ctx, pool)
	ownerCtx := withRequestViewer(t.Context(), caller)
	established := beginEveryProjectSnapshot(t, ownerCtx, rig.database.Pool)
	var projects int
	if err := established.QueryRow(ownerCtx, `select count(*) from projects`).Scan(&projects); err != nil || projects != len(sees) {
		t.Fatalf("the established snapshot holds %d projects, %v, want %d", projects, err, len(sees))
	}

	seedExec(t, rig.database, "a private project the reader may not see", `
		insert into projects (key, name, default_assignee, owner, visibility) values ('LATER', 'Later', $1, $1, 'private')`, snapshotReader)

	requireEveryProjectRead(t, ctx, opened, "the snapshot opened before the project", everyProjectSees, true)
	_, viewer, err := snapshotViewerOf(ownerCtx, established)
	if err != nil || !slices.Equal(viewer.Sees, sees) {
		t.Fatalf("grants resolved in the established snapshot = %v, %v, want %v", viewer.Sees, err, sees)
	}
	var settings string
	if err := established.QueryRow(ownerCtx, `select current_setting('dispatch.viewer_sees')`).Scan(&settings); err != nil || settings != everyProjectSees {
		t.Errorf("the established snapshot's viewer_sees = %q, %v, want %q", settings, err, everyProjectSees)
	}

	nextCtx := poolguard.ForConcurrentWorker(ctx)
	next := beginEveryProjectSnapshot(t, nextCtx, pool)
	requireEveryProjectRead(t, nextCtx, next, "the snapshot opened after the project", uncovered, false)
	if before, after := listAnswerSight(store.TransactionContext(opened)), listAnswerSight(store.TransactionContext(next)); before == after {
		t.Errorf("an answer read with every project and one read without share the cache identity %q", before)
	}

	laterCtx := withRequestViewer(t.Context(), caller)
	later := beginEveryProjectSnapshot(t, laterCtx, rig.database.Pool)
	if _, err := later.Exec(laterCtx, `select set_config('dispatch.viewer_sees', '*,STALE', true), set_config('dispatch.viewer_person', 'stale', true),
		set_config('dispatch.viewer_session', 'stale', true), set_config('dispatch.viewer_project', 'STALE', true), set_config('dispatch.viewer_open', 'false', true),
		set_config('dispatch.viewer_session_proven', 'true', true)`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := snapshotViewerOf(laterCtx, later); err != nil {
		t.Fatal(err)
	}
	if err := later.QueryRow(laterCtx, `select concat_ws('|', current_setting('dispatch.viewer_sees'), current_setting('dispatch.viewer_person'),
		current_setting('dispatch.viewer_session'), current_setting('dispatch.viewer_project'), current_setting('dispatch.viewer_open'),
		current_setting('dispatch.viewer_session_proven'))`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	if want := uncovered + "|" + brokerTestPerson + "|||true|false"; settings != want {
		t.Errorf("refreshed settings = %q, want every stale one replaced: %q", settings, want)
	}
	requireEveryProjectRead(t, ctx, opened, "the first snapshot after the later ones", everyProjectSees, true)
}

func TestTheVisibilityArgumentsReadersEnforceTheReservedTarget(t *testing.T) {
	t.Parallel()
	rig := newEveryProjectRig(t)
	seedExec(t, rig.database, "a keyed answer whose copied source needs every project", `
		insert into request_keys (login, idempotency_key, request_digest, method, path, recovery, copied_project_keys)
		values ($1, $2, 'digest', 'POST', '/test/every-project', '{}', array['*'])`, brokerTestPerson, everyProjectKey)
	var targets []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select target_project_keys from request_keys where login = $1 and idempotency_key = $2`,
		brokerTestPerson, everyProjectKey).Scan(&targets); err != nil || !slices.Equal(targets, []string{"*"}) {
		t.Fatalf("the keyed answer's targets = %v, %v, want the reserved key", targets, err)
	}
	held := heldRequestKey{login: brokerTestPerson, key: everyProjectKey, method: http.MethodPost, path: "/test/every-project", recovery: json.RawMessage(`{}`)}
	statements := map[string]string{
		"going":  `select coalesce((select ` + access.StoredRowReadable("messages", "m", "$2") + ` from messages m where m.id = $1::uuid), false)`,
		"search": `with q as (select $2::jsonb as viewer) select coalesce((select ` + searchStoredReadable("messages", "m") + ` from messages m where m.id = $1::uuid), false)`,
	}
	for _, row := range []struct {
		name   string
		caller model.Actor
		hold   string
		every  bool
	}{
		{"a viewer of every project", model.BrowserActor(brokerTestPerson), "", true},
		{"a full member who misses one project", model.BrowserActor(snapshotReader), "", false},
		{"a token listing the reserved key", scopedSnapshotReader("*"), "", false},
		{"a write hold that completes the project list", scopedSnapshotReader(privateTestProject), privateTestProject, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := rig.served.requestContext(withRequestViewer(t.Context(), row.caller))
			viewer, err := rig.served.requestViewer(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if row.hold != "" {
				holdListedProject(ctx, viewer, row.hold)
				viewer = viewerFrom(ctx)
				if !slices.Equal(viewer.Sees, []string{brokerTestProject, privateTestProject}) {
					t.Fatalf("the hold's projects = %v, want both", viewer.Sees)
				}
			}
			if slices.Contains(viewer.Sees, "*") {
				t.Errorf("the resolved project list %v names the reserved key", viewer.Sees)
			}
			argument := access.VisibilityArgument(viewer)
			for name, statement := range statements {
				for message, want := range map[string]bool{everyProjectMessage: row.every, ownProjectMessage: true} {
					var readable bool
					if err := rig.database.Pool.QueryRow(t.Context(), statement, message, argument).Scan(&readable); err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					if readable != want {
						t.Errorf("%s reads message %s = %t, want %t", name, message, readable, want)
					}
				}
			}
			request := newDispatchRequest(t, http.MethodPost, "/test/every-project", nil, brokerTestPerson).WithContext(ctx)
			visible, err := rig.served.keyedAnswerVisible(request, held, viewer)
			if err != nil || visible != row.every {
				t.Errorf("the keyed answer is visible = %t, %v, want %t", visible, err, row.every)
			}
		})
	}
}

func TestNoTokenListsTheReservedTarget(t *testing.T) {
	t.Parallel()
	rig := newEveryProjectRig(t)
	forged := rig.asPerson(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "forged", "projects": []string{"*"}})
	if code, _ := refusalOf(t, forged); forged.Code != http.StatusBadRequest || code != "TOKEN_PROJECTS_INPUT" {
		t.Errorf("a viewer of every project minting a token for the reserved key: %d %s, want 400 TOKEN_PROJECTS_INPUT", forged.Code, forged.Body.String())
	}
	minted := rig.asPerson(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "scoped", "projects": []string{privateTestProject, brokerTestProject}})
	requireTaken(t, "mint a token for the real projects", minted, http.StatusCreated)
	token := decodeBody[createAgentTokenResponse](t, minted)
	if !slices.Equal(token.Projects, []string{brokerTestProject, privateTestProject}) {
		t.Errorf("the minted token lists %v, want its real projects", token.Projects)
	}
	who := agentRequest(t, rig.handler, http.MethodGet, "/api/v1/whoami", nil, token.Token)
	requireTaken(t, "the token's whoami", who, http.StatusOK)
	if strings.Contains(who.Body.String(), `"*"`) {
		t.Errorf("whoami names the reserved key: %s", who.Body.String())
	}
	const everyProjectToken = "a-token-naming-the-reserved-key"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Projects = []string{"*"}
	rig.broker.Says(everyProjectToken, answer)
	if refused := rig.send(t, everyProjectToken, http.MethodGet, "/api/v1/projects", nil); refused.Code < http.StatusBadRequest {
		t.Errorf("a broker token naming the reserved key was served: %d %s", refused.Code, refused.Body.String())
	}
}
