// packages/envoy/internal/cipher/proxy/value_cache.go
// The real values this pod holds for the grants it serves, and the access tokens it exchanged for
// them (azure.go): one entry per grant, made by the first request of the grant that reads its
// values on this pod, held for the requests after it, and taken out by an expiry index on the
// proxy's own clock (Options.Clock) or by a read of the grant's connection that finds the grant
// ended. broker_airlock_value_entries counts the entries, and Cipher-Proxy-Values-Removed tells a
// command whose request found its grant ended how many entries that request took out.
package proxy

import (
	"container/heap"
	"context"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
)

// valueUnusedFor is how long a grant's entry stays on this pod with no request and no watch read
// for carried calls taking it (valuesFor): one hour. A grant that lasts until its session ends
// holds its values here only while something uses them, and its first request after the hour
// reads them again, which costs that request one run of the release checks.
const valueUnusedFor = time.Hour

// handedSpendWindow gives a release's check token one minute to reach this pod's first proxy
// request. A call sent to another pod cannot spend it, so return an unused token well before its
// one-hour life ends, rather than keeping it for the entry's full unused hour.
const handedSpendWindow = time.Minute

// NewValueEntries registers broker_airlock_value_entries on r, the gauge Options.ValueEntries
// takes: how many grants' entries the airlock's proxy holds on this pod.
func NewValueEntries(r *metrics.Registry) *metrics.Gauge {
	return r.NewGauge("broker_airlock_value_entries",
		"Grant entries holding a real-value generation or an unspent check-mint hand-off on this pod. A failed first acquisition is not counted. An access token exchanged for an azure-login name is part of its grant's entry and is not counted on its own.")
}

// grantValues is one grant's entry on this pod: the grant's real values, read once for each value
// generation and then held until a name's own reread drops it (DropName), the policy version the
// read ran under stops being the live one, or a minted value comes within mintAgainBefore of its
// expiry; and the access tokens this pod exchanged for the grant's azure-login names (azure.go).
// A value generation is one read of the grant's values: the read the grant's first request on
// this pod makes, and each read after one of those three made the held values unusable. Its read
// mints each minted name of the grant once, or spends what a session's release on this pod
// minted for its check and handed the entry in its place (handed), and every request of the grant
// that arrives meanwhile waits for that one read (read) and spends what it answered. So a grant
// costs one mint of each minted name for each pod and value generation. The whole entry leaves
// the cache by the rules valueCache states, and the next request of the grant makes a new entry,
// whose first read is a new generation.
type grantValues struct {
	// grant is the grant's id. gen is the generation of the values the entry holds or is
	// reading: the cache's count of the generations it has begun, at this one's beginning
	// (valueCache.take, valueCache.advance), which a read that finds the grant ended compares
	// with the count it began at (valueCache.end).
	grant string
	gen   uint64

	// read is the read itself: two connections of one grant arriving together take it in turn,
	// and the second reads what the first answered rather than running the release checks
	// again.
	read sync.Mutex

	// mu guards the fields below up to the cache's, and is never held across a read of the
	// broker: a reread that drops a name (DropName) runs on the pod's own reread path and must
	// not wait behind one grant's release checks.
	mu sync.Mutex
	// values is nil until a read succeeds and after a failed refresh. Only replace the map:
	// callers can still be reading the answer they were handed.
	values map[string]requests.AirlockSecret
	// version is the policy version that read ran under, as the broker answered it with the
	// values (AirlockValues).
	version string
	// readAt starts the refresh window for values without an expiry. Minted capabilities
	// use their grant's expiry instead.
	readAt time.Time
	minted bool
	// acquired records that a generation was kept, even if a later refresh failed.
	acquired bool
	// drops counts the drops this grant has seen, and keptAt the count values was read at.
	// They differ exactly while the held answer is older than the last reread of one of its
	// names, which is what makes the next request read again - a read that began before a
	// drop landed included, since such an answer is its own request's and no later one's.
	drops, keptAt uint64
	// gone is whether the entry has left the cache. Its values are cleared then, and keep holds
	// no answer in it after: a read that ran across the leaving answers its own request alone.
	gone bool
	// handed is what a session's release on this pod minted for its check and handed this
	// entry as its next generation (Server.HandOff), nil for none, and handedAt the drop count
	// it was handed at: the entry's next read spends it in place of a mint while the policy
	// version, the drops and its own margin of expiry are as they were (takeHanded), and gives
	// it back otherwise. handedUntil bounds its spend window and precedes its expiry margin.
	handed      *requests.HandedValues
	handedAt    uint64
	handedUntil time.Time

	// The fields below are the cache's, read and written under valueCache.mu.

	// ends is the grant's end, its connection's Expires, and zero for a grant that carries none.
	// It is set when the entry is made and never after, since nothing extends a grant's end.
	ends time.Time
	// used is the last moment a request or a watch read for carried calls took the entry
	// (valuesFor).
	used time.Time
	// access is each access token this pod exchanged for one of the grant's azure-login names,
	// by name and slot (valueCache.accessFor).
	access map[accessSlot]*accessHeld
	// due is the moment the expiry index holds the entry at, never after its deadline, and at is
	// its place in that index.
	due time.Time
	at  int
	// counted is whether the entry holds a value generation or a hand-off, not just bookkeeping.
	counted bool
}

// held is the grant's values when they may still be used, and the drop count the read that took
// them began at. They may not be used when no read has succeeded, when a name of the grant has
// been reread since, when the policy has moved on from the version the read ran under
// (version, against the live one), or when a minted value is
// within mintAgainBefore of its expiry: that one name is what the read is for, but the read is
// of the whole grant, since AirlockValues answers a grant and not a name.
//
// The policy version is what carries a change the broker took by its periodic reload - a retag
// a console or an infra-applier made, a raised tier, a disabled version - to the values a pod
// already holds: a name's reread drops the names served from the value it read where it moved
// that value (DropName), and nothing else did. It holds each profile's digest too
// (policy.NewSet), so a broker serving an edited profile answers another version. The values are
// read again, which runs the release checks again, and a grant those checks now refuse ends there:
// one whose profile is not the one its request was decided under among them. A grant those checks
// pass may be served a GitHub token it was served before: the broker serves every release of one
// scope its one token (requests' scope tokens), and a scope is the stored value itself, the
// account, the repositories and the permissions, which a change that leaves all four as they were
// does not move.
//
// keep is Options.KeepValues: it holds the answer across rereads, policy changes and
// time limits. It is a negative control and is refused on a production start.
func (g *grantValues) held(now time.Time, version string, keep bool) (map[string]requests.AirlockSecret, uint64, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.freshLocked(now, version, keep) {
		return nil, g.drops, false
	}
	return g.values, g.drops, true
}

// freshLocked is whether the entry holds values that may still be used (held), read under g.mu.
func (g *grantValues) freshLocked(now time.Time, version string, keep bool) bool {
	if g.values == nil {
		return false
	}
	if keep {
		return true
	}
	if g.keptAt != g.drops || g.version != version {
		return false
	}
	for _, secret := range g.values {
		if nearExpiry(secret.Expires, now) || (secret.Expires.IsZero() && !g.minted && !now.Before(g.readAt.Add(storedRecheck))) {
			return false
		}
	}
	return true
}

// hasValues reports whether the entry holds a value generation now: a read kept values in it and
// no failed refresh has forgotten them since (valueCache.forget). The gauge counts an entry by it
// once its hand-off is gone.
func (g *grantValues) hasValues() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.values != nil
}

// keptBefore reports whether a read of the entry's values has ever succeeded, a generation a failed
// refresh forgot since among them: a read of it now replaces that generation, and is a new one
// (valueCache.advance).
func (g *grantValues) keptBefore() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.acquired
}

// handOff makes handed the entry's next generation (Server.HandOff), and reports whether it did:
// it does not for an entry that has left the cache, one that holds a hand-off already, one whose
// held values may still be used, since the proxy spends those and would never spend it, or a
// hand-off whose spend deadline has already passed, which no read could spend (spendableLocked).
// That deadline is handedSpendWindow from now, or mintAgainBefore before handed's earliest expiry
// where that is sooner. For each of these the caller gives handed back (HandedValues.GiveBack).
func (c *valueCache) handOff(g *grantValues, now time.Time, version string, keep bool, handed *requests.HandedValues) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	until := now.Add(handedSpendWindow)
	if expires := handed.Expires(); !expires.IsZero() {
		if margin := expires.Add(-mintAgainBefore); margin.Before(until) {
			until = margin
		}
	}
	g.mu.Lock()
	if g.gone || g.handed != nil || g.freshLocked(now, version, keep) || !now.Before(until) {
		g.mu.Unlock()
		return false
	}
	g.handed, g.handedAt, g.handedUntil = handed, g.drops, until
	g.mu.Unlock()
	c.countLocked(g, true)
	g.due = g.deadline()
	heap.Fix(&c.index, g.at)
	c.settleLocked(now)
	return true
}

// holds is whether the entry holds a generation the proxy would still spend: values that may
// still be used (held), or a hand-off its next read would spend (takeHanded's rule).
func (g *grantValues) holds(now time.Time, version string, keep bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.freshLocked(now, version, keep) || g.handed != nil && g.spendableLocked(now, version, keep)
}

// takeHanded takes the entry's hand-off out of it for the read about to run, and answers it where
// that read may spend it: under the policy version it was minted under, with no name of the
// grant reread since it was handed, before its spend deadline and with at least mintAgainBefore
// of its earliest value's life left. One the read may not spend is given back, and nil is
// answered: the read mints for itself. keep is Options.KeepValues, which holds it across policy,
// name and expiry changes, but never past its spend window.
func (c *valueCache) takeHanded(g *grantValues, now time.Time, version string, keep bool) *requests.HandedValues {
	c.mu.Lock()
	g.mu.Lock()
	handed, spendable := g.handed, g.handed != nil && g.spendableLocked(now, version, keep)
	g.handed = nil
	c.countLocked(g, g.values != nil)
	g.mu.Unlock()
	c.entries.Set(c.count)
	c.mu.Unlock()
	if !spendable {
		handed.GiveBack()
		return nil
	}
	return handed
}

// spendableLocked is takeHanded's rule for the entry's hand-off, read under g.mu.
func (g *grantValues) spendableLocked(now time.Time, version string, keep bool) bool {
	if !now.Before(g.handedUntil) {
		return false
	}
	if keep {
		return true
	}
	return g.handed.Version() == version && g.handedAt == g.drops && !nearExpiry(g.handed.Expires(), now)
}

// keep holds what one read answered, and the policy version it ran under, unless a name was
// dropped while that read ran or the entry left the cache: such an answer is the request that
// asked for it and no later one's.
func (c *valueCache) keep(g *grantValues, values map[string]requests.AirlockSecret, version string, drops uint64, readAt time.Time, minted bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gone || g.drops != drops {
		return
	}
	g.values, g.version, g.keptAt, g.readAt, g.minted = values, version, drops, readAt, minted
	g.acquired = true
	c.countLocked(g, true)
	c.entries.Set(c.count)
}

// forget drops the last generation after a failed refresh, without removing the entry that
// serializes readers of the grant or a hand-off that arrived while the read was in flight.
func (c *valueCache) forget(g *grantValues) {
	c.mu.Lock()
	defer c.mu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.values = nil
	for _, token := range g.access {
		token.clear()
	}
	g.access = nil
	c.countLocked(g, g.handed != nil)
	c.entries.Set(c.count)
}

// drop takes name out of this grant's values and leaves every other name of it in place.
func (g *grantValues) drop(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, held := g.values[name]
	if !held && g.values != nil && g.keptAt == g.drops {
		// A whole answer this name was never part of, with no read behind it: this reread is
		// no business of this grant's, and ending the answer would cost it a release check
		// for nothing.
		return
	}
	if held {
		// Copied rather than written to, since a request is reading the map it was handed.
		values := maps.Clone(g.values)
		delete(values, name)
		g.values = values
	}
	// Counted even where nothing was deleted: a read may be running that is about to hold
	// this name's old value, and the count is what makes such an answer its own request's.
	g.drops++
}

// deadline is the first moment the entry, an access token or an unspent hand-off leaves the
// cache: the grant's end, valueUnusedFor after its last use, a token's expiry or the hand-off's
// spend deadline. It is read under the cache's lock.
func (g *grantValues) deadline() time.Time {
	due := g.used.Add(valueUnusedFor)
	if !g.ends.IsZero() && g.ends.Before(due) {
		due = g.ends
	}
	g.mu.Lock()
	if g.handed != nil && g.handedUntil.Before(due) {
		due = g.handedUntil
	}
	g.mu.Unlock()
	for _, token := range g.access {
		if expires := token.expiry(); !expires.IsZero() && expires.Before(due) {
			due = expires
		}
	}
	return due
}

// over is whether the whole entry leaves the cache at now: the grant has ended by the proxy's
// clock, or nothing has taken the entry for valueUnusedFor. Exactly valueUnusedFor is over.
func (g *grantValues) over(now time.Time) bool {
	return (!g.ends.IsZero() && !now.Before(g.ends)) || !now.Before(g.used.Add(valueUnusedFor))
}

// expireAccess takes out of the entry every access token whose expiry now has reached.
func (g *grantValues) expireAccess(now time.Time) {
	for slot, token := range g.access {
		if expires := token.expiry(); !expires.IsZero() && !now.Before(expires) {
			delete(g.access, slot)
			token.clear()
		}
	}
}

// expireHanded returns a check token when no request can spend its hand-off any more.
func (g *grantValues) expireHanded(now time.Time) bool {
	g.mu.Lock()
	handed := g.handed
	if handed == nil || now.Before(g.handedUntil) {
		g.mu.Unlock()
		return false
	}
	g.handed = nil
	g.mu.Unlock()
	handed.GiveBack()
	return true
}

// clear empties an entry that has left the cache: its values, the version they were read under
// and every access token it held, so no reference to a real value outlives the entry but the
// ones the requests already handed them still hold; and it gives back a hand-off the entry never
// spent (requests.HandedValues.GiveBack), since nobody holds that value now.
func (g *grantValues) clear() {
	g.mu.Lock()
	g.values, g.version, g.gone = nil, "", true
	handed := g.handed
	g.handed = nil
	g.mu.Unlock()
	handed.GiveBack()
	for _, token := range g.access {
		token.clear()
	}
	g.access = nil
}

// valueCache is the entries this pod holds, one for each grant it serves. An entry leaves it
// whole, its values and its access tokens cleared, by these rules and no other:
//
//   - at the grant's end, the Expires its connection carried, which nothing extends: a grant
//     released from a stored secret at its grant's expiry, and a minted capability's, which
//     come one per use - the approve capability's one per review - at the end it was made with;
//   - valueUnusedFor after a request or a watch read for carried calls last took it: a grant
//     that lasts until its session ends leaves this way, and so does a grant ended early that no
//     read of this pod finds ended;
//   - when a read of the grant's connection - a request's, or a watch read for carried calls -
//     finds the grant ended (requests.EndedGrantError): revoked, expired, or of an enrollment that
//     was revoked or whose lease lapsed (end);
//   - and every entry when the proxy shuts down (close), after which the cache holds none.
//
// An access token leaves its entry at its own expiry and at a reread of its name, and the entry
// stays. A reread of a name (DropName) takes that name's value out of each entry and leaves each
// entry, its generation included, where it is: the entry's next read of its values begins its
// next generation (advance).
//
// A session's release on this pod that minted a value for its check hands that value to its
// grant's entry here (Server.HandOff), making the entry if the cache holds none: the entry's next
// read spends it in place of a mint, and an entry that leaves first gives it back (clear). It is
// memory of this pod, so the grant's first request on another pod mints a value of that pod's own.
//
// The expiry index holds every entry at or before the earliest of its deadlines, and one timer on
// the proxy's clock is armed at the index's first: so a request that makes an entry reads no
// other grant's entry, and an idle pod lets entries go at their moment rather than at its next
// request. A use moves an entry's deadline later and leaves its place in the index, which the
// timer finds when it fires and moves on (expire); a token kept with an earlier expiry moves it
// at once (reindex). A request in flight when its grant's entry leaves keeps the values it was
// handed, and holds nothing in the cache after (valueCache.keep). What ends a grant's reach is
// the connection read, which refuses a placeholder whose grant has ended whatever the cache still
// holds, so no request is handed an entry of an ended grant; the cache's rules bound how long the
// pod holds the values, and an entry dropped early costs the grant's next request one more read.
type valueCache struct {
	clock clock.Clock
	// entries is Options.ValueEntries, set to the count of entries at each change of it.
	entries *metrics.Gauge
	count   int64

	// gens is the count of value generations begun so far, each one's number: an entry's making
	// begins one (take), and so does each read that replaces an entry's held values (advance). It
	// is read with no lock as a read of a grant's connection begins (generation), and moved under
	// mu.
	gens atomic.Uint64

	mu     sync.Mutex
	grants map[string]*grantValues
	index  valueIndex
	// timer is the one wait the cache arms on the clock, and armed the moment it is armed for:
	// the index's first deadline. The timer is nil until the first entry is made, and armed is
	// zero while nothing is armed.
	timer clock.Timer
	armed time.Time
	// closed is whether the proxy has shut down (close): the cache holds nothing after it.
	closed bool
}

func newValueCache(c clock.Clock, entries *metrics.Gauge) *valueCache {
	return &valueCache{clock: c, entries: entries, grants: map[string]*grantValues{}}
}

// take is grant's entry, marked used at now, and made now when the cache holds none. After the
// proxy shut down it is an entry held nowhere, already gone, so a request still running then reads
// the grant's values for itself and leaves nothing in the cache.
func (c *valueCache) take(grant requests.AirlockConnection, now time.Time) *grantValues {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return &grantValues{grant: grant.GrantID, used: now, gone: true, at: -1}
	}
	if held, ok := c.grants[grant.GrantID]; ok {
		if now.After(held.used) {
			held.used = now
		}
		return held
	}
	held := &grantValues{grant: grant.GrantID, gen: c.gens.Add(1), used: now}
	if grant.Expires != nil {
		held.ends = *grant.Expires
	}
	held.due = held.deadline()
	c.grants[grant.GrantID] = held
	heap.Push(&c.index, held)
	c.settleLocked(now)
	return held
}

// entry is the entry the cache holds of grantID now, nil for none. It takes nothing: an entry it
// finds is not marked used.
func (c *valueCache) entry(grantID string) *grantValues {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.grants[grantID]
}

// generation is the count of value generations begun so far. A read of a grant's connection takes
// it as the read begins, and an end that read finds takes out only an entry whose generation had
// begun by then (end).
func (c *valueCache) generation() uint64 { return c.gens.Load() }

// advance begins held's next value generation, as a read that replaces the entry's held values
// begins: the read is for values the entry held and may not spend any more (grantValues.held), so
// what it answers is a generation of its own, which a read of the grant's connection that began
// before it does not end (end). An entry that has left the cache is left as it is.
func (c *valueCache) advance(held *grantValues) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.grants[held.grant] == held {
		held.gen = c.gens.Add(1)
	}
}

// end takes grantID's entry out of the cache where its generation is before or older, and
// answers how many entries it took out: one or none. before is the count of generations begun as
// the read that found the grant ended began (generation). A generation begun after that is a
// request's whose own read of the grant may have found it live after this read found it ended -
// an enrollment's lease renewed between the two - so this read says nothing of it, and a later
// read decides it.
func (c *valueCache) end(grantID string, before uint64) int {
	now := c.clock.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	held, ok := c.grants[grantID]
	if !ok || held.gen > before {
		return 0
	}
	removed := 0
	if held.counted {
		removed = 1
	}
	c.removeLocked(held)
	c.settleLocked(now)
	return removed
}

// close takes every entry out of the cache and clears it, stops the timer and sets the gauge to
// zero, and makes the cache hold nothing from here on (take): the proxy has shut down, so nothing
// it held is any request's any more.
func (c *valueCache) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for len(c.index) > 0 {
		c.removeLocked(c.index[0])
	}
	// The index is empty, so settleLocked reads no moment: it stops the timer and sets the gauge.
	c.settleLocked(time.Time{})
}

// expire is the timer's own: each entry the index holds at or before now leaves whole when its
// grant has ended or nothing took it for valueUnusedFor, and otherwise loses every expired access
// token and returns any hand-off past its spend deadline. It goes back into the index at its
// deadline, and the timer is armed at the index's first deadline again.
func (c *valueCache) expire() {
	now := c.clock.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	// The timer has fired, so nothing is armed until settleLocked arms it again.
	c.armed = time.Time{}
	for len(c.index) > 0 && !now.Before(c.index[0].due) {
		held := c.index[0]
		if held.over(now) {
			c.removeLocked(held)
			continue
		}
		held.expireAccess(now)
		if held.expireHanded(now) {
			c.countLocked(held, held.hasValues())
		}
		held.due = held.deadline()
		heap.Fix(&c.index, 0)
	}
	c.settleLocked(now)
}

// accessFor is the entry this pod holds grantID's access token of name and slot in, made in the
// grant's entry on the first request that asks for it; for a grant whose entry has left, a token
// of the one request that asks, held nowhere. Each call begins a use of the token, which its caller
// ends (releaseAccess): a token made for an exchange that then fails holds no value, and the end of
// its last use takes it out of the entry, so a token request the endpoint refuses, whatever scope
// it names, leaves nothing in the cache.
func (c *valueCache) accessFor(grantID, name, slot string) *accessHeld {
	c.mu.Lock()
	defer c.mu.Unlock()
	owner, ok := c.grants[grantID]
	if !ok {
		return &accessHeld{}
	}
	key := accessSlot{name: name, slot: slot}
	token, ok := owner.access[key]
	if !ok {
		if owner.access == nil {
			owner.access = map[accessSlot]*accessHeld{}
		}
		token = &accessHeld{cache: c, owner: owner, key: key}
		owner.access[key] = token
	}
	token.uses++
	return token
}

// releaseAccess ends one use of token that accessFor began. The end of its last use takes the
// token out of its entry where it holds no value: no exchange kept one in it. A token that holds a
// value stays, and leaves at its expiry or at a reread of its name as every token does; one that
// has left its entry already is not the entry's to take out, and neither is a token of one request
// alone, held nowhere.
func (c *valueCache) releaseAccess(token *accessHeld) {
	if token.owner == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	token.uses--
	if token.uses > 0 || token.owner.access[token.key] != token || !token.empty() {
		return
	}
	delete(token.owner.access, token.key)
}

// reindex puts held back into the index at its deadline, which an access token kept in it may
// have moved earlier, and does nothing for an entry that has left.
func (c *valueCache) reindex(held *grantValues) {
	now := c.clock.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.grants[held.grant] != held {
		return
	}
	held.due = held.deadline()
	heap.Fix(&c.index, held.at)
	c.settleLocked(now)
}

// dropName takes name's value out of every entry, and every access token exchanged for name, and
// leaves each entry in the cache (DropName).
func (c *valueCache) dropName(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, held := range c.grants {
		held.drop(name)
		for slot, token := range held.access {
			if slot.name == name {
				delete(held.access, slot)
				token.clear()
			}
		}
	}
}

// countLocked counts only entries that hold a generation or a hand-off. The cache lock also
// covers the transitions that change this count, so an end reports exactly its gauge removal.
func (c *valueCache) countLocked(held *grantValues, present bool) {
	if c.grants[held.grant] != held || held.counted == present {
		return
	}
	held.counted = present
	if present {
		c.count++
	} else {
		c.count--
	}
}

// removeLocked takes held out of the cache and clears it.
func (c *valueCache) removeLocked(held *grantValues) {
	c.countLocked(held, false)
	heap.Remove(&c.index, held.at)
	delete(c.grants, held.grant)
	held.clear()
}

// settleLocked sets the gauge to the entries held, and arms the timer at the index's first
// deadline, or stops it when the index is empty. now is the clock's moment its caller read, for the
// timer's first arm, whose wait is a span.
func (c *valueCache) settleLocked(now time.Time) {
	c.entries.Set(c.count)
	if len(c.index) == 0 {
		if !c.armed.IsZero() {
			c.timer.Stop()
			c.armed = time.Time{}
		}
		return
	}
	first := c.index[0].due
	switch {
	case first.Equal(c.armed):
	case c.timer == nil:
		c.timer = c.clock.AfterFunc(first.Sub(now), c.expire)
	default:
		c.timer.ResetAt(first)
	}
	c.armed = first
}

// valueIndex is the cache's expiry index: every entry, the earliest due first, as container/heap
// keeps it, each entry holding its own place in it (grantValues.at).
type valueIndex []*grantValues

func (x valueIndex) Len() int           { return len(x) }
func (x valueIndex) Less(i, j int) bool { return x[i].due.Before(x[j].due) }

func (x valueIndex) Swap(i, j int) {
	x[i], x[j] = x[j], x[i]
	x[i].at, x[j].at = i, j
}

func (x *valueIndex) Push(v any) {
	held := v.(*grantValues)
	held.at = len(*x)
	*x = append(*x, held)
}

func (x *valueIndex) Pop() any {
	old := *x
	held := old[len(old)-1]
	old[len(old)-1] = nil
	held.at = -1
	*x = old[:len(old)-1]
	return held
}

// valuesFor is the values of grant, the connection read of the grant a request is handled for:
// AirlockValues once for each value generation of the grant on this pod, as its own contract
// asks, and the answer kept in the grant's entry for every later connection and request of that
// grant until something ends it - the reread of one of its names, a policy version that has moved
// since the read, or a minted value coming within mintAgainBefore of its expiry - or the entry
// leaves the cache (valueCache). A read that replaces values the entry held begins the entry's
// next generation (advance), and a read of an entry a session's release handed a value it minted
// for its check spends that value in place of a mint (valueCache.takeHanded,
// requests.HandedValues.Read). Requests of the grant that arrive while a read runs wait for it
// and answer from what it kept, so concurrent first uses cost one read and one mint of each name.
// Each call is a use of the entry, which keeps it from leaving for valueUnusedFor.
func (s *Server) valuesFor(ctx context.Context, grant requests.AirlockConnection) (map[string]requests.AirlockSecret, error) {
	return s.readValues(ctx, grant, true)
}

var errValuesRefreshInProgress = errors.New("a grant value refresh is already in progress")

func (s *Server) readValues(ctx context.Context, grant requests.AirlockConnection, waitForRefresh bool) (map[string]requests.AirlockSecret, error) {
	// Read before the cache's lock is taken, so that a clock that panics leaves no lock of the
	// cache held.
	now := s.clock.Now()
	held := s.values.take(grant, now)

	// The live policy version, read once for both of the checks below: the broker holds one
	// snapshot, so this is a read of a pointer and costs no query.
	version := s.grants.PolicyVersion()
	// The common path, checked before the single-flight lock: the grant's values are held and
	// still usable, so every parallel request of one grant answers from them at once. Taking
	// read first would put them all in a queue behind a read that is not going to happen.
	if values, _, fresh := held.held(now, version, s.keepValues); fresh {
		return values, nil
	}

	if waitForRefresh {
		held.read.Lock()
	} else if !held.read.TryLock() {
		return nil, errValuesRefreshInProgress
	}
	defer held.read.Unlock()
	now = s.clock.Now()
	values, drops, fresh := held.held(now, version, s.keepValues)
	if fresh {
		return values, nil
	}
	handed := s.values.takeHanded(held, now, version, s.keepValues)
	if held.keptBefore() {
		s.values.advance(held)
	}
	var readVersion string
	var err error
	if handed != nil {
		values, readVersion, err = handed.Read(ctx)
	} else {
		values, readVersion, err = s.grants.AirlockValues(ctx, grant.GrantID)
	}
	if err != nil {
		s.values.forget(held)
		return nil, err
	}
	if values == nil {
		// A grant that released no airlock name at all: held as an answer, so the release
		// checks run once for it too.
		values = map[string]requests.AirlockSecret{}
	}
	// The version the read itself ran under, not the one read above: a reload between the two
	// would otherwise mark this answer as made under a policy it was not.
	s.values.keep(held, values, readVersion, drops, now, grant.Minted)
	return values, nil
}

// HoldsValues reports whether this pod holds a value generation of grantID it would still spend:
// values a read made under the live policy version, none of them within mintAgainBefore of its
// expiry and none of its names reread since, or a hand-off its next read would spend
// (requests.AirlockPod). A session's release whose check must mint answers that check from such a
// generation, with no mint. Asking takes nothing: an entry it finds is not marked used.
func (s *Server) HoldsValues(grantID string) bool {
	held := s.values.entry(grantID)
	return held != nil && held.holds(s.clock.Now(), s.grants.PolicyVersion(), s.keepValues)
}

// HandOff makes handed, the values a session's release on this pod minted for its check, the next
// value generation of grantID on this pod, whose grant ends at expires (requests.AirlockPod): it
// makes the grant's entry where the cache holds none, as a request of the grant does, marked used
// now, and its next read spends handed in place of a mint (valuesFor). It answers false, and keeps
// nothing, where the entry holds values it would still spend or a hand-off already, where handed's
// spend deadline has already passed (valueCache.handOff), or where the proxy has shut down: the
// release then gives handed back.
func (s *Server) HandOff(grantID string, expires *time.Time, handed *requests.HandedValues) bool {
	now := s.clock.Now()
	held := s.values.take(requests.AirlockConnection{GrantID: grantID, Expires: expires}, now)
	return s.values.handOff(held, now, s.grants.PolicyVersion(), s.keepValues, handed)
}

// DropName drops name's value from every grant this pod holds values for, leaving the rest of
// each grant's names, and each grant's entry, in place: a later request of such a grant reads its
// values again, and mints again what the new version of name needs minting from. It takes out
// every access token exchanged for name as well, since the federated token behind them has a new
// version. The broker calls it for every name whose value a reread moved (policy.Lookup.Moved):
// each name served from a stored value at every reread of it, since the reread is the only signal
// a stored value has a new version, and each name served from a type secret at a reread that
// moved its value version. A grant's values are held by the name it was released under, which
// for a profile of another name is the profile's and not its source's.
//
// Options.KeepValues turns it off altogether, because the drop is what a reread does to a stored
// value: held's keep makes a stale answer usable, but a name this has taken out of the map is
// not there to be used, and the next request reads the grant again and finds the new value. That
// switch is the negative control of the check this behaviour belongs to, and a production start
// with it set is refused.
func (s *Server) DropName(name string) {
	if s.keepValues {
		return
	}
	s.values.dropName(name)
}

// endedRead takes out of the cache the entry of the grant a read of a connection found ended, the
// read having begun when the cache had begun before value generations (valueCache.generation), and
// answers how many entries it took out. Only a requests.EndedGrantError names a grant, and only once
// the placeholder the read was given resolved to its own row: every other error, the bare
// ErrGrantNotLive of a placeholder no row holds among them, takes nothing out.
func (s *Server) endedRead(err error, before uint64) int {
	var ended *requests.EndedGrantError
	if !errors.As(err, &ended) {
		return 0
	}
	return s.values.end(ended.GrantID, before)
}

// readConnection is one read of the grant behind placeholder (GrantSource.AirlockConnection), and
// how many entries of this pod's value cache it took out: a grant the read finds ended leaves the
// cache before the read answers, where its entry is no newer than the generation the cache had
// begun as the read began (endedRead).
func (s *Server) readConnection(ctx context.Context, placeholder string) (requests.AirlockConnection, int, error) {
	before := s.values.generation()
	grant, err := s.grants.AirlockConnection(ctx, placeholder)
	if err != nil {
		return grant, s.endedRead(err, before), err
	}
	return grant, 0, nil
}

// valuesRemoved sets Cipher-Proxy-Values-Removed on the answer about to be written, the 407 of a
// request whose read found its grant ended, to removed: the entries that read took out, which
// endedRead had finished taking out before this is called. It sets nothing for none, so no answer
// claims a removal that did not happen, and the header holds a count and nothing else: no value,
// no token and no grant.
func valuesRemoved(w http.ResponseWriter, removed int) {
	if removed > 0 {
		w.Header().Set(valuesRemovedHeader, strconv.Itoa(removed))
	}
}
