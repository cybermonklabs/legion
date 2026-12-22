import Cores.Workflow.SettleAttest
import Cores.Workflow.StartAgentRelease
import Cores.Workflow.Rows.Inputs

/-!
# The revoke rule over every state: a failed input goes back, the attester waits, an input on main is refused

LEGION's decision of 2026-12-16 16:46Z (INFRA-3570), refined at 16:49Z, on the owner's comment
dispatch://INFRA-3570/comment/55f56ed3-548c-4b43-b08d-b4ed7da355a1: a failure of a task that implements nothing, at a
step that attests inputs, changes statuses, and the existing start rule (`enter`) does the rest. When no task verifies,
each revocable failed input with an implementation step goes back to its last such step and is entered there. While a
task verifies, those inputs stay at their places. The attester waits for attestation at its place in both cases. An input
is done again only as any task is, through `finishAttested`. A failure every failed input of which is on main by its own pull
request (`onMain`) is main's: the report is refused (FAILED_INPUTS_ON_MAIN) and nothing changes.

The theorems, each over every state the statement reads:

- `revocable_iff`: the inputs the revoke sends back are exactly those whose steps passed and whose own pull request did
  not merge to main: it did not merge, or merged into another issue's branch, which is no merge of the task's work (the
  spec's R24 at v105, 2026-12-17 04:15Z). `Rows.returnInputs_spec` (`Rows/Inputs.lean`) states the return of exactly
  those inputs (`Goes`), each returned with its start owed or held and every other task as it was; clause 23 of
  `valid_report_advances` (`ReturnsInputs`, `InputReturn`) states it inside a report. `revoke_skips_merged`
  (`MergedGate.lean`): a task that stands as on main is never returned by the revoke.
- `returnAttested_claims`: wherever some input failed, `returnAttested` claims the failure, so `returnWork` never takes
  the `returnPlace` branch that ran the attester again at the same failing head.
- `no_rerun_at_failing_head`: in a valid report's answer, such a failure leaves the attester waiting for attestation at
  its own place before the settle. Where the tasks meet `Rows.Contract`, entering that wait leaves no start owed at
  its place and role (`OwedAt`). When no task verifies, each revocable failed input with an implementation step
  stands at that step, with its start owed or held there (`Started`) under the same rows' contract.
- `revoke_meets_wait`: the same two facts of `returnAttested` alone, over every stepping (`RevokeMeetsWait`);
  `Faults/RevokeWaitKeepsOwed.lean` refutes them for the revoke with the attestation wait before 17:05Z, which keeps
  the attester's owed start.
- `onMain_refused`: a report rule 14c refuses with FAILED_INPUTS_ON_MAIN leaves the whole state as it was but for the
  effect allocator, its one effect the refusal.
- `doneState_passed`, `returnedInput_running`: a revoked input runs, and a move past its line leaves a task that does
  not merge passed on an attesting plan, so the settle's `finishAttested` is what makes it done (`settle_moves_frame`).
  Over every event, `done_only_through_attestation` (`DoneOnlyStep.lean`) states it whole: a task that does not merge,
  done in a step's output and not in its input, holds a pass from every attester that reads it.
- `entry_keeps`, `entry_others`: an entry writes only the entered task, keeping its pass count and line, and its wait
  unless its agent is busy. The faults `RevokeLoop` and `RevokeOnMain` read them. `entry_owedAt_other` and
  `entry_started` read the owed starts an entry writes: only the entered task's, owed or held at its place.
-/

namespace Workflow.RevokeRules

open Workflow SettleAttest

/-- Passed work is revocable until it is on main, including a running input waiting at its
merge gate (`workflow/attest.go:189–192,235–239`). -/
theorem revocable_iff (X : Task) :
    revocable X = true ↔
      ((X.state = TaskPassed ∨ X.state = TaskVerifying ∨ X.state = TaskDone) ∨
        X.state = TaskRunning ∧ waitsAtMergeGate X = true) ∧
      (X.pullState ≠ PullRequestMerged ∨ X.pullMergedIntoIssueBase = true) ∧ X.passedHeadOnMain = false := by
  unfold revocable inputPassed stepsPassed onMain onMainByOwnPullRequest
  cases hb : X.pullMergedIntoIssueBase <;> cases hp : X.passedHeadOnMain <;>
    simp [hb, hp, beq_eq_false_iff_ne, and_assoc, or_assoc]

/-- Waiting at the task's own merge gate makes its passed work revocable. An
implementation still running at the same place is not revocable. -/
example :
    let t := { (default : Task) with state := TaskRunning, «at» := 1, wait := WaitAttestation,
      line := [{ (default : LineStep) with phase := Implementing, implements := true },
        { (default : LineStep) with phase := Merging }] }
    revocable t = true ∧ revocable { t with wait := "" } = false := by decide +kernel

theorem returnAttested_claims (st : Stepping) (ti : Nat) (c : Handoff) (_ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) : (returnAttested st ti c).1 = true := by
  obtain ⟨hok, -, hOwn⟩ := returnAttested_guards himp hin hf
  rw [(returnAttested_answers st ti c).2 hok hf, hOwn]
  rfl

theorem onMain_refused {s : State} {t : Core.Time} {r : Report} (hJ : Judged s r) (hcl : Current s r ∨ Left s r)
    (hnw : ¬ WritesAcceptance s r) (hl : s.lingers = false) (hR : ¬ ReturnRefused s r) (hF : ¬ ForwardFenced s r)
    (hc : AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r)
      (Case.late s r) = "FAILED_INPUTS_ON_MAIN") :
    Refused s 409 "FAILED_INPUTS_ON_MAIN" (report s t r) := by
  have hA : AttestationRefused s r := by
    unfold AttestationRefused
    rw [hc]
    decide
  have h := clause_attestRefused (t := t) ⟨hJ, hcl, hnw, hl, hR, hF, hA⟩
  rwa [AttestRules.attestationOf_code, hc] at h

theorem doneState_passed (s : State) (t : Task) (ha : s.attests = true) (hm : merges t = false) :
    doneState s t = TaskPassed := by
  simp [doneState, ha, hm]

theorem returnedInput_running (s : State) (id : String) : (returnedInput s id).state = TaskRunning := rfl

/-- The fields of the entered task an entry keeps: its pass count and its line, and its wait, or the agent wait of a
busy agent. -/
def EntryKeeps (T' X : Task) : Prop :=
  X.pass = T'.pass ∧ X.line = T'.line ∧ (X.wait = T'.wait ∨ X.wait = WaitAgent)

theorem entry_keeps {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect} {startFresh : Bool}
    (h : Entry B i T' mb c reason ended suffix s' effs startFresh) (hi : i < B.s.tasks.length) :
    EntryKeeps T' (s'.tasks.getD i default) := by
  have hw : ∀ X : Task, EntryKeeps T' X → EntryKeeps T' ((B.s.tasks.set i X).getD i default) := fun X hX => by
    rw [Workflow.getD_set_self hi]; exact hX
  have hwait : EntryKeeps T' (if HoldPoint T' then { T' with retroHeldTold := [] } else T') := by
    unfold EntryKeeps; split <;> exact ⟨rfl, rfl, Or.inl rfl⟩
  have hbusy : EntryKeeps T' { (if HoldPoint T' then { T' with retroHeldTold := [] } else T') with wait := WaitAgent } := by
    unfold EntryKeeps; split <;> exact ⟨rfl, rfl, Or.inr rfl⟩
  have hverify :
      EntryKeeps T' { (if HoldPoint T' then { T' with retroHeldTold := [] } else T') with state := TaskVerifying } := by
    unfold EntryKeeps; split <;> exact ⟨rfl, rfl, Or.inl rfl⟩
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.tasks = next.tasks :=
    fun ho => by rw [ho.1]
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · rw [hout (h3 hh hc ha)]; exact hw _ ⟨rfl, rfl, Or.inl rfl⟩
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => by rw [hout ho]; exact hw _ hbusy) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => by rw [hout ho]; exact hw _ hverify)
          (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => by rw [hout ho]; exact hw _ hwait) (fun ho => by rw [hout ho]; exact hw _ hwait)
    · rw [hout (h2 hh hc)]; exact hw _ ⟨rfl, rfl, Or.inl rfl⟩
  · rw [hout (h1 hh)]; exact hw _ ⟨rfl, rfl, Or.inl rfl⟩

/-- An entry writes no task but the entered one. -/
theorem entry_others {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect} {startFresh : Bool}
    (h : Entry B i T' mb c reason ended suffix s' effs startFresh) {j : Nat} (hj : i ≠ j) :
    s'.tasks.getD j default = B.s.tasks.getD j default := by
  have hw : ∀ X : Task, (B.s.tasks.set i X).getD j default = B.s.tasks.getD j default := fun _ =>
    Workflow.getD_set_ne hj
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.tasks = next.tasks :=
    fun ho => by rw [ho.1]
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · rw [hout (h3 hh hc ha)]; exact hw _
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => by rw [hout ho]; exact hw _) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => by rw [hout ho]; exact hw _)
          (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => by rw [hout ho]; exact hw _) (fun ho => by rw [hout ho]; exact hw _)
    · rw [hout (h2 hh hc)]; exact hw _
  · rw [hout (h1 hh)]; exact hw _

private def counters (t : Task) : Int64 × Int64 := (t.pass, t.joinAttempt)

private theorem passRecorded_counters (st : Stepping) (j : Nat) :
    counters (SettleFrame.passRecorded st j).1 = counters (st.s.tasks.getD j default) := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

/-- `passAttested` keeps both counters of the task it passes. -/
private theorem passAttested_counters (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length) :
    counters ((passAttested st j).2.s.tasks.getD j default) = counters (st.s.tasks.getD j default) := by
  have hr := passRecorded_counters st j
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  generalize SettleFrame.passRecorded st j = p at hr ⊢
  obtain ⟨t, ch⟩ := p
  dsimp only at hr ⊢
  rw [SettleFrame.passGate_eq]
  have hA : ({ st with s.tasks := putTask st.s.tasks j t } : Stepping).s.tasks.getD j default = t :=
    SettleFrame.getD_set_self hj
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks j t } j
  have hl : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hj
  generalize (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j) = M at hW hl ⊢
  have hMj : SettleFrame.DoneOrSame t (M.2.s.tasks.getD j default) := by rw [← hA]; exact hW.2 j
  have hMp : counters (M.2.s.tasks.getD j default) = counters t := by
    rcases hMj with h | ⟨_, h⟩ <;> rw [h]
  split
  · split
    · unfold waitAttestation
      dsimp only
      split
      · simp only [putTask, (SettleFrame.same_forgetRunningAgent _ _).1, SettleFrame.mootOwed_tasks,
          SettleFrame.getD_set_self hl, hMp, hr]
      · rw [hMp, hr]
    · split
      · simp only [putTask, SettleFrame.getD_set_self hl, hMp, hr]
      · rw [hMp, hr]
  · split
    · simp only [putTask, SettleFrame.getD_set_self hj, hr]
    · rfl

/-- An entry's frame read at an index `j` equal to the frame's: the task there keeps its key. -/
theorem frame_key_at {k j : Nat} {a b : List Task} (h : Rows.Frame k a b) (e : k = j) :
    Rows.key (b.getD j default) = Rows.key (a.getD j default) := by
  subst e
  exact h.2.2

private def attempts (tasks : List Task) : List Int64 := tasks.map (·.joinAttempt)

private theorem attempts_put (tasks : List Task) (i : Nat) (t : Task)
    (h : (tasks.getD i default).joinAttempt = t.joinAttempt) :
    attempts (putTask tasks i t) = attempts tasks := by
  unfold attempts putTask
  rw [List.map_set]
  conv => rhs; rw [← SettleFrame.set_getD_self tasks i, List.map_set]
  rw [h]

private theorem getD_attempt {a b : List Task} (h : attempts b = attempts a) (i : Nat) :
    (b.getD i default).joinAttempt = (a.getD i default).joinAttempt := by
  have h' := congrArg (fun m : List Int64 => m[i]?) h
  simp only [attempts, List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[i]? <;> cases ha : a[i]? <;> simp_all <;> rfl

private theorem holdsStart_attempts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    (reason : String) (h : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).joinAttempt = t.joinAttempt) :
    attempts (holdsStart st t mb c n reason).2.s.tasks = attempts st.s.tasks := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure]
  split
  · unfold holdRetro
    tasks_kept
    all_goals exact attempts_put _ _ _ h
  · split
    · unfold awaitChildren
      tasks_kept
      all_goals exact attempts_put _ _ _ h
    · split
      · exact attempts_put _ _ _ h
      · rfl

private theorem enterReady_attempts (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (n : Notice) (fromAgent : Bool) (failed : FailedInput)
    (h : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).joinAttempt = t.joinAttempt) :
    attempts (enterReady st t step claim mb c reason n fromAgent failed).s.tasks = attempts st.s.tasks := by
  unfold enterReady
  tasks_kept
  all_goals simp only [Rows.takeMerge_tasks]
  all_goals first | rfl | exact attempts_put _ _ _ h

private theorem enter_attempts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hk : Rows.key t = Rows.key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default))
    (ha : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).joinAttempt = t.joinAttempt) :
    attempts (enter st t mb c reason n).s.tasks = attempts st.s.tasks := by
  let pre := clearSignOff (forgetRunningAgent st t.id) t
  have hpre : pre.s.tasks = st.s.tasks := by
    simp only [pre, clearSignOff_tasks, Rows.forgetRunningAgent_tasks]
  have hf := Rows.holdsStart_frame pre t mb c n (reason := reason) (by rw [hpre]; exact hk)
  have hm := holdsStart_attempts pre t mb c n reason (by rw [hpre]; exact ha)
  rw [hpre] at hf hm
  unfold enter
  simp only [Id.run_bind, Id.run_pure]
  generalize hs : holdsStart pre t mb c n reason = p at hf hm
  rw [show holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c n reason = p from hs]
  obtain ⟨holds, st2⟩ := p
  dsimp only at hf hm ⊢
  have hi : taskIndex st2.s.tasks t.id = taskIndex st.s.tasks t.id := hf.taskIndex t.id
  have hself := Rows.taskIndex_getD_self st2.s.tasks t.id
  rw [hi] at hself
  rw [hi]
  split
  · rw [Rows.rememberHeldRetroAgent_tasks]; exact hm
  · refine Eq.trans ?_ hm
    split
    · rw [Rows.tellEnded_tasks]
    · split
      · split
        all_goals
          simp only [Rows.tellEnded_tasks, Rows.waitAgent_tasks, Rows.mootOwed_tasks, hself]
          exact attempts_put _ _ _ rfl
      · have he := enterReady_attempts st2 (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
          (stepAt (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
            (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at»).1
          (claimOf st2.s (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
            (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at»)
          mb c reason n false default (by rw [hself])
        exact he

/-- A move on keeps the count of returns and the line of the task it moves: it writes its place, state and wait, and
its entry keeps the key (`Rows.enter_frame`). -/
theorem moveOn_pass_line (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) :
    counters ((moveOn x j c n w).s.tasks.getD j default) = counters (x.s.tasks.getD j default) ∧
      ((moveOn x j c n w).s.tasks.getD j default).line = (x.s.tasks.getD j default).line := by
  have hp := passAttested_counters x j hj
  have hln := C5Reach.passAttested_line x j hj
  obtain ⟨hF, -⟩ := SettleFrame.passAttested_frame x j
  have hlen : j < (passAttested x j).2.s.tasks.length := by rw [hF.1.length]; exact hj
  have hNP : ((passAttested x j).2.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested x j = p at hp hln hlen hNP ⊢
  obtain ⟨held, st1⟩ := p
  dsimp only at hp hln hlen hNP ⊢
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    generalize hT : st1.s.tasks.getD j default = T at hp hln
    have hM := SettleFrame.same_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hM ⊢
    have hT2 : st2.s.tasks.getD j default = T := by rw [hM.1, hT]
    have hl1 : j < st2.s.tasks.length := by rw [hM.1]; exact hlen
    have hN1 : (st2.s.tasks.map (·.id)).Nodup := by rw [hM.1]; exact hNP
    split
    · rw [(SettleFrame.same_emit _ _).1, (SettleFrame.same_tellEnded _ _).1]
      simp only [putTask, (SettleFrame.same_forgetRunningAgent _ _).1, SettleFrame.getD_set_self hl1]
      exact ⟨hp, hln⟩
    · rw [(SettleFrame.same_emit _ _).1]
      have hN2 : ((putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).map (·.id)).Nodup := by
        rw [putTask, SettleFrame.map_id_set (by rw [hT2])]; exact hN1
      have hl2 : j < (putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).length := by
        simpa [putTask] using hl1
      have hti : taskIndex (putTask st2.s.tasks j { T with «at» := T.«at» + 1 })
          ({ T with «at» := T.«at» + 1 } : Task).id = (j, true) := by
        have := SettleFrame.taskIndex_nodup hN2 hl2
        simp only [putTask, SettleFrame.getD_set_self hl1] at this ⊢
        exact this
      have hk : Rows.key ({ T with «at» := T.«at» + 1 } : Task) =
          Rows.key ((putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).getD
            (taskIndex (putTask st2.s.tasks j { T with «at» := T.«at» + 1 }) ({ T with «at» := T.«at» + 1 } : Task).id).1
            default) := by
        rw [hti]; simp only [putTask, SettleFrame.getD_set_self hl1]
      have hE := Rows.enter_frame { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n hk
      have h3 := frame_key_at hE (congrArg Prod.fst hti)
      have h4 : ((putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).getD j default) = { T with «at» := T.«at» + 1 } := by
        rw [putTask, SettleFrame.getD_set_self hl1]
      split
      · rw [(SettleFrame.same_tellEnded _ _).1, SettleAttest.waitAttestation_setTasks,
          SettleFrame.getD_set_self hl2, h4]
        exact ⟨hp, hln⟩
      have hAttempts := enter_attempts { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n hk (by rw [hti, h4])
      have hAttempt := getD_attempt hAttempts j
      have hpass : ((enter { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
          { T with «at» := T.«at» + 1 } false c "" n).s.tasks.getD j default).pass = T.pass := by
        have h5 := congrArg (fun k : String × Int64 × Int64 × List LineStep => k.2.2.1) h3
        simp only [Rows.key] at h5
        rw [h5]
        show ((putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).getD j default).pass = T.pass
        rw [h4]
      have hline : ((enter { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
          { T with «at» := T.«at» + 1 } false c "" n).s.tasks.getD j default).line = T.line := by
        have h5 := congrArg (fun k : String × Int64 × Int64 × List LineStep => k.2.2.2) h3
        simp only [Rows.key] at h5
        rw [h5]
        show ((putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).getD j default).line = T.line
        rw [h4]
      have hBoth : counters ((enter { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
          { T with «at» := T.«at» + 1 } false c "" n).s.tasks.getD j default) = counters T := by
        unfold counters
        rw [hpass, hAttempt, h4]
      exact ⟨hBoth.trans hp, hline.trans hln⟩
  · simp only [↓reduceIte]
    split
    · rw [(SettleFrame.same_emit _ _).1]; exact ⟨hp, hln⟩
    · exact ⟨hp, hln⟩

private def JoinedAfter (a x : Stepping) (id : String) : Prop :=
  ∃ f ∈ x.effects.drop a.effects.length, f.kind = EffectJoin ∧ f.join.task = id

private theorem JoinedAfter.append {a x y : Stepping} {l : List Effect} {id : String}
    (h : JoinedAfter a x id) (hl : a.effects.length ≤ x.effects.length) (he : y.effects = x.effects ++ l) :
    JoinedAfter a y id := by
  obtain ⟨f, hf, hk, ht⟩ := h
  exact ⟨f, by rw [he, List.drop_append_of_le_length hl]; exact List.mem_append_left _ hf, hk, ht⟩

private theorem JoinedAfter.new {a x y : Stepping} {l : List Effect} {f : Effect}
    (hl : a.effects.length ≤ x.effects.length) (he : y.effects = x.effects ++ l)
    (hf : f ∈ l) (hk : f.kind = EffectJoin) : JoinedAfter a y f.join.task :=
  ⟨f, by rw [he, List.drop_append_of_le_length hl]; exact List.mem_append_right _ hf, hk, rfl⟩

/-- A settle preserves an implementing task's line and pass minus join attempt. A change in its pass
has a join of that task among the effects emitted by this settle. -/
def PassLine (a x : Stepping) : Prop :=
  a.effects.length ≤ x.effects.length ∧ x.s.tasks.map (·.id) = a.s.tasks.map (·.id) ∧
    ∀ j, implements (a.s.tasks.getD j default) = true →
      (x.s.tasks.getD j default).pass - (x.s.tasks.getD j default).joinAttempt =
        (a.s.tasks.getD j default).pass - (a.s.tasks.getD j default).joinAttempt ∧
      (x.s.tasks.getD j default).line = (a.s.tasks.getD j default).line ∧
      ((x.s.tasks.getD j default).pass = (a.s.tasks.getD j default).pass ∨
        JoinedAfter a x (a.s.tasks.getD j default).id)

private theorem PassLine.kept {a x y : Stepping} (h : PassLine a x)
    (hf : SettleFrame.Keep x y)
    (hk : ∀ j, counters (y.s.tasks.getD j default) = counters (x.s.tasks.getD j default) ∧
      (y.s.tasks.getD j default).line = (x.s.tasks.getD j default).line) : PassLine a y := by
  obtain ⟨-, -, hi, l, he⟩ := hf
  refine ⟨by rw [he, List.length_append]; exact Nat.le_trans h.1 (Nat.le_add_right _ _), hi.trans h.2.1, ?_⟩
  intro j himp
  obtain ⟨hc, hline⟩ := hk j
  have hp := congrArg Prod.fst hc
  have hj := congrArg Prod.snd hc
  change (y.s.tasks.getD j default).pass = (x.s.tasks.getD j default).pass at hp
  change (y.s.tasks.getD j default).joinAttempt = (x.s.tasks.getD j default).joinAttempt at hj
  obtain ⟨hDiff, hl, hJoin⟩ := h.2.2 j himp
  refine ⟨by rw [hp, hj, hDiff], hline.trans hl, hJoin.imp hp.trans (fun hJ => hJ.append h.1 he)⟩

theorem PassLine.of_done {a x y : Stepping} (h : PassLine a x) (hd : SettleFrame.Whole x y) :
    PassLine a y := by
  apply h.kept hd.1
  intro j
  rcases hd.2 j with e | ⟨-, e⟩ <;> rw [e] <;> exact ⟨rfl, rfl⟩

theorem PassLine.moveOn {a x : Stepping} (h : PassLine a x) {ti : Nat} (c : Handoff) (n : Notice) (w : StepRecord)
    (hti : ti < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) : PassLine a (moveOn x ti c n w) := by
  have hFrame := (SettleFrame.moveOn_frame x ti c n w hti hN).1
  apply h.kept hFrame.1
  intro j
  by_cases hj : j = ti
  · subst hj
    exact moveOn_pass_line x j c n w hti hN
  · rcases hFrame.2 j hj with e | ⟨-, e⟩ <;> rw [e] <;> exact ⟨rfl, rfl⟩

theorem PassLine.acceptedMove {a x : Stepping} (h : PassLine a x) (p : Phase) (t : Task) (k : Nat) :
    PassLine a (acceptedMove p t k x) := by
  have hMap : (acceptedMove p t k x).effects.map unaccepted = x.effects.map unaccepted := by
    rw [acceptedMove_effects]
    unfold acceptedEffects
    split
    · exact markAccepted_unaccepted _ _ _ _
    · rfl
  have hLen : (acceptedMove p t k x).effects.length = x.effects.length := by
    simpa using congrArg List.length hMap
  refine ⟨by rw [hLen]; exact h.1, by rw [acceptedMove_s]; exact h.2.1, ?_⟩
  intro j hi
  rw [acceptedMove_s]
  obtain ⟨hDiff, hLine, hJoin⟩ := h.2.2 j hi
  refine ⟨hDiff, hLine, hJoin.imp id ?_⟩
  rintro ⟨f, hf, hk, ht⟩
  have hm : unaccepted f ∈ ((acceptedMove p t k x).effects.drop a.effects.length).map unaccepted := by
    rw [List.map_drop, hMap, ← List.map_drop]
    exact List.mem_map_of_mem hf
  obtain ⟨g, hg, hgf⟩ := List.mem_map.mp hm
  exact ⟨g, hg, (congrArg Effect.kind hgf).trans hk, (congrArg (fun f : Effect => f.join.task) hgf).trans ht⟩

private theorem counter_gap_rejoin (pass attempt : Int64) :
    pass + 1 - (attempt + 1) = pass - attempt := by
  rw [Int64.sub_eq_iff_eq_add, ← Int64.add_assoc, Int64.sub_add_cancel]

theorem PassLine.rejoin {a x : Stepping} (h : PassLine a x) (ti : Nat) (c : Bool := false) :
    PassLine a (rejoinAttester x ti c) := by
  have hfr := SettleFrame.rejoin_frame x ti c
  rcases hfr.2 with heq | ⟨-, -, -, -, hwv⟩ | ⟨hok, hv, -, l, he, f, hf, hk, ht⟩
  · rw [heq]; exact h
  · apply h.kept hfr.1.1
    intro j
    by_cases hj : j = ti
    · subst hj
      rw [hwv]
      exact ⟨rfl, rfl⟩
    · rcases hfr.1.2 j hj with e | ⟨-, e⟩ <;> rw [e] <;> exact ⟨rfl, rfl⟩
  refine ⟨by rw [he, List.length_append]; exact Nat.le_trans h.1 (Nat.le_add_right _ _),
    hfr.1.1.2.2.1.trans h.2.1, ?_⟩
  intro j hi
  obtain ⟨hDiff, hLine, hJoin⟩ := h.2.2 j hi
  by_cases hj : j = ti
  · subst hj
    have ha : j < a.s.tasks.length := by
      by_cases hIn : j < a.s.tasks.length
      · exact hIn
      · have hd : a.s.tasks.getD j default = default := by
          simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_lt hIn)]
        simp [hd, implements] at hi
    have hx : j < x.s.tasks.length := by rw [SettleFrame.length_of_ids h.2.1]; exact ha
    rw [(SettleAttest.rejoin_exact_at x j hx hok hv c).1]
    refine ⟨(counter_gap_rejoin _ _).trans hDiff, hLine, Or.inr ?_⟩
    have hId := SettleFrame.getD_id h.2.1 j
    rw [← hId, ← ht]
    exact JoinedAfter.new h.1 he hf hk
  · have hOld := hJoin.imp id (fun hJ => hJ.append h.1 he)
    rcases hfr.1.2 j hj with e | ⟨-, e⟩ <;> rw [e] <;> exact ⟨hDiff, hLine, hOld⟩

/-- Ordinary advances keep both counters; each ready listed-input rejoin increases both and emits a join. -/
theorem settle_keeps_passLine (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    PassLine st (settleAttestations st) :=
  SettleRepeat.settle_from_of (fun x => (x.s.tasks.map (·.id)).Nodup)
    (fun x hx => by rw [(SettleFrame.settled_pass x hx).2.2.1]; exact hx)
    (fun x hx => by rw [SignOffRest.settleSignOffs_ids x hx]; exact hx)
    PassLine
    (fun a x hx hr => SignOffRest.settlePass_of (PassLine a)
      (fun y hy => hy.of_done (SettleFrame.whole_finishAttested y))
      (fun y ti c hy _ => hy.rejoin ti c)
      (fun y ti c n w hy hti hNy _ _ _ => hy.moveOn c n w hti hNy)
      (fun y p t k hy => hy.acceptedMove p t k) x hx hr)
    (fun a x hx hr => SignOffRest.settleSignOffs_signed (PassLine a)
      (fun b ti _ hb hlt hNb _ _ => (hb.moveOn _ _ _ hlt hNb).acceptedMove _ _ _) x hx hr)
    st st hN ⟨Nat.le_refl _, rfl, fun _ _ => ⟨rfl, rfl, Or.inl rfl⟩⟩

/-- An implementing task's settle may reach a listed rejoin after its sign-off advance. The pass
and attempt change together, and the pass holds when the settle emits no join for that task. -/
theorem settle_keeps_pass (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (j : Nat)
    (himp : implements (st.s.tasks.getD j default) = true)
    (_hw : (st.s.tasks.getD j default).wait ≠ WaitAttestation) :
    let before := st.s.tasks.getD j default
    let after := (settleAttestations st).s.tasks.getD j default
    after.pass - after.joinAttempt = before.pass - before.joinAttempt ∧
      ((¬ ∃ f ∈ (settleAttestations st).effects.drop st.effects.length,
        f.kind = EffectJoin ∧ f.join.task = before.id) → after.pass = before.pass) := by
  obtain ⟨hDiff, -, hJoin⟩ := (settle_keeps_passLine st hN).2.2 j himp
  exact ⟨hDiff, fun hn => hJoin.resolve_right hn⟩

private def signedListedRetry (ready failed : Bool) : Stepping :=
  let impl : LineStep := { default with phase := Implementing, role := Implementer, implements := true }
  let accept : LineStep := { default with phase := Accepting, role := Architect, owner := true }
  let test : LineStep := { default with phase := Testing, role := Tester, attests := true }
  let a : Task := { default with id := "a", line := [impl, accept, test], «at» := 2, state := TaskRunning,
    passedHead := "own", attestationTargets := some ["b"] }
  let b : Task := { default with id := "b", line := [impl], «at» := 1, state := TaskDone,
    passedHead := if ready then "repaired" else "" }
  let row : Row := { default with task := "a", place := 2, role := Architect, completed := 150 }
  let run : Run := { default with task := "a", place := 3, role := Tester, entry := 1 }
  let failure : Attestation := { default with task := "b", attester := "a", position := 3, entry := 1,
    verdict := VerdictFail }
  { default with s := { default with issue := "LEG-7", attests := true, tasks := [a, b], rows := [row], runs := [run],
    evidence := if failed then [failure] else [] }, «at» := 300 }

/-- The Go probe's signed-off task starts without a wait. One settle can still join its ready listed
retry at its current step. The other cases keep its pass at zero. -/
theorem signed_listed_retry_controls :
    let st := signedListedRetry true true
    let after := settleAttestations st
    let beforeTask := st.s.tasks.getD 0 default
    let afterTask := after.s.tasks.getD 0 default
    (st.s.tasks.map (·.id)).Nodup ∧ implements beforeTask = true ∧ beforeTask.wait ≠ WaitAttestation ∧
      beforeTask.pass = 0 ∧ beforeTask.joinAttempt = 0 ∧
      afterTask.pass = 1 ∧ afterTask.joinAttempt = 1 ∧ afterTask.wait = WaitJoin ∧
      after.effects.any (fun f => f.kind == EffectJoin && f.join.task == "a" && f.join.place == 3) = true ∧
      ((settleAttestations (signedListedRetry false true)).s.tasks.getD 0 default).pass = 0 ∧
      ((settleAttestations (signedListedRetry true false)).s.tasks.getD 0 default).pass = 0 := by
  decide +kernel

/-! ## Where the revoke meets the attestation wait

`waitAttestation` withdraws the starts still owed at the waiting task's place and role (LEGION, 2026-12-16 17:05Z),
and the revoke makes the attester wait before it enters each revoked input at its last implementation step. Together:
the attester keeps no start owed at its place and role, and each revoked input's start is owed at its implementation
step, or held there. -/

/-- The revoked input `X` as the step leaves it, `Y` in the state `s`: the same id and line, at `X`'s last
implementation step, running or waiting for its children, and its start owed there (`OwedAt`) or held, in a wait for
its agent (R7's held start) or for its children. -/
def Started (X : Task) (s : State) (Y : Task) : Prop :=
  Y.id = X.id ∧ Y.line = X.line ∧ Y.«at» = lastImplementation X ∧
    (Y.state = TaskRunning ∨ Y.state = TaskAwaitingChildren) ∧
    (OwedAt s Y ∨ Y.wait = WaitAgent ∨ Y.state = TaskAwaitingChildren) ∧ waitsAtMergeGate Y = false

/-- A started input runs or waits for its children, so its steps have not passed: a later return skips it. -/
theorem Started.not_revocable {X Y : Task} {s : State} (h : Started X s Y) : revocable Y = false := by
  have hp : stepsPassed Y = false := by
    unfold stepsPassed
    rcases h.2.2.2.1 with hs | hs <;> rw [hs] <;> decide
  simp [revocable, inputPassed, hp, h.2.2.2.2.2]

theorem Started.owed {X Y : Task} {s s' : State} (h : Started X s Y) (ho : OwedAt s' Y ↔ OwedAt s Y) :
    Started X s' Y :=
  ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.1, h.2.2.2.2.1.imp_left ho.2, h.2.2.2.2.2⟩

/-- A retro hold applies only where `heldBefore` holds the task: at its retro, or at a merge beside no retro. -/
theorem retroHold_held {s : State} {t : Task} (h : (retroHoldOf s t).2 = true) : (heldBefore t).2 = true := by
  unfold retroHoldOf at h
  revert h
  generalize heldBefore t = p
  obtain ⟨before, at_⟩ := p
  cases at_ <;> simp

/-- A task's leaving of its place (`leftFrom`, LEGION 2026-12-19 04:37:14Z) withdraws only that task's starts: every
other task is owed as before. -/
theorem owedAt_leftFrom_other (q : Stepping) (X : Task) (d : Int64) (u : Task) (hu : u.id ≠ X.id) :
    OwedAt (leftFrom q X d).s u ↔ OwedAt q.s u := by
  unfold leftFrom
  split
  · rw [mootOwed_eq]
    unfold OwedAt
    constructor
    · rintro ⟨o, ho, h1, h2, h3⟩
      exact ⟨o, (List.mem_filter.1 ho).1, h1, h2, h3⟩
    · rintro ⟨o, ho, h1, h2, h3⟩
      refine ⟨o, List.mem_filter.2 ⟨ho, ?_⟩, h1, h2, h3⟩
      have hb : (o.task == X.id) = false := by rw [h1]; exact beq_false_of_ne hu
      simp [hb]
  · exact Iff.rfl

/-- An entry changes the owed starts of the entered task alone: every other task is owed at its place and role as
before. -/
theorem entry_owedAt_other {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (u : Task) (hu : u.id ≠ T'.id) :
    OwedAt s' u ↔ OwedAt B.s u := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.owed = next.owed :=
    fun ho => by rw [ho.1]
  have hm : ∀ o : Owed, (o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).1.role) = true →
      o.task = T'.id := fun o ho => by simp only [Bool.and_eq_true, beq_iff_eq] at ho; exact ho.1.1
  have same : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → next.owed = B.s.owed → (OwedAt s' u ↔ OwedAt B.s u) :=
    fun ho hn => StartAgentRelease.owed_same ((hout ho).trans hn) u
  have filt : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect}
      (extra : List Owed), (∀ o ∈ extra, o.task = T'.id) → EntryOutput next last ra pre suf s' effs →
      next.owed = B.s.owed.filter (fun o =>
        !(o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).1.role)) ++ extra →
      (OwedAt s' u ↔ OwedAt B.s u) :=
    fun extra hx ho hn => StartAgentRelease.owed_filter _ hm extra hx ((hout ho).trans hn) u hu
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact same (h3 hh hc ha) rfl
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => filt [] (by simp) ho (List.append_nil _).symm) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht))
          (fun ho => filt [] (by simp) ho (List.append_nil _).symm) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => filt [] (by simp) ho (List.append_nil _).symm)
          (fun ho => filt _ (fun o ho' => by rw [List.mem_singleton.1 ho']) ho rfl)
    · exact same (h2 hh hc) rfl
  · exact same (h1 hh) rfl

/-- An entry at a step that is no hold point, no acceptance and no merge leaves the entered task with its id, line and
place, in its state or waiting for its children, and its start owed there (the ready case, `OwedAt`) or held, waiting
for its agent or for its children. -/
theorem entry_started {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hi : i < B.s.tasks.length) (hhp : ¬ HoldPoint T')
    (hacc : (stepAt T' T'.«at»).1.phase ≠ Accepting) (hmer : (stepAt T' T'.«at»).1.phase ≠ Merging)
    (hgate : waitsAtMergeGate T' = false) :
    (s'.tasks.getD i default).id = T'.id ∧ (s'.tasks.getD i default).line = T'.line ∧
      (s'.tasks.getD i default).«at» = T'.«at» ∧
      ((s'.tasks.getD i default).state = T'.state ∨ (s'.tasks.getD i default).state = TaskAwaitingChildren) ∧
      (OwedAt s' (s'.tasks.getD i default) ∨ (s'.tasks.getD i default).wait = WaitAgent ∨
        (s'.tasks.getD i default).state = TaskAwaitingChildren) ∧
      waitsAtMergeGate (s'.tasks.getD i default) = false := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.owed = next.owed :=
    fun ho => by rw [ho.1]
  have hget : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect} (X : Task),
      EntryOutput next last ra pre suf s' effs → next.tasks = B.s.tasks.set i X → s'.tasks.getD i default = X :=
    fun X ho hn => by
      rw [ho.1]
      exact (congrArg (fun l : List Task => l.getD i default) hn).trans (Workflow.getD_set_self hi)
  have hw : (if HoldPoint T' then { T' with retroHeldTold := [] } else T') = T' := ite_eq_right hhp
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  have hh : (retroHoldOf B.s T').2 = false := by
    cases hr : (retroHoldOf B.s T').2
    · rfl
    · exact absurd ((heldBefore_iff_holdPoint T').1 (retroHold_held hr)) hhp
  cases hc : childrenHold B T' ended.phase
  · refine by_prop (h4 hh hc hacc)
      (fun hb => And.intro (h5 hh hc hacc hb) (And.intro (h6 hh hc hacc hb) (h7 hh hc hacc hb)))
      (fun ho => ?_) (fun hr => ?_)
    · rw [hget _ ho rfl, hw]
      exact ⟨rfl, rfl, rfl, Or.inl rfl, Or.inr (Or.inl rfl), by simp [waitsAtMergeGate, WaitAgent, WaitAttestation]⟩
    · obtain ⟨i5, i6, i7⟩ := hr
      refine by_bool (fun ht => And.intro ht (i5 ht)) (fun ht => And.intro (i6 ht) (i7 ht)) (fun hq => ?_)
        (fun hr => ?_)
      · exact absurd hq.1 (by simp [hmer])
      · obtain ⟨j6, j7⟩ := hr
        refine by_bool (fun ht => And.intro ht (j6 ht)) j7 (fun hq => ?_) (fun ho => ?_)
        · exact absurd hq.1 (by simp [hmer])
        · rw [hget _ ho rfl, hw]
          refine ⟨rfl, rfl, rfl, Or.inl rfl, Or.inl ?_, hgate⟩
          unfold OwedAt
          rw [hout ho]
          exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl, rfl⟩
  · rw [hget _ (h2 hh hc) rfl]
    exact ⟨rfl, rfl, rfl, Or.inr rfl, Or.inr (Or.inr rfl),
      by simp [waitsAtMergeGate, WaitAwaitingChildren, WaitAttestation]⟩

/-- The attestation wait of a task that did not wait for it already leaves it owed no start at its place and role. -/
theorem waitAttestation_owed (st : Stepping) (ti : Nat)
    (hw : (st.s.tasks.getD ti default).wait ≠ WaitAttestation) :
    ¬ OwedAt (waitAttestation st ti).s (st.s.tasks.getD ti default) := by
  obtain ⟨ra, h⟩ := waitAttestation_spec st ti
  have hw' : ((st.s.tasks.getD ti default).wait != WaitAttestation) = true := by simpa using hw
  rw [ite_eq_left hw'] at h
  rw [h]
  unfold OwedAt
  rintro ⟨o, ho, h1, h2, h3⟩
  have hm : waitMatch (st.s.tasks.getD ti default) o = true := by
    simp only [waitMatch, Bool.and_eq_true, beq_iff_eq]
    exact ⟨⟨h1, h2⟩, h3⟩
  have hk : (!waitMatch (st.s.tasks.getD ti default) o) = true := (List.mem_filter.1 ho).2
  rw [hm] at hk
  exact absurd hk (by decide)

/-- What a revoke keeps, from the wait's stepping `W` of the attester `T`, once the inputs `done` returned: the tasks'
ids; each task as the wait left it, or started as a revoked input; each revocable input of `done` with an
implementation step started; and, where `T` did not wait for its attestation before, no start owed to `T` at its place
and role. -/
def RevokeInv (st W : Stepping) (T : Task) (done : List String) (q : Stepping) : Prop :=
  q.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
  (∀ j, q.s.tasks.getD j default = W.s.tasks.getD j default ∨
    Started (W.s.tasks.getD j default) q.s (q.s.tasks.getD j default)) ∧
  (∀ id ∈ done, revocable (W.s.tasks.getD (taskIndex st.s.tasks id).1 default) = true →
    lastImplementation (W.s.tasks.getD (taskIndex st.s.tasks id).1 default) ≠ 0 →
    Started (W.s.tasks.getD (taskIndex st.s.tasks id).1 default) q.s
      (q.s.tasks.getD (taskIndex st.s.tasks id).1 default)) ∧
  (T.wait ≠ WaitAttestation → ¬ OwedAt q.s T)

/-- Before any input returns: the wait, then the tells of the failed inputs' heads. -/
theorem revokeInv_base (st : Stepping) (ti : Nat) (l : List String) :
    RevokeInv st (waitAttestation st ti) (st.s.tasks.getD ti default) []
      (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) l) := by
  obtain ⟨⟨told, L, hFs⟩, -⟩ := failedTells_state (waitAttestation st ti) (st.s.tasks.getD ti default) l
  obtain ⟨-, -, -, -, hWt, -⟩ := waitAttestation_withdraws st ti
  refine ⟨?_, fun j => Or.inl (by rw [hFs]), fun id hid => absurd hid List.not_mem_nil, fun hw => ?_⟩
  · rw [hFs]
    show (waitAttestation st ti).s.tasks.map (·.id) = _
    rw [hWt]
    exact Workflow.map_id_set rfl
  · rw [hFs]
    exact waitAttestation_owed st ti hw

/-- One input's return keeps what the revoke keeps. -/
theorem revokeInv_step {st W q : Stepping} {T : Task} {ti : Nat} {done : List String} {a : String} {row : Row}
    {c : Handoff} (hN : (st.s.tasks.map (·.id)).Nodup) (hsteps : ∀ u ∈ st.s.tasks, Rows.ImplementsAtSteps u)
    (hlen : ∀ u ∈ st.s.tasks, u.line.length < 2 ^ 62) (hti : ti < st.s.tasks.length)
    (hT : st.s.tasks.getD ti default = T) (himp : implements T = false)
    (hWt : W.s.tasks = st.s.tasks.set ti { T with wait := WaitAttestation })
    (ha : a ∈ st.s.tasks.map (·.id)) (hdone : ∀ id ∈ done, id ∈ st.s.tasks.map (·.id))
    (hq : RevokeInv st W T done q) :
    RevokeInv st W T (done ++ [a]) (returnInputStep q T row c a) := by
  obtain ⟨hids, hall, hdone', hT0⟩ := hq
  have hNq : (q.s.tasks.map (·.id)).Nodup := hids ▸ hN
  have hlq : q.s.tasks.length = st.s.tasks.length := by simpa using congrArg List.length hids
  have hWl : W.s.tasks.length = st.s.tasks.length := by rw [hWt, List.length_set]
  have hdist : ∀ j k, j < q.s.tasks.length → k < q.s.tasks.length → j ≠ k →
      (q.s.tasks.getD j default).id ≠ (q.s.tasks.getD k default).id := by
    intro j k hj hk hne heq
    have h1 := C5Frames.taskIndex_nodup hNq hj
    have h2 := C5Frames.taskIndex_nodup hNq hk
    rw [heq, h2] at h1
    exact hne (Prod.mk.inj h1).1.symm
  have hk' : (taskIndex q.s.tasks a).1 = (taskIndex st.s.tasks a).1 := by rw [taskIndex_of_ids a hids]
  have hidxlt : ∀ id ∈ st.s.tasks.map (·.id), (taskIndex st.s.tasks id).1 < q.s.tasks.length := fun id hm =>
    hlq ▸ (Rows.taskIndex_mem hm).1
  by_cases hc : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks a).1 default) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks a).1 default) == 0) = true
  · rw [returnInputStep_skipped q T row c a hc]
    refine ⟨hids, hall, fun id hid hr hl => ?_, hT0⟩
    rcases List.mem_append.1 hid with hid | hid
    · exact hdone' id hid hr hl
    · rw [List.mem_singleton] at hid
      subst hid
      rcases hall (taskIndex st.s.tasks id).1 with he | hs
      · rw [hk', he, hr] at hc
        have h0 : (lastImplementation (W.s.tasks.getD (taskIndex st.s.tasks id).1 default) == 0) = true := by
          simpa only [Bool.not_true, Bool.false_or] using hc
        exact absurd (beq_iff_eq.1 h0) hl
      · exact hs
  have hc' : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks a).1 default) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks a).1 default) == 0) = false := by simpa using hc
  have hlt : (taskIndex q.s.tasks a).1 < q.s.tasks.length := index_lt_of_kept hc
  have hqk : q.s.tasks.getD (taskIndex q.s.tasks a).1 default =
      W.s.tasks.getD (taskIndex q.s.tasks a).1 default := by
    rcases hall (taskIndex q.s.tasks a).1 with he | hs
    · exact he
    · exfalso
      apply hc
      rw [hs.not_revocable]
      rfl
  have hrl : revocable (W.s.tasks.getD (taskIndex q.s.tasks a).1 default) = true ∧
      lastImplementation (W.s.tasks.getD (taskIndex q.s.tasks a).1 default) ≠ 0 := by
    rw [hqk] at hc'
    simpa using hc'
  have h0 : lastImplementation { T with wait := WaitAttestation } = 0 :=
    (lastImplementation_line (a := { T with wait := WaitAttestation }) (b := T) rfl).trans
      (lastImplementation_of_implements himp)
  have hkti : (taskIndex q.s.tasks a).1 ≠ ti := by
    intro he
    have h2 := hrl.2
    rw [he, hWt, Workflow.getD_set_self hti, h0] at h2
    exact h2 rfl
  have hXst : W.s.tasks.getD (taskIndex q.s.tasks a).1 default =
      st.s.tasks.getD (taskIndex q.s.tasks a).1 default := by
    rw [hWt]
    exact Workflow.getD_set_ne (Ne.symm hkti)
  have hXmem : W.s.tasks.getD (taskIndex q.s.tasks a).1 default ∈ st.s.tasks := by
    rw [hXst]
    exact Rows.getD_mem (hlq ▸ hlt)
  obtain ⟨-, himpX⟩ := (Rows.lastImplementation_spec _ (hlen _ hXmem)).1 hrl.2
  obtain ⟨hA, hR, hM⟩ := hsteps _ hXmem _ (Rows.mem_of_stepAt himpX) himpX
  have hmoved : returnedInput q.s a = { W.s.tasks.getD (taskIndex q.s.tasks a).1 default with
      «at» := lastImplementation (W.s.tasks.getD (taskIndex q.s.tasks a).1 default), state := TaskRunning,
      wait := "", pass := (W.s.tasks.getD (taskIndex q.s.tasks a).1 default).pass + 1, endedUnmerged := false } := by
    unfold returnedInput
    dsimp only
    rw [hqk]
  have hstepm : stepAt (returnedInput q.s a) (returnedInput q.s a).«at» =
      stepAt (W.s.tasks.getD (taskIndex q.s.tasks a).1 default)
        (lastImplementation (W.s.tasks.getD (taskIndex q.s.tasks a).1 default)) := by
    rw [hmoved]
    rfl
  have hhp : ¬ HoldPoint (returnedInput q.s a) := by
    unfold HoldPoint
    rw [hstepm]
    rintro (h | ⟨h, -⟩)
    · exact hR h
    · exact hM h
  have hids' := C5Reach.ids_returnInputStep q T row c a
    (by show a ∈ q.s.tasks.map (·.id); rw [hids]; exact ha) hNq
  rw [returnInputStep_moved q T row c a hc'] at hids' ⊢
  dsimp only at hids' ⊢
  -- the input leaves its place first (`leftFrom`): the tasks as they were, another task owed as before
  generalize hL : leftFrom q (q.s.tasks.getD (taskIndex q.s.tasks a).1 default)
    (lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks a).1 default)) = L at hids' ⊢
  have hLt : L.s.tasks = q.s.tasks := by rw [← hL]; exact C5Reach.leftFrom_tasks _ _ _
  have hLo : ∀ u : Task, u.id ≠ (q.s.tasks.getD (taskIndex q.s.tasks a).1 default).id →
      (OwedAt L.s u ↔ OwedAt q.s u) := fun u hu => by rw [← hL]; exact owedAt_leftFrom_other _ _ _ u hu
  have hltL : (taskIndex q.s.tasks a).1 < L.s.tasks.length := by rw [hLt]; exact hlt
  have hti' : (taskIndex L.s.tasks (returnedInput q.s a).id).1 = (taskIndex q.s.tasks a).1 := by
    rw [hLt]
    show (taskIndex q.s.tasks (q.s.tasks.getD (taskIndex q.s.tasks a).1 default).id).1 = _
    rw [C5Frames.taskIndex_nodup hNq hlt]
  have hEn : Entry L (taskIndex q.s.tasks a).1 (returnedInput q.s a) true c "" default []
      (enter { L with s.tasks := putTask L.s.tasks (taskIndex q.s.tasks a).1 (returnedInput q.s a) }
        (returnedInput q.s a) true c "" default).s
      (enter { L with s.tasks := putTask L.s.tasks (taskIndex q.s.tasks a).1 (returnedInput q.s a) }
        (returnedInput q.s a) true c "" default).effects :=
    (enters (B := L) (i := (taskIndex q.s.tasks a).1) (T' := returnedInput q.s a) (by rw [hLt]; rfl) hti' hltL true c ""
      default).2.2.2
  have hS := entry_started hEn hltL hhp (by rw [hstepm]; exact hA) (by rw [hstepm]; exact hM)
    (by simp [returnedInput, waitsAtMergeGate, WaitAttestation])
  have hO := fun j (hj : (taskIndex q.s.tasks a).1 ≠ j) => entry_others hEn hj
  have hOw := entry_owedAt_other hEn
  generalize enter { L with s.tasks := putTask L.s.tasks (taskIndex q.s.tasks a).1 (returnedInput q.s a) }
    (returnedInput q.s a) true c "" default = E at hEn hS hO hOw hids' ⊢
  obtain ⟨ws, hws⟩ := markAgentWait_eq
    { E with effects := (oweFailedFrom E.effects L.effects.length a (returnWhy q.s T row a)) }
    L.effects.length a (returnWhy q.s T row a)
  rw [hws] at hids' ⊢
  have hmid : (returnedInput q.s a).id = (q.s.tasks.getD (taskIndex q.s.tasks a).1 default).id := rfl
  have hYk : Started (W.s.tasks.getD (taskIndex q.s.tasks a).1 default) { E.s with agentWaiters := ws }
      (E.s.tasks.getD (taskIndex q.s.tasks a).1 default) := by
    obtain ⟨s1, s2, s3, s4, s5, s6⟩ := hS
    refine ⟨s1.trans (by rw [hmoved]), s2.trans (by rw [hmoved]), s3.trans (by rw [hmoved]), ?_, s5, s6⟩
    rcases s4 with h | h
    · exact Or.inl (h.trans (by rw [hmoved]))
    · exact Or.inr h
  have htransport : ∀ j, j < q.s.tasks.length → j ≠ (taskIndex q.s.tasks a).1 →
      ∀ X, Started X q.s (q.s.tasks.getD j default) →
      Started X { E.s with agentWaiters := ws } (E.s.tasks.getD j default) := by
    intro j hj hne X hX
    rw [hO j (Ne.symm hne), hLt]
    exact hX.owed ((hOw _ (by rw [hmid]; exact hdist j _ hj hlt hne)).trans (hLo _ (hdist j _ hj hlt hne)))
  refine ⟨hids'.trans hids, fun j => ?_, fun id hid hr hl => ?_, fun hw ho => ?_⟩
  · by_cases hj : j = (taskIndex q.s.tasks a).1
    · subst hj
      exact Or.inr hYk
    by_cases hjl : j < q.s.tasks.length
    · rcases hall j with he | hs
      · left
        rw [hO j (Ne.symm hj), hLt]
        exact he
      · exact Or.inr (htransport j hjl hj _ hs)
    · left
      rw [hO j (Ne.symm hj), hLt, List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none,
        List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
  · rcases List.mem_append.1 hid with hid | hid
    · have hd := hdone' id hid hr hl
      by_cases hki : (taskIndex st.s.tasks id).1 = (taskIndex q.s.tasks a).1
      · rw [hki] at hd
        have := hd.not_revocable
        rw [hqk] at this
        rw [this] at hrl
        exact absurd hrl.1 (by decide)
      · exact htransport _ (hidxlt id (hdone id hid)) hki _ hd
    · rw [List.mem_singleton] at hid
      subst hid
      rw [← hk']
      exact hYk
  · have hTid : T.id ≠ (returnedInput q.s a).id := by
      rw [hmid, ← hT, ← getD_id_of_map hids ti]
      exact hdist ti _ (hlq ▸ hti) hlt (Ne.symm hkti)
    exact hT0 hw ((hLo T hTid).1 ((hOw T hTid).1 ho))

/-- Entering the attestation wait leaves no start owed at the attester's place and role. When no task verifies,
each revocable failed input with an implementation step starts there (`Started`). -/
theorem returnAttested_meets (st : Stepping) (ti : Nat) (c : Handoff) (hC : Rows.Contract st.s)
    (hti : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) :
    ((st.s.tasks.getD ti default).wait ≠ WaitAttestation →
      ¬ OwedAt (returnAttested st ti c).2.s (st.s.tasks.getD ti default)) ∧
    (aTaskVerifies st.s.tasks = false → ∀ id ∈ failedFor st ti,
      revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) = true →
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ≠ 0 →
      Started (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) (returnAttested st ti c).2.s
        ((returnAttested st ti c).2.s.tasks.getD (taskIndex st.s.tasks id).1 default)) := by
  by_cases hv : aTaskVerifies st.s.tasks = true
  · refine ⟨fun hw => ?_, fun hn => by simp [hv] at hn⟩
    rw [returnAttested_held_trace st ti c ha himp hin hf hv]
    refine holdInputs_inv (fun q => ¬ OwedAt q.s (st.s.tasks.getD ti default)) ?_ _ _
      ((revokeInv_base st ti (toldFor st ti)).2.2.2 hw)
    intro q j hq
    rcases waitVerifying_cases q j with he | ⟨-, he⟩ <;> rw [he] <;> exact hq
  have hv := Bool.of_not_eq_true hv
  obtain ⟨hN, hsteps, hlen⟩ := hC
  obtain ⟨-, -, -, -, hWt, -⟩ := waitAttestation_withdraws st ti
  have hfound := failedInputs_found (s := st.s) (place := (st.s.tasks.getD ti default).«at»)
    (entry := (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) himp
  have key := Rows.forIn_prefix (failedFor st ti)
    (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti))
    (fun id p => pure (ForInStep.yield (returnInputStep p (st.s.tasks.getD ti default)
      (rowAt st.s.rows (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role) c id)))
    (RevokeInv st (waitAttestation st ti) (st.s.tasks.getD ti default)) (revokeInv_base st ti _)
    (fun done a rest b hl hb => ⟨_, rfl, revokeInv_step hN hsteps hlen hti rfl himp hWt
      (hfound a (show a ∈ failedFor st ti by rw [hl]; simp))
      (fun id hid => hfound id (show id ∈ failedFor st ti by rw [hl]; simp [hid])) hb⟩)
  rw [returnAttested_input_trace st ti c ha himp hin hf hv, returnInputTrace_loop]
  refine ⟨key.2.2.2, fun _ id hid hr hl => ?_⟩
  have hne : (taskIndex st.s.tasks id).1 ≠ ti := by
    intro he
    rw [he, lastImplementation_of_implements himp] at hl
    exact hl rfl
  have hWk : (waitAttestation st ti).s.tasks.getD (taskIndex st.s.tasks id).1 default =
      st.s.tasks.getD (taskIndex st.s.tasks id).1 default := by
    rw [hWt]
    exact Workflow.getD_set_ne (Ne.symm hne)
  have h := key.2.2.1 id hid (by rw [hWk]; exact hr) (by rw [hWk]; exact hl)
  rw [hWk] at h
  exact h

/-- The revoke's meeting with the attestation wait, over a return function `ret`: from every stepping whose tasks meet
the rows' contract, where the task at `ti` implements nothing on an attesting plan, attests inputs, failed some of them
and did not wait for its attestation already, `ret` leaves it owed no start at its place and role. When no task
verifies, each revocable failed input with an implementation step starts there. -/
def RevokeMeetsWait (ret : Stepping → Nat → Handoff → Bool × Stepping) : Prop :=
  ∀ st ti c, Rows.Contract st.s → ti < st.s.tasks.length → st.s.attests = true →
    implements (st.s.tasks.getD ti default) = false →
    attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [] →
    failedFor st ti ≠ [] → (st.s.tasks.getD ti default).wait ≠ WaitAttestation →
    ¬ OwedAt (ret st ti c).2.s (st.s.tasks.getD ti default) ∧
    (aTaskVerifies st.s.tasks = false → ∀ id ∈ failedFor st ti,
      revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) = true →
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ≠ 0 →
      Started (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) (ret st ti c).2.s
        ((ret st ti c).2.s.tasks.getD (taskIndex st.s.tasks id).1 default))

/-- The copy's `returnAttested` meets the attestation wait. -/
theorem revoke_meets_wait : RevokeMeetsWait returnAttested := fun st ti c hC hti ha himp hin hf hw =>
  let h := returnAttested_meets st ti c hC hti ha himp hin hf
  ⟨h.1 hw, h.2⟩

/-- The rows' contract reads only the tasks. -/
theorem contract_of_eq {S S' : State} (h : S'.tasks = S.tasks) (hC : Rows.Contract S) : Rows.Contract S' := by
  unfold Rows.Contract at hC ⊢
  rw [h]
  exact hC

/-- A task put at an index with the id and the line of the task there keeps the rows' contract. -/
theorem contract_of_set {S S' : State} {i : Nat} {X : Task} (h : S'.tasks = S.tasks.set i X) (hC : Rows.Contract S)
    (hid : (S.tasks.getD i default).id = X.id) (hline : X.line = (S.tasks.getD i default).line) :
    Rows.Contract S' := by
  obtain ⟨hN, hst, hl⟩ := hC
  have key : ∀ u ∈ S'.tasks, ∃ v : Task, (v ∈ S.tasks ∨ v.line = []) ∧ v.line = u.line := by
    intro u hu
    rw [h] at hu
    rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact ⟨u, Or.inl hu, rfl⟩
    · refine ⟨S.tasks.getD i default, ?_, hline.symm⟩
      by_cases hi : i < S.tasks.length
      · exact Or.inl (Rows.getD_mem hi)
      · refine Or.inr ?_
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
        rfl
  show (S'.tasks.map (·.id)).Nodup ∧ (∀ u ∈ S'.tasks, Rows.ImplementsAtSteps u) ∧
    (∀ u ∈ S'.tasks, u.line.length < 2 ^ 62)
  refine ⟨?_, fun u hu => ?_, fun u hu => ?_⟩
  · rw [h, Workflow.map_id_set hid]
    exact hN
  · obtain ⟨v, hv, hvl⟩ := key u hu
    intro step hs
    rw [← hvl] at hs
    rcases hv with hv | hv
    · exact hst v hv step hs
    · rw [hv] at hs
      exact absurd hs List.not_mem_nil
  · obtain ⟨v, hv, hvl⟩ := key u hu
    rw [← hvl]
    rcases hv with hv | hv
    · exact hl v hv
    · rw [hv]
      decide

/-- Rule 17 keeps the rows' contract: it writes no task's id or line. -/
theorem contract_failBase {s : State} {t : Core.Time} {r : Report} (hc : Case.current s r = true)
    (ha : s.attests = true) (hC : Rows.Contract s) : Rows.Contract (failBase s t r).s := by
  obtain ⟨L, ev, he⟩ := failBase_attestTaken (t := t) hc ha
  rw [he]
  unfold joinedTasks
  split
  · exact contract_of_eq rfl hC
  · exact contract_of_set rfl hC rfl rfl

/-- Before the settle of a failed attestation report, the attester waits at its own place. Where the tasks meet
`Rows.Contract`, entering that wait leaves no start owed at that place and role. When no task verifies, each revocable
failed input with an implementation step stands at that step, with its start owed or held there under `Rows.Contract`.
-/
theorem no_rerun_at_failing_head {s : State} {t : Core.Time} {r : Report} (hv : Valid s r) (ha : s.attests = true)
    (hnl : ¬ LateReviewed s r) (hf : FailedAttest s t r) (himp : implements (failTask s t r) = false)
    (hin : attestedInputs (failBase s t r).s (failTask s t r) (failTask s t r).«at» ≠ [])
    (hfailed : failedOf (failBase s t r) (Case.index s r) ≠ []) :
    ∃ pre : Stepping, Settles pre (report s t r) ∧
      (pre.s.tasks.getD (Case.index s r) default).wait = WaitAttestation ∧
      (pre.s.tasks.getD (Case.index s r) default).«at» = (s.tasks.getD (Case.index s r) default).«at» ∧
      (aTaskVerifies (failBase s t r).s.tasks = false →
        ∀ id ∈ failedOf (failBase s t r) (Case.index s r),
          revocable ((failBase s t r).s.tasks.getD (taskIndex (failBase s t r).s.tasks id).1 default) = true →
          lastImplementation ((failBase s t r).s.tasks.getD (taskIndex (failBase s t r).s.tasks id).1 default) ≠ 0 →
          (pre.s.tasks.getD (taskIndex (failBase s t r).s.tasks id).1 default).«at» =
            lastImplementation ((failBase s t r).s.tasks.getD (taskIndex (failBase s t r).s.tasks id).1 default)) ∧
      (Rows.Contract s → (failTask s t r).wait ≠ WaitAttestation → ¬ OwedAt pre.s (failTask s t r)) ∧
      (Rows.Contract s → aTaskVerifies (failBase s t r).s.tasks = false →
        ∀ id ∈ failedOf (failBase s t r) (Case.index s r),
          revocable ((failBase s t r).s.tasks.getD (taskIndex (failBase s t r).s.tasks id).1 default) = true →
          lastImplementation ((failBase s t r).s.tasks.getD (taskIndex (failBase s t r).s.tasks id).1 default) ≠ 0 →
          Started ((failBase s t r).s.tasks.getD (taskIndex (failBase s t r).s.tasks id).1 default) pre.s
            (pre.s.tasks.getD (taskIndex (failBase s t r).s.tasks id).1 default)) := by
  have hc : Case.current s r = true := hv.2
  obtain ⟨-, -, -, -, -, k6, katt⟩ := failBase_frame (t := t) hc ha
  obtain ⟨hi, -⟩ := hv.found
  have hlen : Case.index s r < (failBase s t r).s.tasks.length := by
    have := congrArg List.length (ids_of_noTaskMoves k6)
    simp only [List.length_map] at this
    rw [this]
    exact hi
  obtain ⟨hr, -, -, -, hw, hat, -, -⟩ := returnAttested_returns (failBase s t r) (Case.index s r) (carried s t r)
    hlen katt himp hin hfailed
  have heq : returnAttested (failBase s t r) (Case.index s r) (carried s t r) =
      (true, (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2) := Prod.ext hr rfl
  obtain ⟨last, hYS, -⟩ := returnWork_returned_shape (rt := failRt s r) (reason := failReason s t r)
    (n := ended s t r) (w := worked s t r) heq
  obtain ⟨⟨L, hL⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) (returnWork (failBase s t r) (Case.index s r)
    (failRt s r) (carried s t r) (failReason s t r) (ended s t r) (worked s t r))
  have hpre : (afterTaken s t r).s =
      { (returnAttested (failBase s t r) (Case.index s r) (carried s t r)).2.s with lastEffect := L } := by
    rw [afterTaken_failAttest hv ha hnl hf, hL, hYS]
  refine ⟨afterTaken s t r, by rw [report_afterTaken hv.1]; rfl, ?_, ?_, fun hvf id hid hp hn => ?_,
    fun hC hw' => ?_, fun hC hvf id hid hp hn => ?_⟩
  · rw [hpre]; exact hw
  · rw [hpre]; exact hat.trans (getD_at_of_noTaskMoves_base k6 _)
  · rw [hpre]
    exact returnAttested_places (failBase s t r) (Case.index s r) (carried s t r)
      hlen katt himp hin hfailed hvf id hid hp hn
  · rw [hpre]
    exact (returnAttested_meets (failBase s t r) (Case.index s r) (carried s t r) (contract_failBase hc ha hC) hlen
      katt himp hin hfailed).1 hw'
  · rw [hpre]
    exact (returnAttested_meets (failBase s t r) (Case.index s r) (carried s t r) (contract_failBase hc ha hC) hlen
      katt himp hin hfailed).2 hvf id hid hp hn

/-- info: 'Workflow.RevokeRules.revocable_iff' depends on axioms: [propext] -/
#guard_msgs in #print axioms revocable_iff
/-- info: 'Workflow.RevokeRules.returnAttested_claims' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_claims
/-- info: 'Workflow.RevokeRules.no_rerun_at_failing_head' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_rerun_at_failing_head
/-- info: 'Workflow.RevokeRules.onMain_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms onMain_refused
/-- info: 'Workflow.RevokeRules.doneState_passed' depends on axioms: [propext] -/
#guard_msgs in #print axioms doneState_passed
/-- info: 'Workflow.RevokeRules.returnedInput_running' depends on axioms: [propext] -/
#guard_msgs in #print axioms returnedInput_running
/-- info: 'Workflow.RevokeRules.entry_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_keeps
/-- info: 'Workflow.RevokeRules.entry_others' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_others
/-- info: 'Workflow.RevokeRules.settle_keeps_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_keeps_pass
/-- info: 'Workflow.RevokeRules.Started.not_revocable' depends on axioms: [propext] -/
#guard_msgs in #print axioms Started.not_revocable
/-- info: 'Workflow.RevokeRules.Started.owed' depends on axioms: [propext] -/
#guard_msgs in #print axioms Started.owed
/-- info: 'Workflow.RevokeRules.retroHold_held' depends on axioms: [propext] -/
#guard_msgs in #print axioms retroHold_held
/-- info: 'Workflow.RevokeRules.entry_owedAt_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_owedAt_other
/-- info: 'Workflow.RevokeRules.entry_started' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_started
/-- info: 'Workflow.RevokeRules.waitAttestation_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAttestation_owed
/-- info: 'Workflow.RevokeRules.revokeInv_base' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms revokeInv_base
/-- info: 'Workflow.RevokeRules.revokeInv_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms revokeInv_step
/-- info: 'Workflow.RevokeRules.returnAttested_meets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_meets
/-- info: 'Workflow.RevokeRules.revoke_meets_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms revoke_meets_wait
/-- info: 'Workflow.RevokeRules.contract_of_eq' does not depend on any axioms -/
#guard_msgs in #print axioms contract_of_eq
/-- info: 'Workflow.RevokeRules.contract_of_set' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms contract_of_set
/-- info: 'Workflow.RevokeRules.contract_failBase' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms contract_failBase

end Workflow.RevokeRules
