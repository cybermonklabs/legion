import Cores.Workflow.ProgressEntryAttest

/-!
# What the moves keep of the invariant within a fact

INFRA-6532. The `Step.lean` functions that move a task (`enter`, `moveOn`, `returnInput`, `returnInputs`,
`returnAttested`, `returnWork`), each with what it keeps of `InvAt` (`ProgressEntry.Keeps`) and `Grows`.

- `enter`: under `NoHolds` no hold is taken (`holdsStart_free`); the task, re-read with the view it was written with,
  accepts at an acceptance (an idle task at an acceptance carries it), waits for its busy agent (`waitAgent`), or enters
  ready (`enterReady`). Its exemption leaves the list. Its holds (`holdRetro`, `awaitChildren`,
  `rememberHeldRetroAgent`) only add effects and write tasks, so `enter` grows on every branch.
- `moveOn`: a running task can enter an owed early rerun, or take its ordinary pass after preparation, which can
  resume the last step. A held pass waits for attestation; any other pass finishes or enters the next place. The old
  all-input statement also covered a task already passed; `passedRerun_refutes_eventKeeps` shows why that branch
  cannot preserve progress today.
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

theorem grows_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    Grows st (awaitChildren st ti t mb c n) := by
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

theorem grows_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    Grows st (holdsStart st t mb c n).2 := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first
    | exact Grows.refl _
    | exact grows_putTask _ _ _
    | exact grows_holdRetro _ _ _ _ _
    | exact grows_awaitChildren _ _ _ _ _ _

theorem grows_enterRest (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Grows st (enterRest st t mb c reason n) := by
  cases ha : ((stepAt t t.«at»).1.phase == Accepting)
  · cases hb : agentBusy st.s t (stepAt t t.«at»).1 (claimOf st.s t t.«at»)
    · rw [enterRest_ready st t mb c reason n ha hb]
      exact grows_enterReady _ _ _ _ _ _ _ _
    · rw [enterRest_busy st t mb c reason n ha hb]
      exact ((grows_entered st t (stepAt t t.«at»).1 st.s.agentWaiters _ st.effects st.s.lastEffect
        (grows_of_eq rfl rfl)).trans (grows_waitAgent _ _ _ _ _)).trans (grows_tellEnded _ _)
  · rw [enterRest_accepting st t mb c reason n ha]
    exact (grows_putRun _ _).trans (grows_tellEnded _ _)

/-- `enter` only adds effects, on every branch, holds included. -/
theorem grows_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Grows st (enter st t mb c reason n) := by
  rw [enter_eq]
  dsimp only
  have h1 := (grows_forgetRunningAgent st t.id).trans (grows_holdsStart (forgetRunningAgent st t.id) t mb c n)
  split
  · exact h1.trans (grows_rememberHeldRetroAgent _ _)
  · exact h1.trans (grows_enterRest _ _ _ _ _ _)

/-- The busy read is false at a merge (`agentBusyUnder`, `Step.lean:186-187`): the core waits for no merge's agent. -/
theorem agentBusyUnder_merging {s : State} {t : Task} {step : LineStep} {claim : String} {identity : AgentIdentity}
    (h : agentBusyUnder s t step claim identity = true) : step.phase ≠ Merging := by
  intro hm
  unfold agentBusyUnder at h
  simp [hm] at h

/-- `enterRest` keeps the invariant: the task, idle at its step and exempt, accepts at an acceptance (carried by
the acceptance), waits for its busy agent, or enters ready; its exemption leaves the list. -/
theorem enterRest_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hP : (t.id, t.«at») ∈ P)
    (hocc : InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task ≠ t.id)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Keeps Q (enterRest st t mb c reason n) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_enterRest st t mb c reason n))
  have h : Keeps P st := Or.inr hI
  have htm : t ∈ st.s.tasks := ht ▸ getD_mem hi
  cases ha : ((stepAt t t.«at»).1.phase == Accepting)
  · cases hb : agentBusy st.s t (stepAt t t.«at»).1 (claimOf st.s t t.«at»)
    · rw [enterRest_ready st t mb c reason n ha hb]
      exact enterReady_keeps h hi ht hrun hw hstep rfl hP (fun _ => hocc) hPQ _ mb c reason n
    · rw [enterRest_busy st t mb c reason n ha hb]
      dsimp only
      have hE := keeps_entered h (fun _ => htm) hw hP (stepAt t t.«at»).1 st.s.agentWaiters (Or.inl rfl)
        (if (enteredRow st.s t (stepAt t t.«at»).1).2 = true then
          putRow st.s.rows (enteredRow st.s t (stepAt t t.«at»).1).1 else st.s.rows)
        st.effects st.s.lastEffect (grows_of_eq rfl rfl)
      exact tellEnded_keeps (waitAgent_keeps hE hi ht hrun hstep rfl rfl (by rw [hw]; decide) (fun _ => hocc hI) hPQ
        st.«at» (agentBusyUnder_merging hb)) n
  · rw [enterRest_accepting st t mb c reason n ha]
    refine tellEnded_keeps ?_ n
    have hR := putRun_keeps h { (default : Run) with
        task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role, claim := claimOf st.s t t.«at» }
      (fun r _ _ _ he hp => by rw [he] at hp; exact absurd hp (by dsimp only; decide))
    have hacc : phaseAt t = Accepting := beq_iff_eq.mp ha
    refine hR.discharge htm (fun _ => carried_idle hrun hw hstep (fun hm => ?_) (Or.inr (Or.inr (Or.inl hacc)))) hPQ
    exact absurd (hacc.symm.trans hm) (by decide)

/-- `enter` keeps the invariant: under `NoHolds` no hold is taken, the task is re-read with its view, and
`enterRest` enters it; its exemption leaves the list. -/
theorem enter_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hP : (t.id, t.«at») ∈ P)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Keeps Q (enter st t mb c reason n) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_enter st t mb c reason n))
  have hc := (invAt_iff.mp hI).1
  have hN := hc.contract.nodup
  have hti : taskIndex st.s.tasks t.id = (i, true) := by rw [← ht]; exact C5Frames.taskIndex_nodup hN hi
  obtain ⟨-, hbn, hrs, hoc, -, -⟩ := hc.noHolds
  have hF : Keeps P (forgetRunningAgent st t.id) := forgetRunningAgent_keeps (Or.inr hI) t.id
  have hFt : (forgetRunningAgent st t.id).s.tasks = st.s.tasks := SettleFrame.forgetRunningAgent_tasks _ _
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq st t.id
  have hgone := forgetRunningAgent_gone st t.id hc.contract.parts.2.1 hc.occupants.1
  have hH := fr_holdsStart (forgetRunningAgent st t.id) t mb c n (by rw [hra]; exact hbn) (by rw [hra]; exact hrs)
    (by rw [hra]; exact hoc) (by rw [hFt, hti]; dsimp only; rw [ht])
  rw [enter_eq]
  dsimp only
  rw [hH.1]
  simp only [Bool.false_eq_true, ↓reduceIte]
  have hKH : Keeps P (holdsStart (forgetRunningAgent st t.id) t mb c n).2 := hF.fr hH.2
  have hSH := hH.2.1
  generalize (holdsStart (forgetRunningAgent st t.id) t mb c n).2 = H at hKH hSH ⊢
  have hvH : H.s.tasks.map view = st.s.tasks.map view := by rw [hSH.tasks, hFt]
  have htiH : taskIndex H.s.tasks t.id = (i, true) := by
    rw [C5Frames.taskIndex_ids (ids_of_view hvH) t.id]; exact hti
  rw [htiH]
  dsimp only
  have hv : view (H.s.tasks.getD i default) = view t := by rw [view_getD hvH i, ht]
  obtain ⟨hid, hl, -, hat, hst, hwt, -⟩ := view_eq hv
  have hiH : i < H.s.tasks.length := by rw [length_of_view hvH]; exact hi
  have hrH : H.s.runningAgents = (forgetRunningAgent st t.id).s.runningAgents := hSH.running
  refine enterRest_keeps hKH hiH rfl (by rw [hst]; exact hrun) (by rw [hwt]; exact hw)
    (by rw [Rows.stepAt_congr hl, hat]; exact hstep) (by rw [hid, hat]; exact hP) ?_ (by rw [hid]; exact hPQ)
    mb c reason n
  intro _ o ho
  rw [hid]
  exact hgone o (hrH ▸ ho)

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
    have hps : (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded).s.runningAgents.Pairwise
        (fun a b => a.task < b.task) := by
      rw [mootOwed_eq]; exact hc.occupants.1
    refine putTask_keeps h2 (by rw [hmt]; exact hi) _ (by rw [hmt, hT]) (by rw [hmt, hT]) (by rw [hmt, hT]) ?_ ?_ ?_
      ?_ ?_
    · intro _
      refine ⟨?_, ?_, ?_, (hc.noHolds.2.2.2.2.1 T hTm).2.2.2⟩ <;> (dsimp only; rw [hrun]; decide)
    · intro hs
      dsimp only at hs
      rw [hrun] at hs
      exact absurd hs (by decide)
    · intro _ o ho hid
      exact absurd hid (forgetRunningAgent_gone _ T.id hk hps o ho)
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

private theorem grows_recordPassHead (st : Stepping) (i : Nat) : Grows st (recordPassHead st i).2 := by
  unfold recordPassHead
  dsimp only [Id.run, pure, bind]
  split
  · exact Grows.refl _
  · repeat' split
    all_goals exact grows_tasks _ _

private theorem grows_rerunEarly (st : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    Grows st (rerunEarly st i c n w).2 := by
  unfold rerunEarly
  dsimp only [Id.run, pure, bind]
  split
  · exact Grows.refl _
  · repeat' split
    all_goals first
      | exact Grows.refl _
      | exact grows_recordPassHead _ _
      | exact (grows_mootOwed _ _ _).trans (grows_tasks _ _)
      | exact ((grows_recordPassHead _ _).trans (grows_mootOwed _ _ _)).trans (grows_tasks _ _)
      | exact (((grows_mootOwed _ _ _).trans (grows_tasks _ _)).trans
          (grows_enter _ _ _ _ _ _)).trans (grows_emit _ _)
      | exact ((((grows_recordPassHead _ _).trans (grows_mootOwed _ _ _)).trans (grows_tasks _ _)).trans
          (grows_enter _ _ _ _ _ _)).trans (grows_emit _ _)

private theorem moveOn_ready_grows {before ready : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hr : rerunEarly before ti c n (workedEnd w) = (false, ready)) : Grows ready (moveOn before ti c n w) := by
  have hp := grows_passAttested ready ti
  cases hheld : (passAttested ready ti).1
  · rw [moveOn_through hr hheld]
    dsimp only
    generalize (passAttested ready ti).2 = B at hp
    have hL := hp.trans (grows_leaves B (B.s.tasks.getD ti default).id (B.s.tasks.getD ti default).«at»)
    split
    · exact (((hL.trans (grows_forgetRunningAgent _ _)).trans (grows_tasks _ _)).trans
        (grows_tellEnded _ _)).trans (grows_emit _ _)
    · exact ((hL.trans (grows_tasks _ _)).trans (grows_enter _ _ _ _ _ _)).trans (grows_emit _ _)
  · rw [moveOn_held hr hheld]
    split
    · exact hp
    · exact hp.trans (grows_emit _ _)

/-- `moveOn` only adds effects. -/
theorem grows_moveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) :
    Grows st (moveOn st ti carried ended worked) := by
  have hr := grows_rerunEarly st ti carried ended (workedEnd worked)
  cases he : rerunEarly st ti carried ended (workedEnd worked) with
  | mk ran base =>
    rw [he] at hr
    cases ran
    · exact hr.trans (moveOn_ready_grows he)
    · rw [moveOn_reran he]
      exact hr

private theorem isStepPlace_ok {t : Task} {p : Int64} (h : isStepPlace t p = true) :
    (stepAt t p).2 = true := by
  simp only [isStepPlace, Bool.and_eq_true] at h
  exact h.1.1

private theorem rerunning_isStep {st : State} {t : Task} (h : rerunning st t = true) :
    isStepPlace t t.«at» = true := by
  unfold rerunning at h
  split at h
  · contradiction
  · rename_i he
    have he' : earlyAttesting st t t.«at» = true := by simpa using he
    simp only [earlyAttesting, Bool.and_eq_true] at he'
    exact he'.1.1.2

private theorem rerunOwed_ok (s : State) (t : Task) :
    rerunOwed s t ≠ 0 → (stepAt t (rerunOwed s t)).2 = true := by
  unfold rerunOwed
  simp only [Id.run_bind, Id.run_pure, Std.Legacy.Range.forIn_eq_forIn_range']
  split
  · rename_i p hp
    intro _
    apply isStepPlace_ok
    suffices h : earlyAttesting s t p = true by
      simp only [earlyAttesting, Bool.and_eq_true] at h
      exact h.1.1.2
    revert hp
    refine SettleFrame.forIn_inv' (fun x : Option Int64 × Unit => x.1 = some p → earlyAttesting s t p = true)
      _ ?_ _ _ ?_
    · intro i b hb
      dsimp only [Id.run, pure, bind]
      split
      · exact ⟨_, Or.inl rfl, hb⟩
      · rename_i he
        have he' : earlyAttesting s t (Int64.ofNat i) = true := by simpa using he
        split
        · exact ⟨_, Or.inr rfl, fun eq => (Option.some.inj eq) ▸ he'⟩
        · split
          · exact ⟨_, Or.inr rfl, fun eq => (Option.some.inj eq) ▸ he'⟩
          · exact ⟨_, Or.inl rfl, hb⟩
    · intro hn; cases hn
  · exact fun h => absurd rfl h

private theorem stepAt_bounds {t : Task} {p : Int64} (hN : t.line.length < 2 ^ 62)
    (hp : (stepAt t p).2 = true) : 1 ≤ p.toInt ∧ p.toInt ≤ t.line.length := by
  unfold stepAt at hp
  split at hp
  · contradiction
  · rename_i h
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, gt_iff_lt, Int64.lt_iff_toInt_lt,
      Int64.toInt_one, Rows.ofNat_toInt (show t.line.length < 2 ^ 63 by omega)] at h
    omega

private theorem stepCount_ok (t : Task) (p : Int64) (hN : t.line.length < 2 ^ 62)
    (hp : isStepPlace t p = true) : (stepAt t (stepCount t)).2 = true := by
  have hBound := stepAt_bounds hN (isStepPlace_ok hp)
  let P := fun n (q : Int64 × Int64) => q.2.toInt = n + 1 ∧ 0 ≤ q.1.toInt ∧ q.1.toInt ≤ n ∧
    (p.toInt ≤ n → 1 ≤ q.1.toInt)
  have finish (q : Int64 × Int64) (h : P t.line.length q) : (stepAt t q.1).2 = true := by
    have hpos := h.2.2.2 hBound.2
    unfold stepAt
    split
    · rename_i hc
      simp only [Bool.or_eq_true, decide_eq_true_eq, gt_iff_lt, Int64.lt_iff_toInt_lt, Int64.toInt_one,
        Rows.ofNat_toInt (show t.line.length < 2 ^ 63 by omega)] at hc
      have hle := h.2.2.1
      omega
    · rfl
  unfold stepCount
  simp only [Id.run_bind, Id.run_pure]
  refine finish _ (SettleFrame.forIn_pos (P := P) _ _ _ ?_ ?_)
  · refine ⟨by decide, by decide, by decide, ?_⟩
    intro h
    dsimp only at h
    omega
  · intro n hn q hq
    obtain ⟨hplace, h0, hle, hpos⟩ := hq
    dsimp only [Id.run, pure, bind, P] at hplace h0 hle hpos ⊢
    have hnext := toInt_add_one (x := q.2) (by omega) (by omega)
    have hinc := toInt_add_one (x := q.1) h0 (by omega)
    split
    · exact ⟨_, rfl, by dsimp only [P]; rw [hnext, hinc]; omega⟩
    · rename_i hno
      refine ⟨_, rfl, ?_⟩
      dsimp only [P]
      refine ⟨by rw [hnext]; omega, h0, by omega, fun hle' => hpos ?_⟩
      by_contra hlt
      have he : q.2 = p := Int64.toInt_inj.mp (by omega)
      rw [he, hp] at hno
      exact hno rfl

/-- The ordinary pass preserves the invariant of the state prepared by the rerun check. -/
private theorem moveOn_ready_keeps {P Q : List (String × Int64)} {before st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) (hr : rerunEarly before ti carried ended (workedEnd worked) = (false, st)) :
    Keeps Q (moveOn before ti carried ended worked) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (moveOn_ready_grows hr))
  have h : Keeps P st := Or.inr hI
  have hc := (invAt_iff.mp hI).1
  have hTm : st.s.tasks.getD ti default ∈ st.s.tasks := getD_mem hi
  have hN62 : (st.s.tasks.getD ti default).line.length < 2 ^ 62 := hc.contract.parts.1.1.2.2.1 _ hTm
  cases hheld : (passAttested st ti).1
  · have hpa := (passAttested_keeps h hi hT).1
    obtain ⟨hlen, hfs⟩ := passAttested_task st ti hi hT
    obtain ⟨hw', hid', hl', -, hat', hst', -, -⟩ := hfs hheld
    rw [moveOn_through hr hheld]
    dsimp only
    generalize (passAttested st ti).2 = B at hpa hlen hw' hid' hl' hat' hst' ⊢
    generalize hT0 : st.s.tasks.getD ti default = T at hT hPQ hTm hN62 hpa hid' hl' hat' hst'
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
      have hgone := forgetRunningAgent_gone L T'.id hcB.contract.parts.2.1 hcB.occupants.1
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
          exact Or.inl ⟨⟨by dsimp only; rw [hst', hrunT.1], hw'⟩, hnext⟩
        · intro x hx _
          exact List.mem_cons_of_mem _ hx
      refine enter_keeps hK1 (by simpa [putTask] using hiL) (getD_putTask_self hiL _)
        (by dsimp only; rw [hst', hrunT.1]) hw' hnext List.mem_cons_self ?_ false carried "" ended
      intro x hx hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd rfl hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd hid'.symm hne
      · exact hPQ x hx (by rw [← hid']; exact hne)
  · rw [moveOn_held hr hheld]
    have hk := passAttested_held_keeps h hi hT hPQ hheld
    split
    · exact hk
    · exact emit_keeps hk _

private theorem recordPassHead_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (i : Nat) :
    Keeps P (recordPassHead st i).2 := by
  rw [SettleFrame.recordPassHead_recorded]
  exact h.fr (fr_task st i _ (passRecorded_view st i))

private theorem recordPassHead_view (st : Stepping) (i : Nat) (hi : i < st.s.tasks.length) :
    view ((recordPassHead st i).2.s.tasks.getD i default) = view (st.s.tasks.getD i default) := by
  rw [SettleFrame.recordPassHead_recorded]
  exact (congrArg view (getD_putTask_self hi _)).trans (passRecorded_view st i)

private theorem recordPassHead_length (st : Stepping) (i : Nat) :
    (recordPassHead st i).2.s.tasks.length = st.s.tasks.length := by
  rw [SettleFrame.recordPassHead_recorded]
  simp [putTask]

/-- The rerun check placed a running task at a valid step, before the gate or entry consumes its exemption. -/
private theorem rerunPlace_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) (p : Int64) (hrun : (st.s.tasks.getD i default).state = TaskRunning)
    (hp : (stepAt (st.s.tasks.getD i default) p).2 = true) :
    let T := st.s.tasks.getD i default
    Keeps ((T.id, p) :: (T.id, T.«at») :: P) (SettleFrame.rerunPlace st i p) := by
  let T := st.s.tasks.getD i default
  let L := Leaves st T.id T.«at»
  let U := { T with «at» := p, wait := "" }
  have hT : L.s.tasks.getD i default = T := by rw [Leaves_tasks]
  have hiL : i < L.s.tasks.length := by rw [Leaves_tasks]; exact hi
  change Keeps ((T.id, p) :: (T.id, T.«at») :: P) (SettleFrame.rerunPlace st i p)
  unfold SettleFrame.rerunPlace
  dsimp only
  rw [mootOwed_leaves]
  refine putTask_keeps (leaves_keeps h T.id T.«at») hiL U (by rw [hT]) (by rw [hT]) (by rw [hT]) ?_
    (always_of_ne (by change T.state ≠ TaskPassed; rw [hrun]; decide))
    (fun _ _ _ _ => Or.inl ⟨⟨hrun, rfl⟩, hp⟩) (fun x hx _ => List.mem_cons_of_mem _ hx)
    (Or.inl ⟨List.mem_cons_self, by decide⟩)
  intro hI
  refine ⟨by change T.state ≠ TaskHeld; rw [hrun]; decide,
    by change T.state ≠ TaskHeldForChildren; rw [hrun]; decide,
    by change T.state ≠ TaskAwaitingChildren; rw [hrun]; decide, ?_⟩
  have hNo := ((invAt_iff.mp hI).1.noHolds.2.2.2.2.1 _ (getD_mem hiL)).2.2.2
  rw [hT] at hNo
  exact hNo

private theorem rerunning_before_last {s : State} {t : Task} (h : rerunning s t = true) :
    implements t = true ∧ t.«at» < lastImplementation t := by
  unfold rerunning at h
  split at h
  · contradiction
  · rename_i hE
    have hE' : earlyAttesting s t t.«at» = true := by simpa using hE
    simp only [earlyAttesting, Bool.and_eq_true, decide_eq_true_eq] at hE'
    exact ⟨hE'.1.1.1.2, hE'.2⟩

/-- A move that did not start a rerun keeps the invariant, including when it resumes the last step. -/
theorem moveOn_continues_keeps {P Q : List (String × Int64)} {st ready : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (c : Handoff) (n : Notice)
    (w : StepRecord) (hr : rerunEarly st ti c n (workedEnd w) = (false, ready)) :
    Keeps Q (moveOn st ti c n w) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_moveOn st ti c n w))
  have h := Keeps.start hI
  rcases rerunEarly_ready hr with rfl | rfl | hresume
  · exact moveOn_ready_keeps h hi hT hPQ c n w hr
  · obtain ⟨hid, hline, -, hat, hstate, -⟩ := view_eq (recordPassHead_view st ti hi)
    refine moveOn_ready_keeps (recordPassHead_keeps h ti) (by rw [recordPassHead_length]; exact hi)
      ?_ (by rw [hid]; exact hPQ) c n w hr
    rw [hline, hat, hstate, Rows.stepAt_congr hline]
    exact hT
  · let T := st.s.tasks.getD ti default
    obtain ⟨hAgain, -, he⟩ := hresume
    have hN := (invAt_iff.mp hI).1.contract.parts.1.1.2.2.1 T (getD_mem hi)
    have hrun : T.state = TaskRunning := by
      rcases hT with ⟨hrun, -⟩ | ⟨-, hlast, -⟩
      · exact hrun
      · exfalso
        obtain ⟨himpl, hlt⟩ := rerunning_before_last hAgain
        obtain ⟨himplStep, hnonzero⟩ := Rows.lastImplementation_spec T hN
        have hUpper := (stepAt_bounds hN (himplStep (hnonzero himpl)).1).2
        have hBounds := stepAt_bounds hN (isStepPlace_ok (rerunning_isStep hAgain))
        have hadd := toInt_add_one (x := T.«at») (by omega) (by omega)
        change Int64.ofNat T.line.length < T.«at» + 1 at hlast
        rw [Int64.lt_iff_toInt_lt, Rows.ofNat_toInt (show T.line.length < 2 ^ 63 by omega), hadd] at hlast
        rw [Int64.lt_iff_toInt_lt] at hlt
        omega
    have hp := stepCount_ok T T.«at» hN (rerunning_isStep hAgain)
    have he' : ready = SettleFrame.rerunPlace st ti (stepCount T) := by
      rw [he, SettleFrame.rerunPlace]
      dsimp only [T]
      rw [mootOwed_leaves, Leaves_tasks] <;> rfl
    have hTr := rerunPlace_keeps h hi (stepCount T) hrun hp
    rw [← he'] at hTr
    have hTasks : ready.s.tasks = putTask st.s.tasks ti { T with «at» := stepCount T, wait := "" } := by
      rw [he', SettleFrame.rerunPlace_tasks]
    have hJ : ti < ready.s.tasks.length := by rw [hTasks, putTask, List.length_set]; exact hi
    have hGet : ready.s.tasks.getD ti default = { T with «at» := stepCount T, wait := "" } := by
      rw [hTasks, getD_putTask_self hi]
    refine moveOn_ready_keeps hTr hJ (Or.inl ⟨by rw [hGet]; exact hrun, by rw [hGet]; exact hp⟩)
      ?_ c n w hr
    intro x hx hne
    rw [hGet] at hne
    rcases List.mem_cons.mp hx with rfl | hx
    · exact absurd rfl hne
    rcases List.mem_cons.mp hx with rfl | hx
    · exact absurd rfl hne
    · exact hPQ x hx hne

private theorem rerunPrepared_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (i : Nat) :
    Keeps P (rerunPrepared st i) := by
  unfold rerunPrepared
  split
  · exact h
  · exact recordPassHead_keeps h i

/-- A move of a running task preserves progress, whether it enters an owed early rerun or passes the ordinary gate. -/
theorem moveOn_running_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hRun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hStep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q)
    (c : Handoff) (n : Notice) (w : StepRecord) : Keeps Q (moveOn st ti c n w) := by
  cases hr : rerunEarly st ti c n (workedEnd w) with
  | mk ran ready =>
    cases ran
    · exact moveOn_continues_keeps h hi (Or.inl ⟨hRun, hStep⟩) hPQ c n w hr
    · let B := rerunPrepared st ti
      let T := B.s.tasks.getD ti default
      let p := rerunOwed B.s T
      let U := { T with «at» := p, wait := "" }
      have hView : view T = view (st.s.tasks.getD ti default) := by
        dsimp only [T, B, rerunPrepared]
        split
        · rfl
        · exact recordPassHead_view st ti hi
      obtain ⟨hid, -, -, -, hstate, -⟩ := view_eq hView
      have hiB : ti < B.s.tasks.length := by
        dsimp only [B, rerunPrepared]
        split
        · exact hi
        · rw [recordPassHead_length]; exact hi
      obtain ⟨he, hO⟩ := rerunEarly_started hr
      have hElig : (!rerunning st.s (st.s.tasks.getD ti default) &&
          ((st.s.tasks.getD ti default).«at» != stepCount (st.s.tasks.getD ti default) ||
            !implements (st.s.tasks.getD ti default) || !st.s.attests)) = false := by
        rcases he with h | ⟨ha, himp, hatt⟩
        · simp [h]
        · simp [ha, himp, hatt]
      have hp := rerunOwed_ok B.s T hO
      have hRunT : T.state = TaskRunning := hstate.trans hRun
      rw [moveOn_reran hr]
      have hh := rerunEarly_starts (c := c) (n := n) (w := workedEnd w) hElig (show rerunOwed B.s T = p from rfl) hO
      have hEq := congrArg Prod.snd (hr.symm.trans hh)
      change ready = _ at hEq
      rw [hEq]
      refine emit_keeps ?_ _
      have hK := rerunPlace_keeps (rerunPrepared_keeps h ti) hiB p hRunT hp
      let X := SettleFrame.rerunPlace B ti p
      have hX : X.s.tasks = putTask B.s.tasks ti U := SettleFrame.rerunPlace_tasks B ti p
      have hEqX : X = { Leaves B T.id T.«at» with s.tasks := (Leaves B T.id T.«at»).s.tasks.set ti U } := by
        unfold X SettleFrame.rerunPlace
        dsimp only [T]
        rw [mootOwed_leaves] <;> rfl
      rw [← hEqX]
      refine enter_keeps hK (by rw [hX, putTask, List.length_set]; exact hiB)
        (by rw [hX, getD_putTask_self hiB]) hRunT rfl hp List.mem_cons_self ?_ false c (rerunWords U.passedHead) n
      intro x hx hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd rfl hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd rfl hne
      · exact hPQ x hx (by rw [← hid]; exact hne)

/-- The all-input progress statement for a move. A pull-request event on a passed implementation
can currently start an early rerun without returning the task to the running state. -/
def MoveOnKeeps : Prop :=
  ∀ (P Q : List (String × Int64)) (st : Stepping) (ti : Nat),
    Keeps P st → ti < st.s.tasks.length →
    ((st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length) →
    (∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) →
    ∀ c n w, Keeps Q (moveOn st ti c n w)

private def passedRerunTask : Task :=
  { (default : Task) with id := "a", «at» := 2, state := TaskPassed, passedHead := "h",
    pullState := PullRequestOpen, pullHead := "h",
    line := [{ (default : LineStep) with phase := Testing, role := Tester, attests := true },
      SettleFrame.dupStep] }

private def passedRerunState : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, tasks := [passedRerunTask],
    pullRequest := { (default : PullRequest) with task := "a", state := PullRequestOpen, head := "h" },
    rows := [
      { (default : Row) with task := "a", place := 1, role := Tester, completed := 1, verdict := VerdictFail },
      { (default : Row) with task := "a", place := 2, role := Implementer, completed := 1, commit := "h" }] }

private def passedRerunEvent : Event :=
  NewPullRequest 1 { task := "a", pullRequest := passedRerunState.pullRequest, own := true, tells := false }

macro "progress_rerun_decide" : tactic => `(tactic| (
  try dsimp only [Rows.Contract, Rows.ImplementsAtSteps, OneMerge, OwesApart, EntriesBelow, RunsApart, NoHolds,
    Occupants, NoMergeWaits, IdleCarried, IdsPositive, EventOK]
  decide +kernel))

private theorem passedRerunInv : InvAt [] passedRerunState := by
  refine ⟨⟨by progress_rerun_decide, rfl, by progress_rerun_decide, ⟨fun _ => 0, by progress_rerun_decide⟩,
    by progress_rerun_decide, by progress_rerun_decide, by progress_rerun_decide, by progress_rerun_decide,
    by progress_rerun_decide, by progress_rerun_decide⟩, by progress_rerun_decide, ?_, by progress_rerun_decide⟩
  intro t ht
  simp only [passedRerunState, List.mem_cons, List.not_mem_nil, or_false] at ht
  subst t
  refine ⟨by progress_rerun_decide, by progress_rerun_decide, fun _ => ?_⟩
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> progress_rerun_decide

/-- An own, open pull request at the reported head starts a rerun on a passed task that is not
on main. The end and entry effects have positive ids, but the task stays passed at the early place. -/
theorem passedRerun_refutes_eventKeeps : ¬ EventKeeps step EventPullRequest := by
  intro h
  have hOut := h passedRerunEvent passedRerunState [] rfl passedRerunInv
    (by progress_rerun_decide) (by progress_rerun_decide)
  let out := (step passedRerunState passedRerunEvent).1
  let t := out.tasks.getD 0 default
  have hm : t ∈ out.tasks := by decide +kernel
  have hP : t.state = TaskPassed := by rfl
  have hShort : ¬ Int64.ofNat t.line.length < t.«at» + 1 := by decide +kernel
  exact hShort ((hOut.2.2.1 t hm).1 hP).1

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

theorem oweFailedFrom_ids (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) :
    (oweFailedFrom effects from_ id why).map (·.id) = effects.map (·.id) := by
  unfold oweFailedFrom
  simp only [Id.run_bind, Id.run_pure]
  split
  · rfl
  · rename_i k _
    change List.map (fun x => x.id) (effects.set k _) = _
    rw [List.map_set]
    conv => rhs; rw [← SettleFrame.set_getD_self effects k, List.map_set]

/-- Marking an owed start failed keeps every field the invariant reads and the effects' ids. -/
theorem fr_oweFailed (st : Stepping) (from_ : Nat) (id : String) (why : FailedInput) :
    Fr st { st with effects := oweFailedFrom st.effects from_ id why } :=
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
    · exact ⟨hc.contract.episodes y hy, hc.noHolds.2.2.2.2.2 y hy, hc.contract.noMergeWaits y hy⟩
    · exact ⟨hc.contract.episodes w hwm, hc.noHolds.2.2.2.2.2 w hwm, hc.contract.noMergeWaits w hwm⟩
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
    (why : FailedInput) : Keeps P (markAgentWait q from_ id why) := by
  unfold markAgentWait
  refine forIn_invariant _ _ _ (Keeps P) h ?_
  intro e r hr
  simp only [markStep]
  split
  · split
    · exact setAgentWaitFailure_keeps hr _ _
    · exact hr
  · exact hr

theorem grows_markAgentWait (q : Stepping) (from_ : Nat) (id : String) (why : FailedInput) :
    Grows q (markAgentWait q from_ id why) := by
  obtain ⟨ws, he⟩ := markAgentWait_eq q from_ id why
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
            input true carried "" default).effects st.effects.length id why }
        st.effects.length id why := by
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
theorem inputTail_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) (id : String) (input : Task)
    (why : FailedInput) (carried : Handoff) {k : Nat} (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : input.id = (st.s.tasks.getD k default).id)
    (hl : input.line = (st.s.tasks.getD k default).line) (hn : input.needs = (st.s.tasks.getD k default).needs)
    (hheld : input.agentHeldByChildren = (st.s.tasks.getD k default).agentHeldByChildren)
    (hrun : input.state = TaskRunning) (hw : input.wait = "") (hstep : (stepAt input input.«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ input.id → x ∈ Q) : Keeps Q (Rows.inputTail st id input why carried) := by
  rw [inputTail_loop, hkk]
  refine markAgentWait_keeps (Keeps.fr ?_ (fr_oweFailed _ _ _ _)) _ _ _
  have hK1 : Keeps ((input.id, input.«at») :: P) { st with s.tasks := putTask st.s.tasks k input } := by
    refine putTask_keeps h hk input hid hl hn ?_ (always_of_ne (by rw [hrun]; decide))
      (fun _ _ _ _ => Or.inl ⟨⟨hrun, hw⟩, hstep⟩) (fun x hx _ => List.mem_cons_of_mem _ hx)
      (Or.inl ⟨List.mem_cons_self, by rw [hw]; decide⟩)
    intro hI
    refine ⟨by rw [hrun]; decide, by rw [hrun]; decide, by rw [hrun]; decide, ?_⟩
    rw [hheld]
    exact ((invAt_iff.mp hI).1.noHolds.2.2.2.2.1 _ (getD_mem hk)).2.2.2
  refine enter_keeps hK1 (by simpa [putTask] using hk) (getD_putTask_self hk input) hrun hw hstep
    List.mem_cons_self ?_ true carried "" default
  intro x hx hne
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · exact hPQ x hx hne

/-- `returnInput` keeps the invariant: the input of `id`, at the index `taskIndex` finds, leaves its place (`leftFrom`:
each start owed to it there is mooted, LEGION 2026-12-19 04:37:14Z), is put running at `place`, a step of its line,
waiting for nothing, and entered moved back; its exemptions leave the list. Where no task has the id (`taskIndex` then
answers index 0), the task there is the one returned, and the exemptions of the absent id stand for no task. -/
theorem returnInput_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) (id : String)
    (place : Int64) (why : FailedInput) (carried : Handoff)
    (hi : (taskIndex st.s.tasks id).1 < st.s.tasks.length)
    (hplace : (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ id → x ∈ Q) : Keeps Q (returnInput st id place why carried) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_returnInput st id place why carried))
  rw [Rows.returnInput_eq]
  dsimp only
  generalize hk : (taskIndex st.s.tasks id).1 = k at hi hplace ⊢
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
  refine inputTail_keeps (k := k) hLK id _ why carried (by rw [hLt]; exact hk) (by rw [hLt]; exact hi)
    (by rw [hLt]; try rfl) (by rw [hLt]; try rfl) (by rw [hLt]; try rfl) (by rw [hLt]; try rfl) rfl rfl hplace
    fun x hx hne => ?_
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · exact hPQ' x hx hne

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
theorem returnInputs_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (ids : List String)
    (base : FailedInput) (carried : Handoff) : Keeps P (returnInputs st ids base carried) := by
  unfold returnInputs
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_invariant _ _ _ (Keeps P) h ?_
  intro id r hr
  try dsimp only
  split
  · exact hr
  · rename_i hc
    rcases hr with hb | hI
    · exact Or.inl (hb.grows (grows_returnInput _ _ _ _ _))
    have hcon := (invAt_iff.mp hI).1.contract
    simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hc
    have hlt : (taskIndex r.s.tasks id).1 < r.s.tasks.length := by
      rcases Nat.lt_or_ge (taskIndex r.s.tasks id).1 r.s.tasks.length with hlt | hge
      · exact hlt
      · exfalso
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hge, Option.getD_none] at hc
        exact hc.2 rfl
    have hN : (r.s.tasks.getD (taskIndex r.s.tasks id).1 default).line.length < 2 ^ 62 :=
      hcon.parts.1.1.2.2 _ (getD_mem hlt)
    exact returnInput_keeps (Or.inr hI) id _ _ carried hlt ((Rows.lastImplementation_spec _ hN).1 hc.2).1
      (fun x hx _ => hx)

/-! ## `returnAttested` -/

/-- The hold of a task for a verifying writes its wait alone: it adds no effect. -/
theorem grows_waitVerifying (x : Stepping) (ti : Nat) : Grows x (waitVerifying x ti) := by
  rcases waitVerifying_cases x ti with e | ⟨-, e⟩ <;> rw [e]
  · exact Grows.refl _
  · exact ⟨[], by simp, Or.inl rfl⟩

/-- `returnAttested` only adds effects. -/
theorem grows_returnAttested (st : Stepping) (ti : Nat) (c : Handoff) : Grows st (returnAttested st ti c).2 := by
  unfold returnAttested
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
theorem returnAttested_true_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (c : Handoff) :
    (returnAttested st ti c).1 = true → Keeps Q (returnAttested st ti c).2 := by
  unfold returnAttested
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
      -- while a task verifies the failed inputs are held (`waitVerifying_keeps`)
      · refine holdInputs_inv (Keeps Q) (fun x ti' hx => waitVerifying_keeps hx ti') _ _ ?_
        exact forIn_invariant _ _ _ (Keeps Q) hW (fun id r hr => hr.fr (fr_tellInputHead _ _ _ _ _))
      · refine returnInputs_keeps ?_ _ _ _
        exact forIn_invariant _ _ _ (Keeps Q) hW (fun id r hr => hr.fr (fr_tellInputHead _ _ _ _ _))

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
    returnWork st ti rt c reason n w = st := by
  unfold returnWork
  rw [h]
  have h0' : (targetOf (st.s.tasks.getD ti default) rt == 0) = true := by rw [h0]; decide
  simp only [Bool.false_eq_true, ↓reduceIte, returnPlace_eq, h0'] <;> rfl

/-- `returnWork` only adds effects. -/
theorem grows_returnWork (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Grows st (returnWork st ti returnTo carried reason ended worked) := by
  cases hr : (returnAttested st ti carried).1
  · have he : returnAttested st ti carried = (false, st) := Prod.ext hr (returnAttested_false hr)
    by_cases h0 : targetOf (st.s.tasks.getD ti default) returnTo = 0
    · rw [returnWork_zero he h0]; exact Grows.refl _
    · rw [returnWork_moves he h0]
      dsimp only
      have hbase : Grows st (earlyFailureBase st (st.s.tasks.getD ti default)) := by
        unfold earlyFailureBase
        split
        · exact (fr_rows _ _).2
        · exact Grows.refl _
      exact (((hbase.trans (grows_leavesFor _ _ _)).trans (grows_tasks _ _)).trans
        (grows_enter _ _ _ _ _ _)).trans (grows_emit _ _)
  · have he : returnAttested st ti carried = (true, (returnAttested st ti carried).2) := Prod.ext hr rfl
    rw [returnWork_returned he]
    split
    · exact grows_returnAttested st ti carried
    · exact (grows_returnAttested st ti carried).trans (grows_emit _ _)

/-- `returnWork` keeps the invariant: a fail either waits for attestation of the returned inputs, goes on to its
next step, or enters its return place moved back. Its exemptions leave the list. -/
theorem returnWork_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    {returnTo : Int64} (hto : 0 < returnTo → (stepAt (st.s.tasks.getD ti default) returnTo).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Keeps Q (returnWork st ti returnTo carried reason ended worked) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_returnWork st ti returnTo carried reason ended worked))
  have h : Keeps P st := Or.inr hI
  have hc := (invAt_iff.mp hI).1
  cases hr : (returnAttested st ti carried).1
  · have he : returnAttested st ti carried = (false, st) := Prod.ext hr (returnAttested_false hr)
    have h0 : targetOf (st.s.tasks.getD ti default) returnTo ≠ 0 := targetOf_ne _ (at_ne_zero_of_stepAt hT.2)
    rw [returnWork_moves he h0]
    dsimp only
    refine emit_keeps ?_ _
    have hTm : st.s.tasks.getD ti default ∈ st.s.tasks := getD_mem hi
    let T := st.s.tasks.getD ti default
    let stamped := earlyFailureBase st T
    let rerun := returnTo == 0 && rerunning stamped.s T
    let goOn := !rerun && goesOn stamped.s T returnTo (targetOf T returnTo)
    let dest := if rerun then lastImplementation T else if goOn then T.«at» + 1 else targetOf T returnTo
    let next := { T with wait := "", «at» := dest, pass := if goOn then T.pass else T.pass + 1 }
    have hsteps : Rows.ImplementsAtSteps T := hc.contract.parts.1.1.2.1 T hTm
    have hlen := hc.contract.parts.1.1.2.2.1 T hTm
    have htarget : (stepAt T dest).2 = true := by
      dsimp only [dest]
      split
      · rename_i hR
        have hr' : rerunning stamped.s T = true := (Bool.and_eq_true.mp hR).2
        have himp : implements T = true := by
          unfold rerunning at hr'
          split at hr'
          · contradiction
          · rename_i hEarly
            have hA : earlyAttesting stamped.s T T.«at» = true := by simpa using hEarly
            unfold earlyAttesting at hA
            simp only [Bool.and_eq_true] at hA
            exact hA.1.1.1.2
        exact ((Rows.lastImplementation_spec T hlen).1 ((Rows.lastImplementation_spec T hlen).2 himp)).1
      · split
        · rename_i hG
          have hg := (Bool.and_eq_true.mp hG).2
          apply Rows.goesOn_next_ok (s := stamped.s) (rt := returnTo) hsteps hlen
          rw [returnPlace_eq]
          exact hg
        · unfold targetOf
          split
          · rename_i hp
            exact hto hp
          · split
            · exact hT.2
            · rename_i hne
              exact returnTarget_step hne
    have hbase : Keeps P stamped := by
      dsimp only [stamped, earlyFailureBase]
      split
      · exact rows_keeps h _
      · exact h
    have hstamp : stamped.s.tasks = st.s.tasks := by
      dsimp only [stamped, earlyFailureBase]
      split <;> rfl
    have hLv := leavesFor_keeps hbase T dest
    let L := LeavesFor stamped T dest
    have hLt : L.s.tasks = st.s.tasks := (LeavesFor_tasks _ _ _).trans hstamp
    have hiL : ti < L.s.tasks.length := by rw [hLt]; exact hi
    have hTL : L.s.tasks.getD ti default = T := by rw [hLt]
    have hK : Keeps ((T.id, dest) :: (T.id, T.«at») :: P)
        { L with s.tasks := putTask L.s.tasks ti next } := by
      refine putTask_keeps hLv hiL next (by rw [hTL]) (by rw [hTL]) (by rw [hTL]) ?_ ?_ ?_
        (fun x hx _ => List.mem_cons_of_mem _ hx) (Or.inl ⟨List.mem_cons_self, by dsimp only [next]; decide⟩)
      · intro _
        refine ⟨?_, ?_, ?_, (hc.noHolds.2.2.2.2.1 T hTm).2.2.2⟩ <;> (dsimp only [next]; rw [hT.1]; decide)
      · exact always_of_ne (by dsimp only [next]; rw [hT.1]; decide)
      · intro _ _ _ _
        exact Or.inl ⟨⟨hT.1, rfl⟩, htarget⟩
    exact enter_keeps hK (by simpa [putTask] using hiL) (getD_putTask_self hiL _) hT.1 rfl htarget
      List.mem_cons_self (by
        intro x hx hne
        rcases List.mem_cons.mp hx with rfl | hx
        · exact absurd rfl hne
        rcases List.mem_cons.mp hx with rfl | hx
        · exact absurd rfl hne
        · exact hPQ x hx hne) (!goOn) carried reason ended
  · have he : returnAttested st ti carried = (true, (returnAttested st ti carried).2) := Prod.ext hr rfl
    rw [returnWork_returned he]
    have hk := (returnAttested_keeps h hi hT.1 hT.2 hPQ carried).2 hr
    split
    · exact hk
    · exact emit_keeps hk _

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
/-- info: 'Workflow.ProgressEntry.enterRest_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterRest_keeps
/-- info: 'Workflow.ProgressEntry.enter_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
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
/-- info: 'Workflow.ProgressEntry.moveOn_running_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_running_keeps
/-- info: 'Workflow.ProgressEntry.Keeps.drop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keeps.drop
/-- info: 'Workflow.ProgressEntry.oweFailedFrom_ids' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms oweFailedFrom_ids
/-- info: 'Workflow.ProgressEntry.fr_oweFailed' depends on axioms: [propext, Quot.sound] -/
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
/-- info: 'Workflow.ProgressEntry.inputTail_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputTail_keeps
/-- info: 'Workflow.ProgressEntry.returnInput_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInput_keeps
/-- info: 'Workflow.ProgressEntry.grows_returnInputs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_returnInputs
/-- info: 'Workflow.ProgressEntry.returnInputs_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInputs_keeps
/-- info: 'Workflow.ProgressEntry.grows_returnAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_returnAttested
/--
info: 'Workflow.ProgressEntry.returnAttested_true_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnAttested_true_keeps
/-- info: 'Workflow.ProgressEntry.returnAttested_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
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
/-- info: 'Workflow.ProgressEntry.returnWork_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnWork_keeps

end Workflow.ProgressEntry
