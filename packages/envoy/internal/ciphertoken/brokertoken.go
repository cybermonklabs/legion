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
	"slices"
	"strings"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/handler/rfc9449"
	"authelia.com/provider/oauth2/token/jose"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/internal/weborigin"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var (
	ErrNotPresented      = errors.New("brokertoken: the request presents no access token under the DPoP scheme")
	ErrNotActive         = errors.New("brokertoken: the broker answered that the token is not live")
	ErrProofInvalid      = errors.New("brokertoken: the DPoP proof did not verify")
	ErrKeyMismatch       = errors.New("brokertoken: the DPoP proof's key is not the key the token is bound to")
	ErrBrokerUnreachable = errors.New("brokertoken: the broker could not be reached")

	ErrStandingLapsed error = &narrowerError{"brokertoken: the broker's answer that the token's person is not held has passed its deadline", ErrBrokerUnreachable}

	ErrRateLimited = errors.New("brokertoken: too many introspections from this source address")

	ErrExpiring error = &narrowerError{"brokertoken: the token expires within the broker's margin, so its answer holds for no time", ErrNotActive}

	ErrNotASession = errors.New("brokertoken: the access token is not a session's credential")
)

type narrowerError struct {
	text  string
	broad error
}

func (e *narrowerError) Error() string { return e.text }

func (e *narrowerError) Unwrap() error { return e.broad }

const CacheCapacity = 44_000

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

// Caller is who presents a token, as the broker's answer names them. StoredPath, StoredPathPlace, OnlyPath,
// PathProblem, PathInstall and ListDiffers are the answer's members of the same names
// (oauthwire.Introspection), "" and nil from a verifier that does not ask for them and from a broker
// built before them.
type Caller struct {
	Session    string
	Person     string
	PersonPod  bool
	SandboxUID string
	// Instance is the answer's member of the same name (oauthwire.Introspection): the instance an
	// OIDC issuer's token named, for which the broker registered the session, "" for every other
	// token.
	Instance      string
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
	// NotHeldUntil describes the broker's answer and times nothing here: the broker counts the
	// answer's validity no later than it, and an answer whose not-held deadline the broker's hold
	// gate judged passed (oauthwire.NotHeldUntilPassed) holds for no time, which every check
	// answers ErrStandingLapsed (Exhausted).
	NotHeldUntil      time.Time
	ApproveOnly       bool
	Delegated         bool
	PriorRegistration *oauthwire.PriorRegistration
	ActingSession     string
	DeploysOnly       bool
	Approve           bool
	Cut               time.Time
	LegionStatus      bool
	IssueCreate       bool
	StoredPath        string
	StoredPathPlace   *int64
	OnlyPath          string
	PathProblem       string
	PathInstall       string
	ListDiffers       string

	IssuedProjects    []string
	ProjectsCheckedAt int64

	// Authority is what the token may do, in the values that its trade answered and that its session states to the
	// role service. It is nil for a token of a login that no exchange decided, and from a broker that does not say it.
	Authority *native.TokenAnswer `json:"-"`

	// SessionHeldByAnother is the answer's member of that name. A kept answer can be older than a
	// handover of the session's name, whichever way the name went, so a holder of this Caller asks
	// the broker again (RecheckCurrent) before it decides by it.
	SessionHeldByAnother bool
}

// Options are what New makes a Verifier with. AsksStoredPath has each introspection that decides a
// request ask for the stored mail path of the token's session.
//
// ServesSession reports whether its holder is about to serve the token's session for a request, which
// the introspection of that request then tells the broker (oauthwire.FormServes). Only an answer to a
// question with that word decides such a request, and the word goes out only once the request's proof
// is checked (VerifyHeld). The checks of a request that was admitted before
// (LiveUntil, LiveKeptUntil, RecheckCurrent) never say it. It needs AsksStoredPath. ServesUntold is
// called for each such request that the broker answered only without the word, since the holder's
// account may not say it.
type Options struct {
	BrokerURL    string
	Account      Account
	Origins      []string
	Replay       rfc9449.DPoPReplayStorage
	Address      func(r *http.Request) string
	HTTP         *http.Client
	WaitArm      WaitArm
	AddressLimit ratelimit.Limit
	// No deadline is ever an instant the broker wrote: an answer's 'exp' and not_held_until
	// describe it and time nothing.
	Now                 func() time.Time
	Logger              *slog.Logger
	ServesReadOnly      bool
	ServesResults       bool
	ServesApproveOnly   bool
	ServesDelegation    bool
	ServesDeploys       bool
	AsksStoredPath      bool
	AsksCurrentProjects bool
	ServesSession       func(r *http.Request) bool
	ServesUntold        func()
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
	keys      tokenKeys
	flight    singleflight.Group
	now       func() time.Time
	logger    *slog.Logger
	// elapsed is the clock each answer's deadline is measured on: the time since began, a
	// monotonic reading where Options.Now is time.Now. An answer's deadline is the reading taken
	// as its introspection is sent plus its validity (introspect, known).
	elapsed func() time.Duration
	// began is Options.Now's reading as New ran, which turns a deadline back into an instant on
	// that clock (LiveKeptUntil) with no second reading that a moving clock could split.
	began time.Time
	arm   WaitArm

	servesReadOnly      bool
	servesResults       bool
	servesApproveOnly   bool
	servesDelegation    bool
	servesDeploys       bool
	asksStoredPath      bool
	asksCurrentProjects bool
	servesSession       func(r *http.Request) bool
	servesUntold        func()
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
	if options.ServesSession != nil && !options.AsksStoredPath {
		return nil, errors.New("brokertoken: a verifier that serves sessions must ask for their stored path")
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
		client = &http.Client{Transport: NewTransport()}
	}
	arm := options.WaitArm
	if arm == nil {
		arm = context.WithTimeout
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	began := now()
	return &Verifier{
		brokerURL: strings.TrimRight(options.BrokerURL, "/"),
		account:   options.Account,
		origins:   origins,
		http:      redirects.Refused(client),
		arm:       arm,
		strategy:  rfc9449.NewDefaultStrategy(proofConfig{}, withoutNonces{options.Replay}),
		address:   options.Address,
		addresses: ratelimit.NewKeyed(limit),
		cache:     newAnswerCache(CacheCapacity),
		keys:      tokenKeys{capacity: CacheCapacity},
		now:       now,
		logger:    logger,
		elapsed:   func() time.Duration { return now().Sub(began) },
		began:     began,

		servesReadOnly:      options.ServesReadOnly,
		servesResults:       options.ServesResults,
		servesApproveOnly:   options.ServesApproveOnly,
		servesDelegation:    options.ServesDelegation,
		servesDeploys:       options.ServesDeploys,
		asksStoredPath:      options.AsksStoredPath,
		asksCurrentProjects: options.AsksCurrentProjects,
		servesSession:       options.ServesSession,
		servesUntold:        options.ServesUntold,
	}, nil
}

const (
	keptConnections = 1024
	sendableAgain   = "Idempotency-Key"
)

var goTransport = http.DefaultTransport.(*http.Transport)

// NewTransport is the transport of a Verifier's questions to the broker: Go's default one, which keeps
// two open connections to a host, with room for keptConnections. A question past the kept ones opens a
// connection of its own, which costs a handshake and holds a port for a minute after the close. Go's
// default is read as the process starts, since a test binary can put a transport of another type in its
// place (testtransport.Install).
//
// A broker that stops closes its kept connections, also under a question that has just gone out on one.
// The transport asks such a question again on another connection only where the request has an entry
// sendableAgain, since it is a POST. An entry without a value puts no header on the wire.
func NewTransport() *http.Transport {
	transport := goTransport.Clone()
	transport.MaxIdleConns, transport.MaxIdleConnsPerHost = keptConnections, keptConnections
	return transport
}

func (v *Verifier) RetryAfter() time.Duration { return v.addresses.Every() }

func (v *Verifier) LivePeak() int { return v.cache.livePeak() }
func Presented(r *http.Request) (string, bool) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, oauth2.DPoPAccessToken) || token == "" {
		return "", false
	}
	return token, true
}

func (v *Verifier) Verify(ctx context.Context, r *http.Request) (Caller, error) {
	verified, err := v.VerifyHeld(ctx, r)
	return verified.Caller, err
}

// Verified is a caller Verify decided with the answer it decided on, which VerifyHeld hands a
// holder that runs a step of its own before it admits the caller, to hold that step to the
// answer's deadline (Recheck), or a holder that reads the token's expiry from that answer
// (Expires) in place of asking the broker again within the request.
type Verified struct {
	Caller Caller
	kept   timedAnswer
	// askedAgain says Verify already asked the broker again for an answer that ran out at the proof.
	askedAgain bool
}

// Expires is the token's expiry as the answer v was decided on names it, and the zero time where
// that answer names none: the instant LiveUntil answers for that answer.
func (v Verified) Expires() time.Time { return expiryOf(v.kept.answer) }

// VerifyHeld is Verify for a holder that needs the answer it decided the caller on. One runs a
// step of its own between deciding the caller and admitting it, such as Dispatch's record of the
// session the caller names (core.recordSessionToken), which can wait on a lock, and checks that
// answer's deadline once more after its step (Recheck). Another reads the token's expiry from that
// answer (Expires), such as the listener's relay socket upgrade, and asks the broker nothing more.
//
// A request that serves its session goes another way (verifyServing).
func (v *Verifier) VerifyHeld(ctx context.Context, r *http.Request) (Verified, error) {
	if v.asksFor(r) == asksServing {
		return v.verifyServing(ctx, r)
	}
	kept, caller, err := v.live(ctx, r, true, asksAll)
	if err != nil {
		return Verified{}, err
	}
	key := kept.answer.Thumbprint
	if err := v.prove(ctx, r, key); err != nil {
		return Verified{}, err
	}
	// The answer passed live's check, so it holds for a while (ValidFor above 0): an answer of no
	// time never does. So this check fails only for an answer that ran out while the proof was
	// checked (errRanOut).
	ranOut := kept.check(v.elapsed()) != nil
	if ranOut {
		if kept, caller, err = v.live(ctx, r, true, asksAll); err != nil {
			return Verified{}, err
		}
		if kept.answer.Thumbprint != key {
			return Verified{}, ErrKeyMismatch
		}
	}
	caller.KeyThumbprint = key
	return Verified{Caller: caller, kept: kept, askedAgain: ranOut}, nil
}

// verifyServing says to the broker that the session is served only once the request's proof is checked,
// since the broker stores the session's path on that word. The proof is checked against the key that the
// broker named for the token before, which is the token's for good, so a token whose key the verifier
// remembers asks once. The question for a key that it does not remember asks for the key alone: the broker
// asks Dispatch about the person's projects once for the answer that decides, and an answer from Dispatch
// that it kept can count for less.
//
// The verifier forgets the key where the proof or the question that decides fails. A token that has ended
// would else have a proof stored at each request, before its refusal: the check stores a proof before it
// compares the proof's key and token.
func (v *Verifier) verifyServing(ctx context.Context, r *http.Request) (Verified, error) {
	token, ok := Presented(r)
	if !ok {
		return Verified{}, ErrNotPresented
	}
	hashed := sha256.Sum256([]byte(token))
	key, known := v.keys.of(hashed)
	if !known {
		named, _, err := v.live(ctx, r, true, asksKey)
		if err != nil {
			return Verified{}, err
		}
		key = named.answer.Thumbprint
		v.keys.remember(hashed, key)
	}
	verified, err := v.serveProved(ctx, r, key)
	if err != nil {
		v.keys.forget(hashed)
	}
	return verified, err
}

func (v *Verifier) serveProved(ctx context.Context, r *http.Request, key string) (Verified, error) {
	if err := v.prove(ctx, r, key); err != nil {
		return Verified{}, err
	}
	kept, caller, err := v.live(ctx, r, true, asksServing)
	if err != nil {
		return Verified{}, err
	}
	if kept.answer.Thumbprint != key {
		return Verified{}, ErrKeyMismatch
	}
	caller.KeyThumbprint = key
	return Verified{Caller: caller, kept: kept}, nil
}

func (v *Verifier) prove(ctx context.Context, r *http.Request, key string) error {
	token, _ := Presented(r)
	signed := v.atOrigin(r, v.originFor(r))
	if _, err := v.strategy.ValidateResourceAccess(ctx, signed, token, key, false); err != nil {
		return v.refused(err, signed, key)
	}
	return nil
}

func (v *Verifier) asksFor(r *http.Request) asks {
	if v.servesSession != nil && v.servesSession(r) {
		return asksServing
	}
	return asksAll
}

func (v *Verifier) Recheck(ctx context.Context, r *http.Request, verified Verified) (Caller, time.Time, error) {
	err := verified.kept.check(v.elapsed())
	if err == nil {
		return verified.Caller, v.began.Add(verified.kept.deadline), nil
	}
	if verified.askedAgain {
		return Caller{}, time.Time{}, err
	}
	fresh, caller, err := v.live(ctx, r, true, v.asksFor(r))
	if err != nil {
		return Caller{}, time.Time{}, err
	}
	if fresh.answer.Thumbprint != verified.kept.answer.Thumbprint {
		return Caller{}, time.Time{}, ErrKeyMismatch
	}
	caller.KeyThumbprint = fresh.answer.Thumbprint
	return caller, v.began.Add(fresh.deadline), nil
}

// RecheckCurrent asks the broker about the token of an already authenticated request. It
// checks the bound key without spending the same proof again or reading a cached answer.
func (v *Verifier) RecheckCurrent(ctx context.Context, r *http.Request, keyThumbprint string) (Caller, error) {
	token, ok := Presented(r)
	if !ok {
		return Caller{}, ErrNotPresented
	}
	if keyThumbprint == "" {
		return Caller{}, ErrKeyMismatch
	}
	answer, sent, err := v.introspect(ctx, token, asksAll)
	if err != nil {
		return Caller{}, err
	}
	caller, err := sessionCaller(answer, v.servesReadOnly, v.servesResults, v.servesApproveOnly, v.servesDelegation, v.servesDeploys)
	if err != nil {
		return Caller{}, err
	}
	if answer.Thumbprint != keyThumbprint {
		return Caller{}, ErrKeyMismatch
	}
	validFor, err := ValidFor(answer)
	if err != nil {
		return Caller{}, err
	}
	kept := timedAnswer{answer: answer, deadline: sent + validFor}
	if err := kept.check(v.elapsed()); err != nil {
		return Caller{}, err
	}
	caller.KeyThumbprint = answer.Thumbprint
	return caller, nil
}

func (v *Verifier) LiveUntil(ctx context.Context, r *http.Request) (Caller, time.Time, error) {
	kept, caller, err := v.live(ctx, r, false, asksAll)
	if err != nil {
		return Caller{}, time.Time{}, err
	}
	return caller, expiryOf(kept.answer), nil
}

func (v *Verifier) LiveKeptUntil(ctx context.Context, r *http.Request) (Caller, time.Time, error) {
	kept, caller, err := v.live(ctx, r, false, asksAll)
	if err != nil {
		return Caller{}, time.Time{}, err
	}
	caller.KeyThumbprint = kept.answer.Thumbprint
	return caller, v.began.Add(kept.deadline), nil
}

// The deadline is checked here, once the answer is in hand: whether this request opened the
// flight that introspected, waited on that flight and resumed when it ended, or found the answer
// in the cache, it is held to the one deadline the flight's send set, which neither the answer's
// arrival nor the request's own arrival moves. It is checked at the reading known took after the
// answer reached this request (read): after the cache lookup, which may wait on the cache's lock,
// or after this request resumed from the flight. An outer cache hit always passes it, since known
// checks that same reading before returning the hit and takes the flight path otherwise. A flight
// answer, whether from an introspection or from the flight's own cache hit, is checked against the
// fresh reading each caller takes after resuming from the flight; one that ran out by then is
// never asked for again within the request (Exhausted). Only this package's own reading of the
// answer runs between that reading and the check, and it waits on nothing. Only Verify, or Recheck
// after a holder's own step, calls live a second time in a request: once for an answer that passed
// this check and ran out since, and once more for a request that serves its session, whose first
// question was for its token's key alone. Each such answer is held to this same check.
func (v *Verifier) live(ctx context.Context, r *http.Request, spend bool, what asks) (timedAnswer, Caller, error) {
	token, ok := Presented(r)
	if !ok {
		return timedAnswer{}, Caller{}, ErrNotPresented
	}
	asked := question{token: token, key: sha256.Sum256([]byte(token)), what: what}
	kept, read, err := v.known(ctx, r, asked, spend)
	if err != nil {
		return timedAnswer{}, Caller{}, err
	}
	caller, err := sessionCaller(kept.answer, v.servesReadOnly, v.servesResults, v.servesApproveOnly, v.servesDelegation, v.servesDeploys)
	if err != nil {
		return timedAnswer{}, Caller{}, err
	}
	if err := kept.check(read); err != nil {
		return timedAnswer{}, Caller{}, err
	}
	return kept, caller, nil
}

// timedAnswer is a live answer of the broker and its deadline on the verifier's elapsed clock
// (Verifier.elapsed): the reading taken as the introspection that produced it was sent, plus the
// answer's validity (ValidFor). The cache keeps one until its deadline, and every request that
// reads it is held to that deadline. An answer that is not live carries no deadline, and
// sessionCaller refuses it before any deadline is read.
type timedAnswer struct {
	answer   Introspection
	deadline time.Duration
	served   bool
}

type question struct {
	token string
	key   [sha256.Size]byte
	what  asks
}

type asks int

const (
	asksAll asks = iota
	asksServing
	asksKey
)

func (q question) flight() string {
	switch q.what {
	case asksServing:
		return string(q.key[:]) + servesFlight
	case asksKey:
		return string(q.key[:]) + keyFlight
	}
	return string(q.key[:])
}

// check is nil while now is before the answer's deadline, and otherwise the error of an answer
// that ran out (Exhausted).
func (a timedAnswer) check(now time.Duration) error {
	if now < a.deadline {
		return nil
	}
	return Exhausted(a.answer)
}

func SessionCaller(answer Introspection) (Caller, error) {
	return sessionCaller(answer, false, false, false, false, false)
}

func sessionCaller(answer Introspection, servesReadOnly, servesResults, servesApproveOnly, servesDelegation, servesDeploys bool) (Caller, error) {
	if !answer.Active {
		return Caller{}, ErrNotActive
	}
	if answer.Thumbprint == "" {
		return Caller{}, ErrKeyMismatch
	}
	issued := answer
	if answer.IssuedProjects != nil {
		if answer.Projects == nil {
			return Caller{}, ErrNotASession
		}
		if slices.ContainsFunc(answer.Projects, func(project string) bool { return !slices.Contains(answer.IssuedProjects, project) }) {
			return Caller{}, ErrNotASession
		}
		issued.Projects = answer.IssuedProjects
	}
	shape, run := shapeOf(issued)
	named := oauthwire.BaseProjectScope(answer.ProjectScope) == ProjectScopeNamed
	jobScope := answer.ProjectScope == ProjectScopeNamed || answer.ProjectScope == ProjectScopePublic
	cut, cutErr := cutOf(answer)
	if answer.Session == "" || (answer.Person == "" && answer.Service == "") || answer.ClientID != ExchangeClientID ||
		shape == shapeNotASession || (shape == shapeReadOnly && !servesReadOnly) ||
		(shape == shapeResults && !servesResults) || (shape == shapeApproveOnly && !servesApproveOnly) ||
		(shape == shapeDelegated && !servesDelegation) ||
		(shape == shapeDeploys && !servesDeploys) ||
		(named && len(issued.Projects) > 1) ||
		(named && answer.Person == "" && len(issued.Projects) == 0 && !oauthwire.AccountSubject.MatchString(answer.Service)) ||
		(answer.Person == "" && len(issued.Projects) > 0 && !jobScope && shape != shapeDelegated) ||
		oauthwire.ValidProjects(issued.Projects) != nil || oauthwire.ValidProjects(answer.Projects) != nil || cutErr != nil {
		return Caller{}, ErrNotASession
	}
	return callerOf(answer, shape, run, cut), nil
}

// The outer cache lookup and the flight's own cache lookup are one lookup (cached), which treats a
// hit that ran out while waiting on the cache's lock as a miss — the outer lookup joins the
// flight, and the flight's own lookup falls through to introspect — so no expired hit is
// returned. Once a flight finishes, each caller takes its own post-flight reading for live to
// check against the shared answer's deadline.
//
// A live answer's deadline is the elapsed reading introspect took as it sent the introspection,
// plus the answer's validity (ValidFor): every request of the flight, the one that opened it and
// each that waited on it, shares that one deadline, and neither the answer's arrival nor a
// request's own arrival starts another. A live answer that names no validity this reader can
// stand behind is ErrBrokerUnreachable for every request of the flight and is never remembered.
// An answer is remembered only while its deadline is ahead (answerCache.remember), so an answer
// that ran out in flight, or that holds for no time, admits nobody even once (live).
func (v *Verifier) known(ctx context.Context, r *http.Request, asked question, spend bool) (timedAnswer, time.Duration, error) {
	if kept, read, ok := v.cached(asked); ok {
		return kept, read, nil
	}
	kept, err := v.join(ctx, r, asked, asked.flight(), spend)
	if !spend && errors.Is(err, ErrRateLimited) {
		kept, err = v.join(ctx, r, asked, asked.flight()+unspentFlight, false)
	}
	if err != nil {
		return timedAnswer{}, 0, err
	}
	return kept, v.elapsed(), nil
}

const (
	servesFlight  = "/serves"
	keyFlight     = "/key"
	unspentFlight = "/unspent"
)

func (v *Verifier) join(ctx context.Context, r *http.Request, asked question, flight string, spend bool) (timedAnswer, error) {
	if err := ctx.Err(); err != nil {
		return timedAnswer{}, fmt.Errorf("%w: %w", ErrBrokerUnreachable, err)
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
		if kept, _, ok := v.cached(asked); ok {
			return kept, nil
		}
		giveBack := func(time.Time) {}
		if spend {
			back, ok := v.addresses.TakeAt(v.address(r), v.now())
			if !ok {
				return timedAnswer{}, ErrRateLimited
			}
			giveBack = back
		}
		answer, sent, err := v.introspect(context.WithoutCancel(ctx), asked.token, asked.what)
		if err != nil {
			return timedAnswer{}, err
		}
		if !answer.Active {
			return timedAnswer{answer: answer}, nil
		}
		giveBack(v.now())
		validFor, err := ValidFor(answer)
		if err != nil {
			return timedAnswer{}, err
		}
		kept := timedAnswer{answer: answer, deadline: sent + validFor, served: asked.what == asksServing}
		if asked.what != asksKey {
			v.cache.remember(asked.key, kept, v.elapsed())
		}
		return kept, nil
	})
	select {
	case res := <-results:
		if res.Err != nil {
			return timedAnswer{}, res.Err
		}
		return res.Val.(timedAnswer), nil
	case <-ctx.Done():
		return timedAnswer{}, fmt.Errorf("%w: %w", ErrBrokerUnreachable, ctx.Err())
	}
}

// cached is the answer the cache keeps for key and the elapsed reading taken once the lookup
// returned, while that reading is before the answer's deadline, and false for a miss. The lookup
// drops what ended by the reading taken before it, and it can wait on the cache's lock past a
// hit's deadline. Such a hit ran out before it reached this request and is no answer for it, so it
// is a miss: the outer lookup's request joins the flight, and the flight's own lookup introspects.
// So is, for a question that says that the holder serves the session, an answer to one that did not.
func (v *Verifier) cached(asked question) (timedAnswer, time.Duration, bool) {
	kept, ok := v.cache.lookup(asked.key, v.elapsed())
	if !ok || asked.what == asksServing && !kept.served {
		return timedAnswer{}, 0, false
	}
	read := v.elapsed()
	if read >= kept.deadline {
		return timedAnswer{}, 0, false
	}
	return kept, read, true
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
