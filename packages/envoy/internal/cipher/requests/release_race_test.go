package requests

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAReleaseWhoseGrantEndsDuringItsMintReleasesNothing: checkRelease reads the grant live before
// the release reads or mints anything, and the release writes its grant.used row last, so the
// grant can end in between. A real release of LOGIN_KEY, a google-login secret behind the proxy,
// by the session (Values), which reads the type's metadata, and by the proxy (AirlockValues),
// which mints, runs while that read or that mint ends the grant: the session revokes it
// (RevokeGrant), the enrollment is revoked, an adoption moves the grant to another enrollment,
// the grant expires, or the enrollment's lease lapses, each committed before the read or the
// minter returns. Two more hold a writer open past it, so the release's last check must wait for
// it: a revoke written and not yet committed, and a lock on the grant's row held until the grant
// has expired, which the check must compare with the clock once it holds the row, not with when
// its transaction began. The revoke in flight runs once more on a pool whose transactions begin at
// REPEATABLE READ unless they name a level, where a check that took the pool's default would fail
// its lock with 40001 once the revoke committed. Each answers ErrGrantNotLive with no value and no
// grant.used row, and the adoption alone answers that the grant moved (errGrantMoved).
//
// Control: requests-moved-grant-reads-as-ended.
//
// Control, in the test: with nothing changed during the read or the mint, the same release
// answers its one value and writes its one row.
// If this test fails because it is brittle, delete it.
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
				reached := false
				during := func(ctx context.Context) error {
					reached = true
					switch change {
					case "grant revoke":
						return m.RevokeGrant(ctx, grantID, enr, nil)
					case "enrollment revoke":
						_, err := m.Store.Pool.Exec(ctx, `update enrollments set revoked_at=now() where id=$1`, enr)
						return err
					case "adoption":
						// The enrollment it leaves ends with the move, as a claim's hand-over ends it.
						_, err := m.Store.Pool.Exec(ctx, `with moved as (update grants set enrollment_id=$2 where id=$1)
							update enrollments set revoked_at=now() where id=$3`, grantID, other, enr)
						return err
					case "grant expiry":
						_, err := m.Store.Pool.Exec(ctx, `update grants set expires_at=now()-interval '1 second' where id=$1`, grantID)
						return err
					case "lease expiry":
						_, err := m.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at=now()-interval '1 hour' where id=$1`, enr)
						return err
					case "revoke in flight", "revoke in flight on a repeatable read pool":
						return hold(ctx, `update grants set revoked_at=now(), revoked_by='human:`+fixtureOperator+`' where id=$1`)
					case "expiry while the row is held":
						if _, err := m.Store.Pool.Exec(ctx, `update grants set expires_at=clock_timestamp()+interval '1 second' where id=$1`, grantID); err != nil {
							return err
						}
						return hold(ctx, `select 1 from grants where id=$1 for no key update`)
					}
					return nil
				}
				m.Minters = map[string]TypeMinter{policy.TypeGoogleLogin: {
					Mint: func(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
						if err := during(ctx); err != nil {
							return secrets.Minted{}, err
						}
						return secrets.Minted{Value: "minted-access-token"}, nil
					},
					Metadata: func(ctx context.Context, _ secrets.MintRequest) (secrets.Metadata, error) {
						return secrets.Metadata{}, during(ctx)
					},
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
				if !reached {
					t.Fatalf("the release never reached its metadata read or its mint: %v", got.err)
				}
				rows := len(grantUsedDetails(t, m, grantID))
				if change == "none" {
					if got.err != nil || got.values != 1 || rows != 1 {
						t.Fatalf("the release with nothing changed = %d values, %d grant.used rows, %v; want one value and one row", got.values, rows, got.err)
					}
				} else if !errors.Is(got.err, ErrGrantNotLive) || got.values != 0 || rows != 0 {
					t.Fatalf("the release after %s = %d values, %d grant.used rows, %v; want ErrGrantNotLive and neither a value nor a row", change, got.values, rows, got.err)
				} else if moved := errors.Is(got.err, errGrantMoved); moved != (change == "adoption") {
					t.Fatalf("the release after %s answers %v; want it to say that the grant moved only where it did", change, got.err)
				}
			})
		}
	}
}

// TestAReleaseThatWaitsGivesAnEndedServiceNothing: somebody holds the row of a grant, a release waits for it, and the
// clean-up of an end waits for it too until it gives up. By then the end has cut the enrollment off: the release gives
// nothing out, the enrollment gets no new grant and no airlock password is left, although nobody sends the end again.
// The same holds for an enrollment whose own row a request holds when the end comes, also for a password that is given
// out while the end waits for that row, and where the row stays held for so long that its lease was not cut.
func TestAReleaseThatWaitsGivesAnEndedServiceNothing(t *testing.T) {
	t.Parallel()
	const account = "example-fleet@example-project.iam.gserviceaccount.com"
	for _, row := range []struct {
		name, kind    string
		busy, through bool
	}{
		{name: "a pod", kind: serviceends.KindPod},
		{name: "a busy pod", kind: serviceends.KindPod, busy: true},
		{name: "an account's session", kind: serviceends.KindAccount},
		{name: "a busy session of an account", kind: serviceends.KindAccount, busy: true},
		{name: "a pod that stays busy", kind: serviceends.KindPod, busy: true, through: true},
		{name: "a session of an account that stays busy", kind: serviceends.KindAccount, busy: true, through: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			m, enrolled, key, _ := newFixture(t)
			name, record := "AUTO_TOKEN", account
			if row.kind == serviceends.KindPod {
				name, record = "SERVICE_KEY", "ending-pod"
				enrolled, key = newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, record)
			}
			_, grant := grantOf(t, m, enrolled, key, "before the end", name)
			if row.kind == serviceends.KindAccount {
				if _, err := m.Store.Pool.Exec(ctx, `update launcher_credentials set service = $2, subject = $3, expires_at = now() + interval '59 minutes'
					where id = (select launcher_credential_id from enrollments where id = $1)`, enrolled, fixtureService, google.MachineSubject(google.Identity{Account: account}, "key-of-the-machine")); err != nil {
					t.Fatalf("make the session one of the account's machine: %v", err)
				}
			}
			givePassword := func(password string) {
				if _, err := m.Store.Pool.Exec(ctx, `insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot) values ($3, $3, $1, $2, 'value')`, grant, name, password); err != nil {
					t.Fatalf("give out an airlock password: %v", err)
				}
			}
			givePassword("before the end")
			asker := fixturePrincipal(t, m, enrolled)
			hold := func(row, id string) pgx.Tx {
				conn, err := pgx.ConnectConfig(ctx, m.Store.Pool.Config().ConnConfig)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = conn.Close(context.Background()) })
				holder, err := conn.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := holder.Exec(ctx, row, id); err != nil {
					t.Fatal(err)
				}
				return holder
			}
			letGo := func(holder pgx.Tx) {
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			waitBehind := func(what string, holder pgx.Tx) {
				testwait.Eventually(t, what, func() bool {
					return len(storetest.LockWaitersBehind(t, m.Store.Pool, holder.Conn().PgConn().PID())) > 0
				})
			}
			holder := hold(`select 1 from grants where id = $1 for no key update`, grant)
			type answer struct {
				values int
				err    error
			}
			released := make(chan answer, 1)
			go func() {
				release, err := m.Values(ctx, grant, enrolled, ReleaseCall{})
				released <- answer{len(release.Values), err}
			}()
			waitBehind("the release to wait for its grant's row", holder)

			ender, err := enroll.New(&enroll.Service{Store: m.Store, Subjects: identities(t), Skew: time.Minute}, PendingEnder{})
			if err != nil {
				t.Fatal(err)
			}
			var request pgx.Tx
			if row.busy {
				request = hold(`select 1 from enrollments where id = $1 for share`, enrolled)
			}
			ended := make(chan error, 1)
			go func() {
				_, err := ender.EndService(ctx, serviceends.End{Kind: row.kind, Record: record, Reason: "its token leaked", By: "operator@example.com"})
				ended <- err
			}()
			if row.busy {
				waitBehind("the end to wait for the enrollment's row", request)
				if !row.through {
					givePassword("while the end waits")
					letGo(request)
				}
			}
			if err := testwait.Receive(t, "the end to answer", ended); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the end behind a held grant answered %v; want it to run out of time", err)
			}
			var left int
			var cut bool
			if err := m.Store.Pool.QueryRow(ctx, `select (select count(*) from airlock_placeholders where grant_id = $1), lease_expires_at < now() from enrollments where id = $2`, grant, enrolled).Scan(&left, &cut); err != nil || left != 0 {
				t.Errorf("%d airlock passwords of the ended enrollment are left, %v", left, err)
			}
			if cut == row.through {
				t.Fatalf("the lease of the enrollment was cut: %t", cut)
			}
			letGo(holder)
			if got := testwait.Receive(t, "the release to answer", released); got.values != 0 || !errors.Is(got.err, ErrGrantNotLive) {
				t.Errorf("the release that waited through the end gave %d values, %v; want ErrGrantNotLive", got.values, got.err)
			}
			if request, err := m.CreateFresh(ctx, asker, signRequest(t, m, key, "after the end", name), ""); !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("a request after the end got %+v, %v; want none", request, err)
			}
		})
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
