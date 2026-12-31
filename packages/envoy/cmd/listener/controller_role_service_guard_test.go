package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestRoleServiceDoesNotStoreARoutineNoticeForAController(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ordinary_holder", "already_controller", "claim_during_write"} {
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			const holder, role, controller = "ses_role_service_holder", "role-service-reviewer", "legion-test-controller"
			rig := newListenerRig(t, nil)
			rig.register(t, holder, "The role's live holder")
			reader := rig.warm.client
			subject := contracts.LegacyAgentSubject(holder)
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
			gate := dispatchstore.NewControllerDeliveryGate(migratedDispatchDatabase(t).Pool)
			require.NoError(t, gate.Initialize(ctx, nil))
			serveKeptControllerDelivery(t, reader, gate)
			registry, err := store.Open(t.Context(), reader.Conn, store.WithReplicas(1), store.WithControllerDeliveryClaims(reader))
			require.NoError(t, err)
			t.Cleanup(registry.StopWatch)
			waitForRegistry(t, registry)
			claim := func(role string) {
				t.Helper()
				_, held, err := registry.SetRole(holder, rigMachineID, role, false)
				require.NoError(t, err)
				require.Equal(t, holder, held.HolderSessionID)
			}
			claim(role)
			requireController := func() {
				t.Helper()
				claim(controller)
				state, err := reader.ControllerDeliveryState(ctx, holder)
				require.NoError(t, err)
				require.True(t, state.Controller)
				require.False(t, state.Pending)
			}
			deps := *rig.cold
			deps.client, deps.registry = writer, registry
			deps.confirmed = newConfirmedRecord(t)
			cfg := *deps.delivery
			cfg.client, cfg.registry = writer, registry
			cfg.forwardRole = startRoleForward(writer, cfg.clk())
			cfg.controllerDeliveryGate = true
			deps.delivery = &cfg
			adapter := &testRoleServiceListener{deps: &deps}
			var sender rolesend.Sender = adapter
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "dispatch-41")
			item.EventID, item.Source, item.SourceEventID = "dispatch-41", "dispatch", "41"
			item.ControllerDelivery = contracts.ControllerDeliveryRoutine
			item.Payload = `{"issue_key":"TT-1","project":"TT","type":"issue.updated","payload":{"title":"A routine update to TT-1"}}`
			request := rolesend.Request{Role: role, Envelope: item, PublicationID: item.DedupeKey}
			if name == "ordinary_holder" {
				answer := sender.Send(ctx, request)
				require.Equal(t, rolesend.Delivered, answer.Outcome, adapter.response.Body.String())
				stored, err := stream.GetLastMsgForSubject(ctx, subject)
				require.NoError(t, err)
				require.Contains(t, string(stored.Data), `"event_id":"dispatch-41"`)
				require.Contains(t, string(stored.Data), `"controller_delivery":"routine"`)
				require.NotEmpty(t, stored.Header.Get(bus.ControllerDeliveryEpochHeader))
				return
			}
			claimDuringWrite := name == "claim_during_write"
			if !claimDuringWrite {
				requireController()
			}
			release := make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			if claimDuringWrite {
				blocked.HoldNext(release)
			}
			done := make(chan rolesend.Answer, 1)
			go func() { done <- sender.Send(ctx, request) }()
			if claimDuringWrite {
				testwait.Eventually(t, "the role service's actual recipient write to reach the hold", func() bool { return blocked.Sent() == 1 })
				requireController()
				resume()
			}
			answer := testwait.Receive(t, "the role service to answer", done)
			if stored, err := stream.GetLastMsgForSubject(ctx, subject); err == nil {
				t.Fatalf("role service stored the forbidden message at %d on %s (HTTP %d)", stored.Sequence, subject, adapter.response.Code)
			} else {
				require.ErrorIs(t, err, jetstream.ErrMsgNotFound)
			}
			require.Equal(t, rolesend.Unavailable, answer.Outcome)
			require.Equal(t, http.StatusServiceUnavailable, adapter.response.Code, adapter.response.Body.String())
			require.Contains(t, adapter.response.Body.String(), bus.ErrAutomaticDeliveryIneligible.Error())

			item.EventID, item.DedupeKey, item.SourceEventID = "deliberate-role-service", "deliberate-role-service", ""
			item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
			request.Envelope = item
			answer = sender.Send(ctx, request)
			require.Equal(t, rolesend.Delivered, answer.Outcome, adapter.response.Body.String())
			stored, err := stream.GetLastMsgForSubject(ctx, subject)
			require.NoError(t, err)
			require.Contains(t, string(stored.Data), `"event_id":"deliberate-role-service"`)
			require.Contains(t, string(stored.Data), `"dispatch_deliberate":true`)
			require.NotContains(t, string(stored.Data), `"controller_delivery"`)
			require.Empty(t, stored.Header.Get(bus.ControllerDeliveryEpochHeader))
		})
	}
}

type testRoleServiceListener struct {
	deps     *listenerDeps
	response *httptest.ResponseRecorder
}

func (s *testRoleServiceListener) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages/publish", nil)
	r = r.WithContext(withVerifiedPrincipal(ctx, rigDispatchPrincipal))
	s.response = httptest.NewRecorder()
	record, w := beginMessageRoute(s.response, r, s.deps.delivery.logger, publishRoute)
	item := request.Envelope
	record.item = &item
	keep := false
	sendToRole(ctx, w, nil, nil, record, s.deps, item, senderOf(r, item), listenerwire.PublishRequest{Keep: &keep}, request.Role, s.deps.clk().Now(), nil, bus.Keep{}, "", nil)
	if s.response.Code == http.StatusOK {
		return rolesend.Answer{Outcome: rolesend.Delivered, EventID: item.EventID}
	}
	return rolesend.StatusAnswer(s.response.Code)
}
