package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestSearchIntakeLiveSendStopsAtControllerClaim(t *testing.T) {
	t.Parallel()
	searchIntakeStopsAtControllerClaim(t, false, false)
}

func TestSearchIntakeOfflinePublishStopsAtControllerClaim(t *testing.T) {
	t.Parallel()
	searchIntakeStopsAtControllerClaim(t, true, false)
}

func TestSearchIntakeRetainsAnUnconfirmedStoreAfterControllerClaim(t *testing.T) {
	t.Parallel()
	searchIntakeStopsAtControllerClaim(t, false, true)
}

func TestSearchIntakeStaysPendingWithoutGuardedListener(t *testing.T) {
	ctx := testwait.Context(t)
	const recipient = "ses_search_floor_pending"
	rig := newIssuedDispatchRig(t)
	rig.register(t, recipient, "Search compatibility recipient")
	var searchPosts, legacyPosts atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/messages/send/search-v1":
			searchPosts.Add(1)
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		case "/v1/messages/send":
			legacyPosts.Add(1)
		}
		rig.listener.ServeHTTP(w, r)
	}))
	t.Cleanup(listener.Close)
	token := accountTokenFile(t, rig.issuer.token(t, rigDispatchPrincipal))
	database := migratedDispatchDatabase(t)
	dispatch := &dispatchRig{database: database}
	dispatch.dispatch = roleRouteDispatchMux(t, database, listener.URL, rig.warm.client, func(input *dispatchapi.DepsInput) {
		presentAccountToken(input, token)
		input.NewIssueSession = recipient
		input.ControllerHolders = func(context.Context) (map[string]struct{}, error) { return nil, nil }
		input.ControllerDeliveryGate = true
	})
	issue := dispatch.issueKey(t, "Search pending across the listener floor")
	testwait.Until(t, "the Search intent relay to acquire its lease", func() (string, bool) {
		token, _, err := duty.HoldToken(ctx, database.Pool, "dispatch-outbox")
		return token, err == nil && strings.HasPrefix(token, model.SearchIntakeRelayTokenPrefix)
	})

	response := dispatch.asHuman(t, http.MethodPost, "/api/v2/issues/"+issue+"/search-intake",
		map[string]string{"session": recipient, "body": "A Search offer awaiting a guarded listener"})
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	post := decodeRigBody[rigMessage](t, response)
	testwait.Eventually(t, "the transient Search refusal to be recorded", func() bool {
		var intentState, attemptState, failure, envelope string
		var scheduled bool
		require.NoError(t, database.Pool.QueryRow(ctx, `
			select i.state, d.state, coalesce(i.last_error, ''), coalesce(d.envelope_id, ''),
			       i.next_attempt_at is not null and i.attempt_count > 0
			from delivery_intents i
			join message_deliveries d on d.message_id = i.post_id and d.attempt = i.attempt
			where i.post_kind = 'message' and i.post_id = $1 and i.reason = $2`,
			post.ID, model.IntentReasonSearchIntake).Scan(&intentState, &attemptState, &failure, &envelope, &scheduled))
		require.Equal(t, model.IntentPending, intentState, failure)
		require.Equal(t, model.DeliveryStatePending, attemptState, failure)
		require.Empty(t, envelope)
		if failure == "" {
			return false
		}
		require.Contains(t, failure, "guarded Search send")
		return scheduled
	})
	require.Positive(t, searchPosts.Load())
	require.Zero(t, legacyPosts.Load())
	copies, err := readStored(ctx, rig.warm.client, contracts.LegacyAgentSubject(recipient))
	require.NoError(t, err)
	require.Empty(t, copies)
}

func TestSearchIntakeHandoverChecksSuccessor(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name       string
		live       bool
		gateOff    bool
		wantIntent string
	}{
		{name: "live_listener", live: true, wantIntent: model.IntentSent},
		{name: "offline_dispatch", wantIntent: model.IntentQueued},
		{name: "gate_off_live", live: true, gateOff: true, wantIntent: model.IntentSent},
		{name: "gate_off_offline", gateOff: true, wantIntent: model.IntentQueued},
	} {
		t.Run(path.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			const previous, ordinary, controller = "ses_search_previous", "ses_search_ordinary", "ses_search_controller"
			const role = "legion-test-controller"
			const automatic, deliberate = "Automatic Search capture before handover", "A deliberately addressed message before handover"
			var cfg listenerDeliveryHandlerConfig
			rig := newIssuedDispatchRig(t, func(relays *sessionRelays) { cfg = relays.cfg })
			reader := rig.warm.client
			js, err := jetstream.New(reader.Conn)
			require.NoError(t, err)
			stream, err := js.Stream(ctx, bus.Stream)
			require.NoError(t, err)
			info, err := stream.Info(ctx)
			require.NoError(t, err)
			info.Config.AllowAtomicPublish = true
			_, err = js.UpdateStream(ctx, info.Config)
			require.NoError(t, err)

			database := migratedDispatchDatabase(t)
			gate := dispatchstore.NewControllerDeliveryGate(database.Pool)
			require.NoError(t, gate.Initialize(ctx, nil))
			serveKeptControllerDelivery(t, reader, gate)
			registry, err := store.Open(t.Context(), reader.Conn, store.WithReplicas(1), store.WithControllerDeliveryClaims(reader))
			require.NoError(t, err)
			t.Cleanup(registry.StopWatch)
			waitForRegistry(t, registry)
			cfg.registry, cfg.controllerDeliveryGate = registry, !path.gateOff

			if path.live {
				startSessionStandIn(t, rig.nats, previous, nil)
				registration := dispatchRequest(t, http.MethodPost, "/v1/interests/subscribe", map[string]any{
					"session_id": previous, "self_subscribed": true, "topics": []string{},
					"capabilities": []string{"aside", "btw", "steer"},
					"delivery":     map[string]any{"consumer": true, "epoch": "search-handover"},
				}, rigUserHeader, rigHuman)
				response := httptest.NewRecorder()
				subscribeHandler(rig.warm, rigMachineID, cfg.logger).ServeHTTP(response, registration)
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				require.Contains(t, response.Body.String(), `"mode":"consumer"`)
			}

			claims := roles.NewBuckets(reader, roles.Windows{})
			token := accountTokenFile(t, rig.issuer.token(t, rigDispatchPrincipal))
			dispatch := &dispatchRig{database: database}
			dispatch.dispatch = roleRouteDispatchMux(t, database, rig.url, reader, func(input *dispatchapi.DepsInput) {
				presentAccountToken(input, token)
				input.NewIssueSession = previous
				input.ControllerHolders = claims.ReadControllerHolders
				input.ControllerDeliveryGate = !path.gateOff
				input.ListenerTakeoverWindow = time.Nanosecond
			})
			issue := dispatch.issueKey(t, "Search storage before session handover")
			testwait.Until(t, "the Search intent relay to acquire its lease", func() (string, bool) {
				token, _, err := duty.HoldToken(ctx, database.Pool, "dispatch-outbox")
				return token, err == nil && strings.HasPrefix(token, model.SearchIntakeRelayTokenPrefix)
			})

			send := func(t *testing.T, target, reason string, body map[string]string, from uint64) (bus.StoredMessage, roleframe.Frame) {
				t.Helper()
				response := dispatch.asHuman(t, http.MethodPost, target, body)
				require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
				post := decodeRigBody[rigMessage](t, response)
				state, envelopeID, failure := searchIntentAtRest(t, dispatch, post.ID, reason)
				require.Equal(t, path.wantIntent, state, failure)
				require.NotEmpty(t, envelopeID)
				subject := contracts.LegacyAgentSubject(previous)
				messages, err := readStoredFrom(ctx, reader, subject, from)
				require.NoError(t, err)
				require.Len(t, messages, 1, "the original message on %s", subject)
				stored := messages[0]
				require.Equal(t, subject, stored.Subject)
				frame, err := roleframe.Read(stored.Data)
				require.NoError(t, err)
				item := frame.Envelope()
				require.Equal(t, envelopeID, item.EventID)
				require.Equal(t, body["body"], item.PayloadSummary)
				return stored, frame
			}
			if path.gateOff {
				subject := contracts.LegacyAgentSubject(previous)
				state, err := reader.ControllerDeliveryState(ctx, previous)
				require.NoError(t, err)
				require.False(t, state.Controller)
				require.False(t, state.Pending)

				response := dispatch.asHuman(t, http.MethodPost, "/api/v2/issues/"+issue+"/search-intake",
					map[string]string{"session": previous, "body": automatic})
				require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
				post := decodeRigBody[rigMessage](t, response)
				var intentState, attemptState, envelope, failure string
				var scheduled bool
				testwait.Eventually(t, "the classified Search refusal to be recorded", func() bool {
					err := database.Pool.QueryRow(ctx, `
						select i.state, d.state, coalesce(d.envelope_id, ''), coalesce(i.last_error, ''),
						       i.next_attempt_at is not null and i.attempt_count > 0
						from delivery_intents i
						join message_deliveries d on d.message_id = i.post_id and d.attempt = i.attempt
						where i.post_kind = 'message' and i.post_id = $1 and i.reason = $2`,
						post.ID, model.IntentReasonSearchIntake).Scan(&intentState, &attemptState, &envelope, &failure, &scheduled)
					require.NoError(t, err)
					return intentState != model.IntentPending || failure != ""
				})
				require.Equal(t, model.IntentPending, intentState, "Search with the gate off: %s", failure)
				require.Equal(t, model.DeliveryStatePending, attemptState)
				require.True(t, scheduled)
				require.Empty(t, envelope)
				require.Regexp(t, `controller delivery authority is unavailable for search Dispatch event "[^"]+"`, failure)
				require.Contains(t, failure, " to "+strconv.Quote(subject))

				answers := rig.sends.answered()
				if path.live {
					require.NotEmpty(t, answers, "Search reached the real listener send endpoint")
					require.Equal(t, http.StatusServiceUnavailable, answers[0].status, answers[0].body)
					require.Contains(t, answers[0].body, "controller delivery authority is unavailable for search Dispatch event")
				} else {
					require.Empty(t, answers, "unresolved Search reached Dispatch's offline publisher")
				}
				copies, err := readStoredFrom(ctx, reader, subject, 1)
				require.NoError(t, err)
				require.Empty(t, copies, "the refused Search must not create a broker copy")

				manual, explicit := send(t, "/api/v1/issues/"+issue+"/messages", model.IntentReasonDirect,
					map[string]string{"target": "session:" + previous, "delivery": "aside", "body": deliberate}, 1)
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

			stored, automaticFrame := send(t, "/api/v2/issues/"+issue+"/search-intake", model.IntentReasonSearchIntake,
				map[string]string{"session": previous, "body": automatic}, 1)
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
				_, claim, err := registry.SetRole(session, rigMachineID, role, false)
				require.NoError(t, err)
				require.Equal(t, session, claim.HolderSessionID)
			}
			handover := func(t *testing.T, successor string, frame roleframe.Frame, source bus.StoredMessage) ([]bus.StoredMessage, error) {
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
				copies, err := handover(t, controller, automaticFrame, withoutEpoch)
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
				copies, err := handover(t, ordinary, automaticFrame, withoutEpoch)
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
				manual, frame := send(t, "/api/v1/issues/"+issue+"/messages", model.IntentReasonDirect,
					map[string]string{"target": "session:" + previous, "delivery": "aside", "body": deliberate}, stored.Sequence+1)
				copies, err := handover(t, controller, frame, manual)
				require.NoError(t, err)
				require.Len(t, copies, 1)
				require.Equal(t, contracts.LegacyAgentSubject(controller), copies[0].Subject)
				delivered, err := roleframe.Read(copies[0].Data)
				require.NoError(t, err)
				require.Equal(t, frame.Envelope().EventID, delivered.Envelope().EventID)
				require.Equal(t, deliberate, delivered.Envelope().PayloadSummary)
			})
		})
	}
}

func searchIntakeStopsAtControllerClaim(t *testing.T, offline, uncertain bool) {
	t.Helper()
	ctx := testwait.Context(t)
	const recipient, role = "ses_search_claim", "legion-test-controller"
	const automatic, deliberate = "Automatic Search capture", "A deliberately addressed message"
	rig := newIssuedDispatchRig(t)
	reader := rig.warm.client
	subject := contracts.LegacyAgentSubject(recipient)
	blocked := testnats.StartUnansweredRelayOn(t, rig.nats, subject)
	writer := setupPublishTestClientOn(t, blocked.URL())
	js, err := jetstream.New(reader.Conn)
	require.NoError(t, err)
	stream, err := js.Stream(ctx, bus.Stream)
	require.NoError(t, err)
	info, err := stream.Info(ctx)
	require.NoError(t, err)
	info.Config.AllowAtomicPublish = true
	_, err = js.UpdateStream(ctx, info.Config)
	require.NoError(t, err)

	publisher := reader
	wantIntent, wantDeliberate := model.IntentRefused, model.IntentSent
	if offline {
		publisher = writer
		wantIntent, wantDeliberate = model.IntentFailed, model.IntentQueued
	} else {
		rig.cold.client = writer
		rig.register(t, recipient, "Search recipient")
	}
	database := migratedDispatchDatabase(t)
	gate := dispatchstore.NewControllerDeliveryGate(database.Pool)
	require.NoError(t, gate.Initialize(ctx, nil))
	serveKeptControllerDelivery(t, reader, gate)
	registry, err := store.Open(t.Context(), reader.Conn, store.WithReplicas(1), store.WithControllerDeliveryClaims(reader))
	require.NoError(t, err)
	waitForRegistry(t, registry)

	claims := roles.NewBuckets(reader, roles.Windows{})
	listenerURL, controllerHolders := rig.url, claims.ReadControllerHolders
	allowClaimRead := func() {}
	if uncertain {
		listenerURL, controllerHolders, allowClaimRead = searchIntakeUnconfirmedResponse(t, rig.listener, controllerHolders)
		defer allowClaimRead()
		wantIntent = model.IntentFailed
	}
	token := accountTokenFile(t, rig.issuer.token(t, rigDispatchPrincipal))
	dispatch := &dispatchRig{database: database}
	dispatch.dispatch = roleRouteDispatchMux(t, database, listenerURL, publisher, func(input *dispatchapi.DepsInput) {
		presentAccountToken(input, token)
		input.NewIssueSession = recipient
		input.ControllerHolders = controllerHolders
		input.ControllerDeliveryGate = true
		input.ListenerTakeoverWindow = time.Nanosecond
	})
	issue := dispatch.issueKey(t, "Search storage after a controller claim")
	outboxReady := func() (string, bool) {
		token, _, err := duty.HoldToken(ctx, database.Pool, "dispatch-outbox")
		return token, err == nil && strings.HasPrefix(token, model.SearchIntakeRelayTokenPrefix)
	}
	testwait.Until(t, "the Search intent relay to acquire its lease", outboxReady)

	before, err := reader.JS().StreamInfo(bus.Stream)
	require.NoError(t, err)
	start := before.State.LastSeq + 1
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	blocked.HoldNext(release)
	request := dispatchRequest(t, http.MethodPost, "/api/v2/issues/"+issue+"/search-intake",
		map[string]string{"session": recipient, "body": automatic}, rigUserHeader, rigHuman)
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		dispatch.dispatch.ServeHTTP(response, request)
		responses <- response
	}()
	testwait.Eventually(t, "Search's real write to the recipient subject to reach the hold", func() bool { return blocked.Sent() == 1 })
	var autoID string
	require.NoError(t, database.Pool.QueryRow(ctx, `select id::text from messages where issue_key = $1 and body = $2`,
		issue, automatic).Scan(&autoID))
	var originalSequence uint64
	if uncertain {
		resume()
		testwait.Eventually(t, "Dispatch to retry the unconfirmed store and then fail a controller read", func() bool {
			var state, failure string
			var tries int
			err := database.Pool.QueryRow(ctx, `
				select state, coalesce(last_error, ''), attempt_count
				from delivery_intents where post_kind = 'message' and post_id = $1`, autoID).Scan(&state, &failure, &tries)
			require.NoError(t, err)
			require.Equal(t, model.IntentPending, state)
			if tries < 2 {
				return false
			}
			require.Equal(t, contracts.StoreUnconfirmedCause, failure)
			return true
		})
		stored := storedEnvelopesFrom(t, ctx, reader, subject, start)
		require.Len(t, stored, 1)
		require.Equal(t, automatic, stored[0].item.PayloadSummary)
		originalSequence = stored[0].seq
	}
	_, claim, err := registry.SetRole(recipient, rigMachineID, role, false)
	require.NoError(t, err)
	require.Equal(t, recipient, claim.HolderSessionID)
	state, err := reader.ControllerDeliveryState(ctx, recipient)
	require.NoError(t, err)
	require.True(t, state.Controller)
	require.False(t, state.Pending)
	resume()
	allowClaimRead()

	created := testwait.Receive(t, "the Search submission response", responses)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	require.Equal(t, autoID, decodeRigBody[rigMessage](t, created).ID)
	autoState, autoEnvelope, lastError := searchIntentAtRest(t, dispatch, autoID, model.IntentReasonSearchIntake)
	copies := storedEnvelopesFrom(t, ctx, reader, subject, start)
	wantCopies := 0
	if uncertain {
		require.Equal(t, contracts.StoreUnconfirmedCause, lastError)
		require.Len(t, copies, 1)
		require.Equal(t, originalSequence, copies[0].seq)
		wantCopies = 1
	} else if len(copies) != 0 {
		t.Errorf("Search stored one or more envelopes after the confirmed controller claim, first sequence %d, body %q (intent %s)", copies[0].seq, copies[0].item.PayloadSummary, autoState)
	}
	require.Equal(t, wantIntent, autoState)
	require.Empty(t, autoEnvelope)

	posted := dispatch.asHuman(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]string{"target": "session:" + recipient, "delivery": "aside", "body": deliberate})
	require.Equal(t, http.StatusCreated, posted.Code, posted.Body.String())
	manual := decodeRigBody[rigMessage](t, posted)
	manualState, manualEnvelope, _ := searchIntentAtRest(t, dispatch, manual.ID, model.IntentReasonDirect)
	require.Equal(t, wantDeliberate, manualState)
	copies = storedEnvelopesFrom(t, ctx, reader, subject, start)
	require.Len(t, copies, wantCopies+1, "the deliberate delivery adds exactly one recipient sequence")
	delivered := copies[wantCopies]
	require.NotZero(t, delivered.seq)
	require.Equal(t, subject, delivered.item.Topic)
	require.NotEmpty(t, manualEnvelope)
	require.Equal(t, manualEnvelope, delivered.item.EventID)
	require.Equal(t, deliberate, delivered.item.PayloadSummary)
	t.Logf("the deliberate delivery stored envelope %s at sequence %d on %s", manualEnvelope, delivered.seq, subject)
}

func searchIntentAtRest(t *testing.T, rig *dispatchRig, post, reason string) (state, envelope, lastError string) {
	t.Helper()
	testwait.Eventually(t, "the exact delivery intent to settle", func() bool {
		var gotReason string
		err := rig.database.Pool.QueryRow(t.Context(), `
			select i.reason, i.state, coalesce(d.envelope_id, ''), coalesce(i.last_error, '')
			from delivery_intents i
			join message_deliveries d on d.message_id = i.post_id and d.attempt = i.attempt
			where i.post_kind = 'message' and i.post_id = $1`, post).Scan(&gotReason, &state, &envelope, &lastError)
		require.NoError(t, err)
		require.Equal(t, reason, gotReason)
		return state != model.IntentPending
	})
	return state, envelope, lastError
}

func searchIntakeUnconfirmedResponse(t *testing.T, listener http.Handler, holders func(context.Context) (map[string]struct{}, error)) (
	string, func(context.Context) (map[string]struct{}, error), func(),
) {
	t.Helper()
	var responseReplaced atomic.Bool
	var readsAfterStore atomic.Int32
	claimed := make(chan struct{})
	endWait := sync.OnceFunc(func() { close(claimed) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/send/search-v1" || responseReplaced.Load() {
			listener.ServeHTTP(w, r)
			return
		}
		stored := httptest.NewRecorder()
		listener.ServeHTTP(stored, r)
		if stored.Code != http.StatusOK {
			t.Errorf("the real listener did not confirm storage: HTTP %d %s", stored.Code, stored.Body.String())
			w.WriteHeader(stored.Code)
			_, _ = w.Write(stored.Body.Bytes())
			return
		}
		responseReplaced.Store(true)
		writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Code: listenerwire.CodeMaybeStored, Error: "the test dropped the storage confirmation"})
	}))
	t.Cleanup(server.Close)
	return server.URL, func(ctx context.Context) (map[string]struct{}, error) {
		if responseReplaced.Load() {
			switch readsAfterStore.Add(1) {
			case 1:
				return nil, errors.New("a transient controller claim read failure after the unconfirmed store")
			default:
				select {
				case <-claimed:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
		}
		return holders(ctx)
	}, endWait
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
