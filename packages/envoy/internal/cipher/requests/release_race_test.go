package requests

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAReleaseWhoseGrantEndsDuringItsMintReleasesNothing: checkRelease reads the grant live before
// the release reads or mints anything, and the release writes its grant.used row last, so the
// grant can end in between. A real release of LOGIN_KEY, a google-login secret, by the session
// (Values) and by the proxy (AirlockValues), runs while its minter ends the grant: the session
// revokes it (RevokeGrant), the enrollment is revoked, an adoption moves the grant to another
// enrollment, the grant expires, or the enrollment's lease lapses, each committed before the minter
// returns. Two more hold a writer open past the mint, so the release's last check must wait for
// it: a revoke written and not yet committed, and a lock on the grant's row held until the grant
// has expired, which the check must compare with the clock once it holds the row, not with when
// its transaction began. Each answers ErrGrantNotLive with no value and no grant.used row.
//
// Control, in the test: with nothing changed during the mint, the same release answers its one
// value and writes its one row.
func TestAReleaseWhoseGrantEndsDuringItsMintReleasesNothing(t *testing.T) {
	t.Parallel()
	for _, proxy := range []bool{false, true} {
		path := "session"
		if proxy {
			path = "proxy"
		}
		for _, change := range []string{"none", "grant revoke", "enrollment revoke", "adoption", "grant expiry", "lease expiry", "revoke in flight", "expiry while the row is held"} {
			t.Run(path+"/"+change, func(t *testing.T) {
				t.Parallel()
				m, enr, key, _ := newPlaceholderFixture(t, bound(rule("LOGIN_KEY", "example")))
				retag(t, m, policytest.TypeSecret("LOGIN_KEY", fixtureOperator, policy.TierAgent,
					policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
				_, grantID := grantOf(t, m, enr, key, "read the login", "LOGIN_KEY")
				other, _ := newEnrollment(t, m.Store, "session", "other-"+t.Name(), new(fixtureOperator), nil)
				// held is the writer a change leaves open past the mint, which the test commits once
				// the release waits behind it.
				held := make(chan pgx.Tx, 1)
				hold := func(ctx context.Context, statement string) error {
					tx, err := m.Store.Pool.Begin(ctx)
					if err != nil {
						return err
					}
					t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
					if _, err := tx.Exec(ctx, statement, grantID); err != nil {
						return err
					}
					held <- tx
					return nil
				}
				minted := false
				m.Minters = map[string]Minter{policy.TypeGoogleLogin: func(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
					minted = true
					var err error
					switch change {
					case "grant revoke":
						err = m.RevokeGrant(ctx, grantID, enr)
					case "enrollment revoke":
						_, err = m.Store.Pool.Exec(ctx, `update enrollments set revoked_at=now() where id=$1`, enr)
					case "adoption":
						_, err = m.Store.Pool.Exec(ctx, `update grants set enrollment_id=$2 where id=$1`, grantID, other)
					case "grant expiry":
						_, err = m.Store.Pool.Exec(ctx, `update grants set expires_at=now()-interval '1 second' where id=$1`, grantID)
					case "lease expiry":
						_, err = m.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at=now()-interval '1 hour' where id=$1`, enr)
					case "revoke in flight":
						err = hold(ctx, `update grants set revoked_at=now(), revoked_by='human:`+fixtureOperator+`' where id=$1`)
					case "expiry while the row is held":
						// FOR NO KEY UPDATE, the lock a revoke's own update takes: a key check of
						// the grant passes it, so the release waits at its last check alone.
						if _, err = m.Store.Pool.Exec(ctx, `update grants set expires_at=clock_timestamp()+interval '1 second' where id=$1`, grantID); err == nil {
							err = hold(ctx, `select 1 from grants where id=$1 for no key update`)
						}
					}
					if err != nil {
						return secrets.Minted{}, err
					}
					return secrets.Minted{Value: "minted-access-token"}, nil
				}}
				type answer struct {
					values int
					err    error
				}
				done := make(chan answer, 1)
				go func() {
					if proxy {
						values, _, err := m.AirlockValues(t.Context(), grantID)
						done <- answer{len(values), err}
						return
					}
					release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
					values := len(release.Values)
					if release.Airlock != nil {
						values += len(release.Airlock.Names)
					}
					done <- answer{values, err}
				}()
				var got *answer
				select {
				case tx := <-held:
					// The release answers before it waits only where nothing makes it wait, so the
					// wait is read beside its answer, and the writer commits either way.
					pid := tx.Conn().PgConn().PID()
					waited := testwait.Until(t, "the release to wait behind the open writer, or answer", func() (bool, bool) {
						select {
						case a := <-done:
							got = &a
							return false, true
						default:
						}
						return true, len(storetest.LockWaitersBehind(t, m.Store.Pool, pid)) > 0
					})
					if waited && change == "expiry while the row is held" {
						testwait.Until(t, "the grant to expire while the release waits for its row", func() (struct{}, bool) {
							var past bool
							if err := m.Store.Pool.QueryRow(t.Context(), `select clock_timestamp() > expires_at from grants where id=$1`, grantID).Scan(&past); err != nil {
								t.Fatalf("read the grant's expiry: %v", err)
							}
							return struct{}{}, past
						})
					}
					if err := tx.Commit(t.Context()); err != nil {
						t.Fatalf("commit the open writer: %v", err)
					}
				case a := <-done:
					got = &a
				}
				if got == nil {
					a := <-done
					got = &a
				}
				if !minted {
					t.Fatalf("the release never reached the mint: %v", got.err)
				}
				rows := len(grantUsedDetails(t, m, grantID))
				if change == "none" {
					if got.err != nil || got.values != 1 || rows != 1 {
						t.Fatalf("the release with nothing changed = %d values, %d grant.used rows, %v; want one value and one row", got.values, rows, got.err)
					}
				} else if !errors.Is(got.err, ErrGrantNotLive) || got.values != 0 || rows != 0 {
					t.Fatalf("the release after %s = %d values, %d grant.used rows, %v; want ErrGrantNotLive and neither a value nor a row", change, got.values, rows, got.err)
				}
			})
		}
	}
}
