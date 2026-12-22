import Cores.ProgressLine.Workflow.DoneOnlyStep
import Cores.ProgressLine.Workflow.EvidenceSorted

namespace ProgressLine
open _root_.Workflow

/-!
# Every step keeps the evidence sorted (INFRA-6532, #10082, (ii))

`putAttestation` finds a row's place by a binary search on the order of input, attester and place (`keyCmp`), and
`evidenceOf` reads the first row of a key. Both read the evidence as sorted: on an unsorted list the search can miss
the row of the key, an old row can shadow the new pass, and a rerun's pass need not be the row the rejoin reads.
`EvidenceSorted.putAttestation_sorted` shows one write keeps the order. This module shows every step of the copy does
(`step_sorted`): the copy's three writers of evidence (a report's `keepAttestations`, a round's `approveAttestation` and
`rejectedAttestation`) write through `putAttestation` alone, and every other function keeps the evidence as it was
(`DoneOnly.KeepsDone`, the walk of `DoneOnlyStep.lean`, whose stages this proof follows).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly EvidenceSorted

namespace EvidenceSortedStep

/-- `x`'s evidence is sorted where the step's input `s`'s is. -/
def EvS (s : State) (x : Stepping) : Prop := Sorted s.evidence → Sorted x.s.evidence

theorem EvS.refl (s : State) (E : List Effect) (t : Core.Time) : EvS s { s, effects := E, «at» := t } := id

theorem EvS.same {s : State} {x y : Stepping} (h : EvS s x) (he : y.s.evidence = x.s.evidence) : EvS s y :=
  fun hs => he ▸ h hs

theorem EvS.keeps {s : State} {x y : Stepping} (h : EvS s x) (hk : KeepsDone x y) : EvS s y :=
  h.same hk.2.2.1

/-! ## The three writers -/

theorem keepEvidence_sorted (st : Stepping) (kept : List Attestation) (hs : Sorted st.s.evidence) :
    Sorted (keepEvidence st kept).s.evidence := by
  unfold keepEvidence
  show Sorted (Id.run (forIn (m := Id) kept st _)).s.evidence
  refine forIn_invariant kept st _ (fun st' => Sorted st'.s.evidence) hs ?_
  intro a st' h
  exact putAttestation_sorted h a

theorem EvS.keepAttestations {s : State} {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : EvS s x) : EvS s (keepAttestations x ti r kept) := fun hs => by
  rw [keepAttestations_eq]
  split
  · exact keepEvidence_sorted x kept (h hs)
  · exact keepEvidence_sorted x kept (h hs)

theorem approveAttestation_sorted (st : Stepping) (t : Task) (row : Row) (hs : Sorted st.s.evidence) :
    Sorted (approveAttestation st t row).2.s.evidence := by
  unfold approveAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact hs
  split
  · exact hs
  · have hloop : ∀ l : List Attestation, ∀ init : Stepping, Sorted init.s.evidence →
        Sorted (Id.run (forIn l init fun a st' => pure (ForInStep.yield
          { st' with s.evidence := putAttestation st'.s.evidence a }))).s.evidence := by
      intro l init h0
      refine forIn_invariant l init _ (fun st' => Sorted st'.s.evidence) h0 ?_
      intro a st' h
      exact putAttestation_sorted h a
    refine bind_forIn_opt (c := (false, st)) (init := (none, []))
      (Q := fun (d : Bool × Stepping) => Sorted d.2.s.evidence) _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first
        | exact Or.inr rfl
        | exact Or.inl rfl
        | exact hb
    · rintro p (hp | hp)
      · simp only [hp]
        exact hloop _ st hs
      · simp only [hp]
        exact hs

theorem rejectedAttestation_sorted (st : Stepping) (t : Task) (row : Row) (hs : Sorted st.s.evidence) :
    Sorted (rejectedAttestation st t row).2.s.evidence := by
  unfold rejectedAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact hs
  split
  · exact hs
  split
  · exact hs
  split
  · refine bind_forIn_opt (c := (false, st)) (init := (none, ()))
      (Q := fun (d : Bool × Stepping) => Sorted d.2.s.evidence) _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
    · rintro p (hp | hp) <;> simp only [hp] <;> exact hs
  repeat' split
  all_goals first
    | exact hs
    | exact putAttestation_sorted hs _

/-! ## What a step writes before it makes a task done -/

theorem pre_evS {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : C5Reach.Pre s t r st) : EvS s st := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    rw [closeOwed_eq]
    exact id
  | keep _ _ _ ih => exact ih.keepAttestations
  | merger _ _ ih =>
    unfold mergerCompleted
    dsimp only
    rw [emit_eq]
    exact ih
  | plain f hq hp ih =>
    rw [emit_eq]
    exact ih
  | rows rows hp ih => exact ih
  | lateReview ti entry c row hp ih =>
    rename_i st
    obtain ⟨L, hL⟩ := tellLateReview_state st ti entry c row
    exact ih.same (by rw [hL])
  | pullRequest T commit pr hp ih =>
    unfold tellPullRequestAtAnotherHead
    rw [emit_eq]
    exact ih
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-- A reviewer's round: its approval or rejection writes evidence through `putAttestation`, then the move or the
return keeps it from there; a stuck round writes none. -/
theorem settleRound_evS {s : State} {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : NoNew s x) (hE : EvS s x) (hti : ti < x.s.tasks.length) :
    EvS s (settleRound x ti row before at' c n w) := by
  have hx : KeepsDone x x := NoNew.toKeeps h
  unfold Workflow.settleRound
  dsimp only
  generalize hrr : reviewRound x.s (x.s.tasks.getD ti default) row at' = rr
  obtain ⟨⟨-, heR⟩, -⟩ := rejectedAttestation_shape x (x.s.tasks.getD ti default) row
  obtain ⟨⟨-, heA⟩, -⟩ := approveAttestation_shape x (x.s.tasks.getD ti default) row
  have htR : (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [heR]
  have hR : NoNew s (rejectedAttestation x (x.s.tasks.getD ti default) row).2 := NoNew.same h htR (by rw [heR])
  have hA : NoNew s (approveAttestation x (x.s.tasks.getD ti default) row).2 :=
    NoNew.same h (by rw [heA]) (by rw [heA])
  have hRE : EvS s (rejectedAttestation x (x.s.tasks.getD ti default) row).2 := fun hs =>
    rejectedAttestation_sorted x _ row (hE hs)
  have hAE : EvS s (approveAttestation x (x.s.tasks.getD ti default) row).2 := fun hs =>
    approveAttestation_sorted x _ row (hE hs)
  have hti' : ti < (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks.length := by
    rw [htR]; exact hti
  generalize rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR hRE hti' ⊢
  generalize approveAttestation x (x.s.tasks.getD ti default) row = P at hA hAE ⊢
  have hO : ∀ {y : Stepping}, EvS s y → EvS s (openRound y ti w) := fun hy => by
    obtain ⟨last, he⟩ := openRound_state _ ti w
    exact hy.same (by rw [he])
  by_cases c1 : (rr.outcome == RoundOutcome.roundRejected) = true
  · rw [ite_eq_left c1]
    by_cases c2 : (!R.1) = true
    · rw [ite_eq_left c2]
      obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape R.2 (x.s.tasks.getD ti default) row rr.other
      exact hO (hRE.same (by simp only [Id.run_pure, hs]))
    · rw [ite_eq_right c2]; exact hRE.keeps (KeepsDone.returnWork hR.toKeeps hti')
  · rw [ite_eq_right c1]
    by_cases c3 : (rr.outcome == RoundOutcome.roundApproved) = true
    · rw [ite_eq_left c3]
      by_cases c4 : (!P.1) = true
      · rw [ite_eq_left c4]; exact hO hAE
      · rw [ite_eq_right c4]; exact hAE.keeps (KeepsDone.moveOn hA.toKeeps)
    · rw [ite_eq_right c3]
      refine hE.keeps ?_
      repeat' first
        | exact KeepsDone.openRound (KeepsDone.tellStuckMergeState hx)
        | exact KeepsDone.openRound (KeepsDone.stuckRound hx)
        | exact KeepsDone.openRound hx
        | kd_step

/-- A taken report's stepping before the settle: what rule 17 writes, then at most one move of its own task. -/
theorem reachAt_evS {s : State} {t : Core.Time} {r : Report} {st : Stepping}
    (hN : (s.tasks.map (·.id)).Nodup) (hti : Case.index s r < s.tasks.length) (h : C5Reach.ReachAt s t r st) :
    EvS s st := by
  induction h with
  | pre hp => exact pre_evS hp
  | moveOn c n w hp =>
    have hP := pre_noNew hN hp
    exact (pre_evS hp).keeps (KeepsDone.moveOn hP.toKeeps)
  | returnWork c reason n w hp =>
    have hP := pre_noNew hN hp
    exact (pre_evS hp).keeps (KeepsDone.returnWork hP.toKeeps (by rw [length_of_shape hP.2.2.1]; exact hti))
  | settleRound row before at' c n w hp =>
    have hP := pre_noNew hN hp
    exact settleRound_evS hP (pre_evS hp) (by rw [length_of_shape hP.2.2.1]; exact hti)
  | plain f hq hr ih =>
    rw [emit_eq]
    exact ih
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-! ## The events -/

/-- What the statement reads of a step's output: a stepping whose state it is, its evidence sorted where the
input's is. -/
def EvOut (s : State) (out : State × List Effect) : Prop := ∃ x : Stepping, out.1 = x.s ∧ EvS s x

theorem evOut_same (s : State) (E : List Effect) : EvOut s (s, E) := ⟨{ s, effects := E, «at» := 0 }, rfl, id⟩

theorem evOut_of {s : State} {X : Stepping} (h : EvS s X) : EvOut s (X.s, X.effects) := ⟨X, rfl, h⟩

theorem evOut_keeps {s : State} {a X : Stepping} (ha : EvS s a) (h : KeepsDone a X) : EvOut s (X.s, X.effects) :=
  evOut_of (ha.keeps h)

theorem evOut_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} (ha : EvS s a)
    (h : KeepsDone a X) : EvOut s (refuse X status code w) :=
  evOut_keeps ha (KeepsDone.emit (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } }) h)

theorem evOut_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (ha : EvS s a)
    (h : KeepsDone a X) : EvOut s (refuseSpent X r code w) :=
  evOut_refuse ha (KeepsDone.spend h)

theorem evOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    EvOut s (report s t r) := by
  have ha : EvS s { s, effects := [], «at» := t } := EvS.refl s [] t
  have hk : KeepsDone { s, effects := [], «at» := t } { s, effects := [], «at» := t } := KeepsDone.refl _ hN
  rcases report_cases s r with h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact evOut_refuse ha hk
  · rw [report_noRun h]
    rcases servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
      with h1 | ⟨code, w, h1⟩
    · rw [h1]
      exact evOut_same s []
    · rw [h1]
      exact evOut_refuse ha hk
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact evOut_refuseSpent ha hk
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact evOut_refuseSpent ha hk
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact evOut_refuse ha hk
  · obtain ⟨hW, hs⟩ := h
    have hT := hW.1
    have f0 := (Fresh.bools hT.1.1).1
    obtain ⟨g1, g2, g3⟩ := OfTask.bools hT
    have fwk := OfTheWorker.bool hW
    simp only [Case.worker] at fwk
    navigate [↓ite_serves hT.1, f0, g1, g2, g3, fwk, hs]
    exact evOut_refuse ha hk
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact evOut_refuse ha hk
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact evOut_refuse ha (kd_ite (kd_ite (KeepsDone.emit hk) (KeepsDone.owe hk)) hk)
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact evOut_refuseSpent ha hk
    · rw [hw]
      exact evOut_refuse ha hk
  · obtain ⟨st, hR, hout⟩ := C5Reach.report_takenAt (t := t) h
    have hti : Case.index s r < s.tasks.length :=
      (taskIndex_found_proof (OfTask.bools h.1.1.1).2.1).1
    rw [hout]
    have hD := reachAt_doneSince hN hti hR
    have hst : KeepsDone st st := KeepsDone.refl st (by rw [ids_of_shape hD.2.1]; exact hN)
    exact evOut_of ((reachAt_evS hN hti hR).keeps (KeepsDone.settleAttestations hst))

set_option maxHeartbeats 1000000 in
theorem evOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) : EvOut s (pullRequestEvent s t p) := by
  have ha : EvS s { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t } := id
  have hN' : ((({ s with pullRequest := p.pullRequest } : State)).tasks.map (·.id)).Nodup := hN
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals first
    | exact evOut_same s []
    | exact ⟨_, rfl, ha⟩
    | exact evOut_keeps (a := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t }) ha
        (KeepsDone.atMergePull (KeepsDone.refl _ hN') (EnterOK.fresh_ref hN' _))
    | (refine evOut_keeps (a := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t }) ha ?_
       repeat' kd_step)

theorem evOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : EvOut s (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact evOut_same s []
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact evOut_same s []
      | (refine evOut_keeps (a := { s, effects := [], «at» := at_ }) (EvS.refl s [] at_) ?_
         repeat' kd_step)

theorem evOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    EvOut s (awaitAgent s t start) := by
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterOK { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterOK.fresh_ref (E := []) (t := t) hN start.task
    rwa [hti] at h
  have hKD : ∀ ti, KeepsDone { s, effects := [], «at» := t }
      { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := t } := fun ti =>
    KeepsDone.put (i := ti) (T := { s.tasks.getD ti default with wait := "" }) (KeepsDone.refl _ hN) rfl rfl rfl
      (TaskOK.congr ((KeepsDone.refl { s, effects := [], «at» := t } hN).task ti) rfl rfl)
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, -, -, -, -, h⟩ | ⟨ti, stp, hT, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, h⟩ <;> rw [h]
  · exact evOut_same s []
  · exact evOut_same s ([] : List Effect)
  · exact evOut_keeps (EvS.refl s [] t) (KeepsDone.enterReady (hKD ti) (EnterOK.congr (hE ti hT.1) rfl rfl))
  · exact evOut_keeps (EvS.refl s [] t) (KeepsDone.waitAgent
      (KeepsDone.forgetRunningAgent (KeepsDone.mootOwed (KeepsDone.refl _ hN))) (hE ti hT.1))

theorem step_evOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) : EvOut s (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact evOut_report _ _ _ hN
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact evOut_keeps (EvS.refl s [] 0) (KeepsDone.closeOwed (KeepsDone.refl _ hN))
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact evOut_pullRequestEvent _ _ _ hN
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact evOut_agentAvailable _ _ _ _ hN
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact evOut_awaitAgent _ _ _ hN
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact evOut_keeps (EvS.refl s [] _) (KeepsDone.returnLacking (KeepsDone.joinCarried
      (KeepsDone.releaseHeldRetro (KeepsDone.endOverRuns (KeepsDone.settleAttestations (KeepsDone.refl _ hN))))))
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact evOut_keeps (EvS.refl s [] _) (KeepsDone.endOverRuns (KeepsDone.refl _ hN))
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact evOut_agentAvailable _ _ _ _ hN
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact evOut_same s []

/-- **The sorted-evidence contract is kept.** Every step of the copy, from a state with distinct task ids and its
evidence sorted by `putAttestation`'s key, leaves the evidence sorted. -/
theorem step_sorted (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) (hs : Sorted s.evidence) :
    Sorted (step s e).1.evidence := by
  obtain ⟨x, hx, hE⟩ := step_evOut s e hN
  rw [hx]
  exact hE hs

/-- An old row of input `b` by `c` at place 1, at `h0`, ahead of a row of input `a`: not sorted. -/
def unsortedEvidence : List Attestation :=
  [{ (default : Attestation) with
     task := "b", attester := "c", position := 1, attempt := 1, sourceHead := "h0", verdict := VerdictFail },
   { (default : Attestation) with
     task := "a", attester := "c", position := 1, attempt := 1, sourceHead := "h1", verdict := VerdictPass }]

/-- `c`'s new pass of `b` at `h1`, of a later attempt. -/
def newPass : Attestation :=
  { (default : Attestation) with
    task := "b", attester := "c", position := 1, attempt := 2, sourceHead := "h1", verdict := VerdictPass }

/-- **The contract matters.** On evidence that is not sorted, the binary search places the new pass after the old row,
and `evidenceOf` reads the old fail: the rerun's pass would not be the row its coverage reads. On sorted evidence it is
(`EvidenceSorted.evidenceOf_putAttestation_self`). -/
theorem unsorted_shadows :
    ¬ Sorted unsortedEvidence ∧ (evidenceOf (putAttestation unsortedEvidence newPass) "b" "c" 1).1.sourceHead = "h0" ∧
      (evidenceOf (putAttestation unsortedEvidence newPass) "b" "c" 1).1.verdict = VerdictFail ∧
      newPass ∈ putAttestation unsortedEvidence newPass := by
  unfold Sorted
  decide +kernel

end EvidenceSortedStep

/-- info: 'ProgressLine.Workflow.EvidenceSortedStep.step_sorted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms EvidenceSortedStep.step_sorted
/--
info: 'ProgressLine.Workflow.EvidenceSortedStep.unsorted_shadows' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms EvidenceSortedStep.unsorted_shadows

end Workflow

end ProgressLine
