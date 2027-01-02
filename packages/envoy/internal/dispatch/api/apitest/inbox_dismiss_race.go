//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func AgentThreadDismissal(t *testing.T, database *store.Store, login, rootID string) *time.Time {
	t.Helper()
	var at *time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select max(dismissed_at) from user_threads where login = $1 and thread_id = $2 and agent_session_id is not null
	`, login, rootID).Scan(&at); err != nil {
		t.Fatalf("read %s's dismissal of the agent thread %s: %v", login, rootID, err)
	}
	return at
}

const WriteAgentReplyInsert = `
		insert into comments (direct_session_id, reply_to, answers, author, body, created_at)
		select parent.direct_session_id, coalesce(parent.reply_to, parent.id), parent.id,
		       jsonb_build_object('kind', $2::text, 'id', $3::text), 'Written at ' || $4::text, $4::text::timestamptz
		from comments parent where parent.id = $1
		returning id::text`

func AwaitWaitersBehind(t *testing.T, holder pgx.Tx, want int, what, behind string, answeredEarly func()) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		answeredEarly()
		waiters, err := storetest.LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatalf("count the backends queued behind %s: %v", behind, err)
		}
		return fmt.Sprintf("%d backends queued behind %s", waiters, behind), waiters >= want
	})
}
