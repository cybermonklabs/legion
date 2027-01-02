package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func (e *Engine) shownStatuses(ctx context.Context, tx pgx.Tx, issues []record.Issue) (map[string]string, error) {
	keys := make([]string, len(issues))
	recorded := make(map[string]record.Issue, len(issues))
	shown := make(map[string]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
		recorded[issue.Key] = issue
		shown[issue.Key] = issue.DispatchStatus
	}
	rows, err := e.store.DispatchIssuesOf(ctx, tx, keys)
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch mirror of %d issues: %w", len(keys), err)
	}
	for _, row := range rows {
		if issue, ok := recorded[row.Key]; ok && row.Status != "" {
			shown[row.Key] = record.ChildShownStatus(row, &issue)
		}
	}
	return shown, nil
}
