package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	historicalTestSession   = "ses_historical_mailbox"
	historicalTestSuccessor = "ses_live_controller"
	historicalTestRole      = "legion-historical-controller"
)

const historicalTestBody = `{
 "topic":"notifications.agent.ses_historical_mailbox",
 "source":"dispatch", "event_id":"historical-event", "source_event_id":"old-3",
 "source_session":"ses_search", "dedupe_key":"old-key", "issued_at":1700000000000,
 "payload_summary":"held", "trace_id":"historical-trace",
 "payload":"{\"issue_key\":\"TEST-1\",\"actor\":{\"id\":\"alex\"},\"text\":\"one\\ntwo\"}",
 "future_field":{"value":[0,"☃"]}
}`

type historicalMailTestRig struct {
	client    *bus.Client
	database  *store.Store
	gate      *store.ControllerDeliveryGate
	js        jetstream.JetStream
	stream    jetstream.Stream
	consumer  jetstream.Consumer
	request   bus.ControllerHistoricalMailRequest
	stored    bus.StoredMessage
	proxy     *testnats.Proxy
	url       string
	stopFloor func(*testing.T)
}

func setupHistoricalMailTest(t *testing.T, viaProxy bool) historicalMailTestRig {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	gate := store.NewControllerDeliveryGate(database.Pool)
	require.NoError(t, gate.Initialize(ctx, map[string]string{historicalTestRole: historicalTestSuccessor}))
	_, url := testnats.Start(t)
	via := url
	var proxy *testnats.Proxy
	if viaProxy {
		proxy = testnats.StartProxy(t, url)
		via = proxy.URL()
	}
	client := connectDispatchPublisher(t, url, via)
	stopFloor := serveHistoricalMailFloor(t, url)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	stream, err := js.Stream(ctx, bus.Stream)
	require.NoError(t, err)
	info, err := stream.Info(ctx)
	require.NoError(t, err)
	info.Config.AllowAtomicPublish = false
	stream, err = js.UpdateStream(ctx, info.Config)
	require.NoError(t, err)
	name, ok := bus.SessionConsumerName(historicalTestSession)
	require.True(t, ok)
	consumer, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: name, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: contracts.LegacyAgentSubject(historicalTestSession),
	})
	require.NoError(t, err)
	msg := &nats.Msg{
		Subject: contracts.LegacyAgentSubject(historicalTestSession),
		Data:    []byte(historicalTestBody),
		Header:  nats.Header{nats.MsgIdHdr: {"original-transport-id"}, "X-Historical": {"first", "second"}},
	}
	ack, err := js.PublishMsg(ctx, msg)
	require.NoError(t, err)
	id, err := client.StreamID(ctx)
	require.NoError(t, err)
	request := bus.ControllerHistoricalMailRequest{SessionID: historicalTestSession, StreamID: id, Sequence: ack.Sequence}
	stored, err := client.StoredCopyAt(ctx, ack.Sequence)
	require.NoError(t, err)
	require.NotEmpty(t, stored.HeaderBlock)
	require.Equal(t, []byte(historicalTestBody), stored.Data)
	return historicalMailTestRig{client: client, database: database, gate: gate, js: js, stream: stream, consumer: consumer, request: request, stored: stored, proxy: proxy, url: url, stopFloor: stopFloor}
}

func serveHistoricalMailFloor(t *testing.T, url string) func(*testing.T) {
	t.Helper()
	responder, err := envoybustest.Connect([]string{url})
	require.NoError(t, err)
	t.Cleanup(responder.Close)
	sub, err := responder.ServeHistoricalMailFloor(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, responder.Connection().FlushWithContext(testwait.Context(t)))
	return func(t *testing.T) {
		t.Helper()
		require.NoError(t, sub.Unsubscribe())
		require.NoError(t, responder.Connection().FlushWithContext(testwait.Context(t)))
	}
}

func silentHistoricalMailFloor(t *testing.T, url string) func(*testing.T) {
	t.Helper()
	silent, err := envoybustest.Connect([]string{url})
	require.NoError(t, err)
	t.Cleanup(silent.Close)
	sub, err := silent.Connection().Subscribe(bus.HistoricalMailFloorSubject, func(*nats.Msg) {})
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, silent.Connection().FlushWithContext(testwait.Context(t)))
	return func(t *testing.T) {
		t.Helper()
		require.NoError(t, sub.Unsubscribe())
		require.NoError(t, silent.Connection().FlushWithContext(testwait.Context(t)))
	}
}

func (rig historicalMailTestRig) relayCustody(t *testing.T, req bus.ControllerHistoricalMailRequest, delivery *jetstream.MsgMetadata) bus.ControllerHistoricalMailRequest {
	t.Helper()
	info, err := rig.consumer.Info(t.Context())
	require.NoError(t, err)
	require.Equal(t, info.Name, delivery.Consumer)
	require.Equal(t, req.Sequence, delivery.Sequence.Stream)
	req.Quarantined = true
	req.ConsumerName, req.ConsumerCreatedAt = delivery.Consumer, &info.Created
	req.ConsumerSequence, req.ConsumerDeliveries = delivery.Sequence.Consumer, delivery.NumDelivered
	return req
}

func (rig historicalMailTestRig) quarantine(t *testing.T, delivery *jetstream.MsgMetadata) {
	t.Helper()
	request := rig.request
	request.Quarantined = true
	if delivery != nil {
		request = rig.relayCustody(t, request, delivery)
	}
	answer, err := rig.gate.RecordHistoricalDispatchMail(t.Context(), rig.client, request)
	require.NoError(t, err)
	require.True(t, answer.Recorded)
	require.True(t, answer.Quarantined)
	require.False(t, answer.Settled)
}

func historicalHandoverPrincipals(t *testing.T, rig historicalMailTestRig, principals map[string]string) jetstream.KeyValue {
	t.Helper()
	ctx := t.Context()
	known, err := rig.js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bus.KnownSessionBucket})
	require.NoError(t, err)
	for sessionID, principal := range principals {
		writeHistoricalHandoverPrincipal(t, known, sessionID, principal)
	}
	return known
}

func writeHistoricalHandoverPrincipal(t *testing.T, known jetstream.KeyValue, sessionID, principal string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"session_id": sessionID, "principal": principal, "principal_recorded": true, "last_seen": time.Now().UnixMilli(),
	})
	require.NoError(t, err)
	_, err = known.Put(t.Context(), sessionID, body)
	require.NoError(t, err)
}

func (rig historicalMailTestRig) delivery() store.HistoricalDispatchMailDelivery {
	return store.HistoricalDispatchMailDelivery{
		StreamID: rig.request.StreamID, Sequence: rig.request.Sequence,
		AuthorizationKind: "owner-disposition", AuthorizationRef: "dispatch://TEST-1/comment/592308da-7d0e-4d82-862a-329ea2e0ed80", Operator: "operator@example.test",
	}
}

func (rig historicalMailTestRig) requireDelivery(t *testing.T, ctx context.Context, result store.HistoricalDispatchMailDeliveryResult, destination string) {
	t.Helper()
	stored, err := rig.client.LastStoredMessage(ctx, contracts.LegacyAgentSubject(destination))
	require.NoError(t, err)
	require.Greater(t, result.Sequence, rig.request.Sequence)
	require.Equal(t, result.Sequence, stored.Sequence)
	require.Equal(t, contracts.LegacyAgentSubject(destination), stored.Subject)
	header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
	require.NoError(t, err)
	require.Equal(t, []string{"first", "second"}, header.Values("X-Historical"))
	require.Empty(t, header.Get(bus.ControllerDeliveryEpochHeader))
	var packet map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(stored.Data, &packet))
	require.JSONEq(t, `{"value":[0,"☃"]}`, string(packet["future_field"]))
	delete(packet, "dispatch_deliberate")
	delete(packet, "topic")
	rest, err := json.Marshal(packet)
	require.NoError(t, err)
	var original map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(historicalTestBody), &original))
	delete(original, "topic")
	want, err := json.Marshal(original)
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(rest))
	envelope, err := listenerwire.DecodeDeliveryEnvelope(stored.Data)
	require.NoError(t, err)
	require.Equal(t, stored.Subject, envelope.Topic)
	require.Equal(t, contracts.ControllerDeliveryDeliberate, envelope.DispatchDeliveryClass())
	var seq uint64
	var auth string
	require.NoError(t, rig.database.Pool.QueryRow(ctx, `select delivered_sequence, authorization_ref from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`, rig.request.StreamID, rig.request.Sequence).Scan(&seq, &auth))
	require.Equal(t, result.Sequence, seq)
	require.Equal(t, rig.delivery().AuthorizationRef, auth)
}

func TestHistoricalDispatchMailCustody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	startup := startupState{
		env: bootEnvironment(nil), ctx: ctx, natsClient: rig.client, database: rig.database,
		boot: bootConfig{Roles: dispatchroles.All, ControllerDeliveryGate: true, WorkerOutboxHold: true},
	}
	stop, err := startup.startControllerDeliveryService("historical-mail-test", []string{rig.url})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NotNil(t, startup.outboxRelease)
	select {
	case <-startup.outboxRelease:
		t.Fatal("starting the custody responder released the outbox")
	default:
	}
	call := func(request bus.ControllerHistoricalMailRequest) (bus.ControllerHistoricalMailAnswer, error) {
		return bus.ControllerDeliveryRequest[bus.ControllerHistoricalMailAnswer](ctx, rig.client, "record-historical-mail", request)
	}
	for _, wrong := range []bus.ControllerHistoricalMailRequest{
		{SessionID: "ses_wrong_mailbox", StreamID: rig.request.StreamID, Sequence: rig.request.Sequence},
		{SessionID: historicalTestSession, StreamID: "another-stream", Sequence: rig.request.Sequence},
		{SessionID: historicalTestSession, StreamID: rig.request.StreamID, Sequence: rig.request.Sequence + 1},
	} {
		_, err := call(wrong)
		require.Error(t, err)
	}
	_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
	require.ErrorIs(t, err, store.ErrHistoricalDispatchMailAbsent)
	var count int
	require.NoError(t, rig.database.Pool.QueryRow(ctx, `select count(*) from historical_dispatch_mail`).Scan(&count))
	require.Zero(t, count)

	var answers [2]bus.ControllerHistoricalMailAnswer
	var errs [2]error
	var calls sync.WaitGroup
	for i := range answers {
		calls.Go(func() { answers[i], errs[i] = call(rig.request) })
	}
	calls.Wait()
	for i := range answers {
		require.NoError(t, errs[i])
		require.True(t, answers[i].Recorded)
	}
	require.NotEqual(t, answers[0].Created, answers[1].Created)
	generation, err := rig.client.HistoricalMailStreamFromLeader(ctx)
	require.NoError(t, err)
	listed, err := bus.ControllerDeliveryRequest[bus.ControllerHistoricalMailListAnswer](ctx, rig.client, "list-historical-mail-custody",
		bus.ControllerHistoricalMailListRequest{StreamID: generation.ID, StreamEpoch: generation.Epoch})
	require.NoError(t, err)
	require.Equal(t, bus.ControllerHistoricalMailListAnswer{
		Rows:  []bus.ControllerHistoricalMailListRow{{Sequence: rig.request.Sequence, Subject: rig.stored.Subject, StoredAt: rig.stored.Time}},
		Total: 1,
	}, listed)
	var data, header []byte
	var event, issue, author, source, dedupe, messageID, subject string
	var storedAt int64
	require.NoError(t, rig.database.Pool.QueryRow(ctx, `
		select data, header_block, event_id, issue_key, author, source_session, dedupe_key, message_id, subject,
		       trunc(extract(epoch from stored_at) * 1000000)::bigint
		from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
		rig.request.StreamID, rig.request.Sequence).Scan(&data, &header, &event, &issue, &author, &source, &dedupe, &messageID, &subject, &storedAt))
	require.Equal(t, []byte(historicalTestBody), data)
	require.Equal(t, rig.stored.HeaderBlock, header)
	require.Equal(t, "historical-event", event)
	require.Equal(t, "TEST-1", issue)
	require.Equal(t, "alex", author)
	require.Equal(t, "ses_search", source)
	require.Equal(t, "old-key", dedupe)
	require.Equal(t, "original-transport-id", messageID)
	require.Equal(t, contracts.LegacyAgentSubject(historicalTestSession), subject)
	require.Equal(t, rig.stored.Time.UnixMicro(), storedAt)
	require.NoError(t, rig.database.Pool.QueryRow(ctx, `select count(*) from historical_dispatch_mail`).Scan(&count))
	require.Equal(t, 1, count)
	_, err = rig.database.Pool.Exec(ctx, `update historical_dispatch_mail set header_block = '\x00'::bytea`)
	require.NoError(t, err)
	_, err = call(rig.request)
	require.Error(t, err, "the responder must read back the same evidence before confirming")

	marked := bytes.Replace([]byte(historicalTestBody), []byte(`"source":"dispatch"`), []byte(`"source":"dispatch","dispatch_deliberate":true`), 1)
	ack, err := rig.js.Publish(ctx, subject, marked)
	require.NoError(t, err)
	probe := rig.request
	probe.Sequence = ack.Sequence
	_, err = call(probe)
	require.Error(t, err, "already classified mail must not enter historical custody")
	malformed := bytes.Replace([]byte(historicalTestBody), []byte(`"source_session":"ses_search"`), []byte(`"source_session":17`), 1)
	ack, err = rig.js.Publish(ctx, subject, malformed)
	require.NoError(t, err)
	probe.Sequence = ack.Sequence
	answer, err := call(probe)
	require.NoError(t, err)
	require.Equal(t, bus.ControllerHistoricalMailAnswer{Recorded: true, Created: true}, answer)
	require.NoError(t, rig.database.Pool.QueryRow(ctx, `
		select data, event_id, source_session from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
		probe.StreamID, probe.Sequence).Scan(&data, &event, &source))
	require.Equal(t, malformed, data)
	require.Equal(t, "historical-event", event)
	require.Empty(t, source)

	command := []string{"deliver-historical-mail", "--stream-id", rig.request.StreamID, "--sequence", "1"}
	var out, stderr bytes.Buffer
	require.Equal(t, 64, runSubcommand(ctx, command, bootEnvironment(nil), &out, &stderr))
	require.Contains(t, stderr.String(), "authorization")
	require.Empty(t, out.String())
}

// TestDeliverHistoricalMailExitsThreeAtOnceWithNoFloorResponder runs deliver-historical-mail for an
// inventory-only copy while no listener of this release answers the floor probe, as on the way back
// to released listeners. It exits 3 within the broker bound with the line that names no listener and
// the unanswered probe, with the copy still retained, publishes nothing and binds no permit.
func TestDeliverHistoricalMailExitsThreeAtOnceWithNoFloorResponder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	answer, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
	require.NoError(t, err)
	require.Equal(t, bus.ControllerHistoricalMailAnswer{Recorded: true, Created: true}, answer)
	rig.stopFloor(t)
	before, err := rig.stream.Info(ctx)
	require.NoError(t, err)
	authorization := rig.delivery()
	env := bootEnvironment(map[string]string{
		"DATABASE_URL": rig.database.Pool.Config().ConnString(),
		"NATS_URLS":    rig.url,
	})
	args := []string{"deliver-historical-mail", "--stream-id", authorization.StreamID,
		"--sequence", strconv.FormatUint(authorization.Sequence, 10), "--operator", authorization.Operator,
		"--authorization-kind", authorization.AuthorizationKind, "--authorization-ref", authorization.AuthorizationRef}
	var out, stderr bytes.Buffer
	started := time.Now()
	code := runSubcommand(ctx, args, env, &out, &stderr)
	took := time.Since(started)
	require.Equal(t, 3, code, "stdout %q, stderr %q", out.String(), stderr.String())
	require.Contains(t, stderr.String(), store.ErrHistoricalDispatchMailUnknown.Error())
	require.Contains(t, stderr.String(), store.ErrHistoricalMailNoListener.Error(), "exit 3 must say that no listener of this release answered")
	require.Contains(t, stderr.String(), bus.ErrHistoricalMailFloorUnanswered.Error(), "exit 3 must say that no listener answered the floor")
	require.Empty(t, out.String())
	require.Less(t, took, bus.PublishBound-time.Second, "with no floor responder the runner must end at once, not wait out the broker bound")
	after, err := rig.stream.Info(ctx)
	require.NoError(t, err)
	require.Equal(t, before.State.LastSeq, after.State.LastSeq, "an UNKNOWN delivery must publish nothing")
	require.LessOrEqual(t, after.State.FirstSeq, rig.request.Sequence, "the copy must still be retained when the runner ends")
	var bound bool
	require.NoError(t, rig.database.Pool.QueryRow(ctx, `select permit_id is not null or operator_quarantined_at is not null from historical_dispatch_mail`).Scan(&bound))
	require.False(t, bound, "an UNKNOWN delivery must bind no permit")
}

// TestAWorkerWithTheGateOffRecordsHistoricalMail starts the worker's service with
// DISPATCH_CONTROLLER_DELIVERY_GATE off and an uninitialized delivery projection. It answers
// record-historical-mail as a takeover asks it, writing the copy to custody, and lists custody,
// while it answers no delivery operation.
func TestAWorkerWithTheGateOffRecordsHistoricalMail(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	client := connectDispatchPublisher(t, url, url)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	ack, err := js.PublishMsg(ctx, &nats.Msg{
		Subject: contracts.LegacyAgentSubject(historicalTestSession),
		Data:    []byte(historicalTestBody),
		Header:  nats.Header{nats.MsgIdHdr: {"original-transport-id"}},
	})
	require.NoError(t, err)
	streamID, err := client.StreamID(ctx)
	require.NoError(t, err)

	startup := startupState{
		env: bootEnvironment(nil), ctx: ctx, natsClient: client, database: database,
		boot: bootConfig{Roles: dispatchroles.All},
	}
	stop, err := startup.startControllerDeliveryService("gate-off-worker", []string{url})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.Nil(t, startup.outboxRelease)

	var answer bus.ControllerHistoricalMailAnswer
	err = testwait.Until(t, "the gate-off worker's custody service to answer record-historical-mail", func() (error, bool) {
		recorded, requestErr := bus.ControllerDeliveryRequest[bus.ControllerHistoricalMailAnswer](ctx, client, bus.ControllerHistoricalMailOperation,
			bus.ControllerHistoricalMailRequest{SessionID: historicalTestSession, StreamID: streamID, Sequence: ack.Sequence, Quarantined: true})
		answer = recorded
		return requestErr, !errors.Is(requestErr, nats.ErrNoResponders)
	})
	require.NoError(t, err)
	require.True(t, answer.Recorded)
	require.True(t, answer.Created)
	_, err = client.ControllerDeliveryState(ctx, historicalTestSession)
	require.ErrorIs(t, err, nats.ErrNoResponders, "a worker with the gate off answers no delivery operation")
	var event, subject string
	require.NoError(t, database.Pool.QueryRow(ctx, `select event_id, subject from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
		streamID, ack.Sequence).Scan(&event, &subject))
	require.Equal(t, "historical-event", event)
	require.Equal(t, contracts.LegacyAgentSubject(historicalTestSession), subject)

	generation, err := client.HistoricalMailStreamFromLeader(ctx)
	require.NoError(t, err)
	listed, err := bus.ControllerDeliveryRequest[bus.ControllerHistoricalMailListAnswer](ctx, client, bus.ControllerHistoricalMailListOperation,
		bus.ControllerHistoricalMailListRequest{StreamID: generation.ID, StreamEpoch: generation.Epoch})
	require.NoError(t, err)
	require.Equal(t, uint64(1), listed.Total)

	_, err = store.NewControllerDeliveryGate(database.Pool).PendingClaimChanges(ctx)
	require.ErrorIs(t, err, store.ErrControllerDeliveryUninitialized, "recording custody installs no delivery projection")
}

// TestAGateOffWorkerStartedWhileNATSIsDownRecordsHistoricalMailOnceNATSAnswers starts the gate-off
// worker's service while its NATS URL refuses every connection. The start returns, nothing answers
// record-historical-mail while the URL is down, and once the URL takes connections the service
// answers it and writes the copy to custody.
func TestAGateOffWorkerStartedWhileNATSIsDownRecordsHistoricalMailOnceNATSAnswers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	client := connectDispatchPublisher(t, url, url)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	ack, err := js.PublishMsg(ctx, &nats.Msg{
		Subject: contracts.LegacyAgentSubject(historicalTestSession),
		Data:    []byte(historicalTestBody),
		Header:  nats.Header{nats.MsgIdHdr: {"original-transport-id"}},
	})
	require.NoError(t, err)
	streamID, err := client.StreamID(ctx)
	require.NoError(t, err)

	down := testnats.StartProxy(t, url)
	down.Cut()
	startup := startupState{
		env: bootEnvironment(nil), ctx: ctx, natsClient: client, database: database,
		boot: bootConfig{Roles: dispatchroles.All},
	}
	stop, err := startup.startControllerDeliveryService("gate-off-late-worker", []string{down.URL()})
	require.NoError(t, err)
	t.Cleanup(stop)
	record := func() (bus.ControllerHistoricalMailAnswer, error) {
		return bus.ControllerDeliveryRequest[bus.ControllerHistoricalMailAnswer](ctx, client, bus.ControllerHistoricalMailOperation,
			bus.ControllerHistoricalMailRequest{SessionID: historicalTestSession, StreamID: streamID, Sequence: ack.Sequence, Quarantined: true})
	}
	_, err = record()
	require.ErrorIs(t, err, nats.ErrNoResponders, "nothing answers record-historical-mail while the service's NATS URL is down")

	down.Restore()
	var answer bus.ControllerHistoricalMailAnswer
	err = testwait.Until(t, "the custody service to answer record-historical-mail once its NATS URL takes connections", func() (error, bool) {
		recorded, requestErr := record()
		answer = recorded
		return requestErr, !errors.Is(requestErr, nats.ErrNoResponders)
	})
	require.NoError(t, err)
	require.True(t, answer.Recorded)
	require.True(t, answer.Created)
	var subject string
	require.NoError(t, database.Pool.QueryRow(ctx, `select subject from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
		streamID, ack.Sequence).Scan(&subject))
	require.Equal(t, contracts.LegacyAgentSubject(historicalTestSession), subject)
}

func TestHistoricalDispatchMailOperator(t *testing.T) {
	t.Parallel()
	t.Run("operator reads the brokers selected fresh durable", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		fixed, _ := bus.SessionConsumerName(historicalTestSession)
		require.NoError(t, rig.stream.DeleteConsumer(ctx, fixed))
		selection, err := consumernames.CreateSessionBucket(ctx, rig.client.Connection(), bus.ConnRequester{Conn: rig.client.Connection()}, 1,
			consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1, StreamID: rig.request.StreamID})
		require.NoError(t, err)
		fresh := consumernames.FreshName(consumernames.SessionPrefix)
		_, err = rig.stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
			Durable: fresh, AckPolicy: jetstream.AckExplicitPolicy,
			FilterSubject: contracts.LegacyAgentSubject(historicalTestSession),
			Metadata:      consumernames.SessionNaming().Metadata(historicalTestSession),
		})
		require.NoError(t, err)
		revision, err := selection.Write(ctx, historicalTestSession, consumernames.Record{Current: fresh, Start: 1}, 0)
		require.NoError(t, err)
		ack, err := rig.js.Publish(ctx, contracts.LegacyAgentSubject(historicalTestSession), []byte(historicalTestBody))
		require.NoError(t, err)
		rig.request.Sequence = ack.Sequence
		recorded, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
		require.NoError(t, err)
		require.True(t, recorded.Recorded)
		result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		require.Greater(t, result.Sequence, ack.Sequence)
		selected, after, err := selection.Read(ctx, historicalTestSession)
		require.NoError(t, err)
		require.Equal(t, fresh, selected.Current)
		require.Equal(t, revision, after)
	})
	t.Run("operator releases an inventory only copy during the hold", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		answer, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
		require.NoError(t, err)
		require.Equal(t, bus.ControllerHistoricalMailAnswer{Recorded: true, Created: true}, answer)
		original, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		delivery, err := original.Metadata()
		require.NoError(t, err)
		require.Equal(t, rig.request.Sequence, delivery.Sequence.Stream)
		require.Equal(t, []byte(historicalTestBody), original.Data())
		before, err := rig.client.ReadHistoricalMailboxFloor(ctx, rig.request.StreamID, historicalTestSession, rig.request.Sequence)
		require.NoError(t, err)
		require.Equal(t, rig.request.Sequence, before.Delivered.Stream)
		require.Equal(t, 1, before.AckPending)
		require.Less(t, before.AckFloor, rig.request.Sequence)

		result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		require.False(t, result.AlreadyDelivered)
		require.Equal(t, rig.request.Sequence+3, result.Sequence)
		rig.requireDelivery(t, ctx, result, historicalTestSession)
		answer, err = rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
		require.NoError(t, err)
		require.Equal(t, bus.ControllerHistoricalMailAnswer{Recorded: true, DeliveredSequence: result.Sequence}, answer)
		after, err := rig.client.ReadHistoricalMailboxFloor(ctx, rig.request.StreamID, historicalTestSession, result.Sequence)
		require.NoError(t, err)
		require.Equal(t, before.AckFloor, after.AckFloor)
		require.Equal(t, before.AckPending, after.AckPending)
		var operatorQuarantine bool
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `select operator_quarantined_at is not null from historical_dispatch_mail`).Scan(&operatorQuarantine))
		require.True(t, operatorQuarantine)
	})
	t.Run("stopped mailbox below the copy stays unknown", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
		require.NoError(t, err)
		name, ok := bus.SessionConsumerName(historicalTestSession)
		require.True(t, ok)
		require.NoError(t, rig.stream.DeleteConsumer(ctx, name))
		resume, err := json.Marshal(bus.SessionResumeRecord{StreamID: rig.request.StreamID, Floor: rig.request.Sequence - 1})
		require.NoError(t, err)
		stored, err := rig.js.Publish(ctx, bus.SessionResumeSubject(historicalTestSession), resume)
		require.NoError(t, err)
		floor, err := rig.client.ReadHistoricalMailboxFloor(ctx, rig.request.StreamID, historicalTestSession, stored.Sequence)
		require.NoError(t, err)
		require.Equal(t, "resume", floor.Source)
		require.Less(t, floor.AckFloor, rig.request.Sequence)

		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
		after, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, stored.Sequence, after.State.LastSeq)
		var bound bool
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `select permit_id is not null or operator_quarantined_at is not null from historical_dispatch_mail`).Scan(&bound))
		require.False(t, bound)
	})
	t.Run("a bound permit publishes once from custody after the original is acknowledged", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, true)
		_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
		require.NoError(t, err)
		original, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		delivery, err := original.Metadata()
		require.NoError(t, err)
		require.Equal(t, rig.request.Sequence, delivery.Sequence.Stream)
		bound := rig.proxy.WithholdPublishAck(bus.Stream, rig.request.Sequence+1)
		defer bound.Drop()
		type outcome struct {
			result store.HistoricalDispatchMailDeliveryResult
			err    error
		}
		done := make(chan outcome, 1)
		go func() {
			result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
			done <- outcome{result, err}
		}()
		select {
		case <-bound.Held():
		case got := <-done:
			t.Fatalf("operator exited before the pending permit reached JetStream: %v", got.err)
		case <-time.After(bus.PublishBound):
			t.Fatal("the pending permit never reached JetStream")
		}
		require.NoError(t, original.DoubleAck(ctx))
		bound.Release()
		var delivered store.HistoricalDispatchMailDeliveryResult
		select {
		case got := <-done:
			require.NoError(t, got.err, "the send reads no original again, so the bound permit publishes from custody")
			delivered = got.result
		case <-time.After(bus.PublishBound * 2):
			t.Fatal("operator did not publish the bound permit")
		}
		require.False(t, delivered.AlreadyDelivered)
		rig.requireDelivery(t, ctx, delivered, historicalTestSession)
		again, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		require.True(t, again.AlreadyDelivered)
		require.Equal(t, delivered.Sequence, again.Sequence)
		after, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, delivered.Sequence, after.State.LastSeq, "the bound permit publishes exactly one replacement")
	})
	t.Run("ordinary ACK after inventory cannot release a replacement", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		answer, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
		require.NoError(t, err)
		require.True(t, answer.Recorded)
		ordinary, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		delivery, err := ordinary.Metadata()
		require.NoError(t, err)
		require.Equal(t, rig.request.Sequence, delivery.Sequence.Stream)
		require.Equal(t, rig.stored.Subject, ordinary.Subject())
		require.Equal(t, []byte(historicalTestBody), ordinary.Data())
		require.NoError(t, ordinary.DoubleAck(ctx))
		boundary, err := rig.client.HistoricalMailInventoryBoundary(ctx)
		require.NoError(t, err)
		floor, err := rig.client.ReadHistoricalMailboxFloor(ctx, boundary.StreamID, historicalTestSession, boundary.LastSequence)
		require.NoError(t, err)
		require.True(t, floor.Covers(rig.stored.Subject, rig.request.Sequence))
		require.GreaterOrEqual(t, floor.AckFloor, rig.request.Sequence)
		claimed := rig.relayCustody(t, rig.request, delivery)
		answer, err = rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, claimed)
		require.NoError(t, err)
		require.True(t, answer.Recorded)
		require.False(t, answer.Quarantined)
		require.True(t, answer.Settled)

		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailDenied)
		after, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, boundary.LastSequence, after.State.LastSeq, "no new permit or replacement may reach JetStream")
		var original []byte
		var bound bool
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `
			select data, permit_id is not null from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
			rig.request.StreamID, rig.request.Sequence).Scan(&original, &bound))
		require.Equal(t, []byte(historicalTestBody), original)
		require.False(t, bound)
	})
	t.Run("out of order ordinary ACK cannot authorize quarantine", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		later, err := rig.js.Publish(ctx, rig.stored.Subject, []byte(historicalTestBody))
		require.NoError(t, err)
		earlier, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		earlierMeta, err := earlier.Metadata()
		require.NoError(t, err)
		require.Equal(t, rig.request.Sequence, earlierMeta.Sequence.Stream)
		ordinary, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		delivery, err := ordinary.Metadata()
		require.NoError(t, err)
		require.Equal(t, later.Sequence, delivery.Sequence.Stream)
		require.NoError(t, ordinary.DoubleAck(ctx))
		req := rig.request
		req.Sequence = later.Sequence
		answer, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
		require.NoError(t, err)
		require.True(t, answer.Recorded)
		floor, err := rig.client.ReadHistoricalMailboxFloor(ctx, rig.request.StreamID, historicalTestSession, later.Sequence)
		require.NoError(t, err)
		require.Less(t, floor.AckFloor, later.Sequence)
		require.Equal(t, 1, floor.AckPending)
		req.Quarantined = true
		for _, request := range []bus.ControllerHistoricalMailRequest{req, rig.relayCustody(t, req, delivery)} {
			answer, err = rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, request)
			require.NoError(t, err)
			require.True(t, answer.Recorded)
			require.False(t, answer.Quarantined)
			require.False(t, answer.Settled)
		}
		in := rig.delivery()
		in.Sequence = req.Sequence
		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
		after, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, later.Sequence, after.State.LastSeq)
	})
	t.Run("candidate can quarantine the exact pending relay delivery", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		marker, err := rig.js.Publish(ctx, rig.stored.Subject, []byte(`{"source":"envoy"}`))
		require.NoError(t, err)
		original, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		delivery, err := original.Metadata()
		require.NoError(t, err)
		require.Equal(t, rig.request.Sequence, delivery.Sequence.Stream)
		later, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		laterDelivery, err := later.Metadata()
		require.NoError(t, err)
		require.Equal(t, marker.Sequence, laterDelivery.Sequence.Stream)
		rig.quarantine(t, delivery)
		require.NoError(t, original.DoubleAck(ctx))
		rig.quarantine(t, delivery)
		result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		rig.requireDelivery(t, ctx, result, historicalTestSession)
	})
	t.Run("candidate can quarantine the original after a failed custody write and broker redelivery", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		marker, err := rig.js.Publish(ctx, rig.stored.Subject, []byte(`{"source":"envoy"}`))
		require.NoError(t, err)
		original, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		first, err := original.Metadata()
		require.NoError(t, err)
		require.EqualValues(t, 1, first.NumDelivered)
		later, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		laterDelivery, err := later.Metadata()
		require.NoError(t, err)
		require.Equal(t, marker.Sequence, laterDelivery.Sequence.Stream)

		_, err = rig.database.Pool.Exec(ctx, `alter table historical_dispatch_mail add constraint refuse_first_historical_custody check (false)`)
		require.NoError(t, err)
		initial := rig.relayCustody(t, rig.request, first)
		answer, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, initial)
		require.ErrorContains(t, err, "refuse_first_historical_custody")
		require.False(t, answer.Recorded)
		var saved bool
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `select exists (select from historical_dispatch_mail)`).Scan(&saved))
		require.False(t, saved)
		_, err = rig.database.Pool.Exec(ctx, `alter table historical_dispatch_mail drop constraint refuse_first_historical_custody`)
		require.NoError(t, err)

		require.NoError(t, original.Nak())
		redelivered, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		retry, err := redelivered.Metadata()
		require.NoError(t, err)
		require.Equal(t, rig.request.Sequence, retry.Sequence.Stream)
		require.Equal(t, original.Data(), redelivered.Data())
		require.EqualValues(t, 2, retry.NumDelivered)
		require.Greater(t, retry.Sequence.Consumer, laterDelivery.Sequence.Consumer)
		info, err := rig.consumer.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, laterDelivery.Sequence.Stream, info.Delivered.Stream)
		require.Equal(t, retry.Sequence.Consumer, info.Delivered.Consumer)
		require.Equal(t, 2, info.NumAckPending)
		require.NotEqual(t, uint64(info.NumAckPending), info.Delivered.Consumer-info.AckFloor.Consumer)

		req := rig.relayCustody(t, rig.request, retry)
		wrongGeneration := req.ConsumerCreatedAt.Add(time.Nanosecond)
		for _, mutate := range []func(*bus.ControllerHistoricalMailRequest){
			func(in *bus.ControllerHistoricalMailRequest) { in.ConsumerCreatedAt = &wrongGeneration },
			func(in *bus.ControllerHistoricalMailRequest) { in.ConsumerName = "another-durable" },
			func(in *bus.ControllerHistoricalMailRequest) { in.ConsumerSequence++ },
		} {
			wrong := req
			mutate(&wrong)
			answer, err = rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, wrong)
			require.NoError(t, err)
			require.True(t, answer.Recorded)
			require.False(t, answer.Quarantined)
			require.False(t, answer.Settled)
		}
		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
		answer, err = rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
		require.NoError(t, err)
		require.Equal(t, bus.ControllerHistoricalMailAnswer{Recorded: true, Quarantined: true}, answer)
		require.NoError(t, redelivered.DoubleAck(ctx))
		result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		rig.requireDelivery(t, ctx, result, historicalTestSession)
	})
	t.Run("authorization and competing operators", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		rig.quarantine(t, nil)
		for _, mutate := range []func(*store.HistoricalDispatchMailDelivery){
			func(in *store.HistoricalDispatchMailDelivery) { in.AuthorizationRef = "" },
			func(in *store.HistoricalDispatchMailDelivery) { in.AuthorizationKind = "unverified" },
			func(in *store.HistoricalDispatchMailDelivery) { in.DestinationSessionID = historicalTestSuccessor },
		} {
			request := rig.delivery()
			mutate(&request)
			_, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, request)
			require.ErrorIs(t, err, store.ErrHistoricalDispatchMailDenied)
		}
		before, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, rig.request.Sequence, before.State.LastSeq)
		require.NoError(t, rig.stream.DeleteMsg(ctx, rig.request.Sequence))

		var answers [2]store.HistoricalDispatchMailDeliveryResult
		var errs [2]error
		var operators sync.WaitGroup
		for i := range answers {
			operators.Go(func() {
				request := rig.delivery()
				if i == 1 {
					request.Operator = "second-operator@example.test"
				}
				answers[i], errs[i] = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, request)
			})
		}
		operators.Wait()
		var deliveries int
		for i := range answers {
			if errs[i] == nil && !answers[i].AlreadyDelivered {
				deliveries++
				rig.requireDelivery(t, ctx, answers[i], historicalTestSession)
			} else if errs[i] != nil {
				require.ErrorIs(t, errs[i], store.ErrHistoricalDispatchMailUnknown)
			}
		}
		require.Equal(t, 1, deliveries)
		retry, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		require.True(t, retry.AlreadyDelivered)
		info, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, rig.request.Sequence+3, info.State.LastSeq)
	})
	t.Run("recovers the same live permit after the authorization commit", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		answer, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
		require.NoError(t, err)
		require.True(t, answer.Recorded)
		require.False(t, answer.Quarantined)
		in := rig.delivery()
		stream, err := rig.client.HistoricalMailStreamFromLeader(ctx)
		require.NoError(t, err)
		permit, err := rig.client.PrepareDeliveryPermit(ctx, "historical-mail-crash-before-send")
		require.NoError(t, err)
		_, err = rig.database.Pool.Exec(ctx, `
			update historical_dispatch_mail set authorization_kind = $1, authorization_ref = $2,
				authorized_by = $3, authorized_at = now(), destination_subject = subject,
				delivery_stream_id = $4, delivery_stream_epoch = $5, permit_id = $6, permit_sequence = $7`,
			in.AuthorizationKind, in.AuthorizationRef, in.Operator, stream.ID, stream.Epoch, permit.ID, permit.Sequence)
		require.NoError(t, err)
		gapless, err := rig.client.PrepareDeliveryPermit(ctx, "unrelated-broker-publish")
		require.NoError(t, err)
		require.Equal(t, permit.Sequence+1, gapless.Sequence)
		before, err := rig.client.LastStoredMessage(ctx, rig.stored.Subject)
		require.NoError(t, err)
		require.Equal(t, rig.request.Sequence, before.Sequence)
		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
		info, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, gapless.Sequence, info.State.LastSeq)
		rig.quarantine(t, nil)

		resumed, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
		require.NoError(t, err)
		require.False(t, resumed.AlreadyDelivered)
		require.Equal(t, gapless.Sequence+2, resumed.Sequence)
		rig.requireDelivery(t, ctx, resumed, historicalTestSession)
		var boundPermit string
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `select permit_id from historical_dispatch_mail`).Scan(&boundPermit))
		require.Equal(t, permit.ID, boundPermit)
	})
	t.Run("pending handover cannot authorize an operator redirect", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		rig.quarantine(t, nil)
		known := historicalHandoverPrincipals(t, rig, map[string]string{historicalTestSuccessor: "user:historical-owner"})
		_, err := known.Get(ctx, historicalTestSession)
		require.ErrorIs(t, err, jetstream.ErrKeyNotFound)
		handover := bus.HandoverSubject(historicalTestRole, historicalTestSession, historicalTestSuccessor)
		require.NoError(t, rig.client.WriteHandoverRecord(ctx, handover, bus.TakeoverRecord{
			Role: historicalTestRole, Previous: historicalTestSession, ClaimedAt: rig.stored.Time.UnixMilli(),
		}))
		before, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		in := rig.delivery()
		in.AuthorizationKind = "verified-deliberate"
		in.DestinationSessionID = historicalTestSuccessor
		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailDenied, "a pending handover must withhold the operator redirect")
		var unbound bool
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `
			select authorization_ref is null and permit_id is null and delivered_sequence is null
			from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
			in.StreamID, in.Sequence).Scan(&unbound))
		require.True(t, unbound)
		_, err = rig.client.LastStoredMessage(ctx, contracts.LegacyAgentSubject(historicalTestSuccessor))
		require.ErrorIs(t, err, nats.ErrMsgNotFound)
		after, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, before.State.LastSeq, after.State.LastSeq)
	})
	t.Run("operator rechecks a bound successor principal before publishing", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		rig.quarantine(t, nil)
		known := historicalHandoverPrincipals(t, rig, map[string]string{
			historicalTestSession: "user:historical-owner", historicalTestSuccessor: "user:historical-owner",
		})
		handover := bus.HandoverSubject(historicalTestRole, historicalTestSession, historicalTestSuccessor)
		require.NoError(t, rig.client.WriteHandoverRecord(ctx, handover, bus.TakeoverRecord{
			Role: historicalTestRole, Previous: historicalTestSession, ClaimedAt: rig.stored.Time.UnixMilli(),
		}))
		record, err := rig.client.LastStoredMessage(ctx, handover)
		require.NoError(t, err)
		stream, err := rig.client.HistoricalMailStreamFromLeader(ctx)
		require.NoError(t, err)
		permit, err := rig.client.PrepareDeliveryPermit(ctx, "historical-mail-successor-before-send")
		require.NoError(t, err)
		in := rig.delivery()
		in.DestinationSessionID = historicalTestSuccessor
		subject := contracts.LegacyAgentSubject(historicalTestSuccessor)
		_, err = rig.database.Pool.Exec(ctx, `
			update historical_dispatch_mail set authorization_kind = $1, authorization_ref = $2,
				authorized_by = $3, authorized_at = now(), destination_subject = $4,
				delivery_stream_id = $5, delivery_stream_epoch = $6, permit_id = $7, permit_sequence = $8,
				handover_role = $9, handover_sequence = $10
			where stream_id = $5 and stream_sequence = $11`,
			in.AuthorizationKind, in.AuthorizationRef, in.Operator, subject, stream.ID, stream.Epoch,
			permit.ID, permit.Sequence, historicalTestRole, record.Sequence, in.Sequence)
		require.NoError(t, err)
		writeHistoricalHandoverPrincipal(t, known, historicalTestSuccessor, "user:another-person")
		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailDenied, "the bound successor's changed principal must withhold the publish")
		_, err = rig.client.LastStoredMessage(ctx, subject)
		require.ErrorIs(t, err, nats.ErrMsgNotFound)
		after, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, permit.Sequence, after.State.LastSeq)
	})
	t.Run("operator command delivers to the verified successor", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		rig.quarantine(t, nil)
		historicalHandoverPrincipals(t, rig, map[string]string{
			historicalTestSession: "user:historical-owner", historicalTestSuccessor: "user:historical-owner",
		})
		handover := bus.HandoverSubject(historicalTestRole, historicalTestSession, historicalTestSuccessor)
		require.NoError(t, rig.client.WriteHandoverRecord(ctx, handover, bus.TakeoverRecord{
			Role: historicalTestRole, Previous: historicalTestSession, ClaimedAt: rig.stored.Time.UnixMilli(),
		}))
		authorization := rig.delivery()
		env := bootEnvironment(map[string]string{
			"DATABASE_URL": rig.database.Pool.Config().ConnString(),
			"NATS_URLS":    rig.url,
		})
		args := []string{"deliver-historical-mail", "--stream-id", authorization.StreamID,
			"--sequence", strconv.FormatUint(authorization.Sequence, 10), "--operator", authorization.Operator,
			"--authorization-kind", authorization.AuthorizationKind, "--authorization-ref", authorization.AuthorizationRef,
			"--destination-session", historicalTestSuccessor, "--receipt-wait", "0s"}
		var out, stderr bytes.Buffer
		require.Equal(t, 4, runSubcommand(ctx, args, env, &out, &stderr), stderr.String())
		var sequence uint64
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `select delivered_sequence from historical_dispatch_mail`).Scan(&sequence))
		released := "copy " + authorization.StreamID + "/" + strconv.FormatUint(authorization.Sequence, 10) +
			" at broker sequence " + strconv.FormatUint(sequence, 10)
		require.Equal(t, "published "+released+"; session "+historicalTestSuccessor+" has not taken it\n", out.String())
		rig.requireDelivery(t, ctx, store.HistoricalDispatchMailDeliveryResult{Sequence: sequence}, historicalTestSuccessor)
		stored, err := rig.client.StoredCopyAt(ctx, sequence)
		require.NoError(t, err)
		header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
		require.NoError(t, err)
		permit, ok := bus.HistoricalMailReleasePermit(stored.Subject, historicalTestSuccessor, header)
		require.True(t, ok)
		taken, err := rig.gate.RecordHistoricalDispatchMailTaken(ctx, bus.ControllerArchitectReturnRequest{
			SessionID: historicalTestSuccessor, StreamID: authorization.StreamID, Sequence: sequence, MessageID: permit,
		})
		require.NoError(t, err)
		require.True(t, taken)
		out.Reset()
		require.Zero(t, runSubcommand(ctx, args, env, &out, &stderr), stderr.String())
		require.Equal(t, "already delivered "+released+" to session "+historicalTestSuccessor+"\n", out.String())
		info, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, sequence, info.State.LastSeq)
	})
	t.Run("lost commit reply and expired witness", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, true)
		rig.quarantine(t, nil)
		lost := rig.proxy.WithholdPublishAck(bus.Stream, rig.request.Sequence+3)
		defer lost.Drop()
		result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		select {
		case <-lost.Held():
		default:
			t.Fatal("the broker commit reply passed through the fault injection")
		}
		rig.requireDelivery(t, ctx, result, historicalTestSession)
		_, err = rig.database.Pool.Exec(ctx, `update historical_dispatch_mail set delivered_sequence = null, delivered_at = null, quarantined_at = null`)
		require.NoError(t, err)
		recovered, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		require.Equal(t, result.Sequence, recovered.Sequence)
		_, err = rig.database.Pool.Exec(ctx, `update historical_dispatch_mail set quarantined_at = now()`)
		require.NoError(t, err)
		require.NoError(t, rig.stream.DeleteMsg(ctx, result.Sequence))
		terminal, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		require.True(t, terminal.AlreadyDelivered)
		_, err = rig.database.Pool.Exec(ctx, `update historical_dispatch_mail set delivered_sequence = null, delivered_at = null`)
		require.NoError(t, err)
		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
		require.NoError(t, rig.stream.DeleteMsg(ctx, result.Sequence-1))
		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
		info, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, result.Sequence, info.State.LastSeq)
	})
}

type historicalMailReady chan string

func (ready historicalMailReady) Write(line []byte) (int, error) {
	ready <- string(line)
	return len(line), nil
}

func TestServeHistoricalMailCustodyOnly(t *testing.T) {
	t.Parallel()
	rig := setupHistoricalMailTest(t, false)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, err := rig.database.Pool.Exec(ctx, `update controller_delivery_projection set initialized = false where singleton`)
	require.NoError(t, err)
	env := bootEnvironment(map[string]string{
		"DATABASE_URL": rig.database.Pool.Config().ConnString(),
		"NATS_URLS":    rig.url,
	})
	ready, done := make(historicalMailReady, 1), make(chan int, 1)
	var stderr bytes.Buffer
	go func() {
		done <- runSubcommand(ctx, []string{"serve-historical-mail-custody"}, env, ready, &stderr)
	}()
	select {
	case line := <-ready:
		require.Equal(t, "historical Dispatch mail custody ready\n", line)
	case code := <-done:
		t.Fatalf("custody command exited before readiness (%d): %s", code, stderr.String())
	case <-ctx.Done():
		t.Fatal("custody command did not report readiness")
	}
	request := rig.request
	request.Quarantined = true
	answer, err := bus.ControllerDeliveryRequest[bus.ControllerHistoricalMailAnswer](ctx, rig.client, "record-historical-mail", request)
	require.NoError(t, err)
	require.Equal(t, bus.ControllerHistoricalMailAnswer{Recorded: true, Created: true}, answer)
	t.Run("list keeps ordinary ACK and expired unread custody", func(t *testing.T) {
		ordinary, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		delivery, err := ordinary.Metadata()
		require.NoError(t, err)
		require.Equal(t, rig.request.Sequence, delivery.Sequence.Stream)
		require.NoError(t, ordinary.DoubleAck(ctx))
		unread, err := rig.js.Publish(ctx, rig.stored.Subject, []byte(historicalTestBody))
		require.NoError(t, err)
		unreadCopy, err := rig.client.StoredCopyAt(ctx, unread.Sequence)
		require.NoError(t, err)
		request.Sequence = unread.Sequence
		request.Quarantined = false
		answer, err := bus.ControllerDeliveryRequest[bus.ControllerHistoricalMailAnswer](ctx, rig.client, "record-historical-mail", request)
		require.NoError(t, err)
		require.Equal(t, bus.ControllerHistoricalMailAnswer{Recorded: true, Created: true}, answer)
		boundary, err := rig.client.HistoricalMailInventoryBoundary(ctx)
		require.NoError(t, err)
		floor, err := rig.client.ReadHistoricalMailboxFloor(ctx, boundary.StreamID, request.SessionID, boundary.LastSequence)
		require.NoError(t, err)
		require.GreaterOrEqual(t, floor.AckFloor, rig.request.Sequence)
		require.Less(t, floor.Delivered.Stream, unread.Sequence)
		require.EqualValues(t, 1, floor.Pending)

		info, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		info.Config.MaxAge = 100 * time.Millisecond
		info.Config.Duplicates = info.Config.MaxAge
		expiring, err := rig.js.UpdateStream(ctx, info.Config)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			_, err := expiring.GetMsg(ctx, unread.Sequence)
			return errors.Is(err, jetstream.ErrMsgNotFound)
		}, bus.PublishBound, 20*time.Millisecond, "the unread original must have expired in JetStream")

		list := func(input bus.ControllerHistoricalMailListRequest) (bus.ControllerHistoricalMailListAnswer, error) {
			return bus.ControllerDeliveryRequest[bus.ControllerHistoricalMailListAnswer](ctx, rig.client, "list-historical-mail-custody", input)
		}
		coords := bus.ControllerHistoricalMailListRequest{StreamID: boundary.StreamID, StreamEpoch: boundary.StreamEpoch}
		page, err := list(coords)
		require.NoError(t, err)
		require.Equal(t, bus.ControllerHistoricalMailListAnswer{
			Rows: []bus.ControllerHistoricalMailListRow{
				{Sequence: rig.request.Sequence, Subject: rig.stored.Subject, StoredAt: rig.stored.Time},
				{Sequence: unread.Sequence, Subject: unreadCopy.Subject, StoredAt: unreadCopy.Time},
			},
			Total: 2,
		}, page)
		after := coords
		after.AfterSequence = rig.request.Sequence
		tail, err := list(after)
		require.NoError(t, err)
		require.Equal(t, page.Rows[1:], tail.Rows)
		require.Equal(t, page.Total, tail.Total)
		wrong := coords
		wrong.StreamEpoch++
		_, err = list(wrong)
		require.Error(t, err)

		_, err = rig.database.Pool.Exec(ctx, `
			update historical_dispatch_mail set stream_id = 'retired-notification-stream' where stream_sequence = $1`, unread.Sequence)
		require.NoError(t, err)
		unbound, err := list(coords)
		require.NoError(t, err)
		require.True(t, unbound.Unknown)
		require.EqualValues(t, 1, unbound.Total)
		require.Equal(t, page.Rows[:1], unbound.Rows)
	})
	_, err = rig.gate.State(ctx, historicalTestSession)
	require.ErrorIs(t, err, store.ErrControllerDeliveryUninitialized)
	for _, operation := range []string{
		bus.ControllerDeliveryStateOperation, bus.ControllerDeliveryReserveOperation, bus.WorkerOutboxReleaseOperationPrefix + "staging",
	} {
		_, err := rig.client.CallControllerDelivery(ctx, operation, struct{}{})
		require.ErrorIs(t, err, nats.ErrNoResponders)
	}
	cancel()
	select {
	case code := <-done:
		require.Zero(t, code, stderr.String())
	case <-time.After(bus.PublishBound):
		t.Fatal("custody command did not exit on cancellation")
	}
}
