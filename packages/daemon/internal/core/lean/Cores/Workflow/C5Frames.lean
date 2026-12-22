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

/-- S3: `p` is a step of an input task of id `id` whose pass an ended approval makes stale, with the testing steps
(`stalePlaces`, read on the input state `s`: no step changes a plan's attests or its tasks before an approval ends). -/
def StaleIn (s : State) (id : String) (p : Int64) : Prop :=
  ∃ original ∈ s.tasks, original.id = id ∧ p ∈ stalePlaces s original true

/-- S3: each rerun of `t` is one of `original`'s, or a stale step of an input task of its id (`StaleIn`): an ended
approval adds the stale steps, a pass drops the first, a fail or a return clears them. Since S3's Go c2101c3a also a
place `R` admits for `original`'s id: `carryLegacyApproval` (Go `core/workflow/approval.go:531-550`) reruns the
reviewer's step in place at a widened pull request event, at a place that need not be a stale step (a line whose merge
step is the reviewer's, or whose reviewer's step comes after the merge). C5 admits there the places that event may
enter the task it names at (`Workflow.RoundAllow`); with no `R` (every other reader) none. A proof invariant: no C5
statement reads it. -/
def RerunsFrom (s : State) (original t : Task) (R : String → Int64 → Prop := fun _ _ => False) : Prop :=
  ∀ p ∈ t.reruns, p ∈ original.reruns ∨ StaleIn s original.id p ∨ R original.id p

/-- A task's identity, line and own pull request (`pullState`, `pullMergedIntoIssueBase`, which no step writes) come
from the input, unless it is the empty task a lookup that finds nothing answers (`List.getD _ _ default`): empty line,
empty id, and no round (INFRA-6532 spec R7 revised 2026-12-19; only `openRound` writes a round other than the task's
own or 0, and only to a task whose round stands, so with a line). The own pull request is what the move into a merge
reads (`takesMergeAtMove s t`, LEGION's decision of 2026-12-18 01:51Z). Since S3 its reruns come from the input task's
too (`RerunsFrom`, with the places `R` admits). -/
def Linked (s : State) (t : Task) (R : String → Int64 → Prop := fun _ _ => False) : Prop :=
  t.line = [] ∧ t.id = "" ∧ t.round = 0 ∨
    ∃ original ∈ s.tasks, original.id = t.id ∧ original.line = t.line ∧ original.pullState = t.pullState ∧
      original.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase ∧ RerunsFrom s original t R

def LinesFrom (s : State) (tasks : List Task) (R : String → Int64 → Prop := fun _ _ => False) : Prop :=
  ∀ t ∈ tasks, Linked s t R

theorem lines_refl (s : State) {R : String → Int64 → Prop} : LinesFrom s s.tasks R := by
  intro t ht
  exact Or.inr ⟨t, ht, rfl, rfl, rfl, rfl, fun _ hp => Or.inl hp⟩

/-- Lines that admit more reruns (`R'`) hold where they admit fewer (`R`). -/
theorem lines_mono {s : State} {tasks : List Task} {R R' : String → Int64 → Prop} (h : LinesFrom s tasks R)
    (hR : ∀ id p, R id p → R' id p) : LinesFrom s tasks R' := by
  intro t ht
  rcases h t ht with h | ⟨original, ho, hi, hl, hp1, hp2, hrr⟩
  · exact Or.inl h
  · refine Or.inr ⟨original, ho, hi, hl, hp1, hp2, fun p hp => ?_⟩
    rcases hrr p hp with hp | hp | hp
    · exact Or.inl hp
    · exact Or.inr (Or.inl hp)
    · exact Or.inr (Or.inr (hR _ _ hp))

/-- Lines whose allowance admits nothing the event can name (`hR`) are the plain lines (`R` none). -/
theorem lines_of_none {s : State} {tasks : List Task} {R : String → Int64 → Prop} (h : LinesFrom s tasks R)
    (hR : ∀ id p, ¬ R id p) : LinesFrom s tasks :=
  lines_mono h fun id p hp => hR id p hp

theorem linked_getD {s : State} {R : String → Int64 → Prop} {tasks : List Task} (h : LinesFrom s tasks R) (i : Nat) :
    Linked s (tasks.getD i default) R := by
  by_cases hi : i < tasks.length
  · simpa [List.getD_eq_getElem?_getD, hi] using h tasks[i] (List.getElem_mem hi)
  · simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hi), Option.getD_none]
    exact Or.inl ⟨rfl, rfl, rfl⟩

theorem lines_putTask {s : State} {R : String → Int64 → Prop} {tasks : List Task} {i : Nat} {t : Task}
    (h : LinesFrom s tasks R) (ht : Linked s t R) : LinesFrom s (putTask tasks i t) R := by
  intro x hx
  simp only [putTask] at hx
  rcases List.mem_or_eq_of_mem_set hx with hx | rfl
  · exact h x hx
  · exact ht

/-- A place one selection takes is one a broader selection takes. -/
theorem placesFrom_mono {k k' : LineStep → Bool} (hk : ∀ step, k step = true → k' step = true) :
    ∀ (l : List LineStep) (p q : Int64), q ∈ placesFrom k l p → q ∈ placesFrom k' l p
  | [], _, _, h => h
  | step :: rest, p, q, h => by
    unfold placesFrom at h ⊢
    by_cases h1 : k step = true
    · rw [ite_eq_left h1] at h
      rw [ite_eq_left (hk step h1)]
      rcases List.mem_cons.mp h with h | h
      · exact List.mem_cons.mpr (Or.inl h)
      · exact List.mem_cons_of_mem _ (placesFrom_mono hk rest (p + 1) q h)
    · rw [ite_eq_right h1] at h
      have h' := placesFrom_mono hk rest (p + 1) q h
      split
      · exact List.mem_cons_of_mem _ h'
      · exact h'

/-- The stale steps of a state read only its attests and its tasks. -/
theorem stalePlaces_congr {x y : State} (ha : x.attests = y.attests) (ht : x.tasks = y.tasks) (t : Task)
    (testing : Bool) : stalePlaces x t testing = stalePlaces y t testing := by
  simp only [stalePlaces, gateStalePlaces, attestedInputs, ha, ht]

/-- The task a lookup that finds nothing answers has no line, so no stale step. -/
theorem stalePlaces_default (s : State) (testing : Bool) : stalePlaces s default testing = [] := by
  unfold stalePlaces gateStalePlaces typedStalePlaces
  split <;> rfl

theorem stalePlaces_testing {s : State} {t : Task} {testing : Bool} {p : Int64} (h : p ∈ stalePlaces s t testing) :
    p ∈ stalePlaces s t true := by
  unfold stalePlaces at h ⊢
  split
  · rename_i ha
    rw [ite_eq_left ha] at h
    unfold gateStalePlaces at h ⊢
    rw [List.mem_filter] at h ⊢
    have key : ∀ a b c d e f : Bool,
        (a && b && (c || d && e)) = true → (a && b && (c || d && (true || f))) = true := by
      intro a b c d e f
      cases a <;> cases b <;> cases c <;> cases d <;> cases e <;> cases f <;> simp
    exact ⟨h.1, key _ _ _ _ _ _ h.2⟩
  · rename_i ha
    rw [ite_eq_right ha] at h
    unfold typedStalePlaces at h ⊢
    simp only [List.mem_filter] at h ⊢
    refine ⟨placesFrom_mono ?_ _ _ _ h.1, h.2⟩
    intro step hs
    simp only [Bool.and_eq_true, Bool.or_eq_true, Bool.true_and] at hs ⊢
    obtain ⟨h1, h2⟩ := hs
    refine ⟨h1, ?_⟩
    rcases h2 with h2 | ⟨-, h3⟩
    · exact Or.inl h2
    · exact Or.inr h3

/-- A stale step of the input task at `ti`, read on the input state, is a stale step of an input task of its id. -/
theorem staleIn_getD {s : State} {ti : Nat} {p : Int64} (h : p ∈ stalePlaces s (s.tasks.getD ti default) true) :
    StaleIn s (s.tasks.getD ti default).id p := by
  by_cases hi : ti < s.tasks.length
  · refine ⟨s.tasks.getD ti default, ?_, rfl, h⟩
    simp [List.getD_eq_getElem?_getD, hi]
  · have hd : s.tasks.getD ti default = default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hi), Option.getD_none]
    rw [hd, stalePlaces_default] at h
    exact absurd h List.not_mem_nil

/-- A task written from a linked one, with its id, line and own pull request, its reruns among the linked one's or
stale steps of an input task of its id, and its round as it was or cleared. -/
theorem linked_reruns {s : State} {R : String → Int64 → Prop} {t u : Task} (h : Linked s t R) (hid : u.id = t.id)
    (hline : u.line = t.line)
    (hr : ∀ p ∈ u.reruns, p ∈ t.reruns ∨ StaleIn s t.id p)
    (hround : u.round = t.round ∨ u.round = 0 := by first | exact Or.inl rfl | exact Or.inr rfl)
    (hps : u.pullState = t.pullState := by rfl)
    (hpm : u.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase := by rfl) : Linked s u R := by
  rcases h with ⟨h, h', h''⟩ | ⟨original, hm, hi, hl, hp1, hp2, hrr⟩
  · refine Or.inl ⟨hline.trans h, hid.trans h', ?_⟩
    rcases hround with hround | hround
    · exact hround.trans h''
    · exact hround
  · refine Or.inr ⟨original, hm, hi.trans hid.symm, hl.trans hline.symm, hp1.trans hps.symm, hp2.trans hpm.symm,
      fun p hp => ?_⟩
    rcases hr p hp with hp | hp
    · exact hrr p hp
    · exact Or.inr (Or.inl (by rw [hi]; exact hp))

/-- `linked_reruns`, where a rerun may also be a place the allowance `R` admits for the task's id (since S3's Go
c2101c3a: `carryLegacyApproval`'s rerun of the reviewer's step at a widened pull request event). -/
theorem linked_reruns_allowed {s : State} {R : String → Int64 → Prop} {t u : Task} (h : Linked s t R)
    (hid : u.id = t.id) (hline : u.line = t.line)
    (hr : ∀ p ∈ u.reruns, p ∈ t.reruns ∨ StaleIn s t.id p ∨ R t.id p)
    (hround : u.round = t.round ∨ u.round = 0 := by first | exact Or.inl rfl | exact Or.inr rfl)
    (hps : u.pullState = t.pullState := by rfl)
    (hpm : u.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase := by rfl) : Linked s u R := by
  rcases h with ⟨h, h', h''⟩ | ⟨original, hm, hi, hl, hp1, hp2, hrr⟩
  · refine Or.inl ⟨hline.trans h, hid.trans h', ?_⟩
    rcases hround with hround | hround
    · exact hround.trans h''
    · exact hround
  · refine Or.inr ⟨original, hm, hi.trans hid.symm, hl.trans hline.symm, hp1.trans hps.symm, hp2.trans hpm.symm,
      fun p hp => ?_⟩
    rcases hr p hp with hp | hp | hp
    · exact hrr p hp
    · exact Or.inr (Or.inl (by rw [hi]; exact hp))
    · exact Or.inr (Or.inr (by rw [hi]; exact hp))

/-- A task written from a linked one with its id and line, its reruns as they were or left behind (a return out of the
merge, Q2). -/
theorem linked_of_fields {s : State} {R : String → Int64 → Prop} {t u : Task} (h : Linked s t R)
    (hid : u.id = t.id) (hline : u.line = t.line)
    (hrr : u.reruns = t.reruns ∨ u.reruns = [] := by first | exact Or.inl rfl | exact Or.inr rfl)
    (hround : u.round = t.round ∨ u.round = 0 := by first | exact Or.inl rfl | exact Or.inr rfl)
    (hps : u.pullState = t.pullState := by rfl)
    (hpm : u.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase := by rfl) : Linked s u R :=
  linked_reruns h hid hline (fun p hp => by
    rcases hrr with hrr | hrr
    · exact Or.inl (hrr ▸ hp)
    · rw [hrr] at hp; simp at hp) hround hps hpm

theorem linked_forIn {α : Type} {s : State} {R : String → Int64 → Prop} (xs : List α) (t : Task)
    (f : α → Task → Task) (h : Linked s t R) (hf : ∀ a t, Linked s t R → Linked s (f a t) R) :
    Linked s (forIn xs t (fun a t => pure (ForInStep.yield (f a t))) : Id Task) R := by
  induction xs generalizing t with
  | nil => exact h
  | cons a xs ih =>
    rw [List.forIn_cons]
    exact ih (f a t) (hf a t h)

theorem linked_merging {s : State} {R : String → Int64 → Prop} {t : Task} {place : Int64} (h : Linked s t R)
    (hm : (stepAt t place).1.phase = Merging) :
    ∃ original ∈ s.tasks, original.id = t.id ∧
      (stepAt original place).1.phase = Merging ∧ (stepAt original place).1.role = (stepAt t place).1.role := by
  rcases h with ⟨hl, -, -⟩ | ⟨original, ho, hi, hl, -, -, -⟩
  · unfold stepAt at hm
    split at hm <;> simp only [hl, List.getD_nil] at hm <;> exact absurd hm (by decide)
  · have hs : stepAt original place = stepAt t place := by simp only [stepAt, hl]
    exact ⟨original, ho, hi, by rw [hs]; exact hm, by rw [hs]⟩

/-- `linked_merging`, with the input task's own pull request, which is the task's. -/
theorem linked_merging_pull {s : State} {R : String → Int64 → Prop} {t : Task} {place : Int64} (h : Linked s t R)
    (hm : (stepAt t place).1.phase = Merging) :
    ∃ original ∈ s.tasks, original.id = t.id ∧
      (stepAt original place).1.phase = Merging ∧ (stepAt original place).1.role = (stepAt t place).1.role ∧
      original.pullState = t.pullState ∧ original.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase := by
  rcases h with ⟨hl, -⟩ | ⟨original, ho, hi, hl, hp1, hp2, -⟩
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
theorem role_named {s : State} {R : String → Int64 → Prop} {t : Task} (h : Linked s t R) (place : Int64) :
    RoleNamed s t.id place (stepAt t place).1.role := by
  intro hn T hT hid _
  rcases h with ⟨-, h0, -⟩ | ⟨original, ho, hi, hl, -, -, -⟩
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
  s.ownsPullRequest p.pullRequest = true ∧ selected.2 = true ∧ task = source.id ∧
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
again (`returnPlace`, `Step.lean`). -/
def ReportEntry (s : State) (r : Report) (task : String) (place : Int64) : Prop :=
  let source := Case.task s r
  task = source.id ∧
    (place = source.«at» + 1 ∨ place = r.returnTo ∨ place = returnTarget source ∨ place = source.«at»)

/-- A failed attestation can return an input to its last implementation, and so can a `Settle` a passed task whose own
head's read lacks an input, or that it cannot read, no run of it at its place standing in the current generation
(`returnLacking`, LEGION's decisions of 2026-12-16 22:36Z and 2026-12-17 06:33Z): any task of the input there, where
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

/-- S3 (LEGION, 2026-12-17 23:31Z, points 1-3; INFRA-3570 R13): a stale step of a task runs again at its own place
while the task stands at its merge: the first of the task's reruns, or of the steps an ended approval makes stale
(`stalePlaces`, with the testing steps, read on the input state). The input task need not stand at its merge yet: the
event may enter it there (`afterEntry`), and its reruns are the input's. -/
def RerunEntry (s : State) (task : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = task ∧ (place ∈ t.reruns ∨ place ∈ stalePlaces s t true)

/-- A task with no line stands in no step. -/
theorem stepAt_nil {t : Task} {p : Int64} (h : t.line = []) : (stepAt t p).2 = false := by
  unfold stepAt
  rw [h]
  split
  · rfl
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, List.length_nil] at hc
    exact absurd (Int64.le_trans (Int64.not_lt.mp hc.1) (Int64.not_lt.mp hc.2)) (by decide)

/-- A rerun of a task the stepping holds, at a place of its line, is a rerun entry of its id, or a place the
allowance `R` admits for that id (since S3's Go c2101c3a). Old form: `RerunEntry s t.id p` alone, of `Linked s t`
with no allowance. -/
theorem rerunEntry_of_linked {s : State} {R : String → Int64 → Prop} {t : Task} {p : Int64} (h : Linked s t R)
    (hs : (stepAt t p).2 = true) (hp : p ∈ t.reruns ∨ StaleIn s t.id p) : RerunEntry s t.id p ∨ R t.id p := by
  rcases hp with hp | ⟨o, ho, hid, hp⟩
  · rcases h with ⟨hl, -⟩ | ⟨original, ho, hi, -, -, -, hrr⟩
    · rw [stepAt_nil hl] at hs
      cases hs
    · rcases hrr p hp with hp | ⟨o, ho', hid', hp⟩ | hp
      · exact Or.inl ⟨original, ho, hi, Or.inl hp⟩
      · exact Or.inl ⟨o, ho', hid'.trans hi, Or.inr hp⟩
      · exact Or.inr (by rw [← hi]; exact hp)
  · exact Or.inl ⟨o, ho, hid, Or.inr hp⟩

/-- S3 (INFRA-3570 spec v109, R27; the plan's 1.4 row 3; LEGION, 2026-12-17 23:31Z, points 1-3): the widened
`pull_request` event (`cause` not `""`) settles the round of the task it names (`roundAfter`), after the review's own
move (`reviewOn`'s return at the merge, which may return the task's failed inputs, the task among them), and the
round's settle may move that task again from wherever the review put it: on, back to a return target, or its step
again. So the event may enter the task it names at any place of its line. A moot still needs its cause in the step's
own effects (an owe, an `await_agent` or a `take_merge` of that task, place and role, or the merge-base cause), and that
per-effect cause is what keeps each moot tied to an entry this step made. The restatement INFRA-6532 S3's owner
approved on 2026-12-18. -/
def RoundEntry (s : State) (p : PullRequestEvent) (task : String) (_place : Int64) : Prop :=
  let selected := taskIndex s.tasks p.task
  let source := s.tasks.getD selected.1 default
  p.cause ≠ "" ∧ selected.2 = true ∧ task = source.id

/-- The places the event `e` can enter a task at, by the rules, from the input state `s`: a taken
report's own moves and returns, its returned inputs and the tasks its settle moves on; a pull request
event's move of the task it reaches, or a merge's entry of it again at its place, and since S3 every place of the task
whose round it settles (`RoundEntry`) with the inputs that round's return gives back (`InputReturnEntry`, as a
report's); a held start started; the start an `AwaitAgent` hands over; a `Settle`'s moves of the tasks waiting for
attestation, its releases of held tasks, and its returns of passed tasks whose own head's read lacks an input; and
since S3, at a report, a pull request event or a `Settle`, a stale step's run again at its own place (`RerunEntry`).
The S3 entries are the restatement INFRA-6532 S3's owner approved on 2026-12-18 (LEGION 2026-12-17 23:31Z points 1-3,
R13; spec v109 R27). -/
def EnteredByEvent (s : State) (e : Event) (task : String) (place : Int64) : Prop :=
  e.kind = EventReport ∧ Taken s e.report ∧
      (ReportEntry s e.report task place ∨ InputReturnEntry s task place ∨
        WaitingAttestationPlaceCandidate s task place ∨ RerunEntry s task place) ∨
    e.kind = EventPullRequest ∧ (PullRequestPlaceCandidate s e.pullRequest task place ∨
      RoundEntry s e.pullRequest task place ∨ e.pullRequest.cause ≠ "" ∧ InputReturnEntry s task place ∨
      RerunEntry s task place) ∨
    (e.kind = EventAgentAvailable ∨ e.kind = EventWorkPoint ∧ e.point.kind = "start") ∧ StartEntry s task place ∨
    e.kind = EventAwaitAgent ∧ AwaitEntry s e.agentStart task place ∨
    e.kind = EventSettle ∧ (WaitingAttestationPlaceCandidate s task place ∨ ReleaseEntry s task place ∨
      InputReturnEntry s task place ∨ RerunEntry s task place)

/-- The event runs the settle pass that can rejoin task `task` (doc.go:325-327; the copy's `rejoinAttester`, which
only `settleAttestations` calls): a taken report or a `Settle`, where the plan attests and does not linger, of a task
that implements nothing, at its first attesting step. It reads none of the pass's guards (ready inputs, a current
join, rejected work), so it is exact only together with the settle statement `SettlePassesAt` (`SettlePasses.lean`)
at a `Settle` of a state whose task ids are distinct, where it fixes the whole answer, and at a taken report the
report statement `ValidReportAdvancesRule`, which states a taken report's cases (no theorem fixes a taken report's
answer whole, as `AccWf.SettleForgedCauses.settle_fixed` does for a `Settle`). -/
def JoinedByEvent (s : State) (e : Event) (task : String) : Prop :=
  (e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle) ∧ s.attests = true ∧ s.lingers = false ∧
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
