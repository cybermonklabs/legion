package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/serviceend"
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
	return append([]oidc.LazyOption{
		oidc.WithDiscoveryRetrySpacing(boot.OIDCDiscoveryRetry),
		oidc.WithDiscoveryRetryFirst(boot.OIDCDiscoveryRetry),
	}, oidcGiveUp(boot)...)
}

func serviceEndChecker(boot bootConfig) *serviceend.Checker {
	if boot.AgentSecretsURL == "" || len(boot.OIDCIssuers) == 0 {
		return nil
	}
	account := ciphertoken.NewAccountToken(dispatchcipher.TokenFileSetting, boot.AgentSecretsTokenFile)
	return serviceend.New(serviceend.NewCipher(boot.AgentSecretsURL, account, nil), clock.Real(), slog.Default())
}

func brokerTokenVerifier(boot bootConfig, database *store.Store, serverURL string) (*ciphertoken.Verifier, error) {
	if boot.AgentSecretsURL == "" {
		return nil, nil
	}
	arm := brokerTokenGiveUpArm(boot)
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
