package policy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// A process serves one policy and can hold the next one ready. The policy it serves is its
// Current, loaded from the profiles file, the policy configuration and the secret store the
// deployment gives it. The one it holds ready is a second Current of the candidate's own three
// (NewCandidateOn), which holds that store completely, publishes nothing, serves nobody and
// commits nothing. The process switches to it in place, without a restart, once an activation
// moves the committed head to its generation (SelectPrepared), and the activation commits only
// while every address it names has such a process (store.ActivatePolicy), so a rollout refuses no
// decision for want of a process that reaches the head.

// PrepareFailedAgainMessage is the line a serving process writes, at WARN, when preparing its
// candidate again fails: it keeps the candidate it holds, if any, and tries again. A failure there
// never touches the policy the process serves.
const PrepareFailedAgainMessage = "broker: loading this process's candidate policy failed; it serves the committed policy and tries the candidate again"

// CandidateAdoptedMessage is the line a process writes when it switches to the candidate it had
// prepared (SelectPrepared), naming the committed head it publishes from then on.
const CandidateAdoptedMessage = "broker: this process now serves the profile generation it had prepared"

// ErrNoCandidate is a caller asking for the candidate of a process that holds none: the
// deployment mounted no candidate inputs, or no load of them has succeeded yet.
var ErrNoCandidate = errors.New("this process holds no prepared candidate policy")

// NewCandidateOn builds the candidate a serving process holds ready: a Current of loader, the
// candidate's own profiles file, policy configuration and secret store, staged from the start, so
// no load of it commits or publishes. It prepares it once before it answers, from the served policy
// where they share one store (Loader.Beside) and otherwise by a load of its own, and answers that
// error: its caller then serves the committed policy with no candidate, offers none, which keeps an
// activation from committing (store.ActivatePolicy), and builds one again later. HoldCandidate keeps
// it ready.
//
// loader.Activation must be nil: a candidate offers itself to nobody and activates nothing. Its
// Revisions is the same store the serving policy uses, which it reads for the head its load
// reads over and never writes.
func NewCandidateOn(ctx context.Context, loader Loader, clk clock.Clock) (*Current, error) {
	if loader.Activation != nil {
		return nil, errors.New("broker: a candidate policy takes part in no activation of its own")
	}
	if loader.Revisions == nil {
		return nil, errors.New("broker: a candidate policy needs the revision store its head is read from")
	}
	if loader.Beside != nil && loader.Beside.inputs.Load().configuration.Prefix != loader.Configuration.Prefix {
		return nil, errors.New("broker: a candidate policy beside a policy of another namespace has to list its own")
	}
	if clk == nil {
		clk = clock.Real()
	}
	in, err := newInputs(loader)
	if err != nil {
		return nil, err
	}
	c := newCurrent(loader, in, PrepareEvery, clk)
	if err := c.lock(ctx); err != nil {
		return nil, err
	}
	c.stage()
	c.unlock()
	if loader.Beside != nil {
		err = c.prepareBeside(ctx)
	} else {
		err = c.load(ctx)
	}
	if err != nil {
		return nil, err
	}
	if _, _, held := c.PreparedCandidate(); !held {
		return nil, fmt.Errorf("%w: its first load listed the secret store from a held answer, which validates nothing", policyrev.ErrIncomplete)
	}
	return c, nil
}

// candidateLook is how often a held candidate looks at whether it must be prepared again. A look
// reads the identity of the committed head and lists no store.
const candidateLook = 5 * time.Second

// keepPrepared prepares the candidate again where what it was prepared from has changed
// (prepareAnew), until ctx ends. A try that fails leaves the candidate this process already holds in
// place and writes one line: the process goes on serving the committed policy, and an activation of
// a candidate whose validation has aged past policyrev.ValidationLimit is refused by the store
// rather than committed on stale evidence. One that finds the head already at the candidate's policy
// (errPreparedWon) replaces nothing: won switches the process to the candidate it holds, which ends
// ctx. One that must wait for the head (errCandidateWaits), or whose listing the store held
// (errHeldListing), replaces nothing either, and is no failure.
func (c *Current) keepPrepared(ctx context.Context, won func() error) {
	go func() {
		ticks := clock.NewTicker(c.clk, candidateLook, false)
		defer ticks.Stop()
		failing := false
		var tried time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks.C():
				ticks.Took()
				look, cancel := c.clk.WithTimeout(ctx, PrepareEvery)
				err := c.prepareAnew(look, &tried)
				cancel()
				if errors.Is(err, errPreparedWon) {
					err = won()
				}
				switch {
				case ctx.Err() != nil, errors.Is(err, errHeldListing), errors.Is(err, errCandidateWaits):
				case err != nil && !failing:
					slog.Warn(PrepareFailedAgainMessage, "error", err)
					failing = true
				case err == nil && failing:
					failing = false
				}
				ticks.Next()
			}
		}
	}()
}

// prepareAnew prepares the held candidate again where it must be: one beside the served policy, once
// the committed head has another revision or a later validation (prepareBeside), which lists
// nothing. One of a store of its own needs a listing of that store, which nothing else takes. It
// lists again only where the caller says an activation needs it (Loader.ListAgain), and no sooner
// than PrepareEvery after its last listing and its last try, tried. So a candidate that stays
// mounted costs no listing by that alone.
func (c *Current) prepareAnew(ctx context.Context, tried *time.Time) error {
	if c.loader.Beside != nil {
		return c.prepareBeside(ctx)
	}
	now := c.now()
	_, at, _ := c.PreparedCandidate()
	if now.Sub(at) < PrepareEvery || now.Sub(*tried) < PrepareEvery || c.loader.ListAgain == nil || !c.loader.ListAgain(ctx) {
		return nil
	}
	*tried = now
	return c.load(ctx)
}

// errCandidateWaits is a candidate beside the served policy that cannot be prepared from the
// committed head yet: no full load has validated its revision, or this process does not serve it
// yet. The candidate held stays, and an activation of it waits, since it read another head.
var errCandidateWaits = errors.New("the candidate waits for a validated head that this process serves")

// prepareBeside prepares the candidate from what the served policy observed of every source for the
// committed head (Loader.Beside), under the candidate's own profiles file and configuration. The
// head's digest covers those observations, and its full validation is a complete listing that found
// just them, so the candidate is as complete as a load of its own that began when that listing did:
// its Started is that validation's time, and an activation holds it to the same limit. Two processes
// prepare one snapshot from one head, unless a source that has to be described afresh changes between
// their reads: the activation then waits, and the head's next revision brings them together. Where
// neither the revision nor the validation has moved, there is nothing to do.
func (c *Current) prepareBeside(ctx context.Context) error {
	head, err := c.loader.Revisions.PolicyIdentity(ctx)
	if err != nil {
		return err
	}
	held := c.preparedIdentity.Load()
	served := c.loader.Beside.based.Load()
	switch {
	case held != nil && head.Exactly(held.candidate.ProfileGeneration, held.candidate.ProfileFileDigest, held.candidate.ConfigurationDigest):
		return errPreparedWon
	case head.Revision == 0 || head.ValidatedRevision != head.Revision:
		return fmt.Errorf("%w: no full load has validated revision %d", errCandidateWaits, head.Revision)
	case held != nil && held.candidate.Base == head.Revision && held.at.Equal(head.ValidatedAt):
		return nil
	case served == nil || served.Head.Revision != head.Revision || served.Head.SnapshotDigest != head.SnapshotDigest ||
		!head.Exactly(served.Head.ProfileGeneration, served.Head.ProfileFileDigest, served.Head.ConfigurationDigest):
		return fmt.Errorf("%w: revision %d is committed", errCandidateWaits, head.Revision)
	}
	reads, first, err := c.prepareFrom(ctx, served, head)
	if err != nil {
		return err
	}
	_ = c.readValues(ctx, func() error { return c.lock(context.WithoutCancel(ctx)) }, reads, first, nil, readCause{})
	return nil
}

// prepareFrom is prepareBeside from served, the served policy's own set at head. It asks the store
// nothing of a source, except where served never had to ask what the candidate's rules need: the key
// of a source an earlier rule refused, or the value's version of a type secret it did not serve. It
// describes that one source.
func (c *Current) prepareFrom(ctx context.Context, served *Set, head policyrev.Head) ([]valueRead, bool, error) {
	if err := c.lock(ctx); err != nil {
		return nil, false, err
	}
	defer c.unlock()
	if held := c.preparedIdentity.Load(); held != nil && held.candidate.Base == head.Revision {
		candidate := held.candidate
		candidate.Started = head.ValidatedAt
		return nil, false, c.prepare(ctx, candidate, head.ValidatedAt)
	}
	in := c.inputs.Load()
	loader := c.loaderOf(in)
	set := &Set{Secrets: map[string]Secret{}, Refused: map[string]Refusal{}, Pending: map[string]Pending{},
		versions: map[string]string{}, observed: make(map[string]*sourceMetadata, len(served.observed))}
	for _, id := range slices.Sorted(maps.Keys(served.observed)) {
		name, named := NameOfSlug(strings.TrimPrefix(id, in.configuration.Prefix))
		if !named {
			name = ""
		}
		observed, version := served.observed[id], served.versions[name]
		lk, err := loader.entryOf(ctx, id, observed, version)
		if err != nil && observed.OnKey == nil || lk.Served && lk.Secret.Type() != "" && version == "" {
			lk, err = loader.loadID(ctx, id, secretstore.ReadOptions{})
		}
		switch {
		case err != nil:
			return nil, false, err
		case lk.held:
			return nil, false, errHeldListing
		}
		merge(set, name, id, lk)
	}
	set = setOf(in.profiles, set)
	candidate, err := c.candidateOf(in, set, head.Revision, head.ValidatedAt, true)
	if err != nil {
		return nil, false, err
	}
	if err := c.prepare(ctx, candidate, head.ValidatedAt); err != nil {
		return nil, false, err
	}
	first := c.base == nil
	return c.install(in, set, map[string]time.Time{}, first), first, nil
}

// prepare makes candidate, the commit of the load base is about to hold, the one this Current holds
// ready, begun being when its listing began. A held candidate is what the process's row offers, so a
// listing that validates nothing replaces no part of it, and one of another snapshot replaces it only
// once no activation can count it (replacing). The caller holds mu.
func (c *Current) prepare(ctx context.Context, candidate policyrev.Candidate, begun time.Time) error {
	if held := c.preparedIdentity.Load(); held != nil && c.loader.Activation == nil {
		if !candidate.Full {
			return errHeldListing
		}
		if err := c.replacing(ctx, held.candidate, candidate); err != nil {
			return err
		}
	}
	c.prepared, c.preparedAt = candidate, begun
	if candidate.Full {
		c.preparedIdentity.Store(&preparedLoad{candidate: candidate, at: begun})
	}
	c.unoffered.Store(false)
	return nil
}

// preparedLoad is the candidate a Current holds ready and the moment its listing began. It is
// published as one immutable value at the end of each load that prepares one, so a fence inside
// a transaction reads it without the writer lock: a wait there would hold the head's share lock
// against the commit it is waiting for.
type preparedLoad struct {
	candidate policyrev.Candidate
	at        time.Time
}

// PreparedCandidate is the candidate this Current holds ready, the moment its listing began,
// and false where it holds none. It takes no lock. The caller passes the candidate to
// store.ActivatePolicy, which binds this very identity, and writes it into this process's
// replica row, which is the evidence an activation of it rests on.
func (c *Current) PreparedCandidate() (policyrev.Candidate, time.Time, bool) {
	held := c.preparedIdentity.Load()
	if held == nil {
		return policyrev.Candidate{}, time.Time{}, false
	}
	return held.candidate, held.at, true
}

// HoldCandidate gives a serving Current the candidate it holds ready and starts keeping it ready
// (keepPrepared), which ends with ctx or once this process begins to adopt the candidate. withdraw
// takes back what this process's replica row offers of the candidate (Activation.Withdraw), and
// returns nil only once no activation can count it any more and one that did has landed; each load
// of another snapshot runs it before it replaces the candidate (replacing). That holds only while
// the caller writes the row and reads what it offers (CandidateIdentity) under one mutex that
// withdraw takes too: a write that had read the offer could otherwise land after withdraw returned
// and put it back. withdraw is nil for a process that writes no row.
func (c *Current) HoldCandidate(ctx context.Context, candidate *Current, withdraw func(context.Context) error) {
	if candidate == nil {
		return
	}
	loads, stop := context.WithCancel(ctx)
	candidate.stopPreparing, candidate.withdraw = stop, withdraw
	c.candidate.Store(candidate)
	candidate.keepPrepared(loads, func() error { return c.FollowHead(ctx) })
}

// errPreparedWon is a load of a held candidate that found the committed head already at the
// candidate's policy: the process switches to the candidate it holds and does not replace it.
var errPreparedWon = errors.New("the committed head is already of the candidate policy this process holds")

// replacing takes back the offer of held, the candidate c holds, before a load of another snapshot,
// next, takes its place: an activation binds the snapshot the process's row offers, and after this
// load the process no longer holds that one. From here nothing offers held, so a write of the row
// cannot put it back, and once withdraw returns, an activation that counted it has landed. So the
// head is read after it: one of the candidate's profile generation, profile file and configuration
// is errPreparedWon. An error leaves held in place, offered again at the next write of the row.
// The caller holds mu.
func (c *Current) replacing(ctx context.Context, held, next policyrev.Candidate) error {
	if c.withdraw == nil || held.SnapshotDigest == next.SnapshotDigest {
		return nil
	}
	c.unoffered.Store(true)
	err := c.withdraw(ctx)
	head, headErr := c.loader.Revisions.PolicyIdentity(ctx)
	switch {
	case headErr == nil && head.Exactly(held.ProfileGeneration, held.ProfileFileDigest, held.ConfigurationDigest):
		err = errPreparedWon
	case err == nil:
		err = headErr
	}
	if err != nil {
		c.unoffered.Store(false)
	}
	return err
}

// offeredCandidate is PreparedCandidate for what the process may offer an activation, and false
// while a load is replacing it (replacing).
func (c *Current) offeredCandidate() (policyrev.Candidate, time.Time, bool) {
	if c.unoffered.Load() {
		return policyrev.Candidate{}, time.Time{}, false
	}
	return c.PreparedCandidate()
}

// FollowHead switches this process to the policy it holds prepared where the committed head has
// moved to it, for a caller that was told of an activation and is no operation that met it. Such a
// caller can have no deadline, and the switch holds the writer lock for its calls, so it is given
// one.
func (c *Current) FollowHead(ctx context.Context) error {
	ctx, cancel := c.clk.WithTimeout(ctx, PrepareEvery)
	defer cancel()
	_, err := c.adoptPrepared(ctx, c.Get())
	return err
}

// Prepared reports whether this process holds, prepared and published nowhere, a complete load of
// head's profile generation, profile file and configuration, of head's own snapshot or of another:
// SelectPrepared switches to either. It reads no store, takes no lock and spends no catch-up
// budget, because the fence that asks it holds a transaction with the head's share lock, and a
// wait for the writer lock there would hold that lock against the very commit it is waiting on.
func (c *Current) Prepared(head policyrev.Head) bool {
	candidate := c.candidate.Load()
	if candidate == nil {
		return false
	}
	prepared, _, held := candidate.PreparedCandidate()
	return held && head.Exactly(prepared.ProfileGeneration, prepared.ProfileFileDigest, prepared.ConfigurationDigest)
}

// publishesIdentity reports whether the set this process publishes is of head's profile
// generation, profile file and configuration. It takes no lock.
func (c *Current) publishesIdentity(head policyrev.Head) bool {
	live := c.Get().Head
	return head.Exactly(live.ProfileGeneration, live.ProfileFileDigest, live.ConfigurationDigest)
}

// SelectPrepared makes the policy this process holds prepared the live one, in place, once the
// committed head has moved to its profile generation, profile file and configuration. It answers
// true where this process publishes that policy when it returns, whether this call adopted it or
// another caller had, and false, changing nothing, where it holds nothing of head. It lists no
// store and spends no catch-up budget (OneCatchUp) in either case it adopts:
//
//   - head is of the snapshot the candidate loaded: the candidate's set is published at head, and
//     no store is read. That is safe because the snapshot digest covers every source the candidate
//     listed and the inputs it listed them under, so its set is the one head certifies.
//   - head is of another snapshot, a peer having committed a later revision of that generation
//     first: this process takes each source that revision observed otherwise than the candidate did
//     as the head recorded it, and publishes the set they make (publishPreparedAt).
//
// The candidate's inputs, decoded values and reread anchors become this process's own with the set
// it publishes. A read or commit that fails answers its error and leaves this process's inputs,
// values, anchors and set as they were, so it never publishes a set of one generation under the
// inputs of another, and it still holds the candidate, though no longer refreshed, for the next
// caller to adopt.
//
// It waits for no load or reread this process runs under the inputs head has moved past: those hold
// the writer lock for their store calls and can commit nothing any more, so it ends them first
// (endPassed). Once the policy is published it reads the values that revision lists anew and records
// them only where the writer lock is free (lockNow), since its caller waits on it: a value it
// leaves unrecorded is read again at the next load. It waits for the store switchReads at most, and asks
// for that load at once where the store took longer. So neither a store that is down nor one that does
// not answer keeps an operation from the policy at the head, the end of somebody's access among them.
//
// The reload goes on at its own period after the switch, and renews the head's validation in time
// where the last reload was on time. Where that validation is a period old or older, a reload was
// late, or this switch ended it, so the switch asks for that load at once (validateAgain), which its
// caller does not wait for.
func (c *Current) SelectPrepared(ctx context.Context, head policyrev.Head) (bool, error) {
	if c.candidate.Load() == nil {
		return c.publishesIdentity(head), nil
	}
	c.endPassed(head)
	selected, reads, err := c.selectPrepared(ctx, head)
	if err != nil {
		return false, err
	}
	if len(reads) == 0 {
		return selected, nil
	}
	bounded, end := c.clk.WithTimeout(ctx, switchReads)
	defer end()
	_ = c.readValues(bounded, c.lockNow, reads, false, nil, readCause{})
	if bounded.Err() != nil && ctx.Err() == nil {
		c.unsettled.Store(true)
		select {
		case c.revalidate <- struct{}{}:
		default:
		}
	}
	return selected, nil
}

// switchReads is how long an operation that switched this process waits for the values the policy it
// switched to lists anew.
const switchReads = 2 * time.Second

// endPassed ends the loads and rereads this process runs under its own inputs, where head, a
// committed head, is of the policy it holds prepared and not of those inputs. No later head can be
// of them again, since a head's generation only rises, so they stay ended where the switch itself
// then fails. inputs is read before the candidate, so a switch another caller finishes between the
// two reads leaves the inputs it published alone.
func (c *Current) endPassed(head policyrev.Head) {
	in := c.inputs.Load()
	if c.Prepared(head) && !in.of(head) {
		in.pass()
	}
}

// endPassedAtHead is endPassed for the committed head as it is now, for a request about to wait on
// the writer lock for a load or reread of its own. It reads nothing where this process holds no
// candidate. A head it cannot read ends nothing: the caller reads the head again under the lock.
func (c *Current) endPassedAtHead(ctx context.Context) {
	if c.candidate.Load() == nil {
		return
	}
	if head, err := c.CommittedHead(ctx); err == nil {
		c.endPassed(head)
	}
}

// selectPrepared is SelectPrepared up to its value reads, under the writer lock.
func (c *Current) selectPrepared(ctx context.Context, head policyrev.Head) (bool, []valueRead, error) {
	if err := c.lock(ctx); err != nil {
		return false, nil, err
	}
	defer c.unlock()
	return c.selectPreparedUnlocked(ctx, head)
}

// selectPreparedUnlocked is selectPrepared for a caller that holds the writer lock. It takes the
// candidate's writer lock inside it; the candidate never takes this process's.
func (c *Current) selectPreparedUnlocked(ctx context.Context, head policyrev.Head) (bool, []valueRead, error) {
	if c.publishesIdentity(head) {
		return true, nil, nil
	}
	if c.Staged() || !c.Prepared(head) {
		return false, nil, nil
	}
	if c.older(head) {
		return false, nil, fmt.Errorf("%w: the committed head, revision %d, is older than revision %d, which this process has published",
			policyrev.ErrHeadMoved, head.Revision, c.base.Head.Revision)
	}
	candidate := c.candidate.Load()
	// A load of the candidate holds its lock for a whole listing, so it is ended before the wait.
	candidate.stopPreparing()
	if err := candidate.lock(ctx); err != nil {
		return false, nil, err
	}
	defer candidate.unlock()
	in := candidate.inputs.Load()
	// The states are copied because a load of the candidate that listed before it ended still
	// records its value reads in the candidate's own, under the candidate's lock alone.
	values := make(map[string]*valueState, len(candidate.values))
	for name, state := range candidate.values {
		held := *state
		values[name] = &held
	}
	base := candidate.base
	if candidate.loader.Beside == c {
		base = c.withOwnValues(base, values)
	}
	// The candidate saw no reread of this process, so this process's anchors are kept beside its.
	recent := maps.Clone(candidate.recent)
	for name, at := range c.recent {
		if at.After(recent[name]) {
			recent[name] = at
		}
	}
	was, now := c.switched.Load(), c.now()
	c.switched.Store(&now)
	var reads []valueRead
	if candidate.holds(head) {
		set := *base
		set.Head = head
		c.values = values
		// A value the candidate has not decoded is read by the load this switch asks for (settled).
		c.install(in, &set, recent, false)
	} else {
		ownValues, ownRecent := c.values, c.recent
		c.values, c.recent = values, recent
		published, changed, err := c.publishPreparedAt(ctx, in, base)
		if err != nil || !published {
			c.values, c.recent = ownValues, ownRecent
			c.switched.Store(was)
			return false, nil, err
		}
		reads = changed
	}
	// The candidate goes only once its policy is published, so a reader that takes no lock finds
	// one or the other.
	c.candidate.Store(nil)
	candidate.preparedIdentity.Store(nil)
	live := c.base.Head
	slog.Info(CandidateAdoptedMessage, "revision", live.Revision, "generation", live.ProfileGeneration,
		"profile_file", live.ProfileFileDigest, "configuration", live.ConfigurationDigest, "snapshot", live.SnapshotDigest)
	settled := c.settled(reads)
	if !settled {
		c.unsettled.Store(true)
	}
	if !settled || c.agedBeforeSwitch(live, c.every) {
		select {
		case c.revalidate <- struct{}{}:
		default:
		}
	}
	return true, reads, nil
}

// withOwnValues is base, of a candidate prepared beside this process, with what this process has read
// since of the value of each type secret that both policies serve under one type: the value's version,
// in the answer, and its state, in values. A new value moves no revision, so the candidate holds the
// value it was prepared from until a load prepares it again, and a value its owner corrected in between
// would be refused from the switch on. The caller holds both writer locks.
func (c *Current) withOwnValues(base *Set, values map[string]*valueState) *Set {
	set := *base
	set.versions = maps.Clone(base.versions)
	for name, state := range values {
		own, held := c.values[name]
		if !held || own.listed.secretType != state.listed.secretType {
			continue
		}
		read := *own
		values[name], set.versions[name] = &read, c.base.versions[name]
	}
	return &set
}

// SwitchedSince reports whether this process switched to the policy it held prepared after at. A
// validation of the head from before that switch is the one the activation stamped, of the
// candidate's own load, and no load has renewed it since.
func (c *Current) SwitchedSince(at time.Time) bool {
	switched := c.switched.Load()
	return switched != nil && switched.After(at)
}

// agedBeforeSwitch reports whether head's full validation is limit old or older and from before
// this process switched to head's policy (SwitchedSince). The caller holds mu.
func (c *Current) agedBeforeSwitch(head policyrev.Head, limit time.Duration) bool {
	return c.now().Sub(head.ValidatedAt) >= limit && c.SwitchedSince(head.ValidatedAt)
}

// preparedCommits bounds how often publishPreparedAt starts again from a head that moved under it.
const preparedCommits = 3

// publishPreparedAt publishes prepared, the complete load the candidate of in holds, brought to the
// committed head, which is of in and of a later snapshot. The head records every source as it
// observed it, so only those prepared observed otherwise can differ from it, and those it takes from
// that record, asking the store nothing (recordedAt): the set they make is the one the head certifies.
//
// Only where the record does not make the head's own snapshot, as one an image wrote that counts a source
// otherwise, does it describe them (redescribe), and it lists nothing then either. That set is committed
// as the next revision, as a reread commits one (reread); a head another process moves meanwhile is
// started from again.
//
// It is no full load, so its commit validates nothing and the published head keeps the validation the
// committed one has: an approval or a release takes the catch-up load that validates it. It answers
// false, publishing nothing, for a head that is not of in. The caller holds mu.
func (c *Current) publishPreparedAt(ctx context.Context, in *inputs, prepared *Set) (bool, []valueRead, error) {
	loader := c.loaderOf(in)
	for attempt := 1; ; attempt++ {
		// The caller's head can come from a fence, which reads no snapshot.
		head, err := c.loader.Revisions.PolicyHead(ctx)
		if err != nil {
			return false, nil, err
		}
		if head.Revision == 0 || !in.of(head) {
			return false, nil, nil
		}
		previous, err := sourcesIn(head)
		if err != nil {
			return false, nil, err
		}
		describes := map[string]string{}
		differing(in, prepared, previous, describes)
		if set, recent, made := c.recordedAt(ctx, in, loader, head, prepared, previous, describes); made {
			return true, c.install(in, set, recent, false), nil
		}
		merged, recent := copyOf(prepared), maps.Clone(c.recent)
		if err := c.redescribe(ctx, loader, merged, prepared, previous, describes, true, false, recent); err != nil {
			return false, nil, err
		}
		set := setOf(in.profiles, merged)
		candidate, err := revisionCandidate(in, set)
		if err != nil {
			return false, nil, err
		}
		if candidate.SnapshotDigest != head.SnapshotDigest {
			candidate.Base = head.Revision
			head, err = c.loader.Revisions.CommitPolicyRevision(ctx, candidate)
			if errors.Is(err, policyrev.ErrHeadMoved) && attempt < preparedCommits {
				continue
			}
			if err != nil {
				return false, nil, err
			}
		}
		head.Snapshot = nil
		set.Head = head
		return true, c.install(in, set, recent, false), nil
	}
}

// recordedAt is prepared at head, with each source of describes as head recorded it (previous), and the
// reread anchors that leaves; and false where they do not make the very snapshot head certifies. It asks
// the store nothing (Loader.entryOf). The head records no value's version. A type secret keeps the
// version the candidate listed while its source is the same one, so its value is served on, and a value
// that changed with it is read at the next load, as one that changed alone is. A source made anew has no
// version, so its value is read. The caller holds mu.
func (c *Current) recordedAt(ctx context.Context, in *inputs, loader Loader, head policyrev.Head, prepared *Set, previous map[string]*sourceMetadata, describes map[string]string) (*Set, map[string]time.Time, bool) {
	merged, recent := copyOf(prepared), maps.Clone(c.recent)
	for _, id := range slices.Sorted(maps.Keys(describes)) {
		name, version := describes[id], ""
		if was, now := prepared.observed[id], previous[id]; was != nil && now != nil && was.Source == now.Source && was.Created.Equal(now.Created) {
			version = prepared.versions[name]
		}
		lk, err := loader.entryOf(ctx, id, previous[id], version)
		if err != nil {
			return nil, nil, false
		}
		merge(merged, name, id, lk)
		if name != "" && !answers(prepared, name, id, lk) {
			recent[name] = c.now()
		}
	}
	set := setOf(in.profiles, merged)
	candidate, err := revisionCandidate(in, set)
	if err != nil || candidate.SnapshotDigest != head.SnapshotDigest {
		return nil, nil, false
	}
	head.Snapshot = nil
	set.Head = head
	return set, recent, true
}

// copyOf is set with maps of its own, for merge to write.
func copyOf(set *Set) *Set {
	merged := *set
	merged.Secrets, merged.Refused, merged.Pending = maps.Clone(set.Secrets), maps.Clone(set.Refused), maps.Clone(set.Pending)
	merged.versions, merged.observed = maps.Clone(set.versions), maps.Clone(set.observed)
	return &merged
}

// adoptPrepared switches this process to the policy it holds prepared where the committed head is
// of it (SelectPrepared), for a load or a reread that no transaction runs under. It answers whether
// this process now publishes a policy of another generation, profile file or configuration than
// before, the set its caller worked under, so a caller another one adopted ahead of runs again too.
// A process that holds no candidate reads nothing here.
func (c *Current) adoptPrepared(ctx context.Context, before *Set) (bool, error) {
	if c.candidate.Load() != nil {
		head, err := c.CommittedHead(ctx)
		if err != nil {
			return false, err
		}
		if c.Prepared(head) {
			return c.SelectPrepared(ctx, head)
		}
	}
	return before.Head.Revision != 0 && !c.publishesIdentity(before.Head), nil
}

// AtHeadGeneration is the set an operation that writes nothing under the policy head's lock decides
// under. It reads the committed head once without a lock, so an activation that commits after that
// read does not stop the operation. When the live set matches the head's generation, profile file
// and configuration, the operation uses it. Otherwise the process publishes a prepared set for
// that head if it holds one (SelectPrepared) and checks the resulting live set again. A head the
// process still does not reach or could not read is ErrPolicyStale.
//
// It compares no revision, so the set can be behind a later revision of the same generation until
// this process rereads: a caller holds what that leaves open by other checks, or takes
// AtHeadRevision. It never loads, which is why the proxy can ask it for each call it carries.
// A context from PinHeadGeneration returns its pinned set for the same Current.
func (c *Current) AtHeadGeneration(ctx context.Context) (*Set, error) {
	if pinned, ok := ctx.Value(headGenerationKey{}).(headGeneration); ok && pinned.current == c {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return pinned.set, nil
	}
	set, _, err := c.atHeadGeneration(ctx)
	return set, err
}

type headGenerationKey struct{}

type headGeneration struct {
	current *Current
	set     *Set
}

// PinHeadGeneration captures a freshly checked set for one decision and its nested reads.
// The caller checks HoldsGeneration before using that decision.
func (c *Current) PinHeadGeneration(ctx context.Context) (context.Context, *Set, error) {
	set, _, err := c.atHeadGeneration(ctx)
	if err != nil {
		return ctx, nil, err
	}
	return context.WithValue(ctx, headGenerationKey{}, headGeneration{c, set}), set, nil
}

// readHead is CommittedHead for a check that decides by it: a head that could not be read is
// ErrPolicyStale, since a check that did not run is no pass, and a ctx that ended answers its own
// error, which says nothing of the policy.
func (c *Current) readHead(ctx context.Context) (policyrev.Head, error) {
	head, err := c.CommittedHead(ctx)
	switch {
	case err == nil:
		return head, nil
	case ctx.Err() != nil:
		return policyrev.Head{}, ctx.Err()
	}
	return policyrev.Head{}, fmt.Errorf("%w: the committed policy head could not be read: %w", ErrPolicyStale, err)
}

// HoldsGeneration reports whether the committed head still matches decided, the head of the set
// AtHeadGeneration answered. An operation asks it after its slow steps, immediately before the
// effect it decided on, and decides again where the answer is false. It reads the head once, under
// no lock, so an activation that commits after that read is not seen.
func (c *Current) HoldsGeneration(ctx context.Context, decided policyrev.Head) (bool, error) {
	head, err := c.readHead(ctx)
	return err == nil && c.matchesGeneration(head, decided), err
}

// HoldsRevision is HoldsGeneration for an operation that decided under AtHeadRevision: the
// committed head must be of decided's revision too.
func (c *Current) HoldsRevision(ctx context.Context, decided policyrev.Head) (bool, error) {
	head, err := c.readHead(ctx)
	return err == nil && head.Revision == decided.Revision && c.matchesGeneration(head, decided), err
}

func (c *Current) matchesGeneration(head, decided policyrev.Head) bool {
	if c.loader.Revisions == nil {
		return head.Admits(decided.ProfileGeneration, decided.ProfileFileDigest, decided.ConfigurationDigest)
	}
	return head.Exactly(decided.ProfileGeneration, decided.ProfileFileDigest, decided.ConfigurationDigest)
}

// atHeadGeneration is AtHeadGeneration, with the head it read.
func (c *Current) atHeadGeneration(ctx context.Context) (*Set, policyrev.Head, error) {
	set := c.Get()
	head, err := c.readHead(ctx)
	if err != nil {
		return nil, policyrev.Head{}, err
	}
	if c.matchesGeneration(head, set.Head) {
		return set, head, nil
	}
	if c.Prepared(head) {
		if _, err := c.SelectPrepared(ctx, head); err != nil {
			if ctx.Err() != nil {
				return nil, policyrev.Head{}, ctx.Err()
			}
			return nil, policyrev.Head{}, fmt.Errorf("%w: publishing the policy this process holds prepared: %w", ErrPolicyStale, err)
		}
	}
	if set = c.Get(); c.matchesGeneration(head, set.Head) {
		return set, head, nil
	}
	return nil, policyrev.Head{}, fmt.Errorf("%w: the committed head is profile generation %d (file %s, configuration %s), which this process, at generation %d (file %s, configuration %s), cannot reach",
		ErrPolicyStale, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest,
		set.Head.ProfileGeneration, set.Head.ProfileFileDigest, set.Head.ConfigurationDigest)
}

// AtHeadRevision is AtHeadGeneration for an operation that must decide under the committed revision
// itself, one whose decision no later check repeats. Where the set is behind the head's revision
// and this process already publishes it (PublishesHead), the answer is the published set, with no
// load; otherwise it takes the operation's one catch-up load (CatchUp, OneCatchUp) and captures
// again. A set still behind after that, and a budget ctx has already spent, are ErrPolicyStale,
// unless this process switched policy meanwhile: then it starts again under that one
// (AcrossSwitches).
func (c *Current) AtHeadRevision(ctx context.Context) (*Set, error) {
	ctx = OneCatchUp(ctx)
	var set *Set
	err := c.AcrossSwitches(func() (err error) {
		set, err = c.atHeadRevision(ctx)
		return err
	})
	return set, err
}

// atHeadRevision is one try of AtHeadRevision.
func (c *Current) atHeadRevision(ctx context.Context) (*Set, error) {
	set, head, err := c.atHeadGeneration(ctx)
	if err != nil || set.Head.Revision == head.Revision {
		return set, err
	}
	if published, err := c.PublishesHead(ctx); err == nil && published {
		return c.Get(), nil
	}
	if err := c.CatchUp(ctx); err != nil {
		return nil, err
	}
	if set, head, err = c.atHeadGeneration(ctx); err != nil {
		return nil, err
	}
	if set.Head.Revision != head.Revision {
		return nil, fmt.Errorf("%w: after this process caught up to policy revision %d, the committed head had moved to revision %d", ErrPolicyStale, set.Head.Revision, head.Revision)
	}
	return set, nil
}

// AcrossSwitches runs try, one whole try of an operation that commits and sends nothing where it
// answers ErrPolicyStale, and runs it again each time it answers that and this process switched
// policy while it ran: what stopped that try belongs to a policy this process no longer serves.
// Each run again needs an activation, so it ends.
func (c *Current) AcrossSwitches(try func() error) error {
	for {
		before := c.Get()
		if err := try(); !errors.Is(err, ErrPolicyStale) || c.Get().SharesInputs(before) {
			return err
		}
	}
}

// triesPerPolicy bounds how often one operation is decided under one policy (Tries).
const triesPerPolicy = 3

// Tries counts the decisions of one operation that is decided again where its effect found that
// the committed policy had moved past the set it was decided under. A decision an activation
// overtook counts for nothing: the count starts again under each policy this process switches to,
// and an activation is a request, so it ends.
type Tries struct {
	under *Set
	made  int
}

// Under reports whether the operation may be decided under set, the one just captured, and counts
// that decision.
func (t *Tries) Under(set *Set) bool {
	if set == nil || t.under == nil || !set.SharesInputs(t.under) {
		t.made = 0
	}
	t.under = set
	t.made++
	return t.made <= triesPerPolicy
}

// CandidateRequest is the candidate this process holds, for store.ActivatePolicy, where request
// names it: ErrNoCandidate where this process holds none, and policyrev.ErrActivationRequest where
// request names another.
func (c *Current) CandidateRequest(request policyrev.ActivationRequest) (policyrev.Candidate, error) {
	candidate := c.candidate.Load()
	if candidate == nil {
		return policyrev.Candidate{}, ErrNoCandidate
	}
	prepared, _, held := candidate.offeredCandidate()
	if !held {
		return policyrev.Candidate{}, ErrNoCandidate
	}
	if !request.Names(prepared) {
		return policyrev.Candidate{}, fmt.Errorf("%w: it names generation %s (file %s, configuration %s); this process prepared generation %d (file %s, configuration %s)",
			policyrev.ErrActivationRequest, request.ProfileGeneration, request.ProfileFileDigest, request.ConfigurationDigest,
			prepared.ProfileGeneration, prepared.ProfileFileDigest, prepared.ConfigurationDigest)
	}
	return prepared, nil
}

// CandidateIdentity is the identity of the candidate this process holds, for its replica row:
// the generation, profile file, configuration and snapshot of the load it holds ready, with the
// moment that listing began, and false where it holds none. The row is the evidence an
// activation binds, so it carries the candidate's own identity and never the process's inputs.
func (c *Current) CandidateIdentity() (policyrev.Candidate, time.Time, bool) {
	candidate := c.candidate.Load()
	if candidate == nil {
		return policyrev.Candidate{}, time.Time{}, false
	}
	return candidate.offeredCandidate()
}
