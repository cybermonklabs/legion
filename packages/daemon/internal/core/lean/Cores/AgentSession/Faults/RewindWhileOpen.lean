import Cores.AgentSession.Props

namespace AgentSession.Faults.RewindWhileOpen

private def fault (s : State) (e : Event) : State × List Effect :=
  match e with
  | .rewindRequested q t => seqOfFresh s q fun s =>
    ({ s with rewindWriting := true }, [.rewind q t s.waiting])
  | _ => step s e

private def running : State := { (default : State) with seq := 1, phase := .running, turn := 1 }

theorem breaks_rewindOnlyWhenIdle : ¬ RewindOnlyWhenIdle fault := by
  intro h
  have bad := (h running (.rewindRequested 2 1) 2 1 [] (by decide)).1
  revert bad
  decide

theorem valid : .rewind 2 1 [] ∉ (step running (.rewindRequested 2 1)).2 ∧
    .rewind 2 1 [] ∈ (fault running (.rewindRequested 2 1)).2 := by decide

/-- info: 'AgentSession.Faults.RewindWhileOpen.breaks_rewindOnlyWhenIdle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms breaks_rewindOnlyWhenIdle
/-- info: 'AgentSession.Faults.RewindWhileOpen.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.RewindWhileOpen
