//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func RemoveMessageIntent(t *testing.T, rig *RoleRouteReplies, messageID string) {
	t.Helper()
	tag, err := rig.Database.Pool.Exec(t.Context(), storetest.LeaveTheQueueSQL+`where comment_id = $1 and attempt = 1`, messageID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("remove message attempt 1's intent: rows=%d err=%v", tag.RowsAffected(), err)
	}
}
