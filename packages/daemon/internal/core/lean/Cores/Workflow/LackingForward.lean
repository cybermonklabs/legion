import Cores.Workflow.DoneOnlyWalk
import Cores.Workflow.LackingRules
import Cores.Workflow.ProgressCloseSettle
import Cores.Workflow.SettleKeeps

/-!
# Forward reads in the settle's last pass

A due forward read is kept among the effects, and a later pass leaves the stepping unchanged when
its remaining forward reads were already asked.
-/

namespace Workflow.LackingOnce

open Workflow SettleAttest RejoinMono Rows LackingRules

set_option linter.unusedSimpArgs false

/-- Asking a forward read leaves that exact read among the effects. -/
theorem readForward_asked (x : Stepping) (t : Task) (head : String) :
    (readForward x t head).effects.any (fun e => e.kind == EffectReadForward &&
      e.forward == { task := t.id, «from» := head, to := t.pullHead }) = true := by
  unfold readForward
  dsimp only
  split
  · assumption
  · simp [emit, List.any_append]


/-- A return may mark a newly emitted start failed, but it keeps the effects that preceded the return. -/
theorem returnMoved_grows (x : Stepping) (id : String) (why : FailedInput)
    (hf : id ∈ x.s.tasks.map (·.id)) : Workflow.Grows x (returnMoved x id why) := by
  obtain ⟨ow, L, m, hL, -⟩ := leftFrom_eq x (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)
    (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default))
  have h : ReturnStep x (returnMoved x id why) (taskIndex x.s.tasks id).1 id := by
    unfold returnMoved
    simp only [hL]
    apply ReturnStep.of_left
    exact returnStep_shape
      (q := { x with s := { x.s with owed := ow, lastEffect := L }, effects := x.effects ++ m })
      hf (returnedInput x.s id) default why rfl rfl rfl
  exact h.2.2.1

/-- Each iteration keeps the effects already emitted and the input tasks' shapes. -/
theorem lackingStep_grows (st p : Stepping) (t : Task) (ht : t ∈ st.s.tasks) (hp : KeepsDone st p) :
    Workflow.Grows p (lackingStep st.s t p) := by
  have hf : t.id ∈ p.s.tasks.map (·.id) := by
    rw [hp.ids]
    exact List.mem_map_of_mem ht
  unfold lackingStep
  split
  · exact returnMoved_grows p t.id _ hf
  · split
    · exact SettleAttest.grows_rejoin p _
    · split
      · rcases readForward_eq p t (forwardWaits st.s t).1 with h | ⟨f, h, -⟩
        · rw [h]; exact Workflow.Grows.refl _
        · rw [h]; exact Workflow.grows_emit _ _
      · exact Workflow.Grows.refl _

theorem lackingStep_keepsDone (st p : Stepping) (t : Task) (hp : KeepsDone st p) :
    KeepsDone st (lackingStep st.s t p) :=
  KeepsDone.lackingStep hp

/-- If the input's actual branch asks a forward read, the first pass has asked it by its end. -/
theorem returnLacking_asked_input (st : Stepping) (hc : Contract st.s) (t : Task) (ht : t ∈ st.s.tasks)
    (hr : returnsLacking st.s t = false) (hq : (rejoinsUnread st.s t && !t.line.isEmpty) = false)
    (hf : (forwardWaits st.s t).2 = true) :
    (returnLacking st).effects.any (fun e => e.kind == EffectReadForward &&
      e.forward == { task := t.id, «from» := (forwardWaits st.s t).1, to := t.pullHead }) = true := by
  rw [returnLacking_eq]
  split
  · rename_i hg
    simp only [Bool.or_eq_true, Bool.not_eq_true'] at hg
    rcases hg with hg | hg <;> simp [forwardWaits, hg] at hf
  · have hinv := forIn_yield_mem st.s.tasks st
      (fun u p => pure (ForInStep.yield (lackingStep st.s u p)))
      (fun done p => KeepsDone st p ∧ (t ∈ done →
        p.effects.any (fun e => e.kind == EffectReadForward &&
          e.forward == { task := t.id, «from» := (forwardWaits st.s t).1, to := t.pullHead }) = true))
      ⟨KeepsDone.refl st hc.1, by simp⟩ (by
        intro done u p hu hp
        obtain ⟨hk, ha⟩ := hp
        have hg := lackingStep_grows st p u hu hk
        refine ⟨lackingStep st.s u p, rfl, KeepsDone.lackingStep hk, ?_⟩
        intro hm
        rcases List.mem_append.mp hm with hm | hm
        · obtain ⟨m, he⟩ := hg
          simp [he, List.any_append, ha hm]
        · have heq : u = t := (List.mem_singleton.mp hm).symm
          subst u
          obtain ⟨j, hj, hjt⟩ := List.getElem_of_mem ht
          have hget : st.s.tasks.getD j default = t := by
            simp [List.getD_eq_getElem?_getD, hj, hjt]
          have hidx : taskIndex p.s.tasks t.id = (j, true) := by
            rw [hk.index t.id, ← hget]
            exact SettleFrame.taskIndex_nodup hc.1 hj
          have hshape := (hk.task j).1
          rw [hget] at hshape
          have hline : (lackingTask p t).line = t.line := by
            unfold lackingTask
            rw [hidx]
            exact (DoneOnly.shape_eq hshape).2.2
          have hstep : lackingStep st.s t p = readForward p t (forwardWaits st.s t).1 := by
            unfold lackingStep
            simp only [hr, Bool.false_and, Bool.false_eq_true, ↓reduceIte, hline, hq, hf]
          rw [hstep]
          exact readForward_asked p t _)
    exact hinv.2 ht

@[simp] theorem rejoined_state (t : Task) : (Rejoined t).state = TaskRunning := rfl

@[simp] theorem rejoined_wait (t : Task) : (Rejoined t).wait = WaitJoin := rfl

/-- A task that is neither passed nor waiting for an attestation cannot need a forward read. -/
theorem forwardWaits_no_state (s : State) (t : Task) (hs : t.state ≠ TaskPassed)
    (hw : t.state = TaskRunning → t.wait ≠ WaitAttestation) : (forwardWaits s t).2 = false := by
  by_cases hrun : t.state = TaskRunning
  · have hwait := hw hrun
    have hne : TaskRunning ≠ TaskPassed := by decide
    simp [forwardWaits, hrun, hs, hwait, waitsAtMergeGate, hne]
  · simp [forwardWaits, hrun, hs]

/-- Forward reads depend on the plan, the tree, and this task's own row, not other tasks' rows. -/
theorem forwardWaits_rows (a b : Stepping) (t : Task) (ha : b.s.attests = a.s.attests)
    (hl : b.s.lingers = a.s.lingers) (hr : RowsOf t.id a b) :
    forwardWaits b.s t = forwardWaits a.s t := by
  unfold forwardWaits
  rw [ha, hl]
  unfold rowAt
  rw [hr t.«at» (stepAt t t.«at»).1.role]

/-- With the attestation and linger flags kept, every forward read still due after the first pass
was already asked by that pass. -/
theorem returnLacking_forward_asked_of_flags (st : Stepping) (hc : Contract st.s)
    (ha : (returnLacking st).s.attests = st.s.attests)
    (hl : (returnLacking st).s.lingers = st.s.lingers) (t : Task)
    (ht : t ∈ (returnLacking st).s.tasks) (hf : (forwardWaits (returnLacking st).s t).2 = true) :
    (returnLacking st).effects.any (fun e => e.kind == EffectReadForward &&
      e.forward == { task := t.id, «from» := (forwardWaits (returnLacking st).s t).1, to := t.pullHead }) = true := by
  obtain ⟨j, hj, hjt⟩ := List.getElem_of_mem ht
  have hget : (returnLacking st).s.tasks.getD j default = t := by
    simp [List.getD_eq_getElem?_getD, hj, hjt]
  obtain ⟨hlen, hall, -⟩ := returnLacking_spec st hc
  have hj' : j < st.s.tasks.length := by rw [← hlen]; exact hj
  obtain ⟨hR, hJ, hU⟩ := hall j hj'
  let X := st.s.tasks.getD j default
  have hret : returnsLacking st.s X = false := by
    cases hr : returnsLacking st.s X
    · rfl
    · obtain ⟨-, -, -, hs, hw⟩ := hR hr
      rw [hget] at hs hw
      have hs' : t.state ≠ TaskPassed := by
        rcases hs with hs | hs <;> rw [hs] <;> decide
      have hw' : t.state = TaskRunning → t.wait ≠ WaitAttestation := by
        intro _
        rcases hw with hw | hw <;> rw [hw] <;> decide
      have hn := forwardWaits_no_state (returnLacking st).s t hs' hw'
      rw [hf] at hn
      contradiction
  have hstay : t = X ∧ (rejoinsUnread st.s X && !X.line.isEmpty) = false ∧
      (rejoinsUnread st.s X = true → (stepAt X (firstAttesting X)).2 = false) := by
    cases hq : rejoinsUnread st.s X
    · exact ⟨hget.symm.trans (hU hret hq), by simp [hq], by simp [hq]⟩
    · cases hok : (stepAt X (firstAttesting X)).2
      · have he : t = X := hget.symm.trans ((hJ hq).2 hok)
        have hempty : X.line = [] := by
          by_cases hn : X.line = []
          · exact hn
          · have hlen : 0 < X.line.length := List.length_pos_iff.mpr hn
            have hv := Progress.Close.firstAttesting_ok X hlen (hc.2.2 X (getD_mem hj'))
            rw [hok] at hv
            contradiction
        exact ⟨he, by simp [hempty], fun _ => rfl⟩
      · have he : t = Rejoined X := hget.symm.trans ((hJ hq).1 hok)
        have hs : t.state ≠ TaskPassed := by
          rw [he, rejoined_state]
          decide
        have hw : t.state = TaskRunning → t.wait ≠ WaitAttestation := by
          intro _
          rw [he, rejoined_wait]
          decide
        have hn := forwardWaits_no_state (returnLacking st).s t hs hw
        rw [hf] at hn
        contradiction
  obtain ⟨he, hguard, hstep⟩ := hstay
  have hrows := ((Progress.Close.returnLacking_tasks st hc).2 j hj').2.2.2 hret hstep
  have hforward : forwardWaits (returnLacking st).s X = forwardWaits st.s X :=
    forwardWaits_rows st (returnLacking st) X ha hl hrows
  rw [he, hforward] at hf ⊢
  exact returnLacking_asked_input st hc X (getD_mem hj') hret hguard hf

/-- A last pass is a no-op where it returns no task, rejoins none into a step, and each forward read
the pass would ask is already among the stepping's effects. -/
theorem returnLacking_noop (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (h : ∀ t ∈ x.s.tasks, returnsLacking x.s t = false ∧
      (rejoinsUnread x.s t = true → (stepAt t (firstAttesting t)).2 = false))
    (hF : ∀ t ∈ x.s.tasks, (rejoinsUnread x.s t && !t.line.isEmpty) = false →
      (forwardWaits x.s t).2 = true → x.effects.any (fun e => e.kind == EffectReadForward &&
        e.forward == { task := t.id, «from» := (forwardWaits x.s t).1, to := t.pullHead }) = true) :
    returnLacking x = x := by
  rw [returnLacking_eq]
  split
  · rfl
  · refine forIn_invariant_mem _ x _ (fun p => p = x) rfl ?_
    intro t ht p hp
    subst hp
    show lackingStep p.s t p = p
    obtain ⟨hr, hq⟩ := h t ht
    obtain ⟨i, hi, hit⟩ := List.getElem_of_mem ht
    have hget : p.s.tasks.getD i default = t := by simp [List.getD_eq_getElem?_getD, hi, hit]
    have hti : taskIndex p.s.tasks t.id = (i, true) := by
      rw [← hget]; exact SettleFrame.taskIndex_nodup hN hi
    have hu : lackingTask p t = t := by
      show p.s.tasks.getD (taskIndex p.s.tasks t.id).1 default = t
      rw [hti]
      exact hget
    unfold lackingStep
    rw [hr, Bool.false_and, if_neg (by decide), hu]
    split
    · rename_i hq'
      simp only [Bool.and_eq_true] at hq'
      rw [hti]
      exact rejoin_noop p i (by rw [hget]; exact hq hq'.1)
    · rename_i hnot
      split
      · rename_i hforward
        unfold readForward
        simp only [hF t ht (Bool.eq_false_iff.mpr hnot) hforward, ↓reduceIte]
      · rfl

end Workflow.LackingOnce
