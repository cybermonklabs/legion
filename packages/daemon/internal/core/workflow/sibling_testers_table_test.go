package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The attestation-head fence (containsAttestationHeads) holds only for a task that implements or
// merges; the first such task after a tester is held to every head the tester's fence would ask.
// The route is the copy's Cores/Workflow/Witnesses/SiblingTesters.lean, fact for fact: w implements;
// t and v test w, each needing only w; m needs t and v, and merges. Each tester completes at its own
// commit, and the engine answers each tester's read with its own head and w, with no attestation:
// key, as neither head holds the other's commit. Read for every task, the fence holds t and v passed
// forever, each waiting for the other's read head.
//
// What a read compares is not scoped: the loader gives ReadCompared from record.StoredPlan.ReadInputs
// (corerun/workflowcore/load.go readCompared), whose NeededAttestationHeads names the sibling's
// attestation head for a tester too, so each case writes ReadCompared as the loader gives it.

func siblingTesterTask(id, joined string) Task {
	return Task{ID: id, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "q", Attests: true}}, At: 1,
		State: TaskRunning, Needs: []string{"w"}, JoinedHead: joined, JoinedInputs: []Input{{Key: "w", Head: "hw"}},
		AttestationTargets: []string{"w"},
		JoinAttempt:        1}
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

// completeButFence is every part of t's completion but the attestation-head fence (the copy's
// AttestHeadScope.CompleteButFence), so a case whose close turns on the fence alone shows it does.
func completeButFence(s State, t Task) bool {
	return inputsDone(s.Tasks, t) && joinedCurrent(s.Tasks, t) && taskAttested(s, t.ID) && attesterCovered(s, t) &&
		passedHeadCurrent(s, t)
}

func TestSiblingTestersFinish(t *testing.T) {
	t.Parallel()
	s, _ := Step(siblingTestersStart(), NewReport(200, siblingTesterReport("t", 2, "rt")))
	s = siblingTestersClose(s, 210)
	s, _ = Step(s, NewReport(220, siblingTesterReport("v", 3, "r")))
	s, effects := Step(s, NewSettle(230))
	s, _ = Step(s, NewAgentAvailable(230, s.Generation))
	var asked []string
	for _, e := range effects {
		if e.Kind == EffectReadInputs {
			asked = append(asked, e.Inputs.Task)
		}
	}
	if !slices.Equal(asked, []string{"t", "v"}) {
		t.Fatalf("the close after v's report asked the reads of %v; want t's and v's", asked)
	}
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
		if !completeButFence(s, s.Tasks[i]) {
			t.Fatalf("%s's completion lacks a part other than the fence", s.Tasks[i].ID)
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
// Witnesses/SiblingTesters.sD and Faults/SiblingHeadsWait.implCase: w implements and is done at hw;
// v tests w and is done; t passed, its join holding w at hw and its own head but no
// attestation:w:v:1, the head v read w at. In each case t's read stands for the inputs the loader
// gives it, the sibling's attestation head among them, and every other part of its completion holds,
// so only the fence decides whether the close makes t done. Each row that keeps t passed is paired
// with its holding state, t's join holding attestation:w:v:1, where the close makes t done. The task
// that merges, which the loader never gives as passed, is TestAttestationHeadScopeAtTheGate's.
func TestAttestationHeadScope(t *testing.T) {
	t.Parallel()
	test := LineStep{Phase: Testing, Role: Tester, Claim: "q", Attests: true}
	w := Task{ID: "w", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}}, At: 1,
		State: TaskDone, PassedHead: "hw", JoinedHead: "hw", JoinedInputs: []Input{{Key: "head:w", Head: "hw"}}}
	v := Task{ID: "v", Line: []LineStep{test}, At: 1, State: TaskDone, Needs: []string{"w"}, PassedHead: "hv",
		AttestationTargets: []string{"w"},
		JoinedHead:         "hv", JoinedInputs: []Input{{Key: "head:v", Head: "hv"}, {Key: "w", Head: "hw"}}}
	evidence := []Attestation{
		{Task: "w", Attester: "t", Position: 1, Entry: 1, SourceHead: "hw", ReadHead: "rt", Verdict: VerdictPass},
		{Task: "w", Attester: "v", Position: 1, Entry: 2, SourceHead: "hw", ReadHead: "r", Verdict: VerdictPass}}
	for _, tc := range []struct {
		name string
		task Task
		done bool
	}{
		{name: "a tester holds no sibling's head", done: true,
			task: Task{ID: "t", Line: []LineStep{test}, At: 1, State: TaskPassed, Needs: []string{"w"}, PassedHead: "h",
				AttestationTargets: []string{"w"},
				JoinedHead:         "h", JoinedInputs: []Input{{Key: "head:t", Head: "h"}, {Key: "w", Head: "hw"}},
				ReadCompared: []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "w", Head: "hw"}}, ReadComparedKnown: true}},
		{name: "a task that implements keeps the fence",
			task: Task{ID: "t", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}}, At: 1,
				State: TaskPassed, Needs: []string{"w"}, PassedHead: "h", JoinedHead: "h",
				JoinedInputs: []Input{{Key: "head:t", Head: "h"}, {Key: "w", Head: "hw"}},
				ReadCompared: []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "w", Head: "hw"}}, ReadComparedKnown: true}},
		// Once it has passed, a task that implements and is then reviewed stands at its review step,
		// which implements nothing: the scope reads every step of its line, not the one it stands at.
		{name: "a task that implements and is reviewed keeps the fence",
			task: Task{ID: "t", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true},
				{Phase: Reviewing, Role: Reviewer, Claim: "r"}}, At: 2,
				State: TaskPassed, Needs: []string{"w"}, PassedHead: "h", JoinedHead: "h",
				JoinedInputs: []Input{{Key: "head:t", Head: "h"}, {Key: "w", Head: "hw"}},
				ReadCompared: []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "w", Head: "hw"}}, ReadComparedKnown: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := State{Attests: true, RunningAgentsKnown: true, Tasks: []Task{w, v, tc.task}, Evidence: evidence}
			if !readStands(s, s.Tasks[2]) {
				t.Fatalf("t's read does not stand for the inputs the loader gives it, the sibling's attestation head among them")
			}
			if !completeButFence(s, s.Tasks[2]) {
				t.Fatalf("t's completion lacks a part other than the fence")
			}
			if got := siblingTestersClose(s, 5).Tasks[2].State; (got == TaskDone) != tc.done {
				t.Fatalf("the close left t %s; want it done: %v", got, tc.done)
			}
			if tc.done {
				return
			}
			held := tc.task
			held.JoinedInputs = append([]Input{{Key: "attestation:w:v:1", Head: "r"}}, tc.task.JoinedInputs...)
			h := State{Attests: true, RunningAgentsKnown: true, Tasks: []Task{w, v, held}, Evidence: evidence}
			if !readStands(h, h.Tasks[2]) || !completeButFence(h, h.Tasks[2]) {
				t.Fatalf("t's holding state changed a part of its completion other than the fence")
			}
			if got := siblingTestersClose(h, 5).Tasks[2].State; got != TaskDone {
				t.Fatalf("with attestation:w:v:1 in its join the close left t %s; want it done", got)
			}
		})
	}
}

// TestAttestationHeadScopeAtTheGate holds the fence where the task that merges reads it: its merge's
// gate. m tests w and then merges; it needs w and v, and waits for attestation at its test, its row
// there completed. v, which does not read m, read w at r. Without attestation:w:v:1 in m's join the
// settle leaves m waiting at its gate; with it, m moves into its merge. In both, m's read stands and
// every other part of its completion holds, so only the fence decides.
func TestAttestationHeadScopeAtTheGate(t *testing.T) {
	t.Parallel()
	test := LineStep{Phase: Testing, Role: Tester, Claim: "q", Attests: true}
	gate := func(joined []Input) State {
		return State{Attests: true, RunningAgentsKnown: true, Issue: "L-1", Generation: 1, Owner: "arch",
			Tasks: []Task{
				{ID: "w", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}}, At: 1,
					State: TaskDone, PassedHead: "hw", JoinedHead: "hw", JoinedInputs: []Input{{Key: "head:w", Head: "hw"}}},
				{ID: "v", Line: []LineStep{test}, At: 1, State: TaskDone, Needs: []string{"w"}, PassedHead: "hv",
					AttestationTargets: []string{"w"},
					JoinedHead:         "hv", JoinedInputs: []Input{{Key: "head:v", Head: "hv"}, {Key: "w", Head: "hw"}}},
				{ID: "m", Line: []LineStep{test, {Phase: Merging, Role: Merger, Claim: "merger"}}, At: 1,
					State: TaskRunning, Wait: WaitAttestation, Needs: []string{"w", "v"}, PassedHead: "h", JoinedHead: "h",
					AttestationTargets: []string{"w"},
					JoinedInputs:       joined,
					ReadCompared:       []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}},
					ReadComparedKnown:  true}},
			Evidence: []Attestation{
				{Task: "w", Attester: "m", Position: 1, Entry: 1, SourceHead: "hw", ReadHead: "h", Verdict: VerdictPass},
				{Task: "w", Attester: "v", Position: 1, Entry: 2, SourceHead: "hw", ReadHead: "r", Verdict: VerdictPass}},
			Rows: []Row{{Task: "m", Place: 1, Role: Tester, Completed: 1, Commit: "h"}},
			Runs: []Run{{Task: "m", Place: 1, Role: Tester, Claim: "q", Entry: 1, Given: true}},
		}
	}
	lacking := []Input{{Key: "head:m", Head: "h"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}}
	holding := append([]Input{{Key: "attestation:w:v:1", Head: "r"}}, lacking...)
	for _, tc := range []struct {
		name   string
		joined []Input
		at     int64
	}{
		{name: "without v's attestation head m waits at its gate", joined: lacking, at: 1},
		{name: "with v's attestation head m moves into its merge", joined: holding, at: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := gate(tc.joined)
			if !readStands(s, s.Tasks[2]) {
				t.Fatalf("m's read does not stand for the inputs the loader gives it")
			}
			if !completeButFence(s, s.Tasks[2]) {
				t.Fatalf("m's completion lacks a part other than the fence")
			}
			got, _ := Step(s, NewSettle(100))
			m := got.Tasks[2]
			if m.At != tc.at || tc.at == 1 && (m.State != TaskRunning || m.Wait != WaitAttestation) {
				t.Fatalf("the settle left m at %d, %s, wait %q; want it at %d (at its gate: running, waiting for attestation)",
					m.At, m.State, m.Wait, tc.at)
			}
		})
	}
}
