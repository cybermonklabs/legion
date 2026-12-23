// Package cipherclient is this repository's one Go client of the secrets broker's RFC 8693 token
// exchange: a machine or a person trades the platform identity it already holds for one of the
// broker's access tokens, which Dispatch and the Envoy listener read back at the broker's
// introspection route. `agent-secrets`, `agent-secrets-helper`, `legion controller start` and the
// Legion daemon's own Dispatch client (NewTokenTransport) use it; the TypeScript client of
// packages/cipher-client is its other half, and the two are held to one wire contract by the
// corpus in testdata/wire.json, which both suites replay.
//
// What the exchange is: the caller presents the subject token its platform already gives it (a
// Source), proves a key of its own with a DPoP proof (RFC 9449), and is answered an access token
// bound to that key. The answer carries no refresh token at all — the grant issues none — so a
// renewal is a fresh subject token traded again, which is why a Source is read at every trade
// rather than once. A person's sign-in trades their own Google identity token with the machine's
// as the actor token (RFC 8693 Section 2.1), which is the one request that carries two tokens.
//
// A caller sends only the public half of the key it proves: the proof embeds the public JWK, and
// no code here marshals a private member onto the wire. That key is one its process makes, a
// person's sign-in box key, or, for a role in a pod, the role's own agent-secrets key
// (MachineKey), the key the broker holds a pod session's trade to.
//
// When it trades again: at the renewal moment worked out once as a token lands (renewalAt states
// the rule: half of what the token has left) and stored on the token. Token answers the token
// until then, Run sleeps until then, and RenewalAt answers that moment for it. The TypeScript
// client of packages/cipher-client renews at the same moment, and testdata/renewal.json holds both
// clients to it (TestRenewalCorpus). The half that follows is the time Run has to land a trade
// through a broker it cannot reach, and while the token in hand is live its retries come no more
// than half of what is left of it apart (retryStep).
//
// When it waits: the broker answers 503 with Retry-After when it could not check the identity's
// token because the discovery document or the key set of that token's issuer could not be read
// (UnavailableError), and the token may well be sound once that wait has passed. The client keeps
// the moment the wait ends, read as at most a minute on (maxRetryAfter), and sends no trade before
// it: Token and AirlockPlaceholder wait for it inside their context for as long as its deadline,
// or two minutes where it has none (callBound), leaves room, and Run waits the larger of its own
// step and that wait. The TypeScript client keeps the same rule.
//
// What it refuses to do: hand out a token it could not renew. Token answers the held token while
// that token is live and the broker is merely unreachable, and answers the error once the broker
// has refused the identity, the issuer has ended the person's sign-in it trades, or the held
// token has run out, so a caller that writes only with what Token gave it never writes with no
// identity.
package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oauthrefusal"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/internal/serverwait"
)

const (
	// TokenPath is the broker's token endpoint, where every trade is posted.
	TokenPath = "/v1/oauth/token"
	// GrantTypeTokenExchange is RFC 8693's own grant name: what every trade at the broker's
	// token endpoint asks for, and what Google's security token service takes for the same
	// exchange (pool.go). The library the broker is built on spells it in a package its callers
	// cannot import.
	GrantTypeTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange"

	// CredentialRenewBefore is how long before the expiry of the launcher credential a token
	// names the client trades again, beside the access token's half life: whichever comes first
	// decides (renewalAt). The credential expires with the identity token it was traded from, an
	// hour after that token was minted, and the access token lives BROKER_ACCESS_TOKEN_SECONDS, up
	// to an hour, from the trade, so a client that traded an identity token already part spent and
	// renewed by the access token alone could trade with minutes of the credential left; the broker
	// renews no session of a machine or of a sign-in past its credential (enroll.Service.Renew). It
	// is three SignInAskEvery and seven of Run's tries, so a trade that fails is tried again more
	// than once before the credential lapses.
	CredentialRenewBefore = 15 * time.Minute
	// SignInAskEvery is how often a holder that keeps a sign-in's credential live by asking for
	// it asks (agent-secrets-helper's helper.Broker.keepSignIns): a third of CredentialRenewBefore,
	// so the first ask that finds the credential due finds more than two asks' worth of it left,
	// and a trade that fails there is tried twice more before it lapses.
	SignInAskEvery = CredentialRenewBefore / 3
	// liveMargin is how long the held token must still be good for live to answer it, so a
	// request that presents it reaches its server and is read there before it lapses. It is a
	// small part of the half of a token's life that follows its renewal moment, for a token of a
	// few minutes or more, so a renewal loop (Run) that waits out a broker that does not answer
	// leaves requests presenting the token in hand for nearly all of that half.
	liveMargin = 10 * time.Second
	// defaultRetryWait is the wait after a trade the broker did not answer or answered 5xx,
	// doubling to maxRetryWait, but while the token in hand is live no longer than half of what is
	// left of it, and never shorter than what is left of the wait a 503 asked for (retryStep). The
	// grant has no rotation window to miss, so an outage longer than one token's life is the same
	// event as a short one: the loop keeps trading until the broker answers again.
	defaultRetryWait = 15 * time.Second
	maxRetryWait     = 5 * time.Minute
	// liveRetryLeast is the shortest wait between two of Run's trades while the token in hand is
	// still live, where half of what is left of it is less (retryStep): a broker that refuses at
	// once in a token's last seconds is asked again at most once a second, not in a loop.
	liveRetryLeast = time.Second
	// unregisteredLogEvery is how often the renewal loop says again that the broker has no
	// registration for this pod's session yet, after saying so at the first such refusal.
	unregisteredLogEvery = 30 * time.Minute
	// maxRetryAfter caps the wait a 503's Retry-After asks for (UnavailableError.RetryAfter), as
	// agent-secrets-helper caps a 429's (internal/cipher/helper, maxRetryAfter), so no answer's
	// large value, the broker's or a proxy's before it, holds a trade back for longer than a
	// minute. The broker asks for the spacing of its reads of a key set that failed, 5 s by default.
	maxRetryAfter = time.Minute
	// callBound is how long one call (Token, AirlockPlaceholder) whose context has no deadline
	// waits out the broker's outages before it answers the outage (waitOut), so a caller that set
	// no deadline of its own still learns of an outage within it.
	callBound = 2 * time.Minute
	// issuerUnavailable is the code the broker's token endpoint names beside OAuth's
	// temporarily_unavailable for a trade whose subject or actor token it could not check because
	// the discovery document or the key set of that token's issuer could not be read
	// (internal/cipher/oauth, keySetUnreadable), with Retry-After.
	issuerUnavailable = "ISSUER_UNAVAILABLE"
)

// Token is one of the broker's access tokens as this client holds it.
type Token struct {
	// AccessToken is the token itself, presented as `Authorization: DPoP <token>` beside a
	// proof of the key it is bound to.
	AccessToken string
	// TokenType is the answer's token_type, DPoP for every token this grant mints.
	TokenType string
	// Expiry is when the token lapses, from the answer's expires_in.
	Expiry time.Time
	// CredentialID is the launcher credential the trade minted for this machine or sign-in
	// (oauthwire.ExtraCredentialID), under which sessions of this machine enrol. It is empty
	// where the answer carries none.
	CredentialID string
	// CredentialExpiresAt is when that credential lapses (oauthwire.ExtraCredentialExpiresAt),
	// zero where the answer carries none.
	CredentialExpiresAt time.Time
	// Scope is the space-separated OAuth scope the broker granted, empty if it granted none.
	Scope string
	// ApproveRequest is the box sign-in's approve request, nil if the answer carries none.
	ApproveRequest *ApproveRequest
	// renewsAt is when the client trades again for this token: renewalAt as of the moment it
	// landed, half of what it had left then or sooner for its launcher credential, set by read
	// from the same now as Expiry. Token answers the token until then, Run sleeps until then, and
	// RenewalAt answers it. It is the client's own reckoning, no member of the broker's answer, so
	// testdata/wire.json names it nowhere.
	renewsAt time.Time
}

// ApproveRequest is a box sign-in's request for approve. Code, ExpiresAt and VerificationURI
// are set only on the trade that opens the request. Later trades carry State alone.
type ApproveRequest struct {
	State           string
	Code            string
	ExpiresAt       time.Time
	VerificationURI string
}

// RefusedError is a trade the broker refused: a plain error naming what it said. Almost every
// one is a refusal no retry can cure — an identity no entry lists, a sign-in a person revoked,
// a token of the wrong audience — and the renewal loop stops on those rather than asking again
// every quarter minute. The exceptions are an outage, a 408 or a 429 from the broker or a proxy
// before it (oauthrefusal.Outage), its two DPoP refusals, a pod session it holds no registration
// for yet, and a person Dispatch holds (Permanent).
type RefusedError struct {
	// Status is the HTTP status of the refusal.
	Status int
	// Code and Description are the OAuth error the broker answered.
	Code, Description string
	// Identity names the identity the broker refused (refusedIdentity): a person's sign-in on
	// this machine names the person, and every machine source reads "this machine's identity".
	// Empty is a refusal of an identity no Source named.
	Identity string
	// answer is this same refusal as x/oauth2's own token-endpoint error, which Unwrap says
	// why it is kept.
	answer oauth2.RetrieveError
}

// newRefusedError is the refusal a broker answered with an OAuth error body to a trade of
// identity, as refusedIdentity names it.
func newRefusedError(identity string, status int, code, description string) *RefusedError {
	return &RefusedError{
		Status: status, Code: code, Description: description, Identity: identity,
		answer: oauth2.RetrieveError{
			Response:         &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status))},
			ErrorCode:        code,
			ErrorDescription: description,
		},
	}
}

// refusedIdentity is how a refusal of a trade of s names the identity refused. A person's sign-in
// names the person, so a person whose own sign-in the broker refused never reads "this machine".
// Every other source reads "this machine's identity", as a refusal always has: a machine source's
// Describe names configured values (a token file's path, a pool's audiences and account), which a
// refusal's text has never carried.
func refusedIdentity(s Source) string {
	if person, ok := s.(*PersonIdentity); ok {
		return person.Describe()
	}
	return "this machine's identity"
}

// Error names the identity refused (refusedIdentity) and the broker's answer: it is PrintableText.
func (e *RefusedError) Error() string { return e.PrintableText() }

// PrintableText is this refusal's sentence, built from fixed words, the identity refused (Identity,
// as refusedIdentity names it), and the answered OAuth error's own status, code and description
// alone, which is what lets internal/redact print it beside a clean broker URL as it prints that
// answer (redact.Printable). The identity is this client's own words for the source it traded,
// held before the trade, which neither the answer nor a caller writes: a fixed phrase for every
// machine source, and for a person's sign-in the person that sign-in's record names
// (PersonIdentity.Describe). The code and description go in as the broker wrote them, so where
// they, or the identity, hold a control character redact prints the answer's own quoted text
// instead. A caller's words around this error still print nothing there.
func (e *RefusedError) PrintableText() string {
	identity := e.Identity
	if identity == "" {
		identity = "the identity traded"
	}
	status := 0
	if e.answer.Response != nil {
		status = e.answer.Response.StatusCode
	}
	if e.answer.ErrorDescription == "" {
		return fmt.Sprintf("the secrets broker refused %s: HTTP %d %s", identity, status, e.answer.ErrorCode)
	}
	return fmt.Sprintf("the secrets broker refused %s: HTTP %d %s: %s", identity, status, e.answer.ErrorCode, e.answer.ErrorDescription)
}

// Unwrap is this refusal as the answered OAuth token-endpoint error it is, which is how every
// caller of this package reads it. A broker failure is printed through internal/redact, whose
// allow-list prints an error's own text only where it can prove that text carries nothing of
// the URL the deployment configured, and an answered HTTP refusal is one of the kinds it
// passes, with this refusal's sentence over it (PrintableText). Without this a refusal read as
// an unplaceable failure and printed as "the request failed", losing the broker's reason — that
// the request names no session, that no entry lists this account — which is the only part a
// person can act on; beside a broker URL that carries a credential, whose text redact prints no
// part of, the status on this answer is what names the refusal rather than that same "the
// request failed".
func (e *RefusedError) Unwrap() error { return &e.answer }

// Permanent reports whether this refusal is one no retry can cure, which every refusal is but
// five.
//
// An outage (oauthrefusal.Outage): a 408, a broker or a proxy before it that did not take the
// request, and the broker's 429, whatever OAuth error either body names; no 5xx is a refusal,
// which is read only from a 4xx. The token endpoint spends a bucket per source address, and a
// bucket refills. A client that stopped trading on one would stop for good over a burst — its
// own, or that of another process behind the same address — or over one request a proxy did not
// pass on, and enrol nothing once the credential it holds lapsed, with nothing but a restart to
// cure it.
//
// `invalid_dpop_proof`, which is what the broker answers a proof whose iat is outside its 60 s
// skew window. A helper started at boot, before NTP has corrected the clock, would otherwise
// stop trading for good and hold no launcher credential until somebody restarted it; the next
// trade after the correction succeeds.
//
// `use_dpop_nonce`, which the transport already retries once with the nonce the answer carried
// (dpop.go). One that reaches here is an answer that carried no nonce, or a nonce the broker
// then refused in turn — a server state the next trade can find changed.
//
// A pod session the broker holds no registration for yet (PodSessionUnregistered): a pod's
// trade can reach the broker before its daemon's or its session watch's registration does, and
// a registrar can be down for minutes, so the trade that follows the registration succeeds.
//
// `membership_held` (oauthwire.MembershipHeld): Dispatch holds the person this credential
// names, because Google refused their Dispatch sign-in, or no refresh has confirmed them for 24
// hours. A hold revokes nothing, and the person's next Dispatch sign-in, or the next refresh that
// confirms them, ends it, so the identity this client trades is served again then with no new
// login. A client that stopped on it would need a restart after every hold.
func (e *RefusedError) Permanent() bool {
	switch {
	case oauthrefusal.Outage(e.Status), e.Code == "invalid_dpop_proof", e.Code == "use_dpop_nonce", e.PodSessionUnregistered(),
		e.Code == oauthwire.MembershipHeld:
		return false
	}
	return true
}

// PodSessionUnregistered reports whether this is the broker's refusal of a pod whose session no
// registration names yet: invalid_grant, its description beginning
// oauthwire.PodSessionNotRegistered and a colon. The same words under another code, or anywhere
// but at the start, are some other refusal.
func (e *RefusedError) PodSessionUnregistered() bool {
	return e.Code == "invalid_grant" && strings.HasPrefix(e.Description, oauthwire.PodSessionNotRegistered+":")
}

// IsFinalRefusal reports whether err ends the identity a client trades, which no retry cures: the
// broker refusing it for good (RefusedError.Permanent), or the issuer refusing to renew the
// person's sign-in the client trades (ErrSignInEnded, from DeviceFlow.Refresh through
// PersonIdentity). Token drops the token in hand on one, though it is still live, and Run stops on
// one, as the TypeScript client's isFinalRefusal decides for both.
func IsFinalRefusal(err error) bool {
	var refused *RefusedError
	return (errors.As(err, &refused) && refused.Permanent()) || errors.Is(err, ErrSignInEnded)
}

// UnavailableError is a trade the broker did not take because it could not then: an answer of
// 5xx. It is never a refusal (RefusedError, which is read only from a 4xx) and never final
// (IsFinalRefusal), so every caller that reads each failure but a permanent RefusedError as one a
// later trade may cure reads it so. The outage the broker names is its answer when it could not
// check the identity's token because the discovery document or the key set of that token's issuer
// could not be read: 503 temporarily_unavailable with the code ISSUER_UNAVAILABLE
// (IssuerUnavailable) and a Retry-After of the spacing of its reads of that set. A 503 that asks
// for a wait keeps this client from sending a trade before that wait has passed (outageLeft).
type UnavailableError struct {
	// Status is the answer's HTTP status.
	Status int
	// OAuthError and Code are the answer's `error` and `code` members as the broker wrote them,
	// empty where it named none: temporarily_unavailable and ISSUER_UNAVAILABLE through a
	// discovery document or key set that could not be read.
	OAuthError, Code string
	// RetryAfter is the wait the answer's Retry-After names (serverwait.Read), read as at most
	// maxRetryAfter, and zero where it names none.
	RetryAfter time.Duration
	// text is Error's: the token endpoint as a message may print it, the status, and the
	// answer's error as the address lets it print (cipheraddr.Address.Words), after the outage
	// where the answer names it. unquoted is text with no word of the answer's error but a
	// registered code (withCode), as AirlockPlaceholder answers it (unquotedAnswer).
	text, unquoted string
}

// Error names the endpoint and the status, and the outage where the answer names it
// (IssuerUnavailable).
func (e *UnavailableError) Error() string { return e.text }

// IssuerUnavailable reports whether this is the broker's answer that it could not check the
// identity's token, because the discovery document or the key set of that token's issuer could
// not be read.
func (e *UnavailableError) IssuerUnavailable() bool { return e.Code == issuerUnavailable }

// outageGate is the wait a 503 asked for: no trade goes to the broker before until, and a call
// that would send one is answered outage instead.
type outageGate struct {
	until  time.Time
	outage *UnavailableError
}

// Config is one client: the broker it trades at, the identity it trades, and the key it proves.
type Config struct {
	// BrokerURL is the broker's base URL, with or without the slashes it ends in: New drops
	// every one of them (WithoutTrailingSlashes), and an address that is nothing but slashes
	// counts as no broker URL at all. It is a cipheraddr.Address so that no log line or error of
	// this client can print the credential such an address may carry.
	BrokerURL cipheraddr.Address
	// Key is the DPoP key this client proves, whose public half alone reaches the broker. A
	// person's sign-in proves the box key `agent-secrets login` made, and a role in a pod its own
	// agent-secrets key (MachineKey); every other caller proves a key it made at start.
	Key *ecdsa.PrivateKey
	// Subject is the identity being traded.
	Subject Source
	// Actor is the machine a person signed in on, presented as the actor token beside their own
	// Google identity token. Nil for every trade a machine makes for itself.
	Actor Source
	// Session is the session name the minted token carries, which an entry that fixes one
	// refuses to be told and an entry that fixes none requires.
	Session string
	// Projects is the projects the minted token names, sorted and each once (TradeProjects reads
	// them from AGENT_SECRETS_PROJECTS), sent as oauthwire.FormProjects. Only a trade that acts as
	// its person sets it, and the broker names only projects that person may see; a machine
	// trading for itself sets none, since its entry decides its project. natsprobe's trade sets
	// it. Nil sends no parameter at all.
	Projects []string
	// NoLauncherCredential declines the launcher credential this identity holds
	// (oauthwire.FormLauncherCredential), for a caller that wants a Dispatch access token and
	// nothing else: a trade that asks writes a launcher_credentials row and a token_login
	// audit row, both of which an operator reads through, and nothing removes either. The zero
	// value asks, because every caller of this package that goes on to enrol a session or read
	// a secret — `agent-secrets`, `agent-secrets-helper`, a sign-in — could do nothing without
	// the credential. The callers that set it enrol nothing: `legion controller start`'s one
	// check that the controller's machine can hold a Dispatch credential at all
	// (controller_dispatch_token.go), whose key dies with the call. A person's trade may not
	// set it at all: a sign-in holds its credential, and the broker refuses one that declines
	// (invalid_request, oauth.personDeclinesNothing).
	NoLauncherCredential bool
	// Scope is the OAuth scope this trade asks for, sent as the form's scope: oauthwire.ScopeRead
	// narrows the minted token to reading, on the identity the same trade would have had. Empty
	// sends no parameter, which is every Go trade of this release: no Go caller makes a read
	// trade, and this client sends no holder proof (oauthwire.HeaderDPoPHolder).
	Scope string
	// AsOf is the cut a read trade asks for (oauthwire.FormAsOf), an RFC 3339 time sent as
	// written. Empty sends no parameter. The broker refuses a cut beside any scope but
	// oauthwire.ScopeRead.
	AsOf string
	// ApproveRequest sends approve=true to ask for approve on a new box sign-in. Leave it
	// unset on the client that polls for the decision.
	ApproveRequest bool
	// HTTP is the client every call goes through; nil is http.DefaultClient. The DPoP proof is
	// signed by a transport this client wraps around it, so a caller passing its own client
	// keeps its timeout and its dialler.
	HTTP *http.Client
	// UserAgent identifies the caller's build in broker logs. Empty uses Go's default.
	UserAgent string
	// Log records each trade and each failed renewal: the identity, the session and the
	// broker's refusal code, never a token. Nil logs nothing.
	Log *slog.Logger
	// Now and After are time.Now and time.After unless a test replaces them.
	Now   func() time.Time
	After func(time.Duration) <-chan time.Time
}

// Client presents broker access tokens, either exchanged here or issued by the session runtime.
type Client struct {
	brokerURL cipheraddr.Address
	key       *ecdsa.PrivateKey
	subject   Source
	actor     Source
	session   string
	file      *tokenFile
	// projects is Config.Projects in its form spelling (oauthwire.JoinProjects), empty for none.
	projects string
	// noLauncherCredential is Config.NoLauncherCredential: this trade declines the credential.
	noLauncherCredential bool
	// scope and asOf are Config.Scope and Config.AsOf, each sent only when set.
	scope          string
	asOf           string
	approveRequest bool
	http           *http.Client
	userAgent      string
	log            *slog.Logger
	now            func() time.Time
	after          func(time.Duration) <-chan time.Time
	// wake carries a Wake to the renewal loop's sleep, one slot deep: the instruction is "trade
	// now", which two of are one.
	wake chan struct{}

	// mu serialises the trades, and every write of held with them: one trade runs at a time, and
	// no token is replaced by what an older trade answered.
	mu sync.Mutex
	// held is the token this client holds: nil before its first trade, after Drop, and after a
	// failed trade with nothing live left. Only a holder of mu writes it, and live reads it
	// without mu, so a request that finds a token still good here never queues behind a trade.
	held atomic.Pointer[Token]
	// gate is the wait the broker's last 503 with a Retry-After asked for (outageLeft), nil
	// before any. send writes it, and every reader reads it without mu, so a call that finds a
	// wait running answers at once, whatever trade holds mu.
	gate atomic.Pointer[outageGate]
}

// WithoutTrailingSlashes is raw without the slashes it ends in: the one rule both halves of this
// client read an address by, the TypeScript half's being `withoutTrailingSlashes` in
// packages/contracts/src/trailing-slash.ts. An operator types the address by hand into a unit
// file, a pod's environment or a shell, so an address ending in more than one slash is a typo
// rather than a shape to refuse; dropping one slash of two would leave this half posting
// `//v1/...` where the other half posts `/v1/...`, and a proof's htu is the URL the caller built,
// so a path the broker's own mux then cleans no longer matches the proof and the trade is refused
// naming the credential rather than the URL an operator could fix.
func WithoutTrailingSlashes(raw string) string { return strings.TrimRight(raw, "/") }

// New is the client Config describes. It refuses a configuration that could never trade — no
// broker, no key, no identity — rather than failing at the first call.
func New(cfg Config) (*Client, error) {
	brokerURL := cipheraddr.New(WithoutTrailingSlashes(strings.TrimSpace(cfg.BrokerURL.Raw())))
	switch {
	case brokerURL.Empty():
		return nil, errors.New("brokerclient: no broker URL")
	case cfg.Key == nil:
		return nil, errors.New("brokerclient: no DPoP key: a trade is judged on a proof of the caller's own key")
	case cfg.Subject == nil:
		return nil, errors.New("brokerclient: no subject token source: nothing names the identity to trade")
	}
	if oauthwire.ValidProjects(cfg.Projects) != nil {
		return nil, fmt.Errorf("brokerclient: the projects to trade for are not at most %d project keys, sorted and each named once", oauthwire.MaxProjects)
	}
	client := &Client{
		wake:                 make(chan struct{}, 1),
		brokerURL:            brokerURL,
		key:                  cfg.Key,
		subject:              cfg.Subject,
		actor:                cfg.Actor,
		session:              cfg.Session,
		projects:             oauthwire.JoinProjects(cfg.Projects),
		noLauncherCredential: cfg.NoLauncherCredential,
		scope:                cfg.Scope,
		asOf:                 cfg.AsOf,
		approveRequest:       cfg.ApproveRequest,
		http:                 cfg.HTTP,
		userAgent:            cfg.UserAgent,
		log:                  cfg.Log,
		now:                  cfg.Now,
		after:                cfg.After,
	}
	if client.http == nil {
		client.http = http.DefaultClient
	}
	if client.now == nil {
		client.now = time.Now
	}
	if client.after == nil {
		client.after = time.After
	}
	return client, nil
}

// Key is the key this client proves, whose public half the broker records: a caller that enrols
// under the minted credential signs with it.
func (c *Client) Key() *ecdsa.PrivateKey { return c.key }

// Now is the present on the client's clock: Config.Now's, time.Now where it names none.
func (c *Client) Now() time.Time { return c.now() }

// Token is a live access token: the held one until the renewal moment stored on it as it landed
// (Token.renewsAt, as the TypeScript client holds HeldToken.renewsAt in
// packages/cipher-client/src/token-client.ts), and otherwise a fresh trade. A trade the broker did
// not answer, or answered with a refusal a later trade may cure (an outage, a 408 or a 429; a DPoP
// refusal; a pod session it holds no registration for yet; a person Dispatch holds), while the
// held token is still live answers that token, since a client that already holds an identity need
// not stop for a broker that is merely down or busy; a refusal no retry can cure (IsFinalRefusal: the
// broker's RefusedError.Permanent, or a sign-in the issuer has ended, ErrSignInEnded), and a
// failure with nothing live left, answer the error and drop the token in hand, so no caller writes
// with no identity.
//
// A 503 that asks for a wait (an UnavailableError with a RetryAfter, the broker's answer when it
// could not read the discovery document or the key set of the identity's issuer among them) is
// waited out where no live token is in hand: Token sends no trade before the wait has passed and
// then trades again, for as long as ctx's deadline, or callBound where it has none, leaves room
// for the next wait, and then answers the outage, saying how long it tried (waitOut). A call
// whose deadline leaves no room for the wait answers the outage at once and sends nothing. The
// wait holds no lock, so neither Run, Drop nor another Token waits behind it, and a held token
// still live is answered at once through it, with no trade and no wait. Every other failure is
// answered after one trade; a caller that waits for a registration to land runs Run, which
// trades again.
func (c *Client) Token(ctx context.Context) (*Token, error) {
	if c.file != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return c.file.token(c.session, c.now)
	}
	return waitOut(ctx, c, func() (*Token, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.token(ctx)
	})
}

// token is one pass of Token, under c.mu: the held token until its renewal moment; while a wait
// the broker asked for is running (outageLeft), the held token where it is still live and that
// outage otherwise, with no trade; and otherwise a trade, answered by the rule Token states.
func (c *Client) token(ctx context.Context) (*Token, error) {
	held := c.held.Load()
	now := c.now()
	if held != nil && now.Before(held.renewsAt) {
		return held, nil
	}
	if _, outage := c.outageLeft(now); outage != nil {
		if held != nil && now.Before(held.Expiry) {
			return held, nil
		}
		c.held.Store(nil)
		return nil, outage
	}
	token, err := c.tradeHeld(ctx)
	if err == nil {
		return token, nil
	}
	if held := c.held.Load(); held != nil && c.now().Before(held.Expiry) {
		c.logRetried(ctx, err, held, "the token in hand is still live")
		return held, nil
	}
	c.held.Store(nil)
	return nil, err
}

// waitOut is attempt's answer once each wait a 503 asked for is waited out. While attempt answers
// an UnavailableError and a wait the broker asked for is still running (outageLeft: the one that
// answer asked for, or one another call's answer asked for since), it waits for that wait to pass,
// holding no lock, and calls attempt again, for as long as the call's bound leaves room for the
// wait: ctx's deadline, or callBound after the call began where ctx has none. A wait that would
// end at or past that bound is not begun: the outage is answered at once, naming how long the call
// tried, as it is when ctx ends during a wait. Every other answer is attempt's own. The bound is
// read on the client's clock (c.now) as what was left of ctx's deadline when the call began,
// which on the wall clock is the deadline itself.
func waitOut[T any](ctx context.Context, c *Client, attempt func() (T, error)) (T, error) {
	started := c.now()
	end, deadlined := started.Add(callBound), false
	if deadline, ok := ctx.Deadline(); ok {
		end, deadlined = started.Add(time.Until(deadline)), true
	}
	var none T
	for {
		answer, err := attempt()
		var outage *UnavailableError
		if !errors.As(err, &outage) {
			return answer, err
		}
		now := c.now()
		left, waiting := c.outageLeft(now)
		switch {
		case waiting == nil:
			return answer, err
		case !now.Add(left).Before(end):
			bound := "this call's deadline"
			if !deadlined {
				bound = fmt.Sprintf("the %s a call with no deadline tries for", callBound)
			}
			return none, fmt.Errorf("%w; tried for %s, and the wait of %s the broker asked for runs past %s", err, now.Sub(started), left, bound)
		}
		select {
		case <-ctx.Done():
			return none, fmt.Errorf("%w; tried for %s, until the call's context ended", err, c.now().Sub(started))
		case <-c.after(left):
		}
	}
}

// outageLeft is what is left at now of the wait the broker's last 503 with a Retry-After asked
// for, and that answer; zero and nil once the wait has passed, or where none asked for one.
func (c *Client) outageLeft(now time.Time) (time.Duration, *UnavailableError) {
	if gate := c.gate.Load(); gate != nil && now.Before(gate.until) {
		return gate.until.Sub(now), gate.outage
	}
	return 0, nil
}

// waitOutage waits out what is left of the wait a 503 asked for (outageLeft), holding no lock, and
// reports false when ctx ended first. No trade goes to the broker before that wait has passed, so
// a Wake does not cut it short: the trade that follows the wait is the one the Wake asks for.
func (c *Client) waitOutage(ctx context.Context) bool {
	for {
		left, outage := c.outageLeft(c.now())
		if outage == nil {
			return true
		}
		if !c.sleep(ctx, left) {
			return false
		}
	}
}

// live is the held token while it is good for at least liveMargin more, and nil otherwise. It
// takes no lock, so it never waits on a trade in flight: a caller holding a token past its
// renewal moment presents it while a renewal loop (Run) trades for the next one, or waits out a
// broker that does not answer or hangs, rather than queue behind that trade (NewTokenTransport).
func (c *Client) live() *Token {
	if held := c.held.Load(); held != nil && c.now().Add(liveMargin).Before(held.Expiry) {
		return held
	}
	return nil
}

// Drop forgets token when it is still the one this client holds, so the next Token trades afresh
// rather than answering it again: for a caller a server has told that the token it presented is
// no longer live, such as one the broker ended at a revoke before it lapsed (NewTokenTransport).
// It clears the held token as the TypeScript client's drop() does
// (packages/cipher-client/src/token-client.ts), but only while that is the token named: a trade
// that landed since the caller was answered holds a fresh token, and dropping it would cost the
// next caller a trade for nothing.
func (c *Client) Drop(token *Token) {
	if token == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if held := c.held.Load(); held != nil && held.AccessToken == token.AccessToken {
		c.held.Store(nil)
	}
}

// Run keeps one token live until ctx ends, handing each one to onToken as it lands: the first
// trade, and every renewal, traded at the renewal moment stored on the token in hand as it landed
// (Token.renewsAt). It is the shape a caller with something to keep fresh takes — a credential to
// install, a token file to rewrite — and nothing of that caller restarts across a renewal.
//
// It stops with a plain error on a refusal no retry can cure (IsFinalRefusal) — the broker refusing
// the identity for good (RefusedError.Permanent), or the issuer ending the person's sign-in it
// trades (ErrSignInEnded) — dropping the token in hand as Token does, so a Token on this client
// after Run returns asks again rather than answering it; and it stops when onToken fails. A
// broker that does not answer, or answers with an outage (a 5xx, a 408 or a 429), either of its
// DPoP refusals, that it holds no registration for this pod's session yet, or that Dispatch holds
// the person the identity names, is retried, from defaultRetryWait doubling to maxRetryWait, for
// as long as ctx lives: an outage past the token's own life is the same event as a short one,
// since this grant has no rotation window to miss, a host whose clock NTP corrects after boot
// trades again on the next pass rather than holding no credential until somebody restarts it, a
// pod whose trade reached the broker before its registration did trades once that registration
// lands, however long it takes, and a person whom Dispatch held is traded again after their next
// Dispatch sign-in, or the next refresh that confirms them, with nothing restarted. A missing
// registration is logged once, naming the session, and again every unregisteredLogEvery while it
// lasts, rather than at every trade. A cancelled ctx is no error.
//
// While the token in hand is still live, no wait between two trades is longer than half of what is
// left of it, nor shorter than liveRetryLeast (retryStep): the doubling steps alone would leave the
// last minutes of the token's life with no trade in them, so a stall that ended there would still
// lapse it. What that buys, read from the moment a failed trade ends: the next trade lands before
// the token lapses where the wait after it (half of what is left then, at least liveRetryLeast,
// and what is left of the wait a 503 asked for where that is longer) and a trade that is answered
// both fit in what the token has left. Each failure halves what is left, so the trades this adds
// grow only with the logarithm of the token's life.
//
// A 503 that asks for a wait (an UnavailableError with a RetryAfter) is retried so too, after the
// larger of the loop's own step and what is left of that wait, and the loop sends no trade before
// a wait the broker asked for has passed, whichever call's answer asked for it (waitOutage). Such a
// wait holds no lock, and the loop keeps the token in hand through it, as through any outage.
func (c *Client) Run(ctx context.Context, onToken func(context.Context, *Token) error) error {
	if c.file != nil {
		return errTokenFileTrade
	}
	wait := defaultRetryWait
	// since is when the broker first refused this pod's session as unregistered, and logged when
	// the loop last said so; both are zero until such a refusal, and again once a trade lands.
	var since, logged time.Time
	for {
		if !c.waitOutage(ctx) {
			return nil
		}
		c.mu.Lock()
		token, err := c.tradeHeld(ctx)
		held := c.held.Load()
		c.mu.Unlock()
		switch {
		case err == nil:
			if !since.IsZero() {
				// The wait was said; so is its end, once, as the TypeScript client says it.
				c.logf(ctx, "the secrets broker answered this pod's session once it was registered",
					"session", c.session, "waited", c.now().Sub(since))
			}
			wait = defaultRetryWait
			since, logged = time.Time{}, time.Time{}
			if err := onToken(ctx, token); err != nil {
				return err
			}
			// The renewal comes at the moment stored on the token as it landed: one worked out
			// again after onToken would come later, by half of onToken's time.
			if !c.sleep(ctx, token.renewsAt.Sub(c.now())) {
				return nil
			}
			continue
		case ctx.Err() != nil:
			return nil
		}
		var refused *RefusedError
		isRefusal := errors.As(err, &refused)
		now := c.now()
		left, _ := c.outageLeft(now)
		step := retryStep(wait, left, held, now)
		switch {
		case IsFinalRefusal(err):
			return err
		case isRefusal && refused.PodSessionUnregistered():
			if since.IsZero() {
				since = now
			}
			if logged.IsZero() || now.Sub(logged) >= unregisteredLogEvery {
				c.logf(ctx, "the secrets broker has no registration for this pod's session yet; trading again until it lands",
					"session", c.session, "waited", now.Sub(since), "error", err.Error(), "in", step.String())
				logged = now
			}
		default:
			c.logRetried(ctx, err, held, "asking again", "in", step.String())
		}
		if !c.sleep(ctx, step) {
			return nil
		}
		if wait *= 2; wait > maxRetryWait {
			wait = maxRetryWait
		}
	}
}

// RenewalAt is the renewal moment stored on token as it landed (Token.renewsAt): when Run trades
// again after handing token to onToken, and until when Token answers token while it holds it,
// however long after the landing the caller asks. It reads token alone, so it never waits on a
// trade in progress. A Token built by hand carries no stored moment, having landed through no
// trade, so RenewalAt works one out for it by renewalAt as of now. A caller that holds an older
// token beside the one Run handed it reads from this whether the older one outlives the wait.
func (c *Client) RenewalAt(token *Token) time.Time {
	if token.renewsAt.IsZero() {
		return c.renewalAt(token, c.now())
	}
	return token.renewsAt
}

func retriedTrade(err error) (string, []any) {
	var refused *RefusedError
	if errors.As(err, &refused) {
		return "the secrets broker refused a trade, which a later trade may cure",
			[]any{"status", refused.Status, "code", refused.Code, "error", err.Error()}
	}
	return "a trade got no usable answer from the secrets broker", []any{"error", err.Error()}
}

// logRetried says that a trade failed with err, a failure a later trade may cure, while held is
// the token in hand (nil for none), and what the caller does now (then, with extra beside it). It
// says so at INFO while the launcher credential held names is not yet due for its trade
// (credentialDueAt), since the access token alone was and it is still live; and at WARN once the
// credential is due, naming when it expires. The broker renews no machine's own session and no
// person's sign-in session under a lapsed credential (enroll.Service.Renew), so each such session
// enrolled under it ends one lease after it lapses unless a later trade lands first. A pod's
// session is not held to its credential, and the line names the two that are.
func (c *Client) logRetried(ctx context.Context, err error, held *Token, then string, extra ...any) {
	what, attrs := retriedTrade(err)
	attrs = append(attrs, extra...)
	due, named := credentialDueAt(held)
	if !named || c.now().Before(due) {
		c.logf(ctx, what+"; "+then, attrs...)
		return
	}
	c.logAt(ctx, slog.LevelWarn, what+"; "+then+", but the launcher credential in hand expires soon: once it has, the broker renews no machine's own session and no person's sign-in session enrolled under it, and each ends one lease later unless a later trade lands first",
		append([]any{"credential_id", held.CredentialID, "credential_expires_at", held.CredentialExpiresAt.UTC().Format(time.RFC3339)}, attrs...)...)
}

// credentialDueAt is when the launcher credential token names falls due for a trade,
// CredentialRenewBefore ahead of its expiry: the one place that window is worked out, which
// renewalAt trades by and logRetried warns by. named is false for no token, or one that names no
// credential expiry.
func credentialDueAt(token *Token) (due time.Time, named bool) {
	if token == nil || token.CredentialExpiresAt.IsZero() {
		return time.Time{}, false
	}
	return token.CredentialExpiresAt.Add(-CredentialRenewBefore), true
}

// renewalAt is when to trade again for token as of now: by its access token, once half of what it
// has left has passed (halfLeft), and now for a token already past its expiry. The other half is
// the time a renewal loop has to land a trade through a broker it cannot reach for minutes, such
// as from a machine whose name lookups stall (Run, retryStep), and a short token — a deployment
// that mints short tokens, or a dev stack proving a renewal in seconds — is still held until its
// half life rather than traded again soon after it lands, which would spend the broker's
// per-address token bucket in a loop and end in a 429. The TypeScript client's BrokerTokenClient
// renews at the same moment (renewalAt in packages/cipher-client/src/token-client.ts), and
// testdata/renewal.json holds the two to it (TestRenewalCorpus).
//
// A token that names its launcher credential's expiry is traded again by that too, where it comes
// first: when the credential falls due (credentialDueAt), or at half of its life where that is
// later (renewalBy). That part is this client's alone: a TypeScript client holds no session under
// the credential (none of them reads its id), so its credential's life decides nothing for it. A
// credential already past its expiry as its token lands (a clock far off the broker's) is no
// moment to trade at: the access token decides, so such an answer cannot make the client trade
// without pause.
func (c *Client) renewalAt(token *Token, now time.Time) time.Time {
	at := halfLeft(token.Expiry, now)
	if due, named := credentialDueAt(token); named && token.CredentialExpiresAt.After(now) {
		if credential := renewalBy(due, token.CredentialExpiresAt, now); credential.Before(at) {
			at = credential
		}
	}
	return at
}

// halfLeft is the moment half of what is left, as of now, of something that lapses at end has
// passed, and now once end has passed.
func halfLeft(end, now time.Time) time.Time {
	if left := end.Sub(now); left > 0 {
		return now.Add(left / 2)
	}
	return now
}

// renewalBy is when to trade again, as of now, for what falls due at due and lapses at end: the
// later of due and half of what is left (halfLeft), and now once end has passed.
func renewalBy(due, end, now time.Time) time.Time {
	if !end.After(now) {
		return now
	}
	if half := halfLeft(end, now); half.After(due) {
		return half
	}
	return due
}

// retryStep is how long Run waits, as of now, after a trade that failed: its own step, wait, but
// while held, the token in hand, is still live no longer than half of what is left of it nor
// shorter than liveRetryLeast, and never shorter than outage, what is left of the wait a 503 asked
// for, since no trade goes before that wait has passed.
func retryStep(wait, outage time.Duration, held *Token, now time.Time) time.Duration {
	if held != nil && now.Before(held.Expiry) {
		wait = min(wait, max(liveRetryLeast, held.Expiry.Sub(now)/2))
	}
	return max(wait, outage)
}

// sleep waits d, reporting false when ctx ended first. A Wake cuts the wait short, so the
// caller trades at once rather than at the renewal it was waiting for.
func (c *Client) sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-ctx.Done():
		return false
	case <-c.wake:
		return true
	case <-c.after(d):
		return true
	}
}

// Wake makes the renewal loop trade now rather than at the renewal it is waiting for, and is
// how a caller that has just thrown the credential away — the broker refused a launcher proof
// signed with it — gets another without waiting out the token's life. It never blocks: a wake
// already waiting is the same instruction, and a client with no loop running trades at its next
// Token anyway, so the one sent to nobody is spent by the next sleep and costs one early trade.
func (c *Client) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// logf says message at INFO (logAt).
func (c *Client) logf(ctx context.Context, message string, args ...any) {
	c.logAt(ctx, slog.LevelInfo, message, args...)
}

// logAt says message at level, after the broker and the identity this client trades, and nothing
// where the client has no log: every line of the client's goes through it.
func (c *Client) logAt(ctx context.Context, level slog.Level, message string, args ...any) {
	if c.log == nil {
		return
	}
	c.log.Log(ctx, level, message, append([]any{"broker", c.brokerURL, "identity", c.subject.Describe()}, args...)...)
}

// tradeHeld is trade, leaving in c.held what the trade leaves in hand: the new token when one
// lands, and nothing on a refusal no retry can cure (IsFinalRefusal), since the token in hand is
// then the ended identity's; every other failure leaves the token in hand as it was. Token and
// Run both trade through it, so the two keep one rule. The caller holds c.mu.
func (c *Client) tradeHeld(ctx context.Context) (*Token, error) {
	token, err := c.trade(ctx)
	switch {
	case err == nil:
		c.held.Store(token)
	case IsFinalRefusal(err):
		c.held.Store(nil)
	}
	return token, err
}

// trade is one RFC 8693 exchange: the subject token this moment's Source answers, the actor
// token where a person is signing in, the session name, whether this trade declines the launcher
// credential its identity holds, the scope and the cut a read trade asks for, and a DPoP proof of
// this client's key.
func (c *Client) trade(ctx context.Context) (*Token, error) {
	subject, subjectType, err := c.subject.Token(ctx)
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"grant_type":         {GrantTypeTokenExchange},
		"client_id":          {oauthwire.ExchangeClientID},
		"subject_token":      {subject},
		"subject_token_type": {subjectType},
	}
	if c.session != "" {
		form.Set(oauthwire.FormSession, c.session)
	}
	if c.projects != "" {
		// Sent only when there is a list: a trade naming none reads exactly as one written before
		// the parameter existed.
		form.Set(oauthwire.FormProjects, c.projects)
	}
	// Each sent only when set: a trade that asks for neither reads exactly as one written before
	// the parameters existed.
	if c.scope != "" {
		form.Set("scope", c.scope)
	}
	if c.asOf != "" {
		form.Set(oauthwire.FormAsOf, c.asOf)
	}
	if c.approveRequest {
		form.Set(oauthwire.FormApprove, "true")
	}
	if c.noLauncherCredential {
		// Sent only to decline: an absent parameter asks, so a broker that has never heard of
		// this parameter answers a client that does ask exactly as it always has.
		form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	}
	if c.actor != nil {
		actor, actorType, err := c.actor.Token(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the machine this person signed in on: %w", err)
		}
		if actorType == oauthwire.SubjectTokenTypeGoogle {
			// The same token under the type that says what it proves here: not who is
			// asking, but which box the person is asking from.
			actorType = oauthwire.ActorTokenTypeMachine
		}
		form.Set("actor_token", actor)
		form.Set("actor_token_type", actorType)
	}
	answer, err := c.post(ctx, form)
	if err != nil {
		return nil, err
	}
	c.logf(ctx, "traded an identity for one of the broker's access tokens",
		"session", c.session, "credential", answer.CredentialID, "expires", answer.Expiry.UTC().Format(time.RFC3339))
	return answer, nil
}

// tokenAnswer is the broker's token answer as this client reads it. Every member the contract
// names is here, with the code the broker names beside a 5xx's error (UnavailableError.Code), and
// nothing else is read: the corpus holds the client to exactly the contract's set.
type tokenAnswer struct {
	AccessToken         string      `json:"access_token"`
	TokenType           string      `json:"token_type"`
	IssuedTokenType     string      `json:"issued_token_type"`
	ExpiresIn           json.Number `json:"expires_in"`
	RefreshToken        string      `json:"refresh_token"`
	CredentialID        string      `json:"credential_id"`
	CredentialExpiresAt string      `json:"credential_expires_at"`
	Scope               string      `json:"scope"`
	ApproveRequest      *struct {
		State           string          `json:"state"`
		Code            string          `json:"code"`
		ExpiresAt       json.RawMessage `json:"expires_at"`
		VerificationURI string          `json:"verification_uri"`
	} `json:"approve_request"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
	Code             string `json:"code"`
}

// post sends one trade and reads the answer. A refusal the broker answered with an OAuth error
// is a RefusedError, a 5xx an UnavailableError; everything else — a broker that did not answer, an
// answer that is not this grant's — is an error a renewal may ask about again, as a 5xx is.
//
// The endpoint is built from the address's Raw, since the request must reach the broker as
// configured; every error names it as shown, cipheraddr's Call of it, and wraps a failure of the
// request itself through the address's Error, so no error of a trade carries a user name,
// password, query or fragment the configured address holds.
func (c *Client) post(ctx context.Context, form url.Values) (*Token, error) {
	body, shown, err := c.send(ctx, form)
	if err != nil {
		return nil, err
	}
	var answer tokenAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, c.notJSON(shown, err)
	}
	return c.read(shown, answer)
}

// send posts one trade and answers the body of a 2xx answer that is JSON, and the token endpoint
// as a message may print it; every other answer is post's error, a refusal the broker answered
// with an OAuth error a RefusedError and a 5xx an UnavailableError. While a wait a 503 asked for is
// still running (outageLeft), it sends nothing and answers that 503's UnavailableError: every
// trade of this client goes through here, so none reaches the broker before the wait has passed.
func (c *Client) send(ctx context.Context, form url.Values) ([]byte, string, error) {
	endpoint := c.brokerURL.Raw() + TokenPath
	shown := c.brokerURL.Call(endpoint)
	if _, outage := c.outageLeft(c.now()); outage != nil {
		return nil, shown, outage
	}
	ctx, cancel := context.WithTimeout(ctx, tradeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, shown, c.brokerURL.Error(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	base := c.http.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	// The form carries the subject token, and the actor token on a person's trade, so a
	// redirect is refused (redirects.Refused): a broker answering 3xx, or anyone answering for
	// it, gets the 3xx back as the non-2xx it is, and its Location is sent nothing.
	proofed := redirects.Refused(&http.Client{Transport: NewDPoPTransport(c.key, base), Timeout: c.http.Timeout})
	resp, err := proofed.Do(req)
	if err != nil {
		return nil, shown, fmt.Errorf("trade %s at %s: %w", c.subject.Describe(), shown, c.brokerURL.Error(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, shown, fmt.Errorf("read the broker's answer from %s: %w", shown, c.brokerURL.Error(err))
	}
	var answer tokenAnswer
	if err := json.Unmarshal(body, &answer); err != nil && resp.StatusCode/100 == 2 {
		return nil, shown, c.notJSON(shown, err)
	}
	if resp.StatusCode/100 != 2 {
		// The broker's own words are its answer's text, and a caller prints what it is
		// handed: `legion controller start` with %w, `agent-secrets self` on stderr, and
		// this client's own log. So they are redacted here, where the configured address
		// is known, rather than at each of those. On a clean address the redactor prints
		// the refusal's sentence - RefusedError is a redact.Printable over an answered
		// OAuth error with a code and no error_uri - or, where the broker's words hold a
		// control character, that answer's own quoted text; on one that is not clean it
		// prints the status alone, since a broker, or anyone answering for it, can repeat
		// the credential the address carries in the words it answers with; any other
		// answer prints its words as the address lets them (cipheraddr.Address.Words).
		if resp.StatusCode/100 == 4 && answer.Error != "" {
			return nil, shown, c.brokerURL.Error(newRefusedError(refusedIdentity(c.subject), resp.StatusCode, answer.Error, answer.ErrorDescription))
		}
		if resp.StatusCode/100 == 5 {
			return nil, shown, c.unavailable(shown, resp.StatusCode, resp.Header, answer)
		}
		sentence := fmt.Sprintf("the broker at %s answered HTTP %d", shown, resp.StatusCode)
		return nil, shown, &quotingError{sentence + " " + c.brokerURL.Words(answer.Error), withCode(sentence, answer.Error)}
	}
	return body, shown, nil
}

// unavailable is the broker's 5xx answer to a trade as an UnavailableError, with the wait its
// Retry-After names read as at most maxRetryAfter. A 503 that names a wait closes the gate for
// that long (outageLeft), so no trade goes to the broker before it has passed; a wait of zero, a
// date already past or an unreadable value names none, and closes nothing. The text names the
// outage where the answer names it (IssuerUnavailable), and the status alone for every other 5xx,
// as for every answer that is no refusal; the answer's error prints in it as the address lets it
// (cipheraddr.Address.Words), as every answer's words do.
func (c *Client) unavailable(shown string, status int, header http.Header, answer tokenAnswer) *UnavailableError {
	now := c.now()
	wait, _ := serverwait.Read(header, now)
	outage := &UnavailableError{Status: status, OAuthError: answer.Error, Code: answer.Code, RetryAfter: min(wait, maxRetryAfter)}
	sentence := fmt.Sprintf("the broker at %s answered HTTP %d", shown, status)
	if outage.IssuerUnavailable() {
		sentence = fmt.Sprintf("the secrets broker at %s could not check the token of %s, because its issuer's discovery document or key set could not be read: HTTP %d",
			shown, refusedIdentity(c.subject), status)
	}
	outage.text = sentence + " " + c.brokerURL.Words(answer.Error)
	outage.unquoted = withCode(sentence, answer.Error)
	if status == http.StatusServiceUnavailable && outage.RetryAfter > 0 {
		c.gate.Store(&outageGate{until: now.Add(outage.RetryAfter), outage: outage})
	}
	return outage
}

// quotingError is a failure of a trade whose text quotes the broker's answer as the address lets
// it print (cipheraddr.Address.Words), and unquoted the same failure with no text the broker chose,
// as AirlockPlaceholder answers it (unquotedAnswer).
type quotingError struct{ text, unquoted string }

func (e *quotingError) Error() string { return e.text }

// notJSON is the failure of an answer the decoder could not read: err, the decoder's error, quotes
// the value it could not read, which is the answer's own text.
func (c *Client) notJSON(shown string, err error) *quotingError {
	sentence := fmt.Sprintf("the broker's answer from %s is not JSON", shown)
	return &quotingError{sentence + ": " + c.brokerURL.Words(err.Error()), sentence + "; the decoder's error, which quotes it, is not printed"}
}

// withCode is sentence followed by code, the error member of the broker's answer, where it is a
// registered one (redact.RegisteredCode), which is the specification's constant and no text the
// broker chose; sentence saying the member is not printed where it is any other; and sentence
// alone where the answer named none.
func withCode(sentence, code string) string {
	switch {
	case code == "":
		return sentence
	case redact.RegisteredCode(code):
		return sentence + " " + code
	}
	return sentence + "; its error is not printed"
}

// AirlockGrant is a CI run's result grant as the token endpoint answers it: the proxy placeholder
// the run's command holds in place of a Dispatch credential, the grant's id, when it ends, and the
// airlock release the command runs with.
type AirlockGrant struct {
	Placeholder, GrantID string
	ExpiresAt            time.Time
	Release              oauthwire.AirlockRelease
}

// placeholderAnswer is the token endpoint's answer to a run asking for the proxy placeholder,
// as this client reads it: the release under oauthwire.ExtraProxy.
type placeholderAnswer struct {
	AccessToken     string                    `json:"access_token"`
	IssuedTokenType string                    `json:"issued_token_type"`
	ExpiresIn       json.Number               `json:"expires_in"`
	GrantID         string                    `json:"grant_id"`
	Proxy           *oauthwire.AirlockRelease `json:"proxy"`
}

// resultsPrefix opens every placeholder of a result grant the broker mints.
var resultsPrefix = cipheraddr.MintedPlaceholderPrefix(oauthwire.AirlockResultsWord)

// ErrPlaceholderForm is AirlockPlaceholder's refusal of an answer whose placeholder is not of the
// form the broker mints a result grant's in: resultsPrefix, then cipheraddr.PlaceholderLength
// characters of cipheraddr.PlaceholderAlphabet (cipheraddr.WholePlaceholder). A command puts the
// placeholder into its child's environment and its proxy's URL, and `agent-secrets result-grant`
// prints it in a GitHub job's `::add-mask::` workflow command, so a line break in it would let the
// broker's answer write workflow commands of its own into the job's log. Its text names the form
// by its public prefix and length and quotes no part of the answer.
var ErrPlaceholderForm = fmt.Errorf("the broker answered a placeholder that is not of the form it mints a result grant's in (%s and %d letters and digits)", resultsPrefix, cipheraddr.PlaceholderLength)

// AirlockPlaceholder trades a GitHub workflow run's token at the broker's token endpoint for the
// proxy placeholder of a result grant (requested_token_type
// oauthwire.TokenTypeProxyPlaceholder), with a DPoP proof of this client's key, and never for
// an access token: the broker keeps the grant and its proxy holds the run's results token. It
// declines the launcher credential when Config.NoLauncherCredential says to. A refusal the
// broker answered with an OAuth error is a RefusedError; an answer that is no placeholder of a
// live grant - an access token among them - is refused, and so is a placeholder that is not of
// the form the broker mints a result grant's in (ErrPlaceholderForm), so a command is never run
// on one. A 503 that asks for a wait is waited out inside ctx as Token waits it out (waitOut): no
// trade before the wait has passed, then the trade again, for as long as ctx's deadline, or
// callBound where it has none, leaves room, and then the outage, an UnavailableError naming how
// long it tried.
//
// No error it answers quotes text the broker chose (unquotedAnswer), and the one member of the
// answer it prints, a registered OAuth error code, is the specification's constant:
// `agent-secrets result-grant` prints the error on stderr before its `::add-mask::` lines, which a
// GitHub job's log shows as written, so an answer that repeated the placeholder in its error, its
// error_description or another member a refusal names would show it there unmasked.
func (c *Client) AirlockPlaceholder(ctx context.Context) (*AirlockGrant, error) {
	if c.file != nil {
		return nil, errTokenFileTrade
	}
	return waitOut(ctx, c, func() (*AirlockGrant, error) {
		grant, err := c.placeholder(ctx)
		return grant, unquotedAnswer(err)
	})
}

// unquotedAnswer is err, a failure of AirlockPlaceholder's trade, with no text the broker chose in
// its own: a refusal (RefusedError) names the identity, the status and a registered error code
// (withCode), and it, an outage (UnavailableError) and every other failure that quotes the answer
// (quotingError) say what they leave out. Any other failure quotes no answer, and is err itself.
// It unwraps to err, so errors.As still reads a RefusedError or an UnavailableError beneath.
func unquotedAnswer(err error) error {
	var refused *RefusedError
	var outage *UnavailableError
	var quoting *quotingError
	switch {
	case errors.As(err, &refused):
		text := withCode(fmt.Sprintf("the secrets broker refused %s: HTTP %d", refused.Identity, refused.Status), refused.Code)
		if refused.Description != "" {
			text += "; its error_description is not printed"
		}
		return &unquotedError{text, err}
	case errors.As(err, &outage):
		return &unquotedError{outage.unquoted, err}
	case errors.As(err, &quoting):
		return &unquotedError{quoting.unquoted, err}
	}
	return err
}

// unquotedError is err printed as text, which quotes none of the broker's answer that err quotes.
type unquotedError struct {
	text string
	err  error
}

func (e *unquotedError) Error() string { return e.text }
func (e *unquotedError) Unwrap() error { return e.err }

// placeholder is one trade of AirlockPlaceholder. While a wait a 503 asked for is running it reads
// no token of the run's and answers that outage (outageLeft), as send would.
func (c *Client) placeholder(ctx context.Context) (*AirlockGrant, error) {
	if _, outage := c.outageLeft(c.now()); outage != nil {
		return nil, outage
	}
	subject, subjectType, err := c.subject.Token(ctx)
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"grant_type":           {GrantTypeTokenExchange},
		"client_id":            {oauthwire.ExchangeClientID},
		"subject_token":        {subject},
		"subject_token_type":   {subjectType},
		"requested_token_type": {oauthwire.TokenTypeProxyPlaceholder},
	}
	if c.noLauncherCredential {
		form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	}
	body, shown, err := c.send(ctx, form)
	if err != nil {
		return nil, err
	}
	var answer placeholderAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, c.notJSON(shown, err)
	}
	seconds, secondsErr := answer.ExpiresIn.Int64()
	// Basic authentication encodes user:password. Clients that wrap Base64 at 76
	// characters can send at most 57 bytes before encoding.
	const maxProxyPasswordBytes = 57 - len(cipheraddr.AirlockProxyUser) - 1
	switch {
	case answer.IssuedTokenType != oauthwire.TokenTypeProxyPlaceholder:
		return nil, fmt.Errorf("the broker at %s answered an issued_token_type other than the proxy placeholder's; its value is not printed", shown)
	case answer.AccessToken == "" || answer.GrantID == "" || answer.Proxy == nil ||
		answer.Proxy.Names[oauthwire.AirlockResultsName].Value != answer.AccessToken:
		return nil, fmt.Errorf("the broker at %s answered no placeholder of a result grant with its proxy release", shown)
	// A legacy reply uses the application placeholder as its password, whose minted form
	// the last case checks before the command uses or masks it.
	case answer.Proxy.ProxyPassword != answer.AccessToken &&
		(len(answer.Proxy.ProxyPassword) < 22 || len(answer.Proxy.ProxyPassword) > maxProxyPasswordBytes ||
			strings.Trim(answer.Proxy.ProxyPassword, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != ""):
		return nil, fmt.Errorf("the broker at %s answered an invalid proxy_password", shown)
	case secondsErr != nil || seconds <= 0:
		return nil, fmt.Errorf("the broker at %s answered no usable expires_in; its value is not printed", shown)
	case !cipheraddr.WholePlaceholder(answer.AccessToken, resultsPrefix):
		return nil, ErrPlaceholderForm
	}
	c.logf(ctx, "traded a workflow run's identity for a proxy placeholder", "grant", answer.GrantID)
	return &AirlockGrant{Placeholder: answer.AccessToken, GrantID: answer.GrantID, ExpiresAt: c.now().Add(time.Duration(seconds) * time.Second), Release: *answer.Proxy}, nil
}

// read is the answer as a Token, refusing one that is not this grant's: no access token, a token
// type that is not DPoP, no expiry, or a refresh token — the exchange issues none, and a client
// that kept one would hold a credential this contract says is never minted. shown is the token
// endpoint as a message may print it (cipheraddr.Address.Call), never the endpoint as built.
//
// The three values these messages quote are the broker's own answer, so they print as the
// address lets them (cipheraddr.Address.Words): beside an address that is not clean, whoever
// answers for the broker could put the credential the address carries in them.
func (c *Client) read(shown string, answer tokenAnswer) (*Token, error) {
	quoted := func(value string) string { return c.brokerURL.Words(strconv.Quote(value)) }
	switch {
	case answer.AccessToken == "":
		return nil, fmt.Errorf("the broker at %s answered no access token", shown)
	case !strings.EqualFold(answer.TokenType, "DPoP"):
		return nil, fmt.Errorf("the broker at %s answered token_type %s, and this grant mints DPoP-bound tokens alone", shown, quoted(answer.TokenType))
	case answer.RefreshToken != "":
		return nil, fmt.Errorf("the broker at %s answered a refresh token, which this grant never issues; a renewal trades a fresh identity token instead", shown)
	}
	seconds, err := answer.ExpiresIn.Int64()
	if err != nil || seconds <= 0 {
		return nil, fmt.Errorf("the broker at %s answered no usable expires_in (%s)", shown, quoted(answer.ExpiresIn.String()))
	}
	now := c.now()
	token := &Token{
		AccessToken:  answer.AccessToken,
		TokenType:    answer.TokenType,
		Expiry:       now.Add(time.Duration(seconds) * time.Second),
		CredentialID: answer.CredentialID,
		Scope:        answer.Scope,
	}
	if answer.CredentialExpiresAt != "" {
		expires, err := time.Parse(time.RFC3339, answer.CredentialExpiresAt)
		if err != nil {
			return nil, fmt.Errorf("the broker at %s answered a %s that is no RFC 3339 time (%s)", shown, oauthwire.ExtraCredentialExpiresAt, quoted(answer.CredentialExpiresAt))
		}
		token.CredentialExpiresAt = expires.UTC()
	}
	if request := answer.ApproveRequest; request != nil {
		switch request.State {
		case oauthwire.ApproveRequestPending, oauthwire.ApproveRequestApproved,
			oauthwire.ApproveRequestRefused, oauthwire.ApproveRequestExpired:
		default:
			return nil, fmt.Errorf("the broker at %s answered an invalid %s.state", shown, oauthwire.ExtraApproveRequest)
		}
		parsed := &ApproveRequest{State: request.State, Code: request.Code, VerificationURI: request.VerificationURI}
		if request.ExpiresAt != nil {
			var value string
			var expires time.Time
			err := json.Unmarshal(request.ExpiresAt, &value)
			if err == nil {
				expires, err = time.Parse(time.RFC3339, value)
			}
			if err != nil {
				return nil, fmt.Errorf("the broker at %s answered a %s.expires_at that is no RFC 3339 time", shown, oauthwire.ExtraApproveRequest)
			}
			parsed.ExpiresAt = expires.UTC()
		}
		token.ApproveRequest = parsed
	}
	// Worked out once the credential's expiry is read, which it reads too (renewalAt).
	token.renewsAt = c.renewalAt(token, now)
	return token, nil
}
