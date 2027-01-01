package core

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type personMarksLock int

const (
	MarksAlone personMarksLock = iota
	MarksBesideTheInbox
)

const personMarksLockNamespace int32 = 0x4D41524B

func LockPersonMarks(ctx context.Context, tx pgx.Tx, login string, mode personMarksLock) error {
	key := fmt.Sprintf("%d, hashtext($1)", personMarksLockNamespace)
	var err error
	if mode == MarksBesideTheInbox {
		err = store.LockAdvisoriesShared(ctx, tx, key, []string{login})
	} else {
		err = store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: key, Arg: login})
	}
	if err != nil {
		return fmt.Errorf("take the person's marks lock: %w", err)
	}
	return nil
}
