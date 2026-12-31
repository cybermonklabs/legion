package store_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestScratchPlan(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	asked := time.Date(2026, 11, 22, 0, 0, 1, 0, time.UTC)
	for _, person := range []string{"bob@example.com", "ada@example.com"} {
		if err := st.KeepProjectStanding(ctx, person, "PUBP", store.ProjectStanding{Visibility: "public", Visible: true, AskedAt: asked}, nil); err != nil {
			t.Fatal(err)
		}
	}
	plan := func(when string) {
		rows, err := st.Pool.Query(ctx, `explain delete from project_standing where project = 'PUBP' and person <> '' and asked_at < now()`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			t.Logf("SCRATCH %s: %s", when, line)
		}
	}
	plan("two rows, never analyzed")
	for _, n := range []string{"20", "200", "2000"} {
		if _, err := st.Pool.Exec(ctx, `insert into project_standing (person, project, visibility, visible, asked_at) select 'p' || (g * 7919 % 100003) || '@example.com', case when g % 10 = 0 then 'PUBP' else 'P' || g % 50 end, 'public', true, now() - interval '1 hour' from generate_series(1, $1::int) g on conflict do nothing`, n); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool.Exec(ctx, `analyze project_standing`); err != nil {
			t.Fatal(err)
		}
		plan(n + " more rows, a tenth of this project")
	}
}
