package intake

//ci:reads packages/contracts/fixtures/dispatch-events/check-state-changed.json TestTheIntakeDecodesACheckStateChangedEvent decodes both forms of the payload Envoy's golden writes

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// checkStateChangedFixture is packages/contracts/fixtures/dispatch-events/check-state-changed.json,
// which Envoy's TestCheckStateChangedEventPayloadGolden writes from the Go payload struct: the
// event's type and actor, and its payload in the check form and in the set form.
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

// checkStateEventAt is when Dispatch wrote each event these tests build.
var checkStateEventAt = time.Date(2026, 11, 21, 6, 0, 0, 0, time.UTC)

// checkStateEvent is one event of key's Dispatch event log at seq, as the log serves it and the
// durable stream carries it: the fixture's type and actor, with payload.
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

// withPayloadField is payload with field set to value, or taken out where value is nil.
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

// A check.state_changed event decodes to one DispatchCheckState, from the live consumer's decoder
// and from DecodeDispatchEvent alike: each field of the payload the workflow reads, and the event's
// place in the issue's event log. Both forms of the shared fixture decode, the set form with no
// check and no state. An event of another project's issue is no fact. A CI case outside contracts'
// closed list that is a word of the list's form is one a later contract added, kept as Dispatch
// wrote it and named unread. A payload the workflow cannot read is an error, so the consumer
// terminates it as poison rather than passing it over in silence: a payload with no serial, or a
// serial below 1, is one, since the tester's move counts each serial toward its fence. A state word
// of the list's form outside the three is that error wrapped in ErrUnknownCheckStateWord, which the
// boot's catch-up reads again at each boot, and no other error is. The payload's pull requests and
// check version are not read.
func TestTheIntakeDecodesACheckStateChangedEvent(t *testing.T) {
	t.Parallel()
	fixture := readCheckStateChangedFixture(t)
	for _, tc := range []struct {
		form    string
		key     string
		seq     int64
		payload json.RawMessage
		want    DispatchCheckState
	}{
		{"the check form", "ACME-1", 41, fixture.CheckForm, DispatchCheckState{
			Key: "ACME-1", Mark: record.EventMark{Seq: 41, At: checkStateEventAt}, Repo: "acme/widgets",
			Head: "1111111111111111111111111111111111111111", Checks: []string{"k1", "k2"},
			Check: "k1", State: "no", Reason: "fail", Roles: []string{}, CICase: "", Serial: 1}},
		{"the set form", "ACME-2", 42, fixture.SetForm, DispatchCheckState{
			Key: "ACME-2", Mark: record.EventMark{Seq: 42, At: checkStateEventAt}, Repo: "acme/widgets",
			Head: "2222222222222222222222222222222222222222", Checks: []string{},
			Check: "", State: "", Reason: "", Roles: []string{}, CICase: "", Serial: 1}},
		// The fixture's forms carry no role, no CI case and serial 1, so a decoder that dropped the
		// roles or the case, or took every serial as 1, would pass both; this form names each.
		{"the check form with roles, a CI run going on and serial 7", "ACME-1", 44,
			withPayloadField(t, withPayloadField(t, withPayloadField(t, fixture.CheckForm, "roles", []string{"implementer", "tester"}), "ci_case", "not_completed"), "serial", 7),
			DispatchCheckState{
				Key: "ACME-1", Mark: record.EventMark{Seq: 44, At: checkStateEventAt}, Repo: "acme/widgets",
				Head: "1111111111111111111111111111111111111111", Checks: []string{"k1", "k2"},
				Check: "k1", State: "no", Reason: "fail", Roles: []string{"implementer", "tester"}, CICase: "not_completed", Serial: 7}},
	} {
		t.Run(tc.form, func(t *testing.T) {
			event := checkStateEvent(t, fixture, tc.key, tc.seq, tc.payload)
			subject := "notifications.dispatch.issue.ACME." + tc.key + "." + fixture.Type
			live, err := decodeMessage(subject, "ACME", nil, envelopeJSON(t, "dispatch-check-state", "dispatch", string(event)))
			if err != nil || !reflect.DeepEqual(live.Fact, tc.want) || len(live.Unread) != 0 {
				t.Fatalf("the live consumer decoded %s to %#v, unread %q, %v; want %#v and nothing unread", tc.form, live.Fact, live.Unread, err, tc.want)
			}
			caught, unread, err := DecodeDispatchEvent("ACME", tc.key, event)
			if err != nil || !reflect.DeepEqual(caught, tc.want) || len(unread) != 0 {
				t.Fatalf("DecodeDispatchEvent decoded %s to %#v, unread %q, %v; want %#v and nothing unread", tc.form, caught, unread, err, tc.want)
			}
			other, err := decodeMessage(subject, "LEGION", nil, envelopeJSON(t, "dispatch-check-state", "dispatch", string(event)))
			if err != nil || other.Fact != nil {
				t.Fatalf("a LEGION daemon's consumer decoded ACME's %s to %#v, %v; want no fact", tc.form, other.Fact, err)
			}
			if fact, _, err := DecodeDispatchEvent("LEGION", tc.key, event); err != nil || fact != nil {
				t.Fatalf("a LEGION daemon's DecodeDispatchEvent decoded ACME's %s to %#v, %v; want no fact", tc.form, fact, err)
			}
		})
	}

	t.Run("a CI case a later contract adds", func(t *testing.T) {
		const laterCase = "a_case_no_dispatch_writes"
		payload := withPayloadField(t, withPayloadField(t, fixture.CheckForm, "ci_case", laterCase), "reason", "no_result")
		want := DispatchCheckState{Key: "ACME-1", Mark: record.EventMark{Seq: 45, At: checkStateEventAt}, Repo: "acme/widgets",
			Head: "1111111111111111111111111111111111111111", Checks: []string{"k1", "k2"},
			Check: "k1", State: "no", Reason: "no_result", Roles: []string{}, CICase: laterCase, Serial: 1}
		event := checkStateEvent(t, fixture, "ACME-1", 45, payload)
		named := func(unread []string) bool { return len(unread) == 1 && strings.Contains(unread[0], laterCase) }
		live, err := decodeMessage("notifications.dispatch.issue.ACME.ACME-1."+fixture.Type, "ACME", nil,
			envelopeJSON(t, "dispatch-check-state", "dispatch", string(event)))
		if err != nil || !reflect.DeepEqual(live.Fact, want) || !named(live.Unread) {
			t.Fatalf("the live consumer decoded the later case to %#v, unread %q, %v; want %#v with the case named unread", live.Fact, live.Unread, err, want)
		}
		caught, unread, err := DecodeDispatchEvent("ACME", "ACME-1", event)
		if err != nil || !reflect.DeepEqual(caught, want) || !named(unread) {
			t.Fatalf("DecodeDispatchEvent decoded the later case to %#v, unread %q, %v; want %#v with the case named unread", caught, unread, err, want)
		}
	})

	for _, poison := range []struct {
		shape   string
		payload json.RawMessage
		names   string
		// later is whether the error is ErrUnknownCheckStateWord: a state a later contract added.
		later bool
	}{
		{"a head that is no commit", withPayloadField(t, fixture.CheckForm, "head", "abc"), `head "abc"`, false},
		{"a head in capitals", withPayloadField(t, fixture.CheckForm, "head", strings.Repeat("A", 40)), "head", false},
		{"no repo", withPayloadField(t, fixture.CheckForm, "repo", nil), "repo", false},
		{"an empty repo", withPayloadField(t, fixture.CheckForm, "repo", ""), "repo", false},
		{"a state word outside the three", withPayloadField(t, fixture.CheckForm, "state", "pass"), `state "pass"`, true},
		{"a state that is no word", withPayloadField(t, fixture.CheckForm, "state", "Pass!"), `state "Pass!"`, false},
		{"a check with no state", withPayloadField(t, fixture.CheckForm, "state", nil), "state", false},
		{"a state of no check", withPayloadField(t, fixture.SetForm, "state", "yes"), "state", false},
		{"another issue's payload", withPayloadField(t, fixture.CheckForm, "issue", "ACME-9"), "ACME-9", false},
		{"no serial", withPayloadField(t, fixture.CheckForm, "serial", nil), "serial", false},
		{"serial 0", withPayloadField(t, fixture.CheckForm, "serial", 0), "serial 0", false},
		{"a negative serial", withPayloadField(t, fixture.CheckForm, "serial", -3), "serial -3", false},
		// A case outside contracts' closed list is kept only where it is a word of the list's form.
		{"a CI case that is no word", withPayloadField(t, fixture.CheckForm, "ci_case", "Not a case"), "ci_case", false},
		// The state's identity reads first: a later state word of another issue is that issue's
		// error, never one the catch-up reads again.
		{"a later state word of another issue", withPayloadField(t, withPayloadField(t, fixture.CheckForm, "state", "pass"), "issue", "ACME-9"), "ACME-9", false},
	} {
		t.Run(poison.shape, func(t *testing.T) {
			event := checkStateEvent(t, fixture, "ACME-1", 43, poison.payload)
			live, err := decodeMessage("notifications.dispatch.issue.ACME.ACME-1."+fixture.Type, "ACME", nil,
				envelopeJSON(t, "dispatch-check-state", "dispatch", string(event)))
			if err == nil || live.Fact != nil || !strings.Contains(err.Error(), poison.names) || errors.Is(err, ErrUnknownCheckStateWord) != poison.later {
				t.Fatalf("the live consumer decoded %s to %#v, %v; want an error naming %s, a later state word %t", poison.shape, live.Fact, err, poison.names, poison.later)
			}
			if fact, _, err := DecodeDispatchEvent("ACME", "ACME-1", event); err == nil || fact != nil || !strings.Contains(err.Error(), poison.names) ||
				errors.Is(err, ErrUnknownCheckStateWord) != poison.later {
				t.Fatalf("DecodeDispatchEvent decoded %s to %#v, %v; want an error naming %s, a later state word %t", poison.shape, fact, err, poison.names, poison.later)
			}
		})
	}
}
