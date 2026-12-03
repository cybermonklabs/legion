package enroll

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestASignInRevokeWaitingOnATradeEndsTheTokenItCommitted: a trade of a person's sign-in holds the
// sign-in's row from its write of it (store.RecordPersonSignIn) to its commit and mints an approve
// token naming the sign-in's launcher credential, as the exchange writes it; the person's revoke
// (RevokePersonSignIn) waits on the row, the trade commits, and the revoke ends the token and
// counts it once. It holds on the server's default level and on a pool whose transactions default
// to REPEATABLE READ (storetest.RepeatableReadByDefault), since RevokePersonSignIn names READ
// COMMITTED: without the name, the second case's revoke is refused by
// store.RevokePersonSignInTx (store.ErrSignInRevokeNeedsReadCommitted), and without that refusal
// its lock fails with a serialization error once the trade commits.
func TestASignInRevokeWaitingOnATradeEndsTheTokenItCommitted(t *testing.T) {
	for _, repeatableRead := range []bool{false, true} {
		name := "the server's default level"
		if repeatableRead {
			name = "REPEATABLE READ by default"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			svc := newService(t, "pool_max_conns=6")
			const person = "ada@example.com"
			account := store.IssuerSubject{Issuer: raceIssuer, Subject: "109" + person}
			thumbprint, err := tradeSignIn(ctx, svc, person, account)
			if err != nil {
				t.Fatalf("the sign-in's first trade: %v", err)
			}
			signIns, err := svc.Store.PersonSignIns(ctx, person)
			if err != nil || len(signIns) != 1 || signIns[0].Thumbprint != thumbprint {
				t.Fatalf("PersonSignIns(%s) = %+v, %v; want the one sign-in on %s", person, signIns, err, thumbprint)
			}
			signIn := signIns[0].ID
			var credential string
			if err := svc.Store.Pool.QueryRow(ctx, `select id::text from launcher_credentials where key_thumbprint = $1 and revoked_at is null`,
				thumbprint).Scan(&credential); err != nil {
				t.Fatalf("read the sign-in's launcher credential: %v", err)
			}

			// The trade, held open on the server's default pool: its write of the row holds the
			// row's lock until it commits.
			trading, err := svc.Store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the trade: %v", err)
			}
			defer trading.Rollback(ctx)
			if _, err := store.RecordPersonSignIn(ctx, trading, store.SignInTrade{
				Person: person, Thumbprint: thumbprint, MachineAccount: raceMachine, Account: account, EndUnrecorded: true,
			}); err != nil {
				t.Fatalf("the trade's RecordPersonSignIn: %v", err)
			}
			const token = "token-of-the-trade"
			if _, err := trading.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, credential_id, request, expires_at)
				values ($1, $1, $2::uuid, jsonb_build_object('granted_scopes', array['person','approve'], 'session',
				jsonb_build_object('jwk_thumbprint', $3::text, 'extra', jsonb_build_object('person', $4::text, 'credential_id', $2::text))),
				now() + interval '15 minutes')`, token, credential, thumbprint, person); err != nil {
				t.Fatalf("the trade's approve token: %v", err)
			}
			if repeatableRead {
				serverDefault := svc.Store.Pool
				svc.Store.Pool = storetest.RepeatableReadByDefault(t, svc.Store)
				t.Cleanup(func() { svc.Store.Pool = serverDefault })
			}

			type revoke struct {
				ended int
				err   error
			}
			revoked := make(chan revoke, 1)
			go func() {
				ended, err := svc.RevokePersonSignIn(ctx, signIn, person, "human:"+person)
				revoked <- revoke{ended, err}
			}()
			// The revoke waits on the sign-in's row behind the trade, or answers first, in which
			// case it never met the trade and the row proves nothing.
			holder := trading.Conn().PgConn().PID()
			var early *revoke
			testwait.Until(t, fmt.Sprintf("the revoke to wait on a lock behind the trade's backend %d", holder), func() ([]int32, bool) {
				select {
				case r := <-revoked:
					early = &r
					return nil, true
				default:
				}
				waiting := storetest.LockWaitersBehind(t, svc.Store.Pool, holder)
				return waiting, len(waiting) > 0
			})
			if early != nil {
				t.Fatalf("RevokePersonSignIn answered %d token(s) ended, %v, before it waited on the sign-in's row behind the trade", early.ended, early.err)
			}
			if err := trading.Commit(ctx); err != nil {
				t.Fatalf("commit the trade: %v", err)
			}
			got := testwait.Receive(t, "the revoke to commit once the trade has", revoked)
			if got.err != nil {
				t.Fatalf("RevokePersonSignIn, which waited on the trade: %v", got.err)
			}

			var active bool
			var liveSignIns, liveCredentials int
			if err := svc.Store.Pool.QueryRow(ctx, `select
				(select active from oauth_access_tokens where signature = $1),
				(select count(*) from person_signins where person = $2 and revoked_at is null),
				(select count(*) from launcher_credentials where key_thumbprint = $3 and revoked_at is null)`,
				token, person, thumbprint).Scan(&active, &liveSignIns, &liveCredentials); err != nil {
				t.Fatalf("read what the revoke left: %v", err)
			}
			if active || liveSignIns != 0 || liveCredentials != 0 || got.ended != 1 {
				t.Fatalf("after the revoke %s has active=%t, the person holds %d live sign-in(s) and the box key %d live credential(s), and the revoke answered %d token(s) ended; want the token ended and counted once, and nothing live",
					token, active, liveSignIns, liveCredentials, got.ended)
			}
		})
	}
}

// TestARevokeOfAReplacedAccountEndsItsSignInOnARepeatableReadPool: RevokePersonSubject ends each
// sign-in of the replaced account through store.RevokePersonSignInTx, which refuses a transaction
// that does not run at READ COMMITTED (store.ErrSignInRevokeNeedsReadCommitted). It names that
// level, so on a pool whose transactions default to REPEATABLE READ (storetest.RepeatableReadByDefault)
// it still ends the sign-in and the credential it holds. Without the name, the revoke fails with
// that refusal.
func TestARevokeOfAReplacedAccountEndsItsSignInOnARepeatableReadPool(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	const person = "ada@example.com"
	replaced := store.IssuerSubject{Issuer: raceIssuer, Subject: "109" + person}
	thumbprint, err := tradeSignIn(ctx, svc, person, replaced)
	if err != nil {
		t.Fatalf("the replaced account's sign-in trade: %v", err)
	}
	serverDefault := svc.Store.Pool
	svc.Store.Pool = storetest.RepeatableReadByDefault(t, svc.Store)
	t.Cleanup(func() { svc.Store.Pool = serverDefault })

	revoked, err := svc.RevokePersonSubject(ctx, person, raceIssuer, replaced.Subject, "209"+person, 1)
	if err != nil {
		t.Fatalf("RevokePersonSubject on a REPEATABLE READ pool: %v", err)
	}
	var liveSignIns, liveCredentials int
	if err := svc.Store.Pool.QueryRow(ctx, `select
		(select count(*) from person_signins where person = $1 and revoked_at is null),
		(select count(*) from launcher_credentials where key_thumbprint = $2 and revoked_at is null)`,
		person, thumbprint).Scan(&liveSignIns, &liveCredentials); err != nil {
		t.Fatalf("read what the revoke left: %v", err)
	}
	if revoked.SignIns != 1 || liveSignIns != 0 || liveCredentials != 0 {
		t.Fatalf("RevokePersonSubject ended %d sign-in(s), and the replaced account holds %d live sign-in(s) and %d live credential(s); want the one sign-in ended and nothing live",
			revoked.SignIns, liveSignIns, liveCredentials)
	}
}
