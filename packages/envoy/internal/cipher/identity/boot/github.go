//go:build !cipher_no_github

package boot

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/github"
)

func init() {
	register(entry{
		kind: github.Kind, rank: 30, listingRank: 20,
		zero: func() identity.ProviderConfig { return github.Config{} },
		load: func(getenv func(string) string) (identity.ProviderConfig, error) { return github.LoadConfig(getenv) },
	})
}
