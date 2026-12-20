import Cores.Workflow.VerifyingStillReach
import Cores.Workflow.GateRules
import Cores.Workflow.SettleAttest
import Cores.Workflow.C5
import Cores.Workflow.ProgressReportTaken
import Cores.Workflow.Rows.Inputs
import Cores.Workflow.ProgressSettle
import Cores.Workflow.ProgressCloseAvail
import Cores.Workflow.ProgressWrites
import Cores.Workflow.AwaitAgentRepeat
import Cores.Workflow.Rows.EnterFields

/-!
# What stays finished while a task verifies

`VerifyingStill` (every other task finished while a task verifies) is false by design: a person's merge of the merging
task's own pull request is taken by the engine, which reads no gate, on a plan that attests
(`VerifyingStill.merge_beside_rejoined`, `VerifyingStill.merge_beside_passed`, `VerifyingStill.not_kept_attested`,
`VerifyingStill.fact_not_kept_attested`, `VerifyingStillReach.reached`), and the retro's move into the merge reads none
on a plan that does not attest (`VerifyingStill.not_kept_unattested`). This file states the narrower properties a close
could read instead, and what holds of them.

**`VerifyingDoneInputs`**: while a task verifies, every input (`attesterInputs`, `Progress.lean:142`) of a done attester
that implements nothing is finished (`inputDone`). It is not kept, and the cases are by design: a passed input not on
main of a done attester whose own evidence is current is no stall.
- `merge_beside_done_attester`: before a person's merge nothing verifies, so the property and `NoRunWhileVerifying`
  hold vacuously; the take leaves `m` verifying beside `a`, passed off main, an input of the done attester `k`, whose pass
  of `a` is current. The take is one write (`not_kept_write`) and one fact (`merge_beside_done_attester`'s last part).
- `finish_breaks`: while a task verifies the settle's finish makes `k` done: `inputsDone` reads its needs alone, and its
  need `n`, an attester on main, needs `y`, passed off main.

**`inputDone_kept`**, what does hold: while a task verifies and no task runs (`NoRunWhileVerifying`, on the state
before the step), no core step takes a task out of `inputDone`. The settle of the attestations only makes passed tasks
done (while a task verifies a rejoin only writes, on a passed task, that the verifying holds it, which `inputDone` does
not read, `SettleAttest.rejoin_verifying`, and no done attester reruns, `rerunDone_calm`); a report moves only a
running task, and its writes before the settle keep each task's state and own pull request; a pull request event moves
only an implementing task, here a passed one not on main; a hand-off and an agent's release start only running tasks;
the settle's last pass returns only passed tasks not on main.
The planted fault (`settlePassNoGuard`, `rejoinAttester` without its first guard) takes a passed attester on main out of
`inputDone` (`planted_rejoin`, `planted_refuted`); `pass_keeps` is the control. `kept_witness` is a state where the
statement's premises hold and a step keeps it.

**`VerifyingAttestersFresh`** and **`VerifyingGuardIdle`** (while a task verifies, every other task is done or passed
and the done-attester rerun's rule, read without its guard, holds of no task) are not kept either, under `Inv`,
`EventOK` and `VerifyingAllFinished` on the states before and after:
- `pull_repass_breaks`: x's own pull request event moves x, passed, on again at its row's commit, which is not its
  passed head; the event does not settle, so a done attester of x stands stale while `m` verifies.
- `merge_beside_running`: a person's merge taken beside a running input of a stale done attester. The adapter keeps the
  issue verifying only where every other task is done or passed (`VerifyingAllFinished`), so this one is excluded on the
  state after the take, not on the state before.
- `pull_then_merge`, `fact_pull_then_merge`: in one fact, x's own pull request event passes x at a new head (no settle),
  then a person's merge is taken; the close's settle then skips the stale attester's rerun.

`finish_unread`, `fact_finish_unread`: while a task verifies, the finish makes a need done and leaves a passed attester
with no run in the generation unreadable (`rejoinsUnread`); the settle does not rejoin it but records that the
verifying holds it (`WaitVerifying`, LEGION's (B')). A passed task has no run in a generation a re-admission opened
(`Readmitted`, `Fact.lean:201-217`).
-/

namespace Workflow.VerifyingDoneInputs

open Workflow Workflow.Progress Workflow.VerifyingStill

set_option maxRecDepth 8192
set_option maxHeartbeats 4000000
set_option linter.unusedSimpArgs false

/-- While a task verifies, every input of a done attester that implements nothing is finished. -/
def VerifyingDoneInputs (s : State) : Prop :=
  ∀ v ∈ s.tasks, v.state = TaskVerifying → ∀ k ∈ s.tasks, k.state = TaskDone → implements k = false →
    ∀ x ∈ attesterInputs s k, inputDone (taskOf s.tasks x).1 = true

instance (s : State) : Decidable (VerifyingDoneInputs s) := by unfold VerifyingDoneInputs; infer_instance

/-- While a task verifies, no task runs: backed by the adapter round trip (Go's `ownStateAfter` keeps the issue
verifying only where every task is done, passed or left, `workflow/line.go:419-422, 592-603`, and the loader then reads
the merger as `TaskDone`, `corerun/workflowcore/line.go:211-217`), Go test pending: retro_passed_verify_test.go subtest. -/
def NoRunWhileVerifying (s : State) : Prop :=
  ∀ v ∈ s.tasks, v.state = TaskVerifying → ∀ u ∈ s.tasks, u.state ≠ TaskRunning

instance (s : State) : Decidable (NoRunWhileVerifying s) := by unfold NoRunWhileVerifying; infer_instance

/-- While a task verifies, every other task is done or passed: the issue a loader reads verifying (the loader reads a
task the issue left as `TaskDone`, `corerun/workflowcore/line.go`, `state`). -/
def VerifyingAllFinished (s : State) : Prop :=
  ∀ v ∈ s.tasks, v.state = TaskVerifying → ∀ u ∈ s.tasks, u.id ≠ v.id → u.state = TaskDone ∨ u.state = TaskPassed

instance (s : State) : Decidable (VerifyingAllFinished s) := by unfold VerifyingAllFinished; infer_instance

/-- While a task verifies, the own evidence of every done or passed attester that implements nothing is current. -/
def VerifyingAttestersFresh (s : State) : Prop :=
  ∀ v ∈ s.tasks, v.state = TaskVerifying → ∀ k ∈ s.tasks, (k.state = TaskDone ∨ k.state = TaskPassed) →
    implements k = false → ownEvidenceStale s k = false

instance (s : State) : Decidable (VerifyingAttestersFresh s) := by unfold VerifyingAttestersFresh; infer_instance

/-- The done-attester rerun's rule without its verifying guard (`rerunsDone`). `Progress.RerunsUnguarded` of
`ProgressKept.lean` states it word for word. -/
def RerunsUnguarded (s : State) (t : Task) : Prop :=
  t.state = TaskDone ∧ implements t = false ∧ (joinInputs s.tasks t).2 = true ∧ (stepAt t (firstAttesting t)).2 = true ∧
    ownEvidenceStale s t = true ∧ s.outOfWorkflow = false

instance (s : State) (t : Task) : Decidable (RerunsUnguarded s t) := by unfold RerunsUnguarded; infer_instance

/-- None of the settle's rejoin and rerun rules holds of any task, read without the guard. -/
def GuardIdle (s : State) : Prop :=
  ∀ t ∈ s.tasks, ¬ SettleAttest.RejoinsIdle s t ∧ ¬ SettleAttest.RejoinsWaiting s t ∧ rejoinsUnread s t = false ∧
    ¬ RerunsUnguarded s t

instance (s : State) : Decidable (GuardIdle s) := by unfold GuardIdle; infer_instance

/-- While a task `v` verifies, every other task is done or passed, and the done-attester rerun's test, read without
its guard that skips it while a task verifies, holds of no task (`RerunsUnguarded`). `Progress.VerifyingGuardIdle` of
`ProgressKept.lean` states it word for word. -/
def VerifyingGuardIdle (s : State) : Prop :=
  ∀ v ∈ s.tasks, v.state = TaskVerifying →
    (∀ u ∈ s.tasks, u.id ≠ v.id → u.state = TaskDone ∨ u.state = TaskPassed) ∧ ∀ t ∈ s.tasks, ¬ RerunsUnguarded s t

instance (s : State) : Decidable (VerifyingGuardIdle s) := by unfold VerifyingGuardIdle; infer_instance

/-! ## Case 2: no task leaves `inputDone` while a task verifies and none runs -/

/-- `b` has `a`'s count of tasks, and each task finished in `a` is finished in `b`. -/
def Mono (a b : List Task) : Prop :=
  b.length = a.length ∧ ∀ i, inputDone (a.getD i default) = true → inputDone (b.getD i default) = true

theorem Mono.refl (a : List Task) : Mono a a := ⟨rfl, fun _ h => h⟩

theorem Mono.trans {a b c : List Task} (h1 : Mono a b) (h2 : Mono b c) : Mono a c :=
  ⟨h2.1.trans h1.1, fun i h => h2.2 i (h1.2 i h)⟩

theorem Mono.of_eq {a b : List Task} (h : b = a) : Mono a b := h ▸ Mono.refl a

/-- Every task is passed, verifying or done, and one verifies. -/
def Calm (l : List Task) : Prop :=
  (∀ t ∈ l, t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone) ∧
    ∃ v ∈ l, v.state = TaskVerifying

instance (l : List Task) : Decidable (Calm l) := by unfold Calm; infer_instance

theorem getD_mem' {l : List Task} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  exact List.getElem_mem h

theorem mem_getD' {l : List Task} {t : Task} (h : t ∈ l) : ∃ i, i < l.length ∧ l.getD i default = t := by
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem h
  exact ⟨i, hi, by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]⟩

theorem Calm.any {l : List Task} (h : Calm l) : (l.any fun t => t.state == TaskVerifying) = true := by
  obtain ⟨v, hv, hs⟩ := h.2
  exact List.any_eq_true.mpr ⟨v, hv, by rw [hs]; exact beq_self_eq_true _⟩

theorem Calm.getD_not_running {l : List Task} (h : Calm l) (i : Nat) :
    (l.getD i default).state ≠ TaskRunning := by
  by_cases hi : i < l.length
  · rcases h.1 _ (getD_mem' hi) with h | h | h <;> rw [h] <;> decide
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
    decide

theorem Calm.not_running {l : List Task} (h : Calm l) {t : Task} (ht : t ∈ l) : t.state ≠ TaskRunning := by
  obtain ⟨i, -, rfl⟩ := mem_getD' ht
  exact h.getD_not_running i

theorem calm_of_dos {a b : List Task} (hl : b.length = a.length)
    (h : ∀ i, SettleFrame.DoneOrSame (a.getD i default) (b.getD i default)) (hc : Calm a) : Calm b := by
  refine ⟨fun t ht => ?_, ?_⟩
  · obtain ⟨i, hi, rfl⟩ := mem_getD' ht
    rcases h i with he | ⟨-, he⟩
    · rw [he]; exact hc.1 _ (getD_mem' (by omega))
    · rw [he]; exact Or.inr (Or.inr rfl)
  · obtain ⟨v, hv, hs⟩ := hc.2
    obtain ⟨i, hi, rfl⟩ := mem_getD' hv
    have he := (h i).of_ne (by rw [hs]; decide)
    exact ⟨_, getD_mem' (by omega : i < b.length), by rw [he]; exact hs⟩

theorem inputDone_dos {x y : Task} (h : SettleFrame.DoneOrSame x y) (hx : inputDone x = true) :
    inputDone y = true := by
  rcases h with rfl | ⟨-, rfl⟩
  · exact hx
  · simp [inputDone, isDone]

theorem mono_whole {a b : Stepping} (h : SettleFrame.Whole a b) : Mono a.s.tasks b.s.tasks :=
  ⟨h.1.length, fun i hi => inputDone_dos (h.2 i) hi⟩

theorem calm_whole {a b : Stepping} (h : SettleFrame.Whole a b) (hc : Calm a.s.tasks) : Calm b.s.tasks :=
  calm_of_dos h.1.length h.2 hc

/-! ### The fields `inputDone` reads -/

def finKey (t : Task) : TaskState × String × Bool × Bool :=
  (t.state, t.pullState, t.pullMergedIntoIssueBase, t.passedHeadOnMain)

theorem inputDone_finKey {a b : Task} (h : finKey a = finKey b) : inputDone a = inputDone b := by
  simp only [finKey, Prod.mk.injEq] at h
  obtain ⟨h1, h2, h3, h4⟩ := h
  simp only [inputDone, isDone, standsOnMain, stepsPassed, onMain, onMainByOwnPullRequest, h1, h2, h3, h4]

theorem finKey_getD {a b : List Task} (h : b.map finKey = a.map finKey) (i : Nat) :
    finKey (b.getD i default) = finKey (a.getD i default) := by
  have h' := congrArg (fun m => m[i]?) h
  simp only [List.getElem?_map] at h'
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD]
  cases ha : a[i]? <;> cases hb : b[i]? <;> simp_all

theorem mono_of_finKey {a b : List Task} (h : b.map finKey = a.map finKey) : Mono a b :=
  ⟨by simpa using congrArg List.length h, fun i hi => by rw [inputDone_finKey (finKey_getD h i)]; exact hi⟩

theorem calm_of_finKey {a b : List Task} (h : b.map finKey = a.map finKey) (hc : Calm a) : Calm b := by
  have hl : b.length = a.length := by simpa using congrArg List.length h
  have hs : ∀ i, (b.getD i default).state = (a.getD i default).state := fun i => by
    have := finKey_getD h i
    simp only [finKey, Prod.mk.injEq] at this
    exact this.1
  refine ⟨fun t ht => ?_, ?_⟩
  · obtain ⟨i, hi, rfl⟩ := mem_getD' ht
    rw [hs i]; exact hc.1 _ (getD_mem' (by omega))
  · obtain ⟨v, hv, hvs⟩ := hc.2
    obtain ⟨i, hi, rfl⟩ := mem_getD' hv
    exact ⟨_, getD_mem' (by omega : i < b.length), by rw [hs i]; exact hvs⟩

theorem map_finKey_set (l : List Task) (i : Nat) (x : Task) (h : finKey x = finKey (l.getD i default)) :
    (l.set i x).map finKey = l.map finKey := by
  rw [List.map_set]
  by_cases hi : i < l.length
  · have hx : finKey x = (l.map finKey)[i]'(by simpa using hi) := by
      rw [h, List.getElem_map, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
    rw [hx, List.set_getElem_self]
  · exact List.set_eq_of_length_le (by simpa using hi)

/-! ### The settle of the attestations

While a task verifies, a rejoin writes no task but the wait of a passed one (`waitVerifying`, LEGION's (B')), which
`inputDone` does not read; the finish makes passed tasks done. -/

/-- `y` is `x` as `inputDone` reads it, or `x` made done from passed. -/
def FinOrDone (x y : Task) : Prop := finKey y = finKey x ∨ x.state = TaskPassed ∧ y.state = TaskDone

theorem FinOrDone.refl (x : Task) : FinOrDone x x := Or.inl rfl

theorem finKey_state {a b : Task} (h : finKey b = finKey a) : b.state = a.state := congrArg Prod.fst h

theorem FinOrDone.trans {x y z : Task} (h1 : FinOrDone x y) (h2 : FinOrDone y z) : FinOrDone x z := by
  rcases h1 with h1 | ⟨hx, hy⟩
  · rcases h2 with h2 | ⟨hy, hz⟩
    · exact Or.inl (h2.trans h1)
    · exact Or.inr ⟨(finKey_state h1).symm.trans hy, hz⟩
  · rcases h2 with h2 | ⟨hy', -⟩
    · exact Or.inr ⟨hx, (finKey_state h2).trans hy⟩
    · rw [hy] at hy'
      exact absurd hy' (by decide)

theorem FinOrDone.of_dos {x y : Task} (h : SettleFrame.DoneOrSame x y) : FinOrDone x y := by
  rcases h with rfl | ⟨hp, rfl⟩
  · exact FinOrDone.refl _
  · exact Or.inr ⟨hp, rfl⟩

theorem inputDone_fod {x y : Task} (h : FinOrDone x y) (hx : inputDone x = true) : inputDone y = true := by
  rcases h with h | ⟨-, hy⟩
  · rw [inputDone_finKey h]
    exact hx
  · simp [inputDone, isDone, hy]

/-- `b` keeps `a`'s tasks' ids, and each of its tasks is `a`'s as `FinOrDone` reads it. -/
def WholeV (a b : Stepping) : Prop :=
  b.s.tasks.map (·.id) = a.s.tasks.map (·.id) ∧ ∀ i, FinOrDone (a.s.tasks.getD i default) (b.s.tasks.getD i default)

theorem WholeV.refl (a : Stepping) : WholeV a a := ⟨rfl, fun _ => FinOrDone.refl _⟩

theorem WholeV.trans {a b c : Stepping} (h1 : WholeV a b) (h2 : WholeV b c) : WholeV a c :=
  ⟨h2.1.trans h1.1, fun i => (h1.2 i).trans (h2.2 i)⟩

theorem wholeV_of_whole {a b : Stepping} (h : SettleFrame.Whole a b) : WholeV a b :=
  ⟨h.1.2.2.1, fun i => FinOrDone.of_dos (h.2 i)⟩

theorem finKey_verifyingHeld (t : Task) : finKey (verifyingHeld t) = finKey t := by
  unfold verifyingHeld
  split <;> rfl

theorem finKey_waitVerifying (x : Stepping) (n i : Nat) :
    finKey ((waitVerifying x n).s.tasks.getD i default) = finKey (x.s.tasks.getD i default) := by
  by_cases hi : i = n
  · subst hi
    rw [SettleAttest.waitVerifying_getD_waited, finKey_verifyingHeld]
  · rw [RejoinVerifyingFrame.waitVerifying_getD_ne x n i hi]

theorem wholeV_waitVerifying (x : Stepping) (n : Nat) : WholeV x (waitVerifying x n) :=
  ⟨RejoinVerifyingFrame.waitVerifying_ids x n, fun i => Or.inl (finKey_waitVerifying x n i)⟩

theorem mono_wholeV {a b : Stepping} (h : WholeV a b) : Mono a.s.tasks b.s.tasks :=
  ⟨SettleFrame.length_of_ids h.1, fun i hi => inputDone_fod (h.2 i) hi⟩

theorem calm_wholeV {a b : Stepping} (h : WholeV a b) (hc : Calm a.s.tasks) : Calm b.s.tasks := by
  have hl : b.s.tasks.length = a.s.tasks.length := SettleFrame.length_of_ids h.1
  refine ⟨fun t ht => ?_, ?_⟩
  · obtain ⟨i, hi, rfl⟩ := mem_getD' ht
    rcases h.2 i with h' | ⟨-, h'⟩
    · rw [finKey_state h']
      exact hc.1 _ (getD_mem' (by omega))
    · rw [h']
      exact Or.inr (Or.inr rfl)
  · obtain ⟨v, hv, hvs⟩ := hc.2
    obtain ⟨i, hi, rfl⟩ := mem_getD' hv
    have he : (b.s.tasks.getD i default).state = TaskVerifying := by
      rcases h.2 i with h' | ⟨hp, -⟩
      · rw [finKey_state h']
        exact hvs
      · rw [hvs] at hp
        exact absurd hp (by decide)
    exact ⟨_, getD_mem' (by omega : i < b.s.tasks.length), he⟩

/-- While a task verifies, no done attester reruns: `rerunsDone` reads the verifying. -/
theorem rerunDone_calm (st : Stepping) (hc : Calm st.s.tasks) : rerunDone st = st := by
  have hr : ∀ t, rerunsDone st.s t = false := fun t => by
    unfold rerunsDone
    simp [hc.any]
  unfold rerunDone
  split
  · rfl
  · suffices h : ∀ (l : List Task) (x : Stepping), l.foldl (rerunStep st.s) x = x from h _ _
    intro l
    induction l with
    | nil => intro x; rfl
    | cons a l ih =>
      intro x
      simp only [List.foldl_cons, rerunStep, hr, Bool.false_eq_true, ↓reduceIte]
      exact ih x

/-- While a task verifies, a pass over a task that does not run leaves the stepping, or writes a verifying wait. -/
theorem settleBody_calm (F : State) (b : Stepping) (a : Task)
    (hv : (b.s.tasks.any fun t => t.state == TaskVerifying) = true) (ha : a.state ≠ TaskRunning) :
    ∃ y, SettleAttest.settleBody F a b = ForInStep.yield y ∧ (y = b ∨ ∃ n, y = waitVerifying b n) := by
  unfold SettleAttest.settleBody
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | exact ⟨_, rfl, Or.inl rfl⟩
    | (rcases SettleAttest.rejoin_of_verifying _ _ hv with e | e <;> rw [e] <;>
        first | exact ⟨_, rfl, Or.inl rfl⟩ | exact ⟨_, rfl, Or.inr ⟨_, rfl⟩⟩)
    | (exfalso; exact ha (SettleFrame.guard_bools (by assumption)).1)

theorem settlePass_calm (st : Stepping) (hc : Calm st.s.tasks) : WholeV st (settlePass st) := by
  rw [SettleAttest.settlePass_eq]
  split
  · exact WholeV.refl st
  · have hW := SettleFrame.whole_finishAttested st
    have hcF := calm_whole hW hc
    have hloop : WholeV (finishAttested st) (forIn (finishAttested st).s.tasks (finishAttested st)
        (SettleAttest.settleBody (finishAttested st).s)) :=
      Rows.forIn_inv_mem _ _ _ (fun b => WholeV (finishAttested st) b) (WholeV.refl _) (fun a ha b hb => by
        obtain ⟨y, hy, hy'⟩ := settleBody_calm _ b a (calm_wholeV hb hcF).any (hcF.not_running ha)
        rw [hy]
        rcases hy' with rfl | ⟨n, rfl⟩
        · exact hb
        · exact hb.trans (wholeV_waitVerifying b n))
    exact (wholeV_of_whole hW).trans hloop

theorem passDone_calm (x : Stepping) (hc : Calm x.s.tasks) : WholeV x (settlePassDone x) := by
  show WholeV x (settlePass (rerunDone x))
  rw [rerunDone_calm x hc]
  exact settlePass_calm x hc

theorem settle_calm (st : Stepping) (hc : Calm st.s.tasks) : WholeV st (settleAttestations st) :=
  SettleRepeat.settle_rel (fun x => Calm x.s.tasks) (fun x hx => calm_wholeV (passDone_calm x hx) hx)
    WholeV WholeV.refl (fun _ _ _ h1 h2 => h1.trans h2) (fun x hx => passDone_calm x hx) st hc

/-! ### A report -/

/-- What a report keeps up to its settle: no task leaves `inputDone`, and the tasks stay calm. -/
def Kp (s : State) (st : Stepping) : Prop := Mono s.tasks st.s.tasks ∧ Calm st.s.tasks

theorem Kp.of_finKey {s : State} {st st' : Stepping} (h : Kp s st)
    (hf : st'.s.tasks.map finKey = st.s.tasks.map finKey) : Kp s st' :=
  ⟨h.1.trans (mono_of_finKey hf), calm_of_finKey hf h.2⟩

theorem Kp.of_tasks {s : State} {st st' : Stepping} (h : Kp s st) (ht : st'.s.tasks = st.s.tasks) : Kp s st' :=
  h.of_finKey (by rw [ht])

theorem keepAttestations_finKey (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (keepAttestations st ti r kept).s.tasks.map finKey = st.s.tasks.map finKey := by
  unfold keepAttestations
  simp only [Id.run_bind]
  generalize hX : Id.run (forIn kept st fun a r' =>
    ForInStep.yield { r' with s.evidence := putAttestation r'.s.evidence a }) = X
  have hXt : X.s.tasks = st.s.tasks := by
    rw [← hX]
    exact C5Reach.forIn_keep (fun q : Stepping => q.s.tasks = st.s.tasks) rfl fun _ _ b hb => hb
  split
  · show List.map finKey X.s.tasks = _
    rw [hXt]
  · show (X.s.tasks.set ti _).map finKey = _
    rw [← hXt]
    apply map_finKey_set
    refine C5Reach.forIn_keep (fun x : Task => finKey x = finKey (X.s.tasks.getD ti default)) rfl ?_
    intro _ _ b hb
    split
    · exact hb
    · exact hb

theorem tellLateReview_tasks (st : Stepping) (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) :
    (tellLateReview st ti entry c row).s.tasks = st.s.tasks := by
  unfold tellLateReview
  simp only [Id.run_bind]
  refine C5Reach.forIn_keep (fun q : Stepping => q.s.tasks = st.s.tasks) rfl ?_
  intro _ _ b hb
  repeat' split
  all_goals exact hb

theorem pre_kp {s : State} {t : Core.Time} {r : Report} (hc : Calm s.tasks) {st : Stepping}
    (h : C5Reach.Pre s t r st) : Kp s st :=
  ProgressReport.Pre.keeps_of (Kp s)
    (fun row => by
      have ht : (takenWith s t r row).s.tasks = s.tasks := by
        unfold takenWith; exact Rows.closeOwed_tasks _ _ _
      exact ⟨Mono.of_eq ht, by rw [ht]; exact hc⟩)
    (fun st ti kept h => h.of_finKey (keepAttestations_finKey st ti r kept))
    (fun _ _ h => h.of_tasks rfl)
    (fun _ _ h => h.of_tasks rfl)
    (fun _ _ h => h.of_tasks rfl)
    (fun st ti entry c row h => h.of_tasks (tellLateReview_tasks st ti entry c row))
    (fun _ _ _ _ h => h.of_tasks rfl)
    h

theorem not_moves {s : State} {r : Report} (hc : Calm s.tasks) : ¬ ProgressReport.Moves s r :=
  fun h => hc.getD_not_running _ h.1

theorem report_mono (s : State) (at_ : Core.Time) (r : Report) (hc : Calm s.tasks) :
    Mono s.tasks (report s at_ r).1.tasks := by
  rcases report_cases s r with h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]; exact Mono.refl _
  · rw [report_noRun h]
    obtain ⟨code, w, he⟩ :=
      servesNoRun_shape (s := s) (t := at_) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [he]; exact Mono.refl _
  · obtain ⟨w, hw⟩ := report_stale (t := at_) h
    rw [hw]; exact Mono.refl _
  · obtain ⟨code, w, hw⟩ := report_noTask (t := at_) h
    rw [hw]; exact Mono.refl _
  · obtain ⟨w, hw⟩ := report_author (t := at_) h
    rw [hw]; exact Mono.refl _
  · obtain ⟨w, hw⟩ := report_superseded (t := at_) h
    rw [hw]; exact Mono.refl _
  · obtain ⟨code, w, hw⟩ := report_ahead (t := at_) h
    rw [hw]; exact Mono.refl _
  · obtain ⟨w, hw⟩ := report_behind (t := at_) h
    rw [hw]
    apply Mono.of_eq
    show (Stepping.s (if _ then _ else _)).tasks = _
    split
    · split <;> rfl
    · rfl
  · rcases report_later (t := at_) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact Mono.refl _
    · rw [hw]; exact Mono.refl _
  · obtain ⟨X, hX, hout⟩ := ProgressReport.taken_keeps_of (Kp s) (t := at_) (fun _ hp => pre_kp hc hp)
      (fun _ _ h => h.of_tasks rfl)
      (fun _ hm => absurd hm (not_moves hc)) (fun _ hm => absurd hm (not_moves hc))
      (fun _ hm => absurd hm (not_moves hc))
      (fun st h => ⟨h.1.trans (mono_wholeV (settle_calm st h.2)), calm_wholeV (settle_calm st h.2) h.2⟩) h
    rw [hout]
    exact hX.1

/-! ### A pull request event, a hand-off and an agent's release -/

theorem standing_implementing {t : Task} (h : standing t = Implementing) :
    t.state = TaskRunning ∨ t.state = TaskPassed := by
  unfold standing at h
  split at h
  · rename_i hc
    simpa using hc
  · split at h
    · exact absurd h (by decide)
    · split at h
      · exact absurd h (by decide)
      · split at h
        · exact absurd h (by decide)
        · exact absurd h (by decide)

theorem mono_moveOn (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hti : ti < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hd : inputDone (st.s.tasks.getD ti default) = false) : Mono st.s.tasks (moveOn st ti c n w).s.tasks := by
  obtain ⟨hF, -⟩ := SettleFrame.moveOn_frame st ti c n w hti hN
  refine ⟨hF.1.length, fun i hi => ?_⟩
  by_cases hij : i = ti
  · subst hij; rw [hd] at hi; exact absurd hi (by decide)
  · exact inputDone_dos (hF.2 i hij) hi

theorem pullRequest_mono (s : State) (at_ : Core.Time) (p : PullRequestEvent) (hc : Calm s.tasks)
    (hN : (s.tasks.map (·.id)).Nodup) : Mono s.tasks (pullRequestEvent s at_ p).1.tasks := by
  unfold pullRequestEvent
  simp only [Id.run_bind, Rows.id_bind, Rows.id_pure, Rows.id_run]
  split
  · exact Mono.refl _
  split
  · exact Mono.refl _
  rename_i hfound
  simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not,
    Bool.not_eq_false] at hfound
  obtain ⟨hf, himp⟩ := hfound
  have hpass : (s.tasks.getD (taskIndex s.tasks p.task).1 default).state = TaskPassed :=
    (standing_implementing himp).resolve_left (hc.getD_not_running _)
  have hlt := SettleFrame.taskIndex_bound hf
  split
  · exact Mono.refl _
  rename_i hom
  have honm : onMain (s.tasks.getD (taskIndex s.tasks p.task).1 default) = false := by
    cases h : onMain (s.tasks.getD (taskIndex s.tasks p.task).1 default)
    · rfl
    · exfalso
      apply hom
      rw [Bool.and_eq_true]
      exact ⟨h, by unfold stepsPassed; rw [hpass]; decide⟩
  have hdone : inputDone (s.tasks.getD (taskIndex s.tasks p.task).1 default) = false := by
    simp only [inputDone, isDone, standsOnMain, honm, hpass, Bool.and_false, Bool.or_false]
    decide
  split
  · exact Mono.refl _
  split
  · split
    · rename_i hsp
      exfalso
      rw [Bool.and_eq_true] at hsp
      have h2 := hsp.2
      unfold stepsPassed at h2
      rw [hpass] at h2
      exact absurd h2 (by decide)
    · exact Mono.refl _
  · split
    · split
      · exact mono_moveOn _ _ _ _ _ hlt hN hdone
      · exact Mono.refl _
    · split
      · exact Mono.refl _
      · exact Mono.refl _

theorem agentWaitReady_running {s : State} {i : Nat} (h : agentWaitReady s i = true) :
    ∃ j, (s.tasks.getD j default).state = TaskRunning := by
  unfold agentWaitReady at h
  simp only [Id.run_bind, Rows.id_bind, Rows.id_pure, Rows.id_run] at h
  split at h
  · simp at h
  · rename_i hg
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not,
      Bool.not_eq_false] at hg
    exact ⟨_, hg.1.1.2⟩

set_option hygiene false in
local macro "vdi_moot" : tactic => `(tactic| (
  split
  · split
    · exact hb
    · exact hb
  · exact hb))

set_option hygiene false in
local macro "vdi_release" : tactic => `(tactic| (
  split
  · exact hb
  · rename_i hcnd
    simp only [Bool.not_eq_true, Bool.or_eq_false_iff] at hcnd
    obtain ⟨-, h5⟩ := hcnd
    have hr : agentWaitReady b.1.s b.2 = true := by simpa using h5
    obtain ⟨j, hj⟩ := agentWaitReady_running hr
    rw [hb] at hj
    exact absurd hj (hc.getD_not_running j)))

theorem agentAvailable_tasks (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hc : Calm s.tasks) : (agentAvailable s at_ g point).1.tasks = s.tasks := by
  unfold agentAvailable
  split
  · rfl
  · simp only [Id.run_bind, Rows.id_bind, Rows.id_pure, Rows.id_run]
    split
    · split
      · refine Workflow.forIn_inv (fun b : Stepping × Nat => b.1.s.tasks = s.tasks) rfl ?_
        intro _ _ b hb
        vdi_moot
      · refine Workflow.forIn_inv (fun b : Stepping × Nat => b.1.s.tasks = s.tasks)
          (Workflow.forIn_inv (fun b : Stepping × Nat => b.1.s.tasks = s.tasks) rfl ?_) ?_
        · intro _ _ b hb
          vdi_moot
        · intro _ _ b hb
          vdi_release
    · split
      · rfl
      · refine Workflow.forIn_inv (fun b : Stepping × Nat => b.1.s.tasks = s.tasks) rfl ?_
        intro _ _ b hb
        vdi_release

theorem awaitAgent_tasks (s : State) (at_ : Core.Time) (start : Owe) (hc : Calm s.tasks) :
    (awaitAgent s at_ start).1.tasks = s.tasks := by
  unfold awaitAgent
  simp only [Id.run_bind, Rows.id_bind, Rows.id_pure, Rows.id_run]
  split
  · rfl
  split
  · rfl
  rename_i hg
  exfalso
  simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not,
    Bool.not_eq_false] at hg
  exact hc.getD_not_running _ hg.1.1.1.2

/-! ### The settle's last pass -/

theorem inputTail_others (L : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex L.s.tasks id).1 = k) (hk : k < L.s.tasks.length)
    (hid : (L.s.tasks.getD k default).id = id) (hin : input.id = id) :
    (Rows.inputTail L id input why carried).s.tasks.map (·.id) = L.s.tasks.map (·.id) ∧
      ∀ j, j ≠ k → (Rows.inputTail L id input why carried).s.tasks.getD j default = L.s.tasks.getD j default := by
  let st1 : Stepping := { L with s.tasks := putTask L.s.tasks k input }
  have hids : st1.s.tasks.map (·.id) = L.s.tasks.map (·.id) := SettleFrame.map_id_set (by rw [hid, hin])
  have hidx : (taskIndex st1.s.tasks input.id).1 = k := by rw [Rows.taskIndex_of_ids _ hids, hin, hkk]
  have hget : st1.s.tasks.getD k default = input := by
    show (putTask L.s.tasks k input).getD k default = input
    simp [putTask, List.getD_eq_getElem?_getD, hk]
  have hkey : Rows.key input = Rows.key (st1.s.tasks.getD (taskIndex st1.s.tasks input.id).1 default) := by
    rw [hidx, hget]
  have hframe := Rows.enter_frame st1 input true carried "" default hkey
  rw [hidx] at hframe
  let st2 := enter st1 input true carried "" default
  let st3 : Stepping := { st2 with effects := oweFailedFrom st2.effects st1.effects.length id why }
  let l := (st3.effects.drop st1.effects.length).reverse
  let f : Effect → Stepping → Id (ForInStep Stepping) := fun e r =>
    if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) = true then
      if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
      else pure (ForInStep.done r)
    else pure (ForInStep.yield r)
  have hout : Rows.inputTail L id input why carried = Id.run (forIn l st3 f) := by
    simp only [Rows.inputTail, Id.run_bind, Rows.id_pure, Rows.id_run, Rows.id_bind, hkk]
    rfl
  have hXt : (Id.run (forIn l st3 f)).s.tasks = st3.s.tasks :=
    Rows.forIn_inv (β := Stepping) l st3 f (fun r => r.s.tasks = st3.s.tasks) rfl (fun e r hr => by
      simp only [f]
      split
      · split
        · exact (Rows.setAgentWaitFailure_tasks r e.id why).1.trans hr
        · exact hr
      · exact hr)
  rw [hout, hXt]
  refine ⟨hframe.ids.trans hids, fun j hj => ?_⟩
  rw [hframe.2.1 j hj]
  show (putTask L.s.tasks k input).getD j default = _
  simp [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]

theorem returnInput_others (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (hf : (taskIndex st.s.tasks id).2 = true) :
    (returnInput st id place why carried).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      ∀ j, j ≠ (taskIndex st.s.tasks id).1 →
        (returnInput st id place why carried).s.tasks.getD j default = st.s.tasks.getD j default := by
  rw [Rows.returnInput_eq]
  dsimp only
  have hL := SettleFrame.leftFrom_tasks st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place
  generalize leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place = L at hL
  have hk := SettleFrame.taskIndex_bound hf
  have hid := SettleFrame.taskIndex_found hf
  have h := inputTail_others L id
    { st.s.tasks.getD (taskIndex st.s.tasks id).1 default with
      «at» := place, state := TaskRunning, wait := "",
      pass := (st.s.tasks.getD (taskIndex st.s.tasks id).1 default).pass + 1 }
    why carried (taskIndex st.s.tasks id).1 (by rw [hL]) (by rw [hL]; exact hk) (by rw [hL]; exact hid) hid
  rw [hL] at h
  exact h

/-- The loop of the settle's last pass from `st` at `x`: the ids kept, and each task finished in `st` as `inputDone`
reads it (a verifying wait may be written on it). -/
abbrev RL (st x : Stepping) : Prop :=
  x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ∀ j, inputDone (st.s.tasks.getD j default) = true →
      finKey (x.s.tasks.getD j default) = finKey (st.s.tasks.getD j default)

theorem RL.verifying {st x : Stepping} (h : RL st x) (hc : Calm st.s.tasks) :
    (x.s.tasks.any fun t => t.state == TaskVerifying) = true := by
  obtain ⟨v, hv, hvs⟩ := hc.2
  obtain ⟨i, hi, rfl⟩ := mem_getD' hv
  have hd : inputDone (st.s.tasks.getD i default) = true := by
    unfold inputDone isDone
    rw [hvs]
    simp
  have he := finKey_state (h.2 i hd)
  have hl : x.s.tasks.length = st.s.tasks.length := SettleFrame.length_of_ids h.1
  exact List.any_eq_true.mpr ⟨_, getD_mem' (by omega : i < x.s.tasks.length),
    by rw [he, hvs]; exact beq_self_eq_true _⟩

theorem RL.mono {st x : Stepping} (h : RL st x) : Mono st.s.tasks x.s.tasks :=
  ⟨SettleFrame.length_of_ids h.1, fun j hj => by rw [inputDone_finKey (h.2 j hj)]; exact hj⟩

theorem returnsLacking_inputDone {s : State} {t : Task} (h : returnsLacking s t = true)
    (hr : t.state ≠ TaskRunning) : inputDone t = false := by
  unfold returnsLacking at h
  simp only [Bool.and_eq_true, Bool.not_eq_true', Bool.or_eq_true, beq_iff_eq] at h
  obtain ⟨⟨⟨⟨-, -⟩, hom⟩, hst⟩, -⟩ := h
  rcases hst with hp | ⟨⟨hrun, -⟩, -⟩
  · simp only [inputDone, isDone, standsOnMain, hom, hp, Bool.and_false, Bool.or_false]
    decide
  · exact absurd hrun hr

theorem val_pure_yield (x : Stepping) :
    Rows.ForInStep.val (pure (ForInStep.yield x) : Id (ForInStep Stepping)) = x := rfl

theorem val_yield (x : Stepping) : Rows.ForInStep.val (ForInStep.yield x) = x := rfl

theorem returnLacking_mono (st : Stepping) (hc : Calm st.s.tasks) (hN : (st.s.tasks.map (·.id)).Nodup) :
    Mono st.s.tasks (returnLacking st).s.tasks := by
  unfold returnLacking
  simp only [Id.run_bind, Rows.id_bind, Rows.id_pure, Rows.id_run]
  split
  · exact Mono.refl _
  · refine RL.mono (Rows.forIn_inv_mem _ _ _ (RL st) ⟨rfl, fun _ _ => rfl⟩ ?_)
    intro t ht b hb
    have hv := hb.verifying hc
    obtain ⟨i, hi, hti⟩ := mem_getD' ht
    have hidx : taskIndex b.s.tasks t.id = (i, true) := by
      rw [Rows.taskIndex_of_ids _ hb.1, ← hti]
      exact SettleFrame.taskIndex_nodup hN hi
    split
    all_goals try simp only [val_pure_yield, val_yield]
    · rename_i hr
      have hrl : returnsLacking st.s t = true := by
        simp only [Bool.and_eq_true] at hr
        exact hr.1
      have hdone : inputDone (st.s.tasks.getD i default) = false := by
        rw [hti]; exact returnsLacking_inputDone hrl (hc.not_running ht)
      obtain ⟨hids, hoth⟩ := returnInput_others b t.id
        (lastImplementation (b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default))
        (lackingWhy st.s t (b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default)) default (by rw [hidx])
      refine And.intro (hids.trans hb.1) (fun j hj => ?_)
      have hji : j ≠ i := by
        rintro rfl
        rw [hdone] at hj
        exact absurd hj (by decide)
      rw [hoth j (by rw [hidx]; exact hji)]
      exact hb.2 j hj
    · split
      · rcases SettleAttest.rejoin_of_verifying _ _ hv with e | e <;> rw [e]
        · exact hb
        · exact ⟨(RejoinVerifyingFrame.waitVerifying_ids _ _).trans hb.1,
            fun j hj => (finKey_waitVerifying _ _ j).trans (hb.2 j hj)⟩
      · exact hb

theorem joinCarried_map {β : Type} (B : Stepping) (f : Task → β) (hf : ∀ t, f (SettleKeeps.joinedTask t) = f t) :
    (joinCarried B).s.tasks.map f = B.s.tasks.map f := by
  obtain ⟨h1, h2⟩ := SettleKeeps.joinedAgain_joinCarried B
  cases hl : B.s.lingers
  · rw [h2 hl]
    show (B.s.tasks.map SettleKeeps.joinedTask).map f = _
    rw [List.map_map]
    exact List.map_congr_left (fun t _ => hf t)
  · rw [h1 hl]

theorem settle_mono (s : State) (at_ : Core.Time) (hc : Calm s.tasks) (hN : (s.tasks.map (·.id)).Nodup) :
    Mono s.tasks (settle s at_).1.tasks := by
  show Mono s.tasks (returnLacking (joinCarried (releaseHeldRetro (endOverRuns
    (settleAttestations { s, effects := [], «at» := at_ }) none)))).s.tasks
  have hW := settle_calm { s, effects := [], «at» := at_ } hc
  generalize settleAttestations { s, effects := [], «at» := at_ } = A at hW ⊢
  have hcA : Calm A.s.tasks := calm_wholeV hW hc
  have hNA : (A.s.tasks.map (·.id)).Nodup := by rw [hW.1]; exact hN
  have hB : (endOverRuns A none).s.tasks = A.s.tasks := endOverRuns_tasks A none
  generalize endOverRuns A none = B at hB ⊢
  rw [ProgressSettle.releaseHeldRetro_unheld B (fun t ht => by
    rw [hB] at ht
    rcases hcA.1 t ht with h | h | h <;> rw [h] <;> decide)]
  have hD := joinCarried_map B finKey (fun t => by unfold SettleKeeps.joinedTask; split <;> rfl)
  have hDi := joinCarried_map B (·.id) (fun t => by unfold SettleKeeps.joinedTask; split <;> rfl)
  have hcB : Calm B.s.tasks := by rw [hB]; exact hcA
  have hNB : (B.s.tasks.map (·.id)).Nodup := by rw [hB]; exact hNA
  have hcD := calm_of_finKey hD hcB
  have hND : ((joinCarried B).s.tasks.map (·.id)).Nodup := by rw [hDi]; exact hNB
  refine (mono_wholeV hW).trans ?_
  rw [← hB]
  exact (mono_of_finKey hD).trans (returnLacking_mono _ hcD hND)

/-! ### Every event -/

theorem calm_of_inv {s : State} (hI : Inv s) (hv : ∃ v ∈ s.tasks, v.state = TaskVerifying)
    (hN : NoRunWhileVerifying s) : Calm s.tasks := by
  obtain ⟨v, hvm, hvs⟩ := hv
  refine ⟨fun t ht => ?_, v, hvm, hvs⟩
  have hC : Carried s t := (hI.2.2.1 t ht).2.2 (by simp)
  rcases hC.1 with h | h | h | h
  · exact absurd h (hN v hvm hvs t ht)
  · exact Or.inl h
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr h)

/-- **Case 2.** While a task verifies and no task runs, no core step takes a task out of `inputDone`: the step keeps
the count of tasks, and each task finished before it is finished after it. -/
theorem inputDone_kept (s : State) (e : Event) (hI : Inv s) (hv : ∃ v ∈ s.tasks, v.state = TaskVerifying)
    (hN : NoRunWhileVerifying s) :
    (step s e).1.tasks.length = s.tasks.length ∧
      ∀ i, inputDone (s.tasks.getD i default) = true → inputDone ((step s e).1.tasks.getD i default) = true := by
  have hc := calm_of_inv hI hv hN
  have hnd : (s.tasks.map (·.id)).Nodup := hI.1.1.1
  show Mono s.tasks (step s e).1.tasks
  unfold step
  split
  · exact report_mono s _ _ hc
  split
  · exact Mono.of_eq (Rows.closeOwed_tasks _ _ _)
  split
  · exact pullRequest_mono s _ _ hc hnd
  split
  · exact Mono.of_eq (agentAvailable_tasks s _ _ _ hc)
  split
  · exact Mono.of_eq (awaitAgent_tasks s _ _ hc)
  split
  · exact settle_mono s _ hc hnd
  split
  · exact Mono.of_eq (endOverRuns_tasks _ _)
  split
  · exact Mono.of_eq (agentAvailable_tasks s _ _ _ hc)
  · exact Mono.refl _

/-! ### The planted fault and a witness -/

/-- `rejoinAttester` without its first guard: it rejoins while a task verifies. -/
def rejoinAttesterNoGuard (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return st
  let «from» := standing t
  st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  t := { t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1, joinAttempt := t.joinAttempt + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := clearRejoinedRound st t place step
  st := (emit st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }).2
  return st

/-- `settlePass` with the rejoin of `rejoinAttesterNoGuard`. -/
def settlePassNoGuard (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        (!joinedCurrent settled.tasks t || t.state == TaskPassed && ownEvidenceStale settled t) && t.«at» != 0 then
      st := rejoinAttesterNoGuard st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t || ownEvidenceStale settled t) then
      st := rejoinAttesterNoGuard st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
          (!row.decision.person || row.commit != "" || row.record != "")) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-- `m` verifies on an attesting line, its merge taken. -/
def vdVerifying (needs : List String) : Task := { vsMA 2 PullRequestMerged with state := TaskVerifying, needs }

/-- `k` attests `i`, passed with its work on main, its own evidence missing: stale. -/
def fK : Task :=
  { (default : Task) with
    id := "k", line := [vsAttest], «at» := 2, state := TaskPassed, needs := ["i"], passedHead := "k1",
    joinedHead := "k1", joinedInputs := [{ key := "i", head := "i2" }], passedHeadOnMain := true }

def cxF : State := vsIssue true [vsI, fK, vdVerifying ["k"]] [] []

def fRank (id : String) : Nat := if id == "m" then 2 else if id == "k" then 1 else 0

theorem cxF_inv : Inv cxF := by
  refine ⟨⟨?_, ?_, ?_, ⟨fRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

def settleEv : Event := NewSettle 400

/-- The real pass keeps `k`, passed on main, finished while `m` verifies; the planted pass rejoins it, running. -/
theorem planted_rejoin :
    Inv cxF ∧ NoRunWhileVerifying cxF ∧ Calm cxF.tasks ∧ inputDone (cxF.tasks.getD 1 default) = true ∧
      ((settlePass { s := cxF, effects := [], «at» := 0 }).s.tasks.getD 1 default).state = TaskPassed ∧
      inputDone ((settlePass { s := cxF, effects := [], «at» := 0 }).s.tasks.getD 1 default) = true ∧
      ((settlePassNoGuard { s := cxF, effects := [], «at» := 0 }).s.tasks.getD 1 default).state = TaskRunning ∧
      inputDone ((settlePassNoGuard { s := cxF, effects := [], «at» := 0 }).s.tasks.getD 1 default) = false :=
  ⟨cxF_inv, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-- The control: the copy's pass keeps every finished task finished from a calm stepping. -/
theorem pass_keeps : ∀ st : Stepping, Calm st.s.tasks → Mono st.s.tasks (settlePass st).s.tasks :=
  fun st hc => mono_wholeV (settlePass_calm st hc)

/-- The planted pass does not. -/
theorem planted_refuted : ¬ ∀ st : Stepping, Calm st.s.tasks → Mono st.s.tasks (settlePassNoGuard st).s.tasks := by
  intro h
  obtain ⟨-, -, hc, hd, -, -, -, hn⟩ := planted_rejoin
  have := (h { s := cxF, effects := [], «at» := 0 } hc).2 1 hd
  rw [hn] at this
  exact absurd this (by decide)

/-- A state where `inputDone_kept`'s premises hold, and the settle keeps every task's `inputDone`. -/
theorem kept_witness :
    Inv cxF ∧ (∃ v ∈ cxF.tasks, v.state = TaskVerifying) ∧ NoRunWhileVerifying cxF ∧
      (step cxF settleEv).1.tasks.map inputDone = cxF.tasks.map inputDone ∧
      cxF.tasks.map inputDone = [true, true, true] :=
  ⟨cxF_inv, ⟨_, List.mem_cons_of_mem _ (List.mem_cons_of_mem _ List.mem_cons_self), rfl⟩, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-! ## `VerifyingDoneInputs` is not kept -/

/-- `k` attests `a` and is done; its pass of `a` at `a1`, read at `k1`, is current. -/
def vdK : Task :=
  { (default : Task) with
    id := "k", line := [vsAttest], «at» := 2, state := TaskDone, needs := ["a"], passedHead := "k1",
    joinedHead := "k1", joinedInputs := [{ key := "a", head := "a1" }] }

def passOf (task attester head read : String) : Attestation :=
  { (default : Attestation) with
    task, attester, position := 1, verdict := VerdictPass, sourceHead := head, readHead := read }

def aRun : Run :=
  { (default : Run) with task := "a", place := 1, role := Implementer, claim := "LEG-7/impl-a", entry := 2, given := true }

def vdRank (id : String) : Nat := if id == "m" || id == "k" then 2 else if id == "a" then 1 else 0

/-- `m` stands at its merge, its own pull request open; `a` passed, not on main; `k`, done, attests `a`. -/
def cx1 : State :=
  { vsIssue true [vsI, vsMA 2 PullRequestOpen, vsAPassed, vdK] [vsRun 1 1, aRun] [] with
    pullRequest := vsPullAt PullRequestOpen, evidence := [passOf "a" "k" "a1" "k1"] }

def mid1 : State := mergedPull cx1

def post1 : State := taken mid1 1

def fact1 : State := factOf step cx1 (mergeActs cx1 1) 400 [] []

theorem cx1_inv : Inv cx1 := by
  refine ⟨⟨?_, ?_, ?_, ⟨vdRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem mid1_inv : InvAt [("m", 2)] mid1 := by
  refine ⟨⟨?_, ?_, ?_, ⟨vdRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem cx1_merge : EngineWrite cx1 mid1 [("m", 2)] [] := by
  have h := mergedPull_write cx1 (by unfold GitHubWrite; decide +kernel)
  rwa [show mergeTakes cx1 (mergedTasks cx1) = [("m", 2)] by decide +kernel] at h

theorem cx1_fact : FactActs step 400 [] [] cx1 [] (mergeActs cx1 1) := by
  refine actsOK_write trivial cx1_merge ?_ ?_ ?_ ?_
  · refine ⟨?_, ?_, ?_, ⟨vdRank, ?_⟩, ?_⟩ <;> vs_inv_decide
  · vs_inv_decide
  · vs_inv_decide
  refine actsOK_write trivial (taken_write mid1 1 (by decide +kernel)) ?_ ?_ ?_ ?_
  · refine ⟨?_, ?_, ?_, ⟨vdRank, ?_⟩, ?_⟩ <;> vs_inv_decide
  · vs_inv_decide
  · vs_inv_decide
  exact actsOK_nil (by decide +kernel) (closeOK_nil (by decide +kernel) (by decide +kernel))

/-- A person's merge of `m`'s own pull request, taken while `a`, an input of the done attester `k`, is passed off main:
before the take nothing verifies; after it `VerifyingDoneInputs` fails, `k`'s evidence current, every other task done
or passed; and the whole fact ends there too. -/
theorem merge_beside_done_attester :
    cx1.attests = true ∧ Inv cx1 ∧ NoRunWhileVerifying cx1 ∧ VerifyingDoneInputs cx1 ∧
      EngineWrite cx1 mid1 [("m", 2)] [] ∧ InvAt [("m", 2)] mid1 ∧ NoRunWhileVerifying mid1 ∧
      VerifyingDoneInputs mid1 ∧ EngineWrite mid1 post1 [] [("m", 2)] ∧
      (post1.tasks.getD 1 default).state = TaskVerifying ∧ (post1.tasks.getD 2 default).state = TaskPassed ∧
      onMain (post1.tasks.getD 2 default) = false ∧ (post1.tasks.getD 3 default).state = TaskDone ∧
      ownEvidenceStale post1 (post1.tasks.getD 3 default) = false ∧ VerifyingAllFinished post1 ∧
      ¬ VerifyingDoneInputs post1 ∧ FactActs step 400 [] [] cx1 [] (mergeActs cx1 1) ∧ ¬ VerifyingDoneInputs fact1 :=
  ⟨rfl, cx1_inv, by decide +kernel, by decide +kernel, cx1_merge, mid1_inv, by decide +kernel, by decide +kernel,
    taken_write mid1 1 (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, cx1_fact, by decide +kernel⟩

/-- No write of the engine is bound to keep `VerifyingDoneInputs`, from a state where no task runs while a task
verifies. -/
theorem not_kept_write :
    ¬ ∀ (s s' : State) (P Q R : List (String × Int64)), InvAt P s → EngineWrite s s' Q R → NoRunWhileVerifying s →
      VerifyingDoneInputs s → VerifyingDoneInputs s' := by
  intro h
  obtain ⟨-, -, -, -, -, hI, hN, hV, hW, -, -, -, -, -, -, hB, -, -⟩ := merge_beside_done_attester
  exact hB (h _ _ _ _ _ hI hW hN hV)

def settleEv2 : Event := NewSettle 410

def c2Y : Task :=
  { (default : Task) with
    id := "y", line := [vsImpl "LEG-7/impl-y"], «at» := 1, state := TaskPassed, passedHead := "y1", joinedHead := "y1" }

def c2N : Task :=
  { (default : Task) with
    id := "n", line := [{ vsAttest with claim := "LEG-7/reviewer-n" }], «at» := 2, state := TaskPassed,
    needs := ["y"], passedHead := "n1", joinedHead := "n1", joinedInputs := [{ key := "y", head := "y1" }],
    passedHeadOnMain := true }

def c2K : Task :=
  { (default : Task) with
    id := "k", line := [vsAttest], «at» := 2, state := TaskPassed, needs := ["n"], passedHead := "k1",
    joinedHead := "k1",
    joinedInputs := [{ key := "attestation:y:n:1", head := "n1" }, { key := "head:k", head := "k1" },
      { key := "n", head := "n1" }, { key := "y", head := "y1" }],
    readComparedKnown := true,
    readCompared := [{ key := "attestation:y:n:1", head := "n1" }, { key := "n", head := "n1" },
      { key := "y", head := "y1" }] }

def c2Run : Run :=
  { (default : Run) with task := "y", place := 1, role := Implementer, claim := "LEG-7/impl-y", entry := 1, given := true }

/-- `m` verifies; `y` passed off main; `n`, an attester on main, needs `y`; `k`, ready to finish, needs `n`. -/
def cx2 : State :=
  { vsIssue true [c2Y, c2N, c2K, vdVerifying ["k"]] [c2Run] [] with
    evidence := [passOf "y" "k" "y1" "k1", passOf "y" "n" "y1" "n1"] }

def c2Rank (id : String) : Nat :=
  if id == "m" then 3 else if id == "k" then 2 else if id == "n" then 1 else 0

theorem cx2_inv : Inv cx2 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c2Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

def post2 : State := (step cx2 settleEv2).1

/-- While `m` verifies and no task runs, the settle's finish makes `k` done whose input `y`, reached through `n`, is
passed off main. -/
theorem finish_breaks :
    Inv cx2 ∧ EventOK cx2 settleEv2 ∧ NoRunWhileVerifying cx2 ∧ VerifyingAllFinished cx2 ∧ VerifyingDoneInputs cx2 ∧
      (post2.tasks.getD 3 default).state = TaskVerifying ∧ (post2.tasks.getD 2 default).state = TaskDone ∧
      (post2.tasks.getD 0 default).state = TaskPassed ∧ onMain (post2.tasks.getD 0 default) = false ∧
      NoRunWhileVerifying post2 ∧ VerifyingAllFinished post2 ∧ ¬ VerifyingDoneInputs post2 :=
  ⟨cx2_inv, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-! ## `VerifyingAttestersFresh` and `VerifyingGuardIdle` are not kept -/

def c3X : Task :=
  { (default : Task) with
    id := "x", line := [vsImpl "LEG-7/impl-x"], «at» := 1, state := TaskPassed, passedHead := "x1", joinedHead := "x1" }

def c3K : Task :=
  { (default : Task) with
    id := "k", line := [vsAttest], «at» := 2, state := TaskDone, needs := ["x"], passedHead := "k1",
    joinedHead := "k1", joinedInputs := [{ key := "x", head := "x1" }] }

def c3Row : Row :=
  { (default : Row) with
    task := "x", place := 1, role := Implementer, claim := "LEG-7/impl-x", commit := "x2", record := "rec-x2",
    completed := 150 }

/-- `m` verifies; `x` passed off main at `x1`, its implementer's row at `x2`; `k`, done, fresh at `x1`. -/
def cx3 : State :=
  { vsIssue true [c3X, c3K, vdVerifying ["k"]] [] [] with evidence := [passOf "x" "k" "x1" "k1"], rows := [c3Row] }

def c3Event : Event :=
  NewPullRequest 400
    { task := "x", own := true, tells := false,
      pullRequest := { (default : PullRequest) with
        state := PullRequestMerged, head := "x2", repo := "o/r", number := 33, task := "x" } }

def c3Rank (id : String) : Nat := if id == "m" then 2 else if id == "k" then 1 else 0

theorem cx3_inv : Inv cx3 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c3Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

def post3 : State := (step cx3 c3Event).1

/-- x's own pull request event moves x, passed, on again at its row's commit `x2`: `k` stands stale while `m` verifies
and no task runs. -/
theorem pull_repass_breaks :
    Inv cx3 ∧ EventOK cx3 c3Event ∧ VerifyingAllFinished cx3 ∧ VerifyingAttestersFresh cx3 ∧
      VerifyingGuardIdle cx3 ∧ (settlePassDone { s := cx3, effects := [], «at» := 0 }).s = cx3 ∧
      (settlePassDone { s := cx3, effects := [], «at» := 0 }).effects.length = 0 ∧
      (post3.tasks.getD 0 default).state = TaskPassed ∧ (post3.tasks.getD 0 default).passedHead = "x2" ∧
      (post3.tasks.getD 2 default).state = TaskVerifying ∧ VerifyingAllFinished post3 ∧
      ownEvidenceStale post3 (post3.tasks.getD 1 default) = true ∧
      (joinInputs post3.tasks (post3.tasks.getD 1 default)).2 = true ∧
      ¬ VerifyingAttestersFresh post3 ∧ ¬ VerifyingGuardIdle post3 :=
  ⟨cx3_inv, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel⟩

def c4X : Task := { c3X with passedHead := "x2", joinedHead := "x2" }

def c4Z : Task :=
  { (default : Task) with
    id := "z", line := [vsImpl "LEG-7/impl-z"], «at» := 1, state := TaskRunning, passedHead := "z1", joinedHead := "z1" }

def c4K : Task :=
  { (default : Task) with
    id := "k", line := [vsAttest], «at» := 2, state := TaskDone, needs := ["x", "z"], passedHead := "k1",
    joinedHead := "k1", joinedInputs := [{ key := "x", head := "x1" }, { key := "z", head := "z1" }] }

def c4ZRun : Run :=
  { (default : Run) with task := "z", place := 1, role := Implementer, claim := "LEG-7/impl-z", entry := 3, given := true }

def c4ZOpen : OpenRun :=
  { (default : OpenRun) with
    generation := 3, task := "z", place := 1, role := Implementer, claim := "LEG-7/impl-z", entry := 3 }

/-- `m` stands at its merge, its own pull request open; `k`, done, is stale on `x`, and its other input `z` runs, so
its rerun waits for its join. -/
def cx4 : State :=
  { vsIssue true [c4X, c4Z, c4K, { vsMA 2 PullRequestOpen with needs := ["k"] }] [vsRun 1 1, c4ZRun] [c4ZOpen] with
    pullRequest := vsPullAt PullRequestOpen, evidence := [passOf "x" "k" "x1" "k1", passOf "z" "k" "z1" "k1"] }

def mid4 : State := mergedPull cx4

def post4 : State := taken mid4 3

theorem cx4_inv : Inv cx4 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c3Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem mid4_inv : InvAt [("m", 2)] mid4 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c3Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem cx4_merge : EngineWrite cx4 mid4 [("m", 2)] [] := by
  have h := mergedPull_write cx4 (by unfold GitHubWrite; decide +kernel)
  rwa [show mergeTakes cx4 (mergedTasks cx4) = [("m", 2)] by decide +kernel] at h

/-- A person's merge taken beside the running `z`: `m` verifies, `k` stale. The adapter does not keep that issue
verifying (`VerifyingAllFinished` fails after the take), so it is excluded on the state after, not before. -/
theorem merge_beside_running :
    Inv cx4 ∧ VerifyingAttestersFresh cx4 ∧ (settlePassDone { s := cx4, effects := [], «at» := 0 }).s = cx4 ∧
      (settlePassDone { s := cx4, effects := [], «at» := 0 }).effects.length = 0 ∧
      EngineWrite cx4 mid4 [("m", 2)] [] ∧ InvAt [("m", 2)] mid4 ∧ EngineWrite mid4 post4 [] [("m", 2)] ∧
      (post4.tasks.getD 3 default).state = TaskVerifying ∧ (post4.tasks.getD 1 default).state = TaskRunning ∧
      ownEvidenceStale post4 (post4.tasks.getD 2 default) = true ∧ ¬ VerifyingAttestersFresh post4 ∧
      ¬ VerifyingAllFinished post4 :=
  ⟨cx4_inv, by decide +kernel, by decide +kernel, by decide +kernel, cx4_merge, mid4_inv,
    taken_write mid4 3 (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel⟩

def c5X : Task :=
  { c4Z with
    id := "x", line := [vsImpl "LEG-7/impl-x"], passedHead := "x1", joinedHead := "x1",
    pullState := PullRequestMerged, pullHead := "x9", pullRepo := "o/r", pullNumber := 33 }

def c5Run : Run := { c4ZRun with task := "x", claim := "LEG-7/impl-x" }

def c5Open : OpenRun := { c4ZOpen with task := "x", claim := "LEG-7/impl-x" }

/-- x's own pull request #33, merged to main at `x9`. -/
def c5Pull : PullRequest :=
  { (default : PullRequest) with state := PullRequestMerged, head := "x9", repo := "o/r", number := 33, task := "x" }

/-- `m` stands at its merge, its own pull request open; `x` runs its implementation step, its completion at `x2` held,
its own pull request merged to main at `x9`; `k`, done, fresh at `x1`. -/
def cx5 : State :=
  { vsIssue true [c5X, c3K, { vsMA 2 PullRequestOpen with needs := ["k"] }] [vsRun 1 1, c5Run] [c5Open] with
    pullRequest := c5Pull, evidence := [passOf "x" "k" "x1" "k1"], rows := [c3Row] }

def c5Event : Event := NewPullRequest 300 { task := "x", own := true, tells := false, pullRequest := c5Pull }

def mid5 : State := (step cx5 c5Event).1

def acts5 : List Act := .event c5Event :: mergeActs mid5 2

def fact5 : State := factOf step cx5 acts5 500 [] []

theorem cx5_inv : Inv cx5 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c3Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem mid5_inv : Inv mid5 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c3Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem mid5_merge : EngineWrite mid5 (mergedPull mid5) [("m", 2)] [] := by
  have h := mergedPull_write mid5 (by unfold GitHubWrite; decide +kernel)
  rwa [show mergeTakes mid5 (mergedTasks mid5) = [("m", 2)] by decide +kernel] at h

theorem mid5_merged_inv : InvAt [("m", 2)] (mergedPull mid5) := by
  refine ⟨⟨?_, ?_, ?_, ⟨c3Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

/-- x's own pull request event passes x at `x9` (`applyOnMain`) and does not settle, so `k` stands stale and its rerun is
due; a person's merge is then taken, `m` verifies, `k` stale. -/
theorem pull_then_merge :
    Inv cx5 ∧ EventOK cx5 c5Event ∧ GuardIdle cx5 ∧ (settlePassDone { s := cx5, effects := [], «at» := 0 }).s = cx5 ∧
      (settlePassDone { s := cx5, effects := [], «at» := 0 }).effects.length = 0 ∧
      Inv mid5 ∧ (mid5.tasks.getD 0 default).state = TaskPassed ∧ (mid5.tasks.getD 0 default).passedHead = "x9" ∧
      rerunsDone mid5 (mid5.tasks.getD 1 default) = true ∧ ¬ GuardIdle mid5 ∧
      EngineWrite mid5 (mergedPull mid5) [("m", 2)] [] ∧ InvAt [("m", 2)] (mergedPull mid5) ∧
      EngineWrite (mergedPull mid5) (taken (mergedPull mid5) 2) [] [("m", 2)] ∧
      ((taken (mergedPull mid5) 2).tasks.getD 2 default).state = TaskVerifying ∧
      VerifyingAllFinished (taken (mergedPull mid5) 2) ∧ ¬ VerifyingGuardIdle (taken (mergedPull mid5) 2) :=
  ⟨cx5_inv, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, mid5_inv, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, mid5_merge, mid5_merged_inv,
    taken_write (mergedPull mid5) 2 (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel⟩

theorem cx5_fact : FactActs step 500 [] [] cx5 [] acts5 := by
  refine actsOK_event trivial (by decide +kernel) (by decide +kernel) ?_
  refine actsOK_write trivial mid5_merge ?_ ?_ ?_ ?_
  · refine ⟨?_, ?_, ?_, ⟨c3Rank, ?_⟩, ?_⟩ <;> vs_inv_decide
  · vs_inv_decide
  · vs_inv_decide
  refine actsOK_write trivial (taken_write (mergedPull mid5) 2 (by decide +kernel)) ?_ ?_ ?_ ?_
  · refine ⟨?_, ?_, ?_, ⟨c3Rank, ?_⟩, ?_⟩ <;> vs_inv_decide
  · vs_inv_decide
  · vs_inv_decide
  exact actsOK_nil (by decide +kernel) (closeOK_nil (by decide +kernel) (by decide +kernel))

/-- The same as one fact: its acts are x's own pull request event and a person's merge, and its close's settle skips
`k`'s rerun while `m` verifies. The step-level statement's premise that the state before is a settle fixpoint has no
source after such an event. -/
theorem fact_pull_then_merge :
    Inv cx5 ∧ (∀ a ∈ cx5.evidence, a.verdict = VerdictPass → a.readHead ≠ "") ∧ GuardIdle cx5 ∧
      (settlePassDone { s := cx5, effects := [], «at» := 0 }).s = cx5 ∧ FactActs step 500 [] [] cx5 [] acts5 ∧
      (fact5.tasks.getD 2 default).state = TaskVerifying ∧ (fact5.tasks.getD 1 default).state = TaskDone ∧
      VerifyingAllFinished fact5 ∧ ¬ VerifyingGuardIdle fact5 :=
  ⟨cx5_inv, by decide +kernel, by decide +kernel, by decide +kernel, cx5_fact, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

def c6X : Task :=
  { c3X with joinedInputs := [{ key := "head:x", head := "x1" }], readComparedKnown := true, readCompared := [] }

def c6T : Task :=
  { (default : Task) with
    id := "t", line := [vsAttest], «at» := 2, state := TaskPassed, needs := ["x"], passedHead := "t1",
    joinedHead := "t1", joinedInputs := [{ key := "x", head := "x1" }] }

/-- `m` verifies; `x` passed off main, ready to finish; `t`, a passed attester of `x`, has no run in the generation and
no read of its head stands. -/
def cx6 : State := { vsIssue true [c6X, c6T, vdVerifying ["t"]] [] [] with evidence := [passOf "x" "t" "x1" "t1"] }

def c6Rank (id : String) : Nat := if id == "m" then 2 else if id == "t" then 1 else 0

theorem cx6_inv : Inv cx6 := by
  refine ⟨⟨?_, ?_, ?_, ⟨c6Rank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

def post6 : State := (step cx6 settleEv).1

def fact6 : State := factOf step cx6 [] 400 [] []

/-- The settle's finish makes `x` done, which leaves `t` unreadable (`rejoinsUnread`); while `m` verifies the settle
does not rejoin `t` but records that the verifying holds it. -/
theorem finish_unread :
    Inv cx6 ∧ EventOK cx6 settleEv ∧ (∀ a ∈ cx6.evidence, a.verdict = VerdictPass → a.readHead ≠ "") ∧
      VerifyingAllFinished cx6 ∧ VerifyingAttestersFresh cx6 ∧ VerifyingGuardIdle cx6 ∧
      rejoinsUnread cx6 (cx6.tasks.getD 1 default) = false ∧ joinedCurrent cx6.tasks (cx6.tasks.getD 1 default) = true ∧
      (post6.tasks.getD 0 default).state = TaskDone ∧ (post6.tasks.getD 1 default).state = TaskPassed ∧
      (post6.tasks.getD 2 default).state = TaskVerifying ∧ VerifyingAllFinished post6 ∧
      rejoinsUnread post6 (post6.tasks.getD 1 default) = true ∧ (post6.tasks.getD 1 default).wait = WaitVerifying :=
  ⟨cx6_inv, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

theorem cx6_fact : FactActs step 400 [] [] cx6 [] [] :=
  actsOK_nil rfl (closeOK_nil (by decide +kernel) (by decide +kernel))

/-- The same as one fact with no acts: its close's settle leaves `t` unread, waiting for the verifying of `m`. -/
theorem fact_finish_unread :
    Inv cx6 ∧ (∀ a ∈ cx6.evidence, a.verdict = VerdictPass → a.readHead ≠ "") ∧ VerifyingAllFinished cx6 ∧
      VerifyingGuardIdle cx6 ∧ FactActs step 400 [] [] cx6 [] [] ∧
      (fact6.tasks.getD 1 default).state = TaskPassed ∧ rejoinsUnread fact6 (fact6.tasks.getD 1 default) = true ∧
      VerifyingAllFinished fact6 ∧ (fact6.tasks.getD 1 default).wait = WaitVerifying :=
  ⟨cx6_inv, by decide +kernel, by decide +kernel, by decide +kernel, cx6_fact, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-! ## `VerifyingStill` over the core step

`VerifyingStill` (`VerifyingStill.lean`) holds while no task verifies, and while one does it says every task is
finished (`inputDone`). The settle's last pass cannot break it: `returnsLacking` returns only a task that is not
finished (`returnsLacking_inputDone`: not on main, and passed or running), and while `VerifyingStill` holds beside a
verifier no such task stands. The Go red Job daemon-go-prr7x (a passed task returned while a task verifies) starts from
a state outside `VerifyingStill`, after an engine's take (`VerifyingStill.merge_beside_passed`), where VerifyReturns'
shared verifying predicate applies.

- `verifyingStill_step_verifying`: where a task verifies before the step, every core step keeps it
  (`inputDone_kept`: every task is finished, so none runs).
- `verifyingStill_step_other`: every core step of a kind other than a report, a pull request event or a settle keeps
  it under `Inv` and `EventOK`. An agent's release takes no merge (`Progress.Close.Inv2`: only a task that waits for its
  agent at a merge could, and no held start is a merge's, `Progress.Writes.heldStart_phase`); a start the engine hands
  the core is no merge's (`StartMatches`).

- `moveOn_fine`: on a plan that attests, a move of a running or passed task at a step of a line of `LineShape`, from a
  stepping where no task verifies, leaves no task verifying or every task finished: a move into the merge leaves the
  last step, where `passAttested` reads the gate (`passGate_open`), and the merge's take writes only the moving task.

`VerifyingStillStep.lean` proves the report, the pull request event and the settle as whole steps, and states
`verifyingStill_step`. -/

/-- The shape of a line on a plan that attests: no place is a retro, and the place before a merge is a step place
inside the line, of a line that merges. That a merge is the line's last place is the loader's contract
(`DoneKept.MergeContract.last`). -/
def LineShape (t : Task) : Prop :=
  (∀ p : Int64, (stepAt t p).1.phase ≠ Retro) ∧
    ∀ p : Int64, (stepAt t p).2 = true → (stepAt t (p + 1)).2 = true → (stepAt t (p + 1)).1.phase = Merging →
      isStepPlace t p = true ∧ p < Int64.ofNat t.line.length ∧ merges t = true

/-- On a plan that attests, each line has the shape `LineShape` states: a task that merges walks its steps, then its
merge, the retro beside the merge, where its run's first phase starts, and no line holds a retro
(`corerun/workflowcore/line.go:13-16, 38-41`, `linesOf`, at the Go WIP 84bd9d216b56; `record/run_retro.go:73-93,
134-152`, `MarkRunStarted` with `besideMerge`). Go tests (`corerun/workflowcore/step_place_contract_test.go`,
infra-6532/g1-se-go-wip at 0505b703745d, green off-box in Job stepplace-green, its planted mutations red in Jobs
stepplace-mutx and stepplace-muty): `TestOnAnAttestingPlanNoLineHoldsARetro`, the line builder, loads eight plan
shapes on attesting runs and checks, for every state that attests, that no line step is a retro and that a merge after
the first place follows a step place (`isStepPlace`); `TestALoadedAttestationWaitStandsAtAStepPlace` checks the
loader's side, that each wait for attestation it loads from rows a writer writes stands at a step place. -/
def AttestingLinesNoRetro (s : State) : Prop :=
  s.attests = true → ∀ t ∈ s.tasks, LineShape t

/-- `LineShape` reads the line alone. -/
theorem lineShape_congr {a b : Task} (h : a.line = b.line) (hb : LineShape b) : LineShape a := by
  have hs : ∀ p, stepAt a p = stepAt b p := Rows.stepAt_congr h
  have hm : merges a = merges b := by unfold merges; rw [h]
  have hi : ∀ p, isStepPlace a p = isStepPlace b p := fun p => by unfold isStepPlace; rw [hs p]
  refine ⟨fun p => by rw [hs p]; exact hb.1 p, fun p h1 h2 h3 => ?_⟩
  rw [hs p] at h1
  rw [hs (p + 1)] at h2 h3
  obtain ⟨e1, e2, e3⟩ := hb.2 p h1 h2 h3
  exact ⟨by rw [hi p]; exact e1, by rw [h]; exact e2, by rw [hm]; exact e3⟩

/-- No task of `l` verifies. -/
def NoVer (l : List Task) : Prop := ∀ t ∈ l, t.state ≠ TaskVerifying

theorem still_of_noVer {s : State} (h : NoVer s.tasks) : VerifyingStill s :=
  fun v hv hvs => absurd hvs (h v hv)

theorem noVer_of_eq {a b : List Task} (h : b = a) (ha : NoVer a) : NoVer b := h ▸ ha

theorem noVer_put {l : List Task} {i : Nat} {x : Task} (h : NoVer l) (hx : x.state ≠ TaskVerifying) :
    NoVer (putTask l i x) := by
  intro t ht
  rcases List.mem_or_eq_of_mem_set ht with ht | rfl
  · exact h t ht
  · exact hx

theorem noVer_getD {l : List Task} (h : NoVer l) (i : Nat) : (l.getD i default).state ≠ TaskVerifying := by
  by_cases hi : i < l.length
  · exact h _ (getD_mem' hi)
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
    decide

theorem noVer_whole {a b : Stepping} (h : SettleFrame.Whole a b) (h0 : NoVer a.s.tasks) : NoVer b.s.tasks := by
  intro t ht hv
  obtain ⟨i, -, rfl⟩ := mem_getD' ht
  rcases h.2 i with he | ⟨-, he⟩
  · rw [he] at hv
    exact noVer_getD h0 i hv
  · rw [he] at hv
    exact (by decide : TaskDone ≠ TaskVerifying) hv

theorem noVer_waitAttestation {st : Stepping} {j : Nat} (h0 : NoVer st.s.tasks) :
    NoVer (waitAttestation st j).s.tasks := by
  unfold waitAttestation
  dsimp only
  split
  · refine noVer_put ?_ (noVer_getD h0 j)
    rw [(SettleFrame.same_forgetRunningAgent _ _).1, (SettleFrame.same_mootOwed _ _ _).1]
    exact h0
  · exact h0

/-- `passAttested`'s gate writes no verifying task. -/
theorem passGate_noVer {st : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h0 : NoVer st.s.tasks)
    (ht : t.state ≠ TaskVerifying) : NoVer (SettleFrame.passGate st j ls t ch).2.s.tasks := by
  have h1 : NoVer ({ st with s.tasks := putTask st.s.tasks j t } : Stepping).s.tasks := noVer_put h0 ht
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks j t } j
  rw [SettleFrame.passGate_eq]
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = R at hW ⊢
  have hR := noVer_whole hW h1
  split
  · split
    · exact noVer_waitAttestation hR
    · split
      · exact noVer_put hR (noVer_getD hR j)
      · exact hR
  · split
    · exact noVer_put h0 ht
    · exact h0

/-- Where `passAttested`'s gate is read and lets the task at `j` through, every other task of the stepping it leaves
is finished (`GateOpen`). -/
theorem passGate_open {st : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool}
    (hN : (st.s.tasks.map (·.id)).Nodup) (hj : j < st.s.tasks.length) (ht : (st.s.tasks.getD j default).id = t.id)
    (hg : (st.s.attests && merges t && ls && decide (t.«at» < Int64.ofNat t.line.length)) = true)
    (h : (SettleFrame.passGate st j ls t ch).1 = false) {i : Nat} (hil : i < st.s.tasks.length) (hi : i ≠ j) :
    inputDone ((SettleFrame.passGate st j ls t ch).2.s.tasks.getD i default) = true := by
  have hXt : ({ st with s.tasks := putTask st.s.tasks j t } : Stepping).s.tasks = putTask st.s.tasks j t := rfl
  rw [SettleFrame.passGate_eq] at h ⊢
  simp only [hg, ↓reduceIte] at h ⊢
  generalize ({ st with s.tasks := putTask st.s.tasks j t } : Stepping) = X at hXt h ⊢
  have hA := SettleAttest.gate_iff X j
  have hT := SettleAttest.mergeAttested_tasks X j
  have hW := SettleFrame.whole_finishAttested X
  generalize mergeAttested X j = R at hA hT h ⊢
  have hR1 : R.1 = true := by
    cases hr : R.1
    · rw [hr] at h
      simp at h
    · rfl
  have hopen : ∀ u ∈ (finishAttested X).s.tasks, u.id ≠ ((finishAttested X).s.tasks.getD j default).id →
      gateInputBlocked (finishAttested X).s u = false := (hA.mp hR1).1
  generalize finishAttested X = F at hopen hT hW
  have hids : F.s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
    rw [hW.1.2.2.1, hXt]
    exact SettleFrame.map_id_set ht
  have hlF : F.s.tasks.length = st.s.tasks.length := SettleFrame.length_of_ids hids
  have hNF : (F.s.tasks.map (·.id)).Nodup := by rw [hids]; exact hN
  have hmain : inputDone (F.s.tasks.getD i default) = true := by
    have hne : (F.s.tasks.getD i default).id ≠ (F.s.tasks.getD j default).id := by
      intro he
      have h1 := SettleFrame.taskIndex_nodup hNF (show i < F.s.tasks.length by omega)
      have h2 := SettleFrame.taskIndex_nodup hNF (show j < F.s.tasks.length by omega)
      rw [he, h2] at h1
      exact hi (Prod.mk.inj h1).1.symm
    have hb := hopen _ (getD_mem' (by omega)) hne
    unfold gateInputBlocked at hb
    cases hd : inputDone (F.s.tasks.getD i default)
    · rw [hd] at hb
      simp at hb
    · rfl
  split
  · rename_i hr
    rw [hR1] at hr
    simp at hr
  · split
    · show inputDone ((putTask R.2.s.tasks j _).getD i default) = true
      unfold putTask
      rw [SettleFrame.getD_set_ne hi, hT]
      exact hmain
    · rw [hT]
      exact hmain

/-- `passAttested` that does not hold the task at `ti` leaves it with its id, line and place, and its state, or done
where it passed (the gate's finish). -/
theorem passAttested_moved (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length) :
    (passAttested st ti).2.s.tasks.length = st.s.tasks.length ∧
      ((passAttested st ti).1 = false →
        ((passAttested st ti).2.s.tasks.getD ti default).id = (st.s.tasks.getD ti default).id ∧
        ((passAttested st ti).2.s.tasks.getD ti default).line = (st.s.tasks.getD ti default).line ∧
        ((passAttested st ti).2.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» ∧
        (((passAttested st ti).2.s.tasks.getD ti default).state = (st.s.tasks.getD ti default).state ∨
          (st.s.tasks.getD ti default).state = TaskPassed ∧
            ((passAttested st ti).2.s.tasks.getD ti default).state = TaskDone)) := by
  refine ⟨(SettleFrame.passAttested_frame st ti).1.1.length, ?_⟩
  have hv := ProgressEntry.passRecorded_view st ti
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  generalize SettleFrame.passRecorded st ti = R at hv ⊢
  obtain ⟨t, ch⟩ := R
  dsimp only at hv ⊢
  have hSt : ({ st with s.tasks := putTask st.s.tasks ti t } : Stepping).s.tasks.getD ti default = t :=
    ProgressEntry.getD_putTask_self hi t
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti
  rw [SettleFrame.passGate_eq]
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti = M at hW ⊢
  have hWt : SettleFrame.DoneOrSame t (M.2.s.tasks.getD ti default) := by
    have := hW.2 ti
    rw [hSt] at this
    exact this
  have hiM : ti < M.2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hi
  generalize hT0 : st.s.tasks.getD ti default = T at hv ⊢
  obtain ⟨hid, hline, -, hat, hst, -, -, -, -⟩ := ProgressEntry.view_eq hv
  have hM : (M.2.s.tasks.getD ti default).id = T.id ∧ (M.2.s.tasks.getD ti default).line = T.line ∧
      (M.2.s.tasks.getD ti default).«at» = T.«at» ∧
      ((M.2.s.tasks.getD ti default).state = T.state ∨
        T.state = TaskPassed ∧ (M.2.s.tasks.getD ti default).state = TaskDone) := by
    rcases hWt with h | ⟨hp, h⟩ <;> rw [h]
    · exact ⟨hid, hline, hat, Or.inl hst⟩
    · exact ⟨hid, hline, hat, Or.inr ⟨hst.symm.trans hp, rfl⟩⟩
  split
  · split
    · intro hb
      exact Bool.noConfusion hb
    · split
      · intro _
        dsimp only
        rw [ProgressEntry.getD_putTask_self hiM]
        exact hM
      · intro _
        exact hM
  · split
    · intro _
      dsimp only
      rw [ProgressEntry.getD_putTask_self hi]
      exact ⟨hid, hline, hat, Or.inl hst⟩
    · intro _
      dsimp only
      rw [hT0]
      exact ⟨rfl, rfl, rfl, Or.inl rfl⟩

/-- **A move through the gate.** On a plan that attests, a move of a running or passed task at a step of a line of
`LineShape`, from a stepping where no task verifies, leaves a stepping where no task verifies, or where every task is
finished: a move into the merge leaves the last step, where `passAttested` reads the gate (`passGate_open`), and the
take of the merge writes only the moving task (`Rows.enter_frame`). An entry of another place writes the moving task
with its state, or awaiting children (`Rows.enter_fields`). -/
theorem moveOn_fine (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hN : (st.s.tasks.map (·.id)).Nodup) (hti : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (hrun : (st.s.tasks.getD ti default).state = TaskRunning ∨ (st.s.tasks.getD ti default).state = TaskPassed)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hL : LineShape (st.s.tasks.getD ti default)) (h0 : NoVer st.s.tasks) :
    NoVer (moveOn st ti c n w).s.tasks ∨ ∀ t ∈ (moveOn st ti c n w).s.tasks, inputDone t = true := by
  have hPT := passAttested_moved st ti hti
  have hrec := SettleFrame.passRecorded_state st ti
  have hrid := SettleFrame.passRecorded_id st ti
  have hrat := C5Reach.passRecorded_at st ti
  have hrline : (SettleFrame.passRecorded st ti).1.line = (st.s.tasks.getD ti default).line := by
    have hrv := ProgressEntry.passRecorded_view st ti
    unfold ProgressEntry.view at hrv
    injection hrv with h1 h2
  have hPN : NoVer (passAttested st ti).2.s.tasks := by
    rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
    exact passGate_noVer h0 (by rw [hrec]; rcases hrun with hr | hr <;> rw [hr] <;> decide)
  have hPO : (passAttested st ti).1 = false →
      (stepAt (st.s.tasks.getD ti default) ((st.s.tasks.getD ti default).«at» + 1)).2 = true →
      (stepAt (st.s.tasks.getD ti default) ((st.s.tasks.getD ti default).«at» + 1)).1.phase = Merging →
      ∀ i, i < st.s.tasks.length → i ≠ ti → inputDone ((passAttested st ti).2.s.tasks.getD i default) = true := by
    intro hf hok hm i hil hi
    obtain ⟨hsp, hlt, hmg⟩ := hL.2 _ hstep hok hm
    rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq] at hf ⊢
    refine passGate_open hN hti hrid.symm ?_ hf hil hi
    have hmg' : merges (SettleFrame.passRecorded st ti).1 = true := by unfold merges; rw [hrline]; exact hmg
    have hls : SettleFrame.lastStepOf (st.s.tasks.getD ti default) = true := by
      unfold SettleFrame.lastStepOf
      have hn : isStepPlace (st.s.tasks.getD ti default) ((st.s.tasks.getD ti default).«at» + 1) = false := by
        unfold isStepPlace
        generalize stepAt (st.s.tasks.getD ti default) ((st.s.tasks.getD ti default).«at» + 1) = q at hm
        obtain ⟨step, ok⟩ := q
        dsimp only at hm ⊢
        rw [hm]
        simp
      rw [hsp, hn]
      rfl
    rw [ha, hmg', hls, hrat, hrline]
    simpa using hlt
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize hP : passAttested st ti = P at hPT hPN hPO
  obtain ⟨held, B⟩ := P
  cases held
  · obtain ⟨hlen, hB⟩ := hPT
    obtain ⟨hid, hline, hat, hst⟩ := hB rfl
    simp only [Bool.false_eq_true, ↓reduceIte]
    dsimp only at hlen hid hline hat hst hPN hPO
    have hlB : ti < B.s.tasks.length := by omega
    split
    · left
      rw [(SettleFrame.same_emit _ _).1, (SettleFrame.same_tellEnded _ _).1]
      refine noVer_put ?_ ?_
      · rw [(SettleFrame.same_forgetRunningAgent _ _).1, (SettleFrame.same_mootOwed _ _ _).1]
        exact hPN
      · show doneState _ _ ≠ TaskVerifying
        unfold doneState
        split <;> decide
    · rw [(SettleFrame.same_emit _ _).1]
      have hBids : B.s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
        have h := (SettleFrame.passAttested_frame st ti).1.1.2.2.1
        rw [hP] at h
        exact h
      generalize hT' : B.s.tasks.getD ti default = T at hid hline hat hst
      have hMt : (mootOwed B (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted).s.tasks =
          B.s.tasks := (SettleFrame.same_mootOwed _ _ _).1
      generalize mootOwed B (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = M at hMt
      have hlM : ti < M.s.tasks.length := by rw [hMt]; exact hlB
      have hYids : (putTask M.s.tasks ti { T with «at» := T.«at» + 1 }).map (·.id) = st.s.tasks.map (·.id) := by
        unfold putTask
        rw [SettleFrame.map_id_set (by rw [hMt, hT']), hMt, hBids]
      have hYget : (putTask M.s.tasks ti { T with «at» := T.«at» + 1 }).getD ti default =
          { T with «at» := T.«at» + 1 } := by
        unfold putTask
        exact SettleFrame.getD_set_self hlM
      have hYl : (putTask M.s.tasks ti { T with «at» := T.«at» + 1 }).length = st.s.tasks.length :=
        SettleFrame.length_of_ids hYids
      have hYN : ((putTask M.s.tasks ti { T with «at» := T.«at» + 1 }).map (·.id)).Nodup := by rw [hYids]; exact hN
      have hidx : taskIndex (putTask M.s.tasks ti { T with «at» := T.«at» + 1 }) ({ T with «at» := T.«at» + 1 } : Task).id =
          (ti, true) := by
        have h := SettleFrame.taskIndex_nodup hYN (show ti < _ by omega)
        rw [hYget] at h
        exact h
      have hYoth : ∀ j, j ≠ ti → (putTask M.s.tasks ti { T with «at» := T.«at» + 1 }).getD j default =
          B.s.tasks.getD j default := fun j hj => by
        unfold putTask
        rw [SettleFrame.getD_set_ne hj, hMt]
      generalize hY : ({ M with s.tasks := putTask M.s.tasks ti { T with «at» := T.«at» + 1 } } : Stepping) = Y
      have hYt : Y.s.tasks = putTask M.s.tasks ti { T with «at» := T.«at» + 1 } := by rw [← hY]
      rw [← hYt] at hYget hYl hidx hYoth
      have hF := Rows.enter_frame Y { T with «at» := T.«at» + 1 } false c "" n (by rw [hidx]; dsimp only; rw [hYget])
      rw [hidx] at hF
      dsimp only at hF
      have hE : ∀ j, j ≠ ti →
          (enter Y { T with «at» := T.«at» + 1 } false c "" n).s.tasks.getD j default = B.s.tasks.getD j default :=
        fun j hj => (hF.2.1 j hj).trans (hYoth j hj)
      have hEl : (enter Y { T with «at» := T.«at» + 1 } false c "" n).s.tasks.length = st.s.tasks.length :=
        hF.1.trans hYl
      have he : stepAt ({ T with «at» := T.«at» + 1 } : Task) ({ T with «at» := T.«at» + 1 } : Task).«at» =
          stepAt (st.s.tasks.getD ti default) ((st.s.tasks.getD ti default).«at» + 1) := by
        unfold stepAt
        dsimp only
        rw [hline, hat]
      by_cases hm : (stepAt ({ T with «at» := T.«at» + 1 } : Task) ({ T with «at» := T.«at» + 1 } : Task).«at»).1.phase =
          Merging
      · have hok : (stepAt ({ T with «at» := T.«at» + 1 } : Task) ({ T with «at» := T.«at» + 1 } : Task).«at»).2 = true := by
          revert hm
          unfold stepAt
          split
          · intro hm
            exact absurd hm (by decide)
          · intro _
            rfl
        rw [he] at hm hok
        have hall := hPO rfl hok hm
        by_cases hv : ((enter Y { T with «at» := T.«at» + 1 } false c "" n).s.tasks.getD ti default).state =
            TaskVerifying
        · right
          intro u hu
          obtain ⟨j, hj, rfl⟩ := mem_getD' hu
          by_cases hjt : j = ti
          · subst hjt
            unfold inputDone isDone
            rw [hv]
            simp
          · rw [hE j hjt]
            exact hall j (by omega) hjt
        · left
          intro u hu
          obtain ⟨j, -, rfl⟩ := mem_getD' hu
          by_cases hjt : j = ti
          · subst hjt
            exact hv
          · rw [hE j hjt]
            exact noVer_getD hPN j
      · have hr : (stepAt ({ T with «at» := T.«at» + 1 } : Task) ({ T with «at» := T.«at» + 1 } : Task).«at»).1.phase ≠
            Retro := by
          rw [he]
          exact hL.1 _
        have hEn := Rows.enter_fields Y { T with «at» := T.«at» + 1 } false c "" n ti (by rw [hidx]) (by omega)
          hYget hr hm
        left
        intro u hu
        obtain ⟨j, -, rfl⟩ := mem_getD' hu
        by_cases hjt : j = ti
        · subst hjt
          rcases hEn.2.1 with h | h
          · rw [h]
            show T.state ≠ TaskVerifying
            rcases hst with hs | ⟨-, hs⟩
            · rw [hs]
              rcases hrun with hr | hr <;> rw [hr] <;> decide
            · rw [hs]
              decide
          · rw [h]
            decide
        · rw [hE j hjt]
          exact noVer_getD hPN j
  · left
    simp only [↓reduceIte]
    split
    · rw [(SettleFrame.same_emit _ _).1]
      exact hPN
    · exact hPN

theorem noVer_or (s : State) : NoVer s.tasks ∨ ∃ v ∈ s.tasks, v.state = TaskVerifying := by
  by_cases h : ∃ v ∈ s.tasks, v.state = TaskVerifying
  · exact Or.inr h
  · exact Or.inl fun t ht hv => h ⟨t, ht, hv⟩

theorem inputDone_not_running {t : Task} (h : inputDone t = true) : t.state ≠ TaskRunning := by
  intro hr
  unfold inputDone isDone standsOnMain stepsPassed at h
  rw [hr] at h
  revert h
  cases onMain t <;> decide

/-- Where `VerifyingStill` holds and a task verifies, every task is finished. -/
theorem allDone_of_still {s : State} (hN : (s.tasks.map (·.id)).Nodup) (hV : VerifyingStill s) {v : Task}
    (hv : v ∈ s.tasks) (hvs : v.state = TaskVerifying) : ∀ t ∈ s.tasks, inputDone t = true := by
  intro t ht
  by_cases hid : t.id = v.id
  · obtain ⟨i, hi, rfl⟩ := mem_getD' ht
    obtain ⟨j, hj, rfl⟩ := mem_getD' hv
    have h1 := SettleFrame.taskIndex_nodup hN hi
    have h2 := SettleFrame.taskIndex_nodup hN hj
    rw [hid, h2] at h1
    have hij : j = i := (Prod.mk.inj h1).1
    subst hij
    unfold inputDone isDone
    rw [hvs]
    simp
  · exact hV v hv hvs t ht hid

/-- **Case A.** Where a task verifies before the step and `VerifyingStill` holds, every core step keeps it: every task
is finished, so none runs (`NoRunWhileVerifying` follows), and no step takes a task out of `inputDone`
(`inputDone_kept`). -/
theorem verifyingStill_step_verifying (s : State) (e : Event) (hI : Inv s)
    (hv : ∃ v ∈ s.tasks, v.state = TaskVerifying) (hV : VerifyingStill s) : VerifyingStill (step s e).1 := by
  obtain ⟨v, hvm, hvs⟩ := hv
  have hall := allDone_of_still hI.1.1.1 hV hvm hvs
  have hN : NoRunWhileVerifying s := fun _ _ _ u hu => inputDone_not_running (hall u hu)
  obtain ⟨hlen, hkeep⟩ := inputDone_kept s e hI ⟨v, hvm, hvs⟩ hN
  intro w _ _ u hu _
  obtain ⟨i, hi, rfl⟩ := mem_getD' hu
  exact hkeep i (hall _ (getD_mem' (by omega)))

/-- `Progress.Close.agentAvailable_inv` at any work point: each task as it was, or released from its wait. -/
theorem agentAvailable_inv2 (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hb : s.beneath = []) (hr : s.resting = []) (hc : s.openChildren = []) :
    ∃ st : Stepping, agentAvailable s at_ g point = (st.s, st.effects) ∧
      Close.Inv2 { s, effects := [], «at» := at_ } st := by
  have h0 := Close.Inv2.refl { s, effects := [], «at» := at_ }
  have hstart := Close.start_loop (st0 := { s, effects := [], «at» := at_ }) hb hr hc g point
  unfold agentAvailable
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨_, rfl, h0⟩
  · split
    · split
      · exact ⟨_, rfl, Close.moot_loop _ _ h0⟩
      · exact ⟨_, rfl, hstart _ _ (Close.moot_loop _ _ h0)⟩
    · split
      · exact ⟨_, rfl, h0⟩
      · exact ⟨_, rfl, hstart _ _ h0⟩

/-- An agent's release takes no merge: a released task that verifies waited for its agent at its merge, and no held
start is a merge's. -/
theorem agentAvailable_noVer (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) (hI : Inv s)
    (h : NoVer s.tasks) : NoVer (agentAvailable s at_ g point).1.tasks := by
  obtain ⟨st, hst, h2⟩ := agentAvailable_inv2 s at_ g point hI.2.1.2.1 hI.2.1.2.2.1 hI.2.1.2.2.2.1
  rw [hst]
  show NoVer st.s.tasks
  have hl : st.s.tasks.length = s.tasks.length := by
    have := congrArg List.length h2.2.1
    simpa using this
  intro t ht hv
  obtain ⟨k, hk, rfl⟩ := mem_getD' ht
  have hm : s.tasks.getD k default ∈ s.tasks := getD_mem' (by omega)
  rcases h2.2.2.1 k with he | ⟨hrun, hwait, ⟨r, hy⟩ | ⟨r, hy, hph⟩⟩
  · rw [he] at hv
    exact h _ hm hv
  · rw [hy] at hv
    exact h _ hm hv
  · obtain ⟨i, hi⟩ := (hI.2.2.1 _ hm).2.1 hrun hwait
    exact Progress.Writes.heldStart_phase hI.1.1.1 hm hI.1.2.2.2.2.2.2.2.2.1.2 hi hph

/-- A start the engine hands the core takes no merge: it is no merge's start (`StartMatches`). -/
theorem awaitAgent_noVer (s : State) (at_ : Core.Time) (start : Owe) (hS : StartMatches s start)
    (h : NoVer s.tasks) : NoVer (awaitAgent s at_ start).1.tasks := by
  rcases AwaitAgentRepeat.awaitAgent_cases s at_ start with hc | ⟨ti, step, hT, -, -, hc⟩ |
      ⟨ti, step, since, hT, -, hc⟩
  · rw [hc]
    exact h
  · rw [hc]
    show NoVer (AwaitAgentRepeat.owes s at_ start ti step).s.tasks
    unfold AwaitAgentRepeat.owes
    rw [Rows.enterReady_tasks_eq _ _ _ _ _ _ _ _ _ _ (by rw [hT.2.2.2.2.2.1]; exact hS.1)]
    exact h
  · rw [hc]
    show NoVer (AwaitAgentRepeat.held s at_ start ti step since).s.tasks
    unfold AwaitAgentRepeat.held
    rw [Rows.waitAgent_tasks, (SettleFrame.same_forgetRunningAgent _ _).1, (SettleFrame.same_mootOwed _ _ _).1]
    refine noVer_put h ?_
    show (s.tasks.getD ti default).state ≠ TaskVerifying
    rw [hT.2.2.2.1]
    decide

/-- **Every core step but a report, a pull request event and a settle keeps `VerifyingStill`** under `Inv` and
`EventOK`. -/
theorem verifyingStill_step_other (s : State) (e : Event) (hI : Inv s) (hE : EventOK s e)
    (hr : e.kind ≠ EventReport) (hp : e.kind ≠ EventPullRequest) (hs : e.kind ≠ EventSettle)
    (hV : VerifyingStill s) : VerifyingStill (step s e).1 := by
  rcases noVer_or s with h0 | hv
  · apply still_of_noVer
    unfold step
    split
    · rename_i h
      exact absurd (beq_iff_eq.mp h) hr
    split
    · exact noVer_of_eq (Rows.closeOwed_tasks _ _ _) h0
    split
    · rename_i h
      exact absurd (beq_iff_eq.mp h) hp
    split
    · exact agentAvailable_noVer s _ _ _ hI h0
    split
    · rename_i h
      exact awaitAgent_noVer s _ _ (hE.1 (beq_iff_eq.mp h)) h0
    split
    · rename_i h
      exact absurd (beq_iff_eq.mp h) hs
    split
    · exact noVer_of_eq (endOverRuns_tasks _ _) h0
    split
    · exact agentAvailable_noVer s _ _ _ hI h0
    · exact h0
  · exact verifyingStill_step_verifying s e hI hv hV

/-- info: 'Workflow.VerifyingDoneInputs.inputDone_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputDone_kept
/-- info: 'Workflow.VerifyingDoneInputs.planted_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planted_refuted
/--
info: 'Workflow.VerifyingDoneInputs.verifyingStill_step_verifying' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms verifyingStill_step_verifying
/--
info: 'Workflow.VerifyingDoneInputs.verifyingStill_step_other' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms verifyingStill_step_other
/-- info: 'Workflow.VerifyingDoneInputs.moveOn_fine' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_fine
/-- info: 'Workflow.VerifyingDoneInputs.not_kept_write' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_kept_write
/--
info: 'Workflow.VerifyingDoneInputs.fact_pull_then_merge' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fact_pull_then_merge
/--
info: 'Workflow.VerifyingDoneInputs.fact_finish_unread' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fact_finish_unread

end Workflow.VerifyingDoneInputs
