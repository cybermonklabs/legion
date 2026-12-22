import Cores.Workflow.SettleFinished
import Cores.Workflow.SettleRepeat

/-!
# A pass that moves no task leaves a state the next pass keeps

The settle of the attestations repeats its pass until a pass changes nothing. This module proves the step the bound
(`SettleFixpoint.settle_bound`) needs: where the pass from `x` moves no task on (`NoMove`:
each task the rule moves on is held at the merge's gate), the pass from its output changes nothing
(`pass_after_still`).

The finish leaves its state *finished* (`SettleFinished.lean`: `Finished`, `rounds_finished`), and a rejoin, or while a
task verifies the hold of a task waiting for that verifying (`waitVerifying`), keeps it so. A pass that moves no task
keeps its state finished: a hold's gate read on a finished state is its ancestry read alone. So the next pass's finish
changes nothing; its rule rejoins nothing (a task the rule rejoins on the output was rejoined by the pass, and a
rejoined task waits for its join) and holds nothing anew (a task it holds was held by the pass, and waits for the
verifying already); and each task it moves on is one the pass held at the gate, whose gate stays shut (a rejoin or a
hold opens no gate) and whose ancestry read is asked already.

Under a member's take, a move records the report instead of moving the task or asking for ancestry. The first such
step lowers `unreportedTake` from one to zero; later steps keep it zero. The next pass therefore has no move or rejoin
left to perform (`pass_after_member`).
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

/-- Task `j` of `x` goes back by the rule, its first attesting place on its line, while a task of `x` verifies: nothing
re-attests while a task verifies, so the rejoin holds it waiting for that verifying instead, where it passed or runs
and waits for its attestation (`waitVerifying`). -/
def RuleHeld (x : Stepping) (j : Nat) : Prop :=
  Rejoins x.s (x.s.tasks.getD j default) ∧
    (stepAt (x.s.tasks.getD j default) (firstAttesting (x.s.tasks.getD j default))).2 = true ∧
    aTaskVerifies x.s.tasks = true

instance (x : Stepping) (j : Nat) : Decidable (RuleHeld x j) := by unfold RuleHeld; infer_instance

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

/-- The rows of each task the pass has not rejoined before task `k` are as `x` holds them: a rejoin clears the rows of
its own task's entered step alone (`rejoinedFrom`). -/
def RowsKept (x : Stepping) (k : Nat) (c : Stepping) : Prop :=
  ∀ id, (∀ j, j < k → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ id) →
    ∀ p r, rowOf c.s.rows id p r = rowOf x.s.rows id p r

/-- The stepping the pass from `x` holds at task `k`, for a pass that moves no task: each task before `k` as the pass
leaves it (`after`), each other as the finish left it; finished; the rows of each task not rejoined and the rest
kept. -/
def Claim (x : Stepping) (k : Nat) (c : Stepping) : Prop :=
  c.s.tasks.length = x.s.tasks.length ∧
  (∀ j, j < x.s.tasks.length →
    c.s.tasks.getD j default = if j < k then after x j else (finishAttested x).s.tasks.getD j default) ∧
  Finished c ∧ Keeps x.s c.s ∧ RowsKept x k c

theorem RowsKept.succ {x c : Stepping} {k : Nat} (h : RowsKept x k c) : RowsKept x (k + 1) c :=
  fun id hid => h id fun j hj hr => hid j (Nat.lt_succ_of_lt hj) hr

theorem RowsKept.told3 {x c c' : Stepping} {k : Nat} (h : RowsKept x k c) (h3 : Told3 c c') : RowsKept x k c' := by
  intro id hid p r
  rw [show c'.s.rows = c.s.rows by rw [h3.1]]
  exact h id hid p r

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
  · exact hm.2.1 ⟨h.1, h.2.2⟩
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

private def NoOrdinaryMove (x : Stepping) : Prop :=
  ∀ k, k < x.s.tasks.length → SettleAttest.MovesOn x.s (x.s.tasks.getD k default) →
    (settleAt x k).group = none → GateRead (x.s.tasks.getD k default) ∧ ¬ GateOpensAt (settleAt x k) k

private theorem claimStep {x c c' : Stepping} {k : Nat} (hk : k < x.s.tasks.length) (hm : NoOrdinaryMove x)
    (hQ : Claim x k c) (hc : c = settleAt x k) (hs : SettleStep x k c c') :
    Claim x (k + 1) c' ∧
      (SettleAttest.MovesOn x.s (x.s.tasks.getD k default) →
        match c.group with
        | some g => c' = { c with group := some { g with reported := true } }
        | none =>
          (onMain (x.s.tasks.getD k default) = false → c' = queueAttestationRead c c.s (x.s.tasks.getD k default)) ∧
          (onMain (x.s.tasks.getD k default) = true → c' = c)) := by
  have hcv := claim_verifying hQ
  obtain ⟨hlen, htasks, hF, hK, hRK⟩ := hQ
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
          rowsKept_rejoin hRK (by rw [hck, hFT]) ⟨hr, hok, hv⟩⟩, fun h => absurd h hnm⟩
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
          fun id hid p r => ?_⟩, fun h => absurd h hnm⟩
        · by_cases hjk : j = k
          · subst hjk
            rw [waitVerifying_getD_self _ _ hkc, hck, if_pos (Nat.lt_succ_self j)]
            unfold after
            rw [if_neg hnr, if_pos ⟨hr, hok, hvt⟩]
          · rw [held_getD_ne c k j hjk, htasks j hj]
            by_cases hlt : j < k
            · simp only [hlt, ↓reduceIte, Nat.lt_succ_of_lt hlt]
            · simp only [hlt, ↓reduceIte, show ¬ j < k + 1 by omega]
        · rw [hfr]
          exact hRK id (fun j hj => hid j (Nat.lt_succ_of_lt hj)) p r
    · have hc' : c' = c := (hs.1 hr).2 (by simpa using hok)
      subst hc'
      exact ⟨⟨hlen, same c' rfl (fun h => hok h.2.1) (fun h => hok h.2.1), hF, hK, hRK.succ⟩,
        fun h => absurd h hnm⟩
  · by_cases hmv : SettleAttest.MovesOn x.s (x.s.tasks.getD k default)
    · have hmove := hs.2.1 hmv
      cases htake : c.group with
      | some g =>
        have he : c' = { c with group := some { g with reported := true } } := by
          simpa only [MovedStep, htake] using hmove
        refine ⟨?_, fun _ => he⟩
        rw [he]
        exact ⟨hlen, same _ rfl (fun h => hr h.1) (fun h => hr h.1), hF, hK, hRK.succ⟩
      | none =>
        obtain ⟨hg, hno⟩ := hm k hk hmv (hc ▸ htake)
        simp only [MovedStep, htake] at hmove
        have hheld := (hmove.2 hg (by rw [hc]; exact hno)).2.2.2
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
          exact ⟨⟨by rw [h3.tasks, hlen], same c' h3.tasks (fun h => hr h.1) (fun h => hr h.1),
            finished_told3 hF h3, hK.trans (Keeps.told3 h3), (hRK.told3 h3).succ⟩,
            fun _ => ⟨fun _ => hq, fun h => absurd h (by simp)⟩⟩
        · rw [hon] at hgr
          simp only [↓reduceIte] at hgr
          have hq : c' = c := by
            rw [hgr]
            apply waitAttestation_waiting
            rw [hT]
            exact hmv.1.2.1
          subst hq
          exact ⟨⟨hlen, same c' rfl (fun h => hr h.1) (fun h => hr h.1), hF, hK, hRK.succ⟩,
            fun _ => ⟨fun h => absurd h (by simp), fun _ => rfl⟩⟩
    · have hc' : c' = c := hs.2.2 hr hmv
      subst hc'
      exact ⟨⟨hlen, same c' rfl (fun h => hr h.1) (fun h => hr h.1), hF, hK, hRK.succ⟩, fun h => absurd h hmv⟩

/-- A pass that moves no task keeps `Claim`. An ordinary held move asks for ancestry unless its work is on main;
a member move records its report without asking for ancestry. -/
theorem claim_step {x c c' : Stepping} {k : Nat} (hk : k < x.s.tasks.length) (hm : NoMove x)
    (hQ : Claim x k c) (hc : c = settleAt x k) (hs : SettleStep x k c c') :
    Claim x (k + 1) c' ∧
      (SettleAttest.MovesOn x.s (x.s.tasks.getD k default) →
        match c.group with
        | some g => c' = { c with group := some { g with reported := true } }
        | none =>
          (onMain (x.s.tasks.getD k default) = false → c' = queueAttestationRead c c.s (x.s.tasks.getD k default)) ∧
          (onMain (x.s.tasks.getD k default) = true → c' = c)) :=
  claimStep hk (fun j hj hmv _ => hm j hj hmv) hQ hc hs

/-- info: 'Workflow.SettleStill.claim_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms claim_step

theorem claim_zero (x : Stepping) : Claim x 0 (settleAt x 0) := by
  rw [settleAt_zero]
  have hids := (whole_finishAttested x).1.2.2.1
  have h3 := keeps3_finish x
  unfold Keeps3 at h3
  exact ⟨length_of_ids hids, fun j _ => by simp, finished_finish x, keeps_finish x,
    fun id _ p r => by rw [h3]⟩

private theorem claimAll {x : Stepping} (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) (hm : NoOrdinaryMove x) :
    ∀ k, k ≤ x.s.tasks.length → Claim x k (settleAt x k) := by
  have hL := settle_loop x hN ha hl
  have hlen : (finishAttested x).s.tasks.length = x.s.tasks.length :=
    length_of_ids (whole_finishAttested x).1.2.2.1
  rw [hlen] at hL
  intro k hk
  induction k with
  | zero => exact claim_zero x
  | succ k ih =>
    exact (claimStep (by omega) hm (ih (by omega)) rfl (hL.2.2.2.2.2.1 k (by omega))).1

theorem claim_all {x : Stepping} (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) (hm : NoMove x) :
    ∀ k, k ≤ x.s.tasks.length → Claim x k (settleAt x k) :=
  claimAll hN ha hl (fun k hk hmv _ => hm k hk hmv)

private theorem take_step {x c d : Stepping} {k : Nat} {g : GroupTake}
    (h : SettleStep x k c d) (hg : c.group = some g) :
    d.group = some g ∨ d.group = some { g with reported := true } := by
  let T := x.s.tasks.getD k default
  by_cases hr : RejoinsIdle x.s T ∨ RejoinsWaiting x.s T
  · cases hok : (stepAt T (firstAttesting T)).2
    · rw [(h.1 hr).2 hok]
      exact Or.inl hg
    · rw [(h.1 hr).1 hok]
      cases hv : aTaskVerifies c.s.tasks
      · exact Or.inl (by simpa only [rejoinedFrom, hv, Bool.false_eq_true, ↓reduceIte] using hg)
      · rw [rejoinedFrom_verifying c k hv, held_rec c k]
        exact Or.inl hg
  · by_cases hm : SettleAttest.MovesOn x.s T
    · have he : d = { c with group := some { g with reported := true } } := by
        simpa only [MovedStep, hg] using h.2.1 hm
      rw [he]
      exact Or.inr rfl
    · rw [h.2.2 hr hm]
      exact Or.inl hg

private theorem take_between {x : Stepping} {i j : Nat}
    (hs : ∀ k, k < x.s.tasks.length → SettleStep x k (settleAt x k) (settleAt x (k + 1)))
    (hij : i ≤ j) (hj : j ≤ x.s.tasks.length) {g : GroupTake} (hg : (settleAt x i).group = some g) :
    (settleAt x j).group = some g ∨ (settleAt x j).group = some { g with reported := true } := by
  induction j with
  | zero => rw [Nat.le_zero.mp hij] at hg; exact Or.inl hg
  | succ j ih =>
    by_cases he : i = j + 1
    · subst i; exact Or.inl hg
    · rcases ih (by omega) (by omega) with h | h
      · exact take_step (hs j (by omega)) h
      · rcases take_step (hs j (by omega)) h with h | h <;> exact Or.inr h

/-- The measure of a member's outstanding report is one until the take records it, and zero afterward. -/
def unreportedTake (x : Stepping) : Nat :=
  match x.group with
  | some g => if g.reported then 0 else 1
  | none => 0

/-- The first move of a member's pass records the report; later steps cannot unset it. -/
theorem member_pass_lowers_unreported (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (ha : x.s.attests = true) (hl : x.s.lingers = false) {g : GroupTake} (hx : x.group = some g)
    (hr : g.reported = false) (move : ∃ k, k < x.s.tasks.length ∧ SettleAttest.MovesOn x.s (x.s.tasks.getD k default)) :
    unreportedTake (settlePass x) < unreportedTake x := by
  have hL := settle_loop x hN ha hl
  rw [length_of_ids (whole_finishAttested x).1.2.2.1] at hL
  have hs := hL.2.2.2.2.2.1
  have hzero : (settleAt x 0).group = some g := by rw [settleAt_zero, finishAttested_group, hx]
  obtain ⟨k, hk, hmv⟩ := move
  obtain ⟨u, hu⟩ : ∃ u, (settleAt x k).group = some u := by
    rcases take_between hs (Nat.zero_le k) (Nat.le_of_lt hk) hzero with h | h <;> exact ⟨_, h⟩
  have he : settleAt x (k + 1) = { settleAt x k with group := some { u with reported := true } } := by
    simpa only [MovedStep, hu] using (hs k hk).2.1 hmv
  have hlast := take_between hs (Nat.succ_le_of_lt hk) (Nat.le_refl _)
    (congrArg Stepping.group he)
  rw [hL.2.2.2.2.1]
  rcases hlast with h | h <;> simp [unreportedTake, hx, hr, h]

/--
info: 'Workflow.SettleStill.member_pass_lowers_unreported' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms member_pass_lowers_unreported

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
  unfold joinedCurrent
  rw [joinInputs_back hy t hr]

/-- The rows of a task the pass did not rejoin read alike on its output and on `x`. -/
theorem stepRow_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task)
    (hid : ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ t.id) :
    stepRow y.s t = stepRow x.s t := by
  unfold stepRow
  exact rowAt_of (hy.2.2.2.2 t.id hid) _ _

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

theorem waiting_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task}
    (hid : ∀ j, j < x.s.tasks.length → RuleRejoins x j → (x.s.tasks.getD j default).id ≠ t.id)
    (h : RejoinsWaiting y.s t) : RejoinsWaiting x.s t := by
  refine ⟨h.1, settled_back hy hid h.2.1, ?_⟩
  rcases h.2.2 with hw | hw | hw
  · left
    unfold WorkRejected at hw ⊢
    rw [← stepRow_back hy t hid]
    exact hw
  · right; left
    unfold WorkUnreported at hw ⊢
    rw [← stepRow_back hy t hid]
    exact hw
  · right; right
    rw [← joinedCurrent_back hy t h.2.1.2.2.1]
    exact hw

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
          rw [rule_finish hi hh.1]
          exact rule_implements hh.1
        · exact absurd rfl hne
  · exact absurd (by rw [getD_out (by rw [hy.1]; omega), getD_out (by rw [hc.1]; omega)]) hne

private theorem passAfterOrdinaryStill (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) (hm : NoOrdinaryMove x) : settlePass (settlePass x) = settlePass x := by
  have hL := settle_loop x hN ha hl
  have hlenF : (finishAttested x).s.tasks.length = x.s.tasks.length :=
    length_of_ids (whole_finishAttested x).1.2.2.1
  rw [hlenF] at hL
  have hall := claimAll hN ha hl hm
  have hY : settlePass x = settleAt x x.s.tasks.length := hL.2.2.2.2.1
  have hyN0 : ((settlePass x).s.tasks.map (·.id)).Nodup := by
    rw [(settled_pass x hN).2.2.1]; exact hN
  generalize hy : settlePass x = y at hY hyN0
  have hQ : Claim x x.s.tasks.length y := by rw [hY]; exact hall _ (Nat.le_refl _)
  obtain ⟨hylen, hytasks, hyF, hyK, hyR⟩ := hQ
  have hQy : Claim x x.s.tasks.length y := ⟨hylen, hytasks, hyF, hyK, hyR⟩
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
  refine ⟨fun hr => ⟨fun hok => ?_, fun _ => rfl⟩, fun hmv => ?_, fun _ _ => rfl⟩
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
            exact hnh ⟨back hnr hr, hok, hxv⟩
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
      rw [if_neg hnr, if_pos hh, rule_finish hk hh.1] at hmv
      rcases verifyingHeld_cases (x.s.tasks.getD k default) with he | he
      · rw [he] at hmv
        exact moves_not_rule (moves_back hQy (not_rejoined_id hN hk hnr) hmv) hh.1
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
    have hq := (claimStep hk hm hck rfl (hL.2.2.2.2.2.1 k hk)).2 hmx
    cases hgroup : x.group with
    | none =>
      have hckg := settleAt_no_take x k hgroup
      have hyg := settlePass_no_take x hgroup
      rw [hy] at hyg
      simp only [hckg] at hq
      obtain ⟨hg, hno⟩ := hm k hk hmx hckg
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
      rw [hU, hyg]
      refine ⟨fun h => absurd h (by simp only [not_or, Decidable.not_not]; exact ⟨hg, hshut⟩), fun _ _ =>
        ⟨⟨y, AttestFrame.refl y, hy0.symm⟩, hmx.1.2.1, by rw [hmx.1.1]; decide, ?_⟩⟩
      show y = waitAttestation (gateRead y k) k
      rw [hgate, hy0]
    | some g =>
      have hs := hL.2.2.2.2.2.1
      have hzero : (settleAt x 0).group = some g := by rw [settleAt_zero, finishAttested_group, hgroup]
      obtain ⟨u, hu⟩ : ∃ u, (settleAt x k).group = some u := by
        rcases take_between hs (Nat.zero_le k) (Nat.le_of_lt hk) hzero with h | h <;> exact ⟨_, h⟩
      simp only [hu] at hq
      have hnext := congrArg Stepping.group hq
      have hyg : y.group = some { u with reported := true } := by
        rw [hY]
        rcases take_between hs (Nat.succ_le_of_lt hk) (Nat.le_refl _) hnext with h | h <;> exact h
      show MovedStep y k y y
      unfold MovedStep
      dsimp only
      rw [hyg]
      exact congrArg (fun take => { y with group := take }) hyg

/-- A pass that moves no task leaves its output at a fixpoint. -/
theorem pass_after_still (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) (hm : NoMove x) : settlePass (settlePass x) = settlePass x :=
  passAfterOrdinaryStill x hN ha hl (fun k hk hmv _ => hm k hk hmv)

/-- Under a member's take, no pass moves a task. By the end of the first pass every attempted move's report is
already recorded, and the next pass has no rejoin or report left to perform. -/
theorem pass_after_member (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) {g : GroupTake} (hx : x.group = some g) :
    settlePass (settlePass x) = settlePass x := by
  have hL := settle_loop x hN ha hl
  rw [length_of_ids (whole_finishAttested x).1.2.2.1] at hL
  have hzero : (settleAt x 0).group = some g := by rw [settleAt_zero, finishAttested_group, hx]
  refine passAfterOrdinaryStill x hN ha hl fun k hk _ hn => ?_
  rcases take_between hL.2.2.2.2.2.1 (Nat.zero_le k) (Nat.le_of_lt hk) hzero with h | h <;>
    rw [h] at hn <;> contradiction

/-- info: 'Workflow.SettleStill.pass_after_member' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_after_member

namespace StillTake

private def target : Task :=
  { (default : Task) with
    id := "a", «at» := 2, state := TaskRunning, wait := WaitAttestation, pullState := PullRequestMerged,
    line := [
      { (default : LineStep) with phase := Planning, role := Planner },
      { (default : LineStep) with phase := Implementing, role := Implementer, implements := true, together := true },
      { (default : LineStep) with phase := Merging, role := Merger }] }

private def state : State :=
  { (default : State) with
    attests := true, tasks := [target, { (default : Task) with id := "b", state := TaskRunning }],
    rows := [{ (default : Row) with task := "a", place := 2, role := Implementer, completed := 1 }] }

private def input (member : Bool) : Stepping :=
  { s := state, effects := [], «at» := 1, group := if member then some { place := 2 } else none }

private theorem no_move (member : Bool) : NoMove (input member) := by
  intro k hk hm
  have hk' : k < 2 := hk
  have h : k = 0 ∨ k = 1 := by omega
  rcases h with rfl | rfl
  · cases member <;> decide +kernel
  · exact ((by decide +kernel : ¬ SettleAttest.MovesOn state (state.tasks.getD 1 default)) hm).elim

private theorem step_at (member : Bool) :
    SettleStep (input member) 0 (settleAt (input member) 0) (settleAt (input member) 1) := by
  have hN : ((input member).s.tasks.map (·.id)).Nodup := by
    change (state.tasks.map (·.id)).Nodup
    decide +kernel
  have h := settle_loop (input member) hN rfl rfl
  apply h.2.2.2.2.2.1 0
  cases member <;> decide +kernel

/-- The other task holds the gate shut; the member context records the move even when the task is already on main. -/
theorem witness :
    NoMove (input true) ∧ Claim (input true) 0 (settleAt (input true) 0) ∧
      SettleStep (input true) 0 (settleAt (input true) 0) (settleAt (input true) 1) ∧
      SettleAttest.MovesOn state target ∧ onMain target = true ∧
      (settleAt (input true) 0).group = some { place := 2 } ∧
      settleAt (input true) 1 = { settleAt (input true) 0 with group := some { place := 2, reported := true } } := by
  exact ⟨no_move true, claim_zero _, step_at true, by decide +kernel, rfl, rfl, rfl⟩

/-- With no member context the same blocked, on-main task leaves the stepping alone. -/
theorem control :
    NoMove (input false) ∧ Claim (input false) 0 (settleAt (input false) 0) ∧
      SettleStep (input false) 0 (settleAt (input false) 0) (settleAt (input false) 1) ∧
      SettleAttest.MovesOn state target ∧ onMain target = true ∧ settleAt (input false) 1 = settleAt (input false) 0 := by
  exact ⟨no_move false, claim_zero _, step_at false, by decide +kernel, rfl, rfl⟩

/-- The pre-join step theorem claimed the serial frame even when a member's take was attached. -/
theorem refutes :
    ¬ (∀ {x c c' : Stepping} {k : Nat}, k < x.s.tasks.length → NoMove x →
      Claim x k c → c = settleAt x k → SettleStep x k c c' →
      Claim x (k + 1) c' ∧
        (SettleAttest.MovesOn x.s (x.s.tasks.getD k default) →
          (onMain (x.s.tasks.getD k default) = false → c' = queueAttestationRead c c.s (x.s.tasks.getD k default)) ∧
          (onMain (x.s.tasks.getD k default) = true → c' = c))) := by
  intro old
  obtain ⟨hNo, hC, hStep, hMove, hMain, hg, hOut⟩ := witness
  have h := ((old (by decide : 0 < (input true).s.tasks.length) hNo hC rfl hStep).2 hMove).2 hMain
  have he := congrArg Stepping.group h
  rw [hOut, hg] at he
  exact (by decide : some ({ place := 2, reported := true } : GroupTake) ≠ some { place := 2 }) he

private def openInput (member : Bool) : Stepping :=
  { input member with s.tasks := [target] }

private def waitCount (ts : List Task) : Nat :=
  ts.countP fun t => t.state == TaskRunning && t.wait == WaitAttestation

/-- An open gate gives the same task a move by the rule; under a take, the wait count is unchanged. -/
theorem open_witness :
    let x := openInput true
    x.s.attests = true ∧ x.s.lingers = false ∧ (x.s.tasks.map (·.id)).Nodup ∧
      SettleAttest.MovesOn x.s target ∧ GateRead target ∧ GateOpensAt (settleAt x 0) 0 ∧
      waitCount (settlePass x).s.tasks = waitCount x.s.tasks := by
  decide +kernel

/-- Removing only the take lets the move reduce the number of tasks waiting for attestation. -/
theorem open_control :
    let x := openInput false
    SettleAttest.MovesOn x.s target ∧ GateOpensAt (settleAt x 0) 0 ∧
      waitCount (settlePass x).s.tasks < waitCount x.s.tasks := by
  decide +kernel

/-- The old strict wait-count conclusion requires the ordinary move, not a member's take. -/
theorem refutes_waits :
    ¬ (∀ (x : Stepping), (x.s.tasks.map (·.id)).Nodup → x.s.attests = true → x.s.lingers = false →
      waitCount (settlePass x).s.tasks ≤ waitCount x.s.tasks ∧
        ((∃ k, k < x.s.tasks.length ∧ SettleAttest.MovesOn x.s (x.s.tasks.getD k default) ∧
            (¬ GateRead (x.s.tasks.getD k default) ∨ GateOpensAt (settleAt x k) k)) →
          waitCount (settlePass x).s.tasks < waitCount x.s.tasks)) := by
  intro old
  obtain ⟨ha, hl, hN, hMove, -, hGate, hcount⟩ := open_witness
  have h := (old (openInput true) hN ha hl).2 ⟨0, by decide +kernel, hMove, Or.inr hGate⟩
  rw [hcount] at h
  exact Nat.lt_irrefl _ h

/-- info: 'Workflow.SettleStill.StillTake.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness
/-- info: 'Workflow.SettleStill.StillTake.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.SettleStill.StillTake.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.SettleStill.StillTake.open_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_witness
/-- info: 'Workflow.SettleStill.StillTake.open_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_control
/-- info: 'Workflow.SettleStill.StillTake.refutes_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_waits

/-- The stop test cannot see the report flag: this pass makes only that change. -/
theorem quiet_witness :
    let x := input true
    (x.s.tasks.map (·.id)).Nodup ∧ SettleRepeat.PassQuiet x ∧
      settlePass x = { x with group := some { place := 2, reported := true } } ∧
      settlePass (settlePass x) = settlePass x := by
  exact ⟨by decide +kernel, by decide +kernel, rfl, rfl⟩

/-- The same quiet pass with no take leaves the input itself fixed. -/
theorem quiet_control :
    SettleRepeat.PassQuiet (input false) ∧ settlePass (input false) = input false := by
  exact ⟨by decide +kernel, rfl⟩

theorem refutes_quiet_input :
    ¬ (∀ (x : Stepping), (x.s.tasks.map (·.id)).Nodup → SettleRepeat.PassQuiet x → settlePass x = x) := by
  intro old
  obtain ⟨hN, hq, hstep, -⟩ := quiet_witness
  have hg := congrArg Stepping.group (old (input true) hN hq)
  rw [hstep] at hg
  exact (by decide : some ({ place := 2, reported := true } : GroupTake) ≠ some { place := 2 }) hg

/-- info: 'Workflow.SettleStill.StillTake.quiet_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms quiet_witness
/-- info: 'Workflow.SettleStill.StillTake.quiet_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms quiet_control
/--
info: 'Workflow.SettleStill.StillTake.refutes_quiet_input' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_quiet_input

end StillTake
end SettleStill

end Workflow
