//go:build !cipher_no_aws

package boot

import (
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
)

func init() {
	register(entry{
		kind: aws.Kind, rank: 40, listingRank: 40,
		zero:         func() identity.ProviderConfig { return aws.Config{} },
		load:         func(getenv func(string) string) (identity.ProviderConfig, error) { return aws.LoadConfig(getenv) },
		parseAccount: aws.ParseAccount,
		accountForm:  aws.AccountForm,
	})
}
