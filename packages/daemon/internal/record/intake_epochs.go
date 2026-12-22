package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// IntakeGap is a range no longer available to the durable's new incarnation. Note records how the
// gap closed: what its repair found, or why it gave up. GivenUp says the gap closed without its
// lost messages read again: a GitHub repair given up at its bound, a Dispatch repair that gave up
// an event (each with its own failure record), or a listener-wake range, which cannot be re-read.
// While it is open, RepairError is its repair's last failure, and Held which of the cases that keep
// a Dispatch gap with no bound it is in, empty in none.
type IntakeGap struct {
	From, To    uint64
	Reason      IntakeGapReason
	ResolvedAt  time.Time
	Filters     []string
	Note        string
	GivenUp     bool
	Held        IntakeGapHeld
	RepairError string
}

type IntakeGapReason string

const (
	IntakeGapRetention      IntakeGapReason = "retention"
	IntakeGapStreamRestored IntakeGapReason = "stream restored"
)

// IntakeGapHeld is why a Dispatch gap's repair keeps the gap, with no bound, until Dispatch's log
// answers otherwise: the log down, no read of it answering past the events it cannot read; a run of
// events longer than a page that only an empty page ends, past the first Dispatch event the stream
// holds after the gap; such a run when the stream holds no Dispatch event past the gap; or a run
// only an empty page ends past the newest Dispatch event the stream holds past the gap, which waits
// for Dispatch's outbox to publish an event past it.
type IntakeGapHeld string

const (
	IntakeGapHeldLogDown    IntakeGapHeld = "log down"
	IntakeGapHeldPastGapEnd IntakeGapHeld = "run past the gap's end"
	IntakeGapHeldNoGapEnd   IntakeGapHeld = "no Dispatch event past the gap"
	IntakeGapHeldPastNewest IntakeGapHeld = "run past the stream's newest event"
)

// IntakeEpoch is one incarnation of a durable and its completed checkpoint. CheckpointDispatchID is
// the Dispatch event id of the checkpoint's message, the cursor a repair reads the global log from
// (0 for none known). ChainStartedAt is the time the consumer's first epoch began at, which every
// later epoch keeps: a repair applies no event created long before it (intake's reorder window),
// zero for a consumer that ran before epochs were kept.
type IntakeEpoch struct {
	Consumer                string
	Physical                string
	ConsumerCreated         time.Time
	Epoch                   int64
	StreamCreated           time.Time
	FilterGeneration        int64
	Filters                 []string
	StartSeq, CheckpointSeq uint64
	CheckpointTime          time.Time
	CheckpointDispatchID    int64
	ChainStartedAt          time.Time
	OpenedAt                time.Time
	Gap                     *IntakeGap
}

const intakeEpochColumns = `consumer, epoch, physical, consumer_created, stream_created, filter_generation, filters, start_seq,
	checkpoint_seq, checkpoint_time, checkpoint_dispatch_id, chain_started_at, opened_at,
	gap_from, gap_to, gap_reason, gap_resolved_at, gap_filters, gap_note, gap_given_up, gap_held, gap_repair_error`

func scanIntakeEpoch(row pg.Row) (IntakeEpoch, error) {
	var epoch IntakeEpoch
	var consumerCreated, created, chain, opened, resolved *time.Time
	var start, checkpoint int64
	var dispatchID, from, to *int64
	var reason, note, held, repairError *string
	var filters []string
	var givenUp bool
	err := row.Scan(&epoch.Consumer, &epoch.Epoch, &epoch.Physical, &consumerCreated, &created, &epoch.FilterGeneration, &epoch.Filters,
		&start, &checkpoint, &epoch.CheckpointTime, &dispatchID, &chain, &opened,
		&from, &to, &reason, &resolved, &filters, &note, &givenUp, &held, &repairError)
	if err != nil {
		return IntakeEpoch{}, err
	}
	epoch.StartSeq, epoch.CheckpointSeq = uint64(start), uint64(checkpoint)
	epoch.ConsumerCreated = utcOrZero(consumerCreated)
	epoch.StreamCreated, epoch.ChainStartedAt, epoch.OpenedAt = utcOrZero(created), utcOrZero(chain), utcOrZero(opened)
	if dispatchID != nil {
		epoch.CheckpointDispatchID = *dispatchID
	}
	if reason != nil {
		epoch.Gap = &IntakeGap{From: uint64(*from), To: uint64(*to), Reason: IntakeGapReason(*reason), ResolvedAt: utcOrZero(resolved),
			Filters: filters, GivenUp: givenUp}
		if note != nil {
			epoch.Gap.Note = *note
		}
		if held != nil {
			epoch.Gap.Held = IntakeGapHeld(*held)
		}
		if repairError != nil {
			epoch.Gap.RepairError = *repairError
		}
	}
	return epoch, nil
}

// LatestIntakeEpoch reads the latest epoch for a consumer.
func LatestIntakeEpoch(ctx context.Context, tx pg.Tx, consumer string) (IntakeEpoch, bool, error) {
	return oneIntakeEpoch(ctx, tx, `select `+intakeEpochColumns+` from intake_epochs where consumer = $1 order by epoch desc limit 1`, consumer)
}

// LatestOpenedIntakeEpoch reads the latest epoch whose durable JetStream created: what the next
// epoch is measured against, since an epoch whose create failed holds the stream as that attempt
// read it.
func LatestOpenedIntakeEpoch(ctx context.Context, tx pg.Tx, consumer string) (IntakeEpoch, bool, error) {
	return oneIntakeEpoch(ctx, tx, `select `+intakeEpochColumns+` from intake_epochs
		where consumer = $1 and opened_at is not null order by epoch desc limit 1`, consumer)
}

// oneIntakeEpoch reads the one epoch statement selects with args, and false for none.
func oneIntakeEpoch(ctx context.Context, tx pg.Tx, statement string, args ...any) (IntakeEpoch, bool, error) {
	epoch, err := scanIntakeEpoch(tx.QueryRow(ctx, pg.Read(statement, args...)))
	if errors.Is(err, pgx.ErrNoRows) {
		return IntakeEpoch{}, false, nil
	}
	return epoch, err == nil, err
}

// abandonedEpochNote is the note of the gap of an epoch whose durable was never created: the next
// epoch measures the stream again, and its own gap covers this one's.
const abandonedEpochNote = "abandoned: the durable was never created, and the next epoch measured the stream again"

// StartIntakeEpoch inserts an epoch before the durable is created, numbered after every epoch of
// the consumer. An earlier epoch whose durable was never created is abandoned: its gap is closed
// with abandonedEpochNote, since the new epoch, measured against the stream as it is now, records
// the whole range again. The new epoch keeps the latest epoch's chain start; a consumer's first
// epoch takes the one given, or now when none is.
func StartIntakeEpoch(ctx context.Context, tx pg.Tx, epoch IntakeEpoch) (IntakeEpoch, error) {
	if _, err := tx.Exec(ctx, pg.Write(`update intake_epochs set gap_resolved_at = coalesce(gap_resolved_at, now()),
		gap_note = coalesce(gap_note, $2) where consumer = $1 and opened_at is null and gap_reason is not null`,
		epoch.Consumer, abandonedEpochNote)); err != nil {
		return IntakeEpoch{}, fmt.Errorf("abandon the unopened epochs of %s: %w", epoch.Consumer, err)
	}
	latest, found, err := LatestIntakeEpoch(ctx, tx, epoch.Consumer)
	if err != nil {
		return IntakeEpoch{}, err
	}
	epoch.Epoch = latest.Epoch + 1
	if found {
		epoch.ChainStartedAt = latest.ChainStartedAt
	}
	if epoch.FilterGeneration == 0 {
		epoch.FilterGeneration = 1
	}
	var gapFrom, gapTo, gapReason any
	var gapFilters []string
	if epoch.Gap != nil {
		gapFrom, gapTo = int64(epoch.Gap.From), int64(epoch.Gap.To)
		gapReason, gapFilters = string(epoch.Gap.Reason), epoch.Gap.Filters
	}
	_, err = tx.Exec(ctx, pg.Write(`insert into intake_epochs
		(consumer, epoch, stream_created, filter_generation, filters, start_seq, checkpoint_seq,
		 checkpoint_time, checkpoint_dispatch_id, chain_started_at, gap_from, gap_to, gap_reason, gap_filters, physical, consumer_created)
		values ($1, $2, $3, $4, $5, $6, $7, $8, nullif($9, 0),
			case when $10 then $11::timestamptz else coalesce($11::timestamptz, now()) end, $12, $13, $14, $15, $16, $17)`,
		epoch.Consumer, epoch.Epoch, timeOrNull(epoch.StreamCreated), epoch.FilterGeneration, epoch.Filters,
		int64(epoch.StartSeq), int64(epoch.CheckpointSeq), epoch.CheckpointTime, epoch.CheckpointDispatchID,
		found, timeOrNull(epoch.ChainStartedAt), gapFrom, gapTo, gapReason, gapFilters, epoch.Physical, timeOrNull(epoch.ConsumerCreated)))
	if err != nil {
		return IntakeEpoch{}, fmt.Errorf("start intake epoch for %s: %w", epoch.Consumer, err)
	}
	stored, _, err := LatestIntakeEpoch(ctx, tx, epoch.Consumer)
	if err != nil {
		return IntakeEpoch{}, fmt.Errorf("read the started intake epoch of %s: %w", epoch.Consumer, err)
	}
	return stored, nil
}

// AdoptIntakeEpoch inserts the epoch of a durable that exists with no epoch recorded, opened, with
// no chain start: the durable ran before this record of it.
func AdoptIntakeEpoch(ctx context.Context, tx pg.Tx, epoch IntakeEpoch) (IntakeEpoch, error) {
	if _, err := tx.Exec(ctx, pg.Write(`insert into intake_epochs
		(consumer, epoch, stream_created, filter_generation, filters, start_seq, checkpoint_seq, checkpoint_time,
		 checkpoint_dispatch_id, opened_at, physical, consumer_created)
		values ($1, 1, $2, 1, $3, $4, $5, $6, nullif($7, 0), now(), $8, $9)`, epoch.Consumer, timeOrNull(epoch.StreamCreated), epoch.Filters,
		int64(epoch.StartSeq), int64(epoch.CheckpointSeq), epoch.CheckpointTime, epoch.CheckpointDispatchID, epoch.Physical, timeOrNull(epoch.ConsumerCreated))); err != nil {
		return IntakeEpoch{}, fmt.Errorf("adopt the durable %s's epoch: %w", epoch.Consumer, err)
	}
	stored, _, err := LatestIntakeEpoch(ctx, tx, epoch.Consumer)
	return stored, err
}

func timeOrNull(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at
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

// BindIntakeConsumer records the consumer JetStream selected. The reservation provides its start
// for a sequence create; a first native create obtains its start from the selected consumer.
func BindIntakeConsumer(ctx context.Context, tx pg.Tx, epoch IntakeEpoch) error {
	_, err := tx.Exec(ctx, pg.Write(`update intake_epochs set physical = $3, consumer_created = $4, stream_created = $5,
		start_seq = $6, checkpoint_seq = $7, checkpoint_time = $8, checkpoint_dispatch_id = nullif($9, 0),
		opened_at = coalesce(opened_at, now()) where consumer = $1 and epoch = $2`,
		epoch.Consumer, epoch.Epoch, epoch.Physical, epoch.ConsumerCreated, epoch.StreamCreated,
		int64(epoch.StartSeq), int64(epoch.CheckpointSeq), epoch.CheckpointTime, epoch.CheckpointDispatchID))
	return err
}

// PutIntakeCheckpoint writes the completed prefix. A dispatchID of 0, a checkpoint whose message
// could not be read, keeps the cursor the epoch holds.
func PutIntakeCheckpoint(ctx context.Context, tx pg.Tx, consumer string, epoch, generation int64, seq uint64, at time.Time, dispatchID int64) error {
	_, err := tx.Exec(ctx, pg.Write(`update intake_epochs set checkpoint_seq = $3, checkpoint_time = $4,
		checkpoint_dispatch_id = coalesce(nullif($5, 0), checkpoint_dispatch_id), checkpointed_at = now()
		where consumer = $1 and epoch = $2 and filter_generation = $6 and checkpoint_seq <= $3`,
		consumer, epoch, int64(seq), at, dispatchID, generation))
	return err
}

// ResolveIntakeGap records that the gap closed, how (note), and whether it gave its lost messages
// up (IntakeGap.GivenUp).
func ResolveIntakeGap(ctx context.Context, tx pg.Tx, consumer string, epoch int64, note string, givenUp bool) error {
	_, err := tx.Exec(ctx, pg.Write(`update intake_epochs set gap_resolved_at = coalesce(gap_resolved_at, now()),
		gap_note = coalesce(gap_note, nullif($3, '')), gap_given_up = gap_given_up or $4
		where consumer = $1 and epoch = $2 and gap_reason is not null`, consumer, epoch, note, givenUp))
	return err
}

// NoteIntakeGapRepairError keeps text, the last failure of the repair of consumer's open gap at
// epoch, on the gap, as the store keeps a far side's error (storetext.FarSideError), with held, the
// case that keeps a Dispatch gap with no bound the failure is in, empty for none.
func NoteIntakeGapRepairError(ctx context.Context, tx pg.Tx, consumer string, epoch int64, held IntakeGapHeld, text string) error {
	_, err := tx.Exec(ctx, pg.Write(`update intake_epochs set gap_held = nullif($3, ''), gap_repair_error = $4
		where consumer = $1 and epoch = $2 and gap_reason is not null and gap_resolved_at is null`,
		consumer, epoch, string(held), storetext.FarSideError(text)))
	return err
}

// LatestGivenUpIntakeGap reads the consumer's gap given up most recently, if it was resolved at
// since or later.
func LatestGivenUpIntakeGap(ctx context.Context, tx pg.Tx, consumer string, since time.Time) (IntakeEpoch, bool, error) {
	return oneIntakeEpoch(ctx, tx, `select `+intakeEpochColumns+` from intake_epochs
		where consumer = $1 and gap_given_up and gap_resolved_at >= $2 order by gap_resolved_at desc, epoch desc limit 1`,
		consumer, since)
}

// UnresolvedIntakeGaps returns each unresolved gap of the selected consumers in epoch order.
func UnresolvedIntakeGaps(ctx context.Context, tx pg.Tx, consumers []string) ([]IntakeEpoch, error) {
	rows, err := tx.Query(ctx, pg.Read(`select `+intakeEpochColumns+` from intake_epochs
		where consumer = any($1::text[]) and gap_reason is not null and gap_resolved_at is null order by consumer, epoch`, consumers))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (IntakeEpoch, error) { return scanIntakeEpoch(row) })
}
