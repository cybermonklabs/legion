// Command broker is the secrets broker: it enrolls agent sessions and pods, decides their secret
// requests by policy or, for a request that needs a person, on its own approval page, where the
// approver signs in to the broker itself (BROKER_SIGNIN_*), over a signed credential-request
// record, and releases granted values. Its HTTP API is documented at
// https://cybermonklabs.github.io/legion/broker/reference/api/. The broker opens no Dispatch ask
// and issues nothing in Dispatch: Dispatch's server lists pending requests and links each to the
// broker's page, and relays a machine login's decision with its typed code.
// The model judge and assignee lookup read Dispatch with a broker-issued token. The project
// access and repository readers use their own projected service-account tokens.
package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/approval"
	"github.com/sjawhar/envoy/internal/cipher/awssdk"
	"github.com/sjawhar/envoy/internal/cipher/brokerstop"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/kmssign"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipher/logmask"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/reread"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/wake"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/natsgrant"
)

// buildCommit is the legion commit this binary was built from. The image build stamps it
// (packages/envoy/docker/Dockerfile passes its LEGION_COMMIT build argument through -ldflags -X,
// and refuses anything but a full commit sha), as it stamps cmd/dispatch's.
var buildCommit string

// buildRelease is the build the broker's Dispatch reads name themselves by (judge.Dispatch,
// projectaccess.Client's and projectrepos.Client's Commit): the stamped buildCommit, else the
// vcs.revision Go records in a build from a checkout (scripts/dev-broker.sh builds with no
// -ldflags), else empty, which a reader names `(devel)`. The Envoy image is released as a
// build of one commit, and its version is decided after the image is built, so the commit is the
// release the broker can name.
func buildRelease() string {
	if buildCommit != "" {
		return buildCommit
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return ""
}

// machineLoginPendingTTL bounds how long a typed-code machine login waits for a human to decide
// it before the Sweeper expires it. Not a BROKER_* config knob (the shared broker contract's
// Configuration deltas name none for it): 15 minutes comfortably covers the "look at the
// terminal, type the code" UX the confirmation-code flow is built around.
const machineLoginPendingTTL = 15 * time.Minute

// agentSecretPendingTTL bounds how long an agent_secret request waits for approval before the
// Sweeper expires it. Unchanged from the pre-v9 poller's own hardcoded value.
const agentSecretPendingTTL = 12 * time.Hour

// policyRefresh is how often the broker rereads the namespace: every agent secret's owner and tier
// tags, its key, and whether it has a current value.
const policyRefresh = 5 * time.Minute

// rereadListenWait bounds how long the bind waits for the reread listener's first successful
// LISTEN. What it waits on is pglisten.Listener's OnConnected, which runs only once the LISTEN
// statement itself has returned, so while this waits the pod either becomes one the fan-out can
// reach or the bound runs out: a pod whose dial or whose LISTEN failed waits the whole of it,
// logs one warning and serves anyway, which is the other half of what the bound is for - it is
// what keeps a database that takes the connection and then says nothing from holding the boot.
//
// Five seconds is insurance, not a figure a boot spends: in twenty measured boots the LISTEN was
// in place before the wait was reached at all. What a boot that did reach it loses is the
// notifications sent in that window, which costs that one pod its own five-minute reload
// (policyRefresh) and nothing else.
const rereadListenWait = 5 * time.Second

// oauthSecretTimeout bounds oauthstore.Store.Secret, one of the boot calls that run after the
// bind: a select of the issuer ring's signer (the one-row oauth_issuer_generation joined to its
// key in oauth_issuer_keys), and on a fresh database, whose ring has no signer yet, an insert ...
// on conflict do nothing into the one-row oauth_provider_secret, whose trigger writes the ring's
// first key and generation (migration 0071), and the same select again. It needs a bound of its
// own because it runs on serving, which no signal cancels - a pod the load balancer may already
// be sending requests to has to drain rather than die mid-request - and a hang there is a pod
// holding a bound listening socket with no srv.Serve behind it until the kubelet's SIGKILL at the
// end of the grace period. Ten seconds is far above any contention those statements, each on a
// table of a row or a few, ever meet, and far below the 60-second shutdownTimeout the grace period
// already has to cover, so it can only fire on a database that has stopped answering.
//
// The measured headroom covers two statements:
// insert ... on conflict do nothing and a select on oauth_provider_secret. Two sessions running
// those two statements at the same moment against a fresh database - the contention a cold
// two-pod boot makes on oauth_provider_secret, where both pods insert the row and one of them
// loses - take 2.7-6.3 ms for the session that waits and 0.8-1.5 ms for the one that does not,
// over five runs: three orders of magnitude inside this bound. The caveat belongs with the
// figures. They measured only those two statements, not the ring's select or the insert's
// trigger, and with psql against a one-row table of the same shape rather than through the
// broker's own pgx call on the migrated schema, so they are the order of magnitude of the
// contention and not the whole cost of the call. oauth_secret_timeout_test.go measures the call
// itself, and asserts a margin rather than a duration.
const oauthSecretTimeout = 10 * time.Second

// oauthSecretReadTimeout is oauthSecretTimeout in the broker's time unit (config.Config.TimeUnit):
// 10 s where no test sets BROKER_TEST_SECOND, and ten of its units where one does.
func oauthSecretReadTimeout(cfg config.Config) time.Duration {
	return time.Duration(oauthSecretTimeout/time.Second) * cfg.TimeUnit()
}

// clientCheckInterval is how often the broker asks its sign-in provider whether that provider
// still accepts the broker's own client, after the pass it takes at boot. An hour is what the
// answer is worth: a client is deleted or its secret rotated by a person doing it deliberately,
// and the cost of hearing an hour late is an hour of a status page that is out of date, against
// one token request per pod per hour at the provider.
const clientCheckInterval = time.Hour

func main() {
	setUpLogging(os.Stderr)
	if len(os.Args) > 1 {
		os.Exit(runSubcommand(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
	}
	flag.Parse()

	ctx, stopNotify := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopNotify()
	again := make(chan os.Signal, 2)
	signal.Notify(again, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(again)
	serveStarted := make(chan struct{})
	drainNow := make(chan struct{}, 1)
	go func() {
		if secondSignalFindsServing(again, serveStarted) {
			drainNow <- struct{}{}
			return
		}
		slog.Error("broker: a second signal arrived while the broker was still starting up, so it is stopping without a drain: it had not begun serving when that signal was read")
		os.Exit(1)
	}()

	active, candidate, unusable, err := readGenerations(os.Getenv)
	fatal(err)
	cfg := active.cfg
	fatal(refuseSessionPathSettings(cfg.NATS.SessionPaths))
	giveUp, apiClock := testGiveUp(cfg.TestGiveUp)
	mounted := []policyBundle{active}
	if candidate != nil {
		mounted = append(mounted, *candidate)
	}
	var kindPrefixes []string
	for _, bundle := range mounted {
		for _, k := range bundle.profiles.FileRules().Kinds {
			kindPrefixes = append(kindPrefixes, k.PlaceholderPrefix)
		}
	}
	logmask.AddPrefixes(kindPrefixes)
	authorities, renewAuthorities, err := proxyAuthorities(cfg, mounted...)
	if err != nil && candidate != nil {
		// Mounted files that cannot sign for the candidate make it unusable.
		candidate, unusable = nil, fmt.Errorf("%w: %w", config.ErrCandidate, err)
		authorities, renewAuthorities, err = proxyAuthorities(cfg, active)
	}
	fatal(err)
	airlockTestUpstreamRoots, err := readAirlockTestUpstreamRoots(cfg.AirlockTestUpstreamCAFile)
	fatal(err)
	var airlockProxy atomic.Pointer[proxy.Server]
	var requestMachine atomic.Pointer[requests.Machine]
	dropAirlockName := func(name string) {
		if machine := requestMachine.Load(); machine != nil {
			machine.DropScopeTokens(name)
		}
		if proxy := airlockProxy.Load(); proxy != nil {
			proxy.DropName(name)
		}
	}
	budget := brokerstop.For(time.Duration(cfg.DrainSeconds)*time.Second, cfg.NATS.Enabled())
	slog.Info("broker stop budget", "mark_draining", wholeSeconds(budget.MarkDraining), "callout", wholeSeconds(budget.Callout),
		"drain", wholeSeconds(budget.Drain), "shutdown", wholeSeconds(budget.Shutdown),
		"unregister", wholeSeconds(budget.Unregister), "cleanup", wholeSeconds(budget.Cleanup), "total", wholeSeconds(budget.Total()))
	signIn := "password"
	if cfg.DatabaseIAM {
		signIn = "rds-iam"
	}
	slog.Info("database sign-in", "method", signIn)
	st, err := openStore(ctx, cfg)
	fatal(err)
	fatal(st.Migrate(ctx))
	registry := metrics.New()
	natsMetrics := natscallout.NewMetrics(registry)
	login, err := openLoginDatabase(ctx, cfg, st, natsMetrics)
	fatal(err)
	release := []func(){login.Close}
	closeResources := sync.OnceFunc(func() {
		ctx, cancel := context.WithTimeout(context.Background(), budget.Cleanup)
		defer cancel()
		done := drainBeside(ctx, func(context.Context) error {
			st.Close()
			for _, closeResource := range slices.Backward(release) {
				closeResource()
			}
			return nil
		})
		if err, _ := waitDrained(ctx, done); err != nil {
			slog.Warn("broker: resource cleanup outlasted the stop budget", "error", err)
		}
	})
	defer closeResources()
	pathPool, holdPool, endsPool := login.Pool, login.Pool, login.Pool
	if cfg.NATS.Enabled() {
		pathPool, err = login.OpenPool("the sessions' mail paths", cfg.NATS.PathPoolSize, preparesASignIn(login.Schema))
		fatal(err)
		release = append(release, pathPool.Close)
	}
	if cfg.NATS.Enabled() && cfg.NATS.HoldRead {
		holdPool, err = login.OpenPool("the hold read", cfg.NATS.HoldPoolSize, natshold.Store{Schema: login.Schema}.PrepareRead)
		fatal(err)
		release = append(release, holdPool.Close)
	}
	if cfg.NATS.Enabled() && cfg.NATS.ServerNames != nil {
		endsPool, err = login.OpenPool("the ended pods and accounts", endsPoolSize, ends.Store{Schema: login.Schema}.PrepareIsEnded)
		fatal(err)
		release = append(release, endsPool.Close)
	}
	fatal(login.start(ctx))
	holdFloor := &signedrecord.Floor{}
	// BROKER_SECRETS_PREFIX: the namespace of the agent secrets. Required. With
	// aws-secrets-manager, a Secrets Manager name prefix ending in "/" (for example
	// production/agent-secrets/); with gcp-secret-manager,
	// projects/<project number>/secrets/<secret-id prefix>- (for example
	// projects/000000000000/secrets/agent-secrets-), the project by its number, since Secret
	// Manager answers every resource name with the number. The broker serves every secret under
	// it that carries an owner and a tier tag (Secret Manager: annotation) and is encrypted with
	// the agent-secrets key, and rereads them every five minutes.
	gens, err := openGenerations(ctx, st, active, candidate, unusable)
	fatal(err)
	release = append(release, gens.close)
	renewAuthorities(ctx, gens.served.identity.generation)
	// cfg holds what belongs to the process. What only one generation uses is built from that
	// generation's own configuration (signing, checking), and what an operation decides by is read
	// off the policy set it captured.
	cfg = gens.served.cfg
	cfg.PodOperators = gens.union(func(c config.Config) map[string]string { return c.PodOperators })
	cfg.PodEnrollmentRegistrars = gens.union(func(c config.Config) map[string]string { return c.PodEnrollmentRegistrars })
	signing := gens.using(func(g *generation) bool { return !g.cfg.PolicyConfiguration.SignInOff })
	checking := gens.using(func(g *generation) bool { return g.cfg.ProjectAccessURL != "" })
	judgeCfg, projectsCfg := cfg, cfg
	if signing != nil {
		judgeCfg = signing.cfg
	}
	if checking != nil {
		projectsCfg = checking.cfg
	}
	proxied, upstreams := gens.proxied(), gens.upstreams()
	logApproveCapability(approveCapabilityOf(gens.served.profiles, upstreams))
	if cfg.PolicyConfiguration.SignInOff {
		slog.Info("approval sign-in off", "detail", "BROKER_SIGNIN=off: no approval page is served, and a request a person would approve is denied at once")
	} else {
		slog.Info("approval sign-in on", "issuer", redact.URL(cfg.SignIn.Issuer), "client_id", cfg.SignIn.ClientID, "domain", cfg.SignIn.Domain)
	}
	logUnusableStoredSessions(ctx, st.Pool, login, registry, slog.Default())
	var livePolicy atomic.Pointer[policy.Current]
	liveSet := func() *policy.Set {
		if current := livePolicy.Load(); current != nil {
			return current.Get()
		}
		return nil
	}
	var projectReaders []*projectaccess.Client
	projectClient := gens.projects(liveSet, func(c config.Config, first *projectaccess.Client) *projectaccess.Client {
		client := projectAccessClient(c.ProjectAccessURL, c.ProjectAccessTokenFile, c.ProjectAccessTestFailureTTL)
		client.RequireDeadline = c.HoldRequiresDeadline
		projectReaders = append(projectReaders, client)
		if first != nil {
			client.KeepAs(first)
		} else {
			client.Keep(st, slog.Default(), registry)
		}
		return client
	})
	var projectRepositories api.ProjectRepositoriesReader
	if client := projectRepositoriesClient(cfg.ProjectRepositoriesURL, cfg.ProjectRepositoriesTokenFile); client != nil {
		projectRepositories = client
	}
	groupReader := newGroupReader(cfg, "", &secrets.OwnGoogleCredential{})
	persons := newPersons(cfg, "", &secrets.OwnGoogleCredential{}, groupReader)
	if persons != nil && gens.held != nil {
		persons.Named = gens.named(liveSet)
	}
	retry := secrets.NewRetry(registry)
	kms := newKMS()
	loader := policyLoader(cfg, st, gens.served.opened.Store, gens.served.profiles, registry, groupReader, newGitHubApp(cfg, retry, kms))
	address, err := servingAddress(cfg.PublicURL)
	fatal(err)
	replica := newPolicyReplica(st, address)
	gens.record(&replica.row)
	if cfg.ProcessLockDir != "" {
		lock, err := takeProcessLock(cfg.ProcessLockDir, replica.row.Process)
		if err != nil {
			fatal(fmt.Errorf("broker: BROKER_PROCESS_LOCK_DIR: %w", err))
		}
		replica.hold(lock)
	}
	if persons != nil {
		cfg.Identity = cfg.Identity.WithPersonPods(persons)
	}
	var deferredMachines []string
	if gens.held != nil {
		cfg.Identity, deferredMachines = cfg.Identity.WithMachinesOf(gens.held.cfg.Identity)
	}
	identities, err := identityboot.Open(ctx, cfg.Identity.WithWaitArm(giveUp), issuerKeys(giveUp))
	fatal(err)
	fatal(recordFirstIssuer(ctx, st, identities.Issuers))
	fatal(gens.served.describe(identities.SettingsFields))
	if gens.held != nil {
		if err := gens.held.describe(identities.SettingsFields); err != nil {
			gens.drop(err)
		}
	}
	var candidateLoader policy.Loader
	var prepare func(context.Context, *policy.Current)
	// listAgain is set once the replica can answer (policyReplica.wantsListing).
	var listAgain atomic.Pointer[func(context.Context) bool]
	if gens.held != nil {
		servedGroups, heldGroups := newGroupViews(groupReader)
		candidateLoader = gens.held.loader(loader, heldGroups)
		candidateLoader.ListAgain = func(ctx context.Context) bool {
			wants := listAgain.Load()
			return wants != nil && (*wants)(ctx)
		}
		loader.Groups = servedGroups
		prepare = func(serving context.Context, current *policy.Current) {
			if gens.held.identity.of(current.Get().Head) {
				return
			}
			loader := candidateLoader
			if gens.held.besideServed {
				loader.Beside = current
			}
			prepareCandidate(serving, func(wait time.Duration) error {
				return holdCandidate(serving, current, loader, replica.Withdraw, wait)
			}, policy.PrepareEvery)
			followHead(serving, current, groupReader)
		}
	}
	loader.Activation = replica
	pod := identities.Pods
	edgeListeners := cfg.NATS.EdgeListeners()

	airlockTLS, err := airlockTLSBind(cfg, proxied)
	fatal(err)

	gradeGeneration := gens.served
	senderID := uuid.NewString()
	started, err := boot(ctx, brokerBoot{
		LoadPolicy: func(serving context.Context) (*policy.Current, error) {
			first := func() (*policy.Current, error) {
				return loadFirstPolicy(serving, loader, groupReader, registry, firstGroupReadsWait, brokerPrivateSecrets(&gradeGeneration.cfg)...)
			}
			if gens.held == nil {
				return first()
			}
			return loadChosen(first, gens.held.identity, func() (policyrev.Head, error) { return st.PolicyIdentity(serving) }, func() (*policy.Current, error) {
				gradeGeneration = gens.held
				activated := candidateLoader
				activated.Activation = replica
				return loadPolicy(serving, activated, groupReader, registry, firstGroupReadsWait, brokerPrivateSecrets(&gradeGeneration.cfg)...)
			})
		},
		StartListener: func(serving context.Context, current *policy.Current, onConnected func()) {
			go (&reread.Listener{
				Sender:      senderID,
				Dial:        st.Listener,
				OnConnected: onConnected,
				Refresh:     peerReread(current, dropAirlockName),
			}).Run(serving)
		},
		Listen:           listenTCP(cfg.ListenAddr),
		ListenAirlock:    airlockListen(cfg, proxied),
		ListenAirlockTLS: airlockTLS,
		ListenEdge:       edgeListen(cfg),
		ListenMetrics:    listenTCP(cfg.MetricsListenAddr),
		ListenWait:       rereadListenWait,
		Catchup:          func(serving context.Context, current *policy.Current) error { return current.Refresh(serving) },
		Prepare:          prepare,
		Log:              slog.Default(),
	})
	fatal(err)
	if started.Serving == nil {
		return
	}
	serving, current, listener := started.Serving, started.Policy, started.Listener
	livePolicy.Store(current)
	if publicURLPortZero(cfg.PublicURL) {
		cfg.PublicURL = "http://" + listener.Addr().String()
	}
	if gens.served.backend.Development() && started.AirlockListener != nil {
		if u, parseErr := url.Parse(cfg.AirlockProxyURL); parseErr == nil && u.Port() == "0" {
			cfg.AirlockProxyURL = "http://" + started.AirlockListener.Addr().String()
		}
	}
	slog.Info("broker listening", "addr", listener.Addr().String())
	if started.AirlockListener != nil {
		slog.Info("airlock proxy listening", "addr", started.AirlockListener.Addr().String())
	}
	if started.AirlockTLSListener != nil {
		slog.Info("airlock TLS proxy listening", "addr", started.AirlockTLSListener.Addr().String())
	}
	if started.EdgeListener != nil {
		logEdgeListening(started.EdgeListener.Addr().String(), &cfg)
	}
	slog.Info("broker metrics listening", "addr", started.MetricsListener.Addr().String())

	lease := time.Duration(cfg.LeaseSeconds) * cfg.TimeUnit()
	exchangePolicy := identities.Registry.Policy()
	enr, err := enroll.New(&enroll.Service{
		Store: st, Lease: lease, Carry: time.Duration(cfg.SessionCarrySeconds) * time.Second, Skew: time.Duration(cfg.ProofSkewSeconds) * time.Second, Pod: pod, Issuers: identities.Issuers,
		Live: current, PodEnrollmentRegistrars: cfg.PodEnrollmentRegistrars,
		Subjects: identities.Registry, Policy: exchangePolicy, PodOperators: cfg.PodOperators, Persons: persons,
	}, requests.PendingEnder{})
	fatal(err)
	enr.Chain = enroll.NewChainVerifier(st, cfg.PublicURL, time.Duration(cfg.ProofSkewSeconds)*time.Second)
	enr.Chain.EdgeAudience = cfg.EdgeURL
	mux := http.NewServeMux()
	dispatch, err := judgeDispatch(judgeCfg.JudgeDispatchSettings, cfg.PublicURL, localJudgeExchange{handler: mux}, apiClock)
	fatal(err)
	reqMachine := newRequestMachine(cfg, st, current, enr.Replay, authorities.ReleaseRoots, retry, kms, dispatch.reader, groupReader)
	reqMachine.Exchange, reqMachine.Subjects = exchangePolicy, identities.Registry
	reqMachine.Issuers = identities.Issuers
	reqMachine.Persons = enr
	reqMachine.ScopeTokenReleases = requests.NewScopeTokenReleases(registry)
	reqMachine.ScopeTokenChecks = requests.NewScopeTokenChecks(registry)
	requestMachine.Store(reqMachine)
	wireJudge(ctx, judgeCfg, reqMachine, dispatch.reader)
	credentialLifetime := time.Duration(cfg.LauncherCredentialSeconds) * time.Second
	oauthStore := oauthstore.New(st.Pool)
	oauthStore.Reused = enr.RevokeReusedCredential
	var approving *oauth.ApproveSettings
	servesApprove := func(g *generation) bool {
		_, served := approveCapabilityOf(g.profiles, upstreams)
		return served
	}
	if gens.using(servesApprove) != nil {
		reqMachine.Minted = append(reqMachine.Minted, approveKind(oauthStore, upstreams))
		approving = approveSettings(upstreams, cfg.AirlockProxyURL, authorities.ReleaseRoots)
	}
	enr.Sessions = oauthStore
	secretCtx, cancelSecret := context.WithTimeout(serving, oauthSecretReadTimeout(cfg))
	_, err = oauthStore.Secret(secretCtx)
	cancelSecret()
	fatal(err)
	// Whether a trade ends an unrecorded sign-in is the live policy's to say, since it follows
	// whether that policy checks projects.
	personSignIns := func(ctx context.Context, in oauth.PersonSignIn) (oauth.SignInState, error) {
		return enr.PersonSignIns(endUnrecordedSignIns(enr.ProjectAccess(current.Get())))(ctx, in)
	}
	if gens.held != nil {
		readers := maps.Collect(maps.All(gens.held.cfg.Introspectors))
		for _, account := range deferredMachines {
			delete(readers, identity.Account{Kind: "google", Address: account})
		}
		maps.Copy(readers, cfg.Introspectors)
		cfg.Introspectors = readers
	}
	workspace := cfg.WorkspaceDomains()
	memberUnder := func(access projectaccess.Access) oauth.MemberOf {
		return projectaccess.Members(access, workspace)
	}
	exchangeConfig := oauth.ExchangeConfig{Registry: identities.Registry, MachineCredentials: enr.MachineCredentials(),
		PersonSignIns: personSignIns, Introspectors: cfg.Introspectors, MemberUnder: memberUnder,
		PaneRegistrars: cfg.PaneRegistrars, KeysWaitArm: giveUp, SessionMoveLegacyAccount: cfg.SessionMoveLegacyAccount}
	logIntrospectors(cfg)
	slog.Info("pane-session registrars", "entries", len(cfg.PaneRegistrars))
	wireProjects(projectClient, enr, reqMachine, &exchangeConfig)
	var holdGate *hold.Gate
	if projectClient != nil {
		holdGate = hold.New(hold.Config{Access: projectClient, Log: slog.Default(), Metrics: registry, RequireDeadline: projectsCfg.HoldRequiresDeadline})
		exchangeConfig.Hold = holdGate
	}
	if cfg.ProjectAccessURL != "" {
		slog.Info("project access check", "state", "on", "url", redact.URL(cfg.ProjectAccessURL))
	} else {
		slog.Info("project access check", "state", "off",
			"detail", "BROKER_PROJECT_ACCESS_URL is unset, so a token or a session naming no project is minted and enrolled as before, a restricted member's machine login as its person and held to no one project, a person's trade or session naming one is refused, a secret tagged with a project is refused project-unchecked, and no enrollment or secret request asks what kind of member its person is")
		slog.Info("hold of refused people", "state", "off", "reason", "BROKER_PROJECT_ACCESS_URL is not set")
	}
	logPodRegistrars(cfg, identities)
	paired := make([][2]string, len(cfg.SessionAccountPairs))
	for i, pair := range cfg.SessionAccountPairs {
		paired[i] = [2]string{identities.Registry.PodPrincipal(pair[0]), identities.Registry.PodPrincipal(pair[1])}
	}
	oauthStore.SetSessionPairs(paired)
	if len(cfg.SessionAccountPairs) == 0 {
		slog.Info("session account pairs", "state", "off",
			"detail", "BROKER_SESSION_ACCOUNT_PAIRS is unset, so an account is refused a session name another account holds")
	} else {
		written := make([]string, len(cfg.SessionAccountPairs))
		for i, pair := range cfg.SessionAccountPairs {
			written[i] = pair[0] + "=" + pair[1]
		}
		slog.Info("session account pairs", "state", "on", "pairs", strings.Join(written, " "))
	}
	oauthStore.SetSessionHandovers(cfg.SessionHandovers)
	if len(cfg.SessionHandovers) == 0 {
		slog.Info("session handovers", "state", "off",
			"detail", "BROKER_SESSION_HANDOVERS declares no handover. Fixed-name and account-pair rules are unchanged")
	} else {
		sessions := make([]string, len(cfg.SessionHandovers))
		for i, handover := range cfg.SessionHandovers {
			sessions[i] = handover.Session
		}
		slog.Info("session handovers", "state", "on", "sessions", strings.Join(sessions, " "))
	}
	introspectionNow, err := introspectionClock(cfg)
	fatal(err)
	paths := newSessionPaths(pathPool, login.Schema, cfg.NATS.SessionPaths, cfg.NATS.ServerNames != nil, natsMetrics)
	paths.store.PoolReadsByKey = pathPool != login.Pool
	paths.log()
	watchPathPool(registry, pathPool, login.Pool)
	provider, err := oauth.New(oauth.Config{
		DeviceLifetime:  machineLoginPendingTTL,
		AccessLifetime:  time.Duration(cfg.AccessTokenSeconds) * time.Second,
		RefreshLifetime: credentialLifetime, VerificationURL: cfg.MachineLoginURL,
		ProofSkew:        time.Duration(cfg.ProofSkewSeconds) * time.Second,
		Exchange:         exchangeConfig,
		Airlock:          resultAirlock(cfg, gens, upstreams, authorities.ReleaseRoots),
		Approve:          approving,
		DispatchSignIn:   cfg.DispatchSignIn,
		IntrospectionNow: introspectionNow,
		Paths:            paths.inTokens(),
		Policy:           current,
	}, oauthStore)
	fatal(err)
	if provider.DeviceGrant() {
		slog.Info("machine login device grant", "state", "on", "verification_uri", redact.URL(cfg.MachineLoginURL))
	} else {
		slog.Info("machine login device grant", "state", "off", "detail", "BROKER_MACHINE_LOGIN_URL is unset, so no person types a code and POST /v1/oauth/device_authorization is not served")
	}
	if provider.ServesDispatchSignIn() {
		slog.Info("Dispatch sign-in", "state", "on", "detail", "BROKER_DISPATCH_SIGNIN=on: a device login may name the scope dispatch, and its metadata's scopes_supported names it")
	} else {
		slog.Info("Dispatch sign-in", "state", "off", "detail", "BROKER_DISPATCH_SIGNIN is off: every step of a Dispatch sign-in, its device request, approval, refresh and trade, is refused DISPATCH_SIGNIN_OFF")
	}
	mach, err := machine.New(machine.Service{
		Store: st, Enroll: enr, Policy: current,
		Audience: cfg.PublicURL, EdgeAudience: cfg.EdgeURL, Skew: time.Duration(cfg.ProofSkewSeconds) * time.Second,
		PendingTTL: machineLoginPendingTTL, CredentialLifetime: credentialLifetime,
		OAuth: provider, Replay: enr.Replay,
		ApprovalsWithoutGeneration: machine.NewApprovalsWithoutGeneration(registry),
	}, requests.RecordWriter{})
	fatal(err)
	var page *approval.Page
	if signing != nil {
		page, err = approval.New(approval.Config{
			SignIn: signing.cfg.SignIn, PublicURL: cfg.PublicURL, MachineLoginURL: cfg.MachineLoginURL,
			Store: st, Machine: reqMachine, Hold: holdGate, WaitArm: giveUp,
		})
		fatal(err)
	}

	sweeper := newBrokerSweeper(cfg, enr, reqMachine, mach, oauthStore)
	if page != nil {
		go runClientChecks(ctx, signing.cfg.SignIn, giveUp, st)
	}

	rereadRate := api.NewRereadRate(gens.served.backend.RereadBudget(), slog.Default())
	var draining atomic.Bool
	notify := reread.Notifier(st.Pool, senderID)
	detached := &api.Detached{}
	natsTokens := natscallout.PlatformTokens{Verifiers: identities.Registry.Callers(identity.UseNATS)}
	completions := answer.PolicyCompletions{Process: replica.row.Process, Pod: replica.row.Pod,
		Head: func() policyrev.Head { return current.Get().Head }, Numbers: new(atomic.Int64)}
	deps := api.Deps{PublicURL: cfg.PublicURL, RereadRate: rereadRate, Detached: detached, Clock: apiClock, Groups: followGroupSet(serving, st, registry),
		APIAccounts: cfg.APIAccounts, Callers: identities.Registry.Callers(identity.UseAPI),
		PodRegistrars: cfg.PodRegistrars, PodRegistrationTokens: identities.PodRegistration,
		EdgeListeners: edgeListeners, ProjectRepositories: projectRepositories,
		AppOperations: newAppOperations(serving, cfg, current, newGitHubApp(cfg, retry, kms), slog.Default()),
		Enroll:        enr, Machine: reqMachine, MachineLogin: mach,
		OAuth: provider, DeviceLogin: mach.LoginDevice, TokenHooks: mach.TokenHooks(),
		Proof:  &proof.Verifier{Skew: time.Duration(cfg.ProofSkewSeconds) * time.Second, Lookup: enr.Lookup, LookupLauncher: enr.AuthenticateLauncher, Replay: enr.Replay},
		Policy: current, StoreOf: func(set *policy.Set) api.StoreSettings { return gens.of(set).settings },
		PersonContainers:   personContainers(cfg),
		TrustedProxyHeader: cfg.TrustedProxyHeader,
		Approval:           page,
		Hold:               holdGate,
		Draining:           draining.Load,
		PolicyCompletions:  completions,
		NotifyReread: func(ctx context.Context, name string, moved []string) {
			for _, affected := range moved {
				dropAirlockName(affected)
			}
			if err := notify(ctx, name); err != nil {
				slog.Warn("broker: the other pods were not told to reread a secret", "secret", name, "error", err)
			}
		},
		NATSHold:     holdRoutes(cfg, login, cfg.NATS.Services, natsTokens, identities.Registry.Callers(identity.UseAPI), holdFloor),
		NATSEnds:     endRoutes(cfg.NATS, cfg.Identity, login),
		SessionPaths: paths.routes(cfg, natsTokens),
	}
	gradeCfg := gradeGeneration.cfg
	deps.OrdinaryGrades = newOrdinaryGradeService(gradeCfg.OrdinaryGrades, st, gradeGeneration.opened.Store, gradeCfg.Secrets.Prefix(),
		newGitHubApp(gradeCfg, retry, kms), &http.Client{Timeout: ordinaryGradeProviderTimeout})
	if authorities != nil {
		deps.ProxyReady = func() error { return authorities.Ready(current.Get().Head.ProfileGeneration) }
	}
	deps.PolicyReady = replica.Ready
	callout := &natsSets{}
	if cfg.NATS.Enabled() {
		deps.LoginReady = callout.loginReady
	}
	api.Register(mux, deps)
	answers := answer.NewAnswers(registry)
	srv := &http.Server{
		Handler:           withRequestDeadline(answer.Middleware(replica.admitting(mux), answers), requestDeadline),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       2 * time.Minute,
	}
	var proxyServer *proxy.Server
	if started.AirlockListener != nil {
		podKey, err := proof.NewKey()
		fatal(err)
		podThumbprint, err := proof.Thumbprint(&podKey.PublicKey)
		fatal(err)
		slog.Info("broker: the proxy's DPoP key", "thumbprint", podThumbprint)
		reqMachine.MintedTokens, reqMachine.MintedKey = provider, podThumbprint
		reqMachine.Minted = append(reqMachine.Minted, resultKind(oauthStore, upstreams))
		proxyServer = proxy.New(proxy.Options{
			Grants:            reqMachine,
			MayServe:          func() { replica.mayServe() },
			Hold:              holdGate,
			DPoPKey:           podKey,
			CA:                authorities,
			Idle:              time.Duration(cfg.AirlockIdleSeconds) * time.Second,
			Log:               slog.Default(),
			Answers:           answers,
			ValueEntries:      proxy.NewValueEntries(registry),
			CarriedCalls:      proxy.NewCarriedCalls(registry),
			CarriedGrants:     proxy.NewCarriedGrants(registry),
			GitHubCalls:       proxy.NewGitHubCalls(registry),
			PolicyCompletions: completions,
			ClusterRanges:     cfg.AirlockClusterRanges,
			PrivateUpstreams:  proxyDestinations(upstreams),
			Resolve:           airlockTestResolver(cfg.AirlockTestResolve),
			Dial:              proxyTestDial(cfg.ProxyTestDialPorts),
			UpstreamRoots:     airlockTestUpstreamRoots,
			DialAllow:         cfg.AirlockTestDialAllow,
			KeepValues:        cfg.AirlockTestKeepValues,
			NoKind:            cfg.AirlockTestNoKind,
			AzureAuthority:    cfg.AirlockTestAzureAuthority,
			GitHubAPIHost:     cfg.AirlockTestGitHubAPIHost,
		})
		airlockProxy.Store(proxyServer)
	}
	var edgeServer *http.Server
	if started.EdgeListener != nil {
		edgeMux := http.NewServeMux()
		api.RegisterEdge(edgeMux, deps, api.Edge{URL: cfg.EdgeURL, VerificationURL: cfg.EdgeMachineLoginURL, WorkspaceDomains: cfg.WorkspaceDomains()})
		edgeServer = newEdgeServer(replica.admitting(edgeMux), answers, slog.Default(), srv)
	}
	metricsServer := &http.Server{
		Handler:           metricsHandler(registry, callout),
		ReadHeaderTimeout: srv.ReadHeaderTimeout,
		ReadTimeout:       srv.ReadTimeout,
		WriteTimeout:      srv.WriteTimeout,
		IdleTimeout:       srv.IdleTimeout,
	}
	go func() {
		if err := metricsServer.Serve(started.MetricsListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("broker: metrics serve", "error", err)
			stopNotify()
		}
	}()
	wakes, err := openWakes(cfg, st)
	fatal(err)
	var natsAuth *natscallout.Prepared
	var answerNative func()
	var nativeDone <-chan struct{}
	startCut := func() {}
	natsFailure := make(chan error, 1)
	if cfg.NATS.Enabled() {
		slog.Info("NATS auth service", "state", "on", "services", len(cfg.NATS.Services), "edge_listeners", len(edgeListeners), "account", cfg.NATS.Account,
			"clickhouse", cfg.NATS.ClickHouseIssuer != "", "legion_projects", cfg.NATS.Protected.Projects(),
			"listener_machine_ids", cfg.NATS.Protected.ListenerMachineIDs())
		deps := natscallout.Deps{
			DaemonProjects:       identities.Registry.ProjectsForAccount,
			DaemonProjectsAtHead: gens.daemonProjects(current, identities.Registry),

			Introspect: natsIntrospect(provider, natsMetrics), ServiceToken: natsTokens.Verify,
			Paths: paths.atTheHub, NativeGrant: natsgrant.NativeSession, Lists: paths.holdList, Label: login.connectionLabel,
			Log: slog.Default(), Metrics: natsMetrics,
			StreamsOperatorMade: cfg.NATS.StreamsOperatorMade,
			ClickHouseIssuer:    cfg.NATS.ClickHouseIssuer,
			LetsIn:              cfg.NATS.PathsLetIn,
			MayServe:            replica.mayServe,
			Policy:              current,
			Program:             "cipher",
		}
		if cfg.NATS.HoldRead {
			deps.Hold = natscallout.NewHoldView(natshold.ReadTogether(holdPool, login.Schema, cfg.NATS.HoldPoolSize), cfg.NATS.HoldSigningKeys, holdFloor, deps.Metrics)
		}
		if cfg.NATS.ServerNames != nil {
			deps.Ended = ends.Store{Pool: endsPool, Schema: login.Schema}.IsEndedTogether(endsPoolSize - connectionsOfALook)
			cut, err := newConnectionCut(cfg.NATS, login, endsPool, oauthStore, registry)
			fatal(err)
			startCut = sync.OnceFunc(func() { go cut.run(ctx) })
			slog.Info("NATS connection cut", "state", "on", "servers", strings.Join(slices.Concat(cfg.NATS.ServerNames, cfg.NATS.NativeServerNames), ","))
		} else {
			slog.Info("NATS connection cut", "state", "off",
				"detail", "BROKER_NATS_SERVER_NAMES is unset and BROKER_NATS_SERVICES lists no connection-cut entry, so no connection is cut: one whose right has ended stays until its login ends")
		}
		natsAuth, err = natscallout.Prepare(calloutSettings(cfg.NATS), deps)
		fatal(err)
		if cfg.NATS.NativeURLs != nil {
			answerNative = func() {
				callout.answerNewServers(ctx, cfg.NATS, onNewServers(deps), startCut)
			}
		}
	} else {
		slog.Info("NATS auth service", "state", "off", "edge_listeners", len(edgeListeners),
			"detail", "BROKER_NATS_URLS is unset, so the broker answers no hub; GET /v1/project-repositories reads the edge-listener entries of BROKER_NATS_SERVICES")
	}
	closeCallout := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), budget.Callout)
		defer cancel()
		var closeToday, closeNative func(context.Context) error
		if service := callout.today.Load(); service != nil {
			closeToday = service.CloseContext
		}
		if service := callout.native.Load(); service != nil {
			closeNative = service.CloseContext
		} else if nativeDone != nil {
			closeNative = func(ctx context.Context) error {
				<-nativeDone
				if service := callout.native.Load(); service != nil {
					return service.CloseContext(ctx)
				}
				return nil
			}
		}
		today, native := drainBeside(ctx, closeToday), drainBeside(ctx, closeNative)
		todayErr, _ := waitDrained(ctx, today)
		nativeErr, _ := waitDrained(ctx, native)
		if err := errors.Join(todayErr, nativeErr); err != nil {
			slog.Warn("broker: NATS callout cleanup outlasted the stop budget", "error", err)
			return false
		}
		return true
	}
	endServing := func() {
		started.EndServing()
		ctx, cancel := context.WithTimeout(context.Background(), budget.Unregister)
		defer cancel()
		if err := replica.waitEnded(ctx); err != nil {
			slog.Warn("broker: replica retirement outlasted the stop budget", "error", err)
		}
	}
	if wakes.Lane != nil {
		fatal(wakes.Lane.Dial())
	}
	release = append(release, wakes.Close)
	reqMachine.Wakes = wakes
	replica.serving, replica.policy = serving, current
	replica.candidateReady = func() bool {
		return (!cfg.NATS.Enabled() || !callout.holds()) &&
			(authorities == nil || gens.held == nil || authorities.Ready(gens.held.identity.generation) == nil)
	}
	replica.followed = func() { rereadRate.SetBudget(gens.of(current.Get()).backend.RereadBudget()) }
	if cfg.PolicyActivationFile != "" {
		replica.requests = newActivationRequests(cfg.PolicyActivationFile, st, current, replica.adopt)
	}
	wantsListing := replica.wantsListing
	listAgain.Store(&wantsListing)
	if current.Staged() && authorities != nil {
		for authorities.Ready(gens.served.identity.generation) != nil && ctx.Err() == nil {
			pause := time.NewTimer(time.Second)
			select {
			case <-ctx.Done():
				pause.Stop()
			case <-pause.C:
			}
		}
	}
	// From here a stop has a row to take off, so it is the drain's and no longer the watchdog's exit
	// (secondSignalFindsServing).
	close(serveStarted)
	if err := current.Activate(serving, ctx); err != nil {
		replica.answering.Store(!closeCallout())
		endServing()
		if errors.Is(err, policy.ErrActivationStopped) {
			slog.Info("broker: signalled while waiting to activate its profile generation, before it served", "error", err)
			return
		}
		closeResources()
		fatal(err)
	}
	// The hub asks every process that is subscribed. One that has not registered may still be refused, or
	// wait for an activation, so it subscribes only here.
	if natsAuth != nil {
		service, err := natsAuth.Answer()
		if err != nil {
			// The row is written by now, and one that is left behind blocks every later activation.
			endServing()
			closeResources()
			fatal(err)
		}
		callout.today.Store(service)
		if answerNative != nil {
			done := make(chan struct{})
			nativeDone = done
			go func() {
				defer close(done)
				answerNative()
			}()
		}
		go func() {
			level, err := service.Answering(ctx)
			if err != nil {
				if ctx.Err() == nil {
					natsFailure <- err
					stopNotify()
				}
				return
			}
			slog.Info("broker: the NATS auth service is answering", "servers", strings.Join(cfg.NATS.URLs, ","), "services", len(cfg.NATS.Services),
				"login_level", level)
			startCut()
		}()
	}
	// A connection of its own: the reread listener handles one notification at a time, for up to
	// 30 seconds each. It also wakes at each connection, for a notification sent while it had none.
	go (&pglisten.Listener{
		Owner:       "broker",
		Dial:        st.Listener,
		Channels:    []string{store.PolicyActivationChannel},
		OnConnected: replica.wake,
		OnNotify:    func(string, string) { replica.wake() },
	}).Run(serving)
	go sweeper.Run(ctx)
	go paths.sweep(ctx, sweeper.Interval)
	clock := newServingClock(cfg, enr, rereadRate.SetReplicas)
	go clock.Run(serving)
	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("broker: serve", "error", err)
			stopNotify()
		}
	}()
	if projectsCfg.JudgeDispatchCheck != nil {
		go checkJudgeDispatchAtStart(ctx, dispatch, *projectsCfg.JudgeDispatchCheck, projectsCfg.ProjectAccessURL, projectsCfg.ProjectAccessTokenFile)
	}
	go replica.HandOver(ctx, listener.Addr().String())
	if proxyServer != nil {
		serves := []func() error{func() error { return proxyServer.Serve(started.AirlockListener) }}
		if started.AirlockTLSListener != nil {
			serves = append(serves, func() error { return proxyServer.ServeBoundOnly(started.AirlockTLSListener) })
		}
		for _, serve := range serves {
			go func() {
				if err := serve(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					slog.Error("broker: airlock proxy serve", "error", err)
					stopNotify()
				}
			}()
		}
	}
	if edgeServer != nil {
		go func() {
			if err := edgeServer.Serve(started.EdgeListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("broker: edge serve", "error", err)
				stopNotify()
			}
		}()
	}

	<-ctx.Done()
	draining.Store(true)
	mark, cancelMark := context.WithTimeout(context.Background(), budget.MarkDraining)
	replica.Draining(mark)
	cancelMark()
	calloutClosed := closeCallout()
	var airlockShutdown, edgeShutdown func(ctx context.Context) error
	if proxyServer != nil {
		airlockShutdown = proxyServer.Shutdown
	}
	if edgeServer != nil {
		edgeShutdown = edgeServer.Shutdown
	}
	waitKept := func(ctx context.Context) error {
		var err error
		for _, client := range projectReaders {
			err = errors.Join(err, client.AwaitKept(ctx))
		}
		return err
	}
	stop(context.Background(), brokerStop{
		Drain: budget.Drain, DrainNow: drainNow, Draining: draining.Store,
		Shutdown: srv.Shutdown, WaitDetached: detached.Wait, ShutdownAirlock: airlockShutdown, ShutdownEdge: edgeShutdown, ShutdownMetrics: metricsServer.Shutdown,
		WaitKept: waitKept,
		Answered: func(all bool) {
			all = all && calloutClosed
			replica.answering.Store(!all)
			completions.LogEnded(slog.Default(), all)
		},
		EndServing: endServing, CloseStore: closeResources,
		Log: slog.Default(),
	})
	select {
	case err := <-natsFailure:
		fatal(err)
	default:
	}
}

// secondSignalFindsServing takes the first two signals off again and then answers whether
// serveStarted was closed: true when the second signal belongs to the drain, false when it
// belongs to the watchdog's exit. It is the watchdog's whole decision, kept out of main so a test
// drives it with no process to kill.
//
// The order is the point. It takes both signals before it looks at serveStarted, and then looks
// once without waiting. Waiting on serveStarted and the second signal in one select instead would
// be a select over two ready channels whenever a second signal reached a broker already serving,
// and Go picks among ready cases uniformly at random: some of those stops would os.Exit(1) a
// serving broker, skipping the drain and srv.Shutdown and logging that it had served nothing.
// Read this way, serveStarted's state is the only input, and it only ever moves one way, so once
// it is closed every second signal answers drain.
//
// The first signal is the one signal.NotifyContext has already turned into ctx's cancellation;
// again is sent it too, and taking it off here is what leaves the next one to mean "now". Nothing
// else reads again, so no other reader can take either signal first.
//
// What this establishes is the state at the look and not at what the caller does next: found
// open, the exit two statements later runs while main may already have closed serveStarted and gone
// on, so what is true of that exit is that the broker had not begun serving when
// the second signal was read. The ERROR line says that and no more. Nothing orders the two, and
// nothing should: this window is between a function returning and the next two statements, where
// the defect it replaces was a choice between two ready cases measured at 39 of 100 on a signal
// pair the kernel cannot merge - orders of magnitude apart, and the exit is what the operator
// asked for twice. A lock or a second check here would be a fix to a window that does not need
// one.
//
// Either answer stops the process. Found open, the process has recorded no row and srv.Serve has not
// started at the look, since main closes serveStarted before both, so there is nothing to take off
// and no request was ever accepted to drop. Found closed, the drain is the right owner: it ends at
// once on the hand-over, runs srv.Shutdown and takes the process's row off, and where the process
// still waits for its generation, the first signal has already ended that wait. An exit there would
// leave a row that keeps every later activation waiting.
func secondSignalFindsServing(again <-chan os.Signal, serveStarted <-chan struct{}) bool {
	<-again
	<-again
	select {
	case <-serveStarted:
		return true
	default:
		return false
	}
}

// requestDeadline bounds every request's own context, so no handler outlives its caller by more
// than a Dispatch call's worth of time; writeTimeout sits past it so a handler that honours its
// context always gets to write its answer. It is wire's RequestDeadline, the figure a caller can
// count on for how long a request it gave up on may still commit (wire.RequestWriteMargin).
const requestDeadline = wire.RequestDeadline

// writeTimeout is the http.Server's own WriteTimeout: the request deadline plus the fifteen
// seconds a handler that honours its context needs to write the answer it already has
// (wire.RequestWriteMargin). Go resets the write deadline once a request's headers are read, so
// what it bounds is the exchange after the headers and not the whole accepted connection, whose
// header read has its own ReadHeaderTimeout above.
const writeTimeout = requestDeadline + wire.RequestWriteMargin

// shutdownTimeout is how long the broker waits for its in-flight requests once the drain has run
// out, and it is the write timeout rather than a figure of its own because that is the longest
// exchange the server itself allows a request already past its headers: one admitted in the last
// instant of the drain still gets its whole 45-second handler deadline, and WriteTimeout bounds
// the exchange around it at 60 seconds. A connection still sending headers when the drain ends
// is not what this budget is for: Shutdown closes an idle connection at once and treats one that
// has gone five seconds without its headers as idle (net/http closeIdleConns), so the longest it
// waits for a connection that never sends a request is those five seconds. It is only safe to be
// this long because the deployment's terminationGracePeriodSeconds has to cover it — past that
// the kubelet SIGKILLs the process whatever it believes it is still allowed, and the in-flight
// requests this budget exists to finish are dropped anyway. The stop-budget line main logs at
// boot is how a deployment reads the number it has to cover.
const shutdownTimeout = brokerstop.HTTPShutdownTimeout

// wholeSeconds renders a duration as a whole number of seconds ("65s") rather than as
// time.Duration's own "1m5s", because the stop budget's reader is a deployment setting
// terminationGracePeriodSeconds, which is counted in seconds and nothing else. Every duration it
// is given is a whole number of them.
func wholeSeconds(d time.Duration) string { return strconv.Itoa(int(d/time.Second)) + "s" }

// withRequestDeadline hands next the request with deadline on its context. It writes no answer,
// so it sits outside the answer recorder, which wraps the mux itself.
func withRequestDeadline(next http.Handler, deadline time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), deadline)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func fatal(err error) {
	if err != nil {
		slog.Error("broker: fatal", "error", err)
		os.Exit(1)
	}
}

// openStore opens the broker's database as cfg says, signing each new connection in with the
// minter databaseSignIn answers, which for an IAM-form BROKER_DATABASE_URL loads the AWS
// configuration before the database is opened. It migrates nothing: the server migrates after
// this. Database subcommands use the same sign-in and do not migrate.
func openStore(ctx context.Context, cfg config.Config) (*store.Store, error) {
	opts, err := signInOptions(ctx, cfg.DatabaseIAM)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(ctx, cfg.DatabaseURL, opts...)
	if err != nil {
		return nil, fmt.Errorf("open the database: %w", err)
	}
	return st, nil
}

func signInOptions(ctx context.Context, iam bool) ([]store.Option, error) {
	mint, err := databaseSignIn(ctx, iam)
	if err != nil || mint == nil {
		return nil, err
	}
	return []store.Option{store.WithTokenMinter(mint)}, nil
}

func databaseSignIn(ctx context.Context, iam bool) (store.TokenMinter, error) {
	if !iam {
		return nil, nil
	}
	awsCfg, err := awssdk.LoadConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load the AWS configuration: %w", err)
	}
	return rdsAuthTokens(awsCfg)
}

// refusePortZeroPublicURLInProduction refuses a BROKER_PUBLIC_URL whose port is 0
// (publicURLPortZero) unless the store is a development store (the memory store) and so this is
// a local run: port 0 is never
// dialable, so it can only be dev-broker.sh's own "derive my public URL from whatever address I
// actually bind" convention (BROKER_PUBLIC_URL mirrors BROKER_LISTEN_ADDR=127.0.0.1:0). A stray
// ":0" reaching a real deployment, however its zero is written, must fail loudly at boot, never
// silently reinterpret the broker's own public identity as its internal bind address. Extracted
// from main so a test can drive it directly instead of through fatal, which calls os.Exit.
func refusePortZeroPublicURLInProduction(publicURL string, store secretstore.Backend) error {
	if !publicURLPortZero(publicURL) || store.Development() {
		return nil
	}
	return fmt.Errorf("BROKER_PUBLIC_URL %q: port 0 is never dialable in production (BROKER_SECRETS_STORE=%s is no development store); only a local run may use it as dev-broker.sh's derive-from-bind convention", redact.URL(publicURL), store.Name())
}

// refuseHTTPEdgeURLsInProduction refuses a BROKER_EDGE_URL or BROKER_EDGE_MACHINE_LOGIN_URL whose
// scheme is not https unless the store is a development store and so this is a local run, as
// refusePortZeroPublicURLInProduction does. Both are on the path of a person on the internet. Over
// plain http, anyone on the path could rewrite the edge's device authorization, its
// verification_uri and user_code among them, or serve a page of their own where
// BROKER_EDGE_MACHINE_LOGIN_URL sends the person to type the user code while signed in to Dispatch.
// A setting left empty (a broker with no edge) is refused nothing. Extracted from main so a test
// can drive it directly instead of through fatal, which calls os.Exit.
func refuseHTTPEdgeURLsInProduction(edgeURL, machineLoginURL string, store secretstore.Backend) error {
	if store.Development() {
		return nil
	}
	for _, setting := range []struct{ name, value, what string }{
		{"BROKER_EDGE_URL", edgeURL, "the edge answers callers on the internet"},
		{"BROKER_EDGE_MACHINE_LOGIN_URL", machineLoginURL, "the edge sends a person on the internet to this page to type a user code"},
	} {
		if setting.value == "" {
			continue
		}
		if u, err := url.Parse(setting.value); err == nil && strings.EqualFold(u.Scheme, "https") {
			continue
		}
		return fmt.Errorf("%s %q: %s, so it must be https in production (BROKER_SECRETS_STORE=%s is no development store); only a local run may use http", setting.name, redact.URL(setting.value), setting.what, store.Name())
	}
	return nil
}

// publicURLPortZero reports whether publicURL names port 0, its port read as a number the way
// the bind reads BROKER_LISTEN_ADDR's (net.LookupPort), so ":00" is port 0 as ":0" is. The
// production refusal above and main's derive-from-bind rewrite both read it, so the URL one of
// them takes as port 0 is the one the other does. A URL that does not parse, or names no port
// (an empty one, as in "http://host:", included), names no port 0.
func publicURLPortZero(publicURL string) bool {
	u, err := url.Parse(publicURL)
	if err != nil || u.Port() == "" {
		return false
	}
	port, err := net.LookupPort("tcp", u.Port())
	return err == nil && port == 0
}

var testTimeUnitFlag string

var testTimeUnitAllowed = testTimeUnitFlag == "enabled"

type testSetting struct {
	name string
	set  bool
}

func refuseTestTimeUnitInOrdinaryBuild(cfg config.Config, allowed bool) error {
	if allowed {
		return nil
	}
	return refuseOrdinaryTestSettings(allowed, []testSetting{
		{"BROKER_TEST_SECOND", cfg.TestSecond != 0},
		{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", cfg.ProjectAccessTestFailureTTL != 0},
		{"BROKER_TEST_GIVE_UP", !cfg.TestGiveUp.IsZero()},
	})
}

func refuseOrdinaryTestSettings(allowed bool, settings []testSetting) error {
	if allowed {
		return nil
	}
	for _, setting := range settings {
		if setting.set {
			return fmt.Errorf("%s is for tests alone and is refused by this build; take it out", setting.name)
		}
	}
	return nil
}

type giveUpClock struct {
	clock.Clock
	deadline clock.Deadline
}

func (c giveUpClock) WithTimeout(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return c.deadline.WithTimeout(clock.Real(), ctx, bound)
}

func testGiveUp(deadline clock.Deadline) (oidc.WaitArm, clock.Clock) {
	if deadline.IsZero() {
		return nil, nil
	}
	c := giveUpClock{Clock: clock.Real(), deadline: deadline}
	return c.WithTimeout, c
}

// brokerSweep is BROKER_SWEEP_SECONDS in the broker's time unit (config.Config.TimeUnit), the one
// interval the sweeper and the serving clock share.
func brokerSweep(cfg config.Config) time.Duration {
	return time.Duration(cfg.SweepSeconds) * cfg.TimeUnit()
}

// newBrokerSweeper is the broker's sweeper, every BROKER_SWEEP_SECONDS in the broker's time unit
// (config.Config.TimeUnit).
func newBrokerSweeper(cfg config.Config, enr *enroll.Service, reqMachine *requests.Machine, mach *machine.Service, oauthStore *oauthstore.Store) *requests.Sweeper {
	return &requests.Sweeper{
		Enrollments:   enr,
		Machine:       reqMachine,
		MachineLogins: mach,
		OAuth:         oauthStore,
		Interval:      brokerSweep(cfg),
	}
}

func openWakes(cfg config.Config, st *store.Store) (*wake.Wakes, error) {
	wakes := &wake.Wakes{Pool: st.Pool, OnLane: cfg.EnvoyWakeOnLane}
	if cfg.EnvoyURL != "" {
		wakes.Listener = wake.NewEnvoy(cfg.EnvoyURL, "BROKER_ENVOY_ACCOUNT_TOKEN_FILE", cfg.EnvoyAccountTokenFile)
	}
	if cfg.EnvoyWakeTokenFile != "" {
		lane, err := wake.NewLane(cfg.EnvoyWakeURLs, cfg.EnvoyWakeTokenFile, "BROKER_ENVOY_WAKE_TOKEN_FILE")
		if err != nil {
			return nil, err
		}
		wakes.Lane = lane
	}
	return wakes, nil
}

// newServingClock is the broker's serving clock, beating every BROKER_SWEEP_SECONDS in the broker's
// time unit (config.Config.TimeUnit) and reading a gap of leasetime.NotServingSweeps beats as no
// broker serving.
func newServingClock(cfg config.Config, enr *enroll.Service, onReplicas func(int)) *enroll.ServingClock {
	sweep := brokerSweep(cfg)
	return &enroll.ServingClock{
		Enrollments:     enr,
		Interval:        sweep,
		NotServingAfter: leasetime.NotServingSweeps * sweep,
		OnReplicas:      onReplicas,
	}
}

// refuseAirlockTestSettingsInProduction refuses every setting of the airlock's local stand-ins:
// the BROKER_AIRLOCK_TEST_* settings, result grant's lifetime, time unit, project access's
// failure cache, proxy chain, introspection clock and judge, unless the store is a development
// store. These settings replace trusted endpoints, shorten lifetimes or bypass checks.
// A production start must refuse them before it reaches the database or binds a socket.
// The refusal names the setting so the operator knows which one to remove.
func refuseAirlockTestSettingsInProduction(cfg config.Config, store secretstore.Backend) error {
	if store.Development() {
		return nil
	}
	return refuseDevelopmentTestSettings(store, []testSetting{
		{"BROKER_AIRLOCK_TEST_GITHUB_API_BASE", cfg.AirlockTestGitHubAPIBase != ""},
		{"BROKER_AIRLOCK_TEST_GOOGLE_TOKEN_URL", cfg.AirlockTestGoogleTokenURL != ""},
		{"BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL", cfg.AirlockTestAnthropicTokenURL != ""},
		{"BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL", cfg.AirlockTestIAMCredentialsURL != ""},
		{"BROKER_AIRLOCK_TEST_TAILSCALE_TOKEN_URL", cfg.AirlockTestTailscaleTokenURL != ""},
		{"BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS", cfg.AirlockTestKubernetesAddress != ""},
		{"BROKER_AIRLOCK_TEST_KUBERNETES_TOKEN_FILE", cfg.AirlockTestKubernetesTokenFile != ""},
		{"BROKER_AIRLOCK_TEST_KUBERNETES_CA_FILE", cfg.AirlockTestKubernetesCAFile != ""},
		{"BROKER_AIRLOCK_TEST_DIAL_ALLOW", len(cfg.AirlockTestDialAllow) > 0},
		{"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE", cfg.AirlockTestUpstreamCAFile != ""},
		{"BROKER_AIRLOCK_TEST_RESOLVE", len(cfg.AirlockTestResolve) > 0},
		{"BROKER_AIRLOCK_TEST_KEEP_VALUES", cfg.AirlockTestKeepValues},
		{"BROKER_AIRLOCK_TEST_NO_KIND", cfg.AirlockTestNoKind},
		{"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY", cfg.AirlockTestAzureAuthority != ""},
		{"BROKER_AIRLOCK_TEST_GITHUB_API_HOST", cfg.AirlockTestGitHubAPIHost != ""},
		{"BROKER_RESULT_GRANT_TEST_SECONDS", cfg.ResultGrantTestSeconds != 0},
		{"BROKER_TEST_SECOND", cfg.TestSecond != 0},
		{"BROKER_TEST_GIVE_UP", !cfg.TestGiveUp.IsZero()},
		{"BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL", cfg.ProjectAccessTestFailureTTL != 0},
		{"BROKER_PROXY_TEST_CA_URL", cfg.ProxyTestCAURL != ""},
		{"BROKER_PROXY_TEST_CLOCK_OFFSET_FILE", cfg.ProxyTestClockOffsetFile != ""},
		{"BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE", cfg.IntrospectionTestClockOffsetFile != ""},
		{"BROKER_PROXY_TEST_RENEWAL_MARGIN", cfg.ProxyTestRenewalMargin != nil},
		{"BROKER_JUDGE_TEST_SKIP_CHECKS", cfg.JudgeTestSkipChecks},
	})
}

func refuseDevelopmentTestSettings(store secretstore.Backend, settings []testSetting) error {
	if store.Development() {
		return nil
	}
	for _, setting := range settings {
		if setting.set {
			return fmt.Errorf("%s is for the broker's local stack alone and is set on a production start (BROKER_SECRETS_STORE=%s is no development store); take it out", setting.name, store.Name())
		}
	}
	return nil
}

// wireProjects selects the Dispatch reader from the policy captured by the operation.
func wireProjects(client projectaccess.Access, enr *enroll.Service, reqMachine *requests.Machine, exchange *oauth.ExchangeConfig) {
	under := requests.ProjectsByPolicy
	if clients, ok := client.(liveProjects); ok {
		under = func(set *policy.Set, _ projectaccess.Access) projectaccess.Access {
			return requests.ProjectsByPolicy(set, clients.forPolicy(set))
		}
	}
	reqMachine.Projects, reqMachine.ProjectsUnder = client, under
	enr.Projects, enr.ProjectsUnder = client, under
	exchange.Projects, exchange.ProjectsUnder = client, under
}

// resultAirlock is what the token endpoint hands a result entry's run beside its placeholder
// (oauth.AirlockSettings): the proxy's URL, the authorities' roots as they are at each trade
// (proxy.Authorities.ReleaseRoots, which a pod on a pool learns from its first intermediate), the
// local stack's BROKER_RESULT_GRANT_TEST_SECONDS, and, by the profiles file of the set each trade
// captured, the hosts the proxy block of the profile DISPATCH_RESULTS_TOKEN binds and the results
// entry each grant records (resultEntryDigest). nil when no profile of that name has a proxy block
// in either generation, so the provider grants no run a placeholder. Every proxy block binds at
// least one host (proxyrules.Validate), so Lookup answers the bound entry.
func resultAirlock(cfg config.Config, gens *generations, upstreams []config.PrivateUpstream, proxyRoots func() string) *oauth.AirlockSettings {
	servesResults := func(g *generation) bool {
		return g.profiles.FileRules().Lookup(oauthwire.AirlockResultsName) != nil
	}
	if gens.using(servesResults) == nil {
		return nil
	}
	return &oauth.AirlockSettings{
		Entry: func(set *policy.Set) (oauth.MintedEntry, bool) {
			profiles := set.FileProfiles()
			entry := profiles.FileRules().Lookup(oauthwire.AirlockResultsName)
			if entry == nil {
				return oauth.MintedEntry{}, false
			}
			return oauth.MintedEntry{Digest: resultEntryDigest(profiles, upstreams), Hosts: slices.Clone(entry.Inline.Hosts)}, true
		},
		ProxyURL: cfg.AirlockProxyURL, ProxyRoots: proxyRoots,
		GrantLifetime: time.Duration(cfg.ResultGrantTestSeconds) * time.Second,
	}
}

// readAirlockTestUpstreamRoots is the trust store the proxy verifies a service's certificate
// against on its own calls upstream: the host's own roots with the certificates of
// BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE added, so a local stack's stand-in services verify while
// every real host still verifies as it did. An empty path answers nil, which is the host's
// roots alone. A file that cannot be read or holds no certificate refuses the boot: a run that
// quietly trusted nothing extra would fail one call at a time instead.
func readAirlockTestUpstreamRoots(path string) (*x509.CertPool, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE: the host's own roots: %w", err)
	}
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE %s: holds no PEM certificate", path)
	}
	return pool, nil
}

// proxyAuthorities is the proxy's certificate authority of each of bundles, on its own bound hosts
// and its own authority settings, and nil where none of them proxies anything. With
// BROKER_PROXY_CA_POOL each asks its own pool for this pod's intermediates and renews them
// (proxy.Authorities.Intermediates), with the pod's own Google credential or, at the local stand-in
// BROKER_PROXY_TEST_CA_URL names, none; without it each signs from its mounted pair, read now and
// refused now. No pool is asked before the caller runs renew, once it knows the generation it
// serves, whose root every other is held to. Either way every release carries
// BROKER_PROXY_RELEASE_ROOTS_FILE's roots beside its own, and BROKER_PROXY_TEST_CLOCK_OFFSET_FILE
// moves its clock. Each refusal names the setting it is about.
func proxyAuthorities(cfg config.Config, bundles ...policyBundle) (authorities *proxy.Authorities, renew func(ctx context.Context, serving int64), err error) {
	nothing := func(context.Context, int64) {}
	hosts, proxies := make(map[int64][]string, len(bundles)), false
	for _, bundle := range bundles {
		rules := bundle.profiles.FileRules()
		hosts[bundle.identity.generation] = boundHosts(rules)
		proxies = proxies || len(config.AirlockSubjects(rules)) > 0
	}
	if !proxies {
		return nil, nothing, nil
	}
	releaseRoots, err := readProxyReleaseRoots(cfg.ProxyReleaseRootsFile)
	if err != nil {
		return nil, nil, err
	}
	options := proxy.AuthorityOptions{ReleaseRoots: releaseRoots, Log: slog.Default()}
	if cfg.ProxyTestClockOffsetFile != "" {
		clock, err := proxy.NewOffsetFileClock(cfg.ProxyTestClockOffsetFile)
		if err != nil {
			return nil, nil, fmt.Errorf("BROKER_PROXY_TEST_CLOCK_OFFSET_FILE: %w", err)
		}
		options.Clock = clock
	}
	if cfg.ProxyCAPool == "" {
		pairs := make(map[int64]proxy.MountedPair, len(bundles))
		for _, bundle := range bundles {
			pairs[bundle.identity.generation] = proxy.MountedPair{CertFile: bundle.cfg.AirlockCACertFile, KeyFile: bundle.cfg.AirlockCAKeyFile}
		}
		if authorities, err = proxy.NewAuthorities(pairs, options, hosts); err != nil {
			return nil, nil, fmt.Errorf("BROKER_AIRLOCK_CA_CERT_FILE and BROKER_AIRLOCK_CA_KEY_FILE, or the candidate's own pair: %w", err)
		}
		slog.Info("proxy certificate authority", "source", "mounted", "release_roots", len(releaseRoots))
		return authorities, nothing, nil
	}
	pool := proxy.Pool{Endpoint: cfg.ProxyTestCAURL}
	if pool.Endpoint == "" {
		pool.Token = &secrets.OwnGoogleCredential{}
	}
	renewBefore := proxy.IntermediateRenewBefore
	if cfg.ProxyTestRenewalMargin != nil {
		renewBefore = *cfg.ProxyTestRenewalMargin
	}
	pools := make(map[int64]proxy.Pool, len(bundles))
	for _, bundle := range bundles {
		pool.Name = bundle.cfg.ProxyCAPool
		pools[bundle.identity.generation] = pool
		slog.Info("proxy certificate authority", "source", "pool", "pool", pool.Name, "generation", bundle.identity.generation,
			"renew_before", renewBefore.String(), "release_roots", len(releaseRoots))
	}
	authorities = proxy.NewPoolAuthorities(options, hosts)
	return authorities, func(ctx context.Context, serving int64) {
		go authorities.Intermediates(ctx, serving, pools, renewBefore)
	}, nil
}

// introspectionClock is the clock an introspection answer's valid_for is counted on
// (oauth.Config.IntrospectionNow): nil, the system's, unless
// BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE names the local stack's file, whose Go duration moves
// it as BROKER_PROXY_TEST_CLOCK_OFFSET_FILE's moves the proxy's authority (proxy.OffsetFileClock,
// read again at every reading). A file that cannot be read or holds no duration refuses the boot,
// naming the setting.
func introspectionClock(cfg config.Config) (func() time.Time, error) {
	if cfg.IntrospectionTestClockOffsetFile == "" {
		return nil, nil
	}
	clock, err := proxy.NewOffsetFileClock(cfg.IntrospectionTestClockOffsetFile)
	if err != nil {
		return nil, fmt.Errorf("BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE: %w", err)
	}
	slog.Info("introspection clock", "source", "offset file", "file", cfg.IntrospectionTestClockOffsetFile)
	return clock.Now, nil
}

// readProxyReleaseRoots is BROKER_PROXY_RELEASE_ROOTS_FILE's roots, none for an empty path. A
// file that cannot be read, holds no PEM certificate, holds a block of any other kind - a key
// among them, which would otherwise ride in every release - or a certificate that is no
// certificate authority refuses the boot, naming the setting.
func readProxyReleaseRoots(path string) ([]*x509.Certificate, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("BROKER_PROXY_RELEASE_ROOTS_FILE: %w", err)
	}
	var roots []*x509.Certificate
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("BROKER_PROXY_RELEASE_ROOTS_FILE %s: block %d is a %s, and the file holds root certificates alone", path, len(roots)+1, block.Type)
		}
		root, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("BROKER_PROXY_RELEASE_ROOTS_FILE %s: certificate %d: %w", path, len(roots)+1, err)
		}
		if !root.IsCA {
			return nil, fmt.Errorf("BROKER_PROXY_RELEASE_ROOTS_FILE %s: certificate %d (%s) is no certificate authority", path, len(roots)+1, root.Subject)
		}
		roots = append(roots, root)
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("BROKER_PROXY_RELEASE_ROOTS_FILE %s: holds no PEM certificate", path)
	}
	return roots, nil
}

// boundHosts is every host a kind or inline dpop binding of rules binds, each once, in rules'
// order: the hosts the proxy signs a leaf for, which its certificate must be able to sign for.
func boundHosts(rules proxyrules.Rules) []string {
	var hosts []string
	add := func(names []string) {
		for _, host := range names {
			if !slices.Contains(hosts, host) {
				hosts = append(hosts, host)
			}
		}
	}
	for _, kind := range rules.Kinds {
		add(kind.Hosts)
	}
	for _, binding := range rules.Names {
		if binding.Inline != nil {
			add(binding.Inline.Hosts)
		}
	}
	return hosts
}

// airlockTestResolver is BROKER_AIRLOCK_TEST_RESOLVE as the proxy's Resolve: the address the
// setting gives a host, and the proxy's own lookup (proxy.ResolveHost) for every host it
// does not name, so a host this setting says nothing about resolves exactly as it would with
// the setting unset. It answers nil for a setting that names none, which leaves the proxy its
// own resolver.
func airlockTestResolver(hosts map[string]netip.Addr) func(context.Context, string) ([]netip.Addr, error) {
	if len(hosts) == 0 {
		return nil
	}
	return func(ctx context.Context, host string) ([]netip.Addr, error) {
		if addr, named := hosts[host]; named {
			return []netip.Addr{addr}, nil
		}
		return proxy.ResolveHost(ctx, host)
	}
}

// proxyDestinations is BROKER_PROXY_PRIVATE_UPSTREAM's entries as the proxy takes them.
func proxyDestinations(upstreams []config.PrivateUpstream) []proxy.PrivateUpstream {
	destinations := make([]proxy.PrivateUpstream, len(upstreams))
	for i, upstream := range upstreams {
		destinations[i] = proxy.PrivateUpstream{Host: upstream.Host, URL: upstream.URL}
	}
	return destinations
}

// proxyTestDial is the port half of BROKER_AIRLOCK_TEST_RESOLVE as the proxy's Dial: a dial to
// an address whose entry named a port goes to that port, whatever port the CONNECT named, so a
// stand-in service on loopback needs no privileged port 443; every other dial is a net.Dialer's,
// as with the setting unset. The proxy hands its Dial an address it resolved and checked, never a
// name, so the port follows the address the check read. It answers nil for a setting that names
// no port, which leaves the proxy its own dialer.
func proxyTestDial(ports map[netip.Addr]uint16) func(context.Context, string, string) (net.Conn, error) {
	if len(ports) == 0 {
		return nil
	}
	var dialer net.Dialer
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if at, err := netip.ParseAddrPort(addr); err == nil {
			if port, named := ports[at.Addr()]; named {
				addr = netip.AddrPortFrom(at.Addr(), port).String()
			}
		}
		return dialer.DialContext(ctx, network, addr)
	}
}

// readProfilesFile reads one profiles file through parse: policy.ParseProfiles for a file about to
// be served, and policy.DecodeProfiles for the file in force that `profiles check` compares a
// change against. A path that cannot be read is os.ReadFile's own error, which names the path,
// and a file parse refuses is that refusal under the file's name, since the refusal names the
// profile and the field, or the parse position, and not the path.
func readProfilesFile(path string, parse func([]byte) (policy.Profiles, error)) (policy.Profiles, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return policy.Profiles{}, err
	}
	profiles, err := parse(data)
	if err != nil {
		return policy.Profiles{}, fmt.Errorf("%s: %w", path, err)
	}
	return profiles, nil
}

// readProfiles reads the profiles file, the path BROKER_PROFILES_FILE names, as the boot serves
// it: policy.ParseProfiles, which holds each profile to the file's shape in the words
// `profiles check` refuses it in too, and then Profiles.CheckRequesters, which reads each
// requester service against the deployment's registered services, a setting `profiles check`
// has no reader of. An empty path is a deployment with no profiles, and answers no profile, no
// proxy rule and a Digest of "" for every name. Anything else refuses the boot: a path that
// cannot be read, a file that is not JSON (whose refusal names the parse position), and a profile
// either reader refuses (whose refusal names the profile and the field). Each refusal names the
// setting beside what the reader said, since the policy package names a profiles file no way
// but by its contents.
func readProfiles(path string, services []string) (policy.Profiles, error) {
	if path == "" {
		return policy.Profiles{}, nil
	}
	profiles, err := readProfilesFile(path, policy.ParseProfiles)
	if err != nil {
		return policy.Profiles{}, fmt.Errorf("BROKER_PROFILES_FILE: %w", err)
	}
	if err := profiles.CheckRequesters(services); err != nil {
		return policy.Profiles{}, fmt.Errorf("BROKER_PROFILES_FILE: %s: %w", path, err)
	}
	return profiles, nil
}

// personContainersRefusal refuses the boot of a broker that declares container kinds
// (BROKER_PERSON_CONTAINERS) it could not write or serve: on store, a store the broker does not
// write (writer nil, secretstore.Opened.Writer), every write would fail after a person sent their
// credential; and a kind the profiles file declares no kind of the same name for, or one whose
// ways do not hold the way the container's type goes into a call by (policy.WayOf), would make
// each container of it unservable, since a container goes behind its kind (its proxy tag) and the
// policy refuses a proxy tag naming no kind or a way the kind lacks. No kinds is no refusal.
func personContainersRefusal(kinds []policy.ContainerKind, store string, writer secretstore.BrokerWriter, declared []proxyrules.Kind) error {
	if len(kinds) == 0 {
		return nil
	}
	if writer == nil {
		return fmt.Errorf("BROKER_PERSON_CONTAINERS declares container kinds, and the broker writes no container in the store %s; unset it, or keep the agent secrets in a store the broker writes (gcp-secret-manager)", store)
	}
	for _, kind := range kinds {
		i := slices.IndexFunc(declared, func(k proxyrules.Kind) bool { return k.Name == kind.Kind })
		if i < 0 {
			return fmt.Errorf("BROKER_PERSON_CONTAINERS declares the container kind %s, and BROKER_PROFILES_FILE declares no kind of that name, which each container of it is served behind; declare the kind in the profiles file", kind.Kind)
		}
		if way, held := policy.WayOf(declared[i], kind.Type); !held {
			return fmt.Errorf("BROKER_PERSON_CONTAINERS declares the container kind %s, and BROKER_PROFILES_FILE's kind %s does not hold the way %s, by which a %q container's credential goes into a call; add %s to its ways", kind.Kind, kind.Kind, way, kind.Type, way)
		}
	}
	return nil
}

// personContainers is api.Deps.PersonContainers: cfg's domain and kinds. The broker's own writer is
// the live store's (generation.describe).
func personContainers(cfg config.Config) api.PersonContainers {
	if len(cfg.PersonContainers) == 0 {
		return api.PersonContainers{}
	}
	return api.PersonContainers{Domain: cfg.PersonDomain, Kinds: cfg.PersonContainers}
}

// airlockListen is brokerBoot.ListenAirlock in production: the bind on
// BROKER_AIRLOCK_LISTEN_ADDR, and nil for a deployment whose profiles file holds no kind, declared
// or derived from a legacy proxy block, and no dpop block, proxied naming those it does
// (config.AirlockSubjects). Nil rather than a
// bind of the default address, because a broker with no airlock holds back no name, so a proxy
// port there would be a port that authenticates nobody and carries nothing.
func airlockListen(cfg config.Config, proxied []string) func() (net.Listener, error) {
	if len(proxied) == 0 {
		return nil
	}
	return listenTCP(cfg.AirlockListenAddr)
}

func airlockTLSBind(cfg config.Config, proxied []string) (func() (net.Listener, error), error) {
	if cfg.AirlockTLSListenAddr == "" && cfg.AirlockTLSCertFile == "" && cfg.AirlockTLSKeyFile == "" {
		return nil, nil
	}
	if len(proxied) == 0 || cfg.AirlockTLSListenAddr == "" || cfg.AirlockTLSCertFile == "" || cfg.AirlockTLSKeyFile == "" {
		return nil, errors.New("airlock TLS needs proxy profiles and all BROKER_AIRLOCK_TLS_* listener settings")
	}
	cert, err := tls.LoadX509KeyPair(cfg.AirlockTLSCertFile, cfg.AirlockTLSKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load airlock TLS key pair: %w", err)
	}
	return func() (net.Listener, error) { return listenAirlockTLS(cfg.AirlockTLSListenAddr, cert) }, nil
}

// edgeListen is brokerBoot.ListenEdge in production: the bind on BROKER_EDGE_LISTEN_ADDR, and nil
// for a deployment that names no edge, which binds nothing for one.
func edgeListen(cfg config.Config) func() (net.Listener, error) {
	if cfg.EdgeListenAddr == "" {
		return nil
	}
	return listenTCP(cfg.EdgeListenAddr)
}

// peerReread is the reread listener's Refresh (reread.Listener): the reread of name another pod
// told this one to make, current's RefreshOne. A peer served the reread, so this pod's airlock
// proxy may be holding the old value of that name: it drops each name the reread moved
// (policy.Lookup.Moved), by the rule the reread route's own drop follows. The proxy holds a
// grant's values by the name the grant was released under, which for a profile of another name
// is the profile's own, so a reread of a source drops its profiles, and a reread of a profile
// drops its source and its sibling profiles; dropping the reread name alone left the old value in
// every request of the others until their grants ended, and a stored value has no expiry. A type
// secret's held values are tokens minted from its value, which a reread that left that value's
// version alone gives no reason to mint again, and anyone may ask for a reread. A reread whose
// context ended during its value read alone (policy.ErrValueUnchecked) has merged the tags it
// read, which this pod now serves, so it is a reread that ran: it answers nil, and the next load
// reads the value again. A reread of an access word's name whose App it merged and whose own read
// of the word's name then failed (policy.ErrWordNameUnread) is a reread that ran as well: the
// App's value version may have moved, so it drops the names Moved lists, the App's names and the
// word's name, before it answers the error, which the listener logs. Any other error is a reread
// that did not run, which the listener logs: it moved no type secret's value version, so it drops
// none of a type secret's names, and it drops a stored value's as every reread of one does.
func peerReread(current *policy.Current, dropAirlockName func(string)) func(context.Context, string) error {
	return func(ctx context.Context, name string) error {
		lk, err := current.RefreshOne(ctx, name)
		for _, affected := range lk.Moved {
			dropAirlockName(affected)
		}
		if errors.Is(err, policy.ErrValueUnchecked) {
			return nil
		}
		return err
	}
}

// metricsHandler is what the metrics port serves: registry's scrape at GET /metrics in the
// Prometheus text format (the pattern takes HEAD too, as every GET pattern of a ServeMux does),
// and GET /livez, the liveness of the NATS auth services, and nothing else - every other path is 404 and
// every method there but GET and HEAD is 405 - so a scraper or a probe reaches no route of the API
// through it, and no caller of the API reaches either (the API's mux registers neither).
//
// GET /livez is natscallout.Livez on the auth services this broker started, which answers the whole
// of it, the broker that runs no auth service included.
func metricsHandler(registry *metrics.Registry, callout *natsSets) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", registry.Handler())
	mux.Handle("GET /livez", natscallout.Livez(callout.running))
	return mux
}

// newRequestMachine builds the requests.Machine the broker decides every secret request with, from
// the process's own configuration: the audience and skew every request object is checked against.
// What belongs to one policy generation (the service each account proves, the account each
// google-service-account secret is bound to, whether projects are checked) the machine reads from
// the set each operation captured from current. A grant lasts the lifetime its request signed, or
// until its session ends. A name its secret's proxy tag puts behind a kind of the profiles file is
// released as placeholders (the machine reads the airlock's rules from the live policy), and every
// such release carries the proxy's URL and proxyRoots as they are at that release
// (proxy.Authorities.ReleaseRoots), since a pod on a pool learns its root from its first
// intermediate. retry is the one retry policy and process-wide retry budget of the minters
// that retry a call over HTTP: the GitHub App, Google login, Google service account and Slack
// login minters, and the azure-login minter's calls to the cluster's Kubernetes API (main's is
// secrets.NewRetry on the process's registry, which broker_mint_attempts_total is counted on), so
// a GitHub brownout that spends the budget leaves a Google mint's failure unretried too: each
// holds the one pointer, which typeMinters' copies keep. kms is the broker's one Cloud KMS
// (newKMS), which the GitHub App minter signs with for each github-app-kms secret and the Google
// session minter for each google-session one, nil for a machine that mints neither. dispatch is the
// broker's one read of Dispatch (judgeDispatch), nil where
// BROKER_JUDGE_DISPATCH_URL is unset; where it is set it also names a Legion pod's issue's
// assignee, whose Inbox lists that pod's request for a shared secret.
// groupReader is the broker's one reader of group members (newGroupReader), which the machine's
// decisions, revokes and lists and its chain check ask who is a member of a group.
func newRequestMachine(cfg config.Config, st *store.Store, current *policy.Current, replay func(context.Context, string, time.Time) (bool, error), proxyRoots func() string, retry *secrets.Retry, kms *secrets.KMS, dispatch *judge.Dispatch, groupReader record.Directory) *requests.Machine {
	githubApp := newGitHubApp(cfg, retry, kms)
	githubApp.Listings = &secrets.InstallationListings{}
	slackLogin := &secrets.SlackLogin{Retry: retry}
	if st != nil {
		slackLogin.Chains = st.SecretStoreDatabase()
	}
	if cfg.SlackChainKMSKey != "" {
		slackLogin.Sealer = (&kmssign.Client{}).Sealer(cfg.SlackChainKMSKey)
	}
	googleSession := secrets.GoogleSession{KeyVersions: cfg.GoogleSessionSecrets, PersonDomain: cfg.SignIn.Domain}
	if kms != nil {
		googleSession.Signers = kms.Signers
	}
	minters := typeMinters(
		githubApp,
		secrets.GoogleLogin{TokenURL: cfg.AirlockTestGoogleTokenURL, Retry: retry},
		googleSession,
		secrets.AzureLogin{TokenFile: cfg.AzureTokenFile, Issuer: cfg.AzureIssuer, Kubernetes: azureKubernetes(cfg), Retry: retry},
		&secrets.GoogleServiceAccount{Retry: retry},
		&secrets.AnthropicFederation{
			IdentityToken: (&ciphertoken.GoogleAccounts{Audience: secrets.AnthropicAudience, IAMCredentialsURL: cfg.AirlockTestIAMCredentialsURL}).Read,
			TokenURL:      cfg.AirlockTestAnthropicTokenURL,
			Retry:         retry,
		},
		secrets.TailscaleFederation{Binding: cfg.TailscaleFederationSecret, TokenFile: cfg.TailscaleTokenFile, TokenURL: cfg.AirlockTestTailscaleTokenURL, Retry: retry},
		slackLogin,
		&secrets.UserData{Retry: retry})
	m := &requests.Machine{
		Store: st, Policy: current, PendingTTL: agentSecretPendingTTL,
		Audience: cfg.PublicURL, EdgeAudience: cfg.EdgeURL, Skew: time.Duration(cfg.ProofSkewSeconds) * time.Second, Replay: replay,
		Minters:           minters,
		GiveBacks:         map[string]requests.GiveBack{policy.TypeGitHubApp: githubApp.GiveBack, policy.TypeGitHubAppKMS: githubApp.GiveBackKMS},
		ScopeTokenCheck:   githubApp.TokenLive,
		AirlockProxyURL:   cfg.AirlockProxyURL,
		ProxyRoots:        proxyRoots,
		ProjectsUnder:     requests.ProjectsByPolicy,
		Groups:            groupReader,
		BoxRequesterRoles: cfg.BoxRequesterRoles,
		PodRequesterRoles: cfg.PodRequesterRoles,
		GoogleMintSources: cfg.PolicyConfiguration.GoogleMintSources,
	}
	m.Chain = requests.NewChainVerifier(st, cfg.PublicURL, time.Duration(cfg.ProofSkewSeconds)*time.Second, m.Policy)
	m.Chain.Groups = groupReader
	if dispatch != nil {
		m.Assignees = dispatch
	}
	return m
}

// azureKubernetes is the cluster API the azure-login minter's TokenRequest mints are made at. In
// a pod it is the cluster's own: the address in KUBERNETES_SERVICE_HOST and
// KUBERNETES_SERVICE_PORT, read from the process's environment at each mint, and the token and CA
// Kubernetes mounts in every pod, which the two file settings, empty outside a local stack, leave
// in place. A local stack names a stand-in cluster: BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS
// answers those two names in place of the environment, since its broker keeps
// KUBERNETES_SERVICE_HOST empty (a broker that reads it set runs in a cluster, and then requires
// BROKER_AIRLOCK_CLUSTER_RANGES for a profiles file that declares a kind or a dpop block), and
// BROKER_AIRLOCK_TEST_KUBERNETES_TOKEN_FILE and BROKER_AIRLOCK_TEST_KUBERNETES_CA_FILE name the
// stand-in's pod token and CA. A production start refuses all three
// (refuseAirlockTestSettingsInProduction).
func azureKubernetes(cfg config.Config) *secrets.KubernetesAPI {
	api := &secrets.KubernetesAPI{Getenv: os.Getenv, TokenFile: cfg.AirlockTestKubernetesTokenFile, CAFile: cfg.AirlockTestKubernetesCAFile}
	if cfg.AirlockTestKubernetesAddress == "" {
		return api
	}
	host, port, _ := net.SplitHostPort(cfg.AirlockTestKubernetesAddress)
	api.Getenv = func(name string) string {
		switch name {
		case "KUBERNETES_SERVICE_HOST":
			return host
		case "KUBERNETES_SERVICE_PORT":
			return port
		}
		return os.Getenv(name)
	}
	return api
}

// projectAccessHTTPClient is the HTTP client the broker reads Dispatch's project access with: Go's
// default transport, but keeping requests.MaySeeAtOnce idle connections to Dispatch rather than
// the default two, since one row, and one list, asks Dispatch that many questions at once. With
// two kept, each round of a row's questions would close all but two of the connections the round
// before it opened, and open as many again.
func projectAccessHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = requests.MaySeeAtOnce
	return &http.Client{Transport: transport}
}

// endUnrecordedSignIns reports whether a trade ends the sessions of a sign-in from before
// migration 0047 that recorded no account. The broker does that only where it can ask Dispatch:
// projectAccess is nil exactly when BROKER_PROJECT_ACCESS_URL is unset.
func endUnrecordedSignIns(projectAccess projectaccess.Access) bool {
	return projectAccess != nil
}

// projectAccessClient is the broker's client of the project access of the Dispatch at baseURL,
// over projectAccessHTTPClient, reading the broker's own projected ServiceAccount token at
// tokenFile, read at call time, and naming the broker's build in its User-Agent (buildRelease). It
// is nil when baseURL is empty, so a broker with no BROKER_PROJECT_ACCESS_URL holds none. It is the
// concrete client, which main keeps answers on (Client.Keep) and builds the hold gate on; main puts
// it in an Access field only where it is not nil, since a nil *Client in an interface is a non-nil
// Access. main wires the broker with it, and the test of the client's connections reads its
// project access through this same call, so a client built here on another transport fails it.
func projectAccessClient(baseURL, tokenFile string, failureTTL time.Duration) *projectaccess.Client {
	if baseURL == "" {
		return nil
	}
	account := ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", tokenFile)
	access := projectaccess.New(baseURL, account, projectAccessHTTPClient())
	access.Commit = buildRelease()
	access.FailureTTL = failureTTL
	return access
}

// projectRepositoriesClient is the broker's reader of which repositories a project's issues
// resolve to, of the Dispatch at baseURL (BROKER_PROJECT_REPOSITORIES_URL), presenting the broker's
// own projected ServiceAccount token at tokenFile (BROKER_PROJECT_REPOSITORIES_TOKEN_FILE), read at
// call time, and naming the broker's build in its User-Agent (buildRelease). It is nil when baseURL
// is empty; main puts it in an interface field only where it is not nil, since a nil
// *projectrepos.Client in an interface is a non-nil reader.
func projectRepositoriesClient(baseURL, tokenFile string) *projectrepos.Client {
	if baseURL == "" {
		return nil
	}
	client := projectrepos.New(baseURL, ciphertoken.NewAccountToken("BROKER_PROJECT_REPOSITORIES_TOKEN_FILE", tokenFile), nil)
	client.Commit = buildRelease()
	return client
}

// The broker's group reader answers every question a decision site asks of group members.
var _ record.Directory = (*groups.Reader)(nil)

// newGroupReader is the broker's one reader of Google group members: it reads the Directory API
// at BROKER_DIRECTORY_URL (Google's when unset) with the token of the reader account
// BROKER_DIRECTORY_ACCOUNT names, which it mints at IAM's generateAccessToken (iamURL, Google's
// when empty, where a test names its stand-in) with own, this pod's own Google credential. With no
// reader account it reads no group, and every group admits nobody. The first policy load starts it
// on the serving context (loadFirstPolicy).
func newGroupReader(cfg config.Config, iamURL string, own oauth2.TokenSource) *groups.Reader {
	return &groups.Reader{
		BaseURL: cfg.DirectoryURL,
		Source:  groups.NewTokenSource(groups.TokenOptions{Account: cfg.DirectoryAccount, IAMCredentialsURL: iamURL, Default: own}),
		Log:     slog.Default(),
	}
}

// groupSetStartReadFailed is the line followGroupSet logs at WARN when its first read of the
// stored set fails.
const groupSetStartReadFailed = "group members: the stored set could not be read at start; the listener reads it again"

// groupSetStartReadTimeout bounds the first read while the bound socket is not yet serving.
const groupSetStartReadTimeout = 10 * time.Second

// followGroupSet is the set of group members a sync last told the broker (PUT /v1/groups), as this
// process holds it: read from the store, kept following every process's write until serving ends
// (groups.Directory.Listen), and its age exported as groups.AgeMetric, so the set's freshness can
// be measured before any decision reads it. No admission decision reads it. Nothing here stops the
// broker from starting, since no decision reads the set: a read that fails is logged at WARN, and
// the listener reads the store again at each listen connection it makes, dialled again with a
// backoff while it cannot connect, and at each notification; until one of those reads succeeds the
// gauge reads NaN, as before any sync told a set. An empty store, before the first write, is a set
// of no group, and the gauge reads NaN.
func followGroupSet(serving context.Context, st *store.Store, registry *metrics.Registry) *groups.Directory {
	set := &groups.Directory{Pool: st.Pool}
	read, cancelRead := context.WithTimeout(serving, groupSetStartReadTimeout)
	err := set.Load(read)
	cancelRead()
	if err != nil {
		slog.Warn(groupSetStartReadFailed, "error", err)
	}
	set.NewAgeGauge(registry)
	go set.Listen(serving, st.Listener)
	return set
}

// personPodCallTimeout bounds each call to a person's pods' cluster: a person's pod's login, its
// enrolment and each renewal wait for it.
const personPodCallTimeout = 10 * time.Second

// newPersons is the broker's decision of whom a person's pod acts for (podperson.Persons), nil
// with no BROKER_PERSON_ROSTER_GROUPS: the cluster BROKER_PERSON_POD_ISSUER names, read at
// BROKER_PERSON_POD_API with the token of BROKER_PERSON_POD_ACCOUNT, which it mints at IAM's
// generateAccessToken (iamURL, Google's when empty, where a test names its stand-in) with own,
// this pod's own Google credential; every audience the broker takes a pod's token for
// (BROKER_K8S_OIDC_AUDIENCE and BROKER_EXCHANGE_K8S_AUDIENCE), which each TokenReview names;
// reader, the broker's group reader, for the roster groups; and the accounts cfg's settings name
// (settingsNamed), which are no person's pods at any decision under cfg.
func newPersons(cfg config.Config, iamURL string, own oauth2.TokenSource, reader record.Groups) *podperson.Persons {
	if len(cfg.PersonRosters) == 0 {
		return nil
	}
	return &podperson.Persons{
		Issuer: cfg.PersonPodIssuer, Rosters: cfg.PersonRosters, Domain: cfg.PersonDomain, Audiences: cfg.Identity.PodAudiences(), Groups: reader,
		Named:                podperson.NamedBy(settingsNamed(cfg)),
		SandboxAttestedAfter: cfg.PersonPodAttestedAfter,
		Cluster: &podperson.APIServer{
			URL: cfg.PersonPodAPI, HTTP: &http.Client{Timeout: personPodCallTimeout},
			Source: groups.NewTokenSource(groups.TokenOptions{Account: cfg.PersonPodAccount, Scopes: podperson.Scopes, IAMCredentialsURL: iamURL, Default: own}),
		},
	}
}

// settingsNamed is each account BROKER_POD_OPERATORS, BROKER_SERVICE_LOGINS or BROKER_SERVICES
// names, with why (podperson.Persons.Named): an account a setting names is that setting's, never a
// person's pod's, at every decision that asks Rostered (the token login, the enrolment, a renewal
// and each signed call), whatever namespace the account is in. An account two
// settings name gives the first of them, in that order.
func settingsNamed(cfg config.Config) map[string]string {
	named := map[string]string{}
	for account, service := range cfg.ServicesByAccount {
		named[account] = "BROKER_SERVICES binds it to the service " + service
		if cfg.PodEnrollmentRegistrars[account] != "" {
			named[account] = "BROKER_RESTRICTED_POD_SERVICES binds it to the service " + service
		}
	}
	for account := range cfg.ServiceLogins {
		named[account] = "BROKER_SERVICE_LOGINS names it, as a service's account"
	}
	for account := range cfg.PodOperators {
		named[account] = "BROKER_POD_OPERATORS maps it to a person, and such an account logs in only through its BROKER_SERVICE_LOGINS entry"
	}
	return named
}

// policyLoader is the loader of the broker's policy, built from cfg.PolicyConfiguration, which it
// runs with and which its digest certifies (policy.Loader.Configuration): the namespace
// secretStore holds under BROKER_SECRETS_PREFIX, the registered services, the service-account
// bindings and their minting sources (BROKER_SERVICE_ACCOUNT_MINT_SOURCES, so every load refuses a
// name whose minting source is a one-live-token account, policy.ReasonOneLiveTokenMintSource), the
// project check and whether the uppercase names are off; beside it, revisions, the
// policy head every load commits to, the profiles file, the store-read counter on registry,
// groupReader, which the loader's Current stamps on every set it makes live and names each full
// load's groups and the roster groups to (BROKER_PERSON_ROSTER_GROUPS), and githubApp, the
// broker's GitHub App minter, whose check of each github-app-kms binding
// (secrets.GitHubApp.CheckValue) the first load and each new binding run, so a pod serves no
// binding GitHub answers another App for, and whose record of the checks that passed, a release's
// mint's among them (secrets.GitHubApp.ValueChecked), ends a parked check at once.
// Beside the digest travels which service each account is
// (attribution).
func policyLoader(cfg config.Config, revisions policy.Revisions, secretStore secretstore.Store, profiles policy.Profiles, registry *metrics.Registry, groupReader record.Directory, githubApp secrets.GitHubApp) policy.Loader {
	return policy.Loader{Revisions: revisions, Configuration: cfg.PolicyConfiguration, Store: secretStore, Profiles: profiles,
		StoreReads: policy.NewStoreReads(registry), Groups: groupReader, Rosters: podperson.RosterGroups(cfg.PersonRosters),
		CheckValue: githubApp.CheckValue, ValueChecked: githubApp.ValueChecked, Attribution: attribution(cfg)}
}

// attribution is the services cfg's own generation gives each account: BROKER_SERVICES,
// BROKER_SERVICE_LOGINS, and the machines' accounts of the identity providers, never nil, so an
// account the generation does not list proves no service (policy.Attribution.MachineService).
func attribution(cfg config.Config) policy.Attribution {
	return policy.Attribution{ServicesByAccount: cfg.ServicesByAccount, ServiceLogins: cfg.ServiceLogins, Machines: cfg.Identity.MachineServices()}
}

// firstGroupReadsWait bounds how long the first policy load waits for the group reads it started
// before the pod serves: a read is a token mint and a page or two of members, well inside it, and
// a Directory that does not answer holds the boot no longer than this.
const firstGroupReadsWait = 15 * time.Second

// loadFirstPolicy is the broker's first policy load (the boot's LoadPolicy): it starts the group
// reader on serving, as the reload does, so a read a load starts and the hourly read end when the
// broker stops serving rather than at the signal, and a draining pod still admits the members it
// read; it loads the policy, which names its groups to the reader and starts their reads; and it
// waits up to wait for those reads, so the pod does not serve its first requests with no group
// read yet. A read still under way after the wait goes on, and its group admits nobody until it
// ends; a failed one is read again at the next load (groups.Reader.Want).
func loadFirstPolicy(serving context.Context, loader policy.Loader, groupReader *groups.Reader, registry *metrics.Registry, wait time.Duration, private ...string) (*policy.Current, error) {
	groupReader.Start(serving)
	return loadPolicy(serving, loader, groupReader, registry, wait, private...)
}

// loadPolicy is loadFirstPolicy once the group reader has started, which it does once in a process.
func loadPolicy(serving context.Context, loader policy.Loader, groupReader *groups.Reader, registry *metrics.Registry, wait time.Duration, private ...string) (*policy.Current, error) {
	current, err := policy.NewCurrent(serving, loader, policyRefresh)
	if err != nil {
		if errors.Is(err, policyrev.ErrHeadMoved) {
			return nil, fmt.Errorf("broker: the policy head moved on all three initial loads; startup refused: %w", err)
		}
		return nil, err
	}
	firstReads, cancel := context.WithTimeout(serving, wait)
	groupReader.WaitReads(firstReads)
	cancel()
	policy.NewPolicyGauges(registry, current)
	policy.NewUnservableSecrets(registry, current, private...)
	return current, nil
}

// brokerPrivateSecrets is the store id of each secret the broker reads as its own credential and
// never serves: the ordinary grades' GitHub App secret, when ordinary grades are configured. The
// configuration check has already proved its name has a slug.
func brokerPrivateSecrets(cfg *config.Config) []string {
	if cfg.OrdinaryGrades == nil {
		return nil
	}
	slug, err := policy.NameToSlug(cfg.OrdinaryGrades.GitHubAppSecret)
	if err != nil {
		return nil
	}
	return []string{cfg.Secrets.Prefix() + slug}
}

// The request machine answers every question the model judge asks of the broker. The assertion
// lives here, where the two already meet, and never in internal/cipher/requests: that package
// must not import the judge, since the judge imports it. Breaking any method of judge.Requests
// fails this build rather than a deployment's first judged request.
var _ judge.Requests = (*requests.Machine)(nil)

const judgeDispatchTimeout = 10 * time.Second

// wireJudge gives m the broker's model judge when this deployment configures one. The judge and
// assignee lookup share the Dispatch client and its cached trade.
// The line of a broker with a judge names the identity whose token it presents to its model:
// metadata for the metadata server's identity token, or the service account
// BROKER_JUDGE_MODEL_ACCOUNT names, whose token is minted at generateIdToken. It is read off the
// reader the model holds, so the line shows what was wired rather than what was configured.
//
// ctx is main's own signal.NotifyContext, which the first SIGTERM cancels, and not boot's
// `serving`, which outlives the drain: every run hangs off it, so one in flight when the broker
// is asked to stop ends there, before the drain, and leaves its request pending for the person who
// decides it today. A run still before its verdict writes nothing at all; one whose approval the
// stop cuts writes its request.judged row on a context of its own, which lasts until the run's own
// deadline, and at least a second (judge's rowContext), so the write may go on into the drain,
// saying the approval was not applied, unless the approval's own row shows it applied. That is
// the right way round for a judge where it is not for the policy reload — a half-finished reload
// costs a pod stale tags for its drain, while a half-finished run would approve a credential as
// the pod goes away.
func wireJudge(ctx context.Context, cfg config.Config, m *requests.Machine, dispatch *judge.Dispatch) {
	if cfg.JudgeModelURL == "" {
		detail := "none of " + strings.Join(config.JudgeSettings, ", ") + " is set, so every human-tier request waits for the person who decides it today"
		if cfg.PolicyConfiguration.SignInOff {
			detail = "BROKER_SIGNIN=off: no request waits for a person, since every one a person would decide is denied at once, so there is nothing for a judge to decide"
		}
		slog.Info("model judge", "state", "off", "detail", detail)
		return
	}
	account := ciphertoken.NewGoogleAccount(cfg.JudgeModelAudience)
	account.ServiceAccount = cfg.JudgeModelAccount
	runner := judge.New(ctx, judge.Options{
		Policy:     m.Policy,
		Dispatch:   *dispatch,
		Model:      judge.NewModel(cfg.JudgeModelURL, cfg.JudgeModel, cfg.JudgeModelProtocol, account),
		Requests:   m,
		SkipChecks: cfg.JudgeTestSkipChecks,
	})
	m.Judge = runner.Consider
	identity := cmp.Or(account.ServiceAccount, "metadata")
	slog.Info("model judge", "state", "on", "model", cfg.JudgeModel, "protocol", cfg.JudgeModelProtocol,
		"dispatch", redact.URL(cfg.JudgeDispatchURL), "identity", identity, "skip_checks", cfg.JudgeTestSkipChecks)
}

// logPodRegistrars logs, once at boot, what POST /v1/oauth/exchange/pod-sessions admits: how
// many registrar and pod account pairs BROKER_POD_REGISTRARS holds, none being a route that admits
// no registration, and whether BROKER_POD_REGISTRATION_AUDIENCE gives the route a second audience.
// A registrar BROKER_SERVICE_LOGINS does not list cannot call the route, so it registers nothing.
// The boot is not refused over one, since the list may be derived from another source than the
// logins and a refusal would turn a mismatch into an outage; each such registrar gets a WARN line
// naming it instead.
func logPodRegistrars(cfg config.Config, identities identityboot.Boot) {
	slog.Info("pod-session registrars", "entries", len(cfg.PodRegistrars), "registration_audience", identities.PodRegistration != nil)
	for _, registrar := range cfg.PodRegistrars.Registrars() {
		if _, login := cfg.ServiceLogins[registrar]; !login {
			slog.Warn("pod-session registrar cannot log in", "registrar", registrar,
				"detail", "BROKER_POD_REGISTRARS names this account and BROKER_SERVICE_LOGINS does not list it, so it registers no pod")
		}
	}
}

// logIntrospectors logs, once at boot, what BROKER_EXCHANGE_INTROSPECTORS binds: how many exchange
// entries, none being a broker whose every token every listed caller reads back, and a line for
// each bound entry naming its account and the listed accounts that alone read its tokens back, the
// NATS auth service as nats, in the order of the accounts' addresses.
func logIntrospectors(cfg config.Config) {
	slog.Info("introspection bindings", "entries", len(cfg.Introspectors))
	for _, account := range slices.SortedFunc(maps.Keys(cfg.Introspectors), func(a, b identity.Account) int { return strings.Compare(a.Address, b.Address) }) {
		readers := make([]string, len(cfg.Introspectors[account]))
		for i, reader := range cfg.Introspectors[account] {
			readers[i] = reader.Address
			if reader == config.NATSAuthReader() {
				readers[i] = config.NATSAuthReaderWord
			}
		}
		slog.Info("introspection binding", "account", account.Address, "introspectors", strings.Join(readers, " "))
	}
}

// natsIntrospect is the NATS auth service's read of a session's token: provider's introspection
// as the reader config.NATSAuthReader(), so a token whose BROKER_EXCHANGE_INTROSPECTORS entry binds
// it to accounts that leave nats out is answered not live, and refused at the hub, as it is to a
// listed caller its entry does not name. A token bound to none is read as before.
func natsIntrospect(provider *oauth.Provider, metrics *natscallout.Metrics) func(context.Context, string) (oauthwire.Introspection, error) {
	return func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		reading := metrics.Reading(ctx, natscallout.ReadToken)
		return provider.IntrospectReading(ctx, token, config.NATSAuthReader(), func(err error) {
			if errors.Is(err, oauth.ErrStoredClaimMalformed) {
				reading(natscallout.BadRow, nil)
				return
			}
			reading(natscallout.ReadOK, err)
		})
	}
}

// issuerRecordedMessage is logged, at INFO, at each boot of a broker that trusts a Kubernetes
// issuer, followed by name= (none for one bare URL) and url= of the first issuer of
// BROKER_K8S_OIDC_ISSUER, and by credentials= and enrollments=, how many rows of each that issuer
// was written into (recordFirstIssuer).
const issuerRecordedMessage = "broker: kubernetes issuer recorded on rows that recorded none"

// recordFirstIssuer writes the URL of the first of issuers, BROKER_K8S_OIDC_ISSUER's in its order,
// into each Kubernetes row of st that records no issuer (store.Store.RecordFirstIssuer), and logs
// issuerRecordedMessage. Such a row was written by a broker from before migration 0058: before
// this build's first boot, or by an older pod still serving while this build rolls out. It is read
// as the first issuer's (oidc.IssuerName), so writing that issuer's URL into it keeps the issuer
// it is read as when the list is later reordered. A broker told about no cluster writes nothing
// and logs nothing.
func recordFirstIssuer(ctx context.Context, st *store.Store, issuers []oidc.NamedIssuer) error {
	if len(issuers) == 0 {
		return nil
	}
	first := issuers[0]
	credentials, enrollments, err := st.RecordFirstIssuer(ctx, first.URL)
	if err != nil {
		return fmt.Errorf("record the first kubernetes issuer on the rows that record none: %w", err)
	}
	attrs := []any{"url", redact.URL(first.URL), "credentials", credentials, "enrollments", enrollments}
	if first.Name != "" {
		attrs = append([]any{"name", first.Name}, attrs...)
	}
	slog.Info(issuerRecordedMessage, attrs...)
	return nil
}

// serviceNames is every registered service, sorted and each once: BROKER_SERVICES' and
// BROKER_VM_SERVICES'. The policy loader serves a secret whose owner tag names one of them as that
// service's, and refuses any other owner that is not a person. It is the policy descriptor's
// registered_services (config.Config.PolicyConfiguration), the set config.Load's one parse of the
// policy settings resolved (config.LoadPolicyInputs), so the loader and `policy-config descriptor`
// read one registry and cannot disagree.
func serviceNames(cfg config.Config) []string {
	return cfg.PolicyConfiguration.RegisteredServices
}

func issuerKeys(arm oidc.WaitArm) identityboot.KeysFunc {
	return func(ctx context.Context, issuer string) (*oidc.Keys, error) {
		discovery, cancel := context.WithTimeout(ctx, oidc.DiscoveryTimeout)
		defer cancel()
		return oidc.NewKeys(discovery, issuer, oidc.WithWaitArm(arm))
	}
}

// typeMinters registers each type's mint and metadata read together. The metadata answers from
// the same minter's settings what its release would mint without minting it
// (requests.Machine.Minters). Its arguments are the production minters in newRequestMachine; a
// test passes ones aimed at its own endpoints and projected token file, and its own binding of
// each google-service-account, anthropic-federation and userdata secret to the account that minter
// may mint for, which in production is BROKER_SERVICE_ACCOUNT_SECRETS; a minter given no binding at
// all mints no secret of that type. The google-service-account, anthropic-federation and userdata
// minters are pointers: a method value would otherwise copy the credentials each caches away from
// the minter every later mint reads. The Slack login minter is a pointer too: it tracks background
// stores on its instance. The other five are copied, and each Retry and the GitHub App listing
// cache they hold are pointers, so minters given one Retry still draw from its one budget and
// read one cache. The GitHub App minter's KMS is a pointer too, so every copy reuses the one token
// KMS keeps for each App. The github-installations minter takes no setting and calls no endpoint:
// it reads the tokens the secret stores, so it is built here.
func typeMinters(githubApp secrets.GitHubApp, googleLogin secrets.GoogleLogin, googleSession secrets.GoogleSession, azureLogin secrets.AzureLogin, googleServiceAccount *secrets.GoogleServiceAccount, anthropicFederation *secrets.AnthropicFederation, tailscaleFederation secrets.TailscaleFederation, slackLogin *secrets.SlackLogin, userData *secrets.UserData) map[string]requests.TypeMinter {
	installations := secrets.GitHubInstallations{}
	return map[string]requests.TypeMinter{
		policy.TypeGitHubApp:            {Mint: githubApp.Mint, Metadata: githubApp.Metadata},
		policy.TypeGitHubAppKMS:         {Mint: githubApp.MintKMS, Metadata: githubApp.MetadataKMS},
		policy.TypeGitHubInstallations:  {Mint: installations.Mint, Metadata: installations.Metadata},
		policy.TypeGoogleLogin:          {Mint: googleLogin.Mint, Metadata: googleLogin.Metadata},
		policy.TypeGoogleSession:        {Mint: googleSession.Mint, Metadata: googleSession.Metadata},
		policy.TypeAzureLogin:           {Mint: azureLogin.Mint, Metadata: azureLogin.Metadata},
		policy.TypeGoogleServiceAccount: {Mint: googleServiceAccount.Mint, Metadata: googleServiceAccount.Metadata},
		policy.TypeAnthropicFederation:  {Mint: anthropicFederation.Mint, Metadata: anthropicFederation.Metadata},
		policy.TypeTailscaleFederation:  {Mint: tailscaleFederation.Mint, Metadata: tailscaleFederation.Metadata},
		policy.TypeSlackLogin:           {Mint: slackLogin.Mint, Metadata: slackLogin.Metadata},
		policy.TypeUserData:             {Mint: userData.Mint, Metadata: userData.Metadata},
	}
}

// newKMS supplies one lazy Cloud KMS signing client to the GitHub App and Google
// session minters. It connects with the broker pod's Workload Identity credential.
func newKMS() *secrets.KMS {
	return &secrets.KMS{Signers: &kmssign.Client{}}
}

// newGitHubApp is the one GitHub App minter the releases and the App operations share, of github-app
// and github-app-kms secrets alike, so both reach the same GitHub, the stand-in a test names
// included, and reuse kms's tokens: it signs through kms, and for a github-app-kms secret only with
// the key version BROKER_KMS_APP_SECRETS binds to it.
func newGitHubApp(cfg config.Config, retry *secrets.Retry, kms *secrets.KMS) secrets.GitHubApp {
	return secrets.GitHubApp{Base: cfg.AirlockTestGitHubAPIBase, Retry: retry, KMS: kms, KMSKeyVersions: cfg.KMSAppSecrets}
}

// AppOperationUnboundMessage is logged, at WARN, once after boot for each caller of the GitHub App
// operations whose every operation the route would refuse, followed by caller=, which names it and
// why (appOperationsUnresolved). The broker serves all the same.
const AppOperationUnboundMessage = "broker: a caller of the GitHub App operations would be refused every operation"

// appOperationsCheckTimeout bounds the boot check of the App operations' bindings, which reads one
// store value for each binding: sixty of the broker's time units (config.Config.TimeUnit), a minute
// where no test sets BROKER_TEST_SECOND. It runs beside serving, so the bound ends its goroutine
// rather than holding up the start: the AWS SDK sets no limit on waiting for an answer.
func appOperationsCheckTimeout(cfg config.Config) time.Duration {
	return 60 * cfg.TimeUnit()
}

// newAppOperations is the broker's executor of the GitHub App operations (POST
// /v1/github/app-operations): each caller's binding of BROKER_GITHUB_APP_OPERATIONS, read from the
// live policy current and that policy's own store at every operation, and signed and sent by
// githubApp, the releases' GitHub App minter (newGitHubApp). It checks the bindings beside
// serving (checkAppOperations), logging to logger: the check only logs, and a slow store must not
// delay the start of a broker whose sockets are already bound. The check starts once current has
// a set of a committed revision (policy.Current.Activated): a staged process's set serves nothing,
// so every binding would read as unresolved against it.
func newAppOperations(serving context.Context, cfg config.Config, current *policy.Current, githubApp secrets.GitHubApp, logger *slog.Logger) *appops.Executor {
	executor := &appops.Executor{Policy: current, GitHub: githubApp, Bindings: cfg.AppOperations, Log: logger}
	for _, account := range unscopedAppAccounts(cfg) {
		logger.Warn(AppOperationUnscopedMessage, "account", account)
	}
	go func() {
		select {
		case <-current.Activated():
			checkAppOperations(serving, cfg, executor, logger)
		case <-serving.Done():
		}
	}()
	return executor
}

// AppOperationUnscopedMessage is logged, at WARN, once at boot for each account
// unscopedAppAccounts names, followed by account=: the repository scope is opt-in, so such an
// account may ask getRepositoryInstallation about any repository until
// BROKER_GITHUB_APP_REPOSITORIES gives it a list.
const AppOperationUnscopedMessage = "broker: an account may name any repository in its GitHub App operations, since BROKER_GITHUB_APP_REPOSITORIES gives it no list"

// unscopedAppAccounts is each account BROKER_API_ACCOUNTS lists, as it writes it, in order, whose
// caller BROKER_GITHUB_APP_OPERATIONS binds and may make getRepositoryInstallation, and to which
// BROKER_GITHUB_APP_REPOSITORIES gives no repositories.
func unscopedAppAccounts(cfg config.Config) []string {
	var unscoped []string
	for account, entry := range cfg.APIAccounts {
		_, bound := cfg.AppOperations[entry.Name]
		if bound && len(entry.Repositories) == 0 && slices.Contains(api.AppOperationsOf(entry.Name), wire.AppOperationGetRepositoryInstallation) {
			unscoped = append(unscoped, account.Address)
		}
	}
	slices.Sort(unscoped)
	return unscoped
}

// checkAppOperations logs, to logger, each caller appOperationsUnresolved names
// (AppOperationUnboundMessage), reading the bindings within appOperationsCheckTimeout. It writes
// nothing once serving has ended: a read the end of serving cut off is no binding fault.
func checkAppOperations(serving context.Context, cfg config.Config, executor *appops.Executor, logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(serving, appOperationsCheckTimeout(cfg))
	defer cancel()
	unresolved := appOperationsUnresolved(ctx, cfg, executor)
	if serving.Err() != nil {
		return
	}
	for _, caller := range unresolved {
		logger.Warn(AppOperationUnboundMessage, "caller", caller)
	}
}

// appOperationsUnresolved is each caller executor would refuse every operation, by the live policy
// and the store (appops.Executor.Unresolved): a caller name BROKER_API_ACCOUNTS lists that may make
// App operations and that BROKER_GITHUB_APP_OPERATIONS binds to no App, and a binding whose secret
// the policy serves as no GitHub App, the store does not answer, or names another App. None while
// BROKER_GITHUB_APP_OPERATIONS binds no caller: the operations are then not set up at all, and
// dispatch, which every deployment lists, holds them whether or not it is meant to make them.
func appOperationsUnresolved(ctx context.Context, cfg config.Config, executor *appops.Executor) []string {
	if len(cfg.AppOperations) == 0 {
		return nil
	}
	var listed []string
	for _, account := range cfg.APIAccounts {
		if len(api.AppOperationsOf(account.Name)) > 0 {
			listed = append(listed, account.Name)
		}
	}
	return executor.Unresolved(ctx, executor.Policy.Get(), listed)
}

// The sign-in client check's lines (checkSignInClient). Each says that a pass found other than
// what the line before it said, keyed on the check's state and on whether its write failed, never
// on an error's text, as enroll.ServingClock.Run logs its beats: a provider that stays away for a
// day writes one line, not one each clientCheckInterval.
const (
	// clientCheckFailedMessage is logged, at WARN, by a pass that finds a state other than ready
	// and other than the state this message last named since the client was last ready, followed
	// by state=, issuer= and error=.
	clientCheckFailedMessage = "broker: the sign-in client check"
	// clientCheckReadyMessage is logged, at INFO, by a pass that finds the client ready after a
	// clientCheckFailedMessage line, followed by issuer= and was=<the state that line named>.
	clientCheckReadyMessage = "broker: the sign-in client check finds the client ready again"
	// clientCheckUnwrittenMessage is logged, at WARN, by a pass whose write fails when the pass
	// before it wrote, followed by state= and error=.
	clientCheckUnwrittenMessage = "broker: the sign-in client check was not written"
	// clientCheckWrittenMessage is logged, at INFO, by a pass that writes after a pass that logged
	// clientCheckUnwrittenMessage, followed by state=.
	clientCheckWrittenMessage = "broker: the sign-in client check is written again"
)

// clientCheckLog is what the client check last logged, which runClientChecks holds from one pass
// to the next so that a pass logs a change and nothing while nothing changes. Its zero value is a
// check that has logged nothing, which is the same as one that last found the client ready and
// wrote it: a pass that finds that logs nothing.
type clientCheckLog struct {
	// notReady is the state clientCheckFailedMessage last named, and empty when it has named none
	// since the client was last ready.
	notReady oidc.ClientCheck
	// unwritten is whether the last pass's write failed.
	unwritten bool
}

func runClientChecks(ctx context.Context, signIn approval.SignIn, arm oidc.WaitArm, st *store.Store) {
	var logged clientCheckLog
	for {
		checkSignInClient(ctx, signIn, arm, st, &logged)
		select {
		case <-ctx.Done():
			return
		case <-time.After(clientCheckInterval):
		}
	}
}

func checkSignInClient(ctx context.Context, signIn approval.SignIn, arm oidc.WaitArm, st *store.Store, logged *clientCheckLog) {
	check, err := oidc.CheckClient(ctx, signIn.Issuer, signIn.ClientID, signIn.ClientSecret, oidc.WithWaitArm(arm))
	if ctx.Err() != nil {
		return
	}
	switch {
	case check == oidc.ClientCheckReady && logged.notReady != "":
		slog.Info(clientCheckReadyMessage, "issuer", redact.URL(signIn.Issuer), "was", logged.notReady)
		logged.notReady = ""
	case check != oidc.ClientCheckReady && check != logged.notReady:
		slog.Warn(clientCheckFailedMessage, "state", check, "issuer", redact.URL(signIn.Issuer), "error", redact.Error(err, signIn.Issuer))
		logged.notReady = check
	}
	err = st.RecordClientCheck(ctx, string(check), time.Now())
	switch {
	case ctx.Err() != nil:
	case err != nil && !logged.unwritten:
		slog.Warn(clientCheckUnwrittenMessage, "state", check, "error", err)
		logged.unwritten = true
	case err == nil && logged.unwritten:
		slog.Info(clientCheckWrittenMessage, "state", check)
		logged.unwritten = false
	}
}

// endSessionsCommand and versionsCommand are subcommands the broker takes in place of serving;
// the others are `revoke-dispatch-signins` (revokeDispatchSignInsCommand), `old-sessions`
// (oldSessionsCommand, old_sessions.go), `after-restore` (afterRestoreCommand, after_restore.go), `issuer-keys`
// (issuerKeysCommand, issuer_keys.go), `profiles check` (profilesCommand, profilescheck.go),
// `program-records check` (programRecordsCommand, program_records_check.go),
// `approvals count` (approvalsCommand, approvals.go), `policy-config` (policyConfigCommand,
// policyconfig.go), `policy-head` (policyHeadCommand, policyhead.go), `judge-dispatch-check`
// (judgeDispatchCheckCommand, judge_dispatch_check.go), `policy-addresses`
// (policyAddressesCommand, policyaddresses.go) and `policy-activation` (policyActivationCommand,
// policyactivation.go).
const (
	endSessionsCommand = "end-sessions"
	versionsCommand    = "versions"
)

// runSubcommand runs the subcommand args name and answers its exit code. It is every argument
// this binary takes: an unknown name, a missing or malformed argument to a name it knows, is
// refused with 2 and a usage line, never a fall-through to serving. A removed subcommand is
// refused the same way, naming the one that replaced it. The names are few enough that a switch
// reads as one thing, where cmd/dispatch/subcommands.go, with many more, keeps a table.
func runSubcommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	switch args[0] {
	case endSessionsCommand:
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
			fmt.Fprintf(stderr, "broker: usage: broker %s <login>, one login and nothing else\n", endSessionsCommand)
			return 2
		}
		return endSessions(ctx, strings.TrimSpace(args[1]), stdout, stderr)
	case issuerKeysCommand:
		return runIssuerKeys(ctx, args[1:], stdout, stderr)
	case versionsCommand:
		if !noArgument(args, stderr) {
			return 2
		}
		return versions(ctx, stdout, stderr)
	case revokeDispatchSignInsCommand:
		if !noArgument(args, stderr) {
			return 2
		}
		return revokeDispatchSignIns(ctx, stdout, stderr)
	case oldSessionsCommand:
		if !noArgument(args, stderr) {
			return 2
		}
		return oldSessions(ctx, stdout, stderr)
	case afterRestoreCommand:
		if !noArgument(args, stderr) {
			return 2
		}
		return afterRestore(ctx, stdout, stderr)
	case profilesCommand:
		if len(args) < 2 || args[1] != profilesCheckCommand {
			fmt.Fprintln(stderr, profilesCheckUsage)
			return 2
		}
		return runProfilesCheck(args[2:], stdout, stderr)
	case programRecordsCommand:
		if len(args) < 2 || args[1] != programRecordsCheckCommand {
			fmt.Fprintln(stderr, programRecordsCheckUsage)
			return 2
		}
		return runProgramRecordsCheck(args[2:], stdout, stderr)
	case approvalsCommand:
		if len(args) < 2 || args[1] != approvalsCountCommand {
			fmt.Fprintln(stderr, approvalsCountUsage)
			return 2
		}
		return runApprovalsCount(args[2:], stdout, stderr)
	case policyConfigCommand:
		return runPolicyConfig(args[1:], stdout, stderr)
	case policyHeadCommand:
		return runPolicyHead(ctx, args[1:], stdout, stderr)
	case judgeDispatchCheckCommand:
		return runJudgeDispatchCheck(ctx, args[1:], stdout, stderr)
	case policyAddressesCommand:
		return runPolicyAddresses(ctx, args[1:], stdout, stderr)
	case policyActivationCommand:
		return runPolicyActivation(ctx, args[1:], stdout, stderr)
	case removedAirlockCheckCommand:
		fmt.Fprintf(stderr, "broker: %s is removed: the airlock's rules are the kinds of the profiles file now; check that file with broker %s\n",
			removedAirlockCheckCommand, profilesCheckForm)
		return 2
	}
	fmt.Fprintf(stderr, "broker: unknown subcommand %q; the subcommands are %s <login>, %s, %s, %s, %s, %s add|activate <id>|list, %s, %s, %s, %s, %s, %s, %s and %s, and broker with no argument serves\n",
		args[0], endSessionsCommand, versionsCommand, revokeDispatchSignInsCommand, oldSessionsCommand, afterRestoreCommand, issuerKeysCommand, profilesCheckForm, programRecordsCheckForm, approvalsCountForm, policyConfigForm, policyHeadForm, judgeDispatchCheckCommand, policyAddressesForm, policyActivationForm)
	return 2
}

// logEdgeListening logs the edge's bind, BROKER_EDGE_URL and BROKER_EDGE_MACHINE_LOGIN_URL, each URL
// through redact.URL, as the machine login line prints BROKER_MACHINE_LOGIN_URL: neither loader
// refuses a user name, a password or a query, so a credential written into either is not printed.
func logEdgeListening(addr string, cfg *config.Config) {
	slog.Info("broker edge listening", "addr", addr, "url", redact.URL(cfg.EdgeURL),
		"verification_uri", redact.URL(cfg.EdgeMachineLoginURL), "workspace_domains", cfg.WorkspaceDomains())
}

func versions(ctx context.Context, stdout, stderr io.Writer) int {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", versionsCommand, err)
		return 2
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", versionsCommand, err)
		return 2
	}
	defer st.Close()
	check, err := st.CheckVersions(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", versionsCommand, err)
		return 2
	}
	login, err := openLoginDatabase(ctx, cfg, st, nil)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", versionsCommand, err)
		return 2
	}
	defer login.Close()
	loginCheck, err := login.CheckVersions(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "%s: the NATS login's database: %v\n", versionsCommand, err)
		return 2
	}
	check.Write(stdout)
	ok := check.OK()
	if loginCheck.Recorded == 0 {
		fmt.Fprintf(stdout, "versions: %s records no version: the next boot makes the tables of the NATS login that are missing\n", loginCheck.Table)
	} else {
		loginCheck.Write(stdout)
		ok = ok && loginCheck.OK()
	}
	if !ok {
		fmt.Fprintln(stdout, "versions: NOT OK")
		return 1
	}
	fmt.Fprintln(stdout, "versions: ok")
	return 0
}

// endSessions deletes every session login is signed in to the approval page with, wherever and
// whenever it was made, and prints how many it deleted: the operator's way to end one person's
// sign-ins everywhere at once. It runs in any one-off process of the image that has the serving
// broker's settings and a way to its database: an exec into a broker pod where the deployment
// admits one, or a one-off pod, job or container of the image, with BROKER_SIGNIN=off in place of
// the sign-in settings (docs/site/src/content/docs/broker/operate.md, "Running a subcommand").
//
// It reads the same configuration the server does and opens the database the same way, the RDS
// IAM token minter included (openStore), and it binds no listener. It does not migrate: an image
// older than this subcommand cannot be allowed to boot and migrate the database because a
// deployment asked it to end some sessions, so the schema is whatever the servers have already
// applied (cmd/dispatch's subcommands, in cmd/dispatch/subcommands.go, take the opposite view, and
// say why: each of them exists to work on a schema it brings up to date first).
func endSessions(ctx context.Context, login string, stdout, stderr io.Writer) int {
	login = record.CanonicalLogin(login)
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", endSessionsCommand, err)
		return 1
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", endSessionsCommand, err)
		return 1
	}
	defer st.Close()
	ended, err := st.DeleteBrowserSessionsForLogin(ctx, login)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", endSessionsCommand, err)
		return 1
	}
	sessions := "sessions"
	if ended == 1 {
		sessions = "session"
	}
	fmt.Fprintf(stdout, "%s: ended %d %s of %s\n", endSessionsCommand, ended, sessions, login)
	return 0
}
