package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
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
	return singleRepositoryWarning(t, decodeSubscribeWarnings(t, answer, "subscribe"))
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

func TestACancelledRepositoryWarningStartsNoLookup(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cache := &repositoryWarningCache{}
		fake := clocktest.New(time.Now())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var calls atomic.Int64
		for repo := range 277 {
			_, err := cache.warning(ctx, fake, fmt.Sprint(repo), func(context.Context) (string, error) {
				calls.Add(1)
				return "", nil
			})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("repository %d: warning error = %v, want context canceled", repo, err)
			}
		}
		synctest.Wait()
		if got := calls.Load(); got != 0 {
			t.Errorf("277 already-cancelled callers started %d inspections, want 0", got)
		}
	})
}

func TestRepositoryWarningsBoundConcurrentStreamInspections(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var once sync.Once
		defer once.Do(func() { close(release) })
		lookup := &warningLookup{release: release}
		fake := clocktest.New(time.Now())
		deps := &listenerDeps{streamInfo: lookup, repositoryWarnings: &repositoryWarningCache{}, clock: fake}
		logger := logging.New("test")
		const limit, distinct = 8, 277
		const joined = "notifications.github.example-org.joined.pr.>"
		answers := make(chan string, distinct)
		go func() { answers <- unwiredRepositoryWarning(t.Context(), deps, joined, logger) }()
		synctest.Wait()
		for repo := range distinct - 1 {
			go func() {
				answers <- unwiredRepositoryWarning(t.Context(), deps, fmt.Sprintf("notifications.github.example-org.repo-%d.pr.>", repo), logger)
			}()
		}
		synctest.Wait()
		if got := lookup.calls.Load(); got != limit {
			t.Fatalf("%d distinct repositories started %d held inspections, want %d", distinct, got, limit)
		}
		joinedAnswer := make(chan string, 1)
		go func() { joinedAnswer <- unwiredRepositoryWarning(t.Context(), deps, joined, logger) }()
		synctest.Wait()
		if got := lookup.calls.Load(); got != limit {
			t.Errorf("a second caller of a repository whose inspection runs started %d inspections in all, want %d", got, limit)
		}
		select {
		case warning := <-joinedAnswer:
			t.Errorf("with every place taken, a second caller of a repository whose inspection runs got %q at once, want it to wait for that inspection", warning)
		default:
		}

		fake.Advance(unwiredRepositoryWarningTimeout)
		synctest.Wait()
		if got := len(answers); got != distinct {
			t.Errorf("the lookup deadline left %d callers waiting on held inspections, want none", distinct-got)
		}
		select {
		case warning := <-joinedAnswer:
			if !strings.Contains(warning, "could not verify GitHub wiring for example-org/joined: context deadline exceeded") {
				t.Errorf("the second caller of the held inspection got %q, want its deadline", warning)
			}
		default:
			t.Error("the lookup deadline left the second caller of a held inspection waiting")
		}
		const next = "notifications.github.example-org.next.pr.>"
		answer := make(chan string, 1)
		go func() { answer <- unwiredRepositoryWarning(t.Context(), deps, next, logger) }()
		synctest.Wait()
		if got := lookup.calls.Load(); got != limit {
			t.Errorf("after the lookup deadlines passed, %d inspections had started while all %d were still held", got, limit)
		}
		select {
		case warning := <-answer:
			if !strings.Contains(warning, "could not verify GitHub wiring for example-org/next") {
				t.Errorf("at capacity, got %q, want a warning that the inspection could not be made", warning)
			}
		default:
			t.Error("at capacity, the warning waited for a slot")
		}

		once.Do(func() { close(release) })
		synctest.Wait()
		if got := unwiredRepositoryWarning(t.Context(), deps, next, logger); !strings.Contains(got, "no GitHub event for example-org/next") {
			t.Errorf("after releasing the held inspections, got %q, want a fresh inspection", got)
		}
		if got := lookup.calls.Load(); got != limit+1 {
			t.Errorf("after retrying, %d inspections had started, want %d", got, limit+1)
		}
	})
}

//nolint:paralleltest // the goroutine profile counts every StreamInfo call that the process holds blocked, so a test beside it would add its own.
func TestRepositoryWarningsKeepSlotsWhileNATSIsHeld(t *testing.T) {
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	release := hold.HoldWriteLockUnfrozen(t, conn)
	defer release()

	fake := clocktest.New(time.Now())
	cache := &repositoryWarningCache{}
	deps := &listenerDeps{client: client, repositoryWarnings: cache, clock: fake}
	logger := logging.New("test")
	const limit = 8
	answers := make(chan string, limit)
	for repo := range limit {
		go func() {
			topic := fmt.Sprintf("notifications.github.example-org.held-%d.pr.>", repo)
			answers <- unwiredRepositoryWarning(testwait.Context(t), deps, topic, logger)
		}()
	}
	testwait.Until(t, "eight real StreamInfo calls to wait on the held NATS connection", func() (int, bool) {
		var stacks bytes.Buffer
		if err := pprof.Lookup("goroutine").WriteTo(&stacks, 2); err != nil {
			t.Fatal(err)
		}
		blocked := 0
		for stack := range strings.SplitSeq(stacks.String(), "\n\n") {
			if strings.Contains(stack, "nats%2ego.(*js).StreamInfo(") && strings.Contains(stack, "sync.(*RWMutex).") {
				blocked++
			}
		}
		return blocked, blocked == limit
	})
	fake.Advance(unwiredRepositoryWarningTimeout)
	for range limit {
		warning := testwait.Receive(t, "the caller's deadline warning while StreamInfo is blocked", answers)
		if !strings.Contains(warning, "context deadline exceeded") {
			t.Fatalf("warning while NATS is held = %q, want its deadline", warning)
		}
	}

	slots := func() int {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		return len(cache.running)
	}
	if testwait.Holds(200*time.Millisecond, time.Millisecond, func() bool { return slots() < limit }) {
		t.Fatalf("only %d of %d slots retained after the deadline while all StreamInfo calls were held", slots(), limit)
	}
	testnats.RequireLockHeld(t, conn)
	const next = "notifications.github.example-org.next.pr.>"
	if got := unwiredRepositoryWarning(testwait.Context(t), deps, next, logger); !strings.Contains(got, "checks are busy") {
		t.Fatalf("warning with all NATS calls held = %q, want a busy warning", got)
	}
	release()
	testwait.Until(t, "returning NATS calls to free all eight slots", func() (int, bool) {
		n := slots()
		return n, n == 0
	})
	if got := unwiredRepositoryWarning(testwait.Context(t), deps, next, logger); !strings.Contains(got, "no GitHub event for example-org/next") {
		t.Errorf("warning after releasing NATS = %q, want a fresh inspection", got)
	}
}
