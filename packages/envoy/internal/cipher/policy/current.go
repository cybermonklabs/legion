package policy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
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
// one before listed reads no value. The value is decoded and dropped: it is never logged, counted
// by value or kept.
type Current struct {
	// loader is the Loader the deployment built, with its Profiles, Configuration, Store, SignsHost and
	// JudgeEnabled cleared: those change when this process adopts its candidate, so inputs alone holds
	// them, and loaderOf fills them in for each read of the store.
	loader Loader
	set    atomic.Pointer[Set]
	// mu is the writer lock, held by every writer, Refresh and RefreshOne, from its read of the
	// store's metadata to its Store, so neither stores a set built on one the other has since
	// replaced; the value reads a load or reread makes once it has stored its set are made without
	// it, and their outcomes recorded and published under it again (readValues), so no reread
	// waits on a value read. RefuseValue takes it too. It guards recent, base, values and owed, and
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
	//
	// It carries the policy store's rows of its revision (Set.policies, nil for a process with no
	// policy source) and whether that revision has converted (Set.converted, as cedarFor found it),
	// so a switch, a reread and an adopted revision each move all three together. Every set this
	// Current publishes serves its credential rows' profiles from those rows (withhold,
	// serveFromRows) and decides them by those rows (Set.Evaluate).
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
	// where it never has (SwitchedSince). revalidate asks the reload for a load at once (askReload), as
	// that switch does where the validation the activation stamped is old, or where unsettled is set, or
	// where it owes the head (validateAgain).
	switched   atomic.Pointer[time.Time]
	revalidate chan struct{}
	// unsettled is set by a switch that left the value of a type secret refused or unread (settled), and
	// where an adopted revision's values are still unread (loadSoon).
	unsettled atomic.Bool
	// asking is the load or reread that holds mu while it asks the secret store (asks), and nil while none
	// does. needed is the latest revision an operation has set out to adopt (endOutrun). republished is
	// closed at the next publish, which puts another in its place (lockUnless).
	asking      atomic.Pointer[storeWork]
	needed      atomic.Int64
	republished atomic.Pointer[chan struct{}]
	// owed is the value reads that a head this process adopted under mu calls for (adoptAt,
	// publishPreparedAt), until the holder of mu takes them, to make them once it has let go (takeOwed).
	// unlock asks for a load where any is left. Guarded by mu.
	owed []valueRead
	// owedHead is the revision of the head that the last switch met and could not make from its record, and 0
	// where there was none. This process owes that head while it publishes an older revision (owes).
	// lastTry is the last try to reach it, set before owedHead is ever read above a published revision.
	owedHead atomic.Int64
	lastTry  atomic.Pointer[headTry]
}

// inputs is the profiles file, the policy configuration, the account attribution and the secret
// store a Current runs under, with that configuration's descriptor, its version and its digest
// (Configuration.DescriptorOf), all three empty for an unbound Current. They travel together because
// a revision records all three, and a digest of one version beside the number of another would name a
// descriptor nobody can recompute. The version is the one of the revision the load leaves (over), so
// the inputs of one profile generation have one, from the first load that commits or prepares under
// them. The store is the one the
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
	descriptorVersion   int
	configurationDigest string
	// signs is whether this process's proxy can sign a leaf for a host (Loader.SignsHost), nil for every
	// host, and judge whether the deployment runs the model judge (Loader.JudgeEnabled). No digest covers
	// either: the settings that come with the profiles file make both, so a set answers by those of the
	// policy it is of, before a switch and after it.
	signs func(host string) bool
	judge bool
	// passed ends once the committed head has moved past these inputs to the policy this process
	// holds prepared (endPassed, which calls pass), and with it each store and database call that
	// holds the writer lock under them (under).
	passed context.Context
	pass   context.CancelFunc
}

// inputsOf is the inputs of loader with no descriptor, for a Current that commits no revision.
func inputsOf(loader Loader) *inputs {
	in := &inputs{profiles: loader.Profiles, configuration: loader.Configuration, store: loader.Store, attribution: loader.Attribution, signs: loader.SignsHost, judge: loader.JudgeEnabled}
	in.passed, in.pass = context.WithCancel(context.Background())
	return in
}

// newInputs is the inputs of loader for a Current that commits revisions, at DescriptorVersion until
// its first load has read what the head and the policy store say of the version (over).
func newInputs(loader Loader) (*inputs, error) {
	return inputsOf(loader).at(DescriptorVersion)
}

// at is in with its configuration's descriptor at version, and in itself where it has that one
// already.
func (in *inputs) at(version int) (*inputs, error) {
	if version == in.descriptorVersion {
		return in, nil
	}
	descriptor, digest, err := in.configuration.DescriptorOf(version)
	if err != nil {
		return nil, err
	}
	next := inputsOf(Loader{Profiles: in.profiles, Configuration: in.configuration, Store: in.store, Attribution: in.attribution, SignsHost: in.signs, JudgeEnabled: in.judge})
	next.descriptor, next.descriptorVersion, next.configurationDigest = descriptor, version, digest
	return next, nil
}

// unraised reports whether head is a committed revision of in's own profile generation, over which a
// load activates nothing: it serves what head holds.
func (in *inputs) unraised(head policyrev.Head) bool {
	return head.Revision != 0 && head.ProfileGeneration == in.profiles.Generation()
}

// over is in as a load over head commits or prepares under it, where converted is whether the revision
// it leaves has converted, this load's own conversion included. A converted revision is of the
// converted version, and every other one of the version of the one rule (DescriptorVersionOver): over an
// unraised head that is head's own, so a pod of this build beside pods of the build that wrote head
// computes the digest they compute, and all of them serve that one revision, and a routine raise and
// the first load of an empty database keep the version before the policy store. A head of a version
// this build cannot read is no head it can serve, so the load keeps its own version and the commit
// refuses it (policyrev.ErrConfiguration).
//
// Only a raise converts, and a raise has inputs of its own, so a process that serves never gets other
// inputs from here: they change at its first load, and at a switch (SelectPrepared).
func (in *inputs) over(head policyrev.Head, converted bool) (*inputs, error) {
	version := DescriptorVersion
	if !converted {
		version = DescriptorVersionOver(head, in.profiles.Generation(), false)
	}
	return in.at(version)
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

// nameOf is the name whose whole name in the store is id, and "" for an id no name has.
func (in *inputs) nameOf(id string) string {
	name, ok := NameOfSlug(strings.TrimPrefix(id, in.configuration.Prefix))
	if !ok {
		return ""
	}
	return name
}

// newCurrent is a Current of loader that runs under in and has loaded nothing yet.
func newCurrent(loader Loader, in *inputs, every time.Duration, clk clock.Clock) *Current {
	loader.Profiles, loader.Configuration, loader.Store, loader.SignsHost, loader.JudgeEnabled = Profiles{}, Configuration{}, nil, nil, false
	c := &Current{loader: loader, mu: make(chan struct{}, 1), recent: map[string]time.Time{}, values: map[string]*valueState{}, now: clk.Now, every: every, clk: clk, activated: make(chan struct{}), revalidate: make(chan struct{}, 1)}
	republished := make(chan struct{})
	c.republished.Store(&republished)
	c.loader.now = func() time.Time { return c.now() }
	c.inputs.Store(in)
	return c
}

// loaderOf is c's Loader under in: every read of the secret store and every name check goes
// through it, since c.loader holds no profiles file, no prefix and no store.
func (c *Current) loaderOf(in *inputs) Loader {
	loader := c.loader
	loader.Profiles, loader.Configuration, loader.Store, loader.SignsHost, loader.JudgeEnabled = in.profiles, in.configuration, in.store, in.signs, in.judge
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
	// adopted is whether a head this process adopted calls for the read (takeOwed), so that no later
	// operation makes it where this one fails.
	adopted bool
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
// it publishes nothing of that load, reads no value, commits no revision of its own and does not
// reload until Activate has adopted a head of its generation, which only an authorized activation
// request commits (store.ActivatePolicy). The caller runs Activate once the rest of its start has
// succeeded, and this process stays out of service until that activation moves the head to a
// policy it holds.
func NewCurrent(ctx context.Context, loader Loader, every time.Duration) (*Current, error) {
	return NewCurrentOn(ctx, loader, every, clock.Real())
}

// NewCurrentOn is NewCurrent with one clock for listing starts, validation observations, pending
// values, the reload ticker and each reload's bound. A nil clk is clock.Real. A test's fake moves
// all of these together. The ticker falls on a grid one interval apart and arms the next tick
// once a reload has returned.
func NewCurrentOn(ctx context.Context, loader Loader, every time.Duration, clk clock.Clock) (*Current, error) {
	if loader.Policies != nil && loader.Converted == nil {
		return nil, ErrConversionRecordUnwired
	}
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

// askReload asks the reload for validateAgain at once. It never waits.
func (c *Current) askReload() {
	select {
	case c.revalidate <- struct{}{}:
	default:
	}
}

// validateAgain is the load a switch asks the reload for. Where the process owes the head, it brings it
// there first (reachOwed) and tells those who wait. The rest is the full load a switch starts where the
// committed validation is a reload's period old or older, so that approvals and releases do not come to
// its limit (policyrev.ValidationLimit) before the next reload. It loads nothing where a load has
// validated the head since, but for a switch that left a value unsettled: its owner may have corrected it
// while the candidate waited, and only a listing shows that. A revision adopted with a value still unread
// has it load too (loadSoon).
func (c *Current) validateAgain(ctx context.Context) error {
	if try := c.lastTry.Load(); try != nil && !try.ended() {
		reads, err := c.reachOwed(ctx)
		if err == nil && c.owes(c.Get()) {
			err = errPassed
		}
		try.end(err)
		if err != nil {
			return err
		}
		_ = c.readValues(ctx, func() error { return c.lock(context.WithoutCancel(ctx)) }, reads, false)
		if !c.unsettled.Load() && !c.agedBeforeSwitch(c.Get().Head, c.every) {
			return nil
		}
	}
	if c.unsettled.Swap(false) {
		return c.Refresh(ctx)
	}
	reads, first, err := c.catchUp(ctx, new(catchUpBudget), c.every)
	if err != nil {
		return err
	}
	_ = c.readValues(ctx, func() error { return c.lock(context.WithoutCancel(ctx)) }, reads, first)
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
// is never staged.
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
		candidacy, age, full := c.candidacy(c.prepared.SnapshotDigest, c.prepared.Base), c.now().Sub(c.preparedAt), c.prepared.Full
		c.unlock()
		if age >= PrepareEvery || !full {
			prepare = true
			continue
		}
		if err := c.loader.Activation.Announce(active, candidacy); err != nil {
			return stopped(err)
		}
		if !again {
			wait, cancelWait := c.clk.WithTimeout(active, PrepareEvery-age)
			err := c.loader.Activation.Wait(wait, candidacy)
			cancelWait()
			switch {
			case active.Err() != nil:
				return stopped(active.Err())
			case errors.Is(err, context.DeadlineExceeded):
				prepare = true
				continue
			case err != nil:
				return stopped(err)
			}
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
	published, err := c.stamped(c.base, head)
	if err != nil {
		return cutWait, err
	}
	c.setBase(published)
	c.prepared = policyrev.Candidate{}
	c.preparedIdentity.Store(nil)
	c.staged.Store(false)
	in := c.inputs.Load()
	c.publish(in, c.withhold(in), true)
	c.warnRedundantProxies()
	return cutDone, nil
}

// stamped is set at head, with its policy rows restamped with head's revision and no read of the
// store: head's snapshot digest covers those very rows, and every decision and every record of one
// names the revision whose rows decided it.
func (c *Current) stamped(set *Set, head policyrev.Head) (*Set, error) {
	at := *set
	at.Head = head
	if at.policies != nil && at.policies.Revision() != head.Revision {
		policies, err := c.loader.Policies.Of(head.Revision, at.policies.Rows())
		if err != nil {
			return nil, err
		}
		at.policies = policies
	}
	return &at, nil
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

// unlock releases the writer lock lock took. Where its holder adopted a head and answers none of the value
// reads that head calls for, as on an error, it asks for one load (loadSoon): no later operation makes them,
// since this process already publishes that head, and the next reload can be a whole period away.
func (c *Current) unlock() {
	left := len(c.owed) != 0
	c.owed = nil
	<-c.mu
	if left {
		c.loadSoon()
	}
}

// takeOwed is the value reads owed holds, for the holder of mu to answer its caller, which makes them once
// mu is free (readValues). It takes them out of what unlock asks a load for.
func (c *Current) takeOwed() []valueRead {
	owed := c.owed
	c.owed = nil
	for i := range owed {
		owed[i].adopted = true
	}
	return owed
}

// storeWork is a load or a reread that holds the writer lock while it asks the secret store (asks). over is
// the revision of the head it began at.
type storeWork struct {
	over   int64
	end    context.CancelFunc
	outrun atomic.Bool
}

// errOutrun is a load or reread that an operation ended since it needs a later head than the one that work
// began at (endOutrun). Its commit could only have been refused as policyrev.ErrHeadMoved, and so is it.
var errOutrun = fmt.Errorf("%w: an operation needed the later head before the secret store had answered", policyrev.ErrHeadMoved)

// asks is ctx for the store calls of a load or reread that began at the head of revision over. It ends with
// ctx, or once an operation needs a later head (endOutrun). The answered function ends that stage, which its
// caller does before it commits, and answers err, what the calls came to: errOutrun where such an operation
// ended them and ctx, the caller's own, has not ended. The caller holds mu.
func (c *Current) asks(ctx context.Context, over int64) (context.Context, func(err error) error) {
	stage, end := context.WithCancel(ctx)
	work := &storeWork{over: over, end: end}
	c.asking.Store(work)
	// An operation that needed a later head before asking was set found nothing to end.
	if c.needed.Load() > over {
		work.outrun.Store(true)
		end()
	}
	return stage, func(err error) error {
		c.asking.Store(nil)
		end()
		if err != nil && ctx.Err() == nil && work.outrun.Load() {
			return errOutrun
		}
		return err
	}
}

// endOutrun ends the store calls of a load or reread that began at a head older than revision, a committed
// head that an operation is about to adopt: that work holds the writer lock and can commit nothing any more.
// Work that began at revision can still validate it, and work past its store calls may have committed
// revision itself, so both go on.
func (c *Current) endOutrun(revision int64) {
	needed := c.needed.Load()
	for needed < revision && !c.needed.CompareAndSwap(needed, revision) {
		needed = c.needed.Load()
	}
	if work := c.asking.Load(); work != nil && work.over < revision {
		work.outrun.Store(true)
		work.end()
	}
}

// lockUnless takes the writer lock for an operation that needs revision, and answers whether it did. It
// answers false, without the lock, once this process publishes revision or a later one: a caller that had
// the lock first can publish it and go on to ask the store with the lock still held (describeOne).
func (c *Current) lockUnless(ctx context.Context, revision int64) (bool, error) {
	for {
		republished := *c.republished.Load()
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if c.Get().Head.Revision >= revision {
			return false, nil
		}
		select {
		case c.mu <- struct{}{}:
			return true, nil
		case <-republished:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// Refresh loads the policy now and, when the load succeeds, makes it the live one (publish, which
// writes the lines its changes call for); a load that fails writes no revision and leaves the live set as
// it was, or at the committed head it began from, where that was a later one that this process could take as
// it was recorded (reloadFrom). A name recent anchors within the store's ListLag of the moment this reload
// began - before its listing was fetched - is read again alone and kept as that read finds it,
// since the full listing may not show the change yet. recent anchors a name a reread settled, and
// one an earlier reload's own re-describe caught a change to. Any failed metadata read fails the
// refresh. Then it reads the value of each type secret the load lists at a version or type
// this pod has not decoded (readValues), on ctx, and makes live what those decodes leave; a value
// read that fails fails no refresh. No caller waits on a reload's value reads, so it records the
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
	_ = c.readValues(ctx, func() error { return c.lock(context.WithoutCancel(ctx)) }, reads, first)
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
// The caller already holds the writer lock. All bookkeeping is staged until commit succeeds, but for that
// of the head it first takes as it was recorded (reloadFrom). A head that passes this process's inputs
// meanwhile ends it (errPassed).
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
// revision 0 never meets a held answer. An operation that needs a head later than this one ends its store
// calls (asks), since its commit could only find the head moved.
//
// Where head is later than the published set, the load first takes it as it was recorded and publishes it
// (adoptAt), and then lists: an operation that needs head waits for the writer lock this load holds, and
// finds head published before the store has answered. It lists with an earlier revision published only where
// the record does not make head: a read of the database that failed ends it, since nothing ends a load of
// head for such an operation (endOutrun). A load that fails after that leaves this process at
// head, where such an operation would have brought it, and not at the revision before, which is the
// committed policy no longer. The values head calls for are read with the load's own, and after a load that
// failed by the one unlock asks for.
func (c *Current) reloadFrom(ctx context.Context, in *inputs, head policyrev.Head) (reads []valueRead, first bool, err error) {
	now := c.now()
	loader, recent := c.loaderOf(in), maps.Clone(c.recent)
	if c.base != nil && !c.Staged() && head.Revision > c.base.Head.Revision {
		if _, err = c.adoptAt(ctx, in, head, nil); err != nil {
			return nil, false, err
		}
	}
	stage, asked := c.asks(ctx, head.Revision)
	set, answered, err := loader.load(stage)
	if err != nil {
		return nil, false, asked(err)
	}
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
			return nil, false, asked(err)
		}
		differing(in, set, previous, describes)
	}
	err = c.redescribe(stage, loader, set, c.base, previous, describes, bound, answered.fresh(), recent)
	if err = asked(err); err != nil {
		return nil, false, err
	}
	if len(describes) != 0 {
		set = setOf(in.profiles, set)
	}
	if loader.Revisions != nil {
		var candidate policyrev.Candidate
		if in, candidate, err = c.candidateOver(ctx, in, set, head, now, answered.fresh()); err != nil {
			return nil, false, err
		}
		prepare := c.staged.Load()
		// A candidate held beside the served policy is not what this process serves, so its first
		// load says nothing of the rules that decide.
		if c.base == nil && loader.Policies != nil && !set.converted && !(prepare && loader.Activation == nil) {
			defer func() {
				if err == nil {
					// A staged load has no revision of its own yet, and is named by the head it is over.
					slog.Info(PolicyUnconvertedMessage, "revision", cmp.Or(set.Head.Revision, head.Revision), "generation", in.profiles.Generation(),
						"descriptor_version", in.descriptorVersion)
				}
			}()
		}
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
			// The commit assigns the revision, and the rows name the one they are committed at. They
			// are the ones the candidate's identity covers, whether the commit wrote them as its
			// conversion or carried them forward, so they are restamped rather than read again.
			if !prepare {
				if set, err = c.stamped(set, set.Head); err != nil {
					return nil, false, err
				}
				NoteConversion(candidate, set.Head.Revision)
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
	reads = c.install(in, set, recent, first)
	if len(c.owed) != 0 {
		// This load's own reads include what the head it took calls for.
		c.owed = reads
		reads = c.takeOwed()
	}
	return reads, first, nil
}

// ErrConversionUnservable refuses a load whose conversion would leave rows a process of this
// configuration could not start on (Loader.CheckRows): the profiles that need the proxy's
// settings, and the setting each lacks, are in its message. Nothing is committed and nothing is
// offered, so the pods that serve go on serving the generation they hold, and the operator sets
// what is missing and rolls again.
var ErrConversionUnservable = errors.New("the conversion would leave rows this configuration cannot start on")

// ErrPolicyStoreUnread refuses a load whose profiles file converts the deployment
// (Profiles.ConvertsPolicy) in a process that reads no policy store: it could neither convert nor
// tell whether another process has.
var ErrPolicyStoreUnread = errors.New("the profiles file holds policy_store, and this process reads no policy store")

// ErrConversionRecordUnwired refuses a Loader that reads a policy store (Loader.Policies) and not
// its conversion record (Loader.Converted): once a change takes the last row out of a converted
// store, such a process would read it as unconverted and answer from the tags again.
var ErrConversionRecordUnwired = errors.New("the loader reads a policy store and not its conversion record")

// ErrHeadConversionUnrecorded refuses a head of the converted descriptor version whose store
// records no conversion and holds no row. No build commits one (CandidateDescriptorVersion), so
// the store has lost what says it converted, and serving it from the tags would bring the old
// rules back.
var ErrHeadConversionUnrecorded = errors.New("the policy head is a converted revision, and its store records no conversion and holds no row")

// ErrConversionUnknown refuses a policy store that records a conversion this build does not know, as
// after a rollback past the release that made it: the rules it moved are in the store, and this build
// would answer from the settings they were moved out of. The descriptor version does not tell such a
// head apart, since a conversion need not change it.
var ErrConversionUnknown = errors.New("the policy store records a conversion that this build does not know")

// ErrConversionListingHeld refuses a conversion over a listing the store answered from its last
// result: what it does not list is not shown to be absent.
var ErrConversionListingHeld = errors.New("the conversion needs a fresh listing of the secret store, and the store answered from its last result")

// candidateOver is the candidate a load of set over head commits or prepares, whose listing began at
// start and is the store's own fresh answer where full, and in as that revision's inputs
// (inputs.over). It gives set the policy rows the revision will hold and whether it has converted
// (cedarFor), which the candidate's identity covers. A load that fails leaves this process as it was:
// what it read is on set alone. The caller holds mu.
func (c *Current) candidateOver(ctx context.Context, in *inputs, set *Set, head policyrev.Head, start time.Time, full bool) (*inputs, policyrev.Candidate, error) {
	conversion, err := c.cedarFor(ctx, in, set, full, head)
	if err != nil {
		return nil, policyrev.Candidate{}, err
	}
	under, err := in.over(head, set.converted)
	if err != nil {
		return nil, policyrev.Candidate{}, err
	}
	candidate, err := c.candidateOf(under, set, head.Revision, start, full)
	if err != nil {
		return nil, policyrev.Candidate{}, err
	}
	if conversion != nil {
		candidate.Conversion, candidate.Persisted = conversion, persisted(c.loader.Policies, set.policies.Digest())
	}
	return under, candidate, nil
}

// persisted is the check of the rows a conversion left in the store (policyrev.Candidate.Persisted): read
// back, they have the digest want, which the candidate's identity covers. The digest is computed from
// those rows by the source that computes a later load's, so a process that starts after the activation
// serves what the processes that prepared it serve.
func persisted(policies PolicySource, want string) func(int64, policyrev.Rows) error {
	return func(revision int64, rows policyrev.Rows) error {
		read, err := policies.Of(revision, rows)
		if err != nil {
			return fmt.Errorf("%w: %w", policyrev.ErrConversionRows, err)
		}
		if got := read.Digest(); got != want {
			return fmt.Errorf("%w: their digest is %s, and the candidate's is %s", policyrev.ErrConversionRows, got, want)
		}
		return nil
	}
}

// errConversionFails is a load that converts and cannot show what its conversion must show. A process
// that holds a candidate takes back its offer of it (keepPrepared): what the last comparison showed no
// longer holds.
var errConversionFails = errors.New("the conversion of the policy store")

// cedarFor gives set the policy store's rows that the load's own revision will hold and whether that
// revision has converted (hasConverted), and answers the conversion the load carries to leave them
// there, nil where it converts nothing. A process with no policy source reads none.
//
// A load converts where the store has not, in's profiles file says so (Profiles.ConvertsPolicy), and
// head is not of in's own generation: a raise of the generation, or an empty database, whose first
// load has no head to serve. Every other load of an unconverted store, raised or not, asks for no
// conversion, so it reads no App's value for one, asks no owner table and runs no comparison. Once the
// store has converted, the file's statement is not read, so taking it out changes nothing. full is
// whether the load's listing is the store's own fresh answer.
//
// A conversion commits with a raise of the profile generation alone, so a process crosses one by a
// switch to a set that carries it (SelectPrepared) or by a start. In between, a process that serves reads
// the record only to refuse a conversion it does not know (rowsAt). The caller holds mu.
func (c *Current) cedarFor(ctx context.Context, in *inputs, set *Set, full bool, head policyrev.Head) (*policyrev.PolicyChange, error) {
	converts := in.profiles.ConvertsPolicy()
	if c.loader.Policies == nil {
		if converts {
			return nil, ErrPolicyStoreUnread
		}
		return nil, nil
	}
	// The record is read before the rows, so a store that another release converted is refused by that
	// conversion's name, whatever this build would make of a row that release wrote.
	recorded, err := c.recordedConversion(ctx)
	if err != nil {
		return nil, err
	}
	policies, err := c.loader.Policies.At(ctx, head.Revision)
	if err != nil {
		return nil, err
	}
	set.policies, set.converted = policies, hasConverted(recorded, policies.Rows())
	switch {
	case set.converted:
		return nil, nil
	case head.DescriptorVersion >= DescriptorVersion:
		return nil, fmt.Errorf("%w: revision %d, descriptor version %d", ErrHeadConversionUnrecorded, head.Revision, head.DescriptorVersion)
	case !converts || in.unraised(head):
		return nil, nil
	case !full:
		return nil, ErrConversionListingHeld
	}
	conversion, err := c.loader.Policies.Convert(ctx, set)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errConversionFails, err)
	}
	if conversion == nil {
		return nil, fmt.Errorf("%w: another process recorded the conversion while this load ran", policyrev.ErrHeadMoved)
	}
	rows, err := c.loader.Policies.Of(head.Revision+1, applyChange(policies.Rows(), *conversion))
	if err != nil {
		return nil, err
	}
	// Before anything is committed or offered: a conversion whose rows a process of this configuration
	// could not start on is refused here, so nothing is written, the pods that serve go on serving, and
	// the operator is told which setting and which profiles.
	if c.loader.CheckRows != nil {
		if err := c.loader.CheckRows(rows.Rows()); err != nil {
			return nil, fmt.Errorf("%w: %w: %w", errConversionFails, ErrConversionUnservable, err)
		}
	}
	set.policies, set.converted = rows, true
	return conversion, nil
}

// recordedConversion is the store's own record of this deployment's conversion (Loader.Converted),
// which NewCurrent and NewCandidateOn require of every loader that reads a policy store. One that could
// not be read is ErrHeadUnread, as the rows beside it are (PolicySource.At). One that names a conversion
// of a later build was read, so it is ErrConversionUnknown alone.
func (c *Current) recordedConversion(ctx context.Context) (bool, error) {
	recorded, err := c.loader.Converted(ctx)
	switch {
	case errors.Is(err, ErrConversionUnknown):
		return false, err
	case err != nil:
		return false, fmt.Errorf("%w: the policy store's conversion record: %w", ErrHeadUnread, err)
	}
	return recorded, nil
}

// differing adds to describes each source set observed otherwise than previous, the sources the
// committed head records, and each one of them set did not observe: the source's whole name in the
// store, with the name a session asks for it by, "" for a source no session can name.
func differing(in *inputs, set *Set, previous map[string]*sourceMetadata, describes map[string]string) {
	for id, observation := range set.observed {
		if !sameSource(observation, previous[id]) {
			describes[id] = in.nameOf(id)
		}
	}
	for id := range previous {
		if _, exists := set.observed[id]; !exists {
			describes[id] = in.nameOf(id)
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

// install makes set, built under in, the policy this process holds, with recent its anchors. It names
// the groups set needs to Loader.Groups first (wantGroups), so a group only a new policy names is read
// as a tag-named one is, and then publishes set unless this process is staged: a staged one keeps in
// with the set it holds. It answers the value reads set calls for (list). The caller holds mu.
func (c *Current) install(in *inputs, set *Set, recent map[string]time.Time, first bool) []valueRead {
	c.setBase(set)
	c.recent = recent
	reads := c.list(in)
	c.wantGroups(in, set)
	if c.staged.Load() {
		c.inputs.Store(in)
		return reads
	}
	c.publish(in, c.withhold(in), first)
	c.warnRedundantProxies()
	return reads
}

// wantGroups tells the group reader every group the policy set makes under in names: the groups a
// served secret's tags name (Set.GroupNames), every group a policy of the revision names
// (CredentialPolicies.Groups) and the roster groups.
func (c *Current) wantGroups(in *inputs, set *Set) {
	if c.loader.Groups == nil {
		return
	}
	names := in.profiles.apply(set, in.configuration.Prefix, in.configuration.UppercaseNamesOff).GroupNames()
	names = append(names, PolicyGroups(set.policies)...)
	c.loader.Groups.Want(append(names, c.loader.Rosters...))
}

// warnRedundantProxies writes ProxyKindRedundantMessage for each profile of the live set whose
// proxy names a kind its source already holds.
func (c *Current) warnRedundantProxies() {
	live := c.Get()
	for _, name := range live.redundantProxy {
		served := live.Secrets[name]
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
// The other head it loads nothing for is one with a validation in time that differs from the published
// set in its policy rows alone, which it takes from the policy store, leaving the budget unspent
// (adoptValidated).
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
// unbound Current has no head to reach and answers ErrPolicyStale. A head the load could not read is a
// load that failed too, and keeps ErrHeadUnread inside.
func (c *Current) CatchUp(ctx context.Context) error {
	adopted, err := c.adoptValidated(ctx)
	if err == nil && !adopted {
		err = c.catchUpOnce(ctx)
	}
	if errors.Is(err, ErrHeadUnread) {
		return fmt.Errorf("%w: its catch-up load: %w", ErrPolicyStale, err)
	}
	return err
}

// adoptValidated is CatchUp where a load would give an operation nothing more: the head has a full
// validation younger than policyrev.ValidationLimit, and this process publishes it, or differs from it in the
// policy rows alone, as an owner's change leaves it. It takes those rows (adoptRecorded), and leaves the
// budget. A head that is published already spends it, as the wait for another operation's load does, and that
// operation does not wait for the writer lock, which a load can hold for its listing. It answers false for
// every other head, and for one it could not read, which the load reads again.
func (c *Current) adoptValidated(ctx context.Context) (bool, error) {
	if c.loader.Revisions == nil || c.Staged() {
		return false, nil
	}
	head, err := c.CommittedHead(ctx)
	inTime := err == nil && head.ValidatedRevision == head.Revision && c.now().Sub(head.ValidatedAt) < policyrev.ValidationLimit
	in, published := c.inputs.Load(), c.Get().Head.Revision
	switch {
	case !inTime || !in.of(head) || published > head.Revision:
		return false, nil
	case published == head.Revision:
		return catchUpBudgetOf(ctx).take(in), nil
	case c.loader.Policies == nil:
		return false, nil
	}
	set, err := c.adoptRecorded(ctx, head.Revision, func(string) bool { return false })
	return set != nil && set.Head.ValidatedRevision == set.Head.Revision, err
}

// catchUpOnce is CatchUp for a caller that says apart a head it could not read (AtHeadRevision): that
// one is ErrHeadUnread alone, and never ErrPolicyStale, whichever read of the load failed.
func (c *Current) catchUpOnce(ctx context.Context) error {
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
	case errors.Is(err, ErrPolicyStale), errors.Is(err, ErrHeadUnread):
		return err
	default:
		return fmt.Errorf("%w: its catch-up load: %w", ErrPolicyStale, err)
	}
	_ = c.readValues(ctx, c.lockNow, reads, first)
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
		return nil, false, fmt.Errorf("%w: %w", ErrHeadUnread, err)
	}
	if !c.reaches(head) {
		selected, err := c.selectPreparedUnlocked(ctx, head)
		switch {
		case err != nil:
			return nil, false, err
		case !selected:
			in := c.inputs.Load()
			return nil, false, fmt.Errorf("%w: the head's profile generation %d (file %s, configuration %s) is one this process, at generation %d (file %s, configuration %s), cannot reach",
				ErrPolicyStale, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest,
				in.profiles.Generation(), in.profiles.FileDigest(), in.configurationDigest)
		}
		// The adoption can itself have committed a revision, so the load below starts from the head
		// as it is now.
		if head, err = c.loader.Revisions.PolicyHead(ctx); err != nil {
			return nil, false, fmt.Errorf("%w: %w", ErrHeadUnread, err)
		}
	}
	if c.base.Head.Revision == head.Revision && head.ValidatedRevision == head.Revision && !c.agedBeforeSwitch(head, limit) {
		return c.takeOwed(), false, nil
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
// had it. A failed read merges nothing and writes no revision. It leaves the live policy as it was, but
// for a word's App that the reread merged before the read of the word's own name failed (ErrWordNameUnread,
// below), and for a later committed head that the reread took before the store failed to answer it
// (describeOne, mergeOne), which stays live. A name no secret can carry is ErrNameInvalid before the
// writer lock (CheckName). A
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
// source. The runs share one catch-up budget (OneCatchUp), and each one again needs a switch. A run
// starts from no older set than the head this process switched under (Reached): over an older one its
// commit finds another base, and the load that follows is one more that another process can overtake.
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
		var lk Lookup
		_, err := c.Reached(ctx)
		if err == nil {
			lk, err = c.refreshOne(ctx, name, opts)
		}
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
	read, profile := rereadSourceIn(c.Get(), name)
	budget := catchUpBudgetOf(ctx)
	lk, err := c.rereadAndRead(ctx, read, opts, budget)
	if err != nil {
		return Lookup{}, err
	}
	live := c.Get()
	if profile {
		if got := profileLookup(live, name); got.Served || got.Reason != "" {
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

// rereadAndRead is reread of name and the value read it calls for (readValues), on ctx: the
// reread's Lookup once both are recorded; its error where the reread merged nothing; and
// ErrValueUnchecked wrapping ctx's error where the reread merged and the value read was cut.
func (c *Current) rereadAndRead(ctx context.Context, name string, opts secretstore.ReadOptions, budget *catchUpBudget) (Lookup, error) {
	lk, reads, err := c.reread(ctx, name, opts, budget)
	if err != nil {
		return Lookup{}, err
	}
	if err := c.readValues(ctx, func() error { return c.lock(ctx) }, reads, false); err != nil {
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
	return rereadNamesIn(c.Get(), name)
}

// rereadSourceIn is rereadSource for a live set: the credential row the policy store serves name
// from, where it serves name as one of that credential's profiles, and otherwise the profiles
// file's answer. A name the store serves is read from its credential's stored secret, since that
// is where its value comes from; its policy comes from the rows, which no reread of the secret
// store can move.
func rereadSourceIn(set *Set, name string) (source string, profile bool) {
	if credential, held := set.cedarSourceOf(name); held && credential != name {
		return credential, true
	}
	return rereadSource(set.profiles, name)
}

// rereadNamesIn is rereadNames for a live set: the stored secret a reread of name reads, every
// name served from it, the policy store's as well as the profiles file's, and name itself. A new
// value of a credential reaches every profile row of it, so the airlock's proxy drops what it
// holds of each.
func rereadNamesIn(set *Set, name string) []string {
	source, _ := rereadSourceIn(set, name)
	names := []string{source}
	for _, profile := range append(slices.Clone(set.cedarProfilesOf(source)), set.profiles.Of(source)...) {
		if !slices.Contains(names, profile) {
			names = append(names, profile)
		}
	}
	if !slices.Contains(names, name) {
		names = append(names, name)
	}
	return names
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
	names := rereadNamesIn(live, name)
	for _, was := range rereadNamesIn(before, name) {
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
// takes that head as it was recorded where nothing but its policy rows and name's own source differs from
// what this process holds, as after an owner's change, and is weighed again over it (mergeOne). For any
// other head it takes its catch-up load, only while budget is unspent, and spends it; once it is spent it answers
// ErrPolicyStale. A bound reread that changed nothing and reads the head at the revision this
// process published commits nothing, and it publishes only where that head's validation pair moved.
// A bound reread whose answer the store gave from its last result (Lookup.held), as every
// RefreshUnserved answer on a store with a request budget is, changes nothing: it takes the entry
// the published set holds, and a head past that set is reached only as it was recorded, or through the
// catch-up load, whose held answers keep the head's entries (reloadFrom). A head that moves to the policy this
// process holds prepared ends it (errPassed), and one that an operation needs has it ask again
// (describeOne).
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
	lk, err := c.describeOne(ctx, in, name, opts)
	if err != nil {
		return Lookup{}, nil, err
	}
	return c.mergeOne(ctx, in, name, opts, lk, budget, true)
}

// mergeOne is rereadUnder once the store has answered described for name. behind is whether this process may
// still adopt a head it finds itself behind, which it does once. The store answered before that head was
// read, and another process can have
// committed a later answer in it. So where described would change that head, the store is asked again, and no
// observation is committed over a newer one.
func (c *Current) mergeOne(ctx context.Context, in *inputs, name string, opts secretstore.ReadOptions, described Lookup, budget *catchUpBudget, behind bool) (Lookup, []valueRead, error) {
	lk, id := described, in.storeID(name)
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
			candidate, _, err := revisionCandidate(in, set)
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
				if behind && head.Revision > c.base.Head.Revision {
					made, err := c.adoptHead(ctx, in, func(source string) bool { return source == id })
					switch {
					case errors.Is(err, ErrPolicyStale):
						return stale(err)
					case err != nil:
						return Lookup{}, nil, err
					case made:
						if !described.held && !answers(c.base, name, id, described) {
							if described, err = c.describeOne(ctx, in, name, opts); err != nil {
								return Lookup{}, nil, err
							}
						}
						return c.mergeOne(ctx, in, name, opts, described, budget, false)
					}
				}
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
		if set, err = c.stamped(set, head); err != nil {
			return Lookup{}, nil, err
		}
	}
	c.setBase(set)
	c.recent = recent
	read, unread := c.listOne(in, name)
	if changed || moved {
		c.publish(in, c.withhold(in), false)
	}
	reads := c.takeOwed()
	if unread {
		if i := slices.IndexFunc(reads, func(r valueRead) bool { return r.name == name }); i >= 0 {
			read.adopted = true
			reads[i] = read
		} else {
			reads = append(reads, read)
		}
	}
	return lk, reads, nil
}

// describeOne is the Describe of a reread of name under in, asked with opts. A reread holds the writer lock
// while it asks the store, and an operation that
// needs a later head than this process publishes waits for that lock, so the reread adopts that head before
// it asks (adoptHead). Where such an operation ends its Describe (errOutrun) it does so then, and asks again:
// its caller still wants the answer. Each round needs a later head than the one before. The caller holds mu.
func (c *Current) describeOne(ctx context.Context, in *inputs, name string, opts secretstore.ReadOptions) (Lookup, error) {
	for {
		needed := c.needed.Load()
		if c.base.Head.Revision < needed {
			if _, err := c.adoptHead(ctx, in, nil); err != nil {
				return Lookup{}, err
			}
		}
		stage, asked := c.asks(ctx, max(needed, c.base.Head.Revision))
		lk, err := c.loaderOf(in).loadOne(stage, name, opts)
		if err = asked(err); !errors.Is(err, errOutrun) {
			return lk, err
		}
	}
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
// once; the reads are made without the writer lock. A read that fails once ctx has ended stops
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
//     did not answer): nothing is decoded, and the secret keeps the state it had, but for a refusal of
//     another version than the one read, which ends, since a new version was listed. The first
//     failure of a run writes ValueReadFailedMessage, and the read that succeeds after it
//     ValueReadRecoveredMessage. A failure recorded after a read of the same key succeeded - a
//     reload and a reread that read it at once - is stale and records nothing: that key is
//     decoded, so no later read would come to end the failure it would start.
//
// A read that a head this process adopted calls for (valueRead.adopted), and that failed, was cut or could
// not be recorded, is asked of one load at once (loadSoon). That load adopts nothing, so it asks for no other.
func (c *Current) readValues(ctx context.Context, lock func() error, reads []valueRead, first bool) error {
	if len(reads) == 0 {
		return nil
	}
	unread := reads
	defer func() {
		if slices.ContainsFunc(unread, func(r valueRead) bool { return r.adopted }) {
			c.loadSoon()
		}
	}()
	var cut error
	outcomes := make([]valueOutcome, 0, len(reads))
	for _, read := range reads {
		c.loader.StoreReads.Inc(readValue)
		value, err := read.in.store.Read(ctx, read.source, secretstore.ReadOptions{})
		if err != nil && ctx.Err() != nil {
			cut = ctx.Err()
			break
		}
		outcome := valueOutcome{valueRead: read}
		switch {
		case errors.Is(err, secretstore.ErrValueNotText):
			outcome.refused, outcome.why = true, secretstore.ErrValueNotText.Error()
		case err != nil:
			outcome.err = err
		default:
			outcome.refused, outcome.why, outcome.err = c.decode(ctx, read, value)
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
	unread = slices.Clone(reads[len(outcomes):])
	in := c.inputs.Load()
	changed := false
	for _, o := range outcomes {
		state, known := c.values[o.name]
		if o.in != in || !known || state.listed != o.key || (o.err != nil && state.decoded == o.key) {
			continue
		}
		id := in.storeID(o.name)
		if o.err != nil {
			unread = append(unread, o.valueRead)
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
	}
	if changed && !c.staged.Load() {
		c.publish(in, c.withhold(in), first)
	}
	return cut
}

// decode decodes value, read for read, under its type (DecodeValue), and checks a value that
// decodes against its upstream where the loader checks values (Loader.CheckValue): whether the
// value is refused, and why; or else the check's failure for any cause but the stored value or the
// deployment's binding, which readValues records as a read that failed.
func (c *Current) decode(ctx context.Context, read valueRead, value string) (refused bool, why string, err error) {
	if err := DecodeValue(read.key.secretType, value); err != nil {
		return true, err.Error(), nil
	}
	if c.loader.CheckValue == nil {
		return false, "", nil
	}
	spend, _ := TrimLineEnding(value)
	switch err := c.loader.CheckValue(ctx, read.name, read.key.secretType, spend); {
	case err == nil:
		return false, "", nil
	case errors.Is(err, secrets.ErrMintStoredValue), errors.Is(err, secrets.ErrMintNotBound):
		return true, err.Error(), nil
	default:
		return false, "", err
	}
}

// StoredValue is the stored value of a type secret as one release read it: Set is the policy the release
// was decided under, Name the name it released, Source what Set serves that name from, its type and its
// source in the store (TypeSource), and Version the value's version as Set lists it (Set.ValueVersion). A
// version alone names no value: each secret of a store can number its own.
type StoredValue struct {
	Set                   *Set
	Name, Source, Version string
}

// RefuseValue refuses value as a load's decode refuses one (ReasonValueMalformed): the mint path calls it
// when secrets.ParseValue refused the value a release read, with the minter's error, the refusal's Detail,
// which never quotes the value; so a pod whose own load could not read the value refuses the secret from
// its first mint. The report can come late, so it is weighed under the writer lock against the policy
// published then, and refuses nothing unless that is the policy value was read under and its name is still
// served from the same source, at the same version. A switch brings another store, an owner can move a
// profile to another credential, and a load or reread can have listed a new value or a new type, which is
// decoded afresh. Nor is a name refused that Current holds no
// type secret for. A secret it newly refuses, or refuses for other words, is published, writing
// one RefusedMessage line. It waits on the writer lock for as long as ctx lives: the release
// gives it its request's bound without its caller's cancellation, so a release whose caller has
// gone still marks the value, and one past its bound marks nothing, leaving the next mint of the
// secret, or the next load that reads a new version, to mark it then.
func (c *Current) RefuseValue(ctx context.Context, value StoredValue, cause error) {
	if c.lock(ctx) != nil {
		return
	}
	defer c.unlock()
	live := c.Get()
	if !value.Set.SharesInputs(live) {
		return
	}
	name := live.sourceOf(value.Name)
	state, known := c.values[name]
	if !known || c.base.Secrets[name].Source != value.Source || state.listed.version != value.Version {
		return
	}
	why := ""
	if cause != nil {
		why = cause.Error()
	}
	was, wasWhy := state.refused, state.why
	state.refused, state.refusedAt, state.why = true, value.Version, why
	if (!was || wasWhy != why) && !c.staged.Load() {
		in := c.inputs.Load()
		c.publish(in, c.withhold(in), false)
	}
}

// withhold is base as Current serves it under in: each type secret whose value is refused
// (valueState.refused) taken out of Secrets and put in Refused under ReasonValueMalformed, with
// its owner tag, then the profiles applied (Profiles.apply), with none refused too, so every
// set the four publishes make live (reload, reread, readValues and RefuseValue) holds them, and a
// profile of a source whose value is refused is refused with that source's reason; and then every
// name a credential row of the revision's policies serves taken from those rows
// (serveFromRows), so a credential the store holds is served and decided by its rows alone; and
// last, each name bound to a host this process's proxy cannot sign a leaf for taken out
// (unsignable), which no other step of a load sees. The caller holds mu.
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
	applied := in.profiles.apply(set, in.configuration.Prefix, in.configuration.UppercaseNamesOff)
	if set.policies != nil {
		applied = serveFromRows(set, applied, in.profiles, set.policies, in.configuration.Prefix, in.judge, set.converted)
	}
	return unsignable(applied, in.signs, in.configuration.Prefix)
}

// unsignable is set with each name it binds to a host this process's proxy cannot sign a leaf for
// (Loader.SignsHost) taken out of Secrets and refused ReasonProxyHostUnsigned, naming the host,
// under the key its other refusals have and by name, and its binding taken out of the proxy rules:
// a request of it is refused, a live grant of it pauses here, nothing binds the host, and no leaf
// is signed for it. The kind itself stays in the rules, bound by nothing.
//
// It is this process's alone. withhold is the one place that reads it, and the revision is
// computed from base (revisionCandidate, PolicyChangeCandidate), so a pod whose certificate names
// the host serves the name from the same revision, and a change one pod confirms records what the
// revision serves, not what this pod can sign. A nil signs, and a set that binds no such host,
// answer set itself. prefix is the store prefix a stored secret's refusal is keyed under.
func unsignable(set *Set, signs func(host string) bool, prefix string) *Set {
	if signs == nil {
		return set
	}
	kinds := make(map[string]proxyrules.Kind, len(set.rules.Kinds))
	for _, kind := range set.rules.Kinds {
		kinds[kind.Name] = kind
	}
	unsigned := map[string]string{}
	for _, binding := range set.rules.Names {
		hosts := kinds[binding.Kind].Hosts
		if binding.Inline != nil {
			hosts = binding.Inline.Hosts
		}
		for _, host := range hosts {
			if !signs(host) {
				unsigned[binding.Name] = host
				break
			}
		}
	}
	if len(unsigned) == 0 {
		return set
	}
	next := *set
	next.Secrets, next.Refused, next.profileRefused = maps.Clone(set.Secrets), maps.Clone(set.Refused), maps.Clone(set.profileRefused)
	if next.Refused == nil {
		next.Refused = map[string]Refusal{}
	}
	if next.profileRefused == nil {
		next.profileRefused = map[string]Refusal{}
	}
	next.rules.Names = slices.DeleteFunc(slices.Clone(set.rules.Names), func(binding proxyrules.Binding) bool {
		_, gone := unsigned[binding.Name]
		return gone
	})
	for name, host := range unsigned {
		secret, served := set.Secrets[name]
		if !served {
			continue
		}
		delete(next.Secrets, name)
		refusal := Refusal{Reason: ReasonProxyHostUnsigned, Owner: secret.Owner, SupersededBy: secret.SupersededBy,
			Detail: "this pod's proxy certificate names no " + host + ", so this pod serves it to nobody; a pod whose certificate names it serves it"}
		key := prefix + slugOf(name)
		if secret.Profile != nil {
			key = profileKey(name)
		}
		next.Refused[key], next.profileRefused[name] = refusal, refusal
	}
	next.Version = NewSet(next.Secrets).Version
	if next.cedar != nil {
		// NewSet knows the secrets alone. Without the policy rows, a change of them would leave this
		// pod's Version where it was, and no live grant of its other names would be checked again.
		withCedarVersion(&next, next.cedar, next.policies)
	}
	return &next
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
	republished := make(chan struct{})
	close(*c.republished.Swap(&republished))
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
// of the profiles file's entries it serves and how many it refuses, and the file's digest; and
// then SupersededProfileMessage for each entry whose source the policy store serves, which is
// once per process, as this is.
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
	for _, name := range next.supersededProfiles {
		credential := name
		if profile := in.profiles.Lookup(name); profile != nil {
			credential = profile.Source
		}
		slog.Info(SupersededProfileMessage, "profile", name, "credential", credential)
	}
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

// NoteConversion writes PolicyConversionMessage for the conversion candidate carried, once this
// process's own commit of it has landed as revision, and nothing for a candidate that converts nothing.
// An operator reads the revision from it, so the counts go with it, zero counts included. A raise
// commits through store.ActivatePolicy, whose caller writes it.
func NoteConversion(candidate policyrev.Candidate, revision int64) {
	conversion := candidate.Conversion
	if conversion == nil {
		return
	}
	slog.Info(PolicyConversionMessage, "revision", revision, "generation", candidate.ProfileGeneration,
		"credentials", len(conversion.Put.Credentials), "profiles", len(conversion.Put.Profiles), "policies", len(conversion.Put.Policies),
		"shared_approval_by_owner", conversion.Expected.SharedApprovalByOwner, "invalid_recorded_request", conversion.Expected.InvalidRecordedRequest)
}
