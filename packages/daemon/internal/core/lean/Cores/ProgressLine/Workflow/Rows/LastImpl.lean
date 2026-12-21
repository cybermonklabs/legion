import Cores.ProgressLine.Workflow.Rows.Return

namespace ProgressLine
open _root_.Workflow

/-!
# A task's last implementing place, read as the rule

`lastImplementation` (`Attest.lean`) scans a task's line from its end. `lastImplementation_spec` says
what it answers for a line shorter than `2 ^ 62` steps: the place of a step of the type implementation
where the line holds one, and 0 where it holds none.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- `lastImplementation`'s loop over the reversed line, from place `p` down. -/
def lastAux : List LineStep → Int64 → Int64
  | [], _ => 0
  | s :: rest, p => if s.implements then p else lastAux rest (p - 1)

theorem lastImplementation_eq (t : Task) : lastImplementation t = lastAux t.line.reverse (Int64.ofNat t.line.length) := by sorry

/-- `lastAux` over the first `n` steps reversed, from place `n`. -/
theorem lastAux_take (line : List LineStep) (hN : line.length < 2 ^ 62) : ∀ n, n ≤ line.length →
    (lastAux (line.take n).reverse (Int64.ofNat n) ≠ 0 →
      ∃ j, j < n ∧ lastAux (line.take n).reverse (Int64.ofNat n) = Int64.ofNat (j + 1) ∧
        (line.getD j default).implements = true) ∧
    ((∃ j, j < n ∧ (line.getD j default).implements = true) → lastAux (line.take n).reverse (Int64.ofNat n) ≠ 0)
  := by sorry

/-- `lastImplementation` read as the rule: where the task's line holds a step of the type implementation,
the place of one such step, and 0 only where it holds none. -/
theorem lastImplementation_spec (t : Task) (hN : t.line.length < 2 ^ 62) :
    (lastImplementation t ≠ 0 → (stepAt t (lastImplementation t)).2 = true ∧
      (stepAt t (lastImplementation t)).1.implements = true) ∧
    (implements t = true → lastImplementation t ≠ 0) := by sorry

end Workflow.Rows

end ProgressLine
