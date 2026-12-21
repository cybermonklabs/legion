import Cores.ProgressLine.Workflow.ProgressReportRound
import Cores.ProgressLine.Workflow.ProgressKept

namespace ProgressLine
open _root_.Workflow

/-!
# Each engine write keeps the invariant within a fact (`WriteKeeps`)

INFRA-6532. `writeKeeps` is the intended invariant for engine writes between core events. It is not proved on the
current model: `writeKeeps_cx` and `Writes.ledger_gitHub_cx` expose a ranked pull request newly merged to main while
the event pull request stays empty. `mergeTakes` then exempts no task. The separate branch-replacement route is refused
by the explicit `KeepsBranchMerge` assumption, which is not true of main's replacement-open route
(`Writes.ReviewRoutes.gitHub_route_breaks`, `gitHub_route_refused`).

The frame proofs below are being refitted to the task's ranked pull request. `ledger_startRun_cx`,
`carried_idle_cx`, `ledger_moves_cx`, `ledger_engineMove_cx`, and `keeps_closeHeld_cx` identify other existing
statements whose scalar or shape-only premises do not establish the task-owned clauses. Those statements remain
unproved, without an added exclusion or premise. The following is the intended proof decomposition, not a claim that
the listed statements have been checked:

- a read's answer, a step's pass head, a join asked again and a join's row finished write fields `Carried` does not
  read (`Keeps`, `keeps_withSame`);
- a join's answer and an engine move to a step exempt the task they leave to start (`Q`), and every other task of the
  state stands as it stood (`ledger_withTask`); the move's handoff cleared writes rows and linked pull requests alone
  (`clearHandoff_frame`, `moveWrite_frame`);
- the start of a run opens the run its task, running idle at that step, carries (`OpenRunAt`, `ledger_startRun`);
  beside it the runs, entries and rows it writes are read by no clause of `Carried` (`ledger_frame`);
- the end of a run that is over leaves its idle task owed a new start there, or the task stands at no step, at place 0
  (`RunOver`, `ledger_runEnd`);
- an engine move to finished leaves its task verifying or done, waiting for nothing, and to passed leaves it at its
  line's end on a plan that attests (`ledger_engineMove`);
- a fall of the close hold leaves each task idle at its merge exempt where the merge is to main (`closeTakes`,
  `keeps_closeHeld`); the wait of a merging task for its attestation and a ready task's join start leave the task
  settled (`Settled`, `ledger_waitAttest`, `ledger_readyJoin`); a retro opened changes no open run's task, place or
  generation (`ledger_retroOpens`);
- the leave and the end change leave every task done, but the merging task of an ended change verifying, and every
  task waiting for nothing; the leave also takes the issue out of the workflow, which `Ledger` does not read: a done or
  verifying task carries what it must in any state, and none is passed (`ledger_endTasks`);
- a new generation with no plan rows leaves its one task unstarted or done (`ledger_newRun`); the default plan at the
  close leaves one unstarted task (`ledger_defaultPlan`); a re-admission that carries its run leaves each carried task
  as it stood, a wait for an agent ended, and owes the start of each running task at a step (`ledger_readmitCarried`);
- a tree member's clear leaves the issue's pull request unmerged and owes the start of each idle task at a step with
  no owed start and no open run (`memberStarts`, `ledger_treeClear`); the run's start recorded leaves each task at the
  step it stood at, every task at place 0 or at a first step that is no retro and no merge (`ledger_runStarted`); a
  version of the plan extends a started task's line by retros and merges, a passed task's line kept
  (`ledger_replan`);
- the engine's ancestry read writes `passedHeadOnMain` alone (`keeps_ancestry`);
- no clause of `Carried` reads the running steps, the issue's place in the workflow, its move time, its told marks, its
  rows, its owner or tree, whether its tree waits, or its children wait (`Keeps`);
- the engine's review handler and its settle of a review round (`EngineWrite.reviewHandler`, `EngineWrite.roundSettle`,
  `ReviewHandler.lean`) write the review consumed, refusals and decisions on rows and linked pull requests, evidence,
  told marks, and the moves of Go's `transition`, which hand each moved task's start off to the fact and write no owed
  start, run, held start or occupant. Each task such a write leaves is the task it was field by field, a task that
  carries what it must in any state (finished, passed at its line's end, or waiting for its attestation: `Settled`), or
  a task idle at a step (`Moves`); one idle at a step where the state before held no idle task of its id is a start the
  write handed off (`handedOff`), and one that was idle there carries the history it carried (`ledger_moves`). A round
  that rejects or approves is open, which for a loaded task (`LoadedState`) means running at a step (`running_of_open`).
  A passed task's round is not judged (`passed_round_unjudged`); the premise that the task is loaded matters
  (`odd_round_breaks`); without the handed-off starts the review writes break the ledger (`handoff_route_breaks`).
-/

namespace Workflow
namespace Progress
namespace Writes

/-! ## Lists -/

theorem getD_lt {α : Type} {l : List α} {k : Nat} (h : k < l.length) (d : α) : l.getD k d = l[k] := by
  simp [List.getD_eq_getElem?_getD, h]

theorem getD_ge {α : Type} {l : List α} {k : Nat} (h : l.length ≤ k) (d : α) : l.getD k d = d := by
  simp [List.getD_eq_getElem?_getD, h]

theorem getD_set_ne {α : Type} {l : List α} {i k : Nat} {x d : α} (h : i ≠ k) :
    (l.set i x).getD k d = l.getD k d := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne h]

theorem mem_getD {l : List Task} {u : Task} (h : u ∈ l) : ∃ k, k < l.length ∧ l.getD k default = u := by
  obtain ⟨k, hk, he⟩ := List.mem_iff_getElem.1 h
  exact ⟨k, hk, by rw [getD_lt hk]; exact he⟩

theorem getD_mem {l : List Task} {k : Nat} (h : k < l.length) : l.getD k default ∈ l := by
  rw [getD_lt h]; exact List.getElem_mem h

/-! ## The fields of a task `Carried` reads -/

/-- Two tasks agree on the fields `Carried` and `invalidAgentWait` read, including the pull fields at a merge. -/
def Same (t' t : Task) : Prop :=
  t'.id = t.id ∧ t'.line = t.line ∧ t'.«at» = t.«at» ∧ t'.state = t.state ∧ t'.wait = t.wait ∧
    t'.ownersRetro = t.ownersRetro ∧
    (StandsAtMerge t → t'.pullState = t.pullState ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase)

theorem Same.refl (t : Task) : Same t t := ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl⟩⟩

theorem stepAt_line {t' t : Task} (h : t'.line = t.line) (p : Int64) : stepAt t' p = stepAt t p := by
  unfold stepAt; rw [h]

theorem stepAt_zero (t : Task) : stepAt t 0 = (default, false) := by
  unfold stepAt; simp

theorem Same.phase {t' t : Task} (h : Same t' t) : phaseAt t' = phaseAt t := by
  unfold phaseAt; rw [stepAt_line h.2.1, h.2.2.1]

theorem Same.idle {t' t : Task} (h : Same t' t) : Idle t' ↔ Idle t := by
  unfold Idle; rw [h.2.2.2.1, h.2.2.2.2.1]

/-- A task written at index `i` that agrees with the task there field by field. -/
theorem same_set {l : List Task} {i : Nat} {x : Task} (hx : Same x (l.getD i default)) (k : Nat) :
    Same ((l.set i x).getD k default) (l.getD k default) := by
  by_cases hik : i = k
  · subst hik
    by_cases hlt : i < l.length
    · rw [C5Frames.getD_set_self hlt]; exact hx
    · rw [getD_ge (by simp; omega), getD_ge (by omega)]; exact Same.refl _
  · rw [getD_set_ne hik]; exact Same.refl _


/-- Lists that agree field by field have the same ids. -/
theorem ids_of_same {l' l : List Task} (hlen : l'.length = l.length)
    (h : ∀ k, Same (l'.getD k default) (l.getD k default)) : l'.map (·.id) = l.map (·.id) := by
  apply List.ext_getElem (by simp [hlen])
  intro k h1 h2
  have hk' : k < l'.length := by simpa using h1
  have hk : k < l.length := by simpa using h2
  have := (h k).1
  rw [getD_lt hk', getD_lt hk] at this
  simpa using this

/-- The held start `w` is as valid in `s'` as in `s` where the generation, the owner's architect and the task the
start's id finds agree on what `invalidAgentWait` reads. -/
theorem invalidAgentWait_eq {s s' : State} {w : AgentWaiter} (hg : s'.generation = s.generation)
    (ho : s'.ownArchitect = s.ownArchitect) (hidx : taskIndex s'.tasks w.task = taskIndex s.tasks w.task)
    (hT : Same (s'.tasks.getD (taskIndex s.tasks w.task).1 default)
      (s.tasks.getD (taskIndex s.tasks w.task).1 default)) :
    invalidAgentWait s' w = invalidAgentWait s w := by
  obtain ⟨-, hl, hat, hst, hw, hr, -⟩ := hT
  unfold invalidAgentWait claimOf
  rw [hidx]
  generalize taskIndex s.tasks w.task = p at hl hat hst hw hr
  rcases p with ⟨ti, found⟩
  simp only [Id.run, hg, ho, stepAt_line hl, hat, hst, hw, hr]

/-! ## What a task carries, read again after a write -/

theorem startOwed_of {s s' : State} {t' t : Task} (ho : s'.owed = s.owed) (hid : t'.id = t.id)
    (hat : t'.«at» = t.«at») (h : StartOwed s t) : StartOwed s' t' := by
  unfold StartOwed at *; rw [ho, hid, hat]; exact h

theorem openRunAt_of {s s' : State} {t' t : Task} (hr : ∀ r ∈ s.openRuns, r ∈ s'.openRuns)
    (hg : s'.generation = s.generation) (hid : t'.id = t.id) (hat : t'.«at» = t.«at») (h : OpenRunAt s t) :
    OpenRunAt s' t' := by
  obtain ⟨r, hm, h1, h2, h3⟩ := h
  exact ⟨r, hr r hm, h1.trans hid.symm, h2.trans hat.symm, h3.trans hg.symm⟩

theorem heldStart_of {s s' : State} {t' t : Task} {i : Nat} (hw : s'.agentWaiters = s.agentWaiters)
    (hg : s'.generation = s.generation) (hid : t'.id = t.id) (hat : t'.«at» = t.«at»)
    (hinv : ∀ w : AgentWaiter, w.task = t.id → invalidAgentWait s' w = invalidAgentWait s w)
    (h : HeldStart s t i) : HeldStart s' t' i := by
  unfold HeldStart at *
  rw [hw, hg, hid, hat, hinv _ h.2.1]; exact h

/-- The ranked pull request of an idle task at its merge, as `Carried` currently reads it: merged only into the issue's
base or with the close held. This is not the run-bound pull request selection needed for a standing merge. -/
def MergeHeld (s : State) (t : Task) : Prop :=
  t.pullState = PullRequestMerged → t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true

/-- The clauses of `Carried` that read only the task's line, place, state and wait, and whether the plan attests. -/
def Local (attests : Bool) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone) ∧
    (t.wait = "" ∨ t.state = TaskRunning ∧ (t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation)) ∧
    (t.state = TaskRunning → (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "") ∧
    (t.state = TaskPassed ∨ t.wait = WaitAttestation → attests = true) ∧
    (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.wait = WaitAttestation → implements t = true → merges t = true)

/-- `Carried`, its clauses grouped by what they read: the task and the plan (`Local`), the merge an idle task at its
merge reads (`MergeHeld`), the history of an idle task, and the held start of a task waiting for its agent. Proved by
normalizing the order of the conjunctions, so a reordering of `Carried`'s clauses leaves it. -/
theorem carried_iff (s : State) (t : Task) : Carried s t ↔
    Local s.attests t ∧ (Idle t → phaseAt t = Merging → MergeHeld s t) ∧ (Idle t → IdleCarried s t) ∧
      (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i) := by
  unfold Carried Local MergeHeld
  simp only [and_assoc, and_comm, and_left_comm]

/-- A running task stands at a step of its line, or has not started: at place 0, waiting for nothing. -/
theorem Local.running {a : Bool} {t : Task} (h : Local a t) (hr : t.state = TaskRunning) :
    (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "" :=
  h.2.2.1 hr

theorem implements_line {t' t : Task} (h : t'.line = t.line) : implements t' = implements t := by
  unfold implements; rw [h]

theorem merges_line {t' t : Task} (h : t'.line = t.line) : merges t' = merges t := by
  unfold merges; rw [h]

/-- `Local` reads only fields `Same` keeps. -/
theorem Local.frame {a : Bool} {t' t : Task} (hT : Same t' t) (h : Local a t) : Local a t' := by
  obtain ⟨-, hl, hpl, hst, hw, -, -⟩ := hT
  unfold Local at *
  simp only [hl, hpl, hst, hw, stepAt_line hl, implements_line hl, merges_line hl]
  exact h

/-- `Carried` read in `s'` from `s`: the task's fields agree, the plan attests as it did, and the merge an idle task at
its merge reads, the history of an idle task and of a task waiting for its agent carry over. -/
theorem carried_frame {s s' : State} {t' t : Task} (hT : Same t' t) (hat : s'.attests = s.attests)
    (hmq : Idle t → phaseAt t = Merging → MergeHeld s t → MergeHeld s' t')
    (hidle : Idle t → IdleCarried s t → IdleCarried s' t')
    (hheld : t.state = TaskRunning → t.wait = WaitAgent → ∀ i, HeldStart s t i → HeldStart s' t' i)
    (h : Carried s t) : Carried s' t' := by
  obtain ⟨hL, hM, hI, hH⟩ := (carried_iff s t).1 h
  refine (carried_iff s' t').2 ⟨hat ▸ hL.frame hT, fun hi hph => ?_, fun hi => ?_, fun hr ha => ?_⟩
  · have hi' : Idle t := hT.idle.1 hi
    have hph' : phaseAt t = Merging := hT.phase.symm.trans hph
    exact hmq hi' hph' (hM hi' hph')
  · have hi' : Idle t := hT.idle.1 hi
    exact hidle hi' (hI hi')
  · have hr' : t.state = TaskRunning := hT.2.2.2.1 ▸ hr
    have ha' : t.wait = WaitAgent := hT.2.2.2.2.1 ▸ ha
    obtain ⟨i, hi⟩ := hH hr' ha'
    exact ⟨i, hheld hr' ha' i hi⟩

/-- `Carried` read in `s'` from `s` where `s'` keeps every field `Carried` reads outside the tasks (the open runs as
`hrun` gives them, the merge as `hmq` does), and the task `invalidAgentWait` finds for the task's id agrees field by
field. -/
theorem carried_keeps {s s' : State} {t' t : Task} (hg : s'.generation = s.generation)
    (ha : s'.ownArchitect = s.ownArchitect) (hat : s'.attests = s.attests) (ho : s'.owed = s.owed)
    (hrun : Idle t → OpenRunAt s t → IdleCarried s' t') (hw : s'.agentWaiters = s.agentWaiters)
    (hmq : Idle t → phaseAt t = Merging → MergeHeld s t → MergeHeld s' t')
    (hidx : taskIndex s'.tasks t.id = taskIndex s.tasks t.id)
    (hfound : Same (s'.tasks.getD (taskIndex s.tasks t.id).1 default) (s.tasks.getD (taskIndex s.tasks t.id).1 default))
    (hT : Same t' t) (h : Carried s t) : Carried s' t' := by
  refine carried_frame hT hat hmq (fun hi hc => ?_) (fun _ _ i hi => ?_) h
  · rcases hc with hc | hc | hc | ⟨h1, h2, h3⟩ | hc
    · exact Or.inl (startOwed_of ho hT.1 hT.2.2.1 hc)
    · exact hrun hi hc
    · exact Or.inr (Or.inr (Or.inl (hT.phase.trans hc)))
    · have hp := hT.2.2.2.2.2.2 ⟨hi.1, h1⟩
      exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hT.phase.trans h1, hp.1.trans h2, hp.2.trans h3⟩)))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (hT.2.2.1.trans hc))))
  · refine heldStart_of hw hg hT.1 hT.2.2.1 (fun w hwt => invalidAgentWait_eq hg ha ?_ ?_) hi
    · rw [hwt]; exact hidx
    · rw [hwt]; exact hfound

/-- The open runs only grow: the open run a task carried stays. -/
theorem run_kept {s s' : State} {t' t : Task} (hr : ∀ r ∈ s.openRuns, r ∈ s'.openRuns)
    (hg : s'.generation = s.generation) (hT : Same t' t) (_ : Idle t) (h : OpenRunAt s t) : IdleCarried s' t' :=
  Or.inr (Or.inl (openRunAt_of hr hg hT.1 hT.2.2.1 h))

/-- A passed task stands at its line's end, which `Ledger` reads of every task, exempt or not. -/
def PassedEnd (t : Task) : Prop :=
  t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length

/-- `Ledger`, its two parts named: every task's place at its line's end where it passed, and every task's history but
an exempt one's. -/
theorem ledger_iff (P : List (String × Int64)) (s : State) :
    Ledger P s ↔ ∀ t ∈ s.tasks, PassedEnd t ∧ ((t.id, t.«at») ∉ P → Carried s t) :=
  Iff.rfl

theorem Ledger.passed {P : List (String × Int64)} {s : State} {t : Task} (h : Ledger P s) (ht : t ∈ s.tasks) :
    PassedEnd t :=
  ((ledger_iff P s).1 h t ht).1

theorem Ledger.carried {P : List (String × Int64)} {s : State} {t : Task} (h : Ledger P s) (ht : t ∈ s.tasks)
    (hn : (t.id, t.«at») ∉ P) : Carried s t :=
  ((ledger_iff P s).1 h t ht).2 hn

theorem ledger_intro {P : List (String × Int64)} {s : State} (hp : ∀ t ∈ s.tasks, PassedEnd t)
    (hc : ∀ t ∈ s.tasks, (t.id, t.«at») ∉ P → Carried s t) : Ledger P s :=
  (ledger_iff P s).2 fun t ht => ⟨hp t ht, hc t ht⟩

theorem PassedEnd.frame {t' t : Task} (hT : Same t' t) (h : PassedEnd t) : PassedEnd t' := by
  unfold PassedEnd at *; rw [hT.2.2.2.1, hT.2.1, hT.2.2.1]; exact h

theorem passedEnd_of_ne {t : Task} (h : t.state ≠ TaskPassed) : PassedEnd t :=
  fun hp => absurd hp h

theorem ledger_mono {P E : List (String × Int64)} {s : State} (hE : ∀ x, x ∉ E → x ∉ P) (h : Ledger P s) :
    Ledger E s :=
  ledger_intro (fun _ ht => Ledger.passed h ht) (fun _ ht hn => Ledger.carried h ht (hE _ hn))

theorem not_mem_append_filter {P Q : List (String × Int64)} {x : String × Int64}
    (h : x ∉ (P ++ Q).filter fun p => p ∉ ([] : List (String × Int64))) : x ∉ P ∧ x ∉ Q := by
  constructor <;> intro hx <;> apply h <;> simp [hx]

theorem mem_handOffs {s : State} {u : Task} (hu : u ∈ s.tasks) (hr : u.state = TaskRunning)
    (hs : (stepAt u u.«at»).2 = true) (hw : u.wait = "" ∨ u.wait = WaitAgent) : (u.id, u.«at») ∈ handOffs s := by
  unfold handOffs
  refine List.mem_map.2 ⟨u, List.mem_filter.2 ⟨hu, ?_⟩, rfl⟩
  rcases hw with hw | hw <;> simp [hr, hs, hw]

/-! ## Writes that keep every field `Carried` reads -/

/-- `s'` keeps every field outside the tasks that `Carried` reads, the merge an idle task at its merge reads unless the
task is exempt by `X`, and its tasks agree with `s`'s field by field. -/
structure Keeps (X : List (String × Int64)) (s s' : State) : Prop where
  gen : s'.generation = s.generation
  arch : s'.ownArchitect = s.ownArchitect
  attests : s'.attests = s.attests
  owed : s'.owed = s.owed
  runs : s'.openRuns = s.openRuns
  waiters : s'.agentWaiters = s.agentWaiters
  mergeHeld : ∀ k, k < s.tasks.length → Idle (taskAt s k) → phaseAt (taskAt s k) = Merging →
    ((taskAt s k).id, (taskAt s k).«at») ∉ X → MergeHeld s (taskAt s k) → MergeHeld s' (taskAt s' k)
  len : s'.tasks.length = s.tasks.length
  tasks : ∀ k, Same (s'.tasks.getD k default) (s.tasks.getD k default)

/-- A write of no field `Carried` reads. -/
theorem Keeps.same {s s' : State} (hg : s'.generation = s.generation) (ha : s'.ownArchitect = s.ownArchitect)
    (hat : s'.attests = s.attests) (ho : s'.owed = s.owed) (hr : s'.openRuns = s.openRuns)
    (hw : s'.agentWaiters = s.agentWaiters) (hc : s'.closeHeld = s.closeHeld)
    (ht : s'.tasks = s.tasks) : Keeps [] s s' :=
  ⟨hg, ha, hat, ho, hr, hw,
    fun k _ _ _ _ h => by unfold MergeHeld taskAt at h ⊢; rw [ht, hc]; exact h,
    by rw [ht], fun _ => by rw [ht]; exact Same.refl _⟩

theorem ledger_keeps {P E X : List (String × Int64)} {s s' : State} (hK : Keeps X s s')
    (hE : ∀ x, x ∉ E → x ∉ P ∧ x ∉ X) (hL : Ledger P s) : Ledger E s' := by
  refine ledger_intro (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    exact (Ledger.passed hL (getD_mem (hK.len ▸ hk))).frame (hK.tasks k)
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have hS := hK.tasks k
  have hkl : k < s.tasks.length := hK.len ▸ hk
  obtain ⟨hnP, hnX⟩ := hE _ hnot
  rw [hS.1, hS.2.2.1] at hnP hnX
  exact carried_keeps hK.gen hK.arch hK.attests hK.owed (run_kept (fun r hr => hK.runs ▸ hr) hK.gen hS)
    hK.waiters (fun hi hph => hK.mergeHeld k hkl hi hph hnX)
    (C5Frames.taskIndex_ids (ids_of_same hK.len hK.tasks) _) (hK.tasks _) hS (Ledger.carried hL (getD_mem hkl) hnP)

/-! Synthetic controls: the event pull request is empty, independently of the task's ranked pull request. -/
def cxMergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "mer" }
def cxMainTask : Task :=
  { (default : Task) with
    id := "m", line := [cxMergeStep], «at» := 1, state := TaskRunning,
    pullState := PullRequestMerged }
def cxBranchTask : Task := { cxMainTask with pullMergedIntoIssueBase := true }
def cxOpenTask : Task := { cxMainTask with pullState := PullRequestOpen }
def cxMainState : State := { (default : State) with tasks := [cxMainTask] }
def cxBranchState : State := { (default : State) with tasks := [cxBranchTask] }
def cxOpenState : State := { (default : State) with tasks := [cxOpenTask] }
def cxRun : OpenRun := { (default : OpenRun) with task := "m", place := 1 }

/-- The revised frame refuses a write that replaces a ranked branch merge. -/
theorem keeps_withSame_cx :
    ¬ Same cxOpenTask (cxBranchState.tasks.getD 0 default) ∧
    ¬ Keeps [] cxBranchState (withTask cxBranchState 0 cxOpenTask) := by
  refine ⟨?_, ?_⟩
  · intro h
    have hp := h.2.2.2.2.2.2 (by decide +kernel : StandsAtMerge cxBranchTask)
    exact (by decide +kernel : cxOpenTask.pullState ≠ cxBranchTask.pullState) hp.1
  · intro h
    have hm := (h.tasks 0).2.2.2.2.2.2 (by decide +kernel : StandsAtMerge cxBranchTask)
    exact (by decide +kernel :
      (taskAt (withTask cxBranchState 0 cxOpenTask) 0).pullState ≠ PullRequestMerged) (hm.1.trans rfl)

/-- A write of one task that keeps its shape and ranked merge fields keeps every task's history. -/
theorem keeps_withSame (s : State) (i : Nat) (x : Task) (hx : Same x (s.tasks.getD i default)) :
    Keeps [] s (withTask s i x) := by
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, ?_, List.length_set, same_set hx⟩
  intro k _ hi hph _ h
  have hp := (same_set hx k).2.2.2.2.2.2 ⟨hi.1, hph⟩
  unfold MergeHeld at h ⊢
  change ((s.tasks.set i x).getD k default).pullState = PullRequestMerged →
    ((s.tasks.set i x).getD k default).pullMergedIntoIssueBase = true ∨ s.closeHeld = true
  rw [hp.1, hp.2]
  exact h

/-- The running steps are read by no clause of `Carried`. -/
theorem keeps_snapshot (s : State) (ra : List AgentOccupant) : Keeps [] s { s with runningAgents := ra } :=
  Keeps.same rfl rfl rfl rfl rfl rfl rfl rfl

/-- Whether the issue wants agents is read by no clause of `Carried`. -/
theorem keeps_wanted (s : State) (out : Bool) : Keeps [] s { s with outOfWorkflow := out } :=
  Keeps.same rfl rfl rfl rfl rfl rfl rfl rfl

/-! ## The end of a run -/

/-- The end of a run that is over keeps every task's history: an idle task at a step whose open run it ends is owed a
new start at that place (`RunOver`); an idle task at no step stands at place 0, which it carries. -/
theorem ledger_runEnd {P : List (String × Int64)} {s : State} {r : OpenRun} (hover : RunOver s r)
    (hL : Ledger P s) : Ledger P { s with openRuns := s.openRuns.erase r } := by
  refine ledger_intro (fun u hu => Ledger.passed hL hu) (fun u hu hnot => ?_)
  have hC := Ledger.carried hL hu hnot
  refine carried_keeps (s := s) rfl rfl rfl rfl (fun hi hc => ?_) rfl (fun _ _ h => h) rfl
    (Same.refl _) (Same.refl _) hC
  obtain ⟨r0, hm, h1, h2, h3⟩ := hc
  by_cases he : r0 = r
  · subst he
    rcases hover with hne | hall
    · exact absurd h3 hne
    · rcases ((carried_iff s u).1 hC).1.running hi.1 with hs | ⟨h0, -⟩
      · exact Or.inl (hall u hu h1.symm hi h2.symm hs)
      · exact Or.inr (Or.inr (Or.inr (Or.inr h0)))
  · exact Or.inr (Or.inl ⟨r0, (List.mem_erase_of_ne he).2 hm, h1, h2, h3⟩)

/-! ## The start of a run -/


section StartRunCounterexample

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- The former scalar start guard admits a ranked main-merged task that the task-owned guard rejects. -/
theorem ledger_startRun_scalar_guard_cx :
    cxRun.generation = cxMainState.generation ∧
      (∀ t ∈ cxMainState.tasks, t.id = cxRun.task → t.«at» = cxRun.place →
        t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
          (phaseAt t = Merging → cxMainState.pullRequest.state = PullRequestMerged →
            cxMainState.pullRequest.mergedIntoIssueBase = true ∨ cxMainState.closeHeld = true)) ∧
      ¬ (phaseAt cxMainTask = Merging → cxMainTask.pullState = PullRequestMerged →
        cxMainTask.pullMergedIntoIssueBase = true ∨ cxMainState.closeHeld = true) ∧
      Ledger [("m", 1)] cxMainState ∧
      ¬ Ledger (([("m", (1 : Int64))] ++ []).filter fun p => p ∉ [(cxRun.task, cxRun.place)])
        { cxMainState with openRuns := cxMainState.openRuns ++ [cxRun] } := by
  refine ⟨rfl, ?_, by decide +kernel, ?_, ?_⟩
  · intro t ht _ _
    simp only [cxMainState, List.mem_singleton] at ht
    subst t
    refine ⟨rfl, rfl, by decide +kernel, ?_⟩
    intro _ hs
    exact False.elim ((by decide +kernel : cxMainState.pullRequest.state ≠ PullRequestMerged) hs)
  · unfold Ledger; decide +kernel
  · unfold Ledger; decide +kernel

end StartRunCounterexample

/-- Starting a run keeps the ledger where the started task's merge guard holds. -/
theorem ledger_startRun {P : List (String × Int64)} {s : State} {r : OpenRun} (hg : r.generation = s.generation)
    (hrun : ∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
      t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
        (phaseAt t = Merging → t.pullState = PullRequestMerged →
          t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true))
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ [(r.task, r.place)]) { s with openRuns := s.openRuns ++ [r] } := by
  refine ledger_intro (fun u hu => Ledger.passed hL hu) (fun u hu hnot => ?_)
  by_cases he : u.id = r.task ∧ u.«at» = r.place
  · obtain ⟨hs, hw, hstep, hmerge⟩ := hrun u hu he.1 he.2
    have hna : u.wait ≠ WaitAgent := by rw [hw]; decide
    refine (carried_iff _ u).2 ⟨?_, fun _ hph => hmerge hph,
      fun _ => Or.inr (Or.inl ⟨r, List.mem_append_right _ (List.mem_singleton_self _), he.1.symm, he.2.symm, hg⟩),
      fun _ ha => absurd ha hna⟩
    unfold Local
    simp [hs, hw, hstep, TaskRunning, TaskPassed, TaskVerifying, TaskDone, WaitAgent, WaitJoin, WaitAttestation]
  · have hn : (u.id, u.«at») ∉ P := by
      intro hp
      apply hnot
      simp only [List.append_nil, List.mem_filter, List.mem_singleton, Prod.mk.injEq, decide_eq_true_eq]
      exact ⟨hp, he⟩
    exact carried_keeps (s := s) rfl rfl rfl rfl
      (run_kept (fun r0 h0 => List.mem_append_left _ h0) rfl (Same.refl _)) rfl
      (fun _ _ h => h) rfl (Same.refl _) (Same.refl _) (Ledger.carried hL hu hn)

/-- An open run a write adds that gives no start (the retro's starts, `EngineWrite.retroStart`, `retroRestart`): every
task carries what it carried, the open runs only growing. -/
theorem ledger_openRun {P : List (String × Int64)} {s : State} {r : OpenRun} (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) { s with openRuns := s.openRuns ++ [r] } := by
  refine ledger_intro (fun u hu => Ledger.passed hL hu) (fun u hu hnot => ?_)
  have hn : (u.id, u.«at») ∉ P := by
    intro hp
    apply hnot
    simp only [List.append_nil, List.mem_filter, List.not_mem_nil, not_false_eq_true, decide_true, and_true]
    exact hp
  exact carried_keeps (s := s) rfl rfl rfl rfl
    (run_kept (fun r0 h0 => List.mem_append_left _ h0) rfl (Same.refl _)) rfl
    (fun _ _ h => h) rfl (Same.refl _) (Same.refl _) (Ledger.carried hL hu hn)

/-! ## Writes of one task -/

/-- A write of the task at index `i`, a task of the state, keeps the history of every other task: with distinct ids,
the task each held start of another task finds stands where it stood. The written task stands at its line's end where
it passed (`hxp`), and carries what `hx` gives or is exempt. -/
theorem ledger_withTask {P E : List (String × Int64)} {s : State} {i : Nat} {x : Task}
    (hN : (s.tasks.map (·.id)).Nodup) (hid : (s.tasks.getD i default).id = x.id) (hi : i < s.tasks.length)
    (hE : ∀ y : String × Int64, y ∉ E → y.1 ≠ x.id → y ∉ P) (hxp : PassedEnd x)
    (hx : (x.id, x.«at») ∉ E → Carried (withTask s i x) x) (hL : Ledger P s) : Ledger E (withTask s i x) := by
  refine ledger_intro (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨m, hm, rfl⟩ := mem_getD hu
    have hml : m < s.tasks.length := by simpa [withTask] using hm
    by_cases hmi : i = m
    · subst hmi
      have hget : (withTask s i x).tasks.getD i default = x := C5Frames.getD_set_self hml
      rw [hget]; exact hxp
    · have hget : (withTask s i x).tasks.getD m default = s.tasks.getD m default := getD_set_ne hmi
      rw [hget]; exact Ledger.passed hL (getD_mem hml)
  obtain ⟨m, hm, rfl⟩ := mem_getD hu
  have hml : m < s.tasks.length := by simpa [withTask] using hm
  by_cases hmi : i = m
  · subst hmi
    have hget : (withTask s i x).tasks.getD i default = x := C5Frames.getD_set_self hml
    rw [hget] at hnot ⊢
    exact hx hnot
  · have hget : (withTask s i x).tasks.getD m default = s.tasks.getD m default := getD_set_ne hmi
    rw [hget] at hnot ⊢
    have hne : (s.tasks.getD m default).id ≠ x.id := by
      rw [← hid]; intro h
      have h1 := C5Frames.taskIndex_nodup hN hml
      rw [h, C5Frames.taskIndex_nodup hN hi] at h1
      exact hmi (Prod.mk.inj h1).1
    have hn : ((s.tasks.getD m default).id, (s.tasks.getD m default).«at») ∉ P := hE _ hnot hne
    refine carried_keeps (s := s) rfl rfl rfl rfl (run_kept (fun _ h0 => h0) rfl (Same.refl _)) rfl
      (fun _ _ h => h) (C5Frames.taskIndex_ids (C5Frames.map_id_set hid) _) ?_
      (Same.refl _) (Ledger.carried hL (getD_mem hml) hn)
    rw [C5Frames.taskIndex_nodup hN hml]
    show Same ((withTask s i x).tasks.getD m default) _
    rw [hget]; exact Same.refl _

/-- The answer of a join ends the task's wait for it and leaves its start owed: the task is exempt. -/
theorem ledger_joinAnswer {P : List (String × Int64)} {s : State} {i : Nat} {head : String} {inputs : List Input}
    {blocked : Bool} (hN : (s.tasks.map (·.id)).Nodup) (hj : (s.tasks.getD i default).wait = WaitJoin)
    (hL : Ledger P s) :
    Ledger ((P ++ [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)]).filter fun p =>
        p ∉ ([] : List (String × Int64)))
      (withTask s i { (s.tasks.getD i default) with
        wait := "", joinedHead := head, joinedInputs := inputs, joinBlocked := blocked }) := by
  have hi : i < s.tasks.length := by
    rcases Nat.lt_or_ge i s.tasks.length with h | h
    · exact h
    · rw [getD_ge h] at hj
      exact absurd hj (by decide)
  exact ledger_withTask hN rfl hi (fun _ hy _ => (not_mem_append_filter hy).1)
    ((Ledger.passed hL (getD_mem hi)).frame ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl⟩⟩)
    (fun h => absurd (List.mem_singleton_self _) (not_mem_append_filter h).2) hL

/-- A task that is verifying or done and waits for nothing carries what it must. -/
theorem carried_done {s : State} {t : Task} (hd : isDone t = true) (hw : t.wait = "") : Carried s t := by
  have hst : t.state = TaskVerifying ∨ t.state = TaskDone := by
    unfold isDone at hd; simpa using hd
  have hr : t.state ≠ TaskRunning := by rcases hst with h | h <;> rw [h] <;> decide
  refine (carried_iff s t).2 ⟨?_, fun h => absurd h.1 hr, fun h => absurd h.1 hr, fun h => absurd h hr⟩
  unfold Local
  rcases hst with h | h <;>
    simp [h, hw, TaskRunning, TaskPassed, TaskVerifying, TaskDone, WaitAgent, WaitJoin, WaitAttestation]

/-! ## A re-admission that carries its run -/

/-- An orphan's re-admission that carries its run (`EngineWrite.readmitCarried`) writes each task where it stood, a
wait for an agent ended: a carried task carries what it carried, but where it runs at a step waiting for nothing, and
then the re-admission leaves its start owed (`handOffs`). A task waiting for its agent ran at a step, so it is one of
those. A task that has not started (place 0) carries that. The plan attests as it did. -/
theorem ledger_readmitCarried {P : List (String × Int64)} {s s' : State} (hlen : s'.tasks.length = s.tasks.length)
    (ht : ∀ k, k < s.tasks.length →
      taskAt s' k = { taskAt s k with
        wait := (if (taskAt s k).wait = WaitAgent then "" else (taskAt s k).wait),
        retroHeldTold := (taskAt s' k).retroHeldTold, joinUnqueued := (taskAt s' k).joinUnqueued,
        agentHeldByChildren := false, pullHead := (taskAt s' k).pullHead,
        pullMergeForward := (taskAt s' k).pullMergeForward })
    (hatt : s'.attests = s.attests) (hL : Ledger P s) :
    Ledger ((P ++ handOffs s').filter fun p => p ∉ ([] : List (String × Int64))) s' := by
  have hF : ∀ k, k < s'.tasks.length →
      (s'.tasks.getD k default).id = (s.tasks.getD k default).id ∧
      (s'.tasks.getD k default).line = (s.tasks.getD k default).line ∧
      (s'.tasks.getD k default).«at» = (s.tasks.getD k default).«at» ∧
      (s'.tasks.getD k default).state = (s.tasks.getD k default).state ∧
      (s'.tasks.getD k default).ownersRetro = (s.tasks.getD k default).ownersRetro ∧
      (s'.tasks.getD k default).wait =
        if (s.tasks.getD k default).wait = WaitAgent then "" else (s.tasks.getD k default).wait := by
    intro k hk
    have he := ht k (hlen ▸ hk)
    dsimp only [taskAt] at he
    rw [he]
    exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  refine ledger_intro (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    obtain ⟨-, hl, hat, hst, -, -⟩ := hF k hk
    have hp := Ledger.passed hL (getD_mem (hlen ▸ hk))
    unfold PassedEnd at hp ⊢
    rw [hst, hl, hat]
    exact hp
  obtain ⟨hnP, hnH⟩ := not_mem_append_filter hnot
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have hkl : k < s.tasks.length := hlen ▸ hk
  obtain ⟨hid, hl, hat, hst, hor, hw⟩ := hF k hk
  rw [hid, hat] at hnP
  have hC := Ledger.carried hL (getD_mem hkl) hnP
  have hLoc := ((carried_iff s _).1 hC).1
  have hout : (s'.tasks.getD k default).state = TaskRunning →
      (stepAt (s'.tasks.getD k default) (s'.tasks.getD k default).«at»).2 = true →
      (s'.tasks.getD k default).wait ≠ "" :=
    fun hr hs hw0 => hnH (mem_handOffs hu hr hs (Or.inl hw0))
  by_cases hwa : (s.tasks.getD k default).wait = WaitAgent
  · exfalso
    simp only [hwa, ↓reduceIte] at hw
    have hr : (s.tasks.getD k default).state = TaskRunning := by
      rcases hLoc.2.1 with h0 | ⟨h0, -⟩
      · rw [hwa] at h0; exact absurd h0 (by decide)
      · exact h0
    rcases hLoc.running hr with hs | ⟨-, h0⟩
    · exact hout (hst.trans hr) (by rw [stepAt_line hl, hat]; exact hs) hw
    · rw [hwa] at h0; exact absurd h0 (by decide)
  · simp only [hwa, ↓reduceIte] at hw
    have hpull := ht k hkl
    dsimp only [taskAt] at hpull
    have hps : (s'.tasks.getD k default).pullState = (s.tasks.getD k default).pullState := by rw [hpull]
    have hpb : (s'.tasks.getD k default).pullMergedIntoIssueBase =
        (s.tasks.getD k default).pullMergedIntoIssueBase := by rw [hpull]
    have hS : Same (s'.tasks.getD k default) (s.tasks.getD k default) :=
      ⟨hid, hl, hat, hst, hw, hor, fun _ => ⟨hps, hpb⟩⟩
    have hLoc' : Local s'.attests (s'.tasks.getD k default) := by rw [hatt]; exact hLoc.frame hS
    refine (carried_iff s' _).2 ⟨hLoc', fun hi hph => ?_, fun hi => ?_, fun _ ha => absurd (hw.symm.trans ha) hwa⟩
    · rcases hLoc'.running hi.1 with hs | ⟨h0, -⟩
      · exact absurd hi.2 (hout hi.1 hs)
      · exfalso
        unfold phaseAt at hph
        rw [h0, stepAt_zero] at hph
        exact absurd hph (by decide)
    · rcases hLoc'.running hi.1 with hs | ⟨h0, -⟩
      · exact absurd hi.2 (hout hi.1 hs)
      · exact Or.inr (Or.inr (Or.inr (Or.inr h0)))

/-! ## A new generation, the default plan, the ancestry read and the tasks a write leaves unstarted -/

/-- A task that has not started (running at place 0, waiting for nothing) carries what it must in any state: it stands
at no step, so it is at no merge, waits for no agent, and carries that it has not started (`IdleCarried`). -/
theorem carried_unstarted {s : State} {t : Task} (h : Unstarted t) : Carried s t := by
  obtain ⟨hs, hw, h0⟩ := h
  have hna : t.wait ≠ WaitAgent := by rw [hw]; decide
  have hph : phaseAt t ≠ Merging := by
    unfold phaseAt; rw [h0, stepAt_zero]; decide
  refine (carried_iff s t).2 ⟨?_, fun _ hm => absurd hm hph, fun _ => Or.inr (Or.inr (Or.inr (Or.inr h0))),
    fun _ ha => absurd ha hna⟩
  unfold Local
  simp [hs, hw, h0, TaskRunning, TaskPassed, TaskVerifying, TaskDone, WaitAgent, WaitJoin, WaitAttestation]

/-- A new generation with no plan rows (`EngineWrite.newRun`) leaves one task, the run's, unstarted (running at place
0, waiting for nothing) or done: each carries what it must in any state. -/
theorem ledger_newRun {E : List (String × Int64)} {s' : State} {st : TaskState} {a : Int64} {line : List LineStep}
    (ht : s'.tasks = [noPlanTask st a line]) (hcase : st = TaskRunning ∧ a = 0 ∨ st = TaskDone) : Ledger E s' := by
  have hc : ∀ u ∈ s'.tasks, Carried s' u ∧ u.state ≠ TaskPassed := by
    intro u hu
    rw [ht, List.mem_singleton] at hu
    subst hu
    rcases hcase with ⟨rfl, rfl⟩ | rfl
    · exact ⟨carried_unstarted ⟨rfl, rfl, rfl⟩, by show TaskRunning ≠ TaskPassed; decide⟩
    · exact ⟨carried_done (by show (TaskDone == TaskVerifying || TaskDone == TaskDone) = true; decide) rfl,
        by show TaskDone ≠ TaskPassed; decide⟩
  exact ledger_intro (fun u hu => passedEnd_of_ne (hc u hu).2) (fun u hu _ => (hc u hu).1)

/-- The default plan at the close (`EngineWrite.defaultPlanAtClose`) leaves one task, unstarted. -/
theorem ledger_defaultPlan {E : List (String × Int64)} {s : State} {line : List LineStep} :
    Ledger E { s with tasks := [{ (default : Task) with id := "default", line, state := TaskRunning, «at» := 0 }] } := by
  have hc : ∀ u ∈ [{ (default : Task) with id := "default", line, state := TaskRunning, «at» := 0 }], Unstarted u := by
    intro u hu
    rw [List.mem_singleton] at hu
    subst hu
    exact ⟨rfl, rfl, rfl⟩
  refine ledger_intro (fun u hu => passedEnd_of_ne ?_) (fun u hu _ => carried_unstarted (hc u hu))
  rw [(hc u hu).1]; decide

/-- **The leave and the end change** (`EngineWrite.endTasks`): every task ends done, but the merging task of an ended
change stands verifying (`leave = false`), and every task waits for nothing; the leave also takes the issue out of the
workflow, which `Ledger` does not read. A done or verifying task that waits for nothing carries what it must in any
state (`carried_done`), and none is passed, so the ledger holds of any list. -/
theorem ledger_endTasks {P : List (String × Int64)} {s : State} {ts : List Task} {leave : Bool}
    (hlen : ts.length = s.tasks.length)
    (ht : ∀ k, k < s.tasks.length → ts.getD k default =
      { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                        wait := "" }) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64)))
      { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } := by
  have hc : ∀ u ∈ ts, isDone u = true ∧ u.wait = "" := by
    intro u hu
    obtain ⟨k, hk, rfl⟩ := mem_getD hu
    rw [ht k (hlen ▸ hk)]
    refine ⟨?_, rfl⟩
    unfold isDone
    dsimp only
    by_cases hm : leave = false ∧ merges (taskAt s k) = true
    · rw [if_pos hm]; decide
    · rw [if_neg hm]; decide
  have hnp : ∀ u ∈ ts, u.state ≠ TaskPassed := by
    intro u hu hp
    have hd := (hc u hu).1
    unfold isDone at hd
    rw [hp] at hd
    exact absurd hd (by decide)
  exact ledger_intro (fun u hu => passedEnd_of_ne (hnp u hu))
    (fun u hu _ => carried_done (hc u hu).1 (hc u hu).2)

/-- **The next change the engine opens over a plan** (`EngineWrite.versionChange`, `EngineWrite.keptChange`, LEGION
2026-12-19 05:54:34Z and 09:17:15Z, `VersionRules.opens_one_change`): each task it carries is a task of the plan in
force, passed at its line's end, done, or waiting at no act; each task it adds waits at no act. Each carries what it
must, and the change owes no start. -/
theorem ledger_openChange {P : List (String × Int64)} {s : State} {w : List Task}
    (hw : ∀ t ∈ w, t ∈ s.tasks ∨ Unstarted t)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "")
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) (VersionRules.openChange s w) := by
  have hpassed : ∀ t : Task, t.state = TaskPassed → (carriedOf t).state = TaskPassed := fun t hp => by
    show (if t.state == TaskVerifying then TaskDone else t.state) = TaskPassed
    rw [hp]; decide
  have hback : ∀ t : Task, (carriedOf t).state = TaskPassed → t.state = TaskPassed := fun t hp => by
    have e : (carriedOf t).state = (if t.state == TaskVerifying then TaskDone else t.state) := rfl
    rw [e] at hp
    split at hp
    · exact absurd hp (by decide)
    · exact hp
  have hmap : ∀ u ∈ (VersionRules.openChange s w).tasks, ∃ t ∈ w, u = carriedOf t := fun u hu => by
    obtain ⟨t, ht, rfl⟩ := List.mem_map.mp hu
    exact ⟨t, ht, rfl⟩
  refine ledger_intro (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨t, ht, rfl⟩ := hmap u hu
    rcases hw t ht with hx | hs
    · exact fun hp => Ledger.passed (t := t) hL hx (hback t hp)
    · exact passedEnd_of_ne (by rw [(carriedOf_unstarted hs).1]; decide)
  · obtain ⟨t, ht, rfl⟩ := hmap u hu
    rcases hw t ht with hx | hs
    · obtain ⟨hstate, hwt⟩ := hfin t hx
      rcases hstate with hp | hd | hs
      · have hC := Ledger.carried hL hx ((not_mem_append_filter hnot).1)
        have hp' := hpassed t hp
        have hr : (carriedOf t).state ≠ TaskRunning := by rw [hp']; decide
        have hw' : (carriedOf t).wait = "" := hwt
        refine ⟨Or.inr (Or.inl hp'), Or.inl hw', fun h => absurd h hr, fun _ => hC.2.2.2.1 (Or.inl hp),
          fun _ => hC.2.2.2.2.1 hp, fun h => ?_, fun h => absurd h.1 hr, fun h => absurd h.1 hr,
          fun h => absurd h hr⟩
        rw [hw'] at h
        exact absurd h (by decide)
      · exact carried_done (by rw [isDone_carriedOf]; exact hd) hwt
      · exact carried_unstarted (carriedOf_unstarted hs)
    · exact carried_unstarted (carriedOf_unstarted hs)

/-- **The version a kept request writes** (`EngineWrite.versionKept`): each task it writes is a task of the plan in
force, which carries what it must there and waits for nothing (so it holds no start), or waits at no act. -/
theorem ledger_versionKept {P : List (String × Int64)} {s : State} {v : VersionRules.Version}
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "")
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64)))
      { s with tasks := VersionRules.written s v } := by
  refine ledger_intro (fun u hu => ?_) (fun u hu hnot => ?_)
  · rcases written_mem_or_unstarted hu with hx | hs
    · exact Ledger.passed hL hx
    · exact passedEnd_of_ne (by rw [hs.1]; decide)
  · rcases written_mem_or_unstarted hu with hx | hs
    · have hC := Ledger.carried hL hx ((not_mem_append_filter hnot).1)
      unfold Carried at hC ⊢
      obtain ⟨c1, c2, c3, c4, c5, c6, c7, c8, -⟩ := hC
      refine ⟨c1, c2, c3, c4, c5, c6, c7, c8, fun _ hw => absurd hw ?_⟩
      rw [(hfin u hx).2]
      decide
    · exact carried_unstarted hs

/-- The engine's ancestry read writes each task's `passedHeadOnMain` alone. -/
theorem keeps_ancestry {s : State} {tasks : List Task} (h : AncestryWrite s tasks) : Keeps [] s { s with tasks } := by
  obtain ⟨hlen, ht⟩ := h
  have hP : ∀ k, (tasks.getD k default).pullState = (s.tasks.getD k default).pullState ∧
      (tasks.getD k default).pullMergedIntoIssueBase = (s.tasks.getD k default).pullMergedIntoIssueBase := by
    intro k
    by_cases hk : k < tasks.length
    · rw [(ht k hk).1]; exact ⟨rfl, rfl⟩
    · rw [getD_ge (by omega), getD_ge (by omega)]; exact ⟨rfl, rfl⟩
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, ?_, hlen, fun k => ?_⟩
  · intro k _ _ _ _ h
    unfold MergeHeld at h ⊢
    rw [(hP k).1, (hP k).2]
    exact h
  · show Same (tasks.getD k default) (s.tasks.getD k default)
    by_cases hk : k < tasks.length
    · rw [(ht k hk).1]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl⟩⟩
    · rw [getD_ge (by omega), getD_ge (by omega)]; exact Same.refl _

/-! ## The review handler and the settle of a review round

The engine's review moves follow Go's `transition` (`ReviewHandler.lean`): they write no owed start, no run, no held
start and no occupant of the core's, and hand each moved task's start off to the fact (`handedOff`). Each task such a
write leaves is the task it was, field by field; a task that carries what it must in any state (`Settled`); or a task
idle at a step (`MovedTask`, `Moves`). -/

/-- A task that carries what it must in any state of a plan that attests as `a` says: `Local`, and neither idle nor
waiting for its agent, so it reads no history and no held start. -/
def Settled (a : Bool) (t : Task) : Prop := Local a t ∧ ¬ Idle t ∧ t.wait ≠ WaitAgent

/-- A review move keeps the task's ranked merge fields: `MoveTask` updates the plan place, state and waits but not a
pull request (`record/plan.go:1703-1744`). The task keeps its shape, is settled, or is idle at a step. -/
def MovedTask (a : Bool) (t' t : Task) : Prop :=
  t'.id = t.id ∧ t'.line = t.line ∧ (Same t' t ∨ Settled a t' ∨ Idle t' ∧ (stepAt t' t'.«at»).2 = true) ∧
    t'.pullState = t.pullState ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase

theorem Same.trans {a b c : Task} (h1 : Same a b) (h2 : Same b c) : Same a c := by
  refine ⟨h1.1.trans h2.1, h1.2.1.trans h2.2.1, h1.2.2.1.trans h2.2.2.1,
    h1.2.2.2.1.trans h2.2.2.2.1, h1.2.2.2.2.1.trans h2.2.2.2.2.1,
    h1.2.2.2.2.2.1.trans h2.2.2.2.2.2.1, ?_⟩
  intro hm
  have hp1 := h1.2.2.2.2.2.2 ⟨h2.2.2.2.1.trans hm.1, h2.phase.trans hm.2⟩
  have hp2 := h2.2.2.2.2.2.2 hm
  exact ⟨hp1.1.trans hp2.1, hp1.2.trans hp2.2⟩

theorem Settled.frame {a : Bool} {t' t : Task} (hT : Same t' t) (h : Settled a t) : Settled a t' :=
  ⟨h.1.frame hT, fun hi => h.2.1 (hT.idle.1 hi), by rw [hT.2.2.2.2.1]; exact h.2.2⟩

theorem MovedTask.refl (a : Bool) (t : Task) : MovedTask a t t := ⟨rfl, rfl, Or.inl (Same.refl t), rfl, rfl⟩

theorem MovedTask.trans {a : Bool} {z y x : Task} (h1 : MovedTask a z y) (h2 : MovedTask a y x) :
    MovedTask a z x := by
  refine ⟨h1.1.trans h2.1, h1.2.1.trans h2.2.1, ?_, h1.2.2.2.1.trans h2.2.2.2.1,
    h1.2.2.2.2.trans h2.2.2.2.2⟩
  rcases h1.2.2.1 with h | h | h
  · rcases h2.2.2.1 with h' | h' | ⟨hi, hs⟩
    · exact Or.inl (h.trans h')
    · exact Or.inr (Or.inl (h'.frame h))
    · refine Or.inr (Or.inr ⟨h.idle.2 hi, ?_⟩)
      rw [stepAt_line h.2.1, h.2.2.1]
      exact hs
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr h)

/-- A task verifying or done that waits for nothing is settled. -/
theorem settled_finished {a : Bool} {t : Task} (hd : t.state = TaskDone ∨ t.state = TaskVerifying)
    (hw : t.wait = "") : Settled a t := by
  have hr : t.state ≠ TaskRunning := by rcases hd with h | h <;> rw [h] <;> decide
  have hp : t.state ≠ TaskPassed := by rcases hd with h | h <;> rw [h] <;> decide
  have hwa : t.wait ≠ WaitAttestation := by rw [hw]; decide
  refine ⟨⟨?_, Or.inl hw, fun h => absurd h hr, fun h => ?_, fun h => absurd h hp, fun h => absurd h hwa⟩,
    fun h => hr h.1, by rw [hw]; decide⟩
  · rcases hd with h | h
    · exact Or.inr (Or.inr (Or.inr h))
    · exact Or.inr (Or.inr (Or.inl h))
  · rcases h with h | h
    · exact absurd h hp
    · exact absurd h hwa

/-- A task passed at its line's end, waiting for nothing, on a plan that attests, is settled. -/
theorem settled_passed {a : Bool} {t : Task} (hp : t.state = TaskPassed) (hw : t.wait = "") (ha : a = true)
    (hend : Int64.ofNat t.line.length < t.«at» + 1) (hlen : 0 < t.line.length) : Settled a t := by
  have hr : t.state ≠ TaskRunning := by rw [hp]; decide
  have hwa : t.wait ≠ WaitAttestation := by rw [hw]; decide
  exact ⟨⟨Or.inr (Or.inl hp), Or.inl hw, fun h => absurd h hr, fun _ => ha, fun _ => ⟨hend, hlen⟩,
    fun h => absurd h hwa⟩, fun h => hr h.1, by rw [hw]; decide⟩

/-- A task running at a step and waiting for its attestation, on a plan that attests, is settled where it merges if
it implements. -/
theorem settled_waiting {a : Bool} {t : Task} (hr : t.state = TaskRunning) (hw : t.wait = WaitAttestation)
    (hs : (stepAt t t.«at»).2 = true) (ha : a = true) (hm : implements t = true → merges t = true) :
    Settled a t := by
  have hp : t.state ≠ TaskPassed := by rw [hr]; decide
  exact ⟨⟨Or.inl hr, Or.inr ⟨hr, Or.inr (Or.inr hw)⟩, fun _ => Or.inl hs, fun _ => ha, fun h => absurd h hp,
    fun _ => hm⟩, fun h => by rw [h.2] at hw; exact absurd hw (by decide), by rw [hw]; decide⟩

/-- A task running at a step and waiting for its join is settled. -/
theorem settled_join {a : Bool} {t : Task} (hr : t.state = TaskRunning) (hw : t.wait = WaitJoin)
    (hs : (stepAt t t.«at»).2 = true) : Settled a t := by
  have hp : t.state ≠ TaskPassed := by rw [hr]; decide
  have hwa : t.wait ≠ WaitAttestation := by rw [hw]; decide
  exact ⟨⟨Or.inl hr, Or.inr ⟨hr, Or.inr (Or.inl hw)⟩, fun _ => Or.inl hs,
    fun h => h.elim (fun h => absurd h hp) (fun h => absurd h hwa), fun h => absurd h hp, fun h => absurd h hwa⟩,
    fun h => by rw [h.2] at hw; exact absurd hw (by decide), by rw [hw]; decide⟩


/-- The fields outside the tasks that `Carried` reads, the same in `x` as in `s`. -/
def Frame (s x : State) : Prop :=
  x.generation = s.generation ∧ x.ownArchitect = s.ownArchitect ∧ x.attests = s.attests ∧ x.owed = s.owed ∧
    x.openRuns = s.openRuns ∧ x.agentWaiters = s.agentWaiters ∧ x.closeHeld = s.closeHeld

theorem Frame.refl (s : State) : Frame s s := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem Frame.trans {s x y : State} (h1 : Frame s x) (h2 : Frame x y) : Frame s y := by
  obtain ⟨a1, a2, a3, a4, a5, a6, a7⟩ := h1
  obtain ⟨b1, b2, b3, b4, b5, b6, b7⟩ := h2
  exact ⟨b1.trans a1, b2.trans a2, b3.trans a3, b4.trans a4, b5.trans a5, b6.trans a6, b7.trans a7⟩

/-- Proves `Frame x y` where `y` writes no field of it. -/
macro "frame_rfl" : tactic => `(tactic| exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)

/-- What a review write keeps of the state it starts from, `s`: every field outside the tasks `Carried` reads, the
number of tasks, and each task as `MovedTask` says. -/
structure Moves (s x : State) : Prop where
  frame : Frame s x
  len : x.tasks.length = s.tasks.length
  tasks : ∀ k, MovedTask s.attests (x.tasks.getD k default) (s.tasks.getD k default)

theorem Moves.refl (s : State) : Moves s s := ⟨Frame.refl s, rfl, fun _ => MovedTask.refl _ _⟩

theorem Moves.trans {s x y : State} (h1 : Moves s x) (h2 : Moves x y) : Moves s y := by
  refine ⟨h1.frame.trans h2.frame, h2.len.trans h1.len, fun k => ?_⟩
  have h := h2.tasks k
  rw [h1.frame.2.2.1] at h
  exact h.trans (h1.tasks k)

/-- A write of no task and no field of `Frame`. -/
theorem Moves.congr {s x y : State} (h : Moves s x) (hf : Frame x y) (ht : y.tasks = x.tasks) : Moves s y :=
  h.trans ⟨hf, by rw [ht], fun _ => by rw [ht]; exact MovedTask.refl _ _⟩

/-- A write of one task, `v` at index `i`, and of no field of `Frame`. -/
theorem Moves.put {s x y : State} {i : Nat} {v : Task} (h : Moves s x) (hf : Frame x y)
    (ht : y.tasks = putTask x.tasks i v) (hv : MovedTask x.attests v (x.tasks.getD i default)) : Moves s y := by
  refine h.trans ⟨hf, by rw [ht]; simp [putTask], fun k => ?_⟩
  rw [ht]
  show MovedTask x.attests ((x.tasks.set i v).getD k default) (x.tasks.getD k default)
  by_cases hik : i = k
  · subst hik
    by_cases hlt : i < x.tasks.length
    · rw [C5Frames.getD_set_self hlt]; exact hv
    · rw [getD_ge (by simp; omega), getD_ge (by omega)]; exact MovedTask.refl _ _
  · rw [getD_set_ne hik]; exact MovedTask.refl _ _

/-- A frame of the invariant (`ProgressEntry.Fr`) keeps each task as the invariant reads it. -/
theorem Moves.of_fr {s : State} {a b : Stepping} (h : Moves s a.s) (f : ProgressEntry.Fr a b) : Moves s b.s := by
  refine h.trans ⟨⟨f.1.generation, f.1.architect, f.1.attests, f.1.owed, f.1.openRuns, f.1.waiters,
    f.1.closeHeld⟩, ?_, fun k => ?_⟩
  · have := congrArg List.length f.1.tasks
    simpa using this
  · obtain ⟨hid, hl, -, hat, hst, hw, hr, -, hps, hpb⟩ :=
      ProgressEntry.view_eq (ProgressEntry.view_getD f.1.tasks k)
    exact ⟨hid, hl, Or.inl ⟨hid, hl, hat, hst, hw, hr, fun _ => ⟨hps, hpb⟩⟩, hps, hpb⟩

/-- A write of the evidence alone. -/
theorem Moves.evidence {s : State} {a b : Stepping} (h : Moves s a.s) (he : EvidenceOnly a b) : Moves s b.s := by
  rw [he.2]
  exact h.congr (by frame_rfl) rfl

theorem Moves.arrived {s : State} {y : Stepping} (h : Moves s y.s) : Moves s (arrived y).s :=
  h.congr (by frame_rfl) rfl

theorem Moves.mem {s x : State} (h : Moves s x) {t' : Task} (ht : t' ∈ x.tasks) :
    ∃ t ∈ s.tasks, MovedTask s.attests t' t := by
  obtain ⟨k, hk, rfl⟩ := mem_getD ht
  exact ⟨_, getD_mem (h.len ▸ hk), h.tasks k⟩

theorem Moves.ids {s x : State} (h : Moves s x) : x.tasks.map (·.id) = s.tasks.map (·.id) := by
  apply List.ext_getElem (by simp [h.len])
  intro k h1 h2
  have hk' : k < x.tasks.length := by simpa using h1
  have hk : k < s.tasks.length := by simpa using h2
  have := (h.tasks k).1
  rw [getD_lt hk', getD_lt hk] at this
  simpa using this

/-- Every line of the written state is as short as the contract bounds the lines of `s` (`Rows.Contract`). -/
theorem Moves.bound {s x : State} (h : Moves s x) (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (k : Nat) :
    (x.tasks.getD k default).line.length < 2 ^ 62 := by
  rw [(h.tasks k).2.1]
  by_cases hk : k < s.tasks.length
  · exact hB _ (getD_mem hk)
  · rw [getD_ge (by omega)]
    exact (by decide : (default : Task).line.length < 2 ^ 62)

section IdleFrameCounterexamples

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- Shape and state equality alone do not transport a task's ranked branch-merge history. -/
theorem carried_idle_cx :
    Frame cxBranchState cxBranchState ∧ Idle cxOpenTask ∧ (stepAt cxOpenTask cxOpenTask.«at»).2 = true ∧
      cxOpenTask.id = cxBranchTask.id ∧ cxOpenTask.line = cxBranchTask.line ∧ cxOpenTask.«at» = cxBranchTask.«at» ∧
      Idle cxBranchTask ∧ Carried cxBranchState cxBranchTask ∧ ¬ Carried cxBranchState cxOpenTask := by
  refine ⟨Frame.refl _, ?_, ?_, rfl, rfl, rfl, ?_, ?_, ?_⟩ <;> decide +kernel

end IdleFrameCounterexamples

/-- An idle task keeps its history when its task-owned merge fields agree at a standing merge. -/
theorem carried_idle {s s' : State} {t' u : Task} (hF : Frame s s') (hi' : Idle t')
    (hs' : (stepAt t' t'.«at»).2 = true) (hid : t'.id = u.id) (hl : t'.line = u.line) (hat : t'.«at» = u.«at»)
    (hpull : StandsAtMerge u → t'.pullState = u.pullState ∧ t'.pullMergedIntoIssueBase = u.pullMergedIntoIssueBase)
    (hu : Idle u) (hC : Carried s u) : Carried s' t' := by
  obtain ⟨hg, -, -, ho, hr, -, hc⟩ := hF
  obtain ⟨-, hM, hI, -⟩ := (carried_iff s u).1 hC
  have hph : phaseAt t' = phaseAt u := by unfold phaseAt; rw [stepAt_line hl, hat]
  have hp : t'.state ≠ TaskPassed := by rw [hi'.1]; decide
  have hwa : t'.wait ≠ WaitAttestation := by rw [hi'.2]; decide
  refine (carried_iff s' t').2 ⟨⟨Or.inl hi'.1, Or.inl hi'.2, fun _ => Or.inl hs', fun h => ?_, fun h => absurd h hp,
    fun h => absurd h hwa⟩, fun _ hm => ?_, fun _ => ?_, fun _ h => by rw [hi'.2] at h; exact absurd h (by decide)⟩
  · rcases h with h | h
    · exact absurd h hp
    · exact absurd h hwa
  · have hpull' := hpull ⟨hu.1, hph.symm.trans hm⟩
    have := hM hu (hph.symm.trans hm)
    unfold MergeHeld at this ⊢
    rw [hpull'.1, hpull'.2, hc]
    exact this
  · rcases hI hu with h | h | h | ⟨h1, h2, h3⟩ | h
    · exact Or.inl (startOwed_of ho hid hat h)
    · exact Or.inr (Or.inl (openRunAt_of (fun r hr' => by rw [hr]; exact hr') hg hid hat h))
    · exact Or.inr (Or.inr (Or.inl (hph.trans h)))
    · have hpull' := hpull ⟨hu.1, h1⟩
      exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hph.trans h1, hpull'.1.trans h2, hpull'.2.trans h3⟩)))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (hat.trans h))))

section MovesCounterexample

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- The old shape-only write is no longer a `Moves` frame and would otherwise lose the ledger. -/
theorem ledger_moves_cx :
    (cxBranchState.tasks.map (·.id)).Nodup ∧ ¬ Moves cxBranchState cxOpenState ∧
      handedOff cxBranchState cxOpenState = [] ∧ Ledger [] cxBranchState ∧ ¬ Ledger [] cxOpenState := by
  refine ⟨by decide +kernel, ?_, by decide +kernel, ?_, ?_⟩
  · intro h
    have hp := (h.tasks 0).2.2.2.1
    change cxOpenTask.pullState = cxBranchTask.pullState at hp
    exact (by decide +kernel : cxOpenTask.pullState ≠ cxBranchTask.pullState) hp
  · unfold Ledger; decide +kernel
  · unfold Ledger; decide +kernel

end MovesCounterexample

/-- A review write preserves each task's ranked merge fields or hands its start off. -/
theorem ledger_moves {P E : List (String × Int64)} {s s' : State} (hN : (s.tasks.map (·.id)).Nodup)
    (hM : Moves s s') (hE : ∀ x, x ∉ E → x ∉ P ∧ x ∉ handedOff s s') (hL : Ledger P s) : Ledger E s' := by
  refine ledger_intro (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    have hkl : k < s.tasks.length := hM.len ▸ hk
    obtain ⟨-, -, hm, -, -⟩ := hM.tasks k
    rcases hm with hS | hS | ⟨hi, -⟩
    · exact (Ledger.passed hL (getD_mem hkl)).frame hS
    · exact hS.1.2.2.2.2.1
    · exact passedEnd_of_ne (by rw [hi.1]; decide)
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have hkl : k < s.tasks.length := hM.len ▸ hk
  obtain ⟨hnP, hnH⟩ := hE _ hnot
  have hF := hM.frame
  obtain ⟨hg, ha, hat, ho, hr, hw, hc⟩ := hM.frame
  obtain ⟨hid, hl, hm, hps, hpb⟩ := hM.tasks k
  rcases hm with hS | hS | ⟨hi, hst⟩
  · rw [hS.1, hS.2.2.1] at hnP
    refine carried_keeps hg ha hat ho (run_kept (fun r hr' => by rw [hr]; exact hr') hg hS) hw
      (fun _ _ hmh => ?_) (C5Frames.taskIndex_ids hM.ids _) ?_ hS
      (Ledger.carried hL (getD_mem hkl) hnP)
    · unfold MergeHeld at hmh ⊢
      rw [hps, hpb, hc]
      exact hmh
    · rw [C5Frames.taskIndex_nodup hN hkl]
      exact hS
  · exact (carried_iff s' _).2 ⟨hat ▸ hS.1, fun h => absurd h hS.2.1, fun h => absurd h hS.2.1,
      fun _ h => absurd h hS.2.2⟩
  · have hin' : ((s'.tasks.getD k default).id, (s'.tasks.getD k default).«at») ∈ idleSteps s' :=
      List.mem_map.2 ⟨_, List.mem_filter.2 ⟨getD_mem hk, by
        simp only [Bool.and_eq_true, beq_iff_eq]; exact ⟨⟨hi.1, hi.2⟩, hst⟩⟩, rfl⟩
    have hin : ((s'.tasks.getD k default).id, (s'.tasks.getD k default).«at») ∈ idleSteps s :=
      Classical.byContradiction fun hn => hnH (List.mem_filter.2 ⟨hin', by simpa using hn⟩)
    obtain ⟨u, hu, hue⟩ := List.mem_map.1 hin
    obtain ⟨hus, hup⟩ := List.mem_filter.1 hu
    simp only [Bool.and_eq_true, beq_iff_eq] at hup
    obtain ⟨⟨hur, huw⟩, -⟩ := hup
    simp only [Prod.mk.injEq] at hue
    have heq : u = s.tasks.getD k default :=
      C5Frames.eq_of_ids_nodup hN hus (getD_mem hkl) (hue.1.trans hid)
    subst heq
    rw [← hue.1, ← hue.2] at hnP
    exact carried_idle hF hi hst hue.1.symm hl hue.2.symm (fun _ => ⟨hps, hpb⟩)
      ⟨hur, huw⟩ (Ledger.carried hL hus hnP)

/-! ### Computations that may err (`Option`) -/

/-- Every result of an `Option` computation meets `I`. -/
def Opt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem opt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (pure a) := by
  intro x hx
  cases hx
  exact h

theorem opt_failure {α : Type} {I : α → Prop} : Opt I (failure : Option α) := by
  intro x hx
  cases hx

theorem opt_some {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (some a) := by
  intro x hx
  cases hx
  exact h

theorem opt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : Opt J m) (hk : ∀ a, J a → Opt I (k a)) : Opt I (m >>= k) := by
  intro x hx
  cases hm' : m with
  | none => rw [hm'] at hx; cases hx
  | some a => rw [hm'] at hx; exact hk a (hm a hm') x hx

theorem opt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : Opt I ((failure : Option α) >>= k) :=
  opt_bind (J := fun _ => False) opt_failure fun _ hf => hf.elim

theorem opt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : Opt I a)
    (hb : Opt I b) : Opt I (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem opt_mono {α : Type} {I J : α → Prop} {o : Option α} (h : Opt I o) (hIJ : ∀ x, I x → J x) : Opt J o :=
  fun x hx => hIJ x (h x hx)

/-- A loop in `Option` keeps an invariant each pass keeps, whether the pass goes on or stops. -/
theorem opt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → Opt (fun r => I r.value) (f a b)) : Opt I (forIn l init f) := by
  induction l generalizing init with
  | nil => exact opt_pure h0
  | cons a l ih =>
    rw [List.forIn_cons]
    refine opt_bind (hf a List.mem_cons_self init h0) fun r hr => ?_
    cases r with
    | done b => exact opt_pure hr
    | yield b => exact ih b hr fun a' ha' => hf a' (List.mem_cons_of_mem _ ha')

/-- A branch, each side under its condition. -/
theorem opt_dite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : c → Opt I a)
    (hb : ¬ c → Opt I b) : Opt I (if c then a else b) := by
  split
  · rename_i hc; exact ha hc
  · rename_i hc; exact hb hc

/-- A loop in `Option` whose state counts its passes: the pass over the element at index `j` starts at count `n + j`
and goes on at `n + j + 1`. -/
theorem opt_forIn_count {α β : Type} [Inhabited α] (l : List α) (b : β) (n : Nat)
    (f : α → β × Nat → Option (ForInStep (β × Nat))) (I : β → Prop) (h0 : I b)
    (hf : ∀ j, j < l.length → ∀ b', I b' →
      Opt (fun r => ∃ b'', r = ForInStep.yield (b'', n + j + 1) ∧ I b'') (f (l.getD j default) (b', n + j))) :
    Opt (fun r : β × Nat => I r.1) (forIn l (b, n) f) := by
  induction l generalizing b n with
  | nil => exact opt_pure h0
  | cons a l ih =>
    rw [List.forIn_cons]
    refine opt_bind (hf 0 (by simp) b h0) fun r hr => ?_
    obtain ⟨b'', rfl, hb''⟩ := hr
    refine ih b'' (n + 0 + 1) hb'' fun j hj b' hb' => ?_
    have e1 : n + 0 + 1 + j = n + (j + 1) := by omega
    rw [e1]
    exact hf (j + 1) (by simp; omega) b' hb'

/-! ### The engine's finish of passed tasks -/

/-- What the engine's finish of passed tasks makes of a task: the task itself, or, where it was passed, done and waiting
for nothing (`engineFinishPass`). -/
def FinishTask (t' t : Task) : Prop :=
  t' = t ∨ t.state = TaskPassed ∧ t'.state = TaskDone ∧ t'.wait = "" ∧ t'.id = t.id ∧ t'.line = t.line ∧
    t'.pullState = t.pullState ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase

structure Finish (s x : State) : Prop where
  frame : Frame s x
  len : x.tasks.length = s.tasks.length
  tasks : ∀ k, FinishTask (x.tasks.getD k default) (s.tasks.getD k default)

theorem Finish.refl (s : State) : Finish s s := ⟨Frame.refl s, rfl, fun _ => Or.inl rfl⟩

theorem FinishTask.trans {z y x : Task} (h1 : FinishTask z y) (h2 : FinishTask y x) : FinishTask z x := by
  rcases h1 with rfl | ⟨hp, hd, hw, hid, hl, hps, hpb⟩
  · exact h2
  · rcases h2 with rfl | ⟨-, hd', -, hid', hl', -, -⟩
    · exact Or.inr ⟨hp, hd, hw, hid, hl, hps, hpb⟩
    · exact absurd (hp.symm.trans hd') (by decide)

theorem Finish.trans {s x y : State} (h1 : Finish s x) (h2 : Finish x y) : Finish s y :=
  ⟨h1.frame.trans h2.frame, h2.len.trans h1.len, fun k => (h2.tasks k).trans (h1.tasks k)⟩

theorem Finish.congr {s x y : State} (h : Finish s x) (hf : Frame x y) (ht : y.tasks = x.tasks) : Finish s y :=
  h.trans ⟨hf, by rw [ht], fun _ => by rw [ht]; exact Or.inl rfl⟩

/-- The task at index `i`, passed in `s`, made done and waiting for nothing. -/
theorem Finish.done {s x : State} {i : Nat} (h : Finish s x) (hp : (s.tasks.getD i default).state = TaskPassed) :
    Finish s { x with tasks := putTask x.tasks i { x.tasks.getD i default with state := TaskDone, wait := "" } } := by
  have hlen := h.len
  refine ⟨h.frame, by simp [putTask, h.len], fun k => ?_⟩
  show FinishTask ((x.tasks.set i _).getD k default) (s.tasks.getD k default)
  by_cases hik : i = k
  · subst hik
    by_cases hlt : i < x.tasks.length
    · rw [C5Frames.getD_set_self hlt]
      have hT := h.tasks i
      refine Or.inr ⟨hp, rfl, rfl, ?_, ?_, ?_, ?_⟩
      · show (x.tasks.getD i default).id = (s.tasks.getD i default).id
        rcases hT with hT | hT
        · rw [hT]
        · exact hT.2.2.2.1
      · show (x.tasks.getD i default).line = (s.tasks.getD i default).line
        rcases hT with hT | hT
        · rw [hT]
        · exact hT.2.2.2.2.1
      · show (x.tasks.getD i default).pullState = (s.tasks.getD i default).pullState
        rcases hT with hT | hT
        · rw [hT]
        · exact hT.2.2.2.2.2.1
      · show (x.tasks.getD i default).pullMergedIntoIssueBase = (s.tasks.getD i default).pullMergedIntoIssueBase
        rcases hT with hT | hT
        · rw [hT]
        · exact hT.2.2.2.2.2.2
    · rw [getD_ge (by simp; omega), getD_ge (by omega)]
      exact Or.inl rfl
  · rw [getD_set_ne hik]
    exact h.tasks k

theorem Finish.moves {s x : State} (h : Finish s x) : Moves s x := by
  refine ⟨h.frame, h.len, fun k => ?_⟩
  rcases h.tasks k with hk | ⟨-, hd, hw, hid, hl, hps, hpb⟩
  · rw [hk]; exact MovedTask.refl _ _
  · exact ⟨hid, hl, Or.inr (Or.inl (settled_finished (Or.inl hd) hw)), hps, hpb⟩

/-- A tell of an input's head, under the engine's `keepCore`, writes the told marks alone. -/
theorem keepTell_eq (x : Stepping) (input source verdict head : String) :
    ∃ told, (keepCore x (tellInputHead x input source verdict head)).s = { x.s with told } := by
  obtain ⟨⟨told, L, he⟩, -⟩ := tellInputHead_state x input source verdict head
  refine ⟨told, ?_⟩
  unfold keepCore
  rw [he]

/-- A tell of an input's head writes the told marks alone, so every task stands as it stood. -/
theorem keepTell_tasks (x : Stepping) (input source verdict head : String) :
    (keepCore x (tellInputHead x input source verdict head)).s.tasks = x.s.tasks := by
  obtain ⟨told, he⟩ := keepTell_eq x input source verdict head
  rw [he]

theorem Finish.keepTell {s : State} {x : Stepping} {input source verdict head : String} (h : Finish s x.s) :
    Finish s (keepCore x (tellInputHead x input source verdict head)).s := by
  obtain ⟨told, he⟩ := keepTell_eq x input source verdict head
  rw [he]
  exact h.congr (by frame_rfl) rfl

theorem Moves.keepTell {s : State} {x : Stepping} {input source verdict head : String} (h : Moves s x.s) :
    Moves s (keepCore x (tellInputHead x input source verdict head)).s := by
  obtain ⟨told, he⟩ := keepTell_eq x input source verdict head
  rw [he]
  exact h.congr (by frame_rfl) rfl

/-- A loop in `Id` keeps an invariant each pass keeps, whether the pass goes on or stops. -/
theorem id_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → I (f a b).value) : I (forIn l init f : Id β) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih y h1 fun a' ha' => hf a' (List.mem_cons_of_mem _ ha')
    | done y => exact h1

/-- A loop in `Id` whose state counts its passes: the pass over the element at index `j` starts at count `n + j` and
goes on at `n + j + 1`. -/
theorem id_forIn_count {α β : Type} [Inhabited α] (l : List α) (b : β) (n : Nat)
    (f : α → β × Nat → Id (ForInStep (β × Nat))) (I : β → Prop) (h0 : I b)
    (hf : ∀ j, j < l.length → ∀ b', I b' →
      ∃ b'', (f (l.getD j default) (b', n + j) : Id (ForInStep (β × Nat))) =
        ForInStep.yield (b'', n + j + 1) ∧ I b'') :
    I (forIn l (b, n) f : Id (β × Nat)).1 := by
  induction l generalizing b n with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    obtain ⟨b'', hstep, hb''⟩ := hf 0 (by simp) b h0
    simp only [List.getD_cons_zero, Nat.add_zero] at hstep
    generalize f a (b, n) = m at hstep ⊢
    rw [hstep]
    refine ih b'' (n + 1) hb'' fun j hj b' hb' => ?_
    have e1 : n + 1 + j = n + (j + 1) := by omega
    rw [e1]
    have hj' := hf (j + 1) (by simp; omega) b' hb'
    simpa using hj'

theorem finish_finishPass {x : Stepping} : Finish x.s (engineFinishPass x).s := by
  unfold engineFinishPass
  dsimp only
  refine id_forIn_count x.s.tasks _ 0 _ (fun b : Stepping => Finish x.s b.s) ?_ fun j hj b hb => ?_
  · refine id_forIn _ _ _ (fun b : Stepping => Finish x.s b.s) (Finish.refl _) fun t _ b hb => ?_
    split
    · exact hb
    · exact id_forIn _ _ _ (fun c : Stepping => Finish x.s c.s) hb fun a _ c hc => by
        split
        · exact hc.keepTell
        · exact hc
  · simp only [Nat.zero_add]
    split
    · exact ⟨b, rfl, hb⟩
    rename_i hnp
    have hp : (x.s.tasks.getD j default).state = TaskPassed := by simpa using hnp
    split
    · exact ⟨b, rfl, hb⟩
    · exact ⟨_, rfl, hb.done hp⟩

theorem finish_finishRounds : ∀ (n : Nat) (x : Stepping), Finish x.s (engineFinishRounds n x).s
  | 0, _ => Finish.refl _
  | n + 1, x => by
    unfold engineFinishRounds
    dsimp only
    split
    · exact finish_finishPass
    · exact finish_finishPass.trans (finish_finishRounds n _)

theorem finish_finishAttested {x : Stepping} : Finish x.s (engineFinishAttested x).s :=
  finish_finishRounds _ _

theorem finish_mergeAttested {x : Stepping} {ti : Nat} : Finish x.s (engineMergeAttested x ti).2.s := by
  unfold engineMergeAttested
  dsimp only
  split
  · exact Finish.refl _
  have hf : Finish x.s (engineFinishAttested x).s := finish_finishAttested
  generalize hy : engineFinishAttested x = y at hf ⊢
  refine bind_forIn_opt (c := (false, y)) (init := (none, ()))
    (Q := fun d : Bool × Stepping => Finish x.s d.2.s) _ _ _ (Or.inl rfl) ?_ ?_
  · intro u b hb
    repeat' split
    all_goals simp only [ForInStep.run]
    all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
  · rintro p (hp | hp) <;> simp only [hp]
    · repeat' split
      all_goals exact hf
    · exact hf

/-! ### The engine's moves -/

theorem lt_of_running {l : List Task} {i : Nat} (h : (l.getD i default).state = TaskRunning) : i < l.length := by
  refine Classical.byContradiction fun hn => ?_
  rw [getD_ge (by omega)] at h
  exact absurd h (by decide)

/-- A task at a step has a line of one step at least. -/
theorem line_pos {t : Task} (hs : (stepAt t t.«at»).2 = true) : 0 < t.line.length := by
  unfold stepAt at hs
  split at hs
  · exact absurd hs (by decide)
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or] at hc
    rcases Nat.eq_zero_or_pos t.line.length with h | h
    · rw [h] at hc
      have h1 := hc.1
      have h2 := hc.2
      rw [Int64.lt_iff_toInt_lt, Int64.toInt_one] at h1
      have h0 : (Int64.ofNat 0).toInt = 0 := by decide
      rw [gt_iff_lt, Int64.lt_iff_toInt_lt, h0] at h2
      omega
    · exact h

/-- The engine's entry of the task at `ti` into its step: a row, the linked decisions, and the take of a merge into
verifying, the task waiting for nothing. -/
theorem moves_engineEnter {s : State} {y : Stepping} {ti : Nat} (h : Moves s y.s)
    (hw : (y.s.tasks.getD ti default).wait = "") : Moves s (engineEnter y ti).s := by
  unfold engineEnter
  dsimp only [Id.run, pure]
  repeat' split
  all_goals first
    | exact h
    | exact h.congr (by frame_rfl) rfl
    | exact h.put (by frame_rfl) rfl ⟨rfl, rfl, Or.inr (Or.inl (settled_finished (Or.inr rfl) hw)), rfl, rfl⟩

/-- The engine's entry writes the task at `ti` alone, so every other task stands as it stood. -/
theorem engineEnter_task_ne {y : Stepping} {ti k : Nat} (h : k ≠ ti) :
    (engineEnter y ti).s.tasks.getD k default = y.s.tasks.getD k default := by
  unfold engineEnter
  dsimp only [Id.run, pure]
  repeat' split
  all_goals first | rfl | exact getD_set_ne (Ne.symm h)

/-- A task returned to its last implementation step is written at its own index alone. -/
theorem return_task_ne {b : Stepping} {ii k : Nat} (h : k ≠ ii) :
    (engineEnter (arrived { b with s.tasks := (putTask b.s.tasks ii
      { b.s.tasks.getD ii default with
        «at» := lastImplementation (b.s.tasks.getD ii default)
        state := TaskRunning
        wait := ""
        pass := (b.s.tasks.getD ii default).pass + 1 }) }) ii).s.tasks.getD k default =
      b.s.tasks.getD k default := by
  rw [engineEnter_task_ne h]
  exact getD_set_ne (Ne.symm h)

/-- The engine's wait writes the task's wait alone, so the plan attests as it did and the task keeps its state, its
line and its place (`engineWait`). -/
theorem engineWait_task (y : Stepping) (ti : Nat) :
    (engineWait y ti).s.attests = y.s.attests ∧
      ((engineWait y ti).s.tasks.getD ti default).state = (y.s.tasks.getD ti default).state ∧
      ((engineWait y ti).s.tasks.getD ti default).line = (y.s.tasks.getD ti default).line ∧
      ((engineWait y ti).s.tasks.getD ti default).«at» = (y.s.tasks.getD ti default).«at» := by
  unfold engineWait
  dsimp only
  split
  · exact ⟨rfl, rfl, rfl, rfl⟩
  · by_cases hlt : ti < y.s.tasks.length
    · have hset : (putTask y.s.tasks ti { y.s.tasks.getD ti default with wait := WaitAttestation }).getD ti default
          = { y.s.tasks.getD ti default with wait := WaitAttestation } := C5Frames.getD_set_self hlt
      refine ⟨rfl, ?_, ?_, ?_⟩ <;> rw [hset]
    · have hl : (putTask y.s.tasks ti { y.s.tasks.getD ti default with wait := WaitAttestation }).length
          = y.s.tasks.length := by simp [putTask]
      refine ⟨rfl, ?_, ?_, ?_⟩ <;> rw [getD_ge (by rw [hl]; omega), getD_ge (by omega)]

/-- The engine's wait of the task at `ti` for its attestation, the task running at a step on a plan that attests. -/
theorem moves_engineWait {s : State} {y : Stepping} {ti : Nat} (h : Moves s y.s)
    (hr : (y.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true)
    (ha : y.s.attests = true)
    (hm : implements (y.s.tasks.getD ti default) = true → merges (y.s.tasks.getD ti default) = true) :
    Moves s (engineWait y ti).s := by
  unfold engineWait
  dsimp only
  split
  · exact h
  · exact h.put (by frame_rfl) rfl ⟨rfl, rfl, Or.inr (Or.inl (settled_waiting hr rfl hs ha hm)), rfl, rfl⟩

/-- What the tail of `engineMoveOn` reads of the stepping `z` it runs on, `x` the stepping the move started from: the
write so far, and the task at `ti` running at a step of `x`'s task's line, on a plan that attests as `x`'s does. -/
def Tail (s : State) (x : Stepping) (ti : Nat) (z : Stepping) : Prop :=
  Moves s z.s ∧ (z.s.tasks.getD ti default).state = TaskRunning ∧
    (stepAt (z.s.tasks.getD ti default) (z.s.tasks.getD ti default).«at»).2 = true ∧
    (z.s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line ∧ z.s.attests = x.s.attests

/-- The pass's heads written on the task at `ti`, which they leave as `Same` reads it. -/
theorem tail_head {s : State} {x : Stepping} {ti : Nat} (hT : Tail s x ti x) (a b : String) :
    Tail s x ti { x with s.tasks := (putTask x.s.tasks ti
      { x.s.tasks.getD ti default with passedHead := a, joinedHead := b }) } := by
  obtain ⟨h, hr, hs, -, -⟩ := hT
  have hlt := lt_of_running hr
  have hget : (putTask x.s.tasks ti { x.s.tasks.getD ti default with passedHead := a, joinedHead := b }).getD ti
      default = { x.s.tasks.getD ti default with passedHead := a, joinedHead := b } :=
    C5Frames.getD_set_self hlt
  refine ⟨h.put (by frame_rfl) rfl ⟨rfl, rfl, Or.inl ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl⟩⟩, rfl, rfl⟩, ?_, ?_, ?_, rfl⟩ <;>
    rw [hget]
  · exact hr
  · exact hs

/-- The engine's gate (`engineMergeAttested`) finishes passed tasks alone: the task at `ti`, running, stays. -/
theorem tail_gate {s : State} {x y : Stepping} {ti : Nat} (hT : Tail s x ti y) :
    Tail s x ti (engineMergeAttested y ti).2 := by
  have hp : Finish y.s (engineMergeAttested y ti).2.s := finish_mergeAttested
  generalize (engineMergeAttested y ti).2 = p at hp
  obtain ⟨h, hr, hs, hl, ha⟩ := hT
  have hk : p.s.tasks.getD ti default = y.s.tasks.getD ti default := by
    rcases hp.tasks ti with hk | ⟨hpass, -⟩
    · exact hk
    · exact absurd (hr.symm.trans hpass) (by decide)
  refine ⟨h.trans hp.moves, ?_, ?_, ?_, hp.frame.2.2.1.trans ha⟩ <;> rw [hk]
  · exact hr
  · exact hs
  · exact hl

/-- The gate in the `Option` walk of `engineMoveOn`, which reads its pure result (`some`). -/
theorem optTail_gate {s : State} {x y : Stepping} {ti : Nat} (hT : Tail s x ti y) :
    Opt (fun p : Bool × Stepping => Tail s x ti p.2) (some (engineMergeAttested y ti)) :=
  opt_some (tail_gate hT)

/-- The gate shut: the task waits for its attestation. Its guard (`engineMoveOn`) holds that the plan attests and the
task (its line `x`'s task's) merges. -/
theorem tail_wait {s : State} {x z : Stepping} {ti : Nat} {c : Task} {b1 b2 : Bool} (hT : Tail s x ti z)
    (hg : (x.s.attests && merges c && b1 && b2) = true) (hc : c.line = (x.s.tasks.getD ti default).line) :
    Moves s (engineWait z ti).s := by
  obtain ⟨h, hr, hs, hl, ha⟩ := hT
  simp only [Bool.and_eq_true] at hg
  refine moves_engineWait h hr hs (ha.trans hg.1.1.1) fun _ => ?_
  rw [merges_line hl, ← merges_line hc]
  exact hg.1.1.2

/-- The task at `ti` passes its line's end: passed on a plan that attests, else done. -/
theorem tail_done {s : State} {x z : Stepping} {ti : Nat} (hT : Tail s x ti z)
    (hc : (z.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (z.s.tasks.getD ti default).line.length) :
    Moves s (arrived { z with s.tasks := putTask z.s.tasks ti { z.s.tasks.getD ti default with
      state := doneState z.s (z.s.tasks.getD ti default), wait := "" } }).s := by
  obtain ⟨h, -, hs, -, -⟩ := hT
  refine Moves.arrived (h.put (by frame_rfl) rfl ⟨rfl, rfl, Or.inr (Or.inl ?_), rfl, rfl⟩)
  rcases ProgressEntry.doneState_cases z.s (z.s.tasks.getD ti default) with ⟨hp, ha⟩ | hd
  · exact settled_passed hp rfl ha hc (line_pos hs)
  · exact settled_finished (Or.inl hd) rfl

/-- The task at `ti` arrives at its next place, a step of its line, idle; the engine enters it. -/
theorem tail_next {s : State} {x z : Stepping} {ti : Nat} (hT : Tail s x ti z)
    (hB : (x.s.tasks.getD ti default).line.length < 2 ^ 62)
    (hc : ¬ (z.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (z.s.tasks.getD ti default).line.length) :
    Moves s (engineEnter (arrived { z with s.tasks := putTask z.s.tasks ti { z.s.tasks.getD ti default with
      «at» := (z.s.tasks.getD ti default).«at» + 1, wait := "" } }) ti).s := by
  obtain ⟨h, hr, hs, hl, -⟩ := hT
  have hlt := lt_of_running hr
  have hstep := ProgressEntry.stepAt_next hs (hl ▸ hB) hc
  refine moves_engineEnter (Moves.arrived (h.put (by frame_rfl) rfl ⟨rfl, rfl, Or.inr (Or.inr ⟨⟨hr, rfl⟩, hstep⟩), rfl, rfl⟩))
    ?_
  show ((z.s.tasks.set ti _).getD ti default).wait = ""
  rw [C5Frames.getD_set_self hlt]

/-- `engineMoveOn`'s tail on the stepping `st` (`ReviewHandler.lean`, written as there): the task at `ti` passes its
line's end, or arrives at its next place and is entered. Reducible, so the walk of `engineMoveOn` meets it whole. -/
@[reducible] def moveTail (st : Stepping) (ti : Nat) : Option Stepping := do
  let mut st := st
  let t := st.s.tasks.getD ti default
  if t.«at» + 1 > Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti { t with state := doneState st.s t, wait := "" } }
    return arrived st
  st := { st with s.tasks := putTask st.s.tasks ti { t with «at» := t.«at» + 1, wait := "" } }
  return engineEnter (arrived st) ti

theorem moves_moveTail {s : State} {x z : Stepping} {ti : Nat} (hT : Tail s x ti z)
    (hB : (x.s.tasks.getD ti default).line.length < 2 ^ 62) :
    Opt (fun y => Moves s y.s) (moveTail z ti) := by
  unfold moveTail
  dsimp only
  refine opt_dite (fun hc => ?_) (fun hc => ?_)
  · exact opt_pure (tail_done hT hc)
  · exact opt_pure (tail_next hT hB hc)

/-- **`transition(TriggerReviewApproved)` moves as `Moves` says**, its task running at a step: the pass's heads, the
gate (`tail_gate`), shut leaving the task waiting for its attestation (`tail_wait`), and the arrival past the line's end
or at the next step, idle (`moves_moveTail`). -/
theorem moves_engineMoveOn {s : State} {x : Stepping} {ti : Nat} {row : Row} (h : Moves s x.s)
    (hr : (x.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hB : (x.s.tasks.getD ti default).line.length < 2 ^ 62) :
    Opt (fun y => Moves s y.s) (engineMoveOn x ti row) := by
  have T0 : Tail s x ti x := ⟨h, hr, hs, rfl, rfl⟩
  have T1 : ∀ a b, Tail s x ti { x with s.tasks := (putTask x.s.tasks ti
      { x.s.tasks.getD ti default with passedHead := a, joinedHead := b }) } := tail_head T0
  unfold engineMoveOn
  dsimp only
  repeat' (first
    | with_reducible exact moves_moveTail T0 hB
    | with_reducible exact moves_moveTail (T1 _ _) hB
    | with_reducible exact moves_moveTail hp hB
    | with_reducible refine opt_dite (fun _ => ?_) (fun _ => ?_)
    | with_reducible refine opt_bind (optTail_gate T0) fun p hp => ?_
    | with_reducible refine opt_bind (optTail_gate (T1 _ _)) fun p hp => ?_)
  all_goals
    with_reducible refine opt_pure (tail_wait (x := x) (c := ?c) (b1 := ?b1) (b2 := ?b2) hp ?hg ?hc)
    case hg => assumption
    case hc => rfl

/-- A loaded task whose round is open runs at a step: the round is open where the engine's standing
(`engineStanding`, `record.PhaseAt`) is reviewing or the reviewer's step runs there, and that standing is done for a
passed or done task and verifying for a verifying one, and a running step is a step of a task running or held. -/
theorem running_of_open {t : Task} (ho : reviewRoundOpen t = true) (hl : LoadedState t) :
    t.state = TaskRunning ∧ (stepAt t t.«at»).2 = true := by
  unfold reviewRoundOpen at ho
  rcases Bool.or_eq_true_iff.mp ho with hs | hr
  · have hs : engineStanding t = Reviewing := by simpa using hs
    unfold engineStanding enginePhaseAt at hs
    rcases hst : stepAt t t.«at» with ⟨step, ok⟩
    rw [hst] at hs
    rcases hl with h | h | h | h <;> rw [h] at hs
    · refine ⟨h, ?_⟩
      cases ok
      · simp (config := { decide := true }) at hs
      · rfl
    all_goals simp (config := { decide := true }) at hs
  · unfold engineReviewerRunsAt at hr
    rcases hst : stepAt t t.«at» with ⟨step, ok⟩
    rw [hst] at hr
    simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at hr
    obtain ⟨⟨⟨⟨hok, -⟩, -⟩, hs⟩, -⟩ := hr
    rcases hs with hs | hs
    · exact ⟨hs, hok⟩
    · rcases hl with h | h | h | h <;> rw [h] at hs <;> exact absurd hs (by decide)

/-- A round that rejects or approves is open: a round not open is the default one (`engineReviewRound`). -/
theorem open_of_outcome {s : State} {t : Task} {row : Row} {at' : Core.Time}
    (h : (engineReviewRound s t row at').outcome = .roundRejected ∨
      (engineReviewRound s t row at').outcome = .roundApproved) : reviewRoundOpen t = true := by
  cases hn : reviewRoundOpen t
  · have hd : engineReviewRound s t row at' = default := by
      unfold engineReviewRound
      simp [hn]
    rw [hd] at h
    rcases h with h | h <;> exact absurd h (by decide)
  · rfl

/-- The engine's refusal of a rejection whose failure is main's writes a told mark and the reviewer's message
(`engineRejectionReturnsWork`): no field `Carried` reads, and no task. -/
theorem returnsWork_frame (st : Stepping) (t : Task) (row : Row) (failed : List String) (other : Nat) :
    Frame st.s (engineRejectionReturnsWork st t row failed other).2.s ∧
      (engineRejectionReturnsWork st t row failed other).2.s.tasks = st.s.tasks := by
  unfold engineRejectionReturnsWork engineTell
  dsimp only [Id.run]
  repeat' split
  all_goals exact ⟨by frame_rfl, rfl⟩

/-- The engine's rejection writes evidence, told marks and the engine's tells (`engineRejectedAttestation`): no field
`Carried` reads, and no task. -/
theorem rejected_frame (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    Frame st.s (engineRejectedAttestation st t row other).2.s ∧
      (engineRejectedAttestation st t row other).2.s.tasks = st.s.tasks := by
  unfold engineRejectedAttestation
  dsimp only [Id.run]
  repeat' (first
    | exact returnsWork_frame _ _ _ _ _
    | (refine bind_forIn_opt (c := (false, st)) (init := (none, ()))
        (Q := fun d : Bool × Stepping => Frame st.s d.2.s ∧ d.2.s.tasks = st.s.tasks) _ _ _ (Or.inl rfl) ?_ ?_
       · intro id b hb
         repeat' split
         all_goals simp only [ForInStep.run]
         all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
       · rintro p (hp | hp) <;> simp only [hp]
         · exact returnsWork_frame _ _ _ _ _
         · exact ⟨by frame_rfl, rfl⟩)
    | split)
  all_goals first
    | exact ⟨by frame_rfl, rfl⟩
    | (refine ((returnsWork_frame st t row _ other).imp (fun hf => ?_) (fun ht => ?_)) <;> assumption)

theorem moves_engineRejected {s : State} {y : Stepping} {t : Task} {row : Row} {other : Nat} (h : Moves s y.s) :
    Moves s (engineRejectedAttestation y t row other).2.s :=
  h.congr (rejected_frame y t row other).1 (rejected_frame y t row other).2

/-- A review consumed writes `movedAt` alone (`seeReview`). -/
theorem fr_seeReview (st : Stepping) (v : ReviewFact) : ProgressEntry.Fr st (seeReview st v) := by
  unfold seeReview
  split
  · exact ProgressEntry.fr_movedAt _ _
  · exact ProgressEntry.Fr.refl _

/-- The tell of a round stuck on the merge state writes a decision's told marks and the engine's tells alone
(`engineTellStuckMergeState`). -/
theorem moves_engineTellStuckMergeState {s : State} {y : Stepping} {t : Task} {row : Row} {r : Round}
    {said : String} (h : Moves s y.s) : Moves s (engineTellStuckMergeState y t row r said).s := by
  unfold engineTellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first | exact h | exact h.congr (by frame_rfl) rfl

/-- A round stuck otherwise clears a deferral on the row and tells the architect alone (`engineStuckRound`). -/
theorem moves_engineStuckRound {s : State} {y : Stepping} {t : Task} {row : Row} {before r : Round}
    {answered : Bool} {said : String} (h : Moves s y.s) :
    Moves s (engineStuckRound y t row before r answered said).s := by
  unfold engineStuckRound
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first | exact h | exact h.congr (by frame_rfl) rfl

/-- A failed input returned to its last implementation step, idle (`engineReturnAttested`); the engine enters it. -/
theorem moves_return {s : State} {b : Stepping} {ii : Nat} (h : Moves s b.s)
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (h0 : ¬ (lastImplementation (b.s.tasks.getD ii default) == 0) = true) :
    Moves s (engineEnter (arrived { b with s.tasks := (putTask b.s.tasks ii
      { b.s.tasks.getD ii default with
        «at» := lastImplementation (b.s.tasks.getD ii default)
        state := TaskRunning
        wait := ""
        pass := (b.s.tasks.getD ii default).pass + 1 }) }) ii).s := by
  have h0' : lastImplementation (b.s.tasks.getD ii default) ≠ 0 := by simpa using h0
  have hstep := ((Rows.lastImplementation_spec _ (h.bound hB ii)).1 h0').1
  refine moves_engineEnter (Moves.arrived (h.put (by frame_rfl) rfl
    ⟨rfl, rfl, Or.inr (Or.inr ⟨⟨rfl, rfl⟩, hstep⟩), rfl, rfl⟩)) ?_
  show ((b.s.tasks.set ii _).getD ii default).wait = ""
  by_cases hlt : ii < b.s.tasks.length
  · rw [C5Frames.getD_set_self hlt]
  · rw [getD_ge (by simp; omega)]
    rfl

/-- The rejoin of an attester whose own work is on main (`engineRejoinAttester`, LEGION 2026-12-19 01:28Z): where its
first attesting place is a step of its line, the task runs there again, waiting for its join, which carries what it
must in any state (`settled_join`); else it waits for its attestation. The join asked is an effect, and the mark of the
move writes `movedAt`. -/
theorem moves_engineRejoinAttester {s : State} {y : Stepping} {ti : Nat} (h : Moves s y.s)
    (hwait : Moves s (engineWait y ti).s) : Moves s (engineRejoinAttester y ti).s := by
  unfold engineRejoinAttester
  dsimp only [Id.run]
  split
  · exact hwait
  · rename_i hg
    simp only [Bool.or_eq_true, Bool.not_eq_true', not_or] at hg
    obtain ⟨-, hok⟩ := hg
    refine Moves.arrived (?_ : Moves s (engineTell _ _).s)
    show Moves s _
    refine h.put (by frame_rfl) rfl ⟨rfl, rfl, Or.inr (Or.inl (settled_join rfl rfl ?_)), rfl, rfl⟩
    have hline : (SettleAttest.Rejoined (y.s.tasks.getD ti default)).line =
      (y.s.tasks.getD ti default).line := rfl
    show (stepAt (SettleAttest.Rejoined (y.s.tasks.getD ti default))
      (firstAttesting (y.s.tasks.getD ti default))).2 = true
    rw [stepAt_line hline]
    simpa using hok

/-- The engine's `returnAttested`, on the attester at `ti`, running at a step of a plan that attests, implementing
nothing: it waits for its attestation (or, where its own work is on main, is rejoined after the returns), tells the
failed inputs' heads, and returns each failed input that passed to its last implementation step, idle
(`moves_return`). The rejoin after the returns reads the attester again: it stands where the wait left it, since each
return writes the task of a failed input, which the walk took passed, at an index the attester's, running, is not
(`return_task_ne`). -/
theorem moves_engineReturnAttested {s : State} {y : Stepping} {ti : Nat} {row : Row} (h : Moves s y.s)
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (hr : (y.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true)
    (ha : y.s.attests = true) (hi : implements (y.s.tasks.getD ti default) = false) :
    Opt (fun z => Moves s z.s) (engineReturnAttested y ti row) := by
  have hm : implements (y.s.tasks.getD ti default) = true → merges (y.s.tasks.getD ti default) = true :=
    fun h' => absurd (hi.symm.trans h') (by decide)
  have hwait : Moves s (engineWait y ti).s := moves_engineWait h hr hs ha hm
  unfold engineReturnAttested
  dsimp only
  split
  · exact opt_failure_bind
  generalize hT : (if (onMain (y.s.tasks.getD ti default) && !implements (y.s.tasks.getD ti default)) = true then y
    else engineWait y ti) = x
  have hx : Moves s x.s ∧ (x.s.tasks.getD ti default).state = TaskRunning ∧
      (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true ∧
      x.s.attests = y.s.attests ∧
      implements (x.s.tasks.getD ti default) = implements (y.s.tasks.getD ti default) := by
    rw [← hT]
    split
    · exact ⟨h, hr, hs, rfl, rfl⟩
    · obtain ⟨hA, hS, hL, hAt⟩ := engineWait_task y ti
      exact ⟨hwait, hS.trans hr, by rw [hAt, stepAt_line hL]; exact hs, hA, implements_line hL⟩
  obtain ⟨hxm, hxr, hxs, hxa, hxi⟩ := hx
  refine opt_bind (J := fun z : Stepping =>
      Moves s z.s ∧ z.s.tasks.getD ti default = x.s.tasks.getD ti default)
    (opt_forIn (I := fun z : Stepping => Moves s z.s ∧ z.s.tasks.getD ti default = x.s.tasks.getD ti default)
      _ _ _ ⟨hxm, rfl⟩ fun id _ b hb => opt_pure ⟨hb.1.keepTell, by
        show (keepCore b (tellInputHead b _ _ _ _)).s.tasks.getD ti default = _
        rw [keepTell_tasks]
        exact hb.2⟩)
    fun z hz => ?_
  refine opt_bind (J := fun w : Stepping =>
      Moves s w.s ∧ w.s.tasks.getD ti default = x.s.tasks.getD ti default)
    (opt_forIn (I := fun w : Stepping => Moves s w.s ∧ w.s.tasks.getD ti default = x.s.tasks.getD ti default)
      _ _ _ hz fun id _ b hb => ?_) fun w hw => ?_
  · dsimp only [ForInStep.value]
    split
    · exact opt_pure hb
    rename_i hnp
    split
    · exact opt_failure_bind
    · rename_i h0
      refine opt_pure ⟨moves_return hb.1 hB h0, ?_⟩
      have hne : ti ≠ (taskIndex b.s.tasks id).1 := by
        intro he
        rw [← he, hb.2, hxr] at hnp
        exact absurd hnp (by decide)
      rw [return_task_ne hne]
      exact hb.2
  · have hwr : (w.s.tasks.getD ti default).state = TaskRunning := by rw [hw.2]; exact hxr
    have hws : (stepAt (w.s.tasks.getD ti default) (w.s.tasks.getD ti default).«at»).2 = true := by
      rw [hw.2]; exact hxs
    have hwa : w.s.attests = true := by rw [hw.1.frame.2.2.1, ← h.frame.2.2.1]; exact ha
    have hwi : implements (w.s.tasks.getD ti default) = false := by rw [hw.2, hxi]; exact hi
    split
    · refine opt_pure (moves_engineRejoinAttester hw.1 (moves_engineWait hw.1 hwr hws hwa ?_))
      intro h'
      exact absurd (hwi.symm.trans h') (by decide)
    · exact opt_pure hw.1

/-- The place a return of a task's own step sends it to is a step of its line. -/
theorem returnPlace_step {c : Task} (hs : (stepAt c c.«at»).2 = true) : (stepAt c (returnPlace c 0)).2 = true := by
  unfold returnPlace
  have h0 : ¬ ((0 : Int64) > 0) := by decide
  simp only [h0, ↓reduceIte]
  split
  · rename_i ht
    exact ProgressEntry.returnTarget_step (by simpa using ht)
  · exact hs

/-- **`transition(TriggerReviewRejected)` moves as `Moves` says**, its task running at a step: an attester on a plan
that attests returns its failed inputs (`moves_engineReturnAttested`); any other task returns to its return place, a
step of its line, idle. -/
theorem moves_engineReturnWork {s : State} {y : Stepping} {ti : Nat} {row : Row} (h : Moves s y.s)
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (hr : (y.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true) :
    Opt (fun z => Moves s z.s) (engineReturnWork y ti row) := by
  unfold engineReturnWork
  dsimp only
  split
  · rename_i hg
    simp only [Bool.and_eq_true, Bool.not_eq_true'] at hg
    exact moves_engineReturnAttested h hB hr hs hg.1.1 hg.1.2
  · have hlt := lt_of_running hr
    refine opt_pure (moves_engineEnter (Moves.arrived (h.put (by frame_rfl) rfl
      ⟨rfl, rfl, Or.inr (Or.inr ⟨⟨hr, rfl⟩, returnPlace_step hs⟩), rfl, rfl⟩)) ?_)
    show ((y.s.tasks.set ti _).getD ti default).wait = ""
    rw [C5Frames.getD_set_self hlt]

/-- **The engine's settle of a review round moves as `Moves` says**, its task loaded: a round that rejects or approves
is open, so its task runs at a step (`running_of_open`); a rejection writes the evidence alone and returns the work
(`moves_engineReturnWork`), an approval writes the evidence alone and moves the task on (`moves_engineMoveOn`); a stuck
round writes rows, linked decisions and the engine's tells alone. -/
theorem moves_engineSettleReview {s : State} {y : Stepping} {ti : Nat} {row : Row} {before : Round}
    {said : String} {answered : Bool} (h : Moves s y.s) (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hl : LoadedState (y.s.tasks.getD ti default)) :
    Opt (fun z => Moves s z.s) (engineSettleReview y ti row before said answered) := by
  unfold engineSettleReview
  dsimp only
  have hrun : (engineReviewRound y.s (y.s.tasks.getD ti default) row y.«at»).outcome = .roundRejected ∨
      (engineReviewRound y.s (y.s.tasks.getD ti default) row y.«at»).outcome = .roundApproved →
      (y.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true :=
    fun ho => running_of_open (open_of_outcome ho) hl
  split
  · rename_i hrj
    obtain ⟨hr, hs⟩ := hrun (Or.inl (by simpa using hrj))
    have he := rejected_frame y (y.s.tasks.getD ti default) row
      (engineReviewRound y.s (y.s.tasks.getD ti default) row y.«at»).other
    have ht : (engineRejectedAttestation y (y.s.tasks.getD ti default) row
        (engineReviewRound y.s (y.s.tasks.getD ti default) row y.«at»).other).2.s.tasks = y.s.tasks := he.2
    split
    · split
      · exact opt_pure (moves_engineRejected h)
      · exact moves_engineReturnWork (moves_engineRejected h) hB (by rw [ht]; exact hr) (by rw [ht]; exact hs)
    · exact moves_engineReturnWork h hB hr hs
  · split
    · rename_i hap
      obtain ⟨hr, hs⟩ := hrun (Or.inr (by simpa using hap))
      have he := (approveAttestation_shape y (y.s.tasks.getD ti default) row).1
      have ht : (approveAttestation y (y.s.tasks.getD ti default) row).2.s.tasks = y.s.tasks := by rw [he.2]
      split
      · exact opt_pure (h.evidence he)
      · exact moves_engineMoveOn (h.evidence he) (by rw [ht]; exact hr) (by rw [ht]; exact hs)
          (by rw [ht]; exact h.bound hB ti)
    · split
      · split
        · exact opt_pure (moves_engineTellStuckMergeState h)
        · exact opt_pure (moves_engineStuckRound h)
      · exact opt_pure h

/-- The index `taskIndex` finds, where it finds the task, is an index of the list. -/
theorem index_lt {l : List Task} {id : String} {ti : Nat} (hx : taskIndex l id = (ti, true)) : ti < l.length := by
  have := C5Frames.taskIndex_found (l := l) (id := id) (by rw [hx])
  rw [hx] at this
  exact this.1

theorem moves_fst_ite {s : State} {c : Prop} [Decidable c] {a b : State × List Effect} (ha : Moves s a.1)
    (hb : Moves s b.1) : Moves s (if c then a else b).1 := by
  split
  · exact ha
  · exact hb

/-- The handler's exit after its settle: the settle's state, or, where it errs, the state the handler read. -/
theorem moves_settleMatch {s : State} {o : Option Stepping} (h : ∀ st, o = some st → Moves s st.s) :
    Moves s (match o with
      | some settled => (settled.s, settled.effects)
      | none => ((s, []) : State × List Effect)).1 := by
  cases o with
  | none => exact Moves.refl s
  | some st => exact h st rfl

/-- **The review handler moves as `Moves` says**, its task loaded: each exit is the state it read, a stepping it reached
by frames (the review consumed, a refusal or decision on the reviewer's row and the linked pull requests), the settle of
the round from one (`moves_engineSettleReview`), or, where that settle errs, the state it read. -/
theorem moves_reviewHandler {s : State} {«at» : Core.Time} {v : ReviewFact}
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default)) :
    Moves s (_root_.ProgressLine.Workflow.reviewHandler s «at» v).1 := by
  unfold _root_.ProgressLine.Workflow.reviewHandler
  generalize hx : taskIndex s.tasks v.task = x at hl
  obtain ⟨ti, found⟩ := x
  generalize hb : ({ s := s, effects := [], «at» } : Stepping) = b
  have hK : Moves s b.s := by rw [← hb]; exact Moves.refl s
  have hbs : b.s = s := by rw [← hb]
  dsimp only [Id.run, pure, bind]
  dsimp only at hl
  have hl' : LoadedState (b.s.tasks.getD ti default) := by rw [hbs]; exact hl
  have hK2 : Moves s (seeReview b v).s := hK.of_fr (fr_seeReview b v)
  have hl2 : LoadedState ((seeReview b v).s.tasks.getD ti default) := by
    obtain ⟨f1, -, -, -⟩ := ProgressReport.fr_task_at (fr_seeReview b v) ti
    unfold LoadedState at hl' ⊢
    rw [f1]
    exact hl'
  generalize seeReview b v = b2 at hK2 hl2
  generalize s.tasks.getD ti default = t
  generalize rowAt s.rows t.id (rolePlace t Reviewer) Reviewer = row0
  generalize (entryRun s.runs t.id (rolePlace t Reviewer) Reviewer).1 = en
  repeat' (first
    | with_reducible refine moves_fst_ite ?_ ?_
    | refine moves_settleMatch fun st hst => ?_)
  all_goals first
    | with_reducible exact Moves.refl s
    | with_reducible exact hK
    | with_reducible exact hK2
    | (refine moves_engineSettleReview ?_ hB ?_ _ hst
       · first | exact hK.congr (by frame_rfl) rfl | exact hK2.congr (by frame_rfl) rfl
       · first | exact hl' | exact hl2)

/-- **The settle of a review round moves as `Moves` says**, its task loaded (`moves_engineSettleReview`); where the
settle errs it writes nothing. -/
theorem moves_roundSettle {s : State} {«at» : Core.Time} {task : String} {before : Round} {said : String}
    {answered : Bool} (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default)) :
    Moves s (roundSettle s «at» task before said answered).1 := by
  unfold roundSettle
  generalize hx : taskIndex s.tasks task = x at hl
  obtain ⟨ti, found⟩ := x
  dsimp only at hl ⊢
  cases found
  · exact Moves.refl s
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split
    · rename_i st hst
      exact moves_engineSettleReview (y := { s := s, effects := [], «at» }) (Moves.refl s) hB hl st hst
    · exact Moves.refl s

/-! ## The writes at daemon-cutover 1f57adef -/

/-- A write of fields `Carried` does not read: the fields `Frame` names and the tasks kept. -/
theorem ledger_frame {E : List (String × Int64)} {s s' : State} (hF : Frame s s') (ht : s'.tasks = s.tasks)
    (hL : Ledger E s) : Ledger E s' := by
  obtain ⟨hg, ha, hat, ho, hr, hw, hc⟩ := hF
  refine ledger_keeps (X := []) ⟨hg, ha, hat, ho, hr, hw,
    fun k _ _ _ _ h => ?_, by rw [ht], fun _ => by rw [ht]; exact Same.refl _⟩
    (fun _ hx => ⟨hx, List.not_mem_nil⟩) hL
  unfold MergeHeld taskAt at h ⊢
  rw [ht, hc]
  exact h

/-- The handoff cleared at a move writes rows and linked pull requests alone (`clearHandoff`, `Fact.lean`). -/
theorem clearHandoff_frame (s : State) (i : Nat) : Frame s (clearHandoff s i) ∧ (clearHandoff s i).tasks = s.tasks := by
  unfold clearHandoff
  dsimp only
  split
  · exact ⟨Frame.refl s, rfl⟩
  · split
    · exact ⟨by frame_rfl, rfl⟩
    · exact ⟨by frame_rfl, rfl⟩

theorem ledger_clearHandoff {E : List (String × Int64)} {s : State} {i : Nat} (hL : Ledger E s) :
    Ledger E (clearHandoff s i) :=
  ledger_frame (clearHandoff_frame s i).1 (clearHandoff_frame s i).2 hL

/-- The engine's move writes the task, the merger owed and the handoff it clears (`moveWrite`). -/
theorem moveWrite_frame (s : State) (i : Nat) (t : Task) (merger : Bool) :
    Frame (withTask s i t) (moveWrite s i t merger) ∧ (moveWrite s i t merger).tasks = (withTask s i t).tasks := by
  unfold moveWrite
  dsimp only
  generalize hs2 : (if t.state = TaskVerifying then { withTask s i t with mergerOwed := merger }
    else withTask s i t) = s2
  have h2 : Frame (withTask s i t) s2 ∧ s2.tasks = (withTask s i t).tasks := by
    rw [← hs2]
    split
    · exact ⟨by frame_rfl, rfl⟩
    · exact ⟨Frame.refl _, rfl⟩
  split
  · exact ⟨h2.1.trans (clearHandoff_frame s2 i).1, (clearHandoff_frame s2 i).2.trans h2.2⟩
  · exact h2

/-- The start of a run writes, beside the open run, the runs, the entries and the rows, which `Carried` does not read
(`startWrite`). -/
theorem ledger_startWrite {E : List (String × Int64)} {s : State} {r : OpenRun} {run : Run} {rows : List Row}
    (hL : Ledger E { s with openRuns := s.openRuns ++ [r] }) : Ledger E (startWrite s r run rows) :=
  ledger_frame (by frame_rfl) rfl hL

/-- A task that carries what it must in any state carries it. -/
theorem carried_of_settled {s : State} {t : Task} (h : Settled s.attests t) : Carried s t :=
  (carried_iff s t).2 ⟨h.1, fun hi => absurd hi h.2.1, fun hi => absurd hi h.2.1, fun _ hw => absurd hw h.2.2⟩

theorem ofNat_lt_succ {n : Nat} (h : n < 2 ^ 62) : Int64.ofNat n < Int64.ofNat n + 1 := by
  have h0 : (Int64.ofNat n).toInt = n := Int64.toInt_ofNat_of_lt (by omega)
  rw [Int64.lt_iff_toInt_lt, ProgressEntry.toInt_add_one (by rw [h0]; omega) (by rw [h0]; exact_mod_cast h)]
  omega

section EngineMoveCounterexample

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

def cxMoveBefore : State :=
  { cxOpenState with
    tasks := [{ cxOpenTask with «at» := 0 }],
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := true } }

/-- A scalar branch merge suppresses the move's handoff even when the moved task's ranked pull request is open. -/
theorem ledger_engineMove_cx :
    (cxMoveBefore.tasks.map (·.id)).Nodup ∧
      (∀ u ∈ cxMoveBefore.tasks, u.line.length < 2 ^ 62) ∧ 0 < cxMoveBefore.tasks.length ∧
      cxOpenTask = { taskAt cxMoveBefore 0 with
        «at» := cxOpenTask.«at», state := cxOpenTask.state, wait := cxOpenTask.wait, pass := cxOpenTask.pass,
        passedHead := cxOpenTask.passedHead,
        joinedHead := cxOpenTask.joinedHead, joinUnqueued := false } ∧
      (isDone cxOpenTask = true ∧ cxOpenTask.wait = "" ∨
        cxOpenTask.state = TaskRunning ∧ cxOpenTask.wait = "" ∧ (stepAt cxOpenTask cxOpenTask.«at»).2 = true ∨
        cxOpenTask.state = TaskPassed ∧ cxOpenTask.wait = "" ∧ cxMoveBefore.attests = true ∧
          merges cxOpenTask = false ∧ 0 < cxOpenTask.line.length ∧
          cxOpenTask.«at» = Int64.ofNat cxOpenTask.line.length) ∧
      Ledger [] cxMoveBefore ∧
      ¬ Ledger (([] ++ if cxOpenTask.state = TaskRunning ∧
          ¬ (phaseAt cxOpenTask = Merging ∧ cxMoveBefore.pullRequest.state = PullRequestMerged ∧
            cxMoveBefore.pullRequest.mergedIntoIssueBase = true)
          then [(cxOpenTask.id, cxOpenTask.«at»)] else []).filter fun p =>
            p ∉ if isDone cxOpenTask = true then [((taskAt cxMoveBefore 0).id, (taskAt cxMoveBefore 0).«at»)] else [])
        { moveWrite cxMoveBefore 0 cxOpenTask false with runningAgents := [] } := by
  refine ⟨by decide +kernel, ?_, by decide +kernel, rfl, by decide +kernel, ?_, ?_⟩
  · intro u hu
    simp only [cxMoveBefore, List.mem_singleton] at hu
    subst u
    decide +kernel
  · unfold Ledger; decide +kernel
  · unfold Ledger; decide +kernel

end EngineMoveCounterexample

/-- The old engine-move ledger statement is false when its scalar and task-ranked pull requests differ; see
`ledger_engineMove_cx`. -/
theorem ledger_engineMove {P : List (String × Int64)} {s : State} {i : Nat} {t : Task} {merger : Bool}
    {ra : List AgentOccupant} (hN : (s.tasks.map (·.id)).Nodup) (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hi : i < s.tasks.length)
    (ht : t = { taskAt s i with «at» := t.«at», state := t.state, wait := t.wait, pass := t.pass,
                                passedHead := t.passedHead, joinedHead := t.joinedHead, joinUnqueued := false })
    (hcase : isDone t = true ∧ t.wait = "" ∨ t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∨
      t.state = TaskPassed ∧ t.wait = "" ∧ s.attests = true ∧ merges t = false ∧ 0 < t.line.length ∧
        t.«at» = Int64.ofNat t.line.length)
    (hL : Ledger P s) :
    Ledger ((P ++ if t.state = TaskRunning ∧ ¬ (phaseAt t = Merging ∧ s.pullRequest.state = PullRequestMerged ∧
        s.pullRequest.mergedIntoIssueBase = true) then [(t.id, t.«at»)] else []).filter fun p =>
      p ∉ if isDone t = true then [((taskAt s i).id, (taskAt s i).«at»)] else [])
      { moveWrite s i t merger with runningAgents := ra } := by
  have hid : t.id = (taskAt s i).id := by have h := congrArg Task.id ht; exact h
  have hl : t.line = (taskAt s i).line := by have h := congrArg Task.line ht; exact h
  refine ledger_frame (s := withTask s i t) ((moveWrite_frame s i t merger).1.trans (by frame_rfl))
    (moveWrite_frame s i t merger).2 ?_
  rcases hcase with ⟨hd, hw⟩ | ⟨hr, hw, hs⟩ | ⟨hp, hw, ha, -, hlen, hat⟩
  · have hst : t.state = TaskVerifying ∨ t.state = TaskDone := by
      unfold isDone at hd; simpa using hd
    have hnr : ¬ (t.state = TaskRunning ∧ ¬ (phaseAt t = Merging ∧ s.pullRequest.state = PullRequestMerged ∧
        s.pullRequest.mergedIntoIssueBase = true)) := by
      rcases hst with h | h <;> rw [h] <;> exact fun hc => absurd hc.1 (by decide)
    have hnp : t.state ≠ TaskPassed := by rcases hst with h | h <;> rw [h] <;> decide
    rw [ite_eq_right hnr, ite_eq_left hd, List.append_nil]
    refine ledger_withTask hN hid.symm hi (fun y hy hne hpy => hy (List.mem_filter.2 ⟨hpy, ?_⟩))
      (passedEnd_of_ne hnp) (fun _ => carried_done hd hw) hL
    simp only [List.mem_singleton, decide_eq_true_eq]
    intro he
    apply hne
    rw [he]
    exact hid.symm
  · have hnd : ¬ isDone t = true := by unfold isDone; rw [hr]; decide
    rw [ite_eq_right hnd]
    by_cases hm : phaseAt t = Merging ∧ s.pullRequest.state = PullRequestMerged ∧
        s.pullRequest.mergedIntoIssueBase = true
    · rw [ite_eq_right (fun h => h.2 hm)]
      refine ledger_withTask hN hid.symm hi (fun _ hy _ => (not_mem_append_filter hy).1)
        (passedEnd_of_ne (by rw [hr]; decide)) (fun _ => ?_) hL
      have hnp : t.state ≠ TaskPassed := by rw [hr]; decide
      have hnw : t.wait ≠ WaitAttestation := by rw [hw]; decide
      have hna : t.wait ≠ WaitAgent := by rw [hw]; decide
      refine (carried_iff _ _).2 ⟨⟨Or.inl hr, Or.inl hw, fun _ => Or.inl hs,
        fun h => h.elim (fun h => absurd h hnp) (fun h => absurd h hnw), fun h => absurd h hnp,
        fun h => absurd h hnw⟩, fun _ _ => ?_, fun _ => Or.inr (Or.inr (Or.inr (Or.inl hm))),
        fun _ h => absurd h hna⟩
      unfold MergeHeld
      exact fun _ => Or.inl hm.2.2
    · rw [ite_eq_left ⟨hr, hm⟩]
      exact ledger_withTask hN hid.symm hi (fun _ hy _ => (not_mem_append_filter hy).1)
        (passedEnd_of_ne (by rw [hr]; decide))
        (fun h => absurd (List.mem_singleton_self _) (not_mem_append_filter h).2) hL
  · have hnr : ¬ (t.state = TaskRunning ∧ ¬ (phaseAt t = Merging ∧ s.pullRequest.state = PullRequestMerged ∧
        s.pullRequest.mergedIntoIssueBase = true)) := fun hc => absurd hc.1 (by rw [hp]; decide)
    have hnd : ¬ isDone t = true := by unfold isDone; rw [hp]; decide
    rw [ite_eq_right hnr, ite_eq_right hnd]
    have hB' : t.line.length < 2 ^ 62 := by rw [hl]; exact hB _ (getD_mem hi)
    have hend : Int64.ofNat t.line.length < t.«at» + 1 := by rw [hat]; exact ofNat_lt_succ hB'
    exact ledger_withTask hN hid.symm hi (fun _ hy _ => (not_mem_append_filter hy).1) (fun _ => ⟨hend, hlen⟩)
      (fun _ => carried_of_settled (settled_passed hp hw ha hend hlen)) hL

/-- **A wait for attestation** (`EngineWrite.waitAttest`): the task, running at a step of a plan that attests, waits
for its attestation where it implements nothing or merges, settled; the running steps are read by no clause of
`Carried`. -/
theorem ledger_waitAttest {P : List (String × Int64)} {s : State} {i : Nat} {ra : List AgentOccupant}
    (hN : (s.tasks.map (·.id)).Nodup) (hi : i < s.tasks.length) (ha : s.attests = true)
    (hr : (taskAt s i).state = TaskRunning) (hs : (stepAt (taskAt s i) (taskAt s i).«at»).2 = true)
    (hm : merges (taskAt s i) = true)
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64)))
      { withTask s i { taskAt s i with wait := WaitAttestation } with runningAgents := ra } := by
  refine ledger_frame (s := withTask s i { taskAt s i with wait := WaitAttestation }) (by frame_rfl) rfl ?_
  have hs' : (stepAt { taskAt s i with wait := WaitAttestation } (taskAt s i).«at»).2 = true := hs
  refine ledger_withTask hN rfl hi (fun _ hy _ => (not_mem_append_filter hy).1)
    (passedEnd_of_ne (by show (taskAt s i).state ≠ _; rw [hr]; decide))
    (fun _ => carried_of_settled (settled_waiting hr rfl hs' ha fun _ => hm)) hL

/-- **A ready task's join start** (`EngineWrite.readyJoin`, `joinStart`): the task, not started, moves to its first step
(place 1, a step of its line), running and waiting for its join, settled; the handoff cleared writes rows and linked
pull requests alone. -/
theorem ledger_readyJoin {P : List (String × Int64)} {s : State} {i : Nat} (hN : (s.tasks.map (·.id)).Nodup)
    (hready : ReadyAt s i) (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) (joinStart s i) := by
  obtain ⟨hi, ⟨hr, -, -⟩, -, -, h1⟩ := hready
  unfold joinStart
  refine ledger_clearHandoff (ledger_withTask hN rfl hi (fun _ hy _ => (not_mem_append_filter hy).1)
    (passedEnd_of_ne (by show (taskAt s i).state ≠ _; rw [hr]; decide))
    (fun _ => carried_of_settled (settled_join hr rfl ?_)) hL)
  exact h1

def cxHeldState : State := { cxMainState with closeHeld := true }

/-- The scalar `closeTakes` is empty when a task's ranked pull request is merged to main and the event pull request is
empty; dropping the hold therefore violates the task-indexed merge frame. -/
theorem keeps_closeHeld_cx :
    ¬ Keeps (if cxHeldState.closeHeld = true ∧ false = false then closeTakes cxHeldState else [])
      cxHeldState { cxHeldState with closeHeld := false } := by
  intro h
  have hm := h.mergeHeld 0 (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
  have held : MergeHeld cxHeldState (taskAt cxHeldState 0) := fun _ => Or.inr rfl
  have hfalse := hm held (by decide +kernel)
  rcases hfalse with hfalse | hfalse <;> cases hfalse

/-- The old close-hold frame remains unproved: `keeps_closeHeld_cx` shows the scalar take list can miss the task. -/
theorem keeps_closeHeld (s : State) (held : Bool) :
    Keeps (if s.closeHeld = true ∧ held = false then closeTakes s else []) s { s with closeHeld := held } := by
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun k hkl hi hph hx hm hs => ?_, rfl,
    fun _ => Same.refl _⟩
  show (taskAt s k).pullMergedIntoIssueBase = true ∨ held = true
  by_cases hb : (taskAt s k).pullMergedIntoIssueBase = true
  · exact Or.inl hb
  by_cases hh : held = true
  · exact Or.inr hh
  exfalso
  apply hx
  have hc : s.closeHeld = true := (hm hs).resolve_left hb
  have hf : held = false := by simpa using hh
  rw [ite_eq_left ⟨hc, hf⟩]
  unfold closeTakes
  -- `hs` and `hb` describe the ranked task, not the scalar that `closeTakes` reads.
  rw [ite_eq_left ⟨hs, by simpa using hb⟩]
  exact List.mem_map.2 ⟨taskAt s k, List.mem_filter.2 ⟨getD_mem hkl, by simp [hi.1, hi.2, hph]⟩, rfl⟩

/-- Open runs that differ in whether a retro is open alone: each open run of `rs` has one in `rs'` of its task,
place and generation. -/
theorem openRuns_retro {rs rs' : List OpenRun} (hlen : rs'.length = rs.length)
    (h : ∀ k, k < rs'.length →
      rs'.getD k default = { rs.getD k default with retroOpen := (rs'.getD k default).retroOpen }) :
    ∀ r ∈ rs, ∃ r' ∈ rs', r'.task = r.task ∧ r'.place = r.place ∧ r'.generation = r.generation := by
  intro r hr
  obtain ⟨k, hk, rfl⟩ := List.mem_iff_getElem.1 hr
  have hk' : k < rs'.length := hlen ▸ hk
  have he := h k hk'
  have e1 : rs'.getD k default = rs'[k] := by simp [List.getD_eq_getElem?_getD, hk']
  have e2 : rs.getD k default = rs[k] := by simp [List.getD_eq_getElem?_getD, hk]
  rw [e1, e2] at he
  exact ⟨rs'[k], List.getElem_mem hk', by have h := congrArg OpenRun.task he; exact h,
    by have h := congrArg OpenRun.place he; exact h, by have h := congrArg OpenRun.generation he; exact h⟩

/-- **A retro opened or ended on a run's record** (`EngineWrite.retroOpens`): each open run keeps its task, place and
generation, so every open run a task carried stands. -/
theorem ledger_retroOpens {P : List (String × Int64)} {s : State} {rs : List OpenRun}
    (hlen : rs.length = s.openRuns.length)
    (h : ∀ k, k < rs.length →
      rs.getD k default = { s.openRuns.getD k default with retroOpen := (rs.getD k default).retroOpen })
    (hL : Ledger P s) : Ledger P { s with openRuns := rs } := by
  refine ledger_intro (fun u hu => Ledger.passed hL hu) (fun u hu hnot => ?_)
  refine carried_keeps (s := s) rfl rfl rfl rfl (fun _ hc => ?_) rfl (fun _ _ h => h) rfl
    (Same.refl _) (Same.refl _) (Ledger.carried hL hu hnot)
  obtain ⟨r, hr, h1, h2, h3⟩ := hc
  obtain ⟨r', hr', e1, e2, e3⟩ := openRuns_retro hlen h r hr
  exact Or.inr (Or.inl ⟨r', hr', e1.trans h1, e2.trans h2, e3.trans h3⟩)

/-! ## The run's start recorded and a version of the plan: lines that change -/

/-- A held start is as valid in `s'` as in `s` where the generation, the owner's architect and whether the start's id is
found agree, and the tasks found agree on the place, state, wait, owner's retro and the step at the place. -/
theorem invalidAgentWait_congr {s s' : State} {w : AgentWaiter} {t' t : Task} (hg : s'.generation = s.generation)
    (ho : s'.ownArchitect = s.ownArchitect)
    (hfound : (taskIndex s'.tasks w.task).2 = (taskIndex s.tasks w.task).2)
    (ht' : s'.tasks.getD (taskIndex s'.tasks w.task).1 default = t')
    (ht : s.tasks.getD (taskIndex s.tasks w.task).1 default = t)
    (hat : t'.«at» = t.«at») (hst : t'.state = t.state) (hw : t'.wait = t.wait) (hr : t'.ownersRetro = t.ownersRetro)
    (hs : stepAt t' t.«at» = stepAt t t.«at») : invalidAgentWait s' w = invalidAgentWait s w := by
  unfold invalidAgentWait claimOf
  generalize taskIndex s'.tasks w.task = p' at hfound ht'
  generalize taskIndex s.tasks w.task = p at hfound ht
  rcases p' with ⟨ti', f'⟩
  rcases p with ⟨ti, f⟩
  dsimp only at hfound ht ht'
  subst hfound
  by_cases hp : t.«at» = w.place
  · have hs' : stepAt t' w.place = stepAt t w.place := by rw [← hp]; exact hs
    simp only [Id.run, ht', ht, hg, ho, hat, hst, hw, hr, hs']
  · have hc : (t.«at» != w.place) = true := by simp [hp]
    simp only [Id.run, ht', ht, hg, ho, hat, hst, hw, hr, hc, Bool.or_true, ↓reduceIte]

/-- A place of a step of a line of fewer than `2 ^ 62` steps is `k + 1` for an index `k` of the line. -/
theorem stepAt_inv' {t : Task} {p : Int64} (hN : t.line.length < 2 ^ 62) (h : (stepAt t p).2 = true) :
    ∃ k < t.line.length, p = Int64.ofNat (k + 1) := by
  unfold stepAt at h
  split at h
  · exact absurd h (by decide)
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or] at hc
    obtain ⟨h1, h2⟩ := hc
    rw [Int64.lt_iff_toInt_lt, Int64.toInt_one] at h1
    rw [gt_iff_lt, Int64.lt_iff_toInt_lt, Rows.ofNat_toInt (by omega)] at h2
    refine ⟨p.toInt.toNat - 1, by omega, ?_⟩
    apply Int64.toInt_inj.mp
    rw [Rows.ofNat_toInt (by omega)]
    omega

/-- A line that a longer line extends answers the same step at each of its steps. -/
theorem stepAt_prefix {t' t : Task} {p : Int64} (hpre : t.line <+: t'.line) (hN' : t'.line.length < 2 ^ 62)
    (h : (stepAt t p).2 = true) : stepAt t' p = stepAt t p := by
  have hlen : t.line.length ≤ t'.line.length := hpre.length_le
  obtain ⟨k, hk, rfl⟩ := stepAt_inv' (by omega) h
  rw [Rows.stepAt_place t hk (by omega), Rows.stepAt_place t' (by omega) hN']
  obtain ⟨r, hr⟩ := hpre
  rw [← hr]
  simp [List.getD_eq_getElem?_getD, List.getElem?_append_left hk]

theorem ofNat_lt_mono {a b : Nat} {x : Int64} (hab : a ≤ b) (hb : b < 2 ^ 62) (h : Int64.ofNat b < x) :
    Int64.ofNat a < x := by
  rw [Int64.lt_iff_toInt_lt, Rows.ofNat_toInt (by omega)] at h ⊢
  omega

theorem besideMerge_length_le (l : List LineStep) : (besideMerge l).length ≤ l.length := by
  unfold besideMerge
  split
  · exact List.length_filter_le _ _
  · exact Nat.le_refl _

/-- A line walking the retro beside its merge keeps a step: its merge, or every step. -/
theorem besideMerge_pos {l : List LineStep} (h : 0 < l.length) : 0 < (besideMerge l).length := by
  unfold besideMerge
  split
  · rename_i hm
    obtain ⟨m, hm, hp⟩ := List.any_eq_true.1 hm
    have hpm : m.phase = Merging := by simpa using hp
    have hmf : m ∈ l.filter (fun st => st.phase != Retro) :=
      List.mem_filter.2 ⟨hm, by show (m.phase != Retro) = true; rw [hpm]; decide⟩
    exact List.length_pos_of_mem hmf
  · exact h

/-- A line whose first step is no retro keeps that step first when it walks the retro beside its merge. -/
theorem besideMerge_cons {a : LineStep} {rest : List LineStep} (ha : a.phase ≠ Retro) :
    ∃ r, besideMerge (a :: rest) = a :: r ∧ r.length ≤ rest.length := by
  unfold besideMerge
  split
  · refine ⟨rest.filter fun st => st.phase != Retro, ?_, List.length_filter_le _ _⟩
    rw [List.filter_cons_of_pos (by simpa using ha)]
  · exact ⟨rest, rfl, Nat.le_refl _⟩

/-- The first place of a line whose first step is no retro answers the same step once the line walks the retro beside
its merge. -/
theorem stepAt_one_beside {t t' : Task} (hl : t'.line = besideMerge t.line) (hN : t.line.length < 2 ^ 62)
    (hph : (stepAt t 1).1.phase ≠ Retro) : stepAt t' 1 = stepAt t 1 := by
  have e1 : (1 : Int64) = Int64.ofNat (0 + 1) := by decide
  rw [e1] at hph ⊢
  rcases hc : t.line with _ | ⟨a, rest⟩
  · have : t'.line = t.line := by rw [hl, hc]; all_goals rfl
    exact stepAt_line this _
  · have hs : stepAt t (Int64.ofNat (0 + 1)) = (a, true) := by
      rw [Rows.stepAt_place t (by rw [hc]; simp) hN, hc]; all_goals rfl
    rw [hs] at hph
    obtain ⟨r, hr, hrl⟩ := besideMerge_cons (rest := rest) hph
    have hl' : t'.line = a :: r := by rw [hl, hc, hr]
    have hN' : t'.line.length < 2 ^ 62 := by
      rw [hl']; rw [hc] at hN; simp only [List.length_cons] at hN ⊢; omega
    rw [Rows.stepAt_place t' (by rw [hl']; simp) hN', hs, hl']; all_goals rfl

/-- What the run's start recorded keeps of a task: everything but its line, and the step at its place. -/
structure Walk (t' t : Task) : Prop where
  id : t'.id = t.id
  place : t'.«at» = t.«at»
  state : t'.state = t.state
  wait : t'.wait = t.wait
  retro : t'.ownersRetro = t.ownersRetro
  step : stepAt t' t.«at» = stepAt t t.«at»
  len : t'.line.length ≤ t.line.length
  pos : 0 < t.line.length → 0 < t'.line.length

theorem walk_at {s : State} {tasks : List Task} (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hlen : tasks.length = s.tasks.length)
    (ht : ∀ k, k < s.tasks.length → tasks.getD k default = { taskAt s k with line := (tasks.getD k default).line } ∧
      ((tasks.getD k default).line = (taskAt s k).line ∨ (tasks.getD k default).line = besideMerge (taskAt s k).line))
    (hat : ∀ t ∈ s.tasks, Unstarted t ∨
      (t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging))
    (k : Nat) :
    Walk (tasks.getD k default) (s.tasks.getD k default) := by
  by_cases hk : k < s.tasks.length
  · obtain ⟨he, hl⟩ := ht k hk
    have hu := getD_mem hk
    refine ⟨by have h := congrArg Task.id he; exact h, by have h := congrArg Task.«at» he; exact h,
      by have h := congrArg Task.state he; exact h, by have h := congrArg Task.wait he; exact h,
      by have h := congrArg Task.ownersRetro he; exact h, ?_, ?_, ?_⟩
    · rcases hl with hl | hl
      · exact stepAt_line hl _
      · rcases hat _ hu with h0 | ⟨h1, -, -, hph, -⟩
        · rw [h0.2.2, stepAt_zero, stepAt_zero]
        · unfold phaseAt at hph
          rw [h1] at hph ⊢
          exact stepAt_one_beside hl (hB _ hu) hph
    · rcases hl with hl | hl
      · rw [hl]; exact Nat.le_refl _
      · rw [hl]; exact besideMerge_length_le _
    · intro hp
      rcases hl with hl | hl
      · rw [hl]; exact hp
      · rw [hl]; exact besideMerge_pos hp
  · rw [getD_ge (by omega), getD_ge (by omega)]
    exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, Nat.le_refl _, id⟩

/-- **The run's start recorded** (`EngineWrite.runStarted`): the plan attests from now on, and each line walks the retro
beside its merge, every task at place 0 or at a first step that is no retro and no merge (the constructor's premise).
So each task stands at the step it stood at; a task that carries what it must was neither passed nor waiting for its
attestation (the plan did not attest), and a passed task's line, which shortens, still ends where it stands. -/
theorem ledger_runStarted {P : List (String × Int64)} {s : State} {tasks : List Task}
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (hfa : s.attests = false) (hlen : tasks.length = s.tasks.length)
    (ht : ∀ k, k < s.tasks.length → tasks.getD k default = { taskAt s k with line := (tasks.getD k default).line } ∧
      ((tasks.getD k default).line = (taskAt s k).line ∨ (tasks.getD k default).line = besideMerge (taskAt s k).line))
    (hat : ∀ t ∈ s.tasks, Unstarted t ∨
      (t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging))
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) { s with attests := true, tasks } := by
  have hW : ∀ k, Walk (tasks.getD k default) (s.tasks.getD k default) := walk_at hB hlen ht hat
  have hids : tasks.map (·.id) = s.tasks.map (·.id) := by
    apply List.ext_getElem (by simp [hlen])
    intro k h1 h2
    have hk' : k < tasks.length := by simpa using h1
    have hk : k < s.tasks.length := by simpa using h2
    have := (hW k).id
    rw [getD_lt hk', getD_lt hk] at this
    simpa using this
  refine ledger_intro (fun u hu => ?_) (fun u hu hnot => ?_)
  · change u ∈ tasks at hu
    obtain ⟨k, hk, rfl⟩ := mem_getD hu
    have hk' : k < s.tasks.length := by rw [← hlen]; exact hk
    have w := hW k
    have hp := Ledger.passed hL (getD_mem hk')
    unfold PassedEnd at hp ⊢
    intro hst
    obtain ⟨h1, h2⟩ := hp (w.state.symm.trans hst)
    refine ⟨?_, w.pos h2⟩
    rw [w.place]
    exact ofNat_lt_mono w.len (hB _ (getD_mem hk')) h1
  · change u ∈ tasks at hu
    obtain ⟨k, hk, rfl⟩ := mem_getD hu
    have hk' : k < s.tasks.length := by rw [← hlen]; exact hk
    have w := hW k
    have hu0 := getD_mem hk'
    have hnot' : ((s.tasks.getD k default).id, (s.tasks.getD k default).«at») ∉ P := by
      have := (not_mem_append_filter hnot).1
      rw [w.id, w.place] at this; exact this
    obtain ⟨hLoc, hM, hI, hH⟩ := (carried_iff s _).1 (Ledger.carried hL hu0 hnot')
    have hps : (tasks.getD k default).pullState = (s.tasks.getD k default).pullState := by
      have h := congrArg Task.pullState (ht k hk').1
      exact h
    have hpb : (tasks.getD k default).pullMergedIntoIssueBase =
        (s.tasks.getD k default).pullMergedIntoIssueBase := by
      have h := congrArg Task.pullMergedIntoIssueBase (ht k hk').1
      exact h
    have hph : phaseAt (tasks.getD k default) = phaseAt (s.tasks.getD k default) := by
      unfold phaseAt; rw [w.place, w.step]
    have hidle : Idle (tasks.getD k default) → Idle (s.tasks.getD k default) := fun hi =>
      ⟨w.state.symm.trans hi.1, w.wait.symm.trans hi.2⟩
    refine (carried_iff _ _).2 ⟨?_, ?_, fun hi => ?_, fun hr ha => ?_⟩
    · obtain ⟨c1, c2, c3, c4, -, -⟩ := hLoc
      have hnp : (s.tasks.getD k default).state ≠ TaskPassed := fun hp => by
        have := c4 (Or.inl hp); rw [hfa] at this; exact absurd this (by decide)
      have hnw : (s.tasks.getD k default).wait ≠ WaitAttestation := fun hw => by
        have := c4 (Or.inr hw); rw [hfa] at this; exact absurd this (by decide)
      refine ⟨by rw [w.state]; exact c1, by rw [w.wait, w.state]; exact c2, fun hr => ?_, fun _ => rfl,
        fun hp => absurd (w.state.symm.trans hp) hnp, fun hw => absurd (w.wait.symm.trans hw) hnw⟩
      rw [w.place, w.step, w.wait]
      exact c3 (w.state.symm.trans hr)
    · intro hi hp
      have h := hM (hidle hi) (hph.symm.trans hp)
      unfold MergeHeld at h ⊢
      rw [hps, hpb]
      exact h
    · rcases hI (hidle hi) with hc | hc | hc | ⟨h1, h2, h3⟩ | hc
      · exact Or.inl (startOwed_of rfl w.id w.place hc)
      · exact Or.inr (Or.inl (openRunAt_of (fun r hr => hr) rfl w.id w.place hc))
      · exact Or.inr (Or.inr (Or.inl (hph.trans hc)))
      · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hph.trans h1, hps.trans h2, hpb.trans h3⟩)))
      · exact Or.inr (Or.inr (Or.inr (Or.inr (w.place.trans hc))))
    · obtain ⟨i, hi⟩ := hH (w.state.symm.trans hr) (w.wait.symm.trans ha)
      refine ⟨i, heldStart_of (s := s) rfl rfl w.id w.place (fun v _ => ?_) hi⟩
      have hidx : taskIndex tasks v.task = taskIndex s.tasks v.task := C5Frames.taskIndex_ids hids _
      have wv := hW (taskIndex s.tasks v.task).1
      exact invalidAgentWait_congr (s := s) (s' := { s with attests := true, tasks })
        (t' := tasks.getD (taskIndex s.tasks v.task).1 default)
        (t := s.tasks.getD (taskIndex s.tasks v.task).1 default)
        rfl rfl (by show (taskIndex tasks v.task).2 = _; rw [hidx])
        (by show tasks.getD (taskIndex tasks v.task).1 default = _; rw [hidx]) rfl
        wv.place wv.state wv.wait wv.retro wv.step

/-- **A version of the plan** (`EngineWrite.replan`): every task of the version has not started, or is the started task
of its id with its line extended by retros and merges alone, a passed task's line kept (the constructor's premise).
An extended task stands at the step it stood at where it runs (at a step, or at place 0), a step it adds implements
nothing (`Rows.ImplementsAtSteps` of the version), and it merges where it merged. -/
theorem ledger_replan {P : List (String × Int64)} {s : State} {tasks : List Task} {rows : List Row}
    {planRoles : List String} (hN : (s.tasks.map (·.id)).Nodup)
    (hstart : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnew : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → Unstarted t')
    (hnd : (tasks.map (·.id)).Nodup) (hC' : Rows.Contract { s with tasks, rows, planRoles })
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) { s with tasks, rows, planRoles } := by
  have hB' : ∀ u ∈ tasks, u.line.length < 2 ^ 62 := hC'.2.2
  have hI' : ∀ u ∈ tasks, Rows.ImplementsAtSteps u := hC'.2.1
  have hcase : ∀ t' ∈ tasks, Unstarted t' ∨ ∃ t ∈ s.tasks, t' = { t with line := t'.line } ∧
      t.line <+: t'.line ∧ (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed) := by
    intro t' ht'
    by_cases hex : ∃ t ∈ s.tasks, t.id = t'.id ∧ ¬ Unstarted t
    · obtain ⟨t, ht, hid, hnu⟩ := hex
      obtain ⟨t'', ht'', he, hp, hsuf, hpass⟩ := hstart t ht hnu
      have heq : t' = t'' :=
        C5Frames.eq_of_ids_nodup hnd ht' ht'' (hid.symm.trans (by have h := congrArg Task.id he; exact h.symm))
      subst heq
      exact Or.inr ⟨t, ht, he, hp, hsuf, hpass⟩
    · exact Or.inl (hnew t' ht' fun t ht hid => Classical.byContradiction fun hnu => hex ⟨t, ht, hid, hnu⟩)
  refine ledger_intro (fun u hu => ?_) (fun u hu hnot => ?_)
  · change u ∈ tasks at hu
    rcases hcase u hu with hun | ⟨t, ht, he, -, -, hpass⟩
    · exact passedEnd_of_ne (by rw [hun.1]; decide)
    · by_cases hl : u.line = t.line
      · have hut : u = t := by rw [he, hl]
        rw [hut]; exact Ledger.passed hL ht
      · exact passedEnd_of_ne (by have h := congrArg Task.state he; rw [h]; exact hpass hl)
  · change u ∈ tasks at hu
    have hnotP := (not_mem_append_filter hnot).1
    rcases hcase u hu with hun | ⟨t, ht, he, hp, hsuf, hpass⟩
    · exact carried_unstarted hun
    have hid : u.id = t.id := by have h := congrArg Task.id he; exact h
    have hat : u.«at» = t.«at» := by have h := congrArg Task.«at» he; exact h
    have hst : u.state = t.state := by have h := congrArg Task.state he; exact h
    have hw : u.wait = t.wait := by have h := congrArg Task.wait he; exact h
    have hr0 : u.ownersRetro = t.ownersRetro := by have h := congrArg Task.ownersRetro he; exact h
    have hps : u.pullState = t.pullState := by have h := congrArg Task.pullState he; exact h
    have hpb : u.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase := by
      have h := congrArg Task.pullMergedIntoIssueBase he
      exact h
    have hC := Ledger.carried hL ht (by rw [← hid, ← hat]; exact hnotP)
    obtain ⟨hLoc, hM, hI, hH⟩ := (carried_iff s t).1 hC
    have hstep : t.state = TaskRunning → stepAt u t.«at» = stepAt t t.«at» := fun hr => by
      rcases hLoc.running hr with hs | ⟨h0, -⟩
      · exact stepAt_prefix hp (hB' u hu) hs
      · rw [h0, stepAt_zero, stepAt_zero]
    have hph : t.state = TaskRunning → phaseAt u = phaseAt t := fun hr => by
      unfold phaseAt; rw [hat, hstep hr]
    have himp : implements u = implements t := by
      obtain ⟨r, hr⟩ := hp
      have hdrop : u.line.drop t.line.length = r := by rw [← hr]; simp
      unfold implements
      rw [← hr, List.any_append]
      have hno : r.any (fun step => step.implements) = false := by
        rw [List.any_eq_false]
        intro st hst' himpl
        have hmem : st ∈ u.line := by rw [← hr]; exact List.mem_append_right _ hst'
        rcases hsuf st (by rw [hdrop]; exact hst') with h | h
        · exact (hI' u hu st hmem himpl).2.1 h
        · exact (hI' u hu st hmem himpl).2.2 h
      rw [hno, Bool.or_false]
    have hmer : merges t = true → merges u = true := fun h => by
      obtain ⟨r, hr⟩ := hp
      unfold merges at h ⊢
      rw [← hr, List.any_append, h, Bool.true_or]
    have hidle : Idle u → Idle t := fun hi => ⟨hst.symm.trans hi.1, hw.symm.trans hi.2⟩
    refine (carried_iff _ _).2 ⟨?_, fun hi hph' => ?_, fun hi => ?_, fun hr ha => ?_⟩
    · obtain ⟨c1, c2, c3, c4, c5, c6⟩ := hLoc
      refine ⟨by rw [hst]; exact c1, by rw [hw, hst]; exact c2, fun hr => ?_, fun h => ?_, fun h => ?_,
        fun h hi => ?_⟩
      · have hr' : t.state = TaskRunning := hst.symm.trans hr
        rw [hat, hw, hstep hr']
        exact c3 hr'
      · rw [hst, hw] at h; exact c4 h
      · have hpt : t.state = TaskPassed := hst.symm.trans h
        have hl : u.line = t.line := Classical.byContradiction fun hl => hpass hl hpt
        rw [hl, hat]; exact c5 hpt
      · rw [himp] at hi
        exact hmer (c6 (hw.symm.trans h) hi)
    · have hit := hidle hi
      have h := hM hit ((hph hit.1).symm.trans hph')
      unfold MergeHeld at h ⊢
      rw [hps, hpb]
      exact h
    · have hit := hidle hi
      rcases hI hit with hc | hc | hc | ⟨h1, h2, h3⟩ | hc
      · exact Or.inl (startOwed_of rfl hid hat hc)
      · exact Or.inr (Or.inl (openRunAt_of (fun r hr => hr) rfl hid hat hc))
      · exact Or.inr (Or.inr (Or.inl ((hph hit.1).trans hc)))
      · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨(hph hit.1).trans h1, hps.trans h2, hpb.trans h3⟩)))
      · exact Or.inr (Or.inr (Or.inr (Or.inr (hat.trans hc))))
    · have hr' : t.state = TaskRunning := hst.symm.trans hr
      obtain ⟨i, hi⟩ := hH hr' (hw.symm.trans ha)
      refine ⟨i, heldStart_of (s := s) rfl rfl hid hat (fun v hv => ?_) hi⟩
      obtain ⟨k, hk, hkt⟩ := mem_getD ht
      obtain ⟨k', hk', hku⟩ := mem_getD hu
      have e1 : taskIndex s.tasks v.task = (k, true) := by
        rw [hv, ← hkt]; exact C5Frames.taskIndex_nodup hN hk
      have e2 : taskIndex tasks v.task = (k', true) := by
        rw [hv, ← hid, ← hku]; exact C5Frames.taskIndex_nodup hnd hk'
      exact invalidAgentWait_congr (s := s) (s' := { s with tasks, rows, planRoles }) rfl rfl
        (by show (taskIndex tasks v.task).2 = _; rw [e1, e2])
        (by show tasks.getD (taskIndex tasks v.task).1 default = u; rw [e2]; exact hku)
        (by rw [e1]; exact hkt) hat hst hw hr0 (hstep hr')

/-- **A tree member's clear:** a cleared task pull request cannot be merged to main, and a kept one retains its ranked
merge fields. A close hold remains held. An idle task at a step without an owe or open run is exempt by `memberStarts`. -/
theorem ledger_treeClear {P : List (String × Int64)} {s s' : State}
    (hpulls : ClearedPulls s s') (hlen : s'.tasks.length = s.tasks.length)
    (hpull : ∀ k, k < s.tasks.length → TaskPullCleared (taskAt s k) (taskAt s' k))
    (heq : s' = { s with rows := s'.rows, runs := s'.runs, pullRequest := s'.pullRequest, linked := s'.linked,
                         tasks := s'.tasks, closeHeld := s'.closeHeld })
    (hL : Ledger P s) : Ledger ((P ++ memberStarts s').filter fun p => p ∉ ([] : List (String × Int64))) s' := by
  have hg : s'.generation = s.generation := by rw [heq]
  have ha : s'.ownArchitect = s.ownArchitect := by rw [heq]
  have hat : s'.attests = s.attests := by rw [heq]
  have hw : s'.agentWaiters = s.agentWaiters := by rw [heq]
  have hmq : ∀ k, k < s.tasks.length → MergeHeld s (taskAt s k) → MergeHeld s' (taskAt s' k) := by
    intro k hk hm hm'
    rcases hpull k hk with ⟨-, hclear⟩ | ⟨-, hkeep⟩
    · rw [hclear] at hm'
      change ("" : String) = PullRequestMerged at hm'
      exact False.elim ((by decide : ("" : String) ≠ PullRequestMerged) hm')
    · rw [hkeep] at hm' ⊢
      rcases hm hm' with h1 | h1
      · exact Or.inl h1
      · exact Or.inr (hpulls.2.2 h1)
  have hS : ∀ k, Same (s'.tasks.getD k default) (s.tasks.getD k default) := by
    intro k
    by_cases hk : k < s.tasks.length
    · show Same (taskAt s' k) (taskAt s k)
      rcases hpull k hk with ⟨hnot, he⟩ | ⟨-, he⟩
      · rw [he]
        exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun hs => False.elim (hnot hs)⟩
      · rw [he]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl⟩⟩
    · rw [getD_ge (by omega), getD_ge (by omega)]; exact Same.refl _
  refine ledger_intro (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    exact (Ledger.passed hL (getD_mem (hlen ▸ hk))).frame (hS k)
  obtain ⟨hnP, hnM⟩ := not_mem_append_filter hnot
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have hT := hS k
  have hkl : k < s.tasks.length := hlen ▸ hk
  have hu0 := getD_mem hkl
  rw [hT.1, hT.2.2.1] at hnP
  have hC := Ledger.carried hL hu0 hnP
  have hLoc := ((carried_iff s _).1 hC).1
  refine carried_frame hT hat (fun _ _ => hmq k hkl) (fun hi _ => ?_) (fun _ _ i hi => ?_) hC
  · have hit : Idle (s'.tasks.getD k default) := hT.idle.2 hi
    rcases hLoc.running hi.1 with hs | ⟨h0, -⟩
    · have hs' : (stepAt (s'.tasks.getD k default) (s'.tasks.getD k default).«at»).2 = true := by
        rw [stepAt_line hT.2.1, hT.2.2.1]; exact hs
      by_cases ho : StartOwed s' (s'.tasks.getD k default)
      · exact Or.inl ho
      by_cases hr : OpenRunAt s' (s'.tasks.getD k default)
      · exact Or.inr (Or.inl hr)
      exfalso
      apply hnM
      refine List.mem_map.2 ⟨_, List.mem_filter.2 ⟨hu, ?_⟩, rfl⟩
      simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true', decide_eq_false_iff_not]
      exact ⟨⟨⟨⟨hit.1, hit.2⟩, hs'⟩, ho⟩, hr⟩
    · exact Or.inr (Or.inr (Or.inr (Or.inr (hT.2.2.1.trans h0))))
  · refine heldStart_of hw hg hT.1 hT.2.2.1 (fun w hwt => invalidAgentWait_eq hg ha ?_ ?_) hi
    · rw [hwt]; exact C5Frames.taskIndex_ids (ids_of_same hlen hS) _
    · rw [hwt]; exact hS _

section RankedMainCounterexample

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- Synthetic ranked-task refresh: an idle merger with an open run and an empty event pull request. -/
def rankedMainTask : Task :=
  { (default : Task) with
    id := "m",
    line := [{ (default : LineStep) with phase := Merging, role := Merger, claim := "mer" }],
    «at» := 1, state := TaskRunning, pullState := PullRequestOpen }

def rankedMainBefore : State :=
  { (default : State) with
    runningAgentsKnown := true, tasks := [rankedMainTask],
    openRuns := [{ (default : OpenRun) with task := "m", place := 1 }] }

def rankedMainAfter : State :=
  { rankedMainBefore with tasks := [{ rankedMainTask with pullState := PullRequestMerged }] }

/-- `ledger_gitHub` is false: a ranked pull request can newly be merged to main while the event pull request stays empty.
The task's open run makes the old ledger true, but the new `Carried` merge clause fails and scalar `mergeTakes` is empty.
This is a model counterexample, not a claim that Go took a merge. -/
theorem ledger_gitHub_cx :
    Ledger [] rankedMainBefore ∧ KeepsBranchMerge rankedMainBefore rankedMainAfter ∧
      GitHubWrite rankedMainBefore rankedMainAfter ∧ GitHubKeepsOwn rankedMainBefore rankedMainAfter ∧
      mergeTakes rankedMainBefore rankedMainAfter.pullRequest = [] ∧ ¬ Ledger [] rankedMainAfter := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩
  · unfold Ledger; decide +kernel
  · intro k hk _ _ hs _
    have hk0 : k = 0 := by simp [rankedMainBefore] at hk; omega
    subst k
    exact False.elim ((by decide +kernel : (taskAt rankedMainBefore 0).pullState ≠ PullRequestMerged) hs)
  · refine ⟨?_, ?_, rfl, ?_, rfl⟩
    · intro hm
      exact False.elim ((by decide +kernel : rankedMainBefore.pullRequest.state ≠ PullRequestMerged) hm.1)
    · intro task place role
      rfl
    · intro k hk
      have hk0 : k = 0 := by simp [rankedMainBefore] at hk; omega
      subst k
      refine ⟨rfl, ?_⟩
      intro hm
      exact False.elim ((by decide +kernel : (taskAt rankedMainBefore 0).pullState ≠ PullRequestMerged) hm.1)
  · exact ⟨Or.inl rfl, fun _ h => False.elim (h rfl)⟩
  · decide +kernel
  · unfold Ledger; decide +kernel

end RankedMainCounterexample

/-- **GitHub's state** (`EngineWrite.gitHub`). The statement below remains unproved: `ledger_gitHub_cx` shows that the
scalar `mergeTakes` does not exempt every task whose ranked pull request becomes merged to main. -/
theorem ledger_gitHub {P : List (String × Int64)} {s s' : State} (hk : KeepsBranchMerge s s')
    (h : GitHubWrite s s') (hL : Ledger P s) :
    Ledger ((P ++ mergeTakes s s'.pullRequest).filter fun p => p ∉ ([] : List (String × Int64))) s' := by
  obtain ⟨-, -, hlen, ht, heq⟩ := h
  have hS : ∀ k, Same (s'.tasks.getD k default) (s.tasks.getD k default) := by
    intro k
    by_cases hk' : k < s.tasks.length
    · show Same (taskAt s' k) (taskAt s k)
      rw [(ht k hk').1]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl⟩⟩
    · rw [getD_ge (by omega), getD_ge (by omega)]; exact Same.refl _
  refine ledger_intro (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨k, hk', rfl⟩ := mem_getD hu
    exact (Ledger.passed hL (getD_mem (hlen ▸ hk'))).frame (hS k)
  obtain ⟨hnP, hnM⟩ := not_mem_append_filter hnot
  obtain ⟨k, hk', rfl⟩ := mem_getD hu
  have hT := hS k
  have hkl : k < s.tasks.length := hlen ▸ hk'
  have hu0 := getD_mem hkl
  rw [hT.1, hT.2.2.1] at hnP
  have hC := Ledger.carried hL hu0 hnP
  have hps : s'.closeHeld = s.closeHeld := by rw [heq]
  refine carried_frame hT (by rw [heq]) (fun hi hph hm => ?_) (fun hi hc => ?_) (fun _ _ i hi => ?_) hC
  · unfold MergeHeld at hm ⊢
    intro hst'
    rw [hps]
    by_cases hb : (taskAt s' k).pullMergedIntoIssueBase = true
    · exact Or.inl hb
    have hb' : (taskAt s' k).pullMergedIntoIssueBase = false := by simpa using hb
    by_cases hmain : (taskAt s k).pullState = PullRequestMerged ∧
        (taskAt s k).pullMergedIntoIssueBase = false
    · rcases hm hmain.1 with h1 | h1
      · rw [hmain.2] at h1; exact absurd h1 (by decide)
      · exact Or.inr h1
    by_cases hbase : (taskAt s k).pullState = PullRequestMerged ∧
        (taskAt s k).pullMergedIntoIssueBase = true
    · exact absurd (hk k hkl hi hph hbase.1 hbase.2).2 hb
    · exfalso
      apply hnM
      unfold mergeTakes
      -- The task-ranked facts do not establish this scalar condition; see `ledger_gitHub_cx`.
      rw [ite_eq_left ⟨hmain, hst', hb'⟩]
      refine List.mem_map.2 ⟨_, List.mem_filter.2 ⟨hu0, ?_⟩, ?_⟩
      · simp only [Bool.and_eq_true, beq_iff_eq]
        exact ⟨⟨hi.1, hi.2⟩, hph⟩
      · rw [hT.1, hT.2.2.1]
  · rcases hc with hc | hc | hc | ⟨h1, h2, h3⟩ | hc
    · exact Or.inl (startOwed_of (by rw [heq]) hT.1 hT.2.2.1 hc)
    · exact Or.inr (Or.inl (openRunAt_of (fun r hr => by rw [heq]; exact hr) (by rw [heq]) hT.1 hT.2.2.1 hc))
    · exact Or.inr (Or.inr (Or.inl (hT.phase.trans hc)))
    · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hT.phase.trans h1,
        (hk k hkl hi h1 h2 h3).1, (hk k hkl hi h1 h2 h3).2⟩)))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (hT.2.2.1.trans hc))))
  · refine heldStart_of (by rw [heq]) (by rw [heq]) hT.1 hT.2.2.1
      (fun w hwt => invalidAgentWait_eq (by rw [heq]) (by rw [heq]) ?_ ?_) hi
    · rw [hwt]; exact C5Frames.taskIndex_ids (ids_of_same hlen hS) _
    · rw [hwt]; exact hS _

end Writes

section WriteKeepsCounterexample

local instance writeCxHeldStartDecidable (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance writeCxCarriedDecidable (s : State) (t : Task) : Decidable (Carried s t) := by
  unfold Carried IdleCarried
  infer_instance

local macro "write_cx_decide" : tactic => `(tactic| (
  try unfold Contract
  try unfold Rows.Contract
  try unfold Rows.ImplementsAtSteps
  try unfold OneMerge
  try unfold OwesApart
  try unfold EntriesBelow
  try unfold RunsApart
  try unfold NoHolds
  try unfold Ledger
  try unfold Occupants
  repeat' apply And.intro
  all_goals decide +kernel))

/-- The ranked-main refresh also refutes the headline for the current abstract write constructor and contract. -/
theorem writeKeeps_cx : ¬ WriteKeeps := by
  intro hw
  obtain ⟨-, hk, hg, ho, ht, hbad⟩ := Writes.ledger_gitHub_cx
  have hI : InvAt [] Writes.rankedMainBefore := by
    refine ⟨⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_, ?_, ?_⟩ <;> write_cx_decide
  have hC : Contract Writes.rankedMainAfter := by
    refine ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩ <;> write_cx_decide
  have hN : NoHolds Writes.rankedMainAfter := by write_cx_decide
  have hO : Occupants Writes.rankedMainAfter := by write_cx_decide
  have hW := EngineWrite.gitHub Writes.rankedMainBefore Writes.rankedMainAfter hk hg ho
  have hOut := hw Writes.rankedMainBefore Writes.rankedMainAfter [] _ [] hI hW hC hN hO
  apply hbad
  have hL := hOut.2.2.1
  simpa [ht] using hL

end WriteKeepsCounterexample

/-- The old headline remains unproved: `writeKeeps_cx` refutes it for the current abstract write constructor. -/
theorem writeKeeps : WriteKeeps := by
  intro s s' P Q R hI hW hC' hN' hO'
  have hI0 := hI
  obtain ⟨hC, -, hL, -⟩ := hI
  refine ⟨hC', hN', ?_, hO'⟩
  have hN : (s.tasks.map (·.id)).Nodup := hC.1.1
  have hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62 := hC.1.2.2
  have hnil : ∀ {Q : List (String × Int64)} (x : String × Int64),
      x ∉ (P ++ Q).filter (fun p => p ∉ ([] : List (String × Int64))) → x ∉ P ∧ x ∉ ([] : List (String × Int64)) :=
    fun _ hx => ⟨(Writes.not_mem_append_filter hx).1, List.not_mem_nil⟩
  have hsame : ∀ {x : State}, Writes.Keeps [] s x →
      Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) x :=
    fun hK => Writes.ledger_keeps hK hnil hL
  have hframe : ∀ {x : State}, Writes.Frame s x → x.tasks = s.tasks →
      Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) x :=
    fun hF ht => Writes.ledger_frame hF ht (Writes.ledger_mono (fun _ hx => (Writes.not_mem_append_filter hx).1) hL)
  cases hW with
  | readAnswer i inputs => exact hsame (Writes.keeps_withSame s i _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl⟩⟩)
  | joinAnswer i head inputs blocked hj => exact Writes.ledger_joinAnswer hN hj hL
  | startRun r run rows hg hrun => exact Writes.ledger_startWrite (Writes.ledger_startRun hg hrun hL)
  | retroStart r run => exact Writes.ledger_startWrite (Writes.ledger_openRun hL)
  | retroRestart r run => exact Writes.ledger_startWrite (Writes.ledger_openRun hL)
  | runEnd r _ hover =>
    exact Writes.ledger_mono (fun x hx => (Writes.not_mem_append_filter hx).1) (Writes.ledger_runEnd hover hL)
  | gitHub s' hk hgh _ => exact Writes.ledger_gitHub hk hgh hL
  | snapshot ra => exact hsame (Writes.keeps_snapshot s ra)
  | ancestry tasks hanc => exact hsame (Writes.keeps_ancestry hanc)
  | engineMove i t merger ra hi ht _ _ _ _ _ _ _ _ hcase => exact Writes.ledger_engineMove hN hB hi ht hcase hL
  | wanted => exact hsame (Writes.keeps_wanted s true)
  | endTasks ts leave hlen ht => exact Writes.ledger_endTasks hlen ht
  | reviewHandler «at» v hl =>
    exact Writes.ledger_moves hN (Writes.moves_reviewHandler hB hl) (fun _ hx => Writes.not_mem_append_filter hx) hL
  | roundSettle «at» task before said answered hl =>
    exact Writes.ledger_moves hN (Writes.moves_roundSettle hB hl) (fun _ hx => Writes.not_mem_append_filter hx) hL
  | moved m => exact hframe (by frame_rfl) rfl
  | closeHeldWrite held =>
    exact Writes.ledger_keeps (Writes.keeps_closeHeld s held) (fun _ hx => Writes.not_mem_append_filter hx) hL
  | tell m => exact hframe (by frame_rfl) rfl
  | waitAttest i ra hi ha hr _ hs hm _ _ _ => exact Writes.ledger_waitAttest hN hi ha hr hs hm hL
  | passHead i head passed => exact hsame (Writes.keeps_withSame s i _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl⟩⟩)
  | joinAgain i => exact hsame (Writes.keeps_withSame s i _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl⟩⟩)
  | readyJoin i hready => exact Writes.ledger_readyJoin hN hready hL
  | runStarted tasks ha hlen ht hat => exact Writes.ledger_runStarted hB ha hlen ht hat hL
  | signedOff i c => exact hframe (by frame_rfl) rfl
  | signOffTaken i => exact hframe (by frame_rfl) rfl
  | retroOpens g b rs hlen hrs =>
    exact Writes.ledger_mono (fun x hx => (Writes.not_mem_append_filter hx).1)
      (Writes.ledger_retroOpens hlen (fun k hk => (hrs k hk).1) hL)
  | rowWrite rows => exact hframe (by frame_rfl) rfl
  | replan tasks rows planRoles _ _ h1 h2 h3 => exact Writes.ledger_replan hN h1 h2 h3 hC'.1 hL
  | versionChange v _ _ _ _ hfin _ _ =>
    exact Writes.ledger_openChange (fun t ht => written_mem_or_unstarted ht)
      (fun t ht => ⟨(hfin t ht).1.imp id Or.inl, (hfin t ht).2⟩) hL
  | versionKept v _ _ _ hfin _ _ => exact Writes.ledger_versionKept hfin hL
  | keptChange _ _ _ _ hfin => exact Writes.ledger_openChange (fun t ht => Or.inl ht) hfin hL
  | newRun s' st a line rs _ htasks hcase =>
    exact Writes.ledger_newRun htasks (hcase.imp (fun h => ⟨h.1, h.2.1⟩) (fun h => h.1))
  | readmitCarried s' rs _ _ h3 h4 _ _ _ h8 =>
    exact Writes.ledger_readmitCarried h3 h4 (by have h := congrArg State.attests h8; exact h) hL
  | treeClear s' _ h2 _ _ _ h6 h7 h8 => exact Writes.ledger_treeClear h2 h6 h7 h8 hL
  | owner o => exact hframe (by frame_rfl) rfl
  | tree tr o => exact hframe (by frame_rfl) rfl
  | treeWaits b => exact hframe (by frame_rfl) rfl
  | childrenWaitEnd => exact hframe (by frame_rfl) rfl
  | defaultPlanAtClose => exact Writes.ledger_defaultPlan
  | joinUnqueue i => exact hsame (Writes.keeps_withSame s i _ ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl⟩⟩)

/-- info: 'ProgressLine.Workflow.Progress.writeKeeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms writeKeeps

/-! ## The routes: the review writes (a passed task's round, the premise that the round's task is loaded, the starts
they hand off), and the four writes `writeKeeps` carries as hypotheses -/

namespace Writes.ReviewRoutes

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- Decides a part of `Inv` of a concrete state: unfolds the parts that carry no `Decidable` instance. -/
local macro "inv_decide" : tactic => `(tactic| (
  try unfold Contract
  try unfold Rows.Contract
  try unfold Rows.ImplementsAtSteps
  try unfold OneMerge
  try unfold OwesApart
  try unfold EntriesBelow
  try unfold RunsApart
  try unfold NoHolds
  try unfold Ledger
  try unfold Occupants
  repeat' apply And.intro
  all_goals decide +kernel))

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl", implements := true }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "rev", attests := true }

/-- `a` implements; done at `a1`. -/
def inputA : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "a1" }

/-- `m` implements nothing; its line is one review that attests `a`, which it needs, joined at `a1`; it passed there. -/
def passedM : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep], «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "m1",
    joinedHead := "m1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1 }

/-- An attesting plan of the two tasks, `m`'s pull request open at `m1`. -/
def before : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, tasks := [inputA, passedM],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "m1", task := "m" } }

/-- The reviewer's own request for changes of `m`'s pull request at `a1`, fresh, deciding, not refused. -/
def changes : ReviewFact :=
  { task := "m", pull := 0, state := DecisionChangesRequested, decides := true, head := "a1", body := "a is wrong",
    byApp := true, byReviewer := true, answered := true, earlierByTime := false, hasId := true, fresh := true,
    refusal := "", refusalLasts := false, inRound := true, entryStands := true }

/-- The plan's needs: `a` below `m`. -/
def rank (id : String) : Nat := if id == "m" then 1 else 0

/-- **The control: a passed task's round is not judged.** The route that broke `Ledger []` on the model that read the
core's standing (a passed `m` at its review, the reviewer's request for changes failing `a` and leaving `m` passed and
waiting for its attestation) no longer moves anything: the engine reads a passed task as standing in done
(`enginePhaseAt`, `record.PhaseAt`), so the handler consumes the review (`seeReview`, the issue marked moved) and writes
nothing else, and the state it leaves keeps the invariant. -/
theorem passed_round_unjudged :
    Inv before ∧ LoadedState (before.tasks.getD (taskIndex before.tasks changes.task).1 default) ∧
      _root_.ProgressLine.Workflow.reviewHandler before 100 changes = ({ before with movedAt := 100 }, []) ∧
      Inv { before with movedAt := 100 } := by
  refine ⟨⟨⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_⟩, by decide +kernel, by decide +kernel, ⟨⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_⟩⟩ <;>
    inv_decide

def reviewPlain : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "rev" }

def acceptStep : LineStep :=
  { (default : LineStep) with phase := Accepting, role := "owner", claim := "own" }

/-- `o` in no state the core's loader gives (the default task's, `""`), at its review, before an acceptance. -/
def odd : Task :=
  { (default : Task) with id := "o", line := [reviewPlain, acceptStep], «at» := 1, state := "" }

def approvedDecision : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionApproved, head := "h1" }

/-- `o`'s reviewer row, approving `h1`. -/
def approvedRow : Row :=
  { (default : Row) with task := "o", place := 1, role := Reviewer, decision := approvedDecision }

/-- A plan that does not attest, its own pull request merged at `h1`. -/
def oddBefore : State :=
  { (default : State) with
    runningAgentsKnown := true, tasks := [odd], rows := [approvedRow],
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, head := "h1", task := "o" } }

/-- The fact still owes `o`'s start at its review: `o` is exempt from `Ledger`'s history. -/
def oddOwed : List (String × Int64) := [("o", 1)]

def oddAfter : State := (roundSettle oddBefore 100 "o" default "" true).1

/-- The list `WriteKeeps` asks of a review write from `s` to `s'` in a fact that owes `P`. -/
def reviewOwed (P : List (String × Int64)) (s s' : State) : List (String × Int64) :=
  (P ++ handedOff s s').filter fun p => p ∉ ([] : List (String × Int64))

/-- **The premise that the round's task is loaded matters.** `InvAt` reads no state of an exempt task, and the engine
reads every state it does not name (passed, done) as standing at its step (`enginePhaseAt`): so a task in no state the
loader gives (`LoadedState` fails), exempt, has its round open. The settle of its approved round moves it on to its
acceptance, out of the exemption, still in no state the core writes, so no start of it is handed off: the written state
meets the contract, holds no hold and its running steps, and fails the ledger `WriteKeeps` asks. -/
theorem odd_round_breaks :
    ¬ LoadedState (oddBefore.tasks.getD (taskIndex oddBefore.tasks "o").1 default) ∧ InvAt oddOwed oddBefore ∧
      Contract oddAfter ∧ NoHolds oddAfter ∧ Occupants oddAfter ∧
      ¬ Ledger (reviewOwed oddOwed oddBefore oddAfter) oddAfter ∧
      (oddAfter.tasks.getD 0 default).«at» = 2 ∧ (oddAfter.tasks.getD 0 default).state = "" := by
  refine ⟨by decide +kernel, ⟨⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_, ?_, ?_⟩, ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩,
    ?_, ?_, ?_, ?_, ?_⟩ <;>
    first | (unfold reviewOwed Ledger; decide +kernel) | inv_decide

/-- `WriteKeeps`' round case without the premise that the round's task is loaded is false. -/
theorem odd_round_refutes :
    ¬ ∀ (P : List (String × Int64)) (s : State) («at» : Core.Time) (task : String) (before : Round) (said : String)
      (answered : Bool), InvAt P s →
      Contract (roundSettle s «at» task before said answered).1 →
      NoHolds (roundSettle s «at» task before said answered).1 →
      Occupants (roundSettle s «at» task before said answered).1 →
      Ledger (reviewOwed P s (roundSettle s «at» task before said answered).1)
        (roundSettle s «at» task before said answered).1 := by
  intro h
  obtain ⟨-, hI, hC, hN, hO, hL, -⟩ := odd_round_breaks
  exact hL (h oddOwed oddBefore 100 "o" default "" true hI hC hN hO)

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "tst" }

/-- `m` runs idle at its review, before its test; the run of its review is open, and its agent occupies it. -/
def handM : Task :=
  { (default : Task) with id := "m", line := [reviewPlain, testStep], «at» := 1, state := TaskRunning }

/-- `m`'s reviewer row, approving `h1`. -/
def mApproved : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Reviewer, decision := approvedDecision }

/-- A plan that does not attest, `m`'s own pull request merged at `h1` into the issue's base. -/
def handBefore : State :=
  { (default : State) with
    runningAgentsKnown := true, tasks := [handM], rows := [mApproved],
    pullRequest := { (default : PullRequest) with
      state := PullRequestMerged, head := "h1", task := "m", mergedIntoIssueBase := true },
    openRuns := [{ (default : OpenRun) with task := "m", place := 1, role := Reviewer, claim := "rev" }],
    runningAgents := [{ (default : AgentOccupant) with task := "m" }] }

def handAfter : State := (roundSettle handBefore 100 "m" default "" true).1

/-- **The review writes hand starts off.** From `handBefore`, which keeps the invariant, the settle of `m`'s approved
round (`m` loaded, running) moves `m` on to its test, idle, with no owed start and no run there (Go's `transition`
hands the start off): the written state meets the contract, holds no hold and its running steps, and fails `Ledger []`;
the start it handed off, `("m", 2)`, is the one `handedOff` names, and with it exempt the ledger holds. -/
theorem handoff_route_breaks :
    Inv handBefore ∧ LoadedState (handBefore.tasks.getD (taskIndex handBefore.tasks "m").1 default) ∧
      Contract handAfter ∧ NoHolds handAfter ∧ Occupants handAfter ∧ ¬ Ledger [] handAfter ∧
      (handAfter.tasks.getD 0 default).«at» = 2 ∧ (handAfter.tasks.getD 0 default).state = TaskRunning ∧
      handedOff handBefore handAfter = [("m", 2)] ∧ Ledger (reviewOwed [] handBefore handAfter) handAfter := by
  refine ⟨⟨⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_⟩, by decide +kernel, ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_⟩ <;>
    first | (unfold reviewOwed Ledger; decide +kernel) | (unfold handedOff idleSteps; decide +kernel) | inv_decide

/-- `WriteKeeps`' round case with no start handed off (`Q = []`) is false. -/
theorem handoff_route_refutes :
    ¬ ∀ (s : State) («at» : Core.Time) (task : String) (before : Round) (said : String) (answered : Bool),
      Inv s → LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default) →
      Contract (roundSettle s «at» task before said answered).1 →
      NoHolds (roundSettle s «at» task before said answered).1 →
      Occupants (roundSettle s «at» task before said answered).1 →
      Ledger [] (roundSettle s «at» task before said answered).1 := by
  intro h
  obtain ⟨hI, hl, hC, hN, hO, hL, -⟩ := handoff_route_breaks
  exact hL (h handBefore 100 "m" default "" true hI hl hC hN hO)

/-! ### The four writes whose constructors break the ledger -/

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "mer" }

def retroStep : LineStep := { (default : LineStep) with phase := Retro, role := Implementer, claim := "ret" }

/-- `m` runs idle at its merge. -/
def mergingM : Task := { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning }

/-- Synthetic branch-merged task: the event pull request is empty; the task's ranked pull request carries the history. -/
def ghTask : Task :=
  { mergingM with
    pullState := PullRequestMerged, pullMergedIntoIssueBase := true,
    pullRepo := "acme/widgets", pullNumber := 12 }

def ghBefore : State :=
  { (default : State) with runningAgentsKnown := true, tasks := [ghTask] }

/-- The ranked branch merge gives way to a replacement open pull request; the event pull request stays empty. -/
def ghAfter : State :=
  { ghBefore with
    tasks := [{ ghTask with pullState := PullRequestOpen, pullMergedIntoIssueBase := false, pullNumber := 13 }] }

/-- **GitHub's state breaks the ledger.** From `ghBefore`, which keeps the invariant and `Kept`, GitHub's state reopens
`m`'s pull request, merged into another issue's branch: a `GitHubWrite` that leaves no merge to take (`mergeTakes`), the
written state meets the contract, holds no hold and its running steps, and `m`, idle at its merge, carries nothing. -/
theorem gitHub_route_breaks :
    Inv ghBefore ∧ Kept ghBefore ∧ GitHubWrite ghBefore ghAfter ∧ mergeTakes ghBefore ghAfter.pullRequest = [] ∧
      Contract ghAfter ∧ NoHolds ghAfter ∧ Occupants ghAfter ∧ ¬ Ledger [] ghAfter := by
  have hG : GitHubWrite ghBefore ghAfter := by
    refine ⟨?_, fun _ _ _ => rfl, rfl, ?_, rfl⟩
    · intro hm
      exact False.elim ((by decide +kernel : ghBefore.pullRequest.state ≠ PullRequestMerged) hm.1)
    · intro k hk
      have hk0 : k = 0 := by simp [ghBefore] at hk; omega
      subst k
      refine ⟨rfl, ?_⟩
      intro hm
      exact False.elim ((by decide +kernel : (taskAt ghBefore 0).pullMergedIntoIssueBase ≠ false) hm.2)
  refine ⟨⟨⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_⟩, kept_empty rfl (by decide +kernel), hG, by decide +kernel,
    ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_, ?_, ?_⟩ <;>
    first | (unfold Ledger; decide +kernel) | inv_decide

/-- The control: `EngineWrite.gitHub`'s named gap refuses the route, `m` standing idle at its merge. -/
theorem gitHub_route_refused : ¬ KeepsBranchMerge ghBefore ghAfter := by
  intro h
  have hm := h 0 (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
  exact absurd hm.1 (by decide +kernel)

/-- `r` runs idle at a retro before its merge, the retro's run open (M3). -/
def retroR : Task :=
  { (default : Task) with
    id := "r", line := [retroStep, mergeStep], «at» := 1, state := TaskRunning,
    pullState := PullRequestMerged }

/-- A plan that does not attest, `r`'s pull request merged to main, the close not held. -/
def rsBefore : State :=
  { (default : State) with
    runningAgentsKnown := true, tasks := [retroR],
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, head := "h1", task := "r" },
    openRuns := [{ (default : OpenRun) with task := "r", place := 1, role := Implementer, claim := "ret" }] }

/-- The run's start recorded: `r`'s line walks the retro beside its merge (`besideMerge`). -/
def rsTasks : List Task := [{ retroR with line := besideMerge retroR.line }]

def rsAfter : State := { rsBefore with attests := true, tasks := rsTasks }

/-- **The run's start recorded broke the ledger before its premise on the places.** From `rsBefore`, which keeps the
invariant and `Kept`, the record of the run's start drops the retro beside `r`'s merge: `r` stands idle at its merge,
its pull request merged to main and the close not held, which `Carried`'s merge clause refuses; the written state meets
the contract, holds no hold and its running steps. The route meets the premise the constructor had (every task at a
place up to 1); the constructor now refuses it (`runStarted_route_refused`). -/
theorem runStarted_route_breaks :
    Inv rsBefore ∧ Kept rsBefore ∧ rsBefore.attests = false ∧ rsTasks.length = rsBefore.tasks.length ∧
      (∀ k, k < rsBefore.tasks.length →
        rsTasks.getD k default = { taskAt rsBefore k with line := (rsTasks.getD k default).line } ∧
          ((rsTasks.getD k default).line = (taskAt rsBefore k).line ∨
            (rsTasks.getD k default).line = besideMerge (taskAt rsBefore k).line)) ∧
      (∀ t ∈ rsBefore.tasks, t.«at» ≤ 1) ∧
      Contract rsAfter ∧ NoHolds rsAfter ∧ Occupants rsAfter ∧ ¬ Ledger [] rsAfter := by
  refine ⟨⟨⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_⟩, kept_empty rfl (by decide +kernel), rfl, rfl,
    fun k hk => ?k, by decide +kernel,
    ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_, ?_, ?_⟩
  case k =>
    obtain rfl : k = 0 := by have hk1 : k < 1 := hk; omega
    exact ⟨rfl, Or.inr rfl⟩
  all_goals first | (unfold Ledger; decide +kernel) | inv_decide

/-- The control: `EngineWrite.runStarted` refuses the route, `r` standing at its first step, a retro. -/
theorem runStarted_route_refused :
    ¬ ∀ t ∈ rsBefore.tasks, t.«at» = 0 ∨ t.«at» = 1 ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging := by
  intro h
  rcases h retroR (List.mem_singleton_self _) with h0 | ⟨-, hr, -⟩
  · exact absurd h0 (by decide)
  · exact hr (by decide +kernel)

/-- `p` implements; passed at its line's end, on a plan that attests. -/
def passedP : Task := { (default : Task) with id := "p", line := [implStep], «at» := 1, state := TaskPassed }

def rpBefore : State := { (default : State) with attests := true, runningAgentsKnown := true, tasks := [passedP] }

/-- A version of the plan: `p`'s line gains a merge, as `replan` admits for a started task. -/
def rpTasks : List Task := [{ passedP with line := [implStep, mergeStep] }]

def rpAfter : State := { rpBefore with tasks := rpTasks, rows := [], planRoles := [] }

/-- **A version of the plan broke the ledger before its premise on passed tasks.** From `rpBefore`, which keeps the
invariant and `Kept`, the version gives passed `p` a merge after its last step: `p` no longer stands at its line's end,
which `Ledger` reads of every task; the written state meets the contract, holds no hold and its running steps. The
route meets the premises the constructor had; the constructor now refuses it (`replan_route_refused`). -/
theorem replan_route_breaks :
    Inv rpBefore ∧ Kept rpBefore ∧ rpBefore.lingers = false ∧
      (∀ t ∈ rpBefore.tasks, ¬ Unstarted t → ∃ t' ∈ rpTasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
        ∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (∀ t' ∈ rpTasks, (∀ t ∈ rpBefore.tasks, t.id = t'.id → Unstarted t) → Unstarted t') ∧
      (rpTasks.map (·.id)).Nodup ∧ RowsOnLines rpBefore rpTasks [] ∧
      Contract rpAfter ∧ NoHolds rpAfter ∧ Occupants rpAfter ∧ ¬ Ledger [] rpAfter := by
  refine ⟨⟨⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_⟩, kept_empty rfl (by decide +kernel), rfl, fun t ht _ => ?started,
    fun t' ht' hall => ?new, by decide +kernel,
    ⟨fun w hw => absurd hw List.not_mem_nil, fun w hw => absurd hw List.not_mem_nil⟩,
    ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_, ?_, ?_⟩
  case started =>
    obtain rfl := List.mem_singleton.1 ht
    refine ⟨_, List.mem_singleton_self _, rfl, ⟨[mergeStep], rfl⟩, fun st hst => ?_⟩
    obtain rfl := List.mem_singleton.1 hst
    exact Or.inr rfl
  case new =>
    obtain rfl := List.mem_singleton.1 ht'
    exact absurd (hall passedP (List.mem_singleton_self _) rfl) (by decide +kernel)
  all_goals first | (unfold Ledger; decide +kernel) | inv_decide

/-- The control: `EngineWrite.replan` refuses the route, a passed task's line changing. -/
theorem replan_route_refused :
    ¬ ∀ t ∈ rpBefore.tasks, ¬ Unstarted t → ∃ t' ∈ rpTasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed) := by
  intro h
  obtain ⟨t', ht', -, -, -, hpass⟩ := h passedP (List.mem_singleton_self _) (by decide +kernel)
  obtain rfl := List.mem_singleton.1 ht'
  exact hpass (fun he => absurd (congrArg List.length he) (by decide)) rfl

/-- Synthetic clear control with both the event subject and the ranked task initially branch-merged. -/
def tcBefore : State :=
  { ghBefore with pullRequest := { (default : PullRequest) with
      state := PullRequestMerged, head := "h1", task := "m", mergedIntoIssueBase := true } }

def tcAfter : State :=
  { tcBefore with
    pullRequest := default,
    tasks := [{ ghTask with pullState := "", pullHead := "", pullMergeForward := default,
                            pullMergedIntoIssueBase := false }] }

/-- This synthetic clear would lose the ledger; the scalar and task clear guards both reject it. -/
theorem treeClear_route_breaks :
    Inv tcBefore ∧ Kept tcBefore ∧ ClearedRows tcAfter.rows ∧ PullCleared tcBefore.pullRequest tcAfter.pullRequest ∧
      ¬ ClearedPulls tcBefore tcAfter ∧
      (∀ r ∈ tcAfter.runs, r.given = false) ∧ tcAfter.runs.length = tcBefore.runs.length ∧
      (∀ k, k < tcBefore.runs.length →
        tcAfter.runs.getD k default = { tcBefore.runs.getD k default with given := false }) ∧
      tcAfter.tasks.length = tcBefore.tasks.length ∧
      ¬ TaskPullCleared (taskAt tcBefore 0) (taskAt tcAfter 0) ∧
      tcAfter = { tcBefore with rows := tcAfter.rows, runs := tcAfter.runs, pullRequest := tcAfter.pullRequest,
                                linked := tcAfter.linked, tasks := tcAfter.tasks, closeHeld := tcAfter.closeHeld } ∧
      Contract tcAfter ∧ NoHolds tcAfter ∧ Occupants tcAfter ∧ ¬ Ledger [] tcAfter := by
  refine ⟨⟨⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_⟩, kept_empty rfl (by decide +kernel),
    fun w hw => absurd hw List.not_mem_nil, Or.inl rfl,
    by unfold ClearedPulls PullCleared; decide +kernel, fun r hr => absurd hr List.not_mem_nil, rfl,
    fun k hk => absurd hk (Nat.not_lt_zero k), rfl, by unfold TaskPullCleared StandsAtMerge; decide +kernel, rfl,
    ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_, ?_, ?_⟩
  all_goals first | (unfold Ledger; decide +kernel) | inv_decide

/-- **The control:** leaving the synthetic state unchanged satisfies `ClearedPulls`, and `memberStarts` exempts its
idle merging task. This scalar predicate alone does not prove that a task's ranked pull request was preserved. -/
theorem treeClear_route_owed :
    ClearedPulls ghBefore ghBefore ∧ memberStarts ghBefore = [("m", 1)] ∧ Ledger (memberStarts ghBefore) ghBefore := by
  refine ⟨?_, ?_, ?_⟩
  · unfold ClearedPulls PullCleared; decide +kernel
  · unfold memberStarts; decide +kernel
  · unfold Ledger memberStarts; decide +kernel

/-- `w` implements; its one step. -/
def implI : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

/-- The start of `w`'s step, as the engine hands it and as its held start keeps it. -/
def raStart : Owe :=
  { (default : Owe) with claim := "i", role := Implementer, task := "w", place := 1, phase := Implementing }

/-- The core's held start of `raStart` (episode 1) in generation 3. -/
def raHeld : AgentWaiter :=
  { generation := 3, task := "w", place := 1, role := Implementer, claim := "i", agent := "", claimAgent := "i",
    since := 100, episode := 1, childrenHeld := false, start := raStart }

/-- `w` waits for its agent on `raHeld` (M2), an agent no running step holds; no owe, no open run. -/
def raBefore : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h1" },
    tasks := [{ (default : Task) with
      id := "w", line := [implI], «at» := 1, state := TaskRunning, wait := WaitAgent }],
    agentWaiters := [raHeld], lastEffect := 2, runningAgentsKnown := true }

/-- The orphan's re-admission into generation 4 that carries its run: `w` where it stood, its wait for its agent and
the start it kept ended (`agentWaiters := []`, `record/plan.go:1579-1583`); the issue roots its own tree; no open run
or owe to carry. -/
def raAfter : State :=
  { raBefore with
    generation := 4, runs := [], told := [], tree := raBefore.issue, agentWaiters := [],
    tasks := raBefore.tasks.map fun t => { t with wait := if t.wait = WaitAgent then "" else t.wait } }

/-- **The carrying re-admission broke the ledger when it left no start to its fact.** From `raBefore`, which keeps the
invariant and `Kept`, the re-admission ends `w`'s wait for its agent: `w` stands idle at its step with no owe, no open
run, no acceptance or merge, and has started, so the written state fails `Ledger []`. `EngineWrite.readmitCarried`
now leaves each carried running task's start owed to its fact (`handOffs`, PR-9's core event), which exempts `w`, and
the ledger holds. -/
theorem readmitCarried_route_owed :
    Inv raBefore ∧ Kept raBefore ∧ Contract raAfter ∧ NoHolds raAfter ∧ Occupants raAfter ∧ ¬ Ledger [] raAfter ∧
      handOffs raAfter = [("w", 1)] ∧ Ledger (handOffs raAfter) raAfter := by
  refine ⟨⟨⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_⟩, kept_empty rfl (by decide +kernel),
    ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩, ?_, ?_, ?_, ?_, ?_⟩ <;>
    first | (unfold handOffs; decide +kernel) | (unfold Ledger handOffs; decide +kernel) | (unfold Ledger; decide +kernel) |
      inv_decide

end Writes.ReviewRoutes

/--
info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.passed_round_unjudged' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.passed_round_unjudged
/--
info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.odd_round_breaks' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.odd_round_breaks
/--
info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.odd_round_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.odd_round_refutes
/--
info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.handoff_route_breaks' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.handoff_route_breaks
/--
info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.handoff_route_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.handoff_route_refutes
/-- info: 'ProgressLine.Workflow.Progress.Writes.moves_reviewHandler' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Writes.moves_reviewHandler
/-- info: 'ProgressLine.Workflow.Progress.Writes.moves_roundSettle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Writes.moves_roundSettle
/--
info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.gitHub_route_breaks' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.gitHub_route_breaks
/-- info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.gitHub_route_refused' depends on axioms: [propext] -/
#guard_msgs in #print axioms Writes.ReviewRoutes.gitHub_route_refused
/--
info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.runStarted_route_breaks' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.runStarted_route_breaks
/-- info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.runStarted_route_refused' depends on axioms: [propext] -/
#guard_msgs in #print axioms Writes.ReviewRoutes.runStarted_route_refused
/--
info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.replan_route_breaks' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.replan_route_breaks
/-- info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.replan_route_refused' depends on axioms: [propext] -/
#guard_msgs in #print axioms Writes.ReviewRoutes.replan_route_refused
/--
info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.treeClear_route_breaks' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.treeClear_route_breaks
/--
info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.treeClear_route_owed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.treeClear_route_owed
/--
info: 'ProgressLine.Workflow.Progress.Writes.ReviewRoutes.readmitCarried_route_owed' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.readmitCarried_route_owed

end Progress
end Workflow

end ProgressLine
