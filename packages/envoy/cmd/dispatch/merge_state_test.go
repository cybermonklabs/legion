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
