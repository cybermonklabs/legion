package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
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

func searchIntakeStopsAtControllerClaim(t *testing.T, offline, uncertain bool) {
	t.Helper()
	ctx := testwait.Context(t)
	const recipient, role = "ses_search_claim", "legion-test-controller"
	const automatic, deliberate = "Automatic Search capture", "A deliberately addressed message"
	rig := newRoleRouteRig(t)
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
		if r.URL.Path != "/v1/messages/send" || responseReplaced.Load() {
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
