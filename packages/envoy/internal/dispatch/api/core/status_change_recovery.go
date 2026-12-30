package core

import (
	"encoding/json"
	"errors"

	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	pointEvents    = "events"
	pointWithdrawn = "withdrawn"
)

// above, so every json.Unmarshal of the point (resumedStatusChange, refuseStatusChangeKey,
type StatusChangeRecovery struct {
	Changed   []StatusChangeEntry `json:"changed"`
	Events    []int64             `json:"events"`
	Withdrawn []string            `json:"withdrawn"`
	Moved     []StatusChangeMove  `json:"moved"`
	Finished  bool                `json:"finished"`
	Issue     *model.Issue        `json:"issue,omitempty"`
}

// UnmarshalJSON reads a recovery point for resumedStatusChange, refuseStatusChangeKey and
func (point *StatusChangeRecovery) UnmarshalJSON(data []byte) error {
	type stored StatusChangeRecovery
	if err := json.Unmarshal(data, (*stored)(point)); err != nil {
		return err
	}
	if point.Issue != nil {
		model.NormalizeIssueDependencies(&point.Issue.BlockedBy, &point.Issue.Needs)
	}
	for _, entry := range point.Changed {
		if entry.Issue != nil {
			model.NormalizeIssueDependencies(&entry.Issue.BlockedBy, &entry.Issue.Needs)
		}
	}
	return nil
}

func (point *StatusChangeRecovery) Holds(key string) bool {
	return point != nil && slices.ContainsFunc(point.Changed, func(entry StatusChangeEntry) bool { return entry.Key == key })
}

func (point *StatusChangeRecovery) Closes(named string) bool {
	return point != nil && slices.ContainsFunc(point.Changed, func(entry StatusChangeEntry) bool {
		return entry.Key == named && entry.Status == "done"
	})
}

func (point *StatusChangeRecovery) Fence(sequence int64) *IssueWriteFence {
	own := map[int64]bool{}
	if point != nil {
		for _, id := range point.Events {
			own[id] = true
		}
	}
	return &IssueWriteFence{sequence: sequence, Own: own}
}

func queueStatusChangeStep(
	b *store.WriteBatch, step *IssueWriteCallStep, entries []StatusChangeEntry, moved *StatusChangeMove, namedLastSeq int,
	holdsNamed bool, withdrawn []string, events *[]int64,
) error {
	encoded, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	var encodedMove any
	if moved != nil {
		if encodedMove, err = json.Marshal(*moved); err != nil {
			return err
		}
	}
	claim := step.Claim
	store.QueueAsOwner(b, store.OwnerMaintainsRequestKeys, func(b *store.WriteBatch) {
		b.Queue("write the recovery point of a status change", `
			with named as (
				select coalesce(array_agg(id order by id), '{}') as ids from events
				where $4 and issue_key = $5 and seq > $6
			), head as (
				update request_keys set recovery = jsonb_build_object(
					'`+pointEvents+`', coalesce(recovery -> '`+pointEvents+`', '[]') || to_jsonb(named.ids),
					'`+pointWithdrawn+`', coalesce(recovery -> '`+pointWithdrawn+`', '[]') || coalesce(to_jsonb($8::text[]), '[]'))
				from named
				where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $10 and status is null
				returning named.ids
			), step as (
				insert into request_key_steps (login, idempotency_key, entry, moved)
				select $1, $2, e.entry, case when e.ord = 1 then $9::jsonb end
				from head, jsonb_array_elements($7::jsonb) with ordinality as e(entry, ord)
				order by e.ord
			)
			select ids from head
		`, claim.Login, claim.Key, claim.Attempt, holdsNamed, step.Named, namedLastSeq, encoded, withdrawn, encodedMove, claim.CreatedAt,
		).QueryRow(func(row pgx.Row) error {
			err := row.Scan(events)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrRequestKeyTakenOver
			}
			return err
		})
	})
	return nil
}
