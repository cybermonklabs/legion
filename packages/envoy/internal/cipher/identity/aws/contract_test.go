package aws_test

import (
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/identity/identitytest"
	"github.com/sjawhar/envoy/internal/oidc"
)

type awsContractProvider struct {
	identity.Provider
	caller identity.CallerVerifier
}

func (p awsContractProvider) CallerVerifier([]string) identity.CallerVerifier {
	return p.caller
}

func TestAWSRunsTheIdentityContract(t *testing.T) {
	const role = "arn:aws:iam::123456789012:role/workloads/example-worker"
	claims := map[string]any{"https://sts.amazonaws.com/": map[string]any{"principal_id": role}}
	tradeClaims := maps.Clone(claims)
	tradeClaims["sub"] = role
	identitytest.Contract(t, identitytest.Fixture{
		New: func(t *testing.T, issuer string, _ *oidc.Keys, audience string) identity.Provider {
			env := map[string]string{
				"BROKER_AWS_OIDC_ISSUER":   issuer,
				"BROKER_AWS_OIDC_AUDIENCE": audience,
				"BROKER_AWS_MACHINE_ROLES": "worker=" + role,
			}
			cfg, err := aws.LoadConfig(func(key string) string { return env[key] })
			if err != nil {
				t.Fatalf("load AWS identity settings: %v", err)
			}
			opened, err := cfg.WithShared(identity.Shared{Callers: map[identity.Kind]bool{"aws": true}}).Open(t.Context(), nil)
			if err != nil {
				t.Fatalf("open the AWS identity provider: %v", err)
			}
			now := time.Now()
			tradeClaims["iss"] = issuer
			tradeClaims["iat"], tradeClaims["exp"] = now.Add(-time.Minute).Unix(), now.Add(4*time.Minute).Unix()
			caller := opened.Callers[identity.UseAPI]
			if caller == nil {
				t.Fatal("opening AWS for HTTP callers gave no verifier")
			}
			return awsContractProvider{Provider: opened.Provider, caller: caller}
		},
		Kind:           "aws",
		Audience:       "https://broker.example",
		Subject:        role,
		Claims:         claims,
		CallerLifetime: 5 * time.Minute,
		Want:           identity.Account{Kind: "aws", Address: role},
		Trades: []identitytest.TradeFixture{{
			TokenType:     aws.SubjectTokenType,
			Claims:        tradeClaims,
			WantPrincipal: "aws:" + role,
		}},
	})
}
