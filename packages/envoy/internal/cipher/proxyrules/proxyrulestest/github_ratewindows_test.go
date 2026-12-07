// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_ratewindows_test.go
//
// The GitHub stand-in counts and answers GitHub's rate limits as GitHub does
// (github_ratewindows.go), read back through githubrate and the stand's window route. Its other
// rows are in github_test.go, and the service helpers these files use are in airlocktest_test.go.
package proxyrulestest

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// countingStart is the moment the rate-limit rows' fake clock starts at, and firstReset the reset
// of the first window a count at that moment begins.
var (
	countingStart = time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)
	firstReset    = countingStart.Add(time.Hour)
)

// countingRig is one GitHub stand on a fake clock that it shares with the row, served as
// cmd/dev-proxy-stands serves it: plain through AnswerCipherd, where the broker's minter reaches
// it, and over TLS through Answer, where a command behind the airlock reaches it; and its window
// route.
type countingRig struct {
	clock   *clocktest.Fake
	stand   *GitHubStand
	plain   *Service
	tls     *Service
	windows string
}

// newCountingRig starts one, with acme-org's installation 7 where o names no installation.
func newCountingRig(t *testing.T, o GitHubOptions) *countingRig {
	t.Helper()
	rig := &countingRig{clock: clocktest.New(countingStart)}
	o.Clock = rig.clock.Now
	if o.Installations == nil {
		o.Installations = map[string]int64{"acme-org": 7}
	}
	rig.stand = NewGitHubStand(o)
	rig.plain = newService(t, ServiceOptions{Plain: true})
	rig.plain.AnswerWith(rig.stand.AnswerCipherd)
	rig.tls = newService(t, ServiceOptions{})
	rig.tls.AnswerWith(rig.stand.Answer)
	windows := httptest.NewServer(rig.stand.WindowsHandler())
	t.Cleanup(windows.Close)
	rig.windows = windows.URL + GitHubWindowsPath
	return rig
}

// standAnswer is one answer of the stand: its status, its headers and its body.
type standAnswer struct {
	status int
	header http.Header
	body   string
}

// call makes one call of service with token as its bearer, none for "", and header beside it.
func (r *countingRig) call(t *testing.T, service *Service, method, path, token, body string, header http.Header) standAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, service.URL()+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(request.Header, header)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	answer, err := clientOf(service).Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer answer.Body.Close()
	read, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	return standAnswer{status: answer.StatusCode, header: answer.Header, body: string(read)}
}

// mint asks the plain stand for a token of installation with the body asked, as the minter does
// with the App's JWT, and answers the token.
func (r *countingRig) mint(t *testing.T, installation int64, asked string) string {
	t.Helper()
	answered := r.call(t, r.plain, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", installation), "", asked, nil)
	var minted struct {
		Token string `json:"token"`
	}
	if answered.status != http.StatusCreated || json.Unmarshal([]byte(answered.body), &minted) != nil || minted.Token == "" {
		t.Fatalf("the token request of installation %d answered %d %s; want 201 and a token", installation, answered.status, answered.body)
	}
	return minted.Token
}

// limitsOf reads the five limit headers of an answer as githubrate's names name them.
func limitsOf(header http.Header) string {
	return fmt.Sprintf("resource=%s limit=%s remaining=%s used=%s reset=%s",
		header.Get(githubrate.HeaderResource), header.Get(githubrate.HeaderLimit), header.Get(githubrate.HeaderRemaining),
		header.Get(githubrate.HeaderUsed), header.Get(githubrate.HeaderReset))
}

// wantLimits is limitsOf's reading of a counter of limit that has used used and resets at reset.
func wantLimits(resource string, limit, used int, reset time.Time) string {
	return fmt.Sprintf("resource=%s limit=%d remaining=%d used=%d reset=%d", resource, limit, limit-used, used, reset.Unix())
}

// TestTheGitHubStandCountsAndAnswersRateLimitsAsGitHubDoes: each answer to a call an installation
// token makes carries GitHub's five limit headers, by githubrate's names, with the used count
// rising by one for each answered call as GitHub's does, but for a 304 and GET /rate_limit, which
// GitHub charges nothing for; a write is a REST POST, PATCH, PUT or DELETE, or a GraphQL body whose
// operation is a mutation, by the meter's rule; GET /rate_limit answers both counters in the
// shape GitHub answered it (testdata/rate-limit.txt); the window starts anew at a reset of the
// stand's clock, which the row shares; an access_tokens request counts as a mint of its
// installation and no call; two Apps' JWTs each list and mint their own installations; and the
// secondary limit is answered as githubrate reads one.
func TestTheGitHubStandCountsAndAnswersRateLimitsAsGitHubDoes(t *testing.T) {
	coreLimit := capturedRateLimits.Resources[githubrate.Core].Limit
	graphqlLimit := capturedRateLimits.Resources[githubrate.GraphQL].Limit
	const proofs = "/repos/acme-org/proofs"

	t.Run("a GET carries the five headers, used 1 and then 2", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		for used := 1; used <= 2; used++ {
			answered := rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
			if answered.status != http.StatusOK {
				t.Fatalf("GET %s answered %d %s; want 200", proofs, answered.status, answered.body)
			}
			if got, want := limitsOf(answered.header), wantLimits(githubrate.Core, coreLimit, used, firstReset); got != want {
				t.Errorf("GET %s number %d carries %s; want %s", proofs, used, got, want)
			}
			if bucket, err := githubrate.CoreBucket(answered.header); err != nil || bucket.Used != used {
				t.Errorf("githubrate reads the answer's core counter as %+v, %v; want used %d", bucket, err, used)
			}
		}
		stranger := rig.call(t, rig.tls, http.MethodGet, proofs, "ghs_minted_by_nobody", "", nil)
		if stranger.status != http.StatusUnauthorized || stranger.header.Get(githubrate.HeaderUsed) != "" {
			t.Errorf("a credential the stand never minted was answered %d with %s; want 401 and no limit header, since it is no installation's", stranger.status, limitsOf(stranger.header))
		}
		if calls := rig.stand.Recorded()["7"].Calls; len(calls) != 2 {
			t.Errorf("the stand counted %d calls of installation 7; want the 2 GETs", len(calls))
		}
	})

	t.Run("a GET naming the answer's ETag is answered 304 and raises nothing", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{ETags: true})
		token := rig.mint(t, 7, "")
		first := rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		etag := first.header.Get("ETag")
		if first.status != http.StatusOK || etag == "" {
			t.Fatalf("GET %s answered %d with ETag %q; want 200 and an ETag", proofs, first.status, etag)
		}
		revalidated := rig.call(t, rig.tls, http.MethodGet, proofs, token, "", http.Header{"If-None-Match": {etag}})
		if revalidated.status != http.StatusNotModified || revalidated.body != "" || revalidated.header.Get("ETag") != etag {
			t.Errorf("the GET naming %s was answered %d %q with ETag %q; want 304, no body and the same ETag", etag, revalidated.status, revalidated.body, revalidated.header.Get("ETag"))
		}
		if got, want := limitsOf(revalidated.header), wantLimits(githubrate.Core, coreLimit, 1, firstReset); got != want {
			t.Errorf("the 304 carries %s; want %s, the count before it", got, want)
		}
		if got, want := limitsOf(rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil).header), wantLimits(githubrate.Core, coreLimit, 2, firstReset); got != want {
			t.Errorf("the GET after the 304 carries %s; want %s", got, want)
		}
		if calls := rig.stand.Recorded()["7"].Calls; len(calls) != 2 {
			t.Errorf("the stand counted %d calls; want the 2 answered 200", len(calls))
		}

		// Without the option the stand sends no validator and answers whole whatever a GET names,
		// so a client that stores answers by one stores none.
		bare := newCountingRig(t, GitHubOptions{})
		answered := bare.call(t, bare.tls, http.MethodGet, proofs, bare.mint(t, 7, ""), "", http.Header{"If-None-Match": {etag}})
		if answered.status != http.StatusOK || answered.header.Get("ETag") != "" {
			t.Errorf("a stand without ETags answered %d with ETag %q; want 200 and none", answered.status, answered.header.Get("ETag"))
		}
	})

	t.Run("a POST and a DELETE count as writes, and a GET does not", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{Permissions: map[string]map[string]string{"acme-org": {"metadata": "read", "statuses": "write"}}})
		token := rig.mint(t, 7, `{"permissions":{"statuses":"write"}}`)
		status := "/repos/acme-org/proofs/statuses/" + GitHubCommitSHA
		for _, c := range []struct {
			method, path, body string
			want               int
		}{
			{http.MethodGet, proofs, "", http.StatusOK},
			{http.MethodPost, status, `{"state":"success","context":"stand-in"}`, http.StatusCreated},
			{http.MethodDelete, "/installation/token", "", http.StatusNoContent},
		} {
			if answered := rig.call(t, rig.plain, c.method, c.path, token, c.body, nil); answered.status != c.want {
				t.Fatalf("%s %s answered %d %s; want %d", c.method, c.path, answered.status, answered.body, c.want)
			}
		}
		var got []string
		for _, call := range rig.stand.Recorded()["7"].Calls {
			got = append(got, fmt.Sprintf("%s %s %s write=%t cipherd=%t reset=%s", call.Method, call.Path, call.Resource, call.Write, call.Cipherd, call.Reset.Format(time.RFC3339)))
		}
		reset := firstReset.Format(time.RFC3339)
		want := []string{
			"GET " + proofs + " core write=false cipherd=true reset=" + reset,
			"POST " + status + " core write=true cipherd=true reset=" + reset,
			"DELETE /installation/token core write=true cipherd=true reset=" + reset,
		}
		if !slices.Equal(got, want) {
			t.Errorf("the stand recorded %q; want %q", got, want)
		}
	})

	t.Run("a GraphQL mutation counts as a GraphQL write, and a query does not", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		for i, c := range []struct {
			name, body string
			write      bool
		}{
			{"a mutation", `{"query":"mutation { __typename }"}`, true},
			{"a query", `{"query":"query { viewer { login } }"}`, false},
			{"a query in its shorthand", `{"query":"{ viewer { login } }"}`, false},
			{"a query whose string and comment say mutation", `{"query":"query Q($m: String = \"mutation\") { # mutation\n viewer { login } }"}`, false},
			{"a query beside a fragment", `{"query":"fragment F on User { login } query { viewer { ...F } }"}`, false},
			{"the mutation operationName names beside a query", `{"query":"query Q { viewer { login } } mutation M { __typename }","operationName":"M"}`, true},
			{"the query operationName names beside a mutation", `{"query":"query Q { viewer { login } } mutation M { __typename }","operationName":"Q"}`, false},
			{"two operations and no operationName", `{"query":"query Q { viewer { login } } mutation M { __typename }"}`, true},
			{"an operationName no operation has", `{"query":"query Q { viewer { login } }","operationName":"M"}`, true},
			{"a body that is no JSON", `mutation { __typename }`, true},
			{"a query whose body runs past 64 KiB", `{"query":"query { viewer { login } }","padding":"` + strings.Repeat("x", githubrate.GraphQLPeek) + `"}`, true},
		} {
			answered := rig.call(t, rig.tls, http.MethodPost, "/graphql", token, c.body, nil)
			if answered.status != http.StatusOK || strings.TrimSpace(answered.body) != `{"data":{}}` {
				t.Fatalf("%s: POST /graphql answered %d %s; want 200 and {\"data\":{}}", c.name, answered.status, answered.body)
			}
			if got, want := limitsOf(answered.header), wantLimits(githubrate.GraphQL, graphqlLimit, i+1, firstReset); got != want {
				t.Errorf("%s: the answer carries %s; want %s", c.name, got, want)
			}
			calls := rig.stand.Recorded()["7"].Calls
			if last := calls[len(calls)-1]; last.Resource != githubrate.GraphQL || last.Write != c.write {
				t.Errorf("%s: the stand counted it on %s, write %t; want graphql, write %t", c.name, last.Resource, last.Write, c.write)
			}
		}
		if got, want := limitsOf(rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil).header), wantLimits(githubrate.Core, coreLimit, 1, firstReset); got != want {
			t.Errorf("a REST GET after the GraphQL calls carries %s; want %s, the core counter's first", got, want)
		}
	})

	t.Run("GET /rate_limit answers both counters in GitHub's shape and raises neither", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{ETags: true})
		token := rig.mint(t, 7, "")
		rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		rig.call(t, rig.tls, http.MethodPost, "/graphql", token, `{"query":"query { viewer { login } }"}`, nil)
		type counter struct {
			Limit     int   `json:"limit"`
			Used      int   `json:"used"`
			Remaining int   `json:"remaining"`
			Reset     int64 `json:"reset"`
		}
		for read := 1; read <= 2; read++ {
			answered := rig.call(t, rig.tls, http.MethodGet, "/rate_limit", token, "", nil)
			if answered.status != http.StatusOK || answered.header.Get("ETag") != "" {
				t.Fatalf("GET /rate_limit number %d answered %d with ETag %q: %s; want 200 and no ETag", read, answered.status, answered.header.Get("ETag"), answered.body)
			}
			if got, want := limitsOf(answered.header), wantLimits(githubrate.Core, coreLimit, 1, firstReset); got != want {
				t.Errorf("GET /rate_limit number %d carries %s; want %s", read, got, want)
			}
			var limits struct {
				Resources map[string]counter `json:"resources"`
				Rate      counter            `json:"rate"`
			}
			if err := json.Unmarshal([]byte(answered.body), &limits); err != nil {
				t.Fatalf("GET /rate_limit answered no JSON: %v %s", err, answered.body)
			}
			if got, want := slices.Sorted(maps.Keys(limits.Resources)), slices.Sorted(maps.Keys(capturedRateLimits.Resources)); !slices.Equal(got, want) || len(got) != 15 {
				t.Errorf("GET /rate_limit names the resources %v; want the 15 GitHub answered, %v", got, want)
			}
			for name, held := range limits.Resources {
				used := 0
				if name == githubrate.Core || name == githubrate.GraphQL {
					used = 1
				}
				if want := (counter{capturedRateLimits.Resources[name].Limit, used, capturedRateLimits.Resources[name].Limit - used, firstReset.Unix()}); held != want {
					t.Errorf("GET /rate_limit holds %s as %+v; want %+v", name, held, want)
				}
			}
			if limits.Rate != limits.Resources[githubrate.Core] {
				t.Errorf("GET /rate_limit's rate is %+v; want the core counter, %+v", limits.Rate, limits.Resources[githubrate.Core])
			}
			if bucket, err := githubrate.GraphQLBucket([]byte(answered.body)); err != nil || bucket.Used != 1 || bucket.Limit != graphqlLimit || !bucket.Reset.Equal(firstReset) {
				t.Errorf("githubrate reads the GraphQL counter as %+v, %v; want used 1, limit %d, reset %s", bucket, err, graphqlLimit, firstReset)
			}
		}
		if calls := rig.stand.Recorded()["7"].Calls; len(calls) != 2 {
			t.Errorf("the stand counted %d calls; want the 2 before the reads", len(calls))
		}
		if stranger := rig.call(t, rig.tls, http.MethodGet, "/rate_limit", "ghs_minted_by_nobody", "", nil); stranger.status != http.StatusUnauthorized {
			t.Errorf("GET /rate_limit with a credential the stand never minted answered %d; want 401", stranger.status)
		}
	})

	t.Run("at the reset of the stand's clock, used is 0 and the next reset an hour later", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		rig.clock.Advance(30 * time.Minute)
		if got, want := limitsOf(rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil).header), wantLimits(githubrate.Core, coreLimit, 2, firstReset); got != want {
			t.Errorf("a GET half an hour on carries %s; want %s, the same window", got, want)
		}
		rig.clock.Set(firstReset)
		next := firstReset.Add(time.Hour)
		if got, want := limitsOf(rig.call(t, rig.tls, http.MethodGet, "/rate_limit", token, "", nil).header), wantLimits(githubrate.Core, coreLimit, 0, next); got != want {
			t.Errorf("GET /rate_limit at the reset carries %s; want %s", got, want)
		}
		if got, want := limitsOf(rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil).header), wantLimits(githubrate.Core, coreLimit, 1, next); got != want {
			t.Errorf("the GET after the reset carries %s; want %s", got, want)
		}
		want := []GitHubWindow{
			{Installation: "7", Reset: firstReset, Calls: 2, Mints: 1},
			{Installation: "7", Reset: next, Calls: 1, Open: true},
		}
		if got := rig.stand.Windows(); !slices.EqualFunc(got, want, sameWindow) {
			t.Errorf("the stand's windows are %+v; want %+v", got, want)
		}
	})

	t.Run("an access_tokens request is recorded for its installation and is no call", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{Installations: map[string]int64{"acme-org": 7, "zed-org": 9}})
		rig.mint(t, 9, "")
		rig.stand.Answers(GitHubAnswer{Mode: GitHubTokensFailOnce})
		if answered := rig.call(t, rig.plain, http.MethodPost, "/app/installations/9/access_tokens", "", "", nil); answered.status != http.StatusServiceUnavailable || answered.header.Get(githubrate.HeaderUsed) != "" {
			t.Errorf("the token request during the outage answered %d with %s; want 503 and no limit header", answered.status, limitsOf(answered.header))
		}
		if answered := rig.call(t, rig.plain, http.MethodPost, "/app/installations/8/access_tokens", "", "", nil); answered.status != http.StatusNotFound {
			t.Errorf("a token request of an installation the App does not have answered %d; want 404", answered.status)
		}
		recorded := rig.stand.Recorded()
		if got := recorded["9"]; got.Mints != 2 || len(got.Calls) != 0 || len(recorded) != 1 {
			t.Errorf("the stand recorded %+v; want installation 9 alone, with 2 mints, the 503 among them, and no call", recorded)
		}
	})

	t.Run("two Apps' JWTs each list and mint their own installations", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{
			Installations:    map[string]int64{"acme-org": 7},
			AppInstallations: map[string]map[string]int64{"654321": {"zed-org": 9}},
		})
		key, _ := githubtest.Key(t)
		jwtOf := func(app string) string {
			t.Helper()
			signed, err := githubappjwt.Sign(app, key, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			return signed
		}
		for _, c := range []struct {
			name, credential string
			want             map[string]int64
		}{
			{"the App the stand was given as Installations", jwtOf("123456"), map[string]int64{"acme-org": 7}},
			{"the second App", jwtOf("654321"), map[string]int64{"zed-org": 9}},
			{"a call with no JWT", "", map[string]int64{"acme-org": 7}},
		} {
			answered := rig.call(t, rig.plain, http.MethodGet, "/app/installations", c.credential, "", nil)
			var listing []struct {
				ID      int64 `json:"id"`
				Account struct {
					Login string `json:"login"`
				} `json:"account"`
			}
			if answered.status != http.StatusOK || json.Unmarshal([]byte(answered.body), &listing) != nil {
				t.Fatalf("%s: GET /app/installations answered %d %s; want 200 and a listing", c.name, answered.status, answered.body)
			}
			got := map[string]int64{}
			for _, installation := range listing {
				got[installation.Account.Login] = installation.ID
			}
			if !maps.Equal(got, c.want) {
				t.Errorf("%s: GET /app/installations lists %v; want %v", c.name, got, c.want)
			}
		}
		for _, c := range []struct {
			name, app    string
			installation int64
			want         int
		}{
			{"the second App's own installation", "654321", 9, http.StatusCreated},
			{"the second App's installation, to the first App", "123456", 9, http.StatusNotFound},
			{"the first App's installation, to the second App", "654321", 7, http.StatusNotFound},
		} {
			if answered := rig.call(t, rig.plain, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", c.installation), jwtOf(c.app), "", nil); answered.status != c.want {
				t.Errorf("%s: the token request answered %d %s; want %d", c.name, answered.status, answered.body, c.want)
			}
		}
		recorded := rig.stand.Recorded()
		if recorded["9"].Mints != 1 || recorded["7"].Mints != 0 {
			t.Errorf("the stand recorded %+v; want one mint of installation 9, the one it answered", recorded)
		}
	})

	t.Run("under the secondary limit a call is answered 429 and githubrate notes the hold", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		rig.stand.Answers(GitHubAnswer{Mode: GitHubSecondaryLimit})
		counter := githubrate.NewCounterWithClock(rig.clock.Now)
		counter.Register(token, "7")
		base := &http.Transport{}
		t.Cleanup(base.CloseIdleConnections)
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rig.plain.URL()+proofs, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		answer, err := (&http.Client{Transport: counter.Transport(base), Timeout: 10 * time.Second}).Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(answer.Body)
		answer.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if answer.StatusCode != http.StatusTooManyRequests || answer.Header.Get("Retry-After") != "60" || strings.ContainsFunc(string(body), unicode.IsLetter) {
			t.Errorf("the held GET answered %d, Retry-After %q, %q; want 429, 60 and a body of no words", answer.StatusCode, answer.Header.Get("Retry-After"), body)
		}
		if got, want := limitsOf(answer.Header), wantLimits(githubrate.Core, coreLimit, 1, firstReset); got != want {
			t.Errorf("the held GET carries %s; want %s, requests remaining", got, want)
		}
		if until := counter.SecondaryUntil("7"); !until.Equal(countingStart.Add(time.Minute)) {
			t.Errorf("githubrate notes the secondary limit until %s; want %s, the minute Retry-After asked for", until, countingStart.Add(time.Minute))
		}
		rig.mint(t, 7, `{"repositories":["proofs"]}`)
		if calls := rig.stand.Recorded()["7"].Calls; len(calls) != 1 {
			t.Errorf("the stand counted %d calls; want the held GET alone", len(calls))
		}
	})
}

// sameWindow reports whether two windows hold the same fields, their resets as instants.
func sameWindow(a, b GitHubWindow) bool {
	resetA, resetB := a.Reset, b.Reset
	a.Reset, b.Reset = time.Time{}, time.Time{}
	return a == b && resetA.Equal(resetB)
}

// routeWindow is one window as the window route's JSON names it.
type routeWindow struct {
	Installation  string `json:"installation"`
	Reset         string `json:"reset"`
	Calls         int    `json:"calls"`
	Writes        int    `json:"writes"`
	CipherdCalls  int    `json:"cipherd_calls"`
	CipherdWrites int    `json:"cipherd_writes"`
	Mints         int    `json:"mints"`
	Open          bool   `json:"open"`
}

func (w routeWindow) String() string {
	return fmt.Sprintf("%s reset=%s calls=%d writes=%d cipherd_calls=%d cipherd_writes=%d mints=%d open=%t",
		w.Installation, w.Reset, w.Calls, w.Writes, w.CipherdCalls, w.CipherdWrites, w.Mints, w.Open)
}

// windowsOf reads a window route's answer: a JSON array of windows, each holding exactly the
// seven keys of a window, and open, true, beside them where it is open; its reset an RFC 3339
// time in UTC.
func windowsOf(t *testing.T, status int, body string) []string {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("the window route answered %d %s; want 200", status, body)
	}
	var objects []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &objects); err != nil {
		t.Fatalf("the window route answered no JSON array of objects: %v %s", err, body)
	}
	seven := []string{"calls", "cipherd_calls", "cipherd_writes", "installation", "mints", "reset", "writes"}
	windows := make([]string, 0, len(objects))
	for _, object := range objects {
		raw, _ := json.Marshal(object)
		var window routeWindow
		if err := json.Unmarshal(raw, &window); err != nil {
			t.Fatalf("the window %s is not of the route's shape: %v", raw, err)
		}
		want := seven
		if window.Open {
			want = slices.Sorted(slices.Values(append(slices.Clone(seven), "open")))
		}
		if keys := slices.Sorted(maps.Keys(object)); !slices.Equal(keys, want) {
			t.Errorf("the window %s holds the keys %v; want exactly %v", raw, keys, want)
		}
		if reset, err := time.Parse(time.RFC3339, window.Reset); err != nil || reset.Location() != time.UTC {
			t.Errorf("the window %s names the reset %q; want an RFC 3339 time in UTC", raw, window.Reset)
		}
		windows = append(windows, window.String())
	}
	return windows
}

// listWindows is GET of the window route; closeWindows POSTs body to it.
func (r *countingRig) listWindows(t *testing.T) []string {
	t.Helper()
	status, body := r.windowRoute(t, http.MethodGet, "")
	return windowsOf(t, status, body)
}

func (r *countingRig) closeWindows(t *testing.T, body string) []string {
	t.Helper()
	status, answered := r.windowRoute(t, http.MethodPost, body)
	return windowsOf(t, status, answered)
}

// windowRoute sends method with body to the window route and answers its status and body.
func (r *countingRig) windowRoute(t *testing.T, method, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, r.windows, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return answerOf(t, &http.Client{Timeout: 10 * time.Second}, request)
}

// window is routeWindow's String of one window.
func window(installation string, reset time.Time, calls, writes, cipherdCalls, cipherdWrites, mints int, open bool) string {
	return routeWindow{
		Installation: installation, Reset: reset.UTC().Format(time.RFC3339), Calls: calls, Writes: writes,
		CipherdCalls: cipherdCalls, CipherdWrites: cipherdWrites, Mints: mints, Open: open,
	}.String()
}

// TestTheGitHubStandClosesAWindowOnRequest: the stand's window route, which cmd/dev-proxy-stands
// serves on its recording server, read as its JSON. POST /windows/github ends the named
// installations' windows and answers each with its seven fields, and GET /windows/github answers
// every window so far in the same form, the open ones with open true; a 304 and GET /rate_limit
// count no call; a window closed early answers the reset the stand sent for it, and the next
// window's reset is an hour after the close; a DELETE /installation/token sent to the stand
// through AnswerCipherd, as the minter's give-back reaches the plain stand, counts in calls,
// writes, cipherd_calls and cipherd_writes, and the same DELETE through Answer, as the proxy
// reaches github-tls, in calls and writes alone; and a call signed with the App's JWT counts in no
// calls, its access_tokens request in mints.
func TestTheGitHubStandClosesAWindowOnRequest(t *testing.T) {
	const proofs = "/repos/acme-org/proofs"

	t.Run("POST /windows/github ends the named installations' windows and answers each with its seven fields", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{Installations: map[string]int64{"acme-org": 7, "zed-org": 9}})
		acme, zed := rig.mint(t, 7, ""), rig.mint(t, 9, "")
		rig.call(t, rig.tls, http.MethodGet, proofs, acme, "", nil)
		rig.call(t, rig.tls, http.MethodGet, proofs, acme, "", nil)
		rig.call(t, rig.tls, http.MethodGet, "/repos/zed-org/proofs", zed, "", nil)
		rig.clock.Advance(10 * time.Minute)
		closedAt := rig.clock.Now()

		if got, want := rig.closeWindows(t, `{"installations": ["7"]}`), []string{window("7", firstReset, 2, 0, 0, 0, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("POST /windows/github answered %q; want %q", got, want)
		}
		want := []string{
			window("7", firstReset, 2, 0, 0, 0, 1, false),
			window("7", closedAt.Add(time.Hour), 0, 0, 0, 0, 0, true),
			window("9", firstReset, 1, 0, 0, 0, 1, true),
		}
		if got := rig.listWindows(t); !slices.Equal(got, want) {
			t.Errorf("GET /windows/github answered %q; want %q", got, want)
		}
	})

	t.Run("a close the route cannot read closes nothing", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		rig.call(t, rig.tls, http.MethodGet, proofs, rig.mint(t, 7, ""), "", nil)
		for _, body := range []string{`{"installation": ["7"]}`, `{"installations": ["8"]}`, `{"installations": [7]}`, ``} {
			if status, answered := rig.windowRoute(t, http.MethodPost, body); status != http.StatusBadRequest {
				t.Errorf("POST /windows/github of %q answered %d %s; want 400", body, status, answered)
			}
		}
		if got, want := rig.listWindows(t), []string{window("7", firstReset, 1, 0, 0, 0, 1, true)}; !slices.Equal(got, want) {
			t.Errorf("GET /windows/github answered %q after the refused closes; want %q, still open", got, want)
		}
	})

	t.Run("GET /windows/github answers a window its reset ended as ended", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		rig.clock.Set(firstReset)
		if got, want := rig.listWindows(t), []string{window("7", firstReset, 1, 0, 0, 0, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("GET /windows/github at the reset answered %q; want %q", got, want)
		}
		rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		want := []string{window("7", firstReset, 1, 0, 0, 0, 1, false), window("7", firstReset.Add(time.Hour), 1, 0, 0, 0, 0, true)}
		if got := rig.listWindows(t); !slices.Equal(got, want) {
			t.Errorf("GET /windows/github after the next call answered %q; want %q", got, want)
		}
	})

	t.Run("a 304 and GET /rate_limit count no call", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{ETags: true})
		token := rig.mint(t, 7, "")
		first := rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		if revalidated := rig.call(t, rig.tls, http.MethodGet, proofs, token, "", http.Header{"If-None-Match": {first.header.Get("ETag")}}); revalidated.status != http.StatusNotModified {
			t.Fatalf("the GET naming the ETag answered %d; want 304", revalidated.status)
		}
		if read := rig.call(t, rig.tls, http.MethodGet, "/rate_limit", token, "", nil); read.status != http.StatusOK {
			t.Fatalf("GET /rate_limit answered %d; want 200", read.status)
		}
		if got, want := rig.closeWindows(t, `{"installations": []}`), []string{window("7", firstReset, 1, 0, 0, 0, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("POST /windows/github of every window answered %q; want %q, the one 200", got, want)
		}
	})

	t.Run("a window closed early answers the reset the stand sent for it, and the next resets an hour after the close", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		sent, err := strconv.ParseInt(rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil).header.Get(githubrate.HeaderReset), 10, 64)
		if err != nil {
			t.Fatalf("the answer carries no reset: %v", err)
		}
		rig.clock.Advance(20 * time.Minute)
		closedAt := rig.clock.Now()
		if got, want := rig.closeWindows(t, `{"installations": ["7"]}`), []string{window("7", time.Unix(sent, 0), 1, 0, 0, 0, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("POST /windows/github answered %q; want %q, the reset the stand sent", got, want)
		}
		next := rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		if got, want := limitsOf(next.header), wantLimits(githubrate.Core, capturedRateLimits.Resources[githubrate.Core].Limit, 1, closedAt.Add(time.Hour)); got != want {
			t.Errorf("the GET after the close carries %s; want %s, a new window reset an hour after the close", got, want)
		}
	})

	t.Run("a DELETE /installation/token to the stand served through AnswerCipherd counts in calls, writes, cipherd_calls and cipherd_writes", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		if revoked := rig.call(t, rig.plain, http.MethodDelete, "/installation/token", token, "", nil); revoked.status != http.StatusNoContent {
			t.Fatalf("the give-back to the plain stand answered %d %s; want 204", revoked.status, revoked.body)
		}
		if got, want := rig.closeWindows(t, `{"installations": ["7"]}`), []string{window("7", firstReset, 1, 1, 1, 1, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("POST /windows/github answered %q; want %q", got, want)
		}
	})

	t.Run("the same DELETE to the stand served through Answer counts in calls and writes alone", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		if revoked := rig.call(t, rig.tls, http.MethodDelete, "/installation/token", token, "", nil); revoked.status != http.StatusNoContent {
			t.Fatalf("the DELETE to github-tls answered %d %s; want 204", revoked.status, revoked.body)
		}
		if got, want := rig.closeWindows(t, `{"installations": ["7"]}`), []string{window("7", firstReset, 1, 1, 0, 0, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("POST /windows/github answered %q; want %q", got, want)
		}
	})

	t.Run("GET /app/installations and an access_tokens request signed with the App's JWT count in no calls, the second in mints", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		key, _ := githubtest.Key(t)
		jwt, err := githubappjwt.Sign("123456", key, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if listed := rig.call(t, rig.plain, http.MethodGet, "/app/installations", jwt, "", nil); listed.status != http.StatusOK || listed.header.Get(githubrate.HeaderUsed) != "" {
			t.Errorf("GET /app/installations answered %d with %s; want 200 and no limit header", listed.status, limitsOf(listed.header))
		}
		if minted := rig.call(t, rig.plain, http.MethodPost, "/app/installations/7/access_tokens", jwt, `{"permissions":{"metadata":"read"}}`, nil); minted.status != http.StatusCreated || minted.header.Get(githubrate.HeaderUsed) != "" {
			t.Errorf("the token request answered %d with %s; want 201 and no limit header", minted.status, limitsOf(minted.header))
		}
		if got, want := rig.closeWindows(t, `{"installations": ["7"]}`), []string{window("7", firstReset, 0, 0, 0, 0, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("POST /windows/github answered %q; want %q", got, want)
		}
	})
}
