package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// TestAContinuedRouteStatusListAnswersAsThePlainOneWhileTheListenerJudgesNoRoute holds a first page
// with continuation=true and route_status to the same request without continuation=true, for each
// route status the listener has to judge, with the listener down and with it refilling. A list that
// holds no routed issue its reader may see is an empty page, so a ref= of a hidden issue, by its key
// or by a GitHub link, with key= beside it or without, answers what a ref= of nothing answers. A list that holds one is refused, and
// keeps no continuation.
func TestAContinuedRouteStatusListAnswersAsThePlainOneWhileTheListenerJudgesNoRoute(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	openIn := func(project string, count int) []string {
		t.Helper()
		var keys []string
		if err := database.Pool.QueryRow(ctx, `
			select array_agg(key order by number) from (
				select key, number from issues where project_key = $1 and closed_at is null order by number limit $2) i`,
			project, count).Scan(&keys); err != nil || len(keys) != count {
			t.Fatalf("read %d open issues of %s: %v (%d keys)", count, project, err, len(keys))
		}
		return keys
	}
	hidden, seen := openIn(corpus.PrivateProject, 2), openIn(corpus.PublicProject, 2)
	const hiddenLink, noLink = "example-org/roster#1", "example-org/roster#2"
	seedExec(t, database, "leave no issue routed", `update issues set route = null`)
	seedExec(t, database, "route one hidden issue", `update issues set route = 'role:sre' where key = $1`, hidden[0])
	seedExec(t, database, "link a hidden issue", `
		insert into issue_external_links (issue_key, url, kind) values ($1, 'https://github.com/example-org/roster/issues/1', 'github_issue')`, hidden[0])

	roster := &fakeRoster{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, identity: headerIdentity(database), envoyURL: newFakeListenerServer(t, roster), clock: clocktest.Held(),
	})
	served.rosters.ttl, served.rosters.silenceTTL = 0, 0

	answer := func(t *testing.T, target string) (string, *httptest.ResponseRecorder) {
		t.Helper()
		resp := dispatchRequest(t, handler, http.MethodGet, target, nil, corpus.Outsider)
		return fmt.Sprintf("%d Link=%q Retry-After=%q %s", resp.Code, resp.Header().Values("Link"), resp.Header().Get("Retry-After"), resp.Body), resp
	}
	kept := func(t *testing.T) (rows int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select count(*) from issue_continuations`).Scan(&rows); err != nil {
			t.Fatalf("count the continuations: %v", err)
		}
		return rows
	}
	states := []struct {
		name string
		set  func(on bool)
		code string
	}{
		{"down", roster.down.Store, "ENVOY_UNAVAILABLE"},
		{"refilling", roster.refilling.Store, "ENVOY_REFILLING"},
	}
	project := "/api/v2/projects/" + corpus.PublicProject + "/issues?"
	missing := corpus.PrivateProject + "-999999"
	named := []string{
		"ref=" + hidden[0], "ref=" + hidden[1], "ref=" + url.QueryEscape(hiddenLink), "key=" + hidden[0] + "&ref=" + hidden[0],
		"ref=" + missing, "ref=" + url.QueryEscape(noLink), "key=" + missing + "&ref=" + missing, "ref=" + seen[1],
	}
	lists := []string{
		"/api/v2/issues?", project, "/api/v2/issues?key=" + seen[0] + "&key=" + seen[1] + "&", project + "ancestor=" + corpus.Root + "&",
		"/api/v2/issues?parent=" + corpus.Root + "&", "/api/v2/issues?sort=rank&",
	}
	for _, state := range states {
		for _, status := range []string{"live", "no_holder", "holder_unresponsive"} {
			t.Run(state.name+" "+status, func(t *testing.T) {
				state.set(true)
				defer state.set(false)
				routeStatus := "limit=1&route_status=" + status
				for _, issue := range named {
					target := "/api/v2/issues?" + routeStatus + "&" + issue
					plain, resp := answer(t, target)
					continued, _ := answer(t, target+"&continuation=true")
					if resp.Code != http.StatusOK || continued != plain {
						t.Errorf("%s answers\n%s\nwith continuation=true, want an empty page, as without it:\n%s", issue, continued, plain)
					}
				}
				for _, list := range lists {
					plain, resp := answer(t, list+routeStatus)
					continued, _ := answer(t, list+routeStatus+"&continuation=true")
					if resp.Code != http.StatusOK || continued != plain {
						t.Errorf("%s, which holds no routed issue, answers\n%s\nwith continuation=true, want an empty page, as without it:\n%s", list, continued, plain)
					}
				}
				if rows := kept(t); rows != 0 {
					t.Errorf("%d continuations are kept for empty pages, want none", rows)
				}
			})
		}
	}

	seedExec(t, database, "route the readable issues", `update issues set route = 'role:sre' where key = any($1::text[])`, seen)
	for _, state := range states {
		t.Run(state.name+" with a routed issue", func(t *testing.T) {
			state.set(true)
			defer state.set(false)
			for _, list := range append([]string{"/api/v2/issues?ref=" + seen[0] + "&"}, lists...) {
				target := list + "limit=1&route_status=live"
				plain, _ := answer(t, target)
				continued, resp := answer(t, target+"&continuation=true")
				if code, _ := refusalOf(t, resp); resp.Code != http.StatusServiceUnavailable || code != state.code || continued != plain {
					t.Errorf("%s answers\n%s\nwith continuation=true, want 503 %s, as without it:\n%s", list, continued, state.code, plain)
				}
			}
			if rows := kept(t); rows != 0 {
				t.Errorf("%d continuations are kept for refused lists, want none", rows)
			}
		})
	}
}
