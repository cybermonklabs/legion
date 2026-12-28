package daemon

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/notify"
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

// earlierHolder says whether the session that published names is an earlier holder of role than one the daemon
// has seen, and otherwise raises the role's epoch in the transaction that records whom the message reached.
func earlierHolder(ctx context.Context, tx pgx.Tx, role string, published notify.Published) (*supervise.SupersededError, error) {
	err := store.RaiseRoleEpoch(ctx, tx, role, published.Epoch)
	var superseded *supervise.SupersededError
	if errors.As(err, &superseded) {
		return superseded, nil
	}
	return nil, err
}
