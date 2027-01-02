package boot

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/oidcissuer"
)

// The oidc provider reads no account of a setting that names a caller (parseAccount): its
// accounts are workloads' and appear only on the pod side of BROKER_POD_REGISTRARS.
func init() {
	register(entry{
		kind: oidcissuer.Kind, rank: 40, listingRank: 40,
		zero: func() identity.ProviderConfig { return oidcissuer.Config{} },
		load: func(getenv func(string) string) (identity.ProviderConfig, error) {
			return oidcissuer.LoadConfig(getenv)
		},
		parseRegisteredAccount: func(cfg identity.ProviderConfig, setting, text, account string) (string, bool, error) {
			return cfg.(oidcissuer.Config).ParseRegisteredAccount(setting, text, account)
		},
	})
}
