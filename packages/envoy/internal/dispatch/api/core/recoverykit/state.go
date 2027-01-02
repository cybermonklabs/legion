package recoverykit

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const personMarksLockNamespace int32 = 0x4D41524B

// LockPersonMarks takes the person's marks for this transaction alone. login is their canonical login.
func LockPersonMarks(ctx context.Context, tx pgx.Tx, login string) error {
	if err := store.LockAdvisory(ctx, tx, store.AdvisoryLock{Space: personMarksLockNamespace, Key: "hashtext($1)", Arg: login}); err != nil {
		return fmt.Errorf("take the person's marks lock: %w", err)
	}
	return nil
}
