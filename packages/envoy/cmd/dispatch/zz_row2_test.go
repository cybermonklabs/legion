package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestZZTesterLostRowForms(t *testing.T) {
	database, corpus := seedV1Lists(t, issuelistseed.Production)
	var every []string
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(key) from issues`).Scan(&every); err != nil {
		t.Fatal(err)
	}
	writeV1Priority(t, database, "zz-every", every...)
	var members int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from priority_members where priority_id = 'zz-every' and own`).Scan(&members); err != nil || members != len(every) {
		t.Fatalf("zz-every has %d members of %d: %v", members, len(every), err)
	}
	execV1(t, database, "analyze", `analyze`)
	roster := startV1Roster(t, v1SessionRoutes(t, database))
	pair := startV1ListPair(t, database.Pool.Config().ConnString(), os.Getenv(v1CompareBaseServerEnv), roster, corpus.PinnedBy)
	read := func(p *dispatchProcess, q string) v1Answer {
		return pair.reader.read(t, p, v1CompareRead{name: q, path: "/api/v1/issues" + q})
	}
	lose := func(key string) {
		execV1(t, database, "keep the row", `create table zz_kept as select * from issue_resolved where issue_key = $1::text`, key)
		execV1(t, database, "lose the row", `delete from issue_resolved where issue_key = $1`, key)
	}
	give := func() {
		execV1(t, database, "put the row back", `insert into issue_resolved select * from zz_kept`)
		execV1(t, database, "drop the kept row", `drop table zz_kept`)
	}

	for _, filter := range []string{"?project=" + corpus.LargestProject, "?advances=zz-every"} {
		listed := v1Listed(t, filter, read(pair.base, filter).body)
		for _, place := range []struct {
			name string
			at   int
		}{{"read before the first write", 7}, {"a later one", 300}} {
			key := listed[place.at].Key
			page := fmt.Sprintf("%s&limit=50&offset=%d", filter, place.at-5)
			lose(key)
			for _, q := range []string{filter, page} {
				head, base := read(pair.head, q), read(pair.base, q)
				early := head.status == 200 && head.cut != nil && v1WholeIssues(head.body) == 50 && bytes.HasPrefix(base.body, head.body)
				whole := head.status == 500 && head.cut == nil
				want := whole
				if q == filter && place.at >= 50 {
					want = early
				}
				fmt.Printf("ZL refused, %s lost (%s of %d), %s: base %d, head %d cut %v after %d whole issues, line %v; as worded: %v\n",
					key, place.name, len(listed), q, base.status, head.status, head.cut, v1WholeIssues(head.body), strings.Contains(v1RequestLine(t, pair.head, head.agent), " aborted=true"), want)
				if !want || base.status != 200 || base.cut != nil {
					t.Errorf("%s: not refused as worded", q)
				}
			}
			give()
			for _, q := range []string{filter, page} {
				head, base := read(pair.head, q), read(pair.base, q)
				if head.status != 200 || !bytes.Equal(head.body, base.body) {
					at := 0
					for at < min(len(head.body), len(base.body)) && head.body[at] == base.body[at] {
						at++
					}
					t.Errorf("%s: differs once the row is back, at byte %d: head %q, base %q", q, at, head.body[max(0, at-80):min(len(head.body), at+80)], base.body[max(0, at-80):min(len(base.body), at+80)])
				} else {
					fmt.Printf("ZL with the row back, %s: the same %d bytes\n", q, len(head.body))
				}
			}
			var value string
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(priority::text, 'none') from issue_resolved where issue_key = $1`, key).Scan(&value); err != nil {
				t.Fatal(err)
			}
			cut := "as_of=" + url.QueryEscape(corpus.AfterEveryUpdate.UTC().Format(time.RFC3339))
			lose(key)
			for _, q := range []string{filter + "&" + cut, page + "&" + cut, filter + "&priority=" + value + "&" + cut, "?priority=" + value + "&limit=50&" + cut} {
				head, base := read(pair.head, q), read(pair.base, q)
				same := head.status == base.status && head.cut == nil && base.cut == nil && bytes.Equal(head.body, base.body)
				fmt.Printf("ZL at a cut, %s lost, %s: base %d %d bytes, head %d %d bytes, holds it: %v, same %v\n", key, q, base.status, len(base.body), head.status, len(head.body), bytes.Contains(head.body, []byte(`"key":"`+key+`"`)), same)
				if head.status != 200 || base.status != 200 {
					fmt.Printf("ZL at a cut, %s, not 200: base %.160s | head %.160s\n", q, base.body, head.body)
				}
				if !same {
					t.Errorf("%s: differs at a cut", q)
				}
			}
			give()
		}
	}

	var key, value string
	if err := database.Pool.QueryRow(t.Context(), `select i.key, r.priority::text from issues i join issue_resolved r on r.issue_key = i.key where i.closed_at is null and r.priority is not null order by i.key limit 1`).Scan(&key, &value); err != nil {
		t.Fatal(err)
	}
	execV1(t, database, "no other issue has a route", `update issues set route = null where route is not null and key <> $1`, key)
	execV1(t, database, "no session holds an issue", `update issues set claimed_by = null, claimed_at = null where claimed_by is not null`)
	execV1(t, database, "this issue has a route", `update issues set route = 'role:implementer' where key = $1`, key)
	roster.down.Store(true)
	testwait.Until(t, "both servers to see the listener down", func() (string, bool) {
		h, b := read(pair.head, "?route_status=live"), read(pair.base, "?route_status=live")
		return fmt.Sprintf("%d %d", h.status, b.status), h.status == 503 && b.status == 503
	})
	for _, lost := range []bool{false, true} {
		if lost {
			lose(key)
		}
		for _, more := range []string{"", "&limit=50"} {
			q := "?priority=" + value + "&route_status=live" + more
			head, base := read(pair.head, q), read(pair.base, q)
			var empty bool
			if more == "" {
				empty = strings.TrimSpace(string(head.body)) == "[]"
			} else {
				var page struct {
					Issues []any
					Total  int
				}
				empty = json.Unmarshal(head.body, &page) == nil && page.Issues != nil && len(page.Issues) == 0 && page.Total == 0
			}
			fmt.Printf("ZL no listener, only %s has a route, its row lost: %v, %s: base %d %.60s, head %d %.60s\n", key, lost, q, base.status, base.body, head.status, head.body)
			if base.status != 503 || lost && (head.status != 200 || !empty) || !lost && head.status != 503 {
				t.Errorf("%s: not as worded", q)
			}
		}
	}
}
