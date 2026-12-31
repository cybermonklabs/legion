package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTheChildArchitectRetryWayBackKeepsOtherProjectsAndWork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedStore(t).Pool()

	const retry = `{"op":"start","role":"architect","tree":"LEGION-1","generation":3,"retryFailedLaunch":7}`
	const failed = `{"kind":"worker-died","role":"architect","childArchitectFailure":{"generation":3,"launch":7}}`
	const notice = `{"kind":"worker-died","role":"tester"}`
	const kept = `{"message":"m","payload":"{\"kind\":\"worker-died\",\"role\":\"architect\",\"claim\":\"legion-legion-legion-2-task-local\"}","dedupe_key":"k"}`
	rows := []struct {
		name, kind, issue, payload, first string
		remove                            bool
		keepsFirst                        bool
		id                                int64
		before                            string
		after                             string
	}{
		{name: "automatic retry", kind: "supervise", issue: "LEGION-2", payload: retry, remove: true},
		{name: "failed architect notice", kind: "notice", issue: "LEGION-2", payload: failed, remove: true},
		{name: "ordinary start", kind: "supervise", issue: "LEGION-2", payload: `{"op":"start","role":"architect","tree":"LEGION-1","generation":3}`},
		{name: "ordinary failure notice", kind: "notice", issue: "LEGION-2", payload: notice,
			first: `{"message":"m","payload":"{\"kind\":\"worker-died\",\"role\":\"tester\"}","dedupe_key":"k"}`, keepsFirst: true},
		{name: "named architect worker failure", kind: "notice", issue: "LEGION-2",
			payload: `{"kind":"worker-died","role":"architect","claim":"legion-legion-legion-2-task-local"}`,
			after:   `{"kind": "worker-died", "role": "architect"}`},
		{name: "named architect worker failure with a kept first publish", kind: "notice", issue: "LEGION-2",
			payload: `{"kind":"worker-died","role":"architect","claim":"legion-legion-legion-2-task-local"}`, first: kept,
			after: `{"kind": "worker-died", "role": "architect"}`},
		{name: "another project's named architect worker failure", kind: "notice", issue: "OTHER-2",
			payload: `{"kind":"worker-died","role":"architect","claim":"legion-other-other-2-task-local"}`, first: kept, keepsFirst: true},
		{name: "different project retry", kind: "supervise", issue: "OTHER-2", payload: retry},
		{name: "same prefix project notice", kind: "notice", issue: "LEGIONX-2", payload: failed},
	}
	for i := range rows {
		row := &rows[i]
		if err := pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, first_publish)
			values ($1, $2, $3::jsonb, 0, now(), '', nullif($4, '')::jsonb) returning id, payload::text`,
			row.kind, row.issue, row.payload, row.first).Scan(&row.id, &row.before); err != nil {
			t.Fatalf("seed %s: %v", row.name, err)
		}
	}

	check := func(after bool) {
		t.Helper()
		want := func(name, got, before string, removed bool, err error) {
			t.Helper()
			if after && removed {
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Errorf("%s after rollback = %q (%v), want no row", name, got, err)
				}
			} else if err != nil || got != before {
				t.Errorf("%s = %q (%v), want its original payload %q", name, got, err, before)
			}
		}
		for _, row := range rows {
			var got string
			var first *string
			err := pool.QueryRow(ctx, `select payload::text, first_publish::text from outbox where id = $1`, row.id).Scan(&got, &first)
			expected := row.before
			if after && row.after != "" {
				expected = row.after
			}
			want(row.name, got, expected, row.remove, err)
			if err != nil || row.first == "" {
				continue
			}
			if keeps := first != nil; keeps != (row.keepsFirst || !after) {
				t.Errorf("%s keeps its first publish %t (%v), want %t", row.name, keeps, first, row.keepsFirst || !after)
			}
		}
	}
	check(false)
	statement := procedureSQL(t, "child_architect_retry_way_back.sql", "LEGION")
	for range 2 {
		if _, err := pool.Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run child architect retry way back: %v", err)
		}
		check(true)
	}
}
