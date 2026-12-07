package oauthstore

import (
	"errors"
	"testing"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// TestSetClaimActorRefusesUnsupportedExtraMember verifies that SetClaimActor does not silently
// discard a delegation act chain containing extra members (as rfc8693's buildActClaim can copy
// from a subject token's nested act map). Instead it records *UnsupportedActorClaimError, preserves
// the error through Clone, leaves existing claims intact, and fails sessionJSON before storage.
func TestSetClaimActorRefusesUnsupportedExtraMember(t *testing.T) {
	t.Parallel()

	session := NewExchangeSession()
	session.SetClaims(oauthwire.Claims{
		Session:      "implementer-g1",
		Person:       "ada@example.com",
		ProjectScope: oauthwire.ProjectScopePerson,
		Projects:     []string{},
		Act:          &oauthwire.Actor{Subject: "existing-actor"},
	})

	// Shape built by rfc8693's buildActClaim when a subject token carries a nested act map with
	// an additional member beyond sub, client_id and act.
	act := map[string]any{
		"sub": "outer-actor",
		"act": map[string]any{
			"sub": "prior-actor",
			"iss": "https://issuer.example",
		},
	}
	session.SetClaimActor(act)

	var unsupported *UnsupportedActorClaimError
	if err := session.ActorError(); !errors.As(err, &unsupported) || !errors.Is(err, ErrUnsupportedActorClaim) {
		t.Fatalf("ActorError() = %v, want *UnsupportedActorClaimError wrapping ErrUnsupportedActorClaim", err)
	}

	// Existing claims (including prior Act) must not have been wiped to nil.
	claims, err := session.Claims()
	if err != nil {
		t.Fatalf("Claims() after rejected SetClaimActor: %v", err)
	}
	if claims.Act == nil || claims.Act.Subject != "existing-actor" {
		t.Fatalf("prior Act = %#v, want existing-actor preserved rather than silently cleared", claims.Act)
	}

	// Clone must carry actorErr across the library's request sanitization.
	cloned, ok := session.Clone().(*ExchangeSession)
	if !ok {
		t.Fatalf("Clone() = %T, want *ExchangeSession", session.Clone())
	}
	if err := cloned.ActorError(); !errors.Is(err, ErrUnsupportedActorClaim) {
		t.Fatalf("cloned ActorError() = %v, want ErrUnsupportedActorClaim", err)
	}

	req := oauth2.NewRequest()
	req.Client = &oauth2.DefaultClient{ID: oauthwire.ExchangeClientID}
	req.SetSession(cloned)
	if _, _, _, err := sessionJSON(req); !errors.As(err, &unsupported) || !errors.Is(err, ErrUnsupportedActorClaim) {
		t.Fatalf("sessionJSON with unsupported actor claim = %v, want *UnsupportedActorClaimError", err)
	}

	// Control: a supported nested act map succeeds and clears any prior actorErr.
	session.SetClaimActor(map[string]any{
		"sub":       "outer-actor",
		"client_id": "client-1",
		"act":       map[string]any{"sub": "prior-actor"},
	})
	if err := session.ActorError(); err != nil {
		t.Fatalf("ActorError() after supported act = %v, want nil", err)
	}
	claims, err = session.Claims()
	if err != nil || claims.Act == nil || claims.Act.Subject != "outer-actor" || claims.Act.Act == nil || claims.Act.Act.Subject != "prior-actor" {
		t.Fatalf("Claims() after supported act = %#v, %v; want outer-actor -> prior-actor", claims.Act, err)
	}
}
