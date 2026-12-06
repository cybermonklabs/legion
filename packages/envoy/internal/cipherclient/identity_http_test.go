package cipherclient

import (
	"net/http"
	"testing"
)

// Identity exchanges must use the poller's plain client too, not merely its final broker
// request: pool and workflow-run exchanges otherwise capture the process's stderr recorder.
func TestMachineIdentityWithHTTPUsesTheExplicitClientForEveryExchange(t *testing.T) {
	t.Parallel()
	client := &http.Client{}
	for _, kind := range []string{IdentityPool, IdentityGitHubActions} {
		t.Run(kind, func(t *testing.T) {
			env := map[string]string{
				IdentityVar: kind, MachineTokenFileVar: "/fixture/projected-token",
				MachineAudienceVar: "https://dispatch.example", PoolAudienceVar: "fixture-pool",
				PoolAccountVar: "fixture@example.com", ActionsIDTokenRequestURLVar: "https://issuer.example/token",
				ActionsIDTokenRequestTokenVar: "fixture-request-token",
			}
			source, err := MachineIdentityWithHTTP(func(key string) string { return env[key] }, client)
			if err != nil {
				t.Fatal(err)
			}
			var used *http.Client
			switch s := source.(type) {
			case *PoolIdentity:
				used = s.HTTP
			case *GitHubActionsIdentity:
				used = s.HTTP
			default:
				t.Fatalf("identity %s uses unexamined exchange source %T", kind, source)
			}
			if used != client {
				t.Fatalf("identity %s captured client %p, want poller's explicit client %p", kind, used, client)
			}
		})
	}
}
