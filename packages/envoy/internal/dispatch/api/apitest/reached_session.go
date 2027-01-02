//go:build testhooks

package apitest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SeedReached stores that each of the comments reached session: one sent attempt of it.
func SeedReached(t *testing.T, database *store.Store, session string, comments ...string) {
	t.Helper()
	SeedExec(t, database, "what reached the session "+session, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		select comment, 'session:' || $1::text, 1, 'btw', $1::text, 'sent' from unnest($2::uuid[]) comment`, session, comments)
}
