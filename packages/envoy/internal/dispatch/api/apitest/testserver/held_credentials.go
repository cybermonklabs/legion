//go:build testhooks

package testserver

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func RequireHoldDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset: the tests of a held person's credentials need a disposable test database server")
	}
}

const HoldTestDomain = "other.example"

type GoogleHold struct {
	t          *testing.T
	Database   *store.Store
	People     *peoplestore.PgPeopleStore
	Sessions   *peoplestore.PgSessionStore
	Google     *oidctest.Issuer
	Flow       *oidc.CodeFlow
	Rule       identity.DomainRule
	Membership *identity.Membership
}

const googleHoldRedirect = "https://dispatch.example/auth/callback"

func NewGoogleHold(t *testing.T) *GoogleHold {
	t.Helper()
	RequireHoldDatabase(t)
	database := storetest.Open(t)
	google := oidctest.New(t)
	google.EnableCodeFlow(google.PublishKey(t, "signing-key"), "dispatch-client", "dispatch-secret", googleHoldRedirect)
	flow := oidc.NewCodeFlow(google.URL(), "dispatch-client", "dispatch-secret", HoldTestDomain, oidc.WithWaitArm(testwait.BoundArm(t)))
	hold := &GoogleHold{
		t:        t,
		Database: database,
		People:   peoplestore.NewPgPeopleStore(database.Pool, apitest.TestSigningKey, nil),
		Sessions: peoplestore.NewPgSessionStore(database.Pool),
		Google:   google,
		Flow:     flow,
		Rule:     identity.DomainRule{Domain: HoldTestDomain},
	}
	hold.Membership = &identity.Membership{People: hold.People, SignIn: flow, Rule: hold.Rule}
	return hold
}

func (h *GoogleHold) SignIn(email, subject string) {
	h.t.Helper()
	ctx := context.Background()
	h.Google.SignInAs(map[string]any{"sub": subject, "email": email, "email_verified": true, "hd": HoldTestDomain})
	authURL, err := h.Flow.AuthURL(ctx, googleHoldRedirect, "state", "nonce")
	if err != nil {
		h.t.Fatalf("AuthURL: %v", err)
	}
	code, _ := h.Google.Authorize(h.t, authURL)
	session, err := h.Flow.Exchange(ctx, googleHoldRedirect, code, "nonce")
	if err != nil {
		h.t.Fatalf("Exchange: %v", err)
	}
	person, err := h.Rule.Person(session.Claims)
	if err != nil {
		h.t.Fatalf("the rule refused the sign-in of %s: %v", email, err)
	}
	if err := h.Rule.WriteSignIn(ctx, h.People, person, h.Rule.Subject(session.Claims), session.RefreshToken, session.Claims.Name, session.Claims.HostedDomain, nil); err != nil {
		h.t.Fatalf("record the sign-in of %s: %v", email, err)
	}
}

func (h *GoogleHold) ConfirmedAgo(email string, age time.Duration) {
	h.t.Helper()
	if _, err := h.Database.Pool.Exec(context.Background(), `update people set confirmed_at = now() - make_interval(secs => $2) where email = $1`, email, age.Seconds()); err != nil {
		h.t.Fatalf("date the confirmation of %s %s back: %v", email, age, err)
	}
}

func (h *GoogleHold) RecordsAHold(email string) bool {
	h.t.Helper()
	var held bool
	if err := h.Database.Pool.QueryRow(context.Background(), `select coalesce(held_since > signed_in_at, false) from people where email = $1`, email).Scan(&held); err != nil {
		h.t.Fatalf("read the hold of %s: %v", email, err)
	}
	return held
}

type HoldStandingAnswers map[string]identity.Standing

func (answers HoldStandingAnswers) Standing(_ context.Context, email string) (identity.Standing, error) {
	if standing, known := answers[email]; known {
		return standing, nil
	}
	return identity.Standing{}, errors.New("cannot be read now")
}
