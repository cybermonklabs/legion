package access

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ClosedToDeveloperBoxesSQL is the one rule of a project closed to developer boxes, over its
// projects row p: in its closing state (closing_since, the start of its owner's switch to private)
// or private. The membership answer carries it (Answer). The broker may still accept an open
// answer for projectaccess.CacheTTL after the closing commit becomes visible. It is also the one
// rule of a project whose messages Dispatch sends only in the private form, private.<P>.<S>.
func ClosedToDeveloperBoxesSQL(p string) string {
	return fragment("ClosedToDeveloperBoxesSQL", `(`+p+`.closing_since is not null or `+p+`.visibility = 'private')`)
}

// ProjectClosed reports whether project key is closing or private as q reads it
// (ClosedToDeveloperBoxesSQL). A key no project holds is pgx.ErrNoRows, unwrapped, which each
// caller answers as it must.
func ProjectClosed(ctx context.Context, q Querier, key string) (bool, error) {
	var closed bool
	err := q.QueryRow(ctx, `select `+ClosedToDeveloperBoxesSQL("p")+` from projects p where p.key = $1`, key).Scan(&closed)
	return closed, err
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
//
// A closing project counts as private in the bucket envoy_private_projects: under the project's
// owner lock and then the Slack channel lock, it refuses a Slack channel another closing or private
// project names (ErrSlackChannelShared, naming that project only to the request's viewer who sees
// it), sets private_since, the time from which the project's messages are stored in the private
// form, where the project is neither closing nor private, so the key's first put carries it and a
// start of a project already closing or private keeps the one it has, and then writes the
// project's key to bucket before the statement that sets closing_since, so the API's
// developerBoxSettle (api/project_closing.go), the least time a project's closing must last,
// counts from after the key's write and every listener has the key, or has failed closed, before
// the switch can complete.
func StartClosing(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, ev *events.Broker, key string, by model.Actor, repositoryIDs map[string]int64) (model.ProjectAccess, model.Event, error) {
	if err := lockProject(ctx, tx, key); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := lockSlackChannels(ctx, tx); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	var channels []string
	err := tx.QueryRow(ctx, `select slack_channels from projects where key = $1`, key).Scan(&channels)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("read the Slack channels of project %s: %w", key, err)
	}
	var viewer *model.Viewer
	if resolved, ok := store.ViewerFrom(ctx); ok {
		viewer = &resolved
	}
	if err := refuseSharedSlackChannel(ctx, tx, key, channels, viewer); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := updateProject(ctx, tx, key, `
		update projects set private_since = case
				when closing_since is null and visibility <> 'private' then statement_timestamp()
				else private_since
			end
		where key = $1`); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := bucket.rewrite(ctx, tx, bucketChange{closing: key}); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := updateProject(ctx, tx, key, `update projects set closing_since = statement_timestamp(), closing_seen_at = null, public_since = null where key = $1`); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := AdmitClosingMembers(ctx, tx, key, repositoryIDs); err != nil {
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
