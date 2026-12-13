package requests

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrSuccessorNotLater = errors.New("a successor would not end later than the replaced grant")

// SuccessorNotLaterError lets a caller retain the grant and retry before its end.
type SuccessorNotLaterError struct {
	ReplacedExpiresAt time.Time
}

func (e *SuccessorNotLaterError) Error() string {
	return fmt.Sprintf("%s, which ends at %s", ErrSuccessorNotLater, e.ReplacedExpiresAt.Format(time.RFC3339Nano))
}

func (e *SuccessorNotLaterError) Unwrap() error { return ErrSuccessorNotLater }

// grantExpiry is shared by insertGrant and its successor precondition.
// Both statements run on one transaction, so now() is identical in both.
func grantExpiry(lifetimeParameter string) string {
	return "now() + make_interval(secs => " + lifetimeParameter + ")"
}

var successorProgressQuery = `select expires_at, coalesce(` + grantExpiry("$2") + `, 'infinity'::timestamptz) > expires_at from grants where id=$1`

func checkSuccessorProgress(ctx context.Context, tx pgx.Tx, replaces string, lifetime *int) error {
	var end time.Time
	var later bool
	if err := tx.QueryRow(ctx, successorProgressQuery, replaces, lifetime).Scan(&end, &later); err != nil {
		return err
	}
	if !later {
		return &SuccessorNotLaterError{ReplacedExpiresAt: end}
	}
	return nil
}
