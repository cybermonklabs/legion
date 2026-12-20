package intake

//ci:reads packages/contracts/fixtures/role-notices/daemon.json TestDecodeMessageReadsAnEnvelopeThatCarriesTheRoleFieldAsWithoutIt decodes the notices internal/bus's TestWriteTheKeptDaemonNoticeFixture writes (keptNoticeCases, os.ReadFile, ../../../contracts/fixtures/role-notices)

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// decodeMessage reads the envelope of every durable frame the daemon consumes with encoding/json
// into envoyEnvelope, which names no `role`, `holder_epoch` or `holder_generation` member, so the
// `role` field an envelope may carry (the role a message Dispatch's API sent for a route to a role
// was sent for) and the holder epoch a role frame carries - `holder_epoch` alone, or beside the
// `holder_generation` a role lease's writer adds (the pair) - are ignored: each subject's envelope
// decodes to the same message, fact and id with each of them as without them. decodeMessage
// orders no epochs.
//
// A notice Envoy stores for a daemon is no Envoy envelope: its body is the listener's report itself
// (listenerwire.RoleLaneException), and its id is its Nats-Msg-Id header (decodeDelivery). Each
// notice of the producer-written fixture decodes to a KeptNotice under that complete id, whole, the
// recovered notices among them, with its body as the producer wrote it: the original message's
// dedupe key, which is not the notice's id; the read state absent or present as written, the empty
// string a present value; and the original payload whole, with no read state inside it. A body
// that carries the holder epoch, alone or beside its generation, decodes to the same message.
func TestDecodeMessageReadsAnEnvelopeThatCarriesTheRoleFieldAsWithoutIt(t *testing.T) {
	t.Parallel()
	at := strconv.FormatInt(time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC).UnixMilli(), 10)
	for _, tc := range []struct {
		name, subject string
		data          []byte
	}{
		{"a Dispatch issue event", "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t)},
		{"a GitHub pull request event", "notifications.github.sjawhar.legion.pr.42", capturedGitHubEnvelope(t, "pr-opened.json")},
		{"the listener's wake report", legionWakeSubject, envelopeJSON(t, "wake-1", "envoy", `{"kind":"role_message","role":"legion-capture-capture-208-implementer","at":`+at+`}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := decodeMessage(tc.subject, "CAPTURE", capturedRepositories, nil, tc.data, nil)
			if err != nil {
				t.Fatalf("decode the envelope without the field: %v", err)
			}
			if want.Fact == nil {
				t.Fatal("the envelope without the field decodes to no fact, so the row would compare nothing")
			}
			withEpoch := withEnvelopeMember(t, tc.data, "holder_epoch", `1794992400000000`)
			for field, data := range map[string][]byte{
				"role":                            withRoleField(t, tc.data),
				"the holder epoch alone":          withEpoch,
				"the holder epoch and generation": withEnvelopeMember(t, withEpoch, "holder_generation", `3`),
			} {
				got, err := decodeMessage(tc.subject, "CAPTURE", capturedRepositories, nil, data, nil)
				if err != nil {
					t.Fatalf("decode the envelope with %s: %v, want it decoded as without it", field, err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("the envelope with %s decodes to %#v, want %#v, as without it", field, got, want)
				}
			}
		})
	}
	for _, c := range keptNoticeCases(t) {
		t.Run("the stored notice "+c.Name, func(t *testing.T) {
			project := keptNoticeProject(t, c)
			decode := func(body []byte) decodedMessage {
				t.Helper()
				delivery := newDelivery(t, keptConsumerName(project), c.Subject, body, 1, time.Now())
				delivery.headers = nats.Header{jetstream.MsgIDHeader: []string{c.NatsMsgID}}
				decoded, err := decodeDelivery(delivery, project, nil, nil, nil)
				if err != nil {
					t.Fatalf("decode the stored notice: %v", err)
				}
				return decoded
			}
			want := decode([]byte(c.Body))
			notice, ok := want.Fact.(KeptNotice)
			if !ok || want.Source != KeptNoticeSource || want.EventID != c.NatsMsgID || notice.ID != c.NatsMsgID {
				t.Fatalf("the stored notice decodes to %#v, want a KeptNotice under its complete id %s, from source %s", want, c.NatsMsgID, KeptNoticeSource)
			}
			var written struct {
				DedupeKey string           `json:"dedupe_key"`
				Payload   string           `json:"payload"`
				ReadState *json.RawMessage `json:"read_state"`
			}
			if err := json.Unmarshal([]byte(c.Body), &written); err != nil {
				t.Fatalf("read the body the producer wrote: %v", err)
			}
			if notice.Exception.DedupeKey != written.DedupeKey || written.DedupeKey == c.NatsMsgID {
				t.Fatalf("the notice's dedupe key is %q, want the original message's, %q, which is not the notice's id", notice.Exception.DedupeKey, written.DedupeKey)
			}
			if notice.Exception.Payload != written.Payload {
				t.Fatalf("the notice's payload is %q, want the original message's whole, %q", notice.Exception.Payload, written.Payload)
			}
			switch state := notice.Exception.ReadState; {
			case written.ReadState == nil && state != nil:
				t.Fatalf("the notice reads the read state %q, which the producer did not write", *state)
			case written.ReadState != nil:
				var value string
				if err := json.Unmarshal(*written.ReadState, &value); err != nil {
					t.Fatalf("read the read state the producer wrote: %v", err)
				}
				if state == nil || *state != value {
					t.Fatalf("the notice reads the read state %v, want %q as the producer wrote it", state, value)
				}
			}
			if c.Facts != "" && (notice.Exception.ReadState == nil || *notice.Exception.ReadState != "unknown") {
				t.Fatalf("the recovered notice (%s) reads the read state %v, want unknown", c.Facts, notice.Exception.ReadState)
			}
			var original map[string]json.RawMessage
			if err := json.Unmarshal([]byte(notice.Exception.Payload), &original); err != nil {
				t.Fatalf("read the original payload: %v", err)
			}
			if _, inside := original["read_state"]; inside {
				t.Fatalf("the original payload %s holds a read state, which sits beside the reason", notice.Exception.Payload)
			}
			withEpoch := withEnvelopeMember(t, []byte(c.Body), "holder_epoch", `1794992400000000`)
			for field, body := range map[string][]byte{
				"the holder epoch alone":          withEpoch,
				"the holder epoch and generation": withEnvelopeMember(t, withEpoch, "holder_generation", `3`),
			} {
				if got := decode(body); !reflect.DeepEqual(got, want) {
					t.Fatalf("the stored notice with %s decodes to %#v, want %#v, as without it", field, got, want)
				}
			}
		})
	}
}

// withRoleField is data, an envelope as the stream stores it, with a top-level `role` member.
func withRoleField(t *testing.T, data []byte) []byte {
	t.Helper()
	return withEnvelopeMember(t, data, "role", `"legion-legion-legion-1-architect"`)
}

// withEnvelopeMember is data, an envelope as the stream stores it, with a top-level member key
// holding the JSON value raw.
func withEnvelopeMember(t *testing.T, data []byte, key, raw string) []byte {
	t.Helper()
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("read the envelope: %v", err)
	}
	if _, ok := envelope[key]; ok {
		t.Fatalf("the envelope already carries a %s field", key)
	}
	envelope[key] = json.RawMessage(raw)
	out, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	return out
}
