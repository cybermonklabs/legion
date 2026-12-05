package admit

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// TestStatusCallOrderingsParentIncludeWithThePersonMovingTheChild is the tester's red test of
// INFRA-4730 at 0f9c003b. It runs the head's ordering rig (runStatusOrder) on the table's
// parent_include rows with the person's stop and return made on the child, not the root, which
// TestStatusCallOrderings leaves out. The later icebox row drops the earlier todo row with
// parent=include and ends with no event, since Dispatch already shows icebox; the dropped
// request's steps then land (the root, then the child at todo), and the record keeps the later
// row's icebox, owned by a row that has finished. Ruling
// dispatch://INFRA-4730/comment/ff4ca7f1-3c9a-4bf3-a839-4d36eab28353, invariant 1: "Once every
// answer and echo has applied, the record's counted status equals the status Dispatch shows for
// every issue."; ruling dispatch://INFRA-4730/comment/5a4e965f-2e4a-4f53-a93b-febe2d39fe43: "...and
// the later call's row writes over it at the newest sequence." It runs the head's deterministic
// sample and the witnesses below, and every ordering under LEGION_ALL_STATUS_ORDERINGS=1.
func TestStatusCallOrderingsParentIncludeWithThePersonMovingTheChild(t *testing.T) {
	t.Parallel()
	all := os.Getenv(allStatusOrders) == "1"
	tc := statusOrderCase{"parent_include_person_child",
		intake.StatusCallIssue{Key: ownerChild, Status: "todo", Parent: intake.IncludeArgument},
		intake.StatusCallIssue{Key: ownerChild, Status: "icebox"}, ownerChild}
	witnesses := []string{
		"person-stop-return.call.send.drop.later-steps.daemon-move.old-option-step.answer",
		"person-stop-return.call.send.drop.later-steps.old-option-step.answer.daemon-move",
		"daemon-move.person-stop-return.call.send.drop.later-steps.old-option-step.answer",
	}
	orders := statusOrders(true)
	if !all {
		sample := sampleStatusOrders(orders)
		for _, order := range orders {
			if slices.Contains(witnesses, strings.Join(order, ".")) && !slices.ContainsFunc(sample, func(o []string) bool { return slices.Equal(o, order) }) {
				sample = append(sample, order)
			}
		}
		orders = sample
	}
	t.Logf("running %d orderings", len(orders))
	for _, order := range orders {
		t.Run(strings.Join(order, "."), func(t *testing.T) {
			runStatusOrder(t, tc, "taken", order)
		})
	}
}
