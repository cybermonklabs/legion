import Cores.AgentSession.Props

namespace AgentSession.Faults.RewindBeforeReappend

private def fault (s : State) (e : Event) : State × List Effect :=
  let (next, effects) := step s e
  match e with
  | .rewound .. =>
    let early := maybeRewind { next with reappending := [] }
    ({ early.1 with reappending := next.reappending }, effects ++ early.2)
  | _ => (next, effects)

private def writing : State :=
  { (default : State) with
    seq := 5, waiting := [2], rewinds := [⟨4, 1⟩, ⟨5, 2⟩], rewindWriting := true }

private def done : Event := .rewound 6 4 5 [2] [7]

theorem breaks_rewindOnlyWhenIdle : ¬ RewindOnlyWhenIdle fault := by
  intro h
  have bad := (h writing done 5 2 [] (by decide)).2.2.2.1
  revert bad
  decide

theorem valid : (step writing done).2 = [] ∧
    (fault writing done).2 = [.rewind 5 2 []] := by decide

/-- info: 'AgentSession.Faults.RewindBeforeReappend.breaks_rewindOnlyWhenIdle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms breaks_rewindOnlyWhenIdle
/-- info: 'AgentSession.Faults.RewindBeforeReappend.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.RewindBeforeReappend
