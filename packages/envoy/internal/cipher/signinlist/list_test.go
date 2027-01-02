package signinlist

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/signinends"
	"github.com/sjawhar/envoy/signinends/signinendstest"
)

func loginDatabase(t *testing.T) *logindb.Database {
	t.Helper()
	st := storetest.Open(t)
	var schema string
	if err := st.Pool.QueryRow(t.Context(), `select current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	return logindb.In(st, schema)
}

func TestTheListOpensFromItsSettingsAlone(t *testing.T) {
	t.Parallel()
	database, registry := loginDatabase(t), metrics.New()
	service := signinendstest.New("h1")
	list, err := Open(Settings{Client: service, Source: "example-signin", Database: database, Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	if list == nil {
		t.Fatal("no list is open, want the one of the source")
	}
	t.Cleanup(list.Close)
	database.PreparePools(t.Context())
	token := []Record{{Kind: "token", ID: "token-1"}}
	requireStanding := func(when string, holds func(Standing) bool) {
		t.Helper()
		testwait.Eventually(t, when, func() bool {
			standing, err := list.Standing(t.Context(), token)
			if err != nil {
				t.Fatal(err)
			}
			return holds(standing)
		})
	}
	requireStanding("the list to count as not read before it runs", func(s Standing) bool { return !s.Ended && s.Left <= 0 })

	ctx, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { list.Run(ctx, func(context.Context) error { return nil }) })
	t.Cleanup(func() {
		stop()
		running.Wait()
	})
	requireStanding("the list to count", func(s Standing) bool { return !s.Ended && s.Left > 0 })
	service.End("token", "token-1")
	requireStanding("the end to be applied", func(s Standing) bool { return s.Ended })
}

func TestNothingOfTheListRunsWithoutASource(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	list, err := Open(Settings{Registry: registry})
	if list != nil || err != nil {
		t.Errorf("the list is %v (%v), want none", list, err)
	}
	list.Close()
	if text := string(registry.Text("broker_nats_signin_list_breaks_total")); strings.Contains(text, "broker_nats_signin_list") {
		t.Errorf("a program without a list shows its series:\n%s", text)
	}
}

// unpackable is text that PostgreSQL does not shorten in an index.
func unpackable(seed byte, length int) string {
	text := make([]byte, length)
	_, _ = rand.NewChaCha8([32]byte{seed}).Read(text)
	return base64.RawURLEncoding.EncodeToString(text)[:length]
}

func TestASourceWhosePositionsNoIndexTakesIsRefused(t *testing.T) {
	t.Parallel()
	settings := Settings{Source: unpackable(1, maxSource+1), Database: loginDatabase(t), Registry: metrics.New()}
	if list, err := Open(settings); list != nil || err == nil {
		t.Errorf("the list is %v (%v), want a refusal", list, err)
	}
	settings.Source = settings.Source[1:]
	list, err := Open(settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(list.Close)
	start, _, err := list.store.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	longest := signinends.Position{History: unpackable(2, signinends.MaxPlaceID), Number: 1, EntryID: unpackable(3, signinends.MaxPlaceID)}
	if err := list.store.Apply(t.Context(), signinends.Reply{Step: signinends.Seen, Start: start, Position: longest}); err != nil {
		t.Errorf("the longest position of the longest source is not stored: %v", err)
	}
}

// openList is the list of a program whose cut begins at once.
func openList(t *testing.T, client signinends.Client) (*List, *metrics.Registry) {
	t.Helper()
	registry := metrics.New()
	list, err := Open(Settings{Client: client, Source: "example-signin", Database: loginDatabase(t), Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(list.Close)
	list.begun = func(context.Context) error { return nil }
	return list, registry
}

func requireSeries(t *testing.T, registry *metrics.Registry, when string, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	for line := range strings.Lines(string(registry.Text("broker_nats_signin_list_unknown_ends_total", "broker_nats_signin_list_breaks_total"))) {
		if series, value, sample := strings.Cut(strings.TrimSpace(line), " "); sample && !strings.HasPrefix(line, "#") {
			got[strings.TrimPrefix(series, "broker_nats_signin_list_")] = value
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s the counters are %v, want %v", when, got, want)
	}
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestTheListIsCountedAndLoggedOnceForEachChange(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	service := signinendstest.New("h1")
	list, registry := openList(t, service)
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
	lines(map[string]int{CountsMessage: 1, "level=ERROR": 0})
	if list.metrics.confirmed.Load() == 0 {
		t.Error("the time of the last confirmation is not shown")
	}
	requireSeries(t, registry, "while the list is read", map[string]string{"unknown_ends_total": "0", "breaks_total": "0"})

	service.End(signinendstest.UnknownKind, "room-1")
	rounds(3)
	service.End(signinendstest.UnknownKind, "room-2")
	rounds(3)
	requireSeries(t, registry, "after two ends of an unknown kind", map[string]string{"unknown_ends_total": "2", "breaks_total": "0"})
	lines(map[string]int{unknownKindMessage: 2, "does not know: room": 2, "level=ERROR": 2})

	service.Learn("person")
	service.Fail(errors.New("the service is away"))
	rounds(3)
	service.Fail(nil)
	rounds(2)
	lines(map[string]int{"cannot be read or applied": 1, "is read again": 1})

	lines(map[string]int{CountsMessage: 2})

	service.Rewind(1)
	rounds(3)
	lines(map[string]int{doubtedMessage: 1, "has gone back from entry 2 to entry 1": 1})
	list.broken = ""
	rounds(3)
	lines(map[string]int{doubtedMessage: 2})
	service.Restore("h2")
	rounds(1)
	if _, err := list.store.ClearDoubt(t.Context()); err != nil {
		t.Fatal(err)
	}
	rounds(2)
	lines(map[string]int{"is read again": 1, CountsMessage: 3, brokenMessage: 0, "level=ERROR": 5})
	requireSeries(t, registry, "after a restore", map[string]string{"unknown_ends_total": "2", "breaks_total": "2"})

	service.End("token", "token-4")
	service.Forget(service.Position().Number)
	rounds(2)
	lines(map[string]int{brokenMessage: 1, CountsMessage: 4})
	requireSeries(t, registry, "after a gap", map[string]string{"unknown_ends_total": "2", "breaks_total": "3"})
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestADoubtAndAnUnknownKindAreToldAlsoWhereNoCutCanBegin(t *testing.T) {
	long, noServer := strings.Repeat("e", signinends.MaxPlaceID+1), errors.New("no server of the hub can be reached")
	for name, row := range map[string]struct {
		ends  func(*signinendstest.Service)
		tells map[string]int
		want  error
	}{
		"a-doubt-beside-good-ends": {func(s *signinendstest.Service) {
			s.End("token", "token-1")
			s.End("token", "token-2")
			s.Rename(2, long)
		}, map[string]int{doubtedMessage: 1, unknownKindMessage: 0}, signinends.ErrBroken},
		"a-doubt-beside-an-unknown-kind": {func(s *signinendstest.Service) {
			s.End("token", "token-1")
			s.Rename(1, long)
			s.End(signinendstest.UnknownKind, "room-2")
			s.End("token", "token-3")
		}, map[string]int{doubtedMessage: 1, unknownKindMessage: 1}, signinends.ErrBroken},
		"an-unknown-kind-beside-good-ends": {func(s *signinendstest.Service) {
			s.End("token", "token-1")
			s.End(signinendstest.UnknownKind, "room-2")
		}, map[string]int{doubtedMessage: 0, unknownKindMessage: 1}, noServer},
	} {
		t.Run(name, func(t *testing.T) {
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			service := signinendstest.New("h1")
			list, _ := openList(t, service)
			for range 2 {
				if _, err := list.read(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			row.ends(service)
			list.begun = func(context.Context) error { return noServer }
			_, err := list.read(t.Context())
			list.log(err)
			if !errors.Is(err, row.want) {
				t.Errorf("the read ended with %v, want %v", err, row.want)
			}
			for message, times := range row.tells {
				if got := strings.Count(logged.String(), message); got != times {
					t.Errorf("the log has %d lines with %q, want %d:\n%s", got, message, times, logged.String())
				}
			}
		})
	}
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAnEndThatWaitsForItsCutIsToldOnceAndGoesOn(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	service := signinendstest.New("h1")
	list, _ := openList(t, service)
	began := time.Now()
	fake := clocktest.New(began)
	list.clock = fake
	for range 2 {
		if _, err := list.read(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	begins := make(chan struct{})
	list.begun = func(ctx context.Context) error {
		select {
		case <-begins:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	service.End("token", "token-1")
	ended := make(chan error, 1)
	go func() {
		_, err := list.read(t.Context())
		ended <- err
	}()
	fake.AwaitArmedAt(t, "the alert of a cut that does not begin", began.Add(tellAfter))
	if text := logged.String(); strings.Contains(text, "level=ERROR") {
		t.Errorf("the log tells of the wait at once:\n%s", text)
	}
	fake.Advance(tellAfter)
	testwait.Eventually(t, "the log to tell of the wait", func() bool { return strings.Contains(logged.String(), WaitsMessage) })
	close(begins)
	if err := testwait.Receive(t, "the read to go on", ended); err != nil {
		t.Error(err)
	}
	for _, message := range []string{WaitsMessage, GoesOnMessage} {
		if got := strings.Count(logged.String(), message); got != 1 {
			t.Errorf("the log has %d lines with %q, want one:\n%s", got, message, logged.String())
		}
	}
}

// skipping is a clock on which nobody sleeps: its time goes on at once.
type skipping struct{ *clocktest.Fake }

func (c skipping) Sleep(ctx context.Context, d time.Duration) error {
	c.Advance(max(d, 0))
	return ctx.Err()
}

// paced is the service of a list that runs on a clock of its own. It asks for longestWait after each reply, and ends a
// token just after it has made one, the worst moment. late is the longest time until such an end was stored.
type paced struct {
	*signinendstest.Service
	list    *List
	clock   skipping
	until   time.Time
	stop    context.CancelFunc
	waiting map[int64]time.Time
	stored  int
	late    time.Duration
}

func (p *paced) Changes(ctx context.Context, after, highest signinends.Position) (signinends.Changes, error) {
	if !p.clock.Now().Before(p.until) {
		p.stop()
		return signinends.Changes{}, ctx.Err()
	}
	changes, err := p.Service.Changes(ctx, after, highest)
	p.waiting[p.End("token", "token-"+strconv.FormatInt(p.Position().Number+1, 10)).Number] = p.clock.Now()
	var unknown *signinends.UnsupportedKindError
	if errors.As(err, &unknown) {
		unknown.Wait = longestWait
	}
	changes.Wait = longestWait
	return changes, err
}

func (p *paced) begun(ctx context.Context) error {
	rows, err := p.list.store.Pool.Query(ctx, `select number from `+p.list.store.table("signin_list_ends")+` where number = any($1)`, slices.Collect(maps.Keys(p.waiting)))
	if err != nil {
		return err
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	for _, number := range stored {
		p.late = max(p.late, p.clock.Now().Sub(p.waiting[number]))
		p.stored++
		delete(p.waiting, number)
	}
	return err
}

func TestAnUnknownKindInEachReplyDelaysNoKnownEndAndConfirmsNothing(t *testing.T) {
	t.Parallel()
	const fromCommitToCut, untilALookBegins = 10 * time.Second, 2 * time.Second
	service := signinendstest.New("h1")
	list, _ := openList(t, service)
	p := &paced{Service: service, list: list, clock: skipping{clocktest.New(time.Now())}, waiting: map[int64]time.Time{}}
	list.clock = p.clock
	for range 2 {
		if _, err := list.read(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	position := func() (held string) {
		t.Helper()
		if err := list.store.Pool.QueryRow(t.Context(), `select to_jsonb(held)::text from `+list.store.positions()+` held`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	before := position()
	service.End(signinendstest.UnknownKind, "room-1")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	list.reader.Client, p.stop, p.until = p, stop, p.clock.Now().Add(5*time.Minute)
	list.Run(ctx, p.begun)
	if p.stored < 50 || p.late != longestWait || p.late+untilALookBegins >= fromCommitToCut {
		t.Errorf("%d ends were stored, the slowest after %s, want %s, and a look less than %s after the end", p.stored, p.late, longestWait, fromCommitToCut)
	}
	if after := position(); after != before {
		t.Errorf("the ends moved the position or its confirmation from %s to %s", before, after)
	}
}

func TestTheServiceCannotHaveTheListWaitLongerThanTheCutAllows(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ wait, took, want time.Duration }{
		"an answer at once":       {0, 0, time.Second},
		"an answer that waited":   {0, 3 * time.Second, 0},
		"a wait of the service":   {3 * time.Second, 0, 3 * time.Second},
		"a wait that is too long": {time.Hour, 0, 5 * time.Second},
	} {
		if got := max(pause(row.wait, row.took), 0); got != row.want {
			t.Errorf("after %s the next request waits %s, want %s", name, got, row.want)
		}
	}
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestADoubtThatTheStoreFindsIsToldAgainAfterTheCommand(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	service := signinendstest.New("h1")
	list, registry := openList(t, service)
	away := errors.New("the service is away")
	service.Fail(away)
	round := func(want error) {
		t.Helper()
		_, err := list.read(t.Context())
		list.log(err)
		if !errors.Is(err, want) {
			t.Fatalf("the read ended with %v, want %v", err, want)
		}
	}
	for times := 1; times <= 2; times++ {
		start, _, err := list.store.Start(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range []string{"A", "B"} {
			at := signinends.Position{History: "h1", Number: 2, EntryID: entry}
			if err := list.store.Apply(t.Context(), signinends.Reply{Step: signinends.Seen, Start: start, Position: at}); err != nil {
				t.Fatal(err)
			}
		}
		service.Fail(nil)
		round(signinends.ErrBroken)
		round(signinends.ErrBroken)
		if got := strings.Count(logged.String(), doubtedMessage); got != times {
			t.Errorf("after doubt %d the log tells of one %d times:\n%s", times, got, logged.String())
		}
		requireSeries(t, registry, "after the doubt", map[string]string{"unknown_ends_total": "0", "breaks_total": strconv.Itoa(times)})
		service.Fail(away)
		if _, err := list.store.ClearDoubt(t.Context()); err != nil {
			t.Fatal(err)
		}
		round(away)
	}
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestARecoveryThatIsVoidAgainAndAgainIsToldOnce(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	list, _ := openList(t, signinendstest.New("h1"))
	void := func(times, want int) {
		t.Helper()
		for range times {
			list.log(ErrSuperseded)
		}
		if got := strings.Count(logged.String(), voidedMessage); got != want {
			t.Errorf("the log tells %d times of void recoveries, want %d:\n%s", got, want, logged.String())
		}
	}
	void(5, 0)
	list.recovering = true
	void(2, 0)
	void(5, 1)
	list.log(nil)
	void(2, 1)
	void(1, 2)
}

func TestAPositionThatAnotherCopyStoresDuringARecoveryDoesNotVoidIt(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		entry string
		want  error
	}{"an entry that the read finds": {"h1-6", nil}, "an entry that it does not find": {"other", ErrSuperseded}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service := signinendstest.New("h1")
			list, _ := openList(t, service)
			other, _, err := list.store.Start(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := list.store.Apply(t.Context(), signinends.Reply{Step: signinends.Seen, Start: other, Position: service.Position()}); err != nil {
				t.Fatal(err)
			}
			for number := range 5 {
				service.End("token", "token-"+strconv.Itoa(number+1))
			}
			list.reader.Client = overtaken{service, func() {
				service.End("token", "token-6")
				if err := list.store.Apply(t.Context(), signinends.Reply{
					Step: signinends.Seen, Start: other, Position: signinends.Position{History: "h1", Number: 6, EntryID: row.entry},
				}); err != nil {
					t.Error(err)
				}
			}}
			if _, err := list.read(t.Context()); !errors.Is(err, row.want) {
				t.Errorf("the read ended with %v, want %v", err, row.want)
			}
			got, _, err := list.store.Start(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if applied := got.Position == service.Position() && len(got.Seen) == 0; applied != (row.want == nil) {
				t.Errorf("the list is applied up to %v, with %v signed beyond", got.Position, got.Seen)
			}
		})
	}
}

// overtaken is a service whose list another copy applies just before each of its answers.
type overtaken struct {
	signinends.Client
	before func()
}

func (o overtaken) Changes(ctx context.Context, after, highest signinends.Position) (signinends.Changes, error) {
	o.before()
	return o.Client.Changes(ctx, after, highest)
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
			list, registry := openList(t, service)
			store := list.store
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
			if !errors.Is(err, ErrSuperseded) {
				t.Errorf("the read ended with %v, want %v", err, ErrSuperseded)
			}
			list.log(err)
			if strings.Contains(logged.String(), "level=ERROR") {
				t.Errorf("the copy raised an alarm:\n%s", logged.String())
			}
			requireSeries(t, registry, "after the fault", map[string]string{"unknown_ends_total": "0", "breaks_total": "0"})
			if got, _, err := store.Start(t.Context()); err != nil || got.Broken {
				t.Errorf("the list is stopped: %v (%v)", got.Broken, err)
			}
		})
	}
}
