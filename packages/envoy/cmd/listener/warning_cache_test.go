package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

type warningLookup struct {
	mu      sync.Mutex
	info    *nats.StreamInfo
	err     error
	calls   atomic.Int64
	filters map[string]int
	issued  chan context.Context
	release <-chan struct{}
}

func (f *warningLookup) StreamInfo(_ string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	var ctx context.Context
	var filter string
	for _, opt := range opts {
		if value, ok := opt.(nats.ContextOpt); ok {
			ctx = value.Context
		}
		if value, ok := opt.(*nats.StreamInfoRequest); ok {
			filter = value.SubjectsFilter
		}
	}
	f.calls.Add(1)
	f.mu.Lock()
	if f.filters == nil {
		f.filters = make(map[string]int)
	}
	f.filters[filter]++
	info, err := f.info, f.err
	f.mu.Unlock()
	if f.issued != nil {
		f.issued <- ctx
	}
	if f.release != nil {
		<-f.release
	}
	return info, err
}

func warningDeps(t *testing.T, lookup streamInfoLookup) (*listenerDeps, *clocktest.Fake) {
	t.Helper()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	fake := clocktest.New(time.Now())
	return onStillClock(&listenerDeps{client: client, registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, client), streamName: "notifications", streamInfo: lookup, repositoryWarnings: &repositoryWarningCache{}}, fake), fake
}

func warningFor(t *testing.T, deps *listenerDeps, topic string) string {
	t.Helper()
	return singleRepositoryWarning(t, subscribeWarnings(t, deps, topic))
}

func singleRepositoryWarning(t *testing.T, warnings []string) string {
	t.Helper()
	if len(warnings) == 0 {
		return ""
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings = %q; want exactly one repository warning", warnings)
	}
	return warnings[0]
}

func registrationWarning(t *testing.T, answer *httptest.ResponseRecorder) string {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("subscribe: status %d, body %s", answer.Code, answer.Body.String())
	}
	var response struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.NewDecoder(answer.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	return singleRepositoryWarning(t, response.Warnings)
}

func TestUnwiredRepositoryWarningReadsEachRepositoryOncePerAge(t *testing.T) {
	t.Parallel()
	lookup := &warningLookup{}
	deps, fake := warningDeps(t, lookup)
	const topic = "notifications.github.example-org.example-repo.pr.>"
	start := fake.Now()
	first := subscribeWarnings(t, deps, topic)
	if len(first) != 1 || !strings.Contains(first[0], "no GitHub event for example-org/example-repo") {
		t.Fatalf("first warnings = %q", first)
	}
	// The session registers again every 90 seconds; each registration inside ten minutes of the
	// first reads the kept answer.
	for elapsed := 90 * time.Second; elapsed < 10*time.Minute; elapsed += 90 * time.Second {
		fake.Set(start.Add(elapsed))
		if got := subscribeWarnings(t, deps, topic); fmt.Sprint(got) != fmt.Sprint(first) {
			t.Fatalf("kept warnings %s after the first registration = %q; want %q", elapsed, got, first)
		}
		if got := lookup.calls.Load(); got != 1 {
			t.Fatalf("stream-info calls %s after the first registration = %d; want 1", elapsed, got)
		}
	}
	fake.Set(start.Add(10*time.Minute + time.Millisecond))
	subscribeWarnings(t, deps, topic)
	if got := lookup.calls.Load(); got != 2 {
		t.Fatalf("calls at ten minutes and a millisecond = %d; want 2", got)
	}
}

func TestAFailedWiringLookupIsMadeAgainAfterOneMinute(t *testing.T) {
	t.Parallel()
	lookup := &warningLookup{err: errors.New("stream unavailable")}
	deps, fake := warningDeps(t, lookup)
	const topic = "notifications.github.example-org.failed-repo.pr.>"
	want := "could not verify GitHub wiring for example-org/failed-repo: stream unavailable"
	if got := warningFor(t, deps, topic); got != want {
		t.Fatalf("warning = %q; want %q", got, want)
	}
	fake.Advance(time.Minute - time.Millisecond)
	if got := warningFor(t, deps, topic); got != want {
		t.Fatalf("kept failure = %q; want %q", got, want)
	}
	if got := lookup.calls.Load(); got != 1 {
		t.Fatalf("calls before failure age = %d; want 1", got)
	}
	fake.Advance(2 * time.Millisecond)
	warningFor(t, deps, topic)
	if got := lookup.calls.Load(); got != 2 {
		t.Fatalf("calls a millisecond past the failure age = %d; want 2", got)
	}
}

func TestTwoRepositoriesAreCachedApart(t *testing.T) {
	t.Parallel()
	for _, pair := range [][][2]string{
		{{"example-org", "alpha"}, {"example-org", "beta"}},
		{{"first-org", "same-name"}, {"second-org", "same-name"}},
		{{"ab", "c"}, {"a", "bc"}},
	} {
		t.Run(fmt.Sprint(pair), func(t *testing.T) {
			lookup := &warningLookup{}
			deps, _ := warningDeps(t, lookup)
			for range 2 {
				for _, repo := range pair {
					warnings := subscribeWarnings(t, deps, "notifications.github."+repo[0]+"."+repo[1]+".pr.>")
					if len(warnings) != 1 || !strings.Contains(warnings[0], repo[0]+"/"+repo[1]) {
						t.Fatalf("%v warnings = %q", repo, warnings)
					}
				}
			}
			lookup.mu.Lock()
			defer lookup.mu.Unlock()
			for _, repo := range pair {
				if got := lookup.filters["notifications.github."+repo[0]+"."+repo[1]+".>"]; got != 1 {
					t.Errorf("%v calls = %d; want its one lookup, reused by its second registration", repo, got)
				}
			}
		})
	}
}

// warningWaitContext reports when the caller starts selecting on its own cancellation.
type warningWaitContext struct {
	context.Context
	once    sync.Once
	waiting chan<- struct{}
}

func (c *warningWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { c.waiting <- struct{}{} })
	return c.Context.Done()
}

func TestRegistrationsOfOneRepositoryAtOnceShareOneLookup(t *testing.T) {
	t.Parallel()
	t.Run("core joining", func(t *testing.T) {
		release := make(chan struct{})
		var once sync.Once
		t.Cleanup(func() { once.Do(func() { close(release) }) })
		lookup := &warningLookup{issued: make(chan context.Context, 10), release: release}
		deps, _ := warningDeps(t, lookup)
		waiting := make(chan struct{}, 10)
		answers := make(chan string, 10)
		for range 10 {
			ctx := &warningWaitContext{Context: testwait.Context(t), waiting: waiting}
			go func() {
				answers <- unwiredRepositoryWarning(ctx, deps, "notifications.github.example-org.shared-repo.pr.>", logging.New("test"))
			}()
		}
		for range 10 {
			testwait.Receive(t, "each registration to wait while the repository lookup is held", waiting)
		}
		testwait.Receive(t, "the shared stream-info lookup to be issued", lookup.issued)
		once.Do(func() { close(release) })
		want := "no GitHub event for example-org/shared-repo in the stream's retention window; is the App installed there?"
		for range 10 {
			if got := testwait.Receive(t, "a shared lookup's registration to answer", answers); got != want {
				t.Errorf("warning = %q; want %q", got, want)
			}
		}
		if got := lookup.calls.Load(); got != 1 {
			t.Fatalf("ten concurrent registrations made %d lookups; want 1", got)
		}
	})
	// The core row proves every waiter joined the held lookup. This row checks that concurrent
	// registrations reach the cache through the route, not that they all overlap inside it.
	t.Run("subscribe route", func(t *testing.T) {
		release := make(chan struct{})
		var once sync.Once
		t.Cleanup(func() { once.Do(func() { close(release) }) })
		lookup := &warningLookup{issued: make(chan context.Context, 10), release: release}
		deps, _ := warningDeps(t, lookup)
		handler := subscribeHandler(deps, "test-machine", logging.New("test"))
		const topic = "notifications.github.example-org.shared-repo.pr.>"
		answers := make([]<-chan *httptest.ResponseRecorder, 10)
		for registration := range answers {
			body := consumerRegistration(fmt.Sprintf("ses_shared_%d", registration), "e", topic)
			request := httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body))
			answers[registration] = serveOnItsOwn(handler, request)
		}
		testwait.Receive(t, "a registration's stream-info lookup to be issued", lookup.issued)
		once.Do(func() { close(release) })
		want := "no GitHub event for example-org/shared-repo in the stream's retention window; is the App installed there?"
		for _, answered := range answers {
			answer := testwait.Receive(t, "a concurrent subscribe request to answer", answered)
			if got := registrationWarning(t, answer); got != want {
				t.Errorf("warning = %q; want %q", got, want)
			}
		}
		if got := lookup.calls.Load(); got != 1 {
			t.Fatalf("ten concurrent subscribe requests made %d lookups; want 1", got)
		}
	})
}

func TestAKeptAnswerGivesTheWarningMainGives(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		info *nats.StreamInfo
		err  error
		want string
	}{
		{"wired", &nats.StreamInfo{State: nats.StreamState{Subjects: map[string]uint64{"notifications.github.example-org.warning-repo.pr.1": 1}}}, nil, ""},
		{"unwired", &nats.StreamInfo{}, nil, "no GitHub event for example-org/warning-repo in the stream's retention window; is the App installed there?"},
		{"nil answer", nil, nil, "no GitHub event for example-org/warning-repo in the stream's retention window; is the App installed there?"},
		{"failed", nil, errors.New("lookup failed"), "could not verify GitHub wiring for example-org/warning-repo: lookup failed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			lookup := &warningLookup{info: row.info, err: row.err}
			deps, _ := warningDeps(t, lookup)
			const topic = "notifications.github.example-org.warning-repo.pr.>"
			for range 2 {
				if got := warningFor(t, deps, topic); got != row.want {
					t.Errorf("warning = %q; want main's %q", got, row.want)
				}
			}
			if got := lookup.calls.Load(); got != 1 {
				t.Errorf("kept answer made %d calls; want one lookup and no lookup on the kept read", got)
			}
		})
	}
}

func TestTheWarningCacheDropsEachAnswerPastItsAge(t *testing.T) {
	t.Parallel()
	lookup := &warningLookup{}
	deps, fake := warningDeps(t, lookup)
	for repo := range 100 {
		warningFor(t, deps, fmt.Sprintf("notifications.github.example-org.repo-%d.pr.>", repo))
	}
	if got := deps.repositoryWarnings.len(); got != 100 {
		t.Fatalf("kept answers = %d; want 100", got)
	}
	fake.Advance(11 * time.Minute)
	warningFor(t, deps, "notifications.github.example-org.only-new.pr.>")
	if got := deps.repositoryWarnings.len(); got != 1 {
		t.Fatalf("kept answers after eleven minutes and a new answer = %d; want 1", got)
	}
	lookup.mu.Lock()
	lookup.err = errors.New("a failed lookup")
	lookup.mu.Unlock()
	warningFor(t, deps, "notifications.github.example-org.failed-answer.pr.>")
	if got := deps.repositoryWarnings.len(); got != 2 {
		t.Fatalf("a fresh failed answer left %d answers; want 2", got)
	}
	fake.Advance(time.Minute + time.Millisecond)
	lookup.mu.Lock()
	lookup.err = nil
	lookup.mu.Unlock()
	warningFor(t, deps, "notifications.github.example-org.after-failure.pr.>")
	if got := deps.repositoryWarnings.len(); got != 2 {
		t.Fatalf("answers after the failed answer's age = %d; want two successful answers and no expired failure", got)
	}
}

func TestARegistrationWhoseOwnContextEndsFirstCachesNothing(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	lookup := &warningLookup{issued: make(chan context.Context, 2), release: release}
	deps, _ := warningDeps(t, lookup)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	const topic = "notifications.github.example-org.cancelled-repo.pr.>"
	body := consumerRegistration("ses_subscriber", "e", topic)
	request := httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)).WithContext(ctx)
	answers := serveOnItsOwn(subscribeHandler(deps, "test-machine", logging.New("test")), request)
	lookupContext := testwait.Receive(t, "the independent lookup to start", lookup.issued)
	cancel()
	if got, want := registrationWarning(t, testwait.Receive(t, "the cancelled registration to answer", answers)), "could not verify GitHub wiring for example-org/cancelled-repo: context canceled"; got != want {
		t.Fatalf("warning = %q; want %q", got, want)
	}
	if got := deps.repositoryWarnings.len(); got != 0 {
		t.Fatalf("cancelled caller kept %d answers; want 0", got)
	}
	if lookupContext == nil || lookupContext.Err() != nil {
		t.Fatal("the registration's cancellation ended the lookup's independent context")
	}
	once.Do(func() { close(release) })
	testwait.Eventually(t, "the lookup's own answer to be kept", func() bool { return deps.repositoryWarnings.len() == 1 })
	want := "no GitHub event for example-org/cancelled-repo in the stream's retention window; is the App installed there?"
	if got := warningFor(t, deps, topic); got != want {
		t.Fatalf("lookup's own answer = %q; want %q", got, want)
	}
	if got := lookup.calls.Load(); got != 1 {
		t.Fatalf("calls = %d; want the original lookup's own result reused", got)
	}
}
