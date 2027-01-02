package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/controllerdeliverytest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	searchSendGateOffAnswer  = "testdata/search-send-gate-off-answer.json"
	searchSendClaimedAnswer  = "testdata/search-send-claimed-answer.json"
	searchSendRequest        = "a Search send"
	searchSendGateOffRequest = "a Search send from a Dispatch whose gate is off"
	deliberateSendRequest    = "a send"
	searchQueuedCopy         = "a Search copy Dispatch queues for a session no store holds"
	deliberateQueuedCopy     = "a deliberate copy Dispatch queues for a session no store holds"
)

var searchAnswerEvent = regexp.MustCompile(`event "[^"]+"`)

func holdSearchSendAnswer(t *testing.T, path string, answered *httptest.ResponseRecorder) {
	t.Helper()
	answer := sentAnswer{Status: answered.Code, RetryAfter: answered.Header().Get("Retry-After")}
	if err := json.Unmarshal(answered.Body.Bytes(), &answer.Body); err != nil {
		t.Fatalf("decode the listener's answer %s: %v", answered.Body.String(), err)
	}
	if reason, ok := answer.Body["error"].(string); ok {
		answer.Body["error"] = searchAnswerEvent.ReplaceAllString(reason, `event "fixture-event"`)
	}
	if *update {
		data, err := json.MarshalIndent(answer, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, append(data, '\n'), 0o644))
	}
	var held sentAnswer
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &held)
	}
	if err != nil || !reflect.DeepEqual(held, answer) {
		t.Fatalf("the listener answered Dispatch's Search send %+v, and %s holds %+v (%v): write it again with -update, and run Dispatch's tests that read it",
			answer, path, held, err)
	}
}

type searchListenerRig struct {
	*listenerRig
	reader   *bus.Client
	registry *store.Registry
	cfg      listenerDeliveryHandlerConfig
}

func newSearchListenerRig(t *testing.T, gate bool) *searchListenerRig {
	t.Helper()
	ctx := testwait.Context(t)
	var cfg listenerDeliveryHandlerConfig
	rig := newListenerRig(t, nil, func(relays *sessionRelays) { cfg = relays.cfg })
	reader := rig.warm.client
	js, err := jetstream.New(reader.Conn)
	require.NoError(t, err)
	stream, err := js.Stream(ctx, bus.Stream)
	require.NoError(t, err)
	info, err := stream.Info(ctx)
	require.NoError(t, err)
	info.Config.AllowAtomicPublish = false
	_, err = js.UpdateStream(ctx, info.Config)
	require.NoError(t, err)
	authority := controllerdeliverytest.New()
	require.NoError(t, authority.Initialize(ctx, nil))
	serveControllerAuthority(t, reader, authority)
	registry, err := store.Open(t.Context(), reader.Conn, store.WithReplicas(1), store.WithControllerDeliveryClaims(reader))
	require.NoError(t, err)
	t.Cleanup(registry.StopWatch)
	waitForRegistry(t, registry)
	cfg.registry, cfg.controllerDeliveryGate = registry, gate
	return &searchListenerRig{listenerRig: rig, reader: reader, registry: registry, cfg: cfg}
}

func (rig *searchListenerRig) registerUnread(t *testing.T, sessionID string) {
	t.Helper()
	startSessionStandIn(t, rig.nats, sessionID, nil)
	body, err := json.Marshal(map[string]any{
		"session_id": sessionID, "self_subscribed": true, "topics": []string{},
		"capabilities": []string{"aside", "btw", "steer"},
		"delivery":     map[string]any{"consumer": true, "epoch": "search-handover"},
	})
	require.NoError(t, err)
	response := httptest.NewRecorder()
	subscribeHandler(rig.warm, rigMachineID, rig.cfg.logger).ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", bytes.NewReader(body)))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"mode":"consumer"`)
}

func (rig *searchListenerRig) sent(t *testing.T, name, target string) string {
	t.Helper()
	response := rig.dispatchRequest(t, name, target, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var answer struct {
		EventID string `json:"event_id"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &answer))
	require.NotEmpty(t, answer.EventID)
	return answer.EventID
}

func (rig *searchListenerRig) queued(t *testing.T, name, session string, guarded bool) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	require.NoError(t, json.Unmarshal(dispatchFrame(t, name), &item))
	require.Equal(t, contracts.LegacyAgentSubject(session), item.Topic, "%s's %q is for another session", dispatchFramesFile, name)
	ctx := testwait.Context(t)
	if guarded {
		_, err := rig.reader.PublishAutomaticEnvelope(ctx, session, item.Topic, item, bus.StoredMsgID(item), bus.Keep{})
		require.NoError(t, err)
		return item
	}
	_, err := rig.reader.PublishSessionCopy(ctx, item.Topic, item, bus.StoredMsgID(item))
	require.NoError(t, err)
	return item
}

func (rig *searchListenerRig) storedOn(t *testing.T, subject string, from uint64) (bus.StoredMessage, roleframe.Frame) {
	t.Helper()
	messages, err := readStoredFrom(testwait.Context(t), rig.reader, subject, from)
	require.NoError(t, err)
	require.Len(t, messages, 1, "the original message on %s", subject)
	stored := messages[0]
	require.Equal(t, subject, stored.Subject)
	frame, err := roleframe.Read(stored.Data)
	require.NoError(t, err)
	return stored, frame
}

func TestSearchIntakeHandoverChecksSuccessor(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name          string
		live, gateOff bool
	}{
		{name: "live_listener", live: true},
		{name: "offline_dispatch"},
		{name: "gate_off_live", live: true, gateOff: true},
		{name: "gate_off_offline", gateOff: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			const previous, ordinary, controller = dispatchRequestTarget, "ses_search_ordinary", "ses_search_controller"
			const role = "legion-test-controller"
			rig := newSearchListenerRig(t, !path.gateOff)
			reader, cfg, subject := rig.reader, rig.cfg, contracts.LegacyAgentSubject(previous)
			if path.live {
				rig.registerUnread(t, previous)
			}
			deliberate := func(t *testing.T, from uint64) (bus.StoredMessage, roleframe.Frame, string) {
				t.Helper()
				if path.live {
					eventID := rig.sent(t, deliberateSendRequest, previous)
					stored, frame := rig.storedOn(t, subject, from)
					require.Equal(t, eventID, frame.Envelope().EventID)
					require.Equal(t, sendText(t, deliberateSendRequest), frame.Envelope().PayloadSummary)
					return stored, frame, sendText(t, deliberateSendRequest)
				}
				item := rig.queued(t, deliberateQueuedCopy, previous, false)
				stored, frame := rig.storedOn(t, subject, from)
				require.Equal(t, item.EventID, frame.Envelope().EventID)
				require.Equal(t, item.PayloadSummary, frame.Envelope().PayloadSummary)
				return stored, frame, item.PayloadSummary
			}
			if path.gateOff {
				state, err := reader.ControllerDeliveryState(ctx, previous)
				require.NoError(t, err)
				require.False(t, state.Controller)
				require.False(t, state.Pending)
				if path.live {
					refused := rig.dispatchRequest(t, searchSendGateOffRequest, previous, "")
					require.Equal(t, http.StatusServiceUnavailable, refused.Code, refused.Body.String())
					var refusal listenerwire.APIError
					require.NoError(t, json.Unmarshal(refused.Body.Bytes(), &refusal))
					require.Equal(t, listenerwire.CodeControllerDeliveryUnavailable, refusal.Code)
					require.Regexp(t, `controller delivery authority is unavailable for search Dispatch event "[^"]+"`, refusal.Error)
					require.Contains(t, refusal.Error, " to "+strconv.Quote(subject))
					holdSearchSendAnswer(t, searchSendGateOffAnswer, refused)
				}
				copies, err := readStoredFrom(ctx, reader, subject, 1)
				require.NoError(t, err)
				require.Empty(t, copies, "the refused Search must not create a broker copy")

				manual, explicit, _ := deliberate(t, 1)
				require.Equal(t, contracts.ControllerDeliveryDeliberate, explicit.Envelope().DispatchDeliveryClass())
				require.Contains(t, string(manual.Data), `"dispatch_deliberate":true`)
				require.NotContains(t, string(manual.Data), `"controller_delivery"`)
				header, err := natsgo.DecodeHeadersMsg(manual.HeaderBlock)
				require.NoError(t, err)
				require.Empty(t, header.Get(bus.ControllerDeliveryEpochHeader))
				intake := &sessionRelays{cfg: cfg, logger: cfg.logger}
				require.Equal(t, framePasses(), intake.controllerDeliveryFrame(ctx, previous, "", bus.SessionMessage{
					Subject: manual.Subject, Data: manual.Data, StreamSeq: manual.Sequence,
				}))
				return
			}

			var automatic string
			if path.live {
				eventID := rig.sent(t, searchSendRequest, previous)
				automatic = sendText(t, searchSendRequest)
				_, frame := rig.storedOn(t, subject, 1)
				require.Equal(t, eventID, frame.Envelope().EventID)
			} else {
				item := rig.queued(t, searchQueuedCopy, previous, true)
				automatic = item.PayloadSummary
				_, frame := rig.storedOn(t, subject, 1)
				require.Equal(t, item.EventID, frame.Envelope().EventID)
			}
			stored, automaticFrame := rig.storedOn(t, subject, 1)
			require.Equal(t, automatic, automaticFrame.Envelope().PayloadSummary)
			header, err := natsgo.DecodeHeadersMsg(stored.HeaderBlock)
			require.NoError(t, err)
			previousState, err := reader.ControllerDeliveryState(ctx, previous)
			require.NoError(t, err)
			require.False(t, previousState.Controller)
			require.False(t, previousState.Pending)
			require.Equal(t, strconv.FormatUint(previousState.Epoch, 10), header.Get(bus.ControllerDeliveryEpochHeader))
			if path.live {
				consumer, err := rig.warm.consumers.consumers.Info(ctx, previous)
				require.NoError(t, err)
				require.Less(t, consumer.AckFloor.Stream, stored.Sequence, "the source message is still unread")
			}
			require.Equal(t, bus.ControllerDeliverySearch, automaticFrame.Envelope().ControllerDelivery)
			withoutEpoch := stored
			withoutEpoch.HeaderBlock = nil

			for _, session := range []string{ordinary, controller} {
				_, claim, err := rig.registry.SetRole(session, rigMachineID, role, false)
				require.NoError(t, err)
				require.Equal(t, session, claim.HolderSessionID)
			}
			handover := func(t *testing.T, successor string, source bus.StoredMessage) ([]bus.StoredMessage, error) {
				t.Helper()
				err := handOverDirectFrame(ctx, cfg, previous, successor, checkedStoredFrame(t, source.Subject, source.Data), source)
				copies, readErr := readStoredFrom(ctx, reader, contracts.LegacyAgentSubject(successor), source.Sequence+1)
				require.NoError(t, readErr)
				return copies, err
			}

			t.Run("controller", func(t *testing.T) {
				state, err := reader.ControllerDeliveryState(ctx, controller)
				require.NoError(t, err)
				require.True(t, state.Controller)
				require.False(t, state.Pending)
				copies, err := handover(t, controller, withoutEpoch)
				if len(copies) > 0 {
					t.Fatalf("automatic Search handover stored %d copies on %s, first at sequence %d with data %s; want zero (handover error %v)",
						len(copies), copies[0].Subject, copies[0].Sequence, copies[0].Data, err)
				}
				if err != nil {
					require.ErrorIs(t, err, bus.ErrAutomaticDeliveryIneligible)
				}
			})

			t.Run("ordinary", func(t *testing.T) {
				state, err := reader.ControllerDeliveryState(ctx, ordinary)
				require.NoError(t, err)
				require.False(t, state.Controller)
				require.False(t, state.Pending)
				require.Greater(t, state.Epoch, previousState.Epoch, "the controller role transfer raised the ordinary successor's epoch")
				copies, err := handover(t, ordinary, withoutEpoch)
				require.NoError(t, err)
				require.Len(t, copies, 1)
				copied := copies[0]
				require.Equal(t, contracts.LegacyAgentSubject(ordinary), copied.Subject)
				frame, err := roleframe.Read(copied.Data)
				require.NoError(t, err)
				item := frame.Envelope()
				require.Equal(t, automaticFrame.Envelope().EventID, item.EventID)
				require.Equal(t, bus.ControllerDeliverySearch, item.ControllerDelivery, "handover must preserve the source's Search purpose in the body")
				require.Equal(t, automatic, item.PayloadSummary)
				header, err := natsgo.DecodeHeadersMsg(copied.HeaderBlock)
				require.NoError(t, err)
				require.Equal(t, strconv.FormatUint(state.Epoch, 10), header.Get(bus.ControllerDeliveryEpochHeader),
					"the copy must carry the ordinary successor's current delivery epoch")
				intake := &sessionRelays{cfg: cfg}
				relaid := bus.SessionMessage{
					Subject: copied.Subject, Header: header, Data: copied.Data, StreamSeq: copied.Sequence, StoredAt: copied.Time,
				}
				require.Equal(t, framePasses(), intake.controllerDeliveryFrame(ctx, ordinary, "", relaid))
				header.Del(bus.ControllerDeliveryEpochHeader)
				require.Equal(t, frameGivesBack(), intake.controllerDeliveryFrame(ctx, ordinary, "", relaid),
					"intake must refuse the handed-over Search body if the new epoch is lost too")
			})

			t.Run("deliberate", func(t *testing.T) {
				manual, frame, body := deliberate(t, stored.Sequence+1)
				copies, err := handover(t, controller, manual)
				require.NoError(t, err)
				require.Len(t, copies, 1)
				require.Equal(t, contracts.LegacyAgentSubject(controller), copies[0].Subject)
				delivered, err := roleframe.Read(copies[0].Data)
				require.NoError(t, err)
				require.Equal(t, frame.Envelope().EventID, delivered.Envelope().EventID)
				require.Equal(t, body, delivered.Envelope().PayloadSummary)
			})
		})
	}
}

func TestSearchIntakeLiveSendStopsAtControllerClaim(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const recipient, role = dispatchRequestTarget, "legion-test-controller"
	rig := newSearchListenerRig(t, true)
	subject := contracts.LegacyAgentSubject(recipient)
	blocked := testnats.StartUnansweredRelayOn(t, rig.nats, subject)
	rig.cold.client = setupPublishTestClientOn(t, blocked.URL())
	rig.register(t, recipient, "Search recipient")

	before, err := rig.reader.JS().StreamInfo(bus.Stream)
	require.NoError(t, err)
	start := before.State.LastSeq + 1
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	blocked.HoldNext(release)
	request := dispatchsRequest(t, searchSendRequest, recipient, "", "", "Bearer "+rig.token)
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.listener.ServeHTTP(response, request)
		responses <- response
	}()
	testwait.Eventually(t, "the listener's write of the Search copy to reach the hold", func() bool { return blocked.Sent() == 1 })
	_, claim, err := rig.registry.SetRole(recipient, rigMachineID, role, false)
	require.NoError(t, err)
	require.Equal(t, recipient, claim.HolderSessionID)
	state, err := rig.reader.ControllerDeliveryState(ctx, recipient)
	require.NoError(t, err)
	require.True(t, state.Controller)
	require.False(t, state.Pending)
	resume()

	refused := testwait.Receive(t, "the listener's answer to the Search send", responses)
	require.Equal(t, http.StatusConflict, refused.Code, refused.Body.String())
	var refusal listenerwire.APIError
	require.NoError(t, json.Unmarshal(refused.Body.Bytes(), &refusal))
	require.Equal(t, listenerwire.CodeSearchIntakeController, refusal.Code)
	holdSearchSendAnswer(t, searchSendClaimedAnswer, refused)
	if copies := storedEnvelopesFrom(t, ctx, rig.reader, subject, start); len(copies) != 0 {
		t.Errorf("the listener stored one or more envelopes after the confirmed controller claim, first sequence %d, body %q", copies[0].seq, copies[0].item.PayloadSummary)
	}

	manualEnvelope := rig.sent(t, deliberateSendRequest, recipient)
	copies := storedEnvelopesFrom(t, ctx, rig.reader, subject, start)
	require.Len(t, copies, 1, "the deliberate delivery adds exactly one recipient sequence")
	delivered := copies[0]
	require.NotZero(t, delivered.seq)
	require.Equal(t, subject, delivered.item.Topic)
	require.Equal(t, manualEnvelope, delivered.item.EventID)
	require.Equal(t, sendText(t, deliberateSendRequest), delivered.item.PayloadSummary)
}

func TestSearchIntakeRetainsAnUnconfirmedStoreAfterControllerClaim(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const recipient, role = dispatchRequestTarget, "legion-test-controller"
	rig := newSearchListenerRig(t, true)
	subject := contracts.LegacyAgentSubject(recipient)
	rig.register(t, recipient, "Search recipient")
	before, err := rig.reader.JS().StreamInfo(bus.Stream)
	require.NoError(t, err)
	start := before.State.LastSeq + 1

	automatic := rig.sent(t, searchSendRequest, recipient)
	stored := storedEnvelopesFrom(t, ctx, rig.reader, subject, start)
	require.Len(t, stored, 1)
	require.Equal(t, automatic, stored[0].item.EventID)
	require.Equal(t, sendText(t, searchSendRequest), stored[0].item.PayloadSummary)
	originalSequence := stored[0].seq

	_, claim, err := rig.registry.SetRole(recipient, rigMachineID, role, false)
	require.NoError(t, err)
	require.Equal(t, recipient, claim.HolderSessionID)
	state, err := rig.reader.ControllerDeliveryState(ctx, recipient)
	require.NoError(t, err)
	require.True(t, state.Controller)
	require.False(t, state.Pending)
	copies := storedEnvelopesFrom(t, ctx, rig.reader, subject, start)
	require.Len(t, copies, 1)
	require.Equal(t, originalSequence, copies[0].seq)

	manualEnvelope := rig.sent(t, deliberateSendRequest, recipient)
	copies = storedEnvelopesFrom(t, ctx, rig.reader, subject, start)
	require.Len(t, copies, 2, "the deliberate delivery adds exactly one recipient sequence")
	delivered := copies[1]
	require.NotZero(t, delivered.seq)
	require.Equal(t, subject, delivered.item.Topic)
	require.Equal(t, manualEnvelope, delivered.item.EventID)
	require.Equal(t, sendText(t, deliberateSendRequest), delivered.item.PayloadSummary)
}

type issuedDispatchRig struct {
	*listenerRig
	issuer   clusterIssuer
	url      string
	sends    *sendWatch
	database *dispatchstore.Store
}

func newIssuedDispatchRig(t *testing.T, configureRelay ...func(*sessionRelays)) *issuedDispatchRig {
	t.Helper()
	warm, cold, sessionClock := stillRouteListeners(t)
	deliveryLog := startListenerDelivery(t, warm, configureRelay...)
	useDispatchPrincipal(cold, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	routes := http.NewServeMux()
	registerV1Routes(routes, cold, rigMachineID, listenerRigLogger(t, "cold listener"))
	listener := apiAuth(listenerAPIAuth{verifier: issuer.verifier, logger: listenerRigLogger(t, "cold listener auth")}, routes)
	sends := &sendWatch{}
	server := httptest.NewServer(sends.wrap(listener))
	t.Cleanup(server.Close)
	return &issuedDispatchRig{
		listenerRig: &listenerRig{warm: warm, cold: cold, listener: listener, token: issuer.token(t, rigDispatchPrincipal),
			deliveryLog: deliveryLog, sessionClock: sessionClock, nats: testnats.URL(t)},
		issuer: issuer, url: server.URL, sends: sends, database: migratedDispatchDatabase(t),
	}
}

func (s *sendWatch) answered() []watchedSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]watchedSend(nil), s.answers...)
}
