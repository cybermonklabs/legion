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
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
		_, served, shared, err := c.serve(t.Context(), key, []string{"GITHUB_READ"}, func() time.Time { return now }, func(context.Context) (secrets.Minted, error) {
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
		_, _, _, err := c.serve(ctx, key, []string{"GITHUB_READ"}, func() time.Time { return now }, func(context.Context) (secrets.Minted, error) {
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

// TestAScopeTokenMintedSlowlyHasItsGraceFromTheMintsEnd: a scope's mint that takes longer than
// MintedGrace answers a token GitHub has only just minted, so a refusal of it within MintedGrace
// of the mint's end asks GitHub nothing.
//
// The named revert: measure the grace from when the release arrived, and the refusal, past that
// grace but inside the one from the mint's end, asks GitHub and may drop a token that works.
func TestAScopeTokenMintedSlowlyHasItsGraceFromTheMintsEnd(t *testing.T) {
	t.Parallel()
	var c scopeTokens
	key := scopeKey{account: "ada", repositories: "all", permissions: "contents:read metadata:read"}
	start := time.Now()
	clock := clocktest.New(start)
	if _, _, _, err := c.serve(t.Context(), key, []string{"GITHUB_READ"}, clock.Now, func(context.Context) (secrets.Minted, error) {
		clock.Set(start.Add(MintedGrace + time.Second))
		return secrets.Minted{Value: "ghs_slow", Expires: start.Add(time.Hour)}, nil
	}); err != nil {
		t.Fatalf("the slow mint: %v", err)
	}
	asked := 0
	names := c.refused(t.Context(), "ghs_slow", start.Add(MintedGrace+5*time.Second), func(context.Context, string) (bool, error) {
		asked++
		return false, nil
	})
	if asked != 0 || names != nil {
		t.Errorf("a refusal 4 seconds after a slow mint ended asked GitHub %d times and dropped %v; want neither", asked, names)
	}
}

// TestAScopeMintThatPanicsLeavesTheScopeToTheNextRelease: the mint a release started for its scope
// panics. The panic goes on to that release's caller, a release waiting for the mint answers
// errScopeMintPanicked, and the next release of the scope mints a token of its own.
//
// The named revert: settle the scope's mint only when it returns, and the waiter and every later
// release of the scope wait for it for good.
func TestAScopeMintThatPanicsLeavesTheScopeToTheNextRelease(t *testing.T) {
	t.Parallel()
	var c scopeTokens
	key := scopeKey{account: "ada", repositories: "all", permissions: "contents:read metadata:read"}
	now := time.Now()
	clock := func() time.Time { return now }
	minting, explode := make(chan struct{}), make(chan struct{})
	panicked := make(chan any, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_, _, _, _ = c.serve(t.Context(), key, []string{"GITHUB_READ"}, clock, func(context.Context) (secrets.Minted, error) {
			close(minting)
			<-explode
			panic("the minter broke")
		})
	}()
	<-minting
	waited := make(chan error, 1)
	go func() {
		_, _, _, err := c.serve(t.Context(), key, []string{"GITHUB_READ"}, clock, func(context.Context) (secrets.Minted, error) {
			t.Error("the waiting release minted; want it to wait for the mint in flight")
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
	close(explode)
	if p := testwait.Receive(t, "the panic to reach the minting release's caller", panicked); p == nil {
		t.Fatalf("the minting release returned; want its mint's panic")
	}
	if err := testwait.Receive(t, "the waiting release to answer", waited); !errors.Is(err, errScopeMintPanicked) {
		t.Errorf("the waiting release answered %v; want errScopeMintPanicked", err)
	}
	minted, served, _, err := c.serve(t.Context(), key, []string{"GITHUB_READ"}, clock, func(context.Context) (secrets.Minted, error) {
		return secrets.Minted{Value: "ghs_next", Expires: now.Add(time.Hour)}, nil
	})
	if err != nil || served || minted.Value != "ghs_next" {
		t.Errorf("the next release answered %q, served %t, %v; want a token minted for it", minted.Value, served, err)
	}
}
