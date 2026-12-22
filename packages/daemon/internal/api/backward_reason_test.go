package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A backward move whose post Dispatch would refuse is refused by its route before any fact, as an
// architect's close is (closeRoot): refused at the post, the reason would reach no issue and the
// worker would never learn why. The bound is the post's, the move's sentence under the outbox's
// marker, so a reason of as many blocks as Dispatch takes on its own is refused for the block the
// marker adds; an ask block is refused however short the reason is, under a code of its own. Each
// refusal applies no fact, so nothing moves, counts or queues.
func TestABackwardMoveWhosePostDispatchWouldRefuseIsRefused(t *testing.T) {
	t.Parallel()
	const decision = ":::ask{urgency=\"med\"}\nWhich table should the plan name?\n\n- users: the old one\n- accounts: the new one\n:::"
	for _, tc := range []struct {
		name, reason, code string
		want               []string
	}{
		{"a reason of as many blocks as Dispatch holds a body to",
			strings.TrimSuffix(strings.Repeat("y\n\n", dispatchbody.ItemBlocks), "\n\n"), "BACKWARD_REASON_TOO_LONG",
			[]string{"the reason makes a message Dispatch refuses", "the move was not applied", "shorter reason"}},
		{"a reason holding an ask block",
			"The plan is wrong.\n\n" + decision, "BACKWARD_REASON_DECISION_BLOCK",
			[]string{"the reason holds an ask block", "the move was not applied"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, _ := newArchitectHarness(t, nil, nil)
			seedTree(t, h, "LEGION-208")
			tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			message := refused(t, h.request(http.MethodPost, "/legion/v1/phase/backward", map[string]any{
				"grantId": tester.grant(t), "to": "implementing", "reason": tc.reason,
			}, nil), http.StatusConflict, tc.code)
			for _, want := range tc.want {
				if !strings.Contains(message, want) {
					t.Fatalf("refusal %q does not say %q", message, want)
				}
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("the refused move applied facts %#v", got)
			}
		})
	}
}

// The reason Dispatch takes on its own may still make a post it refuses, since the move's sentence
// and the outbox's marker come with it, so the check reads the post and not the reason; a reason
// one block shorter is taken.
func TestABackwardReasonIsMeasuredAsItsPost(t *testing.T) {
	t.Parallel()
	reason := strings.TrimSuffix(strings.Repeat("y\n\n", dispatchbody.ItemBlocks), "\n\n")
	if err := dispatchbody.Check(reason); err != nil {
		t.Fatalf("the reason alone = %v, want Dispatch taking it", err)
	}
	if code, _ := backwardReasonRefusal(phase.Testing, phase.Implementing, claim.RoleTester, reason); code != "BACKWARD_REASON_TOO_LONG" {
		t.Fatalf("the reason's post refuses as %q, want BACKWARD_REASON_TOO_LONG", code)
	}
	shorter := strings.TrimSuffix(strings.Repeat("y\n\n", dispatchbody.ItemBlocks-1), "\n\n")
	if code, why := backwardReasonRefusal(phase.Testing, phase.Implementing, claim.RoleTester, shorter); code != "" {
		t.Fatalf("a reason one block shorter refuses as %q (%s), want it taken", code, why)
	}
}
