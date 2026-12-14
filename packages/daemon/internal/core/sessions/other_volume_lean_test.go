package sessions_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// A good save covers the volume it saved and no other (B9): once a park saved its pod's volume and
// releases it, a release result that finds only another volume, which no save covered, keeps that
// volume. recapture reads "a good save covered the work" from the operation's phase alone, so today
// it releases the other volume. The Lean copy's Faults/B9OtherVolume refutes kept_volume_kept on the
// same events.
func TestGoodSaveOfOneVolumeReleasesNoOtherVolume(t *testing.T) {
	t.Parallel()
	const issue = "INFRA-1"
	l := sessions.Defaults()
	var s sessions.State
	step := func(e sessions.Event) []sessions.Effect {
		var fx []sessions.Effect
		s, fx = sessions.Step(l, s, e)
		return fx
	}
	step(sessions.NewIssueFacts(1, sessions.IssueFacts{Issue: issue, Status: sessions.Workflow, Rank: 1, Pod: "pod-1"}))
	step(sessions.NewPodSeen(1, sessions.PodSeen{Issue: issue, Pod: "pod-1", PodUID: "uid-1", Volume: "vol-1"}))
	step(sessions.NewAdmitted(2, issue, 7))
	step(sessions.NewIssueFacts(3, sessions.IssueFacts{Issue: issue, Status: sessions.Backlog, Rank: 1, Pod: "pod-1"}))
	step(sessions.NewSaved(4, sessions.Saved{Effect: s.Issues[0].Op.Effect, OK: true,
		Manifest: []sessions.SavedCopy{{Copy: "c1", Ref: "refs/legion/c1", Commit: "abc"}}}))
	if op := s.Issues[0].Op; op.Phase != sessions.PhaseReleasing || op.Target.Volume != "vol-1" {
		t.Fatalf("after the good save of vol-1 the park is %s with target %+v, want releasing vol-1", op.Phase, op.Target)
	}
	fx := step(sessions.NewReleased(5, sessions.Released{Effect: s.Issues[0].Op.Effect, Outcome: sessions.ReleaseMoved,
		Live: sessions.Target{Volume: "vol-2"}}))
	for _, e := range fx {
		if e.Kind == sessions.EffectReleasePod && e.PodWork.Target.Volume == "vol-2" {
			t.Errorf("vol-2, which no good save covered, was released: %+v", e.PodWork)
		}
	}
}
