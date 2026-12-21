import Cores.Workflow.DoneOnlyWalk
import Cores.Workflow.LackingRules
import Cores.Workflow.ProgressCloseSettle
import Cores.Workflow.SettleKeeps

/-!
# Forward reads in the settle's last pass

A forward read selected by the last pass is kept among the effects. With distinct task ids, no
return and no rejoinable step, another pass changes nothing if the reads it would ask are present.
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
  · split
    · rcases waitVerifying_cases p (taskIndex p.s.tasks t.id).1 with h | ⟨-, h⟩ <;> rw [h]
      · exact Workflow.Grows.refl _
      · exact Workflow.grows_with_tasks _ _
    · exact returnMoved_grows p t.id _ hf
  · split
    · exact SettleAttest.grows_rejoin p _
    · split
      · rcases readForward_eq p t (forwardWaits st.s t).1 with h | ⟨f, h, -⟩
        · rw [h]; exact Workflow.Grows.refl _
        · rw [h]; exact Workflow.grows_emit _ _
      · exact Workflow.Grows.refl _

/-- If the input's actual branch asks a forward read, the first pass has asked it by its end. -/
theorem returnLacking_asked_input (st : Stepping) (hc : Contract st.s) (t : Task) (ht : t ∈ st.s.tasks)
    (hr : (returnsLacking st.s t && lastImplementation t != 0) = false)
    (hq : (rejoinsUnread st.s t && !t.line.isEmpty) = false)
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
          have hlast : lastImplementation (lackingTask p t) = lastImplementation t := by
            unfold lackingTask
            rw [hidx]
            exact DoneOnly.lastImplementation_shape hshape
          have hstep : lackingStep st.s t p = readForward p t (forwardWaits st.s t).1 := by
            unfold lackingStep
            simp only [hlast, hr, Bool.false_eq_true, ↓reduceIte, hline, hq, hf]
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

/-- With a verifying in the snapshot, the last pass writes no run: its two moving branches
hold instead, and its fallback only asks a read. -/
theorem returnLacking_verifying_runs (st : Stepping) (hv : aTaskVerifies st.s.tasks = true) :
    (returnLacking st).s.runs = st.s.runs := by
  rw [returnLacking_eq]
  split
  · rfl
  · have hinv := forIn_invariant_mem st.s.tasks st
      (fun t p => pure (ForInStep.yield (lackingStep st.s t p)))
      (fun p => aTaskVerifies p.s.tasks = true ∧ p.s.runs = st.s.runs)
      ⟨hv, rfl⟩ (by
        intro t ht p hp
        have hhold (i : Nat) :
            aTaskVerifies (waitVerifying p i).s.tasks = true ∧
              (waitVerifying p i).s.runs = st.s.runs := by
          refine ⟨(waitVerifying_aTaskVerifies p i).trans hp.1, ?_⟩
          rcases waitVerifying_cases p i with he | ⟨-, he⟩ <;> rw [he] <;> exact hp.2
        change aTaskVerifies (lackingStep st.s t p).s.tasks = true ∧
          (lackingStep st.s t p).s.runs = st.s.runs
        unfold lackingStep
        split
        · exact hhold _
        · split
          · rcases rejoin_of_verifying p (taskIndex p.s.tasks t.id).1 hp.1 with he | he
            · rw [he]; exact hp
            · rw [he]; exact hhold _
          · split
            · rcases readForward_eq p t (forwardWaits st.s t).1 with he | ⟨f, he, -⟩ <;>
                rw [he] <;> exact hp
            · exact hp)
    exact hinv.2

/-- While a task verifies, every task is unchanged or differs only by its verifying wait. -/
theorem returnLacking_verifying_waited (st : Stepping) (hc : Contract st.s)
    (hv : aTaskVerifies st.s.tasks = true) (j : Nat) :
    (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∨
      (returnLacking st).s.tasks.getD j default = Waited (st.s.tasks.getD j default) := by
  by_cases hj : j < st.s.tasks.length
  · rcases (Progress.Close.returnLacking_tasks_verifying st hc hv j hj).1 with he | he
    · exact Or.inl he
    · rcases verifyingHeld_cases (st.s.tasks.getD j default) with h | h
      · exact Or.inl (he.trans h)
      · exact Or.inr (he.trans h)
  · have hlen := (Progress.Close.returnLacking_tasks st hc).1
    have hne : ¬ j < (returnLacking st).s.tasks.length := by rw [hlen]; exact hj
    left
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj),
      List.getElem?_eq_none (Nat.le_of_not_gt hne)]

/-- A verifying hold changes no input read by the return and rejoin guards. -/
theorem returnLacking_verifying_guards (st : Stepping) (hc : Contract st.s)
    (hv : aTaskVerifies st.s.tasks = true) (ha : (returnLacking st).s.attests = st.s.attests)
    (hl : (returnLacking st).s.lingers = st.s.lingers) (t : Task) :
    returnsLacking (returnLacking st).s t = returnsLacking st.s t ∧
      rejoinsUnread (returnLacking st).s t = rejoinsUnread st.s t := by
  have hKD := KeepsDone.returnLacking (KeepsDone.refl st hc.1)
  have hview : Progress.Close.ViewsAgree st.s.tasks (returnLacking st).s.tasks := by
    refine ⟨(Progress.Close.returnLacking_tasks st hc).1, fun j => ?_⟩
    rcases returnLacking_verifying_waited st hc hv j with he | he
    · rw [he]; exact Progress.Close.SameView.refl _
    · rw [he]; exact Progress.Close.SameView.wait _ _
  have hfound (id : String) :
      Progress.Close.FoundAlike (taskOf st.s.tasks id) (taskOf (returnLacking st).s.tasks id) := by
    unfold taskOf
    rw [hKD.index id]
    generalize taskIndex st.s.tasks id = p
    obtain ⟨j, found⟩ := p
    cases found
    · exact Progress.Close.FoundAlike.of_eq rfl
    · rcases returnLacking_verifying_waited st hc hv j with he | he
      · apply Progress.Close.FoundAlike.of_eq
        simp only [he]
      · refine ⟨rfl, WaitVerifying, ?_⟩
        exact he
  have hdone : inputsDone (returnLacking st).s.tasks t = inputsDone st.s.tasks t :=
    (Progress.Close.inputsDone_congr (fun id _ => hfound id)).symm
  have hjoin : joinInputs (returnLacking st).s.tasks t = joinInputs st.s.tasks t :=
    (Progress.Close.joinInputs_congr (Progress.Close.implementationInputs_agree hview t).symm
      (fun id _ => hfound id)).symm
  have hneeded := Progress.Close.neededAttestationHeads_agree hview hKD.2.2.1 t
  have hread : readInputs (returnLacking st).s t = readInputs st.s t :=
    Progress.Close.readInputs_congr hjoin hneeded
  have hstands : readStands (returnLacking st).s t = readStands st.s t :=
    Progress.Close.readStands_congr hread
  have hcurrent : joinedCurrent (returnLacking st).s.tasks t = joinedCurrent st.s.tasks t :=
    Progress.Close.joinedCurrent_congr hjoin
  have hcontains := Progress.Close.containsAttestationHeads_agree hview hKD.2.2.1 t
  have hruns := returnLacking_verifying_runs st hv
  simp only [returnsLacking, rejoinsUnread, readLacksInput, unreadable, passMoved,
    ha, hl, hdone, hread, hstands, hcurrent, hcontains, hruns, true_and]

/-- A forward read due in the output's fallback was already asked by the first pass. -/
theorem returnLacking_forward_asked_of_flags (st : Stepping) (hc : Contract st.s)
    (ha : (returnLacking st).s.attests = st.s.attests)
    (hl : (returnLacking st).s.lingers = st.s.lingers) (t : Task)
    (ht : t ∈ (returnLacking st).s.tasks)
    (hr : (returnsLacking (returnLacking st).s t && lastImplementation t != 0) = false)
    (hq : (rejoinsUnread (returnLacking st).s t && !t.line.isEmpty) = false)
    (hf : (forwardWaits (returnLacking st).s t).2 = true) :
    (returnLacking st).effects.any (fun e => e.kind == EffectReadForward &&
      e.forward == { task := t.id, «from» := (forwardWaits (returnLacking st).s t).1, to := t.pullHead }) = true := by
  obtain ⟨j, hj, hjt⟩ := List.getElem_of_mem ht
  have hget : (returnLacking st).s.tasks.getD j default = t := by
    simp [List.getD_eq_getElem?_getD, hj, hjt]
  obtain ⟨hlen, hall, -⟩ := returnLacking_spec st hc
  have hj' : j < st.s.tasks.length := by rw [← hlen]; exact hj
  let X := st.s.tasks.getD j default
  by_cases hv : aTaskVerifies st.s.tasks = true
  · rcases returnLacking_verifying_waited st hc hv j with he | he
    · have htX : t = X := hget.symm.trans he
      rw [htX] at hr hq hf ⊢
      obtain ⟨L, -, hrows, -, -, -⟩ := returnLacking_verifying_full st hc.1 hv
      have hforward : forwardWaits (returnLacking st).s X = forwardWaits st.s X :=
        forwardWaits_rows st (returnLacking st) X ha hl (RowsOf.of_eq hrows)
      rw [(returnLacking_verifying_guards st hc hv ha hl X).1] at hr
      rw [(returnLacking_verifying_guards st hc hv ha hl X).2] at hq
      rw [hforward] at hf ⊢
      exact returnLacking_asked_input st hc X (getD_mem hj') hr hq hf
    · have htX : t = Waited X := hget.symm.trans he
      rw [htX] at hr hq hf ⊢
      have hpass : X.state = TaskPassed := by
        by_cases hn : X.state = TaskPassed
        · exact hn
        · have hn' : (Waited X).state ≠ TaskPassed := by simpa [Waited] using hn
          have hw : (Waited X).state = TaskRunning → (Waited X).wait ≠ WaitAttestation := by
            intro _
            change WaitVerifying ≠ WaitAttestation
            decide
          have hno := forwardWaits_no_state (returnLacking st).s (Waited X) hn' hw
          rw [hf] at hno
          contradiction
      have hlack : readLacksInput st.s (Waited X) = readLacksInput st.s X := by rfl
      have hunread : unreadable st.s (Waited X) = unreadable st.s X := by rfl
      have hstate : (Waited X).state = X.state := rfl
      have hmain : onMain (Waited X) = onMain X := rfl
      have himpl : implements (Waited X) = implements X := rfl
      have hstands : readStands st.s (Waited X) = readStands st.s X := rfl
      have hfrom : movedFrom (Waited X) X.joinedHead = movedFrom X X.joinedHead := rfl
      have hmoved : passMoved st.s (Waited X) = passMoved st.s X := by
        change ((X.state == TaskPassed || waitsAtMergeGate (Waited X)) &&
          readStands st.s (Waited X) && movedFrom (Waited X) X.joinedHead) =
          ((X.state == TaskPassed || waitsAtMergeGate X) &&
            readStands st.s X && movedFrom X X.joinedHead)
        simp only [hpass, beq_self_eq_true, Bool.true_or, hstands, hfrom]
      have hreturn : returnsLacking st.s (Waited X) = returnsLacking st.s X := by
        simp only [returnsLacking, hmain, hstate, hpass, beq_self_eq_true, Bool.true_or,
          hlack, himpl, hunread, hmoved]
      have hrejoin : rejoinsUnread st.s (Waited X) = rejoinsUnread st.s X := by
        simp only [rejoinsUnread, hmain, hstate, hpass, beq_self_eq_true, Bool.true_or,
          himpl, hunread, hmoved]
      have hforward : forwardWaits (returnLacking st).s (Waited X) = forwardWaits st.s X := by
        simp [forwardWaits, Waited, ha, hl, hpass, onMain, onMainByOwnPullRequest, forwardDue]
      rw [(returnLacking_verifying_guards st hc hv ha hl (Waited X)).1, hreturn] at hr
      rw [(returnLacking_verifying_guards st hc hv ha hl (Waited X)).2, hrejoin] at hq
      rw [hforward] at hf ⊢
      exact returnLacking_asked_input st hc X (getD_mem hj') hr hq hf
  have hv' : aTaskVerifies st.s.tasks = false := Bool.eq_false_iff.mpr hv
  obtain ⟨hR, hJ, hU⟩ := hall j hj'
  have hret : returnsLacking st.s X = false := by
    cases hr0 : returnsLacking st.s X
    · rfl
    · obtain ⟨-, -, -, hs, hw⟩ := hR hr0 hv'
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
    cases hq0 : rejoinsUnread st.s X
    · exact ⟨hget.symm.trans (hU hret hq0), by simp [hq0], by simp [hq0]⟩
    · cases hok : (stepAt X (firstAttesting X)).2
      · have he : t = X := hget.symm.trans ((hJ hq0 hv').2 hok)
        have hempty : X.line = [] := by
          by_cases hn : X.line = []
          · exact hn
          · have hlen : 0 < X.line.length := List.length_pos_iff.mpr hn
            have hv0 := Progress.Close.firstAttesting_ok X hlen (hc.2.2 X (getD_mem hj'))
            rw [hok] at hv0
            contradiction
        exact ⟨he, by simp [hempty], fun _ => rfl⟩
      · have he : t = Rejoined X := hget.symm.trans ((hJ hq0 hv').1 hok)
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
  exact returnLacking_asked_input st hc X (getD_mem hj') (by simp [hret]) hguard hf

/-- A last pass is a no-op if its returns and rejoins are already held, or cannot move, and each
forward read selected by the fallback is already among the effects. -/
theorem returnLacking_noop (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (h : ∀ t ∈ x.s.tasks,
      (returnsLacking x.s t = true → lastImplementation t ≠ 0 →
        aTaskVerifies x.s.tasks = true ∧ (holdable t = false ∨ t.wait = WaitVerifying)) ∧
      (rejoinsUnread x.s t = true → (stepAt t (firstAttesting t)).2 = false ∨
        aTaskVerifies x.s.tasks = true ∧ (holdable t = false ∨ t.wait = WaitVerifying)))
    (hF : ∀ t ∈ x.s.tasks, (returnsLacking x.s t && lastImplementation t != 0) = false →
      (rejoinsUnread x.s t && !t.line.isEmpty) = false →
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
    obtain ⟨hret, hrej⟩ := h t ht
    obtain ⟨i, hi, hit⟩ := List.getElem_of_mem ht
    have hget : p.s.tasks.getD i default = t := by simp [List.getD_eq_getElem?_getD, hi, hit]
    have hti : taskIndex p.s.tasks t.id = (i, true) := by
      rw [← hget]; exact SettleFrame.taskIndex_nodup hN hi
    have hu : lackingTask p t = t := by
      show p.s.tasks.getD (taskIndex p.s.tasks t.id).1 default = t
      rw [hti]
      exact hget
    unfold lackingStep
    simp only [hu]
    split
    · rename_i hr
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hr
      obtain ⟨hv, hh⟩ := hret hr.1 hr.2
      rw [if_pos hv, hti]
      apply waitVerifying_of_not_holdable
      simpa only [hget] using hh
    · rename_i hr
      split
      · rename_i hq
        simp only [Bool.and_eq_true] at hq
        rw [hti]
        rcases hrej hq.1 with hok | ⟨hv, hh⟩
        · exact rejoin_noop p i (by rw [hget]; exact hok)
        · rcases rejoin_of_verifying p i hv with he | he
          · exact he
          · rw [he]
            apply waitVerifying_of_not_holdable
            simpa only [hget] using hh
      · rename_i hq
        split
        · rename_i hf
          unfold readForward
          simp only [hF t ht (Bool.eq_false_iff.mpr hr) (Bool.eq_false_iff.mpr hq) hf, ↓reduceIte]
        · rfl

end Workflow.LackingOnce
