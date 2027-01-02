//go:build testhooks

package testserver

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (r *CheckStatesRig) StoredExpiry(t *testing.T, number int) time.Time {
	t.Helper()
	var at time.Time
	if err := r.Database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads where repo = $1 and number = $2`,
		apitest.CiJobRepository, number).Scan(&at); err != nil {
		t.Fatalf("read the expiry of #%d: %v", number, err)
	}
	return at
}

func (r *CheckStatesRig) ExpireKey(t *testing.T, owner, repo string, number int, sha string) {
	t.Helper()
	r.Listener.Expire(owner, repo, number, sha)
	r.Exec(t, `update check_states_owed set due_at = now() where issue_key = $1 and due_at > now()`, r.Issue)
}

func (r *CheckStatesRig) CountRows(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var count int
	if err := r.Database.Pool.QueryRow(context.Background(), sql, args...).Scan(&count); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return count
}
