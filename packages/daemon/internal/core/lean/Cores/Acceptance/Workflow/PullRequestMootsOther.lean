import Cores.Workflow.PullRequestRules
import Cores.Workflow.C5

/-!
# Acceptance at 4426a10b6bae: a pull request event that changes nothing may moot an owed task

R7: "An obligation is also closed as moot when the event that created it is undone by a named withdrawing event of its
producer ... No other event removes an obligation." doc.go "Rules of Step", A PullRequest event: "A PullRequest event p
at time t changes nothing where p is not Own." doc.go "To settle the attestations" asks a `join` only of a settle's
rejoin, and doc.go "Effects", join names what a join carries.

`MootOnlyAtWithdrawal` (`C5.lean:3798-3800`) asks that the event be `Withdrawing` (any pull request event is) and that
the moot be `MootOK`. `StepMootOK`'s entry-superseded arm (`C5.lean:180-184`) accepts as the cause any `join` effect of
the same step whose task is the owed task's (`g.kind = EffectJoin ∧ g.join.task = o.task`): it ties the cause neither
to the event, nor to the owed task's place and role, nor to a join the rule asks. B4's restart was rejected only by
`Withdrawing` excluding a restart and by the restart's own statement (both since gone with the restart event); a pull
request event has neither guard, and no
registered statement reads a pull request event's output (`PullRequestSilent.lean`).

`broken` is `Workflow.step` with one change: on `C5Witness.owing (C5Witness.at_ 2) (owedAt 2 Implementer "i")`
(task `a`'s implementer owed by effect 9), a pull request event that is not `a`'s own drops the owed task and emits a
`moot` of its obligation by `entry_superseded` and a `join` of `a` nobody asked. At 4426a10b6bae `satisfies_all`
proved it satisfies `ValidReportAdvances` and all fifteen statements of `AccWf.Transport.AllC5`. `differs`: the copy
changes nothing at that event; `broken` withdraws the obligation, and the delivery of effect 9 then closes nothing.

## Restated at 57f5eba35f98

`PullRequestEventRule` (`Cores/Workflow/PullRequestRules.lean`) states doc.go "Rules of Step", A PullRequest event over
a step function: a pull request event that is not Own changes nothing. `refutes`, in place of `satisfies_all`, proves
that `broken` does not meet it: at `e0`, not task `a`'s own, `broken` drops `a`'s owed task and emits a moot and a join.

`AllC5` served only `satisfies_all`, which `refutes` replaces, so `Cores.Acceptance.Workflow.Transport` is no longer
imported. `paired` keeps the planted moot's pairing fact.

## Restated when C5 gated the join cause

C5's join cause now asks that the event run the settle pass (`C5Frames.JoinedByEvent`): only a taken report or a
`Settle` runs it, so a join at a pull request event answers for nothing. `moot_refused`, in place of `moot_ok`, proves the
planted moot is no `MootOK`, and `refutes_moot` that `broken` does not meet `MootOnlyAtWithdrawal`.
-/

namespace AccCoreWf.PullRequestMootsOther

open Workflow

def s0 : State := C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")

/-- A pull request event that is not task `a`'s own: number 8, where `s0`'s PullRequest has number 0. Restated for S1:
the event carries no Own, so "not `a`'s own" is a pull request other than the one `s0` holds. -/
def e0 : Event := NewPullRequest 300
  { task := "a", tells := false, pullRequest := { (default : PullRequest) with number := 8 } }

def moot : Effect :=
  { (default : Effect) with
    kind := EffectMoot
    moot := { kind := ObligationStep, subject := subjectOf "L-7" "a" 2 Implementer 1, episode := 9,
              by_ := Core.EntrySuperseded } }

def join : Effect := { (default : Effect) with kind := EffectJoin, join.task := "a" }

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ({ s with owed := [] }, [moot, join]) else step s e

theorem broken_other {s : State} {e : Event} (h : ¬ (s = s0 ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem planted : broken s0 e0 = ({ s0 with owed := [] }, [moot, join]) := by
  simp only [broken, and_self, ↓reduceIte]

theorem broken_kind {s : State} {e : Event} (h : ¬ e.kind = EventPullRequest) : broken s e = step s e :=
  broken_other fun h' => h (by rw [h'.2]; rfl)

/-- The event is not task `a`'s own and has no cause, and task `a` owes no step a run again at a merge (its line has
no merge), so it enters no task at any place. -/
theorem not_entered (task : String) (place : Int64) : ¬ C5Frames.EnteredByEvent s0 e0 task place := by
  have hrr : ∀ t ∈ s0.tasks, t.reruns = [] ∧ stalePlaces s0 t true = [] := by decide +kernel
  have hre : ¬ C5Frames.RerunEntry s0 task place := by
    rintro ⟨t, ht, -, hp⟩
    rw [(hrr t ht).1, (hrr t ht).2] at hp
    simp at hp
  rintro (⟨hk, -⟩ | ⟨-, hpc | hpc | ⟨hc, -⟩ | hpc⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩)
  · exact absurd hk (by decide)
  · unfold C5Frames.PullRequestPlaceCandidate at hpc
    exact absurd hpc.1 (by decide)
  · unfold C5Frames.RoundEntry at hpc
    exact hpc.1 rfl
  · exact hc rfl
  · exact hre hpc
  · rcases hk with hk | ⟨hk, -⟩ <;> exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)

/-- The moot is no `MootOK` at the planted input: no owe, held start or merge of `a` answers for it, a pull request
event rejoins nothing, and it is no round's moot (its kind is the step obligation's). Restated when the forward-merge
comparison was deleted (INFRA-3570 spec v117, R13, with the owner's answer to D7: `MootOK` lost its comparison arm) and
again when INFRA-6532 spec R7, revised 2026-12-19, gave `MootOK` its round arm (`RoundMootOK`). -/
theorem moot_refused : ¬ MootOK s0 e0 [moot, join] moot := by
  have hno : ∀ g ∈ [moot, join], ¬ ((g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∨ g.kind = EffectTakeMerge) := by
    decide
  rintro (⟨o, -, -, hc⟩ | ⟨hk, -⟩ | ⟨hk, -⟩)
  · rcases hc with ⟨-, ⟨g, hg, ⟨hk, -⟩ | ⟨-, -, ⟨⟨hk, -⟩ | hk, -⟩⟩⟩ | ⟨⟨⟨g, hg, hk, -⟩, -⟩, -⟩ |
      ⟨⟨t, ht, -, hb, -⟩, -⟩ | ⟨hen, -⟩ | hrs⟩ | ⟨h1, -⟩ | ⟨h1, -⟩
    · exact hno g hg (Or.inl hk)
    · exact absurd hk (by decide)
    · exact absurd hk (by decide)
    · exact hno g hg (Or.inr hk)
    · exact (by decide +kernel : ∀ t ∈ s0.tasks, t.pullState ≠ PullRequestMerged) t ht hb
    · exact not_entered _ _ (hen (by unfold C5Frames.DistinctTasks; decide +kernel))
    · obtain ⟨-, t, ht, -, hp, -⟩ := hrs
      rw [(by decide +kernel : ∀ u ∈ s0.tasks, u.reruns = []) t ht] at hp
      exact absurd hp (by simp)
    · exact absurd h1 (by decide)
    · exact absurd h1 (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)

/-- `broken` does not meet `MootOnlyAtWithdrawal`: its moot at `e0` is no `MootOK`. -/
theorem refutes_moot : ¬ MootOnlyAtWithdrawal broken := fun h => by
  have hf : moot ∈ (broken s0 e0).2 := by rw [planted]; simp
  have hok := (h s0 e0 moot hf rfl).2
  simp only [planted] at hok
  exact moot_refused hok

theorem paired : Paired s0 [moot, join] := by
  simp only [Paired, show expects s0 moot = none by decide]
  exact ⟨by decide, by decide, by decide, by decide, by decide⟩

/--
info: 'AccCoreWf.PullRequestMootsOther.moot_refused' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms moot_refused
/--
info: 'AccCoreWf.PullRequestMootsOther.refutes_moot' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_moot
/-- info: 'AccCoreWf.PullRequestMootsOther.paired' depends on axioms: [propext] -/
#guard_msgs in #print axioms paired

/-- The copy changes nothing at the event (it is not `a`'s own); `broken` moots `a`'s owed obligation and forgets it,
so the delivery of effect 9 then closes nothing, where after the copy it closes the obligation as delivered. -/
theorem differs :
    step s0 e0 = (s0, []) ∧ (broken s0 e0).1.owed = [] ∧ s0.owed ≠ [] ∧
    (step (step s0 e0).1 (NewDelivered 400 9)).2.any (fun f => f.kind == EffectClose) = true ∧
    step (broken s0 e0).1 (NewDelivered 400 9) = ((broken s0 e0).1, []) := by
  decide +kernel

/-- `broken` does not meet doc.go "Rules of Step", A PullRequest event (`PullRequestEventRule`): `e0` is not task `a`'s
own and has no cause, so the rule asks that it change nothing, and `broken` emits a moot and a join at it. -/
theorem refutes : ¬ PullRequestEventRule broken := fun h => by
  have hn : ¬ PullRequestRules.Own s0 e0.pullRequest := by decide
  have h1 : broken s0 e0 = (s0, []) := (rule_unreplaced h s0 e0 rfl rfl (by decide +kernel)).trans (by
    unfold PullRequestRules.outcome
    simp only [hn, not_false_eq_true, ↓reduceIte])
  rw [planted] at h1
  exact List.cons_ne_nil _ _ (congrArg Prod.snd h1)

/-- info: 'AccCoreWf.PullRequestMootsOther.broken_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms broken_other
/-- info: 'AccCoreWf.PullRequestMootsOther.planted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planted
/-- info: 'AccCoreWf.PullRequestMootsOther.broken_kind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms broken_kind
/-- info: 'AccCoreWf.PullRequestMootsOther.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs
/-- info: 'AccCoreWf.PullRequestMootsOther.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end AccCoreWf.PullRequestMootsOther
