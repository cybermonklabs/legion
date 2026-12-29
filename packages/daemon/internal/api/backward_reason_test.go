package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestABackwardMoveWhosePostDispatchWouldRefuseIsRefused(t *testing.T) {
	t.Parallel()
	const decision = ":::ask{urgency=\"med\"}\nWhich table should the plan name?\n\n- users: the old one\n- accounts: the new one\n:::"
	for _, tc := range []struct {
		name, reason, code string
		want               []string
	}{
		{"a reason of as many blocks as Dispatch holds a body to",
			strings.TrimSuffix(strings.Repeat("y\n\n", dispatchbody.ItemBlocks), "\n\n"), "BACKWARD_REASON_TOO_LONG",
			[]string{"the reason makes a comment Dispatch refuses", "the move was not applied", "shorter reason"}},
		{"a reason whose canonical JSON exceeds one MiB", strings.Repeat(strings.Repeat("&", 30000)+"\n\n", 7), "BACKWARD_REASON_TOO_LONG", nil},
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

func TestABackwardReasonIsMeasuredAsItsPost(t *testing.T) {
	t.Parallel()
	reason := strings.TrimSuffix(strings.Repeat("y\n\n", dispatchbody.ItemBlocks), "\n\n")
	if err := dispatchbody.Check(reason); err != nil {
		t.Fatalf("the reason alone = %v, want Dispatch taking it", err)
	}
	if code, _ := backwardReasonRefusal(phase.Testing, phase.Implementing, claim.RoleTester, reason, "legion-daemon:LEGION"); code != "BACKWARD_REASON_TOO_LONG" {
		t.Fatalf("the reason's post refuses as %q, want BACKWARD_REASON_TOO_LONG", code)
	}
	shorter := strings.TrimSuffix(strings.Repeat("y\n\n", dispatchbody.ItemBlocks-1), "\n\n")
	if code, why := backwardReasonRefusal(phase.Testing, phase.Implementing, claim.RoleTester, shorter, "legion-daemon:LEGION"); code != "" {
		t.Fatalf("a reason one block shorter refuses as %q (%s), want it taken", code, why)
	}
}
