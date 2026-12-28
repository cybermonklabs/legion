package oauth

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/oidc"
)

type unansweredKeys struct{}

func (unansweredKeys) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestATradeWithNoWaitArmGivesAnUnreadKeySetThreeSecondsOfItsRoutesEight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		keys := oidc.NewKeysAt("https://issuer.example/keys")
		keys.HTTPClient = &http.Client{Transport: unansweredKeys{}}
		route, cancel := context.WithTimeout(t.Context(), wire.OAuthDeadline)
		defer cancel()
		defer func() {
			time.Sleep(time.Hour)
			synctest.Wait()
		}()
		start := time.Now()
		_, err := keys.Key(exchangeKeysContext(route, nil, readLimit(0)), "key-1", "RS256")
		if waited := time.Since(start); !errors.Is(err, oidc.ErrKeySet) || waited != 3*time.Second {
			t.Fatalf("a trade waited %s for a key set that never answers and ended with %v; want 3s and an unread key set", waited, err)
		}
	})
}
