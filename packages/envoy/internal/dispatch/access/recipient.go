package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecipientAccessRequired reports whether the deployment currently has a project that is private or
// being made private, or a restricted member, without caching.
func RecipientAccessRequired(ctx context.Context, q store.Queryer) (bool, error) {
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select public.dispatch_privacy_active()
				or exists (select 1 from public.people where member_kind is distinct from 'full')
		`).Scan(&required)
	})
	return required, err
}

// SessionsOfAnotherPerson is the part of sessions that SessionOfAnotherPerson is true of, read in one statement.
func SessionsOfAnotherPerson(ctx context.Context, q store.Queryer, sessions []string, login string) ([]string, error) {
	var others []string
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `select asked.id from unnest($1::text[]) asked(id) where `+SessionOfAnotherPersonSQL("asked.id", "$2::text"), sessions, login)
		if err != nil {
			return err
		}
		others, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read whose sessions %q are: %w", sessions, err)
	}
	return others, nil
}
