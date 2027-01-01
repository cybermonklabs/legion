package contracts

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func validSignalQualityEnvelope() Envelope {
	return Envelope{
		EventID:        "evt-1",
		Source:         "agent",
		SourceEventID:  "source-1",
		SourceSession:  "session-1",
		Topic:          "notifications.agent.session-1",
		DedupeKey:      "agent.session-1.source-1",
		IssuedAt:       1_725_686_400_000,
		PayloadSummary: "example update",
		TraceID:        "trace-1",
		Sender: &EnvelopeSender{
			SessionID: "session-1",
			Machine:   "example-host",
			Cwd:       "/workspace",
			Title:     "Controller",
			Roles:     []string{"legion-controller", "operations"},
		},
		InReplyTo:    "evt-0",
		Supersedes:   "evt-old",
		Urgency:      "blocking",
		ExpectsReply: "required",
	}
}

func TestEnvelopeSignalQualityFieldsRoundTrip(t *testing.T) {
	t.Parallel()
	want := validSignalQualityEnvelope()

	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	t.Logf("round-trip JSON: %s", encoded)

	var got Envelope
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("signal-quality fields did not round trip: got %#v, want %#v", got, want)
	}
}

func TestEnvelopeValidateRejectsInvalidSignalQualityFields(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(*Envelope)
		want   string
	}{
		{
			name: "unrecognized urgency",
			mutate: func(envelope *Envelope) {
				envelope.Urgency = "urgent"
			},
			want: "urgency must be one of: low, med, high, blocking",
		},
		{
			name: "unrecognized expects reply",
			mutate: func(envelope *Envelope) {
				envelope.ExpectsReply = "later"
			},
			want: "expects_reply must be one of: false, optional, required",
		},
		{
			name: "empty sender session ID",
			mutate: func(envelope *Envelope) {
				envelope.Sender.SessionID = ""
			},
			want: "sender.session_id is required",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			envelope := validSignalQualityEnvelope()
			if test.mutate != nil {
				test.mutate(&envelope)
			}
			err := envelope.Validate()
			if err == nil || err.Error() != test.want {
				t.Errorf("Validate() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestEnvelopeMarshalsNoReplyAsTheJSONLiteralFalse(t *testing.T) {
	t.Parallel()
	envelope := validSignalQualityEnvelope()
	envelope.ExpectsReply = ExpectsReplyNone
	if err := envelope.Validate(); err != nil {
		t.Fatalf("Validate() error = %v, want nil", err)
	}

	encoded, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("decode envelope JSON: %v", err)
	}
	if got := string(fields["expects_reply"]); got != "false" {
		t.Errorf("expects_reply = %s, want false; envelope JSON: %s", got, encoded)
	}
}

func TestEnvelopeMarshalRefusesAnUnknownExpectsReply(t *testing.T) {
	t.Parallel()
	envelope := validSignalQualityEnvelope()
	envelope.ExpectsReply = "later"

	encoded, err := json.Marshal(envelope)
	if err == nil {
		t.Fatalf("marshal envelope = %s, want a refusal", encoded)
	}
	if !strings.Contains(err.Error(), "false, optional, required") {
		t.Errorf("refusal = %q, want it to name false, optional, required", err)
	}
}

func TestEnvelopeValidateAcceptsOmittedOptionalStringFields(t *testing.T) {
	t.Parallel()
	want := validSignalQualityEnvelope()
	want.InReplyTo = ""
	want.Supersedes = ""

	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	var got Envelope
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if err := got.Validate(); err != nil {
		t.Errorf("Validate() error = %v, want nil", err)
	}
}

func TestEnvelopeSignalQualityFieldsOmitEmpty(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(Envelope{})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("decode envelope JSON: %v", err)
	}
	for _, key := range []string{"sender", "in_reply_to", "supersedes", "urgency", "expects_reply"} {
		if _, found := fields[key]; found {
			t.Errorf("empty envelope contains %q", key)
		}
	}
}

func TestValidateWireRejectsEmptyOptionalEnvelopeStrings(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		raw  string
	}{
		{name: "in reply to", raw: `{"in_reply_to":""}`},
		{name: "supersedes", raw: `{"supersedes":""}`},
		{name: "urgency", raw: `{"urgency":""}`},
		{name: "expects reply", raw: `{"expects_reply":""}`},
		{name: "sender session ID", raw: `{"sender":{"session_id":""}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := ValidateWire([]byte(test.raw)); err == nil {
				t.Fatalf("ValidateWire(%s) succeeded, want empty string rejected", test.raw)
			}
		})
	}
	for _, raw := range []string{`{}`, `{"sender":{}}`} {
		if err := ValidateWire([]byte(raw)); err != nil {
			t.Errorf("ValidateWire(%s) error = %v, want nil for absent optional fields", raw, err)
		}
	}
}

func TestASanitizedSegmentIsATokenASubjectHolds(t *testing.T) {
	t.Parallel()
	check := func(character string) {
		value, want := "a"+character+"b", "a_b"
		if native.ValidSubjectToken(character) {
			want = value
		}
		if got := SanitizeSubjectSegment(value); got != want || !native.ValidSubjectToken(got) {
			t.Errorf("SanitizeSubjectSegment(%+q) = %+q, want %+q, a token that ValidSubjectToken takes", value, got, want)
		}
	}
	for character := rune(0); character <= unicode.MaxRune; character++ {
		if utf8.ValidRune(character) {
			check(string(character))
		}
	}
	for _, broken := range []string{"\xff", "\xc3", "\xe2\x80", "\xed\xa0\x80", "\xf4\x90\x80\x80"} {
		check(broken)
	}
	for _, tc := range []struct{ value, want string }{
		{"", ""},
		{"feat/foo", "feat/foo"},
		{"\ufffd𝔸é", "\ufffd𝔸é"},
		{"\x00\x1f\x7f", "___"},
		{"\u0085\u00a0\u2028\u3000", "____"},
		{"nightly\u00a0build\xff.yml", "nightly_build__yml"},
	} {
		if got := SanitizeSubjectSegment(tc.value); got != tc.want {
			t.Errorf("SanitizeSubjectSegment(%+q) = %+q, want %+q", tc.value, got, tc.want)
		}
	}
}
