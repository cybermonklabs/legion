package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

func TestExecutorRecordsTooLargePastStreamMessageLimit(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"forward", "keep"} {
		t.Run(kind, func(t *testing.T) {
			e, client := executorRigAtThreeDigitSequences(t)
			info, err := client.JS().StreamInfo(bus.Stream, testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			config := info.Config
			limitMessages := func(size int32) {
				limited := config
				limited.MaxMsgSize = size
				testnats.UpdateStream(t, client.JS(), limited)
			}

			full := executeFittingCopy(t, e, client, executorSizeAction(t, kind, "1", "p"))
			limitMessages(int32(full))
			if got := executeFittingCopy(t, e, client, executorSizeAction(t, kind, "2", "p")); got != full {
				t.Fatalf("the copy stored at the limit has %d bytes, want %d", got, full)
			}

			limitMessages(int32(full - 1))
			control := executorSizeAction(t, kind, "3", "p")
			originHeader := len(native.HeaderOriginSubject) + len(": ") + len(control.OriginSubject) + len("\r\n")
			if got := storeCopyWithoutOrigin(t, e, client, control); got != full-originHeader {
				t.Fatalf("the control without its origin header has %d bytes, want %d less than the full copy's %d", got, originHeader, full)
			}
			refused := executorSizeAction(t, kind, "4", "p")
			result, err := e.execute(testwait.Context(t), refused)
			first := requireTooLargeBinding(t, client, refused, result, err)

			limitMessages(config.MaxMsgSize)
			if got := executeFittingCopy(t, e, client, executorSizeAction(t, kind, "5", "p")); got != full {
				t.Fatalf("the copy stored after the limit rose has %d bytes, want %d", got, full)
			}
			result, err = e.execute(testwait.Context(t), refused)
			requireSameBinding(t, first, requireTooLargeBinding(t, client, refused, result, err))
		})
	}
}

func TestExecutorRecordsTooLargePastConnectionPayloadLimit(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"forward", "keep"} {
		t.Run(kind, func(t *testing.T) {
			e, client := executorRigAtThreeDigitSequences(t)
			conn := e.cfg.client.Connection()
			limit := int(conn.MaxPayload())
			small := executeFittingCopy(t, e, client, executorSizeAction(t, kind, "1", "p"))
			fitting := strings.Repeat("p", 1+limit-small)
			if got := executeFittingCopy(t, e, client, executorSizeAction(t, kind, "2", fitting)); got != limit {
				t.Fatalf("the copy stored at the limit has %d bytes, want %d", got, limit)
			}

			refused := executorSizeAction(t, kind, "3", fitting+"p")
			before := conn.Stats().OutBytes
			result, err := e.execute(testwait.Context(t), refused)
			if sent := conn.Stats().OutBytes - before; sent >= uint64(len(refused.Envelope)) {
				t.Fatalf("execution past the connection's limit sent %d bytes, enough for its %d-byte envelope", sent, len(refused.Envelope))
			}
			first := requireTooLargeBinding(t, client, refused, result, err)
			result, err = e.execute(testwait.Context(t), refused)
			requireSameBinding(t, first, requireTooLargeBinding(t, client, refused, result, err))
		})
	}
}

func executorRigAtThreeDigitSequences(t *testing.T) (roleExecutor, *bus.Client) {
	t.Helper()
	e, client := executorRig(t)
	ctx := testwait.Context(t)
	for {
		ack, err := client.JS().Publish("notifications.team.executor-size", nil, nats.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		if ack.Sequence >= 99 {
			return e, client
		}
	}
}

func executorSizeAction(t *testing.T, kind, n, payload string) native.RoleExecuteRequest {
	t.Helper()
	holder := ""
	if kind == "forward" {
		holder = "ses_size_" + n
	}
	a := executorAction(t, "executor-size-"+n, holder, "size-"+n)
	var item contracts.Envelope
	if err := json.Unmarshal(a.Envelope, &item); err != nil {
		t.Fatal(err)
	}
	item.Payload = payload
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	a.Envelope = body
	return a
}

func executeFittingCopy(t *testing.T, e roleExecutor, client *bus.Client, a native.RoleExecuteRequest) int {
	t.Helper()
	ctx := testwait.Context(t)
	result, err := e.execute(ctx, a)
	if err != nil || result.Outcome != "own_copy" || result.Copy == nil {
		t.Fatalf("fitting execution = %q with copy %+v, %v; want its own copy", result.Outcome, result.Copy, err)
	}
	stored, err := client.LastStoredMessage(ctx, a.Target)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Sequence != result.Copy.Sequence || stored.MsgID != a.MsgID ||
		stored.Headers.Get(native.HeaderOriginSubject) != a.OriginSubject ||
		stored.Headers.Get(native.HeaderPublicationDigest) != a.PublicationDigest ||
		stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != roleturn.FenceSubject(a.Role) ||
		stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequence) == "" {
		t.Fatalf("fitting execution stored sequence %d without its required headers: %v", stored.Sequence, stored.Headers)
	}
	return bus.MessageBytes(&nats.Msg{Header: stored.Headers, Data: stored.Data})
}

func storeCopyWithoutOrigin(t *testing.T, e roleExecutor, client *bus.Client, a native.RoleExecuteRequest) int {
	t.Helper()
	ctx := testwait.Context(t)
	item, err := executorEnvelope(a)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := e.turns.Acquire(ctx, a.Role)
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Release(ctx)
	headers := turn.Headers(native.Headers{{Name: native.HeaderPublicationDigest, Value: a.PublicationDigest}})
	ack, err := e.cfg.client.PublishStoredAck(bus.WithPublishHeaders(ctx, nats.Header(headers.Map())), a.Target, item, a.MsgID)
	if err != nil {
		t.Fatalf("store the control without its origin header: %v", err)
	}
	stored, err := client.LastStoredMessage(ctx, a.Target)
	if err != nil || stored.Sequence != ack.Sequence {
		t.Fatalf("control stored at %d, read back at %d: %v", ack.Sequence, stored.Sequence, err)
	}
	return bus.MessageBytes(&nats.Msg{Header: stored.Headers, Data: stored.Data})
}

func requireTooLargeBinding(t *testing.T, client *bus.Client, a native.RoleExecuteRequest, result native.RoleCompletionRequest, err error) bus.StoredMessage {
	t.Helper()
	ctx := testwait.Context(t)
	if err != nil {
		t.Fatalf("execution past the limit: %v", err)
	}
	if stored, err := client.LastStoredMessage(ctx, a.Target); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("execution past the limit left sequence %d on its target: %v", stored.Sequence, err)
	}
	if result.Outcome != "binding" || result.Copy != nil {
		t.Fatalf("execution past the limit = %q with copy %+v, want a binding that refuses it as too_large", result.Outcome, result.Copy)
	}
	binding, err := rolelease.DecodeFenceBinding(result.Binding)
	if err != nil {
		t.Fatalf("decode the binding %s: %v", result.Binding, err)
	}
	if binding.Digest != a.PublicationDigest || binding.Kind != rolelease.BindingRefused ||
		binding.Answer.Outcome != rolelease.OutcomeRefused || string(binding.Answer.Reason) != "too_large" {
		t.Fatalf("binding = %s, want digest %s refused as too_large", result.Binding, a.PublicationDigest)
	}
	stored, err := client.LastStoredMessage(ctx, roleturn.BindingSubject(a.PublicationDigest))
	if err != nil || !bytes.Equal(stored.Data, result.Binding) {
		t.Fatalf("stored binding = %s, %v; want the answered %s", stored.Data, err, result.Binding)
	}
	return stored
}

func requireSameBinding(t *testing.T, first, again bus.StoredMessage) {
	t.Helper()
	if again.Sequence != first.Sequence || !bytes.Equal(again.Data, first.Data) {
		t.Fatalf("repeated execution answered binding %d %s, want the first binding %d %s", again.Sequence, again.Data, first.Sequence, first.Data)
	}
}
