package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func attemptRowLocks(w model.AttemptWitness, which string) []string {
	if !w {
		return nil
	}
	messageFirst := model.MessageRowFirstSQL(w, "d")
	return []string{
		`select 1 from comment_deliveries d
			where ` + which + ` and not ` + messageFirst + `
			order by d.comment_id, d.target, d.attempt for update of d`,
		`select 1 from message_deliveries m
			join comment_deliveries d on d.comment_id = m.message_id and d.post_attempt = m.attempt
			where ` + which + ` and ` + messageFirst + `
			order by m.message_id, m.attempt for update of m`,
	}
}

func (schema sendSchema) lockAttemptRows(ctx context.Context, tx pgx.Tx, which string, args ...any) error {
	for _, lock := range attemptRowLocks(schema.witness, which) {
		if err := store.ExecLockWait(ctx, tx, lock, args...); err != nil {
			return fmt.Errorf("lock the rows of a post's attempts: %w", err)
		}
	}
	return nil
}
