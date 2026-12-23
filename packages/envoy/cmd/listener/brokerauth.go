package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/redact"
)

// The variables a listener takes broker access tokens on, beside ENVOY_API_TOKEN and the
// ENVOY_OIDC_* pair. They are one group: a listener that names any of them must name the broker,
// an origin and exactly one account identity, since a half-configured credential would otherwise
// be a listener that quietly takes none (resolveListenerBrokerConfig).
const (
	// EnvBrokerURL is the secrets broker's base URL, the origin the RFC 7662 introspection route
	// is asked on. Setting it is what turns the credential on; unset, the listener takes no
	// broker token at all.
	EnvBrokerURL = "ENVOY_AGENT_SECRETS_URL"
	// EnvBrokerAccountTokenFile is the file holding this listener's own projected Kubernetes
	// ServiceAccount token, the bearer each introspection presents. A listener in a pod sets it.
	EnvBrokerAccountTokenFile = "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"
	// EnvBrokerGoogleAudience is the audience this listener's own Google identity token is
	// minted for, read from the Compute Engine metadata server at call time
	// (internal/googleidentity). A listener on a VM, which holds no Kubernetes token, sets this
	// instead.
	EnvBrokerGoogleAudience = "ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE"
	// EnvPublicURL is this listener's own public origin: the absolute http(s) URL, with no path,
	// that a caller reaches /v1 at. A proof's 'htu' is checked against it, or against an origin
	// EnvProofOrigins adds, plus the request's path and never against a forwarded header, so a
	// caller behind a proxy cannot choose the URL its proof names.
	EnvPublicURL = "ENVOY_PUBLIC_URL"
	// EnvProofOrigins is the other origins a caller reaches /v1 at, comma-separated
	// (proofOriginEntries): a client signs the URL it calls, so a listener reached at two names,
	// as while its callers move from one to the other, takes a proof naming either.
	EnvProofOrigins = "ENVOY_PROOF_ORIGINS"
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

func resolveListenerBrokerConfig(getenv func(string) string) (listenerBrokerConfig, error) {
	config := listenerBrokerConfig{
		BrokerURL:        strings.TrimSpace(getenv(EnvBrokerURL)),
		AccountTokenFile: strings.TrimSpace(getenv(EnvBrokerAccountTokenFile)),
		GoogleAudience:   strings.TrimSpace(getenv(EnvBrokerGoogleAudience)),
		Origin:           strings.TrimSpace(getenv(EnvPublicURL)),
	}
	proofOrigins := strings.TrimSpace(getenv(EnvProofOrigins))
	if config.BrokerURL == "" && config.AccountTokenFile == "" && config.GoogleAudience == "" && config.Origin == "" && proofOrigins == "" {
		return listenerBrokerConfig{}, nil
	}
	if config.BrokerURL == "" {
		return listenerBrokerConfig{}, fmt.Errorf("%s is required to take broker access tokens, which %s, %s, %s or %s asks for",
			EnvBrokerURL, EnvBrokerAccountTokenFile, EnvBrokerGoogleAudience, EnvPublicURL, EnvProofOrigins)
	}
	if config.AccountTokenFile != "" && config.GoogleAudience != "" {
		return listenerBrokerConfig{}, fmt.Errorf("%s and %s are two identities to call %s as; set one",
			EnvBrokerAccountTokenFile, EnvBrokerGoogleAudience, EnvBrokerURL)
	}
	if config.AccountTokenFile == "" && config.GoogleAudience == "" {
		return listenerBrokerConfig{}, fmt.Errorf("%s or %s is required when %s is set: the broker resolves the calling service from the identity token each introspection presents",
			EnvBrokerAccountTokenFile, EnvBrokerGoogleAudience, EnvBrokerURL)
	}
	if config.Origin == "" {
		return listenerBrokerConfig{}, fmt.Errorf("%s is required when %s is set: a DPoP proof's target URI is checked against this listener's own origin", EnvPublicURL, EnvBrokerURL)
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
		parsed, err := url.Parse(entry)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
			parsed.Path != "" || parsed.User != nil || strings.ContainsAny(entry, "?#") {
			return nil, fmt.Errorf("%s entry %d of %d is %q (expected an origin: an absolute http(s) URL with no path, query, fragment or user)",
				EnvProofOrigins, i+1, len(entries), redact.URL(entry))
		}
		origins = append(origins, parsed.Scheme+"://"+parsed.Host)
	}
	return origins, nil
}

var errBrokerTokensStarting = errors.New("the listener is still opening the store this credential needs")

type brokerTokens struct {
	config   listenerBrokerConfig
	verifier atomic.Pointer[ciphertoken.Verifier]
	logger   *slog.Logger
}

func newBrokerTokens(config listenerBrokerConfig) *brokerTokens {
	if !config.configured() {
		return nil
	}
	return &brokerTokens{config: config}
}

const spentProofRequestWait = 10 * time.Second

type spentProofOption func(*spentProofOpts)

type spentProofOpts struct {
	requestWait time.Duration
	givesBack   bool
}

func withSpentProofRequestWait(d time.Duration) spentProofOption {
	return func(o *spentProofOpts) {
		if d > 0 {
			o.requestWait = d
		}
	}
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
	opts := spentProofOpts{requestWait: spentProofRequestWait}
	for _, o := range options {
		o(&opts)
	}
	js, err := bus.JetStreamOn(conn, nats.MaxWait(opts.requestWait))
	if err != nil {
		if b == nil {
			return fmt.Errorf("JetStream for the spent-proof bucket %s: %w", bus.DPoPProofBucket, err)
		}
		return fmt.Errorf("%s needs JetStream for the spent-proof bucket %s: %w", EnvBrokerURL, bus.DPoPProofBucket, err)
	}
	kv, err := ensureSpentProofBucket(ctx, conn, js, replicas)
	if b == nil {
		if err != nil {
			return fmt.Errorf("the spent-proof bucket %s, which every listener opens so an edge listener finds it, did not open: %w", bus.DPoPProofBucket, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s needs the spent-proof bucket %s, which this bus did not open: %w", EnvBrokerURL, bus.DPoPProofBucket, err)
	}
	if kv, err = spentProofHandle(kv, opts.givesBack); err != nil {
		return fmt.Errorf("%s: the spent-proof bucket %s: %w", EnvBrokerURL, bus.DPoPProofBucket, err)
	}
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL:        b.config.BrokerURL,
		Account:          b.config.account(),
		Origins:          b.config.origins(),
		Replay:           spentProofs{kv: kv},
		ServesDelegation: true,
		Address:          listenerSourceAddress,
		Logger:           b.logger,
	})
	if err != nil {
		return fmt.Errorf("%s: %w", EnvBrokerURL, err)
	}
	b.verifier.Store(verifier)
	return nil
}

func ensureSpentProofBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, replicas int) (bus.KeyValue, error) {
	return bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{
		Bucket:   bus.DPoPProofBucket,
		TTL:      spentProofRetention,
		Storage:  nats.FileStorage,
		Replicas: replicas,
	})
}

func (b *brokerTokens) verify(r *http.Request) (ciphertoken.Caller, error) {
	verifier := b.verifier.Load()
	if verifier == nil {
		return ciphertoken.Caller{}, errBrokerTokensStarting
	}
	return verifier.Verify(r.Context(), r)
}

// registerGauges registers the broker-token verifier's two gauges on met
// (ciphertoken.RegisterGauges): envoy_listener_broker_token_live_peak and
// envoy_listener_broker_token_cache_capacity. Each writes no sample before the spent-proof bucket
// opens and the verifier is built (open), and a listener that takes no broker token (b nil)
// registers neither.
func (b *brokerTokens) registerGauges(met *metrics.Registry) {
	if b == nil {
		return
	}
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
	kv    bus.KeyValue
	clock clock.Timeouts
}

func spentProofCreateBound() time.Duration { return listenerSendRequestBudget }

func (s spentProofs) clk() clock.Timeouts {
	if s.clock == nil {
		return clock.Real()
	}
	return s.clock
}

// CheckAndSetDPoPProofUsed records a proof as spent and reports whether it already was, which the
// bucket answers by itself: a create of a key that is there is a lost compare-and-swap
// (bus.IsCASConflict), and the key is gone once the bucket's TTL has outlived the proof's window.
// Two listeners creating one key at the same moment therefore see one success and one conflict,
// as two Dispatch pods see one insert and one conflict. A key whose last record is the delete
// marker a release leaves (proofSpend.release), which an edge listener and a listener behind a
// trusted proxy make, is created again over that marker. Both read the bucket from its stream's
// leader, the edge through its client (bus.WithStreamMessageReads) and the other through its
// handle (spentProofHandle), so the create reads the marker from the leader, never from a copy
// that has not applied the release, and writes against the marker's revision. Of two such
// creates the one that loses gets the server's wrong-last-sequence error, the second write's own
// answer, 10071 on a bucket of one copy and 10164 on a replicated one; it is the same answer, that
// another presentation holds the proof (bus.IsCASConflict reads both codes).
//
// The key is the proof's 'jti' and normalized target URI hashed together, for the reason
// Dispatch's store keys on the same two: jkt, nonce and htm only ever widen the key, and this
// store serves one resource server whose proofs all carry an 'ath' the library has already
// checked. It is hashed because a KV key is a NATS subject token, which a 'jti' a caller chose
// and a URI are not (bus.KeyValue refuses the dots and spaces either can hold), and the hash of
// the pair is the same length whatever they were.
//
// exp is not read: it dates the end of one proof's window on the clock of the listener that
// checked it, and every key here lives spentProofRetention, which is that window's longest.
//
// A create this request's own presentation made is written into the request's proofSpend, when
// apiAuth gave it one (withProofSpend), so a 503 the route answers before serving anything can
// give the proof back. Only a create the bucket answered as made is: one that did not answer may
// or may not have landed, and a record the request cannot prove it wrote may be the record of an
// earlier presentation that was served.
func (s spentProofs) CheckAndSetDPoPProofUsed(ctx context.Context, jti, _, _, _, htu string, _ time.Time) (bool, error) {
	sum := sha256.Sum256([]byte(jti + "\x00" + htu))
	key := hex.EncodeToString(sum[:])
	ctx, cancel := clock.WithShownTimeout(s.clk(), ctx, spentProofCreateBound())
	defer cancel()
	revision, _, err := bus.BoundedOn(ctx, s.kv, func() (uint64, error) {
		return s.kv.CreateWithin(ctx, key, nil)
	})
	if bus.IsCASConflict(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("record the spent DPoP proof in %s: %w", bus.DPoPProofBucket, err)
	}
	if spend, ok := ctx.Value(proofSpendKey{}).(*proofSpend); ok {
		*spend = proofSpend{kv: s.kv, key: key, revision: revision}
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
					slog.String("path", w.r.URL.Path),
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

func daemonCaller(r *http.Request) bool {
	caller, proved := brokerCaller(r)
	if !proved || !caller.LegionStatus || caller.ProjectScope != ciphertoken.ProjectScopeNamed || len(caller.Projects) != 1 {
		return false
	}
	project := caller.Projects[0]
	return project != "" && caller.Session == ciphertoken.LegionDaemonSessionPrefix+project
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
		slog.String("path", r.URL.Path))
	return fmt.Sprintf("this access token acts as session %s, so it may not act as %s", caller.Session, session)
}

func registryWriteBySession(r *http.Request, logger *logging.Logger) string {
	caller, ok := brokerCaller(r)
	if !ok {
		return ""
	}
	logger.Warn("listener: broker token of a session writes the Legion agent registry",
		slog.String("token_session", caller.Session),
		slog.String("path", r.URL.Path))
	return fmt.Sprintf("this access token acts as session %s, and a secrets-broker access token may not write the Legion agent registry", caller.Session)
}
