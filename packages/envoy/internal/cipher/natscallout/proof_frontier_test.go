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
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// TestProofFrontierServicePullsAndAcknowledgesOnlyItsTwoDurables exercises ordinary
// JetStream authorization on the test dependency, not deployment on the patched hub.
func TestProofFrontierServicePullsAndAcknowledgesOnlyItsTwoDurables(t *testing.T) {
	testProofFrontierServicePulls(t, "*", false)
}

func TestProofFrontierServicePullsAndAcknowledgesItsNamedDispatchDurable(t *testing.T) {
	testProofFrontierServicePulls(t, "EXAMPLE", true)
}

func testProofFrontierServicePulls(t *testing.T, scope string, readDispatch bool) {
	t.Helper()
	const (
		audience     = "envoy-nats"
		otherStream  = "PROOF_FRONTIER_OTHER"
		otherSubject = "example.frontier.other"
		thirdDurable = "example-third-consumer"
		payload      = "inert fixture"
	)
	type delivery struct{ durable, filter, subject string }
	allowed := []delivery{
		{natsgrant.ProofFrontierStatusExportDurable, "notifications.github.example.proof.push.branch.dev/status-export",
			contracts.GithubPushSubject("example", "proof", "branch", "dev/status-export")},
		{natsgrant.ProofFrontierCheckerMainDurable, "notifications.github.example.checker.push.branch.main",
			contracts.GithubPushSubject("example", "checker", "branch", "main")},
	}
	dispatch := delivery{"proof-frontier-dispatch-EXAMPLE", contracts.DispatchIssueTopicPrefix + "EXAMPLE.>",
		contracts.DispatchIssueSubject("EXAMPLE", "EXAMPLE-1", "comment.created")}
	otherDispatch := delivery{"proof-frontier-dispatch-OTHER", contracts.DispatchIssueTopicPrefix + "OTHER.>",
		contracts.DispatchIssueSubject("OTHER", "OTHER-1", "comment.created")}
	services, err := config.ParseNATSServices("proof-frontier/-/" + scope + "=" + proofFrontierAccount)
	require.NoError(t, err)

	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "proof-frontier-test")
	keys, err := oidc.NewKeys(t.Context(), issuer.URL())
	require.NoError(t, err)
	provider, err := kubernetes.New(kubernetes.Config{Issuer: issuer.URL(), Keys: keys})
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
	provision := func(stream, durable, filter, source string) jetstream.ConsumerConfig {
		t.Helper()
		consumer, err := adminJS.CreateConsumer(t.Context(), stream, jetstream.ConsumerConfig{
			Durable: durable, FilterSubject: filter, AckPolicy: jetstream.AckExplicitPolicy,
		})
		require.NoError(t, err)
		_, err = adminJS.Publish(t.Context(), source, []byte(payload))
		require.NoError(t, err)
		return consumer.CachedInfo().Config
	}
	first := allowed[0]
	statusExport := provision(bus.Stream, first.durable, first.filter, first.subject)
	other := allowed[1]
	provision(bus.Stream, other.durable, other.filter, other.subject)
	const thirdSubject = "notifications.example.third"
	provision(bus.Stream, thirdDurable, thirdSubject, thirdSubject)
	provision(otherStream, first.durable, otherSubject, otherSubject)
	dispatchConfig := provision(bus.Stream, dispatch.durable, dispatch.filter, dispatch.subject)
	refusedDispatch := dispatch.durable
	if readDispatch {
		provision(bus.Stream, otherDispatch.durable, otherDispatch.filter, otherDispatch.subject)
		allowed = append(allowed, dispatch)
		refusedDispatch = otherDispatch.durable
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
	for _, want := range allowed {
		t.Run(want.durable, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			consumer, err := js.Consumer(ctx, bus.Stream, want.durable)
			require.NoError(t, err)
			info := consumer.CachedInfo()
			require.Equal(t, want.filter, info.Config.FilterSubject)
			require.Equal(t, jetstream.AckExplicitPolicy, info.Config.AckPolicy)
			batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(time.Second))
			require.NoError(t, err)
			msgs := batch.Messages()
			msg, ok := <-msgs
			require.True(t, ok, "no message: %v", batch.Error())
			require.Equal(t, want.subject, msg.Subject())
			require.Equal(t, payload, string(msg.Data()))
			<-msgs // Wait for the batch to finish before reading its error.
			require.NoError(t, batch.Error())
			require.NoError(t, msg.DoubleAck(ctx))
		})
	}

	t.Run("refused JetStream requests", func(t *testing.T) {
		pull := map[string]int{"batch": 1}
		statusExport.MaxAckPending++
		dispatchConfig.MaxAckPending++
		for _, attempt := range []struct {
			subject string
			body    any
		}{
			{"$JS.API.CONSUMER.INFO." + bus.Stream + "." + thirdDurable, nil},
			{"$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + thirdDurable, pull},
			{"$JS.API.CONSUMER.INFO." + bus.Stream + "." + refusedDispatch, nil},
			{"$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + refusedDispatch, pull},
			{"$JS.API.CONSUMER.INFO." + otherStream + "." + first.durable, nil},
			{"$JS.API.CONSUMER.MSG.NEXT." + otherStream + "." + first.durable, pull},
			{"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + first.durable,
				map[string]any{"stream_name": bus.Stream, "config": statusExport, "action": "update"}},
			{"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + dispatch.durable,
				map[string]any{"stream_name": bus.Stream, "config": dispatchConfig, "action": "update"}},
		} {
			t.Run(attempt.subject, func(t *testing.T) {
				t.Parallel()
				reader.refused(t, attempt.subject, attempt.body)
			})
		}
	})
	t.Run("refused topic publish", func(t *testing.T) {
		topic := allowed[0].filter
		require.NoError(t, reader.Publish(topic, []byte(payload)))
		require.NoError(t, reader.Flush())
		want := `Permissions Violation for Publish to "` + topic + `"`
		testwait.Eventually(t, want, func() bool { return reader.errs.seen(want) })
	})
	t.Run("refused subscriptions", func(t *testing.T) {
		for _, subject := range []string{"_INBOX.>", natsgrant.JSReadInbox + ".other.*", "notifications.>", dispatch.subject} {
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
