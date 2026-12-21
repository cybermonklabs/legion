import Cores.Workflow.LackingRules

namespace Workflow.GateRepair

open SettleAttest

private theorem repairOne_length_ne (x : Stepping) (i : Nat) (hi : i < x.s.tasks.length) :
    (rejoinFinishedAt x i).s.tasks.length = x.s.tasks.length ∧
      ∀ j, j ≠ i → (rejoinFinishedAt x i).s.tasks.getD j default = x.s.tasks.getD j default := by
  unfold rejoinFinishedAt
  split
  · rename_i eligible
    simp only [finishedRejoinAllowed, Bool.and_eq_true, Bool.not_eq_true'] at eligible
    exact ⟨(LackingRules.rejoinAttester_spec x i hi eligible.1.2).1,
      (LackingRules.rejoinAttester_spec x i hi eligible.1.2).2.1⟩
  · exact ⟨rfl, fun _ _ => rfl⟩

private theorem fold_not_selected (indices : List Nat) (x : Stepping) (j : Nat)
    (bounds : ∀ i ∈ indices, i < x.s.tasks.length)
    (skip : j ∉ indices ∨ finishedRejoinAllowed (x.s.tasks.getD j default) = false) :
    ((indices.foldl rejoinFinishedAt x).s.tasks.getD j default) = x.s.tasks.getD j default := by
  induction indices generalizing x with
  | nil => rfl
  | cons i rest ih =>
    have li := repairOne_length_ne x i (bounds i (List.mem_cons_self ..))
    have boundRest : ∀ k ∈ rest, k < (rejoinFinishedAt x i).s.tasks.length := by
      intro k hk
      rw [li.1]
      exact bounds k (List.mem_cons_of_mem _ hk)
    by_cases same : j = i
    · subst i
      have notAllowed := skip.resolve_left (fun absent => absent (List.mem_cons_self ..))
      have unchanged : rejoinFinishedAt x j = x := by
        simp only [rejoinFinishedAt, notAllowed, Bool.false_eq_true, ↓reduceIte]
      simpa only [List.foldl_cons, unchanged] using
        ih x (fun k hk => bounds k (List.mem_cons_of_mem _ hk)) (Or.inr notAllowed)
    · have retained := li.2 j same
      have skipRest : j ∉ rest ∨ finishedRejoinAllowed ((rejoinFinishedAt x i).s.tasks.getD j default) = false := by
        rw [retained]
        exact skip.imp (fun absent h => absent (List.mem_cons_of_mem _ h)) id
      exact (ih (rejoinFinishedAt x i) boundRest skipRest).trans retained

private theorem fold_rejoins (indices : List Nat) (x : Stepping) (j : Nat)
    (bounds : ∀ i ∈ indices, i < x.s.tasks.length) (selected : j ∈ indices)
    (eligible : finishedRejoinAllowed (x.s.tasks.getD j default) = true)
    (place : (stepAt (x.s.tasks.getD j default) (firstAttesting (x.s.tasks.getD j default))).2 = true) :
    (indices.foldl rejoinFinishedAt x).s.tasks.getD j default = Rejoined (x.s.tasks.getD j default) := by
  induction indices generalizing x with
  | nil => exact False.elim (List.not_mem_nil selected)
  | cons i rest ih =>
    have li := repairOne_length_ne x i (bounds i (List.mem_cons_self ..))
    have boundRest : ∀ k ∈ rest, k < (rejoinFinishedAt x i).s.tasks.length := by
      intro k hk
      rw [li.1]
      exact bounds k (List.mem_cons_of_mem _ hk)
    by_cases same : i = j
    · subst i
      have impl : implements (x.s.tasks.getD j default) = false := by
        simp only [finishedRejoinAllowed, Bool.and_eq_true, Bool.not_eq_true'] at eligible
        exact eligible.1.2
      have rejoined : (rejoinFinishedAt x j).s.tasks.getD j default = Rejoined (x.s.tasks.getD j default) := by
        simp only [rejoinFinishedAt, eligible, ↓reduceIte]
        exact (LackingRules.rejoinAttester_spec x j (bounds j (List.mem_cons_self ..)) impl).2.2.1.1 place
      have inactive : finishedRejoinAllowed ((rejoinFinishedAt x j).s.tasks.getD j default) = false := by
        rw [rejoined]
        simp [finishedRejoinAllowed, Rejoined, isDone, TaskRunning, TaskDone, TaskVerifying]
      exact (fold_not_selected rest (rejoinFinishedAt x j) j boundRest (Or.inr inactive)).trans rejoined
    · have inRest : j ∈ rest := (List.mem_cons.mp selected).resolve_left (Ne.symm same)
      have retained := li.2 j (Ne.symm same)
      rw [List.foldl_cons]
      exact (ih _ boundRest inRest (by rwa [retained]) (by rwa [retained])).trans (congrArg Rejoined retained)

private theorem staleRejoinIndices_bound {s : State} {i : Nat} (hi : i ∈ staleRejoinIndices s) :
    i < s.tasks.length := by
  obtain ⟨m, hm, he⟩ := List.mem_filterMap.mp hi
  cases m with
  | oweOnMain => simp at he
  | rejoin j =>
    simp only [Option.some.injEq] at he
    subst j
    unfold staleAttesterMoves at hm
    split at hm
    · exact False.elim (List.not_mem_nil hm)
    · obtain ⟨k, hk, hmove⟩ := List.mem_flatMap.mp hm
      have hki : k = i := by
        unfold staleAttesterMovesAt at hmove
        dsimp only at hmove
        split at hmove
        · exact False.elim (List.not_mem_nil hmove)
        · split at hmove
          · obtain ⟨p, _, hmaps⟩ := List.mem_filterMap.mp hmove
            split at hmaps <;> simp at hmaps
          · split at hmove
            · exact (StaleAttesterMove.rejoin.inj (List.mem_singleton.mp hmove)).symm
            · exact False.elim (List.not_mem_nil hmove)
      exact hki ▸ List.mem_range.mp hk

/-- A selected off-main task with an attesting step gets back to its new join. The
pass cannot overwrite that join: the task is now running rather than finished. -/
theorem selected_rejoins {st : Stepping} {i : Nat} (hi : i ∈ staleRejoinIndices st.s)
    (eligible : finishedRejoinAllowed (st.s.tasks.getD i default) = true)
    (step : (stepAt (st.s.tasks.getD i default) (firstAttesting (st.s.tasks.getD i default))).2 = true) :
    (rejoinStaleFinishedAttesters st).s.tasks.getD i default = Rejoined (st.s.tasks.getD i default) :=
  fold_rejoins _ _ _ (fun _ hj => staleRejoinIndices_bound hj) hi eligible step

/-- The repair chooses a real index of the settle state, and emits one ordinary join
request for it regardless of how many waiting gates saw its stale report. -/
theorem rejoin_selected {s : State} {i j : Nat} (hi : i < s.tasks.length)
    (hj : j < (s.tasks.getD i default).line.length) (ha : s.attests = true) (hl : s.lingers = false)
    (hv : s.tasks.any (·.state == TaskVerifying) = false)
    (eligible : finishedRejoinAllowed (s.tasks.getD i default) = true)
    (stale : staleGateOrdinal s (s.tasks.getD i default) j = true) : i ∈ staleRejoinIndices s := by
  simp only [finishedRejoinAllowed, Bool.and_eq_true, Bool.not_eq_true'] at eligible
  unfold staleRejoinIndices staleAttesterMoves
  simp only [ha, hl, hv, Bool.not_true, Bool.false_or, Bool.false_eq_true, ↓reduceIte]
  apply List.mem_filterMap.mpr
  refine ⟨.rejoin i, List.mem_flatMap.mpr ⟨i, List.mem_range.mpr hi, ?_⟩, rfl⟩
  rw [staleAttesterMovesAt_rejoins (beq_iff_eq.mp eligible.1.1) eligible.1.2 eligible.2 hj stale]
  exact List.mem_cons_self ..

end Workflow.GateRepair
