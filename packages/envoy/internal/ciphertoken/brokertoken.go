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

// proofAlgorithms are the JWS algorithms a proof may be signed with. The broker binds every token
// it issues to a key its own helper minted, and that key is ES256 (internal/cipher/proof.NewKey),
// so a wider set would admit no token the broker issues and would widen the signatures a stranger
// can make Dispatch verify.
var proofAlgorithms = []jose.SignatureAlgorithm{jose.ES256}

// proofAlgorithmNames is proofAlgorithms as the library's StrategyConfig spells them. It is built
// once here rather than in the method below because the resource check asks for it on every proof
// it reads — once per DPoP-authenticated request — and the answer never differs: the set is a
// package-level constant in all but name, and the library only reads the names it is given.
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
	// Session is the session the writes are recorded as, which a Caller always names: an answer
	// naming none is ErrNotASession and never reaches one.
	Session string
	// Person is the person that session acts for. A Caller names a person or a service, never
	// both and never neither: an answer that names no person names the service it is.
	Person string
	// PersonPod is whether the broker minted this token for a person's pod, which acts for its
	// person but is never the person themselves: a reader that takes an act as the person's own
	// decision refuses it (Dispatch's answers, approvals, declines and hand-ons of the person's asks).
	PersonPod bool
	// Service is the service a caller that names no person is, as the broker's own
	// configuration names it: the fleet the machine presenting the token belongs to, the
	// service a read entry names, the account of an account entry naming no person, which the
	// token acts as (system:serviceaccount:<namespace>:<name>), or, for a job's token, the
	// identity its job entry lists — a pod's Kubernetes service account, a workflow, or a Google
	// account. Whoever mounts this check decides what such a caller may do; what this package
	// promises is that one of the two is set.
	Service string
	// Projects is the token's list of projects, the caller's own copy: a ProjectScopeNamed
	// token's one project (an operator's entry's, or a restricted member's machine login's), or
	// none for an account entry naming none (the shared public-session account's, and an account
	// entry naming no person), and exactly one for a job's token; the projects a
	// ProjectScopePerson token's trade asked for, each one its person could see then, nil for
	// none, and none for a token that names a service; a ProjectScopePublic token's private
	// projects, its job entry's whole list of 0 to oauthwire.MaxProjects, beside which it reaches
	// every public project, which no list names; and a results-only caller's one project whose
	// results it writes. A read-only caller (ReadOnly) names what its base word names: a token
	// narrowed to reading names the projects the same trade would have named without read, and a
	// ProjectScopeNone token names none. Sorted, each once.
	Projects []string
	// ProjectScope is the broker's own `project_scope` claim read as its base word
	// (oauthwire.BaseProjectScope), and not down to a flag: a reader deciding what a token may do
	// has to tell "the broker scoped this to its person" from every other answer, and a job's
	// public list, which every public project joins, from a named token's one project; an absent
	// or misspelt scope must not read as ProjectScopePerson. A narrowed word is carried as the
	// word it narrows, with ReadOnly beside it, so a reader of the projects reads one rule for
	// both. It is ProjectScopeNone only when ReadOnly is set, but a read-only caller may carry any
	// of the three words; it is ProjectScopeResults exactly when ResultsOnly is set, and
	// ProjectScopePublic only comes beside a Service and no Person.
	ProjectScope string
	// Consented is non-nil exactly for a consented token: callerOf copies the token's scopes here,
	// an empty approval included. SignIn is then the sign-in it was traded from
	// (oauthwire.Introspection.SignIn), never empty (consentedToken), and empty for every other token;
	// Principal reads both.
	Consented []string
	SignIn    string
	// ReadOnly is true exactly when the verifier accepted a read-only token (shapeReadOnly,
	// Options.ServesReadOnly): the read entry's token, or one narrowed to reading. The service
	// decides which of its routes the caller may call; it writes none of them.
	ReadOnly bool
	// ResultsOnly is true exactly when the verifier accepted a results token (shapeResults,
	// Options.ServesResults). Dispatch admits the caller on its results list and on
	// caller-introspection routes. Results writes are held to the one project and the run CI names.
	ResultsOnly bool
	// CI is the run a results token was minted for, read whole from the broker's answer, and nil
	// on every Caller that is not ResultsOnly. What the caller may write is held to this run: its
	// commit, its repository and the check run of its job.
	CI *oauthwire.Run
	// Held is the broker's introspection answer's `held` (Introspection.Held): Dispatch holds
	// Person, or, for an agent box's token, which names no person, the person its session name
	// belongs to (oauthwire.Claims.HeldFor), until they sign in again, or until a refresh confirms
	// them. The Verifier sets it from the answer and keeps it for as long as it keeps any live
	// answer: until the answer's deadline (Introspection.ValidFor). The Envoy listener reads it
	// after its own checks and refuses a held caller 401 MEMBERSHIP_HELD; Dispatch does not read it
	// yet.
	Held bool
	// NotHeldUntil is the broker's introspection answer's `not_held_until`
	// (Introspection.NotHeldUntil): when its answer that Person is not held stops being good, the
	// deadline an IAP deployment's Dispatch put on it. The zero time for an answer naming none, a
	// held one and every answer outside IAP. It describes the answer and times nothing here: the
	// broker counts the answer's validity no later than it, and an answer whose deadline has
	// passed holds for no time, which every check answers ErrStandingLapsed (Exhausted).
	NotHeldUntil time.Time
	// ApproveOnly is true exactly when the verifier accepted an approve-only token
	// (shapeApproveOnly, Options.ServesApproveOnly). Dispatch holds the caller to the routes
	// that settle what a person settles (the approve list) and the caller-introspection routes.
	ApproveOnly bool
	// Delegated requires the service's delegation policy, not ordinary session-write authority.
	Delegated bool
	// ActingSession is the checked daemon session, distinct from the subject in Session.
	ActingSession string
	// Approve is true only for an ordinary person approve token: one scope word person and
	// one scope word approve under project scope person, with a person and no service, cut or run.
	Approve bool
	// Cut is the past time a read-only token reads at, which its trade asked for (the answer's
	// as_of, oauthwire.FormAsOf), in UTC; it is the zero time for a token that names no cut. Only a
	// token narrowed to reading carries one: an answer that names a cut in any other shape, the
	// read entry's none included, or a cut that is not an RFC 3339 time, is ErrNotASession.
	Cut time.Time
	// LegionStatus is true when the broker's answer's Scope holds the word ScopeLegionStatus.
	// The broker grants that scope to a Legion daemon's own token alone. This package reads the
	// word and decides nothing with it: the reader decides what it allows (Dispatch,
	// brokerTokenActor). A reader that ignores it reads the token as it reads one without it.
	LegionStatus bool
	// IssueCreate is true when the broker's answer's Scope holds the word ScopeIssueCreate on an
	// ordinary (non-consented) token. The broker grants it only to the configured pod proving
	// the key on its live registration. This package reads the word and decides nothing with
	// it: the reader decides what it allows (Dispatch, brokerTokenActor). A Dispatch sign-in's
	// consented token carries its approved scopes in Consented instead.
	IssueCreate bool
}

// Options is what a Verifier needs. BrokerURL, Account, Origins, Replay and Address are required.
type Options struct {
	// BrokerURL is the secrets broker's base URL (DISPATCH_AGENT_SECRETS_URL for Dispatch,
	// ENVOY_AGENT_SECRETS_URL for a listener), the origin IntrospectPath is asked on.
	BrokerURL string
	// Account reads the caller's own platform identity, the bearer each introspection presents:
	// a projected Kubernetes ServiceAccount token (AccountToken) or a machine's Google identity
	// token (GoogleAccount).
	Account Account
	// Origins are every origin the mounting program is reached at, each an absolute http(s) URL
	// with no path. For a listener they are ENVOY_PUBLIC_URL's first, then each ENVOY_PROOF_ORIGINS
	// adds (cmd/listener: listenerBrokerConfig.origins). For Dispatch they are
	// DISPATCH_SERVER_URL's first, then each DISPATCH_PROOF_ORIGINS adds, then each
	// DISPATCH_SERVED_ORIGINS adds (cmd/dispatch: proofOrigins). A former address
	// (DISPATCH_FORMER_ORIGINS) is never one of them. The boot refuses a former address on the host
	// name of any of them (cmd/dispatch: checkServedOrigins). A proof's 'htu' is checked against
	// the one of them it names plus the request's path, never against a forwarded header or the
	// Host the request arrived under — see originFor and atOrigin. A proof naming none of them is
	// checked against the first, and so refused as a target that is not this request's.
	Origins []string
	// Replay is where a spent proof is recorded, so a captured one cannot be presented twice
	// (dpopreplay.DPoPProofs for Dispatch, the spent-proof KV bucket for a listener).
	Replay rfc9449.DPoPReplayStorage
	// Address is the source address one introspection bucket is keyed on (DefaultAddressLimit),
	// read from the request as the deployment's own proxy-trust rule reads it — Dispatch passes
	// auth.ForwardedAddress. It is required and has no default: a default would either carry
	// one caller's proxy-trust rule into another's listener, or key every request behind a
	// proxy on one bucket, and both stop the bucket bounding what reaches the broker per
	// caller. New refuses a Verifier without one rather than letting a release lose the bound
	// quietly.
	Address func(r *http.Request) string
	// HTTP sends the introspection; nil is a client bounded at introspectTimeout, or, with WaitArm
	// set, a client with no Timeout of its own.
	HTTP *http.Client
	// WaitArm bounds each introspection in introspectTimeout's place. A test of the broker's
	// answers passes testwait.BoundArm, so a local stub broker answering late on a loaded runner
	// is not taken for a broker that cannot be reached; a test of the bound itself passes none.
	// nil keeps introspectTimeout.
	WaitArm WaitArm
	// AddressLimit is each source address's introspection bucket; the zero value is
	// DefaultAddressLimit.
	AddressLimit ratelimit.Limit
	// Now is the clock the address buckets read, and the one each answer's deadline is measured
	// on as the time elapsed since New read it (Verifier.elapsed); nil is time.Now, whose readings
	// Go subtracts by their monotonic part, so a step of the machine's wall clock moves no
	// deadline. No deadline is ever an instant the broker wrote: an answer's 'exp' and
	// not_held_until describe it and time nothing. A proof's own acceptance window is the
	// library's and stays on the real clock whatever this says — so a test's clock starts from the
	// real one and moves forward from there rather than naming an arbitrary instant.
	Now func() time.Time
	// Logger is where the verifier writes the one thing it logs, a panic in an introspection it
	// recovered (join); nil is slog.Default().
	Logger *slog.Logger
	// Each limited-token switch requires the mounting service to enforce that token's route and
	// write policy. Without the switch the complete token is refused as ErrNotASession, since
	// admitting it as an ordinary session would discard the authority limit.
	//
	// ServesReadOnly admits a read-only token (Caller.ReadOnly), with its cut (Caller.Cut). Only
	// Dispatch sets it, and Dispatch decides which of its routes such a caller may call
	// (cmd/dispatch, brokerTokenVerifier).
	ServesReadOnly bool
	// ServesResults admits a results token (Caller.ResultsOnly), with its run (Caller.CI). Only a
	// service whose route list names the routes that write a result may set it.
	ServesResults bool
	// ServesApproveOnly admits an approve-only token (Caller.ApproveOnly). Only Dispatch sets it:
	// it admits the token on the approve list's routes and caller-introspection routes.
	ServesApproveOnly bool
	// ServesDelegation requires the service to restrict delegated writes and retain both identities.
	ServesDelegation bool
}

// Verifier decides callers presenting a broker-issued DPoP token. It is safe for concurrent use
// and is built once per process.
type Verifier struct {
	brokerURL string
	account   Account
	// origins are Options.Origins, the first the one a proof naming none of them is checked
	// against (originFor).
	origins   []proofOrigin
	http      *http.Client
	strategy  *rfc9449.DefaultStrategy
	address   func(r *http.Request) string
	addresses *ratelimit.Keyed
	cache     *answerCache
	flight    singleflight.Group
	now       func() time.Time
	// logger is Options.Logger, where join writes a panic it recovered.
	logger *slog.Logger
	// elapsed is the clock each answer's deadline is measured on: the time since began, a
	// monotonic reading where Options.Now is time.Now. An answer's deadline is the reading taken
	// as its introspection is sent plus its validity (introspect, known).
	elapsed func() time.Duration
	// began is Options.Now's reading as New ran, which turns a deadline back into an instant on
	// that clock (KeptUntil, LiveKeptUntil) with no second reading that a moving clock could split.
	began time.Time
	// arm is Options.WaitArm; nil leaves each introspection bounded at introspectTimeout
	// (introspect).
	arm WaitArm

	// Each opt-in stays explicit so SessionCaller and existing services refuse new token shapes.
	servesReadOnly    bool
	servesResults     bool
	servesApproveOnly bool
	servesDelegation  bool
}

// proofOrigin is one origin of Options.Origins as the verifier keeps it.
type proofOrigin struct {
	// url is the origin as configured: atOrigin puts its scheme and host on the request it
	// rewrites.
	url *url.URL
	// host is url's host as the library compares an 'htu' (normalizeHTU), the scheme's default
	// port dropped, which originFor compares a proof's host with, without case.
	host string
	// tls is the TLS state atOrigin puts on the request it rewrites: one empty state for the
	// whole process when the origin is https, nil when it is not. Nothing reads more of it than
	// whether it is there, and nothing writes to it, so every request shares this one.
	tls *tls.ConnectionState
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
		// One empty state serves every request atOrigin rewrites to this origin, built here
		// rather than per request: what reads it asks only whether the request carried TLS.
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
		// The trailing slash goes so BrokerURL + IntrospectPath is one path, as cipher.New
		// trims it for the same reason.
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

// live is the broker's half of every check: the token r presents, the broker's answer about it
// with its deadline, and the caller sessionCaller reads that answer as, held to this verifier's
// read-only and results switches. Verify, LiveUntil and LiveKeptUntil all read the answer through
// here, so an open connection's check is held to the same rule as the request that opened it,
// both switches included. spend says whether an introspection spends the source address's bucket
// (known).
//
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

// sessionCaller applies each opt-in before producing a Caller, so every verifier entry point
// and the NATS auth service use the same fail-closed interpretation.
func sessionCaller(answer Introspection, servesReadOnly, servesResults, servesApproveOnly, servesDelegation bool) (Caller, error) {
	if !answer.Active {
		return Caller{}, ErrNotActive
	}
	if answer.Thumbprint == "" {
		return Caller{}, ErrKeyMismatch
	}
	if answer.BindingKind != "" {
		if answer.BindingKind != "role" || answer.ActorUID == "" || answer.BindingGeneration <= 0 ||
			answer.Session == "" || answer.ClientID != ExchangeClientID ||
			answer.Service != "" || answer.Person != "" || answer.PersonPod || answer.Act != nil ||
			answer.ProjectScope != ProjectScopeNamed || answer.Scope != "" || answer.CI != nil || answer.AsOf != "" ||
			len(answer.Projects) != 1 || oauthwire.ValidProjects(answer.Projects) != nil ||
			answer.Owner != "legion-"+strings.ToLower(answer.Projects[0]) {
			return Caller{}, ErrNotASession
		}
		shape, run := shapeOf(answer)
		if shape == shapeNotASession {
			return Caller{}, ErrNotASession
		}
		return callerOf(answer, shape, run, time.Time{}), nil
	}
	// A token names a person or a service: an exchange decided one of the two for every token
	// issued for acting as a session, and one that names neither is no session's credential
	// whatever else it carries.
	//
	// The rest is the shape and the list the Projects beside it are read under. The shape is the
	// project scope read together with the OAuth scope: a project-scope word this package does
	// not know, or a shape the broker mints no token in, is a token it cannot read, and is refused
	// here rather than taken as a token that names no project at all (ErrNotASession). Each
	// limited shape requires its service's opt-in. A public token requires a service and no
	// person (shapeOf). A named token is held to one project, an operator's entry's or a restricted
	// member's machine login's, or names none for an account entry that names none: such an entry
	// names a person, or names no person and acts as its account, which is the token's service and
	// is always a whole Kubernetes account subject
	// (oauthwire.AccountSubject), so a named answer naming no person, no project and any other
	// service, a fleet's name or a string that only opens like an account among them, is no token
	// the broker mints. A job's named token names no person, exactly one project and its job
	// entry's identity, which may be an account, a workflow or a Google account, and holds no
	// OAuth scope; it is the one named shape that names a project and no person, and a token
	// narrowed from a named one is not it, since the exchange narrows no job's token. A named
	// answer naming two or more projects, which a reader holding a write to one project would take
	// as no limit at all, is the same case. A token narrowed from a named one is held to the same
	// rules, since its projects mean what a named token's do (oauthwire.BaseProjectScope). A
	// service's token under the scope person names no project, since the exchange refuses a
	// machine's trade naming one; under named and public a service's token may name its entry's
	// list. A list no exchange mints (oauthwire.ValidProjects: more than oauthwire.MaxProjects, a
	// key that is none, or keys not sorted and named once) is refused under every scope for the
	// same reason. So is a cut that is not an RFC 3339 time (cutOf); shapeOf has already refused a
	// cut on a token that is not narrowed to reading, and a run on any token but a results one.
	shape, run := shapeOf(answer)
	named := oauthwire.BaseProjectScope(answer.ProjectScope) == ProjectScopeNamed
	// jobScope is whether the answer's project scope is a job's token's, compared as the word the
	// broker answered rather than its base word (oauthwire.BaseProjectScope): a service and no
	// person may name projects only under named or public unnarrowed, since the broker narrows no
	// job's token (oauth's decide refuses a job's read trade). A narrowed token naming no person
	// and carrying projects, read-named among them, is no token the broker mints, and reading it
	// as its base word would take it for a job's.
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

// known is the broker's answer about token with its deadline: the one remembered for it while that
// deadline has not come, or a fresh introspection's, and the elapsed reading the answer reached
// this request at, which live checks the deadline against: after the cache lookup, or after the
// flight ended for this request. The outer cache lookup and the flight's own cache lookup are one
// lookup (cached), which treats a hit that ran out while waiting on the cache's lock as a miss —
// the outer lookup joins the flight, and the flight's own lookup falls through to introspect — so
// no expired hit is returned. Once a flight finishes, each caller takes its own post-flight
// reading for live to check against the shared answer's deadline.
//
// The cache is read first, because an answer served from it reaches no broker and so spends
// nothing of the budget the bucket guards. A miss joins the single flight for that token, and the
// request is taken from the source address's bucket inside that flight, by whichever request opens
// it and once the flight's own look at the cache has missed too — so one request of the bucket is
// taken for exactly one introspection. N requests arriving at once with one cold token therefore
// cost one introspection and take one request of the bucket, where charging each of them would
// refuse an honest caller that made a burst of calls on a token it had just been given.
//
// A live answer's deadline is the elapsed reading introspect took as it sent the introspection,
// plus the answer's validity (ValidFor): every request of the flight, the one that opened it and
// each that waited on it, shares that one deadline, and neither the answer's arrival nor a
// request's own arrival starts another. A live answer that names no validity this reader can
// stand behind is ErrBrokerUnreachable for every request of the flight and is never remembered.
// An answer is remembered only while its deadline is ahead (answerCache.remember), so an answer
// that ran out in flight, or that holds for no time, admits nobody even once (live).
//
// The request is taken before the introspection is sent, as INFRA-228 requires
// (DefaultAddressLimit), and given back only when the broker answers that the token is live,
// stamped with Options.Now, the clock the take read. The give-back follows the broker's answer
// alone, whatever Verify decides about the token after it (a token that is no session's
// credential, a proof that does not verify, an answer whose validity is missing or ran out),
// since a token the broker calls live is one it issued. A not-live answer keeps its request, and
// so does an introspection that ends in an error, an answer that never came or one this reader
// does not read: nothing has shown the token live, and the call still cost the broker's budget.
//
// So the bucket bounds only the introspections of tokens the broker does not answer live. A
// stranger pays one request per distinct token it presents, which is the flood the bucket exists
// for, while a live token's introspection gives back what it took, so many honest callers that
// share one address, as every caller behind a gateway does, are not refused however many live
// tokens they hold between them. What holds the introspections of a live token down is the cache
// and the single flight, not the bucket: its answer is remembered (answerCache.remember), so the
// requests after it are served from the cache until that answer's deadline. Where the cache keeps
// nothing, because it is full of answers still good and keeps those rather than evict one, or
// because the answer holds for no time, every request on that token is a new introspection and
// each gives its request back, so the bucket bounds none of them. What bounds them then is the
// single flight, which holds the token to one introspection in flight at a time (two, where a
// caller that spends nothing asks again under unspentFlight), and past it the broker's own bucket,
// whose 429 is ErrBrokerUnreachable.
//
// With spend false the bucket is neither taken from nor given back to. Two readers pass it:
// LiveUntil, which the listener's relay socket calls at its upgrade and at each of its checks, and
// LiveKeptUntil, which Dispatch's socket checks call (api.brokerTokenStillLive). Either can
// join a flight a spending caller opened, and that flight answers ErrRateLimited when the opener's
// address has nothing left in its bucket. That answer says nothing of the token, so a caller that
// spends nothing then asks once more under a flight of its own that spends nothing
// (unspentFlight), within its own context as every wait here is. LiveUntil and LiveKeptUntil
// therefore never answer ErrRateLimited, and a stranger who empties an address's bucket closes no
// socket opened from it.
//
// The introspection runs on a context of its own: the opener's values without its cancellation,
// bounded as introspect bounds every introspection (Options.WaitArm where a test gives one, else
// introspectTimeout) and cancelled once it returns. So a waiter's deadline bounds its own wait
// alone: one whose context ends stops waiting at once (ErrBrokerUnreachable) while the
// introspection runs on for the others, and a live answer that comes after it left is still
// remembered, to its own deadline, for the requests after it. A live socket's check that gives up
// at its deadline therefore takes no answer from a request joined to the flight it opened.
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

// unspentFlight ends the name of the flight a caller that spends nothing asks under once the
// flight it joined first answered ErrRateLimited (known). Only such callers ask under it, so no
// request refused for its address's bucket can answer them that refusal again.
const unspentFlight = "/unspent"

// join is known's introspection of token, whose cache key is key, shared by every caller that asks
// under the flight name flight while it runs: a caller that finds none running opens it, and
// spend says whether the flight it opens takes from r's source address's bucket. Its wait ends
// with ctx (ErrBrokerUnreachable).
//
// A panic in the flight is its error, wrapping ErrBrokerUnreachable with the stack, for every
// caller that shares it: singleflight panics again a panic of a call that has waiters on a
// goroutine of its own, which no request's recovery reaches, so the process would stop. It is
// ErrBrokerUnreachable because no answer came, and whoever mounts this check reads any error but
// the sentinels as a failure of its own (Dispatch's proof store). The panic is logged once, there,
// at error through Options.Logger, with its value and that same stack: the flight runs once
// however many callers share it, and most callers log no more of the error than its outcome, so
// without that record a panic that recurs would read as a broker outage with no stack anywhere.
func (v *Verifier) join(ctx context.Context, r *http.Request, token string, key [sha256.Size]byte, flight string, spend bool) (timedAnswer, error) {
	if err := ctx.Err(); err != nil {
		return timedAnswer{}, fmt.Errorf("%w: %w", ErrBrokerUnreachable, err)
	}
	results := v.flight.DoChan(flight, func() (shared any, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				stack := debug.Stack()
				// The record names no part of the token, the request or the caller.
				v.logger.Error("ciphertoken: a broker token's introspection panicked",
					"panic", fmt.Sprint(recovered), "stack", string(stack))
				err = fmt.Errorf("%w: the introspection panicked: %v\n%s", ErrBrokerUnreachable, recovered, stack)
			}
		}()
		// The flight's own look at the cache: a request that waited for this flight's
		// predecessor to finish would otherwise introspect again for an answer just remembered.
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
		// Only a live answer is remembered. A refusal held even briefly would keep refusing a
		// token the broker has just issued or reinstated, and it saves nothing worth having: a
		// caller presenting a token the broker does not know is the caller the address bucket
		// above is there to slow.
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

// originFor is the origin of Options.Origins that r's proof names in its 'htu', which Verify
// checks the proof against. A proof that names none of them, or whose 'htu' cannot be read here,
// is checked against the first, and the library refuses it as it refuses any target that is not
// this request's: ErrProofInvalid, before the replay store is asked anything. A proof is spent in
// the one replay store under the target it names, so it is spent once whichever origin it names
// and whichever host the request arrived under. With one origin there is nothing to choose, and
// the proof is not read here at all.
//
// The 'htu' is read here without the proof's signature being checked: it only chooses the
// expected target, and the library's check, which verifies that signature, compares that same
// claim with it, so a proof whose claim was altered is refused there whatever was chosen.
// Scheme and host are compared as the library compares them (normalizeHTU): without case, and
// with the scheme's default port dropped, so no proof the library would accept at an origin is
// refused for having been checked against another.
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

// claimedTarget is the 'htu' claim of proof, a compact JWS, read without checking its signature
// (originFor says why that is sound), or "" when proof holds none this can read.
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

// atOrigin is r as if it had reached origin, one of the mounting program's own origins, directly:
// its URL's scheme and host and its Host are that origin's, it carries TLS state exactly when that
// origin is https, and it has no forwarding headers.
//
// The library rebuilds a proof's expected 'htu' from X-Forwarded-Proto and r.Host
// (oauth2.RequestURL), both of which a caller behind a proxy could choose, so the proof would
// name a URL the caller picked rather than one of Dispatch's. The broker answers this the same
// way for its own OAuth routes (internal/cipher/api/handlers_oauth.go, atPublicURL): the caller
// signs the origin it calls plus the request's path, and Dispatch checks against exactly that,
// for an origin it is configured to be reached at (originFor).
func (v *Verifier) atOrigin(r *http.Request, origin *proofOrigin) *http.Request {
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host, out.Host = origin.url.Scheme, origin.url.Host, origin.url.Host
	out.TLS = origin.tls
	out.Header.Del("X-Forwarded-Proto")
	out.Header.Del("X-Forwarded-Host")
	return out
}

// refused is what the library's refusal of a proof means here.
//
// The library reports every RFC 9449 Section 4.3 criterion as the one invalid_dpop_proof error,
// so the key mismatch — the criterion that tells a stolen token from a sound one, and the one
// worth its own outcome — is told apart by reading the proof's own key rather than the refusal's
// prose. ParseProof is the library's own parser and runs only on this path, behind the address
// bucket; a proof that does not even parse is no key mismatch, which is what the error from it
// means here. A failure of the replay store is the library's server_error, which is Dispatch's
// own failure and neither a refusal nor the broker's.
func (v *Verifier) refused(err error, signed *http.Request, boundJKT string) error {
	if errors.Is(err, oauth2.ErrServerError) {
		return fmt.Errorf("brokertoken: check the DPoP proof: %w", err)
	}
	if proof, parseErr := rfc9449.ParseProof(signed.Header.Get("DPoP"), proofAlgorithms); parseErr == nil && proof.Thumbprint != boundJKT {
		return ErrKeyMismatch
	}
	// The hint, never the debug field: a hint names the claim that failed and the request's own
	// method and target URI, and nothing of the token or the key.
	return fmt.Errorf("%w: %s", ErrProofInvalid, oauth2.ErrorToRFC6749Error(err).HintField)
}

// proofConfig is the rfc9449.StrategyConfig the resource check reads its window and algorithms
// from.
type proofConfig struct{}

func (proofConfig) GetDPoPAllowedJWSAlgorithms(context.Context) []string {
	return proofAlgorithmNames
}

func (proofConfig) GetDPoPClockSkew(context.Context) time.Duration     { return ProofClockSkew }
func (proofConfig) GetDPoPProofLifespan(context.Context) time.Duration { return ProofLifespan }

// GetDPoPNonceLifespan is read only where a nonce is minted (DefaultStrategy.NewDPoPNonce), which
// this package never calls, so it names no window.
func (proofConfig) GetDPoPNonceLifespan(context.Context) time.Duration { return 0 }

// withoutNonces is a replay store as the whole rfc9449.Storage the strategy takes. Dispatch
// issues no DPoP nonce: a nonce challenge is a second round trip for a proof already bound to its
// token by 'ath', so Verify asks for none (requireNonce false), and with that
// ValidateResourceAccess reaches neither of these methods —
// handler/rfc9449/strategy.go's ValidateDPoPProof skips the whole nonce branch, and
// CreateDPoPNonce is reached only from NewDPoPNonce.
//
// So each answers an error rather than a value: a release that starts asking for a nonce fails
// loudly instead of minting one nothing stored or accepting one nobody issued.
type withoutNonces struct {
	rfc9449.DPoPReplayStorage
}

// errNoNonces is why: Dispatch mints none.
var errNoNonces = errors.New("brokertoken: Dispatch issues no DPoP nonce")

func (withoutNonces) CreateDPoPNonce(context.Context, string, time.Time) error { return errNoNonces }

func (withoutNonces) IsDPoPNonceValid(context.Context, string) (bool, error) {
	return false, errNoNonces
}
