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
  | _, _, [], h => ⟨trivial, h.2⟩
  | s, _, .event e :: acts, h => by
    obtain ⟨-, -, -, h⟩ := h
    exact writesOK_of_actsOK (step s e).1 _ acts h
  | _, _, .write s' :: acts, h => by
    obtain ⟨-, Q, R, hw, hC, -, -, h⟩ := h
    obtain ⟨h1, h2⟩ := writesOK_of_actsOK s' _ acts h
    exact ⟨⟨⟨Q, R, hw⟩, hC.1.1, h1⟩, h2⟩

/-- **A list of acts keeps `PullKept`** and the tasks' distinct ids, under its loads. -/
theorem acts_pullKept : ∀ (s : State) (acts : List Act), PullKept s → (s.tasks.map (·.id)).Nodup →
    WritesOK s acts → Heads.ActsHeads s acts → ActsPullOf step s acts →
    PullKept (runActs step s acts) ∧ ((runActs step s acts).tasks.map (·.id)).Nodup
  | _, [], hK, hN, _, _, _ => ⟨hK, hN⟩
  | s, .event e :: acts, hK, hN, hW, ⟨_, _, hH⟩, ⟨hR, hP, hPs⟩ =>
    acts_pullKept (step s e).1 acts (PullKeptStep.step_pullKept s e hK hN hR hP) (Heads.step_nodup s e hN) hW hH hPs
  | s, .write s' :: acts, hK, hN, ⟨⟨_, _, hw⟩, hN', hW⟩, ⟨hs, hH⟩, ⟨hL, hPs⟩ =>
    acts_pullKept s' acts ⟨hL.1, hL.2.1, hL.2.2, PullKeptWrite.write_mergerKept hw hK hN hL.2.1, hs⟩ hN' hW hH hPs

/-- **A fact keeps `PullKept`**: its acts, the close's settle, the close's acts, the agents' availability and the acts
after it, under the fact's loads. -/
theorem factOf_pullKept {s : State} {acts : List Act} {at_ : Core.Time} {mid post : List Act} (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hF : FactActs step at_ mid post s [] acts) (hH : Heads.ActsHeads s acts)
    (hHc : Heads.ActsHeads (step (runActs step s acts) (NewSettle at_)).1 mid)
    (hHp : Heads.ActsHeads (availOf step (runActs step s acts) at_ mid) post) (hP : ActsPullOf step s acts)
    (hPc : ActsPullOf step (step (runActs step s acts) (NewSettle at_)).1 mid)
    (hPp : ActsPullOf step (availOf step (runActs step s acts) at_ mid) post) :
    PullKept (factOf step s acts at_ mid post) := by
  obtain ⟨hW, hC⟩ := writesOK_of_actsOK s [] acts hF
  obtain ⟨hK1, hN1⟩ := acts_pullKept s acts hK hN hW hH hP
  have hK2 := PullKeptStep.step_pullKept _ (NewSettle at_) hK1 hN1
    (fun h => absurd h (show EventSettle ≠ EventReport by decide))
    (fun h => absurd h (show EventSettle ≠ EventPullRequest by decide))
  have hN2 := Heads.step_nodup _ (NewSettle at_) hN1
  obtain ⟨hWc, -, hpost⟩ := writesOK_of_actsOK _ [] mid hC.2
  obtain ⟨hK3, hN3⟩ := acts_pullKept _ mid hK2 hN2 hWc hHc hPc
  have hK4 := PullKeptStep.step_pullKept _
    (NewAgentAvailable at_ (step (runActs step s acts) (NewSettle at_)).1.generation) hK3 hN3
    (fun h => absurd h (show EventAgentAvailable ≠ EventReport by decide))
    (fun h => absurd h (show EventAgentAvailable ≠ EventPullRequest by decide))
  have hN4 := Heads.step_nodup _ (NewAgentAvailable at_ (step (runActs step s acts) (NewSettle at_)).1.generation) hN3
  obtain ⟨hWp, -⟩ := writesOK_of_actsOK _ [] post hpost
  exact (acts_pullKept _ post hK4 hN4 hWp hHp hPp).1

end PullKeptFact

end Workflow

/--
info: 'ProgressLine.Workflow.PullKeptFact.factOf_pullKept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.PullKeptFact.factOf_pullKept

end ProgressLine
