package bus_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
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

type quarantineGrantRig struct {
	server       *testnats.Granted
	listenerSeed string
	client       *bus.Client
	mailbox      jetstream.Consumer
	request      bus.ControllerHistoricalMailRequest
	retained     bus.HistoricalMailCopy
	last         uint64
}

func grantedAs(public string, grant natsgrant.Permissions) testnats.GrantedUser {
	return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}}
}

func startQuarantineGrantRig(t *testing.T, fresh bool) quarantineGrantRig {
	t.Helper()
	ctx := t.Context()
	seed, public := testnats.User(t)
	listenerSeed, listenerPublic := testnats.User(t)
	dispatch := natsgrant.FamilyDeny(natsgrant.Dispatch("host-1", natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
	listener := natsgrant.FamilyDeny(natsgrant.Listener("host-1", natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
	server := testnats.StartGranted(t, grantedAs(public, dispatch), grantedAs(listenerPublic, listener))
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{Environment: testnats.SeedOnly("")})
	admin := testnats.Connect(t, server.AdminURL)
	js, err := jetstream.New(admin)
	require.NoError(t, err)

	client, err := bus.Connect([]string{server.URL()}, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithName(t.Name()))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	streamID, err := client.StreamID(ctx)
	require.NoError(t, err)

	name, ok := bus.SessionConsumerName(quarantineGrantSession)
	require.True(t, ok)
	config := jetstream.ConsumerConfig{
		Durable: name, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: contracts.LegacyAgentSubject(quarantineGrantSession),
	}
	if fresh {
		selection, err := consumernames.CreateSessionBucket(ctx, admin, bus.ConnRequester{Conn: admin}, 1,
			consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1, StreamID: streamID})
		require.NoError(t, err)
		config.Durable = consumernames.FreshName(consumernames.SessionPrefix)
		config.Metadata = consumernames.SessionNaming().Metadata(quarantineGrantSession)
		_, err = selection.Write(ctx, quarantineGrantSession, consumernames.Record{Current: config.Durable, Start: 1}, 0)
		require.NoError(t, err)
	}
	mailbox, err := js.CreateConsumer(ctx, bus.Stream, config)
	require.NoError(t, err)
	ack, err := js.PublishMsg(ctx, &nats.Msg{
		Subject: contracts.LegacyAgentSubject(quarantineGrantSession),
		Data:    []byte(quarantineGrantBody),
		Header:  nats.Header{nats.MsgIdHdr: {"original-transport-id"}},
	})
	require.NoError(t, err)

	request := bus.ControllerHistoricalMailRequest{SessionID: quarantineGrantSession, StreamID: streamID, Sequence: ack.Sequence, Quarantined: true}
	retained, err := client.ReadHistoricalMailCopy(ctx, request)
	require.NoError(t, err)
	return quarantineGrantRig{server: server, listenerSeed: listenerSeed, client: client, mailbox: mailbox, request: request, retained: retained, last: ack.Sequence}
}

func (rig quarantineGrantRig) serveFloor(t *testing.T) {
	t.Helper()
	bustest.ServeHistoricalMailFloor(t, rig.server.URL(), bus.WithEnvironment(testnats.SeedOnly(rig.listenerSeed)))
}

// Under exactly Dispatch's grant, on a server that enforces it, Dispatch reads no session consumer's
// INFO: a direct read of the mailbox floor on its connection is refused. The custody checks of a
// retained Dispatch copy ask a listener under exactly the Listener grant for the floor instead, in
// the fixed mode and in the fresh mode, whose selection the listener reads. The candidate listener's
// check and the operator's both find the copy still pending in the session's mailbox, and once the
// mailbox acknowledges it the candidate's check finds it settled.
func TestHistoricalMailQuarantineAsksAListenerUnderTheDispatchGrant(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"fixed", "fresh"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := startQuarantineGrantRig(t, mode == "fresh")
			rig.serveFloor(t)

			quarantined, settled := rig.client.HistoricalMailQuarantine(ctx, rig.request, rig.retained)
			require.True(t, quarantined, "the candidate's check under Dispatch's grant did not find the undelivered copy pending")
			require.False(t, settled)
			pending, settled, _ := rig.client.HistoricalMailOperatorQuarantine(ctx, rig.request, rig.retained)
			require.True(t, pending, "the operator's check under Dispatch's grant did not find the undelivered copy pending")
			require.False(t, settled)

			delivered, err := rig.mailbox.Next(jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
			require.NoError(t, err)
			require.NoError(t, delivered.DoubleAck(ctx))
			quarantined, settled = rig.client.HistoricalMailQuarantine(ctx, rig.request, rig.retained)
			require.False(t, quarantined)
			require.True(t, settled, "the candidate's check under Dispatch's grant did not find the acknowledged copy settled")

			fixed, ok := bus.SessionConsumerName(quarantineGrantSession)
			require.True(t, ok)
			_, err = rig.client.ReadHistoricalMailboxFloor(ctx, rig.request.StreamID, quarantineGrantSession, rig.last)
			require.Error(t, err, "Dispatch's grant must not read a session consumer's INFO itself")
			require.ErrorContains(t, err, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+fixed)
		})
	}
}

// With no listener answering the floor request, both custody checks report the copy as neither
// pending nor settled, and the request names ErrHistoricalMailFloorUnanswered. Once a listener
// answers, the same checks find the copy pending.
func TestHistoricalMailQuarantineStaysUnsettledWithoutAListener(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := startQuarantineGrantRig(t, false)

	_, err := rig.client.RequestHistoricalMailboxFloor(ctx, bus.HistoricalMailFloorRequest{
		StreamID: rig.request.StreamID, SessionID: quarantineGrantSession, Last: rig.last,
	})
	require.ErrorIs(t, err, bus.ErrHistoricalMailFloorUnanswered)
	quarantined, settled := rig.client.HistoricalMailQuarantine(ctx, rig.request, rig.retained)
	require.False(t, quarantined, "the candidate's check found the copy pending with no listener to read its mailbox")
	require.False(t, settled)
	pending, settled, _ := rig.client.HistoricalMailOperatorQuarantine(ctx, rig.request, rig.retained)
	require.False(t, pending, "the operator's check found the copy pending with no listener to read its mailbox")
	require.False(t, settled)

	rig.serveFloor(t)
	quarantined, settled = rig.client.HistoricalMailQuarantine(ctx, rig.request, rig.retained)
	require.True(t, quarantined, "the candidate's check did not find the copy pending once a listener answered")
	require.False(t, settled)
}

// TestTheHistoricalMailFloorProbeAnswersOnlyForTheServedStream holds that, under Dispatch's grant,
// the floor probe ends ErrHistoricalMailFloorUnanswered while no listener serves the floor queue.
// Once a listener under the Listener grant serves it, the probe for the served notification stream
// is answered, and a probe for another stream is refused with a reply that names that stream.
func TestTheHistoricalMailFloorProbeAnswersOnlyForTheServedStream(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := startQuarantineGrantRig(t, false)

	require.ErrorIs(t, rig.client.ProbeHistoricalMailFloor(ctx, rig.request.StreamID), bus.ErrHistoricalMailFloorUnanswered)

	rig.serveFloor(t)
	require.NoError(t, rig.client.ProbeHistoricalMailFloor(ctx, rig.request.StreamID))
	err := rig.client.ProbeHistoricalMailFloor(ctx, "another-stream")
	require.ErrorIs(t, err, bus.ErrHistoricalMailFloorRefused)
	require.ErrorContains(t, err, `the probe names stream "another-stream"`)
}
