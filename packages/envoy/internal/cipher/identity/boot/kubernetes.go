//go:build !cipher_no_kubernetes

package boot

import (
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

func init() {
	register(entry{
		kind: kubernetes.Kind, rank: 10, listingRank: 10,
		zero: func() identity.ProviderConfig { return kubernetes.Config{} },
		load: func(getenv func(string) string) (identity.ProviderConfig, error) {
			return kubernetes.LoadConfig(getenv)
		},
		parseAccount:        kubernetes.ParseAccount,
		parseServiceAccount: kubernetes.ParseServiceAccount,
		parsePodAccount:     kubernetes.ParsePodAccount,
		accountForm:         kubernetes.AccountForm,
		exchangeAccounts:    kubernetes.ExchangeAccountsVariable,
	})
}
