import Cores.Workflow.S6LostFrame

/-!
# A lost worker's restarts within the hour stay below the deployment's limit (INFRA-6532, INFRA-3570 S6)

Go's `workerLostJudge` keeps a point for each end of a step's worker's session (`State.lostWorkers`, `keepLost`), and
owes the step's entry again only while fewer than `launch_failure_limit` of them, this one counted, fall within the hour
at that claim's run of the step (`lostAtRun`); at the limit it stops and tells the architect (`Restart.stopped`).

`restarts_bounded`: over the copy's `step`, from any state, along any events whose lost workers carry one limit `L > 0`,
the lost workers that owe again the entry of one run (an `owe_entry` of its claim, task, place and entry) within any
hour number at most `L - 1`. It reads what the run of events must give (`Hyps`):

- `limit`: each lost worker carries the deployment's one limit (Go: `WorkerLost.Limit` is the deployment's
  `launch_failure_limit`, read once per daemon);
- `nonneg` and `mono`: the events' times are not below 0 and do not decrease. The runner applies each event of an issue
  at the larger of the issue's last runner time and its clock (corerun/apply.go `Apply`, `ApplyIn`, `DeliverPoint`),
  starting from 0, and writes that time into the event (`Core.At`, corerun/workflowcore/workflowcore.go); corerun's
  `TestASubjectsApplyTimeNeverGoesBack` holds that order with a clock that steps back;
- `size`: the points kept and the events number fewer than `2 ^ 62`, so `lostAtRun`'s `Int64` count does not wrap.

Every other event keeps the points (`step_lostWorkers`, `S6LostFrame.lean`). The proof: points are only appended, and
each owe again of a run within the hour appends a point of that run at its time. At the last such owe within an hour,
every earlier one's point lies within the hour before it (the times do not decrease), so `lostAtRun` counts them all,
and the judge owed again only because that count plus one is below `L`.
-/

namespace Workflow.S6Bound

open Workflow

/-! ## What the bound counts -/

/-- Each event of `es` with the state `σ` applies it to, from `s`. -/
def traceWith (σ : State → Event → State × List Effect) (s : State) : List Event → List (State × Event)
  | [] => []
  | e :: es => (s, e) :: traceWith σ (σ s e).1 es

/-- Whether an event's output owes again the entry of `k`'s run: an `owe_entry` of `k`'s claim, task, place and entry. -/
def reowedBy (out : State × List Effect) (k : LostWorker) : Bool :=
  out.2.any fun f => f.kind == EffectOweEntry && f.owe.claim == k.claim && f.owe.task == k.task &&
    f.owe.place == k.place && f.owe.entry == k.entry

/-- Whether time `t` falls within the hour that ends at `T`. -/
def inHour (T : Int) (t : Core.Time) : Bool :=
  decide (T - lostWorkerWindow.toInt < t.toInt) && decide (t.toInt ≤ T)

/-- The number of the lost workers of `es` from `s` whose output owes again the entry of `k`'s run within the hour
that ends at `T`. -/
def reowesWithin (σ : State → Event → State × List Effect) (s : State) (es : List Event) (k : LostWorker) (T : Int) :
    Nat :=
  ((traceWith σ s es).filter fun x =>
    x.2.kind == EventWorkerLost && inHour T x.2.«at» && reowedBy (σ x.1 x.2) k).length

/-- What the bound reads of a run of events `es` from `s` under the limit `L`. -/
structure Hyps (s : State) (es : List Event) (L : Int64) : Prop where
  limit : ∀ e ∈ es, e.kind = EventWorkerLost → e.workerLost.limit = L
  nonneg : ∀ e ∈ es, 0 ≤ e.«at».toInt
  mono : es.Pairwise fun a b => a.«at».toInt ≤ b.«at».toInt
  size : s.lostWorkers.length + es.length < 2 ^ 62

/-- The guarantee over a step `σ`: along every run of events that meets `Hyps`, the lost workers that owe again the
entry of one run within any hour number at most `L - 1`. -/
def Bounded (σ : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (es : List Event) (L : Int64), 0 < L.toInt → Hyps s es L →
    ∀ (k : LostWorker) (T : Int), (reowesWithin σ s es k T : Int) ≤ L.toInt - 1

/-! ## The lost worker's step -/

theorem window_toInt : lostWorkerWindow.toInt = 3600000 := by decide

theorem step_workerLost {s : State} {e : Event} (hk : e.kind = EventWorkerLost) :
    step s e = restartOut s e.«at» (workerLostJudge s e.«at» e.workerLost) := by
  simp [step, hk, workerLost, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent,
    EventSettle, EventSettleStart, EventWorkPoint, EventBackward, EventRetry, EventWorkerLost]

/-- What a lost worker's judge decides: nothing; the entry owed again, `p` the point of its end at `at_`, under the
limit; or the stop, `p` that point. -/
theorem judge_cases (s : State) (at_ : Core.Time) (w : WorkerLost) :
    workerLostJudge s at_ w = .nothing ∨
    (∃ o p, workerLostJudge s at_ w = .reowe o (some p) ∧ p.«at» = at_ ∧ o.claim = p.claim ∧ o.task = p.task ∧
      o.place = p.place ∧ o.entry = p.entry ∧ ¬ (w.limit > 0 && lostAtRun s p + 1 ≥ w.limit) = true) ∨
    (∃ o p, workerLostJudge s at_ w = .stopped o p w.limit ∧ p.«at» = at_) := by
  unfold workerLostJudge
  split
  · exact Or.inl rfl
  · split
    · exact Or.inl rfl
    · dsimp only
      split
      · exact Or.inl rfl
      · split
        · exact Or.inr (Or.inr ⟨_, _, rfl, rfl⟩)
        · exact Or.inr (Or.inl ⟨_, _, rfl, rfl, rfl, rfl, rfl, rfl, by assumption⟩)

/-- The point `keepLost` keeps of `p` beside the points `ws`. -/
def keptPoint (ws : List LostWorker) (p : LostWorker) : LostWorker :=
  { p with n := ws.foldl (fun n q => if sameRun q p && q.n ≥ n then q.n + 1 else n) p.n }

theorem keptPoint_sameRun (ws : List LostWorker) (p : LostWorker) : sameRun (keptPoint ws p) p = true := by
  simp [keptPoint, sameRun]

theorem out_reowe_lost (s : State) (at_ : Core.Time) (o : Owe) (p : LostWorker) :
    (restartOut s at_ (.reowe o (some p))).1.lostWorkers = s.lostWorkers ++ [keptPoint s.lostWorkers p] := by
  first
  | rfl
  | simp [restartOut, keepLost, owe, emit, keptPoint]

theorem out_stopped_lost (s : State) (at_ : Core.Time) (o : Owe) (p : LostWorker) (l : Int64) :
    (restartOut s at_ (.stopped o p l)).1.lostWorkers = s.lostWorkers ++ [keptPoint s.lostWorkers p] := by
  first
  | rfl
  | simp [restartOut, keepLost, emit, keptPoint]

theorem reowedBy_reowe (s : State) (at_ : Core.Time) (o : Owe) (p k : LostWorker) :
    reowedBy (restartOut s at_ (.reowe o (some p))) k =
      (o.claim == k.claim && o.task == k.task && o.place == k.place && o.entry == k.entry) := by
  simp [reowedBy, restartOut, keepLost, owe, emit, EffectOpen, EffectOweEntry]

theorem reowedBy_stopped (s : State) (at_ : Core.Time) (o : Owe) (p : LostWorker) (l : Int64) (k : LostWorker) :
    reowedBy (restartOut s at_ (.stopped o p l)) k = false := by
  simp [reowedBy, restartOut, keepLost, emit, EffectNotice, EffectOweEntry]

theorem reowedBy_nothing (s : State) (at_ : Core.Time) (k : LostWorker) :
    reowedBy (restartOut s at_ .nothing) k = false := rfl

/-! ## The count the judge reads -/

theorem sameRun_trans {a b c : LostWorker} (h1 : sameRun a b = true) (h2 : sameRun b c = true) :
    sameRun a c = true := by
  simp only [sameRun, Bool.and_eq_true, beq_iff_eq] at *
  obtain ⟨⟨⟨h1a, h1b⟩, h1c⟩, h1d⟩ := h1
  obtain ⟨⟨⟨h2a, h2b⟩, h2c⟩, h2d⟩ := h2
  exact ⟨⟨⟨h1a.trans h2a, h1b.trans h2b⟩, h1c.trans h2c⟩, h1d.trans h2d⟩

theorem sameRun_symm {a b : LostWorker} (h : sameRun a b = true) : sameRun b a = true := by
  simp only [sameRun, Bool.and_eq_true, beq_iff_eq] at *
  obtain ⟨⟨⟨ha, hb⟩, hc⟩, hd⟩ := h
  exact ⟨⟨⟨ha.symm, hb.symm⟩, hc.symm⟩, hd.symm⟩

/-- `lostAtRun` counts at least every sublist of the kept points whose points it reads. -/
theorem lostAtRun_count (s : State) (p : LostWorker) :
    ∃ c : Nat, lostAtRun s p = Int64.ofNat c ∧ c ≤ s.lostWorkers.length ∧
      ∀ acc : List LostWorker, acc.Sublist s.lostWorkers →
        (∀ q ∈ acc, sameRun q p = true ∧ q.«at» ≤ p.«at» ∧ q.«at» > p.«at» - lostWorkerWindow) → acc.length ≤ c := by
  refine ⟨_, rfl, List.length_filter_le _ _, fun acc hsub hacc => ?_⟩
  have h1 := hsub.filter (fun q => sameRun q p && q.«at» ≤ p.«at» && q.«at» > p.«at» - lostWorkerWindow)
  rw [List.filter_eq_self.mpr (fun q hq => by
    obtain ⟨ha, hb, hc⟩ := hacc q hq
    simp [ha, hb, hc])] at h1
  exact h1.length_le

theorem ofNat_add_one_toInt {c : Nat} (h : c < 2 ^ 62) : (Int64.ofNat c + 1).toInt = c + 1 := by
  rw [Int64.toInt_add, Int64.toInt_ofNat_of_lt (by omega), Int64.toInt_one]
  apply Int.bmod_eq_of_le <;> omega

theorem sub_window_toInt {t : Core.Time} (h : 0 ≤ t.toInt) : (t - lostWorkerWindow).toInt = t.toInt - 3600000 := by
  rw [Int64.toInt_sub, window_toInt]
  have hle := Int64.toInt_le t
  have hm : Int64.maxValue.toInt = 2 ^ 63 - 1 := by decide
  apply Int.bmod_eq_of_le <;> omega

/-! ## The bound -/

theorem reowesWithin_cons (σ : State → Event → State × List Effect) (s : State) (e : Event) (es : List Event)
    (k : LostWorker) (T : Int) :
    reowesWithin σ s (e :: es) k T =
      (if (e.kind == EventWorkerLost && inHour T e.«at» && reowedBy (σ s e) k) = true then 1 else 0) +
        reowesWithin σ (σ s e).1 es k T := by
  unfold reowesWithin
  rw [show traceWith σ s (e :: es) = (s, e) :: traceWith σ (σ s e).1 es from rfl, List.filter_cons]
  split <;> simp_all <;> omega

/-- The induction of `restarts_bounded`: `acc` are kept points of `k`'s run within the hour that ends at `T`, none later
than an event still to come, each the point of an owe again already counted. -/
theorem bound_aux (L : Int64) (hL : 0 < L.toInt) (k : LostWorker) (T : Int) :
    ∀ (es : List Event) (s : State) (acc : List LostWorker), Hyps s es L → acc.Sublist s.lostWorkers →
      (∀ q ∈ acc, sameRun q k = true ∧ T - 3600000 < q.«at».toInt ∧ ∀ e ∈ es, q.«at».toInt ≤ e.«at».toInt) →
      reowesWithin step s es k T = 0 ∨ (acc.length + reowesWithin step s es k T : Int) ≤ L.toInt - 1 := by
  intro es
  induction es with
  | nil => intro _ _ _ _ _; exact Or.inl rfl
  | cons e es ih =>
    intro s acc h hsub hacc
    have hmono := List.pairwise_cons.mp h.mono
    have hrest : ∀ add : List LostWorker, (step s e).1.lostWorkers = s.lostWorkers ++ add → add.length ≤ 1 →
        Hyps (step s e).1 es L := fun add hadd hlen =>
      { limit := fun e' he' => h.limit e' (List.mem_cons_of_mem _ he')
        nonneg := fun e' he' => h.nonneg e' (List.mem_cons_of_mem _ he')
        mono := hmono.2
        size := by
          have hs := h.size
          rw [hadd, List.length_append]
          simp only [List.length_cons] at hs
          omega }
    have hacc' : ∀ q ∈ acc, sameRun q k = true ∧ T - 3600000 < q.«at».toInt ∧
        ∀ e' ∈ es, q.«at».toInt ≤ e'.«at».toInt :=
      fun q hq => ⟨(hacc q hq).1, (hacc q hq).2.1, fun e' he' => (hacc q hq).2.2 e' (List.mem_cons_of_mem _ he')⟩
    have pass : ∀ add : List LostWorker, (step s e).1.lostWorkers = s.lostWorkers ++ add → add.length ≤ 1 →
        (e.kind == EventWorkerLost && inHour T e.«at» && reowedBy (step s e) k) = false →
        reowesWithin step s (e :: es) k T = 0 ∨
          (acc.length + reowesWithin step s (e :: es) k T : Int) ≤ L.toInt - 1 := by
      intro add hadd hlen hf
      rw [reowesWithin_cons, hf]
      simp only [Bool.false_eq_true, ↓reduceIte, Nat.zero_add]
      exact ih _ acc (hrest add hadd hlen) (by rw [hadd]; exact hsub.trans (List.sublist_append_left _ _)) hacc'
    by_cases hk : e.kind = EventWorkerLost
    · have hstep := step_workerLost (s := s) hk
      have hw := h.limit e List.mem_cons_self hk
      have he0 := h.nonneg e List.mem_cons_self
      rcases judge_cases s e.«at» e.workerLost with hj | ⟨o, p, hj, hpa, hc1, hc2, hc3, hc4, hc⟩ | ⟨o, p, hj, hpa⟩
      · refine pass [] (by rw [hstep, hj]; simp [restartOut]) (by simp) ?_
        rw [hstep, hj, reowedBy_nothing]
        simp
      · have hlw : (step s e).1.lostWorkers = s.lostWorkers ++ [keptPoint s.lostWorkers p] := by
          rw [hstep, hj]; exact out_reowe_lost _ _ _ _
        have hro : reowedBy (step s e) k =
            (o.claim == k.claim && o.task == k.task && o.place == k.place && o.entry == k.entry) := by
          rw [hstep, hj]; exact reowedBy_reowe _ _ _ _ _
        by_cases hcount : (e.kind == EventWorkerLost && inHour T e.«at» && reowedBy (step s e) k) = true
        · have hc' := hcount
          simp only [Bool.and_eq_true] at hc'
          obtain ⟨⟨-, hin⟩, hre⟩ := hc'
          simp only [inHour, window_toInt, Bool.and_eq_true, decide_eq_true_eq] at hin
          rw [hro] at hre
          simp only [Bool.and_eq_true, beq_iff_eq] at hre
          obtain ⟨⟨⟨hk1, hk2⟩, hk3⟩, hk4⟩ := hre
          have hpk : sameRun p k = true := by
            simp only [sameRun, Bool.and_eq_true, beq_iff_eq]
            exact ⟨⟨⟨hc1.symm.trans hk1, hc2.symm.trans hk2⟩, hc3.symm.trans hk3⟩, hc4.symm.trans hk4⟩
          obtain ⟨c, hcEq, hcle, hcacc⟩ := lostAtRun_count s p
          have hp0 : 0 ≤ p.«at».toInt := by rw [hpa]; exact he0
          obtain ⟨hin1, hin2⟩ := hin
          have hlen : acc.length ≤ c := hcacc acc hsub fun q hq => by
            obtain ⟨hq1, hq2, hq3⟩ := hacc q hq
            have hqe := hq3 e List.mem_cons_self
            refine ⟨sameRun_trans hq1 (sameRun_symm hpk), ?_, ?_⟩
            · rw [Int64.le_iff_toInt_le, hpa]; exact hqe
            · show p.«at» - lostWorkerWindow < q.«at»
              rw [Int64.lt_iff_toInt_lt, sub_window_toInt hp0, hpa]
              omega
          have hcs : c < 2 ^ 62 := by
            have hs := h.size
            simp only [List.length_cons] at hs
            omega
          rw [hw, hcEq] at hc
          have hL0 : (0 : Int64) < L := by
            rw [Int64.lt_iff_toInt_lt, Int64.toInt_zero]; exact hL
          simp only [Bool.and_eq_true, decide_eq_true_eq, not_and, ge_iff_le, gt_iff_lt] at hc
          have hge := hc hL0
          rw [Int64.le_iff_toInt_le, ofNat_add_one_toInt hcs] at hge
          have hlt : (c : Int) + 1 < L.toInt := by omega
          have hnext := ih (step s e).1 (acc ++ [keptPoint s.lostWorkers p]) (hrest _ hlw (by simp))
            (by rw [hlw]; exact hsub.append (List.Sublist.refl _)) (fun q hq => by
              rcases List.mem_append.mp hq with hq | hq
              · exact hacc' q hq
              · rw [List.mem_singleton] at hq
                subst hq
                refine ⟨sameRun_trans (keptPoint_sameRun _ _) hpk, ?_, fun e' he' => ?_⟩
                · show T - 3600000 < p.«at».toInt
                  rw [hpa]; exact hin1
                · show p.«at».toInt ≤ e'.«at».toInt
                  rw [hpa]; exact hmono.1 e' he')
          rw [reowesWithin_cons, if_pos hcount]
          right
          rcases hnext with h0 | h1
          · rw [h0]; push_cast; omega
          · rw [List.length_append, List.length_singleton] at h1
            push_cast at h1 ⊢
            omega
        · exact pass _ hlw (by simp) (by simpa using hcount)
      · have hlw : (step s e).1.lostWorkers = s.lostWorkers ++ [keptPoint s.lostWorkers p] := by
          rw [hstep, hj]; exact out_stopped_lost _ _ _ _ _
        refine pass _ hlw (by simp) ?_
        rw [hstep, hj, reowedBy_stopped]
        simp
    · have hkeep := step_lostWorkers s e hk
      have hkf : (e.kind == EventWorkerLost) = false := by simpa using hk
      refine pass [] (by rw [List.append_nil]; exact hkeep) (by simp) ?_
      simp [hkf]

/-- **The bound.** Along events from any state whose lost workers carry one limit `L > 0`, and whose times are not
below 0 and do not decrease (`Hyps`), the lost workers that owe again the entry of one run within any hour number at
most `L - 1`. -/
theorem restarts_bounded : Bounded step := by
  intro s es L hL h k T
  rcases bound_aux L hL k T es s [] h (List.nil_sublist _) (by simp) with h0 | h1
  · rw [h0]; omega
  · rw [List.length_nil] at h1
    omega

end Workflow.S6Bound

/-- info: 'Workflow.S6Bound.restarts_bounded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.S6Bound.restarts_bounded
