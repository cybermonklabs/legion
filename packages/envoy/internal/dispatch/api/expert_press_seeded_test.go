package api

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	expertPressDatabaseEnv = "DISPATCH_EXPERT_PRESS_DATABASE_URL"
	expertPressScaleEnv    = "DISPATCH_EXPERT_PRESS_SCALE"
	expertPressResponses   = "DISPATCH_EXPERT_PRESS_RESPONSE_DIR"
	expertPressCloneDSN    = "postgres://legion_test@127.0.0.1:5433/dispatch_press_trace?sslmode=disable"
)

type expertPressSeedSubject struct {
	id, issueKey, option string
	rows                 int
}

func checkExpertPressCensus(t *testing.T, tx pgx.Tx, scale string) {
	t.Helper()
	// Exact totals from dispatch-seed's reportExpertPressCounts at the two
	// supported scales. Approximate graph and text-history projections are not gates.
	for _, table := range []struct {
		name          string
		reduced, full int
	}{
		{"issues", 16, 16_371},
		{"artifacts", 110, 110_090},
		{"asks", 12, 11_804},
		{"comments", 211, 210_709},
		{"messages", 35, 34_551},
		{"refs", 992, 991_424},
		{"block_refs", 1_303, 1_303_188},
		{"events", 1_671, 1_671_455},
		{"document_blocks", 4_460, 4_460_000},
		{"artifact_versions", 602, 602_385},
	} {
		want := table.full
		if scale == "0.001" {
			want = table.reduced
		}
		var got int
		if err := tx.QueryRow(t.Context(), "select count(*) from "+pgx.Identifier{"public", table.name}.Sanitize()).Scan(&got); err != nil {
			t.Fatalf("count seeded %s: %v", table.name, err)
		}
		if got != want {
			t.Fatalf("expert-press scale %s: %s has %d rows, want %d; use a fresh clone of the seed", scale, table.name, got, want)
		}
		t.Logf("seed_census %s=%d", table.name, got)
	}
	var profile bool
	if err := tx.QueryRow(t.Context(), `
		select exists (select from people where email = 'seed-reader@dispatch.invalid')
			and (select count(*) from projects where visibility = 'private' and key in ('SEED9', 'SEED10')) = 2
			and to_regclass('public.text_trees') is not null
			and to_regclass('public.message_deliveries') is not null
	`).Scan(&profile); err != nil {
		t.Fatalf("check expert-press profile and route tables: %v", err)
	}
	if !profile {
		t.Fatal("the expert-press reader, private projects or route tables are missing")
	}
}

func rankExpertPressSubjects(t *testing.T, tx pgx.Tx, subjects string) []expertPressSeedSubject {
	t.Helper()
	// Use the seed report's lower median and maximum, ordered by (rows, id).
	rows, err := tx.Query(t.Context(), `
		with subjects (id, issue_key, option_label, n) as (`+subjects+`), ranked as (
			select *, row_number() over (order by n, id) as pos, count(*) over () as total from subjects
		)
		select id, issue_key, option_label, n from ranked where pos in ((total + 1) / 2, total) order by pos`)
	if err != nil {
		t.Fatalf("rank expert-press subjects: %v", err)
	}
	selected, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (expertPressSeedSubject, error) {
		var subject expertPressSeedSubject
		err := row.Scan(&subject.id, &subject.issueKey, &subject.option, &subject.rows)
		return subject, err
	})
	if err != nil {
		t.Fatalf("read ranked expert-press subjects: %v", err)
	}
	if len(selected) != 2 {
		t.Fatalf("found %d distinct expert-press subjects, want a typical and a busy subject", len(selected))
	}
	return selected
}
