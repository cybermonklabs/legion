package main

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func TestZZTesterPageAtAQuarter(t *testing.T) {
	database, corpus := seedV1Lists(t, issuelistseed.Tenfold)
	exec := func(what, statement string) {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("vacuum", `vacuum (analyze)`)
	server := startV1ListServer(t, database.Pool.Config().ConnString(), os.Getenv(v1CompareHeadServerEnv), startV1Roster(t, v1SessionRoutes(t, database)))
	round := func(name string) {
		var cancelled int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled'`).Scan(&cancelled); err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{"limit=50", "status=done&limit=50", "status=done&limit=250", v1Query("project", corpus.LargestProject) + "&limit=250&status=done"} {
			var ms []float64
			for k := range 21 {
				read := readV1List(t, server, q, fmt.Sprintf("zz-quarter/%s/%s/%d", name, q, k))
				if read.status != 200 {
					t.Errorf("%s ?%s: status %d", name, q, read.status)
				}
				if k > 0 {
					ms = append(ms, read.databaseMS)
				}
			}
			slices.Sort(ms)
			fmt.Printf("ZQ %s (%d cancelled) ?%s: db_ms median %.0f, p95 %.0f, highest %.0f\n", name, cancelled, q, ms[9], ms[18], ms[19])
		}
	}
	round("none")
	exec("no autovacuum", `alter table events set (autovacuum_enabled = false)`)
	for _, share := range []int{10, 25, 50} {
		execV1(t, database, "cancel closes", `
			update events e set payload = e.payload || '{"close": {"disposition": "cancelled"}}'::jsonb
			where e.payload #>> '{close,disposition}' is distinct from 'cancelled' and e.id in (
				select (select c.id from events c where c.issue_key = i.key and c.type = 'issue.closed' order by c.seq desc limit 1)
				from issues i where i.status = 'done' and hashtext(i.key) & 1023 < $1 * 1024 / 100
			)`, share)
		exec("analyze", `analyze events`)
		round(fmt.Sprintf("%d%%, not vacuumed", share))
		exec("vacuum", `vacuum (analyze) events`)
		round(fmt.Sprintf("%d%%, vacuumed", share))
	}
}
