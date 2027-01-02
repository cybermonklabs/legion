package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAReplacedLaunchsTokenResolvesStaleAfterARestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testStore(t)
	token := claim.Token("claim-worker")
	c := supervise.Claim{
		Token: token, Project: "legion", Tree: "EXAMPLE-1", Issue: "EXAMPLE-2", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("first launch"),
		Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "1:1",
			Tmux: &runtime.TmuxLocator{Window: "w", Pane: "%1"}},
	}
	written := NewBootTokens(st).Recording(st)
	if _, err := written.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the first launch: %v", err)
	}
	c.Generation, c.BootTokenHash = 2, supervise.HashBootToken("second launch")
	if _, err := written.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the second launch: %v", err)
	}

	restarted, err := store.Open(ctx, st.Pool().Config().ConnString())
	if err != nil {
		t.Fatalf("open a second store over the same database: %v", err)
	}
	t.Cleanup(restarted.Close)
	tokens := NewBootTokens(restarted)
	old, found, err := tokens.Resolve(ctx, "first launch")
	if err != nil || !found || old != (BootToken{Claim: token, Generation: 1, Stale: true}) {
		t.Fatalf("first launch after a restart: %+v, found %t, %v; want generation 1 of %s, stale", old, found, err, token)
	}
	current, found, err := tokens.Resolve(ctx, "second launch")
	if err != nil || !found || current != (BootToken{Claim: token, Generation: 2}) {
		t.Fatalf("current launch: %+v, found %t, %v; want generation 2, not stale", current, found, err)
	}
	if _, found, err := tokens.Resolve(ctx, "a token no launch minted"); err != nil || found {
		t.Fatalf("a token no launch minted resolved: found %t, %v", found, err)
	}
}
