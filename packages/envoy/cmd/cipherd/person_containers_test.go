package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestTheBootRefusesContainerKindsItCouldNotWriteOrServe: a broker that declares container kinds
// starts only with a writer of its store and a profiles kind of each container kind's name whose
// ways hold the way that kind's credential goes into a call by, behind which each container is
// served; one that declares none starts on any store.
func TestTheBootRefusesContainerKindsItCouldNotWriteOrServe(t *testing.T) {
	t.Parallel()
	kinds := []policy.ContainerKind{{Kind: "githubtoken", Tiers: []string{policy.TierAgent}}}
	declared := []proxyrules.Kind{{Name: "githubtoken", Ways: []string{proxyrules.WaySwap}}}
	writer := memory.NewWriter(memory.New(), "example/agent-secrets/")
	if err := personContainersRefusal(kinds, "memory", writer, declared); err != nil {
		t.Fatalf("kinds with a writer and their profiles kind: %v, want the boot to go on", err)
	}
	if err := personContainersRefusal(nil, "aws-secrets-manager", nil, nil); err != nil {
		t.Fatalf("no kinds on a store with no writer: %v, want the boot to go on", err)
	}
	if err := personContainersRefusal(kinds, "aws-secrets-manager", nil, declared); err == nil || !strings.Contains(err.Error(), "aws-secrets-manager") {
		t.Fatalf("kinds on a store the broker does not write: %v, want a refusal naming the store", err)
	}
	if err := personContainersRefusal(kinds, "memory", writer, []proxyrules.Kind{{Name: "github"}}); err == nil || !strings.Contains(err.Error(), "githubtoken") {
		t.Fatalf("a kind the profiles file does not declare: %v, want a refusal naming githubtoken", err)
	}
	if err := personContainersRefusal(kinds, "memory", writer, []proxyrules.Kind{{Name: "githubtoken", Ways: []string{proxyrules.WayMint}}}); err == nil || !strings.Contains(err.Error(), "does not hold the way swap") {
		t.Fatalf("a stored-value kind whose profiles kind holds only mint: %v, want a refusal naming the way swap", err)
	}
	login := []policy.ContainerKind{{Kind: "gcloudread", Type: policy.TypeGoogleLogin, Tiers: []string{policy.TierAgent}, Scopes: "openid"}}
	if err := personContainersRefusal(login, "memory", writer, []proxyrules.Kind{{Name: "gcloudread", Ways: []string{proxyrules.WaySwap}}}); err == nil || !strings.Contains(err.Error(), "does not hold the way mint") {
		t.Fatalf("a login kind whose profiles kind holds only swap: %v, want a refusal naming the way mint", err)
	}
}
