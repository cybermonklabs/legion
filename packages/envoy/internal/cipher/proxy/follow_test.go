// packages/envoy/internal/cipher/proxy/follow_test.go
// What becomes of a call that is open when another policy generation activates (follow.go), on a fake
// clock the row moves itself, and what a drain does with one. The controls are
// proxy-switch-not-followed, proxy-stale-read-ends-a-call, proxy-undecided-call-runs-on,
// proxy-switch-reads-values-first, proxy-switch-asks-no-release, proxy-switch-reads-off-the-grid,
// proxy-read-without-values-decides, proxy-open-query-unread,
// proxy-close-waits-for-its-reader, proxy-stream-close-waits-for-its-reader, proxy-upgrade-untracked,
// proxy-drain-hides-a-running-handler, proxy-drain-leaves-an-end-line and proxy-end-line-unnumbered,
// and one for each bound the limit is the sum of: proxy-open-call-limit-raised,
// proxy-close-bound-raised, proxy-head-check-interval-raised and proxy-head-check-bound-raised
// (testdata/mutants).
package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

const policySwitchCloseLimit = 15 * time.Second

// awaitHeldUnder waits until the proxy holds calls open calls, every one of them under generation.
func awaitHeldUnder(t *testing.T, s *Server, generation int64, calls int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the proxy to hold %d open calls under policy generation %d alone", calls, generation), func() (map[int64]int, bool) {
		s.carried.mu.Lock()
		defer s.carried.mu.Unlock()
		held := map[int64]int{}
		for key, p := range s.carried.policies {
			held[key.generation] += len(p.calls) + len(p.unread)
		}
		return held, len(held) == 1 && held[generation] == calls
	})
}

func awaitSwitchWindow(t *testing.T, s *Server, generation int64, at time.Time) {
	t.Helper()
	testwait.Until(t, "the old head confirmation to leave time for the switch", func() (time.Time, bool) {
		s.carried.mu.Lock()
		defer s.carried.mu.Unlock()
		for key, held := range s.carried.policies {
			if key.generation == generation {
				return held.confirmed, at.Before(held.confirmed.Add(decideWithin))
			}
		}
		return time.Time{}, false
	})
}

// socketEnds reads conn until it ends, failing t for one the proxy left open or whose service closed
// it with a close frame.
func socketEnds(t *testing.T, conn *websocket.Conn, stand *socketStand) {
	t.Helper()
	if err := conn.SetReadDeadline(readDeadline(t)); err != nil {
		t.Fatal(err)
	}
	_, read, err := conn.ReadMessage()
	var timeout net.Error
	if err == nil || errors.As(err, &timeout) && timeout.Timeout() || websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
		t.Fatalf("the command's read of the socket = %q, %v; want the socket ended by the proxy", read, err)
	}
	// What the command writes now is carried nowhere, whatever the write answers.
	_ = conn.WriteMessage(websocket.TextMessage, []byte("a message after the end"))
	testwait.Receive(t, "the service's side of the socket to end", stand.ended)
}

// TestAnOpenCallTheNewPolicyAllowsLosesNoByteAtTheSwitch: a WebSocket open at an activation whose
// policy binds its host still. It goes on under the new policy, every message arriving in order,
// with the clock not moved. A read that finds this process still behind the head does not end it,
// and is made again.
func TestAnOpenCallTheNewPolicyAllowsLosesNoByteAtTheSwitch(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprintf("the first read finds the process behind: %t", stale), func(t *testing.T) {
			r, watched, registry := newCarriedRig(t, testRules())
			stand := newSocketStand(r)
			conn, _ := dialSocket(t, r, workerPlaceholder)
			sent := []string{"before the switch", "at the switch", "after the switch"}
			exchange(t, conn, websocket.TextMessage, sent[0])
			awaitCalls(t, registry, 1)

			fake := r.fake(t)
			at := fake.Now()
			if stale {
				watched.refuseConnection(workerPlaceholder, fmt.Errorf("%w: head revision 8", policy.ErrPolicyStale))
			}
			watched.activate(rulesOn(boundHost, keptHost))
			exchange(t, conn, websocket.TextMessage, sent[1])
			if stale {
				fake.AwaitArmedAt(t, "the decision's read to be made again", at.Add(decideRetry))
				watched.liveAgain(workerPlaceholder)
				fake.Advance(decideRetry)
			}
			awaitHeldUnder(t, r.proxy, 2, 1)
			exchange(t, conn, websocket.TextMessage, sent[2])
			if read := stand.read(); !slices.Equal(read, sent) {
				t.Errorf("the service read %q; want %q", read, sent)
			}
			if ended := r.logs.joins(); len(ended) != 0 {
				t.Errorf("the proxy ended the socket: %v; want it carried on", ended)
			}
		})
	}
}

// TestAnOpenCallTheNewPolicyRefusesForwardsNothingMoreFromTheSwitch: the same calls, and a next
// policy that does not bind their host. Each ends at the switch, with the clock not moved: the
// socket at both of its ends, with nothing of the command's carried after it, and a call its service
// has not answered with the refusal a new request gets of the new rules.
func TestAnOpenCallTheNewPolicyRefusesForwardsNothingMoreFromTheSwitch(t *testing.T) {
	t.Run("a WebSocket", func(t *testing.T) {
		r, watched, registry := newCarriedRig(t, testRules())
		stand := newSocketStand(r)
		conn, _ := dialSocket(t, r, workerPlaceholder)
		exchange(t, conn, websocket.TextMessage, "before the switch")
		awaitCalls(t, registry, 1)
		watched.activate(rulesOn(keptHost))
		socketEnds(t, conn, stand)
		if read := stand.read(); !slices.Equal(read, []string{"before the switch"}) {
			t.Errorf("the service read %q; want the one message from before the switch", read)
		}
		if ended := r.logs.joins(); len(ended) != 1 || ended[0].fields["reason"] != "host not bound" {
			t.Errorf("the proxy logged %v for the end; want one line, host not bound", ended)
		}
		awaitCalls(t, registry, 0)
	})
	t.Run("a call its service holds", func(t *testing.T) {
		r, watched, registry := newCarriedRig(t, testRules())
		holdCalls(r)
		call := startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
		t.Cleanup(call.cancel)
		awaitCalls(t, registry, 1)
		watched.activate(rulesOn(keptHost))
		endedWith(t, "the held call at the switch", []*heldCall{call}, http.StatusForbidden, codeNotAllowed, "host not bound")
		awaitCalls(t, registry, 0)
	})
}

// TestAnOpenCallTheNewPolicyAllowsWaitsForNoValue: an activation moves the version of every value a
// pod holds, so the next read of each open grant's watch reads them again, and here the provider behind
// them does not answer, or fails. The call's request left with the value it has, so its new policy
// decides it without one: it goes on past the limit, every message arriving in order.
func TestAnOpenCallTheNewPolicyAllowsWaitsForNoValue(t *testing.T) {
	for _, waits := range []bool{true, false} {
		t.Run(fmt.Sprintf("the read of the values does not answer: %t", waits), func(t *testing.T) {
			r, watched, registry := newCarriedRig(t, testRules())
			stand := newSocketStand(r)
			conn, _ := dialSocket(t, r, workerPlaceholder)
			exchange(t, conn, websocket.TextMessage, "before the switch")
			awaitCalls(t, registry, 1)

			fake := r.fake(t)
			opened, reads := fake.Now(), watched.valueReads(testGrantID)
			var values *readGate
			if waits {
				values = watched.shut(t, "values "+testGrantID)
			} else {
				watched.refuseValues(databaseDown)
			}
			watched.activate(rulesOn(boundHost, keptHost))
			awaitHeldUnder(t, r.proxy, 2, 1)
			r.watchTick(t)
			if waits {
				testwait.Receive(t, "the read of the grant's values to begin", values.arrived)
			} else {
				testwait.Until(t, "the read of the grant's values to fail", func() (int, bool) {
					now := watched.valueReads(testGrantID)
					return now, now > reads
				})
			}
			fake.Set(opened.Add(policySwitchCloseLimit))
			exchange(t, conn, websocket.TextMessage, "past the limit")
			awaitHeldUnder(t, r.proxy, 2, 1)
			if read := stand.read(); !slices.Equal(read, []string{"before the switch", "past the limit"}) {
				t.Errorf("the service read %q; want both messages, in order", read)
			}
			if ended := r.logs.joins(); len(ended) != 0 {
				t.Errorf("the proxy ended the socket: %v; want it carried on", ended)
			}
		})
	}
}

// TestAnOpenCallTheNewPolicyReleasesNothingForEndsAtTheSwitch: the next policy's rules admit the call,
// and its release is refused: by the release checks, which the decision itself asks, or by the read of
// its value alone. The checks' refusal ends the call at the switch, with the clock not moved, also where a
// read of the grant's own watch was running as the policy moved. The value's ends it at the next read of
// that watch, one interval on at most: what a read that began before the switch answers of the value is
// dropped, since the policy has decided the call since.
func TestAnOpenCallTheNewPolicyReleasesNothingForEndsAtTheSwitch(t *testing.T) {
	for _, row := range []struct {
		name            string
		checks, running bool
	}{
		{"the release checks refuse", true, false},
		{"the release checks refuse while the grant's watch waits for its value", true, true},
		{"the read of the value refuses", false, false},
		{"the read of the value refuses, after one that ran at the switch", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, watched, registry := newCarriedRig(t, testRules())
			stand := newSocketStand(r)
			conn, _ := dialSocket(t, r, workerPlaceholder)
			exchange(t, conn, websocket.TextMessage, "before the switch")
			awaitCalls(t, registry, 1)
			var values *readGate
			if row.running {
				// A reread of the name has the watch's next read read the values, where it waits.
				r.proxy.DropName(workerName)
				values = watched.shut(t, "values "+testGrantID)
				r.watchTick(t)
				testwait.Receive(t, "the watch's read of the grant's values to begin", values.arrived)
			}
			at := r.fake(t).Now()
			awaitSwitchWindow(t, r.proxy, 1, at)
			refusal := fmt.Errorf("%w: the new policy no longer allows %s", requests.ErrGrantNotLive, workerName)
			if row.checks {
				watched.refuseRelease(refusal)
			} else {
				watched.refuseValues(refusal)
			}
			watched.activate(rulesOn(boundHost, keptHost))
			want := at
			if !row.checks {
				awaitHeldUnder(t, r.proxy, 2, 1)
				if row.running {
					values.open()
				}
				r.watchTick(t)
				want = at.Add(watchInterval)
			}
			socketEnds(t, conn, stand)
			if now := r.fake(t).Now(); !now.Equal(want) {
				t.Errorf("the call ended at %s; want %s", now, want)
			}
			if ended := r.logs.joins(); len(ended) != 1 || ended[0].fields["reason"] != refusal.Error() {
				t.Errorf("the proxy logged %v for the end; want one line, the release's refusal", ended)
			}
			awaitCalls(t, registry, 0)
		})
	}
}

// TestAStalledValueReadHoldsUpNoDecisionOfAnOpenCall: every delay of commitSlowly, a grant whose
// connection reads answer half a second before the decision's time is over, and a read of its value
// that answers no more. A call whose release the new policy refuses is closed within the limit all the
// same, and one whose release it allows goes on past it.
func TestAStalledValueReadHoldsUpNoDecisionOfAnOpenCall(t *testing.T) {
	for _, refused := range []bool{true, false} {
		t.Run(fmt.Sprintf("the new policy refuses the release: %t", refused), func(t *testing.T) {
			r, watched, _ := newCarriedRig(t, testRules())
			stand := newSocketStand(r)
			conn, _ := dialSocket(t, r, workerPlaceholder)
			exchange(t, conn, websocket.TextMessage, "before the commit")
			values := watched.shut(t, "values "+testGrantID)
			reads := r.fake(t).Now().Add(watchInterval)
			committed, by, answer := commitSlowly(t, r, 3, rulesOn(boundHost, keptHost))
			refusal := fmt.Errorf("%w: the new policy no longer allows %s", requests.ErrGrantNotLive, workerName)
			if refused {
				watched.refuseRelease(refusal)
			}
			fake := r.fake(t)
			fake.Set(by.Add(-500 * time.Millisecond))
			answer()
			if refused {
				socketEnds(t, conn, stand)
				if took := fake.Now().Sub(committed); took > policySwitchCloseLimit {
					t.Errorf("the call was closed %s after the commit; want %s at most", took, policySwitchCloseLimit)
				}
				if ended := r.logs.joins(); len(ended) != 1 || ended[0].fields["reason"] != refusal.Error() {
					t.Errorf("the proxy logged %v for the end; want one line, the release's refusal", ended)
				}
				return
			}
			awaitHeldUnder(t, r.proxy, 2, 1)
			fake.Set(reads)
			testwait.Receive(t, "the read of the grant's values to begin", values.arrived)
			fake.Set(committed.Add(policySwitchCloseLimit))
			exchange(t, conn, websocket.TextMessage, "past the limit")
			if ended := r.logs.joins(); len(ended) != 0 {
				t.Errorf("the proxy ended the socket: %v; want it carried on", ended)
			}
		})
	}
}

// TestAnOpenCallWhoseReleaseCannotBeCheckedEndsUndecided: the next policy's rules admit the call, and
// its release checks fail each time they are asked, or do not answer. The call is carried until the
// decision's time is over, and ends then: that nothing refused its release is no leave to go on.
func TestAnOpenCallWhoseReleaseCannotBeCheckedEndsUndecided(t *testing.T) {
	for _, answers := range []bool{true, false} {
		t.Run(fmt.Sprintf("the checks answer an error: %t", answers), func(t *testing.T) {
			r, watched, registry := newCarriedRig(t, testRules())
			stand := newSocketStand(r)
			conn, _ := dialSocket(t, r, workerPlaceholder)
			exchange(t, conn, websocket.TextMessage, "before the switch")
			awaitCalls(t, registry, 1)
			if answers {
				watched.refuseRelease(databaseDown)
			} else {
				// A read of the values runs the same checks first, so it waits too.
				watched.shut(t, "release "+testGrantID)
				watched.shut(t, "values "+testGrantID)
			}
			fake := r.fake(t)
			by := fake.Now().Add(decideWithin)
			watched.activate(rulesOn(boundHost, keptHost))
			fake.AwaitArmedCountAt(t, "the end of the time the decision has", by, 1)
			fake.Set(by.Add(-time.Millisecond))
			exchange(t, conn, websocket.TextMessage, "while it is undecided")
			fake.Set(by)
			socketEnds(t, conn, stand)
			if ended := r.logs.joins(); len(ended) != 1 || ended[0].fields["reason"] != undecidedInTime.why {
				t.Errorf("the proxy logged %v for the end; want one line, undecided in time", ended)
			}
		})
	}
}

func TestAValueCarrierCannotBorrowAnUncheckedGrantAtTheSwitch(t *testing.T) {
	testValueCarrierSwitch(t, false)
}

func TestAValueCarrierKeepsItsCheckWhenAnotherTransitionDoesNotCheck(t *testing.T) {
	testValueCarrierSwitch(t, true)
}

func testValueCarrierSwitch(t *testing.T, checked bool) {
	t.Helper()
	rules := enrollmentRules()
	watched, options, registry := carriedOptions()
	options.GitHubAPIHost = boundHost
	r := newServedRig(t, nil, rules, options)
	r.grants = watched.fakeGrants
	r.addGrant(peerPlaceholder, peerGrantID, testEnrollID, peerName, peerValue)
	holdCalls(r)
	fake := r.fake(t)

	withoutValue := startHeld(r, r.client(peerPlaceholder), heldPath(0), "Authorization", commandCredential)
	t.Cleanup(withoutValue.cancel)
	awaitHeldUnder(t, r.proxy, 1, 1)
	r.awaitSent(t, "the call without a grant value to reach the service")
	firstPeer := watched.shut(t, "connection "+peerPlaceholder)
	firstWorker := watched.shut(t, "connection "+workerPlaceholder)
	watched.activate(rules)
	testwait.Receive(t, "the first generation's connection-grant read", firstPeer.arrived)
	testwait.Receive(t, "the first generation's handled-grant read", firstWorker.arrived)

	withValue := startHeld(r, r.client(workerPlaceholder), heldPath(1), "X-Second", "Token "+peerPlaceholder)
	t.Cleanup(withValue.cancel)
	awaitHeldUnder(t, r.proxy, 2, 1)
	awaitCalls(t, registry, 2)
	testwait.Until(t, "the second generation's value to reach the service", func() (int, bool) {
		sent := r.requests()
		for _, request := range sent {
			if request.Path == heldPath(1) && request.Header.Get("X-Second") == "Token "+peerValue {
				return len(sent), true
			}
		}
		return len(sent), false
	})

	w := r.proxy.carried
	w.mu.Lock()
	second := w.policies[policyKey{generation: 2}]
	presentedWatch := watchOf(w, testGrantID)
	handledWatch := watchOf(w, peerGrantID)
	w.mu.Unlock()
	if second == nil || presentedWatch == nil || handledWatch == nil {
		t.Fatal("the value carrier has no generation-2 policy or one of its grant watches")
	}
	by := fake.Now().Add(decideWithin)

	presented := watched.shut(t, "connection "+workerPlaceholder)
	release := watched.shut(t, "release "+peerGrantID)
	watched.refuseValues(databaseDown)
	watched.activate(rules)
	testwait.Receive(t, "the value carrier's presented grant read", presented.arrived)
	testwait.Receive(t, "the value carrier's handled grant release check", release.arrived)
	watched.refuseConnection(peerPlaceholder, databaseDown)
	watched.refuseConnection(workerPlaceholder, databaseDown)
	firstPeer.open()
	firstWorker.open()
	retry := fake.Now().Add(decideRetry)
	fake.AwaitArmedCountAt(t, "both first-generation reads to retry", retry, 2)
	watched.liveAgain(peerPlaceholder)
	watched.liveAgain(workerPlaceholder)
	if checked {
		watched.shut(t, "release "+peerGrantID)
		release.open()
		testwait.Until(t, "the second policy's checked answer for the handled grant", func() (policyKey, bool) {
			w.mu.Lock()
			defer w.mu.Unlock()
			answer := second.answers[handledWatch]
			if answer == nil {
				return policyKey{}, false
			}
			key := policyKeyOf(answer.grant.Policy)
			return key, key.generation == 3
		})
	}
	fake.Set(retry)
	awaitHeldUnder(t, r.proxy, 3, 1)
	read := w.begin(fake.Now())
	grant, refused := r.proxy.readGrant(t.Context(), presentedWatch, read, nil)
	if refused != nil {
		t.Fatalf("read the presented grant under generation 3: %v", refused.err)
	}
	r.proxy.checkSwitchedGrant(t.Context(), second, presentedWatch, read, grant, false)
	w.mu.Lock()
	pending := len(second.calls)
	w.mu.Unlock()
	if checked {
		if pending != 0 {
			t.Fatal("the later unchecked read hid the successful release check from the value carrier")
		}
		awaitHeldUnder(t, r.proxy, 3, 2)
		fake.Set(by)
		stillOpen(t, "past both old policies' deadlines", []*heldCall{withValue, withoutValue})
		return
	}
	if pending != 1 {
		t.Fatal("the value carrier left its cutoff before its handled grant's release check answered")
	}
	fake.Set(by)
	endedWith(t, "the value carrier at its decision deadline", []*heldCall{withValue}, http.StatusServiceUnavailable, codePolicyStale, undecidedInTime.why)
	stillOpen(t, "after the value carrier's deadline", []*heldCall{withoutValue})
}

// TestAReadThatGetsNoValuesDecidesNoOpenCall: while the decision waits for the release checks, the
// next read of the grant's own watch finds the grant live under the new policy and gets none of its
// values. That read does not say that a release is allowed, so it leaves the call undecided, and the
// call ends when the decision's time is over.
func TestAReadThatGetsNoValuesDecidesNoOpenCall(t *testing.T) {
	r, watched, registry := newCarriedRig(t, testRules())
	stand := newSocketStand(r)
	conn, _ := dialSocket(t, r, workerPlaceholder)
	exchange(t, conn, websocket.TextMessage, "before the switch")
	awaitCalls(t, registry, 1)
	fake := r.fake(t)
	opened := fake.Now()
	// A check that finds the policy still admitted moves the decision's end past the watch's next read.
	checked := opened.Add(policyCheckInterval)
	fake.AwaitArmedAt(t, "the first check of the head", checked)
	fake.Set(checked)
	fake.AwaitArmedAt(t, "the second check of the head", checked.Add(policyCheckInterval))

	release := watched.shut(t, "release "+testGrantID)
	watched.refuseValues(databaseDown)
	watched.activate(rulesOn(boundHost, keptHost))
	testwait.Receive(t, "the decision's check of the release to begin", release.arrived)
	fake.Set(opened.Add(watchInterval))
	fake.AwaitArmedAt(t, "the grant's watch to arm again once its read was checked", opened.Add(2*watchInterval))
	exchange(t, conn, websocket.TextMessage, "while it is undecided")
	fake.Set(checked.Add(decideWithin))
	socketEnds(t, conn, stand)
	if ended := r.logs.joins(); len(ended) != 1 || ended[0].fields["reason"] != undecidedInTime.why {
		t.Errorf("the proxy logged %v for the end; want one line, undecided in time", ended)
	}
}

// TestASwitchReadsEachOpenGrantOnce: a hundred open calls on two grants, and a switch to a policy that
// allows them. The decision reads each grant once for all of its calls and reads no value. The values are
// read again at the next read of each grant's watch, which is one read of each grant as in any interval.
func TestASwitchReadsEachOpenGrantOnce(t *testing.T) {
	r, watched, registry := newCarriedRig(t, testRules())
	r.addGrant(sharedPlaceholder, sharedGrantID, sharedEnrollment, workerName, sharedValue)
	// Open both clients before starting the held calls so spare HTTP/2 dials cannot add
	// CONNECT reads to the count of reads made by the policy switch.
	holders := []string{workerPlaceholder, sharedPlaceholder}
	clients := make([]*http.Client, 0, len(holders))
	for _, holder := range holders {
		client := r.client(holder)
		r.getWatchEnded(t, client, "https://"+boundHost+"/v1/ready", "Authorization", "Bearer "+holder)
		clients = append(clients, client)
	}
	sentBefore := len(r.requests())
	holdCalls(r)
	var calls []*heldCall
	for i, holder := range holders {
		client := clients[i]
		for range 50 {
			calls = append(calls, startHeld(r, client, heldPath(len(calls)), "Authorization", "Bearer "+holder))
			t.Cleanup(calls[len(calls)-1].cancel)
		}
	}
	awaitCalls(t, registry, len(calls))
	// A call joins the watch before it is sent, and one the switch overtakes there reads its grant anew.
	testwait.Until(t, "every call to reach the service", func() (int, bool) {
		sent := len(r.requests()) - sentBefore
		return sent, sent == len(calls)
	})
	grants := []string{testGrantID, sharedGrantID}
	counted := func() (connections map[string]int, values map[string]int) {
		values = map[string]int{}
		for _, id := range grants {
			values[id] = watched.valueReads(id)
		}
		return readCounts(watched, workerPlaceholder, sharedPlaceholder), values
	}
	connections, values := counted()
	step := func(what string, valuesToo int) {
		t.Helper()
		for holder := range connections {
			connections[holder]++
		}
		for id := range values {
			values[id] += valuesToo
		}
		gotConnections, gotValues := counted()
		if !maps.Equal(gotConnections, connections) || !maps.Equal(gotValues, values) {
			t.Errorf("%s the grants were read %v times and their values %v times; want %v and %v", what, gotConnections, gotValues, connections, values)
		}
	}
	watched.activate(rulesOn(boundHost, keptHost))
	awaitHeldUnder(t, r.proxy, 2, len(calls))
	step("after the switch", 0)
	r.watchTick(t)
	awaitWatchesArmed(t, r, r.fake(t).Now().Add(watchInterval))
	step("after the watches' next read", 1)
	stillOpen(t, "once each grant's values were read under the new policy", calls)
	if cuts := r.logs.cuts(); len(cuts) != 0 {
		t.Errorf("the watch cut %d calls the new policy allows: %v", len(cuts), cuts[0].fields)
	}
}

// TestAnOpenGraphQLCallIsHeldToTheOperationRowsOfTheNewPolicy: the policy a GraphQL call was sent
// under asked nothing of its body, which streamed on unread, and the next one admits the path by rows
// of the operation query alone. An open query goes on under it, and an open mutation ends.
func TestAnOpenGraphQLCallIsHeldToTheOperationRowsOfTheNewPolicy(t *testing.T) {
	for _, row := range []struct {
		name, document string
		carried        bool
	}{
		{"a query", `query { viewer { login } }`, true},
		{"a mutation", `mutation { addStar(input: {}) { clientMutationId } }`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRuledRig(t, callLineRules(), Options{Clock: fakeClock(), GitHubAPIHost: boundHost})
			finish := make(chan struct{})
			r.answerWith(func(w http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
				select {
				case <-finish:
					_, _ = io.WriteString(w, `{"data":{}}`)
				case <-request.Context().Done():
				}
				return true
			})
			call := r.callInBackground(r.client(workerPlaceholder), http.MethodPost, "https://"+boundHost+"/graphql", graphQL(row.document, `{}`), "Authorization", "Bearer "+workerPlaceholder)
			r.awaitSent(t, "the GraphQL call to reach the service")
			awaitHeldUnder(t, r.proxy, 1, 1)
			next := callLineRules()
			next.Kinds[0].Allow = []proxyrules.Allow{{Method: http.MethodPost, PathPrefix: "/graphql", Operation: proxyrules.OperationQuery}}
			r.grants.activate(next)
			status, says := http.StatusForbidden, "a mutation"
			if row.carried {
				awaitHeldUnder(t, r.proxy, 2, 1)
				close(finish)
				status, says = http.StatusOK, `{"data":{}}`
			}
			got := testwait.Receive(t, "the open GraphQL call to end", call)
			if got.err != nil {
				t.Fatalf("the open call ended with %v; want an answer", got.err)
			}
			if got.answer.StatusCode != status || !strings.Contains(got.body, says) {
				t.Errorf("the open call was answered %d %s %q; want %d naming %q", got.answer.StatusCode, got.answer.Header.Get(codeHeader), got.body, status, says)
			}
		})
	}
}

// TestAWatchReadThatFindsThePolicyStaleEndsNoCall: with no activation at all, the read a grant's
// watch makes every interval can find this process behind the head's revision. That says nothing of
// the grant, so the socket goes on.
func TestAWatchReadThatFindsThePolicyStaleEndsNoCall(t *testing.T) {
	r, watched, registry := newCarriedRig(t, testRules())
	stand := newSocketStand(r)
	conn, _ := dialSocket(t, r, workerPlaceholder)
	exchange(t, conn, websocket.TextMessage, "before the stale read")
	awaitCalls(t, registry, 1)
	watched.refuseConnection(workerPlaceholder, fmt.Errorf("%w: head revision 8", policy.ErrPolicyStale))
	r.watchTick(t)
	awaitWatchesArmed(t, r, r.fake(t).Now().Add(watchInterval))
	exchange(t, conn, websocket.TextMessage, "after the stale read")
	if read := stand.read(); len(read) != 2 {
		t.Errorf("the service read %q; want both messages", read)
	}
}

// slowSwitch is one open WebSocket whose policy an activation has moved past with everything after
// the commit as slow as its bound allows (commitSlowly).
type slowSwitch struct {
	r         *rig
	stand     *socketStand
	conn      *websocket.Conn
	socket    *heldConn
	committed time.Time
	// by is when an undecided call ends, and answer lets the grant's reads answer.
	by     time.Time
	answer func()
}

func newSlowSwitch(t *testing.T, failed int, bound bool) *slowSwitch {
	t.Helper()
	wrap, held := firstHeld()
	r := newRig(t, Options{Clock: fakeClock()}, wrap)
	s := &slowSwitch{r: r, stand: newSocketStand(r)}
	s.conn, _ = dialSocket(t, r, workerPlaceholder)
	s.socket = testwait.Receive(t, "the connection the proxy's listener accepted", held)
	exchange(t, s.conn, websocket.TextMessage, "before the commit")
	next := rulesOn(keptHost)
	if bound {
		next = rulesOn(boundHost, keptHost)
	}
	s.committed, s.by, s.answer = commitSlowly(t, r, failed, next)
	exchange(t, s.conn, websocket.TextMessage, "while it is undecided")
	return s
}

// commitSlowly commits next while r carries one call, opened at the clock's present moment, with
// everything after the commit as slow as its bound allows: the notification is lost, the first failed
// checks of the head after the commit run to their bound with no answer, and every read of the grant
// waits until answer is called. It answers when the commit was made and when an undecided call ends,
// and leaves the clock where the check that found the move did. It fails t where the bounds leave that
// check no time before an undecided call must end.
func commitSlowly(t *testing.T, r *rig, failed int, next proxyrules.Rules) (committed, by time.Time, answer func()) {
	t.Helper()
	awaitHeldUnder(t, r.proxy, 1, 1)
	fake := r.fake(t)
	opened := fake.Now()
	by = opened.Add(decideWithin)
	fake.Advance(time.Millisecond)
	committed = fake.Now()
	answer = r.grants.stallReads()
	t.Cleanup(answer)
	r.grants.stallHead(failed > 0)
	r.grants.commit(next)
	found := opened.Add(time.Duration(failed+1) * policyCheckInterval)
	if !found.Before(by) {
		t.Fatalf("after %d failed checks the move is found %s after the last check that admitted the policy, and an undecided call must end %s after it", failed, found.Sub(opened), decideWithin)
	}

	advanceToCheck := func(at time.Time) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the old policy's next head check to be due at %s", at), func() (time.Time, bool) {
			carried := r.proxy.carried
			carried.mu.Lock()
			defer carried.mu.Unlock()
			if p := carried.policies[policyKey{generation: 1}]; p != nil {
				return p.due, p.due.Equal(at)
			}
			return time.Time{}, false
		})
		fake.Set(at)
	}

	for check := 1; check <= failed; check++ {
		at := opened.Add(time.Duration(check) * policyCheckInterval)
		advanceToCheck(at)
		testwait.Until(t, fmt.Sprintf("check %d of the head to wait for its context to end", check), func() (int, bool) {
			r.grants.mu.Lock()
			defer r.grants.mu.Unlock()
			started := r.grants.stalledHeadReads
			return started, started == check
		})
		fake.AwaitArmedAt(t, fmt.Sprintf("the bound of check %d", check), at.Add(policyCheckBound))
		if check == failed {
			r.grants.stallHead(false)
		}
		fake.Set(at.Add(policyCheckBound))
	}
	advanceToCheck(found)
	r.logs.linesAtLeast(t, policyPassedMessage, 1)
	// The next read of the grant's watch stands at the decision's end too, while the two are as long.
	timers := 1
	if decideWithin == watchInterval {
		timers = 2
	}
	fake.AwaitArmedCountAt(t, "the end of the time the decision has", by, timers)
	return committed, by, answer
}

// TestAnOpenCallEndsWithinFifteenSecondsOfTheCommitWhateverIsSlow: a call open at an activation its
// new policy refuses is closed at both ends at most 15 seconds after the commit, with the
// notification lost, up to three checks of the head in a row failing at their bound, no read of the
// grant answering, and a command that reads nothing as the proxy closes, so that the close's own
// write waits. The clock stands no later than that bound when both ends have closed, so every byte
// that crossed did so before it. Raising any one of policyCheckInterval, policyCheckBound,
// decideWithin and closeWithin past what the sum allows fails a row.
func TestAnOpenCallEndsWithinFifteenSecondsOfTheCommitWhateverIsSlow(t *testing.T) {
	for _, failed := range []int{0, 1, 3} {
		t.Run(fmt.Sprintf("%d failed checks", failed), func(t *testing.T) {
			s := newSlowSwitch(t, failed, false)
			fake := s.r.fake(t)
			s.socket.holdWrite()
			fake.Set(s.by)
			closes := s.by.Add(closeWithin)
			fake.AwaitArmedAt(t, "the close of a command that reads nothing", closes)
			fake.Set(closes)
			socketEnds(t, s.conn, s.stand)
			if took := fake.Now().Sub(s.committed); took > policySwitchCloseLimit {
				t.Errorf("the call was closed %s after the commit; want %s at most", took, policySwitchCloseLimit)
			}
			if read := s.stand.read(); !slices.Equal(read, []string{"before the commit", "while it is undecided"}) {
				t.Errorf("the service read %q; want nothing after the end", read)
			}
			// The close of the socket does not wait for the line that says why.
			if ended := s.r.logs.linesAtLeast(t, joinMessage, 1); len(ended) != 1 || ended[0].fields["reason"] != undecidedInTime.why {
				t.Errorf("the proxy logged %v for the end; want one line, undecided in time", ended)
			}
		})
	}
}

// TestAStreamedAnswerNobodyReadsIsClosedWithinFifteenSecondsOfTheCommit: the same delays, and a call
// whose service streams its answer on an HTTP/1.1 connection to a command that has stopped reading it.
// net/http ends such a connection by closing its TLS, which waits on that command for five seconds, so
// the proxy closes the socket itself, by the same moment as a joined one.
func TestAStreamedAnswerNobodyReadsIsClosedWithinFifteenSecondsOfTheCommit(t *testing.T) {
	for _, failed := range []int{0, 1, 3} {
		t.Run(fmt.Sprintf("%d failed checks", failed), func(t *testing.T) {
			wrap, held := firstHeld()
			r := newRig(t, Options{Clock: fakeClock()}, wrap)
			r.protocol = protocolHTTP1
			ended := streamStandIn(r)
			request, err := newRequest(testwait.Context(t), http.MethodGet, "https://"+boundHost+"/v1/stream", "", "Authorization", "Bearer "+workerPlaceholder)
			if err != nil {
				t.Fatal(err)
			}
			streamed, err := r.client(workerPlaceholder).Do(request)
			if err != nil {
				t.Fatalf("the streamed call through the proxy: %v", err)
			}
			defer streamed.Body.Close()
			reader := bufio.NewReader(streamed.Body)
			if line, err := reader.ReadString('\n'); err != nil || line != "a line of the stream\n" {
				t.Fatalf("the stream's first line is %q (%v), want the service's", line, err)
			}
			socket := testwait.Receive(t, "the connection the proxy's listener accepted", held)

			committed, by, _ := commitSlowly(t, r, failed, rulesOn(keptHost))
			fake := r.fake(t)
			socket.holdWrite()
			fake.Set(by)
			closes := by.Add(closeWithin)
			fake.AwaitArmedAt(t, "the close of a command that reads nothing", closes)
			fake.Set(closes)
			socket.waitClosing(t)
			if took := fake.Now().Sub(committed); took > policySwitchCloseLimit {
				t.Errorf("the call was closed %s after the commit; want %s at most", took, policySwitchCloseLimit)
			}
			if err := streamEnd(t, "the stream to end once the proxy closed its socket", reader); err == nil {
				t.Error("the command read the stream to its end; want it broken off by the proxy")
			}
			if err := testwait.Receive(t, "the service's answer to end once the policy cut it", ended); !errors.Is(err, context.Canceled) {
				t.Errorf("the service's answer ended with %v, want it cancelled", err)
			}
		})
	}
}

// TestAnOpenCallTheNewPolicyAllowsSurvivesTheSameDelays: the same delays, and a next policy that
// allows the call. The grant's reads answer half a second before the decision's time is over, and the
// call goes on past the limit with every message arriving in order.
func TestAnOpenCallTheNewPolicyAllowsSurvivesTheSameDelays(t *testing.T) {
	for _, failed := range []int{0, 1, 3} {
		t.Run(fmt.Sprintf("%d failed checks", failed), func(t *testing.T) {
			s := newSlowSwitch(t, failed, true)
			fake := s.r.fake(t)
			fake.Set(s.by.Add(-500 * time.Millisecond))
			s.answer()
			awaitHeldUnder(t, s.r.proxy, 2, 1)
			fake.Set(s.by)
			fake.Set(s.committed.Add(policySwitchCloseLimit))
			exchange(t, s.conn, websocket.TextMessage, "past the limit")
			if read := s.stand.read(); !slices.Equal(read, []string{"before the commit", "while it is undecided", "past the limit"}) {
				t.Errorf("the service read %q; want every message, in order", read)
			}
			if ended := s.r.logs.joins(); len(ended) != 0 {
				t.Errorf("the proxy ended the socket: %v; want it carried on", ended)
			}
		})
	}
}

// TestAnOpenTunnelEndsWhereTheNewPolicyBindsItsHost: the proxy reads nothing of a tunnel, so one to a
// host the new policy binds for the session cannot go on beside requests it would read. A tunnel to
// any other host is not touched.
func TestAnOpenTunnelEndsWhereTheNewPolicyBindsItsHost(t *testing.T) {
	for _, bound := range []bool{true, false} {
		t.Run(fmt.Sprintf("the new policy binds it: %t", bound), func(t *testing.T) {
			r := newRig(t, Options{Clock: fakeClock()})
			answered, conn, reader := r.connectRaw(net.JoinHostPort(echoHost, "443"), basic(workerPlaceholder))
			if answered.StatusCode != http.StatusOK {
				t.Fatalf("CONNECT answered %d; want 200", answered.StatusCode)
			}
			if err := conn.SetDeadline(readDeadline(t)); err != nil {
				t.Fatal(err)
			}
			echoed := func(line string) (string, error) {
				if _, err := conn.Write([]byte(line)); err != nil {
					return "", err
				}
				return reader.ReadString('\n')
			}
			if got, err := echoed("before the switch\n"); err != nil || got != "before the switch\n" {
				t.Fatalf("the tunnel answered %q, %v before the switch", got, err)
			}
			awaitHeldUnder(t, r.proxy, 1, 1)
			if !bound {
				r.grants.activate(rulesOn(keptHost))
				awaitHeldUnder(t, r.proxy, 2, 1)
				if got, err := echoed("after the switch\n"); err != nil || got != "after the switch\n" {
					t.Errorf("the tunnel to a host no policy binds answered %q, %v after the switch; want it carried on", got, err)
				}
				return
			}
			r.grants.activate(rulesOn(boundHost, echoHost))
			var timeout net.Error
			if _, err := reader.ReadByte(); err == nil || errors.As(err, &timeout) && timeout.Timeout() {
				t.Errorf("the tunnel to a host the new policy binds = %v after the switch; want it closed", err)
			}
			if ended := r.logs.lines(unreadEndedMessage); len(ended) != 1 || ended[0].fields["code"] != codeHostNowBound {
				t.Errorf("the proxy logged %v for the end; want one line, %s", ended, codeHostNowBound)
			}
		})
	}
}

// TestShutdownEndsAnUpgradedCallAndWaitsForItsCompletionLine: an upgraded connection has left
// http.Server's own tracking, which neither closes it nor waits for its handler. The drain ends it
// and waits, so its call line and its completion line are written once Shutdown has returned, and
// nothing is waited for after that. The completion line names no cut, since no refusal ended the call.
func TestShutdownEndsAnUpgradedCallAndWaitsForItsCompletionLine(t *testing.T) {
	r := newRig(t, Options{PolicyCompletions: answer.PolicyCompletions{Process: "process-1", Pod: "broker-1",
		Clock: clocktest.New(completionStarted),
		Head:  func() policyrev.Head { return policyrev.Head{Revision: 7, ProfileGeneration: 3} }}})
	stand, conn, reader := joinedThrough(t, r)
	frame(t, conn, reader, "a frame before the drain")
	if err := r.proxy.Shutdown(testwait.Context(t)); err != nil {
		t.Fatalf("Shutdown with an upgraded call open: %v", err)
	}
	completed := 0
	for _, line := range r.logs.lines(answer.PolicyCompletedMessage) {
		if line.fields["route"] != routeCall {
			continue
		}
		completed++
		if cut, named := line.fields["cut"]; named {
			t.Errorf("the completion line of a call the drain ended names the cut %v; want none", cut)
		}
	}
	if calls := len(r.logs.calls()); calls != 1 || completed != 1 {
		t.Errorf("as Shutdown returned the upgraded call had written %d call lines and %d completion lines; want one of each", calls, completed)
	}
	if open := openTunnels(r.proxy); open != 0 {
		t.Errorf("the proxy holds %d connections after its drain; want none", open)
	}
	waitClosed(t, conn, reader)
	stand.waitDone(t)
}

// TestShutdownEndsACallThatOutlastsItsTime: a call that would run on past the drain's time is ended
// drainEnd before it, and its handler has returned once Shutdown has, which says that a call
// outlasted its time and not that a handler still runs.
func TestShutdownEndsACallThatOutlastsItsTime(t *testing.T) {
	r, _, registry := newCarriedRig(t, testRules())
	holdCalls(r)
	call := startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
	t.Cleanup(call.cancel)
	awaitCalls(t, registry, 1)
	ctx, cancel := context.WithTimeout(t.Context(), drainEnd+200*time.Millisecond)
	defer cancel()
	if err := r.proxy.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrStillAnswering) {
		t.Errorf("Shutdown with a call that outlasts its time = %v; want the time's end alone, with the call ended", err)
	}
	if open := gaugeValue(t, registry, "broker_airlock_carried_calls"); open != 0 {
		t.Errorf("%d calls are carried once Shutdown has returned; want none", open)
	}
	testwait.Receive(t, "the command's call to end", call.done)
}

// TestShutdownSaysThatAHandlerStillRuns: a handler that nothing ends, since the read it waits for does
// not heed its context. Shutdown returns when its time is over all the same, and its error says that a
// handler had not returned.
func TestShutdownSaysThatAHandlerStillRuns(t *testing.T) {
	r, watched, _ := newCarriedRig(t, testRules())
	read := watched.shut(t, "connection "+workerPlaceholder)
	call := startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)
	t.Cleanup(call.cancel)
	testwait.Receive(t, "the read of the CONNECT's grant to begin", read.arrived)
	ctx, cancel := context.WithTimeout(t.Context(), drainEnd+200*time.Millisecond)
	defer cancel()
	if err := r.proxy.Shutdown(ctx); !errors.Is(err, ErrStillAnswering) {
		t.Errorf("Shutdown with a handler that has not returned = %v; want %v in it", err, ErrStillAnswering)
	}
	read.open()
	testwait.Receive(t, "the command's call to end", call.done)
}

// TestShutdownWaitsForTheLineOfATunnelThePolicyEnded: a policy ends a tunnel, whose completion line was
// written as it opened, while the broker's log is slow to take the line of that end. A shutdown whose
// time is over before the line is written says that something still runs, though the tunnel is closed.
// One that has the time returns once the line is written, which takes the number after the completion
// line's: so the last number read after that shutdown covers it.
func TestShutdownWaitsForTheLineOfATunnelThePolicyEnded(t *testing.T) {
	var numbers atomic.Int64
	r := newRig(t, Options{Clock: fakeClock(), PolicyCompletions: answer.PolicyCompletions{Process: "process-1", Pod: "broker-1", Numbers: &numbers}})
	writing, write := make(chan struct{}, 1), make(chan struct{})
	written := sync.OnceFunc(func() { close(write) })
	t.Cleanup(written)
	r.logs.hold = func(record slog.Record) {
		if record.Message == unreadEndedMessage {
			writing <- struct{}{}
			<-write
		}
	}
	if opened, _, _ := r.connectRaw(net.JoinHostPort(echoHost, "443"), basic(workerPlaceholder)); opened.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT answered %d; want 200", opened.StatusCode)
	}
	awaitHeldUnder(t, r.proxy, 1, 1)
	if opened := r.logs.linesAtLeast(t, answer.PolicyCompletedMessage, 1); opened[0].fields["number"] != "1" {
		t.Fatalf("the CONNECT's completion line is %v; want number 1", opened[0].fields)
	}
	r.grants.activate(rulesOn(boundHost, echoHost))
	testwait.Receive(t, "the line of the tunnel's end to be under way", writing)

	ctx, cancel := context.WithTimeout(t.Context(), drainEnd+200*time.Millisecond)
	defer cancel()
	if err := r.proxy.Shutdown(ctx); !errors.Is(err, ErrStillAnswering) {
		t.Errorf("Shutdown with the line of an end still to be written = %v; want %v in it", err, ErrStillAnswering)
	}
	written()
	if err := r.proxy.Shutdown(testwait.Context(t)); err != nil {
		t.Errorf("Shutdown once the log takes the line = %v; want none", err)
	}
	ended := r.logs.lines(unreadEndedMessage)
	if len(ended) != 1 || ended[0].fields["code"] != codeHostNowBound || ended[0].fields["process"] != "process-1" || ended[0].fields["number"] != "2" {
		t.Errorf("as Shutdown returned the proxy had logged %v for the end; want one line, %s, of process-1 with number 2", ended, codeHostNowBound)
	}
	if last := numbers.Load(); last != 2 {
		t.Errorf("the last number after the shutdown is %d; want 2", last)
	}
}
