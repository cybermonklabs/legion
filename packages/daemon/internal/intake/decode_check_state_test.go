package intake

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

type checkStateChangedFixture struct {
	Type      string          `json:"type"`
	Actor     json.RawMessage `json:"actor"`
	CheckForm json.RawMessage `json:"check_form"`
	SetForm   json.RawMessage `json:"set_form"`
}

func readCheckStateChangedFixture(t *testing.T) checkStateChangedFixture {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-events", "check-state-changed.json"))
	if err != nil {
		t.Fatalf("read the shared fixture of check.state_changed: %v", err)
	}
	var fixture checkStateChangedFixture
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the shared fixture of check.state_changed: %v", err)
	}
	if fixture.Type == "" || len(fixture.CheckForm) == 0 || len(fixture.SetForm) == 0 {
		t.Fatalf("the shared fixture of check.state_changed = %+v, want its type and both forms", fixture)
	}
	return fixture
}

var checkStateEventAt = time.Date(2026, 11, 21, 6, 0, 0, 0, time.UTC)

func checkStateEvent(t *testing.T, fixture checkStateChangedFixture, key string, seq int64, payload json.RawMessage) []byte {
	t.Helper()
	event, err := json.Marshal(map[string]any{
		"id": 900 + seq, "issue_key": key, "seq": seq, "type": fixture.Type, "notify": false,
		"created_at": "2026-11-21T06:00:00Z", "actor": fixture.Actor, "payload": payload,
	})
	if err != nil {
		t.Fatalf("encode the event: %v", err)
	}
	return event
}

func withPayloadField(t *testing.T, payload json.RawMessage, field string, value any) json.RawMessage {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatalf("decode the payload: %v", err)
	}
	if value == nil {
		delete(fields, field)
	} else {
		fields[field] = value
	}
	changed, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the payload: %v", err)
	}
	return changed
}

func TestTheIntakeDecodesACheckStateChangedEvent(t *testing.T) {
	t.Parallel()
	fixture := readCheckStateChangedFixture(t)
	failureForm := withPayloadField(t, withPayloadField(t, withPayloadField(t, fixture.CheckForm, "ci_case", "failure"),
		"results", []string{"ci-run:12"}), "failed_ci_run_ids", []int64{10})
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(failureForm, &keys); err != nil {
		t.Fatalf("read the keys of the check form with failure evidence: %v", err)
	}
	if fields := reflect.TypeFor[DispatchCheckState]().NumField() - 1; len(keys) != fields {
		t.Fatalf("the payload has %d keys and DispatchCheckState %d fields beside Mark, want one field for each key of the payload", len(keys), fields)
	}
	const (
		checkArtifact = "0a3f6c1e-5b2d-4e8a-9c7f-1d2e3f4a5b6c"
		checkResult   = "7d1c2b3a-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
		sha256Head    = "4d2f6a0c8e1b3d5f7a9c0e2b4d6f8a1c3e5b7d904d2f6a0c8e1b3d5f7a9c0e2b"
	)
	type decodeCase struct {
		form    string
		key     string
		seq     int64
		payload json.RawMessage
		want    DispatchCheckState
	}
	cases := []decodeCase{
		{"the check form", "ACME-1", 41, fixture.CheckForm, DispatchCheckState{
			Key: "ACME-1", Mark: record.EventMark{Seq: 41, At: checkStateEventAt}, CheckArtifactID: checkArtifact, Repo: "acme/widgets",
			Head: "1111111111111111111111111111111111111111", PullRequests: []int{70}, Checks: []string{"k1", "k2"},
			Check: "k1", CheckVersion: 1, State: "no", Reason: "fail", Roles: []string{}, Results: []string{checkResult}, CICase: "", Serial: 1}},
		{"the set form", "ACME-2", 42, fixture.SetForm, DispatchCheckState{
			Key: "ACME-2", Mark: record.EventMark{Seq: 42, At: checkStateEventAt}, CheckArtifactID: "", Repo: "acme/widgets",
			Head: "2222222222222222222222222222222222222222", PullRequests: []int{71}, Checks: []string{},
			Check: "", CheckVersion: 0, State: "", Reason: "", Roles: []string{}, Results: []string{}, CICase: "", Serial: 1}},
		{"the check form with roles and a CI run going on", "ACME-1", 44,
			withPayloadField(t, withPayloadField(t, fixture.CheckForm, "roles", []string{"implementer", "tester"}), "ci_case", "not_completed"),
			DispatchCheckState{
				Key: "ACME-1", Mark: record.EventMark{Seq: 44, At: checkStateEventAt}, CheckArtifactID: checkArtifact, Repo: "acme/widgets",
				Head: "1111111111111111111111111111111111111111", PullRequests: []int{70}, Checks: []string{"k1", "k2"},
				Check: "k1", CheckVersion: 1, State: "no", Reason: "fail", Roles: []string{"implementer", "tester"}, Results: []string{checkResult},
				CICase: "not_completed", Serial: 1}},
		{"the check form separates failed runs from passing results", "ACME-1", 48, failureForm,
			DispatchCheckState{
				Key: "ACME-1", Mark: record.EventMark{Seq: 48, At: checkStateEventAt}, CheckArtifactID: checkArtifact, Repo: "acme/widgets",
				Head: "1111111111111111111111111111111111111111", PullRequests: []int{70}, Checks: []string{"k1", "k2"},
				Check: "k1", CheckVersion: 1, State: "no", Reason: "fail", Roles: []string{}, Results: []string{"ci-run:12"},
				CICase: "failure", FailedCIRunIDs: []int64{10}, Serial: 1}},
		{"the check form with no serial", "ACME-1", 45, withPayloadField(t, fixture.CheckForm, "serial", nil), DispatchCheckState{
			Key: "ACME-1", Mark: record.EventMark{Seq: 45, At: checkStateEventAt}, CheckArtifactID: checkArtifact, Repo: "acme/widgets",
			Head: "1111111111111111111111111111111111111111", PullRequests: []int{70}, Checks: []string{"k1", "k2"},
			Check: "k1", CheckVersion: 1, State: "no", Reason: "fail", Roles: []string{}, Results: []string{checkResult}, CICase: "", Serial: 0}},
		{"the check form at a head of a SHA-256 repository", "ACME-1", 47, withPayloadField(t, fixture.CheckForm, "head", sha256Head), DispatchCheckState{
			Key: "ACME-1", Mark: record.EventMark{Seq: 47, At: checkStateEventAt}, CheckArtifactID: checkArtifact, Repo: "acme/widgets",
			Head: sha256Head, PullRequests: []int{70}, Checks: []string{"k1", "k2"},
			Check: "k1", CheckVersion: 1, State: "no", Reason: "fail", Roles: []string{}, Results: []string{checkResult}, CICase: "", Serial: 1}},
	}
	for field := range reflect.TypeFor[DispatchCheckState]().NumField() {
		if !slices.ContainsFunc(cases, func(tc decodeCase) bool { return !reflect.ValueOf(tc.want).Field(field).IsZero() }) {
			t.Fatalf("no case gives DispatchCheckState.%s a value, so a decoder that dropped it would pass", reflect.TypeFor[DispatchCheckState]().Field(field).Name)
		}
	}
	for _, tc := range cases {
		t.Run(tc.form, func(t *testing.T) {
			event := checkStateEvent(t, fixture, tc.key, tc.seq, tc.payload)
			subject := "notifications.dispatch.issue.ACME." + tc.key + "." + fixture.Type
			live, err := decodeMessage(subject, "ACME", nil, nil, envelopeJSON(t, "dispatch-check-state", "dispatch", string(event)), nil)
			if err != nil || !reflect.DeepEqual(live.Fact, tc.want) || len(live.Unread) != 0 {
				t.Fatalf("the live consumer decoded %s to %#v, unread %q, %v; want %#v and nothing unread", tc.form, live.Fact, live.Unread, err, tc.want)
			}
			caught, unread, err := DecodeDispatchEvent("ACME", tc.key, event)
			if err != nil || !reflect.DeepEqual(caught, tc.want) || len(unread) != 0 {
				t.Fatalf("DecodeDispatchEvent decoded %s to %#v, unread %q, %v; want %#v and nothing unread", tc.form, caught, unread, err, tc.want)
			}
			other, err := decodeMessage(subject, "LEGION", nil, nil, envelopeJSON(t, "dispatch-check-state", "dispatch", string(event)), nil)
			if err != nil || other.Fact != nil {
				t.Fatalf("a LEGION daemon's consumer decoded ACME's %s to %#v, %v; want no fact", tc.form, other.Fact, err)
			}
			if fact, _, err := DecodeDispatchEvent("LEGION", tc.key, event); err != nil || fact != nil {
				t.Fatalf("a LEGION daemon's DecodeDispatchEvent decoded ACME's %s to %#v, %v; want no fact", tc.form, fact, err)
			}
		})
	}

	for _, reason := range []string{"", "fail", "no_result", "pass_and_fail", "read_failed"} {
		event := checkStateEvent(t, fixture, "ACME-1", 46, withPayloadField(t, fixture.CheckForm, "reason", reason))
		fact, _, err := DecodeDispatchEvent("ACME", "ACME-1", event)
		if state, ok := fact.(DispatchCheckState); err != nil || !ok || state.Reason != reason {
			t.Fatalf("DecodeDispatchEvent decoded the reason %q to %#v, %v; want the state with that reason", reason, fact, err)
		}
	}

	for _, poison := range []struct {
		shape   string
		payload json.RawMessage
		names   string
	}{
		{"a head that is no commit", withPayloadField(t, fixture.CheckForm, "head", "abc"), `head "abc"`},
		{"a head in capitals", withPayloadField(t, fixture.CheckForm, "head", strings.Repeat("A", 40)), "head"},
		{"a SHA-256 head in capitals", withPayloadField(t, fixture.CheckForm, "head", strings.ToUpper(sha256Head)), "head"},
		{"a head one digit past a SHA-1 commit", withPayloadField(t, fixture.CheckForm, "head", strings.Repeat("a", 41)), "head"},
		{"a head one digit short of a SHA-256 commit", withPayloadField(t, fixture.CheckForm, "head", sha256Head[:63]), "head"},
		{"a head one digit past a SHA-256 commit", withPayloadField(t, fixture.CheckForm, "head", sha256Head+"a"), "head"},
		{"no repo", withPayloadField(t, fixture.CheckForm, "repo", nil), "repo"},
		{"an empty repo", withPayloadField(t, fixture.CheckForm, "repo", ""), "repo"},
		{"a state outside the three words", withPayloadField(t, fixture.CheckForm, "state", "pass"), `state "pass"`},
		{"a check with no state", withPayloadField(t, fixture.CheckForm, "state", nil), "state"},
		{"a state of no check", withPayloadField(t, fixture.SetForm, "state", "yes"), "state"},
		{"another issue's payload", withPayloadField(t, fixture.CheckForm, "issue", "ACME-9"), "ACME-9"},
		{"a reason outside the list", withPayloadField(t, fixture.CheckForm, "reason", "not_placed"), `reason "not_placed"`},
		{"a CI case outside the list", withPayloadField(t, fixture.CheckForm, "ci_case", "a_case_no_dispatch_writes"), "ci_case"},
	} {
		t.Run(poison.shape, func(t *testing.T) {
			event := checkStateEvent(t, fixture, "ACME-1", 43, poison.payload)
			live, err := decodeMessage("notifications.dispatch.issue.ACME.ACME-1."+fixture.Type, "ACME", nil, nil,
				envelopeJSON(t, "dispatch-check-state", "dispatch", string(event)), nil)
			if err == nil || live.Fact != nil || !strings.Contains(err.Error(), poison.names) {
				t.Fatalf("the live consumer decoded %s to %#v, %v; want an error naming %s", poison.shape, live.Fact, err, poison.names)
			}
			if fact, _, err := DecodeDispatchEvent("ACME", "ACME-1", event); err == nil || fact != nil || !strings.Contains(err.Error(), poison.names) {
				t.Fatalf("DecodeDispatchEvent decoded %s to %#v, %v; want an error naming %s", poison.shape, fact, err, poison.names)
			}
		})
	}
}

// A check.state_changed of a pull request in a SHA-256 repository names its head in 64 digits, and
// the event decodes to the state at that head, from the live consumer's decoder and from
// DecodeDispatchEvent alike, as a SHA-1 repository's 40 do. A head one digit short of that format
// or one past it is no commit id, so the event is the poison any other malformed head is, and the
// error names the head.
func TestTheIntakeDecodesACheckStateChangedEventAtASHA256Head(t *testing.T) {
	t.Parallel()
	fixture := readCheckStateChangedFixture(t)
	head := strings.Repeat("0123456789abcdef", 4)
	subject := "notifications.dispatch.issue.ACME.ACME-1." + fixture.Type
	event := checkStateEvent(t, fixture, "ACME-1", 47, withPayloadField(t, fixture.CheckForm, "head", head))
	live, err := decodeMessage(subject, "ACME", nil, nil, envelopeJSON(t, "dispatch-check-state", "dispatch", string(event)), nil)
	if state, ok := live.Fact.(DispatchCheckState); err != nil || !ok || state.Head != head {
		t.Fatalf("the live consumer decoded the state at a SHA-256 head to %#v, %v; want the state at %s", live.Fact, err, head)
	}
	if fact, _, err := DecodeDispatchEvent("ACME", "ACME-1", event); err != nil || !isStateAt(fact, head) {
		t.Fatalf("DecodeDispatchEvent decoded the state at a SHA-256 head to %#v, %v; want the state at %s", fact, err, head)
	}
	for _, malformed := range []string{head[:63], head + "0"} {
		event := checkStateEvent(t, fixture, "ACME-1", 48, withPayloadField(t, fixture.CheckForm, "head", malformed))
		live, err := decodeMessage(subject, "ACME", nil, nil, envelopeJSON(t, "dispatch-check-state", "dispatch", string(event)), nil)
		if err == nil || live.Fact != nil || !strings.Contains(err.Error(), malformed) {
			t.Fatalf("the live consumer decoded a head of %d digits to %#v, %v; want an error naming it", len(malformed), live.Fact, err)
		}
		if fact, _, err := DecodeDispatchEvent("ACME", "ACME-1", event); err == nil || fact != nil || !strings.Contains(err.Error(), malformed) {
			t.Fatalf("DecodeDispatchEvent decoded a head of %d digits to %#v, %v; want an error naming it", len(malformed), fact, err)
		}
	}
}

func isStateAt(fact Fact, head string) bool {
	state, ok := fact.(DispatchCheckState)
	return ok && state.Head == head
}
