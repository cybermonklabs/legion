import Cores.ProgressLine.Workflow.ProgressPullKeptWrite

namespace ProgressLine
open _root_.Workflow

/-!
# `PullKept` over a fact of the copy (INFRA-6532)

`factOf_pullKept`: a fact of the copy's `step` keeps `PullKept` from a state that keeps it with distinct task ids,
where each event and write meets the loads `PullKept` reads (`ActsPullOf`, `ProgressPullKept.lean`), the rows after each
write are sorted (`Heads.ActsHeads`, the loader's order), and the acts meet their contract (`FactActs`, whose writes are
engine writes after which the tasks' ids are distinct, `Rows.Contract`). Each event keeps it (`step_pullKept`), each
write does (`write_mergerKept` beside the loads), and the close's settle, its acts and its agents' availability do.
-/

namespace Workflow

open DoneOnly PassedNoMerge Progress

namespace PullKeptFact

/-- What `PullKept`'s walk over a list of acts reads of their contract: each write an engine write after which the
tasks' ids are distinct. -/
def WritesOK : State → List Act → Prop
  | _, [] => True
  | s, .event e :: acts => WritesOK (step s e).1 acts
  | s, .write s' :: acts => (∃ Q R, EngineWrite s s' Q R) ∧ (s'.tasks.map (·.id)).Nodup ∧ WritesOK s' acts

/-- An act contract (`ActsOK`, `Progress.lean`) gives `WritesOK` and its final condition at the acts' end. -/
theorem writesOK_of_actsOK {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (s : State) (P : List (String × Int64)) (acts : List Act),
      ActsOK step guard final s P acts → WritesOK s acts ∧ final (runActs step s acts)
  := by sorry

/-- **A list of acts keeps `PullKept`** and the tasks' distinct ids, under its loads. -/
theorem acts_pullKept : ∀ (s : State) (acts : List Act), PullKept s → (s.tasks.map (·.id)).Nodup →
    WritesOK s acts → Heads.ActsHeads s acts → ActsPullOf step s acts →
    PullKept (runActs step s acts) ∧ ((runActs step s acts).tasks.map (·.id)).Nodup
  := by sorry

/-- **A fact keeps `PullKept`**: its acts, the close's settle, the close's acts, the agents' availability and the acts
after it, under the fact's loads. -/
theorem factOf_pullKept {s : State} {acts : List Act} {at_ : Core.Time} {mid post : List Act} (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hF : FactActs step at_ mid post s [] acts) (hH : Heads.ActsHeads s acts)
    (hHc : Heads.ActsHeads (step (runActs step s acts) (NewSettle at_)).1 mid)
    (hHp : Heads.ActsHeads (availOf step (runActs step s acts) at_ mid) post) (hP : ActsPullOf step s acts)
    (hPc : ActsPullOf step (step (runActs step s acts) (NewSettle at_)).1 mid)
    (hPp : ActsPullOf step (availOf step (runActs step s acts) at_ mid) post) :
    PullKept (factOf step s acts at_ mid post) := by sorry

end PullKeptFact

end Workflow


end ProgressLine
