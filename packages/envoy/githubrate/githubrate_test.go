package githubrate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// limitServer is a GitHub stand-in that answers every request 200 with the X-RateLimit-Resource
// and X-RateLimit-Reset headers answer names for it, the X-RateLimit-Used and -Limit headers
// beside them, and, at a path ending /rate_limit, a body whose resources.graphql holds graphql. A
// request that carries If-None-Match is answered 304 Not Modified with the same headers, as
// GitHub answers a conditional read of an unchanged answer.
type limitServer struct {
	mu     sync.Mutex
	answer func(*http.Request) (resource string, reset time.Time)
}

// graphql is what the stand-in's GET /rate_limit answers as resources.graphql.
var graphql = struct {
	Used, Limit int
	Reset       time.Time
}{Used: 812, Limit: 5000, Reset: time.Unix(1_900_000_600, 0).UTC()}

func newLimitServer(t *testing.T, answer func(*http.Request) (string, time.Time)) (*limitServer, *httptest.Server) {
	t.Helper()
	limits := &limitServer{answer: answer}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		limits.mu.Lock()
		resource, reset := limits.answer(r)
		limits.mu.Unlock()
		w.Header().Set("X-RateLimit-Resource", resource)
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.Header().Set("X-RateLimit-Used", "4213")
		w.Header().Set("X-RateLimit-Limit", "15000")
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/rate_limit") {
			_, _ = io.WriteString(w, `{"resources":{"core":{"limit":15000,"used":4213,"remaining":10787,"reset":1900000000},"graphql":{"limit":`+
				strconv.Itoa(graphql.Limit)+`,"used":`+strconv.Itoa(graphql.Used)+`,"remaining":4188,"reset":`+
				strconv.FormatInt(graphql.Reset.Unix(), 10)+`}}}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}})
	return limits, server
}

// answering answers every request with resource and reset.
func answering(resource string, reset time.Time) func(*http.Request) (string, time.Time) {
	return func(*http.Request) (string, time.Time) { return resource, reset }
}

// answerWith makes answer how the stand-in answers from its next request on.
func (s *limitServer) answerWith(answer func(*http.Request) (string, time.Time)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = answer
}

// byPath answers a request to a path holding "graphql" as the graphql counter, one holding
// "search" as the search counter, which no count takes, and every other request as core, each
// with reset.
func byPath(reset time.Time) func(*http.Request) (string, time.Time) {
	return func(r *http.Request) (string, time.Time) {
		if strings.Contains(r.URL.Path, "graphql") {
			return "graphql", reset
		}
		if strings.Contains(r.URL.Path, "search") {
			return "search", reset
		}
		return "core", reset
	}
}

// call sends GET url through client with authorization as its Authorization header, under
// caller when it is not empty, and reads the answer whole.
func call(t *testing.T, client *http.Client, url, authorization, caller string) http.Header {
	t.Helper()
	return send(t, client, url, http.Header{"Authorization": {authorization}}, caller)
}

// send is call with every header of header, for a request that carries more than a credential.
func send(t *testing.T, client *http.Client, url string, header http.Header, caller string) http.Header {
	t.Helper()
	ctx := context.Background()
	if caller != "" {
		ctx = WithCaller(ctx, caller)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		if len(values) > 0 && values[0] != "" {
			request.Header[name] = values
		}
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatal(err)
	}
	return response.Header
}

// ownTransport is a transport of the test's own, so that no other test server's Close reaches its
// connections (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
func ownTransport(t *testing.T) *http.Transport {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return transport
}

// sendWith sends method to url through client with token as its bearer, every header of header
// beside it and body as its body, under caller when it is not empty, reads the answer whole, and
// answers its status. The body is a strings.Reader, so the request can be sent again (GetBody).
func sendWith(t *testing.T, client *http.Client, method, url, token, caller, body string, header http.Header) int {
	t.Helper()
	ctx := context.Background()
	if caller != "" {
		ctx = WithCaller(ctx, caller)
	}
	var sent io.Reader
	if body != "" {
		sent = strings.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, url, sent)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	for name, values := range header {
		request.Header[name] = values
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatal(err)
	}
	return response.StatusCode
}

// capturedBody is the request body the capture name under testdata holds: every line after its
// first, which names the command it was captured with and when, less the newline that ends the
// file.
func capturedBody(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	command, body, ok := strings.Cut(string(data), "\n")
	if !ok || !strings.HasPrefix(command, "# ") {
		t.Fatalf("testdata/%s does not open with a # line naming its command", name)
	}
	return strings.TrimSuffix(body, "\n")
}

func wantCounts(t *testing.T, what string, got, want map[string]int) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s: Own answered a nil map; want an empty one", what)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func TestTransportCountsByInstallationCounterAndCaller(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	_, server := newLimitServer(t, byPath(reset))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	counter.Register("ghs_second", "202")
	client := &http.Client{Transport: counter.Transport(nil)}

	call(t, client, server.URL+"/repos/acme/widgets/pulls", "Bearer ghs_first", "outbox")
	call(t, client, server.URL+"/repos/acme/widgets/pulls/1", "token ghs_first", "outbox")
	call(t, client, server.URL+"/repos/acme/widgets/pulls/2", "Bearer ghs_first", "pull_request_reads")
	call(t, client, server.URL+"/graphql", "Bearer ghs_first", "")
	call(t, client, server.URL+"/search/issues", "Bearer ghs_first", "outbox")
	call(t, client, server.URL+"/repos/acme/widgets/pulls", "Bearer ghs_second", "outbox")

	core, graphql := counter.Own("101")
	wantCounts(t, "installation 101's core", core, map[string]int{"outbox": 2, "pull_request_reads": 1})
	wantCounts(t, "installation 101's graphql", graphql, map[string]int{"other": 1})
	core, graphql = counter.Own("202")
	wantCounts(t, "installation 202's core", core, map[string]int{"outbox": 1})
	wantCounts(t, "installation 202's graphql", graphql, map[string]int{})
	core, graphql = counter.Own("303")
	wantCounts(t, "installation 303's core", core, map[string]int{})
	wantCounts(t, "installation 303's graphql", graphql, map[string]int{})
}

// testCountsStartAgainAtANewReset is one installation's hour through a second's drift either way,
// the next hour, a late answer from the hour before, and an hour that ends with no call after it.
func testCountsStartAgainAtANewReset(t *testing.T) {
	first := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	second := first.Add(time.Hour)
	limits, server := newLimitServer(t, answering("core", first))
	counter := NewCounter()
	now := first.Add(-30 * time.Minute)
	counter.now = func() time.Time { return now }
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport(nil)}

	for _, row := range []struct {
		name   string
		reset  time.Time
		caller string
		want   map[string]int
	}{
		{"the first call", first, "outbox", map[string]int{"outbox": 1}},
		{"a reset drifting one second later", first.Add(time.Second), "outbox", map[string]int{"outbox": 2}},
		{"a reset drifting one second earlier", first.Add(-time.Second), "default_branch", map[string]int{"outbox": 2, "default_branch": 1}},
		{"the next hour", second, "outbox", map[string]int{"outbox": 1}},
		{"a late answer from the previous hour", first, "default_branch", map[string]int{"outbox": 1}},
	} {
		if row.reset.Equal(second) {
			now = first.Add(time.Second)
		}
		limits.mu.Lock()
		limits.answer = answering("core", row.reset)
		limits.mu.Unlock()
		call(t, client, server.URL+"/repos/acme/widgets/pulls", "Bearer ghs_first", row.caller)
		core, _ := counter.Own("101")
		wantCounts(t, row.name, core, row.want)
		if row.reset.Before(second) && !row.reset.Equal(first) {
			counter.now = func() time.Time { return first.Add(500 * time.Millisecond) }
			core, _ = counter.Own("101")
			wantCounts(t, "the window keeps the latest drifted expiry", core, row.want)
			counter.now = func() time.Time { return now }
		}
	}

	counter.now = func() time.Time { return second.Add(time.Second) }
	core, _ := counter.Own("101")
	wantCounts(t, "a window that expired without another call", core, map[string]int{})
}

// measuredReset is a reset GitHub answered, and measuredDrift the second by which its next answer
// for the same installation and counter named it later, within one hour.
const (
	measuredReset = 1795202520
	measuredDrift = 1795202521 - measuredReset
)

// Resets within five minutes of the window's first reset retain its calls. A non-idle answer
// outside that range conflicts until expiry; an idle answer moves no window at all.
func TestCountsStartAgainAtANewReset(t *testing.T) {
	t.Run("an hour's drift and the next hour", testCountsStartAgainAtANewReset)
	first := time.Unix(measuredReset, 0).UTC()
	for _, row := range []struct {
		name  string
		shift time.Duration
		idle  bool
		want  map[string]int
	}{
		{"a reset GitHub's measured second later", time.Duration(measuredDrift) * time.Second, false, map[string]int{"outbox": 2}},
		{"a reset 4 min 59 s later", 4*time.Minute + 59*time.Second, false, map[string]int{"outbox": 2}},
		{"a reset exactly 5 min later", 5 * time.Minute, false, map[string]int{"outbox": 2}},
		{"a reset 5 min 1 s later conflicts before expiry and keeps the window", 5*time.Minute + time.Second, false, map[string]int{"outbox": 1}},
		{"a reset 4 min 59 s earlier", -(4*time.Minute + 59*time.Second), false, map[string]int{"outbox": 2}},
		{"a reset exactly 5 min earlier", -5 * time.Minute, false, map[string]int{"outbox": 2}},
		{"a reset 5 min 1 s earlier conflicts before expiry and keeps the window", -(5*time.Minute + time.Second), false, map[string]int{"outbox": 1}},
		{"an idle answer moves no window before expiry", time.Hour, true, map[string]int{"outbox": 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			limits, path := newWindowServer(t)
			limits.set(first, 4213)
			counter := NewCounter()
			// Half an hour before the first reset, so neither window has expired when read.
			counter.now = func() time.Time { return first.Add(-30 * time.Minute) }
			counter.Register("ghs_first", "101")
			client := &http.Client{Transport: counter.Transport(nil)}
			call(t, client, path, "Bearer ghs_first", "outbox")
			used := 4213
			if row.idle {
				used = 0
			}
			limits.set(first.Add(row.shift), used)
			headers := call(t, client, path, "Bearer ghs_first", "outbox")
			core, _ := counter.Own("101")
			wantCounts(t, row.name, core, row.want)
			bucket, err := CoreBucket(headers)
			if err != nil {
				t.Fatal(err)
			}
			_, conflict := counter.Observe("101", Core, bucket)
			wantConflict := !row.idle && (row.shift > resetDrift || row.shift < -resetDrift)
			if wantConflict != (conflict != nil) {
				t.Fatalf("conflict = %v, want conflict %t", conflict, wantConflict)
			}
			limits.set(first, 4213)
			call(t, client, path, "Bearer ghs_first", "outbox")
			core, _ = counter.Own("101")
			wantCounts(t, "the third call is still in the first window", core, map[string]int{"outbox": row.want["outbox"] + 1})
		})
	}
}

// Idle answers neither establish nor move a window, and still count calls in a live window.
func TestIdleAnswersKeepTheEstablishedWindow(t *testing.T) {
	at := func(value string) time.Time {
		t.Helper()
		parsed, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	for _, sequence := range []struct {
		name, initial, reset, conflictAt, conflictReset, next string
		used                                                  int
	}{
		{"15:05 zero", "2026-11-30T14:55:03Z", "2026-11-30T15:35:25Z", "2026-11-30T15:05:08Z", "2026-11-30T16:05:07Z", "2026-11-30T16:35:25Z", 5076},
		{"16:12 zero", "2026-11-30T16:02:54Z", "2026-11-30T16:35:27Z", "2026-11-30T16:12:51Z", "2026-11-30T17:12:51Z", "2026-11-30T17:35:27Z", 3769},
		{"16:18 zero", "2026-11-30T16:02:54Z", "2026-11-30T16:35:27Z", "2026-11-30T16:18:37Z", "2026-11-30T17:18:36Z", "2026-11-30T17:35:27Z", 3769},
	} {
		t.Run(sequence.name, func(t *testing.T) {
			now, reset := at(sequence.initial), at(sequence.reset)
			var mu sync.Mutex
			responseReset, used := reset, sequence.used
			server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("X-RateLimit-Resource", Core)
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(responseReset.Unix(), 10))
				w.Header().Set("X-RateLimit-Used", strconv.Itoa(used))
				w.Header().Set("X-RateLimit-Limit", "15000")
				fmt.Fprint(w, `{}`)
			}})
			counter := NewCounter()
			counter.now = func() time.Time { return now }
			counter.Register("ghs_first", "101")
			client := &http.Client{Transport: counter.Transport(nil)}
			path := server.URL + "/repos/acme/widgets/actions/workflows?per_page=1"
			call(t, client, path, "Bearer ghs_first", "rate_reading")
			core, _ := counter.Own("101")
			wantCounts(t, "the established window", core, map[string]int{"rate_reading": 1})

			now = at(sequence.conflictAt)
			mu.Lock()
			responseReset, used = at(sequence.conflictReset), 0
			mu.Unlock()
			headers := call(t, client, path, "Bearer ghs_first", "idle_read")
			conflict, err := CoreBucket(headers)
			if err != nil {
				t.Fatal(err)
			}
			held, err := counter.Observe("101", Core, conflict)
			if err != nil {
				t.Fatalf("an idle answer is not a conflict: %v", err)
			}
			if !held.Reset.Equal(reset) || held.Used != sequence.used {
				t.Fatalf("conflict replaced the established counter: %+v", held)
			}
			core, _ = counter.Own("101")
			wantCounts(t, "the idle call remains in the established window", core, map[string]int{"rate_reading": 1, "idle_read": 1})

			mu.Lock()
			responseReset, used = reset, sequence.used+1
			mu.Unlock()
			call(t, client, path, "Bearer ghs_first", "api")
			held, err = counter.Observe("101", Core, Bucket{Used: 1, Limit: 15000, Reset: reset})
			if err != nil || held.Used != sequence.used+1 {
				t.Fatalf("the window lost its largest used count: %+v, %v", held, err)
			}
			core, _ = counter.Own("101")
			wantCounts(t, "the real window still counts", core, map[string]int{"rate_reading": 1, "idle_read": 1, "api": 1})

			// Control: an expired window does accept a non-idle answer from the real next hour.
			now = reset
			mu.Lock()
			responseReset, used = at(sequence.next), 1
			mu.Unlock()
			call(t, client, path, "Bearer ghs_first", "outbox")
			held, err = counter.Observe("101", Core, Bucket{Used: 1, Limit: 15000, Reset: at(sequence.next)})
			if err != nil || held.Used != 1 || !held.Reset.Equal(at(sequence.next)) {
				t.Fatalf("the next real hour: %+v, %v", held, err)
			}
			core, _ = counter.Own("101")
			wantCounts(t, "the next real hour", core, map[string]int{"outbox": 1})
		})
	}
}

func TestAnUnregisteredTokenIsNotCounted(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	_, server := newLimitServer(t, answering("core", reset))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport(nil)}

	// The App's JWT, a token nobody registered, no credential at all, and a registered token
	// under a scheme GitHub reads no token from.
	call(t, client, server.URL+"/app/installations", "Bearer app-jwt", "rate_reading")
	call(t, client, server.URL+"/repos/acme/widgets", "Bearer ghs_someone_else", "outbox")
	call(t, client, server.URL+"/repos/acme/widgets", "", "outbox")
	call(t, client, server.URL+"/repos/acme/widgets", "Basic ghs_first", "outbox")
	// GET /rate_limit costs nothing, so it is no call against the counter.
	call(t, client, server.URL+"/rate_limit", "Bearer ghs_first", "rate_reading")

	core, graphql := counter.Own("101")
	wantCounts(t, "core", core, map[string]int{})
	wantCounts(t, "graphql", graphql, map[string]int{})
}

// A registration lasts past the life GitHub gives an installation token, and no longer, whether
// or not anything registers another token after it: the count reads the registration's age
// itself. The window's reset is four hours out, so an empty count is the lapsed registration's
// and not a window that ended.
func TestARegistrationLapsesWithNoLaterRegister(t *testing.T) {
	registered := time.Now().Truncate(time.Second)
	_, server := newLimitServer(t, answering("core", registered.Add(4*time.Hour)))
	counter := NewCounter()
	counter.now = func() time.Time { return registered }
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport(nil)}

	counter.now = func() time.Time { return registered.Add(time.Hour) }
	call(t, client, server.URL+"/repos/acme/widgets", "Bearer ghs_first", "outbox")
	core, _ := counter.Own("101")
	wantCounts(t, "a token an hour old", core, map[string]int{"outbox": 1})

	counter.now = func() time.Time { return registered.Add(3 * time.Hour) }
	call(t, client, server.URL+"/repos/acme/widgets", "Bearer ghs_first", "outbox")
	core, _ = counter.Own("101")
	wantCounts(t, "a token three hours old", core, map[string]int{"outbox": 1})
}

// GitHub charges an authenticated conditional read that it answers 304 Not Modified nothing
// (its REST best practices), so no 304 is counted; the same read answered 200 is.
func TestANotModifiedAnswerIsNotCounted(t *testing.T) {
	_, server := newLimitServer(t, answering("core", time.Now().Add(time.Hour)))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport(nil)}

	call(t, client, server.URL+"/repos/acme/widgets/pulls/1", "Bearer ghs_first", "ci_reconcile")
	send(t, client, server.URL+"/repos/acme/widgets/pulls/1", http.Header{
		"Authorization": {"Bearer ghs_first"}, "If-None-Match": {`"abc"`},
	}, "ci_reconcile")
	core, _ := counter.Own("101")
	wantCounts(t, "a 200 and a 304", core, map[string]int{"ci_reconcile": 1})
}

// GET /rate_limit costs nothing, at GitHub's API root or at a GitHub Enterprise Server's /api/v3
// root, so neither is counted. A repository named rate_limit is a repository like any other: a read
// of it is charged and counted at either root, as is a read of a path under it.
func TestOnlyGitHubsRateLimitEndpointIsNotCounted(t *testing.T) {
	_, server := newLimitServer(t, answering("core", time.Now().Add(time.Hour)))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport(nil)}

	counted := 0
	for _, row := range []struct {
		path    string
		counted bool
	}{
		{"/rate_limit", false},
		{"/api/v3/rate_limit", false},
		{"/repos/acme/rate_limit", true},
		{"/api/v3/repos/acme/rate_limit", true},
		{"/repos/acme/widgets/contents/rate_limit", true},
		{"/api/v3/repos/acme/widgets", true},
	} {
		call(t, client, server.URL+row.path, "Bearer ghs_first", "rate_reading")
		if row.counted {
			counted++
		}
		want := map[string]int{}
		if counted > 0 {
			want["rate_reading"] = counted
		}
		core, _ := counter.Own("101")
		wantCounts(t, "after GET "+row.path, core, want)
	}
}

// Each installation's core and GraphQL windows start again at their own reset alone: the core
// window of one installation rolling into its next hour leaves that installation's GraphQL window
// and the other installation's core window counting where they were.
func TestTheCoreAndGraphQLWindowsOfTwoInstallationsRollApart(t *testing.T) {
	coreReset := time.Now().Add(20 * time.Minute).Truncate(time.Second)
	graphQLReset := coreReset.Add(25 * time.Minute)
	next := map[string]time.Time{"Bearer ghs_second": coreReset.Add(10 * time.Minute)}
	limits, server := newLimitServer(t, nil)
	limits.answer = func(r *http.Request) (string, time.Time) {
		installation := r.Header.Get("Authorization")
		if strings.Contains(r.URL.Path, "graphql") {
			return "graphql", graphQLReset
		}
		if reset, ok := next[installation]; ok {
			return "core", reset
		}
		return "core", coreReset
	}
	counter := NewCounter()
	now := coreReset.Add(-20 * time.Minute)
	counter.now = func() time.Time { return now }
	counter.Register("ghs_first", "101")
	counter.Register("ghs_second", "202")
	client := &http.Client{Transport: counter.Transport(nil)}
	for _, token := range []string{"Bearer ghs_first", "Bearer ghs_second"} {
		call(t, client, server.URL+"/repos/acme/widgets", token, "ci_reconcile")
		call(t, client, server.URL+"/graphql", token, "ci_reconcile")
	}

	limits.mu.Lock()
	next["Bearer ghs_first"] = coreReset.Add(time.Hour)
	limits.mu.Unlock()
	now = coreReset
	call(t, client, server.URL+"/repos/acme/widgets", "Bearer ghs_first", "api")
	call(t, client, server.URL+"/graphql", "Bearer ghs_first", "api")
	call(t, client, server.URL+"/repos/acme/widgets", "Bearer ghs_second", "api")

	core, graphql := counter.Own("101")
	wantCounts(t, "installation 101's core, rolled into its next hour", core, map[string]int{"api": 1})
	wantCounts(t, "installation 101's GraphQL, in the same hour", graphql, map[string]int{"ci_reconcile": 1, "api": 1})
	core, graphql = counter.Own("202")
	wantCounts(t, "installation 202's core, in the same hour", core, map[string]int{"ci_reconcile": 1, "api": 1})
	wantCounts(t, "installation 202's GraphQL", graphql, map[string]int{"ci_reconcile": 1})
}

// Calls counted from many goroutines at once, as a process's loops and requests make them, add up
// exactly: every call of every installation and kind, none lost and none counted twice.
func TestCallsCountedAtOnceAddUpExactly(t *testing.T) {
	_, server := newLimitServer(t, byPath(time.Now().Add(time.Hour)))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	counter.Register("ghs_second", "202")
	client := &http.Client{Transport: counter.Transport(nil)}
	const goroutines, calls = 8, 25
	var running sync.WaitGroup
	for worker := range goroutines {
		running.Go(func() {
			token := []string{"Bearer ghs_first", "Bearer ghs_second"}[worker%2]
			ctx := WithCaller(context.Background(), fmt.Sprintf("kind_%d", worker%4))
			for range calls {
				for _, path := range []string{"/repos/acme/widgets", "/graphql"} {
					request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
					if err != nil {
						t.Error(err)
						return
					}
					request.Header.Set("Authorization", token)
					response, err := client.Do(request)
					if err != nil {
						t.Error(err)
						return
					}
					_, _ = io.Copy(io.Discard, response.Body)
					response.Body.Close()
				}
			}
		})
	}
	running.Wait()
	for installation, kinds := range map[string]map[string]int{
		"101": {"kind_0": 2 * calls, "kind_2": 2 * calls},
		"202": {"kind_1": 2 * calls, "kind_3": 2 * calls},
	} {
		core, graphql := counter.Own(installation)
		wantCounts(t, "installation "+installation+"'s core", core, kinds)
		wantCounts(t, "installation "+installation+"'s GraphQL", graphql, kinds)
	}
}

// Next's contract: its caller passes only the resets it has not yet read in their last minute
// (InLastMinute at the read that named each). A reset in the future and within LastMinute of now
// is due at once; otherwise the earliest reset less BeforeReset, when that comes first, is due
// with beforeReset true; otherwise the next reading is an Interval out. A reset the caller already
// read in its last minute is not passed, so it asks for nothing, whatever a later header names it
// as: the last row is the caller's whose every reset was read there, drift and all.
func TestNextReadsInTheLastMinuteBeforeAReset(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	soon := now.Add(5 * time.Minute)
	_, server := newLimitServer(t, answering("core", soon))
	headers := call(t, http.DefaultClient, server.URL+"/repos/acme/widgets/actions/workflows?per_page=1", "Bearer ghs_first", "")
	core, err := CoreBucket(headers)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name        string
		resets      []time.Time
		at          time.Time
		beforeReset bool
		lead        time.Duration
	}{
		{"a reset inside the interval", []time.Time{now.Add(40 * time.Minute), core.Reset, {}}, soon.Add(-BeforeReset), true, 0},
		{"no reset inside the interval", []time.Time{now.Add(40 * time.Minute)}, now.Add(Interval), false, 0},
		{"a reset just outside the last minute", []time.Time{now.Add(70 * time.Second)}, now.Add(25 * time.Second), true, 0},
		{"a reset in its last minute, not yet read in it", []time.Time{now.Add(30 * time.Second)}, now, true, 0},
		{"a reset at the last minute's boundary", []time.Time{now.Add(LastMinute)}, now, true, 0},
		{"a reset in its last minute beside a later one", []time.Time{now.Add(5 * time.Minute), now.Add(20 * time.Second)}, now, true, 0},
		{"a reset at now", []time.Time{now}, now.Add(Interval), false, 0},
		{"a reset that passed", []time.Time{now.Add(-time.Second)}, now.Add(Interval), false, 0},
		{"no reset the caller has not read in its last minute", nil, now.Add(Interval), false, 0},
		{"a reset with a one-minute lead", []time.Time{now.Add(62 * time.Second)}, now.Add(2 * time.Second), true, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var at time.Time
			var beforeReset bool
			function := "Next"
			if tc.lead == 0 {
				at, beforeReset = Next(now, tc.resets)
			} else {
				function = "NextWithin"
				at, beforeReset = NextWithin(now, tc.resets, tc.lead)
			}
			if !at.Equal(tc.at) || beforeReset != tc.beforeReset {
				t.Fatalf("%s = %v, %v; want %v, %v", function, at, beforeReset, tc.at, tc.beforeReset)
			}
		})
	}
}

// A reading is in its last minute by its own resets alone, which a line's before_reset is: in one
// pass, the reading of an installation whose core reset is 40 s out is in it, and the reading of
// another whose resets are an hour and two out is not, though the first's reset is in the same
// pass. The rows hold the window's edges.
func TestInLastMinuteUsesTheReadingsOwnReset(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	for _, row := range []struct {
		name   string
		resets []time.Time
		want   bool
	}{
		{"no reset", nil, false},
		{"an absent reset", []time.Time{{}}, false},
		{"a passed reset", []time.Time{now.Add(-time.Second)}, false},
		{"at the reset", []time.Time{now}, false},
		{"in the last minute", []time.Time{now.Add(50 * time.Second)}, true},
		{"at the last minute's boundary", []time.Time{now.Add(time.Minute)}, true},
		{"outside the last minute", []time.Time{now.Add(70 * time.Second)}, false},
		{"only GraphQL is in its last minute", []time.Time{now.Add(time.Hour), now.Add(30 * time.Second)}, true},
	} {
		if got := InLastMinute(now, row.resets...); got != row.want {
			t.Errorf("%s: InLastMinute = %t, want %t", row.name, got, row.want)
		}
	}
	inIt := []time.Time{now.Add(40 * time.Second), now.Add(time.Hour)}
	another := []time.Time{now.Add(time.Hour), now.Add(2 * time.Hour)}
	if !InLastMinute(now, inIt...) || InLastMinute(now, another...) {
		t.Errorf("in one pass, the reading in its last minute is %t and the other %t, want true and false",
			InLastMinute(now, inIt...), InLastMinute(now, another...))
	}
}

func TestWriteIsOneJSONRecord(t *testing.T) {
	reset := time.Unix(1_900_000_000, 0).UTC()
	_, server := newLimitServer(t, answering("core", reset))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport(nil)}
	call(t, client, server.URL+"/repos/acme/widgets/pulls", "Bearer ghs_first", "outbox")
	sendWith(t, client, http.MethodPost, server.URL+"/repos/acme/widgets/issues/1/comments", "ghs_first", "outbox", `{"body":"Merged."}`, nil)
	core, err := CoreBucket(call(t, client, server.URL+"/repos/acme/widgets/actions/workflows?per_page=1", "Bearer ghs_first", "rate_reading"))
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodGet, server.URL+"/rate_limit", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	graphQL, err := GraphQLBucket(body)
	if err != nil {
		t.Fatal(err)
	}
	core.Own, graphQL.Own = counter.Own("101")
	core.OwnWrites, graphQL.OwnWrites = counter.OwnWrites("101")

	var out logtest.Buffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	Write(log, Reading{
		Program: "daemon", Process: "legion-acme-daemon-0", Project: "ACME",
		AppID: "4242", AppSlug: "example-app",
		Owner: "acme", InstallationID: "101", Installations: 3,
		Permissions: map[string]string{"contents": "read", "checks": "write", "metadata": "read"},
		BeforeReset: true,
		Core:        core, GraphQL: graphQL,
	})
	Write(log, Reading{
		Program: "dispatch", Process: "dispatch-0",
		AppID: "4242", AppSlug: "example-app",
		Owner: "widgets-inc", InstallationID: "202", Installations: 3,
		Error: "mint a token for installation 202: GitHub answered 403",
	})
	Write(log, Reading{
		Program: "dispatch", Process: "dispatch-0",
		AppID: "4242", AppSlug: "example-app",
		Error: "list the App's installations: GitHub answered 503",
	})

	lines := logtest.JSONLines(t, out.String())
	if len(lines) != 3 {
		t.Fatalf("Write wrote %d lines, want one for each reading:\n%s", len(lines), out.String())
	}
	read, failed, unlisted := lines[0], lines[1], lines[2]
	want := map[string]any{
		"msg": "github_rate_reading", "level": "INFO",
		"program": "daemon", "process": "legion-acme-daemon-0", "project": "ACME",
		"app_id": "4242", "app_slug": "example-app",
		"owner": "acme", "installation_id": "101", "installations": float64(3),
		"permissions":  map[string]any{"contents": "read", "checks": "write", "metadata": "read"},
		"before_reset": true,
		"core_used":    float64(4213), "core_limit": float64(15000), "core_reset": "2030-03-17T17:46:40Z",
		"core_own":        map[string]any{"outbox": float64(2), "rate_reading": float64(1)},
		"core_own_writes": map[string]any{"outbox": float64(1)},
		"graphql_used":    float64(812), "graphql_limit": float64(5000), "graphql_reset": "2030-03-17T17:56:40Z",
		"graphql_own": map[string]any{}, "graphql_own_writes": map[string]any{},
	}
	delete(read, "time")
	assertRecord(t, read, want)

	// A failed reading of a listed installation names its permissions too, as an empty object
	// where the list named none.
	delete(failed, "time")
	assertRecord(t, failed, map[string]any{
		"msg": "github_rate_reading", "level": "INFO",
		"program": "dispatch", "process": "dispatch-0", "project": "",
		"app_id": "4242", "app_slug": "example-app",
		"owner": "widgets-inc", "installation_id": "202", "installations": float64(3),
		"permissions":  map[string]any{},
		"before_reset": false,
		"error":        "mint a token for installation 202: GitHub answered 403",
	})

	// A line that names no installation, a failed list's, has no permissions to name.
	delete(unlisted, "time")
	assertRecord(t, unlisted, map[string]any{
		"msg": "github_rate_reading", "level": "INFO",
		"program": "dispatch", "process": "dispatch-0", "project": "",
		"app_id": "4242", "app_slug": "example-app",
		"owner": "", "installation_id": "", "installations": float64(0),
		"before_reset": false,
		"error":        "list the App's installations: GitHub answered 503",
	})
}

func assertRecord(t *testing.T, got, want map[string]any) {
	t.Helper()
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("record\n got %s\nwant %s", gotJSON, wantJSON)
	}
}

func TestTheCountersAreReadFromGitHubsAnswers(t *testing.T) {
	headers := http.Header{}
	headers.Set("X-RateLimit-Resource", "core")
	headers.Set("X-RateLimit-Used", "7")
	headers.Set("X-RateLimit-Limit", "5000")
	headers.Set("X-RateLimit-Reset", "1900000000")
	core, err := CoreBucket(headers)
	if err != nil {
		t.Fatal(err)
	}
	if core.Used != 7 || core.Limit != 5000 || !core.Reset.Equal(time.Unix(1_900_000_000, 0)) {
		t.Fatalf("CoreBucket = %+v", core)
	}

	for _, tc := range []struct{ name, header, value string }{
		{"another counter", "X-RateLimit-Resource", "search"},
		{"no used count", "X-RateLimit-Used", ""},
		{"a negative used count", "X-RateLimit-Used", "-1"},
		{"no limit", "X-RateLimit-Limit", ""},
		{"a reset that is no epoch second", "X-RateLimit-Reset", "soon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broken := headers.Clone()
			broken.Set(tc.header, tc.value)
			if _, err := CoreBucket(broken); err == nil {
				t.Fatalf("CoreBucket read %s=%q as a reading", tc.header, tc.value)
			}
		})
	}

	if _, err := GraphQLBucket([]byte(`{"resources":{"core":{"limit":5000,"used":1,"reset":1900000000}}}`)); err == nil {
		t.Fatal("GraphQLBucket read an answer with no resources.graphql as a reading")
	}
	if _, err := GraphQLBucket([]byte(`not json`)); err == nil {
		t.Fatal("GraphQLBucket read an answer that is not JSON as a reading")
	}

	// RateLimitBuckets reads both counters of one answer, and refuses one that lacks either.
	both := `{"resources":{"core":{"limit":15000,"used":4213,"remaining":10787,"reset":1900000000},"graphql":{"limit":5000,"used":0,"remaining":5000,"reset":1900000600}}}`
	core, graphQL, err := RateLimitBuckets([]byte(both))
	if err != nil || core.Used != 4213 || core.Limit != 15000 || !core.Reset.Equal(time.Unix(1_900_000_000, 0)) ||
		graphQL.Used != 0 || graphQL.Limit != 5000 || !graphQL.Reset.Equal(time.Unix(1_900_000_600, 0)) {
		t.Fatalf("RateLimitBuckets = %+v, %+v, %v", core, graphQL, err)
	}
	for _, body := range []string{
		`{"resources":{"core":{"limit":5000,"used":1,"reset":1900000000}}}`,
		`{"resources":{"graphql":{"limit":5000,"used":1,"reset":1900000000}}}`,
		`{"resources":{"core":{"limit":5000,"reset":1900000000},"graphql":{"limit":5000,"used":1,"reset":1900000000}}}`,
		`not json`,
	} {
		if _, _, err := RateLimitBuckets([]byte(body)); err == nil {
			t.Errorf("RateLimitBuckets read %s as a reading of both counters", body)
		}
	}
}

func TestGraphQLBucketRefusesAnAbsentOrNegativeUsedCount(t *testing.T) {
	for _, body := range []string{
		`{"resources":{"graphql":{"limit":5000,"reset":1900000000}}}`,
		`{"resources":{"graphql":{"limit":5000,"used":null,"reset":1900000000}}}`,
		`{"resources":{"graphql":{"limit":5000,"used":-1,"reset":1900000000}}}`,
	} {
		if _, err := GraphQLBucket([]byte(body)); err == nil {
			t.Errorf("GraphQLBucket accepted an unreported or negative used count: %s", body)
		}
	}
	if bucket, err := GraphQLBucket([]byte(`{"resources":{"graphql":{"limit":5000,"used":0,"reset":1900000000}}}`)); err != nil || bucket.Used != 0 {
		t.Errorf("GraphQLBucket refused a reported zero: %+v, %v", bucket, err)
	}
}

// refusingServer answers every request with status, header and body, as GitHub answers a request
// it refuses.
func refusingServer(t *testing.T, status int, header http.Header, body string) string {
	t.Helper()
	return githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		for name, values := range header {
			w.Header()[name] = values
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}}).URL
}

// A secondary limit GitHub answers a registered token with is noted for that token's installation
// until the end GitHub asked for, from the answer alone: a 403 or 429 whose message names the
// secondary limit, whatever X-RateLimit-Remaining says, or, with requests remaining, one that
// carries Retry-After, is a 429, or whose message names a rate limit. The wait is Retry-After,
// else the reset when no requests remain, else a minute. A primary limit, no requests remaining
// and no secondary wording, is not noted, since its refusal still names the spent counter;
// neither is a 403 that is a refusal and no limit, nor an answer to a token nobody registered.
// A body the noting read is still the caller's to read whole.
func TestASecondaryLimitIsNotedForItsInstallationFromGitHubsAnswer(t *testing.T) {
	now := time.Unix(measuredReset, 0).UTC().Add(-30 * time.Minute)
	secondary := `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	refusal := `{"message":"Resource not accessible by integration"}`
	primary := `{"message":"API rate limit exceeded for installation ID 101."}`
	for _, row := range []struct {
		name        string
		status      int
		header      http.Header
		body, token string
		want        time.Duration
		noted       bool
	}{
		{"a 403 with Retry-After", http.StatusForbidden, http.Header{"Retry-After": {"120"}, "X-Ratelimit-Remaining": {"4000"}}, secondary, "ghs_first", 2 * time.Minute, true},
		{"a 429 with Retry-After", http.StatusTooManyRequests, http.Header{"Retry-After": {"30"}, "X-Ratelimit-Remaining": {"4000"}}, secondary, "ghs_first", 30 * time.Second, true},
		{"a 403 naming a secondary limit with no Retry-After", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"4000"}}, secondary, "ghs_first", time.Minute, true},
		{"a 429 with no Retry-After", http.StatusTooManyRequests, http.Header{"X-Ratelimit-Remaining": {"12"}}, `{}`, "ghs_first", time.Minute, true},
		{"a 403 naming the secondary limit with no requests remaining", http.StatusForbidden, http.Header{"Retry-After": {"120"}, "X-Ratelimit-Remaining": {"0"}}, secondary, "ghs_first", 2 * time.Minute, true},
		{"a 403 with no requests remaining", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}}, primary, "ghs_first", 0, false},
		{"a 429 with no requests remaining", http.StatusTooManyRequests, http.Header{"X-Ratelimit-Remaining": {"0"}}, primary, "ghs_first", 0, false},
		{"a 403 that refuses and is no limit", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"4000"}}, refusal, "ghs_first", 0, false},
		{"a 403 with Retry-After to a token nobody registered", http.StatusForbidden, http.Header{"Retry-After": {"120"}, "X-Ratelimit-Remaining": {"4000"}}, secondary, "ghs_someone_else", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			url := refusingServer(t, row.status, row.header, row.body)
			counter := NewCounter()
			counter.now = func() time.Time { return now }
			counter.Register("ghs_first", "101")
			client := &http.Client{Transport: counter.Transport(nil)}
			request, err := http.NewRequest(http.MethodGet, url+"/repos/acme/widgets/actions/workflows?per_page=1", nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+row.token)
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil || string(body) != row.body {
				t.Errorf("the caller read %q, %v; want GitHub's whole body %q", body, err, row.body)
			}
			until := counter.SecondaryUntil("101")
			if !row.noted {
				if !until.IsZero() || len(counter.secondary) != 0 {
					t.Errorf("SecondaryUntil = %s and the Counter noted %v, want nothing noted", until, counter.secondary)
				}
				return
			}
			if want := now.Add(row.want); !until.Equal(want) {
				t.Errorf("SecondaryUntil = %s, want %s, %s after the answer", until, want, row.want)
			}
			if other := counter.SecondaryUntil("202"); !other.IsZero() {
				t.Errorf("another installation's SecondaryUntil = %s, want none", other)
			}
		})
	}
}

// A later secondary limit that asks for less never shortens one already noted: the end noted is
// the latest any answer asked for.
func TestASecondaryLimitNotedIsNeverShortened(t *testing.T) {
	now := time.Unix(measuredReset, 0).UTC().Add(-30 * time.Minute)
	long := refusingServer(t, http.StatusForbidden, http.Header{"Retry-After": {"300"}, "X-Ratelimit-Remaining": {"4000"}}, `{}`)
	short := refusingServer(t, http.StatusForbidden, http.Header{"Retry-After": {"10"}, "X-Ratelimit-Remaining": {"4000"}}, `{}`)
	counter := NewCounter()
	counter.now = func() time.Time { return now }
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport(nil)}
	call(t, client, long+"/repos/acme/widgets", "Bearer ghs_first", "api")
	call(t, client, short+"/repos/acme/widgets", "Bearer ghs_first", "api")
	if until, want := counter.SecondaryUntil("101"), now.Add(5*time.Minute); !until.Equal(want) {
		t.Errorf("SecondaryUntil = %s, want the longer limit's end %s", until, want)
	}
}

// A line's error is held to ErrorLimit bytes, as a recorded GitHub read's cause is: a refusal
// carries GitHub's whole body, up to a megabyte, which a log store cuts or drops. It is cut at a
// whole character, so its head is a prefix of the error and no broken character is written, and
// ends with the length it was cut from; a shorter error is written whole. The two long errors put
// their two-byte characters at odd and at even offsets, so one of them would be cut inside a
// character wherever the limit falls.
func TestWriteHoldsTheErrorToItsLimit(t *testing.T) {
	for _, prefix := range []string{"GET /repos/acme/widgets: status 502: ", "GET /repos/acme/widgets: status 502:  "} {
		long := prefix + strings.Repeat("é", 1<<19)
		var out logtest.Buffer
		Write(slog.New(slog.NewJSONHandler(&out, nil)), Reading{Program: "dispatch", InstallationID: "101", Error: long})
		lines := logtest.JSONLines(t, out.String())
		if len(lines) != 1 {
			t.Fatalf("Write wrote %d lines, want 1", len(lines))
		}
		cut, _ := lines[0]["error"].(string)
		marker := " … (cut from " + strconv.Itoa(len(long)) + " bytes)"
		head, marked := strings.CutSuffix(cut, marker)
		if len(cut) > ErrorLimit || !marked || !strings.HasPrefix(long, head) || len(head) < ErrorLimit-len(marker)-1 {
			t.Errorf("the %d-byte error is written as %d bytes ending %q, want at most %d: a prefix of it cut at a whole character, then %q",
				len(long), len(cut), cut[max(0, len(cut)-40):], ErrorLimit, marker)
		}
		if !utf8.ValidString(cut) {
			t.Error("the cut error is not valid UTF-8")
		}
	}
	var out logtest.Buffer
	Write(slog.New(slog.NewJSONHandler(&out, nil)), Reading{Program: "dispatch", InstallationID: "101", Error: "short"})
	if lines := logtest.JSONLines(t, out.String()); len(lines) != 1 || lines[0]["error"] != "short" {
		t.Errorf("the short error is written as %v, want it whole", lines)
	}
}

// The Counter counts a content write beside each answered call that is one (ContentWrite): a REST
// POST, PATCH, PUT or DELETE, and a POST to GitHub's GraphQL endpoint whose operation is a
// mutation, the one operationName names or else the document's only one, read from the body's
// first GraphQLPeek bytes. A body whose operation that read cannot name counts as a write, so the
// count of writes is never short. A write counts only where its call does: under a registered
// token, and not on a 304. The two captured bodies are gh's own (testdata). The body the rule
// reads reaches GitHub whole, and whole again where the client sends it again at a redirect.
func TestTheCounterCountsContentWritesByKind(t *testing.T) {
	const caller = "airlock:GITHUB_WRITE:legion-implementer"
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	_, server := newLimitServer(t, byPath(reset))
	transport := ownTransport(t)
	one, none := map[string]int{caller: 1}, map[string]int{}
	both := `query Q { viewer { login } } mutation M { __typename }`
	for _, row := range []struct {
		name, method, path, token, body string
		header                          http.Header
		core, coreWrites                map[string]int
		graphQL, graphQLWrites          map[string]int
	}{
		{"a REST GET is a call and no write", http.MethodGet, "/repos/acme/widgets/pulls/1", "ghs_first", "", nil, one, none, none, none},
		{"a REST POST is a write", http.MethodPost, "/repos/acme/widgets/issues/1/comments", "ghs_first", `{"body":"Merged."}`, nil, one, one, none, none},
		{"a REST PATCH is a write", http.MethodPatch, "/repos/acme/widgets/pulls/1", "ghs_first", `{"state":"closed"}`, nil, one, one, none, none},
		{"a REST PUT is a write", http.MethodPut, "/repos/acme/widgets/pulls/1/merge", "ghs_first", `{"merge_method":"squash"}`, nil, one, one, none, none},
		{"a REST DELETE is a write", http.MethodDelete, "/installation/token", "ghs_first", "", nil, one, one, none, none},
		{"a GraphQL mutation is a GraphQL write", http.MethodPost, "/graphql", "ghs_first", `{"query":"mutation { __typename }"}`, nil, none, none, one, one},
		{"a GraphQL query is a GraphQL call and no write", http.MethodPost, "/graphql", "ghs_first", `{"query":"query { viewer { login } }"}`, nil, none, none, one, none},
		{"the mutation operationName names beside a query is a write", http.MethodPost, "/graphql", "ghs_first", `{"query":"` + both + `","operationName":"M"}`, nil, none, none, one, one},
		{"the query operationName names beside a mutation is no write", http.MethodPost, "/graphql", "ghs_first", `{"query":"` + both + `","operationName":"Q"}`, nil, none, none, one, none},
		{"a query whose operation lies past the first 64 KiB is a write", http.MethodPost, "/graphql", "ghs_first",
			`{"padding":"` + strings.Repeat("x", GraphQLPeek) + `","query":"query { viewer { login } }"}`, nil, none, none, one, one},
		{"gh pr view's query, as gh sends it, is no write", http.MethodPost, "/graphql", "ghs_first", capturedBody(t, "graphql-query.txt"), nil, none, none, one, none},
		{"gh's mutation that changes nothing, as gh sends it, is a write", http.MethodPost, "/graphql", "ghs_first", capturedBody(t, "graphql-mutation.txt"), nil, none, none, one, one},
		{"a write under a token nobody registered counts nothing", http.MethodPost, "/repos/acme/widgets/issues/1/comments", "ghs_someone_else", `{"body":"Merged."}`, nil, none, none, none, none},
		{"a write GitHub answers 304 counts nothing", http.MethodPatch, "/repos/acme/widgets/pulls/1", "ghs_first", `{"state":"closed"}`, http.Header{"If-None-Match": {`"abc"`}}, none, none, none, none},
	} {
		t.Run(row.name, func(t *testing.T) {
			counter := NewCounter()
			counter.Register("ghs_first", "101")
			client := &http.Client{Transport: counter.Transport(transport)}
			sendWith(t, client, row.method, server.URL+row.path, row.token, caller, row.body, row.header)
			core, graphQL := counter.Own("101")
			coreWrites, graphQLWrites := counter.OwnWrites("101")
			wantCounts(t, "the core calls", core, row.core)
			wantCounts(t, "the core writes", coreWrites, row.coreWrites)
			wantCounts(t, "the GraphQL calls", graphQL, row.graphQL)
			wantCounts(t, "the GraphQL writes", graphQLWrites, row.graphQLWrites)
		})
	}

	t.Run("a 70 KiB GraphQL body reaches GitHub byte for byte, and again at a redirect", func(t *testing.T) {
		body := `{"query":"mutation { __typename }","padding":"` + strings.Repeat("x", 70<<10) + `"}`
		var mu sync.Mutex
		var received []string
		redirecting := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			read, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the body of %s %s: %v", r.Method, r.URL.Path, err)
			}
			mu.Lock()
			received = append(received, r.URL.Path+" "+string(read))
			mu.Unlock()
			w.Header().Set(HeaderResource, GraphQL)
			w.Header().Set(HeaderReset, strconv.FormatInt(reset.Unix(), 10))
			w.Header().Set(HeaderUsed, "7")
			w.Header().Set(HeaderLimit, "5000")
			if r.URL.Path == "/graphql" {
				w.Header().Set("Location", "/api/graphql")
				w.WriteHeader(http.StatusTemporaryRedirect)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"__typename":"Mutation"}}`)
		}})
		counter := NewCounter()
		counter.Register("ghs_first", "101")
		client := &http.Client{Transport: counter.Transport(transport)}
		if status := sendWith(t, client, http.MethodPost, redirecting.URL+"/graphql", "ghs_first", caller, body, nil); status != http.StatusOK {
			t.Fatalf("the redirected POST answered %d, want 200", status)
		}
		mu.Lock()
		defer mu.Unlock()
		if want := []string{"/graphql " + body, "/api/graphql " + body}; !slices.Equal(received, want) {
			var got []string
			for _, request := range received {
				path, sent, _ := strings.Cut(request, " ")
				got = append(got, fmt.Sprintf("%s: %d bytes, whole %t", path, len(sent), sent == body))
			}
			t.Errorf("GitHub received %v; want the %d-byte body whole at /graphql and again at /api/graphql", got, len(body))
		}
		// Both answers count, each a write: a read of the body's first 64 KiB names no operation.
		_, graphQL := counter.Own("101")
		_, graphQLWrites := counter.OwnWrites("101")
		wantCounts(t, "the GraphQL calls", graphQL, map[string]int{caller: 2})
		wantCounts(t, "the GraphQL writes", graphQLWrites, map[string]int{caller: 2})
	})
}

// TestOwnCountsKeepsCallsAndWritesInOneWindow: the clock crosses the reset at its second read.
// One snapshot reads that clock once and returns both counters' calls and writes together;
// separate OwnWrites and Own reads would return old writes beside empty calls. The next snapshot
// is at the reset and returns neither. The returned maps belong to the caller, not the Counter.
func TestOwnCountsKeepsCallsAndWritesInOneWindow(t *testing.T) {
	reset := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	reads := 0
	counter := NewCounterWithClock(func() time.Time {
		reads++
		if reads == 1 {
			return reset.Add(-time.Nanosecond)
		}
		return reset
	})
	for _, resource := range []string{Core, GraphQL} {
		counter.counts[window{installation: "101", counter: resource}] = &counted{
			reset: reset, byKind: map[string]int{"writer": 2}, writes: map[string]int{"writer": 1},
		}
	}
	core, graphQL := counter.OwnCounts("101")
	for _, bucket := range []Bucket{core, graphQL} {
		wantCounts(t, "the calls before the reset", bucket.Own, map[string]int{"writer": 2})
		wantCounts(t, "the writes before the reset", bucket.OwnWrites, map[string]int{"writer": 1})
		for caller, writes := range bucket.OwnWrites {
			if writes > bucket.Own[caller] {
				t.Errorf("%s's %d writes exceed its %d calls", caller, writes, bucket.Own[caller])
			}
		}
		bucket.Own["writer"], bucket.OwnWrites["writer"] = 99, 99
	}
	if reads != 1 {
		t.Errorf("one snapshot read the clock %d times, want once", reads)
	}
	for key, held := range counter.counts {
		if held.byKind["writer"] != 2 || held.writes["writer"] != 1 {
			t.Errorf("changing the snapshot changed %s's counts to %v writes %v", key.counter, held.byKind, held.writes)
		}
	}
	core, graphQL = counter.OwnCounts("101")
	for _, bucket := range []Bucket{core, graphQL} {
		wantCounts(t, "the calls at the reset", bucket.Own, map[string]int{})
		wantCounts(t, "the writes at the reset", bucket.OwnWrites, map[string]int{})
	}
}

// A Counter says on ResetLearned each time a counted answer moves a window's reset later: the
// first answer of a window, and one that names its reset a second later, as GitHub's drift does.
// An answer that names the reset the window holds, or a second earlier, says nothing, and neither
// does a call the Counter does not count. The channel has one slot and the Counter never waits on
// it: two moves before the reader takes the first are one signal.
func TestResetLearnedSaysEachMoveOfAResetLater(t *testing.T) {
	reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	limits, server := newLimitServer(t, answering(Core, reset))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport(ownTransport(t))}
	learned := func() bool {
		select {
		case <-counter.ResetLearned():
			return true
		default:
			return false
		}
	}
	for _, row := range []struct {
		name  string
		reset time.Time
		token string
		want  bool
	}{
		{"the first answer of a window", reset, "ghs_first", true},
		{"an answer naming the reset the window holds", reset, "ghs_first", false},
		{"an answer naming it a second earlier", reset.Add(-time.Second), "ghs_first", false},
		{"an answer naming it a second later", reset.Add(time.Second), "ghs_first", true},
		{"a call under a token nobody registered", reset.Add(time.Hour), "ghs_someone_else", false},
	} {
		limits.answerWith(answering(Core, row.reset))
		call(t, client, server.URL+"/repos/acme/widgets/pulls/1", "Bearer "+row.token, "api")
		if got := learned(); got != row.want {
			t.Errorf("%s: ResetLearned said %t, want %t", row.name, got, row.want)
		}
	}
	for _, later := range []time.Duration{2 * time.Second, 3 * time.Second} {
		limits.answerWith(answering(Core, reset.Add(later)))
		call(t, client, server.URL+"/repos/acme/widgets/pulls/1", "Bearer ghs_first", "api")
	}
	if !learned() || learned() {
		t.Error("two moves before the reader took the first said nothing, or said it twice; want one signal")
	}
}

// meterRig is a Counter on a clock the test moves, counting the calls of installation 101's token
// to a stand-in GitHub whose answers name, on both counters (byPath), the reset the test sets.
type meterRig struct {
	now     time.Time
	counter *Counter
	limits  *limitServer
	url     string
	client  *http.Client
}

// newMeterRig is a meterRig at start whose stand-in answers reset; keep says whether its Counter
// keeps its ended windows, as githubmeter's does (KeepEndedWindows).
func newMeterRig(t *testing.T, start, reset time.Time, keep bool) *meterRig {
	t.Helper()
	limits, server := newLimitServer(t, byPath(reset))
	rig := &meterRig{now: start, limits: limits, url: server.URL}
	rig.counter = NewCounterWithClock(func() time.Time { return rig.now })
	if keep {
		rig.counter.KeepEndedWindows()
	}
	rig.counter.Register("ghs_first", "101")
	rig.client = &http.Client{Transport: rig.counter.Transport(ownTransport(t))}
	return rig
}

// at moves the clock to now and the stand-in's answers to reset.
func (r *meterRig) at(now, reset time.Time) {
	r.now = now
	r.limits.answerWith(byPath(reset))
}

// get is one REST read of caller's.
func (r *meterRig) get(t *testing.T, caller string) {
	t.Helper()
	sendWith(t, r.client, http.MethodGet, r.url+"/repos/acme/proofs/keys", "ghs_first", caller, "", nil)
}

// post is one REST write of caller's.
func (r *meterRig) post(t *testing.T, caller string) {
	t.Helper()
	sendWith(t, r.client, http.MethodPost, r.url+"/repos/acme/proofs/statuses/abc123", "ghs_first", caller, `{"state":"success"}`, nil)
}

// graphQL is one POST /graphql of caller's, body its body.
func (r *meterRig) graphQL(t *testing.T, caller, body string) {
	t.Helper()
	sendWith(t, r.client, http.MethodPost, r.url+"/graphql", "ghs_first", caller, body, nil)
}

// line is the line Write logs for reading once the Counter has filled it for its installation
// (Fill), as githubmeter writes every line: the line as written, and decoded without its time.
func (r *meterRig) line(t *testing.T, reading Reading) (string, map[string]any) {
	t.Helper()
	r.counter.Fill(reading.InstallationID, &reading)
	var out logtest.Buffer
	Write(slog.New(slog.NewJSONHandler(&out, nil)), reading)
	lines := logtest.JSONLines(t, out.String())
	if len(lines) != 1 {
		t.Fatalf("Write wrote %d lines, want one:\n%s", len(lines), out.String())
	}
	delete(lines[0], "time")
	return strings.TrimSpace(out.String()), lines[0]
}

// lineKeys is the keys of the JSON object text, in the order they were written.
func lineKeys(t *testing.T, text string) []string {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(text))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		t.Fatalf("%s is no JSON object: %v", text, err)
	}
	var keys []string
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			t.Fatalf("read a key of %s: %v", text, err)
		}
		keys = append(keys, key.(string))
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("read the value of %v in %s: %v", key, text, err)
		}
	}
	return keys
}

// checkKeys holds that the JSON object text holds the keys want, in that order, and no others.
func checkKeys(t *testing.T, what, text string, want []string) {
	t.Helper()
	if got := lineKeys(t, text); !slices.Equal(got, want) {
		t.Fatalf("%s holds the keys\n %v\nwant\n %v", what, got, want)
	}
}

// checkEndedKeys holds that each window of both ended lists of the line text is an object of
// reset, own and own_writes, in that order.
func checkEndedKeys(t *testing.T, text string) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &fields); err != nil {
		t.Fatal(err)
	}
	for _, list := range []string{"core_ended", "graphql_ended"} {
		var windows []json.RawMessage
		if err := json.Unmarshal(fields[list], &windows); err != nil || len(windows) == 0 {
			t.Fatalf("%s is %s, want a list of windows: %v", list, fields[list], err)
		}
		for _, window := range windows {
			if got := lineKeys(t, string(window)); !slices.Equal(got, []string{"reset", "own", "own_writes"}) {
				t.Errorf("a window of %s holds the keys %v, want reset, own and own_writes", list, got)
			}
		}
	}
}

// endedWindow is one window of a line's ended list as the line decodes.
func endedWindow(reset time.Time, own, writes map[string]any) map[string]any {
	return map[string]any{"reset": reset.Format(time.RFC3339), "own": own, "own_writes": writes}
}

// The keys of a cipherd line, in the order of the spec's Design, "The line", after the JSON
// handler's own three.
var (
	cipherdIdentity = []string{"time", "level", "msg", "program", "process", "incarnation", "seq", "final", "project",
		"app_id", "app_slug", "owner", "installation_id", "installations", "permissions", "before_reset"}
	cipherdQuota     = []string{"core_used", "core_limit", "core_reset", "graphql_used", "graphql_limit", "graphql_reset"}
	cipherdOwn       = []string{"core_own", "core_own_writes", "graphql_own", "graphql_own_writes"}
	cipherdOwnResets = []string{"core_own_reset", "graphql_own_reset"}
	cipherdEnded     = []string{"core_ended", "graphql_ended"}
)

// A cipherd line (a Reading with an Incarnation) holds the fields of the spec's Design, "The line",
// and no others, in that order, each of its type: the identity, with the incarnation, the seq from
// 1 and final, true on the stop line alone; GitHub's quota; the own calls and content writes of
// both counters, as objects of consumer to number; the reset of the window each counter's own
// counts count in, where they are not empty, as GitHub's answers to those calls named it; mints;
// and the windows that ended since the last line, as lists of reset, own and own_writes. A reading
// whose quota read failed holds error and none of the six quota fields, never a zero, and still
// the own counts, their resets, mints and the ended windows; its own resets are those of the
// windows its calls were counted in, not the reset its core read answered. A line whose own counts
// are empty holds no own reset, and one where no window ended no ended list. A daemon reading's
// line keeps its own form, with the two write fields, and never holds mints.
func TestWriteLogsTheCipherdLineShape(t *testing.T) {
	const airlock, cipherd = "airlock:GITHUB_WRITE:legion-implementer", "cipherd"
	const mutation, query = `{"query":"mutation { __typename }"}`, `{"query":"query { viewer { login } }"}`
	first := time.Date(2026, 12, 7, 12, 30, 0, 0, time.UTC)
	second, third := first.Add(time.Hour), first.Add(2*time.Hour)
	at := func(reset time.Time) string { return reset.Format(time.RFC3339) }
	rig := newMeterRig(t, first.Add(-30*time.Minute), first, true)
	rig.get(t, airlock)
	rig.post(t, airlock)
	rig.graphQL(t, cipherd, mutation)
	rig.at(first.Add(time.Second), second)
	rig.get(t, airlock)
	rig.post(t, airlock)
	rig.get(t, cipherd)
	rig.graphQL(t, cipherd, query)

	mints := func(n int) *int { return &n }
	identity := Reading{
		Program: "cipherd", Process: "cipherd-0", Incarnation: "6f1c2a9d4e7b40c58a3f2e1d0c9b8a76",
		AppID: "4242", AppSlug: "example-app", Owner: "acme", InstallationID: "101", Installations: 2,
		Permissions: map[string]string{"contents": "write", "metadata": "read"},
	}
	want := func(seq int, final bool, fields map[string]any) map[string]any {
		record := map[string]any{
			"level": "INFO", "msg": Msg, "program": "cipherd", "process": "cipherd-0", "incarnation": identity.Incarnation,
			"seq": float64(seq), "final": final, "project": "", "app_id": "4242", "app_slug": "example-app",
			"owner": "acme", "installation_id": "101", "installations": float64(2),
			"permissions": map[string]any{"contents": "write", "metadata": "read"}, "before_reset": false,
		}
		maps.Copy(record, fields)
		return record
	}

	read := identity
	read.Seq, read.Mints = 1, mints(2)
	read.Core = Bucket{Used: 4213, Limit: 15000, Reset: second}
	read.GraphQL = Bucket{Used: 812, Limit: 5000, Reset: second.Add(10 * time.Minute)}
	text, line := rig.line(t, read)
	checkKeys(t, "a read line", text, slices.Concat(cipherdIdentity, cipherdQuota, cipherdOwn, cipherdOwnResets, []string{"mints"}, cipherdEnded))
	checkEndedKeys(t, text)
	assertRecord(t, line, want(1, false, map[string]any{
		"core_used": float64(4213), "core_limit": float64(15000), "core_reset": at(second),
		"graphql_used": float64(812), "graphql_limit": float64(5000), "graphql_reset": at(second.Add(10 * time.Minute)),
		"core_own": map[string]any{airlock: float64(2), cipherd: float64(1)}, "core_own_writes": map[string]any{airlock: float64(1)},
		"graphql_own": map[string]any{cipherd: float64(1)}, "graphql_own_writes": map[string]any{},
		"core_own_reset": at(second), "graphql_own_reset": at(second),
		"mints":         float64(2),
		"core_ended":    []any{endedWindow(first, map[string]any{airlock: float64(2)}, map[string]any{airlock: float64(1)})},
		"graphql_ended": []any{endedWindow(first, map[string]any{cipherd: float64(1)}, map[string]any{cipherd: float64(1)})},
	}))

	// The next window, then a reading whose GraphQL read failed after its core read answered a
	// reset that no call was counted under.
	rig.at(second.Add(time.Second), third)
	rig.post(t, airlock)
	rig.graphQL(t, cipherd, mutation)
	failed := identity
	failed.Seq, failed.Mints = 2, mints(1)
	failed.Core = Bucket{Used: 4300, Limit: 15000, Reset: third.Add(3 * time.Minute)}
	failed.Error = "read the GraphQL counter: GET /rate_limit: context deadline exceeded"
	text, line = rig.line(t, failed)
	checkKeys(t, "a failed reading's line", text, slices.Concat(cipherdIdentity, []string{"error"}, cipherdOwn, cipherdOwnResets, []string{"mints"}, cipherdEnded))
	checkEndedKeys(t, text)
	assertRecord(t, line, want(2, false, map[string]any{
		"error":    failed.Error,
		"core_own": map[string]any{airlock: float64(1)}, "core_own_writes": map[string]any{airlock: float64(1)},
		"graphql_own": map[string]any{cipherd: float64(1)}, "graphql_own_writes": map[string]any{cipherd: float64(1)},
		"core_own_reset": at(third), "graphql_own_reset": at(third),
		"mints":         float64(1),
		"core_ended":    []any{endedWindow(second, map[string]any{airlock: float64(2), cipherd: float64(1)}, map[string]any{airlock: float64(1)})},
		"graphql_ended": []any{endedWindow(second, map[string]any{cipherd: float64(1)}, map[string]any{})},
	}))

	// The next line of the installation, where no window ended since the last.
	again := identity
	again.Seq, again.Mints = 3, mints(0)
	again.Core = Bucket{Used: 4301, Limit: 15000, Reset: third}
	again.GraphQL = Bucket{Used: 820, Limit: 5000, Reset: third}
	text, _ = rig.line(t, again)
	checkKeys(t, "a line where no window ended", text, slices.Concat(cipherdIdentity, cipherdQuota, cipherdOwn, cipherdOwnResets, []string{"mints"}))

	// The stop line of an installation with no call of the process's own.
	idle := identity
	idle.Owner, idle.InstallationID, idle.Seq, idle.Final, idle.Mints = "globex", "202", 1, true, mints(0)
	idle.Core = Bucket{Used: 10, Limit: 15000, Reset: third}
	idle.GraphQL = Bucket{Used: 3, Limit: 5000, Reset: third}
	text, line = rig.line(t, idle)
	checkKeys(t, "a stop line with no own call", text, slices.Concat(cipherdIdentity, cipherdQuota, cipherdOwn, []string{"mints"}))
	assertRecord(t, line, want(1, true, map[string]any{
		"owner": "globex", "installation_id": "202",
		"core_used": float64(10), "core_limit": float64(15000), "core_reset": at(third),
		"graphql_used": float64(3), "graphql_limit": float64(5000), "graphql_reset": at(third),
		"core_own": map[string]any{}, "core_own_writes": map[string]any{}, "graphql_own": map[string]any{}, "graphql_own_writes": map[string]any{},
		"mints": float64(0),
	}))

	// A daemon reading's line, whatever its Mints holds.
	var out logtest.Buffer
	Write(slog.New(slog.NewJSONHandler(&out, nil)), Reading{
		Program: "daemon", Process: "legion-acme-daemon-0", Project: "ACME", AppID: "4242", AppSlug: "example-app",
		Owner: "acme", InstallationID: "101", Installations: 2, Permissions: map[string]string{"metadata": "read"},
		Core:    Bucket{Used: 4213, Limit: 15000, Reset: third, Own: map[string]int{"outbox": 2}, OwnWrites: map[string]int{"outbox": 1}},
		GraphQL: Bucket{Used: 812, Limit: 5000, Reset: third, Own: map[string]int{"other": 1}},
		Mints:   mints(4),
	})
	text = strings.TrimSpace(out.String())
	checkKeys(t, "a daemon reading's line", text, []string{"time", "level", "msg", "program", "process", "project", "app_id", "app_slug",
		"owner", "installation_id", "installations", "permissions", "before_reset",
		"core_used", "core_limit", "core_reset", "core_own", "core_own_writes", "graphql_used", "graphql_limit", "graphql_reset", "graphql_own", "graphql_own_writes"})
	line = logtest.JSONLines(t, text)[0]
	delete(line, "time")
	assertRecord(t, line, map[string]any{
		"level": "INFO", "msg": Msg, "program": "daemon", "process": "legion-acme-daemon-0", "project": "ACME",
		"app_id": "4242", "app_slug": "example-app", "owner": "acme", "installation_id": "101", "installations": float64(2),
		"permissions": map[string]any{"metadata": "read"}, "before_reset": false,
		"core_used": float64(4213), "core_limit": float64(15000), "core_reset": at(third),
		"core_own": map[string]any{"outbox": float64(2)}, "core_own_writes": map[string]any{"outbox": float64(1)},
		"graphql_used": float64(812), "graphql_limit": float64(5000), "graphql_reset": at(third),
		"graphql_own": map[string]any{"other": float64(1)}, "graphql_own_writes": map[string]any{},
	})
}

// A counter's window ends when the clock passes its reset, whether or not a call comes after it,
// and a Counter made to keep ended windows (KeepEndedWindows, githubmeter's) keeps each, with its
// reset and its final own calls and writes by consumer, until a line takes it: the next line built
// for the installation with Fill and Write, as githubmeter builds each, carries every window that
// ended since the last, oldest first, whatever its reading did, and no later line carries it
// again. A Counter that keeps none, the daemon's and Dispatch's, holds none.
func TestAnEndedWindowIsKeptUntilALineCarriesIt(t *testing.T) {
	const airlock, cipherd = "airlock:GITHUB_WRITE:legion-implementer", "cipherd"
	first := time.Date(2026, 12, 7, 12, 30, 0, 0, time.UTC)
	second, third := first.Add(time.Hour), first.Add(2*time.Hour)
	at := func(reset time.Time) string { return reset.Format(time.RFC3339) }
	reading := func(seq int, failure string) Reading {
		return Reading{Program: "cipherd", Process: "cipherd-0", Incarnation: "6f1c2a9d4e7b40c58a3f2e1d0c9b8a76", Seq: seq, InstallationID: "101", Error: failure}
	}
	// checkLine holds that each field of want is line's, nil for a field line must not hold.
	checkLine := func(t *testing.T, line, want map[string]any) {
		t.Helper()
		for field, value := range want {
			got, present := line[field]
			if value == nil {
				if present {
					t.Errorf("the line holds %s %v, want none: %v", field, got, line)
				}
				continue
			}
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(value)
			if !present || !bytes.Equal(gotJSON, wantJSON) {
				t.Errorf("the line's %s is %s, want %s: %v", field, gotJSON, wantJSON, line)
			}
		}
	}
	noQuota := func(fields map[string]any) map[string]any {
		for _, field := range cipherdQuota {
			fields[field] = nil
		}
		return fields
	}

	t.Run("an idle first reading after a reset holds the ended window", func(t *testing.T) {
		rig := newMeterRig(t, first.Add(-30*time.Minute), first, true)
		rig.get(t, airlock)
		rig.post(t, airlock)
		rig.at(first.Add(2*time.Minute), second)
		// GitHub's quota read answers both counters idle: no call has begun their next windows.
		read := reading(1, "")
		idle := Bucket{Used: 0, Limit: 15000, Reset: first.Add(2*time.Minute + time.Hour)}
		var err error
		if read.Core, err = rig.counter.Observe("101", Core, idle); err != nil {
			t.Fatal(err)
		}
		if read.GraphQL, err = rig.counter.Observe("101", GraphQL, idle); err != nil {
			t.Fatal(err)
		}
		_, line := rig.line(t, read)
		checkLine(t, line, map[string]any{
			"core_used": float64(0), "core_own": map[string]any{}, "core_own_writes": map[string]any{}, "core_own_reset": nil,
			"core_ended":    []any{endedWindow(first, map[string]any{airlock: float64(2)}, map[string]any{airlock: float64(1)})},
			"graphql_ended": nil,
		})
	})

	t.Run("two resets during one secondary hold are both on the skipped reading's line, oldest first", func(t *testing.T) {
		rig := newMeterRig(t, first.Add(-30*time.Minute), first, true)
		rig.get(t, airlock)
		rig.post(t, airlock)
		rig.at(first.Add(time.Second), second)
		rig.get(t, airlock)
		rig.post(t, cipherd)
		rig.at(second.Add(time.Second), third)
		rig.get(t, airlock)
		failure := "GitHub's secondary limit holds the installation until " + at(third.Add(-30*time.Minute))
		_, line := rig.line(t, reading(1, failure))
		checkLine(t, line, noQuota(map[string]any{
			"error": failure,
			"core_ended": []any{
				endedWindow(first, map[string]any{airlock: float64(2)}, map[string]any{airlock: float64(1)}),
				endedWindow(second, map[string]any{airlock: float64(1), cipherd: float64(1)}, map[string]any{cipherd: float64(1)}),
			},
			"core_own": map[string]any{airlock: float64(1)}, "core_own_writes": map[string]any{}, "core_own_reset": at(third),
		}))
	})

	t.Run("an error line holds the ended window and the own counts", func(t *testing.T) {
		rig := newMeterRig(t, first.Add(-30*time.Minute), first, true)
		rig.get(t, airlock)
		rig.post(t, airlock)
		rig.at(first.Add(time.Second), second)
		rig.post(t, airlock)
		failure := "read the core counter: GitHub answered 502"
		_, line := rig.line(t, reading(1, failure))
		checkLine(t, line, noQuota(map[string]any{
			"error":      failure,
			"core_ended": []any{endedWindow(first, map[string]any{airlock: float64(2)}, map[string]any{airlock: float64(1)})},
			"core_own":   map[string]any{airlock: float64(1)}, "core_own_writes": map[string]any{airlock: float64(1)}, "core_own_reset": at(second),
		}))
	})

	t.Run("a window carried once is not carried again", func(t *testing.T) {
		rig := newMeterRig(t, first.Add(-30*time.Minute), first, true)
		rig.get(t, airlock)
		rig.at(first.Add(time.Second), second)
		rig.post(t, airlock)
		_, line := rig.line(t, reading(1, ""))
		checkLine(t, line, map[string]any{"core_ended": []any{endedWindow(first, map[string]any{airlock: float64(1)}, map[string]any{})}})
		_, line = rig.line(t, reading(2, ""))
		checkLine(t, line, map[string]any{"core_ended": nil, "core_own": map[string]any{airlock: float64(1)}, "core_own_reset": at(second)})
		if core, graphQL := rig.counter.Ended("101"); len(core) != 0 || len(graphQL) != 0 {
			t.Errorf("Ended answers %v and %v after a line carried the window, want none", core, graphQL)
		}
	})

	t.Run("a counter that keeps no ended window holds none", func(t *testing.T) {
		rig := newMeterRig(t, first.Add(-30*time.Minute), first, false)
		rig.get(t, airlock)
		rig.post(t, airlock)
		rig.at(first.Add(time.Second), second)
		rig.get(t, airlock)
		rig.at(second.Add(time.Second), third)
		// The daemon and Dispatch never take ended windows with Ended or Fill.
		if len(rig.counter.ended) != 0 {
			t.Errorf("the Counter holds the ended windows %v, want none", rig.counter.ended)
		}
		if core, graphQL := rig.counter.Ended("101"); core != nil || graphQL != nil {
			t.Errorf("Ended answers %v and %v, want none", core, graphQL)
		}
		_, line := rig.line(t, reading(1, ""))
		checkLine(t, line, map[string]any{"core_ended": nil, "graphql_ended": nil})
	})
}
