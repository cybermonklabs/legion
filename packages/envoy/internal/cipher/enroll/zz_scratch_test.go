package enroll

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestScratchAReusedRefreshTokenAndTheEndOfItsLogin(t *testing.T) {
	const person = "ada@example.com"
	replaced := store.IssuerSubject{Issuer: raceIssuer, Subject: "109" + person}
	for name, end := range map[string]func(ctx context.Context, svc *Service, login string) error{
		"the revoke of the login": func(ctx context.Context, svc *Service, login string) error {
			return svc.RevokeCredential(ctx, login, person, "human:"+person)
		},
		"the end of the account": func(ctx context.Context, svc *Service, _ string) error {
			_, err := svc.RevokePersonSubject(ctx, person, raceIssuer, replaced.Subject, "209"+person, 1)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			svc := newService(t)
			pool := svc.Store.Pool
			if _, err := tradeSignIn(ctx, svc, person, replaced); err != nil {
				t.Fatal(err)
			}
			login := mintApprovedCredential(t, svc, person, nil, "devbox").ID.String()
			if _, err := pool.Exec(ctx, `insert into oauth_refresh_tokens (signature, request_id, credential_id, request, expires_at, grace_until)
				values ('used', 'family', $1, '{}', now() + interval '1 hour', now() - interval '1 minute')`, login); err != nil {
				t.Fatal(err)
			}
			reuse, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer reuse.Rollback(ctx)
			if _, err := reuse.Exec(ctx, `delete from oauth_refresh_tokens where signature = 'used'`); err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, 1)
			go func() { ended <- end(ctx, svc, login) }()
			storetest.AwaitLockWaiters(t, pool, reuse, 1)
			reused := svc.RevokeReusedCredential(ctx, reuse, login)
			if reused == nil {
				reused = reuse.Commit(ctx)
			} else {
				_ = reuse.Rollback(ctx)
			}
			t.Logf("SCRATCH %s: the reuse: %v", name, reused)
			t.Errorf("SCRATCH %s: the end: %v", name, testwait.Receive(t, name, ended))
		})
	}
}
