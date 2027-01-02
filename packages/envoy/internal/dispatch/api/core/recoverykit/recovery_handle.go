package recoverykit

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecoveryPointAdmits is the SQL of the issue whose admission a stored recovery point holds.
const RecoveryPointAdmits = `request_keys.recovery->>'admission_issue'`

// RecoveryPoint is each type of point that a write keeps with its rows, through a RecoveryHandle. A write with a
// point of its own adds the type here, and to keptPoint in the test of the projects that a request key names.
type RecoveryPoint interface {
	wirekit.MessageRecovery | wirekit.BroadcastRecovery | wirekit.CommentRecovery | wirekit.StatusChangeRecovery | wirekit.IssueStateRecovery | wirekit.UploadRecovery | wirekit.DefinitionRecovery | wirekit.OutageRecovery | wirekit.RunReportRecovery | wirekit.IssueAdmissionRecovery |
		wirekit.NodeOperationsRecovery | AskRecovery | InterruptRecovery
}

type RecoveryHandle[T RecoveryPoint] struct{}

func (RecoveryHandle[T]) Decode(recovery json.RawMessage) (T, error) {
	var point, none T
	if err := json.Unmarshal(recovery, &point); err != nil {
		return none, fmt.Errorf("read a recovery point: %w", err)
	}
	return point, nil
}

func (handle RecoveryHandle[T]) Stored(recovery json.RawMessage) (*T, error) {
	if recovery == nil {
		return nil, nil
	}
	point, err := handle.Decode(recovery)
	if err != nil {
		return nil, err
	}
	return &point, nil
}

func (RecoveryHandle[T]) Args(ctx context.Context, point T) (args []any, keyed bool, err error) {
	claim, ok := ctx.Value(wirekit.RequestKeyClaimKey{}).(wirekit.RequestKeyClaim)
	if !ok {
		return nil, false, nil
	}
	encoded, err := json.Marshal(point)
	if err != nil {
		return nil, false, fmt.Errorf("encode a recovery point: %w", err)
	}
	return []any{claim.Login, claim.Key, claim.Attempt, encoded, claim.CreatedAt}, true, nil
}

// HoldUntilBound keeps another attempt under the request's key from taking it over until tx ends. It is for a write that
// binds its recovery point after other rows: the key takes its projects from the rows that the point names.
func (RecoveryHandle[T]) HoldUntilBound(ctx context.Context, tx pgx.Tx) error {
	claim, keyed := ctx.Value(wirekit.RequestKeyClaimKey{}).(wirekit.RequestKeyClaim)
	if !keyed {
		return nil
	}
	var tag pgconn.CommandTag
	err := store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) (err error) {
		tag, err = store.ExecLockWaitTag(ctx, tx, `
			select 1 from request_keys
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null and recovery is null
			for no key update
		`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
		return err
	})
	if err != nil {
		return fmt.Errorf("hold an idempotency key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return wirekit.ErrRequestKeyTakenOver
	}
	return nil
}

func (handle RecoveryHandle[T]) Bind(ctx context.Context, tx pgx.Tx, point T) error {
	args, keyed, err := handle.Args(ctx, point)
	if err != nil || !keyed {
		return err
	}
	var tag pgconn.CommandTag
	err = store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) (err error) {
		tag, err = tx.Exec(ctx, wirekit.RequestKeyRecoveryUpdate+RecoveryPointAbsent, args...)
		return err
	})
	if err != nil {
		return fmt.Errorf("commit a recovery point: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return wirekit.ErrRequestKeyTakenOver
	}
	return nil
}

func (handle RecoveryHandle[T]) Queue(ctx context.Context, b *store.WriteBatch, point T) error {
	args, keyed, err := handle.Args(ctx, point)
	if err != nil || !keyed {
		return err
	}
	store.QueueAsOwner(b, store.OwnerMaintainsRequestKeys, func(b *store.WriteBatch) {
		b.Queue("commit a recovery point", wirekit.RequestKeyRecoveryUpdate+RecoveryPointAbsent, args...).Exec(func(tag pgconn.CommandTag) error {
			if tag.RowsAffected() == 0 {
				return wirekit.ErrRequestKeyTakenOver
			}
			return nil
		})
	})
	return nil
}

const RecoveryPointRead = `case when recovery ? '` + wirekit.PointOutside + `' then null else recovery || coalesce((
		select jsonb_build_object(
			'` + pointChanged + `', jsonb_agg(s.entry order by s.id),
			'` + pointMoved + `', coalesce(jsonb_agg(s.moved order by s.id) filter (where s.moved is not null), '[]'))
		from request_key_steps s
		where s.login = request_keys.login and s.idempotency_key = request_keys.idempotency_key
		having count(*) > 0), '{}') end`

const (
	RecoveryPointAbsent = `recovery is null`
)
