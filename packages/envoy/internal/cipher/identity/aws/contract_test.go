package aws_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/identity/identitytest"
	"github.com/sjawhar/envoy/internal/oidc"
)

const contractRole = "arn:aws:iam::111122223333:role/example-path/example-role"

func stsClaims(principal any) map[string]any {
	return map[string]any{"https://sts.amazonaws.com/": map[string]any{
		"aws_account": "111122223333", "source_region": "us-east-1", "principal_id": principal,
	}}
}

func TestAWSRunsTheIdentityContract(t *testing.T) {
	identitytest.Contract(t, identitytest.Fixture{
		New: func(_ *testing.T, issuer string, keys *oidc.Keys, audience string) identity.Provider {
			return aws.New(aws.Config{Issuer: issuer, Keys: keys, NATSAudience: audience})
		},
		Kind:     aws.Kind,
		Audience: "envoy-nats",
		Subject:  contractRole,
		Claims:   stsClaims(contractRole),
		Want:     identity.Account{Kind: aws.Kind, Address: contractRole},
	})
}
