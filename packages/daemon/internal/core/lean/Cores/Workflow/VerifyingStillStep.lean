import Cores.Workflow.VerifyingDoneInputs
import Cores.Workflow.MergeDoneStep
import Cores.Workflow.ProgressReport
import Cores.Workflow.ProofsReturn
import Cores.Workflow.ProgressEvents
import Cores.Workflow.SettlePasses
import Cores.Workflow.Proofs

/-!
# `VerifyingStill` over every core step, on a plan that attests

`verifyingStill_step`: from a state that keeps `Inv`, the loader's contract on tasks that merge
(`DoneKept.MergeContract`), and on its plan that attests the lines `AttestingLinesNoRetro` states, every core step whose
event meets `EventOK` and mints ids above 0 keeps `VerifyingStill`.

Where a task verifies before the step, every task is finished and stays so (`verifyingStill_step_verifying`). Every
event but a report, a pull request event and a settle keeps it (`verifyingStill_step_other`). Where no task verifies
before a report, a pull request event or a settle, each part of the step leaves no task verifying, or every task
finished (`Fine`):
- only a move into the merge makes a task verifying (`takeMerge`, through `enterReady`), and a move into the merge of a
  line of `LineShape` leaves the last step through the gate, which reads every other task as finished (`moveOn_fine`);
- every other entry enters a step place: a return to a place before the task's own (`returnWork_noVer`, the merge the
  last place of its line), a failed input's return to its last implementation step (`returnInputs_noVer`), a hold's end
  at the task's own implementation step (`noVer_endHold`), a rejoin (`noVer_rejoin`), the settle's last pass
  (`returnLacking_noVer`);
- a report moves its task only from a step of its line that is no merge (`VReach`, the branch its standing takes);
- the settle's release of the waits for a verifying writes waits alone, so no task verifies after it
  (`noVer_releaseVerifying`);
- the settle of the attestations keeps `Fine` (`settle_fine`): while a task verifies and every task is finished, the
  pass only finishes passed tasks and records verifying waits (`settlePass_calm`); else each move of the pass is
  `moveOn_fine`'s;
- the settle's release of a retro held for children moves nothing: the settle keeps `Inv` within the fact
  (`ProgressReport.settleAttestations_keeps`), whose tasks are held for nothing.

`returnsLacking` returns only a task that is not finished (`returnsLacking_inputDone`), so the settle's last pass changes
nothing while every task is finished. The Go red Job daemon-go-prr7x (a passed task returned while a task verifies)
starts from a state outside `VerifyingStill`, after an engine's take (`VerifyingStill.merge_beside_passed`), where
VerifyReturns' shared verifying predicate applies.

Every core step keeps the premises read of its state beside `Inv` (`step_keeps_premises`; `Inv` within a fact,
`Progress.allEventsKeep_step`); `EventOK` and ids above 0 are the contract on a fact's events (`ActsOK`). The control
`retro_breaks` holds every premise but `AttestingLinesNoRetro`, on a plan that attests whose task that merges keeps its
retro on its line, and the step does not keep `VerifyingStill`; `unattested_breaks` holds every premise but
`attests = true`.
-/

namespace Workflow.VerifyingStillStep

open Workflow Workflow.Progress Workflow.VerifyingStill Workflow.VerifyingDoneInputs DoneKept

set_option maxRecDepth 8192
set_option maxHeartbeats 4000000
set_option linter.unusedSimpArgs false

/-! ## No task verifies, or every task is finished -/

/-- Every task of `l` is finished. -/
def AllDone (l : List Task) : Prop := ∀ t ∈ l, inputDone t = true

/-- No task of `l` verifies, or one does and every task is finished. -/
def Fine (l : List Task) : Prop := NoVer l ∨ AllDone l ∧ Calm l

theorem still_of_fine {s : State} (h : Fine s.tasks) : VerifyingStill s := by
  rcases h with h0 | ⟨hd, -⟩
  · exact still_of_noVer h0
  · intro _ _ _ u hu _
    exact hd u hu

theorem inputDone_states {t : Task} (h : inputDone t = true) :
    t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone := by
  by_cases h1 : t.state = TaskPassed
  · exact Or.inl h1
  by_cases h2 : t.state = TaskVerifying
  · exact Or.inr (Or.inl h2)
  by_cases h3 : t.state = TaskDone
  · exact Or.inr (Or.inr h3)
  exfalso
  have e1 : (t.state == TaskPassed) = false := beq_eq_false_iff_ne.mpr h1
  have e2 : (t.state == TaskVerifying) = false := beq_eq_false_iff_ne.mpr h2
  have e3 : (t.state == TaskDone) = false := beq_eq_false_iff_ne.mpr h3
  simp [inputDone, isDone, standsOnMain, stepsPassed, e1, e2, e3] at h

theorem fine_of {l : List Task} (h : NoVer l ∨ AllDone l) : Fine l := by
  by_cases hv : ∃ v ∈ l, v.state = TaskVerifying
  · rcases h with h0 | hd
    · obtain ⟨v, hv, hvs⟩ := hv
      exact absurd hvs (h0 v hv)
    · exact Or.inr ⟨hd, fun t ht => inputDone_states (hd t ht), hv⟩
  · exact Or.inl fun t ht hs => hv ⟨t, ht, hs⟩

theorem allDone_mono {a b : List Task} (h : Mono a b) (ha : AllDone a) : AllDone b := by
  intro t ht
  obtain ⟨i, hi, rfl⟩ := mem_getD' ht
  exact h.2 i (ha _ (getD_mem' (by rw [← h.1]; exact hi)))

theorem noVer_of_states {a b : List Task} (h : b.map (·.state) = a.map (·.state)) (ha : NoVer a) : NoVer b := by
  intro t ht hv
  have hm : t.state ∈ a.map (·.state) := by rw [← h]; exact List.mem_map_of_mem ht
  obtain ⟨u, hu, he⟩ := List.mem_map.mp hm
  exact ha u hu (he.trans hv)

theorem states_of_finKey {a b : List Task} (h : b.map finKey = a.map finKey) :
    b.map (·.state) = a.map (·.state) := by
  have := congrArg (List.map Prod.fst) h
  simpa [finKey, List.map_map, Function.comp_def] using this

theorem fine_of_finKey {a b : List Task} (h : b.map finKey = a.map finKey) (ha : Fine a) : Fine b := by
  rcases ha with h0 | ⟨hd, hc⟩
  · exact Or.inl (noVer_of_states (states_of_finKey h) h0)
  · exact Or.inr ⟨allDone_mono (mono_of_finKey h) hd, calm_of_finKey h hc⟩

theorem fine_of_eq {a b : List Task} (h : b = a) (ha : Fine a) : Fine b := h ▸ ha

/-! ## Writes that enter no merge -/

/-- An entry of the task at its index, at a step place, written in a state that is not verifying: it enters running
or awaiting its children, and no other task changes. -/
theorem noVer_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging)
    (ht : t.state ≠ TaskVerifying) (h0 : NoVer st.s.tasks) : NoVer (enter st t mb c reason n).s.tasks := by
  have hE := Rows.enter_fields st t mb c reason n k hkk hkl hget hr hm
  have hF := Rows.enter_frame st t mb c reason n (by rw [hkk, hget])
  rw [hkk] at hF
  intro u hu hv
  obtain ⟨j, -, rfl⟩ := mem_getD' hu
  by_cases hjk : j = k
  · subst hjk
    rcases hE.2.1 with h | h
    · rw [h] at hv
      exact ht hv
    · rw [h] at hv
      exact absurd hv (by decide)
  · rw [hF.2.1 j hjk] at hv
    exact noVer_getD h0 j hv

/-- With distinct ids, the task written at index `i` with the id there is found there. -/
theorem put_index {l : List Task} {i : Nat} {x : Task} (hN : (l.map (·.id)).Nodup) (hi : i < l.length)
    (hx : (l.getD i default).id = x.id) : (taskIndex (putTask l i x) x.id).1 = i := by
  have hN2 : ((putTask l i x).map (·.id)).Nodup := by
    unfold putTask
    rw [SettleFrame.map_id_set hx]
    exact hN
  have hl2 : i < (putTask l i x).length := by simpa [putTask] using hi
  have h := SettleFrame.taskIndex_nodup hN2 hl2
  rw [ProgressEntry.getD_putTask_self hi] at h
  rw [h]

theorem noVer_waitVerifying {x : Stepping} (h0 : NoVer x.s.tasks) (j : Nat) : NoVer (waitVerifying x j).s.tasks := by
  unfold waitVerifying
  dsimp only
  split
  · exact h0
  · exact noVer_put h0 (noVer_getD h0 j)

/-- The release of the waits for a verifying writes waits alone (`releasedTask_eq`), so it writes no verifying task. -/
theorem noVer_releaseVerifying {C : Stepping} (h0 : NoVer C.s.tasks) : NoVer (releaseVerifying C).s.tasks := by
  rw [releaseVerifying_eq]
  split
  · exact h0
  · intro t ht hv
    have ht' : t ∈ C.s.tasks.map releasedTask := ht
    obtain ⟨u, hu, rfl⟩ := List.mem_map.mp ht'
    obtain ⟨w, hw⟩ := releasedTask_eq u
    rw [hw] at hv
    exact h0 u hu hv

/-- A rejoin writes no verifying task: it writes the rejoined task running, or records a verifying wait. -/
theorem noVer_rejoin (x : Stepping) (j : Nat) (h0 : NoVer x.s.tasks) : NoVer (rejoinAttester x j).s.tasks := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact h0
  split
  · exact noVer_waitVerifying h0 j
  · rw [(SettleFrame.same_emit _ _).1, (SettleFrame.same_clearRejoinedRound _ _ _ _).1]
    refine noVer_put ?_ (by show TaskRunning ≠ TaskVerifying; decide)
    rw [(SettleFrame.same_mootOwed _ _ _).1]
    exact h0

theorem fine_rejoin {x : Stepping} (h : Fine x.s.tasks) (j : Nat) : Fine (rejoinAttester x j).s.tasks := by
  rcases h with h0 | ⟨hd, hc⟩
  · exact Or.inl (noVer_rejoin x j h0)
  · rcases SettleAttest.rejoin_of_verifying x j hc.any with e | e
    · rw [e]
      exact Or.inr ⟨hd, hc⟩
    · rw [e]
      have hW := wholeV_waitVerifying x j
      exact Or.inr ⟨allDone_mono (mono_wholeV hW) hd, calm_wholeV hW hc⟩

/-- A hold's end enters the task again at its own place, here a step place. -/
theorem noVer_endHold (st : Stepping) (ti : Nat) (reason : String) (w : StepRecord)
    (hN : (st.s.tasks.map (·.id)).Nodup) (hti : ti < st.s.tasks.length)
    (hr : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase ≠ Merging)
    (h0 : NoVer st.s.tasks) : NoVer (endHold st ti reason w).s.tasks := by
  unfold endHold
  dsimp only [Id.run, pure, bind]
  rw [(SettleFrame.same_emit _ _).1]
  exact noVer_enter _ _ _ _ _ _ ti (put_index hN hti rfl) (by simpa [putTask] using hti)
    (ProgressEntry.getD_putTask_self hti _) hr hm (noVer_getD h0 ti) (noVer_put h0 (noVer_getD h0 ti))

/-- The rows' contract holds of a list that keeps a contracted list's ids and lines at each index. -/
theorem rc_of_pointwise {a b : State} (hC : Rows.Contract a) (hl : b.tasks.length = a.tasks.length)
    (h : ∀ j, (b.tasks.getD j default).id = (a.tasks.getD j default).id ∧
      (b.tasks.getD j default).line = (a.tasks.getD j default).line) : Rows.Contract b := by
  have hids : b.tasks.map (·.id) = a.tasks.map (·.id) := Rows.ids_of_getD hl (fun j _ => (h j).1)
  refine ⟨by rw [hids]; exact hC.1, fun u hu => ?_, fun u hu => ?_⟩
  · obtain ⟨j, hj, rfl⟩ := mem_getD' hu
    have hm := hC.2.1 _ (getD_mem' (show j < a.tasks.length by omega))
    intro step hs himp
    rw [(h j).2] at hs
    exact hm step hs himp
  · obtain ⟨j, hj, rfl⟩ := mem_getD' hu
    rw [(h j).2]
    exact hC.2.2 _ (getD_mem' (show j < a.tasks.length by omega))

/-- A failed input's return, of a task found at its index, to its last implementation step, which is a step place. -/
theorem returnInput_facts (st : Stepping) (id : String) (why : FailedInput) (carried : Handoff)
    (hC : Rows.Contract st.s) (hf : id ∈ st.s.tasks.map (·.id))
    (h0l : lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ≠ 0) (h0 : NoVer st.s.tasks) :
    let out := returnInput st id (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)) why carried
    Rows.Contract out.s ∧ out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ NoVer out.s.tasks := by
  dsimp only
  obtain ⟨hk, hid⟩ := Rows.taskIndex_mem hf
  generalize hkd : (taskIndex st.s.tasks id).1 = k at hk hid h0l ⊢
  have hX : st.s.tasks.getD k default ∈ st.s.tasks := getD_mem' hk
  obtain ⟨hok, himp⟩ := (Rows.lastImplementation_spec _ (hC.2.2 _ hX)).1 h0l
  obtain ⟨ha, hr, hm⟩ := hC.2.1 _ hX _ (Rows.mem_of_stepAt himp) himp
  obtain ⟨hlen, hoth, hkey, -, -, hent⟩ :=
    Rows.returnInput_spec st id _ why carried k hkd hk hid ha hr hm
  generalize returnInput st id (lastImplementation (st.s.tasks.getD k default)) why carried = out at hlen hoth hkey hent ⊢
  have hpt : ∀ j, (out.s.tasks.getD j default).id = (st.s.tasks.getD j default).id ∧
      (out.s.tasks.getD j default).line = (st.s.tasks.getD j default).line := by
    intro j
    by_cases hjk : j = k
    · subst hjk
      simp only [Rows.key, Prod.mk.injEq] at hkey
      exact ⟨hkey.1, hkey.2.2.2⟩
    · rw [hoth j hjk]
      exact ⟨rfl, rfl⟩
  refine ⟨rc_of_pointwise hC hlen hpt, Rows.ids_of_getD hlen (fun j _ => (hpt j).1), ?_⟩
  intro u hu hv
  obtain ⟨j, -, rfl⟩ := mem_getD' hu
  by_cases hjk : j = k
  · subst hjk
    rcases hent.2.1 with h | h <;> rw [h] at hv <;> exact absurd hv (by decide)
  · rw [hoth j hjk] at hv
    exact noVer_getD h0 j hv

/-- `returnInputs` of ids the state holds writes no verifying task: each input enters its last implementation step. -/
theorem returnInputs_noVer (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff)
    (hC : Rows.Contract st.s) (hin : ∀ id ∈ ids, id ∈ st.s.tasks.map (·.id)) (h0 : NoVer st.s.tasks) :
    NoVer (returnInputs st ids base carried).s.tasks := by
  unfold returnInputs
  simp only [Id.run_bind, Id.run_pure]
  refine (Rows.forIn_inv_mem ids st _ (fun y : Stepping =>
    Rows.Contract y.s ∧ y.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ NoVer y.s.tasks) ⟨hC, rfl, h0⟩ ?_).2.2
  intro id hid y ⟨hy, hyid, hy0⟩
  try dsimp only
  split
  · exact ⟨hy, hyid, hy0⟩
  · rename_i hc
    simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hc
    obtain ⟨h1, h2, h3⟩ := returnInput_facts y id _ carried hy (by rw [hyid]; exact hin id hid) hc.2 hy0
    exact ⟨h1, h2.trans hyid, h3⟩

theorem waitAttestation_cases (st : Stepping) (j : Nat) :
    (waitAttestation st j).s.tasks = st.s.tasks ∨
      (waitAttestation st j).s.tasks = st.s.tasks.set j { st.s.tasks.getD j default with wait := WaitAttestation } := by
  unfold waitAttestation
  dsimp only
  split
  · right
    show putTask _ _ _ = _
    rw [(SettleFrame.same_forgetRunningAgent _ _).1, (SettleFrame.same_mootOwed _ _ _).1]
    rfl
  · left
    rfl

/-- A loop whose every pass keeps the tasks keeps them. -/
theorem forIn_tasks {α : Type} (l : List α) (x : Stepping) (f : α → Stepping → Id (ForInStep Stepping))
    (hf : ∀ a r, (ForInStep.run (f a r)).s.tasks = r.s.tasks) : (forIn l x f).s.tasks = x.s.tasks :=
  forIn_invariant l x f (fun r => r.s.tasks = x.s.tasks) rfl fun a r hr => (hf a r).trans hr

/-- The rows' contract reads only the tasks. -/
theorem rc_of_tasks {a b : State} (h : b.tasks = a.tasks) (hC : Rows.Contract a) : Rows.Contract b := by
  unfold Rows.Contract
  rw [h]
  exact hC

/-- `returnAttested` writes no verifying task: the task waits for its attestation, and, no task verifying, each failed
input enters its last implementation step. -/
theorem returnAttested_noVer (st : Stepping) (ti : Nat) (c : Handoff) (hC : Rows.Contract st.s)
    (hti : ti < st.s.tasks.length) (h0 : NoVer st.s.tasks) : NoVer (returnAttested st ti c).2.s.tasks := by
  have hav : aTaskVerifies st.s.tasks = false := (aTaskVerifies_eq_false (tasks := st.s.tasks)).mpr h0
  unfold returnAttested
  simp only [Id.run_pure, Id.run_bind, hav, Bool.false_eq_true, ↓reduceIte]
  split
  · exact h0
  · rename_i hg
    split
    · exact h0
    · have himp : implements (st.s.tasks.getD ti default) = false := by
        cases hm : implements (st.s.tasks.getD ti default)
        · rfl
        · exact absurd (by simp only [hm, Bool.or_true, Bool.true_or]) hg
      have hW : Rows.Contract (waitAttestation st ti).s ∧
          (waitAttestation st ti).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ NoVer (waitAttestation st ti).s.tasks := by
        refine ⟨?_, ?_, noVer_waitAttestation h0⟩
        · rcases waitAttestation_cases st ti with h | h
          · exact rc_of_pointwise hC (by rw [h]) fun j => by rw [h]; exact ⟨rfl, rfl⟩
          · refine rc_of_pointwise hC (by rw [h]; simp) fun j => ?_
            rw [h]
            by_cases hj : j = ti
            · subst hj
              rw [SettleFrame.getD_set_self hti]
              exact ⟨rfl, rfl⟩
            · rw [SettleFrame.getD_set_ne hj]
              exact ⟨rfl, rfl⟩
        · rcases waitAttestation_cases st ti with h | h
          · rw [h]
          · rw [h]
            exact SettleFrame.map_id_set rfl
      suffices hS : ∀ y : Stepping, y.s.tasks = (waitAttestation st ti).s.tasks → ∀ ids base,
          (∀ id ∈ ids, id ∈ st.s.tasks.map (·.id)) → NoVer (returnInputs y ids base c).s.tasks by
        refine hS _ (forIn_tasks _ _ _ fun _ r => by
          first
            | exact tellInputHead_tasks _ _ _ _ _
            | (simp only [ForInStep.run]; exact tellInputHead_tasks _ _ _ _ _)) _ _ fun id hid => ?_
        exact failedInputs_found himp id hid
      intro y hy ids base hin
      refine returnInputs_noVer y ids base c (rc_of_tasks hy hW.1) (fun id hid => ?_) (by rw [hy]; exact hW.2.2)
      rw [show y.s.tasks.map (·.id) = st.s.tasks.map (·.id) by rw [hy]; exact hW.2.1]
      exact hin id hid

/-- A place before a task's own, at a step of its line whose merge is its last place, is no merge. -/
theorem not_merge_before {T : Task} {p : Int64}
    (hL : ∀ k < T.line.length, (T.line.getD k default).phase = Merging → k + 1 = T.line.length)
    (hN : T.line.length < 2 ^ 62) (hok : (stepAt T T.«at»).2 = true) (hp : (stepAt T p).2 = true)
    (hlt : p < T.«at») : (stepAt T p).1.phase ≠ Merging := by
  intro hm
  obtain ⟨p1, -⟩ := stepAt_bounds hp hN
  obtain ⟨-, a2⟩ := stepAt_bounds hok hN
  have hlt' := Int64.lt_iff_toInt_lt.mp hlt
  have hk0 := Int.toNat_of_nonneg (show (0 : Int) ≤ p.toInt - 1 by omega)
  generalize (p.toInt - 1).toNat = k at hk0
  have hk : k < T.line.length := by omega
  have hpk : p = Int64.ofNat (k + 1) := by
    apply Int64.toInt_inj.mp
    rw [Rows.ofNat_toInt (by omega)]
    omega
  rw [hpk, Rows.stepAt_place T hk hN] at hm
  have := hL k hk hm
  omega

theorem returnTarget_isStep {t : Task} (h : returnTarget t ≠ 0) : isStepPlace t (returnTarget t) = true := by
  rw [Rows.returnTarget_eq] at h ⊢
  rcases hf : Rows.firstImpl t t.line 1 with _ | q
  · rw [hf] at h
    exact absurd rfl h
  · simp only [Option.getD_some]
    exact ProgressEntry.firstImpl_step t t.line 1 q hf

/-- The place a fail returns a task to, from a step of its line that is no merge and to a place before its own, is
neither its retro nor its merge. -/
theorem target_working {T : Task} {rt : Int64}
    (hL : ∀ k < T.line.length, (T.line.getD k default).phase = Merging → k + 1 = T.line.length)
    (hN : T.line.length < 2 ^ 62) (hok : (stepAt T T.«at»).2 = true) (hph : (stepAt T T.«at»).1.phase ≠ Merging)
    (hnr : ∀ p, (stepAt T p).1.phase ≠ Retro) (hrt : 0 < rt → rt < T.«at») :
    (stepAt T (targetOf T rt)).1.phase ≠ Merging ∧ (stepAt T (targetOf T rt)).1.phase ≠ Retro := by
  refine ⟨?_, hnr _⟩
  unfold targetOf
  split
  · rename_i hp
    exact not_merge_before hL hN hok (ProgressReport.stepAt_before hok hp (hrt hp)) (hrt hp)
  · split
    · exact hph
    · rename_i hne
      exact phase_of_isStepPlace (returnTarget_isStep hne)

/-- **A return writes no verifying task**: from a running task at a step of its line that is no merge, on a line whose
merge is its last place and that holds no retro, to a place before its own where the report names one. -/
theorem returnWork_noVer (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (n : Notice)
    (w : StepRecord) (hC : Rows.Contract st.s) (hti : ti < st.s.tasks.length)
    (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hph : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase ≠ Merging)
    (hrt : 0 < rt → rt < (st.s.tasks.getD ti default).«at»)
    (hlast : ∀ k < (st.s.tasks.getD ti default).line.length,
      ((st.s.tasks.getD ti default).line.getD k default).phase = Merging →
        k + 1 = (st.s.tasks.getD ti default).line.length)
    (hnr : ∀ p, (stepAt (st.s.tasks.getD ti default) p).1.phase ≠ Retro)
    (h0 : NoVer st.s.tasks) : NoVer (returnWork st ti rt c reason n w).s.tasks := by
  have hN : (st.s.tasks.getD ti default).line.length < 2 ^ 62 := hC.2.2 _ (getD_mem' hti)
  cases hr : (returnAttested st ti c).1
  · have he : returnAttested st ti c = (false, st) := Prod.ext hr (returnAttested_false hr)
    have h0' : targetOf (st.s.tasks.getD ti default) rt ≠ 0 := targetOf_ne _ (at_ne_zero_of_stepAt hok)
    have hd := target_working hlast hN hok hph hnr hrt
    rw [returnWork_back he h0']
    dsimp only
    rw [(SettleFrame.same_emit _ _).1]
    refine noVer_enter _ _ true c reason n ti ?_ (by simpa using hti) (SettleFrame.getD_set_self hti) hd.2 hd.1
      (by dsimp only; rw [hrun]; decide) ?_
    · exact put_index hC.1 hti rfl
    · exact noVer_put h0 (by dsimp only; rw [hrun]; decide)
  · have he : returnAttested st ti c = (true, (returnAttested st ti c).2) := Prod.ext hr rfl
    rw [returnWork_returned he]
    have hR := returnAttested_noVer st ti c hC hti h0
    split
    · exact hR
    · rw [(SettleFrame.same_emit _ _).1]
      exact hR

/-- A move of a passed task, at the end of its line, writes no verifying task: it passes no merge's gate (a passed task
does not merge) and does not move past its line's end. -/
theorem moveOn_noVer_passed (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hti : ti < st.s.tasks.length) (hp : (st.s.tasks.getD ti default).state = TaskPassed)
    (hend : Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1)
    (hpos : 0 < (st.s.tasks.getD ti default).line.length) (h0 : NoVer st.s.tasks) :
    NoVer (moveOn st ti c n w).s.tasks := by
  have hPT := ProgressEntry.passAttested_task st ti hti (Or.inr ⟨hp, hend, hpos⟩)
  have hrec := SettleFrame.passRecorded_state st ti
  have hPN : NoVer (passAttested st ti).2.s.tasks := by
    rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
    exact passGate_noVer h0 (by rw [hrec, hp]; decide)
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize hP : passAttested st ti = P at hPT hPN
  obtain ⟨held, B⟩ := P
  cases held
  · obtain ⟨hlen, hB⟩ := hPT
    obtain ⟨-, -, hline, -, hat, hst, -, -⟩ := hB rfl
    simp only [Bool.false_eq_true, ↓reduceIte]
    dsimp only at hlen hline hat hst hPN
    split
    · rw [(SettleFrame.same_emit _ _).1, (SettleFrame.same_tellEnded _ _).1]
      refine noVer_put ?_ ?_
      · rw [(SettleFrame.same_forgetRunningAgent _ _).1, (SettleFrame.same_mootOwed _ _ _).1]
        exact hPN
      · show doneState _ _ ≠ TaskVerifying
        unfold doneState
        split <;> decide
    · rename_i hgo
      exfalso
      apply hgo
      rw [hline, hat]
      exact hend
  · simp only [↓reduceIte]
    split
    · rw [(SettleFrame.same_emit _ _).1]
      exact hPN
    · exact hPN

/-! ## The settle of the attestations -/

/-- The task the settle's loop reads, as the stepping holds it at its index: the settle's moves keep its line, and the
reference's line meets `LineShape`. -/
theorem lineShape_at {a y : Stepping} (hy : KeepsMain a y) (hLa : ∀ u ∈ a.s.tasks, LineShape u) {n : Nat}
    (hn : n < y.s.tasks.length) : LineShape (y.s.tasks.getD n default) := by
  have hl : y.s.tasks.length = a.s.tasks.length := hy.2.2.1
  exact lineShape_congr (DoneOnly.shape_eq (hy.task n).1).2.2 (hLa _ (getD_mem' (by omega)))

/-- One pass of the settle's loop: it leaves the stepping, rejoins a task, or moves on a running task that waits for its
attestation at a step of its line. -/
theorem settleBody_run (settled : State) (t : Task) (st : Stepping) :
    ∃ y, MergedNeverBack.settleBody settled t st = ForInStep.yield y ∧
      (y = st ∨ y = rejoinAttester st (taskIndex st.s.tasks t.id).1 ∨
        t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ (stepAt t t.«at»).2 = true ∧
          ∃ c e w, y = moveOn st (taskIndex st.s.tasks t.id).1 c e w) := by
  obtain ⟨y, hb, hc⟩ := settleBody_moves settled t st
  obtain ⟨y', hb', hc'⟩ := MergedNeverBack.settleBody_cases settled t st
  have hy : y' = y := by
    rw [hb] at hb'
    injection hb' with h
    exact h.symm
  subst hy
  refine ⟨y', hb, ?_⟩
  rcases hc with h | h | ⟨hw, hok, c, e, w, h⟩
  · exact Or.inl h
  · exact Or.inr (Or.inl h)
  · rcases hc' with h' | ⟨-, h'⟩ | ⟨hr, -, -⟩
    · exact Or.inl h'
    · exact Or.inr (Or.inl h')
    · exact Or.inr (Or.inr ⟨hr, hw, hok, c, e, w, h⟩)

/-- **One pass of the settle keeps `Fine`**: while a task verifies and every task is finished the pass finishes
passed tasks and records verifying waits (`settlePass_calm`); else its finish makes no task verifying, its rejoins
write none (`noVer_rejoin`), and each move is of a running task at a step of a line of `LineShape`
(`moveOn_fine`), the task as the pass read it (each later task stays or is made done). -/
theorem pass_fine {a x : Stepping} (hK : KeepsMain a x) (hLa : ∀ u ∈ a.s.tasks, LineShape u)
    (hF : Fine x.s.tasks) : Fine (settlePass x).s.tasks := by
  rcases hF with h0 | ⟨hd, hc⟩
  case inr =>
    have hW := settlePass_calm x hc
    exact Or.inr ⟨allDone_mono (mono_wholeV hW) hd, calm_wholeV hW hc⟩
  rw [MergedNeverBack.settlePass_eq]
  split
  · exact Or.inl h0
  rename_i hg
  have hA : x.s.attests = true := by
    cases h : x.s.attests
    · rw [h] at hg
      simp at hg
    · rfl
  have hF : KeepsMain a (finishAttested x) := KeepsMain.finishAttested hK
  have hS0 : NoVer (finishAttested x).s.tasks := noVer_whole (SettleFrame.whole_finishAttested x) h0
  have hSA : (finishAttested x).s.attests = true := (SettleAttest.finishAttested_attests x).trans hA
  generalize hS : finishAttested x = S at hF hS0 hSA ⊢
  have hNS : (S.s.tasks.map (·.id)).Nodup := hF.nodup
  let P : List Task → Stepping → Prop := fun done y =>
    KeepsMain a y ∧ y.s.attests = true ∧ Fine y.s.tasks ∧ y.s.tasks.map (·.id) = S.s.tasks.map (·.id) ∧
      ∀ k, done.length ≤ k → SettleFrame.DoneOrSame (S.s.tasks.getD k default) (y.s.tasks.getD k default)
  have hP : P S.s.tasks (Id.run (forIn S.s.tasks S (MergedNeverBack.settleBody S.s))) := by
    refine Rows.forIn_prefix S.s.tasks S (MergedNeverBack.settleBody S.s) P
      ⟨hF, hSA, Or.inl hS0, rfl, fun k _ => SettleFrame.DoneOrSame.refl _⟩ ?_
    intro done t rest y hl ⟨hy, hyA, hyF, hyid, hyD⟩
    have hn : S.s.tasks.getD done.length default = t := by
      rw [hl]
      simp [List.getD_eq_getElem?_getD]
    have hnl : done.length < S.s.tasks.length := by
      rw [hl]
      simp
    have hylen : y.s.tasks.length = S.s.tasks.length := SettleFrame.length_of_ids hyid
    have hyN : (y.s.tasks.map (·.id)).Nodup := by rw [hyid]; exact hNS
    have hidx : (taskIndex y.s.tasks t.id).1 = done.length := by
      rw [Rows.taskIndex_of_ids t.id hyid, ← hn]
      exact Rows.taskIndex_nodup hNS hnl
    have hnext : ∀ k, (done ++ [t]).length ≤ k → k ≠ done.length ∧ done.length ≤ k := by
      intro k hk
      simp only [List.length_append, List.length_singleton] at hk
      exact ⟨by omega, by omega⟩
    obtain ⟨y', hb, hc⟩ := settleBody_run S.s t y
    refine ⟨y', hb, ?_⟩
    rcases hc with rfl | rfl | ⟨hr, hw, hok, c, e, w, rfl⟩
    · exact ⟨hy, hyA, hyF, hyid, fun k hk => hyD k (hnext k hk).2⟩
    · rw [hidx]
      have hfr := (SettleFrame.rejoin_frame y done.length).1
      refine ⟨KeepsMain.rejoinAttester hy, (SettleAttest.rejoin_attests _ _).trans hyA, fine_rejoin hyF _,
        hfr.1.2.2.1.trans hyid, fun k hk => ?_⟩
      exact (hyD k (hnext k hk).2).trans (hfr.2 k (hnext k hk).1)
    · rw [hidx]
      have hyt : y.s.tasks.getD done.length default = t := by
        rcases hyD done.length (Nat.le_refl _) with h | ⟨hp, -⟩
        · rw [h, hn]
        · rw [hn, hr] at hp
          exact absurd hp (by decide)
      have hfr := (SettleFrame.moveOn_frame y done.length c e w (by omega) hyN).1
      have hok' : (stepAt (y.s.tasks.getD done.length default) (y.s.tasks.getD done.length default).«at»).2 = true := by
        rw [hyt]
        exact hok
      have hph : (stepAt (y.s.tasks.getD done.length default)
          (y.s.tasks.getD done.length default).«at»).1.phase ≠ Merging := by
        have h5 := (hy.task done.length).2.2.2.2.1
        rw [hyt] at h5 ⊢
        exact h5 (Or.inl hw)
      refine ⟨KeepsMain.moveOn hy hok' hph, (SettleAttest.moveOn_attests _ _ _ _ _).trans hyA, ?_,
        hfr.1.2.2.1.trans hyid, fun k hk => (hyD k (hnext k hk).2).trans (hfr.2 k (hnext k hk).1)⟩
      rcases hyF with hy0 | ⟨hyd, -⟩
      · exact fine_of (moveOn_fine y done.length c e w hyN (by omega) hyA (Or.inl (by rw [hyt]; exact hr)) hok'
          (lineShape_at hy hLa (by omega)) hy0)
      · exfalso
        have hdn := hyd _ (getD_mem' (show done.length < y.s.tasks.length by omega))
        rw [hyt] at hdn
        exact inputDone_not_running hdn hr
  exact hP.2.2.1

/-- **The settle of the attestations keeps `Fine`**, from a stepping the walk of the merge contract reaches from a
reference whose lines meet `LineShape`. -/
theorem settle_fine {a x : Stepping} (hK : KeepsMain a x) (hLa : ∀ u ∈ a.s.tasks, LineShape u)
    (hF : Fine x.s.tasks) : Fine (settleAttestations x).s.tasks :=
  (SettleRepeat.settle_inv2 (fun y => KeepsMain a y ∧ Fine y.s.tasks)
    (fun _ ti hy => ⟨KeepsMain.rejoinAttester hy.1, fine_rejoin hy.2 ti⟩)
    (fun _ hy => ⟨KeepsMain.settlePass hy.1, pass_fine hy.1 hLa hy.2⟩) x ⟨hK, hF⟩).2

/-! ## The settle's last pass -/

theorem rejoinsUnread_inputDone {s : State} {t : Task} (h : rejoinsUnread s t = true) (hr : t.state ≠ TaskRunning) :
    inputDone t = false := by
  unfold rejoinsUnread at h
  simp only [Bool.and_eq_true, Bool.not_eq_true', Bool.or_eq_true, beq_iff_eq] at h
  obtain ⟨⟨⟨⟨⟨-, -⟩, hom⟩, hst⟩, -⟩, -⟩ := h
  rcases hst with hp | ⟨⟨hrun, -⟩, -⟩
  · simp only [inputDone, isDone, standsOnMain, hom, hp, Bool.and_false, Bool.or_false]
    decide
  · exact absurd hrun hr

/-- While every task is finished, the settle's last pass returns and rejoins none. -/
theorem returnLacking_allDone (st : Stepping) (hd : AllDone st.s.tasks) : returnLacking st = st := by
  refine Workflow.returnLacking_none fun t ht => ?_
  have hr : t.state ≠ TaskRunning := inputDone_not_running (hd t ht)
  constructor
  · cases h : returnsLacking st.s t
    · rfl
    · exact absurd (hd t ht) (by rw [returnsLacking_inputDone h hr]; decide)
  · cases h : rejoinsUnread st.s t
    · rfl
    · exact absurd (hd t ht) (by rw [rejoinsUnread_inputDone h hr]; decide)

/-- Where no task verifies, the settle's last pass writes none: each return enters a last implementation step, each
rejoin writes its task running. -/
theorem returnLacking_noVer {a st : Stepping} (hK : KeepsMain a st) (hC : Rows.Contract a.s)
    (h0 : NoVer st.s.tasks) : NoVer (returnLacking st).s.tasks := by
  rw [returnLacking_eq]
  split
  · exact h0
  · refine (forIn_invariant_mem st.s.tasks st _ (fun y : Stepping => KeepsMain a y ∧ NoVer y.s.tasks) ⟨hK, h0⟩
      fun t ht y hy => ?_).2
    obtain ⟨hy, hy0⟩ := hy
    show KeepsMain a (lackingStep st.s t y) ∧ NoVer (lackingStep st.s t y).s.tasks
    have hCy : Rows.Contract y.s := rc_of_pointwise hC hy.2.2.1 fun j =>
      ⟨(DoneOnly.shape_eq (hy.task j).1).1, (DoneOnly.shape_eq (hy.task j).1).2.2⟩
    unfold lackingStep
    split
    · rename_i hc
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
      have hf : t.id ∈ y.s.tasks.map (·.id) := by
        rw [hy.ids, ← hK.ids]
        exact List.mem_map_of_mem ht
      have hav : aTaskVerifies st.s.tasks = false := (aTaskVerifies_eq_false (tasks := st.s.tasks)).mpr h0
      simp only [hav, Bool.false_eq_true, ↓reduceIte]
      refine ⟨KeepsMain.returnMoved hy, ?_⟩
      rw [← returnInput_moved]
      exact (returnInput_facts y t.id _ default hCy hf hc.2 hy0).2.2
    · split
      · exact ⟨KeepsMain.rejoinAttester hy, noVer_rejoin _ _ hy0⟩
      · exact ⟨hy, hy0⟩

/-! ## A report -/

section Report

open DoneOnly MergedNeverBack

/-- The report's task is of its current run and runs at a step of its line that is no merge. -/
def VMoves (s : State) (r : Report) : Prop := Current s r ∧ MergedNeverBack.Moves s r ∧ StepMoves s r

/-- `C5Reach.ReachAt`, with what each move needs (`VMoves`). -/
inductive VReach (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | pre {st : Stepping} : C5Reach.Pre s t r st → VReach s t r st
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : VMoves s r → C5Reach.Pre s t r st →
      VReach s t r (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) : VMoves s r →
      C5Reach.Pre s t r st → VReach s t r (returnWork st (Case.index s r) r.returnTo c reason n w)
  | settleRound {st : Stepping} (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : VMoves s r → C5Reach.Pre s t r st →
      VReach s t r (settleRound st (Case.index s r) row before at' c n w)
  | plain {st : Stepping} (f : Effect) : Quiet f → VReach s t r st → VReach s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : VReach s t r a → VReach s t r b →
      VReach s t r (if p then a else b)

/-- The output of a taken report: a `VReach` stepping, after the attestations settle. -/
def VFinishes (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, VReach s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem vfinishes_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : p → VFinishes s t r a.run) (hb : ¬ p → VFinishes s t r b.run) :
    VFinishes s t r (if p then a else b).run := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

theorem vfinishes_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : VReach s t r st) :
    VFinishes s t r (pure (report.settleStep st) : Id (State × List Effect)).run := ⟨st, h, rfl⟩

theorem vfinishes_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : VReach s t r st) :
    VFinishes s t r (report.settleStep st) := ⟨st, h, rfl⟩

theorem VReach.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : VReach s t r st) (hq : Quiet f) : VReach s t r (emit st f).2 := VReach.plain f hq h

theorem vreach_ite {s : State} {t : Core.Time} {r : Report} {a b : Stepping} {p : Prop} [Decidable p]
    (ha : p → VReach s t r a) (hb : ¬ p → VReach s t r b) : VReach s t r (if p then a else b) := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

open Lean Elab Tactic Meta in
/-- One step of `VReach` or `C5Reach.Pre` by the head of the stepping the goal names (`rreach_step`,
`MergeDoneStep.lean`, for `VReach`). -/
elab "vreach_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let pre := tgt.getAppFn.constName? == some ``Workflow.C5Reach.Pre
  unless pre || tgt.getAppFn.constName? == some ``Workflow.VerifyingStillStep.VReach do
    throwError "vreach_step: no step for {tgt}"
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let plainStep : TacticM (TSyntax `tactic) := do
    let inner := match x with
      | .proj _ _ e => e
      | _ => x.appArg!
    let f ← Term.exprToSyntax inner.appArg!
    if pre then `(tactic| refine C5Reach.Pre.plain' (f := $f) ?_ (Workflow.quiet_of rfl))
    else `(tactic| refine VReach.plain' (f := $f) ?_ (Workflow.quiet_of rfl))
  let ctor ← (match n, pre with
    | some ``ite, true => `(tactic| apply C5Reach.Pre.ite)
    | some ``ite, false => `(tactic| refine vreach_ite (fun _ => ?_) (fun _ => ?_))
    | some ``Prod.snd, _ => plainStep
    | some ``Workflow.moveOn, false => `(tactic| apply VReach.moveOn)
    | some ``Workflow.returnWork, false => `(tactic| apply VReach.returnWork)
    | some ``Workflow.settleRound, false => `(tactic| apply VReach.settleRound)
    | _, false => `(tactic| apply VReach.pre)
    | some ``Workflow.tellLateReview, true => `(tactic| apply C5Reach.Pre.lateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead, true => `(tactic| apply C5Reach.Pre.pullRequest)
    | some ``Workflow.keepAttestations, true => `(tactic| apply C5Reach.Pre.keep)
    | some ``Workflow.mergerCompleted, true => `(tactic| apply C5Reach.Pre.merger)
    | some ``Workflow.Stepping.mk, true => `(tactic| apply C5Reach.Pre.rows)
    | _, true => throwError "vreach_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

set_option maxHeartbeats 1000000 in
/-- A taken report of the task's current run: a `VReach` stepping, settled. -/
theorem report_vfinishes_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r) :
    VFinishes s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.true_and, Bool.false_and, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk]
  repeat' (first | (intro _) | with_reducible apply vfinishes_ite)
  all_goals first | with_reducible apply vfinishes_settle | with_reducible apply vfinishes_settle'
  all_goals repeat' vreach_step
  all_goals first
    | (apply C5Reach.Pre.base'; rfl)
    | exact ⟨hC, moves_of_one g3 ‹_› (by decide), stepMoves_of_one ‹_› (by decide)⟩
    | exact ⟨hC, moves_of_two g3 ‹_› (by decide) (by decide), stepMoves_of_two ‹_› (by decide) (by decide)⟩

set_option maxHeartbeats 1000000 in
/-- A taken report that is not of the task's current run: rule 17's writes alone, settled. -/
theorem report_vfinishes_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    VFinishes s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hlf := RefusedLater.left hR hC
  have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.not_false, Bool.false_and, Bool.and_false, Id.run_pure, f0, g1, g2, g3, fc, l1,
    l3, l4, l5, l6, l8, fwk, hlf]
  repeat' (first | (intro _) | with_reducible apply vfinishes_ite)
  all_goals first | with_reducible apply vfinishes_settle | with_reducible apply vfinishes_settle'
  all_goals repeat' vreach_step
  all_goals (apply C5Reach.Pre.base'; rfl)

theorem report_vfinishes {s : State} {t : Core.Time} {r : Report} (h : Taken s r) : VFinishes s t r (report s t r) := by
  by_cases hC : Current s r
  · exact report_vfinishes_current h hC
  · exact report_vfinishes_left h hC

theorem VReach.rreach {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : VReach s t r st) :
    RReach s t r st := by
  induction h with
  | pre hp => exact RReach.pre hp
  | moveOn c n w hm hp => exact RReach.moveOn c n w hm.2.2 hp
  | returnWork c reason n w _ hp => exact RReach.returnWork c reason n w hp
  | settleRound row before at' c n w hm hp => exact RReach.settleRound row before at' c n w hm.2.2 hp
  | plain f hq _ ih => exact RReach.plain f hq ih
  | ite _ _ iha ihb => exact RReach.ite iha ihb

end Report

/-- The rows' contract of a stepping rule 17 reaches before a move. -/
theorem rc_of_kept {s : State} {st : Stepping} (hC : Rows.Contract s) (h : C5Reach.Kept s st) : Rows.Contract st.s :=
  rc_of_pointwise hC (SettleFrame.length_of_ids h.ids) fun j => ⟨(h.getD j).1, (h.getD j).2.2⟩

/-- The review round of the report's task, from a stepping where no task verifies: its evidence writes keep the tasks,
its approval moves the task (`moveOn_fine`), its rejection returns it (`returnWork_noVer`). -/
theorem settleRound_fine (st : Stepping) (ti : Nat) (row : Row) (before : Round) (at' : Core.Time) (c : Handoff)
    (n : Notice) (w : StepRecord) (hC : Rows.Contract st.s) (hti : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hph : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase ≠ Merging)
    (hlast : ∀ k < (st.s.tasks.getD ti default).line.length,
      ((st.s.tasks.getD ti default).line.getD k default).phase = Merging →
        k + 1 = (st.s.tasks.getD ti default).line.length)
    (hLS : LineShape (st.s.tasks.getD ti default)) (h0 : NoVer st.s.tasks) :
    Fine (settleRound st ti row before at' c n w).s.tasks := by
  have hfr : ∀ {a b : Stepping}, ProgressEntry.Fr a b → NoVer a.s.tasks → NoVer b.s.tasks := by
    intro a b f ha0 u hu hv
    obtain ⟨i, -, rfl⟩ := mem_getD' hu
    obtain ⟨hs, -, -, -⟩ := ProgressReport.fr_task_at f i
    rw [hs] at hv
    exact noVer_getD ha0 i hv
  have hEv : ∀ {X : Stepping}, EvidenceOnly st X →
      X.s.tasks = st.s.tasks ∧ X.s.attests = st.s.attests := fun {X} h =>
    ⟨by rw [h.2], by rw [h.2]⟩
  obtain ⟨jt, ja⟩ := hEv (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  obtain ⟨at_, aa⟩ := hEv (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  unfold settleRound
  dsimp only [Id.run, pure, bind]
  split
  · split
    · refine Or.inl (hfr ((ProgressReport.fr_tellRejection _ _ _ _).trans (ProgressReport.fr_openRound _ _ _)) ?_)
      rw [jt]
      exact h0
    · refine Or.inl ?_
      generalize (rejectedAttestation st (st.s.tasks.getD ti default) row).2 = X at jt ja ⊢
      have hCX : Rows.Contract X.s := by unfold Rows.Contract; rw [jt]; exact hC
      revert hrun hok hph hlast hLS hti h0
      rw [← jt]
      intro hti hrun hok hph hlast hLS h0
      exact returnWork_noVer X ti 0 c _ n w hCX hti hrun hok hph (fun h => absurd h (by decide)) hlast hLS.1 h0
  · split
    · split
      · refine Or.inl (hfr (ProgressReport.fr_openRound _ _ _) ?_)
        rw [at_]
        exact h0
      · generalize (approveAttestation st (st.s.tasks.getD ti default) row).2 = X at at_ aa ⊢
        have hN : (X.s.tasks.map (·.id)).Nodup := by rw [at_]; exact hC.1
        revert hrun hok hLS hti h0
        rw [← at_]
        intro hti hrun hok hLS h0
        exact fine_of (moveOn_fine X ti c n w hN hti (aa.trans ha) (Or.inl hrun) hok hLS h0)
    · split
      · split
        · exact Or.inl (hfr ((ProgressReport.fr_tellStuckMergeState _ _ _ _).trans
            (ProgressReport.fr_openRound _ _ _)) h0)
        · exact Or.inl (hfr ((ProgressReport.fr_stuckRound _ _ _ _ _).trans (ProgressReport.fr_openRound _ _ _)) h0)
      · exact Or.inl (hfr (ProgressReport.fr_openRound _ _ _) h0)

/-- What a report's stepping before its settle keeps, from a state where no task verifies. -/
theorem vreach_fine {s : State} {t : Core.Time} {r : Report} (hI : Inv s) (hM : MergeContract s)
    (ha : s.attests = true) (hL : AttestingLinesNoRetro s) (hT : Taken s r) (h0 : NoVer s.tasks) {st : Stepping}
    (h : VReach s t r st) : Fine st.s.tasks := by
  have hpre : ∀ {x : Stepping}, C5Reach.Pre s t r x →
      Rows.Contract x.s ∧ x.s.attests = true ∧ NoVer x.s.tasks ∧
        ((x.s.tasks.map (·.id)).Nodup) ∧
        (Case.index s r < x.s.tasks.length → (x.s.tasks.getD (Case.index s r) default).line =
          (Case.task s r).line) := fun {x} hp => by
    have hk := hp.kept
    refine ⟨rc_of_kept hI.1.1 hk, hk.2.1.trans ha, noVer_of_states ?_ h0, by rw [hk.ids]; exact hI.1.1.1,
      fun _ => (hk.getD _).2.2⟩
    have h1 := congrArg (fun l => l.map (fun p => p.2.2.2.1)) hk.1
    simpa [C5Reach.Places, List.map_map, Function.comp_def] using h1
  have hlt : Case.index s r < s.tasks.length := (C5Frames.taskIndex_found hT.1.1.1.2.2.1).1
  have hTm : Case.task s r ∈ s.tasks := getD_mem' hlt
  have hLS : LineShape (Case.task s r) := hL ha _ hTm
  have hlast := hM.last _ hTm
  induction h with
  | pre hp => exact Or.inl (hpre hp).2.2.1
  | moveOn c n w hm hp =>
    obtain ⟨hC, hA, hp0, hN, hl⟩ := hpre hp
    obtain ⟨m1, m2, m3, -⟩ := ProgressReport.moved_task hT hm.2.1 hp
    exact fine_of (moveOn_fine _ _ c n w hN m1 hA (Or.inl m2) m3 (lineShape_congr (hl m1) hLS) hp0)
  | @returnWork x c reason n w hm hp =>
    obtain ⟨hC, -, hp0, -, hl⟩ := hpre hp
    obtain ⟨m1, m2, m3, m4⟩ := ProgressReport.moved_task hT hm.2.1 hp
    have hph : (stepAt (x.s.tasks.getD (Case.index s r) default)
        (x.s.tasks.getD (Case.index s r) default).«at»).1.phase ≠ Merging := by
      rw [m4, Rows.stepAt_congr (hl m1)]
      exact hm.2.2.2
    refine Or.inl (returnWork_noVer _ _ _ c reason n w hC m1 m2 m3 hph ?_ ?_ ?_ hp0)
    · intro hr
      rw [m4]
      exact ProgressReport.returnTo_lt hT hm.1 hr
    · rw [hl m1]
      exact hlast
    · intro p
      rw [Rows.stepAt_congr (hl m1)]
      exact hLS.1 p
  | @settleRound x row before at' c n w hm hp =>
    obtain ⟨hC, hA, hp0, -, hl⟩ := hpre hp
    obtain ⟨m1, m2, m3, m4⟩ := ProgressReport.moved_task hT hm.2.1 hp
    have hph : (stepAt (x.s.tasks.getD (Case.index s r) default)
        (x.s.tasks.getD (Case.index s r) default).«at»).1.phase ≠ Merging := by
      rw [m4, Rows.stepAt_congr (hl m1)]
      exact hm.2.2.2
    exact settleRound_fine _ _ row before at' c n w hC m1 hA m2 m3 hph (by rw [hl m1]; exact hlast)
      (lineShape_congr (hl m1) hLS) hp0
  | plain f _ _ ih =>
    rw [(SettleFrame.same_emit _ _).1]
    exact ih
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-- **A report from a state where no task verifies leaves no task verifying, or every task finished.** -/
theorem report_fine (s : State) (t : Core.Time) (r : Report) (hI : Inv s) (hM : MergeContract s)
    (ha : s.attests = true) (hL : AttestingLinesNoRetro s) (h0 : NoVer s.tasks) : Fine (report s t r).1.tasks := by
  rcases report_cases s r with h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact Or.inl h0
  · rw [report_noRun h]
    obtain ⟨code, w, he⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [he]
    exact Or.inl h0
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact Or.inl h0
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact Or.inl h0
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact Or.inl h0
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]
    exact Or.inl h0
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact Or.inl h0
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    refine Or.inl (noVer_of_eq ?_ h0)
    show (Stepping.s (if _ then _ else _)).tasks = _
    split
    · split <;> rfl
    · rfl
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact Or.inl h0
    · rw [hw]
      exact Or.inl h0
  · obtain ⟨st, hR, hout⟩ := report_vfinishes (t := t) h
    rw [hout]
    have hlt : Case.index s r < s.tasks.length := (C5Frames.taskIndex_found h.1.1.1.2.2.1).1
    exact settle_fine (rreach_main hI.1.1 hM hlt hR.rreach) (fun u hu => hL ha u hu)
      (vreach_fine hI hM ha hL h h0 hR)

/-! ## A pull request event -/

/-- A write of the task at `ti` that keeps its state, over a stepping where no task verifies or every task is finished,
and where no other task verifies: no task verifies after it, or every task is finished. -/
theorem fine_put_state {M : Stepping} {ti : Nat} {X : Task} (hlM : ti < M.s.tasks.length)
    (hXs : X.state = (M.s.tasks.getD ti default).state)
    (hothers : ∀ j, j ≠ ti → (M.s.tasks.getD j default).state ≠ TaskVerifying)
    (hM : NoVer M.s.tasks ∨ AllDone M.s.tasks) : Fine (putTask M.s.tasks ti X) := by
  have hput : ∀ j, j ≠ ti → (putTask M.s.tasks ti X).getD j default = M.s.tasks.getD j default := fun j hj => by
    unfold putTask
    exact SettleFrame.getD_set_ne hj
  have hself : (putTask M.s.tasks ti X).getD ti default = X := ProgressEntry.getD_putTask_self hlM _
  have hlen : (putTask M.s.tasks ti X).length = M.s.tasks.length := by simp [putTask]
  by_cases hd : isDone (M.s.tasks.getD ti default) = true
  · rcases hM with hM0 | hMd
    · exact Or.inl (noVer_put hM0 (by rw [hXs]; exact noVer_getD hM0 ti))
    · refine fine_of (Or.inr fun u hu => ?_)
      obtain ⟨j, hj, rfl⟩ := mem_getD' hu
      by_cases hjt : j = ti
      · subst hjt
        rw [hself]
        have hX : isDone X = true := by unfold isDone at hd ⊢; rw [hXs]; exact hd
        simp [inputDone, hX]
      · rw [hput j hjt]
        exact hMd _ (getD_mem' (by rw [← hlen]; exact hj))
  · refine Or.inl fun u hu hv => ?_
    obtain ⟨j, -, rfl⟩ := mem_getD' hu
    by_cases hjt : j = ti
    · subst hjt
      rw [hself, hXs] at hv
      exact hd (by unfold isDone; rw [hv]; rfl)
    · rw [hput j hjt] at hv
      exact hothers j hjt hv

/-- A move whose take of the merge leaves every task finished, then the record of the task's head on main: the head
changes no state, and a task that verifies after the move is the moved task (`moveOn`'s frame writes no other task
verifying), finished whatever its head. -/
theorem fine_applyOnMain (st : Stepping) (at' : Core.Time) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (head : String) (hN : (st.s.tasks.map (·.id)).Nodup) (hti : ti < st.s.tasks.length) (h0 : NoVer st.s.tasks)
    (hM : NoVer (moveOn { st with s.movedAt := at' } ti c n w).s.tasks ∨
      AllDone (moveOn { st with s.movedAt := at' } ti c n w).s.tasks) :
    Fine (applyOnMain st at' ti c n w head).s.tasks := by
  unfold applyOnMain
  dsimp only
  have hfr := (SettleFrame.moveOn_frame { st with s.movedAt := at' } ti c n w hti hN).1
  generalize moveOn { st with s.movedAt := at' } ti c n w = M at hM hfr ⊢
  have hlM : ti < M.s.tasks.length := by rw [hfr.1.length]; exact hti
  have hothers : ∀ j, j ≠ ti → (M.s.tasks.getD j default).state ≠ TaskVerifying := by
    intro j hj hv
    rcases hfr.2 j hj with h | ⟨-, h⟩
    · rw [h] at hv
      exact noVer_getD h0 j hv
    · rw [h] at hv
      exact absurd hv (by show TaskDone ≠ TaskVerifying; decide)
  exact fine_put_state hlM rfl hothers hM

/-- **A pull request event from a state where no task verifies leaves no task verifying, or every task finished.** -/
theorem pullRequest_fine (s : State) (at_ : Core.Time) (p : PullRequestEvent) (hI : Inv s)
    (ha : s.attests = true) (hL : AttestingLinesNoRetro s) (h0 : NoVer s.tasks) :
    Fine (pullRequestEvent s at_ p).1.tasks := by
  have hN : (s.tasks.map (·.id)).Nodup := hI.1.1.1
  unfold pullRequestEvent
  simp only [Id.run_bind, Rows.id_bind, Rows.id_pure, Rows.id_run]
  split
  · exact Or.inl h0
  split
  · exact Or.inl h0
  rename_i hfound
  simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not,
    Bool.not_eq_false] at hfound
  obtain ⟨hf, himp⟩ := hfound
  have hlt := SettleFrame.taskIndex_bound hf
  have hTm : s.tasks.getD (taskIndex s.tasks p.task).1 default ∈ s.tasks := getD_mem' hlt
  have hok : (stepAt (s.tasks.getD (taskIndex s.tasks p.task).1 default)
      (s.tasks.getD (taskIndex s.tasks p.task).1 default).«at»).2 = true :=
    MergedNeverBack.stepAt_ok_of_standing himp (by decide) (by decide) (by decide) (by decide) (by decide)
  have hph : (stepAt (s.tasks.getD (taskIndex s.tasks p.task).1 default)
      (s.tasks.getD (taskIndex s.tasks p.task).1 default).«at»).1.phase = Implementing :=
    DoneKept.phase_of_standing himp (by unfold MergedNeverBack.StepPhaseOf; decide)
  have hpm : (stepAt (s.tasks.getD (taskIndex s.tasks p.task).1 default)
      (s.tasks.getD (taskIndex s.tasks p.task).1 default).«at»).1.phase ≠ Merging := by rw [hph]; decide
  have hpr : (stepAt (s.tasks.getD (taskIndex s.tasks p.task).1 default)
      (s.tasks.getD (taskIndex s.tasks p.task).1 default).«at»).1.phase ≠ Retro := by rw [hph]; decide
  have hLS : LineShape (s.tasks.getD (taskIndex s.tasks p.task).1 default) := hL ha _ hTm
  have hmove : ∀ (st : Stepping) (c : Handoff) (n : Notice) (w : StepRecord), st.s.tasks = s.tasks →
      st.s.attests = true →
      NoVer (moveOn st (taskIndex s.tasks p.task).1 c n w).s.tasks ∨
        AllDone (moveOn st (taskIndex s.tasks p.task).1 c n w).s.tasks := by
    intro st c n w hst hsa
    have hNs : (st.s.tasks.map (·.id)).Nodup := by rw [hst]; exact hN
    have hlts : (taskIndex s.tasks p.task).1 < st.s.tasks.length := by rw [hst]; exact hlt
    rcases standing_implementing himp with hr | hp
    · have h := moveOn_fine st (taskIndex s.tasks p.task).1 c n w hNs hlts hsa (Or.inl (by rw [hst]; exact hr))
        (by rw [hst]; exact hok) (by rw [hst]; exact hLS) (by rw [hst]; exact h0)
      exact h
    · obtain ⟨hend, hpos⟩ := (hI.2.2.1 _ hTm).1 hp
      exact Or.inl (moveOn_noVer_passed st _ c n w hlts (by rw [hst]; exact hp) (by rw [hst]; exact hend)
        (by rw [hst]; exact hpos) (by rw [hst]; exact h0))
  split
  · exact Or.inl h0
  split
  · exact Or.inl h0
  split
  · split
    · split
      · exact fine_applyOnMain _ _ _ _ _ _ _ hN hlt h0 (hmove _ _ _ _ rfl ha)
      · unfold Fine
        left
        dsimp only
        exact noVer_endHold _ _ _ _ hN hlt hpr hpm h0
    · exact Or.inl h0
  · split
    · split
      · exact fine_of (hmove _ _ _ _ rfl ha)
      · exact Or.inl h0
    · split
      · exact Or.inl h0
      · exact Or.inl h0

/-! ## The settle -/

/-- The settle's last pass only adds effects, keeping their ids. -/
theorem returnLacking_grows (st : Stepping) : ProgressEntry.Grows st (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact ProgressEntry.Grows.refl _
  · refine ProgressSettle.forIn_holds (fun b : Stepping => ProgressEntry.Grows st b) (ProgressEntry.Grows.refl _)
      fun t _ b hb => hb.trans ?_
    show ProgressEntry.Grows b (lackingStep st.s t b)
    unfold lackingStep
    split
    · split
      · exact ProgressEntry.grows_waitVerifying _ _
      · rw [← returnInput_moved]
        exact ProgressEntry.grows_returnInput _ _ _ _ _
    · split
      · exact ProgressEntry.grows_rejoinAttester _ _
      · exact ProgressEntry.Grows.refl _

/-- **A settle from a state where no task verifies leaves no task verifying, or every task finished**: the release of
the waits for a verifying writes none (`noVer_releaseVerifying`); the settle of the attestations keeps `Fine`
(`settle_fine`); the run end keeps the tasks; the release of a retro held for children moves nothing, since the settle
keeps the invariant within the fact and its effects' ids above 0 show the counter did not wrap; the join of the carried
joins keeps each task's state and finish; the last pass writes no verifying task, and changes nothing while every task
is finished. -/
theorem settle_event_fine (s : State) (at_ : Core.Time) (hI : Inv s) (hM : MergeContract s) (ha : s.attests = true)
    (hL : AttestingLinesNoRetro s) (hP : IdsPositive (settle s at_).2) (h0 : NoVer s.tasks) :
    Fine (settle s at_).1.tasks := by
  have hK0 : KeepsMain { s, effects := [], «at» := at_ } { s, effects := [], «at» := at_ } :=
    KeepsMain.refl_of hI.1.1 hM
  have hKR := KeepsMain.releaseVerifying hK0
  have hLa : ∀ u ∈ ({ s, effects := [], «at» := at_ } : Stepping).s.tasks, LineShape u := fun u hu => hL ha u hu
  have hA := settle_fine hKR hLa (Or.inl (noVer_releaseVerifying h0))
  have hKA := KeepsMain.settleAttestations hKR
  have hkeep : ProgressEntry.Keeps []
      (endOverRuns (settleAttestations (releaseVerifying { s, effects := [], «at» := at_ })) none) :=
    ProgressSettle.endOverRuns_keeps (starting := none)
      (ProgressReport.settleAttestations_keeps _ (ProgressEntry.releaseVerifying_keeps (ProgressEntry.Keeps.start hI)))
      (fun x hx => hx) (fun p hp => by cases hp)
  show Fine (returnLacking (joinCarried (releaseHeldRetro (endOverRuns
    (settleAttestations (releaseVerifying { s, effects := [], «at» := at_ })) none)))).s.tasks
  have hP' : IdsPositive (returnLacking (joinCarried (releaseHeldRetro (endOverRuns
      (settleAttestations (releaseVerifying { s, effects := [], «at» := at_ })) none)))).effects := hP
  generalize settleAttestations (releaseVerifying { s, effects := [], «at» := at_ }) = A at hA hKA hkeep hP'
  have hB : (endOverRuns A none).s.tasks = A.s.tasks := endOverRuns_tasks A none
  have hKB : KeepsMain { s, effects := [], «at» := at_ } (endOverRuns A none) := KeepsMain.endOverRuns hKA
  generalize endOverRuns A none = B at hB hKB hkeep hP'
  have hrel : releaseHeldRetro B = B := by
    rcases hkeep with hbad | hinv
    · exfalso
      have hg : ProgressEntry.Grows B (returnLacking (joinCarried (releaseHeldRetro B))) :=
        ((ProgressSettle.grows_releaseHeldRetro_of ProgressEntry.grows_enter B).trans
          (ProgressSettle.joinCarried_grows _)).trans (returnLacking_grows _)
      obtain ⟨f, hf, hle⟩ := hbad.grows hg
      have h1 := hP' f hf
      rw [Int64.lt_iff_toInt_lt] at h1
      rw [Int64.le_iff_toInt_le] at hle
      simp at h1 hle
      omega
    · exact ProgressSettle.releaseHeldRetro_inv hinv
  rw [hrel]
  have hD := joinCarried_map B finKey (fun t => by unfold SettleKeeps.joinedTask; split <;> rfl)
  have hFB : Fine B.s.tasks := by rw [hB]; exact hA
  have hFD : Fine (joinCarried B).s.tasks := fine_of_finKey hD hFB
  have hKD : KeepsMain { s, effects := [], «at» := at_ } (joinCarried B) := KeepsMain.joinCarried hKB
  rcases hFD with hD0 | ⟨hDd, hDc⟩
  · exact Or.inl (returnLacking_noVer hKD hI.1.1 hD0)
  · rw [returnLacking_allDone _ hDd]
    exact Or.inr ⟨hDd, hDc⟩

/-! ## Every core step -/

/-- A step keeps each task's line at its index (`DoneKept.step_mainOut`). -/
theorem step_lines (s : State) (e : Event) (hc : Rows.Contract s) (hm : MergeContract s) :
    (step s e).1.tasks.length = s.tasks.length ∧
      ∀ i, ((step s e).1.tasks.getD i default).line = (s.tasks.getD i default).line := by
  obtain ⟨x, hx, hk⟩ := step_mainOut s e hc hm
  rw [hx]
  exact ⟨hk.2.2.1, fun i => (DoneOnly.shape_eq (hk.task i).1).2.2⟩

/-- **A core step keeps the premises `verifyingStill_step` reads of its state beside `Inv`**: the loader's contract on
tasks that merge (`DoneKept.step_keeps_mergeContract`) and `AttestingLinesNoRetro`, since a step keeps each task's line
at its index (`Inv` it keeps within a fact, `Progress.allEventsKeep_step`). -/
theorem step_keeps_premises (s : State) (e : Event) (hI : Inv s) (hM : MergeContract s) (ha : s.attests = true)
    (hL : AttestingLinesNoRetro s) : MergeContract (step s e).1 ∧ AttestingLinesNoRetro (step s e).1 := by
  refine ⟨step_keeps_mergeContract hI.1.1 hM, fun _ u hu => ?_⟩
  obtain ⟨hl, hi⟩ := step_lines s e hI.1.1 hM
  obtain ⟨i, hi', rfl⟩ := mem_getD' hu
  exact lineShape_congr (hi i) (hL ha _ (getD_mem' (by omega)))

/-- **Every core step keeps `VerifyingStill` on a plan that attests**, from a state that keeps `Inv`, the loader's
contract on tasks that merge and `AttestingLinesNoRetro`, where the event meets `EventOK` and mints ids above 0. A
report moves its task only from a step of its line that is no merge (`VReach`, the branch its standing takes), so no
invariant on the place of a wait for attestation is read: the core writes that wait only at a step place. -/
theorem verifyingStill_step (s : State) (e : Event) (hI : Inv s) (hE : EventOK s e) (hP : IdsPositive (step s e).2)
    (hM : MergeContract s) (ha : s.attests = true) (hL : AttestingLinesNoRetro s) (hV : VerifyingStill s) :
    VerifyingStill (step s e).1 := by
  rcases noVer_or s with h0 | hv
  · by_cases hr : e.kind = EventReport
    · rw [Workflow.step_report_eq hr]
      exact still_of_fine (report_fine s _ _ hI hM ha hL h0)
    by_cases hp : e.kind = EventPullRequest
    · rw [ProgressEvents.step_pullRequest hp]
      exact still_of_fine (pullRequest_fine s _ _ hI ha hL h0)
    by_cases hs : e.kind = EventSettle
    · rw [ProgressSettle.step_settle hs] at hP ⊢
      exact still_of_fine (settle_event_fine s _ hI hM ha hL hP h0)
    exact verifyingStill_step_other s e hI hE hr hp hs hV
  · exact verifyingStill_step_verifying s e hI hv hV

/-! ## The control of `AttestingLinesNoRetro` -/

/-- `VerifyingStill.unattestedState` on a plan that attests: the line of `m`, the task that merges, holds its retro
before its merge. -/
def retroAttesting : State := { unattestedState with attests := true }

theorem retroAttesting_inv : Inv retroAttesting := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

/-- **The control**: every premise of `verifyingStill_step` holds but `AttestingLinesNoRetro`, on a plan that attests
whose task that merges holds its retro on its line; `m`'s retro completes into its merge, which it takes past no gate,
while `x` runs, so the step does not keep `VerifyingStill`. -/
theorem retro_breaks :
    retroAttesting.attests = true ∧ Inv retroAttesting ∧ EventOK retroAttesting retroDone ∧
      IdsPositive (step retroAttesting retroDone).2 ∧ MergeContract retroAttesting ∧
      ¬ AttestingLinesNoRetro retroAttesting ∧ VerifyingStill retroAttesting ∧
      ¬ VerifyingStill (step retroAttesting retroDone).1 := by
  refine ⟨rfl, retroAttesting_inv, by decide +kernel, by decide +kernel, by decide +kernel, fun h => ?_,
    by decide +kernel, by decide +kernel⟩
  have hm : vsMR 2 ∈ retroAttesting.tasks := List.mem_cons_of_mem _ List.mem_cons_self
  exact (h rfl _ hm).1 2 (by decide +kernel)

/-- **The control of the plan that attests**: every premise of `verifyingStill_step` holds but `attests = true`
(`AttestingLinesNoRetro` holds vacuously), and the step does not keep `VerifyingStill`
(`VerifyingStill.unattested`). -/
theorem unattested_breaks :
    unattestedState.attests = false ∧ Inv unattestedState ∧ EventOK unattestedState retroDone ∧
      IdsPositive (step unattestedState retroDone).2 ∧ MergeContract unattestedState ∧
      AttestingLinesNoRetro unattestedState ∧ VerifyingStill unattestedState ∧
      ¬ VerifyingStill (step unattestedState retroDone).1 :=
  ⟨rfl, unattested_inv, unattested_ok, by decide +kernel, by decide +kernel, fun h => absurd h (by decide),
    by decide +kernel, unattested.2.2.2.2.2.2.2.2.2.2⟩

/-! ## The premises are met -/

/-- The step at a place of a line is the empty step or a step of the line. -/
theorem stepAt_fst (t : Task) (p : Int64) : (stepAt t p).1 = default ∨ (stepAt t p).1 ∈ t.line := by
  unfold stepAt
  split
  · exact Or.inl rfl
  · rw [List.getD_eq_getElem?_getD]
    cases h : t.line[(p - 1).toNatClampNeg]? with
    | none => exact Or.inl rfl
    | some x =>
      obtain ⟨hi, he⟩ := List.getElem?_eq_some_iff.mp h
      exact Or.inr (he ▸ List.getElem_mem hi)

/-- A line with neither a retro nor a merge has the attesting shape. -/
theorem lineShape_of_steps {t : Task} (h : ∀ step ∈ t.line, step.phase ≠ Retro ∧ step.phase ≠ Merging) :
    LineShape t := by
  refine ⟨fun p => ?_, fun p _ _ hm => ?_⟩
  · rcases stepAt_fst t p with h1 | h1
    · rw [h1]; decide
    · exact (h _ h1).1
  · exfalso
    rcases stepAt_fst t (p + 1) with h1 | h1
    · rw [h1] at hm; exact absurd hm (by decide)
    · exact (h _ h1).2 hm

/-- `m`'s line on a plan that attests, its implementation step and its merge, has the attesting shape. -/
theorem lineShape_vsMA : LineShape (vsMA 1 PullRequestMerged) := by
  have hl : (vsMA 1 PullRequestMerged).line = [vsImpl "LEG-7/impl-m", vsMerge] := rfl
  refine ⟨fun p => ?_, fun p h1 h2 _ => ?_⟩
  · rcases stepAt_fst (vsMA 1 PullRequestMerged) p with h | h
    · rw [h]; decide
    · rw [hl] at h
      simp only [List.mem_cons, List.not_mem_nil, or_false] at h
      rcases h with h | h <;> rw [h] <;> decide
  · have hb := stepAt_bounds h1 (by rw [hl]; decide)
    rw [hl] at hb
    simp only [List.length_cons, List.length_nil] at hb
    rcases (by omega : p.toInt = 1 ∨ p.toInt = 2) with hp | hp
    · have e : p = 1 := Int64.toInt_inj.mp (by rw [hp]; decide)
      subst e
      decide
    · have e : p = 2 := Int64.toInt_inj.mp (by rw [hp]; decide)
      subst e
      exact absurd h2 (by decide)

/-- **The premises of `verifyingStill_step` are met together**: `VerifyingStill.atGate`, where `m` runs its
implementation step beside `a`, rejoined, keeps every one of them for `m`'s report, and the step keeps
`VerifyingStill` (`VerifyingStill.gate_control`). -/
theorem premises_witness :
    Inv atGate ∧ EventOK atGate implDone ∧ IdsPositive (step atGate implDone).2 ∧ MergeContract atGate ∧
      atGate.attests = true ∧ AttestingLinesNoRetro atGate ∧ VerifyingStill atGate ∧
      VerifyingStill (step atGate implDone).1 := by
  refine ⟨atGate_inv, atGate_ok, by decide +kernel, by decide +kernel, rfl, fun _ t ht => ?_, by decide +kernel,
    gate_control.2.2.2.2.2.2⟩
  simp only [atGate, vsIssue, List.mem_cons, List.not_mem_nil, or_false] at ht
  rcases ht with rfl | rfl | rfl
  · exact lineShape_of_steps fun step hs => by
      simp only [vsI, List.mem_singleton] at hs
      subst hs
      exact ⟨by decide, by decide⟩
  · exact lineShape_vsMA
  · exact lineShape_of_steps fun step hs => by
      simp only [vsARejoined, List.mem_singleton] at hs
      subst hs
      exact ⟨by decide, by decide⟩

/--
info: 'Workflow.VerifyingStillStep.verifyingStill_step' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms verifyingStill_step
/--
info: 'Workflow.VerifyingStillStep.step_keeps_premises' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms step_keeps_premises
/-- info: 'Workflow.VerifyingStillStep.retro_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retro_breaks
/--
info: 'Workflow.VerifyingStillStep.unattested_breaks' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms unattested_breaks
/--
info: 'Workflow.VerifyingStillStep.premises_witness' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms premises_witness

end Workflow.VerifyingStillStep
