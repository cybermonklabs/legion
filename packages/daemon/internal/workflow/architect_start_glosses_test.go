package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// An earlier release's writeGateStanding (workflow/architect_start.go) told a root whose design gate
// stands part way to "claim it in Dispatch, carry that gate on from where it stands and take the
// tree up from there." dispatch://INFRA-2614's R3 (approved v11, done, held by main) has "a root
// that holds design gate rows is told where its gate stands and to take the tree up from there",
// and INFRA-3686's R8 keeps it: "a fact or a step that it has the text give stays as a field". So
// the gate-standing task must still give that step, as its first act take_up_tree.
func TestAGateStandingTaskTakesTheTreeUpFromThere(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Generation: 2, Phase: phase.Admitted}
	start := ArchitectStart{Root: root, Gate: record.TreeGate{Steps: []record.DesignStep{record.DesignStepSpec},
		Rows: map[record.DesignStep]record.DesignGate{
			record.DesignStepSpec: {Issue: "LEGION-208", Step: record.DesignStepSpec, LatestVersion: 1}}}}
	facts, served := ArchitectStartFacts(start)
	if !served || facts.Shape != texts.ShapeGateStanding {
		t.Fatalf("shape = %q (served %t), want %s", facts.Shape, served, texts.ShapeGateStanding)
	}
	if !slices.Contains(facts.FirstAct, FirstActTakeUpTree) {
		t.Fatalf("the gate-standing task gives no step to take the tree up from where its gate stands:\n%s\nfirst_act = %v",
			ArchitectStartTask(start), facts.FirstAct)
	}
}

// An earlier release's writeCarriedPhase (workflow/architect_start.go) told a carried root that it
// "stands in %s" and to "resume the tree from that phase": the phase it stands in now, which its
// comment says is the one that came with it or one of that run it has moved to since, "so every
// clause here holds of either" (the branch's carriedPhase keeps "so every fact here holds of
// either"). INFRA-3686's R2: "a step that a text gives today goes into the reader's prompt where
// the prompt does not give it". The task's `phase` must therefore name the phase the root stands
// in, not the phase the hand-over carried it in with, which is false of a root that moved on, and
// its first act is resume_phase.
func TestACarriedRootsTaskNamesThePhaseItStandsInAndGivesResumePhase(t *testing.T) {
	t.Parallel()
	moved := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Generation: 2, Phase: phase.Testing}
	start := ArchitectStart{Root: moved, Carried: true, GateCarried: true,
		Gate: record.TreeGate{Steps: []record.DesignStep{record.DesignStepSpec}}}
	facts, served := ArchitectStartFacts(start)
	if !served || facts.Shape != texts.ShapeCarriedPhase || !slices.Contains(facts.FirstAct, FirstActResumePhase) {
		t.Fatalf("facts = %+v (served %t), want a carried-phase task with resume_phase", facts, served)
	}
	if facts.Phase != phase.Testing {
		t.Fatalf("a root carried in at implementing that moved on to testing gets\n%s\nwhose phase is %q, want the phase it stands in, %s",
			ArchitectStartTask(start), facts.Phase, phase.Testing)
	}
}
