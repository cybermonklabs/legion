//go:build testhooks

package testserver

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func FileIssue(t *testing.T, handler http.Handler) string {
	t.Helper()
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "FILES", "name": "Files",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": "FILES", "title": "Issue", "spec": "# Files",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
}

func ReadIssueOwnerLockHolder(t *testing.T, database *store.Store, issue string) *apitest.IssueOwnerLockHolder {
	t.Helper()
	var holder apitest.IssueOwnerLockHolder
	var state, query *string
	err := database.Pool.QueryRow(context.Background(), `
		select a.pid, a.state, a.xact_start, a.query
		from pg_locks l join pg_stat_activity a on a.pid = l.pid
		where l.granted and a.pid <> pg_backend_pid() and `+apitest.IssueOwnerLockKey+`
		limit 1
	`, store.IssueOwner(issue).LockKey(), int64(store.OwnerLockNamespace)).Scan(&holder.Pid, &state, &holder.XactStart, &query)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the holder of issue %s's owner lock: %v", issue, err)
	}
	holder.State, holder.Query = core.DerefForTest(state), core.DerefForTest(query)
	return &holder
}
