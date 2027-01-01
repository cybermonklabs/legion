package record

import (
	"testing"
	"time"
)

// A root architect's ran-out question names the claim of the root's own architect, and carries no closed root's check
// defect and no project upgrade question: the outbox reads RootRanOut to pick its refusal path, so a row that names
// another issue's claim, or that is also another kind of assignee question, is refused when it is queued.
func TestARootRanOutQuestionNamesTheClaimOfItsOwnRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		key      string
		delivery AssigneeMessageDelivery
		ok       bool
	}{
		{name: "the claim of the root's own architect", key: "LEGION-208",
			delivery: AssigneeMessageDelivery{RootRanOut: "legion-legion-legion-208-architect"}, ok: true},
		{name: "the claim of another issue's architect", key: "LEGION-208",
			delivery: AssigneeMessageDelivery{RootRanOut: "legion-legion-legion-209-architect"}},
		{name: "the project controller's claim", key: "LEGION-208",
			delivery: AssigneeMessageDelivery{RootRanOut: "legion-legion-controller"}},
		{name: "an implementer's claim on the root", key: "LEGION-208",
			delivery: AssigneeMessageDelivery{RootRanOut: "legion-legion-legion-208-implementer"}},
		{name: "also a closed root's check defect", key: "LEGION-208",
			delivery: AssigneeMessageDelivery{RootRanOut: "legion-legion-legion-208-architect", DefectID: 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewOutboxRow(tc.key, MessagePost{Body: "The architect of LEGION-208 stopped.", AssigneeDelivery: &tc.delivery}, time.Now())
			if tc.ok && err != nil {
				t.Errorf("queue the question naming %q on %s: %v, want it queued", tc.delivery.RootRanOut, tc.key, err)
			}
			if !tc.ok && err == nil {
				t.Errorf("queue the question naming %q with defect %d on %s: queued, want a refusal", tc.delivery.RootRanOut, tc.delivery.DefectID, tc.key)
			}
		})
	}
}
