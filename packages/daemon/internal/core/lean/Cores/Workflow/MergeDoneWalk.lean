import Cores.Workflow.DoneKeptWalk
import Cores.Workflow.Rows.Return

/-!
# The walk for 7a(2): a task that merges is made verifying or done only once its own work is on main

`KeepsMain a b`: `b` keeps `a`'s task count, and each task of `b` as `DoneKept.TaskMain` says: `a`'s task there in shape
and own pull request (`pullState`, `pullMergedIntoIssueBase`, which no step writes), with the loader's ancestry fact
(`passedHeadOnMain`) only where `a`'s task holds it at the same passed head (the pass that records a new passed head
drops it, `passAttested`, LEGION 20:47Z MNB-F), not passed where it merges, not waiting for its attestation at a merge,
and, where it merges and is verifying or done, verifying or done in `a` or on main by its own pull request. `a`'s lines
meet the loader's contract on merges (`DoneKept.LinesOK`). Every function of the copy keeps it (`KeepsMain.f` for each
function `f`, through its body by `kmn_step`, the walk `kp_step` takes in `DoneKeptWalk.lean`), with what each needs of
its arguments:

- the merge's take (`takeMerge`) makes its task verifying where the task's own work is on main: `enterReady` takes it
  only so (`takesMergeAtMove s t`, LEGION's decision of 2026-12-18 01:51Z);
- the settle's finish (`finishPass`) makes done only a passed task, and no task that merges is passed;
- a move on (`moveOn`) makes its task done past its line; a task that merges, at a step of its line that is no merge,
  stands before its merge, the last step of its line, so the move does not pass the line: `moveOn` takes that the task
  stands at a step of its line that is no merge (`hok`, `hph`);
- a wait for attestation (`waitAttestation`) is set only at a place that is no merge (`hph`): the merge's gate at the
  last step place (`passAttested`), and an attesting step (`returnAttested`), which no merge is;
- since S3, a reviewer's round (`settleRound`) moves its task on only where the round rejects or approves off a rerun of
  the review step at the merge (`reviewRerun`), so where the task stands at its review step (`reviewing_of_round`); the
  merge's reruns (`clearReruns`, `rerunPassed`) and a stale step's rerun (`oweRerun`, which writes every task back as it
  stood) write no field `TaskMain` reads.

The statement over every step is `MergeDoneStep.lean`.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly DoneKept

/-- A closed fact about the fields of a task written by a structure update: by `decide`, after reducing the update's
projections and `isDone`. -/
macro "kmn_dec" : tactic => `(tactic| first
  | decide
  | (dsimp only; decide)
  | (unfold isDone; dsimp only; decide)
  | (simp only [isDone, merges]; decide))

namespace DoneKept

/-- The lines of `s` as 7a(2) reads them: a merge is the last step of its line, no merge attests (`MergeContract`), and
each line is shorter than `2 ^ 62` steps (`Rows.Contract`). -/
def LinesOK (s : State) : Prop :=
  (∀ t ∈ s.tasks, ∀ k < t.line.length, (t.line.getD k default).phase = Merging → k + 1 = t.line.length) ∧
    (∀ t ∈ s.tasks, ∀ step ∈ t.line, step.attests = true → step.phase ≠ Merging) ∧
    ∀ t ∈ s.tasks, t.line.length < 2 ^ 62

/-- What a task's on-main fact reads: its own pull request merged to main (`onMainByOwnPullRequest`, from `pullState`
and `pullMergedIntoIssueBase`, which no step writes), and the loader's ancestry fact with the passed head it was about
(`passedHeadOnMain`, `passedHead`). -/
def onMainFacts (t : Task) : Bool × Bool × String := (onMainByOwnPullRequest t, t.passedHeadOnMain, t.passedHead)

theorem onMainFacts_of_fields {T T' : Task} (hps : T'.pullState = T.pullState)
    (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hph : T'.passedHeadOnMain = T.passedHeadOnMain) (hhd : T'.passedHead = T.passedHead) :
    onMainFacts T' = onMainFacts T := by
  unfold onMainFacts onMainByOwnPullRequest; rw [hps, hpm, hph, hhd]

/-- `T`, written at index `i` of a stepping from `a`: `a`'s task there in shape and own pull request merged to main as
it, with the loader's ancestry fact only where `a`'s task holds it at the same passed head (the fact falls where the
pass records a new passed head, `passAttested`, ProgressProof's control_flag_outlives_head, LEGION 20:47Z MNB-F), not
passed where it merges, not waiting for its attestation or for a verifying at a merge (the release gives a task that
waits for a verifying its attestation wait back, `releaseVerifying`), and, where it merges and is verifying
or done, so in `a` or on main by its own pull request. -/
def TaskMain (a : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (a.tasks.getD i default) ∧
    (onMainByOwnPullRequest T = onMainByOwnPullRequest (a.tasks.getD i default) ∧
      (T.passedHeadOnMain = true → (a.tasks.getD i default).passedHeadOnMain = true ∧
        T.passedHead = (a.tasks.getD i default).passedHead)) ∧
    T.pullMergedIntoIssueBase = (a.tasks.getD i default).pullMergedIntoIssueBase ∧
    (merges T = true → T.state ≠ TaskPassed) ∧
    (T.wait = WaitAttestation ∨ T.wait = WaitVerifying → (stepAt T T.«at»).1.phase ≠ Merging) ∧
    (merges T = true → isDone T = true →
      isDone (a.tasks.getD i default) = true ∨ onMainByOwnPullRequest T = true)

theorem merges_of_shape {T T' : Task} (h : shape T' = shape T) : merges T' = merges T := by
  unfold merges; rw [(shape_eq h).2.2]

theorem onMain_of_fields {T T' : Task} (hps : T'.pullState = T.pullState)
    (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hph : T'.passedHeadOnMain = T.passedHeadOnMain) : onMain T' = onMain T := by
  unfold onMain onMainByOwnPullRequest; rw [hps, hpm, hph]

theorem isDone_of_state {T T' : Task} (h : T'.state = T.state) : isDone T' = isDone T := by
  unfold isDone; rw [h]

/-- The on-main facts of a task `TaskMain` holds of, kept by `T'` (`onMainFacts`). -/
theorem TaskMain.facts {a : State} {i : Nat} {T T' : Task} (hT : TaskMain a i T)
    (hps : onMainFacts T' = onMainFacts T) :
    onMainByOwnPullRequest T' = onMainByOwnPullRequest (a.tasks.getD i default) ∧
      (T'.passedHeadOnMain = true → (a.tasks.getD i default).passedHeadOnMain = true ∧
        T'.passedHead = (a.tasks.getD i default).passedHead) := by
  simp only [onMainFacts, Prod.mk.injEq] at hps
  obtain ⟨h1, h2, h3⟩ := hps
  refine ⟨h1.trans hT.2.1.1, fun hf => ?_⟩
  obtain ⟨ha, hh⟩ := hT.2.1.2 (by rw [← h2]; exact hf)
  exact ⟨ha, h3.trans hh⟩

theorem own_of_facts {T T' : Task} (hps : onMainFacts T' = onMainFacts T) :
    onMainByOwnPullRequest T' = onMainByOwnPullRequest T := by
  simp only [onMainFacts, Prod.mk.injEq] at hps
  exact hps.1

/-- A task that keeps the shape, on-main facts, state, wait and place of one `TaskMain` holds of. -/
theorem TaskMain.congr {a : State} {i : Nat} {T T' : Task} (hT : TaskMain a i T) (hsh : shape T' = shape T)
    (hps : onMainFacts T' = onMainFacts T) (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hst : T'.state = T.state) (hw : T'.wait = T.wait) (hat : T'.«at» = T.«at») : TaskMain a i T' := by
  refine ⟨hsh.trans hT.1, hT.facts hps, hpm.trans hT.2.2.1, fun hm => ?_, fun hwt => ?_, fun hm hd => ?_⟩
  · rw [hst]; exact hT.2.2.2.1 (by rwa [merges_of_shape hsh] at hm)
  · rw [hat, stepAt_shape hsh]; exact hT.2.2.2.2.1 (hw ▸ hwt)
  · rcases hT.2.2.2.2.2 (by rwa [merges_of_shape hsh] at hm) (by rwa [isDone_of_state hst] at hd) with h | h
    · exact Or.inl h
    · exact Or.inr (by rw [own_of_facts hps]; exact h)

/-- A task that keeps its state and waits neither for its attestation nor for a verifying. -/
theorem TaskMain.waitOff {a : State} {i : Nat} {T T' : Task} (hT : TaskMain a i T) (hsh : shape T' = shape T)
    (hps : onMainFacts T' = onMainFacts T) (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hst : T'.state = T.state) (hw : T'.wait ≠ WaitAttestation ∧ T'.wait ≠ WaitVerifying) : TaskMain a i T' := by
  refine ⟨hsh.trans hT.1, hT.facts hps, hpm.trans hT.2.2.1, fun hm => ?_, fun hwt => (hwt.elim hw.1 hw.2).elim,
    fun hm hd => ?_⟩
  · rw [hst]; exact hT.2.2.2.1 (by rwa [merges_of_shape hsh] at hm)
  · rcases hT.2.2.2.2.2 (by rwa [merges_of_shape hsh] at hm) (by rwa [isDone_of_state hst] at hd) with h | h
    · exact Or.inl h
    · exact Or.inr (by rw [own_of_facts hps]; exact h)

/-- A task in a state that is not passed, verifying or done, waiting neither for its attestation nor for a verifying. -/
theorem TaskMain.plain {a : State} {i : Nat} {T T' : Task} (hT : TaskMain a i T) (hsh : shape T' = shape T)
    (hps : onMainFacts T' = onMainFacts T) (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hs : T'.state ≠ TaskPassed) (hd : isDone T' = false) (hw : T'.wait ≠ WaitAttestation ∧ T'.wait ≠ WaitVerifying) :
    TaskMain a i T' := by
  refine ⟨hsh.trans hT.1, hT.facts hps, hpm.trans hT.2.2.1, fun _ => hs, fun hwt => (hwt.elim hw.1 hw.2).elim,
    fun _ hd' => ?_⟩
  rw [hd] at hd'
  exact absurd hd' (by kmn_dec)

/-- A task in a state that is not passed, verifying or done, its wait and place kept. -/
theorem TaskMain.stateSet {a : State} {i : Nat} {T T' : Task} (hT : TaskMain a i T) (hsh : shape T' = shape T)
    (hps : onMainFacts T' = onMainFacts T) (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hs : T'.state ≠ TaskPassed) (hd : isDone T' = false) (hw : T'.wait = T.wait) (hat : T'.«at» = T.«at») :
    TaskMain a i T' := by
  refine ⟨hsh.trans hT.1, hT.facts hps, hpm.trans hT.2.2.1, fun _ => hs, fun hwt => ?_, fun _ hd' => ?_⟩
  · rw [hat, stepAt_shape hsh]; exact hT.2.2.2.2.1 (hw ▸ hwt)
  · rw [hd] at hd'
    exact absurd hd' (by kmn_dec)

/-- A task made verifying or done where its own pull request merged to main, its wait and place kept. -/
theorem TaskMain.ofOnMain {a : State} {i : Nat} {T T' : Task} (hT : TaskMain a i T) (hsh : shape T' = shape T)
    (hps : onMainFacts T' = onMainFacts T) (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hs : T'.state ≠ TaskPassed) (hw : T'.wait = T.wait) (hat : T'.«at» = T.«at»)
    (hon : onMainByOwnPullRequest T' = true) : TaskMain a i T' := by
  refine ⟨hsh.trans hT.1, hT.facts hps, hpm.trans hT.2.2.1, fun _ => hs, fun hwt => ?_,
    fun _ _ => Or.inr hon⟩
  rw [hat, stepAt_shape hsh]; exact hT.2.2.2.2.1 (hw ▸ hwt)

/-- A task that does not merge, in any state, its wait and place kept. -/
theorem TaskMain.unmerging {a : State} {i : Nat} {T T' : Task} (hT : TaskMain a i T) (hsh : shape T' = shape T)
    (hps : onMainFacts T' = onMainFacts T) (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hw : T'.wait = T.wait) (hat : T'.«at» = T.«at») (hm : merges T' = false) : TaskMain a i T' := by
  refine ⟨hsh.trans hT.1, hT.facts hps, hpm.trans hT.2.2.1, fun h => ?_, fun hwt => ?_, fun h _ => ?_⟩
  · rw [hm] at h; exact absurd h (by kmn_dec)
  · rw [hat, stepAt_shape hsh]; exact hT.2.2.2.2.1 (hw ▸ hwt)
  · rw [hm] at h; exact absurd h (by kmn_dec)

/-- A passed task made done (the settle's finish): it does not merge. -/
theorem TaskMain.finished {a : State} {i : Nat} {T : Task} (hT : TaskMain a i T) (hp : T.state = TaskPassed) :
    TaskMain a i { T with state := TaskDone, wait := "" } := by
  have hm : merges T = false := by
    cases h : merges T
    · rfl
    · exact absurd hp (hT.2.2.2.1 h)
  refine ⟨hT.1, hT.2.1, hT.2.2.1, fun h => ?_, fun hwt => absurd hwt (by kmn_dec), fun h _ => ?_⟩
  · rw [show merges { T with state := TaskDone, wait := "" } = merges T from rfl, hm] at h
    exact absurd h (by kmn_dec)
  · rw [show merges { T with state := TaskDone, wait := "" } = merges T from rfl, hm] at h
    exact absurd h (by kmn_dec)

/-- The pass's record of a task (`passAttested`'s first part): its shape, own pull request, state, wait and place kept,
and the loader's ancestry fact kept only at the passed head it was about; where the pass writes a new passed head the
fact falls (ProgressProof's control_flag_outlives_head, LEGION 20:47Z MNB-F). -/
theorem TaskMain.record {a : State} {i : Nat} {T T' : Task} (hT : TaskMain a i T) (hsh : shape T' = shape T)
    (hown : onMainByOwnPullRequest T' = onMainByOwnPullRequest T)
    (hfl : T'.passedHeadOnMain = true → T.passedHeadOnMain = true ∧ T'.passedHead = T.passedHead)
    (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hst : T'.state = T.state) (hw : T'.wait = T.wait) (hat : T'.«at» = T.«at») : TaskMain a i T' := by
  refine ⟨hsh.trans hT.1, ⟨hown.trans hT.2.1.1, fun hf => ?_⟩, hpm.trans hT.2.2.1, fun hm => ?_, fun hwt => ?_,
    fun hm hd => ?_⟩
  · obtain ⟨hf', hh⟩ := hfl hf
    obtain ⟨ha, hh'⟩ := hT.2.1.2 hf'
    exact ⟨ha, hh.trans hh'⟩
  · rw [hst]; exact hT.2.2.2.1 (by rwa [merges_of_shape hsh] at hm)
  · rw [hat, stepAt_shape hsh]; exact hT.2.2.2.2.1 (hw ▸ hwt)
  · rcases hT.2.2.2.2.2 (by rwa [merges_of_shape hsh] at hm) (by rwa [isDone_of_state hst] at hd) with h | h
    · exact Or.inl h
    · exact Or.inr (by rw [hown]; exact h)
theorem TaskMain.refl {a : State} {i : Nat} (hp : merges (a.tasks.getD i default) = true →
      (a.tasks.getD i default).state ≠ TaskPassed)
    (hw : (a.tasks.getD i default).wait = WaitAttestation ∨ (a.tasks.getD i default).wait = WaitVerifying →
      (stepAt (a.tasks.getD i default) (a.tasks.getD i default).«at»).1.phase ≠ Merging) :
    TaskMain a i (a.tasks.getD i default) :=
  ⟨rfl, ⟨rfl, fun h => ⟨h, rfl⟩⟩, rfl, hp, hw, fun _ hd => Or.inl hd⟩

/-- A task whose line has no merge stands at no merge, whatever its place. -/
theorem phase_of_unmerging {T : Task} {p : Int64} (h : merges T = false) : (stepAt T p).1.phase ≠ Merging := by
  unfold stepAt
  split
  · intro hd; exact absurd hd (by kmn_dec)
  · rw [List.getD_eq_getElem?_getD]
    rcases hx : T.line[(p - 1).toNatClampNeg]? with _ | y
    · intro hd; exact absurd hd (by kmn_dec)
    · rw [Option.getD_some]
      intro hy
      unfold merges at h
      rw [List.any_eq_false] at h
      exact h y (List.mem_of_getElem? hx) (by simpa using hy)

/-- The hold of a task for a verifying (`waitVerifying`) writes its wait alone, on a task that passed, which does not
merge, or that runs and waits for its attestation, which stands at no merge: so the held task stands at no merge. -/
theorem TaskMain.held {a : State} {i : Nat} {T : Task} (hT : TaskMain a i T) (hh : holdable T = true) :
    TaskMain a i { T with wait := WaitVerifying } := by
  refine ⟨hT.1, hT.2.1, hT.2.2.1, hT.2.2.2.1, fun _ => ?_, hT.2.2.2.2.2⟩
  show (stepAt T T.«at»).1.phase ≠ Merging
  unfold holdable at hh
  simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at hh
  rcases hh with hp | ⟨-, hw⟩
  · have hm : merges T = false := by
      cases h : merges T
      · rfl
      · exact absurd hp (hT.2.2.2.1 h)
    exact phase_of_unmerging hm
  · exact hT.2.2.2.2.1 (Or.inl hw)

/-- The release of a task's hold for a verifying (`releaseVerifying`) writes its wait alone: a task that waited for a
verifying stands at no merge, so it may wait for anything there. -/
theorem TaskMain.released {a : State} {i : Nat} {T : Task} (hT : TaskMain a i T) (hv : T.wait = WaitVerifying)
    (w : String) : TaskMain a i { T with wait := w } :=
  ⟨hT.1, hT.2.1, hT.2.2.1, hT.2.2.2.1, fun _ => hT.2.2.2.2.1 (Or.inr hv), hT.2.2.2.2.2⟩

/-! ### What the lines' contract gives -/

/-- A step that attests is a step of the line. -/
theorem mem_of_stepAt_attests {X : Task} {p : Int64} (ha : (stepAt X p).1.attests = true) :
    (stepAt X p).1 ∈ X.line := by
  unfold stepAt at ha ⊢
  split at ha
  · exact absurd ha (by kmn_dec)
  · rename_i hc
    simp only [hc, Bool.false_eq_true, ↓reduceIte]
    rw [List.getD_eq_getElem?_getD] at ha ⊢
    rcases hx : X.line[(p - 1).toNatClampNeg]? with _ | y
    · rw [hx] at ha; exact absurd ha (by kmn_dec)
    · rw [Option.getD_some]; exact List.mem_of_getElem? hx

/-- A place `attestedInputs` reads at is a step of the line that attests. -/
theorem attests_of_attestedInputs {s : State} {X : Task} {p : Int64} (h : attestedInputs s X p ≠ []) :
    (stepAt X p).1.attests = true := by
  unfold attestedInputs at h
  split at h
  · exact absurd rfl h
  · generalize hst : stepAt X p = st at h ⊢
    obtain ⟨step, ok⟩ := st
    dsimp only at h ⊢
    split at h
    · exact absurd rfl h
    · rename_i hc
      simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hc
      exact hc.2

/-- A step place is no merge. -/
theorem phase_of_isStepPlace {t : Task} {p : Int64} (h : isStepPlace t p = true) : (stepAt t p).1.phase ≠ Merging := by
  unfold isStepPlace at h
  revert h
  generalize stepAt t p = q
  obtain ⟨step, ok⟩ := q
  simp only [Bool.and_eq_true, bne_iff_ne, ne_eq]
  intro h
  exact h.2

/-- A place of a step of a line shorter than `2 ^ 62` steps, as an integer. -/
theorem stepAt_bounds {t : Task} {p : Int64} (h : (stepAt t p).2 = true) (hN : t.line.length < 2 ^ 62) :
    1 ≤ p.toInt ∧ p.toInt ≤ t.line.length := by
  unfold stepAt at h
  split at h
  · exact absurd h (by kmn_dec)
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, Int64.not_lt] at hc
    rw [Int64.le_iff_toInt_le, Int64.le_iff_toInt_le, Int64.toInt_ofNat_of_lt (by omega)] at hc
    exact ⟨by simpa using hc.1, hc.2⟩

/-- A task that merges, at a step of its line that is no merge, stands before its merge, the last step of its line:
the move one place on does not pass its line. -/
theorem not_past_of_step {T : Task}
    (hL : ∀ k < T.line.length, (T.line.getD k default).phase = Merging → k + 1 = T.line.length)
    (hN : T.line.length < 2 ^ 62) (hok : (stepAt T T.«at»).2 = true)
    (hph : (stepAt T T.«at»).1.phase ≠ Merging) (hm : merges T = true) :
    ¬ (T.«at» + 1 > Int64.ofNat T.line.length) := by
  intro hp
  obtain ⟨h1, h2⟩ := stepAt_bounds hok hN
  unfold merges at hm
  obtain ⟨st, hst, hph'⟩ := List.any_eq_true.mp hm
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hst
  have hmk : (T.line.getD k default).phase = Merging := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
    simpa using hph'
  have hk1 := hL k hk hmk
  have e : (T.«at» + 1).toInt = T.«at».toInt + 1 := by
    rw [Int64.toInt_add]
    have : (1 : Int64).toInt = 1 := rfl
    rw [this]
    unfold Int.bmod
    dsimp only
    split <;> omega
  have hp' := Int64.lt_iff_toInt_lt.mp hp
  rw [e, Rows.ofNat_toInt (by omega)] at hp'
  have hat : T.«at» = Int64.ofNat (k + 1) := by
    apply Int64.toInt_inj.mp
    rw [Rows.ofNat_toInt (by omega)]
    omega
  apply hph
  rw [hat, Rows.stepAt_place T hk hN]
  exact hmk

end DoneKept

/-- `b` keeps `a`'s task count, and each task as `TaskMain` says; `a`'s lines meet the contract 7a(2) reads. -/
def KeepsMain (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ LinesOK a.s ∧ b.s.tasks.length = a.s.tasks.length ∧
    ∀ i, TaskMain a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` enters: `TaskMain` at the index of its id in `a`. -/
abbrev EnterMain (a : Stepping) (t : Task) : Prop := TaskMain a.s (taskIndex a.s.tasks t.id).1 t

theorem KeepsMain.task {a b : Stepping} (h : KeepsMain a b) (i : Nat) : TaskMain a.s i (b.s.tasks.getD i default) :=
  h.2.2.2 i

theorem KeepsMain.shapes {a b : Stepping} (h : KeepsMain a b) : b.s.tasks.map shape = a.s.tasks.map shape := by
  refine List.ext_getElem (by simp [h.2.2.1]) fun i h1 h2 => ?_
  have := (h.task i).1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KeepsMain.ids {a b : Stepping} (h : KeepsMain a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) :=
  ids_of_shape h.shapes

theorem KeepsMain.index {a b : Stepping} (h : KeepsMain a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id :=
  SettleAttest.taskIndex_ids h.ids id

theorem KeepsMain.nodup {a b : Stepping} (h : KeepsMain a b) : (b.s.tasks.map (·.id)).Nodup := by
  rw [h.ids]; exact h.1

/-- The input of a step, which meets the rows' contract and the loader's contract on tasks that merge, is a stepping
the walk reaches from itself. -/
theorem KeepsMain.refl_of {X : Stepping} (hc : Rows.Contract X.s) (hm : MergeContract X.s) : KeepsMain X X := by
  refine ⟨hc.1, ⟨hm.last, hm.unattesting, hc.2.2⟩, rfl, fun i => ?_⟩
  by_cases hi : i < X.s.tasks.length
  · have hmem := Rows.getD_mem hi
    exact TaskMain.refl (fun hg => hm.notPassed _ hmem hg)
      (fun hw hp => hw.elim (hm.noWaitAtMerge _ hmem hp).1 (hm.noWaitAtMerge _ hmem hp).2)
  · refine TaskMain.refl (fun hg => ?_) (fun hw => ?_)
    · rw [getD_default_of_le (by omega)] at hg
      exact absurd hg (by kmn_dec)
    · rw [getD_default_of_le (by omega)] at hw
      exact absurd hw (by kmn_dec)

/-- The line of task `i`, the reference's in shape, meets the contract. -/
theorem KeepsMain.line {a b : Stepping} (h : KeepsMain a b) {i : Nat} (hi : i < b.s.tasks.length) :
    (∀ k < (b.s.tasks.getD i default).line.length, ((b.s.tasks.getD i default).line.getD k default).phase = Merging →
      k + 1 = (b.s.tasks.getD i default).line.length) ∧
    (∀ step ∈ (b.s.tasks.getD i default).line, step.attests = true → step.phase ≠ Merging) ∧
    (b.s.tasks.getD i default).line.length < 2 ^ 62 := by
  have hl := (shape_eq (h.task i).1).2.2
  have hai : i < a.s.tasks.length := by rw [← h.2.2.1]; exact hi
  have hm := Rows.getD_mem hai
  rw [hl]
  exact ⟨h.2.1.1 _ hm, h.2.1.2.1 _ hm, h.2.1.2.2 _ hm⟩

/-- A record update that keeps the tasks. -/
theorem KeepsMain.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsMain a x)
    (ht : S.tasks = x.s.tasks) : KeepsMain a { s := S, effects := E, «at» := t } :=
  ⟨h.1, h.2.1, by rw [ht]; exact h.2.2.1, fun i => by rw [ht]; exact h.task i⟩

theorem KeepsMain.same {a x y : Stepping} (h : KeepsMain a x) (ht : y.s.tasks = x.s.tasks) : KeepsMain a y :=
  ⟨h.1, h.2.1, by rw [ht]; exact h.2.2.1, fun i => by rw [ht]; exact h.task i⟩

/-- A record update that writes one task `TaskMain` holds of. -/
theorem KeepsMain.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsMain a x) (ht : S.tasks = putTask x.s.tasks i T) (hT : TaskMain a.s i T) :
    KeepsMain a { s := S, effects := E, «at» := t } := by
  refine ⟨h.1, h.2.1, by rw [ht, putTask, List.length_set]; exact h.2.2.1, fun j => ?_⟩
  rw [ht, putTask]
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < x.s.tasks.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact hT
    · rw [List.set_eq_of_length_le (by omega)]
      exact h.task i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact h.task j

theorem KeepsMain.fresh_id {a x : Stepping} (h : KeepsMain a x) (id : String) :
    EnterMain a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  have hi := Rows.taskIndex_getD_self x.s.tasks id
  show TaskMain a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1 _
  rw [← h.index, hi]
  exact h.task _

theorem KeepsMain.fresh_at {a x : Stepping} (h : KeepsMain a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterMain a (x.s.tasks.getD ti default) := by
  show TaskMain a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 _
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact h.task ti

/-- The task at index `ti` of a stepping the walk reached, entered by its id. -/
theorem KeepsMain.enter_at {a x : Stepping} (h : KeepsMain a x) {ti : Nat} (hti : ti < x.s.tasks.length) {T : Task}
    (hid : T.id = (x.s.tasks.getD ti default).id) (hT : TaskMain a.s ti T) : EnterMain a T := by
  show TaskMain a.s (taskIndex a.s.tasks T.id).1 T
  rw [hid, ← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact hT

theorem EnterMain.at_index {a x : Stepping} (h : KeepsMain a x) {t : Task} (ht : EnterMain a t) :
    TaskMain a.s (taskIndex x.s.tasks t.id).1 t := by
  rw [h.index]; exact ht

theorem EnterMain.fresh {a y z : Stepping} (hy : KeepsMain a y) (hz : KeepsMain a z) (id : String) :
    EnterMain a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by
  rw [hz.index, ← hy.index]
  exact KeepsMain.fresh_id hy id

/-- A task entered that keeps the shape, on-main facts, state, wait and place of one the walk holds of. -/
theorem EnterMain.congr {a : Stepping} {t t' : Task} (ht : EnterMain a t) (hsh : shape t' = shape t)
    (hps : onMainFacts t' = onMainFacts t) (hpm : t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase)
    (hst : t'.state = t.state) (hw : t'.wait = t.wait) (hat : t'.«at» = t.«at») : EnterMain a t' := by
  show TaskMain a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskMain.congr ht hsh hps hpm hst hw hat

/-- A task entered that keeps its state and waits neither for its attestation nor for a verifying. -/
theorem EnterMain.waitOff {a : Stepping} {t t' : Task} (ht : EnterMain a t) (hsh : shape t' = shape t)
    (hps : onMainFacts t' = onMainFacts t) (hpm : t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase)
    (hst : t'.state = t.state) (hw : t'.wait ≠ WaitAttestation ∧ t'.wait ≠ WaitVerifying) : EnterMain a t' := by
  show TaskMain a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskMain.waitOff ht hsh hps hpm hst hw

/-- A task entered in a state that is not passed, verifying or done, waiting neither for its attestation nor for a
verifying. -/
theorem EnterMain.plain {a : Stepping} {t t' : Task} (ht : EnterMain a t) (hsh : shape t' = shape t)
    (hps : onMainFacts t' = onMainFacts t) (hpm : t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase)
    (hs : t'.state ≠ TaskPassed) (hd : isDone t' = false) (hw : t'.wait ≠ WaitAttestation ∧ t'.wait ≠ WaitVerifying) :
    EnterMain a t' := by
  show TaskMain a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskMain.plain ht hsh hps hpm hs hd hw

/-- A task entered in a state that is not passed, verifying or done, its wait and place kept. -/
theorem EnterMain.stateSet {a : Stepping} {t t' : Task} (ht : EnterMain a t) (hsh : shape t' = shape t)
    (hps : onMainFacts t' = onMainFacts t) (hpm : t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase)
    (hs : t'.state ≠ TaskPassed) (hd : isDone t' = false) (hw : t'.wait = t.wait) (hat : t'.«at» = t.«at») :
    EnterMain a t' := by
  show TaskMain a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskMain.stateSet ht hsh hps hpm hs hd hw hat

/-- The functions that keep the tasks. -/
theorem KeepsMain.emit {a x : Stepping} {f : Effect} (h : KeepsMain a x) : KeepsMain a (emit x f).2 := by
  rw [emit_eq]; exact KeepsMain.mk h rfl

theorem KeepsMain.spend {a x : Stepping} {r : Report} (h : KeepsMain a x) : KeepsMain a (spend x r) :=
  KeepsMain.mk h rfl

theorem KeepsMain.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsMain a x) : KeepsMain a (owe x k o) := by
  rw [owe_eq]; exact KeepsMain.mk h rfl

theorem KeepsMain.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsMain a x) :
    KeepsMain a (mootOwed x m by_) := by
  rw [mootOwed_eq]; exact KeepsMain.mk h rfl

theorem KeepsMain.leftFrom {a x : Stepping} {t : Task} {d : Int64} (h : KeepsMain a x) :
    KeepsMain a (leftFrom x t d) := by
  unfold Workflow.leftFrom
  split
  · exact KeepsMain.mootOwed h
  · exact h

theorem KeepsMain.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsMain a x) :
    KeepsMain a (closeOwed x m outcome) := by
  rw [closeOwed_eq]; exact KeepsMain.mk h rfl

theorem KeepsMain.tellEnded {a x : Stepping} {n : Notice} (h : KeepsMain a x) : KeepsMain a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KeepsMain.emit h
  · exact h

theorem KeepsMain.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsMain a x) :
    KeepsMain a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsMain.mk h rfl

theorem KeepsMain.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsMain a x) : KeepsMain a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsMain.mk h rfl

theorem KeepsMain.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsMain a x) :
    KeepsMain a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsMain.mk h rfl

theorem KeepsMain.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsMain a x) :
    KeepsMain a (removeAgentWait x i) :=
  KeepsMain.mk h rfl

theorem KeepsMain.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsMain a x) :
    KeepsMain a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KeepsMain.removeAgentWait (KeepsMain.emit h)

theorem KeepsMain.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsMain a x) : KeepsMain a (setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact KeepsMain.mk h rfl

theorem KeepsMain.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsMain a q) : KeepsMain a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id why
  rw [hws]
  exact KeepsMain.mk h rfl

theorem KeepsMain.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsMain a x) : KeepsMain a { x with effects := oweFailedFrom x.effects «from» id why } :=
  KeepsMain.mk h rfl

/-! ### Through the copy's `do` blocks: `kp_step`'s combinators (`DoneKeptWalk.lean`), for `KeepsMain` -/

def KeepsMainP (a : Stepping) (p : Bool × Stepping) : Prop := KeepsMain a p.2

def KeepsMainStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KeepsMain a y
  | .done y => KeepsMain a y

def KeepsMainStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsMain a z.1
  | .done z => KeepsMain a z.1

def OptKeepsMain (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeepsMainP a r

def OptKeepsMainStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeepsMain a z.1
  | .done z => OptKeepsMain a z.1

theorem kmn_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsMain a x) (hy : KeepsMain a y) :
    KeepsMain a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kmn_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsMain a m)
    (hk : ∀ y, KeepsMain a y → KeepsMain a (k y)) : KeepsMain a (m >>= k) := hk _ hm

theorem kmnP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsMain a m)
    (hk : ∀ y, KeepsMain a y → KeepsMainP a (k y)) : KeepsMainP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem kmn_pure {a x : Stepping} (h : KeepsMain a x) : KeepsMain a (Pure.pure x : Id Stepping) := h

theorem kmn_run {a : Stepping} {x : Id Stepping} (h : KeepsMain a x) : KeepsMain a (Id.run x) := h

theorem kmnP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsMainP a x) : KeepsMainP a (Id.run x) := h

theorem kmnP_pure {a x : Stepping} {b : Bool} (h : KeepsMain a x) :
    KeepsMainP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem kmnP_mk {a x : Stepping} {b : Bool} (h : KeepsMain a x) : KeepsMainP a (b, x) := h

theorem kmnP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsMainP a x)
    (hy : KeepsMainP a y) : KeepsMainP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kmn_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsMain a init) (hf : ∀ x ∈ l, ∀ y, KeepsMain a y → KeepsMainStep a (f x y)) :
    KeepsMain a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kmn_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsMain a init) (hf : ∀ x, ∀ y, KeepsMain a y → KeepsMainStep a (f x y)) :
    KeepsMain a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact kmn_forIn h0 fun x _ y hy => hf x y hy

theorem kmn_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsMain a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsMain a y.1 → KeepsMainStepM a (f x y)) :
    KeepsMain a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kmn_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsMain a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsMain a y.1 → KeepsMain a (k y)) :
    KeepsMain a (m >>= k : Id Stepping) := hk _ hm

theorem kmnStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsMain a x) :
    KeepsMainStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem kmnStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsMain a x) :
    KeepsMainStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem kmnStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsMain a y.1) :
    KeepsMainStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kmnStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsMain a y.1) :
    KeepsMainStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kmnStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsMain a m) (hk : ∀ y, KeepsMain a y → KeepsMainStep a (k y)) :
    KeepsMainStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem kmnStep_yield {a y : Stepping} (h : KeepsMain a y) :
    KeepsMainStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kmnStep_done {a y : Stepping} (h : KeepsMain a y) :
    KeepsMainStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kmnStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c]
    (hx : KeepsMainStep a x) (hy : KeepsMainStep a y) : KeepsMainStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKmn_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsMain a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsMain a y.1 → OptKeepsMainStep a (f x y)) :
    OptKeepsMain a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kmnP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsMain a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsMain a y.1 → KeepsMainP a (k y)) :
    KeepsMainP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKmnStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsMain a x) :
    OptKeepsMainStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKmnStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsMainStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKmnStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsMain a o) : OptKeepsMainStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKmn_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsMain a o)
    (hr : o = some r) : KeepsMainP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKmn_none {a : Stepping} : OptKeepsMain a none := by
  intro r hr
  cases hr

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsMain` and its kin by the head of the term the goal names: `kp_step`'s dispatch
(`DoneKeptWalk.lean`), with the lemma `KeepsMain.f` for each function `f` of the copy, a record update by
`KeepsMain.mk` or, where it writes a task, `KeepsMain.put`, and a written task that keeps its shape, own pull request,
state, wait and place (`TaskMain.congr`), keeps its state and waits for no attestation (`TaskMain.waitOff`), is in a
state that is not passed, verifying or done and waits for no attestation (`TaskMain.plain`), or is in such a state
with its wait and place kept (`TaskMain.stateSet`). A task written otherwise is left to the caller. -/
elab "kmn_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "kmn_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  let closers : TacticM Unit := evalTactic (← `(tactic| first
    | (refine TaskMain.congr (KeepsMain.task ?_ _) rfl rfl rfl rfl rfl rfl)
    | (refine TaskMain.waitOff (KeepsMain.task ?_ _) rfl rfl rfl rfl (by kmn_dec))
    | (refine TaskMain.plain (KeepsMain.task ?_ _) rfl rfl rfl (by kmn_dec) (by kmn_dec)
        (by kmn_dec))
    | (refine TaskMain.stateSet (KeepsMain.task ?_ _) rfl rfl rfl (by kmn_dec) (by kmn_dec)
        rfl rfl)
    | fail "kmn_step: no closer"))
  if pred == some ``Workflow.DoneKept.TaskMain then
    let T := tgt.appArg!.consumeMData
    let env ← getEnv
    let hd := T.getAppFn.constName?
    if T.isLet then
      evalTactic (← `(tactic| dsimp only))
      return
    if hd == some ``ite || hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
      evalTactic (← `(tactic| split))
      return
    if hd == some ``List.getD then
      evalTactic (← `(tactic| refine KeepsMain.task ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      closers
      return
    throwError "kmn_step: no closer for {T}"
  if pred == some ``Workflow.EnterMain then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first | refine EnterMain.fresh ?_ ?_ _ | fail "kmn_step: no closer"))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine EnterMain.congr (EnterMain.fresh ?_ ?_ _) rfl rfl rfl rfl rfl rfl)
        | (refine EnterMain.waitOff (EnterMain.fresh ?_ ?_ _) rfl rfl rfl rfl (by kmn_dec))
        | (refine EnterMain.plain (EnterMain.fresh ?_ ?_ _) rfl rfl rfl (by kmn_dec) (by kmn_dec) (by kmn_dec))
        | (refine EnterMain.stateSet (EnterMain.fresh ?_ ?_ _) rfl rfl rfl (by kmn_dec) (by kmn_dec) rfl rfl)
        | fail "kmn_step: no closer"))
      return
    throwError "kmn_step: no closer for {T}"
  unless pred == some ``Workflow.KeepsMain || pred == some ``Workflow.KeepsMainP ||
      pred == some ``Workflow.KeepsMainStep || pred == some ``Workflow.KeepsMainStepM ||
      pred == some ``Workflow.OptKeepsMain || pred == some ``Workflow.OptKeepsMainStep do
    throwError "kmn_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptKeepsMain then
    evalTactic (← `(tactic| first | exact optKmn_none | apply optKmn_forIn))
    return
  if pred == some ``Workflow.KeepsMainStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kmnStepM_done_var; assumption) | apply kmnStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kmnStepM_yield_var; assumption) | apply kmnStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptKeepsMainStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKmnStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKmnStep_yield_none | apply optKmnStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.KeepsMain then `(tactic| first | split | apply kmn_ite)
      else if pred == some ``Workflow.KeepsMainP then `(tactic| first | split | apply kmnP_ite)
      else if pred == some ``Workflow.KeepsMainStep then `(tactic| first | split | apply kmnStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.KeepsMainP then `(tactic| first | apply kmnP_bind | apply kmnP_bind_early)
        else if pred == some ``Workflow.KeepsMainStep then `(tactic| apply kmnStep_bind)
        else `(tactic| first | apply kmn_bind | apply kmn_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kmn_forIn | apply kmn_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kmn_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.KeepsMainP then `(tactic| apply kmnP_run) else `(tactic| apply kmn_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.KeepsMainStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kmnStep_yield)
          | _ => `(tactic| apply kmnStep_done)
        else if pred == some ``Workflow.KeepsMainP then
          if x.appArg!.isFVar then `(tactic| (apply optKmn_some <;> assumption)) else `(tactic| apply kmnP_pure)
        else `(tactic| apply kmn_pure)
      else if c == ``Prod.mk then `(tactic| apply kmnP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsMain.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.KeepsMain c'.componentsRev.head!.toString)
          `(tactic| (show KeepsMainP _ _; apply $lemma))
        | none => throwError "kmn_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | assumption
          | refine KeepsMain.mk ?_ rfl
          | refine KeepsMain.put ?_ rfl ?_
          | exact KeepsMain.mk (KeepsMain.refl_of (by assumption) (by assumption)) rfl
          | refine KeepsMain.put (KeepsMain.refl_of (by assumption) (by assumption)) rfl ?_)
      else do
        let lemma := mkIdent (Name.str `Workflow.KeepsMain c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "kmn_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsMain.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsMain a x) :
    KeepsMain a (mootAgentTask x task by_) := by
  ok_unfold [Workflow.mootAgentTask, Workflow.withdrawAgentWaits]
  repeat' kmn_step

theorem KeepsMain.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsMain a x) :
    KeepsMain a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' kmn_step

theorem KeepsMain.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsMain a x) :
    KeepsMain a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' kmn_step

/-- A wait for attestation, set at a place that is no merge. -/
theorem KeepsMain.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsMain a x)
    (hph : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Merging) :
    KeepsMain a (waitAttestation x ti) := by
  unfold Workflow.waitAttestation
  dsimp only
  split
  · refine KeepsMain.put (KeepsMain.forgetRunningAgent (KeepsMain.mootOwed h)) rfl ?_
    have hT := h.task ti
    exact ⟨hT.1, hT.2.1, hT.2.2.1, hT.2.2.2.1, fun _ => hph, hT.2.2.2.2.2⟩
  · exact h

theorem KeepsMain.clearRejoinedRound {a x : Stepping} {t : Task} {place : Int64} {step : LineStep}
    (h : KeepsMain a x) : KeepsMain a (clearRejoinedRound x t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame x t place step
  rw [hr]; exact h

/-- The hold of a task for a verifying writes the wait of a holdable task alone (`TaskMain.held`). -/
theorem KeepsMain.waitVerifying {a x : Stepping} {ti : Nat} (h : KeepsMain a x) : KeepsMain a (waitVerifying x ti) := by
  rcases waitVerifying_cases x ti with e | ⟨hh, e⟩
  · rw [e]; exact h
  · rw [e]
    exact KeepsMain.put h rfl (TaskMain.held (h.task ti) hh)

theorem KeepsMain.rejoinAttester {a x : Stepping} {ti : Nat} {c : Bool} (h : KeepsMain a x) :
    KeepsMain a (rejoinAttester x ti c) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' kmn_step

theorem KeepsMain.joinCarried {a x : Stepping} (h : KeepsMain a x) : KeepsMain a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' kmn_step

/-- The release gives each task that waits for a verifying a wait back, and writes no other field
(`TaskMain.released`). -/
theorem KeepsMain.releaseVerifying {a x : Stepping} (h : KeepsMain a x) : KeepsMain a (releaseVerifying x) := by
  rw [releaseVerifying_eq]
  split
  · exact h
  · refine ⟨h.1, h.2.1, by rw [List.length_map]; exact h.2.2.1, fun i => ?_⟩
    show TaskMain a.s i ((x.s.tasks.map releasedTask).getD i default)
    by_cases hi : i < x.s.tasks.length
    · have e : (x.s.tasks.map releasedTask).getD i default = releasedTask (x.s.tasks.getD i default) := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_map, List.getElem?_eq_getElem hi, Option.map_some,
          Option.getD_some]
      rw [e]
      unfold releasedTask
      split
      · exact h.task i
      · rename_i hv
        exact TaskMain.released (h.task i) (by simpa using hv) _
    · have e1 : (x.s.tasks.map releasedTask).getD i default = default := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_map,
          List.getElem?_eq_none (Nat.le_of_not_lt hi), Option.map_none, Option.getD_none]
      have e2 : x.s.tasks.getD i default = default := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_lt hi), Option.getD_none]
      have ht := h.task i
      rw [e2] at ht
      rw [e1]
      exact ht

theorem KeepsMain.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsMain a x) :
    KeepsMain a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' kmn_step

theorem KeepsMain.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsMain a x) : KeepsMain a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' kmn_step

theorem KeepsMain.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsMain a x) : KeepsMain a (tellStuckMergeState x t row r by_) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' kmn_step

/-- The round (`openRound`, since c2101c3a the generic `EffectOpen` of kind `round`, and no `worked` argument) writes
at most the task's `round` (INFRA-6532 spec R7, revised 2026-12-19). -/
theorem KeepsMain.openRound {a x : Stepping} {ti : Nat} (h : KeepsMain a x) : KeepsMain a (openRound x ti) := by
  ok_unfold [Workflow.openRound]
  repeat' kmn_step

theorem KeepsMain.stuckRound {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsMain a x) : KeepsMain a (stuckRound x t row r by_) := by
  ok_unfold [Workflow.stuckRound]
  repeat' kmn_step

/-- The tell of a stuck round (`tellStuck`, Go `core/workflow/review.go:468-474` at c2101c3a): on its merge state or on
its other causes; neither writes a task. -/
theorem KeepsMain.tellStuck {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsMain a x) : KeepsMain a (tellStuck x t row r by_) := by
  unfold Workflow.tellStuck
  exact kmn_ite (KeepsMain.tellStuckMergeState h) (KeepsMain.stuckRound h)

/-- The expiry of a deferred merge-state read (`deferredReviewExpired`, Go `core/workflow/review.go:461-480` at
08819779): the reviewer's row written without its wait, then the owner told of a stuck round (`tellStuck`); it writes
no task. -/
theorem KeepsMain.deferredReviewExpired {a x : Stepping} {t : Task} {pr : PullRequest} {at' : Core.Time}
    (h : KeepsMain a x) : KeepsMain a (deferredReviewExpired x t pr at') := by
  ok_unfold [Workflow.deferredReviewExpired]
  repeat' kmn_step

theorem KeepsMain.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsMain a x) : KeepsMain a (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' kmn_step

theorem KeepsMain.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsMain a x) :
    KeepsMain a (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' kmn_step

/-- The closers for a task written from `t`, which `TaskMain` holds of at index `ti`. -/
macro "kmn_close" ht:term : tactic => `(tactic| first
  | exact TaskMain.congr $ht rfl rfl rfl rfl rfl rfl
  | exact TaskMain.waitOff $ht rfl rfl rfl rfl (by kmn_dec)
  | exact TaskMain.plain $ht rfl rfl rfl (by kmn_dec) (by kmn_dec) (by kmn_dec)
  | exact TaskMain.stateSet $ht rfl rfl rfl (by kmn_dec) (by kmn_dec) rfl rfl)

theorem KeepsMain.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsMain a x) (ht : TaskMain a.s ti t) : KeepsMain a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' kmn_step
  all_goals first
    | kmn_close ht
    | (split <;> kmn_close ht)

theorem KeepsMain.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : KeepsMain a x) (ht : TaskMain a.s ti t) : KeepsMain a (awaitChildren x ti t mb c reason n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' kmn_step
  all_goals kmn_close ht

theorem KeepsMain.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : KeepsMain a x) (ht : EnterMain a t) : KeepsMainP a (holdsStart x t mb c reason n) := by
  have hti : TaskMain a.s (taskIndex x.s.tasks t.id).1 t := EnterMain.at_index h ht
  show KeepsMainP a _
  ok_unfold [Workflow.holdsStart]
  repeat' kmn_step
  all_goals first
    | exact hti
    | kmn_close hti

/-- The merge's take, of a task whose own work is on main. -/
theorem KeepsMain.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsMain a x) (ht : EnterMain a t) (hon : onMainByOwnPullRequest t = true) :
    KeepsMain a (takeMerge x t step claim n) := by
  have hti : TaskMain a.s (taskIndex x.s.tasks t.id).1 t := EnterMain.at_index h ht
  ok_unfold [Workflow.takeMerge]
  repeat' kmn_step
  all_goals exact TaskMain.ofOnMain hti rfl rfl rfl (by kmn_dec) rfl rfl hon

theorem KeepsMain.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsMain a x) (ht : EnterMain a t) : KeepsMain a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' kmn_step
  all_goals
    rw [(KeepsMain.emit (KeepsMain.mootAgentTask h)).index]
    kmn_close ht

theorem onMain_of_take {s : State} {t : Task} {step : LineStep}
    (h : (step.phase == Merging && takesMergeAtMove s t) = true) : onMainByOwnPullRequest t = true := by
  simp only [takesMergeAtMove, Bool.and_eq_true] at h
  exact h.2.1

/-- S3: the entry's take of a merge already made (`takesMergeNow`, the take with no rerun owed) is of a task whose own
work is on main. -/
theorem onMain_of_takeNow {s : State} {t : Task} {step : LineStep}
    (h : (step.phase == Merging && takesMergeNow s t) = true) : onMainByOwnPullRequest t = true := by
  simp only [takesMergeNow, takesMergeAtMove, Bool.and_eq_true] at h
  exact h.2.1.1

theorem KeepsMain.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsMain a x)
    (ht : EnterMain a t) : KeepsMain a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  repeat' kmn_step
  all_goals first
    | exact ht
    | exact onMain_of_takeNow (by assumption)

/-- S3: telling the merger writes no task. -/
theorem KeepsMain.tellMerger {a x : Stepping} {ti : Nat} (h : KeepsMain a x) : KeepsMain a (tellMerger x ti) :=
  KeepsMain.same h (Rows.tellMerger_tasks x ti)

/-- S3 (points 1-3): the start of the first stale step keeps every task as it stood. -/
theorem KeepsMain.oweRerun {a x : Stepping} {ti : Nat} {why : String} (h : KeepsMain a x) :
    KeepsMain a (oweRerun x ti why) :=
  KeepsMain.same h (Rows.oweRerun_tasks x ti why)

/-- S3 (R1): what follows an entry keeps every task as it stood. -/
theorem KeepsMain.afterEntry {a x : Stepping} {t : Task} {step : LineStep} (h : KeepsMain a x) :
    KeepsMain a (afterEntry x t step) :=
  KeepsMain.same h (Rows.afterEntry_tasks x t step)

/-- S3: leaving the merge's reruns writes only the task's reruns. -/
theorem KeepsMain.clearReruns {a x : Stepping} {ti : Nat} (h : KeepsMain a x) : KeepsMain a (clearReruns x ti) :=
  KeepsMain.put (i := ti) h rfl (TaskMain.congr (h.task ti) rfl rfl rfl rfl rfl rfl)

/-- S3 (point 2): a stale step's pass at the merge writes only the task's reruns, then the next rerun starts, or, past
the last rerun of a task whose own pull request merged to main, the merge already made is taken (bc1627a4), which its
own work on main allows. -/
theorem KeepsMain.rerunPassed {a x : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : KeepsMain a x) :
    KeepsMain a (rerunPassed x ti place w) := by
  rw [Rows.rerunPassed_eq]
  split
  · exact h
  · rename_i hh
    have hp : KeepsMain a { x with s.tasks := putTask x.s.tasks ti (Rows.passedRerun x ti) } :=
      KeepsMain.put (i := ti) h rfl (TaskMain.congr (h.task ti) rfl rfl rfl rfl rfl rfl)
    have hE : KeepsMain a (Rows.rerunEnded x ti w) := KeepsMain.emit (KeepsMain.forgetRunningAgent hp)
    split
    · rename_i ht
      have hk : (taskIndex a.s.tasks (Rows.passedRerun x ti).id).1 = ti := by
        rw [← h.index]; exact Rows.taskIndex_nodup h.nodup (Rows.rerunPassed_lt hh)
      refine KeepsMain.takeMerge hE ?_ (Rows.rerunTakes_onMain ht)
      show TaskMain a.s (taskIndex a.s.tasks (Rows.passedRerun x ti).id).1 _
      rw [hk]
      exact TaskMain.congr (h.task ti) rfl rfl rfl rfl rfl rfl
    · exact KeepsMain.tellMerger (KeepsMain.oweRerun hE)

theorem KeepsMain.roundOpens {a x : Stepping} {ti : Nat} {by_ : String} (h : KeepsMain a x) :
    KeepsMain a (roundOpens x ti by_) := by
  unfold Workflow.roundOpens
  split
  · exact KeepsMain.openRound h
  · exact h

/-- INFRA-6532 spec R7 (revised 2026-12-19): the completion's clear of the task's round obligation writes only the
task's `round`; since c2101c3a `clearRound` returns the episode it answers beside the stepping (`clearRound_snd`). -/
theorem KeepsMain.clearRound {a x : Stepping} {ti : Nat} (h : KeepsMain a x) : KeepsMain a (clearRound x ti).2 := by
  rw [clearRound_snd]
  exact kmn_ite h (KeepsMain.put (i := ti) h rfl (TaskMain.congr (h.task ti) rfl rfl rfl rfl rfl rfl))

/-- The end of the round obligation emits its moot and writes only the task's `round`. -/
theorem KeepsMain.endRound {a x : Stepping} {ti : Nat} (h : KeepsMain a x) : KeepsMain a (endRound x ti) := by
  ok_unfold [Workflow.endRound]
  repeat' kmn_step

theorem KeepsMain.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsMain a x) (ht : EnterMain a t) :
    KeepsMain a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' kmn_step
  all_goals first
    | (guard_target =ₛ EnterMain a t; exact ht)
    | exact KeepsMain.fresh_id (KeepsMain.holdsStart (KeepsMain.forgetRunningAgent h) ht) t.id

/-- One round of the settle's finish: each task it makes done was passed, so it does not merge. -/
theorem KeepsMain.finishPass {a x : Stepping} (h : KeepsMain a x) : KeepsMain a (finishPass x) := by
  rw [SettleAttest.finishPass_eq]
  unfold SettleAttest.roundWritten SettleAttest.roundOf
  refine ⟨h.1, h.2.1, by simp [h.2.2.1], fun i => ?_⟩
  dsimp only
  have hx := h.task i
  by_cases hi : i < x.s.tasks.length
  · rw [SettleAttest.getD_map_task _ _ hi]
    unfold SettleAttest.finished
    split
    · rename_i hc
      exact TaskMain.finished hx hc.1
    · exact hx
  · have e1 : (x.s.tasks.map (SettleAttest.finished { x.s with tasks := x.s.tasks })).getD i default =
        x.s.tasks.getD i default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_map]
      rw [List.getElem?_eq_none (by omega)]
      rfl
    rw [e1]
    exact hx

theorem KeepsMain.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsMain a x → KeepsMain a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KeepsMain.finishPass h
    dsimp only
    split
    · exact h1
    · exact KeepsMain.finishRounds h1

theorem KeepsMain.finishAttested {a x : Stepping} (h : KeepsMain a x) : KeepsMain a (finishAttested x) :=
  KeepsMain.finishRounds h

theorem KeepsMain.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsMain a x) :
    KeepsMainP a (mergeAttested x ti) := by
  show KeepsMain a (Workflow.mergeAttested x ti).2
  -- main's #9982: the gate asks no read of a task on main, so its stepping is the rounds, or the rounds and the read.
  rw [SettleAttest.mergeAttested_reads]
  have hF : KeepsMain a (Workflow.finishAttested x) := KeepsMain.finishAttested h
  dsimp only
  split
  · exact hF
  · exact KeepsMain.queueAttestationRead hF

/-- The settle's finish keeps each task's line and place: it makes tasks done, no more. -/
theorem finishPass_lineAt (x : Stepping) :
    (finishPass x).s.tasks.map (fun t => (t.line, t.«at»)) = x.s.tasks.map (fun t => (t.line, t.«at»)) := by
  rw [SettleAttest.finishPass_eq]
  unfold SettleAttest.roundWritten SettleAttest.roundOf
  simp only [List.map_map]
  apply List.map_congr_left
  intro t _
  simp only [Function.comp_def]
  unfold SettleAttest.finished
  split <;> rfl

theorem finishRounds_lineAt : ∀ (n : Nat) (x : Stepping),
    (finishRounds n x).s.tasks.map (fun t => (t.line, t.«at»)) = x.s.tasks.map (fun t => (t.line, t.«at»))
  | 0, _ => rfl
  | n + 1, x => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact finishPass_lineAt x
    · rw [finishRounds_lineAt n _, finishPass_lineAt]

theorem stepAt_of_lineAt {l l' : List Task}
    (h : l'.map (fun t => (t.line, t.«at»)) = l.map (fun t => (t.line, t.«at»))) (j : Nat) :
    stepAt (l'.getD j default) (l'.getD j default).«at» = stepAt (l.getD j default) (l.getD j default).«at» := by
  have hl : l'.length = l.length := by simpa using congrArg List.length h
  by_cases hj : j < l.length
  · have hj' : j < l'.length := by omega
    have e := congrArg (fun m => m[j]?) h
    simp only [List.getElem?_map, List.getElem?_eq_getElem hj, List.getElem?_eq_getElem hj', Option.map_some,
      Option.some.injEq, Prod.mk.injEq] at e
    rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj,
      List.getElem?_eq_getElem hj', Option.getD_some, Option.getD_some, e.2, Rows.stepAt_congr e.1]
  · rw [getD_default_of_le (by omega), getD_default_of_le (by omega)]

/-- The task at `j` of the merge's gate keeps its place and line: the gate makes tasks done, no more. -/
theorem stepAt_mergeAttested (x : Stepping) (j : Nat) (t : Task) :
    stepAt ((Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2.s.tasks.getD j default)
      ((Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2.s.tasks.getD j default).«at» =
      stepAt ((putTask x.s.tasks j t).getD j default) ((putTask x.s.tasks j t).getD j default).«at» := by
  rw [SettleAttest.mergeAttested_tasks]
  exact stepAt_of_lineAt (finishRounds_lineAt _ _) j

theorem stepAt_putTask_self (l : List Task) (j : Nat) (t : Task) :
    stepAt ((putTask l j t).getD j default) ((putTask l j t).getD j default).«at» = stepAt t t.«at» ∨
      (putTask l j t).getD j default = default := by
  unfold putTask
  by_cases hj : j < l.length
  · left
    rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hj, Option.getD_some]
  · right
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by simp; omega)]
    rfl

/-- The merge's gate of a task `t` at index `j`, which, at its last step place (`ls`), stands at no merge. -/
theorem KeepsMain.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsMain a x)
    (ht : TaskMain a.s j t) (hls : ls = true → (stepAt t t.«at»).1.phase ≠ Merging) :
    KeepsMain a (SettleFrame.passGate x j ls t ch).2 := by
  have hP : KeepsMain a { x with s.tasks := putTask x.s.tasks j t } := KeepsMain.put h rfl ht
  rw [SettleFrame.passGate_eq]
  split
  · rename_i hg
    have hl : ls = true := by
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hg
      exact hg.1.2
    have hM : KeepsMain a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 :=
      KeepsMain.mergeAttested hP
    have hMj := stepAt_mergeAttested x j t
    have hph : (stepAt ((Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2.s.tasks.getD j
        default) ((Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2.s.tasks.getD j
        default).«at»).1.phase ≠ Merging := by
      rw [hMj]
      rcases stepAt_putTask_self x.s.tasks j t with e | e
      · rw [e]; exact hls hl
      · rw [e]; decide
    generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM hph ⊢
    split
    · exact KeepsMain.waitAttestation hM hph
    · split
      · exact KeepsMain.put hM rfl (TaskMain.waitOff (hM.task j) rfl rfl rfl rfl (by kmn_dec))
      · exact hM
  · split
    · exact KeepsMain.put h rfl (TaskMain.waitOff ht rfl rfl rfl rfl (by kmn_dec))
    · exact h

/-- `passAttested`'s first part writes the task's heads, no more: its own pull request and wait are kept, and the
loader's ancestry fact only at the passed head it was about (where it writes a new passed head the fact falls,
ProgressProof's control_flag_outlives_head). -/
theorem passRecorded_kept (st : Stepping) (ti : Nat) :
    onMainByOwnPullRequest (SettleFrame.passRecorded st ti).1 = onMainByOwnPullRequest (st.s.tasks.getD ti default) ∧
    ((SettleFrame.passRecorded st ti).1.passedHeadOnMain = true →
      (st.s.tasks.getD ti default).passedHeadOnMain = true ∧
        (SettleFrame.passRecorded st ti).1.passedHead = (st.s.tasks.getD ti default).passedHead) ∧
    (SettleFrame.passRecorded st ti).1.pullMergedIntoIssueBase =
      (st.s.tasks.getD ti default).pullMergedIntoIssueBase ∧
    (SettleFrame.passRecorded st ti).1.wait = (st.s.tasks.getD ti default).wait := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> split <;> split <;>
      refine ⟨rfl, fun h => ?_, rfl, rfl⟩ <;>
      first
        | exact ⟨h, rfl⟩
        | (simp only [Bool.and_eq_true, beq_iff_eq] at h; exact ⟨h.1, h.2⟩)
        | simp_all
  · exact ⟨rfl, fun h => ⟨h, rfl⟩, rfl, rfl⟩

theorem KeepsMain.passAttested {a x : Stepping} {ti : Nat} (h : KeepsMain a x) :
    KeepsMainP a (passAttested x ti) := by
  show KeepsMain a (Workflow.passAttested x ti).2
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  have hline := (shape_eq (passRecorded_shape x ti)).2.2
  have hat := C5Reach.passRecorded_at x ti
  obtain ⟨hown, hfl, hpm, hw⟩ := passRecorded_kept x ti
  refine KeepsMain.passGate h
    (TaskMain.record (h.task ti) (passRecorded_shape x ti) hown hfl hpm (SettleFrame.passRecorded_state x ti) hw hat)
    fun hls => ?_
  rw [hat, Rows.stepAt_congr hline]
  unfold SettleFrame.lastStepOf at hls
  simp only [Bool.and_eq_true] at hls
  exact phase_of_isStepPlace hls.1

/-- A move on (Go `moveOnWithApproval`, `core/workflow/step.go:332-359` at c2101c3a) of the task at `ti`, which stands
at a step of its line that is no merge: the binding of an approval it may emit writes no task; past its line it does
not merge; else it moves one place on, waiting for nothing. -/
theorem KeepsMain.moveOnWithApproval {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} {pull : Int64} (h : KeepsMain a x)
    (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hph : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Merging) :
    KeepsMain a (moveOnWithApproval x ti c n w head pull) := by
  have hti : ti < x.s.tasks.length := by
    refine Nat.lt_of_not_le fun hn => ?_
    rw [getD_default_of_le hn] at hok
    exact absurd hok (by kmn_dec)
  have hp : KeepsMain a (Workflow.passAttested x ti).2 := KeepsMain.passAttested h
  have hti' : ti < (Workflow.passAttested x ti).2.s.tasks.length := by rw [hp.2.2.1, ← h.2.2.1]; exact hti
  have hat := C5Reach.passAttested_at x ti hti
  have hline : ((Workflow.passAttested x ti).2.s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line :=
    (shape_eq (((hp.task ti).1).trans (h.task ti).1.symm)).2.2
  have hstep : stepAt ((Workflow.passAttested x ti).2.s.tasks.getD ti default)
      ((Workflow.passAttested x ti).2.s.tasks.getD ti default).«at» =
      stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» := by
    rw [hat, Rows.stepAt_congr hline]
  obtain ⟨hL, -, hN⟩ := hp.line hti'
  ok_unfold [Workflow.moveOnWithApproval]
  repeat' kmn_step
  all_goals first
    | (refine TaskMain.unmerging (hp.task ti) rfl rfl rfl rfl rfl ?_
       show merges ((Workflow.passAttested x ti).2.s.tasks.getD ti default) = false
       cases hm : merges ((Workflow.passAttested x ti).2.s.tasks.getD ti default)
       · rfl
       · exfalso
         exact not_past_of_step hL hN (by rw [hstep]; exact hok) (by rw [hstep]; exact hph) hm (by assumption))
    | (have hcl := C5Reach.passAttested_clears x ti (by simpa using ‹¬ (Workflow.passAttested x ti).1 = true›)
       first
         | exact TaskMain.waitOff (hp.task ti) rfl rfl rfl rfl (by rw [hcl]; decide)
         | exact KeepsMain.enter_at hp hti' rfl (TaskMain.waitOff (hp.task ti) rfl rfl rfl rfl (by rw [hcl]; decide)))

/-- Go's `moveOn` (`core/workflow/step.go:328-330` at c2101c3a): `moveOnWithApproval` binding no approval. -/
theorem KeepsMain.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsMain a x) (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hph : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Merging) :
    KeepsMain a (moveOn x ti c n w) :=
  KeepsMain.moveOnWithApproval h hok hph

/-- The end of a hold as a refusal (`endHold`): the task, its wait cleared and its pass count raised, in its state and
with its own pull request's facts, entered again at its place. -/
theorem KeepsMain.endHold {a x : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : KeepsMain a x)
    (hti : ti < x.s.tasks.length) : KeepsMain a (endHold x ti reason w) := by
  have hT : TaskMain a.s ti
      { x.s.tasks.getD ti default with wait := "", pass := (x.s.tasks.getD ti default).pass + 1 } :=
    TaskMain.waitOff (h.task ti) rfl rfl rfl rfl (by kmn_dec)
  have hP : KeepsMain a { x with s.tasks := (putTask x.s.tasks ti
      { x.s.tasks.getD ti default with wait := "", pass := (x.s.tasks.getD ti default).pass + 1 }) } :=
    KeepsMain.put h rfl hT
  have hE : EnterMain a
      { x.s.tasks.getD ti default with wait := "", pass := (x.s.tasks.getD ti default).pass + 1 } :=
    EnterMain.waitOff (KeepsMain.fresh_at h hti) rfl rfl rfl rfl (by kmn_dec)
  unfold Workflow.endHold
  exact KeepsMain.emit (KeepsMain.enter hP hE)

/-- The end of a hold as work on main (`applyOnMain`) of the task at `ti`, which stands at a step of its line that is
no merge: a move on (`KeepsMain.moveOn`), then its passed head written, the loader's ancestry fact kept only at the
head it was about (`TaskMain.record`). -/
theorem KeepsMain.applyOnMain {a x : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice}
    {w : StepRecord} {head : String} (h : KeepsMain a x)
    (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hph : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Merging) :
    KeepsMain a (applyOnMain x at' ti c n w head) := by
  have hm : KeepsMain a (Workflow.moveOn { x with s.movedAt := at' } ti c n w) :=
    KeepsMain.moveOn (KeepsMain.mk h rfl) hok hph
  unfold Workflow.applyOnMain
  refine KeepsMain.put hm rfl (TaskMain.record (hm.task ti) rfl rfl ?_ rfl rfl rfl rfl)
  intro hf
  simp only [Bool.and_eq_true, beq_iff_eq] at hf
  exact ⟨hf.1, hf.2⟩

/-- One failed input's return: its task written running at its last implementation step, then entered. -/
theorem KeepsMain.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {reviewBody : String}
    {id : String} (h : KeepsMain a p) : KeepsMain a (returnInputStep p t row carried reviewBody id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · have hT : TaskMain a.s (taskIndex p.s.tasks id).1 (returnedInput p.s id) := by
      unfold returnedInput
      exact TaskMain.plain (h.task _) rfl rfl rfl (by kmn_dec) (by kmn_dec) (by kmn_dec)
    exact KeepsMain.markAgentWait (KeepsMain.oweFailedFrom
      (KeepsMain.enter (KeepsMain.put (KeepsMain.leftFrom h) rfl hT) (by
        show TaskMain a.s (taskIndex a.s.tasks (returnedInput p.s id).id).1 _
        have hid : (returnedInput p.s id).id = (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id := rfl
        rw [hid, ← h.index, Rows.taskIndex_getD_self]
        exact hT)))

/-- The settle's return of a task: written running at its last implementation step, then entered. -/
theorem KeepsMain.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsMain a p) :
    KeepsMain a (returnMoved p id why) := by
  unfold Workflow.returnMoved
  dsimp only
  have hT : TaskMain a.s (taskIndex p.s.tasks id).1 (returnedInput p.s id) := by
    unfold returnedInput
    exact TaskMain.plain (h.task _) rfl rfl rfl (by kmn_dec) (by kmn_dec) (by kmn_dec)
  exact KeepsMain.markAgentWait (KeepsMain.oweFailedFrom
    (KeepsMain.enter (KeepsMain.put (KeepsMain.leftFrom h) rfl hT) (by
      show TaskMain a.s (taskIndex a.s.tasks (returnedInput p.s id).id).1 _
      have hid : (returnedInput p.s id).id = (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id := rfl
      rw [hid, ← h.index, Rows.taskIndex_getD_self]
      exact hT)))

/-- The settle's last pass returns or rejoins tasks, and makes none verifying or done; while a task verifies it holds
the task it would return, which writes its wait alone (`waitVerifying`). -/
theorem KeepsMain.returnLacking {a x : Stepping} (h : KeepsMain a x) : KeepsMain a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact kmn_forIn h fun t _ p hp => by
      show KeepsMain a (lackingStep x.s t p)
      unfold lackingStep
      split
      · split
        · exact KeepsMain.waitVerifying hp
        · exact KeepsMain.returnMoved hp
      · split
        · exact KeepsMain.rejoinAttester hp
        · exact hp

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`; since c2101c3a
with the return's `reason`): the task waits for its attestation at an attesting step, which is no merge. -/
theorem KeepsMain.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} {reason : String} (h : KeepsMain a x) :
    KeepsMainP a (returnAttested x ti c reason) := by
  show KeepsMain a (Workflow.returnAttested x ti c reason).2
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor x ti ≠ [] := by
    intro hn
    rw [hn] at hf
    exact hf rfl
  have hti : ti < x.s.tasks.length := by
    refine Nat.lt_of_not_le fun hn => ?_
    rw [getD_default_of_le hn] at hins
    exact List.not_mem_nil (mem_of_stepAt_attests (attests_of_attestedInputs hins))
  have hatt := attests_of_attestedInputs hins
  have hph : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Merging :=
    (h.line hti).2.1 _ (mem_of_stepAt_attests hatt) hatt
  have htells : KeepsMain a (failedTells (Workflow.waitAttestation x ti) (x.s.tasks.getD ti default)
      (toldFor x ti)) := by
    unfold failedTells
    exact forIn_inv (KeepsMain a) (KeepsMain.waitAttestation h hph) fun _ _ p hp => KeepsMain.tellInputHead hp
  rcases Bool.eq_false_or_eq_true (aTaskVerifies x.s.tasks) with hv | hv
  -- while a task verifies the failed inputs are held, each hold writing one task's wait
  · rw [returnAttested_held_trace x ti c reason ha himp hins hf' hv]
    exact holdInputs_inv (KeepsMain a) (fun _ _ hp => KeepsMain.waitVerifying hp) _ _ htells
  · rw [returnAttested_input_trace x ti c reason ha himp hins hf' hv, returnInputTrace_loop]
    exact forIn_inv (KeepsMain a) htells fun _ _ p hp => KeepsMain.returnInputStep hp

/-- A return of the step's own task `ti`, which stands in the list: it writes the task at an earlier place, waiting
for nothing, its state kept, where the attested work claims nothing. -/
theorem KeepsMain.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsMain a x) (hti : ti < x.s.tasks.length) :
    KeepsMain a (returnWork x ti rt c reason n w) := by
  have hr : KeepsMain a (Workflow.returnAttested x ti c reason).2 := KeepsMain.returnAttested h
  have hti' : ti < (Workflow.returnAttested x ti c reason).2.s.tasks.length := by
    rw [hr.2.2.1, ← h.2.2.1]; exact hti
  ok_unfold [Workflow.returnWork]
  repeat' kmn_step
  -- The return enters the task running (Go 3b377c07): not passed, not done, waiting for nothing (`TaskMain.plain`),
  -- which `kmn_step` may already close, leaving the stepping the return starts from (`hr`).
  all_goals first
    | exact hr
    | exact TaskMain.waitOff (hr.task ti) rfl rfl rfl rfl (by kmn_dec)
    | exact TaskMain.plain (hr.task ti) rfl rfl rfl (by kmn_dec) (by kmn_dec) (by kmn_dec)
    | (show TaskMain a.s (taskIndex a.s.tasks _).1 _
       rw [← hr.index, Rows.taskIndex_nodup hr.nodup hti']
       first
         | exact TaskMain.waitOff (hr.task ti) rfl rfl rfl rfl (by kmn_dec)
         | exact TaskMain.plain (hr.task ti) rfl rfl rfl (by kmn_dec) (by kmn_dec) (by kmn_dec))

theorem KeepsMain.releaseHeldRetro {a x : Stepping} (h : KeepsMain a x) : KeepsMain a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' kmn_step
  all_goals
    rename_i ti y hy hc _ _
    by_cases hti : ti < y.s.tasks.length
    · exact KeepsMain.enter_at hy hti rfl
        (TaskMain.stateSet (hy.task ti) rfl rfl rfl (by kmn_dec) (by kmn_dec) rfl rfl)
    · exfalso
      rw [getD_default_of_le (by omega)] at hc
      exact hc (by kmn_dec)

namespace DoneKept

/-- A task that stands at its review step stands at a step of its line that is no merge. -/
theorem reviewing_step {T : Task} (h : standing T = Reviewing) :
    (stepAt T T.«at»).2 = true ∧ (stepAt T T.«at»).1.phase ≠ Merging := by
  unfold standing at h
  split at h
  · rcases hs : stepAt T T.«at» with ⟨step, ok⟩
    rw [hs] at h
    cases ok
    · exact absurd h.symm (by decide : Reviewing ≠ Admitted)
    · exact ⟨rfl, fun hm => absurd (h.symm.trans hm) (by decide)⟩
  · split at h
    · exact absurd h.symm (by decide : Reviewing ≠ Held)
    · split at h
      · exact absurd h.symm (by decide : Reviewing ≠ AwaitingChildren)
      · split at h
        · exact absurd h.symm (by decide : Reviewing ≠ Verifying)
        · exact absurd h.symm (by decide : Reviewing ≠ Done)

/-- A round that rejects or approves stands: `reviewRound` reads the open default round of a task whose round does not
stand. -/
theorem roundStands_of_outcome {s : State} {t : Task} {row : Row} {at' : Core.Time} {o : RoundOutcome}
    (ho : ((reviewRound s t row at').outcome == o) = true) (hd : ((default : Round).outcome == o) = false) :
    roundStands t = true := by
  cases hrs : roundStands t
  · have e : reviewRound s t row at' = default := by unfold reviewRound; simp [hrs]
    rw [e, hd] at ho
    exact absurd ho (by decide)
  · rfl

/-- S3: a round that rejects or approves, off a rerun of the review step at the merge (`reviewRerun`), is of a task that
stands at its review step: at a step of its line that is no merge. -/
theorem reviewing_of_round {s : State} {t : Task} {row : Row} {at' : Core.Time} {o : RoundOutcome}
    (ho : ((reviewRound s t row at').outcome == o) = true) (hd : ((default : Round).outcome == o) = false)
    (hr : ¬ reviewRerun t = true) : (stepAt t t.«at»).2 = true ∧ (stepAt t t.«at»).1.phase ≠ Merging := by
  have hs := roundStands_of_outcome ho hd
  unfold roundStands at hs
  simp only [Bool.or_eq_true, beq_iff_eq] at hs
  rcases hs with hs | hs
  · exact reviewing_step hs
  · exact absurd hs hr

end DoneKept

/-- The tell of a rejection on work on main writes no task (`tellRejection_tasks`). -/
theorem KeepsMain.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String}
    (h : KeepsMain a x) : KeepsMain a (tellRejection x t row other by_) :=
  KeepsMain.same h (tellRejection_tasks x t row other by_)

set_option maxHeartbeats 1000000 in
/-- A reviewer's round of the task at `ti`, which stands in the list. It moves the task on only where the round rejects
or approves off a rerun of the review step at the merge (`reviewRerun`), so where the task stands at its review step, a
step of its line that is no merge (`reviewing_of_round`); since c2101c3a an approved round's move binds the approval
(`moveOnWithApproval`). S3: a rejection on work on main tells the reviewer first (`tellRejection`) and moves the task on
or passes its rerun (`rerunPassed`); a rejection at a rerun leaves the merge's reruns (`clearReruns`) and returns the
task; a stuck round is told (`tellStuck`). -/
theorem KeepsMain.settleRound {a x : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsMain a x) (hti : ti < x.s.tasks.length) :
    KeepsMain a (settleRound x ti row by_ at' c n w) := by
  have hmove : ∀ X : Stepping, X.s.tasks = x.s.tasks → KeepsMain a X → ∀ o : RoundOutcome,
      ((reviewRound x.s (x.s.tasks.getD ti default) row at').outcome == o) = true →
      ((default : Round).outcome == o) = false → ¬ reviewRerun (x.s.tasks.getD ti default) = true →
      ∀ c n w hd pl, KeepsMain a (Workflow.moveOnWithApproval X ti c n w hd pl) :=
    fun X hX hk o ho hd hr c n w _ _ => by
      obtain ⟨hok, hph⟩ := reviewing_of_round ho hd hr
      exact KeepsMain.moveOnWithApproval hk (by rw [hX]; exact hok) (by rw [hX]; exact hph)
  have hmove0 : ∀ X : Stepping, X.s.tasks = x.s.tasks → KeepsMain a X → ∀ o : RoundOutcome,
      ((reviewRound x.s (x.s.tasks.getD ti default) row at').outcome == o) = true →
      ((default : Round).outcome == o) = false → ¬ reviewRerun (x.s.tasks.getD ti default) = true →
      ∀ c n w, KeepsMain a (Workflow.moveOn X ti c n w) :=
    fun X hX hk o ho hd hr c n w => hmove X hX hk o ho hd hr c n w "" 0
  unfold Workflow.settleRound
  dsimp only
  obtain ⟨⟨-, heR⟩, -⟩ := rejectedAttestation_shape x (x.s.tasks.getD ti default) row
  obtain ⟨⟨-, heA⟩, -⟩ := approveAttestation_shape x (x.s.tasks.getD ti default) row
  have htR : (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [heR]
  have htA : (approveAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [heA]
  have hR : KeepsMain a (rejectedAttestation x (x.s.tasks.getD ti default) row).2 := KeepsMain.same h htR
  have hA : KeepsMain a (approveAttestation x (x.s.tasks.getD ti default) row).2 := KeepsMain.same h htA
  have hti' : ti < (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks.length := by
    rw [htR]; exact hti
  generalize rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR htR hti' ⊢
  generalize approveAttestation x (x.s.tasks.getD ti default) row = P at hA htA ⊢
  obtain ⟨rb, R2⟩ := R
  obtain ⟨pb, P2⟩ := P
  dsimp only at hR htR hti' hA htA ⊢
  have hti'' : ti < (Workflow.clearReruns R2 ti).s.tasks.length := by
    simp only [Workflow.clearReruns, putTask, List.length_set]; exact hti'
  have hdR : ((default : Round).outcome == RoundOutcome.roundRejected) = false := by decide
  have hdA : ((default : Round).outcome == RoundOutcome.roundApproved) = false := by decide
  repeat' split
  all_goals (try dsimp only [Id.run_pure])
  all_goals first
    | with_reducible exact KeepsMain.tellRejection h
    | with_reducible exact KeepsMain.rerunPassed (KeepsMain.tellRejection h)
    | with_reducible exact hmove0 _ (tellRejection_tasks _ _ _ _ _) (KeepsMain.tellRejection h) _ ‹_› hdR ‹_› _ _ _
    | with_reducible exact KeepsMain.roundOpens (KeepsMain.tellRejection hR)
    | with_reducible exact KeepsMain.returnWork (KeepsMain.clearReruns hR) hti''
    | with_reducible exact KeepsMain.returnWork hR hti'
    | with_reducible exact KeepsMain.rerunPassed h
    | with_reducible exact KeepsMain.roundOpens hA
    | with_reducible exact hmove _ htA hA _ ‹_› hdA ‹_› _ _ _ _ _
    | with_reducible exact KeepsMain.roundOpens (KeepsMain.tellStuck h)
    | with_reducible exact KeepsMain.roundOpens h

set_option maxHeartbeats 1000000 in
/-- S3: the round after a pull-request event: the row's deferral read, then the round settles where the task's round
stands (`settleRound`), then its obligation ends (`endRound`; 4acf7572 deleted the round's own read of GitHub's merge
state). -/
theorem KeepsMain.roundAfter {a x : Stepping} {ti : Nat} {by_ : String} (h : KeepsMain a x)
    (hti : ti < x.s.tasks.length) : KeepsMain a (roundAfter x ti by_) := by
  have hT : ∀ y : Stepping, KeepsMain a y → KeepsMain a (Workflow.endRound y ti) :=
    fun _ hy => KeepsMain.endRound hy
  unfold Workflow.roundAfter
  dsimp only [Id.run]
  split
  · split <;> first
      | exact hT _ (KeepsMain.settleRound h hti)
      | exact hT _ (KeepsMain.settleRound (KeepsMain.mk h rfl) hti)
  · exact hT _ h

/-! S3: the functions of the widened `pull_request` event (the review event and the change). -/

theorem KeepsMain.withdrawAgentWaits {a x : Stepping} {which : AgentWaiter → Bool} {by_ : Core.Withdrawal}
    (h : KeepsMain a x) : KeepsMain a (withdrawAgentWaits x which by_) := by
  ok_unfold [Workflow.withdrawAgentWaits]
  repeat' kmn_step

theorem KeepsMain.supersedeReruns {a x : Stepping} {t : Task} (h : KeepsMain a x) :
    KeepsMain a (supersedeReruns x t) := by
  ok_unfold [Workflow.supersedeReruns]
  repeat' kmn_step

theorem KeepsMain.rerunAgain {a x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : KeepsMain a x) : KeepsMain a (rerunAgain x ti why stale newCommit) := by
  ok_unfold [Workflow.rerunAgain]
  repeat' kmn_step

theorem KeepsMain.resetApproval {a x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : KeepsMain a x) : KeepsMain a (resetApproval x ti why stale newCommit) := by
  ok_unfold [Workflow.resetApproval]
  repeat' kmn_step

theorem KeepsMain.resetOn {a x : Stepping} {ti : Nat} {o : OwnEvent} (h : KeepsMain a x) :
    KeepsMain a (resetOn x ti o) := by
  ok_unfold [Workflow.resetOn]
  repeat' kmn_step

theorem KeepsMain.startApproval {a x : Stepping} {d : ReviewDecision} {rv : Review} (h : KeepsMain a x) :
    KeepsMain a (startApproval x d rv) := by
  ok_unfold [Workflow.startApproval]
  repeat' kmn_step

theorem KeepsMain.decideEach {a x : Stepping} {t : Task} {rv : Review} {d : ReviewDecision} {own : Bool} {li : Nat}
    {linked : Bool} {entry : Run} (h : KeepsMain a x) : KeepsMain a (decideEach x t rv d own li linked entry) := by
  ok_unfold [Workflow.decideEach]
  repeat' kmn_step

/-- Go's `carryLegacyApproval` (`core/workflow/approval.go:531-550` at c2101c3a) writes the approval, or the reason and
the reviewer's rerun (`rerunAgain`): no task but the task's reruns. -/
theorem KeepsMain.carryLegacyApproval {a x : Stepping} {ti : Nat} {from_ : String} (h : KeepsMain a x) :
    KeepsMain a (carryLegacyApproval x ti from_) := by
  ok_unfold [Workflow.carryLegacyApproval]
  repeat' kmn_step

/-- A change of a pull request of the task: since c2101c3a a head move that is no new work carries a pre-upgrade
approval (`carryLegacyApproval`). -/
theorem KeepsMain.changeOn {a x : Stepping} {ti : Nat} {p : PullRequestEvent} (h : KeepsMain a x) :
    KeepsMain a (changeOn x ti p) := by
  ok_unfold [Workflow.changeOn]
  repeat' kmn_step

set_option maxHeartbeats 4000000 in
/-- The review event: since c2101c3a it has no branch outside the round, so it returns no task (Go `reviewOn`,
`core/workflow/approval.go:397-500` at c2101c3a). -/
theorem KeepsMain.reviewOn {a x : Stepping} {ti : Nat} {rv : Review} (h : KeepsMain a x) :
    KeepsMain a (reviewOn x ti rv) := by
  ok_unfold [Workflow.reviewOn]
  repeat' kmn_step

/-- info: 'Workflow.KeepsMain.moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeepsMain.moveOn
/-- info: 'Workflow.KeepsMain.settleRound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeepsMain.settleRound

end Workflow
