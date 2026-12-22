package workflow

import (
	"slices"
	"testing"
)

// gateNoticeCapturedJoin captures both required heads at h-old before a
// standing read answers which of them the task's branch contains.
func gateNoticeCapturedJoin(t *testing.T) State {
	t.Helper()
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
				PassedHead: "h-old", JoinedHead: "h-old", JoinedInputs: []Input{{Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}}},
		},
		Evidence: []Attestation{
			{Task: "w", Attester: "v", Position: 1, Entry: 1, SourceHead: "hw", ReadHead: "r", Verdict: VerdictPass},
			{Task: "w", Attester: "v", Position: 2, Entry: 1, SourceHead: "hw", ReadHead: "r-extra", Verdict: VerdictPass},
		}}

	s.Tasks[2] = gateSnapshot(s, s.Tasks[2])
	s.Tasks[2].JoinAttempt = 1
	s.Tasks[2].JoinBlocked = true
	inputs, ready := joinInputs(s.Tasks, s.Tasks[2])
	if !ready || !slices.Contains(inputs, Input{Key: "attestation:w:v:1", Head: "r"}) ||
		!slices.Contains(inputs, Input{Key: "attestation:w:v:2", Head: "r-extra"}) {
		t.Fatalf("the captured join must require both attestation heads: inputs=%+v ready=%t", inputs, ready)
	}
	s.Rows = []Row{{Task: "t", Place: 1, Role: Tester, Commit: "h-old", Verdict: VerdictPass, Completed: 6}}
	return s
}

func gateNoticeOnce(t *testing.T, s State, want string) {
	t.Helper()
	stopped, effects := Step(s, NewSettle(7))
	var notices []Notice
	for _, effect := range effects {
		if effect.Kind == EffectJoin {
			t.Fatalf("an unchanged captured join was repeated: %+v", effects)
		}
		if effect.Kind == EffectNotice {
			notices = append(notices, effect.Notice)
		}
	}
	if len(notices) != 1 {
		t.Fatalf("want one architect notice, got %+v (all effects: %+v)", notices, effects)
	}
	n := notices[0]
	if n.To != "LEG-7/architect" || n.Kind != "task-join-failed" || n.Task != "t" || n.Place != 1 || n.Role != Architect || n.Why != want {
		t.Errorf("notice = %+v; want architect task-join-failed for t at 1 with reason %q", n, want)
	}
	_, replay := Step(stopped, NewSettle(8))
	if slices.ContainsFunc(replay, func(e Effect) bool { return e.Kind == EffectJoin || e.Kind == EffectNotice }) {
		t.Errorf("settling the same state repeated a join or notice: %+v", replay)
	}
}

func TestGateNoticeReportsOnlyAttestationHeadsMissingFromFreshRead(t *testing.T) {
	t.Parallel()
	s := gateNoticeCapturedJoin(t)
	if !s.Tasks[2].GateSnapshot.Present || s.Tasks[2].GateSnapshot.Head != "h-old" || readStands(s, s.Tasks[2]) {
		t.Fatal("fixture must capture h-old before a standing read")
	}
	// A partial join advances the task to h-new. Its fresh read finds only
	// the first attestation head on that branch.
	s.Tasks[2].PassedHead = "h-new"
	s.Tasks[2].JoinedHead = "h-new"
	s.Tasks[2].GateSnapshot.Head = "h-new"
	s.Rows[0].Commit = "h-new"
	s.Tasks[2].JoinedInputs = []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "head:t", Head: "h-new"},
		{Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}}
	if !slices.Equal(s.Tasks[2].GateSnapshot.Compared, []Input{
		{Key: "attestation:w:v:1", Head: "r"}, {Key: "attestation:w:v:2", Head: "r-extra"},
		{Key: "v", Head: "hv"}, {Key: "w", Head: "hw"},
	}) || !slices.Equal(s.Tasks[2].GateSnapshot.Needed, []Input{
		{Key: "attestation:w:v:1", Head: "r"}, {Key: "attestation:w:v:2", Head: "r-extra"},
	}) {
		t.Fatal("advancing the captured head must retain its compared and needed inputs")
	}
	s.Tasks[2].ReadCompared = []Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "attestation:w:v:2", Head: "r-extra"},
		{Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}}
	s.Tasks[2].ReadComparedKnown = true
	s.Runs = []Run{{Task: "t", Place: 1, Role: Tester, Claim: "t", Entry: 2}}
	if !gateSnapshotSame(s, s.Tasks[2]) || !readStands(s, s.Tasks[2]) || containsAttestationHeads(s, s.Tasks[2]) {
		t.Fatal("fixture must have the same captured join and a standing read missing an attestation head")
	}
	const want = "task t of LEG-7 still lacks required attestation heads after its join: inputs not contained: attestation:w:v:2=r-extra. Make the task's branch contain those heads or stop the task."
	gateNoticeOnce(t, s, want)
}

func TestGateNoticeDoesNotCallCapturedHeadsMissingWithoutStandingRead(t *testing.T) {
	t.Parallel()
	s := gateNoticeCapturedJoin(t)
	// No run in this generation can request a read, so the captured join says
	// what was requested, not what the branch contains.
	s.Tasks[2].JoinedInputs = []Input{{Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}}
	s.Tasks[2].ReadCompared = nil
	s.Tasks[2].ReadComparedKnown = false
	if !gateSnapshotSame(s, s.Tasks[2]) || !unreadable(s, s.Tasks[2]) {
		t.Fatal("fixture must have the same captured join and no available standing read")
	}
	const want = "task t of LEG-7 has no current ancestry read after its join. Check its inputs or stop the task."
	gateNoticeOnce(t, s, want)
}

func TestMovedPassRejoinsBeforeUnchangedGateNotice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		moved bool
	}{
		{name: "moved pass", moved: true},
		{name: "unchanged pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := gateNoticeCapturedJoin(t)
			gate := &s.Tasks[2]
			gate.JoinedInputs = []Input{{Key: "head:t", Head: "h-old"}, {Key: "v", Head: "hv"}, {Key: "w", Head: "hw"}}
			gate.ReadCompared = slices.Clone(gate.GateSnapshot.Compared)
			gate.ReadComparedKnown = true
			gate.PullState, gate.PullHead = PullRequestOpen, "h-old"
			if tc.moved {
				gate.PullHead = "h-moved"
				gate.Forward = Forward{From: "h-old", To: "h-moved"}
			}
			if !gateSnapshotSame(s, *gate) || !readStands(s, *gate) || passMoved(s, *gate) != tc.moved {
				t.Fatal("fixture must have an unchanged gate snapshot and the selected pass movement")
			}
			_, effects := Step(s, NewSettle(7))
			join := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "t" })
			notice := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectNotice && e.Notice.Task == "t" })
			if tc.moved && (!join || notice) || !tc.moved && (join || !notice) {
				t.Fatalf("join=%t notice=%t effects=%+v; moved=%t", join, notice, effects, tc.moved)
			}
		})
	}
}

func TestMovedPassWithBlockedWorkDoesNotTellStall(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		moved bool
	}{
		{name: "moved", moved: true},
		{name: "unchanged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := gateNoticeCapturedJoin(t)
			gate := &s.Tasks[2]
			gate.JoinedInputs = []Input{{Key: "head:t", Head: "h-old"}, {Key: "v", Head: "hv"}}
			gate.ReadCompared = slices.Clone(gate.GateSnapshot.Compared)
			gate.ReadComparedKnown = true
			gate.PullState, gate.PullHead = PullRequestOpen, "h-old"
			if tc.moved {
				gate.PullHead = "h-moved"
				gate.Forward = Forward{From: "h-old", To: "h-moved"}
			}
			if !gate.JoinBlocked || joinedCurrent(s.Tasks, *gate) || !gateSnapshotSame(s, *gate) ||
				!readStands(s, *gate) || passMoved(s, *gate) != tc.moved {
				t.Fatal("fixture must have a blocked join, missing work, the same snapshot and the selected pass movement")
			}
			_, effects := Step(s, NewSettle(7))
			join := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "t" })
			notice := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectNotice && e.Notice.Task == "t" })
			if tc.moved && (!join || notice) || !tc.moved && (join || !notice) {
				t.Fatalf("join=%t notice=%t effects=%+v; moved=%t", join, notice, effects, tc.moved)
			}
		})
	}
}

func TestStalledGateAsksForwardBeforeAnInputReturns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		due  bool
	}{
		{name: "forward read due", due: true},
		{name: "no forward read due"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "impl", Implements: true}
			review := LineStep{Phase: Reviewing, Role: Reviewer, Claim: "review", Attests: true}
			merge := LineStep{Phase: Merging, Role: Merger, Claim: "merge"}
			s := State{Issue: "LEG-7", Attests: true, Tasks: []Task{
				{ID: "a", Line: []LineStep{impl}, At: 1, State: TaskPassed, PassedHead: "ha"},
				{ID: "b", State: TaskDone, PassedHead: "hb", Needs: []string{"a"}},
				{ID: "x", Line: []LineStep{review, merge}, At: 1, State: TaskRunning, Wait: WaitAttestation,
					Needs: []string{"b"}, JoinedHead: "hx", PullState: PullRequestOpen, PullHead: "hx",
					GateSnapshot: GateSnapshot{Present: true, Head: "hx", Compared: []Input{{Key: "a", Head: "ha"}, {Key: "b", Head: "hb"}}}},
			}}
			if tc.due {
				s.Tasks[2].PullHead = "hy"
			}
			a, gate := s.Tasks[0], s.Tasks[2]
			if !returnsLacking(s, a) || !rejoinsUnread(s, gate) || !gateSnapshotSame(s, gate) || passMoved(s, gate) {
				t.Fatal("fixture must return a while x stalls on an unchanged snapshot")
			}
			if head, due := forwardWaits(s, gate); due != tc.due || tc.due && head != "hx" {
				t.Fatalf("fixture forward read head=%q due=%t, want due=%t", head, due, tc.due)
			}
			st := &stepping{s: s, at: 7}
			st.returnLacking()
			if st.s.Tasks[0].State != TaskRunning || !slices.ContainsFunc(st.effects, func(e Effect) bool {
				return e.Kind == EffectNotice && e.Notice.Task == "x"
			}) {
				t.Fatalf("pass 1 must return a and tell x's stall: task=%+v effects=%+v", st.s.Tasks[0], st.effects)
			}
			forward := func(e Effect) bool { return e.Kind == EffectReadForward && e.Forward.Task == "x" }
			first := slices.ContainsFunc(st.effects, forward)
			before := len(st.effects)
			st.returnLacking()
			second := slices.ContainsFunc(st.effects[before:], forward)
			if first != tc.due || second || len(st.effects) != before {
				t.Fatalf("x forward read in pass 1=%t, pass 2=%t; new effects=%+v; want pass 1=%t and none in pass 2", first, second, st.effects[before:], tc.due)
			}
		})
	}
}
