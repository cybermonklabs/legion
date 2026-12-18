package api

// The list cases of TestRankAcrossProjects (rank_across_projects_test.go): the routes that read the
// one board order, and an incremental read of a run a move rewrote after a lock wait.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A move between equal neighbours that waited for an owner lock rewrites its run after a read the
// test took while it waited: each list route's incremental read from that moment lists the moved
// issue and the run in the one order.
func testCrossRankUpdatedSince(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b, c := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("CC", "M", 3)
	moved := r.issue("PP", "z", 4)
	before := r.snapshot()
	holder := r.holdOwners(b)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	answer := r.send(ctx, "equal run after an incremental read", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
	r.awaitBehind(holder, "equal run after an incremental read", answer)
	var cut time.Time
	if err := r.db.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&cut); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "equal run after an incremental read", answer, http.StatusOK)
	for _, route := range []struct{ path, parameter string }{
		{"/api/v1/issues?order=rank", "updated_since"},
		{"/api/v2/issues?sort=rank", "updated_from"},
	} {
		target := route.path + "&" + route.parameter + "=" + cut.UTC().Format(time.RFC3339Nano)
		rows, _ := crossRankListed(t, dispatchRequest(t, r.h, http.MethodGet, target, nil, "alice"))
		if got, want := crossRankRowKeys(rows), []string{moved, b, c}; !slices.Equal(got, want) {
			t.Fatalf("%s lists %v, want each rank changed after the read %v", target, got, want)
		}
	}
	r.keepsOthers(before, moved)
	r.events(before, moved)
}

// crossRankListed is the keys of a list answer: an array, or a page of items.
func crossRankListed(t *testing.T, response *httptest.ResponseRecorder) ([]model.IssueSummary, int) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("list: %d %s", response.Code, response.Body)
	}
	var page struct {
		Items  []model.IssueSummary `json:"items"`
		Issues []model.IssueSummary `json:"issues"`
		Total  int                  `json:"total"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		var rows []model.IssueSummary
		if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode list: %v: %s", err, response.Body)
		}
		return rows, len(rows)
	}
	if page.Items != nil {
		return page.Items, page.Total
	}
	return page.Issues, page.Total
}

func crossRankRowKeys(rows []model.IssueSummary) []string {
	keys := make([]string, len(rows))
	for i, row := range rows {
		keys[i] = row.Key
	}
	return keys
}

// oneOrder sorts rows in the one board order: rank as bytes, created_at, key as bytes.
func oneOrder(rows []model.IssueSummary) []model.IssueSummary {
	sorted := slices.Clone(rows)
	slices.SortStableFunc(sorted, func(a, b model.IssueSummary) int {
		if order := strings.Compare(a.Rank, b.Rank); order != 0 {
			return order
		}
		if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(a.Key, b.Key)
	})
	return sorted
}

// pages reads target page by page with limit 2 and answers the joined rows and the total.
func crossRankPages(t *testing.T, h http.Handler, target string) []model.IssueSummary {
	t.Helper()
	var joined []model.IssueSummary
	for offset := 0; ; offset += 2 {
		separator := "?"
		if strings.Contains(target, "?") {
			separator = "&"
		}
		rows, total := crossRankListed(t, dispatchRequest(t, h, http.MethodGet, target+separator+"limit=2&offset="+strconv.Itoa(offset), nil, "alice"))
		joined = append(joined, rows...)
		if offset+2 >= total {
			if len(joined) != total {
				t.Fatalf("%s: joined %d rows of a total of %d", target, len(joined), total)
			}
			return joined
		}
	}
}

// (j) Each filter of each list route lists the filtered issues in the one order with the order
// rank, page by page across page boundaries; each version at a cut lists each of its orders as it
// stood at the cut; each route's default order stays status first; an empty page and the last page
// hold.
func testCrossRankLists(t *testing.T) {
	handler, database, settle := newIssueAtCutServer(t)
	r := &crossRankRig{t: t, h: handler, db: database, projects: map[string]bool{}}
	parent := r.issue("AA", "C", 1)
	// The fixture sets ranks with SQL, which appends no event; a write after it puts the rank in
	// an event, which the list at a cut reads.
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"title": "Parent of the list"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("fixture %s: %d %s", parent, response.Code, response.Body)
	}
	createTestPriority(t, handler, map[string]any{"id": "rank-list-goal", "title": "Rank list goal"}, "alice")
	// fixture is each issue of the list, with what each filter reads of it as the fixture wrote it.
	type listed struct {
		key, project, status, label string
		priority, advances, pinned  bool
	}
	var parentStatus string
	if err := database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, parent).Scan(&parentStatus); err != nil {
		t.Fatal(err)
	}
	fixture := []listed{{key: parent, project: "AA", status: parentStatus}}
	var keys []string
	for i, row := range []struct {
		project, rank, status, label string
	}{
		{"AA", "M", "todo", "red"}, {"BB", "M", "in_progress", ""}, {"CC", "M", "todo", "red"},
		{"BB", "D", "backlog", "red"}, {"AA", "D", "todo", ""}, {"CC", "T", "in_progress", "red"},
		{"BB", "T", "todo", ""}, {"AA", "X", "backlog", "red"}, {"CC", "B", "todo", ""},
		{"BB", "K", "done", ""}, {"CC", "K", "done", "red"},
	} {
		key := r.issue(row.project, row.rank, 10+i)
		fields := map[string]any{"status": row.status, "parent": parent}
		if row.label != "" {
			fields["labels"] = []string{row.label}
		}
		if i%3 == 0 {
			fields["priority"] = 1
		}
		if i%2 == 0 {
			fields["advances"] = []string{"rank-list-goal"}
		}
		if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, fields, "alice"); response.Code != http.StatusOK {
			t.Fatalf("fixture %s: %d %s", key, response.Code, response.Body)
		}
		if i%4 == 0 {
			if pinned := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]bool{"pinned": true}, "alice"); pinned.Code != http.StatusOK {
				t.Fatalf("pin %s: %d %s", key, pinned.Code, pinned.Body)
			}
		}
		keys = append(keys, key)
		fixture = append(fixture, listed{key, row.project, row.status, row.label, i%3 == 0, i%2 == 0, i%4 == 0})
	}
	closedWindow := url.QueryEscape("2026-01-01T00:00:00Z")
	// Each filter's expected issues are the fixture's that the filter takes, as the fixture wrote
	// them, in the one order read from the table (r.snapshot), so no route's statement decides
	// what the order rank must list.
	takes := func(filter string, issue listed) bool {
		switch {
		case filter == "":
			return true
		case filter == "status=todo":
			return issue.status == "todo"
		case filter == "status=todo&status=backlog":
			return issue.status == "todo" || issue.status == "backlog"
		case filter == "project=AA":
			return issue.project == "AA"
		case filter == "project=AA&project=CC":
			return issue.project == "AA" || issue.project == "CC"
		case filter == "label=red":
			return issue.label == "red"
		case filter == "parent="+parent:
			return issue.key != parent
		case filter == "open=true":
			return issue.status != "done"
		case filter == "status=in_progress&label=red":
			return issue.status == "in_progress" && issue.label == "red"
		case filter == "priority=1":
			return issue.priority
		case filter == "advances=rank-list-goal", filter == "advances=rank-list-goal&own=true":
			return issue.advances
		case filter == "pinned=true":
			return issue.pinned
		case strings.HasPrefix(filter, "closed_"):
			return issue.status == "done"
		}
		t.Fatalf("no expected membership for filter %q", filter)
		return false
	}
	for _, version := range []string{"v1", "v2"} {
		orderKey, projectFilter := "order", "project=AA"
		if version == "v2" {
			orderKey = "sort"
		}
		closed := "closed_since=" + closedWindow
		if version == "v2" {
			closed = "closed_from=" + closedWindow
		}
		filters := []string{"", "status=todo", "status=todo&status=backlog", projectFilter, "label=red", "parent=" + parent,
			"open=true", "status=in_progress&label=red", "priority=1", "advances=rank-list-goal", "advances=rank-list-goal&own=true",
			"pinned=true", closed}
		if version == "v2" {
			filters = append(filters, "project=AA&project=CC")
		}
		for _, filter := range filters {
			base := "/api/" + version + "/issues"
			if filter != "" {
				base += "?" + filter
			}
			all := crossRankPages(t, handler, base)
			var want []string
			for _, card := range r.snapshot().cards {
				if at := slices.IndexFunc(fixture, func(issue listed) bool { return issue.key == card.Key }); at >= 0 && takes(filter, fixture[at]) {
					want = append(want, card.Key)
				}
			}
			if len(want) == 0 {
				t.Fatalf("%s %q: the fixture holds no issue the filter takes, so the row could not fail", version, filter)
			}
			separator := "?"
			if filter != "" {
				separator = "&"
			}
			if got := crossRankRowKeys(crossRankPages(t, handler, base+separator+orderKey+"=rank")); !slices.Equal(got, want) {
				t.Fatalf("%s %q in the order rank: %v, want %v", version, filter, got, want)
			}
			if version == "v2" {
				got := crossRankRowKeys(crossRankPages(t, handler, base+separator+"sort=-rank"))
				slices.Reverse(want)
				if !slices.Equal(got, want) {
					t.Fatalf("v2 %q sort=-rank: %v, want %v", filter, got, want)
				}
				status := crossRankRowKeys(crossRankPages(t, handler, base))
				reverse := crossRankRowKeys(crossRankPages(t, handler, base+separator+"sort=-status"))
				slices.Reverse(reverse)
				if !slices.Equal(status, reverse) {
					t.Fatalf("v2 %q sort=-status is not the reverse of the default: %v, %v", filter, reverse, status)
				}
			}
			if got, want := crossRankRowKeys(all), crossRankRowKeys(statusFirst(all)); !slices.Equal(got, want) {
				t.Fatalf("%s %q default order: %v, want status first %v", version, filter, got, want)
			}
		}
		empty, total := crossRankListed(t, dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/issues?"+orderKey+"=rank&limit=5&offset=500", nil, "alice"))
		if len(empty) != 0 || total != len(keys)+1 {
			t.Fatalf("%s empty page: %d rows of %d", version, len(empty), total)
		}
		// A page named by its offset alone takes the default page bound and starts at that row of
		// the one order.
		whole := crossRankRowKeys(crossRankPages(t, handler, "/api/"+version+"/issues?"+orderKey+"=rank"))
		offsetOnly, offsetTotal := crossRankListed(t, dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/issues?"+orderKey+"=rank&offset=3", nil, "alice"))
		if got := crossRankRowKeys(offsetOnly); !slices.Equal(got, whole[3:]) || offsetTotal != len(whole) {
			t.Fatalf("%s offset=3 alone: %v of %d, want %v of %d", version, got, offsetTotal, whole[3:], len(whole))
		}
	}
	if refused := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?order=priority", nil, "alice"); refused.Code != http.StatusBadRequest {
		t.Fatalf("v1 order=priority: %d %s, want 400", refused.Code, refused.Body)
	}
	settle()
	atCut := crossRankRowKeys(crossRankPages(t, handler, "/api/v1/issues?order=rank"))
	// /api/v2 answers as_of too (answersAtACut), in each of its orders: each is read before the
	// move, and again at the cut after it.
	v2Orders := []string{"/api/v2/issues?sort=rank", "/api/v2/issues?sort=-rank", "/api/v2/issues?sort=-status"}
	v2AtCut := map[string][]string{}
	for _, target := range v2Orders {
		v2AtCut[target] = crossRankRowKeys(crossRankPages(t, handler, target))
	}
	var cut time.Time
	if err := database.Pool.QueryRow(context.Background(), `select now()`).Scan(&cut); err != nil {
		t.Fatal(err)
	}
	awaitGoClockPast(t, "the cut's read", cut)
	r.move(keys[len(keys)-1], keys[0], "")
	settle()
	if got := crossRankRowKeys(crossRankPages(t, handler, withAsOfValue(t, "/api/v1/issues?order=rank", cut.UTC().Format(time.RFC3339Nano)))); !slices.Equal(got, atCut) {
		t.Fatalf("v1 order rank at the cut: %v, want %v", got, atCut)
	}
	for _, target := range v2Orders {
		if got := crossRankRowKeys(crossRankPages(t, handler, withAsOfValue(t, target, cut.UTC().Format(time.RFC3339Nano)))); !slices.Equal(got, v2AtCut[target]) {
			t.Fatalf("%s at the cut: %v, want %v", target, got, v2AtCut[target])
		}
	}
	if now := crossRankRowKeys(crossRankPages(t, handler, "/api/v1/issues?order=rank")); slices.Equal(now, atCut) {
		t.Fatalf("the move changed no order of the present: %v", now)
	}
}

// statusFirst sorts rows as each route's default order does: the lifecycle status, then the
// one order.
func statusFirst(rows []model.IssueSummary) []model.IssueSummary {
	sorted := oneOrder(rows)
	slices.SortStableFunc(sorted, func(a, b model.IssueSummary) int {
		return slices.Index(model.IssueStatuses, a.Status) - slices.Index(model.IssueStatuses, b.Status)
	})
	return sorted
}
