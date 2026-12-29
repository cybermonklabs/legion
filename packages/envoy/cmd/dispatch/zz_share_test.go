package main

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func zzVacuum(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `vacuum (analyze) events`); err != nil {
		t.Fatal(err)
	}
}

func TestZZTesterCancelledShares(t *testing.T) {
	database, _ := seedV1Lists(t, issuelistseed.Tenfold)
	zzVacuum(t, database)
	texts := api.ZZTexts()
	shown := map[string]bool{}
	for _, share := range []int{0, 5, 10, 15, 20, 25, 35, 50} {
		n := execV1(t, database, "cancel closes", `
			update events e set payload = e.payload || '{"close": {"disposition": "cancelled"}}'::jsonb
			where e.payload #>> '{close,disposition}' is distinct from 'cancelled' and e.id in (
				select (select c.id from events c where c.issue_key = i.key and c.type = 'issue.closed' order by c.seq desc limit 1)
				from issues i where i.status = 'done' and hashtext(i.key) & 1023 < $1 * 1024 / 100
			)`, share)
		zzVacuum(t, database)
		var cancelled int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled'`).Scan(&cancelled); err != nil {
			t.Fatal(err)
		}
		_ = n
		for _, size := range []int{50, 250, 4000} {
			var keys []string
			if err := database.Pool.QueryRow(t.Context(), `select array_agg(key) from (select key from issues where status = 'done' order by created_at desc, key limit $1) k`, size).Scan(&keys); err != nil {
				t.Fatal(err)
			}
			settings := api.ZZSettings
			if size == 4000 {
				settings = api.ZZStreamSettings
			}
			for _, name := range slices.Sorted(maps.Keys(texts)) {
				var ms []float64
				var plan []string
				for try := range 8 {
					tx, err := database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					if _, err := tx.Exec(t.Context(), settings); err != nil {
						t.Fatal(err)
					}
					rows, err := tx.Query(t.Context(), "explain (analyze, buffers, timing off) "+texts[name], keys)
					if err != nil {
						t.Fatal(err)
					}
					plan, err = pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatal(err)
					}
					_ = tx.Rollback(t.Context())
					total := 0.0
					for _, line := range plan {
						for _, prefix := range []string{"Planning Time: ", "Execution Time: "} {
							if value, found := strings.CutPrefix(strings.TrimSpace(line), prefix); found {
								one, _ := strconv.ParseFloat(strings.TrimSuffix(value, " ms"), 64)
								total += one
							}
						}
					}
					if try > 0 {
						ms = append(ms, total)
					}
				}
				slices.Sort(ms)
				var part []string
				for at, line := range plan {
					if strings.Contains(line, "events_cancelled_close") || strings.Contains(line, "later") || strings.Contains(line, "events c") {
						part = append(part, strings.TrimSpace(plan[max(at-1, 0)])+" > "+strings.TrimSpace(line))
					}
				}
				form := strings.Join(part, " ;; ")
				fmt.Printf("ZC share %d%% (%d cancelled), %d keys, %s: median %.1f ms, highest %.1f\n", share, cancelled, size, name, ms[3], ms[6])
				short := name + strconv.Itoa(size) + strings.Join(strings.FieldsFunc(form, func(r rune) bool { return r >= '0' && r <= '9' }), "")
				if name[0] != '2' && !shown[short] {
					shown[short] = true
					fmt.Printf("ZC   plan: %s\n", form)
				}
			}
		}
	}
}
