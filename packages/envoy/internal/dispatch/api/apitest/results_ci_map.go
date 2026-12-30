//go:build testhooks

package apitest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const CiMapCommit = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"

func StoreCIChecksMap(t *testing.T, database *store.Store, repo, commit string, appID *int64, apps map[string]int64, checks map[string][]string) {
	t.Helper()
	StoreCIChecksMapWith(t, database, repo, commit, appID, apps, checks, nil)
}

func StoreCIChecksMapWith(t *testing.T, database *store.Store, repo, commit string, appID *int64, apps map[string]int64, checks map[string][]string, workflows map[string]string) {
	t.Helper()
	if apps == nil {
		apps = map[string]int64{}
	}
	if checks == nil {
		checks = map[string][]string{}
	}
	if workflows == nil {
		workflows = map[string]string{}
	}
	appIDJSON, err := json.Marshal(appID)
	if err != nil {
		t.Fatalf("encode the app_id of %s's CI checks map: %v", repo, err)
	}
	appsJSON, err := json.Marshal(apps)
	if err != nil {
		t.Fatalf("encode the apps of %s's CI checks map: %v", repo, err)
	}
	entriesJSON, err := json.Marshal(checks)
	if err != nil {
		t.Fatalf("encode the checks of %s's CI checks map: %v", repo, err)
	}
	workflowsJSON, err := json.Marshal(workflows)
	if err != nil {
		t.Fatalf("encode the workflows of %s's CI checks map: %v", repo, err)
	}
	blob := fmt.Sprintf("blob-%x", sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%s", appIDJSON, appsJSON, entriesJSON, workflowsJSON)))
	if _, err := database.Pool.Exec(t.Context(), `
		insert into ci_check_maps (repo, commit_sha, blob_sha, app_id, apps, entries, workflows)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (repo, blob_sha) do nothing
	`, repo, commit, blob, appID, appsJSON, entriesJSON, workflowsJSON); err != nil {
		t.Fatalf("store the CI checks map of %s at %s: %v", repo, commit, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
		select repo, id, $3::text, nextval('ci_check_map_read_seq') from ci_check_maps where repo = $1 and blob_sha = $2
		on conflict (repo) do update
		set map_id = excluded.map_id, commit_sha = excluded.commit_sha, read_seq = excluded.read_seq, updated_at = now()
	`, repo, blob, commit); err != nil {
		t.Fatalf("point the CI checks map head of %s at its version at %s: %v", repo, commit, err)
	}
}

type RequestStatements struct{ StatementCounter }

func (c *RequestStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if accesslog.TimingOf(ctx) == nil {
		return ctx
	}
	return c.StatementCounter.TraceQueryStart(ctx, conn, data)
}

func (c *RequestStatements) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if accesslog.TimingOf(ctx) == nil {
		return ctx
	}
	return c.StatementCounter.TraceBatchStart(ctx, conn, data)
}
