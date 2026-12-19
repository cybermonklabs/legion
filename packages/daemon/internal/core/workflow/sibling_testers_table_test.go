package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The attestation-head fence (containsAttestationHeads) holds only for a task that implements or
// merges: a task with no implementation has no head of its own to hold. The route is the copy's
// Cores/Workflow/Witnesses/SiblingTesters.lean, fact for fact: w implements; t and v test w, each
// needing only w; m needs t and v, and merges. Each tester completes at its own commit, and the
// engine answers each tester's read with its own head and w, with no attestation: key, as neither
// head holds the other's commit. Read for every task, the fence holds t and v passed forever, each
// waiting for the other's read head.
//
// What a read compares is not scoped: the loader gives ReadCompared from record.StoredPlan.ReadInputs
// (corerun/workflowcore/load.go readCompared), whose NeededAttestationHeads names the sibling's
// attestation head for a tester too, so each case writes ReadCompared as the loader gives it.

func siblingTesterTask(id, joined string) Task {
	return Task{ID: id, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "q", Attests: true}}, At: 1,
		State: TaskRunning, Needs: []string{"w"}, JoinedHead: joined, JoinedInputs: []Input{{Key: "w", Head: "hw"}},
		JoinAttempt: 1}
}

// siblingTestersStart is the copy's p0: w passed at hw, the read of its own head standing; each
// tester's run open in generation 3, its report owed; m not started.
func siblingTestersStart() State {
	return State{Issue: "L-7", Tree: "L-7", Generation: 3, Owner: "L-7/architect", Attests: true, MovedAt: 100,
		RunningAgentsKnown: true,
		Tasks: []Task{
			{ID: "w", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}}, At: 1,
				State: TaskPassed, PassedHead: "hw", JoinedHead: "hw", JoinedInputs: []Input{{Key: "head:w", Head: "hw"}},
				PullState: PullRequestOpen, PullHead: "hw", ReadComparedKnown: true},
			siblingTesterTask("t", "jt"), siblingTesterTask("v", "jv"),
			{ID: "m", Line: []LineStep{{Phase: Merging, Role: Merger, Claim: "merger"}}, Needs: []string{"t", "v"}},
		},
		Runs: []Run{{Task: "w", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "t", Place: 1, Role: Tester, Claim: "q", Entry: 2, Given: true},
			{Task: "v", Place: 1, Role: Tester, Claim: "q", Entry: 3, Given: true}},
		OpenRuns: []OpenRun{{Generation: 3, Task: "t", Place: 1, Role: Tester, Claim: "q", Entry: 2},
			{Generation: 3, Task: "v", Place: 1, Role: Tester, Claim: "q", Entry: 3}},
	}
}

// siblingTesterReport is a tester's completion of entry at its own commit, passing, with the
// ancestry read the completion route attaches.
func siblingTesterReport(id string, entry int64, commit string) Report {
	return Report{Key: id + "-1", Claim: "q", Role: Tester, Task: id, Generation: 3, Serving: 3, Entry: entry,
		Commit: commit, Verdict: VerdictPass, Summary: "tested", Body: "{}", Record: "rec-" + id, Version: 1,
		Session: "s-" + id,
		Read: AttestationRead{Task: id, Position: 1, Entry: entry, Attempt: 1, Head: commit,
			Inputs: []Input{{Key: "w", Head: "hw"}}}}
}

// siblingTestersClose is the close of a fact with no engine acts: Settle, then AgentAvailable.
func siblingTestersClose(s State, at core.Time) State {
	s, _ = Step(s, NewSettle(at))
	s, _ = Step(s, NewAgentAvailable(at, s.Generation))
	return s
}

func TestSiblingTestersFinish(t *testing.T) {
	t.Parallel()
	s, _ := Step(siblingTestersStart(), NewReport(200, siblingTesterReport("t", 2, "rt")))
	s = siblingTestersClose(s, 210)
	s, _ = Step(s, NewReport(220, siblingTesterReport("v", 3, "r")))
	s = siblingTestersClose(s, 230)
	if s.Tasks[0].State != TaskDone || s.Tasks[1].State != TaskPassed || s.Tasks[2].State != TaskPassed {
		t.Fatalf("after both reports: w %s, t %s, v %s; want w done, t and v passed", s.Tasks[0].State,
			s.Tasks[1].State, s.Tasks[2].State)
	}
	// The engine's answers of both reads: each tester's own head and w, in key order, no attestation:
	// key; and the inputs each read compared, w and the sibling's attestation head, as the loader gives
	// them.
	s.Tasks[1].JoinedInputs = []Input{{Key: "head:t", Head: "rt"}, {Key: "w", Head: "hw"}}
	s.Tasks[1].ReadCompared = []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "w", Head: "hw"}}
	s.Tasks[1].ReadComparedKnown = true
	s.Tasks[2].JoinedInputs = []Input{{Key: "head:v", Head: "r"}, {Key: "w", Head: "hw"}}
	s.Tasks[2].ReadCompared = []Input{{Key: "attestation:w:t:1", Head: "rt"}, {Key: "w", Head: "hw"}}
	s.Tasks[2].ReadComparedKnown = true
	for _, i := range []int{1, 2} {
		if !readStands(s, s.Tasks[i]) {
			t.Fatalf("%s's read does not stand for the inputs the loader gives it", s.Tasks[i].ID)
		}
	}
	s = siblingTestersClose(s, 300)
	for _, i := range []int{1, 2} {
		if s.Tasks[i].State != TaskDone {
			t.Errorf("the close after the reads left %s %s; want it done: a tester holds no sibling's head", s.Tasks[i].ID,
				s.Tasks[i].State)
		}
	}
	if !inputsDone(s.Tasks, s.Tasks[3]) {
		t.Errorf("m's needs are not done after the close; want its start ready")
	}
}

// TestAttestationHeadScope holds the fence's scope on the sheet's states, the copy's
// Witnesses/SiblingTesters.sD and ProgressStalls.sM: w implements and is done at hw; v tests w and
// is done; t passed, its join holding w at hw and its own head but no attestation:w:v:1, the head v
// read w at. In each case t's read stands for the inputs the loader gives it, the sibling's
// attestation head among them, so only the fence decides whether the close makes t done.
func TestAttestationHeadScope(t *testing.T) {
	t.Parallel()
	test := LineStep{Phase: Testing, Role: Tester, Claim: "q", Attests: true}
	w := Task{ID: "w", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}}, At: 1,
		State: TaskDone, PassedHead: "hw", JoinedHead: "hw", JoinedInputs: []Input{{Key: "head:w", Head: "hw"}}}
	v := Task{ID: "v", Line: []LineStep{test}, At: 1, State: TaskDone, Needs: []string{"w"}, PassedHead: "hv",
		JoinedHead: "hv", JoinedInputs: []Input{{Key: "head:v", Head: "hv"}, {Key: "w", Head: "hw"}}}
	evidence := []Attestation{
		{Task: "w", Attester: "t", Position: 1, Entry: 1, SourceHead: "hw", ReadHead: "rt", Verdict: VerdictPass},
		{Task: "w", Attester: "v", Position: 1, Entry: 2, SourceHead: "hw", ReadHead: "r", Verdict: VerdictPass}}
	for _, tc := range []struct {
		name string
		t    Task
		want TaskState
	}{
		{name: "a tester holds no sibling's head", want: TaskDone,
			t: Task{ID: "t", Line: []LineStep{test}, At: 1, State: TaskPassed, Needs: []string{"w"}, PassedHead: "h",
				JoinedHead: "h", JoinedInputs: []Input{{Key: "head:t", Head: "h"}, {Key: "w", Head: "hw"}},
				ReadCompared: []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "w", Head: "hw"}}, ReadComparedKnown: true}},
		{name: "the task that merges keeps the fence", want: TaskPassed,
			t: Task{ID: "t", Line: []LineStep{test, {Phase: Merging, Role: Merger, Claim: "merger"}}, At: 2,
				State: TaskPassed, Needs: []string{"w", "v"}, PassedHead: "h", JoinedHead: "h",
				JoinedInputs:      []Input{{Key: "head:t", Head: "h"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}},
				ReadCompared:      []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}},
				ReadComparedKnown: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := State{Attests: true, RunningAgentsKnown: true, Tasks: []Task{w, v, tc.t}, Evidence: evidence}
			if !readStands(s, s.Tasks[2]) {
				t.Fatalf("t's read does not stand for the inputs the loader gives it, the sibling's attestation head among them")
			}
			if got := siblingTestersClose(s, 5).Tasks[2].State; got != tc.want {
				t.Fatalf("the close left t %s; want %s", got, tc.want)
			}
		})
	}
}
