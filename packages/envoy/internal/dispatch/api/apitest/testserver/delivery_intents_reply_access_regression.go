//go:build testhooks

package testserver

import (
	"testing"
)

func RemoveMessageIntent(t *testing.T, rig *RoleRouteReplies, messageID string) {
	t.Helper()
	tag, err := rig.Database.Pool.Exec(t.Context(), `
		delete from delivery_intents where post_kind = 'comment' and post_id = $1 and attempt = 1
	`, messageID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("remove message attempt 1's intent: rows=%d err=%v", tag.RowsAffected(), err)
	}
}
