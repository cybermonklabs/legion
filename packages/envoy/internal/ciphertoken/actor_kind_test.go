package ciphertoken_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func TestActorBindingKindCannotMisclassifyLauncherAsSession(t *testing.T) {
	answer := ciphertoken.Introspection{Active: true, ClientID: ciphertoken.ExchangeClientID, Session: "staging-actor-session",
		Thumbprint: "holder", Person: "person@example.test", ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{"TEST"}, ActorUID: "actor", Owner: "legion-test", BindingGeneration: 1}
	if _, err := ciphertoken.SessionCaller(answer); err != nil {
		t.Fatalf("legacy credential fixture was not accepted: %v", err)
	}
	for _, kind := range []string{"launcher", "unrecognized"} {
		answer.BindingKind = kind
		if _, err := ciphertoken.SessionCaller(answer); !errors.Is(err, ciphertoken.ErrNotASession) {
			t.Fatalf("%s credential classified as a session: %v", kind, err)
		}
	}
}

func TestRoleBindingSessionNamesOnlyItsOwnProject(t *testing.T) {
	answer := ciphertoken.Introspection{Active: true, ClientID: ciphertoken.ExchangeClientID, Session: "staging-actor-session",
		Thumbprint: "holder", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"TEST"},
		ActorUID: "actor", Owner: "legion-test", BindingGeneration: 1, BindingKind: "role"}
	got, err := ciphertoken.SessionCaller(answer)
	if err != nil || got.Session != answer.Session || len(got.Projects) != 1 || got.Projects[0] != "TEST" {
		t.Fatalf("role credential = %+v, %v; want the registered session scoped to TEST", got, err)
	}
	answer.Projects = []string{"OTHER"}
	if _, err := ciphertoken.SessionCaller(answer); !errors.Is(err, ciphertoken.ErrNotASession) {
		t.Fatalf("different project classified as the role's session: %v", err)
	}
}

func TestLauncherVerifierChecksProofAndLiveBinding(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	const token = "launcher-token"
	answer := ciphertoken.Introspection{Active: true, ClientID: ciphertoken.ExchangeClientID,
		ActorUID: "actor", Owner: "legion-test", BindingGeneration: 2, BindingKind: "launcher", BootstrapRoute: "actor",
		Thumbprint: caller.jkt, ValidFor: new(int64(8)), ExpiresAt: time.Now().Add(time.Minute).Unix()}
	rig.broker.Says(token, answer)
	if _, err := rig.verifier.VerifyLauncher(t.Context(), newSigner(t).at(resourcePath, token)); !errors.Is(err, ciphertoken.ErrProofInvalid) {
		t.Fatalf("launcher accepted proof from the wrong key: %v", err)
	}
	request := caller.at(resourcePath, token)
	got, err := rig.verifier.VerifyLauncher(t.Context(), request)
	if err != nil || got != (ciphertoken.LauncherIdentity{ActorUID: "actor", Owner: "legion-test", Kind: "launcher", Thumbprint: caller.jkt, Generation: 2}) {
		t.Fatalf("launcher identity = %+v, %v", got, err)
	}
	if _, err := rig.verifier.VerifyLauncher(t.Context(), request); !errors.Is(err, ciphertoken.ErrProofInvalid) {
		t.Fatalf("launcher accepted a repeated proof: %v", err)
	}
	rig.broker.Says(token, ciphertoken.Introspection{})
	if _, err := rig.verifier.VerifyLauncher(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, ciphertoken.ErrNotActive) {
		t.Fatalf("launcher accepted after Cipher ended the generation: %v", err)
	}
}
