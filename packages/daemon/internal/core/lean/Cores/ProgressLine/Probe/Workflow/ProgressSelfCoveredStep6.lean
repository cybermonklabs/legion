import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep5
import Cores.ProgressLine.Workflow.ProgressReportFrame

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the report (INFRA-6532)

What rule 17 writes before it moves a task (`takenSt`) keeps the frame (`taken_frame`), leaves the report's task with
the fields the clause reads (`taken_task`), and, where a passing completion of a task that implements is of its current
step and its attestation reads that step's place, holds its own current pass there (`taken_own`); at a review, its own
row there is of the reviewer's run (`taken_fresh`). The moves after it (`afterTaken`) keep the frame
(`afterTaken_frame`), and so does every report under its contracts (`report_frame`).
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-- The fields the clause and the walk read of a task. -/
def SameTask (T u : Task) : Prop :=
  T.id = u.id ∧ T.line = u.line ∧ T.state = u.state ∧ T.«at» = u.«at» ∧ T.wait = u.wait ∧
    T.passedHead = u.passedHead ∧ T.joinAttempt = u.joinAttempt

theorem frame_congr {s s' : State} (h : SelfFrame s) (ht : s'.tasks = s.tasks) (he : s'.evidence = s.evidence)
    (ha : s'.attests = s.attests) : SelfFrame s' := by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := h
  refine ⟨by rw [ht]; exact h1, by rw [ht]; exact h2, by rw [he]; exact h3, ?_, ?_, ?_⟩
  · intro u hu
    rw [ht] at hu
    exact h4 u hu
  · intro u hu
    rw [ht] at hu
    rw [he, ha]
    exact h5 u hu
  · intro u hu
    rw [ht] at hu
    exact h6 u hu

theorem keepEvidence_single (X : Stepping) (a : Attestation) :
    (keepEvidence X [a]).s.evidence = putAttestation X.s.evidence a := by
  unfold keepEvidence
  simp only [List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure, pure_bind, bind_pure]

/-- `takenSt`: what rule 17 writes before the evidence keeps the tasks, the evidence, the plan and the runs. -/
theorem takenSt_shape (s : State) (at_ : Core.Time) (r : Report) :
    ∃ X : Stepping, X.s.tasks = s.tasks ∧ X.s.evidence = s.evidence ∧ X.s.attests = s.attests ∧
      X.s.runs = s.runs ∧
      takenSt s at_ r = if (Case.current s r && s.attests) = true then
        keepAttestations X (Case.index s r) r (keptOf s r) else X := by
  refine ⟨closeOwed { ({ (spend { s, effects := [], «at» := at_ } r) with
      s.rows := putRow (spend { s, effects := [], «at» := at_ } r).s.rows (completedRow s at_ r) }) with
      s.movedAt := at_ } (fun o => o.task == (Case.entry s r).task && o.place == (Case.entry s r).place &&
        o.role == r.role && o.entry == (Case.entry s r).entry) Core.Advanced, ?_, ?_, ?_, ?_, ?_⟩
  · rw [closeOwed_eq]; rfl
  · rw [closeOwed_eq]; rfl
  · rw [closeOwed_eq]; rfl
  · rw [closeOwed_eq]; rfl
  · unfold takenSt
    rfl

/-- What a taken report reads of its task and its code. -/
theorem taken_basics {s : State} {r : Report} (hT : Taken s r) (hR : ReportOK s r) :
    Case.index s r < s.tasks.length ∧ Case.task s r ∈ s.tasks ∧ (Case.task s r).id = scopeTask s r ∧
      (Case.task s r).state ≠ TaskPassed ∧ r.serving ≠ 0 ∧
      (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)).2.1 =
        "" := by
  have hO := hT.1.1.1
  obtain ⟨hi, hm, hid⟩ := C5Frames.taskIndex_found (OfTask.bools hO).2.1
  refine ⟨hi, hm, hid, hO.2.2.2, ?_, ?_⟩
  · rcases hO.1.2 with ⟨h0, hf⟩ | ⟨h0, -⟩
    · rw [hR.serving h0] at hf
      exact absurd hf (by decide)
    · exact h0
  · rw [AttestRules.attestationOf_code]
    have h2 := hT.2
    simp only [RefusedLater, not_or] at h2
    exact Classical.not_not.mp h2.2.2.2.2.1

/-- **What rule 17 writes before it moves a task keeps the frame**: a report's rows are of its task's own place, which
waits for nothing and has not passed (`kept_rowOK`), and its read's inputs stand in key order (`ReadSorted`). -/
theorem taken_frame {s : State} {at_ : Core.Time} {r : Report} (hF : SelfFrame s) (hT : Taken s r)
    (hR : ReportOK s r) : SelfFrame (takenSt s at_ r).s := by
  obtain ⟨-, ht, -, hnp, -, -⟩ := taken_basics hT hR
  obtain ⟨X, hXt, hXe, hXa, -, heq⟩ := takenSt_shape s at_ r
  have hX : SelfFrame X.s := frame_congr hF hXt hXe hXa
  rw [heq]
  split
  · refine keep_frame hX ?_ hR.read
    rw [hXt, hXa]
    exact kept_rowOK hF.nodup ht hnp
  · exact hX

/-- **What rule 17 writes before it moves a task leaves the report's task as the clause reads it.** -/
theorem taken_task {s : State} {at_ : Core.Time} {r : Report} (hF : SelfFrame s) (hT : Taken s r)
    (hR : ReportOK s r) :
    (takenSt s at_ r).s.tasks.length = s.tasks.length ∧
      SameTask ((takenSt s at_ r).s.tasks.getD (Case.index s r) default) (Case.task s r) ∧
      (takenSt s at_ r).s.attests = s.attests ∧ (takenSt s at_ r).s.runs = s.runs := by
  obtain ⟨hti, ht, -, hnp, -, -⟩ := taken_basics hT hR
  obtain ⟨X, hXt, hXe, hXa, hXr, heq⟩ := takenSt_shape s at_ r
  obtain ⟨k1, k2, -, -, -, -⟩ := keepEvidence_only X (keptOf s r)
  have hX : SelfFrame X.s := frame_congr hF hXt hXe hXa
  have hKE := keepEvidence_frame (keptOf s r) X hX (by rw [hXt, hXa]; exact kept_rowOK hF.nodup ht hnp)
  have hsame : SameTask (Case.task s r) (Case.task s r) := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  rw [heq]
  split
  · rw [keepAttestations_eq]
    split
    · refine ⟨by rw [k1, hXt], ?_, by rw [hKE.2.2, hXa], by rw [k2, hXr]⟩
      rw [k1, hXt]
      exact hsame
    · refine ⟨by simp only [putTask, List.length_set, k1, hXt], ?_, by rw [← hXa, ← hKE.2.2], by rw [← hXr, ← k2]⟩
      show SameTask (((keepEvidence X (keptOf s r)).s.tasks.set (Case.index s r)
        (joinedOf ((keepEvidence X (keptOf s r)).s.tasks.getD (Case.index s r) default) r)).getD
          (Case.index s r) default) (Case.task s r)
      rw [k1, hXt, List.getD_eq_getElem?_getD, List.getElem?_set_self hti, Option.getD_some, joinedOf_eq]
      exact hsame
  · refine ⟨by rw [hXt], by rw [hXt]; exact hsame, hXa, hXr⟩

/-! ## The report's own row -/

/-- A task standing at a step's phase runs or passed at a step of its line, of that phase. -/
theorem standing_step {t : Task} {p : Phase} (h : standing t = p) (h1 : p ≠ Admitted) (h2 : p ≠ Held)
    (h3 : p ≠ AwaitingChildren) (h4 : p ≠ Verifying) (h5 : p ≠ Done) :
    (t.state = TaskRunning ∨ t.state = TaskPassed) ∧ (stepAt t t.«at»).2 = true ∧ (stepAt t t.«at»).1.phase = p := by
  unfold standing at h
  split at h
  · rename_i hs
    rcases hst : stepAt t t.«at» with ⟨step, ok⟩
    rw [hst] at h
    dsimp only at h
    split at h
    · rename_i hok
      exact ⟨by simpa using hs, hok, h⟩
    · exact absurd h.symm h1
  · split at h
    · exact absurd h.symm h2
    · split at h
      · exact absurd h.symm h3
      · split at h
        · exact absurd h.symm h4
        · exact absurd h.symm h5

theorem rolePlace_at {t : Task} {role : String} (hok : (stepAt t t.«at»).2 = true)
    (hr : (stepAt t t.«at»).1.role = role) : rolePlace t role = t.«at» := by
  unfold rolePlace
  rcases hs : stepAt t t.«at» with ⟨step, ok⟩
  rw [hs] at hok hr
  dsimp only at hok hr
  subst hok hr
  simp

theorem at_ne_zero {t : Task} (hok : (stepAt t t.«at»).2 = true) : t.«at» ≠ 0 := by
  intro h
  have := (stepAt_ok hok).1
  rw [h] at this
  exact this (by decide)

/-- The run a report at its task's own step reads: the role's run at the task's place. -/
theorem entry_at {s : State} {r : Report} (hok : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true)
    (hr : (stepAt (Case.task s r) (Case.task s r).«at»).1.role = r.role) :
    (Case.entry s r).entry = (entryRun s.runs (Case.task s r).id (Case.task s r).«at» r.role).1.entry := by
  have hp := rolePlace_at hok hr
  have h0 : ((Case.task s r).«at» == 0) = false := by simpa using at_ne_zero hok
  simp only [Case.entry, Case.entryOf, Case.entryAt, Case.place, hp, h0, Bool.false_eq_true, ↓reduceIte]

/-- A completion of a task that implements is ready only where its passed head is recorded (`Attest.lean:152-155`). -/
theorem completion_head {s : State} {u : Task} {p : Int64} (himp : implements u = true) (ha : AttAt s.attests u p)
    (hr : (completionInputs s u p).2 = true) : (taskOf s.tasks u.id).1.passedHead ≠ "" := by
  intro he
  revert hr
  unfold completionInputs
  simp only [himp, ↓reduceIte, Id.run_bind]
  rw [keepLoop, attested_of_att himp ha]
  simp [he]

/-- Every row a report keeps at its task's attesting place is of the run's entry and the join attempt
(`Attest.lean:415-416`). -/
theorem attestationsKept_run (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    ∀ a ∈ attestationsKept s t row entry r, a.entry = entry.entry ∧ a.attempt = t.joinAttempt := by
  ok_unfold [attestationsKept]
  refine forIn_inv (fun kept : List Attestation => ∀ a ∈ kept, a.entry = entry.entry ∧ a.attempt = t.joinAttempt)
    (by simp) ?_
  intro id _ b hb
  dsimp only [Id.run, pure, ForInStep.value]
  intro a ha
  rcases List.mem_append.mp ha with ha | ha
  · exact hb a ha
  · rw [List.mem_singleton.mp ha]
    exact ⟨rfl, rfl⟩

/-- Keeping rows each of which, on `u`'s own key at `p`, is of `u`'s join attempt and the entry `e` keeps the evidence
fresh for `e`. -/
theorem fresh_keep {u : Task} {p e : Int64} (kept : List Attestation) (X : Stepping) (hs : EvSorted X.s.evidence)
    (hf : FreshAt X.s.evidence u p e)
    (hk : ∀ a ∈ kept, a.task = u.id → a.attester = u.id → a.position = p → a.attempt = u.joinAttempt ∧ a.entry = e) :
    FreshAt (keepEvidence X kept).s.evidence u p e := by
  unfold keepEvidence
  simp only [Id.run_bind, Id.run_pure, bind_pure]
  refine (C5Reach.forIn_keep (fun q : Stepping => EvSorted q.s.evidence ∧ FreshAt q.s.evidence u p e) ⟨hs, hf⟩
    ?_).2
  intro a ha b hb
  refine ⟨putAttestation_sorted hb.1 a, ?_⟩
  by_cases hm : evMatch u.id u.id p a = true
  · simp only [evMatch, Bool.and_eq_true, beq_iff_eq] at hm
    obtain ⟨⟨h1, h2⟩, h3⟩ := hm
    obtain ⟨h4, h5⟩ := hk a ha h1 h2 h3
    exact freshAt_of_row (own_put_fresh hb.1 hb.2 h1 h2 h3 h4 h5) h4 h5
  · exact freshAt_put_ne hb.2 (Bool.eq_false_iff.mpr hm)

/-- What a report of its task's current step reads where that task implements and its attestation reads its place:
the step's phase is a testing, reviewing or plan role's, the report's role is the step's, its run is the role's run at
that place, its own row there is fresh, and its rows are `attestationsKept`'s. -/
theorem taken_step {s : State} {r : Report} (_hF : SelfFrame s) (hT : Taken s r) (hR : ReportOK s r)
    (hC : Case.current s r = true) (himp : implements (Case.task s r) = true)
    (ha : AttAt s.attests (Case.task s r) (Case.task s r).«at») (hrun : (Case.task s r).state = TaskRunning) :
    (stepAt (Case.task s r) (Case.task s r).«at»).1.role = r.role ∧
      (Case.entry s r).entry = (entryRun s.runs (Case.task s r).id (Case.task s r).«at» r.role).1.entry ∧
      FreshAt s.evidence (Case.task s r) (Case.task s r).«at» (Case.entry s r).entry ∧
      ((stepAt (Case.task s r) (Case.task s r).«at»).1.phase ≠ Retro ∧
        (stepAt (Case.task s r) (Case.task s r).«at»).1.phase ≠ Merging →
        keptOf s r = attestationsKept s (Case.task s r) (Case.row s r) (Case.entry s r) r ∧
          (completionInputs s (Case.task s r) (Case.task s r).«at»).2 = true) := by
  obtain ⟨-, ht, hid, -, hsv, hcode⟩ := taken_basics hT hR
  have hok : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true := ha.2.1
  have hrep : reportedPhase s r (standing (Case.task s r)) = standing (Case.task s r) := by
    have h := hC
    simp only [Case.current, Case.reported, Case.stands, Bool.and_eq_true, beq_iff_eq] at h
    exact h.1
  have hrole : (stepAt (Case.task s r) (Case.task s r).«at»).1.role = r.role := hR.ofStep hrun hok hrep
  have hent := entry_at hok hrole
  obtain ⟨-, hfr⟩ := hR.fresh hsv _ ht hid hrun hrole
  refine ⟨hrole, hent, fun hf => ?_, fun ⟨h1, h2⟩ => ?_⟩
  · rw [hent]
    exact hfr hf
  · have hin := attested_of_att himp ha
    have hsp : isStepPlace (Case.task s r) (Case.task s r).«at» = true := by
      unfold isStepPlace
      rcases hs : stepAt (Case.task s r) (Case.task s r).«at» with ⟨step, ok⟩
      rw [hs] at hok h1 h2
      dsimp only at hok h1 h2
      simp [hok, h1, h2]
    have hlr : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
      unfold lateReviewReport
      rw [himp]
      simp only [Bool.not_true, Bool.and_false, Bool.false_and]
    have hlate : Case.late s r = false := by
      simp only [Case.late, hlr, Bool.and_false]
    have hc' := hcode
    rw [hC, hlate] at hc'
    obtain ⟨hk, hready⟩ := attestationOf_kept (late := false) ha.1 hsp rfl (by rw [hin]; simp) hc'
    refine ⟨?_, hready⟩
    unfold keptOf
    rw [hC, hlate]
    exact hk

/-- **A passing completion of a task that implements, of its current testing or plan role's step, at a place its
attestation reads, leaves its own current pass there**: its row is the pass at its passed head (`attestationsKept_own`,
`headOf_completion`), of the join attempt and the run's entry, which the evidence's own row is no newer than
(`ReportFresh`), so it is the row of its key (`own_put_fresh`). -/
theorem taken_own {s : State} {at_ : Core.Time} {r : Report} (hF : SelfFrame s) (hT : Taken s r)
    (hR : ReportOK s r) (hC : Case.current s r = true)
    (hst : standing (Case.task s r) = Testing ∨ standing (Case.task s r) = StepPhase) (hv : r.verdict = VerdictPass)
    (himp : implements (Case.task s r) = true) (ha : AttAt s.attests (Case.task s r) (Case.task s r).«at») :
    OwnAt (takenSt s at_ r).s.evidence (Case.task s r) (Case.task s r).«at» := by
  obtain ⟨hti, ht, -, hnp, -, -⟩ := taken_basics hT hR
  have hss : ((Case.task s r).state = TaskRunning ∨ (Case.task s r).state = TaskPassed) ∧
      (stepAt (Case.task s r) (Case.task s r).«at»).2 = true ∧
      ((stepAt (Case.task s r) (Case.task s r).«at»).1.phase = Testing ∨
        (stepAt (Case.task s r) (Case.task s r).«at»).1.phase = StepPhase) := by
    rcases hst with h | h
    · obtain ⟨a, b, c⟩ := standing_step h (by decide) (by decide) (by decide) (by decide) (by decide)
      exact ⟨a, b, Or.inl c⟩
    · obtain ⟨a, b, c⟩ := standing_step h (by decide) (by decide) (by decide) (by decide) (by decide)
      exact ⟨a, b, Or.inr c⟩
  obtain ⟨hrp, hok, hph'⟩ := hss
  have hrun : (Case.task s r).state = TaskRunning := hrp.resolve_right hnp
  obtain ⟨hrole, hent, hfresh, hkeep⟩ := taken_step hF hT hR hC himp ha hrun
  obtain ⟨hk, hready⟩ := hkeep ⟨by rcases hph' with h | h <;> rw [h] <;> decide,
    by rcases hph' with h | h <;> rw [h] <;> decide⟩
  have hnr : r.role ≠ Reviewer := by
    rw [← hrole]
    rcases att_phase (hF.lines _ ht).2 ha with ⟨h1, h2⟩ | ⟨h1, -⟩ | ⟨h1, h2⟩
    · rw [h2]; decide
    · rcases hph' with h | h <;> rw [h] at h1 <;> exact absurd h1 (by decide)
    · intro h; rw [h] at h2; exact absurd h2 (by decide)
  have hin := attested_of_att himp ha
  have hkept := attestationsKept_own (row := Case.row s r) (entry := Case.entry s r) hin (by rw [hv]; decide) hnr
  obtain ⟨X, hXt, hXe, hXa, -, heq⟩ := takenSt_shape s at_ r
  have hev : (takenSt s at_ r).s.evidence = (keepEvidence X (keptOf s r)).s.evidence := by
    rw [heq, ite_eq_left_of_eq_true _ _ (by simp [hC, ha.1]), keepAttestations_eq]
    split <;> rfl
  rw [hev, hk, hkept, keepEvidence_single, hXe]
  unfold OwnAt
  rw [own_put_fresh hF.sorted hfresh rfl rfl rfl rfl rfl]
  refine ⟨rfl, ?_, rfl⟩
  show headOf (completionInputs s (Case.task s r) (Case.task s r).«at»).1 (Case.task s r).id = _
  rw [headOf_completion himp ha (completion_head himp ha hready) (hF.joined _ ht), taskOf_getD hF.nodup hti]

/-- **A review of a task that implements, of its current reviewing step, at a place its attestation reads, leaves its
own row there of the reviewer's run**, so the round's approval may write its own pass (`approve_own`). -/
theorem taken_fresh {s : State} {at_ : Core.Time} {r : Report} (hF : SelfFrame s) (hT : Taken s r)
    (hR : ReportOK s r) (hC : Case.current s r = true) (hst : standing (Case.task s r) = Reviewing)
    (himp : implements (Case.task s r) = true) (ha : AttAt s.attests (Case.task s r) (Case.task s r).«at») :
    FreshAt (takenSt s at_ r).s.evidence (Case.task s r) (Case.task s r).«at»
      (entryRun s.runs (Case.task s r).id (rolePlace (Case.task s r) Reviewer) Reviewer).1.entry := by
  obtain ⟨hti, ht, -, hnp, -, -⟩ := taken_basics hT hR
  obtain ⟨hrp, hok, hph⟩ := standing_step hst (by decide) (by decide) (by decide) (by decide) (by decide)
  have hrun : (Case.task s r).state = TaskRunning := hrp.resolve_right hnp
  obtain ⟨hrole, hent, hfresh, hkeep⟩ := taken_step hF hT hR hC himp ha hrun
  obtain ⟨hk, -⟩ := hkeep ⟨by rw [hph]; decide, by rw [hph]; decide⟩
  have hrv : r.role = Reviewer := by
    rw [← hrole]
    rcases att_phase (hF.lines _ ht).2 ha with ⟨h1, -⟩ | ⟨-, h2⟩ | ⟨h1, -⟩
    · rw [hph] at h1; exact absurd h1 (by decide)
    · exact h2
    · rw [hph] at h1; exact absurd h1 (by decide)
  have hrp' : rolePlace (Case.task s r) Reviewer = (Case.task s r).«at» := rolePlace_at hok (hrole.trans hrv)
  rw [hrp', ← hrv, ← hent]
  obtain ⟨X, hXt, hXe, hXa, -, heq⟩ := takenSt_shape s at_ r
  have hev : (takenSt s at_ r).s.evidence = (keepEvidence X (keptOf s r)).s.evidence := by
    rw [heq, ite_eq_left_of_eq_true _ _ (by simp [hC, ha.1]), keepAttestations_eq]
    split <;> rfl
  rw [hev, hk]
  refine fresh_keep _ X (by rw [hXe]; exact hF.sorted) (by rw [hXe]; exact hfresh) ?_
  intro a ha' _ _ _
  obtain ⟨e1, e2⟩ := attestationsKept_run s _ _ _ r a ha'
  exact ⟨e2, e1⟩

/-! ## The moves after rule 17's writes -/

/-- A stepping holds what the walk reads. -/
def SF (x : Stepping) : Prop := SelfFrame x.s

theorem sf_lift {x y : Stepping} (h : SF x → KS x y) (hx : SF x) : SF y := KS.frame hx (h hx)

theorem sf_emit {x : Stepping} {f : Effect} (hx : SF x) : SF (emit x f).2 :=
  sf_lift (fun hx => KS.emit (KS.refl x hx)) hx

theorem sf_rows {x : Stepping} {R : List Row} (hx : SF x) : SF { x with s.rows := R } :=
  sf_lift (fun hx => KS.mk (KS.refl x hx) rfl rfl rfl) hx

theorem sf_mergerOwed {x : Stepping} (hx : SF x) : SF { x with s.mergerOwed := false } :=
  sf_lift (fun hx => KS.mk (KS.refl x hx) rfl rfl rfl) hx

theorem sf_mergerCompleted {x : Stepping} {r : Report} {e : Run} (hx : SF x) : SF (mergerCompleted x r e) :=
  sf_lift (fun hx => KS.mergerCompleted (KS.refl x hx)) hx

theorem sf_tellLateReview {x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (hx : SF x) :
    SF (tellLateReview x ti entry c row) :=
  sf_lift (fun hx => KS.tellLateReview (KS.refl x hx)) hx

theorem sf_tellPull {x : Stepping} {t : Task} {c : String} {pr : PullRequest} (hx : SF x) :
    SF (tellPullRequestAtAnotherHead x t c pr) :=
  sf_lift (fun hx => KS.tellPullRequestAtAnotherHead (KS.refl x hx)) hx

theorem sf_moveOn {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (hx : SF x)
    (hm : MoveOK x x ti) (hti : ti < x.s.tasks.length) : SF (moveOn x ti c n w) :=
  KS.frame hx (KS.moveOn hx (KS.refl x hx) hm hti)

theorem sf_returnWork {x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (hx : SF x) (hti : ti < x.s.tasks.length)
    (hnp : (x.s.tasks.getD ti default).state ≠ TaskPassed)
    (hrt : 0 < rt → rt ≤ (x.s.tasks.getD ti default).«at») : SF (returnWork x ti rt c reason n w) :=
  KS.frame hx (KS.returnWork hx (KS.refl x hx) hti hnp hrt)

theorem sf_settleRound {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (hx : SF x) (hti : ti < x.s.tasks.length)
    (hnp : (x.s.tasks.getD ti default).state ≠ TaskPassed)
    (hfr : implements (x.s.tasks.getD ti default) = true →
      AttAt x.s.attests (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» →
      FreshAt x.s.evidence (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»
        (entryRun x.s.runs (x.s.tasks.getD ti default).id (rolePlace (x.s.tasks.getD ti default) Reviewer)
          Reviewer).1.entry) :
    SF (settleRound x ti row before at' c n w) :=
  settleRound_frame hx hti hnp hfr

theorem sf_run {x : Id Stepping} (hx : SF x) : SF (Id.run x) := hx

theorem sf_pure {x : Stepping} (hx : SF x) : SF (pure x : Id Stepping) := hx

theorem sf_ite {c : Prop} [Decidable c] {a b : Stepping} (ha : c → SF a) (hb : ¬ c → SF b) :
    SF (if c then a else b) := by
  by_cases h : c
  · rw [ite_eq_left h]; exact ha h
  · rw [ite_eq_right h]; exact hb h

open Lean Elab Tactic Meta in
/-- One step of `SF` by the head of the stepping the goal names. -/
elab "sf_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  unless tgt.isAppOf ``_root_.ProgressLine.Workflow.SelfCovStep.SF do throwError "sf_step: no SF goal"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet || x.getAppFn.isLambda || x.isAppOf ``letFun then
    evalTactic (← `(tactic| dsimp only))
    return
  let env ← getEnv
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let t ← (match n with
    | some ``ite => `(tactic| first | (refine sf_ite (fun _ => ?_) (fun _ => ?_)) | split)
    | some ``Id.run => `(tactic| apply sf_run)
    | some ``Pure.pure => `(tactic| apply sf_pure)
    | some ``dite => `(tactic| split)
    | some ``Prod.snd => `(tactic| apply sf_emit)
    | some ``Workflow.moveOn => `(tactic| apply sf_moveOn)
    | some ``Workflow.returnWork => `(tactic| apply sf_returnWork)
    | some ``Workflow.settleRound => `(tactic| apply sf_settleRound)
    | some ``Workflow.mergerCompleted => `(tactic| apply sf_mergerCompleted)
    | some ``Workflow.tellLateReview => `(tactic| apply sf_tellLateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead => `(tactic| apply sf_tellPull)
    | some ``Workflow.Stepping.mk => `(tactic| first | apply sf_rows | apply sf_mergerOwed)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else throwError "sf_step: no step for {x}"
    | none => throwError "sf_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-- `MoveOK` of a stepping whose task at `ti` is `t` in the fields the clause reads. -/
theorem moveOK_same {K : Stepping} {ti : Nat} {t : Task} (hS : SameTask (K.s.tasks.getD ti default) t)
    (h : implements t = true → AttAt K.s.attests t t.«at» → OwnAt K.s.evidence t t.«at») : MoveOK K K ti := by
  obtain ⟨h1, h2, -, h4, -, h6, -⟩ := hS
  intro himp ha
  rw [implements_line h2] at himp
  rw [h4, att_line h2] at ha
  rw [own_eq h1 h6, h4]
  exact h himp ha

theorem rolePlace_congr {T t : Task} {role : String} (hl : T.line = t.line) (hat : T.«at» = t.«at») :
    rolePlace T role = rolePlace t role := by
  unfold rolePlace
  rw [Rows.stepAt_congr hl, hat, hl]

/-- The freshness `settleRound_frame` reads, of a task with the fields the clause reads. -/
theorem fresh_same {T t : Task} {ev : List Attestation} {runs : List Run} {att : Bool} (hS : SameTask T t)
    (h : implements t = true → AttAt att t t.«at» →
      FreshAt ev t t.«at» (entryRun runs t.id (rolePlace t Reviewer) Reviewer).1.entry) :
    implements T = true → AttAt att T T.«at» →
      FreshAt ev T T.«at» (entryRun runs T.id (rolePlace T Reviewer) Reviewer).1.entry := by
  obtain ⟨h1, h2, -, h4, -, -, h7⟩ := hS
  intro himp ha
  rw [implements_line h2] at himp
  rw [h4, att_line h2] at ha
  have hf := h himp ha
  unfold FreshAt at hf ⊢
  rw [h1, h4, h7, rolePlace_congr h2 h4]
  exact hf

/-- A task standing at a plan, a retro or an implementation has no attesting place at its own place. -/
theorem noatt_of_standing {att : Bool} {t : Task}
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false))
    (hs : standing t = Planning ∨ standing t = Retro ∨ standing t = Implementing) : ¬ AttAt att t t.«at» := by
  intro ha
  have hp : (stepAt t t.«at»).1.phase = Planning ∨ (stepAt t t.«at»).1.phase = Retro ∨
      (stepAt t t.«at»).1.phase = Implementing := by
    rcases hs with h | h | h
    · exact Or.inl (standing_step h (by decide) (by decide) (by decide) (by decide) (by decide)).2.2
    · exact Or.inr (Or.inl (standing_step h (by decide) (by decide) (by decide) (by decide) (by decide)).2.2)
    · exact Or.inr (Or.inr (standing_step h (by decide) (by decide) (by decide) (by decide) (by decide)).2.2)
  rcases att_phase hA ha with ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ <;> rcases hp with h | h | h <;> rw [h] at h1 <;>
    exact absurd h1 (by decide)

theorem cur_of {b : Bool} (h : ¬ (!b) = true) : b = true := by simpa using h

theorem beq_one {a p : String} (h : (a == p) = true) : a = p := by simpa using h

theorem beq_or {a p q : String} (h : (a == p || a == q) = true) : a = p ∨ a = q := by simpa using h

/-- `MoveOK` of a task standing at a plan, a retro or an implementation. -/
theorem moveOK_noatt {K : Stepping} {ti : Nat} {t : Task} {att : Bool} (hS : SameTask (K.s.tasks.getD ti default) t)
    (hKa : K.s.attests = att)
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false))
    (hs : standing t = Planning ∨ standing t = Retro ∨ standing t = Implementing) : MoveOK K K ti :=
  moveOK_same hS (fun _ ha => absurd ha (by rw [hKa]; exact noatt_of_standing hA hs))

/-- **The moves after rule 17's writes keep the frame**: each move is of the report's own task, which stands in the
list, has not passed, and moves on only from a plan, a retro, an implementation, or a passing testing or plan role's
step where it holds its own current pass (`taken_own`); a review's round reads its fresh own row (`taken_fresh`), and a
failing step returns before its place (`ProgressReport.returnTo_lt`). -/
theorem afterTaken_frame {s : State} {at_ : Core.Time} {r : Report} (hF : SelfFrame s) (hR : ReportOK s r)
    (hT : Taken s r) : SelfFrame (afterTaken s at_ r).s := by
  obtain ⟨hti, ht, hid, hnp, hsv, hcode⟩ := taken_basics hT hR
  have hA := (hF.lines _ ht).2
  have hK := taken_frame (at_ := at_) hF hT hR
  obtain ⟨hKl, hKs, hKa, hKr⟩ := taken_task (at_ := at_) hF hT hR
  have hown := fun hC hst hv himp ha => taken_own (at_ := at_) hF hT hR hC hst hv himp ha
  have hfr := fun hC hst himp ha => taken_fresh (at_ := at_) hF hT hR hC hst himp ha
  have hrt := fun hC hp => ProgressReport.returnTo_lt (s := s) (r := r) hT hC hp
  suffices H : SF (afterTaken s at_ r) from H
  ok_unfold [afterTaken]
  generalize takenSt s at_ r = K at hK hKl hKs hKa hKr hown hfr ⊢
  repeat' sf_step
  all_goals (try split)
  all_goals first
    | exact hK
    | (rw [hKl]; exact hti)
    | (rw [hKs.2.2.1]; exact hnp)
    | (rw [hKa, hKr]
       exact fresh_same hKs (hfr (cur_of ‹¬(!Case.current s r) = true›)
         (beq_one ‹(Case.stands s r == Reviewing) = true›)))
    | (intro hp
       rw [hKs.2.2.2.1]
       exact Int64.le_of_lt (hrt (cur_of ‹¬(!Case.current s r) = true›) hp))
    | exact moveOK_noatt hKs hKa hA
        ((beq_or ‹(Case.stands s r == Planning || Case.stands s r == Retro) = true›).imp_right Or.inl)
    | exact moveOK_noatt hKs hKa hA (Or.inr (Or.inr (beq_one ‹(Case.stands s r == Implementing) = true›)))
    | exact moveOK_same hKs (fun himp ha => hown (cur_of ‹¬(!Case.current s r) = true›)
        (beq_or ‹(Case.stands s r == Testing || Case.stands s r == StepPhase) = true›)
        (beq_one ‹(r.verdict == VerdictPass) = true›) himp (by rw [← hKa]; exact ha))

/-- **Every report keeps the frame** under its contracts (`ReportOK`): its refusals and repeats write no task and no
evidence (`report_cases`, ProofsBase.lean's one lemma per refusal), and a taken report writes its rows, moves at most its
own task (`afterTaken_frame`), then settles the attestations (`KS.settleAttestations`). -/
theorem report_frame (s : State) (at_ : Core.Time) (r : Report) (hF : SelfFrame s) (hR : ReportOK s r) :
    SelfFrame (report s at_ r).1 := by
  have hA : KS ⟨s, [], at_⟩ ⟨s, [], at_⟩ := KS.refl _ hF
  have hF' : SelfFrame (⟨s, [], at_⟩ : Stepping).s := hF
  rcases report_cases s r with hc | hc | hc | hc | hc | hc | hc | hc | ⟨hJ, hRL⟩ | hc
  · rw [report_invalidReturnTo hc]; exact KSR.frame hF' (ksR_refuse hA)
  · rw [report_noRun hc]
    rcases servesNoRun_shape (s := s) (t := at_) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
      with he | ⟨code, w, he⟩
    · rw [he]; exact hF
    · rw [he]; exact KSR.frame hF' (ksR_refuse hA)
  · obtain ⟨w, hw⟩ := report_stale (t := at_) hc
    rw [hw]; exact KSR.frame hF' (ksR_refuseSpent hA)
  · obtain ⟨code, w, hw⟩ := report_noTask (t := at_) hc
    rw [hw]; exact KSR.frame hF' (ksR_refuseSpent hA)
  · obtain ⟨w, hw⟩ := report_author (t := at_) hc
    rw [hw]; exact KSR.frame hF' (ksR_refuse hA)
  · obtain ⟨hT, hsup⟩ := hc
    obtain ⟨f0, -, -, -⟩ := Fresh.bools hT.1.1.1
    obtain ⟨g1, g2, g3⟩ := OfTask.bools hT.1
    have fwk := OfTheWorker.bool hT
    simp only [Case.worker] at fwk
    have hw : ∃ w, report s at_ r = refuse { s, effects := [], «at» := at_ } 409 "HANDOFF_RUN_SUPERSEDED" w := by
      navigate [↓ite_serves hT.1.1, f0, g1, g2, g3, fwk, hsup]
      exact ⟨_, rfl⟩
    obtain ⟨w, hw⟩ := hw
    rw [hw]; exact KSR.frame hF' (ksR_refuse hA)
  · obtain ⟨code, w, hw⟩ := report_ahead (t := at_) hc
    rw [hw]; exact KSR.frame hF' (ksR_refuse hA)
  · obtain ⟨w, hw⟩ := report_behind (t := at_) hc
    rw [hw]
    refine KSR.frame hF' (ksR_refuse ?_)
    split
    · split
      · exact KS.emit hA
      · exact KS.owe hA
    · exact hA
  · rcases report_later (t := at_) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact KSR.frame hF' (ksR_refuseSpent hA)
    · rw [hw]; exact KSR.frame hF' (ksR_refuse hA)
  · rw [report_afterTaken hc]
    have hS := afterTaken_frame (at_ := at_) hF hR hc
    exact KS.frame hS (KS.settleAttestations hS (KS.refl _ hS))

end SelfCovStep

end Workflow

end ProgressLine
