import Cores.Workflow.DoneOnly
import Cores.Workflow.VersionRules

/-!
# MarkReadByAttester: what an attester reads depends on the carried mark of the task it reads

An attesting step of a task that implements nothing reads each implementation input whose carried mark is unset
(`attestedInputs`, `endedUnmerged`), and a return to the input's own work ends that mark (`returnInput`), as a rejoin
ends a task's (`SettleAttest.Rejoined`). So three statements that read attesters through the shapes and views alone are
false:

- `congr_needs_mark`: `DoneOnly.attested_congr` without its premise on the read task's mark (a task marked in the first
  state is marked in the second). On `markState true` and `markState false` (attests, shapes and evidence equal; `a`
  marked in the first, unmarked in the second), every attester of `a` holds a pass for it in the first (`t` does not
  read `a`, which is marked) and not in the second (`t` reads `a` and holds no pass). `same_mark_control`: two states of
  the same mark, which differ in the tester's wait, agree, as `attested_congr` gives.
- `agree_needs_mark`: the equality of attested inputs over tasks of one view (`Progress.Close.ViewsAgree`), whose
  views let a mark end. `returnInput` sends `a`, marked, back to its implementation, which ends its mark: the tasks
  before and after are of one view, and `t` reads `a` after and not before. `return_control`: where `a` is unmarked
  before its return, `t` reads it before and after alike.
- `rej_needs_mark`: `RejoinMono`'s equality of attested inputs over a state and the state with some tasks rejoined or
  held (`RejoinMono.Rej`, which lets a rejoin take any task). Rejoining `a`, marked, ends its mark: `t` reads `a` after
  and not before. `RejoinMono.attestedInputs_rej` now states the exact relation: what a step reads before is what it
  reads after but the inputs marked before. `rejoin_control`: where `a` is unmarked, `t` reads it before and after its
  rejoin alike.
-/

namespace Workflow.Witnesses.MarkReadByAttester

open Workflow Workflow.VersionRules

/-- `a`, an implementer done at `h1`, its line no attesting step; its carried mark `m`. -/
def aTask (m : Bool) : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "h1",
                          endedUnmerged := m }

/-- `a` and its tester `t`, on a plan that attests, with no evidence. -/
def markState (m : Bool) : State := { (default : State) with attests := true, tasks := [aTask m, tTesting] }

/-- Where `a` is marked, no attester reads it: every attester of `a` holds a pass for it, there being none. -/
theorem marked_attested : DoneOnly.AttestedAtHead (markState true) "a" "h1" := by
  intro X hX k hk _ hin
  exfalso
  simp [markState] at hX
  rcases hX with rfl | rfl
  · have hk0 : k = 0 := by simp [aTask] at hk; omega
    subst hk0
    revert hin
    decide +kernel
  · have hk0 : k = 0 := by simp [tTesting] at hk; omega
    subst hk0
    revert hin
    decide +kernel

/-- Where `a` is unmarked, `t` reads it at its step and holds no pass for it. -/
theorem unmarked_unattested : ¬ DoneOnly.AttestedAtHead (markState false) "a" "h1" := by
  intro h
  obtain ⟨e, he, -⟩ := h tTesting (by decide +kernel) 0 (by decide +kernel) (by decide +kernel) (by decide +kernel)
  exact List.not_mem_nil he

/-- **`a`'s mark decides whether `t` reads it**: the two states have the same attests, shapes and evidence, and `a`
differs only in its mark; every attester of `a` holds a pass for it where `a` is marked, and not where it is not. -/
theorem marked_unread :
    (markState true).attests = (markState false).attests ∧
      (markState true).tasks.map DoneOnly.shape = (markState false).tasks.map DoneOnly.shape ∧
      (markState true).evidence = (markState false).evidence ∧
      aTask false = { aTask true with endedUnmerged := false } ∧
      attestedInputs (markState true) tTesting 1 = [] ∧ attestedInputs (markState false) tTesting 1 = ["a"] ∧
      DoneOnly.AttestedAtHead (markState true) "a" "h1" ∧ ¬ DoneOnly.AttestedAtHead (markState false) "a" "h1" := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, marked_attested, unmarked_unattested⟩ <;> decide +kernel

/-- **`attested_congr` needs its premise on the read task's mark**: without it (here `a` is marked in the first state
and not in the second), the statement is false. -/
theorem congr_needs_mark :
    ¬ (∀ (s s' : State) (id head : String), s.attests = s'.attests →
      s.tasks.map DoneOnly.shape = s'.tasks.map DoneOnly.shape → s.evidence = s'.evidence →
      DoneOnly.AttestedAtHead s id head → DoneOnly.AttestedAtHead s' id head) := by
  intro h
  obtain ⟨ha, hs, he, -, -, -, h1, h2⟩ := marked_unread
  exact h2 (h (markState true) (markState false) "a" "h1" ha hs he h1)

/-- `t`'s pass of `a` at `h1`, read at `r`. -/
def tPassA : Attestation :=
  { (default : Attestation) with task := "a", attester := "t", position := 1, verdict := VerdictPass,
                                 sourceHead := "h1", readHead := "r" }

/-- `a` unmarked and `t` waiting `w`, with `t`'s pass of `a`. -/
def passState (w : String) : State :=
  { markState false with tasks := [aTask false, { tTesting with wait := w }], evidence := [tPassA] }

/-- **Control**: two states of the same mark, which differ in the tester's wait alone, agree: every attester of `a`
holds a pass for it in both, the second by `attested_congr`. -/
theorem same_mark_control :
    DoneOnly.AttestedAtHead (passState "") "a" "h1" ∧ DoneOnly.AttestedAtHead (passState WaitAttestation) "a" "h1" := by
  have h1 : DoneOnly.AttestedAtHead (passState "") "a" "h1" := by
    intro X hX k hk hp hin
    simp [passState] at hX
    rcases hX with rfl | rfl
    · exfalso
      have hk0 : k = 0 := by simp [aTask] at hk; omega
      subst hk0
      revert hin
      decide +kernel
    · have hk0 : k = 0 := by simp [tTesting] at hk; omega
      subst hk0
      exact ⟨tPassA, by simp [passState], rfl, rfl, by decide, rfl, rfl, by decide⟩
  have hsubset : DoneOnly.ReadsSubset (passState "") (passState WaitAttestation) "a" := by
    intro X hX k hk _ hin
    simp [passState] at hX
    rcases hX with rfl | rfl
    · exact ⟨aTask false, by simp [passState], rfl, hin⟩
    · have hk0 : k = 0 := by simp [tTesting] at hk; omega
      subst hk0
      exact ⟨{ tTesting with wait := "" }, by simp [passState], rfl, by decide +kernel⟩
  exact ⟨h1, DoneOnly.attested_congr (s := passState "") (s' := passState WaitAttestation) rfl (by decide +kernel) rfl
    (by decide +kernel) hsubset h1⟩

/-- The stepping of `markState m`. -/
def markStepping (m : Bool) : Stepping := { s := markState m, effects := [], «at» := 100 }

/-- `a` as `returnInput` leaves it at its implementation: running, its count of returns raised, unmarked. -/
def aReturned (m : Bool) : Task :=
  { aTask m with state := TaskRunning, pass := 1, endedUnmerged := false }

/-- The tasks after `a`'s return. -/
def afterReturn (m : Bool) : State := { markState m with tasks := [aReturned m, tTesting] }

/-- The tasks before and after a return are of one view: only `a`'s state, count of returns and mark changed. -/
theorem views_agree (m : Bool) : Progress.Close.ViewsAgree (markState m).tasks (afterReturn m).tasks := by
  refine ⟨rfl, fun j => ?_⟩
  rcases j with _ | _ | j
  · cases m <;> (unfold Progress.Close.SameView; decide +kernel)
  · exact Progress.Close.SameView.refl _
  · exact Progress.Close.SameView.refl _

/-- **`a`'s return ends its mark, and `t` reads it after**: `returnInput` leaves `afterReturn true`'s tasks; `t` reads
nothing of `a` before the return and reads `a` after. -/
theorem returned_read :
    (returnInput (markStepping true) "a" 1 default default).s.tasks = (afterReturn true).tasks ∧
      (afterReturn true).attests = (markState true).attests ∧
      attestedInputs (markState true) tTesting 1 = [] ∧ attestedInputs (afterReturn true) tTesting 1 = ["a"] := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **The attested inputs of tasks of one view are not equal**: over the tasks before and after `a`'s return, which
are of one view, `t`'s attested inputs differ. -/
theorem agree_needs_mark :
    ¬ (∀ (a b : State), Progress.Close.ViewsAgree a.tasks b.tasks → b.attests = a.attests →
      ∀ (t : Task) (p : Int64), attestedInputs b t p = attestedInputs a t p) := by
  intro h
  obtain ⟨-, ha, h1, h2⟩ := returned_read
  have := h (markState true) (afterReturn true) (views_agree true) ha tTesting 1
  rw [h1, h2] at this
  exact absurd this (by decide)

/-- **Control**: where `a` is unmarked before its return, `returnInput` leaves `afterReturn false`'s tasks, and `t`
reads `a` before and after alike. -/
theorem return_control :
    (returnInput (markStepping false) "a" 1 default default).s.tasks = (afterReturn false).tasks ∧
      attestedInputs (afterReturn false) tTesting 1 = attestedInputs (markState false) tTesting 1 ∧
      attestedInputs (markState false) tTesting 1 = ["a"] := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- `markState m` with `a` rejoined (`SettleAttest.Rejoined`), as `RejoinMono.Rej` allows of any task: the rejoin ends
`a`'s carried mark. -/
def rejoinedState (m : Bool) : State := { markState m with tasks := [SettleAttest.Rejoined (aTask m), tTesting] }

/-- `rejoinedState m` is `markState m` with a task rejoined (`RejoinMono.Rej`). -/
theorem rejoined_rej (m : Bool) : RejoinMono.Rej (markState m) (rejoinedState m) := by
  refine ⟨⟨rfl, fun i => ?_⟩, rfl, rfl⟩
  rcases i with _ | _ | i
  · exact Or.inr (Or.inl rfl)
  · exact Or.inl rfl
  · exact Or.inl rfl

/-- **The attested inputs of a state and of the state with a task rejoined are not equal**: `RejoinMono` stated
`attestedInputs sb t p = attestedInputs sa t p` for every `Rej sa sb`. On `markState true` and `rejoinedState true`, `t`
reads nothing of `a`, which is marked, before the rejoin, and reads `a` after it: the input that
`RejoinMono.attestedInputs_rej` removes, being marked before. -/
theorem rej_needs_mark :
    ¬ (∀ (sa sb : State), RejoinMono.Rej sa sb → ∀ (t : Task) (p : Int64),
      attestedInputs sb t p = attestedInputs sa t p) := by
  intro h
  obtain ⟨-, -, -, -, h1, -⟩ := marked_unread
  have h2 : attestedInputs (rejoinedState true) tTesting 1 = ["a"] := by decide +kernel
  have := h (markState true) (rejoinedState true) (rejoined_rej true) tTesting 1
  rw [h1, h2] at this
  exact absurd this (by decide)

/-- **Control**: where `a` is unmarked, its rejoin leaves what `t` reads alike: `t` reads `a` before and after. -/
theorem rejoin_control :
    attestedInputs (rejoinedState false) tTesting 1 = attestedInputs (markState false) tTesting 1 ∧
      attestedInputs (markState false) tTesting 1 = ["a"] := by
  obtain ⟨-, -, -, -, -, h1, -⟩ := marked_unread
  have h2 : attestedInputs (rejoinedState false) tTesting 1 = ["a"] := by decide +kernel
  exact ⟨h2.trans h1.symm, h1⟩

/-- info: 'Workflow.Witnesses.MarkReadByAttester.congr_needs_mark' depends on axioms: [propext] -/
#guard_msgs in #print axioms congr_needs_mark
/-- info: 'Workflow.Witnesses.MarkReadByAttester.same_mark_control' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms same_mark_control
/--
info: 'Workflow.Witnesses.MarkReadByAttester.agree_needs_mark' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms agree_needs_mark
/--
info: 'Workflow.Witnesses.MarkReadByAttester.return_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms return_control
/-- info: 'Workflow.Witnesses.MarkReadByAttester.rej_needs_mark' depends on axioms: [propext] -/
#guard_msgs in #print axioms rej_needs_mark
/-- info: 'Workflow.Witnesses.MarkReadByAttester.rejoin_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms rejoin_control

end Workflow.Witnesses.MarkReadByAttester
