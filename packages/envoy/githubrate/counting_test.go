package githubrate

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// recorder keeps every Call a Counter's recorder is told of (SetRecorder), in order.
type recorder struct {
	mu    sync.Mutex
	calls []Call
}

// recording sets a recorder on counter and answers it.
func recording(counter *Counter) *recorder {
	r := &recorder{}
	counter.SetRecorder(func(call Call) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.calls = append(r.calls, call)
	})
	return r
}

// take is every Call recorded since the last take, each with no Duration, since no test can name
// a round trip's time; an answered call recorded with none fails the test.
func (r *recorder) take(t *testing.T) []Call {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	calls := r.calls
	r.calls = nil
	for index := range calls {
		if calls[index].StatusClass != StatusError && calls[index].Duration <= 0 {
			t.Errorf("the answered call %+v was recorded with no duration", calls[index])
		}
		calls[index].Duration = 0
	}
	return calls
}

// wantCalls fails t unless the calls recorded since the last take are want, in order.
func (r *recorder) wantCalls(t *testing.T, what string, want ...Call) {
	t.Helper()
	if got := r.take(t); !slices.Equal(got, want) {
		t.Fatalf("%s: recorded\n%+v\nwant\n%+v", what, got, want)
	}
}

// A call the App's JWT signs (WithApp) is counted under the App, app-<id>, though it carries no
// registered token, and AppJWT counts each answered one by caller kind for the process's life. It
// holds no window: no installation's own counts take it, and a GraphQL answer to it costs no
// points. A 304 under the App is no call, as anywhere. The same request with no mark is counted
// under installation none, and a registered token's call is its installation's, marked or not.
func TestAnAppJWTAnswerIsCountedUnderTheApp(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	_, server := newLimitServer(t, byPath(reset))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	calls := recording(counter)
	client := &http.Client{Transport: counter.Transport(server.URL, nil)}
	app := func(caller string) context.Context {
		ctx := context.Background()
		if caller != "" {
			ctx = WithCaller(ctx, caller)
		}
		return WithApp(ctx, "4242")
	}

	callIn(t, client, app("rate_reading"), server.URL+"/app/installations?per_page=100&page=1", "Bearer app-jwt")
	callIn(t, client, app("webhook_redelivery"), server.URL+"/app/hook/deliveries?per_page=100", "Bearer app-jwt")
	callIn(t, client, app("webhook_redelivery"), server.URL+"/app/hook/deliveries/1/attempts", "Bearer app-jwt")
	callIn(t, client, app(""), server.URL+"/app/installations/101/access_tokens", "Bearer app-jwt")
	sendIn(t, client, app("rate_reading"), server.URL+"/app/installations", http.Header{
		"Authorization": {"Bearer app-jwt"}, "If-None-Match": {`"abc"`},
	})
	calls.wantCalls(t, "the App's calls",
		Call{Installation: "app-4242", Resource: Core, Caller: "rate_reading", StatusClass: "2xx", Status: http.StatusOK},
		Call{Installation: "app-4242", Resource: Core, Caller: "webhook_redelivery", StatusClass: "2xx", Status: http.StatusOK},
		Call{Installation: "app-4242", Resource: Core, Caller: "webhook_redelivery", StatusClass: "2xx", Status: http.StatusOK},
		Call{Installation: "app-4242", Resource: Core, Caller: Other, StatusClass: "2xx", Status: http.StatusOK},
	)
	wantCounts(t, "the App's calls by caller kind", counter.AppJWT(), map[string]int{"rate_reading": 1, "webhook_redelivery": 2, Other: 1})
	for _, installation := range []string{"app-4242", "101"} {
		core, graphql := counter.Own(installation)
		wantCounts(t, installation+"'s own core calls", core, map[string]int{})
		wantCounts(t, installation+"'s own graphql calls", graphql, map[string]int{})
	}

	callIn(t, client, app("rate_reading"), server.URL+"/graphql", "Bearer app-jwt")
	call(t, client, server.URL+"/app/installations", "Bearer app-jwt", "rate_reading")
	callIn(t, client, app("api"), server.URL+"/repos/acme/widgets/pulls/1", "Bearer ghs_first")
	calls.wantCalls(t, "a GraphQL answer to the App, an App call nothing marked, and a token's call in a marked context",
		Call{Installation: "app-4242", Resource: GraphQL, Caller: "rate_reading", StatusClass: "2xx", Status: http.StatusOK},
		Call{Installation: None, Resource: Core, Caller: "rate_reading", StatusClass: "2xx", Status: http.StatusOK},
		Call{Installation: "101", Resource: Core, Caller: "api", StatusClass: "2xx", Status: http.StatusOK},
	)
	wantCounts(t, "the App's calls after them", counter.AppJWT(), map[string]int{"rate_reading": 2, "webhook_redelivery": 2, Other: 1})
	_, _, appPoints, appBound := counter.OwnWithPoints("app-4242", false)
	wantCounts(t, "the App's GraphQL points", appPoints, map[string]int{})
	wantCounts(t, "the App's GraphQL point bound", appBound, map[string]int{})
	core, _ := counter.Own("101")
	wantCounts(t, "installation 101's own core calls", core, map[string]int{"api": 1})

	// AppJWT answers a copy: what a reader does with it changes no count.
	counter.AppJWT()["rate_reading"] = 40
	wantCounts(t, "the App's calls after a reader wrote its copy", counter.AppJWT(), map[string]int{"rate_reading": 2, "webhook_redelivery": 2, Other: 1})
}

// graphQLAnswer is the rate headers of the real GitHub GraphQL answer captured in testdata.
func graphQLAnswer(t *testing.T) http.Header {
	t.Helper()
	text, err := os.ReadFile("testdata/graphql-answer-headers.txt")
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{}
	for line := range strings.Lines(string(text)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, ": ")
		if !ok {
			t.Fatalf("the captured answer's line %q is no header", line)
		}
		header.Add(name, value)
	}
	return header
}

// A GraphQL answer to a registered token costs the points by which its X-RateLimit-Used rose over
// the largest used count its window held, from the real answer GitHub gave (testdata): the first
// answer of a window sets that count and costs none, an equal or a lower used count costs none,
// and the window holds each caller kind's points until a new window starts, whose first answer
// costs none again. An answer to the App's JWT or to a token nobody registered holds no window and
// costs none.
func TestGraphQLPointsAreTheChangeOfTheUsedCount(t *testing.T) {
	captured := graphQLAnswer(t)
	used, err := strconv.Atoi(captured.Get("X-RateLimit-Used"))
	reset, known := epoch(captured.Get("X-RateLimit-Reset"))
	if captured.Get("X-RateLimit-Resource") != GraphQL || err != nil || used <= 0 || !known {
		t.Fatalf("the captured answer %v names no GraphQL counter", captured)
	}
	var mu sync.Mutex
	answer := captured.Clone()
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		maps.Copy(w.Header(), answer)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"data":{"viewer":{"login":"example-app[bot]"}}}`)
	}})
	// answering makes GitHub's next answers the captured one with used and reset in its place.
	answering := func(used int, reset time.Time) {
		mu.Lock()
		defer mu.Unlock()
		answer = captured.Clone()
		answer.Set("X-RateLimit-Used", strconv.Itoa(used))
		answer.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
	}
	now := reset.Add(-30 * time.Minute)
	counter := NewCounterWithClock(func() time.Time { return now })
	counter.Register("ghs_first", "101")
	calls := recording(counter)
	client := &http.Client{Transport: counter.Transport(server.URL, nil)}
	points := func(what string, want ...int) {
		t.Helper()
		var got []int
		for _, call := range calls.take(t) {
			got = append(got, call.Points)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: the answers cost %v points, want %v", what, got, want)
		}
	}
	// spent is the GraphQL points installation's own calls cost in its window.
	spent := func(installation string) map[string]int {
		_, _, cost, _ := counter.OwnWithPoints(installation, false)
		return cost
	}

	call(t, client, server.URL+"/graphql", "Bearer ghs_first", "outbox")
	for _, step := range []struct {
		used   int
		caller string
	}{{used + 3, "outbox"}, {used + 8, "pull_request_reads"}, {used + 8, "outbox"}, {used + 6, "outbox"}, {used + 10, "outbox"}} {
		answering(step.used, reset)
		call(t, client, server.URL+"/graphql", "Bearer ghs_first", step.caller)
	}
	points("one window's answers", 0, 3, 5, 0, 0, 2)
	wantCounts(t, "the window's points", spent("101"), map[string]int{"outbox": 5, "pull_request_reads": 5})
	_, graphql := counter.Own("101")
	wantCounts(t, "the window's own calls", graphql, map[string]int{"outbox": 5, "pull_request_reads": 1})

	answering(used+20, reset)
	callIn(t, client, WithApp(WithCaller(context.Background(), "rate_reading"), "4242"), server.URL+"/graphql", "Bearer app-jwt")
	call(t, client, server.URL+"/graphql", "Bearer ghs_someone_else", "outbox")
	points("answers to the App and to a token nobody registered", 0, 0)
	wantCounts(t, "the window's points after them", spent("101"), map[string]int{"outbox": 5, "pull_request_reads": 5})

	next := reset.Add(time.Hour)
	now = reset.Add(time.Minute)
	wantCounts(t, "the points of a window that ended", spent("101"), map[string]int{})
	answering(4, next)
	call(t, client, server.URL+"/graphql", "Bearer ghs_first", "outbox")
	answering(9, next)
	call(t, client, server.URL+"/graphql", "Bearer ghs_first", "outbox")
	points("the next window's answers", 0, 5)
	wantCounts(t, "the next window's points", spent("101"), map[string]int{"outbox": 5})
	wantCounts(t, "another installation's points", spent("202"), map[string]int{})
}

// roundTripFunc is a RoundTripper of a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

// A client that reads an answer's body between CountingTransport and ReceiptTransport, as
// githubapp's classifier does, still records the call's Duration to the answer's headers, as Call
// says, and not through that read.
func TestACountedCallIsTimedToItsAnswersHeadersOverAReceiptLayer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		counter := NewCounter()
		calls := recording(counter)
		const headers, bodyRead = 7 * time.Millisecond, 300 * time.Millisecond
		network := roundTripFunc(func(*http.Request) (*http.Response, error) {
			time.Sleep(headers)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil
		})
		receipts := counter.ReceiptTransport(network)
		reading := roundTripFunc(func(request *http.Request) (*http.Response, error) {
			response, err := receipts.RoundTrip(request)
			time.Sleep(bodyRead)
			return response, err
		})
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.invalid/repos/acme/widgets", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := counter.CountingTransport("", reading).RoundTrip(request); err != nil {
			t.Fatal(err)
		}
		if len(calls.calls) != 1 || calls.calls[0].Duration != headers {
			t.Fatalf("recorded %+v, want one call timed to its headers (%v), excluding the %v body read", calls.calls, headers, bodyRead)
		}
	})
}

// A call a closed receipt stream refuses never reaches GitHub, so the counter counts nothing of it
// and tells its recorder nothing, though the refusal reaches the counting layer as an error.
func TestACallAClosedReceiptStreamRefusesIsNoCall(t *testing.T) {
	counter := NewCounter()
	calls := recording(counter)
	stream := NewReceiptStream(ProcessIdentity{Program: "dispatch", Process: "test"}, slog.New(slog.DiscardHandler), time.Now)
	counter.SetReceiptStream(stream)
	stream.Close()
	sent := false
	network := roundTripFunc(func(*http.Request) (*http.Response, error) {
		sent = true
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil
	})
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.invalid/repos/acme/widgets", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := counter.Transport("", network).RoundTrip(request); !errors.Is(err, errReceiptStreamClosed) || sent {
		t.Fatalf("a call after the stream closed: err = %v, sent = %v, want errReceiptStreamClosed and nothing sent", err, sent)
	}
	calls.wantCalls(t, "a call the closed stream refused")
}

// Every call is counted under the budget GitHub's X-RateLimit-Resource names, search as much as
// core, and under none where the answer names none; a call with no registered token under
// installation none; and a call that got no answer under status class error and resource none.
// The windows, and so the own counts, still hold the core and GraphQL answers of registered
// tokens alone. GET /rate_limit, which costs nothing, and a 304, which GitHub charges nothing for,
// are no call, and nothing records them.
func TestAnAnswerNamingAnotherResourceIsCountedUnderIt(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	_, server := newLimitServer(t, func(r *http.Request) (string, time.Time) {
		if r.URL.Path == "/meta" {
			return "", reset
		}
		return byPath(reset)(r)
	})
	notFound := refusingServer(t, http.StatusNotFound, http.Header{
		"X-Ratelimit-Resource": {Core}, "X-Ratelimit-Used": {"4214"}, "X-Ratelimit-Limit": {"15000"},
		"X-Ratelimit-Reset": {strconv.FormatInt(reset.Unix(), 10)},
	}, `{"message":"Not Found"}`)
	unavailable := refusingServer(t, http.StatusBadGateway, nil, `<html>`)
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	calls := recording(counter)
	client := &http.Client{Transport: counter.Transport(server.URL, nil)}

	call(t, client, server.URL+"/search/issues?q=is%3Apr", "Bearer ghs_first", "outbox")
	call(t, client, server.URL+"/meta", "Bearer ghs_first", "outbox")
	call(t, client, server.URL+"/repos/acme/widgets", "Bearer ghs_someone_else", "api")
	call(t, client, server.URL+"/repos/acme/widgets", "", "api")
	call(t, client, server.URL+"/rate_limit", "Bearer ghs_first", "rate_reading")
	send(t, client, server.URL+"/repos/acme/widgets/pulls/1", http.Header{
		"Authorization": {"Bearer ghs_first"}, "If-None-Match": {`"abc"`},
	}, "ci_reconcile")
	call(t, client, notFound+"/repos/acme/gone", "Bearer ghs_first", "api")
	call(t, client, unavailable+"/repos/acme/widgets", "Bearer ghs_first", "api")

	refused := errors.New("dial tcp: connection refused")
	broken := &http.Client{Transport: counter.Transport(server.URL, roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, refused }))}
	for _, path := range []string{"/repos/acme/widgets", "/rate_limit"} {
		request, err := http.NewRequestWithContext(WithCaller(context.Background(), "ci_reconcile"), http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer ghs_first")
		if response, err := broken.Do(request); !errors.Is(err, refused) {
			if response != nil {
				_ = response.Body.Close()
			}
			t.Fatalf("a call the transport refused answered %v, want its error", err)
		}
	}

	calls.wantCalls(t, "every call but GET /rate_limit and the 304",
		Call{Installation: "101", Resource: "search", Caller: "outbox", StatusClass: "2xx", Status: http.StatusOK},
		Call{Installation: "101", Resource: None, Caller: "outbox", StatusClass: "2xx", Status: http.StatusOK},
		Call{Installation: None, Resource: Core, Caller: "api", StatusClass: "2xx", Status: http.StatusOK},
		Call{Installation: None, Resource: Core, Caller: "api", StatusClass: "2xx", Status: http.StatusOK},
		Call{Installation: "101", Resource: Core, Caller: "api", StatusClass: "4xx", Status: http.StatusNotFound},
		Call{Installation: "101", Resource: None, Caller: "api", StatusClass: "5xx", Status: http.StatusBadGateway},
		Call{Installation: "101", Resource: None, Caller: "ci_reconcile", StatusClass: StatusError},
	)
	core, graphql := counter.Own("101")
	wantCounts(t, "installation 101's own core calls", core, map[string]int{"api": 1})
	wantCounts(t, "installation 101's own graphql calls", graphql, map[string]int{})
	core, graphql = counter.Own(None)
	wantCounts(t, "installation none's own core calls", core, map[string]int{})
	wantCounts(t, "installation none's own graphql calls", graphql, map[string]int{})
	wantCounts(t, "the App's calls", counter.AppJWT(), map[string]int{})
}
