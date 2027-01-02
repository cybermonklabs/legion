//go:build !cipher_no_aws_roles

package boot

import (
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
)

func init() {
	register(entry{
		kind: aws.Kind, rank: 15, listingRank: 15,
		zero:            func() identity.ProviderConfig { return aws.Config{} },
		load:            func(getenv func(string) string) (identity.ProviderConfig, error) { return aws.LoadConfig(getenv) },
		parseAccount:    aws.ParseAccount,
		accountForm:     aws.AccountForm,
		taskRole:        true,
		bindingSettings: []string{aws.MachineRolesVariable},
		parseBindings: func(getenv func(string) string) (Bindings, error) {
			return aws.ParseServiceBindings(getenv)
		},
		loadWithBindings: func(getenv func(string) string, bindings Bindings) (identity.ProviderConfig, error) {
			return aws.LoadConfigWithBindings(getenv, bindings.(aws.ServiceBindings))
		},
	})
}
