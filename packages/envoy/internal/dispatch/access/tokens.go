package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// TokenScopes reads the scopes that a person's own tokens hold now, by their ids. A token that is gone,
// or that is another person's, has no entry. The route of the request declares
// store.OwnerReadsOwnAnswerTokenScopes.
func TokenScopes(ctx context.Context, q store.Queryer, login string, ids []string) (map[string][]string, error) {
	held := map[string][]string{}
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsOwnAnswerTokenScopes, func(q store.Queryer) error {
		found, err := q.Query(ctx, `
			select id::text, scopes from agent_tokens
			where id = any($1::uuid[]) and user_threads_login(owner) = $2
		`, ids, login)
		if err != nil {
			return err
		}
		var id string
		var scopes []string
		_, err = pgx.ForEachRow(found, []any{&id, &scopes}, func() error {
			held[id] = scopes
			scopes = nil
			return nil
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the scopes of tokens: %w", err)
	}
	return held, nil
}

// TokenNames reads the names of a person's own tokens, by their ids. A token that is gone, or that is
// another person's, has no entry. The route of the request declares
// store.OwnerReadsOwnAgreementTokenNames.
func TokenNames(ctx context.Context, q store.Queryer, login string, ids []string) (map[string]string, error) {
	names := map[string]string{}
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsOwnAgreementTokenNames, func(q store.Queryer) error {
		found, err := q.Query(ctx, `
			select id::text, name from agent_tokens
			where id::text = any($1::text[]) and user_threads_login(owner) = $2
		`, ids, login)
		if err != nil {
			return err
		}
		var id, name string
		_, err = pgx.ForEachRow(found, []any{&id, &name}, func() error {
			names[id] = name
			return nil
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the names of tokens: %w", err)
	}
	return names, nil
}
