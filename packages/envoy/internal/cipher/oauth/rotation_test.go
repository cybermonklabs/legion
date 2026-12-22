// rotation_test.go drives the provider across a rotation of its issuer key ring
// (oauthstore.Store.ActivateIssuerKey): what each entry issues, verifies and refuses under the key
// that signs now and under the keys a rotation replaced, until the last of those retires.
package oauth_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rotate adds a key to f's ring, makes it eligible at once in place of its 2 minutes, and
// activates it through f's own store, as if f's broker ran the activation, so f's next request
// reads the new ring. It answers the new key's id.
func (f *fixture) rotate(t *testing.T) string {
	t.Helper()
	return rotateThrough(t, f, f.store)
}

// rotateThrough is rotate with the activation run through the store through, which may be one
// no broker serves from, as `cipherd issuer-keys activate` runs it: a broker on f's database then
// goes on with the ring it holds until its next read.
func rotateThrough(t *testing.T, f *fixture, through *oauthstore.Store) string {
	t.Helper()
	ctx := context.Background()
	id, err := through.AddIssuerKey(ctx)
	if err != nil {
		t.Fatalf("AddIssuerKey: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `update oauth_issuer_keys set eligible_at = clock_timestamp() where id = $1`, id); err != nil {
		t.Fatalf("make the staged key eligible: %v", err)
	}
	if err := through.ActivateIssuerKey(ctx, id); err != nil {
		t.Fatalf("ActivateIssuerKey: %v", err)
	}
	return id
}

// issuerKey is the state and verify_until of the ring's key id.
func (f *fixture) issuerKey(t *testing.T, id string) (string, pgtype.Timestamptz) {
	t.Helper()
	var state string
	var until pgtype.Timestamptz
	if err := f.pool.QueryRow(context.Background(), `select state, verify_until from oauth_issuer_keys where id = $1`, id).Scan(&state, &until); err != nil {
		t.Fatalf("read issuer key %s: %v", id, err)
	}
	return state, until
}

// secretOf is the secret of the ring's key id.
func (f *fixture) secretOf(t *testing.T, id string) []byte {
	t.Helper()
	var secret []byte
	if err := f.pool.QueryRow(context.Background(), `select secret from oauth_issuer_keys where id = $1`, id).Scan(&secret); err != nil {
		t.Fatalf("read issuer key %s's secret: %v", id, err)
	}
	return secret
}

// hmacOf is the library's HMAC-SHA512/256 of data keyed by the first 32 bytes of secret, in
// unpadded base64url: the signature half of a token it generates over the token's key half, and a
// user code's signature over the code.
func hmacOf(secret, data []byte) string {
	mac := hmac.New(sha512.New512_256, secret[:32])
	mac.Write(data)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// signerOf is the id of the ring key whose secret token's signature half is the HMAC under, read
// from the token itself and not from any row, or "" for none.
func (f *fixture) signerOf(t *testing.T, token string) string {
	t.Helper()
	keyHalf, signature, ok := strings.Cut(token, ".")
	if !ok {
		t.Fatalf("%q is no opaque token of the broker's", token)
	}
	raw, err := base64.RawURLEncoding.DecodeString(keyHalf)
	if err != nil {
		t.Fatalf("decode the token's key half: %v", err)
	}
	rows, err := f.pool.Query(context.Background(), `select id, secret from oauth_issuer_keys where secret is not null`)
	if err != nil {
		t.Fatalf("read the ring's keys: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var secret []byte
		if err := rows.Scan(&id, &secret); err != nil {
			t.Fatalf("read the ring's keys: %v", err)
		}
		if hmacOf(secret, raw) == signature {
			return id
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the ring's keys: %v", err)
	}
	return ""
}

// deviceTokens runs a device login with key, approved naming credential, to its first pair, and
// answers its access and refresh tokens.
func (f *fixture) deviceTokens(t *testing.T, key *ecdsa.PrivateKey, credential string) (string, string) {
	t.Helper()
	deviceCode, userCode := f.authorize(t, key)
	if err := f.provider.ApproveDevice(context.Background(), userCode, true, oauthwire.Claims{CredentialID: credential}); err != nil {
		t.Fatalf("ApproveDevice: %v", err)
	}
	status, body := f.poll(t, deviceCode, key)
	access, _ := body["access_token"].(string)
	refresh, _ := body["refresh_token"].(string)
	if status != http.StatusOK || access == "" || refresh == "" {
		t.Fatalf("token = %d %v, want 200 and a token pair", status, body)
	}
	return access, refresh
}

// endRefreshTokens moves every stored refresh token's expiry, its row's and its session's, a
// second into the past, as the refresh lifetime running out does.
func (f *fixture) endRefreshTokens(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `update oauth_refresh_tokens set expires_at = now() - interval '1 second',
		request = jsonb_set(request, '{session,expires_at,refresh_token}', to_jsonb(now() - interval '1 second'))`); err != nil {
		t.Fatalf("end the refresh tokens: %v", err)
	}
}

// TestEveryIssuerCredentialStoreHonorsTheGenerationFence drives each provider entry that issues a
// credential on a broker that read its ring before an activation elsewhere, as one broker reads it
// while `cipherd issuer-keys activate` runs beside it: the device authorization, a device code's
// redemption, a refresh, a token exchange, and the direct mint of a minted grant's token
// (MintGrantToken, which requests.Machine reaches through MintedTokens). Each is refused as a
// server error and stores nothing: no device code, no access or refresh token, and the presented
// refresh token not rotated. The refused refresh spent its DPoP proof, and the provider did not
// send it again: the same request sent again is refused for that proof. Once the refusing broker
// has read the new ring, a new request with a new proof is served, and so is every entry on a
// broker that read the ring after the activation, each credential signed by the new key. Control:
// without the fence each stale entry stores a credential under the replaced key. The store's own
// writers are inventoried by oauthstore's test of the same name.
func TestEveryIssuerCredentialStoreHonorsTheGenerationFence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	loginKey, deviceKey, podKey := newKey(t), newKey(t), newKey(t)
	refreshToken := f.login(t, loginKey)
	deviceCode, userCode := f.authorize(t, deviceKey)
	if err := f.provider.ApproveDevice(ctx, userCode, true, oauthwire.Claims{CredentialID: f.newCredential(t)}); err != nil {
		t.Fatalf("ApproveDevice: %v", err)
	}
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	// One broker for each entry, each holding the ring as it stood before the activation.
	stale := map[string]*exchangeFixture{}
	for _, entry := range []string{"device authorization", "device code", "refresh", "exchange", "mint"} {
		broker := f.replica(t)
		if _, err := broker.provider.IntrospectAs(ctx, "a.ring-read", testReader); err != nil {
			t.Fatalf("the %s broker's first ring read: %v", entry, err)
		}
		stale[entry] = broker
	}
	id := rotateThrough(t, f.fixture, oauthstore.New(f.pool))
	access, refresh, devices := f.count(t, "oauth_access_tokens"), f.count(t, "oauth_refresh_tokens"), f.count(t, "oauth_device_codes")

	refused := func(t *testing.T, entry string, status int, body map[string]any) {
		t.Helper()
		if status != http.StatusInternalServerError || body["error"] != "server_error" {
			t.Errorf("the %s on a broker whose ring an activation replaced = %d %v, want 500 server_error", entry, status, body)
		}
	}
	status, _, body := stale["device authorization"].post(t, "/device_authorization", url.Values{
		"client_id": {oauthwire.ClientID}, "scope": {"machine"}, "dpop_jkt": {thumbprint(t, newKey(t))},
	}, nil)
	refused(t, "device authorization", status, body)
	status, body = stale["device code"].poll(t, deviceCode, deviceKey)
	refused(t, "device code's redemption", status, body)
	refreshing := stale["refresh"]
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}, "client_id": {oauthwire.ClientID}}
	spent := http.Header{"DPoP": {dpopProof(t, loginKey, refreshing.url+"/token")}}
	proofs := f.count(t, "oauth_dpop_proofs")
	status, body = refreshing.postWithHeaders(t, form, spent)
	refused(t, "refresh", status, body)
	if n := f.count(t, "oauth_dpop_proofs"); n != proofs+1 {
		t.Fatalf("%d DPoP proofs recorded after the refused refresh, want %d: the refused refresh spent its proof, once", n, proofs+1)
	}
	status, body = stale["exchange"].exchange(t, exchangeForm(stale["exchange"].podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), podKey)
	refused(t, "token exchange", status, body)
	var staleMint *oauthstore.IssuerGenerationError
	if _, err := stale["mint"].provider.MintGrantToken(ctx, mintedGrant("test-scope", time.Now().Add(15*time.Minute)), thumbprint(t, podKey)); !errors.As(err, &staleMint) || !staleMint.Stale {
		t.Errorf("the mint of a minted grant's token on a broker whose ring an activation replaced = %v, want a stale *oauthstore.IssuerGenerationError", err)
	}

	if a, r, d := f.count(t, "oauth_access_tokens"), f.count(t, "oauth_refresh_tokens"), f.count(t, "oauth_device_codes"); a != access || r != refresh || d != devices {
		t.Fatalf("after the refused entries: %d access tokens, %d refresh tokens and %d device codes, want the %d, %d and %d there were", a, r, d, access, refresh, devices)
	}
	_, signature, _ := strings.Cut(refreshToken, ".")
	var redeemable bool
	if err := f.pool.QueryRow(ctx, `select active and grace_until is null from oauth_refresh_tokens where signature = $1`, signature).Scan(&redeemable); err != nil || !redeemable {
		t.Fatalf("the refused refresh's presented token is active and never rotated = %t, %v; want true", redeemable, err)
	}

	// The refusing broker reads the new ring once its fence saw it replaced.
	signer := f.secretOf(t, id)
	testwait.Eventually(t, "the refusing broker to read the ring the activation committed", func() bool {
		pinned, err := refreshing.store.PinIssuer(ctx)
		if err != nil {
			return false
		}
		secret, err := oauthstore.IssuerSecret(pinned)
		return err == nil && bytes.Equal(secret, signer)
	})
	if status, body := refreshing.postWithHeaders(t, form, spent); status != http.StatusBadRequest || body["error"] != "invalid_dpop_proof" {
		t.Fatalf("the refused refresh sent again with its spent proof = %d %v, want invalid_dpop_proof", status, body)
	}
	status, body = refreshing.refresh(t, refreshToken, loginKey)
	if renewed, _ := body["access_token"].(string); status != http.StatusOK || f.signerOf(t, renewed) != id {
		t.Fatalf("the refresh with a new proof = %d %v, want 200 and an access token signed by %s", status, body, id)
	}

	fresh := f.replica(t)
	status, body = fresh.poll(t, deviceCode, deviceKey)
	if issued, _ := body["access_token"].(string); status != http.StatusOK || f.signerOf(t, issued) != id {
		t.Fatalf("the device code redeemed on a broker that read the new ring = %d %v, want 200 and an access token signed by %s", status, body, id)
	}
	if status, _, body := fresh.post(t, "/device_authorization", url.Values{
		"client_id": {oauthwire.ClientID}, "scope": {"machine"}, "dpop_jkt": {thumbprint(t, newKey(t))},
	}, nil); status != http.StatusOK {
		t.Fatalf("a device authorization on a broker that read the new ring = %d %v, want 200", status, body)
	}
	exchanged := fresh.exchanged(t, exchangeForm(fresh.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), podKey)
	minted, err := fresh.provider.MintGrantToken(ctx, mintedGrant("test-scope", time.Now().Add(15*time.Minute)), thumbprint(t, podKey))
	if err != nil {
		t.Fatalf("MintGrantToken on a broker that read the new ring: %v", err)
	}
	for name, token := range map[string]string{"exchanged token": exchanged, "minted token": minted} {
		if got := f.signerOf(t, token); got != id {
			t.Errorf("the %s is signed by %q, want the activated key %s", name, got, id)
		}
	}
}

// TestARotatedSecretKeepsLiveAccessAndRefreshTokens: on a broker whose refresh tokens live 60 s
// and whose access tokens and device codes live 900 s, a rotation ends no live credential of the
// key it replaces. Right after the activation a machine login's access token and a pod's, both
// signed by the old key, introspect live, and a refresh token the old key signed refreshes, its
// new pair signed by the new key. 120 s after the activation, when every refresh token issued
// before it has expired and the machine login's launcher credential has lapsed, the old key still
// verifies until the later of the two access tokens' expiries, not 60 s after the activation, and
// both tokens still introspect live: the pod's token names no launcher credential at all, and an
// ordinary access token's life is its own. The expired refresh token is refused. Control: a
// retirement counted from refresh tokens alone retires the old key here, and both access tokens
// then introspect not live.
func TestARotatedSecretKeepsLiveAccessAndRefreshTokens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newExchangeFixture(t, func(c *oauth.Config) {
		c.RefreshLifetime, c.AccessLifetime, c.DeviceLifetime = time.Minute, 15*time.Minute, 15*time.Minute
	})
	watchedKey, refreshedKey, podKey := newKey(t), newKey(t), newKey(t)
	credential := f.newCredential(t)
	machineAccess, expiring := f.deviceTokens(t, watchedKey, credential)
	refreshed := f.login(t, refreshedKey)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	pod := f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), podKey)
	id := f.rotate(t)

	live := []struct{ name, token string }{{"machine login's access token", machineAccess}, {"pod's access token", pod}}
	for _, c := range live {
		if answer := f.introspected(t, c.token); !answer.Active {
			t.Fatalf("right after the activation the %s introspects %+v, want live", c.name, answer)
		}
	}
	status, body := f.refresh(t, refreshed, refreshedKey)
	if renewed, _ := body["access_token"].(string); status != http.StatusOK || f.signerOf(t, renewed) != id {
		t.Fatalf("a refresh of the old key's refresh token right after the activation = %d %v, want 200 and an access token signed by %s", status, body, id)
	}

	// 120 s after the activation: every refresh token is past its 60 s, the new pair's too, and
	// the machine login's launcher credential has lapsed.
	f.endRefreshTokens(t)
	if _, err := f.pool.Exec(ctx, `update launcher_credentials set expires_at = now() - interval '1 second' where id = $1`, credential); err != nil {
		t.Fatalf("lapse the launcher credential: %v", err)
	}
	if err := f.store.RetireIssuerKeys(ctx); err != nil {
		t.Fatalf("RetireIssuerKeys: %v", err)
	}
	var latest time.Time
	if err := f.pool.QueryRow(ctx, `select max(expires_at) from oauth_access_tokens where signer_key_id = 'initial' and active`).Scan(&latest); err != nil {
		t.Fatal(err)
	}
	if state, until := f.issuerKey(t, "initial"); state != "verifying" || !until.Valid || !until.Time.Equal(latest) {
		t.Fatalf("120 s after the activation the old key is %s until %v, want verifying until its latest access token's expiry %s", state, until.Time, latest)
	}
	for _, c := range live {
		if answer := f.introspected(t, c.token); !answer.Active {
			t.Fatalf("120 s after the activation the %s introspects %+v, want live", c.name, answer)
		}
	}
	if status, body := f.refresh(t, expiring, watchedKey); status != http.StatusBadRequest || body["access_token"] != nil {
		t.Fatalf("a refresh of an expired refresh token the old key signed = %d %v, want 400 and no token", status, body)
	}
}

// TestApprovedOldDeviceCodeRedeemsAfterActivation: a device code the old key signed and a person
// approved before the activation is still redeemable after it. The retirement pass keeps the old
// key verifying until the code's own expiry, an approved code not yet redeemed counting as a
// pending one does, and the machine's next poll is answered a pair the new key signed. Once the
// code is redeemed nothing the old key signed is live, and the next pass retires it. Control: a
// retirement counted from refresh tokens alone retires the old key before the poll, and the poll
// is refused.
func TestApprovedOldDeviceCodeRedeemsAfterActivation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	key := newKey(t)
	deviceCode, userCode := f.authorize(t, key)
	if err := f.provider.ApproveDevice(ctx, userCode, true, oauthwire.Claims{CredentialID: f.newCredential(t)}); err != nil {
		t.Fatalf("ApproveDevice: %v", err)
	}
	id := f.rotate(t)
	if err := f.store.RetireIssuerKeys(ctx); err != nil {
		t.Fatalf("RetireIssuerKeys: %v", err)
	}
	var expires time.Time
	if err := f.pool.QueryRow(ctx, `select expires_at from oauth_device_codes`).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	if state, until := f.issuerKey(t, "initial"); state != "verifying" || !until.Valid || !until.Time.Equal(expires) {
		t.Fatalf("with an approved code not yet redeemed the old key is %s until %v, want verifying until the code's expiry %s", state, until.Time, expires)
	}
	status, body := f.poll(t, deviceCode, key)
	access, _ := body["access_token"].(string)
	refresh, _ := body["refresh_token"].(string)
	if status != http.StatusOK || f.signerOf(t, access) != id || f.signerOf(t, refresh) != id {
		t.Fatalf("the poll of the approved code after the activation = %d %v, want 200 and a pair signed by %s", status, body, id)
	}
	if err := f.store.RetireIssuerKeys(ctx); err != nil {
		t.Fatalf("RetireIssuerKeys: %v", err)
	}
	if state, _ := f.issuerKey(t, "initial"); state != "retired" {
		t.Fatalf("once the code was redeemed the old key is %s, want retired", state)
	}
}

// TestARotationKeepsPendingDeviceCodes: on a broker whose refresh and access tokens live 60 s, a
// device code the old key signed and nobody has decided yet outlives every token issued before the
// activation. Past the moment the last of those expired, the cutoff a retirement counted from
// refresh tokens would have set, the old key still verifies until the code's expiry. A person then
// approves the code, typed as they read it: both lookups of the approval find it under the old
// key, the provider's own and the library's user authorization, which is handed the code
// normalized as the provider matched it. The machine's poll is answered a pair the new key signed.
// Control: either lookup made under the signing key alone answers the code not found, and a
// retirement counted from refresh tokens alone has retired the key the code needs.
func TestARotationKeepsPendingDeviceCodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixtureWith(t, func(c *oauth.Config) { c.RefreshLifetime, c.AccessLifetime = time.Minute, time.Minute })
	f.login(t, newKey(t))
	key := newKey(t)
	deviceCode, userCode := f.authorize(t, key)
	id := f.rotate(t)
	// More than 60 s after the activation: the earlier login's tokens have all expired.
	f.endRefreshTokens(t)
	if _, err := f.pool.Exec(ctx, `update oauth_access_tokens set expires_at = now() - interval '1 second'`); err != nil {
		t.Fatalf("end the access tokens: %v", err)
	}
	if err := f.store.RetireIssuerKeys(ctx); err != nil {
		t.Fatalf("RetireIssuerKeys: %v", err)
	}
	var expires time.Time
	if err := f.pool.QueryRow(ctx, `select expires_at from oauth_device_codes where status = 0`).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	if state, until := f.issuerKey(t, "initial"); state != "verifying" || !until.Valid || !until.Time.Equal(expires) {
		t.Fatalf("past the old key's last refresh token, with a code pending, the key is %s until %v, want verifying until the code's expiry %s", state, until.Time, expires)
	}
	typed := strings.ToLower(strings.Replace(userCode, "-", " ", 1))
	if err := f.provider.ApproveDevice(ctx, typed, true, oauthwire.Claims{CredentialID: f.newCredential(t)}); err != nil {
		t.Fatalf("ApproveDevice of a code the old key signed, typed %q: %v", typed, err)
	}
	status, body := f.poll(t, deviceCode, key)
	if access, _ := body["access_token"].(string); status != http.StatusOK || f.signerOf(t, access) != id {
		t.Fatalf("the poll of the approved code = %d %v, want 200 and an access token signed by %s", status, body, id)
	}
}

// TestVisibleUserCodesAreUniqueAcrossRetainedKeys: a user code is issued once while any key of the
// ring that still verifies holds it. After a rotation, a device authorization that draws a code a
// pending login holds under the old key draws again, and one that draws held codes
// oauth.UserCodeAttempts times in a row is refused as a server error with nothing stored, without
// drawing more. A code two live authorizations hold, one under each key, as a broker that checked
// only its signing key could have left it, approves neither. Two generations of one code
// serialize on the code's own lock: the second waits for the first's transaction and then finds
// its row. Control: a reservation made under the signing key alone issues the held code again; a
// match that takes the first live row approves one of the two; and with no keyed lock the second
// generation's check runs before the first commits and finds the code free.
func TestVisibleUserCodesAreUniqueAcrossRetainedKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	draws := make(chan string, 2*oauth.UserCodeAttempts)
	oauth.SetUserCodeDraws(f.provider, func() (string, error) {
		select {
		case code := <-draws:
			return code, nil
		default:
			return oauth.NewUserCode()
		}
	})
	draws <- "AAAA-BBBB"
	if _, first := f.authorize(t, newKey(t)); first != "AAAA-BBBB" {
		t.Fatalf("the first login's code = %q, want the code drawn, AAAA-BBBB", first)
	}
	id := f.rotate(t)
	draws <- "AAAA-BBBB"
	draws <- "CCCC-DDDD"
	if _, second := f.authorize(t, newKey(t)); second != "CCCC-DDDD" {
		t.Fatalf("after the rotation a login that drew the pending code AAAA-BBBB was issued %q, want the next draw, CCCC-DDDD", second)
	}

	devices := f.count(t, "oauth_device_codes")
	for range oauth.UserCodeAttempts {
		draws <- "CCCC-DDDD"
	}
	if status, _, body := f.post(t, "/device_authorization", url.Values{
		"client_id": {oauthwire.ClientID}, "scope": {"machine"}, "dpop_jkt": {thumbprint(t, newKey(t))},
	}, nil); status != http.StatusInternalServerError || body["error"] != "server_error" {
		t.Fatalf("a device authorization that drew a held code %d times = %d %v, want 500 server_error", oauth.UserCodeAttempts, status, body)
	}
	if n := f.count(t, "oauth_device_codes"); n != devices || len(draws) != 0 {
		t.Fatalf("the refused authorization left %d device codes (want %d) and %d of its draws undrawn (want 0)", n, devices, len(draws))
	}

	code := []byte("AAAA-BBBB")
	held, duplicate := hmacOf(f.secretOf(t, "initial"), code), hmacOf(f.secretOf(t, id), code)
	if _, err := f.pool.Exec(ctx, `insert into oauth_device_codes (signature, user_code_signature, request, status, expires_at, signer_key_id)
		select 'duplicate-device-code', $1, request, status, expires_at, $2 from oauth_device_codes where user_code_signature = $3`, duplicate, id, held); err != nil {
		t.Fatalf("store a second live authorization under AAAA-BBBB: %v", err)
	}
	if err := f.provider.ApproveDevice(ctx, "AAAA-BBBB", true, oauthwire.Claims{CredentialID: f.newCredential(t)}); err == nil {
		t.Fatal("ApproveDevice of a code two live authorizations hold approved one of them")
	}
	var pending int
	if err := f.pool.QueryRow(ctx, `select count(*) from oauth_device_codes where status = 0 and user_code_signature = any($1)`, []string{held, duplicate}).Scan(&pending); err != nil || pending != 2 {
		t.Fatalf("%d of the two authorizations under AAAA-BBBB are still pending (%v), want both", pending, err)
	}

	t.Run("two generations of one code", func(t *testing.T) {
		pinned, err := f.store.PinIssuer(ctx)
		if err != nil {
			t.Fatal(err)
		}
		first, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = first.Rollback(ctx) }()
		firstCtx := oauthstore.WithTx(pinned, first)
		free, err := f.store.ReserveUserCode(firstCtx, "EEEE-FFFF", []string{"concurrent-user-code"})
		if err != nil || !free {
			t.Fatalf("the first generation's reservation = %t, %v; want the code free", free, err)
		}
		client, err := f.store.GetClient(firstCtx, oauthwire.ClientID)
		if err != nil {
			t.Fatal(err)
		}
		request := oauth2.NewDeviceAuthorizeRequest()
		request.Client = client
		request.SetDeviceCodeSignature("concurrent-device-code")
		request.SetUserCodeSignature("concurrent-user-code")
		session := &oauth2.DefaultSession{}
		session.SetExpiresAt(oauth2.DeviceCode, time.Now().Add(time.Minute))
		session.SetExpiresAt(oauth2.UserCode, time.Now().Add(time.Minute))
		request.SetSession(session)
		if err := f.store.CreateDeviceCodeSession(firstCtx, "concurrent-device-code", request); err != nil {
			t.Fatal(err)
		}
		second, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = second.Rollback(ctx) }()
		type reservation struct {
			free bool
			err  error
		}
		answered := make(chan reservation, 1)
		go func() {
			free, err := f.store.ReserveUserCode(oauthstore.WithTx(pinned, second), "EEEE-FFFF", []string{"concurrent-user-code"})
			answered <- reservation{free, err}
		}()
		storetest.AwaitLockWaiters(t, f.pool, first, 1)
		if err := first.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if got := testwait.Receive(t, "the second generation's reservation", answered); got.err != nil || got.free {
			t.Fatalf("the second generation's reservation, once the first committed = %t, %v; want the code held", got.free, got.err)
		}
	})
}

// TestAnOldCodeNeverSelectsAnOldTokenSigner: a person approves, after an activation, a code the
// old key signed, which the approval finds under that key. The machine's poll is answered tokens
// the new key signed, checked by their own HMAC, and the code's row still names the old key: the
// match chose the code's row, not the signer. The login's next issuance, a refresh, is signed by
// the new key too. Control: a provider that pinned the matched key as the signer would store the
// login's tokens under the old key, which its fence refuses, or sign them with it.
func TestAnOldCodeNeverSelectsAnOldTokenSigner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	key := newKey(t)
	deviceCode, userCode := f.authorize(t, key)
	id := f.rotate(t)
	if err := f.provider.ApproveDevice(ctx, userCode, true, oauthwire.Claims{CredentialID: f.newCredential(t)}); err != nil {
		t.Fatalf("ApproveDevice of a code the old key signed: %v", err)
	}
	status, body := f.poll(t, deviceCode, key)
	access, _ := body["access_token"].(string)
	refresh, _ := body["refresh_token"].(string)
	if status != http.StatusOK {
		t.Fatalf("the poll = %d %v, want 200", status, body)
	}
	for name, token := range map[string]string{"access token": access, "refresh token": refresh} {
		if got := f.signerOf(t, token); got != id {
			t.Fatalf("the login's %s is signed by %q, want the new key %s", name, got, id)
		}
	}
	_, codeSignature, _ := strings.Cut(deviceCode, ".")
	var codeSigner string
	if err := f.pool.QueryRow(ctx, `select signer_key_id from oauth_device_codes where signature = $1`, codeSignature).Scan(&codeSigner); err != nil || codeSigner != "initial" {
		t.Fatalf("the redeemed code's row names signer %q, %v; want initial, the key that signed it", codeSigner, err)
	}
	status, body = f.refresh(t, refresh, key)
	if renewed, _ := body["access_token"].(string); status != http.StatusOK || f.signerOf(t, renewed) != id {
		t.Fatalf("the login's refresh = %d %v, want 200 and an access token signed by %s", status, body, id)
	}
}

// TestATokenUnderARetiredSecretIsRefused: once every credential the old key signed has ended, the
// retirement pass retires the key: its secret is deleted, and so is the singleton secret it was
// copied from. A token it signed is then refused even where its row is made live again, since no
// key of the ring checks it: introspection answers it not live, and its refresh token is refused.
// A pod's token the new key signed still introspects live. Control: a retirement that left the
// key's secret in the ring answers the restored token live.
func TestATokenUnderARetiredSecretIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key, podKey := newKey(t), newKey(t)
	access, refresh := f.deviceTokens(t, key, f.newCredential(t))
	if answer := f.introspected(t, access); !answer.Active {
		t.Fatalf("the login's access token introspects %+v, want live", answer)
	}
	id := f.rotate(t)
	if answer := f.introspected(t, access); !answer.Active {
		t.Fatalf("after the activation the old key's access token introspects %+v, want live", answer)
	}
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	pod := f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), podKey)
	if got := f.signerOf(t, pod); got != id {
		t.Fatalf("the pod's token is signed by %q, want the new key %s", got, id)
	}
	end := `update oauth_access_tokens set active = false where signer_key_id = 'initial';
		update oauth_refresh_tokens set active = false where signer_key_id = 'initial'`
	if _, err := f.pool.Exec(ctx, end); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RetireIssuerKeys(ctx); err != nil {
		t.Fatalf("RetireIssuerKeys: %v", err)
	}
	var state string
	var deleted bool
	var singletons int
	if err := f.pool.QueryRow(ctx, `select state, secret is null, (select count(*) from oauth_provider_secret)
		from oauth_issuer_keys where id = 'initial'`).Scan(&state, &deleted, &singletons); err != nil {
		t.Fatal(err)
	}
	if state != "retired" || !deleted || singletons != 0 {
		t.Fatalf("with nothing it signed live the old key is %s, its secret deleted %t, %d singleton rows left; want retired, deleted and none", state, deleted, singletons)
	}
	restore := `update oauth_access_tokens set active = true where signer_key_id = 'initial';
		update oauth_refresh_tokens set active = true where signer_key_id = 'initial'`
	if _, err := f.pool.Exec(ctx, restore); err != nil {
		t.Fatal(err)
	}
	if answer := f.introspected(t, access); answer.Active {
		t.Fatalf("a token under the retired key, its row live again, introspects %+v, want not live", answer)
	}
	if status, body := f.refresh(t, refresh, key); status != http.StatusBadRequest || body["access_token"] != nil {
		t.Fatalf("a refresh token under the retired key, its row live again = %d %v, want 400 and no token", status, body)
	}
	if answer := f.introspected(t, pod); !answer.Active {
		t.Fatalf("the new key's pod token introspects %+v, want live", answer)
	}
}

// TestRetirementPreservesRefreshFamilyReuseDetection: a login's refresh token the old key signed
// is redeemed after an activation, so its family holds a rotated row under the old key beside its
// newest row under the new one. Past the rotated row's grace, the sweep keeps the live family's
// rows and retires the old key, its secret deleted: a rotated token past its grace is no usage,
// since the library finds its stored row by the token's signature half and answers it as a reuse
// before it checks any HMAC. A reuse of the rotated token is then still refused and still ends
// the family, so the family's newest token is refused too. Control: counting the family whole
// keeps the old key while the newest row lives, and the retirement assertion fails; dropping the
// family's rotated rows, or skipping reuse detection, leaves the newest token live.
func TestRetirementPreservesRefreshFamilyReuseDetection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	key := newKey(t)
	first := f.login(t, key)
	id := f.rotate(t)
	status, body := f.refresh(t, first, key)
	second, _ := body["refresh_token"].(string)
	if status != http.StatusOK || f.signerOf(t, second) != id {
		t.Fatalf("the refresh after the activation = %d %v, want 200 and a refresh token signed by %s", status, body, id)
	}
	if _, err := f.pool.Exec(ctx, `update oauth_refresh_tokens set grace_until = now() - interval '1 second' where grace_until is not null`); err != nil {
		t.Fatalf("end the grace: %v", err)
	}
	if err := f.store.Sweep(ctx); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if err := f.store.RetireIssuerKeys(ctx); err != nil {
		t.Fatalf("RetireIssuerKeys: %v", err)
	}
	_, firstSignature, _ := strings.Cut(first, ".")
	var kept bool
	if err := f.pool.QueryRow(ctx, `select exists (select 1 from oauth_refresh_tokens where signature = $1)`, firstSignature).Scan(&kept); err != nil || !kept {
		t.Fatalf("the sweep kept the live family's rotated row = %t, %v; want true", kept, err)
	}
	var state string
	var deleted bool
	if err := f.pool.QueryRow(ctx, `select state, secret is null from oauth_issuer_keys where id = 'initial'`).Scan(&state, &deleted); err != nil {
		t.Fatal(err)
	}
	if state != "retired" || !deleted {
		t.Fatalf("with only a rotated token past its grace left under it, the old key is %s, its secret deleted %t; want retired and deleted", state, deleted)
	}
	if status, body := f.refresh(t, first, key); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("a reuse of the rotated token under the retired key = %d %v, want invalid_grant", status, body)
	}
	if status, body := f.refresh(t, second, key); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("the family's newest token after the reuse = %d %v, want invalid_grant: the reuse ends the family", status, body)
	}
}

// TestARenewedLauncherCredentialKeepsItsRefreshTokensKey: a refresh token the old key signed is
// active and unexpired, and the launcher credential behind it has expired but nobody revoked it.
// A retirement pass keeps the old key until the refresh token's own expiry, since a renewal can
// move the credential's expiry later. Once the credential is renewed, as machine.Service.Refreshed
// moves it, the next pass still keeps the key, and the refresh redeems: the presented token checks
// under the old key alone, and the new pair is signed by the new key. Control: a count that ended
// at the credential's expiry retires the key at the first pass, and the renewed login's refresh is
// then refused.
func TestARenewedLauncherCredentialKeepsItsRefreshTokensKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	key := newKey(t)
	credential := f.newCredential(t)
	_, refresh := f.deviceTokens(t, key, credential)
	id := f.rotate(t)
	if _, err := f.pool.Exec(ctx, `update launcher_credentials set expires_at = now() - interval '1 second' where id = $1`, credential); err != nil {
		t.Fatalf("lapse the launcher credential: %v", err)
	}
	_, signature, _ := strings.Cut(refresh, ".")
	var expires time.Time
	if err := f.pool.QueryRow(ctx, `select expires_at from oauth_refresh_tokens where signature = $1`, signature).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	kept := func(t *testing.T, when string) {
		t.Helper()
		if err := f.store.RetireIssuerKeys(ctx); err != nil {
			t.Fatalf("RetireIssuerKeys: %v", err)
		}
		if state, until := f.issuerKey(t, "initial"); state != "verifying" || !until.Valid || !until.Time.Equal(expires) {
			t.Fatalf("%s the old key is %s until %v, want verifying until its refresh token's expiry %s", when, state, until.Time, expires)
		}
	}
	kept(t, "with the launcher credential expired and not revoked")
	if _, err := f.pool.Exec(ctx, `update launcher_credentials set expires_at = now() + interval '30 days' where id = $1`, credential); err != nil {
		t.Fatalf("renew the launcher credential: %v", err)
	}
	kept(t, "once the launcher credential was renewed")
	if got := f.signerOf(t, refresh); got != "initial" {
		t.Fatalf("the presented refresh token checks under %q, want the old key alone", got)
	}
	status, body := f.refresh(t, refresh, key)
	if renewed, _ := body["refresh_token"].(string); status != http.StatusOK || f.signerOf(t, renewed) != id {
		t.Fatalf("the renewed login's refresh = %d %v, want 200 and a refresh token signed by %s", status, body, id)
	}
}
