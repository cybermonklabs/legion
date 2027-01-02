//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type AccessFixture struct {
	Handler  http.Handler
	Database *store.Store
	Deps     core.Deps
	Served   *api.ServerForTest
}

func NewAccessFixture(t *testing.T, options TestServerOptions) AccessFixture {
	t.Helper()
	options.Admins = []string{apitest.AccessAdmin}
	handler, database, deps, served := NewRegisteredTestServer(t, options)
	for email, kind := range map[string]string{apitest.AccessOwner: "full", apitest.AccessAdmin: "full", apitest.AccessFull: "full", apitest.AccessRestricted: "restricted"} {
		SeedMember(t, database, deps, email, kind, "")
	}
	return AccessFixture{Handler: handler, Database: database, Deps: deps, Served: served}
}

func (f AccessFixture) Project(t *testing.T, key string) string {
	t.Helper()
	if created := f.Send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": key}, apitest.AccessOwner); created.Code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", key, created.Code, created.Body.String())
	}
	apitest.AccessWrite(t, f.Database, "give "+key+" to its owner", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(context.Background(), tx, f.Deps.Events, key, apitest.AccessOwner, model.Actor{Kind: "user", ID: apitest.AccessOwner})
		return err
	})
	return apitest.CreatedIssue(t, "file "+key+"'s issue", f.Send(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": key, "title": "Work of " + key, "spec": "# Spec\n\nA passage of " + key + "."}, apitest.AccessOwner)).Key
}

func (f AccessFixture) Send(t *testing.T, method, target string, body any, login string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, f.Handler, method, target, body, login)
}

func (f AccessFixture) MakePrivate(t *testing.T, key string) {
	t.Helper()
	apitest.AccessWrite(t, f.Database, "make "+key+" private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, f.Deps.Events, key, model.ProjectPrivate, model.Actor{Kind: "user", ID: apitest.AccessOwner})
		return err
	})
	if record, err := access.ReadProject(context.Background(), f.Database.Pool, key, access.VisibilityArgument(*model.ServerViewer)); err != nil ||
		record.Visibility != model.ProjectPrivate {
		t.Fatalf("%s after the owner made it private reads %+v (%v), want private", key, record, err)
	}
}

// SettleClaims settles every pull request item whose claim a write has marked.
func (f AccessFixture) SettleClaims(t *testing.T) {
	t.Helper()
	if err := f.Database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
}

func (f AccessFixture) MakeRestricted(t *testing.T, email string) {
	t.Helper()
	apitest.AccessWrite(t, f.Database, "make "+email+" restricted", func(tx pgx.Tx) error {
		_, err := access.SetMemberKind(context.Background(), tx, email, model.MemberRestricted)
		return err
	})
	if kind, err := access.MemberKind(context.Background(), f.Database.Pool, email); err != nil || kind != model.MemberRestricted {
		t.Fatalf("%s after the store made them restricted reads %q (%v), want restricted", email, kind, err)
	}
}

func (f AccessFixture) AccessChangers(t *testing.T, key string) []string {
	t.Helper()
	rows, err := f.Database.Pool.Query(context.Background(), `
		select coalesce(actor->>'id', '') from events where type = 'project.access_changed' and project_key = $1 order by id
	`, key)
	if err != nil {
		t.Fatalf("read %s's access changes: %v", key, err)
	}
	changers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s's access changes: %v", key, err)
	}
	return changers
}
