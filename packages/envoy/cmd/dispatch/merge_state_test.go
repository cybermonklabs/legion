package main

import (
	"context"
	"encoding/json"
	"errors"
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

type mergeCatalog struct {
	repositories       []string
	cachedRepositories []string
	err                error
	installationsRead  []int64
	installationLists  int
}

func (c *mergeCatalog) ListInstallations(context.Context) ([]githubapp.Installation, error) {
	return []githubapp.Installation{{ID: 7, AccountLogin: "acme"}, {ID: 8, AccountLogin: "not-acme"}}, c.err
}
func (c *mergeCatalog) ListInstallationRepositoriesByID(_ context.Context, id int64) ([]string, error) {
	c.installationsRead = append(c.installationsRead, id)
	if c.cachedRepositories != nil {
		return c.cachedRepositories, c.err
	}
	return c.repositories, c.err
}

func (c *mergeCatalog) ReadInstallations(ctx context.Context) ([]githubapp.Installation, error) {
	c.installationLists++
	return c.ListInstallations(ctx)
}

func (c *mergeCatalog) ReadInstallationRepositoriesByID(_ context.Context, id int64) ([]string, error) {
	c.installationsRead = append(c.installationsRead, id)
	return c.repositories, c.err
}

func TestMergeStateResolvesSanitizedTopicFromCanonicalCatalog(t *testing.T) {
	for _, test := range []struct {
		name         string
		repositories []string
		want         []string
		wantError    bool
	}{
		{"dot", []string{"acme/site.io"}, []string{"site.io"}, false},
		{"underscore", []string{"acme/site_io"}, []string{"site_io"}, false},
		{"collision", []string{"acme/site.io", "acme/site_io", "acme/site.io"}, []string{"site.io", "site_io"}, false},
		{"absent", []string{"acme/other"}, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			catalog := &mergeCatalog{repositories: test.repositories}
			matches, err := resolveMergeRepository(context.Background(), catalog, mergestate.PullRequest{Owner: "acme", Repo: "site_io", Number: "1"})
			if (err != nil) != test.wantError {
				t.Fatalf("resolve: %v, want error %t", err, test.wantError)
			}
			var got []string
			for _, p := range matches {
				if p.Owner != "acme" || p.Number != "1" || p.TopicOnly {
					t.Fatalf("invalid canonical target: %+v", p)
				}
				got = append(got, p.Repo)
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("lookup repositories %v, want every canonical match %v", got, test.want)
			}
			if !slices.Equal(catalog.installationsRead, []int64{7}) {
				t.Fatalf("read unrelated installations: %v", catalog.installationsRead)
			}
		})
	}
	catalog := &mergeCatalog{err: errors.New("catalog unavailable")}
	if _, err := resolveMergeRepository(context.Background(), catalog, mergestate.PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}); err == nil {
		t.Fatal("catalog failure guessed a repository")
	}
}

func TestMergeStateConfiguredCurrentCaseRetainsCatalogSpelling(t *testing.T) {
	catalog := &mergeCatalog{repositories: []string{"acme/Site.IO"}}
	got, err := resolveMergeRepository(t.Context(), catalog, mergestate.PullRequest{Owner: "AcMe", Repo: "SiTe_iO", Number: "1"})
	want := []mergestate.PullRequest{{Owner: "acme", Repo: "Site.IO", Number: "1"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("configured current name did not retain the authoritative spelling: got=%+v err=%v want=%+v", got, err, want)
	}
}

func TestMergeStateDiscoveryDoesNotSettleFromACachedSubset(t *testing.T) {
	catalog := &mergeCatalog{
		cachedRepositories: []string{"acme/site_io"},
		repositories:       []string{"acme/site_io", "acme/site.io"},
	}
	matches, err := resolveMergeRepository(context.Background(), catalog, mergestate.PullRequest{Owner: "acme", Repo: "site_io", Number: "1"})
	if err != nil || len(matches) != 2 {
		t.Fatalf("one-shot discovery settled from a cached subset: targets=%v error=%v", matches, err)
	}
}

func TestMergeStateDiscoverySharesOneFreshCatalogWithinEachPass(t *testing.T) {
	catalog := &mergeCatalog{cachedRepositories: []string{"acme/site_io"}, repositories: []string{"acme/site_io", "acme/site.io"}}
	resolve := newMergeRepositoryResolver(catalog)
	for _, number := range []string{"1", "2"} {
		matches, err := resolve(context.Background(), mergestate.PullRequest{Owner: "acme", Repo: "site_io", Number: number})
		if err != nil || len(matches) != 2 {
			t.Fatalf("fresh discovery targets=%v error=%v", matches, err)
		}
	}
	if catalog.installationLists != 1 || !slices.Equal(catalog.installationsRead, []int64{7}) {
		t.Fatalf("one pass repeated its fresh catalog: installation lists=%d repository lists=%v", catalog.installationLists, catalog.installationsRead)
	}
	catalog.repositories = []string{"acme/site_io"}
	withinPass, err := resolve(context.Background(), mergestate.PullRequest{Owner: "acme", Repo: "site_io", Number: "3"})
	if err != nil || len(withinPass) != 2 {
		t.Fatalf("catalog changed within a pass: targets=%v error=%v", withinPass, err)
	}
	nextPass, err := newMergeRepositoryResolver(catalog)(context.Background(), mergestate.PullRequest{Owner: "acme", Repo: "site_io", Number: "4"})
	if err != nil || len(nextPass) != 1 || catalog.installationLists != 2 || !slices.Equal(catalog.installationsRead, []int64{7, 7}) {
		t.Fatalf("new pass reused the old snapshot: targets=%v error=%v installation lists=%d repository lists=%v", nextPass, err, catalog.installationLists, catalog.installationsRead)
	}
}
