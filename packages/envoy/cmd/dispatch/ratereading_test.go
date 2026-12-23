package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rateInstallation is one installation the fake GitHub below lists for the App: its account, the
// permissions the list names for it (metadata at read where nil, as GitHub names that read for
// every installation), its first repository, the counters GitHub answers its token's
// calls with, and how GitHub fails its reading, if at all. coreReset and graphQLReset, where set,
// are this installation's resets in place of the fake's. The repository listing's headers name
// listingUsed as the core used count, and GET /rate_limit's body names rateLimitUsed for core,
// each coreUsed where 0, so a reading that took core from the wrong answer shows. tokenLife, an
// hour where 0, is how long a token GitHub mints for it lasts: one that lasts less than the
// client's slack before expiry is minted again at every read.
type rateInstallation struct {
	id                         int64
	owner, repository          string
	permissions                map[string]string
	coreUsed, coreLimit        int
	graphQLUsed, graphQLLimit  int
	coreReset, graphQLReset    int64
	listingUsed, rateLimitUsed int
	tokenLife                  time.Duration
	failure                    string
	suspended                  bool
}

// granted is the permissions GitHub names for the installation.
func (installation rateInstallation) granted() map[string]string {
	if installation.permissions == nil {
		return map[string]string{"metadata": "read"}
	}
	return installation.permissions
}

// How GitHub fails an installation's reading in the fake below (rateInstallation.failure).
const (
	mintRefused        = "the token mint refused"
	noCoreCounter      = "a workflows answer with no core counter"
	rateLimitRefused   = "GET /rate_limit refused"
	rateLimitMalformed = "a GET /rate_limit answer with no GraphQL counter"
	rateLimitSecondary = "GET /rate_limit answered with a secondary limit"
	workflowsSecondary = "the workflows read answered with a secondary limit"
	listingRefused     = "the repository listing refused"
	listingEmpty       = "a repository listing of no repository"
	listingUnparsable  = "a repository listing of a name with no owner"
	listingNotJSON     = "a repository listing that is no JSON"
)

// secondaryRetryAfter is the Retry-After, in seconds, of the secondary limit the fake answers.
const secondaryRetryAfter = 90

// rateReadingGitHub is a fake GitHub for the rate reading: the App's own GET /app, its installation
// list, token mints, and the reads an installation's token makes. Every answer to a token's call
// carries that installation's counter in GitHub's X-RateLimit headers, GET /rate_limit included,
// so a count of a call the reading must not count shows. A workflows read of a repository that is
// not the installation's first is answered 404 with the counter, as GitHub answers a repository
// that went. A secondary limit is answered 403 with requests remaining, Retry-After
// secondaryRetryAfter and GitHub's wording. It counts the App reads, the installation listings,
// each installation's repository listings and each installation's token calls, and keeps the
// workflows reads in order. listRefused answers the installation list 503, appRefused answers
// GET /app 500, and listNamesNoApp leaves the App's id out of each listed installation.
// secondReset, where set, is a second core window of every installation, as GitHub keeps several
// core windows of one installation at once, the endpoint choosing which one charges a call: a GET
// of one pull request of an installation's repository is answered on it, with secondUsed as its
// used count, and every other call as above.
type rateReadingGitHub struct {
	t                       *testing.T
	mu                      sync.Mutex
	installations           []rateInstallation
	coreReset, graphQLReset int64
	listRefused             bool
	appRefused              bool
	listNamesNoApp          bool
	minted                  int
	tokens                  map[string]int64
	appReads, listings      int
	repositoryListings      map[int64]int
	tokenCalls              map[int64]int
	workflowReads           []string
	secondReset             time.Time
	secondUsed              int
}

// newRateReadingGitHub serves a fake GitHub listing installations, whose counters reset at
// coreReset and graphQLReset unless an installation names its own, and answers its base URL.
func newRateReadingGitHub(t *testing.T, coreReset, graphQLReset time.Time, installations ...rateInstallation) (*rateReadingGitHub, string) {
	t.Helper()
	github := &rateReadingGitHub{
		t: t, installations: installations, coreReset: coreReset.Unix(), graphQLReset: graphQLReset.Unix(),
		tokens: map[string]int64{}, repositoryListings: map[int64]int{}, tokenCalls: map[int64]int{},
	}
	return github, githubtest.Server(t, githubtest.Spec{Handle: github.serve})
}

func TestTheRateReadingSkipsASuspendedInstallationAndLogsItOnce(t *testing.T) {
	start := time.Now()
	fake, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000},
		rateInstallation{id: 7397, owner: "acme", repository: "acme/gadgets", suspended: true, coreLimit: 5000, graphQLLimit: 5000})
	var written logtest.Buffer
	lines := readPasses(t, rateReadingClient(t, base), &written, &steppedClock{at: start, passes: 2})
	if got := installationsOf(lines); !slices.Equal(got, []string{"101", "101"}) {
		t.Errorf("read installations %v, want only installation 101 in both passes", got)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.repositoryListings[7397] != 0 || fake.tokenCalls[7397] != 0 {
		t.Errorf("rate reading asked GitHub about suspended installation 7397")
	}
	var skipped int
	for _, line := range logtest.JSONLines(t, written.String()) {
		if line["msg"] == "dispatch: skipped a suspended GitHub App installation" {
			skipped++
			if line["level"] != "INFO" || fmt.Sprint(line["installation_id"]) != "7397" {
				t.Errorf("skip line = %v, want INFO for installation 7397", line)
			}
		}
	}
	if skipped != 1 {
		t.Errorf("logged %d skips in two passes, want one: %s", skipped, written.String())
	}
}

func TestTheRateReadingLogsAnErrorLineOnEachAllSuspendedPass(t *testing.T) {
	start := time.Now()
	_, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", suspended: true},
		rateInstallation{id: 102, owner: "example", suspended: true})
	var written logtest.Buffer
	lines := readPasses(t, rateReadingClient(t, base), &written, &steppedClock{at: start, passes: 2})
	if len(lines) != 2 {
		t.Fatalf("two passes logged %d rate readings, want one per pass:\n%s", len(lines), written.String())
	}
	for i, line := range lines {
		if line["error"] != "GET /app/installations listed only suspended installations (2 total)" || line["installations"] != float64(2) || line["installation_id"] != "" {
			t.Errorf("pass %d logged %v, want an error naming both listed installations as suspended", i+1, line)
		}
		if _, present := line["core_used"]; present {
			t.Errorf("pass %d logged a core counter without reading an installation: %v", i+1, line)
		}
	}
}

// change changes the installations GitHub lists and answers for, under the fake's lock, for a
// test that changes GitHub between two passes.
func (g *rateReadingGitHub) change(change func([]rateInstallation) []rateInstallation) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.installations = change(g.installations)
}

// listed is the installation id as GitHub lists it now.
func (g *rateReadingGitHub) listed(id int64) (rateInstallation, bool) {
	for _, installation := range g.installations {
		if installation.id == id {
			return installation, true
		}
	}
	return rateInstallation{}, false
}

func (g *rateReadingGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app":
		g.appReads++
		if g.appRefused {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"id":4242,"slug":"example-app","name":"Example App"}`)
		return
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
		g.listings++
		if g.listRefused {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"message":"Service Unavailable"}`)
			return
		}
		listed := []map[string]any{}
		if r.URL.Query().Get("page") == "1" {
			for _, installation := range g.installations {
				entry := map[string]any{
					"id": installation.id, "app_id": 4242, "app_slug": "example-app", "account": map[string]any{"login": installation.owner},
				}
				if installation.suspended {
					entry["suspended_at"] = "2026-11-30T00:00:00Z"
				}
				if g.listNamesNoApp {
					delete(entry, "app_id")
				}
				entry["permissions"] = installation.granted()
				listed = append(listed, entry)
			}
		}
		_ = json.NewEncoder(w).Encode(listed)
		return
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/app/installations/"):
		id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/app/installations/"), 10, 64)
		installation, listed := g.listed(id)
		if err != nil || !listed {
			githubtest.Unexpected(g.t, w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "permissions": installation.granted()})
		return
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		id, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens"), 10, 64)
		installation, listed := g.listed(id)
		if err != nil || !listed {
			githubtest.Unexpected(g.t, w, r)
			return
		}
		if installation.failure == mintRefused {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"message":"This installation has been suspended"}`)
			return
		}
		g.minted++
		token := fmt.Sprintf("ghs_example_%d_%d", id, g.minted)
		g.tokens[token] = id
		w.WriteHeader(http.StatusCreated)
		expires := time.Now().Add(cmpOr(installation.tokenLife, time.Hour)).UTC().Format(time.RFC3339)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": token, "expires_at": expires})
		return
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation"):
		repository := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/installation")
		for _, installation := range g.installations {
			if installation.repository == repository {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": installation.id, "app_slug": "example-app", "account": map[string]any{"login": installation.owner}, "permissions": installation.granted(),
				})
				return
			}
		}
		githubtest.Unexpected(g.t, w, r)
		return
	}
	id, minted := g.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	installation, listed := g.listed(id)
	if !minted || !listed {
		g.t.Errorf("GitHub was asked %s %s with no token of an installation it lists", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	g.tokenCalls[id]++
	secondary := func() {
		githubtest.WriteSecondaryLimit(w, strconv.Itoa(secondaryRetryAfter))
	}
	coreReset, graphQLReset := cmpOr(installation.coreReset, g.coreReset), cmpOr(installation.graphQLReset, g.graphQLReset)
	counter := func(resource string, used, limit int, reset int64) {
		header := w.Header()
		header.Set("X-RateLimit-Resource", resource)
		header.Set("X-RateLimit-Used", strconv.Itoa(used))
		header.Set("X-RateLimit-Limit", strconv.Itoa(limit))
		header.Set("X-RateLimit-Remaining", strconv.Itoa(limit-used))
		header.Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
	}
	path := r.URL.Path
	pull, pullRead := strings.CutPrefix(path, "/repos/"+installation.repository+"/pulls/")
	pullRead = pullRead && pull != "" && !strings.Contains(pull, "/")
	switch {
	case r.Method == http.MethodGet && path == "/installation/repositories" && r.URL.Query().Get("per_page") == "1":
		g.repositoryListings[id]++
		counter(githubrate.Core, cmpOr(installation.listingUsed, installation.coreUsed), installation.coreLimit, coreReset)
		switch installation.failure {
		case listingRefused:
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 101."}`)
		case listingEmpty:
			_, _ = fmt.Fprint(w, `{"total_count":0,"repositories":[]}`)
		case listingUnparsable:
			_, _ = fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"no-owner"}]}`)
		case listingNotJSON:
			_, _ = fmt.Fprint(w, `<html>`)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "repositories": []map[string]any{{"full_name": installation.repository}}})
		}
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/actions/workflows") && r.URL.Query().Get("per_page") == "1":
		g.workflowReads = append(g.workflowReads, path)
		if installation.failure != noCoreCounter {
			counter(githubrate.Core, installation.coreUsed, installation.coreLimit, coreReset)
		}
		if path != "/repos/"+installation.repository+"/actions/workflows" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		if installation.failure == workflowsSecondary {
			secondary()
			return
		}
		_, _ = fmt.Fprint(w, `{"total_count":0,"workflows":[]}`)
	case r.Method == http.MethodGet && path == "/rate_limit":
		counter(githubrate.Core, installation.coreUsed, installation.coreLimit, coreReset)
		switch installation.failure {
		case rateLimitRefused:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"message":"Service Unavailable"}`)
		case rateLimitSecondary:
			secondary()
		case rateLimitMalformed:
			_, _ = fmt.Fprint(w, `{"resources":{}}`)
		default:
			used := cmpOr(installation.rateLimitUsed, installation.coreUsed)
			_ = json.NewEncoder(w).Encode(map[string]any{"resources": map[string]any{
				"core":    map[string]any{"limit": installation.coreLimit, "used": used, "remaining": installation.coreLimit - used, "reset": coreReset},
				"graphql": map[string]any{"limit": installation.graphQLLimit, "used": installation.graphQLUsed, "remaining": installation.graphQLLimit - installation.graphQLUsed, "reset": graphQLReset},
			}})
		}
	case !g.secondReset.IsZero() && r.Method == http.MethodGet && pullRead:
		counter(githubrate.Core, g.secondUsed, installation.coreLimit, g.secondReset.Unix())
		_, _ = fmt.Fprintf(w, `{"number":%s}`, pull)
	case r.Method == http.MethodGet && path == "/repos/"+installation.repository+"/pulls/1":
		counter(githubrate.Core, installation.coreUsed, installation.coreLimit, coreReset)
		_, _ = fmt.Fprint(w, `{"number":1}`)
	case r.Method == http.MethodPost && path == "/graphql":
		counter(githubrate.GraphQL, installation.graphQLUsed, installation.graphQLLimit, graphQLReset)
		_, _ = fmt.Fprint(w, `{"data":{"viewer":{"login":"example-app[bot]"}}}`)
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

// cmpOr is value, or otherwise where value is the zero value.
func cmpOr[T comparable](value, otherwise T) T {
	var zero T
	if value == zero {
		return otherwise
	}
	return value
}

// steppedClock holds the fake that readPasses drives from at. waits records the duration of each
// wait, and passes is the number of passes to run. If set, between runs with the number of the
// pass that ended, before the driver advances the fake for the next pass.
type steppedClock struct {
	mu      sync.Mutex
	fake    *clocktest.Fake
	at      time.Time
	passes  int
	waits   []time.Duration
	between func(pass int)
}

// set moves the clock to at, from any goroutine: a fake GitHub's handler sets it to say how long
// its answer took.
func (c *steppedClock) set(at time.Time) {
	c.clock().Set(at)
}

// clock is the fake the reading runs on, made at at on first use.
func (c *steppedClock) clock() *clocktest.Fake {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fake == nil {
		c.fake = clocktest.New(c.at)
	}
	return c.fake
}

// readPasses runs the rate reading with client on clock until its passes are done, its lines as
// JSON into written, and answers its reading lines (githubrate.Msg).
func readPasses(t *testing.T, client *githubapp.Client, written *logtest.Buffer, c *steppedClock) []map[string]any {
	t.Helper()
	fake := c.clock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		readRates(ctx, client, slog.New(slog.NewJSONHandler(written, nil)), fake, githubrate.BeforeReset)
	}()

	for handled := 0; handled < c.passes; {
		var deadlines []time.Time
		arms := testwait.Until(t, fmt.Sprintf("the rate reading to arm its wait after pass %d", handled+1), func() (int, bool) {
			select {
			case <-done:
				t.Fatalf("the rate reading returned before the driver could handle its wait after pass %d", handled+1)
			default:
			}
			count := fake.Arms()
			if count <= handled {
				return count, false
			}
			deadlines = fake.Armed()
			return count, count == fake.Arms()
		})

		for ; handled < arms; handled++ {
			pass := handled + 1
			// Only the latest arm can still be pending. Earlier waits fired as they were armed.
			if pass < arms || len(deadlines) == 0 {
				c.waits = append(c.waits, 0)
				if pass == c.passes || c.between != nil {
					t.Fatalf("the driver cannot hold the rate reading's zero wait after pass %d", pass)
				}
				continue
			}
			at := deadlines[0]
			c.waits = append(c.waits, at.Sub(fake.Now()))
			if pass == c.passes {
				continue
			}
			if c.between != nil {
				c.between(pass)
			}
			fake.Set(at)
		}
	}
	cancel()
	testwait.Receive(t, "the rate reading to return after cancellation", done)
	return readingLines(t, written)
}

// readingLines is the rate reading's own lines (githubrate.Msg) among the JSON lines of written.
func readingLines(t *testing.T, written *logtest.Buffer) []map[string]any {
	t.Helper()
	lines := logtest.JSONLines(t, written.String())
	readings := lines[:0]
	for _, line := range lines {
		if line["msg"] == githubrate.Msg {
			readings = append(readings, line)
		}
	}
	return readings
}

// installationsOf is the installation ids lines name, in order.
func installationsOf(lines []map[string]any) []string {
	var ids []string
	for _, line := range lines {
		ids = append(ids, fmt.Sprint(line["installation_id"]))
	}
	return ids
}

// The rate reading of Dispatch (the approved plan's K-2, check C9), with a real App client against
// a fake GitHub that lists three installations, writes one JSON line per listed installation at
// each pass through the logger it is handed, and none through the process's own text logger. Each
// line names the App by GitHub's GET /app, the installation and its owner, how many installations
// the list held, the installation's permissions as the list named them (one the client reads none
// of among them), both counters' used count, limit and RFC 3339 reset, and this process's own
// calls on each counter by caller kind: a call another client of the process made with a token it
// minted and tagged api, an untagged GraphQL query counted as other, and the reading's own calls
// as rate_reading, while GET /rate_limit, which costs nothing, counts as none. The second
// installation's token is minted by the reading alone, and the third's mint is refused, so its
// line carries the refusal, its listed permissions and no counter. The core reset GitHub answers
// is 70 s after the reading's first pass, on the reading's own clock, so the second pass is due
// 25 s later by Next's before-reset branch: it runs in the last minute before that reset, and the
// two installations whose counters were read say before_reset. Each pass lists the installations
// afresh, and each installation's repository is listed once and remembered. A last case reads one
// pass over two installations whose resets differ: only the line of the one in the last minute
// before a reset of its own says before_reset.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestRateReadingIsOneJSONLine(t *testing.T) {
	start := time.Now().Truncate(time.Second)
	github, base := newRateReadingGitHub(t, start.Add(70*time.Second), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 120, coreLimit: 5000, graphQLUsed: 40, graphQLLimit: 5000,
			permissions: map[string]string{"contents": "read", "metadata": "read", "checks": "write"}},
		rateInstallation{id: 102, owner: "example-org", repository: "example-org/gadgets", coreUsed: 7, coreLimit: 12500, graphQLUsed: 3, graphQLLimit: 10000,
			permissions: map[string]string{"actions": "read", "metadata": "read"}},
		rateInstallation{id: 103, owner: "example-user", repository: "example-user/tools", failure: mintRefused,
			permissions: map[string]string{"metadata": "read"}},
	)
	var warnings logtest.Buffer
	counter := newDispatchGitHubCounter(&warnings)

	// Another client of the same process, as the API's and the CI reconcile's are, counting into
	// the one Counter: it mints the first installation's token and spends it.
	other := rateReadingClient(t, base, githubapp.WithRateCounter(counter))
	token, err := other.Token(githubrate.WithCaller(t.Context(), "api"), 101)
	if err != nil {
		t.Fatalf("mint installation 101's token: %v", err)
	}
	if _, status, _, err := other.Read(githubrate.WithCaller(t.Context(), "api"), token, "/repos/acme/widgets/pulls/1"); err != nil || status != http.StatusOK {
		t.Fatalf("read a pull request as the API: status %d, %v", status, err)
	}
	if _, status, _, err := other.GraphQL(t.Context(), token, "query { viewer { login } }", nil); err != nil || status != http.StatusOK {
		t.Fatalf("query as no caller: status %d, %v", status, err)
	}
	var warning struct {
		Level        string   `json:"level"`
		Message      string   `json:"msg"`
		Method       string   `json:"method"`
		Path         string   `json:"path"`
		Installation string   `json:"installation"`
		Stack        []string `json:"stack"`
	}
	if err := json.Unmarshal([]byte(warnings.String()), &warning); err != nil {
		t.Fatalf("decode the untagged GitHub warning as one JSON record: %v: %q", err, warnings.String())
	}
	// The fake's URL has a path of its own (githubtest.Serve), which the query's path starts with.
	fake, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse the fake GitHub's URL: %v", err)
	}
	if warning.Level != "WARN" || warning.Message != githubrate.UntaggedMsg || warning.Method != http.MethodPost ||
		warning.Path != fake.Path+"/graphql" || warning.Installation != "101" || len(warning.Stack) == 0 {
		t.Fatalf("untagged GitHub warning did not identify the query at %s/graphql: %+v", fake.Path, warning)
	}

	client := rateReadingClient(t, base, githubapp.WithRateCounter(counter))
	// The process's own logger writes text, as main's does, into the same buffer as the reading's
	// JSON logger: a reading line written through it is a line no JSON decodes.
	var written logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&written, nil))
	clock := &steppedClock{at: start, passes: 2}
	lines := readPasses(t, client, &written, clock)
	if len(lines) != 6 {
		t.Fatalf("the log holds %d lines, want two passes of 3, one for each installation listed:\n%s", len(lines), written.String())
	}
	if want := 70*time.Second - githubrate.BeforeReset; clock.waits[0] != want {
		t.Errorf("the second pass was due %s after the first, want %s: the last minute before the core reset", clock.waits[0], want)
	}
	process, err := os.Hostname()
	if err != nil {
		t.Fatalf("read the host name: %v", err)
	}
	coreReset := time.Unix(github.coreReset, 0).UTC().Format(time.RFC3339)
	graphQLReset := time.Unix(github.graphQLReset, 0).UTC().Format(time.RFC3339)
	wantOwn := []map[int64][2]map[string]int{
		{101: {{"api": 1, rateReadingCaller: 2}, {githubrate.Other: 1}}, 102: {{rateReadingCaller: 2}, {}}},
		{101: {{"api": 1, rateReadingCaller: 3}, {githubrate.Other: 1}}, 102: {{rateReadingCaller: 3}, {}}},
	}
	for index, line := range lines {
		pass, installation := index/3, github.installations[index%3]
		where := fmt.Sprintf("pass %d, installation %d: %v", pass+1, installation.id, line)
		for field, want := range map[string]any{
			"level": "INFO", "msg": githubrate.Msg, "program": "dispatch", "process": process, "project": "",
			"app_id": "4242", "app_slug": "example-app", "owner": installation.owner,
			"installation_id": strconv.FormatInt(installation.id, 10), "installations": float64(3),
			"before_reset": pass == 1 && installation.failure == "",
		} {
			if got, present := line[field]; !present || got != want {
				t.Errorf("%s: %s is %#v (present %t), want %#v", where, field, got, present, want)
			}
		}
		if got, want := fmt.Sprint(line["permissions"]), fmt.Sprint(installation.permissions); got != want {
			t.Errorf("%s: permissions are %s, want the list's %s", where, got, want)
		}
		if installation.failure != "" {
			if cause, _ := line["error"].(string); !strings.Contains(cause, "installation 103") || !strings.Contains(cause, "403") {
				t.Errorf("%s: error is %q, want the refused mint of installation 103", where, cause)
			}
			if _, present := line["core_used"]; present {
				t.Errorf("%s: a failed reading carries a counter", where)
			}
			continue
		}
		if _, present := line["error"]; present {
			t.Errorf("%s: a reading GitHub answered carries an error", where)
		}
		own := wantOwn[pass][installation.id]
		for field, want := range map[string]any{
			"core_used": float64(installation.coreUsed), "core_limit": float64(installation.coreLimit), "core_reset": coreReset,
			"graphql_used": float64(installation.graphQLUsed), "graphql_limit": float64(installation.graphQLLimit), "graphql_reset": graphQLReset,
			"core_own": counts(own[0]), "graphql_own": counts(own[1]),
		} {
			if got := fmt.Sprint(line[field]); got != fmt.Sprint(want) {
				t.Errorf("%s: %s is %s, want %s", where, field, got, fmt.Sprint(want))
			}
		}
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	if github.listings != 2 {
		t.Errorf("GitHub listed the App's installations %d times, want once a pass, 2", github.listings)
	}
	if github.appReads != 0 {
		t.Errorf("GitHub was asked GET /app %d times, want none: the installation list names the App's id and slug", github.appReads)
	}
	for _, id := range []int64{101, 102} {
		if listed := github.repositoryListings[id]; listed != 1 {
			t.Errorf("installation %d's repositories were listed %d times, want once: the first is remembered", id, listed)
		}
	}

	t.Run("one pass over two installations whose resets differ", func(t *testing.T) {
		start := time.Now().Truncate(time.Second)
		_, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(2*time.Hour),
			rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000},
			rateInstallation{id: 102, owner: "example-org", repository: "example-org/gadgets", coreLimit: 5000, graphQLLimit: 5000,
				coreReset: start.Add(40 * time.Second).Unix()},
			rateInstallation{id: 103, owner: "example-user", repository: "example-user/tools", coreLimit: 5000, graphQLLimit: 5000},
		)
		var written logtest.Buffer
		lines := readPasses(t, rateReadingClient(t, base), &written, &steppedClock{at: start, passes: 1})
		got := map[string]any{}
		for _, line := range lines {
			got[fmt.Sprint(line["installation_id"])] = line["before_reset"]
		}
		if want := map[string]any{"101": false, "102": true, "103": false}; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("the pass's lines say before_reset %v, want %v: installation 102's alone, whose core reset is 40 s out", got, want)
		}
	})
}

// The reading in a counter's last minute is taken even when the pass that read the installation
// began outside that minute and ended inside it (the audit's sequence): installation 101 is read
// with 70 s left of its core counter's hour, and installation 102's GraphQL read takes 30 s, so
// the pass ends with 40 s left. The next pass is due at once, reads 101 first, and its line says
// before_reset; the pass after it is the interval away, since that last minute was read.
func TestAPassThatEndsInsideALastMinuteItBeganOutsideReadsItAtOnce(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	github, _ := newRateReadingGitHub(t, start.Add(70*time.Second), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000},
		rateInstallation{id: 102, owner: "example-org", repository: "example-org/gadgets", coreLimit: 5000, graphQLLimit: 5000,
			coreReset: start.Add(time.Hour).Unix()},
	)
	clock := &steppedClock{at: start, passes: 3}
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		github.serve(w, r)
		if r.URL.Path == "/rate_limit" && strings.Contains(r.Header.Get("Authorization"), "ghs_example_102_") && clock.clock().Now().Before(start.Add(30*time.Second)) {
			clock.set(start.Add(30 * time.Second))
		}
	}})
	var written logtest.Buffer
	lines := readPasses(t, rateReadingClient(t, base), &written, clock)
	if clock.waits[0] != 0 {
		t.Errorf("the pass after the one that ended 40 s before 101's reset was due %s later, want at once", clock.waits[0])
	}
	if got := installationsOf(lines); len(got) < 4 || !slices.Equal(got[:4], []string{"101", "102", "101", "102"}) {
		t.Fatalf("the passes read installations %v, want 101 and 102, then 101, in its last minute, first", got)
	}
	if lines[0]["before_reset"] != false || lines[2]["before_reset"] != true || lines[3]["before_reset"] != false {
		t.Errorf("installation 101's lines say before_reset %v then %v, and 102's second %v; want false, true and false",
			lines[0]["before_reset"], lines[2]["before_reset"], lines[3]["before_reset"])
	}
	if clock.waits[1] != 10*time.Minute {
		t.Errorf("the pass after the last-minute one was due %s later, want the interval, 10m0s", clock.waits[1])
	}
}

// The reading waits for each next pass on the clock readRates is handed, and on no other. Its first
// pass runs at once, with the fake standing where the test started it; the next is armed on the
// fake at the instant githubrate.NextWithin chose, 45 s before installation 101's core reset 70 s
// out, and runs only once the fake is moved forward to it. In that pass installation 103's GraphQL
// read takes 25 s, so the pass ends inside the last minute of installation 102's core reset, which
// it read outside that minute: the next pass is due at a time the fake has already reached, and
// runs at once with no wait armed, reading 102 first. The one after it is armed the interval away,
// and ending the reading's context while it waits ends readRates and leaves no wait armed.
func TestTheRateReadingSleepsOnItsClockUntilTheNextPass(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	fake := clocktest.New(start)
	github, _ := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000,
			coreReset: start.Add(70 * time.Second).Unix()},
		rateInstallation{id: 102, owner: "example-org", repository: "example-org/gadgets", coreLimit: 5000, graphQLLimit: 5000,
			coreReset: start.Add(100 * time.Second).Unix()},
		rateInstallation{id: 103, owner: "example-user", repository: "example-user/tools", coreLimit: 5000, graphQLLimit: 5000},
	)
	beforeReset := start.Add(70*time.Second - githubrate.BeforeReset)
	slowReadEnd := beforeReset.Add(25 * time.Second)
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		github.serve(w, r)
		if r.URL.Path == "/rate_limit" && strings.Contains(r.Header.Get("Authorization"), "ghs_example_103_") && fake.Now().Equal(beforeReset) {
			fake.Set(slowReadEnd)
		}
	}})
	var written logtest.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		readRates(ctx, rateReadingClient(t, base), slog.New(slog.NewJSONHandler(&written, nil)), fake, githubrate.BeforeReset)
	}()

	if armed := fake.AwaitArmedAt(t, "the reading's wait for its pass before installation 101's core reset", beforeReset); len(armed) != 1 {
		t.Fatalf("the reading's clock holds %v, want its one wait, for %s", armed, beforeReset)
	}
	if got := installationsOf(readingLines(t, &written)); !slices.Equal(got, []string{"101", "102", "103"}) {
		t.Fatalf("with its clock not moved the reading read installations %v, want its first pass at once, of 101, 102 and 103, and nothing more while its wait is armed", got)
	}

	// Forward from start, where nothing has moved the fake since the test began: a Set would move
	// it back over the handler's move to slowReadEnd were the pass it wakes to run before the move
	// returned.
	fake.Advance(beforeReset.Sub(start))
	next := slowReadEnd.Add(githubrate.Interval)
	if armed := fake.AwaitArmedAt(t, "the reading's wait for its pass the interval after its third", next); len(armed) != 1 {
		t.Fatalf("the reading's clock holds %v, want its one wait, for %s", armed, next)
	}
	if got, want := installationsOf(readingLines(t, &written)), []string{"101", "102", "103", "101", "102", "103", "102", "101", "103"}; !slices.Equal(got, want) {
		t.Fatalf("the reading read installations %v, want %v: the second pass once its clock reached the wait's end, and the third at once, 102 in its last minute first", got, want)
	}
	if now := fake.Now(); !now.Equal(slowReadEnd) {
		t.Fatalf("the reading's clock stands at %s, want %s, where installation 103's slow read left it: the third pass was due at a time already reached and waited nothing", now, slowReadEnd)
	}

	cancel()
	testwait.Receive(t, "readRates to return once its context ended", done)
	if armed := fake.Armed(); len(armed) != 0 {
		t.Errorf("the ended reading left %v armed on its clock, want nothing", armed)
	}
}

// A reset read in its last minute asks for no second reading, though GitHub's next answer names
// it a second later (its measured drift): the first pass reads the core reset 70 s out, the
// before-reset pass reads it at 25 s with its header a second later, and the pass after that is
// the interval away, not at once.
func TestAResetReadInItsLastMinuteThatDriftsASecondSchedulesNoSecondPass(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	github, base := newRateReadingGitHub(t, start.Add(70*time.Second), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000})
	clock := &steppedClock{at: start, passes: 3, between: func(pass int) {
		if pass == 1 {
			github.mu.Lock()
			github.coreReset = start.Add(71 * time.Second).Unix()
			github.mu.Unlock()
		}
	}}
	var written logtest.Buffer
	lines := readPasses(t, rateReadingClient(t, base), &written, clock)
	if want := 70*time.Second - githubrate.BeforeReset; clock.waits[0] != want {
		t.Fatalf("the before-reset pass was due %s after the first, want %s", clock.waits[0], want)
	}
	if len(lines) < 2 || lines[1]["before_reset"] != true || lines[1]["core_reset"] != start.Add(71*time.Second).UTC().Format(time.RFC3339) {
		t.Fatalf("the before-reset pass's line is %v, want before_reset and the drifted reset", lines)
	}
	if clock.waits[1] != 10*time.Minute {
		t.Errorf("the pass after the before-reset one was due %s later, want the interval, 10m0s", clock.waits[1])
	}
}

// A pass that tries an installation inside a counter's last minute and fails to read it has had
// that minute: the next pass is the interval away, not at once, so a refusal there is not asked
// again in a loop until the reset. Rows: the workflows answer names no core counter, and GitHub
// refuses the installation list.
func TestAFailedTryInsideALastMinuteSchedulesNoPassAtOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		apply func(*rateReadingGitHub)
	}{
		{noCoreCounter, func(g *rateReadingGitHub) { g.change(failing(101, noCoreCounter)) }},
		{"the installation list refused", func(g *rateReadingGitHub) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.listRefused = true
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			start := time.Now().Truncate(time.Second)
			github, base := newRateReadingGitHub(t, start.Add(70*time.Second), start.Add(time.Hour),
				rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000})
			clock := &steppedClock{at: start, passes: 3, between: func(pass int) {
				if pass == 1 {
					row.apply(github)
				}
			}}
			var written logtest.Buffer
			lines := readPasses(t, rateReadingClient(t, base), &written, clock)
			if want := 70*time.Second - githubrate.BeforeReset; clock.waits[0] != want {
				t.Fatalf("the before-reset pass was due %s after the first, want %s", clock.waits[0], want)
			}
			if len(lines) < 2 || lines[1]["error"] == nil {
				t.Fatalf("the before-reset pass logged %v, want its failure", lines)
			}
			if clock.waits[1] != 10*time.Minute {
				t.Errorf("after the failed try in the last minute the next pass was due %s later, want the interval, 10m0s", clock.waits[1])
			}
		})
	}
}

// A reading that fails in a counter's last minute is a before_reset line carrying its error: that
// minute was tried and read nothing, which a reader of a day's before_reset lines must see, where a
// false says no reading was tried there. Where the failed reading read no counter, before_reset
// comes from the installation's known resets: the core reset the first pass read 70 s out is 45 s
// out at the before-reset pass, where GitHub refuses the token mint in one row (the first pass's
// token lasts a minute, so the client mints again) and answers the workflows read with no core
// counter in the other. An installation with no known reset whose reading fails says false
// (installation 103 of TestRateReadingIsOneJSONLine).
func TestAFailedReadingInALastMinuteIsABeforeResetErrorLine(t *testing.T) {
	t.Parallel()
	for failure, cause := range map[string]string{
		mintRefused:   "mint a token of installation 101",
		noCoreCounter: "read the core counter",
	} {
		t.Run(failure, func(t *testing.T) {
			start := time.Now().Truncate(time.Second)
			github, base := newRateReadingGitHub(t, start.Add(70*time.Second), start.Add(time.Hour),
				rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000, tokenLife: time.Minute})
			clock := &steppedClock{at: start, passes: 2, between: func(pass int) {
				if pass == 1 {
					github.change(failing(101, failure))
				}
			}}
			var written logtest.Buffer
			lines := readPasses(t, rateReadingClient(t, base), &written, clock)
			if want := 70*time.Second - githubrate.BeforeReset; clock.waits[0] != want {
				t.Fatalf("the before-reset pass was due %s after the first, want %s", clock.waits[0], want)
			}
			if len(lines) != 2 {
				t.Fatalf("the passes logged %d lines, want one each:\n%s", len(lines), written.String())
			}
			if lines[0]["before_reset"] != false || lines[0]["error"] != nil {
				t.Fatalf("the first pass's line is %v, want a reading 70 s before the reset, not before_reset", lines[0])
			}
			if text, _ := lines[1]["error"].(string); !strings.Contains(text, cause) {
				t.Errorf("the before-reset pass's error is %q, want it to name %q", text, cause)
			}
			if lines[1]["before_reset"] != true {
				t.Errorf("the failed reading 45 s before the installation's known core reset says before_reset %v, want true: %v", lines[1]["before_reset"], lines[1])
			}
		})
	}
}

// With no reset in the next ten minutes, the next pass is due ten minutes after the one before:
// the interval the plan fixes, held here to its literal value and not to the constant.
func TestTheNextPassIsDueTenMinutesOutWithNoResetNear(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	_, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000})
	var written logtest.Buffer
	clock := &steppedClock{at: start, passes: 1}
	readPasses(t, rateReadingClient(t, base), &written, clock)
	if clock.waits[0] != 10*time.Minute {
		t.Errorf("the next pass is due %s after the first, want 10m0s", clock.waits[0])
	}
}

// The next pass is due at the earliest reset of any counter of any installation, less the margin
// before it: here the GraphQL counter of the second installation, whose reset is three minutes
// out while every other counter resets in an hour.
func TestAnotherInstallationsGraphQLResetWakesTheReading(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	_, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000},
		rateInstallation{id: 102, owner: "example-org", repository: "example-org/gadgets", coreLimit: 5000, graphQLLimit: 5000,
			graphQLReset: start.Add(3 * time.Minute).Unix()},
	)
	var written logtest.Buffer
	clock := &steppedClock{at: start, passes: 1}
	readPasses(t, rateReadingClient(t, base), &written, clock)
	if want := 3*time.Minute - githubrate.BeforeReset; clock.waits[0] != want {
		t.Errorf("the next pass is due %s after the first, want %s: the last minute before installation 102's GraphQL reset", clock.waits[0], want)
	}
}

// An installation whose reading fails, between two whose readings GitHub answers, logs its line
// with the failure in its place and no counter, and the two around it carry their counters: a
// refused token mint, a workflows answer that names no core counter, a GET /rate_limit GitHub
// refuses, and one whose body holds no GraphQL counter.
func TestAFailedInstallationBetweenTwoGoodOnesLogsItsOwnFailure(t *testing.T) {
	t.Parallel()
	for failure, cause := range map[string][]string{
		mintRefused:        {"mint a token of installation 102", "status 403", "This installation has been suspended"},
		noCoreCounter:      {"read the core counter", "not core"},
		rateLimitRefused:   {"read the GraphQL counter", "GET /rate_limit", "status 503", "Service Unavailable"},
		rateLimitMalformed: {"read the GraphQL counter", "resources.graphql"},
	} {
		t.Run(failure, func(t *testing.T) {
			start := time.Now().Truncate(time.Second)
			_, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
				rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 11, coreLimit: 5000, graphQLUsed: 12, graphQLLimit: 5000},
				rateInstallation{id: 102, owner: "example-org", repository: "example-org/gadgets", coreLimit: 5000, graphQLLimit: 5000, failure: failure},
				rateInstallation{id: 103, owner: "example-user", repository: "example-user/tools", coreUsed: 31, coreLimit: 5000, graphQLUsed: 32, graphQLLimit: 5000},
			)
			var written logtest.Buffer
			lines := readPasses(t, rateReadingClient(t, base), &written, &steppedClock{at: start, passes: 1})
			if got := installationsOf(lines); !slices.Equal(got, []string{"101", "102", "103"}) {
				t.Fatalf("the pass logged installations %v, want 101, 102 and 103:\n%s", got, written.String())
			}
			failed := lines[1]
			for _, part := range cause {
				if text, _ := failed["error"].(string); !strings.Contains(text, part) {
					t.Errorf("installation 102's error is %q, want it to name %q", text, part)
				}
			}
			if _, present := failed["core_used"]; present {
				t.Errorf("installation 102's failed reading carries a counter: %v", failed)
			}
			for index, want := range map[int][2]float64{0: {11, 12}, 2: {31, 32}} {
				line := lines[index]
				if _, present := line["error"]; present || line["core_used"] != want[0] || line["graphql_used"] != want[1] {
					t.Errorf("installation %v's reading is %v, want core %v and GraphQL %v and no error", line["installation_id"], line, want[0], want[1])
				}
			}
		})
	}
}

// A pass that reads nothing of a counter keeps the reset it read before, so the reading before a
// reset it already knows of is still taken. The counter that resets eleven and a half minutes
// after the start is read at the first pass, and at the second, ten minutes in, a workflows answer
// with no core counter, a refused GET /rate_limit, or a refused list of the installations reads
// nothing of it: the pass after is still due 45 s before that reset, where the other counter's
// reset, two hours out, would leave it the interval away. (A refused token mint is no row here:
// the client keeps the token it minted at the first pass for its hour.) An installation no longer
// listed takes its resets with it: the next pass is ten minutes out again.
func TestAReadingThatFailsKeepsItsInstallationsKnownResets(t *testing.T) {
	t.Parallel()
	const soon = 11*time.Minute + 30*time.Second
	for _, row := range []struct {
		name          string
		core, graphQL time.Duration
		apply         func(*rateReadingGitHub)
		want          time.Duration
	}{
		{noCoreCounter, soon, 2 * time.Hour, func(g *rateReadingGitHub) { g.change(failing(101, noCoreCounter)) }, 45 * time.Second},
		{rateLimitRefused, 2 * time.Hour, soon, func(g *rateReadingGitHub) { g.change(failing(101, rateLimitRefused)) }, 45 * time.Second},
		{"the installation list refused", soon, 2 * time.Hour, func(g *rateReadingGitHub) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.listRefused = true
		}, 45 * time.Second},
		{"the installation no longer listed", soon, 2 * time.Hour, func(g *rateReadingGitHub) {
			g.change(func([]rateInstallation) []rateInstallation {
				return []rateInstallation{{id: 102, owner: "example-org", repository: "example-org/gadgets", coreLimit: 5000, graphQLLimit: 5000,
					coreReset: time.Now().Add(time.Hour).Unix()}}
			})
		}, 10 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			start := time.Now().Truncate(time.Second)
			github, base := newRateReadingGitHub(t, start.Add(row.core), start.Add(row.graphQL),
				rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000})
			var written logtest.Buffer
			clock := &steppedClock{at: start, passes: 2, between: func(int) { row.apply(github) }}
			readPasses(t, rateReadingClient(t, base), &written, clock)
			if clock.waits[0] != 10*time.Minute {
				t.Fatalf("the second pass was due %s after the first, want the interval", clock.waits[0])
			}
			if clock.waits[1] != row.want {
				t.Errorf("after the failed pass the next is due %s later, want %s:\n%s", clock.waits[1], row.want, written.String())
			}
		})
	}
}

// failing sets installation id's failure.
func failing(id int64, failure string) func([]rateInstallation) []rateInstallation {
	return func(installations []rateInstallation) []rateInstallation {
		for index := range installations {
			if installations[index].id == id {
				installations[index].failure = failure
			}
		}
		return installations
	}
}

// A pass reads the installations in their last minute before a reset first, so the reading that
// must land before a reset is not kept behind the others; every installation is still read, one
// line each.
func TestTheInstallationsInTheirLastMinuteAreReadFirst(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	_, base := newRateReadingGitHub(t, start.Add(20*time.Minute), start.Add(2*time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000},
		rateInstallation{id: 102, owner: "example-org", repository: "example-org/gadgets", coreLimit: 5000, graphQLLimit: 5000,
			coreReset: start.Add(70 * time.Second).Unix()},
	)
	var written logtest.Buffer
	lines := readPasses(t, rateReadingClient(t, base), &written, &steppedClock{at: start, passes: 2})
	if got := installationsOf(lines); !slices.Equal(got, []string{"101", "102", "102", "101"}) {
		t.Fatalf("the passes read installations %v, want 101 and 102, then 102, in its last minute, before 101", got)
	}
	if lines[2]["before_reset"] != true || lines[3]["before_reset"] != false {
		t.Errorf("the second pass's lines say before_reset %v and %v, want installation 102's alone", lines[2]["before_reset"], lines[3]["before_reset"])
	}
}

// The core counter is the one the workflows read's headers name, never the repository listing's
// or GET /rate_limit's body's, which here each name another used count. Where the listing gives
// no repository to read, though GitHub answered it (a refusal, no repository, a name with no
// owner, a body that is no JSON), the counter is the one the listing's own headers name, and the
// reading carries it and no error.
func TestTheCoreCounterIsTheWorkflowsReadsOrTheListingsWithNoRepository(t *testing.T) {
	t.Parallel()
	for failure, want := range map[string]float64{
		"":                22,
		listingRefused:    11,
		listingEmpty:      11,
		listingUnparsable: 11,
		listingNotJSON:    11,
	} {
		t.Run(cmpOr(failure, "a repository listed"), func(t *testing.T) {
			start := time.Now().Truncate(time.Second)
			github, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
				rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000,
					listingUsed: 11, coreUsed: 22, rateLimitUsed: 33, failure: failure})
			var written logtest.Buffer
			lines := readPasses(t, rateReadingClient(t, base), &written, &steppedClock{at: start, passes: 1})
			if len(lines) != 1 {
				t.Fatalf("the pass logged %d lines, want 1:\n%s", len(lines), written.String())
			}
			if _, present := lines[0]["error"]; present || lines[0]["core_used"] != want {
				t.Errorf("the reading is %v, want core_used %v and no error", lines[0], want)
			}
			github.mu.Lock()
			defer github.mu.Unlock()
			if read := len(github.workflowReads); (failure == "") != (read == 1) {
				t.Errorf("the workflows were read %d times, want once with a repository listed and never without", read)
			}
		})
	}
}

// Each pass reads the list GitHub answers then: an installation added since is read and its
// repository listed, one removed is no longer read. A remembered repository that GitHub answers
// 404 still gives the counter its answer names, and is listed again at the next pass, which reads
// the repository GitHub lists first by then.
func TestAListThatChangesAndARepositoryThatWentAreReadAgain(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	github, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 11, coreLimit: 5000, graphQLLimit: 5000},
		rateInstallation{id: 102, owner: "example-org", repository: "example-org/gadgets", coreUsed: 21, coreLimit: 5000, graphQLLimit: 5000},
	)
	clock := &steppedClock{at: start, passes: 3, between: func(pass int) {
		if pass != 1 {
			return
		}
		github.change(func(installations []rateInstallation) []rateInstallation {
			first := installations[0]
			first.repository = "acme/tools"
			return []rateInstallation{first, {id: 103, owner: "example-user", repository: "example-user/tools", coreUsed: 31, coreLimit: 5000, graphQLLimit: 5000}}
		})
	}}
	var written logtest.Buffer
	lines := readPasses(t, rateReadingClient(t, base), &written, clock)
	if got := installationsOf(lines); !slices.Equal(got, []string{"101", "102", "101", "103", "101", "103"}) {
		t.Fatalf("the passes read installations %v, want 101 and 102, then 101 and 103 twice", got)
	}
	for index, line := range lines {
		if _, present := line["error"]; present || line["installations"] != float64(2) {
			t.Errorf("line %d is %v, want a reading of two installations listed and no error", index, line)
		}
	}
	if lines[2]["core_used"] != float64(11) {
		t.Errorf("the reading of the repository GitHub answered 404 is %v, want the counter that answer named", lines[2])
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	if want := map[int64]int{101: 2, 102: 1, 103: 1}; !maps.Equal(github.repositoryListings, want) {
		t.Errorf("the repositories were listed %v times, want %v", github.repositoryListings, want)
	}
	var first []string
	for _, read := range github.workflowReads {
		if strings.HasPrefix(read, "/repos/acme/") {
			first = append(first, read)
		}
	}
	if want := []string{"/repos/acme/widgets/actions/workflows", "/repos/acme/widgets/actions/workflows", "/repos/acme/tools/actions/workflows"}; !slices.Equal(first, want) {
		t.Errorf("installation 101's workflows were read at %v, want %v", first, want)
	}
}

// A refused GraphQL read omits both counters from the error line, but a core reset already read
// still schedules the last-minute pass and labels the installation's own last-minute reading. A
// core reset 70 s out is due for Next; one 50 s out was read in its last minute, so it is not.
func TestARateReadingKeepsTheResetOfACounterReadBeforeAnotherReadFails(t *testing.T) {
	t.Parallel()
	for _, until := range []time.Duration{50 * time.Second, 70 * time.Second} {
		t.Run(until.String(), func(t *testing.T) {
			start := time.Now().Truncate(time.Second)
			reset := start.Add(until)
			_, base := newRateReadingGitHub(t, reset, time.Time{},
				rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, failure: rateLimitRefused})
			var written logtest.Buffer
			reading := newRateReading(rateReadingClient(t, base), slog.New(slog.NewJSONHandler(&written, nil)), "", (&steppedClock{at: start}).clock(), githubrate.BeforeReset)
			resets := reading.pass(t.Context())
			if want := []time.Time{reset}; until == 50*time.Second {
				if len(resets) != 0 {
					t.Errorf("the partial reading left resets %v due, want none: the core reset was read in its last minute", resets)
				}
			} else if !slices.EqualFunc(resets, want, time.Time.Equal) {
				t.Errorf("the partial reading left resets %v due, want the core reset %v alone", resets, reset)
			}
			lines := logtest.JSONLines(t, written.String())
			if len(lines) != 1 || lines[0]["error"] == nil {
				t.Fatalf("the partial reading logged %v, want one error line", lines)
			}
			if _, present := lines[0]["core_used"]; present {
				t.Errorf("the failed reading carries a counter: %v", lines[0])
			}
			if got, want := lines[0]["before_reset"], until == 50*time.Second; got != want {
				t.Errorf("before_reset = %v, want %t for the installation's own reset", got, want)
			}
		})
	}
}

// A core answer can belong to the hour that ended while the GraphQL read was in flight. Its
// own calls must not be taken from the new hour, or from Own's empty expired window.
func TestARateReadingRefusesACounterWhoseResetPassedBeforeTheOwnSnapshot(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	_, base := newRateReadingGitHub(t, start.Add(-time.Second), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000})
	var written logtest.Buffer
	reading := newRateReading(rateReadingClient(t, base, githubapp.WithRateCounter(githubrate.NewCounter())),
		slog.New(slog.NewJSONHandler(&written, nil)), "", (&steppedClock{at: start}).clock(), githubrate.BeforeReset)
	reading.pass(t.Context())
	lines := logtest.JSONLines(t, written.String())
	if len(lines) != 1 {
		t.Fatalf("logged %v, want one error line", lines)
	}
	if cause, _ := lines[0]["error"].(string); !strings.Contains(cause, "reset") {
		t.Errorf("the elapsed reset was reported as %v, want an error naming the reset", lines[0])
	}
	if _, present := lines[0]["core_own"]; present {
		t.Errorf("the old core reading carries a current own-call snapshot: %v", lines[0])
	}
}

// A listed installation's slug is the App's current one, which the list names at every pass, and
// not the slug GET /app named when the reading first read it.
func TestARateReadingUsesTheListedAppsCurrentSlug(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	github, _ := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000})
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/installations" {
			_, _ = fmt.Fprint(w, `[{"id":101,"app_slug":"renamed-app","account":{"login":"acme"},"permissions":{"metadata":"read"}}]`)
			return
		}
		github.serve(w, r)
	}})
	var written logtest.Buffer
	reading := newRateReading(rateReadingClient(t, base), slog.New(slog.NewJSONHandler(&written, nil)), "", (&steppedClock{at: start}).clock(), githubrate.BeforeReset)
	reading.appID, reading.appSlug = "4242", "example-app"
	reading.pass(t.Context())
	lines := logtest.JSONLines(t, written.String())
	if len(lines) != 1 || lines[0]["app_slug"] != "renamed-app" || lines[0]["error"] != nil {
		t.Errorf("the reading after the App was renamed is %v, want its freshly listed slug", lines)
	}
}

// A line takes the App's id and slug from the installation list, which names both for each
// installation, so a GET /app GitHub refuses fails no reading: every line still carries its
// counters and the list's App. GET /app is read only where the list names no App id, once, and
// remembered.
func TestARateReadingTakesTheAppFromTheInstallationList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                       string
		appRefused, listNamesNoApp bool
		appID                      string
		appReads                   int
	}{
		{"GET /app refused, the list naming the App", true, false, "4242", 2},
		{"the list naming no App id", false, true, "4242", 1},
		{"GET /app refused, the list naming no App id", true, true, "", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			start := time.Now().Truncate(time.Second)
			github, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
				rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 11, coreLimit: 5000, graphQLUsed: 12, graphQLLimit: 5000})
			github.appRefused, github.listNamesNoApp = row.appRefused, row.listNamesNoApp
			var written logtest.Buffer
			lines := readPasses(t, rateReadingClient(t, base), &written, &steppedClock{at: start, passes: 2})
			if len(lines) != 2 {
				t.Fatalf("the passes logged %d lines, want 2:\n%s", len(lines), written.String())
			}
			for _, line := range lines {
				if _, failed := line["error"]; failed || line["core_used"] != float64(11) || line["graphql_used"] != float64(12) {
					t.Errorf("the line is %v, want both counters and no error", line)
				}
				if line["app_id"] != row.appID || line["app_slug"] != "example-app" {
					t.Errorf("the line names App %v %v, want %q example-app", line["app_id"], line["app_slug"], row.appID)
				}
			}
			github.mu.Lock()
			defer github.mu.Unlock()
			if want := map[bool]int{true: row.appReads, false: 0}[row.listNamesNoApp]; github.appReads != want {
				t.Errorf("GitHub was asked GET /app %d times, want %d", github.appReads, want)
			}
		})
	}
}

// A secondary limit GitHub answers an installation's token with holds that installation's
// reading in this process until it ends: GitHub answers installation 101's GET /rate_limit with a
// secondary limit at the first pass, the before-reset pass 25 s later, inside the 90 s GitHub
// asked for, sends 101 nothing and writes its line with an error naming the limit and its end,
// while installation 102 is read, and the pass after the limit ended reads 101 again. A secondary
// limit answered to the workflows read stops the same pass's GET /rate_limit too.
func TestASecondaryLimitHoldsItsInstallationsReadingUntilItEnds(t *testing.T) {
	t.Parallel()
	t.Run("across passes", func(t *testing.T) {
		start := time.Now().Truncate(time.Second)
		github, base := newRateReadingGitHub(t, start.Add(70*time.Second), start.Add(time.Hour),
			rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 11, coreLimit: 5000, graphQLLimit: 5000, failure: rateLimitSecondary},
			rateInstallation{id: 102, owner: "example-org", repository: "example-org/gadgets", coreUsed: 21, coreLimit: 5000, graphQLLimit: 5000,
				coreReset: start.Add(time.Hour).Unix()},
		)
		calls := []int{}
		clock := &steppedClock{at: start, passes: 3, between: func(pass int) {
			github.mu.Lock()
			calls = append(calls, github.tokenCalls[101])
			if pass == 2 {
				// The third pass is in the core counter's next hour.
				github.coreReset = start.Add(2 * time.Hour).Unix()
			}
			github.mu.Unlock()
			if pass == 1 {
				github.change(failing(101, ""))
			}
		}}
		var written logtest.Buffer
		lines := readPasses(t, rateReadingClient(t, base, githubapp.WithRateCounter(githubrate.NewCounterWithClock(clock.clock().Now))), &written, clock)
		if want := 70*time.Second - githubrate.BeforeReset; clock.waits[0] != want {
			t.Fatalf("the second pass was due %s after the first, want %s", clock.waits[0], want)
		}
		if got := installationsOf(lines); !slices.Equal(got, []string{"101", "102", "101", "102", "101", "102"}) {
			t.Fatalf("the passes logged installations %v, want 101 and 102 at each of three", got)
		}
		if cause, _ := lines[0]["error"].(string); !strings.Contains(cause, "403") {
			t.Errorf("the first pass's line of 101 is %v, want GitHub's secondary limit as its error", lines[0])
		}
		if len(calls) != 2 || calls[1] != calls[0] {
			t.Errorf("installation 101's token calls after each pass were %v, want none in the second pass", calls)
		}
		held, _ := lines[2]["error"].(string)
		if !strings.Contains(held, "secondary rate limit") || !strings.Contains(held, "installation 101") || !strings.Contains(held, "until 20") {
			t.Errorf("the second pass's line of 101 has error %q, want the secondary limit and its end", held)
		}
		if _, present := lines[2]["core_used"]; present {
			t.Errorf("the held line carries a counter: %v", lines[2])
		}
		if _, failed := lines[3]["error"]; failed {
			t.Errorf("installation 102's line in the second pass is %v, want a reading: the limit is 101's alone", lines[3])
		}
		if _, failed := lines[4]["error"]; failed || lines[4]["core_used"] != float64(11) {
			t.Errorf("the third pass's line of 101, after the limit ended, is %v, want a reading", lines[4])
		}
	})
	t.Run("within a pass", func(t *testing.T) {
		start := time.Now().Truncate(time.Second)
		github, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
			rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000, failure: workflowsSecondary})
		var written logtest.Buffer
		client := rateReadingClient(t, base, githubapp.WithRateCounter(githubrate.NewCounterWithClock(func() time.Time { return start })))
		lines := readPasses(t, client, &written, &steppedClock{at: start, passes: 1})
		if cause, _ := lines[0]["error"].(string); len(lines) != 1 || !strings.Contains(cause, "secondary rate limit") {
			t.Errorf("the pass logged %v, want one line whose error names the secondary limit", lines)
		}
		if got, want := client.SecondaryUntil(101), start.Add(secondaryRetryAfter*time.Second); !got.Equal(want) {
			t.Errorf("installation 101 is held until %s, want GitHub's Retry-After ending at %s", got, want)
		}
		github.mu.Lock()
		defer github.mu.Unlock()
		if github.tokenCalls[101] != 2 {
			t.Errorf("installation 101's token made %d calls, want 2, the listing and the workflows read: GET /rate_limit is held", github.tokenCalls[101])
		}
	})
}

// counts is want as the JSON object a line carries it as: each count a number.
func counts(want map[string]int) map[string]any {
	decoded := map[string]any{}
	for kind, count := range want {
		decoded[kind] = float64(count)
	}
	return decoded
}

// rateReadingAppPEM shares one test signing key without sharing any App client's state.
var rateReadingAppPEM = sync.OnceValue(func() string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(fmt.Errorf("generate rate reading App key: %w", err))
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
})

// rateReadingClient is an App client against the fake GitHub at base, built with options.
func rateReadingClient(t *testing.T, base string, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.rate-reading", PEM: rateReadingAppPEM()}, base, options...)
	if err != nil {
		t.Fatalf("build the App client: %v", err)
	}
	return client
}

// A pass that has no installation to read logs one line saying why, so no pass is silent: a list
// GitHub refuses, with GitHub's status and message, and a list that holds no installation. Either
// line names the App and carries no counter.
func TestARateReadingPassWithNoInstallationToReadLogsOneErrorLine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		want   []string
		status int
		body   string
	}{
		{"a refused list", []string{"list the App's installations", "status 503", "Service Unavailable"}, http.StatusServiceUnavailable, `{"message":"Service Unavailable"}`},
		{"an empty list", []string{"listed no installation"}, http.StatusOK, `[]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/app":
					_, _ = fmt.Fprint(w, `{"id":4242,"slug":"example-app"}`)
				case "/app/installations":
					w.WriteHeader(row.status)
					_, _ = fmt.Fprint(w, row.body)
				default:
					githubtest.Unexpected(t, w, r)
				}
			}})
			client := rateReadingClient(t, base, githubapp.WithRateCounter(githubrate.NewCounter()))
			var written logtest.Buffer
			lines := readPasses(t, client, &written, &steppedClock{at: time.Now(), passes: 1})
			if len(lines) != 1 {
				t.Fatalf("the pass logged %d lines, want 1:\n%s", len(lines), written.String())
			}
			line := lines[0]
			for _, part := range row.want {
				if cause, _ := line["error"].(string); !strings.Contains(cause, part) {
					t.Errorf("error is %q, want it to say %q", cause, part)
				}
			}
			if line["msg"] != githubrate.Msg || line["app_slug"] != "example-app" || line["installations"] != float64(0) || line["installation_id"] != "" {
				t.Errorf("the line is %v, want %s naming the App, no installation and installations 0", line, githubrate.Msg)
			}
			if _, present := line["core_used"]; present {
				t.Errorf("a pass with no installation read carries a counter: %v", line)
			}
		})
	}
}

// A refused list writes one error line for each installation the reading holds, with its owner,
// its id, the permissions and the count the App's last answered list gave, suspended installations
// included as on that list's own lines, so an owner whose list fails has a line for that hour, and
// R10 reads it as UNKNOWN rather than finding no line at all. The second pass's list is refused:
// installation 101, in its core counter's last minute, and 102 each get their line, and 101's says
// before_reset; 103, suspended, gets none, and both lines count it among the 3 the last list held.
// The daemon's reading does the same (TestRateReadingWritesALineForEachHeldInstallationOfARefusedList).
func TestARefusedListWritesALineForEachHeldInstallation(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	github, base := newRateReadingGitHub(t, start.Add(70*time.Second), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 11, coreLimit: 5000, graphQLLimit: 5000,
			permissions: map[string]string{"contents": "read", "metadata": "read"}},
		rateInstallation{id: 102, owner: "example-org", repository: "example-org/gadgets", coreUsed: 21, coreLimit: 5000, graphQLLimit: 5000,
			coreReset: start.Add(time.Hour).Unix(), permissions: map[string]string{"metadata": "read"}},
		rateInstallation{id: 103, owner: "acme", repository: "acme/gizmos", suspended: true, coreLimit: 5000, graphQLLimit: 5000},
	)
	clock := &steppedClock{at: start, passes: 2, between: func(int) {
		github.mu.Lock()
		defer github.mu.Unlock()
		github.listRefused = true
	}}
	var written logtest.Buffer

	lines := readPasses(t, rateReadingClient(t, base), &written, clock)

	if got := installationsOf(lines); !slices.Equal(got, []string{"101", "102", "101", "102"}) {
		t.Fatalf("the passes logged installations %v, want 101 and 102 at each of two:\n%s", got, written.String())
	}
	for n, want := range []struct {
		owner       string
		permissions map[string]any
		beforeReset bool
	}{
		{"acme", map[string]any{"contents": "read", "metadata": "read"}, true},
		{"example-org", map[string]any{"metadata": "read"}, false},
	} {
		line := lines[2+n]
		cause, _ := line["error"].(string)
		if !strings.Contains(cause, "list the App's installations") {
			t.Errorf("the refused pass's line of %s has error %q, want the refused list", want.owner, cause)
		}
		if line["owner"] != want.owner || line["installations"] != float64(3) || line["before_reset"] != want.beforeReset {
			t.Errorf("the refused pass's line is %v, want owner %s, installations 3 and before_reset %t", line, want.owner, want.beforeReset)
		}
		if got, _ := line["permissions"].(map[string]any); !maps.Equal(got, want.permissions) {
			t.Errorf("%s's permissions are %v, want the last list's %v", want.owner, got, want.permissions)
		}
		if _, present := line["core_used"]; present {
			t.Errorf("the refused pass's line carries a counter: %v", line)
		}
	}
}

// An installation that spent its core budget is the one whose reading before the reset matters
// most, and it is the one the shared ledger holds (github_rate_limits) for that REST primary limit:
// every read under the installation's scope fails there with no request sent. The reading is sent
// past that hold, and takes the counter from GitHub's refusal, which names it as any answer does:
// the line carries the core counter at its limit and the GraphQL counter, and no error. GitHub
// refuses the workflows read in one row, and in the other the listing of the installation's
// repositories before it, where there is no repository to read the counter on and the refusal
// names it instead.
func TestARateReadingOfAnInstallationTheSharedLimitHoldsCarriesTheCounterGitHubAnswered(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refused string
	}{
		{"the workflows read refused", "/repos/acme/widgets/actions/workflows"},
		{"the repository listing refused", "/installation/repositories"},
	} {
		t.Run(row.name, func(t *testing.T) {
			reset := time.Now().Add(20 * time.Minute).Unix()
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/app":
					_, _ = fmt.Fprint(w, `{"id":4242,"slug":"example-app"}`)
					return
				case r.URL.Path == "/app/installations":
					listed := `[]`
					if r.URL.Query().Get("page") == "1" {
						listed = `[{"id":101,"app_slug":"example-app","account":{"login":"acme"},"permissions":{"metadata":"read"}}]`
					}
					_, _ = fmt.Fprint(w, listed)
					return
				case r.URL.Path == "/app/installations/101/access_tokens":
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_example_101", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
					return
				}
				header := w.Header()
				header.Set("X-RateLimit-Resource", githubrate.Core)
				header.Set("X-RateLimit-Used", "5000")
				header.Set("X-RateLimit-Limit", "5000")
				header.Set("X-RateLimit-Remaining", "0")
				header.Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
				switch r.URL.Path {
				case row.refused:
					w.WriteHeader(http.StatusForbidden)
					_, _ = fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 101."}`)
				case "/installation/repositories":
					_, _ = fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"acme/widgets"}]}`)
				case "/rate_limit":
					_ = json.NewEncoder(w).Encode(map[string]any{"resources": map[string]any{
						"graphql": map[string]any{"limit": 5000, "used": 12, "remaining": 4988, "reset": reset},
					}})
				default:
					githubtest.Unexpected(t, w, r)
				}
			}})
			held := heldInstallation{scope: githubapp.InstallationScope(101)}
			client := rateReadingClient(t, base, githubapp.WithLimits(held), githubapp.WithRateCounter(githubrate.NewCounter()))
			var written logtest.Buffer
			lines := readPasses(t, client, &written, &steppedClock{at: time.Now(), passes: 1})
			if len(lines) != 1 {
				t.Fatalf("the pass logged %d lines, want 1:\n%s", len(lines), written.String())
			}
			line := lines[0]
			if cause, present := line["error"]; present {
				t.Errorf("the reading of an installation the shared limit holds is an error: %v", cause)
			}
			for field, want := range map[string]any{
				"installation_id": "101", "core_used": float64(5000), "core_limit": float64(5000),
				"core_reset": time.Unix(reset, 0).UTC().Format(time.RFC3339), "graphql_used": float64(12), "graphql_limit": float64(5000),
			} {
				if line[field] != want {
					t.Errorf("%s is %#v, want %#v: %v", field, line[field], want, line)
				}
			}
		})
	}
}

// A hold the shared ledger records on every transport of an installation, a secondary limit
// another process met or a limit whose kind no reader can tell, holds that installation's reading
// as a secondary limit this process met does (TestASecondaryLimitHoldsItsInstallationsReadingUntilItEnds):
// GitHub asks a client to send nothing while a secondary limit holds, and warns that it may ban an
// integration that goes on. The pass sends the installation's token nothing and writes the
// installation's line with the hold as its error, while installation 102, which the ledger does
// not hold, is read. A hold of the REST calls alone, a primary limit, is read past
// (TestARateReadingOfAnInstallationTheSharedLimitHoldsCarriesTheCounterGitHubAnswered).
func TestALedgerHoldOfEveryTransportHoldsItsInstallationsReading(t *testing.T) {
	t.Parallel()
	start := time.Now()
	github, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 11, coreLimit: 5000, graphQLLimit: 5000},
		rateInstallation{id: 102, owner: "example-org", repository: "example-org/gadgets", coreUsed: 21, coreLimit: 5000, graphQLLimit: 5000})
	held := heldInstallation{scope: githubapp.InstallationScope(101), everyTransport: true}
	client := rateReadingClient(t, base, githubapp.WithLimits(held), githubapp.WithRateCounter(githubrate.NewCounter()))
	var written logtest.Buffer
	lines := readPasses(t, client, &written, &steppedClock{at: start, passes: 1})
	if got := installationsOf(lines); !slices.Equal(got, []string{"101", "102"}) {
		t.Fatalf("the pass logged installations %v, want 101 and 102:\n%s", got, written.String())
	}
	if cause, _ := lines[0]["error"].(string); !strings.Contains(cause, "rate limit on installation:101") || !strings.Contains(cause, "not sent") {
		t.Errorf("installation 101's line has error %q, want the ledger's hold of installation:101, with nothing sent", cause)
	}
	if _, present := lines[0]["core_used"]; present {
		t.Errorf("the held line carries a counter: %v", lines[0])
	}
	if _, failed := lines[1]["error"]; failed || lines[1]["core_used"] != float64(21) {
		t.Errorf("installation 102's line is %v, want a reading: the hold is 101's alone", lines[1])
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	if github.tokenCalls[101] != 0 {
		t.Errorf("installation 101's token made %d calls inside the ledger's hold, want none", github.tokenCalls[101])
	}
}

// heldInstallation is the shared ledger of GitHub's rate limits (githubapp.Limits) with a limit
// in force on scope for the next half hour and on no other scope, and that records nothing. The
// limit holds REST calls alone, as a REST call's primary limit does, or every transport where
// everyTransport is set.
type heldInstallation struct {
	scope          string
	everyTransport bool
}

// Held answers a limit on h.scope, in force for the next half hour, and none on
// any other scope. Its Recorded is zero: a Limit's record time is the store's alone to set.
func (h heldInstallation) Held(_ context.Context, scope string) ([]limitstate.Limit, error) {
	if scope != h.scope {
		return nil, nil
	}
	return []limitstate.Limit{{Scope: h.scope, Until: time.Now().Add(30 * time.Minute), Wait: 30 * time.Minute}}, nil
}

func (h heldInstallation) InForce(_ context.Context, scopes ...string) (limitstate.Limit, bool, error) {
	for _, scope := range scopes {
		if scope == h.scope {
			return limitstate.Limit{Scope: scope, Until: time.Now().Add(30 * time.Minute), Wait: 30 * time.Minute}, true, nil
		}
	}
	return limitstate.Limit{}, false, nil
}

func (h heldInstallation) SharedInForce(ctx context.Context, scopes ...string) (limitstate.Limit, bool, error) {
	if !h.everyTransport {
		return limitstate.Limit{}, false, nil
	}
	return h.InForce(ctx, scopes...)
}

func (h heldInstallation) Record(context.Context, string, time.Duration) (limitstate.Limit, error) {
	return limitstate.Limit{}, nil
}

func (h heldInstallation) RecordRESTPrimary(context.Context, string, time.Duration) (limitstate.Limit, error) {
	return limitstate.Limit{}, nil
}

func (h heldInstallation) Strike(context.Context, string, time.Duration) (limitstate.Limit, error) {
	return limitstate.Limit{}, nil
}

// The rate reading as the real envoy-dispatch binary runs it: main starts it with the App's key,
// writes its lines to stderr as JSON among the process's text lines, and every GitHub client of
// the process that calls with an installation token counts on the one Counter under the caller
// kind of the code path that called. A loopback GitHub with one installation answers every call
// an installation token makes with its counters. Its core reset is 62 s after the reading's
// first core read. With a 60 s lead, the next pass is due soon and its core read waits until
// the architecture import, the delivery reconcile, the CI reconcile, the API and both delivery
// intakes have read GitHub with a token. The test saves delivery settings through the API,
// which checks access to the deploy repository, and reads through the GitHub proxy. It also
// publishes a merged pull request for the GitHub intake to fetch and a job event for a tracked
// deploy run for the job intake to list jobs. The reading at
// start counts no call of the intakes, and the reading before the reset counts every one of their
// reads as webhook_intake, the settings save's as api's one call and the proxy's read as proxy's
// one, the reading's own among the rest, and no call as other. Each caller's own kind, one row a
// caller, is TestEveryGitHubCallerCountsUnderItsOwnKind's.
func TestTheServersRateReadingCountsEachCallerUnderItsKind(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCIReconcileHead(t, database)
	seedDeliverySettings(t, database)
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	if err := delivery.UpsertRun(t.Context(), database.Pool, delivery.DeliveryRun{
		Repo: "acme/deploy", RunID: 9001, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "sha9001",
		HeadCommitAt: started.Add(-time.Minute), StartedAt: started, URL: "https://github.com/acme/deploy/actions/runs/9001",
	}); err != nil {
		t.Fatalf("seed the running deploy run the job intake tracks: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('ARCH', 'ARCH', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('ARCH', 'acme/arch', 'main', 1, '{"kind":"session","id":"test"}');
	`); err != nil {
		t.Fatalf("seed the architecture source: %v", err)
	}
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	releaseCoreRead := make(chan struct{})
	fake := &serverRateGitHub{
		graphQLReset:    time.Now().Add(time.Hour).Unix(),
		coreResetReady:  make(chan struct{}),
		releaseCoreRead: releaseCoreRead,
	}
	github := githubtest.Serve(t, githubtest.Spec{Handle: fake.serve})

	env := githubAppEnv(t, github.URL)
	env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "1s"
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	env["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"] = "1"
	env["DISPATCH_TEST_RATE_READING_BEFORE_RESET"] = "60s"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	process.waitHealthy(t)
	process.call(t, http.MethodPut, "/api/v1/settings/delivery", `{"deploy_repo":"acme/deploy",
		"deploy_workflow_path":".github/workflows/deploy.yaml","pr_checks_workflow_path":".github/workflows/pr.yaml",
		"production_job_names":["production"],"population_authors":["octocat"]}`, http.StatusOK)
	process.call(t, http.MethodGet, "/api/github/rest/repos/acme/widgets/pulls/1", "", http.StatusOK)

	first := serverReading(t, process, "the reading at start", func(map[string]any) bool { return true })
	if intake := ownCounts(first)[intakeKind]; intake != 0 {
		t.Errorf("the reading at start counts %v calls of the intakes, which have read nothing yet: %v", intake, first)
	}
	publisher := connectEventPublisher(t, natsURL)
	durables := []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable}
	testwait.Until(t, "both intakes' durables bound", func() (string, bool) {
		for _, durable := range durables {
			info, err := publisher.JS().ConsumerInfo(bus.Stream, durable)
			if err != nil {
				return fmt.Sprintf("%s: %v", durable, err), false
			}
			if !info.PushBound {
				return durable + " is not bound", false
			}
		}
		return "", true
	})
	fake.mu.Lock()
	fake.intakePaths = map[string]int{}
	fake.mu.Unlock()
	publishGitHubEvent(t, publisher, contracts.GithubResourceSubject("acme", "deploy", "pr", "77"), map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/deploy", "number": "77", "author": "octocat",
		"head_repo": "acme/deploy", "head_ref": "a-branch", "head_sha": fmt.Sprintf("%040d", 77),
	})
	publishGitHubEvent(t, publisher, "notifications.github.acme.deploy.job.9001.completed", map[string]string{
		"kind": "job", "repo": "acme/deploy", "run_id": "9001", "job_id": "1", "name": "production", "status": "completed", "conclusion": "success",
	})
	intakeReads := testwait.Until(t, "the GitHub intake's read of the pull request and the job intake's of the run's jobs", func() (int, bool) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		pulls, jobs := fake.intakePaths[intakePullRequest], fake.intakePaths[intakeJobs]
		return pulls + jobs, pulls > 0 && jobs > 0
	})
	// The counter sees responses, not requests. The delivery intake acknowledges after
	// handling the PR. The job intake acknowledges before it reads, so wait for its log
	// after it receives the stand-in's 404 instead.
	testwait.Until(t, "the delivery intake to acknowledge the PR event", func() (string, bool) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return err.Error(), false
		}
		return "", info.AckFloor.Consumer > 0
	})
	process.WaitForOutput(t, `msg="dispatch delivery: read the jobs of a running deploy run; its end reads them again" repo=acme/deploy run_id=9001`)
	// The two API calls have already returned. The architecture import and the delivery
	// reconcile tick at start and the CI reconcile one second later; each records its
	// attempt after its pass ends, whether GitHub answered it or not.
	attempts := store.NewGitHubReadAttempts(database.Pool)
	testwait.Until(t, "the architecture import, the delivery reconcile and the CI reconcile to finish their GitHub reads", func() ([]githubreads.Recorded, bool) {
		rows, err := attempts.All(t.Context())
		if err != nil {
			t.Fatalf("read the import and reconciles' GitHub attempts: %v", err)
		}
		for _, read := range []githubreads.Read{githubreads.ArchitectureImport, githubreads.DeliveryReconcile, githubreads.CIReconcile} {
			if !slices.ContainsFunc(rows, func(row githubreads.Recorded) bool { return row.Read == read }) {
				return rows, false
			}
		}
		return rows, true
	})
	close(releaseCoreRead)

	reading := serverReading(t, process, "the reading before the reset", func(line map[string]any) bool { return line["before_reset"] == true })
	t.Logf("the reading before the reset: %v", reading)
	if !process.logged(`msg="dispatch: reading the GitHub rate counters of each installation of the App"`) {
		t.Errorf("the process logged no text line saying it reads the rate counters:\n%s", process.Output.String())
	}
	for field, want := range map[string]any{
		"program": "dispatch", "project": "", "app_id": "4242", "app_slug": "example-app",
		"owner": "acme", "installation_id": "1", "installations": float64(1),
	} {
		if reading[field] != want {
			t.Errorf("%s is %#v, want %#v", field, reading[field], want)
		}
	}
	own := ownCounts(reading)
	for _, kind := range []string{"architecture_import", "delivery_reconcile", "ci_reconcile", rateReadingCaller} {
		if own[kind] == 0 {
			t.Errorf("the reading counts no call of %s: %v", kind, own)
		}
	}
	if own[intakeKind] < float64(intakeReads) {
		t.Errorf("the reading counts %v calls of the intakes, want at least their %d reads of the pull request and the run's jobs: %v", own[intakeKind], intakeReads, own)
	}
	if own["api"] != 1 || own["proxy"] != 1 {
		t.Errorf("the reading counts %v calls of the API and %v of the GitHub proxy, want the settings save's one and the proxy's one: %v", own["api"], own["proxy"], own)
	}
	if _, untagged := own[githubrate.Other]; untagged {
		t.Errorf("the reading counts calls no caller tagged: %v", own)
	}
}

// intakeKind is the caller kind both delivery intakes tag their calls with (delivery's
// intakeCaller), which the binary test reads its counts under.
const intakeKind = "webhook_intake"

// The intakes' reads the binary test's GitHub counts: the GitHub intake's of the merged pull
// request, its commits among them, and the job intake's of the deploy run's jobs.
const (
	intakePullRequest = "/repos/acme/deploy/pulls/77"
	intakeJobs        = "/repos/acme/deploy/actions/runs/9001/jobs"
)

// serverReading waits for the process's first github_rate_reading line that holds says yes to,
// what naming what it waits for, and answers it decoded.
func serverReading(t *testing.T, process *dispatchProcess, what string, holds func(map[string]any) bool) map[string]any {
	t.Helper()
	return testwait.Until(t, what, func() (map[string]any, bool) {
		exited := false
		select {
		case <-process.Exited:
			exited = true
		default:
		}
		output := process.Output.String()
		for line := range strings.Lines(output) {
			if strings.HasPrefix(line, "{") && strings.Contains(line, `"msg":"`+githubrate.Msg+`"`) {
				if decoded := logtest.JSONLines(t, line)[0]; holds(decoded) {
					return decoded, true
				}
			}
		}
		if exited {
			t.Fatalf("Dispatch exited (%v) before it logged %s:\n%s", process.Cmd.ProcessState, what, output)
		}
		return nil, false
	})
}

// ownCounts is a reading line's own counts of both counters, added up by caller kind.
func ownCounts(reading map[string]any) map[string]float64 {
	own := map[string]float64{}
	for _, counter := range []string{"core_own", "graphql_own"} {
		counts, _ := reading[counter].(map[string]any)
		for kind, count := range counts {
			own[kind] += count.(float64)
		}
	}
	return own
}

// publishGitHubEvent publishes a GitHub-shaped envelope on subject, as the Envoy listener
// publishes a webhook's, with payload's fields as its payload.
func publishGitHubEvent(t *testing.T, publisher *bus.Client, subject string, payload map[string]string) {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the payload: %v", err)
	}
	id := "rate-reading-" + strings.ReplaceAll(subject, ".", "-")
	if err := publisher.Publish(contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, TraceID: id, DedupeKey: id,
		Topic: subject, Payload: string(encoded), IssuedAt: time.Now().Unix(),
	}); err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
}

// serverRateGitHub is the loopback GitHub of the binary's rate reading test: one installation,
// 1, of the account acme, covering every repository the process reads; the App's own reads under
// its JWT; and an answer to every call an installation token makes that carries the
// installation's counter, GET /rate_limit and every 404 included. A commit of acme/results heads
// no pull request, the answer the merge bot's results read takes from the read of a result's
// commit (TestEveryGitHubCallerCountsUnderItsOwnKind). The first reading of the workflows sets
// coreReset. The second waits for releaseCoreRead without holding mu, so the other callers can
// finish. Once intakePaths is set, it counts calls under each intake path.
type serverRateGitHub struct {
	graphQLReset    int64
	coreResetReady  chan struct{}
	releaseCoreRead <-chan struct{}
	mu              sync.Mutex
	minted          int
	coreReset       int64
	coreReads       int
	intakePaths     map[string]int
}

// serverCoreReadPath is the core call only the rate reading makes, its read of the workflows
// (ratereading.go, read), whose first answer sets serverRateGitHub's core reset and whose second the
// stand-in holds until the test releases it.
const serverCoreReadPath = "/repos/acme/widgets/actions/workflows"

func (g *serverRateGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	installation := map[string]any{"id": 1, "app_slug": "example-app", "account": map[string]any{"login": "acme"}, "permissions": map[string]string{
		"contents": "read", "actions": "read", "pull_requests": "read", "checks": "read", "metadata": "read", "statuses": "read",
	}}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_") {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app":
			_, _ = fmt.Fprint(w, `{"id":4242,"slug":"example-app"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			listed := []any{}
			if r.URL.Query().Get("page") == "1" {
				listed = append(listed, installation)
			}
			_ = json.NewEncoder(w).Encode(listed)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation"):
			_ = json.NewEncoder(w).Encode(installation)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			g.minted++
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": fmt.Sprintf("ghs_server_%d", g.minted), "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
		}
		return
	}
	var wait <-chan struct{}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == serverCoreReadPath:
		g.coreReads++
		switch g.coreReads {
		case 1:
			g.coreReset = time.Now().Add(62 * time.Second).Unix()
			close(g.coreResetReady)
		case 2:
			wait = g.releaseCoreRead
		}
	case g.coreReset == 0 && r.URL.Path != "/installation/repositories" && r.URL.Path != "/graphql":
		// Give early core callers the same reset as the reading, so their counts
		// stay in its window. The reading's repository listing must go first.
		wait = g.coreResetReady
	}
	if wait != nil {
		g.mu.Unlock()
		select {
		case <-wait:
		case <-r.Context().Done():
			g.mu.Lock()
			return
		}
		g.mu.Lock()
	}
	for _, path := range []string{intakePullRequest, intakeJobs} {
		if g.intakePaths != nil && strings.HasPrefix(r.URL.Path, path) {
			g.intakePaths[path]++
		}
	}
	resource, limit, used, reset := githubrate.Core, 5000, 250, g.coreReset
	if r.URL.Path == "/graphql" {
		resource, used, reset = githubrate.GraphQL, 60, g.graphQLReset
	}
	header := w.Header()
	header.Set("X-RateLimit-Resource", resource)
	header.Set("X-RateLimit-Used", strconv.Itoa(used))
	header.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	header.Set("X-RateLimit-Remaining", strconv.Itoa(limit-used))
	header.Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
	owner, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
	name, _, _ := strings.Cut(rest, "/")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
		_, _ = fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"acme/widgets"}]}`)
	case r.Method == http.MethodGet && r.URL.Path == serverCoreReadPath:
		_, _ = fmt.Fprint(w, `{"total_count":0,"workflows":[]}`)
	case r.Method == http.MethodGet && r.URL.Path == "/rate_limit":
		_ = json.NewEncoder(w).Encode(map[string]any{"resources": map[string]any{
			"core":    map[string]any{"limit": limit, "used": 250, "remaining": limit - 250, "reset": g.coreReset},
			"graphql": map[string]any{"limit": limit, "used": 60, "remaining": limit - 60, "reset": g.graphQLReset},
		}})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/1":
		_, _ = fmt.Fprint(w, `{"number":1,"state":"open"}`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/results/commits/") && strings.HasSuffix(r.URL.Path, "/pulls"):
		_, _ = fmt.Fprint(w, `[]`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && rest != "" && !strings.Contains(rest, "/"):
		_ = json.NewEncoder(w).Encode(map[string]any{"full_name": owner + "/" + name, "id": 4242})
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		_, _ = fmt.Fprint(w, `{"data":null,"errors":[{"message":"the stand-in answers no query"}]}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
	}
}

// GitHub keeps several core windows of one installation at once, so an answer whose reset lies
// more than githubrate.ResetDrift from the window the reading read before names another window,
// and the line names it beside that one. The reading's workflows read answers core window X,
// which resets 15 minutes after the start, then at the second pass a window that resets 70
// minutes after it, then X again. The second line is no error: its core_used and core_reset are
// the 70-minute window's, the one its answer named, its core_windows names both windows, and no
// github_rate_conflict line is written. The next pass is in X's last minute, and its line reads X
// there. X's entry of that line's core_windows holds the reading's three calls on X, the listing
// and two workflows reads, and its core_own the four calls on both windows.
func TestRateReadingNamesTheOtherWindowItAnswered(t *testing.T) {
	start := time.Now().Truncate(time.Second)
	reset, other := start.Add(15*time.Minute), start.Add(70*time.Minute)
	github, base := newRateReadingGitHub(t, reset, start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 5076, coreLimit: 15000, graphQLUsed: 10, graphQLLimit: 5000})
	client := rateReadingClient(t, base, githubapp.WithRateCounter(githubrate.NewCounter()))
	clock := &steppedClock{at: start, passes: 3, between: func(pass int) {
		github.change(func(installations []rateInstallation) []rateInstallation {
			if pass == 1 {
				installations[0].coreReset = other.Unix()
				installations[0].coreUsed = 5077
			} else {
				installations[0].coreReset = reset.Unix()
				installations[0].coreUsed = 7868
			}
			return installations
		})
	}}
	var written logtest.Buffer
	lines := readPasses(t, client, &written, clock)
	if len(lines) != 3 {
		t.Fatalf("got %d readings, want three: %s", len(lines), written.String())
	}
	second := lines[1]
	if second["error"] != nil || second["core_used"] != float64(5077) || second["core_reset"] != rfc3339(other) {
		t.Errorf("the second line is %v, want no error and the window its answer named: core_used 5077, core_reset %s", second, rfc3339(other))
	}
	wantWindows(t, "the second line", second, githubrate.Core, []lineWindow{
		{Used: 5076, Limit: 15000, Reset: rfc3339(reset), Own: map[string]int{rateReadingCaller: 2}},
		{Used: 5077, Limit: 15000, Reset: rfc3339(other), Own: map[string]int{rateReadingCaller: 1}},
	})
	if strings.Contains(written.String(), `"msg":"github_rate_conflict"`) {
		t.Errorf("the reading wrote a github_rate_conflict line: %s", written.String())
	}
	if clock.waits[1] != 4*time.Minute+15*time.Second {
		t.Errorf("after the second line, wait = %s, want 4m15s, to X's last minute", clock.waits[1])
	}
	last := lines[2]
	if last["error"] != nil || last["core_reset"] != rfc3339(reset) || last["core_used"] != float64(7868) || last["before_reset"] != true {
		t.Errorf("the last line is %v, want X's reading in its last minute: core_used 7868, core_reset %s, before_reset true", last, rfc3339(reset))
	}
	windows, _ := windowsOf(t, last, githubrate.Core)
	if i := slices.IndexFunc(windows, func(w lineWindow) bool { return w.Reset == rfc3339(reset) }); i < 0 || windows[i].Own[rateReadingCaller] != 3 {
		t.Errorf("the last line's core_windows is %+v, want X's entry with own rate_reading 3: the listing and two workflows reads", windows)
	}
	if own, _ := last["core_own"].(map[string]any); own[rateReadingCaller] != float64(4) {
		t.Errorf("the last line's core_own is %v, want rate_reading 4, the sum over both windows", own)
	}
}

// A reading line carries app_jwt_own, the process's answered calls under the App's JWT since it
// started by caller kind, read as each line is written: another client's grant read and mint as
// api, and the reading's own installation list and mints as rate_reading, the refused mint of the
// second installation among them, on that installation's error line too. A line whose counters
// were read carries graphql_points_own beside graphql_own: the points the process's own GraphQL
// queries raised GitHub's used count by in the window, 6 for the second of the API's two queries,
// and none for the first, which set the count the second rose from.
func TestTheReadingLineCarriesTheAppJWTCountAndTheGraphQLPoints(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	github, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 120, coreLimit: 5000, graphQLUsed: 40, graphQLLimit: 5000},
		rateInstallation{id: 103, owner: "example-user", repository: "example-user/tools", failure: mintRefused},
	)
	counter := githubrate.NewCounter()
	other := rateReadingClient(t, base, githubapp.WithRateCounter(counter))
	api := githubrate.WithCaller(t.Context(), "api")
	token, err := other.Token(api, 101)
	if err != nil {
		t.Fatalf("mint installation 101's token: %v", err)
	}
	for _, used := range []int{40, 46} {
		github.change(func(installations []rateInstallation) []rateInstallation {
			installations[0].graphQLUsed = used
			return installations
		})
		if _, status, _, err := other.GraphQL(api, token, "query { viewer { login } }", nil); err != nil || status != http.StatusOK {
			t.Fatalf("query as the API: status %d, %v", status, err)
		}
	}

	var written logtest.Buffer
	lines := readPasses(t, rateReadingClient(t, base, githubapp.WithRateCounter(counter)), &written, &steppedClock{at: start, passes: 1})
	if len(lines) != 2 {
		t.Fatalf("the pass logged %d lines, want one for each installation listed:\n%s", len(lines), written.String())
	}
	read, refused := lines[0], lines[1]
	for field, want := range map[string]any{
		"installation_id": "101", "core_used": float64(120), "core_limit": float64(5000),
		"graphql_used": float64(46), "graphql_limit": float64(5000),
		"core_own":           counts(map[string]int{rateReadingCaller: 2}),
		"graphql_own":        counts(map[string]int{"api": 2}),
		"graphql_points_own": counts(map[string]int{"api": 6}),
		"app_jwt_own":        counts(map[string]int{"api": 2, rateReadingCaller: 2}),
	} {
		if got, present := read[field]; !present || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("installation 101's line: %s is %v (present %t), want %v: %v", field, got, present, want, read)
		}
	}
	if _, present := read["error"]; present {
		t.Errorf("installation 101's reading carries an error: %v", read)
	}
	if cause, _ := refused["error"].(string); refused["installation_id"] != "103" || !strings.Contains(cause, "installation 103") {
		t.Fatalf("the second line is %v, want installation 103's refused mint", refused)
	}
	if got, want := fmt.Sprint(refused["app_jwt_own"]), fmt.Sprint(counts(map[string]int{"api": 2, rateReadingCaller: 3})); got != want {
		t.Errorf("installation 103's error line carries app_jwt_own %s, want %s, its refused mint among them: %v", got, want, refused)
	}
	for _, counter := range []string{"core_used", "graphql_own", "graphql_points_own"} {
		if _, present := refused[counter]; present {
			t.Errorf("installation 103's error line carries %s: %v", counter, refused)
		}
	}
}

// A line whose counters were read carries graphql_points_bound beside graphql_points_own: by caller
// kind, the whole used count of each of the process's own GraphQL answers whose cost it could not
// measure. The API's one query, the first answer of the window, answered at a used count of 2, is
// such an answer, so the line bounds the API's points at 2 and measures none. A line that failed
// carries neither.
func TestTheReadingWritesThePointBound(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	_, base := newRateReadingGitHub(t, start.Add(time.Hour), start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 120, coreLimit: 5000, graphQLUsed: 2, graphQLLimit: 5000},
		rateInstallation{id: 103, owner: "example-user", repository: "example-user/tools", failure: mintRefused},
	)
	counter := githubrate.NewCounter()
	other := rateReadingClient(t, base, githubapp.WithRateCounter(counter))
	api := githubrate.WithCaller(t.Context(), "api")
	token, err := other.Token(api, 101)
	if err != nil {
		t.Fatalf("mint installation 101's token: %v", err)
	}
	if _, status, _, err := other.GraphQL(api, token, "query { viewer { login } }", nil); err != nil || status != http.StatusOK {
		t.Fatalf("query as the API: status %d, %v", status, err)
	}

	var written logtest.Buffer
	lines := readPasses(t, rateReadingClient(t, base, githubapp.WithRateCounter(counter)), &written, &steppedClock{at: start, passes: 1})
	if len(lines) != 2 {
		t.Fatalf("the pass logged %d lines, want one for each installation listed:\n%s", len(lines), written.String())
	}
	read, refused := lines[0], lines[1]
	for field, want := range map[string]any{
		"installation_id":      "101",
		"graphql_own":          counts(map[string]int{"api": 1}),
		"graphql_points_own":   counts(map[string]int{}),
		"graphql_points_bound": counts(map[string]int{"api": 2}),
	} {
		if got, present := read[field]; !present || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("installation 101's line: %s is %v (present %t), want %v: %v", field, got, present, want, read)
		}
	}
	if refused["installation_id"] != "103" || refused["error"] == nil {
		t.Fatalf("the second line is %v, want installation 103's refused mint", refused)
	}
	for _, field := range []string{"graphql_points_own", "graphql_points_bound"} {
		if _, present := refused[field]; present {
			t.Errorf("installation 103's error line carries %s: %v", field, refused)
		}
	}
}

// readInstallation fills the line it is given: every field it does not read itself (the counters,
// their windows and points, before_reset, error) reaches the installation's line as the pass set
// it, on a reading that succeeds and on one that fails. Each such field of githubrate.Reading is
// set on the base line, so a field added to the struct is checked too, and a line rebuilt by hand
// that leaves one out fails here.
func TestAReadingFillsTheLineThePassGivesIt(t *testing.T) {
	t.Parallel()
	owned := map[string]bool{"Core": true, "GraphQL": true, "CoreWindows": true, "GraphQLWindows": true,
		"GraphQLPoints": true, "GraphQLPointsBound": true, "BeforeReset": true, "Error": true}
	var base githubrate.Reading
	value := reflect.ValueOf(&base).Elem()
	var given []string
	for i := range value.NumField() {
		name := value.Type().Field(i).Name
		if owned[name] {
			continue
		}
		field := value.Field(i)
		switch field.Kind() {
		case reflect.String:
			field.SetString("base-" + name)
		case reflect.Int:
			field.SetInt(7)
		case reflect.Map:
			set := reflect.MakeMap(field.Type())
			key := reflect.ValueOf("base-" + name)
			if field.Type().Elem().Kind() == reflect.String {
				set.SetMapIndex(key, reflect.ValueOf("read"))
			} else {
				set.SetMapIndex(key, reflect.ValueOf(1).Convert(field.Type().Elem()))
			}
			field.Set(set)
		default:
			t.Fatalf("githubrate.Reading.%s is a %s, which this test cannot set: give it a value here", name, field.Kind())
		}
		given = append(given, name)
	}
	start := time.Now().Truncate(time.Second)
	for _, row := range []struct {
		name    string
		failure string
	}{{"a reading that succeeds", ""}, {"a reading that fails", rateLimitRefused}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := newRateReadingGitHub(t, start.Add(30*time.Minute), start.Add(40*time.Minute),
				rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreLimit: 5000, graphQLLimit: 5000, failure: row.failure})
			reading := newRateReading(rateReadingClient(t, url, githubapp.WithRateCounter(githubrate.NewCounter())),
				slog.New(slog.DiscardHandler), "", (&steppedClock{at: start}).clock(), githubrate.BeforeReset)
			var held readingHeld
			line := reading.readInstallation(t.Context(), base, 101, &held)
			if (line.Error != "") != (row.failure != "") {
				t.Fatalf("the reading's error is %q, want one only for a reading that fails", line.Error)
			}
			got := reflect.ValueOf(line)
			for _, name := range given {
				if want := value.FieldByName(name).Interface(); !reflect.DeepEqual(got.FieldByName(name).Interface(), want) {
					t.Errorf("the installation's line has %s = %v, want %v, as the pass set it on the line it gave", name, got.FieldByName(name).Interface(), want)
				}
			}
		})
	}
}
