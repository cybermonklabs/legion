package oauth

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func TestDecideDropsTheAccountAndTimeASessionCarries(t *testing.T) {
	t.Parallel()
	provider, subjects := claimsDecider(t)
	for _, subject := range subjects {
		session := oauthstore.NewExchangeSession()
		session.Extra = map[string]any{
			oauthwire.ClaimAccountIssuer:       "https://carried.example",
			oauthwire.ClaimAccountSubject:      "109carried",
			oauthwire.ClaimCredentialCreatedAt: float64(1794900000),
		}
		decideOn(t, provider, subject, session)
		for _, claim := range []string{oauthwire.ClaimAccountIssuer, oauthwire.ClaimAccountSubject, oauthwire.ClaimCredentialCreatedAt} {
			if value, carried := session.Extra[claim]; carried {
				t.Errorf("decide on a %s subject token left %s = %v, which the session carried in; want it dropped", subject.tokenType, claim, value)
			}
		}
	}
}
