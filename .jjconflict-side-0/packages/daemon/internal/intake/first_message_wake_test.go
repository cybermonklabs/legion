package intake

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

func TestAListenerWakeRetainsTheStoredMessageVerdict(t *testing.T) {
	t.Parallel()
	const role = "legion-legion-legion-208-tester"
	for _, kept := range []bool{true, false} {
		payload := fmt.Sprintf(`{"kind":"role_message","role":%q,"kept":%t,"at":%d}`, role, kept, time.Now().UnixMilli())
		fact, err := decodeListenerWake("first-message", "LEGION", payload)
		if err != nil {
			t.Fatalf("decode the wake report %s: %v", payload, err)
		}
		if wake, ok := fact.(ListenerWake); !ok || wake.Kept != kept || wake.Role != role {
			t.Fatalf("wake fact of %s = %#v, want a ListenerWake of %s kept %t", payload, fact, role, kept)
		}
	}
}

func TestOnlyAKeptRoleWakeReloadsItsIssueAndItNamesNoDispatchEvent(t *testing.T) {
	t.Parallel()
	const role, other = "legion-legion-legion-208-tester", "legion-other-other-5-tester"
	at := time.Now().UnixMilli()
	run := consumerRun{spec: ConsumerSpec{Project: "LEGION"}}
	for _, row := range []struct {
		name, payload string
		want          IssueHint
	}{
		{"a copy the listener kept for the role's next holder (202)",
			fmt.Sprintf(`{"kind":"role_message","role":%q,"kept":true,"at":%d}`, role, at),
			IssueHint{Issue: "LEGION-208", Kind: ListenerWakeRole, Reload: true}},
		{"a 404 the listener kept nothing of, or a 202 or 404 of an earlier listener, which names no retention",
			fmt.Sprintf(`{"kind":"role_message","role":%q,"at":%d}`, role, at), IssueHint{}},
		{"a kept copy for another project's role",
			fmt.Sprintf(`{"kind":"role_message","role":%q,"kept":true,"at":%d}`, other, at), IssueHint{}},
	} {
		fact, err := decodeListenerWake("legion.wake.bus-id", "LEGION", row.payload)
		if err != nil {
			t.Fatalf("%s: decode %s: %v", row.name, row.payload, err)
		}
		if got := run.sourceIssueHint(fact); !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s: the hand-off = %+v, want %+v", row.name, got, row.want)
		}
	}
}
