//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func PutRoleHoldersAs(t *testing.T, handler http.Handler, issueKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return BearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issueKey+"/role-holder-set", body)
}

func DaemonSessionOf(project string) map[string]any {
	return map[string]any{"kind": "session", "id": "legion-daemon:" + project}
}

type StoredRoleHolder struct {
	Role         string
	Session      string
	RecordedAt   time.Time
	DaemonProven bool
}

func ReadStoredRoleHolders(t *testing.T, database *store.Store, issueKey string) []StoredRoleHolder {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select role, session, recorded_at, daemon_proven from issue_role_session_holders where issue_key = $1 order by role, session
	`, issueKey)
	if err != nil {
		t.Fatalf("read the stored role holders of %s: %v", issueKey, err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (StoredRoleHolder, error) {
		var holder StoredRoleHolder
		err := row.Scan(&holder.Role, &holder.Session, &holder.RecordedAt, &holder.DaemonProven)
		return holder, err
	})
	if err != nil {
		t.Fatalf("read the stored role holders of %s: %v", issueKey, err)
	}
	return stored
}
