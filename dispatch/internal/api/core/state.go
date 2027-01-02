package core

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type personMarksLock int

const (
	MarksAlone personMarksLock = iota
	MarksBesideTheInbox
)

const personMarksLockNamespace int32 = 0x4D41524B

func LockPersonMarks(ctx context.Context, tx pgx.Tx, login string, mode personMarksLock) error {
	take := store.LockAdvisory
	if mode == MarksBesideTheInbox {
		take = store.LockAdvisoryShared
	}
	if err := take(ctx, tx, store.AdvisoryLock{Space: personMarksLockNamespace, Key: "hashtext($1)", Arg: login}); err != nil {
		return fmt.Errorf("take the person's marks lock: %w", err)
	}
	return nil
}
