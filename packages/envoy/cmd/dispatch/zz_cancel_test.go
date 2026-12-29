package main

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func TestZZTesterCancelledCloses(t *testing.T) {
	database, corpus := seedV1Lists(t, issuelistseed.Tenfold)
	server := startV1ListServer(t, database.Pool.Config().ConnString(), os.Getenv(v1CompareHeadServerEnv), startV1Roster(t, v1SessionRoutes(t, database)))
	member := regexp.MustCompile(`,"cancelled_close_seq":[0-9]+`)
	lists := []string{"", "project=" + corpus.LargestProject, "status=done", "project=" + corpus.LargestProject + "&limit=250&status=done", "advances=" + corpus.Priorities[0].ID}
	round := func(name string) {
		for _, q := range lists {
			var ms []float64
			keys := 0
			for k := range 9 {
				read := readV1List(t, server, q, fmt.Sprintf("zz-cancel/%s/%s/%d", name, q, k))
				if read.status != 200 || read.cut != "" {
					t.Errorf("%s ?%s: status %d, cut %q", name, q, read.status, read.cut)
				}
				keys = read.keys
				if k > 0 {
					ms = append(ms, read.databaseMS)
				}
			}
			slices.Sort(ms)
			answer, err := server.trySend("GET", "/api/v1/issues?"+q, "", asUser(issuelistseed.Login(0)))
			if err != nil {
				t.Fatal(err)
			}
			fmt.Printf("ZC %s ?%s: %d issues, %d cancelled_close_seq, db_ms median %.0f, highest %.0f\n", name, q, keys, len(member.FindAll(answer.body, -1)), (ms[3]+ms[4])/2, ms[7])
		}
	}
	round("no cancelled close")
	for _, share := range []int{10, 2} {
		n := execV1(t, database, "cancel closes", `
			update events e set payload = e.payload || '{"close": {"disposition": "cancelled"}}'::jsonb
			where e.id in (
				select (select c.id from events c where c.issue_key = i.key and c.type = 'issue.closed' order by c.seq desc limit 1)
				from issues i where i.status = 'done' and i.number % $1 = 0
			)`, share)
		round(fmt.Sprintf("one closed issue in %d cancelled (%d), statistics from before", share, n))
		execV1(t, database, "analyze", `analyze events`)
		round(fmt.Sprintf("one closed issue in %d cancelled (%d), analyzed", share, n))
	}
}
