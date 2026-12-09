package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// grantLogAccountPages is one process's per-principal page bucket: five pages a second,
// burst twenty. takeAt spends one page, an event-part page included. Only configured verified
// accounts have keys, so unlisted accounts cannot grow the keyed limiter. The route consults
// this bucket once its canonical refusal exists; until then the address bucket and page-build
// bound alone decide its rate refusals.
type grantLogAccountPages struct {
	keys    map[identity.Account]string
	limiter *ratelimit.Keyed
}

func newGrantLogAccountPages(accounts map[identity.Account]Account) *grantLogAccountPages {
	return &grantLogAccountPages{
		keys: grantLogAccountKeys(accounts),
		limiter: ratelimit.NewKeyed(ratelimit.Limit{
			Every: time.Second / 5,
			Burst: 20,
		}),
	}
}

// takeAt spends one page of principal's bucket at now. An account not configured at boot is
// refused without reaching the keyed limiter, and so gets no bucket.
func (p *grantLogAccountPages) takeAt(principal identity.Account, now time.Time) bool {
	key, configured := p.keys[principal]
	return configured && p.limiter.AllowAt(key, now)
}

// grantLogAccountKeys freezes the configured verified accounts and their canonical keys. The
// provider kind and its account address identify a principal, never the shared policy name.
// A NUL separates the kind from the address, so even an address containing ':' is unambiguous.
func grantLogAccountKeys(accounts map[identity.Account]Account) map[identity.Account]string {
	keys := make(map[identity.Account]string, len(accounts))
	for principal := range accounts {
		keys[principal] = string(principal.Kind) + "\x00" + principal.Address
	}
	return keys
}
