package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/rankorder"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestRankAcrossProjects(t *testing.T) {
	t.Parallel()
	t.Run("a", testCrossRankConcurrentGap)
	t.Run("b", testCrossRankEqualRun)
	t.Run("c", testCrossRankOwnLock)
	t.Run("d", testCrossRankProjectOrders)
	t.Run("e", testCrossRankTitleAndRankEvent)
	t.Run("g", testCrossRankOneNeighbour)
	t.Run("f", testCrossRankOrderedPagePlan)
	t.Run("h", testCrossRankRestarts)
	t.Run("i", testCrossRankWaitsForCreate)
	t.Run("k", testCrossRankCollidingProjectKeys)
	t.Run("l", testCrossRankHiddenRun)
	t.Run("m", testCrossRankEarlierProcess)
	t.Run("n", testCrossRankContention)
	t.Run("o", testCrossRankOwnPrivateProject)
	t.Run("j", func(t *testing.T) {
		handler, database, settle := newIssueAtCutServer(t)
		priority := createTestPriority(t, handler, map[string]any{
			"id": "rank-list-work", "title": "Rank list work", "owner": "alice",
		}, "alice").ID
		projects := []string{"RANKAA", "RANKBB", "RANKCC"}
		pinned := map[string]bool{}
		watermark := time.Date(2026, time.January, 10, 12, 0, 0, 0, time.UTC)
		var first, last string
		for projectIndex, project := range projects {
			keys := createListedIssues(t, handler, project, 37)
			if projectIndex == 0 {
				first, last = keys[0], keys[len(keys)-1]
			}
			for index, key := range keys {
				patch := map[string]any{}
				if index%4 == 0 {
					patch["advances"] = []string{priority}
				}
				if index%5 == 1 {
					patch["parent"] = keys[0]
				}
				if len(patch) > 0 {
					asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, patch, "alice")
				}
				if index%3 == 0 {
					asOfWrite(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]bool{"pinned": true}, "alice")
					pinned[key] = true
				}
				// Each project starts at the same rank, as production does. Creation times
				// deliberately put CC before AA at equal ranks, with BB/CC tied on time:
				// ordering ties by key alone, or omitting the key, is not sufficient.
				created := watermark.Add(time.Duration(index/2)*time.Minute + time.Duration(2-projectIndex)/2*time.Second)
				status := []string{"done", "todo", "backlog", "in_progress", "triage"}[(index+projectIndex+1)%5]
				updated := watermark.Add(time.Duration(index%3-1) * time.Hour)
				var closed any
				if status == "done" {
					closed = updated
				}
				var ownPriority any
				if index%3 != 0 {
					ownPriority = index % 3
				}
				labels := []string{}
				if index%2 == 0 {
					labels = append(labels, "rank-filter")
				}
				if index%3 == 0 {
					labels = append(labels, "second-filter")
				}
				var assignee any
				if index%2 == 0 {
					assignee = "alice"
				}
				if _, err := database.Pool.Exec(t.Context(), `update issues
					set rank = $2, created_at = $3, status = $4, updated_at = $5,
					    closed_at = $6, priority = $7, labels = $8, route = 'role:rank-list-worker', assignee = $9
					where key = $1`, key, fmt.Sprintf("U%03d", index), created, status, updated, closed, ownPriority, labels, assignee); err != nil {
					t.Fatalf("set list fixture %s: %v", key, err)
				}
			}
		}
		settle()
		// SQL sets ranks and dates that the API cannot set. Keep the state payloads the
		// as_of shadow reads consistent with that fixture before taking the cut.
		if _, err := database.Pool.Exec(t.Context(), `update events e set payload = e.payload ||
			jsonb_build_object('rank', i.rank, 'status', i.status, 'priority', i.priority,
			    'labels', i.labels, 'assignee', i.assignee, 'route', i.route, 'updated_at', i.updated_at, 'closed_at', i.closed_at)
			from issues i where e.issue_key = i.key and e.type in ('issue.created', 'issue.updated', 'issue.closed')`); err != nil {
			t.Fatalf("record the SQL fixture in its state payloads: %v", err)
		}
		all := decodeBody[[]model.IssueSummary](t, asOfWrite(t, handler, http.MethodGet, "/api/v1/issues", nil, "alice"))
		if len(all) != 111 {
			t.Fatalf("unfiltered fixture holds %d issues, want 111", len(all))
		}
		ranked := slices.Clone(all)
		slices.SortFunc(ranked, compareRankListRows)
		statusOrdered := slices.Clone(all)
		// The listing's default status order, written out apart from the route's order expression.
		statusColumns := []string{"triage", "icebox", "backlog", "todo", "in_progress", "testing", "needs_review", "retro", "done"}
		slices.SortFunc(statusOrdered, func(a, b model.IssueSummary) int {
			if order := cmp.Compare(slices.Index(statusColumns, a.Status), slices.Index(statusColumns, b.Status)); order != 0 {
				return order
			}
			return compareRankListRows(a, b)
		})
		cut := databaseCut(t, database)
		selectRows := func(keep func(model.IssueSummary) bool) []model.IssueSummary {
			selected := make([]model.IssueSummary, 0)
			for _, row := range ranked {
				if keep(row) {
					selected = append(selected, row)
				}
			}
			return selected
		}
		isOpen := func(row model.IssueSummary) bool { return row.Status != "done" }
		advances := func(row model.IssueSummary) bool { return len(row.Advances) > 0 }
		byKey := make(map[string]model.IssueSummary, len(all))
		for _, row := range all {
			byKey[row.Key] = row
		}
		isBelowFirst := func(row model.IssueSummary) bool {
			for row.Parent != nil {
				if *row.Parent == first {
					return true
				}
				parent, present := byKey[*row.Parent]
				if !present {
					t.Fatalf("fixture parent %s is missing", *row.Parent)
				}
				row = parent
			}
			return false
		}
		statesAdvance := func(row model.IssueSummary) bool {
			return slices.ContainsFunc(row.Advances, func(advance model.IssueAdvance) bool {
				return advance.ID == priority && !advance.Inherited
			})
		}
		ownsAdvance := func(row model.IssueSummary) bool {
			if !statesAdvance(row) {
				return false
			}
			// A direct tuple can restate an ancestor's priority without originating it.
			for row.Parent != nil {
				parent, present := byKey[*row.Parent]
				if !present {
					t.Fatalf("fixture parent %s is missing", *row.Parent)
				}
				if statesAdvance(parent) {
					return false
				}
				row = parent
			}
			return true
		}
		stamp := watermark.Format(time.RFC3339)
		filterRows := map[string][]rankListFilterRow{
			"project": {{query: url.Values{"project": {projects[0]}}, keep: func(row model.IssueSummary) bool { return strings.HasPrefix(row.Key, projects[0]+"-") }}},
			"status":  {{query: url.Values{"status": {"todo", "done"}}, keep: func(row model.IssueSummary) bool { return row.Status == "todo" || row.Status == "done" }}},
			"parent":  {{query: url.Values{"parent": {first}}, keep: func(row model.IssueSummary) bool { return row.Parent != nil && *row.Parent == first }}},
			"label": {{query: url.Values{"label": {"rank-filter", "second-filter"}}, keep: func(row model.IssueSummary) bool {
				return slices.Contains(row.Labels, "rank-filter") && slices.Contains(row.Labels, "second-filter")
			}}},
			"priority": {
				{query: url.Values{"priority": {"1"}}, keep: func(row model.IssueSummary) bool { return row.ResolvedPriority != nil && *row.ResolvedPriority == 1 }},
				{query: url.Values{"priority": {"none"}}, keep: func(row model.IssueSummary) bool { return row.ResolvedPriority == nil }},
			},
			"advances": {
				{query: url.Values{"advances": {priority}}, keep: advances},
				{query: url.Values{"advances": {"any"}}, keep: advances},
				{query: url.Values{"advances": {"none"}}, keep: func(row model.IssueSummary) bool { return !advances(row) }},
			},
			"own":    {{query: url.Values{"advances": {priority}, "own": {"true"}}, keep: ownsAdvance}},
			"open":   {{query: url.Values{"open": {"true"}}, keep: isOpen}},
			"pinned": {{query: url.Values{"pinned": {"true"}}, keep: func(row model.IssueSummary) bool { return pinned[row.Key] }}},
			"route_status": {{query: url.Values{"route_status": {"unknown"}}, keep: func(row model.IssueSummary) bool {
				return isOpen(row) && row.RouteStatus != nil && *row.RouteStatus == "unknown"
			}}},
			"moved":  {{query: url.Values{"moved": {"true"}}}},
			"limit":  {{query: url.Values{"limit": {"7"}}}},
			"offset": {{query: url.Values{"offset": {"50"}}}},
		}
		for _, version := range []string{"v1", "v2"} {
			t.Run(version, func(t *testing.T) {
				rows := make(map[string][]rankListFilterRow, len(filterRows)+6)
				for key, value := range filterRows {
					rows[key] = value
				}
				orderKey := "order"
				shape := reflect.TypeOf(issueListQuery{})
				if version == "v1" {
					rows["updated_since"] = []rankListFilterRow{{query: url.Values{"updated_since": {stamp}}, keep: func(row model.IssueSummary) bool { return !row.UpdatedAt.Before(watermark) }}}
					rows["closed_since"] = []rankListFilterRow{{query: url.Values{"closed_since": {stamp}}, keep: func(row model.IssueSummary) bool { return row.ClosedAt != nil && !row.ClosedAt.Before(watermark) }}}
					rows["closed_before"] = []rankListFilterRow{{query: url.Values{"closed_before": {stamp}}, keep: func(row model.IssueSummary) bool { return row.ClosedAt != nil && row.ClosedAt.Before(watermark) }}}
					rows["as_of"] = []rankListFilterRow{{query: url.Values{"as_of": {cut.String()}}}}
				} else {
					orderKey, shape = "sort", reflect.TypeOf(issueListV2Query{})
					rows["roots"] = []rankListFilterRow{{query: url.Values{"roots": {"true"}}, keep: func(row model.IssueSummary) bool { return row.Parent == nil }}}
					rows["ancestor"] = []rankListFilterRow{{query: url.Values{"ancestor": {first}}, keep: isBelowFirst}}
					rows["updated_from"] = []rankListFilterRow{{query: url.Values{"updated_from": {stamp}}, keep: func(row model.IssueSummary) bool { return !row.UpdatedAt.Before(watermark) }}}
					rows["updated_to"] = []rankListFilterRow{{query: url.Values{"updated_to": {stamp}}, keep: func(row model.IssueSummary) bool { return row.UpdatedAt.Before(watermark) }}}
					rows["closed_from"] = []rankListFilterRow{{query: url.Values{"closed_from": {stamp}}, keep: func(row model.IssueSummary) bool { return row.ClosedAt != nil && !row.ClosedAt.Before(watermark) }}}
					rows["closed_to"] = []rankListFilterRow{{query: url.Values{"closed_to": {stamp}}, keep: func(row model.IssueSummary) bool { return row.ClosedAt != nil && row.ClosedAt.Before(watermark) }}}
					rows["ref"] = []rankListFilterRow{{query: url.Values{"ref": {first}}, keep: func(row model.IssueSummary) bool { return row.Key == first }}}
					rows["assignee"] = []rankListFilterRow{
						{query: url.Values{"assignee": {"me"}}, keep: func(row model.IssueSummary) bool { return row.Assignee != nil && *row.Assignee == "alice" }},
						{query: url.Values{"assignee": {"none"}}, keep: func(row model.IssueSummary) bool { return row.Assignee == nil }},
					}
					rows["without_label"] = []rankListFilterRow{{query: url.Values{"without_label": {"RANK-FILTER"}}, keep: func(row model.IssueSummary) bool {
						return !slices.Contains(row.Labels, "rank-filter")
					}}}
					rows["group"] = []rankListFilterRow{{query: url.Values{"group": {"project"}}, compare: func(a, b model.IssueSummary) int {
						aProject, _, _ := strings.Cut(a.Key, "-")
						bProject, _, _ := strings.Cut(b.Key, "-")
						if order := strings.Compare(aProject, bProject); order != 0 {
							return order
						}
						return compareRankListRows(a, b)
					}}}
					// after reads the page after ranked[9], its position in the rank order written
					// from the row's own fields, rank,created_at,key (checkRankListAfterPage).
					position := strings.Join([]string{ranked[9].Rank, ranked[9].CreatedAt.Format(time.RFC3339Nano), ranked[9].Key}, ",")
					rows["after"] = []rankListFilterRow{{query: url.Values{"after": {position}}}}
					requireRankListRefusal(t, handler, "/api/v2/issues?"+url.Values{"sort": {"rank"}, "after": {position}, "offset": {"7"}}.Encode(), "INVALID_QUERY")
				}
				rows[orderKey] = []rankListFilterRow{{}}
				keys := rankListQueryKeys(shape)
				// The order key keeps its row even if a query shape stops declaring it.
				if !slices.Contains(keys, orderKey) {
					keys = append(keys, orderKey)
				}
				for _, key := range keys {
					cases := rows[key]
					if len(cases) == 0 {
						t.Errorf("%s query key %q has no rank-order filter row", version, key)
						continue
					}
					for index, row := range cases {
						t.Run(key+"/"+strconv.Itoa(index), func(t *testing.T) {
							query := withQueryValue(row.query, orderKey, "rank")
							want := ranked
							if row.keep != nil {
								want = selectRows(row.keep)
								if len(want) == 0 || len(want) == len(ranked) {
									t.Fatalf("filter fixture %s selects %d of %d, want a nonempty proper subset", query.Encode(), len(want), len(ranked))
								}
							}
							if row.compare != nil {
								want = slices.Clone(want)
								slices.SortFunc(want, row.compare)
								if slices.Equal(summaryKeys(want), summaryKeys(ranked)) {
									t.Fatalf("group fixture %s does not change rank order", query.Encode())
								}
							}
							if key == "after" {
								query.Set("limit", "250")
								checkRankListAfterPage(t, handler, query, ranked, 10)
								return
							}
							limit, offset := 250, 0
							if key == "offset" {
								limit, offset = 50, 50
							} else if key == "limit" {
								limit = 7
							} else {
								query.Set("limit", "250")
							}
							checkRankListPage(t, handler, version, query, want, limit, offset, "rank")
						})
					}
				}
				for _, order := range []string{"", "status"} {
					query := url.Values{"limit": {"250"}}
					if order != "" {
						query.Set(orderKey, order)
					}
					checkRankListPage(t, handler, version, query, statusOrdered, 250, 0, "status")
				}
				if version == "v1" {
					for _, order := range []string{"", "rank", "status"} {
						query := url.Values{}
						want := statusOrdered
						if order != "" {
							query.Set(orderKey, order)
						}
						if order == "rank" {
							want = ranked
						}
						answer := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query.Encode(), nil, "alice")
						if answer.Code != http.StatusOK {
							t.Errorf("unpaged %s: %d %s", query.Encode(), answer.Code, answer.Body.String())
							continue
						}
						if got := summaryKeys(decodeBody[[]model.IssueSummary](t, answer)); !slices.Equal(got, summaryKeys(want)) {
							t.Errorf("unpaged %s: keys=%v, want %v", query.Encode(), got, summaryKeys(want))
						}
					}
				} else {
					for order, ascending := range map[string][]model.IssueSummary{"rank": ranked, "status": statusOrdered} {
						reversed := slices.Clone(ascending)
						slices.Reverse(reversed)
						checkRankListPage(t, handler, version, url.Values{"sort": {"-" + order}, "limit": {"250"}}, reversed, 250, 0, "")
					}
					requireRankListRefusal(t, handler, "/api/v2/issues?as_of="+url.QueryEscape(cut.String()), "QUERY_KEY_UNKNOWN")
				}
				requireRankListRefusal(t, handler, "/api/"+version+"/issues?"+orderKey+"=bogus", "INVALID_QUERY")
				for _, project := range append([]string{""}, projects...) {
					want := ranked
					statusWant := statusOrdered
					if project != "" {
						want = selectRows(func(row model.IssueSummary) bool { return strings.HasPrefix(row.Key, project+"-") })
						statusWant = slices.DeleteFunc(slices.Clone(statusOrdered), func(row model.IssueSummary) bool { return !strings.HasPrefix(row.Key, project+"-") })
					}
					if slices.Equal(summaryKeys(want), summaryKeys(statusWant)) {
						t.Fatalf("%s fixture does not distinguish rank order from default", project)
					}
					pageSize := 50
					if project != "" {
						pageSize = 17
					}
					var joined []string
					for offset := 0; offset < len(want); offset += pageSize {
						end := min(offset+pageSize, len(want))
						if slices.Equal(summaryKeys(want[offset:end]), summaryKeys(statusWant[offset:end])) {
							t.Fatalf("%s page [%d:%d] does not distinguish rank from status order", project, offset, end)
						}
						query := url.Values{orderKey: {"rank"}, "limit": {strconv.Itoa(pageSize)}, "offset": {strconv.Itoa(offset)}}
						if project != "" {
							query.Set("project", project)
						}
						joined = append(joined, checkRankListPage(t, handler, version, query, want, pageSize, offset, "rank")...)
					}
					if !slices.Equal(joined, summaryKeys(want)) {
						t.Errorf("%s joined pages=%v, want each issue once in rank order %v", project, joined, summaryKeys(want))
					}
					query := url.Values{orderKey: {"rank"}, "limit": {strconv.Itoa(pageSize)}, "offset": {strconv.Itoa(len(want) + 9)}}
					if project != "" {
						query.Set("project", project)
					}
					checkRankListPage(t, handler, version, query, want, pageSize, len(want)+9, "rank")
				}
			})
		}
		awaitDatabasePast(t, database, cut.Time())
		// This same-project move changes the first page. The old
		// state payload must still supply its earlier rank to the v1 cut.
		asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+last, map[string]any{"rank": map[string]string{"before": first}}, "alice")
		settle()
		present := decodeBody[[]model.IssueSummary](t, asOfWrite(t, handler, http.MethodGet, "/api/v1/issues", nil, "alice"))
		slices.SortFunc(present, compareRankListRows)
		if slices.Equal(summaryKeys(present), summaryKeys(ranked)) {
			t.Fatal("the move did not change the one order")
		}
		checkRankListPage(t, handler, "v1", url.Values{"order": {"rank"}, "limit": {"250"}}, present, 250, 0, "rank")
		checkRankListPage(t, handler, "v1", url.Values{"order": {"rank"}, "limit": {"250"}, "as_of": {cut.String()}}, ranked, 250, 0, "rank")
	})
}

// The page statement must read its ordered index before the limit, on both kinds of prepared
// plan. Capture the statement and arguments from real HTTP reads rather than copying its SQL.
func testCrossRankOrderedPagePlan(t *testing.T) {
	trace := &storetest.StatementTrace{}
	r := newCrossRankRig(t, trace)
	started := time.Now()
	defer func() {
		elapsed := time.Since(started).Seconds()
		t.Logf("rank page seed + reads: %.6f seconds", elapsed)
		if elapsed > 60 {
			t.Logf("ALERT: rank page seed + reads exceeded 60 seconds: %.6f", elapsed)
		}
	}()
	for project := 1; project <= 24; project++ {
		createTestProject(t, r.h, fmt.Sprintf("RANK%02d", project))
	}
	// Search vectors and embedding queues are not read by this listing. Skip their row
	// triggers only while bulk-loading this test's own database; indexes and foreign keys stay enabled.
	tx, err := r.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `alter table issues disable trigger user`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank, status, created_at, updated_at, closed_at)
		select project || '-' || number, project, number, 'Rank page fixture',
		       '{"kind":"user","id":"alice"}', 'U' || lpad(number::text, 6, '0'), status,
		       created, created, case when status = 'done' then created + interval '1 hour' end
		from (
			select 'RANK' || lpad(((n - 1) % 24 + 1)::text, 2, '0') as project,
			       (n - 1) / 24 + 1 as number,
			       (array['triage','backlog','todo','in_progress','done'])[(n + (n - 1) / 24) % 5 + 1] as status,
			       timestamptz '2026-01-01 00:00:00+00' + ((n - 1) / 48) * interval '1 second'
			           + (n % 3) * interval '1 microsecond' as created
			from generate_series(1, 221230) n
		) fixture`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `alter table issues enable trigger user`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	seedExec(t, r.db, "vacuum and analyze rank page fixture", `vacuum analyze issues`)
	t.Logf("rank page seed: %.6f seconds", time.Since(started).Seconds())
	var count, projects int
	if err := r.db.Pool.QueryRow(t.Context(), `select count(*), count(distinct project_key) from issues`).Scan(&count, &projects); err != nil {
		t.Fatal(err)
	}
	if count != 221230 || projects != 24 {
		t.Fatalf("seed holds %d issues in %d projects, want 221230 in 24", count, projects)
	}
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		r.h.ServeHTTP(w, request.WithContext(storetest.MarkStatements(request.Context(), request.URL.RequestURI())))
	}))
	defer httpServer.Close()
	for _, version := range []string{"v1", "v2"} {
		for _, project := range []string{"", "RANK13"} {
			name := version + "/all"
			index, where, orderKey := "issues_rank_order", "", "order"
			var arguments []any
			if project != "" {
				name, index, where = version+"/project", "issues_project_rank_order", "where project_key = $1"
				arguments = []any{project}
			}
			if version == "v2" {
				orderKey = "sort"
			}
			t.Run(name, func(t *testing.T) {
				var expected []string
				rows, err := r.db.Pool.Query(t.Context(), `select key from issues `+where+`
					order by rank asc, created_at asc, key asc limit 250`, arguments...)
				if err != nil {
					t.Fatal(err)
				}
				for rows.Next() {
					var key string
					if err := rows.Scan(&key); err != nil {
						t.Fatal(err)
					}
					expected = append(expected, key)
				}
				rows.Close()
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				query := url.Values{orderKey: {"rank"}, "limit": {"250"}, "offset": {"0"}}
				if project != "" {
					query.Set("project", project)
				}
				target := "/api/" + version + "/issues?" + query.Encode()
				request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, httpServer.URL+target, nil)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("X-Dispatch-User", "alice")
				response, err := httpServer.Client().Do(request)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				if response.StatusCode != http.StatusOK {
					t.Fatalf("GET %s: %s", target, response.Status)
				}
				var got []model.IssueSummary
				total := 0
				if version == "v1" {
					var answer model.IssueSummaryPage
					if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
						t.Fatal(err)
					}
					got, total = answer.Issues, answer.Total
					if answer.Order != "rank" {
						t.Errorf("page order = %q, want rank", answer.Order)
					}
				} else {
					var answer page[model.IssueSummary]
					if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
						t.Fatal(err)
					}
					got, total = answer.Items, answer.Total
				}
				wantTotal := 221230
				if project != "" {
					wantTotal = 9218
				}
				if len(got) != 250 || !slices.Equal(summaryKeys(got), expected) || total != wantTotal {
					t.Fatalf("GET %s: %d rows, total %d, keys %v; want ordered index's keys %v, total %d",
						target, len(got), total, summaryKeys(got), expected, wantTotal)
				}
				var listing *storetest.TracedStatement
				for _, sent := range trace.Statements(target) {
					if strings.Contains(sent.SQL, "as total, listed.in_page") {
						if listing != nil {
							t.Fatal("HTTP read sent more than one page statement")
						}
						statement := sent
						listing = &statement
					}
				}
				if listing == nil {
					t.Fatal("HTTP read sent no page statement")
				}
				for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
					t.Run(mode, func(t *testing.T) {
						plan, raw := explainCrossRankPage(t, r.db, *listing, mode)
						var page *analyzedNode
						for _, node := range plan.everyNode() {
							if node.SubplanName == "CTE page" {
								copy := node
								page = &copy
							}
							if node.NodeType == "Sort" || node.NodeType == "Incremental Sort" {
								if node.Rows > 250 {
									t.Errorf("%s produces %.0f rows, want at most 250\n%s", node.name(), node.Rows, raw)
								}
								for _, input := range node.Plans {
									if input.Rows > 250 {
										t.Errorf("%s consumes %.0f rows from %s, want at most 250\n%s", node.name(), input.Rows, input.name(), raw)
									}
								}
							}
						}
						if page == nil || page.NodeType != "Limit" || page.Rows != 250 || !crossRankPageReadsIndex(*page, index) {
							t.Errorf("page limit does not read %s in order\n%s", index, raw)
						}
					})
				}
			})
		}
	}
}

func explainCrossRankPage(t *testing.T, database *store.Store, listing storetest.TracedStatement, mode string) (analyzedNode, string) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), "set local plan_cache_mode = "+mode); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "prepare rank_page as "+listing.SQL); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := tx.Exec(t.Context(), "deallocate rank_page"); err != nil {
			t.Error(err)
		}
	}()
	var raw []byte
	if err := tx.QueryRow(t.Context(), "explain (analyze, buffers, format json) execute rank_page"+speedLiterals(t, listing.Args)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var plans []struct {
		Plan analyzedNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode rank page plan: %v (%s)", err, raw)
	}
	return plans[0].Plan, string(raw)
}

// Only these unary nodes preserve the index order on the path into the page limit. Finding
// the right index somewhere else (for the count, for example) does not satisfy this assertion.
func crossRankPageReadsIndex(node analyzedNode, index string) bool {
	switch node.NodeType {
	case "Index Scan", "Index Only Scan":
		return node.RelationName == "issues" && node.IndexName == index && node.ScanDirection == "Forward" && node.Loops > 0
	case "Limit", "Result":
		var inputs []analyzedNode
		for _, child := range node.Plans {
			if child.Relationship != "InitPlan" && child.Relationship != "SubPlan" {
				inputs = append(inputs, child)
			}
		}
		return len(inputs) == 1 && crossRankPageReadsIndex(inputs[0], index)
	default:
		return false
	}
}

type rankListFilterRow struct {
	query   url.Values
	keep    func(model.IssueSummary) bool
	compare func(model.IssueSummary, model.IssueSummary) int
}

func compareRankListRows(a, b model.IssueSummary) int {
	if order := strings.Compare(a.Rank, b.Rank); order != 0 {
		return order
	}
	if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
		return order
	}
	return strings.Compare(a.Key, b.Key)
}

// Both levels of v2 embedding matter: issueListV2Query embeds issueFiltersV2,
// which embeds pageQuery. A new query field needs an explicit row, not a skip list.
func rankListQueryKeys(shape reflect.Type) []string {
	var keys []string
	for index := range shape.NumField() {
		field := shape.Field(index)
		if field.Anonymous {
			keys = append(keys, rankListQueryKeys(field.Type)...)
		} else if key := field.Tag.Get("query"); key != "" && key != "-" {
			keys = append(keys, key)
		}
	}
	return keys
}

func checkRankListPage(t *testing.T, handler http.Handler, version string, query url.Values, all []model.IssueSummary, limit, offset int, order string) []string {
	t.Helper()
	target := "/api/" + version + "/issues?" + query.Encode()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Errorf("GET %s: status=%d body=%s, want 200 serving the requested order", target, response.Code, response.Body.String())
		return nil
	}
	var issues []model.IssueSummary
	var total, gotLimit, gotOffset int
	if version == "v1" {
		answer := decodeBody[model.IssueSummaryPage](t, response)
		issues, total, gotLimit, gotOffset = answer.Issues, answer.Total, answer.Limit, answer.Offset
		if answer.Order != order {
			t.Errorf("GET %s: page order=%q, want %q", target, answer.Order, order)
		}
	} else {
		answer := decodeBody[page[model.IssueSummary]](t, response)
		issues, total, gotLimit, gotOffset = answer.Items, answer.Total, answer.Limit, answer.Offset
	}
	start := min(offset, len(all))
	end := min(start+limit, len(all))
	got, want := summaryKeys(issues), summaryKeys(all[start:end])
	if !slices.Equal(got, want) || total != len(all) || gotLimit != limit || gotOffset != offset {
		t.Errorf("GET %s: keys=%v total=%d limit=%d offset=%d, want keys=%v total=%d limit=%d offset=%d", target,
			got, total, gotLimit, gotOffset, want, len(all), limit, offset)
	}
	return got
}

// checkRankListAfterPage reads the /api/v2 page query names, which reads after the row of all at
// from-1, and holds it to the rows of all from from on, within the page's limit: the page starts
// after the position, at offset 0, and total still counts all, the rows before it among them.
func checkRankListAfterPage(t *testing.T, handler http.Handler, query url.Values, all []model.IssueSummary, from int) {
	t.Helper()
	target := "/api/v2/issues?" + query.Encode()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Errorf("GET %s: status=%d body=%s, want 200 serving the page after the position", target, response.Code, response.Body.String())
		return
	}
	answer := decodeBody[page[model.IssueSummary]](t, response)
	want := summaryKeys(all[from:min(from+answer.Limit, len(all))])
	if got := summaryKeys(answer.Items); !slices.Equal(got, want) || answer.Total != len(all) || answer.Offset != 0 || answer.Limit != 250 {
		t.Errorf("GET %s: keys=%v total=%d limit=%d offset=%d, want keys=%v total=%d limit=250 offset=0", target,
			got, answer.Total, answer.Limit, answer.Offset, want, len(all))
	}
}

func requireRankListRefusal(t *testing.T, handler http.Handler, target, code string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusBadRequest {
		t.Errorf("GET %s: status=%d body=%s, want 400 %s", target, response.Code, response.Body.String(), code)
		return
	}
	if got := decodeBody[refusalAnswer](t, response).Code; got != code {
		t.Errorf("GET %s: code=%s, want %s", target, got, code)
	}
}

// crossRankRig gives every move row a database and a server of its own. Ranks and creation
// times are set directly because only the move, not a fixture route, may change board ranks.
type crossRankRig struct {
	t        *testing.T
	h        http.Handler
	db       *store.Store
	projects map[string]bool
}

func newCrossRankRig(t *testing.T, tracer pgx.QueryTracer) *crossRankRig {
	t.Helper()
	h, db, _ := newTestServer(t, testServerOptions{settle: time.Hour, tracer: tracer})
	return &crossRankRig{t: t, h: h, db: db, projects: map[string]bool{}}
}

func (r *crossRankRig) issue(project, rank string, ordinal int) string {
	r.t.Helper()
	if !r.projects[project] {
		createTestProject(r.t, r.h, project)
		r.projects[project] = true
	}
	key := createOutcomeIssue(r.t, r.h, project, fmt.Sprintf("Card %s %d", project, ordinal))
	seedExec(r.t, r.db, "board rank fixture", `update issues set rank = $2, created_at = $3 where key = $1`,
		key, rank, time.Date(2026, 1, 1, 0, 0, ordinal, 0, time.UTC))
	return key
}

type crossRankCard struct {
	Key, Project, Rank string
}

type crossRankSnapshot struct {
	cards  []crossRankCard
	cursor int64
}

func (r *crossRankRig) snapshot() crossRankSnapshot {
	r.t.Helper()
	rows, err := r.db.Pool.Query(r.t.Context(), `select key, project_key, rank from issues order by rank, created_at, key`)
	if err != nil {
		r.t.Fatal(err)
	}
	cards, err := pgx.CollectRows(rows, pgx.RowToStructByPos[crossRankCard])
	if err != nil {
		r.t.Fatal(err)
	}
	var cursor int64
	if err := r.db.Pool.QueryRow(r.t.Context(), `select coalesce(max(id), 0) from events`).Scan(&cursor); err != nil {
		r.t.Fatal(err)
	}
	return crossRankSnapshot{cards, cursor}
}

func crossRankKeys(cards []crossRankCard, exclude ...string) []string {
	keys := make([]string, 0, len(cards))
	for _, card := range cards {
		if !slices.Contains(exclude, card.Key) {
			keys = append(keys, card.Key)
		}
	}
	return keys
}

func (r *crossRankRig) keepsOthers(before crossRankSnapshot, moved ...string) {
	r.t.Helper()
	after := r.snapshot()
	if got, want := crossRankKeys(after.cards, moved...), crossRankKeys(before.cards, moved...); !slices.Equal(got, want) {
		r.t.Fatalf("order apart from moved %v: got %v, want %v", moved, got, want)
	}
}

func (r *crossRankRig) between(moved, after, before string, adjacent bool) {
	r.t.Helper()
	keys := crossRankKeys(r.snapshot().cards)
	at := slices.Index(keys, moved)
	if at < 0 {
		r.t.Fatalf("moved issue %s absent from %v", moved, keys)
	}
	if after != "" {
		index := slices.Index(keys, after)
		if index < 0 || index >= at || (adjacent && index+1 != at) {
			r.t.Fatalf("%s did not land after %s (adjacent %t): %v", moved, after, adjacent, keys)
		}
	}
	if before != "" {
		index := slices.Index(keys, before)
		if index < 0 || index <= at || (adjacent && at+1 != index) {
			r.t.Fatalf("%s did not land before %s (adjacent %t): %v", moved, before, adjacent, keys)
		}
	}
}

func crossRankCall(name, moved, after, before string) rankRaceCall {
	place := map[string]string{}
	if after != "" {
		place["after"] = after
	}
	if before != "" {
		place["before"] = before
	}
	return rankRaceCall{name, http.MethodPatch, "/api/v1/issues/" + moved, map[string]any{"rank": place}, http.StatusOK}
}

func (r *crossRankRig) move(moved, after, before string) {
	r.t.Helper()
	commitSerialRankCalls(r.t, r.h, crossRankCall("move "+moved, moved, after, before))
}

// Every issue whose rank changed gets one whole-issue event with that rank, on its own owner.
// Events of rewritten issues name only the moved issue as their cause, not other run members.
func (r *crossRankRig) events(before crossRankSnapshot, moved ...string) {
	r.t.Helper()
	after := r.snapshot()
	old, changed := map[string]string{}, map[string]string{}
	for _, card := range before.cards {
		old[card.Key] = card.Rank
	}
	for _, card := range after.cards {
		if rank, exists := old[card.Key]; exists && rank != card.Rank {
			changed[card.Key] = card.Rank
		}
	}
	rows, err := r.db.Pool.Query(r.t.Context(), `select issue_key, payload from events where id > $1 and type = 'issue.updated' order by id`, before.cursor)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]int{}
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			r.t.Fatal(err)
		}
		var payload model.IssueEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			r.t.Fatal(err)
		}
		seen[key]++
		if expected, ok := changed[key]; !ok || payload.Rank != expected || payload.Key != key || payload.Project == "" || payload.Title == "" || payload.LastSeq == 0 || !slices.Contains(payload.Changed, "rank") {
			r.t.Errorf("event on %s = %s; want one full payload with changed rank %q", key, raw, expected)
		}
		if slices.Contains(moved, key) {
			if payload.Cause != nil {
				r.t.Errorf("moved issue %s names a rewrite cause: %+v", key, payload.Cause)
			}
		} else if payload.Cause == nil || payload.Cause.Kind != model.IssueEventCauseRank || !slices.Contains(moved, payload.Cause.Issue) || !slices.Equal(payload.Changed, []string{"rank"}) {
			r.t.Errorf("rewrite on %s lacks rank-only change and moved cause: %s", key, raw)
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	for key := range changed {
		if seen[key] != 1 {
			r.t.Errorf("%s rank changed but got %d issue.updated events, want 1", key, seen[key])
		}
	}
	for key, count := range seen {
		if _, ok := changed[key]; !ok || count != 1 {
			r.t.Errorf("unexpected issue.updated on %s, count %d", key, count)
		}
	}
}

func crossRankContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(testwait.Context(t), 10*time.Second)
}

func requireCrossRankAnswer(t *testing.T, trace *storetest.StatementTrace, call rankRaceCall, answer <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	response := testwait.Receive(t, call.name+" to finish", answer)
	if response.Code != call.status {
		t.Fatalf("%s: %d %s", call.name, response.Code, response.Body)
	}
	for _, statement := range trace.Statements(call.name) {
		var pgErr *pgconn.PgError
		if errors.As(statement.Err, &pgErr) && pgErr.Code == "40P01" {
			t.Fatalf("deadlock: %s: %v", statement, pgErr)
		}
	}
	return response
}

func testCrossRankConcurrentGap(t *testing.T) {
	trace := &storetest.StatementTrace{}
	pauses := []*storetest.StatementPause{}
	for _, name := range []string{"move P", "move R"} {
		pauses = append(pauses, storetest.NewStatementPause(func(s storetest.TracedStatement) bool {
			return s.Request == name && storetest.ClassifyStatement(s).Class == storetest.RankLock
		}))
	}
	for _, pause := range pauses {
		defer pause.Release()
	}
	r := newCrossRankRig(t, storetest.CombineTracers(trace, pauses[0], pauses[1]))
	a, b := r.issue("TT", "A", 1), r.issue("TT", "M", 2)
	p, q := r.issue("PP", "z", 3), r.issue("RR", "y", 4)
	before := r.snapshot()
	ctx, cancel := crossRankContext(t)
	defer cancel()
	x, y := crossRankCall("move P", p, a, b), crossRankCall("move R", q, a, b)
	first := x.start(t, ctx, r.h)
	heldX := awaitRankRacePause(t, ctx, x, first, pauses[0].Arrived())
	second := y.start(t, ctx, r.h)
	// Both moves name T's owners, so the canonical owner-lock call serializes them before
	// their separate project rank locks. Observe the second connection waiting, then let
	// the first commit; waiting for both rank pauses at once would deadlock the fixture.
	waitingPID := awaitRankRaceWait(t, ctx, r.db, trace, y, second, heldX.PID)
	if heldX.PID == waitingPID {
		t.Fatal("the simultaneous moves used one connection")
	}
	pauses[0].Release()
	requireCrossRankAnswer(t, trace, x, first)
	heldY := awaitRankRacePause(t, ctx, y, second, pauses[1].Arrived())
	if heldY.PID != waitingPID {
		t.Fatal("the second move changed connections inside its transaction")
	}
	pauses[1].Release()
	requireCrossRankAnswer(t, trace, y, second)
	r.between(p, a, b, false)
	r.between(q, a, b, false)
	r.keepsOthers(before, p, q)
	r.events(before, p, q)
}

func testCrossRankEqualRun(t *testing.T) {
	for _, third := range []bool{false, true} {
		t.Run(fmt.Sprint(third), func(t *testing.T) {
			r := newCrossRankRig(t, nil)
			// Equal creation times make key, not creation order, decide the first two.
			a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 1)
			// B, which the move rewrites, stands under a two-level chain of its own project whose
			// cards rank before the M run and so stay out of it.
			parent, grandparent := r.issue("BB", "L", 3), r.issue("BB", "K", 4)
			reparentFormIssue(t, r.h, b, parent)
			reparentFormIssue(t, r.h, parent, grandparent)
			chain := []string{parent, grandparent}
			if got := ancestorsOf(t, r.h, b); !slices.Equal(got, chain) {
				t.Fatalf("the fixture's chain above %s is %v, want %v", b, got, chain)
			}
			if third {
				r.issue("CC", "M", 2)
			}
			r.issue("TT", "z", 8)
			moved := r.issue("PP", "y", 9)
			before := r.snapshot()
			r.move(moved, a, b)
			r.between(moved, a, b, true)
			r.keepsOthers(before, moved)
			r.events(before, moved)
			// B's rewrite carries B's chain, parent first, as its ancestors.
			var carried [][]string
			for _, event := range resolvedLogEventsAfter(t, r.db, before.cursor) {
				if event.key == b && event.kind == "issue.updated" {
					carried = append(carried, event.payload.Ancestors)
				}
			}
			if len(carried) != 1 || !slices.Equal(carried[0], chain) {
				t.Errorf("the rewrite of %s carries ancestors %v, want one issue.updated carrying %v", b, carried, chain)
			}
			// The rank-v prefix before B must not be rewritten.
			var rank string
			if err := r.db.Pool.QueryRow(t.Context(), `select rank from issues where key = $1`, a).Scan(&rank); err != nil {
				t.Fatal(err)
			}
			if rank != "M" {
				t.Fatalf("equal-run prefix rewritten to %q", rank)
			}
		})
	}
}

// A PATCH that also retitles self must not share its changed fields or title with run rewrites.
func testCrossRankTitleAndRankEvent(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b, c := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("CC", "M", 3)
	moved, tail := r.issue("PP", "y", 4), r.issue("TT", "z", 5)
	// Both rewritten suffix members have parents, with different ancestor depths, so the
	// emitted payloads must retain the batch's result for each issue rather than a root's [].
	asOfWrite(t, r.h, http.MethodPatch, "/api/v1/issues/"+b, map[string]any{"parent": a}, "alice")
	asOfWrite(t, r.h, http.MethodPatch, "/api/v1/issues/"+c, map[string]any{"parent": b}, "alice")
	ancestors := map[string][]string{b: {a}, c: {b, a}}
	titles := make(map[string]string, 5)
	for _, key := range []string{a, b, c, moved, tail} {
		titles[key] = readTestIssue(t, r.h, key).Title
	}
	before := r.snapshot()
	title := "Retitled while moving"
	response := dispatchRequest(t, r.h, http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{
		"title": title, "rank": map[string]string{"after": a, "before": b},
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("retitle and move: %d %s", response.Code, response.Body)
	}
	answer := decodeBody[model.Issue](t, response)
	if answer.Key != moved || answer.Title != title || answer.Rank == "y" {
		t.Fatalf("retitle and move answer: %+v", answer)
	}
	r.between(moved, a, b, true)
	r.keepsOthers(before, moved)
	r.events(before, moved)
	titles[moved] = title
	for _, card := range r.snapshot().cards {
		issue := readTestIssue(t, r.h, card.Key)
		if issue.Title != titles[card.Key] || issue.Rank != card.Rank {
			t.Errorf("stored %s: title %q, rank %q; want %q, %q", card.Key, issue.Title, issue.Rank, titles[card.Key], card.Rank)
		}
		switch card.Key {
		case a:
			if card.Rank != "M" {
				t.Errorf("unchanged run prefix %s has rank %q, want M", a, card.Rank)
			}
		case b, c:
			if card.Rank == "M" {
				t.Errorf("run issue %s kept its old rank", card.Key)
			}
		case moved:
			if card.Rank != answer.Rank {
				t.Errorf("stored moved rank %q differs from answer %q", card.Rank, answer.Rank)
			}
		case tail:
			if card.Rank != "z" {
				t.Errorf("outside-run issue %s has rank %q, want z", tail, card.Rank)
			}
		}
	}
	rows, err := r.db.Pool.Query(t.Context(), `select payload from events where id > $1 and type = 'issue.updated' order by id`, before.cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var payload model.IssueEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		if want := ancestors[payload.Key]; !slices.Equal(payload.Ancestors, want) {
			t.Errorf("event on %s has ancestors %v, want actual parent chain %v", payload.Key, payload.Ancestors, want)
		}
		if payload.Title != titles[payload.Key] {
			t.Errorf("event on %s has title %q, want %q", payload.Key, payload.Title, titles[payload.Key])
		}
		if payload.Key == moved && (len(payload.Changed) != 2 || !slices.Contains(payload.Changed, "title") || !slices.Contains(payload.Changed, "rank")) {
			t.Errorf("moved event changed = %v, want only title and rank", payload.Changed)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func testCrossRankOwnLock(t *testing.T) {
	trace := &storetest.StatementTrace{}
	pause := storetest.NewStatementPause(func(s storetest.TracedStatement) bool {
		return s.Request == "own lock" && storetest.ClassifyStatement(s).Class == storetest.RankLock
	})
	defer pause.Release()
	r := newCrossRankRig(t, storetest.CombineTracers(trace, pause))
	a, b, moved := r.issue("AA", "A", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
	before := r.snapshot()
	ctx, cancel := crossRankContext(t)
	defer cancel()
	call := crossRankCall("own lock", moved, a, b)
	answer := call.start(t, ctx, r.h)
	held := awaitRankRacePause(t, ctx, call, answer, pause.Arrived())
	var keys []int64
	rows, err := r.db.Pool.Query(ctx, `select (classid::bigint << 32) | objid::bigint from pg_locks
		where pid = $1 and database = (select oid from pg_database where datname = current_database())
			and locktype = 'advisory' and objsubid = 1 and granted`, held.PID)
	if err != nil {
		t.Fatal(err)
	}
	keys, err = pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	var want int64
	if err := r.db.Pool.QueryRow(ctx, `select hashtext('issue-rank:PP')::bigint`).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(keys, []int64{want}) {
		t.Fatalf("held project rank keys %v; want only PP key %d", keys, want)
	}
	pause.Release()
	requireCrossRankAnswer(t, trace, call, answer)
	r.keepsOthers(before, moved)
	r.events(before, moved)
}

func testCrossRankProjectOrders(t *testing.T) {
	r := newCrossRankRig(t, nil)
	projects := []string{"AA", "BB", "CC", "DD"}
	var movers []string
	for _, project := range projects {
		for i := range 8 {
			key := r.issue(project, string(rune('A'+i)), i*4+slices.Index(projects, project))
			if i < 5 {
				movers = append(movers, key)
			}
		}
	}
	initial := r.snapshot()
	for index, moved := range movers {
		before := r.snapshot()
		others := make([]crossRankCard, 0, len(before.cards)-1)
		for _, card := range before.cards {
			if card.Key != moved {
				others = append(others, card)
			}
		}
		var a, b string
		for offset := range len(others) - 1 {
			i := (index + offset) % (len(others) - 1)
			if others[i].Project != strings.Split(moved, "-")[0] && others[i+1].Project != strings.Split(moved, "-")[0] {
				a, b = others[i].Key, others[i+1].Key
				break
			}
		}
		if a == "" {
			t.Fatal("fixture has no foreign gap")
		}
		r.move(moved, a, b)
		r.between(moved, a, b, false)
		r.keepsOthers(before, moved)
		r.events(before, moved)
	}
	final := r.snapshot()
	for _, project := range projects {
		filter := func(cards []crossRankCard) []string {
			var keys []string
			for _, card := range cards {
				if card.Project == project && !slices.Contains(movers, card.Key) {
					keys = append(keys, card.Key)
				}
			}
			return keys
		}
		if got, want := filter(final.cards), filter(initial.cards); !slices.Equal(got, want) {
			t.Fatalf("%s retained order %v, want %v", project, got, want)
		}
	}
}

func testCrossRankOneNeighbour(t *testing.T) {
	for _, row := range []struct {
		name               string
		after, equal, edge bool
	}{
		{"after", true, false, false}, {"before", false, false, false},
		{"after-end", true, false, true}, {"before-start", false, false, true},
		{"after-equal", true, true, false}, {"before-equal", false, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCrossRankRig(t, nil)
			lower, upper := "A", "z"
			if row.equal {
				lower, upper = "M", "M"
			}
			a, b := r.issue("AA", lower, 1), r.issue("BB", upper, 2)
			moved := r.issue("PP", "U", 3)
			after, before := "", ""
			if row.after {
				after = a
				if row.edge {
					after = b
				}
			} else {
				before = b
				if row.edge {
					before = a
				}
			}
			snapshot := r.snapshot()
			r.move(moved, after, before)
			r.between(moved, after, before, true)
			r.keepsOthers(snapshot, moved)
			r.events(snapshot, moved)
		})
	}
	t.Run("creates-and-empty-placement-stay-project-local", func(t *testing.T) {
		r := newCrossRankRig(t, nil)
		parent := r.issue("AA", "A", 1)
		r.issue("AA", "M", 2)
		r.issue("BB", "B", 3)
		child := createdIssue(t, "create below parent", dispatchRequest(t, r.h, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "AA", "title": "Project-local child", "parent": parent, "force": true,
		}, "alice"))
		if child.Rank != "G" {
			t.Fatalf("below-parent create used another project's gap: rank %q, want G", child.Rank)
		}
		r.issue("BB", "z", 4)
		last := createdIssue(t, "create at own project's end", dispatchRequest(t, r.h, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "AA", "title": "Project-local last", "force": true,
		}, "alice"))
		if last.Rank != "N" {
			t.Fatalf("root create rank = %q, want N after own project's M", last.Rank)
		}
		r.move(parent, "", "")
		var rank string
		if err := r.db.Pool.QueryRow(t.Context(), `select rank from issues where key = $1`, parent).Scan(&rank); err != nil {
			t.Fatal(err)
		}
		if rank != "O" {
			t.Fatalf("rank:{} = %q, want O after own project's N", rank)
		}
	})
}

func crossRankRunPause(name string) *storetest.StatementPause {
	return storetest.NewStatementPause(func(s storetest.TracedStatement) bool {
		// EarlierRankLockOrder is read after the unlocked run and before any lock.
		return s.Request == name && strings.Contains(s.SQL, "from server_process_rank_lock_order")
	})
}

func testCrossRankRestarts(t *testing.T) {
	t.Run("two-runs", func(t *testing.T) {
		trace := &storetest.StatementTrace{}
		px, py := crossRankRunPause("equal X"), crossRankRunPause("equal Y")
		defer px.Release()
		defer py.Release()
		r := newCrossRankRig(t, storetest.CombineTracers(trace, px, py))
		a := r.issue("AA", "M", 1)
		x := r.issue("PP", "M", 2)
		y := r.issue("QQ", "M", 3)
		b := r.issue("BB", "M", 4)
		c := r.issue("CC", "M", 5)
		before := r.snapshot()
		ctx, cancel := crossRankContext(t)
		defer cancel()
		cx, cy := crossRankCall("equal X", x, a, y), crossRankCall("equal Y", y, a, x)
		ax := cx.start(t, ctx, r.h)
		awaitRankRacePause(t, ctx, cx, ax, px.Arrived())
		ay := cy.start(t, ctx, r.h)
		awaitRankRacePause(t, ctx, cy, ay, py.Arrived())
		px.Release()
		py.Release()
		requireCrossRankAnswer(t, trace, cx, ax)
		requireCrossRankAnswer(t, trace, cy, ay)
		r.keepsOthers(before, x, y)
		keys := crossRankKeys(r.snapshot().cards)
		if keys[0] != a || keys[len(keys)-2] != b || keys[len(keys)-1] != c {
			t.Fatalf("concurrent equal moves changed other places: %v", keys)
		}
		if len(trace.Transactions(cx.name))+len(trace.Transactions(cy.name)) < 3 {
			t.Fatal("the changed equal placement never restarted")
		}
	})
	t.Run("new-run-member", func(t *testing.T) {
		trace := &storetest.StatementTrace{}
		pause := crossRankRunPause("joining run")
		defer pause.Release()
		r := newCrossRankRig(t, storetest.CombineTracers(trace, pause))
		a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
		r.issue("CC", "M", 4)
		moved := r.issue("PP", "z", 5)
		// Create the third project before the pause; the insertion itself happens after the run read.
		createTestProject(t, r.h, "JOIN")
		ctx, cancel := crossRankContext(t)
		defer cancel()
		call := crossRankCall("joining run", moved, a, b)
		answer := call.start(t, ctx, r.h)
		awaitRankRacePause(t, ctx, call, answer, pause.Arrived())
		seedExec(t, r.db, "new issue joins the run", `insert into issues (key, number, project_key, title, rank, created_by, created_at)
			values ('JOIN-1', 1, 'JOIN', 'Joined after unlocked read', 'M', '{}', '2026-01-01T00:00:03Z')`)
		before := r.snapshot()
		pause.Release()
		requireCrossRankAnswer(t, trace, call, answer)
		r.between(moved, a, b, true)
		r.keepsOthers(before, moved)
		r.events(before, moved)
		if len(trace.Transactions(call.name)) != 2 {
			t.Fatalf("transactions = %d, want one abandoned and one committed attempt", len(trace.Transactions(call.name)))
		}
	})
	t.Run("three-changes-apply-nothing", func(t *testing.T) {
		trace := &storetest.StatementTrace{}
		churn := &crossRankChurn{ctx: testwait.Context(t)}
		r := newCrossRankRig(t, storetest.CombineTracers(trace, churn))
		churn.db = storetest.Reopened(t, r.db, func(config *pgxpool.Config) { config.ConnConfig.Tracer = nil })
		a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
		createTestProject(t, r.h, "CHURN")
		before := r.snapshot()
		var original string
		if err := r.db.Pool.QueryRow(t.Context(), `select to_jsonb(i)::text from issues i where key = $1`, moved).Scan(&original); err != nil {
			t.Fatal(err)
		}
		call := crossRankCall("churn", moved, a, b)
		call.status = http.StatusConflict
		call.body["title"] = "This title must roll back"
		ctx, cancel := crossRankContext(t)
		defer cancel()
		answer := testwait.Receive(t, "third changed placement attempt", call.start(t, ctx, r.h))
		if churn.err != nil {
			t.Fatalf("insert fixture run member: %v", churn.err)
		}
		if answer.Code != call.status {
			t.Fatalf("third changed placement attempt: %d %s", answer.Code, answer.Body)
		}
		if code, _ := refusalOf(t, answer); code != "RANK_CONTENDED" {
			t.Fatalf("third changed attempt = %s", answer.Body)
		}
		if churn.changes != rankMoveAttempts || len(trace.Transactions(call.name)) != rankMoveAttempts {
			t.Fatalf("attempts=%d changes=%d; want exactly three", len(trace.Transactions(call.name)), churn.changes)
		}
		var current string
		if err := r.db.Pool.QueryRow(t.Context(), `select to_jsonb(i)::text from issues i where key = $1`, moved).Scan(&current); err != nil {
			t.Fatal(err)
		}
		if current != original {
			t.Fatal("third-attempt refusal changed the moved row")
		}
		after := r.snapshot()
		if after.cursor != before.cursor {
			t.Fatal("abandoned attempts appended events")
		}
		for _, card := range before.cards {
			for _, now := range after.cards {
				if now.Key == card.Key && now != card {
					t.Fatalf("abandoned attempts changed %s", card.Key)
				}
			}
		}
	})
}

// Insert a fresh run member after each unlocked run read, on another connection. The callback
// never runs inside the move's transaction, so those fixture inserts survive its rollbacks.
type crossRankChurn struct {
	db      *store.Store
	ctx     context.Context
	changes int
	err     error
}

type crossRankChurnRead struct{}

func (c *crossRankChurn) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from server_process_rank_lock_order") {
		return context.WithValue(ctx, crossRankChurnRead{}, true)
	}
	return ctx
}

func (c *crossRankChurn) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(crossRankChurnRead{}) != true || data.Err != nil || c.err != nil {
		return
	}
	c.changes++
	// The move's context carries the pool's held-connection guard. This is another actor's
	// committed fixture write, so use the test's independent context and pool.
	_, c.err = c.db.Pool.Exec(c.ctx, `insert into issues (key, number, project_key, title, rank, created_by, created_at)
		values ($1, $2, 'CHURN', 'New run member', 'M', '{}', $3)`,
		fmt.Sprintf("CHURN-%d", c.changes), c.changes, time.Date(2026, 1, 1, 0, 0, 2+c.changes, 0, time.UTC))
}

// Waiting for a particular advisory key, not merely for some lock or for elapsed time, is the
// observation that proves the move takes a rewritten project's rank lock.
func awaitCrossRankKey(t *testing.T, ctx context.Context, r *crossRankRig, trace *storetest.StatementTrace, call rankRaceCall, answer <-chan *httptest.ResponseRecorder, key int64) uint32 {
	t.Helper()
	var pid uint32
	testwait.Eventually(t, call.name+" to wait for its required rank key", func() bool {
		select {
		case early := <-answer:
			t.Fatalf("%s completed without waiting for key %d: %d %s", call.name, key, early.Code, early.Body)
		default:
		}
		if ctx.Err() != nil {
			t.Fatalf("%s did not wait for key %d: %v", call.name, key, ctx.Err())
		}
		for _, transaction := range trace.Transactions(call.name) {
			// Only the separate one-key wait is eligible, not the abandoned write's PID.
			if len(transaction) != 2 || storetest.ClassifyStatement(transaction[1]).Class != storetest.RankLock ||
				strings.Contains(transaction[1].SQL, "pg_try_") {
				continue
			}
			var waiting bool
			err := r.db.Pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity a join pg_locks l using(pid)
				where a.datname = current_database() and a.pid = $1 and a.`+lockwaittest.WaitingOn("advisory")+`
					and l.database = (select oid from pg_database where datname = current_database())
					and l.locktype = 'advisory' and not l.granted and l.objsubid = 1
					and ((l.classid::bigint << 32) | l.objid::bigint) = $2)`, transaction[0].PID, key).Scan(&waiting)
			if err != nil {
				t.Fatal(err)
			}
			if waiting {
				pid = transaction[0].PID
				return true
			}
		}
		return false
	})
	return pid
}

func testCrossRankWaitsForCreate(t *testing.T) {
	trace := &storetest.StatementTrace{}
	pause := storetest.NewStatementPause(func(s storetest.TracedStatement) bool {
		return s.Request == "Q create" && strings.Contains(s.SQL, "select rank from issues") && strings.Contains(s.SQL, "project_key = $2")
	})
	defer pause.Release()
	r := newCrossRankRig(t, storetest.CombineTracers(trace, pause))
	a, b, moved := r.issue("AA", "M", 1), r.issue("QQ", "M", 2), r.issue("PP", "z", 3)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	create := rankRaceCall{"Q create", http.MethodPost, "/api/v1/issues", map[string]any{"project": "QQ", "title": "New last of Q", "force": true}, http.StatusCreated}
	created := create.start(t, ctx, r.h)
	awaitRankRacePause(t, ctx, create, created, pause.Arrived())
	call := crossRankCall("rewrite Q last", moved, a, b)
	answer := call.start(t, ctx, r.h)
	var key int64
	if err := r.db.Pool.QueryRow(ctx, `select hashtext('issue-rank:QQ')::bigint`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	awaitCrossRankKey(t, ctx, r, trace, call, answer, key)
	pause.Release()
	creation := requireCrossRankAnswer(t, trace, create, created)
	newKey := decodeBody[model.Issue](t, creation).Key
	requireCrossRankAnswer(t, trace, call, answer)
	r.between(moved, a, b, true)
	var duplicates int
	if err := r.db.Pool.QueryRow(ctx, `select count(*) from (select rank from issues where project_key = 'QQ' group by rank having count(*) > 1) d`).Scan(&duplicates); err != nil {
		t.Fatal(err)
	}
	if duplicates != 0 {
		t.Fatalf("Q has %d duplicate ranks", duplicates)
	}
	var last string
	if err := r.db.Pool.QueryRow(ctx, `select key from issues where project_key = 'QQ' order by rank desc, created_at desc, key desc limit 1`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if last != newKey {
		t.Fatalf("Q last = %s, want new issue %s", last, newKey)
	}
}

func testCrossRankCollidingProjectKeys(t *testing.T) {
	trace := &storetest.StatementTrace{}
	r := newCrossRankRig(t, trace)
	var pair []string
	if err := r.db.Pool.QueryRow(t.Context(), `select array_agg(p order by p collate "C") from (
		select 'K' || g as p, hashtext('issue-rank:K' || g) as k from generate_series(1, 300000) g
		) names group by k having count(*) > 1 limit 1`).Scan(&pair); err != nil {
		t.Fatalf("find a real hash collision: %v", err)
	}
	p, q := pair[0], pair[1]
	middle := p + "A"
	if !projectKeyPattern.MatchString(p) || !projectKeyPattern.MatchString(q) || !projectKeyPattern.MatchString(middle) || !(p < middle && middle < q) {
		t.Fatalf("collision names cannot form P < R < T: %v, %s", pair, middle)
	}
	a, b := r.issue("ANCHOR", "M", 1), r.issue(middle, "M", 2)
	c, d := r.issue("ANCHOR", "U", 3), r.issue(q, "U", 4)
	x, y := r.issue(p, "z", 5), r.issue(middle, "y", 6)
	guards := storetest.Reopened(t, r.db, func(config *pgxpool.Config) { config.ConnConfig.Tracer = nil })
	requireRankTryStopsAtTheLowestKey(t, r, guards, p, x, a, b)
	tried := []string{p, q, middle, p}
	storetest.RequireRankTryKeyOrder(t, t.Context(), r.db.Pool, tried)
	// The control: the same statement numbering its keys by their projects' names, so that it
	// tries them in project-name order, fails the plan check, whether or not its nonblocking tries
	// could deadlock.
	byKey := storetest.RankTrySQL()
	byName := strings.Replace(byKey, "over (order by ", "over (order by min(p), ", 1)
	if byName == byKey {
		t.Fatalf("the equal-path try statement has no window `over (order by` to put in project-name order: %s", byKey)
	}
	explaintest.RequireControlFails(t, "the equal-path try statement ordered by project name", "the control",
		"tries in numeric key order from tries in project-name order", nil,
		func(tb testing.TB) { storetest.CheckRankTryKeyOrder(tb, t.Context(), r.db.Pool, byName, tried) })
	ctx, cancel := crossRankContext(t)
	defer cancel()
	// Hold both numeric keys. Each move must abandon its owners and enter a separate wait
	// on the lower key. EXPLAIN above, not this nonblocking schedule, proves try-call order.
	one, err := guards.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer one.Rollback(context.Background())
	two, err := guards.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer two.Rollback(context.Background())
	if _, err := rankorder.Lock(ctx, one, rankorder.Board(p)); err != nil {
		t.Fatal(err)
	}
	if _, err := rankorder.Lock(ctx, two, rankorder.Board(middle)); err != nil {
		t.Fatal(err)
	}
	var kp, kr int64
	if err := r.db.Pool.QueryRow(ctx, `select hashtext('issue-rank:' || $1)::bigint, hashtext('issue-rank:' || $2)::bigint`, p, middle).Scan(&kp, &kr); err != nil {
		t.Fatal(err)
	}
	if kp == kr {
		t.Fatal("R also collides with P and T; need two distinct keys")
	}
	cx, cy := crossRankCall("collision P R", x, a, b), crossRankCall("collision R T", y, c, d)
	ax, ay := cx.start(t, ctx, r.h), cy.start(t, ctx, r.h)
	awaitCrossRankKey(t, ctx, r, trace, cx, ax, min(kp, kr))
	awaitCrossRankKey(t, ctx, r, trace, cy, ay, min(kp, kr))
	if err := one.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := two.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireCrossRankAnswer(t, trace, cx, ax)
	requireCrossRankAnswer(t, trace, cy, ay)
	r.between(x, a, b, true)
	r.between(y, c, d, true)
}

// requireRankTryStopsAtTheLowestKey holds, on a connection of its own, the lowest of the rank
// keys that the move of moved between after and before on project's board takes, and requires the
// move's try of its rank locks (LockPlacement) to answer that key contended and to hold no key
// above it: a try that went on past the refused key would hold a key that a move waiting for the
// refused one then needs.
func requireRankTryStopsAtTheLowestKey(t *testing.T, r *crossRankRig, guards *store.Store, project, moved, after, before string) {
	t.Helper()
	ctx := t.Context()
	placement, err := rankorder.PlaceOnBoard(ctx, r.db.Pool, project, moved, rankorder.Place{After: &after, Before: &before})
	if err != nil || !placement.Equal() {
		t.Fatalf("equal placement of %s = %+v, %v", moved, placement, err)
	}
	type rankKey struct {
		Project string
		Key     int64
	}
	rows, err := r.db.Pool.Query(ctx, `select min(p), hashtext('issue-rank:' || p)::bigint as k
		from unnest($1::text[]) as p group by k order by k`, placement.Projects())
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rankKey])
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) < 2 {
		t.Fatalf("the move of %s takes the rank keys %+v; want a key above the lowest", moved, keys)
	}
	holder, err := guards.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := rankorder.Lock(ctx, holder, rankorder.Board(keys[0].Project)); err != nil {
		t.Fatal(err)
	}
	tx, err := guards.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	_, err = rankorder.LockPlacement(ctx, tx, placement)
	var contended *rankorder.ContendedError
	if !errors.As(err, &contended) || contended.Key != keys[0].Key {
		t.Fatalf("the move's try with %s's key %d held answered %v; want that key contended", keys[0].Project, keys[0].Key, err)
	}
	rows, err = guards.Pool.Query(ctx, `select (classid::bigint << 32) | objid::bigint from pg_locks
		where pid = $1 and database = (select oid from pg_database where datname = current_database())
			and locktype = 'advisory' and objsubid = 1`, tx.Conn().PgConn().PID())
	if err != nil {
		t.Fatal(err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys[1:] {
		if slices.Contains(locked, key.Key) {
			t.Errorf("the try refused %s's key %d and went on to lock %s's key %d above it (it locks %v)",
				keys[0].Project, keys[0].Key, key.Project, key.Key, locked)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

func testCrossRankHiddenRun(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	createTestProject(t, rig.handler, "VISIBLE")
	a := rig.issue(t, brokerTestProject, "Visible after", nil)
	b := rig.issue(t, "VISIBLE", "Visible before", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden run issue", nil)
	moved := rig.issue(t, brokerTestProject, "Move writer's issue", nil)
	rig.makePrivate(t)
	r := &crossRankRig{t: t, h: rig.handler, db: rig.database}
	for i, key := range []string{a, b, hidden} {
		seedExec(t, r.db, "visible and hidden equal run", `update issues set rank = 'M', created_at = $2 where key = $1`, key, time.Date(2026, 1, 1, 0, 0, i+1, 0, time.UTC))
	}
	seedExec(t, r.db, "move from outside the run", `update issues set rank = 'z' where key = $1`, moved)
	// Prove the same credential cannot write C, rather than inferring it from visibility.
	denied := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{"title": "Forbidden write"})
	if denied.Code != http.StatusForbidden {
		t.Fatalf("writer can write hidden C: %d %s", denied.Code, denied.Body)
	}
	for _, version := range []string{"v1", "v2"} {
		unseen := rig.send(t, scopedToken, http.MethodPatch, "/api/"+version+"/issues/"+moved, map[string]any{"rank": map[string]string{"after": hidden}})
		missing := rig.send(t, scopedToken, http.MethodPatch, "/api/"+version+"/issues/"+moved, map[string]any{"rank": map[string]string{"after": "NONE-999"}})
		unseenCode, unseenText := refusalOf(t, unseen)
		missingCode, missingText := refusalOf(t, missing)
		if unseen.Code != http.StatusBadRequest || unseen.Code != missing.Code || unseenCode != missingCode || unseenText != missingText {
			t.Fatalf("credential sees C: hidden %d %s; missing %d %s", unseen.Code, unseen.Body, missing.Code, missing.Body)
		}
	}
	before := r.snapshot()
	answer := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{"rank": map[string]string{"after": a, "before": b}})
	if answer.Code != http.StatusOK {
		t.Fatalf("move through hidden run: %d %s", answer.Code, answer.Body)
	}
	if strings.Contains(answer.Body.String(), privateTestProject+"-") {
		t.Fatalf("answer exposes hidden issue: %s", answer.Body)
	}
	r.between(moved, a, b, true)
	r.keepsOthers(before, moved)
	r.events(before, moved)
	read := decodeBody[model.Issue](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+hidden, nil, "alice"))
	if read.Rank == "M" {
		t.Fatal("authorized C reader sees the hidden issue left at the old rank")
	}
	rows, err := r.db.Pool.Query(t.Context(), `select issue_key, actor, payload from events where id > $1 and type = 'issue.updated'`, before.cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	sawHidden := false
	for rows.Next() {
		var key string
		var actor model.Actor
		var raw []byte
		if err := rows.Scan(&key, &actor, &raw); err != nil {
			t.Fatal(err)
		}
		if key == hidden {
			sawHidden = true
			var payload model.IssueEventPayload
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatal(err)
			}
			if actor.Kind != "session" || actor.ID != brokerTestSession || payload.Cause == nil || payload.Cause.Issue != moved {
				t.Fatalf("hidden event actor/cause = %+v %+v", actor, payload.Cause)
			}
		} else if strings.Contains(string(raw), privateTestProject+"-") {
			t.Fatalf("visible event %s exposes C: %s", key, raw)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !sawHidden {
		t.Fatal("hidden issue got no cause event")
	}
}

// An agent credential that lists no project sees no private project under the access rule, yet
// withinProjectScope lets it write every project. The owner's personal token still moves an issue
// next to a neighbour of its own private project, and is refused a self neighbour as before, while
// an issue of another private project it may not see answers as a key that does not exist.
func testCrossRankOwnPrivateProject(t *testing.T) {
	const sealed = "SEALED"
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	createTestProject(t, rig.handler, sealed)
	first := rig.issue(t, privateTestProject, "Own neighbour", nil)
	moved := rig.issue(t, privateTestProject, "Own move", nil)
	later := rig.issue(t, privateTestProject, "Own later issue", nil)
	public := rig.issue(t, brokerTestProject, "Public issue next to the neighbour", nil)
	hidden := rig.issue(t, sealed, "Another private project's issue", nil)
	rig.makePrivate(t)
	// The token's owner owns both private projects, so only the token's empty list hides them.
	seedExec(t, rig.database, "make another project private", `update projects set owner = $2, visibility = 'private' where key = $1`, sealed, brokerTestPerson)
	r := &crossRankRig{t: t, h: rig.handler, db: rig.database}
	for _, seed := range []struct{ key, rank string }{{first, "M"}, {public, "N"}, {later, "P"}, {hidden, "Q"}} {
		seedExec(t, r.db, "own-project board", `update issues set rank = $2 where key = $1`, seed.key, seed.rank)
	}
	token := personalTokenOwnedBy(t, rig.database, brokerTestPerson)
	// Resolve the writer as writeIssue does before its move, so no row below passes on a
	// credential that the access rule lets see the private project.
	resolving := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/v1/issues/"+moved, nil)
	resolving.Header.Set("Authorization", "Bearer "+token)
	writer, err := rig.served.requestWriter(resolving, &model.Actor{Kind: "session", ID: actingSession})
	if err != nil {
		t.Fatalf("resolve the owner's personal token: %v", err)
	}
	caller := writer.actor
	caller.Credential = writer.credential
	viewer, err := access.Resolve(t.Context(), rig.database.Pool, caller)
	if err != nil {
		t.Fatalf("resolve what the owner's personal token sees: %v", err)
	}
	if writer.credential == nil || len(writer.credential.Projects) != 0 || writer.callerProject != "" || viewer.Person != brokerTestPerson ||
		viewer.All || slices.Contains(viewer.Sees, privateTestProject) || slices.Contains(viewer.Sees, sealed) || !slices.Contains(viewer.Sees, brokerTestProject) {
		t.Fatalf("the owner's personal token resolves as credential %+v and viewer %+v; want a list of no project that sees %s and neither private project",
			writer.credential, viewer, brokerTestProject)
	}
	patch := func(version string, place map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		return agentRequest(t, rig.handler, http.MethodPatch, "/api/"+version+"/issues/"+moved, personalTokenActorBody(map[string]any{"rank": place}), token)
	}
	for _, version := range []string{"v1", "v2"} {
		seedExec(t, r.db, "move from the end of the board", `update issues set rank = 'y' where key = $1`, moved)
		before := r.snapshot()
		if keys := crossRankKeys(before.cards); slices.Index(keys, moved) == slices.Index(keys, first)+1 {
			t.Fatalf("%s: %s already stands right after %s: %v", version, moved, first, keys)
		}
		answer := patch(version, map[string]string{"after": first})
		if answer.Code != http.StatusOK {
			t.Fatalf("%s: the owner's token moves %s after %s of its own private project: %d %s, want 200", version, moved, first, answer.Code, answer.Body)
		}
		r.between(moved, first, "", true)
		r.keepsOthers(before, moved)
		r.events(before, moved)
		self := patch(version, map[string]string{"after": moved})
		if code, text := refusalOf(t, self); self.Code != http.StatusBadRequest || code != "RANK_INPUT" || text != "rank neighbor must name another issue" {
			t.Fatalf("%s: the owner's token names %s itself: %d %s, want 400 RANK_INPUT rank neighbor must name another issue", version, moved, self.Code, self.Body)
		}
		for _, side := range []string{"after", "before"} {
			unseen := patch(version, map[string]string{side: hidden})
			missing := patch(version, map[string]string{side: missingIssue})
			if code, text := refusalOf(t, missing); missing.Code != http.StatusBadRequest || code != "RANK_INPUT" || text != "rank neighbor does not exist" {
				t.Fatalf("%s %s: a key that does not exist: %d %s, want 400 RANK_INPUT rank neighbor does not exist", version, side, missing.Code, missing.Body)
			}
			if unseen.Code != missing.Code || unseen.Body.String() != missing.Body.String() {
				t.Fatalf("%s %s: another private project's issue answers %d %s, and a key that does not exist %d %s, want one answer",
					version, side, unseen.Code, unseen.Body, missing.Code, missing.Body)
			}
		}
	}
}

func (r *crossRankRig) written() string {
	r.t.Helper()
	var state string
	if err := r.db.Pool.QueryRow(r.t.Context(), `select jsonb_build_object(
		'issues', (select jsonb_agg(to_jsonb(i) order by key) from issues i),
		'events', (select jsonb_agg(to_jsonb(e) order by id) from events e),
		'projects', (select jsonb_agg(to_jsonb(p) order by key) from projects p),
		'nodes', (select count(*) from graph_nodes), 'tuples', (select count(*) from graph_tuples),
		'comments', (select count(*) from comments), 'asks', (select count(*) from asks),
		'versions', (select count(*) from artifact_versions))::text`).Scan(&state); err != nil {
		r.t.Fatal(err)
	}
	return state
}

func testCrossRankEarlierProcess(t *testing.T) {
	trace := &storetest.StatementTrace{}
	r := newCrossRankRig(t, trace)
	a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
	low, high, other := r.issue("TT", "A", 4), r.issue("TT", "G", 5), r.issue("QQ", "y", 6)
	seedExec(t, r.db, "current live build", `with registered as (
		insert into server_processes
			(instance, commit, dashboard_build, signing_keys, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'this-build', '', '{}', $1, now() + interval '1 hour')
		returning instance
	)
	insert into server_process_rank_lock_order (instance, rank_lock_order)
	select instance, $2::integer from registered`, store.OwnerLockProtocol, processes.RankLockOrder)
	var earlier string
	if err := r.db.Pool.QueryRow(t.Context(), `insert into server_processes
		(instance, commit, dashboard_build, signing_keys, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'earlier-build', '', '{}', $1, now() + interval '1 hour') returning instance::text`, store.OwnerLockProtocol).Scan(&earlier); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v1", "v2"} {
		before := r.written()
		request := newDispatchRequest(t, http.MethodPatch, "/api/"+version+"/issues/"+moved, map[string]any{"rank": map[string]string{"after": a, "before": b}}, "alice")
		name := "older " + version
		response := httptest.NewRecorder()
		r.h.ServeHTTP(response, request.WithContext(storetest.MarkStatements(t.Context(), name)))
		if code, _ := refusalOf(t, response); response.Code != http.StatusConflict || code != "RANK_CONTENDED" {
			t.Fatalf("live older build: %d %s", response.Code, response.Body)
		}
		if after := r.written(); after != before {
			t.Fatal("rank contention refusal changed a row or event")
		}
		// Authentication may record the signed-in person before BeginTx; the move's own
		// transaction must refuse before acquiring any lock or writing anything.
		for _, transaction := range trace.Transactions(name) {
			for _, statement := range transaction {
				class := storetest.ClassifyStatement(statement).Class
				if class != storetest.PlainRead && class != storetest.TransactionSQL {
					t.Fatalf("older-build refusal took a lock or wrote: %s", statement)
				}
			}
		}
	}
	r.move(other, low, high)
	seedExec(t, r.db, "earlier heartbeat lapses without a prune", `update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1`, earlier, (processes.LiveWindow + time.Second).Seconds())
	before := r.snapshot()
	r.move(moved, a, b)
	r.between(moved, a, b, true)
	r.keepsOthers(before, moved)
	r.events(before, moved)
}

// Each new attempt pauses at its early rollout probe so the test can install the next rank
// blocker without changing placement. No elapsed-time assumption schedules these collisions.
func testCrossRankContention(t *testing.T) {
	t.Run("four-collisions", func(t *testing.T) {
		const name = "four unchanged placements"
		trace := &storetest.StatementTrace{}
		pauses := make([]*storetest.StatementPause, 4)
		tracers := []pgx.QueryTracer{trace}
		for index := range pauses {
			reads := 0
			target := index + 2
			pauses[index] = storetest.NewStatementPause(func(s storetest.TracedStatement) bool {
				if s.Request != name || !strings.Contains(s.SQL, "from server_process_rank_lock_order") {
					return false
				}
				reads++
				return reads == target
			})
			defer pauses[index].Release()
			tracers = append(tracers, pauses[index])
		}
		r := newCrossRankRig(t, storetest.CombineTracers(tracers...))
		a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
		c, moved := r.issue("CC", "M", 3), r.issue("PP", "z", 4)
		r.issue("TAIL", "zz", 5)
		before, untouched := r.snapshot(), r.written()
		ctx, cancel := crossRankContext(t)
		defer cancel()
		guards := storetest.Reopened(t, r.db, func(config *pgxpool.Config) { config.ConnConfig.Tracer = nil })
		block := func() pgx.Tx {
			tx, err := guards.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			if _, err := rankorder.Lock(ctx, tx, rankorder.Board("BB")); err != nil {
				t.Fatal(err)
			}
			return tx
		}
		holder := block()
		var key int64
		if err := guards.Pool.QueryRow(ctx, `select hashtext('issue-rank:BB')::bigint`).Scan(&key); err != nil {
			t.Fatal(err)
		}
		call := crossRankCall(name, moved, a, b)
		// Exercise dependency-lock rollback and a queued field alongside the rank move.
		call.body["blocked_by"] = []string{}
		call.body["title"] = "Only the final attempt writes this title"
		answer := call.start(t, ctx, r.h)
		for collision := range 4 {
			pid := awaitCrossRankKey(t, ctx, r, trace, call, answer, key)
			requireCrossRankWaitAlone(t, ctx, r, pid)
			requireCrossRankOwnersFree(t, ctx, guards, moved, a, b, c)
			if got := r.written(); got != untouched {
				t.Fatalf("collision %d persisted a row or event", collision+1)
			}
			transactions := trace.Transactions(name)
			if len(transactions) != 2*(collision+1) {
				t.Fatalf("collision %d: %d transactions, want one write and wait per collision", collision+1, len(transactions))
			}
			for _, statement := range transactions[len(transactions)-2] {
				if storetest.ClassifyStatement(statement).Class == storetest.RowWrite {
					t.Fatalf("abandoned attempt sent a write: %s", statement)
				}
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			awaitRankRacePause(t, ctx, call, answer, pauses[collision].Arrived())
			if collision < 3 {
				holder = block()
			}
			pauses[collision].Release()
		}
		requireCrossRankAnswer(t, trace, call, answer)
		r.between(moved, a, b, true)
		r.keepsOthers(before, moved)
		r.events(before, moved)
		var events int
		if err := r.db.Pool.QueryRow(ctx, `select count(*) from events where id > $1`, before.cursor).Scan(&events); err != nil {
			t.Fatal(err)
		}
		if events != 3 {
			t.Fatalf("events = %d, want exactly the moved issue and two rewritten issues", events)
		}
	})
	t.Run("cancel-separate-wait", func(t *testing.T) {
		trace := &storetest.StatementTrace{}
		r := newCrossRankRig(t, trace)
		a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
		untouched := r.written()
		ctx, cancel := crossRankContext(t)
		defer cancel()
		guards := storetest.Reopened(t, r.db, func(config *pgxpool.Config) { config.ConnConfig.Tracer = nil })
		holder, err := guards.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		if _, err := rankorder.Lock(ctx, holder, rankorder.Board("BB")); err != nil {
			t.Fatal(err)
		}
		var key int64
		if err := guards.Pool.QueryRow(ctx, `select hashtext('issue-rank:BB')::bigint`).Scan(&key); err != nil {
			t.Fatal(err)
		}
		call := crossRankCall("cancel rank wait", moved, a, b)
		call.body["blocked_by"] = []string{}
		call.body["title"] = "Never written"
		handled := make(chan *httptest.ResponseRecorder, 1)
		httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			record := httptest.NewRecorder()
			r.h.ServeHTTP(record, request.WithContext(storetest.MarkStatements(request.Context(), call.name)))
			handled <- record
			w.WriteHeader(record.Code)
		}))
		defer httpServer.Close()
		request := newDispatchRequest(t, call.method, call.target, call.body, "alice").WithContext(ctx)
		target, err := url.Parse(httpServer.URL + call.target)
		if err != nil {
			t.Fatal(err)
		}
		request.URL, request.RequestURI = target, ""
		clientDone := make(chan error, 1)
		go func() {
			response, err := httpServer.Client().Do(request)
			if response != nil {
				_ = response.Body.Close()
			}
			clientDone <- err
		}()
		pid := awaitCrossRankKey(t, ctx, r, trace, call, handled, key)
		requireCrossRankWaitAlone(t, ctx, r, pid)
		requireCrossRankOwnersFree(t, ctx, guards, moved, a, b)
		cancel()
		if err := testwait.Receive(t, "cancelled client request", clientDone); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled request error = %v", err)
		}
		response := testwait.Receive(t, "handler to return while rank blocker stays held", handled)
		if response.Code == http.StatusOK {
			t.Fatalf("cancelled move succeeded: %s", response.Body)
		}
		// pgx can close a cancelled connection before PostgreSQL observes the disconnect.
		// Keep the blocker held while observing the backend's lock cleanup, as well as the
		// handler's return: neither a detached wait nor a surviving waiter can pass.
		testwait.Until(t, "cancelled backend to release every advisory lock and waiter", func() (int, bool) {
			var locks int
			if err := guards.Pool.QueryRow(t.Context(), `select count(*) from pg_locks
				where database = (select oid from pg_database where datname = current_database())
					and pid = $1 and locktype = 'advisory'`, pid).Scan(&locks); err != nil {
				t.Fatal(err)
			}
			return locks, locks == 0
		})
		if got := r.written(); got != untouched {
			t.Fatal("cancelled attempt persisted a row or event")
		}
		// holder is deliberately released only after both client and handler returned.
	})
	t.Run("older-row-during-wait", func(t *testing.T) {
		trace := &storetest.StatementTrace{}
		r := newCrossRankRig(t, trace)
		a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
		untouched := r.written()
		ctx, cancel := crossRankContext(t)
		defer cancel()
		holder, err := r.db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		if _, err := rankorder.Lock(ctx, holder, rankorder.Board("BB")); err != nil {
			t.Fatal(err)
		}
		var key int64
		if err := r.db.Pool.QueryRow(ctx, `select hashtext('issue-rank:BB')::bigint`).Scan(&key); err != nil {
			t.Fatal(err)
		}
		call := crossRankCall("older row arrives", moved, a, b)
		call.status = http.StatusConflict
		answer := call.start(t, ctx, r.h)
		pid := awaitCrossRankKey(t, ctx, r, trace, call, answer, key)
		requireCrossRankWaitAlone(t, ctx, r, pid)
		seedExec(t, r.db, "older build registers during wait", `insert into server_processes
			(instance, commit, dashboard_build, signing_keys, owner_lock_protocol, heartbeat_at)
			values (gen_random_uuid(), 'earlier-build', '', '{}', $1, now() + interval '1 hour')`, store.OwnerLockProtocol)
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		response := requireCrossRankAnswer(t, trace, call, answer)
		if code, _ := refusalOf(t, response); code != "RANK_CONTENDED" {
			t.Fatalf("older build retry: %s", response.Body)
		}
		if got := r.written(); got != untouched {
			t.Fatal("older-build retry refusal persisted a row or event")
		}
		transactions := trace.Transactions(call.name)
		if len(transactions) != 3 {
			t.Fatalf("transactions = %d, want abandoned attempt, wait and refused retry", len(transactions))
		}
		for _, statement := range transactions[2] {
			class := storetest.ClassifyStatement(statement).Class
			if class != storetest.PlainRead && class != storetest.TransactionSQL {
				t.Fatalf("retry acquired a lock or wrote before rollout refusal: %s", statement)
			}
		}
	})
}

func requireCrossRankWaitAlone(t *testing.T, ctx context.Context, r *crossRankRig, pid uint32) {
	t.Helper()
	var locks int
	if err := r.db.Pool.QueryRow(ctx, `select count(*) from pg_locks
		where database = (select oid from pg_database where datname = current_database())
			and pid = $1 and locktype = 'advisory' and (granted or objsubid <> 1)`, pid).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("separate waiting backend %d holds %d advisory locks or non-rank waiters", pid, locks)
	}
}

func requireCrossRankOwnersFree(t *testing.T, ctx context.Context, guards *store.Store, issues ...string) {
	t.Helper()
	tx, err := guards.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	owners := make([]store.Owner, len(issues))
	for index, issue := range issues {
		owners[index] = store.IssueOwner(issue)
	}
	// Actually acquire every owner without blocking. The rank blocker remains held.
	held, err := store.TryLockOwners(ctx, tx, owners...)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(held))
	for index, owner := range held {
		got[index] = owner.Key
	}
	slices.Sort(got)
	want := slices.Sorted(slices.Values(issues))
	if !slices.Equal(got, want) {
		t.Fatalf("competing owner writer acquired %v, want every abandoned owner %v", got, want)
	}
}
