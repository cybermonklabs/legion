package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
)

//go:embed owed_starts.sql
var owedStarts string

//go:embed resumed_starts.sql
var resumedStarts string

const idleReleaseRemoved = "idle_release_removed"

type fields map[string]json.RawMessage

type derivedStart struct {
	cause   string
	issue   string
	stood   *int64
	payload fields
}

type queuedStart struct {
	id             int64
	issue          string
	payload, delay fields
}

type derivations struct {
	rows, causes, payloads []string
	differ                 map[string][]string
}

func (c *comparison) deriveStarts(ctx context.Context) (*derivations, error) {
	derived := &derivations{rows: []string{}, causes: []string{}, payloads: []string{}, differ: map[string][]string{}}
	var stands bool
	if err := c.was.QueryRow(ctx, "select to_regclass('outbox') is not null").Scan(&stands); err != nil || !stands {
		return derived, err
	}
	var owed []derivedStart
	if c.causes(obsoleteHolds) {
		var episodes string
		if err := c.is.QueryRow(ctx, `select coalesce(jsonb_object_agg(o.subject, o.episode), '{}')::text from core_live_obligations o
			join issues i on i.key = o.issue and i.project = o.project and i.generation = o.generation where o.core = 'workflow' and o.kind = 'step'`).Scan(&episodes); err != nil {
			return nil, err
		}
		starts, err := readDerived(ctx, c.was, obsoleteHolds, owedStarts, episodes)
		if err != nil {
			return nil, err
		}
		owed = append(owed, starts...)
	}
	if c.causes(idleReleaseRemoved) {
		starts, err := readDerived(ctx, c.was, idleReleaseRemoved, resumedStarts)
		if err != nil {
			return nil, err
		}
		owed = append(owed, starts...)
	}
	if len(owed) == 0 {
		return derived, nil
	}
	rows, err := c.was.Query(ctx, "select id from outbox where kind = 'supervise'")
	if err != nil {
		return nil, err
	}
	stood, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	queued, err := readQueuedStarts(ctx, c.is)
	if err != nil {
		return nil, err
	}
	for _, start := range queued {
		var closest []string
		old := slices.Contains(stood, start.id)
		for _, from := range owed {
			if from.stood == nil && (old || from.issue != start.issue) || from.stood != nil && *from.stood != start.id {
				continue
			}
			differ := from.differs(start)
			if len(differ) == 0 {
				closest = nil
				payload, err := json.Marshal(from.payload)
				if err != nil {
					return nil, err
				}
				derived.rows, derived.causes, derived.payloads = append(derived.rows, start.row()), append(derived.causes, from.cause), append(derived.payloads, string(payload))
				break
			}
			if closest == nil || len(differ) < len(closest) {
				closest = differ
			}
		}
		if closest != nil {
			derived.differ[start.row()] = closest
		}
	}
	return derived, nil
}

func readDerived(ctx context.Context, conn *pgx.Conn, cause, query string, arguments ...any) ([]derivedStart, error) {
	rows, err := conn.Query(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(from pgx.CollectableRow) (derivedStart, error) {
		start := derivedStart{cause: cause}
		err := from.Scan(&start.issue, &start.stood, &start.payload)
		return start, err
	})
}

func readQueuedStarts(ctx context.Context, conn *pgx.Conn) ([]queuedStart, error) {
	rows, err := conn.Query(ctx, `select id, issue, payload, to_jsonb(outbox) - array['id', 'kind', 'issue', 'project', 'payload', 'created_at', 'next_at']
			|| case when next_at > now() then jsonb_build_object('next_at', next_at) else '{}' end
		from outbox where kind = 'supervise' and payload->>'op' = 'start'`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(from pgx.CollectableRow) (queuedStart, error) {
		var start queuedStart
		err := from.Scan(&start.id, &start.issue, &start.payload, &start.delay)
		return start, err
	})
}

func (s derivedStart) differs(from queuedStart) []string {
	var differ []string
	for name, value := range s.payload {
		if string(from.payload[name]) != string(value) {
			differ = append(differ, "payload."+name)
		}
	}
	for name := range from.payload {
		if _, derived := s.payload[name]; !derived {
			differ = append(differ, "payload."+name)
		}
	}
	for name, value := range from.delay {
		if s.stood == nil && !slices.Contains([]string{"null", `""`, "0"}, string(value)) {
			differ = append(differ, name)
		}
	}
	slices.Sort(differ)
	return differ
}

func (s queuedStart) row() string { return strconv.FormatInt(s.id, 10) }

func (d *derivations) differences(names *names, table, row string) []word {
	var of struct{ ID json.Number }
	if d == nil || table != "outbox" || json.Unmarshal([]byte(row), &of) != nil {
		return nil
	}
	return names.columns(d.differ[of.ID.String()])
}
