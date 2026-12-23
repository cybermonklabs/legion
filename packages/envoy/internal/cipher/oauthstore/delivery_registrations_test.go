package oauthstore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestDeliveryRegistrationNeedsTheSameCredentialAndActivation(t *testing.T) {
	s, pool := newStore(t)
	ctx := context.Background()
	const sessionName = "ses_delivery_registration"
	now := time.Now()
	take, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: sessionName, Principal: "person:ada", Expires: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	mark, err := s.BeginTX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Rollback(mark)
	if err := s.MarkSessionBindingProved(mark, sessionName, take.BindingID); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(mark); err != nil {
		t.Fatal(err)
	}
	credential := oauthwire.DeliveryCredential{Session: sessionName, BindingID: take.BindingID, Person: "ada", ProjectScope: "person", Projects: []string{"P"}, ExpiresAt: now.Add(time.Hour)}
	if err := s.CreateAccessTokenSession(ctx, "own-credential", tokenRequest(t, s, "delivery-original", newCredential(t, pool))); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	registration, err := s.PrepareDeliveryRegistration(ctx, id, "listener-a", "own-credential", credential)
	if err != nil || registration.ID != id || registration.Active {
		t.Fatalf("prepare = %+v, %v; want prepared %s", registration, err, id)
	}
	if _, err := s.CheckDeliveryRegistration(ctx, id, "listener-a", "foreign-credential", credential, false); !errors.Is(err, oauthstore.ErrDeliveryRegistration) {
		t.Fatalf("foreign credential: %v", err)
	}
	changed := credential
	changed.Projects = []string{"P", "Q"}
	if _, err := s.CheckDeliveryRegistration(ctx, id, "listener-a", "own-credential", changed, false); !errors.Is(err, oauthstore.ErrDeliveryRegistration) {
		t.Fatalf("changed scope: %v", err)
	}
	if _, err := s.CheckDeliveryRegistration(ctx, id, "listener-b", "own-credential", credential, true); !errors.Is(err, oauthstore.ErrDeliveryRegistration) {
		t.Fatalf("foreign listener activation: %v", err)
	}
	if active, err := s.CheckDeliveryRegistration(ctx, id, "listener-a", "own-credential", credential, true); err != nil || !active.Active {
		t.Fatalf("activation = %+v, %v", active, err)
	}
	if resumed, err := s.CheckDeliveryRegistration(ctx, id, "listener-a", "own-credential", credential, false); err != nil || !resumed.Active || resumed.ID != id {
		t.Fatalf("resume = %+v, %v", resumed, err)
	}
}

func TestEdgeDeliveryNeverMakesAHistoricalBindingOrTakesABrokerName(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	credential := oauthwire.DeliveryCredential{Session: "ses_edge_delivery", Person: "ada", ProjectScope: "person", Projects: []string{"P"}, ExpiresAt: time.Now().Add(time.Minute), EdgeTokenID: uuid.NewString()}
	edge, err := s.PrepareDeliveryRegistration(ctx, uuid.NewString(), "edge-a", credential.EdgeTokenID, credential)
	if err != nil || edge.BindingID == "" {
		t.Fatalf("edge registration = %+v, %v", edge, err)
	}
	if holder, err := s.CurrentBindingPrincipal(ctx, credential.Session, edge.BindingID); err != nil || holder != "" {
		t.Fatalf("edge delivery entered the historical broker proof: %q, %v", holder, err)
	}
	other := credential
	other.EdgeTokenID = uuid.NewString()
	if _, err := s.PrepareDeliveryRegistration(ctx, uuid.NewString(), "edge-a", other.EdgeTokenID, other); !errors.Is(err, oauthstore.ErrDeliveryRegistration) {
		t.Fatalf("accept a different edge binding: %v", err)
	}
	if _, err := s.BindExchangeSession(ctx, oauthstore.ExchangeClaim{Session: credential.Session, Principal: "person:ada", Expires: time.Now().Add(time.Hour)}); !errors.Is(err, oauthstore.ErrSessionHeld) {
		t.Fatalf("accept a broker owner under the edge name: %v", err)
	}
}
