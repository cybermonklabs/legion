package oauth

import (
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func TestDecideDropsThePathAndTheRecordsASubjectTokenBrought(t *testing.T) {
	t.Parallel()
	provider, subjects := claimsDecider(t)
	brought := oauthwire.Claims{
		Path: "native", PathProblem: "program_too_old", Programs: []string{"legacy"},
		PersonSignInID: "example-sign-in", Registration: `["pod","example-pod","example-session"]`, BindingID: "example-binding",
	}.Extra()
	for _, subject := range subjects {
		subject.token = maps.Clone(subject.token)
		maps.Copy(subject.token, brought)
		session := oauthstore.NewExchangeSession()
		session.Extra = maps.Clone(brought)
		decideOn(t, provider, subject, session)
		for claim := range brought {
			if value, carried := session.Extra[claim]; carried {
				t.Errorf("decide on a %s subject token left %s = %v, which the subject token brought; want it dropped", subject.tokenType, claim, value)
			}
		}
	}
}
