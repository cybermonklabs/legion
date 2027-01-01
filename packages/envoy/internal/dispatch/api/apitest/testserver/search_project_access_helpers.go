//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func SeedMember(t testing.TB, database *store.Store, deps core.Deps, email, kind, project string) {
	t.Helper()
	apitest.SeedExec(t, database, "member "+email, `insert into people (email, member_kind) values ($1, $2)
		on conflict (email) do update set member_kind = excluded.member_kind`, email, kind)
	if project == "" {
		return
	}
	ctx := context.Background()
	apitest.AccessWrite(t, database, "name "+email+" on "+project+"'s access list", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(ctx, tx, deps.Events, project, access.PrincipalPerson, email, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

func MakeProjectPrivate(t testing.TB, database *store.Store, deps core.Deps, project string) {
	t.Helper()
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, database, "make "+project+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(context.Background(), tx, deps.Events, project, "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(context.Background(), tx, deps.Events, project, model.ProjectPrivate, by)
		return err
	})
}
