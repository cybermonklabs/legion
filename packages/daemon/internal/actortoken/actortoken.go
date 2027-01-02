// Package actortoken verifies actor tokens: JSON Web Tokens that an OpenID Connect issuer signs to
// name the actor that presents them. The verifier is generic OIDC with the claim layout of Agent
// Substrate's actor tokens. It trusts only the issuers it is configured with, reads each issuer's
// discovery document and key set over TLS without following a redirect, and accepts a token only
// when its signature, audience, validity times and subject hold.
//
// Only ES256 and RS256 signatures are accepted. The issuer's discovery document never widens that
// list: the verifier does not read its id_token_signing_alg_values_supported.
//
// The subject must be actor/<atespace>/<actorName>, and the actor.ate.dev claim must name the same
// atespace and actor with a nonempty actorUID. The same issuer signs worker-for-actor tokens, which
// a component acting for an actor holds; the verifier refuses them, since they do not name the actor
// itself. It also refuses a token with a cnf claim (RFC 7800), which binds the token to a key or a
// certificate: the verifier checks bearer tokens and has no key or certificate to compare.
//
// A key set is cached for at most five minutes, so a key the issuer removes stops verifying within
// that time. A token whose key ID the cached set lacks causes a refetch, at most one per issuer in
// ten seconds, so tokens with invented key IDs cannot make the verifier fetch on every call. Of a
// fetched key set the verifier keeps the public signing keys it can parse and ignores the rest, as
// RFC 7517 section 5 asks.
//
// The verifier fails closed. When an issuer's key set cannot be fetched for five minutes after the
// last fetch that succeeded, the cached set expires, and every token from that issuer is refused
// until a fetch succeeds.
//
// Errors say which check failed, and each starts with "actor token:". They never hold the token, its
// signature or a value read from the token before its signature verifies.
package actortoken

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/go-jose/go-jose/v4"
	jjson "github.com/go-jose/go-jose/v4/json"
	"github.com/go-jose/go-jose/v4/jwt"
)

// Leeway is the clock skew that the expiry and not-before checks allow.
const Leeway = 60 * time.Second

const (
	actorClaim          = "actor.ate.dev"
	workerClaim         = "worker-for-actor.ate.dev"
	confirmationClaim   = "cnf"
	actorSubjectPrefix  = "actor/"
	workerSubjectPrefix = "worker-for-actor/"
)

var signatureAlgorithms = []jose.SignatureAlgorithm{jose.ES256, jose.RS256}

// Each refusal wraps one of these errors, so a caller can tell the reasons apart with errors.Is.
var (
	ErrEmpty           = errors.New("actor token: empty")
	ErrMalformed       = errors.New("actor token: not a compact JWS")
	ErrAlgorithm       = errors.New("actor token: signing algorithm is not ES256 or RS256")
	ErrIssuer          = errors.New("actor token: issuer is not a configured actor-token issuer")
	ErrKeySet          = errors.New("actor token: the issuer's key set is unavailable")
	ErrDiscoveryIssuer = errors.New("actor token: the discovery document names another issuer")
	ErrUnknownKey      = errors.New("actor token: the issuer's key set has no key with the token's key ID")
	ErrSignature       = errors.New("actor token: signature does not verify")
	ErrClaims          = errors.New("actor token: claims are missing or malformed")
	ErrAudience        = errors.New("actor token: audience does not include the expected audience")
	ErrExpired         = errors.New("actor token: expired")
	ErrNotYetValid     = errors.New("actor token: not valid yet")
	ErrWorkerToken     = errors.New("actor token: a worker-for-actor token, not an actor's own")
	ErrBound           = errors.New("actor token: bound to a key or certificate by a cnf claim, which a bearer check cannot confirm")
	ErrSubject         = errors.New("actor token: subject does not name the actor in the actor.ate.dev claim")
)

// Issuer is one actor-token issuer the verifier trusts.
//
// URL is the issuer's https origin as it appears in the iss claim: a host and optional port, with no
// path, query or fragment.
//
// CAFile names a PEM bundle that holds the only roots trusted for this issuer's discovery and
// key-set fetches. The verifier reads it again before each fetch, so a rotated bundle takes effect
// without a restart. When CAFile is empty, the HTTP client's own roots apply: the system roots,
// unless WithHTTPClient gives a client with others.
type Issuer struct {
	URL    string
	CAFile string
}

// Actor is the actor a verified token names. Issuer is the configured issuer URL that signed the
// token; Atespace, Name and UID are the atespace, actorName and actorUID of its actor.ate.dev claim.
type Actor struct {
	Issuer   string
	Atespace string
	Name     string
	UID      string
}

// Verifier checks actor tokens against a fixed set of issuers. It is safe for concurrent use.
type Verifier struct {
	clock   clock.Clock
	issuers map[string]*issuerKeys
}

// Option changes how New builds a Verifier.
type Option func(*settings)

type settings struct {
	client *http.Client
	clock  clock.Clock
}

// WithHTTPClient makes the verifier fetch discovery documents and key sets with a copy of client.
// The copy follows no redirects. For an issuer with a CAFile, the client's Transport must be nil or
// an *http.Transport, which the verifier clones with the CA file's roots in place of its own.
func WithHTTPClient(client *http.Client) Option {
	return func(s *settings) { s.client = client }
}

// WithClock makes the verifier read the time from c, for the validity checks, the key-set cache and
// fetch timeouts.
func WithClock(c clock.Clock) Option {
	return func(s *settings) { s.clock = c }
}

// New returns a Verifier that trusts the given issuers. It refuses an issuer URL that is not an
// https origin, an issuer listed twice, and a CA file it cannot read or that holds no certificate.
// It fetches nothing; the first verification for an issuer fetches its key set.
func New(issuers []Issuer, options ...Option) (*Verifier, error) {
	s := settings{}
	for _, option := range options {
		option(&s)
	}
	if s.client == nil {
		s.client = &http.Client{}
	}
	if s.clock == nil {
		s.clock = clock.Real()
	}
	if len(issuers) == 0 {
		return nil, errors.New("actor token: no issuer is configured")
	}
	v := &Verifier{clock: s.clock, issuers: make(map[string]*issuerKeys, len(issuers))}
	for _, issuer := range issuers {
		if err := checkIssuerURL(issuer.URL); err != nil {
			return nil, err
		}
		if _, twice := v.issuers[issuer.URL]; twice {
			return nil, fmt.Errorf("actor token: issuer %s is configured twice", issuer.URL)
		}
		keys, err := newIssuerKeys(issuer, s.client, s.clock)
		if err != nil {
			return nil, fmt.Errorf("actor token: issuer %s: %w", issuer.URL, err)
		}
		v.issuers[issuer.URL] = keys
	}
	return v, nil
}

func checkIssuerURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("actor token: issuer URL %q does not parse: %w", raw, err)
	}
	switch {
	case u.Scheme != "https":
		return fmt.Errorf("actor token: issuer URL %q is not https", raw)
	case u.Host == "" || u.Hostname() == "":
		return fmt.Errorf("actor token: issuer URL %q has no host", raw)
	case u.User != nil:
		return fmt.Errorf("actor token: issuer URL %q has user information", raw)
	case u.Path != "" || u.RawPath != "" || u.Opaque != "":
		return fmt.Errorf("actor token: issuer URL %q has a path", raw)
	case u.RawQuery != "" || u.ForceQuery:
		return fmt.Errorf("actor token: issuer URL %q has a query", raw)
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return fmt.Errorf("actor token: issuer URL %q has a fragment", raw)
	case u.String() != raw:
		return fmt.Errorf("actor token: issuer URL %q is not in canonical form %q", raw, u.String())
	}
	return nil
}

// Verify checks raw as an actor token for audience and returns the actor it names. It succeeds only
// when the token's issuer is configured, the issuer's discovery document names the same issuer, the
// signature verifies with the issuer's key for the token's key ID, the audience includes audience,
// the expiry and not-before times hold within Leeway, and the subject is the actor/<atespace>/<name>
// of a complete actor.ate.dev claim. It refuses worker-for-actor tokens and tokens with a cnf claim.
//
// When ctx ends while Verify waits for a key-set fetch, Verify returns, and the fetch goes on: its
// result serves the next verification, and the caller's cancellation never counts as a failure of
// the issuer.
func (v *Verifier) Verify(ctx context.Context, raw, audience string) (Actor, error) {
	if raw == "" {
		return Actor{}, ErrEmpty
	}
	if audience == "" {
		return Actor{}, errors.New("actor token: Verify needs an audience to check")
	}
	alg, ok := headerAlgorithm(raw)
	if !ok {
		return Actor{}, fmt.Errorf("%w: the header does not decode", ErrMalformed)
	}
	if alg != string(jose.ES256) && alg != string(jose.RS256) {
		return Actor{}, fmt.Errorf("%w: the header names %s", ErrAlgorithm, algorithmName(alg))
	}
	signed, err := jose.ParseSignedCompact(raw, signatureAlgorithms)
	if err != nil {
		return Actor{}, ErrMalformed
	}
	if len(signed.Signatures) != 1 {
		return Actor{}, fmt.Errorf("%w: it has %d signatures", ErrMalformed, len(signed.Signatures))
	}
	header := signed.Signatures[0].Header
	var unverified struct {
		Issuer string `json:"iss"`
	}
	if err := jjson.Unmarshal(signed.UnsafePayloadWithoutVerification(), &unverified); err != nil {
		return Actor{}, fmt.Errorf("%w: the payload is not a JSON object with a string iss", ErrMalformed)
	}
	keys, ok := v.issuers[unverified.Issuer]
	if !ok {
		return Actor{}, ErrIssuer
	}
	if header.KeyID == "" {
		return Actor{}, fmt.Errorf("%w: the header names no key ID", ErrUnknownKey)
	}
	key, err := keys.key(ctx, header.KeyID, jose.SignatureAlgorithm(header.Algorithm))
	if err != nil {
		return Actor{}, err
	}
	payload, err := signed.Verify(key)
	if err != nil {
		return Actor{}, ErrSignature
	}
	return v.check(payload, keys.url, audience)
}

func (v *Verifier) check(payload []byte, issuer, audience string) (Actor, error) {
	var claims jwt.Claims
	if err := jjson.Unmarshal(payload, &claims); err != nil {
		return Actor{}, fmt.Errorf("%w: a registered claim does not decode", ErrClaims)
	}
	var fields map[string]jjson.RawMessage
	if err := jjson.Unmarshal(payload, &fields); err != nil {
		return Actor{}, fmt.Errorf("%w: the payload is not a JSON object", ErrClaims)
	}
	if claims.Issuer != issuer {
		return Actor{}, ErrIssuer
	}
	if !claims.Audience.Contains(audience) {
		return Actor{}, fmt.Errorf("%w %q", ErrAudience, audience)
	}
	if claims.Expiry == nil {
		return Actor{}, fmt.Errorf("%w: no exp", ErrClaims)
	}
	now := v.clock.Now()
	if expiry := claims.Expiry.Time(); !now.Before(expiry.Add(Leeway)) {
		return Actor{}, fmt.Errorf("%w at %s, and the time is %s", ErrExpired, expiry.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	}
	if claims.NotBefore != nil {
		if notBefore := claims.NotBefore.Time(); now.Add(Leeway).Before(notBefore) {
			return Actor{}, fmt.Errorf("%w until %s, and the time is %s", ErrNotYetValid, notBefore.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
		}
	}
	if strings.HasPrefix(claims.Subject, workerSubjectPrefix) {
		return Actor{}, fmt.Errorf("%w: the subject is a worker-for-actor subject", ErrWorkerToken)
	}
	if _, worker := fields[workerClaim]; worker {
		return Actor{}, fmt.Errorf("%w: the token has a %s claim", ErrWorkerToken, workerClaim)
	}
	if _, bound := fields[confirmationClaim]; bound {
		return Actor{}, fmt.Errorf("%w: Verify has no key or certificate to compare with it", ErrBound)
	}
	actor, err := actorOf(fields, issuer)
	if err != nil {
		return Actor{}, err
	}
	if claims.Subject != actorSubjectPrefix+actor.Atespace+"/"+actor.Name {
		return Actor{}, ErrSubject
	}
	return actor, nil
}

func actorOf(fields map[string]jjson.RawMessage, issuer string) (Actor, error) {
	raw, ok := fields[actorClaim]
	if !ok {
		return Actor{}, fmt.Errorf("%w: no %s claim", ErrClaims, actorClaim)
	}
	var claim struct {
		Atespace  string `json:"atespace"`
		ActorName string `json:"actorName"`
		ActorUID  string `json:"actorUID"`
	}
	if err := jjson.Unmarshal(raw, &claim); err != nil {
		return Actor{}, fmt.Errorf("%w: the %s claim is not an object of strings", ErrClaims, actorClaim)
	}
	for _, field := range []struct{ name, value string }{
		{"atespace", claim.Atespace},
		{"actorName", claim.ActorName},
		{"actorUID", claim.ActorUID},
	} {
		if field.value == "" {
			return Actor{}, fmt.Errorf("%w: %s has no %s", ErrClaims, actorClaim, field.name)
		}
	}
	if strings.Contains(claim.Atespace, "/") || strings.Contains(claim.ActorName, "/") {
		return Actor{}, fmt.Errorf("%w: an atespace or actorName in %s holds a slash", ErrClaims, actorClaim)
	}
	return Actor{Issuer: issuer, Atespace: claim.Atespace, Name: claim.ActorName, UID: claim.ActorUID}, nil
}

func headerAlgorithm(raw string) (string, bool) {
	encoded, _, ok := strings.Cut(raw, ".")
	if !ok {
		return "", false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", false
	}
	var header struct {
		Algorithm string `json:"alg"`
	}
	if err := jjson.Unmarshal(decoded, &header); err != nil {
		return "", false
	}
	return header.Algorithm, true
}

var knownAlgorithms = map[string]bool{
	"none": true, "HS256": true, "HS384": true, "HS512": true,
	"RS256": true, "RS384": true, "RS512": true, "PS256": true, "PS384": true, "PS512": true,
	"ES256": true, "ES384": true, "ES512": true, "ES256K": true, "EdDSA": true, "Ed25519": true,
}

func algorithmName(alg string) string {
	if knownAlgorithms[alg] {
		return alg
	}
	return "an unrecognized algorithm"
}
