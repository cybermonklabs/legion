package bus_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
)

const quarantineGrantSession = "ses_quarantine_grant"

const quarantineGrantBody = `{
 "topic":"notifications.agent.ses_quarantine_grant",
 "source":"dispatch", "event_id":"historical-event", "source_event_id":"old-3",
 "source_session":"ses_search", "dedupe_key":"old-key", "issued_at":1700000000000,
 "payload_summary":"held", "trace_id":"historical-trace",
 "payload":"{\"issue_key\":\"TEST-1\",\"actor\":{\"id\":\"alex\"},\"text\":\"one\\ntwo\"}"
}`

// Under exactly Dispatch's grant, on a server that enforces it, the custody checks of a retained
// Dispatch copy read the session selection bucket and the session consumer's INFO: the candidate
// listener's check and the operator's both find the copy still pending in the session's mailbox,
// and once the mailbox acknowledges it the candidate's check finds it settled. A grant that refuses
// either read answers neither, so the checks report the copy as neither pending nor settled.
func TestHistoricalMailQuarantineReadsTheMailboxUnderTheDispatchGrant(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	seed, public := testnats.User(t)
	dispatch := natsgrant.FamilyDeny(natsgrant.Dispatch("host-1", natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: dispatch.Publish, Deny: dispatch.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: dispatch.Subscribe, Deny: dispatch.SubscribeDeny},
	}})
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{Environment: testnats.SeedOnly("")})
	admin := testnats.Connect(t, server.AdminURL)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	name, ok := bus.SessionConsumerName(quarantineGrantSession)
	require.True(t, ok)
	mailbox, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
		Durable: name, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: contracts.LegacyAgentSubject(quarantineGrantSession),
	})
	require.NoError(t, err)
	ack, err := js.PublishMsg(ctx, &nats.Msg{
		Subject: contracts.LegacyAgentSubject(quarantineGrantSession),
		Data:    []byte(quarantineGrantBody),
		Header:  nats.Header{nats.MsgIdHdr: {"original-transport-id"}},
	})
	require.NoError(t, err)

	client, err := bus.Connect([]string{server.URL()}, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithName(t.Name()))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	streamID, err := client.StreamID(ctx)
	require.NoError(t, err)
	request := bus.ControllerHistoricalMailRequest{SessionID: quarantineGrantSession, StreamID: streamID, Sequence: ack.Sequence, Quarantined: true}
	retained, err := client.ReadHistoricalMailCopy(ctx, request)
	require.NoError(t, err)

	quarantined, settled := client.HistoricalMailQuarantine(ctx, request, retained)
	require.True(t, quarantined, "the candidate's check under Dispatch's grant did not find the undelivered copy pending in %s", name)
	require.False(t, settled)
	pending, settled := client.HistoricalMailOperatorQuarantine(ctx, request, retained)
	require.True(t, pending, "the operator's check under Dispatch's grant did not find the undelivered copy pending in %s", name)
	require.False(t, settled)

	delivered, err := mailbox.Next(jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
	require.NoError(t, err)
	require.NoError(t, delivered.DoubleAck(ctx))
	quarantined, settled = client.HistoricalMailQuarantine(ctx, request, retained)
	require.False(t, quarantined)
	require.True(t, settled, "the candidate's check under Dispatch's grant did not find the acknowledged copy settled in %s", name)
}
