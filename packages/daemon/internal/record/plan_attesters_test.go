package record

import (
	"reflect"
	"slices"
	"testing"
)

// attestersPlan is a plan whose steps attest across tasks: a and b implement; c, which needs both
// and implements nothing, tests and reviews them and ends in the owner's acceptance, which attests
// nothing; d, which needs a, implements and reviews its own work; e, which needs c and a, tests the
// implementations it reads through them; and f opens with a critic before its implementer, which
// attests nothing, and a reviewer after it.
func attestersPlan(attestations bool) *StoredPlan {
	return &StoredPlan{TaskAttestations: attestations, Tasks: []PlanTask{
		{Task: "a"}, {Task: "b"}, {Task: "c", Needs: []string{"a", "b"}}, {Task: "d", Needs: []string{"a"}},
		{Task: "e", Needs: []string{"c", "a"}}, {Task: "f"},
	}, Steps: map[string][]PlanStep{
		"a": {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "packager", Type: "implementation"}},
		"b": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"c": {{Position: 1, Role: "tester", Type: "testing"}, {Position: 2, Role: "reviewer", Type: "review"}, {Position: 3, Role: "acceptance", Type: "review", AgentKey: "owner"}},
		"d": {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}},
		"e": {{Position: 1, Role: "tester", Type: "testing"}},
		"f": {{Position: 1, Role: "critic", Type: "review"}, {Position: 2, Role: "implementer", Type: "implementation"}, {Position: 3, Role: "reviewer", Type: "review"}},
	}}
}

// Each task's attesters are the steps the engine's own rule (AttestedInputs) says attest it, and
// no other: asked of every step of every task, a step attests a task exactly where the task's
// attesters name that step. On the plan with attesting steps that is a and b by c's tester and
// reviewer and e's tester, d by its own reviewer, f by its reviewer after its implementer, and none
// of c, e or the acceptance. With the run's task attestations off the engine attests nothing, and
// every task's attesters are [], none required, never nil.
func TestPlanAttestersAgreeWithTheEnginesAttestedInputs(t *testing.T) {
	t.Parallel()
	agree := func(t *testing.T, p *StoredPlan, attesters map[string][]PlanAttester) {
		t.Helper()
		for _, attested := range p.Tasks {
			for _, attesting := range p.Tasks {
				for _, step := range p.Steps[attesting.Task] {
					engine := slices.Contains(p.AttestedInputs(attesting.Task, step.Position), attested.Task)
					named := slices.Contains(attesters[attested.Task], PlanAttester{Task: attesting.Task, Place: step.Position})
					if engine != named {
						t.Errorf("step %d of %s attests %s: the engine says %t, the attesters %t", step.Position, attesting.Task, attested.Task, engine, named)
					}
				}
			}
		}
	}

	on := attestersPlan(true)
	got := on.PlanAttesters()
	want := map[string][]PlanAttester{
		"a": {{Task: "c", Place: 1}, {Task: "c", Place: 2}, {Task: "e", Place: 1}},
		"b": {{Task: "c", Place: 1}, {Task: "c", Place: 2}, {Task: "e", Place: 1}},
		"c": {}, "d": {{Task: "d", Place: 2}}, "e": {}, "f": {{Task: "f", Place: 3}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the attesters of the plan with attesting steps = %v, want %v", got, want)
	}
	agree(t, on, got)

	off := attestersPlan(false)
	none := off.PlanAttesters()
	if len(none) != len(off.Tasks) {
		t.Fatalf("the attesters of the plan with task attestations off name %d tasks, want every one of %d", len(none), len(off.Tasks))
	}
	for task, attesters := range none {
		if attesters == nil || len(attesters) != 0 {
			t.Errorf("task %s with task attestations off has attesters %#v, want [], none required", task, attesters)
		}
	}
	agree(t, off, none)

	if got := (*StoredPlan)(nil).PlanAttesters(); got != nil {
		t.Fatalf("a nil plan's attesters = %v, want nil", got)
	}
}

func TestCurrentAttestationPassReadsThePlanWithoutTheCarriedMark(t *testing.T) {
	t.Parallel()
	p := attestersPlan(true)
	p.Tasks[0].EndedUnmerged = true
	if got := p.AttestedInputs("c", 1); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("c's runtime attested inputs = %v, want b alone", got)
	}

	pass := Attestation{Task: "a", Attester: "c", Position: 1, SourceHead: "h1", Verdict: "pass"}
	if !p.CurrentAttestationPass(pass, "h1") {
		t.Error("c's pass for a no longer applies because a is marked carried, though c's plan still names a")
	}
	p.Tasks[2].Needs = []string{"b"}
	if p.CurrentAttestationPass(pass, "h1") {
		t.Error("c's pass for a still applies after c's plan no longer names a")
	}
}
