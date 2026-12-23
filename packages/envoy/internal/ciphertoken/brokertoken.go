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
	// ErrStandingLapsed is a live token whose answer holds for no time (Introspection.ValidFor 0)
	// because the broker's answer that its person is not held has passed its deadline
	// (Introspection.NotHeldUntil, oauthwire.NotHeldUntilPassed once the broker's hold gate judged
	// it passed): whether the person may still act cannot be read. It is ErrBrokerUnreachable and
	// never a refusal of the token, which works again once the broker answers a later deadline;
	// the Envoy listener answers it 503 BROKER_UNAVAILABLE with Retry-After 60, and its relay
	// socket closes 1013 deadline_passed (Exhausted).
	ErrStandingLapsed error = &narrowerError{"brokertoken: the broker's answer that the token's person is not held has passed its deadline", ErrBrokerUnreachable}
	// ErrRateLimited is a source address with no introspection left in its bucket
	// (DefaultAddressLimit). Nothing was asked of the broker.
	ErrRateLimited = errors.New("brokertoken: too many introspections from this source address")
	// ErrExpiring is a live token whose answer holds for no time (Introspection.ValidFor 0)
	// because the token expires within the broker's one-second margin under its exp. It is
	// ErrNotActive, which every reader answers as an expired token; the Envoy listener's relay
	// socket reads it as its token's expiry and closes 4401, on which its client trades for a
	// fresh token at once (Exhausted).
	ErrExpiring error = &narrowerError{"brokertoken: the token expires within the broker's margin, so its answer holds for no time", ErrNotActive}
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

// narrowerError is a sentinel that is also a broader one (errors.Is reads both), so a reader that
// knows only the broader outcome answers it as that one.
type narrowerError struct {
	text  string
	broad error
}

func (e *narrowerError) Error() string { return e.text }

func (e *narrowerError) Unwrap() error { return e.broad }

// CacheCapacity is how many answers a verifier retains at once (answerCache): 44,000, twice the
// 21,700 distinct live tokens one process meets at ten times the projected load, so a flood of
// distinct live tokens cannot grow the cache without bound. An answer that does not fit is not
// retained, which costs that token an introspection at its next request and nothing else, and
// the token still counts among the verifier's live tokens (Verifier.LivePeak), which a deployment
// reads to keep this at least twice the peak it measures.
//
// An answer is retained until its deadline: the moment the introspection that produced it was
// sent plus its validity (Introspection.ValidFor, at most oauthwire.MaxValidFor), on the
// verifier's elapsed clock (Verifier.known). A token the broker revokes, a read-only one
// included, is so admitted at most that validity after the last introspection sent before the
// revocation, however long that introspection took to answer. That validity may never pass ten
// minutes, the longest Dispatch may keep a broker answer
// (internal/dispatch/api's TestDispatchKeepsABrokerAnswerTenMinutesAtMost). This bounds token
// resolution, not when an open socket closes: an answer reaching its deadline does not itself
// close a socket. Dispatch checks each live socket and each document socket every second
// (api.Deps.CredentialCheck), and the check at a kept answer's deadline asks the broker again
// (LiveKeptUntil) and waits at most one check more for its answer. A not-live answer closes the
// socket as a revoke (a live socket 1008), and no answer by then closes it as an admission that
// ended (a live socket 4001, reason "credential expired"), on which its client reopens it at once
// and the reopened upgrade asks the broker afresh. So the socket closes within about eight seconds
// of a revoke when the broker answers at once, and at most about nine seconds after it.
// With single-flight, the sustained introspection rate is the number of distinct live tokens
// divided by their validity.
// The address bucket (DefaultAddressLimit) does not bound that rate: a live token's
// introspection gives back the request it took (Verifier.known). The broker spends its
// independent introspection bucket before verifying the caller: 2,800 requests a second, burst
// 22,400, per source address and process (internal/cipher/api/limits.go,
// DefaultIntrospectionLimit).
const CacheCapacity = 44_000

// DefaultAddressLimit is the introspection bucket each source address (Options.Address) has of
// its own: a burst of 20 and five a second, per process. Each introspection takes one request from
// it before it is sent, and which of them give that request back is Verifier.known's rule.
//
// Taking the request before the call is the rule INFRA-228 wrote down
// (docs/solutions/best-practices/a-route-that-verifies-before-it-limits-lets-a-stranger-spend-your-upstream-INFRA-228.md):
// a check that costs an upstream call is work an unauthenticated caller can make you do, so the
// bucket is spent before the call and not inside the handler after it. It guards the broker's
// introspection budget, which is separate from the approval and sign-in bucket.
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
	Session      string
	Person       string
	PersonPod    bool
	Service      string
	Projects     []string
	ProjectScope string
	Consented    []string
	SignIn       string
	ReadOnly     bool
	ResultsOnly  bool
	CI           *oauthwire.Run
	Held         bool
	// NotHeldUntil describes the broker's answer and times nothing here: the broker counts the
	// answer's validity no later than it, and an answer whose not-held deadline the broker's hold
	// gate judged passed (oauthwire.NotHeldUntilPassed) holds for no time, which every check
	// answers ErrStandingLapsed (Exhausted).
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
	// elapsed is the clock each answer's deadline is measured on: the time since began, a
	// monotonic reading where Options.Now is time.Now. An answer's deadline is the reading taken
	// as its introspection is sent plus its validity (introspect, known).
	elapsed func() time.Duration
	// began is Options.Now's reading as New ran, which turns a deadline back into an instant on
	// that clock (KeptUntil, LiveKeptUntil) with no second reading that a moving clock could split.
	began time.Time
	arm   WaitArm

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
	began := now()
	return &Verifier{
		brokerURL: strings.TrimRight(options.BrokerURL, "/"),
		account:   options.Account,
		origins:   origins,
		http:      client,
		arm:       options.WaitArm,
		strategy:  rfc9449.NewDefaultStrategy(proofConfig{}, withoutNonces{options.Replay}),
		address:   options.Address,
		addresses: ratelimit.NewKeyed(limit),
		cache:     newAnswerCache(CacheCapacity),
		now:       now,
		logger:    logger,
		elapsed:   func() time.Duration { return now().Sub(began) },
		began:     began,

		servesReadOnly:    options.ServesReadOnly,
		servesResults:     options.ServesResults,
		servesApproveOnly: options.ServesApproveOnly,
		servesDelegation:  options.ServesDelegation,
	}, nil
}

// RetryAfter is how long a source address waits for its next introspection, for the Retry-After
// an ErrRateLimited answer carries.
func (v *Verifier) RetryAfter() time.Duration { return v.addresses.Every() }

// LivePeak is the most distinct tokens whose broker answers were live at once since the verifier
// was built: every token admitted within its answer's validity counts, whether or not the cache
// had room to retain its answer (CacheCapacity), so the peak is never capped at the cache's
// occupancy. Tokens are counted by digest, and nothing of a token is kept for it.
func (v *Verifier) LivePeak() int { return v.cache.livePeak() }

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

// Verify decides the caller of r. It asks the broker what the presented token is — answering a
// live answer from its cache while that answer's deadline has not come — and then holds the caller
// to the key that token is bound to, through the library's own RFC 9449 resource check.
//
// The answer's deadline is checked before the proof and again after it (timedAnswer.check): the
// proof's check records the proof in the replay store, which can wait (a Postgres insert for
// Dispatch, a NATS KV create that waits out a reconnect for a listener), and an answer that ran
// out meanwhile admits nobody. Verify then asks the broker once more, through live with the same
// spend: the cache keeps nothing for the token past that deadline, so live introspects again,
// unless another request has already brought a fresh answer into the cache. Verify decides the
// caller on that answer, held to its own deadline at live's check, after which nothing waits. The
// proof is not checked again: it verified and is spent. The fresh answer must name the key the
// proof verified against, or the request is ErrKeyMismatch. A fresh answer that is not live is
// refused as live refuses it, so a token revoked meanwhile is refused; one that ran out at its own
// check, an introspection slower than its validity, is Exhausted's ErrBrokerUnreachable, with the
// proof spent. A request asks the broker again at most once, here or in Recheck.
//
// Its error is one of the sentinels above, and the Caller it answers is only ever one the broker
// called live, bound to the key whose proof verified, and whose answer's deadline had not come
// once that proof did.
func (v *Verifier) Verify(ctx context.Context, r *http.Request) (Caller, error) {
	verified, err := v.VerifyHeld(ctx, r)
	return verified.Caller, err
}

// Verified is a caller Verify decided with the answer it decided on, which VerifyHeld hands a
// holder that runs a step of its own before it admits the caller, to hold that step to the
// answer's deadline (Recheck).
type Verified struct {
	Caller Caller
	kept   timedAnswer
	// askedAgain says Verify already asked the broker a second time, once the proof was spent.
	askedAgain bool
}

// VerifyHeld is Verify for a holder that runs a step of its own between deciding the caller and
// admitting it, such as Dispatch's record of the session the caller names
// (api.recordSessionToken), which can wait on a lock: it answers the caller with the answer it was
// decided on, so the holder checks that answer's deadline once more after its step (Recheck).
func (v *Verifier) VerifyHeld(ctx context.Context, r *http.Request) (Verified, error) {
	token, kept, caller, err := v.live(ctx, r, true)
	if err != nil {
		return Verified{}, err
	}
	signed := v.atOrigin(r, v.originFor(r))
	if _, err := v.strategy.ValidateResourceAccess(ctx, signed, token, kept.answer.Thumbprint, false); err != nil {
		return Verified{}, v.refused(err, signed, kept.answer.Thumbprint)
	}
	// The answer passed live's check, so it holds for a while (ValidFor above 0): an answer of no
	// time never does. So this check fails only for an answer that ran out while the proof was
	// checked (errRanOut).
	if err := kept.check(v.elapsed()); err == nil {
		return Verified{Caller: caller, kept: kept}, nil
	}
	_, fresh, caller, err := v.live(ctx, r, true)
	if err != nil {
		return Verified{}, err
	}
	if fresh.answer.Thumbprint != kept.answer.Thumbprint {
		return Verified{}, ErrKeyMismatch
	}
	return Verified{Caller: caller, kept: fresh, askedAgain: true}, nil
}

// Recheck holds verified, a caller VerifyHeld decided, to the deadline of the answer it was decided
// on, once the holder's own step has run: while that deadline has not come, it answers the caller
// and asks nothing. Once it has, the answer ran out during the step, and Recheck asks the broker
// once more, through live with the same spend, as Verify does once the proof is spent: it answers
// the caller of a fresh live answer that names the key the proof verified against,
// ErrKeyMismatch for another key, and live's refusals otherwise, so a token revoked during the
// step is refused. The proof is not checked again. Where Verify already asked again, the request
// asks no third time, and an answer that ran out during the step is Exhausted's
// ErrBrokerUnreachable. With the caller it answers the instant, on Options.Now's clock, at which
// the answer that admitted it stops holding, as KeptUntil reads it, for a connection the request
// opens to count from that answer rather than from whatever the cache holds by then.
func (v *Verifier) Recheck(ctx context.Context, r *http.Request, verified Verified) (Caller, time.Time, error) {
	err := verified.kept.check(v.elapsed())
	if err == nil {
		return verified.Caller, v.began.Add(verified.kept.deadline), nil
	}
	if verified.askedAgain {
		return Caller{}, time.Time{}, err
	}
	_, fresh, caller, err := v.live(ctx, r, true)
	if err != nil {
		return Caller{}, time.Time{}, err
	}
	if fresh.answer.Thumbprint != verified.kept.answer.Thumbprint {
		return Caller{}, time.Time{}, ErrKeyMismatch
	}
	return caller, v.began.Add(fresh.deadline), nil
}

// LiveUntil is Verify without the proof check: the broker's answer alone, cached or fresh, held to
// its deadline as Verify holds it, and the instant that answer says the token stops being live, its
// 'exp', or the zero time when the broker named none.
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
// at once and the other as a refusal. The instant describes the answer; the answer is held to its
// own deadline.
//
// Unlike Verify, it spends nothing of the source address's bucket: its caller is a connection
// whose opening request Verify admitted with its proof, which spent the bucket then, and which
// asks again at an interval its own process sets (the relay socket's 20 s check of at most
// relaySocketMaxPerListener sockets). Charging it would let a stranger who empties the bucket of
// an address, which every client behind one load balancer shares, close every connection opened
// from it.
func (v *Verifier) LiveUntil(ctx context.Context, r *http.Request) (Caller, time.Time, error) {
	_, kept, caller, err := v.live(ctx, r, false)
	if err != nil {
		return Caller{}, time.Time{}, err
	}
	return caller, expiryOf(kept.answer), nil
}

// KeptUntil is the instant, on Options.Now's clock, at which this verifier's remembered live
// answer for the DPoP token r presents stops holding (its deadline), or the zero time when r
// carries no such token, none is remembered, or the remembered answer's deadline has come. It
// reaches no broker and spends nothing of any rate bucket.
func (v *Verifier) KeptUntil(r *http.Request) time.Time {
	token, ok := Presented(r)
	if !ok {
		return time.Time{}
	}
	kept, _, ok := v.cached(sha256.Sum256([]byte(token)))
	if !ok {
		return time.Time{}
	}
	return v.began.Add(kept.deadline)
}

// LiveKeptUntil is LiveUntil, answering the instant, on Options.Now's clock, at which the
// broker's answer stops holding (its deadline: the send of its introspection plus its validity)
// instead of the token's own 'exp'. The answer holds until then whether or not the cache had room
// to retain it. It spends nothing of the source address's bucket.
func (v *Verifier) LiveKeptUntil(ctx context.Context, r *http.Request) (Caller, time.Time, error) {
	_, kept, caller, err := v.live(ctx, r, false)
	if err != nil {
		return Caller{}, time.Time{}, err
	}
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
// after a holder's own step, calls live a second time in a request, once, for an answer that passed
// this check and ran out since; that second answer is held to this same check.
func (v *Verifier) live(ctx context.Context, r *http.Request, spend bool) (string, timedAnswer, Caller, error) {
	token, ok := Presented(r)
	if !ok {
		return "", timedAnswer{}, Caller{}, ErrNotPresented
	}
	kept, read, err := v.known(ctx, r, token, spend)
	if err != nil {
		return "", timedAnswer{}, Caller{}, err
	}
	caller, err := sessionCaller(kept.answer, v.servesReadOnly, v.servesResults, v.servesApproveOnly, v.servesDelegation)
	if err != nil {
		return "", timedAnswer{}, Caller{}, err
	}
	if err := kept.check(read); err != nil {
		return "", timedAnswer{}, Caller{}, err
	}
	return token, kept, caller, nil
}

// timedAnswer is a live answer of the broker and its deadline on the verifier's elapsed clock
// (Verifier.elapsed): the reading taken as the introspection that produced it was sent, plus the
// answer's validity (ValidFor). The cache keeps one until its deadline, and every request that
// reads it is held to that deadline. An answer that is not live carries no deadline, and
// sessionCaller refuses it before any deadline is read.
type timedAnswer struct {
	answer   Introspection
	deadline time.Duration
}

// check is nil while now is before the answer's deadline, and otherwise the error of an answer
// that ran out (Exhausted).
func (a timedAnswer) check(now time.Duration) error {
	if now < a.deadline {
		return nil
	}
	return Exhausted(a.answer)
}

// SessionCaller keeps every limited-token switch off because the NATS auth service has no
// route policy for those tokens. Whoever calls it checks the proof against answer.Thumbprint. It
// reads no validity either: whoever calls it holds the answer to the send of its own
// introspection plus ValidFor, and answers Exhausted once that has passed, as Verify does.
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
func (v *Verifier) known(ctx context.Context, r *http.Request, token string, spend bool) (timedAnswer, time.Duration, error) {
	key := sha256.Sum256([]byte(token))
	if kept, read, ok := v.cached(key); ok {
		return kept, read, nil
	}
	flight := string(key[:])
	kept, err := v.join(ctx, r, token, key, flight, spend)
	if !spend && errors.Is(err, ErrRateLimited) {
		kept, err = v.join(ctx, r, token, key, flight+unspentFlight, false)
	}
	if err != nil {
		return timedAnswer{}, 0, err
	}
	return kept, v.elapsed(), nil
}

const unspentFlight = "/unspent"

func (v *Verifier) join(ctx context.Context, r *http.Request, token string, key [sha256.Size]byte, flight string, spend bool) (timedAnswer, error) {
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
		if kept, _, ok := v.cached(key); ok {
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
		answer, sent, err := v.introspect(context.WithoutCancel(ctx), token)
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
		kept := timedAnswer{answer: answer, deadline: sent + validFor}
		v.cache.remember(key, kept, v.elapsed())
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
func (v *Verifier) cached(key [sha256.Size]byte) (timedAnswer, time.Duration, bool) {
	kept, ok := v.cache.lookup(key, v.elapsed())
	if !ok {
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
