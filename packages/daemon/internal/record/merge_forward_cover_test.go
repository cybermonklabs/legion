package record

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestEachMergeForwardCoverGoesOneWay(t *testing.T) {
	t.Parallel()
	for step, covered := range mergeForwardCovered {
		_, known := mergeForwardRoles[step]
		_, coveredKnown := mergeForwardRoles[covered]
		if !known || !coveredKnown || step == covered {
			t.Fatalf("%q covers %q, want distinct known steps", step, covered)
		}
		if !MergeForwardCovers(step, covered) || MergeForwardCovers(covered, step) {
			t.Fatalf("cover %s -> %s is not one-way", step, covered)
		}
	}
}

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
			t.Fatalf("%s covering %s says nothing of its additional duty", message.Step, message.Covers)
		}
	}
}

func TestAMergeForwardMessageCoversOnlyWhatTheCoverMapJoins(t *testing.T) {
	t.Parallel()
	joined := map[[2]MergeForwardStep]bool{{MergeForwardAsk, MergeForwardHold}: true, {MergeForwardReview, MergeForwardLanded}: true}
	message := map[MergeForwardStep]MergeForwardMessage{
		MergeForwardAsk:       {Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Testing, PullRequest: 42, Why: ConflictCheckNotGreen},
		MergeForwardHold:      {Role: claim.RoleTester, Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Testing, PullRequest: 42, Why: ConflictCheckNotGreen},
		MergeForwardLanded:    {Role: claim.RoleTester, Step: MergeForwardLanded, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Testing, PullRequest: 42},
		MergeForwardReview:    {Role: claim.RoleReviewer, Step: MergeForwardReview, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Testing, PullRequest: 42},
		MergeForwardWithdrawn: {Role: claim.RoleImplementer, Step: MergeForwardWithdrawn, Head: "c0de", Base: "main", Phase: phase.Merging, PullRequest: 42, Why: ConflictCheckNotGreen},
	}
	var steps []MergeForwardStep
	for step := range mergeForwardRoles {
		steps = append(steps, step)
	}
	slices.Sort(steps)
	if len(steps) != len(message) {
		t.Fatalf("roles list %v but proof has %d message fixtures", steps, len(message))
	}
	door := func(t *testing.T, payload MergeForwardMessage) (queued, read error) {
		t.Helper()
		_, queued = NewOutboxRow("LEGION-208", payload, time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC))
		stored, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		_, read = DecodeOutboxPayload(OutboxRow{ID: 80, Kind: OutboxKindMergeForward, Issue: "LEGION-208", Payload: stored})
		return queued, read
	}
	for _, step := range steps {
		bare, ok := message[step]
		if !ok {
			t.Fatalf("no fixture of %s", step)
		}
		if queued, read := door(t, bare); queued != nil || read != nil {
			t.Fatalf("invalid bare %s fixture: queued %v, read %v", step, queued, read)
		}
		for _, covered := range steps {
			t.Run(string(step)+" covers "+string(covered), func(t *testing.T) {
				t.Parallel()
				covering := bare
				covering.Covers = covered
				queued, read := door(t, covering)
				want := joined[[2]MergeForwardStep{step, covered}]
				if (queued == nil) != want || (read == nil) != want {
					t.Fatalf("%s covers %s: queued %v, read %v, want accepted %t", step, covered, queued, read, want)
				}
			})
		}
	}
}
