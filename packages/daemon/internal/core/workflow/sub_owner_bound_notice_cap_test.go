package workflow

import (
	"reflect"
	"testing"
)

func TestSubOwnerNoticesReadyBoundPartInTheReturningSettle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		bound       bool
		wantNotices int
	}{
		{name: "bound ready child", bound: true, wantNotices: 1},
		{name: "ordinary child control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := State{Issue: "LEG-7", Tree: "LEG-7", Generation: 3, Attests: true}
			group := Task{ID: "f", At: 1, State: TaskRunning, Wait: WaitAttestation, PassedHead: "f-head", JoinedHead: "f-head",
				Line: []LineStep{{Phase: StepPhase, Role: SubOwner, Claim: "group-owner"}}}
			child := Task{ID: "p", PartOf: "f", At: 1, State: TaskPassed, PassedHeadOnMain: true, Needs: []string{"f"},
				PassedHead: "p-head", JoinedHead: "p-head", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "tester", Attests: true}}}
			if tc.bound {
				child.Bound = BoundPart{Task: "p", Child: "LEG-8", ReportRevision: 1}
				child.BoundReady = true
				child.BoundHeads = []Input{{Key: "repo", Head: "child-head"}}
			}
			s.Tasks = []Task{group, child}
			s.Rows = []Row{{Task: "f", Place: 1, Role: SubOwner, Completed: 100, Commit: "f-head", Record: "rec-f", Verdict: VerdictPass}}
			parts, _, ready := partsOf(s.Tasks, group.ID)
			if !ready {
				t.Fatal("the completed group report must initially have a ready part")
			}
			s.Told = []Told{{Kind: KeptPartsReport, Key: partsReportVisit(s, group) + partFence(parts)}}

			settled, effects := Step(s, NewSettle(300))
			if f, p := settled.Tasks[0], settled.Tasks[1]; f.Pass != 1 || f.State != TaskRunning || p.Pass != 1 {
				t.Fatalf("first settle did not advance f, rejoin p and return f once: f is %s at pass %d, p at pass %d", f.State, f.Pass, p.Pass)
			}
			if notices := partsNotices(effects); len(notices) != tc.wantNotices || (len(notices) > 0 && notices[0].Task != group.ID) {
				t.Fatalf("first settle parts-done notices = %+v, want %d for %s after its return", notices, tc.wantNotices, group.ID)
			}
			if again, effects := Step(settled, NewSettle(300)); !reflect.DeepEqual(again, settled) || len(effects) != 0 {
				t.Fatalf("second settle changed state or emitted effects: changed=%t, effects=%+v", !reflect.DeepEqual(again, settled), effects)
			}
		})
	}
}
