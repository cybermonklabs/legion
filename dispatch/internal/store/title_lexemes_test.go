package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store/searchtest"
)

func TestTitleLexemesFollowEveryTitle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedCoreWithADefaultAssignee(t, store)
	for key, title := range map[string]string{
		"CORE-1": "Calibrate the astrolabes",
		"CORE-2": "the and of",
		"CORE-3": "Core 3 notes",
		"CORE-4": "see /srv/a_b_c_d_e_f_g_h_i_j_k_l_m_n_o_p_q_r.txt",
	} {
		if _, err := store.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'CORE', substr($1, 6)::int, $2, '{"kind":"user","id":"alice"}', $1)`, key, title); err != nil {
			t.Fatalf("insert %s: %v", key, err)
		}
	}
	for key, want := range map[string]string{
		"CORE-1": "{astrolab,calibr}",
		"CORE-2": "{}",
		"CORE-3": "{3,core,note}",
	} {
		var got string
		if err := store.Pool.QueryRow(ctx, `select title_lexemes::text from issues where key = $1`, key).Scan(&got); err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		if got != want {
			t.Errorf("%s title_lexemes = %s, want %s", key, got, want)
		}
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-5', 'CORE', 5, $1, '{"kind":"user","id":"alice"}', 'CORE-5'),
		       ('CORE-6', 'CORE', 6, 'Launch window settlement', '{"kind":"user","id":"alice"}', 'CORE-6')`,
		searchtest.DistinctWords(100_000, "\n")); err != nil {
		t.Fatalf("insert two more: %v", err)
	}
	var opening bool
	if err := store.Pool.QueryRow(ctx, `select 'w000001' = any(title_lexemes) and not 'w099999' = any(title_lexemes) from issues where key = 'CORE-5'`).Scan(&opening); err != nil {
		t.Fatalf("read CORE-5: %v", err)
	}
	if !opening {
		t.Error("CORE-5's title_lexemes are not the opening its bounded vector indexes")
	}
	if _, err := store.Pool.Exec(ctx, `update issues set title = 'Recalibrated windows' where key = 'CORE-1'`); err != nil {
		t.Fatalf("retitle: %v", err)
	}
	var stale []string
	rows, err := store.Pool.Query(ctx, `
		select key from issues
		 where title_lexemes is distinct from title_lexemes(title)
		 order by key`)
	if err != nil {
		t.Fatalf("compare title_lexemes with the titles: %v", err)
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("scan: %v", err)
		}
		stale = append(stale, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("compare title_lexemes with the titles: %v", err)
	}
	if len(stale) != 0 {
		t.Errorf("title_lexemes do not hold their titles' lexemes on %v", stale)
	}
}
