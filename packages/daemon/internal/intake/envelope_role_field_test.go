package intake

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
	"time"
)

// decodeMessage reads the envelope of every durable frame the daemon consumes with encoding/json
// into envoyEnvelope, which names neither a `role` nor a `holder_epoch` member, so the `role` field
// an envelope may carry (the role a message Dispatch's API sent for a route to a role was sent for)
// and the `holder_epoch` a role frame carries (the holder epoch of the claim its forward read) are
// ignored: each subject's envelope decodes to the same message, fact and id with each field as
// without it.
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
			for field, data := range map[string][]byte{
				"role":         withRoleField(t, tc.data),
				"holder_epoch": withEnvelopeMember(t, tc.data, "holder_epoch", `1794992400000000`),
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
