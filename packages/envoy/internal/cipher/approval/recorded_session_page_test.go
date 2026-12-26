package approval_test

import (
	"net/http"
	"strings"
	"testing"
)

// TestThePageNamesTheSessionAPodsSandboxRecords is the page's half of a person's pod's approval
// card: beside the session its enrollment stated, the page names the agent session the
// enrollment recorded from the pod's Sandbox, which the cluster proved, and names none for an
// enrollment that recorded none.
func TestThePageNamesTheSessionAPodsSandboxRecords(t *testing.T) {
	r := newRig(t)
	const recorded = "01a2aaff-6b5d-7d5c-b23f-600ddf39e192"
	const row = "Agent session (recorded on the pod's Sandbox, verified by the cluster)"
	pod, podKey := r.enroll(t, "pod-host", "pod-runtime", "enrollment-session-1")
	other, otherKey := r.enroll(t, "other-host", "other-runtime", "enrollment-session-2")
	if _, err := r.machine.Store.Pool.Exec(t.Context(), `update enrollments set recorded_session=$2 where id=$1`, pod, recorded); err != nil {
		t.Fatal(err)
	}
	podRequest := r.request(t, pod, podKey, "deploy the billing service", nil, "", "TEST_SECRET")
	otherRequest := r.request(t, other, otherKey, "rotate the second key", nil, "", "SECOND_SECRET")

	b := r.browser(t)
	auth := b.StartSignIn(t, "/approve/"+podRequest.recordID)
	if res := b.Get(t, b.Authorize(t, auth, person(ada))); res.Status != http.StatusSeeOther {
		t.Fatalf("callback = %d, want 303 back to the record", res.Status)
	}
	podBlock := pageText(t, recordBlock(t, b.Page(t, podRequest.recordID).Body, podRequest.recordID))
	if want := row + " " + recorded; !strings.Contains(podBlock, want) {
		t.Errorf("the pod's request does not say %q:\n%s", want, podBlock)
	}
	if want := "Session (as the enrollment stated it) enrollment-session-1"; !strings.Contains(podBlock, want) {
		t.Errorf("the pod's request does not say %q:\n%s", want, podBlock)
	}
	otherBlock := pageText(t, recordBlock(t, b.Page(t, otherRequest.recordID).Body, otherRequest.recordID))
	if strings.Contains(otherBlock, row) {
		t.Errorf("control: the request of an enrollment that recorded none names an agent session:\n%s", otherBlock)
	}
}
