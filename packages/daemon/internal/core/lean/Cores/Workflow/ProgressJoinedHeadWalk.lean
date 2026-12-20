import Cores.Workflow.ProgressPassedNoMerge
import Cores.Workflow.ProgressJoinedHead
import Cores.Workflow.ProgressSelfCoveredStep5
import Cores.Workflow.ProgressReportFrame
import Cores.Workflow.StaleEvidenceOnce
import Cores.Workflow.OwnHeadRead
import Cores.Workflow.OutOfWorkflowFrame

/-!
# The core keeps `JoinedHeadKept` (INFRA-6532)

The walk is `ProgressPassedNoMerge.lean`'s (itself `DoneOnlyWalk.lean`'s), for the joined head of a task the field reads
(`Progress.JoinedHead.Reads`: on a plan that attests, a task that implements nothing whose step places end at an
acceptance). `KeepsJH a b`: `b` keeps `a`'s task count, each task's shape (`DoneOnly.shape`), and each task as `TaskJH`
says: where the field reads it, its joined head is empty just where `a`'s is, and where `a`'s is empty it stands as
`Unjoined` says (waiting for its join, unstarted, or ended); and every run of `b` is `a`'s or of a task whose joined head
`a` holds (`HasHead`). A task moves out of `Unjoined`, or gains a run, only where its joined head is known (`HasHead`): the
report's own task (its run, `ReportFresh`, and `RunJ`), a task the settle moves (it waits for its attestation), a task
released from its agent's wait or its children's hold. The joined head a report writes is its commit, not empty
(`ReadsCommit`), and only of the report's own task.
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
then with its joined inputs, no run of `a` of its id at or before its place, and done only where `a`'s task was (no
function this walk covers writes the head of a task that implements nothing but over a head, the engine's move on at
an approval's head; the one that writes a head over none, `keepAttestations`, writes a report's commit, and the
report's walk anchors after it; a task with no joined head moves only back, to its first attesting place, or is rerun
from done there); and `a`'s task there as `RefJH` says. -/
def TaskJH (a : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (a.tasks.getD i default) ∧
    (Reads a.attests (a.tasks.getD i default) →
      (¬ Unjoined a T → (a.tasks.getD i default).joinedHead ≠ "") ∧
        ((a.tasks.getD i default).joinedHead = "" ↔ T.joinedHead = "") ∧
        ((a.tasks.getD i default).joinedHead = "" → T.joinedInputs = (a.tasks.getD i default).joinedInputs ∧
          (∀ r ∈ a.runs, r.task = (a.tasks.getD i default).id → r.place ≤ T.«at» → False) ∧
          (isDone T = true → isDone (a.tasks.getD i default) = true)) ∧
          RefJH (a.tasks.getD i default))

theorem reads_shape {b : Bool} {u v : Task} (h : shape u = shape v) : Reads b u ↔ Reads b v := by
  have hi := implements_shape h
  have hl := (shape_eq h).2.2
  exact ⟨fun ⟨h1, h2, h3⟩ => ⟨h1, hi ▸ h2, lastAccept_line hl.symm h3⟩,
    fun ⟨h1, h2, h3⟩ => ⟨h1, hi.symm ▸ h2, lastAccept_line hl h3⟩⟩

/-- The head `a`'s task at `i` had, read off a written task out of `Unjoined`. -/
theorem TaskJH.hasHead {a : State} {i : Nat} {t : Task} (hT : TaskJH a i t) (hnu : ¬ Unjoined a t) : HasHead a i :=
  fun hr => (hT.2 hr).1 hnu

/-- A write that keeps the joined head and inputs, out of `Unjoined` only where `a`'s task had a joined head, at a place
no run of `a` of its id reaches where it has none, done only where `t` was. These lemmas take every equality explicitly
(no `by rfl` default): an application with an auto-parameter left gets no expected type, so a written task would be
read off its first `rfl`. -/
theorem TaskJH.keepGen {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead)
    (hF : Reads a.attests (a.tasks.getD i default) → ¬ Unjoined a T → (a.tasks.getD i default).joinedHead ≠ "")
    (hrun : Reads a.attests (a.tasks.getD i default) → (a.tasks.getD i default).joinedHead = "" →
      ∀ r ∈ a.runs, r.task = (a.tasks.getD i default).id → r.place ≤ T.«at» → False)
    (hdn : isDone T = true → isDone t = true) (hji : T.joinedInputs = t.joinedInputs) : TaskJH a i T :=
  ⟨hsh.trans hT.1, fun hr => ⟨hF hr, by rw [hjh]; exact (hT.2 hr).2.1,
    fun h => ⟨hji.trans ((hT.2 hr).2.2.1 h).1, hrun hr h, fun hd => ((hT.2 hr).2.2.1 h).2.2 (hdn hd)⟩,
    (hT.2 hr).2.2.2⟩⟩

/-- `keepGen` at or before the written task's place. -/
theorem TaskJH.keepAt {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead)
    (hF : Reads a.attests (a.tasks.getD i default) → ¬ Unjoined a T → (a.tasks.getD i default).joinedHead ≠ "")
    (hle : T.«at» ≤ t.«at») (hdn : isDone T = true → isDone t = true)
    (hji : T.joinedInputs = t.joinedInputs) : TaskJH a i T :=
  hT.keepGen hsh hjh hF (fun hr h r hr' he hp => ((hT.2 hr).2.2.1 h).2.1 r hr' he (Int64.le_trans hp hle)) hdn hji

/-- A write that keeps the joined head and inputs and the place, out of `Unjoined` only where `a`'s task had a joined
head. -/
theorem TaskJH.keep {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead)
    (hF : Reads a.attests (a.tasks.getD i default) → ¬ Unjoined a T → (a.tasks.getD i default).joinedHead ≠ "")
    (hdn : isDone T = true → isDone t = true) (hat : T.«at» = t.«at»)
    (hji : T.joinedInputs = t.joinedInputs) : TaskJH a i T :=
  hT.keepAt hsh hjh hF (by rw [hat]; exact Int64.le_refl _) hdn hji

/-- A running task is not done. -/
theorem isDone_running {T : Task} (h : T.state = TaskRunning) : isDone T = false := by
  unfold isDone; rw [h]; decide

/-- The first attesting place reads the line alone. -/
theorem firstAttesting_line {u v : Task} (h : u.line = v.line) : firstAttesting u = firstAttesting v := by
  unfold firstAttesting; rw [h]

/-- A write of a non-empty joined head over a task whose index had a joined head in `a` (the engine's move on, at
an approval's head). -/
theorem TaskJH.newHeadH {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hH : HasHead a i) (hj : T.joinedHead ≠ "") : TaskJH a i T :=
  ⟨hsh.trans hT.1, fun hr => ⟨fun _ => hH hr, ⟨fun h => absurd h (hH hr), fun h => absurd h hj⟩,
    fun h => absurd h (hH hr), (hT.2 hr).2.2.2⟩⟩

theorem TaskJH.congr {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hw : T.wait = t.wait) (hst : T.state = t.state) (hat : T.«at» = t.«at»)
    (hji : T.joinedInputs = t.joinedInputs) :
    TaskJH a i T :=
  hT.keep hsh hjh (fun hr hnu => (hT.2 hr).1 fun hU => hnu (by
    have hf : firstAttesting T = firstAttesting t :=
      firstAttesting_line (shape_eq hsh).2.2
    unfold Unjoined Progress.Unstarted at hU ⊢
    rw [hw, hst, hat, hf, attestedInputs_shape (s := a) (s' := a) rfl rfl hsh t.«at»]
    exact hU)) (fun hd => by unfold isDone at hd ⊢; rw [← hst]; exact hd) hat hji

/-- A write that keeps a done or verifying task ended. -/
theorem TaskJH.ended {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hst : T.state = TaskDone ∨ T.state = TaskVerifying) (hd : isDone t = true)
    (hat : T.«at» = t.«at») (hji : T.joinedInputs = t.joinedInputs) : TaskJH a i T :=
  hT.keep hsh hjh (fun _ hnu => absurd (Or.inr (Or.inr (Or.inr hst))) hnu) (fun _ => hd) hat hji

theorem TaskJH.joinWait {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hw : T.wait = WaitJoin) (hst : T.state = TaskRunning)
    (hat : T.«at» = t.«at») (hji : T.joinedInputs = t.joinedInputs) : TaskJH a i T :=
  hT.keep hsh hjh (fun _ hnu => absurd (Or.inl ⟨hw, hst⟩) hnu)
    (fun hd => absurd ((isDone_running hst).symm.trans hd) (by decide)) hat hji

/-- A write that makes a task wait for its attestation, at or past its first attesting place, attesting an input there. -/
theorem TaskJH.attestWait {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hw : T.wait = WaitAttestation) (hst : T.state = TaskRunning)
    (hf : firstAttesting T ≤ T.«at» ∧ attestedInputs a T T.«at» ≠ []) (hat : T.«at» = t.«at»)
    (hji : T.joinedInputs = t.joinedInputs) : TaskJH a i T :=
  hT.keep hsh hjh (fun _ hnu => absurd (Or.inr (Or.inl ⟨hw, hst, hf.1, hf.2⟩)) hnu)
    (fun hd => absurd ((isDone_running hst).symm.trans hd) (by decide)) hat hji

/-- A rejoin to the first attesting place (`rejoinAttester`, `SettleAttest.Rejoined`) of a task that stood there or past
it where it has no joined head: it waits for its join, back or at its place. -/
theorem TaskJH.rejoinBack {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hw : T.wait = WaitJoin) (hst : T.state = TaskRunning)
    (hle : Reads a.attests (a.tasks.getD i default) → (a.tasks.getD i default).joinedHead = "" → T.«at» ≤ t.«at»)
    (hji : T.joinedInputs = t.joinedInputs) : TaskJH a i T :=
  hT.keepGen hsh hjh (fun _ hnu => absurd (Or.inl ⟨hw, hst⟩) hnu)
    (fun hr h r hr' he hp => ((hT.2 hr).2.2.1 h).2.1 r hr' he (Int64.le_trans hp (hle hr h)))
    (fun hd => absurd ((isDone_running hst).symm.trans hd) (by decide)) hji

/-- A rejoin of a task waiting for its attestation, running: where it has no joined head, it stands at or past its first
attesting place (`Unjoined`), so the rejoin moves it back. -/
theorem TaskJH.rejoinWaiting {a : State} {i : Nat} {t : Task} (hT : TaskJH a i t) (hw : t.wait = WaitAttestation)
    (hst : t.state = TaskRunning) :
    Reads a.attests (a.tasks.getD i default) → (a.tasks.getD i default).joinedHead = "" → firstAttesting t ≤ t.«at» := by
  intro hr h
  by_cases hU : Unjoined a t
  · rcases hU with ⟨hw', -⟩ | ⟨-, -, hf, -⟩ | ⟨-, hw', -⟩ | hd | hd
    · rw [hw] at hw'; exact absurd hw' (by decide)
    · exact hf
    · rw [hw] at hw'; exact absurd hw' (by decide)
    · rw [hst] at hd; exact absurd hd (by decide)
    · rw [hst] at hd; exact absurd hd (by decide)
  · exact absurd h ((hT.2 hr).1 hU)

/-- A write that keeps the joined head and inputs of a task whose index had a joined head in `a`. -/
theorem TaskJH.headed {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hH : HasHead a i) : TaskJH a i T :=
  ⟨hsh.trans hT.1, fun hr => ⟨fun _ => hH hr, by rw [hjh]; exact (hT.2 hr).2.1, fun h => absurd h (hH hr),
    (hT.2 hr).2.2.2⟩⟩

/-- A write of a task that stood out of `Unjoined`, keeping its joined head. -/
theorem TaskJH.stood {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hnu : ¬ Unjoined a t) : TaskJH a i T :=
  hT.headed hsh hjh (hT.hasHead hnu)

/-- A write of a task the field does not read. -/
theorem TaskJH.unread {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hn : ¬ Reads a.attests (a.tasks.getD i default)) : TaskJH a i T :=
  ⟨hsh.trans hT.1, fun hr => absurd hr hn⟩

/-- `firstAttesting`'s loop from place `k + 1` stops at or before any step from `k` on that attests. -/
theorem firstAttesting_loop_le (t : Task) : ∀ (l : List LineStep) (k : Nat),
    (∀ i < l.length, l.getD i default = t.line.getD (k + i) default) → k + l.length ≤ t.line.length →
    ∀ j, k ≤ j → j < k + l.length → (t.line.getD j default).attests = true →
    ∃ m, m ≤ j ∧ (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) Progress.Heads.firstStep).fst =
      some (Int64.ofNat (m + 1)) := by
  intro l
  induction l with
  | nil => intro k _ _ j hk hj _; simp at hj; omega
  | cons x xs ih =>
    intro k hl hk j hkj hj ha
    simp only [List.length_cons] at hk hj
    have hx0 : x = t.line.getD k default := by simpa using hl 0 (by simp)
    rw [List.forIn_cons]
    by_cases hx : x.attests = true
    · simp only [Progress.Heads.firstStep, hx, ↓reduceIte]
      exact ⟨k, hkj, rfl⟩
    · simp only [Progress.Heads.firstStep, hx, Bool.false_eq_true, ↓reduceIte]
      have e : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := by
        rw [Int64.ofNat_add (k + 1) 1]; rfl
      show ∃ m, m ≤ j ∧
        (forIn xs ((none : Option Int64), Int64.ofNat (k + 1) + 1) Progress.Heads.firstStep).fst = _
      rw [e]
      have hjk : k + 1 ≤ j := by
        rcases Nat.lt_or_ge k j with h | h
        · omega
        · have hjk' : j = k := by omega
          subst hjk'
          rw [← hx0] at ha
          exact absurd ha hx
      exact ih (k + 1) (fun i hi => by
        have := hl (i + 1) (by simp; omega)
        simp only [List.getD_cons_succ] at this
        rw [this]; congr 1; omega) (by omega) j hjk (by omega) ha

/-- The first attesting place is at or before the place of any step that attests. -/
theorem firstAttesting_le (t : Task) {j : Nat} (hj : j < t.line.length) (ha : (t.line.getD j default).attests = true)
    (hN : t.line.length < 2 ^ 62) : firstAttesting t ≤ Int64.ofNat (j + 1) := by
  unfold firstAttesting
  simp only [Id.run]
  have hb : (fun step (r : Option Int64 × Int64) =>
      if step.attests = true then (pure (ForInStep.done (some r.snd, r.snd)) : Id _)
      else pure (ForInStep.yield (none, r.snd + 1))) = Progress.Heads.firstStep := rfl
  rw [hb]
  obtain ⟨m, hm, he⟩ := firstAttesting_loop_le t t.line 0 (fun i _ => by simp) (by omega) j (by omega) (by omega) ha
  have e1 : Int64.ofNat (0 + 1) = 1 := rfl
  rw [e1] at he
  generalize forIn (m := Id) t.line ((none : Option Int64), (1 : Int64)) Progress.Heads.firstStep = st at he ⊢
  rcases st with ⟨o, p⟩
  simp only at he
  subst he
  show Int64.ofNat (m + 1) ≤ Int64.ofNat (j + 1)
  exact (Int64.ofNat_le_iff_le (by omega) (by omega)).2 (by omega)

/-- The first attesting place is at or before any place of the line whose step attests. -/
theorem firstAttesting_le_place {t : Task} {p : Int64} (hok : (stepAt t p).2 = true)
    (ha : (stepAt t p).1.attests = true) (hN : t.line.length < 2 ^ 62) : firstAttesting t ≤ p := by
  obtain ⟨h1, h2⟩ := SelfCovStep.stepAt_ok hok
  have hlo : 1 ≤ p.toInt := by
    have := mt (Int64.lt_iff_toInt_lt.2) h1
    have e : (1 : Int64).toInt = 1 := by decide
    omega
  have hhi : p.toInt ≤ (t.line.length : Int) := by
    have := mt (Int64.lt_iff_toInt_lt.2) h2
    rw [Int64.toInt_ofNat_of_lt (by omega)] at this
    omega
  obtain ⟨j, hj⟩ : ∃ j : Nat, p.toInt = (j : Int) + 1 := ⟨(p.toInt - 1).toNat, by omega⟩
  have hjl : j < t.line.length := by omega
  have hp : p = Int64.ofNat (j + 1) := by
    apply Int64.toInt_inj.1
    rw [Int64.toInt_ofNat_of_lt (by omega)]
    push_cast
    exact hj
  subst hp
  rw [Rows.stepAt_place t hjl hN] at ha
  exact firstAttesting_le t hjl ha hN

/-- A place at which a step attests an input stands on the line, and its step attests. -/
theorem attested_ok {s : State} {t : Task} {p : Int64} (h : attestedInputs s t p ≠ []) :
    (stepAt t p).2 = true ∧ (stepAt t p).1.attests = true := by
  unfold attestedInputs at h
  generalize stepAt t p = sp at h ⊢
  rcases sp with ⟨step, ok⟩
  rcases Bool.eq_false_or_eq_true s.attests with hs | hs <;>
    rcases Bool.eq_false_or_eq_true ok with ho | ho <;>
    rcases Bool.eq_false_or_eq_true step.attests with ha | ha <;>
    simp [hs, ho, ha] at h ⊢

/-- An attesting step's place, where it attests an input, is at or past the task's first attesting place. -/
theorem firstAttesting_le_attested {s : State} {t : Task} {p : Int64} (h : attestedInputs s t p ≠ [])
    (hN : t.line.length < 2 ^ 62) : firstAttesting t ≤ p :=
  firstAttesting_le_place (attested_ok h).1 (attested_ok h).2 hN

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
    (hf : ∀ r, (f r).task = r.task) (hp : ∀ r, (f r).place = r.place) : RunsJH a (R.map f) := by
  intro r hr
  obtain ⟨r1, hr1, rfl⟩ := List.mem_map.1 hr
  rw [hf, hp]
  exact h r1 hr1

/-- The task at an id whose index held a joined head in `a`: every index of that id. -/
theorem hasHead_of_id {a : State} (hN : (a.tasks.map (·.id)).Nodup) {id : String}
    (hH : HasHead a (taskIndex a.tasks id).1) :
    ∀ j < a.tasks.length, (a.tasks.getD j default).id = id → HasHead a j := fun j hj hid => by
  rw [← hid, Rows.taskIndex_nodup hN hj] at hH
  exact hH

/-- `b` keeps `a`'s task count and shapes, holds each task as `TaskJH` says, and its runs as `RunsJH` says. -/
def KeepsJH (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.length = a.s.tasks.length ∧
    (∀ i, TaskJH a.s i (b.s.tasks.getD i default)) ∧ RunsJH a b.s.runs

/-- A task the stepping from `a` enters: `a`'s task of its id in shape, and as `TaskJH` says. -/
abbrev EnterJH (a : Stepping) (t : Task) : Prop := TaskJH a.s (taskIndex a.s.tasks t.id).1 t

/-- The task of `t`'s id has a joined head in `a` where the field reads it. -/
abbrev EnterHead (a : Stepping) (t : Task) : Prop := HasHead a.s (taskIndex a.s.tasks t.id).1

/-- Each task of `a` keeps the field (`JGt`), and where the field reads it, it is as `RefJH` says and, with no joined
head, no run of its id stands at or before its place (`RunJ`), so the walk starts at `a`. -/
def StartsJH (a : Stepping) : Prop :=
  ∀ i, Progress.JoinedHead.JGt a.s (a.s.tasks.getD i default) ∧
    (Reads a.s.attests (a.s.tasks.getD i default) → RefJH (a.s.tasks.getD i default) ∧
      ((a.s.tasks.getD i default).joinedHead = "" → ∀ r ∈ a.s.runs, r.task = (a.s.tasks.getD i default).id →
        r.place ≤ (a.s.tasks.getD i default).«at» → False))

theorem TaskJH.refl {a : State} {i : Nat}
    (h : Progress.JoinedHead.JGt a (a.tasks.getD i default))
    (hR : Reads a.attests (a.tasks.getD i default) → RefJH (a.tasks.getD i default) ∧
      ((a.tasks.getD i default).joinedHead = "" → ∀ r ∈ a.runs, r.task = (a.tasks.getD i default).id →
        r.place ≤ (a.tasks.getD i default).«at» → False)) :
    TaskJH a i (a.tasks.getD i default) := by
  refine ⟨rfl, fun hr => ⟨fun hnu => ?_, Iff.rfl, fun hj => ⟨rfl, (hR hr).2 hj, id⟩, (hR hr).1⟩⟩
  rcases h hr with h1 | h1 | h1 | h1 | h1 | h1
  · exact h1
  · exact absurd (Or.inl h1) hnu
  · exact absurd (Or.inr (Or.inl h1)) hnu
  · exact absurd (Or.inr (Or.inr (Or.inl h1))) hnu
  · exact absurd (Or.inr (Or.inr (Or.inr (Or.inl h1)))) hnu
  · exact absurd (Or.inr (Or.inr (Or.inr (Or.inr h1)))) hnu

theorem KeepsJH.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) (hS : StartsJH a) : KeepsJH a a :=
  ⟨hN, rfl, fun i => TaskJH.refl (hS i).1 (hS i).2, fun r hr => Or.inl ⟨r, hr, rfl, rfl⟩⟩

theorem KeepsJH.task {a b : Stepping} (h : KeepsJH a b) (i : Nat) : TaskJH a.s i (b.s.tasks.getD i default) :=
  h.2.2.1 i

theorem KeepsJH.runs {a b : Stepping} (h : KeepsJH a b) : RunsJH a b.s.runs := h.2.2.2

theorem KeepsJH.shapes {a b : Stepping} (h : KeepsJH a b) : b.s.tasks.map shape = a.s.tasks.map shape := by
  refine List.ext_getElem (by simp [h.2.1]) fun i h1 h2 => ?_
  have := (h.task i).1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KeepsJH.ids {a b : Stepping} (h : KeepsJH a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) :=
  ids_of_shape h.shapes

theorem KeepsJH.index {a b : Stepping} (h : KeepsJH a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id :=
  SettleAttest.taskIndex_ids h.ids id

theorem KeepsJH.nodup {a b : Stepping} (h : KeepsJH a b) : (b.s.tasks.map (·.id)).Nodup := by
  rw [h.ids]; exact h.1

/-- The head the reference held at the index a stepping the walk reaches finds for a task the reference entered. -/
theorem EnterHead.of_eq {a y : Stepping} {t : Task} {j : Nat} {b : Bool} (hy : KeepsJH a y) (hH : EnterHead a t)
    (he : taskIndex y.s.tasks t.id = (j, b)) : HasHead a.s j := by
  have e := congrArg Prod.fst he
  rw [hy.index] at e
  dsimp only at e
  show HasHead a.s j
  rw [← e]
  exact hH

/-- A record update that keeps the tasks and the runs. -/
theorem KeepsJH.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsJH a x)
    (ht : S.tasks = x.s.tasks) (hr : S.runs = x.s.runs) : KeepsJH a { s := S, effects := E, «at» := t } :=
  ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i, by rw [hr]; exact h.runs⟩

/-- A record update that writes one task `TaskJH` holds of, and keeps the runs. -/
theorem KeepsJH.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsJH a x) (ht : S.tasks = putTask x.s.tasks i T) (hr : S.runs = x.s.runs) (hT : TaskJH a.s i T) :
    KeepsJH a { s := S, effects := E, «at» := t } := by
  refine ⟨h.1, by rw [ht, putTask, List.length_set]; exact h.2.1, fun j => ?_, by rw [hr]; exact h.runs⟩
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

/-- A record update that adds a run of a task whose joined head `a` holds, and keeps the tasks. -/
theorem KeepsJH.putRun {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {run : Run}
    (h : KeepsJH a x) (ht : S.tasks = x.s.tasks) (hr : S.runs = putRun x.s.runs run)
    (hH : ∀ j < a.s.tasks.length, (a.s.tasks.getD j default).id = run.task → HasHead a.s j) :
    KeepsJH a { s := S, effects := E, «at» := t } := by
  refine ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i, fun r hr' => ?_⟩
  rw [hr] at hr'
  rcases Workflow.mem_put hr' with hm | he
  · exact h.runs r hm
  · subst he; exact Or.inr hH

/-- A task freshly read by its id from a stepping from `a` is entered as `EnterJH` reads it. -/
theorem KeepsJH.fresh_id {a x : Stepping} (h : KeepsJH a x) (id : String) :
    EnterJH a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  have hi := Rows.taskIndex_getD_self x.s.tasks id
  show TaskJH a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1 _
  rw [← h.index, hi]
  exact h.task _

/-- The head the reference held at an id, read off a task freshly read by that id. -/
theorem EnterHead.fresh_id {a x : Stepping} (h : KeepsJH a x) {id : String}
    (hH : HasHead a.s (taskIndex a.s.tasks id).1) : EnterHead a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  show HasHead a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1
  rw [← h.index, Rows.taskIndex_getD_self x.s.tasks id, h.index]
  exact hH

/-- The head the reference held at an index, read off a task freshly read at that index. -/
theorem EnterHead.fresh_at {a x : Stepping} (h : KeepsJH a x) {ti : Nat} (hti : ti < x.s.tasks.length)
    (hH : HasHead a.s ti) : EnterHead a (x.s.tasks.getD ti default) := by
  show HasHead a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact hH

/-- A task freshly read at an index of a stepping from `a` is entered as `EnterJH` reads it. -/
theorem KeepsJH.fresh_at {a x : Stepping} (h : KeepsJH a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterJH a (x.s.tasks.getD ti default) := by
  show TaskJH a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 _
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact h.task ti

/-- An entered task written with its joined head kept, where the reference held a joined head at its id. -/
theorem EnterJH.headed {a : Stepping} {t t' : Task} (ht : EnterJH a t) (hsh : shape t' = shape t)
    (hjh : t'.joinedHead = t.joinedHead) (hH : EnterHead a t) : EnterJH a t' := by
  show TaskJH a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskJH.headed ht hsh hjh hH

theorem EnterJH.congr {a : Stepping} {t t' : Task} (ht : EnterJH a t) (hsh : shape t' = shape t)
    (hjh : t'.joinedHead = t.joinedHead) (hw : t'.wait = t.wait) (hst : t'.state = t.state) (hat : t'.«at» = t.«at»)
    (hji : t'.joinedInputs = t.joinedInputs) :
    EnterJH a t' := by
  show TaskJH a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskJH.congr ht hsh hjh hw hst hat hji

/-- A task read from one stepping from `a` at the index another finds for an id is entered as `EnterJH` reads it. -/
theorem EnterJH.fresh {a y z : Stepping} (hy : KeepsJH a y) (hz : KeepsJH a z) (id : String) :
    EnterJH a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by
  rw [hz.index, ← hy.index]
  exact KeepsJH.fresh_id hy id

/-- A task read from the reference at the index of an id is entered as `EnterJH` reads it. -/
theorem EnterJH.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hN : (s.tasks.map (·.id)).Nodup)
    (hS : StartsJH { s, effects := E, «at» := t }) (id : String) :
    EnterJH { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) :=
  KeepsJH.fresh_id (KeepsJH.refl { s, effects := E, «at» := t } hN hS) id

/-! ### The joined head the core writes -/

theorem isStepPlace_zero (t : Task) : isStepPlace t 0 = false := by
  rw [Progress.Heads.isStepPlace_eq]
  have : stepAt t 0 = (default, false) := by unfold stepAt; simp
  rw [this]; rfl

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
        (SettleFrame.passRecorded st ti).1.passedHead = (st.s.tasks.getD ti default).joinedHead) := by
  have h0 : lastImplementation (st.s.tasks.getD ti default) = 0 := lastImplementation_of_implements hi
  generalize hT : st.s.tasks.getD ti default = T at hi hl h0 ⊢
  unfold SettleFrame.passRecorded
  dsimp only
  simp only [← List.getD_eq_getElem?_getD, hT]
  split
  · rename_i hc
    simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at hc
    obtain ⟨⟨⟨-, hs⟩, -⟩, hor⟩ := hc
    have hat0 : T.«at» ≠ 0 := fun h => by
      rw [h, isStepPlace_zero] at hs; exact absurd hs (by decide)
    have hlast : isStepPlace T (T.«at» + 1) = false := by
      rcases hor with h | h
      · exact absurd (h0 ▸ h) hat0
      · simpa using h.2
    have hph : (stepAt T T.«at»).1.phase = Accepting := hl.2 _ hs hlast
    have hhead : ∀ row, passHead T (stepAt T T.«at»).1 row = T.joinedHead := fun row => by
      unfold passHead; simp [hph, hi]
    split <;> simp [hhead]
  · exact ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩

/-- `joinedOf` writes the report's commit as the joined head, and keeps the task's place, state and wait. -/
theorem joinedOf_fields (u : Task) (r : Report) :
    (joinedOf u r).joinedHead = r.commit ∧ (joinedOf u r).wait = u.wait ∧ (joinedOf u r).state = u.state ∧
      (joinedOf u r).«at» = u.«at» := by
  unfold joinedOf
  refine forIn_inv (fun t : Task => t.joinedHead = r.commit ∧ t.wait = u.wait ∧ t.state = u.state ∧ t.«at» = u.«at»)
    ⟨rfl, rfl, rfl, rfl⟩ ?_
  intro _ _ b hb
  dsimp only
  split
  · exact hb
  · exact hb

/-- A task that has a last implementing place implements. -/
theorem implements_of_lastImplementation {t : Task} (h : lastImplementation t ≠ 0) : implements t = true := by
  cases hi : implements t
  · exact absurd (lastImplementation_of_implements hi) h
  · rfl

/-- A task that implements is one the field does not read. -/
theorem not_reads_of_implements {b : Bool} {t : Task} (h : implements t = true) :
    ¬ Progress.JoinedHead.Reads b t := fun hr => by rw [hr.2.1] at h; exact absurd h (by decide)

/-! ### The functions that keep the tasks -/

theorem KeepsJH.emit {a x : Stepping} {f : Effect} (h : KeepsJH a x) : KeepsJH a (emit x f).2 := by
  rw [emit_eq]; exact KeepsJH.mk h rfl rfl

theorem KeepsJH.spend {a x : Stepping} {r : Report} (h : KeepsJH a x) : KeepsJH a (spend x r) :=
  KeepsJH.mk h rfl rfl

theorem KeepsJH.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsJH a x) : KeepsJH a (owe x k o) := by
  rw [owe_eq]; exact KeepsJH.mk h rfl rfl

theorem KeepsJH.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsJH a x) :
    KeepsJH a (mootOwed x m by_) := by
  rw [mootOwed_eq]; exact KeepsJH.mk h rfl rfl

theorem KeepsJH.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsJH a x) :
    KeepsJH a (closeOwed x m outcome) := by
  rw [closeOwed_eq]; exact KeepsJH.mk h rfl rfl

theorem KeepsJH.tellEnded {a x : Stepping} {n : Notice} (h : KeepsJH a x) : KeepsJH a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KeepsJH.emit h
  · exact h

theorem KeepsJH.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsJH a x) :
    KeepsJH a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsJH.mk h rfl rfl

theorem KeepsJH.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsJH a x) : KeepsJH a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsJH.mk h rfl rfl

theorem KeepsJH.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsJH a x) :
    KeepsJH a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsJH.mk h rfl rfl

theorem KeepsJH.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsJH a x) :
    KeepsJH a (removeAgentWait x i) :=
  KeepsJH.mk h rfl rfl

theorem KeepsJH.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsJH a x) :
    KeepsJH a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KeepsJH.removeAgentWait (KeepsJH.emit h)

theorem KeepsJH.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsJH a x) : KeepsJH a (setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact KeepsJH.mk h rfl rfl

theorem KeepsJH.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsJH a q) : KeepsJH a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id why
  rw [hws]
  exact KeepsJH.mk h rfl rfl

theorem KeepsJH.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsJH a x) : KeepsJH a { x with effects := oweFailedFrom x.effects «from» id why } :=
  KeepsJH.mk h rfl rfl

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
    KeepsJH a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kj_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsJH a m)
    (hk : ∀ y, KeepsJH a y → KeepsJH a (k y)) : KeepsJH a (m >>= k) := hk _ hm

theorem kjP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsJH a m)
    (hk : ∀ y, KeepsJH a y → KeepsJHP a (k y)) : KeepsJHP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem kj_pure {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (Pure.pure x : Id Stepping) := h

theorem kj_run {a : Stepping} {x : Id Stepping} (h : KeepsJH a x) : KeepsJH a (Id.run x) := h

theorem kjP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsJHP a x) : KeepsJHP a (Id.run x) := h

theorem kjP_pure {a x : Stepping} {b : Bool} (h : KeepsJH a x) :
    KeepsJHP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem kjP_mk {a x : Stepping} {b : Bool} (h : KeepsJH a x) : KeepsJHP a (b, x) := h

theorem kjP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsJHP a x)
    (hy : KeepsJHP a y) : KeepsJHP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kj_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsJH a init) (hf : ∀ x ∈ l, ∀ y, KeepsJH a y → KeepsJHStep a (f x y)) :
    KeepsJH a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kj_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsJH a init) (hf : ∀ x, ∀ y, KeepsJH a y → KeepsJHStep a (f x y)) :
    KeepsJH a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact kj_forIn h0 fun x _ y hy => hf x y hy

theorem kj_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsJH a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsJH a y.1 → KeepsJHStepM a (f x y)) :
    KeepsJH a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kj_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsJH a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsJH a y.1 → KeepsJH a (k y)) :
    KeepsJH a (m >>= k : Id Stepping) := hk _ hm

theorem kjStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsJH a x) :
    KeepsJHStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem kjStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsJH a x) :
    KeepsJHStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem kjStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsJH a y.1) :
    KeepsJHStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kjStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsJH a y.1) :
    KeepsJHStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kjStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsJH a m) (hk : ∀ y, KeepsJH a y → KeepsJHStep a (k y)) :
    KeepsJHStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem kjStep_yield {a y : Stepping} (h : KeepsJH a y) :
    KeepsJHStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kjStep_done {a y : Stepping} (h : KeepsJH a y) : KeepsJHStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kjStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsJHStep a x)
    (hy : KeepsJHStep a y) : KeepsJHStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKj_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsJH a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsJH a y.1 → OptKeepsJHStep a (f x y)) :
    OptKeepsJH a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kjP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsJH a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsJH a y.1 → KeepsJHP a (k y)) :
    KeepsJHP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKjStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsJH a x) :
    OptKeepsJHStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKjStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsJHStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKjStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsJH a o) : OptKeepsJHStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKj_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsJH a o)
    (hr : o = some r) : KeepsJHP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKj_none {a : Stepping} : OptKeepsJH a none := by
  intro r hr
  cases hr

/-! ### A list of tasks the walk reaches, where a write's stepping is not named -/

namespace JHWalk

/-- `L` keeps `a`'s task count, and each task of it is as `TaskJH` says. -/
def ListJH (a : Stepping) (L : List Task) : Prop :=
  L.length = a.s.tasks.length ∧ ∀ j, TaskJH a.s j (L.getD j default)

end JHWalk

theorem ListJH.task {a : Stepping} {L : List Task} (h : ListJH a L) (j : Nat) : TaskJH a.s j (L.getD j default) :=
  h.2 j

theorem listJH_of {a x : Stepping} (h : KeepsJH a x) : ListJH a x.s.tasks := ⟨h.2.1, h.2.2.1⟩

theorem listJH_put {a : Stepping} {L : List Task} {i : Nat} {T : Task} (h : ListJH a L) (hT : TaskJH a.s i T) :
    ListJH a (putTask L i T) := by
  refine ⟨by rw [putTask, List.length_set]; exact h.1, fun j => ?_⟩
  rw [putTask]
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < L.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact hT
    · rw [List.set_eq_of_length_le (by omega)]
      exact h.2 i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact h.2 j

theorem KeepsJH.ref_nodup {a x : Stepping} (h : KeepsJH a x) : (a.s.tasks.map (·.id)).Nodup := h.1

theorem kj_of_list {a : Stepping} {S : State} {E : List Effect} {t : Core.Time} (hN : (a.s.tasks.map (·.id)).Nodup)
    (hL : ListJH a S.tasks) (hR : RunsJH a S.runs) : KeepsJH a { s := S, effects := E, «at» := t } :=
  ⟨hN, hL.1, hL.2, hR⟩

/-! ### An event's output, read against the walk's reference -/

/-- The state of an event's output keeps `a`'s task count, each task as `TaskJH` says, its runs as `RunsJH` says. -/
def KeepsJHR (a : Stepping) (p : State × List Effect) : Prop := ListJH a p.1.tasks ∧ RunsJH a p.1.runs

theorem kjR_ite {a : Stepping} {x y : Id (State × List Effect)} {c : Prop} [Decidable c] (hx : KeepsJHR a x)
    (hy : KeepsJHR a y) : KeepsJHR a (if c then x else y) := by
  split
  · exact hx
  · exact hy

/-- A branch of an event's output, each side under its condition (`kj_step cond`: the closers may read it, as the
pull-request event's merge branch reads the merge's standing). -/
theorem kjR_iteD {a : Stepping} {x y : Id (State × List Effect)} {c : Prop} [Decidable c] (hx : c → KeepsJHR a x)
    (hy : ¬ c → KeepsJHR a y) : KeepsJHR a (if c then x else y) := by
  split
  · exact hx ‹_›
  · exact hy ‹_›

theorem kjR_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (State × List Effect)} (hm : KeepsJH a m)
    (hk : ∀ y, KeepsJH a y → KeepsJHR a (k y)) : KeepsJHR a (m >>= k : Id (State × List Effect)) := hk _ hm

theorem kjR_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id (State × List Effect)}
    (hm : KeepsJH a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsJH a y.1 → KeepsJHR a (k y)) :
    KeepsJHR a (m >>= k : Id (State × List Effect)) := hk _ hm

theorem kjR_run {a : Stepping} {x : Id (State × List Effect)} (h : KeepsJHR a x) : KeepsJHR a (Id.run x) := h

theorem kjR_pure {a : Stepping} {p : State × List Effect} (h : KeepsJHR a p) :
    KeepsJHR a (Pure.pure p : Id (State × List Effect)) := h

theorem kjR_mk {a x : Stepping} {l : List Effect} (h : KeepsJH a x) : KeepsJHR a (x.s, l) := ⟨listJH_of h, h.runs⟩

theorem kjR_same {a : Stepping} {l : List Effect} (hS : StartsJH a) : KeepsJHR a (a.s, l) :=
  ⟨⟨rfl, fun i => TaskJH.refl (hS i).1 (hS i).2⟩, fun r hr => Or.inl ⟨r, hr, rfl, rfl⟩⟩

theorem kjR_state {a : Stepping} {e : State} {l : List Effect} (h : KeepsJH a ⟨e, [], 0⟩) : KeepsJHR a (e, l) :=
  ⟨listJH_of h, h.runs⟩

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
  if pred == some ``Workflow.JHWalk.ListJH then
    let L := tgt.appArg!.consumeMData
    if L.isAppOf ``Workflow.putTask then
      evalTactic (← `(tactic| refine listJH_put ?_ ?_))
    else
      evalTactic (← `(tactic| first | (refine listJH_of ?_; assumption) | dsimp only | refine listJH_of ?_))
    return
  if pred == some ``Workflow.JHWalk.TaskJH then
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
    if hd == some ``Workflow.SettleAttest.Rejoined then
      evalTactic (← `(tactic| first
        | (refine TaskJH.headed (KeepsJH.task ?_ _) rfl rfl ?hh; case hh => assumption)
        | (refine TaskJH.rejoinBack (KeepsJH.task ?_ _) rfl rfl rfl rfl ?hle rfl; case hle => assumption)
        | (refine TaskJH.headed (ListJH.task ?_ _) rfl rfl ?hh; case hh => assumption)
        | (refine TaskJH.rejoinBack (ListJH.task ?_ _) rfl rfl rfl rfl ?hle rfl; case hle => assumption)
        | fail "kj_step: no rejoin closer"))
      return
    throwError "kj_step: no closer for {T}"
  if pred == some ``Workflow.EnterJH then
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
  unless pred == some ``Workflow.KeepsJH || pred == some ``Workflow.KeepsJHP ||
      pred == some ``Workflow.KeepsJHStep || pred == some ``Workflow.KeepsJHStepM ||
      pred == some ``Workflow.OptKeepsJH || pred == some ``Workflow.OptKeepsJHStep ||
      pred == some ``Workflow.KeepsJHR do
    throwError "kj_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar && pred != some ``Workflow.KeepsJHR then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``Workflow.KeepsJH && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| (refine KeepsJH.refl _ ?_ ?_ <;> assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.KeepsJHR then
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
  if pred == some ``Workflow.OptKeepsJH then
    evalTactic (← `(tactic| first | exact optKj_none | apply optKj_forIn))
    return
  if pred == some ``Workflow.KeepsJHStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kjStepM_done_var; assumption) | apply kjStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kjStepM_yield_var; assumption) | apply kjStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptKeepsJHStep then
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
      if pred == some ``Workflow.KeepsJH then `(tactic| first | split | apply kj_ite)
      else if pred == some ``Workflow.KeepsJHP then `(tactic| first | split | apply kjP_ite)
      else if pred == some ``Workflow.KeepsJHStep then `(tactic| first | split | apply kjStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.KeepsJHP then `(tactic| first | apply kjP_bind | apply kjP_bind_early)
        else if pred == some ``Workflow.KeepsJHStep then `(tactic| apply kjStep_bind)
        else `(tactic| first | apply kj_bind | apply kj_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kj_forIn | apply kj_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kj_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.KeepsJHP then `(tactic| apply kjP_run) else `(tactic| apply kj_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.KeepsJHStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kjStep_yield)
          | _ => `(tactic| apply kjStep_done)
        else if pred == some ``Workflow.KeepsJHP then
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
          let nm := Name.str `Workflow.KeepsJH c'.componentsRev.head!.toString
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
        let nm := Name.str `Workflow.KeepsJH c.componentsRev.head!.toString
        unless env.contains nm do throwError "kj_step: no lemma {nm}"
        let lemma := mkIdent nm
        `(tactic| apply $lemma)
    | none => throwError "kj_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsJH.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsJH a x) :
    KeepsJH a (mootAgentTask x task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' kj_step

theorem KeepsJH.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsJH a x) :
    KeepsJH a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' kj_step

theorem KeepsJH.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsJH a x) :
    KeepsJH a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' kj_step

/-- The wait for an attestation, of a task whose joined head the reference held (`HasHead`). -/
theorem KeepsJH.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsJH a x) (hH : HasHead a.s ti) :
    KeepsJH a (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' kj_step

/-- A task whose state is neither running nor ended stands out of `Unjoined`. -/
theorem not_unjoined_of_state {a : State} {T : Task} (h1 : T.state ≠ TaskRunning) (h2 : T.state ≠ TaskDone)
    (h3 : T.state ≠ TaskVerifying) : ¬ Unjoined a T := by
  rintro (⟨-, h⟩ | ⟨-, h, -⟩ | ⟨h, -, -⟩ | h | h)
  · exact h1 h
  · exact h1 h
  · exact h1 h
  · exact h2 h
  · exact h3 h

/-- A running task that waits for nothing, past place 0, stands out of `Unjoined`. -/
theorem not_unjoined_of_idle {a : State} {T : Task} (hst : T.state = TaskRunning) (hw : T.wait = "")
    (h0 : T.«at» ≠ 0) : ¬ Unjoined a T := by
  rintro (⟨h, -⟩ | ⟨h, -, -⟩ | ⟨-, -, h⟩ | h | h)
  · rw [hw] at h; exact absurd h (by decide)
  · rw [hw] at h; exact absurd h (by decide)
  · exact h0 h
  · rw [hst] at h; exact absurd h (by decide)
  · rw [hst] at h; exact absurd h (by decide)

/-- What a rejoin of the task at `ti` of `y` reads of the reference `a`: where the field reads `a`'s task there and it
has no joined head, no run of `a` of its id stands at or before the first attesting place the rejoin moves it to. -/
def RejoinOK (a y : Stepping) (ti : Nat) : Prop :=
  Reads a.s.attests (a.s.tasks.getD ti default) → (a.s.tasks.getD ti default).joinedHead = "" →
    ∀ r ∈ a.s.runs, r.task = (a.s.tasks.getD ti default).id → r.place ≤ firstAttesting (y.s.tasks.getD ti default) →
      False

theorem rejoinOK_of_hasHead {a y : Stepping} {ti : Nat} (hH : HasHead a.s ti) : RejoinOK a y ti :=
  fun hr hj => absurd hj (hH hr)

/-- The rejoin of a task (`rejoinAttester`): back at its first attesting place, running, waiting for its join; its runs
as `RejoinOK` reads them. -/
theorem KeepsJH.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsJH a x) (hG : RejoinOK a x ti) :
    KeepsJH a (rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' kj_step
  all_goals
    exact TaskJH.keepGen (KeepsJH.task h ti) rfl rfl (fun _ hnu => absurd (Or.inl ⟨rfl, rfl⟩) hnu) hG
      (fun hd => absurd ((isDone_running rfl).symm.trans hd) (by decide)) rfl

/-- The head the reference held at the index a stepping finds for a task of another, where that task stood out of
`Unjoined`. -/
theorem hasHead_of_settled {a y z : Stepping} (hz : KeepsJH a z) (hy : KeepsJH a y) {t : Task} (ht : t ∈ z.s.tasks)
    (hnu : ¬ Unjoined a.s t) : HasHead a.s (taskIndex y.s.tasks t.id).1 := by
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have hk' : z.s.tasks.getD k default = z.s.tasks[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
  rw [hy.index, ← hz.index, ← hk', Rows.taskIndex_nodup hz.nodup hk]
  exact (hz.task k).hasHead (by rw [hk']; exact hnu)

/-- A rejoin, at the index a stepping finds, of a task of another that was passed, or running and waiting for its
attestation: one stood out of `Unjoined`, the other at or past its first attesting place where it has no joined head. -/
theorem rejoinOK_of_mem {a y z : Stepping} (hz : KeepsJH a z) (hy : KeepsJH a y) {t : Task} (ht : t ∈ z.s.tasks)
    (hg : t.state = TaskPassed ∨ (t.state = TaskRunning ∧ t.wait = WaitAttestation)) :
    RejoinOK a y (taskIndex y.s.tasks t.id).1 := by
  rcases hg with hp | ⟨hst, hw⟩
  · exact rejoinOK_of_hasHead (hasHead_of_settled hz hy ht
      (not_unjoined_of_state (by rw [hp]; decide) (by rw [hp]; decide) (by rw [hp]; decide)))
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have hk' : z.s.tasks.getD k default = z.s.tasks[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
  have hidx : (taskIndex y.s.tasks z.s.tasks[k].id).1 = k := by
    rw [hy.index, ← hz.index, ← hk', Rows.taskIndex_nodup hz.nodup hk]
  rw [hidx]
  intro hr hj r hr' he hp
  have hT := hz.task k
  rw [hk'] at hT
  have hf : firstAttesting (y.s.tasks.getD k default) = firstAttesting z.s.tasks[k] :=
    firstAttesting_line ((shape_eq ((hy.task k).1.trans hT.1.symm)).2.2)
  rw [hf] at hp
  exact ((hT.2 hr).2.2.1 hj).2.1 r hr' he (Int64.le_trans hp (hT.rejoinWaiting hw hst hr hj))

/-- A done task of the reference that the field reads with no joined head has no run (`Progress.JoinedHead.DoneNoRun`),
read at an index. -/
def DoneNoRunI (a : State) : Prop :=
  ∀ i, Reads a.attests (a.tasks.getD i default) → (a.tasks.getD i default).joinedHead = "" →
    isDone (a.tasks.getD i default) = true → ∀ r ∈ a.runs, r.task ≠ (a.tasks.getD i default).id

/-- The rerun of a done task (`rerunStep`), at the index a stepping finds for a done task of another: where the field
reads it with no joined head, the reference's task was done there too (`TaskJH`), so it has no run (`DoneNoRunI`). -/
theorem rejoinOK_of_done {a y z : Stepping} (hz : KeepsJH a z) (hy : KeepsJH a y) (hD : DoneNoRunI a.s) {t : Task}
    (ht : t ∈ z.s.tasks) (hd : isDone t = true) : RejoinOK a y (taskIndex y.s.tasks t.id).1 := by
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have hk' : z.s.tasks.getD k default = z.s.tasks[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
  have hidx : (taskIndex y.s.tasks z.s.tasks[k].id).1 = k := by
    rw [hy.index, ← hz.index, ← hk', Rows.taskIndex_nodup hz.nodup hk]
  rw [hidx]
  intro hr hj r hr' he _
  have hT := hz.task k
  rw [hk'] at hT
  exact hD k hr hj (((hT.2 hr).2.2.1 hj).2.2 hd) r hr' he

theorem KeepsJH.joinCarried {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' kj_step

theorem KeepsJH.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsJH a x) :
    KeepsJH a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' kj_step

theorem KeepsJH.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsJH a x) : KeepsJH a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' kj_step

theorem KeepsJH.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KeepsJH a x) :
    KeepsJH a (tellStuckMergeState x t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' kj_step

theorem KeepsJH.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsJH a x) :
    KeepsJH a (openRound x ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' kj_step

theorem KeepsJH.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KeepsJH a x) :
    KeepsJH a (stuckRound x t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' kj_step

theorem KeepsJH.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsJH a x) (ht : TaskJH a.s ti t) (hH : HasHead a.s ti) : KeepsJH a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' kj_step
  all_goals first
    | exact TaskJH.headed ht rfl rfl hH
    | (split <;> exact TaskJH.headed ht rfl rfl hH)

theorem KeepsJH.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsJH a x) (ht : TaskJH a.s ti t) (hH : HasHead a.s ti) : KeepsJH a (awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' kj_step
  all_goals first
    | exact TaskJH.headed ht rfl rfl hH
    | exact RunsJH.map h.runs (fun _ => rfl) (fun _ => rfl)

theorem KeepsJH.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsJH a x) (ht : EnterJH a t) (hH : EnterHead a t) : KeepsJHP a (holdsStart x t mb c n) := by
  have hti : TaskJH a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  have hHi : HasHead a.s (taskIndex x.s.tasks t.id).1 := by rw [h.index]; exact hH
  show KeepsJHP a _
  ok_unfold [Workflow.holdsStart]
  repeat' kj_step
  all_goals first
    | exact hti
    | exact hHi
    | exact TaskJH.headed hti rfl rfl hHi

theorem KeepsJH.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsJH a x) (ht : EnterJH a t) (hH : EnterHead a t) : KeepsJH a (takeMerge x t step claim n) := by
  have hti : TaskJH a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  have hHi : HasHead a.s (taskIndex x.s.tasks t.id).1 := by rw [h.index]; exact hH
  ok_unfold [Workflow.takeMerge]
  repeat' kj_step
  all_goals exact TaskJH.headed hti rfl rfl hHi

theorem KeepsJH.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsJH a x) (ht : EnterJH a t) (hH : EnterHead a t) : KeepsJH a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' kj_step
  all_goals (rw [(KeepsJH.emit (KeepsJH.mootAgentTask h)).index]; exact TaskJH.headed ht rfl rfl hH)

/-- The task a stepping from `a` reads at an entered task's id carries that id. -/
theorem KeepsJH.id_at {a y : Stepping} (hy : KeepsJH a y) {t : Task} (ht : EnterJH a t) :
    (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).id = t.id := by
  have ht' : TaskJH a.s (taskIndex a.s.tasks t.id).1 t := ht
  rw [hy.index, (shape_eq (hy.task _).1).1]
  exact (shape_eq ht'.1).1.symm

/-- An index of the reference whose task carries the id of the task a stepping reads at an entered task's id: the
entered task's index, whose head the reference held. -/
theorem hasHead_of_entered {a y : Stepping} (hy : KeepsJH a y) {t : Task} (ht : EnterJH a t) (hH : EnterHead a t)
    {j : Nat} (hj : j < a.s.tasks.length)
    (he : (a.s.tasks.getD j default).id = (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).id) :
    HasHead a.s j :=
  hasHead_of_id hy.1 hH j hj (he.trans (hy.id_at ht))

set_option maxHeartbeats 1000000 in
theorem KeepsJH.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsJH a x)
    (ht : EnterJH a t) (hH : EnterHead a t) :
    KeepsJH a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  repeat' kj_step
  all_goals first
    | (guard_target =ₛ EnterJH a t; exact ht)
    | (guard_target =ₛ EnterHead a t; exact hH)
    | (refine hasHead_of_id h.1 hH _ ?_ ?_ <;> assumption)
    | (refine EnterHead.of_eq ?_ hH ?_ <;>
        (first | assumption | exact h | exact KeepsJH.forgetRunningAgent h))

set_option maxHeartbeats 1000000 in
theorem KeepsJH.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsJH a x) (ht : EnterJH a t) (hH : EnterHead a t) :
    KeepsJH a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' kj_step
  all_goals first
    | (guard_target =ₛ EnterJH a t; exact ht)
    | (guard_target =ₛ EnterHead a t; exact hH)
    | (refine hasHead_of_id h.1 hH _ ?_ ?_ <;> assumption)
    | (refine hasHead_of_entered (KeepsJH.holdsStart (mb := movedBack) (c := carried) (n := ended)
        (KeepsJH.forgetRunningAgent (task := t.id) h) ht hH) ht hH ?_ ?_ <;> assumption)
    | exact KeepsJH.fresh_id (KeepsJH.holdsStart (KeepsJH.forgetRunningAgent h) ht hH) t.id
    | exact EnterHead.fresh_id (KeepsJH.holdsStart (KeepsJH.forgetRunningAgent h) ht hH) hH
    | (refine EnterHead.of_eq ?_ hH ?_ <;>
        (first | assumption | exact KeepsJH.holdsStart (KeepsJH.forgetRunningAgent h) ht hH | exact h))

theorem kj_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsJH a init) (hf : ∀ y t, KeepsJH a y → KeepsJH a (f y t)) : KeepsJH a (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ h0)

/-- One pass of the settle's finish makes only a passed task done (`SettleAttest.finishPass_eq`, `finished`): it makes
no task passed. -/
theorem KeepsJH.finishPass {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (finishPass x) := by
  have hT : KeepsJH a (SettleAttest.roundTells x) := by
    unfold SettleAttest.roundTells
    refine kj_foldl h fun y t hy => ?_
    split
    · exact hy
    · exact kj_foldl hy fun z e hz => by
        split
        · exact KeepsJH.tellInputHead hz
        · exact hz
  have hR : KeepsJH a (SettleAttest.roundReads x.s (SettleAttest.roundTells x)) := by
    unfold SettleAttest.roundReads
    refine kj_foldl hT fun y t hy => ?_
    split
    · exact hy
    · exact KeepsJH.queueAttestationRead hy
  rw [SettleAttest.finishPass_eq]
  unfold SettleAttest.roundWritten SettleAttest.roundOf
  refine ⟨h.1, by simp [h.2.1], fun i => ?_, ?_⟩
  · dsimp only
    have hx := h.task i
    by_cases hi : i < x.s.tasks.length
    · rw [SettleAttest.getD_map_task _ _ hi]
      unfold SettleAttest.finished
      split
      · rename_i hc
        exact TaskJH.headed hx rfl rfl (hx.hasHead (not_unjoined_of_state (by rw [hc.1]; decide)
          (by rw [hc.1]; decide) (by rw [hc.1]; decide)))
      · exact hx
    · have e1 : (x.s.tasks.map (SettleAttest.finished { x.s with tasks := x.s.tasks })).getD i default =
          x.s.tasks.getD i default := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_map]
        rw [List.getElem?_eq_none (by omega)]
        rfl
      rw [e1]
      exact hx
  · first | exact hR.runs | exact h.runs

theorem KeepsJH.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsJH a x → KeepsJH a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KeepsJH.finishPass h
    dsimp only
    split
    · exact h1
    · exact KeepsJH.finishRounds h1

theorem KeepsJH.finishAttested {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (finishAttested x) :=
  KeepsJH.finishRounds h

/-- The merge's gate: the finish, then the read of its task where that task is not on main
(`SettleAttest.mergeAttested_reads`). -/
theorem KeepsJH.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsJH a x) :
    KeepsJHP a (mergeAttested x ti) := by
  show KeepsJH a (Workflow.mergeAttested x ti).2
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact KeepsJH.finishAttested h
  · exact KeepsJH.queueAttestationRead (KeepsJH.finishAttested h)

/-- `passAttested`'s second part, through its closed form (`SettleFrame.passGate_eq`): of a task whose joined head the
reference held, as it moves the task out of its wait. -/
theorem KeepsJH.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsJH a x)
    (ht : TaskJH a.s j t) (hH : HasHead a.s j) : KeepsJH a (SettleFrame.passGate x j ls t ch).2 := by
  have hP : KeepsJH a { x with s.tasks := putTask x.s.tasks j t } := KeepsJH.put h rfl rfl ht
  have hM : KeepsJH a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 :=
    KeepsJH.mergeAttested hP
  rw [SettleFrame.passGate_eq]
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact KeepsJH.waitAttestation hM hH
    · split
      · exact KeepsJH.put hM rfl rfl (TaskJH.headed (hM.task j) rfl rfl hH)
      · exact hM
  · split
    · exact KeepsJH.put h rfl rfl (TaskJH.headed ht rfl rfl hH)
    · exact h

/-- The record of a pass keeps the walk at the task: where the field reads the task, it keeps its joined head, wait,
state and place (`passRecorded_jh`). -/
theorem passRecorded_taskJH {a x : Stepping} (h : KeepsJH a x) (ti : Nat) :
    TaskJH a.s ti (SettleFrame.passRecorded x ti).1 := by
  have hx := h.task ti
  by_cases hr : Progress.JoinedHead.Reads a.s.attests (a.s.tasks.getD ti default)
  · have hR' := (reads_shape hx.1).2 hr
    obtain ⟨hj, hw, hat, hji, -⟩ := passRecorded_jh x ti hR'.2.1 hR'.2.2
    exact TaskJH.congr hx (passRecorded_shape x ti) hj hw (SettleFrame.passRecorded_state x ti) hat hji
  · exact TaskJH.unread hx (passRecorded_shape x ti) hr

theorem KeepsJH.passAttested {a x : Stepping} {ti : Nat} (h : KeepsJH a x) (hH : HasHead a.s ti) :
    KeepsJHP a (passAttested x ti) := by
  show KeepsJH a (Workflow.passAttested x ti).2
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  exact KeepsJH.passGate h (passRecorded_taskJH h ti) hH

theorem KeepsJH.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsJH a x) (hH : HasHead a.s ti) : KeepsJH a (moveOn x ti c n w) := by
  have hp : KeepsJH a (Workflow.passAttested x ti).2 := KeepsJH.passAttested h hH
  ok_unfold [Workflow.moveOn]
  repeat' kj_step
  all_goals first
    | exact hH
    | (rename_i hc
       by_cases hti : ti < (Workflow.passAttested x ti).2.s.tasks.length
       · first
           | exact EnterJH.headed (KeepsJH.fresh_at hp hti) rfl rfl (EnterHead.fresh_at hp hti hH)
           | exact EnterHead.fresh_at hp hti hH
       · exfalso
         rw [getD_default_of_le (by omega)] at hc
         exact hc (by decide))

/-- A review entered again: its task written with its wait ended, then entered. -/
theorem KeepsJH.reenterReview {a x : Stepping} {ti : Nat} (h : KeepsJH a x) (hH : HasHead a.s ti) :
    KeepsJH a (reenterReview x ti) := by
  by_cases hc : taskIndex x.s.tasks (x.s.tasks.getD ti default).id = (ti, true) ∧
      (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase = Reviewing
  · rw [SettleFrame.reenterReview_of_index x ti hc.1 hc.2]
    have hti : ti < x.s.tasks.length := by
      have := SettleFrame.taskIndex_bound (l := x.s.tasks) (id := (x.s.tasks.getD ti default).id) (by rw [hc.1])
      rwa [hc.1] at this
    have hput : KeepsJH a
        { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with wait := "" } } :=
      KeepsJH.put h rfl rfl (TaskJH.headed (h.task ti) rfl rfl hH)
    exact KeepsJH.enter hput (EnterJH.headed (KeepsJH.fresh_at h hti) rfl rfl (EnterHead.fresh_at h hti hH))
      (EnterHead.fresh_at h hti hH)
  · rw [SettleFrame.reenterReview_of_not x ti hc]
    exact h

/-- No head is asked of a task that implements: the field does not read it. -/
theorem hasHead_of_implements {a x : Stepping} (h : KeepsJH a x) {i : Nat}
    (himp : implements (x.s.tasks.getD i default) = true) : HasHead a.s i :=
  fun hr => absurd ((reads_shape (h.task i).1).2 hr) (not_reads_of_implements himp)

/-- The input `id` returned (`returnedInput`) where it has a last implementing place: a task that implements, which the
field does not read. -/
theorem returned_taskJH {a p : Stepping} (h : KeepsJH a p) {id : String}
    (h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0) :
    TaskJH a.s (taskIndex p.s.tasks id).1 (returnedInput p.s id) ∧
      HasHead a.s (taskIndex p.s.tasks id).1 := by
  have hH := hasHead_of_implements h (implements_of_lastImplementation h0)
  exact ⟨TaskJH.headed (h.task _) rfl rfl hH, hH⟩

/-- One failed input's return: its task written running at its last implementation step, then entered. -/
theorem KeepsJH.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KeepsJH a p) : KeepsJH a (returnInputStep p t row carried id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · rename_i hc
    have h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0 := by
      simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hc
      exact hc.2
    obtain ⟨hT, hH⟩ := returned_taskJH h h0
    have hput : KeepsJH a
        { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } :=
      KeepsJH.put h rfl rfl hT
    have hE : EnterJH a (returnedInput p.s id) := by
      show TaskJH a.s (taskIndex a.s.tasks (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id).1 _
      rw [← h.index, Rows.taskIndex_getD_self p.s.tasks id]; exact hT
    have hEH : EnterHead a (returnedInput p.s id) := by
      show HasHead a.s (taskIndex a.s.tasks (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id).1
      rw [← h.index, Rows.taskIndex_getD_self p.s.tasks id]; exact hH
    exact KeepsJH.markAgentWait (KeepsJH.oweFailedFrom (KeepsJH.enter hput hE hEH))

/-- The settle's return of a task that has a last implementing place: written running there, then entered. -/
theorem KeepsJH.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsJH a p)
    (h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0) :
    KeepsJH a (returnMoved p id why) := by
  unfold Workflow.returnMoved
  dsimp only
  obtain ⟨hT, hH⟩ := returned_taskJH h h0
  have hput : KeepsJH a
      { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } :=
    KeepsJH.put h rfl rfl hT
  have hE : EnterJH a (returnedInput p.s id) := by
    show TaskJH a.s (taskIndex a.s.tasks (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id).1 _
    rw [← h.index, Rows.taskIndex_getD_self p.s.tasks id]; exact hT
  have hEH : EnterHead a (returnedInput p.s id) := by
    show HasHead a.s (taskIndex a.s.tasks (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id).1
    rw [← h.index, Rows.taskIndex_getD_self p.s.tasks id]; exact hH
  exact KeepsJH.markAgentWait (KeepsJH.oweFailedFrom (KeepsJH.enter hput hE hEH))

/-- The settle's last pass returns or rejoins tasks. -/
theorem KeepsJH.returnLacking {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact kj_forIn h fun t ht p hp => by
      show KeepsJH a (lackingStep x.s t p)
      unfold lackingStep
      split
      · rename_i hcond
        have h0 : lastImplementation (lackingTask p t) ≠ 0 := by
          simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hcond
          exact hcond.2
        exact KeepsJH.returnMoved hp h0
      · split
        · rename_i hru
          have hg : t.state = TaskPassed ∨ (t.state = TaskRunning ∧ t.wait = WaitAttestation) := by
            unfold rejoinsUnread at hru
            simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at hru
            rcases hru.1.1.2 with hp' | ⟨⟨hr', hw'⟩, -⟩
            · exact Or.inl hp'
            · exact Or.inr ⟨hr', hw'⟩
          exact KeepsJH.rejoinAttester hp (rejoinOK_of_mem h hp ht hg)
        · exact hp

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`), of a reviewer's
task whose joined head the reference held. -/
theorem KeepsJH.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsJH a x) (hH : HasHead a.s ti) :
    KeepsJHP a (returnAttested x ti c) := by
  show KeepsJH a (Workflow.returnAttested x ti c).2
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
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
  rw [returnAttested_input_trace x ti c ha himp hins hf', returnInputTrace_loop]
  refine forIn_inv (KeepsJH a) ?_ fun _ _ p hp => KeepsJH.returnInputStep hp
  unfold failedTells
  exact forIn_inv (KeepsJH a) (KeepsJH.waitAttestation h hH) fun _ _ p hp => KeepsJH.tellInputHead hp

theorem KeepsJH.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsJH a x) (hti : ti < x.s.tasks.length) (hH : HasHead a.s ti) :
    KeepsJH a (returnWork x ti rt c reason n w) := by
  have hr : KeepsJH a (Workflow.returnAttested x ti c).2 := KeepsJH.returnAttested h hH
  have hti' : ti < (Workflow.returnAttested x ti c).2.s.tasks.length := by rw [hr.2.1, ← h.2.1]; exact hti
  ok_unfold [Workflow.returnWork]
  repeat' kj_step
  all_goals first
    | exact hH
    | exact EnterJH.headed (KeepsJH.fresh_at hr hti') rfl rfl (EnterHead.fresh_at hr hti' hH)
    | exact EnterHead.fresh_at hr hti' hH

/-- A ready join that reads an id holds an input, and each input it holds names a head. -/
theorem joinInputs_heads (tasks : List Task) (t : Task) (h : (joinInputs tasks t).2 = true) (hn : joinIds tasks t ≠ []) :
    (joinInputs tasks t).1 ≠ [] ∧ ∀ x ∈ (joinInputs tasks t).1, x.head ≠ "" := by
  have hl : 0 < (joinIds tasks t).length := by
    obtain ⟨x, hx⟩ := List.exists_mem_of_ne_nil _ hn
    exact List.length_pos_of_mem hx
  unfold joinInputs at h ⊢
  dsimp only at h ⊢
  generalize hr : forIn (m := Id) (joinIds tasks t)
    ((none : Option (List Input × Bool)), ([] : List Input)) _ = r at h ⊢
  have hput : ∀ (l : List Input) (v : Input), (∀ x ∈ l, x.head ≠ "") → v.head ≠ "" →
      putInput l v ≠ [] ∧ ∀ x ∈ putInput l v, x.head ≠ "" := fun l v hl' hv =>
    ⟨List.ne_nil_of_mem (mem_put_self l v _), fun x hx => by
      rcases Workflow.mem_put hx with hx | rfl
      · exact hl' x hx
      · exact hv⟩
  have key := StaleEvidenceOnce.forIn_eq_early hr
    (fun n b => b.1 = none ∧ (∀ x ∈ b.2, x.head ≠ "") ∧ (0 < n → b.2 ≠ []))
    (fun b => b.1 = some ([], false)) ⟨rfl, fun x hx => absurd hx (List.not_mem_nil), fun h0 => absurd h0 (by omega)⟩
    (by
      intro n _ b hb
      obtain ⟨-, hb2, -⟩ := hb
      split
      · exact Or.inr ⟨_, rfl, rfl⟩
      · rename_i hc
        have hp : (taskOf tasks ((joinIds tasks t).getD n default)).1.passedHead ≠ "" := by
          simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hc
          exact hc.2
        obtain ⟨p1, p2⟩ := hput b.2 ⟨(joinIds tasks t).getD n default, _⟩ hb2 hp
        split
        · rename_i hw
          have hj : (taskOf tasks ((joinIds tasks t).getD n default)).1.joinedHead ≠ "" := by
            simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hw
            exact hw.1.2
          obtain ⟨q1, q2⟩ := hput _ ⟨"work:" ++ (joinIds tasks t).getD n default, _⟩ p2 hj
          exact Or.inl ⟨_, rfl, rfl, q2, fun _ => q1⟩
        · exact Or.inl ⟨_, rfl, rfl, p2, fun _ => p1⟩)
  obtain ⟨o, acc⟩ := r
  rcases key with hq | ⟨hp1, hp2, hp3⟩
  · dsimp only at hq
    subst hq
    exact absurd h (by simp [Id.run])
  · dsimp only at hp1 hp2 hp3
    subst hp1
    exact ⟨hp3 hl, hp2⟩

/-- No input sits at any key of an empty list of inputs. -/
theorem headOf_nil (k : String) : headOf [] k = "" := by
  unfold headOf
  rfl

/-- A join that reads an id is current on a task only where the task holds a head: a joined head, or joined inputs. -/
theorem joinedCurrent_head {tasks : List Task} {t : Task} (h : joinedCurrent tasks t = true)
    (hn : joinIds tasks t ≠ []) (hj : t.joinedHead = "") (hi : t.joinedInputs = []) : False := by
  obtain ⟨hr, hall⟩ := OwnHeadRead.joinedCurrent_spec h
  obtain ⟨hne, hh⟩ := joinInputs_heads tasks t hr hn
  obtain ⟨x, hx⟩ := List.exists_mem_of_ne_nil _ hne
  rcases hall x hx with he | he
  · exact hh x hx (by rw [← he, hj])
  · rw [hi, headOf_nil] at he
    exact hh x hx he.symm

/-- The guard of `settlePass` that lets a task through to its move: it implements, or its join is current. -/
theorem guard_current {t : Task} {L : List Task} {u r o : Bool}
    (h : ¬(!implements t && (u || r || !joinedCurrent L t || o)) = true) :
    implements t = true ∨ joinedCurrent L t = true := by
  cases hi : implements t
  · cases hc : joinedCurrent L t
    · simp [hi, hc] at h
    · exact Or.inr rfl
  · exact Or.inl rfl

/-- An input a task that implements nothing attests is an implementation input not carried unmerged
(`VersionRules.attested_not_carried`). -/
theorem mem_attested_impl {s : State} {T : Task} {p : Int64} {id : String} (himp : implements T = false)
    (h : id ∈ attestedInputs s T p) :
    id ∈ implementationInputs s.tasks T ∧ (taskOf s.tasks id).1.endedUnmerged = false := by
  refine ⟨?_, VersionRules.attested_not_carried s T p id himp h⟩
  unfold attestedInputs at h
  split at h
  · simp at h
  · generalize hst : stepAt T p = st at h
    obtain ⟨step, ok⟩ := st
    dsimp only at h
    split at h
    · simp at h
    · simp only [himp, Bool.false_eq_true, ↓reduceIte, List.mem_filter, Bool.not_eq_true'] at h
      exact h.1

/-- A task that implements nothing and attests an input at a place reads it in its join, over any tasks of the same
shapes: an attested input is not carried unmerged, which is all `joinIds` skips. -/
theorem joinIds_of_attested {s : State} {L : List Task} (hL : L.map shape = s.tasks.map shape) {T : Task} {p : Int64}
    (himp : implements T = false) (h : attestedInputs s T p ≠ []) : joinIds L T ≠ [] := by
  obtain ⟨id, hid⟩ := List.exists_mem_of_ne_nil _ h
  obtain ⟨him, hun⟩ := mem_attested_impl himp hid
  have hsh := (taskOf_shape hL id).2
  have hun' : (taskOf L id).1.endedUnmerged = false := by
    have e : (taskOf L id).1.endedUnmerged = (taskOf s.tasks id).1.endedUnmerged := by
      have := congrArg (fun v : String × List String × List LineStep × Bool => v.2.2.2) hsh
      simpa [shape] using this
    rw [e]; exact hun
  have hmem : id ∈ joinIds L T := by
    unfold joinIds
    refine List.mem_filter.2 ⟨List.mem_append_right _ ?_, ?_⟩
    · rw [implementationInputs_shape hL (htu := rfl)]; exact him
    · simp [carriedUnmerged, hun']
  exact List.ne_nil_of_mem hmem

/-- The head the reference held at the index of a task of a stepping the walk reaches, running and waiting for its
attestation, where the task implements or its join is current: a task the field reads implements nothing, and with no
joined head it stands in `Unjoined` attesting an input, which its join reads, while it holds no joined inputs
(`RefJH`), so no join of its needs is current on it (`joinedCurrent_head`). -/
theorem hasHead_of_current {a y z : Stepping} (hz : KeepsJH a z) (hy : KeepsJH a y) {t : Task} (ht : t ∈ z.s.tasks)
    (hc : implements t = true ∨ joinedCurrent z.s.tasks t = true)
    (hw : t.state = TaskRunning ∧ t.wait = WaitAttestation) :
    HasHead a.s (taskIndex y.s.tasks t.id).1 := by
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have hk' : z.s.tasks.getD k default = z.s.tasks[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
  rw [hy.index, ← hz.index, ← hk', Rows.taskIndex_nodup hz.nodup hk]
  intro hr hj
  have hT := hz.task k
  obtain ⟨h1, h2, h3, h4⟩ := hT.2 hr
  have himp : implements (z.s.tasks.getD k default) = false := by
    rw [implements_shape hT.1]; exact hr.2.1
  have hU : Unjoined a.s (z.s.tasks.getD k default) := Classical.byContradiction fun hU => h1 hU hj
  rw [hk'] at hU himp
  rcases hc with hi | hc
  · rw [himp] at hi; exact absurd hi (by decide)
  rcases hU with ⟨hw', -⟩ | ⟨-, -, -, hai⟩ | ⟨-, hw', -⟩ | hd | hd
  · rw [hw.2] at hw'; exact absurd hw' (by decide)
  · refine joinedCurrent_head hc (joinIds_of_attested hz.shapes himp hai) ?_ ?_
    · rw [← hk']; exact h2.1 hj
    · rw [← hk', (h3 hj).1]; exact h4.1 hj
  · rw [hw.2] at hw'; exact absurd hw' (by decide)
  · rw [hw.1] at hd; exact absurd hd (by decide)
  · rw [hw.1] at hd; exact absurd hd (by decide)

theorem KeepsJH.releaseHeldRetro {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' kj_step
  all_goals
    rename_i ti y hy hc _ _
    have hs : (y.s.tasks.getD ti default).state = TaskHeldForChildren := by
      simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Classical.not_not] at hc
      exact hc.2
    have hHT : HasHead a.s ti := (hy.task ti).hasHead
      (not_unjoined_of_state (by rw [hs]; decide) (by rw [hs]; decide) (by rw [hs]; decide))
    by_cases hti : ti < y.s.tasks.length
    · first
        | exact hHT
        | exact EnterJH.headed (KeepsJH.fresh_at hy hti) rfl rfl (EnterHead.fresh_at hy hti hHT)
        | exact EnterHead.fresh_at hy hti hHT
        | exact TaskJH.headed (hy.task ti) rfl rfl hHT
    · exfalso
      rw [getD_default_of_le (by omega)] at hs
      exact absurd hs (by decide)

/-- The guard of the pass's first rejoin (a stale join, `settlePass`): the task is passed, or runs at a step past place 0
waiting for nothing. -/
theorem rejoinGuard1 {a : State} {t : Task} {r o : Bool}
    (h : (!implements t && r && (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      o && t.«at» != 0) = true) : ¬ Unjoined a t := by
  simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at h
  rcases h.1.1.2 with hp | ⟨⟨hr, hw⟩, -⟩
  · exact not_unjoined_of_state (by rw [hp]; decide) (by rw [hp]; decide) (by rw [hp]; decide)
  · exact not_unjoined_of_idle hr hw h.2

/-- The guard the pass reads before its second rejoin (`settlePass`): the task runs and waits for its attestation. -/
theorem rejoinGuard2 {t : Task} {r k : Bool}
    (h : ¬(t.state != TaskRunning || t.wait != WaitAttestation || !r || !k) = true) :
    t.state = TaskRunning ∧ t.wait = WaitAttestation := by
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Classical.not_not] at h
  exact ⟨h.1.1.1, h.1.1.2⟩

/-- The guard the pass reads before the move of a waiting task (`settlePass`): it runs and waits for its attestation. -/
theorem waitGuard {t : Task} {r k : Bool}
    (h : ¬(t.state != TaskRunning || t.wait != WaitAttestation || !r || !k) = true) :
    t.state = TaskRunning ∧ t.wait = WaitAttestation :=
  rejoinGuard2 h

theorem KeepsJH.settlePass {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (settlePass x) := by
  have hF : KeepsJH a (Workflow.finishAttested x) := KeepsJH.finishAttested h
  ok_unfold [Workflow.settlePass]
  repeat' kj_step
  all_goals first
    | exact hasHead_of_current hF ‹_› ‹_› (guard_current (by assumption)) (waitGuard (by assumption))
    | exact rejoinOK_of_hasHead (hasHead_of_settled hF ‹_› ‹_› (rejoinGuard1 (by assumption)))
    | exact rejoinOK_of_mem hF ‹_› ‹_› (Or.inr (rejoinGuard2 (by assumption)))

theorem kj_foldl_mem {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsJH a init) (hf : ∀ y t, t ∈ l → KeepsJH a y → KeepsJH a (f y t)) : KeepsJH a (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ (by simp) h0) fun y u hu hy => hf y u (by simp [hu]) hy

/-- A rerun that takes no task leaves the stepping. -/
theorem rerunDone_same {s0 : State} (l : List Task) (h : ∀ t ∈ l, rerunsDone s0 t = false) (y : Stepping) :
    l.foldl (rerunStep s0) y = y := by
  induction l generalizing y with
  | nil => rfl
  | cons t l ih =>
    rw [List.foldl_cons]
    have e : rerunStep s0 y t = y := by unfold rerunStep; simp [h t (by simp)]
    rw [e]
    exact ih (fun u hu => h u (by simp [hu])) y

theorem rerunDone_id {y : Stepping} (h : ∀ t ∈ y.s.tasks, rerunsDone y.s t = false) : rerunDone y = y := by
  unfold Workflow.rerunDone
  split
  · rfl
  · exact rerunDone_same _ h y

/-- The rerun of the done attesters: out of the workflow or in an ended state it takes none; else each done task it
rejoins that the field reads with no joined head has no run (`DoneNoRun`). -/
theorem KeepsJH.rerunDone {a x : Stepping} (h : KeepsJH a x)
    (hB : x.s.outOfWorkflow = true ∨ Progress.Heads.EndedState x.s ∨ DoneNoRunI a.s) : KeepsJH a (rerunDone x) := by
  rcases hB with ho | hE | hD
  · rw [rerunDone_id fun t _ => by simp [rerunsDone, ho]]; exact h
  · rw [rerunDone_id fun t _ => Progress.Heads.rerunsDone_ended hE t]; exact h
  · unfold Workflow.rerunDone
    split
    · exact h
    · refine kj_foldl_mem h fun y t ht hy => ?_
      unfold rerunStep
      split
      · rename_i hc
        have hd : isDone t = true := by
          simp only [rerunsDone, Bool.and_eq_true, beq_iff_eq] at hc
          unfold isDone
          rw [hc.1.1.1.1.1.1]
          decide
        exact KeepsJH.rejoinAttester hy (rejoinOK_of_done h hy hD ht hd)
      · exact hy

/-- The settle of the attestations, its pass (the rerun of the done attesters, then `settlePass`) repeated until a pass
changes nothing, as each pass: out of the workflow or in an ended state the rerun takes no task, and a pass keeps
either; else the reference's done tasks with no joined head have no run (`DoneNoRun`). -/
theorem KeepsJH.settleAttestations {a x : Stepping} (h : KeepsJH a x)
    (hB : x.s.outOfWorkflow = true ∨ Progress.Heads.EndedState x.s ∨ DoneNoRunI a.s) :
    KeepsJH a (settleAttestations x) := by
  refine (SettleRepeat.settle_inv
    (fun y => KeepsJH a y ∧ (y.s.outOfWorkflow = true ∨ Progress.Heads.EndedState y.s ∨ DoneNoRunI a.s))
    (fun y hy => ?_) x ⟨h, hB⟩).1
  obtain ⟨hk, hb⟩ := hy
  unfold settlePassDone
  rcases hb with ho | hE | hD
  · rw [rerunDone_id fun t _ => by simp [rerunsDone, ho]]
    exact ⟨KeepsJH.settlePass hk, Or.inl (Ow.settlePass (O := true) ho)⟩
  · rw [rerunDone_id fun t _ => Progress.Heads.rerunsDone_ended hE t]
    obtain ⟨h1, h2⟩ := Progress.Heads.settlePass_ended hE
    exact ⟨KeepsJH.settlePass hk, Or.inr (Or.inl (Progress.Heads.ended_of_eq hE h1 h2))⟩
  · exact ⟨KeepsJH.settlePass (KeepsJH.rerunDone hk (Or.inr (Or.inr hD))), Or.inr (Or.inr hD)⟩

theorem KeepsJH.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsJH a x) : KeepsJH a (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' kj_step

theorem KeepsJH.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsJH a x) :
    KeepsJH a (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' kj_step

/-- The end of a merge run whose task's own pull request merged into another issue's branch writes no task. -/
theorem KeepsJH.endMergeRun {a x : Stepping} {r : OpenRun} (h : KeepsJH a x) : KeepsJH a (endMergeRun x r) := by
  ok_unfold [Workflow.endMergeRun]
  repeat' kj_step

/-- The guard of `atMergePull`'s entry: the task runs and waits for nothing. -/
theorem enter_cond {t : Task} {o : Bool} (hc : (o && t.state == TaskRunning && t.wait == "") = true) :
    t.state = TaskRunning ∧ t.wait = "" := by
  simp only [Bool.and_eq_true, beq_iff_eq] at hc
  exact ⟨hc.1.2, hc.2⟩

/-- A task's own pull request at its merge ends the merge run, tells the merger, or enters the task (`enter`) where it
runs and waits for nothing, so its joined head was held where it enters it. -/
theorem KeepsJH.atMergePull {a x : Stepping} {t : Task} {pr : PullRequest} (h : KeepsJH a x) (ht : EnterJH a t)
    (hH : t.state = TaskRunning → t.wait = "" → EnterHead a t) : KeepsJH a (atMergePull x t pr) := by
  ok_unfold [Workflow.atMergePull]
  repeat' kj_step
  all_goals first
    | exact ht
    | exact hH (enter_cond (by assumption)).1 (enter_cond (by assumption)).2

/-! ### The writers of evidence and the review round -/

/-- A stepping that keeps the tasks and the runs of one the walk reaches. -/
theorem KeepsJH.of_tasks {a x y : Stepping} (h : KeepsJH a x) (ht : y.s.tasks = x.s.tasks)
    (hr : y.s.runs = x.s.runs) : KeepsJH a y :=
  ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i, by rw [hr]; exact h.runs⟩

theorem KeepsJH.rejectedAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsJH a x) :
    KeepsJHP a (Workflow.rejectedAttestation x t row) := by
  obtain ⟨⟨-, he⟩, -⟩ := rejectedAttestation_shape x t row
  show KeepsJH a (Workflow.rejectedAttestation x t row).2
  exact KeepsJH.of_tasks h (by rw [he]) (by rw [he])

theorem KeepsJH.approveAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsJH a x) :
    KeepsJHP a (Workflow.approveAttestation x t row) := by
  obtain ⟨⟨-, he⟩, -⟩ := approveAttestation_shape x t row
  show KeepsJH a (Workflow.approveAttestation x t row).2
  exact KeepsJH.of_tasks h (by rw [he]) (by rw [he])

theorem KeepsJH.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KeepsJH a x) :
    KeepsJH a (Workflow.tellRejection x t row other) := by
  obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape x t row other
  exact KeepsJH.of_tasks h (by rw [hs]) (by rw [hs])

/-- A reviewer's round: its approval or rejection writes evidence alone, then the move or the return keeps the walk; a
stuck round writes no task. Of a reviewer's task whose joined head the reference held. -/
theorem KeepsJH.settleRound {a x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsJH a x) (hti : ti < x.s.tasks.length)
    (hH : HasHead a.s ti) : KeepsJH a (settleRound x ti row before at' c n w) := by
  unfold Workflow.settleRound
  dsimp only
  generalize hrr : reviewRound x.s (x.s.tasks.getD ti default) row at' = rr
  have hR : KeepsJH a (Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsJH.rejectedAttestation h
  have hA : KeepsJH a (Workflow.approveAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsJH.approveAttestation h
  have hti' : ti < (Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks.length := by
    rw [hR.2.1, ← h.2.1]; exact hti
  generalize Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR hti' ⊢
  generalize Workflow.approveAttestation x (x.s.tasks.getD ti default) row = P at hA ⊢
  by_cases c1 : (rr.outcome == RoundOutcome.roundRejected) = true
  · rw [ite_eq_left c1]
    by_cases c2 : (!R.1) = true
    · rw [ite_eq_left c2]
      refine KeepsJH.openRound ?_
      obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape R.2 (x.s.tasks.getD ti default) row rr.other
      exact KeepsJH.of_tasks hR (by simp only [Id.run_pure, hs]) (by simp only [Id.run_pure, hs])
    · rw [ite_eq_right c2]; exact KeepsJH.returnWork hR hti' hH
  · rw [ite_eq_right c1]
    by_cases c3 : (rr.outcome == RoundOutcome.roundApproved) = true
    · rw [ite_eq_left c3]
      by_cases c4 : (!P.1) = true
      · rw [ite_eq_left c4]; exact KeepsJH.openRound hA
      · rw [ite_eq_right c4]; exact KeepsJH.moveOn hA hH
    · rw [ite_eq_right c3]
      repeat' first
        | exact KeepsJH.openRound (KeepsJH.tellStuckMergeState h)
        | exact KeepsJH.openRound (KeepsJH.stuckRound h)
        | exact KeepsJH.openRound h
        | kj_step

/-! ### A taken report, before the settle (`afterTaken`, `Proofs.lean`) -/

/-- No step place stands in the default task's line, which is empty. -/
theorem isStepPlace_default (p : Int64) : isStepPlace (default : Task) p = false := by
  have h := stepAt_nil (t := (default : Task)) (p := p) rfl
  unfold isStepPlace
  generalize stepAt (default : Task) p = q at h ⊢
  rcases q with ⟨st, ok⟩
  dsimp only at h ⊢
  rw [h]
  rfl

/-- Each task of a state that keeps `JoinedHeadKept` keeps the field, and one it reads with no joined head has no
joined inputs, so the walk starts there; past the tasks the default task stands, which the field does not read. -/
theorem startsJH_of_kept {s : State} (hK : Progress.JoinedHead.JoinedHeadKept s) (E : List Effect) (t : Core.Time) :
    StartsJH { s, effects := E, «at» := t } := by
  intro i
  by_cases hi : i < s.tasks.length
  · have hm : s.tasks.getD i default ∈ s.tasks := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
      exact List.getElem_mem hi
    refine ⟨hK.2.2.1 _ hm, fun hr => ⟨⟨fun hj => hK.2.2.2.1 _ hm hr hj, hK.1 _ hm hr.2.1⟩,
      fun hj r hr' he hp => hK.2.1 r hr' _ hm he.symm hp hr hj⟩⟩
  · have hnr : ¬ Reads s.attests (s.tasks.getD i default) := by
      rw [getD_default_of_le (by omega)]
      rintro ⟨-, -, ⟨p, hp⟩, -⟩
      rw [isStepPlace_default] at hp
      exact absurd hp (by decide)
    exact ⟨fun hr => absurd hr hnr, fun hr => absurd hr hnr⟩

/-- The report's task, running at a step whose phase the report is current at, has a joined head where the field reads
it: the report is of that step's role (`ReportOfStep`) and of a run (`ReportServing`: a report serving no run names a
task the state holds, which `Serves` refuses), so it names that step's run (`ReportFresh`), and a task with a run has a
joined head (`RunJ`). -/
theorem hasHead_report {s : State} {r : Report} (hK : Progress.JoinedHead.JoinedHeadKept s) (hT : Taken s r)
    (hR : SelfCovStep.ReportOK s r) (hc : Case.current s r = true) (hst : (Case.task s r).state = TaskRunning)
    (hok : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true) : HasHead s (Case.index s r) := by
  have hrp : reportedPhase s r (standing (Case.task s r)) = standing (Case.task s r) := by
    have h := hc
    simp only [Case.current, Bool.and_eq_true, beq_iff_eq] at h
    exact h.1
  have hrole : (stepAt (Case.task s r) (Case.task s r).«at»).1.role = r.role := hR.ofStep hst hok hrp
  have hserv : r.serving ≠ 0 := by
    intro h0
    rcases hT.1.1.1.1.2 with ⟨-, hnf⟩ | ⟨hne, -⟩
    · rw [hR.serving h0] at hnf
      exact absurd hnf (by decide)
    · exact hne h0
  obtain ⟨hlt, hid⟩ := taskIndex_found_proof hT.1.1.1.2.2.1
  have hmem : Case.task s r ∈ s.tasks := by
    show s.tasks.getD (taskIndex s.tasks (scopeTask s r)).1 default ∈ s.tasks
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlt, Option.getD_some]
    exact List.getElem_mem hlt
  have hrun := (hR.fresh hserv _ hmem hid hst hrole).1
  obtain ⟨hin, htask, hpl, -⟩ := (ProgressReport.entryRun_spec s.runs _ _ _).2 hrun
  exact fun hr => hK.2.1 _ hin _ hmem htask.symm (by rw [hpl]; exact Int64.le_refl _) hr

theorem KeepsJH.readStep {a x : Stepping} {s : State} {t : Core.Time} {r : Report} (h : KeepsJH a x) :
    KeepsJH a (Workflow.readStep s t r x) := by
  unfold Workflow.readStep
  split
  · exact KeepsJH.emit h
  · exact h

theorem KeepsJH.rateStep {a x : Stepping} {s : State} {t : Core.Time} {r : Report} (h : KeepsJH a x) :
    KeepsJH a (Workflow.rateStep s t r x) := by
  unfold Workflow.rateStep
  split
  · exact KeepsJH.emit h
  · exact h

theorem KeepsJH.stepTaken {a : Stepping} {s : State} {t : Core.Time} {r : Report}
    (h : KeepsJH a (Workflow.takenSt s t r)) : KeepsJH a (Workflow.stepTaken s t r) := by
  unfold Workflow.stepTaken
  dsimp only
  split
  · exact KeepsJH.mk h rfl rfl
  · exact h

/-- **A taken report's stepping before the settle keeps the walk from rule 17's taking** (`afterTaken`, anchored at
`takenSt`, which writes the report's commit as a joined head): it moves only its own task, and only where that task
runs at a step the report is current at (`standing_run`), where the task has a joined head (`hasHead_report`), which
the taking keeps (`hHb`). -/
theorem keepsJH_afterTaken {s : State} {t : Core.Time} {r : Report} (hK : Progress.JoinedHead.JoinedHeadKept s)
    (hT : Taken s r) (hR : SelfCovStep.ReportOK s r) (hNb : ((Workflow.takenSt s t r).s.tasks.map (·.id)).Nodup)
    (hSb : StartsJH (Workflow.takenSt s t r)) (hlen : (Workflow.takenSt s t r).s.tasks.length = s.tasks.length)
    (hHb : HasHead s (Case.index s r) → HasHead (Workflow.takenSt s t r).s (Case.index s r)) :
    KeepsJH (Workflow.takenSt s t r) (Workflow.afterTaken s t r) := by
  have hx := KeepsJH.refl (Workflow.takenSt s t r) hNb hSb
  have hti := Progress.Heads.taken_index hT
  have hpass : (Case.task s r).state ≠ TaskPassed := hT.1.1.1.2.2.2
  have hti' : Case.index s r < (Workflow.takenSt s t r).s.tasks.length := by rw [hlen]; exact hti
  have hH : ∀ P : Phase, Case.stands s r = P → P ≠ Admitted → P ≠ Held → P ≠ AwaitingChildren → P ≠ Verifying →
      P ≠ Done → Case.current s r = true → HasHead (Workflow.takenSt s t r).s (Case.index s r) :=
    fun P hP h1 h2 h3 h4 h5 hc =>
    have hs := Progress.Heads.standing_run hP hpass h1 h2 h3 h4 h5
    hHb (hasHead_report hK hT hR hc hs.1 hs.2.1)
  cases hc : Case.current s r with
  | false =>
    rw [afterTaken_left hc]
    dsimp only
    have hm : KeepsJH (Workflow.takenSt s t r)
        (if (r.role == Merger && Case.stands s r == Verifying && s.mergerOwed) = true then
          mergerCompleted { Workflow.takenSt s t r with s.mergerOwed := false } r (Case.entry s r)
        else Workflow.takenSt s t r) :=
      kj_ite (KeepsJH.mergerCompleted (KeepsJH.mk hx rfl rfl)) hx
    exact kj_ite (KeepsJH.emit hm) hm
  | true =>
  cases hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r with
  | true =>
    rw [afterTaken_late hc hl]
    dsimp only
    have hm := KeepsJH.tellLateReview (ti := Case.index s r) (entry := (reportedRun s r).1.entry)
      (c := carried s t r) (row := completedRow s t r) hx
    exact kj_ite (KeepsJH.emit hm) hm
  | false =>
  by_cases hp : (Case.stands s r == Planning || Case.stands s r == Retro) = true
  · rw [afterTaken_planning hc hl hp]
    have hP : Case.stands s r = Planning ∨ Case.stands s r = Retro := by
      simpa only [Bool.or_eq_true, beq_iff_eq] using hp
    have hHT : HasHead (Workflow.takenSt s t r).s (Case.index s r) := by
      rcases hP with h | h
      · exact hH _ h (by decide) (by decide) (by decide) (by decide) (by decide) hc
      · exact hH _ h (by decide) (by decide) (by decide) (by decide) (by decide) hc
    exact KeepsJH.readStep (KeepsJH.rateStep (KeepsJH.moveOn hx hHT))
  have hp' := Bool.eq_false_iff.mpr hp
  by_cases hi : (Case.stands s r == Implementing) = true
  · rw [afterTaken_implementing hc hl hp' hi]
    have hHT : HasHead (Workflow.takenSt s t r).s (Case.index s r) :=
      hH _ (by simpa only [beq_iff_eq] using hi) (by decide) (by decide) (by decide) (by decide) (by decide) hc
    exact KeepsJH.readStep (KeepsJH.rateStep (kj_ite (KeepsJH.tellPullRequestAtAnotherHead hx)
      (kj_ite (KeepsJH.moveOn hx hHT) hx)))
  have hi' := Bool.eq_false_iff.mpr hi
  by_cases ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true
  · rw [afterTaken_testing hc hl hp' hi' ht]
    have hHT : HasHead (Workflow.takenSt s t r).s (Case.index s r) := by
      have hP : Case.stands s r = Testing ∨ Case.stands s r = StepPhase := by
        simpa only [Bool.or_eq_true, beq_iff_eq] using ht
      rcases hP with h | h
      · exact hH _ h (by decide) (by decide) (by decide) (by decide) (by decide) hc
      · exact hH _ h (by decide) (by decide) (by decide) (by decide) (by decide) hc
    have hxs : KeepsJH (Workflow.takenSt s t r) (Workflow.stepTaken s t r) := KeepsJH.stepTaken hx
    have hti'' : Case.index s r < (Workflow.stepTaken s t r).s.tasks.length := by rw [hxs.2.1]; exact hti'
    exact KeepsJH.readStep (KeepsJH.rateStep
      (kj_ite (KeepsJH.moveOn hxs hHT) (kj_ite (KeepsJH.returnWork hxs hti'' hHT) hxs)))
  have ht' := Bool.eq_false_iff.mpr ht
  by_cases hv : (Case.stands s r == Reviewing) = true
  · rw [afterTaken_reviewing hc hl hp' hi' ht' hv]
    have hHT : HasHead (Workflow.takenSt s t r).s (Case.index s r) :=
      hH _ (by simpa only [beq_iff_eq] using hv) (by decide) (by decide) (by decide) (by decide) (by decide) hc
    exact KeepsJH.readStep (KeepsJH.rateStep (KeepsJH.settleRound hx hti' hHT))
  · rw [afterTaken_other hc hl hp' hi' ht' (Bool.eq_false_iff.mpr hv)]
    exact KeepsJH.readStep (KeepsJH.rateStep hx)

/-! ### The engine's review functions (`ReviewHandler.lean`) -/

theorem KeepsJH.engineTell {a st : Stepping} {e : Effect} (h : KeepsJH a st) : KeepsJH a (Workflow.engineTell st e) :=
  KeepsJH.of_tasks h rfl rfl

/-- The core's records the engine puts back as they were before (`keepCore`): the runs are `b`'s. -/
theorem KeepsJH.keepCore {a b x : Stepping} (hb : KeepsJH a b) (h : KeepsJH a x) :
    KeepsJH a (Workflow.keepCore b x) :=
  ⟨h.1, h.2.1, h.2.2.1, hb.2.2.2⟩

theorem KeepsJH.arrived {a st : Stepping} (h : KeepsJH a st) : KeepsJH a (Workflow.arrived st) :=
  KeepsJH.of_tasks h rfl rfl

theorem KeepsJH.seeReview {a st : Stepping} {v : ReviewFact} (h : KeepsJH a st) :
    KeepsJH a (Workflow.seeReview st v) := by
  unfold Workflow.seeReview
  split
  · exact KeepsJH.of_tasks h rfl rfl
  · exact h

/-- A place where a task attests an input is on a plan that attests. -/
theorem attests_of_attested {s : State} {t : Task} {p : Int64} (h : attestedInputs s t p ≠ []) : s.attests = true := by
  unfold attestedInputs at h
  cases ha : s.attests
  · simp [ha] at h
  · rfl

/-- An input a task of a stepping the walk reaches attests, the reference's task of its shape attests too, where the
reference's plan attests: the attested inputs read the plan's attests and the tasks' shapes alone. -/
theorem attested_of_keeps {a st : Stepping} (h : KeepsJH a st) (hr : a.s.attests = true) {T T' : Task}
    (hsh : shape T' = shape T) {p : Int64} (hA : attestedInputs st.s T p ≠ []) : attestedInputs a.s T' p ≠ [] := by
  rw [attestedInputs_shape (hr.trans (attests_of_attested hA).symm) h.shapes.symm hsh p]
  exact hA

/-- The engine's wait for an attestation keeps the task's state: a task out of `Unjoined` stays out of it with its
joined head, and one in it (running, or ended) stays in it, at or past its first attesting place where it runs, attesting
an input there. -/
theorem KeepsJH.engineWait {a st : Stepping} {ti : Nat} (h : KeepsJH a st)
    (hf : HasHead a.s ti ∨ firstAttesting (st.s.tasks.getD ti default) ≤ (st.s.tasks.getD ti default).«at» ∧
      attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ []) :
    KeepsJH a (Workflow.engineWait st ti) := by
  unfold Workflow.engineWait
  dsimp only
  split
  · exact h
  · refine KeepsJH.put h rfl rfl ?_
    have hT := h.task ti
    rcases hf with hH | ⟨hf, hai⟩
    · exact hT.headed rfl rfl hH
    · refine hT.keep rfl rfl (fun hr hnu => (hT.2 hr).1 fun hU => hnu ?_) (fun hd => hd) rfl rfl
      have hai' := attested_of_keeps h hr.1 (T' := { st.s.tasks.getD ti default with wait := WaitAttestation }) rfl hai
      rcases hU with ⟨-, hs⟩ | ⟨-, hs, -⟩ | ⟨hs, -, -⟩ | hs | hs
      · exact Or.inr (Or.inl ⟨rfl, hs, hf, hai'⟩)
      · exact Or.inr (Or.inl ⟨rfl, hs, hf, hai'⟩)
      · exact Or.inr (Or.inl ⟨rfl, hs, hf, hai'⟩)
      · exact Or.inr (Or.inr (Or.inr (Or.inl hs)))
      · exact Or.inr (Or.inr (Or.inr (Or.inr hs)))

/-- The engine's entry at a task's place: the rows and links it writes, and the merge's take of the task (verifying),
of a task whose joined head the reference held. -/
theorem KeepsJH.engineEnter {a st : Stepping} {ti : Nat} (h : KeepsJH a st) (hH : HasHead a.s ti) :
    KeepsJH a (Workflow.engineEnter st ti) := by
  ok_unfold [Workflow.engineEnter]
  repeat' kj_step
  all_goals exact TaskJH.headed (KeepsJH.task h ti) rfl rfl hH

theorem KeepsJH.engineTellStuckMergeState {a st : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : KeepsJH a st) : KeepsJH a (Workflow.engineTellStuckMergeState st t row r said) := by
  ok_unfold [Workflow.engineTellStuckMergeState]
  repeat' kj_step

theorem KeepsJH.engineStuckRound {a st : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : KeepsJH a st) : KeepsJH a (Workflow.engineStuckRound st t row before r answered said) := by
  ok_unfold [Workflow.engineStuckRound]
  repeat' kj_step

theorem KeepsJH.engineRejectionReturnsWork {a st : Stepping} {t : Task} {row : Row} {failed : List String}
    {other : Nat} (h : KeepsJH a st) : KeepsJHP a (Workflow.engineRejectionReturnsWork st t row failed other) := by
  show KeepsJHP a _
  ok_unfold [Workflow.engineRejectionReturnsWork]
  repeat' kj_step

theorem KeepsJH.engineRejectedAttestation {a st : Stepping} {t : Task} {row : Row} {other : Nat}
    (h : KeepsJH a st) : KeepsJHP a (Workflow.engineRejectedAttestation st t row other) := by
  show KeepsJHP a _
  ok_unfold [Workflow.engineRejectedAttestation]
  repeat' kj_step
  all_goals first
    | exact KeepsJH.engineRejectionReturnsWork ‹_›
    | skip

/-- A loop whose counter rises by one at each element reads, at each element, the element at the counter's offset. -/
theorem forIn_counter {α : Type} (P : Stepping × Nat → Prop)
    (f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat))) :
    ∀ (L : List α) (base : Nat) (p : Stepping × Nat), p.2 = base → P p →
      (∀ k (hk : k < L.length) q, q.2 = base + k → P q →
        ∃ q', f L[k] q = pure (ForInStep.yield q') ∧ q'.2 = q.2 + 1 ∧ P q') →
      P (Id.run (forIn L p f))
  | [], _, _, _, hp, _ => hp
  | x :: L, base, p, hb, hp, hf => by
    obtain ⟨q', hq, h2, hP⟩ := hf 0 (by simp) p (by simp [hb]) hp
    simp only [List.getElem_cons_zero] at hq
    rw [List.forIn_cons, hq]
    exact forIn_counter P f L (base + 1) q' (by rw [h2, hb]) hP fun k hk q hq2 hPq => by
      obtain ⟨q'', h1, h2', h3⟩ := hf (k + 1) (by simp; omega) q (by rw [hq2]; omega) hPq
      exact ⟨q'', by simpa using h1, h2', h3⟩

/-- One round of the engine's finish makes only a passed task done, at the place its loop counts it at: it tells the
attested heads, which write no task, and a passed task stood out of `Unjoined`, so its head was held. -/
theorem KeepsJH.engineFinishPass {a st : Stepping} (h : KeepsJH a st) : KeepsJH a (Workflow.engineFinishPass st) := by
  unfold Workflow.engineFinishPass
  dsimp only [Id.run, bind, pure]
  refine (forIn_counter (fun p => KeepsJH a p.1 ∧
      ∀ j, p.2 ≤ j → p.1.s.tasks.getD j default = st.s.tasks.getD j default) _ st.s.tasks 0 _ rfl ⟨?_, ?_⟩ ?_).1
  · refine forIn_inv (KeepsJH a) h ?_
    intro t _ b hb
    split
    · exact hb
    · refine forIn_inv (KeepsJH a) hb ?_
      intro e _ c hc
      split
      · exact KeepsJH.keepCore hc (KeepsJH.tellInputHead hc)
      · exact hc
  · intro j _
    congr 1
    refine forIn_inv (fun b : Stepping => b.s.tasks = st.s.tasks) rfl ?_
    intro t _ b hb
    split
    · exact hb
    · refine forIn_inv (fun c : Stepping => c.s.tasks = st.s.tasks) hb ?_
      intro e _ c hc
      split
      · show (Workflow.tellInputHead c _ _ _ _).s.tasks = _
        rw [tellInputHead_tasks]
        exact hc
      · exact hc
  · rintro k hk ⟨x, i⟩ hi ⟨hK, hsuf⟩
    simp only [Nat.zero_add] at hi
    subst i
    dsimp only
    split
    · exact ⟨_, rfl, rfl, hK, fun j hj => hsuf j (by omega)⟩
    · rename_i hpass
      split
      · exact ⟨_, rfl, rfl, hK, fun j hj => hsuf j (by omega)⟩
      · refine ⟨_, rfl, rfl, ?_, fun j hj => ?_⟩
        · have hd : x.s.tasks.getD k default = st.s.tasks[k] := by
            rw [hsuf k (Nat.le_refl k), List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
          have hst : (x.s.tasks.getD k default).state = TaskPassed := by
            rw [hd]
            simpa using hpass
          refine KeepsJH.put hK rfl rfl (TaskJH.headed (hK.task k) rfl rfl ((hK.task k).hasHead ?_))
          exact not_unjoined_of_state (by rw [hst]; decide) (by rw [hst]; decide) (by rw [hst]; decide)
        · show (putTask x.s.tasks k _).getD j default = _
          rw [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (by omega), ← List.getD_eq_getElem?_getD]
          exact hsuf j (by omega)

theorem KeepsJH.engineFinishRounds {a : Stepping} :
    ∀ (n : Nat) {st : Stepping}, KeepsJH a st → KeepsJH a (Workflow.engineFinishRounds n st)
  | 0, _, h => h
  | n + 1, st, h => by
    unfold Workflow.engineFinishRounds
    dsimp only
    split
    · exact KeepsJH.engineFinishPass h
    · exact KeepsJH.engineFinishRounds n (KeepsJH.engineFinishPass h)

theorem KeepsJH.engineFinishAttested {a st : Stepping} (h : KeepsJH a st) :
    KeepsJH a (Workflow.engineFinishAttested st) :=
  KeepsJH.engineFinishRounds _ h

theorem KeepsJH.engineMergeAttested {a st : Stepping} {ti : Nat} (h : KeepsJH a st) :
    KeepsJHP a (Workflow.engineMergeAttested st ti) := by
  show KeepsJHP a _
  ok_unfold [Workflow.engineMergeAttested]
  repeat' kj_step
  all_goals first | exact KeepsJH.engineFinishAttested ‹_› | skip

/-- The rejoin of an attester whose own work is on main writes its task running (`SettleAttest.Rejoined`) and a
join (`engineRejoinAttester`), or, where it implements or its first attesting place is off its line, the wait for its
attestation: its runs as `RejoinOK` reads them, its first attesting place on its line where it implements nothing. -/
theorem KeepsJH.engineRejoinAttester {a st : Stepping} {ti : Nat} (h : KeepsJH a st) (hR : RejoinOK a st ti)
    (hok : implements (st.s.tasks.getD ti default) = true ∨
      (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 = true) :
    KeepsJH a (Workflow.engineRejoinAttester st ti) := by
  unfold Workflow.engineRejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · rename_i hc
    refine KeepsJH.engineWait h (Or.inl ?_)
    rcases hok with hi | hk
    · exact hasHead_of_implements h hi
    · simp only [Bool.or_eq_true, Bool.not_eq_true'] at hc
      rcases hc with hi | hk'
      · exact hasHead_of_implements h hi
      · rw [hk] at hk'; exact absurd hk' (by decide)
  · refine KeepsJH.arrived (KeepsJH.engineTell (KeepsJH.put h rfl rfl ?_))
    exact TaskJH.keepGen (KeepsJH.task h ti) rfl rfl (fun _ hnu => absurd (Or.inl ⟨rfl, rfl⟩) hnu) hR
      (fun hd => absurd ((isDone_running rfl).symm.trans hd) (by decide)) rfl

/-! ### The engine's moves, which may err (`Option`) -/

namespace JHWalk

/-- Every result of an `Option` computation meets `I`. -/
def Opt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem opt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (pure a) := by
  intro x hx
  cases hx
  exact h

theorem opt_some {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (some a) := by
  intro x hx
  cases hx
  exact h

theorem opt_failure {α : Type} {I : α → Prop} : Opt I (failure : Option α) := by
  intro x hx
  cases hx

theorem opt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : Opt J m) (hk : ∀ a, J a → Opt I (k a)) : Opt I (m >>= k) := by
  intro x hx
  cases hm' : m with
  | none => rw [hm'] at hx; cases hx
  | some a => rw [hm'] at hx; exact hk a (hm a hm') x hx

theorem opt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : Opt I a)
    (hb : Opt I b) : Opt I (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- A loop in `Option` keeps an invariant each pass keeps, whether the pass goes on or stops. -/
theorem opt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → Opt (fun r => I r.value) (f a b)) : Opt I (forIn l init f) := by
  induction l generalizing init with
  | nil => exact opt_pure h0
  | cons a l ih =>
    rw [List.forIn_cons]
    refine opt_bind (hf a List.mem_cons_self init h0) fun r hr => ?_
    cases r with
    | done b => exact opt_pure hr
    | yield b => exact ih b hr fun a' ha' => hf a' (List.mem_cons_of_mem _ ha')

/-- A pass that errs (`failure`) has no result. -/
theorem opt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : Opt I ((failure : Option α) >>= k) :=
  opt_bind (J := fun _ => False) opt_failure fun _ hf => hf.elim

/-- A bind whose first part meets the invariant of the whole, as each engine move does. -/
theorem opt_bind_same {α : Type} {I : α → Prop} {m : Option α} {k : α → Option α} (hm : Opt I m)
    (hk : ∀ a, I a → Opt I (k a)) : Opt I (m >>= k) :=
  opt_bind hm hk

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
    JHWalk.Opt (KeepsJH a) (some (Workflow.engineMergeAttested st ti) >>= k) :=
  JHWalk.opt_bind (JHWalk.opt_some (KeepsJH.engineMergeAttested (ti := ti) h)) hk

set_option maxHeartbeats 1000000 in
/-- The engine's move on, at an approval's head (`hrow`, `Heads.engineReviewRound_approved`): its head recorded, not
empty, its gate, and the move past its line (`doneState`) or to its next place. -/
theorem KeepsJH.engineMoveOn {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsJH a st) (hH : HasHead a.s ti)
    (hrow : row.decision.head ≠ "") : JHWalk.Opt (KeepsJH a) (Workflow.engineMoveOn st ti row) := by
  have hd : decisionHeld row.decision = true := by unfold decisionHeld; simp [hrow]
  have hhe : (row.decision.head == "") = false := by simpa using hrow
  unfold Workflow.engineMoveOn
  dsimp only
  simp only [hd, ↓reduceIte, hhe, Bool.false_and, Bool.false_eq_true]
  repeat' (first
    | exact JHWalk.opt_failure
    | exact JHWalk.opt_failure_bind
    | with_reducible apply JHWalk.opt_ite
    | with_reducible apply JHWalk.opt_pure
    | refine optKj_gate_bind ?_ fun _ _ => ?_
    | split)
  all_goals (try dsimp only [ForInStep.value])
  all_goals (repeat' (first
    | assumption
    | exact Or.inl hH
    | exact TaskJH.newHeadH (KeepsJH.task h ti) rfl hH hrow
    | exact h.runs
    | kj_step))

/-- An attested input of a task of `s` implements: an implementation input of a task that implements nothing does
(`mem_implementationInputs_implements`), and a task that implements attests itself alone. -/
theorem implements_of_attested {s : State} {t : Task} {p : Int64} {id : String} (hN : (s.tasks.map (·.id)).Nodup)
    (ht : implements t = true → ∃ ti < s.tasks.length, s.tasks.getD ti default = t) (h : id ∈ attestedInputs s t p) :
    implements (taskOf s.tasks id).1 = true := by
  unfold attestedInputs at h
  split at h
  · exact absurd h List.not_mem_nil
  · dsimp only at h
    split at h
    · exact absurd h List.not_mem_nil
    · split at h
      · rename_i himp
        split at h
        · exact absurd h List.not_mem_nil
        · rw [List.mem_singleton] at h
          subst h
          obtain ⟨ti, hti, rfl⟩ := ht himp
          rw [Progress.Heads.taskOf_of_mem hN (Rows.getD_mem hti)]
          exact himp
      · exact RejoinMono.mem_implementationInputs_implements (List.mem_filter.1 h).1

/-- The head the reference held at an index the walk finds for an id whose task implements: the field reads no task
that implements. -/
theorem hasHead_of_implementsAt {a x b : Stepping} (hx : KeepsJH a x) (hb : KeepsJH a b) {id : String}
    (himp : implements (taskOf x.s.tasks id).1 = true) : HasHead a.s (taskIndex b.s.tasks id).1 := by
  intro hr _
  rw [hb.index] at hr
  have hR := hr.2.1
  have e : taskOf x.s.tasks id = if (taskIndex x.s.tasks id).2 then
      (x.s.tasks.getD (taskIndex x.s.tasks id).1 default, true) else (default, false) := rfl
  rw [e, hx.index] at himp
  split at himp
  · have hsh := (hx.task (taskIndex a.s.tasks id).1).1
    rw [implements_shape hsh, hR] at himp
    exact absurd himp (by decide)
  · exact absurd himp (by decide)

/-- `stepAt` reads the line alone. -/
theorem stepAt_line {u v : Task} (h : u.line = v.line) (p : Int64) : stepAt u p = stepAt v p := by
  unfold stepAt; rw [h]

/-- A place at which a step stands has a line of at least one step. -/
theorem line_pos_of_ok {t : Task} {p : Int64} (hok : (stepAt t p).2 = true) : 0 < t.line.length := by
  obtain ⟨h1, h2⟩ := SelfCovStep.stepAt_ok hok
  refine Classical.byContradiction fun hl => ?_
  have h0 : t.line.length = 0 := by omega
  rw [h0] at h2
  apply h2
  have := mt (Int64.lt_iff_toInt_lt.2) h1
  have e1 : (1 : Int64).toInt = 1 := by decide
  have e0 : (Int64.ofNat 0).toInt = 0 := by decide
  show Int64.ofNat 0 < p
  rw [Int64.lt_iff_toInt_lt, e0]
  omega

/-- The first attesting place of a line of at least one and fewer than `2 ^ 62` steps stands on the line. -/
theorem firstAttesting_on {t : Task} (hpos : 0 < t.line.length) (hN : t.line.length < 2 ^ 62) :
    (stepAt t (firstAttesting t)).2 = true := by
  rcases Progress.Heads.firstAttesting_spec t with h | ⟨j, hj, -, h⟩
  · rw [h, (by decide : (1 : Int64) = Int64.ofNat (0 + 1)), Rows.stepAt_place t hpos hN]
  · rw [h, Rows.stepAt_place t hj hN]

/-- The engine's return of an attester's failed inputs: each returned input implements, so the field reads none of
them; the attester, which attests a failed input at its place, so stands at or past its first attesting place, waits
for its attestation (`engineWait`) or is rejoined (`engineRejoinAttester`) there. -/
theorem KeepsJH.engineReturnAttested {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsJH a st)
    (hLn : (st.s.tasks.getD ti default).line.length < 2 ^ 62) :
    JHWalk.Opt (KeepsJH a) (Workflow.engineReturnAttested st ti row) := by
  unfold Workflow.engineReturnAttested
  dsimp only
  split
  · exact JHWalk.opt_failure_bind
  rename_i hne
  have hne' : failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at» row.role).1.entry ≠ [] :=
    fun h0 => hne (by rw [h0]; rfl)
  obtain ⟨id0, hid0⟩ := List.exists_mem_of_ne_nil _ hne'
  have hAtt := List.ne_nil_of_mem (failedInputs_mem _ _ _ _ id0 hid0)
  have hfa := firstAttesting_le_attested hAtt hLn
  have hpos := line_pos_of_ok (attested_ok hAtt).1
  refine JHWalk.opt_bind (J := KeepsJH a) (JHWalk.opt_forIn _ _ _ (KeepsJH a) ?_ fun id _ b hb =>
    JHWalk.opt_pure (KeepsJH.keepCore hb (KeepsJH.tellInputHead hb))) fun y hy => ?_
  · split
    · exact h
    · exact KeepsJH.engineWait h (Or.inr ⟨hfa, hAtt⟩)
  refine JHWalk.opt_bind (J := KeepsJH a)
    (JHWalk.opt_forIn _ _ _ (KeepsJH a) hy fun id hid b hb => ?_) fun z hz => ?_
  · have hH : HasHead a.s (taskIndex b.s.tasks id).1 := by
      refine hasHead_of_implementsAt h hb (implements_of_attested h.nodup (fun himp => ?_)
        (failedInputs_mem _ _ _ _ id hid))
      by_cases hti : ti < st.s.tasks.length
      · exact ⟨ti, hti, rfl⟩
      · rw [getD_default_of_le (by omega)] at himp
        exact absurd himp (by decide)
    opt_kj
  · have hl : (z.s.tasks.getD ti default).line = (st.s.tasks.getD ti default).line :=
      (shape_eq ((hz.task ti).1.trans (h.task ti).1.symm)).2.2
    split
    · refine JHWalk.opt_pure (KeepsJH.engineRejoinAttester hz (fun hr hj r hr' he hp => ?_) (Or.inr ?_))
      · rw [firstAttesting_line hl] at hp
        exact (((h.task ti).2 hr).2.2.1 hj).2.1 r hr' he (Int64.le_trans hp hfa)
      · rw [stepAt_line hl, firstAttesting_line hl]
        exact firstAttesting_on hpos hLn
    · exact JHWalk.opt_pure hz

/-- The review handler's gate on the task at `ti` (its contract `AttestsAnInput`): on a plan that attests, it implements
nothing and attests an input at its place. -/
def RevAttests (st : Stepping) (ti : Nat) : Prop :=
  st.s.attests = true ∧ implements (st.s.tasks.getD ti default) = false ∧
    attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ []

/-- The return of the work: an attester that attests an input returns through the attestation wait
(`engineReturnAttested`); any other task goes back to a step, which needs its joined head. -/
theorem KeepsJH.engineReturnWork {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsJH a st)
    (hLn : (st.s.tasks.getD ti default).line.length < 2 ^ 62)
    (hG : HasHead a.s ti ∨ RevAttests st ti) : JHWalk.Opt (KeepsJH a) (Workflow.engineReturnWork st ti row) := by
  unfold Workflow.engineReturnWork
  dsimp only
  split
  · exact KeepsJH.engineReturnAttested h hLn
  · rename_i hc
    have hH : HasHead a.s ti := hG.resolve_right fun ⟨h1, h2, h3⟩ => hc (by
      simp only [h1, h2, Bool.not_false, Bool.true_and, decide_eq_true_eq]
      exact List.length_pos_iff.mpr h3)
    opt_kj

/-- The rejection writes no task and keeps the plan (`Heads.rj_frame`), so the gate holds after it. -/
theorem revAttests_rej {st : Stepping} {ti : Nat} {t : Task} {row : Row} {o : Nat} (h : RevAttests st ti) :
    RevAttests (engineRejectedAttestation st t row o).2 ti := by
  obtain ⟨ht, ha⟩ := Progress.Heads.rj_frame st t row o
  unfold RevAttests attestedInputs at h ⊢
  rw [ht, ha]
  exact h

/-- The rejection keeps the tasks (`Heads.rj_frame`), so each line's length. -/
theorem lineB_rej {st : Stepping} {ti : Nat} {t : Task} {row : Row} {o : Nat}
    (h : (st.s.tasks.getD ti default).line.length < 2 ^ 62) :
    ((engineRejectedAttestation st t row o).2.s.tasks.getD ti default).line.length < 2 ^ 62 := by
  rw [(Progress.Heads.rj_frame st t row o).1]; exact h

/-- Where the task waits and attests an input, the approval answers not ready (`approveAttestation`'s wait refusal). -/
theorem approve_waits {st : Stepping} {t : Task} {row : Row} (hw : t.wait ≠ "")
    (hin : attestedInputs st.s t t.«at» ≠ []) : (approveAttestation st t row).1 = false := by
  unfold approveAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · rename_i h0
    exact absurd (List.eq_nil_of_length_eq_zero (by simpa using h0)) hin
  · split
    · rfl
    · rename_i hc
      simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, not_or, Classical.not_not] at hc
      exact absurd hc.2 hw

/-- A task done or verifying stands at no open review round (`reviewRoundOpen`): it stands done or verifying, and runs
no step. -/
theorem roundOpen_ended {t : Task} (h : t.state = TaskDone ∨ t.state = TaskVerifying) : reviewRoundOpen t = false := by
  unfold reviewRoundOpen engineReviewerRunsAt engineStanding enginePhaseAt
  generalize stepAt t t.«at» = q
  rcases q with ⟨st, ok⟩
  rcases h with h | h <;> rw [h] <;> simp (config := { decide := true })

/-- The engine's settle of a review round: its rejection and approval write evidence alone, then the return or the
move keeps the walk, of a task whose joined head the reference held, or one the gate holds of (`RevAttests`) that
waits (no approval moves it, and its rejection returns through its attestation wait), or one that ended (no round). -/
theorem KeepsJH.engineSettleReview {a st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : KeepsJH a st) (hLn : (st.s.tasks.getD ti default).line.length < 2 ^ 62)
    (hG : HasHead a.s ti ∨ (RevAttests st ti ∧ (st.s.tasks.getD ti default).wait ≠ "") ∨
      (st.s.tasks.getD ti default).state = TaskDone ∨ (st.s.tasks.getD ti default).state = TaskVerifying) :
    JHWalk.Opt (KeepsJH a) (Workflow.engineSettleReview st ti row before said answered) := by
  rcases hG with hH | ⟨hR, hw⟩ | hend
  · unfold Workflow.engineSettleReview
    dsimp only
    split
    · opt_kj [(KeepsJH.engineReturnWork · hLn (Or.inl hH)), (KeepsJH.engineReturnWork · (lineB_rej hLn) (Or.inl hH))]
    · split
      · rename_i _ hap
        have hrow := (Progress.Heads.engineReviewRound_approved (by simpa using hap)).2
        opt_kj [(KeepsJH.engineMoveOn · hH hrow)]
      · opt_kj
  · have hrf := approve_waits (row := row) hw hR.2.2
    unfold Workflow.engineSettleReview
    dsimp only
    simp only [hrf, Bool.not_false, ↓reduceIte]
    opt_kj [(KeepsJH.engineReturnWork · (lineB_rej hLn) (Or.inr (revAttests_rej hR))),
      (KeepsJH.engineReturnWork · hLn (Or.inr hR))]
  · rw [Progress.Heads.engineSettleReview_closed (roundOpen_ended hend)]
    intro y hy
    cases hy
    exact h

end Workflow
