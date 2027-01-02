package actors

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/actortoken"
	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	// provisionBound bounds a spawn that creates or resumes its actor and provisions its
	// workspace: Agent Substrate's own bound on a lifecycle call.
	provisionBound = 20 * time.Minute
	// launchBound bounds a spawn into an actor whose launcher already serves its issue.
	launchBound = 2 * time.Minute
	// defaultProbeInterval is how often Observe looks again at each role it watches, from the
	// launcher links alone.
	defaultProbeInterval = 30 * time.Second
)

// Verifier verifies an actor token for one audience: internal/actortoken's Verifier.
type Verifier interface {
	Verify(ctx context.Context, raw, audience string) (actortoken.Actor, error)
}

// AlertSender delivers a Legion alert: the daemon's alertline.Route.
type AlertSender interface {
	Deliver(ctx context.Context, alert alertline.Alert) error
}

// Options configure a Runtime.
type Options struct {
	// Project is the project key, in uppercase; its actors live in Atespace(Project).
	Project string
	// Substrate is Agent Substrate's control API.
	Substrate substrate.Client
	// Owners is the daemon's store of its owner records.
	Owners Owners
	// Verifier verifies the actor token of each launcher's hello.
	Verifier Verifier
	// Actors is the `runtime: actors:` block.
	Actors *config.Actors
	// Start holds what every role's start is told (actorstart.Input); Spawn fills its Spec, Project,
	// Actor, StopGrace, Workspace and Session.
	Start actorstart.Input
	// StopGrace is config worker_stop_timeout_seconds: each start's and each stop's grace.
	StopGrace time.Duration
	// IssueRoles are the slots every issue actor serves: claim.Roles when empty. Its launcher also
	// serves each slot a later adoption adds (actorSlots), for the actor's whole life.
	IssueRoles []claim.Role
	// AgentRuns records the agent runs of each start; nil for none.
	AgentRuns launcherconn.AgentRuns
	// MergedHeads reads the merged heads of an issue for the read of its workspace before cleanup
	// deletes its actor; nil reads none.
	MergedHeads func(ctx context.Context, issue string) ([]string, error)
	// OwnJobWaits says whether an agent of the issue's actor has an open declared wait for its own
	// job (`task_wait.own_job`), from the daemon's one read of such waits, which also keeps a Legion
	// v2 pod from sleep; SuspendHold reads it. Nil holds every actor from a suspend.
	OwnJobWaits func(issue string) bool
	// Alerts delivers the runtime's alerts; nil logs them only.
	Alerts AlertSender
	// ProbeInterval is Observe's interval; defaultProbeInterval when zero.
	ProbeInterval time.Duration
	// Rescue is what an operator's admitted rescue uses: the claim writer's client and the copy.
	// Nil refuses each rescue.
	Rescue *Rescue
	// ProvisionBound overrides provisionBound, for tests.
	ProvisionBound    time.Duration
	Tokens            ProvisionTokens
	LeakCheck         LeakCheckReader
	GitHub            GitHubCredentials
	RepositoryRenames ghrepo.Renames
	PlanAgents        func(ctx context.Context, issue string) (map[claim.Agent]claim.Role, error)
	HeldSlots         func(ctx context.Context, issue string) (map[claim.Agent]claim.Role, error)
	TaskBranches      func(ctx context.Context, issue string) ([]string, error)
	ClaimProcess      func(ctx context.Context, token claim.Token) (StoredProcess, bool, error)
	RoleApps          appauth.RoleApps
	Log               *slog.Logger
	Now               func() time.Time
	// IssueRepository reads an issue's repository and its default branch, as the daemon's launches read them. The
	// runtime reads it to send an issue actor's adoption again on the reconnected link of a launcher that this
	// runtime adopted nothing into, as after the daemon's restart (readopt).
	IssueRepository func(ctx context.Context, issue string) (ghrepo.Repository, string, error)
}

// StoredProcess is what the daemon's store holds of a claim's current process: its locator, its role
// and the repository its place was built from. The runtime reads it for a running role it started
// nothing in, as after the daemon's restart, to refresh that role's GitHub files.
type StoredProcess struct {
	Locator    runtime.Locator
	Role       claim.Role
	Repository ghrepo.Repository
}

// ProvisionTokens mints the token an issue actor's workspace provision clones and fetches its
// repository with: the project's scoped GitHub identity, as a pod's provisioning Secret holds it.
// The adoption carries it to the actor's launcher; a runtime with none refuses an issue's spawn.
type ProvisionTokens interface {
	Token(ctx context.Context, repo ghrepo.Repository) (string, error)
}

// Runtime runs each issue's roles, and its project's controller, in Agent Substrate actors. See the
// package documentation.
type Runtime struct {
	launcherconn.Agents
	project, projectToken, atespace string

	substrate substrate.Client
	owners    Owners
	verifier  Verifier
	actors    *config.Actors
	rules     []substrate.Rule
	start     actorstart.Input
	stopGrace time.Duration

	issueRoles     []claim.Role
	mergedHeads    func(ctx context.Context, issue string) ([]string, error)
	ownJobWaits    func(issue string) bool
	alerts         AlertSender
	probeInterval  time.Duration
	rescue         *Rescue
	provisionBound time.Duration
	tokens         ProvisionTokens
	leakCheck      LeakCheckReader
	github         GitHubCredentials
	renames        ghrepo.Renames
	planAgents     func(ctx context.Context, issue string) (map[claim.Agent]claim.Role, error)
	heldSlots      func(ctx context.Context, issue string) (map[claim.Agent]claim.Role, error)
	taskBranches   func(ctx context.Context, issue string) ([]string, error)
	claimProcess   func(ctx context.Context, token claim.Token) (StoredProcess, bool, error)
	issueRepo      func(ctx context.Context, issue string) (ghrepo.Repository, string, error)
	roleApps       appauth.RoleApps
	adoptionWait   time.Duration
	log            *slog.Logger
	now            func() time.Time

	launchers *launcherconn.Launchers
	links     *launcherconn.Links

	keys sync.Map // owner key -> *sync.Mutex: one spawn, stop of an actor or cleanup at a time
	// activations holds, by actor UID, a chan struct{} of one slot: one resume at a time sent again for the
	// activation of an actor whose record holds none (activationFor).
	activations sync.Map
	// fenced holds, by actor UID, each actor whose admission a delete holds closed while it reads the actor (fence).
	fenced sync.Map
	// rescueCreates holds, by rescue transition, the time.Time from which no create of the rescue's pod can still
	// commit, for each rescue this daemon ran (rescueSettled): zero once the create answered or was refused.
	rescueCreates sync.Map

	mu       sync.Mutex
	watch    map[claim.Token]runtime.Locator
	repos    map[string]ghrepo.Repository
	places   map[string]runtime.SpawnSpec // by key, the place of the last adoption into an issue's actor (adoptedPlace), which readopt sends again
	sessions map[claim.Token]launchedSession
	gitHub   map[gitHubSlot]slotGitHub
	orphans  map[claim.Token]time.Time // when ReconcileOrphans first saw each unknown claim's generation run
	known    map[string]Owner          // live owner records this runtime read, by key, for the reads with no context
	loaded   bool                      // whether known holds every live record, read at the daemon's start
	observer *observer
}

type launchedSession struct {
	incarnation, session string
}

var _ runtime.Runtime = (*Runtime)(nil)

// New is the actor runtime of opts.
func New(opts Options) (*Runtime, error) {
	atespace, err := Atespace(opts.Project)
	if err != nil {
		return nil, err
	}
	projectToken, err := claim.ProjectToken(opts.Project)
	if err != nil {
		return nil, fmt.Errorf("actor runtime: %w", err)
	}
	switch {
	case opts.Substrate == nil:
		return nil, errors.New("actor runtime: no Agent Substrate client")
	case opts.Owners == nil:
		return nil, errors.New("actor runtime: no owner store")
	case opts.Verifier == nil:
		return nil, errors.New("actor runtime: no actor-token verifier")
	case opts.Actors == nil:
		return nil, errors.New("actor runtime: no runtime.actors block")
	case opts.StopGrace <= 0:
		return nil, fmt.Errorf("actor runtime: stop grace %s is not positive: it is config worker_stop_timeout_seconds", opts.StopGrace)
	}
	rules, err := egressRules(opts.Actors)
	if err != nil {
		return nil, err
	}
	r := &Runtime{
		project: opts.Project, projectToken: projectToken, atespace: atespace,
		substrate: opts.Substrate, owners: opts.Owners, verifier: opts.Verifier, actors: opts.Actors, rules: rules,
		start: opts.Start, stopGrace: opts.StopGrace,
		issueRoles: slices.Clone(opts.IssueRoles), mergedHeads: opts.MergedHeads, ownJobWaits: opts.OwnJobWaits, alerts: opts.Alerts,
		probeInterval: opts.ProbeInterval, provisionBound: opts.ProvisionBound, tokens: opts.Tokens, leakCheck: opts.LeakCheck, github: opts.GitHub,
		renames: opts.RepositoryRenames, planAgents: opts.PlanAgents, heldSlots: opts.HeldSlots, roleApps: opts.RoleApps, taskBranches: opts.TaskBranches,
		rescue: opts.Rescue, log: opts.Log, now: opts.Now, claimProcess: opts.ClaimProcess, issueRepo: opts.IssueRepository,
		links: launcherconn.NewLinks(), adoptionWait: adoptionWait,
		watch: map[claim.Token]runtime.Locator{}, repos: map[string]ghrepo.Repository{}, sessions: map[claim.Token]launchedSession{},
		gitHub:  map[gitHubSlot]slotGitHub{},
		orphans: map[claim.Token]time.Time{}, known: map[string]Owner{}, places: map[string]runtime.SpawnSpec{},
	}
	if len(r.issueRoles) == 0 {
		r.issueRoles = slices.Clone(claim.Roles)
	}
	if r.probeInterval <= 0 {
		r.probeInterval = defaultProbeInterval
	}
	if r.provisionBound <= 0 {
		r.provisionBound = provisionBound
	}
	if r.log == nil {
		r.log = slog.Default()
	}
	if r.now == nil {
		r.now = time.Now
	}
	r.launchers = launcherconn.New(opts.AgentRuns, r.podReport, r.log)
	r.Agents = r.launchers.Agents()
	r.launchers.Reported = r.reported
	r.links.Drain = r.drain
	return r, nil
}

// Launchers is the runtime's role launcher connections, for the daemon's agent routes.
func (r *Runtime) Launchers() *launcherconn.Launchers { return r.launchers }

// podReport takes the reports of a pod's launcher that an actor's launcher does not send: an actor
// has no memory guard and no volume trim, and its launcher restores nothing of a pod.
func (r *Runtime) podReport(session *launcherconn.Session, report shimwire.Frame) {
	r.log.Warn("actor runtime: an actor's role launcher sent a report of a pod's launcher; the runtime drops it",
		"claim", session.Token, "actor", session.PodUID, "frame", report.FrameType())
}

// lock holds the owner key's lock until the returned func runs.
func (r *Runtime) lock(key string) func() {
	held, _ := r.keys.LoadOrStore(key, &sync.Mutex{})
	mu := held.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// deliver sends the alert and answers nil only once its route took it: a runtime with no alert route, or a route with
// no alert topic, delivers nothing.
func (r *Runtime) deliver(ctx context.Context, a alertline.Alert) error {
	if r.alerts == nil {
		alertline.Log(ctx, r.log, a)
		return fmt.Errorf("the alert %s has no recipient: the actor runtime has no alert route", a.Key)
	}
	if err := r.alerts.Deliver(ctx, a); err != nil {
		r.log.Error("actor runtime: an alert could not be delivered", "kind", a.Kind, "issue", a.Issue, "error", err)
		return err
	}
	return nil
}

func (r *Runtime) alert(ctx context.Context, kind, issue, key, text string) error {
	a := alertline.Alert{Project: r.project, Kind: kind, Issue: issue, Key: key, Text: text}
	alertline.Log(ctx, r.log, a)
	if r.alerts == nil {
		return nil
	}
	if err := r.alerts.Deliver(ctx, a); err != nil && !errors.Is(err, alertline.ErrNoTopic) {
		r.log.Error("actor runtime: an alert could not be delivered", "kind", kind, "issue", issue, "error", err)
		return err
	}
	return nil
}

func (r *Runtime) stopFrame(generation uint64) shimwire.LauncherStop {
	return shimwire.LauncherStop{
		ID: "stop-" + strconv.FormatUint(generation, 10), Generation: generation,
		GraceMs: int(math.Ceil(r.stopGrace.Seconds() * 1000)),
	}
}

// checkOwnLocator refuses a locator that is not an actor locator of this runtime's atespace.
func (r *Runtime) checkOwnLocator(loc runtime.Locator) error {
	if err := loc.Validate(); err != nil {
		return err
	}
	switch {
	case loc.Runtime != runtime.RuntimeActors:
		return fmt.Errorf("actor runtime: locator %s is a %s locator", loc.Claim, loc.Runtime)
	case loc.Actor.Atespace != r.atespace:
		return fmt.Errorf("actor runtime: locator %s is in atespace %s, not %s", loc.Claim, loc.Actor.Atespace, r.atespace)
	}
	return nil
}

func (r *Runtime) locatorFor(token claim.Token, role claim.Role, owner Owner, generation uint64) runtime.Locator {
	return runtime.Locator{
		Runtime: runtime.RuntimeActors, Claim: token, Incarnation: runtime.ActorIncarnation(owner.UID, generation),
		Actor: &runtime.ActorLocator{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID, Role: role, RoleGeneration: generation},
	}
}

func (r *Runtime) record(loc runtime.Locator) {
	r.mu.Lock()
	r.watch[loc.Claim] = loc
	o := r.observer
	r.mu.Unlock()
	if o != nil {
		o.mark(loc.Claim)
	}
}

func (r *Runtime) recorded(token claim.Token) (runtime.Locator, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	loc, ok := r.watch[token]
	return loc, ok
}

// forgetIf forgets the claim's watched incarnation when it is loc's.
func (r *Runtime) forgetIf(loc runtime.Locator) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, ok := r.watch[loc.Claim]; ok && current.Incarnation == loc.Incarnation {
		delete(r.watch, loc.Claim)
	}
}

func (r *Runtime) forget(token claim.Token) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.watch, token)
}

// Stop ends the locator's generation of its role, when that generation runs: through the role's
// launcher, with the stop grace. The actor stays. A stop of an incarnation that another generation
// replaced sends nothing.
func (r *Runtime) Stop(ctx context.Context, loc runtime.Locator) error {
	if err := r.checkOwnLocator(loc); err != nil {
		return err
	}
	owner, ok, err := r.owners.ByUID(ctx, loc.Actor.UID)
	if err != nil {
		return fmt.Errorf("stop %s: read the owner record of actor %s: %w", loc.Claim, loc.Actor.UID, err)
	}
	if !ok || owner.Atespace != loc.Actor.Atespace || owner.Name != loc.Actor.Name {
		r.forgetIf(loc)
		return nil
	}
	generation := loc.Actor.RoleGeneration
	state, connected := r.launchers.State(loc.Claim, loc.Actor.UID)
	if connected && (state.Child == nil || state.Child.Generation != generation) {
		r.forgetIf(loc)
		return nil
	}
	stopping, cancel := context.WithTimeout(ctx, launchBound+r.stopGrace)
	defer cancel()
	if err := r.launchers.Stop(stopping, loc.Claim, loc.Actor.UID, r.stopFrame(generation)); err != nil {
		return fmt.Errorf("stop %s: %w", loc.Claim, err)
	}
	r.forgetIf(loc)
	return nil
}

// Release stops the claim's role process when it runs. The actor and its volume stay: only cleanup
// and an operator's rescued delete remove an actor.
func (r *Runtime) Release(ctx context.Context, k runtime.Known) error {
	if err := k.Validate(); err != nil {
		return fmt.Errorf("actor runtime: release: %w", err)
	}
	if k.Locator != nil {
		if err := r.Stop(ctx, *k.Locator); err != nil {
			return err
		}
	}
	r.forget(k.Claim)
	return nil
}

// Probe reads the locator's generation from its owner record and its role's launcher: it reads no
// actor state from Agent Substrate.
func (r *Runtime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	if err := r.checkOwnLocator(loc); err != nil {
		return runtime.Observation{}, err
	}
	return r.evaluate(ctx, loc)
}

func (r *Runtime) evaluate(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	observe := func(kind runtime.ObservationKind, format string, args ...any) (runtime.Observation, error) {
		return runtime.Observation{Locator: loc, Kind: kind, At: r.now(), Detail: fmt.Sprintf(format, args...)}, nil
	}
	a := loc.Actor
	owner, ok, err := r.owners.ByUID(ctx, a.UID)
	switch {
	case err != nil:
		return runtime.Observation{}, fmt.Errorf("probe %s: read the owner record of actor %s: %w", loc.Claim, a.UID, err)
	case !ok:
		return observe(runtime.Gone, "actor %s (uid %s) has no live owner record: it is gone", a.Name, a.UID)
	case owner.Atespace != a.Atespace || owner.Name != a.Name:
		return observe(runtime.Gone, "actor UID %s is recorded as %s/%s, not %s/%s", a.UID, owner.Atespace, owner.Name, a.Atespace, a.Name)
	case owner.Deleting():
		return observe(runtime.Gone, "actor %s (uid %s) is being deleted (%s)", a.Name, a.UID, owner.DeleteReason)
	}
	generation := a.RoleGeneration
	state, connected := r.launchers.State(loc.Claim, a.UID)
	exited := state.LastExit != nil && state.LastExit.Generation == generation
	switch {
	case connected && !exited && state.Child != nil && state.Child.Generation == generation:
		return observe(runtime.Alive, "actor %s (uid %s) role %s runs generation %d", a.Name, a.UID, a.Role, generation)
	case !connected:
		return observe(runtime.Uncertain, "actor %s (uid %s) role %s's launcher is not connected", a.Name, a.UID, a.Role)
	case state.Child != nil && state.Child.Generation != generation:
		return observe(runtime.NotRecordedProcess, "actor %s (uid %s) role %s runs generation %d, not the recorded %d",
			a.Name, a.UID, a.Role, state.Child.Generation, generation)
	case exited && state.LastExit.Code == shimwire.LauncherExitMissingCheckout:
		obs, _ := observe(runtime.Gone, "actor %s (uid %s) role %s could not prepare the requested checkout for generation %d",
			a.Name, a.UID, a.Role, generation)
		obs.Cause.Kind = runtime.DeathMissingCheckout
		return obs, nil
	case exited:
		return observe(runtime.Gone, "actor %s (uid %s) role %s reports generation %d exited (code %d, signal %s)",
			a.Name, a.UID, a.Role, generation, state.LastExit.Code, state.LastExit.Signal)
	case state.LastExit != nil:
		return observe(runtime.NotRecordedProcess, "actor %s (uid %s) role %s last exited generation %d, not the recorded %d",
			a.Name, a.UID, a.Role, state.LastExit.Generation, generation)
	}
	return observe(runtime.Gone, "actor %s (uid %s) role %s's launcher reports no child", a.Name, a.UID, a.Role)
}

// observer marks the claims whose launcher reported, and which Observe evaluates next.
type observer struct {
	mu    sync.Mutex
	dirty map[claim.Token]bool
	wake  chan struct{}
}

func (o *observer) mark(token claim.Token) {
	o.mu.Lock()
	o.dirty[token] = true
	o.mu.Unlock()
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

func (o *observer) next() (claim.Token, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.dirty) == 0 {
		return "", false
	}
	tokens := make([]claim.Token, 0, len(o.dirty))
	for token := range o.dirty {
		tokens = append(tokens, token)
	}
	token := slices.Min(tokens)
	delete(o.dirty, token)
	return token, true
}

func (r *Runtime) reported(token claim.Token) {
	r.mu.Lock()
	o := r.observer
	r.mu.Unlock()
	if o != nil {
		o.mark(token)
	}
}

// Observe reports each watched role's state when its launcher reports, and again every
// ProbeInterval, from the owner records and the launcher links: it reads no actor state from Agent
// Substrate. One Observe runs at a time; its channel closes when ctx ends.
func (r *Runtime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	r.mu.Lock()
	if r.observer != nil {
		r.mu.Unlock()
		return nil, errors.New("actor runtime: already observed; one Observe runs at a time")
	}
	o := &observer{dirty: map[claim.Token]bool{}, wake: make(chan struct{}, 1)}
	for token := range r.watch {
		o.dirty[token] = true
	}
	r.observer = o
	r.mu.Unlock()

	if r.github != nil {
		go r.refreshGitHubEvery(ctx)
	}
	out := make(chan runtime.Observation)
	go func() {
		defer close(out)
		defer func() {
			r.mu.Lock()
			r.observer = nil
			r.mu.Unlock()
		}()
		tick := time.NewTicker(r.probeInterval)
		defer tick.Stop()
		for {
			for {
				token, ok := o.next()
				if !ok {
					break
				}
				loc, ok := r.recorded(token)
				if !ok {
					continue
				}
				obs, err := r.evaluate(ctx, loc)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					r.log.Warn("actor runtime: observe cannot read a role", "claim", token, "error", err)
					continue
				}
				if current, ok := r.recorded(token); !ok || current.Incarnation != loc.Incarnation {
					continue
				}
				select {
				case <-ctx.Done():
					return
				case out <- obs:
				}
				if obs.Kind == runtime.Gone || obs.Kind == runtime.NotRecordedProcess {
					r.forgetIf(loc)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-o.wake:
			case <-tick.C:
				r.mu.Lock()
				for token := range r.watch {
					o.mu.Lock()
					o.dirty[token] = true
					o.mu.Unlock()
				}
				r.mu.Unlock()
			}
		}
	}()
	return out, nil
}

// ReconcileOrphans stops each role generation a launcher runs whose claim is not known, once this
// runtime has seen it so for grace, and at the daemon's start (grace 0) reads the live owner
// records. It reads no actor's state from Agent Substrate (spec-live 216) and deletes no actor:
// only cleanup, which reads the actor's saved reports first, deletes one.
func (r *Runtime) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	keep := map[claim.Token]bool{}
	for _, k := range known {
		keep[k.Claim] = true
	}
	now := r.now()
	var errs []error
	seen := map[claim.Token]bool{}
	for _, session := range r.launchers.Sessions() {
		state, connected := r.launchers.State(session.Token, session.PodUID)
		if !connected || state.Child == nil || keep[session.Token] {
			continue
		}
		seen[session.Token] = true
		r.mu.Lock()
		since, ok := r.orphans[session.Token]
		if !ok {
			since = now
			r.orphans[session.Token] = now
		}
		r.mu.Unlock()
		if now.Sub(since) < grace {
			continue
		}
		r.log.Info("actor runtime: stops a role generation no known claim holds",
			"claim", session.Token, "actor", session.PodUID, "generation", state.Child.Generation)
		stopping, cancel := context.WithTimeout(ctx, launchBound+r.stopGrace)
		err := r.launchers.Stop(stopping, session.Token, session.PodUID, r.stopFrame(state.Child.Generation))
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("stop the orphaned generation %d of %s: %w", state.Child.Generation, session.Token, err))
		}
	}
	r.mu.Lock()
	for token := range r.orphans {
		if !seen[token] {
			delete(r.orphans, token)
		}
	}
	r.mu.Unlock()
	if grace == 0 {
		errs = append(errs, r.loadOwners(ctx))
	}
	return errors.Join(errs...)
}

// loadOwners reads the live owner records, the daemon's own record of its actors, at the daemon's
// start alone (grace 0), not on a timer. The owner reads its own record and no actor's state, so it
// lists no actor of the atespace.
func (r *Runtime) loadOwners(ctx context.Context) error {
	owners, err := r.owners.List(ctx)
	if err != nil {
		return fmt.Errorf("read the actor owner records: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, o := range owners {
		if !o.Deleting() {
			r.known[o.Key] = o
		}
	}
	r.loaded = true
	return nil
}

func (r *Runtime) ProvisionsWorkspaces() bool { return true }

func (r *Runtime) ProvisionBound() time.Duration { return r.provisionBound }

func (r *Runtime) LaunchBound() time.Duration { return launchBound }

// PodDrift refuses with runtime.ErrNoPodReplacement: an actor moves to another template by a
// suspend, an update and a resume at its next suspend, which this runtime does not do yet.
func (r *Runtime) PodDrift(_ context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	return nil, fmt.Errorf("actor runtime: pod drift of %s: %w", k.Claim, runtime.ErrNoPodReplacement)
}

// ReplacePod refuses with runtime.ErrNoPodReplacement, for the same reason, and never calls due.
func (r *Runtime) ReplacePod(_ context.Context, k runtime.Known, _ func(context.Context) error) error {
	return fmt.Errorf("actor runtime: replace the pod of %s: %w", k.Claim, runtime.ErrNoPodReplacement)
}

// PodRepository is the repository the claim's issue actor was adopted for by this daemon.
func (r *Runtime) PodRepository(_ context.Context, k runtime.Known) (string, error) {
	issue, ok := k.Claim.IssueKey()
	if !ok {
		return "", nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	repo, ok := r.repos[issue]
	if !ok {
		return "", nil
	}
	return repo.String(), nil
}
