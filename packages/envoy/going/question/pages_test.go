package question

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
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
		from := min(offset, len(rows))
		if cursor {
			from = len(rows)
			for at, row := range rows {
				var decoded struct {
					SessionID string `json:"session_id"`
				}
				if json.Unmarshal([]byte(row), &decoded) == nil && decoded.SessionID > after {
					from = at
					break
				}
			}
		}
		return fmt.Sprintf(`{"items":[%s],"total":%d}`, strings.Join(rows[from:min(from+limit, len(rows))], ","), len(rows)), true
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
	read, err := readPages(t.Context(), a, pageList[map[string]any]{label: "Read the issues", path: "/api/v2/issues", limit: 200, pages: 4, key: rowKey}, paged[map[string]any]{})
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
	list := rosterList()
	list.values, list.after = url.Values{"sort": {"session_id"}}, "after"
	read, err := readPages(t.Context(), newAnswer(run, Request{Words: "every agent"}), list, paged[rosterRow]{})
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
