package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TokenScopes reads the scopes that personal tokens hold now, by their ids. A token that is gone has
// no entry.
func TokenScopes(ctx context.Context, q store.Queryer, ids []string) (map[string][]string, error) {
	found, err := q.Query(ctx, `select id::text, scopes from agent_tokens where id = any($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the scopes of tokens: %w", err)
	}
	held := map[string][]string{}
	var id string
	var scopes []string
	if _, err := pgx.ForEachRow(found, []any{&id, &scopes}, func() error {
		held[id] = scopes
		scopes = nil
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the scopes of tokens: %w", err)
	}
	return held, nil
}
