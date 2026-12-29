package api

import (
	"context"
	"errors"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requireDeliverySettingsSightPositive(t *testing.T, route apiRoute) {
	t.Helper()
	if route.Method != http.MethodGet || (route.Pattern != "/api/v1/settings/delivery" && route.Pattern != "/api/v2/settings/delivery") {
		t.Fatalf("delivery settings positive received %s %s, want an actual delivery settings GET mount", route.Method, route.Pattern)
	}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	if !served.deps.Store.Pool.IsRequest() {
		t.Fatal("the isolated positive server does not run its routes on a request pool")
	}
	routes := served.routes()
	index := slices.IndexFunc(routes, func(mounted apiRoute) bool {
		return mounted.Method == route.Method && mounted.Pattern == route.Pattern
	})
	if index < 0 {
		t.Fatalf("the isolated server does not mount %s %s", route.Method, route.Pattern)
	}
	route = routes[index]
	if !slices.Equal(route.OwnerRules, []store.OwnerRule{delivery.OwnerReadsDeliverySettings}) {
		t.Fatalf("%s %s declares owner rules %v, want only the delivery settings read", route.Method, route.Pattern, route.OwnerRules)
	}
	seedOwnerDeliveryProjects(t, database, deps)
	seedMember(t, database, deps, sightRestricted, "restricted", "PUB")
	storetest.TurnRowSecurityOn(t, database)
	seedExec(t, database, "complete safe delivery settings", `
		insert into delivery_settings (
			singleton, deploy_repo, deploy_workflow_path, production_job_names, production_apply_step_name,
			pr_checks_workflow_path, population_authors, excluded_repos,
			staging_e2e_job_name, staging_apply_job_name, pr_checks_rollup_job_name,
			last_event_at, last_reconcile_at, last_error, updated_by, updated_at
		) values (
			true, 'example/settings-production', '.github/workflows/settings-deploy.yml',
			array['settings-release / publish', 'settings-release / verify'], 'Apply settings production',
			'.github/workflows/settings-checks.yml', array['settings-author-one', 'settings-author-two'],
			array['example/settings-archive', 'example/settings-sandbox'],
			'settings-staging / end-to-end', 'settings-staging / apply', 'settings-checks / rollup',
			'2026-12-20T01:02:03Z'::timestamptz, '2026-12-21T04:05:06Z'::timestamptz,
			'Settings reconcile is waiting for its next scheduled pass.',
			'{"kind":"system","id":"settings-positive-writer"}'::jsonb,
			'2026-12-22T07:08:09Z'::timestamptz
		)`)
	const expected = `{
		"deploy_repo": "example/settings-production",
		"deploy_workflow_path": ".github/workflows/settings-deploy.yml",
		"production_job_names": ["settings-release / publish", "settings-release / verify"],
		"production_apply_step_name": "Apply settings production",
		"pr_checks_workflow_path": ".github/workflows/settings-checks.yml",
		"population_authors": ["settings-author-one", "settings-author-two"],
		"excluded_repos": ["example/settings-archive", "example/settings-sandbox"],
		"staging_e2e_job_name": "settings-staging / end-to-end",
		"staging_apply_job_name": "settings-staging / apply",
		"pr_checks_rollup_job_name": "settings-checks / rollup",
		"last_event_at": "2026-12-20T01:02:03Z",
		"last_reconcile_at": "2026-12-21T04:05:06Z",
		"last_error": "Settings reconcile is waiting for its next scheduled pass.",
		"updated_by": {"kind": "system", "id": "settings-positive-writer"},
		"updated_at": "2026-12-22T07:08:09Z"
	}`
	ownerReads := relationshipDeclaredOwnerReads(t, database)
	readers := []struct {
		name, login string
		full        bool
		control     bool
	}{
		{name: "full-outsider", login: "bob", full: true},
		{name: "admitted-limited", login: sightRestricted},
		{name: "full-control", login: "alice", full: true, control: true},
	}
	settingsReadSQL := "select " + delivery.SettingsColumns + " from delivery_settings where singleton"
	for _, private := range []bool{false, true} {
		phase := "public-projects"
		if private {
			phase = "unrelated-private-project"
		}
		t.Run(phase, func(t *testing.T) {
			hideOwnerDeliveryProject(t, database, deps, private)
			for _, reader := range readers {
				t.Run(reader.name, func(t *testing.T) {
					observation := &relationshipSQLObservation{}
					var requestContext context.Context
					request := newDispatchRequest(t, route.Method, route.Pattern, nil, reader.login)
					request = request.WithContext(store.WithRequestViewerObserverForTest(request.Context(), func(ctx context.Context, state store.RequestViewerStateForTest) {
						observation.observe(ctx, state)
						if state.SQL == settingsReadSQL {
							observation.mu.Lock()
							requestContext = ctx
							observation.mu.Unlock()
						}
					}))
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					if !reader.full {
						if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != "RESTRICTED_MEMBER" {
							t.Fatalf("%s %s as limited member %s = %d %s, want 403 RESTRICTED_MEMBER", route.Method, route.Pattern, reader.login, response.Code, response.Body.String())
						}
						return
					}
					wantStatus(t, "complete delivery settings as "+reader.login, response, http.StatusOK)
					want := expected
					if private && !reader.control {
						// The time and the words of a reconcile can tell of a repository that the reader does not see.
						want = strings.NewReplacer(`"2026-12-20T01:02:03Z"`, `null`,
							`Settings reconcile is waiting for its next scheduled pass.`, scopedDeliveryFreshnessError).Replace(expected)
					}
					if !sameJSON(t, response.Body.Bytes(), []byte(want)) {
						t.Fatalf("%s %s as %s returned %s, want the complete literal settings %s", route.Method, route.Pattern, reader.login, response.Body.String(), want)
					}
					observation.mu.Lock()
					ctx := requestContext
					observation.mu.Unlock()
					if ctx == nil {
						t.Fatal("the mounted settings read produced no observed request SQL")
					}
					ctx = store.WithRequestViewerObserverForTest(ctx, nil)
					// The table's owner can read it, so the refusal also shows that the settings read gave the request role back.
					requireClosedToPool := func() {
						t.Helper()
						if err := pgx.BeginFunc(ctx, served.deps.Store.Pool, func(tx pgx.Tx) error {
							requireClosedToRequest(t, ctx, tx, "delivery_settings")
							return nil
						}); err != nil {
							t.Fatalf("read the settings table as %s: %v", reader.login, err)
						}
					}
					requireClosedToPool()
					tx, err := served.deps.Store.Pool.Begin(ctx)
					expectedProjects := "PUB"
					if reader.full && (!private || reader.control) {
						expectedProjects = "*,PRIV,PUB"
					}
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(context.WithoutCancel(ctx))
					assertSnapshotSettings(t, ctx, tx, expectedProjects, reader.login, "", "", reader.full)
					requireClosedToRequest(t, ctx, tx, "delivery_settings")
					undeclared := store.WithOwnerRules(ctx, route.Method+" "+route.Pattern, nil)
					if _, err := delivery.GetSettings(expectRuleRefusal(t, undeclared, delivery.OwnerReadsDeliverySettings), tx); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
						t.Fatalf("undeclared settings read = %v, want ErrOwnerRuleNotDeclared", err)
					}
					called := false
					if err := store.AsOwner(expectRuleRefusal(t, ctx, delivery.OwnerWritesDeliverySettings), tx, delivery.OwnerWritesDeliverySettings, func(pgx.Tx) error {
						called = true
						return nil
					}); !errors.Is(err, store.ErrOwnerRuleNotDeclared) || called {
						t.Fatalf("settings GET's owner-write rule = %v, callback called=%t, want refusal before the callback", err, called)
					}
					settings, err := delivery.GetSettings(ctx, tx)
					if err != nil || settings.DeployRepo != "example/settings-production" {
						t.Fatalf("declared settings read = %+v (%v), want the seeded settings", settings, err)
					}
					requireClosedToRequest(t, ctx, tx, "delivery_settings")
					assertSnapshotSettings(t, ctx, tx, expectedProjects, reader.login, "", "", reader.full)
					if err := tx.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					requireClosedToPool()
					observation.requireDeclared(t, route, ownerReads, reader.login, false)
				})
			}
		})
	}
	t.Run("missing-settings-control", func(t *testing.T) {
		seedExec(t, database, "remove only the isolated positive settings", `delete from delivery_settings where singleton`)
		for _, reader := range readers {
			response := dispatchRequest(t, handler, route.Method, route.Pattern, nil, reader.login)
			if !reader.full {
				if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != "RESTRICTED_MEMBER" {
					t.Fatalf("missing settings as limited member %s = %d %s, want 403 RESTRICTED_MEMBER", reader.login, response.Code, response.Body.String())
				}
				continue
			}
			wantStatus(t, "missing settings as "+reader.login, response, http.StatusOK)
			if !sameJSON(t, response.Body.Bytes(), []byte("null")) {
				t.Fatalf("missing settings as %s = %s, want null", reader.login, response.Body.String())
			}
			if sameJSON(t, response.Body.Bytes(), []byte(expected)) {
				t.Fatalf("the positive settings oracle accepted an unconfigured mounted answer as %s", reader.login)
			}
		}
	})
}

func TestDeliverySettingsSightPositiveUsesBothMountedVersions(t *testing.T) {
	t.Parallel()
	mounts := 0
	for _, route := range (&server{}).routes() {
		if route.Method != http.MethodGet || !strings.HasSuffix(route.Pattern, "/settings/delivery") {
			continue
		}
		mounts++
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			requireDeliverySettingsSightPositive(t, route)
		})
	}
	if mounts != 2 {
		t.Fatalf("the canonical mounted table contains %d delivery settings GET mounts, want both API versions", mounts)
	}
}
