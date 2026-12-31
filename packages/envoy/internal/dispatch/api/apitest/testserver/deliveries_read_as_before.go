//go:build testhooks

package testserver

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func AgeAttemptPastTheRoleHolderWait(t *testing.T, database *store.Store, table, column, id string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		update `+table+` set created_at = created_at - make_interval(secs => $2)
		where `+column+` = $1 and attempt = 1
	`, id, (conversations.RoleHolderWaitForTest + time.Minute).Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age attempt 1 of %s past the role holder wait: %v (%d rows)", id, err, tag.RowsAffected())
	}
}
