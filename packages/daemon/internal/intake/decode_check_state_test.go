package intake

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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

// The check artifact and the result the shared fixture's check form names.
const (
	checkArtifact = "0a3f6c1e-5b2d-4e8a-9c7f-1d2e3f4a5b6c"
	checkResult   = "7d1c2b3a-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
)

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
// and from DecodeDispatchEvent alike: each field of the payload, and the event's place in the
// issue's event log. The fact has one field for each key of the payload Envoy's golden writes,
// beside Mark, and the cases below give each such field a value that is not its zero. Both forms
// of the shared fixture decode, the set form with no check, no check version, no state and no check
// artifact. A head of a SHA-256 repository, 64 lowercase hex digits, decodes as a SHA-1
// repository's 40 do. An event of another project's issue is no fact. A CI case outside contracts'
// closed list that is a word of the list's form is one a later contract added, kept as Dispatch
// wrote it and named unread. Each reason the event's schema accepts decodes as itself. If the
// payload names another issue or has no serial from 1 up, the consumer terminates it as poison, an
// error that is neither ErrUnreadableCheckState nor, unless it names a state word of the contract's
// form outside the three, ErrUnknownCheckStateWord. A payload whose issue and serial read but whose
// rest does not is TestTheIntakeTakesAnUnreadableCheckStateAsAGap's.
func TestTheIntakeDecodesACheckStateChangedEvent(t *testing.T) {
	t.Parallel()
	fixture := readCheckStateChangedFixture(t)
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(fixture.CheckForm, &keys); err != nil {
		t.Fatalf("read the keys of the fixture's check form: %v", err)
	}
	// Mark is the event's place in the log; every other field of the fact is a key of the payload.
	if fields := reflect.TypeFor[DispatchCheckState]().NumField() - 1; len(keys) != fields {
		t.Fatalf("the payload has %d keys and DispatchCheckState %d fields beside Mark, want one field for each key of the payload", len(keys), fields)
	}
	// sha256Head is a commit of a SHA-256 repository, which GitHub names a pull request's head there
	// by and Dispatch publishes as it is (Dispatch's migration
	// 20261217175329_check_states_sha256_heads).
	const sha256Head = "4d2f6a0c8e1b3d5f7a9c0e2b4d6f8a1c3e5b7d904d2f6a0c8e1b3d5f7a9c0e2b"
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
		// The fixture's forms carry no role, no CI case and serial 1, so a decoder that dropped the
		// roles or the case, or took every serial as 1, would pass both; this form names each.
		{"the check form with roles, a CI run going on and serial 7", "ACME-1", 44,
			withPayloadField(t, withPayloadField(t, withPayloadField(t, fixture.CheckForm, "roles", []string{"implementer", "tester"}), "ci_case", "not_completed"), "serial", 7),
			DispatchCheckState{
				Key: "ACME-1", Mark: record.EventMark{Seq: 44, At: checkStateEventAt}, CheckArtifactID: checkArtifact, Repo: "acme/widgets",
				Head: "1111111111111111111111111111111111111111", PullRequests: []int{70}, Checks: []string{"k1", "k2"},
				Check: "k1", CheckVersion: 1, State: "no", Reason: "fail", Roles: []string{"implementer", "tester"}, Results: []string{checkResult},
				CICase: "not_completed", Serial: 7}},
		{"the check form at a head of a SHA-256 repository", "ACME-1", 47, withPayloadField(t, fixture.CheckForm, "head", sha256Head), DispatchCheckState{
			Key: "ACME-1", Mark: record.EventMark{Seq: 47, At: checkStateEventAt}, CheckArtifactID: checkArtifact, Repo: "acme/widgets",
			Head: sha256Head, PullRequests: []int{70}, Checks: []string{"k1", "k2"},
			Check: "k1", CheckVersion: 1, State: "no", Reason: "fail", Roles: []string{}, Results: []string{checkResult}, CICase: "", Serial: 1}},
	}
	for field := range reflect.TypeFor[DispatchCheckState]().NumField() {
		if name := reflect.TypeFor[DispatchCheckState]().Field(field).Name; !slices.ContainsFunc(cases, func(tc decodeCase) bool { return !reflect.ValueOf(tc.want).Field(field).IsZero() }) {
			t.Fatalf("no case gives DispatchCheckState.%s a value, so a decoder that dropped it would pass", name)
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

	t.Run("a CI case a later contract adds", func(t *testing.T) {
		const laterCase = "a_case_no_dispatch_writes"
		payload := withPayloadField(t, withPayloadField(t, fixture.CheckForm, "ci_case", laterCase), "reason", "no_result")
		want := DispatchCheckState{Key: "ACME-1", Mark: record.EventMark{Seq: 45, At: checkStateEventAt}, CheckArtifactID: checkArtifact, Repo: "acme/widgets",
			Head: "1111111111111111111111111111111111111111", PullRequests: []int{70}, Checks: []string{"k1", "k2"},
			Check: "k1", CheckVersion: 1, State: "no", Reason: "no_result", Roles: []string{}, Results: []string{checkResult}, CICase: laterCase, Serial: 1}
		event := checkStateEvent(t, fixture, "ACME-1", 45, payload)
		named := func(unread []string) bool { return len(unread) == 1 && strings.Contains(unread[0], laterCase) }
		live, err := decodeMessage("notifications.dispatch.issue.ACME.ACME-1."+fixture.Type, "ACME", nil, nil,
			envelopeJSON(t, "dispatch-check-state", "dispatch", string(event)), nil)
		if err != nil || !reflect.DeepEqual(live.Fact, want) || !named(live.Unread) {
			t.Fatalf("the live consumer decoded the later case to %#v, unread %q, %v; want %#v with the case named unread", live.Fact, live.Unread, err, want)
		}
		caught, unread, err := DecodeDispatchEvent("ACME", "ACME-1", event)
		if err != nil || !reflect.DeepEqual(caught, want) || !named(unread) {
			t.Fatalf("DecodeDispatchEvent decoded the later case to %#v, unread %q, %v; want %#v with the case named unread", caught, unread, err, want)
		}
	})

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
		// later is whether the error is ErrUnknownCheckStateWord: a state a later contract added.
		later bool
	}{
		{"a state word outside the three", withPayloadField(t, fixture.CheckForm, "state", "pass"), `state "pass"`, true},
		{"another issue's payload", withPayloadField(t, fixture.CheckForm, "issue", "ACME-9"), "ACME-9", false},
		{"an issue that is no string", withPayloadField(t, fixture.CheckForm, "issue", 3), "issue", false},
		{"no serial", withPayloadField(t, fixture.CheckForm, "serial", nil), "serial", false},
		{"serial 0", withPayloadField(t, fixture.CheckForm, "serial", 0), "serial 0", false},
		{"a negative serial", withPayloadField(t, fixture.CheckForm, "serial", -3), "serial -3", false},
		{"a serial that is no integer", withPayloadField(t, fixture.CheckForm, "serial", "1"), "serial", false},
		{"a repo and a serial of the wrong types", withPayloadField(t, withPayloadField(t, fixture.CheckForm, "repo", 3), "serial", "1"), "serial", false},
		// The state's identity reads first: a later state word of another issue is that issue's
		// error, never one the catch-up reads again.
		{"a later state word of another issue", withPayloadField(t, withPayloadField(t, fixture.CheckForm, "state", "pass"), "issue", "ACME-9"), "ACME-9", false},
	} {
		t.Run(poison.shape, func(t *testing.T) {
			event := checkStateEvent(t, fixture, "ACME-1", 43, poison.payload)
			live, err := decodeMessage("notifications.dispatch.issue.ACME.ACME-1."+fixture.Type, "ACME", nil, nil,
				envelopeJSON(t, "dispatch-check-state", "dispatch", string(event)), nil)
			if err == nil || live.Fact != nil || !strings.Contains(err.Error(), poison.names) || errors.Is(err, ErrUnknownCheckStateWord) != poison.later ||
				errors.Is(err, ErrUnreadableCheckState) {
				t.Fatalf("the live consumer decoded %s to %#v, %v; want an error naming %s, a later state word %t, never an unreadable payload", poison.shape, live.Fact, err, poison.names, poison.later)
			}
			if fact, _, err := DecodeDispatchEvent("ACME", "ACME-1", event); err == nil || fact != nil || !strings.Contains(err.Error(), poison.names) ||
				errors.Is(err, ErrUnknownCheckStateWord) != poison.later || errors.Is(err, ErrUnreadableCheckState) {
				t.Fatalf("DecodeDispatchEvent decoded %s to %#v, %v; want an error naming %s, a later state word %t, never an unreadable payload", poison.shape, fact, err, poison.names, poison.later)
			}
		})
	}
}

// A payload whose `checks` is absent or null tells no set of its head, which no event of the
// contract does, so it is ErrUnreadableCheckState naming the set, with no fact and nothing unread,
// in the check form and in the set form. `"checks": []` is a head with no check: an empty set,
// with nothing unread.
func TestTheIntakeTakesNoSetAsUnreadableAndAnEmptySetAsAHeadWithNoCheck(t *testing.T) {
	t.Parallel()
	fixture := readCheckStateChangedFixture(t)
	const head = "1111111111111111111111111111111111111111"
	emptySet := DispatchCheckState{Key: "ACME-1", Mark: record.EventMark{Seq: 47, At: checkStateEventAt}, CheckArtifactID: checkArtifact, Repo: "acme/widgets", Head: head,
		PullRequests: []int{70}, Checks: []string{}, Check: "k1", CheckVersion: 1, State: "no", Reason: "fail", Roles: []string{}, Results: []string{checkResult}, Serial: 1}
	setFormOf := func(field string, value any) json.RawMessage {
		return withPayloadField(t, withPayloadField(t, withPayloadField(t, fixture.SetForm, "issue", "ACME-1"), "head", head), field, value)
	}
	for _, tc := range []struct {
		shape   string
		payload json.RawMessage
		want    *DispatchCheckState // nil: ErrUnreadableCheckState
	}{
		{"the check form with no checks", withPayloadField(t, fixture.CheckForm, "checks", nil), nil},
		{"the check form with checks null", withPayloadField(t, fixture.CheckForm, "checks", json.RawMessage("null")), nil},
		{"the set form with no checks", setFormOf("checks", nil), nil},
		{"the set form with checks null", setFormOf("checks", json.RawMessage("null")), nil},
		{"the check form with checks empty", withPayloadField(t, fixture.CheckForm, "checks", []string{}), &emptySet},
	} {
		t.Run(tc.shape, func(t *testing.T) {
			event := checkStateEvent(t, fixture, "ACME-1", 47, tc.payload)
			check := func(decoder string, fact Fact, unread []string, err error) {
				t.Helper()
				if tc.want == nil {
					if !errors.Is(err, ErrUnreadableCheckState) || !strings.Contains(err.Error(), "checks") || fact != nil || len(unread) != 0 {
						t.Fatalf("%s decoded %s to %#v, unread %q, %v; want ErrUnreadableCheckState naming the checks, no fact and nothing unread", decoder, tc.shape, fact, unread, err)
					}
					return
				}
				if got, ok := fact.(DispatchCheckState); err != nil || !ok || !reflect.DeepEqual(got, *tc.want) || len(unread) != 0 {
					t.Fatalf("%s decoded %s to %#v, unread %q, %v; want %#v and nothing unread", decoder, tc.shape, fact, unread, err, *tc.want)
				}
			}
			live, err := decodeMessage("notifications.dispatch.issue.ACME.ACME-1."+fixture.Type, "ACME", nil, nil,
				envelopeJSON(t, "dispatch-check-state", "dispatch", string(event)), nil)
			check("the live consumer", live.Fact, live.Unread, err)
			fact, unread, err := DecodeDispatchEvent("ACME", "ACME-1", event)
			check("DecodeDispatchEvent", fact, unread, err)
		})
	}
}
