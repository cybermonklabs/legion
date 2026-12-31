package oauth

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"authelia.com/provider/oauth2/handler/rfc8693"
	"authelia.com/provider/oauth2/token/jwt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

type unansweredKeys struct{}

func (unansweredKeys) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

type keyedSignIn struct {
	secondSignIn
	keys identity.KeySource
}

func (p keyedSignIn) TokenTypes() []identity.TokenType {
	return []identity.TokenType{{Name: secondSignInType, Issuer: "https://issuer.example", Audience: "broker", Keys: p.keys}}
}

func TestATradeWithNoWaitArmGivesAnUnreadKeySetThreeSecondsOfItsRoutesEight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		keys := oidc.NewKeysAt("https://issuer.example/keys")
		keys.HTTPClient = &http.Client{Transport: unansweredKeys{}}
		registry, err := identity.NewRegistry([]identity.Provider{keyedSignIn{keys: keys}}, nil)
		if err != nil {
			t.Fatalf("identity.NewRegistry: %v", err)
		}
		route, cancel := context.WithTimeout(t.Context(), wire.OAuthDeadline)
		defer cancel()
		defer func() {
			time.Sleep(time.Hour)
			synctest.Wait()
		}()
		start := time.Now()
		types := exchangeTypes{exchange: ExchangeConfig{Registry: registry}}.GetRFC8693TokenTypes(route)
		_, err = types[secondSignInType].(*rfc8693.JWTType).ValidateFunc(&jwt.Token{KeyID: "key-1", SignatureAlgorithm: "RS256"})
		if waited := time.Since(start); !errors.Is(err, oidc.ErrKeySet) || waited != 3*time.Second {
			t.Fatalf("a trade waited %s for a key set that never answers and ended with %v; want 3s and an unread key set", waited, err)
		}
	})
}
