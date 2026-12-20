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
`start_point`'s and `agent_available`'s clauses. `refutes` shows that its output at each of the two inputs is not the
passes those clauses require (`startPasses`, LEGION's ruling of 2026-12-19 11:23:24Z): the first pass starts `a`'s held
start (`startPass_spec`, `StartFrom`) and frees no agent, so it is the last (`StartPasses.startPasses_once`); at the
work point its counter, and at the agent-available fact its running agents, differ from what that start leaves.
`corruptAux_is_wrong` is the control: the copy's counter is not 0 and its running agents are not the invented ones.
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

/-- The work point of `a`'s held start, from `freed` as it is. -/
def atPoint : Stepping := { s := C5Witness.freed, effects := [], «at» := C5Witness.startPoint.«at» }

/-- The output `corruptAux` gives at each input is neither clause's: not the passes `start_point` requires at the work
point of `a`'s held start, and not the ones `agent_available` requires at the agent-available fact. -/
theorem refutes :
    corruptAux C5Witness.freed C5Witness.startPoint ≠
      ((startPasses C5Witness.freed.generation (some C5Witness.startPoint.point)
          (C5Witness.freed.agentWaiters.length + 1) atPoint).s,
        (startPasses C5Witness.freed.generation (some C5Witness.startPoint.point)
          (C5Witness.freed.agentWaiters.length + 1) atPoint).effects) ∧
    corruptAux C5Witness.freed available ≠
      ((startPasses available.agentGeneration none
          ((reconciled C5Witness.freed available.«at»).s.agentWaiters.length + 1)
          (reconciled C5Witness.freed available.«at»)).s,
        (startPasses available.agentGeneration none
          ((reconciled C5Witness.freed available.«at»).s.agentWaiters.length + 1)
          (reconciled C5Witness.freed available.«at»)).effects) := by
  refine ⟨fun h => ?_, fun h => ?_⟩
  · have hpass := startPass_spec atPoint C5Witness.freed.generation (some C5Witness.startPoint.point) rfl
    have hl : atPoint.s.agentWaiters.length = 1 := by decide +kernel
    rw [hl] at hpass
    unfold StartPass at hpass
    have hready : StartReady C5Witness.freed 0 := by decide +kernel
    have hnames : Names (some C5Witness.startPoint.point) C5Witness.freed 0 := by
      intro p hp
      cases hp
      exact ⟨by decide +kernel, by decide +kernel⟩
    obtain ⟨s', effs, hF, hP⟩ := hpass.1 ⟨hready, hnames⟩
    unfold StartPass at hP
    have hs : (startPass atPoint C5Witness.freed.generation (some C5Witness.startPoint.point)).s = s' :=
      congrArg Stepping.s hP
    have hfree : freesAgent atPoint.s
        (startPass atPoint C5Witness.freed.generation (some C5Witness.startPoint.point)).s = false := by
      decide +kernel
    rw [StartPasses.startPasses_once _ _ _ _ hfree] at h
    have hc := congrArg (fun r : State × List Effect => r.1.lastEffect) h
    dsimp only at hc
    rw [hs] at hc
    unfold StartFrom at hF
    dsimp only at hF
    have hout := (hF.2.2.2.1 (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)).1
    rw [hout] at hc
    exact absurd hc (by decide +kernel)
  · have hpass := startPass_spec (reconciled C5Witness.freed available.«at») available.agentGeneration none rfl
    have hl : (reconciled C5Witness.freed available.«at»).s.agentWaiters.length = 1 := by decide +kernel
    rw [hl] at hpass
    unfold StartPass at hpass
    have hready : StartReady (reconciled C5Witness.freed available.«at»).s 0 := by decide +kernel
    have hnames : Names none (reconciled C5Witness.freed available.«at»).s 0 := fun p hp => by cases hp
    obtain ⟨s', effs, hF, hP⟩ := hpass.1 ⟨hready, hnames⟩
    unfold StartPass at hP
    have hs : (startPass (reconciled C5Witness.freed available.«at») available.agentGeneration none).s = s' :=
      congrArg Stepping.s hP
    have hfree : freesAgent (reconciled C5Witness.freed available.«at»).s
        (startPass (reconciled C5Witness.freed available.«at») available.agentGeneration none).s = false := by
      decide +kernel
    rw [StartPasses.startPasses_once _ _ _ _ hfree] at h
    have hc := congrArg (fun r : State × List Effect => r.1.runningAgents) h
    dsimp only at hc
    rw [hs] at hc
    unfold StartFrom at hF
    dsimp only at hF
    have hout := (hF.2.2.2.1 (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)).1
    rw [hout] at hc
    exact absurd hc (by decide +kernel)

/-! ## The axioms check -/

/-- info: 'AccWf.StartOutputCorrupted.corruptAux_is_wrong' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms corruptAux_is_wrong
/-- info: 'AccWf.StartOutputCorrupted.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end AccWf.StartOutputCorrupted
