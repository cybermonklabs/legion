//go:build testhooks

package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// IssuePatchApplicationName is the application_name each transaction of writeIssue, the PATCH's
// write core, shows under the test hooks. This includes a PATCH, a status change's step
// (status_change.go) and the start-up repair's reopen (parent_status_repair.go). The connection's
// own name returns when the transaction ends.
const IssuePatchApplicationName = "dispatch-issue-patch"

// nameIssueWrite names tx, a transaction of writeIssue, IssuePatchApplicationName in
// pg_stat_activity for as long as it runs, where the test hooks are on (Deps.TestHooks.Enabled;
// set_config's is_local: the pooled connection's own name comes back when it ends), so a test
// reading the database's sessions can tell the issue's write from another writer waiting on the
// same owner lock with the same statement. Without the hooks it sends nothing. The production
// build's twin sends nothing.
func (s *server) nameIssueWrite(ctx context.Context, tx pgx.Tx) error {
	if !s.deps.TestHooks.Enabled {
		return nil
	}
	if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, IssuePatchApplicationName); err != nil {
		return fmt.Errorf("name the transaction: %w", err)
	}
	return nil
}
