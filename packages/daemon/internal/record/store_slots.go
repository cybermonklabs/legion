package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// Slot is an active admission slot.
type Slot struct {
	Issue      string
	Index      int
	AdmittedAt time.Time
	// RecoveryRestart restricts the slot to this exact restart row; zero is an ordinary slot.
	RecoveryRestart int64
	// WaitsSince is when the holder began to wait on another issue while it keeps the slot
	// (blockers.KeptWaits), and nil while it waits on none or where the record holds no such
	// time. The admission pass writes it when the holder's waits go from none to some and clears
	// it when they end (Store.MarkSlotWait), on a row of slot_waits that goes with the slot's.
	// PutSlot never writes it.
	WaitsSince *time.Time
}

// Slots is every slot of the database, in slot order, each with the time its holder began to wait
// on another issue while it keeps the slot, where the pass marked one (Slot.WaitsSince, the row of
// slot_waits that goes with the slot's).
func (s *Postgres) Slots(ctx context.Context, tx pgx.Tx) ([]Slot, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select slots.issue, slots.index, slots.admitted_at, slots.recovery_restart, slot_waits.since from slots
		left join slot_waits on slot_waits.issue = slots.issue order by slots.index, slots.issue`)
	if err != nil {
		return nil, fmt.Errorf("list slots: %w", err)
	}
	defer rows.Close()
	slots := []Slot{}
	for rows.Next() {
		var slot Slot
		var waitsSince *time.Time
		if err := rows.Scan(&slot.Issue, &slot.Index, &slot.AdmittedAt, &slot.RecoveryRestart, &waitsSince); err != nil {
			return nil, fmt.Errorf("list slots: %w", err)
		}
		if waitsSince != nil {
			utc := waitsSince.UTC()
			slot.WaitsSince = &utc
		}
		slots = append(slots, slot)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list slots: %w", err)
	}
	return slots, nil
}

// HoldsSlot reads one issue's admission slot, without reading the rest of the project.
func (s *Postgres) HoldsSlot(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	var holds bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from slots where issue = $1)`, issue).Scan(&holds); err != nil {
		return false, fmt.Errorf("read whether %s holds a slot: %w", issue, err)
	}
	return holds, nil
}

// MarkSlotWait writes or deletes issue's row of slot_waits (Slot.WaitsSince): the insert keeps a
// row that stands, so a wait keeps the moment it began across every pass that reads it again, and
// a holder holding no slot has no row to write, since the row references the slot's and goes
// with it.
func (s *Postgres) MarkSlotWait(ctx context.Context, tx pgx.Tx, issue string, waits bool, at time.Time) error {
	if !waits {
		if _, err := tx.Exec(ctx, "delete from slot_waits where issue = $1", issue); err != nil {
			return fmt.Errorf("clear the wait of %s's slot holder: %w", issue, err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into slot_waits (issue, since) select issue, $2 from slots where issue = $1
		on conflict (issue) do nothing`, issue, at); err != nil {
		return fmt.Errorf("mark the wait of %s's slot holder begun at %s: %w", issue, at, err)
	}
	return nil
}

// PutSlot grants issue its slot, or moves it to another index. With the state events on
// (PublishState) it reads the index the issue holds with its row locked, and where the write moved
// it queues the state change naming the slot: null to the index for a grant, one index to another
// for a move, none for an index written again. The read and the upsert are two statements for the
// reason PutStanding's are, and the switch decides the read and the queue alone, as in PutStanding. The
// row is due at the transaction's own time, now(), read with the write.
func (s *Postgres) PutSlot(ctx context.Context, tx pgx.Tx, slot Slot) error {
	state := s.state.Load()
	var held *int
	if state != nil {
		if err := tx.QueryRow(ctx, "select index from slots where issue = $1 for update", slot.Issue).Scan(&held); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("put slot for %s: read the slot it holds: %w", slot.Issue, err)
		}
	}
	var due time.Time
	if err := tx.QueryRow(ctx, `insert into slots (issue, index, admitted_at, recovery_restart) values ($1, $2, $3, $4)
		on conflict (issue) do update set index = excluded.index, admitted_at = excluded.admitted_at,
			recovery_restart = excluded.recovery_restart
		returning now()`, slot.Issue, slot.Index, slot.AdmittedAt, slot.RecoveryRestart).Scan(&due); err != nil {
		return fmt.Errorf("put slot for %s: %w", slot.Issue, err)
	}
	noteRecordWrite(ctx)
	if state == nil || (held != nil && *held == slot.Index) {
		return nil
	}
	old := stateevent.Null
	if held != nil {
		old = json.RawMessage(strconv.Itoa(*held))
	}
	return s.queueStateChange(ctx, tx, state, keyProject(slot.Issue), slot.Issue,
		[]StateFieldChange{{Field: StateFieldSlot, Old: old, New: json.RawMessage(strconv.Itoa(slot.Index))}}, due)
}

// ReleaseSlot takes issue's slot away. The delete returns the index it took and the transaction's
// own time, now(), and with the state events on (PublishState) the release queues the state change
// naming the slot, from that index to null, due at that time (slotReleased). A release of an issue
// holding no slot deletes nothing and queues nothing.
func (s *Postgres) ReleaseSlot(ctx context.Context, tx pgx.Tx, issue string) error {
	if err := s.slotReleased(ctx, tx, issue, tx.QueryRow(ctx, `delete from slots where issue = $1 returning index, now()`, issue)); err != nil {
		return fmt.Errorf("release slot for %s: %w", issue, err)
	}
	return nil
}

// ReleaseSlotForWait deletes the row and writes the mark in one statement, because the two are
// one fact: the delete's returning feeds the update, so a transaction can neither take the row
// away without the mark nor mark an issue that kept its row. An issue holding no row is marked
// by neither, which is the truth about it — nothing released it for a wait. The statement returns
// the index the delete took and the transaction's own time, and with the state events on
// (PublishState) the release queues the state change naming the slot, as ReleaseSlot's does.
func (s *Postgres) ReleaseSlotForWait(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
	if err := s.slotReleased(ctx, tx, issue, tx.QueryRow(ctx, `with released as (delete from slots where issue = $1 returning issue, index),
			marked as (update issues set released_for_wait_at = $2 from released where issues.key = released.issue)
		select index, now() from released`, issue, at)); err != nil {
		return fmt.Errorf("release the slot of %s for what it waits on: %w", issue, err)
	}
	return nil
}

// slotReleased reads the index and the time a release's delete of issue's slot returned (deleted),
// keeps that the release wrote a record admission reads (noteRecordWrite), and with the state
// events on queues the state change naming the slot (queueSlotRelease). A delete that found no
// slot returns no row, keeps nothing and queues nothing.
func (s *Postgres) slotReleased(ctx context.Context, tx pgx.Tx, issue string, deleted pgx.Row) error {
	var index int
	var due time.Time
	if err := deleted.Scan(&index, &due); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	noteRecordWrite(ctx)
	state := s.state.Load()
	if state == nil {
		return nil
	}
	return s.queueSlotRelease(ctx, tx, state, issue, index, due)
}

// queueSlotRelease queues the state change of a release of issue's slot, carrying state's run: the
// slot, from index, the index the release's delete took, to null, due at due, the time that delete
// returned. A slot names its issue by key alone, so the change is queued on the lane of the
// project the key names (keyProject).
func (s *Postgres) queueSlotRelease(ctx context.Context, tx pgx.Tx, state *statePublication, issue string, index int, due time.Time) error {
	return s.queueStateChange(ctx, tx, state, keyProject(issue), issue,
		[]StateFieldChange{{Field: StateFieldSlot, Old: json.RawMessage(strconv.Itoa(index)), New: stateevent.Null}}, due)
}

// keyProject is the Dispatch project of an issue key, the part before its hyphen, read as DueRows
// reads a row's generated project column. A slot names its issue by key alone,
// so its state change is queued on the lane of the project the key names.
func keyProject(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}

func (s *Postgres) ClearReleasedForWait(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, "update issues set released_for_wait_at = null where key = $1", issue)
	if err != nil {
		return fmt.Errorf("clear the release of %s's slot for what it waits on: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// ReleaseTreeSlots's delete returns each slot it took, its issue and its index, with the
// transaction's own time, now(), and with the state events on (PublishState) the release queues,
// slot by slot in the order it answers them, the state change naming that slot, as ReleaseSlot's
// does (queueSlotRelease). A tree holding no slot deletes nothing and queues nothing.
func (s *Postgres) ReleaseTreeSlots(ctx context.Context, tx pgx.Tx, tree string) ([]string, error) {
	tag, err := tx.Exec(ctx, "update issues set released_for_wait_at = null where tree = $1 and released_for_wait_at is not null", tree)
	if err != nil {
		return nil, fmt.Errorf("clear the releases for a wait of %s's tree: %w", tree, err)
	}
	noteRowsWritten(ctx, tag)
	type releasedSlot struct {
		issue string
		index int
		due   time.Time
	}
	rows, err := tx.Query(ctx, `with released as (delete from slots using issues
		where slots.issue = issues.key and issues.tree = $1 returning slots.issue, slots.index)
		select issue, index, now() from released order by index, issue`, tree)
	if err != nil {
		return nil, fmt.Errorf("release the slots of %s's tree: %w", tree, err)
	}
	slots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (releasedSlot, error) {
		var slot releasedSlot
		err := row.Scan(&slot.issue, &slot.index, &slot.due)
		return slot, err
	})
	if err != nil {
		return nil, fmt.Errorf("release the slots of %s's tree: %w", tree, err)
	}
	if len(slots) > 0 {
		noteRecordWrite(ctx)
	}
	state := s.state.Load()
	released := make([]string, 0, len(slots))
	for _, slot := range slots {
		released = append(released, slot.issue)
		if state == nil {
			continue
		}
		if err := s.queueSlotRelease(ctx, tx, state, slot.issue, slot.index, slot.due); err != nil {
			return nil, fmt.Errorf("release the slot of %s in %s's tree: %w", slot.issue, tree, err)
		}
	}
	return released, nil
}
