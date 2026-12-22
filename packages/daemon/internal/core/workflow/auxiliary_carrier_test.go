package workflow

import (
	"reflect"
	"testing"
)

func TestAnExtraRunHoldsItsOwnMergeUntilItsExactEntryReports(t *testing.T) {
	t.Parallel()
	s := mergingTask()
	s.Tasks[0].Wait = WaitAttestation
	s.Rows = []Row{{Task: "m", Place: 2, Role: Tester, Commit: "m1", Completed: 5, Verdict: VerdictPass}}
	s.Evidence = []Attestation{{Task: "m", Attester: "m", Position: 2, Entry: 1, SourceHead: "m1", ReadHead: "m1", Verdict: VerdictPass}}
	s.RunningAgentsKnown = true
	s.RunningAgents = []AgentOccupant{{Task: "m", Place: 1, ClaimAgent: cTester}}
	read := &AuxiliaryRead{Head: "m1", Inputs: []Input{{Key: "m", Head: "m1"}}}
	o := Owe{Task: "m", Place: 2, Claim: cTester, Role: Tester, Phase: Testing, AuxiliaryRead: read}

	waiting, effects := Step(s, NewAwaitAgent(10, o))
	if len(waiting.AgentWaiters) != 1 || waiting.AgentWaiters[0].Start.AuxiliaryRead == nil || len(effects) != 2 || effects[0].Kind != EffectAwaitAgent {
		t.Fatalf("occupied agent must leave the extra run waiting: %+v, %v", waiting.AgentWaiters, kindsOf(effects))
	}
	unchanged, _ := Step(waiting, NewSettle(11))
	if !reflect.DeepEqual(s.Tasks, unchanged.Tasks) || !reflect.DeepEqual(s.Rows, unchanged.Rows) {
		t.Fatal("a queued extra run allowed the merge or changed the ordinary report")
	}
	waiting.RunningAgents = nil
	active, effects := Step(waiting, NewAgentAvailable(12, s.Generation))
	if len(active.AgentWaiters) != 0 || len(active.Owed) != 1 || active.Owed[0].Entry != 2 || !active.Owed[0].Auxiliary {
		t.Fatalf("released agent must get a fresh exact entry: %+v; %v", active.Owed, kindsOf(effects))
	}
	unchanged, _ = Step(active, NewSettle(13))
	if !reflect.DeepEqual(s.Tasks, unchanged.Tasks) || !reflect.DeepEqual(s.Rows, unchanged.Rows) {
		t.Fatal("an owed extra run allowed the merge or changed the ordinary report")
	}
	r := mReport(true)
	r.Entry, r.Read.Entry, r.Record = 2, 2, "extra"
	done, effects := Step(active, NewReport(14, r))
	if !reflect.DeepEqual(s.Tasks, done.Tasks) || !reflect.DeepEqual(s.Rows, done.Rows) || len(done.Owed) != 0 ||
		len(done.Evidence) != 1 || done.Evidence[0].Entry != 2 || done.Evidence[0].Report != "extra" {
		t.Fatalf("the exact report must close only the extra run: %+v, effects %v", done.Evidence, kindsOf(effects))
	}
	next, _ := Step(done, NewSettle(15))
	if got := taskIn(t, next, "m"); got.At != 3 || got.Wait != "" || got.Pass != s.Tasks[0].Pass {
		t.Fatalf("merge gate did not resume after the fresh entry: %+v", got)
	}
}
