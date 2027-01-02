import Cores.AgentSession.Props


namespace AgentSession.Faults.RunInDoubt

open AgentSession

def rerun : Effect → Effect
  | .markMayHaveRun c => .runTool c
  | x => x

def stepRunInDoubt (s : State) (e : Event) : State × List Effect :=
  match e with
  | .recovered .. => ((step s e).1, (step s e).2.map rerun)
  | _ => step s e

def started : List Event :=
  [.input 1 true, .turnStarted 2 1, .reply 3 1 1 2 [⟨"a", .executor⟩] false .none,
    .toolPlanned 4 "a" false, .toolStarted 5 "a" ⟨"", ""⟩]

def lost : Event := .recovered [] [] ["a"]

theorem breaks_noSecondRun : ¬ NoSecondRun stepRunInDoubt := by
  intro h
  have := (h default started lost "a" (by decide) (by decide)).2.1 (.toolStarted 5 "a" ⟨"", ""⟩) (by decide)
  revert this
  decide

theorem valid :
    (step (runWith step default started).1 lost).2 = [.markMayHaveRun "a"] ∧
      (stepRunInDoubt (runWith stepRunInDoubt default started).1 lost).2 = [.runTool "a"] := by
  decide

/-- info: 'AgentSession.Faults.RunInDoubt.breaks_noSecondRun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms breaks_noSecondRun
/-- info: 'AgentSession.Faults.RunInDoubt.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.RunInDoubt
