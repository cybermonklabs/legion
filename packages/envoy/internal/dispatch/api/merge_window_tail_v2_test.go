package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// TestTheV2MergeWindowTailAnswersAsTheV1RouteAnswers: GET
// /api/v2/repositories/{owner}/{repo}/merge-window-tail answers what GET
// /api/v1/merge-window/repos/{owner}/{name}/tail answers, from the one core both call. The
// window's facts are seeded for two repositories it serves, each requiring merge-window and
// holding a complete read of the repository and its queue, one entry being built and two behind
// it, both read at the database's now, inside the window's bounds; the server's clock is held,
// so two reads of one plan name one made_at.
//
//   - A repository over its cap of 2 answers 200 on both versions with the same bytes, a plan that
//     removes the queue's tail; its owner and name in upper case answer those bytes too, since the
//     /api/v2 route reads {owner}/{repo} in lower case as the /api/v1 route reads {owner}/{name}.
//   - A repository with no cap answers 200 on both versions with refused set and [] for building
//     and remove.
//   - A repository the window does not serve answers 404 NOT_FOUND on both versions, the code the
//     /api/v2 route declares (mergeWindowRepositoryNotServedRefusal).
//   - as_of answers 400 AS_OF_NOT_SERVED on the /api/v1 route, which keeps no history, and 400
//     QUERY_KEY_UNKNOWN on the /api/v2 route, which decodes its query and declares no as_of, as
//     every /api/v2 route that answers the present only does (TestEveryRowThatDoesNotAnswerAsOfRefusesIt).
//   - The /api/v2 answer carries no ETag, since its made_at is the time of each read (NoETag), so a
//     second read naming any tag in If-None-Match answers 200, not 304.
//   - The /api/v1 route's Link header names the /api/v2 route.
func TestTheV2MergeWindowTailAnswersAsTheV1RouteAnswers(t *testing.T) {
	t.Parallel()
	const capped, uncapped = "acme/capped", "acme/uncapped"
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{
		mergeWindowRepos:     []string{capped, uncapped},
		mergeWindowQueueCaps: mergewindow.QueueCaps{capped: 2},
		clock:                clocktest.New(time.Now()),
	})
	for _, repo := range []string{capped, uncapped} {
		if _, err := database.Pool.Exec(t.Context(), `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', 'base', $2, now())`, repo, []string{mergewindow.CheckRunName}); err != nil {
			t.Fatalf("record the merge window's read of %s: %v", repo, err)
		}
		if _, err := database.Pool.Exec(t.Context(), `
			insert into merge_window_queues (repo, read_at, entries) values ($1, now(),
				'[{"number": 21, "head": "head-21", "group": "group-21", "position": 1, "state": "AWAITING_CHECKS"},
				  {"number": 22, "head": "head-22", "position": 2, "state": "QUEUED"},
				  {"number": 23, "head": "head-23", "position": 3, "state": "QUEUED"}]')`, repo); err != nil {
			t.Fatalf("record the merge window's read of the queue of %s: %v", repo, err)
		}
	}
	v1 := func(owner, name string) string { return "/api/v1/merge-window/repos/" + owner + "/" + name + "/tail" }
	v2 := func(owner, repo string) string {
		return "/api/v2/repositories/" + owner + "/" + repo + "/merge-window-tail"
	}
	read := func(t *testing.T, target string, want int) []byte {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != want {
			t.Fatalf("GET %s answered %d %s, want %d", target, response.Code, response.Body.String(), want)
		}
		return response.Body.Bytes()
	}

	t.Run("a repository over its cap", func(t *testing.T) {
		fromV1, fromV2 := read(t, v1("acme", "capped"), http.StatusOK), read(t, v2("acme", "capped"), http.StatusOK)
		if string(fromV2) != string(fromV1) {
			t.Fatalf("the /api/v2 route answered\n%s\nthe /api/v1 route\n%s\nwant the same bytes", fromV2, fromV1)
		}
		var tail delivery.WindowTail
		if err := json.Unmarshal(fromV2, &tail); err != nil {
			t.Fatalf("decode the plan: %v", err)
		}
		if tail.Repo != capped || tail.Refused != "" || len(tail.Remove) == 0 || tail.QueueCap != 2 {
			t.Fatalf("the plan is %+v, want one of %s at cap 2 that removes the queue's tail", tail, capped)
		}
		if upper := read(t, v2("ACME", "Capped"), http.StatusOK); string(upper) != string(fromV2) {
			t.Fatalf("ACME/Capped answered\n%s\nwant the bytes acme/capped answered\n%s", upper, fromV2)
		}
	})

	t.Run("a repository with no cap", func(t *testing.T) {
		for _, target := range []string{v1("acme", "uncapped"), v2("acme", "uncapped")} {
			var tail struct {
				Refused  string          `json:"refused"`
				Building json.RawMessage `json:"building"`
				Remove   json.RawMessage `json:"remove"`
			}
			if err := json.Unmarshal(read(t, target, http.StatusOK), &tail); err != nil {
				t.Fatalf("decode the plan of %s: %v", target, err)
			}
			if tail.Refused == "" || string(tail.Building) != "[]" || string(tail.Remove) != "[]" {
				t.Fatalf("%s answered refused %q, building %s, remove %s; want refused set and [] for both", target,
					tail.Refused, tail.Building, tail.Remove)
			}
		}
	})

	t.Run("a repository the window does not serve", func(t *testing.T) {
		for _, target := range []string{v1("acme", "not-served"), v2("acme", "not-served")} {
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if code, _ := refusalOf(t, response); response.Code != http.StatusNotFound || code != apicode.NotFound.Name() {
				t.Fatalf("GET %s answered %d %s, want 404 %s", target, response.Code, response.Body.String(), apicode.NotFound.Name())
			}
		}
	})

	t.Run("as_of", func(t *testing.T) {
		cut := url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
		for target, want := range map[string]apicode.Code{
			v1("acme", "capped") + "?as_of=" + cut: apicode.AsOfNotServed,
			v2("acme", "capped") + "?as_of=" + cut: apicode.QueryKeyUnknown,
		} {
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != want.Name() {
				t.Fatalf("GET %s answered %d %s, want 400 %s", target, response.Code, response.Body.String(), want.Name())
			}
		}
	})

	t.Run("no ETag", func(t *testing.T) {
		first := dispatchRequest(t, handler, http.MethodGet, v2("acme", "capped"), nil, "alice")
		if first.Code != http.StatusOK || first.Header().Get("ETag") != "" {
			t.Fatalf("the first read answered %d with ETag %q, want 200 and no ETag", first.Code, first.Header().Get("ETag"))
		}
		request := newDispatchRequest(t, http.MethodGet, v2("acme", "capped"), nil, "alice")
		request.Header.Set("If-None-Match", "*")
		second := httptest.NewRecorder()
		handler.ServeHTTP(second, request)
		if second.Code != http.StatusOK || second.Body.Len() == 0 {
			t.Fatalf("a second read naming If-None-Match * answered %d with %d bytes, want 200 with the plan", second.Code, second.Body.Len())
		}
	})

	t.Run("the /api/v1 route links its successor", func(t *testing.T) {
		response := dispatchRequest(t, handler, http.MethodGet, v1("acme", "capped"), nil, "alice")
		if got, want := response.Header().Get("Link"), successorLinkOf(v2("acme", "capped")); got != want {
			t.Fatalf("Link = %q, want %q", got, want)
		}
	})
}
