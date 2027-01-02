// packages/envoy/internal/cipher/proxy/carried_read_test.go
//
// The rows of the watch of carried calls (carried.go): the calls of one grant share one read of
// the grant in each watch interval, and each call is checked in memory against that read for its
// own name and slot; a call handled for another grant of its enrollment depends on both grants and
// is checked against both; the gauges count the calls and the grants apart; a revoked grant's
// placeholder is refused at its next request, whatever the watch last read; and a revoked grant's
// open WebSocket, a real RFC 6455 one, ends at the watch's next read. Each row drives the rig's
// real proxy on a fake clock (fakeClock) that it moves itself, and runs in both of TestMain's runs,
// so its calls are HTTP/1.1 requests in one and HTTP/2 streams in the other; a WebSocket speaks
// HTTP/1.1 in both.
//
// The negative control of the shared read is proxy-carried-read-per-call (testdata/mutants): the
// watch keeps an entry for each call rather than for each grant, so each call reads its grant for
// itself, and the hundred calls of TestOneGrantsCarriedCallsShareOneRead cost a hundred reads at one
// interval.
package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The second name of the rig's grant in the shared-read row, and a second grant of its own: a
// grant of another enrollment holding the rig's one name.
const (
	carriedBetaName  = "CARRIED_BETA_TOKEN"
	carriedBetaValue = "the-real-carried-beta-token"
	sharedGrantID    = "grant-shared-00002"
	sharedEnrollment = "enrollment-shared-00002"
	sharedValue      = "the-real-shared-grant-token"
)

var (
	carriedBetaPlaceholder = placeholder.Prefix + "betabetabetabetabetabetabetabe03"
	sharedPlaceholder      = placeholder.Prefix + "sharedsharedsharedsharedshared02"
)

// heldPrefix is the path prefix under which the stand-in service holds a call open until it ends
// (holdCalls), as a long poll's service does.
const heldPrefix = "/v1/held/"

// heldPath is the path of the i-th held call of a row.
func heldPath(i int) string { return heldPrefix + strconv.Itoa(i) }

// watchedGrants is the rig's fake grant source, with gatedGrants' gates, that records the moment
// of the proxy's clock each connection read of a placeholder began at: the reads of a grant's watch
// present one placeholder, and a row tells them from a request's by that placeholder and by when
// they happened.
type watchedGrants struct {
	*gatedGrants
	clock *clocktest.Fake

	readsMu sync.Mutex
	reads   map[string][]time.Time
}

func (g *watchedGrants) AirlockConnection(ctx context.Context, placeholder string) (requests.AirlockConnection, error) {
	g.readsMu.Lock()
	g.reads[placeholder] = append(g.reads[placeholder], g.clock.Now())
	g.readsMu.Unlock()
	return g.gatedGrants.AirlockConnection(ctx, placeholder)
}

// readsOf is the moment of each connection read of placeholder so far, in order.
func (g *watchedGrants) readsOf(placeholder string) []time.Time {
	g.readsMu.Lock()
	defer g.readsMu.Unlock()
	return slices.Clone(g.reads[placeholder])
}

// newCarriedRig is newServedRig under rules, answering as each host of also, on a fake clock, over a
// watchedGrants whose fake is the rig's own (rig.grants), with the proxy's carried gauges and its
// value entries on a registry of the row's own.
func newCarriedRig(t *testing.T, rules proxyrules.Rules, also ...string) (*rig, *watchedGrants, *metrics.Registry) {
	t.Helper()
	watched, options, registry := carriedOptions()
	watched.setRules(rules)
	r := newServedRig(t, also, rules, options)
	r.grants = watched.fakeGrants
	return r, watched, registry
}

// carriedOptions is the options of newCarriedRig, with the grants and the registry they hold.
func carriedOptions() (*watchedGrants, Options, *metrics.Registry) {
	fake := fakeClock()
	registry := metrics.New()
	watched := &watchedGrants{
		gatedGrants: &gatedGrants{fakeGrants: newFakeGrants(), gates: map[string]*readGate{}},
		clock:       fake,
		reads:       map[string][]time.Time{},
	}
	return watched, Options{
		Clock: fake, Grants: watched, ValueEntries: NewValueEntries(registry),
		CarriedCalls: NewCarriedCalls(registry), CarriedGrants: NewCarriedGrants(registry),
	}, registry
}

// holdCalls has the stand-in service hold every request under heldPrefix until the request ends,
// and answer every other one with its own line.
func holdCalls(r *rig) {
	r.answerWith(func(_ http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
		if !strings.HasPrefix(seen.Path, heldPrefix) {
			return false
		}
		<-request.Context().Done()
		return true
	})
}

// heldCall is one call through the proxy that the service holds open: cancel ends it at the
// command, and done receives how it ended.
type heldCall struct {
	cancel context.CancelFunc
	done   <-chan called
}

// startHeld makes one GET of path on the bound host through client, with the headers given as
// name/value pairs, on a goroutine of its own, under a context of its own inside the rig's test's
// (testwait.Context), so it runs on across the row's subtests until the row cancels it.
func startHeld(r *rig, client *http.Client, path string, headers ...string) *heldCall {
	return startHeldAt(r, client, boundHost, path, headers...)
}

// startHeldAt is startHeld on host, one of the stand-in service's.
func startHeldAt(r *rig, client *http.Client, host, path string, headers ...string) *heldCall {
	ctx, cancel := context.WithCancel(testwait.Context(r.t))
	done := make(chan called, 1)
	go func() {
		request, err := newRequest(ctx, http.MethodGet, "https://"+host+path, "", headers...)
		if err != nil {
			done <- called{err: err}
			return
		}
		answer, err := client.Do(request)
		if err != nil {
			done <- called{err: err}
			return
		}
		defer answer.Body.Close()
		var body strings.Builder
		_, err = bufio.NewReader(answer.Body).WriteTo(&body)
		done <- called{answer: answer, body: body.String(), err: err}
	}()
	return &heldCall{cancel: cancel, done: done}
}

// stillOpen fails t when any of calls has ended. It reads only what has arrived: a row that holds
// a call carried on after something that could end it late proves it with stillCarried.
func stillOpen(t *testing.T, what string, calls []*heldCall) {
	t.Helper()
	for i, c := range calls {
		select {
		case got := <-c.done:
			t.Fatalf("%s: call %d of %d ended (%v, %+v); want it carried on", what, i, len(calls), got.err, got.answer)
		default:
		}
	}
}

// stillCarried fails t unless calls, the calls that depend on grantID now, are still carried once
// the watch has read and checked that grant again: a later action whose effect the row waits for
// (watchTick, and the end of the reading and its checks), after which the watch still holds
// each call as a member, the calls gauge still counts them, and no end of any reached the command.
// What a call's end leaves first is its own answer at the command; the proxy takes the call out of
// the watch only once the handler that carried it has returned.
func stillCarried(t *testing.T, r *rig, registry *metrics.Registry, what, grantID string, calls []*heldCall) {
	t.Helper()
	r.watchTick(t)
	awaitWatchesArmed(t, r, r.fake(t).Now().Add(watchInterval))
	if members := watchMembers(r.proxy, grantID); members != len(calls) {
		t.Fatalf("%s: the watch of %s holds %d calls after its next read; want the %d carried on", what, grantID, members, len(calls))
	}
	if got := gaugeValue(t, registry, "broker_airlock_carried_calls"); got != len(calls) {
		t.Fatalf("%s: broker_airlock_carried_calls = %d after the watch's next read; want %d", what, got, len(calls))
	}
	stillOpen(t, what, calls)
}

// endedWith waits for each of calls to be answered status with code, in words that hold reason:
// the refusal of a call the watch ended before its service answered. It answers what each call
// received.
func endedWith(t *testing.T, what string, calls []*heldCall, status int, code, reason string) []called {
	t.Helper()
	ended := make([]called, 0, len(calls))
	for i, c := range calls {
		got := testwait.Receive(t, fmt.Sprintf("%s: call %d of %d to be ended", what, i, len(calls)), c.done)
		if got.err != nil {
			t.Fatalf("%s: call %d ended with %v; want the proxy's %d", what, i, got.err, status)
		}
		if got.answer.StatusCode != status || got.answer.Header.Get(codeHeader) != code || !strings.Contains(got.body, reason) {
			t.Fatalf("%s: call %d was answered %d %s %q; want %d %s naming %q", what, i, got.answer.StatusCode, got.answer.Header.Get(codeHeader), got.body, status, code, reason)
		}
		ended = append(ended, got)
	}
	return ended
}

// gaugeValue is registry's gauge metric, failing t when the registry holds none.
func gaugeValue(t *testing.T, registry *metrics.Registry, metric string) int {
	t.Helper()
	for line := range strings.Lines(string(registry.Text(metric))) {
		if value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), metric+" "); ok {
			n, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("%s is no count: %q", metric, value)
			}
			return n
		}
	}
	t.Fatalf("the registry holds no %s", metric)
	return 0
}

// awaitCalls waits until broker_airlock_carried_calls reads calls: every call a row started has
// joined the watch, or every call it ended has left it. The proxy sets the grants gauge before the
// calls gauge at each join and leave (carriedCalls.settleLocked), so a row reads the grants gauge
// of the same moment once this returns.
func awaitCalls(t *testing.T, registry *metrics.Registry, calls int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("broker_airlock_carried_calls to read %d", calls), func() (int, bool) {
		got := gaugeValue(t, registry, "broker_airlock_carried_calls")
		return got, got == calls
	})
}

// wantGrants fails t unless broker_airlock_carried_grants reads grants and the watch holds an entry
// for exactly the grants named.
func wantGrants(t *testing.T, r *rig, registry *metrics.Registry, grants ...string) {
	t.Helper()
	if got := gaugeValue(t, registry, "broker_airlock_carried_grants"); got != len(grants) {
		t.Fatalf("broker_airlock_carried_grants = %d with %d calls carried; want %d, one for each grant they depend on (%v)",
			got, gaugeValue(t, registry, "broker_airlock_carried_calls"), len(grants), grants)
	}
	if got := watchedGrantIDs(r.proxy); !slices.Equal(got, slices.Sorted(slices.Values(grants))) {
		t.Fatalf("the watch holds entries of %v; want one for each of %v", got, grants)
	}
}

// watchedGrantIDs is the grant id of each entry of the proxy's watch, in order.
func watchedGrantIDs(s *Server) []string {
	s.carried.mu.Lock()
	defer s.carried.mu.Unlock()
	grants := []string{}
	for _, g := range s.carried.watches {
		grants = append(grants, g.grant)
	}
	slices.Sort(grants)
	return grants
}

// watchOf is grantID's entry of watch, whose lock its caller holds, and nil where it has none.
func watchOf(watch *carriedCalls, grantID string) *grantWatch {
	for _, g := range watch.watches {
		if g.grant == grantID {
			return g
		}
	}
	return nil
}

// watchMembers is how many carried calls depend on grantID's entry of the watch, 0 for none.
func watchMembers(s *Server, grantID string) int {
	s.carried.mu.Lock()
	defer s.carried.mu.Unlock()
	if g := watchOf(s.carried, grantID); g != nil {
		return len(g.members)
	}
	return 0
}

// armedAt is how many timers are pending on fake at at.
func armedAt(fake *clocktest.Fake, at time.Time) int {
	n := 0
	for _, deadline := range fake.Armed() {
		if deadline.Equal(at) {
			n++
		}
	}
	return n
}

func awaitGrantWatchTimers(t *testing.T, r *rig, due time.Time, all bool) {
	t.Helper()
	c := r.watchClock(t)
	testwait.UntilChanged(t, fmt.Sprintf("grant watches to be armed for %s (all: %t)", due, all), func() (map[watchKey]time.Time, bool, <-chan struct{}) {
		changed := c.timerChanges()
		w := r.proxy.carried
		w.mu.Lock()
		defer w.mu.Unlock()
		timers := make(map[watchKey]time.Time, len(w.watches))
		armed := 0
		for id, g := range w.watches {
			at := g.timer.(*grantWatchTimer).due
			timers[id] = at
			if at.Equal(due) {
				armed++
			}
		}
		if all {
			return timers, armed == len(timers), changed
		}
		return timers, armed > 0, changed
	})
}

func awaitWatchesArmed(t *testing.T, r *rig, due time.Time) {
	t.Helper()
	awaitGrantWatchTimers(t, r, due, true)
	for _, done := range r.watchClock(t).readsAt(due.Add(-watchInterval)) {
		testwait.Receive(t, "the watch's connection and hold reads to end", done)
	}
	// The values are read on a goroutine of their own, which has most often not ended yet here. Until would
	// then sleep for its pace, at each of the 900 steps of an hour-long row.
	again := make(chan struct{})
	close(again)
	testwait.UntilChanged(t, "the watch's reads of the values to end", func() (struct{}, bool, <-chan struct{}) {
		runtime.Gosched()
		return struct{}{}, !readingValues(r.proxy), again
	})
}

func readingsEnded(s *Server, start time.Time) bool {
	return len(s.clock.(*grantWatchClock).readsAt(start)) == 0 && !readingValues(s)
}

// readingValues is whether the watch reads the values of any grant now.
func readingValues(s *Server) bool {
	s.carried.mu.Lock()
	defer s.carried.mu.Unlock()
	for _, g := range s.carried.watches {
		if g.readingValues {
			return true
		}
	}
	return false
}

// readCounts is how many connection reads each placeholder has had so far.
func readCounts(watched *watchedGrants, placeholders ...string) map[string]int {
	counts := map[string]int{}
	for _, p := range placeholders {
		counts[p] = len(watched.readsOf(p))
	}
	return counts
}

func TestAWatchReadCompletesWithAnotherTimerAtItsDeadline(t *testing.T) {
	r, watched, registry := newCarriedRig(t, testRules())
	holdCalls(r)
	call := startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
	t.Cleanup(call.cancel)
	awaitCalls(t, registry, 1)
	testwait.Until(t, "the call to reach the service", func() (int, bool) {
		sent := len(r.requests())
		return sent, sent == 1
	})

	gate := watched.shut(t, "connection "+workerPlaceholder)
	r.proxy.DropName(workerName)
	reads := watched.valueReads(testGrantID)
	r.watchTick(t)
	testwait.Receive(t, "the watch's connection read to reach its gate", gate.arrived)
	fake := r.fake(t)
	start := fake.Now()
	other := fake.NewTimerAt(start.Add(watchReadBound))
	t.Cleanup(func() { other.Stop() })
	if readingsEnded(r.proxy, start) {
		t.Fatal("the watch's connection read is still at its gate")
	}

	gate.open()
	awaitWatchesArmed(t, r, start.Add(watchInterval))
	if got := watched.valueReads(testGrantID); got != reads+1 {
		t.Fatalf("the watch read the grant's values %d times after the reread; want once", got-reads)
	}
	if !fake.Now().Equal(start) || !other.Stop() {
		t.Fatal("the unrelated timer must still be armed when the watch read ends")
	}
}

// TestOneGrantsCarriedCallsShareOneRead: the carried calls of one grant share one read of the grant
// in each watch interval. The first call of a grant makes the grant's watch, armed one interval
// on; the next calls join it. A hundred calls on two grants have two watches, and an interval
// costs two connection reads, one of each grant, where a read for each call would cost a hundred.
// Each call is checked against its grant's one read for its own name: a name withheld from the
// grant ends that name's calls and leaves the grant's others. A read that did not happen ends no
// call and writes one ERROR line, not one for each call. A grant the read finds ended ends all of
// its calls and takes its values out of the pod. Ending one call leaves the others and the watch;
// ending the last takes the watch out, its timer and its count with it, and the next interval
// reads nothing. Beside the shared rig, two rows of their own: a read that is held holds up none of
// the later ones, and a read begun before its grant's values were made again takes nothing
// of the new generation.
//
// The control: proxy-carried-read-per-call, one watch for each call; the hundred calls cost a
// hundred reads at one interval, and the rows of the watch's count fail with it.
func TestOneGrantsCarriedCallsShareOneRead(t *testing.T) {
	r, watched, registry := newCarriedRig(t, twoNameRules(workerName, carriedBetaName))
	own := testConnection()
	own.Names = map[string]requests.AirlockGrantName{
		workerName:      {Slots: map[string]string{requests.SlotValue: workerPlaceholder}},
		carriedBetaName: {Slots: map[string]string{requests.SlotValue: carriedBetaPlaceholder}},
	}
	watched.setConnection(workerPlaceholder, own)
	watched.setValues(testGrantID, map[string]requests.AirlockSecret{
		workerName:      {Slots: map[string]string{requests.SlotValue: workerValue}},
		carriedBetaName: {Slots: map[string]string{requests.SlotValue: carriedBetaValue}},
	})
	r.addGrant(sharedPlaceholder, sharedGrantID, sharedEnrollment, workerName, sharedValue)
	holdCalls(r)
	fake := r.fake(t)
	start := fake.Now()
	ownClient, sharedClient := r.client(workerPlaceholder), r.client(sharedPlaceholder)
	served(t, r, sharedClient, sharedPlaceholder, "/v1/warm-shared")
	awaitCalls(t, registry, 0)
	var workerCalls, betaCalls, sharedCalls []*heldCall
	next := 0
	startOwn := func(n int) {
		for range n {
			workerCalls = append(workerCalls, startHeld(r, ownClient, heldPath(next), "Authorization", "Bearer "+workerPlaceholder))
			next++
		}
	}

	t.Run("the first call of a grant makes the grant's watch", func(t *testing.T) {
		startOwn(1)
		awaitCalls(t, registry, 1)
		wantGrants(t, r, registry, testGrantID)
		if n := armedAt(fake, start.Add(watchInterval)); n != 1 {
			t.Fatalf("%d timers are armed one interval on; want the grant's one watch", n)
		}
	})
	t.Run("a second call of the grant joins that watch", func(t *testing.T) {
		startOwn(1)
		awaitCalls(t, registry, 2)
		wantGrants(t, r, registry, testGrantID)
		if n := armedAt(fake, start.Add(watchInterval)); n != 1 || watchMembers(r.proxy, testGrantID) != 2 {
			t.Fatalf("%d timers are armed one interval on, for %d calls; want the one watch of the two calls' grant", n, watchMembers(r.proxy, testGrantID))
		}
	})
	t.Run("a hundred calls on two grants have one watch each", func(t *testing.T) {
		startOwn(23)
		for range 25 {
			betaCalls = append(betaCalls, startHeld(r, ownClient, heldPath(next), "X-Beta", "Token "+carriedBetaPlaceholder))
			next++
		}
		for range 50 {
			sharedCalls = append(sharedCalls, startHeld(r, sharedClient, heldPath(next), "Authorization", "Bearer "+sharedPlaceholder))
			next++
		}
		awaitCalls(t, registry, 100)
		wantGrants(t, r, registry, testGrantID, sharedGrantID)
		if n := armedAt(fake, start.Add(watchInterval)); n != 2 {
			t.Fatalf("%d timers are armed one interval on for a hundred calls on two grants; want two, one watch for each grant", n)
		}
		if own, shared := watchMembers(r.proxy, testGrantID), watchMembers(r.proxy, sharedGrantID); own != 50 || shared != 50 {
			t.Fatalf("the watches hold %d and %d calls; want 50 of each grant", own, shared)
		}
	})
	t.Run("an interval reads each grant once for all of its calls", func(t *testing.T) {
		before := readCounts(watched, workerPlaceholder, sharedPlaceholder)
		r.watchTick(t)
		awaitWatchesArmed(t, r, fake.Now().Add(watchInterval))
		after := readCounts(watched, workerPlaceholder, sharedPlaceholder)
		own, shared := after[workerPlaceholder]-before[workerPlaceholder], after[sharedPlaceholder]-before[sharedPlaceholder]
		if own+shared > 2 {
			t.Fatalf("[%s] a hundred carried calls on two grants cost %d connection reads at one interval; want at most 2, one for each grant", r.protocol, own+shared)
		}
		if own != 1 || shared != 1 {
			t.Fatalf("[%s] the interval read the rig's grant %d times and the second grant %d times; want each once", r.protocol, own, shared)
		}
		stillOpen(t, "while both grants carry their calls", slices.Concat(workerCalls, betaCalls, sharedCalls))
		if cuts := r.logs.cuts(); len(cuts) != 0 {
			t.Fatalf("the watch cut %d calls whose grants carry them: %v", len(cuts), cuts[0].fields)
		}
	})
	t.Run("each call is checked against that read for its own name", func(t *testing.T) {
		withheld := own
		withheld.Names = map[string]requests.AirlockGrantName{carriedBetaName: own.Names[carriedBetaName]}
		watched.setConnection(workerPlaceholder, withheld)
		before := readCounts(watched, workerPlaceholder, sharedPlaceholder)
		r.watchTick(t)
		endedWith(t, "the worker name's calls once it was withheld", workerCalls, http.StatusForbidden, codeNoBoundName, workerName+" is no longer a name of this grant")
		awaitCalls(t, registry, 75)
		wantGrants(t, r, registry, testGrantID, sharedGrantID)
		awaitWatchesArmed(t, r, fake.Now().Add(watchInterval))
		after := readCounts(watched, workerPlaceholder, sharedPlaceholder)
		if own, shared := after[workerPlaceholder]-before[workerPlaceholder], after[sharedPlaceholder]-before[sharedPlaceholder]; own != 1 || shared != 1 {
			t.Fatalf("the interval read the rig's grant %d times and the second grant %d times; want each once, whatever its calls' names", own, shared)
		}
		stillOpen(t, "the beta name's calls and the second grant's", slices.Concat(betaCalls, sharedCalls))
		cuts := r.logs.cuts()
		if len(cuts) != len(workerCalls) {
			t.Fatalf("the watch logged %d cuts; want one for each of the %d worker calls", len(cuts), len(workerCalls))
		}
		for _, line := range cuts {
			if line.fields["secret"] != workerName || line.fields["grant"] != testGrantID {
				t.Fatalf("the watch logged the cut %v; want only the worker name's calls of the rig's grant", line.fields)
			}
		}
	})
	t.Run("a read that did not happen leaves every call of its grant", func(t *testing.T) {
		watched.refuseConnection(sharedPlaceholder, databaseDown)
		failed := len(r.logs.lines(grantReadFailed))
		before := len(watched.readsOf(sharedPlaceholder))
		r.watchTick(t)
		awaitWatchesArmed(t, r, fake.Now().Add(watchInterval))
		if reads := len(watched.readsOf(sharedPlaceholder)) - before; reads != 1 {
			t.Fatalf("the interval read the second grant %d times; want once", reads)
		}
		if lines := len(r.logs.lines(grantReadFailed)) - failed; lines != 1 {
			t.Fatalf("the read that did not happen wrote %d %q lines; want one for the one read, not one for each of its 50 calls", lines, grantReadFailed)
		}
		stillOpen(t, "while the second grant's read did not happen", slices.Concat(betaCalls, sharedCalls))
		awaitCalls(t, registry, 75)
		watched.liveAgain(sharedPlaceholder)
	})
	t.Run("an ended grant ends its calls and takes its values out", func(t *testing.T) {
		entry := heldEntry(r.proxy, sharedGrantID)
		if entry == nil {
			t.Fatal("the pod holds no values of the second grant, whose calls it carries")
		}
		values := valueEntriesOf(t, registry)
		before := len(watched.readsOf(sharedPlaceholder))
		watched.endGrant(sharedPlaceholder, sharedGrantID)
		r.watchTick(t)
		endedWith(t, "the second grant's calls once it ended", sharedCalls, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error())
		awaitCalls(t, registry, 25)
		wantGrants(t, r, registry, testGrantID)
		if heldEntry(r.proxy, sharedGrantID) != nil || !cleared(entry) || valueEntriesOf(t, registry) != values-1 {
			t.Fatalf("the second grant's values are held after its watch read it ended (broker_airlock_value_entries %d, was %d); want them gone and cleared", valueEntriesOf(t, registry), values)
		}
		if reads := len(watched.readsOf(sharedPlaceholder)) - before; reads != 1 {
			t.Fatalf("the interval read the ended grant %d times; want once for its 50 calls", reads)
		}
		stillOpen(t, "the rig's grant's calls", betaCalls)
	})
	t.Run("ending one call leaves the others and their watch", func(t *testing.T) {
		betaCalls[0].cancel()
		awaitCalls(t, registry, 24)
		wantGrants(t, r, registry, testGrantID)
		before := len(watched.readsOf(workerPlaceholder))
		r.watchTick(t)
		awaitWatchesArmed(t, r, fake.Now().Add(watchInterval))
		if reads := len(watched.readsOf(workerPlaceholder)) - before; reads != 1 {
			t.Fatalf("the interval read the rig's grant %d times; want once for its 24 calls", reads)
		}
		stillOpen(t, "the beta name's other calls", betaCalls[1:])
	})
	t.Run("the last call's end takes the grant's watch out", func(t *testing.T) {
		due := fake.Now().Add(watchInterval)
		for _, c := range betaCalls[1:] {
			c.cancel()
		}
		awaitCalls(t, registry, 0)
		wantGrants(t, r, registry)
		if n := armedAt(fake, due); n != 0 {
			t.Fatalf("%d timers are armed at %s once the last call ended; want the watch's stopped", n, due)
		}
		before := readCounts(watched, workerPlaceholder, sharedPlaceholder)
		fake.Advance(watchInterval)
		if after := readCounts(watched, workerPlaceholder, sharedPlaceholder); !maps.Equal(after, before) {
			t.Fatalf("an interval with no call carried read the grants %v times; want %v, nothing read", after, before)
		}
	})

	t.Run("a read that is held holds up no later one", func(t *testing.T) {
		r, watched, registry := newCarriedRig(t, testRules())
		holdCalls(r)
		start := r.fake(t).Now()
		call := startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
		defer call.cancel()
		awaitCalls(t, registry, 1)
		from := len(watched.readsOf(workerPlaceholder))
		gate := watched.shut(t, "connection "+workerPlaceholder)
		r.watchTick(t)
		testwait.Receive(t, "the watch's read at the first interval to begin", gate.arrived)
		for _, moment := range []string{"second", "third"} {
			r.watchTick(t)
			awaitWatchesArmed(t, r, r.fake(t).Now().Add(watchInterval))
			stillOpen(t, "at the "+moment+" read, the first one held", []*heldCall{call})
		}
		want := []time.Time{start.Add(watchInterval), start.Add(2 * watchInterval), start.Add(3 * watchInterval)}
		if reads := watched.readsOf(workerPlaceholder)[from:]; !slices.EqualFunc(reads, want, time.Time.Equal) {
			t.Fatalf("the watch read the grant at %v; want %v: one read at each moment of the grid, whatever became of the held one", reads, want)
		}

		watched.endGrant(workerPlaceholder, testGrantID)
		r.watchTick(t)
		endedWith(t, "the call at the next read after the revocation, the first one still held", []*heldCall{call}, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error())
	})

	t.Run("a watch read begun before its grant's values were made again takes nothing of them", func(t *testing.T) {
		const (
			ender  = placeholder.Prefix + "enderenderenderenderenderender02"
			second = placeholder.Prefix + "secondsecondsecondsecondsecond03"
		)
		r, watched, registry := newCarriedRig(t, testRules())
		opened := testConnection()
		opened.Names = map[string]requests.AirlockGrantName{workerName: {Slots: map[string]string{requests.SlotValue: second}}}
		watched.setConnection(second, opened)
		holdCalls(r)
		call := startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
		defer call.cancel()
		awaitCalls(t, registry, 1)
		first := heldEntry(r.proxy, testGrantID)

		gate := watched.shut(t, "connection "+workerPlaceholder)
		r.watchTick(t)
		testwait.Receive(t, "the watch's read of the grant to begin", gate.arrived)
		watched.endGrant(ender, testGrantID)
		answer, body := connectWith(t, r, ender)
		refusedEnded(t, "a CONNECT whose read found the grant ended", answer, body, "1")
		if answer, body := r.get(r.client(second), "https://"+boundHost+"/v1/replacement", "Authorization", "Bearer "+second); answer.StatusCode != http.StatusOK {
			t.Fatalf("the request that makes the replacement = %d %q; want 200", answer.StatusCode, body)
		}
		replacement := heldEntry(r.proxy, testGrantID)
		if replacement == nil || replacement.gen <= first.gen {
			t.Fatalf("the grant's entry after the request is of generation %d; want a new one, after %d", cachedGeneration(r.proxy, testGrantID), first.gen)
		}

		watched.endGrant(workerPlaceholder, testGrantID)
		gate.open()
		endedWith(t, "the call whose watch read found the grant ended", []*heldCall{call}, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error())
		if heldEntry(r.proxy, testGrantID) != replacement || cleared(replacement) || valueEntriesOf(t, registry) != 1 {
			t.Fatalf("the replacement left with the watch read that began before it (broker_airlock_value_entries %d); want it held whole", valueEntriesOf(t, registry))
		}
	})
}

// TestTheCarriedGaugesCountCallsAndGrants: broker_airlock_carried_calls counts the calls the proxy
// carries, and broker_airlock_carried_grants the grants they depend on, apart. A call handled for
// another grant of its connection's enrollment depends on both grants and counts for each: alone it
// is one call and two grants. A second call of a grant it depends on adds a call and no grant; a
// call of another enrollment's grant adds one of each. Ending a call takes out its count and the
// count of each grant no other call depends on, and the last end leaves both at 0.
//
// The control: proxy-carried-read-per-call, one watch for each call; the grants count reads the
// calls count, and the row of the second call fails.
func TestTheCarriedGaugesCountCallsAndGrants(t *testing.T) {
	r, _, registry := newCarriedRig(t, enrollmentRules())
	r.addGrant(peerPlaceholder, peerGrantID, testEnrollID, peerName, peerValue)
	r.addGrant(foreignPlaceholder, foreignGrantID, foreignEnrollment, foreignName, foreignValue)
	holdCalls(r)
	own, foreign := r.client(workerPlaceholder), r.client(foreignPlaceholder)
	var handled, first, second, other *heldCall

	t.Run("no call carried", func(t *testing.T) {
		awaitCalls(t, registry, 0)
		wantGrants(t, r, registry)
	})
	t.Run("a call handled for another grant of its enrollment counts both grants", func(t *testing.T) {
		handled = startHeld(r, own, heldPath(0), "X-Second", "Token "+peerPlaceholder)
		awaitCalls(t, registry, 1)
		wantGrants(t, r, registry, testGrantID, peerGrantID)
	})
	t.Run("a call of the connection's own grant adds a call and no grant", func(t *testing.T) {
		first = startHeld(r, own, heldPath(1), "Authorization", "Bearer "+workerPlaceholder)
		awaitCalls(t, registry, 2)
		wantGrants(t, r, registry, testGrantID, peerGrantID)
	})
	t.Run("a second call of that grant adds a call and no grant", func(t *testing.T) {
		second = startHeld(r, own, heldPath(2), "Authorization", "Bearer "+workerPlaceholder)
		awaitCalls(t, registry, 3)
		wantGrants(t, r, registry, testGrantID, peerGrantID)
	})
	t.Run("a call of another enrollment's grant adds one of each", func(t *testing.T) {
		other = startHeld(r, foreign, heldPath(3), "X-Foreign", "Token "+foreignPlaceholder)
		awaitCalls(t, registry, 4)
		wantGrants(t, r, registry, testGrantID, peerGrantID, foreignGrantID)
	})
	t.Run("ending the handled call takes out the grant no other call depends on", func(t *testing.T) {
		handled.cancel()
		awaitCalls(t, registry, 3)
		wantGrants(t, r, registry, testGrantID, foreignGrantID)
	})
	t.Run("ending one of two calls of a grant keeps the grant", func(t *testing.T) {
		first.cancel()
		awaitCalls(t, registry, 2)
		wantGrants(t, r, registry, testGrantID, foreignGrantID)
	})
	t.Run("ending the last call of a grant takes the grant out", func(t *testing.T) {
		second.cancel()
		awaitCalls(t, registry, 1)
		wantGrants(t, r, registry, foreignGrantID)
	})
	t.Run("ending the last call leaves both at 0", func(t *testing.T) {
		other.cancel()
		awaitCalls(t, registry, 0)
		wantGrants(t, r, registry)
	})
}

// TestAHandledCallsTwoGrantDependenciesAreChecked: a call on one grant's connection handled for
// another live grant of the same enrollment, whose placeholder it carries, depends on both grants:
// it joins the watch of each, an interval reads each once, and the call is checked against both
// readings. A read of either that did not happen leaves it. A name the handled grant no longer
// holds ends it, and the end of either grant ends it, the handled grant's taking that grant's
// values out of the pod; a call of the connection's own grant beside it is held to that grant
// alone, and goes on while the other grant ends.
//
// The control: proxy-carry-reads-connection-grant-only, the call held to its connection's grant
// alone; it joins one watch, and the row of the two watches fails.
func TestAHandledCallsTwoGrantDependenciesAreChecked(t *testing.T) {
	r, watched, registry := newCarriedRig(t, enrollmentRules())
	r.addGrant(peerPlaceholder, peerGrantID, testEnrollID, peerName, peerValue)
	holdCalls(r)
	fake := r.fake(t)
	client := r.client(workerPlaceholder)
	next := 0
	startHandled := func() *heldCall {
		next++
		return startHeld(r, client, heldPath(next), "X-Second", "Token "+peerPlaceholder)
	}
	ownCall := startHeld(r, client, heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
	defer ownCall.cancel()
	var handled *heldCall
	tick := func(t *testing.T) {
		t.Helper()
		r.watchTick(t)
		awaitWatchesArmed(t, r, fake.Now().Add(watchInterval))
	}

	t.Run("the call joins the watch of each grant it depends on", func(t *testing.T) {
		start := fake.Now()
		handled = startHandled()
		awaitCalls(t, registry, 2)
		wantGrants(t, r, registry, testGrantID, peerGrantID)
		if own, peer := watchMembers(r.proxy, testGrantID), watchMembers(r.proxy, peerGrantID); own != 2 || peer != 1 {
			t.Fatalf("the connection's grant's watch holds %d calls and the handled grant's %d; want 2 and 1", own, peer)
		}
		if n := armedAt(fake, start.Add(watchInterval)); n != 2 {
			t.Fatalf("%d timers are armed one interval on; want two, one watch for each grant", n)
		}
	})
	t.Run("an interval reads each grant once", func(t *testing.T) {
		before := readCounts(watched, workerPlaceholder, peerPlaceholder)
		tick(t)
		after := readCounts(watched, workerPlaceholder, peerPlaceholder)
		if own, peer := after[workerPlaceholder]-before[workerPlaceholder], after[peerPlaceholder]-before[peerPlaceholder]; own != 1 || peer != 1 {
			t.Fatalf("the interval read the connection's grant %d times and the handled grant %d times; want each once", own, peer)
		}
		stillOpen(t, "while both grants carry them", []*heldCall{ownCall, handled})
	})
	t.Run("a read of either grant that did not happen leaves the call", func(t *testing.T) {
		for _, held := range []string{workerPlaceholder, peerPlaceholder} {
			watched.refuseConnection(held, databaseDown)
			tick(t)
			watched.liveAgain(held)
			stillOpen(t, "while a read of one of its grants did not happen", []*heldCall{ownCall, handled})
		}
	})
	t.Run("a name the handled grant no longer holds ends the call alone", func(t *testing.T) {
		withheld := watchedConnection(t, watched, peerPlaceholder)
		withheld.Names = map[string]requests.AirlockGrantName{"OTHER_TOKEN": {Slots: map[string]string{requests.SlotValue: placeholder.Prefix + "otherotherotherotherotherother02"}}}
		watched.setConnection(peerPlaceholder, withheld)
		r.watchTick(t)
		cut := endedWith(t, "the handled call once its name left its grant", []*heldCall{handled}, http.StatusForbidden, codeNoBoundName, peerName+" is no longer a name of this grant")
		if r.protocol == protocolHTTP1 && !cut[0].answer.Close {
			t.Fatal("the refusal of the cut HTTP/1.1 call keeps its connection open; want Connection: close, since the cut ended that connection's reads")
		}
		awaitCalls(t, registry, 1)
		wantGrants(t, r, registry, testGrantID)
		stillCarried(t, r, registry, "the call of the connection's own grant once the handled call was cut", testGrantID, []*heldCall{ownCall})
		if cuts := r.logs.cuts(); len(cuts) != 1 || cuts[0].fields["grant"] != peerGrantID || cuts[0].fields["secret"] != peerName {
			t.Fatalf("the watch logged the cuts %v; want one, of the handled grant's name", cuts)
		}
	})
	t.Run("the handled grant's end ends the call and takes that grant's values out", func(t *testing.T) {
		r.addGrant(peerPlaceholder, peerGrantID, testEnrollID, peerName, peerValue)
		handled = startHandled()
		awaitCalls(t, registry, 2)
		entry := heldEntry(r.proxy, peerGrantID)
		if entry == nil {
			t.Fatal("the pod holds no values of the handled grant, whose value the call carries")
		}
		watched.endGrant(peerPlaceholder, peerGrantID)
		r.watchTick(t)
		endedWith(t, "the handled call once its grant ended", []*heldCall{handled}, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error())
		awaitCalls(t, registry, 1)
		wantGrants(t, r, registry, testGrantID)
		if heldEntry(r.proxy, peerGrantID) != nil || !cleared(entry) {
			t.Fatal("the handled grant's values are held after its watch read it ended; want them gone and cleared")
		}
		stillCarried(t, r, registry, "the call of the connection's own grant once the handled grant ended", testGrantID, []*heldCall{ownCall})
	})
	t.Run("the connection's grant's end ends both calls", func(t *testing.T) {
		watched.liveAgain(peerPlaceholder)
		handled = startHandled()
		awaitCalls(t, registry, 2)
		entry := heldEntry(r.proxy, testGrantID)
		watched.endGrant(workerPlaceholder, testGrantID)
		r.watchTick(t)
		endedWith(t, "both calls once the connection's grant ended", []*heldCall{ownCall, handled}, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error())
		awaitCalls(t, registry, 0)
		wantGrants(t, r, registry)
		if entry == nil || heldEntry(r.proxy, testGrantID) != nil || !cleared(entry) {
			t.Fatal("the connection's grant's values are held after its watch read it ended; want them gone and cleared")
		}
	})
}

// joinedCall is a call on a connection whose password proves presented, handled for handled, that
// has joined the watch as serveBound joins one and that end ends, and the functions that make one
// reading of each of its two grants, whose end, with the calls it refused cut, they wait for.
func joinedCall(t *testing.T, s *Server, presented, handled requests.AirlockConnection, chosen pair, password, handledBy string, end func(*cutCall)) (call *carriedCall, readPresented, readHandled func()) {
	t.Helper()
	now := s.clock.Now()
	info := connInfo{password: password, grant: handled, handledBy: handledBy}
	call = s.watchCarried(presented, admission{now, now, now}, info, httptest.NewRequest(http.MethodGet, "https://"+boundHost+"/", nil), chosen, "", cutMessage, end)
	t.Cleanup(func() { s.leaveCarried(call) })
	read := func(g *grantWatch) func() {
		return func() {
			t.Helper()
			s.readWatched(t.Context(), t.Context(), g, s.carried.begin(s.clock.Now()), holdSubject{})
			testwait.Until(t, "the reading of the values to end", func() (struct{}, bool) {
				s.carried.mu.Lock()
				defer s.carried.mu.Unlock()
				return struct{}{}, !g.readingValues
			})
		}
	}
	return call, read(call.presented), read(call.handled)
}

// whyEnded is what the watch has ended call with, nil while it has not.
func whyEnded(s *Server, call *carriedCall) *cutCall {
	s.carried.mu.Lock()
	defer s.carried.mu.Unlock()
	return call.why
}

func TestAFailedGrantReadingCannotHideTheOtherGrantsRefusal(t *testing.T) {
	chosen := pair{name: peerName, slot: requests.SlotValue}
	joined := func(t *testing.T) (s *Server, watched *watchedGrants, call *carriedCall, readPresented, readHandled func()) {
		t.Helper()
		r, watched, _ := newCarriedRig(t, enrollmentRules())
		r.addGrant(peerPlaceholder, peerGrantID, testEnrollID, peerName, peerValue)
		call, readPresented, readHandled = joinedCall(t, r.proxy, watchedConnection(t, watched, workerPlaceholder),
			watchedConnection(t, watched, peerPlaceholder), chosen, workerPlaceholder, peerPlaceholder, func(*cutCall) {})
		return r.proxy, watched, call, readPresented, readHandled
	}
	for _, failed := range []string{workerPlaceholder, peerPlaceholder} {
		t.Run(failed, func(t *testing.T) {
			s, watched, call, readPresented, readHandled := joined(t)
			watched.refuseConnection(failed, databaseDown)
			readPresented()
			readHandled()
			if cut := whyEnded(s, call); cut != nil {
				t.Fatalf("a failed read beside a live grant ended the call: %+v", cut)
			}

			if failed == peerPlaceholder {
				watched.endGrant(workerPlaceholder, testGrantID)
				readPresented()
			} else {
				watched.endGrant(peerPlaceholder, peerGrantID)
				readHandled()
			}
			cut := whyEnded(s, call)
			if cut == nil || cut.status != http.StatusProxyAuthRequired || cut.code != codeGrantNotLive {
				t.Fatalf("the read proving revocation beside a failed read decided %+v; want 407 %s at that read", cut, codeGrantNotLive)
			}
		})
	}
	t.Run("a withdrawn handled name", func(t *testing.T) {
		s, watched, call, readPresented, readHandled := joined(t)
		readPresented()
		readHandled()
		if cut := whyEnded(s, call); cut != nil {
			t.Fatalf("live grants keeping the chosen name ended the call: %+v", cut)
		}

		watched.refuseConnection(workerPlaceholder, databaseDown)
		readPresented()
		if cut := whyEnded(s, call); cut != nil {
			t.Fatalf("a failed presented read with the handled name kept ended the call: %+v", cut)
		}

		withheld := watchedConnection(t, watched, peerPlaceholder)
		withheld.Names = maps.Clone(withheld.Names)
		delete(withheld.Names, chosen.name)
		watched.setConnection(peerPlaceholder, withheld)
		readHandled()
		cut := whyEnded(s, call)
		if cut == nil || cut.status != http.StatusForbidden || cut.code != codeNoBoundName {
			t.Fatalf("the handled read withdrawing the chosen name beside a failed presented read decided %+v; want 403 %s at that read", cut, codeNoBoundName)
		}
	})
}

// watchedConnection is what the fake answers for placeholder now.
func watchedConnection(t *testing.T, watched *watchedGrants, placeholder string) requests.AirlockConnection {
	t.Helper()
	watched.mu.Lock()
	defer watched.mu.Unlock()
	conn, ok := watched.connections[placeholder]
	if !ok {
		t.Fatalf("the fake opens no grant with placeholder %s", placeholder)
	}
	return conn
}

// TestARevokedPlaceholderIsRefusedAtTheNextRequest: a request reads its grant for itself, so a
// revoked grant's placeholder is refused 407 at its next request, with the proxy's clock not moved
// at all, though the watch of the grant's carried calls last read the grant live; the request's
// own read takes the grant's values out, and its 407 says so. The carried call is ended at the
// watch's next read. A watch read that did not happen is no answer for a request either: the next
// request reads the grant again, and is answered by that read, refused while it does not happen
// and served once it does.
func TestARevokedPlaceholderIsRefusedAtTheNextRequest(t *testing.T) {
	opened := func(t *testing.T) (*rig, *watchedGrants, *heldCall, *http.Client) {
		t.Helper()
		r, watched, registry := newCarriedRig(t, testRules())
		holdCalls(r)
		call := startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
		t.Cleanup(call.cancel)
		awaitCalls(t, registry, 1)
		r.watchTick(t)
		awaitWatchesArmed(t, r, r.fake(t).Now().Add(watchInterval))
		open := r.client(workerPlaceholder)
		if answer, body, _ := onConnection(t, open, "/v1/first", workerPlaceholder); answer.StatusCode != http.StatusOK {
			t.Fatalf("the first request on the open connection = %d %q; want 200", answer.StatusCode, body)
		}
		return r, watched, call, open
	}

	t.Run("a revoked grant's next request is refused at once", func(t *testing.T) {
		r, watched, call, open := opened(t)
		fake := r.fake(t)
		at := fake.Now()
		reads := len(watched.readsOf(workerPlaceholder))
		watched.endGrant(workerPlaceholder, testGrantID)
		answer, body, reused := onConnection(t, open, "/v1/next", workerPlaceholder)
		if !reused {
			t.Fatal("the request after the revocation opened a new connection; want it on the open one")
		}
		refusedEnded(t, "the next request after the revocation", answer, body, "1")
		if got := len(watched.readsOf(workerPlaceholder)) - reads; got != 1 {
			t.Fatalf("the request after the revocation made %d connection reads; want its own one", got)
		}
		if !fake.Now().Equal(at) {
			t.Fatalf("the proxy's clock moved from %s to %s; the row moves none", at, fake.Now())
		}
		answer, body = connectWith(t, r, workerPlaceholder)
		refusedEnded(t, "a CONNECT after the revocation", answer, body, "")
		stillOpen(t, "the carried call before the watch's next read", []*heldCall{call})
		r.watchTick(t)
		endedWith(t, "the carried call at the watch's next read", []*heldCall{call}, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error())
	})
	t.Run("a watch read that did not happen is no answer for a request", func(t *testing.T) {
		r, watched, call, open := opened(t)
		watched.refuseConnection(workerPlaceholder, databaseDown)
		r.watchTick(t)
		awaitWatchesArmed(t, r, r.fake(t).Now().Add(watchInterval))
		stillOpen(t, "the carried call while its grant's read does not happen", []*heldCall{call})
		reads := len(watched.readsOf(workerPlaceholder))
		answer, body, reused := onConnection(t, open, "/v1/during", workerPlaceholder)
		if !reused || answer.StatusCode != http.StatusServiceUnavailable || answer.Header.Get(codeHeader) != codeGrantUnreadable {
			t.Fatalf("a request while its grant's read does not happen = %d %s %q, on the open connection %v; want its own 503 %s", answer.StatusCode, answer.Header.Get(codeHeader), body, reused, codeGrantUnreadable)
		}
		watched.liveAgain(workerPlaceholder)
		answer, body, reused = onConnection(t, open, "/v1/after", workerPlaceholder)
		if !reused || answer.StatusCode != http.StatusOK {
			t.Fatalf("a request once its grant reads again = %d %q, on the open connection %v; want the service's 200", answer.StatusCode, body, reused)
		}
		if got := len(watched.readsOf(workerPlaceholder)) - reads; got != 2 {
			t.Fatalf("the two requests made %d connection reads; want one each, their own", got)
		}
	})
}

// socketPath is the path the stand-in service answers a WebSocket upgrade at (socketStand).
const socketPath = "/v1/socket"

// socketStand is the service behind the bound host for the WebSocket rows: a real RFC 6455
// server, gorilla/websocket's Upgrader, at socketPath, which reads each message the command sends
// and answers it with one of its own of the same type. It keeps the headers the upgrade reached it
// with, each message it read, and every byte it read off its socket after the handshake: the
// frames the command sent, as the service received them. ended receives the error its last read
// ended with.
type socketStand struct {
	mu       sync.Mutex
	upgrade  http.Header
	messages []string
	frames   []byte
	ended    chan error
}

// newSocketStand installs a socketStand as the rig's service.
func newSocketStand(r *rig) *socketStand {
	stand := &socketStand{ended: make(chan error, 1)}
	r.answerWith(stand.Answer)
	return stand
}

// Answer is proxyrulestest.Answer. The Upgrader is given a read buffer of its own, so it reads
// through the socket the stand keeps the bytes of (tappedConn) rather than through the server's own
// buffered reader.
func (s *socketStand) Answer(w http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
	if seen.Path != socketPath {
		return false
	}
	s.mu.Lock()
	s.upgrade = seen.Header.Clone()
	s.mu.Unlock()
	upgrader := websocket.Upgrader{ReadBufferSize: 1024, WriteBufferSize: 1024}
	conn, err := upgrader.Upgrade(tappedWriter{ResponseWriter: w, stand: s}, request, nil)
	if err != nil {
		s.ended <- err
		return true
	}
	defer conn.Close()
	for {
		kind, message, err := conn.ReadMessage()
		if err != nil {
			s.ended <- err
			return true
		}
		s.mu.Lock()
		s.messages = append(s.messages, string(message))
		s.mu.Unlock()
		if err := conn.WriteMessage(kind, append([]byte("the service read "), message...)); err != nil {
			s.ended <- err
			return true
		}
	}
}

// read is every message the service has read, as a copy of its own.
func (s *socketStand) read() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.messages)
}

// masks is whether each whole frame the service read off its socket carried RFC 6455's mask bit,
// in order, read from the frames' own bytes.
func (s *socketStand) masks() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return frameMasks(s.frames)
}

// frameMasks walks b as RFC 6455 frames (section 5.2) and reports the MASK bit of each whole one:
// the second byte's high bit, then a 7-bit length, or 126 and a 16-bit one, or 127 and a 64-bit
// one, then the 4-byte masking key where the bit is set, then the payload.
func frameMasks(b []byte) []bool {
	var masks []bool
	for len(b) >= 2 {
		masked := b[1]&0x80 != 0
		length, head := uint64(b[1]&0x7f), uint64(2)
		switch length {
		case 126:
			if len(b) < 4 {
				return masks
			}
			length, head = uint64(binary.BigEndian.Uint16(b[2:4])), 4
		case 127:
			if len(b) < 10 {
				return masks
			}
			length, head = binary.BigEndian.Uint64(b[2:10]), 10
		}
		if masked {
			head += 4
		}
		if uint64(len(b)) < head || uint64(len(b))-head < length {
			return masks
		}
		masks = append(masks, masked)
		b = b[head+length:]
	}
	return masks
}

// tappedWriter is the service's ResponseWriter with a Hijack that hands the Upgrader a tappedConn,
// so the stand keeps every byte the service reads off the socket after the handshake.
type tappedWriter struct {
	http.ResponseWriter
	stand *socketStand
}

func (w tappedWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buffered, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	return tappedConn{Conn: conn, stand: w.stand}, buffered, nil
}

// tappedConn is the service's socket, keeping every byte read off it.
type tappedConn struct {
	net.Conn
	stand *socketStand
}

func (c tappedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.stand.mu.Lock()
	c.stand.frames = append(c.stand.frames, b[:n]...)
	c.stand.mu.Unlock()
	return n, err
}

// dialSocket opens a WebSocket to the bound host's socketPath through the rig's proxy as a command
// does: gorilla/websocket's Dialer, with the proxy as its HTTPS proxy and holder as the proxy
// password, trusting the proxy's authority, and holder's placeholder in the upgrade's
// Authorization. The Dialer checks the 101 and its Sec-WebSocket-Accept, and masks every frame it
// sends.
func dialSocket(t *testing.T, r *rig, holder string) (*websocket.Conn, *http.Response) {
	t.Helper()
	dialer := websocket.Dialer{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", User: url.UserPassword("agent", holder), Host: r.addr}),
		TLSClientConfig: &tls.Config{RootCAs: r.trust},
	}
	conn, upgraded, err := dialer.DialContext(testwait.Context(t), "wss://"+boundHost+socketPath, http.Header{"Authorization": {"Bearer " + holder}})
	if err != nil {
		status := 0
		if upgraded != nil {
			status = upgraded.StatusCode
		}
		t.Fatalf("the WebSocket through the proxy: %v (answered %d)", err, status)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, upgraded
}

// exchange sends one message of kind on conn and reads the service's answer to it.
func exchange(t *testing.T, conn *websocket.Conn, kind int, message string) {
	t.Helper()
	if err := conn.SetReadDeadline(readDeadline(t)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	if err := conn.WriteMessage(kind, []byte(message)); err != nil {
		t.Fatalf("send %q on the WebSocket: %v", message, err)
	}
	gotKind, got, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read the service's answer to %q: %v", message, err)
	}
	if want := "the service read " + message; gotKind != kind || string(got) != want {
		t.Fatalf("the service answered a message of type %d, %q; want type %d, %q", gotKind, got, kind, want)
	}
}

// carriedCloseBound is how long an open call may run after its grant's revocation commits, and
// carriedReadBudget the part of it that the watch read after the revocation, its hold check, any
// values it reads and the cut may take from that read's start: the connection read and the hold's
// answer three seconds, and the close one. So that read must begin within carriedCloseBound less
// carriedReadBudget of the revocation, six seconds, whatever moment of the interval the revocation
// commits at.
const (
	carriedCloseBound = 10 * time.Second
	carriedReadBudget = 4 * time.Second
)

// revokedAfterRead is how long after a watch read the WebSocket row revokes the grant: just after
// the read, the worst case, since the next read is then nearly a whole interval away.
const revokedAfterRead = 300 * time.Millisecond

// TestARevokedGrantsOpenWebSocketEndsWithinTenSeconds: a real RFC 6455 WebSocket through the
// airlock, gorilla/websocket at both ends. Its handshake is swapped and carried: the service reads
// the real value in the upgrade's Authorization and answers 101 with the Sec-WebSocket-Accept the
// command's Dialer checks. Text and binary messages cross both ways; every frame the command sent
// reached the service masked, read off the service's own socket, and the service's frames reached
// the command unmasked, which the Dialer's reader refuses otherwise. A close the command sends is
// carried to the service and answered, and the call then leaves the watch. A grant revoked just
// after a watch read that found it live ends its open WebSocket at the watch's next read, with the
// proxy's clock moved no further than that read: four seconds at most after the revocation, so six
// of the ten seconds are left for the read and the cut. The command's read ends with no close
// frame, the service's ends too, the close's line names the grant's end, and the grant's values
// leave the pod.
func TestARevokedGrantsOpenWebSocketEndsWithinTenSeconds(t *testing.T) {
	t.Run("the handshake, masked frames both ways and the close cross the airlock", func(t *testing.T) {
		r, _, registry := newCarriedRig(t, testRules())
		stand := newSocketStand(r)
		conn, upgraded := dialSocket(t, r, workerPlaceholder)
		if upgraded.StatusCode != http.StatusSwitchingProtocols || upgraded.Header.Get(forwardedHeader) != "true" {
			t.Fatalf("the upgrade was answered %d, %s %q; want the service's 101", upgraded.StatusCode, forwardedHeader, upgraded.Header.Get(forwardedHeader))
		}
		stand.mu.Lock()
		upgrade := stand.upgrade
		stand.mu.Unlock()
		if got := upgrade.Get("Authorization"); got != "Bearer "+workerValue {
			t.Fatalf("the service's upgrade carried Authorization %q; want the real value swapped in", got)
		}
		if upgrade.Get("Sec-Websocket-Key") == "" || !strings.EqualFold(upgrade.Get("Upgrade"), "websocket") {
			t.Fatalf("the service's upgrade carried %v; want a WebSocket handshake", upgrade)
		}
		exchange(t, conn, websocket.TextMessage, "a text message from the command")
		exchange(t, conn, websocket.BinaryMessage, "a binary message from the command")
		awaitCalls(t, registry, 1)
		wantGrants(t, r, registry, testGrantID)

		if err := conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "done")); err != nil {
			t.Fatalf("send the close: %v", err)
		}
		if _, _, err := conn.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
			t.Fatalf("the command read %v after its close; want the service's close answering it", err)
		}
		if err := testwait.Receive(t, "the service's read to end at the command's close", stand.ended); !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
			t.Fatalf("the service's read ended with %v; want the command's close", err)
		}
		if masks := stand.masks(); len(masks) != 3 || slices.Contains(masks, false) {
			t.Fatalf("the service read frames masked %v; want three, the two messages and the close, each masked", masks)
		}
		_ = conn.Close()
		awaitCalls(t, registry, 0)
		wantGrants(t, r, registry)
	})
	t.Run("a grant revoked just after a watch read has its WebSocket ended at the next read", func(t *testing.T) {
		r, watched, registry := newCarriedRig(t, testRules())
		stand := newSocketStand(r)
		fake := r.fake(t)
		first := fake.Now().Add(watchInterval)
		conn, _ := dialSocket(t, r, workerPlaceholder)
		exchange(t, conn, websocket.TextMessage, "a message while the grant carries the socket")
		awaitCalls(t, registry, 1)
		fake.AwaitArmedAt(t, "the watch of the WebSocket's grant", first)
		entry := heldEntry(r.proxy, testGrantID)

		reads := len(watched.readsOf(workerPlaceholder))
		fake.Set(first)
		next := first.Add(watchInterval)
		awaitWatchesArmed(t, r, next)
		if got := watched.readsOf(workerPlaceholder)[reads:]; len(got) != 1 || !got[0].Equal(first) {
			t.Fatalf("the watch read the grant at %v; want once, at %v", got, first)
		}
		exchange(t, conn, websocket.TextMessage, "a message after the watch's first read")

		fake.Advance(revokedAfterRead)
		revoked := fake.Now()
		watched.endGrant(workerPlaceholder, testGrantID)
		fake.Set(next)
		if err := conn.SetReadDeadline(readDeadline(t)); err != nil {
			t.Fatalf("set the read deadline: %v", err)
		}
		_, _, err := conn.ReadMessage()
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			t.Fatalf("the WebSocket was not ended at the watch's read after the revocation: %v", err)
		}
		if err == nil || websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
			t.Fatalf("the command's read ended with %v; want the socket ended by the proxy, with no close frame", err)
		}
		if took := fake.Now().Sub(revoked); took > carriedCloseBound-carriedReadBudget {
			t.Fatalf("the WebSocket ended %s after the revocation on the proxy's clock, at the watch's next read; want %s at most, so that %s of the %s bound are left for that read and the cut",
				took, carriedCloseBound-carriedReadBudget, carriedReadBudget, carriedCloseBound)
		}
		ended := testwait.Receive(t, "the service's read to end once the proxy ended the socket", stand.ended)
		if websocket.IsCloseError(ended, websocket.CloseNormalClosure) {
			t.Fatalf("the service's read ended with %v; want the socket ended under it, not a close from the command", ended)
		}
		if got := stand.read(); !slices.Equal(got, []string{"a message while the grant carries the socket", "a message after the watch's first read"}) {
			t.Fatalf("the service read %q; want the two messages from before the revocation", got)
		}
		joins := r.logs.joins()
		if len(joins) != 1 || joins[0].fields["reason"] != requests.ErrGrantNotLive.Error() ||
			joins[0].fields["status"] != int64(http.StatusProxyAuthRequired) || joins[0].fields["grant"] != testGrantID {
			t.Fatalf("the proxy logged %v for the close; want one line naming the grant's end, 407", joins)
		}
		if entry == nil || heldEntry(r.proxy, testGrantID) != nil || !cleared(entry) {
			t.Fatal("the grant's values are held after its watch read found it ended; want them gone and cleared")
		}
		awaitCalls(t, registry, 0)
		wantGrants(t, r, registry)
	})
}

// TestAnEndedGrantsCallEndsAsAReadOfItAnswers: a grant is revoked just after a read of its watch found it
// live. Its open call ends as the first read that finds the end answers, including a slow reading
// that answers before the watch's read deadline. A failed database read leaves a call open until
// the next reading answers. Until its end the call carries every message in order, and after it none. The
// open call of another grant, whose reads are as slow or fail as well, goes on. Each interval costs one
// read of each grant.
//
// Controls: proxy-watch-interval-raised and proxy-failed-watch-read-ends-calls.
func TestAnEndedGrantsCallEndsAsAReadOfItAnswers(t *testing.T) {
	for _, row := range []struct {
		name string
		// fails is how many reads after the revocation the database fails, and takes how long the read
		// after them takes to answer.
		fails int
		takes time.Duration
	}{
		{"the read takes a second and a half", 0, 1500 * time.Millisecond},
		{"the read answers near its deadline", 0, watchReadBound - 100*time.Millisecond},
		{"one read fails, and the next answers", 1, 0},
		{"two reads fail, and the next is slow", 2, watchReadBound - 100*time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, watched, registry := newCarriedRig(t, testRules())
			r.addGrant(sharedPlaceholder, sharedGrantID, sharedEnrollment, workerName, sharedValue)
			stand := newSocketStand(r)
			ending, _ := dialSocket(t, r, workerPlaceholder)
			staying, _ := dialSocket(t, r, sharedPlaceholder)
			var sent []string
			both := func(message string) {
				t.Helper()
				for conn, of := range map[*websocket.Conn]string{ending: "ending: ", staying: "staying: "} {
					exchange(t, conn, websocket.TextMessage, of+message)
					sent = append(sent, of+message)
				}
			}
			both("while both grants live")
			awaitCalls(t, registry, 2)
			fake := r.fake(t)
			r.watchTick(t)
			next := fake.Now().Add(watchInterval)
			awaitWatchesArmed(t, r, next)

			fake.Advance(time.Millisecond)
			ended := fake.Now()
			before := readCounts(watched, workerPlaceholder, sharedPlaceholder)
			for range row.fails {
				watched.refuseConnection(workerPlaceholder, databaseDown)
				watched.refuseConnection(sharedPlaceholder, databaseDown)
				fake.Set(next)
				next = next.Add(watchInterval)
				awaitWatchesArmed(t, r, next)
				both(fmt.Sprintf("after the failed read %s after the revocation", fake.Now().Sub(ended)))
			}
			watched.liveAgain(sharedPlaceholder)
			watched.endGrant(workerPlaceholder, testGrantID)

			answer := watched.stallReads()
			t.Cleanup(answer)
			fake.Set(next)
			want := map[string]int{workerPlaceholder: before[workerPlaceholder] + row.fails + 1, sharedPlaceholder: before[sharedPlaceholder] + row.fails + 1}
			testwait.Until(t, "the read of each grant to begin", func() (map[string]int, bool) {
				counts := readCounts(watched, workerPlaceholder, sharedPlaceholder)
				return counts, maps.Equal(counts, want)
			})
			answered := next.Add(row.takes)
			fake.Set(answered)
			both("while the read runs")
			answer()
			socketEnds(t, ending, stand)
			if now := fake.Now(); !now.Equal(answered) {
				t.Errorf("the call ended at %s; want it ended as the read answered, at %s", now, answered)
			}
			if took := fake.Now().Sub(ended); row.fails == 0 && row.takes <= carriedReadBudget && took > carriedCloseBound {
				t.Errorf("the call ended %s after its grant did; want %s at most", took, carriedCloseBound)
			}
			exchange(t, staying, websocket.TextMessage, "staying: after the other call's end")
			sent = append(sent, "staying: after the other call's end")
			if read := stand.read(); !slices.Equal(read, sent) {
				t.Errorf("the service read %q; want %q, and nothing the ended call sent after its end", read, sent)
			}
			if counts := readCounts(watched, workerPlaceholder, sharedPlaceholder); !maps.Equal(counts, want) {
				t.Errorf("the grants were read %v times in all; want %v, once each in each interval", counts, want)
			}
			if joins := r.logs.joins(); len(joins) != 1 || joins[0].fields["grant"] != testGrantID || joins[0].fields["reason"] != requests.ErrGrantNotLive.Error() {
				t.Errorf("the proxy logged %v for the ends; want one line, of %s, whose grant ended", joins, testGrantID)
			}
			awaitCalls(t, registry, 1)
		})
	}
}

// TestALateReadThatFindsTheGrantEndedIsNotDropped: a read of a grant's watch is slow, in its read of the
// grant or in the values after it, and a switch has the grant read once more meanwhile, which finds it
// live. The grant ends, and the slow read finds that. The call ends as it answers, though the other read
// began later and has decided it.
//
// Control: proxy-late-revocation-dropped.
func TestALateReadThatFindsTheGrantEndedIsNotDropped(t *testing.T) {
	for _, slowIn := range []string{"connection " + workerPlaceholder, "values " + testGrantID} {
		t.Run(slowIn, func(t *testing.T) {
			r, watched, registry := newCarriedRig(t, testRules())
			stand := newSocketStand(r)
			conn, _ := dialSocket(t, r, workerPlaceholder)
			exchange(t, conn, websocket.TextMessage, "while the grant lives")
			awaitCalls(t, registry, 1)
			r.proxy.DropName(workerName)
			slow := watched.shut(t, slowIn)
			r.watchTick(t)
			testwait.Receive(t, "the watch's slow read to begin", slow.arrived)
			at := r.fake(t).Now()
			awaitSwitchWindow(t, r.proxy, 1, at)
			watched.activate(rulesOn(boundHost, keptHost))
			awaitHeldUnder(t, r.proxy, 2, 1)
			exchange(t, conn, websocket.TextMessage, "after the switch")
			watched.endGrant(workerPlaceholder, testGrantID)
			watched.refuseRelease(requests.ErrGrantNotLive)
			slow.open()
			socketEnds(t, conn, stand)
			if now := r.fake(t).Now(); !now.Equal(at) {
				t.Errorf("the clock moved from %s to %s; the row moves none", at, now)
			}
			if joins := r.logs.joins(); len(joins) != 1 || joins[0].fields["reason"] != requests.ErrGrantNotLive.Error() {
				t.Errorf("the proxy logged %v for the end; want one line, the grant's end", joins)
			}
			awaitCalls(t, registry, 0)
		})
	}
}

// TestACallIsHeldToAReadThatBeganBeforeItJoined: a request reads its grant and waits for its value, and
// the watch of an open call of the same grant reads the grant meanwhile. What that read finds ends the
// new call too, as the read answers: no other read is made before the next interval, and that can end past
// the bound.
//
// Control: proxy-read-in-flight-skips-new-calls.
func TestACallIsHeldToAReadThatBeganBeforeItJoined(t *testing.T) {
	for _, row := range []struct {
		name string
		// withheld takes the call's name out of the grant, and ends the grant otherwise.
		withheld bool
		status   int
		code     string
		reason   string
	}{
		{"the grant ended", false, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error()},
		{"the name was withheld", true, http.StatusForbidden, codeNoBoundName, workerName + " is no longer a name of this grant"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, watched, registry := newCarriedRig(t, twoNameRules(workerName, carriedBetaName))
			own := testConnection()
			own.Names = map[string]requests.AirlockGrantName{
				workerName:      {Slots: map[string]string{requests.SlotValue: workerPlaceholder}},
				carriedBetaName: {Slots: map[string]string{requests.SlotValue: carriedBetaPlaceholder}},
			}
			watched.setConnection(workerPlaceholder, own)
			watched.setValues(testGrantID, map[string]requests.AirlockSecret{
				workerName:      {Slots: map[string]string{requests.SlotValue: workerValue}},
				carriedBetaName: {Slots: map[string]string{requests.SlotValue: carriedBetaValue}},
			})
			holdCalls(r)
			fake, client := r.fake(t), r.client(workerPlaceholder)
			first := fake.Now().Add(watchInterval)
			open := startHeld(r, client, heldPath(0), "X-Beta", "Token "+carriedBetaPlaceholder)
			defer open.cancel()
			awaitCalls(t, registry, 1)
			awaitWatchesArmed(t, r, first)

			fake.Advance(watchInterval / 2)
			r.proxy.DropName(workerName)
			values := watched.shut(t, "values "+testGrantID)
			joining := startHeld(r, client, heldPath(1), "Authorization", "Bearer "+workerPlaceholder)
			defer joining.cancel()
			testwait.Receive(t, "the new call's read of its value to begin", values.arrived)
			read := watched.shut(t, "connection "+workerPlaceholder)
			fake.Set(first)
			testwait.Receive(t, "the watch's read of the grant to begin", read.arrived)

			if row.withheld {
				withheld := own
				withheld.Names = map[string]requests.AirlockGrantName{carriedBetaName: own.Names[carriedBetaName]}
				watched.setConnection(workerPlaceholder, withheld)
			} else {
				watched.endGrant(workerPlaceholder, testGrantID)
			}
			values.open()
			awaitCalls(t, registry, 2)
			read.open()
			endedWith(t, "the call that joined after the read began", []*heldCall{joining}, row.status, row.code, row.reason)
			if now := fake.Now(); !now.Equal(first) {
				t.Errorf("the call ended at %s; want it ended by the read of %s", now, first)
			}
			if row.withheld {
				stillOpen(t, "the call of the name the grant keeps", []*heldCall{open})
				return
			}
			endedWith(t, "the call the watch was made for", []*heldCall{open}, row.status, row.code, row.reason)
		})
	}
}

// TestACallIsHeldToAReadThatAnsweredBeforeItJoined: a request reads its grant and waits for its value, and
// a read of the grant's watch begins and ends meanwhile, which finds the request's name withheld. The call
// ends as it joins, and not at the next interval's read. The watch is there for a call handled for another
// grant of the connection, so its read asks for no value and nothing of it is left to publish.
//
// Control: proxy-late-join-unchecked.
func TestACallIsHeldToAReadThatAnsweredBeforeItJoined(t *testing.T) {
	r, watched, registry := newCarriedRig(t, enrollmentRules())
	r.addGrant(peerPlaceholder, peerGrantID, testEnrollID, peerName, peerValue)
	own := testConnection()
	own.Names = map[string]requests.AirlockGrantName{
		workerName:  {Slots: map[string]string{requests.SlotValue: workerPlaceholder}},
		foreignName: {Slots: map[string]string{requests.SlotValue: foreignPlaceholder}},
	}
	watched.setConnection(workerPlaceholder, own)
	holdCalls(r)
	fake, client := r.fake(t), r.client(workerPlaceholder)
	first := fake.Now().Add(watchInterval)
	open := startHeld(r, client, heldPath(0), "X-Second", "Token "+peerPlaceholder)
	defer open.cancel()
	awaitCalls(t, registry, 1)
	awaitWatchesArmed(t, r, first)

	fake.Advance(watchInterval / 2)
	values := watched.shut(t, "values "+testGrantID)
	joining := startHeld(r, client, heldPath(1), "Authorization", "Bearer "+workerPlaceholder)
	defer joining.cancel()
	testwait.Receive(t, "the new call's read of its value to begin", values.arrived)
	withheld := own
	withheld.Names = maps.Clone(own.Names)
	delete(withheld.Names, workerName)
	watched.setConnection(workerPlaceholder, withheld)
	fake.Set(first)
	testwait.Until(t, "the watch's whole read of the grant to be published", func() (bool, bool) {
		r.proxy.carried.mu.Lock()
		defer r.proxy.carried.mu.Unlock()
		published := watchOf(r.proxy.carried, testGrantID).connection != nil
		return published, published
	})
	values.open()
	endedWith(t, "the call that joined after the read", []*heldCall{joining}, http.StatusForbidden, codeNoBoundName, workerName+" is no longer a name of this grant")
	if now := fake.Now(); !now.Equal(first) {
		t.Errorf("the call ended at %s; want it ended by the read of %s", now, first)
	}
	stillOpen(t, "the call of the other grant", []*heldCall{open})
}

// TestWhatLastsOfAReadForACallThatJoinedLater: a read that began before a call joined, though after its
// request's own read, ends the call by what nothing takes back, and by nothing else: its request has
// asked for the hold, the release and the value itself since. A refusal for now has the code of a grant's
// end, and is none. A call handled for another grant of its connection is held to the connection's grant
// by its end alone.
//
// Control: proxy-refusal-for-now-lasts.
func TestWhatLastsOfAReadForACallThatJoinedLater(t *testing.T) {
	forNow := fmt.Errorf("%w: %s's requesters name a group whose members were not read", requests.ErrGrantNotLive, workerName)
	for _, row := range []struct {
		name string
		// connection and release are what the read of the grant and its release checks answer, nil for
		// a grant they allow.
		connection, release error
		// unnamed takes the call's name out of the grant, and switched has another policy read it so.
		unnamed, switched bool
		valueless         bool
		want              string
	}{
		{name: "the grant ended", connection: &requests.EndedGrantError{GrantID: testGrantID}, want: codeGrantNotLive},
		{name: "the release checks found the grant ended", release: requests.ErrGrantNotLive, want: codeGrantNotLive},
		{name: "the name was withheld", unnamed: true, want: codeNoBoundName},
		{name: "another policy has no such name", unnamed: true, switched: true},
		{name: "the grant is refused for now", connection: forNow},
		{name: "the release is refused for now", release: forNow},
		{name: "the slot has no value", valueless: true},
		{name: "the read failed", connection: databaseDown},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, watched, _ := newCarriedRig(t, testRules())
			grant, err := watched.AirlockConnection(t.Context(), workerPlaceholder)
			if err != nil {
				t.Fatalf("read the grant before the watch: %v", err)
			}
			s := r.proxy
			chosen := pair{name: workerName, slot: requests.SlotValue}
			_, _, read := joinedCall(t, s, grant, grant, chosen, workerPlaceholder, "", func(*cutCall) {})
			asked := s.carried.begin(s.clock.Now()).began
			if row.unnamed {
				unnamed := grant
				unnamed.Names = map[string]requests.AirlockGrantName{}
				watched.setConnection(workerPlaceholder, unnamed)
			}
			if row.switched {
				watched.activate(testRules())
			}
			if row.valueless {
				watched.setValues(testGrantID, map[string]requests.AirlockSecret{})
			}
			if row.connection != nil {
				watched.refuseConnection(workerPlaceholder, row.connection)
			}
			watched.refuseRelease(row.release)
			read()
			peer := grant
			peer.GrantID = peerGrantID
			connectionErr, releaseErr := row.connection, row.release
			for _, row := range []struct {
				name           string
				handled        requests.AirlockConnection
				password, want string
			}{
				{"a call handled for the grant", grant, "", row.want},
				{"a call handled for another grant", peer, peerPlaceholder, ""},
			} {
				want := row.want
				if row.password != "" && (errors.Is(connectionErr, requests.ErrGrantNotLive) && !errors.Is(connectionErr, forNow) || releaseErr == requests.ErrGrantNotLive) {
					want = codeGrantNotLive
				}
				info := connInfo{password: workerPlaceholder, grant: row.handled, handledBy: row.password, asked: asked}
				info.decided = &decision{policy: grant.Policy}
				now := s.clock.Now()
				call := s.watchCarried(grant, admission{now, now, now}, info, httptest.NewRequest(http.MethodGet, "https://"+boundHost+"/", nil), chosen, "", cutMessage, func(*cutCall) {})
				got := ""
				if cut := whyEnded(s, call); cut != nil {
					got = cut.code
				}
				s.leaveCarried(call)
				if got != want {
					t.Errorf("%s ends with %q; want %q", row.name, got, want)
				}
			}
		})
	}
}

// TestASlowReadOfTheGrantCostsNoOtherRead: a read of the watch takes nearly an interval to say that the
// grant lives, and its value takes longer. The next read comes at the watch's next moment all the same.
//
// Control: proxy-watch-waits-after-a-slow-read.
func TestASlowReadOfTheGrantCostsNoOtherRead(t *testing.T) {
	r, watched, registry := newCarriedRig(t, testRules())
	holdCalls(r)
	call := startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
	defer call.cancel()
	awaitCalls(t, registry, 1)
	fake := r.fake(t)
	next := fake.Now().Add(2 * watchInterval)
	r.proxy.DropName(workerName)
	read, values := watched.shut(t, "connection "+workerPlaceholder), watched.shut(t, "values "+testGrantID)
	r.watchTick(t)
	testwait.Receive(t, "the watch's read of the grant to begin", read.arrived)
	fake.Set(next.Add(-1500 * time.Millisecond))
	read.open()
	testwait.Receive(t, "the watch's read of the value to begin", values.arrived)
	fake.AwaitArmedAt(t, "the watch's next read", next)
	stillOpen(t, "while the value is waited for", []*heldCall{call})
}

// TestAWatchCountsFromTheReadThatAdmittedItsCall: a request reads its grant, and its value takes half a
// watch interval more. The first read of the watch comes one interval after the request's own read, since a
// revocation can have followed that at once.
//
// Control: proxy-watch-counts-from-the-join.
func TestAWatchCountsFromTheReadThatAdmittedItsCall(t *testing.T) {
	r, watched, registry := newCarriedRig(t, testRules())
	holdCalls(r)
	fake := r.fake(t)
	asked := fake.Now()
	values := watched.shut(t, "values "+testGrantID)
	call := startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
	defer call.cancel()
	testwait.Receive(t, "the read of the request's value to begin", values.arrived)
	fake.Advance(watchInterval / 2)
	values.open()
	awaitCalls(t, registry, 1)
	awaitWatchesArmed(t, r, asked.Add(watchInterval))
}

// TestAGrantIsReadWhileItsWatchWaitsForAValue: a read of a grant's watch finds the grant live and waits
// for its value, which was reread or which a switch has read again. That holds up no later read of the
// grant: one revoked just after is found at the watch's next moment all the same, and its open call ends
// within the bound with the value still waited for. An answer that refuses the release ends the call as it
// comes, and not at a later read. A call whose value alone does not come goes on: nothing says that its
// grant ended.
//
// Controls: proxy-watch-waits-for-values and proxy-watch-gives-up-on-a-late-answer.
func TestAGrantIsReadWhileItsWatchWaitsForAValue(t *testing.T) {
	for _, row := range []struct {
		name string
		// switched has a switch of the policy make the read ask for the value, and not a reread of its name.
		switched bool
		// revoked ends the grant while the value is waited for, and refused has the value's read answer
		// late that the policy no longer allows the release.
		revoked, refused bool
	}{
		{"the grant is revoked", false, true, false},
		{"the grant is revoked after a switch", true, true, false},
		{"the late answer refuses the release", false, false, true},
		{"the grant stays", false, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, watched, registry := newCarriedRig(t, testRules())
			stand := newSocketStand(r)
			conn, _ := dialSocket(t, r, workerPlaceholder)
			exchange(t, conn, websocket.TextMessage, "while the grant lives")
			awaitCalls(t, registry, 1)
			fake := r.fake(t)
			first := fake.Now().Add(watchInterval)
			next := first.Add(watchInterval)
			if row.switched {
				watched.activate(rulesOn(boundHost, keptHost))
				awaitHeldUnder(t, r.proxy, 2, 1)
			} else {
				r.proxy.DropName(workerName)
			}
			values := watched.shut(t, "values "+testGrantID)
			r.watchTick(t)
			testwait.Receive(t, "the watch's read of the grant's value to begin", values.arrived)
			fake.Advance(revokedAfterRead)
			ended := fake.Now()
			if row.revoked {
				watched.endGrant(workerPlaceholder, testGrantID)
			}
			answered := first.Add(watchReadBound + 500*time.Millisecond)
			fake.Set(answered)
			fake.AwaitArmedAt(t, "the watch's next read", next)
			reason := requests.ErrGrantNotLive.Error()
			if row.refused {
				refusal := fmt.Errorf("%w: the policy no longer allows %s", requests.ErrGrantNotLive, workerName)
				reason = refusal.Error()
				watched.refuseRelease(refusal)
				values.open()
				socketEnds(t, conn, stand)
				if now := fake.Now(); !now.Equal(answered) {
					t.Errorf("the socket ended at %s; want it ended as the answer came, at %s", now, answered)
				}
			} else {
				fake.Set(next)
				if !row.revoked {
					fake.AwaitArmedAt(t, "the watch's following grant read", next.Add(watchInterval))
					fake.Set(ended.Add(carriedCloseBound))
					exchange(t, conn, websocket.TextMessage, "past the bound")
					if joins := r.logs.joins(); len(joins) != 0 {
						t.Errorf("the proxy ended the socket: %v; want it carried on, since its grant lives", joins)
					}
					return
				}
				socketEnds(t, conn, stand)
				if took := fake.Now().Sub(ended); took > carriedCloseBound-carriedReadBudget {
					t.Errorf("the socket ended %s after its grant did; want %s at most", took, carriedCloseBound-carriedReadBudget)
				}
			}
			if joins := r.logs.joins(); len(joins) != 1 || joins[0].fields["reason"] != reason {
				t.Errorf("the proxy logged %v for the end; want one line, %q", joins, reason)
			}
			awaitCalls(t, registry, 0)
		})
	}
}
