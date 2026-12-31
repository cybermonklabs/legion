package enroll

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestScratchALoginThatIsOnlyLockedHoldsUpNoOtherLoginOfItsKey(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	svc := newService(t)
	pool := svc.Store.Pool
	cred := mintApprovedCredential(t, svc, "ada@example.com", nil, "devbox")
	var key string
	if err := pool.QueryRow(ctx, `select key_thumbprint from launcher_credentials where id = $1`, cred.ID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	for _, lock := range []string{`select 1 from launcher_credentials where id = $1 for no key update`, `update launcher_credentials set expires_at = expires_at where id = $1`} {
		held, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := held.Exec(ctx, lock, cred.ID); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := svc.IssueTokenLogin(ctx, TokenLogin{Subject: "system:serviceaccount:example:runner", Service: "example-fleet", Host: "devbox",
				Thumbprint: key, JWK: []byte(`{}`), TokenExpires: time.Now().Add(time.Hour), Expires: time.Now().Add(time.Hour)})
			done <- err
		}()
		select {
		case err := <-done:
			t.Logf("SCRATCH beside %q: answered at once, key held: %t", lock[:6], KeyHeld(err))
		case <-time.After(3 * time.Second):
			t.Logf("SCRATCH beside %q: waits, behind the holder: %d", lock[:6], len(storetest.LockWaitersBehind(t, pool, held.Conn().PgConn().PID())))
		}
		_ = held.Rollback(ctx)
	}
}
