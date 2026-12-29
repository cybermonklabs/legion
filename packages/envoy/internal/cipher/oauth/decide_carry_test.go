package oauth

import (
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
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

func TestDecideDropsTheOwnerASubjectTokenNames(t *testing.T) {
	t.Parallel()
	provider, subjects := claimsDecider(t)
	owners := map[string]map[string]any{
		"a Legion daemon's session": {oauthwire.ClaimLegionOwner: "legion-elsewhere"},
		"an actor's binding": {
			oauthwire.ClaimActorUID: "actor-elsewhere", oauthwire.ClaimOwner: "theorem-session", oauthwire.ClaimBindingGeneration: float64(3),
		},
	}
	traded := 0
	for _, subject := range subjects {
		if subject.tokenType != tokenTypeAccessToken {
			continue
		}
		plain := oauthstore.NewExchangeSession()
		decideOn(t, provider, subject, plain)
		want, err := oauthwire.Authority(plain.Decided, nil)
		if err != nil {
			t.Fatalf("the authority of a token traded for one with no owner: %v", err)
		}
		for name, owner := range owners {
			traded++
			owned, session := subject, oauthstore.NewExchangeSession()
			owned.token = maps.Clone(subject.token)
			maps.Copy(owned.token, owner)
			decideOn(t, provider, owned, session)
			if got, err := oauthwire.Authority(session.Decided, nil); err != nil || string(got) != string(want) {
				t.Errorf("a token traded for one of %s has the authority %s (%v), want %s", name, got, err, want)
			}
			for claim := range owner {
				if value, carried := session.Extra[claim]; carried {
					t.Errorf("a token traded for one of %s keeps its %s = %v, want it dropped", name, claim, value)
				}
			}
		}
	}
	if traded == 0 {
		t.Fatal("no fixture trades an access token")
	}
}
