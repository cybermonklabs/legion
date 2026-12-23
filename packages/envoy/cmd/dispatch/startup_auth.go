package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

// sessionSigningKey is the key set session cookies are signed with. Under dev sign-in it holds one
// key: the key derived from DISPATCH_DEV_SIGNIN_SHARED_KEY when it is set
// (devSignInSharedSigningKey), otherwise one generated for this process. Outside it, it is
// DISPATCH_SIGNING_KEY's keys when that is set (a deployment's, from its secrets manager),
// otherwise the data dir's signing-key file, created on first start (a local run's). Outside dev
// sign-in the keys must stay the same across deploys, or every dsession cookie is invalidated
// whenever a container rolls; a rotation adds the new key second first. An empty signing-key file
// is refused by name: the empty set signs nothing, and the people store would refuse it only by
// panicking.
func sessionSigningKey(boot bootConfig, dataDir string) (auth.SigningKeys, error) {
	if boot.DevSignIn {
		if boot.DevSignInSharedKey != "" {
			return auth.SingleSigningKey(devSignInSharedSigningKey(boot.DevSignInSharedKey)), nil
		}
		return auth.SingleSigningKey(auth.NewSigningKey()), nil
	}
	if !boot.SigningKey.Empty() {
		return boot.SigningKey, nil
	}
	path := filepath.Join(dataDir, "signing-key")
	keys, err := auth.LoadOrCreateSigningKey(path)
	if err != nil {
		return auth.SigningKeys{}, err
	}
	if keys.Empty() {
		return auth.SigningKeys{}, fmt.Errorf("the session signing key file %s is empty: put its key back, delete it to have a new key written (which signs out everyone signed in under the old one), or set DISPATCH_SIGNING_KEY", path)
	}
	return keys, nil
}

// devSignInSharedSigningKeyLabel separates the cookie key dev sign-in derives from every key a
// production server signs with.
const devSignInSharedSigningKeyLabel = "dispatch dev sign-in"

// devSignInSharedSigningKey is the cookie key every dev-sign-in process given shared derives, the
// base64url of HMAC-SHA256 keyed by shared over a fixed dev-only label. It is never shared itself,
// so a production DISPATCH_SIGNING_KEY pasted into DISPATCH_DEV_SIGNIN_SHARED_KEY signs no cookie,
// and seals no refresh token, that the production server it came from accepts.
func devSignInSharedSigningKey(shared string) string {
	mac := hmac.New(sha256.New, []byte(shared))
	mac.Write([]byte(devSignInSharedSigningKeyLabel))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// logServiceTokens logs each issuer boot verifies service-account tokens of, by its name and its URL,
// and the audience, the URL through redact.URL: oidc.IssuerRefusal has refused a credential in its
// userinfo, past its host, or in its query or fragment, and redact.URL prints none of a value that
// is no plain URL.
func logServiceTokens(boot bootConfig) {
	for _, issuer := range boot.OIDCIssuers {
		slog.Info("dispatch: verifying service-account tokens", "name", issuer.Name, "issuer", redact.URL(issuer.URL), "audience", boot.OIDCAudience)
	}
}

// serviceTokenVerifier is the verifier of the projected service-account tokens each issuer of
// boot's DISPATCH_OIDC_ISSUER issues to DISPATCH_OIDC_AUDIENCE, nil when boot configures none. It
// reads nothing: each issuer is discovered in the background (oidc.VerifierSet.Run, which main
// starts at boot) or by its first token, and until then such a token is answered 503. A test of
// its own issuer's answers passes its wait arm (oidc.WithWaitArm) in options; main passes none.
func serviceTokenVerifier(boot bootConfig, options ...oidc.LazyOption) *oidc.VerifierSet {
	if len(boot.OIDCIssuers) == 0 {
		return nil
	}
	// A zero OIDCDiscoveryRetry, every deployment's, leaves discovery's waits as they are.
	return oidc.NewVerifierSet(boot.OIDCIssuers, boot.OIDCAudience, append(oidcDiscoveryRetry(boot), options...)...)
}

// oidcDiscoveryRetry is the discovery options both of boot's issuers take: the one wait
// DISPATCH_TEST_OIDC_DISCOVERY_RETRY sets, as the spacing between failed attempts and as the
// background loop's first wait, where it is set, and none of their own otherwise; then boot's
// give-up (oidcGiveUp).
func oidcDiscoveryRetry(boot bootConfig) []oidc.LazyOption {
	return append([]oidc.LazyOption{
		oidc.WithDiscoveryRetrySpacing(boot.OIDCDiscoveryRetry),
		oidc.WithDiscoveryRetryFirst(boot.OIDCDiscoveryRetry),
	}, oidcGiveUp(boot)...)
}

// oidcGiveUp is the wait arm that ends each read of an issuer Dispatch builds at boot's
// OIDCGiveUp, in place of the read's own bound: the sign-in code flow and the service-account
// tokens take it through oidcDiscoveryRetry, and IAP's key set (requestIdentityFor) directly. It
// is no option at all where OIDCGiveUp is unset, as in every deployment, so each read keeps its
// own bound there.
func oidcGiveUp(boot bootConfig) []oidc.LazyOption {
	giveUp := oidcGiveUpClock(boot)
	if giveUp == nil {
		return nil
	}
	return []oidc.LazyOption{oidc.WithWaitArm(giveUp.WithTimeout)}
}

// oidcGiveUpClock is the clock that ends each wait it bounds at boot's OIDCGiveUp, in place of the
// wait's own bound: oidcGiveUp's arm, and the clock a lapsed confirmation's refresh is bounded on
// (identity.Membership.Clock, in requestIdentityFor), whose own 15 s would otherwise end a refresh
// the armed code flow still waits on. It is nil where OIDCGiveUp is unset, as in every deployment.
func oidcGiveUpClock(boot bootConfig) clock.Timeouts {
	if boot.OIDCGiveUp.IsZero() {
		return nil
	}
	return giveUpTimeouts{at: boot.OIDCGiveUp}
}

type giveUpTimeouts struct{ at clock.Deadline }

func (g giveUpTimeouts) WithTimeout(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return g.at.WithTimeout(clock.Real(), ctx, bound)
}

// brokerTokenVerifier decides callers presenting an access token the secrets broker issued, under
// the RFC 9449 DPoP scheme. It is built from the broker DISPATCH_AGENT_SECRETS_URL names, which
// the approval relays already call, Dispatch's own projected ServiceAccount token from
// DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE, which it already presents there, and the origins a
// proof's 'htu' may name (proofOrigins): DISPATCH_SERVER_URL's, each one DISPATCH_PROOF_ORIGINS
// adds, which is the one setting of its own, since a pod or a daemon calls Dispatch at an
// in-cluster address and signs the URL it calls, and each served address
// (DISPATCH_SERVED_ORIGINS), so an agent whose Dispatch URL is a served address signs for it,
// whatever Host its request arrives under. A former address (DISPATCH_FORMER_ORIGINS) is never
// one, so a proof naming it is refused everywhere. Spent proofs are recorded in Dispatch's own
// database (dpopreplay.DPoPProofs), which the maintenance pass sweeps.
//
// It serves a read-only token (ciphertoken.Options.ServesReadOnly): one that holds read, which
// the broker mints from a read entry or narrows when a trade asks for read. Dispatch is the one
// service that asks for it, because its route table classes the GET rows such a token may call
// (the read class its declaration states, internal/dispatch/api). Other routes answer it
// 403 READ_ONLY_TOKEN before anything of the route runs, unless marked for caller introspection.
// It serves a results token (ciphertoken.Options.ServesResults) for the same reason: the scope
// results alone, which the broker mints from a result entry for one CI run, reaches the routes
// whose declaration states ResultsScope and the caller-introspection routes; elsewhere it gets
// 403 RESULTS_ONLY_TOKEN.
// It serves an approve-only token too
// (ciphertoken.Options.ServesApproveOnly): the scope approve alone, which the broker mints for a
// person's approve grant and spends through its proxy, never released. It reaches the routes
// whose declaration states ApproveOnly, their /api/v2 successors and the caller-introspection
// routes; every other route answers it 403 APPROVE_ONLY_TOKEN before anything of the route runs.
// It serves registered-session delegation too (Options.ServesDelegation), because the route,
// body and target gates keep that credential to its subject's reads and project answer writes.
//
// A deployment with no broker gets nil: Dispatch then has no such credential kind, and a DPoP
// presentation is refused as any non-bearer Authorization header has always been
// (401 UNAUTHORIZED).
func brokerTokenVerifier(boot bootConfig, database *store.Store, serverURL string) (*ciphertoken.Verifier, error) {
	if boot.AgentSecretsURL == "" {
		return nil, nil
	}
	return ciphertoken.New(ciphertoken.Options{
		BrokerURL: boot.AgentSecretsURL,
		Account:   ciphertoken.NewAccountToken(dispatchcipher.TokenFileSetting, boot.AgentSecretsTokenFile),
		Origins:   proofOrigins(serverURL, boot.ProofOrigins, boot.ServedOrigins),
		Replay:    dpopreplay.NewDPoPProofs(database.Pool),
		// Dispatch's own rule for which address a request came from, the one its access log and
		// its other buckets read; the check itself has none, so this says whose proxy header is
		// trusted here: the address the router resolved under DISPATCH_TRUSTED_PROXY_RANGES
		// (auth.ForwardedAddress).
		Address: auth.ForwardedAddress,
		// These opt-ins depend on Dispatch's route and body gates; a verifier without those
		// gates must refuse the limited shapes whole.
		ServesReadOnly:    true,
		ServesResults:     true,
		ServesApproveOnly: true,
		ServesDelegation:  true,
	})
}

// proofOrigins is every origin a broker token's proof may name in its 'htu': DISPATCH_SERVER_URL's
// first, the one a proof naming none of them is checked against, then each origin of each list
// added names, in order. An origin equal to one before it, compared without case as an origin's
// scheme and host are, is taken once rather than refused: a deployment lists the public origin
// again beside the in-cluster one, or a served address in DISPATCH_PROOF_ORIGINS too.
func proofOrigins(serverURL string, added ...[]string) []string {
	origins := []string{strings.TrimSuffix(serverURL, "/")}
	for _, origin := range slices.Concat(added...) {
		if !slices.ContainsFunc(origins, func(taken string) bool { return strings.EqualFold(taken, origin) }) {
			origins = append(origins, origin)
		}
	}
	return origins
}
