package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/mergestate"
)

type mergeQueryRequest struct {
	authorization string
	query         string
	variables     map[string]any
}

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
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	github := newAppMergeStates(client)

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
	_, pem := githubtest.Key(t)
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

func TestMergeStateAppAnswersLastingAuthorityErrorsAsNoInstalledRepository(t *testing.T) {
	t.Parallel()
	suspendedAt := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	installation := fmt.Sprintf(`{"id":7,"account":{"login":"acme"},"suspended_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, suspendedAt)
	var mu sync.Mutex
	mints := 0
	base := githubtest.Server(t, githubtest.Spec{
		Handle: func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /app/installations":
				if r.URL.Query().Get("page") != "1" {
					fmt.Fprint(w, `[]`)
					return
				}
				fmt.Fprint(w, "["+installation+"]")
			case "GET /repos/acme/paused/installation":
				fmt.Fprint(w, installation)
			case "GET /repos/acme/gone/installation":
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
			case "GET /repos/acme/flaky/installation":
				w.WriteHeader(http.StatusBadGateway)
				fmt.Fprint(w, `{"message":"Server Error"}`)
			case "GET /app/installations/7":
				fmt.Fprint(w, installation)
			case "POST /app/installations/7/access_tokens":
				mu.Lock()
				mints++
				mu.Unlock()
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"message":"This installation has been suspended"}`)
			default:
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	catalog := appRepositoryCatalog{client}
	installations, err := catalog.ReadInstallations(ctx)
	if err != nil || !slices.Equal(installations, []mergestate.Installation{{ID: 7, AccountLogin: "acme", Suspended: true}}) {
		t.Fatalf("the catalog answered installations %+v, %v; want acme's installation, suspended", installations, err)
	}
	if names, err := mergestate.NewRepositoryResolver(catalog)(ctx, mergestate.PullRequest{Owner: "acme", Repo: "paused", Number: "1", TopicOnly: true}); !errors.Is(err, mergestate.ErrNoInstalledRepository) {
		t.Errorf("a topic of a suspended installation resolved to %v, %v; want mergestate.ErrNoInstalledRepository", names, err)
	}
	mu.Lock()
	minted := mints
	mu.Unlock()
	if minted != 0 {
		t.Errorf("asked GitHub %d times for a token of an installation its listing names suspended, want none", minted)
	}
	github := newAppMergeStates(client)
	for _, row := range []struct {
		repo    string
		lasting bool
	}{{"paused", true}, {"gone", true}, {"flaky", false}} {
		answers, err := github.MergeStates(ctx, "acme", row.repo, []string{"1"})
		if err == nil || answers != nil || errors.Is(err, mergestate.ErrNoInstalledRepository) != row.lasting {
			t.Errorf("acme/%s answered %v, %v; want an error that is mergestate.ErrNoInstalledRepository: %t", row.repo, answers, err, row.lasting)
		}
	}
}

type mergeStateMemBucket struct {
	mu       sync.Mutex
	revision uint64
	values   map[string]mergeStateMemValue
}

type mergeStateMemValue struct {
	value    []byte
	revision uint64
}

func (b *mergeStateMemBucket) Get(key string) ([]byte, uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.values[key]
	if !ok {
		return nil, 0, nats.ErrKeyNotFound
	}
	return slices.Clone(v.value), v.revision, nil
}

func (b *mergeStateMemBucket) Create(key string, value []byte) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.values[key]; ok {
		return 0, nats.ErrKeyExists
	}
	b.revision++
	b.values[key] = mergeStateMemValue{slices.Clone(value), b.revision}
	return b.revision, nil
}

func (b *mergeStateMemBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v, ok := b.values[key]; !ok || v.revision != last {
		return 0, nats.ErrKeyRevisionMismatch
	}
	b.revision++
	b.values[key] = mergeStateMemValue{slices.Clone(value), b.revision}
	return b.revision, nil
}

func (b *mergeStateMemBucket) Delete(key string, revision uint64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v, ok := b.values[key]; ok && v.revision <= revision {
		delete(b.values, key)
	}
	return nil
}

func (b *mergeStateMemBucket) Scan(_ context.Context, _ string, visit func(string, []byte) error) error {
	b.mu.Lock()
	keys := slices.Sorted(maps.Keys(b.values))
	values := make([][]byte, len(keys))
	for i, key := range keys {
		values[i] = slices.Clone(b.values[key].value)
	}
	b.mu.Unlock()
	for i, key := range keys {
		if err := visit(key, values[i]); err != nil {
			return err
		}
	}
	return nil
}

type mergeStateOneSubscriber struct{ pull mergestate.PullRequest }

func (s mergeStateOneSubscriber) Sessions(p mergestate.PullRequest) []string {
	if p == s.pull {
		return []string{"s1"}
	}
	return nil
}

func (s mergeStateOneSubscriber) Subscriptions() ([]mergestate.Subscription, error) {
	return []mergestate.Subscription{{PullRequest: s.pull, Sessions: []string{"s1"}}}, nil
}

type mergeStateNoPublisher struct{}

func (mergeStateNoPublisher) Publish(contracts.Envelope) error { return nil }

// TestMergeStateReadOfACachedSuspendedInstallationWaitsForItsUnsuspend: an installation suspended,
// or a repository removed from it, after the App client cached its token or its id alone, answers
// the next read with a refusal the client does not name. The try after it looks the installation up,
// in place of its query, and the reader then waits for an installation event rather than retrying
// on a clock.
func TestMergeStateReadOfACachedSuspendedInstallationWaitsForItsUnsuspend(t *testing.T) {
	t.Parallel()
	unsuspend := map[string]any{"action": "unsuspend", "installation": map[string]any{"id": float64(7), "account": map[string]any{"login": "acme"}}}
	added := map[string]any{"action": "added", "installation": map[string]any{"id": float64(7), "account": map[string]any{"login": "acme"}},
		"repositories_added": []any{map[string]any{"name": "widgets", "full_name": "acme/widgets"}}}
	for _, row := range []struct {
		name      string
		tokenLife time.Duration
		removed   int
		event     string
		body      map[string]any
	}{
		{"a cached token", time.Hour, 0, "installation", unsuspend},
		{"a cached installation id", time.Minute, 0, "installation", unsuspend},
		{"a repository removed while a token is cached, its query answered 404", time.Hour, http.StatusNotFound, "installation_repositories", added},
		{"a repository removed while a token is cached, its query answered no repository", time.Hour, http.StatusOK, "installation_repositories", added},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var mu sync.Mutex
			suspended := false
			requests, queries := 0, 0
			suspendedAt := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
			base := githubtest.Server(t, githubtest.Spec{
				Handle: func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					requests++
					refused := suspended && row.removed == 0
					switch r.Method + " " + r.URL.Path {
					case "GET /repos/acme/widgets/installation", "GET /app/installations/7":
						if suspended && row.removed != 0 && r.URL.Path == "/repos/acme/widgets/installation" {
							w.WriteHeader(http.StatusNotFound)
							fmt.Fprint(w, `{"message":"Not Found"}`)
							return
						}
						suspension := ""
						if refused {
							suspension = fmt.Sprintf(`"suspended_at":%q,`, suspendedAt)
						}
						fmt.Fprintf(w, `{"id":7,"account":{"login":"acme"},%s"permissions":{"metadata":"read","pull_requests":"read"}}`, suspension)
					case "POST /app/installations/7/access_tokens":
						if refused {
							w.WriteHeader(http.StatusForbidden)
							fmt.Fprint(w, `{"message":"This installation has been suspended"}`)
							return
						}
						w.WriteHeader(http.StatusCreated)
						fmt.Fprintf(w, `{"token":"ghs_merge_state","expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, time.Now().Add(row.tokenLife).UTC().Format(time.RFC3339))
					case "POST /graphql":
						queries++
						switch {
						case refused:
							w.WriteHeader(http.StatusForbidden)
							fmt.Fprint(w, `{"message":"This installation has been suspended"}`)
							return
						case suspended && row.removed == http.StatusNotFound:
							w.WriteHeader(http.StatusNotFound)
							fmt.Fprint(w, `{"message":"Not Found"}`)
							return
						case suspended:
							fmt.Fprint(w, `{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"Could not resolve to a Repository with the name 'acme/widgets'."}]}`)
							return
						}
						fmt.Fprint(w, `{"data":{"repository":{"p7":{"number":7,"state":"OPEN","headRefOid":"h1","baseRefName":"main","mergeable":"MERGEABLE"}}}}`)
					default:
						githubtest.Unexpected(t, w, r)
					}
				},
			})
			counts := func() (int, int) {
				mu.Lock()
				defer mu.Unlock()
				return requests, queries
			}
			_, pem := githubtest.Key(t)
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
			if err != nil {
				t.Fatal(err)
			}
			p := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
			bucket := &mergeStateMemBucket{values: map[string]mergeStateMemValue{}}
			now := time.Unix(100, 0)
			clock := func() time.Time { return now }
			quiet := slog.New(slog.DiscardHandler)
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: mergeStateOneSubscriber{p}, Publisher: mergeStateNoPublisher{}, Log: quiet, Now: clock}
			reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: newAppMergeStates(client), Log: quiet, Now: clock}
			passes := func(d time.Duration) {
				for start := now; now.Before(start.Add(d)); now = now.Add(mergestate.PassInterval) {
					if now.Sub(start)%mergestate.ScanInterval == 0 {
						if err := listener.Scan(); err != nil {
							t.Fatal(err)
						}
					}
					reader.Pass(ctx)
				}
			}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			reader.Pass(ctx)
			if _, read := counts(); read != 1 {
				t.Fatalf("the read before the suspension sent %d queries, want 1", read)
			}
			synchronize := map[string]any{"action": "synchronize", "repository": map[string]any{"name": "widgets", "owner": map[string]any{"login": "acme"}},
				"pull_request": map[string]any{"number": float64(7), "state": "open", "base": map[string]any{"ref": "main"}}}
			if err := listener.Observe(ctx, "pull_request", synchronize); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			suspended = true
			mu.Unlock()
			reader.Pass(ctx)
			refused, refusedQueries := counts()
			now = now.Add(mergestate.LadderWait)
			reader.Pass(ctx)
			before, lookedQueries := counts()
			if before-refused != 1 || lookedQueries != refusedQueries {
				t.Fatalf("the try after the refusal sent %d requests and %d queries, want the installation lookup alone, in place of its query", before-refused, lookedQueries-refusedQueries)
			}
			passes(3 * time.Hour)
			if after, _ := counts(); after != before {
				t.Fatalf("a read the installation refuses sent %d more requests to GitHub in 3 hours after its lookup, want none", after-before)
			}
			mu.Lock()
			suspended = false
			mu.Unlock()
			_, beforeQueries := counts()
			if err := listener.Observe(ctx, row.event, row.body); err != nil {
				t.Fatal(err)
			}
			reader.Pass(ctx)
			if _, afterQueries := counts(); afterQueries != beforeQueries+1 {
				t.Fatalf("the pass after the %s event sent %d queries, want 1", row.event, afterQueries-beforeQueries)
			}
		})
	}
}

// TestMergeStateReadRechecksTheInstallationOnlyAfterARefusal: a 5xx from the query or the token
// mint, and a query error GitHub does not type NOT_FOUND, make no installation lookup of their own,
// so a lasting one costs the retry its own calls alone; a 403 that repeats on a repository the
// lookup found installed looks the installation up at the try after the first refusal and again at
// the try after the fifth, in place of that try's query, not at every retry; and a query GitHub
// answers 401 with a stale token, such as one minted before a suspension and refused after the
// unsuspend, mints a new token at the next retry with no installation lookup.
func TestMergeStateReadRechecksTheInstallationOnlyAfterARefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		tokenLife time.Duration
		fault     string
	}{
		{"a lasting 5xx from the query", time.Hour, "query"},
		{"a lasting query error with no data", time.Hour, "error"},
		{"a lasting 403 on an installed repository", time.Hour, "forbidden"},
		{"a lasting 5xx from the token mint", time.Minute, "mint"},
		{"a 401 from a stale token", time.Hour, "stale"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var mu sync.Mutex
			faulted := false
			counted := map[string]int{}
			minted := 0
			base := githubtest.Server(t, githubtest.Spec{
				Handle: func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					route := r.Method + " " + r.URL.Path
					counted[route]++
					switch route {
					case "GET /repos/acme/widgets/installation", "GET /app/installations/7":
						fmt.Fprint(w, `{"id":7,"account":{"login":"acme"},"permissions":{"metadata":"read","pull_requests":"read"}}`)
					case "POST /app/installations/7/access_tokens":
						if faulted && row.fault == "mint" {
							w.WriteHeader(http.StatusBadGateway)
							fmt.Fprint(w, `{"message":"Server Error"}`)
							return
						}
						minted++
						w.WriteHeader(http.StatusCreated)
						fmt.Fprintf(w, `{"token":"ghs_merge_state_%d","expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, minted, time.Now().Add(row.tokenLife).UTC().Format(time.RFC3339))
					case "POST /graphql":
						switch {
						case faulted && row.fault == "query":
							w.WriteHeader(http.StatusBadGateway)
							fmt.Fprint(w, `{"message":"Server Error"}`)
							return
						case faulted && row.fault == "error":
							fmt.Fprint(w, `{"data":null,"errors":[{"message":"Something went wrong while executing your query."}]}`)
							return
						case faulted && row.fault == "forbidden":
							w.WriteHeader(http.StatusForbidden)
							fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
							return
						case faulted && row.fault == "stale" && r.Header.Get("Authorization") == "Bearer ghs_merge_state_1":
							counted["unauthorized"]++
							w.WriteHeader(http.StatusUnauthorized)
							fmt.Fprint(w, `{"message":"Bad credentials"}`)
							return
						}
						counted["answered"]++
						fmt.Fprint(w, `{"data":{"repository":{"p7":{"number":7,"state":"OPEN","headRefOid":"h1","baseRefName":"main","mergeable":"MERGEABLE"}}}}`)
					default:
						githubtest.Unexpected(t, w, r)
					}
				},
			})
			snapshot := func() map[string]int {
				mu.Lock()
				defer mu.Unlock()
				return maps.Clone(counted)
			}
			_, pem := githubtest.Key(t)
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
			if err != nil {
				t.Fatal(err)
			}
			p := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
			bucket := &mergeStateMemBucket{values: map[string]mergeStateMemValue{}}
			now := time.Unix(100, 0)
			clock := func() time.Time { return now }
			quiet := slog.New(slog.DiscardHandler)
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: mergeStateOneSubscriber{p}, Publisher: mergeStateNoPublisher{}, Log: quiet, Now: clock}
			reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: newAppMergeStates(client), Log: quiet, Now: clock}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			reader.Pass(ctx)
			synchronize := map[string]any{"action": "synchronize", "repository": map[string]any{"name": "widgets", "owner": map[string]any{"login": "acme"}},
				"pull_request": map[string]any{"number": float64(7), "state": "open", "base": map[string]any{"ref": "main"}}}
			if err := listener.Observe(ctx, "pull_request", synchronize); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			faulted = true
			mu.Unlock()
			before := snapshot()
			const retries = 10
			for range retries {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				reader.Pass(ctx)
				now = now.Add(mergestate.LadderWait)
			}
			after := snapshot()
			delta := func(route string) int { return after[route] - before[route] }
			lookups := delta("GET /repos/acme/widgets/installation")
			switch row.fault {
			case "query", "error":
				if queries, all := delta("POST /graphql"), func() (n int) {
					for route := range after {
						if route != "answered" {
							n += after[route] - before[route]
						}
					}
					return n
				}(); queries != retries || all != queries {
					t.Fatalf("%d retries of a query GitHub failed sent %d queries and %d requests in all, want one query and nothing else for each", retries, queries, all)
				}
			case "forbidden":
				if queries, all := delta("POST /graphql"), func() (n int) {
					for route := range after {
						if route != "answered" {
							n += after[route] - before[route]
						}
					}
					return n
				}(); queries+lookups != retries || lookups != 2 || all != retries {
					t.Fatalf("%d retries of a query answered 403 on an installed repository sent %d queries, %d installation lookups and %d requests in all, want one request for each retry and the installation looked up twice: at the retry after the first refusal and at the retry after the fifth", retries, queries, lookups, all)
				}
			case "mint":
				if mints := delta("POST /app/installations/7/access_tokens"); lookups > mints {
					t.Fatalf("%d retries of a token mint answered 5xx made %d installation lookups for %d mints, want no lookup beyond the one each mint needs", retries, lookups, mints)
				}
			case "stale":
				if lookups != 0 || delta("unauthorized") != 1 || delta("answered") == 0 {
					t.Fatalf("after a 401 to a stale token the reader made %d installation lookups, sent the stale token %d times and had %d answered queries, want no lookup, one 401 and a read with a new token", lookups, delta("unauthorized"), delta("answered"))
				}
			}
		})
	}
}

// TestMergeStateRefusalsSendOneRequestATryAsMainDoes: main's reader sends one query on each try of a
// pull request whose query GitHub refuses, with the token it holds, and no other request (main's
// appMergeStates.MergeStates is one GraphQL call on the cached token). A refusal that this reader
// answers with an installation lookup or a new token sends that call instead of the next try's
// query, so the refusals cost no more requests than on main: for a 403 that lasts on a repository
// whose installation is live, and for a 401 to every token GitHub mints.
func TestMergeStateRefusalsSendOneRequestATryAsMainDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
	}{
		{"a lasting 403 on a live installation", http.StatusForbidden},
		{"a 401 to every token", http.StatusUnauthorized},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var mu sync.Mutex
			faulted := false
			counted := map[string]int{}
			minted := 0
			base := githubtest.Server(t, githubtest.Spec{
				Handle: func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					route := r.Method + " " + r.URL.Path
					counted[route]++
					switch route {
					case "GET /repos/acme/widgets/installation", "GET /app/installations/7":
						fmt.Fprint(w, `{"id":7,"account":{"login":"acme"},"permissions":{"metadata":"read","pull_requests":"read"}}`)
					case "POST /app/installations/7/access_tokens":
						minted++
						w.WriteHeader(http.StatusCreated)
						fmt.Fprintf(w, `{"token":"ghs_merge_state_%d","expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, minted, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
					case "POST /graphql":
						if faulted {
							w.WriteHeader(row.status)
							fmt.Fprint(w, `{"message":"refused"}`)
							return
						}
						counted["answered"]++
						fmt.Fprint(w, `{"data":{"repository":{"p7":{"number":7,"state":"OPEN","headRefOid":"h1","baseRefName":"main","mergeable":"MERGEABLE"}}}}`)
					default:
						githubtest.Unexpected(t, w, r)
					}
				},
			})
			snapshot := func() map[string]int {
				mu.Lock()
				defer mu.Unlock()
				return maps.Clone(counted)
			}
			_, pem := githubtest.Key(t)
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
			if err != nil {
				t.Fatal(err)
			}
			p := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
			bucket := &mergeStateMemBucket{values: map[string]mergeStateMemValue{}}
			now := time.Unix(100, 0)
			clock := func() time.Time { return now }
			quiet := slog.New(slog.DiscardHandler)
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: mergeStateOneSubscriber{p}, Publisher: mergeStateNoPublisher{}, Log: quiet, Now: clock}
			reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: newAppMergeStates(client), Log: quiet, Now: clock}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			reader.Pass(ctx)
			if warm := snapshot(); warm["answered"] != 1 {
				t.Fatalf("UNKNOWN: the first pass answered %d queries, want 1 with a warm token", warm["answered"])
			}
			synchronize := map[string]any{"action": "synchronize", "repository": map[string]any{"name": "widgets", "owner": map[string]any{"login": "acme"}},
				"pull_request": map[string]any{"number": float64(7), "state": "open", "base": map[string]any{"ref": "main"}}}
			if err := listener.Observe(ctx, "pull_request", synchronize); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			faulted = true
			mu.Unlock()
			before := snapshot()
			const tries = 20
			for range tries {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				reader.Pass(ctx)
				now = now.Add(mergestate.LadderWait)
			}
			after := snapshot()
			requests := 0
			byRoute := map[string]int{}
			for route, n := range after {
				if route != "answered" && n != before[route] {
					requests += n - before[route]
					byRoute[route] = n - before[route]
				}
			}
			if requests != tries {
				t.Fatalf("%d tries of a query answered %d sent %d requests %v; want %d, one a try, as main sends", tries, row.status, requests, byRoute, tries)
			}
		})
	}
}

// TestMergeStateRefusalAfterALiveLookupFindsALaterSuspensionWithinFewRetries: a 403 makes the next
// try look the installation up, and a lookup that finds it live starts the lookup's quiet window.
// When the installation is suspended, or the repository removed from it, a moment later, the
// refusals inside the window look the installation up again after a few retries, so the record
// waits for an installation event rather than reading every 30 seconds for the rest of the window.
func TestMergeStateRefusalAfterALiveLookupFindsALaterSuspensionWithinFewRetries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		removed bool
	}{
		{"the installation suspended", false},
		{"the repository removed, its query answered 404", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var mu sync.Mutex
			gone := false
			queries, lookups := 0, 0
			suspendedAt := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
			base := githubtest.Server(t, githubtest.Spec{
				Handle: func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					switch r.Method + " " + r.URL.Path {
					case "GET /repos/acme/widgets/installation", "GET /app/installations/7":
						if r.URL.Path == "/repos/acme/widgets/installation" {
							lookups++
						}
						if gone && row.removed && r.URL.Path == "/repos/acme/widgets/installation" {
							w.WriteHeader(http.StatusNotFound)
							fmt.Fprint(w, `{"message":"Not Found"}`)
							return
						}
						suspension := ""
						if gone && !row.removed {
							suspension = fmt.Sprintf(`"suspended_at":%q,`, suspendedAt)
						}
						fmt.Fprintf(w, `{"id":7,"account":{"login":"acme"},%s"permissions":{"metadata":"read","pull_requests":"read"}}`, suspension)
					case "POST /app/installations/7/access_tokens":
						if gone && !row.removed {
							w.WriteHeader(http.StatusForbidden)
							fmt.Fprint(w, `{"message":"This installation has been suspended"}`)
							return
						}
						w.WriteHeader(http.StatusCreated)
						fmt.Fprintf(w, `{"token":"ghs_merge_state","expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
					case "POST /graphql":
						queries++
						if gone && row.removed {
							w.WriteHeader(http.StatusNotFound)
							fmt.Fprint(w, `{"message":"Not Found"}`)
							return
						}
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
					default:
						githubtest.Unexpected(t, w, r)
					}
				},
			})
			counted := func() (int, int) {
				mu.Lock()
				defer mu.Unlock()
				return queries, lookups
			}
			_, pem := githubtest.Key(t)
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
			if err != nil {
				t.Fatal(err)
			}
			p := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
			bucket := &mergeStateMemBucket{values: map[string]mergeStateMemValue{}}
			now := time.Unix(100, 0)
			clock := func() time.Time { return now }
			quiet := slog.New(slog.DiscardHandler)
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: mergeStateOneSubscriber{p}, Publisher: mergeStateNoPublisher{}, Log: quiet, Now: clock}
			reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: newAppMergeStates(client), Log: quiet, Now: clock}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			reader.Pass(ctx)
			_, cold := counted() // the first try's token mint looks the installation up, cold
			now = now.Add(mergestate.LadderWait)
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			reader.Pass(ctx)
			warm, _, err := bucket.Get(mergestate.Key(p))
			if err != nil {
				t.Fatal(err)
			}
			var warmed mergestate.Record
			if err := json.Unmarshal(warm, &warmed); err != nil {
				t.Fatal(err)
			}
			if read, looked := counted(); read != 1 || looked-cold != 1 || warmed.AwaitsEvent != "" {
				t.Fatalf("UNKNOWN: the first pass sent %d queries and its token mint %d installation lookups, the second pass sent %d installation lookups, and the record waits for %q; want 1 query answered 403, then 1 lookup in place of the next query that finds the installation live, and no wait",
					read, cold, looked-cold, warmed.AwaitsEvent)
			}
			now = now.Add(mergestate.LadderWait)
			mu.Lock()
			gone = true
			mu.Unlock()
			before, _ := counted()
			const ladderSteps = 18 // nine minutes, inside the lookup's ten-minute quiet window
			for range ladderSteps {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				reader.Pass(ctx)
				now = now.Add(mergestate.LadderWait)
			}
			after, _ := counted()
			value, _, err := bucket.Get(mergestate.Key(p))
			if err != nil {
				t.Fatal(err)
			}
			var record mergestate.Record
			if err := json.Unmarshal(value, &record); err != nil {
				t.Fatal(err)
			}
			// Four refusals on the ladder, then the fifth, whose lookup finds the installation gone.
			const mostQueries = 5
			if read := after - before; read > mostQueries || record.AwaitsEvent != mergestate.AwaitsInstallation {
				t.Fatalf("after %s inside the quiet window the reader sent %d queries in %d ladder steps and left the record waiting for %q; want at most %d, then a wait for %q",
					row.name, read, ladderSteps, record.AwaitsEvent, mostQueries, mergestate.AwaitsInstallation)
			}
		})
	}
}

// TestMergeStateInstallationEventListsWithAFreshToken: a token minted before repositories were added
// to an installation lists the installation's repositories without them. After an `added` event the
// resolution lists them with a token minted afresh, once for the wake, and resolves the topic.
func TestMergeStateInstallationEventListsWithAFreshToken(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var mu sync.Mutex
	minted := 0
	base := githubtest.Server(t, githubtest.Spec{
		Handle: func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch r.Method + " " + r.URL.Path {
			case "GET /app/installations":
				if r.URL.Query().Get("page") != "1" {
					fmt.Fprint(w, `[]`)
					return
				}
				fmt.Fprint(w, `[{"id":7,"account":{"login":"acme"},"permissions":{"metadata":"read","pull_requests":"read"}}]`)
			case "GET /app/installations/7":
				fmt.Fprint(w, `{"id":7,"account":{"login":"acme"},"permissions":{"metadata":"read","pull_requests":"read"}}`)
			case "POST /app/installations/7/access_tokens":
				minted++
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":"ghs_listing_%d","expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, minted, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			case "GET /installation/repositories":
				name := "acme/other"
				if r.Header.Get("Authorization") != "Bearer ghs_listing_1" {
					name = "acme/widgets"
				}
				fmt.Fprintf(w, `{"repositories":[{"full_name":%q}]}`, name)
			case "GET /repos/acme/widgets/installation":
				fmt.Fprint(w, `{"id":7,"account":{"login":"acme"},"permissions":{"metadata":"read","pull_requests":"read"}}`)
			case "POST /graphql":
				fmt.Fprint(w, `{"data":{"repository":{"p7":{"number":7,"state":"OPEN","headRefOid":"h1","baseRefName":"main","mergeable":"MERGEABLE"}}}}`)
			default:
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	mints := func() int {
		mu.Lock()
		defer mu.Unlock()
		return minted
	}
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	topic := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7", TopicOnly: true}
	bucket := &mergeStateMemBucket{values: map[string]mergeStateMemValue{}}
	now := time.Unix(100, 0)
	clock := func() time.Time { return now }
	quiet := slog.New(slog.DiscardHandler)
	listener := &mergestate.Listener{Bucket: bucket, Subscribers: mergeStateOneSubscriber{topic}, Publisher: mergeStateNoPublisher{}, Log: quiet, Now: clock}
	reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: newAppMergeStates(client), Log: quiet, Now: clock,
		NewResolver: func() mergestate.RepositoryResolver {
			return mergestate.NewRepositoryResolver(appRepositoryCatalog{client})
		}}
	passes := func(d time.Duration) {
		for start := now; now.Before(start.Add(d)); now = now.Add(mergestate.PassInterval) {
			if now.Sub(start)%mergestate.ScanInterval == 0 {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
			}
			reader.Pass(ctx)
		}
	}
	passes(time.Hour)
	canonical := mergestate.Key(mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"})
	if _, _, err := bucket.Get(canonical); err == nil {
		t.Fatal("the topic resolved before the repository was added")
	}
	before := mints()
	added := map[string]any{"action": "added", "installation": map[string]any{"id": float64(7), "account": map[string]any{"login": "acme"}},
		"repositories_added": []any{map[string]any{"name": "widgets", "full_name": "acme/widgets"}}}
	if err := listener.Observe(ctx, "installation_repositories", added); err != nil {
		t.Fatal(err)
	}
	passes(time.Hour)
	if _, _, err := bucket.Get(canonical); err != nil {
		t.Fatalf("the topic did not resolve after the repository was added: %v", err)
	}
	if got := mints() - before; got != 1 {
		t.Fatalf("the wake minted %d tokens for the installation's listing, want 1", got)
	}
}

type mergeStateSubscribers []mergestate.PullRequest

func (s mergeStateSubscribers) Sessions(p mergestate.PullRequest) []string {
	if slices.Contains(s, p) {
		return []string{"s-" + p.Repo}
	}
	return nil
}

func (s mergeStateSubscribers) Subscriptions() ([]mergestate.Subscription, error) {
	subscriptions := make([]mergestate.Subscription, len(s))
	for i, p := range s {
		subscriptions[i] = mergestate.Subscription{PullRequest: p, Sessions: []string{"s-" + p.Repo}}
	}
	return subscriptions, nil
}

// TestMergeStateReadAfterARepositoryIsAddedMintsAFreshToken: a token minted before a repository was
// added to its installation, which another pull request of the installation keeps cached, answers
// NOT_FOUND for the added repository. After the `added` event the pull request is read within one
// pass at the cost of one mint; with the event lost, a webhook's read that answers NOT_FOUND on an
// installed repository makes the next try mint afresh, and that try reads it.
func TestMergeStateReadAfterARepositoryIsAddedMintsAFreshToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		event bool
	}{{"after the added event", true}, {"with the added event lost", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var mu sync.Mutex
			added, minted, firstFresh := false, 0, 0
			installation := `{"id":7,"account":{"login":"acme"},"permissions":{"metadata":"read","pull_requests":"read"}}`
			base := githubtest.Server(t, githubtest.Spec{
				Handle: func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					switch r.Method + " " + r.URL.Path {
					case "GET /repos/acme/tool/installation", "GET /app/installations/7":
						fmt.Fprint(w, installation)
					case "GET /repos/acme/gone/installation":
						if !added {
							w.WriteHeader(http.StatusNotFound)
							fmt.Fprint(w, `{"message":"Not Found"}`)
							return
						}
						fmt.Fprint(w, installation)
					case "POST /app/installations/7/access_tokens":
						minted++
						w.WriteHeader(http.StatusCreated)
						fmt.Fprintf(w, `{"token":"ghs_%d","expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, minted, time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339))
					case "POST /graphql":
						var query struct {
							Variables struct{ Name string } `json:"variables"`
						}
						if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
							t.Error(err)
						}
						var token int
						fmt.Sscanf(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ghs_"), "%d", &token)
						if query.Variables.Name == "gone" && (!added || token < firstFresh) {
							fmt.Fprint(w, `{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"Could not resolve to a Repository with the name 'acme/gone'."}]}`)
							return
						}
						number := map[string]string{"tool": "1", "gone": "2"}[query.Variables.Name]
						fmt.Fprintf(w, `{"data":{"repository":{"p%s":{"number":%s,"state":"OPEN","headRefOid":"h1","baseRefName":"main","mergeable":"MERGEABLE"}}}}`, number, number)
					default:
						githubtest.Unexpected(t, w, r)
					}
				},
			})
			mints := func() int {
				mu.Lock()
				defer mu.Unlock()
				return minted
			}
			_, pem := githubtest.Key(t)
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
			if err != nil {
				t.Fatal(err)
			}
			tool := mergestate.PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
			gone := mergestate.PullRequest{Owner: "acme", Repo: "gone", Number: "2"}
			bucket := &mergeStateMemBucket{values: map[string]mergeStateMemValue{}}
			now := time.Unix(100, 0)
			clock := func() time.Time { return now }
			quiet := slog.New(slog.DiscardHandler)
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: mergeStateSubscribers{tool, gone}, Publisher: mergeStateNoPublisher{}, Log: quiet, Now: clock}
			reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: newAppMergeStates(client), Log: quiet, Now: clock}
			pass := func() {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				reader.Pass(ctx)
				now = now.Add(mergestate.PassInterval)
			}
			owed := func() bool {
				value, _, err := bucket.Get(mergestate.Key(gone))
				if err != nil {
					t.Fatal(err)
				}
				var record mergestate.Record
				if err := json.Unmarshal(value, &record); err != nil {
					t.Fatal(err)
				}
				return record.Owed
			}
			for range int(time.Hour / mergestate.PassInterval) {
				pass()
			}
			if !owed() {
				t.Fatal("the pull request of a repository the App is not installed on was read")
			}
			mu.Lock()
			added, firstFresh = true, minted+1
			mu.Unlock()
			before := mints()
			if row.event {
				body := map[string]any{"action": "added", "installation": map[string]any{"id": float64(7), "account": map[string]any{"login": "acme"}},
					"repositories_added": []any{map[string]any{"name": "gone", "full_name": "acme/gone"}}}
				if err := listener.Observe(ctx, "installation_repositories", body); err != nil {
					t.Fatal(err)
				}
				pass()
				if owed() || mints()-before != 1 {
					t.Fatalf("the pass after the added event left the pull request owed %t and minted %d tokens, want it read with one mint", owed(), mints()-before)
				}
				return
			}
			synchronize := map[string]any{"action": "synchronize", "repository": map[string]any{"name": "gone", "owner": map[string]any{"login": "acme"}},
				"pull_request": map[string]any{"number": float64(2), "state": "open", "base": map[string]any{"ref": "main"}}}
			if err := listener.Observe(ctx, "pull_request", synchronize); err != nil {
				t.Fatal(err)
			}
			for start := now; owed() && now.Before(start.Add(mergestate.LadderWait+2*mergestate.PassInterval)); {
				pass()
			}
			if owed() || mints()-before != 1 {
				t.Fatalf("within one ladder retry of the webhook the pull request is owed %t after %d mints, want it read with one mint", owed(), mints()-before)
			}
		})
	}
}

// TestMergeStateWakeMintsOnceWhenTheReadKeepsFailing: after an unsuspend, a pull request whose reads
// keep failing, with a 403 on its installed repository or a 502, retries on the ladder with the one
// token the first read after the wake minted.
func TestMergeStateWakeMintsOnceWhenTheReadKeepsFailing(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusForbidden, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var mu sync.Mutex
			suspended, minted, queries := true, 0, 0
			suspendedAt := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
			base := githubtest.Server(t, githubtest.Spec{
				Handle: func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					switch r.Method + " " + r.URL.Path {
					case "GET /repos/acme/widgets/installation", "GET /app/installations/7":
						suspension := ""
						if suspended {
							suspension = fmt.Sprintf(`"suspended_at":%q,`, suspendedAt)
						}
						fmt.Fprintf(w, `{"id":7,"account":{"login":"acme"},%s"permissions":{"metadata":"read","pull_requests":"read"}}`, suspension)
					case "POST /app/installations/7/access_tokens":
						if suspended {
							w.WriteHeader(http.StatusForbidden)
							fmt.Fprint(w, `{"message":"This installation has been suspended"}`)
							return
						}
						minted++
						w.WriteHeader(http.StatusCreated)
						fmt.Fprintf(w, `{"token":"ghs_%d","expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, minted, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
					case "POST /graphql":
						queries++
						w.WriteHeader(status)
						fmt.Fprint(w, `{"message":"refused"}`)
					default:
						githubtest.Unexpected(t, w, r)
					}
				},
			})
			counts := func() (int, int) {
				mu.Lock()
				defer mu.Unlock()
				return minted, queries
			}
			_, pem := githubtest.Key(t)
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
			if err != nil {
				t.Fatal(err)
			}
			p := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
			bucket := &mergeStateMemBucket{values: map[string]mergeStateMemValue{}}
			now := time.Unix(100, 0)
			clock := func() time.Time { return now }
			quiet := slog.New(slog.DiscardHandler)
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: mergeStateOneSubscriber{p}, Publisher: mergeStateNoPublisher{}, Log: quiet, Now: clock}
			reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: newAppMergeStates(client), Log: quiet, Now: clock}
			passes := func(d time.Duration) {
				for start := now; now.Before(start.Add(d)); now = now.Add(mergestate.PassInterval) {
					if now.Sub(start)%mergestate.ScanInterval == 0 {
						if err := listener.Scan(); err != nil {
							t.Fatal(err)
						}
					}
					reader.Pass(ctx)
				}
			}
			passes(time.Hour)
			mu.Lock()
			suspended = false
			mu.Unlock()
			mintsBefore, queriesBefore := counts()
			unsuspend := map[string]any{"action": "unsuspend", "installation": map[string]any{"id": float64(7), "account": map[string]any{"login": "acme"}}}
			if err := listener.Observe(ctx, "installation", unsuspend); err != nil {
				t.Fatal(err)
			}
			passes(10 * time.Minute)
			mintsAfter, queriesAfter := counts()
			if retries := queriesAfter - queriesBefore; retries < 10 || mintsAfter-mintsBefore != 1 {
				t.Fatalf("after the unsuspend, %d reads answered %d cost %d mints, want about one read per 30 s and 1 mint", retries, status, mintsAfter-mintsBefore)
			}
		})
	}
}

// TestMergeStateWakeKeepsItsFreshReadUntilTheMint: after an `added` event, reads whose installation
// lookup GitHub answers 502 fail before they reach the mint, while another pull request of the
// installation keeps a token cached from before the addition. The wake's fresh read stays for the
// next try, so no read after the event uses that token, and the pull request is read at the cost of
// one mint.
func TestMergeStateWakeKeepsItsFreshReadUntilTheMint(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var mu sync.Mutex
	added, lookupFailures, minted, firstFresh, staleReads := false, 0, 0, 0, 0
	installation := `{"id":7,"account":{"login":"acme"},"permissions":{"metadata":"read","pull_requests":"read"}}`
	base := githubtest.Server(t, githubtest.Spec{
		Handle: func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch r.Method + " " + r.URL.Path {
			case "GET /repos/acme/tool/installation", "GET /app/installations/7":
				fmt.Fprint(w, installation)
			case "GET /repos/acme/gone/installation":
				switch {
				case !added:
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"message":"Not Found"}`)
				case lookupFailures > 0:
					lookupFailures--
					w.WriteHeader(http.StatusBadGateway)
					fmt.Fprint(w, `{"message":"Server Error"}`)
				default:
					fmt.Fprint(w, installation)
				}
			case "POST /app/installations/7/access_tokens":
				minted++
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":"ghs_%d","expires_at":%q,"permissions":{"metadata":"read","pull_requests":"read"}}`, minted, time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339))
			case "POST /graphql":
				var query struct {
					Variables struct{ Name string } `json:"variables"`
				}
				if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
					t.Error(err)
				}
				var token int
				fmt.Sscanf(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ghs_"), "%d", &token)
				if query.Variables.Name == "gone" && (!added || token < firstFresh) {
					if added {
						staleReads++
					}
					fmt.Fprint(w, `{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"Could not resolve to a Repository with the name 'acme/gone'."}]}`)
					return
				}
				number := map[string]string{"tool": "1", "gone": "2"}[query.Variables.Name]
				fmt.Fprintf(w, `{"data":{"repository":{"p%s":{"number":%s,"state":"OPEN","headRefOid":"h1","baseRefName":"main","mergeable":"MERGEABLE"}}}}`, number, number)
			default:
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	counts := func() (int, int, int) {
		mu.Lock()
		defer mu.Unlock()
		return minted, staleReads, lookupFailures
	}
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-state", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	tool := mergestate.PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	gone := mergestate.PullRequest{Owner: "acme", Repo: "gone", Number: "2"}
	bucket := &mergeStateMemBucket{values: map[string]mergeStateMemValue{}}
	now := time.Unix(100, 0)
	clock := func() time.Time { return now }
	quiet := slog.New(slog.DiscardHandler)
	listener := &mergestate.Listener{Bucket: bucket, Subscribers: mergeStateSubscribers{tool, gone}, Publisher: mergeStateNoPublisher{}, Log: quiet, Now: clock}
	reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: newAppMergeStates(client), Log: quiet, Now: clock}
	pass := func() {
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		reader.Pass(ctx)
		now = now.Add(mergestate.PassInterval)
	}
	owed := func() bool {
		value, _, err := bucket.Get(mergestate.Key(gone))
		if err != nil {
			t.Fatal(err)
		}
		var record mergestate.Record
		if err := json.Unmarshal(value, &record); err != nil {
			t.Fatal(err)
		}
		return record.Owed
	}
	for range int(time.Hour / mergestate.PassInterval) {
		pass()
	}
	if !owed() {
		t.Fatal("the pull request of a repository the App is not installed on was read")
	}
	mu.Lock()
	added, lookupFailures, firstFresh = true, 3, minted+1
	mu.Unlock()
	before, _, _ := counts()
	body := map[string]any{"action": "added", "installation": map[string]any{"id": float64(7), "account": map[string]any{"login": "acme"}},
		"repositories_added": []any{map[string]any{"name": "gone", "full_name": "acme/gone"}}}
	if err := listener.Observe(ctx, "installation_repositories", body); err != nil {
		t.Fatal(err)
	}
	for start := now; owed() && now.Before(start.Add(10*mergestate.LadderWait)); {
		pass()
	}
	mints, stale, failuresLeft := counts()
	if failuresLeft != 0 {
		t.Fatalf("%d of the installation lookups GitHub answers 502 were never asked, want every one asked", failuresLeft)
	}
	if owed() || stale != 0 || mints-before != 1 {
		t.Fatalf("after the added event the pull request is owed %t, %d reads used the token cached before the event, and %d tokens were minted; want it read with no such read and one mint", owed(), stale, mints-before)
	}
}
