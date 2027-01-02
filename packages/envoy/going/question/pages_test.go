package question

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

func servedList(path string, filters []string, versions ...[]string) func(string) (string, bool) {
	reads := 0
	return func(asked string) (string, bool) {
		rest, listed := strings.CutPrefix(asked, path+"?")
		if !listed {
			return "", false
		}
		values, err := url.ParseQuery(rest)
		if err != nil {
			return "", false
		}
		offset, _ := strconv.Atoi(values.Get("offset"))
		limit, _ := strconv.Atoi(values.Get("limit"))
		after, cursor := values.Get("after"), values.Has("after")
		values.Del("offset")
		values.Del("limit")
		values.Del("after")
		if !slices.Contains(filters, values.Encode()) || limit <= 1 {
			return "", false
		}
		rows := versions[min(reads, len(versions)-1)]
		reads++
		if values.Get("sort") == "session_id" {
			rows = slices.SortedStableFunc(slices.Values(rows), func(one, other string) int { return strings.Compare(sessionOf(one), sessionOf(other)) })
		}
		from := min(offset, len(rows))
		if cursor {
			from = len(rows)
			for at, row := range rows {
				if sessionOf(row) > after {
					from = at
					break
				}
			}
		}
		return fmt.Sprintf(`{"items":[%s],"total":%d}`, strings.Join(rows[from:min(from+limit, len(rows))], ","), len(rows)), true
	}
}

func sessionOf(row string) string {
	var decoded struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal([]byte(row), &decoded)
	return decoded.SessionID
}

func servedOpen(serve func(string) (string, bool), hidden ...string) func(string) (string, bool) {
	return func(asked string) (string, bool) {
		body, served := serve(asked)
		if !served {
			return body, served
		}
		var page struct {
			Items []json.RawMessage `json:"items"`
			Total int               `json:"total"`
		}
		if json.Unmarshal([]byte(body), &page) != nil {
			return body, served
		}
		_, rest, _ := strings.Cut(asked, "?")
		values, _ := url.ParseQuery(rest)
		offset, _ := strconv.Atoi(values.Get("offset"))
		limit, _ := strconv.Atoi(values.Get("limit"))
		kept := slices.DeleteFunc(slices.Clone(page.Items), func(row json.RawMessage) bool {
			return slices.ContainsFunc(hidden, func(key string) bool { return strings.Contains(string(row), strconv.Quote(key)) })
		})
		answer := map[string]any{"items": kept, "limit": limit, "offset": offset}
		if page.Total > len(page.Items) {
			answer["has_more"] = offset+len(page.Items) < page.Total
		} else {
			answer["total"] = page.Total - len(page.Items) + len(kept)
		}
		encoded, _ := json.Marshal(answer)
		return string(encoded), true
	}
}

func rowsOf(from, count int, row func(n int) string) []string {
	rows := make([]string, count)
	for at := range rows {
		rows[at] = row(from + at)
	}
	return rows
}

func issueRow(n int) string { return manyIssues(n, 1) }

func pagedRun(versions ...[]string) (*fakeRun, *answer) {
	run := &fakeRun{reads: map[string]string{}, lists: []func(string) (string, bool){servedList("/api/v2/issues", []string{""}, versions...)}}
	return run, newAnswer(run, Request{Words: "every issue"})
}

func readIssues(t *testing.T, a *answer) paged[map[string]any] {
	t.Helper()
	read, err := readPages(t.Context(), a.get, pageList[map[string]any]{label: "Read the issues", path: "/api/v2/issues", limit: 200, pages: 4, key: rowKey}, paged[map[string]any]{})
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func keysOf(rows []map[string]any) []string {
	keys := make([]string, len(rows))
	for at, row := range rows {
		keys[at], _ = row["key"].(string)
	}
	return keys
}

func TestAListThatLosesARowAndGainsOneBetweenTwoPagesIsReadAgainWhole(t *testing.T) {
	before := rowsOf(1, 201, issueRow)
	after := slices.Concat(rowsOf(2, 200, issueRow), []string{issueRow(900)})
	run, a := pagedRun(before, after)
	read := readIssues(t, a)
	keys := keysOf(read.rows)
	if !read.whole || len(keys) != 201 || slices.Contains(keys, "OPS-1") || !slices.Contains(keys, "OPS-201") || !slices.Contains(keys, "OPS-900") {
		t.Errorf("whole %t, %d rows, OPS-1 %t, OPS-201 %t, OPS-900 %t; want the 201 rows of the list as it is now",
			read.whole, len(keys), slices.Contains(keys, "OPS-1"), slices.Contains(keys, "OPS-201"), slices.Contains(keys, "OPS-900"))
	}
	if len(read.steps) != 2 || run.steps[read.steps[0]] != "/api/v2/issues?limit=200&offset=0" || run.steps[read.steps[1]] != "/api/v2/issues?limit=200&offset=199" {
		t.Errorf("the rows are from the steps %v (%v), want the second reading's two pages", read.steps, run.steps)
	}
}

func TestAListReadInPagesOverlapsEachPageByOneRow(t *testing.T) {
	run, a := pagedRun(rowsOf(1, 600, issueRow))
	read := readIssues(t, a)
	keys := keysOf(read.rows)
	if !read.whole || len(keys) != 600 || keys[0] != "OPS-1" || keys[599] != "OPS-600" {
		t.Errorf("whole %t with %d rows, want the 600 rows whole", read.whole, len(keys))
	}
	var asked []string
	for _, step := range read.steps {
		asked = append(asked, run.steps[step])
	}
	want := []string{"/api/v2/issues?limit=200&offset=0", "/api/v2/issues?limit=200&offset=199", "/api/v2/issues?limit=200&offset=398", "/api/v2/issues?limit=200&offset=597"}
	if !slices.Equal(asked, want) {
		t.Errorf("the pages asked are %v, want %v", asked, want)
	}
}

func TestAListThatMovesAtEveryReadIsReadThreeTimesAndNeverWhole(t *testing.T) {
	var versions [][]string
	for read := range 8 {
		versions = append(versions, rowsOf(1+read, 201, issueRow))
	}
	run, a := pagedRun(versions...)
	read := readIssues(t, a)
	if read.whole || !read.moved || len(run.steps) != 2*listReads {
		t.Errorf("whole %t, moved %t after %d reads, want a list never whole after %d reads", read.whole, read.moved, len(run.steps), 2*listReads)
	}
}

func TestAPlanReadsAListOfThreeThousandRowsInFifteenPagesOfTwoHundred(t *testing.T) {
	serve := servedList("/api/v2/priorities", []string{""}, rowsOf(1, ListedRows+10, issueRow))
	var asked []string
	read := func(_ context.Context, path string, into any) (bool, error) {
		asked = append(asked, path)
		body, served := serve(path)
		if !served {
			return false, nil
		}
		return true, json.Unmarshal([]byte(body), into)
	}
	list := goingapi.Operation{Query: []goingapi.Parameter{{Name: "limit", Schema: json.RawMessage(`{"type": "integer", "maximum": 200}`)}}}
	rows, whole, err := ReadList(t.Context(), read, ListOf(list, "/api/v2/priorities", url.Values{}))
	last := ""
	if len(asked) > 0 {
		last = asked[len(asked)-1]
	}
	if err != nil || whole || len(asked) != 15 || len(rows) != 15*200-14 || last != "/api/v2/priorities?limit=200&offset=2786" {
		t.Errorf("a plan read %d rows of a list of %d in %d pages, the last %q, whole %t (%v); want 2,986 rows in 15 pages of 200, "+
			"each after the first from the last row of the page before it, and not whole", len(rows), ListedRows+10, len(asked), last, whole, err)
	}
}

func TestAListLongerThanTheBoundIsNotWholeAndNotReadAgain(t *testing.T) {
	run, a := pagedRun(rowsOf(1, 1000, issueRow))
	read := readIssues(t, a)
	if read.whole || read.moved || len(read.rows) != 797 || len(run.steps) != 4 {
		t.Errorf("whole %t, moved %t, %d rows after %d reads; want 797 rows of a list not whole after 4 reads", read.whole, read.moved, len(read.rows), len(run.steps))
	}
}

func agentRows(ids []string) []string {
	rows := make([]string, len(ids))
	for at, id := range ids {
		rows[at] = agentRow(id)
	}
	return rows
}

func readInSessionOrder(t *testing.T, versions ...[]string) (*fakeRun, paged[rosterRow]) {
	t.Helper()
	run := &fakeRun{reads: map[string]string{}, lists: []func(string) (string, bool){servedList("/api/v2/agents", []string{"sort=session_id"}, versions...)}}
	read, err := readPages(t.Context(), newAnswer(run, Request{Words: "every agent"}).get, rosterList(), paged[rosterRow]{})
	if err != nil {
		t.Fatal(err)
	}
	return run, read
}

func TestAListReadAfterItsLastKeyAsksForTheRowsAboveTheLastOneItHolds(t *testing.T) {
	run, read := readInSessionOrder(t, agentRows(sessions(1, 450)))
	if !read.whole || len(read.rows) != 450 || read.rows[0].SessionID != "s-001" || read.rows[449].SessionID != "s-450" {
		t.Errorf("whole %t with %d rows, want the 450 sessions whole", read.whole, len(read.rows))
	}
	var asked []string
	for _, step := range read.steps {
		asked = append(asked, run.steps[step])
	}
	want := []string{"/api/v2/agents?limit=200&sort=session_id", "/api/v2/agents?after=s-200&limit=200&sort=session_id", "/api/v2/agents?after=s-400&limit=200&sort=session_id"}
	if !slices.Equal(asked, want) {
		t.Errorf("the pages asked are %v, want %v", asked, want)
	}
}

func TestASessionThatJoinsBehindTheCursorIsReadOnTheNextReading(t *testing.T) {
	_, read := readInSessionOrder(t, agentRows(sessions(2, 300)), agentRows(sessions(1, 301)))
	ids := make([]string, len(read.rows))
	for at, row := range read.rows {
		ids[at] = row.SessionID
	}
	if !read.whole || len(ids) != 301 || !slices.Contains(ids, "s-001") {
		t.Errorf("whole %t with %d rows, s-001 %t; want the 301 sessions of the list as it is now", read.whole, len(ids), slices.Contains(ids, "s-001"))
	}
}

func TestOneSessionIsFoundAboveItsIDWithoutItsLastCharacterThoughOthersShareAllButThatCharacter(t *testing.T) {
	served := servedList("/api/v2/agents", []string{"sort=session_id"}, agentRows([]string{"s-099", "s-100", "s-101", "s-102", "s-103", "s-104", "s-106", "s-2"}))
	read := func(_ context.Context, path string, into any) (bool, error) {
		body, found := served(path)
		if !found {
			return false, nil
		}
		return true, json.Unmarshal([]byte(body), into)
	}
	list := goingapi.PagedList[rosterRow]{Path: "/api/v2/agents", Values: url.Values{"sort": {"session_id"}}, Limit: 2, Pages: 4, After: "after",
		Key: func(row rosterRow) string { return row.SessionID }}
	for id, held := range map[string]bool{"s-103": true, "s-105": false, "s-30": false} {
		row, found, whole, err := FindListed(t.Context(), read, list, id)
		if err != nil || found != held || !whole || held && row.SessionID != id {
			t.Errorf("finding %s: found %t (%q), known %t, %v; want found %t and known", id, found, row.SessionID, whole, err, held)
		}
	}
}

func readOpenIssues(t *testing.T, hidden []string, versions ...[]string) (*fakeRun, paged[map[string]any], []string) {
	t.Helper()
	served := servedList("/api/v2/issues", []string{""}, versions...)
	if hidden != nil {
		served = servedOpen(served, hidden...)
	}
	run := &fakeRun{reads: map[string]string{}, lists: []func(string) (string, bool){served}}
	read := readIssues(t, newAnswer(run, Request{Words: "every issue"}))
	var asked []string
	for _, step := range read.steps {
		asked = append(asked, run.steps[step])
	}
	return run, read, asked
}

func TestAnOpenListWithoutATotalIsReadWholeOverItsPages(t *testing.T) {
	for _, c := range []struct {
		name   string
		hidden []string
		want   int
	}{
		{name: "an asker who may not see some private project", hidden: []string{"OPS-5", "OPS-200", "OPS-201", "OPS-450"}, want: 446},
		{name: "control: an asker who sees every project", want: 450},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, read, asked := readOpenIssues(t, c.hidden, rowsOf(1, 450, issueRow))
			keys := keysOf(read.rows)
			if !read.whole || read.moved || read.total != c.want || len(keys) != c.want || keys[len(keys)-1] != "OPS-449" && keys[len(keys)-1] != "OPS-450" {
				t.Errorf("whole %t, moved %t, total %d, %d rows; want the %d rows the asker may see, whole", read.whole, read.moved, read.total, len(keys), c.want)
			}
			for _, key := range c.hidden {
				if slices.Contains(keys, key) {
					t.Errorf("the rows hold %s, which the server withheld", key)
				}
			}
			want := []string{"/api/v2/issues?limit=200&offset=0", "/api/v2/issues?limit=200&offset=199", "/api/v2/issues?limit=200&offset=398"}
			if !slices.Equal(asked, want) {
				t.Errorf("the pages asked are %v, want %v", asked, want)
			}
		})
	}
}

func TestAnOpenListWithoutATotalThatGainsARowBetweenTwoPagesIsReadAgainWhole(t *testing.T) {
	before := rowsOf(1, 300, issueRow)
	after := slices.Concat([]string{issueRow(900)}, rowsOf(1, 300, issueRow))
	run, read, asked := readOpenIssues(t, []string{"OPS-7"}, before, after)
	keys := keysOf(read.rows)
	if !read.whole || read.moved || len(keys) != 300 || !slices.Contains(keys, "OPS-900") || !slices.Contains(keys, "OPS-300") || slices.Contains(keys, "OPS-7") {
		t.Errorf("whole %t, moved %t, %d rows, OPS-900 %t; want the 300 rows the asker may see of the list as it is now", read.whole, read.moved, len(keys), slices.Contains(keys, "OPS-900"))
	}
	if len(run.steps) != 4 || len(asked) != 2 {
		t.Errorf("the list was read in %d pages, and its rows come from %v; want two pages read twice", len(run.steps), asked)
	}
}

func TestAnOpenListWithoutATotalLongerThanTheBoundIsNotWholeAndNotReadAgain(t *testing.T) {
	run, read, _ := readOpenIssues(t, []string{"OPS-3"}, rowsOf(1, 1000, issueRow))
	if read.whole || read.moved || len(run.steps) != 4 || len(read.rows) != 796 {
		t.Errorf("whole %t, moved %t, %d rows after %d reads; want 796 rows of a list not whole after 4 reads", read.whole, read.moved, len(read.rows), len(run.steps))
	}
}

func TestACountReadWithoutATotalCountsNothing(t *testing.T) {
	for _, c := range []struct {
		name, body string
		counted    bool
		total      int
	}{
		{name: "an asker who may not see some private project", body: `{"items":[{"id":"a-1"}],"limit":1,"offset":0,"has_more":true}`},
		{name: "control: an asker who sees every project", body: `{"items":[{"id":"a-1"}],"limit":1,"offset":0,"total":7}`, counted: true, total: 7},
	} {
		run := &fakeRun{reads: map[string]string{"/api/v2/asks?limit=1&offset=0&state=open": c.body}}
		total, counted, err := newAnswer(run, Request{Words: "how many asks are open"}).count(t.Context(), "/api/v2/asks", "Count the open asks", url.Values{"state": {"open"}})
		if err != nil || counted != c.counted || total != c.total {
			t.Errorf("%s: the count is %d, counted %t, %v; want %d, counted %t", c.name, total, counted, err, c.total, c.counted)
		}
	}
}
