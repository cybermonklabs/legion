package access

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// closedToDeveloperBoxesSQL is the one rule of a project closed to developer boxes, over its
// projects row p: in its closing state (closing_since, the start of its owner's switch to private)
// or private. The membership answer carries it (Answer). The broker may still accept an open
// answer for projectaccess.CacheTTL after the closing commit becomes visible.
func closedToDeveloperBoxesSQL(p string) string {
	return `(` + p + `.closing_since is not null or ` + p + `.visibility = 'private')`
}

// ReadClosing reads project key's access as its owner's write reads it (readProjectWritten),
// including its closing state. Its caller holds the project's owner lock (LockForAccessWrite).
func ReadClosing(ctx context.Context, tx pgx.Tx, key string) (model.ProjectAccess, error) {
	return readProjectWritten(ctx, tx, key)
}

// StartClosing records the start of the switch to private under the project's owner lock.
// It clears any previous visibility stamp so the new closing state cannot inherit one.
// It returns the updated access and appends project.access_changed in tx. Once tx commits,
// the membership answer tells the broker to refuse developer-box tokens that list the project.
func StartClosing(ctx context.Context, tx pgx.Tx, ev *events.Broker, key string, by model.Actor) (model.ProjectAccess, model.Event, error) {
	if err := updateProject(ctx, tx, key, `update projects set closing_since = statement_timestamp(), closing_seen_at = null where key = $1`); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	return appendProjectChange(ctx, tx, ev, key, model.AccessVisibilityChanged, "", by)
}

// StampClosingSeen records when the switch first observes the closing state after it commits,
// and returns that stamp and the time of this statement, both on the database clock. The caller
// holds the project's owner lock (LockForAccessWrite). If closing ended, it returns pgx.ErrNoRows.
func StampClosingSeen(ctx context.Context, tx pgx.Tx, key string) (seen, now time.Time, err error) {
	err = tx.QueryRow(ctx, `
		update projects set closing_seen_at = coalesce(closing_seen_at, statement_timestamp())
		where key = $1 and closing_since is not null
		returning closing_seen_at, statement_timestamp()
	`, key).Scan(&seen, &now)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("stamp when the closing state of project %s became visible: %w", key, err)
	}
	return seen, now, nil
}
