package daemon

import (
	"context"
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	parkedTaskEndRestoredLine  = "legion daemon put back a task end that a rollback set aside; it is queued once, in its own row, as it was when set aside"
	parkedTaskEndUndecodedLine = "legion daemon put back a row that a rollback set aside, which does not read as a task end; it is queued as it was when set aside, and the outbox runs it as it would have before the rollback"
)

// restoreParkedTaskEnds is the boot step that puts back each task end of the daemon's project that
// the way back of the first-attempt column parked (store.RestoreParkedTaskEndsAtBoot), after the
// migrations and before any outbox runner starts, and logs one line for each row with its issue,
// task, end and mark, read as the outbox reads the row. A daemon puts back only its own project's
// rows, which another project's daemon on the same database leaves parked until it rolls forward.
// Daemons that boot at once on one database, of one project or of two, put each row back once: the
// store step runs under the exclusive tree barrier, whose lock legion.apply_fact is one for the
// whole database, and under it reads again whether the table, and its project's rows, are still there.
func restoreParkedTaskEnds(ctx context.Context, pool *store.Pool, log *slog.Logger) error {
	restored, err := store.RestoreParkedTaskEndsAtBoot(ctx, pool)
	if err != nil {
		return err
	}
	for _, row := range restored {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.ID, Kind: record.OutboxKind(row.Kind), Issue: row.Issue, Payload: row.Payload})
		notice, ok := payload.(record.Notice)
		if err != nil || !ok || notice.TaskFinished == nil {
			log.Error(parkedTaskEndUndecodedLine, "row", row.ID, "kind", row.Kind, "issue", row.Issue, "error", err)
			continue
		}
		mark := notice.TaskFinished.Mark
		if mark == "" {
			mark = "none"
		}
		log.Warn(parkedTaskEndRestoredLine, "row", row.ID, "issue", row.Issue, "task", notice.TaskFinished.Task,
			"ended", notice.TaskFinished.Ended, "mark", mark)
	}
	return nil
}
