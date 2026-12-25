package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	github := appMergeStates{client}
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
	revision uint64
	values   map[string]mergeStateMemValue
}

type mergeStateMemValue struct {
	value    []byte
	revision uint64
}

func (b *mergeStateMemBucket) Get(key string) ([]byte, uint64, error) {
	v, ok := b.values[key]
	if !ok {
		return nil, 0, nats.ErrKeyNotFound
	}
	return slices.Clone(v.value), v.revision, nil
}

func (b *mergeStateMemBucket) Create(key string, value []byte) (uint64, error) {
	if _, ok := b.values[key]; ok {
		return 0, nats.ErrKeyExists
	}
	b.revision++
	b.values[key] = mergeStateMemValue{slices.Clone(value), b.revision}
	return b.revision, nil
}

func (b *mergeStateMemBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	if v, ok := b.values[key]; !ok || v.revision != last {
		return 0, nats.ErrKeyRevisionMismatch
	}
	b.revision++
	b.values[key] = mergeStateMemValue{slices.Clone(value), b.revision}
	return b.revision, nil
}

func (b *mergeStateMemBucket) Delete(key string, revision uint64) error {
	if v, ok := b.values[key]; ok && v.revision <= revision {
		delete(b.values, key)
	}
	return nil
}

func (b *mergeStateMemBucket) Scan(_ context.Context, _ string, visit func(string, []byte) error) error {
	for key, v := range b.values {
		if err := visit(key, slices.Clone(v.value)); err != nil {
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
// the next read with a refusal the client does not name, and the reader still waits for an
// installation event rather than retrying on a clock.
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
			reader := &mergestate.Reader{Bucket: func() (mergestate.Bucket, error) { return bucket, nil }, GitHub: appMergeStates{client}, Log: quiet, Now: clock}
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
			before, _ := counts()
			now = now.Add(mergestate.LadderWait)
			reader.Pass(ctx)
			passes(3 * time.Hour)
			if after, _ := counts(); after != before {
				t.Fatalf("a read the installation refuses sent %d more requests to GitHub in 3 hours, want none", after-before)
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
