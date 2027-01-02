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
	"github.com/sjawhar/envoy/internal/awsoidc"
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
	if config := boot.AWSServiceTokens; config.issuer != "" {
		slog.Info("dispatch: verifying AWS role tokens", "issuer", redact.URL(config.issuer), "audience", config.audience, "roles", len(config.roles))
	}
}

func serviceTokenVerifier(boot bootConfig, options ...oidc.LazyOption) *dispatchServiceTokenVerifier {
	config := boot.AWSServiceTokens
	if len(boot.OIDCIssuers) == 0 && config.issuer == "" {
		return nil
	}
	options = append(oidcOptions(boot), options...)
	verifiers := &dispatchServiceTokenVerifier{config: config}
	if len(boot.OIDCIssuers) > 0 {
		verifiers.projected = oidc.NewVerifierSet(boot.OIDCIssuers, boot.OIDCAudience, options...)
	}
	if config.issuer != "" {
		var err error
		verifiers.aws, err = awsoidc.NewVerifier(config.issuer, config.audience, options...)
		if err != nil {
			panic("invalid AWS service issuer after configuration validation: " + err.Error())
		}
	}
	return verifiers
}

func oidcOptions(boot bootConfig) []oidc.LazyOption {
	return append([]oidc.LazyOption{
		oidc.WithDiscoveryRetrySpacing(boot.OIDCDiscoveryRetry),
		oidc.WithDiscoveryRetryFirst(boot.OIDCDiscoveryRetry),
	}, oidcGiveUp(boot)...)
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
