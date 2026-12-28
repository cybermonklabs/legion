package ciphertoken_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertoken"
	internal "github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
)

const (
	ownerOrigin = "https://owner.example"
	ownerLink   = ownerOrigin + "/link"
	foreignLink = "https://foreign.example/link"
)

func TestVerifierReturnsIntrospectedActorIdentity(t *testing.T) {
	t.Parallel()
	v, broker, signer := verifierFixture(t)
	actor := tokenAnswer(signer.JKT())
	actor.ActorUID, actor.Owner, actor.BindingGeneration = "actor-123", "example-owner", 17
	broker.Says("actor-token", actor)
	broker.Says("session-token", tokenAnswer(signer.JKT()))
	heldActor := actor
	heldActor.Held = true
	broker.Says("held-token", heldActor)

	for _, tc := range []struct {
		token, uid, owner string
		generation        int64
		held              bool
	}{
		{"actor-token", "actor-123", "example-owner", 17, false},
		{"session-token", "", "", 0, false},
		{"held-token", "actor-123", "example-owner", 17, true},
	} {
		t.Run(tc.token, func(t *testing.T) {
			r := signer.Signed(t, http.MethodGet, ownerLink, tc.token)
			r.Header.Set("X-Actor-UID", "caller-supplied-uid")
			r.Header.Set("X-Actor-Owner", "caller-supplied-owner")
			r.Header.Set("X-Binding-Generation", "21")
			got, err := v.Verify(r)
			if err != nil {
				t.Fatal(err)
			}
			if got.ActorUID != tc.uid || got.Owner != tc.owner || got.BindingGeneration != tc.generation {
				t.Fatalf("actor identity = (%q, %q, %d), want (%q, %q, %d)", got.ActorUID, got.Owner, got.BindingGeneration, tc.uid, tc.owner, tc.generation)
			}
			if got.Held != tc.held {
				t.Fatalf("held = %t, want %t: the owner refuses a held caller by this field", got.Held, tc.held)
			}
			if got.Session != "session-123" || got.Person != "user@example.com" {
				t.Fatalf("session identity = (%q, %q), want the introspected session and person", got.Session, got.Person)
			}
		})
	}
	for _, bearer := range broker.Bearers() {
		if bearer != "Bearer reader-token" {
			t.Errorf("introspection authorization = %q, want the service account bearer", bearer)
		}
	}
}

func TestVerifierRefusesAReplayedProof(t *testing.T) {
	t.Parallel()
	v, broker, signer := verifierFixture(t)
	broker.Says("session-token", tokenAnswer(signer.JKT()))

	first := signer.Signed(t, http.MethodGet, ownerLink, "session-token")
	if _, err := v.Verify(first); err != nil {
		t.Fatalf("first presentation: %v", err)
	}
	if _, err := v.Verify(first); err == nil {
		t.Fatal("accepted the same proof a second time")
	}
	if _, err := v.Verify(signer.Signed(t, http.MethodGet, ownerLink, "session-token")); err != nil {
		t.Fatalf("new proof for the same token: %v", err)
	}
}

func TestVerifierRefusesAProofForAnotherOrigin(t *testing.T) {
	t.Parallel()
	v, broker, signer := verifierFixture(t)
	broker.Says("session-token", tokenAnswer(signer.JKT()))

	if _, err := v.Verify(signer.Signed(t, http.MethodGet, foreignLink, "session-token")); err == nil {
		t.Fatal("accepted a proof for the incoming host instead of the configured origin")
	}
	if _, err := v.Verify(signer.Signed(t, http.MethodGet, ownerLink, "session-token")); err != nil {
		t.Fatalf("proof for the configured origin: %v", err)
	}
}

// TestVerifierFollowsNoRedirect: a broker URL that answers 307 to another
// server does not get the introspection form, with its reader token, sent
// on, and the other server's active answer is not taken as the broker's.
func TestVerifierFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	target := ciphertokentest.NewStubBroker(t)
	signer := ciphertokentest.NewCaller(t)
	target.Says("session-token", tokenAnswer(signer.JKT()))
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.Server.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	v, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: redirector.URL,
		Account:   func() (string, error) { return "reader-token", nil },
		Origin:    ownerOrigin,
		HTTP:      redirector.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(signer.Signed(t, http.MethodGet, ownerLink, "session-token")); err == nil {
		t.Fatal("accepted a token whose introspection was redirected")
	}
	if n := target.Count(); n != 0 {
		t.Fatalf("the redirect target got %d introspections; the verifier must not follow a redirect", n)
	}
}

func verifierFixture(t *testing.T) (*ciphertoken.Verifier, *ciphertokentest.StubBroker, *ciphertokentest.Caller) {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: broker.Server.URL,
		Account:   func() (string, error) { return "reader-token", nil },
		Origin:    ownerOrigin,
		HTTP:      broker.Server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return verifier, broker, ciphertokentest.NewCaller(t)
}

func tokenAnswer(jkt string) internal.Introspection {
	return internal.Introspection{
		Active: true, Session: "session-123", Person: "user@example.com",
		ProjectScope: internal.ProjectScopePerson, ClientID: internal.ExchangeClientID,
		Thumbprint: jkt, ValidFor: new(int64(8)), ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}
}
