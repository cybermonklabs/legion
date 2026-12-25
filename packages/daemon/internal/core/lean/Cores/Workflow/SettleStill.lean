import Cores.Workflow.GateNotice
import Cores.Workflow.SettleFinished

/-!
# A pass that moves no task leaves a state the next pass keeps

The settle of the attestations repeats its pass until a pass changes nothing. This module proves the step the bound
(`SettleFixpoint.settle_bound`) needs: where the pass from `x` moves no task on (`NoMove`:
each task the rule moves on is held at the merge's gate), the pass from its output changes nothing
(`pass_after_still`).

The finish leaves its state *finished* (`SettleFinished.lean`: `Finished`, `rounds_finished`), and a rejoin, or while a
task verifies the hold of a task waiting for that verifying (`waitVerifying`), keeps it so; so do a queued read and a
told stall, which write no task. A pass that moves no task keeps its state finished: a hold's gate read on a finished
state is its ancestry read alone. So the next pass's finish changes nothing; its rule rejoins nothing (a task the rule
rejoins on the output was rejoined by the pass, and a rejoined task waits for its join) and holds nothing anew (a task it
holds was held by the pass, and waits for the verifying already); each task it moves on is one the pass held at the
gate, whose gate stays shut (a rejoin or a hold opens no gate) and whose ancestry read is asked already; and each task
whose read it would queue or whose stall it would tell (`Gated`) is one whose read the pass asked or whose stall it told
already, where no task verifies (`TellsKept`); where one does, the pass held it already, or left it where its line has
no attesting place, as the next pass does. The pass asks no forward read: only the last pass asks one (`readForward`, in
`returnLacking`).
-/

namespace Workflow

namespace SettleStill

open SettleFrame SettleAttest RejoinMono

set_option linter.unusedSimpArgs false

/-! ## A pass that moves no task on -/

/-- The pass from `x` moves no task on: each task the rule moves on is held at the merge's gate. -/
def NoMove (x : Stepping) : Prop :=
  ∀ k, k < x.s.tasks.length → SettleAttest.MovesOn x.s (x.s.tasks.getD k default) →
    GateRead (x.s.tasks.getD k default) ∧ ¬ GateOpensAt (settleAt x k) k

/-- Task `j` of `x` rejoins by the rule, its first attesting place on its line, while no task of `x` verifies (a pass
that moves no task makes none verify, so the guard of `rejoinAttester` reads `x` alike at each task). -/
def RuleRejoins (x : Stepping) (j : Nat) : Prop :=
  Rejoins x.s (x.s.tasks.getD j default) ∧
    (stepAt (x.s.tasks.getD j default) (firstAttesting (x.s.tasks.getD j default))).2 = true ∧
    aTaskVerifies x.s.tasks = false

instance (x : Stepping) (j : Nat) : Decidable (RuleRejoins x j) := by unfold RuleRejoins; infer_instance

/-- Task `t` waits settled at a stale join that the rule neither rejoins nor moves on: its read is queued
(`QueuesRead`), or its stall told (`TellsUnreadStalled`, `TellsWorkStalled`). -/
def Gated (s : State) (t : Task) : Prop := QueuesRead s t ∨ TellsUnreadStalled s t ∨ TellsWorkStalled s t

instance (s : State) (t : Task) : Decidable (Gated s t) := by unfold Gated; infer_instance

/-- Task `j` of `x` goes back by the rule, or has its read queued or its stall told (`Gated`), its first attesting place
on its line, while a task of `x` verifies: nothing re-attests while a task verifies, so the settle holds it waiting for
that verifying instead, where it passed or runs and waits for its attestation (`waitVerifying`, `GateStepResult`). -/
def RuleHeld (x : Stepping) (j : Nat) : Prop :=
  (Rejoins x.s (x.s.tasks.getD j default) ∨ Gated x.s (x.s.tasks.getD j default)) ∧
    (stepAt (x.s.tasks.getD j default) (firstAttesting (x.s.tasks.getD j default))).2 = true ∧
    aTaskVerifies x.s.tasks = true

instance (x : Stepping) (j : Nat) : Decidable (RuleHeld x j) := by unfold RuleHeld; infer_instance

/-- The pass tells the stall of task `j` of `x`: where no read of its head can be queued, or the work its blocked join
lacks, while no task of `x` verifies. -/
def RuleTells (x : Stepping) (j : Nat) : Prop :=
  (TellsUnreadStalled x.s (x.s.tasks.getD j default) ∨ TellsWorkStalled x.s (x.s.tasks.getD j default)) ∧
    aTaskVerifies x.s.tasks = false

/-- What the pass from `x` leaves of task `j` of the finish's output: rejoined where the rule rejoins it, as the hold
leaves it where the rule takes it while a task verifies (`verifyingHeld`), else as the finish left it. -/
def after (x : Stepping) (j : Nat) : Task :=
  if RuleRejoins x j then Rejoined ((finishAttested x).s.tasks.getD j default)
  else if RuleHeld x j then verifyingHeld ((finishAttested x).s.tasks.getD j default)
  else (finishAttested x).s.tasks.getD j default

/-- What the pass's readers read of a state but its tasks, rows, told messages, owed starts and effects. -/
structure Keeps (a b : State) : Prop where
  evidence : b.evidence = a.evidence
  attests : b.attests = a.attests
  runs : b.runs = a.runs
  issue : b.issue = a.issue
  generation : b.generation = a.generation
  lingers : b.lingers = a.lingers

theorem Keeps.told3 {a b : Stepping} (h : Told3 a b) : Keeps a.s b.s := by
  obtain ⟨h1, -, -⟩ := h
  exact ⟨by rw [h1], by rw [h1], by rw [h1], by rw [h1], by rw [h1], by rw [h1]⟩

theorem Keeps.trans {a b c : State} (h1 : Keeps a b) (h2 : Keeps b c) : Keeps a c :=
  ⟨h2.1.trans h1.1, h2.2.trans h1.2, h2.3.trans h1.3, h2.4.trans h1.4, h2.5.trans h1.5, h2.6.trans h1.6⟩

theorem keeps_rejoinedFrom {X : Stepping} {k : Nat} {carried : Bool} (hv : aTaskVerifies X.s.tasks = false) :
    Keeps X.s (rejoinedFrom X k carried).s := by
  have hS := (rejoinedFrom_quiet X k (carried := carried) hv).1
  exact ⟨by rw [hS], by rw [hS], by rw [hS], by rw [hS], by rw [hS], by rw [hS]⟩

theorem keeps3_finish (x : Stepping) : Keeps3 x.s (finishAttested x).s :=
  finishRounds_inv (fun y => Keeps3 x.s y.s) (fun y hy => hy.trans (keeps3_finishPass y)) _ _ (Keeps3.refl _)

theorem keeps_finish (x : Stepping) : Keeps x.s (finishAttested x).s := by
  have h3 := keeps3_finish x
  unfold Keeps3 at h3
  exact ⟨by rw [h3], by rw [h3], by rw [h3], by rw [h3], by rw [h3], by rw [h3]⟩

/-- The told record of a stall reads of the state only its issue and generation, which `Keeps` keeps. -/
theorem stallTold_keeps {a b : State} (h : Keeps a b) (t : Task) : stallTold b t = stallTold a t := by
  unfold stallTold
  rw [h.issue, h.generation]

/-- The rows of each task the pass has not rejoined before task `k` are as `x` holds them: a rejoin clears the rows of
its own task's entered step alone (`rejoinedFrom`). -/
def RowsKept (x : Stepping) (k : Nat) (c : Stepping) : Prop :=
  ∀ id, (∀ j, j < k → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ id) →
    ∀ p r, rowOf c.s.rows id p r = rowOf x.s.rows id p r

/-- The told record of each stall the pass told before task `k` (`RuleTells`) stands in `c` (`stallTold`). -/
def TellsKept (x : Stepping) (k : Nat) (c : Stepping) : Prop :=
  ∀ j, j < k → RuleTells x j → stallTold x.s (x.s.tasks.getD j default) ∈ c.s.told

/-- The stepping the pass from `x` holds at task `k`, for a pass that moves no task: each task before `k` as the pass
leaves it (`after`), each other as the finish left it; finished; the rows of each task not rejoined and the rest
kept; and the told record of each stall told before `k`. -/
def Claim (x : Stepping) (k : Nat) (c : Stepping) : Prop :=
  c.s.tasks.length = x.s.tasks.length ∧
  (∀ j, j < x.s.tasks.length →
    c.s.tasks.getD j default = if j < k then after x j else (finishAttested x).s.tasks.getD j default) ∧
  Finished c ∧ Keeps x.s c.s ∧ RowsKept x k c ∧ TellsKept x k c

theorem RowsKept.succ {x c : Stepping} {k : Nat} (h : RowsKept x k c) : RowsKept x (k + 1) c :=
  fun id hid => h id fun j hj hr => hid j (Nat.lt_succ_of_lt hj) hr

theorem RowsKept.told3 {x c c' : Stepping} {k : Nat} (h : RowsKept x k c) (h3 : Told3 c c') : RowsKept x k c' := by
  intro id hid p r
  rw [show c'.s.rows = c.s.rows by rw [h3.1]]
  exact h id hid p r

/-- A step that keeps the told records, and records the stall of task `k` where the pass tells it, keeps `TellsKept`. -/
theorem TellsKept.step {x c c' : Stepping} {k : Nat} (h : TellsKept x k c)
    (hsub : ∀ m ∈ c.s.told, m ∈ c'.s.told)
    (hk : RuleTells x k → stallTold x.s (x.s.tasks.getD k default) ∈ c'.s.told) : TellsKept x (k + 1) c' := by
  intro j hj ht
  by_cases hjk : j = k
  · subst hjk
    exact hk ht
  · exact hsub _ (h j (by omega) ht)

theorem rule_finish {x : Stepping} {k : Nat} (hk : k < x.s.tasks.length)
    (hr : Rejoins x.s (x.s.tasks.getD k default)) :
    (finishAttested x).s.tasks.getD k default = x.s.tasks.getD k default := by
  rcases hr with hr | hr | hr
  · exact finishAttested_keeps x hk hr.2.2.1
  · exact ((whole_finishAttested x).2 k).of_ne (by rw [hr.2.1.1]; decide)
  · exact ((whole_finishAttested x).2 k).of_ne (by rw [hr.2.2.1]; decide)

theorem moves_finish {x : Stepping} {k : Nat} (hm : SettleAttest.MovesOn x.s (x.s.tasks.getD k default)) :
    (finishAttested x).s.tasks.getD k default = x.s.tasks.getD k default :=
  ((whole_finishAttested x).2 k).of_ne (by rw [hm.1.1]; decide)

theorem moves_not_rule {s : State} {t : Task} (hm : SettleAttest.MovesOn s t) : ¬ Rejoins s t := by
  rintro (h | h | h)
  · rcases h.2.2.2.1 with hp | ⟨-, hw, -⟩
    · rw [hm.1.1] at hp; exact absurd hp (by decide)
    · rw [hm.1.2.1] at hw; exact absurd hw (by decide)
  · exact hm.2.1 ⟨h.1, h.2.2.imp_right (Or.imp_right And.left)⟩
  · exact h.2.2.2.2.2.2.1 hm.1.2.2.2.2

theorem rule_implements {s : State} {t : Task} (hr : Rejoins s t) : implements t = false := by
  rcases hr with h | h | h <;> exact h.1

theorem rule_not_done {s : State} {t : Task} (hr : Rejoins s t) : isDone t = false := by
  rcases hr with h | h | h
  · rcases h.2.2.2.1 with hp | ⟨hp, -⟩ <;> (unfold isDone; rw [hp]; decide)
  · unfold isDone; rw [h.2.1.1]; decide
  · unfold isDone; rw [h.2.2.1]; decide

theorem not_rule_done {s : State} {t : Task} (hd : t.state = TaskDone) : ¬ Rejoins s t :=
  fun h => absurd (rule_not_done h) (by simp [isDone, hd])

theorem gated_settled {s : State} {t : Task} (h : Gated s t) : WaitsSettled s t := by
  rcases h with h | h | h <;> exact h.2.1

theorem gated_implements {s : State} {t : Task} (h : Gated s t) : implements t = false := by
  rcases h with h | h | h <;> exact h.1

theorem gated_stale {s : State} {t : Task} (h : Gated s t) : joinedCurrent s.tasks t = false := by
  rcases h with h | h | h <;> exact h.2.2.2.2.1

/-- A gated task moves on by no rule: it implements nothing and its join is no longer current. -/
theorem moves_not_gated {s : State} {t : Task} (hm : SettleAttest.MovesOn s t) : ¬ Gated s t :=
  fun h => hm.2.1 ⟨gated_implements h, Or.inr (Or.inr (gated_stale h))⟩

/-- Nor does the rule rejoin it: it waits settled at a step whose work stands, and the waiting rejoin excludes each of
the three cases (`waiting_not_queues`, `waiting_not_unread`, `waiting_not_tells`). -/
theorem gated_not_rule {s : State} {t : Task} (h : Gated s t) : ¬ Rejoins s t := by
  have hw := gated_settled h
  rintro (hr | hr | hr)
  · rcases hr.2.2.2.1 with hp | ⟨-, hw', -⟩
    · rw [hw.1] at hp; exact absurd hp (by decide)
    · rw [hw.2.1] at hw'; exact absurd hw' (by decide)
  · rcases h with h | h | h
    · exact waiting_not_queues hr h
    · exact waiting_not_unread hr h
    · exact waiting_not_tells hr h
  · exact hr.2.2.2.2.2.2.1 hw.2.2.2.2

/-- The finish leaves a task the rule rejoins or gates as it was: it is not passed with its attestation complete. -/
theorem held_finish {x : Stepping} {k : Nat} (hk : k < x.s.tasks.length)
    (hh : Rejoins x.s (x.s.tasks.getD k default) ∨ Gated x.s (x.s.tasks.getD k default)) :
    (finishAttested x).s.tasks.getD k default = x.s.tasks.getD k default := by
  rcases hh with hh | hh
  · exact rule_finish hk hh
  · exact ((whole_finishAttested x).2 k).of_ne (by rw [(gated_settled hh).1]; decide)

theorem held_implements {s : State} {t : Task} (hh : Rejoins s t ∨ Gated s t) : implements t = false := by
  rcases hh with hh | hh
  · exact rule_implements hh
  · exact gated_implements hh

/-- A rejoin at `k` keeps the rows of every task but its own; a hold while a task verifies keeps all rows. -/
theorem rowsKept_rejoin {x c : Stepping} {k : Nat} {carried : Bool} (h : RowsKept x k c)
    (hT : (c.s.tasks.getD k default).id = (x.s.tasks.getD k default).id) (hr : RuleRejoins x k) :
    RowsKept x (k + 1) (rejoinedFrom c k carried) := by
  cases hv : aTaskVerifies c.s.tasks
  case true =>
    rw [rejoinedFrom_verifying c k hv]
    intro id hid p r
    rw [held_rec c k]
    exact h.succ id hid p r
  intro id hid p r
  have hne : (c.s.tasks.getD k default).id ≠ id := by
    rw [hT]; exact hid k (Nat.lt_succ_self k) hr
  unfold rejoinedFrom
  rw [if_neg (by rw [hv]; exact Bool.false_ne_true)]
  dsimp only
  rw [rowOf_map_fix _ (fun row => by split <;> exact ⟨rfl, rfl, rfl⟩) (fun row hrow => ?_) p r]
  · exact h id (fun j hj => hid j (Nat.lt_succ_of_lt hj)) p r
  · have : (row.task == (c.s.tasks.getD k default).id) = false := by
      rw [hrow]; exact beq_eq_false_iff_ne.mpr (Ne.symm hne)
    simp only [this, Bool.false_and, Bool.false_eq_true, ↓reduceIte]

/-- Where every task of `b` that verifies is one of `a` that verifies, at its index, and none of `a` verifies, none of
`b` does. -/
theorem any_verifying_of {a b : List Task} (hl : b.length = a.length)
    (h : ∀ i, i < b.length → (b.getD i default).state = TaskVerifying → (a.getD i default).state = TaskVerifying)
    (ha : (a.any fun t => t.state == TaskVerifying) = false) : (b.any fun t => t.state == TaskVerifying) = false := by
  cases hb : b.any fun t => t.state == TaskVerifying
  · rfl
  · exfalso
    obtain ⟨u, hu, hvu⟩ := List.any_eq_true.mp hb
    obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
    have hbi : b.getD i default = b[i] := by simp [List.getD_eq_getElem?_getD, hi]
    have hia : i < a.length := by rw [← hl]; exact hi
    have hai : a.getD i default ∈ a := by simp [List.getD_eq_getElem?_getD, hia]
    have hav := h i hi (by rw [hbi]; simpa using hvu)
    have : (a.any fun t => t.state == TaskVerifying) = true :=
      List.any_eq_true.mpr ⟨_, hai, by rw [hav]; exact beq_self_eq_true _⟩
    rw [ha] at this
    exact Bool.noConfusion this

/-- The stepping the pass holds at task `k` has a task that verifies exactly where `x` has one: the finish and a
rejoin make no task verify, and a task that verifies is neither passed nor rejoined. -/
theorem claim_verifying {x c : Stepping} {k : Nat} (hQ : Claim x k c) :
    aTaskVerifies c.s.tasks = aTaskVerifies x.s.tasks := by
  obtain ⟨hlen, htasks, -, -, -⟩ := hQ
  have hF : ∀ i, ((finishAttested x).s.tasks.getD i default).state = TaskVerifying →
      (finishAttested x).s.tasks.getD i default = x.s.tasks.getD i default := fun i hvi => by
    rcases (whole_finishAttested x).2 i with h | ⟨-, h⟩
    · exact h
    · rw [h] at hvi; exact absurd hvi (by show TaskDone ≠ TaskVerifying; decide)
  have hcx : aTaskVerifies x.s.tasks = false → aTaskVerifies c.s.tasks = false := fun hx =>
    any_verifying_of hlen (fun i hi hvi => by
      rw [htasks i (by rw [← hlen]; exact hi)] at hvi
      have hvF : ((finishAttested x).s.tasks.getD i default).state = TaskVerifying := by
        split at hvi
        · unfold after at hvi
          split at hvi
          · exact absurd hvi (by show TaskRunning ≠ TaskVerifying; decide)
          · split at hvi
            · rw [held_state] at hvi; exact hvi
            · exact hvi
        · exact hvi
      rw [← hF i hvF]; exact hvF) hx
  have hxc : aTaskVerifies c.s.tasks = false → aTaskVerifies x.s.tasks = false := fun hc => by
    cases hx : aTaskVerifies x.s.tasks
    · rfl
    · exfalso
      have hnr : ∀ j, ¬ RuleRejoins x j := fun j h => by
        have h2 := h.2.2
        rw [hx] at h2
        exact Bool.noConfusion h2
      have hx' : (x.s.tasks.any fun t => t.state == TaskVerifying) = true := hx
      obtain ⟨u, hu, hvu⟩ := List.any_eq_true.mp hx'
      obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
      have hxi : x.s.tasks.getD i default = x.s.tasks[i] := by simp [List.getD_eq_getElem?_getD, hi]
      have hvx : (x.s.tasks.getD i default).state = TaskVerifying := by rw [hxi]; simpa using hvu
      have hFi : (finishAttested x).s.tasks.getD i default = x.s.tasks.getD i default :=
        ((whole_finishAttested x).2 i).of_ne (by rw [hvx]; decide)
      have hci : c.s.tasks.getD i default = x.s.tasks.getD i default := by
        rw [htasks i hi]
        split
        · unfold after; rw [if_neg (hnr i)]
          split
          · rw [hFi, held_verifying hvx]
          · exact hFi
        · exact hFi
      have hic : i < c.s.tasks.length := by rw [hlen]; exact hi
      have hmem : c.s.tasks.getD i default ∈ c.s.tasks := by simp [List.getD_eq_getElem?_getD, hic]
      have : aTaskVerifies c.s.tasks = true :=
        List.any_eq_true.mpr ⟨_, hmem, by rw [hci, hvx]; exact beq_self_eq_true _⟩
      rw [hc] at this
      exact Bool.noConfusion this
  cases hc : aTaskVerifies c.s.tasks
  · exact (hxc hc).symm
  · cases hx : aTaskVerifies x.s.tasks
    · rw [hcx hx] at hc; exact Bool.noConfusion hc
    · rfl

/-- Where no task verifies, the settle's step at a queued read or a told stall is that read or that tell
(`GateStepResult`). -/
theorem gateStep_quiet {T : Task} {k : Nat} {X normal : Stepping} (hv : aTaskVerifies X.s.tasks = false) :
    GateStepResult T k X normal = normal := by
  unfold GateStepResult
  rw [if_neg (by rw [hv]; exact Bool.false_ne_true)]

/-- Where a task verifies, it is the verifying hold, where the task's line has an attesting place. -/
theorem gateStep_verifying {T : Task} {k : Nat} {X normal : Stepping} (hv : aTaskVerifies X.s.tasks = true) :
    GateStepResult T k X normal = if (stepAt T (firstAttesting T)).2 then rejoinedFrom X k false else X := by
  unfold GateStepResult
  rw [if_pos hv]

/-- The tell writes the told records and effects alone, keeps each told record, leaves the stall's record standing, and
changes nothing where that record stands. -/
theorem gateNotice_told (x : Stepping) (t : Task) (n : Notice) :
    Told3 x (tellGateNotice x t n) ∧ stallTold x.s t ∈ (tellGateNotice x t n).s.told ∧
      (stallTold x.s t ∈ x.s.told → tellGateNotice x t n = x) := by
  rcases GateNotice.tellGateNotice_cases x t n with ⟨hm, h⟩ | ⟨hn, h⟩ <;> rw [h]
  · exact ⟨Told3.refl _, hm, fun _ => rfl⟩
  · refine ⟨told3_tellStep _ _ _, ?_, fun hm => absurd hm hn⟩
    have hput : stallTold x.s t ∈ putTold x.s.told (stallTold x.s t) := mem_put_self _ _ _
    rw [emit_eq]
    exact hput

/-- One step of a pass that moves no task keeps `Claim`; a held task's step is its ancestry read alone, or nothing
where its work is on main (`gateRead`). A gated task's step is its read queued or its stall told where no task verifies,
which writes no task, and the verifying hold where one does. -/
theorem claim_step {x c c' : Stepping} {k : Nat} (hk : k < x.s.tasks.length) (hm : NoMove x)
    (hQ : Claim x k c) (hc : c = settleAt x k) (hs : SettleStep x k c c') :
    Claim x (k + 1) c' ∧
      (SettleAttest.MovesOn x.s (x.s.tasks.getD k default) →
        (onMain (x.s.tasks.getD k default) = false → c' = queueAttestationRead c c.s (x.s.tasks.getD k default)) ∧
        (onMain (x.s.tasks.getD k default) = true → c' = c)) := by
  have hcv := claim_verifying hQ
  obtain ⟨hlen, htasks, hF, hK, hRK, hTK⟩ := hQ
  have hck : c.s.tasks.getD k default = (finishAttested x).s.tasks.getD k default := by
    rw [htasks k hk, if_neg (Nat.lt_irrefl k)]
  have hkc : k < c.s.tasks.length := by rw [hlen]; exact hk
  have same : ∀ c'' : Stepping, c''.s.tasks = c.s.tasks → ¬ RuleRejoins x k → ¬ RuleHeld x k → ∀ j,
      j < x.s.tasks.length →
      c''.s.tasks.getD j default = if j < k + 1 then after x j else (finishAttested x).s.tasks.getD j default := by
    intro c'' he hnr hnh j hj
    rw [he, htasks j hj]
    by_cases hjk : j = k
    · subst hjk
      simp only [Nat.lt_irrefl, ↓reduceIte, Nat.lt_succ_self, after, if_neg hnr, if_neg hnh]
    · by_cases hlt : j < k
      · simp only [hlt, ↓reduceIte, Nat.lt_succ_of_lt hlt]
      · simp only [hlt, ↓reduceIte, show ¬ j < k + 1 by omega]
  by_cases hr : Rejoins x.s (x.s.tasks.getD k default)
  · have hFT := rule_finish hk hr
    have hnm : ¬ SettleAttest.MovesOn x.s (x.s.tasks.getD k default) := fun h => moves_not_rule h hr
    -- the pass tells no stall of a task the rule rejoins
    have hnt : ¬ RuleTells x k := fun ht =>
      gated_not_rule (show Gated x.s (x.s.tasks.getD k default) from Or.inr ht.1) hr
    have hi : implements (c.s.tasks.getD k default) = false := by
      rw [hck, hFT]
      exact rule_implements hr
    by_cases hok : (stepAt (x.s.tasks.getD k default) (firstAttesting (x.s.tasks.getD k default))).2 = true
    · let carried := decide (RejoinsUnjoined x.s (x.s.tasks.getD k default))
      have hc' : c' = rejoinedFrom c k carried := (hs.1 hr).1 hok
      subst hc'
      by_cases hv : aTaskVerifies x.s.tasks = false
      · have hnh : ¬ RuleHeld x k := fun h => Bool.noConfusion (hv.symm.trans h.2.2)
        have hcv' : aTaskVerifies c.s.tasks = false := hcv.trans hv
        have hd : isDone (c.s.tasks.getD k default) = false := by
          rw [hck, hFT]
          exact rule_not_done hr
        refine ⟨⟨by rw [rejoinedFrom_tasks hcv', List.length_set, hlen], fun j hj => ?_,
          finished_rejoin hF hkc hi hd, hK.trans (keeps_rejoinedFrom hcv'),
          rowsKept_rejoin hRK (by rw [hck, hFT]) ⟨hr, hok, hv⟩,
          hTK.step (fun m hm' => by rw [(rejoinedFrom_quiet c k (carried := carried) hcv').1]; exact hm')
            (fun ht => absurd ht hnt)⟩, fun h => absurd h hnm⟩
        by_cases hjk : j = k
        · subst hjk
          have h1 : (rejoinedFrom c j carried).s.tasks.getD j default = Rejoined (c.s.tasks.getD j default) := by
            rw [rejoinedFrom_tasks hcv']
            simp [List.getD_eq_getElem?_getD, hkc]
          rw [h1, hck, if_pos (Nat.lt_succ_self j)]
          unfold after
          rw [if_pos ⟨hr, hok, hv⟩]
        · have : (rejoinedFrom c k carried).s.tasks.getD j default = c.s.tasks.getD j default := by
            rw [rejoinedFrom_tasks hcv']
            simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hjk)]
          rw [this, htasks j hj]
          by_cases hlt : j < k
          · simp only [hlt, ↓reduceIte, Nat.lt_succ_of_lt hlt]
          · simp only [hlt, ↓reduceIte, show ¬ j < k + 1 by omega]
      · have hvt : aTaskVerifies x.s.tasks = true := by simpa using hv
        have hnr : ¬ RuleRejoins x k := fun h => hv h.2.2
        rw [rejoinedFrom_verifying c k (hcv.trans hvt)]
        have hfr := held_rec c k
        refine ⟨⟨by rw [(waitVerifying_tasks c k).1, hlen], fun j hj => ?_,
          finished_waitVerifying hF hi, hK.trans (by rw [hfr]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩),
          fun id hid p r => ?_, hTK.step (fun m hm' => by rw [hfr]; exact hm') (fun ht => absurd ht hnt)⟩,
          fun h => absurd h hnm⟩
        · by_cases hjk : j = k
          · subst hjk
            rw [waitVerifying_getD_self _ _ hkc, hck, if_pos (Nat.lt_succ_self j)]
            unfold after
            rw [if_neg hnr, if_pos ⟨Or.inl hr, hok, hvt⟩]
          · rw [held_getD_ne c k j hjk, htasks j hj]
            by_cases hlt : j < k
            · simp only [hlt, ↓reduceIte, Nat.lt_succ_of_lt hlt]
            · simp only [hlt, ↓reduceIte, show ¬ j < k + 1 by omega]
        · rw [hfr]
          exact hRK id (fun j hj => hid j (Nat.lt_succ_of_lt hj)) p r
    · have hc' : c' = c := (hs.1 hr).2 (by simpa using hok)
      subst hc'
      exact ⟨⟨hlen, same c' rfl (fun h => hok h.2.1) (fun h => hok h.2.1), hF, hK, hRK.succ,
        hTK.step (fun _ h => h) (fun ht => absurd ht hnt)⟩, fun h => absurd h hnm⟩
  · have hnr : ¬ RuleRejoins x k := fun h => hr h.1
    by_cases hmv : SettleAttest.MovesOn x.s (x.s.tasks.getD k default)
    · have hng : ¬ Gated x.s (x.s.tasks.getD k default) := moves_not_gated hmv
      have hnh : ¬ RuleHeld x k := fun h => h.1.elim hr hng
      have hnt : ¬ RuleTells x k := fun ht => hng (Or.inr ht.1)
      obtain ⟨hg, hno⟩ := hm k hk hmv
      have hheld := ((hs.2.1 hmv).2 hg (by rw [hc]; exact hno)).2.2.2
      have hT : c.s.tasks.getD k default = x.s.tasks.getD k default := by rw [hck, moves_finish hmv]
      have hgr : c' = waitAttestation (gateRead c k) k := hheld
      unfold gateRead at hgr
      dsimp only at hgr
      rw [rounds_finished hF, hT] at hgr
      cases hon : onMain (x.s.tasks.getD k default)
      · rw [hon] at hgr
        simp only [Bool.false_eq_true, ↓reduceIte] at hgr
        have h3 := told3_queue c c.s (x.s.tasks.getD k default)
        have hq : c' = queueAttestationRead c c.s (x.s.tasks.getD k default) := by
          rw [hgr]
          apply waitAttestation_waiting
          rw [h3.tasks, hT]
          exact hmv.1.2.1
        rw [← hq] at h3
        exact ⟨⟨by rw [h3.tasks, hlen], same c' h3.tasks hnr hnh, finished_told3 hF h3,
          hK.trans (Keeps.told3 h3), (hRK.told3 h3).succ, hTK.step h3.2.1 (fun ht => absurd ht hnt)⟩,
          fun _ => ⟨fun _ => hq, fun h => absurd h (by simp)⟩⟩
      · rw [hon] at hgr
        simp only [↓reduceIte] at hgr
        have hq : c' = c := by
          rw [hgr]
          apply waitAttestation_waiting
          rw [hT]
          exact hmv.1.2.1
        subst hq
        exact ⟨⟨hlen, same c' rfl hnr hnh, hF, hK, hRK.succ, hTK.step (fun _ h => h) (fun ht => absurd ht hnt)⟩,
          fun _ => ⟨fun h => absurd h (by simp), fun _ => rfl⟩⟩
    · have hG := hs.2.2 hr hmv
      by_cases hg : Gated x.s (x.s.tasks.getD k default)
      · have hi : implements (c.s.tasks.getD k default) = false := by
          rw [hck, held_finish hk (Or.inr hg)]
          exact gated_implements hg
        by_cases hv : aTaskVerifies x.s.tasks = false
        · -- no task verifies: the read is queued or the stall told, and no task is written
          have hcv' : aTaskVerifies c.s.tasks = false := hcv.trans hv
          have hnh : ¬ RuleHeld x k := fun h => Bool.noConfusion (hv.symm.trans h.2.2)
          have h3 : Told3 c c' ∧ (RuleTells x k → stallTold x.s (x.s.tasks.getD k default) ∈ c'.s.told) := by
            rcases hg with h | h | h
            · rw [hG.1 h, gateStep_quiet hcv']
              exact ⟨told3_queue _ _ _, fun ht => ht.1.elim (fun hu => (queues_not_unread h hu).elim)
                (fun hw => (queues_not_tells h hw).elim)⟩
            · rw [hG.2.1 h, gateStep_quiet hcv']
              obtain ⟨h1, h2, -⟩ := gateNotice_told c (x.s.tasks.getD k default)
                (gateStalledNotice c.s (x.s.tasks.getD k default))
              exact ⟨h1, fun _ => by rw [← stallTold_keeps hK]; exact h2⟩
            · rw [hG.2.2.1 h, gateStep_quiet hcv']
              obtain ⟨h1, h2, -⟩ := gateNotice_told c (x.s.tasks.getD k default)
                (gateWorkStalledNotice c.s (x.s.tasks.getD k default))
              exact ⟨h1, fun _ => by rw [← stallTold_keeps hK]; exact h2⟩
          exact ⟨⟨by rw [h3.1.tasks, hlen], same c' h3.1.tasks hnr hnh, finished_told3 hF h3.1,
            hK.trans (Keeps.told3 h3.1), (hRK.told3 h3.1).succ, hTK.step h3.1.2.1 h3.2⟩, fun h => absurd h hmv⟩
        · -- a task verifies: the task is held where its line has an attesting place, else left
          have hvt : aTaskVerifies x.s.tasks = true := by simpa using hv
          have hnt : ¬ RuleTells x k := fun ht => hv ht.2
          have hres : ∃ normal, c' = GateStepResult (x.s.tasks.getD k default) k c normal := by
            rcases hg with h | h | h
            · exact ⟨_, hG.1 h⟩
            · exact ⟨_, hG.2.1 h⟩
            · exact ⟨_, hG.2.2.1 h⟩
          obtain ⟨normal, hres⟩ := hres
          rw [gateStep_verifying (hcv.trans hvt)] at hres
          by_cases hok : (stepAt (x.s.tasks.getD k default) (firstAttesting (x.s.tasks.getD k default))).2 = true
          · rw [if_pos hok, rejoinedFrom_verifying c k (hcv.trans hvt)] at hres
            subst hres
            have hfr := held_rec c k
            refine ⟨⟨by rw [(waitVerifying_tasks c k).1, hlen], fun j hj => ?_,
              finished_waitVerifying hF hi, hK.trans (by rw [hfr]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩),
              fun id hid p r => ?_, hTK.step (fun m hm' => by rw [hfr]; exact hm') (fun ht => absurd ht hnt)⟩,
              fun h => absurd h hmv⟩
            · by_cases hjk : j = k
              · subst hjk
                rw [waitVerifying_getD_self _ _ hkc, hck, if_pos (Nat.lt_succ_self j)]
                unfold after
                rw [if_neg hnr, if_pos ⟨Or.inr hg, hok, hvt⟩]
              · rw [held_getD_ne c k j hjk, htasks j hj]
                by_cases hlt : j < k
                · simp only [hlt, ↓reduceIte, Nat.lt_succ_of_lt hlt]
                · simp only [hlt, ↓reduceIte, show ¬ j < k + 1 by omega]
            · rw [hfr]
              exact hRK id (fun j hj => hid j (Nat.lt_succ_of_lt hj)) p r
          · rw [if_neg hok] at hres
            subst hres
            exact ⟨⟨hlen, same c' rfl hnr (fun h => hok h.2.1), hF, hK, hRK.succ,
              hTK.step (fun _ h => h) (fun ht => absurd ht hnt)⟩, fun h => absurd h hmv⟩
      · have hc' : c' = c := hG.2.2.2 (fun h => hg (Or.inl h)) (fun h => hg (Or.inr (Or.inl h)))
          (fun h => hg (Or.inr (Or.inr h)))
        subst hc'
        exact ⟨⟨hlen, same c' rfl hnr (fun h => h.1.elim hr hg), hF, hK, hRK.succ,
          hTK.step (fun _ h => h) (fun ht => (hg (Or.inr ht.1)).elim)⟩, fun h => absurd h hmv⟩

theorem claim_zero (x : Stepping) : Claim x 0 (settleAt x 0) := by
  rw [settleAt_zero]
  have hids := (whole_finishAttested x).1.2.2.1
  have h3 := keeps3_finish x
  unfold Keeps3 at h3
  exact ⟨length_of_ids hids, fun j _ => by simp, finished_finish x, keeps_finish x,
    fun id _ p r => by rw [h3], fun j hj => absurd hj (Nat.not_lt_zero j)⟩

theorem claim_all {x : Stepping} (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) (hm : NoMove x) :
    ∀ k, k ≤ x.s.tasks.length → Claim x k (settleAt x k) := by
  have hL := settle_loop x hN ha hl
  have hlen : (finishAttested x).s.tasks.length = x.s.tasks.length :=
    length_of_ids (whole_finishAttested x).1.2.2.1
  rw [hlen] at hL
  intro k hk
  induction k with
  | zero => exact claim_zero x
  | succ k ih =>
    exact (claim_step (by omega) hm (ih (by omega)) rfl (hL.2.2.2.2.2.1 k (by omega))).1

/-! ## The pass after a pass that moved no task -/

theorem getD_out {l : List Task} {i : Nat} (h : l.length ≤ i) : l.getD i default = default := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none h]

/-- Where `c` holds each task before `k` as the pass leaves it and each other as the finish left it, and `y` holds each
as the pass leaves it, `y` is `c` with some tasks rejoined or held. -/
theorem rejoinLe_claim {x c y : Stepping} {k : Nat} (hc : Claim x k c) (hy : Claim x x.s.tasks.length y) :
    RejoinLe c.s.tasks y.s.tasks := by
  refine ⟨hc.1.trans hy.1.symm, fun i => ?_⟩
  by_cases hi : i < x.s.tasks.length
  · rw [hc.2.1 i hi, hy.2.1 i hi, if_pos hi]
    by_cases hik : i < k
    · rw [if_pos hik]; exact Or.inl rfl
    · rw [if_neg hik]
      unfold after
      split
      · exact Or.inr (Or.inl rfl)
      · split
        · exact (verifyingHeld_cases _).imp id Or.inr
        · exact Or.inl rfl
  · left
    rw [getD_out (by rw [hy.1]; omega), getD_out (by rw [hc.1]; omega)]

theorem keeps_rej {x c y : Stepping} {k : Nat} (hc : Claim x k c) (hy : Claim x x.s.tasks.length y) :
    Rej c.s y.s :=
  ⟨rejoinLe_claim hc hy, hy.2.2.2.1.attests.trans hc.2.2.2.1.attests.symm,
    hy.2.2.2.1.evidence.trans hc.2.2.2.1.evidence.symm⟩

/-- The pass's readers read a task the pass leaves as `x` holds it alike on its output and on `x`. -/
theorem joinInputs_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task)
    (hr : (joinInputs y.s.tasks t).2 = true) : joinInputs y.s.tasks t = joinInputs x.s.tasks t := by
  have hF : Claim x 0 (finishAttested x) := by rw [← settleAt_zero]; exact claim_zero x
  rw [joinInputs_rej (rejoinLe_claim hF hy) t hr]
  exact joinInputs_view (finishAttested_rows_view x).2 t

theorem joinedCurrent_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task)
    (hr : (joinInputs y.s.tasks t).2 = true) : joinedCurrent y.s.tasks t = joinedCurrent x.s.tasks t := by
  have hF : Claim x 0 (finishAttested x) := by rw [← settleAt_zero]; exact claim_zero x
  rw [joinedCurrent_rej (rejoinLe_claim hF hy) t hr]
  exact joinedCurrent_view (finishAttested_rows_view x).2 t

/-- The rows of a task the pass did not rejoin read alike on its output and on `x`. -/
theorem stepRow_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task)
    (hid : ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ t.id) :
    stepRow y.s t = stepRow x.s t := by
  unfold stepRow
  exact rowAt_of (hy.2.2.2.2.1 t.id hid) _ _

theorem ready_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task} (h : JoinReady y.s t) :
    JoinReady x.s t := by
  unfold JoinReady at h ⊢
  rw [← joinInputs_back hy t h]
  exact h

theorem idle_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task} (h : RejoinsIdle y.s t) :
    RejoinsIdle x.s t :=
  ⟨h.1, ready_back hy h.2.1, by rw [← joinedCurrent_back hy t h.2.1]; exact h.2.2.1, h.2.2.2.1, h.2.2.2.2⟩

theorem settled_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task}
    (hid : ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ t.id)
    (h : WaitsSettled y.s t) : WaitsSettled x.s t := by
  refine ⟨h.1, h.2.1, ready_back hy h.2.2.1, h.2.2.2.1, ?_⟩
  have := h.2.2.2.2
  unfold WorkStandsDoc at this ⊢
  rw [← stepRow_back hy t hid]
  exact this

/-- The inputs a read of `t`'s head compares read alike on the output and on `x`, where `t`'s join is ready on the
output: a rejoin or a hold keeps a ready join's work inputs and the attestation heads (`RejoinMono`), and the finish
keeps the tasks' views and the evidence (`SettleAttest.readInputs_of_view`). -/
theorem readInputs_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task)
    (hr : (joinInputs y.s.tasks t).2 = true) : readInputs y.s t = readInputs x.s t := by
  have hF : Claim x 0 (finishAttested x) := by rw [← settleAt_zero]; exact claim_zero x
  have hR := keeps_rej hF hy
  have h1 : readInputs y.s t = readInputs (finishAttested x).s t := by
    unfold readInputs
    rw [workInputs_rej hR.tasks t ((joinReady_work y.s.tasks t).symm.trans hr), neededAttestationHeads_rej hR t]
  rw [h1]
  exact readInputs_of_view (finishAttested_rows_view x).2 (keeps_finish x).evidence t

theorem readStands_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task)
    (hr : (joinInputs y.s.tasks t).2 = true) : readStands y.s t = readStands x.s t := by
  unfold readStands
  rw [readInputs_back hy t hr]

theorem gateSnapshotSame_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task)
    (hr : (joinInputs y.s.tasks t).2 = true) : gateSnapshotSame y.s t = gateSnapshotSame x.s t := by
  unfold gateSnapshotSame
  rw [hy.2.2.2.1.generation, readInputs_back hy t hr]

theorem passMoved_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task)
    (hr : (joinInputs y.s.tasks t).2 = true) : passMoved y.s t = passMoved x.s t := by
  unfold passMoved
  rw [readStands_back hy t hr]

/-- Where the join of `t` is ready on `b`, each need of `t` done on `a` is done on `b`: a ready join reads each need
passed, so none of them is rejoined, and a hold changes only a wait. -/
theorem inputsDone_ready {a b : List Task} (h : RejoinLe a b) (t : Task) (hr : (joinInputs b t).2 = true)
    (hd : inputsDone a t = true) : inputsDone b t = true := by
  have hp := joinInputs_passed b t hr
  unfold inputsDone at hd ⊢
  rw [List.all_eq_true] at hd ⊢
  intro id hid
  obtain ⟨hok, hv⟩ := h.taskOf_passed id (hp id (List.mem_append_left _ hid))
  rcases hv with hv | hv <;> rw [hok, hv] <;> exact hd id hid

/-- Where `t`'s join is ready on the output, its needs are done on the tasks the output's rounds leave exactly where
they are on the tasks `x`'s rounds leave. -/
theorem inputsDone_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task)
    (hr : (joinInputs y.s.tasks t).2 = true) :
    inputsDone (finishedTasks y.s) t = inputsDone (finishedTasks x.s) t := by
  have hF : Claim x 0 (finishAttested x) := by rw [← settleAt_zero]; exact claim_zero x
  have hR := rejoinLe_claim hF hy
  rw [← SettleAttest.finishAttested_tasks y, finish_finished hy.2.2.1, ← SettleAttest.finishAttested_tasks x]
  cases hb : inputsDone y.s.tasks t
  · cases ha : inputsDone (finishAttested x).s.tasks t
    · rfl
    · rw [inputsDone_ready hR t hr ha] at hb
      exact Bool.noConfusion hb
  · exact (inputsDone_rej hR t hb).symm

/-- What the settle's waiting rules read of a task that waits settled on the output, and that the pass did not
rejoin, reads alike on `x`: its row, its current join, its snapshot, the read of its head, its needs on the tasks the
rounds leave, its run, and whether its pass moved. -/
theorem gate_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task}
    (hid : ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ t.id)
    (hw : WaitsSettled y.s t) :
    WaitsSettled x.s t ∧ (WorkRejected x.s t ↔ WorkRejected y.s t) ∧ (WorkUnreported x.s t ↔ WorkUnreported y.s t) ∧
      joinedCurrent x.s.tasks t = joinedCurrent y.s.tasks t ∧ gateSnapshotSame x.s t = gateSnapshotSame y.s t ∧
      readStands x.s t = readStands y.s t ∧ inputsDone (finishedTasks x.s) t = inputsDone (finishedTasks y.s) t ∧
      (latestRunAt x.s.runs t.id t.«at»).2 = (latestRunAt y.s.runs t.id t.«at»).2 ∧
      passMoved x.s t = passMoved y.s t := by
  have hr := hw.2.2.1
  have hrow := stepRow_back hy t hid
  refine ⟨settled_back hy hid hw, by unfold WorkRejected; rw [hrow], by unfold WorkUnreported; rw [hrow],
    (joinedCurrent_back hy t hr).symm, (gateSnapshotSame_back hy t hr).symm, (readStands_back hy t hr).symm,
    (inputsDone_back hy t hr).symm, by rw [hy.2.2.2.1.runs], (passMoved_back hy t hr).symm⟩

theorem waiting_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task}
    (hid : ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ t.id)
    (h : RejoinsWaiting y.s t) : RejoinsWaiting x.s t := by
  obtain ⟨hs, hrj, hun, hj, hg, hrd, hd, hn, hm⟩ := gate_back hy hid h.2.1
  refine ⟨h.1, hs, ?_⟩
  rcases h.2.2 with h1 | h1 | ⟨h1, h2 | ⟨h2, h3⟩⟩
  · exact Or.inl (hrj.2 h1)
  · exact Or.inr (Or.inl (hun.2 h1))
  · exact Or.inr (Or.inr ⟨hj.trans h1, Or.inl (hg.trans h2)⟩)
  · exact Or.inr (Or.inr ⟨hj.trans h1, Or.inr ⟨h2.imp_right (fun e => hm.trans e),
      h3.imp (fun e => hrd.trans e) (Or.imp (fun e => hd.trans e) (fun e => hn.trans e))⟩⟩)

theorem queues_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task}
    (hid : ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ t.id)
    (h : QueuesRead y.s t) : QueuesRead x.s t := by
  obtain ⟨hs, hrj, hun, hj, hg, hrd, hd, hn, -⟩ := gate_back hy hid h.2.1
  obtain ⟨hi, -, h1, h2, h3, h4, h5, h6, h7⟩ := h
  exact ⟨hi, hs, fun c => h1 (hrj.1 c), fun c => h2 (hun.1 c), hj.trans h3, hg.trans h4, hrd.trans h5,
    hd.trans h6, hn.trans h7⟩

theorem unread_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task}
    (hid : ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ t.id)
    (h : TellsUnreadStalled y.s t) : TellsUnreadStalled x.s t := by
  obtain ⟨hs, hrj, hun, hj, hg, hrd, hd, hn, -⟩ := gate_back hy hid h.2.1
  obtain ⟨hi, -, h1, h2, h3, h4, h5, h6, h7⟩ := h
  exact ⟨hi, hs, fun c => h1 (hrj.1 c), fun c => h2 (hun.1 c), hj.trans h3, hg.trans h4, hrd.trans h5,
    h6.imp (fun e => hd.trans e) (fun e => hn.trans e), h7⟩

theorem work_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task}
    (hid : ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ t.id)
    (h : TellsWorkStalled y.s t) : TellsWorkStalled x.s t := by
  obtain ⟨hs, hrj, hun, hj, hg, hrd, -, -, hm⟩ := gate_back hy hid h.2.1
  obtain ⟨hi, -, h1, h2, h3, h4, h5, h6, h7⟩ := h
  exact ⟨hi, hs, fun c => h1 (hrj.1 c), fun c => h2 (hun.1 c), hj.trans h3, hg.trans h4, hrd.trans h5, h6,
    hm.trans h7⟩

theorem gated_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task}
    (hid : ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ t.id)
    (h : Gated y.s t) : Gated x.s t := by
  rcases h with h | h | h
  · exact Or.inl (queues_back hy hid h)
  · exact Or.inr (Or.inl (unread_back hy hid h))
  · exact Or.inr (Or.inr (work_back hy hid h))

theorem unjoined_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task}
    (hid : ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ t.id)
    (h : RejoinsUnjoined y.s t) : RejoinsUnjoined x.s t := by
  obtain ⟨hi, hh, hr, hw, hj, hok, hs, hn⟩ := h
  refine ⟨hi, hh, hr, hw, ready_back hy hj, hok, ?_, ?_⟩
  · unfold WorkStandsDoc at hs ⊢
    rw [← stepRow_back hy t hid]
    exact hs
  · rw [← hy.2.2.2.1.runs]
    exact hn

theorem moves_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task}
    (hid : ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ t.id)
    (h : SettleAttest.MovesOn y.s t) : SettleAttest.MovesOn x.s t := by
  have hr := h.1.2.2.1
  have hrow := stepRow_back hy t hid
  refine ⟨settled_back hy hid h.1, fun ⟨h1, h3⟩ => h.2.1 ⟨h1, ?_⟩, ?_⟩
  · rcases h3 with h3 | h3 | h3
    · left
      unfold WorkRejected at h3 ⊢
      rw [hrow]
      exact h3
    · right; left
      unfold WorkUnreported at h3 ⊢
      rw [hrow]
      exact h3
    · right; right
      rw [joinedCurrent_back hy t hr]
      exact h3
  · intro h1 h2
    have := h.2.2 h1 h2
    rw [hrow] at this
    exact this

theorem no_rule_rejoined {s : State} {t : Task} (h : Rejoins s (Rejoined t)) :
    False := by
  rcases h with h | h | h
  · rcases h.2.2.2.1 with hp | ⟨-, hw, -⟩
    · exact absurd (show TaskRunning = TaskPassed from hp) (by decide)
    · exact absurd (show WaitJoin = "" from hw) (by decide)
  · exact absurd (show WaitJoin = WaitAttestation from h.2.1.2.1) (by decide)
  · exact absurd (show WaitJoin = WaitAttestation from h.2.2.2.1) (by decide)

/-- Only task `k` holds `x`'s task `k`'s id, which the rule does not rejoin. -/
theorem not_rejoined_id {x : Stepping} {k : Nat} (hN : (x.s.tasks.map (·.id)).Nodup) (hk : k < x.s.tasks.length)
    (hnr : ¬ RuleRejoins x k) :
    ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ (x.s.tasks.getD k default).id := by
  intro j hj hr he
  have hjk : j = k := by
    have h1 := taskIndex_nodup hN hj
    have h2 := taskIndex_nodup hN hk
    rw [he] at h1
    rw [h1] at h2
    exact (Prod.mk.inj h2).1
  subst hjk
  exact hnr hr

/-- Each task the pass rejoined or held after `c` implements nothing: the rule's clauses take only such a task. -/
theorem claim_rej_implements {x c y : Stepping} {k : Nat} (hc : Claim x k c) (hy : Claim x x.s.tasks.length y) :
    ∀ i, y.s.tasks.getD i default ≠ c.s.tasks.getD i default → implements (c.s.tasks.getD i default) = false := by
  intro i hne
  by_cases hi : i < x.s.tasks.length
  · rw [hc.2.1 i hi, hy.2.1 i hi, if_pos hi] at *
    by_cases hik : i < k
    · rw [if_pos hik] at hne ⊢; exact absurd rfl hne
    · rw [if_neg hik] at hne ⊢
      unfold after at hne
      split at hne
      · rename_i hr
        rw [rule_finish hi hr.1]
        exact rule_implements hr.1
      · split at hne
        · rename_i hh
          rw [held_finish hi hh.1]
          exact held_implements hh.1
        · exact absurd rfl hne
  · exact absurd (by rw [getD_out (by rw [hy.1]; omega), getD_out (by rw [hc.1]; omega)]) hne

/-- **A pass that moves no task on leaves a state the next pass keeps.** Its finish changes nothing (the state is
finished: `Finished`); its rule rejoins nothing (a task it would rejoin on the output, the pass rejoined, and a rejoined
task waits for its join), and holds nothing anew (a task it would hold, the pass held, and a held task waits for the
verifying already); each task it moves on is one the pass held at the gate, whose gate stays shut, since a rejoin or
a hold opens no gate (`gateOpen_rej`), and whose ancestry read the hold asked; and a task whose read it would queue or
whose stall it would tell (`Gated`) had that read asked or that stall told by the pass, where no task verifies; where one
does, the pass held it, or left it where its line has no attesting place. -/
theorem pass_after_still (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) (hm : NoMove x) : settlePass (settlePass x) = settlePass x := by
  have hL := settle_loop x hN ha hl
  have hlenF : (finishAttested x).s.tasks.length = x.s.tasks.length :=
    length_of_ids (whole_finishAttested x).1.2.2.1
  rw [hlenF] at hL
  have hall := claim_all hN ha hl hm
  have hY : settlePass x = settleAt x x.s.tasks.length := hL.2.2.2.2.1
  have hyN0 : ((settlePass x).s.tasks.map (·.id)).Nodup := by
    rw [(settled_pass x hN).2.2.1]; exact hN
  generalize hy : settlePass x = y at hY hyN0
  have hQ : Claim x x.s.tasks.length y := by rw [hY]; exact hall _ (Nat.le_refl _)
  obtain ⟨hylen, hytasks, hyF, hyK, hyR, hyT⟩ := hQ
  have hQy : Claim x x.s.tasks.length y := ⟨hylen, hytasks, hyF, hyK, hyR, hyT⟩
  have hfin : finishAttested y = y := finish_finished hyF
  refine (chain_is_the_copy hyN0 (hyK.attests.trans ha) (hyK.lingers.trans hl) ?_).symm
  have hft : y.s.tasks = finishedTasks y.s := by rw [← SettleAttest.finishAttested_tasks y, hfin]
  refine ⟨fun _ => y, Keeps3.refl _, AttestFrame.refl _, hft, rfl, fun k hk => ?_, (rounds_finished hyF _).symm⟩
  rw [← hft, hylen] at hk
  have hck : Claim x k (settleAt x k) := hall k (Nat.le_of_lt hk)
  have hyk : y.s.tasks.getD k default = after x k := by rw [hytasks k hk, if_pos hk]
  have hTF := (whole_finishAttested x).2 k
  -- A task the rule takes on the output, which the pass did not rejoin, is one the rule takes on `x`.
  have back : ¬ RuleRejoins x k → Rejoins y.s (x.s.tasks.getD k default) → Rejoins x.s (x.s.tasks.getD k default) :=
    fun hnr hr => by
      rcases hr with hr | hr | hr
      · exact Rejoins.idle (idle_back hQy hr)
      · exact Rejoins.waiting (waiting_back hQy (not_rejoined_id hN hk hnr) hr)
      · exact Rejoins.unjoined (unjoined_back hQy (not_rejoined_id hN hk hnr) hr)
  refine ⟨fun hr => ⟨fun hok => ?_, fun _ => rfl⟩, fun hmv => ?_, fun _ _ => ?_⟩
  · show y = rejoinedFrom y k _
    cases hyv : aTaskVerifies y.s.tasks
    · exfalso
      rw [hyk] at hr hok
      unfold after at hr hok
      split at hr
      · exact no_rule_rejoined hr
      · rename_i hnr
        rw [if_neg hnr] at hok
        split at hr
        · rename_i hh
          rw [claim_verifying hQy, hh.2.2] at hyv
          exact Bool.noConfusion hyv
        · rename_i hnh
          rw [if_neg hnh] at hok
          rcases hTF with hTF | ⟨-, hTF⟩
          · rw [hTF] at hr hok
            exact hnr ⟨back hnr hr, hok, by rw [← claim_verifying hQy]; exact hyv⟩
          · exact not_rule_done (by rw [hTF]) hr
    · have hxv : aTaskVerifies x.s.tasks = true := by rw [← claim_verifying hQy]; exact hyv
      rw [rejoinedFrom_verifying y k hyv]
      refine (waitVerifying_of_not_holdable y k ?_).symm
      by_cases hp : holdable (y.s.tasks.getD k default) = false
      · exact Or.inl hp
      by_cases hwv : (y.s.tasks.getD k default).wait = WaitVerifying
      · exact Or.inr hwv
      exfalso
      have hw : holdable (y.s.tasks.getD k default) = true ∧ (y.s.tasks.getD k default).wait ≠ WaitVerifying :=
        ⟨Bool.of_not_eq_false hp, hwv⟩
      rw [hyk] at hr hw hok
      unfold after at hr hw hok
      split at hr
      · exact no_rule_rejoined hr
      · rename_i hnr
        rw [if_neg hnr] at hw hok
        split at hr
        · rename_i hh
          rw [if_pos hh] at hw
          unfold verifyingHeld at hw
          split at hw
          · exact hw.2 rfl
          · rename_i hnp
            exact hnp hw.1
        · rename_i hnh
          rw [if_neg hnh] at hw hok
          rcases hTF with hTF | ⟨-, hTF⟩
          · rw [hTF] at hr hok
            exact hnh ⟨Or.inl (back hnr hr), hok, hxv⟩
          · rw [hTF, holdable_done] at hw
            exact Bool.false_ne_true hw.1
  · have hnr : ¬ RuleRejoins x k := by
      intro hrr
      rw [hyk] at hmv
      unfold after at hmv
      rw [if_pos hrr] at hmv
      exact absurd (show WaitJoin = WaitAttestation from hmv.1.2.1) (by decide)
    have hnh : ¬ RuleHeld x k := by
      intro hh
      rw [hyk] at hmv
      unfold after at hmv
      rw [if_neg hnr, if_pos hh, held_finish hk hh.1] at hmv
      rcases verifyingHeld_cases (x.s.tasks.getD k default) with he | he
      · rw [he] at hmv
        have hmx := moves_back hQy (not_rejoined_id hN hk hnr) hmv
        exact hh.1.elim (moves_not_rule hmx) (moves_not_gated hmx)
      · rw [he] at hmv
        exact absurd (show WaitVerifying = WaitAttestation from hmv.1.2.1) (by decide)
    have hU : y.s.tasks.getD k default = x.s.tasks.getD k default := by
      rw [hyk] at hmv ⊢
      unfold after at hmv ⊢
      rw [if_neg hnr, if_neg hnh] at hmv ⊢
      rcases hTF with h | ⟨-, h⟩
      · exact h
      · rw [h] at hmv
        exact absurd (show TaskDone = TaskRunning from hmv.1.1) (by decide)
    rw [hU] at hmv
    have hmx := moves_back hQy (not_rejoined_id hN hk hnr) hmv
    obtain ⟨hg, hno⟩ := hm k hk hmx
    have hck_k : (settleAt x k).s.tasks.getD k default = x.s.tasks.getD k default := by
      rw [hck.2.1 k hk, if_neg (Nat.lt_irrefl k), moves_finish hmx]
    have hshut : ¬ GateOpensAt y k := by
      intro ho
      unfold GateOpensAt at ho hno
      rw [hfin, hU] at ho
      rw [finish_finished hck.2.2.1, hck_k] at hno
      exact hno (gateOpen_rej (keeps_rej hck hQy) _ ho)
    have hwait : (y.s.tasks.getD k default).wait = WaitAttestation := by rw [hU]; exact hmx.1.2.1
    have hy0 : waitAttestation y k = y := waitAttestation_waiting y k hwait
    have hq := (claim_step hk hm hck rfl (hL.2.2.2.2.2.1 k hk)).2 hmx
    have hgate : gateRead y k = y := by
      unfold gateRead
      dsimp only
      rw [rounds_finished hyF, hU]
      cases hon : onMain (x.s.tasks.getD k default)
      · simp only [Bool.false_eq_true, ↓reduceIte]
        have hasked : ReadAsked y.effects y.s (x.s.tasks.getD k default) := by
          have h1 := queue_asks (settleAt x k) (settleAt x k).s (x.s.tasks.getD k default)
          rw [← hq.1 hon] at h1
          refine h1.mono ?_ (hyK.runs.trans hck.2.2.2.1.runs.symm) (inputsDone_rej (keeps_rej hck hQy).1 _)
            (fun hd h => by
              rw [← readStands_rej_done (keeps_rej hck hQy) (claim_rej_implements hck hQy) _ hd]; exact h)
          rw [hY]
          exact ext_settleAt x (Nat.succ_le_of_lt hk) (by rw [hlenF]; exact Nat.le_refl _)
        exact queue_noop hasked
      · simp only [↓reduceIte]
    show MovedStep y k y y
    unfold MovedStep
    dsimp only
    rw [hU]
    refine ⟨fun h => absurd h (by simp only [not_or, Decidable.not_not]; exact ⟨hg, hshut⟩), fun _ _ =>
      ⟨⟨y, AttestFrame.refl y, hy0.symm⟩, hmx.1.2.1, by rw [hmx.1.1]; decide, ?_⟩⟩
    show y = waitAttestation (gateRead y k) k
    rw [hgate, hy0]
  · -- A task the rule neither rejoins nor moves on, on the output, whose read the rule would queue or whose stall it
    -- would tell (`Gated`): where a task verifies, the pass held it already, or its line has no attesting place; where
    -- none does, the pass asked that read or told that stall already.
    have hF0 : Claim x 0 (finishAttested x) := by rw [← settleAt_zero]; exact claim_zero x
    have hyx : aTaskVerifies y.s.tasks = aTaskVerifies x.s.tasks := claim_verifying hQy
    have hTk := hL.2.2.2.2.2.1 k hk
    -- the pass left such a task as `x` holds it, neither rejoined nor held: a rejoined or held task waits for its
    -- join or for the verifying
    have hplain : Gated y.s (y.s.tasks.getD k default) →
        ¬ RuleRejoins x k ∧ ¬ RuleHeld x k ∧ y.s.tasks.getD k default = x.s.tasks.getD k default := by
      intro hg
      have hw := (gated_settled hg).2.1
      have hs := (gated_settled hg).1
      rw [hyk] at hw hs
      unfold after at hw hs
      by_cases hnr : RuleRejoins x k
      · rw [if_pos hnr] at hw
        exact absurd (show WaitJoin = WaitAttestation from hw) (by decide)
      rw [if_neg hnr] at hw hs
      by_cases hnh : RuleHeld x k
      · rw [if_pos hnh] at hw hs
        unfold verifyingHeld at hw hs
        split at hw
        · exact absurd (show WaitVerifying = WaitAttestation from hw) (by decide)
        · rename_i hnp
          rw [if_neg hnp] at hs
          -- a running task waiting for its attestation is holdable; `rw` keeps the `getD` form `hs` and `hw` name
          exact (hnp (by unfold holdable; rw [hs, hw]; decide)).elim
      rw [if_neg hnh] at hw hs
      refine ⟨hnr, hnh, ?_⟩
      rw [hyk]
      unfold after
      rw [if_neg hnr, if_neg hnh]
      rcases hTF with h | ⟨-, h⟩
      · exact h
      · rw [h] at hs
        exact absurd (show TaskDone = TaskRunning from hs) (by decide)
    -- where a task verifies, the line of such a task has no attesting place: else the pass would have held it
    have hheld : Gated y.s (y.s.tasks.getD k default) → aTaskVerifies y.s.tasks = true → ∀ normal : Stepping,
        y = GateStepResult (y.s.tasks.getD k default) k y normal := by
      intro hg hyv normal
      obtain ⟨hnr, hnh, hU⟩ := hplain hg
      rw [gateStep_verifying hyv]
      by_cases hok : (stepAt (y.s.tasks.getD k default) (firstAttesting (y.s.tasks.getD k default))).2 = true
      · rw [hU] at hok hg
        exact (hnh ⟨Or.inr (gated_back hQy (not_rejoined_id hN hk hnr) hg), hok, hyx.symm.trans hyv⟩).elim
      · rw [if_neg hok]
    refine ⟨fun hq => ?_, fun hu => ?_, fun hw => ?_, fun _ _ _ => rfl⟩
    · cases hyv : aTaskVerifies y.s.tasks
      · -- the pass asked the read already, and the effects only grow
        obtain ⟨hnr, -, hU⟩ := hplain (Or.inl hq)
        rw [hU] at hq ⊢
        have hqx := queues_back hQy (not_rejoined_id hN hk hnr) hq
        have hgx : Gated x.s (x.s.tasks.getD k default) := Or.inl hqx
        have hcq : aTaskVerifies (settleAt x k).s.tasks = false := by
          rw [claim_verifying hck, ← hyx]
          exact hyv
        have hs1 : settleAt x (k + 1) =
            queueAttestationRead (settleAt x k) (finishAttested x).s (x.s.tasks.getD k default) := by
          rw [(hTk.2.2 (gated_not_rule hgx) (fun h => moves_not_gated h hgx)).1 hqx, gateStep_quiet hcq,
            ← finishAttested_eq]
        have hasked : ReadAsked y.effects y.s (x.s.tasks.getD k default) := by
          have h1 := queue_asks (settleAt x k) (finishAttested x).s (x.s.tasks.getD k default)
          rw [← hs1] at h1
          refine h1.mono ?_ (hyK.runs.trans (keeps_finish x).runs.symm) (inputsDone_rej (rejoinLe_claim hF0 hQy) _)
            (fun hd h => by
              rw [← readStands_rej_done (keeps_rej hF0 hQy) (claim_rej_implements hF0 hQy) _ hd]; exact h)
          rw [hY]
          exact ext_settleAt x (Nat.succ_le_of_lt hk) (by rw [hlenF]; exact Nat.le_refl _)
        rw [gateStep_quiet hyv, rounds_finished hyF]
        exact (queue_noop hasked).symm
      · exact hheld (Or.inl hq) hyv _
    · cases hyv : aTaskVerifies y.s.tasks
      · -- the pass told the stall already, and its told record stays
        obtain ⟨hnr, -, hU⟩ := hplain (Or.inr (Or.inl hu))
        rw [hU] at hu ⊢
        have hmem := hyT k hk ⟨Or.inl (unread_back hQy (not_rejoined_id hN hk hnr) hu), hyx.symm.trans hyv⟩
        rw [gateStep_quiet hyv]
        refine ((gateNotice_told y (x.s.tasks.getD k default)
          (gateStalledNotice y.s (x.s.tasks.getD k default))).2.2 ?_).symm
        rw [stallTold_keeps hyK]
        exact hmem
      · exact hheld (Or.inr (Or.inl hu)) hyv _
    · cases hyv : aTaskVerifies y.s.tasks
      · obtain ⟨hnr, -, hU⟩ := hplain (Or.inr (Or.inr hw))
        rw [hU] at hw ⊢
        have hmem := hyT k hk ⟨Or.inr (work_back hQy (not_rejoined_id hN hk hnr) hw), hyx.symm.trans hyv⟩
        rw [gateStep_quiet hyv]
        refine ((gateNotice_told y (x.s.tasks.getD k default)
          (gateWorkStalledNotice y.s (x.s.tasks.getD k default))).2.2 ?_).symm
        rw [stallTold_keeps hyK]
        exact hmem
      · exact hheld (Or.inr (Or.inr hw)) hyv _

end SettleStill

end Workflow
