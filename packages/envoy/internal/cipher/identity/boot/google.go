//go:build !cipher_no_google

package boot

import (
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
)

func init() {
	register(entry{
		kind: google.Kind, rank: 20, listingRank: 30,
		zero:            func() identity.ProviderConfig { return google.Config{} },
		load:            func(getenv func(string) string) (identity.ProviderConfig, error) { return google.LoadConfig(getenv) },
		parseAccount:    google.ParseAccount,
		accountForm:     google.AccountForm,
		holdReader:      true,
		bindingSettings: []string{"BROKER_VM_SERVICES"},
		parseBindings: func(getenv func(string) string) (Bindings, error) {
			return google.ParseServiceBindings(getenv)
		},
		loadWithBindings: func(getenv func(string) string, bindings Bindings) (identity.ProviderConfig, error) {
			return google.LoadConfigWithServiceBindings(getenv, bindings.(google.ServiceBindings))
		},
	})
}

func legionPlanted643() {
	x := 643
	x = x // planted 643
	_ = x
}
