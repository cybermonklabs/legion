package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

func directTurnSend(t *testing.T, d *listenerDeps, role, key string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{
		"target_session":  "ses_direct_turn_holder",
		"source":          "dispatch",
		"role":            role,
		"idempotency_key": key,
		"message":         "direct role payload",
	})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(string(body)))
	request = request.WithContext(withVerifiedPrincipal(testwait.Context(t), rigDispatchPrincipal))
	response := httptest.NewRecorder()
	sendHandler(d, logging.New("direct-turn-test")).ServeHTTP(response, request)
	return response
}

func directTurnRig(t *testing.T) (*listenerDeps, string) {
	t.Helper()
	_, uri := testnats.Start(t)
	client := setupPublishTestClientOn(t, uri)
	harness := newListenerDeliveryHarnessOn(t, client)
	d := harness.publishDeps(t)
	useDispatchPrincipal(d, rigDispatchPrincipal)
	claimRoleFor(t, d.registry, d.sessions, "ses_direct_turn_holder", "direct-turn", nil)
	d.delivery.roleTurns = listenerRoleTurns(client, "direct-turn-listener")
	return d, uri
}

func TestRoleMarkedDirectSendStoresFenceAndPlainSendTakesNoTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		role string
		key  string
	}{
		{name: "role event id", role: "direct-turn"},
		{name: "role keyed id", role: "direct-turn", key: "direct-turn-key"},
		{name: "plain agent send", key: "plain-direct-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, uri := directTurnRig(t)
			if tc.role != "" {
				listenertest.ProvisionRoleLease(t, uri, 1)
			} else {
				d.delivery.roleTurns.ReadLease = func(context.Context, string) (*rolelease.Lease, error) {
					t.Error("a plain agent send read role lease authority")
					return &rolelease.Lease{Active: &rolelease.Active{}}, nil
				}
			}
			answer := directTurnSend(t, d, tc.role, tc.key)
			if answer.Code != http.StatusOK {
				t.Fatalf("direct send = %d %s", answer.Code, answer.Body.String())
			}
			ctx := testwait.Context(t)
			stored, err := d.client.LastStoredMessage(ctx, "notifications.agent.ses_direct_turn_holder")
			if err != nil {
				t.Fatal(err)
			}
			fenceSubject := stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject)
			fenceSequence := stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequence)
			if tc.role == "" {
				if fenceSubject != "" || fenceSequence != "" {
					t.Fatalf("plain direct send carries role fence %q at %q", fenceSubject, fenceSequence)
				}
				if _, err := d.client.LastStoredMessage(ctx, "notifications.envoy.kept.fence.direct-turn"); !errors.Is(err, nats.ErrMsgNotFound) {
					t.Fatalf("plain direct send took a role turn: %v", err)
				}
				return
			}
			if fenceSubject != "notifications.envoy.kept.fence.direct-turn" || fenceSequence == "" {
				t.Fatalf("role-marked direct send carries no canonical role fence: %+v", stored.Headers)
			}
			last, err := d.client.LastStoredMessage(ctx, fenceSubject)
			if err != nil {
				t.Fatal(err)
			}
			release, err := rolelease.DecodeRoleTurn(last.Data)
			if err != nil || release.Kind != rolelease.TurnRelease || native.FormatSequence(release.Releases) != fenceSequence {
				t.Fatalf("direct send did not release its payload turn: %+v, %v", release, err)
			}
		})
	}
}

func TestRoleMarkedDirectSendRefusesActiveOrMovingAuthority(t *testing.T) {
	t.Parallel()
	for _, moving := range []bool{false, true} {
		name := "active"
		if moving {
			name = "moving"
		}
		t.Run(name, func(t *testing.T) {
			d, uri := directTurnRig(t)
			listenertest.ProvisionRoleLease(t, uri, 1)
			ctx := testwait.Context(t)
			kv, err := bus.OpenKeyValue(ctx, d.client.Connection(), d.client.JS(), rolelease.LeaseBucket)
			if err != nil {
				t.Fatal(err)
			}
			stamp := rolelease.ServingStamp(1, "direct-turn-object", "11111111111111111111111111111111")
			if moving {
				stamp = rolelease.MovingStamp(2, "direct-turn-next")
			}
			stampBody, err := rolelease.EncodeStamp(stamp)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := kv.PutWithin(ctx, rolelease.StampKey, stampBody); err != nil {
				t.Fatal(err)
			}
			if !moving {
				lease := rolelease.Lease{Generation: 1, Role: "direct-turn", Active: &rolelease.Active{
					Pair: rolelease.Pair{Generation: 1}, Side: rolelease.SideListener,
				}}
				body, err := rolelease.EncodeLease(lease)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := kv.PutWithin(ctx, "lease.1.direct-turn", body); err != nil {
					t.Fatal(err)
				}
			}
			answer := directTurnSend(t, d, "direct-turn", "refused-direct-turn")
			if answer.Code != http.StatusServiceUnavailable {
				t.Fatalf("role-marked direct send under %s authority = %d %s", name, answer.Code, answer.Body.String())
			}
			if _, err := d.client.LastStoredMessage(ctx, "notifications.agent.ses_direct_turn_holder"); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("role-marked direct send stored under %s authority: %v", name, err)
			}
		})
	}
}

func TestRoleMarkedDirectSendRejectsPayloadAfterMoveFence(t *testing.T) {
	t.Parallel()
	d, _ := directTurnRig(t)
	ctx := testwait.Context(t)
	d.delivery.roleTurns = &roleturn.Runner{
		Mailbox: listenerRoleMailbox{client: d.client}, Writer: "direct-turn-race", Duration: 3 * time.Second,
		ReadLease: func(context.Context, string) (*rolelease.Lease, error) { return nil, nil },
	}
	turn, err := d.delivery.roleTurns.Acquire(ctx, "direct-turn")
	if err != nil {
		t.Fatal(err)
	}
	fence, err := rolelease.RoleTurnWrite("notifications.envoy.kept.fence.direct-turn", rolelease.RoleTurn{
		Kind: rolelease.TurnFence, ActivationID: "22222222222222222222222222222222",
	}, turn.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.delivery.roleTurns.Mailbox.Publish(ctx, fence); err != nil {
		t.Fatal(err)
	}
	item := contracts.AgentSendEnvelope("ses_direct_turn_holder", "late-direct-send", contracts.Message{Text: "late payload"})
	item.Role = "direct-turn"
	step := bus.WithPublishHeaders(ctx, nats.Header(turn.Headers(nil).Map()))
	if _, err := d.client.PublishAckByKeyWithinKeptFor(step, item, bus.Keep{}); !bus.IsCASConflict(err) {
		t.Fatalf("role-marked direct publish after move fence = %v, want CAS refusal", err)
	}
	if _, err := d.client.LastStoredMessage(ctx, "notifications.agent.ses_direct_turn_holder"); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("late direct payload stored after move fence: %v", err)
	}
}
