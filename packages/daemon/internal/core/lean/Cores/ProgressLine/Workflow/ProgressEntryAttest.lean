import Cores.ProgressLine.Workflow.ProgressEntry

namespace ProgressLine
open _root_.Workflow

/-!
# What the attestation functions keep of the invariant within a fact

INFRA-6532. The `Attest.lean` functions a move runs (`queueAttestationRead`, `tellInputHead`, `finishAttested`,
`mergeAttested`, `waitAttestation`, `passAttested`), each with what it keeps of `InvAt` (`ProgressEntry.Keeps`) and
`Grows`.

- The read and the tells only emit effects and write the tells told: they keep every field the invariant reads (`Fr`).
- `finishAttested` makes passed tasks done with no wait: a done task carries all it must, and a passed task has no
  occupant (`Occupants` names only a task that runs).
- `mergeAttested` finishes attestations, then asks the ancestry read only for a task off main, whatever the gate
  answers (`SettleAttest.mergeAttested_reads`).
- `waitAttestation` withdraws the starts owed at the task's place and role, forgets its occupant and makes it wait for
  its attestation: where it runs at a step, the plan attests and it merges if it implements, it is carried.
- `passAttested` leaves its task waiting for its attestation (held: carried), or waiting for nothing at its place (not
  held: the task's own pair exempt, since an idle task may carry nothing yet).
-/

namespace Workflow.ProgressEntry

open Workflow Progress

set_option linter.unusedSimpArgs false

/-! ## The read and the tells -/

theorem fr_queueAttestationRead (st : Stepping) (s : State) (t : Task) : Fr st (queueAttestationRead st s t) := by sorry

theorem fr_tellInputHead (st : Stepping) (input source verdict head : String) :
    Fr st (tellInputHead st input source verdict head) := by sorry

/-! ## A relation the parts of `finishAttested` keep -/

/-- `b` grows from `a`, keeps every invariant `a` keeps (whatever starts are exempt), and keeps the plan's attesting. -/
def AttestKR (a b : Stepping) : Prop := Grows a b ∧ (∀ P, Keeps P a → Keeps P b) ∧ b.s.attests = a.s.attests

theorem AttestKR.refl (a : Stepping) : AttestKR a a := by sorry

theorem AttestKR.trans {a b c : Stepping} (h1 : AttestKR a b) (h2 : AttestKR b c) : AttestKR a c := by sorry

theorem Fr.attestKR {a b : Stepping} (h : Fr a b) : AttestKR a b := by sorry

/-- A done task that waits for nothing carries all `Carried` asks. -/
theorem carried_doneTask (s : State) (u : Task) (hs : u.state = TaskDone) (hw : u.wait = "") : Carried s u := by sorry

/-- `finishAttested`'s write: the passed task at `i` made done, waiting for nothing. -/
theorem doneTask_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) (hp : (st.s.tasks.getD i default).state = TaskPassed) :
    Keeps P
      { st with
        s.tasks := putTask st.s.tasks i { st.s.tasks.getD i default with state := TaskDone, wait := "" } } := by sorry

theorem attestKR_doneTask (st : Stepping) {i : Nat} (hi : i < st.s.tasks.length)
    (hp : (st.s.tasks.getD i default).state = TaskPassed) :
    AttestKR st
      { st with
        s.tasks := putTask st.s.tasks i { st.s.tasks.getD i default with state := TaskDone, wait := "" } } := by sorry

/-! ## `finishAttested` -/

theorem start_of_fr {st X : Stepping} (h : Fr st X) :
    (X, 0).2 = 0 ∧ AttestKR st (X, 0).1 ∧ (X, 0).1.s.tasks.length = st.s.tasks.length ∧
      ∀ k, 0 ≤ k → (((X, 0).1.s.tasks.getD k default).state = (st.s.tasks.getD k default).state) := by sorry

theorem attestKR_finishPass (st : Stepping) : AttestKR st (finishPass st) := by sorry

theorem attestKR_finishRounds : ∀ (fuel : Nat) (st : Stepping), AttestKR st (finishRounds fuel st)
  := by sorry

theorem attestKR_finishAttested (st : Stepping) : AttestKR st (finishAttested st) := by sorry

theorem grows_finishAttested (st : Stepping) : Grows st (finishAttested st) := by sorry

/-- `finishAttested` keeps the invariant: a passed task becomes done with wait `""` (a passed task has no occupant by
`Occupants`); every other field the invariant reads but the tasks is kept. -/
theorem finishAttested_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) :
    Keeps P (finishAttested st) := by sorry

/-! ## `mergeAttested` -/

/-- `mergeAttested`'s stepping is `finishAttested`'s, then, for a task not on main, the read of the task's head,
whatever the gate answers; a task on main is asked no read (rule 7b, main's `mergeAttested` at
cybermonklabs/legion#9982's 22fa0ba1; Go's gate at #10082's 73d2c816, which LEGION's ruling (B) of 2026-12-19
21:37:45Z keeps): `SettleAttest.mergeAttested_reads`. -/
theorem mergeAttested_snd (st : Stepping) (ti : Nat) :
    (mergeAttested st ti).2 =
      if onMain ((finishAttested st).s.tasks.getD ti default) then finishAttested st
      else queueAttestationRead (finishAttested st) (finishAttested st).s
        ((finishAttested st).s.tasks.getD ti default) := by sorry

theorem attestKR_mergeAttested (st : Stepping) (ti : Nat) : AttestKR st (mergeAttested st ti).2 := by sorry

theorem grows_mergeAttested (st : Stepping) (ti : Nat) : Grows st (mergeAttested st ti).2 := by sorry

theorem mergeAttested_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (ti : Nat) :
    Keeps P (mergeAttested st ti).2 := by sorry

theorem mergeAttested_task (st : Stepping) (ti : Nat) (hp : (st.s.tasks.getD ti default).state ≠ TaskPassed) :
    ((mergeAttested st ti).2.s.tasks.getD ti default) = st.s.tasks.getD ti default ∧
      (mergeAttested st ti).2.s.tasks.length = st.s.tasks.length := by sorry

/-! ## `waitAttestation` -/

theorem grows_waitAttestation (st : Stepping) (ti : Nat) : Grows st (waitAttestation st ti) := by sorry

/-- A running task at a step that waits for its attestation, on a plan that attests, merging if it implements,
carries all `Carried` asks. -/
theorem carried_waitAttestation (s : State) (u : Task) (hs : u.state = TaskRunning) (hw : u.wait = WaitAttestation)
    (hstep : (stepAt u u.«at»).2 = true) (hatt : s.attests = true) (hmer : implements u = true → merges u = true) :
    Carried s u := by sorry

theorem waitAttestation_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hatt : st.s.attests = true)
    (hmer : implements (st.s.tasks.getD ti default) = true → merges (st.s.tasks.getD ti default) = true) :
    Keeps P (waitAttestation st ti) := by sorry

/-! ## `passAttested` -/

/-- `passAttested`'s first part writes only the task's heads, which the invariant does not read. -/
theorem passRecorded_view (st : Stepping) (ti : Nat) :
    view (SettleFrame.passRecorded st ti).1 = view (st.s.tasks.getD ti default) := by sorry

/-- Where `passAttested`'s first part changed no wait, the task waited for nothing. -/
theorem passRecorded_wait (st : Stepping) (ti : Nat) :
    (SettleFrame.passRecorded st ti).2 = false → (st.s.tasks.getD ti default).wait = "" := by sorry

/-- No place stands strictly between `x` and `x + 1`, also where `x + 1` wraps. -/
theorem i64_not_between {x y : Int64} (h1 : x < y) (h2 : y < x + 1) : False := by sorry

theorem grows_passAttested (st : Stepping) (ti : Nat) : Grows st (passAttested st ti).2 := by sorry

theorem passAttested_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length) :
    Keeps (((st.s.tasks.getD ti default).id, (st.s.tasks.getD ti default).«at») :: P) (passAttested st ti).2 ∧
      ((passAttested st ti).1 = true → Keeps P (passAttested st ti).2) := by sorry

theorem passAttested_task (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length) :
    (passAttested st ti).2.s.tasks.length = st.s.tasks.length ∧
      ((passAttested st ti).1 = false →
        let T' := (passAttested st ti).2.s.tasks.getD ti default
        T'.wait = "" ∧ T'.id = (st.s.tasks.getD ti default).id ∧ T'.line = (st.s.tasks.getD ti default).line ∧
          T'.needs = (st.s.tasks.getD ti default).needs ∧ T'.«at» = (st.s.tasks.getD ti default).«at» ∧
          T'.state = (st.s.tasks.getD ti default).state ∧
          T'.ownersRetro = (st.s.tasks.getD ti default).ownersRetro ∧
          T'.agentHeldByChildren = (st.s.tasks.getD ti default).agentHeldByChildren) := by sorry

/-! ## The axioms check -/


end Workflow.ProgressEntry

end ProgressLine
