import Cores.ProgressLine.Workflow.ProgressPassedNoMerge
import Cores.ProgressLine.Workflow.ProgressJoinedHead
import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep5
import Cores.ProgressLine.Workflow.ProgressReportFrame
import Cores.ProgressLine.Workflow.StaleEvidenceOnce
import Cores.ProgressLine.Workflow.OwnHeadRead
import Cores.ProgressLine.Workflow.OutOfWorkflowFrame

namespace ProgressLine
open _root_.Workflow

/-!
# The core keeps `JoinedHeadKept` (INFRA-6532)

The walk is `ProgressPassedNoMerge.lean`'s (itself `DoneOnlyWalk.lean`'s), for the joined head of a task the field reads
(`Progress.JoinedHead.Reads`: on a plan that attests, a task that implements nothing whose step places end at an
acceptance). `KeepsJH a b`: `b` keeps `a`'s task count, each task's shape (`DoneOnly.shape`), and each task as `TaskJH`
says: where the field reads it, its joined head is empty just where `a`'s is, and where `a`'s is empty it stands as
`Unjoined` says (waiting for its join, unstarted, or ended); and every run of `b` is `a`'s or of a task whose joined head
`a` holds (`HasHead`). A task moves out of `Unjoined`, or gains a run, only where its joined head is known (`HasHead`):
the report's own task (`hasHead_report`, from rules 9a and 14c since the C8 drop, ProgressProof 2026-12-20), a task the
settle moves (it waits for its attestation), a task released from its agent's wait or its children's hold. The joined
head a report writes is its commit, not empty (`ReadsCommit`), and only of the report's own task.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly

namespace JHWalk

open Progress.JoinedHead

/-- The task at `j` of `a` has a joined head where the field reads it. -/
def HasHead (a : State) (j : Nat) : Prop :=
  Reads a.attests (a.tasks.getD j default) → (a.tasks.getD j default).joinedHead ≠ ""

/-- A task the field lets stand with no joined head in `a` (`JGt`): running and waiting for its join, or for its
attestation at or past its first attesting place where it attests an input, unstarted, or ended. The attested inputs
read `a`'s plan and the tasks' shapes alone (`DoneOnly.attestedInputs_shape`), which every stepping of the walk keeps. -/
def Unjoined (a : State) (T : Task) : Prop :=
  (T.wait = WaitJoin ∧ T.state = TaskRunning) ∨
    (T.wait = WaitAttestation ∧ T.state = TaskRunning ∧ firstAttesting T ≤ T.«at» ∧ attestedInputs a T T.«at» ≠ []) ∨
    Progress.Unstarted T ∨ T.state = TaskDone ∨ T.state = TaskVerifying

/-- What `a`'s task at `i` gives the walk where the field reads it: with no joined head, no joined inputs (`InputsJ`),
and a need (the plan contract). -/
def RefJH (u : Task) : Prop := (u.joinedHead = "" → u.joinedInputs = []) ∧ u.needs ≠ []

/-- `T`, written at index `i` of a stepping from `a`: `a`'s task there in shape; where the field reads it, out of
`Unjoined` only where `a`'s task had a joined head (`HasHead`), with no joined head exactly where `a`'s task had none,
then with its joined inputs; and `a`'s task there as `RefJH` says. It reads no run since the C8 drop (ProgressProof
2026-12-20): the invariant has no run clause, so the walk carries none. -/
def TaskJH (a : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (a.tasks.getD i default) ∧
    (Reads a.attests (a.tasks.getD i default) →
      (¬ Unjoined a T → (a.tasks.getD i default).joinedHead ≠ "") ∧
        ((a.tasks.getD i default).joinedHead = "" ↔ T.joinedHead = "") ∧
        ((a.tasks.getD i default).joinedHead = "" → T.joinedInputs = (a.tasks.getD i default).joinedInputs) ∧
          RefJH (a.tasks.getD i default))

theorem reads_shape {b : Bool} {u v : Task} (h : shape u = shape v) : Reads b u ↔ Reads b v := by sorry

/-- The head `a`'s task at `i` had, read off a written task out of `Unjoined`. -/
theorem TaskJH.hasHead {a : State} {i : Nat} {t : Task} (hT : TaskJH a i t) (hnu : ¬ Unjoined a t) : HasHead a i := by sorry

/-- A write that keeps the joined head and inputs, out of `Unjoined` only where `a`'s task had a joined head. These
lemmas take every equality explicitly (no `by rfl` default): an application with an auto-parameter left gets no
expected type, so a written task would be read off its first `rfl`. -/
theorem TaskJH.keep {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead)
    (hF : Reads a.attests (a.tasks.getD i default) → ¬ Unjoined a T → (a.tasks.getD i default).joinedHead ≠ "")
    (hji : T.joinedInputs = t.joinedInputs) : TaskJH a i T := by sorry

/-- A running task is not done. -/
theorem isDone_running {T : Task} (h : T.state = TaskRunning) : isDone T = false := by sorry

/-- The first attesting place reads the line alone. -/
theorem firstAttesting_line {u v : Task} (h : u.line = v.line) : firstAttesting u = firstAttesting v := by sorry

/-- A write of a non-empty joined head over a task whose index had a joined head in `a` (the engine's move on, at
an approval's head). -/
theorem TaskJH.newHeadH {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hH : HasHead a i) (hj : T.joinedHead ≠ "") : TaskJH a i T := by sorry

theorem TaskJH.congr {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hw : T.wait = t.wait) (hst : T.state = t.state) (hat : T.«at» = t.«at»)
    (hji : T.joinedInputs = t.joinedInputs) :
    TaskJH a i T := by sorry

/-- A write that keeps a done or verifying task ended. -/
theorem TaskJH.ended {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hst : T.state = TaskDone ∨ T.state = TaskVerifying)
    (hji : T.joinedInputs = t.joinedInputs) : TaskJH a i T := by sorry

theorem TaskJH.joinWait {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hw : T.wait = WaitJoin) (hst : T.state = TaskRunning)
    (hji : T.joinedInputs = t.joinedInputs) : TaskJH a i T := by sorry

/-- A write that makes a task wait for its attestation, at or past its first attesting place, attesting an input there. -/
theorem TaskJH.attestWait {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hw : T.wait = WaitAttestation) (hst : T.state = TaskRunning)
    (hf : firstAttesting T ≤ T.«at» ∧ attestedInputs a T T.«at» ≠ [])
    (hji : T.joinedInputs = t.joinedInputs) : TaskJH a i T := by sorry

/-- A write that keeps the joined head and inputs of a task whose index had a joined head in `a`. -/
theorem TaskJH.headed {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hH : HasHead a i) : TaskJH a i T := by sorry

/-- A write of a task that stood out of `Unjoined`, keeping its joined head. -/
theorem TaskJH.stood {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hnu : ¬ Unjoined a t) : TaskJH a i T := by sorry

/-- A write of a task the field does not read. -/
theorem TaskJH.unread {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hn : ¬ Reads a.attests (a.tasks.getD i default)) : TaskJH a i T := by sorry

/-- `firstAttesting`'s loop from place `k + 1` stops at or before any step from `k` on that attests. -/
theorem firstAttesting_loop_le (t : Task) : ∀ (l : List LineStep) (k : Nat),
    (∀ i < l.length, l.getD i default = t.line.getD (k + i) default) → k + l.length ≤ t.line.length →
    ∀ j, k ≤ j → j < k + l.length → (t.line.getD j default).attests = true →
    ∃ m, m ≤ j ∧ (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) Progress.Heads.firstStep).fst =
      some (Int64.ofNat (m + 1)) := by sorry

/-- The first attesting place is at or before the place of any step that attests. -/
theorem firstAttesting_le (t : Task) {j : Nat} (hj : j < t.line.length) (ha : (t.line.getD j default).attests = true)
    (hN : t.line.length < 2 ^ 62) : firstAttesting t ≤ Int64.ofNat (j + 1) := by sorry

/-- The first attesting place is at or before any place of the line whose step attests. -/
theorem firstAttesting_le_place {t : Task} {p : Int64} (hok : (stepAt t p).2 = true)
    (ha : (stepAt t p).1.attests = true) (hN : t.line.length < 2 ^ 62) : firstAttesting t ≤ p := by sorry

/-- A place at which a step attests an input stands on the line, and its step attests. -/
theorem attested_ok {s : State} {t : Task} {p : Int64} (h : attestedInputs s t p ≠ []) :
    (stepAt t p).2 = true ∧ (stepAt t p).1.attests = true := by sorry

/-- An attesting step's place, where it attests an input, is at or past the task's first attesting place. -/
theorem firstAttesting_le_attested {s : State} {t : Task} {p : Int64} (h : attestedInputs s t p ≠ [])
    (hN : t.line.length < 2 ^ 62) : firstAttesting t ≤ p := by sorry

end JHWalk

open JHWalk
open Progress.JoinedHead (Reads)


/-- The runs `R` of a stepping from `a`: each is a run of `a` in its task and place, or of a task whose joined head `a`
holds (`HasHead`). -/
def RunsJH (a : Stepping) (R : List Run) : Prop :=
  ∀ r ∈ R, (∃ r0 ∈ a.s.runs, r0.task = r.task ∧ r0.place = r.place) ∨
    ∀ j < a.s.tasks.length, (a.s.tasks.getD j default).id = r.task → HasHead a.s j

/-- Runs written with their tasks and places kept. -/
theorem RunsJH.map {a : Stepping} {R : List Run} (h : RunsJH a R) {f : Run → Run}
    (hf : ∀ r, (f r).task = r.task) (hp : ∀ r, (f r).place = r.place) : RunsJH a (R.map f) := by sorry

/-- The task at an id whose index held a joined head in `a`: every index of that id. -/
theorem hasHead_of_id {a : State} (hN : (a.tasks.map (·.id)).Nodup) {id : String}
    (hH : HasHead a (taskIndex a.tasks id).1) :
    ∀ j < a.tasks.length, (a.tasks.getD j default).id = id → HasHead a j := by sorry

/-- `b` keeps `a`'s task count and shapes, holds each task as `TaskJH` says, and its runs as `RunsJH` says. -/
def KeepsJH (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.length = a.s.tasks.length ∧
    (∀ i, TaskJH a.s i (b.s.tasks.getD i default)) ∧ RunsJH a b.s.runs

/-- A task the stepping from `a` enters: `a`'s task of its id in shape, and as `TaskJH` says. -/
abbrev EnterJH (a : Stepping) (t : Task) : Prop := TaskJH a.s (taskIndex a.s.tasks t.id).1 t

/-- The task of `t`'s id has a joined head in `a` where the field reads it. -/
abbrev EnterHead (a : Stepping) (t : Task) : Prop := HasHead a.s (taskIndex a.s.tasks t.id).1

def StartsJH (a : Stepping) : Prop :=
  ∀ i, Progress.JoinedHead.JGt a.s (a.s.tasks.getD i default) ∧
    (Reads a.s.attests (a.s.tasks.getD i default) → RefJH (a.s.tasks.getD i default))

theorem TaskJH.refl {a : State} {i : Nat}
    (h : Progress.JoinedHead.JGt a (a.tasks.getD i default))
    (hR : Reads a.attests (a.tasks.getD i default) → RefJH (a.tasks.getD i default)) :
    TaskJH a i (a.tasks.getD i default) := by sorry

theorem KeepsJH.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) (hS : StartsJH a) : KeepsJH a a := by sorry

theorem KeepsJH.task {a b : Stepping} (h : KeepsJH a b) (i : Nat) : TaskJH a.s i (b.s.tasks.getD i default) := by sorry

theorem KeepsJH.runs {a b : Stepping} (h : KeepsJH a b) : RunsJH a b.s.runs := by sorry

theorem KeepsJH.shapes {a b : Stepping} (h : KeepsJH a b) : b.s.tasks.map shape = a.s.tasks.map shape := by sorry

theorem KeepsJH.ids {a b : Stepping} (h : KeepsJH a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by sorry

theorem KeepsJH.index {a b : Stepping} (h : KeepsJH a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id := by sorry

theorem KeepsJH.nodup {a b : Stepping} (h : KeepsJH a b) : (b.s.tasks.map (·.id)).Nodup := by sorry

/-- The head the reference held at the index a stepping the walk reaches finds for a task the reference entered. -/
theorem EnterHead.of_eq {a y : Stepping} {t : Task} {j : Nat} {b : Bool} (hy : KeepsJH a y) (hH : EnterHead a t)
    (he : taskIndex y.s.tasks t.id = (j, b)) : HasHead a.s j := by sorry

/-- A record update that keeps the tasks and the runs. -/
theorem KeepsJH.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsJH a x)
    (ht : S.tasks = x.s.tasks) (hr : S.runs = x.s.runs) : KeepsJH a { s := S, effects := E, «at» := t } := by sorry

/-- A record update that writes one task `TaskJH` holds of, and keeps the runs. -/
theorem KeepsJH.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsJH a x) (ht : S.tasks = putTask x.s.tasks i T) (hr : S.runs = x.s.runs) (hT : TaskJH a.s i T) :
    KeepsJH a { s := S, effects := E, «at» := t } := by sorry

/-- A record update that adds a run of a task whose joined head `a` holds, and keeps the tasks. -/
theorem KeepsJH.putRun {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {run : Run}
    (h : KeepsJH a x) (ht : S.tasks = x.s.tasks) (hr : S.runs = putRun x.s.runs run)
    (hH : ∀ j < a.s.tasks.length, (a.s.tasks.getD j default).id = run.task → HasHead a.s j) :
    KeepsJH a { s := S, effects := E, «at» := t } := by sorry

/-- A task freshly read by its id from a stepping from `a` is entered as `EnterJH` reads it. -/
theorem KeepsJH.fresh_id {a x : Stepping} (h : KeepsJH a x) (id : String) :
    EnterJH a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by sorry

/-- The head the reference held at an id, read off a task freshly read by that id. -/
theorem EnterHead.fresh_id {a x : Stepping} (h : KeepsJH a x) {id : String}
    (hH : HasHead a.s (taskIndex a.s.tasks id).1) : EnterHead a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by sorry

/-- The head the reference held at an index, read off a task freshly read at that index. -/
theorem EnterHead.fresh_at {a x : Stepping} (h : KeepsJH a x) {ti : Nat} (hti : ti < x.s.tasks.length)
    (hH : HasHead a.s ti) : EnterHead a (x.s.tasks.getD ti default) := by sorry

/-- A task freshly read at an index of a stepping from `a` is entered as `EnterJH` reads it. -/
theorem KeepsJH.fresh_at {a x : Stepping} (h : KeepsJH a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterJH a (x.s.tasks.getD ti default) := by sorry

/-- An entered task written with its joined head kept, where the reference held a joined head at its id. -/
theorem EnterJH.headed {a : Stepping} {t t' : Task} (ht : EnterJH a t) (hsh : shape t' = shape t)
    (hjh : t'.joinedHead = t.joinedHead) (hH : EnterHead a t) : EnterJH a t' := by sorry

theorem EnterJH.congr {a : Stepping} {t t' : Task} (ht : EnterJH a t) (hsh : shape t' = shape t)
    (hjh : t'.joinedHead = t.joinedHead) (hw : t'.wait = t.wait) (hst : t'.state = t.state) (hat : t'.«at» = t.«at»)
    (hji : t'.joinedInputs = t.joinedInputs) :
    EnterJH a t' := by sorry

/-- A task read from one stepping from `a` at the index another finds for an id is entered as `EnterJH` reads it. -/
theorem EnterJH.fresh {a y z : Stepping} (hy : KeepsJH a y) (hz : KeepsJH a z) (id : String) :
    EnterJH a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by sorry

/-- A task read from the reference at the index of an id is entered as `EnterJH` reads it. -/
theorem EnterJH.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hN : (s.tasks.map (·.id)).Nodup)
    (hS : StartsJH { s, effects := E, «at» := t }) (id : String) :
    EnterJH { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) := by sorry

/-! ### The joined head the core writes -/

theorem isStepPlace_zero (t : Task) : isStepPlace t 0 = false := by sorry

/-- The record of a pass keeps the joined head of a task that implements nothing whose step places end at an
acceptance: it records only at that acceptance, where the head is the joined head (`passHead`'s sign-off case); the
passed head it keeps or writes as that joined head. -/
theorem passRecorded_jh (st : Stepping) (ti : Nat) (hi : implements (st.s.tasks.getD ti default) = false)
    (hl : Progress.JoinedHead.LastAccept (st.s.tasks.getD ti default)) :
    (SettleFrame.passRecorded st ti).1.joinedHead = (st.s.tasks.getD ti default).joinedHead ∧
      (SettleFrame.passRecorded st ti).1.wait = (st.s.tasks.getD ti default).wait ∧
      (SettleFrame.passRecorded st ti).1.«at» = (st.s.tasks.getD ti default).«at» ∧
      (SettleFrame.passRecorded st ti).1.joinedInputs = (st.s.tasks.getD ti default).joinedInputs ∧
      ((SettleFrame.passRecorded st ti).1.passedHead = (st.s.tasks.getD ti default).passedHead ∨
        (SettleFrame.passRecorded st ti).1.passedHead = (st.s.tasks.getD ti default).joinedHead) := by sorry

/-- `joinedOf` writes the report's commit as the joined head, and keeps the task's place, state and wait. -/
theorem joinedOf_fields (u : Task) (r : Report) :
    (joinedOf u r).joinedHead = r.commit ∧ (joinedOf u r).wait = u.wait ∧ (joinedOf u r).state = u.state ∧
      (joinedOf u r).«at» = u.«at» := by sorry

/-- A task that has a last implementing place implements. -/
theorem implements_of_lastImplementation {t : Task} (h : lastImplementation t ≠ 0) : implements t = true := by sorry

/-- A task that implements is one the field does not read. -/
theorem not_reads_of_implements {b : Bool} {t : Task} (h : implements t = true) :
    ¬ Progress.JoinedHead.Reads b t := by sorry

/-! ### The functions that keep the tasks -/

theorem KeepsJH.emit {a x : Stepping} {f : Effect} (h : KeepsJH a x) : KeepsJH a (emit x f).2 := by sorry

theorem KeepsJH.spend {a x : Stepping} {r : Report} (h : KeepsJH a x) : KeepsJH a (spend x r) := by sorry

theorem KeepsJH.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsJH a x) : KeepsJH a (owe x k o) := by sorry

theorem KeepsJH.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsJH a x) :
    KeepsJH a (mootOwed x m by_) := by sorry

theorem KeepsJH.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsJH a x) :
    KeepsJH a (closeOwed x m outcome) := by sorry

theorem KeepsJH.tellEnded {a x : Stepping} {n : Notice} (h : KeepsJH a x) : KeepsJH a (tellEnded x n) := by sorry

theorem KeepsJH.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsJH a x) :
    KeepsJH a (forgetRunningAgent x task) := by sorry

theorem KeepsJH.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsJH a x) : KeepsJH a (rememberRunningAgent x t step claim) := by sorry

theorem KeepsJH.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsJH a x) :
    KeepsJH a (rememberHeldRetroAgent x task) := by sorry

theorem KeepsJH.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsJH a x) :
    KeepsJH a (removeAgentWait x i) := by sorry

theorem KeepsJH.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsJH a x) :
    KeepsJH a (mootAgentWait x i by_) := by sorry

theorem KeepsJH.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsJH a x) : KeepsJH a (setAgentWaitFailure x episode failed) := by sorry

theorem KeepsJH.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsJH a q) : KeepsJH a (markAgentWait q from_ id why) := by sorry

theorem KeepsJH.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsJH a x) : KeepsJH a { x with effects := oweFailedFrom x.effects «from» id why } := by sorry

/-! ### Through the copy's `do` blocks -/

def KeepsJHP (a : Stepping) (p : Bool × Stepping) : Prop := KeepsJH a p.2

def KeepsJHStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KeepsJH a y
  | .done y => KeepsJH a y

def KeepsJHStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsJH a z.1
  | .done z => KeepsJH a z.1

def OptKeepsJH (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeepsJHP a r

def OptKeepsJHStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeepsJH a z.1
  | .done z => OptKeepsJH a z.1

theorem kj_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsJH a x) (hy : KeepsJH a y) :
    KeepsJH a (if c then x else y) := by sorry

theorem kj_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsJH a m)
    (hk : ∀ y, KeepsJH a y → KeepsJH a (k y)) : KeepsJH a (m >>= k) := by sorry

theorem kjP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsJH a m)
    (hk : ∀ y, KeepsJH a y → KeepsJHP a (k y)) : KeepsJHP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem kj_pure {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (Pure.pure x : Id Stepping) := by sorry

theorem kj_run {a : Stepping} {x : Id Stepping} (h : KeepsJH a x) : KeepsJH a (Id.run x) := by sorry

theorem kjP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsJHP a x) : KeepsJHP a (Id.run x) := by sorry

theorem kjP_pure {a x : Stepping} {b : Bool} (h : KeepsJH a x) :
    KeepsJHP a (Pure.pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem kjP_mk {a x : Stepping} {b : Bool} (h : KeepsJH a x) : KeepsJHP a (b, x) := by sorry

theorem kjP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsJHP a x)
    (hy : KeepsJHP a y) : KeepsJHP a (if c then x else y) := by sorry

theorem kj_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsJH a init) (hf : ∀ x ∈ l, ∀ y, KeepsJH a y → KeepsJHStep a (f x y)) :
    KeepsJH a (forIn l init f) := by sorry

theorem kj_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsJH a init) (hf : ∀ x, ∀ y, KeepsJH a y → KeepsJHStep a (f x y)) :
    KeepsJH a (forIn [:n] init f) := by sorry

theorem kj_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsJH a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsJH a y.1 → KeepsJHStepM a (f x y)) :
    KeepsJH a (Id.run (forIn l init f)).1 := by sorry

theorem kj_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsJH a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsJH a y.1 → KeepsJH a (k y)) :
    KeepsJH a (m >>= k : Id Stepping) := by sorry

theorem kjStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsJH a x) :
    KeepsJHStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := by sorry

theorem kjStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsJH a x) :
    KeepsJHStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := by sorry

theorem kjStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsJH a y.1) :
    KeepsJHStepM a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem kjStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsJH a y.1) :
    KeepsJHStepM a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem kjStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsJH a m) (hk : ∀ y, KeepsJH a y → KeepsJHStep a (k y)) :
    KeepsJHStep a (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem kjStep_yield {a y : Stepping} (h : KeepsJH a y) :
    KeepsJHStep a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem kjStep_done {a y : Stepping} (h : KeepsJH a y) : KeepsJHStep a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem kjStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsJHStep a x)
    (hy : KeepsJHStep a y) : KeepsJHStep a (if c then x else y) := by sorry

theorem optKj_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsJH a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsJH a y.1 → OptKeepsJHStep a (f x y)) :
    OptKeepsJH a (Id.run (forIn l init f)).1 := by sorry

theorem kjP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsJH a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsJH a y.1 → KeepsJHP a (k y)) :
    KeepsJHP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optKjStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsJH a x) :
    OptKeepsJHStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optKjStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsJHStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optKjStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsJH a o) : OptKeepsJHStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optKj_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsJH a o)
    (hr : o = some r) : KeepsJHP a (Pure.pure r : Id (Bool × Stepping)) := by sorry

theorem optKj_none {a : Stepping} : OptKeepsJH a none := by sorry

/-! ### A list of tasks the walk reaches, where a write's stepping is not named -/

namespace JHWalk

/-- `L` keeps `a`'s task count, and each task of it is as `TaskJH` says. -/
def ListJH (a : Stepping) (L : List Task) : Prop :=
  L.length = a.s.tasks.length ∧ ∀ j, TaskJH a.s j (L.getD j default)

end JHWalk

theorem ListJH.task {a : Stepping} {L : List Task} (h : ListJH a L) (j : Nat) : TaskJH a.s j (L.getD j default) := by sorry

theorem listJH_of {a x : Stepping} (h : KeepsJH a x) : ListJH a x.s.tasks := by sorry

theorem listJH_put {a : Stepping} {L : List Task} {i : Nat} {T : Task} (h : ListJH a L) (hT : TaskJH a.s i T) :
    ListJH a (putTask L i T) := by sorry

theorem KeepsJH.ref_nodup {a x : Stepping} (h : KeepsJH a x) : (a.s.tasks.map (·.id)).Nodup := by sorry

theorem kj_of_list {a : Stepping} {S : State} {E : List Effect} {t : Core.Time} (hN : (a.s.tasks.map (·.id)).Nodup)
    (hL : ListJH a S.tasks) (hR : RunsJH a S.runs) : KeepsJH a { s := S, effects := E, «at» := t } := by sorry

/-! ### An event's output, read against the walk's reference -/

/-- The state of an event's output keeps `a`'s task count, each task as `TaskJH` says, its runs as `RunsJH` says. -/
def KeepsJHR (a : Stepping) (p : State × List Effect) : Prop := ListJH a p.1.tasks ∧ RunsJH a p.1.runs

theorem kjR_ite {a : Stepping} {x y : Id (State × List Effect)} {c : Prop} [Decidable c] (hx : KeepsJHR a x)
    (hy : KeepsJHR a y) : KeepsJHR a (if c then x else y) := by sorry

/-- A branch of an event's output, each side under its condition (`kj_step cond`: the closers may read it, as the
pull-request event's merge branch reads the merge's standing). -/
theorem kjR_iteD {a : Stepping} {x y : Id (State × List Effect)} {c : Prop} [Decidable c] (hx : c → KeepsJHR a x)
    (hy : ¬ c → KeepsJHR a y) : KeepsJHR a (if c then x else y) := by sorry

theorem kjR_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (State × List Effect)} (hm : KeepsJH a m)
    (hk : ∀ y, KeepsJH a y → KeepsJHR a (k y)) : KeepsJHR a (m >>= k : Id (State × List Effect)) := by sorry

theorem kjR_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id (State × List Effect)}
    (hm : KeepsJH a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsJH a y.1 → KeepsJHR a (k y)) :
    KeepsJHR a (m >>= k : Id (State × List Effect)) := by sorry

theorem kjR_run {a : Stepping} {x : Id (State × List Effect)} (h : KeepsJHR a x) : KeepsJHR a (Id.run x) := by sorry

theorem kjR_pure {a : Stepping} {p : State × List Effect} (h : KeepsJHR a p) :
    KeepsJHR a (Pure.pure p : Id (State × List Effect)) := by sorry

theorem kjR_mk {a x : Stepping} {l : List Effect} (h : KeepsJH a x) : KeepsJHR a (x.s, l) := by sorry

theorem kjR_same {a : Stepping} {l : List Effect} (hS : StartsJH a) : KeepsJHR a (a.s, l) := by sorry

theorem kjR_state {a : Stepping} {e : State} {l : List Effect} (h : KeepsJH a ⟨e, [], 0⟩) : KeepsJHR a (e, l) := by sorry

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsJH`, `KeepsJHP`, `KeepsJHStep`, `KeepsJHStepM`, `OptKeepsJH` or `OptKeepsJHStep` by the head of
the term the goal names: `DoneOnlyWalk.kd_step`'s dispatch, with the lemma `KeepsJH.f` for each function `f` of the
copy, a record update by `KeepsJH.mk` or, where it writes a task, `KeepsJH.put`, and a task `TaskJH` reads where it is
read fresh from a stepping of the walk. `kj_step cond` keeps each branch's condition of an event's output in the
context (`kjR_iteD`). -/
elab "kj_step" cond:(&" cond")? : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "kj_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``_root_.ProgressLine.Workflow.JHWalk.ListJH then
    let L := tgt.appArg!.consumeMData
    if L.isAppOf ``Workflow.putTask then
      evalTactic (← `(tactic| refine listJH_put ?_ ?_))
    else
      evalTactic (← `(tactic| first | (refine listJH_of ?_; assumption) | dsimp only | refine listJH_of ?_))
    return
  if pred == some ``_root_.ProgressLine.Workflow.JHWalk.TaskJH then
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
      evalTactic (← `(tactic| first | refine KeepsJH.task ?_ _ | refine ListJH.task ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine TaskJH.congr (KeepsJH.task ?_ _) rfl rfl rfl rfl rfl rfl)
        | (refine TaskJH.headed (KeepsJH.task ?_ _) rfl rfl ?hh; case hh => assumption)
        | (refine TaskJH.joinWait (KeepsJH.task ?_ _) rfl rfl rfl rfl rfl rfl)
        | (refine TaskJH.attestWait (KeepsJH.task ?_ _) rfl rfl rfl rfl ?hf rfl rfl
           case hf => first | assumption | exact ⟨by assumption, by assumption⟩)
        | (refine TaskJH.congr (ListJH.task ?_ _) rfl rfl rfl rfl rfl rfl)
        | (refine TaskJH.headed (ListJH.task ?_ _) rfl rfl ?hh; case hh => assumption)
        | (refine TaskJH.joinWait (ListJH.task ?_ _) rfl rfl rfl rfl rfl rfl)
        | (refine TaskJH.attestWait (ListJH.task ?_ _) rfl rfl rfl rfl ?hf rfl rfl
           case hf => first | assumption | exact ⟨by assumption, by assumption⟩)
        | (refine TaskJH.ended (KeepsJH.task ?_ _) rfl rfl ?hs ?hd rfl rfl
           case hs => (dsimp only; first | exact Or.inl rfl | exact Or.inr rfl)
           case hd => assumption)
        | (refine TaskJH.ended (ListJH.task ?_ _) rfl rfl ?hs ?hd rfl rfl
           case hs => (dsimp only; first | exact Or.inl rfl | exact Or.inr rfl)
           case hd => assumption)
        | fail "kj_step: no task closer"))
      return
    if hd == some ``_root_.ProgressLine.Workflow.SettleAttest.Rejoined then
      evalTactic (← `(tactic| first
        | (refine TaskJH.headed (KeepsJH.task ?_ _) rfl rfl ?hh; case hh => assumption)
        | (refine TaskJH.joinWait (KeepsJH.task ?_ _) rfl rfl rfl rfl rfl)
        | (refine TaskJH.headed (ListJH.task ?_ _) rfl rfl ?hh; case hh => assumption)
        | (refine TaskJH.joinWait (ListJH.task ?_ _) rfl rfl rfl rfl rfl)
        | fail "kj_step: no rejoin closer"))
      return
    throwError "kj_step: no closer for {T}"
  if pred == some ``_root_.ProgressLine.Workflow.EnterJH then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first
        | refine EnterJH.fresh ?_ ?_ _
        | (refine EnterJH.fresh_ref ?_ ?_ _ <;> assumption)))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine EnterJH.congr (EnterJH.fresh ?_ ?_ _) rfl rfl rfl rfl rfl rfl)
        | (refine EnterJH.congr (EnterJH.fresh_ref ?_ ?_ _) rfl rfl rfl rfl rfl rfl <;> assumption)))
      return
    throwError "kj_step: no closer for {T}"
  unless pred == some ``_root_.ProgressLine.Workflow.KeepsJH || pred == some ``_root_.ProgressLine.Workflow.KeepsJHP ||
      pred == some ``_root_.ProgressLine.Workflow.KeepsJHStep || pred == some ``_root_.ProgressLine.Workflow.KeepsJHStepM ||
      pred == some ``_root_.ProgressLine.Workflow.OptKeepsJH || pred == some ``_root_.ProgressLine.Workflow.OptKeepsJHStep ||
      pred == some ``_root_.ProgressLine.Workflow.KeepsJHR do
    throwError "kj_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar && pred != some ``_root_.ProgressLine.Workflow.KeepsJHR then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsJH && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| (refine KeepsJH.refl _ ?_ ?_ <;> assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsJHR then
    let env ← getEnv
    let hd := x.getAppFn.constName?
    if hd == some ``ite then
      if cond.isSome then evalTactic (← `(tactic| first | apply kjR_iteD | split))
      else evalTactic (← `(tactic| first | apply kjR_ite | split))
    else if hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
      evalTactic (← `(tactic| split))
    else if hd == some ``Bind.bind then
      evalTactic (← `(tactic| first | apply kjR_bind | apply kjR_bind_fst))
    else if hd == some ``Id.run then
      evalTactic (← `(tactic| apply kjR_run))
    else if hd == some ``Pure.pure then
      evalTactic (← `(tactic| apply kjR_pure))
    else if hd == some ``Prod.mk then
      let fst := (x.getArg! 2).consumeMData
      let isStepState := match fst with
        | .proj ``Workflow.Stepping 0 _ => true
        | _ => fst.isAppOfArity ``Workflow.Stepping.s 1
      if isStepState then evalTactic (← `(tactic| apply kjR_mk))
      else evalTactic (← `(tactic| first | (refine kjR_same ?_; assumption) | apply kjR_state))
    else
      evalTactic (← `(tactic| first | (refine kjR_same ?_; assumption) | dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsJH then
    evalTactic (← `(tactic| first | exact optKj_none | apply optKj_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.KeepsJHStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kjStepM_done_var; assumption) | apply kjStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kjStepM_yield_var; assumption) | apply kjStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptKeepsJHStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKjStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKjStep_yield_none | apply optKjStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``_root_.ProgressLine.Workflow.KeepsJH then `(tactic| first | split | apply kj_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsJHP then `(tactic| first | split | apply kjP_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.KeepsJHStep then `(tactic| first | split | apply kjStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsJHP then `(tactic| first | apply kjP_bind | apply kjP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsJHStep then `(tactic| apply kjStep_bind)
        else `(tactic| first | apply kj_bind | apply kj_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kj_forIn | apply kj_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kj_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsJHP then `(tactic| apply kjP_run) else `(tactic| apply kj_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.KeepsJHStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kjStep_yield)
          | _ => `(tactic| apply kjStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.KeepsJHP then
          if x.appArg!.isFVar then `(tactic| (apply optKj_some <;> assumption)) else `(tactic| apply kjP_pure)
        else `(tactic| apply kj_pure)
      else if c == ``Prod.mk then `(tactic| apply kjP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsJH.emit ?_)
        | some c' =>
          let nm := Name.str `_root_.ProgressLine.Workflow.KeepsJH c'.componentsRev.head!.toString
          unless env.contains nm do throwError "kj_step: no lemma {nm}"
          let lemma := mkIdent nm
          `(tactic| (show KeepsJHP _ _; apply $lemma))
        | none => throwError "kj_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KeepsJH.mk ?_ rfl rfl
          | refine KeepsJH.put ?_ rfl rfl ?_
          | refine KeepsJH.putRun ?_ rfl rfl ?_
          | exact KeepsJH.mk (KeepsJH.refl _ (by assumption) (by assumption)) rfl rfl
          | refine KeepsJH.put (KeepsJH.refl _ (by assumption) (by assumption)) rfl rfl ?_
          | refine kj_of_list (KeepsJH.ref_nodup (by assumption)) ?_ ?_)
      else do
        let nm := Name.str `_root_.ProgressLine.Workflow.KeepsJH c.componentsRev.head!.toString
        unless env.contains nm do throwError "kj_step: no lemma {nm}"
        let lemma := mkIdent nm
        `(tactic| apply $lemma)
    | none => throwError "kj_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsJH.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsJH a x) :
    KeepsJH a (mootAgentTask x task by_) := by sorry

theorem KeepsJH.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsJH a x) :
    KeepsJH a (tellInputHead x input source verdict head) := by sorry

theorem KeepsJH.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsJH a x) :
    KeepsJH a (queueAttestationRead x s' t) := by sorry

/-- The wait for an attestation, of a task whose joined head the reference held (`HasHead`). -/
theorem KeepsJH.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsJH a x) (hH : HasHead a.s ti) :
    KeepsJH a (waitAttestation x ti) := by sorry

/-- A task whose state is neither running nor ended stands out of `Unjoined`. -/
theorem not_unjoined_of_state {a : State} {T : Task} (h1 : T.state ≠ TaskRunning) (h2 : T.state ≠ TaskDone)
    (h3 : T.state ≠ TaskVerifying) : ¬ Unjoined a T := by sorry

/-- A running task that waits for nothing, past place 0, stands out of `Unjoined`. -/
theorem not_unjoined_of_idle {a : State} {T : Task} (hst : T.state = TaskRunning) (hw : T.wait = "")
    (h0 : T.«at» ≠ 0) : ¬ Unjoined a T := by sorry

/-- The rejoin of a task (`rejoinAttester`): back at its first attesting place, running, waiting for its join, which
`JGt` admits whatever the runs (the C8 drop, ProgressProof 2026-12-20). -/
theorem KeepsJH.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsJH a x) :
    KeepsJH a (rejoinAttester x ti) := by sorry

/-- The head the reference held at the index a stepping finds for a task of another, where that task stood out of
`Unjoined`. -/
theorem hasHead_of_settled {a y z : Stepping} (hz : KeepsJH a z) (hy : KeepsJH a y) {t : Task} (ht : t ∈ z.s.tasks)
    (hnu : ¬ Unjoined a.s t) : HasHead a.s (taskIndex y.s.tasks t.id).1 := by sorry

theorem KeepsJH.joinCarried {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (joinCarried x) := by sorry

theorem KeepsJH.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsJH a x) :
    KeepsJH a (endOverRuns x starting) := by sorry

theorem KeepsJH.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsJH a x) : KeepsJH a (tellPullRequestAtAnotherHead x t c pr) := by sorry

theorem KeepsJH.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KeepsJH a x) :
    KeepsJH a (tellStuckMergeState x t row r) := by sorry

theorem KeepsJH.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsJH a x) :
    KeepsJH a (openRound x ti w) := by sorry

theorem KeepsJH.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KeepsJH a x) :
    KeepsJH a (stuckRound x t row before r) := by sorry

theorem KeepsJH.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsJH a x) (ht : TaskJH a.s ti t) (hH : HasHead a.s ti) : KeepsJH a (holdRetro x ti t hold n) := by sorry

theorem KeepsJH.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsJH a x) (ht : TaskJH a.s ti t) (hH : HasHead a.s ti) : KeepsJH a (awaitChildren x ti t mb c n) := by sorry

theorem KeepsJH.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsJH a x) (ht : EnterJH a t) (hH : EnterHead a t) : KeepsJHP a (holdsStart x t mb c n) := by sorry

theorem KeepsJH.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsJH a x) (ht : EnterJH a t) (hH : EnterHead a t) : KeepsJH a (takeMerge x t step claim n) := by sorry

theorem KeepsJH.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsJH a x) (ht : EnterJH a t) (hH : EnterHead a t) : KeepsJH a (waitAgent x t step start since) := by sorry

/-- The task a stepping from `a` reads at an entered task's id carries that id. -/
theorem KeepsJH.id_at {a y : Stepping} (hy : KeepsJH a y) {t : Task} (ht : EnterJH a t) :
    (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).id = t.id := by sorry

/-- An index of the reference whose task carries the id of the task a stepping reads at an entered task's id: the
entered task's index, whose head the reference held. -/
theorem hasHead_of_entered {a y : Stepping} (hy : KeepsJH a y) {t : Task} (ht : EnterJH a t) (hH : EnterHead a t)
    {j : Nat} (hj : j < a.s.tasks.length)
    (he : (a.s.tasks.getD j default).id = (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).id) :
    HasHead a.s j := by sorry

set_option maxHeartbeats 1000000 in
theorem KeepsJH.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsJH a x)
    (ht : EnterJH a t) (hH : EnterHead a t) :
    KeepsJH a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by sorry

set_option maxHeartbeats 1000000 in
theorem KeepsJH.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsJH a x) (ht : EnterJH a t) (hH : EnterHead a t) :
    KeepsJH a (enter x t movedBack carried reason ended) := by sorry

theorem kj_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsJH a init) (hf : ∀ y t, KeepsJH a y → KeepsJH a (f y t)) : KeepsJH a (l.foldl f init) := by sorry

/-- One pass of the settle's finish makes only a passed task done (`SettleAttest.finishPass_eq`, `finished`): it makes
no task passed. -/
theorem KeepsJH.finishPass {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (finishPass x) := by sorry

theorem KeepsJH.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsJH a x → KeepsJH a (finishRounds n x)
  := by sorry

theorem KeepsJH.finishAttested {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (finishAttested x) := by sorry

/-- The merge's gate: the finish, then the read of its task where that task is not on main
(`SettleAttest.mergeAttested_reads`). -/
theorem KeepsJH.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsJH a x) :
    KeepsJHP a (mergeAttested x ti) := by sorry

/-- `passAttested`'s second part, through its closed form (`SettleFrame.passGate_eq`): of a task whose joined head the
reference held, as it moves the task out of its wait. -/
theorem KeepsJH.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsJH a x)
    (ht : TaskJH a.s j t) (hH : HasHead a.s j) : KeepsJH a (SettleFrame.passGate x j ls t ch).2 := by sorry

/-- The record of a pass keeps the walk at the task: where the field reads the task, it keeps its joined head, wait,
state and place (`passRecorded_jh`). -/
theorem passRecorded_taskJH {a x : Stepping} (h : KeepsJH a x) (ti : Nat) :
    TaskJH a.s ti (SettleFrame.passRecorded x ti).1 := by sorry

theorem KeepsJH.passAttested {a x : Stepping} {ti : Nat} (h : KeepsJH a x) (hH : HasHead a.s ti) :
    KeepsJHP a (passAttested x ti) := by sorry

theorem KeepsJH.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsJH a x) (hH : HasHead a.s ti) : KeepsJH a (moveOn x ti c n w) := by sorry

/-- A review entered again: its task written with its wait ended, then entered. -/
theorem KeepsJH.reenterReview {a x : Stepping} {ti : Nat} (h : KeepsJH a x) (hH : HasHead a.s ti) :
    KeepsJH a (reenterReview x ti) := by sorry

/-- No head is asked of a task that implements: the field does not read it. -/
theorem hasHead_of_implements {a x : Stepping} (h : KeepsJH a x) {i : Nat}
    (himp : implements (x.s.tasks.getD i default) = true) : HasHead a.s i := by sorry

/-- The input `id` returned (`returnedInput`) where it has a last implementing place: a task that implements, which the
field does not read. -/
theorem returned_taskJH {a p : Stepping} (h : KeepsJH a p) {id : String}
    (h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0) :
    TaskJH a.s (taskIndex p.s.tasks id).1 (returnedInput p.s id) ∧
      HasHead a.s (taskIndex p.s.tasks id).1 := by sorry

/-- One failed input's return: its task written running at its last implementation step, then entered. -/
theorem KeepsJH.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KeepsJH a p) : KeepsJH a (returnInputStep p t row carried id) := by sorry

/-- The settle's return of a task that has a last implementing place: written running there, then entered. -/
theorem KeepsJH.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsJH a p)
    (h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0) :
    KeepsJH a (returnMoved p id why) := by sorry

/-- The settle's last pass returns or rejoins tasks. -/
theorem KeepsJH.returnLacking {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (returnLacking x) := by sorry

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`), of a reviewer's
task whose joined head the reference held. -/
theorem KeepsJH.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsJH a x) (hH : HasHead a.s ti) :
    KeepsJHP a (returnAttested x ti c) := by sorry

theorem KeepsJH.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsJH a x) (hti : ti < x.s.tasks.length) (hH : HasHead a.s ti) :
    KeepsJH a (returnWork x ti rt c reason n w) := by sorry

/-- A ready join that reads an id holds an input, and each input it holds names a head. -/
theorem joinInputs_heads (tasks : List Task) (t : Task) (h : (joinInputs tasks t).2 = true) (hn : joinIds tasks t ≠ []) :
    (joinInputs tasks t).1 ≠ [] ∧ ∀ x ∈ (joinInputs tasks t).1, x.head ≠ "" := by sorry

/-- No input sits at any key of an empty list of inputs. -/
theorem headOf_nil (k : String) : headOf [] k = "" := by sorry

/-- A join that reads an id is current on a task only where the task holds a head: a joined head, or joined inputs. -/
theorem joinedCurrent_head {tasks : List Task} {t : Task} (h : joinedCurrent tasks t = true)
    (hn : joinIds tasks t ≠ []) (hj : t.joinedHead = "") (hi : t.joinedInputs = []) : False := by sorry

/-- The guard of `settlePass` that lets a task through to its move: it implements, or its join is current. -/
theorem guard_current {t : Task} {L : List Task} {u r o : Bool}
    (h : ¬(!implements t && (u || r || !joinedCurrent L t || o)) = true) :
    implements t = true ∨ joinedCurrent L t = true := by sorry

/-- An input a task that implements nothing attests is an implementation input not carried unmerged
(`VersionRules.attested_not_carried`). -/
theorem mem_attested_impl {s : State} {T : Task} {p : Int64} {id : String} (himp : implements T = false)
    (h : id ∈ attestedInputs s T p) :
    id ∈ implementationInputs s.tasks T ∧ (taskOf s.tasks id).1.endedUnmerged = false := by sorry

/-- A task that implements nothing and attests an input at a place reads it in its join, over any tasks of the same
shapes: an attested input is not carried unmerged, which is all `joinIds` skips. -/
theorem joinIds_of_attested {s : State} {L : List Task} (hL : L.map shape = s.tasks.map shape) {T : Task} {p : Int64}
    (himp : implements T = false) (h : attestedInputs s T p ≠ []) : joinIds L T ≠ [] := by sorry

/-- The head the reference held at the index of a task of a stepping the walk reaches, running and waiting for its
attestation, where the task implements or its join is current: a task the field reads implements nothing, and with no
joined head it stands in `Unjoined` attesting an input, which its join reads, while it holds no joined inputs
(`RefJH`), so no join of its needs is current on it (`joinedCurrent_head`). -/
theorem hasHead_of_current {a y z : Stepping} (hz : KeepsJH a z) (hy : KeepsJH a y) {t : Task} (ht : t ∈ z.s.tasks)
    (hc : implements t = true ∨ joinedCurrent z.s.tasks t = true)
    (hw : t.state = TaskRunning ∧ t.wait = WaitAttestation) :
    HasHead a.s (taskIndex y.s.tasks t.id).1 := by sorry

theorem KeepsJH.releaseHeldRetro {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (releaseHeldRetro x) := by sorry

/-- The guard of the pass's first rejoin (a stale join, `settlePass`): the task is passed, or runs at a step past place 0
waiting for nothing. -/
theorem rejoinGuard1 {a : State} {t : Task} {r o : Bool}
    (h : (!implements t && r && (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      o && t.«at» != 0) = true) : ¬ Unjoined a t := by sorry

/-- The guard the pass reads before its second rejoin (`settlePass`): the task runs and waits for its attestation. -/
theorem rejoinGuard2 {t : Task} {r k : Bool}
    (h : ¬(t.state != TaskRunning || t.wait != WaitAttestation || !r || !k) = true) :
    t.state = TaskRunning ∧ t.wait = WaitAttestation := by sorry

/-- The guard the pass reads before the move of a waiting task (`settlePass`): it runs and waits for its attestation. -/
theorem waitGuard {t : Task} {r k : Bool}
    (h : ¬(t.state != TaskRunning || t.wait != WaitAttestation || !r || !k) = true) :
    t.state = TaskRunning ∧ t.wait = WaitAttestation := by sorry

theorem KeepsJH.settlePass {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (settlePass x) := by sorry

theorem kj_foldl_mem {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsJH a init) (hf : ∀ y t, t ∈ l → KeepsJH a y → KeepsJH a (f y t)) : KeepsJH a (l.foldl f init) := by sorry

/-- A rerun that takes no task leaves the stepping. -/
theorem rerunDone_same {s0 : State} (l : List Task) (h : ∀ t ∈ l, rerunsDone s0 t = false) (y : Stepping) :
    l.foldl (rerunStep s0) y = y := by sorry

theorem rerunDone_id {y : Stepping} (h : ∀ t ∈ y.s.tasks, rerunsDone y.s t = false) : rerunDone y = y := by sorry

/-- The rerun of the done attesters (`rerunDone`): each task it rejoins is written running and waiting for its join,
which `JGt` admits whatever the runs (the C8 drop, ProgressProof 2026-12-20). -/
theorem KeepsJH.rerunDone {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (rerunDone x) := by sorry

/-- The settle of the attestations, its pass (the rerun of the done attesters, then `settlePass`) repeated until a
pass changes nothing, as each pass. -/
theorem KeepsJH.settleAttestations {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (settleAttestations x) := by sorry

theorem KeepsJH.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsJH a x) : KeepsJH a (tellLateReview x ti entry c row) := by sorry

theorem KeepsJH.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsJH a x) :
    KeepsJH a (mergerCompleted x r entry) := by sorry

/-- The end of a merge run whose task's own pull request merged into another issue's branch writes no task. -/
theorem KeepsJH.endMergeRun {a x : Stepping} {r : OpenRun} (h : KeepsJH a x) : KeepsJH a (endMergeRun x r) := by sorry

/-- The guard of `atMergePull`'s entry: the task runs and waits for nothing. -/
theorem enter_cond {t : Task} {o : Bool} (hc : (o && t.state == TaskRunning && t.wait == "") = true) :
    t.state = TaskRunning ∧ t.wait = "" := by sorry

/-- A task's own pull request at its merge ends the merge run, tells the merger, or enters the task (`enter`) where it
runs and waits for nothing, so its joined head was held where it enters it. -/
theorem KeepsJH.atMergePull {a x : Stepping} {t : Task} {pr : PullRequest} (h : KeepsJH a x) (ht : EnterJH a t)
    (hH : t.state = TaskRunning → t.wait = "" → EnterHead a t) : KeepsJH a (atMergePull x t pr) := by sorry

/-! ### The writers of evidence and the review round -/

/-- A stepping that keeps the tasks and the runs of one the walk reaches. -/
theorem KeepsJH.of_tasks {a x y : Stepping} (h : KeepsJH a x) (ht : y.s.tasks = x.s.tasks)
    (hr : y.s.runs = x.s.runs) : KeepsJH a y := by sorry

theorem KeepsJH.rejectedAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsJH a x) :
    KeepsJHP a (Workflow.rejectedAttestation x t row) := by sorry

theorem KeepsJH.approveAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsJH a x) :
    KeepsJHP a (Workflow.approveAttestation x t row) := by sorry

theorem KeepsJH.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KeepsJH a x) :
    KeepsJH a (Workflow.tellRejection x t row other) := by sorry

/-- A reviewer's round: its approval or rejection writes evidence alone, then the move or the return keeps the walk; a
stuck round writes no task. Of a reviewer's task whose joined head the reference held. -/
theorem KeepsJH.settleRound {a x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsJH a x) (hti : ti < x.s.tasks.length)
    (hH : HasHead a.s ti) : KeepsJH a (settleRound x ti row before at' c n w) := by sorry

/-! ### A taken report, before the settle (`afterTaken`, `Proofs.lean`) -/

/-- No step place stands in the default task's line, which is empty. -/
theorem isStepPlace_default (p : Int64) : isStepPlace (default : Task) p = false := by sorry

/-- Each task of a state that keeps `JoinedHeadKept` keeps the field, and one it reads with no joined head has no
joined inputs, so the walk starts there; past the tasks the default task stands, which the field does not read. -/
theorem startsJH_of_kept {s : State} (hK : Progress.JoinedHead.JoinedHeadKept s) (E : List Effect) (t : Core.Time) :
    StartsJH { s, effects := E, «at» := t } := by sorry

/-- **A taken report's task, running at a step it is current at, has a joined head where the field reads it**
(ProgressProof 2026-12-20, the C8 drop: this lemma read a run of the task before it, which `RunJ` turned into a head).
Where it has none, `JGt` leaves it waiting for its join, waiting for its attestation while it attests an input there,
or unstarted or ended, which its running at a step place excludes. Rule 9a refuses a current report of a task that
waits for its join (`JoinWaiting`, `JoinWaitingRules.join_waiting_refused`), and rule 14c refuses one of a task that
waits for its attestation where it attests an input: the plan attests (the field reads it), the step is a step place
(`AttestsAtSteps`, since the step attests), the inputs are not empty and the report is no late review, so
`AttestRules.attestCode` reaches ATTESTATION_WAITING. Both are `RefusedLater`, which a taken report is not. -/
theorem hasHead_report {s : State} {r : Report} (hK : Progress.JoinedHead.JoinedHeadKept s) (hT : Taken s r)
    (hc : Case.current s r = true) (hst : (Case.task s r).state = TaskRunning)
    (hok : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true)
    (hl : Case.late s r = false) : HasHead s (Case.index s r) := by sorry

theorem KeepsJH.readStep {a x : Stepping} {s : State} {t : Core.Time} {r : Report} (h : KeepsJH a x) :
    KeepsJH a (_root_.ProgressLine.Workflow.readStep s t r x) := by sorry

theorem KeepsJH.rateStep {a x : Stepping} {s : State} {t : Core.Time} {r : Report} (h : KeepsJH a x) :
    KeepsJH a (_root_.ProgressLine.Workflow.rateStep s t r x) := by sorry

theorem KeepsJH.stepTaken {a : Stepping} {s : State} {t : Core.Time} {r : Report}
    (h : KeepsJH a (_root_.ProgressLine.Workflow.takenSt s t r)) : KeepsJH a (_root_.ProgressLine.Workflow.stepTaken s t r) := by sorry

/-- **A taken report's stepping before the settle keeps the walk from rule 17's taking** (`afterTaken`, anchored at
`takenSt`, which writes the report's commit as a joined head): it moves only its own task, and only where that task
runs at a step the report is current at (`standing_run`), where the task has a joined head (`hasHead_report`), which
the taking keeps (`hHb`). -/
theorem keepsJH_afterTaken {s : State} {t : Core.Time} {r : Report} (hK : Progress.JoinedHead.JoinedHeadKept s)
    (hT : Taken s r) (_hR : SelfCovStep.ReportOK s r) (hNb : ((_root_.ProgressLine.Workflow.takenSt s t r).s.tasks.map (·.id)).Nodup)
    (hSb : StartsJH (_root_.ProgressLine.Workflow.takenSt s t r)) (hlen : (_root_.ProgressLine.Workflow.takenSt s t r).s.tasks.length = s.tasks.length)
    (hHb : HasHead s (Case.index s r) → HasHead (_root_.ProgressLine.Workflow.takenSt s t r).s (Case.index s r)) :
    KeepsJH (_root_.ProgressLine.Workflow.takenSt s t r) (_root_.ProgressLine.Workflow.afterTaken s t r) := by sorry

/-! ### The engine's review functions (`ReviewHandler.lean`) -/

theorem KeepsJH.engineTell {a st : Stepping} {e : Effect} (h : KeepsJH a st) : KeepsJH a (_root_.ProgressLine.Workflow.engineTell st e) := by sorry

/-- The core's records the engine puts back as they were before (`keepCore`): the runs are `b`'s. -/
theorem KeepsJH.keepCore {a b x : Stepping} (hb : KeepsJH a b) (h : KeepsJH a x) :
    KeepsJH a (_root_.ProgressLine.Workflow.keepCore b x) := by sorry

theorem KeepsJH.arrived {a st : Stepping} (h : KeepsJH a st) : KeepsJH a (_root_.ProgressLine.Workflow.arrived st) := by sorry

theorem KeepsJH.seeReview {a st : Stepping} {v : ReviewFact} (h : KeepsJH a st) :
    KeepsJH a (_root_.ProgressLine.Workflow.seeReview st v) := by sorry

/-- A place where a task attests an input is on a plan that attests. -/
theorem attests_of_attested {s : State} {t : Task} {p : Int64} (h : attestedInputs s t p ≠ []) : s.attests = true := by sorry

/-- An input a task of a stepping the walk reaches attests, the reference's task of its shape attests too, where the
reference's plan attests: the attested inputs read the plan's attests and the tasks' shapes alone. -/
theorem attested_of_keeps {a st : Stepping} (h : KeepsJH a st) (hr : a.s.attests = true) {T T' : Task}
    (hsh : shape T' = shape T) {p : Int64} (hA : attestedInputs st.s T p ≠ []) : attestedInputs a.s T' p ≠ [] := by sorry

/-- The engine's wait for an attestation keeps the task's state: a task out of `Unjoined` stays out of it with its
joined head, and one in it (running, or ended) stays in it, at or past its first attesting place where it runs, attesting
an input there. -/
theorem KeepsJH.engineWait {a st : Stepping} {ti : Nat} (h : KeepsJH a st)
    (hf : HasHead a.s ti ∨ firstAttesting (st.s.tasks.getD ti default) ≤ (st.s.tasks.getD ti default).«at» ∧
      attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ []) :
    KeepsJH a (_root_.ProgressLine.Workflow.engineWait st ti) := by sorry

/-- The engine's entry at a task's place: the rows and links it writes, and the merge's take of the task (verifying),
of a task whose joined head the reference held. -/
theorem KeepsJH.engineEnter {a st : Stepping} {ti : Nat} (h : KeepsJH a st) (hH : HasHead a.s ti) :
    KeepsJH a (_root_.ProgressLine.Workflow.engineEnter st ti) := by sorry

theorem KeepsJH.engineTellStuckMergeState {a st : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : KeepsJH a st) : KeepsJH a (_root_.ProgressLine.Workflow.engineTellStuckMergeState st t row r said) := by sorry

theorem KeepsJH.engineStuckRound {a st : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : KeepsJH a st) : KeepsJH a (_root_.ProgressLine.Workflow.engineStuckRound st t row before r answered said) := by sorry

theorem KeepsJH.engineRejectionReturnsWork {a st : Stepping} {t : Task} {row : Row} {failed : List String}
    {other : Nat} (h : KeepsJH a st) : KeepsJHP a (_root_.ProgressLine.Workflow.engineRejectionReturnsWork st t row failed other) := by sorry

theorem KeepsJH.engineRejectedAttestation {a st : Stepping} {t : Task} {row : Row} {other : Nat}
    (h : KeepsJH a st) : KeepsJHP a (_root_.ProgressLine.Workflow.engineRejectedAttestation st t row other) := by sorry

/-- A loop whose counter rises by one at each element reads, at each element, the element at the counter's offset. -/
theorem forIn_counter {α : Type} (P : Stepping × Nat → Prop)
    (f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat))) :
    ∀ (L : List α) (base : Nat) (p : Stepping × Nat), p.2 = base → P p →
      (∀ k (hk : k < L.length) q, q.2 = base + k → P q →
        ∃ q', f L[k] q = pure (ForInStep.yield q') ∧ q'.2 = q.2 + 1 ∧ P q') →
      P (Id.run (forIn L p f))
  := by sorry

/-- One round of the engine's finish makes only a passed task done, at the place its loop counts it at: it tells the
attested heads, which write no task, and a passed task stood out of `Unjoined`, so its head was held. -/
theorem KeepsJH.engineFinishPass {a st : Stepping} (h : KeepsJH a st) : KeepsJH a (_root_.ProgressLine.Workflow.engineFinishPass st) := by sorry

theorem KeepsJH.engineFinishRounds {a : Stepping} :
    ∀ (n : Nat) {st : Stepping}, KeepsJH a st → KeepsJH a (_root_.ProgressLine.Workflow.engineFinishRounds n st)
  := by sorry

theorem KeepsJH.engineFinishAttested {a st : Stepping} (h : KeepsJH a st) :
    KeepsJH a (_root_.ProgressLine.Workflow.engineFinishAttested st) := by sorry

theorem KeepsJH.engineMergeAttested {a st : Stepping} {ti : Nat} (h : KeepsJH a st) :
    KeepsJHP a (_root_.ProgressLine.Workflow.engineMergeAttested st ti) := by sorry

/-- The rejoin of an attester whose own work is on main writes its task running (`SettleAttest.Rejoined`) and a
join (`engineRejoinAttester`), or, where it implements or its first attesting place is off its line, the wait for its
attestation: the rejoin writes its task running and waiting for its join, which `JGt` admits. -/
theorem KeepsJH.engineRejoinAttester {a st : Stepping} {ti : Nat} (h : KeepsJH a st)
    (hok : implements (st.s.tasks.getD ti default) = true ∨
      (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 = true) :
    KeepsJH a (_root_.ProgressLine.Workflow.engineRejoinAttester st ti) := by sorry

/-! ### The engine's moves, which may err (`Option`) -/

namespace JHWalk

/-- Every result of an `Option` computation meets `I`. -/
def Opt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem opt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (pure a) := by sorry

theorem opt_some {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (some a) := by sorry

theorem opt_failure {α : Type} {I : α → Prop} : Opt I (failure : Option α) := by sorry

theorem opt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : Opt J m) (hk : ∀ a, J a → Opt I (k a)) : Opt I (m >>= k) := by sorry

theorem opt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : Opt I a)
    (hb : Opt I b) : Opt I (if c then a else b) := by sorry

/-- A loop in `Option` keeps an invariant each pass keeps, whether the pass goes on or stops. -/
theorem opt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → Opt (fun r => I r.value) (f a b)) : Opt I (forIn l init f) := by sorry

/-- A pass that errs (`failure`) has no result. -/
theorem opt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : Opt I ((failure : Option α) >>= k) := by sorry

/-- A bind whose first part meets the invariant of the whole, as each engine move does. -/
theorem opt_bind_same {α : Type} {I : α → Prop} {m : Option α} {k : α → Option α} (hm : Opt I m)
    (hk : ∀ a, I a → Opt I (k a)) : Opt I (m >>= k) := by sorry

end JHWalk

/-- The walk of an engine move that may err, for `KeepsJH`: its branches, its errors, its binds of the engine's moves
(each named lemma gives the invariant of the move's result), and the steppings it returns. -/
syntax "opt_kj" ("[" term,* "]")? : tactic

macro_rules
  | `(tactic| opt_kj) => `(tactic| opt_kj [])
  | `(tactic| opt_kj [$ls,*]) => do
    let binds ← ls.getElems.mapM fun l => `(tacticSeq| refine JHWalk.opt_bind_same ($l ?_) fun _ _ => ?_)
    let directs ← ls.getElems.mapM fun l => `(tacticSeq| refine $l ?_)
    `(tactic| (
      repeat' (first
        | exact JHWalk.opt_failure
        | exact JHWalk.opt_failure_bind
        | with_reducible apply JHWalk.opt_ite
        | with_reducible apply JHWalk.opt_pure
        | first | fail "no bind" $[| $binds]*
        | first | fail "no move" $[| $directs]*
        | split)
      all_goals (try dsimp only [ForInStep.value])
      all_goals (repeat' (first | assumption | kj_step))))

/-- The engine's gate in an `Option` walk, where `engineMoveOn` reads its pure result (`some`). -/
theorem optKj_gate_bind {a st : Stepping} {ti : Nat} {k : Bool × Stepping → Option Stepping} (h : KeepsJH a st)
    (hk : ∀ p : Bool × Stepping, KeepsJH a p.2 → JHWalk.Opt (KeepsJH a) (k p)) :
    JHWalk.Opt (KeepsJH a) (some (_root_.ProgressLine.Workflow.engineMergeAttested st ti) >>= k) := by sorry

set_option maxHeartbeats 1000000 in
/-- The engine's move on, at an approval's head (`hrow`, `Heads.engineReviewRound_approved`): its head recorded, not
empty, its gate, and the move past its line (`doneState`) or to its next place. -/
theorem KeepsJH.engineMoveOn {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsJH a st) (hH : HasHead a.s ti)
    (hrow : row.decision.head ≠ "") : JHWalk.Opt (KeepsJH a) (_root_.ProgressLine.Workflow.engineMoveOn st ti row) := by sorry

/-- An attested input of a task of `s` implements: an implementation input of a task that implements nothing does
(`mem_implementationInputs_implements`), and a task that implements attests itself alone. -/
theorem implements_of_attested {s : State} {t : Task} {p : Int64} {id : String} (hN : (s.tasks.map (·.id)).Nodup)
    (ht : implements t = true → ∃ ti < s.tasks.length, s.tasks.getD ti default = t) (h : id ∈ attestedInputs s t p) :
    implements (taskOf s.tasks id).1 = true := by sorry

/-- The head the reference held at an index the walk finds for an id whose task implements: the field reads no task
that implements. -/
theorem hasHead_of_implementsAt {a x b : Stepping} (hx : KeepsJH a x) (hb : KeepsJH a b) {id : String}
    (himp : implements (taskOf x.s.tasks id).1 = true) : HasHead a.s (taskIndex b.s.tasks id).1 := by sorry

/-- `stepAt` reads the line alone. -/
theorem stepAt_line {u v : Task} (h : u.line = v.line) (p : Int64) : stepAt u p = stepAt v p := by sorry

/-- A place at which a step stands has a line of at least one step. -/
theorem line_pos_of_ok {t : Task} {p : Int64} (hok : (stepAt t p).2 = true) : 0 < t.line.length := by sorry

/-- The first attesting place of a line of at least one and fewer than `2 ^ 62` steps stands on the line. -/
theorem firstAttesting_on {t : Task} (hpos : 0 < t.line.length) (hN : t.line.length < 2 ^ 62) :
    (stepAt t (firstAttesting t)).2 = true := by sorry

/-- The engine's return of an attester's failed inputs: each returned input implements, so the field reads none of
them; the attester, which attests a failed input at its place, so stands at or past its first attesting place, waits
for its attestation (`engineWait`) or is rejoined (`engineRejoinAttester`) there. -/
theorem KeepsJH.engineReturnAttested {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsJH a st)
    (hLn : (st.s.tasks.getD ti default).line.length < 2 ^ 62) :
    JHWalk.Opt (KeepsJH a) (_root_.ProgressLine.Workflow.engineReturnAttested st ti row) := by sorry

/-- The review handler's gate on the task at `ti` (its contract `AttestsAnInput`): on a plan that attests, it implements
nothing and attests an input at its place. -/
def RevAttests (st : Stepping) (ti : Nat) : Prop :=
  st.s.attests = true ∧ implements (st.s.tasks.getD ti default) = false ∧
    attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ []

/-- The return of the work: an attester that attests an input returns through the attestation wait
(`engineReturnAttested`); any other task goes back to a step, which needs its joined head. -/
theorem KeepsJH.engineReturnWork {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsJH a st)
    (hLn : (st.s.tasks.getD ti default).line.length < 2 ^ 62)
    (hG : HasHead a.s ti ∨ RevAttests st ti) : JHWalk.Opt (KeepsJH a) (_root_.ProgressLine.Workflow.engineReturnWork st ti row) := by sorry

/-- The rejection writes no task and keeps the plan (`Heads.rj_frame`), so the gate holds after it. -/
theorem revAttests_rej {st : Stepping} {ti : Nat} {t : Task} {row : Row} {o : Nat} (h : RevAttests st ti) :
    RevAttests (engineRejectedAttestation st t row o).2 ti := by sorry

/-- The rejection keeps the tasks (`Heads.rj_frame`), so each line's length. -/
theorem lineB_rej {st : Stepping} {ti : Nat} {t : Task} {row : Row} {o : Nat}
    (h : (st.s.tasks.getD ti default).line.length < 2 ^ 62) :
    ((engineRejectedAttestation st t row o).2.s.tasks.getD ti default).line.length < 2 ^ 62 := by sorry

/-- Where the task waits and attests an input, the approval answers not ready (`approveAttestation`'s wait refusal). -/
theorem approve_waits {st : Stepping} {t : Task} {row : Row} (hw : t.wait ≠ "")
    (hin : attestedInputs st.s t t.«at» ≠ []) : (approveAttestation st t row).1 = false := by sorry

/-- A task done or verifying stands at no open review round (`reviewRoundOpen`): it stands done or verifying, and runs
no step. -/
theorem roundOpen_ended {t : Task} (h : t.state = TaskDone ∨ t.state = TaskVerifying) : reviewRoundOpen t = false := by sorry

/-- The engine's settle of a review round: its rejection and approval write evidence alone, then the return or the
move keeps the walk, of a task whose joined head the reference held, or one the gate holds of (`RevAttests`) that
waits (no approval moves it, and its rejection returns through its attestation wait), or one that ended (no round). -/
theorem KeepsJH.engineSettleReview {a st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : KeepsJH a st) (hLn : (st.s.tasks.getD ti default).line.length < 2 ^ 62)
    (hG : HasHead a.s ti ∨ (RevAttests st ti ∧ (st.s.tasks.getD ti default).wait ≠ "") ∨
      (st.s.tasks.getD ti default).state = TaskDone ∨ (st.s.tasks.getD ti default).state = TaskVerifying) :
    JHWalk.Opt (KeepsJH a) (_root_.ProgressLine.Workflow.engineSettleReview st ti row before said answered) := by sorry

end Workflow

end ProgressLine
