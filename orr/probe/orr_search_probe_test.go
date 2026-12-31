//go:build testhooks

package search_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var orrOutsiders = []string{"bob", "bob-agent", "agent", "token"}

// A search with no project, by a word, a plain number and an issue key, at a time while VAULT was public and at a time
// while it was private, once it is private.
func TestOrrProbeNoProjectAtATimeBeforeAndAfterThePrivateTurn(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	after := f.Cut
	testserver.SetVaultVisibility(t, f, model.ProjectPublic)
	testserver.AwaitBackgroundWrites(t, f.Served)
	testserver.SafeHorizon(t, f.Served)
	before := apitest.DatabaseCut(t, f.Database)
	apitest.FillTextVersionsPast(t, f.Database, before)
	testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
	for _, query := range []struct {
		q      string
		public bool
	}{{url.QueryEscape(apitest.ProjectAccessWord), true}, {url.QueryEscape(apitest.ProjectAccessWord) + "&keywords_only=true", true}, {"1", true}, {"1&number_project=VAULT", false}, {"VAULT-1", false}} {
		for _, route := range []string{"/api/v1/search", "/api/v1/search/results"} {
			for _, at := range []struct {
				name, target string
			}{{"before", testserver.WithAsOf(t, route+"?q="+query.q, before)}, {"after", testserver.WithAsOf(t, route+"?q="+query.q, after)}} {
				for _, reader := range orrOutsiders {
					got := f.Search(t, at.target, reader)
					if slices.ContainsFunc(got.Hits, func(hit string) bool { return slices.Contains(f.Items["VAULT"], hit) }) || namesVault(got.Named) || namesVault(got.Placed) {
						t.Errorf("LEAK at the cut %s, %s reads VAULT at %s: %v %v", at.name, reader, at.target, got.Hits, got.Named)
					}
					if query.public && !slices.ContainsFunc(got.Named, func(name string) bool { return strings.HasPrefix(name, "OPEN") }) {
						t.Errorf("at the cut %s, %s reads no hit of OPEN at %s: %v", at.name, reader, at.target, got.Hits)
					}
					if strings.Contains(query.q, "VAULT") {
						never := f.Search(t, strings.ReplaceAll(at.target, "VAULT", "NOSUCH"), reader)
						if !slices.Equal(got.Hits, never.Hits) || got.Total != never.Total || got.Reachable != never.Reachable || got.Degraded != never.Degraded {
							t.Errorf("LEAK at the cut %s, %s reads %v, total %d at %s, and for a project nobody holds %v, total %d", at.name, reader, got.Hits, got.Total, at.target, never.Hits, never.Total)
						}
					}
					t.Logf("at the cut %s, %s, q=%s %s: %d hits, total %d, reachable %d", at.name, reader, query.q, route, len(got.Hits), got.Total, got.Reachable)
				}
				for _, member := range []string{"alice", "agent-wide"} {
					if got := f.Search(t, at.target, member); !slices.Contains(got.Hits, "issue VAULT-1") {
						t.Errorf("at the cut %s, %s lacks VAULT-1 at %s: %v", at.name, member, at.target, got.Hits)
					}
				}
			}
		}
	}
}

// The list of search records as the readers that #18310 does not ask. narrowed is a second token of the very session that
// agent-wide searches with, which lists OPEN alone; agent has a session of its own.
func TestOrrProbeTheListOfSearchRecordsAsAgents(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	word := url.QueryEscape(apitest.ProjectAccessWord)
	send := func(target, login string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		f.Handler.ServeHTTP(response, f.Request(t, http.MethodGet, target, login, nil))
		return response
	}
	readers := []string{"bob", "bob-agent", "agent", "token", "narrowed"}
	for _, login := range []string{"alice", "agent-wide"} {
		for _, query := range []string{word, "VAULT-1", "1", word + "&project=VAULT", "1&number_project=VAULT"} {
			for _, route := range []string{"/api/v1/search", "/api/v2/search-results"} {
				if answer := send(route+"?q="+query, login); answer.Code != http.StatusOK {
					t.Fatalf("%s searches %s: %d %s", login, query, answer.Code, answer.Body)
				}
			}
		}
	}
	for _, login := range append(slices.Clone(readers), "alice") {
		if answer := send("/api/v1/search?q="+word+"&project=OPEN", login); answer.Code != http.StatusOK {
			t.Fatalf("%s searches OPEN: %d %s", login, answer.Code, answer.Body)
		}
	}
	api.ServerDetachedForTest(f.Served).Wait()
	now := time.Now().UTC()
	window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}, "limit": {"200"}}.Encode()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, login := range append(slices.Clone(readers), "alice", "agent-wide") {
			answer := send(version+"/search-records?"+window, login)
			var page struct {
				Items []map[string]json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(answer.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			leaks, public := 0, strings.Contains(answer.Body.String(), "OPEN-1")
			for _, record := range page.Items {
				t.Logf("KINDS %s/search-records as %s lists words %s of %s %s, filters %s, total %s", version, login, record["words"], record["caller_kind"], record["caller_id"], record["filters"], record["total"])
				for field, value := range record {
					held := strings.Contains(string(value), "VAULT")
					for _, item := range f.Items["VAULT"] {
						held = held || strings.Contains(string(value), item[strings.Index(item, " ")+1:])
					}
					if held {
						leaks++
						if login != "alice" && login != "agent-wide" {
							t.Logf("LEAK %s/search-records as %s: %s of the record of the words %s: %.300s", version, login, field, record["words"], value)
						}
					}
				}
			}
			t.Logf("KINDS %s/search-records as %s: %d, %d records, %d fields name VAULT, names OPEN-1 %t", version, login, answer.Code, len(page.Items), leaks, public)
			if member := login == "alice" || login == "agent-wide"; member != (leaks > 0) {
				t.Errorf("%s/search-records as %s: %d fields name VAULT, want some: %t", version, login, leaks, member)
			}
			if answer.Code != http.StatusOK || !public {
				t.Errorf("%s/search-records as %s: %d, want 200 with a hit of OPEN", version, login, answer.Code)
			}
		}
	}
}
