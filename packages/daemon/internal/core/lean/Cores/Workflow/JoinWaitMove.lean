import Cores.Workflow.C5Settle
import Cores.Workflow.Progress

/-!
# A moot under C5's join-wait case leaves its task a next move (INFRA-6532)

LEGION's ruling of 2026-12-20 01:54:16Z returns a task whose own pull request moved after its pass, and whose join is
not ready, through a join wait (`returnToJoin`): its owed start is mooted by `EntrySuperseded` and its join is asked.
`StepMootOK` allows that moot by its join-wait case: a `join` of the moot's task in the same step, with the moved-head
reason (`movedHeadJoinReason`), at the place `JoinWaitByEvent` names. `moot_only_at_withdrawal` holds every moot of the
copy's step to one of `StepMootOK`'s cases, so a moot allowed by this case comes with that task's join in the same step.

`join_wait_moot_next_move` states what follows: the step leaves the moot's task running at that join's place, its last
implementation step, and waiting for its join, so the task has a next move, the join (`Progress.NextMove.join`, M5). The
owed start is replaced by a join wait, not dropped. `JoinWaitMootExact` (`C5Settle.lean`) is the same fact without
`NextMove`; `Faults/JoinWaitMootDropped.lean` (a moot with no join) and `Faults/JoinWaitMootOther.lean` (a moot of
another task's start beside the join) are each refused by `moot_only_at_withdrawal`.
-/

namespace Workflow

/-- Every moot by `EntrySuperseded` of an owed `o` that `StepMootOK`'s join-wait case allows (a join of `o`'s task in
the same step, of the moved-head reason, at the place `JoinWaitByEvent` names) comes with that join, and the step
leaves `o`'s task running at that join's place, its last implementation step, with a next move: the join (M5). -/
def JoinWaitMootNextMove (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (e : Event), C5Frames.DistinctTasks s →
    ∀ f ∈ (stepFn s e).2, f.kind = EffectMoot → ∀ o : Owed,
      f.moot = { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
                 episode := o.effect, by_ := Core.EntrySuperseded } →
      (∃ g ∈ (stepFn s e).2, g.kind = EffectJoin ∧ g.join.task = o.task ∧ g.join.reason = movedHeadJoinReason ∧
        JoinWaitByEvent s e o.task g.join.place) →
      ∃ g ∈ (stepFn s e).2, g.kind = EffectJoin ∧ g.join.task = o.task ∧ g.join.reason = movedHeadJoinReason ∧
        ∃ t ∈ (stepFn s e).1.tasks, t.id = o.task ∧ t.«at» = g.join.place ∧ g.join.place = lastImplementation t ∧
          Progress.NextMove reaches (stepFn s e).1 t

/-- The copy's `step` meets `JoinWaitMootNextMove`, from `joinWait_moot_exact` and `NextMove.join`. -/
theorem join_wait_moot_next_move : JoinWaitMootNextMove step := by
  intro reaches s e hN f hf hk o hm ⟨g, hg, hgk, hgt, hgr, hgw⟩
  obtain ⟨t, ht, hid, hrun, hwait, hat, hplace⟩ :=
    joinWait_moot_exact s e hN f hf hk o g hm hg hgk hgt hgr hgw
  exact ⟨g, hg, hgk, hgt, hgr, t, ht, hid, hat, hplace, Progress.NextMove.join hrun hwait⟩

/-- info: 'Workflow.join_wait_moot_next_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms join_wait_moot_next_move

end Workflow
