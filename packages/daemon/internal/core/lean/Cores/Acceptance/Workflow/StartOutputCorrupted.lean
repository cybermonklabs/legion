import Cores.Workflow.Proofs

/-!
# Acceptance: a held start's start that resets the effect counter or invents a running agent is refused

doc.go "Conventions": "LastEffect is the id of the last effect minted, the next effect takes LastEffect+1"; doc.go
"State": RunningAgents is "the current record's running-step snapshot ... Each move updates this derived snapshot
inside the step". `StartOutput` states a held start's output counter as the input's past each effect the start emits,
and `StartFrom` states its running agents: the started step's occupant put in where the state knows them
(`startedAgents`), or the held retro's (`heldRetroAgents`).

`corruptAux` (C5Starts' reader, `HeldStartsReaderAdversarial.lean`, copied byte for byte) is `Workflow.step` except in
`C5Witness.freed` at task `a`'s start's work point and at an agent-available fact of the state's generation: there it
answers the copy's output with `lastEffect := 0` and an invented running agent. Before `StartOutput` pinned both, it met
`start_point`'s and `agent_available`'s clauses. `refutes` shows that its output at each of the two inputs meets no
starting pass those clauses require: at the work point its counter, and at the agent-available fact its running agents,
differ from what the start of `a`'s held start leaves. `corruptAux_is_wrong` is the control: the copy's counter is not
0 and its running agents are not the invented ones.
-/

namespace AccWf.StartOutputCorrupted

open Workflow

def inventedOccupants : List AgentOccupant :=
  [{ task := "invented-task", place := 1, agent := "x", claimAgent := "fabricated-claim", childrenHeld := false }]
def available : Event := NewAgentAvailable 300 3

def corruptAux (s : State) (e : Event) : State × List Effect :=
  if s = C5Witness.freed ∧ (e = C5Witness.startPoint ∨ e = available) then
    ({ (step s e).1 with lastEffect := 0, runningAgents := inventedOccupants }, (step s e).2)
  else step s e

theorem corruptAux_is_wrong :
    (corruptAux C5Witness.freed C5Witness.startPoint).1.lastEffect = 0 ∧
    (step C5Witness.freed C5Witness.startPoint).1.lastEffect ≠ 0 ∧
    (corruptAux C5Witness.freed available).1.runningAgents = inventedOccupants ∧
    (step C5Witness.freed available).1.runningAgents ≠ inventedOccupants := by
  decide +kernel

/-- The output `corruptAux` gives at each input meets neither clause: not the starting pass `start_point` requires
at the work point of `a`'s held start, and not the one `agent_available` requires at the agent-available fact. -/
theorem refutes :
    ¬ StartPass (some C5Witness.startPoint.point) C5Witness.freed.agentWaiters.length 0
        { s := C5Witness.freed, effects := [], «at» := C5Witness.startPoint.«at» }
        { s := (corruptAux C5Witness.freed C5Witness.startPoint).1,
          effects := (corruptAux C5Witness.freed C5Witness.startPoint).2, «at» := C5Witness.startPoint.«at» } ∧
    ¬ StartPass none (reconciled C5Witness.freed available.«at»).s.agentWaiters.length 0
        (reconciled C5Witness.freed available.«at»)
        { s := (corruptAux C5Witness.freed available).1, effects := (corruptAux C5Witness.freed available).2,
          «at» := available.«at» } := by
  have hl : C5Witness.freed.agentWaiters.length = 1 := by decide +kernel
  have hl' : (reconciled C5Witness.freed available.«at»).s.agentWaiters.length = 1 := by decide +kernel
  rw [hl, hl']
  refine ⟨fun h => ?_, fun h => ?_⟩
  · unfold StartPass at h
    have hready : StartReady C5Witness.freed 0 := by decide +kernel
    have hnames : Names (some C5Witness.startPoint.point) C5Witness.freed 0 := by
      intro p hp
      cases hp
      exact ⟨by decide +kernel, by decide +kernel⟩
    obtain ⟨s', effs, hF, hP⟩ := h.1 ⟨hready, hnames⟩
    unfold StartPass at hP
    have hs := congrArg (fun R : Stepping => R.s.lastEffect) hP
    dsimp only at hs
    unfold StartFrom at hF
    dsimp only at hF
    have hOwn := hF.1 (by decide +kernel)
    unfold StartFromOwn at hOwn
    dsimp only at hOwn
    have hout := (hOwn.2.2.2 (by decide +kernel) (by decide +kernel) (by decide +kernel)).1
    rw [hout] at hs
    exact absurd hs (by decide +kernel)
  · unfold StartPass at h
    have hready : StartReady (reconciled C5Witness.freed available.«at»).s 0 := by decide +kernel
    have hnames : Names none (reconciled C5Witness.freed available.«at»).s 0 := fun p hp => by cases hp
    obtain ⟨s', effs, hF, hP⟩ := h.1 ⟨hready, hnames⟩
    unfold StartPass at hP
    have hs := congrArg (fun R : Stepping => R.s.runningAgents) hP
    dsimp only at hs
    unfold StartFrom at hF
    dsimp only at hF
    have hOwn := hF.1 (by decide +kernel)
    unfold StartFromOwn at hOwn
    dsimp only at hOwn
    have hout := (hOwn.2.2.2 (by decide +kernel) (by decide +kernel) (by decide +kernel)).1
    rw [hout] at hs
    exact absurd hs (by decide +kernel)

/-! ## The axioms check -/

/-- info: 'AccWf.StartOutputCorrupted.corruptAux_is_wrong' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms corruptAux_is_wrong
/-- info: 'AccWf.StartOutputCorrupted.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end AccWf.StartOutputCorrupted
