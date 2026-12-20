import Cores.Workflow.C5

/-!
# JoinWaitMootDropped: a return through a join wait that moots its task's owed start and asks no join

LEGION's ruling of 2026-12-20 01:54:16Z: a task that implements, whose own pull request moved after its pass and whose
join is not ready, goes back to its last implementation step through a join wait (`returnToJoin`): its owed starts are
mooted as entry superseded, and its join is asked (`EffectJoin`, reason `movedHeadJoinReason`), whose start then waits
for its inputs to pass. C5's `StepMootOK` takes that moot only beside that join (`JoinWaitByEvent`).

The plant is the copy's `step` with the join dropped: on `joinCase` (`a` implements and needs `n`, which runs; `a`
passed at `h1`, its own pull request moved to `h2`; `a`'s implementer start is owed by effect 9) a `Settle` moots `a`'s
owed start and asks no join, so nothing starts `a` again.

`refutes`: `MootOnlyAtWithdrawal` refuses the plant, whose moot has no cause. `control`: on `joinCase` the copy moots
the start beside `a`'s join of the join-wait reason at `a`'s last implementation step and leaves `a` running and waiting
for that join, the plant keeps the moot alone, and the copy's moot is `MootOK` (`control_ok`).
-/

namespace Workflow.Faults.JoinWaitMootDropped

open Workflow

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

/-- `n` implements and runs again: a task that needs it has no ready join. -/
def nTask : Task :=
  { (default : Task) with
    id := "n", line := [implStep], «at» := 1, state := TaskRunning, pass := 1, passedHead := "hn", joinedHead := "hn" }

/-- `a` implements and needs `n`; it passed at `h1`, and its own pull request moved to `h2` after its pass. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, needs := ["n"], passedHead := "h1",
    joinedHead := "h1", joinedInputs := [{ key := "head:a", head := "h1" }, { key := "n", head := "hn" }],
    readComparedKnown := true, pullState := PullRequestOpen, pullHead := "h2" }

/-- `a`'s implementer start, owed by effect 9. -/
def aOwed : Owed := { (default : Owed) with effect := 9, claim := "i", task := "a", place := 1, role := Implementer }

def joinCase : State :=
  { (default : State) with
    issue := "L-7", attests := true, runningAgentsKnown := true, tasks := [nTask, aTask], owed := [aOwed],
    lastEffect := 9 }

def settleEvent : Event := NewSettle 300

/-- The plant's effects: the copy's, without its join. -/
def droppedOut : List Effect := (step joinCase settleEvent).2.filter fun f => f.kind != EffectJoin

/-- The copy's `step`, but its `Settle` of `joinCase` asks no join. -/
def dropped (s : State) (e : Event) : State × List Effect :=
  if s = joinCase ∧ e = settleEvent then ((step s e).1, droppedOut) else step s e

theorem planted : dropped joinCase settleEvent = ((step joinCase settleEvent).1, droppedOut) := by
  simp only [dropped, and_self, ↓reduceIte]

/-- The control: the copy's `Settle` of `joinCase` moots `a`'s owed start, as entry superseded, beside `a`'s join of
the join-wait reason at its last implementation step, and leaves `a` running and waiting for that join; the plant keeps
the moot alone. -/
theorem control :
    (step joinCase settleEvent).2.map (·.kind) = [EffectMoot, EffectJoin] ∧
    ((step joinCase settleEvent).2.getD 0 default).moot.by_ = Core.EntrySuperseded ∧
    ((step joinCase settleEvent).2.getD 0 default).moot.episode = aOwed.effect ∧
    ((step joinCase settleEvent).2.getD 1 default).join.task = "a" ∧
    ((step joinCase settleEvent).2.getD 1 default).join.reason = movedHeadJoinReason ∧
    ((step joinCase settleEvent).2.getD 1 default).join.place = lastImplementation aTask ∧
    ((step joinCase settleEvent).1.tasks.getD 1 default).state = TaskRunning ∧
    ((step joinCase settleEvent).1.tasks.getD 1 default).wait = WaitJoin ∧
    droppedOut.map (·.kind) = [EffectMoot] := by
  decide +kernel

/-- The copy's moots at `joinCase` are each `MootOK`: its moot of `a`'s owed start stands by `a`'s join. -/
theorem control_ok : ∀ f ∈ (step joinCase settleEvent).2, f.kind = EffectMoot →
    Withdrawing settleEvent ∧ MootOK joinCase settleEvent (step joinCase settleEvent).2 f :=
  fun f hf hk => moot_only_at_withdrawal joinCase settleEvent f hf hk

/-- The `Settle` enters `a` at its last implementation step, 1, and at no place after its owed start's: no attestation
wait answers for the moot. -/
theorem not_entered : ¬ C5Frames.EnteredByEvent joinCase settleEvent aOwed.task (aOwed.place + 1) := by
  have hk : settleEvent.kind = EventSettle := rfl
  rintro (⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨-, h⟩)
  · rw [hk] at h; exact absurd h (by decide)
  · rw [hk] at h; exact absurd h (by decide)
  · rcases h with h | ⟨h, -⟩ <;> rw [hk] at h <;> exact absurd h (by decide)
  · rw [hk] at h; exact absurd h (by decide)
  · revert h
    unfold C5Frames.WaitingAttestationPlaceCandidate C5Frames.ReleaseEntry C5Frames.InputReturnEntry
      C5Frames.WaitingAttestationAgainCandidate
    decide +kernel

/-- `MootOnlyAtWithdrawal` refuses the plant: its moot of `a`'s owed start has no cause, no join of `a` beside it. -/
theorem refutes : ¬ MootOnlyAtWithdrawal dropped := by
  intro h
  have hf : droppedOut.getD 0 default ∈ (dropped joinCase settleEvent).2 := by
    rw [planted]; exact (by decide +kernel : droppedOut.getD 0 default ∈ droppedOut)
  have hok := (h joinCase settleEvent _ hf (by decide +kernel)).2
  rw [planted] at hok
  dsimp only at hok
  have hall : ∀ g ∈ droppedOut, g.kind = EffectMoot := by decide +kernel
  have hby : (droppedOut.getD 0 default).moot.by_ = Core.EntrySuperseded := by decide +kernel
  have hmk : (droppedOut.getD 0 default).moot.kind = ObligationStep := by decide +kernel
  rcases hok with ⟨o, ho, -, hc⟩ | ⟨hs, -⟩
  · have hoA : o = aOwed := by
      rcases ho with ho | ⟨g, hg, hgk, -⟩
      · exact (by decide +kernel : ∀ x ∈ joinCase.owed, x = aOwed) o ho
      · rw [hall g hg] at hgk; exact absurd hgk (by decide)
    subst hoA
    rcases hc with ⟨-, ⟨g, hg, hr⟩ | ⟨⟨⟨g, hg, hgk, -⟩, -⟩, -⟩ | ⟨⟨t, ht, -, hps, -⟩, -⟩ | ⟨hen, -⟩⟩ | ⟨hb, -⟩ |
      ⟨hb, -⟩
    · rcases hr with ⟨hgk | hgk, -⟩ | ⟨hgk, -⟩ | ⟨hgk, -⟩ <;> rw [hall g hg] at hgk <;> exact absurd hgk (by decide)
    · rw [hall g hg] at hgk; exact absurd hgk (by decide)
    · exact (by decide +kernel : ∀ t ∈ joinCase.tasks, t.pullState ≠ PullRequestMerged) t ht hps
    · exact not_entered (hen (by unfold C5Frames.DistinctTasks; decide +kernel))
    · rw [hby] at hb; exact absurd hb (by decide)
    · rw [hby] at hb; exact absurd hb (by decide)
  · rw [hmk] at hs; exact absurd hs (by decide)

/-- info: 'Workflow.Faults.JoinWaitMootDropped.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.JoinWaitMootDropped.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.JoinWaitMootDropped
