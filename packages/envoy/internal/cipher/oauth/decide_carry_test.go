package oauth

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func TestDecideDropsTheAccountAndTimeASessionCarries(t *testing.T) {
	t.Parallel()
	provider, subjects := claimsDecider(t)
	for _, subject := range subjects {
		session := oauthstore.NewExchangeSession()
		session.Extra = map[string]any{
			ClaimAccountIssuer:       "https://carried.example",
			ClaimAccountSubject:      "109carried",
			ClaimCredentialCreatedAt: float64(1794900000),
		}
		decideOn(t, provider, subject, session)
		for _, claim := range []string{ClaimAccountIssuer, ClaimAccountSubject, ClaimCredentialCreatedAt} {
			if value, carried := session.Extra[claim]; carried {
				t.Errorf("decide on a %s subject token left %s = %v, which the session carried in; want it dropped", subject.tokenType, claim, value)
			}
		}
	}
}
