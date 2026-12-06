package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// appendAudit inserts the rows of one AppendAudit call in one statement, in the order given, so
// their ids follow that order. Each row's detail is its JSON with the timestamps it names
// (audit.Row.Times) rendered here, by to_jsonb of a timestamptz, which writes the text the
// broker's rows always held: the session's time zone, in PostgreSQL's ISO form. An empty key
// leaves its column null.
const appendAudit = `insert into audit (kind, enrollment_id, request_id, grant_id, actor, detail)
	select r.kind, r.enrollment_id::uuid, r.request_id::uuid, r.grant_id::uuid, r.actor,
		r.detail::jsonb || coalesce((select jsonb_object_agg(t.key, to_jsonb(t.value::timestamptz))
			from jsonb_each_text(r.times::jsonb) t), '{}'::jsonb)
	from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[])
		with ordinality as r(kind, enrollment_id, request_id, grant_id, actor, detail, times, n)
	order by r.n`

// AppendAudit writes one audit row for each of events, in that order, in tx, the transaction of
// the change the rows record, so the change and its rows commit together or not at all. It is the
// broker's one writer of the audit table. It uses tx alone: it takes no connection of its own and
// neither begins nor commits a transaction. Several events go in one statement; a caller passes
// several only when they record one moment of its transaction. An event that writes no row
// (audit.Event.Row) fails the call before anything is written.
func AppendAudit(ctx context.Context, tx pgx.Tx, events ...audit.Event) error {
	if len(events) == 0 {
		return nil
	}
	n := len(events)
	kinds, actors, details := make([]string, n), make([]string, n), make([]string, n)
	enrollments, requests, grants, times := make([]*string, n), make([]*string, n), make([]*string, n), make([]*string, n)
	for i, e := range events {
		row, err := e.Row()
		if err != nil {
			return err
		}
		kinds[i], actors[i], details[i] = string(row.Kind), row.Actor, string(row.Detail)
		enrollments[i], requests[i], grants[i] = column(row.EnrollmentID), column(row.RequestID), column(row.GrantID)
		if times[i], err = renderedTimes(row.Times); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, appendAudit, kinds, enrollments, requests, grants, actors, details, times)
	return err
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
