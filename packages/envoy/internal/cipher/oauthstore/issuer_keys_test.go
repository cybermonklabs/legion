package oauthstore_test

//ci:reads packages/envoy/internal/cipher/store/migrations/0058_oauth_issuer_keys.up.sql TestIssuerKeysMigrationKeepsExistingCredentials reads it through os.ReadFile and applies it to a database put back to the schema before it

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/compose"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	brokerstore "github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stagedIssuer adds a key to s's ring and answers its id, once it has checked that the key is
// staged with 32 bytes, eligible no sooner than 2 minutes after it was added, and refused by
// activation until then. It then makes the key eligible at once, which stands in for those 2
// minutes.
func stagedIssuer(t *testing.T, s *oauthstore.Store, pool *pgxpool.Pool) string {
	t.Helper()
	id, err := s.AddIssuerKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var staged bool
	if err := pool.QueryRow(t.Context(), `select octet_length(secret) = 32 and state = 'staged'
		and eligible_at >= created_at + interval '2 minutes' from oauth_issuer_keys where id = $1`, id).Scan(&staged); err != nil || !staged {
		t.Fatalf("the added key is staged, holds 32 bytes and is eligible 2 minutes after it was added = %t, %v; want true", staged, err)
	}
	if err := s.ActivateIssuerKey(t.Context(), id); err == nil {
		t.Fatal("ActivateIssuerKey activated a key before it was eligible")
	}
	if _, err := pool.Exec(t.Context(), `update oauth_issuer_keys set eligible_at = clock_timestamp() where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

// deviceRequest is a pending device code of the machine-login client stored under signature,
// its user code under signature+"-user", expiring at until.
func deviceRequest(t *testing.T, s *oauthstore.Store, signature string, until time.Time) *oauth2.DeviceAuthorizeRequest {
	t.Helper()
	client, err := s.GetClient(t.Context(), oauthwire.ClientID)
	if err != nil {
		t.Fatal(err)
	}
	request := oauth2.NewDeviceAuthorizeRequest()
	request.Client = client
	request.SetUserCodeSignature(signature + "-user")
	request.SetDeviceCodeSignature(signature)
	session := &oauth2.DefaultSession{Extra: map[string]any{"opaque_claim": "unchanged"}}
	session.SetExpiresAt(oauth2.DeviceCode, until)
	session.SetExpiresAt(oauth2.UserCode, until)
	request.SetSession(session)
	return request
}

// credentialWriter is one of the store's credential writers and the table it writes.
type credentialWriter struct {
	name  string
	table string
	write func(ctx context.Context, signature string) error
}

// issuerWriters are the store's four credential writers: a device code, an ordinary access token,
// a narrowed access token and a refresh token, each written under the signature it is handed.
func issuerWriters(t *testing.T, s *oauthstore.Store) []credentialWriter {
	t.Helper()
	return []credentialWriter{
		{"device", "oauth_device_codes", func(ctx context.Context, signature string) error {
			return s.CreateDeviceCodeSession(ctx, signature, deviceRequest(t, s, signature, time.Now().Add(time.Hour)))
		}},
		{"ordinary", "oauth_access_tokens", func(ctx context.Context, signature string) error {
			return s.CreateAccessTokenSession(ctx, signature, exchangeRequest(t, s, signature))
		}},
		{"narrowed", "oauth_narrowed_access_tokens", func(ctx context.Context, signature string) error {
			request := exchangeRequest(t, s, signature)
			request.SetRequestedScopes(oauth2.Arguments{oauthwire.ScopeRead})
			request.GrantScope(oauthwire.ScopeRead)
			return s.CreateAccessTokenSession(ctx, signature, request)
		}},
		{"refresh", "oauth_refresh_tokens", func(ctx context.Context, signature string) error {
			request := exchangeRequest(t, s, signature)
			request.GetSession().SetExpiresAt(oauth2.RefreshToken, time.Now().Add(time.Hour))
			return s.CreateRefreshTokenSession(ctx, signature, "", request)
		}},
	}
}

// issuerWriter is the writer of issuerWriters named name.
func issuerWriter(t *testing.T, s *oauthstore.Store, name string) credentialWriter {
	t.Helper()
	for _, writer := range issuerWriters(t, s) {
		if writer.name == name {
			return writer
		}
	}
	t.Fatalf("no credential writer is named %q", name)
	return credentialWriter{}
}

// countRows is how many rows table holds.
func countRows(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), "select count(*) from "+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// storedExpiry is the expiry the device code row under signature holds.
func storedExpiry(t *testing.T, pool *pgxpool.Pool, signature string) time.Time {
	t.Helper()
	var at time.Time
	if err := pool.QueryRow(t.Context(), `select expires_at from oauth_device_codes where signature = $1`, signature).Scan(&at); err != nil {
		t.Fatalf("read the device code's expiry: %v", err)
	}
	return at
}

// initialKey is the state and verify_until of the ring's key "initial".
func initialKey(t *testing.T, pool *pgxpool.Pool) (string, pgtype.Timestamptz) {
	t.Helper()
	var state string
	var until pgtype.Timestamptz
	if err := pool.QueryRow(t.Context(), `select state, verify_until from oauth_issuer_keys where id = 'initial'`).Scan(&state, &until); err != nil {
		t.Fatalf("read the initial key: %v", err)
	}
	return state, until
}

// TestEveryIssuerCredentialStoreHonorsTheGenerationFence: each of the store's four credential
// writers, and an extension of a device code's expiry, checks the signer its context pinned
// against the committed generation, inside its own transaction. A write whose context pinned no
// ring is refused ErrIssuerNotPinned: it is not labelled with whatever signer is committed when it
// inserts. A write pinned before an activation is refused a stale *IssuerGenerationError and
// leaves no row. A write pinned after it stores its row under the new key's id. An extension of a
// code the replaced key signed is refused under either pin, and a decision that keeps the code's
// expiry is not fenced at all. Control: without fenceIssuer's comparison, each stale write below
// commits its row. The provider's entries, the direct mint of a grant's token among them, are
// inventoried by oauth.TestEveryIssuerCredentialStoreHonorsTheGenerationFence.
func TestEveryIssuerCredentialStoreHonorsTheGenerationFence(t *testing.T) {
	for _, name := range []string{"device", "ordinary", "narrowed", "refresh"} {
		t.Run(name, func(t *testing.T) {
			s, pool := newStore(t)
			old := pinIssuer(t, s, t.Context())
			writer := issuerWriter(t, s, name)
			if err := writer.write(t.Context(), "unpinned"); !errors.Is(err, oauthstore.ErrIssuerNotPinned) {
				t.Fatalf("a %s write with no pinned ring = %v, want ErrIssuerNotPinned", name, err)
			}
			id := stagedIssuer(t, s, pool)
			if err := s.ActivateIssuerKey(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			var stale *oauthstore.IssuerGenerationError
			if err := writer.write(old, "stale"); !errors.As(err, &stale) || !stale.Stale {
				t.Fatalf("a %s write pinned before the activation = %v, want a stale *IssuerGenerationError", name, err)
			}
			if n := countRows(t, pool, writer.table); n != 0 {
				t.Fatalf("%s holds %d rows after the refused writes, want none", writer.table, n)
			}
			if err := writer.write(pinIssuer(t, s, t.Context()), "current"); err != nil {
				t.Fatalf("a %s write pinned after the activation: %v", name, err)
			}
			var signer string
			if err := pool.QueryRow(t.Context(), "select signer_key_id from "+writer.table+" where signature = 'current'").Scan(&signer); err != nil || signer != id {
				t.Fatalf("the %s row's signer = %q, %v; want the activated key %s", name, signer, err, id)
			}
		})
	}
	t.Run("device expiry extension", func(t *testing.T) {
		s, pool := newStore(t)
		old := pinIssuer(t, s, t.Context())
		request := deviceRequest(t, s, "device", time.Now().Add(time.Minute))
		if err := s.CreateDeviceCodeSession(old, "device", request); err != nil {
			t.Fatal(err)
		}
		original := storedExpiry(t, pool, "device")
		if err := s.ActivateIssuerKey(t.Context(), stagedIssuer(t, s, pool)); err != nil {
			t.Fatal(err)
		}
		request.GetSession().SetExpiresAt(oauth2.DeviceCode, original.Add(time.Hour))
		var stale *oauthstore.IssuerGenerationError
		if err := s.UpdateDeviceCodeSession(old, "device", request); !errors.As(err, &stale) {
			t.Fatalf("an extension pinned before the activation = %v, want *IssuerGenerationError", err)
		}
		if err := s.UpdateDeviceCodeSession(pinIssuer(t, s, t.Context()), "device", request); !errors.As(err, &stale) {
			t.Fatalf("an extension of a code the replaced key signed, pinned after the activation = %v, want *IssuerGenerationError", err)
		}
		if after := storedExpiry(t, pool, "device"); !after.Equal(original) {
			t.Fatalf("the code's expiry moved from %s to %s", original, after)
		}
		request.GetSession().SetExpiresAt(oauth2.DeviceCode, original)
		request.SetStatus(oauth2.DeviceAuthorizeStatusApproved)
		if err := s.UpdateDeviceCodeSession(t.Context(), "device", request); err != nil {
			t.Fatalf("an approval that keeps the code's expiry, after the activation and with no ring pinned: %v", err)
		}
		var signer string
		if err := pool.QueryRow(t.Context(), `select signer_key_id from oauth_device_codes where signature = 'device'`).Scan(&signer); err != nil || signer != "initial" {
			t.Fatalf("the approved code's signer = %q, %v; want the key that signed it, initial", signer, err)
		}
	})
}

// TestActivationWaitsForTheLastOldIssuance: an issuance under the old signer holds the fence, its
// shared lock, in a transaction it has not committed. Activation waits behind it, and only once
// that issuance commits does activation read the old key's usage, in a statement of its own, so
// the old key keeps verifying until that last credential's expiry, seven hours away. Activation
// runs on a pool whose transactions default to REPEATABLE READ: it names READ COMMITTED, and
// without the name its usage statement would read the snapshot its first statement took before
// the wait. Control: a usage read taken before the lock, or in the lock's own statement, finds no
// seven-hour token, and verify_until is then not that token's expiry.
func TestActivationWaitsForTheLastOldIssuance(t *testing.T) {
	s, pool := newStore(t)
	old := pinIssuer(t, s, t.Context())
	id := stagedIssuer(t, s, pool)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	request := exchangeRequest(t, s, "last-old")
	until := time.Now().Add(7 * time.Hour).UTC().Truncate(time.Second)
	request.GetSession().SetExpiresAt(oauth2.AccessToken, until)
	if err := s.CreateAccessTokenSession(oauthstore.WithTx(old, tx), "last-old", request); err != nil {
		t.Fatal(err)
	}
	activation := oauthstore.New(storetest.RepeatableReadByDefault(t, &brokerstore.Store{Pool: pool}))
	activated := make(chan error, 1)
	go func() { activated <- activation.ActivateIssuerKey(t.Context(), id) }()
	storetest.AwaitLockWaiters(t, pool, tx, 1)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the activation that waited behind the old issuance", activated); err != nil {
		t.Fatalf("ActivateIssuerKey: %v", err)
	}
	state, retained := initialKey(t, pool)
	if state != "verifying" || !retained.Valid || !retained.Time.Equal(until) {
		t.Fatalf("the replaced key is %s until %v, want verifying until the last old issuance's expiry %s", state, retained.Time, until)
	}
}

// TestADelayedOldSignerCommitsNothing: activation commits first, and a writer whose transaction
// read the generation before it, at REPEATABLE READ, then writes under the old pin. Its fence's
// read fails to serialize (SQLSTATE 40001), which each of the four store writers answers as a
// retryable *IssuerGenerationError, distinct from a stale pin, and no credential is committed. The
// store joined the caller's transaction rather than ending it, so the caller still owns it and
// rolls it back. A refresh's own earlier write in its transaction, the launcher credential's
// extension that machine.Service.Refreshed makes, is rolled back with the refused rotation. That
// no request retries its spent DPoP proof is the provider's (oauth.TestEveryIssuerCredentialStoreHonorsTheGenerationFence).
func TestADelayedOldSignerCommitsNothing(t *testing.T) {
	for _, name := range []string{"device", "ordinary", "narrowed", "refresh"} {
		t.Run(name, func(t *testing.T) {
			s, pool := newStore(t)
			old := pinIssuer(t, s, t.Context())
			id := stagedIssuer(t, s, pool)
			tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			var before int64
			if err := tx.QueryRow(t.Context(), `select generation from oauth_issuer_generation`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if err := s.ActivateIssuerKey(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			err = issuerWriter(t, s, name).write(oauthstore.WithTx(old, tx), "serialized")
			var refused *oauthstore.IssuerGenerationError
			if !errors.As(err, &refused) || refused.Stale {
				t.Fatalf("a %s write in a transaction older than the activation = %v, want a serialization *IssuerGenerationError", name, err)
			}
			var pgerr interface{ SQLState() string }
			if !errors.As(err, &pgerr) || pgerr.SQLState() != "40001" {
				t.Fatalf("the refusal %v carries no serialization failure", err)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatalf("the caller's rollback of its own transaction: %v", err)
			}
			if n := countRows(t, pool, issuerWriter(t, s, name).table); n != 0 {
				t.Fatalf("the refused %s write left %d rows", name, n)
			}
		})
	}
	t.Run("a refresh's earlier write", func(t *testing.T) {
		s, pool := newStore(t)
		old := pinIssuer(t, s, t.Context())
		credential := newCredential(t, pool)
		if err := s.CreateRefreshTokenSession(old, "presented", "", tokenRequest(t, s, "family", credential)); err != nil {
			t.Fatal(err)
		}
		var lapses time.Time
		if err := pool.QueryRow(t.Context(), `select expires_at from launcher_credentials where id = $1`, credential).Scan(&lapses); err != nil {
			t.Fatal(err)
		}
		if err := s.ActivateIssuerKey(t.Context(), stagedIssuer(t, s, pool)); err != nil {
			t.Fatal(err)
		}
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if _, err := tx.Exec(t.Context(), `update launcher_credentials set expires_at = now() + interval '60 days' where id = $1`, credential); err != nil {
			t.Fatal(err)
		}
		var stale *oauthstore.IssuerGenerationError
		if err := s.RotateRefreshToken(oauthstore.WithTx(old, tx), "family", "presented"); !errors.As(err, &stale) {
			t.Fatalf("a rotation pinned before the activation = %v, want *IssuerGenerationError", err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatalf("the caller's rollback of its own transaction: %v", err)
		}
		var after time.Time
		var active, rotated bool
		if err := pool.QueryRow(t.Context(), `select c.expires_at, r.active, r.grace_until is not null
			from launcher_credentials c, oauth_refresh_tokens r where c.id = $1 and r.signature = 'presented'`, credential).Scan(&after, &active, &rotated); err != nil {
			t.Fatal(err)
		}
		if !after.Equal(lapses) || !active || rotated {
			t.Fatalf("after the refused refresh the credential lapses at %s (was %s) and the presented token is active %t, rotated %t; want both as they were", after, lapses, active, rotated)
		}
	})
}

// TestRetirementUsesActualOutstandingExpiries: a replaced key keeps verifying until the latest
// end among the credentials it signed that can still be presented, read from each credential's
// own row: an ordinary or narrowed access token, a refresh token, a pending device code and an
// approved one not yet redeemed, each issued for nine hours, which is longer than any lifetime the
// broker is configured with now, as a credential issued before a configuration decrease is. A
// narrowed or refresh token whose launcher credential has expired, but is not revoked, still
// counts until its own expiry, since a renewal can move the credential's expiry later. A rotated
// refresh token counts until its grace ends and not after, though its family lives on under the
// new key. A failed read of the usage authorizes neither the activation nor a retirement. A
// revoke of the launcher credential ends its refresh, access and narrowed tokens' counts at once,
// even a refresh token that never expires, and the key retires, its secret and the singleton it
// was copied from deleted. Control: counting refresh rows alone retires the key under each access
// token and device code here; ending a count at the credential's expiry retires it under each
// lapsed credential's token; and counting a refresh row's whole family keeps it past the grace.
func TestRetirementUsesActualOutstandingExpiries(t *testing.T) {
	for _, c := range []struct {
		kind   string
		lapsed bool
	}{
		{"ordinary", false},
		{"narrowed", false},
		{"narrowed", true},
		{"refresh", false},
		{"refresh", true},
		{"pending device", false},
		{"approved device", false},
	} {
		name := c.kind
		if c.lapsed {
			name += " whose launcher credential lapsed"
		}
		t.Run(name, func(t *testing.T) {
			s, pool := newStore(t)
			ctx := pinIssuer(t, s, t.Context())
			credential := newCredential(t, pool)
			until := time.Now().Add(9 * time.Hour).UTC().Truncate(time.Second)
			var err error
			switch c.kind {
			case "pending device", "approved device":
				r := deviceRequest(t, s, "long", until)
				if c.kind == "approved device" {
					r.SetStatus(oauth2.DeviceAuthorizeStatusApproved)
				}
				err = s.CreateDeviceCodeSession(ctx, "long", r)
			default:
				r := exchangeRequest(t, s, "long")
				if c.lapsed {
					r.Session.(*oauthstore.ExchangeSession).Extra[oauthwire.ExtraCredentialID] = credential
				}
				r.GetSession().SetExpiresAt(oauth2.AccessToken, until)
				r.GetSession().SetExpiresAt(oauth2.RefreshToken, until)
				switch c.kind {
				case "refresh":
					err = s.CreateRefreshTokenSession(ctx, "long", "", r)
				case "narrowed":
					r.SetRequestedScopes(oauth2.Arguments{oauthwire.ScopeRead})
					r.GrantScope(oauthwire.ScopeRead)
					err = s.CreateAccessTokenSession(ctx, "long", r)
				default:
					err = s.CreateAccessTokenSession(ctx, "long", r)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.lapsed {
				if _, err := pool.Exec(t.Context(), `update launcher_credentials set expires_at = now() - interval '1 second' where id = $1`, credential); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.ActivateIssuerKey(t.Context(), stagedIssuer(t, s, pool)); err != nil {
				t.Fatal(err)
			}
			if err := s.RetireIssuerKeys(t.Context()); err != nil {
				t.Fatal(err)
			}
			state, actual := initialKey(t, pool)
			if state != "verifying" || !actual.Valid || !actual.Time.Equal(until) {
				t.Fatalf("the key of a nine-hour %s is %s until %v, want verifying until %s", name, state, actual.Time, until)
			}
		})
	}
	t.Run("refresh grace", func(t *testing.T) {
		s, pool := newStore(t)
		old := pinIssuer(t, s, t.Context())
		r := tokenRequest(t, s, "family", newCredential(t, pool))
		r.Session.(*oauth2.DefaultSession).SetExpiresAt(oauth2.RefreshToken, time.Now().Add(11*time.Hour))
		if err := s.CreateRefreshTokenSession(old, "rotated", "", r); err != nil {
			t.Fatal(err)
		}
		if err := s.RotateRefreshToken(old, "family", "rotated"); err != nil {
			t.Fatal(err)
		}
		if err := s.ActivateIssuerKey(t.Context(), stagedIssuer(t, s, pool)); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateRefreshTokenSession(pinIssuer(t, s, t.Context()), "newest", "", r); err != nil {
			t.Fatal(err)
		}
		if err := s.RetireIssuerKeys(t.Context()); err != nil {
			t.Fatal(err)
		}
		var graceEnds time.Time
		if err := pool.QueryRow(t.Context(), `select grace_until from oauth_refresh_tokens where signature = 'rotated'`).Scan(&graceEnds); err != nil {
			t.Fatal(err)
		}
		if state, actual := initialKey(t, pool); state != "verifying" || !actual.Valid || !actual.Time.Equal(graceEnds) {
			t.Fatalf("the key of a rotated refresh token in its grace is %s until %v, want verifying until the grace ends, %s", state, actual.Time, graceEnds)
		}
		if _, err := pool.Exec(t.Context(), `update oauth_refresh_tokens set grace_until = now() - interval '1 second' where signature = 'rotated'`); err != nil {
			t.Fatal(err)
		}
		if err := s.RetireIssuerKeys(t.Context()); err != nil {
			t.Fatal(err)
		}
		if state, _ := initialKey(t, pool); state != "retired" {
			t.Fatalf("past the rotated token's grace, its family live under the new key, the old key is %s, want retired", state)
		}
	})
	t.Run("failed reads keep authority unchanged", func(t *testing.T) {
		s, pool := newStore(t)
		pinIssuer(t, s, t.Context())
		id := stagedIssuer(t, s, pool)
		unreadable := func(f func() error) error {
			t.Helper()
			if _, err := pool.Exec(t.Context(), `alter table oauth_refresh_tokens rename to unavailable_refresh`); err != nil {
				t.Fatal(err)
			}
			err := f()
			if _, restore := pool.Exec(t.Context(), `alter table unavailable_refresh rename to oauth_refresh_tokens`); restore != nil {
				t.Fatal(restore)
			}
			return err
		}
		if err := unreadable(func() error { return s.ActivateIssuerKey(t.Context(), id) }); err == nil {
			t.Fatal("an activation whose usage read failed committed")
		}
		var signer string
		if err := pool.QueryRow(t.Context(), `select signer_key_id from oauth_issuer_generation`).Scan(&signer); err != nil || signer != "initial" {
			t.Fatalf("after the failed activation the signer is %q, %v; want initial", signer, err)
		}
		if err := s.ActivateIssuerKey(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if err := unreadable(func() error { return s.RetireIssuerKeys(t.Context()) }); err == nil {
			t.Fatal("a retirement pass whose usage read failed reported no error")
		}
		if state, _ := initialKey(t, pool); state != "verifying" {
			t.Fatalf("after the failed retirement pass the replaced key is %s, want verifying", state)
		}
	})
	t.Run("a revoked launcher credential", func(t *testing.T) {
		s, pool := newStore(t)
		ctx := pinIssuer(t, s, t.Context())
		credential := newCredential(t, pool)
		refresh := tokenRequest(t, s, "ended", credential)
		refresh.Session.(*oauth2.DefaultSession).SetExpiresAt(oauth2.RefreshToken, time.Time{})
		if err := s.CreateRefreshTokenSession(ctx, "ended-refresh", "", refresh); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateAccessTokenSession(ctx, "ended-access", tokenRequest(t, s, "ended", credential)); err != nil {
			t.Fatal(err)
		}
		narrowed := exchangeRequest(t, s, "ended-narrowed")
		narrowed.Session.(*oauthstore.ExchangeSession).Extra[oauthwire.ExtraCredentialID] = credential
		narrowed.SetRequestedScopes(oauth2.Arguments{oauthwire.ScopeRead})
		narrowed.GrantScope(oauthwire.ScopeRead)
		if err := s.CreateAccessTokenSession(ctx, "ended-narrowed", narrowed); err != nil {
			t.Fatal(err)
		}
		if err := s.ActivateIssuerKey(t.Context(), stagedIssuer(t, s, pool)); err != nil {
			t.Fatal(err)
		}
		if state, until := initialKey(t, pool); state != "verifying" || until.InfinityModifier != pgtype.Infinity {
			t.Fatalf("with a refresh token that never expires the key is %s until %v, want verifying with no end", state, until)
		}
		// The credential's revoke: its revoked_at and EndCredential, in one transaction.
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if _, err := tx.Exec(t.Context(), `update launcher_credentials set revoked_at = clock_timestamp() where id = $1`, credential); err != nil {
			t.Fatal(err)
		}
		if _, err := oauthstore.EndCredential(t.Context(), tx, credential); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.RetireIssuerKeys(t.Context()); err != nil {
			t.Fatal(err)
		}
		var state string
		var deleted bool
		var singletons int
		if err := pool.QueryRow(t.Context(), `select state, secret is null, (select count(*) from oauth_provider_secret)
			from oauth_issuer_keys where id = 'initial'`).Scan(&state, &deleted, &singletons); err != nil {
			t.Fatal(err)
		}
		if state != "retired" || !deleted || singletons != 0 {
			t.Fatalf("once the credential behind every token the key signed was revoked, the key is %s, its secret deleted %t, %d singleton rows left; want retired, deleted and none", state, deleted, singletons)
		}
	})
}

// TestANonexpiringRefreshKeepsItsKey: a refresh row the library stores with no expiry is stored
// as PostgreSQL infinity, and its key keeps verifying with an unbounded verify_until rather than a
// lifetime the broker would make up; the sweep reads that row without failing. Once that
// credential ends, the next retirement pass retires the key.
func TestANonexpiringRefreshKeepsItsKey(t *testing.T) {
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	r := exchangeRequest(t, s, "unbounded")
	r.GetSession().SetExpiresAt(oauth2.RefreshToken, time.Time{})
	if err := s.CreateRefreshTokenSession(ctx, "infinite", "", r); err != nil {
		t.Fatal(err)
	}
	var expiry pgtype.Timestamptz
	if err := pool.QueryRow(t.Context(), `select expires_at from oauth_refresh_tokens where signature = 'infinite'`).Scan(&expiry); err != nil || expiry.InfinityModifier != pgtype.Infinity {
		t.Fatalf("the fixture's expiry is %v, %v; want PostgreSQL infinity", expiry, err)
	}
	if err := s.ActivateIssuerKey(t.Context(), stagedIssuer(t, s, pool)); err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(t.Context()); err != nil {
		t.Fatalf("a sweep over a refresh row that never expires: %v", err)
	}
	if state, until := initialKey(t, pool); state != "verifying" || until.InfinityModifier != pgtype.Infinity {
		t.Fatalf("the key of a refresh token that never expires is %s until %v, want verifying with no end", state, until)
	}
	if _, err := pool.Exec(t.Context(), `update oauth_refresh_tokens set active = false where signature = 'infinite'`); err != nil {
		t.Fatal(err)
	}
	if err := s.RetireIssuerKeys(t.Context()); err != nil {
		t.Fatal(err)
	}
	if state, _ := initialKey(t, pool); state != "retired" {
		t.Fatalf("once its one unbounded credential ended, the key is %s, want retired", state)
	}
}

// heldReads is a read hook that tells the test each ring read that starts and, while paused,
// holds each one until release, as a primary that has stopped answering does. A failing one fails
// each read it lets through.
type heldReads struct {
	mu      sync.Mutex
	gate    chan struct{}
	fail    error
	started chan struct{}
}

func (h *heldReads) hook(ctx context.Context) error {
	h.mu.Lock()
	gate, fail := h.gate, h.fail
	h.mu.Unlock()
	h.started <- struct{}{}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fail
}

func (h *heldReads) pause() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gate = make(chan struct{})
}

func (h *heldReads) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.gate != nil {
		close(h.gate)
		h.gate = nil
	}
}

func (h *heldReads) failing(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fail = err
}

// pinnedRing is what one PinIssuer call answered.
type pinnedRing struct {
	ctx        context.Context
	generation int64
	signer     string
	readAt     time.Time
	err        error
}

// pinRing calls s.PinIssuer(ctx) in a goroutine of its own and answers on the channel what it
// answered, so a call that waits is a wait the test names.
func pinRing(s *oauthstore.Store, ctx context.Context) <-chan pinnedRing {
	out := make(chan pinnedRing, 1)
	go func() {
		pinned, err := s.PinIssuer(ctx)
		got := pinnedRing{ctx: pinned, err: err}
		if err == nil {
			got.generation, got.signer, got.readAt, _ = oauthstore.PinnedIssuer(pinned)
		}
		out <- got
	}()
	return out
}

// TestRingSnapshotsAgeFromReadStart: a store's ring snapshot ages from the start of the primary
// read that made it, on the store's clock (here a hand-moved one), and the store never holds a
// caller up while its snapshot is younger than 60 s. From 30 s a pin starts one background reload,
// shared by every later pin, and goes on with the snapshot it has. At and past 60 s a pin waits for
// that shared read for as long as its own context lasts, and is answered *IssuerUnavailableError
// when the context ends first. A read held for 60 s is refused when it finishes, and one held for
// just under is kept with its start as its age, so a paused primary cannot make an old ring look
// new. A failing primary costs one read in each 5 s while the snapshot is usable. A broker paused
// across a staging and an activation resumes with its old snapshot until that is 60 s old, every
// write under it refused by the fence, and then signs with the new key. Control: counting the age
// from the end of the read keeps the 30 s read's snapshot usable at 90 s, and the 60 s read's
// snapshot at 179 s; each fails its step below.
func TestRingSnapshotsAgeFromReadStart(t *testing.T) {
	s, pool := newStore(t)
	if _, err := s.Secret(t.Context()); err != nil {
		t.Fatal(err)
	}
	t0 := time.Unix(1_000_000_000, 0)
	// The store's clock, which the test moves by hand and the store's background reads read too.
	clock := clocktest.New(t0)
	reads := &heldReads{started: make(chan struct{}, 16)}
	oauthstore.SetIssuerClock(s, clock.Now)
	oauthstore.SetIssuerReadHook(s, reads.hook)
	t.Cleanup(reads.release)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	pin := func(t *testing.T, at time.Duration, ctx context.Context) pinnedRing {
		t.Helper()
		clock.Set(t0.Add(at))
		return testwait.Receive(t, fmt.Sprintf("PinIssuer at %s", at), pinRing(s, ctx))
	}
	usable := func(t *testing.T, got pinnedRing, at, readAt time.Duration) {
		t.Helper()
		if got.err != nil || !got.readAt.Equal(t0.Add(readAt)) {
			t.Fatalf("PinIssuer at %s = the snapshot read at %s, %v; want the one read at %s, at once", at, got.readAt.Sub(t0), got.err, readAt)
		}
	}
	unavailable := func(t *testing.T, got pinnedRing, at time.Duration) {
		t.Helper()
		var refused *oauthstore.IssuerUnavailableError
		if !errors.As(got.err, &refused) {
			t.Fatalf("PinIssuer at %s = the snapshot read at %s, %v; want *IssuerUnavailableError", at, got.readAt.Sub(t0), got.err)
		}
	}
	started := func(t *testing.T, why string) {
		t.Helper()
		testwait.Receive(t, "a ring read to start: "+why, reads.started)
	}
	settled := func(t *testing.T) {
		t.Helper()
		testwait.Eventually(t, "the ring read in flight to finish", func() bool { return !oauthstore.IssuerReadInFlight(s) })
		if n := len(reads.started); n != 0 {
			t.Fatalf("%d more ring reads started than the test expected", n)
		}
	}

	// The first pin waits for the first read, which starts at 0; below 30 s nothing reads again.
	usable(t, pin(t, 0, t.Context()), 0, 0)
	started(t, "the first pin")
	usable(t, pin(t, 29*time.Second, t.Context()), 29*time.Second, 0)
	settled(t)

	// The primary stops answering. The pin at 30 s starts the reload and does not wait for it,
	// nor does any pin while the snapshot is younger than 60 s, and no second read starts.
	reads.pause()
	usable(t, pin(t, 30*time.Second, t.Context()), 30*time.Second, 0)
	started(t, "the reload at 30 s")
	usable(t, pin(t, 31*time.Second, t.Context()), 31*time.Second, 0)
	usable(t, pin(t, 60*time.Second-time.Nanosecond, t.Context()), 60*time.Second-time.Nanosecond, 0)
	// At 60 s the snapshot is past use: the pin waits for the held read, and its context ends.
	unavailable(t, pin(t, 60*time.Second, canceled), 60*time.Second)
	// A pin at 60 s whose context lasts gets the held read's snapshot once the primary answers:
	// its age counts from 30 s, when the read started.
	clock.Set(t0.Add(60 * time.Second))
	waiting := pinRing(s, t.Context())
	reads.release()
	usable(t, testwait.Receive(t, "the pin at 60 s that waited for the held read", waiting), 60*time.Second, 30*time.Second)
	settled(t)

	// That snapshot is 60 s old at 90 s, however recently its read finished.
	reads.pause()
	usable(t, pin(t, 89*time.Second, t.Context()), 89*time.Second, 30*time.Second)
	started(t, "the reload at 89 s")
	unavailable(t, pin(t, 90*time.Second, canceled), 90*time.Second)
	reads.release()
	settled(t)

	// A read held from 119 s to 179 s, its whole 60 s, is refused when it finishes: the pin at
	// 179 s finds no usable snapshot, starts a read of its own and, its context ended, is refused.
	reads.pause()
	usable(t, pin(t, 119*time.Second, t.Context()), 119*time.Second, 89*time.Second)
	started(t, "the reload at 119 s")
	clock.Set(t0.Add(179 * time.Second))
	reads.release()
	settled(t)
	reads.pause()
	unavailable(t, pin(t, 179*time.Second, canceled), 179*time.Second)
	started(t, "the read at 179 s, since the held read made no usable snapshot")
	// That read is held for just under 60 s and kept: its snapshot ages from 179 s.
	clock.Set(t0.Add(239*time.Second - time.Millisecond))
	reads.release()
	settled(t)
	usable(t, pin(t, 239*time.Second-time.Millisecond, t.Context()), 239*time.Second-time.Millisecond, 179*time.Second)
	started(t, "the reload just under 60 s")
	settled(t)

	// The primary fails each read. The reload at 269 s, when the snapshot read at 239 s is 30 s old,
	// fails, and no pin reads again until 5 s after it started.
	reads.failing(errors.New("the primary refused the read"))
	usable(t, pin(t, 269*time.Second, t.Context()), 269*time.Second, 239*time.Second-time.Millisecond)
	started(t, "the reload at 269 s")
	settled(t)
	usable(t, pin(t, 270*time.Second, t.Context()), 270*time.Second, 239*time.Second-time.Millisecond)
	usable(t, pin(t, 273*time.Second, t.Context()), 273*time.Second, 239*time.Second-time.Millisecond)
	settled(t)
	usable(t, pin(t, 274*time.Second, t.Context()), 274*time.Second, 239*time.Second-time.Millisecond)
	started(t, "the retry 5 s after the failed reload")
	settled(t)
	reads.failing(nil)

	// While this broker reads nothing, another stages a key and activates it. The paused broker's
	// snapshot, 59 s old at 298 s, is still its signer, and a write under it is refused and stores
	// nothing. Past 60 s it waits for its reload and signs with the new key.
	admin := oauthstore.New(pool)
	id := stagedIssuer(t, admin, pool)
	if err := admin.ActivateIssuerKey(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	reads.pause()
	paused := pin(t, 298*time.Second-time.Millisecond, t.Context())
	if paused.err != nil || paused.generation != 1 || paused.signer != "initial" {
		t.Fatalf("the paused broker's pin at 298 s = generation %d signed by %q, %v; want its old snapshot, generation 1 signed by initial", paused.generation, paused.signer, paused.err)
	}
	started(t, "the paused broker's reload at 298 s")
	var stale *oauthstore.IssuerGenerationError
	if err := s.CreateAccessTokenSession(paused.ctx, "paused", exchangeRequest(t, s, "paused")); !errors.As(err, &stale) || !stale.Stale {
		t.Fatalf("a write under the paused broker's old snapshot = %v, want a stale *IssuerGenerationError", err)
	}
	if n := countRows(t, pool, "oauth_access_tokens"); n != 0 {
		t.Fatalf("the refused write left %d access tokens", n)
	}
	clock.Set(t0.Add(300 * time.Second))
	resumed := pinRing(s, t.Context())
	reads.release()
	got := testwait.Receive(t, "the resumed broker's pin at 300 s", resumed)
	if got.err != nil || got.generation != 2 || got.signer != id {
		t.Fatalf("the resumed broker's pin at 300 s = generation %d signed by %q, %v; want generation 2 signed by %s", got.generation, got.signer, got.err, id)
	}
	if err := s.CreateAccessTokenSession(got.ctx, "resumed", exchangeRequest(t, s, "resumed")); err != nil {
		t.Fatalf("a write under the resumed broker's snapshot: %v", err)
	}
	var signer string
	if err := pool.QueryRow(t.Context(), `select signer_key_id from oauth_access_tokens where signature = 'resumed'`).Scan(&signer); err != nil || signer != id {
		t.Fatalf("the resumed broker's token is signed by %q, %v; want %s", signer, err, id)
	}
	settled(t)
}

// TestIssuerKeysMigrationKeepsExistingCredentials: migration 0058 applied to a database that holds
// the original singleton secret and a credential of each kind, written before it, keeps the
// secret's bytes as the ring's key "initial", the stored request of every row byte for byte, and
// each token's text valid under that key, and names "initial" as every row's signer. A broker
// build before the ring still inserts a credential naming no signer, which is stored as the
// initial key's. On a new database, the singleton insert such a build makes on its first start
// makes the ring's first key and generation 1 with the same bytes, and Secret then answers those
// bytes and makes no second key.
func TestIssuerKeysMigrationKeepsExistingCredentials(t *testing.T) {
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	secret, err := s.Secret(ctx)
	if err != nil {
		t.Fatal(err)
	}
	strategy := compose.NewOAuth2HMACStrategy(&oauth2.Config{GlobalSecret: secret})
	var tokens []string
	before := make(map[string][]byte)
	for _, writer := range issuerWriters(t, s) {
		token, signature, err := strategy.Enigma.Generate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, token)
		if err := writer.write(ctx, signature); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err := pool.QueryRow(ctx, "select request::text from "+writer.table).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		before[writer.table] = raw
	}
	// Put back the schema before 0058, leaving the singleton and every credential's bytes.
	if _, err := pool.Exec(t.Context(), `alter table oauth_device_codes drop column signer_key_id;
		alter table oauth_access_tokens drop column signer_key_id;
		alter table oauth_narrowed_access_tokens drop column signer_key_id;
		alter table oauth_refresh_tokens drop column signer_key_id;
		drop trigger oauth_bootstrap_issuer_key on oauth_provider_secret;
		drop function oauth_bootstrap_issuer_key();
		drop table oauth_issuer_generation;
		drop table oauth_issuer_keys;`); err != nil {
		t.Fatal(err)
	}
	migration, err := os.ReadFile("../store/migrations/0058_oauth_issuer_keys.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), string(migration)); err != nil {
		t.Fatalf("apply 0058: %v", err)
	}
	afterSecret, err := oauthstore.New(pool).Secret(t.Context())
	if err != nil || !bytes.Equal(secret, afterSecret) {
		t.Fatalf("after 0058 the signer's secret is the singleton's bytes = %t, %v; want true", bytes.Equal(secret, afterSecret), err)
	}
	for table, raw := range before {
		var after []byte
		var signer string
		if err := pool.QueryRow(t.Context(), "select request::text, signer_key_id from "+table).Scan(&after, &signer); err != nil || signer != "initial" || !bytes.Equal(raw, after) {
			t.Fatalf("after 0058 %s's row is signed by %q with its request unchanged = %t, %v; want initial and true", table, signer, bytes.Equal(raw, after), err)
		}
	}
	for _, token := range tokens {
		if err := strategy.Enigma.Validate(t.Context(), token); err != nil {
			t.Fatalf("a token written before 0058 no longer checks under the singleton's bytes: %v", err)
		}
	}
	if _, err := pool.Exec(t.Context(), `insert into oauth_access_tokens (signature, request_id, request, expires_at)
		values ('earlier-build', 'earlier-request', '{}', 'infinity')`); err != nil {
		t.Fatalf("an earlier build's insert, naming no signer: %v", err)
	}
	var signer string
	if err := pool.QueryRow(t.Context(), `select signer_key_id from oauth_access_tokens where signature = 'earlier-build'`).Scan(&signer); err != nil || signer != "initial" {
		t.Fatalf("an earlier build's row is signed by %q, %v; want initial", signer, err)
	}

	t.Run("a new database's first start by an earlier build", func(t *testing.T) {
		fresh, pool := newStore(t)
		first := make([]byte, 32)
		if _, err := rand.Read(first); err != nil {
			t.Fatal(err)
		}
		// An earlier build's Secret: the singleton insert, then its read.
		if _, err := pool.Exec(t.Context(), `insert into oauth_provider_secret (secret) values ($1) on conflict do nothing`, first); err != nil {
			t.Fatal(err)
		}
		signer, err := fresh.Secret(t.Context())
		if err != nil || !bytes.Equal(signer, first) {
			t.Fatalf("Secret after an earlier build's first start answers its bytes = %t, %v; want true", bytes.Equal(signer, first), err)
		}
		var keys, generation int
		if err := pool.QueryRow(t.Context(), `select (select count(*) from oauth_issuer_keys where secret is not null),
			(select generation from oauth_issuer_generation)`).Scan(&keys, &generation); err != nil || keys != 1 || generation != 1 {
			t.Fatalf("the ring holds %d keys at generation %d (%v), want the one key at generation 1", keys, generation, err)
		}
	})
}

// TestSweepDoesNotRetireIssuerKeys verifies that Store.Sweep deletes spent OAuth state without
// retiring verifying issuer keys; issuer-key retirement runs exclusively through RetireIssuerKeys.
func TestSweepDoesNotRetireIssuerKeys(t *testing.T) {
	s, pool := newStore(t)
	if _, err := s.Secret(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.ActivateIssuerKey(t.Context(), stagedIssuer(t, s, pool)); err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if state, _ := initialKey(t, pool); state != "verifying" {
		t.Fatalf("after Sweep alone, unused old key state = %q, want verifying (Sweep must not retire keys)", state)
	}
	if err := s.RetireIssuerKeys(t.Context()); err != nil {
		t.Fatalf("RetireIssuerKeys: %v", err)
	}
	if state, _ := initialKey(t, pool); state != "retired" {
		t.Fatalf("after RetireIssuerKeys, unused old key state = %q, want retired", state)
	}
}
