// packages/envoy/internal/cipher/requests/scope_tokens_waiter_test.go
// A release that stops waiting for its scope's mint before the mint settles: the scope tokens
// driven directly, since only they can hold a mint open while a waiter gives up.
package requests

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAScopeWaiterThatGivesUpHoldsNoToken: a release waits for the mint another release of its
// scope started, and its context ends before the mint settles, so it answers ErrMintUpstream and
// takes no token. A reread then drops the mint, so its token is not held either. The release that
// minted is told nobody else holds the token, which its give-back then revokes.
//
// The named revert: leave a waiter that gave up counted as one that holds the token, and the
// minting release is told the token is shared, so nothing ever revokes it.
func TestAScopeWaiterThatGivesUpHoldsNoToken(t *testing.T) {
	t.Parallel()
	var c scopeTokens
	key := scopeKey{account: "ada", repositories: "all", permissions: "contents:read metadata:read"}
	now := time.Now()
	minting, settle := make(chan struct{}), make(chan struct{})
	type answer struct {
		served, shared bool
		err            error
	}
	minted := make(chan answer, 1)
	go func() {
		_, served, shared, err := c.serve(t.Context(), key, []string{"GITHUB_READ"}, now, func(context.Context) (secrets.Minted, error) {
			close(minting)
			<-settle
			return secrets.Minted{Value: "ghs_scope", Expires: now.Add(time.Hour)}, nil
		})
		minted <- answer{served, shared, err}
	}()
	<-minting

	ctx, cancel := context.WithCancel(t.Context())
	waited := make(chan error, 1)
	go func() {
		_, _, _, err := c.serve(ctx, key, []string{"GITHUB_READ"}, now, func(context.Context) (secrets.Minted, error) {
			t.Error("the second release minted; want it to wait for the mint in flight")
			return secrets.Minted{}, nil
		})
		waited <- err
	}()
	testwait.Until(t, "the second release to wait for the mint in flight", func() (int, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		waiters := c.fills[key].waiters
		return waiters, waiters == 1
	})
	cancel()
	if err := <-waited; !errors.Is(err, secrets.ErrMintUpstream) || !errors.Is(err, context.Canceled) {
		t.Fatalf("the release that gave up answered %v; want ErrMintUpstream wrapping its context's end", err)
	}
	c.drop("GITHUB_READ")
	close(settle)
	if got := <-minted; got.err != nil || got.served || got.shared {
		t.Errorf("the minting release answered served %t, shared %t, %v; want a token of its own that nobody else holds", got.served, got.shared, got.err)
	}
}
