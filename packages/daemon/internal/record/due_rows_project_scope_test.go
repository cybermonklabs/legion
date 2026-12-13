package record

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// TestTheDueReadsProbeOnlyTheirOwnProject holds the due reads' per-issue probes (outboxInOrder's
// earlier rows, outboxLaneFree's running row) to their own project under the statistics that once
// sent them across projects: statistics in which every kind is a most common value, so the planner
// believes no lifecycle row exists, and outbox_project_kind_due, whose predicate holds the
// lifecycle kinds alone, answers `kind = 'issue_branch'` for nothing by skipping over its leading
// project column. CI's analyze of the 50,003-row plan fixture sampled such statistics now and then,
// and DueRows and HeldRows then probed every project's issue_branch, issue_release and lifecycle
// rows for each start. Production holds the same statistics whenever lifecycle rows come after the
// last analyze.
//
// Here they come after it, so the plan depends on no sample. The analyze reads all 24,000 rows (a
// sample of 300 times the default statistics target, 100, is the whole table) and finds two kinds at
// frequencies 7/8 and 1/8: exact in a float4, so their sum is 1 and the estimate for any other kind
// is zero. Autovacuum is off for the table, so no analyze follows. Then come two thousand
// issue_branch and two thousand issue_release rows of other projects, and this project's start
// with its slot. The test refuses any scan of a project-keyed index whose condition holds no
// equality on project.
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
			select case when i % 2 = 0 then 'issue_branch' else 'issue_release' end, 'OTHR' || i || '-1', '{}'::jsonb, 0, $1, ''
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
