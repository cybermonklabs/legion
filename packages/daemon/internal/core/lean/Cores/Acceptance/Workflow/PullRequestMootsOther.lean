import Cores.Workflow.PullRequestRules
-- import Cores.Workflow.Proofs
-- import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance at 4426a10b6bae: a pull request event that changes nothing may moot an owed task

R7: "An obligation is also closed as moot when the event that created it is undone by a named withdrawing event of its
producer ... No other event removes an obligation." doc.go:663: "A PullRequest event p at time t changes nothing where
p is not Own." doc.go:654-657 asks a `join` only of a settle's rejoin, and doc.go:323-327 names what a join carries.

`MootOnlyAtWithdrawal` (`C5.lean:3798-3800`) asks that the event be `Withdrawing` (any pull request event is) and that
the moot be `MootOK`. `StepMootOK`'s entry-superseded arm (`C5.lean:180-184`) accepts as the cause any `join` effect of
the same step whose task is the owed task's (`g.kind = EffectJoin ∧ g.join.task = o.task`): it ties the cause neither
to the event, nor to the owed task's place and role, nor to a join the rule asks. B4's restart was rejected only by
`Withdrawing` excluding a restart and by `RestartChangesNothing`; a pull request event has neither guard, and no
registered statement reads a pull request event's output (`PullRequestSilent.lean`).

`broken` is `Workflow.step` with one change: on `C5Witness.owing (C5Witness.at_ 2) (owedAt 2 Implementer "i")`
(task `a`'s implementer owed by effect 9), a pull request event that is not `a`'s own drops the owed task and emits a
`moot` of its obligation by `entry_superseded` and a `join` of `a` nobody asked. At 4426a10b6bae `satisfies_all`
proved it satisfies `ValidReportAdvances` and all fifteen statements of `AccWf.Transport.AllC5`. `differs`: the copy
changes nothing at that event; `broken` withdraws the obligation, and the delivery of effect 9 then closes nothing.

## Restated at 57f5eba35f98

`PullRequestEventRule` (`Cores/Workflow/PullRequestRules.lean`) states doc.go:667-674 over a step function: a pull
request event that is not Own changes nothing. `refutes`, in place of `satisfies_all`, proves that `broken` does not
meet it: at `e0`, not task `a`'s own, `broken` drops `a`'s owed task and emits a moot and a join.

`Cores.Workflow.Proofs` and `Cores.Workflow.C5` do not build at 57f5eba35f98, and both imports are commented out.
`AllC5` served only `satisfies_all`. The fixtures `C5Witness.at_`, `C5Witness.owedAt` and `C5Witness.owing` that `s0`
reads are copied below from `C5.lean:4291-4308, 4341-4344` at 57f5eba35f98. `moot_ok` and `paired` read C5's
`MootOK`, `Paired` and `expects`, so their text stays below in a comment until C5 builds again.
-/

namespace AccCoreWf.PullRequestMootsOther

open Workflow

/-! The fixtures of `Workflow.C5Witness` that `s0` reads (`C5.lean:4291-4308, 4341-4344` at 57f5eba35f98), copied as
they are. -/
namespace C5Witness

def line : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t" },
    { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v" } ]

def run (place : Int64) (role claim : String) (entry : Int64) : Run :=
  { (default : Run) with task := "a", place, role, claim, entry, given := true }

def runs : List Run := [run 1 Planner "p" 1, run 2 Implementer "i" 1, run 3 Tester "t" 1, run 4 Reviewer "v" 1]

/-- Task `a` running at `place`, each step before it and its own entered once. -/
def at_ (place : Int64) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" },
    tasks := [{ (default : Task) with id := "a", line, «at» := place, state := TaskRunning }],
    runs := runs.take place.toNatClampNeg }

def owedAt (place : Int64) (role claim : String) (task : String := "a") : Owed :=
  { effect := 9, claim, task, place, role, entry := 1 }

def owing (s : State) (o : Owed) : State := { s with owed := [o], lastEffect := 9 }

end C5Witness

def s0 : State := C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")

/-- A pull request event that is not task `a`'s own. -/
def e0 : Event := NewPullRequest 300 { task := "a", own := false, tells := false, pullRequest := default }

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

/- Wait on `Cores.Workflow.C5` (`MootOK`, `Paired`, `expects`, `paired_next`, `paired_prev`), which does not build at
57f5eba35f98:

/-- The moot is `MootOK` at the planted input: the owed task's obligation, entry superseded, caused by the `join`. -/
theorem moot_ok : MootOK s0 e0 [moot, join] moot := by
  refine Or.inl ⟨C5Witness.owedAt 2 Implementer "i", Or.inl ?_, ?_, Or.inr (Or.inl ⟨rfl, Or.inl ⟨join, ?_, Or.inr ⟨rfl, rfl⟩⟩⟩)⟩
  all_goals decide +kernel

theorem paired : Paired s0 [moot, join] := by
  simp only [Paired, show expects s0 moot = none by decide]
  exact ⟨by decide, by decide, by decide⟩

/-- info: 'AccCoreWf.PullRequestMootsOther.moot_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_ok
-/

/-- The copy changes nothing at the event (it is not `a`'s own); `broken` moots `a`'s owed obligation and forgets it,
so the delivery of effect 9 then closes nothing, where after the copy it closes the obligation as delivered. -/
theorem differs :
    step s0 e0 = (s0, []) ∧ (broken s0 e0).1.owed = [] ∧ s0.owed ≠ [] ∧
    (step (step s0 e0).1 (NewDelivered 400 9)).2.any (fun f => f.kind == EffectClose) = true ∧
    step (broken s0 e0).1 (NewDelivered 400 9) = ((broken s0 e0).1, []) := by
  decide +kernel

/-- `broken` does not meet doc.go:667-674 (`PullRequestEventRule`): `e0` is not task `a`'s own, so the rule asks that
it change nothing, and `broken` emits a moot and a join at it. -/
theorem refutes : ¬ PullRequestEventRule broken := fun h => by
  have h1 : broken s0 e0 = (s0, []) := h s0 e0 rfl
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
