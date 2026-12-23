// packages/envoy/internal/cipher/ciphertest/rig.go

// Package ciphertest mounts the real broker (api.Register) — real Postgres store, real
// enroll/machine-login/request services — on an httptest.Server, for any package that needs to
// drive a genuine broker end to end rather than a hand-rolled fake. It is the extraction
// api_test.go's own newTestServer names as its reference pattern. Every consumer of a full
// real-broker rig imports this package instead of duplicating the wiring.
package ciphertest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"io"
	"log/slog"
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

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// podAudience is the fixed audience every Rig's pod verifier is constructed for, and the value
// MintPodToken and MintAccountToken sign tokens against — arbitrary, since a Rig both mints and
// verifies them itself; chosen only to read clearly in a failure message.
const podAudience = "legion-broker-pod"

// ExchangeAudience is the audience every Rig's token exchange takes a pod's subject token for,
// the one MintSubjectToken signs: a second audience of the same issuer, as a deployment gives an
// exchanging pod a token beside the one it enrols with. Tests read it to mint a subject token of
// their own for a provider NewOAuthProvider builds.
const ExchangeAudience = "legion-broker-exchange"

// githubAudience is the audience every Rig's token exchange takes a workflow run's token for.
// The Rig's own issuer stands in for GitHub's, as it stands in for the cluster's: a test mints
// both, and nothing here reaches the real one.
const githubAudience = "legion-broker-github"

// GoogleMachineAudience and GooglePersonAudience are what a machine's own Google identity token
// and a person's must carry at the token exchange of a provider WithGoogleIssuer builds
// (BROKER_GOOGLE_OIDC_AUDIENCE and BROKER_SIGNIN_DEVICE_AUDIENCE): two audiences of the one
// issuer, so neither token is spendable where the other is. Tests read them to mint the two
// tokens of a person's sign-in trade. GoogleMachineAccount is the one machine account such a
// provider lists (BROKER_VM_SERVICES), as the fleet googleFleet, which a person's sign-in needs as
// its actor; a test mints the machine's token for it.
const (
	GoogleMachineAudience = "https://broker.example/machines"
	GooglePersonAudience  = "https://broker.example/signin"
	GoogleMachineAccount  = "example-fleet@example-project.iam.gserviceaccount.com"
	googleFleet           = "example-fleet"
)

// APIAccount is the ServiceAccount every Rig's BROKER_API_ACCOUNTS names, as the caller
// "dispatch": the identity its UI helper presents on the routes Dispatch's server calls.
const APIAccount = "system:serviceaccount:example-ns:example-dispatch"

// APICaller is the name that account calls as, the one the broker logs when it acts.
const APICaller = "dispatch"

// ListenerAccount is the second ServiceAccount every Rig's BROKER_API_ACCOUNTS names, as the
// caller "listener": the Envoy listener, which reads one of the broker's access tokens back
// through introspection and relays no person's decision. A Rig lists it so a test can drive a
// listed caller reaching past its own routes, which is 403 ACCOUNT_LACKS_POWER.
const ListenerAccount = "system:serviceaccount:example-ns:example-listener"

// ListenerCaller is the name that second account calls as.
const ListenerCaller = "listener"

// The one account every Rig's BROKER_EXCHANGE_ACCOUNTS lists and what a pod running as it may
// write: ExchangeSession is the session name the entry fixes, so a token minted for that pod
// carries it and a request naming any other is refused.
const (
	ExchangeAccount = "system:serviceaccount:example-ns:example-worker"
	ExchangeProject = "EXAMPLE"
	ExchangePerson  = "ada@example.com"
	ExchangeSession = "example-worker"
)

// The second account every Rig's BROKER_EXCHANGE_ACCOUNTS lists: its entry fixes no session, as
// a Legion issue pod's does, so each pod of it trades only for a session a registrar registered for
// that pod (POST /v1/oauth/exchange/pod-sessions), with the key the registration names. Every
// Rig's BROKER_POD_REGISTRARS lists DaemonAccount as a registrar of its pods.
const ExchangeRolesAccount = "system:serviceaccount:example-ns:example-roles"

// The third account every Rig's BROKER_EXCHANGE_ACCOUNTS lists: a Legion daemon's own pod, whose
// entry fixes DaemonExchangeSession, the session a daemon of ExchangeProject writes Dispatch
// under, and names the Rig's approver (Operator) as its person, since Dispatch refuses every
// write of a token that names none (SIGN_IN_REQUIRED). It is an account of its own rather than
// DaemonAccount, which a Rig lists for no exchange: the registration route refuses a pod token of
// an account the exchange does not list (POD_ACCOUNT_NOT_LISTED), and a test of that refusal
// presents the daemon's own login token.
const (
	DaemonExchangeAccount = "system:serviceaccount:legion-system:legion-daemon-exchange"
	DaemonExchangeSession = "legion-daemon:" + ExchangeProject
)

// The fourth account every Rig's BROKER_EXCHANGE_ACCOUNTS lists: a pod of a second project,
// OtherProject, whose entry fixes OtherProjectSession and names the Rig's approver as its person,
// so a test holds a token that Dispatch serves for its person and that names a project other
// than ExchangeProject.
const (
	OtherProjectAccount = "system:serviceaccount:other-ns:other-project-worker"
	OtherProject        = "OTHER"
	OtherProjectSession = "other-project-worker"
)

// The one workflow every Rig's BROKER_EXCHANGE_WORKFLOWS lists and what a run of it may write. It
// fixes no session, so a run names its own.
const (
	ExchangeRepository = "example-org/example-repo"
	ExchangeWorkflow   = ".github/workflows/release.yaml"
	ExchangeRef        = "refs/heads/main"
)

// Rig is a live broker HTTP server (real handlers, real Postgres) plus a direct handle to its
// store — enough to drive a machine login, a session enrollment, and an agent-secret request
// end to end over genuine HTTP, and to reach into the store directly for what the API itself has
// no route to do (e.g. forcing a launcher credential's expiry). A machine login is decided on one
// of the routes Dispatch's server calls, with UIToken as the caller's credential and Operator
// named in the body as the approver; a secret request on the broker's own approval page, by
// Operator signed in at the Rig's provider (Decide).
type Rig struct {
	// URL is the broker's own httptest.Server base URL: every proof's htu and every request
	// object's aud must check against this one value.
	URL string
	// EdgeURL is the base URL of the broker's edge, the second httptest.Server WithEdge mounts
	// api.RegisterEdge on: every request object and proof made there names it in place of URL.
	// It is "" for a Rig with no edge.
	EdgeURL string
	// Operator is the approver, named by email as Dispatch names a signed-in person, also the
	// owner of the fixture secrets below and the operator of the sessions a test enrolls.
	Operator string
	// OperatorFile already holds Operator, trimmed — ready to hand to a helper.Broker as its
	// OperatorFile field.
	OperatorFile string
	// UIToken is the ServiceAccount token this Rig's APIAccount presents on the routes Dispatch's
	// server calls (UI). It is minted once, for an hour, so a test may send it from a goroutine
	// of its own where failing t is not allowed.
	UIToken string
	// ListenerToken is ListenerAccount's own token, minted the same way: a listed caller that may
	// introspect and nothing else, for a test driving what a caller's powers refuse.
	ListenerToken string
	Store         *store.Store
	// Secrets is the memory store the broker reads, which a test writes to as a person would,
	// before asking the broker to reread a secret; nil when WithSecretStore gave the broker
	// another store.
	Secrets *memory.Store
	// Registry holds the policy's two metrics as cmd/cipherd/main.go builds them on its own
	// registry: broker_policy_store_reads_total, counted from the first load on, and
	// broker_unservable_secrets, registered once that load answered; and, for a Rig built
	// WithDispatchAccess, the hold gate's broker_hold_unchecked_total and the Dispatch client's
	// broker_member_kind_unchecked_total. A test reads them through Registry.Handler(), the scrape
	// main serves.
	Registry *metrics.Registry
	// Policy is the broker's live policy, for a test that reloads it as the broker's five-minute
	// reload does (Refresh): the rig's own reload runs once an hour, so never within a test.
	Policy *policy.Current
	// podIssuer and podKey back every token this Rig mints — a pod's enrolment token, a service
	// account's login token, and a subject token for the exchange: a local OIDC issuer this Rig's
	// own verifier (wired into its enroll.Service and its api.Deps by NewRig) trusts, and the
	// signing key they are minted under.
	podIssuer *oidctest.Issuer
	podKey    *oidctest.Key
	// secondIssuer and secondKey are WithSecondPodIssuer's second cluster and the key its tokens
	// are minted under; nil for a Rig of one cluster.
	secondIssuer *oidctest.Issuer
	secondKey    *oidctest.Key
	// serviceLogins is the broker's live BROKER_SERVICE_LOGINS: DaemonAccount, as legion-daemon,
	// and each account WithPersonPod names, as the service it names.
	serviceLogins map[string]enroll.ServiceLogin
	// podOperators is the broker's live BROKER_POD_OPERATORS: each account WithPersonPod names,
	// answering its person, and no account by default. It is one map, which the enroll.Service
	// and the requests.Machine share, and which the machine.Service reads through that
	// enroll.Service. So a change SetPodOperator makes reaches all three.
	podOperators map[string]string
	// deps and providerOptions are what NewRig wired its broker with, which
	// ReplicaWithoutDispatchSignIn wires a second broker on the same database with.
	deps            api.Deps
	providerOptions []ProviderOption
}

// Option changes how NewRig wires its broker.
type Option func(*rigConfig)

type rigConfig struct {
	lease                time.Duration
	maxConns             int
	minters              map[string]requests.Minter
	accessLifetime       time.Duration
	personPods           []personPod
	exchangeAccounts     string
	exchangeJobAccounts  string
	exchangeListings     map[string]string
	personSignInApproval *oauth.ApproveSettings
	podRegistrars        api.PodRegistrars
	projectAccess        *projectaccess.Client
	// projectAccessNow is the clock WithDispatchAccess gives the client and the gate; nil is the
	// wall clock.
	projectAccessNow func() time.Time
	// projects is WithProjectAccess: the token exchange's own check of projects and member kinds,
	// for a test that gives it a reader of its own.
	projects     projectaccess.Access
	profiles     string
	startAirlock func(*requests.Machine)
	edge         bool
	// secondPodIssuer is WithSecondPodIssuer.
	secondPodIssuer bool
	// edgeDeviceLimit is the edge's bucket every caller of a device authorization shares
	// (api.Edge.DeviceLimit); nil is api.DefaultEdgeDeviceLimit.
	edgeDeviceLimit *ratelimit.Limit
	// edgeDeviceLogin wraps the edge's device login (api.Edge.DeviceLogin); nil is the login as
	// it is.
	edgeDeviceLogin func(api.DeviceLoginFunc) api.DeviceLoginFunc
	// dispatchSignInOff is a broker started with BROKER_DISPATCH_SIGNIN unset; a Rig serves the
	// Dispatch sign-in by default (WithoutDispatchSignIn).
	dispatchSignInOff bool
	// secretStore, when set (WithSecretStore), is the store the broker reads in place of the
	// memory store, storeName the store GET /v1/settings names and storeFields that store's own
	// settings fields.
	secretStore secretstore.Store
	storeName   string
	storeFields map[string]string
	// storePrefix, when set (WithSecretsPrefix), is the prefix the broker reads its store's
	// secrets under and GET /v1/settings names, in place of policytest.Prefix.
	storePrefix string
	// openStore, when set (WithOpenedSecretStore), is the store's backend, which the broker opens
	// as cipherd does, in place of secretStore.
	openStore secretstore.Backend
	// rereadBudget, when set (WithRereadBudget, WithOpenedSecretStore), is the store's whole fleet
	// reread budget the broker's reread buckets derive from (api.NewRereadRate), as cipherd's do;
	// unset, the api's default limits.
	rereadBudget *ratelimit.Limit
	// storeCheck, when set (WithStoreCheck), runs once the broker's store is open and before its
	// first read; its error stops the rig.
	storeCheck func(ctx context.Context) error
	// personSignIn is WithPersonSignIn's issuer, standing in for Google; nil takes no person's
	// sign-in on a machine.
	personSignIn *oidctest.Issuer
	// observe, when set (WithObserver), sees each call the Rig's own address takes before the
	// broker answers it.
	observe func(*http.Request)
}

// EdgeMachineLoginURL is the page a device authorization made at a Rig's edge sends its person
// to (BROKER_EDGE_MACHINE_LOGIN_URL), and EdgeWorkspaceDomain the one domain a Rig's edge counts
// as the Workspace's beside SignInDomain (BROKER_SIGNIN_WORKSPACE_DOMAINS).
const (
	EdgeMachineLoginURL = "https://dispatch.edge.example/credentials/machine"
	EdgeWorkspaceDomain = "second.example"
)

// WithEdge gives the broker its edge, as BROKER_EDGE_LISTEN_ADDR does: api.RegisterEdge on an
// httptest.Server of its own at Rig.EdgeURL, over the same Deps the Rig's own address serves,
// sending a person to EdgeMachineLoginURL and refusing a login on SignInDomain or
// EdgeWorkspaceDomain. The Rig's machine-login service, request machine and launcher credentials'
// chain each take EdgeURL as their EdgeAudience, as cmd/cipherd wires them.
func WithEdge() Option {
	return func(c *rigConfig) { c.edge = true }
}

// WithEdgeDeviceLimit is WithEdge with limit as the edge's bucket every caller of a device
// authorization shares, for a test of that bucket that cannot wait for its refill.
func WithEdgeDeviceLimit(limit ratelimit.Limit) Option {
	return func(c *rigConfig) { c.edge, c.edgeDeviceLimit = true, &limit }
}

// WithEdgeDeviceLogin is WithEdge with wrap around the edge's device login (api.Edge.DeviceLogin),
// for a test of what the edge does with a login its pre-check refused and its login opened.
func WithEdgeDeviceLogin(wrap func(api.DeviceLoginFunc) api.DeviceLoginFunc) Option {
	return func(c *rigConfig) { c.edge, c.edgeDeviceLogin = true, wrap }
}

// WithSecondPodIssuer names a second cluster beside the Rig's own issuer, as a broker with
// BROKER_K8S_OIDC_ISSUER=first=<own>,second=<second> and BROKER_EXCHANGE_K8S_ISSUER=first,second
// does: a registration's pod token and a pod's subject token of either verify, each against the
// issuer it names. Every exchange entry, service login and listed caller names no issuer, so each
// takes the first alone, as the broker reads such an entry; SecondSubjectToken and a
// DelegationSubject's SecondCluster mint the second issuer's tokens.
func WithSecondPodIssuer() Option {
	return func(c *rigConfig) { c.secondPodIssuer = true }
}

// ProviderOption changes the OAuth provider NewOAuthProvider constructs. It stays variadic so
// existing rigs retain the default issuer and exchange entries unchanged.
type ProviderOption func(*providerConfig)

type providerConfig struct {
	// accessLifetime is how long the access tokens the provider issues live; zero is fifteen
	// minutes, as main sets it where BROKER_ACCESS_TOKEN_SECONDS is unset.
	accessLifetime time.Duration
	projectAccess  projectaccess.Access
	hold           *hold.Gate
	approve        *oauth.ApproveSettings
	// identities is the identity registry NewRig built and whose listed identities it gives the
	// request machine too; nil has NewOAuthProvider build its own (newIdentities).
	identities *identity.Registry
	// dispatchSignIn is BROKER_DISPATCH_SIGNIN=on (oauth.Config.DispatchSignIn): NewRig sets it
	// unless WithoutDispatchSignIn (dispatch_signin.go), and every other caller of
	// NewOAuthProvider leaves it off, as a broker started with the setting unset does.
	dispatchSignIn bool
	// google is WithGoogleIssuer's issuer; nil configures no Google issuer, as a broker with
	// BROKER_GOOGLE_OIDC_AUDIENCE unset has none.
	google *oidctest.Issuer
	// secondCluster is WithSecondCluster's issuer; nil names the one cluster issuer alone.
	secondCluster *oidctest.Issuer
	// personSignIns gives the exchange the two writers a person's sign-in on a machine needs, for
	// a registry NewRig built with WithPersonSignIn's Google issuer in it.
	personSignIns bool
	// keysWaitArm is WithKeysWaitArm's arm, testwait.BoundArm(t) unless a test replaces it.
	keysWaitArm oidc.WaitArm
}

// WithKeysWaitArm replaces the arm NewOAuthProvider gives the registry it builds
// (bootIdentities: the boot's keys and the Kubernetes provider's own issuer set) and the exchange's
// keys deadline. The default is testwait.BoundArm(t); nil keeps those production bounds. It does
// not change an injected registry, including NewRig's, or ClusterCallers' and ClusterPods' arms.
func WithKeysWaitArm(arm oidc.WaitArm) ProviderOption {
	return func(c *providerConfig) { c.keysWaitArm = arm }
}

// WithSecondCluster names second beside the provider's own cluster issuer, as a broker with
// BROKER_K8S_OIDC_ISSUER=first=<issuer>,second=<second> and BROKER_EXCHANGE_K8S_ISSUER=first,second
// does: its token exchange takes a pod's token of either, each checked against the keys of the
// issuer it names, which the kubernetes provider reads itself. The exchange's entries name no
// issuer, so each takes the first alone.
func WithSecondCluster(second *oidctest.Issuer) ProviderOption {
	return func(c *providerConfig) { c.secondCluster = second }
}

// WithGoogleIssuer gives the provider's token exchange google as its Google issuer, as a broker
// with BROKER_GOOGLE_OIDC_AUDIENCE and BROKER_SIGNIN_DEVICE_AUDIENCE set has one: the identity
// registry NewOAuthProvider builds holds the google provider too (newIdentities), with a key set
// of its own over google, a machine's identity token taken for GoogleMachineAudience and a
// person's for GooglePersonAudience, and beside them the two writers oauth.ExchangeConfig requires
// of such a broker, the machine's launcher credential (enroll.Service.MachineCredentials) and the
// person's sign-in (enroll.Service.PersonSignIns), each writing in the exchange's own
// transaction, as the oauth package's person fixture wires them. It lists one fleet,
// GoogleMachineAccount's, and no sign-in domain, so no person's trade is admitted past its tokens'
// checks. NewOAuthProvider fails t when it is given beside a registry NewRig built, which holds no
// Google issuer.
func WithGoogleIssuer(google *oidctest.Issuer) ProviderOption {
	return func(c *providerConfig) { c.google = google }
}

// WithLease sets the enrollment lease the broker grants, an hour by default, for a test whose
// launcher must renew a session within it.
func WithLease(lease time.Duration) Option {
	return func(c *rigConfig) { c.lease = lease }
}

// WithPoolMaxConns caps the broker's database pool at n connections (pgx's pool_max_conns), for a
// test that starves it; pgx's default otherwise.
func WithPoolMaxConns(n int) Option {
	return func(c *rigConfig) { c.maxConns = n }
}

// WithMinters gives the broker a minter for each type minters names, as cmd/cipherd/main.go's
// typeMinters does, so a test releases a type secret through a minter aimed at its own stub
// upstream; none by default.
func WithMinters(minters map[string]requests.Minter) Option {
	return func(c *rigConfig) { c.minters = minters }
}

// WithObserver calls observe with each call the Rig's own address takes, before the broker answers
// it, so a test counts the calls a client made of a route: a refusal the broker answers writes
// nothing to its store for the test to read.
func WithObserver(observe func(*http.Request)) Option {
	return func(c *rigConfig) { c.observe = observe }
}

// WithDispatchAccess wires the rig's broker to Dispatch at baseURL as cmd/cipherd wires one whose
// BROKER_PROJECT_ACCESS_URL is set: one Dispatch client, which the token exchange, the enrollment,
// the request machine and the policy loader's project checks read and which keeps each person
// answer in the rig's store (projectaccess.Client.Keep), and the hold gate built on that client and
// the rig's store, given to every field of the broker that takes it. now is the
// clock the client's 30-second cache of an answer (projectaccess.CacheTTL) and the gate's memories
// are timed by, so a test can move it past an answer it would otherwise wait out; nil is the
// wall clock, as main runs. NewRig fails t when it is given with WithProjectAccess, which gives the
// token exchange a reader of its own.
func WithDispatchAccess(baseURL string, account ciphertoken.Account, now func() time.Time) Option {
	return func(c *rigConfig) {
		c.projectAccess = projectaccess.New(baseURL, account, nil)
		if now != nil {
			c.projectAccess.UseClock(now)
		}
		c.projectAccessNow = now
	}
}

// WithProjectAccess gives the broker's token exchange access as its check of what Dispatch says
// each person sees and what kind of member they are, as BROKER_PROJECT_ACCESS_URL does; none by
// default, which is a broker that checks no project. It builds no hold gate: for a broker that
// holds people too, WithDispatchAccess.
func WithProjectAccess(access projectaccess.Access) Option {
	return func(c *rigConfig) { c.projects = access }
}

// WithAccessLifetime makes every access token the broker issues live d, a machine login's and an
// exchanged one's alike, as BROKER_ACCESS_TOKEN_SECONDS sets it; fifteen minutes by default.
func WithAccessLifetime(d time.Duration) Option {
	return func(c *rigConfig) { c.accessLifetime = d }
}

// WithPersonSignIn has the broker take a person's sign-in on a machine, as a broker with
// BROKER_GOOGLE_OIDC_ISSUER, BROKER_GOOGLE_OIDC_AUDIENCE, BROKER_SIGNIN_DEVICE_AUDIENCE,
// BROKER_VM_SERVICES and BROKER_SIGNIN_DOMAIN set does: google stands in for Google; a person's own
// identity token for GooglePersonAudience whose hd is SignInDomain is traded with the machine's
// own for GoogleMachineAudience, of GoogleMachineAccount, as the actor; and the trade writes the
// person's sign-in and the box's credential, which lives until the person's identity token
// expires, in its own transaction, as cmd/cipherd wires them (enroll.PersonSignIns,
// enroll.Service.MachineCredentials).
func WithPersonSignIn(google *oidctest.Issuer) Option {
	return func(c *rigConfig) { c.personSignIn = google }
}

// WithPersonSignInApproval lets a test confirm a box sign-in's approve request.
func WithPersonSignInApproval(settings *oauth.ApproveSettings) Option {
	return func(c *rigConfig) { c.personSignInApproval = settings }
}

// WithProfiles serves file as the deployment's profiles file, the JSON BROKER_PROFILES_FILE
// names (policytest.ProfilesFile builds one), so a test asks for a profile by its name as a session
// of a deployment that lists it does. Every github-app secret the policy serves is a profile's or
// an access word's (policy.ReasonGitHubAppByName), so a test that releases an uppercase App names
// its profile here. With no such option, or with "", the rig has no profiles file, as a deployment
// that leaves the setting unset has none. Use WithAirlock to serve a profile through a proxy.
func WithProfiles(file string) Option {
	return func(c *rigConfig) { c.profiles = file }
}

// WithAirlock lets the test mount the real proxy and set its URL and roots on the request machine
// before the first release. The callback owns the listener and its cleanup.
func WithAirlock(start func(*requests.Machine)) Option {
	return func(c *rigConfig) { c.startAirlock = start }
}

// personPod is one WithPersonPod: an account that BROKER_POD_OPERATORS maps to person, and the
// service the account logs in as.
type personPod struct {
	account, service, person string
}

// WithPersonPod maps account to person, as a BROKER_POD_OPERATORS entry does, and lets account
// log in as service with its own token, as the BROKER_SERVICE_LOGINS entry does that the setting
// needs for each account it maps. Without the second entry, a token login of account is refused
// ACCOUNT_NOT_LISTED before any rule of the mapping applies. Give the option once for each account
// to map. config.Load refuses a mapped account that BROKER_SERVICES binds, or whose service it
// names, so give an account other than WorkerAccount and a service other than legion-daemon.
func WithPersonPod(account, service, person string) Option {
	return func(c *rigConfig) { c.personPods = append(c.personPods, personPod{account, service, person}) }
}

// WithExchangeListings replaces the fixture's Kubernetes and GitHub exchange allowlists.
// An empty list names nobody, so tests can isolate other kinds of access at the same address.
func WithExchangeListings(accounts, workflows string) Option {
	return func(c *rigConfig) {
		c.exchangeListings = map[string]string{
			"BROKER_EXCHANGE_ACCOUNTS":  accounts,
			"BROKER_EXCHANGE_WORKFLOWS": workflows,
		}
	}
}

// WithExchangeReadAccounts sets the projected accounts that exchange for a read-only token.
func WithExchangeReadAccounts(entries string) Option {
	return func(c *rigConfig) {
		if c.exchangeListings == nil {
			c.exchangeListings = make(map[string]string)
		}
		c.exchangeListings["BROKER_EXCHANGE_READ_ACCOUNTS"] = entries
	}
}

// WithSecretStore has the broker read store in place of its memory store, and its GET /v1/settings
// answer store: name with fields, that store's own settings fields: a test of the CLI against a
// store the CLI writes in its own way (the AWS store over its Secrets Manager fake) hands the CLI
// the same store. Rig.Secrets is nil, and the rig's two fixtures are not in store: a test puts
// what it needs there itself.
func WithSecretStore(name string, store secretstore.Store, fields map[string]string) Option {
	return func(c *rigConfig) { c.secretStore, c.storeName, c.storeFields = store, name, fields }
}

// WithSecretsPrefix has the broker read its store's secrets under prefix, and GET /v1/settings
// name it, in place of policytest.Prefix: a store that refuses that prefix, such as 1Password,
// whose prefix is a title prefix of lowercase letters, digits and hyphens, holds its secrets under
// a prefix of its own.
func WithSecretsPrefix(prefix string) Option {
	return func(c *rigConfig) { c.storePrefix = prefix }
}

// WithRereadBudget has the broker derive its reread buckets from budget, a store's whole fleet
// reread budget (secretstore.Backend.RereadBudget), through api.NewRereadRate, as cipherd does
// for the store it mounts, in place of the api's default limits: a test of a store whose budget is
// tighter than the default meets the limits that store runs at.
func WithRereadBudget(budget ratelimit.Limit) Option {
	return func(c *rigConfig) { c.rereadBudget = &budget }
}

// WithOpenedSecretStore has the broker open its store as cipherd does (cmd/cipherd/main.go):
// backend's configuration parsed from this process's environment under the rig's prefix
// (WithSecretsPrefix), as BROKER_SECRETS_PREFIX, and opened with the broker's logger, the rig's
// database (store.Store.SecretStoreDatabase) and the wall clock. GET /v1/settings names the
// store and the parsed configuration's settings fields (secretstore.Config.Settings), and the
// reread buckets derive from the entry's RereadBudget, as cipherd wires both. A test of a real
// store thus meets the broker's own path to it. Any refusal fails t; the store is closed when t
// ends.
//
// The backend is the caller's: ciphertest links no store of its own, so a test of one store does
// not link the others' clients. A test that mounts the store cipherd would looks it up itself
// (backends.Lookup).
func WithOpenedSecretStore(backend secretstore.Backend) Option {
	return func(c *rigConfig) { c.openStore = backend }
}

// WithStoreCheck has the rig run check once the broker's store is open and before anything reads
// it: after WithOpenedSecretStore's configuration and open, with their refusals, and before the
// policy's first load, which is the store's first List. An error from check fails t with it, and
// the rig starts nothing that reads the store. A live test passes the check its vault must pass
// before any item call, after the settings a broker would refuse have refused it.
func WithStoreCheck(check func(ctx context.Context) error) Option {
	return func(c *rigConfig) { c.storeCheck = check }
}

// NewRig holds two secrets the person ada@example.com owns, in a memory store (Rig.Secrets):
// TEST_SECRET, human-tier, which a request from any session makes an approval request to her,
// and TEST_AUTO_SECRET, agent-tier, which her own sessions get at once; WithSecretStore gives it
// another store, which holds what its caller put there. It wires a real pod verifier (a local
// OIDC issuer trusted by the identity registry's kubernetes provider, mirroring
// cmd/cipherd/main.go's own wiring), which is also what authenticates the listed caller of the
// routes Dispatch's server calls, and mounts api.Register on an httptest.Server as
// cmd/cipherd/main.go and api_test.go's newTestServer mount it, but with no answer recorder in
// front (answer.Middleware): its answers carry no answer id, and its Registry counts none of
// them. It moves these bounds to t's give-up: each route's bound, the member-kind read and the
// edge's health ping (its server clock's WithTimeout, clocktest.TimeoutsAtGiveUp), the exchange's
// keys deadline and every read of its registry's issuers (testwait.BoundArm); the identity keys
// deadline, the request's deadline less a reserve, follows the route's bound to near the give-up.
// A test of one of those bounds registers a server of its own with api.Register, on a clock whose
// WithTimeout is not wrapped and with no arm. It skips t when BROKER_TEST_DATABASE_URL is unset
// (storetest.Open's own contract).
func NewRig(t *testing.T, options ...Option) *Rig {
	t.Helper()
	config := rigConfig{lease: time.Hour, accessLifetime: 15 * time.Minute}
	for _, option := range options {
		option(&config)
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
	// The broker's store: WithOpenedSecretStore's, opened as cipherd opens it, WithSecretStore's,
	// or a memory store holding the two fixtures; each under the rig's prefix.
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
	// The policy's metrics as main wires them: the store-read counter before the first load,
	// which NewCurrent takes, and the gauge of unservable secrets once NewCurrent has answered.
	// The loader serves a secret tagged with a project only where the broker can ask Dispatch
	// whether that project is private, as main's does (policy.Configuration.ProjectChecks).
	// Its profiles are WithProfiles's file, or none.
	registry := metrics.New()
	// The Dispatch client keeps each person answer in this rig's store and counts on its registry,
	// as main's does, before anything is built on it.
	if config.projectAccess != nil {
		config.projectAccess.Keep(st, slog.Default(), registry)
	}
	loader := policytest.Loader(secretStore)
	loader.Configuration.Prefix = prefix
	loader.Configuration.ProjectChecks = config.projectAccess != nil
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
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	// The edge's server, made before anything is built on its URL, as srv is for the Rig's own.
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
	// loginIssuers is what each service login and listed caller names: none beside one bare
	// issuer URL, and the first issuer alone beside a second, as the broker reads an entry that
	// names none.
	var loginIssuers []string
	if config.secondPodIssuer {
		second = oidctest.New(t)
		secondKey = second.PublishKey(t, "second-signing-key")
		loginIssuers = []string{"first"}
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
	// Projects is set below only when the rig holds a Dispatch client: config.projectAccess is a
	// *projectaccess.Client, and a nil one put in the interface field is a non-nil Access that
	// panics at its first read, so a rig with no client would ask Dispatch on every enrollment.
	//
	// The rig's identity registry is built once here: it reads every launcher credential's subject
	// and spells every pod principal enrollment and requests act on, and the OAuth provider's
	// exchange trades through the same one, as cmd/cipherd gives all three the one registry.
	arm := testwait.BoundArm(t)
	signInDomain := ""
	if config.personSignIn != nil {
		signInDomain = SignInDomain
	}
	exchangeListings := make(map[string]string)
	if config.exchangeAccounts != "" {
		exchangeListings["BROKER_EXCHANGE_ACCOUNTS"] = config.exchangeAccounts
	}
	if config.exchangeJobAccounts != "" {
		exchangeListings["BROKER_EXCHANGE_JOB_ACCOUNTS"] = config.exchangeJobAccounts
	}
	for setting, value := range config.exchangeListings {
		exchangeListings[setting] = value
	}
	booted := newIdentities(t, issuer, config.personSignIn, second, arm, signInDomain, exchangeListings)
	identities := booted.Registry
	enr, err := enroll.New(&enroll.Service{
		Store: st, Lease: config.lease, Pod: booted.Pods, Issuers: booted.Issuers,
		ServiceLogins: serviceLogins, ServicesByAccount: servicesByAccount, PodOperators: podOperators,
		Subjects: identities, Policy: identities.Policy(),
	}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	enr.Chain = enroll.NewChainVerifier(st, srv.URL, time.Minute)
	enr.Chain.EdgeAudience = edgeURL
	// The enrollment asks Dispatch whether a person may see each project their session names, on
	// the one client main gives every consumer (enroll.Service.Projects); none without it.
	if config.projectAccess != nil {
		enr.Projects = config.projectAccess
	}
	// A session name is held here as the real broker holds one with no account paired
	// (oauthstore.Store.SetSessionPairs never called, BROKER_SESSION_ACCOUNT_PAIRS unset), so it
	// belongs to one principal: the binder is a store on the same pool the OAuth provider's own
	// store uses (NewOAuthProvider, built below), so a name the token exchange binds and a name an
	// enrollment binds are the one table's.
	enr.Sessions = oauthstore.New(st.Pool)

	reqMachine := &requests.Machine{
		Store: st, Policy: cur, Secrets: secretStore, PendingTTL: 12 * time.Hour,
		Audience: srv.URL, EdgeAudience: edgeURL, Skew: time.Minute, Replay: enr.Replay, Minters: config.minters,
		Persons: enr, Subjects: identities, Issuers: booted.Issuers,
	}
	reqMachine.Chain = requests.NewChainVerifier(st, srv.URL, time.Minute, reqMachine.Policy)
	if config.startAirlock != nil {
		config.startAirlock(reqMachine)
	}
	// The request machine reads a credential's project from the same entries the exchange mints
	// from, and asks Dispatch about projects on the one client, as main gives it both
	// (requests.Machine.Exchange and Projects).
	reqMachine.Exchange = identities.Policy()
	if config.projectAccess != nil {
		reqMachine.Projects = config.projectAccess
	}
	providerOptions := []ProviderOption{func(c *providerConfig) {
		c.identities, c.personSignIns = identities, config.personSignIn != nil
		c.approve = config.personSignInApproval
	}}
	// The hold gate, as main builds it where BROKER_PROJECT_ACCESS_URL is set: on the exchange's
	// own Dispatch client, which keeps its answers in this rig's store. Without WithDispatchAccess
	// there is none, and every field that takes one is nil, which holds nobody.
	var gate *hold.Gate
	if config.projectAccess != nil {
		gate = hold.New(hold.Config{Access: config.projectAccess, Log: slog.Default(), Metrics: registry, Now: config.projectAccessNow})
		providerOptions = append(providerOptions, func(c *providerConfig) {
			c.projectAccess = config.projectAccess
			c.hold = gate
		})
	}
	if config.projects != nil {
		// WithProjectAccess: the token exchange's own check of projects and member kinds, and no
		// hold gate.
		providerOptions = append(providerOptions, func(c *providerConfig) { c.projectAccess = config.projects })
	}
	providerOptions = append(providerOptions, func(c *providerConfig) {
		c.accessLifetime, c.dispatchSignIn = config.accessLifetime, !config.dispatchSignInOff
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
	// The listed callers are Kubernetes service accounts, the kind of the registry's pod provider.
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
		// The registry's API verifier, as the broker's own wiring has it: a pod enrolling and a
		// listed caller present tokens of the same issuer for the same audience.
		Callers: identities.Callers(identity.UseAPI),
		Enroll:  enr, Machine: reqMachine, MachineLogin: mach, PodRegistrars: podRegistrars,
		OAuth: provider, DeviceLogin: mach.LoginDevice, TokenHooks: mach.TokenHooks(),
		Proof:  &proof.Verifier{Skew: time.Minute, Lookup: enr.Lookup, LookupLauncher: enr.AuthenticateLauncher, Replay: enr.Replay},
		Policy: cur, SecretsStore: storeName, SecretsPrefix: prefix, SettingsFields: storeFields,
		Approval: NewApprovalPage(t, SignIn(issuer, podKey), srv.URL, st, reqMachine, WithApprovalHold(gate)),
		Hold:     gate,
		Clock:    clocktest.TimeoutsAtGiveUp(t, clock.Real()),
	}
	// The reread buckets of WithRereadBudget's or the opened store's budget, as cipherd builds
	// them from the store it mounts; otherwise the api's default limits.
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
		podIssuer: issuer, podKey: podKey, secondIssuer: second, secondKey: secondKey,
		serviceLogins: serviceLogins, podOperators: podOperators,
		deps: deps, providerOptions: providerOptions,
	}
	rig.UIToken = rig.MintAccountToken(t, APIAccount, time.Hour)
	rig.ListenerToken = rig.MintAccountToken(t, ListenerAccount, time.Hour)
	return rig
}

// MintApproveGrantForTest runs the broker's proxy minting step for a grant the
// test's own rig issued. Tests of Dispatch can then present the same credential
// shape without also building a proxy and its certificate chain.
func (r *Rig) MintApproveGrantForTest(t *testing.T, id, thumbprint string) string {
	t.Helper()
	grants := oauthstore.ApproveGrants{Store: oauthstore.New(r.Store.Pool)}
	grant, err := grants.MintedByID(t.Context(), strings.TrimPrefix(id, "approve:"))
	if err != nil {
		t.Fatalf("read the test broker's approve grant: %v", err)
	}
	token, err := r.deps.OAuth.MintGrantToken(t.Context(), grant, thumbprint)
	if err != nil {
		t.Fatalf("mint the test broker's approve grant token: %v", err)
	}
	return token
}

// openSecretStore opens backend as cmd/cipherd opens the store it mounts: its configuration
// parsed from this process's environment under prefix, its open settings read from the same
// environment (Backend.ParseOpen, as config.Load reads them), and OpenStore lent the broker's
// logger, st's database and the wall clock. It answers the store, its name, the configuration's
// settings fields and the backend's reread budget, closes the store when t ends, and fails t on any
// refusal.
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

// Caller is the account a caller name carries, for an api.Deps a test wires itself as well as for
// the Rig's own: the broker's boot reads BROKER_API_ACCOUNTS this way, and a name its table does
// not know fails t here exactly as it would refuse that boot.
func Caller(t *testing.T, name string) api.Account {
	t.Helper()
	account, known := api.AccountFor(name)
	if !known {
		t.Fatalf("api.AccountFor(%q): the broker knows no caller of that name", name)
	}
	return account
}

// MachineLoginURL is the rig broker's machine-login page, the device grant's verification_uri.
const MachineLoginURL = "https://dispatch.example/credentials/machine"

// newIdentities is the identity registry a rig's broker trades on, built as cmd/cipherd builds it
// from its identity settings: its one stand-in issuer is both the cluster, whose tokens a pod
// enrolls and a listed caller authenticates with at podAudience, and GitHub; it lists the four
// accounts and the one workflow the Rig's constants name. With google nil it lists no machine, so
// there is no box a person could have signed in on and no domain to hold one to. A google issuer
// adds the google provider WithGoogleIssuer describes: google as BROKER_GOOGLE_OIDC_ISSUER, its
// machine and person audiences, its fleet and the allowed sign-in domain.
// The arm reaches every read of these issuers; nil keeps the production bounds.
func newIdentities(t *testing.T, issuer, google, secondCluster *oidctest.Issuer, arm oidc.WaitArm, signInDomain string, listings ...map[string]string) identityboot.Boot {
	t.Helper()
	env := map[string]string{
		"BROKER_K8S_OIDC_ISSUER": issuer.URL(), "BROKER_K8S_OIDC_AUDIENCE": podAudience,
		"BROKER_EXCHANGE_K8S_AUDIENCE":    ExchangeAudience,
		"BROKER_EXCHANGE_GITHUB_ISSUER":   issuer.URL(),
		"BROKER_EXCHANGE_GITHUB_AUDIENCE": githubAudience,
		"BROKER_EXCHANGE_ACCOUNTS": ExchangeAccount + "=" + ExchangeProject + "=" + ExchangePerson + "=" + ExchangeSession +
			" " + ExchangeRolesAccount + "=" + ExchangeProject + "=" + ExchangePerson +
			" " + DaemonExchangeAccount + "=" + ExchangeProject + "=" + ExchangePerson + "=" + DaemonExchangeSession +
			" " + OtherProjectAccount + "=" + OtherProject + "=" + ExchangePerson + "=" + OtherProjectSession,
		"BROKER_EXCHANGE_WORKFLOWS": ExchangeRepository + "=" + ExchangeWorkflow + "=" + ExchangeRef + "=" + ExchangeProject + "=" + ExchangePerson,
	}
	for _, listing := range listings {
		for setting, value := range listing {
			env[setting] = value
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
	return bootIdentities(t, env, arm, identity.Shared{SignInDomain: signInDomain})
}

// bootIdentities uses the test context so issuer retry workers stop before the fixture closes.
func bootIdentities(t testing.TB, env map[string]string, arm oidc.WaitArm, shared identity.Shared) identityboot.Boot {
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

// Identities is a broker's identity registry with no issuer and no entry, built through
// identity/boot as cmd/cipherd builds it: the reader of every launcher credential's subject and
// the speller of every pod principal, which an enroll.Service (Subjects) and a requests.Machine
// (Subjects) of another package's rig need, so such a rig names no provider package itself.
func Identities(t testing.TB) *identity.Registry {
	t.Helper()
	return bootIdentities(t, nil, testwait.BoundArm(t), identity.Shared{}).Registry
}

// ClusterCallers is what the identity registry hands the broker's API for a cluster whose
// projected tokens issuer signs, held to audience: the kubernetes provider's API verifier, built
// through identity/boot as cmd/cipherd builds it (BROKER_K8S_OIDC_ISSUER and
// BROKER_K8S_OIDC_AUDIENCE), so a rig of another package needs no provider package of its own.
func ClusterCallers(t testing.TB, issuer, audience string) []identity.CallerVerifier {
	t.Helper()
	return clusterBoot(t, issuer, audience).Registry.Callers(identity.UseAPI)
}

// ClusterPods is the same cluster's pod verifier at audience, which an enroll.Service of another
// package's rig verifies a pod's enrollment token with (Pod).
func ClusterPods(t testing.TB, issuer, audience string) identity.PodVerifier {
	t.Helper()
	return clusterBoot(t, issuer, audience).Pods
}

// clusterBoot is the identity registry of a broker told about one cluster, whose projected tokens
// issuer signs, held to audience. Its reads of that issuer wait at t's give-up (testwait.BoundArm,
// through bootIdentities): no caller measures their bounds.
func clusterBoot(t testing.TB, issuer, audience string) identityboot.Boot {
	t.Helper()
	return bootIdentities(t, map[string]string{"BROKER_K8S_OIDC_ISSUER": issuer, "BROKER_K8S_OIDC_AUDIENCE": audience}, testwait.BoundArm(t), identity.Shared{})
}

// identitySettings is every identity provider's settings read from env, as the broker reads them
// from its environment (identity/boot's Load); a variable env does not name is unset.
func identitySettings(t testing.TB, env map[string]string) identityboot.Settings {
	t.Helper()
	settings, err := identityboot.Load(func(name string) string { return env[name] })
	if err != nil {
		t.Fatalf("identityboot.Load: %v", err)
	}
	return settings
}

// ClusterAccount is the Kubernetes service account subject names, as BROKER_API_ACCOUNTS lists
// one (config.ParseAccount): the key api.Deps.APIAccounts holds a cluster caller under.
func ClusterAccount(t testing.TB, subject string) identity.Account {
	t.Helper()
	account, err := identityboot.ParseAccount("BROKER_API_ACCOUNTS", subject, subject)
	if err != nil {
		t.Fatalf("config.ParseAccount(%s): %v", subject, err)
	}
	return account
}

// DeviceLifetime is how long a device code and its user code the rig broker issues wait for a
// person's decision (oauth.Config.DeviceLifetime), as long as cmd/cipherd's pending machine login.
const DeviceLifetime = 15 * time.Minute

// NewOAuthProvider builds the machine login's OAuth provider on st's database as
// cmd/cipherd/main.go does: device codes live as long as a pending machine login, access tokens
// fifteen minutes, refresh tokens as long as a launcher credential, and verification_uri is
// MachineLoginURL. Its token exchange reads issuer for both kinds of subject token — a pod's, for
// ExchangeAudience, and a workflow run's, for githubAudience — and lists the four accounts and the
// one workflow the Rig's constants name, so an exchange test has an identity to be, a registered
// one, a daemon's fixed session, a second project's, and an unlisted one to be refused as. Given
// WithGoogleIssuer, it takes a machine's and a person's Google identity tokens too.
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
	if config.identities != nil && (config.google != nil || config.secondCluster != nil) {
		t.Fatal("ciphertest.WithGoogleIssuer or WithSecondCluster beside a registry NewRig built: that registry holds neither")
	}
	identities := config.identities
	if identities == nil {
		identities = newIdentities(t, issuer, config.google, config.secondCluster, config.keysWaitArm, "").Registry
	}
	// The enrollment service the provider revokes a reused login's credential through and, given
	// WithGoogleIssuer, mints a machine's credential and records a person's sign-in through, as
	// cmd/cipherd's own one is: its ends cancel pending requests through requests.PendingEnder.
	enrollments, err := enroll.New(&enroll.Service{Store: st, Subjects: identities, Policy: identities.Policy()}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	oauthStore := oauthstore.New(st.Pool)
	oauthStore.Reused = enrollments.RevokeReusedCredential
	secret, err := oauthStore.Secret(context.Background())
	if err != nil {
		t.Fatalf("OAuth secret: %v", err)
	}
	exchangeConfig := oauth.ExchangeConfig{
		Registry:    identities,
		Projects:    config.projectAccess,
		Hold:        config.hold,
		KeysWaitArm: config.keysWaitArm,
	}
	if config.google != nil || config.personSignIns {
		exchangeConfig.MachineCredentials = enrollments.MachineCredentials()
		exchangeConfig.PersonSignIns = enrollments.PersonSignIns(true)
	}
	provider, err := oauth.New(oauth.Config{
		Secret: secret, DeviceLifetime: DeviceLifetime, AccessLifetime: accessLifetime,
		RefreshLifetime: 7 * 24 * time.Hour, VerificationURL: MachineLoginURL, ProofSkew: time.Minute,
		Exchange: exchangeConfig, DispatchSignIn: config.dispatchSignIn, Approve: config.approve,
	}, oauthStore)
	if err != nil {
		t.Fatalf("oauth.New: %v", err)
	}
	return provider
}

// request issues method against baseURL+path through client on ctx, with an optional body
// (marshaled to JSON) and headers, and answers the status and the body bytes. It asserts no
// status itself: a caller does that, so a mismatch names the actual body.
//
// ctx carries the request's one bound, the test binary's deadline less testwait's margin
// (testwait.Context): a broker a loaded machine slows is waited for, and one that never answers
// fails the test there.
//
// It is the one request body in this package: Rig.Req and Client.Req differ in the broker they
// name, the client they go out on, and at — the process a failure is about, " (at host:port)"
// for a Client pinned to one of two processes serving one database, and empty for a Rig, which
// has one broker and so nothing to tell apart.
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

// Req issues method against path on the real broker with an optional body (marshaled to JSON)
// and headers, returning the decoded status and body bytes. It never asserts a status itself: a
// caller does that so a mismatch names the actual body.
func (r *Rig) Req(t *testing.T, method, path string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	return request(t, testwait.Context(t), http.DefaultClient, r.URL, method, path, headers, body, "")
}

// UI is Req as the listed caller of the routes Dispatch's server calls: it presents UIToken, the
// ServiceAccount token this Rig minted for APIAccount, which is the credential Dispatch's own
// server presents in production.
func (r *Rig) UI(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	return r.Req(t, method, path, map[string]string{"Authorization": "Bearer " + r.UIToken}, body)
}

// Introspect is what the broker's introspection reads token back as, asked as the Envoy listener
// asks it: POST /v1/oauth/introspect with the token in a form, presenting ListenerToken. It fails
// t on any answer but 200.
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

// NewSession inserts a live session enrollment of operator's, under a launcher credential of its
// own, straight into the Rig's store (InsertSession), and answers it with its key: a session for a
// row that needs a session's proof and not the enrollment route that makes one.
func (r *Rig) NewSession(t *testing.T, operator string) (enrollmentID string, key *ecdsa.PrivateKey) {
	t.Helper()
	return InsertSession(t, r.Store.Pool, operator)
}

// Execer is what InsertSession writes through: a *pgxpool.Pool or a *pgx.Conn on a broker's own
// database.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// InsertSession writes a live session enrollment of operator's, under a launcher credential of its
// own, through db, and answers it with its key: the one session insert for a row that needs a
// session's proof, on a Rig (NewSession) or on a real broker binary's database, and not the
// enrollment route that makes one.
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

// RereaderOperator is the operator of a session a row makes only to read what a reread answers a
// session: a login of its own, so that no row reading an approver's or an operator's sessions meets
// one of them.
const RereaderOperator = "rereader@example.com"

// Reread asks the broker to reread name as a session of its own (NewSession), the caller the
// reread route answers once the reread is done: whether the broker now serves the name, why not,
// and as which type. A caller with no proof is answered 202 at once, before the reread reads the
// store, so a row that reads what the broker serves, or goes on to ask for the secret, rereads
// this way.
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

// uiCall is the UI-route caller a machine-login decision goes out through: Rig.UI or Client.UI,
// which differ in the broker they reach and the bearer they carry.
type uiCall func(t *testing.T, method, path string, body any) (int, []byte)

// decideMachineLogin decides the pending machine login whose confirmation code is code, through
// ui, as the operator does on Dispatch's machine-login page: it looks the login up by that code,
// then approves or denies it naming approver as the approver. It returns the launcher credential
// an approval minted, "" for a denial, and fails t on any other answer. at names the process a
// failure is about, as request's does.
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

// Decide decides the pending secret request recordID as Operator on the broker's own approval
// page, as the operator does: signed in at the Rig's provider, from the record's page
// (ciphertest.Decide).
func (r *Rig) Decide(t *testing.T, recordID string, approve bool) {
	t.Helper()
	Decide(t, r.URL, r.podIssuer, r.Operator, recordID, approve)
}

// DecideMachineLogin decides the pending machine login whose confirmation code is code, naming
// this Rig's Operator as the approver.
func (r *Rig) DecideMachineLogin(t *testing.T, code string, approve bool) (credentialID string) {
	t.Helper()
	return decideMachineLogin(t, r.UI, r.Operator, code, approve, "")
}

// DecideMachineLoginAs decides the pending machine login whose confirmation code is code, naming
// approver as the approver, as a person other than the Rig's Operator does on Dispatch's page.
func (r *Rig) DecideMachineLoginAs(t *testing.T, approver, code string, approve bool) (credentialID string) {
	t.Helper()
	return decideMachineLogin(t, r.UI, approver, code, approve, "")
}

// MintPodToken mints a projected service-account token bound to podUID — the shape the
// kubernetes identity provider's pod verifier reads — signed by this Rig's own local OIDC issuer,
// which the Rig's enroll.Service trusts as its PodVerifier (wired in NewRig). Mirrors
// internal/cipher/enroll/enroll_test.go's own mintPodToken helper.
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

// DaemonAccount is the ServiceAccount every Rig's BROKER_SERVICE_LOGINS lets log in as
// legion-daemon with its token (POST /v1/launcher-credentials/token), as a Legion daemon's own
// account does, and the one registrar every Rig's BROKER_POD_REGISTRARS lists: for WorkerAccount,
// ExchangeRolesAccount and ExchangeAccount, so its token registers a pod of any of the three at
// POST /v1/oauth/exchange/pod-sessions and no other account's does.
const DaemonAccount = "system:serviceaccount:legion-system:legion-daemon-test"

// WorkerAccount is the ServiceAccount the pods MintPodToken mints tokens for run as, which every
// Rig's BROKER_SERVICES binds to the service DaemonAccount logs in as, as a Legion worker pod's
// account is bound to legion-daemon. BROKER_POD_REGISTRARS lists DaemonAccount for it, and no
// entry of BROKER_EXCHANGE_ACCOUNTS, BROKER_EXCHANGE_READ_ACCOUNTS or BROKER_EXCHANGE_JOB_ACCOUNTS
// lists it, so a registration of one of its pods is refused by the exchange policy (403
// POD_ACCOUNT_NOT_LISTED), past the route's own checks.
const WorkerAccount = "system:serviceaccount:legion:worker"

// MintAccountToken mints a projected ServiceAccount token for account, expiring lifetime from now
// (a negative lifetime mints one already expired), signed by this Rig's own local OIDC issuer for
// its audience: what a daemon's token file holds. Bound to no pod, as `kubectl create token` mints.
func (r *Rig) MintAccountToken(t *testing.T, account string, lifetime time.Duration) string {
	t.Helper()
	claims := r.podIssuer.Claims(account, podAudience)
	now := time.Now()
	claims["iat"] = now.Add(min(lifetime, 0) - 5*time.Second).Unix()
	claims["exp"] = now.Add(lifetime).Unix()
	return r.podIssuer.Mint(t, r.podKey, claims)
}

// MintAccountPodToken is MintAccountToken bound to podUID: the projected ServiceAccount token a
// pod's own kubelet mounts, which names both the account it runs as and the pod it is. A service
// that logs in with one of these logs in as that pod rather than as the account at large, which
// is what lets several pods of one account hold logins at the same time.
func (r *Rig) MintAccountPodToken(t *testing.T, account, podUID string, lifetime time.Duration) string {
	t.Helper()
	return accountPodToken(t, r.podIssuer, r.podKey, account, podUID, lifetime)
}

// SecondAccountPodToken is MintAccountPodToken signed by WithSecondPodIssuer's second cluster.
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

// MintSubjectToken mints a pod's projected ServiceAccount token for account, bound to podUID and
// carrying this Rig's exchange audience: the subject token POST /v1/oauth/token takes for the
// Kubernetes token type. A podUID of "" mints one bound to no pod, which the exchange refuses.
func (r *Rig) MintSubjectToken(t *testing.T, account, podUID string) string {
	t.Helper()
	return subjectToken(t, r.podIssuer, r.podKey, account, podUID)
}

// SecondSubjectToken is MintSubjectToken signed by WithSecondPodIssuer's second cluster.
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

// PodIssuerURL is the URL of the issuer every token this Rig mints is signed by but the second
// cluster's: the URL a registration of its pod token records (oauthstore.PodEvidence).
func (r *Rig) PodIssuerURL() string { return r.podIssuer.URL() }

// SecondPodIssuerURL is the URL of WithSecondPodIssuer's second cluster.
func (r *Rig) SecondPodIssuerURL(t *testing.T) string {
	t.Helper()
	return r.secondCluster(t).URL()
}

// secondCluster is WithSecondPodIssuer's issuer, failing t on a Rig of one cluster.
func (r *Rig) secondCluster(t *testing.T) *oidctest.Issuer {
	t.Helper()
	if r.secondIssuer == nil {
		t.Fatal("ciphertest: this Rig names no second cluster: build it WithSecondPodIssuer")
	}
	return r.secondIssuer
}

// MintWorkflowToken mints a continuous-integration workflow run's token as GitHub mints one —
// the repository, the workflow file's ref, the git ref and the run id the exchange decides by —
// signed by this Rig's own issuer for its GitHub audience. The claims name the listed workflow
// unless a caller gives another repository, workflow or ref.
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

// FailPodKeys makes the key set of this Rig's pod issuer, the issuer every token it mints is
// signed under, answer status in place of the set, as oidctest.Issuer.FailKeys does; a status of 0
// serves the set again. While it fails, every token the broker checks against that set (a
// service's token login, a pod's enrolment and its renewal, a listed caller's token, a token
// exchange's subject) reaches no verdict, and the broker answers 503 ISSUER_UNAVAILABLE with
// Retry-After. The broker reads a failed set again only once the FailureSpacing of its last failed
// read has passed (oidc.DefaultKeysFailureSpacing, 5 s), so a set served again answers from then.
func (r *Rig) FailPodKeys(status int) {
	r.podIssuer.FailKeys(status)
}

// SetPodOperator changes account's entry in this Rig's BROKER_POD_OPERATORS, as an operator
// editing that entry and redeploying the broker does: a person maps account to that person, and
// "" drops the entry. The broker reads the setting at each decision, so the next call that reads
// it sees the change. A login that a pod made before the change keeps its operator until the pod
// logs in again. account stays in BROKER_SERVICE_LOGINS.
func (r *Rig) SetPodOperator(account, person string) {
	if person == "" {
		delete(r.podOperators, account)
		return
	}
	r.podOperators[account] = person
}
