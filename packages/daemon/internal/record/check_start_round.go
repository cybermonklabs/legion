package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// FencedCheckStart reads an outstanding fence through the claim's last-start row.
// A finished row cannot authorize another launch.
func FencedCheckStart(ctx context.Context, tx pgx.Tx, project, issue string, id int64) (*SuperviseRequest, error) {
	if !claim.KeyOfProject(project, issue) {
		return nil, nil
	}
	var payload []byte
	err := tx.QueryRow(ctx, `select payload from outbox where project = $1 and issue = $2 and id = $3
		and kind = 'supervise' and payload ? 'roundFence'`, claim.ProjectOfKey(issue), issue, id).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read Pod round fence of start %d: %w", id, err)
	}
	start, err := decodeCheckStart(id, issue, payload)
	if err == nil && start.RoundFence == nil {
		return nil, fmt.Errorf("production start %d has an empty Pod round fence", id)
	}
	return start, err
}

func decodeCheckStart(id int64, issue string, payload []byte) (*SuperviseRequest, error) {
	decoded, err := DecodeOutboxPayload(OutboxRow{ID: id, Issue: issue, Kind: OutboxKindSupervise, Payload: payload})
	if err != nil {
		return nil, err
	}
	start := decoded.(SuperviseRequest)
	return &start, nil
}

// PutCheckStartRound updates only the original start, not its request or lease.
// A caller rebinding to an unmarked successor must first validate the current
// issue, tree, look, claim and clean successor under this transaction.
func PutCheckStartRound(ctx context.Context, tx pgx.Tx, project, issue string, id int64, lease OutboxRow,
	now time.Time, before *CheckStartRound, next CheckStartRound) (bool, error) {
	if !next.valid() || before != nil && before.TreeGeneration != next.TreeGeneration ||
		lease.ID <= 0 || lease.LeaseToken == "" || lease.Issue != issue || !claim.KeyOfProject(project, issue) {
		return false, nil
	}
	key := claim.ProjectOfKey(issue)
	var leasedPayload []byte
	err := tx.QueryRow(ctx, `select payload from outbox where project = $1 and issue = $2 and id = $3 and kind = $4
		and lease_until > $5 and `+heldUnder("$6")+` for update`, key, issue, lease.ID, string(lease.Kind), now, lease.LeaseToken).Scan(&leasedPayload)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock lease %d for production start %d: %w", lease.ID, id, err)
	}
	var startPayload []byte
	var replacement *IssueSuspend
	switch lease.Kind {
	case OutboxKindSupervise:
		if lease.ID != id || next.PodUID != "" {
			return false, nil
		}
		startPayload = leasedPayload
	case OutboxKindIssueSuspend:
		if before == nil || before.PodUID != "" || next.PodUID == "" {
			return false, nil
		}
		decoded, err := DecodeOutboxPayload(OutboxRow{ID: lease.ID, Issue: issue, Kind: lease.Kind, Payload: leasedPayload})
		if err != nil {
			return false, err
		}
		value := decoded.(IssueSuspend)
		if value.CheckReplacement == nil || value.CheckReplacement.StartRow != id ||
			value.PodUID != next.PodUID || value.TreeGeneration != next.TreeGeneration {
			return false, nil
		}
		replacement = &value
		err = tx.QueryRow(ctx, `select payload from outbox where project = $1 and issue = $2 and id = $3
			and `+pods.StartWaitsForPodSQL("outbox")+` for update`, key, issue, id).Scan(&startPayload)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("lock production start %d: %w", id, err)
		}
	default:
		return false, nil
	}
	start, err := decodeCheckStart(id, issue, startPayload)
	if err != nil || !start.canFenceRound() || !sameCheckStartRound(start.RoundFence, before) {
		return false, err
	}
	if replacement != nil {
		r := replacement.CheckReplacement
		if start.Tree != replacement.Tree || start.Generation != replacement.Generation || start.Role != r.Role ||
			start.CheckLook != r.Look || !start.CheckOpenedAt.Equal(r.OpenedAt) || start.LookID != r.LookID ||
			(start.Claim != "" && start.Claim != r.Claim) {
			return false, nil
		}
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return false, err
	}
	result, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{roundFence}', $2::jsonb) where id = $1`, id, string(encoded))
	if err != nil {
		return false, fmt.Errorf("save Pod round fence of production start %d: %w", id, err)
	}
	return result.RowsAffected() == 1, nil
}

func sameCheckStartRound(a, b *CheckStartRound) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}
