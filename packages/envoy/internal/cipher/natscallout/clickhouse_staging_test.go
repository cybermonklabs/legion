//go:build unix

package natscallout

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestClickHouseStagingIsAdmittedWithItsOwnGrant(t *testing.T) {
	t.Parallel()
	production, productionPublic := newIssuer(t)
	staging, stagingPublic := newIssuer(t)
	now := time.Now()
	expires := now.Add(24 * time.Hour)
	encoded, userPublic := clickHouseJWT(t, staging, now, expires)
	deps := Deps{ClickHouseIssuer: productionPublic, ClickHouseStagingIssuer: stagingPublic, Now: func() time.Time { return now }}

	t.Run("the decision", func(t *testing.T) {
		req := Request{UserNkey: "UNKEY", ServerID: "server", User: natscred.ClickHouseStagingUser, Password: encoded, Host: "127.0.0.1"}
		require.Equal(t, "clickhouse-staging", credentialKind(req))
		decision, err := Decide(t.Context(), deps, nil, req)
		require.NoError(t, err)
		require.Equal(t, natsgrant.ClickHouseStaging(), decision.Grant)
		require.Equal(t, "clickhouse-staging/"+userPublic, decision.Name)
		require.Equal(t, expires.Unix(), decision.Expires.Unix())
		user, refused := admit(config.GlobalNATSAccount, req, now, decision, nil)
		require.Nil(t, refused)
		require.Equal(t, config.GlobalNATSAccount, user.Audience)
		require.ElementsMatch(t, natsgrant.ClickHouseStaging().Publish, []string(user.Pub.Allow))
		require.ElementsMatch(t, natsgrant.ClickHouseStaging().Subscribe, []string(user.Sub.Allow))
		require.Equal(t, now.Add(userLife).Unix(), user.Expires)
	})

	t.Run("control: production's reader keeps its grant beside the staging issuer", func(t *testing.T) {
		productionJWT, productionUser := clickHouseJWT(t, production, now, expires)
		req := Request{UserNkey: "UNKEY", ServerID: "server", User: natscred.ClickHouseUser, Password: productionJWT, Host: "127.0.0.1"}
		require.Equal(t, credentialClickHouse, credentialKind(req))
		decision, err := Decide(t.Context(), deps, nil, req)
		require.NoError(t, err)
		require.Equal(t, natsgrant.ClickHouse(), decision.Grant)
		require.Equal(t, "clickhouse/"+productionUser, decision.Name)
	})

	t.Run("the hub", func(t *testing.T) {
		keys := testnats.NewCalloutKeys(t)
		adminSeed, adminKey := testnats.User(t)
		url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
		admin, err := testnats.ConnectSeed(t, url, adminSeed)
		require.NoError(t, err)
		t.Cleanup(admin.Close)
		testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
		js, err := admin.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		for _, durable := range []string{bus.ClickHouseDurable, bus.ClickHouseStagingDurable} {
			_, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckExplicitPolicy})
			require.NoError(t, err)
		}
		_, err = js.Publish("notifications.dispatch.example", []byte("stored"))
		require.NoError(t, err)
		startService(t, url, keys, Deps{ClickHouseIssuer: productionPublic, ClickHouseStagingIssuer: stagingPublic}, Decide)

		reader := connectWith(t, url, nats.UserInfo(natscred.ClickHouseStagingUser, encoded), "")
		require.Equal(t, config.GlobalNATSAccount, testnats.ConnAccount(t, reader.Conn))
		read := func(t *testing.T, subject, body string) []byte {
			t.Helper()
			msg, err := reader.RequestWithContext(testwait.Context(t), subject, []byte(body))
			require.NoError(t, err, "%s: %s", subject, reader.errs)
			var response struct{ Error *nats.APIError }
			require.NoError(t, json.Unmarshal(msg.Data, &response))
			require.Nil(t, response.Error, "%s: %s", subject, msg.Data)
			return msg.Data
		}
		staged := bus.Stream + "." + bus.ClickHouseStagingDurable
		read(t, "$JS.API.CONSUMER.INFO."+staged, "")
		msg, err := reader.RequestWithContext(testwait.Context(t), "$JS.API.CONSUMER.MSG.NEXT."+staged, []byte(`{"batch":1}`))
		require.NoError(t, err, "the pull of %s: %s", staged, reader.errs)
		require.Equal(t, "stored", string(msg.Data))
		require.NoError(t, reader.Publish(msg.Reply, []byte("+ACK")))
		require.NoError(t, reader.FlushWithContext(testwait.Context(t)))

		produced := bus.Stream + "." + bus.ClickHouseDurable
		for _, subject := range []string{
			"$JS.API.CONSUMER.MSG.NEXT." + produced,
			"$JS.API.CONSUMER.INFO." + produced,
			"$JS.ACK." + produced + ".1.1.1.1.0",
			"$JS.API.CONSUMER.CREATE." + staged,
			"$JS.API.CONSUMER.DELETE." + staged,
		} {
			t.Run(subject, func(t *testing.T) {
				require.NoError(t, reader.Publish(subject, []byte(`{"batch":1}`)))
				require.NoError(t, reader.Flush())
				want := `Permissions Violation for Publish to "` + subject + `"`
				testwait.Until(t, want, func() (string, bool) { return reader.errs.String(), reader.errs.seen(want) })
			})
		}
		info, err := js.ConsumerInfo(bus.Stream, bus.ClickHouseDurable)
		require.NoError(t, err)
		require.Zero(t, info.Delivered.Stream, "production's durable delivered to the staging reader")
	})
}

func TestEachReaderIsRefusedTheOtherIssuersJWT(t *testing.T) {
	t.Parallel()
	production, productionPublic := newIssuer(t)
	staging, stagingPublic := newIssuer(t)
	now := time.Now()
	jwtOf := func(signer nkeys.KeyPair, issued, expires time.Time, edits ...func(*jwt.UserClaims)) string {
		encoded, _ := clickHouseJWT(t, signer, issued, expires, edits...)
		return encoded
	}
	forAccount := func(claims *jwt.UserClaims) { claims.IssuerAccount = stagingPublic }
	notYet := func(claims *jwt.UserClaims) { claims.NotBefore = now.Add(time.Hour).Unix() }
	both := Deps{ClickHouseIssuer: productionPublic, ClickHouseStagingIssuer: stagingPublic, Now: func() time.Time { return now }}
	productionOnly := Deps{ClickHouseIssuer: productionPublic, Now: func() time.Time { return now }}
	for _, row := range []struct {
		name, user, password string
		deps                 Deps
		label, reason        string
		grant                natsgrant.Permissions
	}{
		{"a staging JWT", natscred.ClickHouseStagingUser, jwtOf(staging, now, now.Add(time.Hour)), both, "", "", natsgrant.ClickHouseStaging()},
		{"a staging JWT as production's reader", natscred.ClickHouseUser, jwtOf(staging, now, now.Add(time.Hour)), both, labelUserJWTInvalid, "user JWT not signed by the ClickHouse issuer", natsgrant.Permissions{}},
		{"a production JWT as the staging reader", natscred.ClickHouseStagingUser, jwtOf(production, now, now.Add(time.Hour)), both, labelUserJWTInvalid, "user JWT not signed by the ClickHouse staging issuer", natsgrant.Permissions{}},
		{"a staging JWT with no staging issuer", natscred.ClickHouseStagingUser, jwtOf(staging, now, now.Add(time.Hour)), productionOnly, labelNoCredential, "no credential this hub admits", natsgrant.Permissions{}},
		{"control: a production JWT with no staging issuer", natscred.ClickHouseUser, jwtOf(production, now, now.Add(time.Hour)), productionOnly, "", "", natsgrant.ClickHouse()},
		{"a staging JWT signed for an account", natscred.ClickHouseStagingUser, jwtOf(staging, now, now.Add(time.Hour), forAccount), both, labelUserJWTInvalid, "user JWT not signed by the ClickHouse staging issuer", natsgrant.Permissions{}},
		{"an expired staging JWT", natscred.ClickHouseStagingUser, jwtOf(staging, now.Add(-2*time.Hour), now.Add(-time.Minute)), both, labelTokenNotLive, "user JWT not live", natsgrant.Permissions{}},
		{"a staging JWT not live for an hour", natscred.ClickHouseStagingUser, jwtOf(staging, now, now.Add(2*time.Hour), notYet), both, labelTokenNotLive, "user JWT not live", natsgrant.Permissions{}},
		{"a staging JWT with no expiry", natscred.ClickHouseStagingUser, jwtOf(staging, now, time.Time{}), both, labelNoExpiry, "user JWT names no expiry", natsgrant.Permissions{}},
		{"a staging JWT with no issue time", natscred.ClickHouseStagingUser, jwtOf(staging, time.Time{}, now.Add(time.Hour)), both, labelUserJWTInvalid, "user JWT names no issue time", natsgrant.Permissions{}},
		{"a staging JWT living over 30 days", natscred.ClickHouseStagingUser, jwtOf(staging, now, now.Add(31*24*time.Hour)), both, labelTokenTooLong, "user JWT lives longer than 30 days", natsgrant.Permissions{}},
		{"a staging password that is no JWT", natscred.ClickHouseStagingUser, "a-platform-token", both, labelUserJWTInvalid, "user JWT invalid", natsgrant.Permissions{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			req := Request{UserNkey: "UNKEY", ServerID: "server", User: row.user, Password: row.password, Host: "127.0.0.1"}
			decision, err := Decide(t.Context(), row.deps, nil, req)
			if row.label == "" {
				require.NoError(t, err)
				require.Equal(t, row.grant, decision.Grant)
				return
			}
			refused := asRefusal(err)
			require.NotNil(t, refused, "%s was admitted", row.name)
			require.Equal(t, row.label, refused.Label)
			require.Equal(t, row.reason, refused.Reason)
			require.NotContains(t, refused.Reason, row.password)
		})
	}
}

func TestTheServiceRefusesAStagingIssuerItSignsWithOrProductionsIssuer(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	_, production := newIssuer(t)
	for name, deps := range map[string]Deps{
		"the answers' issuer": {ClickHouseIssuer: production, ClickHouseStagingIssuer: keys.IssuerPublic},
		"production's issuer": {ClickHouseIssuer: production, ClickHouseStagingIssuer: production},
	} {
		service, err := Start(t.Context(), serviceSettings(t, url, keys), deps)
		if err == nil {
			service.Close()
		}
		require.ErrorContains(t, err, "BROKER_NATS_CLICKHOUSE_STAGING_ISSUER", "the service started with %s as the staging reader's", name)
	}
	_, staging := newIssuer(t)
	service, err := Start(t.Context(), serviceSettings(t, url, keys), Deps{ClickHouseIssuer: production, ClickHouseStagingIssuer: staging})
	require.NoError(t, err, "the service refused a key of its own as the staging reader's issuer")
	service.Close()
}

func TestAClickHouseStagingConsumersTokenGetsItsKindsGrant(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:event-store:clickhouse-staging-consumers"
	services, err := config.ParseNATSServices("clickhouse-staging-consumers/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	now := time.Now()
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{"job-token": {account: account, issued: now, expiry: now.Add(30 * time.Minute)}})}
	decision, err := Decide(t.Context(), deps, services, serviceRequest("job-token"))
	require.NoError(t, err)
	require.Equal(t, Decision{Name: "clickhouse-staging-consumers/" + account, Grant: natsgrant.ClickHouseStagingConsumers(), Expires: now.Add(30 * time.Minute)}, decision)
}

func TestAClickHouseStagingConsumersServiceMakesOnlyTheStagingDurablesThroughTheHub(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:event-store:clickhouse-staging-consumers"
	listed, err := config.ParseNATSServices("clickhouse-staging-consumers/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	hub := startJSReadHub(t, listed)
	hub.refusesUnlisted(t, "system:serviceaccount:event-store:unlisted", natsgrant.ClickHouseStagingConsumersInbox)
	for _, durable := range []string{bus.ClickHouseDurable, "another-reader"} {
		_, err := hub.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckExplicitPolicy})
		require.NoError(t, err)
	}
	client := hub.connectsAs(t, account, natsgrant.ClickHouseStagingConsumersInbox, "clickhouse-staging-consumers/"+account)
	read := func(t *testing.T, subject string, body []byte, into any) {
		t.Helper()
		msg, err := client.RequestWithContext(testwait.Context(t), subject, body)
		require.NoError(t, err, "%s: %s", subject, client.errs)
		var response struct{ Error *nats.APIError }
		require.NoError(t, json.Unmarshal(msg.Data, &response))
		require.Nil(t, response.Error, "%s: %s", subject, msg.Data)
		require.NoError(t, json.Unmarshal(msg.Data, into))
	}
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	declared := bus.ClickHouseStagingDurables(start)[0]
	staged := declared.Stream + "." + declared.Config.Durable
	body, err := json.Marshal(map[string]any{"stream_name": declared.Stream, "action": "create", "config": declared.Config})
	require.NoError(t, err)

	t.Run("create, read and delete", func(t *testing.T) {
		var created, info nats.ConsumerInfo
		read(t, "$JS.API.CONSUMER.CREATE."+staged, body, &created)
		require.Equal(t, bus.ClickHouseStagingDurable, created.Name)
		read(t, "$JS.API.CONSUMER.INFO."+staged, nil, &info)
		require.Equal(t, nats.DeliverByStartTimePolicy, info.Config.DeliverPolicy)
		require.True(t, info.Config.OptStartTime.Equal(start))
		var deleted struct{ Success bool }
		read(t, "$JS.API.CONSUMER.DELETE."+staged, nil, &deleted)
		require.True(t, deleted.Success)
		_, err := hub.js.ConsumerInfo(bus.Stream, bus.ClickHouseStagingDurable)
		require.ErrorIs(t, err, nats.ErrConsumerNotFound)
	})

	denied := func(subject string, body []byte) {
		t.Run(subject, func(t *testing.T) {
			require.NoError(t, client.Publish(subject, body))
			require.NoError(t, client.Flush())
			want := `Permissions Violation for Publish to "` + subject + `"`
			testwait.Until(t, want, func() (string, bool) { return client.errs.String(), client.errs.seen(want) })
		})
	}
	for _, durable := range []string{bus.ClickHouseDurable, "another-reader"} {
		target := bus.Stream + "." + durable
		denied("$JS.API.CONSUMER.CREATE."+target, body)
		denied("$JS.API.CONSUMER.INFO."+target, nil)
		denied("$JS.API.CONSUMER.DELETE."+target, nil)
		denied("$JS.API.CONSUMER.MSG.NEXT."+target, []byte(`{"batch":1}`))
	}
	denied("$JS.API.CONSUMER.CREATE."+staged+".notifications.dispatch.example", body)
	denied("$JS.API.CONSUMER.MSG.NEXT."+staged, []byte(`{"batch":1}`))
	denied("$JS.ACK."+staged+".1.1.1.1.0", []byte("+ACK"))
	denied("$JS.API.STREAM.INFO."+bus.Stream, nil)
	denied("$JS.API.STREAM.MSG.GET."+bus.Stream, []byte(`{"seq":1}`))
	for _, durable := range []string{bus.ClickHouseDurable, "another-reader"} {
		_, err := hub.js.ConsumerInfo(bus.Stream, durable)
		require.NoError(t, err, "%s after the staging Job's requests", durable)
	}
}
