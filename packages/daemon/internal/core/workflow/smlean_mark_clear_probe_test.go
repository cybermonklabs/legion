package workflow

import "testing"

func TestProbeClearedImplementationMarkOwesInputBeforeFreshRead(t *testing.T) {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "ia", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "tk", Attests: true}
	a := Task{ID: "a", State: TaskPassed, At: 1, PassedHead: "ha", Line: []LineStep{impl}, EndedUnmerged: true}
	k := Task{ID: "k", State: TaskDone, At: 1, Needs: []string{"a"}, AttestationTargets: []string{"a"}, Line: []LineStep{test}}
	m := Task{ID: "m", State: TaskPassed, At: 1, Needs: []string{"a"}, PassedHead: "hm", JoinedHead: "hm",
		JoinedInputs: []Input{{Key: "head:m", Head: "hm"}}, ReadComparedKnown: true, Line: []LineStep{impl}}
	s := State{Issue: "LEG-7", Tree: "LEG-7", Generation: 3, Attests: true, Tasks: []Task{a, k, m},
		Runs:     []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "ia", Entry: 1, Given: true}},
		Evidence: []Attestation{{Task: "a", Attester: "k", Position: 1, SourceHead: "ha", ReadHead: "hk", Verdict: VerdictPass}}}
	if !returnsLacking(s, a) || len(neededAttestationHeads(s, m)) != 0 || !readStands(s, m) {
		t.Fatal("the carried input was not eligible to return, or the old head read did not stand")
	}
	out, effects := Step(s, NewSettle(200))
	after := taskIn(t, out, "a")
	if after.EndedUnmerged || after.State != TaskRunning {
		t.Fatalf("the settle did not clear and return the input: %+v; effects %v", after, kindsOf(effects))
	}
	if heads := neededAttestationHeads(out, m); len(heads) != 1 || heads[0] != (Input{Key: "attestation:a:k:1", Head: "hk"}) ||
		containsAttestationHeads(out, m) || readStands(out, m) {
		t.Fatalf("the old read must not count after the input returns: required heads %+v", heads)
	}
	if _, ready := readInputs(out, m); ready {
		t.Fatal("the read cannot be sent until a has passed again")
	}
	for _, f := range effects {
		if f.Kind == EffectOweTask && f.Owe.Task == "a" {
			return
		}
	}
	t.Fatalf("a was returned without a next start: effects %+v", effects)
}

func TestProbeRejoinedNonImplementingTargetDoesNotAddAnImplementationHead(t *testing.T) {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "ia", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "tk", Attests: true}
	a := Task{ID: "a", State: TaskDone, At: 1, PassedHead: "ha", Line: []LineStep{impl}}
	k := Task{ID: "k", State: TaskDone, At: 1, Needs: []string{"t"}, AttestationTargets: []string{"t"}, Line: []LineStep{test}}
	m := Task{ID: "m", State: TaskRunning, At: 1, Needs: []string{"t"}, Line: []LineStep{impl}}
	u := Task{ID: "t", State: TaskPassed, At: 1, PassedHead: "ht", Needs: []string{"a"}, AttestationTargets: []string{"a"}, Line: []LineStep{test}, EndedUnmerged: true}
	s := State{Issue: "LEG-7", Tree: "LEG-7", Generation: 3, Attests: true, Tasks: []Task{a, k, m, u},
		Evidence: []Attestation{{Task: "t", Attester: "k", Position: 1, SourceHead: "ht", ReadHead: "hk", Verdict: VerdictPass}}}
	if len(neededAttestationHeads(s, m)) != 0 {
		t.Fatal("the old carried target was already a required implementation head")
	}
	out, effects := Step(s, NewSettle(200))
	after := taskIn(t, out, "t")
	if after.EndedUnmerged || after.Wait != WaitJoin || len(neededAttestationHeads(out, m)) != 0 {
		t.Fatalf("the nonimplementing attester should rejoin without adding an implementation head: %+v; effects %v", after, kindsOf(effects))
	}
	for _, f := range effects {
		if f.Kind == EffectJoin && f.Join.Task == "t" {
			return
		}
	}
	t.Fatalf("t's rejoin owed no join: effects %+v", effects)
}
