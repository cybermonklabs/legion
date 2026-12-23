// person.go is the Client's reader of Dispatch's person route: what kind of member a person is
// (MemberKind) and whether Dispatch holds them (Person), both read from one cached answer per
// person, one call in flight per person, and one memory per person of a call that failed.
package projectaccess

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/clock"
)

// failureTTL is Client.FailureTTL where the broker sets none: how long a read of the person route
// that failed is the answer to the next reads of the same person, MemberKind's, Person's and the
// hold gate's alike, counted from when the failure came back: while Dispatch does not answer, those
// reads fail at once rather than each waiting up to requestTimeout for a call of its own. It is
// also how long a call may be in flight before a later read of the same person stops joining it and
// answers errStillAsking at once, so a Dispatch that hangs does not make every check wait its own
// bound for the one ten-second call. One person route answers a trade's membership decision and its
// hold, so both retry at this one short bound. A failure is no answer, and the read is asked again
// once it passes.
const failureTTL = 2 * time.Second

// failureTTL is c.FailureTTL where it is set, and the 2 s failureTTL where it is not.
func (c *Client) failureTTL() time.Duration {
	if c.FailureTTL > 0 {
		return c.FailureTTL
	}
	return failureTTL
}

// cachedPerson keeps each fact with its own Dispatch database time. A missing member-kind time
// identifies an older Dispatch; with that time present, a missing held field means Dispatch
// could not read the hold. at records when the broker asked.
type cachedPerson struct {
	kind     string
	kindAsOf time.Time
	held     *bool
	asOf     time.Time
	until    time.Time
	at       time.Time
	// Only set on an answer handed back while its save is still in flight.
	pendingHoldSave bool
}

// failedRead is a read of the person route that failed, and when the failure came back.
type failedRead struct {
	err error
	at  time.Time
}

// personFlight is one call of the person route for a person, which every read of that person made
// while it is in flight waits on: answer and err are its outcome, set before done closes. startedAt
// is when the call began, by the client's clock. A joining reader measures its wait from there.
type personFlight struct {
	done      chan struct{}
	startedAt time.Time
	answer    cachedPerson
	err       error
	// A valid held answer, published before its save starts. Protected by Client.mu.
	observedHold cachedPerson
}

// cachedOnlyKey marks a context whose person questions are answered from the cache alone
// (CachedOnly).
type cachedOnlyKey struct{}

// ErrNotCached is a question asked under CachedOnly that the cache holds no young answer to: no
// call to Dispatch was made, and nothing is known of the person.
var ErrNotCached = errors.New("projectaccess: no young answer is cached")

// CachedOnly is ctx for person questions the cache alone answers: Person and MemberKind under it
// answer a cached answer while it is young, as without it, and ErrNotCached where they would ask
// Dispatch, which they neither ask nor wait on. It is for a caller with no time left to ask, as
// the hold gate is for a check whose caller's deadline leaves it none (hold.Gate.Decide).
// A ctx marked Fresh as well asks Dispatch even so, since personAnswer reads Fresh first. No
// caller marks both: the hold gate is the one caller that marks CachedOnly, and the request
// machine's project reads, the ones that mark Fresh (requests' atDecision and decisionFacts),
// never check a hold.
func CachedOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, cachedOnlyKey{}, true)
}

// cachedOnly reports whether ctx is one CachedOnly made, or derived from one.
func cachedOnly(ctx context.Context) bool {
	marked, _ := ctx.Value(cachedOnlyKey{}).(bool)
	return marked
}

// MemberKind is the person's member kind, from the cached person answer while it is younger than
// CacheTTL, unless ctx is one Fresh made. It reads the live kind from an older Dispatch that
// sends no member_kind_as_of, and from one that read the kind but not the hold: one of MemberFull,
// MemberRestricted and MemberNone. Any other answer, an empty one included, is ErrUnknownMemberKind
// naming it; such an answer is cached for failureTTL from when it was asked, so a Dispatch that
// starts answering a kind the broker knows is read soon.
//
// Reads of one person in flight together, MemberKind's and Person's alike, share one call to
// Dispatch, which runs on none of their contexts, so a reader that gives up ends only its own
// wait; and a read that failed is the answer to that person's next reads, MemberKind's and
// Person's alike, for failureTTL from when it came back. So while Dispatch does not answer, a
// person's reads wait on one call at a time, each for no longer than that call's requestTimeout,
// rather than each making a call of its own. A read under Fresh, or one under AskedNow, joins no
// call already in flight, which may have been asked before the change it must see, and takes no
// kept failure: it asks Dispatch itself (personAnswerNow). Under CachedOnly it answers a young
// cached answer or ErrNotCached, and asks nothing.
//
// A client given a Keeper (Keep) answers a read Dispatch did not answer (Unanswered: no answer, a
// timeout, the caller's own bound included, or Dispatch's own outage status) from the member kind
// it kept for the person (keptKind): MemberFull for a person last kept full, and the read's failure
// for everyone else, as with no Keeper. Every other failure is returned as it is: Dispatch refusing
// the broker's own account, a kind this broker does not know, an answer it cannot read, and a read
// whose caller hung up (context.Canceled), which says nothing of Dispatch.
func (c *Client) MemberKind(ctx context.Context, person string) (string, error) {
	person = record.CanonicalLogin(person)
	if person == "" {
		return "", errors.New("projectaccess: a member kind is asked of a person, and none was named")
	}
	answer, err := c.personAnswer(ctx, person, func(cached cachedPerson) time.Duration {
		if !knownKind(cached.kind) {
			return c.failureTTL()
		}
		return CacheTTL
	}, nil)
	if err != nil {
		if c.kept != nil && Unanswered(err) {
			return c.keptKind(ctx, person, err)
		}
		return "", err
	}
	if !knownKind(answer.kind) {
		return "", fmt.Errorf("%w: %q for %s", ErrUnknownMemberKind, answer.kind, person)
	}
	return answer.kind, nil
}

// knownKind reports whether kind is one of the three member kinds this broker knows.
func knownKind(kind string) bool {
	switch kind {
	case MemberFull, MemberRestricted, MemberNone:
		return true
	}
	return false
}

// PersonAnswer is Dispatch's answer on its person route for one person, as Person reads it.
type PersonAnswer struct {
	// MemberKind is the member kind Dispatch answered, passed on whatever it is: MemberKind is
	// the check of it.
	MemberKind string
	// Held is whether Dispatch holds the person's credentials until they sign in again.
	Held bool
	// AsOf is the database time of the read Dispatch's answer rests on (as_of): the clock by
	// which a later answer is told from an earlier one, whichever broker process asked.
	AsOf time.Time
	// NotHeldUntil is the optional deadline on a not-held answer. Past it the answer is no longer
	// served (hold.Gate.Decide). The zero time means the answer named no deadline.
	NotHeldUntil time.Time
	// AskedAt is when the question this answers was asked, by the client's clock, read before it
	// was sent. Every read of one cached answer carries the same AskedAt.
	AskedAt time.Time
	// Unkept is, for a held answer, why the broker's database keeps no answer yet that Dispatch
	// holds the person: the failure of the last write of the held answer the client could not
	// keep (keepHeldAgain), or errKeepsNothing for a client never given a keeper (Keep). It is nil
	// for an answer that is not held, and once a write keeps the held answer.
	Unkept error
}

// Person is Dispatch's answer for person: their member kind, whether Dispatch holds them, the
// time its answer rests on, and its optional deadline. It reads the cached person answer MemberKind reads, while it is
// younger than CacheTTL, whatever its deadline: the gate judges that at each use
// (hold.Gate.Decide). ErrNoHeldField covers both an older Dispatch without member_kind_as_of and
// a Dispatch that read the member kind but could not read held. These answers are cached for
// CacheTTL as usual. With a member-kind time and held but no as_of, the hold cannot be ordered
// and is a failure. None of these answers means not held. An unknown member kind is still an
// answer here if its hold and both times decode.
// Dispatch refusing the broker's own account is dispatchread.ErrBrokerRefused, as for
// MemberKind, and every other failure is a failure to ask. It shares a call in flight, and a
// failure kept, as MemberKind does. A held answer the client could not keep is written again
// before it is answered, and carries Unkept while no write takes it.
func (c *Client) Person(ctx context.Context, person string) (PersonAnswer, error) {
	return c.person(ctx, person, nil)
}

type personFlightBudget struct {
	clock            clock.Clock
	age              time.Duration
	startOnCacheMiss bool
}

// PendingPersonAsk says the reader stopped waiting before the shared question's
// original deadline. The question may still supply a timely held answer.
type PendingPersonAsk struct {
	Until time.Time
	cause error
}

func (p *PendingPersonAsk) Error() string { return p.cause.Error() }
func (p *PendingPersonAsk) Unwrap() error { return p.cause }

func (b *personFlightBudget) deadline(age time.Duration) time.Time {
	if b == nil || age >= b.age {
		return time.Time{}
	}
	return b.clock.Now().Add(b.age - age)
}

func pendingPersonAsk(until time.Time, err error) error {
	if until.IsZero() {
		return err
	}
	return &PendingPersonAsk{Until: until, cause: err}
}

// PersonWaitingForAsk can join the person's current question until it reaches
// maxAge or ctx ends, whichever is earlier. It starts no second question and
// leaves the ordinary failure window in place for other readers.
func (c *Client) PersonWaitingForAsk(ctx context.Context, person string, cclock clock.Clock, maxAge time.Duration) (PersonAnswer, error) {
	return c.person(ctx, person, &personFlightBudget{clock: cclock, age: maxAge})
}

// PersonStartingAsk uses an available answer without waiting. On a miss it
// starts a question if necessary and reports the original deadline as pending.
func (c *Client) PersonStartingAsk(ctx context.Context, person string, cclock clock.Clock, maxAge time.Duration) (PersonAnswer, error) {
	return c.person(CachedOnly(ctx), person, &personFlightBudget{clock: cclock, age: maxAge, startOnCacheMiss: true})
}

func (c *Client) person(ctx context.Context, person string, budget *personFlightBudget) (PersonAnswer, error) {
	person = record.CanonicalLogin(person)
	if person == "" {
		return PersonAnswer{}, errors.New("projectaccess: a person's answer is asked of a person, and none was named")
	}
	answer, err := c.personAnswer(ctx, person, func(cachedPerson) time.Duration { return CacheTTL }, budget)
	switch {
	case err != nil:
		return PersonAnswer{}, err
	case answer.kindAsOf.IsZero():
		return PersonAnswer{}, fmt.Errorf("%w: %w: %s", ErrNoHeldField, ErrNoMemberKindTime, person)
	case answer.held == nil:
		return PersonAnswer{}, fmt.Errorf("%w: %s", ErrNoHeldField, person)
	case answer.asOf.IsZero():
		return PersonAnswer{}, fmt.Errorf("projectaccess: dispatch's answer for %s names held and no as_of", person)
	}
	read := PersonAnswer{MemberKind: answer.kind, Held: *answer.held, AsOf: answer.asOf, NotHeldUntil: answer.until, AskedAt: answer.at}
	if answer.pendingHoldSave {
		read.Unkept = errNotKeptYet
	} else if read.Held {
		read.Unkept = c.keepHeldAgain(ctx, person)
	}
	return read, nil
}

// personAnswer is the cached answer for person, a canonical login, while it is younger than keep
// says for it, and else the one a call of the person route answers. Under Fresh or AskedNow it is
// personAnswerNow. CachedOnly allows no wait on a cache miss. Only PersonStartingAsk
// can start a question on that path. A failure kept within failureTTL is the answer, with no
// call. Otherwise the read joins the person's call in flight, or starts one, which runs on none of
// its readers' contexts (askPerson): a reader whose own context ends stops waiting, and the call
// goes on for every reader still waiting and for the cache. A reader that joins a call already
// older than failureTTL does not wait: a Dispatch that hangs holds its call open requestTimeout, so
// without this every member-kind check would wait its own bound. Such a check answers
// errStillAsking at once past failureTTL, as a kept failure would, until the call settles.
// PersonWaitingForAsk can instead wait out the original question's budget.
func (c *Client) personAnswer(ctx context.Context, person string, keep func(cachedPerson) time.Duration, budget *personFlightBudget) (cachedPerson, error) {
	if isAskedNow(ctx) {
		return c.personAnswerNow(ctx, person, keep)
	}
	c.mu.Lock()
	if cached, ok := c.people[person]; ok && c.now().Sub(cached.at) < keep(cached) {
		c.mu.Unlock()
		return cached, nil
	}
	cacheOnly := cachedOnly(ctx)
	ttl := c.failureTTL()
	if failed, ok := c.failures[person]; ok && (!cacheOnly || budget != nil) && c.now().Sub(failed.at) < ttl {
		c.mu.Unlock()
		return cachedPerson{}, failed.err
	}
	if cacheOnly && (budget == nil || !budget.startOnCacheMiss || ctx.Err() != nil) {
		var until time.Time
		if flight := c.flights[person]; flight != nil && budget != nil {
			until = budget.deadline(c.now().Sub(flight.startedAt))
		}
		c.mu.Unlock()
		return cachedPerson{}, pendingPersonAsk(until, fmt.Errorf("%w: %s", ErrNotCached, person))
	}
	flight, joined := c.flights[person]
	var until time.Time
	if !joined {
		flight = &personFlight{done: make(chan struct{}), startedAt: c.now()}
		c.flights[person] = flight
		until = budget.deadline(0)
		go c.askPerson(context.WithoutCancel(ctx), person, flight)
	} else {
		limit := ttl
		if budget != nil {
			limit = budget.age
		}
		age := c.now().Sub(flight.startedAt)
		if age >= limit {
			if answer := flight.observedHold; answer.pendingHoldSave {
				c.mu.Unlock()
				return answer, nil
			}
			c.mu.Unlock()
			return cachedPerson{}, fmt.Errorf("%w: dispatch has been asked about %s for over %s with no answer", errStillAsking, person, limit)
		}
		until = budget.deadline(age)
	}
	if cacheOnly {
		if answer := flight.observedHold; answer.pendingHoldSave {
			c.mu.Unlock()
			return answer, nil
		}
		c.mu.Unlock()
		return cachedPerson{}, pendingPersonAsk(until, fmt.Errorf("%w: %s", ErrNotCached, person))
	}
	hook := c.joined
	c.mu.Unlock()
	if joined && hook != nil {
		hook()
	}
	if joined && !until.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = budget.clock.WithDeadline(ctx, until)
		defer cancel()
	}
	select {
	case <-flight.done:
		return flight.answer, flight.err
	case <-ctx.Done():
		select {
		case <-flight.done:
			return flight.answer, flight.err
		default:
		}
		c.mu.Lock()
		observed := flight.observedHold
		c.mu.Unlock()
		if observed.pendingHoldSave {
			return observed, nil
		}
		err := fmt.Errorf("projectaccess: ask dispatch about %s: %w", person, ctx.Err())
		if !until.IsZero() && until.After(budget.clock.Now()) {
			err = pendingPersonAsk(until, err)
		}
		return cachedPerson{}, err
	}
}

// personAnswerNow is personAnswer with no failure an earlier read kept and no call already in
// flight: an answer from the cache younger than keep says unless ctx is one Fresh made, else a
// call of its own on ctx, settled as any other. A read under Fresh asks it, whatever CachedOnly
// says (no caller marks both: the hold gate is the one caller that marks CachedOnly, and the
// request machine's project reads, the ones that mark Fresh, never check a hold), and so does a
// read whose failure lets something through (ListAllowed, and an approver's revoke,
// requests.Machine.RevokeByApprover), so that what it lets through lasts no longer than Dispatch
// does not answer. The call runs on the caller's own context, so a call that failed because that
// context ended, its deadline passed or its caller cancelled, keeps no failure for the person's
// next reads: that ending says nothing of Dispatch. An answer is kept (keepPerson) before it is
// settled.
func (c *Client) personAnswerNow(ctx context.Context, person string, keep func(cachedPerson) time.Duration) (cachedPerson, error) {
	c.mu.Lock()
	if cached, ok := c.people[person]; ok && !fresh(ctx) && c.now().Sub(cached.at) < keep(cached) {
		c.mu.Unlock()
		return cached, nil
	}
	c.mu.Unlock()
	answer, err := c.readPerson(ctx, person, c.now())
	if err != nil && ctx.Err() != nil {
		return cachedPerson{}, err
	}
	if err == nil {
		c.keepPerson(ctx, person, answer)
	}
	c.mu.Lock()
	c.settleLocked(person, answer, err)
	c.mu.Unlock()
	return answer, err
}

// askPerson makes flight's one call of the person route for person. It publishes a valid
// held answer before saving it, so a caller whose wait ends during the save still refuses it.
// The ordinary result is settled after the save, and the flight leaves c.flights under the
// same lock as that settlement.
func (c *Client) askPerson(ctx context.Context, person string, flight *personFlight) {
	answer, err := c.readPerson(ctx, person, c.now())
	if err == nil {
		if answer.held != nil && *answer.held && !answer.asOf.IsZero() && !answer.kindAsOf.IsZero() {
			c.mu.Lock()
			flight.observedHold = answer
			flight.observedHold.pendingHoldSave = true
			c.mu.Unlock()
		}
		c.keepPerson(ctx, person, answer)
	}
	c.mu.Lock()
	delete(c.flights, person)
	c.settleLocked(person, answer, err)
	c.mu.Unlock()
	flight.answer, flight.err = answer, err
	close(flight.done)
}

// settleLocked keeps the outcome of a call of the person route for person: an answer is kept,
// aged from before its question, unless one to a question asked later is already held, and clears
// a kept failure; a failure is kept failureTTL from when it came back. A caller whose own context
// ended settles nothing (personAnswerNow), and the shared call runs on no caller's context
// (askPerson). c.mu is held.
func (c *Client) settleLocked(person string, answer cachedPerson, err error) {
	if len(c.people) >= maxCached || len(c.failures) >= maxCached {
		c.sweepLocked()
	}
	if err != nil {
		if len(c.failures) < maxCached {
			c.failures[person] = failedRead{err: err, at: c.now()}
		}
		return
	}
	delete(c.failures, person)
	if kept, ok := c.people[person]; (!ok || kept.at.Before(answer.at)) && len(c.people) < maxCached {
		c.people[person] = answer
	}
}

// readPerson asks Dispatch's person route about person, a call bounded by requestTimeout, and
// answers what it said as it said it, stamped asked. A 404, whatever its code, is no answer about
// a person.
func (c *Client) readPerson(ctx context.Context, person string, asked time.Time) (cachedPerson, error) {
	var answer struct {
		MemberKind   string    `json:"member_kind"`
		KindAsOf     time.Time `json:"member_kind_as_of"`
		Held         *bool     `json:"held"`
		AsOf         time.Time `json:"as_of"`
		NotHeldUntil time.Time `json:"not_held_until"`
	}
	status, err := c.get(ctx, personPath, url.Values{"person": {person}}, &answer)
	if err != nil {
		return cachedPerson{}, err
	}
	if status == http.StatusNotFound {
		return cachedPerson{}, fmt.Errorf("projectaccess: dispatch answered %d with no answer for %s", status, person)
	}
	return cachedPerson{kind: answer.MemberKind, kindAsOf: answer.KindAsOf, held: answer.Held, asOf: answer.AsOf, until: answer.NotHeldUntil, at: asked}, nil
}
