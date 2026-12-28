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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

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

const devSignInSharedSigningKeyLabel = "dispatch dev sign-in"

func devSignInSharedSigningKey(shared string) string {
	mac := hmac.New(sha256.New, []byte(shared))
	mac.Write([]byte(devSignInSharedSigningKeyLabel))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func logServiceTokens(boot bootConfig) {
	for _, issuer := range boot.OIDCIssuers {
		slog.Info("dispatch: verifying service-account tokens", "name", issuer.Name, "issuer", redact.URL(issuer.URL), "audience", boot.OIDCAudience)
	}
}

func serviceTokenVerifier(boot bootConfig, options ...oidc.LazyOption) *oidc.VerifierSet {
	if len(boot.OIDCIssuers) == 0 {
		return nil
	}
	return oidc.NewVerifierSet(boot.OIDCIssuers, boot.OIDCAudience, append(oidcOptions(boot), options...)...)
}

func oidcOptions(boot bootConfig) []oidc.LazyOption {
	return []oidc.LazyOption{
		oidc.WithDiscoveryRetrySpacing(boot.OIDCDiscoveryRetry),
		oidc.WithDiscoveryRetryFirst(boot.OIDCDiscoveryRetry),
		oidcGiveUp(boot.OIDCGiveUp),
	}
}

func oidcGiveUp(giveUp clock.Deadline) oidc.LazyOption {
	return oidc.WithWaitArm(giveUpArm(giveUp))
}

func giveUpArm(giveUp clock.Deadline) func(context.Context, time.Duration) (context.Context, context.CancelFunc) {
	if giveUp.IsZero() {
		return nil
	}
	return giveUpTimeouts{at: giveUp}.WithTimeout
}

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

func brokerTokenVerifier(boot bootConfig, database *store.Store, serverURL string) (*ciphertoken.Verifier, error) {
	if boot.AgentSecretsURL == "" {
		return nil, nil
	}
	arm := giveUpArm(boot.BrokerTokenGiveUp)
	return ciphertoken.New(ciphertoken.Options{
		BrokerURL:         boot.AgentSecretsURL,
		Account:           ciphertoken.NewAccountToken(dispatchcipher.TokenFileSetting, boot.AgentSecretsTokenFile),
		Origins:           proofOrigins(serverURL, boot.ProofOrigins, boot.ServedOrigins),
		Replay:            dpopreplay.NewArmedDPoPProofs(database.Pool, arm),
		WaitArm:           arm,
		Address:           auth.ForwardedAddress,
		ServesReadOnly:    true,
		ServesResults:     true,
		ServesApproveOnly: true,
		ServesDelegation:  true,
		ServesDeploys:     true,
	})
}

func proofOrigins(serverURL string, added ...[]string) []string {
	origins := []string{strings.TrimSuffix(serverURL, "/")}
	for _, origin := range slices.Concat(added...) {
		if !slices.ContainsFunc(origins, func(taken string) bool { return strings.EqualFold(taken, origin) }) {
			origins = append(origins, origin)
		}
	}
	return origins
}
