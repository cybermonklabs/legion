import Cores.Workflow.Round
import Cores.Workflow.ProofsAttest

/-!
# What a reset owes while a step runs again at the merge (INFRA-6532 S3)

The reset of a task's approval, and a new commit at its merge, run its stale steps again (`rerunAgain`, `resetOn`; Go
`core/workflow/approval.go` at CoreDeletions' 84c51654). A run's report counts only for the commit that run reviewed
(LEGION 2026-12-20 07:20:53Z), so:

- `ResetOwesUndelivered`: a reset owes the first of the joined reruns, its start or held for its busy agent, unless that
  place's run was delivered at the commit that stands: no new commit, a place the task already ran again, and no start
  of it owed or held there (`rerunDelivered`). The copy meets it (`resetApproval_owes_undelivered`).
- `ResetKeepsDelivered`: a reset with no new commit, whose first rerun was delivered, owes no second start there. The
  copy meets it (`resetApproval_keeps_delivered`).
- `NewCommitOwesRerun`: a new commit at the merge, the approval already reading no, owes the first of the joined reruns.
  The copy meets it (`resetOn_owes_newCommit`).
- `SupersedesOnlyStaleStarts`: the withdrawal of the reruns' unrun starts moots, among held starts, only a start of the
  task at a place of its reruns off its own, with an episode, as superseded at the state's generation and as its run's
  end at an earlier one (Go's `withdrawAgentWaits`, shared with `mootAgentTask`). The copy meets it
  (`supersedeReruns_starts`).
- `ResetJoinsOnlyAtMerge`: a reset joins reruns only to a task standing at its merge; of a task anywhere else it writes
  no task and owes nothing (Go 095e77b9). The copy meets it (`resetApproval_joins_only_at_merge`).

`Faults/ResetReruns.lean` and `Faults/ResetWithdrawsHeld.lean` plant the versions before 84c51654 and refute each;
`Faults/ResetJoinsWaiting.lean` plants the reset before 095e77b9 and refutes `ResetJoinsOnlyAtMerge`.
-/

namespace Workflow.ResetRerun

open Workflow Workflow.Rows Workflow.Round

set_option linter.unusedSimpArgs false

/-- A start of task `task`'s step at place `p` owed (`owe_task`) or held for its busy agent (`await_agent`), among
`effects`. -/
def OwesRerunAt (effects : List Effect) (task : String) (p : Int64) : Prop :=
  ∃ f ∈ effects, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = task ∧ f.owe.place = p

instance (effects : List Effect) (task : String) (p : Int64) : Decidable (OwesRerunAt effects task p) := by
  unfold OwesRerunAt; infer_instance

/-! ## The properties -/

/-- R13 (spec v117: "That step runs again at the new head while the task stays at its merge"); LEGION 2026-12-20
07:20:53Z ("a report counts only for the commit its run reviewed"): the reset of an approval that reads yes, its task at
its merge, owes the first of the joined reruns at a step that is no merge unless that place's run was delivered at the
commit that stands. -/
def ResetOwesUndelivered (reset : Stepping → Nat → String → List Int64 → Bool → Stepping) : Prop :=
  ∀ st ti why stale newCommit p,
    let t := st.s.tasks.getD ti default
    ti < st.s.tasks.length → standing t = Merging → st.s.pullRequest.approval.yes = true →
    (joinReruns t stale).head? = some p → (stepAt t p).2 = true → (stepAt t p).1.phase ≠ Merging →
    (newCommit = true ∨ p ∉ t.reruns ∨ rerunDelivered st.s t p = false) →
    OwesRerunAt (reset st ti why stale newCommit).effects t.id p

/-- LEGION 2026-12-20 07:20:53Z: with no new commit, a run of the first rerun already delivered reviewed the commit that
stands and is that place's one start: the reset adds no second start of it. -/
def ResetKeepsDelivered (reset : Stepping → Nat → String → List Int64 → Bool → Stepping) : Prop :=
  ∀ st ti why stale p,
    let t := st.s.tasks.getD ti default
    (joinReruns t stale).head? = some p → p ∈ t.reruns → rerunDelivered st.s t p = true →
    ∃ l, (reset st ti why stale false).effects = st.effects ++ l ∧ ¬ OwesRerunAt l t.id p

/-- R13; LEGION 2026-12-20 07:20:53Z: a new commit that is no merge of main, while the task stands at its merge with
stale steps and its approval already reads no, makes the steps it names stale and owes the first of the joined reruns:
a run of the old commit does not count for the new one. -/
def NewCommitOwesRerun (resetOn : Stepping → Nat → OwnEvent → Stepping) : Prop :=
  ∀ st ti x why p,
    let t := st.s.tasks.getD ti default
    resetBy x = some (why, true) → ti < st.s.tasks.length → standing t = Merging → t.reruns ≠ [] →
    st.s.pullRequest.approval.yes = false →
    (joinReruns t (stalePlaces st.s t true)).head? = some p → (stepAt t p).2 = true → (stepAt t p).1.phase ≠ Merging →
    OwesRerunAt (resetOn st ti x).effects t.id p

/-- Go 84c51654's `supersedeReruns`, through `withdrawAgentWaits`: each start moot the withdrawal adds names a held start
of the task at a place of its reruns off its own, with an episode (one with none is dropped with no moot, as
`mootAgentTask` drops it), as superseded at the state's generation and as its run's end at an earlier one. -/
def SupersedesOnlyStaleStarts (sup : Stepping → Task → Stepping) : Prop :=
  ∀ st t, ∃ l, (sup st t).effects = st.effects ++ l ∧ ∀ f ∈ l, f.kind = EffectMoot → f.moot.kind = "start" →
    ∃ w ∈ st.s.agentWaiters, w.task = t.id ∧ w.place ∈ t.reruns ∧ w.place ≠ t.«at» ∧ w.episode ≠ 0 ∧
      f.moot.episode = w.episode ∧
      f.moot.by_ = (if w.generation != st.s.generation then Core.RunEnd else Core.EntrySuperseded)

/-- Go 095e77b9 (CHECK's ruling of 2026-12-20 17:21Z on its S3OnMain finding `joining_gains_reruns`): a reset joins the
merge's reruns only to a task standing at its merge, as `resetOn`'s branch for an approval that already reads no
requires. Of a task anywhere else it writes no task and owes nothing: a task that left its merge to wait for its join
runs its steps again from its first attesting place, so reruns joined there would run the same steps a second time
once it is back at its merge. -/
def ResetJoinsOnlyAtMerge (reset : Stepping → Nat → String → List Int64 → Bool → Stepping) : Prop :=
  ∀ st ti why stale newCommit, standing (st.s.tasks.getD ti default) ≠ Merging →
    (reset st ti why stale newCommit).s.tasks = st.s.tasks ∧ (reset st ti why stale newCommit).effects = st.effects

/-! ## The withdrawal of the reruns' unrun starts -/

/-- What the withdrawal of the starts owed at the rerun places leaves: the effects it adds are step moots, and it writes
no held start and no generation. -/
def StepMootsAfter (st b : Stepping) : Prop :=
  ∃ l, b.effects = st.effects ++ l ∧ (∀ f ∈ l, f.kind = EffectMoot ∧ f.moot.kind = ObligationStep) ∧
    b.s.agentWaiters = st.s.agentWaiters ∧ b.s.generation = st.s.generation

theorem StepMootsAfter.mootOwed {st b : Stepping} (h : StepMootsAfter st b) (m : Owed → Bool)
    (by_ : Core.Withdrawal) : StepMootsAfter st (Workflow.mootOwed b m by_) := by
  unfold StepMootsAfter at h ⊢
  obtain ⟨l, h1, hk, hw, hg⟩ := h
  obtain ⟨ow, L, ms, he, hms⟩ := EnterExact.mootOwed_eq b m by_
  rw [he]
  refine ⟨l ++ ms, ?_, fun f hf => ?_, hw, hg⟩
  · show b.effects ++ ms = _
    rw [h1, List.append_assoc]
  · rcases List.mem_append.mp hf with hf | hf
    · exact hk f hf
    · obtain ⟨o, -, -, hx⟩ := hms f hf
      rw [hx]
      exact ⟨rfl, rfl⟩

/-- `supersedeReruns` is its withdrawal of the starts owed at the rerun places, then the withdrawal of the held starts of
the task at those places off its own (`withdrawAgentWaits`). -/
theorem supersedeReruns_split (st : Stepping) (t : Task) :
    ∃ B, supersedeReruns st t =
        withdrawAgentWaits B (fun w => w.task == t.id && t.reruns.contains w.place && w.place != t.«at»)
          Core.EntrySuperseded ∧
      StepMootsAfter st B := by
  unfold supersedeReruns
  simp only [Id.run_bind, Id.run_pure]
  refine ⟨_, rfl, ?_⟩
  refine forIn_invariant _ _ _ (StepMootsAfter st)
    ⟨[], (List.append_nil _).symm, fun _ h => absurd h List.not_mem_nil, rfl, rfl⟩ ?_
  intro place b hb
  repeat' split
  all_goals first
    | exact hb.mootOwed _ _
    | exact hb

/-- Each withdrawal `waitWithdrawals` emits is the start moot of a named held start with an episode, by its word. -/
theorem waitWithdrawals_mem {issue : String} {gen : Int64} {which : AgentWaiter → Bool} {by_ : Core.Withdrawal} :
    ∀ {last : Core.EffectID} {ws : List AgentWaiter} {f : Effect}, f ∈ waitWithdrawals issue gen which by_ last ws →
      f.kind = EffectMoot ∧ f.moot.kind = "start" ∧ ∃ w ∈ ws, which w = true ∧ w.episode ≠ 0 ∧
        f.moot.episode = w.episode ∧ f.moot.by_ = (if w.generation != gen then Core.RunEnd else by_)
  | _, [], _, h => absurd h List.not_mem_nil
  | last, w :: ws, f, h => by
    unfold waitWithdrawals at h
    split at h
    · rename_i hc
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
      rcases List.mem_cons.mp h with rfl | h
      · exact ⟨rfl, rfl, w, List.mem_cons_self, hc.1, hc.2, rfl, rfl⟩
      · obtain ⟨h1, h2, v, hv, h3⟩ := waitWithdrawals_mem h
        exact ⟨h1, h2, v, List.mem_cons_of_mem _ hv, h3⟩
    · obtain ⟨h1, h2, v, hv, h3⟩ := waitWithdrawals_mem h
      exact ⟨h1, h2, v, List.mem_cons_of_mem _ hv, h3⟩

/-- The copy's withdrawal of the reruns' unrun starts moots, among held starts, only stale ones of the task. -/
theorem supersedeReruns_starts : SupersedesOnlyStaleStarts supersedeReruns := by
  intro st t
  obtain ⟨B, hB, l1, h1, hk1, hw, hg⟩ := supersedeReruns_split st t
  have hspec := withdrawAgentWaits_spec B
    (fun w => w.task == t.id && t.reruns.contains w.place && w.place != t.«at») Core.EntrySuperseded
  rw [hB, hspec]
  refine ⟨l1 ++ waitWithdrawals B.s.issue B.s.generation
      (fun w => w.task == t.id && t.reruns.contains w.place && w.place != t.«at») Core.EntrySuperseded
      B.s.lastEffect B.s.agentWaiters, ?_, ?_⟩
  · show B.effects ++ _ = _
    rw [h1, List.append_assoc]
  · intro f hf hkind hmk
    rcases List.mem_append.mp hf with hf | hf
    · exact absurd ((hk1 f hf).2.symm.trans hmk) (by decide)
    · obtain ⟨-, -, w, hwm, hwh, hep, he, hby⟩ := waitWithdrawals_mem hf
      simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at hwh
      obtain ⟨⟨htask, hcont⟩, hat⟩ := hwh
      refine ⟨w, hw ▸ hwm, htask, List.mem_of_elem_eq_true hcont, hat, hep, he, ?_⟩
      rw [hby, hg]

/-- The withdrawal of the reruns' unrun starts adds moots alone. -/
theorem supersedeReruns_adds (st : Stepping) (t : Task) :
    ∃ l, (supersedeReruns st t).effects = st.effects ++ l ∧ ∀ f ∈ l, f.kind = EffectMoot := by
  obtain ⟨B, hB, l1, h1, hk1, -, -⟩ := supersedeReruns_split st t
  have hspec := withdrawAgentWaits_spec B
    (fun w => w.task == t.id && t.reruns.contains w.place && w.place != t.«at») Core.EntrySuperseded
  rw [hB, hspec]
  refine ⟨l1 ++ waitWithdrawals B.s.issue B.s.generation
      (fun w => w.task == t.id && t.reruns.contains w.place && w.place != t.«at») Core.EntrySuperseded
      B.s.lastEffect B.s.agentWaiters, ?_, ?_⟩
  · show B.effects ++ _ = _
    rw [h1, List.append_assoc]
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · exact (hk1 f hf).1
    · exact (waitWithdrawals_mem hf).1

/-- Telling the merger adds a role message alone. -/
theorem tellMerger_adds (st : Stepping) (ti : Nat) :
    ∃ l, (tellMerger st ti).effects = st.effects ++ l ∧ ∀ f ∈ l, f.kind = EffectRoleMessage := by
  unfold tellMerger
  simp only [Id.run]
  repeat' split
  all_goals first
    | exact ⟨[], (List.append_nil _).symm, fun _ h => absurd h List.not_mem_nil⟩
    | exact ⟨_, rfl, fun f hf => by rw [List.mem_singleton.mp hf]⟩

/-! ## The reset's rerun -/

/-- A reset's rerun owes the first of the joined reruns unless that place's run was delivered at the commit that
stands. -/
theorem rerunAgain_owes (X : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) (p : Int64)
    (hti : ti < X.s.tasks.length) (hstand : standing (X.s.tasks.getD ti default) = Merging)
    (hp : (joinReruns (X.s.tasks.getD ti default) stale).head? = some p)
    (hok : (stepAt (X.s.tasks.getD ti default) p).2 = true)
    (hm : (stepAt (X.s.tasks.getD ti default) p).1.phase ≠ Merging)
    (hund : newCommit = true ∨ p ∉ (X.s.tasks.getD ti default).reruns ∨
      rerunDelivered X.s (X.s.tasks.getD ti default) p = false) :
    OwesRerunAt (rerunAgain X ti why stale newCommit).effects (X.s.tasks.getD ti default).id p := by
  unfold rerunAgain OwesRerunAt
  dsimp only
  rw [hp]
  dsimp only
  apply exists_tellMerger
  split
  · obtain ⟨f, hf, hk, htask, hplace⟩ := oweRerun_put (supersedeReruns X (X.s.tasks.getD ti default)) ti why
      { X.s.tasks.getD ti default with reruns := joinReruns (X.s.tasks.getD ti default) stale } p
      (by rw [Rows.supersedeReruns_tasks]; exact hti) hp hok hstand hm
    exact ⟨f, hf, hk, by rw [htask], hplace⟩
  · rename_i hn
    exfalso
    apply hn
    rcases hund with h | h | h
    · rw [h, Bool.true_or]
    · have hcon : (X.s.tasks.getD ti default).reruns.contains p = false := by
        cases hc : (X.s.tasks.getD ti default).reruns.contains p
        · rfl
        · exact absurd (List.mem_of_elem_eq_true hc) h
      rw [hcon, Bool.false_and, Bool.not_false, Bool.or_true]
    · rw [h, Bool.and_false, Bool.not_false, Bool.or_true]

/-- The withdrawal of the reruns' unrun starts, a write of the tasks and the merger's message owe no start. -/
theorem tellMerger_after_supersede (X : Stepping) (t : Task) (ti : Nat) (ts : List Task) (task : String) (p : Int64) :
    ∃ l, (tellMerger { supersedeReruns X t with s.tasks := ts } ti).effects = X.effects ++ l ∧
      ¬ OwesRerunAt l task p := by
  obtain ⟨l1, h1, hk1⟩ := supersedeReruns_adds X t
  generalize supersedeReruns X t = S at h1 ⊢
  obtain ⟨l2, h2, hk2⟩ := tellMerger_adds { S with s.tasks := ts } ti
  refine ⟨l1 ++ l2, ?_, ?_⟩
  · rw [h2]
    show S.effects ++ l2 = _
    rw [h1, List.append_assoc]
  · rintro ⟨f, hf, hk, -⟩
    rcases List.mem_append.mp hf with hf | hf
    · rw [hk1 f hf] at hk
      rcases hk with hk | hk <;> exact absurd hk (by decide)
    · rw [hk2 f hf] at hk
      rcases hk with hk | hk <;> exact absurd hk (by decide)

/-- A reset's rerun with no new commit, its first rerun delivered, adds moots and the merger's message alone. -/
theorem rerunAgain_keeps_delivered (X : Stepping) (ti : Nat) (why : String) (stale : List Int64) (p : Int64)
    (hp : (joinReruns (X.s.tasks.getD ti default) stale).head? = some p)
    (hin : p ∈ (X.s.tasks.getD ti default).reruns)
    (hdel : rerunDelivered X.s (X.s.tasks.getD ti default) p = true) :
    ∃ l, (rerunAgain X ti why stale false).effects = X.effects ++ l ∧
      ¬ OwesRerunAt l (X.s.tasks.getD ti default).id p := by
  unfold rerunAgain
  dsimp only
  rw [hp]
  dsimp only
  split
  · rename_i hc
    exfalso
    revert hc
    have hcon : (X.s.tasks.getD ti default).reruns.contains p = true := List.elem_eq_true_of_mem hin
    rw [hcon, hdel]
    decide
  · exact tellMerger_after_supersede _ _ _ _ _ _

/-! ## The copy meets each property -/

theorem resetApproval_owes_undelivered : ResetOwesUndelivered resetApproval := by
  intro st ti why stale newCommit p
  dsimp only
  intro hti hstand hyes hp hok hm hund
  rw [Rows.resetApproval_merging hyes hstand]
  exact rerunAgain_owes
    { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why } ti why stale
    newCommit p hti hstand hp hok hm hund

theorem resetApproval_keeps_delivered : ResetKeepsDelivered resetApproval := by
  intro st ti why stale p
  dsimp only
  intro hp hin hdel
  unfold resetApproval
  split
  · exact ⟨[], (List.append_nil _).symm, fun ⟨_, h, _⟩ => absurd h List.not_mem_nil⟩
  · dsimp only
    split
    · exact rerunAgain_keeps_delivered
        { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why }
        ti why stale p hp hin hdel
    · exact ⟨[], (List.append_nil _).symm, fun ⟨_, h, _⟩ => absurd h List.not_mem_nil⟩

/-- Go 095e77b9: the copy's reset joins no reruns to a task off its merge and owes nothing for it. -/
theorem resetApproval_joins_only_at_merge : ResetJoinsOnlyAtMerge resetApproval := by
  intro st ti why stale newCommit hstand
  rcases Rows.resetApproval_off (why := why) (stale := stale) (newCommit := newCommit) hstand with h | h <;> rw [h]
  · exact ⟨rfl, rfl⟩
  · exact ⟨rfl, rfl⟩

theorem resetOn_owes_newCommit : NewCommitOwesRerun resetOn := by
  intro st ti x why p
  dsimp only
  intro hx hti hstand hre hno hp hok hm
  unfold resetOn
  rw [hx]
  dsimp only
  split
  · rename_i hy
    simp [hno] at hy
  · split
    · -- Since c2101c3a the arm first keeps the reason the approval last reset, or else takes this one.
      by_cases hw : (st.s.pullRequest.resetWhy == "") = true
      · simp only [hw, ↓reduceIte]
        exact rerunAgain_owes { st with s.pullRequest.resetWhy := why } ti _ _ true p hti hstand hp hok hm
          (Or.inl rfl)
      · simp only [hw, Bool.false_eq_true, ↓reduceIte]
        exact rerunAgain_owes st ti _ _ true p hti hstand hp hok hm (Or.inl rfl)
    · rename_i hc
      exfalso
      apply hc
      simp only [Bool.true_and, beq_iff_eq]
      exact hstand

/-- info: 'Workflow.ResetRerun.resetApproval_owes_undelivered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resetApproval_owes_undelivered
/-- info: 'Workflow.ResetRerun.resetApproval_keeps_delivered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resetApproval_keeps_delivered
/--
info: 'Workflow.ResetRerun.resetApproval_joins_only_at_merge' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms resetApproval_joins_only_at_merge
/-- info: 'Workflow.ResetRerun.resetOn_owes_newCommit' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resetOn_owes_newCommit
/-- info: 'Workflow.ResetRerun.supersedeReruns_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms supersedeReruns_starts

end Workflow.ResetRerun
