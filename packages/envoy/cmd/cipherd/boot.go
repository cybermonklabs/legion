package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const (
	// candidateUnusableMessage is of a candidate this process never tries again: its files are read
	// once, at the start.
	candidateUnusableMessage = "broker: the candidate policy cannot be used; this process serves the committed policy, holds no candidate, and keeps an activation waiting until it restarts"
	candidateUnloadedMessage = "broker: the candidate policy did not load; this process serves the committed policy, holds no candidate yet, and tries again"
	candidateLoadedMessage   = "broker: the candidate policy has loaded, and this process holds it ready"
	candidateFixedMessage    = "broker: the candidate policy changes settings that this process also reads once at its start; what the policy decides follows the switch, and the login of a machine listed here follows at the next restart"
)

// candidateStartWait bounds how long the first load of the candidate may delay a start that can
// serve without it.
const candidateStartWait = 30 * time.Second

// policyBundle is one policy generation as the deployment mounts it: its profiles file, the whole
// configuration a broker of that generation runs with, and the private destinations its dpop
// blocks bind.
type policyBundle struct {
	cfg       config.Config
	profiles  policy.Profiles
	upstreams []config.PrivateUpstream
	identity  policyIdentity
	// fixed is each setting this candidate changes that a process also reads once at its start.
	fixed []string
}

// readGenerations reads the policy this deployment serves and the candidate it mounts beside it,
// nil for none, and makes every start check of each that needs no database. A candidate that fails
// one is unusable: whether that ends the start is for the committed head to say.
func readGenerations(getenv func(string) string) (active policyBundle, candidate *policyBundle, unusable, err error) {
	var settings map[string]string
	path := strings.TrimSpace(getenv("BROKER_CANDIDATE_POLICY_SETTINGS_FILE"))
	if path != "" && strings.TrimSpace(getenv("BROKER_CANDIDATE_PROFILES_FILE")) != "" {
		var faults []string
		if settings, faults = readSettingsFile(path); len(faults) > 0 {
			unusable = fmt.Errorf("BROKER_CANDIDATE_POLICY_SETTINGS_FILE: %s: %s", path, strings.Join(faults, "; "))
		}
	}
	var cfg config.Config
	var next *config.Config
	if unusable != nil {
		cfg, err = config.LoadActive(getenv)
	} else if cfg, next, err = config.LoadGenerations(getenv, settings); errors.Is(err, config.ErrCandidate) {
		unusable, err = err, nil
	}
	if err != nil {
		return policyBundle{}, nil, nil, err
	}
	profiles, err := readStartFiles(cfg)
	if err != nil {
		return policyBundle{}, nil, nil, err
	}
	var nextProfiles policy.Profiles
	if next != nil {
		if nextProfiles, err = readStartFiles(*next); err != nil {
			next, unusable = nil, fmt.Errorf("%w: %w", config.ErrCandidate, err)
		}
	}
	upstreams := cfg.ProxyPrivateUpstreams
	switch {
	case next != nil:
		upstreams = config.UpstreamsOf(profiles.FileRules(), nextProfiles.FileRules(), upstreams)
	case unusable != nil:
		upstreams = config.UpstreamsOfActive(profiles.FileRules(), upstreams)
	}
	if active, err = newPolicyBundle(cfg, profiles, upstreams); err != nil {
		return policyBundle{}, nil, nil, err
	}
	if next == nil {
		return active, nil, unusable, nil
	}
	held, err := newPolicyBundle(*next, nextProfiles, config.UpstreamsOf(nextProfiles.FileRules(), profiles.FileRules(), next.ProxyPrivateUpstreams))
	if err == nil && held.identity != active.identity && held.identity.generation == active.identity.generation {
		err = fmt.Errorf("its profiles file is of generation %d, as the active one is, and the two policies differ: a changed profiles file or configuration needs a higher generation", held.identity.generation)
	}
	if err != nil {
		return active, nil, fmt.Errorf("%w: %w", config.ErrCandidate, err), nil
	}
	// The identity providers are opened once, over the machines of both generations but those that
	// take a dropped machine's fixed session name: such a one logs in after the next start.
	_, waiting := cfg.Identity.WithMachinesOf(next.Identity)
	for _, account := range waiting {
		held.fixed = append(held.fixed, "BROKER_VM_SERVICES="+account)
	}
	return active, &held, nil, nil
}

// readStartFiles refuses the settings no broker may start with, and then reads cfg's profiles file.
func readStartFiles(cfg config.Config) (policy.Profiles, error) {
	backend, err := backends.Lookup(cfg.Secrets.Store())
	if err != nil {
		return policy.Profiles{}, err
	}
	for _, refused := range []error{
		refusePortZeroPublicURLInProduction(cfg.PublicURL, backend),
		refuseHTTPEdgeURLsInProduction(cfg.EdgeURL, cfg.EdgeMachineLoginURL, backend),
		refuseAirlockTestSettingsInProduction(cfg, backend),
		refuseTestTimeUnitInOrdinaryBuild(cfg, testTimeUnitAllowed),
		refuseHoldReadWithoutOperator(cfg),
	} {
		if refused != nil {
			return policy.Profiles{}, refused
		}
	}
	return readProfiles(cfg.ProfilesFile, serviceNames(cfg))
}

func newPolicyBundle(cfg config.Config, profiles policy.Profiles, upstreams []config.PrivateUpstream) (policyBundle, error) {
	rules := profiles.FileRules()
	for _, refused := range []error{
		cfg.RequireAirlock(config.AirlockSubjects(rules)),
		config.ResultsEntryRules(rules, cfg.Identity.ResultWorkflows()),
		config.ProxyMintedRules(rules, upstreams),
	} {
		if refused != nil {
			return policyBundle{}, refused
		}
	}
	_, configuration, err := cfg.PolicyConfiguration.Descriptor()
	if err != nil {
		return policyBundle{}, err
	}
	return policyBundle{cfg: cfg, profiles: profiles, upstreams: upstreams,
		identity: policyIdentity{profiles.Generation(), profiles.FileDigest(), configuration}}, nil
}

// selectPolicyBundle is the generation this process serves under head, and the one it holds ready
// beside it, nil for none. With no candidate of its own, the first load refuses a head that active
// cannot reach. A start after the activation and before the apply makes the candidate the
// deployment's own policy serves the candidate: active alone could not hold the head. It holds no
// candidate of a generation that is not above the one it serves, since nothing can activate that.
// unusable is why the mounted candidate is not given here: it ends the start only where active
// cannot serve.
func selectPolicyBundle(head policyrev.Head, active policyBundle, candidate *policyBundle, unusable error) (serve policyBundle, hold *policyBundle, err error) {
	switch {
	case candidate != nil && candidate.identity != active.identity && candidate.identity.of(head):
		return *candidate, nil, nil
	case head.Revision == 0, active.identity.of(head):
		if candidate != nil && candidate.identity.generation > active.identity.generation {
			hold = candidate
		}
		return active, hold, nil
	case active.identity.generation > head.ProfileGeneration:
		// active waits for its own activation, and a process that serves nothing holds no candidate.
		return active, nil, nil
	case unusable != nil:
		return policyBundle{}, nil, fmt.Errorf("broker: the committed policy head is not of the active policy, and the candidate cannot be used: active %s; head revision=%d %s: %w",
			active.identity, head.Revision, headIdentity(head), unusable)
	case candidate == nil, candidate.identity == active.identity:
		return active, nil, nil
	}
	return policyBundle{}, nil, fmt.Errorf("broker: the committed policy head is of neither policy this process is given, so it cannot serve: active %s; candidate %s; head revision=%d %s",
		active.identity, candidate.identity, head.Revision, headIdentity(head))
}

// generation is a policyBundle this process can serve, with the secret store it opened for it.
type generation struct {
	policyBundle
	backend  secretstore.Backend
	opened   secretstore.Opened
	settings api.StoreSettings
	// besideServed is whether opened is the served generation's own store.
	besideServed bool
}

// openGeneration opens b's secret store, or shares beside's where both name the same one: a store
// with a request budget would otherwise spend it twice.
func openGeneration(ctx context.Context, b policyBundle, beside *generation, database secretstore.Database) (*generation, error) {
	g := &generation{policyBundle: b}
	var err error
	if g.backend, err = backends.Lookup(b.cfg.Secrets.Store()); err != nil {
		return nil, err
	}
	if beside != nil && reflect.DeepEqual(beside.cfg.Secrets, b.cfg.Secrets) {
		g.opened = beside.opened
		g.opened.Close = nil
		g.besideServed = true
	} else {
		if g.opened, err = g.backend.OpenStore(ctx, b.cfg.Secrets, secretstore.OpenEnv{Log: slog.Default(), Database: database, Now: time.Now}); err != nil {
			return nil, err
		}
		slog.Info("secret store", "store", g.backend.Name(), "credentials", g.opened.Credentials)
	}
	if err := personContainersRefusal(b.cfg.PersonContainers, g.backend.Name(), g.opened.Writer, b.profiles.Kinds()); err != nil {
		g.close()
		return nil, err
	}
	return g, nil
}

func (g *generation) close() {
	if g.opened.Close == nil {
		return
	}
	if err := g.opened.Close(); err != nil {
		slog.Warn("broker: closing a secret store", "store", g.backend.Name(), "error", err)
	}
}

// describe is what the API answers of this generation's store, with providers, the identity
// providers' own fields.
func (g *generation) describe(providers map[string]string) error {
	fields := g.cfg.Secrets.Settings()
	if err := settingsfields.Merge(fields, providers); err != nil {
		return err
	}
	if err := api.CheckSettingsFields(fields); err != nil {
		return err
	}
	g.settings = api.StoreSettings{Name: g.backend.Name(), Prefix: g.cfg.Secrets.Prefix(), Fields: fields}
	if len(g.cfg.PersonContainers) > 0 {
		g.settings.Writer = g.opened.Writer
	}
	return nil
}

// loader is base, the loader of either generation, for g and its groups' view.
func (g *generation) loader(base policy.Loader, view record.Directory) policy.Loader {
	base.Profiles, base.Configuration, base.Store, base.Groups = g.profiles, g.cfg.PolicyConfiguration, g.opened.Store, view
	base.Attribution = attribution(g.cfg)
	return base
}

// generations is the generation this process starts to serve and the one it holds ready, nil for
// none. The boot settles both, and nothing changes them after it: which of the two is live is in
// the policy set an operation captured. candidate is what asCandidate answers of them.
type generations struct {
	served, held *generation
	candidate    policyIdentity
}

// asCandidate is which of serve and hold this process was given as its candidate, beside active as its
// own policy, and zero for neither. After an activation and before the apply that follows it, that is
// the one it serves.
func asCandidate(active, serve policyBundle, hold *policyBundle) policyIdentity {
	switch {
	case hold != nil:
		return hold.identity
	case serve.identity != active.identity:
		return serve.identity
	}
	return policyIdentity{}
}

// openGenerations selects both generations by the committed head and opens the store of each. A
// candidate whose store does not open is unusable, as one that failed a start check is.
func openGenerations(ctx context.Context, st *store.Store, active policyBundle, candidate *policyBundle, unusable error) (*generations, error) {
	serve, hold := active, (*policyBundle)(nil)
	if candidate != nil || unusable != nil {
		head, err := st.PolicyIdentity(ctx)
		if err != nil {
			return nil, fmt.Errorf("broker: read the policy head to choose the policy to serve: %w", err)
		}
		if serve, hold, err = selectPolicyBundle(head, active, candidate, unusable); err != nil {
			return nil, err
		}
	}
	served, err := openGeneration(ctx, serve, nil, st.SecretStoreDatabase())
	if err != nil {
		return nil, err
	}
	g := &generations{served: served, candidate: asCandidate(active, serve, hold)}
	if hold != nil {
		if g.held, err = openGeneration(ctx, *hold, served, st.SecretStoreDatabase()); err != nil {
			unusable = fmt.Errorf("%w: %w", config.ErrCandidate, err)
		} else if len(hold.fixed) > 0 {
			slog.Warn(candidateFixedMessage, "settings", hold.fixed)
		}
	}
	if unusable != nil {
		g.drop(unusable)
	}
	return g, nil
}

func (g *generations) all() []*generation {
	if g.held == nil {
		return []*generation{g.served}
	}
	return []*generation{g.served, g.held}
}

// record puts in row what an activation, and a registration after one, compare this process by: the
// policy it was given as its candidate, and config.Config.AccessDigest of the newest generation it was
// given. An activation compares that digest between the processes that hold that generation, as their
// candidate or as what they serve, and store.RegisterPolicyReplica with those of the activation of
// the candidate.
func (g *generations) record(row *store.PolicyReplica) {
	row.CandidateGeneration, row.CandidateProfileFileDigest, row.CandidateConfigurationDigest =
		g.candidate.generation, g.candidate.file, g.candidate.configuration
	newest := g.served
	if g.held != nil {
		newest = g.held
	}
	row.AccessDigest = newest.cfg.AccessDigest
}

// of is the generation set is of. A set of no committed revision is the served one's.
func (g *generations) of(set *policy.Set) *generation {
	if set != nil && g.held != nil && g.held.identity.of(set.Head) {
		return g.held
	}
	return g.served
}

// named is why the live generation's settings name an account (podperson.Persons.Named), asked at
// each decision: an account only the candidate's settings name stays a person's until the switch, and
// one only the served settings name is a person's from it on. live answers nil until the first
// policy has loaded, and the served generation answers then.
func (g *generations) named(live func() *policy.Set) func(account string) string {
	why := map[*generation]map[string]string{}
	for _, generation := range g.all() {
		why[generation] = settingsNamed(generation.cfg)
	}
	return func(account string) string { return why[g.of(live())][account] }
}

// union is every entry of read, a setting whose entries each Config holds for its own generation
// alone (config.LoadGenerations). An entry does nothing under a policy that does not list what it is
// about, so what is built once for both generations is given all of them.
func (g *generations) union(read func(config.Config) map[string]string) map[string]string {
	merged := map[string]string{}
	for _, generation := range g.all() {
		maps.Copy(merged, read(generation.cfg))
	}
	return merged
}

// proxied is what either generation proxies (config.AirlockSubjects). The proxy's port is bound for
// both, and carries nothing the policy it captured does not proxy.
func (g *generations) proxied() []string {
	var subjects []string
	for _, generation := range g.all() {
		subjects = append(subjects, config.AirlockSubjects(generation.profiles.FileRules())...)
	}
	return subjects
}

// loadChosen is the first load of the policy this start chose, served, and, where that fails
// because candidate was activated between the choice and the load, the load of the candidate's own.
func loadChosen(served func() (*policy.Current, error), candidate policyIdentity, head func() (policyrev.Head, error), activated func() (*policy.Current, error)) (*policy.Current, error) {
	current, err := served()
	if err == nil {
		return current, nil
	}
	if now, headErr := head(); headErr != nil || !candidate.of(now) {
		return nil, err
	}
	return activated()
}

// using is the first generation that uses reports true of, the served one before the held one, and
// nil for none: what only one of them needs is built from its own configuration.
func (g *generations) using(uses func(*generation) bool) *generation {
	if at := slices.IndexFunc(g.all(), uses); at >= 0 {
		return g.all()[at]
	}
	return nil
}

// dispatchProjects is what this process asks of Dispatch: a decision's project checks and the hold of a
// person.
type dispatchProjects interface {
	projectaccess.Access
	hold.Access
}

// projects is the client of the Dispatch that the live policy's BROKER_PROJECT_ACCESS_URL names, and nil
// where neither generation names one. open builds the client of one generation, given the one built
// before it, nil for none. Two are built only where the generations name different ones.
func (g *generations) projects(live func() *policy.Set, open func(cfg config.Config, first *projectaccess.Client) *projectaccess.Client) dispatchProjects {
	checking := g.using(func(g *generation) bool { return g.cfg.ProjectAccessURL != "" })
	if checking == nil {
		return nil
	}
	first := open(checking.cfg, nil)
	if g.held == nil || g.held.cfg.ProjectAccessURL == "" || g.held.cfg.ProjectAccessURL == checking.cfg.ProjectAccessURL {
		return first
	}
	next := open(g.held.cfg, first)
	forPolicy := func(set *policy.Set) *projectaccess.Client {
		if g.of(set) == g.held {
			return next
		}
		return first
	}
	return liveProjects{of: func() *projectaccess.Client { return forPolicy(live()) }, forPolicy: forPolicy}
}

// liveProjects supplies the current reader for the hold gate and the captured reader for project checks.
type liveProjects struct {
	of        func() *projectaccess.Client
	forPolicy func(*policy.Set) *projectaccess.Client
}

func (p liveProjects) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	return p.of().Access(ctx, project, person)
}

func (p liveProjects) MemberKind(ctx context.Context, person string) (string, error) {
	return p.of().MemberKind(ctx, person)
}

func (p liveProjects) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	return p.of().States(ctx, projects)
}

func (p liveProjects) Person(ctx context.Context, person string) (projectaccess.PersonAnswer, error) {
	return p.of().Person(ctx, person)
}

func (p liveProjects) KeptHold(ctx context.Context, person string) (projectaccess.KeptStanding, bool, error) {
	return p.of().KeptHold(ctx, person)
}

func (g *generations) daemonProjects(current *policy.Current, registry *identity.Registry) func(context.Context, string, string) ([]string, bool, error) {
	var active, candidate map[string]string
	if g.held != nil {
		active = g.served.cfg.Identity.MachineServices()
		candidate = g.held.cfg.Identity.MachineServices()
	}
	return func(ctx context.Context, account, issuer string) ([]string, bool, error) {
		set, err := current.AtHeadGeneration(ctx)
		if err != nil {
			return nil, false, err
		}
		_, served := active[account]
		_, held := candidate[account]
		servesCandidate := g.of(set) == g.held
		if served != held && held != servesCandidate {
			return nil, false, nil
		}
		projects, listed := registry.ProjectsForAccount(account, issuer)
		return projects, listed, nil
	}
}

// upstreams is the private destinations of both generations. It names where a host is, and lets no
// request reach it: the proxy decides each by the policy it captured.
func (g *generations) upstreams() []config.PrivateUpstream {
	upstreams := slices.Clone(g.served.upstreams)
	if g.held != nil {
		for _, upstream := range g.held.upstreams {
			if !slices.ContainsFunc(upstreams, func(u config.PrivateUpstream) bool { return u.Host == upstream.Host }) {
				upstreams = append(upstreams, upstream)
			}
		}
	}
	return upstreams
}

// drop gives up the held generation, for good.
func (g *generations) drop(err error) {
	slog.Error(candidateUnusableMessage, "error", err)
	if g.held != nil {
		g.held.close()
	}
	g.held = nil
}

func (g *generations) close() {
	for _, generation := range g.all() {
		generation.close()
	}
}

// groupViews lets two policies name their groups to one reader. Want replaces what the reader
// reads, so each load of one policy would otherwise drop the groups only the other names, and the
// broker would refuse their members until that one loaded again.
type groupViews struct {
	reader record.Directory
	mu     sync.Mutex
	wanted [2][]string
}

type groupView struct {
	record.Directory
	views *groupViews
	at    int
}

func newGroupViews(reader record.Directory) (served, held record.Directory) {
	views := &groupViews{reader: reader}
	return groupView{reader, views, 0}, groupView{reader, views, 1}
}

func (v groupView) Want(names []string) {
	v.views.mu.Lock()
	defer v.views.mu.Unlock()
	v.views.wanted[v.at] = slices.Clone(names)
	v.views.reader.Want(slices.Concat(v.views.wanted[0], v.views.wanted[1]))
}

// holdCandidate loads the candidate and gives it to current, within wait. withdraw takes back what
// this process's row offers of it (policyReplica.Withdraw).
func holdCandidate(serving context.Context, current *policy.Current, loader policy.Loader, withdraw func(context.Context) error, wait time.Duration) error {
	first, cancel := context.WithTimeout(serving, wait)
	defer cancel()
	candidate, err := policy.NewCandidateOn(first, loader, clock.Real())
	if err != nil {
		return err
	}
	current.HoldCandidate(serving, candidate, withdraw)
	return nil
}

// prepareCandidate has hold load the candidate, and has it try again every interval where it
// cannot: the committed policy is served meanwhile.
func prepareCandidate(serving context.Context, hold func(wait time.Duration) error, every time.Duration) {
	err := hold(candidateStartWait)
	if err == nil || serving.Err() != nil {
		return
	}
	slog.Error(candidateUnloadedMessage, "error", err, "next", every)
	go func() {
		for {
			next := time.NewTimer(every)
			select {
			case <-serving.Done():
				next.Stop()
				return
			case <-next.C:
			}
			if hold(policy.PrepareEvery) == nil {
				slog.Info(candidateLoadedMessage)
				return
			}
		}
	}()
}

// followHead switches current to the candidate where an activation committed since this start read
// the head, and then waits for the reads of the groups that only the candidate names. A switch that
// fails is tried again by the replica's own goroutine.
func followHead(serving context.Context, current *policy.Current, groupReader *groups.Reader) {
	if err := current.FollowHead(serving); err != nil {
		slog.Warn(policyAdoptFailedMessage, "error", err)
	}
	reads, cancel := context.WithTimeout(serving, firstGroupReadsWait)
	defer cancel()
	groupReader.WaitReads(reads)
}

type brokerBoot struct {
	LoadPolicy       func(ctx context.Context) (*policy.Current, error)
	StartListener    func(ctx context.Context, current *policy.Current, onConnected func())
	Listen           func() (net.Listener, error)
	ListenAirlock    func() (net.Listener, error)
	ListenAirlockTLS func() (net.Listener, error)
	ListenEdge       func() (net.Listener, error)
	ListenMetrics    func() (net.Listener, error)
	ListenWait       time.Duration
	Catchup          func(ctx context.Context, current *policy.Current) error
	// Prepare loads the candidate this process holds ready, nil for none. It runs before the bind,
	// so the first row this process writes can offer the candidate.
	Prepare func(ctx context.Context, current *policy.Current)
	Log     *slog.Logger
}

type booted struct {
	Serving            context.Context
	EndServing         context.CancelFunc
	Policy             *policy.Current
	Listener           net.Listener
	AirlockListener    net.Listener
	AirlockTLSListener net.Listener
	EdgeListener       net.Listener
	MetricsListener    net.Listener
}

func boot(ctx context.Context, b brokerBoot) (booted, error) {
	if b.ListenMetrics == nil {
		return booted{}, errors.New("broker: the boot was given no metrics port to bind")
	}
	serving, endServing := context.WithCancel(context.WithoutCancel(ctx))

	current, err := b.LoadPolicy(serving)
	if err != nil {
		endServing()
		return booted{}, err
	}
	if ctx.Err() != nil {
		b.Log.Info("broker: signalled while starting up, before it had bound anything", "stage", "the first policy load")
		endServing()
		return booted{}, nil
	}

	firstListen := make(chan struct{}, 1)
	b.StartListener(serving, current, func() {
		select {
		case firstListen <- struct{}{}:
		default:
		}
	})
	select {
	case <-firstListen:
		if err := b.Catchup(serving, current); err != nil {
			b.Log.Warn("broker: serving without the boot's catch-up policy load, so a retag another pod served while this one was starting may not be in force here until its five-minute reload", "error", err)
		}
		if ctx.Err() != nil {
			b.Log.Info("broker: signalled while starting up, before it had bound anything", "stage", "the catch-up policy load")
			endServing()
			return booted{}, nil
		}
	case <-time.After(b.ListenWait):
		b.Log.Warn("broker: binding before the reread listener has had an answer", "waited", b.ListenWait)
	}
	if b.Prepare != nil {
		b.Prepare(serving, current)
		if ctx.Err() != nil {
			b.Log.Info("broker: signalled while starting up, before it had bound anything", "stage", "the candidate policy load")
			endServing()
			return booted{}, nil
		}
	}

	var bound []net.Listener
	bind := func(listen func() (net.Listener, error)) (net.Listener, error) {
		listener, err := listen()
		if err == nil {
			bound = append(bound, listener)
		}
		return listener, err
	}
	refuse := func(err error) (booted, error) {
		for _, listener := range bound {
			listener.Close()
		}
		endServing()
		return booted{}, err
	}

	listener, err := bind(b.Listen)
	if err != nil {
		return refuse(err)
	}
	var airlockListener net.Listener
	if b.ListenAirlock != nil {
		if airlockListener, err = bind(b.ListenAirlock); err != nil {
			return refuse(err)
		}
	}
	var airlockTLSListener net.Listener
	if b.ListenAirlockTLS != nil {
		if airlockTLSListener, err = bind(b.ListenAirlockTLS); err != nil {
			return refuse(err)
		}
	}
	var edgeListener net.Listener
	if b.ListenEdge != nil {
		if edgeListener, err = bind(b.ListenEdge); err != nil {
			return refuse(err)
		}
	}
	metricsListener, err := bind(b.ListenMetrics)
	if err != nil {
		return refuse(err)
	}
	return booted{Serving: serving, EndServing: endServing, Policy: current, Listener: listener,
		AirlockListener: airlockListener, AirlockTLSListener: airlockTLSListener,
		EdgeListener: edgeListener, MetricsListener: metricsListener}, nil
}

func listenTCP(addr string) func() (net.Listener, error) {
	return func() (net.Listener, error) { return net.Listen("tcp", addr) }
}

func listenAirlockTLS(addr string, cert tls.Certificate) (net.Listener, error) {
	return tls.Listen("tcp", addr, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
		NextProtos:   []string{"http/1.1"},
	})
}

type brokerStop struct {
	Drain           time.Duration
	DrainNow        <-chan struct{}
	Draining        func(bool)
	Shutdown        func(ctx context.Context) error
	WaitDetached    func(ctx context.Context) error
	WaitKept        func(ctx context.Context) error
	ShutdownAirlock func(ctx context.Context) error
	ShutdownEdge    func(ctx context.Context) error
	ShutdownMetrics func(ctx context.Context) error
	// Answered is told once, when every shutdown has returned, whether all handlers that answer a
	// caller have returned too. nil tells nobody.
	Answered   func(all bool)
	EndServing func()
	CloseStore func()
	Log        *slog.Logger
}

func stop(ctx context.Context, s brokerStop) {
	s.Log.Info("broker draining", "drain", wholeSeconds(s.Drain))
	s.Draining(true)
	if s.Drain > 0 {
		timer := time.NewTimer(s.Drain)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-s.DrainNow:
			s.Log.Info("broker: a second signal ended the drain early")
		}
	}
	s.Log.Info("broker shutting down")
	shutdownCtx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()
	airlockDrained := drainBeside(shutdownCtx, s.ShutdownAirlock)
	edgeDrained := drainBeside(shutdownCtx, s.ShutdownEdge)
	metricsDrained := drainBeside(shutdownCtx, s.ShutdownMetrics)
	apiDrained := drainBeside(shutdownCtx, s.Shutdown)
	all := true
	if err, _ := waitDrained(shutdownCtx, apiDrained); err != nil {
		s.Log.Warn("broker: shutdown", "error", err)
		all = false
	}
	if s.WaitDetached != nil {
		if err, _ := waitDrained(shutdownCtx, drainBeside(shutdownCtx, s.WaitDetached)); err != nil {
			s.Log.Warn("broker: a reread run after its answer was still running when the shutdown's budget ran out", "error", err)
		}
	}
	if err, confirmed := waitDrained(shutdownCtx, airlockDrained); err != nil {
		s.Log.Warn("broker: airlock proxy shutdown", "error", err)
		all = all && confirmed && !errors.Is(err, proxy.ErrStillAnswering)
	}
	if err, _ := waitDrained(shutdownCtx, edgeDrained); err != nil {
		s.Log.Warn("broker: edge shutdown", "error", err)
		all = false
	}
	if err, _ := waitDrained(shutdownCtx, metricsDrained); err != nil {
		s.Log.Warn("broker: metrics shutdown", "error", err)
	}
	if s.WaitKept != nil {
		if err, _ := waitDrained(shutdownCtx, drainBeside(shutdownCtx, s.WaitKept)); err != nil {
			s.Log.Warn("broker: an answer of Dispatch's about a person was still being stored when the shutdown's budget ran out", "error", err)
		}
	}
	if s.Answered != nil {
		s.Answered(all)
	}
	s.EndServing()
	s.CloseStore()
}

func drainBeside(ctx context.Context, shutdown func(context.Context) error) <-chan error {
	drained := make(chan error, 1)
	if shutdown == nil {
		drained <- nil
		return drained
	}
	go func() { drained <- shutdown(ctx) }()
	return drained
}

// waitDrained distinguishes a callback's result from the caller running out of time.
func waitDrained(ctx context.Context, done <-chan error) (error, bool) {
	select {
	case err := <-done:
		return err, true
	default:
	}
	select {
	case err := <-done:
		return err, true
	case <-ctx.Done():
		return ctx.Err(), false
	}
}
