package record

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestCurrentWorkStartKeepsATodoRootRunning(t *testing.T) {
	const key = "LEGION-1"
	root := Issue{Key: key, Tree: key, Status: "todo", Phase: phase.Admitted, Generation: 2, HandedOver: true,
		WorkStart: &WorkStartMark{Generation: 2}}
	facts := LineFacts{Lifecycles: map[string]treelifecycle.Lifecycle{key: {Tree: key, Authority: treelifecycle.AuthorityWorkflow}}}
	if _, running := RunningRoots([]Issue{root}, facts)[key]; !running {
		t.Fatal("the tree stopped running when its root returned to todo after the owner completed its design")
	}
}

func TestPriorWorkStartDoesNotBypassRootPromotion(t *testing.T) {
	const key = "LEGION-1"
	for _, tc := range []struct {
		name, from string
		phase      phase.Phase
		members    bool
		slots      []Slot
	}{
		{name: "re-admitted", phase: phase.Admitted, members: true},
		{name: "carried from another tree", from: "LEGION-2", phase: phase.Implementing, slots: []Slot{{Issue: key}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := Issue{Key: key, Tree: key, Status: "todo", Phase: tc.phase, Generation: 2, HandedOver: true,
				WorkStart: &WorkStartMark{Generation: 1}, MembersOwed: tc.members, HandedOverFrom: tc.from}
			issues := []Issue{root}
			facts := LineFacts{Lifecycles: map[string]treelifecycle.Lifecycle{key: {Tree: key, Authority: treelifecycle.AuthorityWorkflow}}}
			line, _ := Waiting(issues, tc.slots, facts)
			if len(line) != 1 || line[0].Kind != LineQueuedRoot {
				t.Fatalf("line = %+v; want the root queued for promotion", line)
			}
			if _, running := RunningRoots(issues, facts)[key]; running {
				t.Fatal("the tree is running before its root is promoted")
			}
		})
	}
}

func TestFirstPhaseOrderUsesWorkStartOrCurrentAdmission(t *testing.T) {
	const first, resumed, readmitted = "LEGION-1", "LEGION-2", "LEGION-3"
	answer, start, admission := time.Unix(10, 0), time.Unix(20, 0), time.Unix(30, 0)
	issues := []Issue{
		{Key: first, Tree: first, Status: "todo", Phase: phase.Admitted, Generation: 1, HandedOver: true,
			WorkStart: &WorkStartMark{At: start, Generation: 1}},
		{Key: resumed, Tree: resumed, Status: "in_progress", Phase: phase.AwaitingPerson, Generation: 1,
			Awaiting: &Awaiting{AnsweredAt: &answer}},
		{Key: readmitted, Tree: readmitted, Status: "in_progress", Phase: phase.Admitted, Generation: 2, HandedOver: true,
			WorkStart: &WorkStartMark{At: time.Unix(1, 0), Generation: 1}},
	}
	facts := LineFacts{Lifecycles: map[string]treelifecycle.Lifecycle{
		first: {Tree: first, Authority: treelifecycle.AuthorityWorkflow}, readmitted: {Tree: readmitted, Authority: treelifecycle.AuthorityWorkflow},
	}}
	line, _ := Waiting(issues, []Slot{{Issue: first}, {Issue: resumed}, {Issue: readmitted, AdmittedAt: admission}}, facts)
	want := []struct {
		key  string
		kind LineKind
		at   time.Time
	}{
		{resumed, LineAnswered, answer}, {first, LineFirstPhase, start}, {readmitted, LineFirstPhase, admission},
	}
	if len(line) != len(want) {
		t.Fatalf("line = %+v; want answered root and both first phases", line)
	}
	for i, entry := range line {
		if w := want[i]; entry.Issue.Key != w.key || entry.Kind != w.kind || entry.Part != PartReturned || !entry.Since.Equal(w.at) {
			t.Errorf("line[%d] = %s (%v, %v) at %v; want %s (%v, returned) at %v",
				i, entry.Issue.Key, entry.Kind, entry.Part, entry.Since, w.key, w.kind, w.at)
		}
	}
}
