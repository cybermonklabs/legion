package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

func BeginOutboxMessagePost(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, at time.Time) (time.Time, error) {
	var first *time.Time
	err := tx.QueryRow(ctx, `select first_message_post_at from outbox
		where id = $1 and `+heldUnder("$2")+` and lease_until > $3 for update`, id, leaseToken, at).Scan(&first)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrOutboxLeaseLost
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read first Dispatch message POST of outbox row %d: %w", id, err)
	}
	if first != nil {
		return *first, nil
	}
	if _, err := tx.Exec(ctx, `update outbox set first_message_post_at = $2 where id = $1`, id, at); err != nil {
		return time.Time{}, fmt.Errorf("record first Dispatch message POST of outbox row %d: %w", id, err)
	}
	return at, nil
}
