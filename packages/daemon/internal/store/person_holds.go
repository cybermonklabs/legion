package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ReadStandingPersonHolds reads the person holds standing at issue's current generation, none for
// an issue the store does not hold.
func ReadStandingPersonHolds(ctx context.Context, pool TxPool, issue string) ([]PersonHold, error) {
	return ReadOnly(ctx, pool, "read the standing person holds of an issue", func(ctx context.Context, tx pgx.Tx) ([]PersonHold, error) {
		var generation int64
		err := tx.QueryRow(ctx, `select generation from issues where key = $1`, issue).Scan(&generation)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read the generation of %s: %w", issue, err)
		}
		return StandingPersonHoldsTx(ctx, tx, issue, uint64(generation))
	})
}

// ConsumePersonHoldsTx consumes, in tx, every person hold standing at issue's current generation,
// its tasks' and its own, that was captured before the release event of sequence seq, and returns
// them. by names the actor or event that released them and consumption the event; a hold already
// consumed stays as its first consumption wrote it, a hold captured at seq or later stands, and a
// consumption that a consumed hold of issue already carries, from any conversion, takes nothing.
func ConsumePersonHoldsTx(ctx context.Context, tx pgx.Tx, issue, by, consumption string, seq int64) ([]PersonHold, error) {
	if by == "" || consumption == "" {
		return nil, fmt.Errorf("consume the person holds of %s: the actor and the consumption are required", issue)
	}
	rows, err := tx.Query(ctx, `update person_holds h set consumed_at = now(), consumed_by = $2, consumption_id = $3
		from issues i where i.key = $1 and h.issue = i.key and h.generation = i.generation and h.consumed_at is null
			and `+releaseTakesPersonHold("h", "$4")+`
			and not exists (select 1 from person_holds e where e.issue = $1 and e.consumption_id = $3)
		returning h.id, h.conversion_id::text, h.issue, h.generation, h.plan_version, h.task, h.hold_reason, h.waits_for, h.held_at`,
		issue, by, consumption, seq)
	if err != nil {
		return nil, fmt.Errorf("consume the person holds of %s: %w", issue, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PersonHold, error) {
		var h PersonHold
		var generation int64
		err := row.Scan(&h.ID, &h.ConversionID, &h.Issue, &generation, &h.PlanVersion, &h.Task, &h.HoldReason, &h.WaitsFor, &h.HeldAt)
		h.Generation = uint64(generation)
		return h, err
	})
	if err != nil {
		return nil, fmt.Errorf("consume the person holds of %s: %w", issue, err)
	}
	return held, nil
}

// CapturedPersonHold is a person hold with the newest Dispatch sequence of its issue the store had
// taken when the conversion captured it.
type CapturedPersonHold struct {
	PersonHold
	CapturedSeq int64
}

// PersonHoldsCapturedSinceTx reads, in tx, the person holds standing at issue's current generation
// that were captured at sequence seq or later, which a release of sequence seq does not consume.
func PersonHoldsCapturedSinceTx(ctx context.Context, tx pgx.Tx, issue string, seq int64) ([]CapturedPersonHold, error) {
	rows, err := tx.Query(ctx, `select h.id, h.conversion_id::text, h.issue, h.generation, h.plan_version, h.task, h.hold_reason,
			h.waits_for, h.held_at, h.captured_seq
		from person_holds h join issues i on i.key = h.issue and i.generation = h.generation
		where h.issue = $1 and h.consumed_at is null and not `+releaseTakesPersonHold("h", "$2")+` order by h.task collate "C"`, issue, seq)
	if err != nil {
		return nil, fmt.Errorf("read the person holds of %s captured at sequence %d or later: %w", issue, seq, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CapturedPersonHold, error) {
		var h CapturedPersonHold
		var generation int64
		err := row.Scan(&h.ID, &h.ConversionID, &h.Issue, &generation, &h.PlanVersion, &h.Task, &h.HoldReason, &h.WaitsFor,
			&h.HeldAt, &h.CapturedSeq)
		h.Generation = uint64(generation)
		return h, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the person holds of %s captured at sequence %d or later: %w", issue, seq, err)
	}
	return held, nil
}

func releaseTakesPersonHold(hold, seq string) string {
	return `(` + hold + `.captured_seq < ` + seq + `)`
}
