package enroll

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestScratchOneSignInAndTheRetiringOfItsLogin(t *testing.T) {
	const person = "ada@example.com"
	ctx := testwait.Context(t)
	svc := newService(t)
	pool := svc.Store.Pool
	thumbprint, err := tradeSignIn(ctx, svc, person, store.IssuerSubject{Issuer: raceIssuer, Subject: "109" + person})
	if err != nil {
		t.Fatal(err)
	}
	var signIn, login string
	if err := pool.QueryRow(ctx, `select (select id::text from person_signins), (select id::text from launcher_credentials)`).Scan(&signIn, &login); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, credential_id, expires_at)
		values ('one', 'one', jsonb_build_object('session', jsonb_build_object('jwk_thumbprint', $1::text, 'extra', jsonb_build_object('person', $2::text))), $3, now() + interval '10 minutes')`, thumbprint, person, login); err != nil {
		t.Fatal(err)
	}
	held, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(ctx)
	if _, err := held.Exec(ctx, `select 1 from oauth_access_tokens for no key update`); err != nil {
		t.Fatal(err)
	}
	revoked, retired := make(chan error, 1), make(chan error, 1)
	go func() { _, err := svc.RevokePersonSignIn(ctx, signIn, person, person); revoked <- err }()
	storetest.AwaitLockWaiters(t, pool, held, 1)
	go func() { retired <- svc.RetireCredential(ctx, login, "broker") }()
	storetest.AwaitLockWaiters(t, pool, held, 2)
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("SCRATCH the end of the sign-in: %v", testwait.Receive(t, "the end of the sign-in", revoked))
	t.Errorf("SCRATCH the retiring of its login: %v", testwait.Receive(t, "the retiring", retired))
}
