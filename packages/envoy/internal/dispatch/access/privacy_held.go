package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadPrivacyHeld answers the revision of project key's newest switch, 0 for a project that has none, whether the
// project is private, and whether the privacy store storeName holds it closed: it has acknowledged the project's
// newest switch, or the project's Legion daemon never signed in, with or without a person, so the store has nothing
// of the project. A key that no project has is not private.
func ReadPrivacyHeld(ctx context.Context, q store.Queryer, key, storeName string) (newest int64, private, held bool, err error) {
	err = q.QueryRow(ctx, `
		select coalesce(newest.revision, 0), p.visibility = 'private',
			exists (select from project_privacy_acks where project_key = p.key and store = $2 and revision = newest.revision)
			or not exists (select from agent_sessions where id = $3) and not exists (select from session_owners where session_id = $3)
		from projects p
		left join lateral (`+NewestSwitchSQL("p.key")+`) newest on true
		where p.key = $1
	`, key, storeName, contracts.LegionDaemonSessionPrefix+key).Scan(&newest, &private, &held)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, false, fmt.Errorf("read whether the store %s holds project %s closed: %w", storeName, key, err)
	}
	return newest, private, held, nil
}
