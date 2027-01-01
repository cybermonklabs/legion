package projectaccess_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func personServer(t *testing.T, answer func(person string, call int) (int, string)) (*httptest.Server, func() int) {
	t.Helper()
	var mu sync.Mutex
	calls := map[string]int{}
	total := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/access/person" {
			t.Errorf("the client asked %s, want only the person route", r.URL.Path)
		}
		person := r.URL.Query().Get("person")
		mu.Lock()
		calls[person]++
		total++
		call := calls[person]
		mu.Unlock()
		status, body := answer(person, call)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server, func() int { mu.Lock(); defer mu.Unlock(); return total }
}

// If this test fails because it is brittle, delete it.
func TestPersonAnswersHeldAndAsOf(t *testing.T) {
	answers := map[string]string{
		"ada@example.com": `{"person":"ada@example.com","member_kind":"full","member_kind_as_of":"2026-11-16T00:00:05Z","held":true,"as_of":"2026-11-16T00:00:05.25Z"}`,
		"bob@example.com": `{"person":"bob@example.com","member_kind":"restricted","member_kind_as_of":"2026-11-16T00:00:05Z","held":false,"as_of":"2026-11-16T00:00:06Z"}`,
		"gus@example.com": `{"person":"gus@example.com","member_kind":"guest","member_kind_as_of":"2026-11-16T00:00:05Z","held":true,"as_of":"2026-11-16T00:00:07Z"}`,
	}
	server, _ := personServer(t, func(person string, _ int) (int, string) {
		if answers[person] == "" {
			t.Errorf("the client asked about %q, want a canonical login the test serves", person)
		}
		return http.StatusOK, answers[person]
	})
	client := projectaccess.New(server.URL, projectaccesstest.StaticAccount("token"), nil)
	clock := &fakeClock{now: time.Date(2026, 11, 16, 0, 0, 10, 0, time.UTC)}
	client.UseClock(clock.read)
	for _, c := range []struct {
		ask  string
		want projectaccess.PersonAnswer
	}{
		{" Ada@Example.com ", projectaccess.PersonAnswer{MemberKind: "full", Held: true, AsOf: time.Date(2026, 11, 16, 0, 0, 5, 250_000_000, time.UTC)}},
		{"bob@example.com", projectaccess.PersonAnswer{MemberKind: "restricted", Held: false, AsOf: time.Date(2026, 11, 16, 0, 0, 6, 0, time.UTC)}},
		{"gus@example.com", projectaccess.PersonAnswer{MemberKind: "guest", Held: true, AsOf: time.Date(2026, 11, 16, 0, 0, 7, 0, time.UTC)}},
	} {
		got, err := client.Person(t.Context(), c.ask)
		if err != nil {
			t.Fatalf("Person(%q) = %v, want the answer %+v", c.ask, err, c.want)
		}
		if got.MemberKind != c.want.MemberKind || got.Held != c.want.Held || !got.AsOf.Equal(c.want.AsOf) || !got.AskedAt.Equal(clock.read()) {
			t.Fatalf("Person(%q) = %+v, want %+v asked at %v", c.ask, got, c.want, clock.read())
		}
		clock.advance(time.Second)
	}
}

// If this test fails because it is brittle, delete it.
func TestPersonAnswersNotHeldUntil(t *testing.T) {
	adaUntil := time.Date(2026, 11, 17, 0, 0, 5, 250_000_000, time.UTC)
	answers := map[string]string{
		"ada@example.com": `{"person":"ada@example.com","member_kind":"full","member_kind_as_of":"2026-11-16T00:00:05Z","held":false,"as_of":"2026-11-16T00:00:05.25Z","not_held_until":"2026-11-17T00:00:05.25Z"}`,
		"bob@example.com": `{"person":"bob@example.com","member_kind":"full","member_kind_as_of":"2026-11-16T00:00:05Z","held":false,"as_of":"2026-11-16T00:00:06Z"}`,
		"cy@example.com":  `{"person":"cy@example.com","member_kind":"full","member_kind_as_of":"2026-11-16T00:00:05Z","held":true,"as_of":"2026-11-16T00:00:07Z"}`,
	}
	server, calls := personServer(t, func(person string, _ int) (int, string) { return http.StatusOK, answers[person] })
	client := projectaccess.New(server.URL, projectaccesstest.StaticAccount("token"), nil)
	clock := &fakeClock{now: time.Date(2026, 11, 16, 0, 0, 10, 0, time.UTC)}
	client.UseClock(clock.read)
	for _, c := range []struct {
		person string
		until  time.Time
	}{{"ada@example.com", adaUntil}, {"bob@example.com", time.Time{}}, {"cy@example.com", time.Time{}}} {
		got, err := client.Person(t.Context(), c.person)
		if err != nil || !got.NotHeldUntil.Equal(c.until) {
			t.Fatalf("Person(%s) = %+v, %v; want not_held_until %v", c.person, got, err, c.until)
		}
	}
	clock.advance(projectaccess.CacheTTL - time.Second)
	if got, err := client.Person(t.Context(), "ada@example.com"); err != nil || !got.NotHeldUntil.Equal(adaUntil) || calls() != 3 {
		t.Fatalf("Person(ada) from the cache = %+v, %v after %d calls; want the deadline Dispatch answered, %v, and no new call", got, err, calls(), adaUntil)
	}
}

func TestPersonAnswersErrNoHeldFieldFromTheCacheForThirtySeconds(t *testing.T) {
	server, calls := personServer(t, func(person string, _ int) (int, string) {
		return http.StatusOK, `{"person":"` + person + `","member_kind":"full","member_kind_as_of":"2026-11-16T00:00:05Z"}`
	})
	client := projectaccess.New(server.URL, projectaccesstest.StaticAccount("token"), nil)
	clock := &fakeClock{now: time.Date(2026, 11, 16, 0, 0, 10, 0, time.UTC)}
	client.UseClock(clock.read)
	ask := func(wantCalls int, when string) {
		t.Helper()
		answer, err := client.Person(t.Context(), "ada@example.com")
		if !errors.Is(err, projectaccess.ErrNoHeldField) {
			t.Fatalf("Person(ada) %s = %+v, %v; want ErrNoHeldField", when, answer, err)
		}
		if got := calls(); got != wantCalls {
			t.Fatalf("Person(ada) %s asked Dispatch %d times in all, want %d", when, got, wantCalls)
		}
	}
	ask(1, "first")
	clock.advance(projectaccess.CacheTTL - time.Millisecond)
	ask(1, "just under thirty seconds later")
	clock.advance(time.Millisecond)
	ask(2, "thirty seconds later")
}

func TestHoldTimingScaleExpiresThePersonCache(t *testing.T) {
	for _, row := range []struct {
		name  string
		scale clock.DurationScale
		age   time.Duration
	}{
		{name: "default", age: 30 * time.Second},
		{name: "short", scale: 10, age: 3 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			server, calls := personServer(t, func(_ string, call int) (int, string) {
				if call == 1 {
					return http.StatusOK, `{"person":"ada@example.com","member_kind":"full","member_kind_as_of":"2026-11-16T00:00:05Z","held":false,"as_of":"2026-11-16T00:00:05Z"}`
				}
				return http.StatusOK, `{"person":"ada@example.com","member_kind":"none","member_kind_as_of":"2026-11-16T00:00:11Z","held":true,"as_of":"2026-11-16T00:00:11Z"}`
			})
			client := projectaccess.NewWithHoldTiming(nil, server.URL, projectaccesstest.StaticAccount("token"), nil, row.scale)
			now := &fakeClock{now: time.Date(2026, 11, 16, 0, 0, 10, 0, time.UTC)}
			client.UseClock(now.read)
			const person = "ada@example.com"
			if answer, err := client.Person(t.Context(), person); err != nil || answer.Held || calls() != 1 {
				t.Fatalf("initial Person = %+v, %v after %d reads, want not held from one read", answer, err, calls())
			}
			now.advance(row.age - time.Nanosecond)
			if kind, err := client.MemberKind(t.Context(), person); err != nil || kind != projectaccess.MemberFull || calls() != 1 {
				t.Fatalf("MemberKind before expiry = %q, %v after %d reads, want the cached full member", kind, err, calls())
			}
			now.advance(time.Nanosecond)
			if answer, err := client.Person(t.Context(), person); err != nil || !answer.Held || calls() != 2 {
				t.Fatalf("Person at expiry = %+v, %v after %d reads, want held from the second read", answer, err, calls())
			}
		})
	}
}

func TestHoldTimingScaleOnlyShortensThePersonTransportDeadline(t *testing.T) {
	const person = "ada@example.com"
	readPerson := func(ctx context.Context, client *projectaccess.Client) error {
		_, err := client.Person(ctx, person)
		return err
	}
	readProject := func(ctx context.Context, client *projectaccess.Client) error {
		_, err := client.Access(ctx, "OPS", person)
		return err
	}
	for _, row := range []struct {
		name  string
		path  string
		scale clock.DurationScale
		limit time.Duration
		read  func(context.Context, *projectaccess.Client) error
	}{
		{"unscaled person", "/api/v2/access/person", 0, 10 * time.Second, readPerson},
		{"scaled person", "/api/v2/access/person", 10, time.Second, readPerson},
		{"project with a hold scale", "/api/v2/projects/OPS/membership", 10, 10 * time.Second, readProject},
	} {
		t.Run(row.name, func(t *testing.T) {
			started := time.Now()
			clk := clocktest.New(started)
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != row.path {
					t.Errorf("Dispatch read %s, want %s", r.URL.Path, row.path)
				}
				if armed := clk.Armed(); len(armed) != 1 || !armed[0].Equal(started.Add(row.limit)) {
					t.Errorf("the read of %s armed %v, want one timer %s after start", r.URL.Path, armed, row.limit)
				}
				clk.Advance(row.limit - time.Nanosecond)
				if err := r.Context().Err(); err != nil {
					t.Errorf("the read of %s ended before %s: %v", r.URL.Path, row.limit, err)
				}
				clk.Advance(time.Nanosecond)
				if err := r.Context().Err(); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("the read of %s at %s = %v, want context.DeadlineExceeded", r.URL.Path, row.limit, err)
				}
				return nil, io.ErrUnexpectedEOF
			})
			client := projectaccess.NewWithHoldTiming(clk, "https://dispatch.test", projectaccesstest.StaticAccount("token"),
				&http.Client{Transport: transport}, row.scale)
			if err := row.read(t.Context(), client); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("the read of %s = %v, want the error from the transport", row.path, err)
			}
		})
	}
}

func TestAFailedReadIsTheNextReadsAnswerWhicheverReadAsked(t *testing.T) {
	server, calls := personServer(t, func(string, int) (int, string) {
		return http.StatusServiceUnavailable, `{"error":"down"}`
	})
	client := projectaccess.New(server.URL, projectaccesstest.StaticAccount("token"), nil)
	clock := &fakeClock{now: time.Date(2026, 11, 16, 0, 0, 10, 0, time.UTC)}
	client.UseClock(clock.read)
	read := func(person string, byPerson bool, wantCalls int, when string) {
		t.Helper()
		var err error
		if byPerson {
			_, err = client.Person(t.Context(), person)
		} else {
			_, err = client.MemberKind(t.Context(), person)
		}
		if !projectaccess.Unanswered(err) {
			t.Fatalf("the read of %s %s = %v; want the failure of a read Dispatch did not answer", person, when, err)
		}
		if got := calls(); got != wantCalls {
			t.Fatalf("the read of %s %s asked Dispatch %d times in all, want %d", person, when, got, wantCalls)
		}
	}
	read("ada@example.com", true, 1, "by Person, first")
	read("ada@example.com", false, 1, "by MemberKind right after Person's failed")
	read("bob@example.com", false, 2, "by MemberKind, first")
	read("bob@example.com", true, 2, "by Person right after MemberKind's failed")
	clock.advance(2 * time.Second)
	read("ada@example.com", false, 3, "by MemberKind two seconds after the failure")
}

func TestMemberKindReadsAnAnswerWithNoHeld(t *testing.T) {
	server, calls := personServer(t, func(person string, _ int) (int, string) {
		return http.StatusOK, `{"person":"` + person + `","member_kind":"restricted","member_kind_as_of":"2026-11-16T00:00:05Z"}`
	})
	client := projectaccess.New(server.URL, projectaccesstest.StaticAccount("token"), nil)
	clock := &fakeClock{now: time.Date(2026, 11, 16, 0, 0, 10, 0, time.UTC)}
	client.UseClock(clock.read)
	kind := func(wantCalls int, when string) {
		t.Helper()
		got, err := client.MemberKind(t.Context(), "ada@example.com")
		if err != nil || got != projectaccess.MemberRestricted {
			t.Fatalf("MemberKind(ada) %s = %q, %v; want restricted", when, got, err)
		}
		if n := calls(); n != wantCalls {
			t.Fatalf("MemberKind(ada) %s asked Dispatch %d times in all, want %d", when, n, wantCalls)
		}
	}
	kind(1, "first")
	if _, err := client.Person(t.Context(), "ada@example.com"); !errors.Is(err, projectaccess.ErrNoHeldField) || calls() != 1 {
		t.Fatalf("Person(ada) right after MemberKind = %v with %d calls in all, want ErrNoHeldField from the same answer, 1 call", err, calls())
	}
	clock.advance(projectaccess.CacheTTL - time.Second)
	kind(1, "just under thirty seconds later")
	clock.advance(time.Second)
	kind(2, "thirty seconds later")
}

// If this test fails because it is brittle, delete it.
func TestConcurrentAsksForOnePersonShareOneCall(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	free := func() { releaseOnce.Do(func() { close(release) }) }
	server, calls := personServer(t, func(person string, _ int) (int, string) {
		<-release
		return http.StatusOK, `{"person":"` + person + `","member_kind":"full","member_kind_as_of":"2026-11-16T00:00:05Z","held":false,"as_of":"2026-11-16T00:00:05Z"}`
	})
	t.Cleanup(free)
	client := projectaccess.New(server.URL, projectaccesstest.StaticAccount("token"), nil)
	var joined atomic.Int32
	projectaccess.SetJoined(client, func() { joined.Add(1) })
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if i%2 == 0 {
				answer, err := client.Person(context.Background(), "ada@example.com")
				if err == nil && (answer.Held || answer.MemberKind != projectaccess.MemberFull) {
					err = errors.New("Person answered " + answer.MemberKind)
				}
				errs <- err
				return
			}
			kind, err := client.MemberKind(context.Background(), "ada@example.com")
			if err == nil && kind != projectaccess.MemberFull {
				err = errors.New("MemberKind answered " + kind)
			}
			errs <- err
		})
	}
	// The stand-in holds the first call until the other seven asks have joined it, or until a
	// second call reaches Dispatch, which only asks that do not share make.
	awaitJoined(t, &joined, calls, 7)
	free()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("a concurrent caller got %v, want ada's answer: a full member, not held", err)
		}
	}
	if got := calls(); got != 1 {
		t.Fatalf("eight concurrent asks about ada made %d calls to Dispatch, want 1", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// If this test fails because it is brittle, delete it.
func TestClientFailureTTLControlsAllThreeWindows(t *testing.T) {
	start := time.Date(2026, 11, 16, 0, 0, 10, 0, time.UTC)
	const customTTL = 50 * time.Millisecond

	t.Run("unset keeps the literal 2s default", func(t *testing.T) {
		var mu sync.Mutex
		failDown := true
		unknownKind := "guest"
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var releaseOnce sync.Once
		free := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(free)

		server, calls := personServer(t, func(person string, _ int) (int, string) {
			mu.Lock()
			down := failDown
			kind := unknownKind
			mu.Unlock()
			switch person {
			case "fail@example.com":
				if down {
					return http.StatusServiceUnavailable, `{"error":"down"}`
				}
				return http.StatusOK, `{"person":"fail@example.com","member_kind":"full","member_kind_as_of":"2026-11-16T00:00:05Z","held":false,"as_of":"2026-11-16T00:00:05Z"}`
			case "unknown@example.com":
				return http.StatusOK, `{"person":"unknown@example.com","member_kind":"` + kind + `","member_kind_as_of":"2026-11-16T00:00:05Z","held":false,"as_of":"2026-11-16T00:00:05Z"}`
			case "hang@example.com":
				entered <- struct{}{}
				<-release
				return http.StatusOK, `{"person":"hang@example.com","member_kind":"full","member_kind_as_of":"2026-11-16T00:00:05Z","held":false,"as_of":"2026-11-16T00:00:05Z"}`
			default:
				t.Errorf("unexpected person %q", person)
				return http.StatusInternalServerError, `{}`
			}
		})

		clock := &fakeClock{now: start}
		client := projectaccess.NewOn(clocktest.New(start), server.URL, projectaccesstest.StaticAccount("token"), nil)
		client.UseClock(clock.read)

		if _, err := client.MemberKind(t.Context(), "fail@example.com"); !projectaccess.Unanswered(err) || calls() != 1 {
			t.Fatalf("first failed MemberKind(fail) = %v with %d calls; want unanswered and 1 call", err, calls())
		}
		mu.Lock()
		failDown = false
		mu.Unlock()
		clock.advance(2*time.Second - time.Millisecond)
		if _, err := client.MemberKind(t.Context(), "fail@example.com"); !projectaccess.Unanswered(err) || calls() != 1 {
			t.Fatalf("MemberKind(fail) at 2s-1ms = %v with %d calls; want kept failure and 1 call", err, calls())
		}
		clock.advance(time.Millisecond)
		if kind, err := client.MemberKind(t.Context(), "fail@example.com"); err != nil || kind != projectaccess.MemberFull || calls() != 2 {
			t.Fatalf("MemberKind(fail) at 2s = %q, %v with %d calls; want full and 2 calls", kind, err, calls())
		}

		if kind, err := client.MemberKind(t.Context(), "unknown@example.com"); !errors.Is(err, projectaccess.ErrUnknownMemberKind) || calls() != 3 {
			t.Fatalf("first MemberKind(unknown) = %q, %v with %d calls; want ErrUnknownMemberKind and 3 calls", kind, err, calls())
		}
		mu.Lock()
		unknownKind = projectaccess.MemberFull
		mu.Unlock()
		clock.advance(2*time.Second - time.Millisecond)
		if kind, err := client.MemberKind(t.Context(), "unknown@example.com"); !errors.Is(err, projectaccess.ErrUnknownMemberKind) || calls() != 3 {
			t.Fatalf("MemberKind(unknown) at 2s-1ms = %q, %v with %d calls; want cached ErrUnknownMemberKind and 3 calls", kind, err, calls())
		}
		clock.advance(time.Millisecond)
		if kind, err := client.MemberKind(t.Context(), "unknown@example.com"); err != nil || kind != projectaccess.MemberFull || calls() != 4 {
			t.Fatalf("MemberKind(unknown) at 2s = %q, %v with %d calls; want full and 4 calls", kind, err, calls())
		}

		joined := make(chan struct{}, 1)
		projectaccess.SetJoined(client, func() { joined <- struct{}{} })
		firstDone := make(chan error, 1)
		go func() {
			_, err := client.MemberKind(t.Context(), "hang@example.com")
			firstDone <- err
		}()
		testwait.Receive(t, "the hanging ask to reach Dispatch", entered)

		clock.advance(2*time.Second - time.Millisecond)
		joinCtx, cancelJoin := context.WithCancel(t.Context())
		joinDone := make(chan error, 1)
		go func() {
			_, err := client.MemberKind(joinCtx, "hang@example.com")
			joinDone <- err
		}()
		testwait.Receive(t, "the reader at 2s-1ms to join the in-flight call", joined)
		cancelJoin()
		if err := testwait.Receive(t, "the cancelled joining reader to return", joinDone); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled joining reader = %v, want context.Canceled", err)
		}

		clock.advance(time.Millisecond)
		beforeStillAsking := calls()
		_, err := client.MemberKind(t.Context(), "hang@example.com")
		if !projectaccess.Unanswered(err) || !strings.Contains(err.Error(), "dispatch has not answered a call already in flight") || !strings.Contains(err.Error(), "for over 2s") || calls() != beforeStillAsking {
			t.Fatalf("MemberKind(hang) at 2s = %v (calls %d, before %d); want errStillAsking naming 2s with no new call", err, calls(), beforeStillAsking)
		}

		free()
		if err := testwait.Receive(t, "the released hanging ask to finish", firstDone); err != nil {
			t.Fatalf("released hanging ask = %v, want nil", err)
		}
	})

	t.Run("custom 50ms controls all three without changing CacheTTL", func(t *testing.T) {
		const callLag = 20 * time.Millisecond

		var mu sync.Mutex
		failDown := true
		unknownKind := "guest"
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var releaseOnce sync.Once
		free := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(free)

		clock := &fakeClock{now: start}
		server, calls := personServer(t, func(person string, call int) (int, string) {
			mu.Lock()
			down := failDown
			kind := unknownKind
			mu.Unlock()
			switch person {
			case "fail@example.com":
				if down {
					clock.advance(callLag)
					return http.StatusServiceUnavailable, `{"error":"down"}`
				}
				return http.StatusOK, `{"person":"fail@example.com","member_kind":"full","member_kind_as_of":"2026-11-16T00:00:05Z","held":false,"as_of":"2026-11-16T00:00:05Z"}`
			case "unknown@example.com":
				if call == 1 {
					clock.advance(callLag)
				}
				return http.StatusOK, `{"person":"unknown@example.com","member_kind":"` + kind + `","member_kind_as_of":"2026-11-16T00:00:05Z","held":false,"as_of":"2026-11-16T00:00:05Z"}`
			case "hang@example.com":
				entered <- struct{}{}
				<-release
				return http.StatusOK, `{"person":"hang@example.com","member_kind":"full","member_kind_as_of":"2026-11-16T00:00:05Z","held":false,"as_of":"2026-11-16T00:00:05Z"}`
			case "full@example.com":
				return http.StatusOK, `{"person":"full@example.com","member_kind":"full","member_kind_as_of":"2026-11-16T00:00:05Z","held":false,"as_of":"2026-11-16T00:00:05Z"}`
			default:
				t.Errorf("unexpected person %q", person)
				return http.StatusInternalServerError, `{}`
			}
		})

		client := projectaccess.NewOn(clocktest.New(start), server.URL, projectaccesstest.StaticAccount("token"), nil)
		client.FailureTTL = customTTL
		client.UseClock(clock.read)

		if _, err := client.MemberKind(t.Context(), "fail@example.com"); !projectaccess.Unanswered(err) || calls() != 1 {
			t.Fatalf("first failed MemberKind(fail) = %v with %d calls; want unanswered and 1 call", err, calls())
		}
		mu.Lock()
		failDown = false
		mu.Unlock()
		clock.advance(customTTL - time.Millisecond)
		if _, err := client.MemberKind(t.Context(), "fail@example.com"); !projectaccess.Unanswered(err) || calls() != 1 {
			t.Fatalf("MemberKind(fail) 49ms after return = %v with %d calls; want kept failure and 1 call", err, calls())
		}
		clock.advance(time.Millisecond)
		if kind, err := client.MemberKind(t.Context(), "fail@example.com"); err != nil || kind != projectaccess.MemberFull || calls() != 2 {
			t.Fatalf("MemberKind(fail) 50ms after return = %q, %v with %d calls; want full and 2 calls", kind, err, calls())
		}

		if kind, err := client.MemberKind(t.Context(), "unknown@example.com"); !errors.Is(err, projectaccess.ErrUnknownMemberKind) || calls() != 3 {
			t.Fatalf("first MemberKind(unknown) = %q, %v with %d calls; want ErrUnknownMemberKind and 3 calls", kind, err, calls())
		}
		mu.Lock()
		unknownKind = projectaccess.MemberFull
		mu.Unlock()
		clock.advance(customTTL - callLag - time.Millisecond)
		if kind, err := client.MemberKind(t.Context(), "unknown@example.com"); !errors.Is(err, projectaccess.ErrUnknownMemberKind) || calls() != 3 {
			t.Fatalf("MemberKind(unknown) 49ms after ask = %q, %v with %d calls; want cached ErrUnknownMemberKind and 3 calls", kind, err, calls())
		}
		clock.advance(time.Millisecond)
		if kind, err := client.MemberKind(t.Context(), "unknown@example.com"); err != nil || kind != projectaccess.MemberFull || calls() != 4 {
			t.Fatalf("MemberKind(unknown) 50ms after ask = %q, %v with %d calls; want full and 4 calls", kind, err, calls())
		}

		joined := make(chan struct{}, 1)
		projectaccess.SetJoined(client, func() { joined <- struct{}{} })
		firstDone := make(chan error, 1)
		go func() {
			_, err := client.MemberKind(t.Context(), "hang@example.com")
			firstDone <- err
		}()
		testwait.Receive(t, "the hanging ask to reach Dispatch", entered)

		clock.advance(customTTL - time.Millisecond)
		joinCtx, cancelJoin := context.WithCancel(t.Context())
		joinDone := make(chan error, 1)
		go func() {
			_, err := client.MemberKind(joinCtx, "hang@example.com")
			joinDone <- err
		}()
		testwait.Receive(t, "the reader at 49ms to join the in-flight call", joined)
		cancelJoin()
		if err := testwait.Receive(t, "the cancelled joining reader to return", joinDone); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled joining reader = %v, want context.Canceled", err)
		}

		clock.advance(time.Millisecond)
		beforeStillAsking := calls()
		_, err := client.MemberKind(t.Context(), "hang@example.com")
		if !projectaccess.Unanswered(err) || !strings.Contains(err.Error(), "dispatch has not answered a call already in flight") || !strings.Contains(err.Error(), "for over 50ms") || calls() != beforeStillAsking {
			t.Fatalf("MemberKind(hang) at 50ms = %v (calls %d, before %d); want errStillAsking naming 50ms with no new call", err, calls(), beforeStillAsking)
		}

		free()
		if err := testwait.Receive(t, "the released hanging ask to finish", firstDone); err != nil {
			t.Fatalf("released hanging ask = %v, want nil", err)
		}

		beforeFull := calls()
		if kind, err := client.MemberKind(t.Context(), "full@example.com"); err != nil || kind != projectaccess.MemberFull || calls() != beforeFull+1 {
			t.Fatalf("first MemberKind(full) = %q, %v with %d calls; want full and %d calls", kind, err, calls(), beforeFull+1)
		}
		clock.advance(30*time.Second - time.Millisecond)
		if kind, err := client.MemberKind(t.Context(), "full@example.com"); err != nil || kind != projectaccess.MemberFull || calls() != beforeFull+1 {
			t.Fatalf("MemberKind(full) at 30s-1ms = %q, %v with %d calls; want cached full and %d calls", kind, err, calls(), beforeFull+1)
		}
		clock.advance(time.Millisecond)
		if kind, err := client.MemberKind(t.Context(), "full@example.com"); err != nil || kind != projectaccess.MemberFull || calls() != beforeFull+2 {
			t.Fatalf("MemberKind(full) at 30s = %q, %v with %d calls; want refreshed full and %d calls", kind, err, calls(), beforeFull+2)
		}
	})

	t.Run("a sweep drops each failure as old as FailureTTL and keeps the younger ones", func(t *testing.T) {
		maxCached := projectaccess.MaxCached
		var sweepCalls atomic.Int64
		sweepHTTP := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			sweepCalls.Add(1)
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":"down"}`)),
			}, nil
		})}
		sweepClock := &fakeClock{now: start}
		sweepClient := projectaccess.New("http://dispatch.test", projectaccesstest.StaticAccount("token"), sweepHTTP)
		sweepClient.FailureTTL = customTTL
		sweepClient.UseClock(sweepClock.read)

		if _, err := sweepClient.MemberKind(t.Context(), "old@example.com"); !projectaccess.Unanswered(err) {
			t.Fatalf("old failure = %v, want unanswered", err)
		}
		sweepClock.advance(10 * time.Millisecond)
		for i := 1; i < maxCached; i++ {
			if _, err := sweepClient.MemberKind(t.Context(), fmt.Sprintf("young-%d@example.com", i)); !projectaccess.Unanswered(err) {
				t.Fatalf("young-%d failure = %v, want unanswered", i, err)
			}
		}
		sweepClock.advance(40 * time.Millisecond)
		if _, err := sweepClient.MemberKind(t.Context(), "fresh@example.com"); !projectaccess.Unanswered(err) {
			t.Fatalf("fresh failure = %v, want unanswered", err)
		}
		afterFresh := sweepCalls.Load()
		if _, err := sweepClient.MemberKind(t.Context(), "fresh@example.com"); !projectaccess.Unanswered(err) || sweepCalls.Load() != afterFresh {
			t.Fatalf("re-reading fresh immediately after sweep made %d new calls (err=%v); want 0 (sweep must evict old >= 50ms to make room)", sweepCalls.Load()-afterFresh, err)
		}
		if _, err := sweepClient.MemberKind(t.Context(), "young-1@example.com"); !projectaccess.Unanswered(err) || sweepCalls.Load() != afterFresh {
			t.Fatalf("re-reading young-1 (age 40ms) after sweep made %d new calls (err=%v); want 0 (sweep must keep failures < 50ms)", sweepCalls.Load()-afterFresh, err)
		}
		if _, err := sweepClient.MemberKind(t.Context(), "overflow@example.com"); !projectaccess.Unanswered(err) {
			t.Fatalf("overflow failure = %v, want unanswered", err)
		}
		afterOverflow := sweepCalls.Load()
		if _, err := sweepClient.MemberKind(t.Context(), "overflow@example.com"); !projectaccess.Unanswered(err) || sweepCalls.Load() != afterOverflow+1 {
			t.Fatalf("re-reading overflow while all %d entries are < 50ms made %d new calls (err=%v); want 1 (young entries must not be evicted)", maxCached, sweepCalls.Load()-afterOverflow, err)
		}
		sweepClock.advance(10 * time.Millisecond)
		if _, err := sweepClient.MemberKind(t.Context(), "overflow@example.com"); !projectaccess.Unanswered(err) {
			t.Fatalf("overflow failure after young entries aged out = %v, want unanswered", err)
		}
		afterEvict := sweepCalls.Load()
		if _, err := sweepClient.MemberKind(t.Context(), "overflow@example.com"); !projectaccess.Unanswered(err) || sweepCalls.Load() != afterEvict {
			t.Fatalf("re-reading overflow after young entries reached 50ms made %d new calls (err=%v); want 0", sweepCalls.Load()-afterEvict, err)
		}
	})
}
