package daemon

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	supersededRecordLine = "outbox: superseded: the answer to the send names an earlier holder of the role than one the daemon has seen, so whom the message reached is not recorded"
	supersededMarkLine   = "outbox: superseded: the answer to the send names an earlier holder of the role than one the daemon has seen, so the owner step is not marked as told"
)

func (r *outbox) logSuperseded(ctx context.Context, row record.OutboxRow, line string, superseded *supervise.SupersededError) {
	pg.OnCommit(ctx, func() {
		r.logger().Warn(line, "row", row.ID, "issue", row.Issue, "role", superseded.Role,
			"epoch", superseded.Epoch, "highestEpoch", superseded.Highest)
	})
}

func earlierHolder(ctx context.Context, tx pgx.Tx, role string, asked, answered uint64) (*supervise.SupersededError, error) {
	if _, err := belowTheHighest(ctx, tx, role, asked); err != nil {
		return nil, err
	}
	return belowTheHighest(ctx, tx, role, answered)
}

func belowTheHighest(ctx context.Context, tx pgx.Tx, role string, epoch uint64) (*supervise.SupersededError, error) {
	err := store.RaiseRoleEpoch(ctx, tx, role, epoch)
	var superseded *supervise.SupersededError
	if errors.As(err, &superseded) {
		return superseded, nil
	}
	return nil, err
}
