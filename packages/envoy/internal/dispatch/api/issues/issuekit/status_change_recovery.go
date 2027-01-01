package issuekit

import (
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	pointEvents    = "events"
	pointWithdrawn = "withdrawn"
)

func queueStatusChangeStep(
	b *store.WriteBatch, step *core.IssueWriteCallStep, entries []core.StatusChangeEntry, moved *core.StatusChangeMove, namedLastSeq int,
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
			return core.ErrRequestKeyTakenOver
		}
		return err
	})
	return nil
}
