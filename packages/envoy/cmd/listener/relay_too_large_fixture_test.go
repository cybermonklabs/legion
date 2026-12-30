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

var update = flag.Bool("update", false, "write the fixture of the test -run names instead of comparing with it: testdata/send-maybe-stored-answers.json, testdata/stalled-session-read-answer.json or packages/contracts/fixtures/relay-too-large-notice.json, at this tree")

const tooLargeNoticeFixture = "../../../contracts/fixtures/relay-too-large-notice.json"

type tooLargeNoticeRecord struct {
	Cases []tooLargeNoticeCase `json:"cases"`
}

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

func TestTheTooLargeNoticeFixtureIsTheBuildersOwn(t *testing.T) {
	t.Parallel()
	const (
		session    = "ses_notice_reader"
		streamID   = "0123456789abcdef0123456789abcdef"
		seq        = 4242
		maxPayload = 1 << 20
	)
	computed := tooLargeNoticeRecord{}
	for _, large := range []struct {
		prefix, repo string
		original     contracts.Envelope
	}{
		{repo: "acme/widgets", original: contracts.Envelope{
			EventID:        "evt_relay_notice_fixture",
			Source:         "github",
			SourceEventID:  "delivery-relay-notice-fixture",
			Topic:          "notifications.github.acme.widgets.pull_request.opened",
			DedupeKey:      "github.delivery-relay-notice-fixture",
			IssuedAt:       relayNoticeTestIssuedAt - 60_000,
			PayloadSummary: "acme/widgets#7 opened: a pull request whose frame is too large to relay",
			Payload:        `{"kind":"pr","action":"opened","repo":"acme/widgets","body":"` + strings.Repeat("b", maxPayload) + `"}`,
			TraceID:        "trace-relay-notice-fixture",
		}},
		{prefix: "private ", original: contracts.Envelope{
			EventID:        "dispatch-71",
			Source:         "dispatch",
			SourceEventID:  "71",
			Topic:          "private.BB.notifications.dispatch.issue.BB.BB-1.comment.created",
			DedupeKey:      "dispatch-71",
			IssuedAt:       relayNoticeTestIssuedAt - 60_000,
			PayloadSummary: "BB-1: a comment whose frame is too large to relay",
			Payload:        `{"id":71,"issue_key":"BB-1","project":"BB","seq":4,"type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1","body":"` + strings.Repeat("b", maxPayload) + `"}}`,
			TraceID:        "trace-private-notice-fixture",
		}},
	} {
		original, subject := large.original, large.original.Topic
		data := marshalListenerEnvelope(t, original)
		frameSize := int64(len(data) + bus.RelayFrameHeaderBytes(subject))
		if frameSize <= maxPayload {
			t.Fatalf("UNKNOWN: the fixture's message on %s reaches a session in a frame of %d bytes, which the max payload of %d takes: it is no message too large to relay", subject, frameSize, maxPayload)
		}
		message := newTooLargeMessage(bus.SessionMessage{StreamSeq: seq, Subject: subject, Data: data}, streamID, frameSize, maxPayload, relayNoticeTestIssuedAt)
		full, err := message.fullNotice()
		if err != nil {
			t.Fatalf("build the full notice of the fixture's message on %s: %v", subject, err)
		}
		bare, err := message.bareNotice()
		if err != nil {
			t.Fatalf("build the bare notice of the fixture's message on %s: %v", subject, err)
		}
		for _, form := range []struct {
			name string
			bare bool
			data []byte
		}{{large.prefix + "full", false, full.data}, {large.prefix + "bare", true, bare.data}} {
			notice, payload := decodeNotice(t, form.data)
			if err := notice.Validate(); err != nil {
				t.Errorf("the %s notice is no valid envelope (contracts.Envelope.Validate): %v", form.name, err)
			}
			if notice.Source != "envoy" || payload.Reason != relayTooLargeReason || payload.StreamSeq != seq || payload.Size != len(data) || notice.IssuedAt != relayNoticeTestIssuedAt {
				t.Errorf("the %s notice is %s's at %d saying %+v, want envoy's at %d saying reason %s, sequence %d, %d bytes",
					form.name, notice.Source, notice.IssuedAt, payload, relayNoticeTestIssuedAt, relayTooLargeReason, seq, len(data))
			}
			whole := payload.EventID == original.EventID && payload.Repo == large.repo && notice.TraceID == original.TraceID
			none := payload.EventID == "" && payload.Repo == "" && notice.TraceID != original.TraceID
			if (form.bare && !none) || (!form.bare && !whole) {
				t.Errorf("the %s notice carries event id %q, repo %q and trace id %q: want the message's own in the full notice and none of them in the bare one",
					form.name, payload.EventID, payload.Repo, notice.TraceID)
			}
			computed.Cases = append(computed.Cases, tooLargeNoticeCase{
				Name: form.name, Session: session, Subject: subject, StreamSeq: seq, Size: len(data),
				EventID: original.EventID, Topic: original.Topic, Repo: large.repo, TraceID: original.TraceID,
				Bare: form.bare, Notice: string(form.data),
			})
		}
	}
	out, err := json.MarshalIndent(computed, "", "  ")
	if err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	out = append(out, '\n')
	if *update {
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
