package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/jackc/pgx/v5"
)

type Slot struct {
	Issue      string
	Index      int
	AdmittedAt time.Time
	WaitsSince *time.Time
}

func (s *Postgres) Slots(ctx context.Context, tx pgx.Tx) ([]Slot, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select slots.issue, slots.index, slots.admitted_at, slot_waits.since from slots
		left join slot_waits on slot_waits.issue = slots.issue order by slots.index, slots.issue`)
	if err != nil {
		return nil, fmt.Errorf("list slots: %w", err)
	}
	defer rows.Close()
	slots := []Slot{}
	for rows.Next() {
		var slot Slot
		var waitsSince *time.Time
		if err := rows.Scan(&slot.Issue, &slot.Index, &slot.AdmittedAt, &waitsSince); err != nil {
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

func (s *Postgres) PutSlot(ctx context.Context, tx pgx.Tx, slot Slot) error {
	state := s.state.Load()
	var held *int
	if state != nil {
		if err := tx.QueryRow(ctx, "select index from slots where issue = $1 for update", slot.Issue).Scan(&held); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("put slot for %s: read the slot it holds: %w", slot.Issue, err)
		}
	}
	var due time.Time
	if err := tx.QueryRow(ctx, `insert into slots (issue, index, admitted_at)
		select $1, $2, $3 where not exists (
			select 1 from admission_slot_reservations where issue = $1 or slot_index = $2
		)
		on conflict (issue) do update set index = excluded.index, admitted_at = excluded.admitted_at
		returning now()`, slot.Issue, slot.Index, slot.AdmittedAt).Scan(&due); err != nil {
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

func (s *Postgres) ReleaseSlot(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `delete from admission_slot_reservations where issue = $1`, issue)
	if err != nil {
		return fmt.Errorf("release admission reservation for %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	if err := s.slotReleased(ctx, tx, issue, tx.QueryRow(ctx, `delete from slots where issue = $1 returning index, now()`, issue)); err != nil {
		return fmt.Errorf("release slot for %s: %w", issue, err)
	}
	return nil
}

func (s *Postgres) ReleaseSlotForWait(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
	if err := s.slotReleased(ctx, tx, issue, tx.QueryRow(ctx, `with released as (delete from slots where issue = $1 returning issue, index),
			marked as (update issues set released_for_wait_at = $2 from released where issues.key = released.issue)
		select index, now() from released`, issue, at)); err != nil {
		return fmt.Errorf("release the slot of %s for what it waits on: %w", issue, err)
	}
	return nil
}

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

func (s *Postgres) queueSlotRelease(ctx context.Context, tx pgx.Tx, state *statePublication, issue string, index int, due time.Time) error {
	return s.queueStateChange(ctx, tx, state, keyProject(issue), issue,
		[]StateFieldChange{{Field: StateFieldSlot, Old: json.RawMessage(strconv.Itoa(index)), New: stateevent.Null}}, due)
}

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

func (s *Postgres) ReleaseTreeSlots(ctx context.Context, tx pgx.Tx, tree string) ([]string, error) {
	reservations, err := tx.Exec(ctx, `delete from admission_slot_reservations where tree = $1`, tree)
	if err != nil {
		return nil, fmt.Errorf("release the admission reservations of %s's tree: %w", tree, err)
	}
	noteRowsWritten(ctx, reservations)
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
