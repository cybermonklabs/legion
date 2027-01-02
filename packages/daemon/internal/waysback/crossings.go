package waysback

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// A crossing reads, for each project, why it cannot go back past a migration that NoWayBack keeps:
// the release before keeps the migration's tables, but it cannot take back the work that their rows
// say left it. A project with an entry stays on this release.
type crossing func(ctx context.Context, tx *pg.MigrationTx) (map[string]string, error)

// crossings names the crossing of each migration that has one. The runner reads each one whose
// migration it selects, in a plan and in a run, before it writes, and refuses each project that
// rolls back and has an entry.
var crossings = map[int]crossing{
	20261228153458: taskWorkflowImports,
}

// taskWorkflowImports reads the projects whose work 20261228153458_task_workflow_imports staged for
// Dispatch's task workflow. Once staged, the task release takes that work from the positional
// workflow that an earlier release runs; a staged import may also have committed at Dispatch before
// the daemon received the reply. The migration's guide keeps such a project on the task release
// (docs/rollbacks/20261228153458_task_workflow_imports.md).
func taskWorkflowImports(ctx context.Context, tx *pg.MigrationTx) (map[string]string, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `select to_regclass('task_workflow_imports') is not null`).Scan(&exists); err != nil || !exists {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select project,
			count(*) filter (where imported_at is not null),
			count(*) filter (where imported_at is null and payload is not null),
			count(*) filter (where imported_at is null and payload is null)
		from task_workflow_imports group by project order by project`)
	if err != nil {
		return nil, fmt.Errorf("read the work staged for Dispatch's task workflow: %w", err)
	}
	staged := map[string]string{}
	var project string
	var imported, sent, kept int64
	if _, err := pgx.ForEachRow(rows, []any{&project, &imported, &sent, &kept}, func() error {
		var parts []string
		for _, part := range []struct {
			what  string
			count int64
		}{
			{"issues imported with Dispatch's receipt", imported},
			{"issues whose import was prepared and may have been sent to Dispatch, with no receipt", sent},
			{"issues staged for the import", kept},
		} {
			if part.count > 0 {
				parts = append(parts, fmt.Sprintf("%s: %d", part.what, part.count))
			}
		}
		staged[project] = "its work is staged for Dispatch's task workflow (" + strings.Join(parts, "; ") + "). " +
			"The task release took that work from the positional workflow that an earlier release runs, and an import may have committed at Dispatch, " +
			"so keep the project on the task release, as docs/rollbacks/20261228153458_task_workflow_imports.md says"
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the work staged for Dispatch's task workflow: %w", err)
	}
	return staged, nil
}
