package core

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type personMarksLock int

const (
	MarksAlone personMarksLock = iota
	MarksBesideTheInbox
)

func LockPersonMarks(ctx context.Context, tx pgx.Tx, login string, mode personMarksLock) error {
	lockMode := advisorystore.Exclusive
	if mode == MarksBesideTheInbox {
		lockMode = advisorystore.Shared
	}
	if _, err := advisorystore.LockPersonMarks(login, lockMode).Exec(ctx, tx); err != nil {
		return fmt.Errorf("take the person's marks lock: %w", err)
	}
	return nil
}
