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

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The people the tests check.
const (
	ada   = "ada@example.com"
	bob   = "bob@example.com"
	carol = "carol@example.com"
	dave  = "dave@example.com"
)

// servedWarning is the line the gate logs, once a minute per person, for a person it serves while
// Dispatch cannot be asked.
const servedWarning = "broker: Dispatch could not be asked whether a person is held; serving on its last answer"

// rigStart is the moment every rig's clock starts at.
var rigStart = time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)

// line is one line a gate logged: its level, its message and each attribute as text.
type line struct {
	level   slog.Level
	message string
	attrs   map[string]string
}

// logs keeps every line a gate logs.
type logs struct{ logtest.Recorder }

// at is every line logged at level whose message is message (any message for "") and whose
// person attribute is person (any for "").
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

// rig is one broker process's gate over a store: its Dispatch client, which keeps its answers in
// the store as cmd/cipherd's does, the clock both time their memories by, the lines both log and
// the registry both count on.
type rig struct {
	gate   *hold.Gate
	client *projectaccess.Client
	// clock is the gate's Now and the client's, which the test moves by hand.
	clock *clocktest.Fake
	// ask is the clock the gate bounds each ask of Dispatch on (hold.Config.Clock), on a rig
	// built askingOn it, and nil, the wall clock, on every other.
	ask *clocktest.Fake
	// call is the clock the client bounds each call to Dispatch on (projectaccess.NewOn), on a
	// rig built callingOn it, and nil, the real clock, on every other.
	call     *clocktest.Fake
	logs     *logs
	registry *metrics.Registry
}

// rigOption configures the rig's clocks before it builds its Dispatch client and gate.
type rigOption func(r *rig, cfg *hold.Config)

// askingOn is the rig option whose gate bounds each ask of Dispatch on ask (hold.Config.Clock), a
// fake of its own beside the rig's clock, so a test moves an ask to its bound once the gate has
// armed it rather than waiting it out. The two stay apart: the client times its failure memory
// (failureTTL) and the age of a call in flight on the rig's clock, so moving the ask clock past
// two seconds does not turn a later read that joins the call in flight into one answered at once
// that Dispatch is still being asked.
func askingOn(ask *clocktest.Fake) rigOption {
	return func(r *rig, cfg *hold.Config) { r.ask, cfg.Clock = ask, ask }
}

// callingOn is the rig option whose client bounds each call to Dispatch on calls
// (projectaccess.NewOn), a fake of its own beside the rig's clock and ask clock, so a row that
// tests behavior while a call to Dispatch hangs keeps that call in flight by never moving calls
// rather than racing the client's real requestTimeout.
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

// unchecked is the broker_hold_unchecked_total sample labelled lastAnswer, 0 when there is none.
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

// openStore opens a second pool on the schema databaseURL names, closed when t ends: a second
// broker process's, or one a test closes.
func openStore(t *testing.T, databaseURL string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

// answering is a Dispatch whose person route answers every question status and body, until t
// ends.
func answering(t *testing.T, status int, body string) string {
	t.Helper()
	url, _ := answeringCounted(t, status, body)
	return url
}

// answeringCounted is answering with the number of questions it was asked.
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

// never is a Dispatch that answers nothing until the caller hangs up or t ends, and the number of
// questions it was asked.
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

// stalling is a Dispatch that holds each question open until the caller hangs up or the test ends
// the stall (end), and answers 503 at once to every question after that; with the number of
// questions it was asked. end returns once every question it held has had its answer written.
//
// Each held.Add must happen before end's held.Wait (sync.WaitGroup's rule for an Add from zero),
// and the network between a client and this handler orders nothing for the race detector. So
// end marks ended under mu before it waits, which orders every Add before the Wait, and a question
// that comes after end is answered at once without joining held.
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

// settle returns once r's client has no question about person in flight: it asks the client about
// person itself, which joins a question still in flight and returns once that ends, or, with none
// in flight, asks one of its own, which stalling answers 503 at once once its stall has ended. The
// gate is not asked, so it remembers nothing of this question.
func (r *rig) settle(t *testing.T, person string) {
	t.Helper()
	if _, err := r.client.Person(t.Context(), person); err == nil {
		t.Fatalf("the client's own question about %s was answered; want the stalled Dispatch's failure", person)
	}
}

// checking runs the gate's check of person under ctx on a goroutine of its own, and gives its error
// on the channel it returns. A check that waits on the ask clock so leaves the test goroutine free
// to move that clock, and one that must not wait is received with the clock unmoved, where a check
// that waited would fail the receive rather than hang the test. ctx is t.Context() or under it, so
// a wait that fails ends the check before t's cleanups stop the stand-ins.
func (r *rig) checking(ctx context.Context, person string) <-chan error {
	done := make(chan error, 1)
	go func() { done <- r.gate.Check(ctx, person) }()
	return done
}

// askEndsAfter starts a check (check) whose ask must end at its bound, span on from the ask clock's
// present. It waits until the gate has armed that bound and, by the stand-in's count of questions
// (calls), until the check's question has reached the stand-in, so the check is answered while
// Dispatch holds that question and no question of it comes after. It then fails t if the check
// returned before the bound, moves the ask clock span on, and receives the check's error. what
// names the ask and its bound, for a wait that fails: an ask armed at any other moment, or none,
// fails the wait for the arm.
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

// standing answers what the broker keeps for person, failing t when it cannot read it.
func standing(t *testing.T, st *store.Store, person string) (held bool, answeredAt time.Time, found bool) {
	t.Helper()
	held, answeredAt, _, found = standingUntil(t, st, person)
	return held, answeredAt, found
}

// standingUntil is standing with the deadline kept beside the answer, nil for none.
func standingUntil(t *testing.T, st *store.Store, person string) (held bool, answeredAt time.Time, notHeldUntil *time.Time, found bool) {
	t.Helper()
	standing, found, err := st.PersonStanding(context.Background(), person)
	if err != nil {
		t.Fatalf("PersonStanding(%s): %v", person, err)
	}
	return standing.Held, standing.AsOf, standing.NotHeldUntil, found
}

// keepHeld writes to person_standing that Dispatch held person as of asOf, as the client keeps a
// held answer of a full member.
func keepHeld(t *testing.T, st *store.Store, person string, asOf time.Time) {
	t.Helper()
	if _, err := st.KeepPersonAnswer(context.Background(), person, projectaccess.MemberFull, asOf, new(true), asOf, nil); err != nil {
		t.Fatalf("keep a held answer of %s: %v", person, err)
	}
}

// refuseWrites makes person_standing refuse every insert and update until allowWrites, as a
// database that takes reads and no writes.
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

// isHeld reports whether err refuses a held person and decides, matching hold.ErrHeld and not
// hold.ErrUncheckable.
func isHeld(err error) bool {
	return errors.Is(err, hold.ErrHeld) && !errors.Is(err, hold.ErrUncheckable)
}

// TestHeldWhenDispatchCannotBeAsked: with Dispatch's stand-in stopped, the gate answers from the
// last answer the broker kept. ada, whom Dispatch last answered held, is refused; bob, last
// answered not held, is served with one WARN line a minute and the counter labelled not_held;
// carol, of whom no answer is kept, is served the same way labelled none; and dave, whose kept
// answer the broker's database cannot read, is hold.ErrUncheckable. A new gate over the same
// database, Dispatch still stopped, answers ada, bob and carol alike.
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

// TestHoldGateReadsEachFailureAsCannotBeAsked: each way Dispatch fails to answer is a failure to
// ask, which the gate answers from the answer it kept: a person kept held stays held through
// every one. An answer naming a member kind the broker does not know, whose held decodes, is an
// answer: it serves the person and is kept. Dispatch refusing the broker's own account is
// hold.ErrUncheckable for every person, one kept held among them, logged at ERROR.
//
// The gate bounds each failure's ask on an ask clock of its own (hold.Config.Clock). A Dispatch
// that never answers is answered once its question has reached it and the ask clock reaches the
// gate's AskTimeout, the moment the ask armed, and not before. Every other failure is answered
// with that clock unmoved, so none waits the ask's bound. The check of each failure whose stand-in
// is a server, the one that never answers among them, asked it one question, so the client asked
// no second one before the gate answered.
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

// TestADispatchThatAnswersNoHeldIsLoggedOnceAMinuteForEveryone: an older Dispatch has no
// member_kind_as_of, so its held field is not usable. That is the deployment's state, not each person's, and
// Dispatch was asked: the gate answers each person from the answer it kept, as it does while
// Dispatch cannot be asked (ada, kept held, stays held; bob, kept not held, and carol, of whom no
// answer is kept, are served), and logs one WARN line a minute for everyone, naming the error. It
// logs no line per person that Dispatch could not be asked, and counts nobody in
// broker_hold_unchecked_total. A caller with no time left to ask, whose person the client holds a
// young answer naming no held for, is answered the same way: a second gate over the same client
// stands for the gate once its five-second memory of the answer has passed and the client's cache
// has not.
//
// The fault: the gate reading the answer as a failure to ask, as it did; bob and carol each get
// the per-person WARN line and a count, and the one line a minute is missing. The same fault on
// the path with no time to ask alone (its cached answer read as no answer, unasked for want of
// time): the second gate logs bob's per-person line and no line a minute.
func TestADispatchThatAnswersNoHeldIsLoggedOnceAMinuteForEveryone(t *testing.T) {
	ctx := t.Context()
	st := storetest.Open(t)
	kept := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	keepHeld(t, st, ada, kept)
	if _, err := st.KeepPersonAnswer(ctx, bob, projectaccess.MemberFull, kept, new(false), kept, nil); err != nil {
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
	noTime, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if err := second.gate.Check(noTime, bob); err != nil {
		t.Fatalf("Check(%s) with 0.3 s left and a young answer naming no held cached = %v, want nil", bob, err)
	}
	if warned := second.logs.at(slog.LevelWarn, servedWarning, ""); len(warned) != 0 || second.unchecked(t, "not_held") != 0 {
		t.Fatalf("Check(%s) with 0.3 s left logged %+v and counted %d, want no line per person and no count", bob, warned, second.unchecked(t, "not_held"))
	}
	if got := len(second.logs.at(slog.LevelWarn, oldDispatchWarning, "")); got != 1 {
		t.Fatalf("Check(%s) with 0.3 s left logged %d lines %q, want 1", bob, got, oldDispatchWarning)
	}
}

// At the original three-second cutoff, later readers use the saved answer
// without starting a second network call, even if the transport is still hung.
func TestAHangingDispatchServesALaterCheckAtTheOriginalDeadline(t *testing.T) {
	databaseURL := storetest.URL(t)
	asOf := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	_ = newRig(answering(t, http.StatusOK, fmt.Sprintf(`{"person":%q,"member_kind":"full","member_kind_as_of":%[2]q,"held":false,"as_of":%[2]q}`, ada, asOf.Format(time.RFC3339Nano))),
		projectaccesstest.StaticAccount("token"), openStore(t, databaseURL)).gate.Check(t.Context(), ada)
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
	r.clock.Advance(3 * time.Second)
	if err := testwait.Receive(t, "the later check at the original ask deadline", callout()); err != nil {
		t.Fatalf("Check(%s) at the original ask deadline = %v, want saved not-held", ada, err)
	}
	if got := calls(); got != 1 {
		t.Fatalf("the later check asked the hanging Dispatch again (%d calls in all), want it answered from the kept row with no new call", got)
	}
}

// TestHoldGateKeepsAnswerThirtySeconds: the gate answers from Dispatch's answer as long as the
// broker caches it, thirty seconds from its ask, so a hold Dispatch records after that answer is
// read at the first check after those thirty seconds. Each answer is written once, by the read
// that fetched it: the gate's check of a cached answer writes nothing, and one another caller
// fetched (the exchange's MemberKind) is kept by that caller's read.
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
	refuseWrites(t, st)
	check(ada, true, 2, "again, with person_standing refusing writes: the answer it already wrote is not written again")
	allowWrites(t, st)

	if kind, err := r.client.MemberKind(ctx, bob); err != nil || kind != projectaccess.MemberFull {
		t.Fatalf("MemberKind(%s) = %q, %v; want full", bob, kind, err)
	}
	check(bob, false, 3, "after MemberKind fetched his answer")
	if held, _, found := standing(t, st, bob); !found || held {
		t.Fatalf("person_standing for %s after the gate checked the answer MemberKind fetched = held %t (found %t), want it kept, not held", bob, held, found)
	}
}

// TestHoldGateUsesTheClientsFailureMemory: an ask of a Dispatch that never answers ends at the
// gate's three seconds, on the ask clock the gate bounds it on (hold.Config.Clock), which the test
// moves there once the ask has armed that moment and its question has reached Dispatch. The next
// check asks nothing for the client's failureTTL of two seconds, because Person and MemberKind
// share that one memory: an outage costs one call per person per two seconds, and a trade's
// membership decision and its hold retry together. The gate holds no second failure memory;
// keeping its former five seconds would leave the hold stale after the client was ready to ask
// again. The client's memory runs on the rig's clock, which the test moves apart from the ask
// clock, and each later check is answered with the ask clock unmoved.
//
// Control: the old five-second gate memory remains; the check once the client's two seconds have
// passed asks Dispatch no second question, and the test fails naming it.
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

// calloutBudget is the NATS auth service's whole decision (natscallout's decideBudget), the
// deadline of the context its introspection, and so this gate's check, runs under.
const calloutBudget = 1500 * time.Millisecond

// TestAHangingDispatchIsAnsweredFromTheKeptRowWithinTheCalloutsBudget: the NATS auth service gives
// a check the 1.5 s of its whole decision. While Dispatch hangs, a check with that budget asks it
// until the budget less the gate's read reserve, and is then answered from the row person_standing
// keeps, before the budget has run out: ada, kept not held, is served, with one WARN line and
// broker_hold_unchecked_total counting her; bob, kept held, is refused hold.ErrHeld. The ask's own
// end is a failure the client remembers (projectaccess.failureTTL): once the first questions have
// ended (stalling's end, settle), so that a check that asked would make a question of its own
// rather than join one the client still shares, ada's redial at once asks Dispatch nothing and is
// served the same way; a redial after the failure is forgotten asks again, meets a Dispatch that
// answers 503, and is served from the kept row too.
//
// The gate bounds each ask on the rig's ask clock (hold.Config.Clock), which stands a century on,
// and each check's deadline is a real context's, the callout's budget on from that clock's present:
// the wall clock never reaches it while the row runs, and the gate reads exactly the budget left. A
// fake's own deadline context would not serve, since it reports its parent's deadline, and the gate
// would read none. A hanging check is answered once its question has reached Dispatch and the ask
// clock has reached the moment its ask armed, the deadline less hold.ReadReserve; the redials are
// answered with the ask clock unmoved.
//
// Controls: the ask bounded by the caller's deadline alone, as it was; the ask then arms at the
// caller's deadline, and the test fails at its wait for the arm at the deadline less the reserve,
// naming the deadline the ask armed. The client not remembering the failure (failureTTL set to
// zero); ada's redial at once asks a question of its own, and the test fails naming it.
func TestAHangingDispatchIsAnsweredFromTheKeptRowWithinTheCalloutsBudget(t *testing.T) {
	databaseURL := storetest.URL(t)
	asOf := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	keep := func(person string, held bool) {
		t.Helper()
		body := fmt.Sprintf(`{"person":%q,"member_kind":"full","member_kind_as_of":%[3]q,"held":%[2]t,"as_of":%[3]q}`, person, held, asOf.Format(time.RFC3339Nano))
		_ = newRig(answering(t, http.StatusOK, body), projectaccesstest.StaticAccount("token"), openStore(t, databaseURL)).gate.Check(t.Context(), person)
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

// TestACallerWithNoTimeToAskIsServedFromTheCache: a check whose caller has no more than the gate's
// half-second reserve left asks Dispatch nothing, and is still answered from the answer the client
// cached young (thirty seconds), as Dispatch's answer: with Dispatch answering, ada's check fills
// the cache and the kept row, and a callout's check of her with 0.3 s left is served with no WARN
// line and no broker_hold_unchecked_total count, and asks no second question.
//
// Control: the gate answering every such caller from the kept row alone, as it did; ada is served
// with the WARN line and the count, as a person Dispatch could not be asked about, and the test
// fails naming both.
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

// TestHoldGateKeepsTheLatestAnswer: two broker processes write the answers Dispatch gave them out
// of order, the later answer first; the earlier answer, written second, changes nothing, so the
// row keeps the later answered_at. Each gate answers from the answer it was given.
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
	earlier.clock.Advance(time.Second)
	if err := earlier.gate.Check(ctx, ada); !isHeld(err) {
		t.Fatalf("Check(%s) given held as of t1, asked later = %v, want hold.ErrHeld: the gate answers from Dispatch's answer", ada, err)
	}
	if held, at, found := standing(t, openStore(t, databaseURL), ada); !found || held || !at.Equal(t2) {
		t.Fatalf("person_standing for %s = held %t as of %v (found %t), want not held as of t2 %v: an answer Dispatch gave earlier never replaces a later one", ada, held, at, found, t2)
	}
}

// TestTheHoldGatesAnswerLeavesItsKeptKindServed: on a broker whose Dispatch client keeps each
// answer it fetches (projectaccess.Client.Keep), as cmd/cipherd builds one, the gate's check keeps
// the hold and the member kind of the one answer it read, at the same as_of, and that kind stands:
// once Dispatch is down ada, answered full and not held, is served full by the client and not held
// by the gate.
//
// The fault: the hold written apart from the kind, as by a second writer; the two rows rest on
// different as_of times, and the test fails naming them.
func TestTheHoldGatesAnswerLeavesItsKeptKindServed(t *testing.T) {
	ctx := t.Context()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull})
	r := newRig(dispatch.URL, dispatch.Account, st)
	if err := r.gate.Check(ctx, ada); err != nil {
		t.Fatalf("Check(%s) answered full, not held = %v, want nil", ada, err)
	}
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

// TestHoldGateKeepsTheHeldAnswerAgainstAnOlderNotHeld: a held answer as of t2 is written; a
// not-held answer as of t1, earlier than t2 though asked later, is not; and with Dispatch then
// stopped, the person is held.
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

// TestHoldGateRefusesWhenAHeldAnswerCannotBeWritten: a held answer the broker cannot write to
// person_standing refuses the person as both hold.ErrUncheckable and hold.ErrHeld, since a later
// outage of Dispatch could otherwise serve them. With Dispatch then stopped and the write still
// failing, the person is held from the client's memory; once the store takes writes, the next ask
// writes the row. A not-held answer it cannot write is served, logged at WARN once, and the next
// answer from Dispatch is written as any answer is. The write runs apart from the caller's
// request, so a caller that hangs up does not stop it.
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

type heldSaveGate struct {
	*store.Store
	started, release, done chan struct{}
	once                   sync.Once
}

func (s *heldSaveGate) KeepPersonAnswer(ctx context.Context, person, kind string, kindAt time.Time, held *bool, at time.Time, until *time.Time) (bool, error) {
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
	return s.Store.KeepPersonAnswer(ctx, person, kind, kindAt, held, at, until)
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

type holdJoinClock struct {
	*clocktest.Fake
	joined chan time.Time
}

func (c holdJoinClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	ctx, cancel := c.Fake.WithDeadline(ctx, at)
	c.joined <- at
	return ctx, cancel
}

func TestADirectAdmissionWaitsForATimelyHeldAnswer(t *testing.T) {
	refresh := time.Now()
	clk := holdJoinClock{clocktest.New(refresh.Add(15*time.Second - time.Millisecond)), make(chan time.Time, 1)}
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
	clk.Set(refresh.Add(54 * time.Second))
	first, joined := make(chan hold.Verdict, 1), make(chan hold.Verdict, 1)
	go func() { first <- gate.Decide(t.Context(), ada) }()
	testwait.Receive(t, "the first ask at R+54s", (<-chan struct{})(started))
	clk.Set(refresh.Add(56*time.Second + 100*time.Millisecond))
	go func() { joined <- gate.Decide(t.Context(), ada) }()
	select {
	case v := <-joined:
		t.Fatalf("the direct check admitted on the saved answer before the timely held reply: verdict %v", v.Kind)
	case until := <-clk.joined:
		if want := refresh.Add(57 * time.Second); !until.Equal(want) {
			t.Fatalf("the joining check waits until R+%s, want R+%s", until.Sub(refresh), want.Sub(refresh))
		}
	case <-testwait.Context(t).Done():
		t.Fatal("the direct check neither joined the question nor returned a verdict")
	}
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

// TestHoldGateRemembersNoFailureOfACallerThatHungUp: an ask that ends because its own caller hung
// up is no failure of Dispatch's that the client remembers, so the next caller asks Dispatch rather
// than answer from the kept row.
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

// TestHoldGateChecksTheCanonicalLogin: the gate asks about and keeps a person as
// record.CanonicalLogin spells them, so " Ada@Example.com " is ada; an empty person is an error;
// and a nil gate, a broker with no Dispatch to ask, holds nobody.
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
