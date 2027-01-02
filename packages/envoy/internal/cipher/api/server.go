package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/approval"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/rolefront"
)

// DeviceLoginFunc opens a device login's record from the device authorization request's form and
// the user code the provider minted, in the provider's transaction (Deps.DeviceLogin).
type DeviceLoginFunc func(ctx context.Context, form url.Values, userCode string) error

type Deps struct {
	PublicURL string
	// APIAccounts is BROKER_API_ACCOUNTS: the account of each listed caller of the routes
	// accountAuth authenticates — a ServiceAccount subject, or the Google account address a
	// caller's Google identity token carries in its email claim, each with its kind — answering
	// that caller: its name and the powers its name carries (AccountFor, which is the only way to
	// build one). An account it does not name is refused, so an account taken off it stops calling
	// as soon as the broker reads it again, and a listed caller reaches only the routes whose power
	// it holds. A Google caller is the Envoy listener on a VM, which holds no Kubernetes token at
	// all; everything else about such a caller — its name, its powers and every refusal — is the
	// Kubernetes caller's.
	APIAccounts map[identity.Account]Account
	// RoleFront is BROKER_ROLE_FRONT, BROKER_ROLE_GROUP, BROKER_ROLE_PRINCIPAL_PREFIX and the
	// families of BROKER_ROLE_FRONT_FAMILIES: the Envoy and Open Policy Agent front before the
	// broker, which sets rolefront.Header to the groups that hold each request's caller. The zero
	// front is off, and then nothing reads the header: APIAccounts gives each listed caller its
	// powers, and BROKER_POD_REGISTRARS' pairs its registrars. Where the front decides the powers
	// family the header decides a caller's powers instead (rolePowers, roleAccount), and where it
	// decides the registrars family it decides who registers a pod's session (the pod-register
	// role); a request to such a route without the header, with it twice or with an entry that is
	// no group address is 403 ROLE_HEADER_REFUSED: the broker never falls back to the lists. A
	// family the setting leaves out keeps its list and reads no header.
	RoleFront identity.RoleFront
	// Callers verifies those callers' identity tokens: the identity registry's API verifiers
	// (identity.UseAPI), in its order, each against its issuer and the audiences the broker sets
	// for its kind's API callers — every audience BROKER_K8S_OIDC_AUDIENCE lists for a Kubernetes
	// token, the one every machine of the deployment already holds a token for for a Google one.
	// Empty is a broker that trusts no issuer for its API callers, where no caller reaches an
	// accountAuth route at all (ACCOUNT_TOKENS_OFF).
	Callers []identity.CallerVerifier
	// Groups is the set of group members the broker keeps in its store, which PUT /v1/groups
	// replaces (groups.Directory.Replace). Nil answers that route 503 GROUPS_OFF. No admission
	// check reads it.
	Groups       *groups.Directory
	Enroll       *enroll.Service
	Machine      *requests.Machine
	MachineLogin *machine.Service
	Proof        *proof.Verifier
	// PodRegistrars is BROKER_POD_REGISTRARS, the registrar and pod account pairs POST
	// /v1/oauth/exchange/pod-sessions admits: a registration whose caller's login account no
	// entry pairs with the account of the pod it registers is 403 POD_REGISTRAR_NOT_LISTED,
	// whatever BROKER_SERVICE_LOGINS lists. Nil, the setting unset, lists no pair, so the route
	// admits no registration at all.
	PodRegistrars PodRegistrars
	// PodRegistrationTokens verifies a registration's pod token at
	// BROKER_POD_REGISTRATION_AUDIENCE, each against the issuer of BROKER_K8S_OIDC_ISSUER its iss
	// names, as Enroll.Pod verifies the audiences BROKER_K8S_OIDC_AUDIENCE lists: cmd/cipherd takes
	// both from the Kubernetes provider (identityboot.Open), whose verifiers read each issuer's
	// discovery document and key set through one oidc.IssuerSet, so the two share each issuer's
	// reads. Only POST /v1/oauth/exchange/pod-sessions reads it, beside Enroll.Pod, so no other
	// route accepts a token of that audience. Nil is a broker with no such audience, whose
	// registration route accepts the listed audiences alone.
	PodRegistrationTokens identity.PodVerifier
	// Policy is the live agent-secret policy, which POST /v1/secrets/{name}/reread rereads one
	// name of (policy.Current.RefreshOne).
	Policy *policy.Current
	// NotifyReread tells every other pod serving this database to reread name, the fan-out
	// internal/cipher/reread's Notifier sends over Postgres LISTEN/NOTIFY; nil means no fan-out,
	// which is a single-pod broker and every test that wires none. POST
	// /v1/secrets/{name}/reread is its one route (notifyPeers, from rereadSecret and from the
	// reread it runs after answering, rereadAfterAnswer), which explains both when it is called
	// and why it is called from the route rather than from RefreshOne. moved is the names whose
	// value this pod's own reread of name may have moved (policy.Lookup.Moved, RefreshOne's), whose
	// held values cmd/cipherd drops from its airlock proxy.
	//
	// It reports nothing, because the handler has nothing to do with a failure: the local reread
	// has already succeeded and its answer stands, so whether a failed fan-out is logged, and at
	// what level, belongs to the function cmd/cipherd supplies.
	NotifyReread func(ctx context.Context, name string, moved []string)
	// Detached counts the work a route starts that outlives its answer, the reread run after a
	// 202, for the stop sequence to wait on (Detached.Wait); nil counts nothing, for a mux nothing
	// stops.
	Detached *Detached
	// SecretsPrefix is BROKER_SECRETS_PREFIX, the namespace GET /v1/settings answers.
	SecretsPrefix string
	// SecretsStore is BROKER_SECRETS_STORE, the store GET /v1/settings names (its registry
	// entry's Name).
	SecretsStore string
	// SettingsFields are the contributors' own fields of GET /v1/settings, by JSON name, written
	// after the fixed fields: the store's (secretstore.Config.Settings: the AWS store's key ARN
	// with its account and region, the GCP store's key name and project, the memory store's file)
	// and the identity providers' (identity/boot's Boot.SettingsFields: the google provider's
	// google_exchange_audience, the audience a machine's `agent-secrets` mints its identity token
	// for). A key equal to a fixed field's name panics Register.
	SettingsFields map[string]string
	// PersonContainers is what PUT /v1/operator/containers/{name} writes a person's container by:
	// BROKER_PERSON_DOMAIN, BROKER_PERSON_CONTAINERS and the broker's own writer of its store. Its
	// zero value, no kinds, refuses every write PERSON_CONTAINERS_OFF.
	PersonContainers PersonContainers
	// LauncherLimits bounds POST /v1/oauth/device_authorization and POST
	// /v1/launcher-credentials/token; nil means DefaultLauncherLimits.
	LauncherLimits *LauncherLimits
	// RereadLimit bounds POST /v1/secrets/{name}/reread per source address; nil means
	// RereadLimitFor of RereadOverallLimit, so that an address's own rate is ordered against
	// the bucket this process really mounts rather than against a constant derived from a
	// bucket it may never mount.
	RereadLimit *ratelimit.Limit
	// RereadOverallLimit bounds that route across every caller at once; nil means
	// DefaultRereadOverallLimit.
	RereadOverallLimit *ratelimit.Limit
	// RereadRate derives both reread buckets from the replica count this process counts and
	// moves them whenever that count changes. The route is served from that rate's own pair
	// whenever it is set (RereadRate.Buckets), so RereadLimit and RereadOverallLimit are then
	// read by nothing. Only cmd/cipherd sets it, from the fleet budget of the store it mounts,
	// and only its serving clock changes the count.
	//
	// nil is every rate fixed at registration, which is what a test gets: cmd/cipherd always
	// builds one, so no broker a deployment runs is without it. A test that wants rates that
	// never move passes none and pins the two limits above, or takes their defaults.
	RereadRate *RereadRate
	// TokenLimit bounds POST /v1/oauth/token per source address; nil means DefaultTokenLimit.
	TokenLimit *ratelimit.Limit
	// AccountLimit bounds non-introspection account routes, the service, operator and
	// edge-listener classes, and the approval and sign-in routes per source address.
	// It is spent before verification or page reads. Nil means DefaultAccountLimit.
	AccountLimit *ratelimit.Limit
	// IntrospectionLimit bounds routes declaring readsTokensBack per source address.
	// It is spent once before caller verification. Nil means DefaultIntrospectionLimit.
	IntrospectionLimit *ratelimit.Limit
	// SessionPathLimit bounds the routes of a session's mail path per source address.
	// It is spent once before caller verification. Nil means DefaultSessionPathLimit.
	SessionPathLimit *ratelimit.Limit
	// TrustedProxyHeader names a request header (e.g. "X-Forwarded-For") the rate limiters'
	// per-address buckets trust for the real client address; empty means keying on r.RemoteAddr,
	// correct only when the broker is reached directly rather than through a reverse proxy or load
	// balancer. See limits.go's clientAddress.
	TrustedProxyHeader string
	// OAuth is the machine login's OAuth provider and the token exchange. POST
	// /v1/oauth/device_authorization, POST /v1/oauth/token, POST /v1/oauth/introspect, POST
	// /v1/oauth/introspect/batch, POST /v1/oauth/revoke, POST /v1/oauth/exchange/pod-sessions,
	// POST /v1/oauth/exchange/pod-sessions/release, POST /v1/oauth/exchange/pane-sessions and POST
	// /v1/oauth/exchange/pane-sessions/release are mounted only when it is set, with DeviceLogin
	// and both TokenHooks, which it then requires (Register panics without them).
	OAuth *oauth.Provider
	// DeviceLogin opens a device login's record from the device authorization request's form and
	// the user code the provider minted, in the provider's transaction (oauthstore.TxFrom on ctx);
	// an error refuses the request (deviceLoginRefusal maps it to the broker's code).
	DeviceLogin DeviceLoginFunc
	// TokenHooks are the broker's steps around each token the provider issues.
	TokenHooks oauth.TokenHooks
	// Approval is the broker's own approval page and its sign-in (internal/cipher/approval),
	// which cmd/cipherd builds from BROKER_SIGNIN_* unless BROKER_SIGNIN=off, when it builds none.
	// Its routes, every one under /approve and /signin/, are mounted only when it is set, so a
	// broker that signs nobody in, and a test rig that wires no page, answer each of them 404.
	Approval *approval.Page
	// Hold is the check of whether Dispatch holds a person's credentials until they sign in
	// again (hold.Gate.Decide), which cmd/cipherd builds where BROKER_PROJECT_ACCESS_URL is set, on
	// the Dispatch client the token exchange asks. Nil is a broker with no Dispatch to ask, which
	// holds nobody.
	Hold *hold.Gate
	// Draining reports whether this process has begun stopping, which GET /healthz answers 503
	// SHUTTING_DOWN for while every other route goes on being served; nil means it never does.
	//
	// This is how a pod stops being sent traffic before it stops accepting it. Kubernetes removes
	// a terminating pod from its Service's EndpointSlice concurrently with the kubelet beginning
	// termination, not before it, so a pod that simply closed its listener at SIGTERM would be
	// refusing connections that were still being routed to it. Failing the health check is what
	// makes a readiness probe, and anything else reading readiness, stop choosing this pod, which
	// is why the drain has to show up here rather than in the listener. nil is every caller that
	// never stops in the first place - ciphertest and the in-process rigs - for which the broker
	// is never draining.
	Draining func() bool
	// ProxyReady reports whether the proxy's certificate authority can sign a bound host's leaf
	// (proxy.Authority.Ready): nil while it holds a certificate whose life is not over. While it
	// errs GET /healthz answers 503 NO_INTERMEDIATE with its reason, so a readiness probe keeps
	// traffic away from a pod whose every bound handshake would fail, and a rolling update keeps
	// the old pods until a new one has its intermediate. This process goes on serving every other
	// route, but that holds only inside it: Kubernetes takes a pod that fails its readiness probe
	// out of every Service that selects it, and the edge's GET /healthz answers from these same
	// Deps, so an unready pod serves no route to anyone. Nil is a broker with no proxy, and every
	// rig that wires none.
	ProxyReady func() error
	// PolicyReady reports whether this pod should still take traffic under the committed policy
	// head: nil while it can decide under the head, or while no pod that can serves at its own
	// address yet, and an error once the head is of a profile generation, profile file or
	// configuration its own cannot reach and such a pod serves there. While it errs GET /healthz
	// answers 503 POLICY_STALE, so readiness hands the pod's traffic, the edge's included, to a
	// pod that can decide; until then the pod answers each decision 503 POLICY_STALE, which
	// callers retry, rather than leave its address with no ready pod, which they would not. It is
	// read on every health request, so it reads nothing itself: cmd/cipherd's answers what its
	// last beat read. Nil is a broker that never falls behind a head of that kind.
	PolicyReady func() error
	// LoginReady reports whether the NATS auth service that this process runs may keep the pod out of
	// its Services: nil once the hub has accepted it or has given no answer for 10 seconds, and nil for
	// good after that, since the pod serves tokens too. Before that GET /healthz answers 503
	// LOGIN_LEVEL_REFUSED for ErrLoginRefused and 503 LOGIN_LEVEL_PENDING for any other error, so the
	// rollout of a release that the hub refuses stops at its first pod. Nil is a broker that runs no
	// auth service.
	LoginReady func() error
	// NATSHold separates GET-only readers from signed operator writes. Its zero value admits
	// neither.
	NATSHold NATSHold
	// NATSEnds is the operator's route that ends a pod or a Google account's tokens, on every route and at the
	// NATS hub. Every Deps mounts it, and NATSHold's operator is its one caller.
	NATSEnds NATSEnds
	// SessionPaths is the routes of a session's mail path, under /v1/nats/sessions, which the
	// operator and the move tool call (SessionPaths). Every Deps mounts them; the zero SessionPaths
	// refuses every caller 403 not_operator, as the zero NATSHold does.
	SessionPaths SessionPaths
	// DatabasePing is the Postgres ping GET /healthz answers from; nil means Enroll.Store.Pool.Ping.
	// RegisterEdge sets the edge's to a one-second cache over it (cachedPing).
	DatabasePing func(context.Context) error
	// EdgeListeners is each edge listener's entry of BROKER_NATS_SERVICES
	// (config.NATSCallout.EdgeListeners): GET /v1/project-repositories answers the account an entry
	// names, presenting its own identity token as a listed caller does, about the projects that
	// entry lists and no others, and refuses every other account. cmd/cipherd reads them whether or
	// not it runs the NATS auth service. Nil lists none, where that route answers no caller.
	EdgeListeners []EdgeListener
	// ProjectRepositories reads Dispatch's answer for GET /v1/project-repositories, fresh on
	// every call (projectrepos.Client, at BROKER_PROJECT_REPOSITORIES_URL with the token of
	// BROKER_PROJECT_REPOSITORIES_TOKEN_FILE). Nil is a broker that reads no project's
	// repositories, where that route answers every listed edge listener 503 REPOSITORIES_UNKNOWN.
	ProjectRepositories ProjectRepositoriesReader
	// AppOperations makes the GitHub App operations POST /v1/github/app-operations asks for, each
	// as the App BROKER_GITHUB_APP_OPERATIONS binds its caller to (appops.Executor). Nil binds no
	// caller, so that route refuses every operation 503 APP_OPERATIONS_UNBOUND.
	AppOperations *appops.Executor
	// Clock is the clock the server arms its request timers on. The server's clock and the answer
	// recorder's (answer.MiddlewareOn) are one clock; nil is clock.Real().
	Clock clock.Clock
	// Tests change the enrollment after authentication and the summary read, so an earlier
	// liveness check cannot stand in for the listing statement's own judgement.
	beforeLiveGrants func(context.Context, string)
}

// pingDatabase pings Postgres: DatabasePing when set, and the store's pool otherwise.
func (d Deps) pingDatabase(ctx context.Context) error {
	if d.DatabasePing != nil {
		return d.DatabasePing(ctx)
	}
	return d.Enroll.Store.Pool.Ping(ctx)
}

// timers is Clock, or clock.Real() when it names none.
func (d Deps) timers() clock.Clock {
	if d.Clock == nil {
		return clock.Real()
	}
	return d.Clock
}

type server struct {
	deps            Deps
	launcherLimiter *launcherLimiter
	// rereadLimiter is the per-address bucket on POST /v1/secrets/{name}/reread
	// (address) and rereadOverall the one every caller shares; refuseReread takes from
	// both or neither. For a Deps that carries a RereadRate these are that rate's own pair, so
	// a change of the replica count moves the rates this route really runs at.
	rereadLimiter *ratelimit.Keyed
	rereadOverall *ratelimit.Bucket
	// tokenLimiter is TokenLimit applied per source address (address).
	// accountLimiter is the bucket approval traffic and bearer traffic share, but for introspection
	// and the routes of a session's mail path.
	tokenLimiter   *ratelimit.Keyed
	accountLimiter *ratelimit.Keyed
	// introspectionLimiter is independent of accountLimiter, keyed on the same address rule.
	introspectionLimiter *ratelimit.Keyed
	// sessionPathLimiter is independent of both, keyed on the same address rule.
	sessionPathLimiter *ratelimit.Keyed
	// holdFloors is this process's floor of each NATS writer hold record (recordFloors), kept
	// for as long as the routes Register mounted serve. holdRowFloor is its floor of the hold row
	// (NATSHold.RowFloor, which the auth service's hold view shares): the highest verified row
	// either has served, read or written, with that row's digest. A database writer other than the
	// operator cannot write a row that verifies, but can put back an older one the operator signed
	// (a prepare row put back mid-hold would lead the operator to sign a release from it), or one
	// of two rows signed at one gen. So GET serves no verified row the floor reads as a replay or a
	// fork (409 below_floor, which the operator's client reads as unknown), a move from a replayed
	// row is 409 gen_mismatch and from a forked one 409 below_floor, and a restore at or below the
	// floor is 409 below_floor. The residual, the records floor's too: each replica keeps its own,
	// for as long as its process lives, so a replica that starts again, or one that has not served,
	// read or written the row since its newer gen, serves an older row put back as it would the
	// genuine one.
	holdFloors   *recordFloors
	holdRowFloor *signedrecord.Floor
	// address is the source address every per-address bucket of this listener keys on:
	// clientAddress under BROKER_TRUSTED_PROXY_HEADER on the broker's own address, and
	// edgeClientAddress at its edge, where a request it reads no address from is refused before
	// any handler runs (edgeFormGate).
	address func(*http.Request) string
	// loginKeyPrefix opens every per-login bucket's key: "" on the broker's own address, and
	// edgeLoginKeyPrefix at its edge.
	loginKeyPrefix string
	// loginKeyByAddress is whether a person's per-login bucket is also keyed on the caller's
	// address (spendDeviceLoginBucket): at the edge, where anyone on the internet can name a
	// person, so a flood from one address cannot empty the bucket that person uses from another.
	loginKeyByAddress bool
	// verificationURI is the page a device authorization on this listener sends a person to:
	// BROKER_MACHINE_LOGIN_URL on the broker's own address (oauth.Provider.VerificationURL), and
	// BROKER_EDGE_MACHINE_LOGIN_URL at its edge.
	verificationURI string
	// pingLogsItself is whether deps.DatabasePing writes its own line for a failed ping, so GET
	// /healthz writes none: at the edge, whose DatabasePing is a cachedPing, so a caller on the
	// internet writes no line of its own (RegisterEdge sets the two together).
	pingLogsItself bool
	// repositoryCalls counts each edge listener's calls of GET /v1/project-repositories still
	// waiting on Dispatch, at most maxRepositoryCallsInFlight each.
	repositoryCalls *callsInFlight
	// ownOnlyLogged lets MachineLoginsOwnOnlyMessage be written once per person per
	// ownOnlyLogEvery (machineLoginsOwnOnly).
	ownOnlyLogged *ratelimit.Keyed
	// clock is Deps.Clock, clock.Real() when it names none (Deps.timers).
	clock clock.Clock
}

func Register(mux *http.ServeMux, deps Deps) {
	if deps.OAuth != nil && (deps.MachineLogin == nil || deps.DeviceLogin == nil || deps.TokenHooks.Before == nil || deps.TokenHooks.After == nil) {
		panic("api: Deps.OAuth needs MachineLogin, DeviceLogin and both TokenHooks")
	}
	if (deps.NATSHold.OperatorToken != nil || deps.NATSHold.ReaderToken != nil || len(deps.NATSHold.Readers) > 0) &&
		(deps.NATSHold.Store.Pool == nil || deps.NATSHold.Store.Schema == "") {
		panic("api: Deps.NATSHold needs Store.Pool and Store.Schema of the hold's tables")
	}
	if deps.NATSEnds.On && (deps.NATSEnds.Store.Pool == nil || deps.NATSEnds.Store.Schema == "" || deps.NATSEnds.Account == nil) {
		panic("api: Deps.NATSEnds needs Store.Pool, Store.Schema and Account where the cut is on")
	}
	if deps.SessionPaths.Token != nil && deps.SessionPaths.Store == nil {
		panic("api: Deps.SessionPaths.Token needs the Store of the sessions' paths")
	}
	for key := range deps.SettingsFields {
		if slices.Contains(fixedSettingsFields, key) {
			panic("api: Deps.SettingsFields holds " + key + ", a fixed field of GET /v1/settings")
		}
	}
	limits := DefaultLauncherLimits
	if deps.LauncherLimits != nil {
		limits = *deps.LauncherLimits
	}
	var rereadLimiter *ratelimit.Keyed
	var rereadBucket *ratelimit.Bucket
	if deps.RereadRate != nil {
		rereadLimiter, rereadBucket = deps.RereadRate.Buckets()
	} else {
		rereadOverall := DefaultRereadOverallLimit
		if deps.RereadOverallLimit != nil {
			rereadOverall = *deps.RereadOverallLimit
		}
		reread := RereadLimitFor(rereadOverall)
		if deps.RereadLimit != nil {
			reread = *deps.RereadLimit
		}
		rereadLimiter, rereadBucket = ratelimit.NewKeyed(reread), ratelimit.NewBucket(rereadOverall)
	}
	token := DefaultTokenLimit
	if deps.TokenLimit != nil {
		token = *deps.TokenLimit
	}
	account := DefaultAccountLimit
	if deps.AccountLimit != nil {
		account = *deps.AccountLimit
	}
	introspection := DefaultIntrospectionLimit
	if deps.IntrospectionLimit != nil {
		introspection = *deps.IntrospectionLimit
	}
	sessionPath := DefaultSessionPathLimit
	if deps.SessionPathLimit != nil {
		sessionPath = *deps.SessionPathLimit
	}
	address := func(r *http.Request) string { return clientAddress(r, deps.TrustedProxyHeader) }
	s := &server{
		deps:                 deps,
		launcherLimiter:      newLauncherLimiter(limits, address, deps.timers().Now),
		rereadLimiter:        rereadLimiter,
		rereadOverall:        rereadBucket,
		tokenLimiter:         ratelimit.NewKeyed(token),
		accountLimiter:       ratelimit.NewKeyed(account),
		introspectionLimiter: ratelimit.NewKeyed(introspection),
		sessionPathLimiter:   ratelimit.NewKeyed(sessionPath),
		holdFloors:           newRecordFloors(),
		holdRowFloor:         deps.NATSHold.RowFloor,
		address:              address,
		repositoryCalls:      newCallsInFlight(maxRepositoryCallsInFlight),
		ownOnlyLogged:        ratelimit.NewKeyed(ratelimit.Limit{Every: ownOnlyLogEvery, Burst: 1}),
		clock:                deps.timers(),
	}
	if s.holdRowFloor == nil {
		s.holdRowFloor = &signedrecord.Floor{}
	}
	if deps.OAuth != nil {
		s.verificationURI = deps.OAuth.VerificationURL()
	}
	for _, route := range routes() {
		if deps.OAuth == nil && (strings.HasPrefix(route.Pattern, oauthRoutes) || route.Pattern == metadataPath || route.Pattern == accessLossesPath) {
			continue
		}
		if deps.OAuth != nil && !deps.OAuth.DeviceGrant() && route.Pattern == deviceAuthorizationPath {
			continue
		}
		if deps.Approval == nil && (strings.HasPrefix(route.Pattern, approvalRoutes) || strings.HasPrefix(route.Pattern, signInRoutes)) {
			continue
		}
		mux.HandleFunc(route.Method+" "+route.Pattern, s.handle(route))
	}
}

// handle is route as a handler of s's listener: the caller authenticated as the row's class
// requires, the answer's record told who it is, the row's hold step run (routeHandler.hold), and
// the row's handler run. Register mounts every row through it, and RegisterEdge the edge's three
// behind its gates, so a row runs one way on either listener. A row with a bound
// (routeHandler.bound, bounded) runs all three on a request whose context ends that long after
// handle starts, so every read they make and the answer's record see the one bound: a store that
// outlasts it ends the request as context.DeadlineExceeded, the broker's own failure, and a
// caller that leaves first still ends it as context.Canceled.
func (s *server) handle(route apiRoute) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if route.Handler.bound > 0 {
			ctx, cancel := s.clock.WithTimeout(r.Context(), route.Handler.bound)
			defer cancel()
			r = r.WithContext(ctx)
		}
		recorder := answer.FromContext(r.Context())
		who, ok := s.authenticate(w, r, route)
		if !ok {
			recorder.NoteCaller(answer.CallerUnauthenticated, "")
			return
		}
		recorder.NoteCaller(who.answerCaller(route.Handler))
		if route.Handler.hold != nil && route.Handler.hold(s, w, r, who) {
			return
		}
		route.Handler.serve(s, w, r, who)
	}
}

// oauthRoutes prefixes the routes the OAuth provider serves, which Register mounts only with one.
const oauthRoutes = "/v1/oauth/"

// approvalRoutes and signInRoutes prefix the approval page's routes, which Register mounts only
// with the page: a broker with BROKER_SIGNIN=off has none, nor does a rig that wires none, and
// either serves those paths not at all.
const (
	approvalRoutes = "/approve"
	signInRoutes   = "/signin/"
)

// authenticate proves who r comes from, as route's authentication requires, or writes the
// refusal. A bad or missing credential is a 401; a store that cannot answer is a 503 naming it,
// never mistaken for a bad credential; and an identity token whose check reached no verdict,
// because its issuer's discovery document or key set could not be read, is no bad credential
// either: 503 ISSUER_UNAVAILABLE with Retry-After (refuseIssuerUnavailable), issuer_unavailable on
// the NATS writer hold's and a session path's routes. A route a ServiceAccount token authenticates —
// one a listed caller's token does (accountAuth), or the operator's beside it
// (accountOrOperatorAuth), one a service's own login token does (serviceAuth) and one an edge
// listener's token does (edgeListenerAuth) — first spends its source address's bucket. A route
// declaring readsTokensBack spends DefaultIntrospectionLimit, one of a session's mail path
// DefaultSessionPathLimit, and the other classes spend DefaultAccountLimit. Each bucket's refusal is
// 429 RATE_LIMITED with Retry-After. Forged tokens past the bucket cost no verification and no fetch
// of the issuer's keys.
// A sound token of a pod or an account that the operator has ended is 403 service_ended on each of
// these routes, and 503 while the broker cannot read that.
// A listed caller must then hold the power its row declares, a service's token must name an
// account BROKER_SERVICE_LOGINS lists and BROKER_POD_OPERATORS does not map (serviceCaller), and
// an edge listener's must name an account an edge-listener entry of BROKER_NATS_SERVICES names
// (edgeListenerCaller). The NATS writer hold's routes (operatorAuth) spend DefaultAccountLimit before
// the caller's token is verified, for the same reason, and the approval page's routes spend it too:
// see the authSignIn case.
// A session route and a launcher route ask the hold gate after authenticate, as their own step in
// handle (routeHandler.hold).
func (s *server) authenticate(w http.ResponseWriter, r *http.Request, route apiRoute) (caller, bool) {
	auth := route.Handler.auth
	switch auth {
	case authNone:
		return caller{}, true
	case authAccount:
		if s.refuseAccountAddress(w, r, route.Handler.power) {
			return caller{}, false
		}
		return s.accountWithPower(w, r, route)
	case authAccountOrOperator:
		if s.refuseAccountAddress(w, r, route.Handler.power) {
			return caller{}, false
		}
		return s.accountOrOperatorCaller(w, r, route)
	case authService:
		if s.refuseAccountAddress(w, r, route.Handler.power) {
			return caller{}, false
		}
		return s.serviceCaller(w, r)
	case authOperator:
		if s.refuseAccountAddress(w, r, route.Handler.power) {
			return caller{}, false
		}
		return s.operatorCaller(w, r, route)
	case authSessionMove:
		if s.refuseBearer(w, r, s.sessionPathLimiter) {
			return caller{}, false
		}
		return s.sessionMoveCaller(w, r)
	case authHoldRead:
		if s.refuseAccountAddress(w, r, route.Handler.power) {
			return caller{}, false
		}
		return s.holdReadCaller(w, r)
	case authEdgeListener:
		if s.refuseAccountAddress(w, r, route.Handler.power) {
			return caller{}, false
		}
		return s.edgeListenerCaller(w, r)
	case authSignIn:
		if !s.accountAddressAllows(r) {
			s.deps.Approval.WriteRateLimited(w, ratelimit.RetryAfterSeconds(s.accountLimiter.Every()))
			return caller{}, false
		}
		session, ok := s.deps.Approval.Authenticate(w, r)
		return caller{signIn: session}, ok
	case authLauncher:
		return s.launcherCaller(w, r)
	case authProof:
		return s.sessionCaller(w, r, "PROOF_INVALID", "proof invalid: not live")
	case authRenewProof:
		return s.sessionCaller(w, r, "ENROLLMENT_NOT_LIVE", "enrollment is not live")
	}
	writeInternal(w, "authenticate", fmt.Errorf("route has unknown authentication %d", auth))
	return caller{}, false
}

// answerCaller is the caller class and identity the answer's record names for a request
// authenticate let through on route (answer.Recorder.NoteCaller), read off the caller's one
// normalized Principal (caller.principal, Principal.record): the launcher credential, the
// enrollment, the listed account, the service and the account it presented, the writer hold's
// operator, as the service operator@<its account>, the edge listener's account, or the signed-in
// person. A route that takes no credential is public, and a route of the approval page reached
// with no live sign-in unauthenticated; a handler that authenticates its own caller notes its
// principal over this one once its proof holds (tokenLogin, and rereadSecret for a session's
// proof).
func (c caller) answerCaller(route routeHandler) (class, id string) {
	return c.principal(route.auth).record()
}

// serviceIdentity is a service's identity in the answer's record: the service it logs in as and
// the account whose token it presented, <service>@<namespace>/<name>.
func serviceIdentity(account machine.ServiceAccount) string {
	return account.Service + "@" + account.Host
}

// refuseWithoutPower writes the refusal of a caller who does not hold needs, the power route
// declares ("POST /v1/oauth/revoke", the method and the pattern the broker mounted), and reports
// true for one: 403 ACCOUNT_LACKS_POWER for a listed caller, and, under an enforcing role front,
// 403 ROLE_REQUIRED naming the groups of the roles that give needs (rolesGiving), none of which the
// front's header named. accountWithPower calls it before the handler runs.
func (s *server) refuseWithoutPower(w http.ResponseWriter, who Account, needs power, route string) bool {
	if who.may(needs) {
		return false
	}
	if front := s.deps.RoleFront; front.Decides(identity.RolePowers) {
		var groups []string
		for _, role := range rolesGiving(needs) {
			groups = append(groups, front.Group(role))
		}
		writeError(w, http.StatusForbidden, "ROLE_REQUIRED", fmt.Sprintf("the caller %q is in none of the groups that may call %s: %s", who.Name, route, strings.Join(groups, ", ")))
		return true
	}
	writeError(w, http.StatusForbidden, oauthwire.AccountLacksPower, fmt.Sprintf("the caller %q may not call %s", who.Name, route))
	return true
}

// launcherCaller authenticates a launcher proof for authenticate, answering the machine login's
// credential the proof's key holds: what launcherAuth's and launcherEndAuth's routes take.
func (s *server) launcherCaller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	subject, err := s.proofSubject(r)
	switch {
	case errors.Is(err, proof.ErrInvalid), errors.Is(err, proof.ErrNotLive):
		writeError(w, http.StatusUnauthorized, "LAUNCHER_INVALID", "the launcher credential is not valid")
		return caller{}, false
	case rosterUnavailable(w, "verify launcher proof", err):
		return caller{}, false
	case err != nil:
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "verify launcher proof", err)
		return caller{}, false
	}
	if subject.LauncherID == "" {
		writeError(w, http.StatusUnauthorized, "LAUNCHER_INVALID", "this route needs a launcher proof, not a session proof")
		return caller{}, false
	}
	cred, err := s.deps.Enroll.CredentialForKey(r.Context(), subject.LauncherID, subject.Thumbprint)
	switch {
	case errors.Is(err, enroll.ErrNoCredential):
		writeError(w, http.StatusUnauthorized, "LAUNCHER_INVALID", "the launcher credential is not valid")
		return caller{}, false
	case err != nil:
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "read launcher credential", err)
		return caller{}, false
	}
	return caller{launcher: cred}, true
}

// sessionCaller authenticates a session proof, for authenticate on every session route and for
// the reread route's handler on a call that carries a Proof header (rereadSecret), answering a
// proof whose enrollment is no longer live with notLiveCode and notLiveMessage: PROOF_INVALID on
// every session route but renew, which alone answers ENROLLMENT_NOT_LIVE so a pod renewer can
// stop. Every other bad proof is PROOF_INVALID on both.
func (s *server) sessionCaller(w http.ResponseWriter, r *http.Request, notLiveCode, notLiveMessage string) (caller, bool) {
	subject, err := s.proofSubject(r)
	if roster := (*enroll.RosterRefusal)(nil); errors.As(err, &roster) && !roster.Stale {
		slog.Warn("broker: a person's pod acts for nobody now; its calls are refused as not live",
			"enrollment", roster.Enrollment, "person", roster.Person, "namespace", roster.Namespace, "reason", roster.Reason)
	}
	switch {
	case errors.Is(err, proof.ErrNotLive):
		writeError(w, http.StatusUnauthorized, notLiveCode, notLiveMessage)
		return caller{}, false
	case errors.Is(err, proof.ErrInvalid):
		writeError(w, http.StatusUnauthorized, "PROOF_INVALID", err.Error())
		return caller{}, false
	case rosterUnavailable(w, "verify proof", err):
		return caller{}, false
	case err != nil:
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "verify proof", err)
		return caller{}, false
	}
	if subject.EnrollmentID == "" {
		writeError(w, http.StatusUnauthorized, "PROOF_INVALID", "this route needs a session proof, not a launcher proof")
		return caller{}, false
	}
	session := requests.SessionPrincipal{Enrollment: subject.EnrollmentID}
	if s.deps.Machine != nil {
		session = s.deps.Machine.ProvedSession(subject)
	}
	return caller{enrollment: subject.EnrollmentID, enrollmentOperator: derefOr(subject.Enrollment.Operator, ""), session: session}, true
}

// refuseHeldLauncher is launcherAuth's hold step: refuseHeld of the person the machine login's
// credential names as its operator, none for a service's login.
func (s *server) refuseHeldLauncher(w http.ResponseWriter, r *http.Request, who caller) bool {
	return s.refuseHeld(w, r, derefOr(who.launcher.Operator, ""))
}

// refuseHeldProof is sessionAuth's hold step: refuseHeld of the person the session's enrollment
// names as its operator, read off the row its proof's verification read (sessionCaller), so a
// session request reads its enrollment once. A pod's enrollment names the person
// BROKER_POD_OPERATORS mapped its account to when its login was made, and is asked about that
// person, as a person's session is; any other pod's names none, and is asked nothing.
// It runs on every session route but those that only end access or renew, and rereadSecret runs it
// on a reread a session signs.
func (s *server) refuseHeldProof(w http.ResponseWriter, r *http.Request, who caller) bool {
	return s.refuseHeld(w, r, who.enrollmentOperator)
}

// refuseHeld asks the hold gate (Deps.Hold) whether Dispatch holds person, the operator a
// session's enrollment or a machine login's credential names, and writes the refusal when it does
// or cannot tell, reporting whether it refused, by the gate's Verdict: 403 MEMBERSHIP_HELD naming
// the person in the gate's words for hold.Held, and 503 HOLD_UNCHECKABLE, saying why in fixed
// words, for every kind that decides nothing, a held answer the gate could not keep among them
// (hold.Verdict.Words). The gate's own error goes to the log alone. No person (an unmapped pod's
// enrollment, a service's login) is asked nothing, and neither is anyone on a broker with no
// gate. The codes are written here, not taken from hold.Verdict.Refusal, because broker-refgen
// reads each refusal's code from writeError's own argument.
func (s *server) refuseHeld(w http.ResponseWriter, r *http.Request, person string) bool {
	if person == "" {
		return false
	}
	return writeVerdictRefusal(w, s.deps.Hold.Decide(r.Context(), person))
}

// writeVerdictRefusal is refuseHeld's answer for the verdict v.
func writeVerdictRefusal(w http.ResponseWriter, v hold.Verdict) bool {
	switch v.Kind {
	case hold.Served:
		return false
	case hold.Held:
		writeError(w, http.StatusForbidden, "MEMBERSHIP_HELD", v.Words())
	default:
		slog.Error("broker: whether Dispatch holds a person cannot be read, so their credential is refused", "person", v.Person, "error", v.Err)
		writeError(w, http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", v.Words())
	}
	return true
}

func (s *server) accountWithPower(w http.ResponseWriter, r *http.Request, route apiRoute) (caller, bool) {
	who, ok := s.accountCaller(w, r)
	if !ok || s.refuseWithoutPower(w, who.account, route.Handler.power, route.Method+" "+route.Pattern) {
		return caller{}, false
	}
	return who, true
}

// heldAgain is the verdict that refuses a release which its route's hold step let in, found as the
// release asked the hold again (recheckHold).
type heldAgain struct{ hold.Verdict }

func (h heldAgain) Error() string { return h.Words() }

// recheckHold is the hold step of a release that waited (requests.CallerCheck.Again): it asks
// Dispatch, past the answer in memory that the first one may have gone by, and answers heldAgain for
// a person whom the hold step would refuse.
func (s *server) recheckHold(ctx context.Context, person string) error {
	if person == "" {
		return nil
	}
	if v := s.deps.Hold.Decide(projectaccess.Fresh(ctx), person); v.Kind != hold.Served {
		return heldAgain{v}
	}
	return nil
}

// accountCaller authenticates a listed caller's own identity token for authenticate, the
// credential accountAuth's routes take, and answers the caller BROKER_API_ACCOUNTS names it:
// its name and its powers, which authenticate then checks against the route's, and the account
// the token proved. The token is verified as identityAccount verifies it; a sound one naming an
// account BROKER_API_ACCOUNTS does not name, or whose entry does not name the issuer that signed
// it (issuerNamed), is 403 ACCOUNT_NOT_LISTED, the one refusal that is the broker's list and not
// the credential. Under an enforcing role front the caller's roles decide in the list's place
// (roleCaller).
func (s *server) accountCaller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	if s.deps.RoleFront.Decides(identity.RolePowers) {
		return s.roleCaller(w, r)
	}
	verified, ok := s.identityAccount(w, r)
	if !ok {
		return caller{}, false
	}
	listed, found := s.deps.APIAccounts[verified.Account]
	if !found {
		writeError(w, http.StatusForbidden, "ACCOUNT_NOT_LISTED", "this account is not in BROKER_API_ACCOUNTS")
		return caller{}, false
	}
	if !issuerNamed(w, verified, listed.Issuers, "ACCOUNT_NOT_LISTED", "BROKER_API_ACCOUNTS entry") {
		return caller{}, false
	}
	return caller{account: listed, proved: verified.Account}, true
}

// roleCaller is accountCaller under an enforcing role front (Deps.RoleFront): the request's
// rolefront.Header is read first, and a request without it, with it twice or with an entry that is
// no group address is 403 ROLE_HEADER_REFUSED before its token is verified. The caller's own token
// is then verified as identityAccount verifies it, and the caller is roleAccount's, named the
// account the token proved, with the powers of its roles and whatever BROKER_API_ACCOUNTS lists
// for it or not: a caller no role admits reaches no route, whose power check then refuses it 403
// ROLE_REQUIRED. BROKER_GITHUB_APP_REPOSITORIES still narrows the App operations of an account it
// names (Account.Repositories), which only takes reach away, and a github-app-read caller it
// scopes to no repository names none (Account.appScoped).
func (s *server) roleCaller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	roles, ok := s.roles(w, r)
	if !ok {
		return caller{}, false
	}
	verified, ok := s.identityAccount(w, r)
	if !ok {
		return caller{}, false
	}
	account := roleAccount(verified.Account.Address, roles)
	account.Repositories = s.deps.APIAccounts[verified.Account].Repositories
	return caller{account: account, proved: verified.Account}, true
}

// roles reads the roles the role front's header gives r's caller (rolefront.Front.Roles), or
// writes 403 ROLE_HEADER_REFUSED saying why and reports false: no header, which only a request
// that did not come through the front lacks, the header twice, or an entry that is no group
// address. It is asked only under an enforcing front.
func (s *server) roles(w http.ResponseWriter, r *http.Request) (rolefront.Roles, bool) {
	roles, err := s.deps.RoleFront.Roles(r.Header)
	if errors.Is(err, rolefront.ErrMissing) {
		err = nil
	}
	if err != nil {
		writeError(w, http.StatusForbidden, "ROLE_HEADER_REFUSED", err.Error())
		return rolefront.Roles{}, false
	}
	return roles, true
}

// withFrontRoles is r carrying, on its context, the reading of its role front's roles header
// rolesHeader and principal header principalHeader (identity.ReadFrontRoles,
// identity.WithFrontRoles), refusals included, under an enforcing front, and r itself under any
// other: a decision made past the API, such as a pod's token exchange or a service's token login,
// then takes from the roles what a list decides under a front that does not enforce, and refuses
// a header the front refused, where the API does not know yet whether a role decides the request.
// withCallerRoles and withSubjectRoles name the headers. It reads them only where the front
// decides one of families (identity.RoleFront.Decides), the families the decisions past it belong
// to, so a family BROKER_ROLE_FRONT_FAMILIES leaves out reads no header.
func (s *server) withFrontRoles(r *http.Request, rolesHeader, principalHeader string, families ...identity.RoleFamily) *http.Request {
	if !slices.ContainsFunc(families, s.deps.RoleFront.Decides) {
		return r
	}
	return r.WithContext(identity.WithFrontRoles(r.Context(), identity.ReadFrontRoles(s.deps.RoleFront.Front, r.Header, rolesHeader, principalHeader)))
}

// withCallerRoles is withFrontRoles of the headers the front sets for the caller's own bearer
// token (rolefront.Header, rolefront.PrincipalHeader): a service route's caller, whose service
// the services family decides, or a pane registration's machine, which the exchange and VM
// families decide. families are the families whose decisions the route makes.
func (s *server) withCallerRoles(r *http.Request, families ...identity.RoleFamily) *http.Request {
	return s.withFrontRoles(r, rolefront.Header, rolefront.PrincipalHeader, families...)
}

// withSubjectRoles is withFrontRoles of the headers the front sets for the token a request's body
// presents (rolefront.SubjectRolesHeader, rolefront.SubjectPrincipalHeader): the subject token of
// POST /v1/oauth/token, the token of a service's token login (POST /v1/launcher-credentials/token), the
// pod token of POST /v1/enrollments and of POST /v1/oauth/exchange/pod-sessions. The front reads
// that token from the body, verifies it and strips any copy of those headers a client sent.
// families are the families whose decisions the route makes.
func (s *server) withSubjectRoles(r *http.Request, families ...identity.RoleFamily) *http.Request {
	return s.withFrontRoles(r, rolefront.SubjectRolesHeader, rolefront.SubjectPrincipalHeader, families...)
}

// writeRoleRefusal answers err, a refusal the role front's roles made past the API
// (identity.ErrRoleRefused), 403 ROLE_HEADER_REFUSED for a header the front refused and 403
// ROLE_REQUIRED for roles that give the caller nothing the decision takes, and reports whether err
// was one.
func writeRoleRefusal(w http.ResponseWriter, err error) bool {
	switch {
	case !errors.Is(err, identity.ErrRoleRefused):
		return false
	case errors.Is(err, rolefront.ErrMissing), errors.Is(err, rolefront.ErrRepeated), errors.Is(err, rolefront.ErrMalformed):
		writeError(w, http.StatusForbidden, "ROLE_HEADER_REFUSED", err.Error())
	default:
		writeError(w, http.StatusForbidden, "ROLE_REQUIRED", err.Error())
	}
	return true
}

// edgeListenerCaller authenticates an edge listener's own identity token for authenticate, the
// credential edgeListenerAuth's routes take, and answers the edge-listener entry of
// BROKER_NATS_SERVICES that names its account (Deps.EdgeListeners). The token is the one a listed
// caller presents, verified the same way (identityAccount), and its entry is held to the issuers
// it names as a BROKER_API_ACCOUNTS entry is (issuerNamed); a sound one naming an account no
// edge-listener entry names, or one whose entry does not name the issuer that signed it, is 403
// NOT_AN_EDGE_LISTENER, whatever else lists that account: the Envoy listener's entry of kind
// listener, or its BROKER_API_ACCOUNTS name, makes it no edge listener.
func (s *server) edgeListenerCaller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	verified, ok := s.identityAccount(w, r)
	if !ok {
		return caller{}, false
	}
	for _, edge := range s.deps.EdgeListeners {
		if edge.Account != verified.Account {
			continue
		}
		if !issuerNamed(w, verified, edge.Issuers, "NOT_AN_EDGE_LISTENER", "edge-listener entry of BROKER_NATS_SERVICES") {
			return caller{}, false
		}
		return caller{edge: edge}, true
	}
	writeError(w, http.StatusForbidden, "NOT_AN_EDGE_LISTENER", "this account is named by no edge-listener entry of BROKER_NATS_SERVICES")
	return caller{}, false
}

// issuerNamed reports whether the entry that lists verified's account, whose issuer names are
// issuers, takes verified's token (oidc.NamesIssuer), or writes the refusal: code, the 403 of an
// account that entry's list does not name, its sentence naming entry. The same account name in
// another cluster is another ServiceAccount, which the entry does not list.
func issuerNamed(w http.ResponseWriter, verified identity.Caller, issuers []string, code, entry string) bool {
	if oidc.NamesIssuer(issuers, verified.Issuer) {
		return true
	}
	writeError(w, http.StatusForbidden, code, "this account's "+entry+" does not name the issuer that signed its token")
	return false
}

// identityKeysReserve is the most of a request's time that identityAccount keeps for the steps
// after its wait for its caller's issuer, for the issuer's key set and, for a Kubernetes issuer the
// broker has not read yet, for its discovery document first: the wait ends at most this long
// before the request's deadline, as a keys deadline, which ends the wait and leaves the request
// live (oidc.WithKeysDeadline). A wait it ends is answered from the cached set where that set holds
// the token's key, and is otherwise oidc.ErrIssuerUnavailable, the route's 503 ISSUER_UNAVAILABLE
// with Retry-After. Without it the wait runs to the read's own timeout, 10 seconds for either read
// (oidc.DefaultKeysFetchTimeout, and the bound of one discovery attempt), longer than the bound of
// each bounded route that checks such a token (wire.RelayedDeadline's 4 seconds,
// wire.OAuthDeadline's 8) but POST /v1/access-losses (wire.LossesDeadline's 15): the bound ends the request first, and a check whose request has ended
// is oidc.ErrCancelled, a 401 refusal of a token that may be sound. The 503 needs only to be
// written, which takes milliseconds of the reserve even on a loaded pod. The rest is for a wait the
// cached set answered, whose route goes on to its own work: 2 seconds is what the token exchange
// keeps of its bound for the steps after its own waits (internal/cipher/oauth's
// exchangeReadReserve). identityKeysContext says how much of it a request keeps on each bound, and
// why a request with little time left keeps less.
const identityKeysReserve = 2 * time.Second

// identityKeysContext is the keys deadline of identityAccount's wait for its caller's issuer
// (oidc.WithKeysDeadline) on ctx, the request's context, with the CancelFunc the caller calls once
// the check returns: projectaccess.ReadContext with no limit of its own and a reserve that is at
// most identityKeysReserve and at most half of the time ctx has left at the check. So a request
// with less than 4 seconds left at its check, twice the reserve, gives its key wait half of that
// time, and one with more keeps the whole reserve. The reserve is held to half because a reserve
// as long as what is left would end the wait before it begins: the keys deadline would already
// have passed, so a key set the broker has not read yet would fail the check at once
// (oidc.ErrKeySet), and the route would answer 503 before its own work, although the request
// still had time to wait for the set. Half of what is left gives the wait and the work after it a
// share each.
//
// handle arms a route's bound before the check, so a request reaches its check with a little
// less than its bound left. Under wire.RelayedDeadline's 4 seconds that is less than twice the
// reserve: the request keeps a little under 2 seconds, and its wait ends halfway from its check to
// the bound. Under wire.OAuthDeadline's 8 it keeps the whole 2 seconds. A route under
// wire.LossesDeadline's 15, or one with no bound of its own, which runs under
// wire.RequestDeadline, 45 seconds, keeps the whole 2 seconds too, but its
// wait never reaches that keys deadline: each read's own timeout, 10 seconds, ends it first. A ctx
// with no deadline is answered as it is, as ReadContext answers one: the wait then ends with the
// request or at the read's own timeout.
func identityKeysContext(ctx context.Context) (context.Context, context.CancelFunc) {
	reserve := identityKeysReserve
	if deadline, ok := ctx.Deadline(); ok {
		reserve = min(reserve, max(0, time.Until(deadline)/2))
	}
	return projectaccess.ReadContext(ctx, 0, reserve)
}

// identityAccount verifies r's bearer, a caller's own identity token, and answers the caller it
// names, its account with its kind and the name of the issuer that signed it, or writes the
// refusal: the one verification accountCaller and edgeListenerCaller share. Each verifier answers
// oidc.ErrIssuer, reading no key, for a token of an issuer it does not take, so a Google token
// reaches the Google verifier whatever the Kubernetes issuers' reads answer.
//
// The taxonomy is the one a daemon's token login uses (machine.Service.VerifyServiceToken) and
// means the same thing for every kind: a broker that trusts no issuer for its callers at all
// (ACCOUNT_TOKENS_OFF), a token that has expired, one that does not verify — which includes a
// sound token naming no account its kind reads one from (*identity.NoAccountError, answered in
// its provider's words) — and one that lives longer than machine.MaxTokenLoginLifetime from its
// issue, so a copied token is spendable for at most an hour. Each is a 401, and no refusal
// repeats the token. A token whose check reached no verdict because its issuer's key set could
// not be read, or, for a Kubernetes issuer the broker reads in the background, its discovery
// document has not been read, is no refusal: it is 503 ISSUER_UNAVAILABLE with Retry-After
// (refuseIssuerUnavailable), whichever kind it is. The check's wait for that key set, or for that
// discovery document, ends before the request's deadline (identityKeysContext), so an issuer that
// does not answer is that 503 too, never the 401 of a check whose request ended first. A sound token whose pod or
// account the operator has ended is 403 service_ended, whether a setting lists the account or not.
func (s *server) identityAccount(w http.ResponseWriter, r *http.Request) (identity.Caller, bool) {
	if len(s.deps.Callers) == 0 {
		writeError(w, http.StatusUnauthorized, "ACCOUNT_TOKENS_OFF", "this broker trusts no token issuer for its API callers, so no caller authenticates with an identity token")
		return identity.Caller{}, false
	}
	raw := bearer(r)
	keysDeadline, release := identityKeysContext(r.Context())
	defer release()
	ctx := oidc.WithKeysDeadline(r.Context(), keysDeadline)
	for _, verifier := range s.deps.Callers {
		verified, err := verifier.VerifyCaller(ctx, raw)
		if errors.Is(err, oidc.ErrIssuer) {
			continue
		}
		var none *identity.NoAccountError
		if errors.As(err, &none) {
			writeError(w, http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID", none.Reason)
			return identity.Caller{}, false
		}
		return verified, s.liveIdentityToken(w, err, verified.IssuedAt, verified.Expiry) && !s.refuseServiceEnded(w, r, callerOrigin(verified))
	}
	writeError(w, http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID", "the caller's token names no issuer this broker trusts for its API callers")
	return identity.Caller{}, false
}

// liveIdentityToken is identityAccount's judgement of one token its verifier judged, whichever
// kind it is: err is what the verifier answered. It reports whether the token is sound, or
// writes the refusal.
func (s *server) liveIdentityToken(w http.ResponseWriter, err error, issuedAt, expiry time.Time) bool {
	switch {
	case errors.Is(err, oidc.ErrExpired):
		writeError(w, http.StatusUnauthorized, "ACCOUNT_TOKEN_EXPIRED", "the caller's identity token has expired")
		return false
	case errors.Is(err, oidc.ErrIssuerUnavailable):
		refuseIssuerUnavailable(w, "verify the caller's identity token", err)
		return false
	case err != nil:
		writeError(w, http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID", "the caller's identity token does not verify")
		return false
	case issuedAt.IsZero():
		writeError(w, http.StatusUnauthorized, "ACCOUNT_TOKEN_TOO_LONG_LIVED", "the caller's identity token names no issue time (iat)")
		return false
	case expiry.Sub(issuedAt) > machine.MaxTokenLoginLifetime+s.deps.Proof.Skew:
		writeError(w, http.StatusUnauthorized, "ACCOUNT_TOKEN_TOO_LONG_LIVED", "the caller's identity token lives longer than an hour from its issue")
		return false
	}
	return true
}

// serviceCaller authenticates a service's projected ServiceAccount token for serviceAuth. It
// shares token verification, the lifetime bound and service-login mapping with token login, but
// refuses a role-pod account without asking the cluster or its roster group. An unlisted account
// or an entry that excludes the token's issuer is 403 ACCOUNT_NOT_LISTED. A broker that trusts no
// Kubernetes token issuer answers 401 ACCOUNT_TOKENS_OFF. An issuer that cannot be read answers
// 503 ISSUER_UNAVAILABLE with Retry-After. No refusal repeats the token.
//
// A verified account mapped to a person, or a role-pod account with no exact service-login entry,
// is 403 PERSON_ACCOUNT, whether its token is bound to a pod or not. A token of a pod that the
// operator has ended is 403 service_ended, and 503 DATABASE_UNAVAILABLE while that cannot be read.
func (s *server) serviceCaller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	keysDeadline, release := identityKeysContext(r.Context())
	defer release()
	ctx := oidc.WithKeysDeadline(s.withCallerRoles(r, identity.RoleServices).Context(), keysDeadline)
	account, err := s.deps.MachineLogin.VerifyServiceCaller(ctx, bearer(r))
	if errors.Is(err, machine.ErrPersonAccount) {
		writeError(w, http.StatusForbidden, "PERSON_ACCOUNT", "this ServiceAccount is a person's pod's, and a person's account calls no service route")
		return caller{}, false
	}
	if writeRoleRefusal(w, err) {
		return caller{}, false
	}
	switch {
	case errors.Is(err, machine.ErrTokenLoginsOff):
		writeError(w, http.StatusUnauthorized, "ACCOUNT_TOKENS_OFF", "this broker trusts no Kubernetes token issuer, so no service authenticates with a ServiceAccount token")
		return caller{}, false
	case errors.Is(err, machine.ErrTokenExpired):
		writeError(w, http.StatusUnauthorized, "ACCOUNT_TOKEN_EXPIRED", "the ServiceAccount token has expired")
		return caller{}, false
	case errors.Is(err, machine.ErrTokenTooLongLived):
		writeError(w, http.StatusUnauthorized, "ACCOUNT_TOKEN_TOO_LONG_LIVED", "the ServiceAccount token lives longer than an hour from its issue")
		return caller{}, false
	case errors.Is(err, machine.ErrAccountNotListed):
		writeError(w, http.StatusForbidden, "ACCOUNT_NOT_LISTED", "this ServiceAccount is not in BROKER_SERVICE_LOGINS for the issuer that signed its token, and is no person's pod's")
		return caller{}, false
	case errors.Is(err, oidc.ErrIssuerUnavailable):
		refuseIssuerUnavailable(w, "verify the caller's ServiceAccount token", err)
		return caller{}, false
	case err != nil:
		writeError(w, http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID", "the ServiceAccount token does not verify")
		return caller{}, false
	}
	if account.Person != "" {
		writeError(w, http.StatusForbidden, "PERSON_ACCOUNT",
			fmt.Sprintf("BROKER_POD_OPERATORS maps the ServiceAccount %s to a person, or it is a person's pod's, and a person's account calls no service route", account.Subject))
		return caller{}, false
	}
	if s.refuseServiceEnded(w, r, serviceends.Origin{Pod: account.PodUID}) {
		return caller{}, false
	}
	return caller{service: account}, true
}

// proofSubject verifies r's Proof header and returns who it authenticates, unwrapped: authLauncher
// and authProof each translate a failure into their own vocabulary (LAUNCHER_INVALID vs
// PROOF_INVALID), so this reports
// only the raw error.
func (s *server) proofSubject(r *http.Request) (proof.Subject, error) {
	return s.deps.Proof.Verify(r.Context(), r.Header.Get("Proof"), r.Method, s.deps.PublicURL+r.URL.Path, time.Now())
}

func bearer(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

// maxJSONBodyBytes caps every JSON request body the broker reads, as Dispatch's own core.DecodeJSON does.
const maxJSONBodyBytes = 1 << 20

func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return err
	}
	switch _, err := decoder.Token(); {
	case err == nil:
		return errors.New("body must contain one JSON value")
	case !errors.Is(err, io.EOF):
		return err
	}
	return nil
}

// readJSON decodes r's body as exactly one JSON value into v: at most maxJSONBodyBytes (413
// REQUEST_TOO_LARGE), no field v does not declare and nothing after the value (400 with
// invalidCode). It writes the refusal itself and reports whether decoding succeeded.
func readJSON(w http.ResponseWriter, r *http.Request, v any, invalidCode string) bool {
	err := decodeJSONBody(w, r, v)
	var tooLarge *http.MaxBytesError
	switch {
	case err == nil:
		return true
	case errors.As(err, &tooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", fmt.Sprintf("request body exceeds %d bytes", maxJSONBodyBytes))
	default:
		writeError(w, http.StatusBadRequest, invalidCode, "body must be one valid JSON object: "+err.Error())
	}
	return false
}

// pathUUID reads the {name} path segment as a UUID, or refuses it with 400 code: an id that is not
// a UUID names nothing, and must never reach a uuid column as a Postgres type error.
func pathUUID(w http.ResponseWriter, r *http.Request, name, code, what string) (string, bool) {
	id := r.PathValue(name)
	if _, err := uuid.Parse(id); err != nil {
		writeError(w, http.StatusBadRequest, code, what+" ids are UUIDs")
		return "", false
	}
	return id, true
}

// pathRecordID reads the {name} path segment as a credential-request record id, or refuses it
// with 400 code: record ids are lowercase-hex sha256 hashes (record.ValidID), so pathUUID's check
// would wrongly reject every valid one.
func pathRecordID(w http.ResponseWriter, r *http.Request, name, code string) (string, bool) {
	id := r.PathValue(name)
	if !record.ValidID(id) {
		writeError(w, http.StatusBadRequest, code, "record ids are lowercase-hex sha256 hashes")
		return "", false
	}
	return id, true
}

// requireApprover refuses an approver login that canonicalizes to nothing with 400
// APPROVER_REQUIRED: every UI route names the human it acts for, whether a decision's or a
// revoke's approver field or a list's ?approver= query. A login spelled as a group
// (record.GroupOf) is no human either, and is refused 400 APPROVER_IS_GROUP: a group's records and
// grants are listed and revoked by naming a member, whom the group reader admits, never by naming
// the group.
func requireApprover(w http.ResponseWriter, login string) bool {
	canonical := record.CanonicalLogin(login)
	if canonical == "" {
		writeError(w, http.StatusBadRequest, "APPROVER_REQUIRED", "approver is required")
		return false
	}
	if _, group := record.GroupOf(canonical); group {
		writeError(w, http.StatusBadRequest, "APPROVER_IS_GROUP", "approver names a person, not a group")
		return false
	}
	return true
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"code": code, "error": msg})
}

// pageRefusal is the body of a refusal that names the approval page where a person decides the
// record instead, beside the code and error every refusal carries. On a broker with
// BROKER_SIGNIN=off, which serves no page, it names none and says why.
type pageRefusal struct {
	// The refusal's code.
	Code string `json:"code"`
	// What was refused, naming the page, or, on a broker with BROKER_SIGNIN=off, saying that it
	// serves none.
	Error string `json:"error"`
	// The record's page on the broker's own approval page, <BROKER_PUBLIC_URL>/approve/<record>;
	// absent on a broker with BROKER_SIGNIN=off, where that page is a 404.
	ApproveURL string `json:"approve_url,omitempty"`
}

// writePageRefusal is writeError for a refusal naming the record's approval page, approveURL,
// which its body carries as approve_url (pageRefusal) for a caller to link; an empty approveURL,
// a broker that serves no page, leaves approve_url out.
func writePageRefusal(w http.ResponseWriter, status int, code, msg, approveURL string) {
	writeJSON(w, status, pageRefusal{Code: code, Error: msg, ApproveURL: approveURL})
}

// approveURL is recordID's page on the broker's own approval page (GET /approve/{record}), on the
// public URL the broker resolved at boot: the one place a person signed in to the broker decides
// a secret request, which every answer naming a pending one links. A broker with
// BROKER_SIGNIN=off builds no page (Deps.Approval nil), where that path is a 404, so it answers
// "" and every answer leaves approve_url out.
func (s *server) approveURL(recordID string) string {
	if s.deps.Approval == nil {
		return ""
	}
	return s.deps.PublicURL + "/approve/" + recordID
}

// pendingApproveURL is approveURL for a request's record while the request waits on a person, and
// "" for a request granted or denied at once (no record), once it is no longer pending, and while
// the model judge holds it (requests.Request.JudgeDeciding), since no person decides it then.
func (s *server) pendingApproveURL(req requests.Request) string {
	if req.State != "pending" || req.RecordID == nil || req.JudgeDeciding {
		return ""
	}
	return s.approveURL(*req.RecordID)
}

// writeInternal logs a failed operation with its error and answers 500 INTERNAL naming the
// operation. Errors on these paths carry no secret values; the log line is the only place the
// cause of a 500 is recorded.
func writeInternal(w http.ResponseWriter, op string, err error) {
	slog.Error("broker: "+op+" failed", "error", err)
	writeError(w, http.StatusInternalServerError, "INTERNAL", op+" failed")
}

// writeUnavailable logs a dependency that could not answer (logUnavailable) and answers 503 with
// code naming it (answerUnavailable).
func writeUnavailable(w http.ResponseWriter, code, op string, err error) {
	logUnavailable(op, err)
	answerUnavailable(w, code, op)
}

// logUnavailable writes the ERROR line of a dependency op could not reach: "broker: <op> failed",
// with err and any attrs after it.
func logUnavailable(op string, err error, attrs ...any) {
	slog.Error("broker: "+op+" failed", append([]any{"error", err}, attrs...)...)
}

// answerUnavailable answers 503 with code naming the dependency op could not reach, and writes no
// line.
func answerUnavailable(w http.ResponseWriter, code, op string) {
	writeError(w, http.StatusServiceUnavailable, code, op+" failed: a dependency the broker needs is unavailable")
}

// refuseIssuerUnavailable answers a token check that reached no verdict because the discovery
// document or the key set of the token's issuer could not be read (oidc.ErrIssuerUnavailable):
// 503 ISSUER_UNAVAILABLE, with the ERROR line every 503 writes and Retry-After
// (noteIssuerUnavailable). It is no refusal of the token, which may be sound: the caller sends it
// again once the wait has passed. op names the check in that line.
func refuseIssuerUnavailable(w http.ResponseWriter, op string, err error) {
	noteIssuerUnavailable(w, op, err)
	writeError(w, http.StatusServiceUnavailable, "ISSUER_UNAVAILABLE",
		"the broker could not check the token, because its issuer's discovery document or key set could not be read: send it again after Retry-After")
}

// noteIssuerUnavailable is the part of an answer to err, a token check that reached no verdict
// because the issuer's discovery document or key set could not be read, that every route writes
// before its own body (refuseIssuerUnavailable's, the NATS writer hold's): the ERROR line of op
// (logUnavailable), and Retry-After, the key set's FailureSpacing that err carries or
// oidc.DefaultKeysFailureSpacing for one that carries none (oidc.RetryAfterOrDefault), in whole
// seconds rounded up and at least 1 (ratelimit.RetryAfterSeconds). The set reads the issuer again
// no sooner than that, so a caller asking sooner is answered the same failure.
func noteIssuerUnavailable(w http.ResponseWriter, op string, err error) {
	logUnavailable(op, err)
	w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(oidc.RetryAfterOrDefault(err))))
}

// writeMemberKindUncheckable answers a refusal the broker made because it could not learn whether
// Dispatch calls a person a restricted member (*projectaccess.MemberKindUncheckable), and reports
// whether err was one: 503 MEMBER_KIND_UNCHECKABLE naming the person and why in fixed words, with
// the failure itself, which can name Dispatch's address, in the log alone. what is the thing
// refused, as the log line names it. The line is ERROR when Dispatch could not be asked. A read
// that failed because its caller gave up (MemberKindUncheckable.CallerEnded), which says nothing
// of Dispatch, writes no line and is counted as an answer the caller cancelled
// (answer.Recorder.NoteCallerEnded), as every route counts a caller that hung up. The code is
// projectaccess.UncheckableCode, spelled out here because the broker's generated HTTP reference
// (cmd/cipher-refgen) reads each refusal's code from a literal;
// TestAnUncheckableMemberKindIsAnsweredUnderItsOneCode holds the two to one spelling.
func writeMemberKindUncheckable(w http.ResponseWriter, what string, err error) bool {
	var uncheckable *projectaccess.MemberKindUncheckable
	if !errors.As(err, &uncheckable) {
		return false
	}
	if uncheckable.CallerEnded() {
		answer.FromWriter(w).NoteCallerEnded()
	} else {
		slog.Error("broker: whether Dispatch calls a person a restricted member cannot be read, so "+what+" is refused",
			"person", uncheckable.Person, "error", uncheckable.Err)
	}
	writeError(w, http.StatusServiceUnavailable, "MEMBER_KIND_UNCHECKABLE", uncheckable.Error())
	return true
}

// writeJSON answers status with v, which is one of this package's named response types: the
// broker's generated HTTP reference (cmd/cipher-refgen) documents each route's answer
// from that type's fields and refuses a value it cannot name. It returns the encoder's error.
func writeJSON(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(v)
}

// stateResponse is what a denial, a cancel or a revoke answers: wire.StateResponse itself, named
// here because the broker's generated HTTP reference documents a route's answer from a type this
// package declares, as introspectionResponse names oauthwire.Introspection
// (handlers_introspect.go).
type stateResponse = wire.StateResponse

// ErrLoginRefused is what Deps.LoginReady returns where the NATS hub refuses this release's auth service.
var ErrLoginRefused = errors.New("the NATS hub refuses each login level this broker's auth service offers, or its key")

// healthResponse is GET /healthz's answer while the broker is not draining, its proxy holds an
// intermediate, it can reach Postgres, the committed policy head is one it can reach and its NATS
// auth service has had its hub's answer. No refusal has a type of its own: each is the ordinary
// broker error object writeError writes, so this stays the route's one named response type.
type healthResponse struct {
	// "ok".
	Status string `json:"status"`
}

func (s *server) healthz(w http.ResponseWriter, r *http.Request) {
	if s.deps.Draining != nil && s.deps.Draining() {
		writeError(w, http.StatusServiceUnavailable, "SHUTTING_DOWN", "the broker is shutting down and is no longer taking new traffic")
		return
	}
	if s.deps.ProxyReady != nil {
		if err := s.deps.ProxyReady(); err != nil {
			writeError(w, http.StatusServiceUnavailable, "NO_INTERMEDIATE", err.Error())
			return
		}
	}
	if err := s.deps.pingDatabase(r.Context()); err != nil {
		if s.pingLogsItself {
			answerUnavailable(w, "DATABASE_UNAVAILABLE", "ping Postgres")
			return
		}
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "ping Postgres", err)
		return
	}
	if s.deps.PolicyReady != nil {
		if err := s.deps.PolicyReady(); err != nil {
			writeError(w, http.StatusServiceUnavailable, "POLICY_STALE", err.Error())
			return
		}
	}
	if s.deps.LoginReady != nil {
		switch err := s.deps.LoginReady(); {
		case errors.Is(err, ErrLoginRefused):
			writeError(w, http.StatusServiceUnavailable, "LOGIN_LEVEL_REFUSED", err.Error())
			return
		case err != nil:
			writeError(w, http.StatusServiceUnavailable, "LOGIN_LEVEL_PENDING", err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, healthResponse{Status: "ok"})
}

// healthCacheFor is how long the edge's GET /healthz answers from one Postgres ping: the load
// balancer's health check asks every few seconds, so a second is fresh enough for it, and a caller
// on the internet who asks at any rate costs the database at most one ping a second per pod.
const healthCacheFor = time.Second

// healthPingTimeout bounds one ping of the edge's health cache (cachedPing): a database that
// answers no ping in two seconds is one the load balancer should take the pod out for, and the
// caller that runs the ping waits no longer than that after its own request ends.
const healthPingTimeout = 2 * time.Second

// cachedPing is a Postgres ping whose result is kept for healthCacheFor: the edge's
// Deps.DatabasePing (RegisterEdge). At most one ping runs at a time, on a context of its own
// (context.WithoutCancel of the caller's, with timeout), so a caller that leaves mid-ping neither
// cancels it, which in pgx closes the pool's connection, nor keeps its result from the next
// caller. Its result is kept and, when it failed, logged with one ERROR line naming port
// (answer.PortEdge), whoever waited for it: a failing or hung database writes one line a ping, at
// most one per healthCacheFor plus timeout per pod, whatever the number of callers. A caller that
// asks while a ping runs waits for it, and leaves as soon as its own request ends.
type cachedPing struct {
	ping func(context.Context) error
	now  func() time.Time
	// port is the value of the port field the line of a failed ping names (answer.PortEdge).
	port string
	// timeout bounds one ping; zero means healthPingTimeout.
	timeout time.Duration
	timers  clock.Timeouts

	mu  sync.Mutex
	at  time.Time
	err error
	// running is closed when the ping that runs now ends; nil while none runs.
	running chan struct{}
}

// result is the last ping's result while it is under healthCacheFor old, and otherwise the result
// of a ping it runs (run) or waits for. A waiter whose request ends first answers its own
// context's error; the ping goes on, and its result is kept for the next caller.
func (c *cachedPing) result(ctx context.Context) error {
	for {
		c.mu.Lock()
		if now := c.now(); !c.at.IsZero() && now.Sub(c.at) < healthCacheFor {
			err := c.err
			c.mu.Unlock()
			return err
		}
		if wait := c.running; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		done := make(chan struct{})
		c.running = done
		c.mu.Unlock()
		return c.run(ctx, done)
	}
}

// run is the one ping running now, which result started: on context.WithoutCancel(ctx) with the
// ping's own timeout, its result kept and, when it failed, logged. It clears running and closes
// done in a defer, so a ping that panics leaves the next caller to ping again rather than wait on
// a ping that will never end.
func (c *cachedPing) run(ctx context.Context, done chan struct{}) error {
	defer func() {
		c.mu.Lock()
		c.running = nil
		c.mu.Unlock()
		close(done)
	}()
	timeout := c.timeout
	if timeout == 0 {
		timeout = healthPingTimeout
	}
	timers := c.timers
	if timers == nil {
		timers = clock.Real()
	}
	pingCtx, cancel := timers.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	err := c.ping(pingCtx)
	c.mu.Lock()
	c.at, c.err = c.now(), err
	c.mu.Unlock()
	if err != nil {
		logUnavailable("ping Postgres", err, "port", c.port)
	}
	return err
}

// signInStatusResponse is GET /signin/status's answer, the broker's one signin_status row as it
// stands. Every field is null for a fact that has never happened, so a reader never has to tell
// a zero time from a real one, and no field holds free text: the two words that are not times
// come from closed sets Postgres itself holds the broker to.
type signInStatusResponse struct {
	// What the last check of the broker's client at its sign-in provider found: "ready" (the
	// provider accepted the client), "client_rejected" (it refused it, so nobody can sign in)
	// or "issuer_unreachable" (it could not be asked or gave no verdict, which says nothing about
	// the client).
	ClientCheck *string `json:"client_check"`
	// When that check was taken (RFC 3339).
	ClientCheckedAt *time.Time `json:"client_checked_at"`
	// When a sign-in last completed.
	LastSignInAt *time.Time `json:"last_sign_in_at"`
	// When a sign-in last failed at the token exchange or at the ID-token check.
	LastFailedSignInAt *time.Time `json:"last_failed_sign_in_at"`
	// Why that sign-in failed, one of invalid_client, unauthorized_client,
	// redirect_uri_mismatch, invalid_grant, issuer_unreachable, bad_issuer, bad_audience,
	// bad_signature, bad_nonce, not_in_domain and email_not_verified.
	LastFailedSignInReason *string `json:"last_failed_sign_in_reason"`
	// When a decision was last made on the approval page.
	LastDecisionAt *time.Time `json:"last_decision_at"`
}

// signInStatus answers the broker's sign-in status to any caller. It is read from Postgres on
// every call rather than from this process's memory, so every replica and every restart answers
// the same thing. It spends its source address's bucket first, the one the approval page's
// routes share with the bearer routes other than introspection and a session's path
// (accountAddressAllows, DefaultAccountLimit), so no caller drives this read unmetered. The route takes no credential,
// so nothing else bounds it. Being JSON and public, it refuses in JSON, but names the address
// rather than the ServiceAccount token refuseAccountAddress names: this caller sent none.
func (s *server) signInStatus(w http.ResponseWriter, r *http.Request) {
	if !s.accountAddressAllows(r) {
		refuseWithRetryAfter(w, s.accountLimiter.Every(), "too many requests from this address; try again later")
		return
	}
	status, err := s.deps.Enroll.Store.SignInStatus(r.Context())
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "read the sign-in status", err)
		return
	}
	writeJSON(w, http.StatusOK, signInStatusResponse{
		ClientCheck:            status.ClientCheckState,
		ClientCheckedAt:        status.ClientCheckedAt,
		LastSignInAt:           status.LastSignInAt,
		LastFailedSignInAt:     status.LastFailedSignInAt,
		LastFailedSignInReason: status.LastFailedSignInReason,
		LastDecisionAt:         status.LastDecisionAt,
	})
}

// approvalStylesheet serves the approval page's stylesheet (approval.ServeStylesheet) with no
// credential, since every page it dresses is read before anyone has signed in.
func (s *server) approvalStylesheet(w http.ResponseWriter, r *http.Request) {
	approval.ServeStylesheet(w, r)
}

// strPtr is nil for "" and &s otherwise, for an optional wire field that is null rather than "".
func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
