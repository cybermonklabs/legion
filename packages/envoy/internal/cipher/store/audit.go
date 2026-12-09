package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// appendAudit inserts the rows of one AppendAudit call in one statement, in the order given, so
// their ids follow that order. Each row's detail is its JSON with the timestamps it names
// (audit.Row.Times) rendered here, by to_jsonb of a timestamptz, which writes the text the
// broker's rows always held: the session's time zone, in PostgreSQL's ISO form. An empty key
// leaves its column null. facts is each row's frozen facts (freezeFacts); at, xact_id and
// source_generation are the table's defaults.
const appendAudit = `insert into audit (kind, enrollment_id, request_id, grant_id, actor, detail, facts)
	select r.kind, r.enrollment_id::uuid, r.request_id::uuid, r.grant_id::uuid, r.actor,
		r.detail::jsonb || coalesce((select jsonb_object_agg(t.key, to_jsonb(t.value::timestamptz))
			from jsonb_each_text(r.times::jsonb) t), '{}'::jsonb),
		r.facts::jsonb
	from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[])
		with ordinality as r(kind, enrollment_id, request_id, grant_id, actor, detail, times, facts, n)
	order by r.n`

// AuditPosition is the actual position returned by an audit INSERT. It is not
// evidence that the transaction committed.
type AuditPosition struct {
	At time.Time
	ID int64
}

// AppendAudit writes one audit row for each of events, in that order, in tx, the transaction of
// the change the rows record, so the change and its rows commit together or not at all. It is the
// broker's one writer of the audit table. It uses tx alone: it takes no connection of its own and
// neither begins nor commits a transaction. Several events go in one statement; a caller passes
// several only when they record one moment of its transaction, since each row's facts are read
// at that moment (freezeFacts): a caller appends after the change the rows record, and appends
// again after a later change, as enroll's handOver does. An event that writes no row
// (audit.Event.Row), and one that names an enrollment or a request with no row in tx
// (ErrAuditFactsSourceMissing), fail the call before anything is written.
// A nil positions output keeps the Exec-only path, with no RETURNING or position
// decoding. A nonnil output is replaced only after the INSERT succeeds, with the
// actual positions sorted by insertion ID to match events. RETURNING order is
// not used to associate rows with events; each returned timestamp is preserved.
func AppendAudit(ctx context.Context, tx pgx.Tx, positions *[]AuditPosition, events ...audit.Event) error {
	if len(events) == 0 {
		return nil
	}
	n := len(events)
	rows := make([]audit.Row, n)
	for i, e := range events {
		row, err := e.Row()
		if err != nil {
			return err
		}
		rows[i] = row
	}
	facts, err := freezeFacts(ctx, tx, events, rows)
	if err != nil {
		return err
	}
	kinds, actors, details := make([]string, n), make([]string, n), make([]string, n)
	enrollments, requests, grants, times := make([]*string, n), make([]*string, n), make([]*string, n), make([]*string, n)
	for i, row := range rows {
		kinds[i], actors[i], details[i] = string(row.Kind), row.Actor, string(row.Detail)
		enrollments[i], requests[i], grants[i] = column(row.EnrollmentID), column(row.RequestID), column(row.GrantID)
		if times[i], err = renderedTimes(row.Times); err != nil {
			return err
		}
	}
	if positions == nil {
		_, err = tx.Exec(ctx, appendAudit, kinds, enrollments, requests, grants, actors, details, times, facts)
		return err
	}
	inserted, err := tx.Query(ctx, appendAudit+" returning at, id", kinds, enrollments, requests, grants, actors, details, times, facts)
	if err != nil {
		return err
	}
	captured, err := pgx.AppendRows(make([]AuditPosition, 0, n), inserted, pgx.RowToStructByPos[AuditPosition])
	if err != nil {
		return err
	}
	if len(captured) != n {
		return fmt.Errorf("store: the audit INSERT returned %d positions for %d events", len(captured), n)
	}
	slices.SortFunc(captured, func(a, b AuditPosition) int { return cmp.Compare(a.ID, b.ID) })
	*positions = captured
	return nil
}

// freezeFacts is the facts each of rows freezes, as JSON (audit.FreezeFacts of its event): the
// grant log's join of the row's enrollment and request (projectFacts), read in tx now, before the
// rows are inserted, in one statement for every distinct pair the rows name and none for a call
// whose rows name neither. A row that names neither freezes the empty object. A request.created
// row reads its own detail's service, as the row the join reads it from is the one being written,
// and a row of the same call that names that request reads it there too, where the join finds no
// earlier request.created row.
func freezeFacts(ctx context.Context, tx pgx.Tx, events []audit.Event, rows []audit.Row) ([]string, error) {
	var keys []factsKey
	position := make(map[factsKey]int)
	keyOf := make([]int, len(rows))
	var created map[string]string
	for i, row := range rows {
		if row.Kind == audit.KindRequestCreated {
			if created == nil {
				created = make(map[string]string)
			}
			if _, seen := created[row.RequestID]; !seen {
				// The creation's own verified service, as FreezeFacts reads it from either form of
				// the event.
				created[row.RequestID] = audit.FreezeFacts(events[i], audit.Facts{}).Service
			}
		}
		keyOf[i] = -1
		if row.EnrollmentID == "" && row.RequestID == "" {
			continue
		}
		key := factsKey{enrollmentID: row.EnrollmentID, requestID: row.RequestID}
		at, ok := position[key]
		if !ok {
			at = len(keys)
			position[key] = at
			keys = append(keys, key)
		}
		keyOf[i] = at
	}
	var joined []audit.Facts
	if len(keys) > 0 {
		var err error
		if joined, err = projectFacts(ctx, tx, keys); err != nil {
			return nil, err
		}
	}
	frozen := make([]string, len(rows))
	for i, row := range rows {
		var facts audit.Facts
		if keyOf[i] >= 0 {
			facts = joined[keyOf[i]]
			if facts.Service == "" && row.RequestID != "" {
				facts.Service = created[row.RequestID]
			}
		}
		raw, err := json.Marshal(audit.FreezeFacts(events[i], facts))
		if err != nil {
			return nil, err
		}
		frozen[i] = string(raw)
	}
	return frozen, nil
}

// column is s as a nullable column: nil for "".
func column(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// renderedTimes is a row's timestamps as the JSON object appendAudit renders, each a UTC
// RFC 3339 text cut to the microsecond, as the driver cuts a time.Time it binds to a timestamptz;
// nil for a row with none.
func renderedTimes(times []audit.Time) (*string, error) {
	if len(times) == 0 {
		return nil, nil
	}
	texts := make(map[string]string, len(times))
	for _, t := range times {
		texts[t.Key] = t.At.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	raw, err := json.Marshal(texts)
	if err != nil {
		return nil, err
	}
	s := string(raw)
	return &s, nil
}
