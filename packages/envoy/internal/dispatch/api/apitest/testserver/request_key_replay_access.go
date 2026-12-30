//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
