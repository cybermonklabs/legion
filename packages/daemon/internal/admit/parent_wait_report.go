package admit

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func (a *Admission) parentWaitReport(ctx context.Context, tx pgx.Tx) (string, error) {
	waits, err := a.store.ParentWaits(ctx, tx, a.project)
	if err != nil {
		return "", err
	}
	var report strings.Builder
	longWait := a.now().Add(-24 * time.Hour)
	for _, wait := range waits {
		if wait.Since.After(longWait) {
			continue
		}
		if report.Len() != 0 {
			report.WriteByte('\n')
		}
		fmt.Fprintf(&report, "%s has waited for an open descendant since %s.", wait.Issue, wait.Since.UTC().Format(time.RFC3339))
	}
	return report.String(), nil
}
