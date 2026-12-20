import Cores.Workflow.Progress
import Cores.Workflow.RunsCurrent
import Cores.Workflow.Proofs
import Cores.Workflow.C5Frames

/-!
# M3's report path is open (INFRA-6532)

M3 counts an owed report only where the core's report step takes some completion its run can send (`ReportOpen`,
LEGION 2026-12-20 11:08:59Z). `report_open` builds that completion for the open run of a task that stands idle at a
step, has started, is owed no start and does not accept, and shows that `report` takes it (`Taken`), wherever the state
is none of the configurations whose every completion `report` refuses whatever the completion says:

- `NothingToMerge`: rule 16a, 409 MERGE_NO_PULL_REQUEST (the merger at a merge the record holds no pull request of),
  a named stall the guarantee states (`Close.StatedExcluded`), closed later by plan task t-g1-mnp (the merge finishes
  on the merger's report, or when its linked pull requests merge); the line's copy still carries rule 16a, which Go
  will never have;
- `ReviewOnMainRefused`: rule 14c's first clause, 409 FAILED_INPUTS_ON_MAIN (`AttestRules.OwnOnMain`: a review whose
  row requests changes on a task on main), a temporary exclusion until t-g1-f3's rule is in the copy;
- `ImplementationPullSettled`, `ReviewFailsOnMain`, `AttestingInputUnpassed`, `ApprovalHeadless`: the other
  configurations reading `report` rule by rule leaves (rule 14c's `HANDOFF_NO_PULL_REQUEST`, `FAILED_TASKS_REQUIRED`
  or `FAILED_INPUTS_ON_MAIN`, `ATTESTATION_INPUT_RUNNING`, and rule 16b's `HANDOFF_HEAD_REQUIRED`), each with LEGION.

The completion carries the run's own task, role, claim, entry and generation (`RunSends`), so the proof reads the run
contracts of `RunsCurrent.lean` (`RunRolesAtSteps`, `EntriesApart`, `GenerationAbove`, `OpenRunCurrent`, whose run is
of no phase or its step's, and `NamedTasks`).
-/

namespace Workflow
namespace Progress
namespace Close

open CaseRules

/-! ## The configurations whose every completion `report` refuses -/

/-- **Finding (nothing to merge; plan task t-g1-mnp).** The task stands idle at its merge with no start owed, its
merger's run there is open in the generation with its report owed (row not completed), and the record holds no pull
request of the issue: rule 16a refuses every completion the merger can send, 409 MERGE_NO_PULL_REQUEST, its key
unspent (`Step.lean:777-778`, `ProofsBase.report_noPull`). No other case of `NextMove` reads it: M8 needs the pull
request open, and M7's merge notices need it merged or closed. Go reaches it with a task that implements nothing,
whose needs merged to main and which has no pull request of its own (`infra-6532/mnp-nothing-to-merge-wip` 4a77078a,
`workflow/merge_nothing_to_merge_test.go`). Sami ruled on 2026-12-20 at 17:31Z that modelling this as a refusal is
wrong: a merge with nothing to merge should FINISH on the merger's report (and a merge with only linked pull requests
finish when they merge); LEGION agreed, and rule 16a is withdrawn. t-g1-mnp (MergerNoPullMain, redone, absorbing
t-g1-mr) builds that finish in Go and in the copy and removes both rule 16a and this field; the line's copy still
carries 16a until it does, so the field stays a real stall on main today. LEGION 2026-12-20 11:08:59Z (the field);
Sami and LEGION 17:31Z (the closer). -/
def NothingToMerge (s : State) (t : Task) : Prop :=
  Idle t ∧ phaseAt t = Merging ∧ ¬ StartOwed s t ∧ s.pullRequest.state = "" ∧
    ∃ o ∈ s.openRuns, o.task = t.id ∧ o.place = t.«at» ∧ o.generation = s.generation ∧ o.role = Merger ∧
      (rowAt s.rows t.id t.«at» Merger).completed = 0

instance (s : State) (t : Task) : Decidable (NothingToMerge s t) := by unfold NothingToMerge; infer_instance

/-- The exclusion of the finding `NothingToMerge`, read on the state Go loads for a report of `t` (`loadFor`): a merger
at a merge the record holds no pull request of (`t`'s own, `loadFor`'s `(loadFor s t).pullRequest.state = ""`). -/
def NoNothingToMerge (s : State) : Prop := ∀ t ∈ s.tasks, ¬ NothingToMerge (loadFor s t) t

/-- **Temporary finding (a rejection that is main's, before the reviewer completes), until t-g1-f3's rule is in the
copy; the field that excludes it is then deleted.** A task on main (`onMain`) stands idle at its review with no start
owed, the run of its step there is open in the generation with its row not completed, and that row requests changes:
rule 14c refuses every completion of the reviewer, 409 FAILED_INPUTS_ON_MAIN (`AttestRules.OwnOnMain`), and the
engine's rejection applied nothing and told the reviewer once (`engineTellOwnOnMain`). Its move is the reviewer's
approval on GitHub, which no case of `NextMove` reads. LEGION ruled at 2026-12-20 11:43:33Z and 11:46:41Z that the
rule of t-g1-f3 (`infra-6532/g1-f3-on-r2-wip` d9909934; spec v135 line 658) removes that refusal for a current tester
or reviewer failure that names a task on main, and records a defect instead, so the reviewer's completion is taken. -/
def ReviewOnMainRefused (s : State) (t : Task) : Prop :=
  Idle t ∧ phaseAt t = Reviewing ∧ ¬ StartOwed s t ∧ onMain t = true ∧
    ∃ o ∈ s.openRuns, o.task = t.id ∧ o.place = t.«at» ∧ o.generation = s.generation ∧
      (rowAt s.rows t.id t.«at» o.role).decision.state = DecisionChangesRequested ∧
      (rowAt s.rows t.id t.«at» o.role).completed = 0

instance (s : State) (t : Task) : Decidable (ReviewOnMainRefused s t) := by
  unfold ReviewOnMainRefused; infer_instance

/-- The exclusion of the temporary finding `ReviewOnMainRefused`. -/
def NoReviewOnMainRefused (s : State) : Prop := ∀ t ∈ s.tasks, ¬ ReviewOnMainRefused s t

/-- Rule 14c's `HANDOFF_NO_PULL_REQUEST` for every completion (`AttestRules.Settled`): the task stands at an
implementation step and the issue's pull request closed, or merged at no head. With LEGION. -/
def ImplementationPullSettled (s : State) (t : Task) : Prop :=
  phaseAt t = Implementing ∧
    (s.pullRequest.state = PullRequestClosed ∨ s.pullRequest.state = PullRequestMerged ∧ s.pullRequest.head = "")

instance (s : State) (t : Task) : Decidable (ImplementationPullSettled s t) := by
  unfold ImplementationPullSettled; infer_instance

/-- Rule 14c's `FAILED_TASKS_REQUIRED` or `FAILED_INPUTS_ON_MAIN` for every completion: the reviewer's row at an
attesting step requests changes, so the completion fails what it attests whatever it says (`AttestRules.Fails`), and
every input the step attests is on main, so every list of failed tasks it can name is refused. With LEGION. -/
def ReviewFailsOnMain (s : State) (t : Task) (role : String) : Prop :=
  s.attests = true ∧ isStepPlace t t.«at» = true ∧ role = Reviewer ∧
    (rowAt s.rows t.id t.«at» role).decision.state = DecisionChangesRequested ∧
    attestedInputs s t t.«at» ≠ [] ∧ ∀ i ∈ attestedInputs s t t.«at», onMain (taskOf s.tasks i).1 = true

/-- Rule 14c's `ATTESTATION_INPUT_RUNNING` for every completion: the task stands at an attesting step where an input
has not passed or has no passed head (`completionInputs`). With LEGION. -/
def AttestingInputUnpassed (s : State) (t : Task) : Prop :=
  s.attests = true ∧ isStepPlace t t.«at» = true ∧
    ¬ (attestedInputs s t t.«at» = [] ∧ (stepAt t t.«at»).1.implements = false) ∧
    (completionInputs s t t.«at»).2 = false

/-- Rule 16b's `HANDOFF_HEAD_REQUIRED` for every completion: the task's pass records a head, it stands at its review
whose row holds an approval at no head, and it has no pull request head to fall back on (`passHeadOf`). With
LEGION. -/
def ApprovalHeadless (s : State) (t : Task) (role : String) : Prop :=
  passRecordsHead s t = true ∧ phaseAt t = Reviewing ∧
    (rowAt s.rows t.id t.«at» role).decision.state = DecisionApproved ∧
    (rowAt s.rows t.id t.«at» role).decision.head = "" ∧ (t.pullState = "" ∨ t.pullHead = "")

/-! ## The completion -/

/-- A string none of `keys` is: longer than each. -/
def freshFor (keys : List String) : String :=
  String.ofList (List.replicate ((keys.map String.length).sum + 1) 'x')

theorem length_le_sum {k : String} : ∀ {keys : List String}, k ∈ keys → k.length ≤ (keys.map String.length).sum
  | [], h => absurd h List.not_mem_nil
  | a :: l, h => by
    simp only [List.map_cons, List.sum_cons]
    rcases List.mem_cons.mp h with rfl | h
    · omega
    · have := length_le_sum h; omega

theorem freshFor_ne {keys : List String} {k : String} (h : k ∈ keys) : freshFor keys ≠ k := by
  intro he
  have hl := congrArg String.length he
  simp only [freshFor, String.length_ofList, List.length_replicate] at hl
  have := length_le_sum h
  omega

theorem freshFor_nonempty (keys : List String) : freshFor keys ≠ "" := by
  intro he
  have hl := congrArg String.length he
  simp only [freshFor, String.length_ofList, List.length_replicate] at hl
  simp at hl

/-- The commit the completion names: the issue's pull request's head, else a commit no merge forward names. -/
def openCommit (s : State) : String :=
  if s.pullRequest.head ≠ "" then s.pullRequest.head
  else freshFor (s.pullRequest.mergeForward.head :: s.pullRequest.mergeForward.earlier.map (·.head))

/-- The tasks the completion of the run of role `role` names failed: none, but where its row requests changes at an
attesting step, an input the step attests that is not on main. -/
def openFailed (s : State) (t : Task) (role : String) : List String :=
  if s.attests = true ∧ isStepPlace t t.«at» = true ∧ role = Reviewer ∧
      (rowAt s.rows t.id t.«at» role).decision.state = DecisionChangesRequested then
    match (attestedInputs s t t.«at»).find? (fun i => !onMain (taskOf s.tasks i).1) with
    | some i => [i]
    | none => []
  else []

/-- The completion's body: a report where its phase ends with one its role writes (rule 15), else none. -/
def openBody (t : Task) (o : OpenRun) : String :=
  if (handoffOf (phaseAt t)).1 ≠ "" ∧ (handoffOf (phaseAt t)).2 = o.role then "done" else ""

/-- The completion the open run `o` of the task `t` sends: the run's task, role, claim, entry and generation
(`RunSends`), a key no applied report holds, the commit `openCommit`, the verdict pass, the failed tasks `openFailed`,
the body `openBody`, and the read of the head it names at the step's inputs. -/
def openCompletion (s : State) (t : Task) (o : OpenRun) : Report :=
  { (default : Report) with
    key := freshFor (s.applied.map (·.key)), claim := o.claim, role := o.role, task := o.task,
    generation := o.generation, serving := o.generation, entry := o.entry, commit := openCommit s,
    verdict := VerdictPass, failedTasks := openFailed s t o.role, body := openBody t o,
    read := { task := t.id, position := t.«at», entry := o.entry, attempt := t.joinAttempt, head := openCommit s,
              inputs := (completionInputs s t t.«at»).1 } }

theorem openCompletion_sends (s : State) (t : Task) (o : OpenRun) : RunSends o (openCompletion s t o) :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

/-! ## What the report step reads of the completion -/

theorem appliedOf_fresh : ∀ (l : List Applied) (k : String), (∀ a ∈ l, a.key ≠ k) → (appliedOf l k).2 = false
  | [], _, _ => rfl
  | a :: l, k, h => by
    rw [appliedOf_cons]
    have ha : (a.key == k) = false := by simpa using h a List.mem_cons_self
    simp only [ha, Bool.false_eq_true, ↓reduceIte]
    exact appliedOf_fresh l k fun b hb => h b (List.mem_cons_of_mem _ hb)

theorem key_fresh (l : List Applied) : (appliedOf l (freshFor (l.map (·.key)))).2 = false :=
  appliedOf_fresh l _ fun a ha he => freshFor_ne (List.mem_map.mpr ⟨a, ha, rfl⟩) he.symm

theorem replacedBy_fresh {mf : MergeForward} {c : String} (h0 : mf.head ≠ c) (h1 : ∀ e ∈ mf.earlier, e.head ≠ c) :
    (replacedBy mf c).2 = false := by
  unfold replacedBy
  have hh : (mf.head == c) = false := by simpa using h0
  simp only [hh, Bool.and_false, Bool.false_eq_true, ↓reduceIte]
  have h1' : ∀ e ∈ mf.earlier.reverse, (e.head == c) = false := fun e he => by
    simpa using h1 e (List.mem_reverse.mp he)
  generalize mf.earlier.reverse = l at h1'
  induction l with
  | nil => first | rfl | simp
  | cons e l ih =>
    simp only [List.forIn_cons, h1' e List.mem_cons_self, Bool.false_eq_true, ↓reduceIte]
    exact ih fun x hx => h1' x (List.mem_cons_of_mem _ hx)

theorem openCommit_ne (s : State) : openCommit s ≠ "" := by
  unfold openCommit
  split
  · assumption
  · exact freshFor_nonempty _

/-- Rule 14a passes the completion: its commit is the issue's pull request's head, or one no merge forward names. -/
theorem forward_open {s : State} {t : Task} {r : Report} {rep : Phase} {cur : Bool}
    (rcommit : r.commit = openCommit s) : (mergedForwardRefusal s t r rep cur).2 = false := by
  have hc : r.commit ≠ "" := by rw [rcommit]; exact openCommit_ne s
  by_cases hh : s.pullRequest.head ≠ ""
  · have he : r.commit = s.pullRequest.head := by rw [rcommit]; unfold openCommit; rw [if_pos hh]
    unfold mergedForwardRefusal
    simp [he]
  · have hh' : s.pullRequest.head = "" := by simpa using hh
    have hfr : r.commit = freshFor (s.pullRequest.mergeForward.head ::
        s.pullRequest.mergeForward.earlier.map (·.head)) := by
      rw [rcommit]; unfold openCommit; rw [if_neg hh]
    have hrb : (replacedBy s.pullRequest.mergeForward r.commit).2 = false := by
      rw [hfr]
      exact replacedBy_fresh (fun h => freshFor_ne List.mem_cons_self h.symm)
        (fun e he h => freshFor_ne (List.mem_cons_of_mem _ (List.mem_map.mpr ⟨e, he, rfl⟩)) h.symm)
    unfold mergedForwardRefusal
    simp [hh', hc, hrb]

/-- Rule 14c passes the completion: `attestCode` gives "" for a current report that is not late, of verdict pass, at
the commit `openCommit`, naming the failed tasks `openFailed`, and reading that commit at the step's inputs, wherever
the state is none of rule 14c's configurations that refuse every completion. -/
theorem attest_open {s : State} {t : Task} {u : Run} {r : Report} {role : String} {e : Int64}
    (hwait : t.wait = "") (hst : standing t = phaseAt t)
    (hX5 : ¬ (phaseAt t = Reviewing ∧ onMain t = true ∧
      (rowAt s.rows t.id t.«at» role).decision.state = DecisionChangesRequested))
    (hX1 : ¬ ImplementationPullSettled s t) (hX2 : ¬ ReviewFailsOnMain s t role)
    (hX3 : ¬ AttestingInputUnpassed s t)
    (rrole : r.role = role) (rverd : r.verdict = VerdictPass) (rcommit : r.commit = openCommit s)
    (rfailed : r.failedTasks = openFailed s t role) (rentry : r.entry = e) (hue : u.entry = e)
    (rread : r.read =
      { task := t.id, position := t.«at», entry := e, attempt := t.joinAttempt, head := openCommit s,
        inputs := (completionInputs s t t.«at»).1 }) :
    AttestRules.attestCode s t (rowAt s.rows t.id t.«at» role) u r true false = "" := by
  have hc : openCommit s ≠ "" := openCommit_ne s
  have hpf : r.verdict ≠ VerdictFail := by rw [rverd]; decide
  have hown : ¬ AttestRules.OwnOnMain t (rowAt s.rows t.id t.«at» role) r := by
    rintro ⟨hon, ⟨-, hf⟩ | ⟨hrv, hch⟩⟩
    · exact hpf hf
    · exact hX5 ⟨hst ▸ hrv, hon, hch⟩
  have hset : ¬ (standing t = Implementing ∧ AttestRules.Settled s.pullRequest r) := by
    rintro ⟨himp, hcl | ⟨hm, hh⟩⟩
    · exact hX1 ⟨hst ▸ himp, Or.inl hcl⟩
    · refine hX1 ⟨hst ▸ himp, Or.inr ⟨hm, ?_⟩⟩
      by_cases hne : s.pullRequest.head = ""
      · exact hne
      · exact absurd (show s.pullRequest.head = r.commit by rw [rcommit]; unfold openCommit; rw [if_pos hne]) hh
  unfold AttestRules.attestCode
  rw [if_neg (fun h => hown h.2), if_neg (fun h => hset h.2)]
  by_cases hA' : ¬ (s.attests = true ∧ isStepPlace t t.«at» = true)
  · have hf0 : r.failedTasks = [] := by
      rw [rfailed]; unfold openFailed; rw [if_neg (fun h => hA' ⟨h.1, h.2.1⟩)]
    rw [if_pos (fun h => hA' ⟨h.2.1, h.2.2⟩)]
    simp [hf0]
  have hA : s.attests = true ∧ isStepPlace t t.«at» = true := Decidable.of_not_not hA'
  rw [if_neg (fun h => h ⟨rfl, hA.1, hA.2⟩)]
  -- the three refusals over the named tasks
  have hmid : AttestRules.namedCode (attestedInputs s t t.«at») (rowAt s.rows t.id t.«at» role) r = "" ∧
      ¬ (r.role = Reviewer ∧ AttestRules.FailedHolds (attestedInputs s t t.«at») (rowAt s.rows t.id t.«at» role) r ∧
        (rowAt s.rows t.id t.«at» role).decision.state = DecisionApproved) ∧
      ¬ (false = false ∧ AttestRules.AllOnMain s
        (AttestRules.Names (attestedInputs s t t.«at») (rowAt s.rows t.id t.«at» role) r)) := by
    by_cases hCR : role = Reviewer ∧ (rowAt s.rows t.id t.«at» role).decision.state = DecisionChangesRequested
    · have hfails : AttestRules.Fails (rowAt s.rows t.id t.«at» role) r := Or.inr ⟨rrole.trans hCR.1, Or.inr hCR.2⟩
      have hnA : (rowAt s.rows t.id t.«at» role).decision.state ≠ DecisionApproved := by rw [hCR.2]; decide
      cases hfind : (attestedInputs s t t.«at»).find? (fun i => !onMain (taskOf s.tasks i).1) with
      | none =>
        have hall : ∀ i ∈ attestedInputs s t t.«at», onMain (taskOf s.tasks i).1 = true := by
          intro i hi
          have := List.find?_eq_none.mp hfind i hi
          simpa using this
        have hnil : attestedInputs s t t.«at» = [] := by
          by_cases hne : attestedInputs s t t.«at» = []
          · exact hne
          · exact absurd ⟨hA.1, hA.2, hCR.1, hCR.2, hne, hall⟩ hX2
        have hf0 : r.failedTasks = [] := by
          rw [rfailed]; unfold openFailed; rw [if_pos ⟨hA.1, hA.2, hCR.1, hCR.2⟩, hfind]
        refine ⟨?_, fun h => hnA h.2.2, ?_⟩
        · unfold AttestRules.namedCode
          simp [hnil, hf0, AttestRules.Distinct]
        · rintro ⟨-, hne, -⟩
          unfold AttestRules.Names at hne
          simp [hnil, hf0] at hne
      | some i =>
        have hi := List.mem_of_find?_eq_some hfind
        have hio : onMain (taskOf s.tasks i).1 = false := by
          have := List.find?_some hfind
          simpa using this
        have hf1 : r.failedTasks = [i] := by
          rw [rfailed]; unfold openFailed; rw [if_pos ⟨hA.1, hA.2, hCR.1, hCR.2⟩, hfind]
        refine ⟨?_, fun h => hnA h.2.2, ?_⟩
        · unfold AttestRules.namedCode
          have hne : attestedInputs s t t.«at» ≠ [] := List.ne_nil_of_mem hi
          simp [hf1, hne, hfails, AttestRules.Distinct, hi]
        · rintro ⟨-, -, hall⟩
          unfold AttestRules.Names at hall
          simp only [hf1, ne_eq, List.cons_ne_nil, not_false_eq_true, ↓reduceIte] at hall
          have := hall i List.mem_cons_self
          rw [hio] at this
          exact absurd this (by decide)
    · have hf0 : r.failedTasks = [] := by
        rw [rfailed]; unfold openFailed; rw [if_neg (fun h => hCR ⟨h.2.2.1, h.2.2.2⟩)]
      have hnf : ¬ AttestRules.Fails (rowAt s.rows t.id t.«at» role) r := by
        rintro (hf | ⟨hrv, hn | hch⟩)
        · exact hpf hf
        · exact hn hf0
        · exact hCR ⟨rrole ▸ hrv, hch⟩
      refine ⟨?_, ?_, ?_⟩
      · unfold AttestRules.namedCode
        simp [hf0, hnf, AttestRules.Distinct]
      · rintro ⟨-, hfh | ⟨hfl, -⟩, -⟩
        · exact hfh hf0
        · exact hnf hfl
      · rintro ⟨-, hne, -⟩
        unfold AttestRules.Names at hne
        simp [hf0, hnf] at hne
  rw [if_neg (fun h => h hmid.1), if_neg hmid.2.1, if_neg hmid.2.2]
  -- the tail: the inputs, the wait, the read and the heads
  by_cases hno : attestedInputs s t t.«at» = [] ∧ (stepAt t t.«at»).1.implements = false ∨ false = true
  · rw [if_pos hno]
  rw [if_neg hno, if_neg (by rw [hwait]; exact fun h => h rfl)]
  have hci : (completionInputs s t t.«at»).2 = true := by
    cases hci' : (completionInputs s t t.«at»).2
    · exact absurd ⟨hA.1, hA.2, fun h => hno (Or.inl h), hci'⟩ hX3
    · rfl
  rw [if_neg (by rw [hci]; decide), if_neg, if_neg]
  · rintro ⟨i, -, hold⟩
    rcases hold with h | h
    · rw [rcommit] at h; exact hc h
    · exact h (Or.inr (Or.inr (by rw [rread]; exact hc)))
  · rintro ⟨-, h⟩
    rw [rread] at h
    simp only at h
    rcases h with h | h | h | h | h | h | h
    · exact h rfl
    · exact h rfl
    · exact h hue.symm
    · exact h rentry.symm
    · exact h rfl
    · exact h rcommit.symm
    · exact h rfl

/-- Rule 16b passes the completion: its row's commit is not empty, so its pass's head is empty only at an approval at no
head with no pull request head to fall back on (`ApprovalHeadless`). -/
theorem head_open {s : State} {t : Task} {step : LineStep} {role : String} {r : Report}
    (hstep : stepAt t t.«at» = (step, true)) (hph : phaseAt t = step.phase) (rcommit : r.commit = openCommit s)
    (hX4 : ¬ ApprovalHeadless s t role) :
    passesHeadless s t (phaseAt t) { rowAt s.rows t.id t.«at» role with commit := r.commit } r ≠ true := by
  intro h
  have hc : r.commit ≠ "" := by rw [rcommit]; exact openCommit_ne s
  unfold passesHeadless at h
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  obtain ⟨⟨hrec, hhead⟩, -⟩ := h
  by_cases h1 : step.phase = Reviewing
  · by_cases h2 : (rowAt s.rows t.id t.«at» role).decision.state = DecisionApproved
    · by_cases hdh : (rowAt s.rows t.id t.«at» role).decision.head = ""
      · by_cases hps : t.pullState = ""
        · exact hX4 ⟨hrec, hph.trans h1, h2, hdh, Or.inl hps⟩
        · simp [passHeadOf, hstep, h1, h2, hdh, hps] at hhead
          exact hX4 ⟨hrec, hph.trans h1, h2, hdh, Or.inr hhead⟩
      · simp [passHeadOf, hstep, h1, h2, hdh] at hhead
    · simp [passHeadOf, hstep, h1, h2, hc] at hhead
  · simp [passHeadOf, hstep, h1, hc] at hhead

theorem taskNamed_self {tasks : List Task} {t : Task} (hN : (tasks.map (·.id)).Nodup) (ht : t ∈ tasks) :
    taskNamed tasks t.id = some t := by
  unfold taskNamed
  cases hf : tasks.find? (fun u => decide (u.id = t.id)) with
  | none =>
    exact absurd (by simp) (List.find?_eq_none.mp hf t ht)
  | some v =>
    have hu := List.find?_some hf
    have hm := List.mem_of_find?_eq_some hf
    simp only [decide_eq_true_eq] at hu
    rw [C5Frames.eq_of_ids_nodup hN hm ht hu]

theorem taskIndex_self {tasks : List Task} {t : Task} (hN : (tasks.map (·.id)).Nodup) (ht : t ∈ tasks) :
    (taskIndex tasks t.id).2 = true ∧ tasks.getD (taskIndex tasks t.id).1 default = t := by
  have h := taskIndex_rule tasks t.id
  rw [taskNamed_self hN ht] at h
  by_cases hf : (taskIndex tasks t.id).2 = true
  · rw [if_pos hf] at h
    exact ⟨hf, Option.some.inj h⟩
  · rw [if_neg hf] at h
    exact absurd h (by simp)

theorem scope_self {s : State} {t : Task} {r : Report} (hNT : NamedTasks s) (ht : t ∈ s.tasks)
    (hr : r.task = t.id) : scopeTask s r = t.id := by
  rw [scopeTask_rule]
  unfold scopeOf
  rcases hNT with h0 | hne
  · rw [if_pos h0]
    exact (h0.2 t ht).symm
  · have hn : ¬ NoPlanRows s := fun h0 => hne t ht (h0.2 t ht)
    rw [if_neg hn, if_pos (by rw [hr]; exact hne t ht)]
    exact hr

theorem entryRun_found {runs : List Run} {task : String} {place : Int64} {role : String} {u : Run}
    (h : entryRun runs task place role = (u, true)) :
    u ∈ runs ∧ u.task = task ∧ u.place = place ∧ u.role = role := by
  rw [entryRun_rule] at h
  cases hr : runThere runs task place role with
  | none => rw [hr] at h; simp at h
  | some v =>
    rw [hr] at h
    simp only [Option.getD_some, Option.isSome_some, Prod.mk.injEq, and_true] at h
    subst h
    unfold runThere highest at hr
    have hp := List.find?_some hr
    have hm := List.mem_of_find?_eq_some hr
    simp only [decide_eq_true_eq] at hp
    exact ⟨hm, hp.1.1, hp.1.2.1, hp.1.2.2⟩

theorem ownRun_self {s : State} {r : Report} {u : Run} (hE : EntriesApart s) (hu : u ∈ s.runs)
    (hc : u.claim = r.claim) (hro : u.role = r.role) (he : u.entry = r.entry) (h0 : 0 < r.entry)
    (hcl : r.claim ≠ "") : ownRun s r = some u := by
  unfold ownRun
  rw [if_neg hcl, if_pos h0]
  cases hf : s.runs.find? (fun run => decide (run.claim = r.claim ∧ run.role = r.role ∧ run.entry = r.entry)) with
  | none =>
    exact absurd (by simp [hc, hro, he]) (List.find?_eq_none.mp hf u hu)
  | some v =>
    have hp := List.find?_some hf
    have hm := List.mem_of_find?_eq_some hf
    simp only [decide_eq_true_eq] at hp
    have hv : v = u := hE v hm u hu (hp.2.1.trans hro.symm) (hp.2.2.trans he.symm) (by rw [hp.2.2]; exact h0)
    simp only [hv]

theorem stepOf_of_ok {t : Task} {p : Int64} (h : (stepAt t p).2 = true) : stepOf t p = some (stepAt t p).1 := by
  rw [stepAt_rule] at h ⊢
  cases hs : stepOf t p with
  | none => rw [hs] at h; simp at h
  | some step => rfl

theorem ne_zero_of_ok {t : Task} {p : Int64} (h : (stepAt t p).2 = true) : p ≠ 0 := by
  intro h0
  subst h0
  unfold stepAt at h
  simp at h

/-! ## The completion is taken -/

set_option maxHeartbeats 1000000 in
/-- **The run's completion is taken** (`Taken`, rule 17): for the open run `o` of a task that stands idle at a step,
is owed no start and does not accept, whose report is owed, the completion `openCompletion` passes every rule of
`report`, wherever the state is none of the configurations whose every completion `report` refuses. -/
theorem report_taken_open {s : State} {t : Task} {o : OpenRun}
    (hN : (s.tasks.map (·.id)).Nodup) (hl : s.lingers = false) (ht : t ∈ s.tasks) (hi : Idle t)
    (hs : (stepAt t t.«at»).2 = true) (hso : ¬ StartOwed s t) (hacc : phaseAt t ≠ Accepting)
    (ho : o ∈ s.openRuns) (h1 : o.task = t.id) (h2 : o.place = t.«at») (h3 : o.generation = s.generation)
    (hc : (rowAt s.rows t.id t.«at» o.role).completed = 0 ∨ ¬ WaitsAfterReport t)
    (hR1 : RunRolesAtSteps s) (hR2 : EntriesApart s) (hR3 : GenerationAbove s) (hRC : OpenRunCurrent s)
    (hNT : NamedTasks s)
    (hX0 : ¬ NothingToMerge s t) (hX5 : ¬ ReviewOnMainRefused s t)
    (hX1 : ¬ ImplementationPullSettled s t) (hX2 : ¬ ReviewFailsOnMain s t o.role)
    (hX3 : ¬ AttestingInputUnpassed s t) (hX4 : ¬ ApprovalHeadless s t o.role) :
    Taken s (openCompletion s t o) := by
  obtain ⟨hrun, hwait⟩ := hi
  have hroles := hR1 o ho h3 t ht h1.symm (by rw [h2]; exact hs)
  rw [h2] at hroles
  obtain ⟨hrole, harch⟩ := hroles
  obtain ⟨hpos, u, hU, hue, huc, huph⟩ := hRC o ho h3 t ht h1.symm h2.symm ⟨hrun, hwait⟩ hso hacc
  rw [h1, h2] at hU
  obtain ⟨huR, hut, hup, hur⟩ := entryRun_found hU
  have hwar : WaitsAfterReport t → (rowAt s.rows t.id t.«at» o.role).completed = 0 := fun hw =>
    hc.resolve_right fun h => h hw
  -- the completion's fields
  generalize hr : openCompletion s t o = r
  have rtask : r.task = t.id := by rw [← hr]; exact h1
  have rrole : r.role = o.role := by rw [← hr]; rfl
  have rclaim : r.claim = o.claim := by rw [← hr]; rfl
  have rentry : r.entry = o.entry := by rw [← hr]; rfl
  have rgen : r.generation = s.generation := by rw [← hr]; exact h3
  have rserv : r.serving = s.generation := by rw [← hr]; exact h3
  have rret : r.returnTo = 0 := by rw [← hr]; rfl
  have rwrite : r.write = "" := by rw [← hr]; rfl
  have rrate : r.rating = 0 := by rw [← hr]; rfl
  have rmust : r.mustRate = false := by rw [← hr]; rfl
  have rverd : r.verdict = VerdictPass := by rw [← hr]; rfl
  have rcommit : r.commit = openCommit s := by rw [← hr]; rfl
  have rbody : r.body = openBody t o := by rw [← hr]; rfl
  have rfailed : r.failedTasks = openFailed s t o.role := by rw [← hr]; rfl
  have rread : r.read =
      { task := t.id, position := t.«at», entry := o.entry, attempt := t.joinAttempt, head := openCommit s,
        inputs := (completionInputs s t t.«at»).1 } := by rw [← hr]; rfl
  have rkey : (appliedOf s.applied r.key).2 = false := by rw [← hr]; exact key_fresh s.applied
  -- where the completion stands
  have hscope : scopeTask s r = t.id := scope_self hNT ht rtask
  have hidx := taskIndex_self hN ht
  have hT : Case.task s r = t := by
    show s.tasks.getD (taskIndex s.tasks (scopeTask s r)).1 default = t
    rw [hscope]; exact hidx.2
  have hfound : (taskIndex s.tasks (scopeTask s r)).2 = true := by rw [hscope]; exact hidx.1
  generalize hstep : stepAt t t.«at» = q at hs hrole harch
  obtain ⟨step, ok⟩ := q
  simp only at hs hrole harch
  subst hs
  have hph : phaseAt t = step.phase := by unfold phaseAt; rw [hstep]
  have hstd : standing t = phaseAt t := by
    unfold standing
    simp [hrun, hstep, hph]
  have hstands : Case.stands s r = phaseAt t := by
    show standing (Case.task s r) = _
    rw [hT, hstd]
  have hplace : Case.place s r = t.«at» := by
    show rolePlace (Case.task s r) r.role = _
    rw [hT, rrole]
    unfold rolePlace
    simp [hstep, ← hrole]
  have hat0 : t.«at» ≠ 0 := ne_zero_of_ok (p := t.«at») (by rw [hstep])
  have hat0' : (t.«at» == 0) = false := by simpa using hat0
  have hentry : Case.entryOf s r = (u, true) := by
    show (if (Case.place s r == 0) = true then roleEntryRun s.runs r.role
      else ((Case.entryAt s r).1, (Case.entryAt s r).2)) = _
    rw [hplace, hat0']
    simp only [Bool.false_eq_true, ↓reduceIte]
    show ((entryRun s.runs (Case.task s r).id (Case.place s r) r.role).1,
      (entryRun s.runs (Case.task s r).id (Case.place s r) r.role).2) = _
    rw [hT, hplace, rrole, hU]
  have hent : Case.entry s r = u := by show (Case.entryOf s r).1 = u; rw [hentry]
  have hrow : Case.row s r = rowAt s.rows t.id t.«at» o.role := by
    show (if (Case.place s r == 0 && (Case.entryOf s r).2) = true then
      rowAt s.rows (Case.entry s r).task (Case.entry s r).place r.role
      else rowAt s.rows (Case.task s r).id (Case.place s r) r.role) = _
    rw [hplace, hat0', hT, rrole]
    simp
  have hworker : Case.worker s r = o.claim := by
    unfold Case.worker
    rw [hentry]
    simp only [Bool.not_true, Bool.and_false, Bool.false_eq_true, ↓reduceIte]
    rw [hent]; exact huc
  have hstepOf : stepOf t t.«at» = some step := by
    have := stepOf_of_ok (t := t) (p := t.«at») (by rw [hstep])
    rw [this, hstep]
  have hreported : Case.reported s r = phaseAt t := by
    show reportedPhase s r (Case.stands s r) = _
    rw [hstands, reportedPhase_rule]
    unfold reportedOf
    by_cases hcl : r.claim = ""
    · unfold ownRun
      rw [if_pos hcl]
    · rw [ownRun_self hR2 huR (huc.trans rclaim.symm) (hur.trans rrole.symm) (hue.trans rentry.symm)
        (by rw [rentry]; exact hpos) hcl]
      simp only
      by_cases hpz : u.phase = ""
      · rw [if_neg (by simpa using hpz), hut, taskNamed_self hN ht]
        simp only [Option.bind_some, hup, hstepOf, hph]
      · rw [if_pos hpz]
        rw [huph.resolve_left hpz, h2, hstep, hph]
  have hcur : Case.current s r = true := by
    show (Case.reported s r == Case.stands s r &&
      (Case.stands s r != StepPhase || runsAt s.tasks StepPhase r.role)) = true
    rw [hreported, hstands]
    simp only [beq_self_eq_true, Bool.true_and]
    by_cases hsp : phaseAt t = StepPhase
    · rw [hsp, runsAt_rule]
      simp only [bne_self_eq_false, Bool.false_or, decide_eq_true_eq]
      refine ⟨t, ht, hrun, ?_⟩
      rw [hstepOf]
      simp [← hph, hsp, rrole, hrole]
    · simp [hsp]
  have hlate : Case.late s r = false := by
    show (Case.current s r && lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r) = false
    rw [hT]
    unfold lateReviewReport
    simp [hwait, WaitAttestation]
  -- rules 1 to 8
  have hOfTask : OfTask s r := by
    refine ⟨⟨⟨by rw [rret]; decide, rkey, by rw [rwrite]; decide, by rw [rwrite]; decide⟩,
      Or.inr ⟨?_, rserv, rgen⟩⟩, ?_, hfound, ?_⟩
    · rw [rserv]
      intro h
      have h3' : (0 : Int64) < s.generation := hR3
      rw [h] at h3'
      exact absurd h3' (by decide)
    · intro h
      exact hacc (hph.trans (harch (rrole ▸ h)))
    · rw [hT, hrun]; decide
  have hJudged : Judged s r := by
    refine ⟨⟨hOfTask, Or.inr (Or.inr (Or.inr (by rw [hworker, rclaim])))⟩, ?_, ?_⟩
    · rintro ⟨⟨-, -, -, hne⟩, -⟩
      exact hne (by rw [hent, rentry, hue])
    · rintro ⟨⟨-, -, -, hne⟩, -⟩
      exact hne (by rw [hent, rentry, hue])
  refine ⟨hJudged, ?_⟩
  -- rules 9a and 10 to 16b
  have hX5' : ¬ (phaseAt t = Reviewing ∧ onMain t = true ∧
      (rowAt s.rows t.id t.«at» o.role).decision.state = DecisionChangesRequested) := by
    rintro ⟨hrv, hon, hch⟩
    exact hX5 ⟨⟨hrun, hwait⟩, hrv, hso, hon, o, ho, h1, h2, h3, hch, hwar (Or.inl hrv)⟩
  rintro (⟨hnc, -⟩ | hlg | ⟨hrt, -⟩ | hff | hatt | hbody | hrat | ⟨-, hhead⟩ | ⟨-, hm, hmr, hpr⟩ | ⟨-, hjw⟩)
  · exact hnc hcur
  · rw [hl] at hlg; exact absurd hlg (by decide)
  · rw [rret] at hrt; exact absurd hrt (by decide)
  · -- rule 14a
    unfold ForwardFenced at hff
    rw [forward_open rcommit] at hff
    exact absurd hff (by decide)
  · -- rule 14c
    unfold AttestationRefused at hatt
    rw [hrow, hent, hcur, hlate, hT] at hatt
    exact hatt (attest_open hwait hstd hX5' hX1 hX2 hX3 rrole rverd rcommit rfailed rentry hue rread)
  · -- rule 15
    unfold BodyMismatch Takes at hbody
    rw [hreported, rbody, rrole] at hbody
    unfold openBody at hbody
    by_cases hk : (handoffOf (phaseAt t)).1 ≠ "" ∧ (handoffOf (phaseAt t)).2 = o.role
    · rw [if_pos hk] at hbody
      rcases hbody with ⟨-, h⟩ | ⟨h, -⟩
      · exact absurd h (by decide)
      · exact h hk
    · rw [if_neg hk] at hbody
      rcases hbody with ⟨h, -⟩ | ⟨-, h⟩
      · exact hk h
      · exact h rfl
  · -- rule 16
    unfold RatingMismatch at hrat
    rcases hrat with ⟨-, -, h⟩ | ⟨-, h⟩
    · rw [rmust] at h; exact absurd h (by decide)
    · rw [rrate] at h; exact h rfl
  · -- rule 16b
    rw [hrow, hstands, hT] at hhead
    exact head_open hstep hph rcommit (rrole ▸ hX4) (rrole ▸ hhead)
  · -- rule 16a
    rw [hstands] at hm
    have hmo : o.role = Merger := rrole ▸ hmr
    have hc0 := hwar (Or.inr (Or.inr hm))
    rw [hmo] at hc0
    exact hX0 ⟨⟨hrun, hwait⟩, hm, hso, hpr, o, ho, h1, h2, h3, hmo, hc0⟩
  · rw [hT, hwait] at hjw
    exact absurd hjw (by decide)

/-! ## The exclusions M3 asks, and the report path open -/

/-- `P` of the open run of `t`'s step whose report is owed, `t` idle with no start owed: the shape of each state whose
owed report every completion of its run gets refused. -/
def OwedRefused (s : State) (t : Task) (P : OpenRun → Prop) : Prop :=
  Idle t ∧ ¬ StartOwed s t ∧ ∃ o ∈ s.openRuns, o.task = t.id ∧ o.place = t.«at» ∧ o.generation = s.generation ∧
    ((rowAt s.rows t.id t.«at» o.role).completed = 0 ∨ ¬ WaitsAfterReport t) ∧ P o

/-- Rule 14c's `HANDOFF_NO_PULL_REQUEST` for every completion where M7's close notice does not move the task, read on
the state Go loads for a report of `t` (`loadFor`): the task stands at an implementation step and `t`'s own pull request
(as the load rebuilds it) is closed while the fact's loaded pull request is another task's, or it is merged at no head.
Of an implementer whose own pull request closed and *is* the loaded one (`s.pullRequest.task = t.id`), M7's close notice
(`idle_direct`'s `hown` branch, `NoticeOwed.pullRequestClosed`) moves it, so that case is not here. The old
closed-elsewhere disjunct (the fact's loaded pull request closed and another task's, `s.pullRequest.state = Closed ∧
s.pullRequest.task ≠ t.id`) is removed: with `loadFor` the report reads `t`'s own pull request, so that configuration no
longer refuses `t`'s run (LEGION option (a), 2026-12-20 14:46:47Z; `Witnesses/ReportRefusals.lean`, `ForeignClosed`
moves by M3). What remains is `t`'s own pull request closed, which the copy's single pull request can hold only for the
loaded-for subject; where it is not the subject the copy cannot name the close notice, so it stays pending. -/
def PullSettledElsewhere (s : State) (t : Task) : Prop :=
  phaseAt t = Implementing ∧
    ((loadFor s t).pullRequest.state = PullRequestClosed ∧ s.pullRequest.task ≠ t.id ∨
      (loadFor s t).pullRequest.state = PullRequestMerged ∧ (loadFor s t).pullRequest.head = "")

instance (s : State) (t : Task) : Decidable (PullSettledElsewhere s t) := by
  unfold PullSettledElsewhere; infer_instance

theorem pullSettledElsewhere_of {s : State} {t : Task}
    (hown : ¬ (s.pullRequest.state = PullRequestClosed ∧ s.pullRequest.task = t.id))
    (h : ImplementationPullSettled (loadFor s t) t) : PullSettledElsewhere s t := by
  obtain ⟨hp, hcl | hm⟩ := h
  · refine ⟨hp, Or.inl ⟨hcl, fun ht => hown ⟨?_, ht⟩⟩⟩
    rw [loadFor_eq_self ht] at hcl; exact hcl
  · exact ⟨hp, Or.inr hm⟩

/-- **Finding, with LEGION (2026-12-20).** An implementer's owed report while the issue's pull request is another
task's and closed, or merged at no head: rule 14c refuses every completion of its run, 409 HANDOFF_NO_PULL_REQUEST
(`Settled` reads the state's pull request), and M7's close notice names only the task whose pull request it is. Go reads
the reporting run's own pull request at a report (`api/handoff_position.go:198-203`, `api/handoff.go:911-912`), so the
closed-elsewhere case is a gap of the copy's one pull request (`Witnesses/ReportRefusals.lean`, `ForeignClosed`); the
merged-at-no-head case is ruled out by `MergedPullHeaded` once it is a Contract clause (LEGION 14:12:38Z (B)). -/
def ImplementationPullStall (s : State) (t : Task) : Prop := OwedRefused s t fun _ => PullSettledElsewhere s t

/-- **Finding, with LEGION (2026-12-20).** A reviewer's owed report at an attesting review whose row requests changes,
every input the step attests on main: rule 14c refuses every list of failed tasks, 409 FAILED_TASKS_REQUIRED or
FAILED_INPUTS_ON_MAIN. The copy reaches it (`Witnesses/ReportRefusals.lean`, `OnMain`). -/
def ReviewInputsOnMainStall (s : State) (t : Task) : Prop := OwedRefused s t fun o => ReviewFailsOnMain s t o.role

/-- **Finding, with LEGION (2026-12-20).** An attester's owed report at its attesting step while an input has not passed
or holds no passed head: rule 14c refuses every completion, 409 ATTESTATION_INPUT_RUNNING. The copy reaches it
(`Witnesses/ReportRefusals.lean`, `Running`). -/
def AttestingInputStall (s : State) (t : Task) : Prop := OwedRefused s t fun _ => AttestingInputUnpassed s t

/-- **Finding, with LEGION (2026-12-20).** A reviewer's owed report at a review whose pass records a head, its row
holding an approval at no head and no pull request head to fall back on: rule 16b refuses every completion, 409
HANDOFF_HEAD_REQUIRED. The copy reaches it (`Witnesses/ReportRefusals.lean`, `Headless`). -/
def ApprovalHeadlessStall (s : State) (t : Task) : Prop := OwedRefused s t fun o => ApprovalHeadless s t o.role

def NoImplementationPullStall (s : State) : Prop := ∀ t ∈ s.tasks, ¬ ImplementationPullStall s t
def NoReviewInputsOnMainStall (s : State) : Prop := ∀ t ∈ s.tasks, ¬ ReviewInputsOnMainStall s t
def NoAttestingInputStall (s : State) : Prop := ∀ t ∈ s.tasks, ¬ AttestingInputStall s t
def NoApprovalHeadlessStall (s : State) : Prop := ∀ t ∈ s.tasks, ¬ ApprovalHeadlessStall s t

instance (s : State) (t : Task) (role : String) : Decidable (ReviewFailsOnMain s t role) := by
  unfold ReviewFailsOnMain; infer_instance
instance (s : State) (t : Task) : Decidable (AttestingInputUnpassed s t) := by
  unfold AttestingInputUnpassed; infer_instance
instance (s : State) (t : Task) (role : String) : Decidable (ApprovalHeadless s t role) := by
  unfold ApprovalHeadless; infer_instance
instance (s : State) (t : Task) (P : OpenRun → Prop) [DecidablePred P] : Decidable (OwedRefused s t P) := by
  unfold OwedRefused; infer_instance
instance (s : State) : Decidable (NoNothingToMerge s) := by unfold NoNothingToMerge; infer_instance
instance (s : State) : Decidable (NoReviewOnMainRefused s) := by unfold NoReviewOnMainRefused; infer_instance
instance (s : State) : Decidable (NoImplementationPullStall s) := by
  unfold NoImplementationPullStall ImplementationPullStall; infer_instance
instance (s : State) : Decidable (NoReviewInputsOnMainStall s) := by
  unfold NoReviewInputsOnMainStall ReviewInputsOnMainStall; infer_instance
instance (s : State) : Decidable (NoAttestingInputStall s) := by
  unfold NoAttestingInputStall AttestingInputStall; infer_instance
instance (s : State) : Decidable (NoApprovalHeadlessStall s) := by
  unfold NoApprovalHeadlessStall ApprovalHeadlessStall; infer_instance

/-- `OpenRunCurrent` read through `entryRun`'s found flag, which decides. -/
theorem openRunCurrent_iff (s : State) : OpenRunCurrent s ↔
    ∀ o ∈ s.openRuns, o.generation = s.generation → ∀ t ∈ s.tasks, t.id = o.task → t.«at» = o.place → Idle t →
      ¬ StartOwed s t → phaseAt t ≠ Accepting →
        0 < o.entry ∧ (entryRun s.runs o.task o.place o.role).2 = true ∧
          (entryRun s.runs o.task o.place o.role).1.entry = o.entry ∧
          (entryRun s.runs o.task o.place o.role).1.claim = o.claim ∧
          ((entryRun s.runs o.task o.place o.role).1.phase = "" ∨
            (entryRun s.runs o.task o.place o.role).1.phase = (stepAt t o.place).1.phase) := by
  unfold OpenRunCurrent
  constructor
  · intro h o ho hg t ht h1 h2 hi hso hacc
    obtain ⟨hp, u, hu, he, hc, hph⟩ := h o ho hg t ht h1 h2 hi hso hacc
    rw [hu]
    exact ⟨hp, rfl, he, hc, hph⟩
  · intro h o ho hg t ht h1 h2 hi hso hacc
    obtain ⟨hp, hf, he, hc, hph⟩ := h o ho hg t ht h1 h2 hi hso hacc
    refine ⟨hp, (entryRun s.runs o.task o.place o.role).1, ?_, he, hc, hph⟩
    rw [← hf]

instance (s : State) : Decidable (OpenRunCurrent s) := decidable_of_iff _ (openRunCurrent_iff s).symm

/-- The exclusions M3's report path reads: the named stall `NothingToMerge`, the temporary `ReviewOnMainRefused`, and
the four findings with LEGION. -/
structure ReportExcluded (s : State) : Prop where
  nothingToMerge : NoNothingToMerge s
  reviewOnMainRefused : NoReviewOnMainRefused s
  implementationPull : NoImplementationPullStall s
  reviewInputsOnMain : NoReviewInputsOnMainStall s
  attestingInput : NoAttestingInputStall s
  approvalHeadless : NoApprovalHeadlessStall s

/-- The loader's facts on runs M3's report path reads. -/
structure RunsLoaded (s : State) : Prop where
  roles : RunRolesAtSteps s
  entries : EntriesApart s
  generation : GenerationAbove s
  current : OpenRunCurrent s
  named : NamedTasks s

instance (s : State) : Decidable (RunsLoaded s) :=
  decidable_of_iff (RunRolesAtSteps s ∧ EntriesApart s ∧ GenerationAbove s ∧ OpenRunCurrent s ∧ NamedTasks s)
    ⟨fun ⟨a, b, c, d, e⟩ => ⟨a, b, c, d, e⟩, fun ⟨a, b, c, d, e⟩ => ⟨a, b, c, d, e⟩⟩

/-- The loader's facts on runs from the invariant (`Progress.inv_runs`), but `OpenRunCurrent`, which no core event keeps
(`RunsCurrentFindings.lean`) and which the guarantee carries as a premise on the fact's result. -/
theorem runsLoaded_of_inv {s : State} (h : Inv s) (hc : OpenRunCurrent s) : RunsLoaded s :=
  ⟨(inv_runs h).1, (inv_runs h).2.1, (inv_runs h).2.2.1, hc, (inv_runs h).2.2.2.2⟩

/-! ## The loader's facts, the exclusions and the completion read on `loadFor s t`

`loadFor` changes only `pullRequest` and `linked` (`Progress.lean`); these lemmas carry each fact M3's report path
reads across it. The run contracts, the Nodup of task ids and `lingers` read neither field; the exclusions that read
the pull request (`NothingToMerge`, `ImplementationPullSettled`) are read on `loadFor s t` directly, and the rest read
the task, its rows and `attests`, which `loadFor` keeps. -/

theorem runsLoaded_loadFor {s : State} {t : Task} (h : RunsLoaded s) : RunsLoaded (loadFor s t) :=
  ⟨runRolesAtSteps_loadFor h.roles, entriesApart_loadFor h.entries, generationAbove_loadFor h.generation,
    openRunCurrent_loadFor h.current, namedTasks_loadFor h.named⟩

theorem attestedInputs_loadFor (s : State) (u : Task) (p : Int64) (t : Task) :
    attestedInputs (loadFor s t) u p = attestedInputs s u p := by
  unfold attestedInputs; rw [loadFor_attests, loadFor_tasks]

theorem completionInputs_loadFor (s : State) (u : Task) (p : Int64) (t : Task) :
    completionInputs (loadFor s t) u p = completionInputs s u p := by
  unfold completionInputs; rw [loadFor_tasks]; simp only [attestedInputs_loadFor]

theorem passRecordsHead_loadFor (s : State) (u : Task) (t : Task) :
    passRecordsHead (loadFor s t) u = passRecordsHead s u := by
  unfold passRecordsHead; rw [loadFor_attests]

theorem reviewOnMainRefused_loadFor {s : State} {t : Task} :
    ReviewOnMainRefused (loadFor s t) t ↔ ReviewOnMainRefused s t := by
  simp only [ReviewOnMainRefused, loadFor_openRuns, loadFor_rows, loadFor_generation, startOwed_loadFor]

theorem reviewFailsOnMain_loadFor {s : State} {t : Task} {role : String} :
    ReviewFailsOnMain (loadFor s t) t role ↔ ReviewFailsOnMain s t role := by
  simp only [ReviewFailsOnMain, loadFor_attests, loadFor_rows, loadFor_tasks, attestedInputs_loadFor]

theorem attestingInputUnpassed_loadFor {s : State} {t : Task} :
    AttestingInputUnpassed (loadFor s t) t ↔ AttestingInputUnpassed s t := by
  simp only [AttestingInputUnpassed, loadFor_attests, attestedInputs_loadFor, completionInputs_loadFor]

theorem approvalHeadless_loadFor {s : State} {t : Task} {role : String} :
    ApprovalHeadless (loadFor s t) t role ↔ ApprovalHeadless s t role := by
  simp only [ApprovalHeadless, passRecordsHead_loadFor, loadFor_rows]

/-- **M3's report path is open** (INFRA-6532 (i)): an owed report of the open run of a task idle at a step, started,
owed no start and not accepting, is ended by a completion its run can send (`ReportOpen`), outside the excluded states. -/
theorem report_open {s : State} {t : Task} {o : OpenRun}
    (hN : (s.tasks.map (·.id)).Nodup) (hl : s.lingers = false) (ht : t ∈ s.tasks) (hi : Idle t)
    (hs : (stepAt t t.«at»).2 = true) (hso : ¬ StartOwed s t) (hacc : phaseAt t ≠ Accepting)
    (hown : ¬ (s.pullRequest.state = PullRequestClosed ∧ s.pullRequest.task = t.id))
    (ho : o ∈ s.openRuns) (h1 : o.task = t.id) (h2 : o.place = t.«at») (h3 : o.generation = s.generation)
    (hc : (rowAt s.rows t.id t.«at» o.role).completed = 0 ∨ ¬ WaitsAfterReport t)
    (hL : RunsLoaded s) (hX : ReportExcluded s) : ReportOpen s t :=
  ⟨o, ho, h1, h2, h3, hc, openCompletion (loadFor s t) t o, openCompletion_sends (loadFor s t) t o,
    report_taken_open (by rw [loadFor_tasks]; exact hN) (by rw [loadFor_lingers]; exact hl)
      (by rw [loadFor_tasks]; exact ht) hi hs (by simp only [startOwed_loadFor]; exact hso) hacc
      (by rw [loadFor_openRuns]; exact ho) h1 h2 (by rw [loadFor_generation]; exact h3) (by rw [loadFor_rows]; exact hc)
      (runRolesAtSteps_loadFor hL.roles) (entriesApart_loadFor hL.entries) (generationAbove_loadFor hL.generation)
      (openRunCurrent_loadFor hL.current) (namedTasks_loadFor hL.named)
      (hX.nothingToMerge t ht)
      (fun h => hX.reviewOnMainRefused t ht (reviewOnMainRefused_loadFor.mp h))
      (fun h => hX.implementationPull t ht ⟨hi, hso, o, ho, h1, h2, h3, hc, pullSettledElsewhere_of hown h⟩)
      (fun h => hX.reviewInputsOnMain t ht ⟨hi, hso, o, ho, h1, h2, h3, hc, reviewFailsOnMain_loadFor.mp h⟩)
      (fun h => hX.attestingInput t ht ⟨hi, hso, o, ho, h1, h2, h3, hc, attestingInputUnpassed_loadFor.mp h⟩)
      (fun h => hX.approvalHeadless t ht ⟨hi, hso, o, ho, h1, h2, h3, hc, approvalHeadless_loadFor.mp h⟩)⟩

/-- The key a concrete witness's completion carries. `openCompletion`'s fresh key is built from the lengths of the keys
applied, which the kernel does not reduce (`String.length`), so the decided form names its own key instead. -/
def openKey : String := "progress-m3-open"

/-- `ReportOpen` with its completion named (`openCompletion` under the key `openKey`), which decides, so the kernel
checks a concrete state's M3. -/
def ReportOpenBy (s : State) (t : Task) : Prop :=
  ∃ o ∈ s.openRuns, o.task = t.id ∧ o.place = t.«at» ∧ o.generation = s.generation ∧
    ((rowAt s.rows t.id t.«at» o.role).completed = 0 ∨ ¬ WaitsAfterReport t) ∧
    Taken (loadFor s t) { openCompletion (loadFor s t) t o with key := openKey }

instance (s : State) (t : Task) : Decidable (ReportOpenBy s t) := by unfold ReportOpenBy; infer_instance

theorem reportOpen_of_by {s : State} {t : Task} (h : ReportOpenBy s t) : ReportOpen s t := by
  obtain ⟨o, ho, h1, h2, h3, hc, hT⟩ := h
  exact ⟨o, ho, h1, h2, h3, hc, { openCompletion (loadFor s t) t o with key := openKey },
    ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩, hT⟩

/-- info: 'Workflow.Progress.Close.report_taken_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_taken_open
/-- info: 'Workflow.Progress.Close.report_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_open

end Close
end Progress
end Workflow
