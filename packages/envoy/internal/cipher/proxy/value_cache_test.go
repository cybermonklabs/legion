// packages/envoy/internal/cipher/proxy/value_cache_test.go
//
// The rows of the value cache (value_cache.go): when a grant's real values leave this pod, what
// takes them out, and what the 407 of a request whose grant has ended says of that. Each row
// drives the rig's real proxy and reads the cache itself, under the cache's own lock, beside the
// broker_airlock_value_entries gauge the proxy sets on a registry of the row's own. A row that
// moves time hands the proxy a clocktest.Fake (fakeClock) and moves it; no row sleeps. The grant
// source is the rig's fake (fakeGrants), which answers a grant that has ended as
// requests.Machine.AirlockConnection does, naming the grant of a placeholder whose own row it found
// (endGrant); the rows of a real broker read a real requests.Machine (newProfileRig).
package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAThousandEndedGrantsLeaveTheValueCache: a grant's values leave the pod when a read of the
// grant's connection finds it ended, and a grant with an end leaves at it. A thousand grants that
// last until their sessions end are read, then each is revoked and a CONNECT of its own reads it
// ended: each such 407 says it took one entry out, and the count falls to its floor, the one grant
// still live, and to zero once that one ends too. A thousand grants with an end leave at it by the
// index on the proxy's clock, with no request and no read of any of them.
func TestAThousandEndedGrantsLeaveTheValueCache(t *testing.T) {
	const count = 1000
	t.Run("grants of a session's lifetime, each found ended by a connection read", func(t *testing.T) {
		r, registry := newCacheRig(t, Options{Clock: fakeClock()})
		ended := addCacheGrants(r, 'e', count, nil)
		live := addCacheGrants(r, 'l', 1, nil)[0]
		for _, g := range append(slices.Clone(ended), live) {
			takeValues(t, r, g)
		}
		if n := valueEntriesOf(t, registry); n != count+1 {
			t.Fatalf("broker_airlock_value_entries = %d after %d grants' reads; want %d", n, count+1, count+1)
		}
		for _, g := range ended {
			r.grants.endGrant(g.placeholder, g.id)
		}
		for _, g := range ended {
			before := valueEntriesOf(t, registry)
			answer, body := connectWith(t, r, g.placeholder)
			refusedEnded(t, "a CONNECT of ended grant "+g.id, answer, body, "1")
			if after := valueEntriesOf(t, registry); before-after != 1 {
				t.Fatalf("broker_airlock_value_entries went from %d to %d over the 407 that said it took one entry out; want one less", before, after)
			}
		}
		if got := heldGrants(r.proxy); !slices.Equal(got, []string{live.id}) {
			t.Fatalf("the cache holds %d grants after %d ended (%v); want the live %s alone", len(got), count, got[:min(len(got), 3)], live.id)
		}
		if n := valueEntriesOf(t, registry); n != 1 {
			t.Fatalf("broker_airlock_value_entries = %d with one grant live; want 1, its floor", n)
		}
		takeValues(t, r, live)
		if reads := r.grants.valueReads(live.id); reads != 1 {
			t.Fatalf("the live grant's values were read %d times; want once, the ended grants' removal leaving its entry alone", reads)
		}
		r.grants.endGrant(live.placeholder, live.id)
		answer, body := connectWith(t, r, live.placeholder)
		refusedEnded(t, "a CONNECT of the last grant once it ended", answer, body, "1")
		if got, n := heldGrants(r.proxy), valueEntriesOf(t, registry); len(got) != 0 || n != 0 {
			t.Fatalf("the cache holds %v and broker_airlock_value_entries = %d with no grant live; want nothing and 0", got, n)
		}
	})
	t.Run("grants with an end, which the index takes out at it", func(t *testing.T) {
		fake := fakeClock()
		r, registry := newCacheRig(t, Options{Clock: fake})
		ends := fake.Now().Add(15 * time.Minute)
		ending := addCacheGrants(r, 'x', count, &ends)
		live := addCacheGrants(r, 'l', 1, nil)[0]
		for _, g := range append(slices.Clone(ending), live) {
			takeValues(t, r, g)
		}
		reads := r.grants.connectionReads()
		fake.Set(ends.Add(-time.Nanosecond))
		if n := valueEntriesOf(t, registry); n != count+1 {
			t.Fatalf("broker_airlock_value_entries = %d a nanosecond before %d grants end; want %d", n, count, count+1)
		}
		fake.Set(ends)
		if got := heldGrants(r.proxy); !slices.Equal(got, []string{live.id}) {
			t.Fatalf("the cache holds %d grants at the end of %d of them; want the one with no end, %s, alone", len(got), count, live.id)
		}
		if n := valueEntriesOf(t, registry); n != 1 {
			t.Fatalf("broker_airlock_value_entries = %d at the end of %d grants; want 1", n, count)
		}
		if got := r.grants.connectionReads(); got != reads {
			t.Fatalf("the broker was read %d times to take the ended grants out; want none: their end is a time the proxy already holds", got-reads)
		}
	})
}

// TestARereadLeavesTheCountOfEntriesAsItIs: an entry whose values are read again after a reread of
// their name still counts once, and the end of its grant takes that one away.
func TestARereadLeavesTheCountOfEntriesAsItIs(t *testing.T) {
	r, registry := newCacheRig(t, Options{Clock: fakeClock()})
	g := addCacheGrants(r, 'e', 1, nil)[0]
	takeValues(t, r, g)
	r.proxy.DropName(workerName)
	takeValues(t, r, g)
	if reads, n := r.grants.valueReads(g.id), valueEntriesOf(t, registry); reads != 2 || n != 1 {
		t.Fatalf("after %d reads of one grant's values broker_airlock_value_entries = %d; want 1 after 2", reads, n)
	}
	r.grants.endGrant(g.placeholder, g.id)
	answer, body := connectWith(t, r, g.placeholder)
	refusedEnded(t, "a CONNECT of the ended grant", answer, body, "1")
	if n := valueEntriesOf(t, registry); n != 0 {
		t.Fatalf("broker_airlock_value_entries = %d once the grant ended; want 0", n)
	}
}

// TestAValueUnusedForAnHourLeaves: a grant that lasts until its session ends has no end of its own,
// so its entry leaves an hour after a request last took it, at that hour exactly and not a
// nanosecond before, with its values cleared; a use before the hour moves it. The grant's value is
// a stored one, which the proxy holds ten minutes from its read (storedRecheck): a use nine
// minutes on is answered from the held value with no read, and a use 59 minutes on reads the
// grant's values again into the same entry. Each use moves the hour. The grant's next request
// after the hour reads its values again, into a new entry and a new generation.
func TestAValueUnusedForAnHourLeaves(t *testing.T) {
	fake := fakeClock()
	r, registry := newCacheRig(t, Options{Clock: fake})
	client := r.client(workerPlaceholder)
	start := fake.Now()
	served(t, r, client, workerPlaceholder, "/v1/first")
	first := heldEntry(r.proxy, testGrantID)
	fake.Set(start.Add(9 * time.Minute))
	served(t, r, client, workerPlaceholder, "/v1/within")
	if reads := r.grants.valueReads(testGrantID); reads != 1 {
		t.Fatalf("AirlockValues ran %d times for two requests nine minutes apart; want once: the second is inside the stored value's ten-minute hold and reuses the held value", reads)
	}
	fake.Set(start.Add(59 * time.Minute))
	served(t, r, client, workerPlaceholder, "/v1/second")
	held := heldEntry(r.proxy, testGrantID)
	if held == nil || held != first {
		t.Fatal("the request 59 minutes after the first is held in another entry; want the first request's: the entry was used, not left")
	}
	if reads := r.grants.valueReads(testGrantID); reads != 2 {
		t.Fatalf("AirlockValues ran %d times for requests 59 minutes after the read; want twice: the stored value's ten-minute hold had passed, so the request read the grant again", reads)
	}
	used := fake.Now()

	fake.Set(used.Add(valueUnusedFor - time.Nanosecond))
	if heldEntry(r.proxy, testGrantID) != held || valueEntriesOf(t, registry) != 1 {
		t.Fatalf("the grant's entry left %s after its last use; want it held until a whole %s has passed", fake.Now().Sub(used), valueUnusedFor)
	}
	fake.Set(used.Add(valueUnusedFor))
	if heldEntry(r.proxy, testGrantID) != nil || valueEntriesOf(t, registry) != 0 {
		t.Fatalf("the grant's entry is held %s after its last use, broker_airlock_value_entries %d; want it gone and 0", valueUnusedFor, valueEntriesOf(t, registry))
	}
	if !cleared(held) {
		t.Fatal("the entry that left still holds the grant's values; want them cleared as it left")
	}

	served(t, r, client, workerPlaceholder, "/v1/third")
	if reads := r.grants.valueReads(testGrantID); reads != 3 {
		t.Fatalf("AirlockValues ran %d times; want three times: the request after the hour reads the grant's values again", reads)
	}
	if again := cachedGeneration(r.proxy, testGrantID); again <= held.gen {
		t.Fatalf("the request after the hour holds generation %d of the grant's entry; want a new one, after %d", again, held.gen)
	}
}

// TestAnAzureTokenEntryLeavesAtItsExpiry: an access token the proxy exchanged for an azure-login
// name is part of its grant's entry, counted with it, and leaves it at its own expiry while the
// entry stays. A token kept in its place before that expiry - an exchange made again within
// mintAgainBefore of it - is the one the entry holds then, and the first token's expiry takes
// nothing of it; it leaves at its own. The request after that exchanges a token again.
func TestAnAzureTokenEntryLeavesAtItsExpiry(t *testing.T) {
	fake := fakeClock()
	registry := metrics.New()
	r, stand := newAzureRig(t, Options{Clock: fake, ValueEntries: NewValueEntries(registry)})
	stand.Answers(azureRealAccess, azureNextAccess)
	start := fake.Now()
	_, body := tokenRequest(t, r, r.client(azureFederatedPlaceholder), azureFederatedPlaceholder)
	holder := placeholderTokenOf(t, body)
	firstExpiry := start.Add(azureLifetime * time.Second)
	if tokens := heldTokens(r.proxy, testGrantID); !slices.Equal(slices.Collect(maps.Values(tokens)), []string{azureRealAccess}) {
		t.Fatalf("the grant's entry holds the access tokens %v after the exchange; want the one it got", tokens)
	}
	if n := valueEntriesOf(t, registry); n != 1 {
		t.Fatalf("broker_airlock_value_entries = %d with one grant and its access token held; want 1: the token is part of its grant's entry", n)
	}

	client := r.client(azureFederatedPlaceholder)
	fake.Set(firstExpiry.Add(-mintAgainBefore + time.Second))
	served(t, r, client, holder, "/v1/subscriptions")
	if got := sentAuthorization(r); got != "Bearer "+azureNextAccess {
		t.Fatalf("the call within the first token's last five minutes carried %q; want the token of the second exchange", got)
	}
	secondExpiry := fake.Now().Add(azureLifetime * time.Second)

	fake.Set(firstExpiry)
	if tokens := heldTokens(r.proxy, testGrantID); !slices.Equal(slices.Collect(maps.Values(tokens)), []string{azureNextAccess}) {
		t.Fatalf("the grant's entry holds %v at the first token's expiry; want the token kept in its place, whose own expiry is %s", tokens, secondExpiry)
	}
	fake.Set(secondExpiry.Add(-time.Nanosecond))
	if tokens := heldTokens(r.proxy, testGrantID); len(tokens) != 1 {
		t.Fatalf("the grant's entry holds %v a nanosecond before the second token's expiry; want that token", tokens)
	}
	fake.Set(secondExpiry)
	if tokens := heldTokens(r.proxy, testGrantID); len(tokens) != 0 {
		t.Fatalf("the grant's entry holds %v at the second token's expiry; want no token", tokens)
	}
	if heldEntry(r.proxy, testGrantID) == nil || valueEntriesOf(t, registry) != 1 {
		t.Fatalf("the grant's entry left with its token, broker_airlock_value_entries %d; want the entry held and counted once, used under an hour ago", valueEntriesOf(t, registry))
	}

	served(t, r, client, holder, "/v1/subscriptions")
	if sent := stand.Exchanges(); len(sent) != 3 {
		t.Fatalf("the endpoint was sent %d exchanges; want a third for the call after the second token left", len(sent))
	}
	if tokens := heldTokens(r.proxy, testGrantID); len(tokens) != 1 {
		t.Fatalf("the grant's entry holds %v after the third exchange; want its token", tokens)
	}
}

// TestAValueHeldUnderAPolicyIsNotSpentUnderTheNext: the next policy generation changes only what its
// configuration binds the grant's name to, and so what a release of it mints. Its rules, its served
// secrets and the grant are as they were. The first request after the switch carries the value read
// under the new policy, however the process learned of it. Where the new policy releases nothing for
// the grant, the request is refused and nothing of it is sent. The control is
// proxy-held-value-outlives-its-policy (testdata/mutants).
func TestAValueHeldUnderAPolicyIsNotSpentUnderTheNext(t *testing.T) {
	const rebound = "the-value-of-the-next-binding"
	for _, m := range moves {
		t.Run(m.name, func(t *testing.T) {
			r := newRig(t, Options{})
			client := r.client(workerPlaceholder)
			carries := func(path, value string) {
				t.Helper()
				if answer, body, _ := onConnection(t, client, path, workerPlaceholder); answer.StatusCode != http.StatusOK {
					t.Fatalf("GET %s = %d %q; want 200", path, answer.StatusCode, body)
				}
				if got := sentAuthorization(r); got != "Bearer "+value {
					t.Errorf("GET %s carried %q; want %q", path, got, "Bearer "+value)
				}
			}
			carries("/v1/before", workerValue)
			r.grants.setValues(testGrantID, storedValues(workerName, rebound))
			carries("/v1/held", workerValue)
			m.move(r.grants, testRules())
			carries("/v1/after", rebound)

			r.grants.refuseValues(fmt.Errorf("%w: the new policy binds %s to nothing", requests.ErrGrantNotLive, workerName))
			m.move(r.grants, testRules())
			answer, body, _ := onConnection(t, client, "/v1/refused", workerPlaceholder)
			if answer.StatusCode != http.StatusProxyAuthRequired || answer.Header.Get(codeHeader) != codeGrantNotLive || answer.Header.Get(forwardedHeader) != "false" {
				t.Errorf("a request the new policy releases nothing for = %d %s, forwarded %s (%s); want 407 %s, not forwarded", answer.StatusCode, answer.Header.Get(codeHeader), answer.Header.Get(forwardedHeader), body, codeGrantNotLive)
			}
			if seen := r.requests(); len(seen) != 3 {
				t.Errorf("the service was sent %d requests; want the three the policies released a value for", len(seen))
			}
		})
	}
}

// TestAnAccessTokenExchangedUnderAPolicyIsNotSpentUnderTheNext: the same switch, and an access token
// the proxy exchanged a federated token of the policy before for. The first call after the switch has
// it exchanged again. The control is proxy-access-token-outlives-its-policy (testdata/mutants).
func TestAnAccessTokenExchangedUnderAPolicyIsNotSpentUnderTheNext(t *testing.T) {
	r, stand := newAzureRig(t, Options{})
	stand.Answers(azureRealAccess, azureNextAccess)
	client := r.client(azureFederatedPlaceholder)
	_, body := tokenRequest(t, r, client, azureFederatedPlaceholder)
	holder := placeholderTokenOf(t, body)
	carries := func(path, token string, exchanges int) {
		t.Helper()
		if answer, body := r.get(client, "https://"+boundHost+path, "Authorization", "Bearer "+holder); answer.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d %q; want 200", path, answer.StatusCode, body)
		}
		if got := sentAuthorization(r); got != "Bearer "+token {
			t.Errorf("GET %s carried %q; want %q", path, got, "Bearer "+token)
		}
		if sent := stand.Exchanges(); len(sent) != exchanges {
			t.Errorf("the endpoint was sent %d exchanges by GET %s; want %d", len(sent), path, exchanges)
		}
	}
	carries("/v1/held", azureRealAccess, 1)
	r.grants.activate(azureRules())
	carries("/v1/after", azureNextAccess, 2)
}

// TestARefusedExchangeLeavesNoAccessTokenEntry: a token request whose exchange the endpoint
// refuses leaves nothing in its grant's entry, whatever scope it names. The entry holds the one
// access token an exchange got; fifty token requests after it, each for a scope of its own, are
// refused by the endpoint, and so is one more of the scope the entry holds a token of. The entry
// holds that one token after them and nothing else, and the token is still swapped into a call
// with no exchange.
//
// The negative control: drop releaseAccess's take-out of a token that holds no value, as the proxy
// had it before, and the entry holds fifty-one tokens after the refusals.
func TestARefusedExchangeLeavesNoAccessTokenEntry(t *testing.T) {
	r, stand := newAzureRig(t, Options{})
	client := r.client(azureFederatedPlaceholder)
	_, body := tokenRequest(t, r, client, azureFederatedPlaceholder)
	holder := placeholderTokenOf(t, body)
	if n := accessSlots(r.proxy, testGrantID); n != 1 {
		t.Fatalf("the grant's entry holds %d access tokens after one exchange; want 1", n)
	}

	stand.Refuse(http.StatusBadRequest)
	const refused = 50
	for i := range refused {
		form := tokenForm(azureFederatedPlaceholder)
		form.Set("scope", fmt.Sprintf("https://scope-%02d.example.com/.default", i))
		if answer, body := tokenRequestAt(t, r, client, azureTokenPath, form); answer.StatusCode != http.StatusBadRequest {
			t.Fatalf("token request %d answered %d %q; want the endpoint's own 400", i, answer.StatusCode, body)
		}
	}
	if answer, body := tokenRequest(t, r, client, azureFederatedPlaceholder); answer.StatusCode != http.StatusBadRequest {
		t.Fatalf("the token request of the held scope answered %d %q; want the endpoint's own 400", answer.StatusCode, body)
	}
	if sent := stand.Exchanges(); len(sent) != refused+2 {
		t.Fatalf("the endpoint was sent %d exchanges; want the first and the %d it refused", len(sent), refused+1)
	}
	if n, tokens := accessSlots(r.proxy, testGrantID), heldTokens(r.proxy, testGrantID); n != 1 || len(tokens) != 1 {
		t.Fatalf("the grant's entry holds %d access tokens, %d of them with a value, after %d refused exchanges of scopes of their own; want the one it held before them", n, len(tokens), refused)
	}

	stand.Refuse(0)
	if answer, body := r.get(client, "https://"+boundHost+"/v1/subscriptions", "Authorization", "Bearer "+holder); answer.StatusCode != http.StatusOK {
		t.Fatalf("the call with the held token's placeholder answered %d %q; want 200", answer.StatusCode, body)
	}
	if got := sentAuthorization(r); got != "Bearer "+azureRealAccess {
		t.Fatalf("the call carried %q; want the token the entry held", got)
	}
	if sent := stand.Exchanges(); len(sent) != refused+2 {
		t.Fatalf("the endpoint was sent %d exchanges after the call; want none for it", len(sent)-refused-2)
	}
}

// TestAMissScansNoOtherGrantsEntry: the request that makes a grant's entry reads no other grant's.
// A thousand grants are read, the clock's reading is stepped past their end, and fires no timer,
// as a step of a machine's wall clock fires none of Go's; then a request of another grant misses.
// Every one of the thousand is still there after it, untouched, until the index's own timer
// takes them out, at the moment it was armed for. A miss that swept the cache for ended grants
// would have taken all of them out itself.
func TestAMissScansNoOtherGrantsEntry(t *testing.T) {
	const others = 1000
	fake := fakeClock()
	r, registry := newCacheRig(t, Options{Clock: fake})
	ends := fake.Now().Add(15 * time.Minute)
	ending := addCacheGrants(r, 'o', others, &ends)
	for _, g := range ending {
		takeValues(t, r, g)
	}
	uses := entryUses(r.proxy)

	fake.StepWall(15 * time.Minute)
	if answer, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/miss", "Authorization", "Bearer "+workerPlaceholder); answer.StatusCode != http.StatusOK {
		t.Fatalf("the request of a grant the cache holds nothing of = %d %q; want 200", answer.StatusCode, body)
	}
	after := entryUses(r.proxy)
	if _, made := after[testGrantID]; !made || len(after) != others+1 {
		t.Fatalf("the cache holds %d entries after the miss, the missed grant's made %v; want the %d others and it", len(after), made, others)
	}
	for _, g := range ending {
		if !after[g.id].Equal(uses[g.id]) {
			t.Fatalf("grant %s's entry was last used at %s after the miss; want %s, untouched by another grant's request", g.id, after[g.id], uses[g.id])
		}
		if reads := r.grants.valueReads(g.id); reads != 1 {
			t.Fatalf("grant %s's values were read %d times; want once, the miss reading nothing of it", g.id, reads)
		}
	}
	if n := valueEntriesOf(t, registry); n != others+1 {
		t.Fatalf("broker_airlock_value_entries = %d after the miss; want %d", n, others+1)
	}

	fake.Advance(15 * time.Minute)
	if got := heldGrants(r.proxy); !slices.Equal(got, []string{testGrantID}) {
		t.Fatalf("the cache holds %d grants once the index's timer fired at the others' end; want the missed grant alone", len(got))
	}
	if n := valueEntriesOf(t, registry); n != 1 {
		t.Fatalf("broker_airlock_value_entries = %d once the others left; want 1", n)
	}
}

// TestAnOldGenerationCannotEvictItsReplacement: an entry of a grant is one generation of it, and
// nothing that belongs to an older generation takes out a newer one. A read that began before the
// replacement was made and finds the grant ended takes nothing out and says so; a read that
// begins after it takes it out. A read of an older generation's values that completes after that
// generation left holds its answer nowhere, and the replacement keeps its own. The deadline of the
// older generation, and a reread of the grant's name, take nothing of the replacement.
func TestAnOldGenerationCannotEvictItsReplacement(t *testing.T) {
	const second = placeholder.Prefix + "secondsecondsecondsecondsecond01"
	both := func(r *rig) {
		connection := testConnection()
		connection.Names = map[string]requests.AirlockGrantName{workerName: {Slots: map[string]string{requests.SlotValue: second}}}
		r.grants.setConnection(second, connection)
	}
	t.Run("a read begun before the replacement finds the grant ended", func(t *testing.T) {
		fake := fakeClock()
		r, gated, registry := newGatedRig(t, Options{Clock: fake})
		both(r)
		client := r.client(workerPlaceholder)
		served(t, r, client, workerPlaceholder, "/v1/first")
		first := heldEntry(r.proxy, testGrantID)
		fake.Advance(valueUnusedFor)
		if heldEntry(r.proxy, testGrantID) != nil {
			t.Fatal("the first generation is held an hour unused; the row cannot make a replacement")
		}

		gate := gated.shut(t, "connection "+workerPlaceholder)
		done := r.callInBackground(client, http.MethodGet, "https://"+boundHost+"/v1/held", "", "Authorization", "Bearer "+workerPlaceholder)
		testwait.Receive(t, "the held request's read of its grant to begin", gate.arrived)
		served(t, r, r.client(second), second, "/v1/replacement")
		replacement := heldEntry(r.proxy, testGrantID)
		if replacement == nil || replacement.gen <= first.gen {
			t.Fatalf("the grant's entry after the second placeholder's request is of generation %d; want a new one, after %d", cachedGeneration(r.proxy, testGrantID), first.gen)
		}

		r.grants.endGrant(workerPlaceholder, testGrantID)
		gate.open()
		got := testwait.Receive(t, "the held request to be answered", done)
		if got.err != nil {
			t.Fatalf("the held request: %v", got.err)
		}
		refusedEnded(t, "the request whose read began before the replacement", got.answer, got.body, "")
		if heldEntry(r.proxy, testGrantID) != replacement || cleared(replacement) || valueEntriesOf(t, registry) != 1 {
			t.Fatalf("the replacement left with the older read's answer (broker_airlock_value_entries %d); want it held whole", valueEntriesOf(t, registry))
		}

		answer, body := r.get(client, "https://"+boundHost+"/v1/after", "Authorization", "Bearer "+workerPlaceholder)
		refusedEnded(t, "the request whose read began after the replacement", answer, body, "1")
		if heldEntry(r.proxy, testGrantID) != nil || !cleared(replacement) || valueEntriesOf(t, registry) != 0 {
			t.Fatalf("the replacement is held after a read begun after it found the grant ended (broker_airlock_value_entries %d); want it gone and cleared", valueEntriesOf(t, registry))
		}
	})
	t.Run("a values read completing after its generation left", func(t *testing.T) {
		const ender = placeholder.Prefix + "enderenderenderenderenderender01"
		const replaced, late = "the-replacement-generation-value", "the-value-the-late-read-answered"
		r, gated, registry := newGatedRig(t, Options{Clock: fakeClock()})
		both(r)
		gate := gated.shut(t, "values "+testGrantID)
		done := r.callInBackground(r.client(workerPlaceholder), http.MethodGet, "https://"+boundHost+"/v1/held", "", "Authorization", "Bearer "+workerPlaceholder)
		testwait.Receive(t, "the first generation's read of the grant's values to begin", gate.arrived)
		first := heldEntry(r.proxy, testGrantID)
		if got := valueEntriesOf(t, registry); got != 0 {
			t.Fatalf("broker_airlock_value_entries = %d while the first acquisition is pending; want 0", got)
		}

		r.grants.endGrant(ender, testGrantID)
		answer, body := connectWith(t, r, ender)
		refusedEnded(t, "a CONNECT whose read found the grant ended", answer, body, "")
		r.grants.setValues(testGrantID, storedValues(workerName, replaced))
		served(t, r, r.client(second), second, "/v1/replacement")
		replacement := heldEntry(r.proxy, testGrantID)

		r.grants.setValues(testGrantID, storedValues(workerName, late))
		gate.open()
		got := testwait.Receive(t, "the held request to be answered", done)
		if got.err != nil || got.answer.StatusCode != http.StatusOK {
			t.Fatalf("the held request = %v, %v; want 200 with the values its own read answered", got.answer, got.err)
		}
		if heldValue(replacement) != replaced || !cleared(first) || heldEntry(r.proxy, testGrantID) != replacement || valueEntriesOf(t, registry) != 1 {
			t.Fatalf("after the late read the replacement holds %q, the first generation cleared %v; want %q and true, one entry", heldValue(replacement), cleared(first), replaced)
		}
		reads := r.grants.valueReads(testGrantID)
		served(t, r, r.client(second), second, "/v1/after")
		if r.grants.valueReads(testGrantID) != reads {
			t.Fatal("the replacement's next request read the grant's values again; want it answered from the replacement")
		}
		if got := sentAuthorization(r); got != "Bearer "+replaced {
			t.Fatalf("the replacement's next request carried %q; want the replacement's own value", got)
		}
	})
	t.Run("the older generation's deadline and a reread of the name", func(t *testing.T) {
		fake := fakeClock()
		r, registry := newCacheRig(t, Options{Clock: fake})
		client := r.client(workerPlaceholder)
		start := fake.Now()
		served(t, r, client, workerPlaceholder, "/v1/first")
		fake.Set(start.Add(10 * time.Minute))
		r.grants.endGrant(workerPlaceholder, testGrantID)
		answer, body := r.get(client, "https://"+boundHost+"/v1/ended", "Authorization", "Bearer "+workerPlaceholder)
		refusedEnded(t, "the request that found the grant ended", answer, body, "1")

		fake.Set(start.Add(20 * time.Minute))
		r.grants.liveAgain(workerPlaceholder)
		served(t, r, client, workerPlaceholder, "/v1/again")
		replacement := heldEntry(r.proxy, testGrantID)

		fake.Set(start.Add(valueUnusedFor))
		if heldEntry(r.proxy, testGrantID) != replacement {
			t.Fatalf("the replacement left at the first generation's hour, %s; want it held until its own", fake.Now())
		}
		r.proxy.DropName(workerName)
		if heldEntry(r.proxy, testGrantID) != replacement || valueEntriesOf(t, registry) != 1 {
			t.Fatal("a reread of the grant's name took the replacement's entry out; want the name's value dropped and the entry kept")
		}
		fake.Set(start.Add(20*time.Minute + valueUnusedFor))
		if heldEntry(r.proxy, testGrantID) != nil || valueEntriesOf(t, registry) != 0 {
			t.Fatal("the replacement is held an hour after its last use; want it gone")
		}
	})
}

// TestAnEndedRequestReportsOnlyCompletedValueRemoval: the 407 of a request whose read found its
// grant ended says, in Cipher-Proxy-Values-Removed, how many entries that read took out of the
// cache, and the removal has finished when the command reads it: the entry is gone, its values
// cleared and the gauge less by that count. A request that took nothing out - the next one on the
// same connection, one of a grant this pod never read, one after a watch read took the entry out -
// says nothing. Nor does a service's own header of that name ever reach the command. The rows of a
// real broker end a grant by revocation, by the end of its enrollment and by expiry.
func TestAnEndedRequestReportsOnlyCompletedValueRemoval(t *testing.T) {
	t.Run("one removal before the 407, and none on the next request", func(t *testing.T) {
		r, registry := newCacheRig(t, Options{Clock: fakeClock()})
		client := r.client(workerPlaceholder)
		served(t, r, client, workerPlaceholder, "/v1/first")
		held := heldEntry(r.proxy, testGrantID)
		r.grants.endGrant(workerPlaceholder, testGrantID)

		before := valueEntriesOf(t, registry)
		answer, body, reused := onConnection(t, client, "/v1/second", workerPlaceholder)
		after, left := valueEntriesOf(t, registry), heldGrants(r.proxy)
		if !reused {
			t.Fatal("the request after the grant ended opened a new connection; want it on the connection the first request used")
		}
		refusedEnded(t, "the request whose read found the grant ended", answer, body, "1")
		if before-after != 1 || len(left) != 0 || !cleared(held) {
			t.Fatalf("as the 407 saying one entry was taken out arrived, broker_airlock_value_entries went from %d to %d and the cache held %v, its values cleared %v; want one less, nothing and true", before, after, left, cleared(held))
		}

		answer, body, reused = onConnection(t, client, "/v1/third", workerPlaceholder)
		if !reused {
			t.Fatal("the repeated request opened a new connection; want it on the one connection")
		}
		refusedEnded(t, "the repeated request", answer, body, "")
		answer, body = connectWith(t, r, workerPlaceholder)
		refusedEnded(t, "a CONNECT of the ended grant", answer, body, "")
		if n := valueEntriesOf(t, registry); n != 0 {
			t.Fatalf("broker_airlock_value_entries = %d after the repeated refusals; want 0", n)
		}
	})
	t.Run("none for a grant this pod never read", func(t *testing.T) {
		r, registry := newCacheRig(t, Options{Clock: fakeClock()})
		r.grants.endGrant(workerPlaceholder, testGrantID)
		answer, body := connectWith(t, r, workerPlaceholder)
		refusedEnded(t, "a CONNECT of an ended grant this pod never read", answer, body, "")
		if n := valueEntriesOf(t, registry); n != 0 {
			t.Fatalf("broker_airlock_value_entries = %d; want 0", n)
		}
	})
	t.Run("none after a failed value acquisition", func(t *testing.T) {
		r, registry := newCacheRig(t, Options{Clock: fakeClock()})
		r.grants.refuseValues(databaseDown)
		if _, err := r.proxy.valuesFor(t.Context(), testConnection()); !errors.Is(err, databaseDown) {
			t.Fatalf("the failed acquisition answered %v; want its read error", err)
		}
		before := valueEntriesOf(t, registry)
		if before != 0 {
			t.Errorf("broker_airlock_value_entries = %d after a failed first acquisition; want 0", before)
		}
		r.grants.endGrant(workerPlaceholder, testGrantID)
		answer, body := connectWith(t, r, workerPlaceholder)
		refusedEnded(t, "an ended grant whose value acquisition failed", answer, body, "")
		if after := valueEntriesOf(t, registry); after != before || after != 0 {
			t.Fatalf("broker_airlock_value_entries went from %d to %d; want no counted entry or removal", before, after)
		}
	})
	t.Run("a watch read takes the entry out, and the request after it says none", func(t *testing.T) {
		r, registry := newCacheRig(t, Options{Clock: fakeClock()})
		r.answerWith(func(_ http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
			<-request.Context().Done()
			return true
		})
		held := r.callInBackground(r.client(workerPlaceholder), http.MethodGet, "https://"+boundHost+"/v1/long-poll", "", "Authorization", "Bearer "+workerPlaceholder)
		r.awaitSent(t, "the long poll to reach the service")
		entry := heldEntry(r.proxy, testGrantID)
		r.grants.endGrant(workerPlaceholder, testGrantID)
		r.watchTick(t)
		got := testwait.Receive(t, "the long poll to be ended once its watch read the grant ended", held)
		if got.err != nil || got.answer.StatusCode != http.StatusProxyAuthRequired {
			t.Fatalf("the long poll = %v, %v; want the 407 of its grant's end", got.answer, got.err)
		}
		if heldEntry(r.proxy, testGrantID) != nil || !cleared(entry) || valueEntriesOf(t, registry) != 0 {
			t.Fatalf("the grant's entry is held after its watch read found it ended (broker_airlock_value_entries %d); want it gone and cleared", valueEntriesOf(t, registry))
		}
		answer, body := connectWith(t, r, workerPlaceholder)
		refusedEnded(t, "a CONNECT after the watch took the entry out", answer, body, "")
	})
	t.Run("a service's own header of that name never reaches the command", func(t *testing.T) {
		r, registry := newCacheRig(t, Options{Clock: fakeClock()})
		r.answerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
			w.Header().Set(valuesRemovedHeader, "7")
			w.Header().Set("Link", "</style.css>; rel=preload")
			w.WriteHeader(http.StatusEarlyHints)
			w.Header().Set(valuesRemovedHeader, "7")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "a service answering with the proxy's removal header")
			return true
		})
		var early [][]string
		trace := &httptrace.ClientTrace{Got1xxResponse: func(code int, header textproto.MIMEHeader) error {
			early = append(early, header.Values(valuesRemovedHeader))
			return nil
		}}
		request, err := newRequest(httptrace.WithClientTrace(testwait.Context(t), trace), http.MethodGet, "https://"+boundHost+"/v1/spoof", "", "Authorization", "Bearer "+workerPlaceholder)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := r.client(workerPlaceholder).Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body := bodyOf(t, answer)
		if len(early) != 1 || len(early[0]) != 0 {
			t.Errorf("[%s] the service's informational answers reached the command with %s %v; want one, carrying none", r.protocol, valuesRemovedHeader, early)
		}
		if answer.StatusCode != http.StatusOK || answer.Header.Get(forwardedHeader) != "true" || answer.Header.Values(valuesRemovedHeader) != nil {
			t.Errorf("[%s] the final answer = %d, %s %q, %s %q (%s); want the service's 200, true and none", r.protocol, answer.StatusCode, forwardedHeader, answer.Header.Get(forwardedHeader), valuesRemovedHeader, answer.Header.Values(valuesRemovedHeader), body)
		}
		if heldEntry(r.proxy, testGrantID) == nil || valueEntriesOf(t, registry) != 1 {
			t.Errorf("a service's header took the grant's entry out (broker_airlock_value_entries %d); want it held", valueEntriesOf(t, registry))
		}
	})
	t.Run("a plain answer of an unbound host carries no header of that name", func(t *testing.T) {
		const plainHost = "plain.example.net"
		r, registry := newCacheRig(t, Options{Clock: fakeClock()})
		served(t, r, r.client(workerPlaceholder), workerPlaceholder, "/v1/first")
		service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(valuesRemovedHeader, "7")
			w.Header().Set("Link", "</style.css>; rel=preload")
			w.WriteHeader(http.StatusEarlyHints)
			w.Header().Set(valuesRemovedHeader, "7")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "a plain service answering with the proxy's removal header")
		}))
		t.Cleanup(service.Close)
		r.addresses[plainHost] = []netip.Addr{netip.MustParseAddr("93.184.216.37")}
		r.dialTo[net.JoinHostPort(plainHost, "80")] = service.Listener.Addr().String()
		var early [][]string
		trace := &httptrace.ClientTrace{Got1xxResponse: func(_ int, header textproto.MIMEHeader) error {
			early = append(early, header.Values(valuesRemovedHeader))
			return nil
		}}
		request, err := newRequest(httptrace.WithClientTrace(testwait.Context(t), trace), http.MethodGet, "http://"+plainHost+"/plain", "")
		if err != nil {
			t.Fatal(err)
		}
		answer, err := r.client(workerPlaceholder).Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body := bodyOf(t, answer)
		if len(early) != 1 || len(early[0]) != 0 {
			t.Errorf("the plain service's informational answers reached the command with %s %v; want one, carrying none", valuesRemovedHeader, early)
		}
		if answer.StatusCode != http.StatusOK || answer.Header.Values(valuesRemovedHeader) != nil || !strings.Contains(body, "a plain service answering") {
			t.Errorf("the plain answer = %d, %s %q (%s); want the service's own 200 and none", answer.StatusCode, valuesRemovedHeader, answer.Header.Values(valuesRemovedHeader), body)
		}
		if heldEntry(r.proxy, testGrantID) == nil || valueEntriesOf(t, registry) != 1 {
			t.Errorf("a plain service's header took the grant's entry out (broker_airlock_value_entries %d); want it held", valueEntriesOf(t, registry))
		}
	})
	for _, end := range []struct {
		name string
		end  func(t *testing.T, pr *profileRig, grantID string)
	}{
		{"a real broker's grant revoked", func(t *testing.T, pr *profileRig, grantID string) {
			if err := pr.grants.machine.Load().RevokeGrant(t.Context(), grantID, pr.enrollmentID, nil); err != nil {
				t.Fatalf("RevokeGrant(%s): %v", grantID, err)
			}
		}},
		{"a real broker's grant whose enrollment ended", func(t *testing.T, pr *profileRig, _ string) {
			if _, err := pr.st.Pool.Exec(t.Context(), `update enrollments set revoked_at=now() where id=$1`, pr.enrollmentID); err != nil {
				t.Fatalf("end enrollment %s: %v", pr.enrollmentID, err)
			}
		}},
		{"a real broker's grant expired", func(t *testing.T, pr *profileRig, grantID string) {
			if _, err := pr.st.Pool.Exec(t.Context(), `update grants set expires_at=now() - interval '1 minute' where id=$1`, grantID); err != nil {
				t.Fatalf("expire grant %s: %v", grantID, err)
			}
		}},
	} {
		t.Run(end.name, func(t *testing.T) {
			registry := metrics.New()
			pr := newProfileRig(t, readProfile("", readOnly, `[{"method": "GET", "pathPrefix": "/repos/"}]`), readWorld(), Options{ValueEntries: NewValueEntries(registry)})
			grantID, released := pr.grant(t, profileName, profileTarget)
			holder := placeholderOf(t, released, profileName, requests.SlotGitHubPrefix+"ada")
			client := pr.client(released.ProxyPassword)
			if answer, body := pr.get(client, "https://"+boundHost+profileRepository, "Authorization", "Bearer "+holder); answer.StatusCode != http.StatusOK {
				t.Fatalf("GET %s through the proxy = %d %s; want 200", profileRepository, answer.StatusCode, body)
			}
			if n := valueEntriesOf(t, registry); n != 1 {
				t.Fatalf("broker_airlock_value_entries = %d after the grant's first call; want 1", n)
			}
			end.end(t, pr, grantID)
			answer, body, reused := onConnection(t, client, profileRepository, holder)
			if !reused {
				t.Fatal("the request after the grant ended opened a new connection; want it on the connection of the first call")
			}
			refusedEnded(t, "the request after "+end.name, answer, body, "1")
			if n := valueEntriesOf(t, registry); n != 0 {
				t.Fatalf("broker_airlock_value_entries = %d as the 407 saying one entry was taken out arrived; want 0", n)
			}
			answer, body, _ = onConnection(t, client, profileRepository, holder)
			refusedEnded(t, "the request after that", answer, body, "")
		})
	}
}

func TestAFailedValueAcquisitionCanBeRetried(t *testing.T) {
	r, registry := newCacheRig(t, Options{Clock: fakeClock()})
	r.grants.refuseValues(databaseDown)
	if _, err := r.proxy.valuesFor(t.Context(), testConnection()); !errors.Is(err, databaseDown) {
		t.Fatalf("the failed acquisition answered %v; want its read error", err)
	}
	if got := valueEntriesOf(t, registry); got != 0 {
		t.Fatalf("broker_airlock_value_entries = %d after failure; want 0", got)
	}
	r.grants.refuseValues(nil)
	takeValues(t, r, cacheGrant{id: testGrantID, placeholder: workerPlaceholder})
	takeValues(t, r, cacheGrant{id: testGrantID, placeholder: workerPlaceholder})
	if got, reads := valueEntriesOf(t, registry), r.grants.valueReads(testGrantID); got != 1 || reads != 2 {
		t.Fatalf("after retry and reuse: broker_airlock_value_entries = %d, value reads = %d; want 1 and 2", got, reads)
	}
}

// TestAFailedRefreshForgetsTheValuesAndTheirCount: a refresh that fails forgets the values the entry
// held (valueCache.forget), and broker_airlock_value_entries stops counting the entry, which stays.
// The read after that is a new generation of the grant, as every read after a kept one is
// (valueCache.advance), in the same entry, and it is counted once again. A grant that ends while its
// entry holds nothing takes no values out.
//
// The negative controls: forget leaving the count as it was, and the gauge counts the empty entry;
// forget making the entry read as never kept, and the read after it begins no new generation.
func TestAFailedRefreshForgetsTheValuesAndTheirCount(t *testing.T) {
	fake := fakeClock()
	r, registry := newCacheRig(t, Options{Clock: fake})
	grant := cacheGrant{id: testGrantID, placeholder: workerPlaceholder}
	takeValues(t, r, grant)
	if n := valueEntriesOf(t, registry); n != 1 {
		t.Fatalf("broker_airlock_value_entries = %d after the grant's first read; want 1", n)
	}
	held := heldEntry(r.proxy, testGrantID)
	refreshFails := func() {
		t.Helper()
		fake.Advance(storedRecheck)
		r.grants.refuseValues(databaseDown)
		for range 2 {
			if _, err := r.proxy.valuesFor(t.Context(), testConnection()); !errors.Is(err, databaseDown) {
				t.Fatalf("a refresh ten minutes after the read answered %v; want its read error", err)
			}
			if heldEntry(r.proxy, testGrantID) != held || heldValue(held) != "" || valueEntriesOf(t, registry) != 0 {
				t.Fatalf("after a failed refresh the entry holds %q, broker_airlock_value_entries %d; want the entry kept with no value, and 0", heldValue(held), valueEntriesOf(t, registry))
			}
		}
		r.grants.refuseValues(nil)
	}

	refreshFails()
	forgotten := cachedGeneration(r.proxy, testGrantID)
	takeValues(t, r, grant)
	if heldEntry(r.proxy, testGrantID) != held || heldValue(held) != workerValue || valueEntriesOf(t, registry) != 1 {
		t.Fatalf("after the next read the entry holds %q, broker_airlock_value_entries %d; want the same entry with %q, and 1", heldValue(held), valueEntriesOf(t, registry), workerValue)
	}
	if again := cachedGeneration(r.proxy, testGrantID); again <= forgotten {
		t.Fatalf("the read after the forgotten generation holds generation %d; want a new one, after %d", again, forgotten)
	}

	refreshFails()
	r.grants.endGrant(workerPlaceholder, testGrantID)
	answer, body := connectWith(t, r, workerPlaceholder)
	refusedEnded(t, "the grant whose values a failed refresh forgot", answer, body, "")
	if n := valueEntriesOf(t, registry); n != 0 {
		t.Fatalf("broker_airlock_value_entries = %d once that grant ended; want 0", n)
	}
}

// TestAShutdownLeavesNoValueHeld: the proxy's shutdown ends what it held for every grant: each
// entry leaves the cache with its values cleared, the gauge reads 0, and the cache's timer is no
// longer armed. A read of a grant's values after the shutdown, a request still running then, holds
// nothing in the cache either.
func TestAShutdownLeavesNoValueHeld(t *testing.T) {
	fake := fakeClock()
	r, registry := newCacheRig(t, Options{Clock: fake})
	start := fake.Now()
	served(t, r, r.client(workerPlaceholder), workerPlaceholder, "/v1/first")
	others := addCacheGrants(r, 's', 2, nil)
	for _, g := range others {
		takeValues(t, r, g)
	}
	var held []*grantValues
	for _, id := range []string{testGrantID, others[0].id, others[1].id} {
		held = append(held, heldEntry(r.proxy, id))
	}
	if n := valueEntriesOf(t, registry); n != len(held) || !slices.Contains(fake.Armed(), start.Add(valueUnusedFor)) {
		t.Fatalf("broker_airlock_value_entries = %d and the clock holds %v before the shutdown; want %d and the cache's timer at %s", n, fake.Armed(), len(held), start.Add(valueUnusedFor))
	}

	if err := r.proxy.Shutdown(testwait.Context(t)); err != nil {
		t.Fatalf("the proxy's shutdown: %v", err)
	}
	if got, n := heldGrants(r.proxy), valueEntriesOf(t, registry); len(got) != 0 || n != 0 {
		t.Fatalf("after the shutdown the cache holds %v and broker_airlock_value_entries = %d; want nothing and 0", got, n)
	}
	for i, entry := range held {
		if !cleared(entry) {
			t.Fatalf("entry %d still holds its grant's values after the shutdown; want them cleared", i)
		}
	}
	if armed := fake.Armed(); slices.Contains(armed, start.Add(valueUnusedFor)) {
		t.Fatalf("the clock holds %v after the shutdown; want the cache's timer stopped", armed)
	}

	takeValues(t, r, others[0])
	if got, n := heldGrants(r.proxy), valueEntriesOf(t, registry); len(got) != 0 || n != 0 {
		t.Fatalf("a read after the shutdown left %v in the cache, broker_airlock_value_entries %d; want nothing and 0", got, n)
	}
}

// TestAnUnknownPlaceholderCannotReportOrCauseEviction: only a read that resolved a placeholder to
// its own row names a grant, so nothing else takes a grant's entry out or says it did. A CONNECT
// with a placeholder no row holds, the grant's own placeholder answered with no grant named, and a
// request that still carries an ended grant's placeholder after the swap, whose refusal names that
// grant from the placeholder's leftover row, each take nothing out and carry no
// Cipher-Proxy-Values-Removed.
func TestAnUnknownPlaceholderCannotReportOrCauseEviction(t *testing.T) {
	r, registry := newCacheRig(t, Options{Clock: fakeClock()})
	client := r.client(workerPlaceholder)
	served(t, r, client, workerPlaceholder, "/v1/first")
	other := addCacheGrants(r, 'h', 1, nil)[0]
	takeValues(t, r, other)
	generations := map[string]uint64{testGrantID: cachedGeneration(r.proxy, testGrantID), other.id: cachedGeneration(r.proxy, other.id)}
	unchanged := func(t *testing.T, what string) {
		t.Helper()
		for id, generation := range generations {
			if got := cachedGeneration(r.proxy, id); got != generation {
				t.Fatalf("after %s grant %s's entry is of generation %d; want %d, untouched", what, id, got, generation)
			}
		}
		if n := valueEntriesOf(t, registry); n != len(generations) {
			t.Fatalf("after %s broker_airlock_value_entries = %d; want %d", what, n, len(generations))
		}
	}

	answer, body := connectWith(t, r, placeholder.Prefix+"unknownunknownunknownunknown0001")
	refusedEnded(t, "a CONNECT with a placeholder no row holds", answer, body, "")
	unchanged(t, "a placeholder no row holds")

	r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
	answer, body = connectWith(t, r, workerPlaceholder)
	refusedEnded(t, "a CONNECT of the grant's placeholder that names no grant", answer, body, "")
	answer, body, _ = onConnection(t, client, "/v1/second", workerPlaceholder)
	refusedEnded(t, "a request of the grant's placeholder that names no grant", answer, body, "")
	unchanged(t, "a refusal naming no grant")

	r.grants.liveAgain(workerPlaceholder)
	r.grants.endGrant(other.placeholder, other.id)
	answer, body = r.get(client, "https://"+boundHost+"/v1/left", "Authorization", "Bearer "+workerPlaceholder, "X-Other", other.placeholder)
	if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != codePlaceholderLeft || answer.Header.Values(valuesRemovedHeader) != nil {
		t.Fatalf("a request carrying an ended grant's placeholder after the swap = %d, %s %q, %s %q (%s); want 403 %s and none", answer.StatusCode, codeHeader, answer.Header.Get(codeHeader), valuesRemovedHeader, answer.Header.Values(valuesRemovedHeader), body, codePlaceholderLeft)
	}
	unchanged(t, "a leftover placeholder of an ended grant")
}

// newCacheRig is newRig with the proxy's broker_airlock_value_entries on a registry of the row's
// own.
func newCacheRig(t *testing.T, o Options) (*rig, *metrics.Registry) {
	t.Helper()
	registry := metrics.New()
	o.ValueEntries = NewValueEntries(registry)
	return newRig(t, o), registry
}

// valueEntriesOf is registry's broker_airlock_value_entries (gaugeValue).
func valueEntriesOf(t *testing.T, registry *metrics.Registry) int {
	t.Helper()
	return gaugeValue(t, registry, "broker_airlock_value_entries")
}

// cacheGrant is one grant a cache row adds to the fake: its id, and the placeholder that opens it.
type cacheGrant struct{ id, placeholder string }

// addCacheGrants adds n grants of the rig's one name to the fake, each of an enrollment of its own
// and with ends as its end, nil for a grant that lasts until its session ends. mark tells the
// grants of one call from another's.
func addCacheGrants(r *rig, mark byte, n int, ends *time.Time) []cacheGrant {
	grants := make([]cacheGrant, n)
	for i := range grants {
		g := cacheGrant{id: fmt.Sprintf("grant-%c%07d", mark, i), placeholder: fmt.Sprintf("%s%c%031d", placeholder.Prefix, mark, i)}
		r.grants.setConnection(g.placeholder, requests.AirlockConnection{
			GrantID: g.id, EnrollmentID: "enrollment-" + g.id, RequestID: "request-" + g.id, Issue: testIssue,
			SessionID: testSession, RuntimeID: testRuntime, Expires: ends,
			Names: map[string]requests.AirlockGrantName{workerName: {Slots: map[string]string{requests.SlotValue: g.placeholder}}},
		})
		r.grants.setValues(g.id, storedValues(workerName, workerValue))
		grants[i] = g
	}
	return grants
}

// takeValues is a request's read of g's values on this pod (valuesFor), with the connection the
// broker answers g's placeholder with, as serveBound makes it once that read has answered.
func takeValues(t *testing.T, r *rig, g cacheGrant) {
	t.Helper()
	connection, err := r.grants.AirlockConnection(t.Context(), g.placeholder)
	if err != nil {
		t.Fatalf("the connection of grant %s: %v", g.id, err)
	}
	if _, err := r.proxy.valuesFor(t.Context(), connection); err != nil {
		t.Fatalf("the values of grant %s: %v", g.id, err)
	}
}

// endGrant is the broker's answer for placeholder from here on once its grant, grantID, has ended:
// a refusal that names the grant, as requests.Machine.AirlockConnection names the grant of a
// placeholder whose own row it found.
func (f *fakeGrants) endGrant(placeholder, grantID string) {
	f.refuseConnection(placeholder, &requests.EndedGrantError{GrantID: grantID})
}

// liveAgain is the broker answering placeholder's grant as live again from here on, as it answers
// a grant whose enrollment's lapsed lease was renewed.
func (f *fakeGrants) liveAgain(placeholder string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.refusals, placeholder)
}

// heldGrants is every grant the cache holds an entry of, in order.
func heldGrants(s *Server) []string {
	s.values.mu.Lock()
	defer s.values.mu.Unlock()
	return slices.Sorted(maps.Keys(s.values.grants))
}

// heldEntry is the entry the cache holds of grantID now, nil for none.
func heldEntry(s *Server, grantID string) *grantValues {
	s.values.mu.Lock()
	defer s.values.mu.Unlock()
	return s.values.grants[grantID]
}

// cachedGeneration is the generation of the entry the cache holds of grantID now, and 0 for none.
func cachedGeneration(s *Server, grantID string) uint64 {
	if held := heldEntry(s, grantID); held != nil {
		return held.gen
	}
	return 0
}

// entryUses is the moment each entry the cache holds was last used, by grant.
func entryUses(s *Server) map[string]time.Time {
	s.values.mu.Lock()
	defer s.values.mu.Unlock()
	uses := make(map[string]time.Time, len(s.values.grants))
	for id, held := range s.values.grants {
		uses[id] = held.used
	}
	return uses
}

// cleared reports whether an entry has left the cache with its values cleared.
func cleared(held *grantValues) bool {
	held.mu.Lock()
	defer held.mu.Unlock()
	return held.gone && held.values == nil
}

// heldValue is the value an entry holds for the rig's one name, "" for none.
func heldValue(held *grantValues) string {
	held.mu.Lock()
	defer held.mu.Unlock()
	return held.values[workerName].Slots[requests.SlotValue]
}

// heldTokens is each access token grantID's entry holds a value of, by slot.
func heldTokens(s *Server, grantID string) map[string]string {
	s.values.mu.Lock()
	defer s.values.mu.Unlock()
	tokens := map[string]string{}
	held := s.values.grants[grantID]
	if held == nil {
		return tokens
	}
	for slot, token := range held.access {
		token.mu.Lock()
		if token.value != "" {
			tokens[slot.slot] = token.value
		}
		token.mu.Unlock()
	}
	return tokens
}

// accessSlots is how many access tokens grantID's entry holds, a token no exchange kept a value in
// among them, and 0 for no entry.
func accessSlots(s *Server, grantID string) int {
	s.values.mu.Lock()
	defer s.values.mu.Unlock()
	if held := s.values.grants[grantID]; held != nil {
		return len(held.access)
	}
	return 0
}

// served is one GET of path on the bound host with client, carrying holder in Authorization, which
// the proxy must carry to the service and the service answer 200. It returns once the watch of
// the call's grant has stopped (awaitWatchEnded), so a row may move the clock after it.
func served(t *testing.T, r *rig, client *http.Client, holder, path string) {
	t.Helper()
	fake := r.fake(t)
	watch := fake.Now().Add(watchInterval)
	if answer, body := r.get(client, "https://"+boundHost+path, "Authorization", "Bearer "+holder); answer.StatusCode != http.StatusOK {
		t.Fatalf("GET %s through the proxy = %d %q; want 200", path, answer.StatusCode, body)
	}
	awaitWatchEnded(t, fake, watch)
}

// awaitWatchEnded waits until no timer due at watch is armed on fake. The first call of a grant
// makes the grant's watch, which arms one there as the call starts (watchCarried), one interval
// on, and the grant's last call stops it as it returns; a watch still armed when a row moves the
// clock would wake in the move and read its grant, and that read takes the grant's entry as a use.
func awaitWatchEnded(t *testing.T, fake *clocktest.Fake, watch time.Time) {
	t.Helper()
	testwait.Until(t, "the watch of the call due at "+watch.Format(time.RFC3339Nano)+" to stop", func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, !slices.ContainsFunc(armed, watch.Equal)
	})
}

// connectWith is a CONNECT of the bound host on a connection of its own, with password as its
// proxy password, as a command's client opens one: the answer, which a row expects refused, and
// its body.
func connectWith(t *testing.T, r *rig, password string) (*http.Response, string) {
	t.Helper()
	target := net.JoinHostPort(boundHost, "443")
	return r.requestRaw(http.MethodConnect, target, target, basic(password))
}

// onConnection is one GET of path on the bound host with client, carrying holder in Authorization,
// its answer and body, and whether the client sent it on a connection to the proxy it already
// held, as a command that keeps its proxy connection does.
func onConnection(t *testing.T, client *http.Client, path, holder string) (*http.Response, string, bool) {
	t.Helper()
	var reused atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused.Store(info.Reused) }}
	request, err := newRequest(httptrace.WithClientTrace(testwait.Context(t), trace), http.MethodGet, "https://"+boundHost+path, "", "Authorization", "Bearer "+holder)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s through the proxy: %v", path, err)
	}
	return answer, bodyOf(t, answer), reused.Load()
}

// refusedEnded fails t unless answer is the proxy's own 407 GRANT_NOT_LIVE, written before
// anything of the request left the proxy, carrying Cipher-Proxy-Values-Removed exactly as removed
// says: "" for no such header at all.
func refusedEnded(t *testing.T, what string, answer *http.Response, body, removed string) {
	t.Helper()
	if answer.StatusCode != http.StatusProxyAuthRequired || answer.Header.Get(codeHeader) != codeGrantNotLive || answer.Header.Get(forwardedHeader) != "false" {
		t.Fatalf("%s = %d, %s %q, %s %q (%s); want the proxy's own 407 %s, sent before anything was forwarded", what, answer.StatusCode, codeHeader, answer.Header.Get(codeHeader), forwardedHeader, answer.Header.Get(forwardedHeader), body, codeGrantNotLive)
	}
	got := answer.Header.Values(valuesRemovedHeader)
	switch {
	case removed == "" && got != nil:
		t.Fatalf("%s carries %s %q; want none: it took nothing out of the cache", what, valuesRemovedHeader, got)
	case removed != "" && !slices.Equal(got, []string{removed}):
		t.Fatalf("%s carries %s %q; want exactly %q, the entries its read took out", what, valuesRemovedHeader, got, removed)
	}
}

// versionReads counts policy-version reads after each answers, so a row can change the version
// once every request waiting for a values read has seen the old one.
type versionReads struct {
	*gatedGrants
	calls atomic.Int64
}

func (g *versionReads) PolicyVersion() string {
	version := g.gatedGrants.PolicyVersion()
	g.calls.Add(1)
	return version
}

// TestRequestsWaitingAcrossAPolicyChangeShareTheRead: a policy change can finish while the first
// request reads a grant's values. That read answers under the new version, and every request already
// waiting for it uses its values rather than minting them again.
func TestRequestsWaitingAcrossAPolicyChangeShareTheRead(t *testing.T) {
	gated := &gatedGrants{fakeGrants: newFakeGrants(), gates: map[string]*readGate{}}
	grants := &versionReads{gatedGrants: gated}
	r := newRig(t, Options{Grants: grants})
	r.grants = gated.fakeGrants
	gate := gated.shut(t, "values "+testGrantID)
	connection, err := gated.AirlockConnection(t.Context(), workerPlaceholder)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 3)
	take := func() {
		_, err := r.proxy.valuesFor(t.Context(), connection)
		done <- err
	}
	go take()
	testwait.Receive(t, "the first values read", gate.arrived)
	before := grants.calls.Load()
	go take()
	go take()
	testwait.Until(t, "both waiting requests to read the old policy version", func() (int64, bool) {
		calls := grants.calls.Load() - before
		return calls, calls >= 2
	})
	gated.setPolicyVersion("policy-v2")
	gate.open()
	for range 3 {
		if err := testwait.Receive(t, "a values request", done); err != nil {
			t.Fatalf("valuesFor after the policy change: %v", err)
		}
	}
	if reads := gated.valueReads(testGrantID); reads != 1 {
		t.Fatalf("the policy change made %d reads of the grant's values; want one shared read", reads)
	}
}

// gatedGrants is the rig's fake grant source with a gate a row can shut on one read: the read
// waits at it once it has begun, before the fake answers it, until the row opens it. So a row
// holds one read of a grant's connection, release or values in flight while it drives others past
// it, and the fake answers the held read with what it holds when the row lets it go.
type gatedGrants struct {
	*fakeGrants
	gatesMu sync.Mutex
	gates   map[string]*readGate
}

// readGate is one shut gate: arrived closes once a read waits at it, and open lets it go on. outlasts
// is nil but for a gate of shutPastItsEnd, whose read closes it once the read's context has ended.
type readGate struct {
	arrived  chan struct{}
	opened   chan struct{}
	outlasts chan struct{}
	open     func()
}

// newGatedRig is newCacheRig over a gatedGrants, whose fake is the rig's own (rig.grants).
func newGatedRig(t *testing.T, o Options) (*rig, *gatedGrants, *metrics.Registry) {
	t.Helper()
	registry := metrics.New()
	gated := &gatedGrants{fakeGrants: newFakeGrants(), gates: map[string]*readGate{}}
	o.Grants, o.ValueEntries = gated, NewValueEntries(registry)
	r := newRig(t, o)
	r.grants = gated.fakeGrants
	return r, gated, registry
}

// shut gates the next read keyed by "connection " and a placeholder, "release " or "values "
// and a grant ID, "placeholder " and a leftover placeholder, or "access " and an access token's
// name. Cleanup opens the gate if the test has left it shut.
func (g *gatedGrants) shut(t *testing.T, key string) *readGate {
	gate := &readGate{arrived: make(chan struct{}), opened: make(chan struct{})}
	gate.open = sync.OnceFunc(func() { close(gate.opened) })
	t.Cleanup(gate.open)
	g.gatesMu.Lock()
	defer g.gatesMu.Unlock()
	g.gates[key] = gate
	return gate
}

// shutPastItsEnd is shut for a read that its context does not end, as where the store's answer is on
// its way when the caller leaves.
func (g *gatedGrants) shutPastItsEnd(t *testing.T, key string) *readGate {
	gate := g.shut(t, key)
	gate.outlasts = make(chan struct{})
	return gate
}

// arrive takes the gate shut on key, telling the row that a read waits at it, and answers nil where
// none is shut.
func (g *gatedGrants) arrive(key string) *readGate {
	g.gatesMu.Lock()
	gate := g.gates[key]
	delete(g.gates, key)
	g.gatesMu.Unlock()
	if gate != nil {
		close(gate.arrived)
	}
	return gate
}

// wait holds a read of key at its gate, where one is shut, until the row opens it.
func (g *gatedGrants) wait(key string) {
	if gate := g.arrive(key); gate != nil {
		<-gate.opened
	}
}

func (g *gatedGrants) AirlockConnection(ctx context.Context, placeholder string) (requests.AirlockConnection, error) {
	g.wait("connection " + placeholder)
	return g.fakeGrants.AirlockConnection(ctx, placeholder)
}

func (g *gatedGrants) AirlockCheck(ctx context.Context, grantID string) (string, error) {
	g.wait("release " + grantID)
	return g.fakeGrants.AirlockCheck(ctx, grantID)
}

func (g *gatedGrants) AirlockValues(ctx context.Context, grantID string) (map[string]requests.AirlockSecret, string, error) {
	g.wait("values " + grantID)
	return g.fakeGrants.AirlockValues(ctx, grantID)
}

// waitUnlessEnded is wait for a read that ends with ctx, as the broker's own reads do, and answers
// ctx's error where it did.
func (g *gatedGrants) waitUnlessEnded(ctx context.Context, key string) error {
	if gate := g.arrive(key); gate != nil {
		select {
		case <-gate.opened:
		case <-ctx.Done():
			if gate.outlasts == nil {
				return ctx.Err()
			}
			close(gate.outlasts)
			<-gate.opened
		}
	}
	return nil
}

func (g *gatedGrants) ProxyPlaceholderGrant(ctx context.Context, placeholder string) (string, error) {
	if err := g.waitUnlessEnded(ctx, "placeholder "+placeholder); err != nil {
		return "", err
	}
	return g.fakeGrants.ProxyPlaceholderGrant(ctx, placeholder)
}

func (g *gatedGrants) AirlockAccessPlaceholder(ctx context.Context, grantID, enrollmentID, name, slot string) (string, error) {
	if err := g.waitUnlessEnded(ctx, "access "+name); err != nil {
		return "", err
	}
	return g.fakeGrants.AirlockAccessPlaceholder(ctx, grantID, enrollmentID, name, slot)
}
