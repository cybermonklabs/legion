package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const probeFactsDocument = `{"cases":[
{"name":"lost-read-state-unknown","facts":"recovered-unsettled","notice_id":"role-expired:01a26a0e-7c41-7d2f-9b8e-000000005001:1f7c3b9e05d2a864",
 "role":"legion-infra-infra-12-architect","reason":"lost","read_state":"unknown","key":"infra-12-design-approved",
 "kept_at":"2026-11-30T09:00:00Z","dropped_at":"2026-12-03T09:00:00Z",
 "copy":{"event_id":"evt_probe_1","source":"agent","source_session":"ses_probe_sender","topic":"notifications.agent.role.legion-infra-infra-12-architect",
  "dedupe_key":"publish:infra-12-design-approved","issued_at":1796029200000,"payload_summary":"design-approved on INFRA-12","trace_id":"trace-probe-1"}},
{"name":"lost-redelivered","notice_id":"role-expired:01a26a0e-7c41-7d2f-9b8e-000000005001:1f7c3b9e05d2a864",
 "role":"legion-infra-infra-12-architect","reason":"lost","read_state":"unknown","key":"infra-12-design-approved",
 "kept_at":"2026-11-30T09:00:00Z","dropped_at":"2026-12-03T09:00:00Z",
 "copy":{"event_id":"evt_probe_1","source":"agent","source_session":"ses_probe_sender","topic":"notifications.agent.role.legion-infra-infra-12-architect",
  "dedupe_key":"publish:infra-12-design-approved","issued_at":1796029200000,"payload_summary":"design-approved on INFRA-12","trace_id":"trace-probe-1"}},
{"name":"expired-read-state-empty","notice_id":"role-expired:01a26a0e-7c41-7d2f-9b8e-000000005001:d81a3e5c7f9b0246",
 "role":"legion-infra-infra-12-architect","reason":"expired","read_state":"","key":"infra-12-design-approved",
 "kept_at":"2026-11-30T09:00:00Z","dropped_at":"2026-12-03T09:00:00Z",
 "copy":{"event_id":"evt_probe_1","source":"agent","source_session":"ses_probe_sender","topic":"notifications.agent.role.legion-infra-infra-12-architect",
  "dedupe_key":"publish:infra-12-design-approved","issued_at":1796029200000,"payload_summary":"design-approved on INFRA-12","trace_id":"trace-probe-1"}},
{"name":"lost-unknown-kept","notice_id":"role-expired:01a26a0e-7c41-7d2f-9b8e-000000005002:d81a3e5c7f9b0246",
 "role":"legion-infra-infra-12-architect","reason":"lost","read_state":"unknown","key":"unknown-kept-key",
 "dropped_at":"2026-12-03T09:00:00Z",
 "copy":{"event_id":"evt_probe_2","source":"agent","source_session":"ses_probe_sender","payload_summary":"a message with no proved store"}}
]}`

// The probe stores the production builder's dead letter of each case on the sender's agent
// subject under the case's complete notice id, and its line for each names what the stream holds:
// the subject, that id as the message's Nats-Msg-Id, the stream and the sequence, and the
// envelope's bytes, which are the builder's letter for the case - its event id and its dedupe key
// the complete id, its read state the case's - and which the stream holds at that sequence. A case
// that repeats an earlier complete id stores nothing new: its line names the earlier case's
// sequence and says the stream already held it. Another nonce of the same publication is another
// letter.
func TestTheProbeStoresTheBuildersLetterUnderItsCompleteID(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	ctx := testwait.Context(t)
	owner, err := bus.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the probe's client: %v", err)
	}
	t.Cleanup(client.Close)

	cases, err := readFacts(strings.NewReader(probeFactsDocument))
	if err != nil {
		t.Fatalf("read the facts: %v", err)
	}
	var out bytes.Buffer
	if err := store(ctx, client, cases, &out); err != nil {
		t.Fatalf("store the cases: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != len(cases) {
		t.Fatalf("the probe printed %d lines, want one for each of the %d cases:\n%s", len(lines), len(cases), out.String())
	}
	results := make([]probeResult, len(lines))
	for i, line := range lines {
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&results[i]); err != nil {
			t.Fatalf("line %d does not decode: %v\n%s", i+1, err, line)
		}
	}
	subject := contracts.LegacyAgentSubject("ses_probe_sender")
	for i, result := range results {
		c := cases[i]
		if result.Name != c.Name || result.Facts != c.Facts || result.Subject != subject || result.NatsMsgID != c.NoticeID ||
			result.Stream != bus.Stream || result.Sequence == 0 {
			t.Fatalf("%s's line is %+v, want the case's name and facts, subject %s, message id %s, stream %s and its sequence", c.Name, result, subject, c.NoticeID, bus.Stream)
		}
		var letter contracts.Envelope
		if err := json.Unmarshal([]byte(result.Envelope), &letter); err != nil {
			t.Fatalf("%s's envelope does not decode: %v", c.Name, err)
		}
		built, err := rolenotice.ServiceDeadLetter(c.notice(), c.NoticeID)
		if err != nil {
			t.Fatal(err)
		}
		if c.Name == "lost-redelivered" {
			built, err = rolenotice.ServiceDeadLetter(cases[0].notice(), cases[0].NoticeID)
			if err != nil {
				t.Fatal(err)
			}
		}
		want, err := json.Marshal(built)
		if err != nil {
			t.Fatal(err)
		}
		if result.Envelope != string(want) {
			t.Fatalf("%s's stored envelope is\n%s\nwant the builder's letter\n%s", c.Name, result.Envelope, want)
		}
		if letter.EventID != c.NoticeID || letter.DedupeKey != c.NoticeID || letter.ReadState == nil || *letter.ReadState != *c.ReadState {
			t.Fatalf("%s's letter carries event id %q, dedupe key %q and read state %v, want the complete id %q twice and read state %q",
				c.Name, letter.EventID, letter.DedupeKey, letter.ReadState, c.NoticeID, *c.ReadState)
		}
		held, err := owner.NextStoredMessage(ctx, subject, result.Sequence)
		if err != nil || held.Sequence != result.Sequence || held.MsgID != c.NoticeID || string(held.Data) != result.Envelope {
			t.Fatalf("%s: the stream holds %d under %q (%v), want the line's envelope at %d under %q", c.Name, held.Sequence, held.MsgID, err, result.Sequence, c.NoticeID)
		}
	}
	if !results[1].Duplicate || results[1].Sequence != results[0].Sequence {
		t.Fatalf("the repeated complete id is stored at %d, duplicate %t; want the first case's %d, which the stream already held", results[1].Sequence, results[1].Duplicate, results[0].Sequence)
	}
	if results[0].Duplicate || results[2].Duplicate || results[2].Sequence == results[0].Sequence {
		t.Fatalf("the first id is stored at %d (duplicate %t) and another nonce of its publication at %d (duplicate %t), want two letters", results[0].Sequence, results[0].Duplicate, results[2].Sequence, results[2].Duplicate)
	}
	for _, missingKept := range []bool{false, true} {
		invalid := cases[0]
		invalid.Name, invalid.NoticeID = "invalid-time", "role-expired:invalid:time"
		if missingKept {
			invalid.KeptAt = new(time.Time{})
		} else {
			invalid.DroppedAt = time.Time{}
		}
		before, err := owner.JS().StreamInfo(bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := store(ctx, client, []probeCase{invalid}, &out); err == nil || out.Len() != 0 {
			t.Errorf("invalid time stored a notice: %v, output %q", err, out.String())
		}
		after, err := owner.JS().StreamInfo(bus.Stream)
		if err != nil || after.State.Msgs != before.State.Msgs || after.State.LastSeq != before.State.LastSeq {
			t.Errorf("invalid time changed the stream: %+v, %v; want %d messages through %d", after, err, before.State.Msgs, before.State.LastSeq)
		}
	}
}

// The probe refuses a document that does not hold every fact a letter needs, whole, before it
// stores anything: a key it does not read, no case, a case with no name or named twice, a case
// missing its notice id, its key, its drop time or its copy's sender, and any input after the document.
func TestTheProbeRefusesIncompleteFacts(t *testing.T) {
	t.Parallel()
	const whole = `"notice_id":"role-expired:p:n","role":"r","reason":"lost","key":"k","kept_at":"2026-11-30T09:00:00Z","dropped_at":"2026-12-03T09:00:00Z","copy":{"event_id":"e","source":"agent","source_session":"s"}`
	for _, tc := range []struct{ name, document string }{
		{"a key the probe does not read", `{"cases":[{"name":"a",` + whole + `,"nonce":"n"}]}`},
		{"no case", `{"cases":[]}`},
		{"a case with no name", `{"cases":[{` + whole + `}]}`},
		{"a case named twice", `{"cases":[{"name":"a",` + whole + `},{"name":"a",` + whole + `}]}`},
		{"a case with no notice id", `{"cases":[{"name":"a",` + strings.Replace(whole, `"notice_id":"role-expired:p:n",`, "", 1) + `}]}`},
		{"a case with no key", `{"cases":[{"name":"a",` + strings.Replace(whole, `"key":"k",`, "", 1) + `}]}`},
		{"a case with no drop time", `{"cases":[{"name":"a",` + strings.Replace(whole, `"dropped_at":"2026-12-03T09:00:00Z",`, "", 1) + `}]}`},
		{"a copy with no sender", `{"cases":[{"name":"a",` + strings.Replace(whole, `,"source_session":"s"`, "", 1) + `}]}`},
		{"two documents", `{"cases":[{"name":"a",` + whole + `}]}{}`},
		{"a stray closing bracket after the document", `{"cases":[{"name":"a",` + whole + `}]}]`},
		{"a stray closing brace after the document", `{"cases":[{"name":"a",` + whole + `}]}}`},
	} {
		if cases, err := readFacts(strings.NewReader(tc.document)); err == nil {
			t.Errorf("%s: read %d cases, want the document refused", tc.name, len(cases))
		}
	}
	if cases, err := readFacts(strings.NewReader(`{"cases":[{"name":"a",` + whole + `}]}`)); err != nil || len(cases) != 1 || cases[0].ReadState != nil {
		t.Fatalf("the whole document reads as %+v, %v; want its one case, with no read state", cases, err)
	}
}

func TestTheProbeAcceptsUnknownKeptTimeOnlyForLost(t *testing.T) {
	t.Parallel()
	const fields = `"name":"unknown-kept","notice_id":"role-expired:p:n","role":"r","key":"k","dropped_at":"2026-12-03T09:00:00Z","copy":{"event_id":"e","source":"agent","source_session":"s"}`
	for _, reason := range []string{"lost", "expired", "recipient_refused", "delivery_mode", "key_conflict", "later"} {
		for _, kept := range []string{"", `,"kept_at":null`, `,"kept_at":"0001-01-01T00:00:00Z"`} {
			document := `{"cases":[{` + fields + `,"reason":"` + reason + `"` + kept + `}]}`
			cases, err := readFacts(strings.NewReader(document))
			want := reason == "lost" && !strings.Contains(kept, "0001")
			if (err == nil) != want {
				t.Errorf("reason=%s kept=%q reads %d cases, %v; accepted=%t, want %t", reason, kept, len(cases), err, err == nil, want)
			}
		}
	}
}
