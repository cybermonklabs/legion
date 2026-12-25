import Cores.ProgressLine.Workflow.ProgressCloseAvail
import Cores.ProgressLine.Workflow.Progress
import Cores.ProgressLine.Workflow.Proofs
import Cores.ProgressLine.Workflow.AgentWaitRules
import Cores.ProgressLine.Workflow.C5Frames
import Cores.ProgressLine.Workflow.ReportRuleSettle
import Cores.ProgressLine.Workflow.C5Queue
import Cores.ProgressLine.Workflow.LackingOnce
import Cores.ProgressLine.Workflow.ReviewHandler
import Cores.ProgressLine.Workflow.DoneOnlyWalk
import Cores.ProgressLine.Workflow.AwaitAgentRepeat
import Cores.ProgressLine.Workflow.SettleRules
import Cores.ProgressLine.Workflow.MainGateRules

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the invariant, its library and the frame of the walk (INFRA-6532)

`SelfCovered` (`ProgressSelfCovered.lean`) is not inductive: a task running past an attesting place carries no
obligation and passes later in `moveOn`. Its inductive form, `SelfCoveredInd`, asks every task that implements to hold
its own current pass (`OwnAt`: found by `evidenceOf`, at its passed head, a pass) at each place its attestation reads
its work at (`AttAt`, `attestedInputs` of a task that implements, `Attest.lean:118-125`) that is behind it
(`Behind`): every such place where it passed, each place before its own, and its own place where it waits for its
attestation (the merge's gate, `passAttested`, `Attest.lean:902-907`). A passed task stands at its line's end (the
clause `Ledger` holds of every task, `Progress.lean:357-359`).

This module holds the definitions, the loader contracts in the form the walk reads (`SelfFrame`), the lemmas on the
evidence (`putAttestation` in key order), the joined inputs (`headOf` of `putInput` in key order) and `Int64`, and the
frame of the walk over every function of the step (`KS`, as `DoneOnlyWalk.lean`'s `KeepsDone`): a stepping keeps the
plan, the evidence and every task's shape of a reference, and each of its tasks keeps the clause in the reference's
evidence (`TaskOK`). The moves are in `ProgressSelfCoveredStep2.lean`.
-/

namespace Workflow

namespace Progress

/-- `p` is a place `t`'s attestation reads its own work at (`attestedInputs` of a task that implements,
`Attest.lean:118-125`): the plan attests, a step of `t`'s line stands at `p` and attests, and `p` is not before `t`'s
last implementation. -/
def AttAt (att : Bool) (t : Task) (p : Int64) : Prop :=
  att = true ∧ (stepAt t p).2 = true ∧ (stepAt t p).1.attests = true ∧ ¬ p < lastImplementation t

/-- `t`'s own evidence at `p` is a current pass: the row `evidenceOf` finds (`Attest.lean:163-167`) is a pass at `t`'s
passed head. -/
def OwnAt (ev : List Attestation) (t : Task) (p : Int64) : Prop :=
  (evidenceOf ev t.id t.id p).2 = true ∧ (evidenceOf ev t.id t.id p).1.sourceHead = t.passedHead ∧
    (evidenceOf ev t.id t.id p).1.verdict = VerdictPass

/-- `p` is behind `t`: `t` passed, `p` is before its place, or `t` waits for its attestation and `p` is not before its
place (a task waits for its attestation at the merge's gate, its line's last step place before the retro and the
merge, so no attesting place comes after it: `no_att_after`). -/
def Behind (t : Task) (p : Int64) : Prop :=
  t.state = TaskPassed ∨ p < t.«at» ∨ t.wait = WaitAttestation ∧ t.«at» ≤ p

/-- What `SelfCoveredInd` asks of one task, in the evidence `ev` of a plan whose attests is `att`: where it implements,
its own current pass at each place its attestation reads that is behind it, and, where it passed, its place at its
line's end. -/
def SelfClause (ev : List Attestation) (att : Bool) (t : Task) : Prop :=
  implements t = true →
    (∀ k < t.line.length, AttAt att t (Int64.ofNat (k + 1)) → Behind t (Int64.ofNat (k + 1)) →
      OwnAt ev t (Int64.ofNat (k + 1))) ∧
    (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1)

/-- **The inductive invariant.** Each task keeps `SelfClause`. -/
def SelfCoveredInd (s : State) : Prop := ∀ t ∈ s.tasks, SelfClause s.evidence s.attests t

/-- The lines as the walk reads them: bounded (`Rows.Contract`), and each step that attests implements nothing and is
a tester's testing step, a reviewer's reviewing step or a step of a role that is not Legion's (`AttestingShape`). -/
def LinesOK (tasks : List Task) : Prop :=
  ∀ t ∈ tasks, t.line.length < 2 ^ 62 ∧ ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
    (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
      step.phase = StepPhase ∧ isLegionRole step.role = false)

/-- The evidence's key order (`putAttestation`'s comparator, `Attest.lean:180-181`). -/
def evKey (a b : Attestation) : Ordering :=
  (compare a.task b.task).then ((compare a.attester b.attester).then (compare a.position b.position))

/-- The evidence in strictly ascending key order (`EvidenceSorted`). -/
def EvSorted (ev : List Attestation) : Prop := ev.Pairwise fun a b => evKey a b = .lt

/-- A list of inputs in strictly ascending key order. -/
def InputsSorted (l : List Input) : Prop := l.Pairwise fun a b => a.key < b.key

/-- **Loader contract (the joined inputs' order), kept by the Go.** Each task's joined inputs stand in strictly
ascending key order: the loader reads them from the task's map of joined heads (`corerun/workflowcore/load.go:239`,
`inputsOf`, `corerun/workflowcore/report.go:35-43`: one input per key of the map, sorted by key), at every load, so
every state an event reads holds it. -/
def JoinedSorted (s : State) : Prop := ∀ t ∈ s.tasks, InputsSorted t.joinedInputs

/-- **Loader contract (the step places come first), kept by the Go.** On a task's line, no step place
(`isStepPlace`: a step that is no retro and no merge) comes after a place that is none: the loader's line is the
phase each plan step runs as, then the retro and the merge where the task merges
(`corerun/workflowcore/line.go:10-16, 30-46`, `record.Line` `record/plan.go:731-741` at 1f57adef, `plan.Line`
`plan/plan.go:657-675`: "the retro and the merge end every line that holds them", `plan/plan.go:687-688`). -/
def StepsFirst (t : Task) : Prop :=
  ∀ j k : Nat, j < k → k < t.line.length → isStepPlace t (Int64.ofNat (k + 1)) = true →
    isStepPlace t (Int64.ofNat (j + 1)) = true

/-- What the walk reads of a state: distinct task ids, the lines, the evidence in key order, the joined inputs in key
order, and the invariant. -/
structure SelfFrame (s : State) : Prop where
  nodup : (s.tasks.map (·.id)).Nodup
  lines : LinesOK s.tasks
  sorted : EvSorted s.evidence
  joined : JoinedSorted s
  ind : SelfCoveredInd s
  steps : ∀ t ∈ s.tasks, StepsFirst t

end Progress

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-! ## `Int64` -/

theorem toInt_succ (x : Int64) :
    (x + 1).toInt = if x.toInt + 1 < 2 ^ 63 then x.toInt + 1 else x.toInt + 1 - 2 ^ 64 := by sorry

theorem toInt_ofNat' {k : Nat} (h : k < 2 ^ 63) : (Int64.ofNat k).toInt = (k : Int) := by sorry

/-- A place below `x + 1` is below `x` or is `x`. -/
theorem lt_succ_cases {k : Nat} {x : Int64} (hk : k + 1 < 2 ^ 63) (h : Int64.ofNat (k + 1) < x + 1) :
    Int64.ofNat (k + 1) < x ∨ Int64.ofNat (k + 1) = x := by sorry

/-- Below the line's end, every place of the line is below `x` or is `x`, where the line's end is below `x + 1`. -/
theorem lt_of_end {n k : Nat} {x : Int64} (hn : n < 2 ^ 62) (hk : k < n) (h : Int64.ofNat n < x + 1) :
    Int64.ofNat (k + 1) < x ∨ Int64.ofNat (k + 1) = x := by sorry

theorem ofNat_lt_ofNat {a b : Nat} (hb : b < 2 ^ 63) (h : a < b) : Int64.ofNat a < Int64.ofNat b := by sorry

/-- A place of the line, `k + 1 ≤ n`, is no place above `n`. -/
theorem ofNat_le_ofNat {a b : Nat} (hb : b < 2 ^ 63) (h : a ≤ b) : Int64.ofNat a ≤ Int64.ofNat b := by sorry

theorem not_lt_self {x : Int64} : ¬ x < x := by sorry

/-! ## The lines -/

theorem stepAt_ok {t : Task} {p : Int64} (h : (stepAt t p).2 = true) :
    ¬ p < 1 ∧ ¬ p > Int64.ofNat t.line.length := by sorry

/-- The step `stepAt` answers is a step of the line, or the zero step. -/
theorem stepAt_mem_or (t : Task) (p : Int64) : (stepAt t p).1 ∈ t.line ∨ (stepAt t p).1 = default := by sorry

/-- An attesting step `stepAt` answers is a step of the line. -/
theorem stepAt_mem_of_attests {t : Task} {p : Int64} (h : (stepAt t p).1.attests = true) : (stepAt t p).1 ∈ t.line := by sorry

/-- An implementing step `stepAt` answers is a step of the line. -/
theorem stepAt_mem_of_implements {t : Task} {p : Int64} (h : (stepAt t p).1.implements = true) :
    (stepAt t p).1 ∈ t.line := by sorry

theorem lines_of {tasks : List Task} (hL : LinesOK tasks) {t : Task} (ht : t ∈ tasks) :
    t.line.length < 2 ^ 62 ∧ ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false) := by sorry

/-- The step at a task's last implementation implements, so its attestation reads nothing there. -/
theorem not_att_lastImpl {att : Bool} {t : Task} (hN : t.line.length < 2 ^ 62)
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false) : ¬ AttAt att t (lastImplementation t) := by sorry

/-- An attesting step is a testing, reviewing or plan role's step: no planning, implementing or retro step attests. -/
theorem att_phase {att : Bool} {t : Task} {p : Int64}
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false)) (h : AttAt att t p) :
    (stepAt t p).1.phase = Testing ∧ (stepAt t p).1.role = Tester ∨
      (stepAt t p).1.phase = Reviewing ∧ (stepAt t p).1.role = Reviewer ∨
      (stepAt t p).1.phase = StepPhase ∧ isLegionRole (stepAt t p).1.role = false := by sorry

/-! ## What an attestation of a task that implements reads -/

theorem attested_of_att {s : State} {u : Task} {p : Int64} (himp : implements u = true) (h : AttAt s.attests u p) :
    attestedInputs s u p = [u.id] := by sorry

theorem attested_of_not {s : State} {u : Task} {p : Int64} (himp : implements u = true) (h : ¬ AttAt s.attests u p) :
    attestedInputs s u p = [] := by sorry

theorem mem_attested {s : State} {u : Task} {p : Int64} {id : String} (himp : implements u = true)
    (h : id ∈ attestedInputs s u p) : id = u.id ∧ AttAt s.attests u p := by sorry

/-! ## The evidence in key order -/

/-- The row `evidenceOf` matches (`Attest.lean:165`). -/
def evMatch (task attester : String) (position : Int64) (a : Attestation) : Bool :=
  a.task == task && a.attester == attester && a.position == position

theorem evidenceOf_find (ev : List Attestation) (task attester : String) (position : Int64) :
    evidenceOf ev task attester position =
      ((ev.find? (evMatch task attester position)).getD default,
        (ev.find? (evMatch task attester position)).isSome) := by sorry

theorem find?_set_ne {α : Type} {p : α → Bool} {a : α} (ha : p a = false) :
    ∀ (l : List α) (i : Nat), (∀ h : i < l.length, p l[i] = false) → (l.set i a).find? p = l.find? p
  := by sorry

theorem find?_insert_ne {α : Type} {p : α → Bool} {a : α} (ha : p a = false) (l : List α) (i : Nat) :
    (l.take i ++ a :: l.drop i).find? p = l.find? p := by sorry

/-- `put` changes no first match of a key it does not write. -/
theorem find?_put_ne {α : Type} [Inhabited α] {l : List α} {v : α} {cmp : α → α → Ordering} {p : α → Bool}
    (hv : p v = false) (heq : ∀ x, cmp x v = .eq → p x = false) : (put l v cmp).find? p = l.find? p := by sorry

theorem evKey_eq {a b : Attestation} (h : evKey a b = .eq) :
    a.task = b.task ∧ a.attester = b.attester ∧ a.position = b.position := by sorry

theorem evKey_keys {a b c : Attestation} (h1 : a.task = b.task) (h2 : a.attester = b.attester)
    (h3 : a.position = b.position) : evKey a c = evKey b c ∧ evKey c a = evKey c b := by sorry

theorem evKey_self (a : Attestation) : evKey a a = .eq := by sorry

theorem evMatch_self (a : Attestation) : evMatch a.task a.attester a.position a = true := by sorry

theorem evMatch_key {x a : Attestation} {task att : String} {pos : Int64} (h : evKey x a = .eq) :
    evMatch task att pos x = evMatch task att pos a := by sorry

theorem evMatch_lt {x a : Attestation} (h : evKey x a = .lt) : evMatch a.task a.attester a.position x = false := by sorry

/-- A lexicographic comparator is transitive where its parts are. -/
theorem then_lt_trans {α : Type} {f g : α → α → Ordering}
    (hf : ∀ a b c, f a b = .lt → f b c = .lt → f a c = .lt)
    (hfe : ∀ a b, f a b = .eq → ∀ c, f a c = f b c ∧ f c a = f c b)
    (hg : ∀ a b c, g a b = .lt → g b c = .lt → g a c = .lt) {a b c : α}
    (h1 : (f a b).then (g a b) = .lt) (h2 : (f b c).then (g b c) = .lt) : (f a c).then (g a c) = .lt := by sorry

/-- A lexicographic comparator answers `.lt` the other way where it answers neither `.lt` nor `.eq`. -/
theorem then_swap {α : Type} {f g : α → α → Ordering} (hfo : ∀ a b, f a b = .gt → f b a = .lt)
    (hfe : ∀ a b, f a b = .eq → f b a = .eq) (hgo : ∀ a b, g a b ≠ .lt → g a b ≠ .eq → g b a = .lt) {a b : α}
    (h1 : (f a b).then (g a b) ≠ .lt) (h2 : (f a b).then (g a b) ≠ .eq) : (f b a).then (g b a) = .lt := by sorry

theorem cmp_swap {α : Type} [Ord α] [Std.OrientedOrd α] [Std.LawfulEqOrd α] {a b : α}
    (h1 : compare a b ≠ .lt) (h2 : compare a b ≠ .eq) : compare b a = .lt := by sorry

theorem cmp_eq_symm {α : Type} [Ord α] [Std.LawfulEqOrd α] {a b : α} (h : compare a b = .eq) :
    compare b a = .eq := by sorry

theorem inner_trans {a b c : Attestation}
    (h1 : (compare a.attester b.attester).then (compare a.position b.position) = .lt)
    (h2 : (compare b.attester c.attester).then (compare b.position c.position) = .lt) :
    (compare a.attester c.attester).then (compare a.position c.position) = .lt := by sorry

theorem evKey_trans {a b c : Attestation} (h1 : evKey a b = .lt) (h2 : evKey b c = .lt) : evKey a c = .lt := by sorry

theorem evKey_swap {a b : Attestation} (h1 : evKey a b ≠ .lt) (h2 : evKey a b ≠ .eq) : evKey b a = .lt := by sorry

theorem putAttestation_eq (ev : List Attestation) (a : Attestation) :
    putAttestation ev a =
      if ((evidenceOf ev a.task a.attester a.position).2 &&
          ((compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
            (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) == .lt)) = true then ev
      else put ev a evKey := by sorry

/-- **`putAttestation` changes no row of another key**, in any order of the evidence. -/
theorem evidenceOf_put_ne {ev : List Attestation} {a : Attestation} {task att : String} {pos : Int64}
    (h : evMatch task att pos a = false) :
    evidenceOf (putAttestation ev a) task att pos = evidenceOf ev task att pos := by sorry

/-- **`putAttestation` keeps the evidence in key order.** -/
theorem putAttestation_sorted {ev : List Attestation} (hs : EvSorted ev) (a : Attestation) :
    EvSorted (putAttestation ev a) := by sorry

/-- **`putAttestation` of a row it accepts makes it the row of its key**, over evidence in key order: no row before the
place `put` finds for it is of its key. -/
theorem evidenceOf_put_self {ev : List Attestation} {a : Attestation} (hs : EvSorted ev)
    (hacc : ¬ ((evidenceOf ev a.task a.attester a.position).2 = true ∧
      ((compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
        (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry)) = .lt)) :
    evidenceOf (putAttestation ev a) a.task a.attester a.position = (a, true) := by sorry

/-! ## The joined inputs in key order -/

theorem putInput_sorted {l : List Input} (hl : InputsSorted l) (x : Input) : InputsSorted (putInput l x) := by sorry

/-- The joined inputs `completionInputs` keeps of a task that implements (`Attest.lean:148-152`): the keys of what was
read of them are left out (an attestation head, the head its own read covered, and the digest the read compared). -/
def joinedKeep (i : Input) : Bool :=
  !("attestation:".toList.isPrefixOf i.key.toList) && !("head:".toList.isPrefixOf i.key.toList) &&
    !("read:".toList.isPrefixOf i.key.toList)

theorem keepLoop (l acc : List Input) :
    Id.run (forIn l acc fun «in» r =>
      if (!"attestation:".toList.isPrefixOf «in».key.toList && !"head:".toList.isPrefixOf «in».key.toList &&
          !"read:".toList.isPrefixOf «in».key.toList) = true then
        pure (ForInStep.yield (r ++ [«in»]))
      else pure (ForInStep.yield r)) = acc ++ l.filter joinedKeep := by sorry

/-- **What a completion of a task that implements must read at an attesting place** (`Attest.lean:141-157`): its
joined inputs but its read heads, with its own id put at its passed head. -/
theorem completionInputs_impl {s : State} {u : Task} {p : Int64} (himp : implements u = true)
    (ha : AttAt s.attests u p) (hh : (taskOf s.tasks u.id).1.passedHead ≠ "") :
    completionInputs s u p =
      (putInput (u.joinedInputs.filter joinedKeep) { key := u.id, head := (taskOf s.tasks u.id).1.passedHead },
        true) := by sorry

/-- Over a list of inputs sorted by key, the input `putInput` writes is the one `headOf` finds at its key. A private
copy of `Progress.headOf_putInput` (`ProgressRelease.lean:344-397`, the same statement and proof), so this chain does
not import `ProgressRelease`. -/
private theorem headOf_putInput_sorted {l : List Input} (hl : l.Pairwise (fun a b => a.key < b.key)) (x : Input) :
    headOf (putInput l x) x.key = x.head := by sorry

/-- The head a completion of a task that implements attests itself at: its passed head, where its joined inputs are
in key order. -/
theorem headOf_completion {s : State} {u : Task} {p : Int64} (himp : implements u = true)
    (ha : AttAt s.attests u p) (hh : (taskOf s.tasks u.id).1.passedHead ≠ "") (hj : InputsSorted u.joinedInputs) :
    headOf (completionInputs s u p).1 u.id = (taskOf s.tasks u.id).1.passedHead := by sorry

theorem taskOf_getD {l : List Task} (hN : (l.map (·.id)).Nodup) {j : Nat} (hj : j < l.length) :
    taskOf l (l.getD j default).id = (l.getD j default, true) := by sorry

/-! ## The clause reads a few fields of a task -/

theorem implements_line {t T : Task} (h : T.line = t.line) : implements T = implements t := by sorry

theorem lastImpl_line {t T : Task} (h : T.line = t.line) : lastImplementation T = lastImplementation t := by sorry

theorem att_line {att : Bool} {t T : Task} (h : T.line = t.line) (p : Int64) : AttAt att T p ↔ AttAt att t p := by sorry

theorem own_eq {ev : List Attestation} {t T : Task} (hid : T.id = t.id) (hp : T.passedHead = t.passedHead) (p : Int64) :
    OwnAt ev T p ↔ OwnAt ev t p := by sorry

/-- A task whose fields the clause reads are another's, where every place behind it is behind the other, keeps the
clause where the other does. -/
theorem clause_shrink {ev : List Attestation} {att : Bool} {t T : Task} (h : SelfClause ev att t)
    (hl : T.line = t.line) (hid : T.id = t.id) (hp : T.passedHead = t.passedHead)
    (hb : ∀ p, Behind T p → Behind t p)
    (hpass : implements T = true → T.state = TaskPassed → Int64.ofNat T.line.length < T.«at» + 1) :
    SelfClause ev att T := by sorry

theorem clause_congr {ev : List Attestation} {att : Bool} {t T : Task} (h : SelfClause ev att t)
    (hl : T.line = t.line) (hid : T.id = t.id) (hst : T.state = t.state) (hat : T.«at» = t.«at»)
    (hw : T.wait = t.wait) (hp : T.passedHead = t.passedHead) : SelfClause ev att T := by sorry

/-- A task not passed, at the same place, waiting as before or for no attestation, keeps the clause. -/
theorem clause_notPassed {ev : List Attestation} {att : Bool} {t T : Task} (h : SelfClause ev att t)
    (hl : T.line = t.line) (hid : T.id = t.id) (hp : T.passedHead = t.passedHead) (hst : T.state ≠ TaskPassed)
    (hat : T.«at» = t.«at») (hw : T.wait = t.wait ∨ T.wait ≠ WaitAttestation) : SelfClause ev att T := by sorry

/-- A task at its last implementation, running and waiting for nothing, holds the clause: no attesting place is behind
it. -/
theorem clause_atLast {ev : List Attestation} {att : Bool} {T : Task} (hst : T.state = TaskRunning)
    (hw : T.wait = "") (hat : T.«at» = lastImplementation T) : SelfClause ev att T := by sorry

/-- A task that implements nothing holds the clause. -/
theorem clause_nonImpl {ev : List Attestation} {att : Bool} {T : Task} (h : implements T = false) :
    SelfClause ev att T := by sorry

theorem clause_default {ev : List Attestation} {att : Bool} : SelfClause ev att default := by sorry

/-! ## The frame of the walk -/

/-- `T` may stand at index `i` of a stepping from `a`: `a`'s task there in shape, its joined inputs in key order, and
keeping the clause in `a`'s evidence on `a`'s plan. -/
def TaskOK (a : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (a.tasks.getD i default) ∧ InputsSorted T.joinedInputs ∧ SelfClause a.evidence a.attests T

/-- `b` keeps `a`'s plan, evidence, task count and shapes, and each of its tasks keeps the clause (`TaskOK`). -/
def KS (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.attests = a.s.attests ∧ b.s.evidence = a.s.evidence ∧
    b.s.tasks.length = a.s.tasks.length ∧ ∀ i, TaskOK a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` enters, at its id's index. -/
abbrev EnterOK (a : Stepping) (t : Task) : Prop := TaskOK a.s (taskIndex a.s.tasks t.id).1 t

theorem getD_cases (l : List Task) (i : Nat) : l.getD i default ∈ l ∨ l.getD i default = default := by sorry

theorem getD_mem' {l : List Task} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by sorry

theorem KS.refl (a : Stepping) (hF : SelfFrame a.s) : KS a a := by sorry

theorem KS.task {a b : Stepping} (h : KS a b) (i : Nat) : TaskOK a.s i (b.s.tasks.getD i default) := by sorry

theorem KS.shapes {a b : Stepping} (h : KS a b) : b.s.tasks.map shape = a.s.tasks.map shape := by sorry

theorem KS.ids {a b : Stepping} (h : KS a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by sorry

theorem KS.index {a b : Stepping} (h : KS a b) (id : String) : taskIndex b.s.tasks id = taskIndex a.s.tasks id := by sorry

theorem KS.nodup {a b : Stepping} (h : KS a b) : (b.s.tasks.map (·.id)).Nodup := by sorry

theorem KS.trans {a b c : Stepping} (hab : KS a b) (hbc : KS b c) : KS a c := by sorry

theorem isStepPlace_line {t T : Task} (h : T.line = t.line) (p : Int64) : isStepPlace T p = isStepPlace t p := by sorry

theorem stepsFirst_line {t T : Task} (h : T.line = t.line) (hs : StepsFirst t) : StepsFirst T := by sorry

/-- A stepping that keeps the frame of a reference holds what the walk reads where the reference does. -/
theorem KS.frame {a b : Stepping} (hF : SelfFrame a.s) (h : KS a b) : SelfFrame b.s := by sorry

/-- A record update that keeps the tasks, the evidence and the plan. -/
theorem KS.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KS a x)
    (ht : S.tasks = x.s.tasks) (he : S.evidence = x.s.evidence) (hat : S.attests = x.s.attests) :
    KS a { s := S, effects := E, «at» := t } := by sorry

/-- A record update that writes one task `TaskOK` holds of, keeping the evidence and the plan. -/
theorem KS.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KS a x) (ht : S.tasks = putTask x.s.tasks i T) (he : S.evidence = x.s.evidence)
    (hat : S.attests = x.s.attests) (hT : TaskOK a.s i T) : KS a { s := S, effects := E, «at» := t } := by sorry

theorem KS.fresh_id {a x : Stepping} (h : KS a x) (id : String) :
    EnterOK a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by sorry

theorem KS.fresh_at {a x : Stepping} (h : KS a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterOK a (x.s.tasks.getD ti default) := by sorry

/-! ### What may be written over a task -/

theorem TaskOK.congr {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hj : T'.joinedInputs = T.joinedInputs) (hst : T'.state = T.state) (hat : T'.«at» = T.«at»)
    (hw : T'.wait = T.wait) (hp : T'.passedHead = T.passedHead) : TaskOK a i T' := by sorry

theorem TaskOK.waitNe {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hj : T'.joinedInputs = T.joinedInputs) (hst : T'.state = T.state) (hat : T'.«at» = T.«at»)
    (hp : T'.passedHead = T.passedHead) (hw : T'.wait ≠ WaitAttestation) : TaskOK a i T' := by sorry

theorem TaskOK.notPassed {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hj : T'.joinedInputs = T.joinedInputs) (hp : T'.passedHead = T.passedHead) (hst : T'.state ≠ TaskPassed)
    (hat : T'.«at» = T.«at») (hw : T'.wait = T.wait ∨ T'.wait ≠ WaitAttestation) : TaskOK a i T' := by sorry

theorem EnterOK.congr {a : Stepping} {t t' : Task} (ht : EnterOK a t) (hsh : shape t' = shape t)
    (hj : t'.joinedInputs = t.joinedInputs) (hst : t'.state = t.state) (hat : t'.«at» = t.«at»)
    (hw : t'.wait = t.wait) (hp : t'.passedHead = t.passedHead) : EnterOK a t' := by sorry

theorem EnterOK.waitNe {a : Stepping} {t t' : Task} (ht : EnterOK a t) (hsh : shape t' = shape t)
    (hj : t'.joinedInputs = t.joinedInputs) (hst : t'.state = t.state) (hat : t'.«at» = t.«at»)
    (hp : t'.passedHead = t.passedHead) (hw : t'.wait ≠ WaitAttestation) : EnterOK a t' := by sorry

theorem EnterOK.notPassed {a : Stepping} {t t' : Task} (ht : EnterOK a t) (hsh : shape t' = shape t)
    (hj : t'.joinedInputs = t.joinedInputs) (hp : t'.passedHead = t.passedHead) (hst : t'.state ≠ TaskPassed)
    (hat : t'.«at» = t.«at») (hw : t'.wait = t.wait ∨ t'.wait ≠ WaitAttestation) : EnterOK a t' := by sorry

/-- A task read from one stepping from `a` at the index another finds for an id is entered as `EnterOK` reads it. -/
theorem EnterOK.fresh {a y z : Stepping} (hy : KS a y) (hz : KS a z) (id : String) :
    EnterOK a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by sorry

theorem EnterOK.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hF : SelfFrame s) (id : String) :
    EnterOK { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) := by sorry

/-! ### The functions that keep the tasks -/

theorem KS.emit {a x : Stepping} {f : Effect} (h : KS a x) : KS a (emit x f).2 := by sorry

theorem KS.spend {a x : Stepping} {r : Report} (h : KS a x) : KS a (spend x r) := by sorry

theorem KS.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KS a x) : KS a (owe x k o) := by sorry

theorem KS.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KS a x) :
    KS a (mootOwed x m by_) := by sorry

theorem KS.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KS a x) :
    KS a (closeOwed x m outcome) := by sorry

theorem KS.tellEnded {a x : Stepping} {n : Notice} (h : KS a x) : KS a (tellEnded x n) := by sorry

theorem KS.forgetRunningAgent {a x : Stepping} {task : String} (h : KS a x) :
    KS a (forgetRunningAgent x task) := by sorry

theorem KS.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KS a x) : KS a (rememberRunningAgent x t step claim) := by sorry

theorem KS.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KS a x) :
    KS a (rememberHeldRetroAgent x task) := by sorry

theorem KS.removeAgentWait {a x : Stepping} {i : Nat} (h : KS a x) : KS a (removeAgentWait x i) := by sorry

theorem KS.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KS a x) :
    KS a (mootAgentWait x i by_) := by sorry

theorem KS.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KS a x) : KS a (setAgentWaitFailure x episode failed) := by sorry

theorem KS.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KS a q) : KS a (markAgentWait q from_ id why) := by sorry

theorem KS.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KS a x) : KS a { x with effects := oweFailedFrom x.effects «from» id why } := by sorry

/-! ### Through the copy's `do` blocks: `DoneOnlyWalk`'s combinators, for `KS` -/

def KSP (a : Stepping) (p : Bool × Stepping) : Prop := KS a p.2

def KSStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KS a y
  | .done y => KS a y

def KSStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KS a z.1
  | .done z => KS a z.1

def OptKS (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KSP a r

def OptKSStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKS a z.1
  | .done z => OptKS a z.1

theorem ks_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KS a x) (hy : KS a y) :
    KS a (if c then x else y) := by sorry

theorem ks_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KS a m)
    (hk : ∀ y, KS a y → KS a (k y)) : KS a (m >>= k) := by sorry

theorem ksP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KS a m)
    (hk : ∀ y, KS a y → KSP a (k y)) : KSP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem ks_pure {a x : Stepping} (h : KS a x) : KS a (Pure.pure x : Id Stepping) := by sorry

theorem ks_run {a : Stepping} {x : Id Stepping} (h : KS a x) : KS a (Id.run x) := by sorry

theorem ksP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KSP a x) : KSP a (Id.run x) := by sorry

theorem ksP_pure {a x : Stepping} {b : Bool} (h : KS a x) : KSP a (Pure.pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem ksP_mk {a x : Stepping} {b : Bool} (h : KS a x) : KSP a (b, x) := by sorry

theorem ksP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KSP a x)
    (hy : KSP a y) : KSP a (if c then x else y) := by sorry

theorem ks_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KS a init) (hf : ∀ x ∈ l, ∀ y, KS a y → KSStep a (f x y)) : KS a (forIn l init f) := by sorry

theorem ks_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KS a init) (hf : ∀ x, ∀ y, KS a y → KSStep a (f x y)) : KS a (forIn [:n] init f) := by sorry

theorem ks_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KS a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KS a y.1 → KSStepM a (f x y)) : KS a (Id.run (forIn l init f)).1 := by sorry

theorem ks_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KS a (Id.run m).1) (hk : ∀ y : Stepping × β, KS a y.1 → KS a (k y)) : KS a (m >>= k : Id Stepping) := by sorry

theorem ksStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KS a x) :
    KSStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := by sorry

theorem ksStepM_done {β : Type} {a x : Stepping} {b : β} (h : KS a x) :
    KSStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := by sorry

theorem ksStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KS a y.1) :
    KSStepM a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem ksStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KS a y.1) :
    KSStepM a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem ksStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : KS a m)
    (hk : ∀ y, KS a y → KSStep a (k y)) : KSStep a (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem ksStep_yield {a y : Stepping} (h : KS a y) : KSStep a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem ksStep_done {a y : Stepping} (h : KS a y) : KSStep a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem ksStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KSStep a x)
    (hy : KSStep a y) : KSStep a (if c then x else y) := by sorry

theorem optKs_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKS a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKS a y.1 → OptKSStep a (f x y)) :
    OptKS a (Id.run (forIn l init f)).1 := by sorry

theorem ksP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKS a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKS a y.1 → KSP a (k y)) :
    KSP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optKsStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KS a x) :
    OptKSStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optKsStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKSStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optKsStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKS a o) : OptKSStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optKs_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKS a o)
    (hr : o = some r) : KSP a (Pure.pure r : Id (Bool × Stepping)) := by sorry

theorem optKs_none {a : Stepping} : OptKS a none := by sorry

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KS`, `KSP`, `KSStep`, `KSStepM`, `OptKS` or `OptKSStep` by the head of the term the goal names
(`DoneOnlyWalk.lean`'s `kd_step`, for `KS`): the lemma `KS.f` for each function `f` of the copy, a record update by
`KS.mk` or, where it writes a task, `KS.put`, and a task `TaskOK` reads where it is read fresh from a stepping of the
walk, its wait set to one that is no attestation's or its state to one that is not passed. -/
elab "ks_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "ks_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.TaskOK then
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
      evalTactic (← `(tactic| refine KS.task ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine TaskOK.congr (KS.task ?_ _) rfl rfl rfl rfl rfl rfl)
        | (refine TaskOK.waitNe (KS.task ?_ _) rfl rfl rfl rfl rfl (by dsimp only; decide))
        | (refine TaskOK.notPassed (KS.task ?_ _) rfl rfl rfl (by dsimp only; decide) rfl (Or.inl rfl))
        | (refine TaskOK.notPassed (KS.task ?_ _) rfl rfl rfl (by dsimp only; decide) rfl
            (Or.inr (by dsimp only; decide)))
        | fail "ks_step: no closer"))
      return
    throwError "ks_step: no closer for {T}"
  if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.EnterOK then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first
        | refine EnterOK.fresh ?_ ?_ _
        | exact EnterOK.fresh_ref (by assumption) _
        | fail "ks_step: no closer"))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine EnterOK.congr (EnterOK.fresh ?_ ?_ _) rfl rfl rfl rfl rfl rfl)
        | (refine EnterOK.waitNe (EnterOK.fresh ?_ ?_ _) rfl rfl rfl rfl rfl (by dsimp only; decide))
        | (refine EnterOK.notPassed (EnterOK.fresh ?_ ?_ _) rfl rfl rfl (by dsimp only; decide) rfl (Or.inl rfl))
        | (refine EnterOK.notPassed (EnterOK.fresh ?_ ?_ _) rfl rfl rfl (by dsimp only; decide) rfl
            (Or.inr (by dsimp only; decide)))
        | (refine EnterOK.congr (EnterOK.fresh_ref (by assumption) _) rfl rfl rfl rfl rfl rfl)
        | (refine EnterOK.waitNe (EnterOK.fresh_ref (by assumption) _) rfl rfl rfl rfl rfl (by dsimp only; decide))
        | (refine EnterOK.notPassed (EnterOK.fresh_ref (by assumption) _) rfl rfl rfl (by dsimp only; decide) rfl
            (Or.inl rfl))
        | fail "ks_step: no closer"))
      return
    throwError "ks_step: no closer for {T}"
  unless pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KS || pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSP ||
      pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSStep || pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSStepM ||
      pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.OptKS || pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.OptKSStep do
    throwError "ks_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KS && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KS.refl _ (by assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.OptKS then
    evalTactic (← `(tactic| first | exact optKs_none | apply optKs_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply ksStepM_done_var; assumption) | apply ksStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply ksStepM_yield_var; assumption) | apply ksStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.OptKSStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKsStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKsStep_yield_none | apply optKsStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KS then `(tactic| first | split | apply ks_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSP then `(tactic| first | split | apply ksP_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSStep then `(tactic| first | split | apply ksStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSP then `(tactic| first | apply ksP_bind | apply ksP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSStep then `(tactic| apply ksStep_bind)
        else `(tactic| first | apply ks_bind | apply ks_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply ks_forIn | apply ks_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ks_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSP then `(tactic| apply ksP_run) else `(tactic| apply ks_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply ksStep_yield)
          | _ => `(tactic| apply ksStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSP then
          if x.appArg!.isFVar then `(tactic| (apply optKs_some <;> assumption)) else `(tactic| apply ksP_pure)
        else `(tactic| apply ks_pure)
      else if c == ``Prod.mk then `(tactic| apply ksP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KS.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.SelfCovStep.KS c'.componentsRev.head!.toString)
          `(tactic| (show KSP _ _; apply $lemma))
        | none => throwError "ks_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KS.mk ?_ rfl rfl rfl
          | refine KS.put ?_ rfl rfl rfl ?_
          | exact KS.mk (KS.refl _ (by assumption)) rfl rfl rfl
          | refine KS.put (KS.refl _ (by assumption)) rfl rfl rfl ?_
          | fail "ks_step: no closer")
      else do
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.SelfCovStep.KS c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "ks_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KS.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KS a x) :
    KS a (mootAgentTask x task by_) := by sorry

theorem KS.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KS a x) :
    KS a (tellInputHead x input source verdict head) := by sorry

theorem KS.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KS a x) :
    KS a (queueAttestationRead x s' t) := by sorry

theorem KS.joinCarried {a x : Stepping} (h : KS a x) : KS a (joinCarried x) := by sorry

theorem KS.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KS a x) :
    KS a (endOverRuns x starting) := by sorry

theorem KS.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KS a x) : KS a (tellPullRequestAtAnotherHead x t c pr) := by sorry

theorem KS.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KS a x) :
    KS a (tellStuckMergeState x t row r) := by sorry

theorem KS.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KS a x) : KS a (openRound x ti w) := by sorry

theorem KS.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KS a x) :
    KS a (stuckRound x t row before r) := by sorry

theorem KS.tellReviewerOnce {a x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : KS a x) : KS a (tellReviewerOnce x t row other kind words) := by sorry

theorem KS.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KS a x) :
    KS a (tellRejection x t row other) := by sorry

theorem KS.engineTell {a x : Stepping} {e : Effect} (h : KS a x) : KS a (engineTell x e) := by sorry

theorem KS.engineTellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : KS a x) : KS a (engineTellStuckMergeState x t row r said) := by sorry

theorem KS.engineStuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : KS a x) : KS a (engineStuckRound x t row before r answered said) := by sorry

theorem KS.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KS a x) (ht : TaskOK a.s ti t) : KS a (holdRetro x ti t hold n) := by sorry

theorem KS.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KS a x) (ht : TaskOK a.s ti t) : KS a (awaitChildren x ti t mb c n) := by sorry

theorem KS.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KS a x) (ht : EnterOK a t) : KSP a (holdsStart x t mb c n) := by sorry

theorem KS.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KS a x) (ht : EnterOK a t) : KS a (takeMerge x t step claim n) := by sorry

theorem KS.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KS a x) (ht : EnterOK a t) : KS a (waitAgent x t step start since) := by sorry

theorem KS.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KS a x)
    (ht : EnterOK a t) : KS a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by sorry

theorem KS.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KS a x) (ht : EnterOK a t) : KS a (enter x t movedBack carried reason ended) := by sorry

theorem ks_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KS a init) (hf : ∀ y t, KS a y → KS a (f y t)) : KS a (l.foldl f init) := by sorry

/-- One pass of the settle's finish makes done only a passed task, at its place, waiting for nothing
(`SettleAttest.finishPass_eq`). -/
theorem KS.finishPass {a x : Stepping} (h : KS a x) : KS a (finishPass x) := by sorry

theorem KS.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KS a x → KS a (finishRounds n x)
  := by sorry

theorem KS.finishAttested {a x : Stepping} (h : KS a x) : KS a (finishAttested x) := by sorry

theorem KS.mergeAttested {a x : Stepping} {ti : Nat} (h : KS a x) : KSP a (mergeAttested x ti) := by sorry

theorem KS.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KS a x) : KS a (tellLateReview x ti entry c row) := by sorry

theorem KS.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KS a x) :
    KS a (mergerCompleted x r entry) := by sorry

end SelfCovStep

end Workflow

end ProgressLine
