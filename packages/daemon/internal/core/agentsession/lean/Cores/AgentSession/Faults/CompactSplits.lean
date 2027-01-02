import Cores.AgentSession.Props

/-! Planted fault: a compaction covers every event so far, open calls and all, so a checkpoint can
hold a call's reply and not its result (the spec's Verification: "no checkpoint separates a tool
call from its result"). -/

namespace AgentSession.Faults.CompactSplits

open AgentSession

def stepCompactAll (s : State) (e : Event) : State × List Effect :=
  match e with
  | .contextFull m =>
    if s.lost || s.compacting then (s, [])
    else ({ s with compacting := true, method := m, coversTo := s.seq }, [.compact m s.seq])
  | _ => step s e

/-- A reply at seq 3, to a request that held up to seq 2, whose call is planned and has no result. -/
def openCall : List Event :=
  [.input 1 true, .turnStarted 2 1, .reply 3 1 1 2 [⟨"a", .executor⟩] false .none,
    .toolPlanned 4 "a" false]

theorem breaks_checkpointKeepsPairs : ¬ CheckpointKeepsPairs stepCompactAll := by
  intro h
  have := (h.1 (runWith step default openCall).1 (.contextFull "shake") "shake" 4 (by decide)).2.2.2
    ⟨"a", .executor, 1, .planned, 3, 0, false⟩ (by decide)
  revert this
  decide

/-- The control: the copy covers up to seq 2, below the reply; the fault covers seq 4. -/
theorem valid :
    (step (runWith step default openCall).1 (.contextFull "shake")).2 = [.compact "shake" 2] ∧
      (stepCompactAll (runWith step default openCall).1 (.contextFull "shake")).2 =
        [.compact "shake" 4] := by
  decide

/--
info: 'AgentSession.Faults.CompactSplits.breaks_checkpointKeepsPairs' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_checkpointKeepsPairs
/-- info: 'AgentSession.Faults.CompactSplits.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.CompactSplits
