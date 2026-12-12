package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// updateTooLargeNotice rewrites tooLargeNoticeFixture from this tree's notice builder.
var updateTooLargeNotice = flag.Bool("update", false,
	"rewrite packages/contracts/fixtures/relay-too-large-notice.json from the notice builder")

// tooLargeNoticeFixture is where the notices the relay builds are recorded for the session's
// side (packages/envoy-client/src/__tests__/relay-too-large-notice.test.ts), which renders each as
// the plugins render a frame.
const tooLargeNoticeFixture = "../../../contracts/fixtures/relay-too-large-notice.json"

// tooLargeNoticeRecord is the fixture: a case for each form of the notice of one fixed message.
type tooLargeNoticeRecord struct {
	Cases []tooLargeNoticeCase `json:"cases"`
}

// tooLargeNoticeCase is one notice the relay sends a session, beside what a reader checks it by,
// each taken from the message it stands for and not from the notice: the session it is sent to,
// the subject the message was stored on, its stream sequence and its size, its event id, topic,
// repo and trace id, and whether the notice is the bare one, which carries none of those four.
type tooLargeNoticeCase struct {
	Name      string `json:"name"`
	Session   string `json:"session"`
	Subject   string `json:"subject"`
	StreamSeq uint64 `json:"stream_seq"`
	Size      int    `json:"size"`
	EventID   string `json:"event_id"`
	Topic     string `json:"topic"`
	Repo      string `json:"repo"`
	TraceID   string `json:"trace_id"`
	Bare      bool   `json:"bare"`
	Notice    string `json:"notice"`
}

// The notice the relay sends a session in place of a frame too large to publish is an envelope of
// the shared schema, so every client build reads it as it reads any message. This row
// records the builder's own notices of one fixed message - a GitHub event stored at a fixed stream
// sequence of a fixed stream, with a fixed trace id, whose body puts its relay frame past the
// production default max payload of 1 MiB - in its full form and its bare one, for the session's
// side to render (relay-too-large-notice.test.ts), and holds each to contracts.Envelope.Validate.
// The fixture keeps the notices alone, never the message, so the message's size costs it nothing.
// The builder reads no clock (tooLargeMessage), so the issue time the relay would stamp is the one
// input the row fixes for it, and nothing else is left to normalize. The fixture must hold this
// tree's notices: `go test -count=1 -run '^TestTheTooLargeNoticeFixtureIsTheBuildersOwn$'
// ./cmd/listener/ -update` rewrites it.
func TestTheTooLargeNoticeFixtureIsTheBuildersOwn(t *testing.T) {
	t.Parallel()
	const (
		session    = "ses_notice_reader"
		subject    = "notifications.github.acme.widgets.pull_request.opened"
		streamID   = "0123456789abcdef0123456789abcdef"
		seq        = 4242
		maxPayload = 1 << 20
	)
	original := contracts.Envelope{
		EventID:        "evt_relay_notice_fixture",
		Source:         "github",
		SourceEventID:  "delivery-relay-notice-fixture",
		Topic:          subject,
		DedupeKey:      "github.delivery-relay-notice-fixture",
		IssuedAt:       relayNoticeTestIssuedAt - 60_000,
		PayloadSummary: "acme/widgets#7 opened: a pull request whose frame is too large to relay",
		Payload:        `{"kind":"pr","action":"opened","repo":"acme/widgets","body":"` + strings.Repeat("b", maxPayload) + `"}`,
		TraceID:        "trace-relay-notice-fixture",
	}
	data := marshalListenerEnvelope(t, original)
	frameSize := int64(len(data) + bus.RelayFrameHeaderBytes(subject))
	if frameSize <= maxPayload {
		t.Fatalf("UNKNOWN: the fixture's message reaches a session in a frame of %d bytes, which the max payload of %d takes: it is no message too large to relay", frameSize, maxPayload)
	}
	message := newTooLargeMessage(bus.SessionMessage{StreamSeq: seq, Subject: subject, Data: data}, streamID, frameSize, maxPayload, relayNoticeTestIssuedAt)
	full, err := message.fullNotice()
	if err != nil {
		t.Fatalf("build the full notice of the fixture's message: %v", err)
	}
	bare, err := message.bareNotice()
	if err != nil {
		t.Fatalf("build the bare notice of the fixture's message: %v", err)
	}
	computed := tooLargeNoticeRecord{}
	for _, form := range []struct {
		name string
		bare bool
		data []byte
	}{{"full", false, full.data}, {"bare", true, bare.data}} {
		notice, payload := decodeNotice(t, form.data)
		if err := notice.Validate(); err != nil {
			t.Errorf("the %s notice is no valid envelope (contracts.Envelope.Validate): %v", form.name, err)
		}
		if notice.Source != "envoy" || payload.Reason != relayTooLargeReason || payload.StreamSeq != seq || payload.Size != len(data) || notice.IssuedAt != relayNoticeTestIssuedAt {
			t.Errorf("the %s notice is %s's at %d saying %+v, want envoy's at %d saying reason %s, sequence %d, %d bytes",
				form.name, notice.Source, notice.IssuedAt, payload, relayNoticeTestIssuedAt, relayTooLargeReason, seq, len(data))
		}
		whole := payload.EventID == original.EventID && payload.Repo == "acme/widgets" && notice.TraceID == original.TraceID
		none := payload.EventID == "" && payload.Repo == "" && notice.TraceID != original.TraceID
		if (form.bare && !none) || (!form.bare && !whole) {
			t.Errorf("the %s notice carries event id %q, repo %q and trace id %q: want the message's own in the full notice and none of them in the bare one",
				form.name, payload.EventID, payload.Repo, notice.TraceID)
		}
		computed.Cases = append(computed.Cases, tooLargeNoticeCase{
			Name: form.name, Session: session, Subject: subject, StreamSeq: seq, Size: len(data),
			EventID: original.EventID, Topic: original.Topic, Repo: "acme/widgets", TraceID: original.TraceID,
			Bare: form.bare, Notice: string(form.data),
		})
	}
	out, err := json.MarshalIndent(computed, "", "  ")
	if err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	out = append(out, '\n')
	if *updateTooLargeNotice {
		if err := os.WriteFile(tooLargeNoticeFixture, out, 0o644); err != nil {
			t.Fatalf("write %s: %v", tooLargeNoticeFixture, err)
		}
		t.Logf("wrote %s: %d notices", tooLargeNoticeFixture, len(computed.Cases))
		return
	}
	recorded, err := os.ReadFile(tooLargeNoticeFixture)
	if err != nil {
		t.Fatalf("read the notice fixture: %v", err)
	}
	if !bytes.Equal(recorded, out) {
		t.Fatalf("%s does not hold this tree's notices (%d bytes recorded, %d built): the builder changed without the fixture; rerun with -update",
			tooLargeNoticeFixture, len(recorded), len(out))
	}
}
