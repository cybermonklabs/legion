package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEngineViewShowsTheCurrentDispatchProjection(t *testing.T) {
	t.Parallel()
	dsn, st := mergeHistoryDatabase(t, false)
	config := mergeHistoryConfig(t, dsn)
	ctx := t.Context()
	const issue = "ACME-21"
	read := func() (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := run(ctx, []string{"legion", "engine", "view", "--config", config, "--issue", issue}, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	if code, out, err := read(); code != 1 || out != "" || err == "" {
		t.Fatalf("absent issue: exit %d, stdout %q, stderr %q", code, out, err)
	}
	want := record.EngineIssue{IssueKey: issue, Project: "ACME", Status: "todo", Revision: 6, RunEpoch: 2,
		Mode: "a2", ModeEpoch: 1, Legion: true, AppliedEventSeq: 8}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := record.PutEngineIssue(ctx, tx, want); err != nil {
			return err
		}
		old := want
		old.Status, old.Revision, old.RunEpoch, old.Mode, old.AppliedEventSeq = "backlog", 5, 1, "a1", 9
		_, err := record.PutEngineIssue(ctx, tx, old)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := read()
	if code != 0 {
		t.Fatalf("read projected issue: exit %d, stderr %q", code, stderr)
	}
	var got record.EngineIssue
	if err := json.Unmarshal([]byte(out), &got); err != nil || got != want {
		t.Fatalf("current issue: got %+v error %v, want %+v", got, err, want)
	}
}
