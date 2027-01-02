package api

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
)

type kindNotingTokens struct {
	handoffTokens
	mu    sync.Mutex
	kinds []string
}

func (k *kindNotingTokens) note(ctx context.Context) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.kinds = append(k.kinds, githubrate.CallerOf(ctx))
}

func (k *kindNotingTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	k.note(ctx)
	return k.handoffTokens.Token(ctx, role, owner)
}

func (k *kindNotingTokens) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	k.note(ctx)
	return k.handoffTokens.ReadToken(ctx, role, owner)
}

func (k *kindNotingTokens) InstalledOwners(ctx context.Context, role appauth.AppRole) ([]string, error) {
	k.note(ctx)
	return k.handoffTokens.InstalledOwners(ctx, role)
}

func TestTheControllerCredentialCountsUnderItsOwnKind(t *testing.T) {
	t.Parallel()
	tokens := &kindNotingTokens{}
	h := newControllerCredentialHarness(t, tokens, false)
	if recorder := h.controllerGitHubCredential(h.mintedSecret()); recorder.Code != http.StatusOK {
		t.Fatalf("controller github credential = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	tokens.mu.Lock()
	defer tokens.mu.Unlock()
	if len(tokens.kinds) == 0 {
		t.Fatal("the controller credential route made no GitHub call")
	}
	for _, kind := range tokens.kinds {
		if kind != "controller_credential" {
			t.Fatalf("the controller credential route called GitHub under the caller kinds %q, want each controller_credential", tokens.kinds)
		}
	}
}
