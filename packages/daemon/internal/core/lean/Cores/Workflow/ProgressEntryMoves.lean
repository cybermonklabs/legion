import Cores.Workflow.ProgressEntryAttest

/-!
# What the moves keep of the invariant within a fact

INFRA-6532. The `Step.lean` functions that move a task (`enter`, `moveOn`, `returnInput`, `returnInputs`,
`returnAttested`, `returnWork`), each with what it keeps of `InvAt` (`ProgressEntry.Keeps`) and `Grows`.

- `enter`: under `NoHolds` no hold is taken (`holdsStart_free`); the task, re-read with the view it was written with,
  accepts at an acceptance (an idle task at an acceptance carries it), waits for its busy agent (`waitAgent`), or enters
  ready (`enterReady`). Its exemption leaves the list. Its holds (`holdRetro`, `awaitChildren`,
  `rememberHeldRetroAgent`) only add effects and write tasks, so `enter` grows on every branch.
- `moveOn`: where the merge's gate holds the task, it waits for its attestation and carries it
  (`passAttested_held_keeps`, through `waitAttestation_keepsQ`); else at its line's end it is passed or done, waiting
  for nothing (carried), or it is put at its next place, a step since that place is not past its line's end
  (`stepAt_next`), and entered (`enter_keeps`). Its exemptions leave the list.
- `returnInput`: the input is put running at the place, a step of its line, waiting for nothing, and entered moved
  back; marking its owed start failed (`oweFailedFrom`) keeps the effects' ids, and marking its held start failed
  (`setAgentWaitFailure`) keeps every held start, since `invalidAgentWait` reads no `start.failed`. Where no task has
  the id, `taskIndex` answers index 0 and the task there is returned; the exemptions of the absent id stand for no task
  (`Keeps.drop`).
- `returnInputs`: each input it returns has an implementation step at its last implementing place
  (`Rows.lastImplementation_spec` under the contract's bound on a line), so `returnInput_keeps` applies.
- `returnAttested`: where it returns failed inputs, the task waits for its attestation (carried: the plan attests and
  the task implements nothing) and its exemptions leave the list; the tells keep every field the invariant reads.
- `returnWork`: where `returnAttested` returns, as there; else the task is put running at its return place (a step:
  the named place, the first implementation step before it, or its own place) and entered moved back.
-/

namespace Workflow.ProgressEntry

open Workflow Progress

set_option linter.unusedSimpArgs false

/-! ## `enter` -/

theorem grows_holdRetro (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice) :
    Grows st (holdRetro st ti t hold n) := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure]
  split
  · exact ((grows_putTask _ _ _).trans (grows_tellEnded _ _)).trans (grows_emit _ _)
  · exact (grows_putTask _ _ _).trans (grows_tellEnded _ _)

theorem grows_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (r : String) (n : Notice) :
    Grows st (awaitChildren st ti t mb c r n) := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure]
  split
  all_goals exact ((grows_of_eq rfl rfl).trans (grows_emit _ _)).trans (grows_emit _ _)

theorem grows_rememberHeldRetroAgent (st : Stepping) (task : String) :
    Grows st (rememberHeldRetroAgent st task) := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first
    | exact Grows.refl _
    | exact grows_rememberRunningAgent _ _ _ _

theorem grows_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (r : String) (n : Notice) :
    Grows st (holdsStart st t mb c r n).2 := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first
    | exact Grows.refl _
    | exact grows_putTask _ _ _
    | exact grows_holdRetro _ _ _ _ _
    | exact grows_awaitChildren _ _ _ _ _ _ _

/-- A member's wait (`waitMember`) only adds effects: its withdrawal, its `await_agent` and its open. -/
theorem grows_waitMember (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) : Grows st (waitMember st t place step start since) := by
  unfold waitMember
  simp only [Id.run_bind, Id.run_pure]
  refine Grows.trans ?_ (grows_emit _ _)
  refine Grows.trans ?_ (grows_of_eq rfl rfl)
  exact (grows_mootAgentWaits st _ Core.EntrySuperseded).trans (grows_emit _ _)

/-- A member's entry, as `enterMembers` calls it, only adds effects. -/
theorem grows_enterMember (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) : Grows st (enterMember st t p mb c reason told false default) := by
  rw [Rows.EnterExact.enterMember_cases]
  split
  · simp only [Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    let w := mootAgentMember st t.id p Core.EntrySuperseded
    let b := mootOwed w (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
    have hw : Grows st w := grows_mootAgentWaits st _ _
    have hb : Grows st b := hw.trans (grows_mootOwed w _ _)
    exact (((hb.trans (grows_putRun b _)).trans (grows_tellEnded _ _)).trans (grows_emit _ _))
  · split
    · unfold Rows.EnterExact.memberBusyBlock
      let R := Rows.EnterExact.rowsIf st (memberView t p) (stepAt t p).1
      obtain ⟨rows, hR⟩ := Rows.EnterExact.rowsIf_eq st (memberView t p) (stepAt t p).1
      have hrows : Grows st R := by
        change Grows st (Rows.EnterExact.rowsIf st (memberView t p) (stepAt t p).1)
        rw [hR]
        exact grows_of_eq rfl rfl
      let X := mootOwed R (fun o => o.task == t.id && o.place == p)
        Core.EntrySuperseded
      have hX : Grows st X := hrows.trans (grows_mootOwed _ _ _)
      exact ((hX.trans (grows_waitMember X t p _ _ X.«at»)).trans (grows_tellEnded _ told))
    · exact grows_enterReady _ _ _ _ _ _ _ _

theorem grows_enterMembers (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), Grows st (enterMembers st t mb c reason ps told)
  | [], st, _ => Grows.refl st
  | p :: ps, st, told => by
    simp only [enterMembers]
    exact (grows_enterMember st t p mb c reason told).trans (grows_enterMembers t mb c reason ps _ default)

private theorem grows_endUnnamedGroupRun (named : Nat) (st : Stepping) (r : OpenRun) :
    Grows st (endUnnamedGroupRun named st r) := by
  unfold endUnnamedGroupRun
  split
  · exact Grows.refl _
  · unfold endRunStopped
    by_cases hr : 0 < r.entry
    · simp only [hr, ↓reduceIte]
      exact (grows_mootOwed st _ _).trans (grows_emit _ _)
    · simp only [hr, ↓reduceIte]
      exact grows_emit _ _

private theorem grows_endGroupEntryRuns (st : Stepping) (t : Task) (last : Int64) :
    Grows st (endGroupEntryRuns st t last) := by
  have walk : ∀ (runs : List OpenRun) (x : Stepping),
      Grows x (runs.foldl (endUnnamedGroupRun st.effects.length) x) := by
    intro runs
    induction runs with
    | nil => exact Grows.refl
    | cons r rs ih =>
      intro x
      rw [List.foldl_cons]
      exact (grows_endUnnamedGroupRun _ _ _).trans (ih _)
  unfold endGroupEntryRuns
  dsimp only
  exact (walk _ st).trans (grows_of_eq rfl rfl)

/-- Closing the old runs keeps their already emitted ends; the new entry adds its own effects. -/
theorem grows_enterGroup (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Grows st (enterGroup st t mb c reason n) := by
  unfold enterGroup
  exact ((((grows_endGroupEntryRuns st t _).trans (grows_putTask _ _ _)).trans
    (grows_mootAgentTask _ _ _)).trans (grows_enterMembers _ mb c reason _ _ _))

theorem grows_enterRest (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Grows st (enterRest st t mb c reason n) := by
  cases hg : (grouped t && isStepPlace t t.«at»)
  · cases ha : ((stepAt t t.«at»).1.phase == Accepting)
    · cases hb : agentBusy st.s t (stepAt t t.«at»).1 (claimOf st.s t t.«at»)
      · rw [enterRest_ready st t mb c reason n ha hb hg]
        exact grows_enterReady _ _ _ _ _ _ _ _
      · rw [enterRest_busy st t mb c reason n ha hb hg]
        refine Grows.trans ?_ (grows_tellEnded _ _)
        refine Grows.trans ?_ (grows_waitAgent _ _ _ _ _)
        have h := grows_mootOwed st (fun o : Owed => o.task == t.id && o.place == t.«at» &&
          o.role == (stepAt t t.«at»).1.role) Core.EntrySuperseded
        rw [mootOwed_eq] at h
        exact h.trans (grows_of_eq rfl rfl)
    · rw [enterRest_accepting st t mb c reason n ha hg]
      exact (grows_putRun _ _).trans (grows_tellEnded _ _)
  · rw [enterRest_group st t mb c reason n hg]
    exact grows_enterGroup _ _ _ _ _ _

/-- `enter` only adds effects, on every branch, holds included. -/
theorem grows_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Grows st (enter st t mb c reason n) := by
  rw [enter_eq]
  dsimp only
  have h1 := (grows_forgetRunningAgent st t.id).trans (grows_holdsStart (forgetRunningAgent st t.id) t mb c reason n)
  split
  · exact h1.trans (grows_rememberHeldRetroAgent _ _)
  · exact h1.trans (grows_enterRest _ _ _ _ _ _)

/-- The busy read is false at a merge (`agentBusyUnder`, `Step.lean:186-187`): the core waits for no merge's agent. -/
theorem agentBusyUnder_merging {s : State} {t : Task} {step : LineStep} {claim : String} {identity : AgentIdentity}
    (h : agentBusyUnder s t step claim identity = true) : step.phase ≠ Merging := by
  intro hm
  unfold agentBusyUnder at h
  simp [hm] at h

/-- The group entry branch needs a join in the task's line. -/
theorem enterRest_group_has_join {t : Task} (hg : (grouped t && isStepPlace t t.«at») = true) :
    ∃ lineStep ∈ t.line, lineStep.together = true :=
  grouped_has_join (Bool.and_eq_true_iff.mp hg).1

/-- info: 'Workflow.ProgressEntry.enterRest_group_has_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterRest_group_has_join

/-- `enterRest` keeps the invariant: the task, idle at its step and exempt, accepts at an acceptance (carried by
the acceptance), waits for its busy agent, or enters ready; its exemption leaves the list. -/
private theorem enterRest_keeps_with {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hP : (t.id, t.«at») ∈ P)
    (hocc : InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task ≠ t.id)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hgroup : (grouped t && isStepPlace t t.«at») = true → Keeps Q (enterGroup st t mb c reason n)) :
    Keeps Q (enterRest st t mb c reason n) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_enterRest st t mb c reason n))
  have h : Keeps P st := Or.inr hI
  have htm : t ∈ st.s.tasks := ht ▸ getD_mem hi
  cases hg : (grouped t && isStepPlace t t.«at»)
  · cases ha : ((stepAt t t.«at»).1.phase == Accepting)
    · cases hb : agentBusy st.s t (stepAt t t.«at»).1 (claimOf st.s t t.«at»)
      · rw [enterRest_ready st t mb c reason n ha hb hg]
        exact enterReady_keeps h hi ht hrun hw hstep rfl hP (fun _ => hocc) hPQ _ mb c reason n
      · rw [enterRest_busy st t mb c reason n ha hb hg]
        dsimp only
        have hE := keeps_entered h (fun _ => htm) hw hP (stepAt t t.«at»).1 st.s.agentWaiters
          ⟨by intro _ hw; exact hw, fun _ hw _ => hw⟩
          (if (enteredRow st.s t (stepAt t t.«at»).1).2 = true then
            putRow st.s.rows (enteredRow st.s t (stepAt t t.«at»).1).1 else st.s.rows)
          st.effects st.s.lastEffect (grows_of_eq rfl rfl)
        exact tellEnded_keeps (waitAgent_keeps hE hi ht hrun hstep rfl rfl (by rw [hw]; decide) (fun _ => hocc hI)
          hPQ st.«at» (agentBusyUnder_merging hb)) n
    · rw [enterRest_accepting st t mb c reason n ha hg]
      refine tellEnded_keeps ?_ n
      have hR := putRun_keeps h { (default : Run) with
          task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role, claim := claimOf st.s t t.«at» }
        (fun r _ _ _ he hp => by rw [he] at hp; exact absurd hp (by dsimp only; decide))
      have hacc : phaseAt t = Accepting := beq_iff_eq.mp ha
      refine hR.discharge htm (fun _ => carried_idle hrun hw hstep (fun hm => ?_) (Or.inr (Or.inr (Or.inl hacc))))
        hPQ
      exact absurd (hacc.symm.trans hm) (by decide)
  · rw [enterRest_group st t mb c reason n hg]
    exact hgroup hg

theorem enterRest_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hP : (t.id, t.«at») ∈ P)
    (hocc : InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task ≠ t.id)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Keeps Q (enterRest st t mb c reason n) := by
  refine enterRest_keeps_with h hi ht hrun hw hstep hP hocc hPQ mb c reason n ?_
  intro hg
  -- PROOF EXCEPTION (INFRA-3570 joins): t-progress-groups. A group entry can leave its first member waiting for
  -- its agent while another member starts (`HeldChain.GH.reached`). `Carried` only reads the first member's place,
  -- and widening it alone still leaves a cycle with no `NextMove` (`HeldChain.GH.cycle`).
  sorry

/-- The entry proof's separate obligation for a line with joined steps. -/
def GroupEntryKeeps : Prop :=
  ∀ {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hP : (t.id, t.«at») ∈ P)
    (hocc : InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task ≠ t.id)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (mb : Bool) (c : Handoff) (reason : String) (n : Notice),
    (grouped t && isStepPlace t t.«at») = true → Keeps Q (enterGroup st t mb c reason n)

theorem groupEntry_keeps : GroupEntryKeeps := by
  intro P Q st h i hi t ht hrun hw hstep hP hocc hPQ mb c reason n hg
  rw [← enterRest_group st t mb c reason n hg]
  exact enterRest_keeps h hi ht hrun hw hstep hP hocc hPQ mb c reason n

/-- Either the line has no joins, or the caller supplies the group entry proof. -/
def EntryLine (line : List LineStep) : Prop :=
  (∀ lineStep ∈ line, lineStep.together = false) ∨ GroupEntryKeeps

/-- `enter` keeps the invariant: under `NoHolds` no hold is taken, the task is re-read with its view, and
`enterRest` enters it; its exemption leaves the list. -/
theorem enter_keeps_with {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hP : (t.id, t.«at») ∈ P)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hline : EntryLine t.line) : Keeps Q (enter st t mb c reason n) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_enter st t mb c reason n))
  have hc := (invAt_iff.mp hI).1
  have hN := hc.contract.nodup
  have hti : taskIndex st.s.tasks t.id = (i, true) := by rw [← ht]; exact C5Frames.taskIndex_nodup hN hi
  obtain ⟨-, hbn, hrs, hoc, -, -⟩ := hc.noHolds
  have hF : Keeps P (forgetRunningAgent st t.id) := forgetRunningAgent_keeps (Or.inr hI) t.id
  have hFt : (forgetRunningAgent st t.id).s.tasks = st.s.tasks := SettleFrame.forgetRunningAgent_tasks _ _
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq st t.id
  have hgone := forgetRunningAgent_gone st t.id hc.contract.parts.2.1
  have hH := fr_holdsStart (forgetRunningAgent st t.id) t mb c reason n (by rw [hra]; exact hbn) (by rw [hra]; exact hrs)
    (by rw [hra]; exact hoc) (by rw [hFt, hti]; dsimp only; rw [ht])
  rw [enter_eq]
  dsimp only
  rw [hH.1]
  simp only [Bool.false_eq_true, ↓reduceIte]
  have hKH : Keeps P (holdsStart (forgetRunningAgent st t.id) t mb c reason n).2 := hF.fr hH.2
  have hSH := hH.2.1
  generalize (holdsStart (forgetRunningAgent st t.id) t mb c reason n).2 = H at hKH hSH ⊢
  have hvH : H.s.tasks.map view = st.s.tasks.map view := by rw [hSH.tasks, hFt]
  have htiH : taskIndex H.s.tasks t.id = (i, true) := by
    rw [C5Frames.taskIndex_ids (ids_of_view hvH) t.id]; exact hti
  rw [htiH]
  dsimp only
  have hv : view (H.s.tasks.getD i default) = view t := by rw [view_getD hvH i, ht]
  obtain ⟨hid, hl, -, hat, hst, hwt, -⟩ := view_eq hv
  have hiH : i < H.s.tasks.length := by rw [length_of_view hvH]; exact hi
  have hrH : H.s.runningAgents = (forgetRunningAgent st t.id).s.runningAgents := hSH.running
  have hok : (stepAt (H.s.tasks.getD i default) (H.s.tasks.getD i default).«at»).2 = true := by
    rw [Rows.stepAt_congr hl, hat]; exact hstep
  have hpend : ((H.s.tasks.getD i default).id, (H.s.tasks.getD i default).«at») ∈ P := by rw [hid, hat]; exact hP
  have hw' : (H.s.tasks.getD i default).wait = "" := hwt.trans hw
  have hr' : (H.s.tasks.getD i default).state = TaskRunning := hst.trans hrun
  have hoc' : InvAt P H.s → ∀ o ∈ H.s.runningAgents, o.task ≠ (H.s.tasks.getD i default).id := by
    intro _ o ho
    rw [hid]
    exact hgone o (hrH ▸ ho)
  have hPQ' : ∀ x ∈ P, x.1 ≠ (H.s.tasks.getD i default).id → x ∈ Q := by rw [hid]; exact hPQ
  refine enterRest_keeps_with hKH hiH rfl hr' hw' hok hpend hoc' hPQ' mb c reason n ?_
  intro hg
  rcases hline with hsolo | hgroup
  · obtain ⟨lineStep, hm, hj⟩ := enterRest_group_has_join hg
    rw [hl] at hm
    rw [hsolo lineStep hm] at hj
    cases hj
  · exact hgroup hKH hiH rfl hr' hw' hok hpend hoc' hPQ' mb c reason n hg

theorem enter_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hP : (t.id, t.«at») ∈ P)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Keeps Q (enter st t mb c reason n) :=
  enter_keeps_with h hi ht hrun hw hstep hP hPQ mb c reason n (Or.inr groupEntry_keeps)

/-! ## Int64 facts of a place -/

theorem toInt_add_one {x : Int64} (h1 : 0 ≤ x.toInt) (h2 : x.toInt < 2 ^ 62) : (x + 1).toInt = x.toInt + 1 := by
  rw [Int64.toInt_add, Int64.toInt_one]
  simp only [Int.bmod]
  split <;> omega

/-- A task at a step stands on a line of at least one step. -/
theorem len_pos_of_stepAt {t : Task} {p : Int64} (h : (stepAt t p).2 = true) : 0 < t.line.length := by
  unfold stepAt at h
  split at h
  · exact absurd h (by decide)
  · rename_i hc
    rcases Nat.eq_zero_or_pos t.line.length with h0 | h0
    · exfalso
      apply hc
      rw [h0]
      simp only [Bool.or_eq_true, decide_eq_true_eq, gt_iff_lt]
      by_cases hp : p < 1
      · exact Or.inl hp
      · right
        rw [Int64.lt_iff_toInt_lt] at hp ⊢
        have : (Int64.ofNat 0).toInt = 0 := by decide
        rw [this]
        simp only [Int64.toInt_one] at hp
        omega
    · exact h0

/-- The place after a task's step, not past its line's end, is a step of its line. -/
theorem stepAt_next {t : Task} (hs : (stepAt t t.«at»).2 = true) (hN : t.line.length < 2 ^ 62)
    (hn : ¬ (Int64.ofNat t.line.length < t.«at» + 1)) : (stepAt t (t.«at» + 1)).2 = true := by
  unfold stepAt at hs ⊢
  split at hs
  · exact absurd hs (by decide)
  · rename_i hc
    split
    · rename_i hc'
      exfalso
      simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, gt_iff_lt] at hc hc'
      have hlen : (Int64.ofNat t.line.length).toInt = t.line.length := Int64.toInt_ofNat_of_lt (by omega)
      obtain ⟨h1, h2⟩ := hc
      rw [Int64.lt_iff_toInt_lt, Int64.toInt_one] at h1
      rw [Int64.lt_iff_toInt_lt, hlen] at h2
      have he := toInt_add_one (x := t.«at») (by omega) (by omega)
      rw [Int64.lt_iff_toInt_lt, hlen, he] at hn
      rcases hc' with hc' | hc'
      · rw [Int64.lt_iff_toInt_lt, he, Int64.toInt_one] at hc'; omega
      · rw [Int64.lt_iff_toInt_lt, he, hlen] at hc'; omega
    · rfl

/-! ## What a finished task carries -/

theorem doneState_cases (s : State) (t : Task) :
    doneState s t = TaskPassed ∧ s.attests = true ∨ doneState s t = TaskDone := by
  unfold doneState
  split
  · rename_i h
    simp only [Bool.and_eq_true] at h
    exact Or.inl ⟨rfl, h.1⟩
  · exact Or.inr rfl

/-- A passed task that waits for nothing, at its line's end, on a plan that attests, carries all `Carried` asks. -/
theorem carried_passedTask (s : State) (u : Task) (hs : u.state = TaskPassed) (hw : u.wait = "")
    (hatt : s.attests = true) (hend : Int64.ofNat u.line.length < u.«at» + 1) (hlen : 0 < u.line.length) :
    Carried s u := by
  refine ⟨Or.inr (Or.inl hs), Or.inl hw, fun h => ?_, fun _ => hatt, fun _ => ⟨hend, hlen⟩, fun h => ?_,
    fun h => ?_, fun h => ?_, fun h => ?_⟩
  · exact absurd (hs.symm.trans h) (by decide)
  · rcases h with h | ⟨h, -⟩
    · exact absurd (hw.symm.trans h) (by decide)
    · exact absurd (hs.symm.trans h) (by decide)
  · exact absurd (hs.symm.trans h.1) (by decide)
  · exact absurd (hs.symm.trans h.1) (by decide)
  · exact absurd (hs.symm.trans h) (by decide)

/-! ## `waitAttestation`, its task's exemption discharged -/

/-- `waitAttestation` keeps the invariant with the task's exemptions discharged: the task waits for its attestation,
running at its step on a plan that attests, merging if it implements, so it carries what it must. -/
theorem waitAttestation_keepsQ {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hatt : st.s.attests = true)
    (hmer : implements (st.s.tasks.getD ti default) = true → merges (st.s.tasks.getD ti default) = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) :
    Keeps Q (waitAttestation st ti) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_waitAttestation st ti))
  have hc := (invAt_iff.mp hI).1
  unfold waitAttestation
  dsimp only
  split
  · generalize hT : st.s.tasks.getD ti default = T at hrun hstep hmer hPQ ⊢
    have hTm : T ∈ st.s.tasks := hT ▸ getD_mem hi
    have h1 : Keeps ((T.id, T.«at») :: P)
        (mootOwed st (fun o => o.task == T.id && o.place == T.«at» && o.role == (stepAt T T.«at»).1.role)
          Core.EntrySuperseded) := by
      refine mootOwed_keeps (Keeps.mono (Or.inr hI) fun x hx => List.mem_cons_of_mem _ hx) _ _ ?_
      intro o _ hm t ht hid _ _
      left
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      rw [C5Frames.eq_of_ids_nodup hc.contract.nodup ht hTm (hid.trans hm.1.1)]
      exact List.mem_cons_self
    have h2 := forgetRunningAgent_keeps h1 T.id
    have hmt : (forgetRunningAgent (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded) T.id).s.tasks = st.s.tasks := by
      rw [SettleFrame.forgetRunningAgent_tasks, SettleFrame.mootOwed_tasks]
    have hat : (forgetRunningAgent (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded) T.id).s.attests = st.s.attests := by
      obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded) T.id
      rw [hra, mootOwed_eq]
    have hk : (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded).s.runningAgentsKnown = true := by
      rw [mootOwed_eq]; exact hc.contract.parts.2.1
    refine putTask_keeps h2 (by rw [hmt]; exact hi) _ (by rw [hmt, hT]) (by rw [hmt, hT]) (by rw [hmt, hT]) ?_ ?_ ?_
      ?_ ?_
    · intro _
      refine ⟨?_, ?_, ?_, (hc.noHolds.2.2.2.2.1 T hTm).2.2.2⟩ <;> (dsimp only; rw [hrun]; decide)
    · intro hs
      dsimp only at hs
      rw [hrun] at hs
      exact absurd hs (by decide)
    · intro _ o ho hid
      exact absurd hid (forgetRunningAgent_gone _ T.id hk o ho)
    · intro x hx hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd rfl hne
      · exact hPQ x hx hne
    · right
      intro _
      exact carried_waitAttestation _ _ hrun rfl (by rw [Rows.stepAt_congr rfl]; exact hstep)
        (by dsimp only; rw [hat]; exact hatt) hmer
  · rename_i hwa
    have hw : (st.s.tasks.getD ti default).wait = WaitAttestation := by simpa using hwa
    exact Keeps.discharge (Or.inr hI) (getD_mem hi)
      (fun _ => carried_waitAttestation _ _ hrun hw hstep hatt hmer) hPQ

/-! ## `passAttested` where its gate holds -/

/-- Where the merge's gate holds the task, `passAttested` leaves it waiting for its attestation, carried: its
exemptions leave the list. -/
theorem passAttested_held_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) :
    (passAttested st ti).1 = true → Keeps Q (passAttested st ti).2 := by
  have hv := passRecorded_view st ti
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  generalize SettleFrame.passRecorded st ti = R at hv ⊢
  obtain ⟨t, ch⟩ := R
  dsimp only at hv ⊢
  have hS : Fr st { st with s.tasks := putTask st.s.tasks ti t } := fr_task st ti t hv
  have hSt : ({ st with s.tasks := putTask st.s.tasks ti t } : Stepping).s.tasks.getD ti default = t :=
    getD_putTask_self hi t
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti
  have hKR := attestKR_mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti
  rw [SettleFrame.passGate_eq]
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti = M at hW hKR ⊢
  have hWt : SettleFrame.DoneOrSame t (M.2.s.tasks.getD ti default) := by
    have := hW.2 ti
    rw [hSt] at this
    exact this
  have hiM : ti < M.2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hi
  generalize hT0 : st.s.tasks.getD ti default = T at hT hv hPQ
  obtain ⟨hid, hline, -, hat, hst, -⟩ := view_eq hv
  split
  · rename_i hg
    simp only [Bool.and_eq_true, decide_eq_true_eq] at hg
    obtain ⟨⟨⟨hatt, hmer⟩, -⟩, hlt⟩ := hg
    have hrun : T.state = TaskRunning ∧ (stepAt T T.«at»).2 = true := by
      rcases hT with hT | ⟨-, hlt2, -⟩
      · exact hT
      · exfalso
        rw [hat, hline] at hlt
        exact i64_not_between hlt hlt2
    have hMt : M.2.s.tasks.getD ti default = t :=
      hWt.of_ne (by rw [hst, hrun.1]; exact SettleFrame.running_ne_passed)
    split
    · intro _
      exact waitAttestation_keepsQ (hKR.2.1 P (h.fr hS)) hiM (by rw [hMt, hst]; exact hrun.1)
        (by rw [hMt, Rows.stepAt_congr hline, hat]; exact hrun.2) (by rw [hKR.2.2]; exact hatt)
        (fun _ => by rw [hMt]; exact hmer) (by rw [hMt, hid]; exact hPQ)
    · split
      · intro hb; exact Bool.noConfusion hb
      · intro hb; exact Bool.noConfusion hb
  · split
    · intro hb; exact Bool.noConfusion hb
    · intro hb; exact Bool.noConfusion hb

/-! ## `moveOn` -/

theorem grows_tasks (E : Stepping) (ts : List Task) : Grows E { E with s.tasks := ts } := grows_of_eq rfl rfl

/-! ## A task's leaving of its place -/

/-- A task's leaving of its place (`Leaves`; LEGION's decision of 2026-12-19 04:37:14Z, #10082 design row 3: each start
still owed to it there is mooted, no longer wanted) keeps the invariant with that task at that place exempt: it
withdraws only starts owed to it there, and the move that follows writes the task. -/
theorem leaves_keeps {P : List (String × Int64)} {B : Stepping} (h : Keeps P B) (id : String) (place : Int64) :
    Keeps ((id, place) :: P) (Leaves B id place) := by
  rw [← mootOwed_leaves]
  refine mootOwed_keeps (h.mono fun x hx => List.mem_cons_of_mem _ hx) _ _ ?_
  intro o _ hm t _ hid hat _
  left
  simp only [Bool.and_eq_true, beq_iff_eq] at hm
  rw [hid, hat, hm.1, hm.2]
  exact List.mem_cons_self

theorem grows_leaves (B : Stepping) (id : String) (place : Int64) : Grows B (Leaves B id place) := by
  rw [← mootOwed_leaves]
  exact grows_mootOwed _ _ _

/-- A return of `T` to `d` leaves `T`'s place where `d` is another place (`LeavesFor`): as `leaves_keeps`. -/
theorem leavesFor_keeps {P : List (String × Int64)} {B : Stepping} (h : Keeps P B) (T : Task) (d : Int64) :
    Keeps ((T.id, T.«at») :: P) (LeavesFor B T d) := by
  unfold LeavesFor
  split
  · exact h.mono fun x hx => List.mem_cons_of_mem _ hx
  · exact leaves_keeps h T.id T.«at»

theorem grows_leavesFor (B : Stepping) (T : Task) (d : Int64) : Grows B (LeavesFor B T d) := by
  unfold LeavesFor
  split
  · exact Grows.refl _
  · exact grows_leaves _ _ _

theorem leftFrom_keeps {P : List (String × Int64)} {B : Stepping} (h : Keeps P B) (T : Task) (d : Int64) :
    Keeps ((T.id, T.«at») :: P) (leftFrom B T d) := by
  rw [leftFrom_leavesFor]
  exact leavesFor_keeps h T d

theorem grows_leftFrom (B : Stepping) (T : Task) (d : Int64) : Grows B (leftFrom B T d) := by
  rw [leftFrom_leavesFor]
  exact grows_leavesFor B T d

/-- `moveOn` only adds effects. -/
theorem grows_moveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) :
    Grows st (moveOn st ti carried ended worked) := by
  cases hg : st.group
  case some g =>
    rw [moveOn_group st ti carried ended worked hg]
    exact grows_of_eq rfl rfl
  have hp := grows_passAttested st ti
  cases hheld : (passAttested st ti).1
  · rw [moveOn_through hheld hg]
    dsimp only
    generalize (passAttested st ti).2 = B at hp
    have hL := hp.trans (grows_leaves B (B.s.tasks.getD ti default).id (B.s.tasks.getD ti default).«at»)
    split
    · exact (((hL.trans (grows_forgetRunningAgent _ _)).trans (grows_tasks _ _)).trans
        (grows_tellEnded _ _)).trans (grows_emit _ _)
    · exact ((hL.trans (grows_tasks _ _)).trans (grows_enter _ _ _ _ _ _)).trans (grows_emit _ _)
  · rw [moveOn_held hheld hg]
    split
    · exact hp
    · exact hp.trans (grows_emit _ _)

/-- `moveOn` keeps the invariant: where the gate holds the task it waits for its attestation (carried); else at its
line's end it is passed or done, waiting for nothing (carried), or it enters its next step (`enter_keeps`). Its
exemptions leave the list. -/
theorem moveOn_keeps_with {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) (hline : EntryLine (st.s.tasks.getD ti default).line) :
    Keeps (if st.group.isSome then P else Q) (moveOn st ti carried ended worked) := by
  cases hg : st.group
  case some g =>
    rw [moveOn_group st ti carried ended worked hg]
    simpa only [hg, Option.isSome_some, ↓reduceIte] using
      (h.frame (by constructor <;> rfl) (grows_of_eq rfl rfl) :
        Keeps P { st with group := some { g with reported := true } })
  simp only [hg, Option.isSome_none, Bool.false_eq_true, ↓reduceIte]
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_moveOn st ti carried ended worked))
  have h : Keeps P st := Or.inr hI
  have hc := (invAt_iff.mp hI).1
  have hTm : st.s.tasks.getD ti default ∈ st.s.tasks := getD_mem hi
  have hN62 : (st.s.tasks.getD ti default).line.length < 2 ^ 62 := hc.contract.parts.1.1.2.2 _ hTm
  cases hheld : (passAttested st ti).1
  · have hpa := (passAttested_keeps h hi hT).1
    obtain ⟨hlen, hfs⟩ := passAttested_task st ti hi hT
    obtain ⟨hw', hid', hl', -, hat', hst', -, -⟩ := hfs hheld
    rw [moveOn_through hheld hg]
    dsimp only
    generalize (passAttested st ti).2 = B at hpa hlen hw' hid' hl' hat' hst' ⊢
    generalize hT0 : st.s.tasks.getD ti default = T at hT hPQ hTm hN62 hpa hid' hl' hat' hst' hline
    have hiB : ti < B.s.tasks.length := by rw [hlen]; exact hi
    generalize hT' : B.s.tasks.getD ti default = T' at hw' hid' hl' hat' hst' ⊢
    have hT'm : T' ∈ B.s.tasks := hT' ▸ getD_mem hiB
    have hlen0 : 0 < T'.line.length := by
      rw [hl']
      rcases hT with hT | hT
      · exact len_pos_of_stepAt hT.2
      · exact hT.2.2
    -- the task leaves its place first: each start owed to it there is mooted (LEGION 2026-12-19 04:37:14Z)
    have hL : Keeps ((T.id, T.«at») :: P) (Leaves B T'.id T'.«at») :=
      (leaves_keeps hpa T'.id T'.«at»).mono fun x hx => by
        rcases List.mem_cons.mp hx with rfl | hx
        · rw [hid', hat']; exact List.mem_cons_self
        · exact hx
    generalize hLdef : Leaves B T'.id T'.«at» = L at hL ⊢
    have hLt : L.s.tasks = B.s.tasks := by rw [← hLdef]; rfl
    have hLa : L.s.attests = B.s.attests := by rw [← hLdef]; rfl
    have hiL : ti < L.s.tasks.length := by rw [hLt]; exact hiB
    have hTL : L.s.tasks.getD ti default = T' := by rw [hLt]; exact hT'
    have hT'mL : T' ∈ L.s.tasks := by rw [hLt]; exact hT'm
    rw [← hLt]
    split
    · rename_i hend
      refine emit_keeps (tellEnded_keeps ?_ ended) _
      rcases hL with hbB | hIB
      · exact Or.inl (hbB.grows ((grows_forgetRunningAgent L T'.id).trans (grows_of_eq rfl rfl)))
      have hcB := (invAt_iff.mp hIB).1
      have hFt : (forgetRunningAgent L T'.id).s.tasks = L.s.tasks := SettleFrame.forgetRunningAgent_tasks _ _
      have e : L.s.tasks.set ti { T' with state := doneState B.s T' } =
          putTask (forgetRunningAgent L T'.id).s.tasks ti { T' with state := doneState B.s T' } := by
        rw [hFt]; rfl
      rw [e]
      have hgetF : (forgetRunningAgent L T'.id).s.tasks.getD ti default = T' := by rw [hFt, hTL]
      have hgone := forgetRunningAgent_gone L T'.id hcB.contract.parts.2.1
      have hatF : (forgetRunningAgent L T'.id).s.attests = B.s.attests := by
        obtain ⟨ra, hra⟩ := forgetRunningAgent_eq L T'.id
        rw [hra]
        exact hLa
      refine putTask_keeps (forgetRunningAgent_keeps (Or.inr hIB) T'.id) (by rw [hFt]; exact hiL) _
        (by rw [hgetF]) (by rw [hgetF]) (by rw [hgetF]) ?_ ?_ ?_ ?_ ?_
      · intro _
        refine ⟨?_, ?_, ?_, (hcB.noHolds.2.2.2.2.1 T' hT'mL).2.2.2⟩ <;> dsimp only <;>
          rcases doneState_cases B.s T' with ⟨hd, -⟩ | hd <;> rw [hd] <;> decide
      · exact fun _ => ⟨hend, hlen0⟩
      · intro _ o ho hid
        exact absurd hid (hgone o ho)
      · intro x hx hne
        rcases List.mem_cons.mp hx with rfl | hx
        · exact absurd hid'.symm hne
        · exact hPQ x hx (by rw [← hid']; exact hne)
      · right
        intro _
        rcases doneState_cases B.s T' with ⟨hd, hatt⟩ | hd
        · exact carried_passedTask _ _ hd hw' (by dsimp only; rw [hatF]; exact hatt) hend hlen0
        · exact carried_doneTask _ _ hd hw'
    · rename_i hnend
      have hrunT : T.state = TaskRunning ∧ (stepAt T T.«at»).2 = true := by
        rcases hT with hT | ⟨-, hlt, -⟩
        · exact hT
        · exfalso
          apply hnend
          show Int64.ofNat T'.line.length < T'.«at» + 1
          rw [hat', hl']
          exact hlt
      refine emit_keeps ?_ _
      have hnext : (stepAt { T' with «at» := T'.«at» + 1 } (T'.«at» + 1)).2 = true := by
        rw [Rows.stepAt_congr (show ({ T' with «at» := T'.«at» + 1 } : Task).line = T.line from hl'), hat']
        refine stepAt_next hrunT.2 hN62 ?_
        intro hlt
        apply hnend
        show Int64.ofNat T'.line.length < T'.«at» + 1
        rw [hat', hl']
        exact hlt
      have hK1 : Keeps ((({ T' with «at» := T'.«at» + 1 } : Task).id, ({ T' with «at» := T'.«at» + 1 } : Task).«at») ::
          (T.id, T.«at») :: P) { L with s.tasks := putTask L.s.tasks ti { T' with «at» := T'.«at» + 1 } } := by
        refine putTask_keeps hL hiL _ (by rw [hTL]) (by rw [hTL]) (by rw [hTL]) ?_ ?_ ?_ ?_
          (Or.inl ⟨List.mem_cons_self, by dsimp only; rw [hw']; decide⟩)
        · intro hIB
          refine ⟨?_, ?_, ?_, ((invAt_iff.mp hIB).1.noHolds.2.2.2.2.1 T' hT'mL).2.2.2⟩ <;>
            (dsimp only; rw [hst', hrunT.1]; decide)
        · exact always_of_ne (by dsimp only; rw [hst', hrunT.1]; decide)
        · intro _ _ _ _
          exact ⟨⟨by dsimp only; rw [hst', hrunT.1], hw'⟩, hnext⟩
        · intro x hx _
          exact List.mem_cons_of_mem _ hx
      refine enter_keeps_with hK1 (by simpa [putTask] using hiL) (getD_putTask_self hiL _)
        (by dsimp only; rw [hst', hrunT.1]) hw' hnext List.mem_cons_self ?_ false carried "" ended ?_
      · intro x hx hne
        rcases List.mem_cons.mp hx with rfl | hx
        · exact absurd rfl hne
        rcases List.mem_cons.mp hx with rfl | hx
        · exact absurd hid'.symm hne
        · exact hPQ x hx (by rw [← hid']; exact hne)
      · show EntryLine T'.line
        rw [hl']
        exact hline
  · rw [moveOn_held hheld hg]
    have hk := passAttested_held_keeps h hi hT hPQ hheld
    split
    · exact hk
    · exact emit_keeps hk _

theorem moveOn_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) : Keeps (if st.group.isSome then P else Q) (moveOn st ti carried ended worked) :=
  moveOn_keeps_with h hi hT hPQ carried ended worked (Or.inr groupEntry_keeps)

/-! ## Exemptions of an id no task has -/

/-- Exemptions of ids no task of the state has may leave the list. -/
theorem Keeps.drop {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st)
    (hd : ∀ x ∈ P, x ∈ Q ∨ ∀ u ∈ st.s.tasks, u.id ≠ x.1) : Keeps Q st :=
  h.step (Grows.refl _) fun hI => by
    have hc := (invAt_iff.mp hI).1
    refine Or.inr ⟨hc.contract, hc.noHolds, ledger_mk (Ledger.always hc.ledger)
      (fun u hu _ => Ledger.waits hc.ledger u hu) fun u hu hq =>
      Ledger.carried hc.ledger u hu fun hp => ?_, hc.occupants⟩
    rcases hd _ hp with h | h
    · exact hq h
    · exact h u hu rfl

/-! ## `oweFailedFrom` and `setAgentWaitFailure` -/

theorem oweFailedFrom_ids (effects : List Effect) (from_ : Nat) (id : String) {place : Int64} (why : FailedInput) :
    (oweFailedFrom effects from_ id place why).map (·.id) = effects.map (·.id) := by
  unfold oweFailedFrom
  simp only [Id.run_bind, Id.run_pure]
  split
  · rfl
  · rename_i k _
    change List.map (fun x => x.id) (effects.set k _) = _
    rw [List.map_set]
    conv => rhs; rw [← SettleFrame.set_getD_self effects k, List.map_set]

/-- Marking an owed start failed keeps every field the invariant reads and the effects' ids. -/
theorem fr_oweFailed (st : Stepping) (from_ : Nat) (id : String) {place : Int64} (why : FailedInput) :
    Fr st { st with effects := oweFailedFrom st.effects from_ id place why } :=
  ⟨Same.refl _, ⟨[], by rw [oweFailedFrom_ids]; simp, Or.inl rfl⟩⟩

/-- A loop that may leave early, read at its place in the list (`C5Starts.forIn_pos_early`). -/
theorem forIn_early {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (Q : β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ Q b')) :
    Q (forIn l init f).run ∨ P l.length (forIn l init f).run := by
  suffices key : ∀ (rest pre : List α) (b : β), pre ++ rest = l → P pre.length b →
      Q (forIn rest b f).run ∨ P l.length (forIn rest b f).run from key l [] init rfl h0
  intro rest
  induction rest with
  | nil =>
    intro pre b hl hb
    simp only [List.append_nil] at hl
    subst hl
    exact Or.inr hb
  | cons y rest ih =>
    intro pre b hl hb
    have hn : pre.length < l.length := by rw [← hl]; simp
    have hy : l.getD pre.length default = y := by rw [← hl]; simp
    rcases hs pre.length hn b hb with ⟨b', hf, hb'⟩ | ⟨b', hf, hq⟩
    · rw [hy] at hf
      rw [List.forIn_cons, hf]
      exact ih (pre ++ [y]) b' (by rw [← hl]; simp) (by simpa using hb')
    · rw [hy] at hf
      rw [List.forIn_cons, hf]
      exact Or.inl hq

/-- `setAgentWaitFailure` writes, in place, the first held start of the episode it names
(`C5Starts.setAgentWaitFailure_spec`). -/
theorem failure_spec (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) :
    setAgentWaitFailure st episode failed = st ∨
      ∃ j w, st.s.agentWaiters[j]? = some w ∧ w.episode = episode ∧
        setAgentWaitFailure st episode failed =
          { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } } := by
  unfold setAgentWaitFailure
  simp only [Id.run_bind]
  generalize hr : (forIn st.s.agentWaiters ((none : Option Stepping), 0) _ : Id (Option Stepping × Nat)) = r
  have key : (∀ q, r.1 = some q → ∃ j w, st.s.agentWaiters[j]? = some w ∧ w.episode = episode ∧
      q = { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } }) ∨
      (r.1 = none ∧ r.2 = st.s.agentWaiters.length) := by
    rw [← hr]
    refine forIn_early st.s.agentWaiters ((none : Option Stepping), 0) _
      (fun (n : Nat) (b : Option Stepping × Nat) => b.1 = none ∧ b.2 = n)
      (fun (b : Option Stepping × Nat) => ∀ q, b.1 = some q → ∃ j w, st.s.agentWaiters[j]? = some w ∧
        w.episode = episode ∧
        q = { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } })
      ⟨rfl, rfl⟩ ?_
    intro n hn b ⟨hb1, hb2⟩
    have hg : st.s.agentWaiters.getD n default = st.s.agentWaiters[n] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, Option.getD_some]
    by_cases he : ((st.s.agentWaiters.getD n default).episode == episode) = true
    · refine Or.inr ⟨_, ite_eq_left he, fun q hq => ?_⟩
      obtain rfl := Option.some.inj hq
      refine ⟨n, st.s.agentWaiters.getD n default, by rw [hg, List.getElem?_eq_getElem hn],
        beq_iff_eq.mp he, ?_⟩
      rw [hb2]
    · exact Or.inl ⟨_, ite_eq_right he, rfl, by rw [hb2]⟩
  rcases key with hq | hp
  · split
    · rename_i q hq'
      obtain ⟨j, w, h1, h2, h3⟩ := hq q hq'
      exact Or.inr ⟨j, w, h1, h2, h3⟩
    · exact Or.inl rfl
  · split
    · rename_i q hq'
      have hc : (none : Option Stepping) = some q := hp.1.symm.trans hq'
      cases hc
    · exact Or.inl rfl

theorem invalidAgentWait_failed (s : State) (w : AgentWaiter) (f : FailedInput) :
    invalidAgentWait s { w with start.failed := f } = invalidAgentWait s w := by
  unfold invalidAgentWait
  rfl

/-- `setAgentWaitFailure` keeps the invariant: it writes only a held start's failed input, which no part of the
invariant reads (`invalidAgentWait` reads no `start.failed`). -/
theorem setAgentWaitFailure_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st)
    (ep : Core.EffectID) (f : FailedInput) : Keeps P (setAgentWaitFailure st ep f) := by
  rcases failure_spec st ep f with he | ⟨j, w, hj, -, he⟩
  · rw [he]; exact h
  rw [he]
  refine h.step (grows_of_eq rfl rfl) fun hI => Or.inr ?_
  have hc := (invAt_iff.mp hI).1
  obtain ⟨hjl, hjw⟩ := List.getElem?_eq_some_iff.mp hj
  have hwm : w ∈ st.s.agentWaiters := hjw ▸ List.getElem_mem hjl
  refine core_waiters hc (by same_rfl) (fun y hy => ?_) ?_
  · rcases List.mem_or_eq_of_mem_set hy with hy | rfl
    · exact ⟨hc.contract.episodes y hy, hc.noHolds.waiters y hy, hc.contract.noMergeWaits y hy⟩
    · exact ⟨hc.contract.episodes w hwm, hc.noHolds.waiters w hwm, hc.contract.noMergeWaits w hwm⟩
  · intro t _ _ _ ⟨y, hy, hY⟩
    obtain ⟨k, hk, rfl⟩ := List.mem_iff_getElem.mp hy
    by_cases hkj : k = j
    · subst hkj
      refine ⟨{ w with start.failed := f }, List.mem_iff_getElem?.mpr ⟨k, List.getElem?_set_self hk⟩, ?_⟩
      rw [hjw] at hY
      obtain ⟨h1, h2, h3, h4, h5, h6⟩ := hY
      exact ⟨h1, h2, h3, h4, by rw [invalidAgentWait_failed]; exact h5, h6⟩
    · refine ⟨_, List.mem_iff_getElem?.mpr ⟨k, ?_⟩, hY⟩
      rw [List.getElem?_set_ne (Ne.symm hkj)]
      exact List.getElem?_eq_getElem hk

theorem grows_setAgentWaitFailure (st : Stepping) (ep : Core.EffectID) (f : FailedInput) :
    Grows st (setAgentWaitFailure st ep f) := by
  obtain ⟨ws, he⟩ := setAgentWaitFailure_eq st ep f
  rw [he]
  exact grows_of_eq rfl rfl

/-- The return's search for the start it owed (`markAgentWait`) keeps the invariant. -/
theorem markAgentWait_keeps {P : List (String × Int64)} {q : Stepping} (h : Keeps P q) (from_ : Nat) (id : String)
    {place : Int64} (why : FailedInput) : Keeps P (markAgentWait q from_ id place why) := by
  unfold markAgentWait
  refine forIn_invariant _ _ _ (Keeps P) h ?_
  intro e r hr
  simp only [markStep]
  split
  · split
    · exact setAgentWaitFailure_keeps hr _ _
    · exact hr
  · exact hr

theorem grows_markAgentWait (q : Stepping) (from_ : Nat) (id : String) {place : Int64} (why : FailedInput) :
    Grows q (markAgentWait q from_ id place why) := by
  obtain ⟨ws, he⟩ := markAgentWait_eq q from_ id (place := place) why
  rw [he]
  exact grows_of_eq rfl rfl

/-! ## `returnInput` -/

/-- `inputTail`: the input written, entered moved back, its owed start marked failed, then the search for its held
start. -/
theorem inputTail_loop (st : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff) :
    Rows.inputTail st id input why carried =
      markAgentWait
        { (enter { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input } input true carried ""
            default) with
          effects := oweFailedFrom (enter { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input }
            input true carried "" default).effects st.effects.length id input.«at» why }
        st.effects.length id input.«at» why := by
  unfold Rows.inputTail markAgentWait
  simp only [Id.run_bind, Id.run_pure]

theorem grows_inputTail (st : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff) :
    Grows st (Rows.inputTail st id input why carried) := by
  rw [inputTail_loop]
  exact (((grows_putTask _ _ _).trans (grows_enter _ _ _ _ _ _)).trans (fr_oweFailed _ _ _ _).2).trans
    (grows_markAgentWait _ _ _ _)

/-- `returnInput` only adds effects. -/
theorem grows_returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    Grows st (returnInput st id place why carried) := by
  rw [Rows.returnInput_eq]
  exact (grows_leftFrom _ _ _).trans (grows_inputTail _ _ _ _ _)

/-- `inputTail` keeps the invariant: the input, written running at a step waiting for nothing and exempt, is entered
(`enter_keeps`); the failure marks keep every field the invariant reads. -/
private theorem inputTail_keeps_with {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) (id : String) (input : Task)
    (why : FailedInput) (carried : Handoff) {k : Nat} (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : input.id = (st.s.tasks.getD k default).id)
    (hl : input.line = (st.s.tasks.getD k default).line) (hn : input.needs = (st.s.tasks.getD k default).needs)
    (hheld : input.agentHeldByChildren = (st.s.tasks.getD k default).agentHeldByChildren)
    (hrun : input.state = TaskRunning) (hw : input.wait = "") (hstep : (stepAt input input.«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ input.id → x ∈ Q) (hline : EntryLine input.line) :
    Keeps Q (Rows.inputTail st id input why carried) := by
  rw [inputTail_loop, hkk]
  refine markAgentWait_keeps (Keeps.fr ?_ (fr_oweFailed _ _ _ _)) _ _ _
  have hK1 : Keeps ((input.id, input.«at») :: P) { st with s.tasks := putTask st.s.tasks k input } := by
    refine putTask_keeps h hk input hid hl hn ?_ (always_of_ne (by rw [hrun]; decide))
      (fun _ _ _ _ => ⟨⟨hrun, hw⟩, hstep⟩) (fun x hx _ => List.mem_cons_of_mem _ hx)
      (Or.inl ⟨List.mem_cons_self, by rw [hw]; decide⟩)
    intro hI
    refine ⟨by rw [hrun]; decide, by rw [hrun]; decide, by rw [hrun]; decide, ?_⟩
    rw [hheld]
    exact ((invAt_iff.mp hI).1.noHolds.2.2.2.2.1 _ (getD_mem hk)).2.2.2
  refine enter_keeps_with hK1 (by simpa [putTask] using hk) (getD_putTask_self hk input) hrun hw hstep
    List.mem_cons_self ?_ true carried "" default hline
  intro x hx hne
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · exact hPQ x hx hne

theorem inputTail_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) (id : String) (input : Task)
    (why : FailedInput) (carried : Handoff) {k : Nat} (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : input.id = (st.s.tasks.getD k default).id)
    (hl : input.line = (st.s.tasks.getD k default).line) (hn : input.needs = (st.s.tasks.getD k default).needs)
    (hheld : input.agentHeldByChildren = (st.s.tasks.getD k default).agentHeldByChildren)
    (hrun : input.state = TaskRunning) (hw : input.wait = "") (hstep : (stepAt input input.«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ input.id → x ∈ Q) : Keeps Q (Rows.inputTail st id input why carried) :=
  inputTail_keeps_with h id input why carried hkk hk hid hl hn hheld hrun hw hstep hPQ (Or.inr groupEntry_keeps)

/-- `returnInput` keeps the invariant: the input of `id`, at the index `taskIndex` finds, leaves its place (`leftFrom`:
each start owed to it there is mooted, LEGION 2026-12-19 04:37:14Z), is put running at `place`, a step of its line,
waiting for nothing, and entered moved back; its exemptions leave the list. Where no task has the id (`taskIndex` then
answers index 0), the task there is the one returned, and the exemptions of the absent id stand for no task. -/
private theorem returnInput_keeps_with {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) (id : String)
    (place : Int64) (why : FailedInput) (carried : Handoff)
    (hi : (taskIndex st.s.tasks id).1 < st.s.tasks.length)
    (hplace : (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ id → x ∈ Q)
    (hline : EntryLine (st.s.tasks.getD (taskIndex st.s.tasks id).1 default).line) :
    Keeps Q (returnInput st id place why carried) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_returnInput st id place why carried))
  rw [Rows.returnInput_eq]
  dsimp only
  generalize hk : (taskIndex st.s.tasks id).1 = k at hi hplace hline ⊢
  have hP' : ∃ P', Keeps P' st ∧ ∀ x ∈ P', x.1 ≠ (st.s.tasks.getD k default).id → x ∈ Q := by
    by_cases hXid : (st.s.tasks.getD k default).id = id
    · exact ⟨P, Or.inr hI, fun x hx hne => hPQ x hx (by rw [← hXid]; exact hne)⟩
    · refine ⟨P.filter (fun x => x.1 != id), Keeps.drop (Or.inr hI) fun x hx => ?_, fun x hx hne => ?_⟩
      · by_cases hxid : x.1 = id
        · right
          intro u hu hu'
          have hm := Rows.taskIndex_mem (l := st.s.tasks) (id := id) (List.mem_map.mpr ⟨u, hu, hu'.trans hxid⟩)
          rw [hk] at hm
          exact hXid hm.2
        · left
          exact List.mem_filter.mpr ⟨hx, by simpa using hxid⟩
      · have hx' := List.mem_filter.mp hx
        exact hPQ x hx'.1 (by simpa using hx'.2)
  obtain ⟨P', hK, hPQ'⟩ := hP'
  have hLK := leftFrom_keeps hK (st.s.tasks.getD k default) place
  have hLt : (leftFrom st (st.s.tasks.getD k default) place).s.tasks = st.s.tasks := by
    rw [leftFrom_leavesFor]; exact LeavesFor_tasks _ _ _
  refine inputTail_keeps_with (k := k) hLK id _ why carried (by rw [hLt]; exact hk) (by rw [hLt]; exact hi)
    (by rw [hLt]; try rfl) (by rw [hLt]; try rfl) (by rw [hLt]; try rfl) (by rw [hLt]; try rfl) rfl rfl hplace
    ?_ hline
  intro x hx hne
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · exact hPQ' x hx hne

theorem returnInput_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) (id : String)
    (place : Int64) (why : FailedInput) (carried : Handoff)
    (hi : (taskIndex st.s.tasks id).1 < st.s.tasks.length)
    (hplace : (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ id → x ∈ Q) : Keeps Q (returnInput st id place why carried) :=
  returnInput_keeps_with h id place why carried hi hplace hPQ (Or.inr groupEntry_keeps)

private theorem noJoins_returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput)
    (carried : Handoff) (hi : (taskIndex st.s.tasks id).1 < st.s.tasks.length) (hj : NoJoinedLines st.s) :
    NoJoinedLines (returnInput st id place why carried).s := by
  let k := (taskIndex st.s.tasks id).1
  let X := st.s.tasks.getD k default
  let Y := { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1 }
  let L := leftFrom st X place
  have hL : L.s.tasks = st.s.tasks := SettleFrame.leftFrom_tasks _ _ _
  have hl : k < L.s.tasks.length := by rw [hL]; exact hi
  let B : Stepping := { L with s.tasks := putTask L.s.tasks k Y }
  have hid : Y.id = (L.s.tasks.getD k default).id := by rw [hL]
  have hids : B.s.tasks.map (·.id) = L.s.tasks.map (·.id) := map_id_set' hid
  have hk : (taskIndex L.s.tasks id).1 = k := by rw [hL]
  have hindex : (taskIndex B.s.tasks Y.id).1 = k := by
    rw [C5Frames.taskIndex_ids hids, hid, ← hk, Rows.taskIndex_getD_self]
  have hkey : Rows.key Y = Rows.key (B.s.tasks.getD (taskIndex B.s.tasks Y.id).1 default) := by
    rw [hindex, getD_putTask_self hl Y]
  have hfr := Rows.enter_frame B Y true carried "" default hkey
  have hB : NoJoinedLines B.s := hj.of_map (by
    show (L.s.tasks.set k Y).map Task.line = st.s.tasks.map Task.line
    rw [hL]
    calc
      _ = (st.s.tasks.set k X).map Task.line := by simp only [List.map_set, show Y.line = X.line from rfl]
      _ = _ := congrArg (List.map Task.line) (C5Frames.set_getD_self st.s.tasks k))
  have hE : NoJoinedLines (enter B Y true carried "" default).s :=
    hB.of_getD fun j => congrArg (fun key : String × Int64 × Int64 × List LineStep => key.2.2.2) (hfr.key_eq j)
  rw [Rows.returnInput_eq]
  change NoJoinedLines (Rows.inputTail L id Y why carried).s
  rw [inputTail_loop, hk]
  let E := enter B Y true carried "" default
  let M : Stepping := { E with effects := oweFailedFrom E.effects L.effects.length id place why }
  change NoJoinedLines (markAgentWait M L.effects.length id place why).s
  obtain ⟨_, he⟩ := markAgentWait_eq M L.effects.length id (place := place) why
  rw [he]
  exact hE

theorem noJoins_of_view {a b : State} (hj : NoJoinedLines a)
    (ht : b.tasks.map view = a.tasks.map view) : NoJoinedLines b := by
  intro t hm
  obtain ⟨u, hu, he⟩ := mem_of_view ht hm
  rw [← (view_eq he).2.1]
  exact hj u hu

private theorem noJoins_waitAttestation (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length)
    (hj : NoJoinedLines st.s) : NoJoinedLines (waitAttestation st ti).s := by
  refine hj.of_getD fun j => ?_
  by_cases he : j = ti
  · subst j
    exact waitAttestation_line st ti hi
  · rcases (SettleFrame.frame_waitAttestation st ti).2 j he with h | ⟨_, h⟩ <;> rw [h]

/-! ## `returnInputs` -/

/-- `returnInputs` only adds effects. -/
theorem grows_returnInputs (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff) :
    Grows st (returnInputs st ids base carried) := by
  unfold returnInputs
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_invariant _ _ _ (fun r => Grows st r) (Grows.refl _) ?_
  intro id r hr
  try dsimp only
  split
  · exact hr
  · exact hr.trans (grows_returnInput _ _ _ _ _)

/-- `returnInputs` keeps the invariant: each input it returns has an implementation step at its last implementing
place (`lastImplementation_spec`), so `returnInput_keeps` applies; exemptions stay. -/
private theorem returnInputs_keeps_with {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (ids : List String)
    (base : FailedInput) (carried : Handoff) (hscope : NoJoinedLines st.s ∨ GroupEntryKeeps) :
    Keeps P (returnInputs st ids base carried) := by
  unfold returnInputs
  simp only [Id.run_bind, Id.run_pure]
  refine (forIn_invariant _ _ _ (fun r => Keeps P r ∧ (NoJoinedLines r.s ∨ GroupEntryKeeps)) ⟨h, hscope⟩ ?_).1
  intro id r ⟨hr, hs⟩
  try dsimp only
  split
  · exact ⟨hr, hs⟩
  · rename_i hc
    simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hc
    have hlt : (taskIndex r.s.tasks id).1 < r.s.tasks.length := by
      rcases Nat.lt_or_ge (taskIndex r.s.tasks id).1 r.s.tasks.length with hlt | hge
      · exact hlt
      · exfalso
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hge, Option.getD_none] at hc
        exact hc.2 rfl
    refine ⟨?_, hs.imp (noJoins_returnInput r id _ _ carried hlt) (fun hk => hk)⟩
    rcases hr with hb | hI
    · exact Or.inl (hb.grows (grows_returnInput _ _ _ _ _))
    have hcon := (invAt_iff.mp hI).1.contract
    have hN : (r.s.tasks.getD (taskIndex r.s.tasks id).1 default).line.length < 2 ^ 62 :=
      hcon.parts.1.1.2.2 _ (getD_mem hlt)
    exact returnInput_keeps_with (Or.inr hI) id _ _ carried hlt ((Rows.lastImplementation_spec _ hN).1 hc.2).1
      (fun x hx _ => hx) (hs.imp (fun hj => hj.getD _) (fun hk => hk))

theorem returnInputs_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (ids : List String)
    (base : FailedInput) (carried : Handoff) : Keeps P (returnInputs st ids base carried) :=
  returnInputs_keeps_with h ids base carried (Or.inr groupEntry_keeps)

/-! ## `returnAttested` -/

/-- The hold of a task for a verifying writes its wait alone: it adds no effect. -/
theorem grows_waitVerifying (x : Stepping) (ti : Nat) : Grows x (waitVerifying x ti) := by
  rcases waitVerifying_cases x ti with e | ⟨-, e⟩ <;> rw [e]
  · exact Grows.refl _
  · exact ⟨[], by simp, Or.inl rfl⟩

/-- `returnAttested` only adds effects. -/
theorem grows_returnAttested (st : Stepping) (ti : Nat) (c : Handoff) : Grows st (returnAttested st ti c).2 := by
  unfold returnAttested returnAttestedAt
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact Grows.refl _
  · split
    · exact Grows.refl _
    · split
      -- while a task verifies the failed inputs are held, each hold adding no effect
      · refine holdInputs_inv (Grows st) (fun x _ hx => hx.trans (grows_waitVerifying x _)) _ _ ?_
        refine forIn_invariant _ _ _ (fun r => Grows st r) (grows_waitAttestation st ti) ?_
        intro id r hr
        exact hr.trans (fr_tellInputHead _ _ _ _ _).2
      · refine Grows.trans ?_ (grows_returnInputs _ _ _ _)
        refine forIn_invariant _ _ _ (fun r => Grows st r) (grows_waitAttestation st ti) ?_
        intro id r hr
        exact hr.trans (fr_tellInputHead _ _ _ _ _).2

/-- Where `returnAttested` returns failed inputs, the task waits for its attestation (running at its step on a plan
that attests, implementing nothing, so carried) and its exemptions leave the list; the tells keep every field the
invariant reads; each returned input is entered (`returnInputs_keeps`). -/
private theorem returnAttested_true_keeps_with {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (c : Handoff) :
    (hscope : NoJoinedLines st.s ∨ GroupEntryKeeps) →
    (returnAttested st ti c).1 = true → Keeps Q (returnAttested st ti c).2 := by
  intro hs
  unfold returnAttested returnAttestedAt
  simp only [Id.run_pure, Id.run_bind]
  split
  · intro hb; exact Bool.noConfusion hb
  · rename_i hg
    split
    · intro hb; exact Bool.noConfusion hb
    · intro _
      have hatt : st.s.attests = true := by
        cases ha : st.s.attests
        · exact absurd (by simp only [ha, Bool.not_false, Bool.true_or]) hg
        · rfl
      have himp : implements (st.s.tasks.getD ti default) = false := by
        cases hm : implements (st.s.tasks.getD ti default)
        · rfl
        · exact absurd (by simp only [hm, Bool.or_true, Bool.true_or]) hg
      have hW : Keeps Q (waitAttestation st ti) := waitAttestation_keepsQ h hi hrun hstep hatt
        (fun hm => absurd (hm.symm.trans himp) (by decide)) hPQ
      split
      · refine holdInputs_inv (Keeps Q) (fun x ti' hx => waitVerifying_keeps hx ti') _ _ ?_
        exact forIn_invariant _ _ _ (Keeps Q) hW (fun id r hr => hr.fr (fr_tellInputHead _ _ _ _ _))
      · have hsW := hs.imp (noJoins_waitAttestation st ti hi) id
        refine returnInputs_keeps_with ?_ _ _ _ ?_
        · exact forIn_invariant _ _ _ (Keeps Q) hW (fun id r hr => hr.fr (fr_tellInputHead _ _ _ _ _))
        · exact forIn_invariant _ _ _ (fun r : Stepping => NoJoinedLines r.s ∨ GroupEntryKeeps) hsW
            (fun source r hr => hr.imp (fun hj => noJoins_of_view hj (fr_tellInputHead r source _ _ _).1.tasks) id)

theorem returnAttested_true_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (c : Handoff) :
    (returnAttested st ti c).1 = true → Keeps Q (returnAttested st ti c).2 :=
  returnAttested_true_keeps_with h hi hrun hstep hPQ c (Or.inr groupEntry_keeps)

/-- `returnAttested` keeps the invariant: where it returns nothing the stepping stands; where it returns the failed
inputs, the task waits for its attestation, carried, so its exemptions leave the list. -/
theorem returnAttested_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (c : Handoff) :
    Keeps P (returnAttested st ti c).2 ∧ ((returnAttested st ti c).1 = true → Keeps Q (returnAttested st ti c).2) := by
  refine ⟨?_, returnAttested_true_keeps h hi hrun hstep hPQ c⟩
  cases hr : (returnAttested st ti c).1
  · rw [returnAttested_false hr]; exact h
  · exact returnAttested_true_keeps h hi hrun hstep (fun x hx _ => hx) c hr

/-! ## `returnWork` -/

theorem firstImpl_step (t : Task) :
    ∀ (l : List LineStep) (p q : Int64), Rows.firstImpl t l p = some q → isStepPlace t q = true
  | [], _, _, h => by simp [Rows.firstImpl] at h
  | step :: rest, p, q, h => by
    unfold Rows.firstImpl at h
    split at h
    · exact absurd h (by simp)
    · split at h
      · rename_i h2
        simp only [Option.some.injEq] at h
        subst h
        simp only [Bool.and_eq_true] at h2
        exact h2.2
      · exact firstImpl_step t rest (p + 1) q h

theorem isStepPlace_step {t : Task} {p : Int64} (h : isStepPlace t p = true) : (stepAt t p).2 = true := by
  unfold isStepPlace at h
  rcases hs : stepAt t p with ⟨step, ok⟩
  rw [hs] at h
  dsimp only at h
  simp only [Bool.and_eq_true] at h
  exact h.1.1

/-- `returnTarget`, where it names a place, names a step of the line. -/
theorem returnTarget_step {t : Task} (h : returnTarget t ≠ 0) : (stepAt t (returnTarget t)).2 = true := by
  rw [Rows.returnTarget_eq] at h ⊢
  rcases hf : Rows.firstImpl t t.line 1 with _ | q
  · rw [hf] at h; exact absurd rfl h
  · simp only [Option.getD_some]
    exact isStepPlace_step (firstImpl_step t t.line 1 q hf)

theorem returnWork_zero {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (h : returnAttested st ti c = (false, st)) (h0 : targetOf (st.s.tasks.getD ti default) rt = 0) :
    returnWork st ti rt c reason n w =
      match st.group with
      | none => st
      | some g => { st with group := some { g with reported := true, failed := true, returnTo := rt, reason } } := by
  cases hg : st.group
  case some g => exact returnWork_group st ti rt c reason n w hg
  unfold returnWork
  simp only [hg, Id.run_bind, Id.run_pure, id_run, id_pure, id_bind]
  rw [h]
  have h0' : (targetOf (st.s.tasks.getD ti default) rt == 0) = true := by rw [h0]; decide
  simp only [Bool.false_eq_true, ↓reduceIte, returnPlace_eq, h0'] <;> rfl

namespace ReturnZeroTake

def serial : Stepping := { s := { (default : State) with attests := false }, effects := [], «at» := 0 }
def joined : Stepping := { serial with group := some { place := 1 } }

/-- The take records the requested return even though the line has no destination. -/
theorem witness :
    returnAttested joined 0 default = (false, joined) ∧
      targetOf (joined.s.tasks.getD 0 default) 0 = 0 ∧
      (returnWork joined 0 0 default "" default default).group =
        some { place := 1, reported := true, failed := true } := by
  exact ⟨returnAttested_off rfl, by decide +kernel, by decide +kernel⟩

/-- With the same empty line but no take, a request to return to no place changes nothing. -/
theorem control :
    returnAttested serial 0 default = (false, serial) ∧ targetOf (serial.s.tasks.getD 0 default) 0 = 0 ∧
      returnWork serial 0 0 default "" default default = serial := by
  have hR : returnAttested serial 0 default = (false, serial) := returnAttested_off rfl
  have hZ : targetOf (serial.s.tasks.getD 0 default) 0 = 0 := by decide +kernel
  exact ⟨hR, hZ, returnWork_zero hR hZ⟩

end ReturnZeroTake

/-- info: 'Workflow.ProgressEntry.ReturnZeroTake.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReturnZeroTake.witness
/-- info: 'Workflow.ProgressEntry.ReturnZeroTake.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReturnZeroTake.control

/-- `returnWork` only adds effects. -/
theorem grows_returnWork (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Grows st (returnWork st ti returnTo carried reason ended worked) := by
  cases hg : st.group
  case some g =>
    rw [returnWork_group st ti returnTo carried reason ended worked hg]
    exact grows_of_eq rfl rfl
  cases hr : (returnAttested st ti carried).1
  · have he : returnAttested st ti carried = (false, st) := Prod.ext hr (returnAttested_false hr)
    by_cases h0 : targetOf (st.s.tasks.getD ti default) returnTo = 0
    · rw [returnWork_zero he h0, hg]; exact Grows.refl _
    · rw [returnWork_back he h0 hg]
      split
      · exact (((grows_leavesFor _ _ _).trans (grows_tasks _ _)).trans (grows_emit _ _)).trans
          (grows_enter _ _ _ _ _ _)
      · exact (((grows_leavesFor _ _ _).trans (grows_tasks _ _)).trans (grows_enter _ _ _ _ _ _)).trans (grows_emit _ _)
  · have he : returnAttested st ti carried = (true, (returnAttested st ti carried).2) := Prod.ext hr rfl
    rw [returnWork_returned he hg]
    split
    · exact grows_returnAttested st ti carried
    · exact (grows_returnAttested st ti carried).trans (grows_emit _ _)

/-- `returnWork` keeps the invariant: where `returnAttested` returns failed inputs the task waits for its attestation
(carried); else the task leaves its place where it returns to another (`LeavesFor`: each start owed to it there is
mooted, LEGION 2026-12-19 04:37:14Z), is put running at its return place, a step of its line, waiting for nothing, and
entered moved back (`enter_keeps`). Its exemptions leave the list. -/
theorem returnWork_keeps_with {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    {returnTo : Int64} (hto : 0 < returnTo → (stepAt (st.s.tasks.getD ti default) returnTo).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) (hscope : NoJoinedLines st.s ∨ GroupEntryKeeps) :
    Keeps (if st.group.isSome then P else Q) (returnWork st ti returnTo carried reason ended worked) := by
  cases hg : st.group
  case some g =>
    rw [returnWork_group st ti returnTo carried reason ended worked hg]
    simpa only [hg, Option.isSome_some, ↓reduceIte] using
      (h.frame (by constructor <;> rfl) (grows_of_eq rfl rfl) :
        Keeps P { st with group := some { g with reported := true, failed := true, returnTo, reason } })
  simp only [hg, Option.isSome_none, Bool.false_eq_true, ↓reduceIte]
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_returnWork st ti returnTo carried reason ended worked))
  have h : Keeps P st := Or.inr hI
  have hc := (invAt_iff.mp hI).1
  cases hr : (returnAttested st ti carried).1
  · have he : returnAttested st ti carried = (false, st) := Prod.ext hr (returnAttested_false hr)
    have h0 : targetOf (st.s.tasks.getD ti default) returnTo ≠ 0 := targetOf_ne _ (at_ne_zero_of_stepAt hT.2)
    rw [returnWork_back he h0 hg]
    dsimp only
    have hTm : st.s.tasks.getD ti default ∈ st.s.tasks := getD_mem hi
    generalize hT0 : st.s.tasks.getD ti default = T at hT hto hPQ hTm ⊢
    have hline : EntryLine T.line := hscope.imp (fun hj => hj T hTm) id
    have htarget : (stepAt T (targetOf T returnTo)).2 = true := by
      unfold targetOf
      split
      · rename_i hp
        exact hto hp
      · split
        · exact hT.2
        · rename_i hne
          exact returnTarget_step hne
    have hLv := leavesFor_keeps h T (targetOf T returnTo)
    generalize hLdef : LeavesFor st T (targetOf T returnTo) = L at hLv ⊢
    have hLt : L.s.tasks = st.s.tasks := by rw [← hLdef]; exact LeavesFor_tasks _ _ _
    have hiL : ti < L.s.tasks.length := by rw [hLt]; exact hi
    have hTL : L.s.tasks.getD ti default = T := by rw [hLt]; exact hT0
    rw [← hLt]
    let V : Task := { T with wait := "", «at» := targetOf T returnTo, pass := T.pass + 1 }
    let B : Stepping := { L with s.tasks := putTask L.s.tasks ti V }
    let P' := (T.id, targetOf T returnTo) :: (T.id, T.«at») :: P
    have hK1 : Keeps P' B := by
      refine putTask_keeps hLv hiL _ (by rw [hTL]) (by rw [hTL]) (by rw [hTL]) ?_ ?_ ?_
        (fun x hx _ => List.mem_cons_of_mem _ hx) (Or.inl ⟨List.mem_cons_self, by dsimp only; decide⟩)
      · intro _
        refine ⟨?_, ?_, ?_, (hc.noHolds.2.2.2.2.1 T hTm).2.2.2⟩ <;> (dsimp only; rw [hT.1]; decide)
      · exact always_of_ne (by dsimp only; rw [hT.1]; decide)
      · intro _ _ _ _
        exact ⟨⟨hT.1, rfl⟩, htarget⟩
    have hEnter (X : Stepping) (hXt : X.s.tasks = B.s.tasks) (hK : Keeps P' X) :
        Keeps Q (enter X V true carried reason ended) := by
      have hiX : ti < X.s.tasks.length := by rw [hXt]; simpa [B, putTask] using hiL
      have hV : X.s.tasks.getD ti default = V := by rw [hXt]; exact getD_putTask_self hiL _
      refine enter_keeps_with hK hiX hV hT.1 rfl htarget List.mem_cons_self ?_ true carried reason ended hline
      intro x hx hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd rfl hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd rfl hne
      · exact hPQ x hx hne
    split
    · exact hEnter _ rfl (emit_keeps hK1 _)
    · exact emit_keeps (hEnter _ rfl hK1) _
  · have he : returnAttested st ti carried = (true, (returnAttested st ti carried).2) := Prod.ext hr rfl
    rw [returnWork_returned he hg]
    have hk := returnAttested_true_keeps_with h hi hT.1 hT.2 hPQ carried hscope hr
    split
    · exact hk
    · exact emit_keeps hk _

theorem returnWork_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    {returnTo : Int64} (hto : 0 < returnTo → (stepAt (st.s.tasks.getD ti default) returnTo).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Keeps (if st.group.isSome then P else Q)
      (returnWork st ti returnTo carried reason ended worked) :=
  returnWork_keeps_with h hi hT hto hPQ carried reason ended worked (Or.inr groupEntry_keeps)

/-! ## The axioms check -/

/-- info: 'Workflow.ProgressEntry.grows_holdRetro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_holdRetro
/-- info: 'Workflow.ProgressEntry.grows_awaitChildren' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_awaitChildren
/--
info: 'Workflow.ProgressEntry.grows_rememberHeldRetroAgent' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms grows_rememberHeldRetroAgent
/-- info: 'Workflow.ProgressEntry.grows_holdsStart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_holdsStart
/-- info: 'Workflow.ProgressEntry.grows_enterRest' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_enterRest
/-- info: 'Workflow.ProgressEntry.grows_enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_enter
/-- info: 'Workflow.ProgressEntry.enterRest_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterRest_keeps
/-- info: 'Workflow.ProgressEntry.groupEntry_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms groupEntry_keeps
/-- info: 'Workflow.ProgressEntry.enter_keeps_with' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_keeps_with
/-- info: 'Workflow.ProgressEntry.enter_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_keeps
/-- info: 'Workflow.ProgressEntry.leaves_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms leaves_keeps
/-- info: 'Workflow.ProgressEntry.grows_leaves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_leaves
/-- info: 'Workflow.ProgressEntry.leavesFor_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms leavesFor_keeps
/-- info: 'Workflow.ProgressEntry.grows_leavesFor' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_leavesFor
/-- info: 'Workflow.ProgressEntry.leftFrom_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms leftFrom_keeps
/-- info: 'Workflow.ProgressEntry.grows_leftFrom' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_leftFrom
/-- info: 'Workflow.ProgressEntry.toInt_add_one' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms toInt_add_one
/-- info: 'Workflow.ProgressEntry.len_pos_of_stepAt' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms len_pos_of_stepAt
/-- info: 'Workflow.ProgressEntry.stepAt_next' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms stepAt_next
/-- info: 'Workflow.ProgressEntry.doneState_cases' depends on axioms: [propext] -/
#guard_msgs in #print axioms doneState_cases
/-- info: 'Workflow.ProgressEntry.carried_passedTask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms carried_passedTask
/-- info: 'Workflow.ProgressEntry.waitAttestation_keepsQ' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAttestation_keepsQ
/--
info: 'Workflow.ProgressEntry.passAttested_held_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms passAttested_held_keeps
/-- info: 'Workflow.ProgressEntry.grows_tasks' depends on axioms: [propext] -/
#guard_msgs in #print axioms grows_tasks
/-- info: 'Workflow.ProgressEntry.grows_moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_moveOn
/-- info: 'Workflow.ProgressEntry.moveOn_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_keeps
/-- info: 'Workflow.ProgressEntry.moveOn_keeps_with' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_keeps_with
/-- info: 'Workflow.ProgressEntry.Keeps.drop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keeps.drop
/-- info: 'Workflow.ProgressEntry.oweFailedFrom_ids' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms oweFailedFrom_ids
/-- info: 'Workflow.ProgressEntry.fr_oweFailed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fr_oweFailed
/-- info: 'Workflow.ProgressEntry.forIn_early' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forIn_early
/-- info: 'Workflow.ProgressEntry.failure_spec' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms failure_spec
/--
info: 'Workflow.ProgressEntry.invalidAgentWait_failed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms invalidAgentWait_failed
/--
info: 'Workflow.ProgressEntry.setAgentWaitFailure_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms setAgentWaitFailure_keeps
/--
info: 'Workflow.ProgressEntry.grows_setAgentWaitFailure' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms grows_setAgentWaitFailure
/-- info: 'Workflow.ProgressEntry.markAgentWait_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms markAgentWait_keeps
/-- info: 'Workflow.ProgressEntry.grows_markAgentWait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_markAgentWait
/-- info: 'Workflow.ProgressEntry.inputTail_loop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputTail_loop
/-- info: 'Workflow.ProgressEntry.grows_inputTail' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_inputTail
/-- info: 'Workflow.ProgressEntry.grows_returnInput' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_returnInput
/-- info: 'Workflow.ProgressEntry.inputTail_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputTail_keeps
/-- info: 'Workflow.ProgressEntry.returnInput_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInput_keeps
/-- info: 'Workflow.ProgressEntry.grows_returnInputs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_returnInputs
/--
info: 'Workflow.ProgressEntry.returnInputs_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnInputs_keeps
/-- info: 'Workflow.ProgressEntry.grows_returnAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_returnAttested
/--
info: 'Workflow.ProgressEntry.returnAttested_true_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnAttested_true_keeps
/--
info: 'Workflow.ProgressEntry.returnAttested_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnAttested_keeps
/-- info: 'Workflow.ProgressEntry.firstImpl_step' depends on axioms: [propext] -/
#guard_msgs in #print axioms firstImpl_step
/-- info: 'Workflow.ProgressEntry.isStepPlace_step' depends on axioms: [propext] -/
#guard_msgs in #print axioms isStepPlace_step
/-- info: 'Workflow.ProgressEntry.returnTarget_step' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms returnTarget_step
/-- info: 'Workflow.ProgressEntry.returnWork_zero' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnWork_zero
/-- info: 'Workflow.ProgressEntry.grows_returnWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_returnWork
/-- info: 'Workflow.ProgressEntry.returnWork_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnWork_keeps
/-- info: 'Workflow.ProgressEntry.returnWork_keeps_with' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnWork_keeps_with
/-- info: 'Workflow.ProgressEntry.noJoins_of_view' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms noJoins_of_view

end Workflow.ProgressEntry
