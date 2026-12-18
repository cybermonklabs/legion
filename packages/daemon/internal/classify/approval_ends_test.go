package classify

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnApprovalEndsWhenItsBaseChangesOrItIsDismissed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		base  string
		state string
		want  bool
	}{
		{"the approved head on its approved base", "main", "approved", true},
		{"the same head on another base", "release", "approved", false},
		{"the review was dismissed", "main", "dismissed", false},
		{"another reviewer requested changes", "main", "changes_requested", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var decision record.ReviewDecision
			if err := json.Unmarshal([]byte(`{"state":"`+tc.state+`","head":"approved","base":"main"}`), &decision); err != nil {
				t.Fatal(err)
			}
			pr := record.PullRequest{HeadSHA: "approved", Base: tc.base, ReviewDecision: &decision}
			if got := ApprovalStands(pr, "approved"); got != tc.want {
				t.Fatalf("approval of approved on main at head %s on %s after %s stands = %v, want %v", pr.HeadSHA, pr.Base, tc.state, got, tc.want)
			}
		})
	}
}
