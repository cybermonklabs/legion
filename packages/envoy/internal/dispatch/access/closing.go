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
// or private. The membership answer carries it (Answer), and the secrets broker mints and renews no
// developer-box token that lists such a project. It is also the one rule of a project whose
// messages Dispatch sends only in the private form, private.<P>.<S>.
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

// Closing is a project's access as a switch to private reads it under the project's owner lock,
// its closing state among it (Access.ClosingSince, nil while it is in none), and Now, the
// database's time at the read, which the switch ages that state against.
type Closing struct {
	Access model.ProjectAccess
	Now    time.Time
}

// ReadClosing reads project key's access as its owner's write reads it (readProjectWritten), and
// then the database's time, in tx. Its caller holds the project's owner lock
// (LockForAccessWrite), which every write of closing_since takes first, so both reads see one
// closing state. An unknown project is ErrProjectNotFound.
func ReadClosing(ctx context.Context, tx pgx.Tx, key string) (Closing, error) {
	written, err := readProjectWritten(ctx, tx, key)
	if err != nil {
		return Closing{}, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `select statement_timestamp()`).Scan(&now); err != nil {
		return Closing{}, fmt.Errorf("read the database's time for the closing state of project %s: %w", key, err)
	}
	return Closing{Access: written, Now: now}, nil
}

// StartClosing records the start of the switch to private under the project's owner lock.
// It returns the updated access and appends project.access_changed in tx. The membership
// answer tells the broker to refuse developer-box tokens that list the project. The switch
// completes only after 60 seconds of closing and a broker count of zero live tokens.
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
func StartClosing(ctx context.Context, tx pgx.Tx, bucket *BucketWrite, ev *events.Broker, key string, by model.Actor) (model.ProjectAccess, model.Event, error) {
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
	if err := updateProject(ctx, tx, key, "update projects set closing_since = statement_timestamp() where key = $1"); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	return appendProjectChange(ctx, tx, ev, key, model.AccessVisibilityChanged, "", by)
}
