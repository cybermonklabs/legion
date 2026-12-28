package access

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func noWaitRestriction(context.Context, pgx.Tx) error { return nil }

func TestRestrictionSettersRequireGuardBeforeFirstMutationLock(t *testing.T) {
	refused := errors.New("the privacy answer could not be stored")
	for _, mutation := range []struct {
		name  string
		write func(context.Context, pgx.Tx, func(context.Context, pgx.Tx) error) error
	}{
		{"visibility", func(ctx context.Context, tx pgx.Tx, guard func(context.Context, pgx.Tx) error) error {
			_, _, err := SetVisibility(ctx, tx, events.NewBroker(), "PUB", model.ProjectPrivate, model.BrowserActor(olga), guard)
			return err
		}},
		{"membership", func(ctx context.Context, tx pgx.Tx, guard func(context.Context, pgx.Tx) error) error {
			_, err := SetMemberKind(ctx, tx, alice, model.MemberRestricted, guard)
			return err
		}},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			db := seedAccess(t)
			for _, guarded := range []bool{false, true} {
				tx, err := db.Pool.Begin(t.Context())
				require.NoError(t, err)
				var guard func(context.Context, pgx.Tx) error
				called := false
				if guarded {
					guard = func(ctx context.Context, held pgx.Tx) error {
						called = true
						require.Same(t, tx, held)
						var locked bool
						err := held.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = pg_backend_pid() and locktype in ('advisory', 'transactionid', 'tuple'))`).Scan(&locked)
						require.NoError(t, err)
						require.False(t, locked, "the guard must run before mutation locks")
						return refused
					}
				}
				err = mutation.write(t.Context(), tx, guard)
				require.Error(t, err)
				if guarded {
					require.True(t, called)
					require.ErrorIs(t, err, refused)
				}
				require.NoError(t, tx.Commit(t.Context()))
				var visibility, kind string
				require.NoError(t, db.Pool.QueryRow(t.Context(), `select visibility from projects where key = 'PUB'`).Scan(&visibility))
				require.NoError(t, db.Pool.QueryRow(t.Context(), `select member_kind from people where email = $1`, alice).Scan(&kind))
				require.Equal(t, "public", visibility)
				require.Equal(t, "full", kind)
			}
		})
	}
}
