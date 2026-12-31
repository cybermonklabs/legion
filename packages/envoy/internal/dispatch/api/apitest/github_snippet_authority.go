//go:build testhooks

package apitest

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githuboauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func LinkGitHub(t *testing.T, connections *store.GitHubConnections, login string, principal auth.Principal, user githuboauth.User, tokens githuboauth.Tokens) {
	t.Helper()
	nonce := uuid.NewString()
	if err := connections.StartLink(t.Context(), nonce, login, principal, time.Hour); err != nil {
		t.Fatalf("start the link of %s's GitHub account: %v", login, err)
	}
	claim, err := connections.ClaimLink(t.Context(), nonce, login, principal, time.Hour)
	if err != nil {
		t.Fatalf("claim the link of %s's GitHub account: %v", login, err)
	}
	if err := connections.CompleteLink(t.Context(), claim, user, tokens, nil); err != nil {
		t.Fatalf("complete the link of %s's GitHub account: %v", login, err)
	}
}
