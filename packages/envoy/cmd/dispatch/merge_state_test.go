package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/mergestate"
)

type mergeQueryRequest struct {
	authorization string
	query         string
	variables     map[string]any
}

// One query reads only canonical positive GraphQL Int numbers of one repository, as that
// repository's installation, and an answer that is not 200 settles no pull request.
func TestMergeStateQueryReadsValidatedNumbersOfOneRepository(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	requests := 0
	graphQLStatus := http.StatusOK
	var queries []mergeQueryRequest
	base := githubtest.Server(t, githubtest.Spec{
		Record: func(*http.Request) {
			mu.Lock()
			requests++
			mu.Unlock()
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /repos/acme/site.io/installation":
				fmt.Fprint(w, `{"id":7,"permissions":{"metadata":"read","pull_requests":"read"}}`)
			case "POST /app/installations/7/access_tokens":
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":"ghs_merge_state","expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			case "POST /graphql":
				var body struct {
					Query     string         `json:"query"`
					Variables map[string]any `json:"variables"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode the GraphQL request: %v", err)
				}
				mu.Lock()
				queries = append(queries, mergeQueryRequest{authorization: r.Header.Get("Authorization"), query: body.Query, variables: body.Variables})
				status := graphQLStatus
				mu.Unlock()
				w.WriteHeader(status)
				fmt.Fprint(w, `{"data":{"repository":{"p1":{"number":1,"state":"OPEN","headRefOid":"h1","baseRefName":"main","mergeable":"CONFLICTING"},"p2147483647":null}}}`)
			default:
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	_, pem := githubapptest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	github := appMergeStates{client}

	answers, err := github.MergeStates(t.Context(), "acme", "site.io", []string{"1", "2147483647"})
	if err != nil {
		t.Fatalf("read two valid pull requests: %v", err)
	}
	got, ok := answers["1"]
	if len(answers) != 1 || !ok || got.Owner != "acme" || got.Repo != "site.io" || got.Number != "1" ||
		got.State != "OPEN" || got.Head != "h1" || got.Base != "main" || got.Mergeable != "CONFLICTING" {
		t.Fatalf("answers = %+v, want only #1 of acme/site.io at h1 on main, CONFLICTING; the null alias reads nothing", answers)
	}
	mu.Lock()
	sent := slices.Clone(queries)
	mu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("GraphQL queries = %d, want one for both pull requests", len(sent))
	}
	query := sent[0]
	if query.authorization != "Bearer ghs_merge_state" || query.variables["owner"] != "acme" || query.variables["name"] != "site.io" ||
		!strings.Contains(query.query, "p1: pullRequest(number: 1)") || !strings.Contains(query.query, "p2147483647: pullRequest(number: 2147483647)") {
		t.Fatalf("query = %+v, want both numbers of acme/site.io under the installation's token", query)
	}

	mu.Lock()
	before := requests
	mu.Unlock()
	for _, numbers := range [][]string{nil, {"0"}, {"01"}, {"2147483648"}, {"1 }"}, {"1", "2", "3", "4", "5", "6"}} {
		if answers, err := github.MergeStates(t.Context(), "acme", "site.io", numbers); err == nil {
			t.Errorf("numbers %q were read (%+v), want a refusal before any query", numbers, answers)
		}
	}
	mu.Lock()
	after := requests
	graphQLStatus = http.StatusBadGateway
	mu.Unlock()
	if after != before {
		t.Fatalf("invalid numbers sent %d requests to GitHub, want none", after-before)
	}

	answers, err = github.MergeStates(t.Context(), "acme", "site.io", []string{"1"})
	if err == nil || answers != nil || !strings.Contains(err.Error(), "status 502") {
		t.Fatalf("a 502 answered %+v, %v; want an error naming status 502 and no answer", answers, err)
	}
}

// The resolver's catalog reads the App's installations and their repositories fresh: a list the
// client cached before an installation was added or a repository was installed does not answer
// it, and its reads leave those cached lists as the client's other callers read them.
func TestMergeStateCatalogReadsTheAppFreshAndKeepsItsCache(t *testing.T) {
	t.Parallel()
	const installation = `{"id":%d,"account":{"login":%q},"permissions":{"metadata":"read","pull_requests":"read"}}`
	var mu sync.Mutex
	installed := []string{fmt.Sprintf(installation, 7, "acme")}
	repositories := []string{"acme/site_io"}
	reads := 0
	base := githubtest.Server(t, githubtest.Spec{
		Handle: func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /app/installations":
				if r.URL.Query().Get("page") != "1" {
					fmt.Fprint(w, `[]`)
					return
				}
				mu.Lock()
				fmt.Fprint(w, "["+strings.Join(installed, ",")+"]")
				mu.Unlock()
			case "POST /app/installations/7/access_tokens":
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":"ghs_catalog","expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			case "GET /installation/repositories":
				mu.Lock()
				reads++
				names := slices.Clone(repositories)
				mu.Unlock()
				rows := make([]map[string]string, len(names))
				for i, name := range names {
					rows[i] = map[string]string{"full_name": name}
				}
				if err := json.NewEncoder(w).Encode(map[string]any{"repositories": rows}); err != nil {
					t.Error(err)
				}
			default:
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	_, pem := githubapptest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	catalog := appRepositoryCatalog{client}
	ctx := t.Context()
	ids := func(list []githubapp.Installation) []int64 {
		out := make([]int64, len(list))
		for i, entry := range list {
			out[i] = entry.ID
		}
		return out
	}

	listed, err := client.ListInstallations(ctx)
	if err != nil || !slices.Equal(ids(listed), []int64{7}) {
		t.Fatalf("warm the client's installation cache: %+v, %v", listed, err)
	}
	mu.Lock()
	installed = append(installed, fmt.Sprintf(installation, 9, "acme-two"))
	mu.Unlock()
	installations, err := catalog.ReadInstallations(ctx)
	want := []mergestate.Installation{{ID: 7, AccountLogin: "acme"}, {ID: 9, AccountLogin: "acme-two"}}
	if err != nil || !slices.Equal(installations, want) {
		t.Fatalf("the catalog answered installations %+v, %v; want %+v read fresh, not the cached list", installations, err, want)
	}
	if listed, err = client.ListInstallations(ctx); err != nil || !slices.Equal(ids(listed), []int64{7}) {
		t.Fatalf("after the catalog's read the client's installation cache holds %+v (%v); want the cached list kept", listed, err)
	}
	cached, err := client.ListInstallationRepositoriesByID(ctx, 7)
	if err != nil || !slices.Equal(cached, []string{"acme/site_io"}) {
		t.Fatalf("warm the client's repository cache: %v, %v", cached, err)
	}
	mu.Lock()
	repositories = []string{"acme/site_io", "acme/site.io"}
	mu.Unlock()
	fresh, err := catalog.ReadInstallationRepositoriesByID(ctx, 7)
	if err != nil || !slices.Equal(fresh, []string{"acme/site_io", "acme/site.io"}) {
		t.Fatalf("the catalog answered %v, %v; want the installation's repositories read fresh, not the cached subset", fresh, err)
	}
	cached, err = client.ListInstallationRepositoriesByID(ctx, 7)
	mu.Lock()
	defer mu.Unlock()
	if err != nil || !slices.Equal(cached, []string{"acme/site_io"}) || reads != 2 {
		t.Fatalf("after the catalog's read the client's cache holds %v (%v) after %d reads of GitHub; want the cached subset kept and 2 reads", cached, err, reads)
	}
}
