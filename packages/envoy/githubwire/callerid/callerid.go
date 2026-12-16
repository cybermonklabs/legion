// Package callerid holds the identity a service presents to the GitHub gateway and the facts API, a
// Kubernetes projected service-account token: the workload a token names, the issuer and audience a
// token is held to, the verification of a token against its issuer's published keys, and the two
// ways a presented credential is refused.
package callerid

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// Caller is the workload a token names.
type Caller struct {
	// Issuer is the iss of the verified token: the cluster the workload runs in, which a list of
	// callers names beside the account, since two clusters can each hold an account of one name.
	Issuer         string
	Namespace      string
	ServiceAccount string
	Pod            string // the token's kubernetes.io pod name claim; "" where it holds none
}

// Name is the workload's namespace and ServiceAccount, "<namespace>/<serviceaccount>".
func (c Caller) Name() string { return c.Namespace + "/" + c.ServiceAccount }

// Config is the issuer a token must come from and the audience it must carry.
type Config struct {
	Issuer   string // a GKE cluster issuer, https://container.googleapis.com/v1/projects/<p>/locations/<l>/clusters/<c>
	Audience string
	Client   *http.Client // the client the issuer's discovery document and keys are read with; nil is http.DefaultClient
}

// The two refusals of a presented credential: none was presented, or the one presented does not
// hold.
var (
	ErrNoCredential = errors.New("callerid: no bearer credential")
	ErrRefused      = errors.New("callerid: credential refused")
)

// maxLifetime is the longest a token may live from its iat to its exp: the kubelet asks for a
// projected token of 3,600 seconds, and the secrets broker refuses a longer one.
const maxLifetime = time.Hour

// serviceAccountPrefix opens the subject of every Kubernetes ServiceAccount's token,
// system:serviceaccount:<namespace>:<serviceaccount>.
const serviceAccountPrefix = "system:serviceaccount:"

// Verifier verifies the tokens of one issuer for one audience.
type Verifier struct {
	issuer   string
	verifier *gooidc.IDTokenVerifier
}

// NewVerifier reads cfg.Issuer's OIDC discovery document, whose issuer must be cfg.Issuer, and
// answers the verifier of its tokens for cfg.Audience, which reads the key set the document names
// at the first token and again whenever a token names a key it does not hold.
func NewVerifier(ctx context.Context, cfg Config) (*Verifier, error) {
	if cfg.Issuer == "" || cfg.Audience == "" {
		return nil, errors.New("callerid: a verifier needs an issuer and an audience")
	}
	client := cfg.Client
	if client == nil {
		client = http.DefaultClient
	}
	ctx = gooidc.ClientContext(ctx, client)
	provider, err := gooidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("callerid: read the discovery document of %s: %w", cfg.Issuer, err)
	}
	// The key set's later reads take the client from ctx and ignore its cancellation, so a
	// verifier made under a start's context goes on reading keys after that context ends.
	verifier := provider.VerifierContext(ctx, &gooidc.Config{ClientID: cfg.Audience, SupportedSigningAlgs: []string{gooidc.RS256}})
	return &Verifier{issuer: cfg.Issuer, verifier: verifier}, nil
}

// Verify answers the workload bearer names: a token of v's issuer, signed RS256 with a key the
// issuer publishes, for v's audience, not expired, living no longer than an hour from iat to exp,
// whose subject is a ServiceAccount's. An empty bearer wraps ErrNoCredential; every other failure,
// the issuer's keys that cannot be read among them, wraps ErrRefused.
func (v *Verifier) Verify(ctx context.Context, bearer string) (Caller, error) {
	if bearer == "" {
		return Caller{}, ErrNoCredential
	}
	token, err := v.verifier.Verify(ctx, bearer)
	if err != nil {
		return Caller{}, fmt.Errorf("%w: %v", ErrRefused, err)
	}
	if token.IssuedAt.IsZero() || token.Expiry.Sub(token.IssuedAt) > maxLifetime {
		return Caller{}, fmt.Errorf("%w: the token lives longer than %s from its iat to its exp, or names no iat", ErrRefused, maxLifetime)
	}
	namespace, account, ok := strings.Cut(strings.TrimPrefix(token.Subject, serviceAccountPrefix), ":")
	if !strings.HasPrefix(token.Subject, serviceAccountPrefix) || !ok || namespace == "" || account == "" || strings.Contains(account, ":") {
		return Caller{}, fmt.Errorf("%w: the token's subject is no ServiceAccount's", ErrRefused)
	}
	var claims struct {
		Kubernetes struct {
			Pod struct {
				Name string `json:"name"`
			} `json:"pod"`
		} `json:"kubernetes.io"`
	}
	if err := token.Claims(&claims); err != nil {
		return Caller{}, fmt.Errorf("%w: the token's kubernetes.io claim: %v", ErrRefused, err)
	}
	return Caller{Issuer: token.Issuer, Namespace: namespace, ServiceAccount: account, Pod: claims.Kubernetes.Pod.Name}, nil
}

// Bearer is the token of r's one Authorization header of the Bearer scheme (in any case), and
// false for a request with no such header, with two, or with one of another scheme.
func Bearer(r *http.Request) (string, bool) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " \t") {
		return "", false
	}
	return token, true
}

// Verifiers is the verifiers of every issuer a service takes tokens from.
type Verifiers []*Verifier

// Verify hands bearer to the verifier of the issuer its iss names, read before any signature is
// checked, which then verifies it whole; a token whose iss names no issuer of vs is refused. An
// empty bearer wraps ErrNoCredential, and every other failure ErrRefused.
func (vs Verifiers) Verify(ctx context.Context, bearer string) (Caller, error) {
	if bearer == "" {
		return Caller{}, ErrNoCredential
	}
	parsed, err := jwt.ParseSigned(bearer, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		return Caller{}, fmt.Errorf("%w: the token does not parse: %v", ErrRefused, err)
	}
	var claims jwt.Claims
	if err := parsed.UnsafeClaimsWithoutVerification(&claims); err != nil {
		return Caller{}, fmt.Errorf("%w: the token's claims do not parse: %v", ErrRefused, err)
	}
	for _, v := range vs {
		if v.issuer == claims.Issuer {
			return v.Verify(ctx, bearer)
		}
	}
	return Caller{}, fmt.Errorf("%w: the token names an issuer this service takes no token from", ErrRefused)
}
