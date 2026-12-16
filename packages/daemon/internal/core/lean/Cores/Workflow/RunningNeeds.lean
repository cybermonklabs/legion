import Cores.Workflow.SettlePasses
import Cores.Workflow.C5Settle

/-!
# A running task whose needs gained a task: the stale run end, the wait, and the rejoin (INFRA-3570, INFRA-6532)

LEGION's decisions of 2026-12-16 14:38Z and 14:46Z, written in the copy before the Go. A later version of the plan may
add needs to a running task that implements nothing, on a task the same version adds (the plan route's acceptance,
which the copy does not model: the core reads only the accepted version's `Needs`, through Load). A need is gained
where the task's joined inputs hold no key of it (`gainedNeeds`); an input the task joined and another attester
returned keeps its key, so it is no gain.

- The stale end (`StaleRunEnds`, clause 2): a running task that implements nothing, at a place of its line with no
  wait, that gained a need whose work is not in (`EndsStale`), waits for attestation after a `Settle`, its Pass,
  JoinAttempt and place unchanged (no round, no new attempt); each of its open runs outside a retro leaves
  `OpenRuns`, each of its runs of the issue's generation ends `stopped` (no report), the settle owes nothing of it
  for an ended run, and starts nothing of it.
- The wait (`HeldUntilIn`): while the gained need's work is not in, a `Settle` leaves the task as it is and starts
  nothing of it, so no second start of its step runs at the join it has.
- The rejoin (`GainedRejoins`, clause 3): once the work is in, a `Settle` sends the task back to its first attesting
  place, running, waiting for its join at the next attempt, and asks that join: its step runs again at the new
  joined head.
- The returned input (`ReturnedUnchanged`): a running task whose join is not ready and that gained no need keeps
  today's behaviour exactly: it is left as it is and its open run stays open.

Each statement reads a settle function over every input in the settle's contract (distinct task ids, a plan that
attests, a tree that does not linger), so a planted settle can be refuted: `Faults/RunStaysOpen.lean` (today's
settle), `Faults/EndsNoRejoin.lean` (a settle that ends the run and never rejoins) and `Faults/ReturnedEnds.lean`
(a settle that also ends the run of a returned input).
-/

namespace Workflow

namespace RunningNeeds

open SettleFrame SettleAttest SettleRules SettleKeeps SettlePasses

set_option linter.unusedSimpArgs false

/-! ## What an effect does to a task's step -/

/-- `f` starts the step of task `id`: an owed start, a held start, or a join. -/
def StartsTask (id : String) (f : Effect) : Prop :=
  (f.kind = EffectOweTask ∨ f.kind = EffectOweEntry ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = id ∨
    f.kind = EffectJoin ∧ f.join.task = id

/-- `f` ends the step of task `id`. -/
def EndsTask (id : String) (f : Effect) : Prop := f.kind = EffectEndStep ∧ f.step.task = id

/-- `f` neither starts nor ends the step of task `id`. -/
def Foreign (id : String) (f : Effect) : Prop := ¬ StartsTask id f ∧ ¬ EndsTask id f

/-- Every effect of `b` is one of `a` or foreign to `id`. -/
def FromOr (id : String) (a b : List Effect) : Prop := ∀ f ∈ b, f ∈ a ∨ Foreign id f

theorem FromOr.refl (id : String) (a : List Effect) : FromOr id a a := fun _ h => Or.inl h

theorem FromOr.trans {id : String} {a b c : List Effect} (h1 : FromOr id a b) (h2 : FromOr id b c) :
    FromOr id a c := fun f hf => (h2 f hf).elim (fun h => h1 f h) Or.inr

theorem FromOr.append {id : String} {a l : List Effect} (h : ∀ f ∈ l, Foreign id f) : FromOr id a (a ++ l) :=
  fun f hf => (List.mem_append.mp hf).elim Or.inl (fun h' => Or.inr (h f h'))

theorem FromOr.of_eq {id : String} {a b : List Effect} (h : b = a) : FromOr id a b := by
  rw [h]; exact FromOr.refl id a

theorem foreign_kind {id : String} {f : Effect} (h1 : f.kind ≠ EffectOweTask) (h2 : f.kind ≠ EffectOweEntry)
    (h3 : f.kind ≠ EffectAwaitAgent) (h4 : f.kind ≠ EffectJoin) (h5 : f.kind ≠ EffectEndStep) : Foreign id f := by
  refine ⟨?_, fun h => h5 h.1⟩
  rintro (⟨h | h | h, -⟩ | ⟨h, -⟩)
  · exact h1 h
  · exact h2 h
  · exact h3 h
  · exact h4 h

theorem foreign_owe {id : String} {f : Effect} (ho : f.owe.task ≠ id) (h4 : f.kind ≠ EffectJoin)
    (h5 : f.kind ≠ EffectEndStep) : Foreign id f := by
  refine ⟨?_, fun h => h5 h.1⟩
  rintro (⟨-, h⟩ | ⟨h, -⟩)
  · exact ho h
  · exact h4 h

theorem foreign_join {id : String} {f : Effect} (hj : f.join.task ≠ id) (h1 : f.kind ≠ EffectOweTask)
    (h2 : f.kind ≠ EffectOweEntry) (h3 : f.kind ≠ EffectAwaitAgent) (h5 : f.kind ≠ EffectEndStep) :
    Foreign id f := by
  refine ⟨?_, fun h => h5 h.1⟩
  rintro (⟨h | h | h, -⟩ | ⟨-, h⟩)
  · exact h1 h
  · exact h2 h
  · exact h3 h
  · exact hj h

theorem foreign_end {id : String} {f : Effect} (hs : f.step.task ≠ id) (h1 : f.kind ≠ EffectOweTask)
    (h2 : f.kind ≠ EffectOweEntry) (h3 : f.kind ≠ EffectAwaitAgent) (h4 : f.kind ≠ EffectJoin) :
    Foreign id f := by
  refine ⟨?_, fun h => hs h.2⟩
  rintro (⟨h | h | h, -⟩ | ⟨h, -⟩)
  · exact h1 h
  · exact h2 h
  · exact h3 h
  · exact h4 h

/-- `Foreign` of an effect of the copy whose kind is a literal none of the five kinds. -/
macro "foreign_lit" : tactic => `(tactic| exact foreign_kind (by (try dsimp only); decide) (by (try dsimp only); decide)
  (by (try dsimp only); decide) (by (try dsimp only); decide) (by (try dsimp only); decide))

theorem foreign_id {id : String} {f : Effect} (n : Core.EffectID) (h : Foreign id f) : Foreign id { f with id := n } :=
  h

theorem foreign_stamped {id : String} : ∀ (L : Core.EffectID) (l : List Effect), (∀ g ∈ l, Foreign id g) →
    ∀ f ∈ stamped L l, Foreign id f
  | _, [], _ => by simp [stamped]
  | L, e :: l, h => by
    intro f hf
    simp only [stamped, List.mem_cons] at hf
    rcases hf with rfl | hf
    · exact foreign_id _ (h e List.mem_cons_self)
    · exact foreign_stamped (L + 1) l (fun g hg => h g (List.mem_cons_of_mem _ hg)) f hf

theorem foreign_numbered {id : String} : ∀ (L : Core.EffectID) (l : List Effect), (∀ g ∈ l, Foreign id g) →
    ∀ f ∈ numbered L l, Foreign id f
  | _, [], _ => by simp [numbered]
  | L, e :: l, h => by
    intro f hf
    simp only [numbered, List.mem_cons] at hf
    rcases hf with rfl | hf
    · exact foreign_id _ (h e List.mem_cons_self)
    · exact foreign_numbered (L + 1) l (fun g hg => h g (List.mem_cons_of_mem _ hg)) f hf

theorem foreign_emitted_moot {id : String} (issue : String) (by_ : Core.Withdrawal) :
    ∀ (L : Core.EffectID) (os : List Owed), ∀ f ∈ emitted (mootOf issue by_) L os, Foreign id f
  | _, [] => by simp [emitted]
  | L, o :: os => by
    intro f hf
    simp only [emitted, List.mem_cons] at hf
    rcases hf with rfl | hf
    · unfold mootOf; foreign_lit
    · exact foreign_emitted_moot issue by_ (L + 1) os f hf

theorem foreign_startWithdrawals {id : String} (issue : String) (g : Int64) (task : String) (by_ : Core.Withdrawal) :
    ∀ (L : Core.EffectID) (ws : List AgentWaiter), ∀ f ∈ startWithdrawals issue g task by_ L ws, Foreign id f
  | _, [] => by simp [startWithdrawals]
  | L, w :: ws => by
    intro f hf
    unfold startWithdrawals at hf
    split at hf
    · simp only [List.mem_cons] at hf
      rcases hf with rfl | hf
      · foreign_lit
      · exact foreign_startWithdrawals issue g task by_ (L + 1) ws f hf
    · exact foreign_startWithdrawals issue g task by_ L ws f hf

theorem foreign_toldAt {id : String} (n : Notice) (i : Core.EffectID) : ∀ f ∈ toldAt n i, Foreign id f := by
  intro f hf
  unfold toldAt at hf
  split at hf
  · simp at hf
  · simp only [List.mem_singleton] at hf
    subst hf
    unfold noticeOf; foreign_lit

theorem foreign_owedEffects {id : String} (s : State) (i : Core.EffectID) (o : Owe) (ho : o.task ≠ id) :
    ∀ f ∈ owedEffects s EffectOweTask i o, Foreign id f := by
  intro f hf
  simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
  rcases hf with rfl | rfl
  · exact foreign_owe ho (by dsimp only; decide) (by dsimp only; decide)
  · foreign_lit

theorem workedEnd_task (w : StepRecord) : (workedEnd w).task = w.task := by
  unfold workedEnd
  split <;> rfl

/-! ## An entry starts and ends only the entered task -/

/-- Every effect an entry of `T'` adds starts or ends no task but `T'`, beside the effects that follow it. -/
theorem entry_from {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect} {id : String}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hid : T'.id ≠ id) (hs : ∀ g ∈ suffix, Foreign id g) :
    FromOr id B.effects effs := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {before : List Effect},
      FromOr id B.effects before → EntryOutput next last ra before suffix s' effs → FromOr id B.effects effs := by
    intro next last ra before hb ho
    rw [ho.2]
    intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · exact hb f hf
    · exact Or.inr (foreign_stamped _ _ hs f hf)
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · refine hout ?_ (h3 hh hc ha)
        exact FromOr.append (foreign_toldAt _ _)
      · refine SettleAttest.by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => hout ?_ ho) (fun hr => ?_)
        · intro f hf
          simp only [List.mem_append, List.mem_cons, List.mem_nil_iff, or_false] at hf
          rcases hf with ((((hf | hf) | hf) | hf | hf) | hf)
          · exact Or.inl hf
          · exact Or.inr (foreign_emitted_moot _ _ _ _ f hf)
          · exact Or.inr (foreign_startWithdrawals _ _ _ _ _ _ f hf)
          · subst hf; exact Or.inr (foreign_owe hid (by dsimp only; decide) (by dsimp only; decide))
          · subst hf; exact Or.inr (by foreign_lit)
          · exact Or.inr (foreign_toldAt _ _ f hf)
        · obtain ⟨i5, i6, i7⟩ := hr
          refine SettleAttest.by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => hout ?_ ho) (fun hr => ?_)
          · intro f hf
            simp only [List.mem_append, List.mem_cons, List.mem_nil_iff, or_false] at hf
            rcases hf with (((hf | hf) | hf) | hf) | hf
            · exact Or.inl hf
            · exact Or.inr (foreign_startWithdrawals _ _ _ _ _ _ f hf)
            · exact Or.inr (foreign_emitted_moot _ _ _ _ f hf)
            · exact Or.inr (foreign_toldAt _ _ f hf)
            · subst hf; exact Or.inr (by foreign_lit)
          · obtain ⟨j6, j7⟩ := hr
            refine SettleAttest.by_bool j6 j7 (fun ho => hout ?_ ho) (fun ho => hout ?_ ho)
            · intro f hf
              simp only [List.mem_append] at hf
              rcases hf with ((hf | hf) | hf) | hf
              · exact Or.inl hf
              · exact Or.inr (foreign_startWithdrawals _ _ _ _ _ _ f hf)
              · exact Or.inr (foreign_emitted_moot _ _ _ _ f hf)
              · exact Or.inr (foreign_toldAt _ _ f hf)
            · intro f hf
              simp only [List.mem_append] at hf
              rcases hf with ((((hf | hf) | hf) | hf) | hf) | hf
              · exact Or.inl hf
              · exact Or.inr (foreign_startWithdrawals _ _ _ _ _ _ f hf)
              · exact Or.inr (foreign_emitted_moot _ _ _ _ f hf)
              · exact Or.inr (foreign_owedEffects _ _ _ hid f hf)
              · exact Or.inr (foreign_toldAt _ _ f hf)
              · split at hf
                · simp only [List.mem_singleton] at hf
                  subst hf
                  exact Or.inr (by foreign_lit)
                · simp at hf
    · refine hout ?_ (h2 hh hc)
      intro f hf
      simp only [List.mem_append, List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with hf | hf | hf
      · exact Or.inl hf
      · subst hf; exact Or.inr (by foreign_lit)
      · subst hf; unfold noticeOf; exact Or.inr (by foreign_lit)
  · refine hout ?_ (h1 hh)
    intro f hf
    simp only [List.mem_append] at hf
    rcases hf with (hf | hf) | hf
    · exact Or.inl hf
    · exact Or.inr (foreign_toldAt _ _ f hf)
    · split at hf
      · simp only [List.mem_singleton] at hf
        subst hf
        unfold retroHeldOf noticeOf
        exact Or.inr (by foreign_lit)
      · simp at hf

/-- A move from `B` of the task at index `i` starts and ends no task but that task. -/
theorem movesFrom_from {s : State} {B : Stepping} {i : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s' : State} {effs : List Effect} {id : String} (h : MovesFrom s B i c e w s' effs)
    (hid : (B.s.tasks.getD i default).id ≠ id) (hw : w.task ≠ id) : FromOr id B.effects effs := by
  have hend : ∀ g ∈ [endStepOf (workedEnd w)], Foreign id g := by
    intro g hg
    simp only [List.mem_singleton] at hg
    subst hg
    refine foreign_end ?_ (by dsimp only [endStepOf]; decide) (by dsimp only [endStepOf]; decide)
      (by dsimp only [endStepOf]; decide) (by dsimp only [endStepOf]; decide)
    show (workedEnd w).task ≠ id
    rw [workedEnd_task]; exact hw
  unfold MovesFrom at h
  dsimp only at h
  by_cases hl : (B.s.tasks.getD i default).«at» + 1 > Int64.ofNat (B.s.tasks.getD i default).line.length
  · rw [(h.1 hl).2]
    intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · rcases List.mem_append.mp hf with hf | hf
      · exact Or.inl hf
      · exact Or.inr (foreign_toldAt _ _ f hf)
    · exact Or.inr (foreign_stamped _ _ hend f hf)
  · exact entry_from (h.2 hl) hid hend

/-- The attestation machinery's tells and reads start and end no step. -/
theorem attestFrame_from {id : String} {a b : Stepping} (h : AttestFrame a b) : FromOr id a.effects b.effects := by
  obtain ⟨-, -, -, -, -, l, hl, hk⟩ := h
  rw [hl]
  refine FromOr.append fun f hf => ?_
  rcases hk f hf with h | h <;>
    exact foreign_kind (by rw [h]; decide) (by rw [h]; decide) (by rw [h]; decide) (by rw [h]; decide)
      (by rw [h]; decide)

/-! ## The attestation pass -/

/-- One pass of the settle's loop moves the task at the index its task's id names, and no other. -/
theorem settleBody_frame (S : State) (t : Task) (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hb : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length) :
    ∀ y, settleBody S t x = ForInStep.yield y → Frame (taskIndex x.s.tasks t.id).1 x y := by
  intro y hy
  unfold settleBody at hy
  dsimp only [Id.run, pure, bind] at hy
  repeat' split at hy
  all_goals (injection hy with hy; subst hy)
  all_goals first
    | exact Frame.refl _ _
    | exact (rejoin_frame _ _).1
    | exact (wait_frame _ _ hb).1
    | exact (moveOn_frame _ _ _ _ _ hb hN).1

/-- The settle's input contract the rules read: distinct task ids, a plan that attests, a tree that does not linger. -/
def Contract (s : State) : Prop := (s.tasks.map (·.id)).Nodup ∧ s.attests = true ∧ s.lingers = false

section Pass

variable (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
  (hlin : st.s.lingers = false)
include hN ha hlin

omit hN ha hlin in
theorem pass_len : (finishAttested st).s.tasks.length = st.s.tasks.length :=
  length_of_ids (whole_finishAttested st).1.2.2.1

/-- The stepping at index `n` of the loop holds the input's task ids. -/
theorem settleAt_ids {n : Nat} (hn : n ≤ (finishAttested st).s.tasks.length) :
    (settleAt st n).s.tasks.map (·.id) = st.s.tasks.map (·.id) :=
  (settleAt_loopQ st hN ha hlin n hn).1.1.2.2.1

/-- The step of the task at index `n` of the loop. -/
theorem settleAt_step {n : Nat} (hn : n < (finishAttested st).s.tasks.length) :
    SettleStep st n (settleAt st n) (settleAt st (n + 1)) :=
  (settle_loop st hN ha hlin).2.2.2.2.2.1 n hn

theorem settle_end : settleAttestations st = settleAt st (finishAttested st).s.tasks.length :=
  (settle_loop st hN ha hlin).2.2.2.2.1

/-- The attestation pass starts and ends no step of the task at index `k0` of its input where that task neither goes
back nor moves on by the rule: every effect it adds is foreign to that task. -/
theorem attest_from {k0 : Nat} (hk0 : k0 < st.s.tasks.length)
    (hq : ¬ Rejoins st.s (st.s.tasks.getD k0 default) ∧ ¬ SettleAttest.MovesOn st.s (st.s.tasks.getD k0 default)) :
    FromOr (st.s.tasks.getD k0 default).id st.effects (settleAttestations st).effects := by
  have hlen := pass_len st
  suffices H : ∀ n, n ≤ (finishAttested st).s.tasks.length →
      FromOr (st.s.tasks.getD k0 default).id st.effects (settleAt st n).effects by
    rw [settle_end st hN ha hlin]; exact H _ (Nat.le_refl _)
  intro n
  induction n with
  | zero =>
    intro _
    show FromOr _ st.effects (((finishAttested st).s.tasks.take 0).foldl
      (fun x t => settleStep (finishAttested st).s t x) (finishAttested st)).effects
    simp only [List.take_zero, List.foldl_nil]
    exact attestFrame_from (finishAttested_frame st)
  | succ n ih =>
    intro hn
    have hn' : n < (finishAttested st).s.tasks.length := by omega
    have hnst : n < st.s.tasks.length := by omega
    refine (ih (by omega)).trans ?_
    have hS := settleAt_step st hN ha hlin hn'
    have hids := settleAt_ids st hN ha hlin (n := n) (by omega)
    generalize settleAt st n = X at hS hids
    generalize settleAt st (n + 1) = Y at hS
    unfold SettleStep at hS
    dsimp only at hS
    have hne : n ≠ k0 → (st.s.tasks.getD n default).id ≠ (st.s.tasks.getD k0 default).id :=
      fun h => ids_ne hN hnst hk0 h
    by_cases hr : Rejoins st.s (st.s.tasks.getD n default)
    · have hnk : n ≠ k0 := fun h => hq.1 (h ▸ hr)
      cases hok : (stepAt (st.s.tasks.getD n default) (firstAttesting (st.s.tasks.getD n default))).2
      · rw [(hS.1 hr).2 hok]; exact FromOr.refl _ _
      · rw [(hS.1 hr).1 hok]
        unfold rejoinedFrom
        dsimp only
        rw [List.append_assoc]
        refine FromOr.append fun f hf => ?_
        rcases List.mem_append.mp hf with hf | hf
        · exact foreign_emitted_moot _ _ _ _ f hf
        · simp only [List.mem_singleton] at hf
          subst hf
          refine foreign_join ?_ (by dsimp only; decide) (by dsimp only; decide) (by dsimp only; decide)
            (by dsimp only; decide)
          show (X.s.tasks.getD n default).id ≠ _
          rw [getD_id hids n]
          exact hne hnk
    · by_cases hm : SettleAttest.MovesOn st.s (st.s.tasks.getD n default)
      · have hnk : n ≠ k0 := fun h => hq.2 (h ▸ hm)
        have hM := hS.2.1 hm
        unfold MovedStep at hM
        dsimp only at hM
        by_cases hg : ¬ GateRead (st.s.tasks.getD n default) ∨ GateOpensAt X n
        · obtain ⟨hAF, hB, -, hMF⟩ := hM.1 hg
          refine (attestFrame_from hAF).trans (movesFrom_from hMF ?_ ?_)
          · rw [hB]; exact hne hnk
          · rw [(endingOf_fields _ _ _ _ _).1]; exact hne hnk
        · have hg1 : GateRead (st.s.tasks.getD n default) := Decidable.byContradiction fun h => hg (Or.inl h)
          have hg2 : ¬ GateOpensAt X n := fun h => hg (Or.inr h)
          exact attestFrame_from (hM.2 hg1 hg2).1
      · by_cases hs : EndsStale st.s (st.s.tasks.getD n default)
        · rw [hS.2.2.1 hs]
          exact FromOr.of_eq (waitAttestation_state X n).2.1
        · rw [hS.2.2.2 hr hm hs]; exact FromOr.refl _ _

/-- A task the attestation pass neither sends back, moves on nor holds, running, is left as it is. -/
theorem attest_keeps {k : Nat} (hk : k < st.s.tasks.length)
    (hq : ¬ Rejoins st.s (st.s.tasks.getD k default) ∧ ¬ SettleAttest.MovesOn st.s (st.s.tasks.getD k default) ∧
      ¬ EndsStale st.s (st.s.tasks.getD k default))
    (hr : (st.s.tasks.getD k default).state = TaskRunning) :
    (settleAttestations st).s.tasks.getD k default = st.s.tasks.getD k default := by
  have hlen := pass_len st
  have hS0 : (finishAttested st).s.tasks.getD k default = st.s.tasks.getD k default :=
    ((whole_finishAttested st).2 k).of_ne (by rw [hr]; exact running_ne_passed)
  -- before its own step the task is the one the rounds left
  have hpre : (settleAt st k).s.tasks.getD k default = st.s.tasks.getD k default := by
    have hQ := settleAt_loopQ st hN ha hlin k (by omega)
    rw [← hS0]
    exact (hQ.1.2 k (Nat.le_refl k)).of_ne (by rw [hS0, hr]; exact running_ne_passed)
  have hown : (settleAt st (k + 1)).s.tasks.getD k default = st.s.tasks.getD k default := by
    have hS := settleAt_step st hN ha hlin (n := k) (by omega)
    unfold SettleStep at hS
    dsimp only at hS
    rw [hS.2.2.2 hq.1 hq.2.1 hq.2.2, hpre]
  suffices H : ∀ d, k + 1 + d ≤ (finishAttested st).s.tasks.length →
      (settleAt st (k + 1 + d)).s.tasks.getD k default = st.s.tasks.getD k default by
    rw [settle_end st hN ha hlin]
    have h := H ((finishAttested st).s.tasks.length - (k + 1)) (by omega)
    rwa [show k + 1 + ((finishAttested st).s.tasks.length - (k + 1)) = (finishAttested st).s.tasks.length by omega]
      at h
  intro d
  induction d with
  | zero => intro _; exact hown
  | succ d ih =>
    intro hn
    have ih' := ih (by omega)
    show (settleAt st (k + 1 + d + 1)).s.tasks.getD k default = _
    generalize hnn : k + 1 + d = n at ih' hn
    have hn' : n < (finishAttested st).s.tasks.length := by omega
    have hkn : k ≠ n := by omega
    have hids := settleAt_ids st hN ha hlin (n := n) (by omega)
    have hxN : ((settleAt st n).s.tasks.map (·.id)).Nodup := by rw [hids]; exact hN
    have hxl : n < (settleAt st n).s.tasks.length := by rw [length_of_ids hids]; omega
    have hti : taskIndex (settleAt st n).s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← getD_id (hids.trans (whole_finishAttested st).1.2.2.1.symm) n]
      exact taskIndex_nodup hxN hxl
    have hF := settleBody_frame (finishAttested st).s ((finishAttested st).s.tasks.getD n default) (settleAt st n) hxN
      (by rw [hti]; exact hxl) _ (settleBody_yield _ _ _)
    rw [hti] at hF
    rw [settleAt_succ st hn', (hF.2 k hkn).of_ne (by rw [ih', hr]; exact running_ne_passed), ih']

end Pass

/-- A task held by a gained need, or whose join is not ready, neither goes back nor moves on. -/
theorem not_ready_quiet {s : State} {T : Task} (hj : ¬ JoinReady s T) :
    ¬ Rejoins s T ∧ ¬ SettleAttest.MovesOn s T := by
  refine ⟨?_, fun c => hj c.1.2.2.1⟩
  rintro (c | c | c)
  · exact hj c.2.1
  · exact hj c.2.1.2.2.1
  · exact hj c.2.2.2.1

theorem stale_quiet {s : State} {T : Task} (h : EndsStale s T) : ¬ Rejoins s T ∧ ¬ SettleAttest.MovesOn s T :=
  not_ready_quiet (stale_not_ready h)

/-! ## The run end -/

theorem runEnds_prefix (s : State) (before : List Effect) (sp : Option StartPlace) :
    ∀ (l : List OpenRun) (acc : List Effect × List Owed × Core.EffectID),
      ∃ m, (l.foldl (stepRun s before sp) acc).1 = acc.1 ++ m
  | [], acc => ⟨[], by simp⟩
  | r :: l, acc => by
    obtain ⟨m, hm⟩ := runEnds_prefix s before sp l (stepRun s before sp acc r)
    rw [List.foldl_cons, hm]
    unfold stepRun
    split
    · refine ⟨emitted (mootOf s.issue Core.RunEnd) acc.2.2 (acc.2.1.filter (OwedFor r)) ++
        [{ endOf r with id := lastAfter acc.2.2 (acc.2.1.filter (OwedFor r)) + 1 }] ++ m, ?_⟩
      simp only [endRun, List.append_assoc]
    · exact ⟨m, rfl⟩

theorem runEnds_owed_sub (s : State) (before : List Effect) (sp : Option StartPlace) :
    ∀ (l : List OpenRun) (acc : List Effect × List Owed × Core.EffectID),
      ∀ o ∈ (l.foldl (stepRun s before sp) acc).2.1, o ∈ acc.2.1
  | [], _ => fun _ h => h
  | r :: l, acc => fun o ho => by
    rw [List.foldl_cons] at ho
    have h := runEnds_owed_sub s before sp l _ o ho
    unfold stepRun at h
    split at h
    · simp only [endRun] at h
      exact (List.mem_filter.mp h).1
    · exact h

/-- A run that is over and that no move of the step ended has its stopped `end_step` among the run end's effects, and
no task the run end leaves owed is owed for it. -/
theorem runEnds_ends (s : State) (before : List Effect) (sp : Option StartPlace) :
    ∀ (l : List OpenRun) (acc : List Effect × List Owed × Core.EffectID) (r : OpenRun), r ∈ l →
      RunOver s sp r → ¬ MoveEnded s before r →
      (∃ e ∈ (l.foldl (stepRun s before sp) acc).1, e.kind = EffectEndStep ∧ e.step = (endOf r).step) ∧
      ∀ o ∈ (l.foldl (stepRun s before sp) acc).2.1, OwedFor r o = false
  | [], _, _, h, _, _ => absurd h List.not_mem_nil
  | a :: l, acc, r, hr, ho, hm => by
    rw [List.foldl_cons]
    rcases List.mem_cons.mp hr with rfl | hr
    · have hs : stepRun s before sp acc r = endRun s.issue acc r := by
        unfold stepRun
        split
        · rfl
        · rename_i h; exact absurd ⟨ho, hm⟩ h
      rw [hs]
      obtain ⟨m, hm'⟩ := runEnds_prefix s before sp l (endRun s.issue acc r)
      refine ⟨⟨{ endOf r with id := lastAfter acc.2.2 (acc.2.1.filter (OwedFor r)) + 1 }, ?_, rfl, rfl⟩,
        fun o hoo => ?_⟩
      · rw [hm']
        simp [endRun]
      · have h := runEnds_owed_sub s before sp l _ o hoo
        simp only [endRun] at h
        simpa using (List.mem_filter.mp h).2
    · exact runEnds_ends s before sp l _ r hr ho hm

/-- The run end starts no step, and every step it ends ends `stopped`. -/
theorem runEnds_quiet (s : State) (before : List Effect) (sp : Option StartPlace) (id : String) :
    ∀ e ∈ (runEnds s before sp).1, ¬ StartsTask id e ∧ (EndsTask id e → e.step.result = ResultStopped) := by
  intro e he
  rcases runEnds_kinds s before sp e he with ⟨hk, -⟩ | ⟨hk, hr⟩
  · exact ⟨(foreign_kind (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide)
      (by rw [hk]; decide)).1, fun h => absurd h.1 (by rw [hk]; decide)⟩
  · exact ⟨(foreign_end (id := id) (f := { e with step := { e.step with task := "" ++ id ++ "_" } })
      (by simp) (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide)).1 ∘
      fun h => by
        rcases h with ⟨h | h | h, -⟩ | ⟨h, -⟩ <;> rw [hk] at h <;> exact absurd h (by decide),
      fun _ => hr⟩

/-! ## The release of the tasks held at their retro -/

/-- An entry puts at its index a task of the entered task's id, and moves no other task. -/
theorem entry_set {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) : ∃ X : Task, s'.tasks = B.s.tasks.set i X ∧ X.id = T'.id := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.tasks = next.tasks :=
    fun ho => by rw [ho.1]
  have hw : (if HoldPoint T' then { T' with retroHeldTold := [] } else T').id = T'.id := by split <;> rfl
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact ⟨_, hout (h3 hh hc ha), rfl⟩
      · refine SettleAttest.by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => ⟨_, hout ho, hw⟩) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine SettleAttest.by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => ⟨_, hout ho, hw⟩)
          (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact SettleAttest.by_bool j6 j7 (fun ho => ⟨_, hout ho, hw⟩) (fun ho => ⟨_, hout ho, hw⟩)
    · exact ⟨_, hout (h2 hh hc), rfl⟩
  · exact ⟨_, hout (h1 hh), rfl⟩

/-- The release pass leaves a task not held at its retro as it is, keeps the tasks' ids, and starts or ends no step of
that task. -/
theorem release_keeps {B C : Stepping} (hC : HeldReleased B C) (hN : (B.s.tasks.map (·.id)).Nodup) {k : Nat}
    (hk : k < B.s.tasks.length) (hnh : ¬ HeldAtRetro (B.s.tasks.getD k default)) :
    C.s.tasks.getD k default = B.s.tasks.getD k default ∧ C.s.tasks.map (·.id) = B.s.tasks.map (·.id) ∧
      FromOr (B.s.tasks.getD k default).id B.effects C.effects := by
  obtain ⟨-, hstop, hgo⟩ := hC
  by_cases hc : B.s.outOfWorkflow = true ∨ B.s.lingers = true ∨ B.s.treeWaits = true
  · rw [hstop hc]
    exact ⟨rfl, rfl, FromOr.refl _ _⟩
  have ho : B.s.outOfWorkflow = false := by cases h : B.s.outOfWorkflow <;> simp_all
  have hl : B.s.lingers = false := by cases h : B.s.lingers <;> simp_all
  have ht : B.s.treeWaits = false := by cases h : B.s.treeWaits <;> simp_all
  obtain ⟨X, h0, hend, hX⟩ := hgo ho hl ht
  suffices H : ∀ j, j ≤ B.s.tasks.length →
      (X j).s.tasks.getD k default = B.s.tasks.getD k default ∧ (X j).s.tasks.map (·.id) = B.s.tasks.map (·.id) ∧
        FromOr (B.s.tasks.getD k default).id B.effects (X j).effects by
    rw [← hend]; exact H _ (Nat.le_refl _)
  intro j
  induction j with
  | zero => intro _; rw [h0]; exact ⟨rfl, rfl, FromOr.refl _ _⟩
  | succ j ih =>
    intro hj
    obtain ⟨ik, iid, ief⟩ := ih (by omega)
    obtain ⟨r1, r2, r3⟩ := hX j (by omega)
    have hjl : j < (X j).s.tasks.length := by rw [length_of_ids iid]; omega
    have hjN : ((X j).s.tasks.map (·.id)).Nodup := by rw [iid]; exact hN
    by_cases hH : HeldAtRetro ((X j).s.tasks.getD j default)
    · have hjk : j ≠ k := by
        intro e
        subst e
        rw [ik] at hH
        exact hnh hH
      have hidj : ((X j).s.tasks.getD j default).id ≠ (B.s.tasks.getD k default).id := by
        rw [← ik]
        exact ids_ne hjN hjl (by rw [length_of_ids iid]; exact hk) hjk
      cases hhold : (retroHoldOf (X j).s ((X j).s.tasks.getD j default)).2
      · obtain ⟨-, -, hE⟩ := r3 hH hhold
        obtain ⟨Xt, hts, hXid⟩ := entry_set hE
        have hf := entry_from hE hidj (by simp)
        refine ⟨?_, ?_, ief.trans hf⟩
        · rw [hts, SettleAttest.getD_set_other (Ne.symm hjk)]; exact ik
        · rw [hts]; exact (map_id_set (by rw [hXid])).trans iid
      · obtain ⟨-, hs, he⟩ := r2 hH hhold
        refine ⟨?_, ?_, ?_⟩
        · rw [hs]; dsimp only; rw [SettleAttest.getD_set_other (Ne.symm hjk)]; exact ik
        · rw [hs]; dsimp only; exact Eq.trans (map_id_set rfl) iid
        · rw [he]
          refine ief.trans (FromOr.append fun f hf => ?_)
          split at hf
          · simp only [List.mem_singleton] at hf
            subst hf
            unfold retroHeldOf noticeOf
            foreign_lit
          · simp at hf
    · rw [r1 hH]; exact ⟨ik, iid, ief⟩

/-! ## The join of the carried joins -/

/-- The join pass leaves a task that joins no carried join as it is, and starts or ends no step of it. -/
theorem join_keeps (C : Stepping) (hl : C.s.lingers = false) (hN : (C.s.tasks.map (·.id)).Nodup) {k : Nat}
    (hk : k < C.s.tasks.length) (hnj : ¬ JoinsAgain (C.s.tasks.getD k default)) :
    (joinCarried C).s.tasks.getD k default = C.s.tasks.getD k default ∧
      (joinCarried C).s.openRuns = C.s.openRuns ∧ (joinCarried C).s.owed = C.s.owed ∧
      FromOr (C.s.tasks.getD k default).id C.effects (joinCarried C).effects := by
  rw [(joinedAgain_joinCarried C).2 hl]
  refine ⟨?_, rfl, rfl, FromOr.append fun f hf => ?_⟩
  · show (C.s.tasks.map joinedTask).getD k default = _
    rw [getD_map_task _ _ hk]
    unfold joinedTask
    split
    · contradiction
    · rfl
  · refine foreign_numbered _ _ (fun g hg => ?_) f hf
    unfold carriedJoins at hg
    obtain ⟨u, hu, rfl⟩ := List.mem_map.mp hg
    obtain ⟨hum, huj⟩ := List.mem_filter.mp hu
    refine foreign_join ?_ (by dsimp only [carriedJoin]; decide) (by dsimp only [carriedJoin]; decide)
      (by dsimp only [carriedJoin]; decide) (by dsimp only [carriedJoin]; decide)
    show u.id ≠ _
    intro he
    obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.mp hum
    have hgi : C.s.tasks[i] = C.s.tasks.getD i default := by simp [List.getD_eq_getElem?_getD, hi]
    rw [hgi] at he huj
    by_cases hik : i = k
    · subst hik; exact hnj (by simpa using huj)
    · exact ids_ne hN hi hk hik he

/-! ## The passes after the attestation pass, on one running task -/

theorem joinedTask_of {t : Task} (h : ¬ JoinsAgain t) : joinedTask t = t := by
  unfold joinedTask
  split
  · contradiction
  · rfl

/-- The run end, the release and the join after the attestation pass left `A`, on the running task at index `k`: the
task is left as the join pass leaves it; the open runs are those the run end keeps; every effect of `A` and of the run
end stays; every other effect starts or ends no step of the task where the join pass does not join it; and every task
left owed is one the run end left owed or one an effect starts. -/
theorem after_attest (A : Stepping) (hN : (A.s.tasks.map (·.id)).Nodup) (hl : A.s.lingers = false) {k : Nat}
    (hk : k < A.s.tasks.length) (hr : (A.s.tasks.getD k default).state = TaskRunning) :
    (joinCarried (releaseHeldRetro (endOverRuns A none))).s.tasks.getD k default =
      joinedTask (A.s.tasks.getD k default) ∧
    (joinCarried (releaseHeldRetro (endOverRuns A none))).s.openRuns =
      A.s.openRuns.filter (fun r => !decide (RunOver A.s none r)) ∧
    (∀ e ∈ A.effects ++ (runEnds A.s A.effects none).1, e ∈ (joinCarried (releaseHeldRetro (endOverRuns A none))).effects) ∧
    (¬ JoinsAgain (A.s.tasks.getD k default) →
      FromOr (A.s.tasks.getD k default).id (A.effects ++ (runEnds A.s A.effects none).1)
        (joinCarried (releaseHeldRetro (endOverRuns A none))).effects) ∧
    (∀ o ∈ (joinCarried (releaseHeldRetro (endOverRuns A none))).s.owed, o ∈ (runEnds A.s A.effects none).2.1 ∨
      ∃ g ∈ (joinCarried (releaseHeldRetro (endOverRuns A none))).effects, StartsTask o.task g) := by
  have hB := runsEnded_endOverRuns A none
  generalize hBd : endOverRuns A none = B at hB ⊢
  have hBt : B.s.tasks = A.s.tasks := by rw [hB]
  have hBN : (B.s.tasks.map (·.id)).Nodup := by rw [hBt]; exact hN
  have hBl : B.s.lingers = false := by rw [hB]; exact hl
  have hBk : k < B.s.tasks.length := by rw [hBt]; exact hk
  have hnh : ¬ HeldAtRetro (B.s.tasks.getD k default) := by
    rw [hBt]; intro h; have h2 := h.2.1; rw [hr] at h2; exact absurd h2 (by decide)
  have hC := heldReleased_releaseHeldRetro B hBN
  obtain ⟨hCk, hCid, hCf⟩ := release_keeps hC hBN hBk hnh
  have hAO := AddsOwes.releaseHeldRetro (AddsOwes.refl B)
  have hJO := AddsOwes.joinCarried hAO
  generalize hCd : releaseHeldRetro B = C at hC hCk hCid hCf hAO hJO ⊢
  have hCl : C.s.lingers = false := by rw [hC.1.2.2.2.1, hBl]
  have hCN : (C.s.tasks.map (·.id)).Nodup := by rw [hCid]; exact hBN
  have hCkl : k < C.s.tasks.length := by rw [length_of_ids hCid]; exact hBk
  have hJ := (joinedAgain_joinCarried C).2 hCl
  have hBe : B.effects = A.effects ++ (runEnds A.s A.effects none).1 := by rw [hB]
  obtain ⟨lC, hlC, -, -⟩ := hAO
  refine ⟨?_, ?_, fun e he => ?_, fun hnj => ?_, fun o ho => ?_⟩
  · show (joinCarried C).s.tasks.getD k default = _
    rw [hJ]
    show (C.s.tasks.map joinedTask).getD k default = _
    rw [getD_map_task _ _ hCkl, hCk, hBt]
  · show (joinCarried C).s.openRuns = _
    rw [hJ]
    show C.s.openRuns = _
    rw [hC.1.2.1, hB]
  · show e ∈ (joinCarried C).effects
    rw [hJ]
    show e ∈ C.effects ++ _
    rw [hlC, hBe]
    exact List.mem_append_left _ (List.mem_append_left _ he)
  · have hjk := join_keeps C hCl hCN hCkl (by rw [hCk, hBt]; exact hnj)
    rw [hCk, hBt] at hjk
    rw [hBt] at hCf
    rw [← hBe]
    exact hCf.trans hjk.2.2.2
  · obtain ⟨l, hl', -, hoD⟩ := hJO
    rcases hoD o ho with h | ⟨g, hg, hk1, -, -, -, ht, -⟩
    · left
      have : B.s.owed = (runEnds A.s A.effects none).2.1 := by rw [hB]
      rw [← this]; exact h
    · right
      refine ⟨g, ?_, Or.inl ⟨hk1.elim Or.inl (fun h => Or.inr (Or.inl h)), ht⟩⟩
      show g ∈ (joinCarried C).effects
      rw [hl']; exact List.mem_append_right _ hg

/-! ## The statements, over a settle function -/

/-- The task the stale end holds: running, waiting for attestation at a place of its line, implementing nothing, a
gained need's work not in. -/
def WaitsForNeed (s : State) (t : Task) : Prop :=
  implements t = false ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ (stepAt t t.«at»).2 = true ∧
    gainedNotIn s.tasks t = true

instance (s : State) (t : Task) : Decidable (WaitsForNeed s t) := by unfold WaitsForNeed; infer_instance

/-- Clause 2, the stale end, over a settle function `f`: a running task that implements nothing and gained a need
whose work is not in waits for attestation, else unchanged (no round, no new attempt); each of its open runs outside
a retro leaves `OpenRuns`; each of those of the issue's generation ends `stopped`, and no task is left owed for it;
the settle starts nothing of the task, and every step of it the settle ends ends `stopped` (no report). -/
def StaleRunEnds (f : State → Core.Time → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (k : Nat), Contract s → k < s.tasks.length → EndsStale s (s.tasks.getD k default) →
    (f s t).1.tasks.getD k default = { s.tasks.getD k default with wait := WaitAttestation } ∧
    (∀ r ∈ s.openRuns, r.task = (s.tasks.getD k default).id → r.retroOpen = false → r ∉ (f s t).1.openRuns) ∧
    (∀ r ∈ s.openRuns, r.task = (s.tasks.getD k default).id → r.retroOpen = false → r.generation = s.generation →
      (∃ e ∈ (f s t).2, e.kind = EffectEndStep ∧ e.step.task = (s.tasks.getD k default).id ∧
        e.step.place = r.place ∧ e.step.result = ResultStopped) ∧
      ∀ o ∈ (f s t).1.owed, OwedFor r o = false) ∧
    (∀ e ∈ (f s t).2, ¬ StartsTask (s.tasks.getD k default).id e) ∧
    (∀ e ∈ (f s t).2, EndsTask (s.tasks.getD k default).id e → e.step.result = ResultStopped)

/-- The wait, over a settle function `f`: while a gained need's work is not in, the task is left as it is and nothing
of it starts, so no second start of its step runs at the join it has. -/
def HeldUntilIn (f : State → Core.Time → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (k : Nat), Contract s → k < s.tasks.length →
    WaitsForNeed s (s.tasks.getD k default) →
    (f s t).1.tasks.getD k default = s.tasks.getD k default ∧
    ∀ e ∈ (f s t).2, ¬ StartsTask (s.tasks.getD k default).id e

/-- Clause 3, the rejoin, over a settle function `f`: once the gained work is in, the held task goes back to its first
attesting place, running, waiting for its join at the next attempt (its JoinUnqueued as the join pass leaves it), and
that join is asked: its step runs again at the new joined head. -/
def GainedRejoins (f : State → Core.Time → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (k : Nat), Contract s → k < s.tasks.length →
    RejoinsGained s (s.tasks.getD k default) →
    (stepAt (s.tasks.getD k default) (firstAttesting (s.tasks.getD k default))).2 = true →
    (f s t).1.tasks.getD k default = joinedTask (Rejoined (s.tasks.getD k default)) ∧
    AsksJoin (s.tasks.getD k default) (f s t).2

/-- The returned input, over a settle function `f`: a running task that implements nothing, at a place of its line
with no wait, whose join is not ready and that gained no need (an input it joined went back), keeps today's
behaviour: it is left as it is and its open run at its place stays open. -/
def ReturnedUnchanged (f : State → Core.Time → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (k : Nat), Contract s → k < s.tasks.length →
    implements (s.tasks.getD k default) = false → (s.tasks.getD k default).state = TaskRunning →
    (s.tasks.getD k default).wait = "" → (stepAt (s.tasks.getD k default) (s.tasks.getD k default).«at»).2 = true →
    ¬ JoinReady s (s.tasks.getD k default) → gainedNeeds s.tasks (s.tasks.getD k default) = [] →
    (f s t).1.tasks.getD k default = s.tasks.getD k default ∧
    ∀ r ∈ s.openRuns, r.task = (s.tasks.getD k default).id → r.place = (s.tasks.getD k default).«at» →
      r.generation = s.generation → r ∈ (f s t).1.openRuns

/-! ## The copy meets them -/

theorem settle_eq (s : State) (t : Core.Time) :
    settle s t = ((joinCarried (releaseHeldRetro (endOverRuns (settleAttestations { s, effects := [], «at» := t })
      none))).s, (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations { s, effects := [], «at» := t })
      none))).effects) := rfl

/-- What the attestation pass keeps of its input: the task ids, the open runs, the generation and the linger. -/
theorem pass_keeps (s : State) (t : Core.Time) (hc : Contract s) :
    let A := settleAttestations { s, effects := [], «at» := t }
    A.s.tasks.map (·.id) = s.tasks.map (·.id) ∧ A.s.openRuns = s.openRuns ∧ A.s.generation = s.generation ∧
      A.s.lingers = false := by
  intro A
  obtain ⟨hN, ha, hl⟩ := hc
  have hK := SettleKeeps.Kept.settleAttestations (SettleKeeps.Kept.refl ({ s, effects := [], «at» := t } : Stepping))
  exact ⟨(settle_loop _ hN ha hl).1.1.2.2.1, hK.2.1, hK.2.2.1, hK.2.2.2.1.trans hl⟩

/-- The task of id `id` in a state of distinct ids is the one at its index. -/
theorem taskWithId_at {s : State} (hN : (s.tasks.map (·.id)).Nodup) {k : Nat} (hk : k < s.tasks.length) :
    taskWithId s (s.tasks.getD k default).id = some (s.tasks.getD k default) := by
  rw [taskWithId_eq, taskIndex_nodup hN hk]
  rfl

/-- With every effect of `A` foreign to `id` and the run end's effects quiet, every effect the settle leaves starts
nothing of `id`, and every step of `id` it ends ends `stopped`. -/
theorem settle_quiet {id : String} {A : List Effect} {R D : List Effect} (hA : ∀ e ∈ A, Foreign id e)
    (hR : ∀ e ∈ R, ¬ StartsTask id e ∧ (EndsTask id e → e.step.result = ResultStopped)) (hD : FromOr id (A ++ R) D) :
    (∀ e ∈ D, ¬ StartsTask id e) ∧ (∀ e ∈ D, EndsTask id e → e.step.result = ResultStopped) := by
  refine ⟨fun e he => ?_, fun e he hn => ?_⟩
  · rcases hD e he with h | h
    · rcases List.mem_append.mp h with h | h
      · exact (hA e h).1
      · exact (hR e h).1
    · exact h.1
  · rcases hD e he with h | h
    · rcases List.mem_append.mp h with h | h
      · exact absurd hn (hA e h).2
      · exact (hR e h).2 hn
    · exact absurd hn h.2

theorem foreign_of_from_nil {id : String} {A : List Effect} (h : FromOr id [] A) : ∀ e ∈ A, Foreign id e :=
  fun e he => (h e he).resolve_left List.not_mem_nil

/-- Clause 2 holds of the copy's settle. -/
theorem stale_run_ends : StaleRunEnds settle := by
  intro s t k hc hk hE
  obtain ⟨hN, ha, hl⟩ := hc
  obtain ⟨hAid, hAo, hAg, hAl⟩ := pass_keeps s t ⟨hN, ha, hl⟩
  obtain ⟨m, -, hR⟩ := settle_rule { s, effects := [], «at» := t } hN ha hl
  have hR8 := (hR k hk).2.2.2.2.2.2.2
  have hAf := attest_from { s, effects := [], «at» := t } hN ha hl hk (stale_quiet hE)
  rw [settle_eq]
  dsimp only at hR8 hAf ⊢
  generalize hTd : s.tasks.getD k default = T at hE hR8 hAf ⊢
  have hAk := hR8 hE
  have hAF := foreign_of_from_nil hAf
  generalize hAd : settleAttestations { s, effects := [], «at» := t } = A at hAid hAo hAg hAl hAk hAF ⊢
  have hAN : (A.s.tasks.map (·.id)).Nodup := by rw [hAid]; exact hN
  have hAkl : k < A.s.tasks.length := by rw [length_of_ids hAid]; exact hk
  have hr : (A.s.tasks.getD k default).state = TaskRunning := by rw [hAk]; exact hE.2.1
  have hnj : ¬ JoinsAgain (A.s.tasks.getD k default) := by
    rw [hAk]; intro h; exact absurd h.2.1 (by dsimp only; decide)
  obtain ⟨hDk, hDo, hDin, hDf, hDow⟩ := after_attest A hAN hAl hAkl hr
  have hTid : (A.s.tasks.getD k default).id = T.id := by rw [hAk]
  have hDf' := hDf hnj
  rw [hTid] at hDf'
  obtain ⟨hstart, hend⟩ := settle_quiet hAF (runEnds_quiet A.s A.effects none T.id) hDf'
  -- every open run of T outside a retro is over: T waits for attestation
  have hover : ∀ r ∈ s.openRuns, r.task = T.id → r.retroOpen = false → RunOver A.s none r := by
    intro r _ hrt hro
    refine Or.inr ⟨hro, Or.inr ?_⟩
    unfold LeftItsStep
    rw [hrt, ← hTid, taskWithId_at hAN hAkl, hAk]
    exact Or.inl fun h => absurd h.2.1 (by dsimp only; decide)
  refine ⟨?_, fun r hr' hrt hro => ?_, fun r hr' hrt hro hrg => ?_, hstart, hend⟩
  · rw [hDk, hAk]
    exact joinedTask_of (by rw [← hAk]; exact hnj)
  · rw [hDo]
    intro hm
    have := (List.mem_filter.mp hm).2
    simp only [Bool.not_eq_true', decide_eq_false_iff_not] at this
    exact this (hover r hr' hrt hro)
  · have hnm : ¬ MoveEnded A.s A.effects r := by
      rintro ⟨-, e, he, hk', ht, -⟩
      exact (hAF e he).2 ⟨hk', ht.trans hrt⟩
    have hrA : r ∈ A.s.openRuns := by rw [hAo]; exact hr'
    obtain ⟨⟨e, he, hek, hes⟩, hown⟩ := runEnds_ends A.s A.effects none A.s.openRuns
      ([], A.s.owed, A.s.lastEffect) r hrA (hover r hr' hrt hro) hnm
    refine ⟨⟨e, hDin e (List.mem_append_right _ he), hek, ?_, ?_, ?_⟩, fun o ho => ?_⟩
    · rw [hes]; exact hrt
    · rw [hes]; rfl
    · rw [hes]; rfl
    · rcases hDow o ho with h | ⟨g, hg, hgs⟩
      · exact hown o h
      · cases hof : OwedFor r o
        · rfl
        · exfalso
          have hot : o.task = T.id := by
            unfold OwedFor at hof
            simp only [Bool.and_eq_true, beq_iff_eq] at hof
            rw [hof.1.1.2, hrt]
          rw [hot] at hgs
          exact hstart g hg hgs

/-- The wait holds of the copy's settle. -/
theorem held_until_in : HeldUntilIn settle := by
  intro s t k hc hk hW
  obtain ⟨hN, ha, hl⟩ := hc
  obtain ⟨hAid, -, -, hAl⟩ := pass_keeps s t ⟨hN, ha, hl⟩
  have hj : ¬ JoinReady s (s.tasks.getD k default) := fun h => by
    unfold JoinReady at h; rw [gainedNotIn_not_ready hW.2.2.2.2] at h; exact Bool.false_ne_true h
  have hq := not_ready_quiet hj
  have hs : ¬ EndsStale s (s.tasks.getD k default) := fun h => by
    have h1 := hW.2.2.1; rw [h.2.2.1] at h1; exact absurd h1 (by decide)
  have hAk := attest_keeps { s, effects := [], «at» := t } hN ha hl hk ⟨hq.1, hq.2, hs⟩ hW.2.1
  have hAf := attest_from { s, effects := [], «at» := t } hN ha hl hk hq
  rw [settle_eq]
  dsimp only at hAk hAf ⊢
  generalize hTd : s.tasks.getD k default = T at hW hAk hAf ⊢
  have hAF := foreign_of_from_nil hAf
  generalize hAd : settleAttestations { s, effects := [], «at» := t } = A at hAid hAl hAk hAF ⊢
  have hAN : (A.s.tasks.map (·.id)).Nodup := by rw [hAid]; exact hN
  have hAkl : k < A.s.tasks.length := by rw [length_of_ids hAid]; exact hk
  have hr : (A.s.tasks.getD k default).state = TaskRunning := by rw [hAk]; exact hW.2.1
  have hnj : ¬ JoinsAgain (A.s.tasks.getD k default) := by
    rw [hAk]; intro h; have h1 := h.2.1; rw [hW.2.2.1] at h1; exact absurd h1 (by decide)
  obtain ⟨hDk, -, -, hDf, -⟩ := after_attest A hAN hAl hAkl hr
  have hDf' := hDf hnj
  rw [hAk] at hDf'
  obtain ⟨hstart, -⟩ := settle_quiet hAF (runEnds_quiet A.s A.effects none T.id) hDf'
  refine ⟨?_, hstart⟩
  rw [hDk, hAk]
  exact joinedTask_of (by rw [← hAk]; exact hnj)

/-- The rejoin holds of the copy's settle. -/
theorem gained_rejoins : GainedRejoins settle := by
  intro s t k hc hk hG hok
  obtain ⟨hN, ha, hl⟩ := hc
  obtain ⟨hAid, -, -, hAl⟩ := pass_keeps s t ⟨hN, ha, hl⟩
  obtain ⟨m, hm, hR⟩ := settle_rule { s, effects := [], «at» := t } hN ha hl
  have hrule := (hR k hk).2.1 (Or.inr (Or.inr hG)) hok
  rw [settle_eq]
  dsimp only at hrule hm ⊢
  generalize hAd : settleAttestations { s, effects := [], «at» := t } = A at hAid hAl hrule hm ⊢
  have hAN : (A.s.tasks.map (·.id)).Nodup := by rw [hAid]; exact hN
  have hAkl : k < A.s.tasks.length := by rw [length_of_ids hAid]; exact hk
  have hr : (A.s.tasks.getD k default).state = TaskRunning := by rw [hrule.1]; rfl
  obtain ⟨hDk, -, hDin, -, -⟩ := after_attest A hAN hAl hAkl hr
  refine ⟨by rw [hDk, hrule.1], ?_⟩
  obtain ⟨f, hf, hfj⟩ := hrule.2
  refine ⟨f, hDin f (List.mem_append_left _ ?_), hfj⟩
  rw [hm]; exact List.mem_append_right _ hf

/-- The returned input keeps today's behaviour in the copy's settle. -/
theorem returned_unchanged : ReturnedUnchanged settle := by
  intro s t k hc hk hi hr hw ho hj hg
  obtain ⟨hN, ha, hl⟩ := hc
  obtain ⟨hAid, hAo, hAg, hAl⟩ := pass_keeps s t ⟨hN, ha, hl⟩
  have hq := not_ready_quiet hj
  have hs : ¬ EndsStale s (s.tasks.getD k default) := fun h => by
    have h1 := h.2.2.2.2
    unfold gainedNotIn at h1
    rw [hg] at h1
    simp at h1
  have hAk := attest_keeps { s, effects := [], «at» := t } hN ha hl hk ⟨hq.1, hq.2, hs⟩ hr
  rw [settle_eq]
  dsimp only at hAk ⊢
  generalize hTd : s.tasks.getD k default = T at hi hr hw ho hj hg hAk ⊢
  generalize hAd : settleAttestations { s, effects := [], «at» := t } = A at hAid hAo hAg hAl hAk ⊢
  have hAN : (A.s.tasks.map (·.id)).Nodup := by rw [hAid]; exact hN
  have hAkl : k < A.s.tasks.length := by rw [length_of_ids hAid]; exact hk
  have hnj : ¬ JoinsAgain (A.s.tasks.getD k default) := by
    rw [hAk]; intro h; have h1 := h.2.1; rw [hw] at h1; exact absurd h1 (by decide)
  obtain ⟨hDk, hDo, -, -, -⟩ := after_attest A hAN hAl hAkl (by rw [hAk]; exact hr)
  refine ⟨?_, fun r hr' hrt hrp hrg => ?_⟩
  · rw [hDk, hAk]
    exact joinedTask_of (by rw [← hAk]; exact hnj)
  · rw [hDo]
    refine List.mem_filter.mpr ⟨by rw [hAo]; exact hr', ?_⟩
    simp only [Bool.not_eq_true', decide_eq_false_iff_not]
    rintro (hres | ⟨-, hgen | hleft⟩)
    · exact hres
    · exact hgen (by rw [hAg]; exact hrg)
    · unfold LeftItsStep at hleft
      have hTid : (A.s.tasks.getD k default).id = T.id := by rw [hAk]
      rw [hrt, ← hTid, taskWithId_at hAN hAkl, hAk] at hleft
      rcases hleft with hl' | ⟨hl', -⟩
      · exact hl' ⟨Or.inl hr, hw, hrp.symm, by rw [hrp]; exact ho⟩
      · rw [hAl] at hl'; exact absurd hl' (by decide)

/-! ## Table cases -/

/-- The implementing step of `a` and of the fix task `x`. -/
def implStep : LineStep := { (default : LineStep) with
  phase := Implementing, role := Implementer, claim := "i", implements := true }

/-- The one step of the integration task `f`: it attests and implements nothing. -/
def integrateStep : LineStep := { (default : LineStep) with
  phase := StepPhase, role := "integrator", claim := "g", attests := true }

/-- `a`, done at head `a1`. -/
def taskA : Task := { (default : Task) with
  id := "a", line := [implStep], «at» := 1, state := TaskDone,
  passedHead := "a1", joinedHead := "a1", joinedInputs := [{ key := "head:a", head := "a1" }] }

/-- `f` at its attesting step, joined with `a` at `a1` (head `f0`, attempt 1), with the given wait and needs. -/
def taskF (wait : String) (needs : List String) : Task := { (default : Task) with
  id := "f", line := [integrateStep], «at» := 1, state := TaskRunning, needs, joinedHead := "f0",
  joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1, wait }

/-- The fix task `x` a later version gave `f`, in the given state at the given passed head. -/
def taskX (state : TaskState) (head : String) : Task := { (default : Task) with
  id := "x", line := [implStep], «at» := 1, state, passedHead := head }

/-- `f`'s open run, entry 4, of Generation 3. -/
def fRun : OpenRun := { (default : OpenRun) with
  generation := 3, task := "f", place := 1, role := "integrator", claim := "g", entry := 4 }

/-- The task owed for `f`'s run. -/
def fOwed : Owed := { effect := 9, claim := "g", task := "f", place := 1, role := "integrator", entry := 4 }

/-- An attesting issue of Generation 3 with `a`, `f` and `x`. -/
def tableState (f x : Task) (runs : List OpenRun) (owed : List Owed) : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, lastEffect := 10,
  tasks := [taskA, f, x], openRuns := runs, owed }

/-- `f` runs its step, its run open and owed; a later version added the fix task `x` to its needs, and `x` runs. -/
def staleState : State := tableState (taskF "" ["a", "x"]) (taskX TaskRunning "") [fRun] [fOwed]

/-- `f` waits for attestation after the stale end, no row of its step; `x` is done at `x1`. -/
def inState : State := tableState (taskF WaitAttestation ["a", "x"]) (taskX TaskDone "x1") [] []

/-- `f` runs its step, its run open; another attester returned `a`, which `f` joined, and `a` runs again. -/
def returnedState : State := { tableState (taskF "" ["a"]) (taskX TaskRunning "") [fRun] [fOwed] with
  tasks := [{ taskA with state := TaskRunning }, taskF "" ["a"], taskX TaskRunning ""] }

/-- Case 1, the version adds the fix task `x` to running `f`, `x`'s work not in: `f` waits for attestation, its
Pass, JoinAttempt and place unchanged; its run leaves `OpenRuns` and ends `stopped`; its owed task is withdrawn; nothing
of `f` starts. -/
theorem table_stale :
    EndsStale staleState (staleState.tasks.getD 1 default) ∧
    let out := settle staleState 100
    out.1.tasks.getD 1 default = { taskF "" ["a", "x"] with wait := WaitAttestation } ∧ out.1.openRuns = [] ∧
      out.1.owed = [] ∧
      out.2.any (fun e => e.kind == EffectEndStep && e.step.task == "f" && e.step.result == ResultStopped) = true ∧
      out.2.any (fun e => (e.kind == EffectOweTask || e.kind == EffectOweEntry || e.kind == EffectAwaitAgent) &&
        e.owe.task == "f" || e.kind == EffectJoin && e.join.task == "f") = false := by
  decide +kernel

/-- Case 2, `x` done at `x1`: the held `f` goes back to its first attesting place, waits for its join at attempt 2,
its Pass raised, and its join is asked at attempt 2. -/
theorem table_in :
    RejoinsGained inState (inState.tasks.getD 1 default) ∧
    let out := settle inState 100
    out.1.tasks.getD 1 default = Rejoined (taskF WaitAttestation ["a", "x"]) ∧
      (out.1.tasks.getD 1 default).wait = WaitJoin ∧ (out.1.tasks.getD 1 default).joinAttempt = 2 ∧
      out.2.any (fun e => e.kind == EffectJoin && e.join.task == "f" && e.join.attempt == 2) = true := by
  decide +kernel

/-- Case 3, the returned input: `f` gained no need and its join is not ready; it is left as it is and its run stays
open, as before the rule. -/
theorem table_returned :
    gainedNeeds returnedState.tasks (returnedState.tasks.getD 1 default) = [] ∧
    (joinInputs returnedState.tasks (returnedState.tasks.getD 1 default)).2 = false ∧
    let out := settle returnedState 100
    out.1.tasks.getD 1 default = taskF "" ["a"] ∧ out.1.openRuns = [fRun] := by
  decide +kernel

/-- Case 4, `x` passed at `x1` but not yet done: its work is in, so the held `f` goes back as in case 2. -/
theorem table_passed :
    let out := settle (tableState (taskF WaitAttestation ["a", "x"]) (taskX TaskPassed "x1") [] []) 100
    (out.1.tasks.getD 1 default).wait = WaitJoin ∧ (out.1.tasks.getD 1 default).joinAttempt = 2 := by
  decide +kernel

/-- Case 5, while `x` runs, a held `f` stays as it is and nothing of it starts. -/
theorem table_held :
    let s := tableState (taskF WaitAttestation ["a", "x"]) (taskX TaskRunning "") [] []
    WaitsForNeed s (s.tasks.getD 1 default) ∧
    (settle s 100).1.tasks.getD 1 default = taskF WaitAttestation ["a", "x"] ∧
    (settle s 100).2.any (fun e => (e.kind == EffectOweTask || e.kind == EffectOweEntry ||
      e.kind == EffectAwaitAgent) && e.owe.task == "f" || e.kind == EffectJoin && e.join.task == "f") = false := by
  decide +kernel

/-- info: 'Workflow.RunningNeeds.stale_run_ends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_run_ends
/-- info: 'Workflow.RunningNeeds.held_until_in' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_until_in
/-- info: 'Workflow.RunningNeeds.gained_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gained_rejoins
/-- info: 'Workflow.RunningNeeds.returned_unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returned_unchanged
/-- info: 'Workflow.RunningNeeds.table_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms table_stale
/-- info: 'Workflow.RunningNeeds.table_in' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms table_in
/-- info: 'Workflow.RunningNeeds.table_returned' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms table_returned
/-- info: 'Workflow.RunningNeeds.table_passed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms table_passed
/-- info: 'Workflow.RunningNeeds.table_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms table_held

end RunningNeeds

end Workflow
