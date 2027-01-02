package ciphertest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

const podAudience = "legion-broker-pod"

const ExchangeAudience = "legion-broker-exchange"

const githubAudience = "legion-broker-github"

const (
	GoogleMachineAudience = "https://broker.example/machines"
	GooglePersonAudience  = "https://broker.example/signin"
	GoogleMachineAccount  = "example-fleet@example-project.iam.gserviceaccount.com"
	GoogleMachineSession  = "example-fleet-daemon"
	googleFleet           = "example-fleet"
)

const APIAccount = "system:serviceaccount:example-ns:example-dispatch"

const APICaller = "dispatch"

const ListenerAccount = "system:serviceaccount:example-ns:example-listener"

const ListenerCaller = "listener"

const (
	ExchangeAccount = "system:serviceaccount:example-ns:example-worker"
	ExchangeProject = "EXAMPLE"
	ExchangePerson  = "ada@example.com"
	ExchangeSession = "example-worker"
)

const ExchangeRolesAccount = "system:serviceaccount:example-ns:example-roles"

const (
	DaemonExchangeAccount = "system:serviceaccount:legion-system:legion-daemon-exchange"
	DaemonExchangeSession = "legion-daemon:" + ExchangeProject
)

const (
	OtherProjectAccount = "system:serviceaccount:other-ns:other-project-worker"
	OtherProject        = "OTHER"
	OtherProjectSession = "other-project-worker"
)

const (
	ExchangeRepository = "example-org/example-repo"
	ExchangeWorkflow   = ".github/workflows/release.yaml"
	ExchangeRef        = "refs/heads/main"
)

type Rig struct {
	URL             string
	EdgeURL         string
	Operator        string
	OperatorFile    string
	UIToken         string
	ListenerToken   string
	Store           *store.Store
	Secrets         *memory.Store
	Registry        *metrics.Registry
	Policy          *policy.Current
	podIssuer       *oidctest.Issuer
	podKey          *oidctest.Key
	secondIssuer    *oidctest.Issuer
	secondKey       *oidctest.Key
	oidcIssuer      *oidctest.Issuer
	oidcKey         *oidctest.Key
	serviceLogins   map[string]enroll.ServiceLogin
	podOperators    map[string]string
	deps            api.Deps
	providerOptions []ProviderOption
}

type Option func(*rigConfig)

type rigConfig struct {
	lease               time.Duration
	maxConns            int
	minters             map[string]requests.TypeMinter
	accessLifetime      time.Duration
	accessClock         clock.Clock
	personPods          []personPod
	exchangeAccounts    string
	exchangeJobAccounts string
	podRegistrars       api.PodRegistrars
	projectAccess       *projectaccess.Client

	projectAccessNow func() time.Time
	dispatchReads    clock.Clock

	projects projectaccess.Access
	logins   *projectaccess.Logins

	holdRequiresDeadline bool
	profiles             string
	startAirlock         func(*requests.Machine)
	edge                 bool
	secondPodIssuer      bool
	edgeDeviceLimit      *ratelimit.Limit
	edgeDeviceLogin      func(api.DeviceLoginFunc) api.DeviceLoginFunc
	dispatchSignInOff    bool
	oidcIssuer           bool
	secretStore          secretstore.Store
	storeName            string
	storeFields          map[string]string
	storePrefix          string
	openStore            secretstore.Backend
	rereadBudget         *ratelimit.Limit
	storeCheck           func(ctx context.Context) error
	observe              func(*http.Request)
	renewalAnswer        time.Duration
	directory            record.Directory
}

const (
	EdgeMachineLoginURL = "https://dispatch.edge.example/credentials/machine"
	EdgeWorkspaceDomain = "second.example"
)

func WithEdge() Option {
	return func(c *rigConfig) { c.edge = true }
}

func WithEdgeDeviceLimit(limit ratelimit.Limit) Option {
	return func(c *rigConfig) { c.edge, c.edgeDeviceLimit = true, &limit }
}

func WithEdgeDeviceLogin(wrap func(api.DeviceLoginFunc) api.DeviceLoginFunc) Option {
	return func(c *rigConfig) { c.edge, c.edgeDeviceLogin = true, wrap }
}

func WithSecondPodIssuer() Option {
	return func(c *rigConfig) { c.secondPodIssuer = true }
}

// WithDirectory gives the broker directory as its group reader (BROKER_DIRECTORY_URL's
// groups.Reader in production): the policy's sets and the request machine ask it who is a member
// of a group. Without it the broker has none, and admits nobody to a group.
func WithDirectory(directory record.Directory) Option {
	return func(c *rigConfig) { c.directory = directory }
}

type ProviderOption func(*providerConfig)

type providerConfig struct {
	accessLifetime time.Duration
	accessClock    clock.Clock
	projectAccess  projectaccess.Access
	logins         *projectaccess.Logins
	hold           *hold.Gate
	identities     *identity.Registry
	dispatchSignIn bool
	google         *oidctest.Issuer
	secondCluster  *oidctest.Issuer
	keysWaitArm    oidc.WaitArm
	paneAccounts   []string
	paneEntries    []string
	jobAccounts    string
	googlePanes    bool
	roleFront      identity.RoleFront
	// exchangeFromRoles holds delegation and LegionOwner to the exchange family's rule
	// (oauth.ExchangeConfig.ExchangeFromRoles) on a provider whose registry still reads the lists.
	exchangeFromRoles bool

	dispatchReadLimit time.Duration
}

// WithRoleFront builds the provider's registry as a broker with the role front front builds its
// own (identity.Shared.RoleFront): where front decides the exchange family, a pod's trade and
// registration read the role front's headers the API puts on the request, and no exchange entry.
func WithRoleFront(front identity.RoleFront) ProviderOption {
	return func(c *providerConfig) { c.roleFront = front }
}

// WithExchangeFromRoles holds the provider's delegation and LegionOwner to the rule of a broker
// whose role front decides the exchange family (oauth.ExchangeConfig.ExchangeFromRoles), whatever
// its registry reads.
func WithExchangeFromRoles() ProviderOption {
	return func(c *providerConfig) { c.exchangeFromRoles = true }
}

func WithKeysWaitArm(arm oidc.WaitArm) ProviderOption {
	return func(c *providerConfig) { c.keysWaitArm = arm }
}

func WithSecondCluster(second *oidctest.Issuer) ProviderOption {
	return func(c *providerConfig) { c.secondCluster = second }
}

func WithGoogleIssuer(google *oidctest.Issuer) ProviderOption {
	return func(c *providerConfig) { c.google = google }
}

// WithPaneRegistrar lists one more machine identity, the cluster account account, in
// BROKER_EXCHANGE_ACCOUNTS, with an entry of ExchangeProject that names person and fixes the
// session session, the machine's own, as a box's daemon's entry does, or no session when session
// is empty, and in BROKER_PANE_REGISTRARS, so a test reaches a pane registrar that acts for a
// person other than ExchangePerson, or one whose pods trade under names registered for them. It
// boots its own registry, so it cannot stand beside the one NewRig builds.
func WithPaneRegistrar(account, person, session string) ProviderOption {
	return func(c *providerConfig) {
		entry := account + "=" + ExchangeProject + "=" + person
		if session != "" {
			entry += "=" + session
		}
		c.paneAccounts = append(c.paneAccounts, account)
		c.paneEntries = append(c.paneEntries, entry)
	}
}

// WithGooglePaneRegistrar lists GoogleMachineAccount in BROKER_PANE_REGISTRARS, with an entry of
// ExchangeProject that names ExchangePerson and fixes GoogleMachineSession. It needs
// WithGoogleIssuer.
func WithGooglePaneRegistrar() ProviderOption {
	return func(c *providerConfig) { c.googlePanes = true }
}

func WithLease(lease time.Duration) Option {
	return func(c *rigConfig) { c.lease = lease }
}

// WithRenewalAnswer has the broker answer each renewal of an enrollment with a lease that ends
// after lease, while its store keeps the one WithLease gives. A client paces its renewals by the
// answer, so it renews often, and a machine that stands still ends no enrollment.
func WithRenewalAnswer(lease time.Duration) Option {
	return func(c *rigConfig) { c.renewalAnswer = lease }
}

func WithPoolMaxConns(n int) Option {
	return func(c *rigConfig) { c.maxConns = n }
}

func WithMinters(minters map[string]requests.TypeMinter) Option {
	return func(c *rigConfig) { c.minters = minters }
}

func WithObserver(observe func(*http.Request)) Option {
	return func(c *rigConfig) { c.observe = observe }
}

func WithDispatchAccess(baseURL string, account ciphertoken.Account, now func() time.Time) Option {
	return withDispatchReads(nil, baseURL, account, now)
}

// WithPatientDispatchAccess is WithDispatchAccess for a test that measures no limit of the broker's reads
// of Dispatch: each read waits until t gives up, so that a slow machine is not a Dispatch out of order.
func WithPatientDispatchAccess(t testing.TB, baseURL string, account ciphertoken.Account, now func() time.Time) Option {
	return withDispatchReads(clocktest.TimeoutsAtGiveUp(t, clock.Real()), baseURL, account, now)
}

func withDispatchReads(clk clock.Clock, baseURL string, account ciphertoken.Account, now func() time.Time) Option {
	return func(c *rigConfig) {
		c.dispatchReads = clk
		c.projectAccess = projectaccess.NewOn(clk, baseURL, account, nil)
		if now != nil {
			c.projectAccess.UseClock(now)
		}
		c.projectAccessNow = now
	}
}

func WithProjectAccess(access projectaccess.Access) Option {
	return func(c *rigConfig) { c.projects = access }
}

// WithLogins has the token exchange tell Dispatch of each login through logins.
func WithLogins(logins *projectaccess.Logins) Option {
	return func(c *rigConfig) { c.logins = logins }
}

func WithHoldRequiresDeadline() Option {
	return func(c *rigConfig) { c.holdRequiresDeadline = true }
}

func WithAccessLifetime(d time.Duration) Option {
	return func(c *rigConfig) { c.accessLifetime = d }
}

// WithAccessClock selects access-token and hold time without changing proof or I/O clocks.
func WithAccessClock(c clock.Clock) Option {
	return func(config *rigConfig) { config.accessClock = c }
}

func WithProfiles(file string) Option {
	return func(c *rigConfig) { c.profiles = file }
}

func WithAirlock(start func(*requests.Machine)) Option {
	return func(c *rigConfig) { c.startAirlock = start }
}

type personPod struct {
	account, service, person string
}

func WithPersonPod(account, service, person string) Option {
	return func(c *rigConfig) { c.personPods = append(c.personPods, personPod{account, service, person}) }
}

func WithSecretStore(name string, store secretstore.Store, fields map[string]string) Option {
	return func(c *rigConfig) { c.secretStore, c.storeName, c.storeFields = store, name, fields }
}

func WithSecretsPrefix(prefix string) Option {
	return func(c *rigConfig) { c.storePrefix = prefix }
}

func WithRereadBudget(budget ratelimit.Limit) Option {
	return func(c *rigConfig) { c.rereadBudget = &budget }
}

func WithOpenedSecretStore(backend secretstore.Backend) Option {
	return func(c *rigConfig) { c.openStore = backend }
}

func WithStoreCheck(check func(ctx context.Context) error) Option {
	return func(c *rigConfig) { c.storeCheck = check }
}

func NewRig(t *testing.T, options ...Option) *Rig {
	t.Helper()
	config := rigConfig{lease: time.Hour, accessLifetime: 15 * time.Minute}
	for _, option := range options {
		option(&config)
	}
	if config.holdRequiresDeadline && config.projectAccess == nil {
		t.Fatal("ciphertest: WithHoldRequiresDeadline needs WithDispatchAccess: the deadline rules the hold of refused people, which a broker builds only when it has a Dispatch to ask, as the broker's boot refuses BROKER_HOLD_REQUIRES_DEADLINE without BROKER_PROJECT_ACCESS_URL")
	}
	if config.projectAccess != nil && config.projects != nil {
		t.Fatal("ciphertest: WithDispatchAccess and WithProjectAccess each give the token exchange its reader of Dispatch; give one")
	}
	var params []string
	if config.maxConns > 0 {
		params = append(params, "pool_max_conns="+strconv.Itoa(config.maxConns))
	}
	st := storetest.Open(t, params...)
	operator := "ada@example.com"
	fixtures := []memory.Secret{
		policytest.Secret("TEST_SECRET", operator, policy.TierHuman, "test-secret-v1"),
		policytest.Secret("TEST_AUTO_SECRET", operator, policy.TierAgent, "test-auto-secret-v1"),
	}
	prefix := policytest.Prefix
	if config.storePrefix != "" {
		prefix = config.storePrefix
	}
	var local *memory.Store
	secretStore, storeName, storeFields := config.secretStore, config.storeName, config.storeFields
	switch {
	case config.openStore != nil && secretStore != nil:
		t.Fatal("ciphertest: WithSecretStore and WithOpenedSecretStore each give the broker its store; give one")
	case config.openStore != nil:
		var budget ratelimit.Limit
		secretStore, storeName, storeFields, budget = openSecretStore(t, config.openStore, prefix, st)
		config.rereadBudget = &budget
	case secretStore == nil:
		local = memory.New(fixtures...)
		secretStore, storeName = local, memory.Name
	}
	if config.storeCheck != nil {
		if err := config.storeCheck(testwait.Context(t)); err != nil {
			t.Fatalf("ciphertest: the %s store is open, and its check refused it before its first read: %v", storeName, err)
		}
	}
	registry := metrics.New()
	if config.projectAccess != nil {
		config.projectAccess.Keep(st, slog.Default(), registry)
	}
	loader := policytest.Loader(secretStore)
	loader.Configuration.Prefix = prefix
	loader.Configuration.ProjectChecks = config.projectAccess != nil
	loader.Groups = config.directory
	if config.profiles != "" {
		loader.Profiles = policytest.Profiles(t, config.profiles)
	}
	cur := policytest.BoundMetered(t, loader, st, registry, nil)

	mux := http.NewServeMux()
	var handler http.Handler = mux
	if config.observe != nil {
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			config.observe(r)
			mux.ServeHTTP(w, r)
		})
	}
	if config.renewalAnswer > 0 {
		handler = answerRenewals(t, handler, config.renewalAnswer)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	var edgeMux *http.ServeMux
	var edgeURL string
	if config.edge {
		edgeMux = http.NewServeMux()
		edgeSrv := httptest.NewServer(edgeMux)
		t.Cleanup(edgeSrv.Close)
		edgeURL = edgeSrv.URL
	}

	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	var second *oidctest.Issuer
	var secondKey *oidctest.Key
	var loginIssuers []string
	if config.secondPodIssuer {
		second = oidctest.New(t)
		secondKey = second.PublishKey(t, "second-signing-key")
		loginIssuers = []string{"first"}
	}
	var oidcIssuer *oidctest.Issuer
	var oidcKey *oidctest.Key
	var oidcListing map[string]string
	if config.oidcIssuer {
		oidcIssuer, oidcKey = oidctest.New(t), oidctest.NewES256Key(t, "oidc-signing-key")
		oidcIssuer.Publish(oidcKey)
		oidcListing = oidcSettings(oidcIssuer.URL())
		if config.podRegistrars == nil {
			config.podRegistrars = api.PodRegistrars{}
		}
		for pair := range oidcRegistrars() {
			config.podRegistrars[pair] = struct{}{}
		}
	}

	serviceLogins := map[string]enroll.ServiceLogin{DaemonAccount: {Service: "legion-daemon", Issuers: loginIssuers}}
	// BROKER_POD_OPERATORS: one map, empty unless WithPersonPod names an account. An empty map
	// maps no account, as nil does, so a Rig without the option decides as a broker with the
	// setting unset does. Each mapped account logs in with its own token as its service, as
	// config.Load requires.
	podOperators := map[string]string{}
	for _, pod := range config.personPods {
		serviceLogins[pod.account] = enroll.ServiceLogin{Service: pod.service, Issuers: loginIssuers}
		podOperators[pod.account] = pod.person
	}
	// BROKER_SERVICES: the account every pod MintPodToken mints a token for runs as, bound to the
	// service DaemonAccount logs in as, which is what lets that login enrol those pods
	// (enroll.Service.podUnderTokenLogin).
	servicesByAccount := map[string]string{WorkerAccount: "legion-daemon"}
	// BROKER_POD_REGISTRARS: DaemonAccount, the one registrar, listed for WorkerAccount and both
	// accounts BROKER_EXCHANGE_ACCOUNTS lists, so a registration a test makes as that daemon reaches
	// the step it is about rather than 403 POD_REGISTRAR_NOT_LISTED: the exchange policy's refusal
	// of a WorkerAccount pod (POD_ACCOUNT_NOT_LISTED) or of an ExchangeAccount pod, whose entry
	// fixes its session (SESSION_FIXED), and the write itself for an ExchangeRolesAccount pod.
	podRegistrars := api.PodRegistrars{}
	for _, pod := range []string{WorkerAccount, ExchangeRolesAccount, ExchangeAccount} {
		podRegistrars[api.PodRegistrar{Registrar: DaemonAccount, Pod: pod}] = struct{}{}
	}
	for pair := range config.podRegistrars {
		podRegistrars[pair] = struct{}{}
		serviceLogins[pair.Registrar] = enroll.ServiceLogin{Service: "legion-daemon", Issuers: loginIssuers}
	}
	arm := testwait.BoundArm(t)
	booted := newIdentities(t, issuer, nil, second, arm, map[string]string{
		"BROKER_EXCHANGE_ACCOUNTS":     config.exchangeAccounts,
		"BROKER_EXCHANGE_JOB_ACCOUNTS": config.exchangeJobAccounts,
	}, oidcListing)
	identities := booted.Registry
	enr, err := enroll.New(&enroll.Service{
		Store: st, Lease: config.lease, Skew: time.Minute, Pod: booted.Pods, Issuers: booted.Issuers,
		ServiceLogins: serviceLogins, ServicesByAccount: servicesByAccount, PodOperators: podOperators,
		Subjects: identities, Policy: identities.Policy(),
	}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	enr.Chain = enroll.NewChainVerifier(st, srv.URL, time.Minute)
	enr.Chain.EdgeAudience = edgeURL
	if config.projectAccess != nil {
		enr.Projects = config.projectAccess
	}
	enr.Sessions = oauthstore.New(st.Pool)

	reqMachine := &requests.Machine{
		Store: st, Policy: cur, Secrets: secretStore, PendingTTL: 12 * time.Hour,
		Audience: srv.URL, EdgeAudience: edgeURL, Skew: time.Minute, Replay: enr.Replay, Minters: config.minters,
		Persons: enr, Subjects: identities, Issuers: booted.Issuers, Groups: config.directory,
	}
	reqMachine.Chain = requests.NewChainVerifier(st, srv.URL, time.Minute, reqMachine.Policy)
	if config.startAirlock != nil {
		config.startAirlock(reqMachine)
	}
	reqMachine.Exchange = identities.Policy()
	if config.projectAccess != nil {
		reqMachine.Projects = config.projectAccess
	}
	providerOptions := []ProviderOption{func(c *providerConfig) { c.identities = identities }}
	var gate *hold.Gate
	if config.projectAccess != nil {
		config.projectAccess.RequireDeadline = config.holdRequiresDeadline
		now := config.projectAccessNow
		if config.accessClock != nil {
			now = config.accessClock.Now
			config.projectAccess.UseClock(now)
		}
		gate = hold.New(hold.Config{Access: config.projectAccess, Log: slog.Default(), Metrics: registry, Now: now, Clock: config.dispatchReads})
		providerOptions = append(providerOptions, func(c *providerConfig) {
			c.projectAccess = config.projectAccess
			c.hold = gate
			if config.dispatchReads != nil {
				c.dispatchReadLimit = 2 * time.Hour
			}
		})
	}
	if config.projects != nil {
		providerOptions = append(providerOptions, func(c *providerConfig) { c.projectAccess = config.projects })
	}
	providerOptions = append(providerOptions, func(c *providerConfig) {
		c.accessLifetime, c.dispatchSignIn = config.accessLifetime, !config.dispatchSignInOff
		c.accessClock, c.logins = config.accessClock, config.logins
	})
	provider := NewOAuthProvider(t, st, issuer, providerOptions...)
	mach, err := machine.New(machine.Service{
		Store: st, Enroll: enr, Policy: cur,
		Audience: srv.URL, EdgeAudience: edgeURL, Skew: time.Minute, PendingTTL: 15 * time.Minute, CredentialLifetime: 7 * 24 * time.Hour,
		OAuth: provider, Replay: enr.Replay,
		ApprovalsWithoutGeneration: machine.NewApprovalsWithoutGeneration(registry),
	}, requests.RecordWriter{})
	if err != nil {
		t.Fatalf("machine.New: %v", err)
	}
	pods := identities.Pods().Kind()
	apiCaller := func(name string) api.Account {
		account := Caller(t, name)
		account.Issuers = loginIssuers
		return account
	}
	deps := api.Deps{
		PublicURL: srv.URL,
		APIAccounts: map[identity.Account]api.Account{
			{Kind: pods, Address: APIAccount}:      apiCaller(APICaller),
			{Kind: pods, Address: ListenerAccount}: apiCaller(ListenerCaller),
		},
		Callers: identities.Callers(identity.UseAPI),
		Enroll:  enr, Machine: reqMachine, MachineLogin: mach, PodRegistrars: podRegistrars,
		OAuth: provider, DeviceLogin: mach.LoginDevice, TokenHooks: mach.TokenHooks(),
		Proof:  &proof.Verifier{Skew: time.Minute, Lookup: enr.Lookup, LookupLauncher: enr.AuthenticateLauncher, Replay: enr.Replay},
		Policy: cur, SecretsStore: storeName, SecretsPrefix: prefix, SettingsFields: storeFields,
		Approval: NewApprovalPage(t, SignIn(issuer, podKey), srv.URL, st, reqMachine, WithApprovalHold(gate)),
		Hold:     gate,
		Clock:    clocktest.TimeoutsAtGiveUp(t, clock.Real()),
	}
	if config.rereadBudget != nil {
		deps.RereadRate = api.NewRereadRate(*config.rereadBudget, slog.Default())
	}
	api.Register(mux, deps)
	if config.edge {
		api.RegisterEdge(edgeMux, deps, api.Edge{URL: edgeURL, VerificationURL: EdgeMachineLoginURL, WorkspaceDomains: []string{SignInDomain, EdgeWorkspaceDomain},
			DeviceLimit: config.edgeDeviceLimit, DeviceLogin: config.edgeDeviceLogin})
	}

	operatorFile := filepath.Join(t.TempDir(), "operator")
	if err := os.WriteFile(operatorFile, []byte(operator), 0o600); err != nil {
		t.Fatal(err)
	}

	rig := &Rig{
		URL: srv.URL, EdgeURL: edgeURL, Operator: operator, OperatorFile: operatorFile,
		Store:     st,
		Secrets:   local,
		Registry:  registry,
		Policy:    cur,
		podIssuer: issuer, podKey: podKey, secondIssuer: second, secondKey: secondKey, oidcIssuer: oidcIssuer, oidcKey: oidcKey,
		serviceLogins: serviceLogins, podOperators: podOperators,
		deps: deps, providerOptions: providerOptions,
	}
	rig.UIToken = rig.MintAccountToken(t, APIAccount, time.Hour)
	rig.ListenerToken = rig.MintAccountToken(t, ListenerAccount, time.Hour)
	return rig
}

func openSecretStore(t *testing.T, backend secretstore.Backend, prefix string, st *store.Store) (secretstore.Store, string, map[string]string, ratelimit.Limit) {
	t.Helper()
	cfg, err := backend.ParseConfig(prefix, os.Getenv)
	if err != nil {
		t.Fatalf("ciphertest: WithOpenedSecretStore(%q): %v", backend.Name(), err)
	}
	if cfg, err = backend.ParseOpen(cfg, os.Getenv); err != nil {
		t.Fatalf("ciphertest: WithOpenedSecretStore(%q): %v", backend.Name(), err)
	}
	opened, err := backend.OpenStore(testwait.Context(t), cfg, secretstore.OpenEnv{Log: slog.Default(), Database: st.SecretStoreDatabase(), Now: time.Now})
	if err != nil {
		t.Fatalf("ciphertest: WithOpenedSecretStore(%q): open the store: %v", backend.Name(), err)
	}
	if opened.Close != nil {
		t.Cleanup(func() {
			if err := opened.Close(); err != nil {
				t.Errorf("ciphertest: close the %s store: %v", backend.Name(), err)
			}
		})
	}
	return opened.Store, backend.Name(), cfg.Settings(), backend.RereadBudget()
}

func Caller(t *testing.T, name string) api.Account {
	t.Helper()
	account, known := api.AccountFor(name)
	if !known {
		t.Fatalf("api.AccountFor(%q): the broker knows no caller of that name", name)
	}
	return account
}

const MachineLoginURL = "https://dispatch.example/credentials/machine"

func WithJobAccounts(entries string) ProviderOption {
	return func(c *providerConfig) { c.jobAccounts = entries }
}

// exchangeAccounts is the BROKER_EXCHANGE_ACCOUNTS newIdentities boots unless a listing replaces it.
const exchangeAccounts = ExchangeAccount + "=" + ExchangeProject + "=" + ExchangePerson + "=" + ExchangeSession +
	" " + ExchangeRolesAccount + "=" + ExchangeProject + "=" + ExchangePerson +
	" " + DaemonExchangeAccount + "=" + ExchangeProject + "=" + ExchangePerson + "=" + DaemonExchangeSession +
	" " + OtherProjectAccount + "=" + OtherProject + "=" + ExchangePerson + "=" + OtherProjectSession

func newIdentities(t *testing.T, issuer, google, secondCluster *oidctest.Issuer, arm oidc.WaitArm, listings ...map[string]string) identityboot.Boot {
	t.Helper()
	return newIdentitiesWith(t, identity.Shared{SignInDomain: SignInDomain}, issuer, google, secondCluster, arm, listings...)
}

func newIdentitiesWith(t *testing.T, shared identity.Shared, issuer, google, secondCluster *oidctest.Issuer, arm oidc.WaitArm, listings ...map[string]string) identityboot.Boot {
	t.Helper()
	env := map[string]string{
		"BROKER_K8S_OIDC_ISSUER": issuer.URL(), "BROKER_K8S_OIDC_AUDIENCE": podAudience,
		"BROKER_EXCHANGE_K8S_AUDIENCE":    ExchangeAudience,
		"BROKER_EXCHANGE_GITHUB_ISSUER":   issuer.URL(),
		"BROKER_EXCHANGE_GITHUB_AUDIENCE": githubAudience,
		"BROKER_EXCHANGE_ACCOUNTS":        exchangeAccounts,
		"BROKER_EXCHANGE_WORKFLOWS":       ExchangeRepository + "=" + ExchangeWorkflow + "=" + ExchangeRef + "=" + ExchangeProject + "=" + ExchangePerson,
	}
	for _, listing := range listings {
		for setting, value := range listing {
			if value != "" {
				env[setting] = value
			}
		}
	}
	if secondCluster != nil {
		env["BROKER_K8S_OIDC_ISSUER"] = "first=" + issuer.URL() + ",second=" + secondCluster.URL()
		env["BROKER_EXCHANGE_K8S_ISSUER"] = "first,second"
	}
	if google != nil {
		env["BROKER_GOOGLE_OIDC_ISSUER"] = google.URL()
		env["BROKER_GOOGLE_OIDC_AUDIENCE"] = GoogleMachineAudience
		env["BROKER_SIGNIN_DEVICE_AUDIENCE"] = GooglePersonAudience
		env["BROKER_VM_SERVICES"] = googleFleet + "=" + GoogleMachineAccount
	}
	return bootIdentitiesWith(t, env, arm, shared)
}

func bootIdentities(t testing.TB, env map[string]string, arm oidc.WaitArm) identityboot.Boot {
	t.Helper()
	return bootIdentitiesWith(t, env, arm, identity.Shared{SignInDomain: SignInDomain})
}

func bootIdentitiesWith(t testing.TB, env map[string]string, arm oidc.WaitArm, shared identity.Shared) identityboot.Boot {
	t.Helper()
	b, err := identityboot.Open(t.Context(), identitySettings(t, env).WithShared(shared).WithWaitArm(arm),
		func(ctx context.Context, url string) (*oidc.Keys, error) {
			return oidc.NewKeys(ctx, url, oidc.WithWaitArm(arm))
		})
	if err != nil {
		t.Fatalf("identityboot.Open: %v", err)
	}
	return b
}

func Identities(t testing.TB) *identity.Registry {
	t.Helper()
	return bootIdentities(t, nil, testwait.BoundArm(t)).Registry
}

func ClusterCallers(t testing.TB, issuer, audience string) []identity.CallerVerifier {
	t.Helper()
	return clusterBoot(t, issuer, audience).Registry.Callers(identity.UseAPI)
}

func ClusterPods(t testing.TB, issuer, audience string) identity.PodVerifier {
	t.Helper()
	return clusterBoot(t, issuer, audience).Pods
}

func clusterBoot(t testing.TB, issuer, audience string) identityboot.Boot {
	t.Helper()
	return bootIdentities(t, map[string]string{"BROKER_K8S_OIDC_ISSUER": issuer, "BROKER_K8S_OIDC_AUDIENCE": audience}, testwait.BoundArm(t))
}

func identitySettings(t testing.TB, env map[string]string) identityboot.Settings {
	t.Helper()
	settings, err := identityboot.Load(func(name string) string { return env[name] })
	if err != nil {
		t.Fatalf("identityboot.Load: %v", err)
	}
	return settings
}

func ClusterAccount(t testing.TB, subject string) identity.Account {
	t.Helper()
	account, err := identityboot.ParseAccount("BROKER_API_ACCOUNTS", subject, subject)
	if err != nil {
		t.Fatalf("config.ParseAccount(%s): %v", subject, err)
	}
	return account
}

const DeviceLifetime = 15 * time.Minute

// one, a daemon's fixed session, a second project's, and an unlisted one to be refused as. Its
// BROKER_PANE_REGISTRARS lists DaemonExchangeAccount and ExchangeAccount, so the daemon's machine
// identity registers its tmux panes' sessions at POST /v1/oauth/exchange/pane-sessions. Given
func NewOAuthProvider(t *testing.T, st *store.Store, issuer *oidctest.Issuer, opts ...ProviderOption) *oauth.Provider {
	t.Helper()
	config := providerConfig{keysWaitArm: testwait.BoundArm(t)}
	for _, opt := range opts {
		opt(&config)
	}
	accessLifetime := config.accessLifetime
	if accessLifetime == 0 {
		accessLifetime = 15 * time.Minute
	}
	if config.identities != nil && (config.google != nil || config.secondCluster != nil || len(config.paneEntries) > 0 || config.jobAccounts != "" || config.roleFront.Enforced()) {
		t.Fatal("ciphertest.WithGoogleIssuer, WithSecondCluster, WithPaneRegistrar, WithJobAccounts or WithRoleFront beside a registry NewRig built: that registry holds none of them")
	}
	identities := config.identities
	if identities == nil {
		var panes map[string]string
		if len(config.paneEntries) > 0 {
			panes = map[string]string{"BROKER_EXCHANGE_ACCOUNTS": exchangeAccounts + " " + strings.Join(config.paneEntries, " ")}
		}
		settings := map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": config.jobAccounts}
		if config.googlePanes {
			settings["BROKER_VM_EXCHANGE_ACCOUNTS"] = GoogleMachineAccount + "=" + ExchangeProject + "=" + ExchangePerson + "=" + GoogleMachineSession
		}
		shared := identity.Shared{SignInDomain: SignInDomain, RoleFront: config.roleFront}
		identities = newIdentitiesWith(t, shared, issuer, config.google, config.secondCluster, config.keysWaitArm, panes, settings).Registry
	}
	enrollments, err := enroll.New(&enroll.Service{Store: st, Subjects: identities, Policy: identities.Policy()}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	oauthStore := oauthstore.New(st.Pool)
	oauthStore.Reused = enrollments.RevokeReusedCredential
	_, err = oauthStore.Secret(context.Background())
	if err != nil {
		t.Fatalf("OAuth secret: %v", err)
	}
	// BROKER_PANE_REGISTRARS: DaemonExchangeAccount, the Legion daemon's own machine identity, so
	// a daemon of a test registers its panes' sessions as a box's daemon does, and ExchangeAccount,
	// a second machine of the same person, so a test reaches a session name another machine of
	// that person registered; and each machine WithPaneRegistrar adds.
	pods := identities.Pods().Kind()
	exchangeConfig := oauth.ExchangeConfig{
		Registry:    identities,
		Projects:    config.projectAccess,
		Logins:      config.logins,
		Hold:        config.hold,
		KeysWaitArm: config.keysWaitArm,

		DispatchReadLimit: config.dispatchReadLimit,
		ExchangeFromRoles: config.exchangeFromRoles || config.roleFront.Decides(identity.RoleExchange),
		PaneRegistrars: []identity.Account{
			{Kind: pods, Address: DaemonExchangeAccount}, {Kind: pods, Address: ExchangeAccount},
		},
	}
	var accessNow func() time.Time
	if config.accessClock != nil {
		accessNow = config.accessClock.Now
		exchangeConfig.Clock = clocktest.WithNow(clock.Real(), accessNow)
	}
	for _, account := range config.paneAccounts {
		exchangeConfig.PaneRegistrars = append(exchangeConfig.PaneRegistrars, identity.Account{Kind: pods, Address: account})
	}
	if config.googlePanes {
		exchangeConfig.PaneRegistrars = append(exchangeConfig.PaneRegistrars, identity.Account{Kind: google.Kind, Address: GoogleMachineAccount})
	}
	if config.google != nil {
		exchangeConfig.MachineCredentials = enrollments.MachineCredentials()
		exchangeConfig.PersonSignIns = enrollments.PersonSignIns(true)
	}
	provider, err := oauth.New(oauth.Config{
		DeviceLifetime: DeviceLifetime, AccessLifetime: accessLifetime,
		RefreshLifetime: 7 * 24 * time.Hour, VerificationURL: MachineLoginURL, ProofSkew: time.Minute,
		Exchange: exchangeConfig, DispatchSignIn: config.dispatchSignIn,
		AccessTokenNow: accessNow, IntrospectionNow: accessNow,
		Paths: storedPaths(t, st),
	}, oauthStore)
	if err != nil {
		t.Fatalf("oauth.New: %v", err)
	}
	return provider
}

func storedPaths(t *testing.T, st *store.Store) oauth.PathSettings {
	t.Helper()
	paths := sessionpath.Store{Pool: st.Pool}
	if err := st.Pool.QueryRow(testwait.Context(t), `select current_schema()`).Scan(&paths.Schema); err != nil {
		t.Fatalf("read the schema of the sessions' mail paths: %v", err)
	}
	return oauth.PathSettings{
		Stored: func(ctx context.Context, login sessionpath.Login) (sessionpath.Standing, error) {
			return paths.Stored(ctx, sessionpath.Rules{}, login)
		},
		Serves: func(ctx context.Context, login sessionpath.Login) (sessionpath.Standing, error) {
			return paths.Serves(ctx, sessionpath.Rules{}, login)
		},
	}
}

func request(
	t *testing.T,
	ctx context.Context,
	client *http.Client,
	baseURL, method, path string,
	headers map[string]string,
	body any,
	at string,
) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, reader)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s%s: %v", method, path, at, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body of %s %s%s: %v", method, path, at, err)
	}
	return resp.StatusCode, respBody
}

func (r *Rig) Req(t *testing.T, method, path string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	return request(t, testwait.Context(t), http.DefaultClient, r.URL, method, path, headers, body, "")
}

func (r *Rig) UI(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	return r.Req(t, method, path, map[string]string{"Authorization": "Bearer " + r.UIToken}, body)
}

func (r *Rig) Introspect(t *testing.T, token string) oauthwire.Introspection {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, r.URL+"/v1/oauth/introspect", strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		t.Fatalf("build the introspection request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+r.ListenerToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/oauth/introspect: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the answer of POST /v1/oauth/introspect: %v", err)
	}
	var read oauthwire.Introspection
	if err := json.Unmarshal(body, &read); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/oauth/introspect = %d %s, want 200 and an introspection (%v)", resp.StatusCode, body, err)
	}
	return read
}

func (r *Rig) NewSession(t *testing.T, operator string) (enrollmentID string, key *ecdsa.PrivateKey) {
	t.Helper()
	return InsertSession(t, r.Store.Pool, operator)
}

type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func InsertSession(t *testing.T, db Execer, operator string) (enrollmentID string, key *ecdsa.PrivateKey) {
	t.Helper()
	key = NewSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	ctx, credentialID := context.Background(), uuid.New()
	enrollmentID = uuid.NewString()
	if _, err := db.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,'test-host',$3,'{}'::jsonb, now() + interval '30 days')`, credentialID, operator, thumbprint); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	if _, err := db.Exec(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1,'session',$2,$3,$4,$5, now() + interval '1 hour')`, enrollmentID, "session-"+enrollmentID, operator, thumbprint, credentialID); err != nil {
		t.Fatalf("insert enrollments: %v", err)
	}
	return enrollmentID, key
}

func Principal(t testing.TB, m *requests.Machine, enrollmentID string) requests.SessionPrincipal {
	t.Helper()
	row, _, err := (&enroll.Service{Store: m.Store, Subjects: m.Subjects}).Lookup(t.Context(), enrollmentID)
	if err != nil {
		t.Fatalf("read enrollment %s: %v", enrollmentID, err)
	}
	return m.ProvedSession(proof.Subject{EnrollmentID: enrollmentID, Enrollment: row})
}

const RereaderOperator = "rereader@example.com"

func (r *Rig) Reread(t *testing.T, name string) (int, []byte) {
	t.Helper()
	enrollmentID, key := r.NewSession(t, RereaderOperator)
	path := "/v1/secrets/" + name + "/reread"
	signed, err := proof.Sign(key, enrollmentID, http.MethodPost, r.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return r.Req(t, http.MethodPost, path, map[string]string{"Proof": signed}, nil)
}

type uiCall func(t *testing.T, method, path string, body any) (int, []byte)

func decideMachineLogin(t *testing.T, ui uiCall, approver, code string, approve bool, at string) (credentialID string) {
	t.Helper()
	status, body := ui(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": code})
	if status != http.StatusOK {
		t.Fatalf("POST /v1/machine-logins/lookup%s = %d: %s", at, status, body)
	}
	var looked struct {
		RecordID string `json:"record_id"`
		State    string `json:"state"`
	}
	if err := json.Unmarshal(body, &looked); err != nil || looked.State != "pending" || looked.RecordID == "" {
		t.Fatalf("POST /v1/machine-logins/lookup%s answered %s (%v), want a pending record", at, body, err)
	}
	action, want := "deny", "denied"
	if approve {
		action, want = "approve", "approved"
	}
	status, body = ui(t, http.MethodPost, "/v1/credential-requests/"+looked.RecordID+"/"+action,
		map[string]any{"approver": approver, "code": code})
	if status != http.StatusOK {
		t.Fatalf("%s %s's machine login%s = %d: %s", action, approver, at, status, body)
	}
	var decided struct {
		State        string  `json:"state"`
		CredentialID *string `json:"credential_id"`
	}
	if err := json.Unmarshal(body, &decided); err != nil || decided.State != want ||
		approve != (decided.CredentialID != nil && *decided.CredentialID != "") {
		t.Fatalf("%s %s's machine login%s answered %s (%v), want state %s and a credential id only for an approval",
			action, approver, at, body, err, want)
	}
	if decided.CredentialID == nil {
		return ""
	}
	return *decided.CredentialID
}

func (r *Rig) Decide(t *testing.T, recordID string, approve bool) {
	t.Helper()
	Decide(t, r.URL, r.podIssuer, r.Operator, recordID, approve)
}

func (r *Rig) DecideMachineLogin(t *testing.T, code string, approve bool) (credentialID string) {
	t.Helper()
	return decideMachineLogin(t, r.UI, r.Operator, code, approve, "")
}

func (r *Rig) DecideMachineLoginAs(t *testing.T, approver, code string, approve bool) (credentialID string) {
	t.Helper()
	return decideMachineLogin(t, r.UI, approver, code, approve, "")
}

func (r *Rig) MintPodToken(t *testing.T, podUID string) string {
	t.Helper()
	claims := r.podIssuer.Claims(WorkerAccount, podAudience)
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	var merged map[string]any
	if err := json.Unmarshal(raw, &merged); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	merged["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	return r.podIssuer.Mint(t, r.podKey, merged)
}

const DaemonAccount = "system:serviceaccount:legion-system:legion-daemon-test"

const WorkerAccount = "system:serviceaccount:legion:worker"

func (r *Rig) MintAccountToken(t *testing.T, account string, lifetime time.Duration) string {
	t.Helper()
	claims := r.podIssuer.Claims(account, podAudience)
	now := time.Now()
	claims["iat"] = now.Add(min(lifetime, 0) - 5*time.Second).Unix()
	claims["exp"] = now.Add(lifetime).Unix()
	return r.podIssuer.Mint(t, r.podKey, claims)
}

func (r *Rig) MintAccountPodToken(t *testing.T, account, podUID string, lifetime time.Duration) string {
	t.Helper()
	return accountPodToken(t, r.podIssuer, r.podKey, account, podUID, lifetime)
}

func (r *Rig) SecondAccountPodToken(t *testing.T, account, podUID string, lifetime time.Duration) string {
	t.Helper()
	return accountPodToken(t, r.secondCluster(t), r.secondKey, account, podUID, lifetime)
}

func accountPodToken(t *testing.T, issuer *oidctest.Issuer, key *oidctest.Key, account, podUID string, lifetime time.Duration) string {
	t.Helper()
	claims := issuer.Claims(account, podAudience)
	now := time.Now()
	claims["iat"] = now.Add(min(lifetime, 0) - 5*time.Second).Unix()
	claims["exp"] = now.Add(lifetime).Unix()
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	return issuer.Mint(t, key, claims)
}

func (r *Rig) MintSubjectToken(t *testing.T, account, podUID string) string {
	t.Helper()
	return subjectToken(t, r.podIssuer, r.podKey, account, podUID)
}

func (r *Rig) SecondSubjectToken(t *testing.T, account, podUID string) string {
	t.Helper()
	return subjectToken(t, r.secondCluster(t), r.secondKey, account, podUID)
}

func subjectToken(t *testing.T, issuer *oidctest.Issuer, key *oidctest.Key, account, podUID string) string {
	t.Helper()
	claims := issuer.Claims(account, ExchangeAudience)
	if podUID != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	}
	return issuer.Mint(t, key, claims)
}

func (r *Rig) PodIssuerURL() string { return r.podIssuer.URL() }

func (r *Rig) SecondPodIssuerURL(t *testing.T) string {
	t.Helper()
	return r.secondCluster(t).URL()
}

func (r *Rig) secondCluster(t *testing.T) *oidctest.Issuer {
	t.Helper()
	if r.secondIssuer == nil {
		t.Fatal("ciphertest: this Rig names no second cluster: build it WithSecondPodIssuer")
	}
	return r.secondIssuer
}

func (r *Rig) MintWorkflowToken(t *testing.T, repository, workflow, ref, runID string) string {
	t.Helper()
	claims := r.podIssuer.Claims("repo:"+repository+":ref:"+ref, githubAudience)
	workflowRef := repository + "/" + workflow + "@" + ref
	claims["repository"] = repository
	claims["workflow_ref"] = workflowRef
	claims["job_workflow_ref"] = workflowRef
	claims["ref"] = ref
	claims["run_id"] = runID
	return r.podIssuer.Mint(t, r.podKey, claims)
}

// DropServiceLogin takes account off this Rig's BROKER_SERVICE_LOGINS, as an operator removing its
// line and redeploying the broker does.
func (r *Rig) DropServiceLogin(account string) {
	delete(r.serviceLogins, account)
}

func (r *Rig) FailPodKeys(status int) {
	r.podIssuer.FailKeys(status)
}

func (r *Rig) SetPodOperator(account, person string) {
	if person == "" {
		delete(r.podOperators, account)
		return
	}
	r.podOperators[account] = person
}

func answerRenewals(t testing.TB, broker http.Handler, lease time.Duration) http.Handler {
	routes := http.NewServeMux()
	routes.Handle("/", broker)
	routes.HandleFunc("POST /v1/enrollments/{id}/renew", func(w http.ResponseWriter, r *http.Request) {
		answer := httptest.NewRecorder()
		broker.ServeHTTP(answer, r)
		body := answer.Body.Bytes()
		if answer.Code == http.StatusOK {
			var renewed struct {
				LeaseExpiresAt time.Time `json:"lease_expires_at"`
			}
			err := json.Unmarshal(body, &renewed)
			if err != nil || !renewed.LeaseExpiresAt.After(time.Now()) {
				t.Errorf("ciphertest: the broker answered a renewal %q (%v); want a lease_expires_at still to come", body, err)
			}
			if body, err = json.Marshal(map[string]any{"lease_expires_at": time.Now().Add(lease)}); err != nil {
				t.Errorf("ciphertest: encode a renewal's answer: %v", err)
			}
		}
		maps.Copy(w.Header(), answer.Header())
		w.Header().Del("Content-Length")
		w.WriteHeader(answer.Code)
		_, _ = w.Write(body)
	})
	return routes
}
