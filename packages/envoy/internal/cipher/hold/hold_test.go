package hold_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	ada   = "ada@example.com"
	bob   = "bob@example.com"
	carol = "carol@example.com"
	dave  = "dave@example.com"
)

const servedWarning = "broker: Dispatch could not be asked whether a person is held; serving on its last answer"

var rigStart = time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)

type line struct {
	level   slog.Level
	message string
	attrs   map[string]string
}

type logs struct{ logtest.Recorder }

func (l *logs) at(level slog.Level, message, person string) []line {
	var found []line
	for _, record := range l.Records() {
		attrs := map[string]string{}
		record.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.String()
			return true
		})
		if record.Level == level && (message == "" || record.Message == message) && (person == "" || attrs["person"] == person) {
			found = append(found, line{level: record.Level, message: record.Message, attrs: attrs})
		}
	}
	return found
}

type rig struct {
	gate     *hold.Gate
	client   *projectaccess.Client
	clock    *clocktest.Fake
	ask      *clocktest.Fake
	call     *clocktest.Fake
	logs     *logs
	registry *metrics.Registry
}

type rigOption func(r *rig, cfg *hold.Config)

func askingOn(ask *clocktest.Fake) rigOption {
	return func(r *rig, cfg *hold.Config) { r.ask, cfg.Clock = ask, ask }
}

func callingOn(calls *clocktest.Fake) rigOption {
	return func(r *rig, _ *hold.Config) { r.call = calls }
}

func newRig(dispatchURL string, account ciphertoken.Account, st *store.Store, options ...rigOption) *rig {
	clock := clocktest.New(rigStart)
	logged := &logs{}
	registry := metrics.New()
	r := &rig{clock: clock, logs: logged, registry: registry}
	cfg := hold.Config{Log: slog.New(logged), Metrics: registry, Now: clock.Now}
	for _, option := range options {
		option(r, &cfg)
	}
	var client *projectaccess.Client
	if r.call != nil {
		client = projectaccess.NewOn(r.call, dispatchURL, account, nil)
	} else {
		client = projectaccess.New(dispatchURL, account, nil)
	}
	client.UseClock(clock.Now)
	client.Keep(st, slog.New(logged), registry)
	r.client = client
	cfg.Access = client
	r.gate = hold.New(cfg)
	return r
}

func (r *rig) awaitKept(t *testing.T) {
	t.Helper()
	if err := r.client.AwaitKept(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) unchecked(t *testing.T, lastAnswer string) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	series := `broker_hold_unchecked_total{last_answer="` + lastAnswer + `"} `
	for sample := range strings.Lines(recorder.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(sample), series); ok {
			n, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("the sample %q holds no count", sample)
			}
			return n
		}
	}
	return 0
}

func openStore(t *testing.T, databaseURL string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

func answering(t *testing.T, status int, body string) string {
	t.Helper()
	url, _ := answeringCounted(t, status, body)
	return url
}

func answeringCounted(t *testing.T, status int, body string) (string, func() int) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server.URL, func() int { mu.Lock(); defer mu.Unlock(); return calls }
}

func never(t *testing.T) (string, func() int) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	return server.URL, func() int { mu.Lock(); defer mu.Unlock(); return calls }
}

func stalling(t *testing.T) (url string, calls func() int, end func()) {
	t.Helper()
	var mu sync.Mutex
	asked := 0
	ended := false
	release := make(chan struct{})
	var held sync.WaitGroup
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked++
		after := ended
		if !after {
			held.Add(1)
		}
		mu.Unlock()
		if after {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		defer held.Done()
		select {
		case <-r.Context().Done():
		case <-release:
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	var once sync.Once
	end = func() {
		once.Do(func() {
			mu.Lock()
			ended = true
			mu.Unlock()
			close(release)
		})
		held.Wait()
	}
	t.Cleanup(server.Close)
	t.Cleanup(end)
	return server.URL, func() int { mu.Lock(); defer mu.Unlock(); return asked }, end
}

func (r *rig) settle(t *testing.T, person string) {
	t.Helper()
	if _, err := r.client.Person(t.Context(), person); err == nil {
		t.Fatalf("the client's own question about %s was answered; want the stalled Dispatch's failure", person)
	}
}

func (r *rig) checking(ctx context.Context, person string) <-chan error {
	done := make(chan error, 1)
	go func() { done <- r.gate.Check(ctx, person) }()
	return done
}

func (r *rig) askEndsAfter(t *testing.T, what string, span time.Duration, calls func() int, check func() <-chan error) error {
	t.Helper()
	asked := calls()
	done := check()
	r.ask.AwaitArmedAt(t, what, r.ask.Now().Add(span))
	testwait.Until(t, "the question of "+what+" to reach Dispatch", func() (int, bool) {
		n := calls()
		return n, n > asked
	})
	select {
	case err := <-done:
		t.Fatalf("the check returned (%v) before the ask clock reached the bound of %s", err, what)
	default:
	}
	r.ask.Advance(span)
	return testwait.Receive(t, "the check, once the ask clock reached the bound of "+what, done)
}

func standing(t *testing.T, st *store.Store, person string) (held bool, answeredAt time.Time, found bool) {
	t.Helper()
	held, answeredAt, _, found = standingUntil(t, st, person)
	return held, answeredAt, found
}

func standingUntil(t *testing.T, st *store.Store, person string) (held bool, answeredAt time.Time, notHeldUntil *time.Time, found bool) {
	t.Helper()
	standing, found, err := st.PersonStanding(context.Background(), person)
	if err != nil {
		t.Fatalf("PersonStanding(%s): %v", person, err)
	}
	return standing.Held, standing.AsOf, standing.NotHeldUntil, found
}

func keepHeld(t *testing.T, st *store.Store, person string, asOf time.Time) {
	t.Helper()
	if _, err := st.KeepPersonAnswer(context.Background(), person, projectaccess.MemberFull, asOf, new(true), asOf, nil, 0); err != nil {
		t.Fatalf("keep a held answer of %s: %v", person, err)
	}
}

func refuseWrites(t *testing.T, st *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`create or replace function refuse_person_standing_writes() returns trigger language plpgsql as $$
			begin raise exception 'this test refuses every write to person_standing'; end $$`,
		`create trigger person_standing_refused before insert or update on person_standing
			for each row execute function refuse_person_standing_writes()`,
	} {
		if _, err := st.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func allowWrites(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := st.Pool.Exec(context.Background(), `drop trigger person_standing_refused on person_standing`); err != nil {
		t.Fatal(err)
	}
}

func isHeld(err error) bool {
	return errors.Is(err, hold.ErrHeld) && !errors.Is(err, hold.ErrUncheckable)
}

func TestHeldWhenDispatchCannotBeAsked(t *testing.T) {
	ctx := t.Context()
	databaseURL := storetest.URL(t)
	st := openStore(t, databaseURL)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull, bob: projectaccess.MemberFull})
	dispatch.SetHeld(ada, true)
	first := newRig(dispatch.URL, dispatch.Account, st)
	if err := first.gate.Check(ctx, ada); !isHeld(err) {
		t.Fatalf("Check(%s) while Dispatch answers her held = %v, want hold.ErrHeld", ada, err)
	}
	if err := first.gate.Check(ctx, bob); err != nil {
		t.Fatalf("Check(%s) while Dispatch answers him not held = %v, want nil", bob, err)
	}
	first.awaitKept(t)
	dispatch.SetDown(true)
	first.clock.Advance(projectaccess.CacheTTL)

	answersAlike := func(r *rig, when string) {
		t.Helper()
		if err := r.gate.Check(ctx, ada); !isHeld(err) {
			t.Fatalf("Check(%s) %s = %v, want hold.ErrHeld: Dispatch last answered her held", ada, when, err)
		}
		for _, served := range []struct{ person, lastAnswer string }{{bob, "not_held"}, {carol, "none"}} {
			for range 2 {
				if err := r.gate.Check(ctx, served.person); err != nil {
					t.Fatalf("Check(%s) %s = %v, want nil: Dispatch's last answer kept for them is %s", served.person, when, err, served.lastAnswer)
				}
			}
			warned := r.logs.at(slog.LevelWarn, servedWarning, served.person)
			if len(warned) != 1 || warned[0].attrs["last_answer"] != served.lastAnswer || warned[0].attrs["error"] == "" {
				t.Fatalf("serving %s twice in a minute %s logged %+v, want one WARN %q with last_answer %s and the error", served.person, when, warned, servedWarning, served.lastAnswer)
			}
			if got := r.unchecked(t, served.lastAnswer); got != 1 {
				t.Fatalf("broker_hold_unchecked_total{last_answer=%q} after serving %s twice in a minute %s = %d, want 1", served.lastAnswer, served.person, when, got)
			}
		}
	}
	answersAlike(first, "once Dispatch cannot be asked")
	first.clock.Advance(time.Minute)
	if err := first.gate.Check(ctx, bob); err != nil {
		t.Fatalf("Check(%s) a minute later = %v, want nil", bob, err)
	}
	if warned, counted := len(first.logs.at(slog.LevelWarn, servedWarning, bob)), first.unchecked(t, "not_held"); warned != 2 || counted != 2 {
		t.Fatalf("serving %s again a minute later left %d WARN lines and a count of %d, want 2 of each", bob, warned, counted)
	}

	unreadable := openStore(t, databaseURL)
	unreadable.Close()
	closed := newRig(dispatch.URL, dispatch.Account, unreadable)
	if err := closed.gate.Check(ctx, dave); !errors.Is(err, hold.ErrUncheckable) || errors.Is(err, hold.ErrHeld) || !strings.Contains(err.Error(), dave) {
		t.Fatalf("Check(%s) with Dispatch stopped and the store closed = %v, want hold.ErrUncheckable naming him", dave, err)
	}

	answersAlike(newRig(dispatch.URL, dispatch.Account, st), "at a new gate over the same database")
}

func TestHoldGateReadsEachFailureAsCannotBeAsked(t *testing.T) {
	ctx := t.Context()
	st := storetest.Open(t)
	kept := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	asOf := time.Now().UTC().Truncate(time.Microsecond)
	failures := []struct {
		name     string
		hangs    bool
		dispatch func(t *testing.T) (url string, calls func() int)
	}{
		{"a refused connection", false, func(t *testing.T) (string, func() int) { return "http://" + testport.Refused(t), nil }},
		{"a timeout", true, never},
		{"a 500", false, func(t *testing.T) (string, func() int) {
			return answeringCounted(t, http.StatusInternalServerError, `{"code":"INTERNAL","error":"boom"}`)
		}},
		{"a 404", false, func(t *testing.T) (string, func() int) {
			return answeringCounted(t, http.StatusNotFound, `{"code":"NOT_FOUND","error":"no route"}`)
		}},
		{"a 404 naming PROJECT_NOT_FOUND", false, func(t *testing.T) (string, func() int) {
			return answeringCounted(t, http.StatusNotFound, `{"code":"PROJECT_NOT_FOUND","error":"no such project"}`)
		}},
		{"a 400", false, func(t *testing.T) (string, func() int) {
			return answeringCounted(t, http.StatusBadRequest, `{"code":"INVALID_QUERY","error":"person is required"}`)
		}},
		{"a 429", false, func(t *testing.T) (string, func() int) {
			return answeringCounted(t, http.StatusTooManyRequests, `{"code":"RATE_LIMITED","error":"slow down"}`)
		}},
		{"an answer with no held field", false, func(t *testing.T) (string, func() int) {
			return answeringCounted(t, http.StatusOK, fmt.Sprintf(`{"person":"x","member_kind":"full","member_kind_as_of":%q}`, asOf.Format(time.RFC3339Nano)))
		}},
		{"an answer with held and no as_of", false, func(t *testing.T) (string, func() int) {
			return answeringCounted(t, http.StatusOK, fmt.Sprintf(`{"person":"x","member_kind":"full","member_kind_as_of":%q,"held":false}`, asOf.Format(time.RFC3339Nano)))
		}},
		{"an answer that does not decode", false, func(t *testing.T) (string, func() int) {
			return answeringCounted(t, http.StatusOK, `not json`)
		}},
	}
	for i, c := range failures {
		t.Run(c.name, func(t *testing.T) {
			person := "held" + strconv.Itoa(i) + "@example.com"
			keepHeld(t, st, person, kept)
			url, calls := c.dispatch(t)
			r := newRig(url, projectaccesstest.StaticAccount("token"), st, askingOn(clocktest.New(rigStart)))
			check := func() <-chan error { return r.checking(t.Context(), person) }
			var err error
			if c.hangs {
				err = r.askEndsAfter(t, "the ask of "+c.name+"'s Dispatch, at the gate's AskTimeout", hold.AskTimeout, calls, check)
			} else {
				err = testwait.Receive(t, "Check("+person+") against "+c.name+" with the ask clock unmoved", check())
			}
			if !isHeld(err) {
				t.Fatalf("Check(%s), kept held, against %s = %v, want hold.ErrHeld: %s is no answer", person, c.name, err, c.name)
			}
			if calls != nil {
				if got := calls(); got != 1 {
					t.Fatalf("Check(%s) against %s asked Dispatch %d questions, want 1", person, c.name, got)
				}
			}
		})
	}

	t.Run("an answer naming a member kind the broker does not know", func(t *testing.T) {
		const person = "guest@example.com"
		keepHeld(t, st, person, kept)
		r := newRig(answering(t, http.StatusOK, fmt.Sprintf(`{"person":%q,"member_kind":"guest","member_kind_as_of":%[2]q,"held":false,"as_of":%[2]q}`, person, asOf.Format(time.RFC3339Nano))),
			projectaccesstest.StaticAccount("token"), st)
		if err := r.gate.Check(ctx, person); err != nil {
			t.Fatalf("Check(%s) answered not held under an unknown member kind = %v, want nil: its held decodes, so it is an answer", person, err)
		}
		if held, at, found := standing(t, st, person); !found || held || !at.Equal(asOf) {
			t.Fatalf("person_standing for %s = held %t as of %v (found %t), want the answer kept: not held as of %v", person, held, at, found, asOf)
		}
	})

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(fmt.Sprintf("a %d refusing the broker's own account", status), func(t *testing.T) {
			person := "refused" + strconv.Itoa(status) + "@example.com"
			keepHeld(t, st, person, kept)
			r := newRig(answering(t, status, `{"code":"ACCESS_ACCOUNT_REQUIRED","error":"not listed"}`), projectaccesstest.StaticAccount("token"), st)
			for _, checked := range []string{person, "nobody" + strconv.Itoa(status) + "@example.com"} {
				if err := r.gate.Check(ctx, checked); !errors.Is(err, hold.ErrUncheckable) || errors.Is(err, hold.ErrHeld) {
					t.Fatalf("Check(%s) with Dispatch answering %d = %v, want hold.ErrUncheckable alone", checked, status, err)
				}
			}
			if logged := r.logs.at(slog.LevelError, "", ""); len(logged) != 1 {
				t.Fatalf("two checks refused by Dispatch's %d in a minute logged %d ERROR lines, want 1: %+v", status, len(logged), logged)
			}
			if warned := r.logs.at(slog.LevelWarn, "", ""); len(warned) != 0 {
				t.Fatalf("a refusal of the broker's own account logged %+v at WARN, want nothing served", warned)
			}
		})
	}
}

func TestADispatchThatAnswersNoHeldIsLoggedOnceAMinuteForEveryone(t *testing.T) {
	ctx := t.Context()
	st := storetest.Open(t)
	kept := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	keepHeld(t, st, ada, kept)
	if _, err := st.KeepPersonAnswer(ctx, bob, projectaccess.MemberFull, kept, new(false), kept, nil, 0); err != nil {
		t.Fatal(err)
	}
	asOf := time.Now().UTC().Truncate(time.Microsecond)
	r := newRig(answering(t, http.StatusOK, fmt.Sprintf(`{"person":"x","member_kind":"full","held":false,"as_of":%q}`, asOf.Format(time.RFC3339Nano))),
		projectaccesstest.StaticAccount("token"), st)
	if err := r.gate.Check(ctx, ada); !isHeld(err) {
		t.Fatalf("Check(%s), kept held, against a Dispatch that answers no held = %v, want hold.ErrHeld", ada, err)
	}
	for _, person := range []string{bob, carol, bob, carol} {
		if err := r.gate.Check(ctx, person); err != nil {
			t.Fatalf("Check(%s) against a Dispatch that answers no held = %v, want nil: served on the answer kept for them", person, err)
		}
	}
	if warned := r.logs.at(slog.LevelWarn, servedWarning, ""); len(warned) != 0 {
		t.Fatalf("a Dispatch that answers no held logged %+v, want no line per person that Dispatch could not be asked", warned)
	}
	for _, lastAnswer := range []string{"not_held", "none"} {
		if got := r.unchecked(t, lastAnswer); got != 0 {
			t.Fatalf("broker_hold_unchecked_total{last_answer=%q} against a Dispatch that answers no held = %d, want 0", lastAnswer, got)
		}
	}
	noHeld := r.logs.at(slog.LevelWarn, oldDispatchWarning, "")
	if len(noHeld) != 1 || !strings.Contains(noHeld[0].attrs["error"], "names no member_kind_as_of") {
		t.Fatalf("five checks in a minute against an older Dispatch logged %+v, want one WARN %q naming the error", noHeld, oldDispatchWarning)
	}
	if all := r.logs.at(slog.LevelWarn, "", ""); len(all) != 1 {
		t.Fatalf("five checks in a minute against a Dispatch that answers no held logged %d WARN lines, want 1: %+v", len(all), all)
	}
	r.clock.Advance(time.Minute)
	if err := r.gate.Check(ctx, bob); err != nil {
		t.Fatalf("Check(%s) a minute later = %v, want nil", bob, err)
	}
	if got := len(r.logs.at(slog.LevelWarn, oldDispatchWarning, "")); got != 2 {
		t.Fatalf("a check a minute later left %d lines %q, want 2", got, oldDispatchWarning)
	}

	logged := &logs{}
	second := &rig{client: r.client, clock: r.clock, logs: logged, registry: metrics.New()}
	second.gate = hold.New(hold.Config{Access: r.client, Log: slog.New(logged), Metrics: second.registry, Now: r.clock.Now})
	noTime, cancel := context.WithTimeout(ctx, hold.ReadReserve/2)
	defer cancel()
	if err := second.gate.Check(noTime, bob); err != nil {
		t.Fatalf("Check(%s) with half the read reserve left and a young answer naming no held cached = %v, want nil", bob, err)
	}
	if warned := second.logs.at(slog.LevelWarn, servedWarning, ""); len(warned) != 0 || second.unchecked(t, "not_held") != 0 {
		t.Fatalf("Check(%s) with half the read reserve left logged %+v and counted %d, want no line per person and no count", bob, warned, second.unchecked(t, "not_held"))
	}
	if got := len(second.logs.at(slog.LevelWarn, oldDispatchWarning, "")); got != 1 {
		t.Fatalf("Check(%s) with half the read reserve left logged %d lines %q, want 1", bob, got, oldDispatchWarning)
	}
}

func TestAHangingDispatchServesALaterCheckAtTheOriginalDeadline(t *testing.T) {
	databaseURL := storetest.URL(t)
	asOf := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	keeper := newRig(answering(t, http.StatusOK, fmt.Sprintf(`{"person":%q,"member_kind":"full","member_kind_as_of":%[2]q,"held":false,"as_of":%[2]q}`, ada, asOf.Format(time.RFC3339Nano))),
		projectaccesstest.StaticAccount("token"), openStore(t, databaseURL))
	_ = keeper.gate.Check(t.Context(), ada)
	keeper.awaitKept(t)
	url, calls := never(t)
	r := newRig(url, projectaccesstest.StaticAccount("token"), openStore(t, databaseURL),
		askingOn(clocktest.New(rigStart.AddDate(100, 0, 0))),
		callingOn(clocktest.New(rigStart)))
	callout := func() <-chan error {
		ctx, cancel := context.WithDeadline(t.Context(), r.ask.Now().Add(calloutBudget))
		t.Cleanup(cancel)
		return r.checking(ctx, ada)
	}

	if err := r.askEndsAfter(t, "the first check of "+ada+" while Dispatch hangs, at the callout's deadline less the gate's read reserve",
		calloutBudget-hold.ReadReserve, calls, callout); err != nil {
		t.Fatalf("Check(%s) while Dispatch hangs = %v, want nil, served from the kept row", ada, err)
	}
	if got := calls(); got != 1 {
		t.Fatalf("the first check asked the hanging Dispatch %d times, want 1", got)
	}
	r.call.AwaitArmed(t, "the hanging call's requestTimeout on the call clock", 1)
	short, cancel := context.WithDeadline(t.Context(), r.ask.Now().Add(hold.ReadReserve/2))
	defer cancel()
	if v := r.gate.Decide(short, ada); v.Kind != hold.AskBudgetElapsed {
		t.Fatalf("admission with no time to wait while the shared question is pending = %v (%v), want AskBudgetElapsed", v.Kind, v.Err)
	}
	r.clock.Advance(3 * time.Second)
	if v := r.gate.Decide(short, ada); v.Kind != hold.Served {
		t.Errorf("admission with no time to wait after the shared ask cutoff = %v (%v), want Served from saved standing", v.Kind, v.Err)
	}
	if err := testwait.Receive(t, "the later check at the original ask deadline", callout()); err != nil {
		t.Fatalf("Check(%s) at the original ask deadline = %v, want saved not-held", ada, err)
	}
	if got := calls(); got != 1 {
		t.Fatalf("the later check asked the hanging Dispatch again (%d calls in all), want it answered from the kept row with no new call", got)
	}
}

func TestHoldGateKeepsAnswerThirtySeconds(t *testing.T) {
	ctx := t.Context()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull, bob: projectaccess.MemberFull})
	r := newRig(dispatch.URL, dispatch.Account, st)
	check := func(person string, wantHeld bool, wantCalls int, when string) {
		t.Helper()
		err := r.gate.Check(ctx, person)
		if wantHeld && !isHeld(err) || !wantHeld && err != nil {
			t.Fatalf("Check(%s) %s = %v, want held %t", person, when, err, wantHeld)
		}
		if got := dispatch.Calls(); got != wantCalls {
			t.Fatalf("Check(%s) %s left %d calls to Dispatch in all, want %d", person, when, got, wantCalls)
		}
	}
	check(ada, false, 1, "first")
	dispatch.SetHeld(ada, true)
	r.clock.Advance(projectaccess.CacheTTL - time.Second)
	check(ada, false, 1, "just under thirty seconds later, after Dispatch held her")
	r.clock.Advance(time.Second)
	check(ada, true, 2, "thirty seconds later")
	r.awaitKept(t)
	refuseWrites(t, st)
	check(ada, true, 2, "again, with person_standing refusing writes: the answer it already wrote is not written again")
	allowWrites(t, st)

	if kind, err := r.client.MemberKind(ctx, bob); err != nil || kind != projectaccess.MemberFull {
		t.Fatalf("MemberKind(%s) = %q, %v; want full", bob, kind, err)
	}
	check(bob, false, 3, "after MemberKind fetched his answer")
	r.awaitKept(t)
	if held, _, found := standing(t, st, bob); !found || held {
		t.Fatalf("person_standing for %s after the gate checked the answer MemberKind fetched = held %t (found %t), want it kept, not held", bob, held, found)
	}
}

func TestHoldGateUsesTheClientsFailureMemory(t *testing.T) {
	ctx := t.Context()
	url, calls, end := stalling(t)
	r := newRig(url, projectaccesstest.StaticAccount("token"), storetest.Open(t), askingOn(clocktest.New(rigStart)))
	err := r.askEndsAfter(t, "the ask of a Dispatch that never answers, at the gate's AskTimeout", hold.AskTimeout, calls,
		func() <-chan error { return r.checking(ctx, ada) })
	if err != nil {
		t.Fatalf("Check(%s) against a Dispatch that never answers, with no answer kept = %v, want nil, served unchecked", ada, err)
	}
	end()
	r.settle(t, ada)
	before := calls()
	r.clock.Advance(2*time.Second - time.Millisecond)
	if err := testwait.Receive(t, "the check a millisecond before the client's failure memory ends, with the ask clock unmoved", r.checking(ctx, ada)); err != nil {
		t.Fatalf("Check(%s) a millisecond before the client's failure memory ends = %v, want nil", ada, err)
	}
	if got := calls() - before; got != 0 {
		t.Fatalf("a check inside the client's two-second failure memory asked Dispatch %d more question(s), want none", got)
	}
	r.clock.Advance(time.Millisecond)
	if err := testwait.Receive(t, "the check once the client's failure memory ended, with the ask clock unmoved", r.checking(ctx, ada)); err != nil {
		t.Fatalf("Check(%s) once the client's failure memory ended = %v, want nil", ada, err)
	}
	if got := calls() - before; got != 1 {
		t.Fatalf("a check once the client's two-second failure memory ended asked Dispatch %d more question(s), want 1", got)
	}
}

type delayedHoldCounts struct {
	*store.Store
	afterRead func()
	once      sync.Once
}

func (k *delayedHoldCounts) AccessCounts(ctx context.Context, names []accesscount.Name) (accesscount.Counts, error) {
	counts, err := k.Store.AccessCounts(ctx, names)
	k.once.Do(k.afterRead)
	return counts, err
}

func TestAdmissionUsesSavedHoldAfterDispatchAskExpires(t *testing.T) {
	const countsDelay = 40 * time.Millisecond
	const askTimeout = 100 * time.Millisecond
	for _, tc := range []struct {
		name       string
		fresh      bool
		callerWait time.Duration
	}{
		{name: "shared ask"},
		{name: "fresh ask", fresh: true},
		{name: "short caller", callerWait: 70 * time.Millisecond},
		{name: "short fresh caller", fresh: true, callerWait: 70 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := rigStart.AddDate(100, 0, 0)
			clk := clocktest.New(start)
			st := storetest.Open(t)
			at, keptUntil := start.Add(-time.Minute), start.Add(time.Hour)
			if _, err := st.KeepPersonAnswer(t.Context(), ada, projectaccess.MemberFull, at, new(false), at, &keptUntil, 0); err != nil {
				t.Fatal(err)
			}
			url, calls := never(t)
			client := projectaccess.New(url, projectaccesstest.StaticAccount("token"), nil)
			client.UseClock(clk.Now)
			client.Keep(&delayedHoldCounts{Store: st, afterRead: func() { clk.Advance(countsDelay) }}, slog.New(slog.DiscardHandler), nil)
			gate := hold.New(hold.Config{Access: client, Clock: clk, Now: clk.Now, AskTimeout: askTimeout})
			ctx := t.Context()
			if tc.fresh {
				ctx = projectaccess.Fresh(ctx)
			}
			wantWait, wantKind, wantUntil := countsDelay+askTimeout, hold.Served, keptUntil
			if tc.callerWait != 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, start.Add(tc.callerWait+hold.ReadReserve))
				defer cancel()
				wantWait, wantKind, wantUntil = tc.callerWait, hold.AskBudgetElapsed, time.Time{}
			}
			decision := make(chan hold.Verdict, 1)
			go func() { decision <- gate.Decide(ctx, ada) }()
			testwait.Until(t, "the hold question to reach Dispatch", func() (int, bool) {
				n := calls()
				return n, n == 1
			})
			if got := clk.Now().Sub(start); got != countsDelay {
				t.Fatalf("time spent before asking Dispatch = %s, want %s", got, countsDelay)
			}
			armed := clk.AwaitArmed(t, "the deadline for the hold question", 1)
			if got := armed[0].Sub(start); got != wantWait {
				t.Errorf("deadline from the start of admission = %s, want %s", got, wantWait)
			}
			clk.Set(armed[0])
			if got := testwait.Receive(t, "admission after the selected deadline", decision); got.Kind != wantKind || !got.Until.Equal(wantUntil) {
				t.Errorf("admission after a hanging Dispatch question = %+v, want kind %v and deadline %v", got, wantKind, wantUntil)
			}
		})
	}
}

func TestAFreshAskCanceledByTheCallerCannotServeAfterTheAskCutoff(t *testing.T) {
	const callerWait = 70 * time.Millisecond
	const askTimeout = 100 * time.Millisecond
	start := rigStart.AddDate(100, 0, 0)
	clk := clocktest.New(start)
	st := storetest.Open(t)
	at := start.Add(-time.Minute)
	if _, err := st.KeepPersonAnswer(t.Context(), ada, projectaccess.MemberFull, at, new(false), at, nil, 0); err != nil {
		t.Fatal(err)
	}

	started, canceled, resume := make(chan struct{}), make(chan struct{}), make(chan struct{})
	allowReturn := sync.OnceFunc(func() { close(resume) })
	defer allowReturn()
	client := projectaccess.New("http://dispatch.invalid", projectaccesstest.StaticAccount("token"), &http.Client{Transport: holdTestTransport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		close(canceled)
		<-resume
		return nil, r.Context().Err()
	})})
	client.UseClock(clk.Now)
	client.Keep(st, slog.New(slog.DiscardHandler), nil)
	gate := hold.New(hold.Config{Access: client, Clock: clk, Now: clk.Now, AskTimeout: askTimeout})
	ctx, cancel := context.WithDeadline(projectaccess.Fresh(t.Context()), start.Add(callerWait+hold.ReadReserve))
	defer cancel()
	decision := make(chan hold.Verdict, 1)
	go func() { decision <- gate.Decide(ctx, ada) }()

	testwait.Receive(t, "the fresh question to start", (<-chan struct{})(started))
	clk.Set(start.Add(callerWait))
	testwait.Receive(t, "the fresh question to end at the earlier caller cutoff", (<-chan struct{})(canceled))
	clk.Set(start.Add(askTimeout + time.Millisecond))
	allowReturn()
	if got := testwait.Receive(t, "the verdict after resuming past the ask cutoff", decision); got.Kind != hold.AskBudgetElapsed {
		t.Fatalf("late verdict after the caller cutoff ended the fresh question = %v, want AskBudgetElapsed", got.Kind)
	}
}

const calloutBudget = 1500 * time.Millisecond

func TestAHangingDispatchIsAnsweredFromTheKeptRowWithinTheCalloutsBudget(t *testing.T) {
	databaseURL := storetest.URL(t)
	asOf := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	keep := func(person string, held bool) {
		t.Helper()
		body := fmt.Sprintf(`{"person":%q,"member_kind":"full","member_kind_as_of":%[3]q,"held":%[2]t,"as_of":%[3]q}`, person, held, asOf.Format(time.RFC3339Nano))
		keeper := newRig(answering(t, http.StatusOK, body), projectaccesstest.StaticAccount("token"), openStore(t, databaseURL))
		_ = keeper.gate.Check(t.Context(), person)
		keeper.awaitKept(t)
		if kept, _, found := standing(t, openStore(t, databaseURL), person); !found || kept != held {
			t.Fatalf("person_standing for %s = held %t (found %t), want held %t kept", person, kept, found, held)
		}
	}
	keep(ada, false)
	keep(bob, true)

	url, calls, end := stalling(t)
	r := newRig(url, projectaccesstest.StaticAccount("token"), openStore(t, databaseURL), askingOn(clocktest.New(rigStart.AddDate(100, 0, 0))))
	callout := func(person string) <-chan error {
		ctx, cancel := context.WithDeadline(t.Context(), r.ask.Now().Add(calloutBudget))
		t.Cleanup(cancel)
		return r.checking(ctx, person)
	}
	hanging := func(person string) error {
		t.Helper()
		return r.askEndsAfter(t, "the ask of "+person+" while Dispatch hangs, at the callout's deadline less the gate's read reserve",
			calloutBudget-hold.ReadReserve, calls, func() <-chan error { return callout(person) })
	}
	unmoved := func(person, when string) error {
		t.Helper()
		return testwait.Receive(t, "the check of "+person+" "+when+", with the ask clock unmoved", callout(person))
	}

	if err := hanging(ada); err != nil {
		t.Errorf("Check(%s) while Dispatch hangs, kept not held = %v, want nil, served from the kept row", ada, err)
	}
	if got := r.unchecked(t, "not_held"); got != 1 {
		t.Errorf("broker_hold_unchecked_total{last_answer=\"not_held\"} after ada's check = %d, want 1", got)
	}
	if got := len(r.logs.at(slog.LevelWarn, "broker: Dispatch could not be asked whether a person is held; serving on its last answer", ada)); got != 1 {
		t.Errorf("WARN lines serving %s on her last answer = %d, want 1", ada, got)
	}
	if err := hanging(bob); !isHeld(err) {
		t.Errorf("Check(%s) while Dispatch hangs, kept held = %v, want hold.ErrHeld alone", bob, err)
	}
	end()
	r.settle(t, ada)
	before := calls()
	if err := unmoved(ada, "on her redial at once"); err != nil {
		t.Errorf("Check(%s) on her redial at once = %v, want nil, served from the kept row", ada, err)
	}
	if got := calls() - before; got != 0 {
		t.Errorf("ada's redial at once asked Dispatch %d question(s), want none: the ask's end is remembered", got)
	}
	r.clock.Advance(5 * time.Second)
	if err := unmoved(ada, "on her redial once the failure is forgotten"); err != nil {
		t.Errorf("Check(%s) on her redial once the failure is forgotten = %v, want nil, served from the kept row", ada, err)
	}
	if got := calls() - before; got != 1 {
		t.Errorf("ada's redial once the failure is forgotten asked Dispatch %d question(s) in all since the stall ended, want 1", got)
	}
}

func TestACallerWithNoTimeToAskIsServedFromTheCache(t *testing.T) {
	asOf := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"person":%q,"member_kind":"full","member_kind_as_of":%[2]q,"held":false,"as_of":%[2]q}`, ada, asOf.Format(time.RFC3339Nano))
	}))
	t.Cleanup(server.Close)
	r := newRig(server.URL, projectaccesstest.StaticAccount("token"), storetest.Open(t))
	if err := r.gate.Check(t.Context(), ada); err != nil {
		t.Fatalf("Check(%s) with Dispatch answering her not held = %v, want nil", ada, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := r.gate.Check(ctx, ada); err != nil {
		t.Errorf("Check(%s) with 0.3 s left and her answer cached = %v, want nil, served from the cache", ada, err)
	}
	if got := r.unchecked(t, "not_held"); got != 0 {
		t.Errorf("broker_hold_unchecked_total{last_answer=\"not_held\"} after the check with 0.3 s left = %d, want 0: the cached answer is Dispatch's", got)
	}
	if got := len(r.logs.at(slog.LevelWarn, servedWarning, ada)); got != 0 {
		t.Errorf("WARN lines serving %s on her last answer after the check with 0.3 s left = %d, want 0", ada, got)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Errorf("Dispatch was asked %d questions, want 1: the check with 0.3 s left asks none", calls)
	}
}

func TestHoldGateKeepsTheLatestAnswer(t *testing.T) {
	ctx := t.Context()
	databaseURL := storetest.URL(t)
	t2 := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	t1 := t2.Add(-time.Second)
	later := newRig(answering(t, http.StatusOK, fmt.Sprintf(`{"person":"ada","member_kind":"full","member_kind_as_of":%[1]q,"held":false,"as_of":%[1]q}`, t2.Format(time.RFC3339Nano))),
		projectaccesstest.StaticAccount("token"), openStore(t, databaseURL))
	earlier := newRig(answering(t, http.StatusOK, fmt.Sprintf(`{"person":"ada","member_kind":"full","member_kind_as_of":%[1]q,"held":true,"as_of":%[1]q}`, t1.Format(time.RFC3339Nano))),
		projectaccesstest.StaticAccount("token"), openStore(t, databaseURL))
	if err := later.gate.Check(ctx, ada); err != nil {
		t.Fatalf("Check(%s) given not held as of t2 = %v, want nil", ada, err)
	}
	later.awaitKept(t)
	earlier.clock.Advance(time.Second)
	if err := earlier.gate.Check(ctx, ada); !isHeld(err) {
		t.Fatalf("Check(%s) given held as of t1, asked later = %v, want hold.ErrHeld: the gate answers from Dispatch's answer", ada, err)
	}
	if held, at, found := standing(t, openStore(t, databaseURL), ada); !found || held || !at.Equal(t2) {
		t.Fatalf("person_standing for %s = held %t as of %v (found %t), want not held as of t2 %v: an answer Dispatch gave earlier never replaces a later one", ada, held, at, found, t2)
	}
}

func TestTheHoldGatesAnswerLeavesItsKeptKindServed(t *testing.T) {
	ctx := t.Context()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull})
	r := newRig(dispatch.URL, dispatch.Account, st)
	if err := r.gate.Check(ctx, ada); err != nil {
		t.Fatalf("Check(%s) answered full, not held = %v, want nil", ada, err)
	}
	r.awaitKept(t)
	_, heldAsOf, found := standing(t, st, ada)
	member, kept, err := st.KeptMemberKind(ctx, ada)
	if !found || err != nil || !kept || member.Kind != projectaccess.MemberFull || !member.AsOf.Equal(heldAsOf) {
		t.Fatalf("after the gate checked ada: hold kept %t as of %v; member kind %+v kept %t, %v; want both kept, full, at one as_of", found, heldAsOf, member, kept, err)
	}
	dispatch.SetDown(true)
	r.clock.Advance(projectaccess.CacheTTL)
	if kind, err := r.client.MemberKind(ctx, ada); err != nil || kind != projectaccess.MemberFull {
		t.Fatalf("MemberKind(%s) while Dispatch is down = %q, %v; want full, the kept kind beside the gate's hold", ada, kind, err)
	}
	if err := r.gate.Check(ctx, ada); err != nil {
		t.Fatalf("Check(%s) while Dispatch is down = %v, want nil: kept not held", ada, err)
	}
}

func TestHoldGateKeepsTheHeldAnswerAgainstAnOlderNotHeld(t *testing.T) {
	ctx := t.Context()
	databaseURL := storetest.URL(t)
	t2 := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	t1 := t2.Add(-time.Second)
	newerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"person":"ada","member_kind":"full","member_kind_as_of":%[1]q,"held":true,"as_of":%[1]q}`, t2.Format(time.RFC3339Nano))
	}))
	t.Cleanup(newerServer.Close)
	olderServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"person":"ada","member_kind":"full","member_kind_as_of":%[1]q,"held":false,"as_of":%[1]q}`, t1.Format(time.RFC3339Nano))
	}))
	t.Cleanup(olderServer.Close)
	newer := newRig(newerServer.URL, projectaccesstest.StaticAccount("token"), openStore(t, databaseURL))
	older := newRig(olderServer.URL, projectaccesstest.StaticAccount("token"), openStore(t, databaseURL))
	if err := newer.gate.Check(ctx, ada); !isHeld(err) {
		t.Fatalf("Check(%s) given held as of t2 = %v, want hold.ErrHeld", ada, err)
	}
	older.clock.Advance(time.Second)
	if err := older.gate.Check(ctx, ada); err != nil {
		t.Fatalf("Check(%s) given not held as of t1, asked later = %v, want nil: the gate answers from Dispatch's answer", ada, err)
	}
	older.awaitKept(t)
	newerServer.Close()
	olderServer.Close()
	older.clock.Advance(projectaccess.CacheTTL)
	if err := older.gate.Check(ctx, ada); !isHeld(err) {
		t.Fatalf("Check(%s) with Dispatch stopped, after a held answer as of t2 and a not-held one as of t1 = %v, want hold.ErrHeld: the older not-held answer must not replace the held one", ada, err)
	}
	if err := newRig(olderServer.URL, projectaccesstest.StaticAccount("token"), openStore(t, databaseURL)).gate.Check(ctx, ada); !isHeld(err) {
		t.Fatalf("Check(%s) at a new gate with Dispatch stopped = %v, want hold.ErrHeld", ada, err)
	}
}

func TestHoldGateRefusesWhenAHeldAnswerCannotBeWritten(t *testing.T) {
	t.Run("while the write fails and once it is taken", func(t *testing.T) {
		ctx := t.Context()
		st := storetest.Open(t)
		dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull, bob: projectaccess.MemberFull})
		dispatch.SetHeld(ada, true)
		r := newRig(dispatch.URL, dispatch.Account, st)
		refuseWrites(t, st)
		err := r.gate.Check(ctx, ada)
		if !errors.Is(err, hold.ErrUncheckable) || !errors.Is(err, hold.ErrHeld) {
			t.Fatalf("Check(%s) held, with person_standing refusing writes = %v, want hold.ErrUncheckable and hold.ErrHeld", ada, err)
		}
		err = r.gate.Check(ctx, ada)
		if !errors.Is(err, hold.ErrUncheckable) || !errors.Is(err, hold.ErrHeld) {
			t.Fatalf("Check(%s) again from the cached answer, the write still failing = %v, want hold.ErrUncheckable and hold.ErrHeld", ada, err)
		}
		for range 2 {
			if err := r.gate.Check(ctx, bob); err != nil {
				t.Fatalf("Check(%s) not held, with person_standing refusing writes = %v, want nil", bob, err)
			}
		}
		r.awaitKept(t)
		if warned := r.logs.at(slog.LevelWarn, "", bob); len(warned) != 1 || warned[0].attrs["error"] == "" {
			t.Fatalf("two checks of the one not-held answer for %s that could not be written logged %+v, want one WARN line with the error: that answer is tried once", bob, warned)
		}

		dispatch.SetDown(true)
		r.clock.Advance(projectaccess.CacheTTL)
		err = r.gate.Check(ctx, ada)
		if !errors.Is(err, hold.ErrHeld) || !errors.Is(err, hold.ErrUncheckable) {
			t.Fatalf("Check(%s) with Dispatch stopped and the write still failing = %v, want her held from the client's memory, still unwritten", ada, err)
		}
		if _, _, found := standing(t, st, ada); found {
			t.Fatalf("person_standing holds a row for %s while it refuses writes", ada)
		}

		allowWrites(t, st)
		dispatch.SetDown(false)
		r.clock.Advance(projectaccess.CacheTTL)
		if err := r.gate.Check(ctx, ada); !isHeld(err) {
			t.Fatalf("Check(%s) once the store takes writes and Dispatch answers = %v, want hold.ErrHeld alone", ada, err)
		}
		if held, _, found := standing(t, st, ada); !found || !held {
			t.Fatalf("person_standing for %s once the store takes writes = held %t (found %t), want held", ada, held, found)
		}
	})

	t.Run("a caller that hangs up does not stop the write", func(t *testing.T) {
		ctx := t.Context()
		st := storetest.Open(t)
		dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull})
		dispatch.SetHeld(ada, true)
		r := newRig(dispatch.URL, dispatch.Account, st)
		blocker, err := st.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
		if _, err := blocker.Exec(ctx, `lock table person_standing in share mode`); err != nil {
			t.Fatal(err)
		}
		caller, hangUp := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- r.gate.Check(caller, ada) }()
		storetest.AwaitLockWaiters(t, st.Pool, blocker, 1)
		hangUp()
		if err := <-done; err == nil {
			t.Fatalf("Check(%s) whose caller hung up while the write waited = nil, want a refusal of a caller that is gone", ada)
		}
		time.Sleep(100 * time.Millisecond)
		if err := blocker.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if answer, err := r.client.Person(ctx, ada); err != nil || !answer.Held || answer.Unkept != nil {
			t.Fatalf("Person(%s) once the lock is let go = %+v, %v; want held and kept: the write goes on", ada, answer, err)
		}
		if held, _, found := standing(t, st, ada); !found || !held {
			t.Fatalf("person_standing for %s after its caller hung up mid-write = held %t (found %t), want held", ada, held, found)
		}
	})
}

// TestAReleaseThatCannotBeSavedIsNotRefusedOnTheSavedHold: Dispatch releases a person whose held
// answer person_standing keeps, while person_standing refuses writes. A check with no time left to
// ask Dispatch (projectaccess.Fresh, as a relayed approval near its deadline reads) is answered
// from the answer kept, not from the cache, and the kept row still holds her. With nothing to save
// the release again, she would stay refused until something else asked Dispatch about her, where
// R4 ends a hold within 40 seconds of its release. The gate serves the release it could not save,
// and the first such check that can write saves it.
func TestAReleaseThatCannotBeSavedIsNotRefusedOnTheSavedHold(t *testing.T) {
	ctx := t.Context()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull})
	dispatch.SetHeld(ada, true)
	r := newRig(dispatch.URL, dispatch.Account, st)
	if err := r.gate.Check(ctx, ada); !isHeld(err) {
		t.Fatalf("Check(%s) held = %v, want hold.ErrHeld", ada, err)
	}
	if held, _, found := standing(t, st, ada); !found || !held {
		t.Fatalf("person_standing for %s after the held answer = held %t (found %t), want held: the checks below would prove nothing", ada, held, found)
	}

	dispatch.SetHeld(ada, false)
	r.clock.Advance(projectaccess.CacheTTL)
	refuseWrites(t, st)
	if err := r.gate.Check(ctx, ada); err != nil {
		t.Fatalf("Check(%s) released by Dispatch, its save refused = %v, want nil", ada, err)
	}
	if held, _, found := standing(t, st, ada); !found || !held {
		t.Fatalf("person_standing for %s while it refuses writes = held %t (found %t), want the held row still: the checks below would prove nothing", ada, held, found)
	}
	noTimeLeft := func() error {
		t.Helper()
		short, cancel := context.WithTimeout(projectaccess.Fresh(ctx), 300*time.Millisecond)
		defer cancel()
		return r.gate.Check(short, ada)
	}
	r.awaitKept(t)
	if err := noTimeLeft(); err != nil {
		t.Fatalf("a fresh Check(%s) with 0.3 s left, after a release whose save failed = %v, want nil: Dispatch's latest answer releases her", ada, err)
	}

	allowWrites(t, st)
	if err := noTimeLeft(); err != nil {
		t.Fatalf("a fresh Check(%s) with 0.3 s left once the store takes writes = %v, want nil", ada, err)
	}
	if held, _, found := standing(t, st, ada); !found || held {
		t.Fatalf("person_standing for %s once the store takes writes = held %t (found %t), want not held: the check saved the release again", ada, held, found)
	}
}

type heldSaveGate struct {
	*store.Store
	started, release, done chan struct{}
	once                   sync.Once
}

func (s *heldSaveGate) KeepPersonAnswer(ctx context.Context, person, kind string, kindAt time.Time, held *bool, at time.Time, until *time.Time, count int64) (bool, error) {
	blocked := false
	if held != nil && *held {
		s.once.Do(func() {
			blocked = true
			close(s.started)
			<-s.release
		})
	}
	if blocked {
		defer close(s.done)
	}
	return s.Store.KeepPersonAnswer(ctx, person, kind, kindAt, held, at, until, count)
}

func TestAnAnswerThatHoldsAPersonIsNotLostWhileItsSaveWaits(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull})
	ask := clocktest.New(rigStart)
	r := newRig(dispatch.URL, dispatch.Account, st, askingOn(ask))
	save := &heldSaveGate{Store: st, started: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	r.client.Keep(save, slog.New(r.logs), r.registry)
	release := sync.OnceFunc(func() { close(save.release) })
	defer release()
	if got := r.gate.Decide(t.Context(), ada); got.Kind != hold.Served {
		t.Fatalf("the initial not-held answer gave %v, want served", got.Kind)
	}
	r.clock.Advance(projectaccess.CacheTTL)
	dispatch.SetHeld(ada, true)
	verdict := make(chan hold.Verdict, 1)
	go func() { verdict <- r.gate.Decide(t.Context(), ada) }()
	testwait.Receive(t, "the timely held answer to reach its blocked save", (<-chan struct{})(save.started))
	ask.Advance(hold.AskTimeout)
	got := testwait.Receive(t, "the hold check at its ask deadline with the save still blocked", (<-chan hold.Verdict)(verdict))
	release()
	testwait.Receive(t, "the blocked save to leave its gate", (<-chan struct{})(save.done))
	if got.Kind != hold.Held && got.Kind != hold.HeldUnkept {
		t.Fatalf("the timely held answer became %v while its save waited, want a held refusal", got.Kind)
	}
	t.Logf("the timely held answer refused at the ask deadline with the save still blocked: %v", got.Kind)
}

type holdTestTransport func(*http.Request) (*http.Response, error)

func (f holdTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestADirectAdmissionWaitsForATimelyHeldAnswer(t *testing.T) {
	refresh := time.Now()
	clk := clocktest.New(refresh.Add(15*time.Second - time.Millisecond))
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull})
	started, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	var second sync.Once
	var warm bool
	client := projectaccess.New(dispatch.URL, dispatch.Account, &http.Client{Transport: holdTestTransport(func(r *http.Request) (*http.Response, error) {
		if warm {
			second.Do(func() { close(started) })
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	})})
	client.UseClock(clk.Now)
	client.Keep(storetest.Open(t), slog.New(slog.DiscardHandler), nil)
	gate := hold.New(hold.Config{Access: client, Now: clk.Now, Clock: clk})
	if v := gate.Decide(t.Context(), ada); v.Kind != hold.Served {
		t.Fatalf("the warm check gave %v, want not held", v.Kind)
	}
	warm = true
	dispatch.SetHeld(ada, true)
	asked := refresh.Add(54 * time.Second)
	clk.Set(asked)
	first, joined := make(chan hold.Verdict, 1), make(chan hold.Verdict, 1)
	go func() { first <- gate.Decide(t.Context(), ada) }()
	testwait.Receive(t, "the first ask at R+54s", (<-chan struct{})(started))
	clk.Set(refresh.Add(56*time.Second + 100*time.Millisecond))
	go func() { joined <- gate.Decide(t.Context(), ada) }()
	clk.AwaitArmedCountAt(t, "both callers to wait until the first question's cutoff", asked.Add(hold.AskTimeout), 2)
	clk.Set(refresh.Add(56*time.Second + 500*time.Millisecond))
	finish()
	for _, result := range []<-chan hold.Verdict{first, joined} {
		if v := testwait.Receive(t, "the held verdict", result); v.Kind != hold.Held {
			t.Fatalf("the timely reply gave %v, want held", v.Kind)
		}
	}
	if got := dispatch.Calls(); got != 2 {
		t.Fatalf("Dispatch got %d asks, want the warm check and one shared ask", got)
	}
}

func TestHoldGateRemembersNoFailureOfACallerThatHungUp(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull})
	dispatch.SetHeld(ada, true)
	r := newRig(dispatch.URL, dispatch.Account, st)
	gone, hangUp := context.WithCancel(t.Context())
	hangUp()
	_ = r.gate.Check(gone, ada)
	if err := r.gate.Check(t.Context(), ada); !isHeld(err) {
		t.Fatalf("Check(%s) right after a caller that had hung up = %v, want hold.ErrHeld from Dispatch's answer", ada, err)
	}
}

func TestHoldGateChecksTheCanonicalLogin(t *testing.T) {
	ctx := t.Context()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull})
	dispatch.SetHeld(ada, true)
	r := newRig(dispatch.URL, dispatch.Account, st)
	if err := r.gate.Check(ctx, " Ada@Example.com "); !isHeld(err) || !strings.Contains(err.Error(), ada) {
		t.Fatalf("Check(%q) = %v, want hold.ErrHeld naming %s", " Ada@Example.com ", err, ada)
	}
	if held, _, found := standing(t, st, ada); !found || !held {
		t.Fatalf("person_standing for %s after checking %q = held %t (found %t), want held", ada, " Ada@Example.com ", held, found)
	}
	if err := r.gate.Check(ctx, "  "); err == nil || errors.Is(err, hold.ErrHeld) {
		t.Fatalf("Check of an empty person = %v, want an error that is not a hold", err)
	}
	var none *hold.Gate
	if err := none.Check(ctx, ada); err != nil {
		t.Fatalf("a nil gate's Check(%s) = %v, want nil", ada, err)
	}
}
