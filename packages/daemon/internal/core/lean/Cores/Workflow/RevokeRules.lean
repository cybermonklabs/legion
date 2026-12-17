import Cores.Workflow.SettleAttest

/-!
# The revoke rule over every state: a failed input goes back, the attester waits, an input on main is refused

LEGION's decision of 2026-12-16 16:46Z (INFRA-3570), refined at 16:49Z, on the owner's comment
dispatch://INFRA-3570/comment/55f56ed3-548c-4b43-b08d-b4ed7da355a1: a failure of a task that implements nothing, at a
step that attests inputs, changes statuses, and the existing start rule (`enter`) does the rest. Each failed input whose
steps passed (passed, verifying or done) and whose work is not on main by its own pull request (`revocable`) goes back to
its last implementation step and is entered there; the attester waits for attestation at its place; an input is done
again only as any task is, through `finishAttested`. A failure every failed input of which is on main by its own pull
request (`onMainByOwnPullRequest`) is main's: the report is refused (FAILED_INPUTS_ON_MAIN) and nothing changes.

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
  its own place before the settle, and each revocable failed input with an implementation step at that step.
- `onMain_refused`: a report rule 14c refuses with FAILED_INPUTS_ON_MAIN leaves the whole state as it was but for the
  effect allocator, its one effect the refusal.
- `doneState_passed`, `returnedInput_running`: a revoked input runs, and a move past its line leaves a task that does
  not merge passed on an attesting plan, so the settle's `finishAttested` is what makes it done (`settle_moves_frame`).
  Over every event, `done_only_through_attestation` (`DoneOnlyStep.lean`) states it whole: a task that does not merge,
  done in a step's output and not in its input, holds a pass from every attester that reads it.
- `entry_keeps`, `entry_others`: an entry writes only the entered task, keeping its pass count and line, and its wait
  unless its agent is busy. The faults `RevokeLoop` and `RevokeOnMain` read them.

Not stated here: that the revoke withdraws the attester's owed starts at its place. That needs `waitAttestation`'s
withdrawal (LEGION 17:05Z, on branch infra-6532/one-decider-s2) and is stated when the two branches meet.
-/

namespace Workflow.RevokeRules

open Workflow SettleAttest

theorem revocable_iff (X : Task) :
    revocable X = true ↔ (X.state = TaskPassed ∨ X.state = TaskVerifying ∨ X.state = TaskDone) ∧
      (X.pullState ≠ PullRequestMerged ∨ X.pullMergedIntoIssueBase = true) := by
  unfold revocable stepsPassed onMainByOwnPullRequest
  cases X.pullMergedIntoIssueBase <;>
    simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, Bool.not_eq_true', beq_eq_false_iff_ne, ne_eq, or_assoc,
      Bool.not_false, Bool.not_true, Bool.and_true, Bool.and_false, Bool.false_eq_true, or_false, or_true, and_true]

theorem returnAttested_claims (st : Stepping) (ti : Nat) (c : Handoff) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) : (returnAttested st ti c).1 = true :=
  (returnAttested_answers st ti c).2.1 ha himp hin hf

theorem no_rerun_at_failing_head {s : State} {t : Core.Time} {r : Report} (hv : Valid s r) (ha : s.attests = true)
    (hnl : ¬ LateReviewed s r) (hf : FailedAttest s t r) (himp : implements (failTask s t r) = false)
    (hin : attestedInputs (failBase s t r).s (failTask s t r) (failTask s t r).«at» ≠ [])
    (hfailed : failedOf (failBase s t r) (Case.index s r) ≠ []) :
    ∃ pre : Stepping, Settles pre (report s t r) ∧
      (pre.s.tasks.getD (Case.index s r) default).wait = WaitAttestation ∧
      (pre.s.tasks.getD (Case.index s r) default).«at» = (s.tasks.getD (Case.index s r) default).«at» ∧
      ∀ id ∈ failedOf (failBase s t r) (Case.index s r),
        revocable ((failBase s t r).s.tasks.getD (taskIndex (failBase s t r).s.tasks id).1 default) = true →
        lastImplementation ((failBase s t r).s.tasks.getD (taskIndex (failBase s t r).s.tasks id).1 default) ≠ 0 →
        (pre.s.tasks.getD (taskIndex (failBase s t r).s.tasks id).1 default).«at» =
          lastImplementation ((failBase s t r).s.tasks.getD (taskIndex (failBase s t r).s.tasks id).1 default) := by
  have hR := clause_inputsReturn hv ha hnl hf himp hin hfailed
  unfold ReturnsInputs ReturnsInputsWith at hR
  dsimp only at hR
  obtain ⟨pre, hS, -, -, -, hw, hat, -, hplaces, -⟩ := hR
  exact ⟨pre, hS, hw, hat, hplaces⟩

theorem onMain_refused {s : State} {t : Core.Time} {r : Report} (hJ : Judged s r) (hcl : Current s r ∨ Left s r)
    (hl : s.lingers = false) (hR : ¬ ReturnRefused s r) (hF : ¬ ForwardFenced s r)
    (hc : AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r)
      (Case.late s r) = "FAILED_INPUTS_ON_MAIN") :
    Refused s 409 "FAILED_INPUTS_ON_MAIN" (report s t r) := by
  have hA : AttestationRefused s r := by
    unfold AttestationRefused
    rw [hc]
    decide
  have h := clause_attestRefused (t := t) ⟨hJ, hcl, hl, hR, hF, hA⟩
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
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hi : i < B.s.tasks.length) :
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
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) {j : Nat} (hj : i ≠ j) :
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

/-- The settle of the attestations keeps the pass count of a task that implements and does not wait for attestation:
it leaves it as it was, or makes it done (`settle_moves_frame`). -/
theorem settle_keeps_pass (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (j : Nat)
    (himp : implements (st.s.tasks.getD j default) = true)
    (hw : (st.s.tasks.getD j default).wait ≠ WaitAttestation) :
    ((settleAttestations st).s.tasks.getD j default).pass = (st.s.tasks.getD j default).pass := by
  obtain ⟨-, -, -, -, m, -, hj⟩ := settle_moves_frame st hN
  rcases hj j with h1 | h1 | ⟨hp, -⟩
  · rw [h1]
  · rw [h1]
  · rcases hp with hp | hp
    · exact absurd hp hw
    · rw [himp] at hp; exact absurd hp (by decide)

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

end Workflow.RevokeRules
