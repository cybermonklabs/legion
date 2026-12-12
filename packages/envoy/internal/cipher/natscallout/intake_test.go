//go:build unix

package natscallout

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestAnIntakeServiceIsAnsweredWithItsGrant(t *testing.T) {
	t.Parallel()
	const receiverAccount = "system:serviceaccount:example-ns:intake-receiver"
	const processorAccount = "system:serviceaccount:example-ns:intake-processor"
	listed, err := config.ParseNATSServices("intake-receiver/-/*="+receiverAccount+" intake-processor/-/*="+processorAccount, boot.Settings{})
	require.NoError(t, err)
	for _, row := range []struct {
		kind                             config.NATSServiceKind
		account, inbox, allowed, refused string
		grant                            natsgrant.Permissions
	}{
		{config.NATSIntakeReceiver, receiverAccount, bus.IntakeReceiverInbox, bus.IntakeDeliverySubjects + ".github.sender.attempt", "$KV." + bus.IntakeStateBucket + ".probe", natsgrant.IntakeReceiver()},
		{config.NATSIntakeProcessor, processorAccount, bus.IntakeProcessorInbox, "$KV." + bus.IntakeStateBucket + ".probe", bus.IntakeDeliverySubjects + ".github.sender.attempt", natsgrant.IntakeProcessor()},
	} {
		t.Run(string(row.kind), func(t *testing.T) {
			keys := testnats.NewCalloutKeys(t)
			adminSeed, adminKey := testnats.User(t)
			server, url := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
			admin, err := testnats.ConnectSeed(t, url, adminSeed)
			require.NoError(t, err)
			t.Cleanup(admin.Close)
			js, err := admin.JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			_, err = js.AddStream(&nats.StreamConfig{Name: bus.IntakeDeliveriesStream, Subjects: []string{bus.IntakeDeliverySubjects + ".>"}})
			require.NoError(t, err)
			_, err = js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.IntakeStateBucket})
			require.NoError(t, err)
			_, err = js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.CIStateBucket})
			require.NoError(t, err)

			// Observe the real decision handed to the answerer, not a second call to serviceGrant.
			// The server then admits that answer and enforces its distinct allowed and refused calls.
			answered := make(chan Decision, 4)
			settings := serviceSettings(t, url, keys)
			settings.Services = listed
			service := startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken}, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
				decision, err := Decide(ctx, deps, services, req)
				if err == nil {
					answered <- decision
				}
				return decision, err
			})
			client := connectService(t, url, hourLong(row.account), row.inbox)
			decision := testwait.Receive(t, "the connected intake token's answer", answered)
			require.Equal(t, string(row.kind)+"/"+row.account, decision.Name)
			require.Equal(t, row.grant, decision.Grant)
			cid, err := client.GetClientID()
			require.NoError(t, err)
			require.Equal(t, decision.Name, authorizedUser(t, server, cid))
			client.answers(t, row.allowed, func(ctx context.Context) error {
				_, err := client.RequestWithContext(ctx, row.allowed, []byte("stored"))
				return err
			})
			client.refused(t, row.refused, []byte("not stored"))
			if row.kind == config.NATSIntakeReceiver {
				client.refused(t, "$KV."+bus.CIStateBucket+".probe", []byte("not stored"))
			}
			_, err = client.SubscribeSync("_INBOX.>")
			require.NoError(t, err)
			require.NoError(t, client.Flush())
			testwait.Eventually(t, "the other clients' inboxes are refused", func() bool { return client.errs.seen(`Permissions Violation for Subscription to "_INBOX.>"`) })
			client.Close()
			service.Close()

			// Leave this kind out while keeping the other one: an unknown token must not fall
			// back to the other intake grant, the listener grant or the host grant.
			var omitted []config.NATSService
			for _, entry := range listed {
				if entry.Kind != row.kind {
					omitted = append(omitted, entry)
				}
			}
			settings.Services = omitted
			registry := metrics.New()
			startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken, Metrics: NewMetrics(registry)}, Decide)
			jsreadHub{server: server, url: url, registry: registry}.refusesUnlisted(t, row.account, row.inbox)
		})
	}
}
