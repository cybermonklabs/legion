import Cores.Workflow.Rows.ReturnWhole
import Cores.Workflow.Faults.ReviewReturnSol

/-! Whole-return re-check: adjacency and episode do not specify an obligation's payload. -/
namespace Workflow.Faults.ReviewReturnWholeSol

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Faults.ReviewReturnSol

/-- Keep the episode, but erase the obligation's actual identity, owner, bound and deadline. -/
def poisonOpen (e : Effect) : Effect :=
  { e with «open» := if e.kind == EffectOpen then { e.«open» with kind := "wrong-kind", subject := "wrong-subject", owner := "wrong-owner", workLimit := Core.StartBound, «until» := 1 } else e.«open» }

theorem poison_episode (e : Effect) : (poisonOpen e).«open».episode = e.«open».episode := by
  unfold poisonOpen
  split <;> rfl

theorem poison_count (id : String) (l : List Effect) :
    (l.map poisonOpen).countP (isStart id) = l.countP (isStart id) := by
  simp only [List.countP_map]; rfl

theorem poison_wrong_count (sp : StartSpec) (l : List Effect) :
    (l.map poisonOpen).countP (wrongStart sp) = l.countP (wrongStart sp) := by
  rw [List.countP_map]
  rfl

theorem poison_opens {l : List Effect} (h : OpensAfter l) : OpensAfter (l.map poisonOpen) := by
  intro k e he hk
  rw [List.getElem?_map] at he
  cases hsrc : l[k]? with
  | none => simp [hsrc] at he
  | some a =>
    simp only [hsrc, Option.map_some, Option.some.injEq] at he
    subst e
    obtain ⟨o, ho, hok, hep⟩ := h k a hsrc hk
    refine ⟨poisonOpen o, by simp only [List.getElem?_map, ho, Option.map_some], hok, ?_⟩
    rw [poison_episode]
    exact hep

theorem poison_ends {l : List Effect} {d : Int64} (h : EndsFailed l d) : EndsFailed (l.map poisonOpen) d := by
  obtain ⟨e, he, hk, hr, hd⟩ := h
  exact ⟨poisonOpen e, by simp only [List.getLast?_map, he, Option.map_some], hk, hr, hd⟩

def poisonedReturn : ReturnFn := withOwnAdded fun _ _ l => l.map poisonOpen

theorem poisoned_return_rule : ReturnRule poisonedReturn := by
  refine withOwnAdded_meets_rule (·.map poisonOpen) (fun i l => (poison_count i l).symm.le)
    (fun _ _ => poison_ends) ?_
  intro l e he
  exact ⟨poisonOpen e, List.mem_map.mpr ⟨e, he, rfl⟩, rfl, rfl⟩

theorem poisoned_return_exact : ReturnExactR2 poisonedReturn := by
  intro before ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  have h' := returnExact_r3 return_exact before ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only [poisonedReturn, withOwnAdded]
  dsimp only at h' ⊢
  by_cases hHeld : (returnAttested before ti c).1 = true
  · simpa only [hHeld, ↓reduceIte] using h'
  simp only [hHeld, ↓reduceIte] at h' ⊢
  let pre := (returnAttested before ti c).2
  generalize returnWork before ti rt c reason ended worked = out at h' ⊢
  obtain ⟨hs, hw, ⟨m, hm⟩, ho⟩ := h'
  have hdrop : out.effects.drop pre.effects.length = m := by rw [← hm, List.drop_left]
  rw [hdrop] at ho ⊢
  refine ⟨fun id => ?_, ?_, fun h => opensAfter_concat h (poison_opens ?_)⟩
  · simpa only [starts, count, List.countP_append, poison_count, ← hm] using hs id
  · simpa only [count, List.countP_append, poison_wrong_count, ← hm] using hw
  · have hEmpty : OpensAfter [] := by intro k e he; simp at he
    simpa only [List.nil_append] using opensAfter_append_right hEmpty ho

theorem poisoned_satisfies_whole : ReturnWholeR2 poisonedReturn := ⟨poisoned_return_rule, poisoned_return_exact⟩

theorem corrupt_open_payload_present :
    let out := poisonedReturn fixing 0 0 default "" default default
    out.effects.any (fun e => e.kind == EffectOpen && e.«open».kind == "wrong-kind" &&
      e.«open».subject == "wrong-subject" && e.«open».owner == "wrong-owner" &&
      e.«open».workLimit == Core.StartBound && e.«open».«until» == 1) = true := by
  decide

/--
info: 'Workflow.Faults.ReviewReturnWholeSol.poisoned_satisfies_whole' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms poisoned_satisfies_whole
/--
info: 'Workflow.Faults.ReviewReturnWholeSol.corrupt_open_payload_present' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms corrupt_open_payload_present

end Workflow.Faults.ReviewReturnWholeSol
