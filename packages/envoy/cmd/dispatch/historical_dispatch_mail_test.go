package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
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
	client        *bus.Client
	database      *store.Store
	gate          *store.ControllerDeliveryGate
	js            jetstream.JetStream
	stream        jetstream.Stream
	consumer      jetstream.Consumer
	request       bus.ControllerHistoricalMailRequest
	stored        bus.StoredMessage
	proxy         *testnats.Proxy
	positionEnv   map[string]string
	positionFault *atomic.Pointer[func(http.ResponseWriter, *http.Request) bool]
	url           string
}

func setupHistoricalMailTest(t *testing.T, viaProxy bool) historicalMailTestRig {
	t.Helper()
	ctx := t.Context()
	var reader *bus.Client
	database := storetest.Open(t)
	listener, positionFault := historicalMailPositionTestServer(t, func() *bus.Client { return reader })
	gate := newHistoricalMailGate(database.Pool, bootEnvironment(listener))
	require.NoError(t, gate.Initialize(ctx, map[string]string{historicalTestRole: historicalTestSuccessor}))
	_, url := testnats.Start(t)
	via := url
	var proxy *testnats.Proxy
	if viaProxy {
		proxy = testnats.StartProxy(t, url)
		via = proxy.URL()
	}
	client := connectDispatchPublisher(t, url, via)
	admin := testnats.Connect(t, url)
	reader, err := bus.Connect([]string{url})
	require.NoError(t, err)
	t.Cleanup(reader.Close)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	stream, err := js.Stream(ctx, bus.Stream)
	require.NoError(t, err)
	info, err := stream.Info(ctx)
	require.NoError(t, err)
	info.Config.AllowAtomicPublish = true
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
	return historicalMailTestRig{client: client, database: database, gate: gate, js: js, stream: stream, consumer: consumer, request: request, stored: stored, proxy: proxy, url: url,
		positionEnv: listener, positionFault: positionFault}
}

func historicalMailPositionTestServer(t *testing.T, reader func() *bus.Client) (map[string]string, *atomic.Pointer[func(http.ResponseWriter, *http.Request) bool]) {
	t.Helper()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "historical-position")
	token := issuer.Mint(t, key, issuer.Claims("system:serviceaccount:dispatch:historical-test", "history-position"))
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(token), 0o600))
	fault := new(atomic.Pointer[func(http.ResponseWriter, *http.Request) bool])
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+listenerwire.HistoricalMailPositionRoute, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "test identity is missing", http.StatusForbidden)
			return
		}
		var request listenerwire.HistoricalMailPositionRequest
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			http.Error(w, "bad position request", http.StatusBadRequest)
			return
		}
		if intercept := fault.Load(); intercept != nil && (*intercept)(w, r) {
			return
		}
		proof, err := reader().ConfirmHistoricalMailPosition(r.Context(), r.PathValue("session"), request)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(proof)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return map[string]string{historicalPositionURLSetting: server.URL, historicalPositionTokenSetting: tokenFile}, fault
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
		env: bootEnvironment(rig.positionEnv), ctx: ctx, natsClient: rig.client, database: rig.database,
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
	require.Equal(t, 2, runSubcommand(ctx, command, bootEnvironment(nil), &out, &stderr))
	require.Contains(t, stderr.String(), "authorization")
	require.Empty(t, out.String())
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
	t.Run("operator rechecks the original after binding", func(t *testing.T) {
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
		result := make(chan error, 1)
		go func() {
			_, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
			result <- err
		}()
		select {
		case <-bound.Held():
		case err := <-result:
			t.Fatalf("operator exited before the pending permit reached JetStream: %v", err)
		case <-time.After(bus.PublishBound):
			t.Fatal("the pending permit never reached JetStream")
		}
		require.NoError(t, original.DoubleAck(ctx))
		bound.Release()
		select {
		case err := <-result:
			require.ErrorIs(t, err, store.ErrHistoricalDispatchMailDenied)
		case <-time.After(bus.PublishBound * 2):
			t.Fatal("operator did not decide the reread")
		}
		after, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, rig.request.Sequence+1, after.State.LastSeq, "only the pre-existing pending permit may remain")
		var terminal bool
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `select delivered_sequence is not null from historical_dispatch_mail`).Scan(&terminal))
		require.False(t, terminal)
	})
	t.Run("ordinary ACK after authorization commit stops publish", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
		require.NoError(t, err)
		original, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		atPublish, proceed := make(chan struct{}, 1), make(chan struct{})
		release := sync.OnceFunc(func() { close(proceed) })
		defer release()
		observe := func(_ http.ResponseWriter, r *http.Request) bool {
			var bound bool
			err := rig.database.Pool.QueryRow(r.Context(),
				`select permit_id is not null and operator_quarantined_at is not null from historical_dispatch_mail`).Scan(&bound)
			if err != nil {
				t.Errorf("cannot read the committed authorization: %v", err)
			}
			if bound {
				atPublish <- struct{}{}
				select {
				case <-proceed:
				case <-r.Context().Done():
				}
			}
			return false
		}
		rig.positionFault.Store(&observe)
		done := make(chan error, 1)
		go func() {
			_, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
			done <- err
		}()
		select {
		case <-atPublish:
		case err := <-done:
			t.Fatalf("operator exited before the position read after authorization commit: %v", err)
		case <-time.After(bus.PublishBound):
			t.Fatal("the position read after authorization commit did not start")
		}
		row := rig.historicalRow(t)
		require.NoError(t, original.DoubleAck(ctx))
		release()
		select {
		case err := <-done:
			require.ErrorIs(t, err, store.ErrHistoricalDispatchMailDenied)
		case <-time.After(bus.PublishBound):
			t.Fatal("operator did not decide the reread")
		}
		require.Equal(t, row, rig.historicalRow(t))
		require.Equal(t, rig.request.Sequence+1, rig.historicalBrokerPosition(t).LastSequence)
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
			"--destination-session", historicalTestSuccessor}
		var out, stderr bytes.Buffer
		require.Zero(t, runSubcommand(ctx, args, env, &out, &stderr), stderr.String())
		require.Contains(t, out.String(), "delivered at broker sequence")
		var sequence uint64
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `select delivered_sequence from historical_dispatch_mail`).Scan(&sequence))
		rig.requireDelivery(t, ctx, store.HistoricalDispatchMailDeliveryResult{Sequence: sequence}, historicalTestSuccessor)
		out.Reset()
		require.Zero(t, runSubcommand(ctx, args, env, &out, &stderr), stderr.String())
		require.Contains(t, out.String(), "already delivered at broker sequence")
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
		"DATABASE_URL":                 rig.database.Pool.Config().ConnString(),
		"NATS_URLS":                    rig.url,
		historicalPositionURLSetting:   rig.positionEnv[historicalPositionURLSetting],
		historicalPositionTokenSetting: rig.positionEnv[historicalPositionTokenSetting],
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

func TestHistoricalMailPositionRefusalLeavesCustodyUnchanged(t *testing.T) {
	t.Parallel()
	t.Run("new row rolls back after insert", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		_, err := rig.database.Pool.Exec(ctx, `
			create sequence custody_test_insert;
			create function custody_test_observe() returns trigger language plpgsql as $$
			begin
				perform nextval('custody_test_insert');
				return new;
			end $$;
			create trigger custody_test_observe after insert on historical_dispatch_mail
				for each row execute function custody_test_observe()`)
		require.NoError(t, err)
		refuse := func(w http.ResponseWriter, r *http.Request) bool {
			var observed bool
			err := rig.database.Pool.QueryRow(r.Context(), `select is_called from custody_test_insert`).Scan(&observed)
			if err != nil || !observed {
				t.Errorf("position read preceded the actual insert: observed %t, error %v", observed, err)
			}
			w.WriteHeader(http.StatusForbidden)
			return true
		}
		rig.positionFault.Store(&refuse)
		before := rig.historicalBrokerPosition(t)
		req := rig.request
		req.Quarantined = true
		startup := startupState{
			env: bootEnvironment(rig.positionEnv), ctx: ctx, natsClient: rig.client, database: rig.database,
			boot: bootConfig{Roles: dispatchroles.Set(dispatchroles.Worker), ControllerDeliveryGate: true, WorkerOutboxHold: true},
		}
		stop, err := startup.startControllerDeliveryService("historical-position-race", []string{rig.url})
		require.NoError(t, err)
		t.Cleanup(stop)
		answer, err := bus.ControllerDeliveryRequest[bus.ControllerHistoricalMailAnswer](ctx, rig.client, bus.ControllerHistoricalMailOperation, req)
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
		require.Equal(t, bus.ControllerHistoricalMailAnswer{}, answer)
		require.Empty(t, rig.historicalRow(t))
		require.Equal(t, before, rig.historicalBrokerPosition(t))
	})
	t.Run("refusal after pending publication leaves authorization unbound", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, true)
		_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
		require.NoError(t, err)
		row, before := rig.historicalRow(t), rig.historicalBrokerPosition(t)
		published := rig.proxy.WithholdPublishAck(bus.Stream, rig.request.Sequence+1)
		defer published.Drop()
		done := make(chan error, 1)
		go func() {
			_, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
			done <- err
		}()
		select {
		case <-published.Held():
		case err := <-done:
			t.Fatalf("operator exited before the pending permit reached the broker: %v", err)
		case <-time.After(bus.PublishBound):
			t.Fatal("broker never acknowledged the pending permit")
		}
		pending, err := rig.stream.GetMsg(ctx, rig.request.Sequence+1)
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(pending.Subject, bus.ControllerDeliveryPermits))
		require.Equal(t, string(bus.DeliveryPermitPending), string(pending.Data))
		refuse := func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		rig.positionFault.Store(&refuse)
		published.Release()
		select {
		case err := <-done:
			require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
		case <-time.After(2 * bus.PublishBound):
			t.Fatal("the operator never returned its refusal")
		}
		require.Equal(t, row, rig.historicalRow(t))
		before.LastSequence++
		require.Equal(t, before, rig.historicalBrokerPosition(t))
	})
	t.Run("refused bound retry never reconciles a newly readable effect", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, true)
		_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
		require.NoError(t, err)
		delivered, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		var permit bus.DeliveryPermit
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `select permit_id, permit_sequence from historical_dispatch_mail`).Scan(&permit.ID, &permit.Sequence))
		_, err = rig.database.Pool.Exec(ctx, `update historical_dispatch_mail set delivered_sequence = null, delivered_at = null`)
		require.NoError(t, err)
		row, before := rig.historicalRow(t), rig.historicalBrokerPosition(t)
		subject := bus.ControllerDeliveryPermits + permit.ID
		missing := rig.proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, subject)
		defer missing.Drop()
		var refusals atomic.Int32
		refuse := func(w http.ResponseWriter, _ *http.Request) bool {
			select {
			case <-missing.Held():
			default:
				t.Error("the initial exact witness was not intercepted")
			}
			missing.Drop()
			refusals.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return true
		}
		rig.positionFault.Store(&refuse)
		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
		require.EqualValues(t, 1, refusals.Load())
		require.Equal(t, row, rig.historicalRow(t))
		require.Equal(t, before, rig.historicalBrokerPosition(t))
		generation, err := rig.client.HistoricalMailStreamFromLeader(ctx)
		require.NoError(t, err)
		effect, err := bus.HistoricalMailReplacement(rig.stored.Subject, rig.stored.Data, rig.stored.HeaderBlock)
		require.NoError(t, err)
		sequence, err := rig.client.ReadCommittedHistoricalMail(ctx, generation, permit, effect)
		require.NoError(t, err)
		require.Equal(t, delivered.Sequence, sequence, "the second witness lookup would have reconciled the delivery")
	})
	t.Run("unreadable old route", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		refuse := func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		rig.positionFault.Store(&refuse)
		before := rig.historicalBrokerPosition(t)
		_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
		require.Empty(t, rig.historicalRow(t))
		require.Equal(t, before, rig.historicalBrokerPosition(t))
	})
}

func (rig historicalMailTestRig) historicalRow(t *testing.T) string {
	t.Helper()
	var rows string
	require.NoError(t, rig.database.Pool.QueryRow(t.Context(),
		`select coalesce(jsonb_agg(to_jsonb(h) order by stream_sequence)::text, '') from historical_dispatch_mail h`).Scan(&rows))
	return rows
}

type historicalBrokerPosition struct {
	LastSequence uint64
	Delivered    jetstream.SequenceInfo
	AckFloor     jetstream.SequenceInfo
	Pending      uint64
	AckPending   int
}

func (rig historicalMailTestRig) historicalBrokerPosition(t *testing.T) historicalBrokerPosition {
	t.Helper()
	stream, err := rig.stream.Info(t.Context())
	require.NoError(t, err)
	reader, err := rig.consumer.Info(t.Context())
	require.NoError(t, err)
	return historicalBrokerPosition{stream.State.LastSeq, reader.Delivered, reader.AckFloor, reader.NumPending, reader.NumAckPending}
}
