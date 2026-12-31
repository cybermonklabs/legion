// packages/envoy/internal/cipher/proxy/slow_reading_test.go
//
// What the watch does with the open calls of a grant whose state changes while one of its readings
// runs (carried.go). A reading reads the grant's connection and then, for a call that carries one,
// its values, and either can be slow, fail, or pass a grant that has ended since.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// slowReading is longer than the watch's interval, and shorter than two.
const slowReading = watchInterval + time.Second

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
// slow in or failed with, and whichever way the call depends on it. The next reading follows a slow
// one at once: the clock stands still for it. A values read that fails with the grant live ends only
// the calls that carry a value of it, and only where the broker refuses the grant. A grant that
// expires during a reading ends, at that reading, the calls handled for it that were open before: the
// reading holds the time it ended at against the expiry. The other calls end at the next reading.
//
// The negative controls: arm the watch from a reading's end, and the calls of a slow reading's rows
// stay open, but for those that the slow reading itself ends: where its values read finds the end,
// the calls that carry a value and were open before it, and where the grant expired, the calls
// named above. Let a failed values read end every call that depends on the grant, and the calls
// that carry no value of it end where the grant is paused or its token refused. Hold the time a
// reading started at against the expiry, and the calls of an expired grant wait for the next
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
		// slow is the read that lasts slowReading, "" for neither, and values what the values read
		// fails with from this reading on, nil where it answers.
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
					connection, expires := testConnection(), fake.Now().Add(2*watchInterval)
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
				if reading.slow != "" {
					fake.Advance(slowReading)
				}
				var next *readGate
				if reading.ended == expired {
					next = grants.shut(t, "answered "+workerPlaceholder)
				}
				slow.open()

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
				if next != nil {
					awaitEnds("at the slow reading, the next one held", func(i int, call openCall) bool {
						return i < len(dependency.open) && call.host == dependency.read
					}, func() bool { return true })
					next.open()
				}
				ends := func(_ int, call openCall) bool { return reading.ended != "" || call.carries }
				read := func() bool { return watchHasRead(r.proxy, testGrantID, fake.Now()) }
				if reading.slow != "" {
					awaitEnds("at the reading that follows the slow one at once", ends, read)
					return
				}
				testwait.Until(t, "the fast reading to end", func() (struct{}, bool) { return struct{}{}, read() })
				for _, what := range []string{"at the next reading", "one interval after it"} {
					fake.Advance(watchInterval)
					awaitEnds(what, ends, read)
				}
			})
		}
	}
}

// watchHasRead is whether the watch of grantID has made each reading due by now, or is gone with its
// last call.
func watchHasRead(s *Server, grantID string, now time.Time) bool {
	s.carried.mu.Lock()
	defer s.carried.mu.Unlock()
	g := s.carried.watches[grantID]
	return g == nil || g.due.After(now)
}

// endOf is the status and the proxy's code of a call that ended, or its error.
func endOf(ended called) string {
	if ended.err != nil {
		return ended.err.Error()
	}
	return fmt.Sprintf("%d %s", ended.answer.StatusCode, ended.answer.Header.Get(codeHeader))
}

// TestTheWatchBeginsOneReadingInEachIntervalOfItsGrid: a slow reading is followed at once by the
// reading of the interval it ended in, and neither moves the grid.
//
// The negative controls: arm the watch from a reading's end, and no reading follows a slow one. Arm it
// for the last moment that passed, and an interval whose reading started late gets a second one.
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

	t.Run("two slow readings in a row, and a revocation right after the reading that follows them", func(t *testing.T) {
		r, grants, call, first, reads := open(t)
		fake := r.fake(t)
		reading := grants.shut(t, "answered "+workerPlaceholder)
		r.watchTick(t)
		testwait.Receive(t, "the first slow reading", reading.arrived)
		second := grants.shut(t, "answered "+workerPlaceholder)
		fake.Advance(slowReading)
		reading.open()
		testwait.Receive(t, "the second slow reading, at once after the first", second.arrived)
		fake.Advance(slowReading)
		second.open()
		next := first.Add(3 * watchInterval)
		fake.AwaitArmedAt(t, "the watch at the grid's next moment after the third reading", next)
		ends(t, r, call, next.Sub(fake.Now()))
		want := []time.Time{first, first.Add(slowReading), first.Add(2 * slowReading), next}
		if got := reads(); !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Fatalf("the watch read the grant at %v; want %v", got, want)
		}
	})

	t.Run("the clock passes a moment between a reading's end and the next one's start", func(t *testing.T) {
		r, _, call, first, reads := open(t)
		fake := r.fake(t)
		r.watchTick(t)
		fake.AwaitArmedAt(t, "the watch at the moment after its first reading", first.Add(watchInterval))
		fake.StepWall(slowReading)
		fake.Advance(watchInterval)
		late, next := first.Add(watchInterval+slowReading), first.Add(3*watchInterval)
		testwait.Until(t, "the watch to wait for the grid's next moment after the late reading", func() (struct{}, bool) {
			return struct{}{}, len(reads()) > 1 && watchHasRead(r.proxy, testGrantID, fake.Now())
		})
		ends(t, r, call, next.Sub(fake.Now()))
		want := []time.Time{first, late, next}
		if got := reads(); !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Fatalf("the watch read the grant at %v; want %v", got, want)
		}
	})
}
