package main

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func TestZZTesterLostRow(t *testing.T) {
	database, corpus := seedV1Lists(t, issuelistseed.Production)
	execV1(t, database, "analyze", `analyze`)
	pair := startV1ListPair(t, database.Pool.Config().ConnString(), os.Getenv(v1CompareBaseServerEnv), startV1Roster(t, v1SessionRoutes(t, database)), corpus.PinnedBy)
	type answer struct {
		status int
		cut    bool
		issues []map[string]any
		total  int
		body   string
	}
	read := func(p *dispatchProcess, q string) answer {
		got := pair.reader.read(t, p, v1CompareRead{name: q, path: "/api/v1/issues" + q})
		a := answer{status: got.status, cut: got.cut != nil, body: string(got.body[:min(90, len(got.body))])}
		if a.status == 200 && !a.cut {
			if strings.HasPrefix(string(got.body), "[") {
				if err := json.Unmarshal(got.body, &a.issues); err != nil {
					t.Fatal(err)
				}
				a.total = len(a.issues)
			} else {
				var page struct {
					Issues []map[string]any
					Total  int
				}
				if err := json.Unmarshal(got.body, &page); err != nil {
					t.Fatal(err)
				}
				a.issues, a.total = page.Issues, page.Total
			}
		} else if a.cut {
			a.body = fmt.Sprintf("%d whole issues", v1WholeIssues(got.body))
		}
		return a
	}
	less := func(issues []map[string]any, key string) []map[string]any {
		return slices.DeleteFunc(slices.Clone(issues), func(issue map[string]any) bool { return issue["key"] == key })
	}
	for _, c := range []struct{ value, where string }{
		{"none", "r.priority is null"}, {"2", "r.priority = 2 and i.priority is null"}, {"1", "i.priority = 1"},
	} {
		first := read(pair.base, "?priority="+c.value+"&limit=50")
		var key string
		if err := database.Pool.QueryRow(t.Context(), `select i.key from issues i join issue_resolved r on r.issue_key = i.key where `+c.where+` and i.key = any($1) order by i.key limit 1`, keysOfZZ(first.issues)).Scan(&key); err != nil {
			t.Fatalf("an issue of priority=%s on the first page: %v", c.value, err)
		}
		project := key[:strings.LastIndex(key, "-")]
		execV1(t, database, "keep the row", `create table zz_kept as select * from issue_resolved where issue_key = $1`, key)
		_ = project
		execV1(t, database, "lose the row", `delete from issue_resolved where issue_key = $1`, key)
		for _, q := range []string{"?priority=" + c.value, "?priority=" + c.value + "&project=" + project, "?priority=" + c.value + "&order=rank", "?priority=" + c.value + "&open=true"} {
			head, base := read(pair.head, q), read(pair.base, q)
			want := less(base.issues, key)
			same := head.status == 200 && !head.cut && reflect.DeepEqual(head.issues, want)
			fmt.Printf("ZL lost %s, list %s: base %d with %d issues, head %d cut %v with %d; the base's less that one: %v\n", key, q, base.status, len(base.issues), head.status, head.cut, len(head.issues), same)
			if !same {
				t.Errorf("%s: not the base's less %s", q, key)
			}
		}
		for _, q := range []string{"?priority=" + c.value, "?priority=" + c.value + "&project=" + project} {
			head, wider := read(pair.head, q+"&limit=50"), read(pair.base, q+"&limit=51")
			want := less(wider.issues, key)
			want = want[:min(50, len(want))]
			same := head.status == 200 && reflect.DeepEqual(head.issues, want) && head.total == wider.total-1
			fmt.Printf("ZL lost %s, page %s&limit=50: base total %d, head %d total %d with %d; the base's less that one: %v\n", key, q, wider.total, head.status, head.total, len(head.issues), same)
			if !same {
				t.Errorf("%s: the page is not the base's less %s", q, key)
			}
		}
		at := slices.IndexFunc(read(pair.base, "?project="+project).issues, func(issue map[string]any) bool { return issue["key"] == key })
		for _, q := range []string{"", "?project=" + project, "?order=rank", fmt.Sprintf("?project=%s&limit=50&offset=%d", project, max(0, at-10))} {
			head, base := read(pair.head, q), read(pair.base, q)
			refused := head.status == 500 || head.cut
			fmt.Printf("ZL lost %s, no priority filter %q: base %d with %d issues, head %d cut %v (%s); refused: %v\n", key, q, base.status, len(base.issues), head.status, head.cut, head.body, refused)
			if !refused {
				t.Errorf("%q answers whole without %s", q, key)
			}
		}
		execV1(t, database, "put the row back", `insert into issue_resolved select * from zz_kept`)
		execV1(t, database, "drop the kept row", `drop table zz_kept`)
		again, base := read(pair.head, "?project="+project), read(pair.base, "?project="+project)
		if !reflect.DeepEqual(again, base) {
			t.Errorf("project %s differs once the row of %s is back", project, key)
		}
	}
}

func keysOfZZ(issues []map[string]any) []string {
	keys := []string{}
	for _, issue := range issues {
		keys = append(keys, issue["key"].(string))
	}
	return keys
}
