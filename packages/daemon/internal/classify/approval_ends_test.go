package classify

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A decision an earlier release stored holds the base it was given on. That base decides nothing
// now: a change of the base branch is a reset the daemon stores when it happens (workflow's
// retargetApproval), so the approval is yes or no as its state and reset say, on any base.
func TestAnApprovalAnEarlierReleaseStoredWithItsBaseIsYesOrNoByItsState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		base  string
		state string
		want  bool
	}{
		{"an approval, on the base it named", "main", "approved", true},
		{"an approval, on another base", "release", "approved", true},
		{"a dismissed review", "main", "dismissed", false},
		{"a request for changes", "main", "changes_requested", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var decision record.ReviewDecision
			if err := json.Unmarshal([]byte(`{"state":"`+tc.state+`","head":"approved","base":"main"}`), &decision); err != nil {
				t.Fatal(err)
			}
			pr := record.PullRequest{HeadSHA: "approved", Base: tc.base, ReviewDecision: &decision}
			if got := ApprovalStands(pr); got != tc.want {
				t.Fatalf("a stored %s decision of approved on main at head %s on %s stands = %v, want %v", tc.state, pr.HeadSHA, pr.Base, got, tc.want)
			}
		})
	}
}
