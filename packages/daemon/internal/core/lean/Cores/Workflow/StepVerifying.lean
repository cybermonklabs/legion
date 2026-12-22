import Cores.Workflow.Step

/-!
# The verifying wait and its release, read

What the copy's hold of a task for a verifying (`waitVerifying`) and its release (`releaseVerifying`, `releasedTask`)
write: the hold clears that task's reservation and writes its wait; the release gives back its old wait once nothing
verifies. Both keep every task's id and state.
These lemmas stand here so that `Step.lean` holds the copy's definitions alone; `ProofsBase` imports this module.
-/

namespace Workflow

theorem skipWaitVerifying_eq_true (t : Task) :
    skipWaitVerifying t = true ↔ holdable t = false ∨ t.wait = WaitVerifying := by
  simp only [skipWaitVerifying, Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq]

private theorem waitVerifying_write (st : Stepping) (ti : Nat)
    (hc : ¬ skipWaitVerifying (st.s.tasks.getD ti default) = true) :
    waitVerifying st ti =
      { st with
        s.runningAgents := (forgetRunningAgent st (st.s.tasks.getD ti default).id).s.runningAgents,
        s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := WaitVerifying } } := by
  unfold waitVerifying
  rw [if_neg hc]
  let t := st.s.tasks.getD ti default
  have hf : ∃ agents, forgetRunningAgent st t.id = { st with s.runningAgents := agents } := by
    unfold forgetRunningAgent
    split
    · exact ⟨_, rfl⟩
    split <;> exact ⟨_, rfl⟩
  obtain ⟨_, he⟩ := hf
  change { forgetRunningAgent st t.id with
    s.tasks := putTask (forgetRunningAgent st t.id).s.tasks ti { t with wait := WaitVerifying } } =
    { st with
      s.runningAgents := (forgetRunningAgent st t.id).s.runningAgents,
      s.tasks := putTask st.s.tasks ti { t with wait := WaitVerifying } }
  rw [he]

/-- The hold either leaves the stepping unchanged or clears the holdable task's reservation and sets its wait. -/
theorem waitVerifying_cases (st : Stepping) (ti : Nat) :
    waitVerifying st ti = st ∨ holdable (st.s.tasks.getD ti default) = true ∧
      waitVerifying st ti =
        { st with
          s.runningAgents := (forgetRunningAgent st (st.s.tasks.getD ti default).id).s.runningAgents,
          s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := WaitVerifying } } := by
  by_cases hc : skipWaitVerifying (st.s.tasks.getD ti default) = true
  · left
    unfold waitVerifying
    rw [if_pos hc]
  · right
    refine ⟨?_, ?_⟩
    · cases h : holdable (st.s.tasks.getD ti default)
      · exact absurd ((skipWaitVerifying_eq_true _).2 (Or.inl h)) hc
      · rfl
    exact waitVerifying_write st ti hc

/-- The wait for a verifying leaves each task as it was but the holdable task at `ti`, which waits for the verifying. -/
theorem waitVerifying_getD (st : Stepping) (ti j : Nat) :
    (waitVerifying st ti).s.tasks.getD j default = st.s.tasks.getD j default ∨
      j = ti ∧ j < st.s.tasks.length ∧ holdable (st.s.tasks.getD j default) = true ∧
        (waitVerifying st ti).s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying } := by
  rcases waitVerifying_cases st ti with h | ⟨hp, h⟩
  · rw [h]
    exact Or.inl rfl
  · rw [h]
    by_cases hj : j = ti
    · rw [hj]
      by_cases hl : ti < st.s.tasks.length
      · exact Or.inr ⟨rfl, hl, hp, by simp [putTask, List.getD_eq_getElem?_getD, hl]⟩
      · left
        show (putTask st.s.tasks ti _).getD ti default = _
        rw [putTask, List.set_eq_of_length_le (Nat.le_of_not_lt hl)]
    · left
      show (putTask st.s.tasks ti _).getD j default = _
      simp [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]

/-- A list whose tasks at each index keep their id and state keeps the ids and the states. -/
theorem map_id_state_of_getD {a b : List Task} (hlen : b.length = a.length)
    (h : ∀ k, k < a.length → (b.getD k default).id = (a.getD k default).id ∧
      (b.getD k default).state = (a.getD k default).state) :
    b.map (·.id) = a.map (·.id) ∧ b.map (·.state) = a.map (·.state) := by
  refine ⟨?_, ?_⟩
  · apply List.ext_getElem (by simp [hlen])
    intro k h1 h2
    have hk : k < a.length := by simpa using h2
    have hk' : k < b.length := by rw [hlen]; exact hk
    have := (h k hk).1
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, List.getElem?_eq_getElem hk',
      Option.getD_some] at this
    simpa using this
  · apply List.ext_getElem (by simp [hlen])
    intro k h1 h2
    have hk : k < a.length := by simpa using h2
    have hk' : k < b.length := by rw [hlen]; exact hk
    have := (h k hk).2
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, List.getElem?_eq_getElem hk',
      Option.getD_some] at this
    simpa using this

/-- The wait for a verifying keeps the length of the list, and each task's id and state. -/
theorem waitVerifying_tasks (st : Stepping) (ti : Nat) :
    (waitVerifying st ti).s.tasks.length = st.s.tasks.length ∧
      (waitVerifying st ti).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      (waitVerifying st ti).s.tasks.map (·.state) = st.s.tasks.map (·.state) := by
  have hlen : (waitVerifying st ti).s.tasks.length = st.s.tasks.length := by
    rcases waitVerifying_cases st ti with h | ⟨-, h⟩ <;> rw [h]
    simp [putTask]
  refine ⟨hlen, map_id_state_of_getD hlen fun k _ => ?_⟩
  rcases waitVerifying_getD st ti k with h | ⟨-, -, -, h⟩ <;> rw [h] <;> exact ⟨rfl, rfl⟩

/-- `aTaskVerifies` reads the tasks' states alone. -/
theorem aTaskVerifies_states (l : List Task) : aTaskVerifies l = (l.map (·.state)).any (· == TaskVerifying) := by
  simp [aTaskVerifies, List.any_map, Function.comp_def]

/-- A task verifies after the wait for a verifying exactly where one did before it. -/
theorem waitVerifying_aTaskVerifies (st : Stepping) (ti : Nat) :
    aTaskVerifies (waitVerifying st ti).s.tasks = aTaskVerifies st.s.tasks := by
  rw [aTaskVerifies_states, aTaskVerifies_states, (waitVerifying_tasks st ti).2.2]

/-- Where `st`'s task at `ti` is not holdable, or already waits for a verifying, the wait for a verifying is `st`. -/
theorem waitVerifying_of_not_holdable (st : Stepping) (ti : Nat)
    (h : holdable (st.s.tasks.getD ti default) = false ∨ (st.s.tasks.getD ti default).wait = WaitVerifying) :
    waitVerifying st ti = st := by
  have hc : skipWaitVerifying (st.s.tasks.getD ti default) = true := (skipWaitVerifying_eq_true _).2 h
  unfold waitVerifying
  rw [if_pos hc]

/-- A task as the wait for a verifying leaves it: waiting for the verifying where it is holdable, else as it was. -/
def verifyingHeld (T : Task) : Task := if holdable T = true then { T with wait := WaitVerifying } else T

/-- The task the wait for a verifying writes is the task it held (`verifyingHeld`). -/
theorem waitVerifying_getD_self (st : Stepping) (ti : Nat) (hl : ti < st.s.tasks.length) :
    (waitVerifying st ti).s.tasks.getD ti default = verifyingHeld (st.s.tasks.getD ti default) := by
  unfold verifyingHeld
  by_cases hp : holdable (st.s.tasks.getD ti default) = true
  · rw [if_pos hp]
    by_cases hw : (st.s.tasks.getD ti default).wait = WaitVerifying
    · rw [waitVerifying_of_not_holdable st ti (Or.inr hw)]
      generalize st.s.tasks.getD ti default = T at hw ⊢
      cases T
      dsimp only at hw
      subst hw
      rfl
    · have hc : ¬ skipWaitVerifying (st.s.tasks.getD ti default) = true := by
        intro hs
        rcases (skipWaitVerifying_eq_true _).1 hs with hn | hn
        · exact Bool.false_ne_true (hn.symm.trans hp)
        · exact hw hn
      rw [waitVerifying_write st ti hc]
      show (putTask st.s.tasks ti _).getD ti default = _
      simp [putTask, List.getD_eq_getElem?_getD, hl]
  · rw [if_neg hp, waitVerifying_of_not_holdable st ti (Or.inl (Bool.eq_false_iff.mpr hp))]

/-- A task's id, state and place: what a hold for a verifying keeps of every task, since it writes a wait alone. -/
def idStatePlace (u : Task) := (u.id, u.state, u.«at»)

/-- Writing one task's wait keeps every task's id, state and place. -/
theorem map_idStatePlace_set_wait (l : List Task) (i : Nat) (w : String) :
    (l.set i { l.getD i default with wait := w }).map idStatePlace = l.map idStatePlace := by
  apply List.ext_getElem (by simp)
  intro k _ h2
  simp only [List.getElem_map, List.getElem_set]
  split
  · rename_i hik
    subst hik
    have hk : i < l.length := by simpa using h2
    simp [idStatePlace, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk]
  · rfl

/-- The wait for a verifying keeps every task's id, state and place, and every field but the tasks. -/
theorem waitVerifying_frame (st : Stepping) (ti : Nat) :
    (waitVerifying st ti).s.tasks.map idStatePlace = st.s.tasks.map idStatePlace ∧
      (waitVerifying st ti).s.applied = st.s.applied ∧ (waitVerifying st ti).s.movedAt = st.s.movedAt ∧
      (waitVerifying st ti).effects = st.effects := by
  rcases waitVerifying_cases st ti with e | ⟨-, e⟩ <;> rw [e]
  · exact ⟨rfl, rfl, rfl, rfl⟩
  · exact ⟨map_idStatePlace_set_wait st.s.tasks ti WaitVerifying, rfl, rfl, rfl⟩

/-- The release after the tasks before `k`. -/
def releasedSoFar (C : Stepping) (k : Nat) : Stepping :=
  { C with s.tasks := (C.s.tasks.take k).map releasedTask ++ C.s.tasks.drop k }

/-- A loop over `[0:n]` that yields at each step keeps `P`, counted by the steps taken (`SettleKeeps`'s joins of the
carried joins and the release here both read it). -/
theorem forIn_range_induct {β : Type} (n : Nat) (init : β) (f : Nat → β → Id (ForInStep β))
    (P : Nat → β → Prop) (h0 : P 0 init)
    (hs : ∀ k b, k < n → P k b → ∃ b', f k b = ForInStep.yield b' ∧ P (k + 1) b') :
    P n (forIn (List.range' 0 n) init f) := by
  suffices ∀ m k b, k + m = n → P k b → P n (forIn (List.range' k m) b f) from this n 0 init (by omega) h0
  intro m
  induction m with
  | zero => intro k b hk h; simp only [Nat.add_zero] at hk; subst hk; exact h
  | succ m ih =>
    intro k b hk h
    obtain ⟨b', hf, hP⟩ := hs k b (by omega) h
    rw [List.range'_succ, List.forIn_cons, hf]
    exact ih (k + 1) b' (by omega) hP

theorem releasedSoFar_getD (C : Stepping) (k : Nat) (hk : k < C.s.tasks.length) :
    (releasedSoFar C k).s.tasks.getD k default = C.s.tasks[k] := by
  have hlen : ((C.s.tasks.take k).map releasedTask).length = k := by simp [Nat.min_eq_left (Nat.le_of_lt hk)]
  simp only [releasedSoFar, List.getD_eq_getElem?_getD]
  rw [List.getElem?_append_right (by omega), hlen, Nat.sub_self, List.drop_eq_getElem_cons hk]
  rfl

theorem releasedSoFar_step (C : Stepping) (k : Nat) (hk : k < C.s.tasks.length) :
    (if (C.s.tasks[k].wait != WaitVerifying) = true then releasedSoFar C k
     else { releasedSoFar C k with s.tasks := putTask (releasedSoFar C k).s.tasks k ({ C.s.tasks[k] with
       wait := if (C.s.tasks[k].state == TaskPassed) = true then "" else WaitAttestation }) }) =
      releasedSoFar C (k + 1) := by
  have hlen : ((C.s.tasks.take k).map releasedTask).length = k := by simp [Nat.min_eq_left (Nat.le_of_lt hk)]
  have hT : (C.s.tasks.take (k + 1)).map releasedTask ++ C.s.tasks.drop (k + 1) =
      (C.s.tasks.take k).map releasedTask ++ releasedTask C.s.tasks[k] :: C.s.tasks.drop (k + 1) := by
    simp only [List.take_add_one, List.getElem?_eq_getElem hk, Option.toList_some, List.map_append, List.map_cons,
      List.map_nil, List.append_assoc, List.singleton_append]
  by_cases hw : (C.s.tasks[k].wait != WaitVerifying) = true
  · have hr : releasedTask C.s.tasks[k] = C.s.tasks[k] := by simp only [releasedTask, hw, ↓reduceIte]
    simp only [hw, ↓reduceIte]
    simp only [releasedSoFar]
    rw [hT, hr, ← List.drop_eq_getElem_cons hk]
  · have hr : releasedTask C.s.tasks[k] =
        { C.s.tasks[k] with wait := if (C.s.tasks[k].state == TaskPassed) = true then "" else WaitAttestation } := by
      simp only [releasedTask, hw, Bool.false_eq_true, ↓reduceIte]
    simp only [hw, Bool.false_eq_true, ↓reduceIte]
    simp only [releasedSoFar, putTask]
    rw [hT, hr, List.set_append_right _ _ (by omega), hlen, Nat.sub_self, List.drop_eq_getElem_cons hk]
    rfl

/-- The release in closed form: where a task verifies, nothing; else each task as `releasedTask` leaves it. -/
theorem releaseVerifying_eq (C : Stepping) :
    releaseVerifying C = if aTaskVerifies C.s.tasks = true then C
      else { C with s.tasks := C.s.tasks.map releasedTask } := by
  cases h : aTaskVerifies C.s.tasks
  · simp only [Bool.false_eq_true, ↓reduceIte]
    unfold releaseVerifying
    simp only [h, Bool.false_eq_true, ↓reduceIte, Std.Legacy.Range.forIn_eq_forIn_range', Id.run_bind,
      Id.run_pure]
    have hsize : [:C.s.tasks.length].size = C.s.tasks.length := by simp [Std.Legacy.Range.size]
    rw [hsize]
    generalize hres : (forIn (List.range' 0 C.s.tasks.length) C _ : Id Stepping) = res
    have hF : res = releasedSoFar C C.s.tasks.length := by
      rw [← hres]
      refine forIn_range_induct _ _ _ (fun k b => b = releasedSoFar C k) (by simp [releasedSoFar]) ?_
      intro k b hk hb
      subst hb
      refine ⟨releasedSoFar C (k + 1), ?_, rfl⟩
      rw [releasedSoFar_getD C k hk, ← releasedSoFar_step C k hk]
      by_cases hw : (C.s.tasks[k].wait != WaitVerifying) = true
      · simp only [hw, ↓reduceIte]
        rfl
      · simp only [hw, Bool.false_eq_true, ↓reduceIte]
        rfl
    rw [hF]
    simp only [releasedSoFar, List.take_length, List.drop_length, List.append_nil]
    try rfl
  · unfold releaseVerifying
    simp [h]

/-- `releasedTask` writes the wait alone. -/
theorem releasedTask_eq (t : Task) : ∃ w, releasedTask t = { t with wait := w } := by
  unfold releasedTask
  split
  · exact ⟨t.wait, rfl⟩
  · exact ⟨_, rfl⟩

/-- The release keeps each task's id. -/
theorem releaseVerifying_ids (C : Stepping) : (releaseVerifying C).s.tasks.map (·.id) = C.s.tasks.map (·.id) := by
  rw [releaseVerifying_eq]
  split
  · rfl
  · show (C.s.tasks.map releasedTask).map (·.id) = _
    rw [List.map_map]
    congr 1
    funext x
    obtain ⟨w, hw⟩ := releasedTask_eq x
    show (releasedTask x).id = x.id
    rw [hw]

/-- Where no task waits for a verifying, the release is the stepping it reads. -/
theorem releaseVerifying_of_none (C : Stepping) (h : ∀ t ∈ C.s.tasks, t.wait ≠ WaitVerifying) :
    releaseVerifying C = C := by
  rw [releaseVerifying_eq]
  split
  · rfl
  · have hm : C.s.tasks.map releasedTask = C.s.tasks := by
      have hid : C.s.tasks.map releasedTask = C.s.tasks.map id :=
        List.map_congr_left fun t ht => by
          unfold releasedTask
          split
          · rfl
          · rename_i hc
            exact absurd (by simpa using h t ht) hc
      rw [hid, List.map_id]
    rw [hm]

end Workflow
