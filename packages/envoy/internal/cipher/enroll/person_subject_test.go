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
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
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

// TestTheEndOfAnAccountAndAnotherEndNeverBlockEachOther holds the last token in the order of the
// signatures until the end of the account and the other end have both locked what they can. The first
// token belongs to the person's second sign-in, or to a machine login that they approved.
func TestTheEndOfAnAccountAndAnotherEndNeverBlockEachOther(t *testing.T) {
	const person = "ada@example.com"
	replaced := store.IssuerSubject{Issuer: raceIssuer, Subject: "109" + person}
	loss := func(ctx context.Context, svc *Service, _ string) error {
		return oauthstore.New(svc.Store.Pool).EndLost(ctx, []wire.AccessLoss{{ID: uuid.NewString(), Person: person, Project: "ACME", RecordedAt: time.Now()}})
	}
	for name, c := range map[string]struct {
		login bool
		other func(ctx context.Context, svc *Service, owner string) error
	}{
		"a loss beside two sign-ins":    {other: loss},
		"a loss beside a machine login": {login: true, other: loss},
		"the retiring of the machine login": {login: true, other: func(ctx context.Context, svc *Service, login string) error {
			return svc.RetireCredential(ctx, login, "broker")
		}},
		"the end of the second sign-in": {other: func(ctx context.Context, svc *Service, signIn string) error {
			_, err := svc.RevokePersonSignIn(ctx, signIn, person, person)
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			svc := newService(t)
			pool := svc.Store.Pool
			for range 2 {
				if _, err := tradeSignIn(ctx, svc, person, replaced); err != nil {
					t.Fatalf("sign %s in: %v", person, err)
				}
			}
			type signIn struct{ ID, Thumbprint string }
			rows, err := pool.Query(ctx, `select id::text, thumbprint from person_signins where person = $1 order by id`, person)
			if err != nil {
				t.Fatal(err)
			}
			signIns, err := pgx.CollectRows(rows, pgx.RowToStructByPos[signIn])
			if err != nil || len(signIns) != 2 {
				t.Fatalf("%s has the sign-ins %v (%v), want 2", person, signIns, err)
			}
			token := func(signature, thumbprint string, login any) {
				t.Helper()
				if _, err := pool.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, credential_id, expires_at)
					values ($1, $1, jsonb_build_object('session', jsonb_build_object('jwk_thumbprint', $2::text, 'extra', jsonb_build_object('person', $3::text, 'projects', 'ACME'))), $4, now() + interval '10 minutes')`,
					signature, thumbprint, person, login); err != nil {
					t.Fatalf("store the token %s: %v", signature, err)
				}
			}
			token("last", signIns[0].Thumbprint, nil)
			owner := signIns[1].ID
			if c.login {
				owner = mintApprovedCredential(t, svc, person, nil, "devbox").ID.String()
				token("first", "thumbprint-of-a-session", owner)
			} else {
				token("first", signIns[1].Thumbprint, nil)
			}

			held, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Rollback(ctx)
			if _, err := held.Exec(ctx, `select 1 from oauth_access_tokens where signature = 'last' for no key update`); err != nil {
				t.Fatalf("hold the last token: %v", err)
			}
			revoked, ended := make(chan error, 1), make(chan error, 1)
			go func() {
				_, err := svc.RevokePersonSubject(ctx, person, raceIssuer, replaced.Subject, "209"+person, 1)
				revoked <- err
			}()
			storetest.AwaitLockWaiters(t, pool, held, 1)
			go func() { ended <- c.other(ctx, svc, owner) }()
			testwait.Until(t, name+" to wait too, or to end", func() (int, bool) {
				waiting := len(storetest.LockWaitersBehind(t, pool, held.Conn().PgConn().PID()))
				return waiting, waiting > 1 || len(ended) > 0
			})
			if err := held.Rollback(ctx); err != nil {
				t.Fatalf("let the last token go: %v", err)
			}
			if err := testwait.Receive(t, "the end of the account", revoked); err != nil {
				t.Errorf("the end of the account: %v", err)
			}
			if err := testwait.Receive(t, name, ended); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			var live int
			if err := pool.QueryRow(ctx, `select count(*) from oauth_access_tokens where active`).Scan(&live); err != nil || live != 0 {
				t.Errorf("%d tokens are live after both (%v), want none", live, err)
			}
		})
	}
}
