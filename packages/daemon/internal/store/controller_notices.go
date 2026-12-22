package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// PublishedControllerNoticeRetention is how long the daemon keeps a controller notice it
// published (published_controller_notices): Envoy's stream keeps a
// message 72 hours (contracts.DeliveryDuplicateWindow, the stream's max age), so no delivery that
// names a notice's key reaches the controller after its row is gone.
const PublishedControllerNoticeRetention = 72 * time.Hour

// PublishedNotice is one controller notice as the daemon published it: the issue its outbox row
// was of, the project key for a notice of no one issue, and the payload the publish carried.
type PublishedNotice struct {
	Issue   string
	Payload []byte
}

// RetainControllerNotice records notice, the payload the outbox publishes for its controller
// notice row id of issue, for project, the daemon's Dispatch project key, at at, in a transaction
// of its own, before the publish, so the controller's read-back of a delivery always finds it. A
// row the record holds already, an earlier attempt's, takes at and notice as its newest publish's:
// a row an earlier release published names the key of that release in its payload, and its next
// publish names the key of this one (record.SendKey), which the read-back compares. The same
// transaction deletes the project's records published longer than
// PublishedControllerNoticeRetention before at.
func RetainControllerNotice(ctx context.Context, pool TxPool, project string, id int64, issue string, notice []byte, at time.Time) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from published_controller_notices where project = $1 and published_at < $2`,
			project, at.Add(-PublishedControllerNoticeRetention)); err != nil {
			return fmt.Errorf("delete the controller notices of %s past their retention: %w", project, err)
		}
		if _, err := tx.Exec(ctx, `insert into published_controller_notices (id, project, issue, payload, published_at)
			values ($1, $2, $3, $4::jsonb, $5)
			on conflict (id) do update set payload = excluded.payload, published_at = excluded.published_at`,
			id, project, issue, string(notice), at); err != nil {
			return fmt.Errorf("record the controller notice of outbox row %d for %s: %w", id, issue, err)
		}
		return nil
	})
}

// PublishedControllerNotice is the controller notice the daemon of project published under outbox
// row id within PublishedControllerNoticeRetention before now, and false where it published none
// for project's controller: a row of another project's daemon in a store they share, and one past
// its retention, are none. key is the row's own key, its id and created_at
// (record.OutboxPublishKey), where the key the controller read the notice's delivery under names
// the created_at, and the notice is the row's only where its payload names that key, before or
// after the count of the listener's refusals (record.AfterRefusals): a delivery under any attempt's
// key reads the row's newest publish, and a key with the row's id and another time is a row of
// another store, restored or cloned, whose ids count on from the same number. An empty key, for a
// key of a release before that names the id alone, reads the row of that id.
func PublishedControllerNotice(ctx context.Context, pool TxPool, project string, id int64, key string, now time.Time) (PublishedNotice, bool, error) {
	type found struct {
		notice PublishedNotice
		ok     bool
	}
	read, err := ReadOnly(ctx, pool, "read a published controller notice", func(ctx context.Context, tx pgx.Tx) (found, error) {
		var issue, payload string
		err := tx.QueryRow(ctx, `select issue, payload::text from published_controller_notices
			where id = $1 and project = $2 and published_at >= $3
				and ($4 = '' or payload->>'key' = $4 or starts_with(payload->>'key', $4 || ':r'))`,
			id, project, now.Add(-PublishedControllerNoticeRetention), key).Scan(&issue, &payload)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return found{}, nil
		case err != nil:
			return found{}, fmt.Errorf("read the controller notice of outbox row %d for %s: %w", id, project, err)
		}
		return found{notice: PublishedNotice{Issue: issue, Payload: []byte(payload)}, ok: true}, nil
	})
	return read.notice, read.ok, err
}
