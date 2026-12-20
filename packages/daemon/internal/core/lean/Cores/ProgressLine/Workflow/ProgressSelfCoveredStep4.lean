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
    Q (Id.run (forIn l init f >>= k)) :=
  hk _ (forIn_invariant l init f (fun p => (p.1 = none ∨ p.1 = some c) ∧ I p.2) h0 hs)

theorem put_loop_frame {x : Stepping} (hF : SelfFrame x.s) (l : List Attestation)
    (hl : ∀ a ∈ l, RowOK x.s.tasks x.s.attests a) :
    RP x (true, Id.run (forIn l x fun a st' => pure (ForInStep.yield
      { st' with s.evidence := putAttestation st'.s.evidence a }))) :=
  C5Reach.forIn_keep (fun q : Stepping => SelfFrame q.s ∧ q.s.tasks = x.s.tasks ∧ q.s.attests = x.s.attests)
    ⟨hF, rfl, rfl⟩ (fun a ha b hb => ⟨frame_put hb.1 (by rw [hb.2.1, hb.2.2]; exact hl a ha), hb.2.1, hb.2.2⟩)

/-- **A round's approval keeps the frame**: each row it writes is a pass at its input's passed head
(`Review.lean:378-380`). -/
theorem approve_frame {x : Stepping} {t : Task} {row : Row} (hF : SelfFrame x.s) :
    RP x (Workflow.approveAttestation x t row) := by
  unfold Workflow.approveAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact ⟨hF, rfl, rfl⟩
  split
  · exact ⟨hF, rfl, rfl⟩
  · refine bind_forIn_acc (c := (false, x)) (init := (none, [])) (Q := RP x)
      (I := fun acc : List Attestation => ∀ a ∈ acc, RowOK x.s.tasks x.s.attests a) _ _ _
      ⟨Or.inl rfl, fun _ h => absurd h List.not_mem_nil⟩ ?_ ?_
    · rintro id b ⟨-, hb2⟩
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first
        | exact ⟨Or.inr rfl, hb2⟩
        | refine ⟨Or.inl rfl, fun a ha => ?_⟩
          rcases List.mem_append.mp ha with ha | ha
          · exact hb2 a ha
          · rw [List.mem_singleton.mp ha]
            exact rowOK_pass hF.nodup rfl rfl
    · rintro p ⟨hp | hp, hI⟩
      · simp only [hp]
        exact put_loop_frame hF _ hI
      · simp only [hp]
        exact ⟨hF, rfl, rfl⟩

/-- **A round's approval of a task that implements writes its own current pass** where its attestation reads its own
place and the evidence's own row there is no newer than the reviewer's run: the one input it attests is its own
(`attested_of_att`), and its row, of the join attempt and that run's entry, is the row of its key (`own_put_fresh`). -/
theorem approve_own {x : Stepping} {t : Task} {row : Row} (hF : SelfFrame x.s) (ht : t ∈ x.s.tasks)
    (himp : implements t = true) (ha : AttAt x.s.attests t t.«at»)
    (hf : FreshAt x.s.evidence t t.«at» (entryRun x.s.runs t.id (rolePlace t Reviewer) Reviewer).1.entry)
    (h1 : (Workflow.approveAttestation x t row).1 = true) :
    OwnAt (Workflow.approveAttestation x t row).2.s.evidence t t.«at» := by
  have hin := attested_of_att (s := x.s) himp ha
  have hp : (taskOf x.s.tasks t.id).1.passedHead = t.passedHead := by
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem ht
    have := taskOf_getD hF.nodup hj
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some] at this
    rw [this]
  revert h1
  unfold Workflow.approveAttestation
  simp only [hin, Id.run_pure, Id.run_bind, List.forIn_cons, List.forIn_nil]
  split
  · intro _
    rename_i hh _
    simp at hh
  split
  · intro h1
    simp at h1
  split
  · intro h1
    simp at h1
  split
  · intro h1
    simp at h1
  intro _
  simp only [pure_bind, bind_pure, List.forIn_cons, List.forIn_nil, List.nil_append, Id.run_pure, Id.run_bind]
  unfold OwnAt
  rw [own_put_fresh hF.sorted hf rfl rfl rfl rfl rfl]
  exact ⟨rfl, hp, rfl⟩

/-- **A round's rejection keeps the frame**: the one row it writes is a fail of an attester that implements nothing
(`Review.lean:428-429, 452-455`). -/
theorem reject_frame {x : Stepping} {t : Task} {row : Row} (hF : SelfFrame x.s) (ht : t ∈ x.s.tasks) :
    RP x (Workflow.rejectedAttestation x t row) := by
  unfold Workflow.rejectedAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact ⟨hF, rfl, rfl⟩
  split
  · exact ⟨hF, rfl, rfl⟩
  rename_i hi
  have himp : implements t = false := by simpa using hi
  split
  · exact ⟨hF, rfl, rfl⟩
  split
  · refine bind_forIn_opt (c := (false, x)) (init := (none, ())) (Q := RP x) _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first
        | exact Or.inr rfl
        | exact Or.inl rfl
        | exact hb
    · rintro p (hp | hp) <;> simp only [hp] <;> exact ⟨hF, rfl, rfl⟩
  repeat' split
  all_goals first
    | exact ⟨hF, rfl, rfl⟩
    | exact ⟨frame_put hF (rowOK_of_attester hF.nodup ht himp rfl), rfl, rfl⟩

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
    SelfFrame (Workflow.settleRound x ti row before at' c n w).s := by
  have ht : x.s.tasks.getD ti default ∈ x.s.tasks := getD_mem' hti
  have hR := KS.refl x hF
  have hRj := reject_frame (row := row) hF ht
  have hAp := approve_frame (t := x.s.tasks.getD ti default) (row := row) hF
  have hApO := fun himp ha h1 => approve_own (row := row) hF ht himp ha (hfr himp ha) h1
  ok_unfold [Workflow.settleRound]
  generalize Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row = Rj at hRj ⊢
  generalize Workflow.approveAttestation x (x.s.tasks.getD ti default) row = Ap at hAp hApO ⊢
  obtain ⟨hRjF, hRjT, hRjA⟩ := hRj
  obtain ⟨hApF, hApT, hApA⟩ := hAp
  have hmove : MoveOK Ap.2 Ap.2 ti → Ap.1 = true → MoveOK Ap.2 Ap.2 ti := fun h _ => h
  split
  · split
    · exact KS.frame hRjF (KS.openRound (KS.tellRejection (KS.refl _ hRjF)))
    · exact KS.frame hRjF (KS.returnWork hRjF (KS.refl _ hRjF) (by rw [hRjT]; exact hti) (by rw [hRjT]; exact hnp)
        (fun h => absurd h (by decide)))
  · split
    · split
      · exact KS.frame hApF (KS.openRound (KS.refl _ hApF))
      · rename_i h1
        have h1' : Ap.1 = true := by simpa using h1
        refine KS.frame hApF (KS.moveOn hApF (KS.refl _ hApF) ?_ (by rw [hApT]; exact hti))
        intro himp ha
        rw [hApT] at himp ha ⊢
        rw [hApA] at ha
        exact hApO himp ha h1'
    · split
      · split
        · exact KS.frame hF (KS.openRound (KS.tellStuckMergeState hR))
        · exact KS.frame hF (KS.openRound (KS.stuckRound hR))
      · exact KS.frame hF (KS.openRound hR)

end SelfCovStep

end Workflow

end ProgressLine
