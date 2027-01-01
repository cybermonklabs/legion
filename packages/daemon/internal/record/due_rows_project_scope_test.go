package record

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/pgplan"
	"github.com/jackc/pgx/v5"
)

func TestTheDueReadsProbeOnlyTheirOwnProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	due := time.Now().UTC().Add(-time.Hour)
	seedHeldFixture(ctx, t, st,
		heldFixtureStatement{`alter table outbox set (autovacuum_enabled = false)`, nil},
		heldFixtureStatement{`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select case when i % 8 = 0 then 'notice' else 'dispatch_message' end,
				'OTHER' || (i % 100)::text || '-' || i, '{}'::jsonb, 0, $1, ''
			from generate_series(1, 24000) i`, []any{due}},
		heldFixtureStatement{`analyze outbox`, nil},
		heldFixtureStatement{`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select case when i % 2 = 0 then 'task_attestation_read' else 'issue_suspend' end, 'OTHR' || i || '-1', '{}'::jsonb, 0, $1, ''
			from generate_series(1, 4000) i`, []any{due}},
		heldFixtureStatement{`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', 'LEGION-100', '{"op":"start","role":"implementer","needsSlot":true}'::jsonb, 0, $1, '')`, []any{due}},
		heldFixtureStatement{`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-100', 'LEGION-100', 'LEGION', 'fixture', 'implementing', 1, 'in_progress', '000100', 0)`, nil},
		heldFixtureStatement{`insert into slots (issue, index, admitted_at) values ('LEGION-100', 1, now())`, nil})
	var common string
	must(t, st.Pool().QueryRow(ctx, `select concat_ws(' ', n_distinct, most_common_freqs)
		from pg_stats where tablename = 'outbox' and attname = 'kind'`).Scan(&common))
	if common != "2 {0.875,0.125}" {
		t.Fatalf("kind statistics are %q, want two most common values at 7/8 and 1/8", common)
	}
	s := NewStore()
	now := time.Now().UTC()
	for _, c := range []struct {
		name string
		call func(pgx.Tx) error
	}{
		{"DueRows/project", func(tx pgx.Tx) error {
			rows, err := s.DueRows(ctx, tx, "LEGION", "", nil, now)
			if err == nil && (len(rows) != 1 || rows[0].Issue != "LEGION-100") {
				t.Errorf("DueRows/project = %+v, want the start of LEGION-100", rows)
			}
			return err
		}},
		{"DueRows/issue", func(tx pgx.Tx) error {
			rows, err := s.DueRows(ctx, tx, "LEGION", "LEGION-100", nil, now)
			if err == nil && len(rows) != 1 {
				t.Errorf("DueRows/issue = %+v, want the start of LEGION-100", rows)
			}
			return err
		}},
		{"HeldRows", func(tx pgx.Tx) error { _, err := s.HeldRows(ctx, tx, "LEGION", "", now); return err }},
	} {
		meter := pgplan.New(t, "outbox")
		inTx(t, st, func(tx pgx.Tx) { must(t, c.call(meter.Tx(tx))) })
		statements := meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("%s: captured %d statements, want one", c.name, len(statements))
		}
		for _, measured := range statements[0].Measured {
			for _, scan := range pgplan.IndexScans(t, measured.Plan, "outbox") {
				projectKeyed := strings.HasPrefix(scan.Index, "outbox_project_") || scan.Index == "outbox_pause_due"
				if projectKeyed && !strings.Contains(scan.IndexCond, "project =") {
					t.Errorf("%s %s plan reads %s with no equality on project (%s)", c.name, measured.Form, scan.Index, scan.IndexCond)
				}
			}
			t.Logf("%s form=%s rows_read=%d\n%s", c.name, measured.Form, measured.RowsRead, pgplan.Outline(t, measured.Plan))
		}
	}
}

type heldFixtureStatement struct {
	sql  string
	args []any
}

func seedHeldFixture(ctx context.Context, t *testing.T, st *store.Store, statements ...heldFixtureStatement) {
	t.Helper()
	for _, s := range statements {
		if _, err := st.Pool().Exec(ctx, s.sql, s.args...); err != nil {
			t.Fatalf("seed %q: %v", s.sql, err)
		}
	}
}
