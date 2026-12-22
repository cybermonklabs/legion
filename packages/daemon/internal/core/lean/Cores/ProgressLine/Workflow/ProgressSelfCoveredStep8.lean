import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep7
import Cores.ProgressLine.Workflow.Progress

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the engine's review writes and every core event (INFRA-6532)

The engine's review handler and its round settle keep the frame where the round of the reviewed task is fresh
(`reviewHandler_frame`, `roundSettle_frame`, over `engineSettleReview_frame`). `step_selfFrame`: every core event keeps
`SelfFrame`, a report under its contracts (`ReportOK`). The engine writes of `Fact.lean` and the act, fact and run
levels are in `ProgressSelfCoveredStep11.lean`.
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-! ## The review writes -/

@[simp] theorem seeReview_s (st : Stepping) (v : ReviewFact) :
    (seeReview st v).s = { st.s with movedAt := (seeReview st v).s.movedAt } := by sorry

theorem settle_frame_of {s : State} {st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} {y : Stepping} (hF : SelfFrame s) (ht : st.s.tasks = s.tasks) (he : st.s.evidence = s.evidence)
    (ha : st.s.attests = s.attests) (hr : st.s.runs = s.runs) (hti : ti < s.tasks.length) (hfr : RoundFreshAt s ti)
    (hy : engineSettleReview st ti row before said answered = some y) : SelfFrame y.s := by sorry

/-- **Engine-write condition (the round's reviewer run is no older than the task's own evidence at its place).** Where
the round's task implements and its attestation reads its place, its own row there is of an earlier join attempt, or of
its join attempt and an entry no later than its reviewer's run. The engine's approval reads the reviewer's run at the
task's walk (`entryRunOn`, `workflow/attestation.go:180`; `workflow/review.go:1066-1070`) and writes the task's own pass
at that run's entry and the task's join attempt (`attestation.go:203-205`), which `record.PutAttestation` stores only
where the row it holds is no newer (`record/attestations.go:282-296`), and the transition moves the task on either way
(`review.go:1775`). [INFERENCE: every own row at a place is a completion's or an approval's of a run at that place, at
its entry and the join attempt then, and a place's run entries and a task's join attempts only grow, so the run
`entryRunOn` reads is no older; not read in the Go.] -/
def RoundFresh (s : State) (task : String) : Prop := RoundFreshAt s (taskIndex s.tasks task).1

/-- **The engine's settle of a task's review round keeps the frame** where its round is fresh. -/
theorem roundSettle_frame (s : State) (at' : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) (hF : SelfFrame s) (hfr : RoundFresh s task) :
    SelfFrame (Progress.roundSettle s at' task before said answered).1 := by sorry

theorem frame_fst_ite {c : Prop} [Decidable c] {a b : State × List Effect} (ha : SelfFrame a.1)
    (hb : SelfFrame b.1) : SelfFrame (if c then a else b).1 := by sorry

/-- The handler's exit after its settle: the settle's state, or, where it errs, the state it read. -/
theorem frame_settleMatch {s : State} {o : Option Stepping} (hF : SelfFrame s)
    (h : ∀ st, o = some st → SelfFrame st.s) :
    SelfFrame (match o with
      | some settled => (settled.s, settled.effects)
      | none => ((s, []) : State × List Effect)).1 := by sorry

/-- A stepping whose state keeps the tasks, the evidence, the plan and the runs of `s`: what the handler's writes of
rows, linked pull requests and the move time leave. -/
def SameCore (x : Stepping) (s : State) : Prop :=
  x.s.tasks = s.tasks ∧ x.s.evidence = s.evidence ∧ x.s.attests = s.attests ∧ x.s.runs = s.runs

theorem settle_frame_core {s : State} {x : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} {y : Stepping} (hF : SelfFrame s) (hc : SameCore x s) (hti : ti < s.tasks.length)
    (hfr : RoundFreshAt s ti) (hy : engineSettleReview x ti row before said answered = some y) : SelfFrame y.s := by sorry

set_option maxHeartbeats 1000000 in
/-- **The engine's review handler keeps the frame** where the round of the reviewed task is fresh: each exit is the
state it read, a stepping it reached by writes of rows, linked pull requests and the move time (`SameCore`), or the
settle of the round from one (`engineSettleReview_frame`); where that settle errs, the state it read. -/
theorem reviewHandler_frame (s : State) (at' : Core.Time) (v : ReviewFact) (hF : SelfFrame s)
    (hfr : RoundFresh s v.task) : SelfFrame (_root_.ProgressLine.Workflow.reviewHandler s at' v).1 := by sorry

/-! ## Every event -/

/-- **Every core event keeps the frame**, a report under its contracts (`ReportOK`). -/
theorem step_selfFrame (s : State) (e : Event) (hF : SelfFrame s) (hR : e.kind = EventReport → ReportOK s e.report) :
    SelfFrame (step s e).1 := by sorry

end SelfCovStep

end Workflow


end ProgressLine
