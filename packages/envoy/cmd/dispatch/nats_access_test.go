package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type toldAccess struct {
	state     envoybus.ReplyState
	words     string
	confirmed bool
}

type scriptedAccess struct{ told atomic.Pointer[toldAccess] }

func newScriptedAccess(told toldAccess) *scriptedAccess {
	access := &scriptedAccess{}
	access.told.Store(&told)
	return access
}

func (a *scriptedAccess) AwaitReplies(ctx context.Context) error {
	if state := a.told.Load().state; state == envoybus.RepliesConfirmed || state == envoybus.RepliesRefused {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

func (a *scriptedAccess) ReplyState() (envoybus.ReplyState, string) {
	told := a.told.Load()
	return told.state, told.words
}

func (a *scriptedAccess) WasConfirmed() bool { return a.told.Load().confirmed }

func TestNATSAccessIsMissingOnlyUntilItWasGivenOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		told    toldAccess
		missing bool
	}{
		{"before the first connection", toldAccess{state: envoybus.RepliesNotConnected}, false},
		{"connected with no answer yet", toldAccess{state: envoybus.RepliesPending}, true},
		{"refused from the start", toldAccess{state: envoybus.RepliesRefused}, true},
		{"given", toldAccess{state: envoybus.RepliesConfirmed, confirmed: true}, false},
		{"given and then refused", toldAccess{state: envoybus.RepliesRefused, confirmed: true}, false},
		{"given, on a new connection", toldAccess{state: envoybus.RepliesPending, confirmed: true}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			accesses := natsAccesses{{name: "example", right: newScriptedAccess(row.told)}}
			var want []string
			if row.missing {
				want = []string{"example"}
			}
			if got := accesses.missing(); !slices.Equal(got, want) {
				t.Errorf("missing at %s = %v, want %v", row.name, got, want)
			}
			if got := accesses.stateOf("example"); got == nil || *got != row.told.state {
				t.Errorf("the state at %s = %v, want %s", row.name, got, row.told.state)
			}
			if got := accesses.stateOf("another"); got != nil {
				t.Errorf("an access that this process does not have is %s, want none", *got)
			}
		})
	}
}

func TestReadyzNamesWhatEachNATSConnectionMisses(t *testing.T) {
	t.Parallel()
	outboxAt := func(state envoybustest.ReplyPathState) outboxStatus { return replyPathAt{Up: true, State: state} }
	repliesAt := func(state envoybus.ReplyState) natsAccesses {
		return natsAccesses{{name: roleServiceReplies, right: newScriptedAccess(toldAccess{state: state})}}
	}
	for _, row := range []struct {
		name    string
		outbox  outboxStatus
		access  natsAccesses
		missing []string
	}{
		{"no connection of either kind", nil, nil, []string{"database"}},
		{"the outbox's", outboxAt(envoybustest.ReplyPending), repliesAt(envoybus.RepliesConfirmed), []string{"database", "outbox_inbox"}},
		{"the role service's", outboxAt(envoybustest.ReplyNotSubscribed), repliesAt(envoybus.RepliesRefused), []string{"database", roleServiceReplies}},
		{"both", outboxAt(envoybustest.ReplyPending), repliesAt(envoybus.RepliesPending), []string{"database", "outbox_inbox", roleServiceReplies}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			readyzHandler(nil, clock.Real(), clock.Deadline{}, nil, row.outbox, row.access).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			var got readyzResponse
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatalf("read /readyz %s: %v", response.Body, err)
			}
			if response.Code != http.StatusServiceUnavailable || !slices.Equal(got.Missing, row.missing) {
				t.Errorf("/readyz answers %d and names %q as missing, want %d and %q", response.Code, got.Missing, http.StatusServiceUnavailable, row.missing)
			}
		})
	}
}

type scriptedPresence struct {
	told   atomic.Pointer[toldAccess]
	checks atomic.Int64
}

func (p *scriptedPresence) CheckPresence(context.Context) error { p.checks.Add(1); return nil }
func (p *scriptedPresence) PresenceWasConfirmed() bool          { return p.told.Load().confirmed }
func (p *scriptedPresence) PresenceState() (envoybus.ReplyState, string) {
	told := p.told.Load()
	return told.state, told.words
}

func TestThePresenceRightIsCheckedUntilItIsConfirmed(t *testing.T) {
	t.Parallel()
	sessions := &scriptedPresence{}
	sessions.told.Store(&toldAccess{state: envoybus.RepliesPending})
	accesses := natsAccesses{{name: sessionPresence, right: presenceRight{sessions}, check: sessions.CheckPresence}}
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	accesses.awaitStart(t.Context(), fake)
	if checks := sessions.checks.Load(); checks != 1 {
		t.Fatalf("the start checked %d times, want once", checks)
	}
	if missing, refused := accesses.missing(), accesses.refused(); len(missing) != 0 || len(refused) != 0 {
		t.Errorf("with no answer yet %q is missing and %q refused, want neither", missing, refused)
	}

	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		accesses.follow(ctx, fake, slog.New(&logtest.Recorder{}))
	}()
	looked := func() { fake.AwaitArmedAt(t, "the next look", fake.Now().Add(natsAccessFollowEvery)) }
	pass := func(d time.Duration, want int64, when string) {
		t.Helper()
		for range int(d / natsAccessFollowEvery) {
			fake.Advance(natsAccessFollowEvery)
			looked()
		}
		if checks := sessions.checks.Load(); checks != want {
			t.Errorf("%d checks %s, want %d", checks, when, want)
		}
	}
	looked()
	pass(20*time.Second, 1, "before the first half minute ended")
	pass(10*time.Second, 2, "after half a minute")
	sessions.told.Store(&toldAccess{state: envoybus.RepliesRefused, words: "the words"})
	if missing, refused := accesses.missing(), accesses.refused(); !slices.Equal(missing, []string{sessionPresence}) || !slices.Equal(refused, missing) {
		t.Errorf("at a refusal %q is missing and %q refused, want %s in both", missing, refused, sessionPresence)
	}
	pass(time.Minute, 4, "after a minute of refusals")
	sessions.told.Store(&toldAccess{state: envoybus.RepliesConfirmed, confirmed: true})
	pass(2*time.Minute, 4, "once the right was confirmed")
	sessions.told.Store(&toldAccess{state: envoybus.RepliesRefused, confirmed: true})
	if missing, refused := accesses.missing(), accesses.refused(); len(missing) != 0 || !slices.Equal(refused, []string{sessionPresence}) {
		t.Errorf("once the right was lost %q is missing and %q refused, want it refused alone", missing, refused)
	}
	pass(30*time.Second, 5, "once the right was lost")
	cancel()
	testwait.Receive(t, "the loop to end with its process", ended)
}

func TestTheStartWaitsFiveSecondsForNATSAccess(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Time{})
	due := fake.Now().Add(5 * time.Second)
	accesses := natsAccesses{
		{name: "silent", right: newScriptedAccess(toldAccess{state: envoybus.RepliesNotConnected})},
		{name: "silent too", right: newScriptedAccess(toldAccess{state: envoybus.RepliesPending})},
	}
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		accesses.awaitStart(t.Context(), fake)
	}()
	reachExitBound(t, fake, due, waited)
	natsAccesses{{name: "refused", right: newScriptedAccess(toldAccess{state: envoybus.RepliesRefused})}}.awaitStart(t.Context(), clocktest.New(time.Time{}))
}

func TestMissingNATSAccessIsToldOnceAMinute(t *testing.T) {
	t.Parallel()
	const every = 10 * time.Second
	refused := toldAccess{state: envoybus.RepliesRefused, words: "the server's words"}
	given := toldAccess{state: envoybus.RepliesConfirmed, confirmed: true}
	access := newScriptedAccess(refused)
	logged := &logtest.Recorder{}
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		natsAccesses{{name: "example", right: access}}.follow(ctx, fake, slog.New(logged))
	}()
	looked := func() { fake.AwaitArmedAt(t, "the next look", fake.Now().Add(every)) }
	pass := func(d time.Duration) {
		for range int(d / every) {
			fake.Advance(every)
			looked()
		}
	}
	requireLines := func(want int, when string) {
		t.Helper()
		if got := len(logged.Records()); got != want {
			t.Fatalf("%d lines %s, want %d: %v", got, when, want, logged.Records())
		}
	}
	looked()
	requireLines(1, "at the first look")
	pass(50 * time.Second)
	requireLines(1, "within the first minute")
	pass(10 * time.Second)
	requireLines(2, "after a minute")
	access.told.Store(&given)
	pass(2 * time.Minute)
	requireLines(2, "while the access is there")
	access.told.Store(&refused)
	pass(10 * time.Second)
	requireLines(3, "once it is gone again")
	for _, record := range logged.Records() {
		fields := map[string]string{}
		record.Attrs(func(a slog.Attr) bool {
			fields[a.Key] = a.Value.String()
			return true
		})
		if record.Level != slog.LevelError || record.Message != "dispatch: NATS access is missing" ||
			fields["access"] != "example" || fields["error"] != refused.words {
			t.Errorf("the line is %s %q %v", record.Level, record.Message, fields)
		}
	}
	cancel()
	testwait.Receive(t, "the loop to end with its process", ended)
}
