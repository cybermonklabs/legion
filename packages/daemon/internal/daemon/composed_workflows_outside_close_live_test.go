//go:build e2e

package daemon

import (
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func (f *composedOutside) captureRetroAfterCloseReplay(issue string, retro dispatch.WorkflowTaskSlot) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var row struct {
		Issue                 string  `json:"issue"`
		TaskKey               string  `json:"task_key"`
		TaskID                string  `json:"task_id"`
		SignedMergeOccurrence string  `json:"signed_merge_occurrence"`
		CurrentAttempt        *string `json:"current_attempt"`
		ResultAttempt         *string `json:"result_attempt"`
		Cancelled             bool    `json:"cancelled"`
		AttemptCount          int     `json:"attempt_count"`
	}
	err = pool.QueryRow(ctx, `
		select s.issue_key, s.task_key, s.task_id, s.attempt::text, s.result_attempt::text, s.cancelled,
		       (select count(*) from workflow_task_attempts a where a.issue_key = s.issue_key and a.task_key = s.task_key)
		from workflow_task_slots s where s.issue_key = $1 and s.task_key = $2`, issue, retro.Key).
		Scan(&row.Issue, &row.TaskKey, &row.TaskID, &row.CurrentAttempt, &row.ResultAttempt, &row.Cancelled, &row.AttemptCount)
	if err != nil {
		t.Fatalf("read the generated retro for %s after close and replay: %v", issue, err)
	}
	row.SignedMergeOccurrence = *retro.MergeOccurrence
	composedCapture(t, f.name+"-retro-after-close-replay.json", row)
	if row.Issue != issue || row.TaskKey != retro.Key || row.TaskID != retro.ID ||
		row.CurrentAttempt != nil || row.ResultAttempt != nil || row.Cancelled || row.AttemptCount != 0 {
		t.Fatalf("verified close and replay did not preserve %s with no attempts: %+v", retro.Key, row)
	}
}
