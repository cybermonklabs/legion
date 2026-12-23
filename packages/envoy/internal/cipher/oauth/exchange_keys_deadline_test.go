package oauth_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnExchangeWaitsForAnUnreadKeySetByItsKeysWaitArm: a GitHub workflow run's trade, whose
// issuer's key set the broker has not read yet, waits for the set's first read until the deadline
// ExchangeConfig.KeysWaitArm gives the exchange's key lookups (exchangeKeysContext). "ended": an
// arm whose deadline has passed before the trade asks for a key is answered 503
// temporarily_unavailable with code ISSUER_UNAVAILABLE and Retry-After 5, the key set's default
// FailureSpacing, since the key source answers a wait whose deadline has passed ErrKeySet. "the
// test's arm": the test's give-up (testwait.BoundArm) is answered 200. Only "ended" depends on the
// arm reaching the key lookup: the local issuer answers well within the production limit,
// exchangeReadLimit.
func TestAnExchangeWaitsForAnUnreadKeySetByItsKeysWaitArm(t *testing.T) {
	t.Parallel()
	trade := func(t *testing.T, arm oidc.WaitArm) (int, http.Header, map[string]any) {
		t.Helper()
		f := newExchangeFixture(t, func(c *oauth.Config) { c.Exchange.KeysWaitArm = arm }, func(id *identities) {
			id.githubIssuer.Keys = oidc.NewKeysAt(id.githubIssuer.URL+"/keys", oidc.WithWaitArm(testwait.BoundArm(t)))
		}, keptCold("the trade waits for the GitHub key set's first read by its keys wait arm"))
		return f.post(t, "/token", exchangeForm(f.workflowToken(t, "first-read-1", nil), oauthwire.SubjectTokenTypeGitHub, "release-run-1"), newKey(t))
	}
	t.Run("ended", func(t *testing.T) {
		ended := func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
			return context.WithDeadline(ctx, time.Now().Add(-bound))
		}
		status, header, body := trade(t, ended)
		answeredTemporarilyUnavailable(t, "a workflow run's trade whose keys deadline passed before its key set's first read", status, header, body, "5")
	})
	t.Run("the test's arm", func(t *testing.T) {
		status, _, body := trade(t, testwait.BoundArm(t))
		if status != http.StatusOK || body["access_token"] == nil {
			t.Fatalf("a workflow run's trade whose keys deadline is the test's give-up = %d %v %v, want 200 and an access token from its key set's first read",
				status, body["error"], body["error_description"])
		}
	})
}
