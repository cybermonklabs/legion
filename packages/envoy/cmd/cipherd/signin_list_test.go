package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/closer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/signinends"
	"github.com/sjawhar/envoy/signinends/signinendstest"
)

// signInRig is one copy of the login whose hub and whose sign-in service note what it asks them, in its
// order: "hub <label>" for each row of a look that reaches the hub, and the requests of signinendstest.
type signInRig struct {
	*looksRig
	service *signinendstest.Service
	cut     *connectionCut

	mu    sync.Mutex
	away  bool
	asked []string
}

func (r *signInRig) note(what ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, what...)
}

func (r *signInRig) notes() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.asked)
}

func (r *signInRig) hubIsAway(away bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.away = away
}

func (r *signInRig) askHub(_ context.Context, rows []closer.Row, _ ...closer.Inquiry) (closer.Report, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	report := closer.Report{States: make([]closer.State, len(rows))}
	if r.away {
		report.Unheld = []string{"n1", "n2"}
	}
	for i, row := range rows {
		report.States[i] = closer.Waiting
		if !r.away {
			r.asked = append(r.asked, "hub "+row.Label)
		}
	}
	return report, nil
}

type notedSignInClient struct {
	*signinendstest.Service
	rig *signInRig
}

func (c notedSignInClient) Changes(ctx context.Context, after signinends.Position) (signinends.Changes, error) {
	c.rig.note("changes from " + after.EntryID)
	return c.Service.Changes(ctx, after)
}

func newSignInRig(t *testing.T, service *signinendstest.Service) *signInRig {
	t.Helper()
	r := &signInRig{looksRig: newLooksRig(t), service: service}
	r.sets = []cutSet{{servers: []string{"n1", "n2"}, ask: r.askHub}}
	login := &loginDatabase{ready: make(chan struct{})}
	login.label.Store(&r.label)
	close(login.ready)
	waits := newLookWaits()
	r.cut = &connectionCut{looks: r.cutLooks, login: login, waits: waits, list: &signInList{
		store:  signinlist.Store{Pool: r.ends.Pool, Schema: r.ends.Schema, Source: "example-signin"},
		reader: signinends.Reader{Client: notedSignInClient{service, r}}, begun: waits.wait,
		clock: clock.Real(), metrics: newSignInListMetrics(r.registry),
	}}
	return r
}

func (r *signInRig) run(t *testing.T) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { r.cut.run(ctx) })
	t.Cleanup(func() {
		stop()
		running.Wait()
	})
}

func (r *signInRig) await(t *testing.T, what string) {
	t.Helper()
	testwait.WithinPolling(t, soon, 10*time.Millisecond, what, func() bool { return slices.Contains(r.notes(), what) })
}

func (r *signInRig) requireBefore(t *testing.T, first, second string) {
	t.Helper()
	notes := r.notes()
	if at := slices.Index(notes, first); at < 0 || at > slices.Index(notes, second) {
		t.Errorf("the copy asked %q, want %q before %q", notes, first, second)
	}
}

func (r *signInRig) requireListSeries(t *testing.T, when string, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	for line := range strings.Lines(string(r.registry.Text("broker_nats_signin_list_unknown_ends_total", "broker_nats_signin_list_breaks_total"))) {
		if series, value, sample := strings.Cut(strings.TrimSpace(line), " "); sample && !strings.HasPrefix(line, "#") {
			got[strings.TrimPrefix(series, "broker_nats_signin_list_")] = value
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s the counters are %v, want %v", when, got, want)
	}
}

func TestTheNextRequestWaitsUntilTheCutOfTheLastEndsHasBegun(t *testing.T) {
	t.Parallel()
	service := signinendstest.New("h1")
	r := newSignInRig(t, service)
	r.run(t)
	service.End("token", "token-1")
	r.await(t, "changes from h1-1")
	r.requireBefore(t, "hub label-of-token-token-1", "changes from h1-1")

	r.hubIsAway(true)
	service.End("credential", "credential-2")
	testwait.WithinPolling(t, soon, 10*time.Millisecond, "the second end to be stored", func() bool {
		var stored int
		return r.ends.Pool.QueryRow(t.Context(), `select count(*) from nats_cuts`).Scan(&stored) == nil && stored == 2
	})
	if testwait.Holds(lookEvery+time.Second, 10*time.Millisecond, func() bool { return slices.Contains(r.notes(), "changes from h1-2") }) {
		t.Error("the copy confirmed an end whose connections it could not begin to close")
	}
	r.hubIsAway(false)
	r.await(t, "changes from h1-2")
	r.requireBefore(t, "hub label-of-credential-credential-2", "changes from h1-2")
}

func TestACopyConfirmsTheEndsOfAnotherOneOnlyAfterALookOfItsOwn(t *testing.T) {
	t.Parallel()
	service := signinendstest.New("h1")
	service.End("token", "token-1")
	r := newSignInRig(t, service)
	store := r.cut.list.store
	start, _, err := store.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (signinends.Reader{Client: service}).Read(t.Context(), start, store.Apply); err != nil {
		t.Fatal(err)
	}
	r.run(t)
	r.await(t, "changes from h1-1")
	r.requireBefore(t, "hub label-of-token-token-1", "changes from h1-1")
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestTheListIsCountedAndLoggedOnceForEachChange(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	service := signinendstest.New("h1")
	r := newSignInRig(t, service)
	list := r.cut.list
	list.begun = func(context.Context) error { return nil }
	rounds := func(times int) {
		t.Helper()
		for range times {
			_, err := list.read(t.Context())
			list.log(err)
		}
	}
	lines := func(want map[string]int) {
		t.Helper()
		for text, times := range want {
			if got := strings.Count(logged.String(), text); got != times {
				t.Errorf("the log has %d lines with %q, want %d:\n%s", got, text, times, logged.String())
			}
		}
	}
	rounds(4)
	lines(map[string]int{signInListCounts: 1, "level=ERROR": 0})
	if list.metrics.confirmed.Load() == 0 {
		t.Error("the time of the last confirmation is not shown")
	}
	r.requireListSeries(t, "while the list is read", map[string]string{"unknown_ends_total": "0", "breaks_total": "0"})

	service.End(signinendstest.UnknownKind, "room-1")
	rounds(3)
	service.End(signinendstest.UnknownKind, "room-2")
	rounds(3)
	r.requireListSeries(t, "after two ends of an unknown kind", map[string]string{"unknown_ends_total": "2", "breaks_total": "0"})
	lines(map[string]int{signInListUnknownKind: 2, "level=ERROR": 2})

	service.Learn("person")
	service.Fail(errors.New("the service is away"))
	rounds(3)
	service.Fail(nil)
	rounds(2)
	lines(map[string]int{"cannot be read or applied": 1, "is read again": 1})

	lines(map[string]int{signInListCounts: 2})

	service.Rewind(1)
	rounds(3)
	lines(map[string]int{signInListDoubted: 1, "has gone back from entry 2 to entry 1": 1})
	list.broken = ""
	rounds(3)
	lines(map[string]int{signInListDoubted: 2})
	service.Restore("h2")
	rounds(2)
	lines(map[string]int{"is read again": 1, signInListCounts: 3, signInListBroken: 0, "level=ERROR": 5})
	r.requireListSeries(t, "after a restore", map[string]string{"unknown_ends_total": "2", "breaks_total": "1"})

	service.End("token", "token-4")
	service.Forget(service.Position().Number)
	rounds(2)
	lines(map[string]int{signInListBroken: 1, signInListCounts: 4})
	r.requireListSeries(t, "after a gap", map[string]string{"unknown_ends_total": "2", "breaks_total": "2"})
}

// overtaken is a service whose list another copy applies just before each of its answers.
type overtaken struct {
	signinends.Client
	before func()
}

func (o overtaken) Changes(ctx context.Context, after signinends.Position) (signinends.Changes, error) {
	o.before()
	return o.Client.Changes(ctx, after)
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAFaultAtAPositionThatAnotherCopyHasLeftRaisesNoAlarm(t *testing.T) {
	for name, fault := range map[string]func(*signinendstest.Service){
		"a-restart":          func(s *signinendstest.Service) { s.Forget(1) },
		"a-malformed-answer": func(s *signinendstest.Service) { s.Fail(signinends.ErrMalformed) },
		"an-unknown-kind":    func(s *signinendstest.Service) { s.End(signinendstest.UnknownKind, "room-2") },
		"no-answer":          func(s *signinendstest.Service) { s.Fail(errors.New("the service is away")) },
	} {
		t.Run(name, func(t *testing.T) {
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			service := signinendstest.New("h1")
			r := newSignInRig(t, service)
			list, store := r.cut.list, r.cut.list.store
			list.begun = func(context.Context) error { return nil }
			for range 2 {
				if _, err := list.read(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			list.reader.Client = overtaken{service, func() {
				service.End("token", "token-1")
				start, _, err := store.Start(t.Context())
				if err == nil {
					_, err = signinends.Reader{Client: service}.Read(t.Context(), start, store.Apply)
				}
				if err != nil {
					t.Error(err)
				}
				fault(service)
			}}
			_, err := list.read(t.Context())
			if !errors.Is(err, signinlist.ErrSuperseded) {
				t.Errorf("the read ended with %v, want %v", err, signinlist.ErrSuperseded)
			}
			list.log(err)
			if strings.Contains(logged.String(), "level=ERROR") {
				t.Errorf("the copy raised an alarm:\n%s", logged.String())
			}
			r.requireListSeries(t, "after the fault", map[string]string{"unknown_ends_total": "0", "breaks_total": "0"})
			if got, _, err := store.Start(t.Context()); err != nil || got.Broken {
				t.Errorf("the list is stopped: %v (%v)", got.Broken, err)
			}
		})
	}
}

func TestAReleaseWithoutAClientTakesNoSignInList(t *testing.T) {
	t.Parallel()
	if client, err := openSignInClient(config.SignInList{}); client != nil || err != nil {
		t.Errorf("without an address the client is %v (%v), want none", client, err)
	}
	if _, err := openSignInClient(config.SignInList{URL: "https://signin.example.com"}); !errors.Is(err, errNoSignInClient) {
		t.Errorf("with an address the error is %v, want %v", err, errNoSignInClient)
	}
}
