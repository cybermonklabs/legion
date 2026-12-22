import Cores.ProgressLine.Workflow.C5
import Cores.ProgressLine.Workflow.ProofsAttest
import Cores.ProgressLine.Workflow.Rows.Inputs
import Cores.ProgressLine.Workflow.GateRules
import Cores.ProgressLine.Workflow.SettleAttest
import Cores.ProgressLine.Workflow.RerunDone

namespace ProgressLine
open _root_.Workflow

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

theorem core_eq {u v : Task} (h : core u = core v) : u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line := by sorry

theorem shape_eq {u v : Task} (h : shape u = shape v) : u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line := by sorry

theorem core_of_shape {u v : Task} (h : shape u = shape v) : core u = core v := by sorry

theorem shape_onMainFact {u v : Task} (h : shape u = shape v) :
    u.passedHeadOnMain = v.passedHeadOnMain ∧ u.passedHead = v.passedHead := by sorry

theorem ids_of_core {a b : List Task} (h : a.map core = b.map core) : a.map (·.id) = b.map (·.id) := by sorry

theorem getD_default_of_le {l : List Task} {i : Nat} (h : l.length ≤ i) : l.getD i default = default := by sorry

theorem taskIndex_ids {a b : List Task} (h : a.map (·.id) = b.map (·.id)) (id : String) :
    taskIndex a id = taskIndex b id := by sorry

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
theorem onMain_follows {A T : Task} (h : Kept A T) (hm : onMain T = true) : onMain A = true := by sorry

/-- A task off main now, on main in the reference, was not passed there: its ancestry fact fell. -/
theorem not_passed_of_off {A T : Task} (h : Kept A T) (hA : onMain A = true) (hT : onMain T = false) :
    stepsPassed A = false := by sorry

theorem Kept.of_shape {A T T' : Task} (h : Kept A T) (hsh : shape T' = shape T) (hps : T'.pullState = T.pullState)
    (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase) : Kept A T' := by sorry

theorem onMain_of_shape {T T' : Task} (hsh : shape T' = shape T) (hps : T'.pullState = T.pullState)
    (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase) : onMain T' = onMain T := by sorry

theorem stepsPassed_of_isDone {T : Task} (h : isDone T = true) : stepsPassed T = true := by sorry

theorem stepsPassed_of_done {T : Task} (h : T.state = TaskDone) : stepsPassed T = true := by sorry

theorem TaskOK.congr {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hps : T'.pullState = T.pullState) (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hpass : T'.pass = T.pass) (hat : T'.«at» = T.«at») (hst : T'.state = T.state) : TaskOK a i T' := by sorry

/-- A state written to a task the reference does not hold merged and passed. -/
theorem TaskOK.low {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hl : Low a i) (hsh : shape T' = shape T)
    (hps : T'.pullState = T.pullState) (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hpass : T'.pass = T.pass) (hat : T'.«at» = T.«at») : TaskOK a i T' := by sorry

/-- A task written that is not on main. -/
theorem TaskOK.unmerged {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T)
    (hm : onMain T = false) (hsh : shape T' = shape T) (hps : T'.pullState = T.pullState)
    (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase) : TaskOK a i T' := by sorry

/-- A task made done. -/
theorem TaskOK.done {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) :
    TaskOK a i { T with state := TaskDone, wait := "" } := by sorry

/-- A task that runs gives `Low` at its index: on main now, its `Back` keeps the reference's pass; off main now, its
ancestry fact fell, which `FlagFalls` allows only where the reference does not hold it passed. -/
theorem TaskOK.low_of {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) (hp : stepsPassed T = false) : Low a i := by sorry

/-- A task off main now gives `Low` at its index. -/
theorem TaskOK.low_of_off {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) (hm : onMain T = false) : Low a i := by sorry

theorem stepsPassed_running {T : Task} (h : T.state = TaskRunning) : stepsPassed T = false := by sorry

/-- A place of a step of a line shorter than `2 ^ 62` steps, as an integer. -/
theorem stepAt_bounds {t : Task} {p : Int64} (h : (stepAt t p).2 = true) (hN : t.line.length < 2 ^ 62) :
    1 ≤ p.toInt ∧ p.toInt ≤ t.line.length := by sorry

/-- One place on from a place of a step. -/
theorem le_succ_of_step {A p : Int64} {t : Task} (h : A ≤ p) (hok : (stepAt t p).2 = true)
    (hN : t.line.length < 2 ^ 62) : A ≤ p + 1 := by sorry

/-- A task moved on one place from a step of its line. -/
theorem TaskOK.forward {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) (hok : (stepAt T T.«at»).2 = true)
    (hN : T.line.length < 2 ^ 62) : TaskOK a i { T with «at» := T.«at» + 1 } := by sorry

/-- A pass recorded (`passAttested`'s first part): the passed head may move, and the ancestry fact falls where it
does; the task's core, pull request, count of returns, place and state are kept. The reference does not hold it on
main and passed (`Low`), so a fact that falls here falls for a task the reference does not hold passed. -/
theorem TaskOK.record {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hl : Low a i)
    (hc : core T' = core T) (hps : T'.pullState = T.pullState)
    (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hfl : T'.passedHeadOnMain = true → T.passedHeadOnMain = true ∧ T'.passedHead = T.passedHead)
    (hpass : T'.pass = T.pass) (hat : T'.«at» = T.«at») (hst : T'.state = T.state) : TaskOK a i T' := by sorry

theorem Back.refl (A : Task) : Back A A := by sorry

theorem Kept.refl (A : Task) : Kept A A := by sorry

theorem TaskOK.refl (a : State) (i : Nat) : TaskOK a i (a.tasks.getD i default) := by sorry

end MergedNeverBack

open MergedNeverBack

/-- `b` keeps `a`'s task count, and each task as `TaskOK` says. -/
def KeepsMerged (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.length = a.s.tasks.length ∧ ∀ i, TaskOK a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` starts: `a`'s task of its id kept and not sent back, and not held merged and passed
by the reference. -/
def StartOK (a : Stepping) (t : Task) : Prop :=
  TaskOK a.s (taskIndex a.s.tasks t.id).1 t ∧ Low a.s (taskIndex a.s.tasks t.id).1

theorem KeepsMerged.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) : KeepsMerged a a := by sorry

theorem KeepsMerged.task {a b : Stepping} (h : KeepsMerged a b) (i : Nat) : TaskOK a.s i (b.s.tasks.getD i default) := by sorry

theorem KeepsMerged.cores {a b : Stepping} (h : KeepsMerged a b) : b.s.tasks.map core = a.s.tasks.map core := by sorry

theorem KeepsMerged.ids {a b : Stepping} (h : KeepsMerged a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by sorry

theorem KeepsMerged.index {a b : Stepping} (h : KeepsMerged a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id := by sorry

theorem KeepsMerged.nodup {a b : Stepping} (h : KeepsMerged a b) : (b.s.tasks.map (·.id)).Nodup := by sorry

/-- A record update that keeps the tasks. -/
theorem KeepsMerged.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsMerged a x)
    (ht : S.tasks = x.s.tasks) : KeepsMerged a { s := S, effects := E, «at» := t } := by sorry

/-- A record update that writes one task `TaskOK` holds of. -/
theorem KeepsMerged.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsMerged a x) (ht : S.tasks = putTask x.s.tasks i T) (hT : TaskOK a.s i T) :
    KeepsMerged a { s := S, effects := E, «at» := t } := by sorry

theorem KeepsMerged.fresh_id {a x : Stepping} (h : KeepsMerged a x) (id : String) :
    TaskOK a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1
      (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by sorry

theorem KeepsMerged.fresh_at {a x : Stepping} (h : KeepsMerged a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    TaskOK a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 (x.s.tasks.getD ti default) := by sorry

/-- The index a fresh read of a task by its id stands at, from the reference. -/
theorem KeepsMerged.fresh_index {a x : Stepping} (h : KeepsMerged a x) (id : String) :
    (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1 = (taskIndex a.s.tasks id).1 := by sorry

theorem StartOK.congr {a : Stepping} {t t' : Task} (ht : StartOK a t) (hsh : shape t' = shape t)
    (hps : t'.pullState = t.pullState) (hpm : t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase)
    (hpass : t'.pass = t.pass) (hat : t'.«at» = t.«at») (hst : t'.state = t.state) : StartOK a t' := by sorry

/-- A task read fresh by an id, where the reference does not hold that id's task merged and passed. -/
theorem StartOK.fresh {a y z : Stepping} (hy : KeepsMerged a y) (hz : KeepsMerged a z) (id : String)
    (hl : Low a.s (taskIndex a.s.tasks id).1) :
    StartOK a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by sorry

/-- A task read fresh at an index, where the reference does not hold it merged and passed. -/
theorem StartOK.fresh_at {a x : Stepping} (h : KeepsMerged a x) {ti : Nat} (hti : ti < x.s.tasks.length)
    (hl : Low a.s ti) : StartOK a (x.s.tasks.getD ti default) := by sorry

/-- `Low` at the index of a task, from its `TaskOK` there and its not having passed. -/
theorem StartOK.of_task {a : Stepping} {t : Task} (ht : TaskOK a.s (taskIndex a.s.tasks t.id).1 t)
    (hp : stepsPassed t = false) : StartOK a t := by sorry

/-- A task written at its own id's index. -/
theorem KeepsMerged.putId {a x : Stepping} {S : State} {E : List Effect} {at' : Core.Time} {t T : Task}
    (h : KeepsMerged a x) (htk : S.tasks = putTask x.s.tasks (taskIndex x.s.tasks t.id).1 T)
    (hT : TaskOK a.s (taskIndex a.s.tasks t.id).1 T) : KeepsMerged a { s := S, effects := E, «at» := at' } := by sorry

/-! ### The functions that keep the tasks -/

theorem KeepsMerged.emit {a x : Stepping} {f : Effect} (h : KeepsMerged a x) : KeepsMerged a (emit x f).2 := by sorry

theorem KeepsMerged.spend {a x : Stepping} {r : Report} (h : KeepsMerged a x) : KeepsMerged a (spend x r) := by sorry

theorem KeepsMerged.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsMerged a x) :
    KeepsMerged a (owe x k o) := by sorry

theorem KeepsMerged.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsMerged a x) :
    KeepsMerged a (mootOwed x m by_) := by sorry

theorem KeepsMerged.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsMerged a x) :
    KeepsMerged a (closeOwed x m outcome) := by sorry

theorem KeepsMerged.tellEnded {a x : Stepping} {n : Notice} (h : KeepsMerged a x) : KeepsMerged a (tellEnded x n) := by sorry

theorem KeepsMerged.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsMerged a x) :
    KeepsMerged a (forgetRunningAgent x task) := by sorry

theorem KeepsMerged.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsMerged a x) : KeepsMerged a (rememberRunningAgent x t step claim) := by sorry

theorem KeepsMerged.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsMerged a x) :
    KeepsMerged a (rememberHeldRetroAgent x task) := by sorry

theorem KeepsMerged.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsMerged a x) :
    KeepsMerged a (removeAgentWait x i) := by sorry

theorem KeepsMerged.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsMerged a x) :
    KeepsMerged a (mootAgentWait x i by_) := by sorry

theorem KeepsMerged.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsMerged a q) : KeepsMerged a (markAgentWait q from_ id why) := by sorry

theorem KeepsMerged.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsMerged a x) : KeepsMerged a { x with effects := oweFailedFrom x.effects «from» id why } := by sorry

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
    KeepsMerged a (if c then x else y) := by sorry

theorem km_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsMerged a m)
    (hk : ∀ y, KeepsMerged a y → KeepsMerged a (k y)) : KeepsMerged a (m >>= k) := by sorry

theorem kmP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsMerged a m)
    (hk : ∀ y, KeepsMerged a y → KeepsMergedP a (k y)) : KeepsMergedP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem km_pure {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (Pure.pure x : Id Stepping) := by sorry

theorem km_run {a : Stepping} {x : Id Stepping} (h : KeepsMerged a x) : KeepsMerged a (Id.run x) := by sorry

theorem kmP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsMergedP a x) : KeepsMergedP a (Id.run x) := by sorry

theorem kmP_pure {a x : Stepping} {b : Bool} (h : KeepsMerged a x) :
    KeepsMergedP a (Pure.pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem kmP_mk {a x : Stepping} {b : Bool} (h : KeepsMerged a x) : KeepsMergedP a (b, x) := by sorry

theorem kmP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsMergedP a x)
    (hy : KeepsMergedP a y) : KeepsMergedP a (if c then x else y) := by sorry

theorem km_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsMerged a init) (hf : ∀ x ∈ l, ∀ y, KeepsMerged a y → KeepsMergedStep a (f x y)) :
    KeepsMerged a (forIn l init f) := by sorry

/-- `km_forIn` for two references at once: a loop whose passes keep both. A pass reads the second reference where a
fact of the loop's start must hold of its current stepping (`KeepsMerged.returnLacking`). -/
theorem km_forIn2 {α : Type} {a c init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsMerged a init) (h1 : KeepsMerged c init)
    (hf : ∀ x ∈ l, ∀ y, KeepsMerged a y → KeepsMerged c y → KeepsMergedStep a (f x y) ∧ KeepsMergedStep c (f x y)) :
    KeepsMerged a (forIn l init f) ∧ KeepsMerged c (forIn l init f) := by sorry

theorem km_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsMerged a init) (hf : ∀ x, ∀ y, KeepsMerged a y → KeepsMergedStep a (f x y)) :
    KeepsMerged a (forIn [:n] init f) := by sorry

theorem km_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsMerged a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsMerged a y.1 → KeepsMergedStepM a (f x y)) :
    KeepsMerged a (Id.run (forIn l init f)).1 := by sorry

theorem km_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsMerged a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsMerged a y.1 → KeepsMerged a (k y)) :
    KeepsMerged a (m >>= k : Id Stepping) := by sorry

theorem kmStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsMerged a x) :
    KeepsMergedStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := by sorry

theorem kmStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsMerged a x) :
    KeepsMergedStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := by sorry

theorem kmStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsMerged a y.1) :
    KeepsMergedStepM a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem kmStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsMerged a y.1) :
    KeepsMergedStepM a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem kmStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsMerged a m) (hk : ∀ y, KeepsMerged a y → KeepsMergedStep a (k y)) :
    KeepsMergedStep a (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem kmStep_yield {a y : Stepping} (h : KeepsMerged a y) :
    KeepsMergedStep a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem kmStep_done {a y : Stepping} (h : KeepsMerged a y) :
    KeepsMergedStep a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem kmStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c]
    (hx : KeepsMergedStep a x) (hy : KeepsMergedStep a y) : KeepsMergedStep a (if c then x else y) := by sorry

theorem optKm_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsMerged a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsMerged a y.1 → OptKeepsMergedStep a (f x y)) :
    OptKeepsMerged a (Id.run (forIn l init f)).1 := by sorry

theorem kmP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsMerged a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsMerged a y.1 → KeepsMergedP a (k y)) :
    KeepsMergedP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optKmStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsMerged a x) :
    OptKeepsMergedStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optKmStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsMergedStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optKmStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsMerged a o) : OptKeepsMergedStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optKm_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsMerged a o)
    (hr : o = some r) : KeepsMergedP a (Pure.pure r : Id (Bool × Stepping)) := by sorry

theorem optKm_none {a : Stepping} : OptKeepsMerged a none := by sorry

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
  if pred == some ``_root_.ProgressLine.Workflow.MergedNeverBack.TaskOK then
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
  if pred == some ``_root_.ProgressLine.Workflow.StartOK then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| refine StartOK.fresh ?_ ?_ _ ?_))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| refine StartOK.congr (StartOK.fresh ?_ ?_ _ ?_) rfl rfl rfl rfl rfl rfl))
      return
    throwError "km_step: no closer for {T}"
  unless pred == some ``_root_.ProgressLine.Workflow.KeepsMerged || pred == some ``_root_.ProgressLine.Workflow.KeepsMergedP ||
      pred == some ``_root_.ProgressLine.Workflow.KeepsMergedStep || pred == some ``_root_.ProgressLine.Workflow.KeepsMergedStepM ||
      pred == some ``_root_.ProgressLine.Workflow.OptKeepsMerged || pred == some ``_root_.ProgressLine.Workflow.OptKeepsMergedStep do
    throwError "km_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsMerged && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KeepsMerged.refl _ (by assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsMerged then
    evalTactic (← `(tactic| first | exact optKm_none | apply optKm_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsMergedStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kmStepM_done_var; assumption) | apply kmStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kmStepM_yield_var; assumption) | apply kmStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsMergedStep then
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
      if pred == some ``_root_.ProgressLine.Workflow.KeepsMerged then `(tactic| first | split | apply km_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsMergedP then `(tactic| first | split | apply kmP_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsMergedStep then `(tactic| first | split | apply kmStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsMergedP then `(tactic| first | apply kmP_bind | apply kmP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsMergedStep then `(tactic| apply kmStep_bind)
        else `(tactic| first | apply km_bind | apply km_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply km_forIn | apply km_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply km_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsMergedP then `(tactic| apply kmP_run) else `(tactic| apply km_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsMergedStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kmStep_yield)
          | _ => `(tactic| apply kmStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsMergedP then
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
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.KeepsMerged c'.componentsRev.head!.toString)
          `(tactic| (show KeepsMergedP _ _; apply $lemma))
        | none => throwError "km_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KeepsMerged.mk ?_ rfl
          | refine KeepsMerged.put ?_ rfl ?_
          | exact KeepsMerged.mk (KeepsMerged.refl _ (by assumption)) rfl
          | refine KeepsMerged.put (KeepsMerged.refl _ (by assumption)) rfl ?_)
      else do
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.KeepsMerged c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "km_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy that write no place, pass or state -/

theorem KeepsMerged.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsMerged a x) :
    KeepsMerged a (mootAgentTask x task by_) := by sorry

theorem KeepsMerged.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsMerged a x) :
    KeepsMerged a (tellInputHead x input source verdict head) := by sorry

theorem KeepsMerged.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsMerged a x) :
    KeepsMerged a (queueAttestationRead x s' t) := by sorry

theorem KeepsMerged.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) :
    KeepsMerged a (waitAttestation x ti) := by sorry

theorem KeepsMerged.joinCarried {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (joinCarried x) := by sorry

theorem KeepsMerged.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsMerged a x) :
    KeepsMerged a (endOverRuns x starting) := by sorry

theorem KeepsMerged.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsMerged a x) : KeepsMerged a (tellPullRequestAtAnotherHead x t c pr) := by sorry

theorem KeepsMerged.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KeepsMerged a x) :
    KeepsMerged a (tellStuckMergeState x t row r) := by sorry

theorem KeepsMerged.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsMerged a x) : KeepsMerged a (tellLateReview x ti entry c row) := by sorry

theorem KeepsMerged.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsMerged a x) :
    KeepsMerged a (mergerCompleted x r entry) := by sorry

/-! ### A start: its holds and its merge write the started task's state, which `Low` allows -/

theorem StartOK.at_index {a x : Stepping} {t : Task} (h : KeepsMerged a x) (ht : StartOK a t) :
    TaskOK a.s (taskIndex x.s.tasks t.id).1 t ∧ Low a.s (taskIndex x.s.tasks t.id).1 := by sorry

theorem KeepsMerged.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsMerged a x) (ht : TaskOK a.s ti t) (hl : Low a.s ti) : KeepsMerged a (holdRetro x ti t hold n) := by sorry

theorem KeepsMerged.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsMerged a x) (ht : TaskOK a.s ti t) (hl : Low a.s ti) : KeepsMerged a (awaitChildren x ti t mb c n) := by sorry

theorem KeepsMerged.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsMerged a x) (ht : StartOK a t) : KeepsMergedP a (holdsStart x t mb c n) := by sorry

theorem KeepsMerged.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsMerged a x) (ht : StartOK a t) : KeepsMerged a (takeMerge x t step claim n) := by sorry

theorem KeepsMerged.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsMerged a x) (ht : StartOK a t) : KeepsMerged a (waitAgent x t step start since) := by sorry

theorem KeepsMerged.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsMerged a x)
    (ht : StartOK a t) : KeepsMerged a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by sorry

theorem KeepsMerged.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsMerged a x) (ht : StartOK a t) : KeepsMerged a (enter x t movedBack carried reason ended) := by sorry

/-- The end of a merge run (rule 2's merge into another issue's branch) moots its owed task, emits its end and drops the
run: it writes no task. -/
theorem KeepsMerged.endMergeRun {a x : Stepping} {r : OpenRun} (h : KeepsMerged a x) :
    KeepsMerged a (endMergeRun x r) := by sorry

/-- Rule 2 at a task's merge (LEGION 2026-12-18 23:44Z): the open merge run ended, its merger told, or the merger's
start entered on a task that runs; the start needs what any start does (`StartOK`). -/
theorem KeepsMerged.atMergePull {a x : Stepping} {t : Task} {pr : PullRequest} (h : KeepsMerged a x)
    (ht : t.state = TaskRunning → StartOK a t) : KeepsMerged a (atMergePull x t pr) := by sorry

theorem km_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsMerged a init) (hf : ∀ y t, KeepsMerged a y → KeepsMerged a (f y t)) :
    KeepsMerged a (l.foldl f init) := by sorry

/-! ### The settle's finish: it makes a passed task done, which keeps what `Back` reads -/

theorem KeepsMerged.finishPass {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (finishPass x) := by sorry

theorem KeepsMerged.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsMerged a x → KeepsMerged a (finishRounds n x)
  := by sorry

theorem KeepsMerged.finishAttested {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (finishAttested x) := by sorry

theorem KeepsMerged.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) :
    KeepsMergedP a (mergeAttested x ti) := by sorry

/-! ### The pass recorded and the merge's gate keep what `TaskOK` reads -/

theorem MergedNeverBack.passRecorded_core (st : Stepping) (ti : Nat) :
    core (SettleFrame.passRecorded st ti).1 = core (st.s.tasks.getD ti default) := by sorry

/-- The pass recorded keeps the ancestry fact only at the passed head it was about (ProgressProof's
control_flag_outlives_head): where it writes a new passed head, the fact falls. -/
theorem MergedNeverBack.passRecorded_flag (st : Stepping) (ti : Nat) :
    (SettleFrame.passRecorded st ti).1.passedHeadOnMain = true →
      (st.s.tasks.getD ti default).passedHeadOnMain = true ∧
        (SettleFrame.passRecorded st ti).1.passedHead = (st.s.tasks.getD ti default).passedHead := by sorry

theorem MergedNeverBack.passRecorded_kept (st : Stepping) (ti : Nat) :
    (SettleFrame.passRecorded st ti).1.pass = (st.s.tasks.getD ti default).pass ∧
      (SettleFrame.passRecorded st ti).1.pullState = (st.s.tasks.getD ti default).pullState ∧
      (SettleFrame.passRecorded st ti).1.pullMergedIntoIssueBase =
        (st.s.tasks.getD ti default).pullMergedIntoIssueBase := by sorry

/-- `passAttested`'s second part: it writes only its task, which keeps what `TaskOK` reads, and calls the merge's
gate and `waitAttestation`. -/
theorem KeepsMerged.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsMerged a x)
    (ht : TaskOK a.s j t) : KeepsMerged a (SettleFrame.passGate x j ls t ch).2 := by sorry

theorem KeepsMerged.passAttested {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) (hl : Low a.s ti) :
    KeepsMergedP a (passAttested x ti) := by sorry

/-- A move on of task `ti`, which stands at a step of its line and which the reference does not hold merged and
passed: it moves one place on, or past its line, passed or done. -/
theorem KeepsMerged.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsMerged a x) (hti : ti < x.s.tasks.length) (hl : Low a.s ti)
    (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hN : (x.s.tasks.getD ti default).line.length < 2 ^ 62) : KeepsMerged a (moveOn x ti c n w) := by sorry

/-- What a release reads of a task held for its children at a step of its line: it stands in the list, the reference
does not hold it merged and passed, and running it keeps what `TaskOK` reads. -/
theorem MergedNeverBack.release_facts {a y : Stepping} (hy : KeepsMerged a y) {ti : Nat}
    (hc : ¬(!(stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).snd ||
        (y.s.tasks.getD ti default).state != TaskHeldForChildren) = true) :
    Low a.s ti ∧ TaskOK a.s ti { y.s.tasks.getD ti default with state := TaskRunning } ∧
      StartOK a { y.s.tasks.getD ti default with state := TaskRunning } := by sorry

/-- The release of each task held for its children at its retro: held again, or running and started. -/
theorem KeepsMerged.releaseHeldRetro {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (releaseHeldRetro x) := by sorry

/-! ### The returns: each writes a task not on main -/

theorem MergedNeverBack.not_onMain_of_revocable {X : Task} (h : revocable X = true) :
    onMain X = false := by sorry

theorem KeepsMerged.putReturned {a p : Stepping} {id : String} (h : KeepsMerged a p)
    (hm : onMain (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) = false) :
    KeepsMerged a { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } ∧
      StartOK a (returnedInput p.s id) := by sorry

/-- One failed input's return: an input not revocable stays; a revocable one is not on main. -/
theorem KeepsMerged.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KeepsMerged a p) : KeepsMerged a (returnInputStep p t row carried id) := by sorry

/-- The settle's return of a task not on main. -/
theorem KeepsMerged.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsMerged a p)
    (hm : onMain (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) = false) :
    KeepsMerged a (returnMoved p id why) := by sorry

/-- A rejoin of a task not on main. -/
theorem KeepsMerged.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsMerged a x)
    (hm : onMain (x.s.tasks.getD ti default) = false) : KeepsMerged a (rejoinAttester x ti) := by sorry

/-- A task of the list, read back at its own id's index. -/
theorem MergedNeverBack.getD_index_of_mem {l : List Task} (hN : (l.map (·.id)).Nodup) {t : Task} (ht : t ∈ l) :
    l.getD (taskIndex l t.id).1 default = t := by sorry

/-- A task of the stepping `x`, read by its id in a stepping `p` the walk reached from `x`: off main in `p` where it is
off main in `x`, since its own pull request's merge is kept and the ancestry fact only falls. -/
theorem MergedNeverBack.onMain_at {x p : Stepping} (hp : KeepsMerged x p) {t : Task} (ht : t ∈ x.s.tasks)
    (hm : onMain t = false) : onMain (p.s.tasks.getD (taskIndex p.s.tasks t.id).1 default) = false := by sorry

/-- The settle's last pass returns or rejoins only tasks not on main. The loop reads each task as `x` holds it, so a
pass keeps both `a` and `x` as references (`km_forIn2`): a task off main in `x` is off main where the pass writes it. -/
theorem KeepsMerged.returnLacking {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (returnLacking x) := by sorry

/-- The return of attested work, through its trace: the attester waits, each revocable failed input returns. -/
theorem KeepsMerged.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsMerged a x) :
    KeepsMergedP a (returnAttested x ti c) := by sorry

/-- A return of the reporting task `ti`, not on main. -/
theorem KeepsMerged.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsMerged a x) (hti : ti < x.s.tasks.length)
    (hm : onMain (x.s.tasks.getD ti default) = false) :
    KeepsMerged a (returnWork x ti rt c reason n w) := by sorry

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
          (MergedNeverBack.joinedOf ((MergedNeverBack.keepEvidence st kept).s.tasks.getD ti default) r) } := by sorry

theorem MergedNeverBack.keepEvidence_tasks (st : Stepping) (kept : List Attestation) :
    (MergedNeverBack.keepEvidence st kept).s.tasks = st.s.tasks := by sorry

theorem MergedNeverBack.joinedOf_kept (u : Task) (r : Report) :
    shape (MergedNeverBack.joinedOf u r) = shape u ∧ (MergedNeverBack.joinedOf u r).pullState = u.pullState ∧
      (MergedNeverBack.joinedOf u r).pullMergedIntoIssueBase = u.pullMergedIntoIssueBase ∧
      (MergedNeverBack.joinedOf u r).pass = u.pass ∧ (MergedNeverBack.joinedOf u r).«at» = u.«at» ∧
      (MergedNeverBack.joinedOf u r).state = u.state := by sorry

theorem KeepsMerged.keepAttestations {a x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : KeepsMerged a x) : KeepsMerged a (keepAttestations x ti r kept) := by sorry

theorem KeepsMerged.approveAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsMerged a x) :
    KeepsMergedP a (approveAttestation x t row) := by sorry

theorem KeepsMerged.rejectedAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsMerged a x) :
    KeepsMergedP a (rejectedAttestation x t row) := by sorry

/-! ### A reviewer's round: a rejection that returns names a task not on main -/

theorem KeepsMerged.of_tasks {a x y : Stepping} (h : KeepsMerged a x) (ht : y.s.tasks = x.s.tasks) : KeepsMerged a y := by sorry

theorem KeepsMerged.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KeepsMerged a x) :
    KeepsMerged a (tellRejection x t row other) := by sorry

/-- The round of a review round that answers nothing (LEGION 2026-12-17 23:07Z): an effect, no task written. -/
theorem KeepsMerged.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsMerged a x) :
    KeepsMerged a (openRound x ti w) := by sorry

/-- A round stuck other than on the merge state: a row's deferral dropped, or a notice; no task written. -/
theorem KeepsMerged.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KeepsMerged a x) :
    KeepsMerged a (stuckRound x t row before r) := by sorry

/-- A rejection that returns work names a task whose work is not on main (LEGION 2026-12-17 22:52Z and 2026-12-18
00:51Z, in the fixed `rejectedAttestation`). -/
theorem MergedNeverBack.rejected_unmerged (st : Stepping) (t : Task) (row : Row)
    (h : (rejectedAttestation st t row).1 = true) : onMain t = false := by sorry

/-- A reviewer's round of task `ti`, which stands at a step of its line and which the reference does not hold on main
and passed. -/
theorem KeepsMerged.settleRound {a x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsMerged a x) (hti : ti < x.s.tasks.length)
    (hl : Low a.s ti) (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hN : (x.s.tasks.getD ti default).line.length < 2 ^ 62) :
    KeepsMerged a (settleRound x ti row before at' c n w) := by sorry

/-! ### The settle of the attestations: the rerun of the done attesters, then a pass, again until a pass is quiet -/

/-- One step of the pass's loop (`SettleAttest.settleBody`, the copy's `settlePass`): it leaves the stepping, rejoins a
task that implements nothing (passed, idle or waiting; on main or not, LEGION 2026-12-18 20:16Z and Main's decision for
the stale-evidence case), enters the review of a task that runs again (`reenterReview`), or moves on a task that runs at
a step of its line. -/
theorem MergedNeverBack.body_cases (settled : State) (t : Task) (st : Stepping) :
    ∃ y, SettleAttest.settleBody settled t st = ForInStep.yield y ∧
      (y = st ∨ implements t = false ∧ y = rejoinAttester st (taskIndex st.s.tasks t.id).1 ∨
        t.state = TaskRunning ∧ y = reenterReview st (taskIndex st.s.tasks t.id).1 ∨
        t.state = TaskRunning ∧ (stepAt t t.«at»).2 = true ∧
          ∃ c e w, y = moveOn st (taskIndex st.s.tasks t.id).1 c e w) := by sorry

/-- The pass's loop leaves a task that runs and waits for its join: none of its clauses reads it. -/
theorem MergedNeverBack.body_joinWait (settled : State) (t : Task) (st : Stepping) (hr : t.state = TaskRunning)
    (hw : t.wait = WaitJoin) : SettleAttest.settleBody settled t st = ForInStep.yield st := by sorry

/-- A review entered again keeps every task but its own as it was. -/
theorem MergedNeverBack.reenter_frame (x : Stepping) (ti : Nat) (hj : ti < x.s.tasks.length)
    (hN : (x.s.tasks.map (·.id)).Nodup) : SettleFrame.Frame ti x (reenterReview x ti) := by sorry

/-- A review entered again, of a task the reference does not hold on main and passed (`Low`): its wait cleared and its
step entered, which keeps its place, pass and merge (`KeepsMerged.enter`). -/
theorem KeepsMerged.reenterReview {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) (hl : Low a.s ti) :
    KeepsMerged a (reenterReview x ti) := by sorry

/-! ### The reference of a settle that rejoins a task on main -/

/-- `r` is `a`'s tasks but for some tasks that implement nothing, rejoined (LEGION 2026-12-18 20:16Z): the reference a
settle's walk keeps each task on main to, once the settle rejoined it. -/
def MergedNeverBack.RejoinRef (a r : List Task) : Prop :=
  r.length = a.length ∧ ∀ i, r.getD i default = a.getD i default ∨
    implements (a.getD i default) = false ∧ r.getD i default = SettleAttest.Rejoined (a.getD i default)

theorem MergedNeverBack.RejoinRef.refl (a : List Task) : MergedNeverBack.RejoinRef a a := by sorry

/-- The stepping `a` with the tasks `r`. -/
def MergedNeverBack.withTasks (a : Stepping) (r : List Task) : Stepping := { a with s := { a.s with tasks := r } }

theorem MergedNeverBack.implements_of_line {u v : Task} (h : u.line = v.line) : implements u = implements v := by sorry

theorem MergedNeverBack.firstAttesting_of_line {u v : Task} (h : u.line = v.line) :
    firstAttesting u = firstAttesting v := by sorry

/-- A task on main now, rejoined, in the reference and now: it keeps what `TaskOK` reads, its count raised in both. -/
theorem MergedNeverBack.taskOK_rejoined {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) (hm : onMain T = true)
    (hi : i < a.tasks.length) :
    TaskOK { a with tasks := a.tasks.set i (SettleAttest.Rejoined (a.tasks.getD i default)) } i
      (SettleAttest.Rejoined T) := by sorry

/-- A reference with the same tasks. -/
theorem KeepsMerged.ref {a a' b : Stepping} (h : KeepsMerged a b) (ht : a'.s.tasks = a.s.tasks) :
    KeepsMerged a' b := by sorry

theorem MergedNeverBack.RejoinRef.ids {a r : List Task} (h : MergedNeverBack.RejoinRef a r) :
    r.map (·.id) = a.map (·.id) := by sorry

theorem MergedNeverBack.taskOK_set_ne {a : State} {r : List Task} {i k : Nat} {T U : Task} (hik : i ≠ k)
    (h : TaskOK { a with tasks := r } i T) : TaskOK { a with tasks := r.set k U } i T := by sorry

/-- A rejoin of a task on main at index `k`, the reference holding it as it was (`r_k = a_k`) and the reference's task
implementing nothing, its first attesting place on its line: the reference rejoins it too, and the walk reaches the
rejoin's output from it, its count raised in both (`taskOK_rejoined`). -/
theorem MergedNeverBack.rejoin_onMain {a y : Stepping} {r : List Task} {k : Nat}
    (hR : MergedNeverBack.RejoinRef a.s.tasks r) (hy : KeepsMerged (MergedNeverBack.withTasks a r) y)
    (hti : k < y.s.tasks.length) (hra : r.getD k default = a.s.tasks.getD k default)
    (himpA : implements (a.s.tasks.getD k default) = false) (hm : onMain (y.s.tasks.getD k default) = true)
    (hi : implements (y.s.tasks.getD k default) = false)
    (hok' : (stepAt (y.s.tasks.getD k default) (firstAttesting (y.s.tasks.getD k default))).2 = true) :
    MergedNeverBack.RejoinRef a.s.tasks (r.set k (SettleAttest.Rejoined (r.getD k default))) ∧
      KeepsMerged (MergedNeverBack.withTasks a (r.set k (SettleAttest.Rejoined (r.getD k default))))
        (rejoinAttester y k) ∧
      (rejoinAttester y k).s.tasks = y.s.tasks.set k (SettleAttest.Rejoined (y.s.tasks.getD k default)) := by sorry

/-- After a rejoin on main at `k`, a task the reference rejoined runs and waits for its join: at `k` the rejoin's
output, elsewhere as before it. -/
theorem MergedNeverBack.joinWait_set {a : Stepping} {r : List Task} {y y' : Stepping} {k : Nat}
    (hti : k < y.s.tasks.length)
    (htasks : y'.s.tasks = y.s.tasks.set k (SettleAttest.Rejoined (y.s.tasks.getD k default)))
    (hJ : ∀ i, r.getD i default ≠ a.s.tasks.getD i default →
      (y.s.tasks.getD i default).state = TaskRunning ∧ (y.s.tasks.getD i default).wait = WaitJoin) :
    ∀ i, (r.set k (SettleAttest.Rejoined (r.getD k default))).getD i default ≠ a.s.tasks.getD i default →
      (y'.s.tasks.getD i default).state = TaskRunning ∧ (y'.s.tasks.getD i default).wait = WaitJoin := by sorry

/-- A fold, by its prefixes. -/
theorem MergedNeverBack.foldl_prefix {α β : Type} (l : List α) (init : β) (f : β → α → β)
    (P : List α → β → Prop) (h0 : P [] init)
    (hs : ∀ done t rest y, l = done ++ t :: rest → P done y → P (done ++ [t]) (f y t)) :
    P l (l.foldl f init) := by sorry

/-- What the walk holds through the settle's passes: a reference `r`, `a`'s tasks with some that implement nothing
rejoined (`RejoinRef`), from which the walk reaches `x`; each task so rejoined still runs and waits for its join in
`x`, so no later clause of the settle reads it (`body_joinWait`; `rerunsDone` reads only a done task). -/
def MergedNeverBack.SettleInv (a x : Stepping) : Prop :=
  ∃ r, MergedNeverBack.RejoinRef a.s.tasks r ∧ KeepsMerged (MergedNeverBack.withTasks a r) x ∧
    ∀ i, r.getD i default ≠ a.s.tasks.getD i default →
      (x.s.tasks.getD i default).state = TaskRunning ∧ (x.s.tasks.getD i default).wait = WaitJoin

/-- A write of another task keeps a task that runs and waits for its join. -/
theorem MergedNeverBack.joinWait_frame {x y : Stepping} {k i : Nat} (hfr : SettleFrame.Frame k x y) (hik : i ≠ k)
    (h : (x.s.tasks.getD i default).state = TaskRunning ∧ (x.s.tasks.getD i default).wait = WaitJoin) :
    (y.s.tasks.getD i default).state = TaskRunning ∧ (y.s.tasks.getD i default).wait = WaitJoin := by sorry

/-- **The rerun of the done attesters** keeps the walk: each task it takes is done and implements nothing (`rerunsDone`),
so not one the reference already rejoined (those run); one off main is a return (`KeepsMerged.rejoinAttester`), and
one on main is rejoined in the reference too (`rejoin_onMain`; LEGION 2026-12-18 20:55Z: a done attester on main is
rerun). -/
theorem MergedNeverBack.SettleInv.rerun {a x : Stepping} (hI : MergedNeverBack.SettleInv a x) :
    MergedNeverBack.SettleInv a (rerunDone x) := by sorry

/-- **A pass of the settle** (`settlePass`: the finish, then the loop) keeps the walk. The finish makes a passed task
done (`KeepsMerged.finishAttested`) and keeps a task that runs. At each task of the loop: one the reference rejoined in
an earlier pass or by the rerun runs and waits for its join, so the loop leaves it (`body_joinWait`); otherwise a rejoin
of a task off main is a return, a rejoin of one on main is rejoined in the reference too, and a review entered again and
a move read a task that runs, so not one the reference holds on main and passed (`Low`). -/
theorem MergedNeverBack.SettleInv.pass {a x : Stepping} (hL : ∀ u ∈ a.s.tasks, u.line.length < 2 ^ 62)
    (hI : MergedNeverBack.SettleInv a x) : MergedNeverBack.SettleInv a (settlePass x) := by sorry

/-- The settle's rounds keep the walk: each round is the rerun, then a pass (`settlePassDone`). -/
theorem MergedNeverBack.SettleInv.rounds {a : Stepping} (hL : ∀ u ∈ a.s.tasks, u.line.length < 2 ^ 62) :
    ∀ (n : Nat) (x : Stepping), MergedNeverBack.SettleInv a x → MergedNeverBack.SettleInv a (settleRounds n x)
  := by sorry

/-- **The settle of the attestations**, from a stepping the walk reached, the reference's lines shorter than `2 ^ 62`
steps: the walk reaches its output from the reference with each task on main that the settle rejoined rejoined
(`RejoinRef`; LEGION 2026-12-18 20:16Z), each other task as it was. The settle is the rerun of the done attesters and a
pass, again until a pass is quiet (`settleRounds`, `settlePassDone`); a task on main the settle rejoins runs and waits
for its join after it, which no later clause reads, so it is rejoined once (`SettleInv`). -/
theorem KeepsMerged.settleAttestations {a x : Stepping} (h : KeepsMerged a x)
    (hL : ∀ u ∈ a.s.tasks, u.line.length < 2 ^ 62) :
    ∃ r, MergedNeverBack.RejoinRef a.s.tasks r ∧
      KeepsMerged (MergedNeverBack.withTasks a r) (settleAttestations x) := by sorry

end Workflow

end ProgressLine
