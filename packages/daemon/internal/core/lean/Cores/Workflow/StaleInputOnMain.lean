import Cores.Workflow.StaleEvidenceRules
import Cores.Workflow.DoneOnly

/-!
# At an open gate, a stale input stands on main (INFRA-6532, #10082)

LEGION decided at 2026-12-18 16:28Z to keep (b) per pass: the gate of a task off main a pass reads never opens while that
pass's rerun takes a tester (`StaleEvidence.gate_shut_on_rerun`). Within one settle the gate can still open on a done
tester a later pass reruns (`Faults/RerunLater.gate_before_later_rerun`), a named limit. This module shows that limit
cannot send work back where every other task is done or stands on main:

- `stale_input_on_main`: where the merge `m`'s gate is open (`GateOpen`) and every other task is done or stands on main,
  every input an attester reads and holds stale evidence for stands on main (`standsOnMain`), or is `m` itself on main:
  a done input off main has a current pass from each attester that reads it (`DoneCovered`). So no such input is
  revocable (`stale_input_not_revocable`): a failure the rerun tester reports for it sends no work back. R7 refuses a
  failure whose named tasks are all on main (`FAILED_INPUTS_ON_MAIN`), and the return skips an input that is not
  revocable (`returnInputs`, `Step.lean:344`). The gate of a task on main opens whatever the other tasks (LEGION
  2026-12-18 15:49Z, `mainGate`), so where `m` is on main and another task is not done, an input with stale evidence
  can be off main and revocable: the other tasks are a hypothesis of both.
- The copy keeps `DoneCovered`: the finish makes done only a task whose attestation is complete
  (`finishAttested_doneCovered`), and a rejoin, so the rerun of the done attesters, makes no task done
  (`rerunDone_doneCovered`). A done the engine writes (a left task the loader reads as done,
  `corerun/workflowcore/line.go:218`; the tasks ended at a leave, `workflow/linger.go:419-469`, or at a next change's end,
  `workflow/next_change.go:603`) need not meet it; guard (a) keeps those issues from the rerun
  (`RerunDone.rerunsDone_guard`).

The engine's standing, not modelled here: while the rerun tester runs, the issue cannot close. The engine derives the
issue's standing from its tasks: `tasksPhaseBesides` (`workflow/line.go:409-440` at 3e5132c7) returns the running task's
phase whenever a task runs, and `derivedStanding` (`workflow/scope.go:1170-1186`) gives verifying or done only where that
phase is admitted or done. So the limit allows a merge before the tester's recheck, never a close.
-/

namespace Workflow

namespace StaleInputOnMain

open SettleAttest SettleFrame DoneOnly StaleEvidence RejoinMono

/-- Every done task off main has, from each attester that reads it, a current pass (no `StaleRow`). -/
def DoneCovered (s : State) : Prop :=
  ∀ X ∈ s.tasks, ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
    ∀ id ∈ attestedInputs s X (Int64.ofNat (k + 1)), isDone (taskOf s.tasks id).1 = true →
      onMain (taskOf s.tasks id).1 = false → ¬ StaleRow s X (Int64.ofNat (k + 1)) id

/-- The task of a found id is an element of the list with that id. -/
theorem taskOf_found_mem {l : List Task} {id : String} (h : (taskOf l id).2 = true) :
    (taskOf l id).1 ∈ l ∧ (taskOf l id).1.id = id := by
  have hok : (taskIndex l id).2 = true := by
    unfold taskOf at h
    revert h
    generalize taskIndex l id = p
    obtain ⟨i, ok⟩ := p
    cases ok
    · intro h; simp at h
    · intro; rfl
  have hb := SettleFrame.taskIndex_bound hok
  have hf := SettleFrame.taskIndex_found hok
  unfold taskOf
  revert hok hb hf
  generalize taskIndex l id = p
  obtain ⟨i, ok⟩ := p
  intro hok hb hf
  cases hok
  exact ⟨SettleStill.getD_mem hb, hf⟩

/-- An attester the attestation of `id` requires is covered. -/
theorem covered_of_taskAttested {s : State} {id : String} (h : taskAttested s id = true) {X : Task}
    (hX : X ∈ s.tasks) {p : Int64} (hin : id ∈ attestedInputs s X p) : attesterCovered s X = true := by
  unfold taskAttested at h
  simp only [growAttested] at h
  split at h
  · cases h
  · rename_i r g heq
    obtain ⟨hany, hr⟩ := attests_of_mem hin
    exact attestedPass_covered heq X hX hany (List.any_eq_true.mpr ⟨id, hr, by simp⟩)

/-- A covered attester holds no stale row at an attesting place of its line. -/
theorem not_stale_of_covered {s : State} {X : Task} (hc : attesterCovered s X = true) {k : Nat}
    (hk : k < X.line.length) (hp : isStepPlace X (Int64.ofNat (k + 1)) = true) {id : String}
    (hin : id ∈ attestedInputs s X (Int64.ofNat (k + 1))) : ¬ StaleRow s X (Int64.ofNat (k + 1)) id := fun hs => by
  have hb := attesterCovered_spec hc k hk hp id hin
  rw [coverBad_of_stale ((staleAt_iff _ _ _ _).mpr hs)] at hb
  exact Bool.noConfusion hb

theorem isDone_stepsPassed {t : Task} (h : isDone t = true) : stepsPassed t = true := by
  unfold isDone at h
  unfold stepsPassed
  simp only [Bool.or_eq_true, beq_iff_eq] at h ⊢
  rcases h with h | h <;> simp [h]

/-- With distinct ids, two tasks of a list with one id are one task. -/
theorem eq_of_id_eq {l : List Task} (hN : (l.map (·.id)).Nodup) {a b : Task} (ha : a ∈ l) (hb : b ∈ l)
    (h : a.id = b.id) : a = b := by
  induction l with
  | nil => simp at ha
  | cons x xs ih =>
    rw [List.map_cons, List.nodup_cons] at hN
    obtain ⟨hx, hxs⟩ := hN
    rcases List.mem_cons.mp ha with rfl | ha' <;> rcases List.mem_cons.mp hb with rfl | hb'
    · rfl
    · exact (hx (by rw [h]; exact List.mem_map.mpr ⟨b, hb', rfl⟩)).elim
    · exact (hx (by rw [← h]; exact List.mem_map.mpr ⟨a, ha', rfl⟩)).elim
    · exact ih hxs ha' hb'

/-- **At an open gate, a stale input stands on main.** Where the merge `m`'s gate is open on `s` with every other task
done or standing on main, and `s` meets `DoneCovered`, each input an attester `X` reads at an attesting place and holds
stale evidence for stands on main, or is `m`, on main. The gate of a task on main opens whatever the other tasks
(LEGION's decision of 2026-12-18 15:49Z, `mainGate`), so the other tasks are a hypothesis here: with them, the two
are the gate as it read before that decision. -/
theorem stale_input_on_main {s : State} (hN : (s.tasks.map (·.id)).Nodup) (hDC : DoneCovered s) {m X : Task}
    (hm : m ∈ s.tasks) (hX : X ∈ s.tasks) (hgate : GateOpen s m)
    (hall : ∀ u ∈ s.tasks, u.id ≠ m.id → inputDone u = true) {k : Nat} (hk : k < X.line.length)
    (hp : isStepPlace X (Int64.ofNat (k + 1)) = true) {id : String}
    (hin : id ∈ attestedInputs s X (Int64.ofNat (k + 1))) (hfound : (taskOf s.tasks id).2 = true)
    (hst : StaleRow s X (Int64.ofNat (k + 1)) id) :
    standsOnMain (taskOf s.tasks id).1 = true ∨ ((taskOf s.tasks id).1 = m ∧ onMain m = true) := by
  have hmem := taskOf_found_mem (l := s.tasks) (id := id) hfound
  by_cases hid : (taskOf s.tasks id).1.id = m.id
  · -- the input is `m`: its gate opens on its work on main, or its attestation is complete, which covers `X`
    have hxm : (taskOf s.tasks id).1 = m := eq_of_id_eq hN hmem.1 hm hid
    have hidm : id = m.id := hmem.2.symm.trans hid
    rcases hgate with ho | ⟨-, hc⟩
    · exact Or.inr ⟨hxm, ho⟩
    · exfalso
      subst hidm
      exact not_stale_of_covered (covered_of_taskAttested hc.2.2.1 hX hin) hk hp hin hst
  · -- another task: done or standing on main
    have hdone := hall _ hmem.1 hid
    unfold inputDone at hdone
    rcases Bool.or_eq_true_iff.mp hdone with hd | hs
    · cases hmn : onMain (taskOf s.tasks id).1
      · exact absurd hst (hDC X hX k hk hp id hin hd hmn)
      · left
        unfold standsOnMain
        rw [isDone_stepsPassed hd, hmn]
        rfl
    · exact Or.inl hs

/-- **Its recheck sends no work back.** The same input is not revocable: its work is on main. -/
theorem stale_input_not_revocable {s : State} (hN : (s.tasks.map (·.id)).Nodup) (hDC : DoneCovered s) {m X : Task}
    (hm : m ∈ s.tasks) (hX : X ∈ s.tasks) (hgate : GateOpen s m)
    (hall : ∀ u ∈ s.tasks, u.id ≠ m.id → inputDone u = true) {k : Nat} (hk : k < X.line.length)
    (hp : isStepPlace X (Int64.ofNat (k + 1)) = true) {id : String}
    (hin : id ∈ attestedInputs s X (Int64.ofNat (k + 1))) (hfound : (taskOf s.tasks id).2 = true)
    (hst : StaleRow s X (Int64.ofNat (k + 1)) id) : revocable (taskOf s.tasks id).1 = false := by
  have hon : onMain (taskOf s.tasks id).1 = true := by
    rcases stale_input_on_main hN hDC hm hX hgate hall hk hp hin hfound hst with h | ⟨h, ho⟩
    · unfold standsOnMain at h
      exact ((Bool.and_eq_true _ _).mp h).2
    · rw [h]; exact ho
  unfold revocable
  rw [hon]
  simp

/-! ## The copy keeps `DoneCovered` -/

theorem staleRow_rej {sa sb : State} (h : Rej sa sb) (X : Task) (p : Int64) (id : String) :
    StaleRow sb X p id ↔ StaleRow sa X p id := by
  obtain ⟨-, hv⟩ := h.tasks.taskOf id
  unfold StaleRow
  rw [h.evidence]
  rcases hv with hv | hv
  · rw [hv]
  · rw [hv]; rfl

theorem attestedInputs_rejoined (s : State) (X : Task) (p : Int64) :
    attestedInputs s (Rejoined X) p = attestedInputs s X p := rfl

theorem rejoined_not_done (t : Task) : isDone (Rejoined t) = false := by
  have h1 : (TaskRunning == TaskVerifying) = false := by decide
  have h2 : (TaskRunning == TaskDone) = false := by decide
  simp [isDone, Rejoined, h1, h2]

/-- A rejoin keeps `DoneCovered`: it keeps the evidence and what the attestation readers read, and makes no task done. -/
theorem doneCovered_rej {sa sb : State} (h : Rej sa sb) (hDC : DoneCovered sa) : DoneCovered sb := by
  intro X hX k hk hp id hin hd hmn hs
  obtain ⟨i, hi, hXi⟩ := List.getElem_of_mem hX
  have hia : i < sa.tasks.length := by rw [h.tasks.1]; exact hi
  obtain ⟨-, hv⟩ := h.tasks.taskOf id
  have hdone : isDone (taskOf sa.tasks id).1 = true := by
    rcases hv with hv | hv
    · rw [← hv]; exact hd
    · rw [hv, rejoined_not_done] at hd; exact absurd hd (by decide)
  have hmn' : onMain (taskOf sa.tasks id).1 = false := by
    rcases hv with hv | hv
    · rw [← hv]; exact hmn
    · rw [hv] at hmn; exact hmn
  rw [attestedInputs_rej h] at hin
  rw [staleRow_rej h] at hs
  rcases h.tasks.2 i with he | he
  · have hX' : X = sa.tasks.getD i default := by rw [← he]; simp [List.getD_eq_getElem?_getD, hi, hXi]
    subst hX'
    exact hDC _ (SettleStill.getD_mem hia) k hk hp id hin hdone hmn' hs
  · have hX' : X = Rejoined (sa.tasks.getD i default) := by rw [← he]; simp [List.getD_eq_getElem?_getD, hi, hXi]
    subst hX'
    exact hDC _ (SettleStill.getD_mem hia) k hk hp id hin hdone hmn' hs

/-- The rerun of the done attesters keeps `DoneCovered`. -/
theorem rerunDone_doneCovered (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (hDC : DoneCovered st.s) :
    DoneCovered (rerunDone st).s :=
  doneCovered_rej (RerunDone.rerunDone_rej st hN) hDC

theorem finished_default (s : State) : finished s default = default := by
  unfold finished
  split
  · rename_i h; exact absurd h.1 (by decide)
  · rfl

theorem taskOf_finished (s : State) (l : List Task) (id : String) :
    (taskOf (l.map (finished s)) id).2 = (taskOf l id).2 ∧
      (taskOf (l.map (finished s)) id).1 = finished s (taskOf l id).1 := by
  unfold taskOf
  rw [taskIndex_ids (ids_of_view (map_view_finished s l)) id]
  generalize taskIndex l id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact ⟨rfl, (finished_default s).symm⟩
  · refine ⟨rfl, ?_⟩
    dsimp only
    rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_map]
    rcases l[i]? with _ | x
    · exact (finished_default s).symm
    · rfl

theorem attestedInputs_finished (s s' : State) (Y : Task) (p : Int64) :
    attestedInputs s (finished s' Y) p = attestedInputs s Y p := by
  unfold finished; split <;> rfl

theorem staleRow_finished (s s' : State) (Y : Task) (p : Int64) (id : String) :
    StaleRow s (finished s' Y) p id ↔ StaleRow s Y p id := by
  unfold finished; split <;> exact Iff.rfl

theorem line_finished (s : State) (Y : Task) : (finished s Y).line = Y.line := by
  unfold finished; split <;> rfl

theorem isStepPlace_finished (s : State) (Y : Task) (p : Int64) : isStepPlace (finished s Y) p = isStepPlace Y p := by
  unfold finished; split <;> rfl

theorem onMain_finished (s : State) (Y : Task) : onMain (finished s Y) = onMain Y := by
  unfold finished; split <;> rfl

theorem taskOf_not_found {l : List Task} {id : String} (h : (taskOf l id).2 = false) : (taskOf l id).1 = default := by
  unfold taskOf at h ⊢
  revert h
  generalize taskIndex l id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · intro; rfl
  · intro h; simp at h

/-- One round of the finish keeps `DoneCovered`. -/
theorem finishPass_doneCovered (x : Stepping) (hDC : DoneCovered x.s) : DoneCovered (finishPass x).s := by
  obtain ⟨ht, -⟩ := SettleAttest.finishPass_tasks x
  have hk3 := keeps3_finishPass x
  unfold Keeps3 at hk3
  have hview : (finishPass x).s.tasks.map view = x.s.tasks.map view := by rw [ht, map_view_finished]
  have hev : (finishPass x).s.evidence = x.s.evidence := by rw [hk3]
  have hat : (finishPass x).s.attests = x.s.attests := by rw [hk3]
  intro X hX k hk hp id hin hd hmn hs
  rw [attestedInputs_view hat hview] at hin
  have hs' : StaleRow x.s X (Int64.ofNat (k + 1)) id := by
    have hv := (view_eq (taskOf_view hview id).2).2.2.2.1
    unfold StaleRow at hs ⊢
    rw [hev, hv] at hs
    exact hs
  rw [ht] at hX
  obtain ⟨Y, hY, rfl⟩ := List.mem_map.mp hX
  rw [line_finished] at hk
  rw [isStepPlace_finished] at hp
  rw [attestedInputs_finished] at hin
  rw [staleRow_finished] at hs'
  obtain ⟨hf2, hf1⟩ := taskOf_finished x.s x.s.tasks id
  rw [ht, hf1] at hd hmn
  rw [onMain_finished] at hmn
  -- the input was done already, or this round made it done, which needs its attestation complete
  unfold finished at hd
  split at hd
  · rename_i hc
    have hfound : (taskOf x.s.tasks id).2 = true := by
      cases hfo : (taskOf x.s.tasks id).2
      · exfalso
        rw [taskOf_not_found hfo] at hc
        exact absurd hc.1 (by decide)
      · rfl
    have hid := (taskOf_found_mem hfound).2
    have hta : taskAttested x.s id = true := by rw [← hid]; exact hc.2.2.2.1
    exact not_stale_of_covered (covered_of_taskAttested hta hY hin) hk hp hin hs'
  · exact hDC Y hY k hk hp id hin hd hmn hs'

/-- The finish keeps `DoneCovered`: each round does. -/
theorem finishAttested_doneCovered (st : Stepping) (hDC : DoneCovered st.s) : DoneCovered (finishAttested st).s :=
  finishRounds_inv (fun x => DoneCovered x.s) (fun x hx => finishPass_doneCovered x hx) _ _ hDC

/-- info: 'Workflow.StaleInputOnMain.stale_input_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_input_on_main
/--
info: 'Workflow.StaleInputOnMain.stale_input_not_revocable' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stale_input_not_revocable
/--
info: 'Workflow.StaleInputOnMain.finishAttested_doneCovered' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms finishAttested_doneCovered
/--
info: 'Workflow.StaleInputOnMain.rerunDone_doneCovered' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rerunDone_doneCovered

end StaleInputOnMain

end Workflow
