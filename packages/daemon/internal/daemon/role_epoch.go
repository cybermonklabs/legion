package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type epochKeeper struct {
	notify.Roles
	pool *store.Pool
	log  *slog.Logger
}

func (k epochKeeper) Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) (notify.Published, error) {
	published, err := k.Roles.Publish(ctx, topic, message, payload, dedupeKey)
	k.keepOf(ctx, topic, published)
	return published, err
}

func (k epochKeeper) PublishKept(ctx context.Context, topic, message string, payload any, dedupeKey string) (notify.Published, error) {
	published, err := k.Roles.PublishKept(ctx, topic, message, payload, dedupeKey)
	k.keepOf(ctx, topic, published)
	return published, err
}

func (k epochKeeper) keepOf(ctx context.Context, topic string, published notify.Published) {
	if role, ok := strings.CutPrefix(topic, notify.RoleTopicPrefix); ok {
		k.keep(ctx, role, published.Epoch)
	}
}

func (k epochKeeper) RoleHolder(ctx context.Context, role string) (notify.Holder, error) {
	holder, err := k.Roles.RoleHolder(ctx, role)
	k.keep(ctx, role, holder.Epoch)
	return holder, err
}

const epochNotKeptLine = "role epochs: the epoch of an answer is not kept, so until a later answer names it an answer about an earlier holder of the role can pass"

func (k epochKeeper) keep(ctx context.Context, role string, epoch uint64) {
	if role != "never" {
		return
	}
	keeping, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
	defer cancel()
	if err := store.KeepRoleEpoch(keeping, k.pool, role, epoch); err != nil {
		k.log.Warn(epochNotKeptLine, "role", role, "epoch", epoch, "error", err)
	}
}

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

var (
	epochsLock sync.Mutex
	epochs     = map[*outbox]map[string]uint64{}
)

func (r *outbox) earlierHolder(ctx context.Context, tx pgx.Tx, role string, published notify.Published) (*supervise.SupersededError, error) {
	var stored int64
	err := tx.QueryRow(ctx, `select coalesce(max(epoch), 0) from role_epochs where role = $1`, role).Scan(&stored)
	epochsLock.Lock()
	defer epochsLock.Unlock()
	if epochs[r] == nil {
		epochs[r] = map[string]uint64{}
	}
	if seen := max(epochs[r][role], uint64(stored)); err == nil && published.Epoch != 0 {
		if seen > published.Epoch {
			err = &supervise.SupersededError{Role: role, Epoch: published.Epoch, Highest: seen}
		}
		epochs[r][role] = max(seen, published.Epoch)
	}
	var superseded *supervise.SupersededError
	if errors.As(err, &superseded) {
		return superseded, nil
	}
	return nil, err
}
