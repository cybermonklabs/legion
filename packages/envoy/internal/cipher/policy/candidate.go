package policy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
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
	if loader.Policies != nil && loader.Converted == nil {
		return nil, ErrConversionRecordUnwired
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
// (errHeldListing), replaces nothing either, and is no failure. One whose conversion no longer shows
// what it must (errConversionFails) takes the offer of the candidate back as well (takeBack), so no
// activation counts what an earlier comparison showed.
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
				if errors.Is(err, errConversionFails) && ctx.Err() == nil {
					err = c.takeBack(ctx, err)
				}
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

// takeBack takes back what this process's row offers of the candidate it holds, whose conversion failed
// with why, until a load prepares it again. The process keeps the candidate, since an activation that
// counted the offer may have landed: that is errPreparedWon, and every other answer is why, with the
// error of a withdrawal that failed.
func (c *Current) takeBack(ctx context.Context, why error) error {
	bounded, cancel := c.clk.WithTimeout(ctx, PrepareEvery)
	defer cancel()
	if err := c.lock(bounded); err != nil {
		return errors.Join(why, err)
	}
	defer c.unlock()
	c.unoffered.Store(true)
	if c.withdraw == nil {
		return why
	}
	err := c.withdraw(bounded)
	held := c.preparedIdentity.Load()
	if head, headErr := c.loader.Revisions.PolicyIdentity(bounded); headErr == nil && held != nil &&
		head.Exactly(held.candidate.ProfileGeneration, held.candidate.ProfileFileDigest, held.candidate.ConfigurationDigest) {
		return errPreparedWon
	}
	return errors.Join(why, err)
}

// prepareAnew prepares the held candidate again where it must be: one beside the served policy, once
// the committed head has another revision or a later validation (prepareBeside), which lists
// nothing. One of a store of its own needs a listing of that store, which nothing else takes. It
// lists again only where the caller says an activation needs it (Loader.ListAgain), or where this
// process took back its offer of the candidate (takeBack), which no activation can then ask for, and
// no sooner than PrepareEvery after its last listing and its last try, tried. So a candidate that
// stays mounted and offered costs no listing by that alone.
func (c *Current) prepareAnew(ctx context.Context, tried *time.Time) error {
	if c.loader.Beside != nil {
		return c.prepareBeside(ctx)
	}
	now := c.now()
	_, at, _ := c.PreparedCandidate()
	if now.Sub(at) < PrepareEvery || now.Sub(*tried) < PrepareEvery {
		return nil
	}
	if !c.unoffered.Load() && (c.loader.ListAgain == nil || !c.loader.ListAgain(ctx)) {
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
	_ = c.readValues(ctx, func() error { return c.lock(context.WithoutCancel(ctx)) }, reads, first)
	return nil
}

// prepareFrom is prepareBeside from served, the served policy's own set at head. It asks the store
// nothing of a source, except where served never had to ask what the candidate's rules need: the key
// of a source an earlier rule refused, or the value's version of a type secret it did not serve. It
// describes that one source. A candidate that converts makes its comparison again whenever the head has
// a newer validation, though the revision is the same one, so the comparison is never older than the
// validation an activation is held to.
func (c *Current) prepareFrom(ctx context.Context, served *Set, head policyrev.Head) ([]valueRead, bool, error) {
	if err := c.lock(ctx); err != nil {
		return nil, false, err
	}
	defer c.unlock()
	if held := c.preparedIdentity.Load(); held != nil && held.candidate.Base == head.Revision && held.candidate.Conversion == nil {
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
	set.groups = c.loader.Groups
	in, candidate, err := c.candidateOver(ctx, in, set, head, head.ValidatedAt, true)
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
// is errPreparedWon. An error leaves held in place, offered again at the next write of the row where it
// was offered before.
// The caller holds mu.
func (c *Current) replacing(ctx context.Context, held, next policyrev.Candidate) error {
	if c.withdraw == nil || held.SnapshotDigest == next.SnapshotDigest {
		return nil
	}
	was := c.unoffered.Swap(true)
	err := c.withdraw(ctx)
	head, headErr := c.loader.Revisions.PolicyIdentity(ctx)
	switch {
	case headErr == nil && head.Exactly(held.ProfileGeneration, held.ProfileFileDigest, held.ConfigurationDigest):
		err = errPreparedWon
	case err == nil:
		err = headErr
	}
	if err != nil {
		// An offer taken back before (takeBack) stays so.
		c.unoffered.Store(was)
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
// store and spends no catch-up budget (OneCatchUp) in any case it adopts:
//
//   - head is of the snapshot the candidate loaded: the candidate's set is published at head, and
//     no store is read. That is safe because the snapshot digest covers every source the candidate
//     listed and the inputs it listed them under, so its set is the one head certifies.
//   - head is of another snapshot, a peer having committed a later revision of that generation
//     first: this process takes each source that revision observed otherwise than the candidate did
//     as the head recorded it, and publishes the set they make (publishPreparedAt).
//   - that record does not make head's snapshot here: the candidate's set is published at the revision
//     the activation committed, which bound that very set, and the reload brings this process to head
//     (Reached).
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
	c.readPublished(ctx, reads)
	return selected, nil
}

// readPublished reads the values that a set this process has just published for an operation lists
// anew (SelectPrepared, adoptRecorded). It waits for the store switchReads at most and records them only
// where the writer lock is free. What it leaves unread a load reads at once (readValues).
func (c *Current) readPublished(ctx context.Context, reads []valueRead) {
	if len(reads) == 0 {
		return
	}
	bounded, end := c.clk.WithTimeout(ctx, switchReads)
	defer end()
	_ = c.readValues(bounded, c.lockNow, reads, false)
}

// loadSoon asks the reload for a full load at once, for a head this process adopted and left with a value
// unread (unlock, readValues). validateAgain makes it.
func (c *Current) loadSoon() {
	c.unsettled.Store(true)
	c.askReload()
}

// switchReads is how long an operation that switched this process, or brought it to a later revision,
// waits for the values that policy lists anew.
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
	selected, err := c.selectPreparedUnlocked(ctx, head)
	if err != nil {
		return false, nil, err
	}
	return selected, c.takeOwed(), nil
}

// selectPreparedUnlocked is selectPrepared for a caller that holds the writer lock, which takes the value
// reads the switch owes (takeOwed). It takes the candidate's writer lock inside it; the candidate never
// takes this process's.
func (c *Current) selectPreparedUnlocked(ctx context.Context, head policyrev.Head) (bool, error) {
	if c.publishesIdentity(head) {
		return true, nil
	}
	if c.Staged() || !c.Prepared(head) {
		return false, nil
	}
	if c.older(head) {
		return false, fmt.Errorf("%w: the committed head, revision %d, is older than revision %d, which this process has published",
			policyrev.ErrHeadMoved, head.Revision, c.base.Head.Revision)
	}
	candidate := c.candidate.Load()
	// A load of the candidate holds its lock for a whole listing, so it is ended before the wait.
	candidate.stopPreparing()
	if err := candidate.lock(ctx); err != nil {
		return false, err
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
	if candidate.holds(head) {
		set, err := c.stamped(base, head)
		if err != nil {
			c.switched.Store(was)
			return false, err
		}
		c.values = values
		// A value the candidate has not decoded is read by the load this switch asks for (settled).
		c.install(in, set, recent, false)
	} else {
		ownValues, ownRecent := c.values, c.recent
		c.values, c.recent = values, recent
		bound := candidate.preparedIdentity.Load().candidate
		published, err := c.publishPreparedAt(ctx, in, base, &bound)
		if err != nil || !published {
			c.values, c.recent = ownValues, ownRecent
			c.switched.Store(was)
			return false, err
		}
	}
	// The candidate goes only once its policy is published, so a reader that takes no lock finds
	// one or the other.
	c.candidate.Store(nil)
	candidate.preparedIdentity.Store(nil)
	live := c.base.Head
	slog.Info(CandidateAdoptedMessage, "revision", live.Revision, "generation", live.ProfileGeneration,
		"profile_file", live.ProfileFileDigest, "configuration", live.ConfigurationDigest, "snapshot", live.SnapshotDigest)
	settled := c.settled(c.owed)
	if !settled {
		c.unsettled.Store(true)
	}
	if !settled || c.agedBeforeSwitch(live, c.every) || c.owes(c.base) {
		c.askReload()
	}
	return true, nil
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
// this process switched to head's policy (SwitchedSince).
func (c *Current) agedBeforeSwitch(head policyrev.Head, limit time.Duration) bool {
	return c.now().Sub(head.ValidatedAt) >= limit && c.SwitchedSince(head.ValidatedAt)
}

// preparedCommits bounds how often publishPreparedAt starts again from a head that moved under it.
const preparedCommits = 3

// publishPreparedAt publishes prepared, a complete load under in, brought to the committed head, which
// is of in and of a later snapshot. The head records every source as it observed it, so only those
// prepared observed otherwise can differ from it, and those it takes from that record, asking the store
// nothing (recordedAt): the set they make is the one the head certifies.
//
// Where the record does not make the head's own snapshot, as one an image wrote that counts a source
// otherwise, a switch publishes prepared as it is, at the revision its activation committed
// (activatedAs), and asks the store nothing either: this process then owes the head (owe), which the
// reload brings it to. bound is the candidate that prepared is the set of, and nil for the reload's own
// call. That call, and the switch of a process whose candidate no activation bound, describe the sources
// that differ (redescribe), and list nothing. That set is committed as the next revision, as a reread
// commits one (reread); a head another process moves meanwhile is started from again.
//
// The policy rows are the head's own, read at its revision: an owner's change can have followed the
// activation before this process switched. Whether the deployment has converted is prepared's, since
// only an activation converts and the head's configuration digest is the one prepared was made under.
//
// It is no full load, so its commit validates nothing and the published head keeps the validation the
// committed one has: an approval or a release takes the catch-up load that validates it. It answers
// false, publishing nothing, for a head that is not of in. The value reads the set calls for are then owed
// (Current.owed). The caller holds mu.
func (c *Current) publishPreparedAt(ctx context.Context, in *inputs, prepared *Set, bound *policyrev.Candidate) (bool, error) {
	loader := c.loaderOf(in)
	for attempt := 1; ; attempt++ {
		// The caller's head can come from a fence, which reads no snapshot.
		head, err := c.loader.Revisions.PolicyHead(ctx)
		if err != nil {
			return false, fmt.Errorf("%w: %w", ErrHeadUnread, err)
		}
		if head.Revision == 0 || !in.of(head) {
			return false, nil
		}
		policies, err := c.rowsAt(ctx, head.Revision)
		if err != nil {
			return false, err
		}
		previous, err := sourcesIn(head)
		if err != nil {
			return false, err
		}
		describes := map[string]string{}
		differing(in, prepared, previous, describes)
		if set, recent, made := c.recordedAt(ctx, in, loader, head, prepared, policies, previous, describes); made {
			c.owed = c.install(in, set, recent, false)
			return true, nil
		}
		if bound != nil {
			activated, found, err := c.activatedAs(ctx, *bound)
			if err != nil {
				return false, err
			}
			if found {
				set, err := c.stamped(prepared, activated)
				if err != nil {
					return false, err
				}
				c.owe(head.Revision)
				c.owed = c.install(in, set, c.recent, false)
				return true, nil
			}
		}
		merged, recent := copyOf(prepared), maps.Clone(c.recent)
		merged.policies = policies
		stage, asked := c.asks(ctx, head.Revision)
		err = asked(c.redescribe(stage, loader, merged, prepared, previous, describes, true, false, recent))
		if errors.Is(err, errOutrun) && attempt < preparedCommits {
			continue
		}
		if err != nil {
			return false, err
		}
		set := setOf(in.profiles, merged)
		candidate, _, err := revisionCandidate(in, set)
		if err != nil {
			return false, err
		}
		if candidate.SnapshotDigest != head.SnapshotDigest {
			candidate.Base = head.Revision
			head, err = c.loader.Revisions.CommitPolicyRevision(ctx, candidate)
			if errors.Is(err, policyrev.ErrHeadMoved) && attempt < preparedCommits {
				continue
			}
			if err != nil {
				return false, err
			}
		}
		head.Snapshot = nil
		if set, err = c.stamped(set, head); err != nil {
			return false, err
		}
		c.owed = c.install(in, set, recent, false)
		return true, nil
	}
}

// rowsAt is the policy store's rows at revision, nil for a process with no policy source. A read that
// failed is ErrHeadUnread, and rows this build cannot use leave the process behind the head. So does a
// store that records a conversion this build does not know, whose record is read before the rows, as a
// load reads it (cedarFor).
func (c *Current) rowsAt(ctx context.Context, revision int64) (CredentialPolicies, error) {
	if c.loader.Policies == nil {
		return nil, nil
	}
	switch _, err := c.recordedConversion(ctx); {
	case errors.Is(err, ErrConversionUnknown):
		return nil, fmt.Errorf("%w: %w", ErrPolicyStale, err)
	case err != nil:
		return nil, err
	}
	policies, err := c.loader.Policies.At(ctx, revision)
	if err != nil && !errors.Is(err, ErrHeadUnread) {
		err = fmt.Errorf("%w: its policy rows: %w", ErrPolicyStale, err)
	}
	return policies, err
}

// activatedAs is the head that the activation of bound's generation committed, with bound's own
// validation, and false where that activation bound another snapshot, as for a process that it did not
// count, or left no receipt. The committed head's validation says nothing of this revision. A receipt that
// could not be read is ErrHeadUnread.
func (c *Current) activatedAs(ctx context.Context, bound policyrev.Candidate) (policyrev.Head, bool, error) {
	activated, found, err := c.loader.Revisions.ActivatedRevision(ctx, bound.ProfileGeneration)
	if err != nil {
		return policyrev.Head{}, false, fmt.Errorf("%w: the receipt of its activation: %w", ErrHeadUnread, err)
	}
	if !found || activated.SnapshotDigest != bound.SnapshotDigest || c.older(activated) ||
		!activated.Exactly(bound.ProfileGeneration, bound.ProfileFileDigest, bound.ConfigurationDigest) {
		return policyrev.Head{}, false, nil
	}
	activated.ValidatedRevision, activated.ValidatedAt = activated.Revision, bound.Started
	return activated, true, nil
}

// headTry is one try to bring this process to the head it owes, which the reload makes for every caller
// that waits for that head. done is closed once it has ended, with err its failure.
type headTry struct {
	once sync.Once
	done chan struct{}
	err  error
}

func newHeadTry() *headTry { return &headTry{done: make(chan struct{})} }

func (t *headTry) end(err error) {
	t.once.Do(func() {
		t.err = err
		close(t.done)
	})
}

func (t *headTry) ended() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// owe records that this process is about to publish an older revision than revision, the head its switch
// met. It runs before that publication, so a reader of the published set always finds what it owes.
func (c *Current) owe(revision int64) {
	if last := c.lastTry.Swap(newHeadTry()); last != nil {
		last.end(errPassed)
	}
	c.owedHead.Store(revision)
}

// owes reports whether set is of an older revision than the head this process's switch met.
func (c *Current) owes(set *Set) bool { return set.Head.Revision < c.owedHead.Load() }

// Owes is owes for a set this process published.
func (c *Current) Owes(set *Set) bool { return c.owes(set) }

// SeekHead has the reload try again to bring this process to the head it owes, unless a try is under
// way, and reports whether it owes one. The switch, or the call that made a try, has asked the reload for
// it already, so a second ask would find that try over and load for nothing.
func (c *Current) SeekHead() bool {
	if !c.owes(c.Get()) {
		return false
	}
	if last := c.lastTry.Load(); last.ended() && c.lastTry.CompareAndSwap(last, newHeadTry()) {
		c.askReload()
	}
	return true
}

// Reached is the set this process publishes, once it owes no head: for an operation that gives access or
// refuses it, neither of which a set older than the head this process switched under may decide. It reads
// nothing. It waits for the reload's try and makes none, so however many callers wait, the store is asked
// once. A try can publish a later head as it was recorded and then go on to list the store (reloadFrom), so
// the wait ends with that publication too. Where the last try failed it answers ErrPolicyStale at once, until
// SeekHead has the reload try again.
func (c *Current) Reached(ctx context.Context) (*Set, error) {
	for {
		republished := *c.republished.Load()
		set := c.Get()
		if !c.owes(set) {
			return set, nil
		}
		try := c.lastTry.Load()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-republished:
			continue
		case <-try.done:
		}
		if try.err != nil && c.lastTry.Load() == try && c.owes(c.Get()) {
			// A caller who has left as well can come out of the select either way.
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("%w: this process switched below the committed head and has not reached it: %w", ErrPolicyStale, try.err)
		}
	}
}

// reachOwed is the reload's try: it brings this process to the committed head by the description of the
// sources that differ alone, or, where that fails, by a full load, so one failed call refuses nobody. A
// head that another process moves under either one is started from again, which each time needs that
// process's commit. It answers the values that are then to be read.
func (c *Current) reachOwed(ctx context.Context) ([]valueRead, error) {
	for {
		reads, err := c.describeOwed(ctx)
		if err != nil && ctx.Err() == nil && !errors.Is(err, errPassed) && !errors.Is(err, policyrev.ErrHeadMoved) {
			reads, _, err = c.reload(ctx)
		}
		if !errors.Is(err, policyrev.ErrHeadMoved) || ctx.Err() != nil {
			return reads, err
		}
	}
}

func (c *Current) describeOwed(ctx context.Context) ([]valueRead, error) {
	if err := c.lock(ctx); err != nil {
		return nil, err
	}
	defer c.unlock()
	if !c.owes(c.base) {
		return nil, nil
	}
	in := c.inputs.Load()
	work, done := in.under(ctx)
	defer done()
	published, err := c.publishPreparedAt(work, in, c.base, nil)
	if err == nil && !published {
		err = errPassed
	}
	if err = in.ended(ctx, err); err != nil {
		return nil, err
	}
	return c.takeOwed(), nil
}

// recordedAt is prepared at head, with head's own policy rows (policies) and each source of describes as
// head recorded it (previous), and the reread anchors that leaves; and false where they do not make the
// very snapshot head certifies. It asks the store nothing (Loader.entryOf). The head records no value's
// version. A type secret keeps the version prepared listed while its source is the same one, so its value
// is served on, and a value that changed with it is read at the next load, as one that changed alone is.
// A source made anew has no version, so its value is read.
//
// The rows are in the set before its digest is compared, and before the version of what it hands over is
// made (publish, ValuesVersion): without them no revision after an owner's change would be made here,
// and with them left out of the version alone a value held from before that change would be used on.
//
// prepared is the candidate at a switch (publishPreparedAt) and the set this process holds at a later
// revision of its own policy (adoptRecorded). The caller holds mu.
func (c *Current) recordedAt(ctx context.Context, in *inputs, loader Loader, head policyrev.Head, prepared *Set, policies CredentialPolicies, previous map[string]*sourceMetadata, describes map[string]string) (*Set, map[string]time.Time, bool) {
	merged, recent := copyOf(prepared), maps.Clone(c.recent)
	merged.policies = policies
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
	candidate, _, err := revisionCandidate(in, set)
	if err != nil || candidate.SnapshotDigest != head.SnapshotDigest {
		return nil, nil, false
	}
	head.Snapshot = nil
	set.Head = head
	return set, recent, true
}

// adoptRecorded brings this process to revision, the committed head, where the head is a later revision
// of the policy it serves and what this process holds, with the head's policy rows and each source the head
// recorded otherwise, makes the head's own snapshot (recordedAt). It reads the head and its rows and asks
// the secret store for no listing and no description, so an owner's change reaches this process at its next
// decision whether or not that store answers. It ends the work that holds the writer lock for a call to
// that store and began at an earlier head (endOutrun). A load that began at revision itself goes on, since
// it can still validate it, and publishes the recorded head before it lists (reloadFrom), so this waits for
// that load's store only where the record does not make the head, and for no longer than ctx lasts. It answers
// the set published once the values the head calls for are read, at revision or a later one, and nil where the
// head is another policy's, an older revision, or not made that way:
// the caller's catch-up load is left to answer. A ctx that ended answers its own error, whichever read of
// the database it cut, since that says nothing of the policy.
//
// It validates nothing: the published head keeps the validation the committed one has, so an approval or
// a release under a head no full load has validated still takes that load. A store that records a conversion
// this build does not know is ErrPolicyStale here, as it is at that load.
//
// takes says of each source, by its whole name in the store, whether it may be taken as the head recorded
// it, where the head records it otherwise than this process holds it: one that may not leaves the head to
// the caller's load. nil takes every one.
func (c *Current) adoptRecorded(ctx context.Context, revision int64, takes func(source string) bool) (*Set, error) {
	if c.loader.Revisions == nil || c.Staged() {
		return nil, nil
	}
	c.endOutrun(revision)
	reads, made, err := c.adoptRecordedUnlocked(ctx, revision, takes)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil || !made:
		return nil, err
	}
	c.readPublished(ctx, reads)
	return c.Get(), nil
}

// adoptRecordedUnlocked is adoptRecorded up to its value reads, and whether this process then publishes
// revision or a later one; it takes the writer lock itself.
func (c *Current) adoptRecordedUnlocked(ctx context.Context, revision int64, takes func(source string) bool) ([]valueRead, bool, error) {
	switch locked, err := c.lockUnless(ctx, revision); {
	case err != nil:
		return nil, false, err
	case !locked:
		return nil, true, nil
	}
	defer c.unlock()
	made, err := c.adoptHead(ctx, c.inputs.Load(), takes)
	if err != nil || !made {
		return nil, false, err
	}
	return c.takeOwed(), true, nil
}

// adoptHead is adoptRecorded for a caller that holds the writer lock, under in, this process's own inputs.
// It answers whether this process is then at the committed head. The value reads that the set it published
// for that calls for are then owed (Current.owed).
func (c *Current) adoptHead(ctx context.Context, in *inputs, takes func(source string) bool) (bool, error) {
	head, err := c.loader.Revisions.PolicyHead(ctx)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrHeadUnread, err)
	}
	return c.adoptAt(ctx, in, head, takes)
}

// adoptAt is adoptHead from head, the committed head with its snapshot, which the caller has read.
func (c *Current) adoptAt(ctx context.Context, in *inputs, head policyrev.Head, takes func(source string) bool) (bool, error) {
	switch {
	case c.base == nil || head.Revision == 0 || !in.of(head) || c.older(head):
		return false, nil
	case c.base.Head.Revision == head.Revision:
		// Another caller brought this process here while this one waited for the lock.
		return true, nil
	}
	previous, err := sourcesIn(head)
	if err != nil {
		return false, err
	}
	describes := map[string]string{}
	differing(in, c.base, previous, describes)
	for source := range describes {
		if takes != nil && !takes(source) {
			return false, nil
		}
	}
	policies, err := c.rowsAt(ctx, head.Revision)
	if err != nil {
		return false, err
	}
	set, recent, made := c.recordedAt(ctx, in, c.loaderOf(in), head, c.base, policies, previous, describes)
	if !made {
		return false, nil
	}
	c.owed = c.install(in, set, recent, false)
	return true, nil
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
// under, where the committed head's profile generation, profile file and configuration admit it:
// the live set, captured once. It reads the head once, under no lock, so an activation that commits
// after that read does not stop the operation. Where the head does not admit the set, the process
// publishes the load it holds prepared of that head (SelectPrepared), and the answer is the live
// set captured after it, which is also where it finds a load another operation published first. A
// head the process still does not reach is ErrPolicyStale, and one that could not be read is
// ErrHeadUnread: a check that did not run is no pass.
//
// It compares no revision, so the set can be behind a later revision of the same generation until
// this process rereads: a caller holds what that leaves open by other checks, or takes AtReachedHead or
// AtHeadRevision. It never loads, which is why the proxy can ask it for each call it carries.
func (c *Current) AtHeadGeneration(ctx context.Context) (*Set, error) {
	set, _, err := c.atHeadGeneration(ctx)
	return set, err
}

// readHead is CommittedHead for a check that decides by it: a head that could not be read is
// ErrHeadUnread and never ErrPolicyStale, since it says nothing of whether this process is behind, and
// a ctx that ended answers its own error, which says nothing of the policy.
func (c *Current) readHead(ctx context.Context) (policyrev.Head, error) {
	head, err := c.CommittedHead(ctx)
	switch {
	case err == nil:
		return head, nil
	case ctx.Err() != nil:
		return policyrev.Head{}, ctx.Err()
	}
	return policyrev.Head{}, fmt.Errorf("%w: %w", ErrHeadUnread, err)
}

// HoldsGeneration reports whether the committed head still admits decided, the head of the set
// AtHeadGeneration answered: an operation asks it after its slow steps, immediately before the
// effect it decided on, and decides again where the answer is false. It reads the head once, under
// no lock, so an activation that commits after that read is not seen.
func (c *Current) HoldsGeneration(ctx context.Context, decided policyrev.Head) (bool, error) {
	head, err := c.readHead(ctx)
	return err == nil && head.Admits(decided.ProfileGeneration, decided.ProfileFileDigest, decided.ConfigurationDigest), err
}

// HoldsRevision is HoldsGeneration for an operation that decided under AtHeadRevision: the
// committed head must be of decided's revision too.
func (c *Current) HoldsRevision(ctx context.Context, decided policyrev.Head) (bool, error) {
	head, err := c.readHead(ctx)
	return err == nil && head.Revision == decided.Revision && head.Admits(decided.ProfileGeneration, decided.ProfileFileDigest, decided.ConfigurationDigest), err
}

// atHeadGeneration is AtHeadGeneration, with the head it read.
func (c *Current) atHeadGeneration(ctx context.Context) (*Set, policyrev.Head, error) {
	set := c.Get()
	head, err := c.readHead(ctx)
	if err != nil {
		return nil, policyrev.Head{}, err
	}
	admits := func(s *Set) bool {
		return head.Admits(s.Head.ProfileGeneration, s.Head.ProfileFileDigest, s.Head.ConfigurationDigest)
	}
	if admits(set) {
		return set, head, nil
	}
	if c.Prepared(head) {
		if _, err := c.SelectPrepared(ctx, head); err != nil {
			switch {
			case ctx.Err() != nil:
				return nil, policyrev.Head{}, ctx.Err()
			case errors.Is(err, ErrHeadUnread):
				return nil, policyrev.Head{}, err
			}
			return nil, policyrev.Head{}, fmt.Errorf("%w: publishing the policy this process holds prepared: %w", ErrPolicyStale, err)
		}
	}
	if set = c.Get(); admits(set) {
		return set, head, nil
	}
	return nil, policyrev.Head{}, fmt.Errorf("%w: the committed head is profile generation %d (file %s, configuration %s), which this process, at generation %d (file %s, configuration %s), cannot reach",
		ErrPolicyStale, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest,
		set.Head.ProfileGeneration, set.Head.ProfileFileDigest, set.Head.ConfigurationDigest)
}

// AtReachedHead is AtHeadGeneration for a caller that a set older than the head this process switched
// under must not answer: where the switch published the activated revision alone, it waits until the
// reload has brought this process to that head (Reached), and then reads the head again, since another
// generation can have activated in the wait.
func (c *Current) AtReachedHead(ctx context.Context) (*Set, error) {
	for {
		set, err := c.AtHeadGeneration(ctx)
		if err != nil || !c.owes(set) {
			return set, err
		}
		if _, err := c.Reached(ctx); err != nil {
			return nil, err
		}
	}
}

// AtHeadProjects is AtHeadGeneration for an operation that shows somebody a row or takes access away:
// which project a name belongs to decides who may do either. Where the set is of another revision than the
// committed head, it answers the set with each name's project as that head's own snapshot serves it
// (Set.ProjectOf), a profile's and an access word's among them. It reads the database alone, so it waits
// for no secret store. The rest of the set stays this process's own.
func (c *Current) AtHeadProjects(ctx context.Context) (*Set, error) {
	set, head, err := c.atHeadGeneration(ctx)
	if err != nil || set.Head.Revision == head.Revision {
		return set, err
	}
	if head, err = c.loader.Revisions.PolicyHead(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: the committed policy could not be read: %w", ErrPolicyStale, err)
	}
	projects, err := projectsIn(head)
	if err != nil {
		return nil, fmt.Errorf("%w: the projects of policy revision %d could not be read: %w", ErrPolicyStale, head.Revision, err)
	}
	at := *set
	at.headProjects, at.projectsRevision = projects, head.Revision
	return &at, nil
}

// AtHeadRevision is AtHeadGeneration for an operation that must decide under the committed revision
// itself: one whose decision no later check repeats, and one no fence holds, which a permit an owner
// has just taken away must not answer. Where the set is behind the head's revision, this process adopts
// the head from what it recorded, with no listing (adoptRecorded), which is every change of the policy
// store alone; otherwise it takes the operation's one catch-up load (CatchUp, OneCatchUp) and captures
// again. A set still behind after that, and a budget ctx has already spent, are ErrPolicyStale, unless
// this process switched policy meanwhile: then it starts again under that one (AcrossSwitches).
//
// A head, or a row of its revision, that could not be read, by it or by the catch-up load, is
// ErrHeadUnread and never ErrPolicyStale. Neither is a set: no caller falls back to the one this
// process last published.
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
	// A set later than the head is one whose head row was put back by hand, which no set adopts (older).
	if set.Head.Revision < head.Revision {
		switch adopted, err := c.adoptRecorded(ctx, head.Revision, nil); {
		case err != nil:
			return nil, err
		case adopted != nil && !c.owes(adopted):
			return adopted, nil
		}
	}
	// The record does not make that head here, or this process switched below a later one meanwhile. Where
	// this process owes the head, the reload brings it there.
	if _, err := c.Reached(ctx); err != nil {
		return nil, err
	}
	if published, err := c.PublishesHead(ctx); err == nil && published {
		return c.Get(), nil
	}
	if err := c.catchUpOnce(ctx); err != nil {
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
