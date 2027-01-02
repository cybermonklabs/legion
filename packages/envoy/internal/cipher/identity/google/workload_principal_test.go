package google

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/rolefront"
)

const workloadAccount = "wp-example-worker@example-project.iam.gserviceaccount.com"

func workloadFront(t *testing.T) rolefront.Front {
	t.Helper()
	front, err := rolefront.Enforce("access-broker-{role}@example.com", "wp-")
	if err != nil {
		t.Fatalf("rolefront.Enforce: %v", err)
	}
	return front
}

func TestUnderAnEnforcingFrontAWorkloadPrincipalsGoogleCallerTokenIsRefused(t *testing.T) {
	t.Parallel()
	verifier, issuer, key := newGoogleVerifier(t)
	token := func(account string) string {
		claims := googleTokenClaims(issuer, googleTokenAudience)
		claims["sub"], claims["email"] = "1"+account, account
		return issuer.Mint(t, key, claims)
	}
	enforcing := callerVerifier{issuer: issuer.URL(), tokens: verifier, front: workloadFront(t)}
	_, err := enforcing.VerifyCaller(context.Background(), token(workloadAccount))
	var none *identity.NoAccountError
	if !errors.As(err, &none) || none.Reason != workloadPrincipalReason || none.Brief != workloadPrincipalCaller {
		t.Errorf("VerifyCaller(a workload principal's Google identity token, under enforce) = %v, want the workload principal's NoAccountError", err)
	}
	if got, err := enforcing.VerifyCaller(context.Background(), token(strings.ToUpper(workloadAccount[:1])+workloadAccount[1:])); !errors.As(err, &none) {
		t.Errorf("VerifyCaller(a workload principal's token in another case) = %+v, %v; want it refused", got, err)
	}
	if got, err := enforcing.VerifyCaller(context.Background(), token(googleTokenAccount)); err != nil || got.Account.Address != googleTokenAccount {
		t.Errorf("VerifyCaller(another service account's token, under enforce) = %+v, %v; want the caller", got, err)
	}
	off := callerVerifier{issuer: issuer.URL(), tokens: verifier}
	if got, err := off.VerifyCaller(context.Background(), token(workloadAccount)); err != nil || got.Account.Address != workloadAccount {
		t.Errorf("VerifyCaller(a workload principal's token, front off) = %+v, %v; want the caller", got, err)
	}
}

func TestUnderAnEnforcingFrontAWorkloadPrincipalsGoogleTokenTradesNothing(t *testing.T) {
	t.Parallel()
	entries := []GoogleEntry{
		{Account: workloadAccount, Service: "example-worker"},
		{Account: googleTokenAccount, Service: "example-fleet"},
	}
	machineToken := func(account string) map[string]any {
		return map[string]any{"sub": "1" + account, "email": account, "email_verified": true}
	}
	person := map[string]any{"sub": "109ada", "email": "ada@example.com", "email_verified": true, "hd": "example.com"}
	enforcing, err := New(Config{Machines: entries, SignInDomain: "example.com", RoleFront: workloadFront(t)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, c := range []struct {
		name  string
		trade identity.Trade
	}{
		{name: "a workload principal's machine token", trade: identity.Trade{TokenType: SubjectTokenType, Subject: machineToken(workloadAccount), Session: "example-worker-1"}},
		{name: "a person's sign-in on a workload principal's machine token", trade: identity.Trade{TokenType: PersonTokenType, Subject: person, Actor: machineToken(workloadAccount), Session: "ada-1"}},
	} {
		if got, err := enforcing.Decide(c.trade); !errors.Is(err, identity.ErrWorkloadPrincipal) {
			t.Errorf("%s, under enforce: Decide = %+v, %v; want %v", c.name, got, err, identity.ErrWorkloadPrincipal)
		}
	}
	if got, err := enforcing.Decide(identity.Trade{TokenType: SubjectTokenType, Subject: machineToken(googleTokenAccount), Session: "example-fleet-1"}); err != nil || got.Fleet != "example-fleet" {
		t.Errorf("another machine's token, under enforce: Decide = %+v, %v; want its service", got, err)
	}
	off, err := New(Config{Machines: entries, SignInDomain: "example.com"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got, err := off.Decide(identity.Trade{TokenType: SubjectTokenType, Subject: machineToken(workloadAccount), Session: "example-worker-1"}); err != nil || got.Fleet != "example-worker" {
		t.Errorf("a workload principal's machine token, front off: Decide = %+v, %v; want its service", got, err)
	}
	if _, err := off.Decide(identity.Trade{TokenType: SubjectTokenType, Subject: machineToken("wp-unlisted@example-project.iam.gserviceaccount.com")}); !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("an unlisted workload principal, front off: Decide = %v, want %v", err, exchange.ErrNoEntry)
	}
}

func TestUnderAnEnforcingFrontAGoogleTokenWithNoSubjectNamesNoCaller(t *testing.T) {
	t.Parallel()
	verifier, issuer, key := newGoogleVerifier(t)
	claims := googleTokenClaims(issuer, googleTokenAudience)
	claims["email"] = googleTokenAccount
	delete(claims, "sub")
	nameless := issuer.Mint(t, key, claims)
	enforcing := callerVerifier{issuer: issuer.URL(), tokens: verifier, front: workloadFront(t)}
	_, err := enforcing.VerifyCaller(context.Background(), nameless)
	var none *identity.NoAccountError
	if !errors.As(err, &none) || none.Reason != noSubjectReason || none.Brief != noSubjectCaller {
		t.Errorf("VerifyCaller(a Google identity token with a verified email and no sub, under enforce) = %v, want the no-subject NoAccountError", err)
	}
	off := callerVerifier{issuer: issuer.URL(), tokens: verifier}
	if got, err := off.VerifyCaller(context.Background(), nameless); err != nil || got.Account.Address != googleTokenAccount {
		t.Errorf("VerifyCaller(a Google identity token with no sub, front off) = %+v, %v; want the caller as today", got, err)
	}

	entries := []GoogleEntry{{Account: googleTokenAccount, Service: "example-fleet"}}
	machine := map[string]any{"email": googleTokenAccount, "email_verified": true}
	person := map[string]any{"sub": "109ada", "email": "ada@example.com", "email_verified": true, "hd": "example.com"}
	enforced, err := New(Config{Machines: entries, SignInDomain: "example.com", RoleFront: workloadFront(t)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, c := range []struct {
		name  string
		trade identity.Trade
	}{
		{name: "a machine token with no sub", trade: identity.Trade{TokenType: SubjectTokenType, Subject: machine, Session: "example-fleet-1"}},
		{name: "a person's sign-in on a machine token with no sub", trade: identity.Trade{TokenType: PersonTokenType, Subject: person, Actor: machine, Session: "ada-1"}},
	} {
		if got, err := enforced.Decide(c.trade); !errors.Is(err, identity.ErrNoSubject) {
			t.Errorf("%s, under enforce: Decide = %+v, %v; want %v", c.name, got, err, identity.ErrNoSubject)
		}
	}
	offProvider, err := New(Config{Machines: entries, SignInDomain: "example.com"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got, err := offProvider.Decide(identity.Trade{TokenType: SubjectTokenType, Subject: machine, Session: "example-fleet-1"}); err != nil || got.Fleet != "example-fleet" {
		t.Errorf("a machine token with no sub, front off: Decide = %+v, %v; want its service as today", got, err)
	}
}
