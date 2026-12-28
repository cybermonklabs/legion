package enroll

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

const (
	raceIssuer  = "https://accounts.google.com"
	raceMachine = "example-fleet@example-project.iam.gserviceaccount.com"
)

func tradeSignIn(ctx context.Context, svc *Service, person string, account store.IssuerSubject) (string, error) {
	key, err := proof.NewKey()
	if err != nil {
		return "", err
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return "", err
	}
	jwk, err := (jose.JSONWebKey{Key: &key.PublicKey}).MarshalJSON()
	if err != nil {
		return "", err
	}
	tx, err := svc.Store.Pool.Begin(ctx)
	if err != nil {
		return thumbprint, err
	}
	defer tx.Rollback(ctx)
	if _, err := svc.RecordPersonSignIn(ctx, tx, store.SignInTrade{
		Person: person, Thumbprint: thumbprint, MachineAccount: raceMachine, Account: account, EndUnrecorded: true,
	}, google.PersonSubject(person, raceMachine, thumbprint)); err != nil {
		return thumbprint, err
	}
	if _, err := svc.IssueTokenLoginTx(ctx, tx, TokenLogin{
		Subject: google.PersonSubject(person, raceMachine, thumbprint), Service: "example-fleet",
		Host: "example-project/example-zone-a/example-vm-7", Operator: person,
		TokenExpires: time.Now().Add(time.Hour), Thumbprint: thumbprint, JWK: jwk, Expires: time.Now().Add(time.Hour),
	}); err != nil {
		return thumbprint, err
	}
	return thumbprint, tx.Commit(ctx)
}

// If this test fails because it is brittle, delete it.
func TestARevokeAndATradeOfTheReplacedAccountNeverLeaveItALiveSignIn(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	const rounds = 200
	var tradedFirst, refused int
	for i := range rounds {
		person := fmt.Sprintf("race-%d@example.com", i)
		replaced := store.IssuerSubject{Issuer: raceIssuer, Subject: "109" + person}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var thumbprint string
		var tradeErr, revokeErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			thumbprint, tradeErr = tradeSignIn(ctx, svc, person, replaced)
		}()
		go func() {
			defer wg.Done()
			<-start
			_, revokeErr = svc.RevokePersonSubject(ctx, person, raceIssuer, replaced.Subject, "209"+person, 1)
		}()
		close(start)
		wg.Wait()
		if revokeErr != nil {
			t.Fatalf("round %d: the revoke: %v", i, revokeErr)
		}
		switch {
		case tradeErr == nil:
			tradedFirst++
		case errors.Is(tradeErr, store.ErrSubjectReplaced):
			refused++
		default:
			t.Fatalf("round %d: the trade: %v", i, tradeErr)
		}
		var signIns, credentials int
		if err := svc.Store.Pool.QueryRow(ctx, `select
			(select count(*) from person_signins where person = $1 and revoked_at is null),
			(select count(*) from launcher_credentials where key_thumbprint = $2 and revoked_at is null)`,
			person, thumbprint).Scan(&signIns, &credentials); err != nil {
			t.Fatalf("round %d: read what is live: %v", i, err)
		}
		if signIns != 0 || credentials != 0 {
			t.Fatalf("round %d: after the revoke and the trade (trade error %v) the replaced account holds %d live sign-in(s) and %d live credential(s), want none",
				i, tradeErr, signIns, credentials)
		}
	}
	t.Logf("%d rounds: the trade committed first in %d and was refused in %d", rounds, tradedFirst, refused)
}

// If this test fails because it is brittle, delete it.
func TestARevokeAndAPageSignInOfTheReplacedAccountNeverLeaveItALiveSession(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	const rounds = 200
	var signedInFirst, refused int
	for i := range rounds {
		person := fmt.Sprintf("page-race-%d@example.com", i)
		replaced := store.IssuerSubject{Issuer: raceIssuer, Subject: "109" + person}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var signInErr, revokeErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			signInErr = svc.Store.CreateBrowserSession(ctx, store.BrowserSignIn{
				Hash: sha256.Sum256([]byte(person)), Login: person, Account: replaced, Expires: time.Now().Add(time.Hour),
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, revokeErr = svc.RevokePersonSubject(ctx, person, raceIssuer, replaced.Subject, "209"+person, 1)
		}()
		close(start)
		wg.Wait()
		if revokeErr != nil {
			t.Fatalf("round %d: the revoke: %v", i, revokeErr)
		}
		switch {
		case signInErr == nil:
			signedInFirst++
		case errors.Is(signInErr, store.ErrSubjectReplaced):
			refused++
		default:
			t.Fatalf("round %d: the sign-in: %v", i, signInErr)
		}
		var sessions int
		if err := svc.Store.Pool.QueryRow(ctx, `select count(*) from browser_sessions where login = $1`, person).Scan(&sessions); err != nil {
			t.Fatalf("round %d: read what is live: %v", i, err)
		}
		if sessions != 0 {
			t.Fatalf("round %d: after the revoke and the page sign-in (sign-in error %v) the replaced account holds %d approval-page session(s), want none",
				i, signInErr, sessions)
		}
	}
	t.Logf("%d rounds: the sign-in committed first in %d and was refused in %d", rounds, signedInFirst, refused)
}

func TestALateRevokeBelowTheAppliedGenerationChangesNothing(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	const person = "late@example.com"
	a := store.IssuerSubject{Issuer: raceIssuer, Subject: "109" + person}
	b := store.IssuerSubject{Issuer: raceIssuer, Subject: "209" + person}
	revoke := func(person string, replaced, holder store.IssuerSubject, generation int64) SubjectRevoked {
		t.Helper()
		revoked, err := svc.RevokePersonSubject(ctx, person, raceIssuer, replaced.Subject, holder.Subject, generation)
		if err != nil {
			t.Fatalf("the revoke of %s, holder %s, at %s: %v", replaced.Subject, holder.Subject, person, err)
		}
		return revoked
	}
	if revoked := revoke(person, a, b, 1); revoked.SupersededBy != nil {
		t.Fatalf("B's replacement of A at generation 1 answered superseded by %d, want it applied", *revoked.SupersededBy)
	}
	if revoked := revoke(person, b, a, 2); revoked.SupersededBy != nil {
		t.Fatalf("A's taking the address back at generation 2 answered superseded by %d, want it applied", *revoked.SupersededBy)
	}
	if _, err := tradeSignIn(ctx, svc, person, a); err != nil {
		t.Fatalf("A's trade once it took the address back: %v", err)
	}

	late := revoke(person, a, b, 1)
	if late.SupersededBy == nil || *late.SupersededBy != 2 || late.SignIns != 0 || late.MachineLogins != 0 || late.Tokens != 0 || late.ApprovalSessions != 0 {
		var by any = "nothing"
		if late.SupersededBy != nil {
			by = *late.SupersededBy
		}
		t.Errorf("the late revoke of A at generation 1 ended %d sign-in(s), %d machine login(s), %d token(s) and %d approval session(s), superseded by %v; want superseded by 2 with nothing ended",
			late.SignIns, late.MachineLogins, late.Tokens, late.ApprovalSessions, by)
	}
	if _, err := tradeSignIn(ctx, svc, person, a); err != nil {
		t.Errorf("after the late revoke, A's trade = %v, want it recorded: A holds the address", err)
	}
	if _, err := tradeSignIn(ctx, svc, person, b); !errors.Is(err, store.ErrSubjectReplaced) {
		t.Errorf("after the late revoke, B's trade = %v, want %v: A took the address from B", err, store.ErrSubjectReplaced)
	}
	var live int
	if err := svc.Store.Pool.QueryRow(ctx, `select count(*) from person_signins where person = $1 and subject = $2 and revoked_at is null`,
		person, a.Subject).Scan(&live); err != nil || live != 2 {
		t.Errorf("after the late revoke, A holds %d live sign-in(s), %v; want its 2, none ended", live, err)
	}
}
