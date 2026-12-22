// packages/envoy/internal/cipher/requests/scope_token_grace_test.go
// The grace a scope's token has after GitHub minted it (MintedGrace), counted from the mint.
package requests_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAScopeTokenGitHubMintedSlowlyIsNotConfirmedWithinItsGrace: GitHub answers a release's token
// request more than MintedGrace after the release began, as a slow answer or the minter's retries
// of a failed request make it, and a call that carried the new token is refused at once. The
// broker asks GitHub nothing about a token minted in the last ten seconds (MintedGrace: "how long
// after its mint a scope's token is never confirmed"), since GitHub may refuse a token it minted
// moments ago, so this refusal asks GitHub nothing.
//
// The defect it names: serve holds the token with quietUntil counted from the time the release
// began (the now it was handed before the mint), not from GitHub's answer, so a mint slower than
// MintedGrace leaves its token no grace at all, and a refusal GitHub gives a token it minted
// moments ago is confirmed, which can drop the token and mint again.
func TestAScopeTokenGitHubMintedSlowlyIsNotConfirmedWithinItsGrace(t *testing.T) {
	t.Parallel()
	f := newScopeFixture(t, false)
	start := time.Now()
	clock := clocktest.New(start)
	f.Clock = clock
	grantID, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	gate := f.holdTokens()
	type released struct {
		token string
		err   error
	}
	done := make(chan released, 1)
	go func() {
		values, _, err := f.AirlockValues(context.Background(), grantID)
		done <- released{values["GITHUB_READ"].Slots[requests.SlotValue], err}
	}()
	testwait.Until(t, "the release's token request to reach GitHub", func() (int, bool) {
		minted := f.mints()
		return minted, minted >= 1
	})
	// GitHub answers the token request MintedGrace and five seconds after the release began.
	clock.Set(start.Add(requests.MintedGrace + 5*time.Second))
	close(gate)
	got := <-done
	if got.err != nil || got.token == "" {
		t.Fatalf("the release answered %v and a token of %d bytes; want the scope's token", got.err, len(got.token))
	}
	if names := f.ScopeTokenRefused(t.Context(), got.token); names != nil || f.confirms.Load() != 0 {
		t.Errorf("a refusal of a token GitHub minted moments ago asked GitHub %d times whether it works and dropped %v; want no ask within MintedGrace of the mint", f.confirms.Load(), names)
	}
}
