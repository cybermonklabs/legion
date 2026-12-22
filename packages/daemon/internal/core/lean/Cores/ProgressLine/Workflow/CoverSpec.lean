import Cores.Workflow.Step
import Cores.ProgressLine.StubMirror

namespace ProgressLine
open _root_.Workflow

/-!
# What `attesterCovered` answers, read at each place it reads

`attesterCovered_spec`: where `attesterCovered` answers true, at each attesting place of the task's line no input the
step there reads is one the gate refuses (`coverBad`). `stale_not_covered`: an attester whose own evidence is stale
(`ownEvidenceStale`, LEGION's decision of 2026-12-18 07:39Z) is not covered. The settle's proof (`SettleAttest.lean`)
reads the second, so a passed attester with stale evidence is never made done before the settle rejoins it; the
done-only proof (`DoneOnly.lean`) reads the first. `forIn_pos_early`, the early-leaving loop both read, stands here for
both.
-/

namespace Workflow

/-- A loop that may leave early, read at its place in the list: it leaves early with a value `Q` holds of, or runs
to its end with one `P` holds of at the list's length. -/
theorem forIn_pos_early {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (Q : β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ Q b')) :
    Q (forIn l init f).run ∨ P l.length (forIn l init f).run := by sorry

namespace DoneOnly

theorem evidenceOf_found {ev : List Attestation} {a b : String} {p : Int64} (h : (evidenceOf ev a b p).2 = true) :
    (evidenceOf ev a b p).1 ∈ ev ∧ (evidenceOf ev a b p).1.task = a ∧ (evidenceOf ev a b p).1.attester = b ∧
      (evidenceOf ev a b p).1.position = p := by sorry

/-- A loop of an `Option Bool` early answer that never answers `some false` ran every pass, each keeping `P`. -/
theorem forIn_early_ne {α β : Type} [Inhabited α] {l : List α} {init : Option Bool × β}
    {f : α → Option Bool × β → Id (ForInStep (Option Bool × β))} (P : Nat → Option Bool × β → Prop)
    (hne : (Id.run (forIn l init f)).1 ≠ some false) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ b'.1 = some false)) :
    P l.length (Id.run (forIn l init f)) := by sorry

/-- A loop that stops with `some false` at the first element `bad` names: it stops so, or no element is bad. -/
theorem forIn_bad {α : Type} [Inhabited α] (l : List α) (bad : α → Bool) :
    (Id.run (forIn l ((none : Option Bool), ()) fun a _ =>
      if bad a = true then pure (ForInStep.done (some false, ())) else pure (ForInStep.yield (none, ())))) =
      (some false, ()) ∨
    ((Id.run (forIn l ((none : Option Bool), ()) fun a _ =>
      if bad a = true then pure (ForInStep.done (some false, ())) else pure (ForInStep.yield (none, ())))) =
      (none, ()) ∧ ∀ a ∈ l, bad a = false) := by sorry

/-- What `attesterCovered`'s inner loop refuses an input for. -/
def coverBad (s : State) (X : Task) (p : Int64) (id : String) : Bool :=
  !(evidenceOf s.evidence id X.id p).snd || (taskOf s.tasks id).fst.passedHead == "" ||
    id != X.id && !stepsPassed (taskOf s.tasks id).fst ||
    (evidenceOf s.evidence id X.id p).fst.sourceHead != (taskOf s.tasks id).fst.passedHead ||
    (evidenceOf s.evidence id X.id p).fst.verdict != VerdictPass ||
    (evidenceOf s.evidence id X.id p).fst.readHead == ""

theorem ofNat_succ' (k : Nat) : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := by sorry

theorem ne_of_eq_some_true {o : Option Bool} (h : o = some true) : o ≠ some false := by sorry

theorem ne_of_eq_none {o : Option Bool} (h : o = none) : o ≠ some false := by sorry

/-- What `attesterCovered` answers, at each place its loop reads: at the place `k + 1` of a step, the gate refuses
no input the step attests. -/
theorem attesterCovered_spec {s : State} {X : Task} (h : attesterCovered s X = true) :
    ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
      ∀ id ∈ attestedInputs s X (Int64.ofNat (k + 1)), coverBad s X (Int64.ofNat (k + 1)) id = false := by sorry

/-- A stale own evidence row (`ownEvidenceStaleAt`) is one the gate refuses (`coverBad`). -/
theorem coverBad_of_stale {s : State} {X : Task} {p : Int64} {id : String}
    (h : ownEvidenceStaleAt s X p id = true) : coverBad s X p id = true := by sorry

/-- An attester whose own evidence is stale is not covered. -/
theorem stale_not_covered {s : State} {X : Task} (h : ownEvidenceStale s X = true) : attesterCovered s X = false := by sorry

end DoneOnly

end Workflow

end ProgressLine
