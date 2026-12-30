//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func NewCarryRig(t *testing.T, verification string) *MarksRig {
	t.Helper()
	return NewCarryRigServing(t, verification, TestServerOptions{})
}

func NewCarryRigServing(t *testing.T, verification string, options TestServerOptions) *MarksRig {
	t.Helper()
	r := NewMarksRigServing(t, 1, options)
	apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+apitest.CarryIssue, "verification.md", verification)
	HoldRole(t, r.Handler, apitest.CarryIssue, "tester", apitest.CarrySession)
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	return r
}

func (r *MarksRig) CarrySourceResult(t *testing.T, commit, verdict string) string {
	t.Helper()
	return apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k1", verdict, commit, map[string]any{
		"run": "bun test source.test.ts", "surface": "api", "negative_control": "Removed the guard and the run failed.",
	})).ID
}

func (r *MarksRig) RequireNoCarryWrite(t *testing.T) {
	t.Helper()
	var rows, events int
	err := r.Database.Pool.QueryRow(context.Background(), `
		select (select count(*) from check_results where commit_sha = $1),
		       (select count(*) from events where issue_key = $2 and type = 'result.recorded' and payload->>'commit_sha' = $1)
	`, apitest.FormerB, apitest.CarryIssue).Scan(&rows, &events)
	if err != nil || rows != 0 || events != 0 {
		t.Fatalf("carry left %d result rows and %d result events at the new head, want none (read error: %v)", rows, events, err)
	}
}
