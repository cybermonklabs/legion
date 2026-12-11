package requests

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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
// its transaction began. The revoke in flight runs once more on a pool whose transactions begin at
// REPEATABLE READ unless they name a level, where a check that took the pool's default would fail
// its lock with 40001 once the revoke committed. Each answers ErrGrantNotLive with no value and no
// grant.used row.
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
		for _, change := range []string{"none", "grant revoke", "enrollment revoke", "adoption", "grant expiry", "lease expiry", "revoke in flight", "revoke in flight on a repeatable read pool", "expiry while the row is held"} {
			t.Run(path+"/"+change, func(t *testing.T) {
				t.Parallel()
				m, enr, key, _ := newPlaceholderFixture(t, bound(rule("LOGIN_KEY", "example")))
				retag(t, m, policytest.TypeSecret("LOGIN_KEY", fixtureOperator, policy.TierAgent,
					policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
				_, grantID := grantOf(t, m, enr, key, "read the login", "LOGIN_KEY")
				other, _ := newEnrollment(t, m.Store, "session", "other-"+t.Name(), new(fixtureOperator), nil)
				if change == "revoke in flight on a repeatable read pool" {
					serverDefault := m.Store.Pool
					m.Store.Pool = storetest.RepeatableReadByDefault(t, m.Store)
					t.Cleanup(func() { m.Store.Pool = serverDefault })
				}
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
					case "revoke in flight", "revoke in flight on a repeatable read pool":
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

// TestAReleaseInFlightLeavesItsPodToTakeItsClaimsHandOver: when a pod of a Legion claim ends while
// another pod of the claim is live, the end hands what the ended pod held to the live one (enroll's
// handOver), and passes over a live pod whose row another transaction holds. A release's last check
// (auditGrantUsed) must not be such a holder, or every pod in the middle of a release is passed
// over and the ended pod's grants wait on a dead row for the carry sweep to revoke. Pod B's real
// release of its own grant is held inside that check, behind a writer of B's grant row, while the
// sweep ends pod A of the same claim, whose lease lapsed: the sweep hands A's grant to B, and B's
// release then answers its value.
//
// Control, in the test: with no release in flight, the same sweep hands A's grant to B, so the
// claim is one a hand-over reaches.
func TestAReleaseInFlightLeavesItsPodToTakeItsClaimsHandOver(t *testing.T) {
	t.Parallel()
	for _, inFlight := range []bool{false, true} {
		name := "nothing in flight"
		if inFlight {
			name = "a release in flight on pod B"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			m, b, keyB, _ := newFixture(t)
			_, bGrant := grantOf(t, m, b, keyB, "deploy the worker", "AUTO_TOKEN")
			a, keyA := newEnrollment(t, m.Store, "session", "pod-a-"+t.Name(), new(fixtureOperator), nil)
			_, aGrant := grantOf(t, m, a, keyA, "deploy the worker", "AUTO_TOKEN")
			if _, err := m.Store.Pool.Exec(ctx, `update enrollments set owner='claim:legion-acme-acme-12-planner',
				carry_principal='account:system:serviceaccount:legion:legion-worker', session_id='planner-'||id::text
				where id = any($1::uuid[])`, []string{a, b}); err != nil {
				t.Fatalf("make pods A and B two pods of one claim: %v", err)
			}
			if _, err := m.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at = now() - interval '1 minute' where id=$1`, a); err != nil {
				t.Fatalf("lapse pod A's lease: %v", err)
			}
			type answer struct {
				values int
				err    error
			}
			released := make(chan answer, 1)
			var writer pgx.Tx
			if inFlight {
				var err error
				if writer, err = m.Store.Pool.Begin(ctx); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
				if _, err := writer.Exec(ctx, `select 1 from grants where id=$1 for no key update`, bGrant); err != nil {
					t.Fatalf("hold pod B's grant row as a writer of it does: %v", err)
				}
				go func() {
					release, err := m.Values(ctx, bGrant, b, ReleaseCall{})
					released <- answer{len(release.Values), err}
				}()
				// A release that answers without waiting is a release that took no lock on the row,
				// and this fails at once rather than waiting for a waiter that never comes.
				pid := writer.Conn().PgConn().PID()
				var early answer
				if waiting := testwait.Until(t, "pod B's release to wait behind its grant's writer, or answer", func() (bool, bool) {
					select {
					case early = <-released:
						return false, true
					default:
					}
					return true, len(storetest.LockWaitersBehind(t, m.Store.Pool, pid)) > 0
				}); !waiting {
					t.Fatalf("pod B's release answered %d values, %v while its grant's writer held the row; want it to wait in its last check", early.values, early.err)
				}
			}
			ended, err := enrollments(t, m.Store).EndLapsed(ctx)
			if err != nil || len(ended) != 1 || ended[0].ID != a || ended[0].Dormant || ended[0].HandedTo != b {
				t.Fatalf("EndLapsed = %+v, %v; want pod A %s ended, not dormant, handed to pod B %s", ended, err, a, b)
			}
			var holder string
			if err := m.Store.Pool.QueryRow(ctx, `select enrollment_id::text from grants where id=$1`, aGrant).Scan(&holder); err != nil || holder != b {
				t.Fatalf("pod A's grant %s hangs off %q (%v), want pod B's %s", aGrant, holder, err, b)
			}
			if !inFlight {
				return
			}
			select {
			case got := <-released:
				t.Fatalf("pod B's release answered %d values, %v before its grant's writer let go; want it in flight through the sweep", got.values, got.err)
			default:
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("commit the writer of pod B's grant: %v", err)
			}
			if got := testwait.Receive(t, "pod B's release to answer", released); got.err != nil || got.values != 1 {
				t.Fatalf("pod B's release = %d values, %v; want its one value", got.values, got.err)
			}
		})
	}
}

// TestReleaseAuditsThatEndOneGrantFinishWithNoDeadlock: a release's audit (auditGrantUsed) can end
// its grant in its own transaction, as a per-key grant's chain that failed during the release's
// reads does (chainVerdict), so the lock it takes on the grant's row first must be one the end's
// update waits on no other holder of. Two releases of one per-key grant pass their preflights and
// wait at their mints while the test revokes the key's own decision, then reach their audits
// together behind a writer of the grant's row; once it lets go, both audits must answer, one
// ending the grant (ErrGrantChainInvalid) and the other finding it ended (ErrGrantNotLive). Two
// audits that each held the row for share and then each updated it waited on each other, and
// Postgres aborted one with 40P01, a database error where the release answers GRANT_NOT_LIVE. The
// same audit beside the session's own revoke of the grant, queued behind the same writer, ends
// with both answering and no 40P01.
func TestReleaseAuditsThatEndOneGrantFinishWithNoDeadlock(t *testing.T) {
	t.Parallel()
	for _, beside := range []string{"a second audit", "a revoke"} {
		t.Run(beside, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			m, enr, key, _ := newPlaceholderFixture(t, bound(rule("LOGIN_KEY", "example")))
			retag(t, m, policytest.Proxied(policytest.Judged(policytest.TypeSecret("LOGIN_KEY", fixtureOperator, policy.TierJudge, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)), 900, "ordinary"), "example"))
			m.Judge = func(PendingRequest) {}
			r, grant := scopedGrant(t, m, enr, key, "LOGIN_KEY")
			releases := 2
			if beside == "a revoke" {
				releases = 1
			}
			arrived, proceed := make(chan struct{}, releases), make(chan struct{})
			m.Minters = map[string]Minter{policy.TypeGoogleLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
				arrived <- struct{}{}
				<-proceed
				return secrets.Minted{Value: "minted-access-token"}, nil
			}}
			m.GiveBacks = map[string]GiveBack{policy.TypeGoogleLogin: func(context.Context, string, string, string) {}}
			done := make(chan error, releases)
			for range releases {
				go func() {
					_, err := m.Values(ctx, grant, enr, ReleaseCall{})
					done <- err
				}()
			}
			for range releases {
				testwait.Receive(t, "a release at its mint, past its preflight", arrived)
			}
			s := keyState(t, m, r)
			if _, err := m.Store.Pool.Exec(ctx, `insert into credential_request_events (record_id,event,actor) values ($1,'revoked','human:owner@example.com')`, s.Keys[0].RecordID); err != nil {
				t.Fatal(err)
			}
			writer, err := m.Store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
			if _, err := writer.Exec(ctx, `select 1 from grants where id=$1 for no key update`, grant); err != nil {
				t.Fatalf("hold the grant's row as a writer of it does: %v", err)
			}
			close(proceed)
			storetest.AwaitLockWaiters(t, m.Store.Pool, writer, releases)
			var revoked chan error
			if beside == "a revoke" {
				revoked = make(chan error, 1)
				go func() { revoked <- m.RevokeGrant(ctx, grant, enr) }()
				storetest.AwaitLockWaiters(t, m.Store.Pool, writer, releases+1)
			}
			if err := writer.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			for range releases {
				err := testwait.Receive(t, "a release's answer", done)
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
					t.Fatalf("a release's audit deadlocked beside %s: %v", beside, err)
				}
				if !errors.Is(err, ErrGrantChainInvalid) && !errors.Is(err, ErrGrantNotLive) {
					t.Fatalf("a release whose grant's chain broke during its reads = %v; want ErrGrantChainInvalid or ErrGrantNotLive", err)
				}
			}
			if revoked != nil {
				if err := testwait.Receive(t, "the revoke's answer", revoked); err != nil {
					t.Fatalf("the session's revoke beside the release's audit = %v; want it to succeed", err)
				}
			}
			requireGrantEnded(t, m, grant)
			m.givingBack.Wait()
		})
	}
}
