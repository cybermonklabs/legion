import Cores.Workflow.ProofsBase

namespace Workflow

/-- A task stands in a group only at a step place: elsewhere its stored group is its own place alone. -/
theorem isStepPlace_of_grouped {t : Task} (h : grouped t = true) : isStepPlace t t.«at» = true := by
  cases hs : isStepPlace t t.«at»
  · have hst : groupStart t = t.«at» := by
      unfold groupStart
      generalize t.line.length = n
      cases n with
      | zero => rfl
      | succ n => simp [groupBackLoop, hs]
    have hw : wholeGroupOf t = [t.«at»] := by
      unfold wholeGroupOf
      rw [hst]
      show groupOf t = [t.«at»]
      unfold groupOf
      simp only [hs, Bool.not_false, ↓reduceIte]
    simp [grouped, hw] at h
  · rfl

/-- A member's wait stands beside its task, which waits for nothing in a group of joined steps. -/
theorem memberStanding_parts {t : Task} {p : Int64} (h : memberStanding t p = true) :
    (t.state = TaskRunning ∨ t.state = TaskHeld) ∧ t.wait = "" ∧ grouped t = true ∧ p ∈ groupOf t := by
  simp only [memberStanding, Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, List.contains_iff_mem] at h
  exact ⟨h.1.1.1, h.1.1.2, h.1.2, h.2⟩

end Workflow

namespace Workflow.C5Frames

/-- The state's tasks have distinct ids: the workflow State's input contract. `plan.FromBlocks` refuses
one id on two task blocks (`packages/daemon/internal/plan/blocks.go`, `FromBlocks`; `plan_test.go`, "two
tasks, one id"); `plan_tasks` is keyed by `(issue, generation, task)` (migration
`20261117034837_issue_plans.up.sql`); the runner loads one generation's tasks
(`corerun/workflowcore/generation_test.go`, `TestLoadOnlyIncludesTasksOfTheCurrentGeneration`). -/
def DistinctTasks (s : State) : Prop := (s.tasks.map (·.id)).Nodup

/-- The state's tasks have distinct ids, none of them empty: the workflow State's input contract.
`plan.FromBlocks` refuses a task block with no id (`packages/daemon/internal/plan/blocks.go:63-64`; `plan_test.go`,
"a task with no id"), and one id on two blocks (`DistinctTasks`). -/
def TasksNamed (s : State) : Prop := DistinctTasks s ∧ ∀ t ∈ s.tasks, t.id ≠ ""

/-- In a state whose tasks are named, `role` is the role of the step that each task of id `task` has at `place`,
where its line has one there. -/
def RoleNamed (s : State) (task : String) (place : Int64) (role : String) : Prop :=
  TasksNamed s → ∀ T ∈ s.tasks, T.id = task → (stepAt T place).2 = true → (stepAt T place).1.role = role

/-- The input rule that a task, a role and an entry above 0 name one run of the issue: entries are per role and
never repeat on an issue across generations. The engine mints a role's entry one above the highest of its runs and of
`Entries` (`step.go:475`); the runner loads `Entries` as each worker role's highest entry over its runs of every
generation (`corerun/workflowcore/doc.go:46-47`); and
`TestAnEntryGoesOnFromTheHighestAnEarlierGenerationLeft` (`entries_test.go:20`) checks it. A run's end therefore
withdraws, by its task, role and entry, the obligation of that run alone (`Workflow.RunEnded`). -/
def RunEntryNamesRun (s : State) : Prop :=
  ∀ r₁ ∈ s.openRuns, ∀ r₂ ∈ s.openRuns, 0 < r₁.entry → r₁.task = r₂.task → r₁.role = r₂.role →
    r₁.entry = r₂.entry → r₁ = r₂

/-- A task's identity, line and own pull request (`pullState`, `pullMergedIntoIssueBase`, which no step writes) come
from the input, unless it is the empty task a lookup that finds nothing answers (`List.getD _ _ default`): empty line,
empty id. The own pull request is what the move into a merge reads (`takesMergeAtMove s t`). -/
def Linked (s : State) (t : Task) : Prop :=
  t.line = [] ∧ t.id = "" ∨ ∃ original ∈ s.tasks, original.id = t.id ∧ original.line = t.line ∧
    original.pullState = t.pullState ∧ original.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase

def LinesFrom (s : State) (tasks : List Task) : Prop :=
  ∀ t ∈ tasks, Linked s t

theorem lines_refl (s : State) : LinesFrom s s.tasks := by
  intro t ht
  exact Or.inr ⟨t, ht, rfl, rfl, rfl, rfl⟩

theorem linked_getD {s : State} {tasks : List Task} (h : LinesFrom s tasks) (i : Nat) :
    Linked s (tasks.getD i default) := by
  by_cases hi : i < tasks.length
  · simpa [List.getD_eq_getElem?_getD, hi] using h tasks[i] (List.getElem_mem hi)
  · simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hi), Option.getD_none]
    exact Or.inl ⟨rfl, rfl⟩

theorem lines_putTask {s : State} {tasks : List Task} {i : Nat} {t : Task}
    (h : LinesFrom s tasks) (ht : Linked s t) : LinesFrom s (putTask tasks i t) := by
  intro x hx
  simp only [putTask] at hx
  rcases List.mem_or_eq_of_mem_set hx with hx | rfl
  · exact h x hx
  · exact ht

theorem linked_of_fields {s : State} {t u : Task} (h : Linked s t)
    (hid : u.id = t.id) (hline : u.line = t.line) (hps : u.pullState = t.pullState := by rfl)
    (hpm : u.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase := by rfl) : Linked s u := by
  rcases h with ⟨h, h'⟩ | ⟨original, hm, hi, hl, hp1, hp2⟩
  · exact Or.inl ⟨hline.trans h, hid.trans h'⟩
  · exact Or.inr ⟨original, hm, hi.trans hid.symm, hl.trans hline.symm, hp1.trans hps.symm, hp2.trans hpm.symm⟩

theorem linked_forIn {α : Type} {s : State} (xs : List α) (t : Task) (f : α → Task → Task)
    (h : Linked s t) (hf : ∀ a t, Linked s t → Linked s (f a t)) :
    Linked s (forIn xs t (fun a t => pure (ForInStep.yield (f a t))) : Id Task) := by
  induction xs generalizing t with
  | nil => exact h
  | cons a xs ih =>
    rw [List.forIn_cons]
    exact ih (f a t) (hf a t h)

theorem linked_merging {s : State} {t : Task} {place : Int64} (h : Linked s t)
    (hm : (stepAt t place).1.phase = Merging) :
    ∃ original ∈ s.tasks, original.id = t.id ∧
      (stepAt original place).1.phase = Merging ∧ (stepAt original place).1.role = (stepAt t place).1.role := by
  rcases h with ⟨hl, -⟩ | ⟨original, ho, hi, hl, -, -⟩
  · unfold stepAt at hm
    split at hm <;> simp only [hl, List.getD_nil] at hm <;> exact absurd hm (by decide)
  · have hs : stepAt original place = stepAt t place := by simp only [stepAt, hl]
    exact ⟨original, ho, hi, by rw [hs]; exact hm, by rw [hs]⟩

/-- `linked_merging`, with the input task's own pull request, which is the task's. -/
theorem linked_merging_pull {s : State} {t : Task} {place : Int64} (h : Linked s t)
    (hm : (stepAt t place).1.phase = Merging) :
    ∃ original ∈ s.tasks, original.id = t.id ∧
      (stepAt original place).1.phase = Merging ∧ (stepAt original place).1.role = (stepAt t place).1.role ∧
      original.pullState = t.pullState ∧ original.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase := by
  rcases h with ⟨hl, -⟩ | ⟨original, ho, hi, hl, hp1, hp2⟩
  · unfold stepAt at hm
    split at hm <;> simp only [hl, List.getD_nil] at hm <;> exact absurd hm (by decide)
  · have hs : stepAt original place = stepAt t place := by simp only [stepAt, hl]
    exact ⟨original, ho, hi, by rw [hs]; exact hm, by rw [hs], hp1, hp2⟩

/-- Two tasks of a list with distinct ids and one id are one task. -/
theorem eq_of_ids_nodup : ∀ {l : List Task} {a b : Task}, (l.map (·.id)).Nodup → a ∈ l → b ∈ l →
    a.id = b.id → a = b
  | [], _, _, _, ha, _, _ => absurd ha List.not_mem_nil
  | x :: l, a, b, hN, ha, hb, hab => by
    rw [List.map_cons, List.nodup_cons] at hN
    rcases List.mem_cons.mp ha with rfl | ha' <;> rcases List.mem_cons.mp hb with rfl | hb'
    · rfl
    · exact absurd (by rw [hab]; exact List.mem_map_of_mem hb') hN.1
    · exact absurd (by rw [← hab]; exact List.mem_map_of_mem ha') hN.1
    · exact eq_of_ids_nodup hN.2 ha' hb' hab

/-- A task of the stepping names, at each place, the role its input task's step there has. -/
theorem role_named {s : State} {t : Task} (h : Linked s t) (place : Int64) :
    RoleNamed s t.id place (stepAt t place).1.role := by
  intro hn T hT hid _
  rcases h with ⟨-, h0⟩ | ⟨original, ho, hi, hl, -, -⟩
  · exact absurd (hid.trans h0) (hn.2 T hT)
  · have hTo : T = original := eq_of_ids_nodup hn.1 hT ho (hid.trans hi.symm)
    subst hTo
    simp only [stepAt, hl]

def DirectReportPlaceCandidate (s : State) (r : Report) (task : String) (place : Int64) : Prop :=
  let source := Case.task s r
  task = source.id ∧
    (place = source.«at» + 1 ∨ place = if r.returnTo == 0 then returnTarget source else r.returnTo)

def reportEvidence (s : State) (r : Report) : List Attestation :=
  if Case.current s r && s.attests then
    ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r
      (Case.current s r) (Case.late s r)).1).foldl putAttestation s.evidence
  else s.evidence

def ExistingFailedAttestedPlaceCandidate (s : State) (r : Report) (task : String) (place : Int64) : Prop :=
  let source := Case.task s r
  let entry := (entryRun s.runs source.id source.«at» (stepAt source source.«at»).1.role).1.entry
  task ∈ failedInputs { s with evidence := reportEvidence s r } source source.«at» entry ∧
    ∃ input ∈ s.tasks, input.id = task ∧ revocable input = true ∧ place = lastImplementation input

def RejectedAttestationPlaceCandidate (s : State) (r : Report) (task : String) (place : Int64) : Prop :=
  let source := Case.task s r
  let inputs := attestedInputs s source source.«at»
  s.attests = true ∧ implements source = false ∧ inputs.length = 1 ∧ task = inputs.headD "" ∧
    decisionHeld (Case.row s r).decision = true ∧
    ∃ input ∈ s.tasks, input.id = task ∧ revocable input = true ∧ place = lastImplementation input

/-- A pull request event can enter the task it names at the place after its own (a held completion's move), or, where
the pull request is merged or closed, at its own place again (a pull request
closed without merging, or merged at another head than the held completion's commit, ends the hold as a refusal and
enters the place again). It reads no row, so it is exact only together with the pull request statement
`PullRequestEventRule` (`PullRequestRules.lean`), which fixes the whole answer, and the added entry is pinned by
`HeldCompletion.hold_ends_rule`, which gives `PullRequestRules.refused` as the answer exactly where the pull request
is closed, or merged at another head than the held completion's commit (`PullRequestRules.SettledAt`), and
`HeldCompletion.refused_entry`, which states that answer whole as the entry of the task at its own place
(`endHold`). Without the added disjunct this is the candidate before those rulings. -/
def PullRequestPlaceCandidate (s : State) (p : PullRequestEvent) (task : String) (place : Int64) : Prop :=
  let selected := taskIndex s.tasks p.task
  let source := s.tasks.getD selected.1 default
  p.own = true ∧ selected.2 = true ∧ task = source.id ∧
    (place = source.«at» + 1 ∨
      (p.pullRequest.state = PullRequestMerged ∨ p.pullRequest.state = PullRequestClosed) ∧ place = source.«at»)

/-- A task that runs and waits for its attestation, or for a verifying whose end a `Settle` releases first
(`releaseVerifying`, LEGION's ruling (a)), can move on to the place after its own. -/
def WaitingAttestationPlaceCandidate (s : State) (task : String) (place : Int64) : Prop :=
  s.attests = true ∧ s.lingers = false ∧
    ∃ target ∈ s.tasks, target.id = task ∧ target.state = TaskRunning ∧
      (target.wait = WaitAttestation ∨ target.wait = WaitVerifying) ∧ place = target.«at» + 1

/-- The checks of rule 1 and of the report's generation (rules 3 and 4), which `lateMember` reads as `reportOn` does:
the copy's `lateMember`, `Step.lean:1522`; its Go twin, `packages/daemon/internal/core/workflow/step.go:113`
(`case r.ReturnTo < 0, r.Serving == 0, r.Serving != s.Generation || r.Generation != s.Generation`). -/
def LateRead (s : State) (r : Report) : Prop :=
  r.returnTo < 0 ∨ r.serving = 0 ∨ r.serving ≠ s.generation ∨ r.generation ≠ s.generation

instance (s : State) (r : Report) : Decidable (LateRead s r) := by unfold LateRead; infer_instance

/-- A report of a standing member, or a late review accepted by `lateMember`, is read at that member's place.
The early report checks and a report of no member read the input state. -/
def ReadState (s : State) (r : Report) : State :=
  let m := reportMember s r
  if m.2 != 0 && (memberStanding (s.tasks.getD m.1 default) m.2 ||
      (!decide (LateRead s r) && lateMemberReview s (s.tasks.getD m.1 default) m.2 r)) then
    { s with tasks := putTask s.tasks m.1 (memberView (s.tasks.getD m.1 default) m.2) }
  else s

theorem readState_zero {s : State} {r : Report} (h : (reportMember s r).2 = 0) : ReadState s r = s := by
  unfold ReadState
  simp only [h, bne_self_eq_false, Bool.false_and, Bool.false_eq_true, ↓reduceIte]

theorem readState_late {s : State} {r : Report} {ti : Nat} {m : Int64} (hm : reportMember s r = (ti, m))
    (hs : memberStanding (s.tasks.getD ti default) m = false) (hl : LateRead s r) : ReadState s r = s := by
  have hL : decide (LateRead s r) = true := decide_eq_true hl
  unfold ReadState
  simp only [hm, hs, hL, Bool.not_true, Bool.false_and, Bool.false_or, Bool.and_false, Bool.false_eq_true, ↓reduceIte]

theorem readState_lateReview {s : State} {t : Core.Time} {r : Report} {ti : Nat} {m : Int64}
    (hm : reportMember s r = (ti, m)) (h0 : m ≠ 0) (hL : ¬ LateRead s r)
    (hr : lateMemberReview s (s.tasks.getD ti default) m r = true) :
    ReadState s r = (memberStart s t ti m).s := by
  have h0' : (m != 0) = true := by simpa using h0
  have hL' : decide (LateRead s r) = false := decide_eq_false hL
  unfold ReadState memberStart
  simp only [hm, h0', hL', hr, Bool.not_false, Bool.and_self, Bool.or_true, ↓reduceIte]

theorem readState_member {s : State} {t : Core.Time} {r : Report} {ti : Nat} {m : Int64}
    (hm : reportMember s r = (ti, m)) (h0 : m ≠ 0) (hs : memberStanding (s.tasks.getD ti default) m = true) :
    ReadState s r = (memberStart s t ti m).s := by
  have h0' : (m != 0) = true := by simpa using h0
  unfold ReadState memberStart
  simp only [hm, h0', hs, Bool.true_or, Bool.and_self, ↓reduceIte]

/-- The report is of a member of the group its task stands at, and that member does not stand: its task waits. Go's
`report` sends such a report to `lateMember` (`packages/daemon/internal/core/workflow/step.go:80-83`; the copy's
`report`, `Step.lean:1538`). -/
def LateMember (s : State) (r : Report) : Prop :=
  (reportMember s r).2 ≠ 0 ∧ memberStanding (s.tasks.getD (reportMember s r).1 default) (reportMember s r).2 = false

instance (s : State) (r : Report) : Decidable (LateMember s r) := by unfold LateMember; infer_instance

/-- A report is taken in the state it reads; a member whose task waits must either reach the early checks or supply
a late review that `lateMember` accepts. -/
abbrev TakenRead (s : State) (r : Report) : Prop :=
  Taken (ReadState s r) r ∧ (LateMember s r → LateRead s r ∨
    lateMemberReview s (s.tasks.getD (reportMember s r).1 default) (reportMember s r).2 r = true)

/-- A report of no member is taken as the input reads it. -/
theorem takenRead_of_zero {s : State} {r : Report} (h0 : (reportMember s r).2 = 0) (h : Taken s r) :
    TakenRead s r := by
  refine ⟨by rw [readState_zero h0]; exact h, fun hl => absurd h0 hl.1⟩

/-- A late member's report that `lateMember` reads as `reportOn` does is taken as the input reads it. -/
theorem takenRead_of_late {s : State} {r : Report} {ti : Nat} {m : Int64} (hm : reportMember s r = (ti, m))
    (hs : memberStanding (s.tasks.getD ti default) m = false) (hl : LateRead s r) (h : Taken s r) :
    TakenRead s r :=
  ⟨by rw [readState_late hm hs hl]; exact h, fun _ => Or.inl hl⟩

theorem takenRead_of_lateReview {s : State} {t : Core.Time} {r : Report} {ti : Nat} {m : Int64}
    (hm : reportMember s r = (ti, m)) (h0 : m ≠ 0) (hL : ¬ LateRead s r)
    (hr : lateMemberReview s (s.tasks.getD ti default) m r = true)
    (h : Taken (memberStart s t ti m).s r) : TakenRead s r :=
  ⟨by rw [readState_lateReview hm h0 hL hr]; exact h, fun _ => Or.inr (by simpa only [hm] using hr)⟩

/-- A standing member's report is taken as the member's view of the input reads it. -/
theorem takenRead_of_member {s : State} {t : Core.Time} {r : Report} {ti : Nat} {m : Int64}
    (hm : reportMember s r = (ti, m)) (h0 : m ≠ 0) (hs : memberStanding (s.tasks.getD ti default) m = true)
    (h : Taken (memberStart s t ti m).s r) : TakenRead s r := by
  refine ⟨by rw [readState_member (t := t) hm h0 hs]; exact h, fun hl => ?_⟩
  unfold LateMember at hl
  rw [hm] at hl
  dsimp only at hl
  rw [hs] at hl
  exact absurd hl.2 (by decide)

/-- A report of no member of a group is read against the input itself (CHECK, 2026-12-20 15:22Z, condition (a)). -/
theorem readState_of_not_member {s : State} {r : Report} (h : (reportMember s r).2 = 0) : ReadState s r = s :=
  readState_zero h

/-- A report of no member of a group is taken as `report` reads it exactly where it is taken as the input reads it:
on such a report each statement read through `TakenRead` and `ReadState` (`StepCloseOK`, `OpenOnce`,
`EnteredByEvent`, `JoinedByEvent`, `clause_spends`) is its text before joined steps (CHECK, condition (a)). -/
theorem takenRead_iff_of_not_member {s : State} {r : Report} (h : (reportMember s r).2 = 0) :
    TakenRead s r ↔ Taken s r := by
  refine ⟨fun hT => ?_, takenRead_of_zero h⟩
  have := hT.1
  rwa [readState_zero h] at this

/-- A report whose task stands in no group of joined steps (`grouped (Case.task s r) = false`) is no member's report. -/
theorem reportMember_zero_of_serial {s : State} {r : Report} (hG : grouped (Case.task s r) = false) :
    (reportMember s r).2 = 0 := by
  unfold reportMember
  rcases hf : taskIndex s.tasks (scopeTask s r) with ⟨ti, found⟩
  have hti : Case.task s r = s.tasks.getD ti default := by simp [Case.task, Case.index, hf]
  cases found
  · rfl
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    rw [← hti, hG]
    simp

/-- A report the input takes, whose task stands in no group, is taken as `report` reads it. -/
theorem takenRead_of_serial {s : State} {r : Report} (hG : grouped (Case.task s r) = false) (h : Taken s r) :
    TakenRead s r :=
  takenRead_of_zero (reportMember_zero_of_serial hG) h

/-- A taken report reads its generation as `reportOn` does exactly where it serves no run (`Serves`' first case): its
second case, serving this generation's run, fails every check of rule 1 and the generation (CHECK's condition (a) of
2026-12-20 16:57Z). A late member's taken report may serve no run: `scopeTask` finds the member's task by its claim
while the report names no task (`Workflow.late_member_unserved_witness`); with a run served, it is not read so
(`Workflow.late_member_taken_witness`). -/
theorem taken_late_read {s : State} {r : Report} (h : Taken s r) : LateRead s r ↔ r.serving = 0 := by
  obtain ⟨hf, hs⟩ := h.1.1.1.1
  constructor
  · intro hlr
    rcases hs with ⟨hz, -⟩ | ⟨hne, hg1, hg2⟩
    · exact hz
    · unfold LateRead at hlr
      rcases hlr with h1 | h2 | h3 | h4
      · exact absurd h1 (Int64.not_lt.mpr hf)
      · exact absurd h2 hne
      · exact absurd hg1 h3
      · exact absurd hg2 h4
  · intro hz
    exact Or.inr (Or.inl hz)

/-- A late member's report taken through the early checks serves no run. A late review read at its member's place
is a separate case and may serve a run. -/
theorem takenRead_late_serving {s : State} {r : Report} (h : TakenRead s r) (hl : LateMember s r) (hr : LateRead s r) :
    r.serving = 0 := by
  have hz : ReadState s r = s := readState_late (ti := (reportMember s r).1) (m := (reportMember s r).2) rfl
    (by simpa using hl.2) hr
  have hT : Taken s r := by have := h.1; rwa [hz] at this
  exact (taken_late_read hT).mp hr

/-! ## The places an event enters a task at (`doc.go`, Rules of Step) -/

/-- A taken report moves its own task on (rule 17), returns it to the report's `returnTo` or, where
that is 0 or a review round is rejected, to its return target, or, where that is 0 too, to the place it stands at
again (`returnPlace`, `Step.lean`). -/
def ReportEntry (s : State) (r : Report) (task : String) (place : Int64) : Prop :=
  let source := Case.task s r
  task = source.id ∧
    (place = source.«at» + 1 ∨ place = r.returnTo ∨ place = returnTarget source ∨ place = source.«at»)

/-- A failed attestation can return an input to its last implementation, and so can a `Settle` a passed task whose own
head's read lacks an input, or that it cannot read, no run of it at its place standing in the current generation
(`returnLacking`): any task of the input there, where
the plan attests. It reads no failed attestation and no read, so it is exact only together with the report
statement `ValidReportAdvancesRule` (`Proofs.lean`), which states which inputs a taken report returns, and at a
`Settle` the settle statement `SettlePassesAt` (`SettlePasses.lean`), which fixes the whole answer. -/
def InputReturnEntry (s : State) (task : String) (place : Int64) : Prop :=
  s.attests = true ∧ ∃ input ∈ s.tasks, input.id = task ∧ place = lastImplementation input

/-- An agent-available fact or a start's work point starts a held start at its place. -/
def StartEntry (s : State) (task : String) (place : Int64) : Prop :=
  ∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ w.task = task ∧ w.place = place

/-- An `AwaitAgent` hands over the start `o` it was about to make, of `o`'s task at `o`'s place, where that
task runs there at a step of its line whose role, phase and claim are `o`'s (`doc.go`: "AwaitAgent at time t takes
AgentStart where its Task runs at its Place"; the copy's `awaitAgent` guard, `Step.lean`). Where a valid held start
of that task, place and generation stands, `AwaitAgentHeldChangesNothing` fixes the answer as nothing. -/
def AwaitEntry (s : State) (o : Owe) (task : String) (place : Int64) : Prop :=
  task = o.task ∧ place = o.place ∧ ∃ t ∈ s.tasks, t.id = task ∧ t.«at» = place ∧ t.state = TaskRunning ∧
    (stepAt t place).2 = true ∧ (stepAt t place).1.role = o.role ∧ (stepAt t place).1.phase = o.phase ∧
    claimOf s t place = o.claim

/-- A `Settle` can release a task held for its children where it stands: at its retro or, on a line whose retro is
beside the merge, at its merge (`doc.go`, "A Settle at time t"). The place is one where an input task of that id
has its retro, or its merge on a line with no retro step. It reads no hold, so it is exact only together with the
settle statement `SettlePassesAt` (`SettlePasses.lean`), which fixes which tasks a `Settle` releases. -/
def ReleaseEntry (s : State) (task : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = task ∧ ((stepAt t place).1.phase = Retro ∨
    (stepAt t place).1.phase = Merging ∧ (t.line.any fun step => step.phase == Retro) = false)

/-- A sign-off moves a task on from its owner's acceptance (`settleSignOffs`, which every round of the attestation
settle runs first, `attestRound`; Go's `settleAttestations`, `core/workflow/attest.go:1053-1061`, calls `settleSignOffs`
at the start of each round, and a taken report, a `Settle` and the sign-off event each end in that settle,
`step.go:212, 227, 262`, `settle.go:37`, `signoff.go:31`): on a plan whose tree does not linger, the place after an
acceptance on the line of a task of the input. Which tasks it moves, the sign-off rule fixes
(`SignOffRules.SignOffsSettled`, read by the settle statement `SettlePassesAt` and the sign-off event's statement
`SignOffEvent.SignOffApplied`). -/
def SignOffEntry (s : State) (task : String) (place : Int64) : Prop :=
  s.lingers = false ∧ ∃ t ∈ s.tasks, t.id = task ∧ (stepAt t (place - 1)).1.phase = Accepting

/-- A move back enters a task of the input at an earlier place of its line: the place of the step `returnTo` names, or
the one earlier place that runs as the phase it names. -/
def BackwardEntry (s : State) (task : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = task ∧ 0 < place ∧ place < t.«at»

/-- A retry enters a task of the input that runs at its place: a fresh retry holds again the start of the task that
waits for its agent there, and a retry of a step no run of it has entered enters the task that waits for nothing
there. -/
def RetryEntry (s : State) (task : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = task ∧ t.«at» = place ∧ t.state = TaskRunning ∧ (t.wait = WaitAgent ∨ t.wait = "")

/-- The direct sign-off decides the selected task at its active joined acceptance. -/
def SignOffMemberAt (s : State) (e : Event) (i : Nat) (t : Task) : Prop :=
  e.kind = EventSignOff ∧ s.tasks[i]? = some t ∧
    signOffJudged s e.signOffTask = ("", "", i) ∧ grouped t = true ∧ joinedAcceptance t ≠ 0 ∧
    t.state = TaskRunning ∧ t.wait = "" ∧ s.lingers = false

/-- The prefix just before `afterMemberReport` settles the group: the signed row, taken member and released agent. -/
def signOffGroupPrefix (s : State) (e : Event) (i : Nat) (t : Task) : Stepping :=
  let place := joinedAcceptance t
  let head := groupHead s t
  let row := rowAt s.rows t.id place (stepAt t place).1.role
  let row := if row.completed == 0 || row.commit != head then { row with completed := e.«at», commit := head } else row
  let u := { t with groupTaken := put t.groupTaken place compare }
  forgetMember
    { s := { s with tasks := putTask s.tasks i u, rows := putRow s.rows row }, effects := [], «at» := e.«at» }
    u.id place

def signOffHeldFailures (s : State) (e : Event) (i : Nat) (t : Task) : Stepping × Bool × List GroupFailure :=
  let z := signOffGroupPrefix s e i t
  let u := z.s.tasks.getD i default
  holdMembersAttested i ((groupOf u).map (readMember z u)) (z, false, [])

def SignOffAttestedGroupReturn (s : State) (e : Event) (i : Nat) (t : Task) : Prop :=
  SignOffMemberAt s e i t ∧
    let z := signOffGroupPrefix s e i t
    let u := z.s.tasks.getD i default
    let members := groupOf u
    let reports := members.map (readMember z u)
    let head := groupHead z.s u
    members.all (tookReport u) = true ∧ reports.any (·.onItsWay) = false ∧
    (reports.filter (fun m => head != "" && (m.head != head || m.invalidated))).isEmpty = true ∧
    unreadyEarlier z.s u head = 0 ∧ reports.any (!·.passed) = true ∧ onMain u = false ∧
    z.s.attests = true ∧ implements u = false ∧ (signOffHeldFailures s e i t).2.1 = true

/-- If the held-member gate declines, the group clears its marks and `returnWork` reads the head's failed inputs.
Go: `group.go:939–974`; Lean: `Step.lean:1370–1381` and `returnAttestedAt` at `:891–909`. -/
def SignOffFallbackInput (s : State) (e : Event) (i : Nat) (t : Task) (task : String) : Prop :=
  SignOffMemberAt s e i t ∧
    let z := signOffGroupPrefix s e i t
    let u := z.s.tasks.getD i default
    let members := groupOf u
    let reports := members.map (readMember z u)
    let head := groupHead z.s u
    let target := groupReturnTarget u (returnPlace (memberView u u.«at») 0) reports
    let end_ := endGroupRuns z u reports (failedOwn reports (carriedOf reports true)) target
    let before := { end_.1 with
      s.tasks := putTask end_.1.s.tasks i { u with groupTaken := [], groupReturnTo := 0 }
      carry := groupReportsOf reports }
    let atHead := before.s.tasks.getD i default
    members.all (tookReport u) = true ∧ reports.any (·.onItsWay) = false ∧
    (reports.filter (fun m => head != "" && (m.head != head || m.invalidated))).isEmpty = true ∧
    unreadyEarlier z.s u head = 0 ∧ reports.any (!·.passed) = true ∧ onMain u = false ∧
    (returnGroupAttested z i reports).1 = false ∧ before.group = none ∧ before.s.attests = true ∧
    implements atHead = false ∧ aTaskVerifies before.s.tasks = false ∧
    task ∈ failedInputs before.s atHead atHead.«at»
      (entryRun before.s.runs atHead.id atHead.«at» (stepAt atHead atHead.«at»).1.role).1.entry

def SignOffInputReturnEntry (s : State) (e : Event) (task : String) (place : Int64) : Prop :=
  InputReturnEntry s task place ∧
    ((∃ i t, SignOffAttestedGroupReturn s e i t ∧ ∃ f ∈ (signOffHeldFailures s e i t).2.2, f.input = task) ∨
      ∃ i t, SignOffFallbackInput s e i t task)

/-- The places the event `e` can enter a task at, by the rules, from the input state `s`: a taken
report's moves, returns, and settle; a pull request event's move, merge re-entry, or return of an input whose group
settle fails; a held start; an `AwaitAgent` hand-off; a `Settle`'s attestation moves, releases, returns and sign-offs;
a sign-off event's sign-offs and attestation moves; a move back to an earlier place; or a retry's held start or
entry. The report uses `ReadState`, so a member's report is read at that member's place. -/
def EnteredByEvent (s : State) (e : Event) (task : String) (place : Int64) : Prop :=
  e.kind = EventReport ∧ TakenRead s e.report ∧
      (ReportEntry s e.report task place ∨ InputReturnEntry s task place ∨
        WaitingAttestationPlaceCandidate s task place ∨ SignOffEntry s task place) ∨
    e.kind = EventPullRequest ∧
      (PullRequestPlaceCandidate s e.pullRequest task place ∨ InputReturnEntry s task place) ∨
    (e.kind = EventAgentAvailable ∨ e.kind = EventWorkPoint ∧ e.point.kind = "start") ∧ StartEntry s task place ∨
    e.kind = EventAwaitAgent ∧ AwaitEntry s e.agentStart task place ∨
    e.kind = EventSettle ∧ (WaitingAttestationPlaceCandidate s task place ∨ ReleaseEntry s task place ∨
      InputReturnEntry s task place ∨ SignOffEntry s task place) ∨
    e.kind = EventSignOff ∧ (WaitingAttestationPlaceCandidate s task place ∨ SignOffEntry s task place ∨
      SignOffInputReturnEntry s e task place) ∨
    e.kind = EventBackward ∧ BackwardEntry s task place ∨
    e.kind = EventRetry ∧ RetryEntry s task place

/-- The places a group's decision or a member's start can send task `t`'s group to, from the input (CHECK's ruling of
2026-12-20 03:49Z, the Targets form): where `t` stands at a group of joined steps, an event that decides it, reruns or
starts its members (a report, its own pull request's event, a hand-off of its first member's start, an agent-available
fact, a settle) enters it at a member of the stored group that holds its place (a rerun, a start, or an entry again
from an earlier member whose row holds no pass of the group's head, `enterGroupAgain` and `unreadyEarlier`,
`Step.lean:797-817`; Go `group.go`), past the group's last member (a pass), or at the place a return of a member
reaches (`returnPlace` of the step the report or the group's record named, `groupReturnTo`, or of none). The entry
again from an earlier member copies Go's `enterGroupAgain` (`packages/daemon/internal/core/workflow/group.go:610`, from
`settleGroup`, `group.go:571-572`); `group_again_earlier_witness` enters there, and `group_again_earlier_control`
passes on with no such entry. -/
def GroupTarget (s : State) (e : Event) (t : Task) (q : Int64) : Prop :=
  grouped t = true ∧
    (((e.kind = EventReport ∨ e.kind = EventPullRequest ∨ e.kind = EventAwaitAgent ∨ e.kind = EventAgentAvailable ∨
       e.kind = EventSettle) ∧
      (q ∈ wholeGroupOf t ∨ q = (groupOf t).getLastD t.«at» + 1 ∨
        ∃ p ∈ groupOf t, ∃ x, (x = e.report.returnTo ∨ x = t.groupReturnTo ∨ x = 0) ∧
          q = returnPlace (memberView t p) x)) ∨
      ∃ i, SignOffMemberAt s e i t ∧
        let z := signOffGroupPrefix s e i t
        let u := z.s.tasks.getD i default
        let reports := (groupOf u).map (readMember z u)
        let target := groupReturnTarget u (returnPlace (memberView u u.«at») 0) reports
        q ∈ groupOf u ∨ q = (groupOf u).getLastD u.«at» + 1 ∨
          onMain u = false ∧
            ((q ≠ 0 ∧ q = unreadyEarlier z.s u (groupHead z.s u)) ∨
              q = returnPlace u target))

/-- An event enters a task at each active member of the group of joined steps it enters (CHECK's ruling of 2026-12-20
03:49Z): a group from `q`, where the event enters the task at `q` by the rules (`EnteredByEvent`) or sends its group
there (`GroupTarget`), is entered at every member from `q` on (`groupOf`). On a line that joins no step, `groupOf`
from `q` is `q` alone, so a group entry is an entry by the rules (`groupEntry_no_joins`). -/
def GroupEntry (s : State) (e : Event) (task : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = task ∧ ∃ q, (EnteredByEvent s e task q ∨ GroupTarget s e t q) ∧
    place ∈ groupOf { t with «at» := q }

/-- On a state whose lines join no step, a group entry is an entry by the rules. -/
theorem groupEntry_no_joins {s : State} {e : Event} {task : String} {place : Int64}
    (hj : ∀ t ∈ s.tasks, ∀ step ∈ t.line, step.together = false) (h : GroupEntry s e task place) :
    EnteredByEvent s e task place := by
  obtain ⟨t, ht, -, q, hq, hp⟩ := h
  have hl : ∀ step ∈ ({ t with «at» := q } : Task).line, step.together = false := hj t ht
  rw [groupOf_no_joins _ hl, List.mem_singleton] at hp
  subst hp
  rcases hq with hq | ⟨hg, -⟩
  · exact hq
  · rw [grouped_no_joins t (hj t ht)] at hg
    exact absurd hg (by decide)

/-- On a state whose lines join no step, an entry by the rules or of a group is an entry by the rules. -/
theorem entered_of_no_joins {s : State} {e : Event} {task : String} {place : Int64}
    (hj : ∀ t ∈ s.tasks, ∀ step ∈ t.line, step.together = false)
    (h : EnteredByEvent s e task place ∨ GroupEntry s e task place) : EnteredByEvent s e task place :=
  h.elim id (groupEntry_no_joins hj)

/-- A taken report, settle or sign-off can rejoin a task that implements nothing at its first attesting step,
where the plan attests and does not linger. The event's whole-output rule determines whether the settle actually
rejoins that task (`ValidReportAdvancesRule`, `SettlePassesAt` or `SignOffEvent.SignOffApplied`). -/
def JoinedByEvent (s : State) (e : Event) (task : String) : Prop :=
  (e.kind = EventReport ∧ TakenRead s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff) ∧
    s.attests = true ∧ s.lingers = false ∧
    ∃ t ∈ s.tasks, t.id = task ∧ implements t = false ∧ (stepAt t (firstAttesting t)).2 = true

/-! ## The task of an id -/

theorem taskIndex_loop (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (j + k, true))
  | [], k => rfl
  | a :: l, k => by
    simp only [List.forIn_cons]
    by_cases ha : (a.id == id) = true
    · simp [ha, List.findIdx?_cons]
    · have := taskIndex_loop id l (k + 1)
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this ⊢
      simp only [List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      refine this.trans ?_
      congr 1
      funext j
      simp only [Function.comp, Nat.add_assoc, Nat.add_comm 1 k]

theorem taskIndex_eq (l : List Task) (id : String) :
    taskIndex l id = match l.findIdx? (fun t => t.id == id) with
      | some j => (j, true)
      | none => (0, false) := by
  have h := taskIndex_loop id l 0
  unfold taskIndex
  simp only [Id.run_bind] at h ⊢
  rw [h]
  cases l.findIdx? (fun t => t.id == id) <;> rfl

/-- The task `taskIndex` finds is a task of the list with that id. -/
theorem taskIndex_found {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (taskIndex l id).1 < l.length ∧ l.getD (taskIndex l id).1 default ∈ l ∧
      (l.getD (taskIndex l id).1 default).id = id := by
  rw [taskIndex_eq] at h ⊢
  rcases hf : l.findIdx? (fun t => t.id == id) with _ | j
  · simp [hf] at h
  · obtain ⟨hj, hp, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    simp only [hf, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
    exact ⟨hj, List.getElem_mem hj, by simpa using hp⟩

/-- Where `taskIndex` finds none, no task of the list has that id. -/
theorem taskIndex_absent {l : List Task} {id : String} (h : (taskIndex l id).2 = false) :
    ∀ t ∈ l, t.id ≠ id := by
  rw [taskIndex_eq] at h
  rcases hf : l.findIdx? (fun t => t.id == id) with _ | j
  · intro t ht hid
    have := List.findIdx?_eq_none_iff.mp hf t ht
    simp [hid] at this
  · simp [hf] at h

theorem taskIndex_ids {l l' : List Task} (h : l.map (·.id) = l'.map (·.id)) (id : String) :
    taskIndex l id = taskIndex l' id := by
  have e : ∀ m : List Task, m.findIdx? (fun t => t.id == id) = (m.map (·.id)).findIdx? (· == id) := by
    intro m
    rw [List.findIdx?_map]
    rfl
  rw [taskIndex_eq, taskIndex_eq, e l, e l', h]

theorem set_getD_self {α : Type} [Inhabited α] : ∀ (l : List α) (i : Nat), l.set i (l.getD i default) = l
  | [], _ => rfl
  | a :: l, 0 => by simp
  | a :: l, i + 1 => by
    simp only [List.set_cons_succ, List.getD_cons_succ]
    rw [set_getD_self l i]

theorem map_id_set {l : List Task} {i : Nat} {x : Task} (h : (l.getD i default).id = x.id) :
    (l.set i x).map (·.id) = l.map (·.id) := by
  rw [List.map_set]
  conv => rhs; rw [← set_getD_self l i, List.map_set]
  rw [h]

theorem getD_set_self {α : Type} [Inhabited α] {l : List α} {i : Nat} {x : α} (h : i < l.length) :
    (l.set i x).getD i default = x := by
  simp [List.getD_eq_getElem?_getD, h]

/-- With distinct ids, the task of an id is the one at its own place. -/
theorem taskIndex_nodup {l : List Task} (hN : (l.map (·.id)).Nodup) {n : Nat} (hn : n < l.length) :
    taskIndex l (l.getD n default).id = (n, true) := by
  rw [taskIndex_eq]
  have hf : l.findIdx? (fun t => t.id == (l.getD n default).id) = some n := by
    rw [List.findIdx?_eq_some_iff_getElem]
    refine ⟨hn, by simp [List.getD_eq_getElem?_getD, hn], fun j hj hc => ?_⟩
    have hj' : j < l.length := by omega
    have he : (l.map (·.id))[j]'(by simpa using hj') = (l.map (·.id))[n]'(by simpa using hn) := by
      simp only [List.getElem_map]
      simpa [List.getD_eq_getElem?_getD, hn] using hc
    have := (List.Nodup.getElem_inj hN).mp he
    omega
  rw [hf]

/-- The task at `j` of a list with distinct ids, found again by its id after the list's ids are kept. -/
theorem reload {l l' : List Task} {j : Nat} (hN : (l.map (·.id)).Nodup) (hj : j < l.length)
    (hids : l'.map (·.id) = l.map (·.id)) :
    taskIndex l' (l.getD j default).id = (j, true) := by
  rw [taskIndex_ids hids]
  exact taskIndex_nodup hN hj

/-- A report that names no member of a group (`reportMember`'s place 0) is read as `reportOn` reads it from the
input. -/
theorem report_zero {s : State} {t : Core.Time} {r : Report} (h : (reportMember s r).2 = 0) :
    report s t r = (reportOn { s, effects := [], «at» := t } r).out := by
  unfold report
  simp only [h, beq_self_eq_true, ↓reduceIte]

/-- `report`'s three branches: a report of no member of a group (`reportOn` on the input), a member's report while it
stands (`afterMemberReport` of `reportOn` under the group's take), and a member's report while its task waits
(`lateMember`). -/
theorem report_branches (s : State) (t : Core.Time) (r : Report) :
    (reportMember s r).2 = 0 ∧ report s t r = (reportOn { s, effects := [], «at» := t } r).out ∨
    (∃ ti m, reportMember s r = (ti, m) ∧ m ≠ 0 ∧ memberStanding (s.tasks.getD ti default) m = true ∧
      report s t r =
        (afterMemberReport (reportOn (memberStart s t ti m) r) ti (s.tasks.getD ti default).«at» s.agentWaiters).out) ∨
    (∃ ti m, reportMember s r = (ti, m) ∧ m ≠ 0 ∧ memberStanding (s.tasks.getD ti default) m = false ∧
      report s t r = lateMember { s, effects := [], «at» := t } r ti) := by
  rcases hm : reportMember s r with ⟨ti, m⟩
  by_cases h0 : m = 0
  · subst h0
    exact Or.inl ⟨rfl, report_zero (by rw [hm])⟩
  · cases hs : memberStanding (s.tasks.getD ti default) m
    · exact Or.inr (Or.inr ⟨ti, m, rfl, h0, hs, report_late hm h0 hs⟩)
    · exact Or.inr (Or.inl ⟨ti, m, rfl, h0, hs, report_member hm h0 hs⟩)

/-- info: 'Workflow.C5Frames.readState_lateReview' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readState_lateReview
/-- info: 'Workflow.C5Frames.takenRead_of_lateReview' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms takenRead_of_lateReview

end Workflow.C5Frames
