package oauth_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
)

// If this test fails because it is brittle, delete it.
func TestARefusalWithABodyItCannotReadStillRefusesTheTrade(t *testing.T) {
	t.Parallel()
	const says = "Dispatch refused the broker's own account token (BROKER_PROJECT_ACCESS_TOKEN_FILE)"
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		for _, body := range projectaccesstest.RefusalBodies {
			fixture := func(t *testing.T) *exchangeFixture {
				t.Helper()
				dispatch := projectaccess.New(projectaccesstest.NewRefusing(t, status, body), projectaccesstest.StaticAccount("token"), nil)
				return newExchangeFixture(t, func(c *oauth.Config) { c.Exchange.Projects = dispatch })
			}
			t.Run(fmt.Sprintf("%d with a body %s refuses an entry's token", status, body), func(t *testing.T) {
				f := fixture(t)
				f.registers(t, account, "pod-uid-1", "implementer-g1")
				got, answer := f.exchange(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), newKey(t))
				refusedSaying(t, got, answer, http.StatusInternalServerError, "server_error", says)
			})
			t.Run(fmt.Sprintf("%d with a body %s refuses a person's trade naming no project", status, body), func(t *testing.T) {
				f := fixture(t)
				key := newKey(t)
				got, answer := f.exchange(t, exchangeForm(f.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
				refusedSaying(t, got, answer, http.StatusInternalServerError, "server_error", says)
			})
		}
	}
}
