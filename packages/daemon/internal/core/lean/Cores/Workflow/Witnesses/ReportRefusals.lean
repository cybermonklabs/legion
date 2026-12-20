import Cores.Workflow.ReportSameRun
import Cores.Workflow.RunsCurrent

/-!
# Reports refused by the core despite an open run

The witnesses below examine whether an open run has a completion that the core takes and whether its task has a next
move. The general case-reading lemmas live in `ReportSameRun.lean`. Each concrete claim has a kernel-checked control.
-/

namespace Workflow.Witnesses.ReportRefusals

open Workflow Workflow.Progress Workflow.Progress.SameRun

/-! ## Decidable instances -/

instance heldStartExists (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩
instance (state : String) (b : Bool) : Decidable (MergedToMain state b) := by unfold MergedToMain; infer_instance
instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance
instance (s : State) : Decidable (OneMerge s) := by unfold OneMerge; infer_instance
instance (s : State) : Decidable (OwesApart s) := by unfold OwesApart; infer_instance
instance (s : State) : Decidable (EntriesBelow s) := by unfold EntriesBelow; infer_instance
instance (s : State) : Decidable (RunsApart s) := by unfold RunsApart; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance

/-- `Contract` of a concrete state whose needs the rank `r` orders. -/
syntax "rr_contract " term : tactic
macro_rules
  | `(tactic| rr_contract $r) =>
    `(tactic| (unfold Contract; refine ⟨?_, ?_, ?_, ⟨$r, ?_⟩, ?_⟩ <;> decide +kernel))

/-- `Inv` of a concrete state whose needs the rank `r` orders. -/
syntax "rr_inv " term : tactic
macro_rules
  | `(tactic| rr_inv $r) =>
    `(tactic| (unfold Workflow.Progress.Inv; exact ⟨by rr_contract $r, by decide +kernel, by decide +kernel, by decide +kernel⟩))

/-! ## Rule 14c and rule 16b, whatever the worker gives -/

/-- Rule 14c refuses every current completion of an implementation while the issue's pull request is closed:
`FAILED_INPUTS_ON_MAIN` where its task's own work is on main, else `HANDOFF_NO_PULL_REQUEST` (`Settled`). -/
theorem attestCode_closed {s : State} {t : Task} {row : Row} {entry : Run} {r : Report} {l : Bool}
    (hs : standing t = Implementing) (hp : s.pullRequest.state = PullRequestClosed) :
    AttestRules.attestCode s t row entry r true l ≠ "" := by
  unfold AttestRules.attestCode
  split
  · decide
  split
  · decide
  rename_i h2
  exact (h2 ⟨rfl, hs, Or.inl hp⟩).elim

/--
info: 'Workflow.Witnesses.ReportRefusals.attestCode_closed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attestCode_closed

/-- `namedCode` refuses nothing only where each named task is a distinct input and a failure that names none attests
fewer than two inputs. -/
theorem namedCode_empty {inputs : List String} {row : Row} {r : Report}
    (h : AttestRules.namedCode inputs row r = "") :
    AttestRules.Distinct inputs r.failedTasks ∧
      ¬ (AttestRules.Fails row r ∧ r.failedTasks = [] ∧ 2 ≤ inputs.length) := by
  unfold AttestRules.namedCode at h
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  rename_i hD
  split at h
  · exact absurd h (by decide)
  rename_i hR
  exact ⟨Classical.not_not.mp hD, hR⟩

/--
info: 'Workflow.Witnesses.ReportRefusals.namedCode_empty' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms namedCode_empty

/-- Rule 14c refuses every current completion of a reviewer whose row requests changes, at an attesting step place on
an attesting plan where the step attests some input and every input it attests is on main, its task no late review:
`namedCode`'s refusal (`FAILED_TASKS_REQUIRED` among them), or `FAILED_INPUTS_ON_MAIN` for the tasks it fails
(`Names`), whatever list of failed tasks it names. -/
theorem attestCode_onMain {s : State} {t : Task} {row : Row} {entry : Run} {r : Report} {l : Bool}
    (ha : s.attests = true) (hsp : isStepPlace t t.«at» = true) (hr : r.role = Reviewer)
    (hd : row.decision.state = DecisionChangesRequested) (hne : attestedInputs s t t.«at» ≠ [])
    (hm : ∀ id ∈ attestedInputs s t t.«at», onMain (taskOf s.tasks id).1 = true) (hl : l = false) :
    AttestRules.attestCode s t row entry r true l ≠ "" := by
  have hF : AttestRules.Fails row r := Or.inr ⟨hr, Or.inr hd⟩
  unfold AttestRules.attestCode
  split
  · decide
  split
  · decide
  split
  · rename_i h3
    exact (h3 ⟨rfl, ha, hsp⟩).elim
  split
  · rename_i h4
    exact h4
  rename_i h4
  split
  · decide
  split
  · decide
  rename_i h6
  refine (h6 ⟨hl, ?_⟩).elim
  obtain ⟨hD, hR⟩ := namedCode_empty (Classical.not_not.mp h4)
  unfold AttestRules.AllOnMain AttestRules.Names
  by_cases hf : r.failedTasks ≠ []
  · rw [CaseRules.ite_t hf]
    exact ⟨hf, fun id hid => hm id (hD.1 id hid)⟩
  · have hf' : r.failedTasks = [] := Classical.not_not.mp hf
    have h1 : (attestedInputs s t t.«at»).length ≠ 0 := fun h0 => hne (List.eq_nil_of_length_eq_zero h0)
    have h2 : ¬ 2 ≤ (attestedInputs s t t.«at»).length := fun h2 => hR ⟨hF, hf', h2⟩
    have hlen : (attestedInputs s t t.«at»).length = 1 := by omega
    rw [CaseRules.ite_f hf, CaseRules.ite_t (And.intro hF hlen)]
    exact ⟨hne, hm⟩

/--
info: 'Workflow.Witnesses.ReportRefusals.attestCode_onMain' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attestCode_onMain

/-- Rule 14c refuses every current completion at an attesting step place on an attesting plan where the step attests
some input and an input it reads has not passed at a recorded head (`completionInputs` not ready), its task no late
review: `ATTESTATION_INPUT_RUNNING`, or a refusal before it. -/
theorem attestCode_running {s : State} {t : Task} {row : Row} {entry : Run} {r : Report} {l : Bool}
    (ha : s.attests = true) (hsp : isStepPlace t t.«at» = true) (hne : attestedInputs s t t.«at» ≠ [])
    (hl : l = false) (hc : (completionInputs s t t.«at»).2 = false) :
    AttestRules.attestCode s t row entry r true l ≠ "" := by
  unfold AttestRules.attestCode
  split
  · decide
  split
  · decide
  split
  · rename_i h3
    exact (h3 ⟨rfl, ha, hsp⟩).elim
  split
  · rename_i h4
    exact h4
  split
  · decide
  split
  · decide
  split
  · rename_i h7
    rcases h7 with h7 | h7
    · exact (hne h7.1).elim
    · rw [hl] at h7
      exact absurd h7 (by decide)
  split
  · decide
  first
    | decide
    | (rw [CaseRules.ite_t hc]; decide)

/--
info: 'Workflow.Witnesses.ReportRefusals.attestCode_running' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attestCode_running

/-- Rule 16b's test holds of every completion of a reviewer, whatever commit it names, where its row holds an approval
of no head and its task has no pull request of its own: the head the pass records is the approval's
(`passHeadOf`, `Attest.lean:1053-1056`), so the completion's commit is never read. -/
theorem headless_approval {s : State} {t : Task} {row : Row} {c : String} {r : Report}
    (hp : passRecordsHead s t = true) (hph : (stepAt t t.«at»).1.phase = Reviewing)
    (hd : row.decision.state = DecisionApproved) (hh : row.decision.head = "") (hps : t.pullState = "") :
    passesHeadless s t Reviewing { row with commit := c } r = true := by
  have hrv : (Reviewing == Reviewing && DecisionApproved == DecisionApproved) = true := by decide
  have hhead : passHeadOf t { row with commit := c } = "" := by
    unfold passHeadOf
    simp only [hph, hd, hrv, ↓reduceIte, hh, hps, bne_self_eq_false, Bool.and_false, Bool.false_eq_true]
  unfold passesHeadless
  simp only [hp, hhead, hd, beq_self_eq_true, Bool.true_and, Bool.or_true]

/--
info: 'Workflow.Witnesses.ReportRefusals.headless_approval' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms headless_approval

/-! ## The run contracts, decided -/

/-- `OpenRunCurrent` (`RunsCurrent.lean`) in a form that decides: the run the core reads is `entryRun`'s, found, and its
stored phase is empty or its step's. -/
theorem openRunCurrent_of {s : State}
    (h : ∀ o ∈ s.openRuns, o.generation = s.generation → ∀ t ∈ s.tasks, t.id = o.task → t.«at» = o.place →
      Idle t → ¬ StartOwed s t → phaseAt t ≠ Accepting →
        0 < o.entry ∧ (entryRun s.runs o.task o.place o.role).2 = true ∧
          (entryRun s.runs o.task o.place o.role).1.entry = o.entry ∧
          (entryRun s.runs o.task o.place o.role).1.claim = o.claim ∧
          ((entryRun s.runs o.task o.place o.role).1.phase = "" ∨
            (entryRun s.runs o.task o.place o.role).1.phase = (stepAt t o.place).1.phase)) :
    OpenRunCurrent s := by
  intro o ho hg t ht hid hat hI hS hA
  obtain ⟨h1, h2, h3, h4, h5⟩ := h o ho hg t ht hid hat hI hS hA
  exact ⟨h1, (entryRun s.runs o.task o.place o.role).1, by rw [← h2], h3, h4, h5⟩

/--
info: 'Workflow.Witnesses.ReportRefusals.openRunCurrent_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms openRunCurrent_of

/-- Each delivery and each report among the acts finds the run of each owe it reads open (`OweRunOpen`), in the state
it is applied to: the premise LEGION took for `EventOK`'s delivered and report clauses (2026-12-20 12:05:09Z). -/
def ActsOweRunOpen (stepFn : State → Event → State × List Effect) : State → List Act → Prop
  | _, [] => True
  | s, .event e :: acts =>
    (e.kind = EventDelivered → ∀ o ∈ s.owed, o.effect = e.effect → OweRunOpen s o) ∧
      (e.kind = EventReport → ∀ o ∈ s.owed, o.role = e.report.role → OweRunOpen s o) ∧
      ActsOweRunOpen stepFn (stepFn s e).1 acts
  | _, .write s' :: acts => ActsOweRunOpen stepFn s' acts

/-- The four contracts on open runs (`RunsCurrent.lean`) of one state. -/
def RunsContract (s : State) : Prop :=
  RunRolesAtSteps s ∧ EntriesApart s ∧ GenerationAbove s ∧ OpenRunCurrent s

/-! ## 1. `HANDOFF_NO_PULL_REQUEST`: the issue's pull request closed while its implementer works -/

namespace Closed

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

/-- `a` runs at its implementation step. -/
def aTask : Task := { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskRunning }

/-- `a`'s implementer's open run, entry 1. -/
def aRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 1 }

def openPull : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "h1", repo := "o/r", number := 12, task := "a" }

/-- `a`'s implementer works, its run's start delivered, the issue's pull request open at `h1`. -/
def before : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", movedAt := 100, lastEffect := 9,
    runningAgentsKnown := true, tasks := [aTask], pullRequest := openPull,
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true }],
    entries := [{ role := Implementer, entry := 1 }], openRuns := [aRun] }

/-- GitHub's state with the pull request closed without merging, as the engine's closed handler writes it
(`workflow/pullrequest.go:1663-1665`). -/
def closedWrite : State := { before with pullRequest := { openPull with state := PullRequestClosed } }

def acts : List Act := [.write closedWrite]

/-- The fact's result. -/
def after : State := factOf step before acts 300 [] []

/-- The plan has no needs. -/
def rank (_ : String) : Nat := 0

theorem before_inv : Inv before := by rr_inv rank

/-- info: 'Workflow.Witnesses.ReportRefusals.Closed.before_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms before_inv

/-- The fact meets its contract: GitHub's write (`EngineWrite.gitHub`), then its close. -/
theorem acts_ok : FactActs step 300 [] [] before [] acts := by
  refine ⟨trivial, _, [], EngineWrite.gitHub before closedWrite (fun _ h _ => absurd h (by decide +kernel))
    ⟨fun h => absurd h (by decide +kernel), fun _ _ _ => rfl, by decide +kernel, by decide +kernel, rfl⟩
    (gitHubKeepsOwn_of_recorded (Or.inr (Or.inr rfl))), by rr_contract rank, by decide +kernel, by decide +kernel,
    ?_⟩
  exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- info: 'Workflow.Witnesses.ReportRefusals.Closed.acts_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_ok

/-- The close changes nothing: the fact's result is GitHub's write. -/
theorem after_eq : after = closedWrite := by decide +kernel

/-- info: 'Workflow.Witnesses.ReportRefusals.Closed.after_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms after_eq

theorem after_inv : Inv after := by rw [after_eq]; rr_inv rank

/-- info: 'Workflow.Witnesses.ReportRefusals.Closed.after_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms after_inv

/-- (a) `a` stands idle at its implementation step, its run open and its report owed, no start owed, the issue's pull
request closed. -/
theorem configuration :
    after.tasks = [aTask] ∧ after.openRuns = [aRun] ∧ after.owed = [] ∧ after.pullRequest.state = PullRequestClosed ∧
      Idle aTask ∧ ¬ Unstarted aTask ∧ phaseAt aTask = Implementing ∧ ReportOwed after aTask ∧
      ¬ StartOwed after aTask := by
  rw [after_eq]
  refine ⟨rfl, rfl, rfl, rfl, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/--
info: 'Workflow.Witnesses.ReportRefusals.Closed.configuration' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms configuration

/-- (b) Every completion `a`'s run can send is refused by rule 14c: `HANDOFF_NO_PULL_REQUEST`. -/
theorem refused : ∀ r, RunSends aRun r → ¬ Taken after r := by
  rw [after_eq]
  intro r hr hT
  have hne : r.task ≠ "" := by rw [hr.1]; decide
  obtain ⟨ht, -, -, -, hc⟩ := case_same closedWrite (sameRun_of_sends hr) hne
  have hcur : Case.current closedWrite (sendOf aRun) = true := by decide +kernel
  have hst : standing (Case.task closedWrite (sendOf aRun)) = Implementing := by decide +kernel
  apply hT.2
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))
  show AttestRules.attestCode closedWrite (Case.task closedWrite r) (Case.row closedWrite r) (Case.entry closedWrite r) r
    (Case.current closedWrite r) (Case.late closedWrite r) ≠ ""
  rw [hc, hcur, ht]
  exact attestCode_closed hst (by decide +kernel)

/-- info: 'Workflow.Witnesses.ReportRefusals.Closed.refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused


/-- An over-approximation of the next-move cases before the closed-pull-request notice was widened. The recursive
cases omit their recursive premises; a closed-pull-request notice still needs the merge phase. -/
inductive BeforeClosedNotice (reaches : Notice → Prop) (s : State) : Task → Prop
  | owed {t} : Idle t → StartOwed s t → BeforeClosedNotice reaches s t
  | held {t} : t.state = TaskRunning → t.wait = WaitAgent → BeforeClosedNotice reaches s t
  | report {t} : Idle t → ¬ Unstarted t → ReportOpen s t → BeforeClosedNotice reaches s t
  | read {t} : Attesting t → ReadDue s t → BeforeClosedNotice reaches s t
  | join {t} : t.state = TaskRunning → t.wait = WaitJoin → BeforeClosedNotice reaches s t
  | waitsOn {t} : Attesting t → BeforeClosedNotice reaches s t
  | needsWait {t} : Unstarted t → BeforeClosedNotice reaches s t
  | notice {t} (n : Notice) : NoticeOwed s t n →
      (n.kind ≠ NoticePullRequestClosed ∨ phaseAt t = Merging) → reaches n → BeforeClosedNotice reaches s t
  | mergeQueued {t} : MergeQueued s t → BeforeClosedNotice reaches s t
  | startReady {t} : Unstarted t → BeforeClosedNotice reaches s t

theorem before_fix (reaches : Notice → Prop) : ¬ BeforeClosedNotice reaches after aTask := by
  have hr : ¬ ReportOpen after aTask := not_reportOpen (by
    intro o ho _ _ _
    rw [after_eq] at ho
    have ho' : o = aRun := List.mem_singleton.mp ho
    subst ho'
    rw [loadFor_eq_self (by decide +kernel)]
    exact refused)
  intro h
  cases h with
  | owed _ hs => exact (by decide +kernel : ¬ StartOwed after aTask) hs
  | held _ hw => exact absurd hw (by decide)
  | report _ _ ho => exact hr ho
  | read ha _ => exact absurd ha (by decide)
  | join _ hw => exact absurd hw (by decide)
  | waitsOn ha => exact absurd ha (by decide)
  | needsWait hu => exact absurd hu (by decide)
  | notice _ hn hscope _ =>
    cases hn with
    | acceptance _ hp => exact absurd hp (by decide)
    | pullRequestElsewhere _ _ ht => exact (by decide +kernel : ¬ ReportTaken after aTask) ht
    | mergedIntoIssueBase _ hp _ _ => exact absurd hp (by decide)
    | closeHeld _ hp _ _ _ => exact absurd hp (by decide)
    | pullRequestClosed _ _ _ =>
      rcases hscope with hk | hp
      · exact hk rfl
      · exact absurd hp (by decide)
    | reviewRound _ hp _ => exact absurd hp (by decide)
  | mergeQueued hq => exact absurd hq.2.1 (by decide)
  | startReady hu => exact absurd hu (by decide)

/-- info: 'Workflow.Witnesses.ReportRefusals.Closed.before_fix' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms before_fix

def notice : Notice :=
  { (default : Notice) with to := after.owner, kind := NoticePullRequestClosed, task := aTask.id, place := aTask.«at» }

theorem moves (reaches : Notice → Prop) (h : reaches notice) : NextMove reaches after aTask := by
  apply NextMove.notice notice
  · exact NoticeOwed.pullRequestClosed (by decide) (Or.inr (by decide +kernel)) (by decide +kernel)
  · exact h

/-- info: 'Workflow.Witnesses.ReportRefusals.Closed.moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moves

/-- (d) The state before and the result keep the contracts on open runs; the fact's one act is a write. -/
theorem contracts : RunsContract before ∧ RunsContract after ∧ ActsOweRunOpen step before acts := by
  rw [after_eq]
  exact ⟨⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩,
    ⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩, trivial⟩

/-- info: 'Workflow.Witnesses.ReportRefusals.Closed.contracts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms contracts

/-- The implementer's completion at the head of the open pull request. -/
def done : Report :=
  { sendOf aRun with key := "impl-a1", commit := "h1", summary := "done", body := "{}", write := WriteWritten }

/-- (e) The control: before the close, the pull request open, the core takes `done` and `a` moves (M3). -/
theorem control (reaches : Notice → Prop) :
    RunSends aRun done ∧ Taken before done ∧ ReportOpen before aTask ∧ NextMove reaches before aTask := by
  have hs : RunSends aRun done := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have hT : Taken before done := by decide +kernel
  have hTL : Taken (loadFor before aTask) done := by decide +kernel
  have hO : ReportOpen before aTask :=
    ⟨aRun, List.mem_singleton_self _, rfl, rfl, rfl, Or.inl (by decide +kernel), done, hs, hTL⟩
  exact ⟨hs, hT, hO, .report (by decide) (by decide) hO⟩

/-- info: 'Workflow.Witnesses.ReportRefusals.Closed.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Closed

/-! ## 2. `FAILED_INPUTS_ON_MAIN`: a request for changes whose every input is on main -/

namespace OnMain

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-9/impl", implements := true }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "LEG-9/reviewer", attests := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-9/merger" }

/-- `a` implements; it passed at `a1`, and its own pull request merged to main: it is on main. -/
def inputA : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := PullRequestMerged, pullHead := "a1" }

/-- `m` implements nothing: it needs `a`, joined at `a1` on its head `m1`, its line a review that attests `a`, then
the merge; its own pull request is open. It stands at its review. -/
def reviewer : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["a"],
    joinedHead := "m1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "m1" }

/-- `m`'s reviewer's open run, entry 1. -/
def mRun : OpenRun :=
  { (default : OpenRun) with
    generation := 2, task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer", entry := 1 }

/-- `m`'s reviewer works, its run's start delivered, its row not written. -/
def before : State :=
  { (default : State) with
    issue := "LEG-9", tree := "LEG-9", generation := 2, owner := "LEG-9/architect", attests := true, movedAt := 100,
    lastEffect := 9, runningAgentsKnown := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "m1", number := 9, task := "m" },
    tasks := [inputA, reviewer],
    runs := [{ (default : Run) with
               task := "a", place := 1, role := Implementer, claim := "LEG-9/impl", entry := 1, given := true },
             { (default : Run) with
               task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer", entry := 1, given := true }],
    entries := [{ role := Implementer, entry := 1 }, { role := Reviewer, entry := 1 }],
    openRuns := [mRun] }

/-- The reviewer's own review of `m1` requesting changes, before it completes (`ReviewHandler.changesRequested`). -/
def changesRequested : ReviewFact :=
  { task := "m", pull := 0, state := DecisionChangesRequested, decides := true, head := "m1", body := "a is wrong",
    byApp := true, byReviewer := true, answered := true, earlierByTime := false, hasId := true, fresh := true,
    refusal := "", refusalLasts := false, inRound := true, entryStands := true }

/-- The engine's review handler's write: the request for changes on `m`'s row, no fail of `a` (its work is on main),
and the reviewer told once. -/
def reviewed : State := (reviewHandler before 200 changesRequested).1

def acts : List Act := [.write reviewed]

/-- The fact's result. -/
def after : State := factOf step before acts 300 [] []

/-- The plan's needs: `m` needs `a`. -/
def rank (x : String) : Nat := if x = "a" then 0 else 1

theorem before_inv : Inv before := by rr_inv rank

/-- info: 'Workflow.Witnesses.ReportRefusals.OnMain.before_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms before_inv

/-- The fact meets its contract: the engine's review handler (`EngineWrite.reviewHandler`), then its close. -/
theorem acts_ok : FactActs step 300 [] [] before [] acts := by
  refine ⟨trivial, _, [], EngineWrite.reviewHandler before 200 changesRequested (by decide +kernel)
    (by unfold RoundFresh; dsimp only; intro _ _ _ himpl; exact absurd himpl (by decide +kernel)) (by decide +kernel),
    by rr_contract rank, by decide +kernel, by decide +kernel, ?_⟩
  exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- info: 'Workflow.Witnesses.ReportRefusals.OnMain.acts_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_ok

theorem after_inv : Inv after := by rr_inv rank

/-- info: 'Workflow.Witnesses.ReportRefusals.OnMain.after_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms after_inv

/-- (a) `m` stands idle at its review, which attests `a` alone, on main; `m` is not on main; its row requests changes
and is not completed; its run is open and its report owed, no start owed. -/
theorem configuration :
    after.tasks = [inputA, reviewer] ∧ after.openRuns = [mRun] ∧ onMain inputA = true ∧ onMain reviewer = false ∧
      attestedInputs after reviewer reviewer.«at» = ["a"] ∧
      (rowAt after.rows "m" 1 Reviewer).decision.state = DecisionChangesRequested ∧
      (rowAt after.rows "m" 1 Reviewer).completed = 0 ∧ Idle reviewer ∧ ¬ Unstarted reviewer ∧
      phaseAt reviewer = Reviewing ∧ ReportOwed after reviewer ∧ ¬ StartOwed after reviewer := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/--
info: 'Workflow.Witnesses.ReportRefusals.OnMain.configuration' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms configuration

/-- (b) Every completion `m`'s run can send is refused by rule 14c, whatever failed tasks it names:
`FAILED_INPUTS_ON_MAIN`, or `namedCode`'s refusal. -/
theorem refused : ∀ r, RunSends mRun r → ¬ Taken after r := by
  intro r hr hT
  have hne : r.task ≠ "" := by rw [hr.1]; decide
  obtain ⟨ht, hrow, -, -, hc⟩ := case_same after (sameRun_of_sends hr) hne
  have hcur : Case.current after (sendOf mRun) = true := by decide +kernel
  have hw : (Case.task after (sendOf mRun)).wait = "" := by decide +kernel
  have hl : Case.late after r = false := late_idle (by rw [ht]; exact hw)
  apply hT.2
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))
  show AttestRules.attestCode after (Case.task after r) (Case.row after r) (Case.entry after r) r
    (Case.current after r) (Case.late after r) ≠ ""
  rw [hl, hc, hcur, ht, hrow]
  exact attestCode_onMain (by decide +kernel) (by decide +kernel) hr.2.1 (by decide +kernel) (by decide +kernel)
    (by decide +kernel) rfl

/-- info: 'Workflow.Witnesses.ReportRefusals.OnMain.refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused

/-- (c) `m` has no next move. -/
theorem stuck (reaches : Notice → Prop) : ¬ NextMove reaches after reviewer := by
  have hruns : after.openRuns = [mRun] := by decide +kernel
  refine not_nextMove_idle (by decide) (by decide) (by decide +kernel) (not_reportOpen ?_) (by decide) (by decide)
    (by decide +kernel) (by decide +kernel) (ready_inputs_no_moves (by decide +kernel))
  intro o ho _ _ _
  rw [hruns] at ho
  have ho' : o = mRun := List.mem_singleton.mp ho
  subst ho'
  rw [loadFor_eq_self (by decide +kernel)]
  exact refused

/-- info: 'Workflow.Witnesses.ReportRefusals.OnMain.stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stuck

theorem not_progressing (reaches : Notice → Prop) : ¬ Progressing reaches after := fun hp =>
  stuck reaches (hp (by decide +kernel) reviewer ⟨by decide +kernel, by decide⟩)

/--
info: 'Workflow.Witnesses.ReportRefusals.OnMain.not_progressing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms not_progressing

/-- (d) The state before and the result keep the contracts on open runs; the fact's one act is a write. -/
theorem contracts : RunsContract before ∧ RunsContract after ∧ ActsOweRunOpen step before acts :=
  ⟨⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩,
    ⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩, trivial⟩

/-- info: 'Workflow.Witnesses.ReportRefusals.OnMain.contracts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms contracts

/-- The fact's result with `a`'s own pull request open, not merged: `a` is not on main. -/
def offMain : State := { after with tasks := [{ inputA with pullState := PullRequestOpen }, reviewer] }

/-- The reviewer's failure of `a`, at `m`'s joined head. -/
def failA : Report :=
  { sendOf mRun with
    key := "review-m1", commit := "m1", verdict := VerdictFail, failedTasks := ["a"], summary := "a is wrong",
    body := "{\"review\":1}", write := WriteWritten, record := "rec-m", version := 1, session := "s-m" }

/-- (e) The control: with `a` off main, the core takes `failA` and `m` moves (M3). -/
theorem control (reaches : Notice → Prop) :
    RunSends mRun failA ∧ Taken offMain failA ∧ ReportOpen offMain reviewer ∧ NextMove reaches offMain reviewer := by
  have hs : RunSends mRun failA := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have hT : Taken offMain failA := by decide +kernel
  have hTL : Taken (loadFor offMain reviewer) failA := by decide +kernel
  have hO : ReportOpen offMain reviewer :=
    ⟨mRun, by decide +kernel, rfl, rfl, by decide +kernel, Or.inl (by decide +kernel), failA, hs, hTL⟩
  exact ⟨hs, hT, hO, .report (by decide) (by decide) hO⟩

/-- info: 'Workflow.Witnesses.ReportRefusals.OnMain.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end OnMain

/-! ## 3. `ATTESTATION_INPUT_RUNNING`: an attester at work when another fails its input -/

namespace Running

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def testB : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true, type := TypeTesting }

def testC : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "qc", attests := true, type := TypeTesting }

/-- `a` implements; it passed at `h0`. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h0", joinedHead := "h0",
    joinedInputs := [{ key := "head:a", head := "h0" }] }

/-- `b` tests `a`, joined at `hb0`, at its test. -/
def bTask : Task :=
  { (default : Task) with
    id := "b", line := [testB], «at» := 1, state := TaskRunning, needs := ["a"], joinedHead := "hb0",
    joinedInputs := [{ key := "a", head := "h0" }], joinAttempt := 1 }

/-- `c` tests `a`, joined at `hc0`, at its test. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [testC], «at» := 1, state := TaskRunning, needs := ["a"], joinedHead := "hc0",
    joinedInputs := [{ key := "a", head := "h0" }], joinAttempt := 1 }

/-- `b`'s tester's open run, entry 3. -/
def bRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "b", place := 1, role := Tester, claim := "q", entry := 3 }

/-- `c`'s tester's open run, entry 2. -/
def cRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "c", place := 1, role := Tester, claim := "qc", entry := 2 }

/-- Both testers work, their runs' starts delivered. -/
def before : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 9, tasks := [aTask, bTask, cTask],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hp", repo := "o/r", number := 12 },
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "b", place := 1, role := Tester, claim := "q", entry := 3, given := true },
             { (default : Run) with task := "c", place := 1, role := Tester, claim := "qc", entry := 2, given := true }],
    entries := [{ role := Implementer, entry := 1 }, { role := Tester, entry := 3 }],
    openRuns := [bRun, cRun] }

/-- `c`'s tester fails `a` at `hc0` (`Witnesses/ReachFinishedOnMain.lean`'s `cFail`). -/
def cFail : Report :=
  { (default : Report) with
    key := "test-c2", claim := "qc", role := Tester, task := "c", generation := 3, serving := 3, entry := 2,
    commit := "hc0", verdict := VerdictFail, summary := "a fails", body := "{\"test\":2}", write := WriteWritten,
    record := "rec-c", version := 1, session := "s-c" }

def acts : List Act := [.event (NewReport 200 cFail)]

/-- The fact's result: `a` back at its implementation, its start owed; `c` waits for its attestation, its run ended;
`b` at its test as it was. -/
def after : State := factOf step before acts 300 [] []

/-- The plan's needs: `b` and `c` need `a`. -/
def rank (x : String) : Nat := if x = "a" then 0 else 1

theorem before_inv : Inv before := by rr_inv rank

/-- info: 'Workflow.Witnesses.ReportRefusals.Running.before_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms before_inv

/-- The fact meets its contract: `c`'s tester's report, then its close. -/
theorem acts_ok : FactActs step 300 [] [] before [] acts := by
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Witnesses.ReportRefusals.Running.acts_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_ok

theorem after_inv : Inv after := by rr_inv rank

/-- info: 'Workflow.Witnesses.ReportRefusals.Running.after_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms after_inv

/-- (a) `b` stands idle at its test, which attests `a`, its run open and its report owed, no start owed; `a` runs
again at its implementation, its start owed, so `b`'s completion inputs are not ready; `c` waits for its
attestation. -/
theorem configuration :
    after.tasks.getD 1 default = bTask ∧ after.openRuns = [bRun] ∧ (after.tasks.getD 0 default).state = TaskRunning ∧
      (after.tasks.getD 0 default).«at» = 1 ∧ StartOwed after (after.tasks.getD 0 default) ∧
      (after.tasks.getD 2 default).wait = WaitAttestation ∧ attestedInputs after bTask bTask.«at» = ["a"] ∧
      (completionInputs after bTask bTask.«at»).2 = false ∧ Idle bTask ∧ ¬ Unstarted bTask ∧
      phaseAt bTask = Testing ∧ ReportOwed after bTask ∧ ¬ StartOwed after bTask := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/--
info: 'Workflow.Witnesses.ReportRefusals.Running.configuration' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms configuration

/-- (b) Every completion `b`'s run can send is refused by rule 14c: `ATTESTATION_INPUT_RUNNING`, or a refusal before
it. -/
theorem refused : ∀ r, RunSends bRun r → ¬ Taken after r := by
  intro r hr hT
  have hne : r.task ≠ "" := by rw [hr.1]; decide
  obtain ⟨ht, -, -, -, hc⟩ := case_same after (sameRun_of_sends hr) hne
  have hcur : Case.current after (sendOf bRun) = true := by decide +kernel
  have hw : (Case.task after (sendOf bRun)).wait = "" := by decide +kernel
  have hl : Case.late after r = false := late_idle (by rw [ht]; exact hw)
  apply hT.2
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))
  show AttestRules.attestCode after (Case.task after r) (Case.row after r) (Case.entry after r) r
    (Case.current after r) (Case.late after r) ≠ ""
  rw [hl, hc, hcur, ht]
  exact attestCode_running (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl (by decide +kernel)

/-- info: 'Workflow.Witnesses.ReportRefusals.Running.refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused

/-- The unpassed input `a` has an owed start, so the idle tester `b` waits on that input (M6). -/
theorem moves (reaches : Notice → Prop) : NextMove reaches after bTask := by
  exact .waitsOnInput (u := after.tasks.getD 0 default)
    (by decide) (by decide) (by decide +kernel) (by decide) (by decide) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (Or.inl (by decide +kernel)) (by decide +kernel)
    (.owed (by decide +kernel) (by decide +kernel))

/-- info: 'Workflow.Witnesses.ReportRefusals.Running.moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moves

/-- (d) The state before and the result keep the contracts on open runs; the fact's report reads no owe, since none
is owed before it. -/
theorem contracts : RunsContract before ∧ RunsContract after ∧ ActsOweRunOpen step before acts :=
  ⟨⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩,
    ⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩,
    fun h => absurd h (by decide), fun _ o ho => absurd ho List.not_mem_nil, trivial⟩

/-- info: 'Workflow.Witnesses.ReportRefusals.Running.contracts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms contracts

/-- `b`'s tester's pass of `a`, at `b`'s joined head. -/
def bPass : Report :=
  { sendOf bRun with
    key := "test-b3", commit := "hb0", verdict := VerdictPass, summary := "a passes", body := "{\"test\":3}",
    write := WriteWritten, record := "rec-b", version := 1, session := "s-b" }

/-- (e) The control: before `c`'s failure, `a` passed, the core takes `bPass` and `b` moves (M3). -/
theorem control (reaches : Notice → Prop) :
    RunSends bRun bPass ∧ Taken before bPass ∧ ReportOpen before bTask ∧ NextMove reaches before bTask := by
  have hs : RunSends bRun bPass := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have hT : Taken before bPass := by decide +kernel
  have hTL : Taken (loadFor before bTask) bPass := by decide +kernel
  have hO : ReportOpen before bTask :=
    ⟨bRun, by decide +kernel, rfl, rfl, rfl, Or.inl (by decide +kernel), bPass, hs, hTL⟩
  exact ⟨hs, hT, hO, .report (by decide) (by decide) hO⟩

/-- info: 'Workflow.Witnesses.ReportRefusals.Running.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Running

/-! ## 4. `HANDOFF_HEAD_REQUIRED`: a person's approval with no head

Rule 16b stays in the copy (the owner's answer of 2026-12-20 14:20:07Z,
dispatch://INFRA-6532/ask/d7ac437a-6480-4429-98db-84d028967abc): Go refuses a pass that records no head from the
first release, which plan task t-head-required adds to Go. Go today takes the headless approval's pass: it records a
person's review at the commit its webhook carried (`workflow/review.go:1175`, `:1323-1328`), which the intake reads
with no check (`intake/decode.go:1510`). `violates_approvalsHeaded` shows the state is the one `ApprovalsHeaded` rules
out once it joins the contract.
-/

namespace Headless

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-9/impl", implements := true }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "LEG-9/reviewer", attests := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-9/merger" }

/-- `a` implements and is done at `a1`. -/
def inputA : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }] }

/-- `m` implements nothing: it needs `a`, joined at `a1` on its head `m1`, its line a review that attests `a`, then
the merge; it has no pull request of its own. It stands at its review. -/
def reviewer : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["a"],
    joinedHead := "m1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1 }

/-- `m`'s reviewer's open run, entry 1. -/
def mRun : OpenRun :=
  { (default : OpenRun) with
    generation := 2, task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer", entry := 1 }

/-- `m`'s reviewer works, its run's start delivered, its row not written; the issue's pull request is open at `m1`. -/
def before : State :=
  { (default : State) with
    issue := "LEG-9", tree := "LEG-9", generation := 2, owner := "LEG-9/architect", attests := true, movedAt := 100,
    lastEffect := 9, runningAgentsKnown := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "m1", number := 9, task := "m" },
    tasks := [inputA, reviewer],
    runs := [{ (default : Run) with
               task := "a", place := 1, role := Implementer, claim := "LEG-9/impl", entry := 1, given := true },
             { (default : Run) with
               task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer", entry := 1, given := true }],
    entries := [{ role := Implementer, entry := 1 }, { role := Reviewer, entry := 1 }],
    openRuns := [mRun] }

/-- A person's approval of the issue's pull request whose webhook carried no commit: its head is empty. -/
def approvalNoHead : ReviewFact :=
  { task := "m", pull := 0, state := DecisionApproved, decides := true, head := "", body := "looks right",
    byApp := false, byReviewer := false, answered := false, earlierByTime := false, hasId := true, fresh := true,
    refusal := "", refusalLasts := false, inRound := true, entryStands := false }

/-- The engine's review handler's write: the approval on `m`'s row; it does not stand (`approvalStands` reads a
head), so the round stays open. -/
def reviewed : State := (reviewHandler before 200 approvalNoHead).1

def acts : List Act := [.write reviewed]

/-- The fact's result. -/
def after : State := factOf step before acts 300 [] []

/-- The plan's needs: `m` needs `a`. -/
def rank (x : String) : Nat := if x = "a" then 0 else 1

theorem before_inv : Inv before := by rr_inv rank

/-- info: 'Workflow.Witnesses.ReportRefusals.Headless.before_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms before_inv

/-- The fact meets its contract: the engine's review handler (`EngineWrite.reviewHandler`), then its close. -/
theorem acts_ok : FactActs step 300 [] [] before [] acts := by
  refine ⟨trivial, _, [], EngineWrite.reviewHandler before 200 approvalNoHead (by decide +kernel)
    (by unfold RoundFresh; dsimp only; intro _ _ _ himpl; exact absurd himpl (by decide +kernel)) (by decide +kernel),
    by rr_contract rank, by decide +kernel, by decide +kernel, ?_⟩
  exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- info: 'Workflow.Witnesses.ReportRefusals.Headless.acts_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_ok

theorem after_inv : Inv after := by rr_inv rank

/-- info: 'Workflow.Witnesses.ReportRefusals.Headless.after_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms after_inv


/-- The close changes nothing: the fact's result is the review handler's write. -/
theorem after_eq : after = reviewed := by decide +kernel

/-- info: 'Workflow.Witnesses.ReportRefusals.Headless.after_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms after_eq


/-- (a) `m` stands idle at its review, whose pass records a head, with no pull request of its own; its row holds a
person's approval of no head and is not completed; its run is open and its report owed, no start owed. -/
theorem configuration :
    after.tasks = [inputA, reviewer] ∧ after.openRuns = [mRun] ∧ reviewer.pullState = "" ∧
      (rowAt after.rows "m" 1 Reviewer).decision.state = DecisionApproved ∧
      (rowAt after.rows "m" 1 Reviewer).decision.head = "" ∧ (rowAt after.rows "m" 1 Reviewer).decision.person = true ∧
      (rowAt after.rows "m" 1 Reviewer).completed = 0 ∧ Idle reviewer ∧
      ¬ Unstarted reviewer ∧ phaseAt reviewer = Reviewing ∧ ReportOwed after reviewer ∧ ¬ StartOwed after reviewer := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/--
info: 'Workflow.Witnesses.ReportRefusals.Headless.configuration' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms configuration

/-- (b) Every completion `m`'s run can send is refused by rule 16b, whatever commit it names: the pass records the
approval's head, which is empty (`headless_approval`). -/
theorem refused : ∀ r, RunSends mRun r → ¬ Taken after r := by
  intro r hr hT
  have hne : r.task ≠ "" := by rw [hr.1]; decide
  obtain ⟨ht, hrow, -, hst, hc⟩ := case_same after (sameRun_of_sends hr) hne
  have hcur : Case.current after (sendOf mRun) = true := by decide +kernel
  have hst' : Case.stands after (sendOf mRun) = Reviewing := by decide +kernel
  apply hT.2
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨?_, ?_⟩)))))))
  · show Case.current after r = true
    rw [hc, hcur]
  · show passesHeadless after (Case.task after r) (Case.stands after r) { Case.row after r with commit := r.commit } r =
      true
    rw [ht, hst, hst', hrow]
    exact headless_approval (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel)

/-- info: 'Workflow.Witnesses.ReportRefusals.Headless.refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused

/-- (c) `m` has no next move. -/
theorem stuck (reaches : Notice → Prop) : ¬ NextMove reaches after reviewer := by
  have hruns : after.openRuns = [mRun] := by decide +kernel
  refine not_nextMove_idle (by decide) (by decide) (by decide +kernel) (not_reportOpen ?_) (by decide) (by decide)
    (by decide +kernel) (by decide +kernel) (ready_inputs_no_moves (by decide +kernel))
  intro o ho _ _ _
  rw [hruns] at ho
  have ho' : o = mRun := List.mem_singleton.mp ho
  subst ho'
  rw [loadFor_eq_self (by decide +kernel)]
  exact refused

/-- info: 'Workflow.Witnesses.ReportRefusals.Headless.stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stuck

theorem not_progressing (reaches : Notice → Prop) : ¬ Progressing reaches after := fun hp =>
  stuck reaches (hp (by decide +kernel) reviewer ⟨by decide +kernel, by decide⟩)

/--
info: 'Workflow.Witnesses.ReportRefusals.Headless.not_progressing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms not_progressing

/-- The approval without a head violates the proposed loader contract. -/
theorem violates_approvalsHeaded : ¬ ApprovalsHeaded after := by
  unfold ApprovalsHeaded
  decide +kernel

/--
info: 'Workflow.Witnesses.ReportRefusals.Headless.violates_approvalsHeaded' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms violates_approvalsHeaded


/-- (d) The state before and the result keep the contracts on open runs; the fact's one act is a write. -/
theorem contracts : RunsContract before ∧ RunsContract after ∧ ActsOweRunOpen step before acts :=
  ⟨⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩,
    ⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩, trivial⟩

/-- info: 'Workflow.Witnesses.ReportRefusals.Headless.contracts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms contracts

/-- The same person's approval, of the pull request's head `m1`. -/
def approvalAtHead : ReviewFact := { approvalNoHead with head := "m1" }

def headedActs : List Act := [.write (reviewHandler before 200 approvalAtHead).1]

/-- The state the fact with the approval of `m1` leaves. -/
def headed : State := factOf step before headedActs 300 [] []

/-- The reviewer's completion at `m1`. -/
def approve : Report :=
  { sendOf mRun with
    key := "review-m1", commit := "m1", summary := "approved", body := "{\"review\":1}", write := WriteWritten,
    record := "rec-m", version := 1, session := "s-m" }

/-- (e) The control: the same fact with the approval of `m1` meets its contract, the core takes `approve` and `m`
moves (M3). -/
theorem control (reaches : Notice → Prop) :
    FactActs step 300 [] [] before [] headedActs ∧ RunSends mRun approve ∧ Taken headed approve ∧
      ReportOpen headed reviewer ∧ NextMove reaches headed reviewer := by
  have hF : FactActs step 300 [] [] before [] headedActs := by
    refine ⟨trivial, _, [], EngineWrite.reviewHandler before 200 approvalAtHead (by decide +kernel)
      (by unfold RoundFresh; dsimp only; intro _ _ _ himpl; exact absurd himpl (by decide +kernel))
      (by decide +kernel), by rr_contract rank, by decide +kernel, by decide +kernel, ?_⟩
    exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩
  have hs : RunSends mRun approve := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have hT : Taken headed approve := by decide +kernel
  have hTL : Taken (loadFor headed reviewer) approve := by decide +kernel
  have hO : ReportOpen headed reviewer :=
    ⟨mRun, by decide +kernel, rfl, rfl, by decide +kernel, Or.inl (by decide +kernel), approve, hs, hTL⟩
  exact ⟨hF, hs, hT, hO, .report (by decide) (by decide) hO⟩

/-- info: 'Workflow.Witnesses.ReportRefusals.Headless.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Headless

/-! ## A request for changes on the reviewer's own work on main -/

namespace ReviewOnMainRefused

open OnMain (implStep reviewStep mergeStep mRun rank changesRequested)

/-- The input is off main; the reviewer's own pull request has merged to main. -/
def inputA : Task := { OnMain.inputA with pullState := PullRequestOpen }

def reviewer : Task := { OnMain.reviewer with pullState := PullRequestMerged }

def before : State := { OnMain.before with tasks := [inputA, reviewer] }

def reviewed : State := (reviewHandler before 200 changesRequested).1
def acts : List Act := [.write reviewed]
def after : State := factOf step before acts 300 [] []

/-- This state is temporary. The rule in `infra-6532/g1-f3-on-r2-wip` d9909934 removes the refusal; its exclusion must
then be deleted. -/
theorem before_inv : Inv before := by rr_inv rank

/--
info: 'Workflow.Witnesses.ReportRefusals.ReviewOnMainRefused.before_inv' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms before_inv

theorem acts_ok : FactActs step 300 [] [] before [] acts := by
  refine ⟨trivial, _, [], EngineWrite.reviewHandler before 200 changesRequested (by decide +kernel)
    (by unfold RoundFresh; dsimp only; intro _ _ _ himpl; exact absurd himpl (by decide +kernel)) (by decide +kernel),
    by rr_contract rank, by decide +kernel, by decide +kernel, ?_⟩
  exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/--
info: 'Workflow.Witnesses.ReportRefusals.ReviewOnMainRefused.acts_ok' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms acts_ok

theorem configuration :
    Inv after ∧ after.tasks = [inputA, reviewer] ∧ after.openRuns = [mRun] ∧ onMain reviewer = true ∧
      (rowAt after.rows "m" 1 Reviewer).decision.state = DecisionChangesRequested ∧
      (rowAt after.rows "m" 1 Reviewer).completed = 0 ∧ Idle reviewer ∧ ¬ Unstarted reviewer ∧
      phaseAt reviewer = Reviewing ∧ ReportOwed after reviewer ∧ ¬ StartOwed after reviewer := by
  refine ⟨by rr_inv rank, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/--
info: 'Workflow.Witnesses.ReportRefusals.ReviewOnMainRefused.configuration' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms configuration

theorem refused : ∀ r, RunSends mRun r → ¬ Taken after r := by
  intro r hr hT
  have hne : r.task ≠ "" := by rw [hr.1]; decide
  obtain ⟨ht, hrow, -, -, hc⟩ := case_same after (sameRun_of_sends hr) hne
  have hcur : Case.current after (sendOf mRun) = true := by decide +kernel
  apply hT.2
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))
  show AttestRules.attestCode after (Case.task after r) (Case.row after r) (Case.entry after r) r
    (Case.current after r) (Case.late after r) ≠ ""
  rw [hc, hcur, ht, hrow]
  unfold AttestRules.attestCode
  split
  · decide
  rename_i h
  refine False.elim (h ⟨rfl, ?_⟩)
  unfold AttestRules.OwnOnMain
  exact ⟨by decide +kernel, Or.inr ⟨by decide +kernel, by decide +kernel⟩⟩

/--
info: 'Workflow.Witnesses.ReportRefusals.ReviewOnMainRefused.refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms refused

theorem stuck (reaches : Notice → Prop) : ¬ NextMove reaches after reviewer := by
  have hruns : after.openRuns = [mRun] := by decide +kernel
  refine not_nextMove_idle (by decide) (by decide) (by decide +kernel) (not_reportOpen ?_) (by decide) (by decide)
    (by decide +kernel) (by decide +kernel) (ready_inputs_no_moves (by decide +kernel))
  intro o ho _ _ _
  rw [hruns] at ho
  have ho' : o = mRun := List.mem_singleton.mp ho
  subst ho'
  rw [loadFor_eq_self (by decide +kernel)]
  exact refused

/-- info: 'Workflow.Witnesses.ReportRefusals.ReviewOnMainRefused.stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stuck

theorem not_progressing (reaches : Notice → Prop) : ¬ Progressing reaches after := fun hp =>
  stuck reaches (hp (by decide +kernel) reviewer ⟨by decide +kernel, by decide⟩)

/--
info: 'Workflow.Witnesses.ReportRefusals.ReviewOnMainRefused.not_progressing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms not_progressing

theorem contracts : RunsContract before ∧ RunsContract after ∧ ActsOweRunOpen step before acts :=
  ⟨⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩,
    ⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩, trivial⟩

/--
info: 'Workflow.Witnesses.ReportRefusals.ReviewOnMainRefused.contracts' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms contracts

def offMain : State := { after with tasks := [inputA, { reviewer with pullState := PullRequestOpen }] }

theorem control (reaches : Notice → Prop) :
    RunSends mRun OnMain.failA ∧ Taken offMain OnMain.failA ∧
      ReportOpen offMain { reviewer with pullState := PullRequestOpen } ∧
      NextMove reaches offMain { reviewer with pullState := PullRequestOpen } := by
  have hs : RunSends mRun OnMain.failA := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have hT : Taken offMain OnMain.failA := by decide +kernel
  have hTL : Taken (loadFor offMain { reviewer with pullState := PullRequestOpen }) OnMain.failA := by decide +kernel
  have hO : ReportOpen offMain { reviewer with pullState := PullRequestOpen } :=
    ⟨mRun, by decide +kernel, rfl, rfl, by decide +kernel, Or.inl (by decide +kernel), OnMain.failA, hs, hTL⟩
  exact ⟨hs, hT, hO, .report (by decide) (by decide) hO⟩

/--
info: 'Workflow.Witnesses.ReportRefusals.ReviewOnMainRefused.control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control

end ReviewOnMainRefused

/-! ## The merger's run with no pull request -/

namespace NothingToMerge

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }
def mergeTask : Task := { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning }
def mergerRun : Run :=
  { (default : Run) with
    task := "m", place := 1, role := Merger, claim := "m", entry := 1, given := true, phase := Merging }
def mergerOpenRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 1, role := Merger, claim := "m", entry := 1 }

/-- The `ProgressCloseCx.mergeOwed` fixture, copied without importing `ProgressClose`. -/
def mergeOwed : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mergeTask], runningAgentsKnown := true, lastEffect := 2,
    pullRequest := { (default : PullRequest) with head := "hp" }, runs := [mergerRun], openRuns := [mergerOpenRun] }

/-- `mergeOwed` with the merging task's own pull request open at `hp` (its record task named, so the report of `m` loads
it, `loadFor`). -/
def mergeOwedOpen : State :=
  { mergeOwed with
    pullRequest := { (default : PullRequest) with head := "hp", state := PullRequestOpen, task := "m" } }

def mergerReport : Report :=
  { (default : Report) with
    key := "merger-1", claim := "m", role := Merger, task := "m", generation := 3, serving := 3, entry := 1,
    commit := "hp", write := WriteWritten, record := "rec", version := 1, session := "s" }

theorem configuration :
    Inv mergeOwed ∧ Idle mergeTask ∧ ¬ Unstarted mergeTask ∧ ¬ StartOwed mergeOwed mergeTask ∧
      ReportOwed mergeOwed mergeTask ∧ mergeOwed.pullRequest.state = "" ∧
      RunsContract mergeOwed := by
  refine ⟨by rr_inv (fun _ => 0), ?_, ?_, ?_, ?_, rfl, ?_⟩
  all_goals first
    | exact ⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩
    | decide +kernel

/--
info: 'Workflow.Witnesses.ReportRefusals.NothingToMerge.configuration' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms configuration

theorem refused : ∀ r, RunSends mergerOpenRun r → ¬ Taken (loadFor mergeOwed mergeTask) r := by
  intro r hr hT
  have hne : r.task ≠ "" := by rw [hr.1]; decide
  obtain ⟨-, -, -, hst, hc⟩ := case_same (loadFor mergeOwed mergeTask) (sameRun_of_sends hr) hne
  apply hT.2
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))))))
  refine ⟨?_, ?_, hr.2.1, by decide +kernel⟩
  · change Case.current (loadFor mergeOwed mergeTask) r = true
    rw [hc]
    decide +kernel
  · rw [hst]
    decide +kernel

/-- info: 'Workflow.Witnesses.ReportRefusals.NothingToMerge.refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused

theorem stuck (reaches : Notice → Prop) : ¬ NextMove reaches mergeOwed mergeTask := by
  have hr : ¬ ReportOpen mergeOwed mergeTask := not_reportOpen (by
    intro o ho _ _ _
    have ho' : o = mergerOpenRun := List.mem_singleton.mp ho
    subst ho'
    exact refused)
  intro h
  cases h with
  | owed _ ho => exact (by decide +kernel : ¬ StartOwed mergeOwed mergeTask) ho
  | held _ _ hw _ _ _ _ _ => exact absurd hw (by decide)
  | report _ _ ho => exact hr ho
  | read ha _ => exact absurd ha (by decide)
  | join _ hw => exact absurd hw (by decide)
  | waitsOn ha _ _ => exact absurd ha (by decide)
  | waitsOnInput _ _ ha _ _ _ _ _ _ _ _ _ => exact absurd ha (by decide +kernel)
  | needsWait hu _ _ _ _ => exact absurd hu (by decide)
  | notice _ hn _ =>
    cases hn with
    | acceptance _ hp => exact absurd hp (by decide)
    | pullRequestElsewhere _ hp _ => exact absurd hp (by decide)
    | mergedIntoIssueBase _ _ hp _ => exact absurd hp (by decide)
    | closeHeld _ _ hp _ _ => exact absurd hp (by decide)
    | pullRequestClosed _ _ hp => exact absurd hp (by decide)
    | reviewRound _ hp _ => exact absurd hp (by decide)
  | mergeQueued hq => exact absurd hq.2.2 (by decide)
  | startReady hu _ => exact absurd hu (by decide)

/-- info: 'Workflow.Witnesses.ReportRefusals.NothingToMerge.stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stuck

theorem control (reaches : Notice → Prop) :
    RunSends mergerOpenRun mergerReport ∧ Taken mergeOwedOpen mergerReport ∧ ReportOpen mergeOwedOpen mergeTask ∧
      NextMove reaches mergeOwedOpen mergeTask := by
  have hs : RunSends mergerOpenRun mergerReport := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have hT : Taken mergeOwedOpen mergerReport := by decide +kernel
  have hTL : Taken (loadFor mergeOwedOpen mergeTask) mergerReport := by decide +kernel
  have hO : ReportOpen mergeOwedOpen mergeTask :=
    ⟨mergerOpenRun, List.mem_singleton_self _, rfl, rfl, rfl, Or.inl (by decide +kernel), mergerReport, hs, hTL⟩
  exact ⟨hs, hT, hO, .report (by decide) (by decide) hO⟩

/-- info: 'Workflow.Witnesses.ReportRefusals.NothingToMerge.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end NothingToMerge

/-! ## A closed pull request scoped to a different task

The state that only the present `Inv` admits, which LEGION's LoadedM3 closes by loading M3 on the state read for the
task (option (a), 2026-12-20 14:46:47Z): the fact keeps `Inv`, and in its result an implementer's report is owed while
the issue's pull request is another task's and closed. Rule 14c's `Settled` reads that pull request
(`AttestRules.lean:113-128`), so every completion of the run is refused, and the scoped M7 does not count it. Go never
reads a report against another task's pull request: the completion route loads the reporting run's own pull request
(`api/handoff_position.go:196-204`, `corerun/workflowcore/load.go:318-327,619-635`). `control` is the state with the
task's own pull request, where the completion is taken.
-/

namespace ForeignClosed

def task : Task := { Closed.aTask with pullState := PullRequestOpen, pullHead := "h1" }
def other : Task := { (default : Task) with id := "z", state := TaskDone }
def before : State :=
  { Closed.before with tasks := [task, other], pullRequest := { Closed.openPull with task := "z" } }
def closedWrite : State :=
  { before with pullRequest := { before.pullRequest with state := PullRequestClosed } }
def acts : List Act := [.write closedWrite]
def after : State := factOf step before acts 300 [] []

theorem before_inv : Inv before := by rr_inv (fun _ => 0)

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.ForeignClosed.before_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms before_inv

theorem acts_ok : FactActs step 300 [] [] before [] acts := by
  refine ⟨trivial, _, [], EngineWrite.gitHub before closedWrite (fun _ h _ => absurd h (by decide +kernel))
    ⟨fun h => absurd h (by decide +kernel), fun _ _ _ => rfl, by decide +kernel, by decide +kernel, rfl⟩
    (gitHubKeepsOwn_of_recorded (Or.inr (Or.inr rfl))), by rr_contract (fun _ => 0),
    by decide +kernel, by decide +kernel, ?_⟩
  exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.ForeignClosed.acts_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_ok

theorem configuration :
    Inv after ∧ task ∈ after.tasks ∧ other ∈ after.tasks ∧ after.pullRequest.task = other.id ∧
      after.pullRequest.state = PullRequestClosed ∧ task.pullState = PullRequestOpen ∧ Idle task ∧ ¬ Unstarted task ∧
      ¬ StartOwed after task ∧ ReportOwed after task ∧ RunsContract after := by
  refine ⟨by rr_inv (fun _ => 0), ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  all_goals first
    | exact ⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩
    | decide +kernel

/--
info: 'Workflow.Witnesses.ReportRefusals.ForeignClosed.configuration' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms configuration

theorem refused : ∀ r, RunSends Closed.aRun r → ¬ Taken after r := by
  intro r hr hT
  have hne : r.task ≠ "" := by rw [hr.1]; decide
  obtain ⟨ht, -, -, -, hc⟩ := case_same after (sameRun_of_sends hr) hne
  have hcur : Case.current after (sendOf Closed.aRun) = true := by decide +kernel
  have hst : standing (Case.task after (sendOf Closed.aRun)) = Implementing := by decide +kernel
  apply hT.2
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))
  show AttestRules.attestCode after (Case.task after r) (Case.row after r) (Case.entry after r) r
    (Case.current after r) (Case.late after r) ≠ ""
  rw [hc, hcur, ht]
  exact attestCode_closed hst (by decide +kernel)

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.ForeignClosed.refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused

/-- **The old M3 was false here**: had M3 read the completion on the unloaded fact result (`Taken after`, the copy
before LEGION's option (a) of 2026-12-20 14:46:47Z), no completion of `a`'s run is taken — every one is refused
`HANDOFF_NO_PULL_REQUEST` on the issue's pull request, which is `z`'s and closed (`refused`). So the copy before (a) left
`a` with no report move. -/
theorem old_m3_false :
    ¬ ∃ o ∈ after.openRuns, o.task = task.id ∧ o.place = task.«at» ∧ o.generation = after.generation ∧
      ((rowAt after.rows task.id task.«at» o.role).completed = 0 ∨ ¬ WaitsAfterReport task) ∧
      ∃ r, RunSends o r ∧ Taken after r := by
  rintro ⟨o, ho, h1, h2, h3, -, r, hr, hT⟩
  rw [show after.openRuns = [Closed.aRun] from by decide +kernel] at ho
  have ho' : o = Closed.aRun := List.mem_singleton.mp ho
  subst ho'
  exact refused r hr hT

/--
info: 'Workflow.Witnesses.ReportRefusals.ForeignClosed.old_m3_false' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms old_m3_false

/-- **With option (a), `a` now moves by M3**: `loadFor` loads `a`'s own pull request (open at `h1`), so the report step
takes `a`'s completion and the new M3 counts it, though the fact's loaded pull request is `z`'s and closed. This is the
gap option (a) closes. -/
theorem moves (reaches : Notice → Prop) : NextMove reaches after task := by
  have hs : RunSends Closed.aRun Closed.done := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have hTL : Taken (loadFor after task) Closed.done := by decide +kernel
  have hO : ReportOpen after task :=
    ⟨Closed.aRun, by decide +kernel, rfl, rfl, by decide +kernel, Or.inl (by decide +kernel), Closed.done, hs, hTL⟩
  exact .report (by decide +kernel) (by decide +kernel) hO

/-- info: 'Workflow.Witnesses.ReportRefusals.ForeignClosed.moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moves

theorem contracts : RunsContract before ∧ ActsOweRunOpen step before acts :=
  ⟨⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩, trivial⟩

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.ForeignClosed.contracts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms contracts

def scopedToTask : State := { after with pullRequest := { Closed.openPull with task := "a" } }

theorem control (reaches : Notice → Prop) :
    Taken scopedToTask Closed.done ∧ ReportOpen scopedToTask task ∧ NextMove reaches scopedToTask task := by
  have hs : RunSends Closed.aRun Closed.done := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have hT : Taken scopedToTask Closed.done := by decide +kernel
  have hTL : Taken (loadFor scopedToTask task) Closed.done := by decide +kernel
  have hO : ReportOpen scopedToTask task :=
    ⟨Closed.aRun, by decide +kernel, rfl, rfl, by decide +kernel, Or.inl (by decide +kernel), Closed.done, hs, hTL⟩
  exact ⟨hT, hO, .report (by decide) (by decide) hO⟩

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.ForeignClosed.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control


end ForeignClosed

/-! ## An implementer's own not-yet-passed head

This fact meets the present `Inv`, but its implementation step has both `implements` and `attests` set. Go's loader
does not produce that pair: it derives `implements` from the implementation type and `attests` from the testing or
review types (`corerun/workflowcore/line.go:156-176`, `record/attestations.go:17-19`). The fixture exposes that
loader-contract gap; it is not evidence of a production stall.
-/

namespace SelfHead

def implStep : LineStep := { Closed.implStep with attests := true }
def task : Task := { Closed.aTask with line := [implStep], pullState := PullRequestOpen, pullHead := "h1" }
def run : OpenRun := Closed.aRun

def before : State := { Closed.before with attests := true, tasks := [task] }
def after : State := factOf step before [] 300 [] []

theorem before_inv : Inv before := by rr_inv (fun _ => 0)

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.SelfHead.before_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms before_inv

theorem acts_ok : FactActs step 300 [] [] before [] [] := by
  exact ⟨rfl, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.SelfHead.acts_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_ok

theorem configuration :
    Inv after ∧ task ∈ after.tasks ∧ Idle task ∧ ¬ Unstarted task ∧ ¬ StartOwed after task ∧
      ReportOwed after task ∧ task.passedHead = "" ∧ ¬ HeadRecordedAt task ∧
      attestedInputs after task task.«at» = [task.id] ∧
      (completionInputs after task task.«at»).2 = false ∧ joinIds after.tasks task = [] ∧
      RunsContract after := by
  refine ⟨by rr_inv (fun _ => 0), ?_, ?_, ?_, ?_, ?_, rfl, not_headRecordedAt_one task (by decide) rfl,
    ?_, ?_, ?_, ?_⟩
  all_goals first
    | exact ⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩
    | decide +kernel

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.SelfHead.configuration' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms configuration

theorem refused : ∀ r, RunSends run r → ¬ Taken after r := by
  intro r hr hT
  have hne : r.task ≠ "" := by rw [hr.1]; decide
  obtain ⟨ht, -, -, -, hc⟩ := case_same after (sameRun_of_sends hr) hne
  have hcur : Case.current after (sendOf run) = true := by decide +kernel
  have hw : (Case.task after (sendOf run)).wait = "" := by decide +kernel
  have hl : Case.late after r = false := late_idle (by rw [ht]; exact hw)
  apply hT.2
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))
  show AttestRules.attestCode after (Case.task after r) (Case.row after r) (Case.entry after r) r
    (Case.current after r) (Case.late after r) ≠ ""
  rw [hl, hc, hcur, ht]
  exact attestCode_running (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl (by decide +kernel)

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.SelfHead.refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused

theorem stuck (reaches : Notice → Prop) : ¬ NextMove reaches after task := by
  have hruns : after.openRuns = [run] := by decide +kernel
  refine not_nextMove_idle (by decide) (by decide) (by decide +kernel) (not_reportOpen ?_) (by decide) (by decide)
    (by decide +kernel) (by decide +kernel) (ready_inputs_no_moves (by decide +kernel))
  intro o ho _ _ _
  rw [hruns] at ho
  have ho' : o = run := List.mem_singleton.mp ho
  subst ho'
  rw [loadFor_eq_self (by decide +kernel)]
  exact refused

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.SelfHead.stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stuck

theorem not_progressing (reaches : Notice → Prop) : ¬ Progressing reaches after := fun hp =>
  stuck reaches (hp (by decide +kernel) task ⟨by decide +kernel, by decide⟩)

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.SelfHead.not_progressing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_progressing

theorem contracts : RunsContract before ∧ ActsOweRunOpen step before [] :=
  ⟨⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩, trivial⟩

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.SelfHead.contracts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms contracts

def recordedTask : Task := { task with passedHead := "h1" }
def recorded : State := { after with tasks := [recordedTask] }
def completion : Report := Closed.done

theorem control (reaches : Notice → Prop) :
    RunSends run completion ∧ Taken recorded completion ∧ ReportOpen recorded recordedTask ∧
      NextMove reaches recorded recordedTask := by
  have hs : RunSends run completion := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have hT : Taken recorded completion := by decide +kernel
  have hTL : Taken (loadFor recorded recordedTask) completion := by decide +kernel
  have hO : ReportOpen recorded recordedTask :=
    ⟨run, by decide +kernel, rfl, rfl, by decide +kernel, Or.inl (by decide +kernel), completion, hs, hTL⟩
  exact ⟨hs, hT, hO, .report (by decide) (by decide) hO⟩

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.SelfHead.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end SelfHead

/-! ## Control: an attester's unpassed input has no next move -/

namespace RunningNoInput

/-- `m` reviews on main, with changes requested, and is the unpassed need of `z`. -/
def input : Task := { ReviewOnMainRefused.reviewer with line := [OnMain.reviewStep] }
def dependent : Task :=
  { Running.bTask with
    id := "z", needs := ["m"], joinedHead := "z1",
    joinedInputs := [{ key := "a", head := "a1" }, { key := "m", head := "m0" }] }
def testerRun : OpenRun :=
  { (default : OpenRun) with generation := 2, task := "z", place := 1, role := Tester, claim := "q", entry := 1 }
def state : State :=
  { ReviewOnMainRefused.after with
    tasks := [ReviewOnMainRefused.inputA, input, dependent],
    pullRequest := { ReviewOnMainRefused.after.pullRequest with state := PullRequestMerged },
    runs := ReviewOnMainRefused.before.runs ++
      [{ (default : Run) with task := "z", place := 1, role := Tester, claim := "q", entry := 1, given := true }],
    entries := [{ role := Implementer, entry := 1 }, { role := Reviewer, entry := 1 }, { role := Tester, entry := 1 }],
    openRuns := [OnMain.mRun, testerRun] }

def rank (x : String) : Nat := if x = "a" then 0 else if x = "m" then 1 else 2

theorem configuration :
    Inv state ∧ Idle dependent ∧ (completionInputs state dependent dependent.«at»).2 = false ∧
      input.id ∈ joinIds state.tasks dependent ∧ stepsPassed input = false ∧ ReportOwed state dependent ∧
      RunsContract state := by
  refine ⟨by rr_inv rank, ?_, ?_, ?_, ?_, ?_, ?_⟩
  all_goals first
    | exact ⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩
    | decide +kernel

/--
info: 'Workflow.Witnesses.ReportRefusals.RunningNoInput.configuration' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms configuration

theorem input_refused : ∀ r, RunSends OnMain.mRun r → ¬ Taken state r := by
  intro r hr hT
  have hne : r.task ≠ "" := by rw [hr.1]; decide
  obtain ⟨ht, hrow, -, -, hc⟩ := case_same state (sameRun_of_sends hr) hne
  have hcur : Case.current state (sendOf OnMain.mRun) = true := by decide +kernel
  apply hT.2
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))
  show AttestRules.attestCode state (Case.task state r) (Case.row state r) (Case.entry state r) r
    (Case.current state r) (Case.late state r) ≠ ""
  rw [hc, hcur, ht, hrow]
  unfold AttestRules.attestCode
  split
  · decide
  rename_i h
  refine False.elim (h ⟨rfl, ?_⟩)
  unfold AttestRules.OwnOnMain
  exact ⟨by decide +kernel, Or.inr ⟨by decide +kernel, by decide +kernel⟩⟩

/--
info: 'Workflow.Witnesses.ReportRefusals.RunningNoInput.input_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms input_refused

theorem tester_refused : ∀ r, RunSends testerRun r → ¬ Taken (loadFor state dependent) r := by
  intro r hr hT
  have hne : r.task ≠ "" := by rw [hr.1]; decide
  obtain ⟨ht, -, -, -, hc⟩ := case_same (loadFor state dependent) (sameRun_of_sends hr) hne
  have hcur : Case.current (loadFor state dependent) (sendOf testerRun) = true := by decide +kernel
  have hw : (Case.task (loadFor state dependent) (sendOf testerRun)).wait = "" := by decide +kernel
  have hl : Case.late (loadFor state dependent) r = false := late_idle (by rw [ht]; exact hw)
  apply hT.2
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))
  show AttestRules.attestCode (loadFor state dependent) (Case.task (loadFor state dependent) r)
    (Case.row (loadFor state dependent) r) (Case.entry (loadFor state dependent) r) r
    (Case.current (loadFor state dependent) r) (Case.late (loadFor state dependent) r) ≠ ""
  rw [hl, hc, hcur, ht]
  exact attestCode_running (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl (by decide +kernel)

/--
info: 'Workflow.Witnesses.ReportRefusals.RunningNoInput.tester_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms tester_refused

theorem input_stuck (reaches : Notice → Prop) : ¬ NextMove reaches state input := by
  refine not_nextMove_idle (by decide) (by decide) (by decide +kernel) (not_reportOpen ?_) (by decide) (by decide)
    (by decide +kernel) (by decide +kernel) (ready_inputs_no_moves (by decide +kernel))
  intro o ho hid _ _
  simp only [state, List.mem_cons] at ho
  rcases ho with rfl | rfl | ho
  · rw [loadFor_eq_self (by decide +kernel)]; exact input_refused
  · exact False.elim ((by decide : testerRun.task ≠ input.id) hid)
  · exact absurd ho (by simp)

/--
info: 'Workflow.Witnesses.ReportRefusals.RunningNoInput.input_stuck' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms input_stuck

theorem control (reaches : Notice → Prop) :
    ¬ NextMove reaches state input ∧ ¬ NextMove reaches state dependent := by
  refine ⟨input_stuck reaches, ?_⟩
  have unique : ∀ u ∈ state.tasks, u.id ∈ joinIds state.tasks dependent →
      (stepsPassed u = false ∨ u.passedHead = "") → u = input := by decide +kernel
  refine not_nextMove_idle (by decide) (by decide) (by decide +kernel) (not_reportOpen ?_) (by decide) (by decide)
    (by decide +kernel) (by decide +kernel) ?_
  · intro o ho hid _ _
    simp only [state, List.mem_cons] at ho
    rcases ho with rfl | rfl | ho
    · exact False.elim ((by decide : OnMain.mRun.task ≠ dependent.id) hid)
    · exact tester_refused
    · exact absurd ho (by simp)
  · intro u hu hid hbad
    rw [unique u hu hid hbad]
    exact input_stuck reaches

set_option pp.width 240 in
/-- info: 'Workflow.Witnesses.ReportRefusals.RunningNoInput.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end RunningNoInput

end Workflow.Witnesses.ReportRefusals
