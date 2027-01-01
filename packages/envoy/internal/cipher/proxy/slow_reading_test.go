// packages/envoy/internal/cipher/proxy/slow_reading_test.go
//
// What the watch does with the open calls of a grant whose state changes while one of its readings
// runs (carried.go). A reading reads the grant's connection and then, for a call that carries one,
// its values, and either can be slow, fail, or pass a grant that has ended since. Neither holds up
// the next reading.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// slowConnection is how long a slow connection read takes, inside its bound.
const slowConnection = watchReadBound - time.Second

// lateGrants is watchedGrants with a gate behind a connection read: "answered " and a placeholder
// holds a read that has its answer, as the broker's questions to Dispatch do after it read the
// grant's row.
type lateGrants struct{ *watchedGrants }

func (g *lateGrants) AirlockConnection(ctx context.Context, placeholder string) (requests.AirlockConnection, error) {
	connection, err := g.watchedGrants.AirlockConnection(ctx, placeholder)
	g.wait("answered " + placeholder)
	return connection, err
}

// newSlowRig is newCarriedRig over lateGrants, with boundHost as GitHub's API. The rig's grant and the
// peer's are of one session: the rig's binds read, and the peer's binds other. The last answer waits
// until the service holds that many calls. The proxy has then settled each of them (settleCarried),
// which checks a call against the clock after the gauge has counted it, so a row may move the clock.
func newSlowRig(t *testing.T, read, other string) (*rig, *lateGrants, func(calls int)) {
	t.Helper()
	rules := proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind("read", []string{read}, "authorization"), swapKind("other", []string{other}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(workerName, "read"), swapBinding(peerName, "other")},
	}
	watched, options, _ := carriedOptions()
	watched.setRules(rules)
	late := &lateGrants{watched}
	options.Grants, options.GitHubAPIHost = late, boundHost
	r := newServedRig(t, []string{chatHost}, rules, options)
	r.grants = watched.fakeGrants
	r.addGrant(peerPlaceholder, peerGrantID, testEnrollID, peerName, peerValue)
	holdCalls(r)
	return r, late, func(calls int) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the service to hold %d calls", calls), func() (int, bool) {
			held := len(r.requests())
			return held, held == calls
		})
	}
}

// TestAGrantThatChangesDuringAReadingEndsTheCallsThatDependOnIt: a revocation during a reading ends
// each call that depends on the grant at that reading or at the next one, whatever the reading was
// slow in or failed with, and whichever way the call depends on it. The next reading comes at its
// own moment, also while the values read of the one before is still held. A values read that fails
// with the grant live ends only the calls that carry a value of it, and only where the broker refuses
// the grant. A grant that expires during a reading ends, at that reading, the calls handled for it
// that were open before: the reading holds the time it ended at against the expiry. The other calls
// end at the next reading.
//
// The negative controls: read the values on the watch's own goroutine, and the calls of a slow values
// read stay open while it is held. Let a failed values read end every call that depends on the grant,
// and the calls that carry no value of it end where the grant is paused or its token refused. Hold the
// time a reading started at against the expiry, and the calls of an expired grant wait for the next
// reading.
func TestAGrantThatChangesDuringAReadingEndsTheCallsThatDependOnIt(t *testing.T) {
	const (
		notLive          = "407 " + codeGrantNotLive
		refused          = "403 " + codeProfileMintRefused
		revoked, expired = "revoked", "expired"
	)
	upstream, store := fmt.Errorf("mint: %w", secrets.ErrMintUpstream), errors.New("read the stored secret: deadline exceeded")

	type openCall struct {
		what, password, host, credential string
		// carries is whether the call carries a value of the grant that is read.
		carries bool
	}
	withPlaceholder := "Bearer " + workerPlaceholder
	dependencies := []struct {
		read, other  string
		open, joined []openCall
	}{
		{
			read: boundHost, other: chatHost,
			open: []openCall{
				{"its own, with its placeholder", workerPlaceholder, boundHost, withPlaceholder, true},
				{"its own, no placeholder", workerPlaceholder, boundHost, commandCredential, false},
				{"another grant's password, with its placeholder", peerPlaceholder, boundHost, withPlaceholder, true},
				{"another grant's password, no placeholder", peerPlaceholder, boundHost, commandCredential, false},
			},
			joined: []openCall{
				{"joined during the reading, with its placeholder", workerPlaceholder, boundHost, withPlaceholder, true},
				{"joined during the reading, no placeholder", workerPlaceholder, boundHost, commandCredential, false},
			},
		},
		{
			read: chatHost, other: boundHost,
			open: []openCall{
				{"its own, with its placeholder", workerPlaceholder, chatHost, withPlaceholder, true},
				{"its password, another grant's placeholder", workerPlaceholder, boundHost, "Bearer " + peerPlaceholder, false},
				{"its password, no placeholder, handled for another grant", workerPlaceholder, boundHost, commandCredential, false},
			},
			joined: []openCall{
				{"joined during the reading, with its placeholder", workerPlaceholder, chatHost, withPlaceholder, true},
				{"joined during the reading, its password, another grant's placeholder", workerPlaceholder, boundHost, "Bearer " + peerPlaceholder, false},
			},
		},
	}

	for _, reading := range []struct {
		what string
		// slow is the read that is held: the connection read for slowConnection, the values read past
		// the next reading, "" for neither. values is what the values read fails with from this
		// reading on, nil where it answers.
		slow   string
		values error
		// ended is how the grant ends during the reading, "" where it does not.
		ended string
		// want is what the calls get: every call where the grant ended, and else those that carry a
		// value of it. "" is a call that goes on.
		want string
	}{
		{"revoked during a slow values read, which finds the end", "values", requests.ErrGrantNotLive, revoked, notLive},
		{"revoked during a slow values read, which GitHub fails", "values", upstream, revoked, notLive},
		{"revoked during a slow values read, which answers", "values", nil, revoked, notLive},
		{"revoked during a slow connection read, which passes it", "connection", nil, revoked, notLive},
		{"expired during a slow connection read, which passes it", "connection", nil, expired, notLive},
		{"revoked during a fast values read, which GitHub fails", "", upstream, revoked, notLive},
		{"paused", "", fmt.Errorf("%w: its requesters name a group whose members were not read", requests.ErrGrantNotLive), "", notLive},
		{"its token is refused", "", fmt.Errorf("mint: %w", secrets.ErrMintNarrowingRefused), "", refused},
		{"GitHub fails, the grant live", "", upstream, "", ""},
		{"the secret store fails, the grant live", "", store, "", ""},
	} {
		for _, dependency := range dependencies {
			t.Run(reading.what+", a grant of "+dependency.read, func(t *testing.T) {
				t.Parallel()
				r, grants, await := newSlowRig(t, dependency.read, dependency.other)
				fake := r.fake(t)
				if reading.ended == expired {
					connection, expires := testConnection(), fake.Now().Add(watchInterval+slowConnection)
					connection.Expires = &expires
					grants.setConnection(workerPlaceholder, connection)
				}

				var held []*heldCall
				start := func(calls []openCall) {
					for _, call := range calls {
						held = append(held, startHeldAt(r, r.client(call.password), call.host, heldPath(len(held)), "Authorization", call.credential))
						await(len(held))
					}
				}
				start(dependency.open)
				connection := grants.shut(t, "answered "+workerPlaceholder)
				r.watchTick(t)
				testwait.Receive(t, "the reading's connection read to have its answer", connection.arrived)
				start(dependency.joined)
				slow := connection
				if reading.slow != "connection" {
					slow = grants.shut(t, "values "+testGrantID)
					r.proxy.DropName(workerName)
					connection.open()
					testwait.Receive(t, "the reading's values read", slow.arrived)
				}
				grants.refuseValues(reading.values)
				if reading.ended != "" {
					grants.endGrant(workerPlaceholder, testGrantID)
				}
				left := watchInterval
				if reading.slow == "connection" {
					fake.Advance(slowConnection)
					left -= slowConnection
				}
				if reading.slow != "values" {
					slow.open()
				}

				calls := slices.Concat(dependency.open, dependency.joined)
				got := make([]string, len(calls))
				for i, call := range calls {
					got[i] = call.what + ": open"
				}
				awaitEnds := func(what string, ends func(i int, call openCall) bool, read func() bool) {
					t.Helper()
					want := make([]string, len(calls))
					for i, call := range calls {
						want[i] = call.what + ": open"
						if reading.want != "" && ends(i, call) {
							want[i] = call.what + ": " + reading.want
						}
					}
					testwait.Until(t, fmt.Sprintf("the calls %s to be %q", what, want), func() ([]string, bool) {
						read := read()
						for i, call := range held {
							select {
							case answer := <-call.done:
								got[i] = calls[i].what + ": " + endOf(answer)
							default:
							}
						}
						return got, read && slices.Equal(got, want)
					})
				}
				if reading.ended == expired {
					awaitEnds("at the slow reading", func(i int, call openCall) bool {
						return i < len(dependency.open) && call.host == dependency.read
					}, func() bool { return true })
				}
				ends := func(_ int, call openCall) bool { return reading.ended != "" || call.carries }
				if reading.slow == "values" {
					fake.Advance(left)
					awaitEnds("at the next reading, the slow one's values still held", ends, func() bool { return true })
					return
				}
				read := func() bool { return watchHasRead(r.proxy, testGrantID, fake) }
				testwait.Until(t, "the reading to end", func() (struct{}, bool) {
					return struct{}{}, left < watchInterval || read()
				})
				if reading.ended == "" && reading.want != "" {
					// A command that has not read its answer closeBound after the cut loses it with its
					// connection, so the clock waits for the answers.
					awaitEnds("at the reading whose values read is refused", func(i int, call openCall) bool {
						return i < len(dependency.open) && call.carries
					}, read)
				}
				for _, what := range []string{"at the next reading", "one interval after it"} {
					fake.Advance(left)
					left = watchInterval
					awaitEnds(what, ends, read)
				}
			})
		}
	}
}

// watchHasRead is whether the watch of grantID has made the reading due now, and it has ended, or is
// gone with its last call.
func watchHasRead(s *Server, grantID string, fake *clocktest.Fake) bool {
	now := fake.Now()
	s.carried.mu.Lock()
	g := s.carried.watches[grantID]
	read := g == nil || g.due.After(now)
	s.carried.mu.Unlock()
	return read && readingsEnded(s, fake, now)
}

// endOf is the status and the proxy's code of a call that ended, or its error.
func endOf(ended called) string {
	if ended.err != nil {
		return ended.err.Error()
	}
	return fmt.Sprintf("%d %s", ended.answer.StatusCode, ended.answer.Header.Get(codeHeader))
}

// TestTheWatchBeginsOneReadingInEachIntervalOfItsGrid: each moment of the grid has one reading,
// whatever the readings before it are held by, and a reading that starts late does not move the grid.
// Calls that join with a check from before the last reading bring the next one forward once, to one
// interval after the oldest of their checks that still stands, and the grid goes on from there.
//
// The negative controls: arm the watch from a reading's end, and no reading follows one that is held.
// Arm it for the last moment that passed, and an interval whose reading started late gets a second
// one. With service-end-next-reading-by-the-join, no call brings a reading forward.
func TestTheWatchBeginsOneReadingInEachIntervalOfItsGrid(t *testing.T) {
	open := func(t *testing.T) (r *rig, grants *lateGrants, call *heldCall, first time.Time, reads func() []time.Time) {
		t.Helper()
		r, grants, await := newSlowRig(t, boundHost, chatHost)
		call = startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
		await(1)
		from := len(grants.readsOf(workerPlaceholder))
		return r, grants, call, r.fake(t).Now().Add(watchInterval), func() []time.Time {
			return grants.readsOf(workerPlaceholder)[from:]
		}
	}
	// ends revokes the grant and moves the clock on by after, to a moment of the grid.
	ends := func(t *testing.T, r *rig, call *heldCall, after time.Duration) {
		t.Helper()
		r.grants.endGrant(workerPlaceholder, testGrantID)
		r.fake(t).Advance(after)
		endedWith(t, "the call at the grid's next moment", []*heldCall{call}, http.StatusProxyAuthRequired, codeGrantNotLive, "")
	}

	t.Run("two readings held in a row, and a revocation right after the reading that follows them", func(t *testing.T) {
		r, grants, call, first, reads := open(t)
		for _, which := range []string{"first", "second"} {
			held := grants.shut(t, "answered "+workerPlaceholder)
			r.watchTick(t)
			testwait.Receive(t, "the "+which+" held reading", held.arrived)
		}
		r.watchTick(t)
		next := first.Add(3 * watchInterval)
		awaitWatchesArmed(t, r, next)
		ends(t, r, call, watchInterval)
		want := []time.Time{first, first.Add(watchInterval), first.Add(2 * watchInterval), next}
		if got := reads(); !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Fatalf("the watch read the grant at %v; want %v", got, want)
		}
	})

	t.Run("the clock passes a moment between a reading's end and the next one's start", func(t *testing.T) {
		r, _, call, first, reads := open(t)
		fake := r.fake(t)
		r.watchTick(t)
		awaitWatchesArmed(t, r, first.Add(watchInterval))
		const passed = watchInterval + time.Second
		fake.StepWall(passed)
		fake.Advance(watchInterval)
		late, next := first.Add(watchInterval+passed), first.Add(3*watchInterval)
		testwait.Until(t, "the watch to wait for the grid's next moment after the late reading", func() (struct{}, bool) {
			return struct{}{}, len(reads()) > 1 && watchHasRead(r.proxy, testGrantID, fake)
		})
		ends(t, r, call, next.Sub(fake.Now()))
		want := []time.Time{first, late, next}
		if got := reads(); !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Fatalf("the watch read the grant at %v; want %v", got, want)
		}
	})

	t.Run("calls join with checks from before the last reading", func(t *testing.T) {
		r, _, call, first, reads := open(t)
		fake := r.fake(t)
		r.watchTick(t)
		awaitWatchesArmed(t, r, first.Add(watchInterval))
		fake.Advance(time.Second)
		for _, age := range []time.Duration{0, 2 * time.Second, 3 * time.Second, time.Second, 2 * time.Second, watchInterval + time.Second} {
			standingCall(t, r, workerPlaceholder, requests.AirlockConnection{GrantID: testGrantID}, fake.Now().Add(-age), func(*cutCall) {})
		}
		forward := first.Add(2 * time.Second)
		if due := nextReadings(r.proxy)[testGrantID]; !due.Equal(forward) {
			t.Fatalf("the next reading is due at %v once the calls have joined; want %v", due, forward)
		}
		fake.Set(forward)
		awaitWatchesArmed(t, r, forward.Add(watchInterval))
		ends(t, r, call, watchInterval)
		want := []time.Time{first, forward, forward.Add(watchInterval)}
		if got := reads(); !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Fatalf("the watch read the grant at %v; want %v", got, want)
		}
	})
}
