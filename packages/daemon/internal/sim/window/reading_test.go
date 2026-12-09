package window

import "testing"

// A pull request stands on its last pushed head at or before the work's moment. Two pushes in
// one instant keep their recorded order, and reading a later moment does not consume an
// earlier head: simulated work can move back to an earlier part of the record.
func TestAPullHeadFollowsTheLastPushAtItsMoment(t *testing.T) {
	t.Parallel()
	pull := PullRequest{Heads: []PRHead{
		{SHA: "a1", At: at(t, "2001-03-05T10:00:00Z")},
		{SHA: "a2", At: at(t, "2001-03-05T11:00:00Z")},
		{SHA: "a3", At: at(t, "2001-03-05T11:00:00Z")},
		{SHA: "a4", At: at(t, "2001-03-05T12:00:00Z")},
	}}
	for _, row := range []struct{ moment, head string }{
		{moment: "2001-03-05T09:59:59Z", head: ""},
		{moment: "2001-03-05T10:00:00Z", head: "a1"},
		{moment: "2001-03-05T10:59:59.999999999Z", head: "a1"},
		{moment: "2001-03-05T11:00:00Z", head: "a3"},
		{moment: "2001-03-05T13:00:00Z", head: "a4"},
		{moment: "2001-03-05T10:30:00Z", head: "a1"},
	} {
		if got := pull.HeadAt(at(t, row.moment)); got != row.head {
			t.Errorf("the head at %s is %q; want %q", row.moment, got, row.head)
		}
	}
	if got := (PullRequest{}).HeadAt(at(t, "2001-03-05T10:00:00Z")); got != "" {
		t.Errorf("a pull with no pushes has head %q; want none", got)
	}
}
