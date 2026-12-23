//go:build unix

package natscallout

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// Exercise the grant on an embedded JetStream server, not a deployed hub.
func TestProofFrontierServicePullsAndAcknowledgesItsNamedDispatchDurable(t *testing.T) {
	t.Parallel()
	const (
		audience        = "envoy-nats"
		otherStream     = "PROOF_FRONTIER_OTHER"
		otherSubject    = "example.frontier.other"
		dispatchDurable = "proof-frontier-dispatch-EXAMPLE"
		dispatchFilter  = contracts.DispatchIssueTopicPrefix + "EXAMPLE.>"
		payload         = "inert fixture"
	)
	dispatchSubject := contracts.DispatchIssueSubject("EXAMPLE", "EXAMPLE-1", "comment.created")
	services, err := config.ParseNATSServices("proof-frontier/-/EXAMPLE="+proofFrontierAccount, boot.Settings{})
	require.NoError(t, err)

	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "proof-frontier-test")
	provider, err := kubernetes.New(kubernetes.Config{Issuers: []oidc.NamedIssuer{{URL: issuer.URL()}}})
	require.NoError(t, err)
	tokens := PlatformTokens{Verifiers: []identity.CallerVerifier{provider.CallerVerifier([]string{audience})}}
	mint := func(t *testing.T, aud string) string {
		t.Helper()
		claims := issuer.Claims(proofFrontierAccount, aud)
		claims["exp"] = time.Now().Add(30 * time.Minute).Unix()
		return issuer.Mint(t, signing, claims)
	}

	calloutKeys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	server, url := testnats.StartWithCalloutServer(t, calloutKeys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: otherStream, Subjects: []string{otherSubject}, Storage: nats.MemoryStorage})
	adminJS, err := jetstream.New(admin)
	require.NoError(t, err)
	provision := func(stream, durable, filter string) jetstream.ConsumerConfig {
		t.Helper()
		consumer, err := adminJS.CreateConsumer(t.Context(), stream, jetstream.ConsumerConfig{
			Durable: durable, FilterSubject: filter, AckPolicy: jetstream.AckExplicitPolicy,
		})
		require.NoError(t, err)
		return consumer.CachedInfo().Config
	}
	dispatchConfig := jetstream.ConsumerConfig{Durable: dispatchDurable, FilterSubject: dispatchFilter, AckPolicy: jetstream.AckExplicitPolicy}
	_, err = adminJS.Publish(t.Context(), dispatchSubject, []byte(payload))
	require.NoError(t, err)
	denied := []struct{ stream, durable, filter string }{
		{bus.Stream, "proof-frontier-status-export", "notifications.example.status-export"},
		{bus.Stream, "proof-frontier-checker-main", "notifications.example.checker-main"},
		{bus.Stream, "proof-frontier-dispatch-OTHER", contracts.DispatchIssueTopicPrefix + "OTHER.>"},
		{bus.Stream, "proof-frontier-dispatch-example", "notifications.example.lowercase"},
		{bus.Stream, "example-third-consumer", "notifications.example.third"},
		{otherStream, dispatchDurable, otherSubject},
	}
	for _, fixture := range denied {
		provision(fixture.stream, fixture.durable, fixture.filter)
	}

	settings := serviceSettings(t, url, calloutKeys)
	settings.Services = services
	startServiceWith(t, settings, Deps{ServiceToken: tokens.Verify}, Decide)
	reader := connectWith(t, url, nats.UserInfo(natscred.ServiceUser, mint(t, audience)), natsgrant.ProofFrontierInbox)
	cid, err := reader.GetClientID()
	require.NoError(t, err)
	require.Equal(t, "proof-frontier/"+proofFrontierAccount, authorizedUser(t, server, cid))
	js, err := jetstream.New(reader.Conn)
	require.NoError(t, err)
	t.Run("filtered create", func(t *testing.T) {
		succeeds(t, reader.Conn,
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE.notifications.dispatch.issue.EXAMPLE.>",
			map[string]any{"stream_name": bus.Stream, "config": dispatchConfig})
		consumer, err := adminJS.Consumer(t.Context(), bus.Stream, dispatchDurable)
		require.NoError(t, err)
		require.Equal(t, dispatchFilter, consumer.CachedInfo().Config.FilterSubject)
	})
	t.Run(dispatchDurable, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		consumer, err := js.Consumer(ctx, bus.Stream, dispatchDurable)
		require.NoError(t, err)
		info := consumer.CachedInfo()
		require.Equal(t, dispatchFilter, info.Config.FilterSubject)
		require.Equal(t, jetstream.AckExplicitPolicy, info.Config.AckPolicy)
		batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		msgs := batch.Messages()
		msg, ok := <-msgs
		require.True(t, ok, "no message: %v", batch.Error())
		require.Equal(t, dispatchSubject, msg.Subject())
		require.Equal(t, payload, string(msg.Data()))
		<-msgs
		require.NoError(t, batch.Error())
		require.NoError(t, msg.DoubleAck(ctx))
	})

	t.Run("refused JetStream requests", func(t *testing.T) {
		pull := map[string]int{"batch": 1}
		for _, fixture := range denied {
			name := fixture.stream + "." + fixture.durable
			for _, attempt := range []struct {
				subject string
				body    any
			}{
				{"$JS.API.CONSUMER.INFO." + name, nil},
				{"$JS.API.CONSUMER.MSG.NEXT." + name, pull},
				{"$JS.ACK." + name + ".1.1.1.123.0", nil},
			} {
				t.Run(attempt.subject, func(t *testing.T) {
					t.Parallel()
					reader.refused(t, attempt.subject, attempt.body)
				})
			}
		}
		t.Run("create with another filter", func(t *testing.T) {
			reader.refused(t,
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE.notifications.dispatch.issue.OTHER.>",
				map[string]any{"stream_name": bus.Stream, "config": dispatchConfig})
		})
		t.Run("consumer update", func(t *testing.T) {
			dispatchConfig.MaxAckPending++
			reader.refused(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+dispatchDurable,
				map[string]any{"stream_name": bus.Stream, "config": dispatchConfig, "action": "update"})
		})
	})
	t.Run("refused topic publish", func(t *testing.T) {
		require.NoError(t, reader.Publish(dispatchSubject, []byte(payload)))
		require.NoError(t, reader.Flush())
		want := `Permissions Violation for Publish to "` + dispatchSubject + `"`
		testwait.Eventually(t, want, func() bool { return reader.errs.seen(want) })
	})
	t.Run("refused subscriptions", func(t *testing.T) {
		for _, subject := range []string{"_INBOX.>", natsgrant.JSReadInbox + ".other.*", "notifications.>", dispatchSubject} {
			_, err := reader.SubscribeSync(subject)
			require.NoError(t, err)
			require.NoError(t, reader.Flush())
			want := `Permissions Violation for Subscription to "` + subject + `"`
			testwait.Eventually(t, want, func() bool { return reader.errs.seen(want) })
		}
	})
	t.Run("refused token for another audience", func(t *testing.T) {
		_, err := connectWithServiceToken(t, url, mint(t, "other-audience"))
		require.ErrorIs(t, err, nats.ErrAuthorization)
	})
}

// A proof-frontier token is taken only from an issuer its entry names, as every Kubernetes
// service's is, and an entry that names none takes the first issuer of BROKER_K8S_OIDC_ISSUER
// alone. The token of the issuer the entry takes is answered with the grant of the entry's
// projects (natsgrant.ProofFrontier). The same account's token of the other issuer, another
// cluster's ServiceAccount, is refused service_not_listed and never answered with that grant.
func TestAProofFrontierTokenIsTakenFromTheIssuersItsEntryNames(t *testing.T) {
	t.Parallel()
	now := time.Now()
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"of-first":  {account: proofFrontierAccount, issuer: "first", issued: now, expiry: now.Add(time.Hour)},
		"of-second": {account: proofFrontierAccount, issuer: "second", issued: now, expiry: now.Add(time.Hour)},
	})}
	want, err := natsgrant.ProofFrontier([]string{"EXAMPLE", "SECOND"})
	require.NoError(t, err)
	for _, row := range []struct {
		name, entry, taken, refused string
	}{
		{"an entry that names the second issuer", "proof-frontier/-/SECOND,EXAMPLE=" + proofFrontierAccount + "=second", "of-second", "of-first"},
		{"an entry that names no issuer", "proof-frontier/-/SECOND,EXAMPLE=" + proofFrontierAccount, "of-first", "of-second"},
	} {
		t.Run(row.name, func(t *testing.T) {
			services, err := config.ParseNATSServices(row.entry, namedIssuers(t))
			require.NoError(t, err)
			decision, err := Decide(t.Context(), deps, services, serviceRequest(row.taken))
			require.NoError(t, err)
			require.Equal(t, Decision{Name: "proof-frontier/" + proofFrontierAccount, Grant: want,
				Owner: natsgrant.ProofFrontierOwner([]string{"EXAMPLE", "SECOND"}), Expires: now.Add(time.Hour)}, decision)
			_, err = Decide(t.Context(), deps, services, serviceRequest(row.refused))
			requireNotListed(t, err, "service not listed: "+proofFrontierAccount)
		})
	}
}
