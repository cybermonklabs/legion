package record

import (
	"context"
	"fmt"
	"strconv"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

// pullRequestWriteSetting is the transaction-local setting under which a write of a pull request
// names what it is: PullRequestWriteMove, the engine's one path that may move a pull request's base
// or state (workflow's putPullRequest); PullRequestWriteBack, a caller that writes back a row it
// read; or "put:<n>", record's own upsert under any other caller, one n for each write. A write of
// either column under none of them is a second writer; the database reads the setting at the row,
// so a write through a SQL function, a trigger of another table, COPY or any other statement names
// itself the same way or not at all. The tests' trigger on pull_requests reads it (testpg's
// sqlcheck.InstallBaseStateLog), and nothing of the daemon does: the setting costs two statements a
// write and says what no text of a statement can.
const pullRequestWriteSetting = "legion.pull_request_write"

const (
	// PullRequestWriteMove is the setting of the engine's write path, which may move a base or a state.
	PullRequestWriteMove = "move"
	// PullRequestWriteBack is the setting of a caller that writes a row back as it read it: it may
	// leave the base and the state as they stand, and no more.
	PullRequestWriteBack = "back"
	// pullRequestWritePut begins the setting of record's own upsert under any other caller, which
	// may leave the base and the state as they stand and no more; the n after it names the one
	// write, so the tests' trace tells which caller made it (sqlcheck.BaseStateViolations), where
	// one upsert's text is every caller's.
	pullRequestWritePut = "put:"
)

// putWrites numbers record's upserts of a pull request under no mark of a caller (markPut).
var putWrites atomic.Uint64

// MarkPullRequestWrite names the writes of tx until the function it answers resets the setting to
// what it held: the engine's write path marks PullRequestWriteMove around its write of a pull
// request, so the write may move the base or the state, and a caller that writes back a row it read
// marks PullRequestWriteBack. The mark is transaction-local, so it ends with tx whatever the caller
// does.
func MarkPullRequestWrite(ctx context.Context, tx pgx.Tx, kind string) (func(), error) {
	var held string
	if err := tx.QueryRow(ctx, `select coalesce(current_setting($1, true), ''), set_config($1, $2, true)`,
		pullRequestWriteSetting, kind).Scan(&held, new(string)); err != nil {
		return nil, fmt.Errorf("name this transaction's writes of a pull request %q: %w", kind, err)
	}
	return func() { resetPullRequestWrite(ctx, tx, held) }, nil
}

// markPut names record's own upsert of one pull request where its caller marked nothing, with the
// write's own number, and leaves a caller's mark where it stands.
func markPut(ctx context.Context, tx pgx.Tx) (func(), error) {
	var held string
	put := pullRequestWritePut + strconv.FormatUint(putWrites.Add(1), 10)
	if err := tx.QueryRow(ctx, `select coalesce(current_setting($1, true), ''),
			set_config($1, case when coalesce(current_setting($1, true), '') in ($3, $4) then current_setting($1, true) else $2 end, true)`,
		pullRequestWriteSetting, put, PullRequestWriteMove, PullRequestWriteBack).Scan(&held, new(string)); err != nil {
		return nil, fmt.Errorf("name this transaction's write of a pull request: %w", err)
	}
	return func() { resetPullRequestWrite(ctx, tx, held) }, nil
}

// resetPullRequestWrite puts the setting back to held. It runs on the transaction's own context,
// so a cancelled call still resets it; a failed reset leaves the mark on, which admits a move the
// next write makes, but the transaction is failing in any case, since every statement of it fails
// from there.
func resetPullRequestWrite(ctx context.Context, tx pgx.Tx, held string) {
	_, _ = tx.Exec(context.WithoutCancel(ctx), `select set_config($1, $2, true)`, pullRequestWriteSetting, held)
}
