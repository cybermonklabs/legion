import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep3

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: a review round (INFRA-6532)

A round's approval writes passes at each input's passed head (`approve_frame`); where the reviewing task implements
and its attestation reads its own place, its own pass is the row of its key after the approval, where the evidence's
own row there is no newer than the reviewer's run (`approve_own`). A round's rejection writes one fail, of an attester
that implements nothing (`reject_frame`). So a round (`settleRound`) keeps `SelfFrame` (`settleRound_frame`).
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-- What a function of a stepping that writes the evidence leaves: the frame, and the tasks and the plan as they were. -/
def RP (x : Stepping) (p : Bool × Stepping) : Prop :=
  SelfFrame p.2.s ∧ p.2.s.tasks = x.s.tasks ∧ p.2.s.attests = x.s.attests

/-- A loop that either goes on with no answer or stops with the one answer `c`, its accumulator keeping `I`, and what
follows it. -/
theorem bind_forIn_acc {α γ δ : Type} {c : Bool × Stepping} {Q : δ → Prop} {I : γ → Prop}
    (l : List α) (init : Option (Bool × Stepping) × γ)
    (f : α → Option (Bool × Stepping) × γ → Id (ForInStep (Option (Bool × Stepping) × γ)))
    (k : Option (Bool × Stepping) × γ → Id δ)
    (h0 : (init.1 = none ∨ init.1 = some c) ∧ I init.2)
    (hs : ∀ a b, (b.1 = none ∨ b.1 = some c) ∧ I b.2 →
      ((ForInStep.run (f a b)).1 = none ∨ (ForInStep.run (f a b)).1 = some c) ∧ I (ForInStep.run (f a b)).2)
    (hk : ∀ p : Option (Bool × Stepping) × γ, (p.1 = none ∨ p.1 = some c) ∧ I p.2 → Q (k p)) :
    Q (Id.run (forIn l init f >>= k)) := by sorry

theorem put_loop_frame {x : Stepping} (hF : SelfFrame x.s) (l : List Attestation)
    (hl : ∀ a ∈ l, RowOK x.s.tasks x.s.attests a) :
    RP x (true, Id.run (forIn l x fun a st' => pure (ForInStep.yield
      { st' with s.evidence := putAttestation st'.s.evidence a }))) := by sorry

/-- **A round's approval keeps the frame**: each row it writes is a pass at its input's passed head
(`Review.lean:378-380`). -/
theorem approve_frame {x : Stepping} {t : Task} {row : Row} (hF : SelfFrame x.s) :
    RP x (Workflow.approveAttestation x t row) := by sorry

/-- **A round's approval of a task that implements writes its own current pass** where its attestation reads its own
place and the evidence's own row there is no newer than the reviewer's run: the one input it attests is its own
(`attested_of_att`), and its row, of the join attempt and that run's entry, is the row of its key (`own_put_fresh`). -/
theorem approve_own {x : Stepping} {t : Task} {row : Row} (hF : SelfFrame x.s) (ht : t ∈ x.s.tasks)
    (himp : implements t = true) (ha : AttAt x.s.attests t t.«at»)
    (hf : FreshAt x.s.evidence t t.«at» (entryRun x.s.runs t.id (rolePlace t Reviewer) Reviewer).1.entry)
    (h1 : (Workflow.approveAttestation x t row).1 = true) :
    OwnAt (Workflow.approveAttestation x t row).2.s.evidence t t.«at» := by sorry

/-- **A round's rejection keeps the frame**: the one row it writes is a fail of an attester that implements nothing
(`Review.lean:428-429, 452-455`). -/
theorem reject_frame {x : Stepping} {t : Task} {row : Row} (hF : SelfFrame x.s) (ht : t ∈ x.s.tasks) :
    RP x (Workflow.rejectedAttestation x t row) := by sorry

/-- **A review round keeps the frame**, where its task stands in the list, has not passed, and, where it implements and
its attestation reads its place, the evidence's own row of it there is no newer than its reviewer's run (`FreshAt`). -/
theorem settleRound_frame {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (hF : SelfFrame x.s) (hti : ti < x.s.tasks.length)
    (hnp : (x.s.tasks.getD ti default).state ≠ TaskPassed)
    (hfr : implements (x.s.tasks.getD ti default) = true →
      AttAt x.s.attests (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» →
      FreshAt x.s.evidence (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»
        (entryRun x.s.runs (x.s.tasks.getD ti default).id (rolePlace (x.s.tasks.getD ti default) Reviewer)
          Reviewer).1.entry) :
    SelfFrame (Workflow.settleRound x ti row before at' c n w).s := by sorry

end SelfCovStep

end Workflow

end ProgressLine
