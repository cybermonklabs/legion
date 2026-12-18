package policy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/clock"
)

// Current is the live policy. The first load must succeed; a later load that fails keeps the
// previous set, so a Secrets Manager outage never turns into deny-everything. A secret refused for
// its own tags leaves only that secret out. Refresh re-describes each name it holds an anchor for
// (recent) for as long as the store's metadata may lag a write (Store.ListLag), so a lagging
// listing neither undoes what a single-name read settled nor undoes a change that reload's own
// re-describe caught. Each set's effects compare it with its predecessor (writeChanges),
// and only a change of a secret's state writes a line: a load that finds what the one before
// found writes nothing, however often it runs. Every set it makes live has the deployment's
// profiles applied to what the store holds (withhold, Profiles.apply), and its first writes
// ProfilesAppliedMessage.
//
// It also reads each type secret's stored value, once for each version and type a load or
// reread lists that this pod has not decoded together, and decodes it with secrets.ParseValue
// under that type (readValues), so a value no mint could use is refused
// (ReasonValueMalformed) from the load that first lists it, at pod start too, rather than at the
// first mint an agent needed. A secret of no type is never read, and a load that lists what the
// one before listed reads no value. The value is decoded and dropped: it is never logged, counted
// by value or kept.
type Current struct {
	loader Loader
	state  atomic.Pointer[publication]
	// Only full metadata loads serialize. Rereads, value outcomes and mint refusals never
	// acquire this channel. Refresh never waits for the effect drainer; RefreshOne waits,
	// holding no lock, for the effects of its own publications alone.
	full     chan struct{}
	nowFn    atomic.Pointer[func() time.Time]
	draining atomic.Bool
}

// publication and everything reachable from it are immutable. seq orders registrations,
// not provider versions or policy authority. observations fence overlapping reads independently
// of recent, whose times only bound the extra describes a changed answer needs.
type publication struct {
	seq          uint64
	fullStarted  observationFence
	base, live   *Set
	recent       map[string]time.Time
	values       map[string]valueState
	flights      map[uint64]string // "" is a full listing; otherwise one name
	observations map[string]observationFence
	generation   uint64
	drained      uint64
	effects      []policyEffect
	lastEffect   <-chan struct{}
}

// observationFence orders single-name reads by registration and dates their completed
// metadata result. A listing's registration and start time use the same pair, but a listing
// is not a per-name observation: its age against the Describe result decides whether it wins.
type observationFence struct {
	ticket uint64
	at     time.Time
}

type policyEffect struct {
	generation   uint64
	before, next *Set
	first, full  bool
	groups       []string
	values       []valueOutcome
	done         chan struct{}
}

func (c *Current) now() time.Time { return (*c.nowFn.Load())() }

// valueKey is what a type secret's value is decoded under: the version of the value the listing
// names (secretstore.Listing.Version), and the type tag that says how it is read, which a
// retag changes and leaves the version as it was.
type valueKey struct{ version, secretType string }

// valueState is what Current knows of one type secret's stored value.
type valueState struct {
	// listed is the key the latest load or reread listed: what a read of the value decodes under
	// now.
	listed valueKey
	source string
	// decoded is the key the value was last read and decoded under, the zero key before any read
	// succeeded. A secret whose listed key is not its decoded one is read at the next load or
	// reread of it; one whose keys agree is read by none.
	decoded valueKey
	// refused is whether the value is refused, ReasonValueMalformed, at the version refusedAt:
	// by the decoder of a read (readValues) or by a mint's own (RefuseValue). Each read that
	// decodes sets it afresh; a read that fails keeps it when the read was of that version, and
	// ends it when the read was of another version listed since. why is the decoder's or the
	// mint's error, the refusal's Detail, which never quotes the value (DecodeValue).
	refused   bool
	refusedAt string
	why       string
	// failing is whether the last read of the value failed: ValueReadFailedMessage was written for
	// it, and ValueReadRecoveredMessage is owed at the next read that succeeds.
	failing bool
	// A value read that began before a mint refusal cannot clear it.
	refusalTicket uint64
}

// valueRead is one value read a load or reread hands readValues: the secret's Name, its store
// source (Secret.Source without the type TypeSource froze into it) and the key its value is
// decoded under.
type valueRead struct {
	name, source string
	key          valueKey
	ticket       uint64
}

// valueOutcome is what one valueRead came to: the read's error, or whether the decoder refused the
// value it read, and its words of why.
type valueOutcome struct {
	valueRead
	err     error
	refused bool
	why     string
}

// NewCurrent loads the policy once, failing when that load fails, reads and decodes the value of
// each type secret it serves (readValues), on ctx like the load, so a value the decoder refuses
// is refused before NewCurrent answers and so before the first request, and then reloads it
// every interval until ctx ends, each reload given that interval before it fails.
// Publication never waits for a listing, value read, group reader or log sink.
// The first load writes each refusal with first_load. A run of reloads that fail while ctx
// is live writes one LoadFailedMessage
// line, at its first failure, and the reload that ends it one LoadRecoveredMessage line, as
// enroll.ServingClock.Run does for its beats, so an outage of any length is two lines and not one
// for each interval. A reload that fails once ctx has ended, the broker shutting down, is no
// failed load and writes nothing.
func NewCurrent(ctx context.Context, loader Loader, every time.Duration) (*Current, error) {
	return NewCurrentOn(ctx, loader, every, clock.Real())
}

// NewCurrentOn is NewCurrent with its reload ticker and each reload's bound on clk: clock.Real
// from NewCurrent, and a test's clocktest.Fake, on which the policy reloads only where the test
// moves it. A nil clk is clock.Real. The ticker is clock.Ticker, whose ticks fall on a grid one
// interval apart and which arms the next of them once a reload has returned.
func NewCurrentOn(ctx context.Context, loader Loader, every time.Duration, clk clock.Clock) (*Current, error) {
	if clk == nil {
		clk = clock.Real()
	}
	c := &Current{loader: loader, full: make(chan struct{}, 1)}
	now := time.Now
	c.nowFn.Store(&now)
	c.state.Store(&publication{
		recent: map[string]time.Time{}, values: map[string]valueState{},
		flights: map[uint64]string{}, observations: map[string]observationFence{},
	})
	// Loads and pending lookups read the same atomically replaceable clock.
	c.loader.now = c.now
	if err := c.Refresh(ctx); err != nil {
		return nil, err
	}
	go func() {
		ticks := clock.NewTicker(clk, every, false)
		defer ticks.Stop()
		failing := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks.C():
				ticks.Took()
				reload, cancel := clk.WithTimeout(ctx, every)
				err := c.Refresh(reload)
				cancel()
				switch {
				case ctx.Err() != nil:
				case err != nil && !failing:
					slog.Error(LoadFailedMessage, "error", err)
					failing = true
				case err == nil && failing:
					slog.Info(LoadRecoveredMessage)
					failing = false
				}
				ticks.Next()
			}
		}
	}()
	return c, nil
}

// register assigns a read's ticket in the CAS that makes its flight visible, before I/O.
// The successful registration, not an independent counter, defines observation order.
func (c *Current) register(ctx context.Context, name string) (uint64, *publication, error) {
	for {
		if err := ctx.Err(); err != nil {
			return 0, nil, err
		}
		before := c.state.Load()
		next := *before
		next.seq++
		next.flights = maps.Clone(before.flights)
		next.flights[next.seq] = name
		if c.state.CompareAndSwap(before, &next) {
			return next.seq, &next, nil
		}
	}
}

// finish removes flights on every exit, including failed reads and panics. A confirmation's
// fence survives every overlapping listing and every older same-name metadata read.
func (c *Current) finish(tickets []uint64) {
	for {
		before := c.state.Load()
		next := *before
		next.flights = maps.Clone(before.flights)
		for _, ticket := range tickets {
			delete(next.flights, ticket)
		}
		next.pruneObservations()
		if c.state.CompareAndSwap(before, &next) {
			return
		}
	}
}

func (p *publication) pruneObservations() {
	var kept map[string]observationFence
	for name, observed := range p.observations {
		protect := false
		for ticket, flight := range p.flights {
			if flight == "" || (flight == name && ticket < observed.ticket) {
				protect = true
				break
			}
		}
		if !protect {
			if kept == nil {
				kept = maps.Clone(p.observations)
			}
			delete(kept, name)
		}
	}
	if kept != nil {
		p.observations = kept
	}
}

// Refresh loads the policy now and, when the load succeeds, makes it the live one and queues
// its ordered effects, which it does not wait for; a failed metadata load keeps the live set
// and writes nothing.
// A name recent anchors within the store's ListLag of the moment this reload
// began - before its listing was fetched - is read again alone and kept as that read finds it,
// since the full listing may not show the change yet. recent anchors a name a reread settled, and
// one an earlier reload's own re-describe caught a change to. Any failed metadata read fails the
// refresh. Then it reads the value of each type secret the load lists at a version or type
// this pod has not decoded (readValues), on ctx, and makes live what those decodes leave; a value
// read that fails fails no refresh. It records completed outcomes on context.WithoutCancel,
// even when the interval or shutdown ends ctx. The interrupted read and those after it
// remain unchecked and are retried by the next load.
func (c *Current) Refresh(ctx context.Context) error {
	reads, first, err := c.reload(ctx)
	if err != nil {
		return err
	}
	_, _ = c.readValues(ctx, context.WithoutCancel(ctx), reads, first)
	return nil
}

// reload reads metadata once, then rebases that candidate in memory until its CAS wins.
func (c *Current) reload(ctx context.Context) (reads []valueRead, first bool, err error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	select {
	case c.full <- struct{}{}:
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	defer func() { <-c.full }()
	ticket, start, err := c.register(ctx, "")
	if err != nil {
		return nil, false, err
	}
	tickets := []uint64{ticket}
	defer func() { c.finish(tickets) }()
	// Anchor expiry is measured at listing start, even if List outlives ListLag.
	now, lag := c.now(), c.loader.Store.ListLag()
	listed, err := c.loader.Load(ctx)
	if err != nil {
		return nil, false, err
	}
	type observation struct {
		fence  observationFence
		lookup Lookup
	}
	described := make(map[string]observation)
	for name, at := range start.recent {
		if now.Sub(at) > lag {
			continue
		}
		order, _, err := c.register(ctx, name)
		if err != nil {
			return nil, false, err
		}
		tickets = append(tickets, order)
		lk, err := c.loader.LoadOne(ctx, name)
		if err != nil {
			return nil, false, err
		}
		described[name] = observation{fence: observationFence{ticket: order, at: c.now()}, lookup: lk}
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		before := c.state.Load()
		next := *before
		next.base = listed
		recentOwned, observationsOwned := false, false
		// The builder copies each metadata map at most once, and only when it changes.
		merged := metadataMerge{set: *listed}
		put := func(name string, lk Lookup) { merged.put(name, c.storeID(name), lk) }
		for name, read := range described {
			if before.observations[name].ticket > read.fence.ticket {
				continue
			}
			put(name, read.lookup)
			ownMap(&next.observations, &observationsOwned)
			next.observations[name] = read.fence
			if !answers(before.base, name, c.storeID(name), read.lookup) {
				ownMap(&next.recent, &recentOwned)
				next.recent[name] = read.fence.at
			}
		}
		// Merge overlap protection before expiring anchors. A Describe that registered before
		// this listing still wins while its completed observation is inside ListLag of the
		// listing's start; a newer registration wins even if the listing outlives that window.
		for name, observed := range before.observations {
			if observed.ticket > described[name].fence.ticket &&
				(observed.ticket > ticket || now.Sub(observed.at) <= lag) {
				put(name, lookupIn(before.base, name, c.storeID(name)))
			}
		}
		for name, at := range next.recent {
			if now.Sub(at) > lag {
				ownMap(&next.recent, &recentOwned)
				delete(next.recent, name)
			}
		}
		if merged.changed {
			next.base = setOf(c.loader.Profiles, merged.set.Secrets, merged.set.Refused, merged.set.Pending, merged.set.versions)
		}
		next.fullStarted = observationFence{ticket: ticket, at: now}
		first = before.base == nil
		reads = c.list(&next)
		next.live = c.withhold(&next)
		effect := policyEffect{before: before.live, next: next.live, first: first, full: true}
		if c.loader.Groups != nil {
			effect.groups = c.loader.Profiles.apply(next.base, c.loader.Prefix, c.loader.UppercaseNamesOff).GroupNames()
		}
		next.enqueue(effect)
		if c.state.CompareAndSwap(before, &next) {
			c.startEffects()
			return reads, first, nil
		}
	}
}

// metadataMerge owns just the maps it edits; input maps and Set headers stay immutable.
type metadataMerge struct {
	set                                          Set
	secrets, refused, pending, versions, changed bool
}

func ownMap[K comparable, V any](m *map[K]V, owned *bool) {
	if !*owned {
		*m = maps.Clone(*m)
		if *m == nil {
			*m = make(map[K]V)
		}
		*owned = true
	}
}

func (m *metadataMerge) put(name, id string, lk Lookup) {
	secret, served := m.set.Secrets[name]
	if served != lk.Served || secret != lk.Secret {
		ownMap(&m.set.Secrets, &m.secrets)
		if lk.Served {
			m.set.Secrets[name] = lk.Secret
		} else {
			delete(m.set.Secrets, name)
		}
		m.changed = true
	}
	if m.set.versions[name] != lk.version {
		ownMap(&m.set.versions, &m.versions)
		if lk.version != "" {
			m.set.versions[name] = lk.version
		} else {
			delete(m.set.versions, name)
		}
		m.changed = true
	}
	if refusal := lk.refusal(); m.set.Refused[id] != refusal {
		ownMap(&m.set.Refused, &m.refused)
		if refusal.Reason != "" {
			m.set.Refused[id] = refusal
		} else {
			delete(m.set.Refused, id)
		}
		m.changed = true
	}
	if pending := lk.pending(); m.set.Pending[id] != pending {
		ownMap(&m.set.Pending, &m.pending)
		if lk.Reason == ReasonPendingValue {
			m.set.Pending[id] = pending
		} else {
			delete(m.set.Pending, id)
		}
		m.changed = true
	}
}

func lookupIn(set *Set, name, id string) Lookup {
	if set == nil {
		return Lookup{Reason: ReasonAbsent}
	}
	if secret, served := set.Secrets[name]; served {
		return Lookup{Secret: secret, Served: true, version: set.versions[name]}
	}
	if pending, waiting := set.Pending[id]; waiting {
		return Lookup{Reason: ReasonPendingValue, Owner: pending.Owner, created: pending.Created, supersededBy: pending.SupersededBy}
	}
	if refused, held := set.Refused[id]; held {
		return Lookup{Reason: refused.Reason, Owner: refused.Owner, detail: refused.Detail, supersededBy: refused.SupersededBy}
	}
	return Lookup{Reason: ReasonAbsent}
}

// ErrValueUnchecked is a reread (RefreshOne) that merged what it read of the secret's metadata
// into the live policy and whose value read did not finish, since its context ended first. It
// wraps that context's error, so errors.Is matches context.Canceled or context.DeadlineExceeded
// on it too.
var ErrValueUnchecked = errors.New("the reread merged the secret's tags, and its context ended before its value read was recorded")

// ErrWordNameUnread is a reread (RefreshOne) of a name of an access word's shape that merged the
// word's App into the live policy and whose own read of that name then failed. ErrValueUnchecked
// does not say it, since it says that a context ended during a value read, and this is a store
// call for the name that failed after the App's reread had published.
// It wraps that failure, so errors.Is matches it too. A caller that tells
// the other pods of a reread that merged (the reread route) tells them of this one, since the
// App's new state is live here.
var ErrWordNameUnread = errors.New("the reread merged the word's App, and its read of the word's own name then failed")

// RefreshOne rereads name alone (Loader.LoadOne) and merges the answer into the live policy: a
// served secret replaces or adds name, a refused one takes it out of what is served and records
// its refusal, and an absent one takes it out of both. Every other name stays as the live policy
// had it. A failed read leaves the live policy as it was and writes nothing, but for a word's
// App that the reread merged before the read of the word's own name failed (ErrWordNameUnread,
// below), and a name no secret can carry is ErrNameInvalid before I/O (CheckName).
// A confirming reread writes nothing and adds no changed-answer anchor. Its observation still
// protects every older overlapping metadata read until those flights finish, including a
// listing that takes longer than ListLag. A changed answer is additionally re-described by
// subsequent full loads for the store's ListLag, measured from each listing's start.
//
// A type secret whose value this pod has not decoded at the version and type the reread
// lists is then read and decoded (readValues), on ctx, and the answer is the policy's after that:
// a served secret the live policy refuses answers that refusal, ReasonValueMalformed for a value
// refused, or a reason of the profiles file's (ReasonGitHubAppByName, ReasonGitHubInstallationsNoProfile, ReasonProfileNameTaken).
// A stored secret profiles of other names use answers as the store holds it, served, since what
// a reread tells its caller is whether the write it made took; a request names one of its
// profiles. A profile's name (Profiles.Lookup), or a name of an access word's shape (WordName),
// rereads the profile's source or the word's App, which is the secret the store holds for it, and
// answers the profile or word as the live policy then serves or refuses it; a name of a word's
// shape that the live policy neither serves nor refuses, because its App gets no words, is then
// reread itself as a stored secret, and answers as its reread does, merged and recorded as every
// reread records it: the refusal of a stored secret of it, which the live policy now holds, or
// absent, and never the App's own lookup. Value outcomes are published only while ctx lives.
// When ctx ends before the outcome is recorded, the metadata remains merged but the value
// is unchecked: RefreshOne answers ErrValueUnchecked wrapping ctx's error, with a Lookup that
// holds Moved alone rather than one the value read never checked. What the reread merged stays
// live, and the value is read at the next load or reread. Each of its callers tells that apart
// from a reread that merged nothing: the reread route answers a session's 503 REQUEST_ENDED, and
// logs it as a failed reread when it ran after a 202 that nobody waits on, and tells the other
// pods to reread the name either way, since this pod now serves the tags it read; the miss path
// takes it as its request's own failure; and the reread listener (cmd/cipherd), which a peer's
// notification drives, takes it as a reread that ran. A reread of a word's name whose App's
// reread has merged and whose own read of the name then fails answers ErrWordNameUnread, which
// the reread route tells the other pods of as it does an ErrValueUnchecked, since the App's new
// state is live here, and which the miss path and the reread listener take as any other failed
// reread.
//
// Once name passes CheckName, the answer's Moved is every name whose value the reread may have
// moved (movedByReread), read against the live set as it stood when RefreshOne began, whatever
// the reread came to: the names whose held values the airlock's proxy drops (cmd/cipherd). It is
// set on an error too, ErrValueUnchecked or a reread that merged nothing, since a peer's
// notification is the signal that a stored value has a new one even where this pod's own reread
// failed. RefreshOne takes that set itself, so no caller reads what moved against another one.
//
// Before answering, RefreshOne waits for the ordered effects of its own winning publications,
// including metadata, value outcomes and a word-name fallback. Get sees each publication before
// that wait, which holds no lock. Earlier queued effects run first; later publications do not
// extend the wait, and it never waits for a full load's store I/O. When ctx ends first, the
// Lookup/error answer and the queued effects are unchanged. A reread that queued no effect waits
// for none.
func (c *Current) RefreshOne(ctx context.Context, name string) (Lookup, error) {
	return c.refresh(ctx, name, secretstore.ReadOptions{})
}

// RefreshUnserved is RefreshOne for a name a session asked for that the live policy does not
// serve, the requests miss path's reread: the same reread and merge, with the store let answer
// its last List, whatever its age (secretstore.ReadOptions.FromLastList). Any session
// may ask for such a name every few seconds. A store with a request budget answers
// without a call; a store with no kept listing asks its service. A write's reread is
// RefreshOne, which still asks for the write subject to the store's request budget.
func (c *Current) RefreshUnserved(ctx context.Context, name string) (Lookup, error) {
	return c.refresh(ctx, name, secretstore.ReadOptions{FromLastList: true})
}

// refresh is RefreshOne, its Describe asked with opts.
func (c *Current) refresh(ctx context.Context, name string, opts secretstore.ReadOptions) (Lookup, error) {
	if err := c.CheckName(name); err != nil {
		return Lookup{}, err
	}
	before := c.Get()
	lk, written, err := c.refreshOne(ctx, name, opts)
	lk.Moved = c.movedByReread(name, before)
	if written != nil {
		select {
		case <-written:
		case <-ctx.Done():
		}
	}
	return lk, err
}

// refreshOne is RefreshOne for a name CheckName passed, but for Moved and the wait, its Describes
// asked with opts. written closes once the effects of the last publication it made are written,
// and is nil where none of its publications queued an effect; it is answered beside an error too.
func (c *Current) refreshOne(ctx context.Context, name string, opts secretstore.ReadOptions) (Lookup, <-chan struct{}, error) {
	// A profile's or access word's name is no secret in the store: the secret a reread of it reads
	// is its source, and the answer is the profile or word as the policy then serves or refuses it.
	read, profile := rereadSource(c.Get().profiles, name)
	lk, written, err := c.rereadAndRead(ctx, read, opts)
	if err != nil {
		return Lookup{}, written, err
	}
	live := c.Get()
	if profile {
		if got := profileLookup(live, name); got.Served || got.Reason != "" {
			return got, written, nil
		}
		if refusal, refused := live.Refused[c.storeID(read)]; refused {
			return Lookup{Reason: refusal.Reason, Owner: refusal.Owner}, written, nil
		}
		// The live set neither serves nor refuses the name as a profile or word, as when the App a
		// word's shape names gets no words, so the name is whatever the store holds under it: the
		// App's own lookup, which the reread above answered, is the answer for no name but the
		// App's. The name is reread itself, so its answer is merged and recorded as every reread
		// records it (a stored secret of it records ReasonNameIsAccessWord in the live set); the
		// App's reread has merged and published by now, so a failure here is not one that merged
		// nothing (ErrWordNameUnread). A word's shape is never served as a stored secret (the load
		// refuses it), so what that reread answers needs no check against the live set.
		own, ownWritten, err := c.rereadAndRead(ctx, name, opts)
		if err != nil && !errors.Is(err, ErrValueUnchecked) {
			err = fmt.Errorf("%w: %w", ErrWordNameUnread, err)
		}
		return own, laterEffect(written, ownWritten), err
	}
	if lk.Served {
		if refusal, refused := live.Refused[c.storeID(name)]; refused {
			return Lookup{Reason: refusal.Reason, Owner: refusal.Owner}, written, nil
		}
		if refusal, refused := live.profileRefused[name]; refused {
			return Lookup{Reason: refusal.Reason, Owner: refusal.Owner}, written, nil
		}
	}
	return lk, written, nil
}

// rereadAndRead is reread of name and the value read it calls for (readValues), on ctx: the
// reread's Lookup once both are recorded; its error where the reread merged nothing; and
// ErrValueUnchecked wrapping ctx's error where the reread merged and the value read was cut.
// written closes once the effects of the later of its two publications are written, and is nil
// where neither queued an effect; a reread that merged answers it beside ErrValueUnchecked too.
func (c *Current) rereadAndRead(ctx context.Context, name string, opts secretstore.ReadOptions) (Lookup, <-chan struct{}, error) {
	lk, reads, merged, err := c.reread(ctx, name, opts)
	if err != nil {
		return Lookup{}, nil, err
	}
	valued, err := c.readValues(ctx, ctx, reads, false)
	written := laterEffect(merged, valued)
	if err != nil {
		return Lookup{}, written, fmt.Errorf("%w: %w", ErrValueUnchecked, err)
	}
	return lk, written, nil
}

// rereadSource is the stored secret a reread of name reads, and whether name is a profile's or an
// access word's: a profile's source (Profiles.SourceOf), the App a name of a word's shape names
// (WordName) where p holds no profile of it, so a reread of a word of an App the live set does not
// hold yet, one created since the last load, reads that App; and name itself for any other name.
func rereadSource(p Profiles, name string) (source string, profile bool) {
	if source, profile = p.SourceOf(name); profile {
		return source, true
	}
	if app, _, word := WordName(name); word {
		return app, true
	}
	return name, false
}

// profileLookup is the Lookup of the profile name as set holds it: served, as the Secret its
// source makes and at its source's value version, or refused, with that refusal.
func profileLookup(set *Set, name string) Lookup {
	if secret, served := set.Secrets[name]; served {
		return Lookup{Secret: secret, Served: true, version: set.versions[name]}
	}
	refusal := set.Refused[profileKey(name)]
	return Lookup{Reason: refusal.Reason, Owner: refusal.Owner}
}

// RereadNames is every name a reread of name may have given a new value: the stored secret the
// reread reads, which is name or, for a profile's name, the profile's source, or, for a name of
// an access word's shape, the word's App (RefreshOne, rereadSource), and each profile of that
// source (Profiles.Of), since every one of them is served from that one stored value. The
// airlock's proxy holds a grant's values by the name the grant was released
// under, a profile's own name for a profile, so a reread that moved that value (Lookup.Moved)
// drops each of these from it (cmd/cipherd), and a new value of a source reaches every profile of
// it rather than only a grant of the name that was reread. A name no profile is of, or that the
// policy has never heard of, is itself alone.
func (c *Current) RereadNames(name string) []string {
	return rereadNames(c.Get().profiles, name)
}

// rereadNames is the names associated with name under p: the stored secret a reread of it reads
// (rereadSource), every profile or access word of that source, and name itself.
func rereadNames(p Profiles, name string) []string {
	source, _ := rereadSource(p, name)
	names := []string{source}
	for _, profile := range p.Of(source) {
		if !slices.Contains(names, profile) {
			names = append(names, profile)
		}
	}
	if !slices.Contains(names, name) {
		names = append(names, name)
	}
	return names
}

// movedByReread is the names whose value a reread of name may have moved, read against before,
// the live set as it stood when RefreshOne began: RereadNames(name) where the reread moved the
// value version (Set.ValueVersion) of a name served from the stored secret it read, or where
// neither set lists a version of any of them, and none where both list the same versions. A type
// secret's served names each carry its value version, which a reread moves only when the store
// holds a new value, so a reread that finds the value the policy held gave no name a new one:
// what a proxy holds of it was minted from that same value and is spent until it nears its
// expiry, rather than minted again for each held grant of each profile of the source at every
// reread anyone may ask for. A stored value has no version the policy lists, and nor does a name
// neither set serves, so for those the reread is the only signal of a new value, and every one of
// its names is moved. The live set is read after the reread, so a reload that moved a version in
// between counts as moved too.
func (c *Current) movedByReread(name string, before *Set) []string {
	live := c.Get()
	names := rereadNames(live.profiles, name)
	for _, was := range rereadNames(before.profiles, name) {
		if !slices.Contains(names, was) {
			names = append(names, was)
		}
	}
	listed := false
	for _, served := range names {
		was := before.ValueVersion(served)
		if was != live.ValueVersion(served) {
			return names
		}
		listed = listed || was != ""
	}
	if listed {
		return nil
	}
	return names
}

// reread registers before metadata I/O, asks its Describe with opts and rebases its answer
// without repeating that I/O. Its channel closes once the effect its winning publication queued
// is written, and is nil where that publication changed nothing.
func (c *Current) reread(ctx context.Context, name string, opts secretstore.ReadOptions) (Lookup, []valueRead, <-chan struct{}, error) {
	ticket, start, err := c.register(ctx, name)
	if err != nil {
		return Lookup{}, nil, nil, err
	}
	defer c.finish([]uint64{ticket})
	fullBefore := start.fullStarted.ticket
	lk, err := c.loader.loadOne(ctx, name, opts)
	if err != nil {
		return Lookup{}, nil, nil, err
	}
	at, id := c.now(), c.storeID(name)
	lag := c.loader.Store.ListLag()
	for {
		if err := ctx.Err(); err != nil {
			return Lookup{}, nil, nil, err
		}
		before := c.state.Load()
		next := *before
		answer := lk
		// A full publication is not a per-name fence. Only one published since this read
		// registered can supersede it, and only when its listing started beyond ListLag
		// after this Describe returned. This also keeps clock replacement independent of
		// full loads completed before the reread began.
		listingSuperseded := before.fullStarted.ticket != fullBefore &&
			before.fullStarted.at.Sub(at) > lag
		if before.observations[name].ticket > ticket || listingSuperseded {
			answer = lookupIn(before.base, name, id)
		} else {
			next.observations = maps.Clone(before.observations)
			next.observations[name] = observationFence{ticket: ticket, at: at}
			if !answers(before.base, name, id, lk) {
				merged := metadataMerge{set: *before.base}
				merged.put(name, id, lk)
				next.base = setOf(c.loader.Profiles, merged.set.Secrets, merged.set.Refused, merged.set.Pending, merged.set.versions)
				next.recent = maps.Clone(before.recent)
				next.recent[name] = at
			}
		}
		read, unread := c.listOne(&next, name)
		var queued <-chan struct{}
		if next.base != before.base {
			next.live = c.withhold(&next)
			queued = next.enqueue(policyEffect{before: before.live, next: next.live})
		}
		if c.state.CompareAndSwap(before, &next) {
			c.startEffects()
			if unread {
				return answer, []valueRead{read}, queued, nil
			}
			return answer, nil, queued, nil
		}
	}
}

// CheckName answers ErrNameInvalid for a name no secret under the prefix can carry (free text, or
// one whose Secrets Manager name would pass its length limit) and nil for any other, by the rule
// LoadOne applies, before it spends a reread.
func (c *Current) CheckName(name string) error {
	_, _, err := c.loader.secretName(name)
	return err
}

// storeID is the whole name in the store of the secret a session asks for as name, a name
// CheckName passed: the key its refusal has in Set.Refused.
func (c *Current) storeID(name string) string { return c.loader.Prefix + slugOf(name) }

// PendingValue reports whether set holds the secret a session asks for as name waiting for its
// first value (Set.Pending, ReasonPendingValue), not served, and still waiting by c's clock
// (pendingAt), which c's loads and rereads weigh it by too (NewCurrent): a request for it is refused
// ErrPendingValue rather than ErrUnknownSecret. The age is checked here, not only at load, so a set
// no load or reread has replaced since (a reread the miss-path limit refused, or one that failed)
// stops answering pending at the window, as the policy's own reason would.
func (c *Current) PendingValue(set *Set, name string) bool {
	if _, served := set.Secrets[name]; served || c.CheckName(name) != nil {
		return false
	}
	waiting, ok := set.Pending[c.storeID(name)]
	return ok && pendingAt(waiting.Created, c.now())
}

// answers reports whether set already answers name, whose whole name in the store is id, as lk
// does: the same secret served at the same value version, the same refusal, the same wait for a
// value, or none of them.
func answers(set *Set, name, id string, lk Lookup) bool {
	if set == nil {
		return !lk.Served && lk.Reason == ReasonAbsent
	}
	secret, served := set.Secrets[name]
	return served == lk.Served && secret == lk.Secret && set.versions[name] == lk.version && set.Refused[id] == lk.refusal() && set.Pending[id] == lk.pending()
}

// list synchronizes value identities with the candidate's base and returns unchecked reads.
// listOne clones only entries it changes; published valueState objects are never mutated.
func (c *Current) list(p *publication) []valueRead {
	cloned := false
	for name := range p.values {
		if _, served := p.base.Secrets[name]; !served {
			ownMap(&p.values, &cloned)
			delete(p.values, name)
		}
	}
	var reads []valueRead
	for name := range p.base.Secrets {
		if read, unread := c.listValue(p, name, &cloned); unread {
			reads = append(reads, read)
		}
	}
	slices.SortFunc(reads, func(a, b valueRead) int { return strings.Compare(a.name, b.name) })
	return reads
}

func (c *Current) listOne(p *publication, name string) (valueRead, bool) {
	cloned := false
	return c.listValue(p, name, &cloned)
}

func (c *Current) listValue(p *publication, name string, cloned *bool) (valueRead, bool) {
	secret, served := p.base.Secrets[name]
	secretType, source, minted, err := ParseTypeSource(secret.Source)
	state, known := p.values[name]
	if !served || !minted || err != nil {
		if known {
			ownMap(&p.values, cloned)
			delete(p.values, name)
		}
		return valueRead{}, false
	}
	key := valueKey{version: p.base.versions[name], secretType: secretType}
	if known && state.source != source {
		state = valueState{}
	}
	if !known || state.listed != key || state.source != source {
		state.listed, state.source = key, source
		ownMap(&p.values, cloned)
		p.values[name] = state
	}
	if state.decoded == key {
		return valueRead{}, false
	}
	return valueRead{name: name, source: source, key: key}, true
}

// readValues performs I/O once and publishes only outcomes whose source/version/type identity
// remains current on every CAS retry. Full loads record completed outcomes even after ctx ends;
// rereads use ctx as wait too, and record nothing after their caller ends. Its channel closes
// once the effect its winning publication queued is written, and is nil where it queued none.
func (c *Current) readValues(ctx, wait context.Context, reads []valueRead, first bool) (<-chan struct{}, error) {
	if len(reads) == 0 {
		return nil, nil
	}
	var cut error
	outcomes := make([]valueOutcome, 0, len(reads))
	for _, read := range reads {
		// This read's start precedes any refusal it must not clear. Registration uses the
		// same CAS sequence as metadata and mint refusal publication, without a shared lock.
		for {
			before := c.state.Load()
			next := *before
			next.seq++
			if c.state.CompareAndSwap(before, &next) {
				read.ticket = next.seq
				break
			}
		}
		c.loader.StoreReads.Inc(readValue)
		value, err := c.loader.Store.Read(ctx, read.source, secretstore.ReadOptions{})
		if err != nil && ctx.Err() != nil {
			cut = ctx.Err()
			break
		}
		outcome := valueOutcome{valueRead: read}
		switch {
		case errors.Is(err, secretstore.ErrValueNotText):
			// The sentinel's own words: the store's error around it names the call and the
			// secret, which the refusal's line names already.
			outcome.refused, outcome.why = true, secretstore.ErrValueNotText.Error()
		case err != nil:
			outcome.err = err
		default:
			if err := DecodeValue(read.key.secretType, value); err != nil {
				outcome.refused, outcome.why = true, err.Error()
			}
		}
		outcomes = append(outcomes, outcome)
	}
	if len(outcomes) == 0 {
		return nil, cut
	}
	for {
		if err := wait.Err(); err != nil {
			return nil, err
		}
		before := c.state.Load()
		next := *before
		var events []valueOutcome
		changed := false
		cloned := false
		for _, o := range outcomes {
			state, known := next.values[o.name]
			if !known || state.listed != o.key || state.source != o.source ||
				state.refusalTicket > o.ticket || (o.err != nil && state.decoded == o.key) {
				continue
			}
			old := state
			if o.err != nil {
				if !state.failing {
					events = append(events, o)
					state.failing = true
				}
				if state.refused && state.refusedAt != o.key.version {
					state.refused, state.why, changed = false, "", true
				}
			} else {
				if state.failing {
					events = append(events, o)
					state.failing = false
				}
				state.decoded = o.key
				if state.refused != o.refused || state.why != o.why {
					changed = true
				}
				state.refused, state.refusedAt, state.why = o.refused, o.key.version, o.why
			}
			if old != state {
				ownMap(&next.values, &cloned)
				next.values[o.name] = state
			}
		}
		if !cloned {
			return nil, cut
		}
		if changed {
			next.live = c.withhold(&next)
		}
		var queued <-chan struct{}
		if changed || len(events) != 0 {
			queued = next.enqueue(policyEffect{before: before.live, next: next.live, first: first, values: events})
		}
		if c.state.CompareAndSwap(before, &next) {
			c.startEffects()
			return queued, cut
		}
	}
}

// RefuseValue refuses the value of the type secret name at version, read as type, as
// a load's decode refuses one (ReasonValueMalformed): the mint path calls it when
// secrets.ParseValue refused the value a release read, with the version the live policy listed
// for name when that release read it (Set.ValueVersion), the type that release decoded it under,
// and the minter's error, the refusal's Detail, which never quotes the value; so a pod whose own
// load could not read the value refuses the secret from its first mint. A key that is no longer
// the one listed - a load or reread has listed a new value since, or a retag a new type for the
// same value - is not refused, since that key is decoded afresh; nor is a name Current holds no
// type secret for. It publishes only while ctx lives, revalidating identity after every CAS
// conflict. After publication it waits for that publication's ordered effects until ctx ends;
// later publications do not extend the wait. Ending the wait leaves the refusal and its effects
// published. A release supplies its request's bound without its caller's cancellation.
func (c *Current) RefuseValue(ctx context.Context, name, version, secretType string, cause error) {
	// A profile or access word has no value of its own: what a release of it decoded is its
	// source's, so the refusal is the source's, as a load's would be, and every profile or word
	// of the source is refused or withdrawn with it (withhold).
	initial := c.state.Load()
	name, _ = initial.live.profiles.SourceOf(name)
	identity, held := initial.values[name]
	key := valueKey{version: version, secretType: secretType}
	if !held || identity.listed != key {
		return
	}
	why := ""
	if cause != nil {
		why = cause.Error()
	}
	for {
		if ctx.Err() != nil {
			return
		}
		before := c.state.Load()
		state, known := before.values[name]
		if !known || state.listed != key || state.source != identity.source {
			return
		}
		next := *before
		next.seq++
		changed := !state.refused || state.why != why
		state.refused, state.refusedAt, state.why, state.refusalTicket = true, version, why, next.seq
		next.values = maps.Clone(before.values)
		next.values[name] = state
		if changed {
			next.live = c.withhold(&next)
			next.enqueue(policyEffect{before: before.live, next: next.live})
		}
		if c.state.CompareAndSwap(before, &next) {
			c.startEffects()
			if next.drained != next.generation {
				select {
				case <-next.lastEffect:
				case <-ctx.Done():
				}
			}
			return
		}
	}
}

// withhold is base as Current serves it: each type secret whose value is refused
// (valueState.refused) taken out of Secrets and put in Refused under ReasonValueMalformed, with
// its owner tag, and then the profiles applied (Profiles.apply), with none refused too, so every
// set published by metadata, value outcomes and mint refusals holds the same profiles.
func (c *Current) withhold(p *publication) *Set {
	set := p.base
	var served map[string]Secret
	var refused map[string]Refusal
	for name, state := range p.values {
		secret, held := p.base.Secrets[name]
		if !state.refused || !held {
			continue
		}
		if served == nil {
			served = maps.Clone(p.base.Secrets)
			refused = make(map[string]Refusal, len(p.base.Refused)+1)
			maps.Copy(refused, p.base.Refused)
		}
		delete(served, name)
		refused[c.storeID(name)] = Refusal{Reason: ReasonValueMalformed, Owner: secret.Owner, Detail: state.why, SupersededBy: secret.SupersededBy}
	}
	if served != nil {
		set = setOf(c.loader.Profiles, served, refused, p.base.Pending, p.base.versions)
	}
	applied := c.loader.Profiles.apply(set, c.loader.Prefix, c.loader.UppercaseNamesOff)
	// apply and withhold can return their input. Attach the directory to a fresh Set header,
	// never to an alias that an earlier publication already exposed.
	live := *applied
	live.groups = c.loader.Groups
	return &live
}

// writeChanges emits the immutable publication's refusal, servable and pending transitions
// in store-name order. Only the on-demand effect worker calls it, after publication.
//
// The first publish of c, the one with no live set before it, writes ProfilesAppliedMessage after
// those lines, once: c is the process's one policy, so that is once per process.
func (c *Current) writeChanges(live, next *Set, first bool) {
	var before map[string]Refusal
	var waited map[string]Pending
	if live != nil {
		before, waited = live.Refused, live.Pending
	}
	var changed []string
	for id, now := range next.Refused {
		if was, refused := before[id]; !refused || was.Reason != now.Reason {
			changed = append(changed, id)
		}
	}
	for id := range before {
		if _, refused := next.Refused[id]; !refused {
			changed = append(changed, id)
		}
	}
	for id := range next.Pending {
		_, waiting := waited[id]
		_, refused := before[id]
		if !waiting && !refused {
			changed = append(changed, id)
		}
	}
	slices.Sort(changed)
	for _, id := range changed {
		was, wasRefused := before[id]
		now, refused := next.Refused[id]
		pending, waits := next.Pending[id]
		switch {
		case refused && !wasRefused:
			slog.Error(RefusedMessage, refusedAttrs(id, now, first, "")...)
		case refused:
			slog.Error(RefusedMessage, refusedAttrs(id, now, false, was.Reason)...)
		case waits && !wasRefused:
			slog.Info(PendingMessage, "name", id, "reason", ReasonPendingValue, "owner", pending.Owner, "first_load", first)
		case waits:
			slog.Info(ServableMessage, "name", id, "reason", was.Reason, "owner", was.Owner, "now", "pending")
		case c.serves(next, id):
			slog.Info(ServableMessage, "name", id, "reason", was.Reason, "owner", was.Owner, "now", "servable")
		default:
			slog.Info(ServableMessage, "name", id, "reason", was.Reason, "owner", was.Owner, "now", "absent")
		}
	}
	if live == nil {
		c.profilesApplied(next)
	}
}

// refusedAttrs are RefusedMessage's fields for the refusal of id: name, reason, owner, first_load,
// was where the reason before it is not "", and detail where the refusal carries one.
func refusedAttrs(id string, refusal Refusal, first bool, was string) []any {
	attrs := []any{"name", id, "reason", refusal.Reason, "owner", refusal.Owner, "first_load", first}
	if was != "" {
		attrs = append(attrs, "was", was)
	}
	if refusal.Detail != "" {
		attrs = append(attrs, "detail", refusal.Detail)
	}
	return attrs
}

// profilesApplied writes ProfilesAppliedMessage for next, the first set c makes live: how many
// of the profiles file's entries it serves and how many it refuses, and the file's digest.
func (c *Current) profilesApplied(next *Set) {
	served, refused := 0, 0
	for _, name := range c.loader.Profiles.Names() {
		if _, held := next.Refused[profileKey(name)]; held {
			refused++
		} else if next.Secrets[name].Profile != nil {
			served++
		}
	}
	slog.Info(ProfilesAppliedMessage, "served", served, "refused", refused, "file_digest", c.loader.Profiles.fileDigest)
}

// serves reports whether set serves the secret whose whole name in the store is id, or, for a
// profile's key (profileKey), the profile of that name. One outside the prefix, or whose name
// under it gives back no name of either form (SlugToName, ReasonNameMalformed), maps to no name a
// session asks for, so it is served by no set and never taken for the secret its name would fold
// onto.
func (c *Current) serves(set *Set, id string) bool {
	if name, profile := strings.CutPrefix(id, profileKeyPrefix); profile {
		_, served := set.Secrets[name]
		return served
	}
	slug, ok := strings.CutPrefix(id, c.loader.Prefix)
	if !ok {
		return false
	}
	name, ok := NameOfSlug(slug)
	if !ok {
		return false
	}
	_, served := set.Secrets[name]
	return served
}

// Get answers the live policy from one coherent publication.
func (c *Current) Get() *Set { return c.state.Load().live }

// Namespaces is the namespaces the profiles file declares (Profiles.Namespaces): the deployment's
// own, every other namespace of a dotted name being the person's whose email's local part it is
// (ReasonNamespaceOwnerMismatch). The file is read once, at boot, so the answer never changes.
func (c *Current) Namespaces() []string { return c.loader.Profiles.Namespaces() }
