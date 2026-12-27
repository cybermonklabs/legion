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
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

func TestExecutorDecidesNothingFromEvidenceThatEndsBeforeItsTurn(t *testing.T) {
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	a := executorAction(t, "executor-read-behind", "", "read-behind")
	item, err := executorEnvelope(a)
	if err != nil {
		t.Fatal(err)
	}
	streamID, last, err := client.StreamIDAndLastSequence(ctx)
	if err != nil {
		t.Fatal(err)
	}
	copied := rolelease.StreamPosition{StreamID: streamID, Sequence: last + 2}
	for _, turn := range []rolelease.StreamPosition{
		copied,
		{StreamID: strings.Repeat("e", 32), Sequence: 1},
	} {
		window, cancel := context.WithTimeout(ctx, 5*roleExecutorEvidenceRetry)
		_, decision, err := e.decide(window, a, item, executorRecord(a), turn)
		cancel()
		if err == nil || decision.Step != "" {
			t.Fatalf("a decision for a turn at %+v over a stream that ends at %d of %s = %q, %v; want none", turn, last, streamID, decision.Step, err)
		}
	}
	type decided struct {
		decision rolelease.ActDecision
		err      error
	}
	later := make(chan decided, 1)
	go func() {
		_, decision, err := e.decide(ctx, a, item, executorRecord(a), copied)
		later <- decided{decision, err}
	}()
	if result, err := e.execute(ctx, a); err != nil || result.Copy == nil || result.Copy.Sequence != copied.Sequence {
		t.Fatalf("the earlier execution = %+v, %v; want its copy at %d", result, err, copied.Sequence)
	}
	if got := testwait.Receive(t, "the decision once its evidence reaches the turn", later); got.err != nil || got.decision.Step != rolelease.ActOwnCopy || got.decision.Copy.Sequence != copied.Sequence {
		t.Fatalf("the decision once its evidence reaches the turn = %+v, %v; want the earlier execution's copy at %d", got.decision, got.err, copied.Sequence)
	}
}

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
	if err != nil || binding.Kind != rolelease.BindingRefused || binding.Answer.Reason != rolelease.ReasonSessionStopped || binding.Answer.Holder != nil {
		t.Fatalf("initial refusal binding = %s, %v; want it refused as session_stopped with no holder", first.Binding, err)
	}
	e.cfg.executorHolder = nil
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
	e.turns.ReadLease = func(readCtx context.Context, _ string) (rolelease.LeaseRead, error) {
		close(entered)
		<-readCtx.Done()
		return rolelease.LeaseRead{}, readCtx.Err()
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
	e.turns.ReadLease = func(readCtx context.Context, _ string) (rolelease.LeaseRead, error) {
		entered <- struct{}{}
		<-readCtx.Done()
		return rolelease.LeaseRead{}, readCtx.Err()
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
	for _, kind := range []string{"keep", "forward"} {
		connection := &bus.MessageTooLargeError{Size: 2, MaxPayload: 1}
		connectionInProcess := "not_sent"
		stream := error(&nats.APIError{Code: 400, ErrorCode: 10054, Description: "message size exceeds maximum allowed"})
		if kind == "forward" {
			connectionInProcess = "uncertain"
			stream = fmt.Errorf("%w: %w", bus.ErrForwardNotStored, stream)
		}
		for _, refusal := range []error{connection, stream} {
			if !executionTooLarge(refusal) {
				t.Errorf("%s refused by %v is not too large, want a size refusal alone to be definite", kind, refusal)
			}
		}
		for _, row := range []struct {
			name, want string
			err        error
		}{
			{"turn conflict after a lost acknowledgement", "uncertain", fmt.Errorf("%w: %w", bus.ErrUnacknowledged, nats.ErrKeyExists)},
			{"connection size refusal after a lost acknowledgement", "uncertain", fmt.Errorf("%w: %w", bus.ErrUnacknowledged, connection)},
			{"stream size refusal after a lost acknowledgement", "uncertain", fmt.Errorf("%w: %w", bus.ErrUnacknowledged, stream)},
			{"connection size refusal after a publish in process", connectionInProcess, fmt.Errorf("%w: %w", errEarlierAttemptInProcess, connection)},
			{"stream size refusal after a publish in process", "not_sent", fmt.Errorf("%w: %w", errEarlierAttemptInProcess, stream)},
		} {
			if got := classifyExecutionPublishError(kind, row.err); got != row.want {
				t.Errorf("%s outcome of a %s = %s, want %s", kind, row.name, got, row.want)
			}
			if executionTooLarge(row.err) {
				t.Errorf("%s is too large on a %s, want no definite size refusal while a copy may be stored", kind, row.name)
			}
		}
	}
}

func TestExecutorBindsNoTooLargeWhereAnEarlierPublishMayBeStored(t *testing.T) {
	t.Parallel()
	refusal := &bus.MessageTooLargeError{Size: 2, MaxPayload: 1}
	for _, row := range []struct {
		name, want string
		answers    []error
	}{
		{"lost acknowledgement", "uncertain", []error{fmt.Errorf("%w: %w", bus.ErrUnacknowledged, refusal)}},
		{"publish in process", "not_sent", []error{bus.ErrDuplicateInProcess, refusal}},
	} {
		t.Run(row.name, func(t *testing.T) {
			e, client := executorRig(t)
			ctx := testwait.Context(t)
			a := executorAction(t, "executor-size-uncertain", "", "size-uncertain")
			publishes := 0
			e.cfg.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
				err := row.answers[min(publishes, len(row.answers)-1)]
				publishes++
				return bus.StoredAck{}, err
			}
			result, err := e.execute(ctx, a)
			if err != nil || result.Outcome != row.want || len(result.Binding) != 0 || publishes != len(row.answers) {
				t.Fatalf("execution after %d publishes = %q with binding %s, %v; want %s and no binding after %d", publishes, result.Outcome, result.Binding, err, row.want, len(row.answers))
			}
			if stored, err := client.LastStoredMessage(ctx, roleturn.BindingSubject(a.PublicationDigest)); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("execution whose copy may be stored bound %s: %v", stored.Data, err)
			}
		})
	}
}

func TestExecutorDecidesRequiredHolderBeforeTooLarge(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		holder    roles.Resolution
		want      rolelease.RefusalReason
		publishes int
	}{
		{"live holder", roles.Resolution{State: roles.Live, Holder: "ses_size_live"}, rolelease.ReasonTooLarge, 1},
		{"no holder", roles.Resolution{State: roles.Unclaimed}, rolelease.ReasonSessionStopped, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			e, client := executorRig(t)
			ctx := testwait.Context(t)
			a := executorAction(t, "executor-size-holder", "", "size-holder")
			a.DeliveryMode = "connected_only"
			e.cfg.executorHolder = func(context.Context, string) (roles.Resolution, error) { return row.holder, nil }
			publishes := 0
			e.cfg.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
				publishes++
				return bus.StoredAck{}, &bus.MessageTooLargeError{Size: 2, MaxPayload: 1}
			}
			result, err := e.execute(ctx, a)
			if err != nil || result.Outcome != "binding" || publishes != row.publishes {
				t.Fatalf("execution = %q after %d publishes, %v; want a binding after %d", result.Outcome, publishes, err, row.publishes)
			}
			binding, err := rolelease.DecodeFenceBinding(result.Binding)
			if err != nil || binding.Kind != rolelease.BindingRefused || binding.Answer.Reason != row.want {
				t.Fatalf("binding = %s, %v; want it refused as %s", result.Binding, err, row.want)
			}
			if stored, err := client.LastStoredMessage(ctx, roleturn.BindingSubject(a.PublicationDigest)); err != nil || string(stored.Data) != string(result.Binding) {
				t.Fatalf("stored binding = %s, %v; want the answered %s", stored.Data, err, result.Binding)
			}
		})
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
