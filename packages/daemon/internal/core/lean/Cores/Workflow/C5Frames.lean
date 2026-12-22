import Cores.Workflow.ProofsBase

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
never repeat on an issue across generations. LEGION mints a role's entry one above the highest of its runs and of
`Entries` (`step.go:475`); the runner loads `Entries` as each worker role's highest entry over its runs of every
generation (`corerun/workflowcore/doc.go:46-47` on `infra-3570/co-b` `234f0bda`); and
`TestAnEntryGoesOnFromTheHighestAnEarlierGenerationLeft` (`entries_test.go:20`) checks it. A run's end therefore
withdraws, by its task, role and entry, the obligation of that run alone (`Workflow.RunEnded`). -/
def RunEntryNamesRun (s : State) : Prop :=
  ∀ r₁ ∈ s.openRuns, ∀ r₂ ∈ s.openRuns, 0 < r₁.entry → r₁.task = r₂.task → r₁.role = r₂.role →
    r₁.entry = r₂.entry → r₁ = r₂

/-- A task's identity, line and own pull request (`pullState`, `pullMergedIntoIssueBase`, which no step writes) come
from the input, unless it is the empty task a lookup that finds nothing answers (`List.getD _ _ default`): empty line,
empty id. The own pull request is what the move into a merge reads (`takesMergeAtMove s t`, LEGION's decision of
2026-12-18 01:51Z). -/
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
the pull request is merged or closed, at its own place again (LEGION 2026-12-18 16:29Z and 17:48Z: a pull request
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

/-! ## The places an event enters a task at (`doc.go`, Rules of Step) -/

/-- A taken report moves its own task on (rule 17), returns it to the report's `returnTo` or, where
that is 0 or a review round is rejected, to its return target, or, where that is 0 too, to the place it stands at
again (`returnPlace`, `Step.lean`). A tester's report at testing that states a check states serial (`statesDecide`) is
decided by `decideTesting` instead, which returns the task to the place the standing test record names where the
walk takes it from the task's place (`namedReturn`). That record is the row `rowOf` finds at the task's step, which
the input does not tie to the report: `rows` may hold two rows of one step. -/
def ReportEntry (s : State) (r : Report) (task : String) (place : Int64) : Prop :=
  let source := Case.task s r
  task = source.id ∧
    (place = source.«at» + 1 ∨ place = r.returnTo ∨ place = returnTarget source ∨ place = source.«at» ∨
      statesDecide r = true ∧ (stepAt source source.«at»).1.phase = Testing ∧ 0 < place ∧
        returnRefusal s.issue source source.«at» Testing place = "")

/-- The testing decision of `t` can move it: a tester's report of `t` stands on the check states (`standingTester`:
`t` runs at a step of testing whose row is completed with a serial and no verdict) and `t` waits on nothing else, as
`decideTesting` asks before it moves a task. -/
def TestingDecides (s : State) (t : Task) : Prop :=
  (standingTester s t).2.2 = true ∧ t.wait = ""

/-- The places the testing decision moves a task `t` that stands at `p` to: the place after `p`, or back
(`returnPlace`) to a place a test record names where the walk takes it from `p` (`namedReturn`), to its return
target from `p`, or to `p` again. -/
def TestingTarget (s : State) (t : Task) (p place : Int64) : Prop :=
  place = p + 1 ∨ 0 < place ∧ returnRefusal s.issue t p Testing place = "" ∨
    place = returnTarget { t with «at» := p } ∨ place = p

/-- The testing decision of `t` in the stepping `st` moves it (`decideTesting`): its decision can move it
(`TestingDecides`), its report names a tested head, and the check states at that head leave no check waited for and
do not fail only work already on main. -/
def TestingMovesAt (st : Stepping) (t : Task) : Prop :=
  TestingDecides st.s t ∧ (standingTester st.s t).1.testedHead ≠ "" ∧
    (testingMoveOf st.s t (standingTester st.s t).1 (standingTester st.s t).1.testedHead).waitsFor = "" ∧
    ¬ ((testingMoveOf st.s t (standingTester st.s t).1 (standingTester st.s t).1.testedHead).failing ≠ [] ∧
      (failedOnMain st t (standingTester st.s t).1).2 = true)

/-- At the end of a read or at a wait's bound, the `testing` event decides only the report its wait names
(`testingEventStep`). -/
def TestingWaitIs (e : TestingEvent) (s : State) (t : Task) : Prop :=
  e.cause = CauseHeadUnread ∨ e.cause = CauseWaitBound →
    e.wait.task = t.id ∧ e.wait.completed = (standingTester s t).1.completed ∧
      e.wait.record = (standingTester s t).1.record ∧ e.wait.serial = (standingTester s t).1.serial

/-- A decision of the `testing` event moves a task of the input. The event settles the attestations, which moves on
the tasks waiting for theirs and can rejoin a task, only where a decision moved a task (`testingDecisions`). -/
def TestingMoved (s : State) (e : Event) : Prop :=
  ∃ t ∈ s.tasks, TestingMovesAt { s, effects := [], «at» := e.«at» } t ∧ TestingWaitIs e.testing s t

/-- The testing decision of `t` at the `testing` event `e` moves it, as `TestingMovesAt` reads it, and the event's
wait names its report (`TestingWaitIs`). It does not ask that a fail send back more than work already on main
(`failedOnMain`): that reads the other tasks, which an earlier decision of the same event writes. -/
def TestingDecidesAt (s : State) (e : Event) (t : Task) : Prop :=
  TestingDecides s t ∧ (standingTester s t).1.testedHead ≠ "" ∧
    (testingMoveOf s t (standingTester s t).1 (standingTester s t).1.testedHead).waitsFor = "" ∧
    TestingWaitIs e.testing s t

/-- The places the testing decision of `t`, read in `s`, moves it to: the place after its own, and, where a check fails
at the tested head, back to the place the test record names, where the walk of `issue` takes it from its own
(`returnPlace` of `namedReturn`), which `returnWork` takes. The issue is apart from `s`: a decision after the first of
one event reads the stepping earlier decisions wrote, of the input's issue. -/
def TestingMoveTarget (issue : String) (s : State) (t : Task) (place : Int64) : Prop :=
  place = t.«at» + 1 ∨
    (testingMoveOf s t (standingTester s t).1 (standingTester s t).1.testedHead).failing ≠ [] ∧
      place = returnPlace t (namedReturn issue t (standingTester s t).1)

/-- A move's target reads its state through the tester's row and the check states at the tested head alone. -/
theorem TestingMoveTarget.of_reads {issue : String} {a b : State} {t : Task} {place : Int64}
    (hrow : (standingTester b t).1 = (standingTester a t).1)
    (hmove : ∀ row head, testingMoveOf b t row head = testingMoveOf a t row head)
    (h : TestingMoveTarget issue a t place) : TestingMoveTarget issue b t place := by
  unfold TestingMoveTarget at h ⊢
  rw [hrow, hmove]
  exact h

/-- The testing decision of the `testing` event `e` moves a task the decision moves (`TestingDecidesAt`), from the
place it stands at, to its move's target (`TestingMoveTarget`). Within one event, a decision can also find a task
that an earlier decision's failed attestation returned, as an input, to its last implementation, where its line has a
step of testing there, and the plan attests; the decision then moves it from there. -/
def TestingEntry (s : State) (e : Event) (task : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = task ∧
    (TestingDecidesAt s e t ∧ TestingMoveTarget s.issue s t place ∨
      s.attests = true ∧ (stepAt t (lastImplementation t)).2 = true ∧
        (stepAt t (lastImplementation t)).1.phase = Testing ∧ TestingTarget s t (lastImplementation t) place)

/-- A failed attestation can return an input to its last implementation, and so can a `Settle` a passed task whose own
head's read lacks an input, or that it cannot read, no run of it at its place standing in the current generation
(`returnLacking`, LEGION's decisions of 2026-12-16 22:36Z and 2026-12-17 06:33Z): any task of the input there, where
the plan attests. `lastImplementation` reads 0 where the line implements nothing, and 0 is no place: the copy
returns no input there (`returnInputStep`, `returnLacking`). It reads no failed attestation and no read, so it is
exact only together with the report statement `ValidReportAdvancesRule` (`Proofs.lean`), which states which inputs a
taken report returns, and at a `Settle` the settle statement `SettlePassesAt` (`SettlePasses.lean`), which fixes the
whole answer. -/
def InputReturnEntry (s : State) (task : String) (place : Int64) : Prop :=
  s.attests = true ∧ ∃ input ∈ s.tasks, input.id = task ∧ place = lastImplementation input ∧ place ≠ 0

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

/-- The places the event `e` can enter a task at, by the rules, from the input state `s`: a taken
report's own moves and returns, its returned inputs and the tasks its settle moves on; a pull request
event's move of the task it reaches, or a merge's entry of it again at its place; a held start started; the start an
`AwaitAgent` hands over; a
`Settle`'s moves of the tasks waiting for attestation, its releases of held tasks, and its returns of passed tasks
whose own head's read lacks an input; and, where a decision of the `testing` event moved a task (`TestingMoved`;
`testingDecisions` moves, returns and settles nothing otherwise), the event's decisions (`TestingEntry`), the inputs a
decision returns, and its settle's moves of the tasks waiting for their attestation. -/
def EnteredByEvent (s : State) (e : Event) (task : String) (place : Int64) : Prop :=
  e.kind = EventReport ∧ Taken s e.report ∧
      (ReportEntry s e.report task place ∨ InputReturnEntry s task place ∨
        WaitingAttestationPlaceCandidate s task place) ∨
    e.kind = EventPullRequest ∧ PullRequestPlaceCandidate s e.pullRequest task place ∨
    (e.kind = EventAgentAvailable ∨ e.kind = EventWorkPoint ∧ e.point.kind = "start") ∧ StartEntry s task place ∨
    e.kind = EventAwaitAgent ∧ AwaitEntry s e.agentStart task place ∨
    e.kind = EventSettle ∧ (WaitingAttestationPlaceCandidate s task place ∨ ReleaseEntry s task place ∨
      InputReturnEntry s task place) ∨
    e.kind = EventTesting ∧ TestingMoved s e ∧ (TestingEntry s e task place ∨ InputReturnEntry s task place ∨
      WaitingAttestationPlaceCandidate s task place)

/-- The event runs the settle pass that can rejoin task `task` (doc.go:325-327; the copy's `rejoinAttester`, which
only `settleAttestations` calls): a taken report, a `Settle`, or a `testing` event whose decision moved a task
(`TestingMoved`; `testingDecisions` settles only then), where the plan attests and does not linger, of a task that
implements nothing, at its first attesting step. It reads none of the pass's guards (ready inputs, a current join,
rejected work), so it is exact only together with the settle statement `SettlePassesAt` (`SettlePasses.lean`) at a
`Settle` of a state whose task ids are distinct, where it fixes the whole answer, and at a taken report the report
statement `ValidReportAdvancesRule`, which states a taken report's cases (no theorem fixes a taken report's answer
whole, as `AccWf.SettleForgedCauses.settle_fixed` does for a `Settle`). -/
def JoinedByEvent (s : State) (e : Event) (task : String) : Prop :=
  (e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨ e.kind = EventTesting ∧ TestingMoved s e) ∧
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

end Workflow.C5Frames
