package oauthstore_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/handler/rfc8693"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/testpool"
)

func newStore(t *testing.T) (*oauthstore.Store, *pgxpool.Pool) {
	t.Helper()
	pool, err := testpool.NewPool(context.Background(), storetest.URL(t))
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return oauthstore.New(pool), pool
}

// newCredential inserts a live launcher credential and answers its id, which every token session
// names.
func newCredential(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := pool.Exec(context.Background(), `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'example-host', $2, '{}'::jsonb, now() + interval '30 days')`, id, "thumbprint-"+id); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	return id
}

// tokenRequest is a token session for requestID carrying credentialID ("" for none) in its
// session's extra claims, its tokens expiring in an hour.
func tokenRequest(t *testing.T, s *oauthstore.Store, requestID, credentialID string) *oauth2.Request {
	t.Helper()
	client, err := s.GetClient(context.Background(), oauthwire.ClientID)
	if err != nil {
		t.Fatalf("GetClient: %v", err)
	}
	session := &oauth2.DefaultSession{Extra: map[string]any{}}
	if credentialID != "" {
		session.Extra[oauthwire.ExtraCredentialID] = credentialID
	}
	session.SetExpiresAt(oauth2.AccessToken, time.Now().Add(time.Hour))
	session.SetExpiresAt(oauth2.RefreshToken, time.Now().Add(time.Hour))
	request := oauth2.NewRequest()
	request.SetID(requestID)
	request.Client = client
	request.GrantScope(oauthwire.Scope)
	request.SetSession(session)
	return request
}

// TestATokenSessionMustNameItsCredential: a token is issued only after an approval, which names
// the credential, so a session naming none (or not as a string) is refused rather than stored
// with no credential a revoke could end it by.
func TestATokenSessionMustNameItsCredential(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	if err := s.CreateAccessTokenSession(ctx, "access-1", tokenRequest(t, s, "request-1", "")); err == nil {
		t.Error("CreateAccessTokenSession with no credential_id = nil, want an error")
	}
	if err := s.CreateRefreshTokenSession(ctx, "refresh-1", "", tokenRequest(t, s, "request-1", "")); err == nil {
		t.Error("CreateRefreshTokenSession with no credential_id = nil, want an error")
	}
	wrong := tokenRequest(t, s, "request-2", "")
	wrong.Session.(*oauth2.DefaultSession).Extra[oauthwire.ExtraCredentialID] = 7
	if err := s.CreateRefreshTokenSession(ctx, "refresh-2", "", wrong); err == nil {
		t.Error("CreateRefreshTokenSession with a numeric credential_id = nil, want an error")
	}
}

// TestReadingIntoAnotherSessionTypeIsRefused: the store keeps *oauth2.DefaultSession sessions, so
// a read into any other session type is an error, never a silent partial decode.
func TestReadingIntoAnotherSessionTypeIsRefused(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	if err := s.CreateRefreshTokenSession(ctx, "refresh-1", "", tokenRequest(t, s, "request-1", newCredential(t, pool))); err != nil {
		t.Fatalf("CreateRefreshTokenSession: %v", err)
	}
	if _, err := s.GetRefreshTokenSession(ctx, "refresh-1", &otherSession{}); err == nil {
		t.Fatal("GetRefreshTokenSession into another session type = nil, want an error")
	}
}

// otherSession is an oauth2.Session that is not an *oauth2.DefaultSession.
type otherSession struct{ oauth2.DefaultSession }

func TestDeviceCodeRoundTripsAndIsFoundByUserCode(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	client, err := s.GetClient(ctx, oauthwire.ClientID)
	if err != nil {
		t.Fatalf("GetClient: %v", err)
	}
	session := &oauth2.DefaultSession{Extra: map[string]any{"record_id": "record-1"}}
	session.SetExpiresAt(oauth2.DeviceCode, time.Now().Add(10*time.Minute))
	request := oauth2.NewDeviceAuthorizeRequest()
	request.Client = client
	request.Form.Set("request", "signed-request-object")
	request.SetSession(session)
	request.SetDeviceCodeSignature("device-signature")
	request.SetUserCodeSignature("user-signature")
	request.SetStatus(oauth2.DeviceAuthorizeStatusApproved)
	if err := s.CreateDeviceCodeSession(ctx, "device-signature", request); err != nil {
		t.Fatalf("CreateDeviceCodeSession: %v", err)
	}

	for name, get := range map[string]func() (oauth2.DeviceAuthorizeRequester, error){
		"by device code": func() (oauth2.DeviceAuthorizeRequester, error) {
			return s.GetDeviceCodeSession(ctx, "device-signature", nil)
		},
		"by user code": func() (oauth2.DeviceAuthorizeRequester, error) {
			return s.GetDeviceCodeSessionByUserCode(ctx, "user-signature", nil)
		},
	} {
		got, err := get()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.GetStatus() != oauth2.DeviceAuthorizeStatusApproved {
			t.Errorf("%s: status = %v, want approved", name, got.GetStatus())
		}
		if form := got.GetRequestForm().Get("request"); form != "signed-request-object" {
			t.Errorf("%s: form request = %q", name, form)
		}
		if got.GetID() != request.GetID() || got.GetClient().GetID() != oauthwire.ClientID {
			t.Errorf("%s: id %q client %q, want %q %q", name, got.GetID(), got.GetClient().GetID(), request.GetID(), oauthwire.ClientID)
		}
		if got.GetDeviceCodeSignature() != "device-signature" || got.GetUserCodeSignature() != "user-signature" {
			t.Errorf("%s: signatures %q %q", name, got.GetDeviceCodeSignature(), got.GetUserCodeSignature())
		}
		extra, ok := got.GetSession().(*oauth2.DefaultSession)
		if !ok || extra.Extra["record_id"] != "record-1" {
			t.Errorf("%s: session = %#v, want a DefaultSession with record_id", name, got.GetSession())
		}
	}

	if err := s.InvalidateDeviceCodeSession(ctx, "device-signature"); err != nil {
		t.Fatalf("InvalidateDeviceCodeSession: %v", err)
	}
	for name, get := range map[string]func() (oauth2.DeviceAuthorizeRequester, error){
		"by device code": func() (oauth2.DeviceAuthorizeRequester, error) {
			return s.GetDeviceCodeSession(ctx, "device-signature", nil)
		},
		"by user code": func() (oauth2.DeviceAuthorizeRequester, error) {
			return s.GetDeviceCodeSessionByUserCode(ctx, "user-signature", nil)
		},
	} {
		if got, err := get(); !errors.Is(err, oauth2.ErrNotFound) || got != nil {
			t.Fatalf("%s after invalidation: (%v, %v), want ErrNotFound", name, got, err)
		}
	}
	if err := s.InvalidateDeviceCodeSession(ctx, "device-signature"); !errors.Is(err, oauth2.ErrInvalidatedDeviceCode) {
		t.Fatalf("second invalidation = %v, want ErrInvalidatedDeviceCode", err)
	}
	if _, err := s.GetDeviceCodeSession(ctx, "no-such-signature", nil); !errors.Is(err, oauth2.ErrNotFound) {
		t.Fatalf("unknown device code = %v, want ErrNotFound", err)
	}
}

func TestARotatedRefreshTokenIsRedeemableOnlyWithinItsGrace(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	request := tokenRequest(t, s, "request-1", newCredential(t, pool))
	if err := s.CreateRefreshTokenSession(ctx, "refresh-1", "access-1", request); err != nil {
		t.Fatalf("CreateRefreshTokenSession: %v", err)
	}
	if err := s.RotateRefreshToken(ctx, "request-1", "refresh-1"); err != nil {
		t.Fatalf("RotateRefreshToken: %v", err)
	}
	got, err := s.GetRefreshTokenSession(ctx, "refresh-1", nil)
	if err != nil || got == nil {
		t.Fatalf("within the grace: (%v, %v), want the requester and no error", got, err)
	}
	var graceSeconds float64
	if err := pool.QueryRow(ctx, `select extract(epoch from grace_until - now())::float8 from oauth_refresh_tokens where signature = 'refresh-1'`).
		Scan(&graceSeconds); err != nil {
		t.Fatalf("read grace_until: %v", err)
	}
	if graceSeconds <= 290 || graceSeconds > 300 {
		t.Errorf("grace left = %.1fs, want about five minutes", graceSeconds)
	}

	if _, err := pool.Exec(ctx, `update oauth_refresh_tokens set grace_until = now() - interval '1 second' where signature = 'refresh-1'`); err != nil {
		t.Fatalf("expire the grace: %v", err)
	}
	got, err = s.GetRefreshTokenSession(ctx, "refresh-1", nil)
	if !errors.Is(err, oauth2.ErrInactiveToken) || got == nil || got.GetID() != "request-1" {
		t.Fatalf("after the grace: (%v, %v), want the requester and ErrInactiveToken", got, err)
	}
}

// TestRevokeRefreshTokenEndsTheWholeFamily: the library revokes a family on a reuse, and on a
// revocation request presenting one of its refresh tokens, so the store ends the family's tokens
// and hands its credential to Reused, in that caller's transaction.
func TestRevokeRefreshTokenEndsTheWholeFamily(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	credential := newCredential(t, pool)
	var reused []string
	s.Reused = func(_ context.Context, _ pgx.Tx, id string) error {
		reused = append(reused, id)
		return nil
	}
	signatures := []string{"refresh-1", "refresh-2", "refresh-3"}
	for i, signature := range signatures {
		if err := s.CreateRefreshTokenSession(ctx, signature, "", tokenRequest(t, s, "request-1", credential)); err != nil {
			t.Fatalf("CreateRefreshTokenSession %s: %v", signature, err)
		}
		if i < len(signatures)-1 {
			if err := s.RotateRefreshToken(ctx, "request-1", signature); err != nil {
				t.Fatalf("RotateRefreshToken %s: %v", signature, err)
			}
		}
	}
	if err := s.CreateRefreshTokenSession(ctx, "other-family", "", tokenRequest(t, s, "request-2", newCredential(t, pool))); err != nil {
		t.Fatalf("CreateRefreshTokenSession other: %v", err)
	}

	if err := s.RevokeRefreshToken(ctx, "request-1"); err == nil {
		t.Fatal("RevokeRefreshToken outside a transaction = nil, want an error")
	}
	txCtx, err := s.BeginTX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeRefreshToken(txCtx, "request-1"); err != nil {
		t.Fatalf("RevokeRefreshToken: %v", err)
	}
	if err := s.Commit(txCtx); err != nil {
		t.Fatal(err)
	}
	if len(reused) != 1 || reused[0] != credential {
		t.Fatalf("Reused saw %v, want the family's one credential %s", reused, credential)
	}
	for _, signature := range signatures {
		if _, err := s.GetRefreshTokenSession(ctx, signature, nil); !errors.Is(err, oauth2.ErrInactiveToken) {
			t.Errorf("%s after the revoke = %v, want ErrInactiveToken", signature, err)
		}
	}
	if _, err := s.GetRefreshTokenSession(ctx, "other-family", nil); err != nil {
		t.Errorf("another family's token after the revoke = %v, want it live", err)
	}
}

func TestEndCredentialEndsItsTokensAndNoOthers(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	ended, kept := newCredential(t, pool), newCredential(t, pool)
	for _, id := range []string{ended, kept} {
		if err := s.CreateAccessTokenSession(ctx, "access-"+id, tokenRequest(t, s, "request-"+id, id)); err != nil {
			t.Fatalf("CreateAccessTokenSession: %v", err)
		}
		if err := s.CreateRefreshTokenSession(ctx, "refresh-"+id, "access-"+id, tokenRequest(t, s, "request-"+id, id)); err != nil {
			t.Fatalf("CreateRefreshTokenSession: %v", err)
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if n, err := oauthstore.EndCredential(ctx, tx, ended); err != nil || n != 1 {
		t.Fatalf("EndCredential = %d, %v; want the one live access token the credential's login holds", n, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if _, err := s.GetAccessTokenSession(ctx, "access-"+ended, nil); !errors.Is(err, oauth2.ErrInactiveToken) {
		t.Errorf("ended credential's access token = %v, want ErrInactiveToken", err)
	}
	if _, err := s.GetRefreshTokenSession(ctx, "refresh-"+ended, nil); !errors.Is(err, oauth2.ErrInactiveToken) {
		t.Errorf("ended credential's refresh token = %v, want ErrInactiveToken", err)
	}
	if _, err := s.GetAccessTokenSession(ctx, "access-"+kept, nil); err != nil {
		t.Errorf("other credential's access token = %v, want it live", err)
	}
	if _, err := s.GetRefreshTokenSession(ctx, "refresh-"+kept, nil); err != nil {
		t.Errorf("other credential's refresh token = %v, want it live", err)
	}
}

// TestARowNamingAnUnregisteredClientIsNotNotFound: a stored token whose row names a client the
// provider does not register is a row the store cannot decode, not a token it does not have. The
// library reads oauth2.ErrNotFound from a token read as "no such token", so the error must not
// carry it, or an introspection would answer a token it failed to read as simply not live.
func TestARowNamingAnUnregisteredClientIsNotNotFound(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	credential := newCredential(t, pool)
	if err := s.CreateAccessTokenSession(ctx, "access-1", tokenRequest(t, s, "request-1", credential)); err != nil {
		t.Fatalf("CreateAccessTokenSession: %v", err)
	}
	if _, err := pool.Exec(ctx, `update oauth_access_tokens set request = jsonb_set(request, '{client_id}', '"example-unregistered"') where signature = 'access-1'`); err != nil {
		t.Fatal(err)
	}
	_, err := s.GetAccessTokenSession(ctx, "access-1", nil)
	if err == nil || errors.Is(err, oauth2.ErrNotFound) {
		t.Fatalf("reading a row naming an unregistered client = %v, want an error that is not ErrNotFound", err)
	}
}

// TestLockCredentialHoldsOnlyALiveCredential: a live credential is locked in the caller's
// transaction, so another transaction's lock of the same row cannot be had until it ends; a
// revoked, a lapsed and an unknown credential are ErrCredentialEnded; and outside a transaction,
// where the lock would end with its statement, it refuses.
func TestLockCredentialHoldsOnlyALiveCredential(t *testing.T) {
	ctx := context.Background()
	_, pool := newStore(t)
	live, revoked, lapsed := newCredential(t, pool), newCredential(t, pool), newCredential(t, pool)
	if _, err := pool.Exec(ctx, `update launcher_credentials set revoked_at = now() where id = $1`, revoked); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update launcher_credentials set expires_at = now() - interval '1 minute' where id = $1`, lapsed); err != nil {
		t.Fatal(err)
	}
	if err := oauthstore.LockCredential(ctx, live); err == nil {
		t.Fatal("LockCredential with no transaction = nil, want an error")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	txCtx := oauthstore.WithTx(ctx, tx)
	for name, id := range map[string]string{"revoked": revoked, "lapsed": lapsed, "unknown": uuid.NewString()} {
		if err := oauthstore.LockCredential(txCtx, id); !errors.Is(err, oauthstore.ErrCredentialEnded) {
			t.Errorf("LockCredential(%s) = %v, want ErrCredentialEnded", name, err)
		}
	}
	if err := oauthstore.LockCredential(txCtx, live); err != nil {
		t.Fatalf("LockCredential(live) = %v, want nil", err)
	}
	var one int
	err = pool.QueryRow(ctx, `select 1 from launcher_credentials where id = $1 for no key update nowait`, live).Scan(&one)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("another transaction's lock of the live credential = %v, want SQLSTATE 55P03 (lock not available)", err)
	}
}

func TestADPoPProofIsUsedOnce(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	exp := time.Now().Add(time.Minute)
	for i, want := range []bool{false, true} {
		used, err := s.CheckAndSetDPoPProofUsed(ctx, "jti-1", "jkt", "", "POST", "https://broker.example/v1/oauth/token", exp)
		if err != nil || used != want {
			t.Fatalf("presentation %d: (%v, %v), want (%v, nil)", i+1, used, err, want)
		}
	}
	if used, err := s.CheckAndSetDPoPProofUsed(ctx, "jti-1", "jkt", "", "POST", "https://broker.example/v1/oauth/device_authorization", exp); err != nil || used {
		t.Fatalf("same jti at another htu: (%v, %v), want (false, nil)", used, err)
	}
	if _, err := pool.Exec(ctx, `update oauth_dpop_proofs set expires_at = now() - interval '1 second'`); err != nil {
		t.Fatalf("expire the proofs: %v", err)
	}
	if used, err := s.CheckAndSetDPoPProofUsed(ctx, "jti-1", "jkt", "", "POST", "https://broker.example/v1/oauth/token", exp); err != nil || used {
		t.Fatalf("an expired record: (%v, %v), want (false, nil)", used, err)
	}
}

// A DPoP proof the replay table cannot hold is ErrUnstorableText and records nothing: a jti holding
// a control character (PostgreSQL stores no U+0000 in text), and a jti and htu longer together than
// the store's bound of 2,048 bytes (the primary key's btree takes no tuple over 2,704). A key of
// exactly 2,048 bytes is recorded. The htu is random text (rand.Text), which PostgreSQL cannot
// compress inside the index row.
//
// Controls in store.go: each arm of the guard dropped (the NUL fails the insert with SQLSTATE
// 22021, and the long key with SQLSTATE 54000, neither ErrUnstorableText).
func TestADPoPProofTheTableCannotHoldIsRefusedBeforeTheWrite(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	exp := time.Now().Add(time.Minute)
	const jti = "a-jti-of-the-library's-length"
	htu := func(total int) string {
		path := "https://broker.example/v1/oauth/token/"
		for len(jti)+len(path) < total {
			path += rand.Text()
		}
		return path[:total-len(jti)]
	}
	if used, err := s.CheckAndSetDPoPProofUsed(ctx, jti, "jkt", "", "POST", htu(2048), exp); err != nil || used {
		t.Fatalf("a proof of jti and htu 2,048 bytes together: (%v, %v), want (false, nil)", used, err)
	}
	for name, refused := range map[string][2]string{
		"a jti holding U+0000":         {"a-jti-with-a-\x00-in-it", "https://broker.example/v1/oauth/token"},
		"a jti holding U+001F":         {"a-jti-with-a-\x1f-in-it", "https://broker.example/v1/oauth/token"},
		"a jti and htu of 2,049 bytes": {jti, htu(2049)},
		"a jti and htu of 3,000 bytes": {jti, htu(3000)},
	} {
		if used, err := s.CheckAndSetDPoPProofUsed(ctx, refused[0], "jkt", "", "POST", refused[1], exp); !errors.Is(err, oauthstore.ErrUnstorableText) || used {
			t.Errorf("%s: (%v, %v), want (false, ErrUnstorableText)", name, used, err)
		}
	}
	var recorded int
	if err := pool.QueryRow(ctx, `select count(*) from oauth_dpop_proofs`).Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("the table holds %d proofs, %v; want only the 2,048-byte one", recorded, err)
	}
}

func TestADPoPNonceIsValidUntilItExpires(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	if err := s.CreateDPoPNonce(ctx, "live", time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("CreateDPoPNonce: %v", err)
	}
	if err := s.CreateDPoPNonce(ctx, "stale", time.Now().Add(-time.Second)); err != nil {
		t.Fatalf("CreateDPoPNonce: %v", err)
	}
	for nonce, want := range map[string]bool{"live": true, "stale": false, "unknown": false} {
		valid, err := s.IsDPoPNonceValid(ctx, nonce)
		if err != nil || valid != want {
			t.Errorf("IsDPoPNonceValid(%q) = (%v, %v), want (%v, nil)", nonce, valid, err, want)
		}
	}
}

// TestSweepDeletesOnlySpentState pins each of Sweep's rules against a row it must delete and one
// it must keep.
func TestSweepDeletesOnlySpentState(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	for _, q := range []string{
		`insert into oauth_device_codes (signature, user_code_signature, request, expires_at) values
			('device-long-gone', 'u1', '{}', now() - interval '2 hours'),
			('device-just-expired', 'u2', '{}', now() - interval '30 minutes'),
			('device-live', 'u3', '{}', now() + interval '10 minutes')`,
		`insert into oauth_dpop_proofs (jti, htu, expires_at) values ('proof-expired', 'h', now() - interval '1 second'), ('proof-live', 'h', now() + interval '1 minute')`,
		`insert into oauth_dpop_nonces (nonce, expires_at) values ('nonce-expired', now() - interval '1 second'), ('nonce-live', now() + interval '1 minute')`,
		`insert into oauth_access_tokens (signature, request_id, request, expires_at) values
			('access-expired', 'r', '{}', now() - interval '1 second'), ('access-live', 'r', '{}', now() + interval '1 hour')`,
		`insert into oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint) values
			('narrowed-expired', 'n', '{}', now() - interval '1 second', 'k'), ('narrowed-live', 'n', '{}', now() + interval '1 hour', 'k')`,
		// rotated: its old token's grace passed, its newest is live, so all of it stays.
		// revoked: every row inactive. lapsed: every row past its expiry. spent: its only token's
		// grace passed with no successor. retrying: its only token is inside its grace.
		`insert into oauth_refresh_tokens (signature, request_id, request, active, grace_until, expires_at) values
			('rotated-old', 'rotated', '{}', true, now() - interval '1 second', now() + interval '1 day'),
			('rotated-new', 'rotated', '{}', true, null, now() + interval '1 day'),
			('revoked-old', 'revoked', '{}', false, now() - interval '1 second', now() + interval '1 day'),
			('revoked-new', 'revoked', '{}', false, null, now() + interval '1 day'),
			('lapsed-1', 'lapsed', '{}', true, null, now() - interval '1 second'),
			('spent-1', 'spent', '{}', true, now() - interval '1 second', now() + interval '1 day'),
			('retrying-1', 'retrying', '{}', true, now() + interval '30 seconds', now() + interval '1 day')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if err := s.Sweep(ctx); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	for table, want := range map[string]string{
		"select string_agg(signature, ',' order by signature) from oauth_device_codes":           "device-just-expired,device-live",
		"select string_agg(jti, ',' order by jti) from oauth_dpop_proofs":                        "proof-live",
		"select string_agg(nonce, ',' order by nonce) from oauth_dpop_nonces":                    "nonce-live",
		"select string_agg(signature, ',' order by signature) from oauth_access_tokens":          "access-live",
		"select string_agg(signature, ',' order by signature) from oauth_narrowed_access_tokens": "narrowed-live",
		"select string_agg(signature, ',' order by signature) from oauth_refresh_tokens":         "retrying-1,rotated-new,rotated-old",
	} {
		var got string
		if err := pool.QueryRow(ctx, table).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q (%v), want %q", table, got, err, want)
		}
	}
}

// TestSweepKeepsASessionBindingRenewedWhileDeleteWaits makes Sweep select the committed,
// expired version before the claimant commits a fresh hold on the same name.
func TestSweepKeepsASessionBindingRenewedWhileDeleteWaits(t *testing.T) {
	url := storetest.URL(t, "pool_max_conns=3", "default_query_exec_mode=cache_statement")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pool, err := testpool.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	s := oauthstore.New(pool)

	var now time.Time
	var isolation string
	if err := pool.QueryRow(ctx, `select now(), current_setting('default_transaction_isolation')`).Scan(&now, &isolation); err != nil {
		t.Fatal(err)
	}
	if isolation != "read committed" {
		t.Fatalf("default transaction isolation = %q, want read committed", isolation)
	}
	const renewed, stale, holder = "sweep-renewed", "sweep-stale", "person:holder@example.test"
	oldStart := now.Add(-48 * time.Hour)
	tag, err := pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at, bound_at)
		values ($1, $3, $4, $6), ($2, $3, $5, $6)`, renewed, stale, holder, now.Add(-2*time.Hour), now.Add(-time.Hour), oldStart)
	if err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("seed two expired session bindings: inserted %d, error %v", tag.RowsAffected(), err)
	}

	renewal, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = renewal.Rollback(rollbackCtx)
	}()
	tokenExpiry := now.Add(time.Hour)
	take, err := s.BindExchangeSession(oauthstore.WithTx(ctx, renewal), oauthstore.ExchangeClaim{
		Session: renewed, Principal: holder, Expires: tokenExpiry,
	})
	if err != nil || take.BoundAt == nil || !take.BoundAt.After(oldStart) {
		t.Fatalf("reclaim the lapsed binding with a new start: bound_at=%v, error %v", take.BoundAt, err)
	}
	const bindingRow = `select to_jsonb(b)::text, bound_at, expires_at
		from oauth_session_bindings b where session = $1`
	var wantRow string
	var wantStart, wantExpiry time.Time
	if err := renewal.QueryRow(ctx, bindingRow, renewed).Scan(&wantRow, &wantStart, &wantExpiry); err != nil {
		t.Fatalf("read the uncommitted renewal: %v", err)
	}
	if !wantStart.Equal(*take.BoundAt) || !wantExpiry.Equal(tokenExpiry.Add(oauthstore.SessionRetention)) {
		t.Fatalf("renewal wrote bound_at=%s and expires_at=%s; want %s and %s",
			wantStart, wantExpiry, take.BoundAt, tokenExpiry.Add(oauthstore.SessionRetention))
	}

	var deleteSQL string
	for _, q := range oauthstore.SweepStatements() {
		if q.What == "session bindings" {
			deleteSQL = q.SQL
			break
		}
	}
	if deleteSQL == "" {
		t.Fatal("Sweep has no session-binding DELETE to observe")
	}
	holderPID := int32(renewal.Conn().PgConn().PID())
	done := make(chan error, 1)
	go func() { done <- s.Sweep(ctx) }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiterPID int32
		err := pool.QueryRow(ctx, `select a.pid from pg_stat_activity a
			where a.datname = current_database() and a.state = 'active' and a.query = $1
			and $2::int = any(pg_blocking_pids(a.pid))`, deleteSQL, holderPID).Scan(&waiterPID)
		if err == nil {
			t.Logf("observed the session-binding DELETE on backend %d blocked by renewal backend %d", waiterPID, holderPID)
			break
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("observe the session-binding DELETE blocked by renewal backend %d: %v", holderPID, err)
		}
		select {
		case err := <-done:
			t.Fatalf("Sweep returned before its session-binding DELETE waited: %v", err)
		case <-ctx.Done():
			t.Fatalf("session-binding DELETE never observed waiting on renewal backend %d: %v", holderPID, ctx.Err())
		case <-ticker.C:
		}
	}
	if err := renewal.Commit(ctx); err != nil {
		t.Fatalf("commit the renewal while Sweep waits: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Sweep after renewal committed: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("Sweep did not finish after renewal committed: %v", ctx.Err())
	}

	var staleExists bool
	if err := pool.QueryRow(ctx, `select exists(select 1 from oauth_session_bindings where session = $1)`, stale).Scan(&staleExists); err != nil || staleExists {
		t.Fatalf("unrenewed expired session binding remains=%t, error %v; want deleted", staleExists, err)
	}
	t.Log("Sweep deleted the unrenewed expired session binding")
	var gotRow string
	var gotStart *time.Time
	var gotExpiry time.Time
	err = pool.QueryRow(ctx, bindingRow, renewed).Scan(&gotRow, &gotStart, &gotExpiry)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("Sweep deleted the renewed session binding")
	}
	if err != nil {
		t.Fatalf("read the renewed binding after Sweep: %v", err)
	}
	if gotStart == nil || !gotStart.Equal(wantStart) {
		t.Errorf("Sweep changed bound_at from %s to %v", wantStart, gotStart)
	}
	if gotRow != wantRow {
		t.Errorf("Sweep changed the renewed binding: got %s, want %s", gotRow, wantRow)
	}
}

// TestSweepDeletesABacklogOfSeveralBatches: a backlog of several batches, within the per-call cap,
// is all deleted in one Sweep, and a live family survives it.
func TestSweepDeletesABacklogOfSeveralBatches(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	oauthstore.SetSweepBatch(t, 3)
	for _, q := range []string{
		`insert into oauth_device_codes (signature, user_code_signature, request, expires_at)
			select 'd'||i, 'u'||i, '{}', now() - interval '2 hours' from generate_series(1, 10) i`,
		`insert into oauth_dpop_proofs (jti, htu, expires_at) select 'p'||i, 'h', now() - interval '1 second' from generate_series(1, 10) i`,
		`insert into oauth_dpop_nonces (nonce, expires_at) select 'n'||i, now() - interval '1 second' from generate_series(1, 10) i`,
		`insert into oauth_access_tokens (signature, request_id, request, expires_at) select 'a'||i, 'r', '{}', now() - interval '1 second' from generate_series(1, 10) i`,
		`insert into oauth_refresh_tokens (signature, request_id, request, active, expires_at)
			select 'f'||i||'-'||j, 'family-'||i, '{}', false, now() + interval '1 day' from generate_series(1, 10) i, generate_series(1, 2) j`,
		`insert into oauth_refresh_tokens (signature, request_id, request, expires_at) values ('live', 'live', '{}', now() + interval '1 day')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if err := s.Sweep(ctx); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	var left string
	if err := pool.QueryRow(ctx, `select concat_ws(',', (select count(*) from oauth_device_codes), (select count(*) from oauth_dpop_proofs),
		(select count(*) from oauth_dpop_nonces), (select count(*) from oauth_access_tokens), (select string_agg(signature, ',') from oauth_refresh_tokens))`).Scan(&left); err != nil || left != "0,0,0,0,live" {
		t.Fatalf("rows left after the sweep = %q (%v), want 0,0,0,0,live", left, err)
	}
}

// TestSweepWorkIsBoundedPerCall: one Sweep runs at most sweepMaxBatches batches of each kind and
// leaves the rest to the next; a refresh token family larger than a batch is deleted row by row
// over several Sweeps, and a live family is never touched.
func TestSweepWorkIsBoundedPerCall(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	oauthstore.SetSweepBatch(t, 3)
	oauthstore.SetSweepMaxBatches(t, 2)
	for _, q := range []string{
		`insert into oauth_dpop_proofs (jti, htu, expires_at) select 'p'||i, 'h', now() - interval '1 second' from generate_series(1, 10) i`,
		`insert into oauth_refresh_tokens (signature, request_id, request, active, expires_at)
			select 'dead-'||i, 'dead', '{}', false, now() + interval '1 day' from generate_series(1, 10) i`,
		`insert into oauth_refresh_tokens (signature, request_id, request, active, grace_until, expires_at)
			select 'live-'||i, 'live', '{}', true, now() - interval '1 second', now() + interval '1 day' from generate_series(1, 4) i`,
		`insert into oauth_refresh_tokens (signature, request_id, request, expires_at) values ('live-newest', 'live', '{}', now() + interval '1 day')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	left := func() (proofs, dead, live int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select (select count(*) from oauth_dpop_proofs), (select count(*) from oauth_refresh_tokens where request_id = 'dead'),
			(select count(*) from oauth_refresh_tokens where request_id = 'live')`).Scan(&proofs, &dead, &live); err != nil {
			t.Fatalf("count: %v", err)
		}
		return proofs, dead, live
	}
	for i, want := range [][3]int{{4, 4, 5}, {0, 0, 5}} {
		if err := s.Sweep(ctx); err != nil {
			t.Fatalf("Sweep %d: %v", i+1, err)
		}
		if p, d, l := left(); [3]int{p, d, l} != want {
			t.Fatalf("after Sweep %d: %d proofs, %d dead-family and %d live-family rows, want %v", i+1, p, d, l, want)
		}
	}
}

// TestEverySweepStatementHasAnIndexPath: each of Sweep's statements reads a bounded set of rows
// through an index, so a pass's work is its batch however many rows the table holds. A statement
// that picks its batch does so with one index scan cut off by its LIMIT: nothing under the Limit
// gathers, merges, dedupes or sorts rows before it cuts. The seeded tables are small enough that
// the planner would pick a sequential or bitmap scan (which reads every match, then sorts) on its
// own, so the plan is read with both priced out: one that remains has no index to use.
func TestEverySweepStatementHasAnIndexPath(t *testing.T) {
	ctx := context.Background()
	_, pool := newStore(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off; set local enable_bitmapscan = off`); err != nil {
		t.Fatal(err)
	}
	type node struct {
		NodeType string `json:"Node Type"`
		Plans    []node `json:"Plans"`
	}
	var walk func(n node, visit func(node))
	walk = func(n node, visit func(node)) {
		visit(n)
		for _, c := range n.Plans {
			walk(c, visit)
		}
	}
	for _, q := range oauthstore.SweepStatements() {
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (format json) "+q.SQL, q.Args...).Scan(&raw); err != nil {
			t.Fatalf("explain %s: %v", q.What, err)
		}
		var plans []struct{ Plan node }
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("explain %s: %v in %s", q.What, err, raw)
		}
		limits := 0
		walk(plans[0].Plan, func(n node) {
			if n.NodeType == "Seq Scan" {
				t.Errorf("sweeping %s reads a table whole:\n%s", q.What, raw)
			}
			if n.NodeType != "Limit" {
				return
			}
			limits++
			indexed := false
			for _, c := range n.Plans {
				walk(c, func(m node) {
					switch m.NodeType {
					case "Aggregate", "Append", "Merge Append", "Unique", "Sort", "Incremental Sort", "SetOp", "Hash", "Materialize":
						t.Errorf("sweeping %s runs %s under its Limit:\n%s", q.What, m.NodeType, raw)
					case "Index Scan", "Index Only Scan":
						indexed = true
					}
				})
			}
			if !indexed {
				t.Errorf("sweeping %s has no index scan under its Limit:\n%s", q.What, raw)
			}
		})
		if q.PicksBatch && limits == 0 {
			t.Errorf("sweeping %s has no Limit:\n%s", q.What, raw)
		}
	}
}

// TestSweepExaminesALiveFamilyOncePerPass: the refresh sweep walks the table with a cursor, so a
// tick examines rows the last tick did not, a live family's rows are read once per pass over the
// table rather than every tick, and a family that dies after the cursor passed its rows loses
// them on the next pass.
func TestSweepExaminesALiveFamilyOncePerPass(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	oauthstore.SetSweepBatch(t, 3)
	oauthstore.SetSweepMaxBatches(t, 1)
	if _, err := pool.Exec(ctx, `insert into oauth_refresh_tokens (signature, request_id, request, active, grace_until, expires_at)
		select 'live-'||i, 'live', '{}'::jsonb, true, now() - interval '1 second', now() + interval '1 day' from generate_series(1, 6) i
		union all select 'live-newest', 'live', '{}'::jsonb, true, null, now() + interval '2 days'`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := s.Sweep(ctx); err != nil {
		t.Fatalf("Sweep 1: %v", err)
	}
	// Sweep 1 examined live-1 to live-3 and kept them; the family dies now.
	if _, err := pool.Exec(ctx, `update oauth_refresh_tokens set active = false where request_id = 'live'`); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	for i, want := range []int{4, 3, 0} {
		if err := s.Sweep(ctx); err != nil {
			t.Fatalf("Sweep %d: %v", i+2, err)
		}
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from oauth_refresh_tokens`).Scan(&n); err != nil || n != want {
			t.Fatalf("after Sweep %d: %d rows (%v), want %d", i+2, n, err, want)
		}
	}
}

func TestTheSecretIsCreatedOnceAndKept(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	first, err := s.Secret(ctx)
	if err != nil {
		t.Fatalf("Secret: %v", err)
	}
	second, err := s.Secret(ctx)
	if err != nil {
		t.Fatalf("Secret again: %v", err)
	}
	if len(first) != 32 || !bytes.Equal(first, second) {
		t.Fatalf("secrets %x and %x, want the same 32 bytes", first, second)
	}
}

func TestAuthorizeCodeSessionsAreRefused(t *testing.T) {
	s, _ := newStore(t)
	if err := s.CreateAuthorizeCodeSession(context.Background(), "code", tokenRequest(t, s, "request-1", "")); !errors.Is(err, oauth2.ErrInvalidRequest) {
		t.Fatalf("CreateAuthorizeCodeSession = %v, want ErrInvalidRequest", err)
	}
}

// TestTheProviderHasThreeClientsAndNoOther: the helper logging a machine in, the caller
// exchanging a subject token, and the issuer asserting a signed-in person, each with the grants
// and the client type it is registered with, and nothing else.
func TestTheProviderHasThreeClientsAndNoOther(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	for _, c := range []struct {
		name   string
		id     string
		public bool
		grant  oauth2.GrantType
	}{
		{name: "the machine login's helper", id: oauthwire.ClientID, public: true, grant: oauth2.GrantTypeDeviceCode},
		{name: "the exchanging caller", id: oauthwire.ExchangeClientID, grant: oauth2.GrantTypeTokenExchange},
	} {
		t.Run(c.name, func(t *testing.T) {
			client, err := s.GetClient(ctx, c.id)
			if err != nil || client.GetID() != c.id {
				t.Fatalf("GetClient(%q) = (%#v, %v)", c.id, client, err)
			}
			if client.IsPublic() != c.public {
				t.Errorf("GetClient(%q).IsPublic() = %v, want %v", c.id, client.IsPublic(), c.public)
			}
			if !client.GetGrantTypes().Has(string(c.grant)) {
				t.Errorf("GetClient(%q) holds the grants %v, want %s among them", c.id, client.GetGrantTypes(), c.grant)
			}
			if _, ok := client.(rfc8693.Client); !ok {
				t.Errorf("GetClient(%q) = %T, which the token exchange cannot read", c.id, client)
			}
		})
	}
	if _, err := s.GetClient(ctx, "someone-else"); !errors.Is(err, oauth2.ErrNotFound) {
		t.Fatalf("GetClient(other) = %v, want ErrNotFound", err)
	}
}

// TestTheExchangeClientIsConfidentialAndNarrow: the library refuses a public client at the
// token-exchange grant, so that client must never read as public; it may present exactly the
// registered subject kinds, ask for an access token or the proxy placeholder and nothing else,
// and present the machine's Google identity token or a daemon's broker access token as actor.
// The handlers enforce the allowed subject/actor pairs. Only it may exchange a machine login's
// token, and external authorization decides delegation where the subject has no may_act.
func TestTheExchangeClientIsConfidentialAndNarrow(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	// What the provider sets from its identity registry (identity.Registry.TokenTypeNames), as
	// oauth.New does before the exchange serves.
	s.ExchangeTypes([]string{
		oauthwire.SubjectTokenTypeKubernetes, oauthwire.SubjectTokenTypeGitHub,
		oauthwire.SubjectTokenTypeGoogle, oauthwire.SubjectTokenTypePerson,
	}, []string{oauthwire.ActorTokenTypeMachine})
	client, err := s.GetClient(ctx, oauthwire.ExchangeClientID)
	if err != nil {
		t.Fatalf("GetClient: %v", err)
	}
	exchanger, ok := client.(rfc8693.Client)
	if !ok {
		t.Fatalf("the exchange client is %T, which the token exchange cannot read", client)
	}
	if client.IsPublic() {
		t.Error("the exchange client reads as public, which the token-exchange grant refuses")
	}
	for _, c := range []struct {
		name       string
		got, want  []string
		wantNoMore bool
	}{
		{name: "subject token types", got: exchanger.GetSupportedSubjectTokenTypes(),
			want: []string{
				oauthwire.SubjectTokenTypeKubernetes, oauthwire.SubjectTokenTypeGitHub,
				oauthwire.SubjectTokenTypeGoogle, oauthwire.SubjectTokenTypePerson,
				"urn:ietf:params:oauth:token-type:access_token",
				oauthwire.SubjectTokenTypeRegisteredSession,
			}},
		{name: "requested token types", got: exchanger.GetSupportedRequestTokenTypes(),
			want: []string{"urn:ietf:params:oauth:token-type:access_token", oauthwire.TokenTypeProxyPlaceholder}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !slices.Equal(c.got, c.want) {
				t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
			}
		})
	}
	if got := exchanger.GetSupportedActorTokenTypes(); !slices.Equal(got, []string{oauthwire.ActorTokenTypeMachine, oauthwire.SubjectTokenTypeAccessToken}) {
		t.Errorf("actor token types = %v, want the machine's Google identity token and a daemon's broker access token", got)
	}
	if !exchanger.GetAllowActorTokenWithoutMayAct() {
		t.Error("the exchange client refuses a delegation whose subject token carries no may_act, which is every person's Google ID token")
	}
	machine, err := s.GetClient(ctx, oauthwire.ClientID)
	if err != nil {
		t.Fatalf("GetClient: %v", err)
	}
	for _, c := range []struct {
		name  string
		asked oauth2.Client
		want  bool
	}{
		{name: "the exchange client", asked: client, want: true},
		{name: "the asserting issuer", asked: machine},
	} {
		t.Run("a machine login's token is exchanged by "+c.name, func(t *testing.T) {
			if got := machine.(rfc8693.Client).GetTokenExchangePermitted(c.asked, nil); got != c.want {
				t.Errorf("GetTokenExchangePermitted(%s) = %v, want %v", c.name, got, c.want)
			}
		})
	}
}

// A transaction the caller passes with WithTx spans the store's writes, and the library's own
// BeginTX/Commit inside it neither nests a transaction nor commits the caller's.
func TestBeginTXJoinsTheCallersTransaction(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	inner, err := s.BeginTX(oauthstore.WithTx(ctx, tx))
	if err != nil {
		t.Fatalf("BeginTX: %v", err)
	}
	if err := s.CreateRefreshTokenSession(inner, "refresh-1", "", tokenRequest(t, s, "request-1", newCredential(t, pool))); err != nil {
		t.Fatalf("CreateRefreshTokenSession: %v", err)
	}
	if err := s.Commit(inner); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if _, err := s.GetRefreshTokenSession(ctx, "refresh-1", nil); !errors.Is(err, oauth2.ErrNotFound) {
		t.Fatalf("outside the caller's transaction before it commits = %v, want ErrNotFound", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("the caller's rollback: %v", err)
	}
	if _, err := s.GetRefreshTokenSession(ctx, "refresh-1", nil); !errors.Is(err, oauth2.ErrNotFound) {
		t.Fatalf("after the caller rolled back = %v, want ErrNotFound", err)
	}

	owned, err := s.BeginTX(ctx)
	if err != nil {
		t.Fatalf("BeginTX without a transaction: %v", err)
	}
	if err := s.CreateRefreshTokenSession(owned, "refresh-2", "", tokenRequest(t, s, "request-2", newCredential(t, pool))); err != nil {
		t.Fatalf("CreateRefreshTokenSession: %v", err)
	}
	if err := s.Commit(owned); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if _, err := s.GetRefreshTokenSession(ctx, "refresh-2", nil); err != nil {
		t.Fatalf("after BeginTX's own commit = %v, want it stored", err)
	}
}
