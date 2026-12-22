package workflow

import (
	"slices"
	"strings"
	"testing"
)

// The passed case is ProgressStalls.sM; the production loader refuses a passed merge.
// The gate case has the same read at the merge's attestation wait. The read
// compared v's pass of w at r but did not find r in t's head.
func TestMergeMissingAttestationHeadRejoins(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true}
	merge := LineStep{Phase: Merging, Role: Merger, Claim: "m"}
	for _, tc := range []struct {
		name  string
		state TaskState
		wait  string
		at    int64
	}{
		{name: "passed", state: TaskPassed, at: 2},
		{name: "gate", state: TaskRunning, wait: WaitAttestation, at: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := Task{ID: "t", Line: []LineStep{test, merge}, At: tc.at, State: tc.state, Wait: tc.wait,
				Needs: []string{"w", "v"}, PassedHead: "h", JoinedHead: "h",
				JoinedInputs: []Input{{Key: "head:t", Head: "h"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}},
				ReadCompared: []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}}, ReadComparedKnown: true}
			s := State{Attests: true, RunningAgentsKnown: true, Tasks: []Task{
				{ID: "w", Line: []LineStep{impl}, At: 1, State: TaskDone, PassedHead: "hw", JoinedHead: "hw", JoinedInputs: []Input{{Key: "head:w", Head: "hw"}}},
				{ID: "v", Line: []LineStep{test}, At: 1, State: TaskDone, Needs: []string{"w"}, PassedHead: "hv", JoinedHead: "hv", JoinedInputs: []Input{{Key: "head:v", Head: "hv"}, {Key: "w", Head: "hw"}}},
				m,
			}, Evidence: []Attestation{
				{Task: "w", Attester: "t", Position: 1, Entry: 1, SourceHead: "hw", ReadHead: "rt", Verdict: VerdictPass},
				{Task: "w", Attester: "v", Position: 1, Entry: 2, SourceHead: "hw", ReadHead: "r", Verdict: VerdictPass},
			}}
			if !readStands(s, m) || containsAttestationHeads(s, m) || !joinedCurrent(s.Tasks, m) {
				t.Fatalf("fixture does not have a standing current join that lacks the attestation head")
			}
			got, effects := Step(s, NewSettle(5))
			task := got.Tasks[2]
			if tc.state == TaskPassed {
				if task.State != TaskPassed || task.Wait != "" || task.At != 2 || task.Pass != 0 ||
					task.JoinAttempt != 0 || len(effects) != 0 {
					t.Fatalf("passed merge witness changed: task = %+v; effects = %+v", task, effects)
				}
				return
			}
			if task.State != TaskRunning || task.Wait != WaitJoin || task.At != 1 || task.Pass != 1 || task.JoinAttempt != 1 ||
				!slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "t" && e.Join.Attempt == 1 }) {
				t.Fatalf("missing attestation head: task = %+v; effects = %+v; want t rejoined at its tester", task, effects)
			}
			join := effects[slices.IndexFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "t" })].Join
			if headOf(join.Snapshot, gateNeedPrefix+"attestation:w:v:1") != "r" {
				t.Fatalf("the queued rejoin does not capture the attestation head: %+v", join.Snapshot)
			}
			task.GateSnapshot = join.Snapshot
			inputs, ready := joinInputs(got.Tasks, task)
			if !ready || headOf(inputs, "attestation:w:v:1") != "r" {
				t.Fatalf("the captured rejoin's inputs are %+v (ready %t), want attestation:w:v:1=r", inputs, ready)
			}
			if !strings.Contains(join.Reason, "attestation:w:v:1=r") {
				t.Fatalf("the rejoined tester's reason omits the attestation head: %q", join.Reason)
			}
		})
	}
}

func TestARepeatedMissingGateHeadTellsTheOwnerUntilInputsChange(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true}
	merge := LineStep{Phase: Merging, Role: Merger, Claim: "m"}
	s := State{Issue: "LEG-7", Generation: 3, Owner: "LEG-7/architect", Attests: true, RunningAgentsKnown: true,
		Tasks: []Task{
			{ID: "w", Line: []LineStep{impl}, At: 1, State: TaskDone, PassedHead: "hw", JoinedHead: "hw",
				JoinedInputs: []Input{{Key: "head:w", Head: "hw"}}, ReadComparedKnown: true},
			{ID: "v", Line: []LineStep{test, test}, At: 2, State: TaskDone, Needs: []string{"w"}, PassedHead: "hv", JoinedHead: "hv",
				JoinedInputs: []Input{{Key: "head:v", Head: "hv"}, {Key: "w", Head: "hw"}}, ReadCompared: []Input{{Key: "w", Head: "hw"}}, ReadComparedKnown: true},
			{ID: "t", Line: []LineStep{test, merge}, At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"w", "v"},
				PassedHead: "h", JoinedHead: "h", JoinedInputs: []Input{{Key: "head:t", Head: "h"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}},
				ReadCompared: []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "attestation:w:v:2", Head: "r-extra"},
					{Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}}, ReadComparedKnown: true},
		},
		Evidence: []Attestation{
			{Task: "w", Attester: "v", Position: 1, Entry: 1, SourceHead: "hw", ReadHead: "r", Verdict: VerdictPass},
			{Task: "w", Attester: "v", Position: 2, Entry: 1, SourceHead: "hw", ReadHead: "r-extra", Verdict: VerdictPass}}}
	first, firstEffects := Step(s, NewSettle(5))
	if !slices.ContainsFunc(firstEffects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "t" }) {
		t.Fatalf("the first missing-head read did not rejoin: %+v", firstEffects)
	}
	join := firstEffects[slices.IndexFunc(firstEffects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "t" })].Join
	first.Tasks[2].GateSnapshot = join.Snapshot
	// The join conflicts, and the tester's new completion reads the same head.
	first.Tasks[2].Wait = WaitAttestation
	first.Tasks[2].JoinBlocked = true
	first.Rows = putRow(first.Rows, Row{Task: "t", Place: 1, Role: Tester, Commit: "h", Verdict: VerdictPass, Completed: 6})
	stopped, effects := Step(first, NewSettle(7))
	if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin }) ||
		!slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectNotice && e.Notice.To == s.Owner && e.Notice.Kind == "task-join-failed" &&
				strings.Contains(e.Notice.Why, "attestation:w:v:1=r") &&
				strings.Contains(e.Notice.Why, "attestation:w:v:2=r-extra")
		}) {
		t.Fatalf("the unchanged conflict must tell the owner, not rejoin again: %+v", effects)
	}
	_, replay := Step(stopped, NewSettle(8))
	if slices.ContainsFunc(replay, func(e Effect) bool { return e.Kind == EffectJoin || e.Kind == EffectNotice }) {
		t.Fatalf("the same settled state repeated a join or notice: %+v", replay)
	}
	nextGeneration := clone(stopped)
	nextGeneration.Generation++
	_, generationEffects := Step(nextGeneration, NewSettle(9))
	if !slices.ContainsFunc(generationEffects, func(e Effect) bool {
		return e.Kind == EffectJoin && e.Join.Task == "t" && headOf(e.Join.Snapshot, gateJoinGeneration) == "4"
	}) {
		t.Fatalf("a new generation did not permit a fresh rejoin: %+v", generationEffects)
	}
	changed := clone(stopped)
	changed.Evidence[0].ReadHead = "r2"
	changed.Tasks[2].ReadCompared[0].Head = "r2"
	_, changedEffects := Step(changed, NewSettle(9))
	if !slices.ContainsFunc(changedEffects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "t" }) {
		t.Fatalf("the changed attestation head did not permit a new rejoin: %+v", changedEffects)
	}
}

func TestChangedAttestationDoesNotRequireOldGateSnapshotCoverage(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true}
	m := Task{ID: "t", Line: []LineStep{test, {Phase: Merging, Role: Merger}}, At: 1,
		State: TaskRunning, Wait: WaitAttestation, Needs: []string{"w", "v"}, JoinedHead: "h",
		JoinedInputs: []Input{{Key: "attestation:w:v:1", Head: "new"}, {Key: "head:t", Head: "h"},
			{Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}},
		GateSnapshot: []Input{{Key: gateNeedPrefix + "attestation:w:v:1", Head: "old"}},
		ReadCompared: []Input{{Key: "attestation:w:v:1", Head: "new"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}},
		ReadComparedKnown: true}
	s := State{Attests: true, Tasks: []Task{
		{ID: "w", Line: []LineStep{impl}, At: 1, State: TaskDone, PassedHead: "hw", JoinedHead: "hw"},
		{ID: "v", Line: []LineStep{test}, At: 1, State: TaskDone, Needs: []string{"w"}, PassedHead: "hv", JoinedHead: "hv"},
		m,
	}, Evidence: []Attestation{{Task: "w", Attester: "v", Position: 1, Entry: 2, SourceHead: "hw", ReadHead: "new", Verdict: VerdictPass}}}
	inputs, ready := joinInputs(s.Tasks, m)
	if !ready || headOf(inputs, "attestation:w:v:1") != "old" {
		t.Fatalf("the captured join must still use the old snapshot: %+v (ready %t)", inputs, ready)
	}
	if !readStands(s, m) || !containsAttestationHeads(s, m) {
		t.Fatal("the fixture must read and hold the new attestation head")
	}
	if !joinedCurrent(s.Tasks, m) {
		t.Fatal("the old gate snapshot incorrectly invalidates current work")
	}
}

func TestAnUnreadableGateWithNoAttestationHeadsTellsTheOwner(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true}
	s := State{Issue: "LEG-7", Generation: 3, Owner: "LEG-7/architect", Attests: true, RunningAgentsKnown: true,
		Tasks: []Task{
			{ID: "w", Line: []LineStep{impl}, At: 1, State: TaskDone, PassedHead: "hw", JoinedHead: "hw"},
			{ID: "t", Line: []LineStep{test, {Phase: Merging, Role: Merger}}, At: 1,
				State: TaskRunning, Wait: WaitAttestation, Needs: []string{"w"}, JoinedHead: "h",
				JoinedInputs: []Input{{Key: "w", Head: "hw"}},
				GateSnapshot: []Input{{Key: gateJoinGeneration, Head: "3"}, {Key: gateJoinHead, Head: "h"},
					{Key: gateJoinPrefix + "w", Head: "hw"}}},
		}}
	if !unreadable(s, s.Tasks[1]) || !gateSnapshotSame(s, s.Tasks[1]) {
		t.Fatal("fixture must be unreadable with the same captured inputs and no attestation heads")
	}
	_, effects := Step(s, NewSettle(5))
	const want = "task t of LEG-7 has no current ancestry read after its join. Check its inputs or stop the task."
	if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin }) ||
		!slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectNotice && e.Notice.To == s.Owner && e.Notice.Kind == "task-join-failed" &&
				e.Notice.Why == want && !strings.Contains(e.Notice.Why, "attestation:")
		}) {
		t.Fatalf("the owner must be told the gate is unreadable, with no head named: %+v", effects)
	}
}

func TestGateReadOfCurrentWorkHasANextMove(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true}
	for _, tc := range []struct {
		name    string
		covered bool
		moved   bool
		blocked bool
	}{
		{name: "standing read lacks current work"},
		{name: "standing read lacks work after a join conflict", blocked: true},
		{name: "standing read holds current work", covered: true},
		{name: "input moved since the read", moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			head := "hw"
			if tc.moved {
				head = "hw2"
			}
			gate := Task{ID: "t", Line: []LineStep{test, {Phase: Merging, Role: Merger}}, At: 1,
				State: TaskRunning, Wait: WaitAttestation, Needs: []string{"w"}, JoinedHead: "h", JoinBlocked: tc.blocked,
				JoinedInputs: []Input{{Key: "head:t", Head: "h"}}, ReadComparedKnown: true,
				ReadCompared: []Input{{Key: "w", Head: "hw"}},
				GateSnapshot: []Input{{Key: gateJoinGeneration, Head: "3"}, {Key: gateJoinHead, Head: "h"},
					{Key: gateJoinPrefix + "w", Head: head}}}
			if tc.covered {
				gate.JoinedInputs = append(gate.JoinedInputs, Input{Key: "w", Head: head})
			}
			s := State{Issue: "LEG-7", Generation: 3, Owner: "LEG-7/architect", Attests: true, RunningAgentsKnown: true,
				Tasks: []Task{{ID: "w", Line: []LineStep{impl}, At: 1, State: TaskDone, PassedHead: head, JoinedHead: head}, gate},
				Runs: []Run{{Task: "t", Place: 1, Role: Tester, Entry: 1}},
				Rows: []Row{{Task: "t", Place: 1, Role: Tester, Commit: "h", Verdict: VerdictPass, Completed: 4}}}
			if readStands(s, gate) == tc.moved || joinedCurrent(s.Tasks, gate) != tc.covered || !gateSnapshotSame(s, gate) {
				t.Fatalf("invalid fixture: read stands %t, joined current %t, same snapshot %t", readStands(s, gate),
					joinedCurrent(s.Tasks, gate), gateSnapshotSame(s, gate))
			}
			after, effects := Step(s, NewSettle(5))
			joined := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "t" })
			if !tc.moved && !tc.covered && !tc.blocked {
				if !joined {
					t.Fatalf("standing read lacks w=%s and a join can be made, but no join was asked: %+v", head, effects)
				}
			} else if joined {
				t.Fatalf("the read or conflict case unexpectedly rejoined: %+v", effects)
			}
			if tc.moved && !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectReadInputs && e.Inputs.Task == "t"
			}) {
				t.Fatalf("changed input did not cause a new read: %+v", effects)
			}
			if tc.blocked {
				if !slices.ContainsFunc(effects, func(e Effect) bool {
					return e.Kind == EffectNotice && e.Notice.To == s.Owner && e.Notice.Kind == "task-join-failed" &&
						strings.Contains(e.Notice.Why, "w=hw")
				}) {
					t.Fatalf("a blocked join must tell the owner which work head is missing: %+v", effects)
				}
				mark := Told{Kind: ToldGateStalled, Key: "LEG-7:3:t:0"}
				if !slices.Contains(after.Told, mark) {
					t.Fatalf("the notice did not retain its issue:generation:task:attempt key: %+v", after.Told)
				}
				_, replay := Step(after, NewSettle(6))
				if slices.ContainsFunc(replay, func(e Effect) bool { return e.Kind == EffectNotice }) {
					t.Fatalf("the same blocked join repeated its notice: %+v", replay)
				}
				for _, change := range []string{"head", "input"} {
					changed := clone(after)
					if change == "head" {
						changed.Tasks[1].JoinedHead = "h2"
					} else {
						changed.Tasks[0].PassedHead, changed.Tasks[0].JoinedHead = "hw2", "hw2"
					}
					_, next := Step(changed, NewSettle(7))
					if !slices.ContainsFunc(next, func(e Effect) bool {
						return e.Kind == EffectJoin && e.Join.Task == "t" || e.Kind == EffectReadInputs && e.Inputs.Task == "t"
					}) {
						t.Fatalf("changing the %s after the notice did not ask a new join or read: %+v", change, next)
					}
				}
			}
			if tc.covered && slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectNotice && e.Notice.Kind == "task-join-failed"
			}) {
				t.Fatalf("a standing read that holds the work was treated as failed: %+v", effects)
			}
		})
	}
}

func TestGateReadThatCannotBeQueuedHasANextMove(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true}
	for _, tc := range []struct {
		name       string
		needPassed bool
		hasRun     bool
		blocked    bool
	}{
		{name: "need passed but is not done", needPassed: true, hasRun: true},
		{name: "no current run"},
		{name: "read can be queued", hasRun: true},
		{name: "no run and recorded conflict", blocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			needState := TaskDone
			if tc.needPassed {
				needState = TaskPassed
			}
			gate := Task{ID: "t", Line: []LineStep{test, {Phase: Merging, Role: Merger}}, At: 1,
				State: TaskRunning, Wait: WaitAttestation, Needs: []string{"w"}, JoinedHead: "h", JoinBlocked: tc.blocked,
				JoinedInputs: []Input{{Key: "head:t", Head: "h"}},
				GateSnapshot: []Input{{Key: gateJoinGeneration, Head: "3"}, {Key: gateJoinHead, Head: "h"},
					{Key: gateJoinPrefix + "w", Head: "hw"}}}
			s := State{Issue: "LEG-7", Generation: 3, Owner: "LEG-7/architect", Attests: true, RunningAgentsKnown: true,
				Tasks: []Task{{ID: "w", Line: []LineStep{impl}, At: 1, State: needState, PassedHead: "hw", JoinedHead: "hw"}, gate},
				Rows: []Row{{Task: "t", Place: 1, Role: Tester, Commit: "h", Verdict: VerdictPass, Completed: 4}}}
			if tc.hasRun {
				s.Runs = []Run{{Task: "t", Place: 1, Role: Tester, Entry: 1}}
			}
			if readStands(s, gate) || !gateSnapshotSame(s, gate) {
				t.Fatalf("fixture must have an unstanding read and an unchanged snapshot")
			}
			after, effects := Step(s, NewSettle(5))
			joined := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "t" })
			read := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectReadInputs && e.Inputs.Task == "t" })
			notice := slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectNotice && e.Notice.To == s.Owner && e.Notice.Kind == "task-join-failed"
			})
			switch {
			case tc.blocked:
				if !notice || joined {
					t.Fatalf("a recorded join conflict must tell the owner once, not rejoin: %+v", effects)
				}
				_, replay := Step(after, NewSettle(6))
				if slices.ContainsFunc(replay, func(e Effect) bool { return e.Kind == EffectNotice }) {
					t.Fatalf("the same conflict repeated its notice: %+v", replay)
				}
				for _, change := range []string{"head", "input"} {
					changed := clone(after)
					if change == "head" {
						changed.Tasks[1].JoinedHead = "h2"
					} else {
						changed.Tasks[0].PassedHead, changed.Tasks[0].JoinedHead = "hw2", "hw2"
					}
					_, next := Step(changed, NewSettle(7))
					if !slices.ContainsFunc(next, func(e Effect) bool {
						return e.Kind == EffectJoin && e.Join.Task == "t" || e.Kind == EffectReadInputs && e.Inputs.Task == "t"
					}) {
						t.Fatalf("changing the %s after the notice did not ask a new join or read: %+v", change, next)
					}
				}
			case tc.hasRun && !tc.needPassed:
				if !read || joined || notice {
					t.Fatalf("a queueable read must be asked without a rejoin or notice: %+v", effects)
				}
			default:
				if !joined || read || notice {
					t.Fatalf("an unavailable read must use the existing rejoin: %+v", effects)
				}
			}
		})
	}
}

func TestAlreadyQueuedAttestationReadCountsAsQueued(t *testing.T) {
	t.Parallel()
	task := Task{ID: "t", At: 1, JoinAttempt: 3}
	s := State{Runs: []Run{{Task: "t", Place: 1, Role: Tester, Entry: 4}}}
	read := ReadInputs{Task: "t", Attempt: 3, Position: 1, Entry: 4}
	st := stepping{s: s, effects: []Effect{{Kind: EffectReadInputs, Inputs: read}}}
	if !st.queueAttestationReadAtRun(s, task) || len(st.effects) != 1 {
		t.Fatalf("the already-queued read must count without emitting a duplicate: %+v", st.effects)
	}
}

func TestBlockedWorkAndAttestationStallsEmitOnlyTheWorkNotice(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true}
	s := State{Issue: "LEG-7", Generation: 3, Owner: "LEG-7/architect", Attests: true, RunningAgentsKnown: true,
		Tasks: []Task{
			{ID: "w", Line: []LineStep{impl}, At: 1, State: TaskDone, PassedHead: "hw", JoinedHead: "hw"},
			{ID: "v", Line: []LineStep{test}, At: 1, State: TaskDone, Needs: []string{"w"}, PassedHead: "hv", JoinedHead: "hv"},
			{ID: "t", Line: []LineStep{test, {Phase: Merging, Role: Merger}}, At: 1, State: TaskRunning,
				Wait: WaitAttestation, Needs: []string{"w", "v"}, JoinedHead: "h", JoinBlocked: true,
				JoinedInputs: []Input{{Key: "head:t", Head: "h"}, {Key: "v", Head: "hv"}},
				ReadCompared: []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}},
				ReadComparedKnown: true,
				GateSnapshot: []Input{{Key: gateJoinGeneration, Head: "3"}, {Key: gateJoinHead, Head: "h"},
					{Key: gateJoinPrefix + "attestation:w:v:1", Head: "r"}, {Key: gateJoinPrefix + "v", Head: "hv"},
					{Key: gateJoinPrefix + "w", Head: "hw"}, {Key: gateNeedPrefix + "attestation:w:v:1", Head: "r"}}},
		},
		Evidence: []Attestation{{Task: "w", Attester: "v", Position: 1, Entry: 1, SourceHead: "hw", ReadHead: "r", Verdict: VerdictPass}},
		Runs: []Run{{Task: "t", Place: 1, Role: Tester, Entry: 1}},
		Rows: []Row{{Task: "t", Place: 1, Role: Tester, Commit: "h", Verdict: VerdictPass, Completed: 4}}}
	if !gateReadLacksHead(s, s.Tasks[2]) || joinedCurrent(s.Tasks, s.Tasks[2]) || !gateSnapshotSame(s, s.Tasks[2]) {
		t.Fatal("fixture must have both blocked ordinary work and a missing attestation head on the same snapshot")
	}
	after, effects := Step(s, NewSettle(5))
	var notices []Notice
	for _, effect := range effects {
		if effect.Kind == EffectNotice {
			notices = append(notices, effect.Notice)
		}
	}
	if len(notices) != 1 || !strings.Contains(notices[0].Why, "w=hw") || strings.Contains(notices[0].Why, "attestation:w:v:1") {
		t.Fatalf("the blocked work notice must win over the attestation notice: %+v", notices)
	}
	_, replay := Step(after, NewSettle(6))
	if slices.ContainsFunc(replay, func(e Effect) bool { return e.Kind == EffectNotice }) {
		t.Fatalf("the shared stall marker did not suppress another notice: %+v", replay)
	}
}

func TestGateRecoveryWaitsWhileAnotherTaskVerifies(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true}
	for _, tc := range []struct {
		name        string
		standing    bool
		blocked     bool
		hasRun      bool
		alreadyTold bool
	}{
		{name: "read would be queued", hasRun: true},
		{name: "unreadable blocked join", blocked: true},
		{name: "standing blocked work", standing: true, blocked: true, hasRun: true},
		{name: "standing blocked work already told", standing: true, blocked: true, hasRun: true, alreadyTold: true},
		{name: "standing unblocked work", standing: true, hasRun: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gate := Task{ID: "t", Line: []LineStep{test, {Phase: Merging, Role: Merger}}, At: 1,
				State: TaskRunning, Wait: WaitAttestation, Needs: []string{"w"}, JoinedHead: "h", JoinBlocked: tc.blocked,
				JoinedInputs: []Input{{Key: "head:t", Head: "h"}},
				GateSnapshot: []Input{{Key: gateJoinGeneration, Head: "3"}, {Key: gateJoinHead, Head: "h"},
					{Key: gateJoinPrefix + "w", Head: "hw"}}}
			if tc.standing {
				gate.ReadComparedKnown = true
				gate.ReadCompared = []Input{{Key: "w", Head: "hw"}}
			}
			s := State{Issue: "LEG-7", Generation: 3, Owner: "LEG-7/architect", Attests: true, RunningAgentsKnown: true,
				Tasks: []Task{
					{ID: "w", Line: []LineStep{impl}, At: 1, State: TaskDone, PassedHead: "hw", JoinedHead: "hw"},
					gate,
					{ID: "other", State: TaskVerifying},
				},
				Rows: []Row{{Task: "t", Place: 1, Role: Tester, Commit: "h", Verdict: VerdictPass, Completed: 4}}}
			if tc.hasRun {
				s.Runs = []Run{{Task: "t", Place: 1, Role: Tester, Entry: 1}}
			}
			if tc.alreadyTold {
				s.Told = []Told{{Kind: ToldGateStalled, Key: "LEG-7:3:t:0"}}
			}
			after, effects := Step(s, NewSettle(5))
			if after.Tasks[1].Wait != WaitVerifying {
				t.Fatalf("the gate did not record its verifying wait: %+v", after.Tasks[1])
			}
			if slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectJoin && e.Join.Task == "t" ||
					e.Kind == EffectReadInputs && e.Inputs.Task == "t" ||
					e.Kind == EffectNotice && e.Notice.Task == "t"
			}) {
				t.Fatalf("the gate moved or notified while another task verified: %+v", effects)
			}
			released := clone(after)
			released.Tasks[2].State = TaskDone
			next, later := Step(released, NewSettle(6))
			if next.Tasks[1].Wait == WaitVerifying {
				t.Fatalf("the gate did not leave its verifying wait: state %+v effects %+v", next.Tasks[1], later)
			}
		})
	}
}

func TestMissingAttestationGateWaitsWhileAnotherTaskVerifies(t *testing.T) {
	t.Parallel()
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true}
	gate := Task{ID: "t", Line: []LineStep{test, {Phase: Merging, Role: Merger}}, At: 1,
		State: TaskRunning, Wait: WaitAttestation, Needs: []string{"w", "v"}, JoinedHead: "h",
		JoinedInputs: []Input{{Key: "head:t", Head: "h"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}},
		ReadCompared: []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}},
		ReadComparedKnown: true,
		GateSnapshot: []Input{{Key: gateJoinGeneration, Head: "3"}, {Key: gateJoinHead, Head: "h"},
			{Key: gateJoinPrefix + "attestation:w:v:1", Head: "r"}, {Key: gateJoinPrefix + "v", Head: "hv"},
			{Key: gateJoinPrefix + "w", Head: "hw"}, {Key: gateNeedPrefix + "attestation:w:v:1", Head: "r"}}}
	s := State{Issue: "LEG-7", Generation: 3, Owner: "LEG-7/architect", Attests: true, RunningAgentsKnown: true,
		Tasks: []Task{
			{ID: "w", Line: []LineStep{impl}, At: 1, State: TaskDone, PassedHead: "hw", JoinedHead: "hw"},
			{ID: "v", Line: []LineStep{test}, At: 1, State: TaskDone, Needs: []string{"w"}, PassedHead: "hv", JoinedHead: "hv"},
			gate,
			{ID: "other", State: TaskVerifying},
		},
		Evidence: []Attestation{{Task: "w", Attester: "v", Position: 1, Entry: 1, SourceHead: "hw", ReadHead: "r", Verdict: VerdictPass}},
		Rows: []Row{{Task: "t", Place: 1, Role: Tester, Commit: "h", Verdict: VerdictPass, Completed: 4}}}
	if !gateReadLacksHead(s, gate) || !gateSnapshotSame(s, gate) {
		t.Fatal("fixture must have a standing gate read that lacks the attestation head on the same snapshot")
	}
	after, effects := Step(s, NewSettle(5))
	if after.Tasks[2].Wait != WaitVerifying || slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectJoin && e.Join.Task == "t" || e.Kind == EffectNotice && e.Notice.Task == "t"
	}) {
		t.Fatalf("the gate did not wait for verification before rejoining or notifying: state %+v effects %+v", after.Tasks[2], effects)
	}
	released := clone(after)
	released.Tasks[3].State = TaskDone
	next, later := Step(released, NewSettle(6))
	if next.Tasks[2].Wait == WaitVerifying {
		t.Fatalf("the gate did not leave its verifying wait: state %+v effects %+v", next.Tasks[2], later)
	}
}
