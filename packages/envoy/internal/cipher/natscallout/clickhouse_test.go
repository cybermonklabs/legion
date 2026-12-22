//go:build unix

package natscallout

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// newIssuer is an account key standing for the one whose public key BROKER_NATS_CLICKHOUSE_ISSUER
// names, and its public key.
func newIssuer(t *testing.T) (nkeys.KeyPair, string) {
	t.Helper()
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	public, err := issuer.PublicKey()
	require.NoError(t, err)
	return issuer, public
}

// clickHouseJWT is a user JWT for a new user key, signed by issuer, issued at issued (no issue time
// when zero) and expiring at expires (none when zero), with each of edits applied to its claims
// first, and that user key's public key. jwt's Encode stamps the time of the encoding as the issue
// time, so the payload is written again with issued's and signed again, as a holder of the
// issuer's seed could.
func clickHouseJWT(t *testing.T, issuer nkeys.KeyPair, issued, expires time.Time, edits ...func(*jwt.UserClaims)) (string, string) {
	t.Helper()
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	public, err := user.PublicKey()
	require.NoError(t, err)
	claims := jwt.NewUserClaims(public)
	claims.Name = "clickhouse"
	if !expires.IsZero() {
		claims.Expires = expires.Unix()
	}
	for _, edit := range edits {
		edit(claims)
	}
	encoded, err := claims.Encode(issuer)
	require.NoError(t, err)
	chunks := strings.Split(encoded, ".")
	require.Len(t, chunks, 3)
	payload, err := base64.RawURLEncoding.DecodeString(chunks[1])
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(payload, &fields))
	if issued.IsZero() {
		delete(fields, "iat")
	} else {
		fields["iat"] = issued.Unix()
	}
	payload, err = json.Marshal(fields)
	require.NoError(t, err)
	signed := chunks[0] + "." + base64.RawURLEncoding.EncodeToString(payload)
	sig, err := issuer.Sign([]byte(signed))
	require.NoError(t, err)
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig), public
}

// ClickHouse's reader presents the CONNECT user clickhouse and its user JWT as the password, and the
// hub admits it in the account every other client sits in, $G, with exactly natsgrant.ClickHouse
// until the JWT's expiry or userLife after the decision, whichever comes first, so a JWT that lives
// a day admits a user that lives userLife: the answer's user claims hold the grant's lists and no
// deny, and on the hub the connection may ask for its durable's info, which its grant holds, and is
// refused a stream's info, which it does not.
func TestClickHouseIsAdmittedIntoTheHubAccountWithItsGrant(t *testing.T) {
	t.Parallel()
	issuer, issuerPublic := newIssuer(t)
	now := time.Now()
	expires := now.Add(24 * time.Hour)
	encoded, userPublic := clickHouseJWT(t, issuer, now, expires)

	t.Run("the decision", func(t *testing.T) {
		req := Request{UserNkey: "UNKEY", ServerID: "server", User: natscred.ClickHouseUser, Password: encoded, Host: "127.0.0.1"}
		require.Equal(t, credentialClickHouse, credentialKind(req))
		decision, err := Decide(t.Context(), Deps{ClickHouseIssuer: issuerPublic, Now: func() time.Time { return now }}, nil, req)
		require.NoError(t, err)
		require.Equal(t, natsgrant.ClickHouse(), decision.Grant)
		require.Equal(t, "clickhouse/"+userPublic, decision.Name)
		require.Equal(t, expires.Unix(), decision.Expires.Unix())
		user, refused := admit(config.GlobalNATSAccount, req, now, decision, nil)
		require.Nil(t, refused)
		require.Equal(t, config.GlobalNATSAccount, user.Audience)
		require.ElementsMatch(t, natsgrant.ClickHouse().Publish, []string(user.Pub.Allow))
		require.ElementsMatch(t, natsgrant.ClickHouse().Subscribe, []string(user.Sub.Allow))
		require.Empty(t, user.Pub.Deny)
		require.Empty(t, user.Sub.Deny)
		require.Equal(t, now.Add(userLife).Unix(), user.Expires)
	})

	t.Run("the hub", func(t *testing.T) {
		calloutKeys := testnats.NewCalloutKeys(t)
		url := testnats.StartWithCallout(t, calloutKeys)
		startService(t, url, calloutKeys, Deps{ClickHouseIssuer: issuerPublic}, Decide)
		errs := make(chan error, 4)
		nc, err := nats.Connect(url, nats.UserInfo(natscred.ClickHouseUser, encoded), nats.Timeout(10*time.Second), nats.NoReconnect(),
			nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
				select {
				case errs <- err:
				default:
				}
			}))
		require.NoError(t, err, "the hub refused ClickHouse's credential")
		t.Cleanup(nc.Close)
		require.Equal(t, config.GlobalNATSAccount, testnats.ConnAccount(t, nc), "the hub placed ClickHouse in another account")
		// The durable's info is in the grant: the request reaches the server's JetStream.
		_, err = nc.Request("$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications", nil, 5*time.Second)
		require.NoError(t, err, "the grant refused the durable's info")
		// A stream's info is not.
		require.NoError(t, nc.Publish("$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", nil))
		require.NoError(t, nc.Flush())
		select {
		case err := <-errs:
			require.ErrorContains(t, err, "Permissions Violation for Publish")
		case <-time.After(5 * time.Second):
			t.Fatal("the hub let ClickHouse publish a stream's info, which its grant does not hold")
		}
	})
}

// The service refuses to start when BROKER_NATS_CLICKHOUSE_ISSUER names the public key of its own
// issuer seed, which signs every answer, naming the setting; with another key it starts, the
// control that the refusal is the key's.
func TestTheServiceRefusesItsOwnIssuerAsClickHouses(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	service, err := Start(t.Context(), serviceSettings(t, url, keys), Deps{ClickHouseIssuer: keys.IssuerPublic})
	if err == nil {
		service.Close()
	}
	require.ErrorContains(t, err, "BROKER_NATS_CLICKHOUSE_ISSUER", "the service started with its own issuer as ClickHouse's")
	_, other := newIssuer(t)
	service, err = Start(t.Context(), serviceSettings(t, url, keys), Deps{ClickHouseIssuer: other})
	require.NoError(t, err, "the service refused another key as ClickHouse's issuer")
	service.Close()
}

// A ClickHouse credential is refused, under its own label and with a reason that names no part of
// it, when the JWT was signed by another issuer or for another account (issuer_account), has
// expired or is not live yet, names no expiry or no issue time, or lives longer than 30 days, or is
// no JWT, and every JWT is refused while no issuer is configured. A refusal of a JWT that does not
// decode keeps the decoder's error as its cause. The first row is the control: the same request,
// valid, is admitted, so each refusal is the row's own fault.
func TestClickHouseCredentialRefusals(t *testing.T) {
	t.Parallel()
	issuer, issuerPublic := newIssuer(t)
	other, _ := newIssuer(t)
	now := time.Now()
	jwtOf := func(signer nkeys.KeyPair, issued, expires time.Time, edits ...func(*jwt.UserClaims)) string {
		encoded, _ := clickHouseJWT(t, signer, issued, expires, edits...)
		return encoded
	}
	forAccount := func(claims *jwt.UserClaims) { claims.IssuerAccount = issuerPublic }
	notYet := func(claims *jwt.UserClaims) { claims.NotBefore = now.Add(time.Hour).Unix() }
	for _, row := range []struct {
		name, issuer, password, label string
		cause                         bool
	}{
		{"a valid credential", issuerPublic, jwtOf(issuer, now, now.Add(time.Hour)), "", false},
		{"another issuer's JWT", issuerPublic, jwtOf(other, now, now.Add(time.Hour)), labelUserJWTInvalid, false},
		{"a JWT signed for an account (issuer_account)", issuerPublic, jwtOf(issuer, now, now.Add(time.Hour), forAccount), labelUserJWTInvalid, false},
		{"an expired JWT", issuerPublic, jwtOf(issuer, now.Add(-2*time.Hour), now.Add(-time.Minute)), labelTokenNotLive, false},
		{"a JWT not live for an hour (nbf)", issuerPublic, jwtOf(issuer, now, now.Add(2*time.Hour), notYet), labelTokenNotLive, false},
		{"a JWT with no expiry", issuerPublic, jwtOf(issuer, now, time.Time{}), labelNoExpiry, false},
		{"a JWT with no issue time", issuerPublic, jwtOf(issuer, time.Time{}, now.Add(time.Hour)), labelUserJWTInvalid, false},
		{"a JWT living over 30 days", issuerPublic, jwtOf(issuer, now, now.Add(31*24*time.Hour)), labelTokenTooLong, false},
		{"a JWT issued a year ahead, expiring 30 days after that", issuerPublic, jwtOf(issuer, now.Add(365*24*time.Hour), now.Add(395*24*time.Hour)), labelTokenTooLong, false},
		{"a JWT issued 20 days ago, expiring in 9 days", issuerPublic, jwtOf(issuer, now.Add(-20*24*time.Hour), now.Add(9*24*time.Hour)), "", false},
		{"a password that is no JWT", issuerPublic, "a-platform-token", labelUserJWTInvalid, true},
		{"no issuer configured", "", jwtOf(issuer, now, now.Add(time.Hour)), labelNoCredential, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			req := Request{UserNkey: "UNKEY", ServerID: "server", User: natscred.ClickHouseUser, Password: row.password, Host: "127.0.0.1"}
			decision, err := Decide(t.Context(), Deps{ClickHouseIssuer: row.issuer, Now: func() time.Time { return now }}, nil, req)
			if row.label == "" {
				require.NoError(t, err)
				require.Equal(t, natsgrant.ClickHouse(), decision.Grant)
				return
			}
			refused := asRefusal(err)
			require.NotNil(t, refused, "%s was admitted", row.name)
			require.Equal(t, row.label, refused.Label)
			require.NotContains(t, refused.Reason, row.password)
			if row.cause {
				require.Error(t, refused.Cause, "the refusal keeps no cause")
				require.NotContains(t, refused.Cause.Error(), row.password)
			}
		})
	}
}
