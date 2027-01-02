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
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// Current is the live policy. The first load must succeed; a later load that fails keeps the
// previous set, so a Secrets Manager outage never turns into deny-everything. A secret refused for
// its own tags leaves only that secret out. Refresh re-describes each name it holds an anchor for
// (recent) within the driver's chosen Store.ListLag window, so a lagging listing does not undo
// that pod's reread while the anchor remains. A bound load also describes every source differing
// from the committed head. A bound set is published only once its revision has committed, and never
// for a revision older than the one published (older). Each set it makes live is compared with the
// live one before it (publish),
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
// one before listed reads no value. A value that decodes is checked against its upstream where the
// loader checks values (Loader.CheckValue), and one whose check failed is read and checked again
// by the next load or reread, until appCheckFailures checks in a row of one github-app-kms App and
// Cloud KMS key version have failed: that check is then parked (ValueCheckParkedMessage), and a
// load or reread that reads such a value still reads it and checks it at most once each
// parkedCheckEvery (mayCheck), at once where a check of that App and key version passed elsewhere
// in the process (Loader.ValueChecked) or where a load within parkedCheckHourly of the park
// publishes a new Version, and Activate once more before the process serves. The value
// is decoded and dropped: it is never logged, counted by value or kept.
type Current struct {
	// loader is the Loader the deployment built, with its Profiles, Configuration and Store cleared:
	// those three change when this process adopts its candidate, so inputs alone holds them, and
	// loaderOf fills them in for each read of the store.
	loader Loader
	set    atomic.Pointer[Set]
	// mu is the writer lock, held by every writer, Refresh and RefreshOne, from its read of the
	// store's metadata to its Store, so neither stores a set built on one the other has since
	// replaced; the value reads a load or reread makes once it has stored its set are made without
	// it, and their outcomes recorded and published under it again (readValues), so no reread
	// waits on a value read. RefuseValue takes it too. It guards recent, base and values, and
	// orders the state-change lines as the sets they describe are ordered. It is a one-slot
	// channel so a writer waiting for it gives up when the context it waits on ends (lock), which
	// for a reload recording its value reads is one that does not end (readValues).
	mu chan struct{}
	// recent is, for each name a reread or a reload's own re-describe last changed the live answer
	// for, when it did: RefreshOne's reread and Refresh's own re-describe each record one only when
	// the answer differed from what the live set held, so a reread that confirms the live answer
	// leaves any earlier anchor in place and adds none. Each anchor lives until the store's ListLag
	// has passed.
	recent map[string]time.Time
	// base is the policy as the loads and rereads read it from the store's metadata, before any
	// value is refused: every set Current makes live is base with the secrets whose values are
	// refused taken out (withhold), and a reread's answer is compared with base, not with that.
	base *Set
	// based is base for a reader that takes no lock: the candidate prepared beside this Current
	// (prepareBeside), which must not wait for a load that holds mu.
	based atomic.Pointer[Set]
	// values is, for each type secret base serves, by Name, what this pod knows of its stored
	// value: the version and type a read now decodes under, the ones it last decoded under,
	// whether that value is refused, and whether its reads are failing (valueState). A secret base
	// stops serving as a type secret leaves it, with whatever refusal it held.
	values map[string]*valueState
	now    func() time.Time
	// inputs is what this process loads, commits and serves under. The constructor stores it, and
	// it changes only when this process adopts its prepared candidate (SelectPrepared), under mu.
	inputs atomic.Pointer[inputs]
	// checksMu guards checks, which a value read consults and records without the writer lock
	// (mayCheck, checked).
	checksMu sync.Mutex
	// checks is, for each App and Cloud KMS key version a github-app-kms value names whose check
	// (Loader.CheckValue) has run since its last check that passed or that GitHub refused, the run
	// of its checks (appCheckRun). It lives as long as the process: a restart starts with none.
	checks map[appCheck]*appCheckRun
	// staged is set while this process has yet to activate its profile generation (Activate):
	// set then holds a placeholder of no secret and no committed revision, which every fenced
	// operation refuses, while base holds the prepared load, published by no commit, and every
	// publish is held back.
	staged atomic.Bool
	// prepared is a staged Current's candidate, the commit of the load base holds, and preparedAt
	// the moment that load began; cleared once the Current activates. Guarded by mu.
	prepared   policyrev.Candidate
	preparedAt time.Time
	// preparedIdentity is prepared and preparedAt as one immutable value, published for a reader
	// that may not wait on mu: a fence asks for it inside a transaction that holds the head's
	// share lock (Prepared). Nil while this Current holds no complete candidate. candidate is
	// the Current a serving process holds ready beside its own policy (NewCandidateOn), and nil
	// for one that holds none, which is every process whose deployment mounts no candidate.
	preparedIdentity atomic.Pointer[preparedLoad]
	candidate        atomic.Pointer[Current]
	// stopPreparing ends the loads HoldCandidate started of this Current, a candidate: set before
	// the serving process's candidate pointer publishes it, and called once that process adopts it.
	stopPreparing context.CancelFunc
	// withdraw takes back what the process's replica row offers of this Current, a candidate
	// (HoldCandidate), and unoffered is set from just before it runs until the load that replaces
	// the candidate is held or given up: while it is set nothing offers the candidate
	// (CandidateIdentity), and this process can still switch to it (Prepared).
	withdraw  func(context.Context) error
	unoffered atomic.Bool
	// offered is set once Activate has begun offering the prepared candidate: from then on only
	// Activate prepares a new one, after withdrawing the offer, and Refresh refuses.
	offered atomic.Bool
	// unpublished is set while set holds the staged placeholder rather than a set this process
	// published, so the first publish of a committed set is the process's first (publish).
	// Guarded by mu.
	unpublished bool
	// every and clk are the reload's period and clock, which Activate starts the reload on for a
	// Current that waited.
	every time.Duration
	clk   clock.Clock
	// activated is closed once this Current publishes a set of a committed revision: at NewCurrent
	// for one that was not staged, and by Activate for one that was.
	activated chan struct{}
	// switched is when this process last switched to the policy it held prepared, by now, and nil
	// where it never has (SwitchedSince). revalidate asks the reload for a full load at once, as
	// that switch does where the validation the activation stamped is old, or where unsettled is set
	// (validateAgain).
	switched   atomic.Pointer[time.Time]
	revalidate chan struct{}
	// unsettled is set by a switch that left the value of a type secret refused or unread (settled).
	unsettled atomic.Bool
}

// inputs is the profiles file, the policy configuration, the account attribution and the secret
// store a Current runs under, with that configuration's descriptor and its digest
// (Configuration.Descriptor), both empty for an unbound Current. The store is the one the
// configuration's provider, prefixes and key select, so the sources a load lists from it and the
// prefix it lists them under belong together. Nothing in it is written once a Current holds it, so
// a reader on a request path that takes no lock (CheckName, storeID, Namespaces) reads values of
// one generation, and each set the Current publishes carries it (publish) for the operation that
// captures the set.
type inputs struct {
	profiles            Profiles
	configuration       Configuration
	store               secretstore.Store
	attribution         Attribution
	descriptor          []byte
	configurationDigest string
	// passed ends once the committed head has moved past these inputs to the policy this process
	// holds prepared (endPassed, which calls pass), and with it each store and database call that
	// holds the writer lock under them (under).
	passed context.Context
	pass   context.CancelFunc
}

// inputsOf is the inputs of loader with no descriptor, for a Current that commits no revision.
func inputsOf(loader Loader) *inputs {
	in := &inputs{profiles: loader.Profiles, configuration: loader.Configuration, store: loader.Store, attribution: loader.Attribution}
	in.passed, in.pass = context.WithCancel(context.Background())
	return in
}

// newInputs is the inputs of loader for a Current that commits revisions.
func newInputs(loader Loader) (*inputs, error) {
	descriptor, digest, err := loader.Configuration.Descriptor()
	if err != nil {
		return nil, err
	}
	in := inputsOf(loader)
	in.descriptor, in.configurationDigest = descriptor, digest
	return in, nil
}

// of reports whether head names in's profile generation, profile file and configuration, a head of
// no revision included.
func (in *inputs) of(head policyrev.Head) bool {
	return in.profiles.Generation() == head.ProfileGeneration && in.profiles.FileDigest() == head.ProfileFileDigest && in.configurationDigest == head.ConfigurationDigest
}

// errPassed is a load or reread ended because the committed head has moved past the inputs it ran
// under (inputs.passed): its commit could only be refused, and the switch to the head's policy
// waits for the writer lock it held. It is ErrPolicyStale to a caller that does not go on under
// the switched policy; refresh and CatchUp do.
var errPassed = fmt.Errorf("%w: the committed head moved to the policy this process holds prepared while it loaded the one it served", ErrPolicyStale)

// under is ctx for work that holds the writer lock under in: it ends with ctx, or once the
// committed head has passed in. The caller calls the answered function when the work is done.
func (in *inputs) under(ctx context.Context) (context.Context, context.CancelFunc) {
	work, cancel := context.WithCancel(ctx)
	if in.passed.Err() != nil {
		cancel()
	}
	stop := context.AfterFunc(in.passed, cancel)
	return work, func() {
		stop()
		cancel()
	}
}

// ended is err, what work under in came to (under), as errPassed where the head passed in and
// ctx, the caller's own, has not ended: a caller whose context ended is answered that.
func (in *inputs) ended(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil || in.passed.Err() == nil {
		return err
	}
	return errPassed
}

// storeID is the whole name in the store of the secret a session asks for as name, a name
// CheckName passed: the key its refusal has in Set.Refused.
func (in *inputs) storeID(name string) string { return in.configuration.Prefix + slugOf(name) }

// newCurrent is a Current of loader that runs under in and has loaded nothing yet.
func newCurrent(loader Loader, in *inputs, every time.Duration, clk clock.Clock) *Current {
	loader.Profiles, loader.Configuration, loader.Store = Profiles{}, Configuration{}, nil
	c := &Current{loader: loader, mu: make(chan struct{}, 1), recent: map[string]time.Time{}, values: map[string]*valueState{}, checks: map[appCheck]*appCheckRun{}, now: clk.Now, every: every, clk: clk, activated: make(chan struct{}), revalidate: make(chan struct{}, 1)}
	c.loader.now = func() time.Time { return c.now() }
	c.inputs.Store(in)
	return c
}

// loaderOf is c's Loader under in: every read of the secret store and every name check goes
// through it, since c.loader holds no profiles file, no prefix and no store.
func (c *Current) loaderOf(in *inputs) Loader {
	loader := c.loader
	loader.Profiles, loader.Configuration, loader.Store = in.profiles, in.configuration, in.store
	return loader
}

// valueKey is what a type secret's value is decoded under: the version of the value the listing
// names (secretstore.Listing.Version), and the type tag that says how it is read, which a
// retag changes and leaves the version as it was.
type valueKey struct{ version, secretType string }

// valueState is what Current knows of one type secret's stored value.
type valueState struct {
	// listed is the key the latest load or reread listed: what a read of the value decodes under
	// now.
	listed valueKey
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
}

// valueRead is one value read a load or reread hands readValues: the secret's Name, the inputs it
// was listed under, whose store its value is read from, its source there (Secret.Source without the
// type TypeSource froze into it) and the key its value is decoded under.
type valueRead struct {
	name   string
	in     *inputs
	source string
	key    valueKey
}

// valueOutcome is what one valueRead came to: the read's error, or whether the decoder refused the
// value it read, and its words of why.
type valueOutcome struct {
	valueRead
	err     error
	refused bool
	why     string
	version string
}

// appCheck is what the loader's check of a github-app-kms value asks GitHub about
// (Loader.CheckValue): the App the value names and the Cloud KMS key version that signs its JSON
// Web Token, as secrets.ParseValue reads them.
type appCheck struct{ app, keyVersion string }

// appCheckRun is what Current knows of the checks of one appCheck since its last check that passed
// or that GitHub refused: how many failed in a row (failed), the secrets whose own check of it
// failed (names), and parkedAt, the moment the run reached appCheckFailures, zero until then.
// triedAt is when its latest try began, a try being any check mayCheck let run but the first of a
// secret outside names once the run parked, and version the Version of the set Current published
// then.
type appCheckRun struct {
	failed   int
	names    map[string]bool
	parkedAt time.Time
	triedAt  time.Time
	version  string
}

const (
	// appCheckFailures is how many checks in a row of one App and Cloud KMS key version may fail
	// before Current parks that check (mayCheck, ValueCheckParkedMessage).
	appCheckFailures = 3
	// parkedCheckEvery is the least time from one check of a parked App and key version to the
	// next, but for a check that passed elsewhere, a load of a new Version within
	// parkedCheckHourly of the park, and Activate's re-check (recheckParked).
	parkedCheckEvery = time.Hour
	// parkedCheckHourly is how long after the park any load or reread that reads the value checks
	// it, once parkedCheckEvery has passed since its last check, and a load of a Version other
	// than the one at its last check checks it at once.
	parkedCheckHourly = 24 * time.Hour
)

// ValueCheckParkedMessage is the line Current writes, at WARN, when the loader's check of a
// github-app-kms value (Loader.CheckValue) has failed appCheckFailures times in a row for one App
// and Cloud KMS key version, and Current parks that check (mayCheck): name is the whole name in the
// store of the secret whose check failed last, app and kms_key_version what its value names, error
// that check's failure, next_try the moment from which the first load or reread that reads the
// value checks it again, and hourly_until the end of the parkedCheckHourly in which any load or
// reread checks it, once each parkedCheckEvery, and the first load of each new policy version
// checks it at once. After that a staged broker's own load, a load of another policy version or a
// reread of such a secret checks it, still once each parkedCheckEvery at most, and Activate checks
// it once before the process serves. A load or reread that reads it checks it at once, with no
// wait, when a check of the same App and key version made elsewhere in the process, such as a
// release's mint, has passed since (Loader.ValueChecked), which check asks GitHub nothing. A park
// writes one line: a try that fails after it writes none, and a check that passes or that GitHub
// refuses ends the park.
const ValueCheckParkedMessage = "broker: a github-app-kms secret's App check failed 3 times in a row and is parked: it is tried hourly from next_try and at each new policy version until hourly_until, then on a staged load, a new policy version or a reread, at activation, and once another check of its App and key version passes"

// errCheckParked is what a value read comes to when the check of the App and key version its
// github-app-kms value names is parked and no try is due (mayCheck), so no check ran: readValues
// records it as a read that failed, which writes no line where that secret's reads were failing
// already, and it counts as no check.
var errCheckParked = fmt.Errorf("the check of the GitHub App and Cloud KMS key version this value names failed %d times in a row and is parked, and no try of it is due", appCheckFailures)

// readCause is what made a value read (readValues), which a parked check's try is due by
// (mayCheck).
type readCause struct {
	// reread is the name of the stored secret a reread (RefreshOne, RefreshUnserved) reads, and ""
	// for a load: a reload, a staged broker's load or a catch-up.
	reread string
	// activation is, for Activate's re-check (recheckParked), each parked App and key version it
	// has checked, so it checks each once; it is nil for every other read.
	activation map[appCheck]bool
}

// NewCurrent loads the policy once, failing when that load fails, reads and decodes the value of
// each type secret it serves (readValues), on ctx like the load, so a value the decoder refuses
// is refused before NewCurrent answers and so before the first request, and then reloads it
// every interval until ctx ends, each reload given that interval before it fails, so one stuck
// on a Secrets Manager that does not answer holds the writer lock no longer. The first load
// writes a RefusedMessage line for each secret it refuses, a value refused by its reads included,
// marked first_load. A run of reloads that fail while ctx is live writes one LoadFailedMessage
// line, at its first failure, and the reload that ends it one LoadRecoveredMessage line, as
// enroll.ServingClock.Run does for its beats, so an outage of any length is two lines and not one
// for each interval. A reload that fails once ctx has ended, the broker shutting down, is no
// failed load and writes nothing. A first load whose commit the store refuses because it would
// raise this process's profile generation over the committed head's
// (policyrev.ErrActivationRequired), with a Loader.Activation, leaves the Current staged instead:
// it publishes nothing of that load, commits no revision of its own and does not
// reload until Activate has adopted a head of its generation, which only an authorized activation
// request commits (store.ActivatePolicy). The caller runs Activate once the rest of its start has
// succeeded, and this process stays out of service until that activation moves the head to a
// policy it holds. Staged value reads record their results without publishing them.
func NewCurrent(ctx context.Context, loader Loader, every time.Duration) (*Current, error) {
	return NewCurrentOn(ctx, loader, every, clock.Real())
}

// NewCurrentOn is NewCurrent with one clock for listing starts, validation observations, pending
// values, the reload ticker and each reload's bound. A nil clk is clock.Real. A test's fake moves
// all of these together. The ticker falls on a grid one interval apart and arms the next tick
// once a reload has returned.
func NewCurrentOn(ctx context.Context, loader Loader, every time.Duration, clk clock.Clock) (*Current, error) {
	if clk == nil {
		clk = clock.Real()
	}
	in := inputsOf(loader)
	if loader.Revisions != nil {
		var err error
		if in, err = newInputs(loader); err != nil {
			return nil, err
		}
	}
	c := newCurrent(loader, in, every, clk)
	for moved := 0; ; {
		err := c.Refresh(ctx)
		if err == nil {
			break
		}
		if !errors.Is(err, policyrev.ErrHeadMoved) || moved == 2 {
			return nil, err
		}
		moved++
	}
	if c.Staged() {
		return c, nil
	}
	close(c.activated)
	c.reloadEvery(ctx)
	return c, nil
}

// stage makes c staged: its set a placeholder of no secret and no committed revision, which every
// fenced operation refuses, until Activate publishes the head. The caller holds mu.
func (c *Current) stage() {
	placeholder := NewSet(map[string]Secret{})
	placeholder.groups, placeholder.in = c.loader.Groups, c.inputs.Load()
	c.set.Store(placeholder)
	c.unpublished = true
	c.staged.Store(true)
}

// reloadEvery reloads the policy every c.every on c.clk until ctx ends, each reload given that
// interval before it fails: NewCurrent's reload. Between two of them it runs the load a switch to
// an old activation asks for (validateAgain), which moves no tick. A load the switch to the
// prepared policy ended (errPassed) is no failure, so it writes nothing, and the next one runs
// under the new policy.
func (c *Current) reloadEvery(ctx context.Context) {
	go func() {
		ticks := clock.NewTicker(c.clk, c.every, false)
		defer ticks.Stop()
		failing := false
		run := func(load func(context.Context) error) {
			reload, cancel := c.clk.WithTimeout(ctx, c.every)
			err := load(reload)
			cancel()
			switch {
			case ctx.Err() != nil:
			case errors.Is(err, errPassed):
			case errors.Is(err, policyrev.ErrHeadMoved):
				slog.Info(HeadMovedMessage, "error", err)
			case err != nil && !failing:
				slog.Error(LoadFailedMessage, "error", err)
				failing = true
			case err == nil && failing:
				slog.Info(LoadRecoveredMessage)
				failing = false
			}
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.revalidate:
				run(c.validateAgain)
			case <-ticks.C():
				ticks.Took()
				run(c.Refresh)
				ticks.Next()
			}
		}
	}()
}

// validateAgain is the full load a switch starts where the committed validation is a reload's period
// old or older, so that approvals and releases do not come to its limit (policyrev.ValidationLimit)
// before the next reload. It loads nothing where a load has validated the head since, but for a switch
// that left a value unsettled: its owner may have corrected it while the candidate waited, and only a
// listing shows that.
func (c *Current) validateAgain(ctx context.Context) error {
	if c.unsettled.Swap(false) {
		return c.Refresh(ctx)
	}
	reads, first, err := c.catchUp(ctx, new(catchUpBudget), c.every)
	if err != nil {
		return err
	}
	_ = c.readValues(ctx, func() error { return c.lock(context.WithoutCancel(ctx)) }, reads, first, nil, readCause{})
	return nil
}

// ErrActivationStopped is an Activate whose until ended before it finished: the process was told
// to stop before it served.
var ErrActivationStopped = errors.New("the activation of this process's profile generation was stopped before it served")

// PrepareEvery is how long a staged Current waits on its prepared load before it loads again, so
// the candidate it offers stays close to the store, and the validation a commit of it stamps (the
// moment its listing began) stays well inside requests' PolicyAgeLimit.
const PrepareEvery = 2 * time.Minute

// Staged reports whether this Current has yet to activate its profile generation: the store refused
// its first load's commit, of a generation higher than the head's, and Activate has not published a
// head of its generation yet.
func (c *Current) Staged() bool { return c.staged.Load() }

// Activated is closed once this Current publishes a set of a committed revision, so work that
// reads the live policy and is not a request, such as a boot check that only logs, starts once
// there is one.
func (c *Current) Activated() <-chan struct{} { return c.activated }

// Activate is the last step before this process serves, run once everything of its start that can
// fail has succeeded. It records this process's candidacy at its address
// (Loader.Activation.Announce): for a Current that is not staged, the head it serves, and that is
// all. A staged Current holds a prepared load, its first load's or a later one's: the complete
// listing, the values it read and the groups it named, of a candidate it has not committed. It
// offers that candidate and stays out of service until an activation (store.ActivatePolicy), which
// alone raises the generation, moves the head (Loader.Activation.Wait), and then cuts over
// (cutOver): it adopts a head of its prepared snapshot and publishes it, with no read of the secret
// store. A head that moved otherwise (a revision of the old generation, or its own generation with
// a snapshot of another listing), and a wait of PrepareEvery, make it prepare again (prepareAgain)
// and offer the new candidate. A load prepared again tries the cut-over before it waits: over a
// head already of its generation it commits as every load of that generation does, and no later
// move of the head need come. Then it starts the reload on ctx, the serving context. until is the
// process's signal: once it ends, nothing more is offered, the wait and any load end with it, and
// Activate answers ErrActivationStopped. A Current with no Loader.Activation activates nothing and
// is never staged. After publishing a staged policy, Activate rechecks parked App and key
// versions before it signals readiness.
func (c *Current) Activate(ctx, until context.Context) error {
	if c.loader.Activation == nil {
		return nil
	}
	active, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(until, cancel)()
	stopped := func(err error) error {
		if err != nil && until.Err() != nil {
			return fmt.Errorf("%w: %w", ErrActivationStopped, err)
		}
		return err
	}
	if err := until.Err(); err != nil {
		return stopped(err)
	}
	if !c.Staged() {
		head := c.Get().Head
		return stopped(c.loader.Activation.Announce(active, c.candidacy(head.SnapshotDigest, head.Revision)))
	}
	activated := func() error {
		bounded, end := c.clk.WithTimeout(active, switchReads)
		defer end()
		c.recheckParked(bounded)
		close(c.activated)
		c.reloadEvery(ctx)
		return nil
	}
	c.offered.Store(true)
	for prepare, again := false, false; ; {
		if prepare {
			outcome, err := c.prepareAgain(active)
			switch {
			case err != nil:
				return stopped(err)
			case outcome == cutDone:
				return activated()
			case outcome == cutWait:
				continue
			}
			prepare, again = false, true
		}
		if err := c.lock(active); err != nil {
			return stopped(err)
		}
		candidacy, preparedAt, full := c.candidacy(c.prepared.SnapshotDigest, c.prepared.Base), c.preparedAt, c.prepared.Full
		c.unlock()
		if c.now().Sub(preparedAt) >= PrepareEvery || !full {
			prepare = true
			continue
		}
		offer, cancelOffer := c.clk.WithTimeout(active, PrepareEvery-c.now().Sub(preparedAt))
		err := c.loader.Activation.Announce(offer, candidacy)
		if err != nil && offer.Err() == nil {
			cancelOffer()
			return stopped(err)
		}
		if err == nil && !again {
			err = c.loader.Activation.Wait(offer, candidacy)
		}
		cancelOffer()
		switch {
		case active.Err() != nil:
			return stopped(active.Err())
		case errors.Is(err, context.DeadlineExceeded):
			prepare = true
			continue
		case err != nil:
			return stopped(err)
		}
		again = false
		switch outcome, err := c.cutOver(active, true); {
		case err != nil:
			return stopped(err)
		case outcome == cutDone:
			return activated()
		case outcome == cutStale:
			prepare = true
		}
	}
}

// prepareAgain replaces a staged Current's prepared load with a new one, which it offers next. It
// withdraws the offer of the one it holds first (Loader.Activation.Withdraw): once that returns, no
// commit counts the offer any more, and one that did has landed, so it checks the head next and
// adopts the snapshot it holds, with no read of the secret store, where that snapshot won
// (cutDone). Otherwise it loads, and a load whose List the store held (no full load) counts as
// failed, since only a full load activates a generation. A load that fails is logged with
// PrepareFailedMessage and tried again after PrepareEvery, the offer withdrawn meanwhile (cutWait).
// A withdrawal that fails leaves the offer as it may still count, a commit holding the head
// perhaps about to land it: it keeps the candidate, adopts the head where that snapshot has won,
// and tries the withdrawal again after RetryWithdraw (WithdrawFailedMessage), never loading over
// an offer it has not taken back. ctx ending, or a head this process cannot reach, ends it.
func (c *Current) prepareAgain(ctx context.Context) (cutOutcome, error) {
	if err := c.loader.Activation.Withdraw(ctx); err != nil {
		outcome, cerr := c.cutOver(ctx, false)
		switch {
		case cerr == nil && outcome == cutDone:
			return cutDone, nil
		case ctx.Err() != nil:
			return cutWait, ctx.Err()
		case errors.Is(cerr, policyrev.ErrConfiguration):
			return cutWait, cerr
		}
		slog.Warn(WithdrawFailedMessage, "error", err, "next", RetryWithdraw)
		return cutWait, c.pause(ctx, RetryWithdraw)
	}
	outcome, err := c.cutOver(ctx, false)
	if err == nil && outcome == cutDone {
		return cutDone, nil
	}
	if err == nil {
		err = c.load(ctx)
	}
	if err == nil {
		err = c.lock(ctx)
	}
	if err == nil {
		if !c.prepared.Full {
			err = errHeldListing
		}
		c.unlock()
	}
	switch {
	case err == nil:
		return cutStale, nil
	case ctx.Err() != nil:
		return cutWait, ctx.Err()
	case errors.Is(err, policyrev.ErrConfiguration):
		return cutWait, err
	}
	slog.Warn(PrepareFailedMessage, "error", err, "next", PrepareEvery)
	return cutWait, c.pause(ctx, PrepareEvery)
}

// errHeldListing is a prepared load whose List the store answered from its last result: only a
// full load activates a generation, so it is no candidate to offer.
var errHeldListing = fmt.Errorf("%w: the secret store answered the load's listing from its last result", policyrev.ErrIncomplete)

// pause waits d on c's clock, or until ctx ends, and answers ctx's error.
func (c *Current) pause(ctx context.Context, d time.Duration) error {
	paused, cancel := c.clk.WithTimeout(ctx, d)
	defer cancel()
	<-paused.Done()
	return ctx.Err()
}

// RetryWithdraw is how long a staged Current waits after a withdrawal of its offer fails before
// it looks at the head and tries again: a beat of the broker's, so a commit that counted the offer
// is adopted within one.
const RetryWithdraw = 5 * time.Second

// PrepareFailedMessage is the line a staged Current writes, at WARN, when it fails to load a new
// candidate: its offer stays withdrawn, and it tries again after next.
const PrepareFailedMessage = "broker: preparing this process's candidate policy again failed; its offer stays withdrawn"

// WithdrawFailedMessage is the line a staged Current writes, at WARN, when the withdrawal of its
// offer fails: the offer may still count, so it keeps its candidate, adopts the head where that
// candidate has won, and tries the withdrawal again after next.
const WithdrawFailedMessage = "broker: withdrawing this process's offer failed; it keeps its candidate and tries again"

// candidacy is this process's candidacy of the load of snapshot over the head of revision base.
func (c *Current) candidacy(snapshot string, base int64) Candidacy {
	in := c.inputs.Load()
	return Candidacy{Generation: in.profiles.Generation(), ProfileFile: in.profiles.FileDigest(), Configuration: in.configurationDigest,
		Snapshot: snapshot, Base: base}
}

// cutOutcome is what cutOver and prepareAgain came to.
type cutOutcome int

const (
	// cutDone: the head is of the prepared snapshot, and the set is published.
	cutDone cutOutcome = iota
	// cutWait: the store refused to raise the generation, or a new candidate could not be
	// prepared; nothing changed.
	cutWait
	// cutStale: the head moved otherwise, or the prepared load is older than PrepareEvery, and it
	// no longer fits; or, from prepareAgain, a new candidate is prepared and not offered yet.
	cutStale
)

// cutOver is a staged Current's switch to the head of its generation, under the writer lock: it
// adopts the head another process committed of its prepared snapshot, or, with commit, commits
// that snapshot over the head its load read, and publishes the set its prepared load built under
// that head (cutDone). The store, and not commit, is what forbids this process to raise the
// generation: it refuses that commit (policyrev.ErrActivationRequired), and this process publishes
// nothing and waits on (cutWait), so what commit can land is a revision of a generation already
// active. A commit that loses to another process's reads the head again and adopts it where that
// process committed the same snapshot. It commits no load older than PrepareEvery, so the head it
// validates is well inside requests' PolicyAgeLimit: the commit runs on a context that ends when
// the load turns that old, so a commit still waiting for the head's lock then is rolled back
// rather than land. Where the head moved otherwise, the load is too old to commit, or commit is
// off and the head is not its snapshot, it publishes nothing and the caller prepares again
// (cutStale): a commit whose deadline ended its answer may have landed, which the caller's
// withdrawal and look at the head then find. A head no load of this process reaches (a higher
// generation, or its own with another file or configuration) refuses the start.
func (c *Current) cutOver(ctx context.Context, commit bool) (cutOutcome, error) {
	if err := c.lock(ctx); err != nil {
		return cutWait, err
	}
	defer c.unlock()
	head, err := c.loader.Revisions.PolicyIdentity(ctx)
	if err != nil {
		return cutWait, err
	}
	if !c.holds(head) {
		age := c.now().Sub(c.preparedAt)
		switch {
		case !c.reaches(head):
			return cutWait, fmt.Errorf("%w: head revision %d is profile generation %d (file %s, configuration %s), which this process's generation %d cannot reach",
				policyrev.ErrConfiguration, head.Revision, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest, c.prepared.ProfileGeneration)
		case !commit || head.Revision != c.prepared.Base || age >= PrepareEvery || !c.prepared.Full:
			return cutStale, nil
		}
		fresh, cancel := c.clk.WithTimeout(ctx, PrepareEvery-age)
		committed, err := c.loader.Revisions.CommitPolicyRevision(fresh, c.prepared)
		expired := fresh.Err() != nil && ctx.Err() == nil
		cancel()
		switch {
		case errors.Is(err, policyrev.ErrActivationRequired):
			return cutWait, nil
		case errors.Is(err, policyrev.ErrHeadMoved):
			if head, err = c.loader.Revisions.PolicyIdentity(ctx); err != nil {
				return cutWait, err
			}
			if !c.holds(head) {
				return cutStale, nil
			}
		case err != nil && expired:
			return cutStale, nil
		case err != nil:
			return cutWait, err
		default:
			head = committed
		}
	}
	published := *c.base
	published.Head = head
	c.setBase(&published)
	c.prepared = policyrev.Candidate{}
	c.preparedIdentity.Store(nil)
	c.staged.Store(false)
	in := c.inputs.Load()
	c.publish(in, c.withhold(in), true)
	c.warnRedundantProxies()
	return cutDone, nil
}

// holds reports whether head is a revision of the snapshot this staged Current holds prepared: its
// snapshot digest, generation and both digests. The caller holds mu.
func (c *Current) holds(head policyrev.Head) bool {
	return head.SnapshotDigest == c.prepared.SnapshotDigest &&
		head.Exactly(c.prepared.ProfileGeneration, c.prepared.ProfileFileDigest, c.prepared.ConfigurationDigest)
}

// lock takes the writer lock, or answers ctx's error, holding nothing, once ctx has ended first.
func (c *Current) lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case c.mu <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// errLockHeld is lockNow finding the writer lock held.
var errLockHeld = errors.New("the policy's writer lock is held")

// lockNow takes the writer lock where it is free, or answers errLockHeld at once.
func (c *Current) lockNow() error {
	select {
	case c.mu <- struct{}{}:
		return nil
	default:
		return errLockHeld
	}
}

// unlock releases the writer lock lock took.
func (c *Current) unlock() { <-c.mu }

// Refresh loads the policy now and, when the load succeeds, makes it the live one (publish, which
// writes the lines its changes call for); a load that fails leaves the live set as it was and
// writes nothing. A name recent anchors within the store's ListLag of the moment this reload
// began - before its listing was fetched - is read again alone and kept as that read finds it,
// since the full listing may not show the change yet. recent anchors a name a reread settled, and
// one an earlier reload's own re-describe caught a change to. Any failed metadata read fails the
// refresh. Then it reads the value of each type secret the load lists at a version or type
// this pod has not decoded (readValues), on ctx, and makes live what those decodes leave; a parked GitHub App check runs only when due
// (mayCheck). A value read that fails fails no refresh. No caller waits on a reload's value reads, so it records the
// ones it finished however ctx ends, waiting for the writer lock on ctx without its cancellation:
// a reload whose ctx ends during them - the background reload's interval passing, or the broker
// shutting down - fails no refresh either, and the read ctx cut short, and the reads after it,
// are made again at the next load. A process that holds the committed head prepared adopts it
// first (adoptPrepared) and loads under the adopted inputs, since no load of its own inputs
// reaches that head; a head that moves to the prepared policy while the load runs ends it
// (errPassed), and one this process holds neither way fails it. A staged Current's Refresh,
// before Activate offers its candidate, prepares a new candidate instead of publishing (the boot's
// catch-up after its LISTEN, so the candidate it offers holds what peers announced before it
// listened); once the offer has begun it refuses, since only Activate, having withdrawn the offer,
// replaces the candidate.
func (c *Current) Refresh(ctx context.Context) error {
	if c.Staged() && c.offered.Load() {
		return errStaged
	}
	if c.candidate.Load() != nil {
		if _, err := c.adoptPrepared(ctx, c.Get()); err != nil {
			return err
		}
	}
	return c.load(ctx)
}

// errStaged is a load, reread or catch-up asked of a staged Current: only Activate loads it once it
// offers its candidate.
var errStaged = fmt.Errorf("%w: this process has yet to activate its profile generation", ErrPolicyStale)

// load is Refresh with no staged check, which Activate runs.
func (c *Current) load(ctx context.Context) error {
	reads, first, err := c.reload(ctx)
	if err != nil {
		return err
	}
	_ = c.readValues(ctx, func() error { return c.lock(context.WithoutCancel(ctx)) }, reads, first, nil, readCause{})
	return nil
}

// reload is Refresh up to its value reads, under the writer lock: the load, the rereads of what
// recent anchors, and the publish of the set they leave. It answers the value reads that set calls
// for (list), and whether it was the pod's first load.
func (c *Current) reload(ctx context.Context) (reads []valueRead, first bool, err error) {
	if err := c.lock(ctx); err != nil {
		return nil, false, err
	}
	defer c.unlock()
	return c.reloadUnlocked(ctx)
}

// reloadUnlocked is the full-load body shared by Refresh and the one catch-up a reread may run.
// The caller already holds the writer lock. All bookkeeping is staged until commit succeeds. A head
// that passes this process's inputs meanwhile ends it (errPassed).
func (c *Current) reloadUnlocked(ctx context.Context) (reads []valueRead, first bool, err error) {
	in := c.inputs.Load()
	work, done := in.under(ctx)
	defer done()
	var head policyrev.Head
	if c.loader.Revisions != nil {
		head, err = c.loader.Revisions.PolicyHead(work)
		if err != nil {
			return nil, false, in.ended(ctx, err)
		}
	}
	reads, first, err = c.reloadFrom(work, in, head)
	return reads, first, in.ended(ctx, err)
}

// reloadFrom is reloadUnlocked under in and from head, the committed head it read before it starts
// listing: the head its commit must still find (policyrev.Candidate.Base), and whose sources it
// describes where its own listing differs from them. in is this process's own inputs, or those of
// the candidate it is adopting (SelectPrepared), which become its own only with the set this load
// publishes, so a load that fails changes neither. A described source whose answer the store gave
// from its last result (Lookup.held) is no evidence of a change: where the store did not hold the
// List, the List's entry for it stands, and otherwise it keeps the head's entry (Loader.entryOf),
// present or absent, so held answers alone commit nothing and the set made live is the head. A
// List the store answered from its last result (listAnswer.held) is no listing of the store as it
// is now, so its commit validates nothing: the full-validation observation stays where the last
// List the store did not hold left it, and approvals and releases refuse once that is
// PolicyAgeLimit old (requests). A store holds no last result before its first read, so a load at
// revision 0 never meets a held answer.
func (c *Current) reloadFrom(ctx context.Context, in *inputs, head policyrev.Head) (reads []valueRead, first bool, err error) {
	now := c.now()
	loader := c.loaderOf(in)
	set, answered, err := loader.load(ctx)
	if err != nil {
		return nil, false, err
	}
	recent := maps.Clone(c.recent)
	describes := make(map[string]string, len(recent))
	lag := loader.Store.ListLag()
	for name, at := range recent {
		if now.Sub(at) > lag {
			delete(recent, name)
		} else {
			describes[in.storeID(name)] = name
		}
	}
	bound := loader.Revisions != nil && head.Revision != 0
	var previous map[string]*sourceMetadata
	if bound {
		previous, err = sourcesIn(head)
		if err != nil {
			return nil, false, err
		}
		differing(in, set, previous, describes)
	}
	if err := c.redescribe(ctx, loader, set, c.base, previous, describes, bound, answered.fresh(), recent); err != nil {
		return nil, false, err
	}
	if len(describes) != 0 {
		set = setOf(in.profiles, set)
	}
	if loader.Revisions != nil {
		var candidate policyrev.Candidate
		if candidate, err = c.candidateOf(in, set, head.Revision, now, answered.fresh()); err != nil {
			return nil, false, err
		}
		prepare := c.staged.Load()
		if !prepare {
			set.Head, err = loader.Revisions.CommitPolicyRevision(ctx, candidate)
			prepare = errors.Is(err, policyrev.ErrActivationRequired) && c.base == nil && loader.Activation != nil
			switch {
			case prepare:
				c.stage()
			case err != nil:
				return nil, false, err
			case c.older(set.Head):
				return nil, false, fmt.Errorf("%w: the committed head, revision %d, is older than revision %d, which this process has published", policyrev.ErrHeadMoved, set.Head.Revision, c.base.Head.Revision)
			}
		}
		if prepare {
			if err := c.prepare(ctx, candidate, now); err != nil {
				return nil, false, err
			}
			set.Head = policyrev.Head{}
		}
	}
	first = c.base == nil
	return c.install(in, set, recent, first), first, nil
}

// differing adds to describes each source set observed otherwise than previous, the sources the
// committed head records, and each one of them set did not observe: the source's whole name in the
// store, with the name a session asks for it by, "" for a source no session can name.
func differing(in *inputs, set *Set, previous map[string]*sourceMetadata, describes map[string]string) {
	describe := func(id string) {
		name, ok := NameOfSlug(strings.TrimPrefix(id, in.configuration.Prefix))
		if !ok {
			name = ""
		}
		describes[id] = name
	}
	for id, observation := range set.observed {
		if !sameSource(observation, previous[id]) {
			describe(id)
		}
	}
	for id := range previous {
		if _, exists := set.observed[id]; !exists {
			describe(id)
		}
	}
}

// redescribe describes each source of describes through loader and merges its answer into set,
// whose maps it writes, and into recent, the reread anchors, each name whose answer was, the set
// before it, does not hold. A held answer (Lookup.held) of a bound Current is no evidence of a
// change: listed says set's own entry comes of a List the store did not hold, which then stands,
// and otherwise the source keeps previous' entry, the committed head's (Loader.entryOf).
func (c *Current) redescribe(ctx context.Context, loader Loader, set, was *Set, previous map[string]*sourceMetadata, describes map[string]string, bound, listed bool, recent map[string]time.Time) error {
	for _, id := range slices.Sorted(maps.Keys(describes)) {
		name := describes[id]
		lk, err := loader.loadID(ctx, id, secretstore.ReadOptions{})
		if err != nil {
			return err
		}
		if lk.held && bound {
			if listed {
				continue
			}
			version := ""
			if committed := previous[id]; committed != nil && lk.observed != nil && lk.observed.Source == committed.Source {
				version = lk.version
			}
			if lk, err = loader.entryOf(ctx, id, previous[id], version); err != nil {
				return err
			}
		}
		merge(set, name, id, lk)
		if name != "" && (was == nil || !answers(was, name, id, lk)) {
			recent[name] = c.now()
		}
	}
	return nil
}

// setBase makes set the base. No set is written once it is the base, so another Current may read it
// without mu (based). The caller holds mu.
func (c *Current) setBase(set *Set) {
	c.base = set
	c.based.Store(set)
}

// install makes set, built under in, the policy this process holds, with recent its anchors, and
// publishes it unless this process is staged; then it names the groups set needs to Loader.Groups.
// It answers the value reads set calls for (list). The caller holds mu.
func (c *Current) install(in *inputs, set *Set, recent map[string]time.Time, first bool) []valueRead {
	c.setBase(set)
	c.recent = recent
	reads := c.list(in)
	if !c.staged.Load() {
		c.publish(in, c.withhold(in), first)
		c.warnRedundantProxies()
	}
	if c.loader.Groups != nil {
		names := c.loaderOf(in).effective(set).GroupNames()
		c.loader.Groups.Want(append(names, c.loader.Rosters...))
	}
	return reads
}

// warnRedundantProxies writes ProxyKindRedundantMessage for each profile of the live set whose
// proxy names a kind its source already holds. It skips a name the live set does not serve as a
// profile, so a refusal that runs after the profiles are applied and leaves a name in the list
// writes no line for it and reads no Profile it does not hold.
func (c *Current) warnRedundantProxies() {
	live := c.Get()
	for _, name := range live.redundantProxy {
		served, ok := live.Secrets[name]
		if !ok || served.Profile == nil {
			continue
		}
		slog.Warn(ProxyKindRedundantMessage, "profile", name, "source", served.Profile.Source, "kind", served.Proxy)
	}
}

// catchUpKey is the context key of one operation's catch-up budget (OneCatchUp).
type catchUpKey struct{}

// catchUpBudget is one operation's budget of catch-up full loads: one under each policy this
// process serves while the operation runs. spent is the inputs its last load ran under, so a load
// taken before this process switched to another policy leaves the operation one under that policy,
// and the loads of one operation are no more than the policies it meets.
type catchUpBudget struct{ spent atomic.Pointer[inputs] }

// take spends the load under in, the inputs this process runs under now, and reports false where
// it is spent already.
func (b *catchUpBudget) take(in *inputs) bool { return b.spent.Swap(in) != in }

// OneCatchUp is ctx carrying one operation's budget of a single catch-up full load under each
// policy it meets (catchUpBudget): the one a fenced decision or release takes when the committed
// head is ahead of the set it captured, or holds no full validation of it (CatchUp), and the one a
// partial reread on a pod behind the head may run (RefreshOne). Whichever runs first spends it, so a
// Create whose miss-path reread caught up refuses rather than load a second time under that policy.
// A ctx that already carries a budget is answered as it is, so the nested calls of one operation
// share it.
func OneCatchUp(ctx context.Context) context.Context {
	if _, ok := ctx.Value(catchUpKey{}).(*catchUpBudget); ok {
		return ctx
	}
	return context.WithValue(ctx, catchUpKey{}, new(catchUpBudget))
}

// catchUpBudgetOf is the budget ctx carries (OneCatchUp), or a fresh one for a call no operation's
// budget reaches, so each RefreshOne still runs at most one catch-up under one policy.
func catchUpBudgetOf(ctx context.Context) *catchUpBudget {
	if budget, ok := ctx.Value(catchUpKey{}).(*catchUpBudget); ok {
		return budget
	}
	return new(catchUpBudget)
}

var errCatchUpSpent = fmt.Errorf("%w: this operation has already taken its one catch-up load", ErrPolicyStale)

// CatchUp is a fenced operation's one catch-up full load. The operation found the committed head
// ahead of the set it captured, or no full validation of the head where it needs one, rolled its
// transaction back, and loads once, holding no transaction, before it runs again under the set
// this publishes: so CatchUp never runs while a transaction holds the head's share lock, which a
// commit under the writer lock would wait on. It spends ctx's budget (OneCatchUp), and answers
// ErrPolicyStale, listing nothing, once that is spent. It reads the head under the writer lock
// first. A head no load of this process can reach, of a higher profile generation or of this
// generation with another profile-file or configuration digest, it adopts where this process holds
// it prepared (SelectPrepared), and otherwise answers ErrPolicyStale, listing nothing; where the
// adopted head has no full validation, the load below follows under the adopted policy. A head this
// process already publishes, validated at its revision, is one another operation's catch-up, queued
// ahead of this one on the writer lock, has loaded: CatchUp answers nil, listing nothing, and the
// operation runs again under the published set, fencing it again. The one such head it loads all the
// same is one whose validation is past its limit and came with the switch (agedBeforeSwitch).
// Otherwise it is Refresh from that head: the full load commits over it or confirms it, validating
// it only where the store did not hold its List, publishes the set, and reads the values that set
// calls for, recording them only where the writer lock is free then (lockNow), since the operation
// waits on it. A load whose start head moved meanwhile (policyrev.ErrHeadMoved), and one that
// failed, answer ErrPolicyStale wrapping that error, since the operation still cannot use the head;
// a ctx that ended answers its own error.
//
// Whatever stopped it, a budget spent under the policy before included, it answers nil once this
// process publishes another policy than it did when CatchUp began, switching to it here where the
// head has moved to the one it holds prepared: the operation runs again under that policy, with a
// load of its own there. It writes no LoadFailedMessage line: the operation's refusal reports it. An
// unbound Current has no head to reach and answers ErrPolicyStale.
func (c *Current) CatchUp(ctx context.Context) error {
	if c.Staged() {
		return errStaged
	}
	if c.loader.Revisions == nil {
		return fmt.Errorf("%w: this process holds no committed policy revision", ErrPolicyStale)
	}
	before, budget := c.Get(), catchUpBudgetOf(ctx)
	var reads []valueRead
	var first bool
	err := errCatchUpSpent
	if budget.take(c.inputs.Load()) {
		reads, first, err = c.catchUp(ctx, budget, policyrev.ValidationLimit)
	}
	if err != nil && ctx.Err() == nil {
		switch adopted, adoptErr := c.adoptPrepared(ctx, before); {
		case adopted:
			return nil
		case adoptErr != nil && errors.Is(err, errPassed):
			err = adoptErr
		}
	}
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, ErrPolicyStale):
		return err
	default:
		return fmt.Errorf("%w: its catch-up load: %w", ErrPolicyStale, err)
	}
	_ = c.readValues(ctx, c.lockNow, reads, first, nil, readCause{})
	return nil
}

// catchUp is CatchUp's load under the writer lock: the head, whether this process can reach it
// (reaches) or holds it prepared, whether it already publishes it with a validation it can use, one
// younger than limit where it came with the switch, and otherwise the full load from it, which a
// head that passes this process's inputs meanwhile ends (errPassed). The load spends budget under
// the inputs it runs under.
func (c *Current) catchUp(ctx context.Context, budget *catchUpBudget, limit time.Duration) ([]valueRead, bool, error) {
	c.endPassedAtHead(ctx)
	if err := c.lock(ctx); err != nil {
		return nil, false, err
	}
	defer c.unlock()
	head, err := c.loader.Revisions.PolicyHead(ctx)
	if err != nil {
		return nil, false, err
	}
	var adopted []valueRead
	if !c.reaches(head) {
		selected, reads, err := c.selectPreparedUnlocked(ctx, head)
		switch {
		case err != nil:
			return nil, false, err
		case !selected:
			in := c.inputs.Load()
			return nil, false, fmt.Errorf("%w: the head's profile generation %d (file %s, configuration %s) is one this process, at generation %d (file %s, configuration %s), cannot reach",
				ErrPolicyStale, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest,
				in.profiles.Generation(), in.profiles.FileDigest(), in.configurationDigest)
		}
		adopted = reads
		// The adoption can itself have committed a revision, so the load below starts from the head
		// as it is now.
		if head, err = c.loader.Revisions.PolicyHead(ctx); err != nil {
			return nil, false, err
		}
	}
	if c.base.Head.Revision == head.Revision && head.ValidatedRevision == head.Revision && !c.agedBeforeSwitch(head, limit) {
		return adopted, false, nil
	}
	in := c.inputs.Load()
	budget.spent.Store(in)
	work, done := in.under(ctx)
	defer done()
	reads, first, err := c.reloadFrom(work, in, head)
	return reads, first, in.ended(ctx, err)
}

// PublishesHead reports whether the set this process publishes is at the committed head's
// revision, validated or not. It reads the head's identity, lists nothing, takes no writer lock
// and spends no catch-up budget (OneCatchUp). A fenced operation that needs no full validation of
// the head (requests' fence, for an operation that is neither an approval nor a release) and that
// captured an older set runs again under the published set where this answers true: a reread,
// such as one a peer's fan-out drives, has already brought this process to the head's revision,
// and a catch-up load (CatchUp) would only validate a head that operation does not need
// validated. An unbound Current has no head and answers false.
func (c *Current) PublishesHead(ctx context.Context) (bool, error) {
	if c.loader.Revisions == nil {
		return false, nil
	}
	head, err := c.loader.Revisions.PolicyIdentity(ctx)
	if err != nil {
		return false, err
	}
	return c.Get().Head.Revision == head.Revision, nil
}

// CommittedHead reads the committed head's identity (Revisions.PolicyIdentity). It takes no
// writer lock, lists nothing and spends no catch-up budget, so a caller outside a transaction can
// ask whether the policy it captured is still the head. An unbound Current, one with no Revisions,
// answers the zero Head and no error.
func (c *Current) CommittedHead(ctx context.Context) (policyrev.Head, error) {
	if c.loader.Revisions == nil {
		return policyrev.Head{}, nil
	}
	return c.loader.Revisions.PolicyIdentity(ctx)
}

// ErrValueUnchecked is a reread (RefreshOne) that merged what it read of the secret's metadata
// into the live policy and whose value read did not finish, since its context ended first. It
// wraps that context's error, so errors.Is matches context.Canceled or context.DeadlineExceeded
// on it too.
var ErrValueUnchecked = errors.New("the reread merged the secret's tags, and its context ended before its value read was recorded")

// ErrWordNameUnread is a reread (RefreshOne) of a name of an access word's shape that merged the
// word's App into the live policy and whose own read of that name then failed. ErrValueUnchecked
// does not say it, since it says that a context ended during a value read, and this is a store
// call for the name that failed, or a wait for the writer lock that ended, after the App's
// reread had published. It wraps that failure, so errors.Is matches it too. A caller that tells
// the other pods of a reread that merged (the reread route) tells them of this one, since the
// App's new state is live here.
var ErrWordNameUnread = errors.New("the reread merged the word's App, and its read of the word's own name then failed")

// RefreshOne rereads name alone (Loader.LoadOne) and merges the answer into the live policy: a
// served secret replaces or adds name, a refused one takes it out of what is served and records
// its refusal, and an absent one takes it out of both. Every other name stays as the live policy
// had it. A failed read leaves the live policy as it was and writes nothing, but for a word's
// App that the reread merged before the read of the word's own name failed (ErrWordNameUnread,
// below), and a name no secret can carry is ErrNameInvalid before the writer lock (CheckName). A
// reread that finds what the
// live policy already held - the same secret served at the same value version, the same refusal,
// or neither - changes nothing and writes nothing; one that changes it is published (publish) and
// writes the lines that change calls for. Refresh keeps a reread for the store's ListLag only when
// it changed the live answer, as Refresh does for its own re-describes: a reread that confirms
// what the live policy already held settled nothing a lagging listing could undo, and anyone may
// ask for a reread, so anchoring it would let each one cost every reload in the next ListLag a
// describe under the writer lock (on Secret Manager, two metadata reads from a quota the whole
// project shares). A served name found absent is a change and is kept, so a lagging listing
// cannot bring back a deleted secret; a secret created and deleted before any read served it can
// still show from a lagging listing until ListLag has passed. A refusal the reread changed is kept
// the same way, so a lagging listing does not undo a reason the reread settled and write the line
// back.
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
// absent, and never the App's own lookup. The value read waits for
// the writer lock to record that read only while ctx lives, and records nothing once ctx has
// ended: a caller may be waiting on it, and a reread nobody waits on is bounded by ctx's own
// deadline. When ctx ends before that read is recorded - its Store.Read cut
// short, or its wait for the writer lock - the reread has merged what it read, and its value read
// did not finish: RefreshOne answers ErrValueUnchecked wrapping ctx's error, with a Lookup that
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
func (c *Current) RefreshOne(ctx context.Context, name string) (Lookup, error) {
	return c.refresh(ctx, name, secretstore.ReadOptions{})
}

// ConfirmedVersion returns the fresh version of a served secret when the caller may use it.
func (c *Current) ConfirmedVersion(ctx context.Context, name string, lk Lookup, mayUse func(*Set, []string) (bool, error)) (string, error) {
	set, err := c.AtHeadGeneration(ctx)
	if err != nil {
		return "", err
	}
	reader, ok := set.Store().(secretstore.VersionedReader)
	if !ok || !lk.Served || lk.version == "" {
		return "", nil
	}
	names := []string{name}
	if _, served := set.Secrets[name]; !served {
		names = set.ProfilesOf(name)
	}
	var candidates []string
	for _, candidate := range names {
		if served, ok := set.Secrets[candidate]; ok && served.Source == lk.Secret.Source && set.ValueVersion(candidate) == lk.version {
			candidates = append(candidates, candidate)
		}
	}
	if len(candidates) == 0 {
		return "", nil
	}
	allowed, err := mayUse(set, candidates)
	if err != nil || !allowed {
		return "", err
	}
	var version string
	if lk.readInputs == set.in {
		version = lk.readVersion
	}
	if version == "" {
		_, source, _, err := ParseTypeSource(lk.Secret.Source)
		if err != nil {
			return "", err
		}
		c.loader.StoreReads.Inc(readValue)
		_, version, err = reader.ReadVersion(ctx, source, lk.version, secretstore.ReadOptions{})
		if err != nil {
			return "", err
		}
	}
	holds, err := c.HoldsGeneration(ctx, set.Head)
	if err != nil || !holds {
		return "", err
	}
	if err := c.lock(ctx); err != nil {
		return "", err
	}
	defer c.unlock()
	if c.Get() != set {
		return "", nil
	}
	stored, _ := rereadSource(set.profiles, name)
	state := c.values[stored]
	if state == nil || state.refused || state.decoded != state.listed || state.decoded.version != lk.version {
		return "", nil
	}
	return version, nil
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

// refresh is RefreshOne, its Describe asked with opts. A reread that found a head this process
// does not reach, or that such a head ended (errPassed), runs again, whole, once this process has
// adopted that head: under the adopted profiles file name can be a profile, or a word, of another
// source. The runs share one catch-up budget (OneCatchUp), and each one again needs a switch.
func (c *Current) refresh(ctx context.Context, name string, opts secretstore.ReadOptions) (Lookup, error) {
	if c.Staged() {
		return Lookup{}, errStaged
	}
	if err := c.CheckName(name); err != nil {
		return Lookup{}, err
	}
	ctx = OneCatchUp(ctx)
	before := c.Get()
	for {
		served := c.Get()
		lk, err := c.refreshOne(ctx, name, opts)
		if errors.Is(err, ErrPolicyStale) || errors.Is(err, policyrev.ErrConfiguration) {
			switch adopted, adoptErr := c.adoptPrepared(ctx, served); {
			case adopted:
				continue
			case adoptErr != nil && ctx.Err() != nil:
				err = ctx.Err()
			case adoptErr != nil:
				err = fmt.Errorf("%w: adopting the policy this process holds prepared: %w", ErrPolicyStale, adoptErr)
			}
		}
		lk.Moved = c.movedByReread(name, before)
		return lk, err
	}
}

// refreshOne is RefreshOne for a name CheckName passed, but for Moved, its Describes asked with
// opts.
func (c *Current) refreshOne(ctx context.Context, name string, opts secretstore.ReadOptions) (Lookup, error) {
	read, profile := rereadSource(c.Get().profiles, name)
	budget := catchUpBudgetOf(ctx)
	lk, err := c.rereadAndRead(ctx, read, opts, budget)
	if err != nil {
		return Lookup{}, err
	}
	live := c.Get()
	if profile {
		if got := profileLookup(live, name); got.Served || got.Reason != "" {
			if got.Secret.Source == lk.Secret.Source && got.version == lk.version {
				got.readVersion, got.readInputs = lk.readVersion, lk.readInputs
			}
			return got, nil
		}
		if refusal, refused := live.Refused[c.storeID(read)]; refused {
			return Lookup{Reason: refusal.Reason, Owner: refusal.Owner}, nil
		}
		own, err := c.rereadAndRead(ctx, name, opts, budget)
		if err != nil && !errors.Is(err, ErrValueUnchecked) {
			err = fmt.Errorf("%w: %w", ErrWordNameUnread, err)
		}
		return own, err
	}
	if lk.Served {
		if refusal, refused := live.Refused[c.storeID(name)]; refused {
			return Lookup{Reason: refusal.Reason, Owner: refusal.Owner}, nil
		}
		if refusal, refused := live.profileRefused[name]; refused {
			return Lookup{Reason: refusal.Reason, Owner: refusal.Owner}, nil
		}
	}
	return lk, nil
}

// rereadAndRead is reread of name and the value read it calls for (readValues), on ctx, that read
// being a reread of name to a parked check of its value (mayCheck): the reread's Lookup once both
// are recorded; its error where the reread merged nothing; and ErrValueUnchecked wrapping ctx's
// error where the reread merged and the value read was cut.
func (c *Current) rereadAndRead(ctx context.Context, name string, opts secretstore.ReadOptions, budget *catchUpBudget) (Lookup, error) {
	lk, reads, err := c.reread(ctx, name, opts, budget)
	if err != nil {
		return Lookup{}, err
	}
	if err := c.readValues(ctx, func() error { return c.lock(ctx) }, reads, false, &lk, readCause{reread: name}); err != nil {
		return Lookup{}, fmt.Errorf("%w: %w", ErrValueUnchecked, err)
	}
	return lk, nil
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

// reread is RefreshOne up to its value read, under the writer lock: the reread, its Describe asked
// with opts, its merge into base and the publish of a change, answering the reread's Lookup and
// the value read it calls for (listOne), if any. A reread whose candidate differs from the head
// takes its catch-up load only while budget is unspent, and spends it; once it is spent it answers
// ErrPolicyStale. A bound reread that changed nothing and reads the head at the revision this
// process published commits nothing, and it publishes only where that head's validation pair moved.
// A bound reread whose answer the store gave from its last result (Lookup.held), as every
// RefreshUnserved answer on a store with a request budget is, changes nothing: it takes the entry
// the published set holds, and a head past that set is reached only through the catch-up load,
// whose held answers keep the head's entries (reloadFrom). A head that moves to the policy this
// process holds prepared ends it (errPassed).
func (c *Current) reread(ctx context.Context, name string, opts secretstore.ReadOptions, budget *catchUpBudget) (Lookup, []valueRead, error) {
	c.endPassedAtHead(ctx)
	if err := c.lock(ctx); err != nil {
		return Lookup{}, nil, err
	}
	defer c.unlock()
	in := c.inputs.Load()
	work, done := in.under(ctx)
	defer done()
	lk, reads, err := c.rereadUnder(work, in, name, opts, budget)
	return lk, reads, in.ended(ctx, err)
}

// rereadUnder is reread under in, this process's own inputs, for a caller that holds the writer
// lock.
func (c *Current) rereadUnder(ctx context.Context, in *inputs, name string, opts secretstore.ReadOptions, budget *catchUpBudget) (Lookup, []valueRead, error) {
	lk, err := c.loaderOf(in).loadOne(ctx, name, opts)
	if err != nil {
		return Lookup{}, nil, err
	}
	id := in.storeID(name)
	if lk.held && c.loader.Revisions != nil && c.base.Head.Revision != 0 {
		lk = entryIn(c.base, name, id)
	}
	changed := !answers(c.base, name, id, lk)
	recent, set := c.recent, c.base
	if changed {
		recent = maps.Clone(c.recent)
		recent[name] = c.now()
		merged := *c.base
		merged.Secrets, merged.Refused, merged.Pending = maps.Clone(c.base.Secrets), maps.Clone(c.base.Refused), maps.Clone(c.base.Pending)
		merged.versions, merged.observed = maps.Clone(c.base.versions), maps.Clone(c.base.observed)
		merge(&merged, name, id, lk)
		set = setOf(in.profiles, &merged)
	}
	stale := func(err error) (Lookup, []valueRead, error) {
		c.recent = recent
		return Lookup{}, nil, err
	}
	moved := false
	if c.loader.Revisions != nil {
		head, err := c.loader.Revisions.PolicyIdentity(ctx)
		if err != nil {
			return Lookup{}, nil, err
		}
		if !c.sameConfiguration(head) {
			return stale(ErrPolicyStale)
		}
		if changed || head.Revision != c.base.Head.Revision {
			candidate, err := revisionCandidate(in, set)
			if err != nil {
				return Lookup{}, nil, err
			}
			candidate.Base = c.base.Head.Revision
			if head.Revision == c.base.Head.Revision {
				head, err = c.loader.Revisions.CommitPolicyRevision(ctx, candidate)
			}
			if errors.Is(err, policyrev.ErrConfiguration) || errors.Is(err, policyrev.ErrIncomplete) {
				return stale(ErrPolicyStale)
			}
			if errors.Is(err, policyrev.ErrHeadMoved) {
				head, err = c.loader.Revisions.PolicyIdentity(ctx)
			}
			if err != nil {
				return Lookup{}, nil, err
			}
			if !c.sameConfiguration(head) {
				return stale(ErrPolicyStale)
			}
			if candidate.SnapshotDigest != head.SnapshotDigest {
				if !budget.take(in) {
					return stale(ErrPolicyStale)
				}
				beforeRecent := c.recent
				c.recent = recent
				reads, _, err := c.reloadUnlocked(ctx)
				if errors.Is(err, policyrev.ErrHeadMoved) {
					err = ErrPolicyStale
				}
				if err != nil && !errors.Is(err, ErrPolicyStale) {
					c.recent = beforeRecent
				}
				if err != nil {
					return Lookup{}, nil, err
				}
				lk = entryIn(c.base, name, id)
				return lk, reads, nil
			}
		}
		if c.older(head) {
			return stale(fmt.Errorf("%w: the committed head, revision %d, is older than revision %d, which this process has published", ErrPolicyStale, head.Revision, c.base.Head.Revision))
		}
		moved = head.Revision != c.base.Head.Revision || head.ValidatedRevision != c.base.Head.ValidatedRevision || !head.ValidatedAt.Equal(c.base.Head.ValidatedAt)
		adopted := *set
		set = &adopted
		set.Head = head
	}
	c.setBase(set)
	c.recent = recent
	read, unread := c.listOne(in, name)
	if changed || moved {
		c.publish(in, c.withhold(in), false)
	}
	if !unread {
		return lk, nil, nil
	}
	return lk, []valueRead{read}, nil
}

// entryIn is the Lookup set records for name, whose whole name in the store is id: the secret it
// serves at its value's version, its refusal, its wait for a value, or absent, with set's
// observation of the source.
func entryIn(set *Set, name, id string) Lookup {
	observed := set.observed[id]
	if secret, served := set.Secrets[name]; served {
		return Lookup{Secret: secret, Served: true, version: set.versions[name], observed: observed}
	}
	if refusal, refused := set.Refused[id]; refused {
		return Lookup{Reason: refusal.Reason, Owner: refusal.Owner, detail: refusal.Detail, supersededBy: refusal.SupersededBy, observed: observed}
	}
	if waiting, pending := set.Pending[id]; pending {
		return Lookup{Reason: ReasonPendingValue, Owner: waiting.Owner, created: waiting.Created, supersededBy: waiting.SupersededBy, observed: observed}
	}
	return Lookup{Reason: ReasonAbsent, observed: observed}
}

// CheckName answers ErrNameInvalid for a name no secret under the prefix can carry (free text, or
// one whose Secrets Manager name would pass its length limit) and nil for any other, by the rule
// LoadOne applies, so a caller refuses such a name before it waits on mu or spends a reread.
func (c *Current) CheckName(name string) error {
	_, _, err := c.loaderOf(c.inputs.Load()).secretName(name)
	return err
}

// storeID is the whole name in the store of the secret a session asks for as name, under the
// inputs this process serves (inputs.storeID): the key its refusal has in Set.Refused. It takes
// no lock, since the holder it reads is immutable.
func (c *Current) storeID(name string) string { return c.inputs.Load().storeID(name) }

// PendingValue reports whether set holds the secret a session asks for as name waiting for its
// first value (Set.Pending, ReasonPendingValue), not served, and still waiting by c's clock
// (pendingAt), which c's loads and rereads weigh it by too (NewCurrent): a request for it is refused
// ErrPendingValue rather than ErrUnknownSecret. The age is checked here, not only at load, so a set
// no load or reread has replaced since (a reread the miss-path limit refused, or one that failed)
// stops answering pending at the window, as the policy's own reason would. name is read under the
// inputs set was loaded under, whose prefix its entries are keyed by, and under c's own for a set
// no Current published.
func (c *Current) PendingValue(set *Set, name string) bool {
	in := set.in
	if in == nil {
		in = c.inputs.Load()
	}
	if _, served := set.Secrets[name]; served {
		return false
	}
	_, id, err := c.loaderOf(in).secretName(name)
	if err != nil {
		return false
	}
	waiting, ok := set.Pending[id]
	return ok && pendingAt(waiting.Created, c.now())
}

// merge sets name, whose whole name in the store is id, in set's maps as lk found it: the served
// secret or no entry in Secrets, its value's version or no entry in versions, its refusal or no
// entry in Refused, and its wait for a value or no entry in Pending. set's Version is not
// recomputed.
func merge(set *Set, name, id string, lk Lookup) {
	if set.observed == nil {
		set.observed = make(map[string]*sourceMetadata)
	}
	if lk.observed == nil {
		delete(set.observed, id)
	} else {
		set.observed[id] = lk.observed
	}
	if lk.Served {
		set.Secrets[name] = lk.Secret
	} else {
		delete(set.Secrets, name)
	}
	if lk.version != "" {
		set.versions[name] = lk.version
	} else {
		delete(set.versions, name)
	}
	if refusal := lk.refusal(); refusal.Reason != "" {
		set.Refused[id] = refusal
	} else {
		delete(set.Refused, id)
	}
	if lk.Reason == ReasonPendingValue {
		if set.Pending == nil {
			set.Pending = map[string]Pending{}
		}
		set.Pending[id] = lk.pending()
	} else {
		delete(set.Pending, id)
	}
}

// answers reports whether set already answers name, whose whole name in the store is id, as lk
// does: the same secret served at the same value version, the same refusal, the same wait for a
// value, or none of them.
func answers(set *Set, name, id string, lk Lookup) bool {
	secret, served := set.Secrets[name]
	return served == lk.Served && secret == lk.Secret && set.versions[name] == lk.version && set.Refused[id] == lk.refusal() && set.Pending[id] == lk.pending() && sameSource(set.observed[id], lk.observed)
}

// list records, for each type secret base serves, the key a read of its value decodes under now
// (listOne), forgets every name base does not serve, with any refusal of its value, and answers
// a read for each secret whose value this pod has not decoded under that key, in name order. in is
// the inputs base was loaded under. The caller holds mu.
func (c *Current) list(in *inputs) []valueRead {
	for name := range c.values {
		if _, served := c.base.Secrets[name]; !served {
			delete(c.values, name)
		}
	}
	var reads []valueRead
	for name := range c.base.Secrets {
		if read, unread := c.listOne(in, name); unread {
			reads = append(reads, read)
		}
	}
	slices.SortFunc(reads, func(a, b valueRead) int { return strings.Compare(a.name, b.name) })
	return reads
}

// settled reports whether each type secret's value is decoded at the version last listed, or is of
// reads, which its caller is about to read, and none is refused. The caller holds mu.
func (c *Current) settled(reads []valueRead) bool {
	for name, state := range c.values {
		reading := slices.ContainsFunc(reads, func(read valueRead) bool { return read.name == name })
		if state.refused || state.decoded != state.listed && !reading {
			return false
		}
	}
	return true
}

// listOne is list for name alone: it records the version and type base lists for it as
// the key a read of its value decodes under, or forgets it when base serves it as no type secret
// or not at all, and answers the read of its value, with true, when this pod has not decoded the
// value under that key. in is as in list. The caller holds mu.
func (c *Current) listOne(in *inputs, name string) (valueRead, bool) {
	secret, served := c.base.Secrets[name]
	secretType, source, minted, err := ParseTypeSource(secret.Source)
	if !served || !minted || err != nil {
		delete(c.values, name)
		return valueRead{}, false
	}
	key := valueKey{version: c.base.versions[name], secretType: secretType}
	state, known := c.values[name]
	if !known {
		state = &valueState{}
		c.values[name] = state
	}
	state.listed = key
	if state.decoded == key {
		return valueRead{}, false
	}
	return valueRead{name: name, in: in, source: source, key: key}, true
}

// readValues reads each value reads names through the store it was listed from (Store.Read, counted
// as read=value), on ctx, and decodes it under its type (DecodeValue), dropping the value at
// once; the reads are made without the writer lock. The read cause determines when a parked check can run. A read that fails once ctx has ended stops
// them: it and the reads after it record nothing, and the next load or reread makes them again.
// It then takes the writer lock by lock to record the reads it finished. The background reload
// waits on ctx without its cancellation, so it records what it read however ctx ends: no caller
// waits on it. RefreshOne waits on ctx itself, as the reread before it did and as RefuseValue does,
// so a reread whose caller has gone does not wait out a reload stuck on a store that does not
// answer. An operation that caught up or switched (CatchUp, SelectPrepared) does not wait at all
// (lockNow): the policy it goes on under is published by then, and a reload can hold the lock for
// longer than the operation has. Where the lock is not taken nothing is recorded: each secret keeps
// the state it had, and the version it read, still not decoded, is read again at the next load or
// reread. It answers ctx's error when ctx cut a read short, and lock's when the lock was not
// taken, and nil once it has recorded every read it was handed. Holding the lock, it
// records each outcome this process still runs under the inputs of, since another store's versions
// can be spelt alike, and whose key is still the one listed (a load or reread since that lists
// another reads that itself):
//   - the decoder refuses the value, or the store answers a value that is not text
//     (secretstore.ErrValueNotText), which no mint could use either, or the loader's check of a
//     decoded value refuses it as a stored value or as one the deployment does not bind
//     (Loader.CheckValue): the secret's value is refused at that version, and the set made live
//     leaves the secret out under ReasonValueMalformed (withhold), which publish writes as one
//     RefusedMessage line, marked first_load when first;
//   - the value decodes, and the loader's check passes: any refusal of the value ends, which
//     publish writes as one ServableMessage line;
//   - the read fails (a permission, a timeout, the store's own failure), or the loader's check
//     fails for any other reason than the stored value or the binding (an upstream that refused or
//     did not answer), or the check of the App and key version a github-app-kms value names is
//     parked and no try of it is due, so no check runs (mayCheck, errCheckParked): nothing is
//     decoded, and the secret keeps the state it had, but for a refusal of another version than
//     the one read, which ends, since a new version was listed. The first failure of a run writes
//     ValueReadFailedMessage, and the read that succeeds after it ValueReadRecoveredMessage. A
//     failure recorded after a read of the same key succeeded - a reload and a reread that read it
//     at once - is stale and records nothing: that key is decoded, so no later read would come to
//     end the failure it would start.
func (c *Current) readValues(ctx context.Context, lock func() error, reads []valueRead, first bool, reread *Lookup, cause readCause) error {
	if len(reads) == 0 {
		return nil
	}
	var cut error
	outcomes := make([]valueOutcome, 0, len(reads))
	for _, read := range reads {
		c.loader.StoreReads.Inc(readValue)
		value, version, err := c.readValue(ctx, read)
		if err != nil && ctx.Err() != nil {
			cut = ctx.Err()
			break
		}
		outcome := valueOutcome{valueRead: read, version: version}
		switch {
		case errors.Is(err, secretstore.ErrValueNotText):
			outcome.refused, outcome.why = true, secretstore.ErrValueNotText.Error()
		case err != nil:
			outcome.err = err
		default:
			outcome.refused, outcome.why, outcome.err = c.decode(ctx, read, value, cause)
		}
		if outcome.err != nil && ctx.Err() != nil {
			cut = ctx.Err()
			break
		}
		outcomes = append(outcomes, outcome)
	}
	if len(outcomes) == 0 {
		return cut
	}
	if err := lock(); err != nil {
		return err
	}
	defer c.unlock()
	in := c.inputs.Load()
	changed := false
	for _, o := range outcomes {
		state, known := c.values[o.name]
		if o.in != in || !known || state.listed != o.key || (o.err != nil && state.decoded == o.key) {
			continue
		}
		id := in.storeID(o.name)
		if o.err != nil {
			if !state.failing {
				slog.Warn(ValueReadFailedMessage, "name", id, "version", o.key.version, "error", o.err)
				state.failing = true
			}
			if state.refused && state.refusedAt != o.key.version {
				state.refused, state.why, changed = false, "", true
			}
			continue
		}
		if state.failing {
			slog.Info(ValueReadRecoveredMessage, "name", id, "version", o.key.version)
			state.failing = false
		}
		state.decoded = o.key
		if state.refused != o.refused || state.why != o.why {
			changed = true
		}
		state.refused, state.refusedAt, state.why = o.refused, o.key.version, o.why
		if reread != nil && !o.refused && o.key.version == reread.version &&
			TypeSource(o.key.secretType, o.source) == reread.Secret.Source {
			reread.readVersion, reread.readInputs = o.version, o.in
		}
	}
	if changed && !c.staged.Load() {
		c.publish(in, c.withhold(in), first)
	}
	return cut
}

func (c *Current) readValue(ctx context.Context, read valueRead) (value, version string, err error) {
	opts := secretstore.ReadOptions{}
	if reader, ok := read.in.store.(secretstore.VersionedReader); ok {
		return reader.ReadVersion(ctx, read.source, read.key.version, opts)
	}
	value, err = read.in.store.Read(ctx, read.source, opts)
	return value, "", err
}

// decode decodes value, read for read by cause, under its type (DecodeValue), and checks a value
// that decodes against its upstream where the loader checks values (Loader.CheckValue): whether
// the value is refused, and why; or else the check's failure for any cause but the stored value or
// the deployment's binding, which readValues records as a read that failed. A github-app-kms value
// whose App and key version's check is parked is checked only where mayCheck finds a try due, told
// whether a check of them passed elsewhere in the process (Loader.ValueChecked), and otherwise
// decode asks nothing and answers errCheckParked; each check of one it records (checked).
func (c *Current) decode(ctx context.Context, read valueRead, value string, cause readCause) (refused bool, why string, err error) {
	if err := DecodeValue(read.key.secretType, value); err != nil {
		return true, err.Error(), nil
	}
	if c.loader.CheckValue == nil {
		return false, "", nil
	}
	spend, _ := TrimLineEnding(value)
	check, capped := appCheckOf(read.key.secretType, spend)
	passed := capped && c.loader.ValueChecked != nil && c.loader.ValueChecked(read.key.secretType, spend)
	if capped && !c.mayCheck(check, read.name, cause, passed) {
		return false, "", errCheckParked
	}
	err = c.loader.CheckValue(ctx, read.name, read.key.secretType, spend)
	if capped {
		c.checked(check, read.name, err, ctx.Err() != nil)
	}
	switch {
	case err == nil:
		return false, "", nil
	case errors.Is(err, secrets.ErrMintStoredValue), errors.Is(err, secrets.ErrMintNotBound):
		return true, err.Error(), nil
	default:
		return false, "", err
	}
}

// appCheckOf is the App and Cloud KMS key version a value of secretType names, with true, for a
// github-app-kms value, whose check asks GitHub; the check of a value of any other type runs at
// each read that needs it, as it asks GitHub nothing.
func appCheckOf(secretType, value string) (appCheck, bool) {
	if secretType != TypeGitHubAppKMS {
		return appCheck{}, false
	}
	parsed, err := secrets.ParseValue(secretType, value)
	if err != nil {
		return appCheck{}, false
	}
	return appCheck{app: parsed.GitHubAppKMS.AppID, keyVersion: parsed.GitHubAppKMS.KeyVersion}, true
}

// mayCheck reports whether the check of the App and key version check holds, for the secret name
// whose value a read by cause found, runs now, and records the moment and the published set's
// Version as the run's latest try when it does. A check whose run has not parked runs. So does the
// first of a secret whose own check of it has not failed, since only its check refuses a secret the
// deployment does not bind (secrets.ErrMintNotBound); it records no try, so a secret that asks
// GitHub nothing moves no try of the parked check. Otherwise the check is parked. It runs at once
// where passed says a check of the same App and key version passed elsewhere in the process since,
// which check asks GitHub nothing, and at a load within parkedCheckHourly of the park whose
// published Version differs from the one at its last try, so each new Version wakes one try. Else
// it runs at most once each parkedCheckEvery: at the first load or reread within parkedCheckHourly
// of the park, and after that at a staged broker's load, a load whose published Version differs
// from the one at its last try, or a reread of name; and at Activate's re-check once, whenever its
// last try ran.
func (c *Current) mayCheck(check appCheck, name string, cause readCause, passed bool) bool {
	now, version := c.now(), c.Get().Version
	c.checksMu.Lock()
	defer c.checksMu.Unlock()
	run := c.checks[check]
	if run == nil {
		run = &appCheckRun{names: map[string]bool{}}
		c.checks[check] = run
	}
	if !run.parkedAt.IsZero() && run.names[name] {
		switch {
		case passed:
		case cause.activation != nil:
			if cause.activation[check] {
				return false
			}
			cause.activation[check] = true
		case cause.reread == "" && version != run.version && now.Sub(run.parkedAt) <= parkedCheckHourly:
		case now.Sub(run.triedAt) < parkedCheckEvery:
			return false
		case now.Sub(run.parkedAt) > parkedCheckHourly && !c.staged.Load() && cause.reread != name && version == run.version:
			return false
		}
	}
	if !run.parkedAt.IsZero() && !run.names[name] {
		return true
	}
	run.triedAt, run.version = now, version
	return true
}

// checked records what a check of the App and key version check holds, which mayCheck let run for
// the secret name, came to: one that passes, or that GitHub refuses (secrets.ErrMintStoredValue),
// ends the run; one that refuses the secret's binding (secrets.ErrMintNotBound) asked GitHub
// nothing and leaves it; one its context cut short records nothing, as readValues records nothing
// of it; and any other failure is one more of the run, which parks at its appCheckFailures-th and
// writes ValueCheckParkedMessage.
func (c *Current) checked(check appCheck, name string, err error, cut bool) {
	c.checksMu.Lock()
	defer c.checksMu.Unlock()
	switch {
	case err == nil, errors.Is(err, secrets.ErrMintStoredValue):
		delete(c.checks, check)
		return
	case cut, errors.Is(err, secrets.ErrMintNotBound):
		return
	}
	run := c.checks[check]
	if run == nil {
		run = &appCheckRun{names: map[string]bool{}, triedAt: c.now()}
		c.checks[check] = run
	}
	run.failed++
	run.names[name] = true
	if run.failed < appCheckFailures || !run.parkedAt.IsZero() {
		return
	}
	run.parkedAt = c.now()
	slog.Warn(ValueCheckParkedMessage, "name", c.storeID(name), "app", check.app, "kms_key_version", check.keyVersion, "error", err,
		"next_try", run.triedAt.Add(parkedCheckEvery), "hourly_until", run.parkedAt.Add(parkedCheckHourly))
}

// recheckParked is Activate's last read before the process serves: it reads the value of each
// secret whose check of a parked App and key version failed, where this pod has not decoded it,
// and checks each such App and key version once, whenever its last check ran (readValues,
// mayCheck), so a staged process whose checks parked serves a value checked at its activation.
// ctx ending cuts it short, and the reads it cut are made at the next load or reread.
func (c *Current) recheckParked(ctx context.Context) {
	c.checksMu.Lock()
	var names []string
	for _, run := range c.checks {
		if !run.parkedAt.IsZero() {
			names = slices.AppendSeq(names, maps.Keys(run.names))
		}
	}
	c.checksMu.Unlock()
	if len(names) == 0 || c.lock(ctx) != nil {
		return
	}
	slices.Sort(names)
	var reads []valueRead
	in := c.inputs.Load()
	for _, name := range slices.Compact(names) {
		if read, unread := c.listOne(in, name); unread {
			reads = append(reads, read)
		}
	}
	c.unlock()
	_ = c.readValues(ctx, func() error { return c.lock(ctx) }, reads, false, nil, readCause{activation: map[appCheck]bool{}})
}

// RefuseValue refuses the value of the type secret name at version, read as type, as
// a load's decode refuses one (ReasonValueMalformed): the mint path calls it when
// secrets.ParseValue refused the value a release read, with the version the live policy listed
// for name when that release read it (Set.ValueVersion), the type that release decoded it under,
// and the minter's error, the refusal's Detail, which never quotes the value; so a pod whose own
// load could not read the value refuses the secret from its first mint. A key that is no longer
// the one listed - a load or reread has listed a new value since, or a retag a new type for the
// same value - is not refused, since that key is decoded afresh; nor is a name Current holds no
// type secret for. A secret it newly refuses, or refuses for other words, is published, writing
// one RefusedMessage line. It waits on the writer lock for as long as ctx lives: the release
// gives it its request's bound without its caller's cancellation, so a release whose caller has
// gone still marks the value, and one past its bound marks nothing, leaving the next mint of the
// secret, or the next load that reads a new version, to mark it then.
func (c *Current) RefuseValue(ctx context.Context, name, version, secretType string, cause error) {
	name, _ = c.Get().profiles.SourceOf(name)
	if c.lock(ctx) != nil {
		return
	}
	defer c.unlock()
	state, known := c.values[name]
	if !known || state.listed != (valueKey{version: version, secretType: secretType}) {
		return
	}
	why := ""
	if cause != nil {
		why = cause.Error()
	}
	was, wasWhy := state.refused, state.why
	state.refused, state.refusedAt, state.why = true, version, why
	if (!was || wasWhy != why) && !c.staged.Load() {
		in := c.inputs.Load()
		c.publish(in, c.withhold(in), false)
	}
}

// withhold is base as Current serves it under in: each type secret whose value is refused
// (valueState.refused) taken out of Secrets and put in Refused under ReasonValueMalformed, with
// its owner tag, and then the profiles applied (Profiles.apply), with none refused too, so every
// set the four publishes make live (reload, reread, readValues and RefuseValue) holds them, and a
// profile of a source whose value is refused is refused with that source's reason. The caller
// holds mu.
func (c *Current) withhold(in *inputs) *Set {
	set := c.base
	var served map[string]Secret
	var refused map[string]Refusal
	for name, state := range c.values {
		secret, held := c.base.Secrets[name]
		if !state.refused || !held {
			continue
		}
		if served == nil {
			served = maps.Clone(c.base.Secrets)
			refused = make(map[string]Refusal, len(c.base.Refused)+1)
			maps.Copy(refused, c.base.Refused)
		}
		delete(served, name)
		refused[in.storeID(name)] = Refusal{Reason: ReasonValueMalformed, Owner: secret.Owner, Detail: state.why, SupersededBy: secret.SupersededBy}
	}
	if served != nil {
		withheld := *c.base
		withheld.Secrets, withheld.Refused = served, refused
		set = setOf(in.profiles, &withheld)
	}
	return c.loaderOf(in).effective(set)
}

// publish makes next the live policy, first writing a line for each secret whose state next
// changes from the live one's, in the order of the secrets' whole names in the store, so whoever
// reads next has had its lines written already; the writer lock is held, so the lines of two sets
// come in the order the sets do. first is the pod's first load, every line of which says so
// (first_load). A secret next refuses and live did not writes RefusedMessage, and one next
// refuses for another reason than live did writes it with was. One live refused and next does not
// writes ServableMessage, with now=servable when next serves it, now=pending when next holds it
// waiting for its value, and now=absent when next neither serves, refuses nor holds it, which is a
// secret gone from the store. A secret next holds waiting for its value (Set.Pending) that live
// neither held so nor refused writes PendingMessage, once: the loads that find it still waiting
// write nothing, nor does its value landing, since a secret coming to be served writes no line,
// nor its leaving the store. A secret refused for the reason live held writes nothing, whatever its
// owner tag now says: next carries the new tag, and broker_unservable_secrets with it. A publish
// that changes no refusal and no wait allocates nothing here. A refused profile is named by its
// key (profileKey), and a refusal with a Detail writes it as detail.
//
// The first publish of c, the one with no live set before it, writes ProfilesAppliedMessage after
// those lines, once: c is the process's one policy, so that is once per process. in is the inputs
// next was built under, which become c's just before next does: the same ones, but for the publish
// that adopts a candidate, which then ends the ones before them (Set.Passed).
func (c *Current) publish(in *inputs, next *Set, first bool) {
	published := *next
	next = &published
	var before map[string]Refusal
	var waited map[string]Pending
	live := c.set.Load()
	if c.unpublished {
		live = nil
	}
	if next.Head.Revision != 0 && (live == nil || live.Head.Revision != next.Head.Revision) {
		identity, err := NewHeadIdentity(next.Head).Canonical()
		if err != nil {
			panic(err)
		}
		slog.Info(PolicyRevisionMessage, "identity", string(identity))
	}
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
		case in.serves(next, id):
			slog.Info(ServableMessage, "name", id, "reason", was.Reason, "owner", was.Owner, "now", "servable")
		default:
			slog.Info(ServableMessage, "name", id, "reason", was.Reason, "owner", was.Owner, "now", "absent")
		}
	}
	if live == nil {
		c.profilesApplied(in, next)
	}
	next.groups, next.in, next.valuesVersion = c.loader.Groups, in, ""
	next.valuesVersion = next.ValuesVersion()
	was := c.inputs.Swap(in)
	c.set.Store(next)
	if was != in {
		was.pass()
	}
	c.unpublished = false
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
func (c *Current) profilesApplied(in *inputs, next *Set) {
	served, refused := 0, 0
	for _, name := range in.profiles.Names() {
		if _, held := next.Refused[profileKey(name)]; held {
			refused++
		} else if next.Secrets[name].Profile != nil {
			served++
		}
	}
	slog.Info(ProfilesAppliedMessage, "served", served, "refused", refused, "file_digest", in.profiles.fileDigest)
}

// serves reports whether set serves the secret whose whole name in the store is id, or, for a
// profile's key (profileKey), the profile of that name. One outside the prefix, or whose name
// under it gives back no name of either form (SlugToName, ReasonNameMalformed), maps to no name a
// session asks for, so it is served by no set and never taken for the secret its name would fold
// onto.
func (in *inputs) serves(set *Set, id string) bool {
	if name, profile := strings.CutPrefix(id, profileKeyPrefix); profile {
		_, served := set.Secrets[name]
		return served
	}
	slug, ok := strings.CutPrefix(id, in.configuration.Prefix)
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

// Get answers the live policy: while this Current has yet to activate its generation (Staged), a
// set that serves nothing and decides nothing.
func (c *Current) Get() *Set { return c.set.Load() }

// Namespaces is the namespaces the profiles file declares (Profiles.Namespaces): the deployment's
// own, every other namespace of a dotted name being the person's whose email's local part it is
// (ReasonNamespaceOwnerMismatch). The answer changes only when this process adopts its prepared
// candidate, whose profiles file it then serves under (SelectPrepared).
func (c *Current) Namespaces() []string { return c.inputs.Load().profiles.Namespaces() }
