import Cores.Workflow.C5

/-!
# JoinWaitMootOther: a return through a join wait that moots another task's owed start

LEGION's ruling of 2026-12-20 01:54:16Z: a task that implements, whose own pull request moved after its pass and whose
join is not ready, goes back to its last implementation step through a join wait (`returnToJoin`): the owed starts of
that task alone are mooted as entry superseded, and its join is asked (`EffectJoin`, reason `movedHeadJoinReason`).
C5's `StepMootOK` takes such a moot only for the task of the join (`JoinWaitByEvent`, `g.join.task = o.task`).

The plant is the copy's `step`, but on `otherCase` (`a` implements and needs `n`, which runs; `a` passed at `h1`, its
own pull request moved to `h2`; `n`'s implementer start is owed by effect 9) its `Settle` asks `a`'s join, as the copy
does, and also moots `n`'s owed start, as entry superseded, though `n` stays where it runs.

`refutes`: `MootOnlyAtWithdrawal` refuses the plant: no effect answers for the moot of `n`'s start, `a`'s join being
of another task. `control`: on `otherCase` the copy asks `a`'s join of the join-wait reason at `a`'s last implementation
step, moots nothing, and keeps `n`'s start owed; the plant emits the same join beside its moot of `n`'s start.
-/

namespace Workflow.Faults.JoinWaitMootOther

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

/-- `n`'s implementer start, owed by effect 9. -/
def nOwed : Owed := { (default : Owed) with effect := 9, claim := "i", task := "n", place := 1, role := Implementer }

def otherCase : State :=
  { (default : State) with
    issue := "L-7", attests := true, runningAgentsKnown := true, tasks := [nTask, aTask], owed := [nOwed],
    lastEffect := 9 }

def settleEvent : Event := NewSettle 300

/-- The moot of `n`'s owed start, as entry superseded. -/
def nMoot : Effect :=
  { (default : Effect) with
    id := 10, kind := EffectMoot,
    moot := { kind := ObligationStep, subject := subjectOf "L-7" "n" 1 Implementer 0, episode := 9,
              by_ := Core.EntrySuperseded } }

/-- The plant's effects: the moot of `n`'s owed start, then the copy's. -/
def otherOut : List Effect := nMoot :: (step otherCase settleEvent).2

/-- The copy's `step`, but its `Settle` of `otherCase` also withdraws `n`'s owed start. -/
def other (s : State) (e : Event) : State × List Effect :=
  if s = otherCase ∧ e = settleEvent then ({ (step s e).1 with owed := [] }, otherOut) else step s e

theorem planted : other otherCase settleEvent = ({ (step otherCase settleEvent).1 with owed := [] }, otherOut) := by
  simp only [other, and_self, ↓reduceIte]

/-- The control: the copy's `Settle` of `otherCase` asks `a`'s join of the join-wait reason at `a`'s last
implementation step, moots nothing, leaves `a` running and waiting for that join, and keeps `n`'s start owed; the plant
emits the same join beside its moot of `n`'s start. -/
theorem control :
    (step otherCase settleEvent).2.map (·.kind) = [EffectJoin] ∧
    ((step otherCase settleEvent).2.getD 0 default).join.task = "a" ∧
    ((step otherCase settleEvent).2.getD 0 default).join.reason = movedHeadJoinReason ∧
    ((step otherCase settleEvent).2.getD 0 default).join.place = lastImplementation aTask ∧
    ((step otherCase settleEvent).1.tasks.getD 1 default).state = TaskRunning ∧
    ((step otherCase settleEvent).1.tasks.getD 1 default).wait = WaitJoin ∧
    (step otherCase settleEvent).1.owed = [nOwed] ∧
    otherOut.map (·.kind) = [EffectMoot, EffectJoin] ∧
    (otherOut.getD 1 default).join.task = "a" ∧ (otherOut.getD 1 default).join.reason = movedHeadJoinReason := by
  decide +kernel

/-- The `Settle` enters `n` at no place: `n` runs, waiting for nothing, and its last implementation step is its own
place, 1. So no attestation wait answers for the moot of its start. -/
theorem not_entered : ¬ C5Frames.EnteredByEvent otherCase settleEvent nOwed.task (nOwed.place + 1) := by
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

/-- `MootOnlyAtWithdrawal` refuses the plant: no effect answers for its moot of `n`'s start; its one join is `a`'s. -/
theorem refutes : ¬ MootOnlyAtWithdrawal other := by
  intro h
  have hf : nMoot ∈ (other otherCase settleEvent).2 := by rw [planted]; exact List.mem_cons_self
  have hok := (h otherCase settleEvent _ hf rfl).2
  rw [planted] at hok
  dsimp only at hok
  have hno : ∀ g ∈ otherOut, g.kind ≠ EffectOweTask ∧ g.kind ≠ EffectOweEntry ∧ g.kind ≠ EffectAwaitAgent ∧
      g.kind ≠ EffectTakeMerge := by decide +kernel
  have hjoin : ∀ g ∈ otherOut, g.kind = EffectJoin → g.join.task = "a" := by decide +kernel
  rcases hok with ⟨o, ho, -, hc⟩ | ⟨hs, -⟩
  · have hoN : o = nOwed := by
      rcases ho with ho | ⟨g, hg, hgk, -⟩
      · exact (by decide +kernel : ∀ x ∈ otherCase.owed, x = nOwed) o ho
      · rcases hgk with hgk | hgk
        · exact absurd hgk (hno g hg).1
        · exact absurd hgk (hno g hg).2.1
    subst hoN
    rcases hc with ⟨-, ⟨g, hg, hr⟩ | ⟨⟨⟨g, hg, hgk, -⟩, -⟩, -⟩ | ⟨⟨t, ht, -, hps, -⟩, -⟩ | ⟨hen, -⟩⟩ | ⟨hb, -⟩ |
      ⟨hb, -⟩
    · rcases hr with ⟨hgk | hgk, -⟩ | ⟨hgk, ht, -⟩ | ⟨hgk, ht, -⟩
      · exact absurd hgk (hno g hg).1
      · exact absurd hgk (hno g hg).2.2.1
      · exact absurd ((hjoin g hg hgk).symm.trans ht) (by decide)
      · exact absurd ((hjoin g hg hgk).symm.trans ht) (by decide)
    · exact absurd hgk (hno g hg).2.2.2
    · exact (by decide +kernel : ∀ t ∈ otherCase.tasks, t.pullState ≠ PullRequestMerged) t ht hps
    · exact not_entered (hen (by unfold C5Frames.DistinctTasks; decide +kernel))
    · exact absurd hb (by decide)
    · exact absurd hb (by decide)
  · exact absurd hs (by decide)

/-- info: 'Workflow.Faults.JoinWaitMootOther.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.JoinWaitMootOther.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.JoinWaitMootOther
