package sessions_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// release_kept of a volume whose newest work no good save covers tells the owner unsaved: (B9).
// Here the park saved vol-1, its release found unsaved work, and the final save found the pod gone
// and only vol-1 kept: the Manifest of the older save does not cover that work. releaseKept tells
// unsaved: only while the Manifest is empty, so today it tells nothing.
func TestReleaseKeptAfterOlderSaveTellsUnsaved(t *testing.T) {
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
	step(sessions.NewReleased(5, sessions.Released{Effect: s.Issues[0].Op.Effect, Outcome: sessions.ReleaseUnsaved}))
	step(sessions.NewSaved(6, sessions.Saved{Effect: s.Issues[0].Op.Effect, Moved: true, Live: sessions.Target{Volume: "vol-1"}}))
	if is := s.Issues[0]; is.PodUID != "" || is.Volume != "vol-1" || is.Op.Phase != sessions.PhaseDraining || len(is.Op.Manifest) == 0 {
		t.Fatalf("after the final save found only vol-1: %+v, want the park draining, vol-1 kept, the older Manifest held", is)
	}
	fx := step(sessions.NewReleaseKept(7, issue, "INFRA-1/architect"))
	released := false
	var notices []string
	for _, e := range fx {
		switch e.Kind {
		case sessions.EffectReleasePod:
			released = released || e.PodWork.Target.Volume == "vol-1"
		case sessions.EffectTell:
			notices = append(notices, e.Tell.Notice)
		}
	}
	if !released {
		t.Fatal("release_kept did not release vol-1")
	}
	if !slices.Contains(notices, "unsaved:"+issue+":1") {
		t.Errorf("vol-1 was released with work no good save covered and the owner told %q, want unsaved:%s:1", notices, issue)
	}
}
