package workflow

import "testing"

// passedTask is a task id whose line is one implementation step, at it, passed at head.
func passedTask(id, head string, state TaskState) Task {
	return Task{ID: id, Line: implementing("LEG-7/impl-" + id), At: 1, State: state, PassedHead: head}
}

// directGate is mergingTask where m needs o, which passed its steps at o1 and is done where oDone;
// m's join holds o1.
func directGate(oDone bool) State {
	return with(mergingTask(), func(s *State) {
		o := passedTask("o", "o1", TaskPassed)
		if oDone {
			o.State = TaskDone
		}
		s.Tasks = append(s.Tasks, o)
		s.Tasks[0].Needs = []string{"o"}
		s.Tasks[0].JoinedInputs = putInput(s.Tasks[0].JoinedInputs, Input{Key: "o", Head: "o1"})
	})
}

// throughGate is mergingTask where m needs a and a needs b: a passed its steps at a1 and stands on
// main, its own pull request merged outside Legion's merge (standsOnMain), and b passed at b1 and is
// done where bDone. m's join holds a1, so each direct need of m is done or on main and only b, which
// m reads through a, can keep the gate shut.
func throughGate(bDone bool) State {
	return with(mergingTask(), func(s *State) {
		a := passedTask("a", "a1", TaskPassed)
		a.Needs, a.PullState, a.PullHead = []string{"b"}, PullRequestMerged, "a1"
		b := passedTask("b", "b1", TaskPassed)
		if bDone {
			b.State = TaskDone
		}
		s.Tasks = append(s.Tasks, a, b)
		s.Tasks[0].Needs = []string{"a"}
		s.Tasks[0].JoinedInputs = putInput(s.Tasks[0].JoinedInputs, Input{Key: "a", Head: "a1"})
	})
}

// readsAsked is how many ancestry reads of task's head (read_attestations) effects ask.
func readsAsked(effects []Effect, task string) int {
	n := 0
	for _, effect := range effects {
		if effect.Kind == EffectReadInputs && effect.Inputs.Task == task {
			n++
		}
	}
	return n
}

// mPass is m's tester's pass (mReport); where withRead, it carries an ancestry read of m1 holding
// inputs, the heads its completion must have read, which leaves m's head to be read again.
func mPass(withRead bool, inputs []Input) Report {
	r := mReport(withRead)
	if withRead {
		r.Read.Inputs = inputs
	}
	return r
}

// The merge's gate of m and the ancestry read of m's head, at the pass of m's tester (mPass):
// a pass that carries a read leaves m's head to be read again, which is asked where m's needs are
// done; a pass with none keeps the read m's head holds, so the gate can open.
//
//   - m needs o, o passed and is not done: m waits for attestation at its testing step, and no read
//     is asked, since the read waits for m's own needs (queueAttestationRead, attest.go:990). Its
//     fault: that read asked before m's needs are done, under which the row asks one.
//   - o done: the read is asked, so the row above can fail; and with m's head read, the gate opens
//     and m moves into its retro. Its fault: a done input that keeps the gate shut.
//   - m needs a, on main, and a needs b, passed and not done: each direct need of m is done or on
//     main, so the read is asked, and the gate stays shut on b, which m reads through a
//     (mergeAttested, CHECK's statement (1)). Its faults: a gate that waits for m's direct needs
//     alone, under which m, its head read, moves into its retro; and the read asked only after the
//     gate's wait for the tasks m reads, under which the row asks none: the model's fault
//     GateReadAfterOthers, whose kernel-checked case is this row's state (Cores/Workflow/Faults).
//   - b done: the gate opens and m moves into its retro.
func TestTheMergeGateAndTheReadOfItsHead(t *testing.T) {
	t.Parallel()
	direct := []Input{{Key: "m", Head: "m1"}, {Key: "o", Head: "o1"}}
	through := []Input{{Key: "a", Head: "a1"}, {Key: "m", Head: "m1"}}
	for _, tc := range []struct {
		name     string
		start    State
		inputs   []Input
		withRead bool
		at       int64
		wait     string
		reads    int
	}{
		{name: "o, which m needs, is not done", start: directGate(false), inputs: direct, withRead: true, at: 2, wait: WaitAttestation},
		{name: "o is done, a pass with a read", start: directGate(true), inputs: direct, withRead: true, at: 2, wait: WaitAttestation, reads: 1},
		{name: "o is done, m's head read", start: directGate(true), at: 3},
		{name: "b, which m reads through a on main, is not done, a pass with a read", start: throughGate(false), inputs: through, withRead: true,
			at: 2, wait: WaitAttestation, reads: 1},
		{name: "b, which m reads through a on main, is not done, m's head read", start: throughGate(false), at: 2, wait: WaitAttestation},
		{name: "b is done, m's head read", start: throughGate(true), at: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, effects := Step(tc.start, NewReport(200, mPass(tc.withRead, tc.inputs)))
			m, _ := taskOf(got.Tasks, "m")
			if m.At != tc.at || m.Wait != tc.wait {
				t.Fatalf("m after its tester's pass stands at place %d waiting %q, want place %d waiting %q; effects = %+v", m.At, m.Wait, tc.at, tc.wait, effects)
			}
			if got := readsAsked(effects, "m"); got != tc.reads {
				t.Fatalf("read_attestations of m = %d, want %d; effects = %+v", got, tc.reads, effects)
			}
		})
	}
}
