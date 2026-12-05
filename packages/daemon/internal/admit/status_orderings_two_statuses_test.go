package admit

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// TestStatusCallOrderingsAtTwoOutOfWorkStatuses is the tester's red test of INFRA-4730 at
// 0f9c003b. It runs the head's ordering rig (runStatusOrder) on the children=include case with
// the two calls at two different statuses out of work, which TestStatusCallOrderings leaves out:
// its children_include case stops the root at backlog twice. Ruling
// dispatch://INFRA-4730/comment/ff4ca7f1-3c9a-4bf3-a839-4d36eab28353, invariant 1: "Once every
// answer and echo has applied, the record's counted status equals the status Dispatch shows for
// every issue." Dispatch's include_children skips a descendant already in the status's group
// (status_change.go, statusChangeRead.steps), so the request of the dropped row and the later
// row's request can leave the child at the other status out of work while the record keeps the
// later call's count. It runs the head's deterministic sample and the witnesses below, and every
// ordering under LEGION_ALL_STATUS_ORDERINGS=1.
func TestStatusCallOrderingsAtTwoOutOfWorkStatuses(t *testing.T) {
	t.Parallel()
	all := os.Getenv(allStatusOrders) == "1"
	include := func(status string) intake.StatusCallIssue {
		return intake.StatusCallIssue{Key: ownerRoot, Status: status, Children: intake.IncludeArgument}
	}
	witnesses := []string{
		// The first request's step on the child lands before the later request is planned, which then
		// moves the root alone (icebox, then backlog).
		"call.send.drop.old-option-step.later-steps.answer.person-stop-return.daemon-move",
		"call.send.drop.old-option-step.answer.later-steps.daemon-move.person-stop-return",
		"call.send.drop.old-option-step.answer.person-stop-return.daemon-move.later-steps",
		"person-stop-return.daemon-move.call.send.drop.old-option-step.answer.later-steps",
		"daemon-move.person-stop-return.call.send.drop.old-option-step.answer.later-steps",
	}
	cases := []statusOrderCase{
		{"backlog_then_icebox", include("backlog"), include("icebox"), ownerChild},
		{"icebox_then_backlog", include("icebox"), include("backlog"), ownerChild},
	}
	for _, tc := range cases {
		for _, answer := range []string{"taken", "parent-rule", "for-good"} {
			t.Run(tc.name+"/"+answer, func(t *testing.T) {
				t.Parallel()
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
				for _, order := range orders {
					t.Run(strings.Join(order, "."), func(t *testing.T) {
						runStatusOrder(t, tc, answer, order)
					})
				}
			})
		}
	}
}
