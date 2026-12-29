package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func TestZZTesterCloseHistories(t *testing.T) {
	database, corpus := seedV1Lists(t, issuelistseed.Production)
	last := `(select c.id from events c where c.issue_key = i.key and c.type = 'issue.closed' order by c.seq desc limit 1)`
	mark := func(what, disposition, groups string) {
		n := execV1(t, database, what, `update events e set payload = e.payload || jsonb_build_object('close', jsonb_build_object('disposition', $1::text))
			where e.id in (select `+last+` from issues i where i.status = 'done' and hashtext(i.key) & 7 in (`+groups+`))`, disposition)
		fmt.Printf("ZH %s: %d\n", what, n)
	}
	again := func(what, disposition, groups string) {
		n := execV1(t, database, what, `insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
			select e.issue_key, i.last_seq + 1, e.type, e.actor, e.payload || jsonb_build_object('close', jsonb_build_object('disposition', $1::text)), false, now(), e.created_at
			from issues i join events e on e.id = `+last+` where i.status = 'done' and hashtext(i.key) & 7 in (`+groups+`)`, disposition)
		execV1(t, database, what+", the issue", `update issues i set last_seq = last_seq + 1 where i.status = 'done' and hashtext(i.key) & 7 in (`+groups+`)`)
		fmt.Printf("ZH %s: %d\n", what, n)
	}
	mark("last close cancelled", "cancelled", "0,1,3,4")
	mark("last close verified", "verified", "5")
	again("closed again, not cancelled", "verified", "1")
	again("closed again, cancelled", "cancelled", "2,3")
	fmt.Printf("ZH opened again: %d\n", execV1(t, database, "opened again", `update issues i set status = 'todo', closed_at = null where i.status = 'done' and hashtext(i.key) & 7 = 4`))
	execV1(t, database, "analyze", `analyze`)

	want := map[string]int64{}
	rows, err := database.Pool.Query(t.Context(), `select i.key, c.seq from issues i cross join lateral (
			select e.seq, e.payload from events e where e.issue_key = i.key and e.type = 'issue.closed' order by e.seq desc limit 1
		) c where i.status = 'done' and c.payload -> 'close' ->> 'disposition' = 'cancelled'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key string
		var seq int64
		if err := rows.Scan(&key, &seq); err != nil {
			t.Fatal(err)
		}
		want[key] = seq
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("ZH issues whose last close cancels, by SQL: %d\n", len(want))

	pair := startV1ListPair(t, database.Pool.Config().ConnString(), os.Getenv(v1CompareBaseServerEnv), startV1Roster(t, v1SessionRoutes(t, database)), corpus.PinnedBy)
	gone := regexp.MustCompile(`,"(eligible":(true|false)|unmet_blockers":\[[^\]]*\])`)
	largest, priority := v1Query("project", corpus.LargestProject), v1Query("advances", corpus.Priorities[0].ID)
	same, all, answered, cuts := 0, 0, 0, 0
	seen := map[string]bool{}
	for _, q := range []string{
		"", "status=done", "status=todo", "open=true", "open=false", "order=rank", "pinned=true", "advances=any", "advances=none", "priority=1", "route_status=unknown",
		largest, largest + "&status=done", largest + "&order=rank", priority, priority + "&open=true", v1Query("parent", corpus.ParentOf20),
		"closed_since=2026-01-01T00:00:00Z", "updated_since=2026-01-01T00:00:00Z", v1Query("project", smallestProject(t, corpus)),
		"limit=50", "limit=250", "limit=250&offset=1000", "status=done&limit=50", "status=done&limit=250", "status=done&limit=250&offset=5000", largest + "&limit=250&status=done", priority + "&limit=250", "order=rank&limit=250",
	} {
		for _, gzip := range []bool{false, true} {
			for _, trees := range []bool{false, true} {
				read := v1CompareRead{name: "?" + q, path: "/api/v1/issues?" + q, gzip: gzip, trees: trees}
				head, base := pair.reader.read(t, pair.head, read), pair.reader.read(t, pair.base, read)
				all++
				cuts += len(gone.FindAll(base.body, -1))
				if gone.Match(head.body) {
					t.Errorf("?%s: the head's body holds a member that has left /api/v1", q)
				}
				if head.status == 200 && base.status == 200 && head.cut == nil && base.cut == nil && bytes.Equal(head.body, gone.ReplaceAll(base.body, nil)) {
					same++
				} else {
					t.Errorf("?%s gzip=%v trees=%v differs: head %d %v %d bytes, base %d %v %d bytes", q, gzip, trees, head.status, head.cut, len(head.body), base.status, base.cut, len(base.body))
				}
				type listed struct {
					Key    string `json:"key"`
					Cancel int64  `json:"cancelled_close_seq"`
				}
				var issues []listed
				if len(head.body) > 0 && head.body[0] == '{' {
					var page struct {
						Issues []listed `json:"issues"`
					}
					if err := json.Unmarshal(head.body, &page); err != nil {
						t.Fatal(err)
					}
					issues = page.Issues
				} else if err := json.Unmarshal(head.body, &issues); err != nil {
					t.Fatal(err)
				}
				for _, issue := range issues {
					if issue.Cancel != want[issue.Key] {
						t.Errorf("?%s: %s answers cancelled_close_seq=%d, want %d", q, issue.Key, issue.Cancel, want[issue.Key])
					}
					if issue.Cancel > 0 {
						answered++
						seen[issue.Key] = true
					}
				}
			}
		}
	}
	fmt.Printf("ZH %d of %d answers the same bytes once eligible and unmet_blockers are cut out of the base's (%d cuts); cancelled_close_seq stood on %d issues of these answers, %d different ones\n", same, all, cuts, answered, len(seen))
	if len(seen) != len(want) {
		t.Errorf("the answers hold %d of the %d issues whose last close cancels", len(seen), len(want))
	}
}
