package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/daemon/daemontest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// seedIssueAt seeds issue standing at at in tx, through records (a store scoped to a project, or
// one that marks the live records on commit, such as projectRecords, as well as the record's own),
// as daemontest.SeedAt does: the one seed of an issue at a phase in this package's tests
// (putOutboxIssue among them). It is also the proof control's seed seam.
func seedIssueAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) (record.Issue, error) {
	return daemontest.SeedAt(ctx, tx, records, issue, at)
}
