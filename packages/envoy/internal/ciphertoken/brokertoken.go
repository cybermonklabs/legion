// Package ciphertoken decides a caller that presents an access token the secrets broker issued,
// under the RFC 9449 DPoP scheme: Authorization: DPoP <token> with a DPoP: proof header.
//
// Deciding such a caller is two checks. The broker is asked what the token is (RFC 7662
// introspection, IntrospectPath), and the caller is held to the key that token is bound to (RFC
// 9449 Section 7.1, which the library's own resource check performs). Neither check is Dispatch's
// alone — the Envoy listener takes the same one — so this package lives outside
// internal/dispatch and reaches Dispatch only through the interfaces in Options.
//
// What it does not do is write the reasons down for a browser: Verify answers one of the
// sentinels below and whoever mounts it turns each into a status, and the wait a broker's 503
// named (RetryAfter) into its own Retry-After.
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

// The outcomes a caller has to tell apart. None of them carries the token presented.
var (
	// ErrNotPresented is a request carrying no token under the DPoP scheme. Whoever mounts this
	// check decides a request by the credential it presents, so this is reached only by a caller
	// that routed one here without a token.
	ErrNotPresented = errors.New("brokertoken: the request presents no access token under the DPoP scheme")
	// ErrNotActive is the broker answering that the token is not live: unknown, revoked or
	// expired. The caller is refused; the answer is never remembered.
	ErrNotActive = errors.New("brokertoken: the broker answered that the token is not live")
	// ErrProofInvalid is a proof that did not meet the RFC 9449 Section 4.3 criteria: a bad
	// signature, a method or target URI that is not this request's, an 'iat' outside the window,
	// a missing or wrong 'ath', or a proof already spent (a replay).
	ErrProofInvalid = errors.New("brokertoken: the DPoP proof did not verify")
	// ErrKeyMismatch is a sound proof signed by a key that is not the one the token is bound to,
	// which is what makes a stolen token useless. A live token the broker bound to no key at all
	// is refused here too: no proof can be the key it does not have.
	ErrKeyMismatch = errors.New("brokertoken: the DPoP proof's key is not the key the token is bound to")
	// ErrBrokerUnreachable is an introspection that produced no answer: a transport failure, a
	// status the broker does not answer a sound request with, a body that does not decode, or
	// Dispatch's own account token unread. It is not a refusal — a caller told its token was
	// refused would discard a token that may be live — so whoever mounts this check answers 503
	// and the caller comes back, after the wait the broker's 503 named where it named one
	// (RetryAfter).
	ErrBrokerUnreachable = errors.New("brokertoken: the broker could not be reached")
	// ErrRateLimited is a source address with no introspection left in its bucket
	// (DefaultAddressLimit). Nothing was asked of the broker.
	ErrRateLimited = errors.New("brokertoken: too many introspections from this source address")
	// ErrNotASession is a live token that is not a session's credential: the broker's answer
	// names no session, or names neither a person nor a service, or the token was issued to a
	// client other than the exchange every Dispatch access token comes from (ExchangeClientID);
	// or its project scope and its OAuth scope together are no shape this verifier serves, which
	// shapeNotASession lists and shapeOf decides, a cut that is not an RFC 3339 time among them
	// (cutOf); or a read-only, a results or an approve-only token was presented to a verifier
	// built without its switch (Options); or its list of projects is one no exchange mints: a
	// named list of two or more, a named list of none that names no person and no account, a list
	// of one or more beside a service under any scope but the two a job's token carries (named
	// and public), or a list that is not at most oauthwire.MaxProjects project keys, sorted, each
	// once. A machine login's own access token is exactly that — the credential a dev box holds
	// to ask the broker for other credentials, DPoP-bound and perfectly live, for which no
	// exchange ever decided a session, a person or a project scope — and so is any other token
	// the broker issued for something other than acting as a session. Whoever mounts this check
	// acts as the session a token names, so a token that names none is refused here rather than
	// admitted for a request body to name one in its place.
	//
	// A token that names a service and no person is a session's credential only in the shapes
	// shapeOf and sessionCaller admit: a machine's under the scope person, naming no project; an
	// account entry's under the scope named, naming its account and no project; a job's under
	// the scope named, naming exactly one project; a job's under the scope public, naming 0 to
	// oauthwire.MaxProjects private projects; and, to a verifier that serves one (below), a
	// read-only token, the read entry's or one narrowed from either of the first two. Each other
	// shape of such a token is refused.
	//
	// The scope is refused for the same reason it is read at all: it says what Projects means,
	// so a word this package does not know is a token it cannot read rather than one that names
	// no project. Reading an unknown scope as unscoped would hand its caller every project the
	// moment the broker learns a new word, which is the one mistake a check deciding what a
	// credential covers must not make.
	//
	// A limited token is refused by every verifier whose service did not ask for it (Options), and
	// a word that limits a token beside a project scope that writes is refused by every verifier,
	// the switches or not (shapeNotASession). The broker mints none of the latter, and a token
	// that holds such a word is one its broker meant to limit, so reading it by its project scope
	// alone would let it write: a limited token fails closed.
	//
	// A confirmed box sign-in's token, the scope person approve under the project scope person,
	// is an ordinary session's token and needs no switch; every other token holding approve but
	// the approve-only token, which needs Options.ServesApproveOnly, is refused by every verifier.
	ErrNotASession = errors.New("brokertoken: the access token is not a session's credential")
)

// AffirmativeCacheTTL is how long one live token's introspection answer is reused, so a caller
// sending many requests asks the broker about its token a few times a minute rather than once a
// request.
//
// Five seconds is sized against the broker's budget. The broker spends one source-address bucket
// for its whole account-authenticated class before it verifies anything — a burst of 200 and 50 a
// second per broker process (internal/cipher/api/limits.go, DefaultAccountLimit) — and that one
// bucket is shared with the approval relays a person's click produces, so introspection has to
// stay well under it or a flood of checks would refuse a person their own approval. With
// single-flight in front, and while the cache keeps each answer, one Dispatch pod's sustained
// introspection rate is its distinct live tokens divided by this window: under 128 live tokens
// that is under 26 a second, half the bucket's refill and a fifth of its burst, leaving the relays
// theirs. Verifier.known says when the cache keeps no answer. The address bucket
// (DefaultAddressLimit) does not hold that rate down: a live token's introspection gives back the
// request it took (Verifier.known).
//
// Shortening it costs broker requests in that proportion; lengthening it leaves a revoked token
// accepted for longer, which is the other half of the trade and why the window is seconds. It may
// never pass ten minutes, the longest Dispatch may keep a broker answer
// (internal/dispatch/api's TestDispatchKeepsABrokerAnswerTenMinutesAtMost).
//
// The window runs from the broker's answer, not from revocation. An answer is remembered when
// its introspection completes. An introspection already in flight when the broker ends a token
// may take up to introspectTimeout to complete. A revoked broker token, a read-only one included,
// therefore stops resolving within ten seconds of revocation: this five-second window plus the
// five-second introspectTimeout. This bounds token resolution, not when an open socket closes:
// the end of this window does not itself close a socket. Dispatch checks each live socket and
// each document socket every second (api.Deps.CredentialCheck), and the check at a kept answer's
// end asks the broker again (LiveKeptUntil) and waits at most one check more for its answer. A
// not-live answer closes the socket as a revoke (a live socket 1008), and no answer by then closes
// it as an admission that ended (a live socket 4001, reason "credential expired"), on which its
// client reopens it at once and the reopened upgrade asks the broker afresh. So the socket closes
// within about six seconds of a revoke when the broker answers at once, and at most about 11
// seconds after it.
const AffirmativeCacheTTL = 5 * time.Second

// AffirmativeCacheSize bounds how many answers are remembered at once, so a flood of distinct
// live tokens cannot grow the cache without bound. It is far above the live tokens one pod sees —
// one per running agent session — and an answer that does not fit is simply not remembered, which
// costs that token an introspection and nothing else.
const AffirmativeCacheSize = 4096

// DefaultAddressLimit is the introspection bucket each source address (Options.Address) has of
// its own: a burst of 20 and five a second, per process. Each introspection takes one request from
// it before it is sent, and which of them give that request back is Verifier.known's rule.
//
// Taking the request before the call is the rule INFRA-228 wrote down
// (docs/solutions/best-practices/a-route-that-verifies-before-it-limits-lets-a-stranger-spend-your-upstream-INFRA-228.md):
// a check that costs an upstream call is work an unauthenticated caller can make you do, so the
// bucket is spent before the call and not inside the handler after it. The budget being guarded
// is the broker's account-class bucket, which a person's approval relay shares.
//
// The residual that best practice records stands here too: the bucket is per process, so a fleet
// of N pods allows N times this, and a flood spread over many addresses still reaches the broker.
// What bounds that overall is the broker's own bucket refusing Dispatch 429, which is
// ErrBrokerUnreachable rather than a refusal of anyone's token.
var DefaultAddressLimit = ratelimit.Limit{Every: 200 * time.Millisecond, Burst: 20}

// ProofClockSkew and ProofLifespan are the window a proof's 'iat' must fall in: the library
// accepts a proof from ProofClockSkew before its 'iat' until ProofLifespan plus ProofClockSkew
// after it. They are the broker's own figures — BROKER_PROOF_SKEW_SECONDS' default of a minute
// and the one second internal/cipher/oauth sets as the library's lifespan — so a client whose
// proofs the broker accepts is not refused here for its clock.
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

// Caller retains the authenticated subject and the token's operation limits, including read-only,
// results-only, approve-only and delegated authority, so a service can enforce those limits.
// It also carries the legion-status and issue-create scopes and a Dispatch sign-in's Consented
// scope set. It never carries the token.
type Caller struct {
	Session       string
	Person        string
	PersonPod     bool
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

// Options is what a Verifier needs. BrokerURL, Account, Origins, Replay and Address are required.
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

// Verifier decides callers presenting a broker-issued DPoP token. It is safe for concurrent use
// and is built once per process.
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

// New builds a Verifier, refusing options it cannot serve a single request with rather than
// failing one request at a time: a missing dependency, no origin at all, and an origin that is
// not an absolute http(s) origin are all deployment errors.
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

// RetryAfter is how long a source address waits for its next introspection, for the Retry-After
// an ErrRateLimited answer carries.
func (v *Verifier) RetryAfter() time.Duration { return v.addresses.Every() }

// Presented reports the access token r carries under the DPoP scheme, and whether it carries one
// at all. A bearer token is not one: RFC 9449 Section 7.2 refuses a DPoP-bound token presented
// under any other scheme, and whoever mounts this check routes a Bearer request to the credential
// that owns that scheme.
//
// The header is read here rather than through rfc9449.AccessTokenFromRequest, which this would
// otherwise be a line of: for a request not under the DPoP scheme that helper falls back to
// RFC 6750's other two places for a token, and a request carrying no Authorization header at all
// — a browser's, under its session cookie — reaches the form one, which costs
// r.ParseMultipartForm. A check asked whether such a request is this credential would consume
// the body of every multipart upload that is not. The scheme comparison below is the helper's
// own, case insensitive as RFC 9110 Section 11.1 requires of an auth scheme.
func Presented(r *http.Request) (string, bool) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, oauth2.DPoPAccessToken) || token == "" {
		return "", false
	}
	return token, true
}

// Verify decides the caller of r. It asks the broker what the presented token is — answering an
// affirmative answer from its cache while that answer is good — and then holds the caller to the
// key that token is bound to, through the library's own RFC 9449 resource check.
//
// Its error is one of the sentinels above, and the Caller it answers is only ever one the broker
// called live and whose proof verified.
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
	return caller, entry.until, nil
}

// Lapsed reports whether caller, a Caller this verifier answered, is not held and its NotHeldUntil
// is set and not after this verifier's clock: the deadline an IAP deployment's Dispatch put on its
// answer that the person is not held has passed, so whether they may still act cannot be read,
// and each reader refuses the caller as unavailable rather than serving it. A held caller is never
// lapsed: it is refused as held. The verifier's clock is the one its cache keeps the answer by, so
// a kept answer and a fresh one are judged alike.
func (v *Verifier) Lapsed(caller Caller) bool {
	return !caller.Held && !caller.NotHeldUntil.IsZero() && !caller.NotHeldUntil.After(v.now())
}

// LiveUntil is Verify without the proof check: the broker's answer alone, cached or fresh, and the
// instant that answer says the token stops being live, its 'exp', or the zero time when the broker
// named none.
//
// It is for a connection that outlives the request that opened it and whose caller has to keep
// resolving while it is open, where the opening request's proof already authenticated the caller:
// the listener's relay socket (cmd/listener, relay_socket.go). Dispatch's document and live sockets
// ask LiveKeptUntil, its twin that answers when the kept answer ends (api.brokerTokenStillLive). A
// proof is single use by its 'jti' and 'htu', so presenting that one again is a replay and would
// close a sound connection; what is left to ask of an open connection is whether the token is
// still live, which is this. Nothing admits a caller through it. A connection reads the instant to
// tell a token whose life ended from one the broker ended early, since both answer ErrNotActive
// once they are over and only the first was due: the relay socket closes the one for a fresh trade
// at once and the other as a refusal.
//
// Unlike Verify, it spends nothing of the source address's bucket: its caller is a connection
// whose opening request Verify admitted with its proof, which spent the bucket then, and which
// asks again at an interval its own process sets (the relay socket's 20 s check of at most
// relaySocketMaxPerListener sockets). Charging it would let a stranger who empties the bucket of
// an address, which every client behind one load balancer shares, close every connection opened
// from it.
func (v *Verifier) LiveUntil(ctx context.Context, r *http.Request) (Caller, time.Time, error) {
	_, entry, caller, err := v.live(ctx, r, false)
	if err != nil {
		return Caller{}, time.Time{}, err
	}
	return caller, expiryOf(entry.answer), nil
}

// LiveKeptUntil is LiveUntil, answering when the verifier's remembered answer ends (or the zero
// time when the answer was not remembered, for instance on a full cache) instead of the token's
// own 'exp'. It spends nothing of the source address's bucket.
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
	caller, err := sessionCaller(entry.answer, v.servesReadOnly, v.servesResults, v.servesApproveOnly, v.servesDelegation)
	if err != nil {
		return "", cachedAnswer{}, Caller{}, err
	}
	return token, entry, caller, nil
}

// SessionCaller keeps every limited-token switch off because the NATS auth service has no
// route policy for those tokens. Whoever calls it checks the proof against answer.Thumbprint.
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

// GetDPoPNonceLifespan is read only where a nonce is minted (DefaultStrategy.NewDPoPNonce), which
// this package never calls, so it names no window.
func (proofConfig) GetDPoPNonceLifespan(context.Context) time.Duration { return 0 }

type withoutNonces struct {
	rfc9449.DPoPReplayStorage
}

var errNoNonces = errors.New("brokertoken: Dispatch issues no DPoP nonce")

func (withoutNonces) CreateDPoPNonce(context.Context, string, time.Time) error { return errNoNonces }

func (withoutNonces) IsDPoPNonceValid(context.Context, string) (bool, error) {
	return false, errNoNonces
}
