package recoverykit

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type PersonMarksLock int

const (
	MarksAlone PersonMarksLock = iota
	MarksBesideTheInbox
)

const personMarksLockNamespace int32 = 0x4D41524B

func LockPersonMarks(ctx context.Context, tx pgx.Tx, login string, mode PersonMarksLock) error {
	take := store.LockAdvisory
	if mode == MarksBesideTheInbox {
		take = store.LockAdvisoryShared
	}
	if err := take(ctx, tx, store.AdvisoryLock{Space: personMarksLockNamespace, Key: "hashtext($1)", Arg: login}); err != nil {
		return fmt.Errorf("take the person's marks lock: %w", err)
	}
	return nil
}
