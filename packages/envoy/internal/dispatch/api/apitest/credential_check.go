//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

const CheckPerson = "a.person@d.example"

type EndedIssuer struct{}

func (EndedIssuer) Refresh(context.Context, string) (oidc.Session, error) {
	return oidc.Session{}, oidc.ErrGrantRefused
}

type CacheClock struct {
	*clocktest.Fake
	Reads *VerifierClock
}

func (c CacheClock) Now() time.Time { return c.Reads.Now() }

func SeedCheckCookie(t *testing.T, database *store.Store) http.Header {
	t.Helper()
	ctx := context.Background()
	if err := peoplestore.NewPgPeopleStore(database.Pool, TestSigningKey, nil).SignIn(ctx, CheckPerson, "refresh-token", ""); err != nil {
		t.Fatalf("record the sign-in: %v", err)
	}
	generation, err := peoplestore.NewPgSessionStore(database.Pool).EnsureSession(ctx, CheckPerson)
	if err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(CheckPerson, generation, TestSigningKey, false))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}}
}

func BrokerAnswerHolds() time.Duration {
	return time.Duration(*LiveNamedTokenAt("", time.Time{}).ValidFor) * time.Second
}
func Ended(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}
