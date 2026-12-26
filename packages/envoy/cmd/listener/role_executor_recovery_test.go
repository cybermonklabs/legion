package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
)

func TestExecutorKeepDuplicateStopsAtOwnEndedStampedLink(t *testing.T) {
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	a := executorAction(t, "executor-ended-duplicate", "", "ended-duplicate")
	result, err := e.execute(ctx, a)
	if err != nil || result.Copy == nil {
		t.Fatalf("initial execution = %+v, %v", result, err)
	}
	if _, err := client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(a.Role), []byte(`{"kept":`+native.FormatSequence(result.Copy.Sequence)+`}`), 0); err != nil {
		t.Fatal(err)
	}
	item, err := executorEnvelope(a)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := e.turns.Acquire(ctx, a.Role)
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Release(ctx)
	step := bus.WithPublishHeaders(ctx, nats.Header(turn.Headers(native.Headers{
		{Name: native.HeaderPublicationDigest, Value: a.PublicationDigest},
		{Name: native.HeaderOriginSubject, Value: a.OriginSubject},
	}).Map()))
	step = context.WithValue(step, rolePayloadStepKey{}, &rolePayloadStep{role: a.Role, turn: turn})
	step = context.WithValue(step, roleExecutionDigestKey{}, a.PublicationDigest)
	kept, err := storeKeptRoleCopy(step, e.cfg, a.Role, item, e.cfg.keepPublish, bus.Keep{})
	if err != nil || kept.sequence != result.Copy.Sequence {
		t.Fatalf("duplicate keep after cursor ended own copy = %+v, %v; want original sequence %d", kept, err, result.Copy.Sequence)
	}
	last, err := client.LastStoredMessage(ctx, a.Target)
	if err != nil || last.Sequence != result.Copy.Sequence || strings.Contains(last.MsgID, ":after:") {
		t.Fatalf("duplicate keep appended past its own stamped link: %+v, %v", last, err)
	}
}

func TestExecutorBindingRetainsDecisionAfterHolderPolicyChanges(t *testing.T) {
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	a := executorAction(t, "executor-binding-refusal", "", "refusal")
	a.DeliveryMode = "connected_only"
	first, err := e.execute(ctx, a)
	if err != nil || first.Outcome != "binding" {
		t.Fatalf("initial refusal = %+v, %v", first, err)
	}
	binding, err := rolelease.DecodeFenceBinding(first.Binding)
	if err != nil || binding.Kind != rolelease.BindingRefused || binding.Answer.Reason != rolelease.ReasonUnclaimed {
		t.Fatalf("initial refusal binding = %+v, %v", binding, err)
	}
	e.cfg.registry, e.cfg.sessions = nil, nil
	replay, err := e.execute(ctx, a)
	if err != nil || replay.Outcome != "binding" || string(replay.Binding) != string(first.Binding) {
		t.Fatalf("recovered refusal changed or reread unavailable holder policy: %+v, %v", replay, err)
	}
	if _, err := client.LastStoredMessage(ctx, a.Target); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("refusal binding allowed a later keep: %v", err)
	}
}

func TestExecutorPreemptedActionRetriesOnlyUnderRecordedNonce(t *testing.T) {
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	a := executorAction(t, "executor-preempt-retry", "ses_nonce_holder", "nonce-retry")
	wrong, err := executorEnvelope(a)
	if err != nil {
		t.Fatal(err)
	}
	wrong.Payload = "another message"
	preempted, err := client.PublishStoredAck(ctx, a.Target, wrong, a.MsgID)
	if err != nil {
		t.Fatal(err)
	}
	preempt, err := e.execute(ctx, a)
	if err != nil || preempt.Outcome != "preempt" || len(preempt.Nonce) != 32 {
		t.Fatalf("first preemption = %+v, %v", preempt, err)
	}
	a.NonceSuffix = preempt.Nonce
	a.MsgID = a.MessageID + ":" + preempt.Nonce
	stored, err := e.execute(ctx, a)
	if err != nil || stored.Outcome != "own_copy" || stored.Copy == nil || stored.Copy.Sequence == preempted.Sequence {
		t.Fatalf("nonce retry = %+v, %v", stored, err)
	}
	copy, err := client.LastStoredMessage(ctx, a.Target)
	if err != nil || copy.MsgID != a.MsgID || copy.Headers.Get(native.HeaderPublicationDigest) != a.PublicationDigest {
		t.Fatalf("nonce retry did not use exact recorded id and stamp: %+v, %v", copy, err)
	}
}

func TestExecutorCancellationStopsHeldTurnReadWithoutPayload(t *testing.T) {
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	a := executorAction(t, "executor-cancel-held", "", "held-cancel")
	entered := make(chan struct{})
	e.turns.ReadLease = func(readCtx context.Context, _ string) (*rolelease.Lease, error) {
		close(entered)
		<-readCtx.Done()
		return nil, readCtx.Err()
	}
	attempt, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() {
		_, err := e.execute(attempt, a)
		result <- err
	}()
	testwait.Receive(t, "turn lease reader entered", entered)
	cancel()
	if err := testwait.Receive(t, "cancelled execution returned", result); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled held lease read = %v", err)
	}
	if _, err := client.LastStoredMessage(ctx, a.Target); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("cancelled execution stored a payload: %v", err)
	}
}

func TestExecutorRejectsWorkAboveItsInFlightBound(t *testing.T) {
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	entered := make(chan struct{}, roleExecutorMaxInFlight)
	e.turns.ReadLease = func(readCtx context.Context, _ string) (*rolelease.Lease, error) {
		entered <- struct{}{}
		<-readCtx.Done()
		return nil, readCtx.Err()
	}
	stop, err := startRoleExecutor(ctx, "executor-bound", e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for i := range roleExecutorMaxInFlight {
		a := executorAction(t, fmt.Sprintf("executor-bound-%d", i), "", fmt.Sprintf("bound-%d", i))
		body, err := native.EncodeRoleExecuteRequest(a)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Connection().PublishMsg(&nats.Msg{
			Subject: native.RoleExecuteSubject,
			Reply:   fmt.Sprintf("%s.bound-%d", natsgrant.RoleStorageInbox, i),
			Data:    body,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for range roleExecutorMaxInFlight {
		testwait.Receive(t, "execution occupies its slot", entered)
	}
	overflow := executorAction(t, "executor-overflow", "", "overflow")
	body, err := native.EncodeRoleExecuteRequest(overflow)
	if err != nil {
		t.Fatal(err)
	}
	reply := natsgrant.RoleStorageInbox + ".overflow"
	answers, err := client.Connection().SubscribeSync(reply)
	if err != nil {
		t.Fatal(err)
	}
	defer answers.Unsubscribe()
	if err := client.Connection().PublishMsg(&nats.Msg{Subject: native.RoleExecuteSubject, Reply: reply, Data: body}); err != nil {
		t.Fatal(err)
	}
	answer, err := answers.NextMsgWithContext(ctx)
	if err != nil || string(answer.Data) != "role executor: busy" {
		t.Fatalf("overflow answer = %+v, %v; want busy refusal", answer, err)
	}
	if _, err := client.LastStoredMessage(ctx, overflow.Target); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("overflow execution wrote a payload: %v", err)
	}
}

func TestExecutionPublishUncertaintyTakesPrecedenceOverLaterCASRefusal(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("%w: %w", bus.ErrUnacknowledged, nats.ErrKeyExists)
	for _, kind := range []string{"keep", "forward"} {
		if got := classifyExecutionPublishError(kind, err); got != "uncertain" {
			t.Errorf("%s outcome = %s, want uncertain after lost earlier acknowledgement", kind, got)
		}
	}
}

func TestExecutorEnvelopeRetainsLegacyTopicWithCanonicalActionRole(t *testing.T) {
	a := executorAction(t, "executor-legacy-topic", "", "legacy-topic")
	var item contracts.Envelope
	if err := json.Unmarshal(a.Envelope, &item); err != nil {
		t.Fatal(err)
	}
	item.Topic = "notifications.role.executor-legacy-topic"
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	a.Envelope = body
	got, err := executorEnvelope(a)
	if err != nil || got.Topic != "notifications.role.executor-legacy-topic" {
		t.Fatalf("legacy envelope with canonical action role = %+v, %v", got, err)
	}
}

