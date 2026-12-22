import Cores.Workflow.Step
import Cores.ProgressLine.StubMirror

namespace ProgressLine
open _root_.Workflow

/-!
# The settle of the attestations, pass by pass (INFRA-6532)

LEGION decided at 2026-12-18 01:41Z, on #10082, that `settleAttestations` repeats its whole pass until a pass changes
nothing, bounded by the task count (`settleRounds`, `Step.lean`). The pass is `settlePassDone`: the rerun of the done
attesters (`rerunDone`, LEGION 15:08Z, (b): before the pass reads any gate), then `settlePass` (the finish, then the
rejoins, the gate reads and the moves). This module reads that loop pass by pass, for the proofs of the pass to reach
the settle:

- `passes n st`: `n` passes from `st`, every one of them run.
- `settleRounds_stop`: the loop ran every pass its fuel allows, or it stopped at the first pass that emitted no effect
  and made no task done (`PassQuiet`), and returned that pass's output.
- `settleRounds_inv`, `settle_inv`: a property each pass keeps, the settle keeps.
- `settleRounds_rel`, `settle_rel`: a relation each pass's output stands in to its input, where the relation is
  reflexive and transitive over the inputs a property marks that each pass keeps, holds of the settle's output.
-/

namespace Workflow

namespace SettleRepeat

/-- `n` passes of the settle from `st`, every one run. -/
def passes : Nat → Stepping → Stepping
  | 0, st => st
  | n + 1, st => passes n (settlePassDone st)

theorem passes_succ' : ∀ (n : Nat) (st : Stepping), passes (n + 1) st = settlePassDone (passes n st)
  := by sorry

/-- The loop's stop test (`settleRounds`): the pass from `x` emitted no effect and made no task done. -/
def PassQuiet (x : Stepping) : Prop :=
  (settlePassDone x).effects.length = x.effects.length ∧ doneTasks (settlePassDone x).s.tasks = doneTasks x.s.tasks

instance (x : Stepping) : Decidable (PassQuiet x) := by unfold PassQuiet; infer_instance

/-- The loop ran every pass its fuel allows, none of them quiet, or it stopped at the first quiet pass and returned that
pass's output. -/
theorem settleRounds_stop : ∀ (f : Nat) (st : Stepping),
    ((∀ i, i < f → ¬ PassQuiet (passes i st)) ∧ settleRounds f st = passes f st) ∨
      ∃ k, k < f ∧ PassQuiet (passes k st) ∧ (∀ i, i < k → ¬ PassQuiet (passes i st)) ∧
        settleRounds f st = settlePassDone (passes k st)
  := by sorry

/-- A property each pass keeps, the loop keeps. -/
theorem settleRounds_inv (I : Stepping → Prop) (hI : ∀ x, I x → I (settlePassDone x)) :
    ∀ (f : Nat) (st : Stepping), I st → I (settleRounds f st)
  := by sorry

/-- A property each pass keeps, the settle keeps. -/
theorem settle_inv (I : Stepping → Prop) (hI : ∀ x, I x → I (settlePassDone x)) (st : Stepping) (h : I st) :
    I (settleAttestations st) := by sorry

theorem foldl_inv {α : Type} (f : Stepping → α → Stepping) (I : Stepping → Prop) (hf : ∀ x a, I x → I (f x a)) :
    ∀ (l : List α) (x : Stepping), I x → I (l.foldl f x)
  := by sorry

/-- On a plan that does not attest, or a tree that lingers, the rerun changes nothing. -/
theorem rerunDone_idle (st : Stepping) (h : st.s.attests = false ∨ st.s.lingers = true) : rerunDone st = st := by sorry

/-- A property every rejoin keeps, the rerun of the done attesters keeps. -/
theorem rerunDone_inv (I : Stepping → Prop) (hR : ∀ x ti, I x → I (rejoinAttester x ti)) (st : Stepping)
    (h : I st) : I (rerunDone st) := by sorry

/-- A property every rejoin and the pass keep, each pass of the settle keeps. -/
theorem passDone_inv (I : Stepping → Prop) (hR : ∀ x ti, I x → I (rejoinAttester x ti))
    (hI : ∀ x, I x → I (settlePass x)) (st : Stepping) (h : I st) : I (settlePassDone st) := by sorry

/-- A property every rejoin and the pass keep, the settle keeps. -/
theorem settle_inv2 (I : Stepping → Prop) (hR : ∀ x ti, I x → I (rejoinAttester x ti))
    (hI : ∀ x, I x → I (settlePass x)) (st : Stepping) (h : I st) : I (settleAttestations st) := by sorry

/-- A relation each pass's output stands in to its input, reflexive and transitive over the inputs `I` marks, which
each pass keeps, holds from the loop's input to its output. -/
theorem settleRounds_rel (I : Stepping → Prop) (hI : ∀ x, I x → I (settlePassDone x)) (R : Stepping → Stepping → Prop)
    (hrefl : ∀ x, R x x) (htrans : ∀ a b c, R a b → R b c → R a c) (hstep : ∀ x, I x → R x (settlePassDone x)) :
    ∀ (f : Nat) (st : Stepping), I st → R st (settleRounds f st)
  := by sorry

/-- The same of the settle. -/
theorem settle_rel (I : Stepping → Prop) (hI : ∀ x, I x → I (settlePassDone x)) (R : Stepping → Stepping → Prop)
    (hrefl : ∀ x, R x x) (htrans : ∀ a b c, R a b → R b c → R a c) (hstep : ∀ x, I x → R x (settlePassDone x))
    (st : Stepping) (h : I st) : R st (settleAttestations st) := by sorry

/-- A relation between a stepping and one later in the loop: each pass of an invariant keeps it with its first
argument fixed. -/
theorem settle_from (I : Stepping → Prop) (hI : ∀ x, I x → I (settlePassDone x)) (R : Stepping → Stepping → Prop)
    (hstep : ∀ a x, I x → R a x → R a (settlePassDone x)) (a st : Stepping) (h : I st) (hR : R a st) :
    R a (settleAttestations st) := by sorry

/-- Where the pass from `st` changes nothing, the settle is `st`. -/
theorem settle_of_pass_eq {st : Stepping} (h : settlePassDone st = st) : settleAttestations st = st := by sorry

end SettleRepeat


end Workflow

end ProgressLine
