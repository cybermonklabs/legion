import Cores.Close.RulesGuarantee

/-!
# RuleFaults: the behaviour before each of the five rules, planted in the ruled judge

Each fault is the ruled judge with one rule set back to what the Go did before it. Each fault comes
with a theorem that the ruled statements refute it, and with a control: on the same witness, the
ruled judge does not close.

- `Unlisted` (CL-1): no hold for an approved check block the answer does not list; Dispatch's
  contract is assumed. The ruled judge holds the close and tells of the missing block once.
- `Null` (CL-5): a `null` answer is decoded as an empty one, which needs no check.
- `TimeOnly` (CL-18/20): a read counts by its time alone, so at a zero entry any read counts, and
  a read of another generation counts too.
- `Prefiltered` (CL-24): a filter before the judge drops production checks.
  The planted filter drops every result-triggered assessment, not only a replaced one, and the
  production term cannot see it.
- `CheckReason` (CL-27): an open check row is taken as answered whatever the answer lists.
- `TellEvery` (CL-1's tell): the owner is told of a missing block at each judgment.
- `BootRestamp` (CL-18/20's boot): the boot stamps every issue's entry again.
- `BootZeroOnly` (CL-18/20's boot): the boot stamps only a missing entry, and keeps one of another
  generation, an earlier release's entry with no generation among them, whose reads never count.
-/

namespace Close.Faults.RuleFaults

open Close Close.Rules

/-- An issue merged as m1, entered in generation 2 at second 1, whose read of generation 2 at
second 5 lists no check and holds no approval: its close waits for nothing. -/
def clean : Facts :=
  ⟨"o/r", ⟨1, "h1", "m1", "main", "o/r", Time.zero⟩, [], [], ⟨1, 0⟩, 2, [], [], [],
    some ⟨2, ⟨5, 0⟩, "", .decoded ⟨[], none, none, []⟩⟩, 2, [], false, [], false, 0, "", [], []⟩

theorem clean_done : (Rules.closeWaitOf clean).done = true := by decide

/-! ## CL-1 -/

namespace Unlisted

def block : DocumentBlock := ⟨"c1", CheckBlockType, [], "t"⟩

def answer : CheckReadAnswer := ⟨[], none, some ⟨1, [block], [block]⟩, []⟩

/-- The approved check `c1` stands in the current version, and the answer lists no check of it. -/
def witness : Facts := { clean with read := some ⟨2, ⟨5, 0⟩, "", .decoded answer⟩ }

def judge (f : Facts) : Wait := { Rules.closeWaitOf f with unlisted := [], tell := [] }

theorem refutes : ¬ Rules.Sound judge := by
  intro h
  obtain ⟨⟨r, a, hr, -, ha, -, -, -, -, -, hagreed, -⟩, -⟩ := h witness (by decide)
  simp only [witness, clean, Option.some.injEq] at hr
  subst hr
  simp only [Answer.decoded.injEq] at ha
  subst ha
  obtain ⟨c, hc, -⟩ := (hagreed ⟨1, [block], [block]⟩ rfl (by decide) block (by simp) rfl).2
  simp [answer] at hc

theorem control : (Rules.closeWaitOf witness).done = false ∧ (Rules.closeWaitOf witness).tell = ["c1"] := by
  decide

end Unlisted

/-! ## CL-5 -/

namespace Null

/-- The stored answer is JSON `null`. -/
def witness : Facts := { clean with read := some ⟨2, ⟨5, 0⟩, "", .null⟩ }

def judge (f : Facts) : Wait :=
  Rules.closeWaitOf { f with read := f.read.map fun r =>
    { r with answer := match r.answer with
      | .null => .decoded ⟨[], none, none, []⟩
      | other => other } }

theorem refutes : ¬ Rules.Sound judge := by
  intro h
  obtain ⟨⟨r, a, hr, -, ha, -⟩, -⟩ := h witness (by decide)
  simp only [witness, clean, Option.some.injEq] at hr
  subst hr
  simp at ha

theorem control : (Rules.closeWaitOf witness).done = false := by decide

end Null

/-! ## CL-18/20 -/

namespace TimeOnly

/-- The issue has no entry (zero), and the read is of generation 1 while the issue is of 2. -/
def witness : Facts :=
  { clean with entered := Time.zero, enteredGeneration := 0, read := some ⟨1, ⟨5, 0⟩, "", .decoded ⟨[], none, none, []⟩⟩ }

/-- The prior reading of the read: by its time alone. -/
def fresh (f : Facts) : Option CheckReadAnswer :=
  match f.read with
  | none => none
  | some r =>
    if r.failure != "" || !r.readAt.after f.entered then none
    else match r.answer with
      | .decoded a => some a
      | _ => none

def judge : Facts → Wait := closeWaitBy fresh

theorem refutes : ¬ Rules.Sound judge := by
  intro h
  obtain ⟨⟨-, -, -, -, -, -, hz, -⟩, -⟩ := h witness (by decide)
  revert hz
  decide

theorem control : (Rules.closeWaitOf witness).done = false := by decide

end TimeOnly

/-! ## CL-24 -/

namespace Prefiltered

/-- Production checking is on; the generation's check of m1 closed as recorded, and a
result-triggered assessment of m1 (`relookSeq` 1) that no corrective merge replaced is still
open. -/
def witness : Facts :=
  { clean with productionOn := true,
               production := [⟨"o/r", 1, "m1", some ⟨6, 0⟩, CheckRecorded, 2, 0⟩, ⟨"o/r", 1, "m1", none, "", 2, 1⟩] }

/-- A filter before the judge that drops every result-triggered assessment. -/
def judge (f : Facts) : Wait := Rules.closeWaitOf { f with production := f.production.filter (·.relookSeq == 0) }

theorem refutes : ¬ Rules.Sound judge := by
  intro h
  obtain ⟨-, hprod, -⟩ := h witness (by decide)
  obtain ⟨-, hall⟩ := hprod rfl
  have := hall ⟨"o/r", 1, "m1", none, "", 2, 1⟩ (by simp [witness]) (by decide) (by decide) (by decide)
  simp at this

theorem control : (Rules.closeWaitOf witness).done = false := by decide

end Prefiltered

/-! ## CL-27 -/

namespace CheckReason

/-- An open check row names `c9`, which the answer does not list. -/
def witness : Facts := { clean with defects := [⟨3, DefectKindCheck, "c9", none, none⟩] }

/-- The prior reading: an open check row is answered by the read, whatever it lists. -/
def judge (f : Facts) : Wait := Rules.closeWaitOf { f with defects := f.defects.filter (·.kind != DefectKindCheck) }

theorem refutes : ¬ Rules.Sound judge := by
  intro h
  obtain ⟨⟨r, a, hr, -, ha, -, -, -, -, -, -, hcheck⟩, -⟩ := h witness (by decide)
  simp only [witness, clean, Option.some.injEq] at hr
  subst hr
  simp only [Answer.decoded.injEq] at ha
  subst ha
  obtain ⟨c, hc, -⟩ := hcheck ⟨3, DefectKindCheck, "c9", none, none⟩ (by simp [witness]) rfl rfl
  simp at hc

theorem control : (Rules.closeWaitOf witness).done = false := by decide

end CheckReason

/-! ## CL-1's tell -/

namespace TellEvery

def judge (f : Facts) : Wait := { Rules.closeWaitOf f with tell := (Rules.closeWaitOf f).unlisted }

theorem refutes : ¬ TellsOnce judge := by
  intro h
  have := h "c1" [Unlisted.witness, Unlisted.witness] (by simp) (by
    intro f hf
    simp only [List.mem_cons, List.not_mem_nil, or_false, or_self] at hf
    subst hf
    exact ⟨Unlisted.answer, by decide, by decide⟩)
  revert this
  decide

theorem control : (tellsOf Rules.closeWaitOf [] [Unlisted.witness, Unlisted.witness]).countP (fun t => t.contains "c1") = 1 := by
  decide

end TellEvery

/-! ## CL-18/20's boot -/

namespace BootRestamp

/-- The boot stamps every issue's entry. -/
def boot (now : Time) (f : Facts) : Facts := { f with entered := now, enteredGeneration := f.generation }

theorem refutes : ¬ ∀ now f, f.entered.isZero = false → f.enteredGeneration = f.generation → boot now f = f := by
  intro h
  have := h ⟨9, 0⟩ clean (by decide) (by decide)
  revert this
  decide

theorem control : bootStamp ⟨9, 0⟩ clean = clean := boot_keeps _ _ (by decide) (by decide)

end BootRestamp

namespace BootZeroOnly

/-- The boot stamps only a missing entry, and keeps one of another generation, as an entry an
earlier release stored with no generation is: no read of that issue would ever count. -/
def boot (now : Time) (f : Facts) : Facts :=
  if f.entered.isZero then { f with entered := now, enteredGeneration := f.generation } else f

/-- `clean` with an entry stored by an earlier release, which names no generation. -/
def legacy : Facts := { clean with enteredGeneration := 0 }

theorem refutes : ¬ ∀ now f, f.enteredGeneration ≠ f.generation → (boot now f).enteredGeneration = f.generation := by
  intro h
  have := h ⟨9, 0⟩ legacy (by decide)
  revert this
  decide

theorem control : (bootStamp ⟨9, 0⟩ legacy).enteredGeneration = legacy.generation ∧
    (Rules.closeWaitOf legacy).unread = true := ⟨(boot_stamps _ _ (Or.inr (by decide))).2, by decide⟩

end BootZeroOnly

/-! ## The axioms check -/

/-- info: 'Close.Faults.RuleFaults.Unlisted.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Unlisted.refutes
/-- info: 'Close.Faults.RuleFaults.Unlisted.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Unlisted.control
/-- info: 'Close.Faults.RuleFaults.Null.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Null.refutes
/-- info: 'Close.Faults.RuleFaults.Null.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Null.control
/-- info: 'Close.Faults.RuleFaults.TimeOnly.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms TimeOnly.refutes
/-- info: 'Close.Faults.RuleFaults.TimeOnly.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms TimeOnly.control
/-- info: 'Close.Faults.RuleFaults.Prefiltered.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Prefiltered.refutes
/-- info: 'Close.Faults.RuleFaults.Prefiltered.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Prefiltered.control
/-- info: 'Close.Faults.RuleFaults.CheckReason.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CheckReason.refutes
/-- info: 'Close.Faults.RuleFaults.CheckReason.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CheckReason.control
/-- info: 'Close.Faults.RuleFaults.TellEvery.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms TellEvery.refutes
/-- info: 'Close.Faults.RuleFaults.TellEvery.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms TellEvery.control
/-- info: 'Close.Faults.RuleFaults.BootRestamp.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms BootRestamp.refutes
/-- info: 'Close.Faults.RuleFaults.BootRestamp.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms BootRestamp.control
/-- info: 'Close.Faults.RuleFaults.BootZeroOnly.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms BootZeroOnly.refutes
/-- info: 'Close.Faults.RuleFaults.BootZeroOnly.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms BootZeroOnly.control

end Close.Faults.RuleFaults
