package workflow

import "testing"

// At implementing, the implementing gate moves on only at a change of the pull request: main raised
// the gate's event at opened, reopened, synchronize, merge and close (S1). S3 raises the widened
// pull_request event in every phase, so the facts only the review round reads reach the core at
// implementing too: GitHub's merge-state answer (CauseMergeState), a failed read of it
// (CauseMergeStateUnread), and a change of the draft flag alone (CauseDraft). None of them is the
// gate's event, so the completion held at h2 stays held while the pull request stands open at h2.
// The control: the gate's own event (no cause) and a push at h2 move the completion on to the next
// step.
//
// The fault it catches is roundEvent's routing of every cause but a review to the gate, under which
// a daemon's start read of the merge state moved a held implementer on to testing
// (TestTheReadRecordsAnOpenPullRequestWhoseOpenedHasNotArrived).
func TestARoundOnlyFactAtImplementingIsNoGateEvent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		cause string
		moves bool
	}{
		{CauseMergeState, false},
		{CauseMergeStateUnread, false},
		{CauseDraft, false},
		{"", true},
		{"a push", true},
	} {
		start := held()
		got, effects := Step(start, NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: heldPullRequest("h2"), Tells: true, Cause: c.cause}))
		if moved := got.Tasks[0].At != start.Tasks[0].At; moved != c.moves {
			t.Errorf("cause %q at implementing: task a is at %d from %d, emitting\n%s\nwant moved %v", c.cause, got.Tasks[0].At, start.Tasks[0].At,
				encoded(effects), c.moves)
		}
		if !c.moves && len(effects) != 0 {
			t.Errorf("cause %q at implementing emitted\n%s\nwant nothing: only the review round reads it", c.cause, encoded(effects))
		}
	}
}
