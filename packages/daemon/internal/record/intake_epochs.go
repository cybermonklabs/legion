package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// IntakeGap is a range no longer available to the durable's new incarnation.
type IntakeGap struct {
	From, To   uint64
	Reason     IntakeGapReason
	ResolvedAt time.Time
	Filters    []string
}

type IntakeGapReason string

const (
	IntakeGapRetention      IntakeGapReason = "retention"
	IntakeGapStreamRestored IntakeGapReason = "stream restored"
)

// IntakeEpoch is one incarnation of a durable and its completed checkpoint.
type IntakeEpoch struct {
	Consumer                string
	Epoch                   int64
	StreamCreated           time.Time
	FilterGeneration        int64
	Filters                 []string
	StartSeq, CheckpointSeq uint64
	CheckpointTime          time.Time
	CheckpointDispatchID    int64
	OpenedAt                time.Time
	Gap                     *IntakeGap
}

const intakeEpochColumns = `consumer, epoch, stream_created, filter_generation, filters, start_seq,
	checkpoint_seq, checkpoint_time, checkpoint_dispatch_id, opened_at, gap_from, gap_to,
	gap_reason, gap_resolved_at, gap_filters`

func scanIntakeEpoch(row pg.Row) (IntakeEpoch, error) {
	var epoch IntakeEpoch
	var created, opened, resolved *time.Time
	var start, checkpoint int64
	var dispatchID, from, to *int64
	var reason *string
	var filters []string
	err := row.Scan(&epoch.Consumer, &epoch.Epoch, &created, &epoch.FilterGeneration, &epoch.Filters,
		&start, &checkpoint, &epoch.CheckpointTime, &dispatchID, &opened, &from, &to, &reason, &resolved, &filters)
	if err != nil {
		return IntakeEpoch{}, err
	}
	epoch.StartSeq, epoch.CheckpointSeq = uint64(start), uint64(checkpoint)
	epoch.StreamCreated, epoch.OpenedAt = utcOrZero(created), utcOrZero(opened)
	if dispatchID != nil {
		epoch.CheckpointDispatchID = *dispatchID
	}
	if reason != nil {
		epoch.Gap = &IntakeGap{From: uint64(*from), To: uint64(*to), Reason: IntakeGapReason(*reason), ResolvedAt: utcOrZero(resolved), Filters: filters}
	}
	return epoch, nil
}

// LatestIntakeEpoch reads the latest epoch for a consumer.
func LatestIntakeEpoch(ctx context.Context, tx pg.Tx, consumer string) (IntakeEpoch, bool, error) {
	epoch, err := scanIntakeEpoch(tx.QueryRow(ctx, pg.Read(`select `+intakeEpochColumns+` from intake_epochs where consumer = $1 order by epoch desc limit 1`, consumer)))
	if errors.Is(err, pg.ErrNoRows) {
		return IntakeEpoch{}, false, nil
	}
	return epoch, err == nil, err
}

// StartIntakeEpoch inserts an epoch before the durable is created. A previous unfinished create is reused.
func StartIntakeEpoch(ctx context.Context, tx pg.Tx, epoch IntakeEpoch) (IntakeEpoch, error) {
	latest, found, err := LatestIntakeEpoch(ctx, tx, epoch.Consumer)
	if err != nil {
		return IntakeEpoch{}, err
	}
	if found && latest.OpenedAt.IsZero() && latest.StartSeq != 0 {
		return latest, nil
	}
	epoch.Epoch = latest.Epoch + 1
	if epoch.FilterGeneration == 0 {
		epoch.FilterGeneration = 1
	}
	var gapFrom, gapTo any
	var gapReason any
	var gapFilters []string
	if epoch.Gap != nil {
		gapFrom, gapTo = int64(epoch.Gap.From), int64(epoch.Gap.To)
		gapReason, gapFilters = string(epoch.Gap.Reason), epoch.Gap.Filters
	}
	var created, dispatchID any
	if !epoch.StreamCreated.IsZero() {
		created = epoch.StreamCreated
	}
	if epoch.CheckpointDispatchID != 0 {
		dispatchID = epoch.CheckpointDispatchID
	}
	_, err = tx.Exec(ctx, pg.Write(`insert into intake_epochs
		(consumer, epoch, stream_created, filter_generation, filters, start_seq, checkpoint_seq,
		 checkpoint_time, checkpoint_dispatch_id, gap_from, gap_to, gap_reason, gap_filters)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`, epoch.Consumer, epoch.Epoch,
		created, epoch.FilterGeneration, epoch.Filters, int64(epoch.StartSeq), int64(epoch.CheckpointSeq),
		epoch.CheckpointTime, dispatchID, gapFrom, gapTo, gapReason, gapFilters))
	if err != nil {
		return IntakeEpoch{}, fmt.Errorf("start intake epoch for %s: %w", epoch.Consumer, err)
	}
	return epoch, nil
}

// MarkIntakeEpochOpened records that JetStream created the durable.
func MarkIntakeEpochOpened(ctx context.Context, tx pg.Tx, consumer string, epoch int64) error {
	_, err := tx.Exec(ctx, pg.Write(`update intake_epochs set opened_at = coalesce(opened_at, now()) where consumer = $1 and epoch = $2`, consumer, epoch))
	return err
}

// AdoptIntakeStream records the stream and filters of an existing durable.
func AdoptIntakeStream(ctx context.Context, tx pg.Tx, consumer string, epoch int64, created time.Time, filters []string) (int64, error) {
	var generation int64
	err := tx.QueryRow(ctx, pg.Write(`update intake_epochs set stream_created = coalesce(stream_created, $3),
		filter_generation = filter_generation + case when filters is not null and filters is distinct from $4 then 1 else 0 end,
		filters = $4, opened_at = coalesce(opened_at, now()) where consumer = $1 and epoch = $2 returning filter_generation`,
		consumer, epoch, created, filters)).Scan(&generation)
	return generation, err
}

// PutIntakeCheckpoint writes the completed prefix, including when it moved backwards.
func PutIntakeCheckpoint(ctx context.Context, tx pg.Tx, consumer string, epoch int64, seq uint64, at time.Time, dispatchID int64) error {
	_, err := tx.Exec(ctx, pg.Write(`update intake_epochs set checkpoint_seq = $3, checkpoint_time = $4,
		checkpoint_dispatch_id = nullif($5, 0), checkpointed_at = now() where consumer = $1 and epoch = $2`,
		consumer, epoch, int64(seq), at, dispatchID))
	return err
}

// ResolveIntakeGap records that the repair passed the lost range.
func ResolveIntakeGap(ctx context.Context, tx pg.Tx, consumer string, epoch int64) error {
	_, err := tx.Exec(ctx, pg.Write(`update intake_epochs set gap_resolved_at = coalesce(gap_resolved_at, now())
		where consumer = $1 and epoch = $2 and gap_reason is not null`, consumer, epoch))
	return err
}

// UnresolvedIntakeGaps returns each unresolved gap of the selected consumers in epoch order.
func UnresolvedIntakeGaps(ctx context.Context, tx pg.Tx, consumers []string) ([]IntakeEpoch, error) {
	rows, err := tx.Query(ctx, pg.Read(`select `+intakeEpochColumns+` from intake_epochs
		where consumer = any($1::text[]) and gap_reason is not null and gap_resolved_at is null order by consumer, epoch`, consumers))
	if err != nil {
		return nil, err
	}
	return pg.CollectRows(rows, func(row pg.CollectableRow) (IntakeEpoch, error) { return scanIntakeEpoch(row) })
}
