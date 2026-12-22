package workflow

import (
	"slices"
	"testing"
)

// At implementing, the implementing gate moves on only at a change of the pull request: main raised
// the gate's event at opened, reopened, synchronize, merge and close (S1). S3 raises the widened
// pull_request event in every phase, so the facts only the review round reads reach the core at
// implementing too: GitHub's merge-state answer (CauseMergeState), a failed read of it
// (CauseMergeStateUnread), a change of the draft flag alone (CauseDraft) and a push to the branch,
// which records only the head on its way (CausePush). None of them is the gate's event, so the
// completion held at h2 stays held while the pull request stands open at h2. The control: the gate's
// own event (no cause) and an opened or a synchronize at h2 (summary "a push") move the completion on
// to the next step.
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
		{CausePush, false},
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

// Where no review round stands (at the merge, no step running again there), a fact only the round
// reads changes nothing: GitHub's merge-state answer, a failed read of it, a change of the draft
// flag alone and a push to the branch tell nobody, the merger among them, as main's engine raised
// the core no event there.
// The control: a change of the pull request (a synchronize at the same head, summary "a push") at
// the same state tells the merger the head it may merge, which it was never told.
//
// The fault it catches is a merge-state read of a merging head that tells the merger
// (TestABasePushOrAStartReadReadsAMergingHeadOnce: "the reads moved nothing").
func TestARoundOnlyFactWhereNoRoundStandsChangesNothing(t *testing.T) {
	t.Parallel()
	start := with(abAtMerge(abYes("h2")), func(s *State) { s.PullRequest.MergerTold = "" })
	for _, cause := range []string{CauseMergeState, CauseMergeStateUnread, CauseDraft, CausePush} {
		if _, effects := Step(start, NewPullRequest(400, PullRequestEvent{Task: "a", PullRequest: start.PullRequest, Cause: cause})); len(effects) != 0 {
			t.Errorf("cause %q at the merge emitted\n%s\nwant nothing: no round stands there", cause, encoded(effects))
		}
	}
	_, effects := Step(start, NewPullRequest(400, PullRequestEvent{Task: "a", PullRequest: start.PullRequest, Cause: "a push"}))
	if !slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectRoleMessage && e.Message.Role == Merger }) {
		t.Errorf("a push at the merge emitted\n%s\nwant the merger told the head it may merge (the control)", encoded(effects))
	}
}
