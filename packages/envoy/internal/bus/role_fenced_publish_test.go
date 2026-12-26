package bus

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestRolePayloadContextPreservesFenceAndPublicationEvidence(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Conn.Close()
	ctx := testwait.Context(t)
	fence := KeptTopicPrefix + "fence.context-payload"
	a, err := client.PublishRetained(ctx, fence, []byte(`{"kind":"turn"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	headers := nats.Header{
		native.HeaderNatsExpectedLastSubjectSequenceSubject: {fence},
		native.HeaderNatsExpectedLastSubjectSequence:        {native.FormatSequence(a.Sequence)},
		native.HeaderPublicationDigest:                      {"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		native.HeaderOriginSubject:                          {"envoy.roles.v1.send.dispatch.dispatch"},
	}
	step := WithPublishHeaders(ctx, headers)
	item := contracts.Envelope{
		EventID:   "fenced-event",
		Topic:     contracts.RoleTopicPrefix + "context-payload",
		DedupeKey: "fenced-key",
		Source:    "dispatch",
	}
	stored, err := client.PublishStoredAckKeptFor(step, KeptRoleSubject("context-payload"), item, "fenced-kept-id", Keep{})
	if err != nil {
		t.Fatal(err)
	}
	read, err := client.LastStoredMessage(ctx, KeptRoleSubject("context-payload"))
	if err != nil {
		t.Fatal(err)
	}
	if read.Sequence != stored.Sequence ||
		read.Headers.Get(native.HeaderPublicationDigest) != headers.Get(native.HeaderPublicationDigest) ||
		read.Headers.Get(native.HeaderOriginSubject) != "envoy.roles.v1.send.dispatch.dispatch" {
		t.Fatalf("stored evidence = %+v", read)
	}
	if _, err := client.PublishRetained(ctx, fence, []byte(`{"kind":"fence"}`), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := client.PublishStoredAckKeptFor(step, KeptRoleSubject("context-payload"), item, "stale-id", Keep{}); !IsCASConflict(err) {
		t.Fatalf("stale keep error = %v, want CAS conflict", err)
	}
	if _, err := client.PublishCursorAt(step, KeptRoleCursorSubject("context-payload"), []byte(`{"kept":1}`), 0); err != nil {
		t.Fatalf("bookkeeping inherited role fence: %v", err)
	}
}

func TestStoredForwardCarriesAttemptContextHeaders(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Conn.Close()
	ctx := testwait.Context(t)
	subject := contracts.LegacyAgentSubject("ses_fenced_forward")
	headers := nats.Header{
		native.HeaderOriginSubject:     {"envoy.roles.v1.send.dispatch.dispatch"},
		native.HeaderPublicationDigest: {"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
	}
	item := contracts.Envelope{
		Topic:     subject,
		EventID:   "forward-event",
		DedupeKey: "forward-key",
		Source:    "dispatch",
	}
	forward, err := client.StartRequestStoredWithin(WithPublishHeaders(ctx, headers), subject, item, "exact-recorded-id", Keep{})
	if err != nil {
		t.Fatal(err)
	}
	ack, err := forward.Wait()
	if err != nil {
		t.Fatal(err)
	}
	read, err := client.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatal(err)
	}
	var got contracts.Envelope
	if err := json.Unmarshal(read.Data, &got); err != nil {
		t.Fatal(err)
	}
	if read.Sequence != ack.Sequence ||
		read.MsgID != "exact-recorded-id" ||
		got.EventID != "forward-event" ||
		read.Headers.Get(native.HeaderOriginSubject) != "envoy.roles.v1.send.dispatch.dispatch" {
		t.Fatalf("forward evidence = %+v, item %+v", read, got)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := client.StartRequestStoredWithin(cancelled, subject, item, "must-not-store", Keep{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled forward = %v", err)
	}
}

func TestDirectPublishCarriesContextHeaders(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx := testwait.Context(t)
	subject := contracts.LegacyAgentSubject("ses_context_direct")
	fence := KeptTopicPrefix + "fence.context-direct"
	turn, err := client.PublishRetained(ctx, fence, []byte(`{"kind":"turn"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	step := WithPublishHeaders(ctx, nats.Header{
		native.HeaderNatsExpectedLastSubjectSequenceSubject: {fence},
		native.HeaderNatsExpectedLastSubjectSequence:        {native.FormatSequence(turn.Sequence)},
		native.HeaderOriginSubject:                          {"envoy.roles.v1.send.dispatch.dispatch"},
	})
	item := contracts.Envelope{Topic: subject, EventID: "context-direct", DedupeKey: "context-direct", Source: "dispatch"}
	ack, err := client.PublishAckByKeyWithinKeptFor(step, item, Keep{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sequence != ack.Sequence || got.Headers.Get(native.HeaderOriginSubject) != "envoy.roles.v1.send.dispatch.dispatch" {
		t.Fatalf("direct evidence = %+v", got)
	}
	if _, err := client.PublishRetained(ctx, fence, []byte(`{"kind":"fence"}`), ""); err != nil {
		t.Fatal(err)
	}
	item.EventID, item.DedupeKey = "context-direct-stale", "context-direct-stale"
	if _, err := client.PublishAckByKeyWithinKeptFor(step, item, Keep{}); !IsCASConflict(err) {
		t.Fatalf("stale direct publish = %v, want CAS refusal", err)
	}
}

func TestRetainedPayloadCarriesContextHeaders(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx := testwait.Context(t)
	fence := KeptTopicPrefix + "fence.context-retained"
	turn, err := client.PublishRetained(ctx, fence, []byte(`{"kind":"turn"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	step := WithPublishHeaders(ctx, nats.Header{
		native.HeaderNatsExpectedLastSubjectSequenceSubject: {fence},
		native.HeaderNatsExpectedLastSubjectSequence:        {native.FormatSequence(turn.Sequence)},
		native.HeaderOriginSubject:                          {"envoy.roles.v1.send.dispatch.dispatch"},
		nats.MsgIdHdr:                                       {"context-id"},
	})
	subject := KeptRoleSubject("context-retained")
	ack, err := client.PublishRetained(step, subject, []byte(`{"payload":true}`), "retained-id")
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sequence != ack.Sequence || got.MsgID != "retained-id" ||
		got.Headers.Get(native.HeaderOriginSubject) != "envoy.roles.v1.send.dispatch.dispatch" {
		t.Fatalf("retained evidence = %+v", got)
	}
	if _, err := client.PublishRetained(ctx, fence, []byte(`{"kind":"fence"}`), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := client.PublishRetained(step, subject, []byte(`{"payload":false}`), "stale-retained-id"); !IsCASConflict(err) {
		t.Fatalf("stale retained publish = %v, want CAS refusal", err)
	}
}
