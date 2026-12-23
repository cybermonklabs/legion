package ciphertoken

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/handler/rfc9449"
	"authelia.com/provider/oauth2/token/jose"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/weborigin"
)

var (
	ErrNotPresented      = errors.New("brokertoken: the request presents no access token under the DPoP scheme")
	ErrNotActive         = errors.New("brokertoken: the broker answered that the token is not live")
	ErrProofInvalid      = errors.New("brokertoken: the DPoP proof did not verify")
	ErrKeyMismatch       = errors.New("brokertoken: the DPoP proof's key is not the key the token is bound to")
	ErrBrokerUnreachable = errors.New("brokertoken: the broker could not be reached")
	ErrRateLimited       = errors.New("brokertoken: too many introspections from this source address")
	ErrNotASession       = errors.New("brokertoken: the access token is not a session's credential")
)

const AffirmativeCacheTTL = 5 * time.Second

const AffirmativeCacheSize = 4096

var DefaultAddressLimit = ratelimit.Limit{Every: 200 * time.Millisecond, Burst: 20}

const (
	ProofClockSkew = time.Minute
	ProofLifespan  = time.Second
)

var proofAlgorithms = []jose.SignatureAlgorithm{jose.ES256}

var proofAlgorithmNames = func() []string {
	names := make([]string, 0, len(proofAlgorithms))
	for _, algorithm := range proofAlgorithms {
		names = append(names, string(algorithm))
	}
	return names
}()

type Caller struct {
	Session       string
	Person        string
	PersonPod     bool
	SandboxUID    string
	BoxMachine    string
	KeyThumbprint string `json:"-"`
	Service       string
	Projects      []string
	ProjectScope  string
	Consented     []string
	SignIn        string
	ReadOnly      bool
	ResultsOnly   bool
	CI            *oauthwire.Run
	Held          bool
	NotHeldUntil  time.Time
	ApproveOnly   bool
	Delegated     bool
	ActingSession string
	Approve       bool
	Cut           time.Time
	LegionStatus  bool
	IssueCreate   bool
}

type Options struct {
	BrokerURL         string
	Account           Account
	Origins           []string
	Replay            rfc9449.DPoPReplayStorage
	Address           func(r *http.Request) string
	HTTP              *http.Client
	WaitArm           WaitArm
	AddressLimit      ratelimit.Limit
	Now               func() time.Time
	Logger            *slog.Logger
	ServesReadOnly    bool
	ServesResults     bool
	ServesApproveOnly bool
	ServesDelegation  bool
}

type Verifier struct {
	brokerURL string
	account   Account
	origins   []proofOrigin
	http      *http.Client
	strategy  *rfc9449.DefaultStrategy
	address   func(r *http.Request) string
	addresses *ratelimit.Keyed
	cache     *answerCache
	flight    singleflight.Group
	now       func() time.Time
	logger    *slog.Logger
	arm       WaitArm

	servesReadOnly    bool
	servesResults     bool
	servesApproveOnly bool
	servesDelegation  bool
}

type proofOrigin struct {
	url  *url.URL
	host string
	tls  *tls.ConnectionState
}

func New(options Options) (*Verifier, error) {
	if options.BrokerURL == "" {
		return nil, errors.New("brokertoken: the broker URL is required")
	}
	if options.Account == nil {
		return nil, errors.New("brokertoken: the account token reader is required")
	}
	if options.Replay == nil {
		return nil, errors.New("brokertoken: the DPoP replay store is required")
	}
	if options.Address == nil {
		return nil, errors.New("brokertoken: the source address function is required")
	}
	if len(options.Origins) == 0 {
		return nil, errors.New("brokertoken: at least one origin is required")
	}
	origins := make([]proofOrigin, len(options.Origins))
	for i, raw := range options.Origins {
		origin, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("brokertoken: the origin %q does not parse: %w", raw, err)
		}
		if (origin.Scheme != "http" && origin.Scheme != "https") || origin.Host == "" || origin.Path != "" {
			return nil, fmt.Errorf("brokertoken: the origin %q must be an absolute http(s) URL with no path", raw)
		}
		origins[i] = proofOrigin{url: origin, host: weborigin.WithoutDefaultPort(origin.Scheme, origin.Host)}
		if origin.Scheme == "https" {
			origins[i].tls = &tls.ConnectionState{}
		}
	}
	limit := options.AddressLimit
	if limit == (ratelimit.Limit{}) {
		limit = DefaultAddressLimit
	}
	client := options.HTTP
	if client == nil {
		client = &http.Client{Timeout: introspectTimeout}
		if options.WaitArm != nil {
			client = &http.Client{}
		}
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Verifier{
		brokerURL: strings.TrimRight(options.BrokerURL, "/"),
		account:   options.Account,
		origins:   origins,
		http:      client,
		arm:       options.WaitArm,
		strategy:  rfc9449.NewDefaultStrategy(proofConfig{}, withoutNonces{options.Replay}),
		address:   options.Address,
		addresses: ratelimit.NewKeyed(limit),
		cache:     newAnswerCache(),
		now:       now,
		logger:    logger,

		servesReadOnly:    options.ServesReadOnly,
		servesResults:     options.ServesResults,
		servesApproveOnly: options.ServesApproveOnly,
		servesDelegation:  options.ServesDelegation,
	}, nil
}

func (v *Verifier) RetryAfter() time.Duration { return v.addresses.Every() }

func Presented(r *http.Request) (string, bool) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, oauth2.DPoPAccessToken) || token == "" {
		return "", false
	}
	return token, true
}

func (v *Verifier) Verify(ctx context.Context, r *http.Request) (Caller, error) {
	caller, _, err := v.VerifyKeptUntil(ctx, r)
	return caller, err
}

// VerifyKeptUntil is Verify, answering beside the caller when the remembered answer its decision
// read ends: AffirmativeCacheTTL from that answer's introspection, or the token's own 'exp' where
// that comes first, or the zero time where the verifier kept nothing (a full cache). The end may
// have passed by the time it returns, as where the proof's spend outlasted it, and it answers that
// end all the same: a Dispatch socket whose upgrade finds it passed asks the broker afresh before
// it opens (api.brokerTokenActor, brokerTokenLiveAtUpgrade). It reaches the broker and spends the
// source address's bucket only where Verify does.
func (v *Verifier) VerifyKeptUntil(ctx context.Context, r *http.Request) (Caller, time.Time, error) {
	token, entry, caller, err := v.live(ctx, r, true)
	if err != nil {
		return Caller{}, time.Time{}, err
	}
	answer := entry.answer
	signed := v.atOrigin(r, v.originFor(r))
	if _, err := v.strategy.ValidateResourceAccess(ctx, signed, token, answer.Thumbprint, false); err != nil {
		return Caller{}, time.Time{}, v.refused(err, signed, answer.Thumbprint)
	}
	caller.KeyThumbprint = answer.Thumbprint
	return caller, entry.until, nil
}

func (v *Verifier) Lapsed(caller Caller) bool {
	return !caller.Held && !caller.NotHeldUntil.IsZero() && !caller.NotHeldUntil.After(v.now())
}

func (v *Verifier) LiveUntil(ctx context.Context, r *http.Request) (Caller, time.Time, error) {
	_, entry, caller, err := v.live(ctx, r, false)
	if err != nil {
		return Caller{}, time.Time{}, err
	}
	return caller, expiryOf(entry.answer), nil
}

func (v *Verifier) LiveKeptUntil(ctx context.Context, r *http.Request) (Caller, time.Time, error) {
	_, entry, caller, err := v.live(ctx, r, false)
	if err != nil {
		return Caller{}, time.Time{}, err
	}
	return caller, entry.until, nil
}

func (v *Verifier) live(ctx context.Context, r *http.Request, spend bool) (string, cachedAnswer, Caller, error) {
	token, ok := Presented(r)
	if !ok {
		return "", cachedAnswer{}, Caller{}, ErrNotPresented
	}
	entry, err := v.known(ctx, r, token, spend)
	if err != nil {
		return "", cachedAnswer{}, Caller{}, err
	}
	if expiry := expiryOf(entry.answer); !expiry.IsZero() && !expiry.After(v.now()) {
		return "", cachedAnswer{}, Caller{}, ErrNotActive
	}
	caller, err := sessionCaller(entry.answer, v.servesReadOnly, v.servesResults, v.servesApproveOnly, v.servesDelegation)
	if err != nil {
		return "", cachedAnswer{}, Caller{}, err
	}
	return token, entry, caller, nil
}

func SessionCaller(answer Introspection) (Caller, error) {
	return sessionCaller(answer, false, false, false, false)
}

func sessionCaller(answer Introspection, servesReadOnly, servesResults, servesApproveOnly, servesDelegation bool) (Caller, error) {
	if !answer.Active {
		return Caller{}, ErrNotActive
	}
	if answer.Thumbprint == "" {
		return Caller{}, ErrKeyMismatch
	}
	shape, run := shapeOf(answer)
	named := oauthwire.BaseProjectScope(answer.ProjectScope) == ProjectScopeNamed
	jobScope := answer.ProjectScope == ProjectScopeNamed || answer.ProjectScope == ProjectScopePublic
	cut, cutErr := cutOf(answer)
	if answer.Session == "" || (answer.Person == "" && answer.Service == "") || answer.ClientID != ExchangeClientID ||
		shape == shapeNotASession || (shape == shapeReadOnly && !servesReadOnly) ||
		(shape == shapeResults && !servesResults) || (shape == shapeApproveOnly && !servesApproveOnly) ||
		(shape == shapeDelegated && !servesDelegation) ||
		(named && len(answer.Projects) > 1) ||
		(named && answer.Person == "" && len(answer.Projects) == 0 && !oauthwire.AccountSubject.MatchString(answer.Service)) ||
		(answer.Person == "" && len(answer.Projects) > 0 && !jobScope && shape != shapeDelegated) ||
		oauthwire.ValidProjects(answer.Projects) != nil || cutErr != nil {
		return Caller{}, ErrNotASession
	}
	return callerOf(answer, shape, run, cut), nil
}

func (v *Verifier) known(ctx context.Context, r *http.Request, token string, spend bool) (cachedAnswer, error) {
	key := sha256.Sum256([]byte(token))
	if entry, ok := v.cache.lookup(key, v.now()); ok {
		return entry, nil
	}
	flight := string(key[:])
	entry, err := v.join(ctx, r, token, key, flight, spend)
	if !spend && errors.Is(err, ErrRateLimited) {
		entry, err = v.join(ctx, r, token, key, flight+unspentFlight, false)
	}
	return entry, err
}

const unspentFlight = "/unspent"

func (v *Verifier) join(ctx context.Context, r *http.Request, token string, key [sha256.Size]byte, flight string, spend bool) (cachedAnswer, error) {
	if err := ctx.Err(); err != nil {
		return cachedAnswer{}, fmt.Errorf("%w: %w", ErrBrokerUnreachable, err)
	}
	results := v.flight.DoChan(flight, func() (shared any, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				stack := debug.Stack()
				v.logger.Error("ciphertoken: a broker token's introspection panicked",
					"panic", fmt.Sprint(recovered), "stack", string(stack))
				err = fmt.Errorf("%w: the introspection panicked: %v\n%s", ErrBrokerUnreachable, recovered, stack)
			}
		}()
		if entry, ok := v.cache.lookup(key, v.now()); ok {
			return entry, nil
		}
		giveBack := func(time.Time) {}
		if spend {
			back, ok := v.addresses.TakeAt(v.address(r), v.now())
			if !ok {
				return cachedAnswer{}, ErrRateLimited
			}
			giveBack = back
		}
		answer, err := v.introspect(context.WithoutCancel(ctx), token)
		if err != nil {
			return cachedAnswer{}, err
		}
		var until time.Time
		if answer.Active {
			giveBack(v.now())
			until = v.cache.remember(key, answer, v.now())
		}
		return cachedAnswer{answer: answer, until: until}, nil
	})
	select {
	case res := <-results:
		if res.Err != nil {
			return cachedAnswer{}, res.Err
		}
		return res.Val.(cachedAnswer), nil
	case <-ctx.Done():
		return cachedAnswer{}, fmt.Errorf("%w: %w", ErrBrokerUnreachable, ctx.Err())
	}
}

func (v *Verifier) originFor(r *http.Request) *proofOrigin {
	if len(v.origins) > 1 {
		if target, err := url.Parse(claimedTarget(r.Header.Get("DPoP"))); err == nil {
			host := weborigin.WithoutDefaultPort(target.Scheme, target.Host)
			for i := range v.origins {
				origin := &v.origins[i]
				if strings.EqualFold(target.Scheme, origin.url.Scheme) && strings.EqualFold(host, origin.host) {
					return origin
				}
			}
		}
	}
	return &v.origins[0]
}

func claimedTarget(proof string) string {
	_, rest, found := strings.Cut(proof, ".")
	if !found {
		return ""
	}
	payload, _, found := strings.Cut(rest, ".")
	if !found {
		return ""
	}
	decoded, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return ""
	}
	var claims struct {
		Target string `json:"htu"`
	}
	if json.Unmarshal(decoded, &claims) != nil {
		return ""
	}
	return claims.Target
}

func (v *Verifier) atOrigin(r *http.Request, origin *proofOrigin) *http.Request {
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host, out.Host = origin.url.Scheme, origin.url.Host, origin.url.Host
	out.TLS = origin.tls
	out.Header.Del("X-Forwarded-Proto")
	out.Header.Del("X-Forwarded-Host")
	return out
}

func (v *Verifier) refused(err error, signed *http.Request, boundJKT string) error {
	if errors.Is(err, oauth2.ErrServerError) {
		return fmt.Errorf("brokertoken: check the DPoP proof: %w", err)
	}
	if proof, parseErr := rfc9449.ParseProof(signed.Header.Get("DPoP"), proofAlgorithms); parseErr == nil && proof.Thumbprint != boundJKT {
		return ErrKeyMismatch
	}
	return fmt.Errorf("%w: %s", ErrProofInvalid, oauth2.ErrorToRFC6749Error(err).HintField)
}

type proofConfig struct{}

func (proofConfig) GetDPoPAllowedJWSAlgorithms(context.Context) []string {
	return proofAlgorithmNames
}

func (proofConfig) GetDPoPClockSkew(context.Context) time.Duration     { return ProofClockSkew }
func (proofConfig) GetDPoPProofLifespan(context.Context) time.Duration { return ProofLifespan }

func (proofConfig) GetDPoPNonceLifespan(context.Context) time.Duration { return 0 }

type withoutNonces struct {
	rfc9449.DPoPReplayStorage
}

var errNoNonces = errors.New("brokertoken: Dispatch issues no DPoP nonce")

func (withoutNonces) CreateDPoPNonce(context.Context, string, time.Time) error { return errNoNonces }

func (withoutNonces) IsDPoPNonceValid(context.Context, string) (bool, error) {
	return false, errNoNonces
}
