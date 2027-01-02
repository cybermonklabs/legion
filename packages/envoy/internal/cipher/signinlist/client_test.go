package signinlist

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/signinclient"
	"github.com/sjawhar/envoy/signinends"
	"github.com/sjawhar/envoy/signinends/signinendstest"
)

// signedList is a program that reads the list over HTTP, with the client that checks each signature. Its steps run
// one by one. refused are the reasons of the client's RestartErrors, answered is called with the answer to each request
// for changes before the program has it, and endsAfter has the program end after that many pages.
type signedList struct {
	*List
	service   *signinendstest.Service
	client    signinends.Client
	database  *logindb.Database
	registry  *metrics.Registry
	logged    *logtest.Buffer
	refused   []signinclient.Reason
	answered  func()
	endsAfter int
}

var errProgramEnds = errors.New("the program ends")

func (l *signedList) noted(err error) error {
	var restart *signinends.RestartError
	if errors.As(err, &restart) {
		l.refused = append(l.refused, restart.Reason)
	}
	return err
}

func (l *signedList) Changes(ctx context.Context, after, highest signinends.Position) (signinends.Changes, error) {
	changes, err := l.client.Changes(ctx, after, highest)
	if l.answered != nil {
		l.answered()
	}
	return changes, l.noted(err)
}

func (l *signedList) Snapshot(ctx context.Context, from signinends.Cursor, highest signinends.Position) (signinends.Page, error) {
	if l.endsAfter == 0 {
		return signinends.Page{}, errProgramEnds
	}
	l.endsAfter--
	page, err := l.client.Snapshot(ctx, from, highest)
	return page, l.noted(err)
}

func (l *signedList) restart(t *testing.T) {
	t.Helper()
	l.Close()
	l.logged, l.registry, l.refused, l.endsAfter = &logtest.Buffer{}, metrics.New(), nil, -1
	list, err := Open(Settings{Client: l, Source: signinendstest.Source, Database: l.database, Registry: l.registry})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(list.Close)
	list.begun, list.logger = func(context.Context) error { return nil }, slog.New(slog.NewTextHandler(l.logged, nil))
	l.List = list
}

// unread is a program that has read nothing of a list with ends tokens, token-1 and so on.
func unread(t *testing.T, ends int) *signedList {
	t.Helper()
	l := &signedList{service: signinendstest.New("h1"), database: loginDatabase(t)}
	address, keys := l.service.Start(t)
	client, err := signinclient.New(signinclient.Config{URL: address, Source: signinendstest.Source, Keys: keys, Kinds: Kinds()})
	if err != nil {
		t.Fatal(err)
	}
	l.client = client
	l.grow(ends)
	l.restart(t)
	return l
}

// signed is a program that lets sessions in by such a list.
func signed(t *testing.T, ends int) *signedList {
	t.Helper()
	l := unread(t, ends)
	for range 2 {
		l.requireRound(t, nil)
	}
	l.requireOpen(t, true)
	return l
}

// cleared is a program that has run the command after a doubt in such a list, and has read nothing since.
func cleared(t *testing.T, ends int) *signedList {
	t.Helper()
	l := signed(t, ends)
	taken := l.service.Rewind(ends - 1)
	l.requireRound(t, signinends.ErrBroken)
	l.service.Return(taken)
	if _, err := l.store.ClearDoubt(t.Context()); err != nil {
		t.Fatal(err)
	}
	l.restart(t)
	return l
}

func (l *signedList) grow(to int) {
	for number := l.service.Position().Number + 1; number <= int64(to); number++ {
		l.service.End("token", fmt.Sprintf("token-%d", number))
	}
}

// signsBeyond has the list grow to each number, and the program end after page one of each, so that the service has signed
// those positions and none is applied.
func (l *signedList) signsBeyond(t *testing.T, numbers ...int) (saved []signinends.Position) {
	t.Helper()
	for _, to := range numbers {
		l.grow(to)
		saved = append(saved, l.service.Position())
		l.service.Forget(int64(to))
		l.endsAfter = 1
		l.requireRound(t, errProgramEnds)
		l.restart(t)
	}
	if got := l.start(t); !slices.Equal(got.Seen, saved) || got.Doubted {
		t.Fatalf("after the restart %v are signed, in doubt: %v, want %v", got.Seen, got.Doubted, saved)
	}
	l.service.Forget(0)
	return saved
}

// replace puts an end of record in the place of entry number and leaves the later ones.
func (l *signedList) replace(number int, kind signinends.Kind, record string) {
	taken := l.service.Rewind(number - 1)
	l.service.End(kind, record)
	l.service.Return(taken[1:])
}

func (l *signedList) requireRound(t *testing.T, want error) {
	t.Helper()
	_, err := l.read(t.Context())
	l.log(err)
	if !errors.Is(err, want) {
		t.Fatalf("the read of the list ended with %v, want %v\n%s", err, want, l.logged)
	}
}

func (l *signedList) standing(t *testing.T, number int) Standing {
	t.Helper()
	standing, err := l.Standing(t.Context(), []Record{{Kind: "token", ID: fmt.Sprintf("token-%d", number)}})
	if err != nil {
		t.Fatal(err)
	}
	return standing
}

func (l *signedList) requireOpen(t *testing.T, open bool) {
	t.Helper()
	if left := l.standing(t, 0).Left; left > 0 != open {
		t.Errorf("the list counts for %v more, want that sessions get in: %v\n%s", left, open, l.logged)
	}
}

func (l *signedList) requireEnded(t *testing.T, want map[int]bool) {
	t.Helper()
	for number, ended := range want {
		if got := l.standing(t, number).Ended; got != ended {
			t.Errorf("token-%d has ended: %v, want %v", number, got, ended)
		}
	}
}

// requireCut says whether the end of a token is stored and its connections are to be cut.
func (l *signedList) requireCut(t *testing.T, number int, want bool) {
	t.Helper()
	l.requireEnded(t, map[int]bool{number: want})
	var cut bool
	if err := l.store.Pool.QueryRow(t.Context(), `select exists (select from `+l.store.table("nats_cuts")+` where kind = 'token' and record = $1)`, fmt.Sprintf("token-%d", number)).
		Scan(&cut); err != nil {
		t.Fatal(err)
	}
	if cut != want {
		t.Errorf("the connections of token-%d are to be cut: %v, want %v", number, cut, want)
	}
}

func (l *signedList) start(t *testing.T) signinends.Start {
	t.Helper()
	start, _, err := l.store.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return start
}

// applied is the stored position with the time of the request that confirmed it.
func (l *signedList) applied(t *testing.T) string {
	t.Helper()
	var applied string
	if err := l.store.Pool.QueryRow(t.Context(), `select concat_ws(' ', history, number, entry, sent_at) from `+l.store.positions()+` where source = $1`, l.store.Source).
		Scan(&applied); err != nil {
		t.Fatal(err)
	}
	return applied
}

// requireAlert is for a doubt that stopped the list: the operator is told once, and no session gets in.
func (l *signedList) requireAlert(t *testing.T, why string) {
	t.Helper()
	text := l.logged.String()
	if strings.Count(text, doubtedMessage) != 1 || !strings.Contains(text, why) || !strings.Contains(text, "level=ERROR") {
		t.Errorf("the log has no single alert that says %q:\n%s", why, text)
	}
	requireSeries(t, l.registry, "after the doubt", map[string]string{"unknown_ends_total": "0", "breaks_total": "1"})
	l.requireOpen(t, false)
}

// requireStopLasts is for a list in doubt, which only the operator's command opens again.
func (l *signedList) requireStopLasts(t *testing.T) {
	t.Helper()
	applied := l.start(t).Position
	l.restart(t)
	l.requireRound(t, signinends.ErrBroken)
	l.grow(20)
	l.requireRound(t, signinends.ErrBroken)
	l.service.Restore("h2")
	l.requireRound(t, signinends.ErrBroken)
	if got := l.start(t); got.Position != applied || !got.Doubted {
		t.Errorf("good replies moved the list in doubt from %v to %v", applied, got)
	}
	l.requireOpen(t, false)
	l.requireCommandOpens(t)
}

func (l *signedList) requireCommandOpens(t *testing.T) {
	t.Helper()
	if _, err := l.store.ClearDoubt(t.Context()); err != nil {
		t.Fatal(err)
	}
	l.requireOpen(t, false)
	l.requireRound(t, nil)
	l.requireOpen(t, false)
	l.requireRound(t, nil)
	l.requireOpen(t, true)
	if start := l.start(t); start.Position != l.service.Position() || len(start.Seen) != 0 {
		t.Errorf("the list is applied up to %v, and %v is signed beyond, want %v", start.Position, start.Seen, l.service.Position())
	}
}

func TestTheListIsReadWithTheServicesOwnClient(t *testing.T) {
	t.Parallel()
	t.Run("a-new-end-is-applied", func(t *testing.T) {
		t.Parallel()
		l := signed(t, 1)
		l.requireEnded(t, map[int]bool{1: true, 2: false})
		l.grow(2)
		l.requireRound(t, nil)
		l.requireEnded(t, map[int]bool{1: true, 2: true})
		l.requireOpen(t, true)
		if got := l.start(t).Position; got != l.service.Position() {
			t.Errorf("the list is applied up to %v, want %v", got, l.service.Position())
		}
	})
	for name, does := range map[string]func(*signinendstest.Service, bool){
		"a-reply-to-the-challenge-of-another-request-is-refused": (*signinendstest.Service).Repeat,
		"a-signature-of-a-key-that-is-not-trusted-is-refused":    (*signinendstest.Service).Forge,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := signed(t, 1)
			before, confirmed, err := l.store.Start(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			l.grow(2)
			does(l.service, true)
			l.requireRound(t, signinclient.ErrUnverified)
			l.requireEnded(t, map[int]bool{2: false})
			after, still, err := l.store.Start(t.Context())
			if err != nil || after.Position != before.Position || after.Broken || !still.Equal(confirmed) {
				t.Errorf("the reply moved the list from %v, confirmed at %v, to %v, confirmed at %v (%v)", before, confirmed, after, still, err)
			}
			if !strings.Contains(l.logged.String(), "cannot be read or applied") {
				t.Errorf("the log does not name the fault:\n%s", l.logged)
			}
			does(l.service, false)
			l.requireRound(t, nil)
			l.requireEnded(t, map[int]bool{2: true})
		})
	}
	t.Run("a-reply-that-lacks-an-entry-is-refused", func(t *testing.T) {
		t.Parallel()
		l := signed(t, 1)
		l.grow(3)
		l.service.Skip(true)
		l.requireRound(t, signinends.ErrBroken)
		l.requireAlert(t, "not consecutive")
		if got := l.start(t).Position.Number; got != 1 {
			t.Errorf("the list is applied up to entry %d, want 1", got)
		}
		l.service.Skip(false)
		l.requireStopLasts(t)
	})
	t.Run("after-a-gap-the-whole-list-is-read", func(t *testing.T) {
		t.Parallel()
		l := signed(t, 1)
		l.grow(5)
		l.service.Forget(5)
		before := len(l.service.Requests())
		l.requireRound(t, nil)
		if got, want := l.service.Requests()[before:], []string{"changes h1 1", "page 0", "page 2", "page 4", "changes h1 5"}; !slices.Equal(got, want) {
			t.Errorf("the program asked %q, want %q", got, want)
		}
		l.requireEnded(t, map[int]bool{2: true, 3: true, 4: true, 5: true})
		l.requireOpen(t, false)
		l.requireRound(t, nil)
		l.requireOpen(t, true)
		if text := l.logged.String(); strings.Count(text, brokenMessage) != 1 {
			t.Errorf("the log does not tell of the gap once:\n%s", text)
		}
	})
	for name, row := range map[string]struct {
		restored func(*signedList)
		why      string
	}{
		"fewer-entries":                {func(l *signedList) { l.service.Rewind(5) }, "has gone back from entry 9 to entry 5"},
		"another-entry-at-that-number": {func(l *signedList) { l.service.Rewind(8); l.grow(9) }, "entry 9 has another ID than before"},
	} {
		t.Run("a-database-restored-behind-a-signed-position-stops-the-list/"+name, func(t *testing.T) {
			t.Parallel()
			l := signed(t, 2)
			l.grow(9)
			nine := l.service.Position()
			l.service.Forget(9)
			l.endsAfter = 0
			l.requireRound(t, errProgramEnds)
			if got := l.start(t); got.Position.Number != 2 || !slices.Equal(got.Seen, []signinends.Position{nine}) {
				t.Fatalf("after the gap the list is at %v, want entry 2, and %v signed", got, nine)
			}
			l.restart(t)
			l.service.Forget(0)
			row.restored(l)
			l.requireRound(t, signinends.ErrBroken)
			if want := []signinclient.Reason{signinclient.ReasonConflict}; !slices.Equal(l.refused, want) {
				t.Errorf("the client refused the replies with %q, want %q", l.refused, want)
			}
			l.requireAlert(t, row.why)
			l.requireStopLasts(t)
		})
	}
	for name, replaced := range map[string]bool{"another-entry-stops-the-list": true, "the-same-entry-is-applied": false} {
		t.Run("a-signed-position-is-looked-for-after-a-restart-between-the-pages/"+name, func(t *testing.T) {
			t.Parallel()
			l := signed(t, 2)
			l.grow(9)
			nine := l.service.Position()
			l.service.Forget(9)
			l.endsAfter = 0
			l.requireRound(t, errProgramEnds)
			taken := l.service.Rewind(5)
			if !replaced {
				l.service.Return(taken)
			}
			l.grow(12)
			l.service.Forget(12)
			l.restart(t)
			l.endsAfter = 1
			l.requireRound(t, errProgramEnds)
			if got, want := l.start(t).Seen, []signinends.Position{nine, l.service.Position()}; !slices.Equal(got, want) {
				t.Fatalf("after page one %v are signed, want %v", got, want)
			}
			l.restart(t)
			if !replaced {
				l.requireRound(t, nil)
				l.requireRound(t, nil)
				l.requireOpen(t, true)
				if got := l.start(t); got.Position != l.service.Position() || len(got.Seen) != 0 {
					t.Errorf("the list is at %v, want %v and nothing signed beyond", got, l.service.Position())
				}
				return
			}
			l.requireRound(t, signinends.ErrBroken)
			l.requireAlert(t, "entry 9 has another ID than before")
			l.requireStopLasts(t)
		})
	}
	for name, row := range map[string]struct {
		replaced int
		why      string
	}{"the-lower-one": {9, "entry 9 has another ID than before"}, "the-higher-one": {12, "cannot go on from this position (conflict)"}} {
		t.Run("another-entry-at-one-of-two-signed-positions-stops-the-list/"+name, func(t *testing.T) {
			t.Parallel()
			l := signed(t, 2)
			before := l.applied(t)
			saved := l.signsBeyond(t, 9, 12)
			l.replace(row.replaced, "token", fmt.Sprintf("token-%d", row.replaced))
			l.grow(13)
			l.requireRound(t, signinends.ErrBroken)
			l.requireAlert(t, row.why)
			if got := l.applied(t); got != before {
				t.Errorf("the list is applied up to %q, want %q", got, before)
			}
			for _, at := range saved {
				if !slices.Contains(l.start(t).Seen, at) {
					t.Errorf("%v is not stored any more", at)
				}
			}
			if slices.Contains(l.start(t).Seen, l.service.Position()) {
				t.Error("the position of the reply that contradicts them is stored too")
			}
			for range 2 {
				l.requireCut(t, 3, false)
				l.requireCut(t, 13, false)
				l.restart(t)
				l.requireRound(t, signinends.ErrBroken)
			}
			l.requireStopLasts(t)
			l.requireCut(t, 3, true)
			l.requireCut(t, 13, true)
		})
	}
	for name, row := range map[string]struct{ unknown, replaced, told int }{"that-the-client-finds": {4, 12, 0}, "that-the-reply-names": {4, 9, 1}} {
		t.Run("an-unknown-kind-before-another-entry-at-a-signed-position-leaves-no-end/"+name, func(t *testing.T) {
			t.Parallel()
			l := signed(t, 2)
			before := l.applied(t)
			saved := l.signsBeyond(t, 9, 12)
			l.replace(row.unknown, signinendstest.UnknownKind, fmt.Sprintf("token-%d", row.unknown))
			l.replace(row.replaced, "token", fmt.Sprintf("token-%d", row.replaced))
			l.grow(13)
			for _, told := range []int{row.told, 0} {
				l.requireRound(t, signinends.ErrBroken)
				for message, want := range map[string]int{doubtedMessage: 1, unknownKindMessage: told} {
					if got := strings.Count(l.logged.String(), message); got != want {
						t.Errorf("the log has %d lines with %q, want %d:\n%s", got, message, want, l.logged)
					}
				}
				requireSeries(t, l.registry, "after the doubt", map[string]string{"unknown_ends_total": strconv.Itoa(told), "breaks_total": "1"})
				l.requireOpen(t, false)
				l.requireCut(t, 3, false)
				l.requireCut(t, 13, false)
				got := l.start(t)
				if !got.Doubted || l.applied(t) != before {
					t.Errorf("the list is at %q, in doubt: %v, want %q in doubt", l.applied(t), got.Doubted, before)
				}
				for _, at := range append(slices.Clone(saved), l.service.Position()) {
					if kept := slices.Contains(saved, at); slices.Contains(got.Seen, at) != kept {
						t.Errorf("%v is stored: %v, want %v", at, !kept, kept)
					}
				}
				l.restart(t)
			}
			l.service.Learn("person")
			l.requireStopLasts(t)
			l.requireCut(t, 3, true)
			l.requireCut(t, 13, true)
		})
	}
	const anotherID, conflict = "entry 9 has another ID than before", "cannot go on from this position (conflict)"
	for name, row := range map[string]struct {
		applied        int
		signed         []int
		hides          func(*signedList)
		stored, beyond int
		why            string
	}{
		"signed-and-of-that-kind-in-one-reply": {2, []int{9, 12}, func(l *signedList) {
			l.replace(9, signinendstest.UnknownKind, "room-9")
			l.grow(13)
		}, 13, 14, anotherID},
		"signed-and-of-that-kind-after-a-restore": {4, []int{9, 12}, func(l *signedList) {
			l.service.Rewind(8)
			l.service.End(signinendstest.UnknownKind, "room-9")
			l.grow(13)
			l.service.Forget(13)
		}, 10, 11, anotherID},
		"signed-and-behind-that-kind-after-a-restore": {4, []int{9, 12}, func(l *signedList) {
			l.service.Rewind(4)
			l.service.End(signinendstest.UnknownKind, "room-5")
			l.grow(13)
			l.service.Forget(13)
		}, 6, 7, anotherID},
		"applied-and-of-that-kind-after-a-restore-behind-the-gap": {9, nil, func(l *signedList) {
			l.grow(13)
			l.service.Forget(13)
			l.answered = func() {
				l.answered = nil
				l.service.Rewind(8)
				l.service.End(signinendstest.UnknownKind, "room-9")
				l.grow(14)
			}
		}, 10, 11, conflict},
		"applied-and-behind-that-kind-after-a-restore-behind-the-gap": {9, nil, func(l *signedList) {
			l.grow(13)
			l.service.Forget(13)
			l.answered = func() {
				l.answered = nil
				l.service.Rewind(4)
				l.service.End(signinendstest.UnknownKind, "room-5")
				l.service.End("token", "token-30")
				l.grow(14)
			}
		}, 30, 10, conflict},
	} {
		t.Run("a-saved-position-that-an-unknown-kind-hides-is-compared-once-it-can-be/"+name, func(t *testing.T) {
			t.Parallel()
			l := signed(t, row.applied)
			before := l.applied(t)
			saved := l.signsBeyond(t, row.signed...)
			row.hides(l)
			saved = append(saved, l.service.Position())
			if _, err := l.read(t.Context()); !errors.As(err, new(*signinends.UnsupportedKindError)) || errors.Is(err, signinends.ErrBroken) {
				t.Fatalf("the read of the list ended with %v, want an unknown kind and no doubt", err)
			}
			saved = slices.Compact(append(saved, l.service.Position()))
			if text := l.logged.String(); strings.Count(text, unknownKindMessage) != 1 || strings.Contains(text, doubtedMessage) {
				t.Errorf("the log does not tell of the unknown kind once, and of no doubt:\n%s", text)
			}
			if got := l.start(t); got.Doubted || !got.Broken || !slices.Equal(got.Seen, saved) || l.applied(t) != before {
				t.Errorf("the list is at %v, confirmed for %q, want the stop after the gap, %v signed and %q", got, l.applied(t), saved, before)
			}
			l.requireOpen(t, false)
			l.requireCut(t, row.stored, true)
			l.requireCut(t, row.beyond, false)

			l.restart(t)
			l.service.Learn("person")
			l.grow(15)
			l.requireRound(t, signinends.ErrBroken)
			l.requireAlert(t, row.why)
			if got := l.start(t); !got.Doubted || l.applied(t) != before {
				t.Errorf("the list is at %v, confirmed for %q, want it in doubt at %q", got, l.applied(t), before)
			}
			l.requireCut(t, row.stored, true)
			l.requireCut(t, row.beyond, false)
			l.requireCut(t, 15, false)
			l.requireStopLasts(t)
			l.requireCut(t, 15, true)
		})
	}
	t.Run("a-good-reply-during-the-operators-stop-brings-no-end-and-renews-nothing", func(t *testing.T) {
		t.Parallel()
		l := signed(t, 9)
		before := l.applied(t)
		taken := l.service.Rewind(5)
		l.requireRound(t, signinends.ErrBroken)
		l.service.Return(taken)
		for number := 10; number <= 11; number++ {
			l.restart(t)
			l.grow(number)
			l.requireRound(t, signinends.ErrBroken)
			l.requireCut(t, number, false)
			if got := l.start(t); !got.Doubted || l.applied(t) != before {
				t.Errorf("the list is at %v, confirmed for %q, want it in doubt at %q", got, l.applied(t), before)
			}
			if left := l.standing(t, 0).Left; left != 0 {
				t.Errorf("a login during the stop lets a session in for %v, want none", left)
			}
		}
		l.requireCommandOpens(t)
	})
	t.Run("another-entry-at-the-applied-number-stops-the-list", func(t *testing.T) {
		t.Parallel()
		l := signed(t, 1)
		l.service.Rewind(0)
		l.grow(1)
		l.requireRound(t, signinends.ErrBroken)
		l.requireAlert(t, "entry 1 has another ID than before")
		l.requireStopLasts(t)
	})
	t.Run("a-signed-position-whose-entry-only-has-an-unknown-kind-is-no-doubt", func(t *testing.T) {
		t.Parallel()
		l := signed(t, 5)
		before := l.applied(t)
		l.service.End(signinendstest.UnknownKind, "room-6")
		want := []signinends.Position{l.service.Position()}
		for range 2 {
			if _, err := l.read(t.Context()); !errors.As(err, new(*signinends.UnsupportedKindError)) {
				t.Fatalf("the read of the list ended with %v, want an unknown kind", err)
			}
			l.restart(t)
			if got := l.start(t); got.Doubted || !slices.Equal(got.Seen, want) || l.applied(t) != before {
				t.Errorf("the list is at %v, confirmed for %q, want %v signed and %q", got, l.applied(t), want, before)
			}
			l.requireOpen(t, true)
			if len(want) == 1 {
				l.grow(8)
				want = append(want, l.service.Position())
			}
		}
		l.requireEnded(t, map[int]bool{7: true, 8: true})
		l.service.Learn("person")
		l.requireRound(t, nil)
		l.requireOpen(t, true)
		if got := l.start(t); got.Position != l.service.Position() || len(got.Seen) != 0 {
			t.Errorf("the list is at %v, want %v and nothing signed beyond", got, l.service.Position())
		}
	})
	t.Run("a-stored-doubt-is-told-once-after-a-restart", func(t *testing.T) {
		t.Parallel()
		l := signed(t, 9)
		taken := l.service.Rewind(5)
		l.requireRound(t, signinends.ErrBroken)
		l.service.Return(taken)
		l.service.End(signinendstest.UnknownKind, "room-10")
		l.restart(t)
		for range 2 {
			l.requireRound(t, signinends.ErrBroken)
		}
		l.requireAlert(t, "it is in doubt until somebody has looked at the service")
		l.service.Learn("person")
		l.requireStopLasts(t)
	})
	t.Run("the-position-of-an-unknown-kind-finds-a-database-restored-behind-it", func(t *testing.T) {
		t.Parallel()
		l := signed(t, 5)
		l.service.End(signinendstest.UnknownKind, "room-6")
		l.grow(8)
		eight := l.service.Position()
		_, err := l.read(t.Context())
		var unknown *signinends.UnsupportedKindError
		if !errors.As(err, &unknown) || unknown.Latest != eight || !slices.Equal(unknown.Kinds, []signinends.Kind{signinendstest.UnknownKind}) {
			t.Fatalf("the read of the list ended with %v, want an unknown kind at %v", err, eight)
		}
		if got := l.start(t); got.Position.Number != 5 || !slices.Equal(got.Seen, []signinends.Position{eight}) {
			t.Fatalf("after the unknown kind the list is at %v, want entry 5, and %v signed", got, eight)
		}
		l.service.Rewind(6)
		l.service.Learn("person")
		l.restart(t)
		l.requireRound(t, signinends.ErrBroken)
		l.requireAlert(t, "has gone back from entry 8 to entry 6")
		l.requireStopLasts(t)
	})
	t.Run("two-entries-of-one-number-stop-the-list-before-anything-is-applied", func(t *testing.T) {
		t.Parallel()
		l := unread(t, 9)
		nine := l.service.Position()
		l.endsAfter = 1
		l.requireRound(t, errProgramEnds)
		taken := l.service.Rewind(8)
		l.grow(9)
		l.restart(t)
		l.requireRound(t, signinends.ErrBroken)
		l.requireAlert(t, "entry 9 has another ID than before")
		if got, want := l.start(t), []signinends.Position{nine}; got.Position != (signinends.Position{}) || !slices.Equal(got.Seen, want) {
			t.Errorf("the list is at %v, want no applied position, and %v signed", got, want)
		}
		l.service.Rewind(8)
		l.service.Return(taken)
		l.restart(t)
		l.requireRound(t, signinends.ErrBroken)
		l.requireCut(t, 1, false)
		l.requireStopLasts(t)
		l.requireCut(t, 1, true)
	})
	for begins, begin := range map[string]func(*testing.T, int) *signedList{"from-an-empty-start": unread, "right-after-the-command": cleared} {
		t.Run("a-doubt-before-the-first-applied-position-stays-until-the-command/"+begins, func(t *testing.T) {
			t.Parallel()
			again := func(t *testing.T, l *signedList) {
				t.Helper()
				l.restart(t)
				l.requireRound(t, signinends.ErrBroken)
				l.requireCut(t, 3, begins == "right-after-the-command")
				l.requireStopLasts(t)
			}
			t.Run("the-list-goes-back-and-returns", func(t *testing.T) {
				t.Parallel()
				l := begin(t, 9)
				l.signsBeyond(t, 9)
				taken := l.service.Rewind(5)
				l.requireRound(t, signinends.ErrBroken)
				l.requireAlert(t, "has gone back from entry 9 to entry 5")
				l.service.Return(taken)
				again(t, l)
			})
			t.Run("another-entry-comes-at-the-lower-one-of-two-signed-positions", func(t *testing.T) {
				t.Parallel()
				l := begin(t, 4)
				l.signsBeyond(t, 4, 9)
				l.replace(4, "token", "token-4")
				l.requireRound(t, signinends.ErrBroken)
				l.requireAlert(t, "entry 4 has another ID than before")
				again(t, l)
			})
			t.Run("another-history-comes-and-goes", func(t *testing.T) {
				t.Parallel()
				l := begin(t, 9)
				l.signsBeyond(t, 9)
				l.service.Restore("h2")
				l.requireRound(t, signinends.ErrBroken)
				l.requireAlert(t, "has begun another history")
				l.service.Restore("h1")
				again(t, l)
			})
			t.Run("the-first-reply-contradicts-itself", func(t *testing.T) {
				t.Parallel()
				l := begin(t, 4)
				l.service.Rename(3, "h1-2")
				l.requireRound(t, signinends.ErrBroken)
				l.requireAlert(t, "entry 3 has the ID of another entry")
				l.service.Rename(3, "h1-3")
				again(t, l)
			})
		})
	}
	t.Run("another-history-stops-the-list-after-an-applied-position-too", func(t *testing.T) {
		t.Parallel()
		l := signed(t, 9)
		l.service.Restore("h2")
		l.grow(10)
		l.requireRound(t, signinends.ErrBroken)
		l.requireAlert(t, "has begun another history")
		l.requireCut(t, 10, false)
		l.service.Restore("h1")
		l.restart(t)
		l.requireRound(t, signinends.ErrBroken)
		l.requireStopLasts(t)
	})
	for name, applied := range map[string]int{"before-the-first-applied-position": 0, "after-an-applied-position": 2} {
		t.Run("another-entry-of-an-unknown-kind-at-the-highest-stored-position-leaves-no-end/"+name, func(t *testing.T) {
			t.Parallel()
			begin := signed
			if applied == 0 {
				begin = unread
			}
			l := begin(t, applied)
			l.signsBeyond(t, 4)
			l.replace(4, signinendstest.UnknownKind, "token-4")
			l.grow(5)
			l.requireRound(t, signinends.ErrBroken)
			l.requireOpen(t, false)
			for number := applied + 1; number <= 5; number++ {
				l.requireCut(t, number, false)
			}
			l.service.Learn("person")
			l.requireStopLasts(t)
		})
	}
	t.Run("the-position-of-a-reply-during-a-stop-finds-the-list-behind-it", func(t *testing.T) {
		t.Parallel()
		l := signed(t, 2)
		l.grow(8)
		l.service.Forget(8)
		l.endsAfter = 0
		l.requireRound(t, errProgramEnds)
		l.service.Forget(0)
		l.grow(9)
		nine := l.service.Position()
		l.restart(t)
		l.answered = func() {
			l.answered = nil
			l.service.Rewind(5)
		}
		l.requireRound(t, signinends.ErrBroken)
		if got := l.start(t).Seen; !slices.Contains(got, nine) {
			t.Errorf("%v are signed, want %v among them", got, nine)
		}
		l.requireAlert(t, "has gone back from entry 9 to entry 5")
		l.requireCut(t, 3, false)
		l.requireStopLasts(t)
	})
	t.Run("no-service-has-the-history-of-a-stored-doubt", func(t *testing.T) {
		t.Parallel()
		l := unread(t, 1)
		l.service.Restore(doubtHistory)
		if _, err := l.client.Snapshot(t.Context(), signinends.Cursor{}, signinends.Position{}); !errors.Is(err, signinends.ErrMalformed) {
			t.Errorf("the page ended with %v, want %v", err, signinends.ErrMalformed)
		}
	})
	t.Run("the-operators-command-takes-a-restored-list-and-keeps-each-end", func(t *testing.T) {
		t.Parallel()
		l := signed(t, 9)
		l.service.Rewind(5)
		l.requireRound(t, signinends.ErrBroken)
		l.requireAlert(t, "has gone back from entry 9 to entry 5")
		l.requireCommandOpens(t)
		l.requireEnded(t, map[int]bool{5: true, 6: true, 7: true, 8: true, 9: true, 10: false})
	})
	t.Run("a-reply-that-a-newer-one-has-overtaken-changes-nothing", func(t *testing.T) {
		t.Parallel()
		l := signed(t, 1)
		l.grow(2)
		l.service.Forget(2)
		var confirmed int64
		l.answered = func() {
			l.answered = nil
			l.service.Forget(0)
			start, _, err := l.store.Start(t.Context())
			if err == nil {
				_, err = signinends.Reader{Client: l.client}.Read(t.Context(), start, l.store.Apply)
			}
			if err != nil {
				t.Error(err)
			}
			_, at, err := l.store.Start(t.Context())
			if err != nil {
				t.Error(err)
			}
			confirmed = at.UnixNano()
		}
		l.requireRound(t, ErrSuperseded)
		if !slices.Equal(l.refused, []signinclient.Reason{signinclient.ReasonGap}) {
			t.Errorf("the overtaken reply was %q, want a gap", l.refused)
		}
		start, at, err := l.store.Start(t.Context())
		if err != nil || start.Broken || len(start.Seen) != 0 || at.UnixNano() != confirmed || start.Position.Number != 2 {
			t.Errorf("the overtaken reply left %v, confirmed at %v (%v)", start, at, err)
		}
		if text := l.logged.String(); strings.Contains(text, "level=ERROR") {
			t.Errorf("the overtaken reply raised an alarm:\n%s", text)
		}
		l.requireOpen(t, true)
	})
}
