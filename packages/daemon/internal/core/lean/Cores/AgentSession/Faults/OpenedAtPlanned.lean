import Cores.AgentSession.Props

/-! Planted fault: the gap the Quint model's review found (ImplA1). A call counts as opened at its
`tool_planned`, not at the reply that made it, so a compaction asked for between the two may cover
the reply and leave the call's result after it, and the next window holds a result without the
message that asked for it. -/

namespace AgentSession.Faults.OpenedAtPlanned

open AgentSession

/-- The `opened` of a call no `tool_planned` has opened yet. -/
def notYet : Int64 := 9223372036854775807

def stepOpenedAtPlanned (s : State) (e : Event) : State × List Effect :=
  match e with
  | .reply .. => ({ (step s e).1 with
      calls := (step s e).1.calls.map fun c =>
        if c.status == .planning then { c with opened := notYet } else c }, (step s e).2)
  | .toolPlanned q id _ => ({ (step s e).1 with
      calls := (step s e).1.calls.map fun c =>
        if c.id == id && c.opened == notYet then { c with opened := q } else c }, (step s e).2)
  | _ => step s e

/-- A turn running at seq 2, about to read the reply that makes call "a". -/
def running : State := (runWith step default [.input 1 true, .turnStarted 2 1]).1

theorem breaks_checkpointKeepsPairs : ¬ CheckpointKeepsPairs stepOpenedAtPlanned := by
  intro h
  have := h.2 running 3 1 1 [⟨"a", .executor⟩] false .none "a" .executor (by decide)
  revert this
  decide

/-- The control: the copy records "a" as opened at the reply's seq 3; the fault does not. -/
theorem valid :
    (step running (.reply 3 1 1 [⟨"a", .executor⟩] false .none)).1.calls =
        [⟨"a", .executor, 1, .planning, 3, 0, false⟩] ∧
      (stepOpenedAtPlanned running (.reply 3 1 1 [⟨"a", .executor⟩] false .none)).1.calls =
        [⟨"a", .executor, 1, .planning, notYet, 0, false⟩] := by
  decide

/--
info: 'AgentSession.Faults.OpenedAtPlanned.breaks_checkpointKeepsPairs' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_checkpointKeepsPairs
/-- info: 'AgentSession.Faults.OpenedAtPlanned.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.OpenedAtPlanned
