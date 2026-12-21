package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (a *Admission) parentWaitReport(ctx context.Context, tx pgx.Tx) (string, error) {
	issues, err := a.store.PublicationIssues(ctx, tx, a.project)
	if err != nil {
		return "", err
	}
	var report strings.Builder
	longWait := a.now().Add(-24 * time.Hour)
	for _, issue := range issues {
		if len(issue.Running) != 0 || len(issue.CloseWait) == 0 || record.OutOfWorkflow(issue.DispatchStatus) ||
			(issue.Phase != phase.Verifying && issue.Phase != phase.Done) {
			continue
		}
		var wait record.StoredWait
		if err := json.Unmarshal(issue.CloseWait, &wait); err != nil {
			return "", fmt.Errorf("read the wait of %s for the controller: %w", issue.Key, err)
		}
		if issue.Phase == phase.Done && !wait.ReopenedParent || wait.ChildWaitSince == nil || wait.ChildWaitSince.After(longWait) {
			continue
		}
		if report.Len() != 0 {
			report.WriteByte('\n')
		}
		fmt.Fprintf(&report, "%s has waited for an open descendant since %s.", issue.Key, wait.ChildWaitSince.UTC().Format(time.RFC3339))
	}
	return report.String(), nil
}
