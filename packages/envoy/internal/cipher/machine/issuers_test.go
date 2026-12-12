package machine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/oidc/idtoken"
)

// TestAServiceTokenIsTakenOnlyFromTheIssuersItsEntryNames: a listed account's token is taken only
// from an issuer its BROKER_SERVICE_LOGINS entry names; the same account of another named issuer is
// ErrAccountNotListed, as an account no entry lists is. The credential a login issues records the
// URL of the issuer whose token made it, and authenticates.
func TestAServiceTokenIsTakenOnlyFromTheIssuersItsEntryNames(t *testing.T) {
	first := idtoken.NamedIssuer{Name: "first", URL: "https://first.example"}
	second := idtoken.NamedIssuer{Name: "second", URL: "https://second.example"}
	for _, c := range []struct {
		name   string
		names  []string
		issuer idtoken.NamedIssuer
		listed bool
	}{
		{"the first issuer's token, its entry naming the first", []string{"first"}, first, true},
		{"the second issuer's token, its entry naming the first alone", []string{"first"}, second, false},
		{"the second issuer's token, its entry naming both", []string{"first", "second"}, second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := newFixture(t)
			ctx := context.Background()
			svc.Enroll.Issuers = []idtoken.NamedIssuer{first, second}
			svc.Enroll.Pod = fakeTokens{claims: identity.AccountClaims{
				Subject: daemonTokenAccount, IssuedAt: time.Now(), Expiry: time.Now().Add(time.Hour), Issuer: c.issuer.Name,
			}}
			svc.Enroll.ServiceLogins = map[string]enroll.ServiceLogin{daemonTokenAccount: {Service: "legion-daemon", Issuers: c.names}}
			account, err := svc.VerifyServiceToken(ctx, "the-daemon's-token")
			if !c.listed {
				if !errors.Is(err, ErrAccountNotListed) {
					t.Fatalf("VerifyServiceToken = %v, want ErrAccountNotListed: the entry names %v, and the token is %s's", err, c.names, c.issuer.Name)
				}
				return
			}
			if err != nil {
				t.Fatalf("VerifyServiceToken = %v, want the account: the entry names %v", err, c.names)
			}
			key, err := proof.NewKey()
			if err != nil {
				t.Fatal(err)
			}
			compact, err := record.Sign(key, testAudience, []record.AuthorizationDetail{
				{Type: "launcher_credential", Identifier: "legion-daemon", Service: "legion-daemon"},
			}, "", "", nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			issued, err := svc.TokenLogin(ctx, account, compact)
			if err != nil {
				t.Fatalf("TokenLogin: %v", err)
			}
			var recorded *string
			if err := svc.Store.Pool.QueryRow(ctx, `select issuer from launcher_credentials where id=$1`, issued.ID).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded == nil || *recorded != c.issuer.URL {
				t.Fatalf("the credential records the issuer %v, want %s, whose token made it", recorded, c.issuer.URL)
			}
			assertLauncherAuthenticates(t, svc, key, issued.ID)
		})
	}
}

// TestTokenLoginRefusesAnIssuerNameNotInIssuers: a Kubernetes service token whose issuer name
// svc.Enroll.Issuers does not hold (including when Issuers is nil) is refused by TokenLogin with
// an error and writes no launcher credential, rather than storing NULL for
// launcher_credentials.issuer.
func TestTokenLoginRefusesAnIssuerNameNotInIssuers(t *testing.T) {
	first := idtoken.NamedIssuer{Name: "first", URL: "https://first.example"}
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		issuers []idtoken.NamedIssuer
	}{
		{"Issuers omits the token's issuer", []idtoken.NamedIssuer{first}},
		{"Issuers is nil", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := newFixture(t)
			svc.Enroll.Issuers = c.issuers
			svc.Enroll.Pod = fakeTokens{claims: identity.AccountClaims{
				Subject: daemonTokenAccount, IssuedAt: time.Now(), Expiry: time.Now().Add(time.Hour), Issuer: "second",
			}}
			svc.Enroll.ServiceLogins = map[string]enroll.ServiceLogin{
				daemonTokenAccount: {Service: "legion-daemon", Issuers: []string{"second"}},
			}
			account, err := svc.VerifyServiceToken(ctx, "the-daemon's-token")
			if err != nil {
				t.Fatalf("VerifyServiceToken: %v", err)
			}
			key, err := proof.NewKey()
			if err != nil {
				t.Fatal(err)
			}
			compact, err := record.Sign(key, testAudience, []record.AuthorizationDetail{
				{Type: "launcher_credential", Identifier: "legion-daemon", Service: "legion-daemon"},
			}, "", "", nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.TokenLogin(ctx, account, compact); err == nil {
				t.Fatal("TokenLogin = nil error, want a refusal when the token's issuer is not in Issuers")
			}
			var rows int
			if err := svc.Store.Pool.QueryRow(ctx, `select count(*) from launcher_credentials`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows != 0 {
				t.Fatalf("launcher_credentials holds %d rows after the refused TokenLogin, want 0", rows)
			}
		})
	}
}
