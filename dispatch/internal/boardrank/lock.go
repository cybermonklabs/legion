package boardrank

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
)

// Lock takes the board rank lock of each project (advisorystore.IssueRank) for a write in its turn,
// after the last lock of an owner that the write takes (store.AdvisoryLock).
func Lock(ctx context.Context, tx pgx.Tx, projects ...string) error {
	waits, tries := make([]advisorystore.Take, len(projects)), make([]advisorystore.Take, len(projects))
	for index, project := range projects {
		waits[index], tries[index] = advisorystore.LockIssueRank(project), advisorystore.TryIssueRanks([]string{project})
	}
	if err := store.LockAdvisoriesLast(ctx, tx, `hashtext('issue-rank:' || $1)`, projects, waits, tries); err != nil {
		return fmt.Errorf("lock the board ranks of projects %s: %w", strings.Join(projects, ", "), err)
	}
	return nil
}
