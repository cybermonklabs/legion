import Cores.Workflow.C5
import Cores.Workflow.DoneOnlyStep
import Cores.Workflow.ProofsAttest
import Cores.Workflow.Rows.Inputs
import Cores.Workflow.GateRules
import Cores.Workflow.SettleAttest

/-!
# The walk: no function of the copy sends back a task whose work is on main

`KeepsMerged a b`: `b` keeps `a`'s task count, and of each task its core (`MergedNeverBack.core`: id, needs, line),
its own pull request's merge, and the loader's ancestry fact `passedHeadOnMain` as far as it follows the passed head
(`FlagFollows`: true only where it was true in `a` at the same passed head; `FlagFalls`: it falls only for a task `a`
does not hold passed), and of each task on main now (`onMain`), its count of returns, a place no earlier than in `a`,
its pass and its done state (`MergedNeverBack.Back`). The flag follows the passed head because the loader computes it
from the current passed head (WF-OM1), and `passAttested`, the one function that writes a passed head, drops it there
(ProgressProof's control_flag_outlives_head, INFRA-6532). Every function of the copy keeps `KeepsMerged` (`KeepsMerged.f`,
through its body by `km_step`, the walk `kd_step` takes in `DoneOnlyWalk.lean`), with what each needs of its arguments:

- a start (`enter` and what it calls) of a task the reference does not hold on main and passed (`Low`): a hold of the
  start (`holdRetro`, `awaitChildren`) or the merge's take (`takeMerge`) writes the task's state;
- a move on (`moveOn`) of a task at a step of its line, which the reference does not hold on main and passed: it
  records its pass (`passAttested`, which may write its passed head and drop its flag), raises the place by one and may
  write the state;
- a return (`returnInputStep`, `returnMoved`, `rejoinAttester`, `returnWork`) of a task not on main.

The statement over every step is `MergedNeverBackStep.lean`.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

namespace MergedNeverBack

/-- The fields of a task that say what it is and what it reads, which no function of the copy writes: its id, needs
and line. -/
def core (t : Task) : String × List String × List LineStep := (t.id, t.needs, t.line)

/-- `core` and the two fields only `passAttested` writes: the loader's ancestry fact and the passed head it is about.
Every function but `passAttested` keeps a task's shape. -/
def shape (t : Task) : String × List String × List LineStep × Bool × String :=
  (t.id, t.needs, t.line, t.passedHeadOnMain, t.passedHead)

theorem core_eq {u v : Task} (h : core u = core v) : u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line := by
  simp only [core, Prod.mk.injEq] at h
  exact ⟨h.1, h.2.1, h.2.2⟩

theorem shape_eq {u v : Task} (h : shape u = shape v) : u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line := by
  simp only [shape, Prod.mk.injEq] at h
  exact ⟨h.1, h.2.1, h.2.2.1⟩

theorem core_of_shape {u v : Task} (h : shape u = shape v) : core u = core v := by
  simp only [shape, core, Prod.mk.injEq] at h ⊢
  exact ⟨h.1, h.2.1, h.2.2.1⟩

theorem shape_onMainFact {u v : Task} (h : shape u = shape v) :
    u.passedHeadOnMain = v.passedHeadOnMain ∧ u.passedHead = v.passedHead := by
  simp only [shape, Prod.mk.injEq] at h
  exact h.2.2.2

theorem ids_of_core {a b : List Task} (h : a.map core = b.map core) : a.map (·.id) = b.map (·.id) := by
  have := congrArg (List.map Prod.fst) h
  simpa [List.map_map, Function.comp_def, core] using this

theorem getD_default_of_le {l : List Task} {i : Nat} (h : l.length ≤ i) : l.getD i default = default := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none h]
  rfl

theorem taskIndex_ids {a b : List Task} (h : a.map (·.id) = b.map (·.id)) (id : String) :
    taskIndex a id = taskIndex b id := by
  rw [Rows.taskIndex_eq, Rows.taskIndex_eq, h]

/-- What a step may not change of a task on main, `A` in the reference, `T` now: its count of returns, an earlier
place, its pass, its done state. -/
def Back (A T : Task) : Prop :=
  T.pass = A.pass ∧ A.«at» ≤ T.«at» ∧ (stepsPassed A = true → stepsPassed T = true) ∧
    (isDone A = true → isDone T = true) ∧ (A.state = TaskDone → T.state = TaskDone)

/-- The loader's ancestry fact follows the passed head: `T` holds it only where `A` held it, at the same passed head. -/
def FlagFollows (A T : Task) : Prop :=
  T.passedHeadOnMain = true → A.passedHeadOnMain = true ∧ T.passedHead = A.passedHead

/-- The fact falls only for a task the reference does not hold passed: a passed task records no new passed head. -/
def FlagFalls (A T : Task) : Prop :=
  A.passedHeadOnMain = true → T.passedHeadOnMain = false → stepsPassed A = false

/-- What no function writes of any task, `A` in the reference, `T` now: its core and its own pull request's merge;
and the ancestry fact, which follows the passed head (`FlagFollows`, `FlagFalls`). -/
def Kept (A T : Task) : Prop :=
  core T = core A ∧ T.pullState = A.pullState ∧ T.pullMergedIntoIssueBase = A.pullMergedIntoIssueBase ∧
    FlagFollows A T ∧ FlagFalls A T

/-- `T`, written at index `i` of a stepping from `a`: `a`'s task there kept, and not sent back while it is on main. -/
def TaskOK (a : State) (i : Nat) (T : Task) : Prop :=
  Kept (a.tasks.getD i default) T ∧ (onMain T = true → Back (a.tasks.getD i default) T)

/-- The reference does not hold task `i` on main and passed: a start or a move may then write its state. -/
def Low (a : State) (i : Nat) : Prop :=
  onMain (a.tasks.getD i default) = true → stepsPassed (a.tasks.getD i default) = false

/-- A task on main now was on main in the reference, by the same pull request or by the same ancestry fact. -/
theorem onMain_follows {A T : Task} (h : Kept A T) (hm : onMain T = true) : onMain A = true := by
  obtain ⟨-, hps, hpm, hf, -⟩ := h
  unfold onMain onMainByOwnPullRequest at hm ⊢
  rw [hps, hpm] at hm
  simp only [Bool.or_eq_true] at hm ⊢
  rcases hm with hm | hm
  · exact Or.inl hm
  · exact Or.inr (hf hm).1

/-- A task off main now, on main in the reference, was not passed there: its ancestry fact fell. -/
theorem not_passed_of_off {A T : Task} (h : Kept A T) (hA : onMain A = true) (hT : onMain T = false) :
    stepsPassed A = false := by
  obtain ⟨-, hps, hpm, -, hfall⟩ := h
  unfold onMain onMainByOwnPullRequest at hA hT
  rw [hps, hpm] at hT
  simp only [Bool.or_eq_true, Bool.or_eq_false_iff] at hA hT
  rcases hA with hA | hA
  · exact absurd hA (by rw [hT.1]; decide)
  · exact hfall hA hT.2

theorem Kept.of_shape {A T T' : Task} (h : Kept A T) (hsh : shape T' = shape T) (hps : T'.pullState = T.pullState)
    (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase) : Kept A T' := by
  obtain ⟨hc, hp, hm, hf, hfall⟩ := h
  obtain ⟨hfl, hhd⟩ := shape_onMainFact hsh
  refine ⟨(core_of_shape hsh).trans hc, hps.trans hp, hpm.trans hm, fun h1 => ?_, fun h1 h2 => ?_⟩
  · rw [hfl] at h1; obtain ⟨h3, h4⟩ := hf h1; exact ⟨h3, hhd.trans h4⟩
  · rw [hfl] at h2; exact hfall h1 h2

theorem onMain_of_shape {T T' : Task} (hsh : shape T' = shape T) (hps : T'.pullState = T.pullState)
    (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase) : onMain T' = onMain T := by
  unfold onMain onMainByOwnPullRequest; rw [hps, hpm, (shape_onMainFact hsh).1]

theorem stepsPassed_of_isDone {T : Task} (h : isDone T = true) : stepsPassed T = true := by
  unfold isDone at h; unfold stepsPassed
  simp only [Bool.or_eq_true, beq_iff_eq] at h ⊢
  rcases h with h | h <;> simp [h]

theorem stepsPassed_of_done {T : Task} (h : T.state = TaskDone) : stepsPassed T = true := by
  unfold stepsPassed; simp [h]

theorem TaskOK.congr {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hps : T'.pullState = T.pullState) (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hpass : T'.pass = T.pass) (hat : T'.«at» = T.«at») (hst : T'.state = T.state) : TaskOK a i T' := by
  refine ⟨Kept.of_shape hT.1 hsh hps hpm, fun hm => ?_⟩
  rw [onMain_of_shape hsh hps hpm] at hm
  obtain ⟨h1, h2, h3, h4, h5⟩ := hT.2 hm
  have hsp : stepsPassed T' = stepsPassed T := by unfold stepsPassed; rw [hst]
  have hid : isDone T' = isDone T := by unfold isDone; rw [hst]
  exact ⟨hpass.trans h1, hat ▸ h2, hsp ▸ h3, hid ▸ h4, hst ▸ h5⟩

/-- A state written to a task the reference does not hold merged and passed. -/
theorem TaskOK.low {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hl : Low a i) (hsh : shape T' = shape T)
    (hps : T'.pullState = T.pullState) (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hpass : T'.pass = T.pass) (hat : T'.«at» = T.«at») : TaskOK a i T' := by
  refine ⟨Kept.of_shape hT.1 hsh hps hpm, fun hm => ?_⟩
  rw [onMain_of_shape hsh hps hpm] at hm
  obtain ⟨h1, h2, -, -, -⟩ := hT.2 hm
  have hn := hl (onMain_follows hT.1 hm)
  refine ⟨hpass.trans h1, hat ▸ h2, fun h => absurd h (by rw [hn]; decide), fun h => ?_, fun h => ?_⟩
  · exact absurd (stepsPassed_of_isDone h) (by rw [hn]; decide)
  · exact absurd (stepsPassed_of_done h) (by rw [hn]; decide)

/-- A task written that is not on main. -/
theorem TaskOK.unmerged {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T)
    (hm : onMain T = false) (hsh : shape T' = shape T) (hps : T'.pullState = T.pullState)
    (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase) : TaskOK a i T' := by
  refine ⟨Kept.of_shape hT.1 hsh hps hpm, fun hA => ?_⟩
  rw [onMain_of_shape hsh hps hpm, hm] at hA
  exact absurd hA (by decide)

/-- A task made done. -/
theorem TaskOK.done {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) :
    TaskOK a i { T with state := TaskDone, wait := "" } := by
  refine ⟨hT.1, fun hm => ?_⟩
  obtain ⟨h1, h2, -, -, -⟩ := hT.2 hm
  exact ⟨h1, h2, fun _ => rfl, fun _ => rfl, fun _ => rfl⟩

/-- A task that runs gives `Low` at its index: on main now, its `Back` keeps the reference's pass; off main now, its
ancestry fact fell, which `FlagFalls` allows only where the reference does not hold it passed. -/
theorem TaskOK.low_of {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) (hp : stepsPassed T = false) : Low a i :=
  fun hA => by
    cases hm : onMain T
    · exact not_passed_of_off hT.1 hA hm
    · cases h : stepsPassed (a.tasks.getD i default)
      · rfl
      · rw [(hT.2 hm).2.2.1 h] at hp; exact absurd hp (by decide)

/-- A task off main now gives `Low` at its index. -/
theorem TaskOK.low_of_off {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) (hm : onMain T = false) : Low a i :=
  fun hA => not_passed_of_off hT.1 hA hm

theorem stepsPassed_running {T : Task} (h : T.state = TaskRunning) : stepsPassed T = false := by
  unfold stepsPassed; rw [h]; decide

/-- A place of a step of a line shorter than `2 ^ 62` steps, as an integer. -/
theorem stepAt_bounds {t : Task} {p : Int64} (h : (stepAt t p).2 = true) (hN : t.line.length < 2 ^ 62) :
    1 ≤ p.toInt ∧ p.toInt ≤ t.line.length := by
  unfold stepAt at h
  split at h
  · exact absurd h (by decide)
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, Int64.not_lt] at hc
    rw [Int64.le_iff_toInt_le, Int64.le_iff_toInt_le, Int64.toInt_ofNat_of_lt (by omega)] at hc
    exact ⟨by simpa using hc.1, hc.2⟩

/-- One place on from a place of a step. -/
theorem le_succ_of_step {A p : Int64} {t : Task} (h : A ≤ p) (hok : (stepAt t p).2 = true)
    (hN : t.line.length < 2 ^ 62) : A ≤ p + 1 := by
  obtain ⟨h1, h2⟩ := stepAt_bounds hok hN
  rw [Int64.le_iff_toInt_le] at h ⊢
  have e : (p + 1).toInt = p.toInt + 1 := by
    rw [Int64.toInt_add]
    have : (1 : Int64).toInt = 1 := rfl
    rw [this]
    unfold Int.bmod
    dsimp only
    split <;> omega
  omega

/-- A task moved on one place from a step of its line. -/
theorem TaskOK.forward {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) (hok : (stepAt T T.«at»).2 = true)
    (hN : T.line.length < 2 ^ 62) : TaskOK a i { T with «at» := T.«at» + 1 } := by
  refine ⟨hT.1, fun hm => ?_⟩
  obtain ⟨h1, h2, h3, h4, h5⟩ := hT.2 hm
  exact ⟨h1, le_succ_of_step h2 hok hN, h3, h4, h5⟩

/-- A pass recorded (`passAttested`'s first part): the passed head may move, and the ancestry fact falls where it
does; the task's core, pull request, count of returns, place and state are kept. The reference does not hold it on
main and passed (`Low`), so a fact that falls here falls for a task the reference does not hold passed. -/
theorem TaskOK.record {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hl : Low a i)
    (hc : core T' = core T) (hps : T'.pullState = T.pullState)
    (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hfl : T'.passedHeadOnMain = true → T.passedHeadOnMain = true ∧ T'.passedHead = T.passedHead)
    (hpass : T'.pass = T.pass) (hat : T'.«at» = T.«at») (hst : T'.state = T.state) : TaskOK a i T' := by
  obtain ⟨hc0, hp0, hm0, hf0, hfall0⟩ := hT.1
  have hK : Kept (a.tasks.getD i default) T' := by
    refine ⟨hc.trans hc0, hps.trans hp0, hpm.trans hm0, fun h1 => ?_, fun h1 h2 => ?_⟩
    · obtain ⟨h3, h4⟩ := hfl h1; obtain ⟨h5, h6⟩ := hf0 h3; exact ⟨h5, h4.trans h6⟩
    · have hA : onMain (a.tasks.getD i default) = true := by
        unfold onMain; rw [h1]; simp
      exact hl hA
  refine ⟨hK, fun hm => ?_⟩
  have hmT : onMain T = true := by
    unfold onMain onMainByOwnPullRequest at hm ⊢
    rw [hps, hpm] at hm
    simp only [Bool.or_eq_true] at hm ⊢
    rcases hm with hm | hm
    · exact Or.inl hm
    · exact Or.inr (hfl hm).1
  obtain ⟨h1, h2, h3, h4, h5⟩ := hT.2 hmT
  have hsp : stepsPassed T' = stepsPassed T := by unfold stepsPassed; rw [hst]
  have hid : isDone T' = isDone T := by unfold isDone; rw [hst]
  exact ⟨hpass.trans h1, hat ▸ h2, hsp ▸ h3, hid ▸ h4, hst ▸ h5⟩

theorem Back.refl (A : Task) : Back A A :=
  ⟨rfl, Int64.le_refl _, id, id, id⟩

theorem Kept.refl (A : Task) : Kept A A :=
  ⟨rfl, rfl, rfl, fun h => ⟨h, rfl⟩, fun h1 h2 => absurd h1 (by rw [h2]; decide)⟩

theorem TaskOK.refl (a : State) (i : Nat) : TaskOK a i (a.tasks.getD i default) :=
  ⟨Kept.refl _, fun _ => Back.refl _⟩

end MergedNeverBack

open MergedNeverBack

/-- `b` keeps `a`'s task count, and each task as `TaskOK` says. -/
def KeepsMerged (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.length = a.s.tasks.length ∧ ∀ i, TaskOK a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` starts: `a`'s task of its id kept and not sent back, and not held merged and passed
by the reference. -/
def StartOK (a : Stepping) (t : Task) : Prop :=
  TaskOK a.s (taskIndex a.s.tasks t.id).1 t ∧ Low a.s (taskIndex a.s.tasks t.id).1

theorem KeepsMerged.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) : KeepsMerged a a :=
  ⟨hN, rfl, fun i => TaskOK.refl _ i⟩

theorem KeepsMerged.task {a b : Stepping} (h : KeepsMerged a b) (i : Nat) : TaskOK a.s i (b.s.tasks.getD i default) :=
  h.2.2 i

theorem KeepsMerged.cores {a b : Stepping} (h : KeepsMerged a b) : b.s.tasks.map core = a.s.tasks.map core := by
  refine List.ext_getElem (by simp [h.2.1]) fun i h1 h2 => ?_
  have := (h.task i).1.1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KeepsMerged.ids {a b : Stepping} (h : KeepsMerged a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) :=
  ids_of_core h.cores

theorem KeepsMerged.index {a b : Stepping} (h : KeepsMerged a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id :=
  taskIndex_ids h.ids id

theorem KeepsMerged.nodup {a b : Stepping} (h : KeepsMerged a b) : (b.s.tasks.map (·.id)).Nodup := by
  rw [h.ids]; exact h.1

/-- A record update that keeps the tasks. -/
theorem KeepsMerged.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {g : Option GroupTake}
    {cy : List GroupReport} (h : KeepsMerged a x)
    (ht : S.tasks = x.s.tasks) : KeepsMerged a { s := S, effects := E, «at» := t, group := g, carry := cy } :=
  ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i⟩

/-- A record update that writes one task `TaskOK` holds of. -/
theorem KeepsMerged.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    {g : Option GroupTake} {cy : List GroupReport}
    (h : KeepsMerged a x) (ht : S.tasks = putTask x.s.tasks i T) (hT : TaskOK a.s i T) :
    KeepsMerged a { s := S, effects := E, «at» := t, group := g, carry := cy } := by
  refine ⟨h.1, by rw [ht, putTask, List.length_set]; exact h.2.1, fun j => ?_⟩
  rw [ht, putTask]
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < x.s.tasks.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact hT
    · rw [List.set_eq_of_length_le (by omega)]
      exact h.task i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact h.task j

theorem KeepsMerged.fresh_id {a x : Stepping} (h : KeepsMerged a x) (id : String) :
    TaskOK a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1
      (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  have hi := Rows.taskIndex_getD_self x.s.tasks id
  rw [← h.index, hi]
  exact h.task _

theorem KeepsMerged.fresh_at {a x : Stepping} (h : KeepsMerged a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    TaskOK a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 (x.s.tasks.getD ti default) := by
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact h.task ti

/-- The index a fresh read of a task by its id stands at, from the reference. -/
theorem KeepsMerged.fresh_index {a x : Stepping} (h : KeepsMerged a x) (id : String) :
    (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1 = (taskIndex a.s.tasks id).1 := by
  rw [← h.index, Rows.taskIndex_getD_self, h.index]

theorem StartOK.congr {a : Stepping} {t t' : Task} (ht : StartOK a t) (hsh : shape t' = shape t)
    (hps : t'.pullState = t.pullState) (hpm : t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase)
    (hpass : t'.pass = t.pass) (hat : t'.«at» = t.«at») (hst : t'.state = t.state) : StartOK a t' := by
  have hid : t'.id = t.id := (shape_eq hsh).1
  unfold StartOK
  rw [hid]
  exact ⟨TaskOK.congr ht.1 hsh hps hpm hpass hat hst, ht.2⟩

/-- A task read fresh by an id, where the reference does not hold that id's task merged and passed. -/
theorem StartOK.fresh {a y z : Stepping} (hy : KeepsMerged a y) (hz : KeepsMerged a z) (id : String)
    (hl : Low a.s (taskIndex a.s.tasks id).1) :
    StartOK a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by
  rw [hz.index, ← hy.index]
  refine ⟨KeepsMerged.fresh_id hy id, ?_⟩
  rw [KeepsMerged.fresh_index hy id]
  exact hl

/-- A task read fresh at an index, where the reference does not hold it merged and passed. -/
theorem StartOK.fresh_at {a x : Stepping} (h : KeepsMerged a x) {ti : Nat} (hti : ti < x.s.tasks.length)
    (hl : Low a.s ti) : StartOK a (x.s.tasks.getD ti default) := by
  refine ⟨KeepsMerged.fresh_at h hti, ?_⟩
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact hl

/-- `Low` at the index of a task, from its `TaskOK` there and its not having passed. -/
theorem StartOK.of_task {a : Stepping} {t : Task} (ht : TaskOK a.s (taskIndex a.s.tasks t.id).1 t)
    (hp : stepsPassed t = false) : StartOK a t :=
  ⟨ht, TaskOK.low_of ht hp⟩

/-- A task written at its own id's index. -/
theorem KeepsMerged.putId {a x : Stepping} {S : State} {E : List Effect} {at' : Core.Time} {t T : Task}
    {g : Option GroupTake} {cy : List GroupReport}
    (h : KeepsMerged a x) (htk : S.tasks = putTask x.s.tasks (taskIndex x.s.tasks t.id).1 T)
    (hT : TaskOK a.s (taskIndex a.s.tasks t.id).1 T) :
    KeepsMerged a { s := S, effects := E, «at» := at', group := g, carry := cy } := by
  refine KeepsMerged.put h htk ?_
  rw [h.index]
  exact hT

/-! ### The functions that keep the tasks -/

theorem KeepsMerged.emit {a x : Stepping} {f : Effect} (h : KeepsMerged a x) : KeepsMerged a (emit x f).2 := by
  rw [emit_eq]; exact KeepsMerged.mk h rfl

theorem KeepsMerged.spend {a x : Stepping} {r : Report} (h : KeepsMerged a x) : KeepsMerged a (spend x r) :=
  KeepsMerged.mk h rfl

theorem KeepsMerged.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsMerged a x) :
    KeepsMerged a (owe x k o) := by
  rw [owe_eq]; exact KeepsMerged.mk h rfl

theorem KeepsMerged.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsMerged a x) :
    KeepsMerged a (mootOwed x m by_) := by
  rw [mootOwed_eq]; exact KeepsMerged.mk h rfl

theorem KeepsMerged.leftFrom {a x : Stepping} {t : Task} {d : Int64} (h : KeepsMerged a x) :
    KeepsMerged a (leftFrom x t d) := by
  unfold Workflow.leftFrom
  split
  · exact KeepsMerged.mootOwed h
  · exact h

theorem KeepsMerged.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsMerged a x) :
    KeepsMerged a (closeOwed x m outcome) := by
  rw [closeOwed_eq]; exact KeepsMerged.mk h rfl

theorem KeepsMerged.tellEnded {a x : Stepping} {n : Notice} (h : KeepsMerged a x) : KeepsMerged a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KeepsMerged.emit h
  · exact h

theorem KeepsMerged.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsMerged a x) :
    KeepsMerged a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsMerged.mk h rfl

theorem KeepsMerged.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsMerged a x) : KeepsMerged a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsMerged.mk h rfl

theorem KeepsMerged.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsMerged a x) :
    KeepsMerged a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsMerged.mk h rfl

theorem KeepsMerged.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsMerged a x) :
    KeepsMerged a (removeAgentWait x i) :=
  KeepsMerged.mk h rfl

theorem KeepsMerged.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsMerged a x) :
    KeepsMerged a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KeepsMerged.removeAgentWait (KeepsMerged.emit h)

theorem KeepsMerged.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {place : Int64} {why : FailedInput}
    (h : KeepsMerged a q) : KeepsMerged a (markAgentWait q from_ id place why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id (place := place) why
  rw [hws]
  exact KeepsMerged.mk h rfl

theorem KeepsMerged.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {place : Int64} {why : FailedInput}
    (h : KeepsMerged a x) : KeepsMerged a { x with effects := oweFailedFrom x.effects «from» id place why } :=
  KeepsMerged.mk h rfl

/-! ### Through the copy's `do` blocks: `kd_step`'s combinators, for `KeepsMerged` -/

def KeepsMergedP (a : Stepping) (p : Bool × Stepping) : Prop := KeepsMerged a p.2

def KeepsMergedStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KeepsMerged a y
  | .done y => KeepsMerged a y

def KeepsMergedStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsMerged a z.1
  | .done z => KeepsMerged a z.1

def OptKeepsMerged (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeepsMergedP a r

def OptKeepsMergedStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeepsMerged a z.1
  | .done z => OptKeepsMerged a z.1

theorem km_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsMerged a x) (hy : KeepsMerged a y) :
    KeepsMerged a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem km_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsMerged a m)
    (hk : ∀ y, KeepsMerged a y → KeepsMerged a (k y)) : KeepsMerged a (m >>= k) := hk _ hm

theorem kmP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsMerged a m)
    (hk : ∀ y, KeepsMerged a y → KeepsMergedP a (k y)) : KeepsMergedP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem km_pure {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (Pure.pure x : Id Stepping) := h

theorem km_run {a : Stepping} {x : Id Stepping} (h : KeepsMerged a x) : KeepsMerged a (Id.run x) := h

theorem kmP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsMergedP a x) : KeepsMergedP a (Id.run x) := h

theorem kmP_pure {a x : Stepping} {b : Bool} (h : KeepsMerged a x) :
    KeepsMergedP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem kmP_mk {a x : Stepping} {b : Bool} (h : KeepsMerged a x) : KeepsMergedP a (b, x) := h

theorem kmP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsMergedP a x)
    (hy : KeepsMergedP a y) : KeepsMergedP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem km_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsMerged a init) (hf : ∀ x ∈ l, ∀ y, KeepsMerged a y → KeepsMergedStep a (f x y)) :
    KeepsMerged a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

/-- `km_forIn` for two references at once: a loop whose passes keep both. A pass reads the second reference where a
fact of the loop's start must hold of its current stepping (`KeepsMerged.returnLacking`). -/
theorem km_forIn2 {α : Type} {a c init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsMerged a init) (h1 : KeepsMerged c init)
    (hf : ∀ x ∈ l, ∀ y, KeepsMerged a y → KeepsMerged c y → KeepsMergedStep a (f x y) ∧ KeepsMergedStep c (f x y)) :
    KeepsMerged a (forIn l init f) ∧ KeepsMerged c (forIn l init f) := by
  induction l generalizing init with
  | nil => exact ⟨h0, h1⟩
  | cons x l ih =>
    rw [List.forIn_cons]
    have h2 := hf x List.mem_cons_self init h0 h1
    generalize f x init = m at h2 ⊢
    cases m with
    | yield y => exact ih h2.1 h2.2 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h2

theorem km_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsMerged a init) (hf : ∀ x, ∀ y, KeepsMerged a y → KeepsMergedStep a (f x y)) :
    KeepsMerged a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact km_forIn h0 fun x _ y hy => hf x y hy

theorem km_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsMerged a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsMerged a y.1 → KeepsMergedStepM a (f x y)) :
    KeepsMerged a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem km_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsMerged a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsMerged a y.1 → KeepsMerged a (k y)) :
    KeepsMerged a (m >>= k : Id Stepping) := hk _ hm

theorem kmStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsMerged a x) :
    KeepsMergedStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem kmStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsMerged a x) :
    KeepsMergedStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem kmStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsMerged a y.1) :
    KeepsMergedStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kmStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsMerged a y.1) :
    KeepsMergedStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kmStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsMerged a m) (hk : ∀ y, KeepsMerged a y → KeepsMergedStep a (k y)) :
    KeepsMergedStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem kmStep_yield {a y : Stepping} (h : KeepsMerged a y) :
    KeepsMergedStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kmStep_done {a y : Stepping} (h : KeepsMerged a y) :
    KeepsMergedStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kmStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c]
    (hx : KeepsMergedStep a x) (hy : KeepsMergedStep a y) : KeepsMergedStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKm_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsMerged a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsMerged a y.1 → OptKeepsMergedStep a (f x y)) :
    OptKeepsMerged a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kmP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsMerged a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsMerged a y.1 → KeepsMergedP a (k y)) :
    KeepsMergedP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKmStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsMerged a x) :
    OptKeepsMergedStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKmStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsMergedStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKmStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsMerged a o) : OptKeepsMergedStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKm_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsMerged a o)
    (hr : o = some r) : KeepsMergedP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKm_none {a : Stepping} : OptKeepsMerged a none := by
  intro r hr
  cases hr

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsMerged` and its kin by the head of the term the goal names: `kd_step`'s dispatch
(`DoneOnlyWalk.lean`), with the lemma `KeepsMerged.f` for each function `f` of the copy, a record update by
`KeepsMerged.mk` or, where it writes a task, `KeepsMerged.put`, and a written task that keeps every field `TaskOK` reads
(`TaskOK.congr`). A task written otherwise, and a start's `Low`, are left to the caller. -/
elab "km_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "km_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``Workflow.MergedNeverBack.TaskOK then
    let T := tgt.appArg!.consumeMData
    let env ← getEnv
    let hd := T.getAppFn.constName?
    if T.isLet then
      evalTactic (← `(tactic| dsimp only))
      return
    if hd == some ``ite || hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
      evalTactic (← `(tactic| split))
      return
    if hd == some ``List.getD then
      evalTactic (← `(tactic| refine KeepsMerged.task ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| refine TaskOK.congr (KeepsMerged.task ?_ _) rfl rfl rfl rfl rfl rfl))
      return
    throwError "km_step: no closer for {T}"
  if pred == some ``Workflow.StartOK then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| refine StartOK.fresh ?_ ?_ _ ?_))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| refine StartOK.congr (StartOK.fresh ?_ ?_ _ ?_) rfl rfl rfl rfl rfl rfl))
      return
    throwError "km_step: no closer for {T}"
  unless pred == some ``Workflow.KeepsMerged || pred == some ``Workflow.KeepsMergedP ||
      pred == some ``Workflow.KeepsMergedStep || pred == some ``Workflow.KeepsMergedStepM ||
      pred == some ``Workflow.OptKeepsMerged || pred == some ``Workflow.OptKeepsMergedStep do
    throwError "km_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``Workflow.KeepsMerged && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KeepsMerged.refl _ (by assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptKeepsMerged then
    evalTactic (← `(tactic| first | exact optKm_none | apply optKm_forIn))
    return
  if pred == some ``Workflow.KeepsMergedStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kmStepM_done_var; assumption) | apply kmStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kmStepM_yield_var; assumption) | apply kmStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptKeepsMergedStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKmStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKmStep_yield_none | apply optKmStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.KeepsMerged then `(tactic| first | split | apply km_ite)
      else if pred == some ``Workflow.KeepsMergedP then `(tactic| first | split | apply kmP_ite)
      else if pred == some ``Workflow.KeepsMergedStep then `(tactic| first | split | apply kmStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.KeepsMergedP then `(tactic| first | apply kmP_bind | apply kmP_bind_early)
        else if pred == some ``Workflow.KeepsMergedStep then `(tactic| apply kmStep_bind)
        else `(tactic| first | apply km_bind | apply km_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply km_forIn | apply km_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply km_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.KeepsMergedP then `(tactic| apply kmP_run) else `(tactic| apply km_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.KeepsMergedStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kmStep_yield)
          | _ => `(tactic| apply kmStep_done)
        else if pred == some ``Workflow.KeepsMergedP then
          if x.appArg!.isFVar then `(tactic| (apply optKm_some <;> assumption)) else `(tactic| apply kmP_pure)
        else `(tactic| apply km_pure)
      else if c == ``Prod.mk then `(tactic| apply kmP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsMerged.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.KeepsMerged c'.componentsRev.head!.toString)
          `(tactic| (show KeepsMergedP _ _; apply $lemma))
        | none => throwError "km_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KeepsMerged.mk ?_ rfl
          | refine KeepsMerged.put ?_ rfl ?_
          | exact KeepsMerged.mk (KeepsMerged.refl _ (by assumption)) rfl
          | refine KeepsMerged.put (KeepsMerged.refl _ (by assumption)) rfl ?_)
      else do
        let lemma := mkIdent (Name.str `Workflow.KeepsMerged c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "km_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy that write no place, pass or state -/

theorem KeepsMerged.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsMerged a x) :
    KeepsMerged a (mootAgentTask x task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' km_step

theorem KeepsMerged.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsMerged a x) :
    KeepsMerged a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' km_step

theorem KeepsMerged.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsMerged a x) :
    KeepsMerged a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' km_step

theorem KeepsMerged.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) :
    KeepsMerged a (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' km_step

theorem KeepsMerged.joinCarried {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' km_step

theorem KeepsMerged.releaseVerifying {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (releaseVerifying x) := by
  ok_unfold [Workflow.releaseVerifying]
  repeat' km_step

theorem KeepsMerged.waitVerifying {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) :
    KeepsMerged a (waitVerifying x ti) := by
  rcases waitVerifying_cases x ti with e | ⟨-, e⟩ <;> rw [e]
  · exact h
  · exact KeepsMerged.put h rfl (TaskOK.congr (h.task ti) rfl rfl rfl rfl rfl rfl)

theorem KeepsMerged.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsMerged a x) :
    KeepsMerged a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' km_step

theorem KeepsMerged.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsMerged a x) : KeepsMerged a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' km_step

theorem KeepsMerged.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KeepsMerged a x) :
    KeepsMerged a (tellStuckMergeState x t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' km_step

theorem KeepsMerged.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsMerged a x) : KeepsMerged a (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' km_step

theorem KeepsMerged.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsMerged a x) :
    KeepsMerged a (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' km_step

/-! ### A start: its holds and its merge write the started task's state, which `Low` allows -/

theorem StartOK.at_index {a x : Stepping} {t : Task} (h : KeepsMerged a x) (ht : StartOK a t) :
    TaskOK a.s (taskIndex x.s.tasks t.id).1 t ∧ Low a.s (taskIndex x.s.tasks t.id).1 := by
  rw [h.index]; exact ht

theorem KeepsMerged.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsMerged a x) (ht : TaskOK a.s ti t) (hl : Low a.s ti) : KeepsMerged a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' km_step
  all_goals first
    | exact TaskOK.low ht hl rfl rfl rfl rfl rfl
    | (split <;> exact TaskOK.low ht hl rfl rfl rfl rfl rfl)

theorem KeepsMerged.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {r : String}
    {n : Notice} (h : KeepsMerged a x) (ht : TaskOK a.s ti t) (hl : Low a.s ti) :
    KeepsMerged a (awaitChildren x ti t mb c r n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' km_step
  all_goals exact TaskOK.low ht hl rfl rfl rfl rfl rfl

theorem KeepsMerged.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice}
    (h : KeepsMerged a x) (ht : StartOK a t) : KeepsMergedP a (holdsStart x t mb c r n) := by
  obtain ⟨hti, hlo⟩ := StartOK.at_index h ht
  show KeepsMergedP a _
  ok_unfold [Workflow.holdsStart]
  repeat' km_step
  all_goals first
    | exact hti
    | exact hlo
    | exact TaskOK.congr hti rfl rfl rfl rfl rfl rfl

theorem KeepsMerged.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsMerged a x) (ht : StartOK a t) : KeepsMerged a (takeMerge x t step claim n) := by
  obtain ⟨hti, hlo⟩ := StartOK.at_index h ht
  ok_unfold [Workflow.takeMerge]
  repeat' km_step
  all_goals exact TaskOK.low hti hlo rfl rfl rfl rfl rfl

theorem KeepsMerged.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsMerged a x) (ht : StartOK a t) : KeepsMerged a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' km_step
  all_goals (rw [(KeepsMerged.emit (KeepsMerged.mootAgentTask h)).index]; exact TaskOK.congr ht.1 rfl rfl rfl rfl rfl rfl)

private theorem KeepsMerged.mootAgentWaits {a x : Stepping} {p : AgentWaiter → Bool} {by_ : Core.Withdrawal}
    (h : KeepsMerged a x) : KeepsMerged a (mootAgentWaits x p by_) := by
  ok_unfold [Workflow.mootAgentWaits]
  repeat' km_step

theorem KeepsMerged.mootAgentMember {a x : Stepping} {task : String} {place : Int64} {by_ : Core.Withdrawal}
    (h : KeepsMerged a x) : KeepsMerged a (mootAgentMember x task place by_) := by
  unfold Workflow.mootAgentMember
  exact KeepsMerged.mootAgentWaits h

theorem KeepsMerged.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsMerged a x)
    (ht : StartOK a t) : KeepsMerged a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  repeat' km_step
  all_goals exact ht

/-- A member's wait writes no task: it stands where it stood (`waitMember`). -/
theorem KeepsMerged.waitMember {a x : Stepping} {t : Task} {place : Int64} {step : LineStep} {start : Owe}
    {since : Core.Time} (h : KeepsMerged a x) : KeepsMerged a (waitMember x t place step start since) := by
  ok_unfold [Workflow.waitMember]
  repeat' km_step

/-- An entry at a step that is no merge writes no task: only the merge's take does (`takeMerge`). -/
theorem KeepsMerged.enterReady_step {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsMerged a x)
    (hm : step.phase ≠ Merging) :
    KeepsMerged a (Workflow.enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  ok_unfold [Workflow.enterReady]
  dsimp only
  simp only [hm', Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  repeat' km_step

private theorem KeepsMerged.enterMember_of_ready {a x : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff}
    {reason : String} {told : Notice} {fa : Bool} {fd : FailedInput} (h : KeepsMerged a x)
    (hready : KeepsMerged a (Workflow.enterReady x (memberView t p) (stepAt t p).1
      (claimOf x.s (memberView t p) p) mb c reason told fa fd)) :
    KeepsMerged a (Workflow.enterMember x t p mb c reason told fa fd) := by
  ok_unfold [Workflow.enterMember]
  dsimp only
  split
  · repeat' km_step
  · split
    · repeat' km_step
    · exact hready

/-- A member's entry (`enterMember`), at a step that is no merge. -/
theorem KeepsMerged.enterMember {a x : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff} {reason : String}
    {told : Notice} {fa : Bool} {fd : FailedInput} (h : KeepsMerged a x) (hm : (stepAt t p).1.phase ≠ Merging) :
    KeepsMerged a (enterMember x t p mb c reason told fa fd) :=
  KeepsMerged.enterMember_of_ready h (KeepsMerged.enterReady_step h hm)

theorem KeepsMerged.enterMembers {a : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} :
    ∀ {ps : List Int64} {x : Stepping} {told : Notice}, KeepsMerged a x →
      (∀ p ∈ ps, (stepAt t p).1.phase ≠ Merging) → KeepsMerged a (enterMembers x t mb c reason ps told)
  | [], _, _, h, _ => h
  | p :: _, _, _, h, hm => by
    simp only [Workflow.enterMembers]
    exact KeepsMerged.enterMembers (KeepsMerged.enterMember h (hm p List.mem_cons_self))
      fun q hq => hm q (List.mem_cons_of_mem _ hq)

/-- A group's entry, of a task that stands at a step place: its members are step places, none a merge
(`mem_groupOf_isStepPlace`). -/
theorem KeepsMerged.enterGroup {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : KeepsMerged a x) (ht : StartOK a t) (hs : isStepPlace t t.«at» = true) :
    KeepsMerged a (enterGroup x t mb c reason n) := by
  let Q := endGroupEntryRuns x t ((groupOf t).getLastD t.«at»)
  have hQ : KeepsMerged a Q := by
    have htQ : Q.s.tasks = x.s.tasks := Rows.endGroupEntryRuns_tasks _ _ _
    exact ⟨h.1, by rw [htQ]; exact h.2.1, fun i => by rw [htQ]; exact h.task i⟩
  obtain ⟨hti, -⟩ := StartOK.at_index hQ ht
  unfold Workflow.enterGroup
  dsimp only
  refine KeepsMerged.enterMembers
    (KeepsMerged.mootAgentTask (KeepsMerged.put hQ rfl (TaskOK.congr hti rfl rfl rfl rfl rfl rfl))) fun p hp => ?_
  rw [stepAt_congr (u := { t with groupTaken := [], groupReturnTo := 0 }) (t := t) rfl p]
  exact (isStepPlace_eq_true (mem_groupOf_isStepPlace hs hp)).2.2

theorem KeepsMerged.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsMerged a x) (ht : StartOK a t) : KeepsMerged a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' km_step
  all_goals first
    | (guard_target =ₛ StartOK a t; exact ht)
    | exact ht.2
    | exact ((Bool.and_eq_true _ _).mp (by assumption)).2
    | exact (by assumption : _ ∧ _).2

theorem km_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsMerged a init) (hf : ∀ y t, KeepsMerged a y → KeepsMerged a (f y t)) :
    KeepsMerged a (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ h0)

/-! ### The settle's finish: it makes a passed task done, which keeps what `Back` reads -/

theorem KeepsMerged.finishPass {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (finishPass x) := by
  ok_unfold [Workflow.finishPass]
  repeat' km_step
  all_goals exact TaskOK.done (KeepsMerged.task (by repeat' km_step) _)

theorem KeepsMerged.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsMerged a x → KeepsMerged a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KeepsMerged.finishPass h
    dsimp only
    split
    · exact h1
    · exact KeepsMerged.finishRounds h1

theorem KeepsMerged.finishAttested {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (finishAttested x) :=
  KeepsMerged.finishRounds h

theorem KeepsMerged.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) :
    KeepsMergedP a (mergeAttested x ti) := by
  show KeepsMerged a (Workflow.mergeAttested x ti).2
  -- main's #9982: the gate asks no read of a task on main, so its stepping is the rounds, or the rounds and the read.
  rw [SettleAttest.mergeAttested_reads]
  have hF : KeepsMerged a (Workflow.finishAttested x) := KeepsMerged.finishAttested h
  dsimp only
  split
  · exact hF
  · exact KeepsMerged.queueAttestationRead hF

/-! ### The pass recorded and the merge's gate keep what `TaskOK` reads -/

theorem MergedNeverBack.passRecorded_core (st : Stepping) (ti : Nat) :
    core (SettleFrame.passRecorded st ti).1 = core (st.s.tasks.getD ti default) := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

/-- The pass recorded keeps the ancestry fact only at the passed head it was about (ProgressProof's
control_flag_outlives_head): where it writes a new passed head, the fact falls. -/
theorem MergedNeverBack.passRecorded_flag (st : Stepping) (ti : Nat) :
    (SettleFrame.passRecorded st ti).1.passedHeadOnMain = true →
      (st.s.tasks.getD ti default).passedHeadOnMain = true ∧
        (SettleFrame.passRecorded st ti).1.passedHead = (st.s.tasks.getD ti default).passedHead := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> intro h <;>
      first
        | exact ⟨h, rfl⟩
        | (simp only [Bool.and_eq_true, beq_iff_eq] at h; exact ⟨h.1, h.2⟩)
        | simp_all
  · intro h; exact ⟨h, rfl⟩

theorem MergedNeverBack.passRecorded_kept (st : Stepping) (ti : Nat) :
    (SettleFrame.passRecorded st ti).1.pass = (st.s.tasks.getD ti default).pass ∧
      (SettleFrame.passRecorded st ti).1.pullState = (st.s.tasks.getD ti default).pullState ∧
      (SettleFrame.passRecorded st ti).1.pullMergedIntoIssueBase =
        (st.s.tasks.getD ti default).pullMergedIntoIssueBase := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> exact ⟨rfl, rfl, rfl⟩
  · exact ⟨rfl, rfl, rfl⟩

/-- `passAttested`'s second part: it writes only its task, which keeps what `TaskOK` reads, and calls the merge's
gate and `waitAttestation`. -/
theorem KeepsMerged.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsMerged a x)
    (ht : TaskOK a.s j t) : KeepsMerged a (SettleFrame.passGate x j ls t ch).2 := by
  have hP : KeepsMerged a { x with s.tasks := putTask x.s.tasks j t } := KeepsMerged.put h rfl ht
  have hM : KeepsMerged a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 :=
    KeepsMerged.mergeAttested hP
  rw [SettleFrame.passGate_eq]
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact KeepsMerged.waitAttestation hM
    · split
      · exact KeepsMerged.put hM rfl (TaskOK.congr (hM.task j) rfl rfl rfl rfl rfl rfl)
      · exact hM
  · split
    · exact KeepsMerged.put h rfl (TaskOK.congr ht rfl rfl rfl rfl rfl rfl)
    · exact h

theorem KeepsMerged.passAttested {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) (hl : Low a.s ti) :
    KeepsMergedP a (passAttested x ti) := by
  show KeepsMerged a (Workflow.passAttested x ti).2
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  obtain ⟨hpass, hps, hpm⟩ := MergedNeverBack.passRecorded_kept x ti
  exact KeepsMerged.passGate h
    (TaskOK.record (h.task ti) hl (MergedNeverBack.passRecorded_core x ti) hps hpm
      (MergedNeverBack.passRecorded_flag x ti) hpass (C5Reach.passRecorded_at x ti)
      (SettleFrame.passRecorded_state x ti))

/-- A move on of task `ti`, which stands at a step of its line and which the reference does not hold merged and
passed: it moves one place on, or past its line, passed or done. -/
theorem KeepsMerged.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsMerged a x) (hti : ti < x.s.tasks.length) (hl : Low a.s ti)
    (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hN : (x.s.tasks.getD ti default).line.length < 2 ^ 62) : KeepsMerged a (moveOn x ti c n w) := by
  have hp : KeepsMerged a (Workflow.passAttested x ti).2 := KeepsMerged.passAttested h hl
  have hti' : ti < (Workflow.passAttested x ti).2.s.tasks.length := by rw [hp.2.1, ← h.2.1]; exact hti
  have hline : ((Workflow.passAttested x ti).2.s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line :=
    (core_eq ((hp.task ti).1.1.trans (h.task ti).1.1.symm)).2.2
  have hat : ((Workflow.passAttested x ti).2.s.tasks.getD ti default).«at» = (x.s.tasks.getD ti default).«at» :=
    C5Reach.passAttested_at x ti hti
  have hok' : (stepAt ((Workflow.passAttested x ti).2.s.tasks.getD ti default)
      ((Workflow.passAttested x ti).2.s.tasks.getD ti default).«at»).2 = true := by
    rw [hat, Rows.stepAt_congr hline]; exact hok
  have hN' : ((Workflow.passAttested x ti).2.s.tasks.getD ti default).line.length < 2 ^ 62 := by rw [hline]; exact hN
  have hfw := TaskOK.forward (hp.task ti) hok' hN'
  have hidx : (taskIndex a.s.tasks ((Workflow.passAttested x ti).2.s.tasks.getD ti default).id).1 = ti := by
    rw [← hp.index, Rows.taskIndex_nodup hp.nodup hti']
  ok_unfold [Workflow.moveOn]
  repeat' km_step
  all_goals first
    | exact TaskOK.low (hp.task ti) hl rfl rfl rfl rfl rfl
    | exact hfw
    | exact hl
    | (show Low a.s _; rw [hidx]; exact hl)
    | (refine ⟨?_, ?_⟩ <;> (first | (show TaskOK a.s _ _; rw [hidx]; exact hfw) | (show Low a.s _; rw [hidx]; exact hl)))

/-- What a release reads of a task held for its children at a step of its line: it stands in the list, the reference
does not hold it merged and passed, and running it keeps what `TaskOK` reads. -/
theorem MergedNeverBack.release_facts {a y : Stepping} (hy : KeepsMerged a y) {ti : Nat}
    (hc : ¬(!(stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).snd ||
        (y.s.tasks.getD ti default).state != TaskHeldForChildren) = true) :
    Low a.s ti ∧ TaskOK a.s ti { y.s.tasks.getD ti default with state := TaskRunning } ∧
      StartOK a { y.s.tasks.getD ti default with state := TaskRunning } := by
  simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Bool.not_eq_false, Decidable.not_not]
    at hc
  obtain ⟨hok, hst⟩ := hc
  have hti : ti < y.s.tasks.length := by
    by_cases hn : ti < y.s.tasks.length
    · exact hn
    · rw [getD_default_of_le (by omega)] at hok
      exact absurd hok (by decide)
  have hlow : Low a.s ti := TaskOK.low_of (hy.task ti) (by unfold stepsPassed; rw [hst]; decide)
  have hT : TaskOK a.s ti { y.s.tasks.getD ti default with state := TaskRunning } :=
    TaskOK.low (hy.task ti) hlow rfl rfl rfl rfl rfl
  have hidx : (taskIndex a.s.tasks (y.s.tasks.getD ti default).id).1 = ti := by
    rw [← hy.index, Rows.taskIndex_nodup hy.nodup hti]
  exact ⟨hlow, hT, by show TaskOK a.s _ _ ∧ Low a.s _; rw [hidx]; exact ⟨hT, hlow⟩⟩

/-- The release of each task held for its children at its retro: held again, or running and started. -/
theorem KeepsMerged.releaseHeldRetro {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' km_step
  all_goals first
    | exact (MergedNeverBack.release_facts (by assumption) (by assumption)).1
    | exact (MergedNeverBack.release_facts (by assumption) (by assumption)).2.1
    | exact (MergedNeverBack.release_facts (by assumption) (by assumption)).2.2

/-! ### The returns: each writes a task not on main -/

theorem MergedNeverBack.not_onMain_of_revocable {X : Task} (h : revocable X = true) :
    onMain X = false := by
  unfold revocable at h
  simp only [Bool.and_eq_true, Bool.not_eq_true'] at h
  exact h.2

theorem KeepsMerged.putReturned {a p : Stepping} {id : String} (h : KeepsMerged a p)
    (hm : onMain (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) = false) :
    KeepsMerged a { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } ∧
      StartOK a (returnedInput p.s id) := by
  have hT : TaskOK a.s (taskIndex p.s.tasks id).1 (returnedInput p.s id) :=
    TaskOK.unmerged (h.task _) hm rfl rfl rfl
  have hidx : (taskIndex a.s.tasks (returnedInput p.s id).id).1 = (taskIndex p.s.tasks id).1 := by
    show (taskIndex a.s.tasks (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id).1 = _
    rw [KeepsMerged.fresh_index h id, h.index]
  refine ⟨KeepsMerged.put h rfl hT, ?_, ?_⟩
  · rw [hidx]; exact hT
  · rw [hidx]; exact TaskOK.low_of_off (h.task _) hm

/-- One failed input's return: an input not revocable stays; a revocable one is not on main. -/
theorem KeepsMerged.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KeepsMerged a p) : KeepsMerged a (returnInputStep p t row carried id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · rename_i hc
    simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hc
    obtain ⟨hput, hst⟩ := KeepsMerged.putReturned (id := id) h
      (MergedNeverBack.not_onMain_of_revocable (by simpa using hc.1))
    refine KeepsMerged.markAgentWait (KeepsMerged.oweFailedFrom (KeepsMerged.enter (KeepsMerged.mk hput ?_) hst))
    simp only [SettleFrame.leftFrom_tasks]

/-- The settle's return of a task not on main. -/
theorem KeepsMerged.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsMerged a p)
    (hm : onMain (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) = false) :
    KeepsMerged a (returnMoved p id why) := by
  unfold Workflow.returnMoved
  dsimp only
  obtain ⟨hput, hst⟩ := KeepsMerged.putReturned h hm
  refine KeepsMerged.markAgentWait (KeepsMerged.oweFailedFrom (KeepsMerged.enter (KeepsMerged.mk hput ?_) hst))
  simp only [SettleFrame.leftFrom_tasks]

theorem KeepsMerged.clearRejoinedRound {a x : Stepping} {t : Task} {place : Int64} {step : LineStep}
    (h : KeepsMerged a x) : KeepsMerged a (clearRejoinedRound x t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame x t place step
  rw [hr]; exact h

/-- A rejoin of a task not on main. -/
theorem KeepsMerged.rejoinAttester {a x : Stepping} {ti : Nat} {c : Bool} (h : KeepsMerged a x)
    (hm : onMain (x.s.tasks.getD ti default) = false) : KeepsMerged a (rejoinAttester x ti c) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' km_step
  all_goals exact TaskOK.unmerged (h.task ti) hm rfl rfl rfl

/-- A task of the list, read back at its own id's index. -/
theorem MergedNeverBack.getD_index_of_mem {l : List Task} (hN : (l.map (·.id)).Nodup) {t : Task} (ht : t ∈ l) :
    l.getD (taskIndex l t.id).1 default = t := by
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem ht
  have e : l.getD j default = l[j] := by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
  have hi := Rows.taskIndex_nodup hN hj
  rw [e] at hi
  rw [hi, e]

/-- A task of the stepping `x`, read by its id in a stepping `p` the walk reached from `x`: off main in `p` where it is
off main in `x`, since its own pull request's merge is kept and the ancestry fact only falls. -/
theorem MergedNeverBack.onMain_at {x p : Stepping} (hp : KeepsMerged x p) {t : Task} (ht : t ∈ x.s.tasks)
    (hm : onMain t = false) : onMain (p.s.tasks.getD (taskIndex p.s.tasks t.id).1 default) = false := by
  have e := MergedNeverBack.getD_index_of_mem hp.1 ht
  cases h : onMain (p.s.tasks.getD (taskIndex p.s.tasks t.id).1 default)
  · rfl
  · have := onMain_follows (hp.task _).1 h
    rw [hp.index, e, hm] at this
    exact absurd this (by decide)

/-- The settle's last pass returns or rejoins only tasks not on main. The loop reads each task as `x` holds it, so a
pass keeps both `a` and `x` as references (`km_forIn2`): a task off main in `x` is off main where the pass writes it. -/
theorem KeepsMerged.returnLacking {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine (km_forIn2 h (KeepsMerged.refl x h.nodup) fun t ht p hp hq => ?_).1
    show KeepsMerged a (lackingStep x.s t p) ∧ KeepsMerged x (lackingStep x.s t p)
    unfold lackingStep
    split
    · rename_i hc
      split
      -- while a task verifies the pass holds the task: the wait writes only its wait
      · exact ⟨KeepsMerged.waitVerifying hp, KeepsMerged.waitVerifying hq⟩
      · simp only [Bool.and_eq_true] at hc
        have hm : onMain t = false := by
          have := hc.1
          unfold returnsLacking at this
          simp only [Bool.and_eq_true, Bool.not_eq_true'] at this
          exact this.1.1.2
        have hm' := MergedNeverBack.onMain_at hq ht hm
        exact ⟨KeepsMerged.returnMoved hp hm', KeepsMerged.returnMoved hq hm'⟩
    · split
      · rename_i _ hc
        have hm : onMain t = false := by
          unfold rejoinsUnread at hc
          simp only [Bool.and_eq_true, Bool.not_eq_true'] at hc
          exact hc.1.1.1.2
        have hm' := MergedNeverBack.onMain_at hq ht hm
        exact ⟨KeepsMerged.rejoinAttester hp hm', KeepsMerged.rejoinAttester hq hm'⟩
      · exact ⟨hp, hq⟩

/-- The return of attested work, through its trace: the attester waits, each revocable failed input returns. -/
theorem KeepsMerged.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsMerged a x) :
    KeepsMergedP a (returnAttested x ti c) := by
  show KeepsMerged a (Workflow.returnAttested x ti c).2
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested Workflow.returnAttestedAt
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested Workflow.returnAttestedAt
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor x ti ≠ [] := by
    intro hn
    rw [hn] at hf
    exact hf rfl
  have htells : KeepsMerged a (failedTells (Workflow.waitAttestation x ti) (x.s.tasks.getD ti default)
      (toldFor x ti)) := by
    unfold failedTells
    exact forIn_inv (KeepsMerged a) (KeepsMerged.waitAttestation h) fun _ _ p hp => KeepsMerged.tellInputHead hp
  rcases Bool.eq_false_or_eq_true (aTaskVerifies x.s.tasks) with hv | hv
  -- while a task verifies the failed inputs are held, each hold writing one task's wait
  · rw [returnAttested_held_trace x ti c ha himp hins hf' hv]
    exact holdInputs_inv (KeepsMerged a) (fun _ _ hp => KeepsMerged.waitVerifying hp) _ _ htells
  · rw [returnAttested_input_trace x ti c ha himp hins hf' hv, returnInputTrace_loop]
    exact forIn_inv (KeepsMerged a) htells fun _ _ p hp => KeepsMerged.returnInputStep hp

/-- A return of the reporting task `ti`, not on main. -/
theorem KeepsMerged.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsMerged a x) (hti : ti < x.s.tasks.length)
    (hm : onMain (x.s.tasks.getD ti default) = false) :
    KeepsMerged a (returnWork x ti rt c reason n w) := by
  have hr : KeepsMerged a (Workflow.returnAttested x ti c).2 := KeepsMerged.returnAttested h
  have hti' : ti < (Workflow.returnAttested x ti c).2.s.tasks.length := by rw [hr.2.1, ← h.2.1]; exact hti
  have hm' : onMain ((Workflow.returnAttested x ti c).2.s.tasks.getD ti default) = false := by
    have hx : KeepsMerged x (Workflow.returnAttested x ti c).2 :=
      KeepsMerged.returnAttested (KeepsMerged.refl x h.nodup)
    cases e : onMain ((Workflow.returnAttested x ti c).2.s.tasks.getD ti default)
    · rfl
    · have := onMain_follows (hx.task ti).1 e
      rw [hm] at this; exact absurd this (by decide)
  have hidx : (taskIndex a.s.tasks ((Workflow.returnAttested x ti c).2.s.tasks.getD ti default).id).1 = ti := by
    rw [← hr.index, Rows.taskIndex_nodup hr.nodup hti']
  have hlow : Low a.s ti := TaskOK.low_of_off (hr.task ti) hm'
  ok_unfold [Workflow.returnWork]
  repeat' km_step
  all_goals first
    | exact TaskOK.unmerged (hr.task ti) hm' rfl rfl rfl
    | (refine ⟨?_, ?_⟩ <;> first
        | (show TaskOK a.s _ _; rw [hidx]; exact TaskOK.unmerged (hr.task ti) hm' rfl rfl rfl)
        | (show Low a.s _; rw [hidx]; exact hlow))

/-- A refusal of a held completion keeps work on main. For an ordinary task it reenters at the same place; under a
member's take it reenters that member. In both cases the task not being on main supplies `Low` for starting it. -/
theorem KeepsMerged.endHold {a x : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : KeepsMerged a x)
    (hti : ti < x.s.tasks.length) (hm : onMain (x.s.tasks.getD ti default) = false) :
    KeepsMerged a (endHold x ti reason w) := by
  have hidx : (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 = ti := by
    rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  have hlow : Low a.s ti := TaskOK.low_of_off (h.task ti) hm
  ok_unfold [Workflow.endHold]
  split
  · let T := x.s.tasks.getD ti default
    let ended : Effect := { (default : Effect) with
      kind := EffectEndStep, step := { w with result := ResultFailed, returnedTo := T.«at» } }
    let R := retireHeldMemberRun x T ended.step
    have hR : KeepsMerged a R.1 := by
      change KeepsMerged a (retireHeldMemberRun x T ended.step).1
      rw [Workflow.retireHeldMemberRun_frame]
      exact KeepsMerged.mk h rfl
    let f : Effect := { ended with step := R.2 }
    let B := (Workflow.emit R.1 f).2
    have hB : KeepsMerged a B := KeepsMerged.emit (f := f) hR
    have hstart : StartOK a (memberView T T.«at») :=
      StartOK.congr (StartOK.fresh_at h hti hlow) rfl rfl rfl rfl rfl rfl
    change KeepsMerged a (Workflow.enterMember B T T.«at» true default reason default false default)
    exact KeepsMerged.enterMember_of_ready hB (KeepsMerged.enterReady hB hstart)
  · repeat' km_step
    all_goals first
      | exact TaskOK.unmerged (h.task ti) hm rfl rfl rfl
      | (refine ⟨?_, ?_⟩ <;> first
          | (show TaskOK a.s _ _; rw [hidx]; exact TaskOK.unmerged (h.task ti) hm rfl rfl rfl)
          | (show Low a.s _; rw [hidx]; exact hlow))

/-- The end of a hold as work on main (`applyOnMain`, LEGION 2026-12-18 20:12Z) of task `ti`, at a step of its line,
which the reference does not hold merged and passed: it moves one place on and writes its passed head, dropping the
loader's ancestry fact where that head moves, as `passAttested` does (`TaskOK.record`). -/
theorem KeepsMerged.applyOnMain {a x : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice}
    {w : StepRecord} {head : String} (h : KeepsMerged a x) (hti : ti < x.s.tasks.length) (hl : Low a.s ti)
    (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hN : (x.s.tasks.getD ti default).line.length < 2 ^ 62) : KeepsMerged a (applyOnMain x at' ti c n w head) := by
  have hm : KeepsMerged a (Workflow.moveOn { x with s.movedAt := at' } ti c n w) :=
    KeepsMerged.moveOn (KeepsMerged.mk h rfl) hti hl hok hN
  unfold Workflow.applyOnMain
  refine KeepsMerged.put hm rfl (TaskOK.record (hm.task ti) hl rfl rfl rfl ?_ rfl rfl rfl)
  intro hf
  simp only [Bool.and_eq_true, beq_iff_eq] at hf
  exact ⟨hf.1, hf.2⟩

/-! ### What rule 17 writes before a move: evidence and the joined head -/

/-- `keepAttestations`' first loop: the evidence kept. -/
def MergedNeverBack.keepEvidence (st : Stepping) (kept : List Attestation) : Stepping := Id.run do
  let mut st := st
  for a in kept do
    st := { st with s.evidence := putAttestation st.s.evidence a }
  return st

/-- `keepAttestations`' second loop: the task's joined head and the inputs the report read. -/
def MergedNeverBack.joinedOf (t : Task) (r : Report) : Task := Id.run do
  let mut t := { t with joinedHead := r.commit, joinedInputs := [] }
  for «in» in r.read.inputs do
    if «in».key != t.id then
      t := { t with joinedInputs := t.joinedInputs ++ [«in»] }
  return t

theorem MergedNeverBack.keepAttestations_eq (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    keepAttestations st ti r kept =
      if (r.read.head == "") = true then MergedNeverBack.keepEvidence st kept
      else { MergedNeverBack.keepEvidence st kept with
        s.tasks := putTask (MergedNeverBack.keepEvidence st kept).s.tasks ti
          (MergedNeverBack.joinedOf ((MergedNeverBack.keepEvidence st kept).s.tasks.getD ti default) r) } := by
  unfold keepAttestations MergedNeverBack.keepEvidence MergedNeverBack.joinedOf
  split <;> rfl

theorem MergedNeverBack.keepEvidence_tasks (st : Stepping) (kept : List Attestation) :
    (MergedNeverBack.keepEvidence st kept).s.tasks = st.s.tasks := by
  unfold MergedNeverBack.keepEvidence
  exact forIn_inv (fun x : Stepping => x.s.tasks = st.s.tasks) rfl fun _ _ b hb => hb

theorem MergedNeverBack.joinedOf_kept (u : Task) (r : Report) :
    shape (MergedNeverBack.joinedOf u r) = shape u ∧ (MergedNeverBack.joinedOf u r).pullState = u.pullState ∧
      (MergedNeverBack.joinedOf u r).pullMergedIntoIssueBase = u.pullMergedIntoIssueBase ∧
      (MergedNeverBack.joinedOf u r).pass = u.pass ∧ (MergedNeverBack.joinedOf u r).«at» = u.«at» ∧
      (MergedNeverBack.joinedOf u r).state = u.state := by
  unfold MergedNeverBack.joinedOf
  refine forIn_inv (fun t : Task => shape t = shape u ∧ t.pullState = u.pullState ∧
    t.pullMergedIntoIssueBase = u.pullMergedIntoIssueBase ∧ t.pass = u.pass ∧ t.«at» = u.«at» ∧ t.state = u.state)
    ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ ?_
  intro a _ b hb
  dsimp only
  split
  · exact hb
  · exact hb

theorem KeepsMerged.keepAttestations {a x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : KeepsMerged a x) : KeepsMerged a (keepAttestations x ti r kept) := by
  have hK : KeepsMerged a (MergedNeverBack.keepEvidence x kept) :=
    KeepsMerged.mk h (MergedNeverBack.keepEvidence_tasks x kept)
  rw [MergedNeverBack.keepAttestations_eq]
  split
  · exact hK
  · obtain ⟨h1, h2, h3, h4, h5, h6⟩ :=
      MergedNeverBack.joinedOf_kept ((MergedNeverBack.keepEvidence x kept).s.tasks.getD ti default) r
    exact KeepsMerged.put hK rfl (TaskOK.congr (hK.task ti) h1 h2 h3 h4 h5 h6)

theorem KeepsMerged.approveAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsMerged a x) :
    KeepsMergedP a (approveAttestation x t row) := by
  show KeepsMergedP a _
  ok_unfold [Workflow.approveAttestation]
  repeat' km_step

theorem KeepsMerged.rejectedAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsMerged a x) :
    KeepsMergedP a (rejectedAttestation x t row) := by
  show KeepsMergedP a _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' km_step

/-! ### A reviewer's round: a rejection that returns names a task not on main -/

theorem KeepsMerged.of_tasks {a x y : Stepping} (h : KeepsMerged a x) (ht : y.s.tasks = x.s.tasks) : KeepsMerged a y :=
  ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i⟩

theorem KeepsMerged.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KeepsMerged a x) :
    KeepsMerged a (tellRejection x t row other) :=
  KeepsMerged.of_tasks h (tellRejection_tasks x t row other)

theorem KeepsMerged.ofMemberFrame {a x y : Stepping} (h : KeepsMerged a x)
    (hf : y.s.tasks.map DoneOnly.withoutMemberWrite = x.s.tasks.map DoneOnly.withoutMemberWrite) :
    KeepsMerged a y := by
  have hl : y.s.tasks.length = x.s.tasks.length := by simpa only [List.length_map] using congrArg List.length hf
  refine ⟨h.1, hl.trans h.2.1, fun i => ?_⟩
  have he := DoneOnly.withoutMemberWrite_getD hf i
  exact TaskOK.congr (h.task i) (congrArg shape he) (congrArg Task.pullState he)
    (congrArg Task.pullMergedIntoIssueBase he) (congrArg Task.pass he) (congrArg Task.«at» he) (congrArg Task.state he)

private theorem KeepsMerged.enterGroupAgain {a x : Stepping} {ti : Nat} {p : Int64}
    (h : KeepsMerged a x) (hi : ti < x.s.tasks.length) (hm : onMain (x.s.tasks.getD ti default) = false) :
    KeepsMerged a (enterGroupAgain x ti p) := by
  have ht := TaskOK.unmerged (T' := { x.s.tasks.getD ti default with «at» := p }) (h.task ti) hm rfl rfl rfl
  have ho : StartOK a { x.s.tasks.getD ti default with «at» := p } := by
    unfold StartOK
    change TaskOK a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 _ ∧
      Low a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1
    rw [← h.index, Rows.taskIndex_nodup h.nodup hi]
    exact ⟨ht, TaskOK.low_of_off (h.task ti) hm⟩
  unfold Workflow.enterGroupAgain
  exact KeepsMerged.enter (KeepsMerged.put (KeepsMerged.mootOwed h) rfl ht) ho

private theorem KeepsMerged.returnGroupAttested {a x : Stepping} {ti : Nat} {reports : List MemberReport}
    (h : KeepsMerged a x) : KeepsMerged a (returnGroupAttested x ti reports).2 := by
  have hhold : ∀ (rs : List MemberReport) (acc : Stepping × Bool × List GroupFailure), KeepsMerged a acc.1 →
      KeepsMerged a (holdMembersAttested ti rs acc).1 := by
    intro rs
    induction rs with
    | nil => exact fun _ hz => hz
    | cons m ms ih =>
      rintro ⟨z, held, fs⟩ hz
      simp only [holdMembersAttested]
      split
      · apply ih
        unfold holdAttestedAt
        simp only [Id.run_bind, Id.run_pure, id_run, id_pure, id_bind]
        split
        · exact hz
        · split
          · exact hz
          · exact km_forIn (KeepsMerged.waitAttestation hz) (fun _ _ _ h => KeepsMerged.tellInputHead h)
      · exact ih _ hz
  have hret : ∀ (task : String) (c : Handoff) (fs : List GroupFailure) (z : Stepping), KeepsMerged a z →
      KeepsMerged a (fs.foldl (fun y f => returnFailedInput y task f c) z) := by
    intro task c fs
    induction fs with
    | nil => exact fun _ hz => hz
    | cons f fs ih =>
      intro z hz
      apply ih
      unfold Workflow.returnFailedInput
      dsimp only
      split
      · exact hz
      · rename_i hrevocable
        split
        · exact KeepsMerged.waitVerifying hz
        · rw [returnInput_returnInputStep _ _ _ _ _ (Bool.eq_false_iff.mpr hrevocable)]
          exact KeepsMerged.returnInputStep hz
  have hend : ∀ (T : Task) (rs : List MemberReport) (z : Stepping), KeepsMerged a z → KeepsMerged a (endMembersHeld T rs z) := by
    intro T rs
    induction rs with
    | nil => exact fun _ hz => hz
    | cons m ms ih => exact fun z hz => ih _ (KeepsMerged.emit hz)
  unfold Workflow.returnGroupAttested
  dsimp only
  split
  · exact h
  · split
    · exact h
    · let R := holdMembersAttested ti reports (x, false, [])
      let task := (x.s.tasks.getD ti default).id
      let c := carriedReport (carriedOf reports true)
      have hh : KeepsMerged a R.1 := hhold reports (x, false, []) h
      have hq := hret task c R.2.2 { R.1 with carry := groupReportsOf reports } (KeepsMerged.mk hh rfl)
      let Q := R.2.2.foldl (fun y f => returnFailedInput y task f c) { R.1 with carry := groupReportsOf reports }
      let Z := { Q with carry := [] }
      let T := Z.s.tasks.getD ti default
      let W := mootAgentWaits Z (fun w =>
        w.task == T.id && w.generation == Z.s.generation && tookReport T w.place &&
          Z.s.owed.any (fun o => o.task == w.task && o.place == w.place)) Core.EntrySuperseded
      have hw : KeepsMerged a W := KeepsMerged.mootAgentWaits (KeepsMerged.mk hq rfl)
      have ht := TaskOK.congr (hq.task ti) rfl rfl rfl rfl rfl rfl
      exact hend _ _ _ (KeepsMerged.put hw rfl ht)

private theorem KeepsMerged.tellGroupFailuresOnMain {a x : Stepping} {t : Task} {reports : List MemberReport}
    (h : KeepsMerged a x) : KeepsMerged a (tellGroupFailuresOnMain x t reports) := by
  unfold tellGroupFailuresOnMain
  refine km_foldl h ?_
  intro m y hy
  split
  · exact hy
  · unfold tellGroupFailureOnMain
    split
    · exact hy
    · split
      · exact KeepsMerged.emit (KeepsMerged.mk hy rfl)
      · exact KeepsMerged.mk hy rfl

private theorem KeepsMerged.returnGroup {a x : Stepping} {ti : Nat} {reports : List MemberReport}
    (h : KeepsMerged a x) (hi : ti < x.s.tasks.length) : KeepsMerged a (returnGroup x ti reports) := by
  unfold Workflow.returnGroup
  dsimp only
  split
  · exact KeepsMerged.tellGroupFailuresOnMain h
  · rename_i hm
    have hOff : onMain (x.s.tasks.getD ti default) = false := Bool.eq_false_iff.mpr hm
    split
    · exact KeepsMerged.returnGroupAttested h
    · let T := x.s.tasks.getD ti default
      let carried := failedOwn reports (carriedOf reports true)
      let target := groupReturnTarget T (returnPlace (memberView T T.«at») 0) reports
      let E := (endGroupRuns x T reports carried target).1
      let U := { T with groupTaken := [], groupReturnTo := 0 }
      let Y := { E with s.tasks := putTask E.s.tasks ti U, carry := groupReportsOf reports }
      have hf : E.s.tasks = x.s.tasks := endGroupRuns_tasks _ _ _ _ _
      have he : KeepsMerged a E := KeepsMerged.of_tasks h hf
      have hy : KeepsMerged a Y := KeepsMerged.put he rfl (TaskOK.congr (h.task ti) rfl rfl rfl rfl rfl rfl)
      have hE : ti < E.s.tasks.length := by rw [hf]; exact hi
      have hY : ti < Y.s.tasks.length := by simpa only [Y, putTask, List.length_set] using hE
      have hYU : Y.s.tasks.getD ti default = U := by
        simp only [Y, putTask, List.getD_eq_getElem?_getD, List.getElem?_set_self hE, Option.getD_some]
      have hmY : onMain (Y.s.tasks.getD ti default) = false := by rw [hYU]; exact hOff
      exact KeepsMerged.mk (KeepsMerged.returnWork hy hY hmY) rfl

private theorem at_le_group_member {T : Task} {p : Int64} (hp : p ∈ groupOf T)
    (hs : isStepPlace T T.«at» = true) (hN : T.line.length < 2 ^ 62) : T.«at» ≤ p := by
  have he : groupOf T = T.«at» :: groupAfter T T.«at» := by simp [groupOf, hs]
  rw [he] at hp
  rcases List.mem_cons.mp hp with hp | hp
  · rw [hp]
    exact Int64.le_refl _
  · have hl : T.«at» ≤ T.«at» + 1 := le_succ_of_step (Int64.le_refl _) (isStepPlace_eq_true hs).1 hN
    have hu : T.«at» + 1 ≤ p := Int64.le_iff_toInt_le.mpr (le_of_mem_groupAfterLoop hp)
    exact Int64.le_trans hl hu

private theorem KeepsMerged.passGroup {a x : Stepping} {ti : Nat} (h : KeepsMerged a x)
    (hi : ti < x.s.tasks.length) (hr : (x.s.tasks.getD ti default).state = TaskRunning)
    (hg : grouped (x.s.tasks.getD ti default) = true) (hN : (x.s.tasks.getD ti default).line.length < 2 ^ 62) :
    let T := x.s.tasks.getD ti default
    KeepsMerged a (passGroup x ti ((groupOf T).map (readMember x T))) := by
  let T := x.s.tasks.getD ti default
  let reports := (groupOf T).map (readMember x T)
  let p := (reports.getLastD default).place
  have hp : p = (groupOf T).getLastD T.«at» := passGroup_last x T
  have hmem : p ∈ groupOf T := by
    obtain ⟨ps, he⟩ := groupOf_head T
    rw [hp, he, List.getLastD_cons]
    exact List.getLastD_mem_cons
  have hs := isStepPlace_of_grouped hg
  have hstep := (isStepPlace_eq_true (mem_groupOf_isStepPlace hs hmem)).1
  have hfwd := at_le_group_member hmem hs hN
  let E := (endGroupRuns x T reports (carriedOf reports false) 0).1
  let U := { T with groupTaken := [], groupReturnTo := 0, «at» := p }
  let Y := { E with s.tasks := putTask E.s.tasks ti U, carry := groupReportsOf reports }
  have hf : E.s.tasks = x.s.tasks := endGroupRuns_tasks _ _ _ _ _
  have hu : TaskOK a.s ti U := by
    refine ⟨(h.task ti).1, fun hm => ?_⟩
    obtain ⟨h1, h2, h3, h4, h5⟩ := (h.task ti).2 (show onMain T = true from hm)
    exact ⟨h1, Int64.le_trans h2 hfwd, h3, h4, h5⟩
  have hy : KeepsMerged a Y := KeepsMerged.put (KeepsMerged.of_tasks h hf) rfl hu
  have hE : ti < E.s.tasks.length := by rw [hf]; exact hi
  have hY : ti < Y.s.tasks.length := by simpa only [Y, putTask, List.length_set] using hE
  have hYU : Y.s.tasks.getD ti default = U := by
    simp only [Y, putTask, List.getD_eq_getElem?_getD, List.getElem?_set_self hE, Option.getD_some]
  have hLow := (h.task ti).low_of (stepsPassed_running hr)
  unfold Workflow.passGroup
  exact KeepsMerged.mk (KeepsMerged.moveOn hy hY hLow (by rw [hYU]; exact hstep) (by rw [hYU]; exact hN)) rfl

/-- A group's settle does not move work back from main. Reruns keep the task's place, and a pass moves past the last
active member. Only work not on main can return or reenter an earlier step. -/
theorem KeepsMerged.settleGroup {a x : Stepping} {ti : Nat} (h : KeepsMerged a x)
    (hN : (x.s.tasks.getD ti default).line.length < 2 ^ 62) (inputWaiters : List AgentWaiter) :
    KeepsMerged a (settleGroup x ti inputWaiters) := by
  unfold Workflow.settleGroup
  simp only [Id.run_bind, Id.run_pure, id_run, id_pure, id_bind]
  split
  · exact h
  · rename_i hguard
    have hr : (x.s.tasks.getD ti default).state = TaskRunning :=
      Classical.byContradiction fun hn => hguard (by simp [hn])
    have hg : grouped (x.s.tasks.getD ti default) = true :=
      Classical.byContradiction fun hn => hguard (by simp [Bool.eq_false_iff.mpr hn])
    have hi : ti < x.s.tasks.length := by
      by_cases hn : ti < x.s.tasks.length
      · exact hn
      · rw [getD_default_of_le (Nat.le_of_not_gt hn)] at hg
        exact absurd hg (by decide)
    split
    · exact KeepsMerged.of_tasks h (DoneOnly.startWaitingMembers_same x ti hg inputWaiters).1
    · split
      · exact h
      · split
        · exact KeepsMerged.ofMemberFrame h (DoneOnly.rerunMembers_same x ti _ _ hg).1
        · split
          · rename_i he
            have hm : onMain (x.s.tasks.getD ti default) = false :=
              Bool.eq_false_iff.mpr (fun hm => by simp [hm] at he)
            exact KeepsMerged.enterGroupAgain h hi hm
          · split
            · exact KeepsMerged.returnGroup h hi
            · split
              · exact h
              · exact KeepsMerged.passGroup h hi hr hg hN

/-- info: 'Workflow.KeepsMerged.settleGroup' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeepsMerged.settleGroup

/-- info: 'Workflow.KeepsMerged.ofMemberFrame' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms KeepsMerged.ofMemberFrame

/-- The round of a review round that answers nothing (LEGION 2026-12-17 23:07Z): an effect, no task written. -/
theorem KeepsMerged.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsMerged a x) :
    KeepsMerged a (openRound x ti w) := by
  unfold Workflow.openRound
  split
  · exact KeepsMerged.emit h
  · exact h

/-- A round stuck other than on the merge state: a row's deferral dropped, or a notice; no task written. -/
theorem KeepsMerged.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KeepsMerged a x) :
    KeepsMerged a (stuckRound x t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' km_step

/-- A rejection that returns work names a task whose work is not on main (LEGION 2026-12-17 22:52Z and 2026-12-18
00:51Z, in the fixed `rejectedAttestation`). -/
theorem MergedNeverBack.rejected_unmerged (st : Stepping) (t : Task) (row : Row)
    (h : (rejectedAttestation st t row).1 = true) : onMain t = false := by
  cases hm : onMain t
  · rfl
  · unfold rejectedAttestation at h
    simp [hm] at h

/-- A reviewer's round of task `ti`, which stands at a step of its line and which the reference does not hold on main
and passed. -/
theorem KeepsMerged.settleRound {a x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsMerged a x) (hti : ti < x.s.tasks.length)
    (hl : Low a.s ti) (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hN : (x.s.tasks.getD ti default).line.length < 2 ^ 62) :
    KeepsMerged a (settleRound x ti row before at' c n w) := by
  unfold Workflow.settleRound
  dsimp only
  generalize reviewRound x.s (x.s.tasks.getD ti default) row at' = rr
  obtain ⟨⟨-, heR⟩, -, -⟩ := rejectedAttestation_shape x (x.s.tasks.getD ti default) row
  obtain ⟨⟨-, heA⟩, -, -⟩ := approveAttestation_shape x (x.s.tasks.getD ti default) row
  have htR : (Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [heR]
  have htA : (Workflow.approveAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [heA]
  have hun := MergedNeverBack.rejected_unmerged x (x.s.tasks.getD ti default) row
  generalize Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row = R at htR hun ⊢
  generalize Workflow.approveAttestation x (x.s.tasks.getD ti default) row = P at htA ⊢
  have hR : KeepsMerged a R.2 := KeepsMerged.of_tasks h htR
  have hP : KeepsMerged a P.2 := KeepsMerged.of_tasks h htA
  by_cases c1 : (rr.outcome == RoundOutcome.roundRejected) = true
  · rw [ite_eq_left c1]
    by_cases c2 : (!R.1) = true
    · rw [ite_eq_left c2]; exact KeepsMerged.openRound (KeepsMerged.tellRejection hR)
    · rw [ite_eq_right c2]
      exact KeepsMerged.returnWork hR (by rw [htR]; exact hti) (by rw [htR]; exact hun (by simpa using c2))
  · rw [ite_eq_right c1]
    by_cases c3 : (rr.outcome == RoundOutcome.roundApproved) = true
    · rw [ite_eq_left c3]
      by_cases c4 : (!P.1) = true
      · rw [ite_eq_left c4]; exact KeepsMerged.openRound hP
      · rw [ite_eq_right c4]
        exact KeepsMerged.moveOn hP (by rw [htA]; exact hti) hl (by rw [htA]; exact hok) (by rw [htA]; exact hN)
    · rw [ite_eq_right c3]
      repeat' km_step

/-! ### The settle of the attestations: a pass, again until a pass is quiet -/

/-- The body of `settlePass`'s loop. No rejoin excludes a task whose work is on main. -/
def MergedNeverBack.settleBody (settled : State) (t : Task) (st : Stepping) : Id (ForInStep Stepping) := do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (_, ready) := joinInputs settled.tasks t
  if !implements t && ready &&
      (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      !joinedCurrent settled.tasks t && t.«at» != 0 then
    return .yield (rejoinAttester st ti)
  let (step, ok) := stepAt t t.«at»
  if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
    return .yield st
  let row := rowAt st.s.rows t.id t.«at» step.role
  if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
    if !implements t && t.joinedHead == "" && !(latestRunAt settled.runs t.id (firstAttesting t)).2 then
      return .yield (rejoinAttester st ti true)
    return .yield st
  let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
  if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
    return .yield (rejoinAttester st ti)
  if step.phase == Reviewing && !onMain t &&
      !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
        (!row.decision.person || row.commit != "" || row.record != "")) then
    return .yield st
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := endingOf st.s t step.phase row entry
  return .yield (moveOn st ti { word, version := row.version, role := row.role, session := row.session,
                                head := row.commit, verdict := row.verdict, summary := row.summary,
                                body := row.report } ended worked)

theorem MergedNeverBack.settlePass_eq (st : Stepping) :
    settlePass st = if (!st.s.attests || st.s.lingers) = true then st
      else Id.run (forIn (finishAttested st).s.tasks (finishAttested st)
        (MergedNeverBack.settleBody (finishAttested st).s)) := by
  unfold settlePass
  rfl

/-- The loop leaves the stepping, rejoins an attester that implements nothing (a stale join, a rejected or stale
attestation wait, or a wait before its first join), or moves on a task that runs at a step of its line. -/
theorem MergedNeverBack.settleBody_cases (settled : State) (t : Task) (st : Stepping) :
    ∃ y, MergedNeverBack.settleBody settled t st = ForInStep.yield y ∧
      (y = st ∨ (implements t = false ∧ ∃ c, y = rejoinAttester st (taskIndex st.s.tasks t.id).1 c) ∨
        t.state = TaskRunning ∧ (stepAt t t.«at»).2 = true ∧
          ∃ c e w, y = moveOn st (taskIndex st.s.tasks t.id).1 c e w) := by
  unfold MergedNeverBack.settleBody
  simp only [Id.run_pure, Id.run_bind, bind, pure]
  repeat' split
  all_goals first
    | exact ⟨_, rfl, Or.inl rfl⟩
    | (rename_i hc
       refine ⟨_, rfl, Or.inr (Or.inl ⟨?_, _, rfl⟩)⟩
       simp only [Bool.and_eq_true, Bool.not_eq_true'] at hc
       first | exact hc.1.1.1.1 | exact hc.1.1 | exact hc.1 | (simp_all))
    | (refine ⟨_, rfl, Or.inr (Or.inr ⟨?_, ?_, _, _, _, rfl⟩)⟩ <;> simp_all)

/-- The pass's loop leaves a task that runs and waits for its join: none of its clauses reads it. -/
theorem MergedNeverBack.body_joinWait (settled : State) (t : Task) (st : Stepping) (hr : t.state = TaskRunning)
    (hw : t.wait = WaitJoin) : MergedNeverBack.settleBody settled t st = ForInStep.yield st := by
  have h1 : (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) = false := by
    rw [hr, hw]; cases t.joinBlocked <;> decide
  have h2 : (t.wait != WaitAttestation) = true := by rw [hw]; decide
  unfold MergedNeverBack.settleBody
  simp only [Id.run_pure, Id.run_bind, bind, pure, h1, h2, Bool.and_false, Bool.false_and, Bool.or_true,
    Bool.true_or, Bool.false_eq_true, ↓reduceIte]

/-! ### The reference of a settle that rejoins a task on main -/

/-- `r` is `a`'s tasks but for some tasks that implement nothing, rejoined (LEGION 2026-12-18 20:16Z): the reference a
settle's walk keeps each task on main to, once the settle rejoined it. -/
def MergedNeverBack.RejoinRef (a r : List Task) : Prop :=
  r.length = a.length ∧ ∀ i, r.getD i default = a.getD i default ∨
    implements (a.getD i default) = false ∧ r.getD i default = SettleAttest.Rejoined (a.getD i default)

theorem MergedNeverBack.RejoinRef.refl (a : List Task) : MergedNeverBack.RejoinRef a a :=
  ⟨rfl, fun _ => Or.inl rfl⟩

/-- The stepping `a` with the tasks `r`. -/
def MergedNeverBack.withTasks (a : Stepping) (r : List Task) : Stepping := { a with s := { a.s with tasks := r } }

theorem MergedNeverBack.implements_of_line {u v : Task} (h : u.line = v.line) : implements u = implements v := by
  unfold implements; rw [h]

theorem MergedNeverBack.firstAttesting_of_line {u v : Task} (h : u.line = v.line) :
    firstAttesting u = firstAttesting v := by
  unfold firstAttesting; rw [h]

/-- A task on main now, rejoined, in the reference and now: it keeps what `TaskOK` reads, its count raised in both. -/
theorem MergedNeverBack.taskOK_rejoined {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) (hm : onMain T = true)
    (hi : i < a.tasks.length) :
    TaskOK { a with tasks := a.tasks.set i (SettleAttest.Rejoined (a.tasks.getD i default)) } i
      (SettleAttest.Rejoined T) := by
  have hget : ({ a with tasks := a.tasks.set i (SettleAttest.Rejoined (a.tasks.getD i default)) } : State).tasks.getD
      i default = SettleAttest.Rejoined (a.tasks.getD i default) := by
    simp only [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
  unfold TaskOK
  rw [hget]
  obtain ⟨⟨hc, hps, hpm, hf, -⟩, hb⟩ := hT
  obtain ⟨b1, -, -, -, -⟩ := hb hm
  have hline : T.line = (a.tasks.getD i default).line := (core_eq hc).2.2
  refine ⟨⟨hc, hps, hpm, hf, fun _ _ => ?_⟩, fun _ => ⟨?_, ?_, ?_, ?_, ?_⟩⟩
  · unfold stepsPassed; simp [SettleAttest.Rejoined]; decide
  · show T.pass + 1 = (a.tasks.getD i default).pass + 1
    rw [b1]
  · show firstAttesting (a.tasks.getD i default) ≤ firstAttesting T
    rw [MergedNeverBack.firstAttesting_of_line hline]
    exact Int64.le_refl _
  · intro h; exact absurd h (by unfold stepsPassed; simp [SettleAttest.Rejoined]; decide)
  · intro h; exact absurd h (by unfold isDone; simp [SettleAttest.Rejoined]; decide)
  · intro h; exact absurd h (by simp [SettleAttest.Rejoined]; decide)

/-- A reference with the same tasks. -/
theorem KeepsMerged.ref {a a' b : Stepping} (h : KeepsMerged a b) (ht : a'.s.tasks = a.s.tasks) :
    KeepsMerged a' b := by
  refine ⟨by rw [ht]; exact h.1, by rw [ht]; exact h.2.1, fun i => ?_⟩
  have hT := h.task i
  unfold TaskOK at hT ⊢
  rw [ht]
  exact hT

theorem MergedNeverBack.RejoinRef.ids {a r : List Task} (h : MergedNeverBack.RejoinRef a r) :
    r.map (·.id) = a.map (·.id) := by
  refine List.ext_getElem (by simp [h.1]) fun i h1 h2 => ?_
  have hi : i < r.length := by simpa using h1
  have hi' : i < a.length := by simpa using h2
  have e1 : r.getD i default = r[i] := by simp [List.getD_eq_getElem?_getD, hi]
  have e2 : a.getD i default = a[i] := by simp [List.getD_eq_getElem?_getD, hi']
  simp only [List.getElem_map]
  rcases h.2 i with e | ⟨-, e⟩
  · rw [← e1, ← e2, e]
  · rw [← e1, ← e2, e]; rfl

theorem MergedNeverBack.taskOK_set_ne {a : State} {r : List Task} {i k : Nat} {T U : Task} (hik : i ≠ k)
    (h : TaskOK { a with tasks := r } i T) : TaskOK { a with tasks := r.set k U } i T := by
  unfold TaskOK at h ⊢
  have e : (r.set k U).getD i default = r.getD i default := by
    simp only [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hik)]
  simp only at h ⊢
  rw [e]
  exact h

/-- A rejoin of a task on main at index `k`, the reference holding it as it was (`r_k = a_k`) and the reference's task
implementing nothing, its first attesting place on its line, no task verifying: the reference rejoins it too, and the
walk reaches the rejoin's output from it, its count raised in both (`taskOK_rejoined`). -/
theorem MergedNeverBack.rejoin_onMain {a y : Stepping} {r : List Task} {k : Nat} {carried : Bool}
    (hR : MergedNeverBack.RejoinRef a.s.tasks r) (hy : KeepsMerged (MergedNeverBack.withTasks a r) y)
    (hti : k < y.s.tasks.length) (hra : r.getD k default = a.s.tasks.getD k default)
    (himpA : implements (a.s.tasks.getD k default) = false) (hm : onMain (y.s.tasks.getD k default) = true)
    (hi : implements (y.s.tasks.getD k default) = false)
    (hok' : (stepAt (y.s.tasks.getD k default) (firstAttesting (y.s.tasks.getD k default))).2 = true)
    (hv : aTaskVerifies y.s.tasks = false) :
    MergedNeverBack.RejoinRef a.s.tasks (r.set k (SettleAttest.Rejoined (r.getD k default))) ∧
      KeepsMerged (MergedNeverBack.withTasks a (r.set k (SettleAttest.Rejoined (r.getD k default))))
        (rejoinAttester y k carried) ∧
      (rejoinAttester y k carried).s.tasks = y.s.tasks.set k (SettleAttest.Rejoined (y.s.tasks.getD k default)) := by
  have hT := hy.task k
  have hyl : y.s.tasks.length = r.length := hy.2.1
  have hrk : k < r.length := by rw [← hyl]; exact hti
  have htasks : (rejoinAttester y k carried).s.tasks =
      y.s.tasks.set k (SettleAttest.Rejoined (y.s.tasks.getD k default)) := by
    rw [SettleAttest.rejoin_full y k hi hok']
    unfold SettleAttest.rejoinedFrom
    simp only [hv, Bool.false_eq_true, ↓reduceIte]
    try rfl
  refine ⟨⟨by simp [hR.1], fun i => ?_⟩, ⟨?_, ?_, fun i => ?_⟩, htasks⟩
  · by_cases hik : i = k
    · subst hik
      right
      refine ⟨himpA, ?_⟩
      have e : (r.set i (SettleAttest.Rejoined (r.getD i default))).getD i default =
          SettleAttest.Rejoined (r.getD i default) := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_set_self hrk, Option.getD_some]
      rw [e, hra]
    · have e : (r.set k (SettleAttest.Rejoined (r.getD k default))).getD i default = r.getD i default := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hik)]
      rw [e]
      exact hR.2 i
  · show ((r.set k _).map (·.id)).Nodup
    have : (r.set k (SettleAttest.Rejoined (r.getD k default))).map (·.id) = r.map (·.id) := by
      apply List.ext_getElem (by simp)
      intro i h1 h2
      simp only [List.getElem_map, List.getElem_set]
      split
      · rename_i he
        subst he
        simp [SettleAttest.Rejoined, List.getD_eq_getElem?_getD, hrk]
      · rfl
    rw [this]; exact hy.1
  · show (rejoinAttester y k carried).s.tasks.length = (r.set k _).length
    rw [htasks]; simp [hyl]
  · rw [htasks]
    by_cases hik : i = k
    · subst hik
      have e : (y.s.tasks.set i (SettleAttest.Rejoined (y.s.tasks.getD i default))).getD i default =
          SettleAttest.Rejoined (y.s.tasks.getD i default) := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_set_self hti, Option.getD_some]
      rw [e]
      exact MergedNeverBack.taskOK_rejoined hT hm hrk
    · have e : (y.s.tasks.set k (SettleAttest.Rejoined (y.s.tasks.getD k default))).getD i default =
          y.s.tasks.getD i default := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hik)]
      rw [e]
      exact MergedNeverBack.taskOK_set_ne hik (hy.task i)

/-- After a rejoin on main at `k`, a task the reference rejoined runs and waits for its join: at `k` the rejoin's
output, elsewhere as before it. -/
theorem MergedNeverBack.joinWait_set {a : Stepping} {r : List Task} {y y' : Stepping} {k : Nat}
    (hti : k < y.s.tasks.length)
    (htasks : y'.s.tasks = y.s.tasks.set k (SettleAttest.Rejoined (y.s.tasks.getD k default)))
    (hJ : ∀ i, r.getD i default ≠ a.s.tasks.getD i default →
      (y.s.tasks.getD i default).state = TaskRunning ∧ (y.s.tasks.getD i default).wait = WaitJoin) :
    ∀ i, (r.set k (SettleAttest.Rejoined (r.getD k default))).getD i default ≠ a.s.tasks.getD i default →
      (y'.s.tasks.getD i default).state = TaskRunning ∧ (y'.s.tasks.getD i default).wait = WaitJoin := by
  intro i hi'
  rw [htasks]
  by_cases hik : i = k
  · subst hik
    simp only [List.getD_eq_getElem?_getD, List.getElem?_set_self hti, Option.getD_some]
    exact ⟨rfl, rfl⟩
  · have e : (r.set k (SettleAttest.Rejoined (r.getD k default))).getD i default = r.getD i default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hik)]
    rw [e] at hi'
    have e' : (y.s.tasks.set k (SettleAttest.Rejoined (y.s.tasks.getD k default))).getD i default =
        y.s.tasks.getD i default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hik)]
    rw [e']
    exact hJ i hi'

/-- What the walk holds through the settle's passes: a reference `r`, `a`'s tasks with some that implement nothing
rejoined (`RejoinRef`), from which the walk reaches `x`; each task so rejoined still runs and waits for its join in
`x`, so no later clause of the settle reads it (`body_joinWait`). -/
def MergedNeverBack.SettleInv (a x : Stepping) : Prop :=
  ∃ r, MergedNeverBack.RejoinRef a.s.tasks r ∧ KeepsMerged (MergedNeverBack.withTasks a r) x ∧
    ∀ i, r.getD i default ≠ a.s.tasks.getD i default →
      (x.s.tasks.getD i default).state = TaskRunning ∧ (x.s.tasks.getD i default).wait = WaitJoin

/-- A write of another task keeps a task that runs and waits for its join. -/
theorem MergedNeverBack.joinWait_frame {x y : Stepping} {k i : Nat} (hfr : SettleFrame.Frame k x y) (hik : i ≠ k)
    (h : (x.s.tasks.getD i default).state = TaskRunning ∧ (x.s.tasks.getD i default).wait = WaitJoin) :
    (y.s.tasks.getD i default).state = TaskRunning ∧ (y.s.tasks.getD i default).wait = WaitJoin := by
  rw [(hfr.2 i hik).of_ne (by rw [h.1]; decide)]
  exact h

/-- **A pass of the settle** (`settlePass`: the finish, then the loop) keeps the walk. The finish makes a passed task
done (`KeepsMerged.finishAttested`) and keeps a task that runs. At each task of the loop: one the reference rejoined in
an earlier pass runs and waits for its join, so the loop leaves it (`body_joinWait`); otherwise a rejoin of a task off
main is a return (`KeepsMerged.rejoinAttester`), a rejoin of one on main is rejoined in the reference too
(`rejoin_onMain`), and a move reads a task that runs, so not one the reference holds on main and passed (`Low`). -/
theorem MergedNeverBack.SettleInv.pass {a x : Stepping} (hL : ∀ u ∈ a.s.tasks, u.line.length < 2 ^ 62)
    (hI : MergedNeverBack.SettleInv a x) : MergedNeverBack.SettleInv a (settlePass x) := by
  rw [MergedNeverBack.settlePass_eq]
  split
  · exact hI
  obtain ⟨r0, hR0, h0, hJ0⟩ := hI
  have hF : KeepsMerged (MergedNeverBack.withTasks a r0) (Workflow.finishAttested x) := KeepsMerged.finishAttested h0
  have hJF : ∀ i, r0.getD i default ≠ a.s.tasks.getD i default →
      ((Workflow.finishAttested x).s.tasks.getD i default).state = TaskRunning ∧
      ((Workflow.finishAttested x).s.tasks.getD i default).wait = WaitJoin := by
    intro i hi
    obtain ⟨h1, h2⟩ := hJ0 i hi
    rw [((SettleFrame.whole_finishAttested x).2 i).of_ne (by rw [h1]; decide)]
    exact ⟨h1, h2⟩
  generalize hS : Workflow.finishAttested x = S at hF hJF ⊢
  have hNS : (S.s.tasks.map (·.id)).Nodup := hF.nodup
  have hSids : S.s.tasks.map (·.id) = a.s.tasks.map (·.id) := hF.ids.trans hR0.ids
  let P : List Task → Stepping → Prop := fun done y =>
    ∃ r, MergedNeverBack.RejoinRef a.s.tasks r ∧
      (∀ i, r.getD i default ≠ a.s.tasks.getD i default →
        r0.getD i default ≠ a.s.tasks.getD i default ∨ ∃ u ∈ done, (taskIndex a.s.tasks u.id).1 = i) ∧
      KeepsMerged (MergedNeverBack.withTasks a r) y ∧
      (∀ i, r.getD i default ≠ a.s.tasks.getD i default →
        (y.s.tasks.getD i default).state = TaskRunning ∧ (y.s.tasks.getD i default).wait = WaitJoin) ∧
      ∀ u ∈ S.s.tasks, u.id ∉ done.map (·.id) →
        (y.s.tasks.getD (taskIndex y.s.tasks u.id).1 default).«at» = u.«at»
  have hP : P S.s.tasks (Id.run (forIn S.s.tasks S (MergedNeverBack.settleBody S.s))) := by
    refine Rows.forIn_prefix S.s.tasks S (MergedNeverBack.settleBody S.s) P ⟨r0, hR0, fun i hi => Or.inl hi, hF,
      hJF, fun u hu _ => by rw [MergedNeverBack.getD_index_of_mem hNS hu]⟩ ?_
    intro done t rest y hl ⟨r, hR, hD, hy, hJ, hat⟩
    have hrids : r.map (·.id) = a.s.tasks.map (·.id) := hR.ids
    have ht : t ∈ S.s.tasks := by rw [hl]; simp
    have hnd : (done ++ t :: rest).map (·.id) |>.Nodup := by rw [← hl]; exact hNS
    have htd : t.id ∉ done.map (·.id) := by
      intro hm
      simp only [List.map_append, List.map_cons] at hnd
      exact (List.nodup_append.1 hnd).2.2 _ hm _ (List.mem_cons_self) rfl
    have hyids : y.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by
      rw [hy.ids]; exact hrids
    have hfound : t.id ∈ y.s.tasks.map (·.id) := by rw [hyids, ← hSids]; exact List.mem_map_of_mem ht
    obtain ⟨hti, hid⟩ := Rows.taskIndex_mem hfound
    have hSt : S.s.tasks.getD (taskIndex S.s.tasks t.id).1 default = t := MergedNeverBack.getD_index_of_mem hNS ht
    have hidx : (taskIndex y.s.tasks t.id).1 = (taskIndex a.s.tasks t.id).1 := by
      rw [taskIndex_ids hyids]
    have hidxS : (taskIndex S.s.tasks t.id).1 = (taskIndex a.s.tasks t.id).1 := by rw [taskIndex_ids hSids]
    have hSk : S.s.tasks.getD (taskIndex y.s.tasks t.id).1 default = t := by rw [hidx, ← hidxS]; exact hSt
    -- the tasks done so far were rejoined at their own indices, not `t`'s
    have hnotdone : ¬ ∃ u ∈ done, (taskIndex a.s.tasks u.id).1 = (taskIndex y.s.tasks t.id).1 := by
      rintro ⟨u, hu, hui⟩
      have hua : u.id ∈ a.s.tasks.map (·.id) := by
        rw [← hSids]
        have : u ∈ S.s.tasks := by rw [hl]; simp [hu]
        exact List.mem_map_of_mem this
      obtain ⟨-, huid⟩ := Rows.taskIndex_mem hua
      have hta : t.id ∈ a.s.tasks.map (·.id) := by rw [← hSids]; exact List.mem_map_of_mem ht
      obtain ⟨-, htid⟩ := Rows.taskIndex_mem hta
      rw [hui, hidx] at huid
      rw [huid] at htid
      exact htd (by rw [← htid]; exact List.mem_map_of_mem hu)
    have hDmono : ∀ i, r.getD i default ≠ a.s.tasks.getD i default →
        r0.getD i default ≠ a.s.tasks.getD i default ∨ ∃ u ∈ done ++ [t], (taskIndex a.s.tasks u.id).1 = i :=
      fun i hi => by
        rcases hD i hi with h | ⟨u, hu, e⟩
        · exact Or.inl h
        · exact Or.inr ⟨u, List.mem_append_left _ hu, e⟩
    -- the other tasks keep their places under a write of task `t`'s index
    have hother : ∀ y' : Stepping, SettleFrame.Frame (taskIndex y.s.tasks t.id).1 y y' →
        ∀ u ∈ S.s.tasks, u.id ∉ (done ++ [t]).map (·.id) →
          (y'.s.tasks.getD (taskIndex y'.s.tasks u.id).1 default).«at» = u.«at» := by
      intro y' hfr u hu hud
      have hud' : u.id ∉ done.map (·.id) := fun hm => hud (by simp only [List.map_append]; exact List.mem_append_left _ hm)
      have hne : u.id ≠ t.id := fun he => hud (by simp [he])
      have hix : taskIndex y'.s.tasks u.id = taskIndex y.s.tasks u.id := taskIndex_ids hfr.1.2.2.1 u.id
      rw [hix]
      have hfu : u.id ∈ y.s.tasks.map (·.id) := by rw [hyids, ← hSids]; exact List.mem_map_of_mem hu
      obtain ⟨hui, huid⟩ := Rows.taskIndex_mem hfu
      have hij : (taskIndex y.s.tasks u.id).1 ≠ (taskIndex y.s.tasks t.id).1 := by
        intro he; rw [he, hid] at huid; exact hne huid.symm
      rcases hfr.2 _ hij with e | ⟨-, e⟩ <;> rw [e] <;> exact hat u hu hud'
    have hsame : P (done ++ [t]) y := ⟨r, hR, hDmono, hy, hJ, fun u hu hud =>
      hat u hu (fun hm => hud (by simp only [List.map_append]; exact List.mem_append_left _ hm))⟩
    by_cases hold : r0.getD (taskIndex y.s.tasks t.id).1 default = a.s.tasks.getD (taskIndex y.s.tasks t.id).1 default
    rotate_left
    · -- the reference rejoined `t`'s index in an earlier pass: `t` runs and waits for its join
      obtain ⟨hr1, hw1⟩ := hJF _ hold
      rw [hSk] at hr1 hw1
      exact ⟨y, MergedNeverBack.body_joinWait S.s t y hr1 hw1, hsame⟩
    have hra : r.getD (taskIndex y.s.tasks t.id).1 default = a.s.tasks.getD (taskIndex y.s.tasks t.id).1 default := by
      refine Classical.byContradiction fun hne => ?_
      rcases hD _ hne with h | h
      · exact h hold
      · exact hnotdone h
    have hkeep : ∀ y', KeepsMerged (MergedNeverBack.withTasks a r) y' →
        SettleFrame.Frame (taskIndex y.s.tasks t.id).1 y y' → P (done ++ [t]) y' :=
      fun y' hk hfr => ⟨r, hR, hDmono, hk, fun i hi =>
        MergedNeverBack.joinWait_frame hfr (fun he => hi (by rw [he]; exact hra)) (hJ i hi), hother _ hfr⟩
    have hlow : stepsPassed t = false → Low (MergedNeverBack.withTasks a r).s (taskIndex y.s.tasks t.id).1 := by
      intro hp
      have := TaskOK.low_of (hF.task (taskIndex S.s.tasks t.id).1) (by rw [hSt]; exact hp)
      rw [hidxS, ← hidx] at this
      intro hm
      show stepsPassed (r.getD _ default) = false
      rw [hra]
      have h' := this (by show onMain (r0.getD _ default) = true; rw [hold, ← hra]; exact hm)
      change stepsPassed (r0.getD _ default) = false at h'
      rw [hold] at h'
      exact h'
    obtain ⟨y', hb, hc⟩ := MergedNeverBack.settleBody_cases S.s t y
    refine ⟨y', hb, ?_⟩
    rcases hc with rfl | ⟨_, carried, rfl⟩ | ⟨hrun, hok, c, e, w, rfl⟩
    · exact hsame
    · cases hm : onMain (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default)
      · exact hkeep _ (KeepsMerged.rejoinAttester hy hm) (SettleFrame.rejoin_frame y _ carried).1
      rcases (SettleFrame.rejoin_frame y (taskIndex y.s.tasks t.id).1 carried).2 with heq | ⟨-, -, -, heq, -⟩ | ⟨hi, hv, -⟩
      · rw [heq]; exact hsame
      -- while a task verifies the rejoin holds the task: the wait writes only its wait
      · rw [heq]; exact hkeep _ (KeepsMerged.waitVerifying hy) (SettleFrame.waitVerifying_frame y _)
      cases hok' : (stepAt (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default)
          (firstAttesting (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default))).2
      · rw [SettleAttest.rejoin_noop y _ hok']; exact hsame
      have hfr := (SettleFrame.rejoin_frame y (taskIndex y.s.tasks t.id).1 carried).1
      generalize hk : (taskIndex y.s.tasks t.id).1 = k at hm hi hok' hra hti hfr
      have hline : (y.s.tasks.getD k default).line = (a.s.tasks.getD k default).line := by
        rw [← hra]; exact (core_eq (hy.task k).1.1).2.2
      have himpA : implements (a.s.tasks.getD k default) = false := by
        rw [← MergedNeverBack.implements_of_line hline]; exact hi
      obtain ⟨hR', hk', htasks⟩ := MergedNeverBack.rejoin_onMain (carried := carried) hR hy hti hra himpA hm hi hok' hv
      refine ⟨_, hR', fun i hi' => ?_, hk', MergedNeverBack.joinWait_set hti htasks hJ,
        hother _ (by rw [hk]; exact hfr)⟩
      by_cases hik : i = k
      · subst hik
        exact Or.inr ⟨t, by simp, by rw [← hk, hidx]⟩
      · have e : (r.set k (SettleAttest.Rejoined (r.getD k default))).getD i default = r.getD i default := by
          simp only [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hik)]
        rw [e] at hi'
        exact hDmono i hi'
    · have hat' : (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).«at» = t.«at» := hat t ht htd
      have hline : (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).line = t.line := by
        have h1 := (hy.task (taskIndex y.s.tasks t.id).1).1.1
        have h2 := (hF.task (taskIndex y.s.tasks t.id).1).1.1
        rw [hSk] at h2
        change core _ = core (r.getD _ default) at h1
        change core _ = core (r0.getD _ default) at h2
        rw [hra] at h1
        rw [hold] at h2
        exact (core_eq (h1.trans h2.symm)).2.2
      have hok' : (stepAt (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default)
          (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).«at»).2 = true := by
        rw [hat', Rows.stepAt_congr hline]; exact hok
      have hN : (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).line.length < 2 ^ 62 := by
        have hla : (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).line =
            (a.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).line := by
          rw [← hra]; exact (core_eq (hy.task _).1.1).2.2
        rw [hla]
        have hai : (taskIndex y.s.tasks t.id).1 < a.s.tasks.length := by
          have hyl : y.s.tasks.length = a.s.tasks.length := hy.2.1.trans hR.1
          rw [← hyl]; exact hti
        exact hL _ (Rows.getD_mem hai)
      exact hkeep _ (KeepsMerged.moveOn hy hti (hlow (stepsPassed_running hrun)) hok' hN)
        (SettleFrame.moveOn_frame y _ c e w hti hy.nodup).1
  obtain ⟨r, hR, -, hk, hJ, -⟩ := hP
  exact ⟨r, hR, hk, hJ⟩

/-- **The settle of the attestations**, from a stepping the walk reached, the reference's lines shorter than `2 ^ 62`
steps: the walk reaches its output from the reference with each task on main that the settle rejoined rejoined
(`RejoinRef`), each other task as it was. The settle is the pass again until a pass is quiet
(`settleRounds`); a task on main a pass rejoins runs and waits for its join after it, which no later clause reads, so
it is rejoined once (`SettleInv`). -/
theorem KeepsMerged.settleAttestations {a x : Stepping} (h : KeepsMerged a x)
    (hL : ∀ u ∈ a.s.tasks, u.line.length < 2 ^ 62) :
    ∃ r, MergedNeverBack.RejoinRef a.s.tasks r ∧
      KeepsMerged (MergedNeverBack.withTasks a r) (settleAttestations x) := by
  have h0 : MergedNeverBack.SettleInv a x :=
    ⟨a.s.tasks, MergedNeverBack.RejoinRef.refl _, h.ref rfl, fun i hi => absurd rfl hi⟩
  obtain ⟨r, hR, hk, -⟩ :=
    SettleRepeat.settle_inv (MergedNeverBack.SettleInv a) (fun _ hx => MergedNeverBack.SettleInv.pass hL hx) x h0
  exact ⟨r, hR, hk⟩

end Workflow
