package intake

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
	"time"
)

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

func withRoleField(t *testing.T, data []byte) []byte {
	t.Helper()
	return withEnvelopeMember(t, data, "role", `"legion-legion-legion-1-architect"`)
}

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
