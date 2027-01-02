package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	EnvBrokerURL              = "ENVOY_AGENT_SECRETS_URL"
	EnvBrokerAccountTokenFile = "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"
	EnvBrokerGoogleAudience   = "ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE"
	EnvPublicURL              = "ENVOY_PUBLIC_URL"
	EnvProofOrigins           = "ENVOY_PROOF_ORIGINS"
)

type listenerBrokerConfig struct {
	BrokerURL        string
	AccountTokenFile string
	GoogleAudience   string
	Origin           string
	ProofOrigins     []string
}

func (c listenerBrokerConfig) origins() []string {
	origins := []string{strings.TrimSuffix(c.Origin, "/")}
	for _, origin := range c.ProofOrigins {
		if !slices.ContainsFunc(origins, func(taken string) bool { return strings.EqualFold(taken, origin) }) {
			origins = append(origins, origin)
		}
	}
	return origins
}

func (c listenerBrokerConfig) configured() bool { return c.BrokerURL != "" }

func (c listenerBrokerConfig) account() ciphertoken.Account {
	if c.AccountTokenFile != "" {
		return ciphertoken.NewAccountToken(EnvBrokerAccountTokenFile, c.AccountTokenFile)
	}
	return ciphertoken.NewGoogleAccount(c.GoogleAudience)
}

func readBrokerSettings(getenv func(string) string) listenerBrokerConfig {
	return listenerBrokerConfig{
		BrokerURL:        strings.TrimSpace(getenv(EnvBrokerURL)),
		AccountTokenFile: strings.TrimSpace(getenv(EnvBrokerAccountTokenFile)),
		GoogleAudience:   strings.TrimSpace(getenv(EnvBrokerGoogleAudience)),
		Origin:           strings.TrimSpace(getenv(EnvPublicURL)),
	}
}

func resolveListenerBrokerConfig(getenv func(string) string) (listenerBrokerConfig, error) {
	config := readBrokerSettings(getenv)
	proofOrigins := strings.TrimSpace(getenv(EnvProofOrigins))
	if config.BrokerURL == "" && config.AccountTokenFile == "" && config.GoogleAudience == "" && config.Origin == "" && proofOrigins == "" {
		return listenerBrokerConfig{}, nil
	}
	if config.BrokerURL == "" {
		return listenerBrokerConfig{}, fmt.Errorf("%s is required to take broker access tokens, which %s, %s, %s or %s asks for",
			EnvBrokerURL, EnvBrokerAccountTokenFile, EnvBrokerGoogleAudience, EnvPublicURL, EnvProofOrigins)
	}
	if parsed, err := url.Parse(config.BrokerURL); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return listenerBrokerConfig{}, fmt.Errorf("%s=%q (expected an absolute http(s) URL)", EnvBrokerURL, redact.URL(config.BrokerURL))
	}
	if err := cipheraddr.New(config.BrokerURL).RefuseProxiedLocalhost(EnvBrokerURL); err != nil {
		return listenerBrokerConfig{}, err
	}
	if config.AccountTokenFile != "" && config.GoogleAudience != "" {
		return listenerBrokerConfig{}, fmt.Errorf("%s and %s are two identities to call %s as; set one",
			EnvBrokerAccountTokenFile, EnvBrokerGoogleAudience, EnvBrokerURL)
	}
	if config.AccountTokenFile == "" && config.GoogleAudience == "" {
		return listenerBrokerConfig{}, fmt.Errorf("%s or %s is required when %s is set: the broker resolves the calling service from the identity token each introspection presents",
			EnvBrokerAccountTokenFile, EnvBrokerGoogleAudience, EnvBrokerURL)
	}
	if config.Origin == "" && proofOrigins == "" && admitsServices(getenv) {
		return listenerBrokerConfig{}, nil
	}
	if config.Origin == "" {
		return listenerBrokerConfig{}, fmt.Errorf("%s is required when %s is set: a DPoP proof's target URI is checked against this listener's own origin. Only a listener with an ENVOY_OIDC_ISSUER or an ENVOY_OIDC_GOOGLE_AUDIENCE, and no %s, goes without it: it takes no broker token, and asks there whether the pods and accounts of its callers have ended",
			EnvPublicURL, EnvBrokerURL, EnvProofOrigins)
	}
	var err error
	if config.ProofOrigins, err = proofOriginEntries(proofOrigins); err != nil {
		return listenerBrokerConfig{}, err
	}
	return config, nil
}

func proofOriginEntries(value string) ([]string, error) {
	if value == "" {
		return nil, nil
	}
	entries := strings.Split(value, ",")
	origins := make([]string, 0, len(entries))
	for i, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("%s entry %d of %d is empty", EnvProofOrigins, i+1, len(entries))
		}
		origin, ok := originOf(entry)
		if !ok {
			return nil, fmt.Errorf("%s entry %d of %d is %q (expected an origin: an absolute http(s) URL with no path, query, fragment or user)",
				EnvProofOrigins, i+1, len(entries), redact.URL(entry))
		}
		origins = append(origins, origin)
	}
	return origins, nil
}

func originOf(value string) (string, bool) {
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
		parsed.Path != "" || parsed.User != nil || strings.ContainsAny(value, "?#") {
		return "", false
	}
	return parsed.Scheme + "://" + parsed.Host, true
}

var errBrokerTokensStarting = errors.New("the listener is still opening the store this credential needs")

type brokerTokens struct {
	config   listenerBrokerConfig
	verifier atomic.Pointer[ciphertoken.Verifier]
	logger   *slog.Logger

	untold     *metrics.Counter
	saidUntold sync.Once

	proofs   *spentProofs
	replicas int
	options  []spentProofOption
}

func newBrokerTokens(config listenerBrokerConfig) *brokerTokens {
	if !config.configured() {
		return nil
	}
	return &brokerTokens{config: config}
}

const spentProofRequestWait = 10 * time.Second

var brokerTokenGiveUpBuild string

type spentProofOption func(*spentProofOpts)

type spentProofOpts struct {
	requestWait time.Duration
	givesBack   bool
	http        *http.Client
}

func withSpentProofRequestWait(d time.Duration) spentProofOption {
	return func(o *spentProofOpts) {
		if d > 0 {
			o.requestWait = d
		}
	}
}

func withBrokerTokenHTTP(client *http.Client) spentProofOption {
	return func(o *spentProofOpts) { o.http = client }
}

func withProofsGivenBack(givesBack bool) spentProofOption {
	return func(o *spentProofOpts) { o.givesBack = givesBack }
}

func spentProofHandle(kv bus.KeyValue, givesBack bool) (bus.KeyValue, error) {
	if !givesBack {
		return kv, nil
	}
	return kv.ReadingFromLeader()
}

func (b *brokerTokens) open(ctx context.Context, conn *nats.Conn, replicas int, options ...spentProofOption) error {
	kv, err := b.openProofs(ctx, conn, replicas, options...)
	if err != nil || b == nil {
		return err
	}
	var opts spentProofOpts
	for _, o := range options {
		o(&opts)
	}
	arm := listenerDeadlineWaitArm("brokerTokenGiveUpBuild", brokerTokenGiveUpBuild)
	httpClient := opts.http
	if httpClient == nil && arm != nil {
		httpClient = &http.Client{Transport: &http.Transport{}}
	}
	proofs := newSpentProofs(kv)
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL:           b.config.BrokerURL,
		Account:             b.config.account(),
		Origins:             b.config.origins(),
		Replay:              proofs,
		ServesDelegation:    true,
		AsksCurrentProjects: true,
		AsksStoredPath:      true,
		ServesSession:       servesSession,
		ServesUntold:        b.servesUntold,
		Address:             listenerSourceAddress,
		HTTP:                httpClient,
		WaitArm:             arm,
		Now:                 relayTokenNow(),
		Logger:              b.logger,
	})
	if err != nil {
		return fmt.Errorf("%s: %w", EnvBrokerURL, err)
	}
	b.proofs, b.replicas, b.options = proofs, replicas, options
	b.verifier.Store(verifier)
	return nil
}

func (b *brokerTokens) openProofs(ctx context.Context, conn *nats.Conn, replicas int, options ...spentProofOption) (bus.KeyValue, error) {
	opts := spentProofOpts{requestWait: spentProofRequestWait}
	for _, o := range options {
		o(&opts)
	}
	js, err := bus.JetStreamOn(conn, nats.MaxWait(opts.requestWait))
	if err != nil {
		if b == nil {
			return bus.KeyValue{}, fmt.Errorf("JetStream for the spent-proof bucket %s: %w", bus.DPoPProofBucket, err)
		}
		return bus.KeyValue{}, fmt.Errorf("%s needs JetStream for the spent-proof bucket %s: %w", EnvBrokerURL, bus.DPoPProofBucket, err)
	}
	kv, err := ensureSpentProofBucket(ctx, conn, js, replicas)
	if b == nil {
		if err != nil {
			return bus.KeyValue{}, fmt.Errorf("the spent-proof bucket %s, which every listener opens so an edge listener finds it, did not open: %w", bus.DPoPProofBucket, err)
		}
		return kv, nil
	}
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("%s needs the spent-proof bucket %s, which this bus did not open: %w", EnvBrokerURL, bus.DPoPProofBucket, err)
	}
	if kv, err = spentProofHandle(kv, opts.givesBack); err != nil {
		return bus.KeyValue{}, fmt.Errorf("%s: the spent-proof bucket %s: %w", EnvBrokerURL, bus.DPoPProofBucket, err)
	}
	return kv, nil
}

func (b *brokerTokens) reconnect(ctx context.Context, conn *nats.Conn) error {
	if b.proofs.handle.Load().Conn() == conn {
		return nil
	}
	kv, err := b.openProofs(ctx, conn, b.replicas, b.options...)
	if err != nil {
		return err
	}
	b.proofs.handle.Store(&kv)
	return nil
}

func (b *brokerTokens) follow(ctx context.Context, client *bus.Client, logger *logging.Logger) {
	if b == nil {
		return
	}
	hookOpenedStore(ctx, client, logger, "spent-proof bucket", b.proofs.handle.Load().Conn(), b.reconnect)
}

func ensureSpentProofBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, replicas int) (bus.KeyValue, error) {
	return bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{
		Bucket:   bus.DPoPProofBucket,
		TTL:      spentProofRetention,
		Storage:  nats.FileStorage,
		Replicas: replicas,
	})
}

var (
	servingMethods = map[string]string{subscribeRoute: http.MethodPost, relaySocketPattern: http.MethodGet}

	servingRoutes = func() *http.ServeMux {
		routes := http.NewServeMux()
		for pattern := range servingMethods {
			routes.Handle(pattern, http.NotFoundHandler())
		}
		return routes
	}()
)

func servesSession(r *http.Request) bool {
	_, pattern := servingRoutes.Handler(r)
	method, serves := servingMethods[pattern]
	return serves && r.Method == method
}

const servesUntoldMetric = "envoy_listener_serves_untold_total"

func (b *brokerTokens) servesUntold() {
	b.untold.Inc()
	b.saidUntold.Do(func() {
		cmp.Or(b.logger, slog.Default()).Warn("listener: the auth service does not let this listener's account say which sessions it is about to serve, so a session without a mail path keeps none while this listener serves it; it is logged once and counted on " + servesUntoldMetric)
	})
}

func (b *brokerTokens) verify(r *http.Request) (ciphertoken.Verified, error) {
	verifier := b.verifier.Load()
	if verifier == nil {
		return ciphertoken.Verified{}, errBrokerTokensStarting
	}
	return verifier.VerifyHeld(r.Context(), r)
}

var errCheckWaitCredentialRefused = errors.New("the broker credential no longer authorizes this wait")

func (b *brokerTokens) recheckWaitCredential(ctx context.Context, r *http.Request, admitted ciphertoken.Caller) error {
	verifier := b.verifier.Load()
	if verifier == nil {
		return errBrokerTokensStarting
	}
	current, err := verifier.RecheckCurrent(ctx, r, admitted.KeyThumbprint)
	if err != nil {
		if errors.Is(err, ciphertoken.ErrNotActive) || errors.Is(err, ciphertoken.ErrNotASession) ||
			errors.Is(err, ciphertoken.ErrKeyMismatch) || errors.Is(err, ciphertoken.ErrNotPresented) {
			return fmt.Errorf("%w: %w", errCheckWaitCredentialRefused, err)
		}
		return err
	}
	if current.Held {
		return fmt.Errorf("%w: membership is held", errCheckWaitCredentialRefused)
	}
	if !sameCheckWaitBrokerCaller(current, admitted) {
		return fmt.Errorf("%w: caller or rights changed", errCheckWaitCredentialRefused)
	}
	return nil
}

func sameCheckWaitBrokerCaller(current, admitted ciphertoken.Caller) bool {
	if !slices.Equal(current.Projects, admitted.Projects) || !slices.Equal(current.Consented, admitted.Consented) {
		return false
	}
	current.Projects, admitted.Projects = nil, nil
	current.Consented, admitted.Consented = nil, nil
	for _, caller := range []*ciphertoken.Caller{&current, &admitted} {
		caller.NotHeldUntil, caller.ProjectsCheckedAt = time.Time{}, 0
		caller.StoredPath, caller.StoredPathPlace, caller.OnlyPath = "", nil, ""
		caller.PathProblem, caller.PathInstall, caller.ListDiffers = "", "", ""
	}
	return reflect.DeepEqual(current, admitted)
}

func (b *brokerTokens) registerMetrics(met *metrics.Registry) {
	if b == nil {
		return
	}
	b.untold = met.NewCounter(servesUntoldMetric,
		"Registrations and relay sockets that this listener could not tell the auth service of before it served them, since its account lacks the right, counted once for each question to the auth service")
	b.untold.Declare()
	ciphertoken.RegisterGauges(met, "envoy_listener", "this listener", b.verifier.Load)
}

func (b *brokerTokens) retryAfter() int {
	if verifier := b.verifier.Load(); verifier != nil {
		return ratelimit.RetryAfterSeconds(verifier.RetryAfter())
	}
	return 1
}

func (b *brokerTokens) describe() string {
	if b == nil {
		return ""
	}
	identity := "google audience " + b.config.GoogleAudience
	if b.config.AccountTokenFile != "" {
		identity = "the projected token " + EnvBrokerAccountTokenFile + " names"
	}
	described := "broker tokens at " + redact.URL(b.config.BrokerURL) + " as " + identity
	if len(b.config.ProofOrigins) > 0 {
		described += ", their proofs naming " + EnvPublicURL + " or " + strings.Join(b.config.ProofOrigins, " or ")
	}
	return described
}

func listenerSourceAddress(r *http.Request) string {
	if address, ok := r.Context().Value(callerAddressKey{}).(string); ok {
		return address
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

const spentProofRetention = 2*ciphertoken.ProofClockSkew + ciphertoken.ProofLifespan + time.Minute

type spentProofs struct {
	handle atomic.Pointer[bus.KeyValue]
	clock  clock.Timeouts
}

func newSpentProofs(kv bus.KeyValue) *spentProofs {
	s := &spentProofs{}
	s.handle.Store(&kv)
	return s
}

func spentProofCreateBound() time.Duration { return listenerSendRequestBudget }

func (s *spentProofs) clk() clock.Timeouts {
	if s.clock == nil {
		return clock.Real()
	}
	return s.clock
}

func (s *spentProofs) CheckAndSetDPoPProofUsed(ctx context.Context, jti, _, _, _, htu string, _ time.Time) (bool, error) {
	kv := *s.handle.Load()
	sum := sha256.Sum256([]byte(jti + "\x00" + htu))
	key := hex.EncodeToString(sum[:])
	ctx, cancel := clock.WithShownTimeout(s.clk(), ctx, spentProofCreateBound())
	defer cancel()
	revision, _, err := bus.BoundedOn(ctx, kv, func() (uint64, error) {
		return kv.CreateWithin(ctx, key, nil)
	})
	err = kv.ExpectedEmptyRefusal(key, err)
	if bus.IsCASConflict(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("record the spent DPoP proof in %s: %w", bus.DPoPProofBucket, err)
	}
	if spend, ok := ctx.Value(proofSpendKey{}).(*proofSpend); ok {
		*spend = proofSpend{kv: kv, key: key, revision: revision}
	}
	return false, nil
}

const proofReleaseBudget = time.Second

type proofSpend struct {
	kv       bus.KeyValue
	key      string
	revision uint64
}

type proofSpendKey struct{}

func withProofSpend(ctx context.Context, spend *proofSpend) context.Context {
	return context.WithValue(ctx, proofSpendKey{}, spend)
}

func (s *proofSpend) release(ctx context.Context) error {
	if s.key == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), proofReleaseBudget)
	defer cancel()
	_, _, err := bus.BoundedOn(ctx, s.kv, func() (struct{}, error) {
		return struct{}{}, s.kv.DeleteWithin(ctx, s.key, jetstream.LastRevision(s.revision))
	})
	s.key = ""
	return err
}

type proofReleasingWriter struct {
	http.ResponseWriter
	r       *http.Request
	spend   *proofSpend
	logger  *logging.Logger
	decided bool
}

func (w *proofReleasingWriter) WriteHeader(status int) {
	if !w.decided && status >= http.StatusOK {
		w.decided = true
		if status == http.StatusServiceUnavailable {
			if err := w.spend.release(w.r.Context()); err != nil {
				w.logger.Warn("listener: a 503 could not give its request's DPoP proof back; the load balancer's retry of it is refused as a replay",
					requestPath(w.r),
					slog.String("error", err.Error()))
			}
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *proofReleasingWriter) Write(body []byte) (int, error) {
	w.decided = true
	return w.ResponseWriter.Write(body)
}

func (w *proofReleasingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.decided = true
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (w *proofReleasingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type brokerCallerKey struct{}

func withBrokerCaller(ctx context.Context, caller ciphertoken.Caller) context.Context {
	return context.WithValue(ctx, brokerCallerKey{}, caller)
}

func brokerCaller(r *http.Request) (ciphertoken.Caller, bool) {
	caller, ok := r.Context().Value(brokerCallerKey{}).(ciphertoken.Caller)
	return caller, ok
}

func withBrokerTokenExpires(ctx context.Context, expires time.Time) context.Context {
	return withVerifiedCredentialExpires(ctx, expires)
}

func brokerTokenExpires(r *http.Request) (time.Time, bool) {
	return verifiedCredentialExpires(r)
}

func daemonCaller(r *http.Request) bool {
	return provedDaemonProject(r) != ""
}

func provedDaemonProject(r *http.Request) string {
	caller, proved := brokerCaller(r)
	if !proved || !caller.LegionStatus || caller.ProjectScope != ciphertoken.ProjectScopeNamed || len(caller.Projects) != 1 {
		return ""
	}
	project := caller.Projects[0]
	if project == "" || caller.Session != ciphertoken.LegionDaemonSessionPrefix+project {
		return ""
	}
	return project
}

func daemonSendsAsItself(r *http.Request, item contracts.Envelope) bool {
	caller, _ := brokerCaller(r)
	return daemonCaller(r) && item.SourceSession == caller.Session
}

func sessionNotBound(r *http.Request, logger *logging.Logger, session string) string {
	caller, ok := brokerCaller(r)
	if !ok || session == "" || caller.Session == session {
		return ""
	}
	logger.Warn("listener: broker token acts as another session",
		slog.String("token_session", caller.Session),
		slog.String("request_session", session),
		requestPath(r))
	return fmt.Sprintf("this access token acts as session %s, so it may not act as %s", caller.Session, session)
}

func registryWriteRule(r *http.Request, policy legionKeyPolicy, logger *logging.Logger) (refusal, project string) {
	caller, ok := brokerCaller(r)
	if !ok {
		if !decideLegionKey(policy, false).refuses() {
			return "", ""
		}
		logger.Warn("listener: a caller without a broker token writes the Legion agent registry",
			requestPath(r))
		return legionRegistryRefusal, ""
	}
	if daemonCaller(r) {
		if project := legionclaim.ProjectToken(caller.Projects[0]); project != "" {
			return "", project
		}
		logger.Warn("listener: broker token of a Legion daemon of no Legion project writes the Legion agent registry",
			slog.String("token_session", caller.Session),
			requestPath(r))
		return fmt.Sprintf("this access token is the Legion daemon of project %s, which has no Legion project token, so it may not write the Legion agent registry", caller.Projects[0]), ""
	}
	logger.Warn("listener: broker token of a session writes the Legion agent registry",
		slog.String("token_session", caller.Session),
		requestPath(r))
	return fmt.Sprintf("this access token acts as session %s, and a secrets-broker access token may not write the Legion agent registry", caller.Session), ""
}
