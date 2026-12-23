package intake

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// A check.state_changed whose issue and serial read but whose payload does not read whole is no
// fact, from the live consumer's decoder and from DecodeDispatchEvent alike: each returns
// ErrUnreadableCheckState, naming the serial and the part that did not read, with nothing unread.
// So no handler holds its serial, and the tester's fence waits for it, as for a state word this
// release does not know (ErrUnknownCheckStateWord), which it is not. Each case is the fixture's
// check form, or its set form, with one part the event's schema refuses: the state, the reason,
// the head, the check, the repository, the head's set, the check's version or the CI case. A later
// state word beside another such part is the unreadable payload.
func TestTheIntakeTakesAnUnreadableCheckStateAsAGap(t *testing.T) {
	t.Parallel()
	fixture := readCheckStateChangedFixture(t)
	const sha256Head = "4d2f6a0c8e1b3d5f7a9c0e2b4d6f8a1c3e5b7d904d2f6a0c8e1b3d5f7a9c0e2b"
	for _, tc := range []struct {
		shape   string
		payload json.RawMessage
		names   string
	}{
		{"a state that is no word", withPayloadField(t, fixture.CheckForm, "state", "Pass!"), `state "Pass!"`},
		{"a state that is no string", withPayloadField(t, fixture.CheckForm, "state", true), "state"},
		{"a check with no state", withPayloadField(t, fixture.CheckForm, "state", nil), "state"},
		{"a state of no check", withPayloadField(t, fixture.SetForm, "state", "yes"), "state"},
		// The reason is one of the event schema's closed list; a reason Dispatch gives a pass of a
		// check, such as not_placed, is no reason of a state.
		{"a reason outside the list", withPayloadField(t, fixture.CheckForm, "reason", "not_placed"), `reason "not_placed"`},
		{"a reason that is no string", withPayloadField(t, fixture.CheckForm, "reason", 3), "reason"},
		{"no head", withPayloadField(t, fixture.CheckForm, "head", nil), "head"},
		{"a head that is no commit", withPayloadField(t, fixture.CheckForm, "head", "abc"), `head "abc"`},
		{"a head in capitals", withPayloadField(t, fixture.CheckForm, "head", strings.Repeat("A", 40)), "head"},
		{"a SHA-256 head in capitals", withPayloadField(t, fixture.CheckForm, "head", strings.ToUpper(sha256Head)), "head"},
		// Only the two lengths of a full commit id are a head: 40 digits and 64, nothing between
		// or past them.
		{"a head one digit past a SHA-1 commit", withPayloadField(t, fixture.CheckForm, "head", strings.Repeat("a", 41)), "head"},
		{"a head one digit short of a SHA-256 commit", withPayloadField(t, fixture.CheckForm, "head", sha256Head[:63]), "head"},
		{"a head one digit past a SHA-256 commit", withPayloadField(t, fixture.CheckForm, "head", sha256Head+"a"), "head"},
		{"a check that is no string", withPayloadField(t, fixture.CheckForm, "check", 3), "check"},
		{"no repo", withPayloadField(t, fixture.CheckForm, "repo", nil), "repo"},
		{"an empty repo", withPayloadField(t, fixture.CheckForm, "repo", ""), "repo"},
		{"a repo that is no string", withPayloadField(t, fixture.CheckForm, "repo", 3), "repo"},
		{"a set that is no list", withPayloadField(t, fixture.CheckForm, "checks", "k1"), "checks"},
		{"a set of numbers", withPayloadField(t, fixture.CheckForm, "checks", []int{1}), "checks"},
		{"the check form with no set", withPayloadField(t, fixture.CheckForm, "checks", nil), "checks"},
		{"the check form with a null set", withPayloadField(t, fixture.CheckForm, "checks", json.RawMessage("null")), "checks"},
		{"the set form with no set", withPayloadField(t, fixture.SetForm, "checks", nil), "checks"},
		{"the set form with a null set", withPayloadField(t, fixture.SetForm, "checks", json.RawMessage("null")), "checks"},
		{"a check version that is no number", withPayloadField(t, fixture.CheckForm, "check_version", "1"), "check_version"},
		{"a CI case that is no word", withPayloadField(t, fixture.CheckForm, "ci_case", "Not a case"), "ci_case"},
		{"a later state word with no repo", withPayloadField(t, withPayloadField(t, fixture.CheckForm, "state", "pass"), "repo", nil), "repo"},
	} {
		t.Run(tc.shape, func(t *testing.T) {
			t.Parallel()
			payload := withPayloadField(t, withPayloadField(t, tc.payload, "issue", "ACME-1"), "serial", 7)
			event := checkStateEvent(t, fixture, "ACME-1", 46, payload)
			check := func(decoder string, fact Fact, unread []string, err error) {
				t.Helper()
				if !errors.Is(err, ErrUnreadableCheckState) || errors.Is(err, ErrUnknownCheckStateWord) || fact != nil || len(unread) != 0 ||
					!strings.Contains(err.Error(), tc.names) || !strings.Contains(err.Error(), "serial 7") {
					t.Fatalf("%s decoded %s to %#v, unread %q, %v; want ErrUnreadableCheckState naming serial 7 and %s, no fact and nothing unread",
						decoder, tc.shape, fact, unread, err, tc.names)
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
