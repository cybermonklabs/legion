package api

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestRankAcrossProjects(t *testing.T) {
	t.Parallel()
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
				if _, err := database.Pool.Exec(t.Context(), `update issues
					set rank = $2, created_at = $3, status = $4, updated_at = $5,
					    closed_at = $6, priority = $7, labels = $8, route = 'role:rank-list-worker'
					where key = $1`, key, fmt.Sprintf("U%03d", index), created, status, updated, closed, ownPriority, labels); err != nil {
					t.Fatalf("set list fixture %s: %v", key, err)
				}
			}
		}
		settle()
		// SQL sets ranks and dates that the API cannot set. Keep the state payloads the
		// as_of shadow reads consistent with that fixture before taking the cut.
		if _, err := database.Pool.Exec(t.Context(), `update events e set payload = e.payload ||
			jsonb_build_object('rank', i.rank, 'status', i.status, 'priority', i.priority,
			    'labels', i.labels, 'route', i.route, 'updated_at', i.updated_at, 'closed_at', i.closed_at)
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
		// This is the default at the base, not the route's current order expression.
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
		ownsAdvance := func(row model.IssueSummary) bool {
			return slices.ContainsFunc(row.Advances, func(advance model.IssueAdvance) bool { return !advance.Inherited })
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
					rows["updated_from"] = []rankListFilterRow{{query: url.Values{"updated_from": {stamp}}, keep: func(row model.IssueSummary) bool { return !row.UpdatedAt.Before(watermark) }}}
					rows["updated_to"] = []rankListFilterRow{{query: url.Values{"updated_to": {stamp}}, keep: func(row model.IssueSummary) bool { return row.UpdatedAt.Before(watermark) }}}
					rows["closed_from"] = []rankListFilterRow{{query: url.Values{"closed_from": {stamp}}, keep: func(row model.IssueSummary) bool { return row.ClosedAt != nil && !row.ClosedAt.Before(watermark) }}}
					rows["closed_to"] = []rankListFilterRow{{query: url.Values{"closed_to": {stamp}}, keep: func(row model.IssueSummary) bool { return row.ClosedAt != nil && row.ClosedAt.Before(watermark) }}}
					rows["ref"] = []rankListFilterRow{{query: url.Values{"ref": {first}}, keep: func(row model.IssueSummary) bool { return row.Key == first }}}
				}
				rows[orderKey] = []rankListFilterRow{{}}
				keys := rankListQueryKeys(shape)
				// The order is tested even at the base, where its declaration is absent.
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
		// This same-project move works at the base and changes the first page. The old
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

type rankListFilterRow struct {
	query url.Values
	keep  func(model.IssueSummary) bool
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
	// Decode the future v1 order field through HTTP, so the base compiles without it.
	var issues []model.IssueSummary
	var total, gotLimit, gotOffset int
	if version == "v1" {
		answer := decodeBody[struct {
			model.IssueSummaryPage
			Order string `json:"order"`
		}](t, response)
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
