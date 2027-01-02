package api

import (
	"testing"
)

func TestHandoffCompleteRequestRatedGolden(t *testing.T) {
	t.Parallel()
	golden(t, "handoff-complete-request-rated.json", HandoffCompleteRequest{
		GrantID: "grant-for-one-command", Summary: "Retro done.", Commit: "c0ffee5a1d2b3c4d5e6f708192a3b4c5d6e7f809",
		PlanRating: new(3), PlanReason: new("The tester found the bug the plan had left out."),
	})
}
