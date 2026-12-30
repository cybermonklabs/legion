//go:build testhooks

package apitest

import (
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func LaterBuildComments(t *testing.T, database *store.Store) {
	t.Helper()
	SeedExec(t, database, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
	SeedExec(t, database, "the later build's broadcast link", `alter table comments add column broadcast_id uuid`)
	SeedExec(t, database, "the later build's index of it", `create index comments_broadcast_position on comments (broadcast_id) where broadcast_id is not null`)
}

func SeedRelease1Comment(t *testing.T, database *store.Store, issue, broadcast *string) string {
	t.Helper()
	id := uuid.NewString()
	SeedExec(t, database, "a later build's post", `
		insert into comments (id, issue_key, author, body, broadcast_id)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'A post of a later build.', $3)
	`, id, issue, broadcast)
	return id
}
