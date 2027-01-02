package core

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type personMarksLock int

const (
	MarksAlone personMarksLock = iota
	MarksBesideTheInbox
)

func LockPersonMarks(ctx context.Context, tx pgx.Tx, login string, mode personMarksLock) error {
	lock := advisorystore.Exclusive
	if mode == MarksBesideTheInbox {
		lock = advisorystore.Shared
	}
	if err := store.LockAdvisory(ctx, tx, advisorystore.LockPersonMarks(login, lock)); err != nil {
		return fmt.Errorf("take the person's marks lock: %w", err)
	}
	return nil
}
