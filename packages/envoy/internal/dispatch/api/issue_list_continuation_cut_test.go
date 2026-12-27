package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAContinuedListBesideAPinOrARouteReadsTheStoredMembershipByItsReadersCut holds the stored key
// statement of a continued first page with pinned=true and with route_status, which a list without
// continuation=true reads by walking the parent chains, to that list and to the Go oracle, over
// cutChains and for its two restricted readers. In each list the test first requires what tells the
// two readings apart: for advances=, an issue the reader may read that the reader who sees every
// project reads otherwise, and for priority=, an issue whose priority comes from an issue above it
// that the reader may not read. The pins and the routes each leave out issues that the filter keeps,
// so a statement that drops the pinned join or the routes answers too many.
func TestAContinuedListBesideAPinOrARouteReadsTheStoredMembershipByItsReadersCut(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	writeCutChains(t, database)
	seedExec(t, database, "pin all but every fifth issue for each reader", `
		insert into user_issue_state (login, issue_key, pinned)
		select r.login, i.key, true from issues i cross join unnest($1::text[]) r (login) where i.number % 5 <> 0`,
		[]string{cutChainWholeReader, cutChainSeenReader, cutChainHiddenReader})
	seedExec(t, database, "route all but every fourth issue to a live role", `update issues set route = 'role:' || $1::text where number % 4 <> 0`, continuationLiveRole)
	recordV2ChainFills(t, database, true)

	roster := &fakeRoster{}
	roster.set("ses_continuation_live", continuationLiveRole)
	trace := &speedTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, tracer: trace, identity: headerIdentity(database), envoyURL: newFakeListenerServer(t, roster), clock: clocktest.Held(),
	})
	names := v2TextNames()
	issues := loadStoredIssues(t, database)
	pinned := map[string]bool{}
	rows, err := database.Pool.Query(ctx, `select distinct issue_key from user_issue_state where pinned`)
	if err != nil {
		t.Fatalf("read the pins: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the pins: %v", err)
	}
	for _, key := range keys {
		pinned[key] = true
	}
	stated := loadIssueAdvances(t, database)
	everything := func(storedIssueMeta) bool { return true }

	readers := []struct {
		login string
		sees  func(storedIssueMeta) bool
	}{
		{cutChainSeenReader, func(m storedIssueMeta) bool { return m.Project == "SEEN" || m.Project == "SIDE" }},
		{cutChainHiddenReader, func(m storedIssueMeta) bool { return m.Project != "HIDE" }},
	}
	lists := []struct {
		query          string
		pinned, routes bool
		keep           func(storedIssueMeta) bool
	}{
		{"pinned=true", true, false, func(m storedIssueMeta) bool { return pinned[m.Key] }},
		{"route_status=live", false, true, func(m storedIssueMeta) bool { return m.Route != nil }},
	}
	reads := []cutChainRead{
		{query: "priority=1", levels: []int16{1}},
		{query: "priority=none", none: true},
		{query: "advances=" + cutChainA, advances: cutChainA},
		{query: "advances=" + cutChainA + "&own=true", advances: cutChainA, own: true},
		{query: "advances=" + cutChainB, advances: cutChainB},
		{query: "advances=" + cutChainB + "&own=true", advances: cutChainB, own: true},
	}
	sorts := []struct {
		order   v2Order
		sort    string
		compare func(a, b storedIssueMeta) int
	}{
		{v2OrderStatus, "status", oracleCompareIssues},
		{v2OrderStatusReversed, "-status", func(a, b storedIssueMeta) int { return oracleCompareIssues(b, a) }},
		{v2OrderRank, "rank", oracleCompareRank},
		{v2OrderRankReversed, "-rank", func(a, b storedIssueMeta) int { return oracleCompareRank(b, a) }},
	}
	routes := []struct{ path, project, prefix string }{
		{"/api/v2/issues", "", "plain"}, {"/api/v2/projects/SEEN/issues", "SEEN", "plain_project"},
	}

	decided := map[string]bool{}
	for _, reader := range readers {
		send := func(target string) *httptest.ResponseRecorder {
			request := newDispatchRequest(t, http.MethodGet, target, nil, reader.login)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), countedRead{}, true)))
			return response
		}
		for _, list := range lists {
			for _, route := range routes {
				for _, read := range reads {
					query := list.query + "&" + read.query
					var want []storedIssueMeta
					for _, key := range slices.Sorted(maps.Keys(issues)) {
						m := issues[key]
						if !reader.sees(m) || !list.keep(m) || route.project != "" && m.Project != route.project {
							continue
						}
						kept := read.keeps(issues, stated, key, reader.sees)
						if kept {
							want = append(want, m)
						}
						if read.advances != "" && kept != read.keeps(issues, stated, key, everything) {
							decided[reader.login+" "+query] = true
						}
						if _, from := oracleReadablePriority(issues, key, reader.sees); read.advances == "" && !read.none && kept && m.Priority == nil && from == nil {
							decided[reader.login+" "+query] = true
						}
					}
					sides := []prioritySide{prioritySideOfStatistics}
					if read.advances == "" {
						sides = []prioritySide{prioritySideKeep, prioritySideDrop}
					}
					for _, sort := range sorts {
						slices.SortStableFunc(want, sort.compare)
						wantKeys := make([]string, len(want))
						for index, m := range want {
							wantKeys[index] = m.Key
						}
						for _, side := range sides {
							served.prioritySide = side
							target := route.path + "?sort=" + sort.sort + "&" + query
							plain, _ := fetchAllV2IssuePages(t, send, target, 250)
							trace.take()
							continued, total := readContinuedList(t, database, send, target+"&continuation=true&limit=1")
							sent, _ := trace.take()
							if got := v2ItemKeys(plain); !slices.Equal(got, wantKeys) {
								t.Errorf("GET %s as %s answers %v, want the oracle's %v", target, reader.login, got, wantKeys)
							}
							if got := v2ItemKeys(continued); !slices.Equal(got, wantKeys) || total != len(wantKeys) {
								t.Errorf("GET %s with continuation=true as %s (side %d) keeps %v of total %d, want the same list without it, %v", target, reader.login, side, got, total, wantKeys)
							}
							name := storedKeyStatementName(route.prefix, list.pinned, side == prioritySideDrop, list.routes) + sort.order.name()
							if !slices.ContainsFunc(sent, func(s speedStatement) bool { return names[s.sql] == name }) {
								t.Errorf("GET %s with continuation=true as %s sent no %s, so it does not read the stored membership", target, reader.login, name)
							}
						}
						served.prioritySide = prioritySideOfStatistics
					}
				}
			}
		}
	}
	for _, reader := range readers {
		for _, list := range lists {
			for _, read := range reads {
				if query := list.query + "&" + read.query; !read.none && !decided[reader.login+" "+query] {
					t.Errorf("no issue of %s as %s has a value that comes through an issue the reader may not read, so the list decides nothing", query, reader.login)
				}
			}
		}
	}
}
