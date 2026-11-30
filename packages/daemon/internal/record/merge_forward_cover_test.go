package record

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Each cover of a merge forward (mergeForwardCovered) joins two steps of a merge forward and goes
// one way, so of two messages of one event whose recipients one claim holds, one is the covering
// message, whichever of them its sender addresses first, and the claim gets that one alone
// (workflow's addressMergeForward). A cover named both ways would leave the message the claim keeps
// to the order the sender addressed the two in. The fault it holds off was planted once, the cover
// map naming the hold as covering the ask too, and the test failed on it.
func TestEachMergeForwardCoverGoesOneWay(t *testing.T) {
	t.Parallel()
	for step, covered := range mergeForwardCovered {
		_, known := mergeForwardRoles[step]
		_, coveredKnown := mergeForwardRoles[covered]
		if !known || !coveredKnown || step == covered {
			t.Fatalf("%q covers %q, want two steps of a merge forward (%v)", step, covered, mergeForwardRoles)
		}
		if !MergeForwardCovers(step, covered) || MergeForwardCovers(covered, step) {
			t.Fatalf("MergeForwardCovers(%s, %s) is not the one way the cover goes", step, covered)
		}
	}
}

// A message that covers another is the one message its claim gets for the event, so it carries
// what the one it covers asked: the review that covers the landed tells the reviewer, which also
// works the step the issue stands at, to go on with that step at the new head after its review, the
// one thing only the landed said; and the ask that covers the hold tells the agent asked, which also
// works that step, that the step waits for the merge. So each covering message's text is another
// than the same message's with no cover, and its cover is the one field that makes it so. The words
// are not compared: they are the agent's to read.
func TestACoveringMergeForwardMessageSaysWhatItCovers(t *testing.T) {
	t.Parallel()
	pr := PullRequest{Repo: "sjawhar/legion", MergeForward: &MergeForward{Head: "c0de", Base: "main", Phase: phase.Accepting, Landed: "d00d"}}
	for _, message := range []MergeForwardMessage{
		{Role: claim.RoleReviewer, Step: MergeForwardReview, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Accepting, PullRequest: 42, Covers: MergeForwardLanded},
		{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Reviewing, PullRequest: 42, Why: ConflictCheckNotGreen, Covers: MergeForwardHold},
	} {
		bare := message
		bare.Covers = ""
		if message.Message("LEGION-208", pr) == bare.Message("LEGION-208", pr) {
			t.Fatalf("the %s that covers a %s sends the text of the %s that covers nothing, want it to say what it covers", message.Step, message.Covers, message.Step)
		}
	}
}

// The outbox takes a merge-forward message only with a cover the cover map joins
// (mergeForwardCovered): the ask that covers the hold, and the review that covers the landed. The
// test walks every pair of the steps mergeForwardRoles lists and queues each step's message with
// each step as its cover, through both doors a row passes, NewOutboxRow where it is queued and
// DecodeOutboxPayload where a stored row is read: each joined pair is taken, and every other pair
// is refused at both. So an ask that covers a landed, a review or an ask is refused, a review that
// covers a hold, an ask or a review is refused, and a hold, a landed or a withdrawal that covers any
// step is refused. The pairs taken are written out here, not read from the map, so a map that
// joins another pair fails the test as a validator that reads no cover does. Each step's message
// with no cover is taken first, so a refusal is the cover's and not the fixture's.
func TestAMergeForwardMessageCoversOnlyWhatTheCoverMapJoins(t *testing.T) {
	t.Parallel()
	joined := map[[2]MergeForwardStep]bool{
		{MergeForwardAsk, MergeForwardHold}:      true,
		{MergeForwardReview, MergeForwardLanded}: true,
	}
	message := map[MergeForwardStep]MergeForwardMessage{
		MergeForwardAsk: {Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Testing, PullRequest: 42,
			Why: ConflictCheckNotGreen},
		MergeForwardHold: {Role: claim.RoleTester, Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Testing, PullRequest: 42,
			Why: ConflictCheckNotGreen},
		MergeForwardLanded: {Role: claim.RoleTester, Step: MergeForwardLanded, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Testing,
			PullRequest: 42},
		MergeForwardReview: {Role: claim.RoleReviewer, Step: MergeForwardReview, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Testing,
			PullRequest: 42},
		MergeForwardWithdrawn: {Role: claim.RoleImplementer, Step: MergeForwardWithdrawn, Head: "c0de", Base: "main", Phase: phase.Merging,
			PullRequest: 42, Why: ConflictCheckNotGreen},
	}
	var steps []MergeForwardStep
	for step := range mergeForwardRoles {
		steps = append(steps, step)
	}
	slices.Sort(steps)
	if len(steps) != len(message) {
		t.Fatalf("mergeForwardRoles lists the steps %v, and this test holds a message of %d: give each step its message", steps, len(message))
	}
	queuedAt := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
	// door is each way a merge-forward row is judged: queued, and read back as the store holds it.
	door := func(t *testing.T, payload MergeForwardMessage) (queued, read error) {
		t.Helper()
		_, queued = NewOutboxRow("LEGION-208", payload, queuedAt)
		stored, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encode %+v: %v", payload, err)
		}
		_, read = DecodeOutboxPayload(OutboxRow{ID: 80, Kind: OutboxKindMergeForward, Issue: "LEGION-208", Payload: stored})
		return queued, read
	}
	for _, step := range steps {
		bare, ok := message[step]
		if !ok {
			t.Fatalf("this test holds no message of the step %q that mergeForwardRoles lists", step)
		}
		if queued, read := door(t, bare); queued != nil || read != nil {
			t.Fatalf("the %s that covers nothing is refused (queued: %v; read: %v), want it taken: the fixture is wrong", step, queued, read)
		}
		for _, covered := range steps {
			t.Run(string(step)+" covers "+string(covered), func(t *testing.T) {
				t.Parallel()
				covering := bare
				covering.Covers = covered
				queued, read := door(t, covering)
				want := joined[[2]MergeForwardStep{step, covered}]
				if (queued == nil) != want || (read == nil) != want {
					t.Fatalf("a %s that covers a %s: queued refused %v, read refused %v; want it taken %t at both", step, covered, queued, read, want)
				}
			})
		}
	}
}
