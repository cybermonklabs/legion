package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// PullRequestWrite is the kind of one write of a pull request, which its caller passes to
// PutPullRequest: PullRequestWriteMove, the engine's one write path, which may move a pull request's
// base or state (workflow's putPullRequest); PullRequestWriteBack, a caller that writes back a row it
// read; or PullRequestWritePut, a test's own fixture. PutPullRequest names it for the database for
// its own statement alone (underPullRequestWrite). Nothing of the daemon reads it: the tests'
// trigger on pull_requests does (testpg's sqlcheck.InstallBaseStateLog), which logs a write of the
// base or the state its kind does not admit, and the test that made it fails once it ends. Which
// function may pass which kind is held by record's TestOnlyTheEngineWritePathCallsPutPullRequest.
type PullRequestWrite string

const (
	// PullRequestWriteMove is the kind of the engine's write path, which may move a base or a state.
	PullRequestWriteMove PullRequestWrite = "move"
	// PullRequestWriteBack is the kind of a caller that writes a row back as it read it: it may
	// leave the base and the state as they stand, and no more.
	PullRequestWriteBack PullRequestWrite = "back"
	// PullRequestWritePut is the kind of a test's own fixture, which writes the row it sets up. No
	// function of the daemon's source passes it.
	PullRequestWritePut PullRequestWrite = "put"
	// PullRequestWriteLeftEnd closes or merges a row while its issue works on another repository.
	// The common upsert keeps the row's history, but this path cannot move the base or reopen it.
	PullRequestWriteLeftEnd PullRequestWrite = "left-end"
	// Only the record's two repository-return statements reopen a row marked ended while left.
	pullRequestWriteLeftReopen PullRequestWrite = "left-reopen"
)

// pullRequestWriteSetting is the transaction-local setting that holds the kind of the write of a
// pull request being made, and nothing between writes. The database reads it at the row, so a write
// through a SQL function, a trigger of another table, COPY or any other statement is of no kind.
// Setting it costs two statements a write.
const pullRequestWriteSetting = "legion.pull_request_write"

// underPullRequestWrite runs write, PutPullRequest's one statement, with tx's writes named kind,
// and names them nothing again before it returns, on every path, so no other statement of the
// transaction is written under kind. The reset runs on the transaction's own context, so a
// cancelled call still resets; a reset that fails fails the write, since the transaction would go
// on under kind.
func underPullRequestWrite(ctx context.Context, tx pgx.Tx, kind PullRequestWrite, write func() error) (err error) {
	switch kind {
	case PullRequestWriteMove, PullRequestWriteBack, PullRequestWritePut, PullRequestWriteLeftEnd, pullRequestWriteLeftReopen:
	default:
		return fmt.Errorf("name this transaction's write of a pull request: %q is no kind of write", kind)
	}
	if _, err := tx.Exec(ctx, `select set_config($1, $2, true)`, pullRequestWriteSetting, string(kind)); err != nil {
		return fmt.Errorf("name this transaction's write of a pull request %q: %w", kind, err)
	}
	defer func() {
		if _, reset := tx.Exec(context.WithoutCancel(ctx), `select set_config($1, '', true)`, pullRequestWriteSetting); reset != nil && err == nil {
			err = fmt.Errorf("name this transaction's writes of a pull request nothing again after a %q write: %w", kind, reset)
		}
	}()
	return write()
}
