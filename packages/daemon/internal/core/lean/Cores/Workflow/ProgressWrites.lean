import Cores.Workflow.ProgressReportRound

/-!
# Each engine write keeps the invariant within a fact (`WriteKeeps`)

INFRA-6532. `writeKeeps` proves `Progress.WriteKeeps`: every write the engine makes between two core events of an issue
(`EngineWrite`) keeps every task's history (`Ledger`), the starts the write leaves owed added and the starts it gives
taken out. The contract, the absence of holds and the running steps after the write are hypotheses of `WriteKeeps`.

A task of the written state that the new list does not exempt carries what it carried before the write: the write
keeps each field `Carried` reads (the task's state, wait, place and line, whether the plan attests, the owed starts, the
open runs of the issue's generation, the held starts with the task `invalidAgentWait` finds for each, the issue's own
pull request and whether the set holds its close), or the write gives what the task carries:

- a read's answer writes joined inputs alone, and GitHub's state writes pull request fields and decisions alone, a
  merged pull request staying merged where it merged; where the issue's own pull request newly merges to main, each
  task idle at its merge is exempt (`mergeTakes`) (`Keeps`, `keeps_gitHub`);
- a join's answer, a re-admission and an engine move to a step exempt each task they leave to start (`Q`), and every
  other task of the state stands as it stood (`ledger_withTask`, `ledger_readmit`);
- the start of a run opens the run its task, running idle at that step, carries (`OpenRunAt`, `ledger_startRun`);
- the end of a run that is over leaves its idle task owed a new start there (`RunOver`, `ledger_runEnd`);
- an engine move to finished leaves its task verifying or done, waiting for nothing (`ledger_engineMove`);
- a re-admission that is not an orphan's leaves every task unstarted, at place 0 waiting for nothing, which carries
  what it must in any state (`carried_unstarted`, `ledger_readmitFresh`);
- the engine's ancestry read writes `passedHeadOnMain` alone, which no clause of `Carried` reads (`keeps_ancestry`);
- no clause of `Carried` reads the running steps or the issue's place in the workflow (`Keeps`);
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

/-- Two tasks agree on each field `Carried` and `invalidAgentWait` read: id, line, place, state, wait, and whether the
owner runs the task's retro (`claimOf`). -/
def Same (t' t : Task) : Prop :=
  t'.id = t.id ∧ t'.line = t.line ∧ t'.«at» = t.«at» ∧ t'.state = t.state ∧ t'.wait = t.wait ∧
    t'.ownersRetro = t.ownersRetro

theorem Same.refl (t : Task) : Same t t := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem stepAt_line {t' t : Task} (h : t'.line = t.line) (p : Int64) : stepAt t' p = stepAt t p := by
  unfold stepAt; rw [h]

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
  obtain ⟨-, hl, hat, hst, hw, hr⟩ := hT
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

/-- The issue's own pull request, as an idle task at its merge reads it (`Carried`'s merge clause): merged only into
the issue's base or with the close held. -/
def MergeHeld (s : State) : Prop :=
  s.pullRequest.state = PullRequestMerged → s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true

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
    Local s.attests t ∧ (Idle t → phaseAt t = Merging → MergeHeld s) ∧ (Idle t → IdleCarried s t) ∧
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
  obtain ⟨-, hl, hpl, hst, hw, -⟩ := hT
  unfold Local at *
  simp only [hl, hpl, hst, hw, stepAt_line hl, implements_line hl, merges_line hl]
  exact h

/-- `Carried` read in `s'` from `s`: the task's fields agree, the plan attests as it did, and the merge an idle task at
its merge reads, the history of an idle task and of a task waiting for its agent carry over. -/
theorem carried_frame {s s' : State} {t' t : Task} (hT : Same t' t) (hat : s'.attests = s.attests)
    (hmq : Idle t → phaseAt t = Merging → MergeHeld s → MergeHeld s')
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
    (hm : s.pullRequest.state = PullRequestMerged → s.pullRequest.mergedIntoIssueBase = true →
      s'.pullRequest.state = PullRequestMerged ∧ s'.pullRequest.mergedIntoIssueBase = true)
    (hmq : Idle t → phaseAt t = Merging → MergeHeld s → MergeHeld s')
    (hidx : taskIndex s'.tasks t.id = taskIndex s.tasks t.id)
    (hfound : Same (s'.tasks.getD (taskIndex s.tasks t.id).1 default) (s.tasks.getD (taskIndex s.tasks t.id).1 default))
    (hT : Same t' t) (h : Carried s t) : Carried s' t' := by
  refine carried_frame hT hat hmq (fun hi hc => ?_) (fun _ _ i hi => ?_) h
  · rcases hc with hc | hc | hc | ⟨h1, h2, h3⟩ | hc
    · exact Or.inl (startOwed_of ho hT.1 hT.2.2.1 hc)
    · exact hrun hi hc
    · exact Or.inr (Or.inr (Or.inl (hT.phase.trans hc)))
    · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hT.phase.trans h1, hm h2 h3⟩)))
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
  merged : s.pullRequest.state = PullRequestMerged → s.pullRequest.mergedIntoIssueBase = true →
    s'.pullRequest.state = PullRequestMerged ∧ s'.pullRequest.mergedIntoIssueBase = true
  mergeHeld : ∀ t ∈ s.tasks, Idle t → phaseAt t = Merging → (t.id, t.«at») ∉ X → MergeHeld s → MergeHeld s'
  len : s'.tasks.length = s.tasks.length
  tasks : ∀ k, Same (s'.tasks.getD k default) (s.tasks.getD k default)

/-- A write of no field `Carried` reads. -/
theorem Keeps.same {s s' : State} (hg : s'.generation = s.generation) (ha : s'.ownArchitect = s.ownArchitect)
    (hat : s'.attests = s.attests) (ho : s'.owed = s.owed) (hr : s'.openRuns = s.openRuns)
    (hw : s'.agentWaiters = s.agentWaiters) (hp : s'.pullRequest = s.pullRequest) (hc : s'.closeHeld = s.closeHeld)
    (ht : s'.tasks = s.tasks) : Keeps [] s s' :=
  ⟨hg, ha, hat, ho, hr, hw, fun h1 h2 => by rw [hp]; exact ⟨h1, h2⟩,
    fun _ _ _ _ _ h => by unfold MergeHeld; rw [hp, hc]; exact h, by rw [ht], fun _ => by rw [ht]; exact Same.refl _⟩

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
    hK.waiters hK.merged (fun hi hph => hK.mergeHeld _ (getD_mem hkl) hi hph hnX)
    (C5Frames.taskIndex_ids (ids_of_same hK.len hK.tasks) _) (hK.tasks _) hS (Ledger.carried hL (getD_mem hkl) hnP)

/-- The answer of a read writes the task's joined inputs alone. -/
theorem keeps_readAnswer (s : State) (i : Nat) (inputs : List Input) :
    Keeps [] s (withTask s i { (s.tasks.getD i default) with joinedInputs := inputs }) :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun h1 h2 => ⟨h1, h2⟩, fun _ _ _ _ _ h => h, List.length_set,
    same_set ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩⟩

/-- GitHub's state writes the pull requests and the decisions alone, a merged pull request staying merged where it
merged; where the issue's own pull request newly merges to main, each task idle at its merge is exempt
(`mergeTakes`). -/
theorem keeps_gitHub {s : State} {pr : PullRequest} {linked : List PullRequest} {rows : List Row} {tasks : List Task}
    (h : GitHubWrite s pr rows tasks) : Keeps (mergeTakes s pr) s { s with pullRequest := pr, linked, rows, tasks } := by
  obtain ⟨hpr, -, -, hlen, ht⟩ := h
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun h1 h2 => ?_, fun t hts hi hph hx hs hm => ?_, hlen, fun k => ?_⟩
  · obtain ⟨h3, h4⟩ := hpr h1
    exact ⟨h3, h4.trans h2⟩
  · show pr.mergedIntoIssueBase = true ∨ s.closeHeld = true
    by_cases hsm : s.pullRequest.state = PullRequestMerged
    · obtain ⟨-, hb⟩ := hpr hsm
      rw [hb]; exact hs hsm
    · cases hb : pr.mergedIntoIssueBase
      · exfalso
        apply hx
        unfold mergeTakes
        rw [ite_eq_left_iff.mpr (fun hn => absurd ⟨hsm, hm, hb⟩ hn)]
        exact List.mem_map.2 ⟨t, List.mem_filter.2 ⟨hts, by simp [hi.1, hi.2, hph]⟩, rfl⟩
      · exact Or.inl rfl
  · show Same (tasks.getD k default) (s.tasks.getD k default)
    by_cases hk : k < tasks.length
    · rw [(ht k hk).1]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
    · rw [getD_ge (by omega), getD_ge (by omega)]; exact Same.refl _

/-- The running steps are read by no clause of `Carried`. -/
theorem keeps_snapshot (s : State) (ra : List AgentOccupant) : Keeps [] s { s with runningAgents := ra } :=
  Keeps.same rfl rfl rfl rfl rfl rfl rfl rfl rfl

/-- Whether the issue wants agents is read by no clause of `Carried`. -/
theorem keeps_wanted (s : State) (out : Bool) : Keeps [] s { s with outOfWorkflow := out } :=
  Keeps.same rfl rfl rfl rfl rfl rfl rfl rfl rfl

/-! ## The end of a run -/

/-- The end of a run that is over keeps every task's history: an idle task whose open run it ends is owed a new start
at that place (`RunOver`). -/
theorem ledger_runEnd {P : List (String × Int64)} {s : State} {r : OpenRun} (hover : RunOver s r)
    (hL : Ledger P s) : Ledger P { s with openRuns := s.openRuns.erase r } := by
  refine ledger_intro (fun u hu => Ledger.passed hL hu) (fun u hu hnot => ?_)
  refine carried_keeps (s := s) rfl rfl rfl rfl (fun hi hc => ?_) rfl (fun h1 h2 => ⟨h1, h2⟩) (fun _ _ h => h) rfl
    (Same.refl _) (Same.refl _) (Ledger.carried hL hu hnot)
  obtain ⟨r0, hm, h1, h2, h3⟩ := hc
  by_cases he : r0 = r
  · subst he
    rcases hover with hne | hall
    · exact absurd h3 hne
    · exact Or.inl (hall u hu h1.symm hi h2.symm)
  · exact Or.inr (Or.inl ⟨r0, (List.mem_erase_of_ne he).2 hm, h1, h2, h3⟩)

/-! ## The start of a run -/

/-- The start of a run gives its task's start: that task runs idle at the step of that place, its merge not one GitHub
already made (`startRun`'s premise), and carries the run the write opens; every other task carries what it carried, the
open runs only growing. -/
theorem ledger_startRun {P : List (String × Int64)} {s : State} {r : OpenRun} (hg : r.generation = s.generation)
    (hrun : ∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
      t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
        (phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
          s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true))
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
      (fun h1 h2 => ⟨h1, h2⟩) (fun _ _ h => h) rfl (Same.refl _) (Same.refl _) (Ledger.carried hL hu hn)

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
      (fun h1 h2 => ⟨h1, h2⟩) (fun _ _ h => h) (C5Frames.taskIndex_ids (C5Frames.map_id_set hid) _) ?_
      (Same.refl _) (Ledger.carried hL (getD_mem hml) hn)
    rw [C5Frames.taskIndex_nodup hN hml]
    show Same ((withTask s i x).tasks.getD m default) _
    rw [hget]; exact Same.refl _

/-- The answer of a join ends the task's wait for it and leaves its start owed: the task is exempt. -/
theorem ledger_joinAnswer {P : List (String × Int64)} {s : State} {i : Nat} {head : String} {inputs : List Input}
    (hN : (s.tasks.map (·.id)).Nodup) (hj : (s.tasks.getD i default).wait = WaitJoin) (hL : Ledger P s) :
    Ledger ((P ++ [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)]).filter fun p =>
        p ∉ ([] : List (String × Int64)))
      (withTask s i { (s.tasks.getD i default) with wait := "", joinedHead := head, joinedInputs := inputs }) := by
  have hi : i < s.tasks.length := by
    rcases Nat.lt_or_ge i s.tasks.length with h | h
    · exact h
    · rw [getD_ge h] at hj
      exact absurd hj (by decide)
  exact ledger_withTask hN rfl hi (fun _ hy _ => (not_mem_append_filter hy).1)
    ((Ledger.passed hL (getD_mem hi)).frame ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩)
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

theorem running_not_finished {t : Task} (h : t.state = TaskRunning) : Finished t = false := by
  unfold Finished inputDone isDone standsOnMain stepsPassed
  simp [h, TaskRunning, TaskVerifying, TaskDone, TaskPassed]

theorem done_finished {t : Task} (h : isDone t = true) : Finished t = true := by
  unfold Finished inputDone; simp [h]

/-- The engine's move of a task: to verifying or done, waiting for nothing, which carries what it must; or to a step
where it runs, whose start it leaves owed. The moved task keeps its id, so every other task stands as it stood. -/
theorem ledger_engineMove {P : List (String × Int64)} {s : State} {i : Nat} {t : Task}
    (hN : (s.tasks.map (·.id)).Nodup) (hi : i < s.tasks.length) (hid : t.id = (s.tasks.getD i default).id)
    (hcase : isDone t = true ∧ t.wait = "" ∨ t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true)
    (hL : Ledger P s) :
    Ledger ((P ++ if Finished t = true then [] else [(t.id, t.«at»)]).filter fun p =>
      p ∉ if Finished t = true then [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)] else [])
      (withTask s i t) := by
  rcases hcase with ⟨hd, hw⟩ | ⟨hr, -, -⟩
  · have hnp : t.state ≠ TaskPassed := by
      unfold isDone at hd
      intro hp; rw [hp] at hd; exact absurd hd (by decide)
    simp only [done_finished hd, ↓reduceIte, List.append_nil]
    refine ledger_withTask hN hid.symm hi (fun y hy hne hp => hy ?_) (passedEnd_of_ne hnp)
      (fun _ => carried_done hd hw) hL
    refine List.mem_filter.2 ⟨hp, ?_⟩
    simp only [List.mem_singleton, decide_eq_true_eq]
    intro he; apply hne; rw [he, hid]
  · have hnp : t.state ≠ TaskPassed := by rw [hr]; decide
    simp only [running_not_finished hr, Bool.false_eq_true, ↓reduceIte]
    exact ledger_withTask hN hid.symm hi (fun _ hy _ => (not_mem_append_filter hy).1) (passedEnd_of_ne hnp)
      (fun h => absurd (List.mem_singleton_self _) (not_mem_append_filter h).2) hL

/-! ## A re-admission -/

/-- A re-admission carries each task whole but for its own pull request, which the new generation may drop: a carried
task carries what it carried, but where it runs at a step waiting for nothing or for its agent, and then the
re-admission leaves its start owed. A task that has not started (place 0) is idle at no step and carries that. -/
theorem ledger_readmit {P : List (String × Int64)} {s s' : State} (h : Readmitted s s') (hL : Ledger P s) :
    Ledger ((P ++ handOffs s').filter fun p => p ∉ ([] : List (String × Int64))) s' := by
  obtain ⟨-, -, hlen, ht, hs'⟩ := h
  have hSk : ∀ k, k < s'.tasks.length → Same (s'.tasks.getD k default) (s.tasks.getD k default) := by
    intro k hk
    have he := ht k (hlen ▸ hk)
    dsimp only at he
    rw [he]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  refine ledger_intro (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    exact (Ledger.passed hL (getD_mem (hlen ▸ hk))).frame (hSk k hk)
  obtain ⟨hnP, hnH⟩ := not_mem_append_filter hnot
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have hkl : k < s.tasks.length := hlen ▸ hk
  have hS := hSk k hk
  rw [hS.1, hS.2.2.1] at hnP
  have hC := Ledger.carried hL (getD_mem hkl) hnP
  have hLoc : Local s.attests (s'.tasks.getD k default) := ((carried_iff s _).1 hC).1.frame hS
  have hout : (s'.tasks.getD k default).state = TaskRunning →
      ¬ ((stepAt (s'.tasks.getD k default) (s'.tasks.getD k default).«at»).2 = true ∧
        ((s'.tasks.getD k default).wait = "" ∨ (s'.tasks.getD k default).wait = WaitAgent)) :=
    fun hr hw => hnH (mem_handOffs hu hr hw.1 hw.2)
  refine carried_frame (s := s) hS (by rw [hs']) (fun _ _ h => by rw [hs']; exact h) (fun hi _ => ?_)
    (fun hr ha => ?_) hC
  · have hi' := hS.idle.2 hi
    rcases hLoc.running hi'.1 with hs | ⟨h0, -⟩
    · exact absurd ⟨hs, Or.inl hi'.2⟩ (hout hi'.1)
    · exact Or.inr (Or.inr (Or.inr (Or.inr h0)))
  · have hr' := hS.2.2.2.1.trans hr
    have ha' := hS.2.2.2.2.1.trans ha
    rcases hLoc.running hr' with hs | ⟨-, hw0⟩
    · exact absurd ⟨hs, Or.inr ha'⟩ (hout hr')
    · rw [ha'] at hw0; exact absurd hw0 (by decide)

/-! ## A re-admission that is not an orphan's, and the ancestry read -/

theorem stepAt_zero (t : Task) : stepAt t 0 = (default, false) := by
  unfold stepAt; simp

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

/-- A re-admission that is not an orphan's leaves every task unstarted, each of which carries what it must; the held
starts of the old generation it keeps are read by no unstarted task, which waits for no agent. -/
theorem ledger_readmitFresh {P : List (String × Int64)} {s s' : State} (h : ReadmittedFresh s s') :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) s' := by
  obtain ⟨-, -, hlen, ht, -⟩ := h
  have hU : ∀ u ∈ s'.tasks, Unstarted u := by
    intro u hu
    obtain ⟨k, hk, rfl⟩ := mem_getD hu
    have he := ht k (hlen ▸ hk)
    dsimp only at he
    exact he.2.2.2.1
  refine ledger_intro (fun u hu => passedEnd_of_ne ?_) (fun u hu _ => carried_unstarted (hU u hu))
  rw [(hU u hu).1]; decide

/-- The engine's ancestry read writes each task's `passedHeadOnMain` alone. -/
theorem keeps_ancestry {s : State} {tasks : List Task} (h : AncestryWrite s tasks) : Keeps [] s { s with tasks } := by
  obtain ⟨hlen, ht⟩ := h
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun h1 h2 => ⟨h1, h2⟩, fun _ _ _ _ _ h => h, hlen, fun k => ?_⟩
  show Same (tasks.getD k default) (s.tasks.getD k default)
  by_cases hk : k < tasks.length
  · rw [(ht k hk).1]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  · rw [getD_ge (by omega), getD_ge (by omega)]; exact Same.refl _

/-! ## The review handler and the settle of a review round

The engine's review moves follow Go's `transition` (`ReviewHandler.lean`): they write no owed start, no run, no held
start and no occupant of the core's, and hand each moved task's start off to the fact (`handedOff`). Each task such a
write leaves is the task it was, field by field; a task that carries what it must in any state (`Settled`); or a task
idle at a step (`MovedTask`, `Moves`). -/

/-- A task that carries what it must in any state of a plan that attests as `a` says: `Local`, and neither idle nor
waiting for its agent, so it reads no history and no held start. -/
def Settled (a : Bool) (t : Task) : Prop := Local a t ∧ ¬ Idle t ∧ t.wait ≠ WaitAgent

/-- What a review write makes of the task `t` at an index: a task of its id and line that agrees with it field by field,
one that carries what it must in any state, or one that runs idle at a step. -/
def MovedTask (a : Bool) (t' t : Task) : Prop :=
  t'.id = t.id ∧ t'.line = t.line ∧ (Same t' t ∨ Settled a t' ∨ Idle t' ∧ (stepAt t' t'.«at»).2 = true)

theorem Same.trans {a b c : Task} (h1 : Same a b) (h2 : Same b c) : Same a c :=
  ⟨h1.1.trans h2.1, h1.2.1.trans h2.2.1, h1.2.2.1.trans h2.2.2.1, h1.2.2.2.1.trans h2.2.2.2.1,
    h1.2.2.2.2.1.trans h2.2.2.2.2.1, h1.2.2.2.2.2.trans h2.2.2.2.2.2⟩

theorem Settled.frame {a : Bool} {t' t : Task} (hT : Same t' t) (h : Settled a t) : Settled a t' :=
  ⟨h.1.frame hT, fun hi => h.2.1 (hT.idle.1 hi), by rw [hT.2.2.2.2.1]; exact h.2.2⟩

theorem MovedTask.refl (a : Bool) (t : Task) : MovedTask a t t := ⟨rfl, rfl, Or.inl (Same.refl t)⟩

theorem MovedTask.trans {a : Bool} {z y x : Task} (h1 : MovedTask a z y) (h2 : MovedTask a y x) :
    MovedTask a z x := by
  refine ⟨h1.1.trans h2.1, h1.2.1.trans h2.2.1, ?_⟩
  rcases h1.2.2 with h | h | h
  · rcases h2.2.2 with h' | h' | ⟨hi, hs⟩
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

/-- The fields outside the tasks that `Carried` reads, the same in `x` as in `s`. -/
def Frame (s x : State) : Prop :=
  x.generation = s.generation ∧ x.ownArchitect = s.ownArchitect ∧ x.attests = s.attests ∧ x.owed = s.owed ∧
    x.openRuns = s.openRuns ∧ x.agentWaiters = s.agentWaiters ∧ x.pullRequest.state = s.pullRequest.state ∧
    x.pullRequest.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase ∧ x.closeHeld = s.closeHeld

theorem Frame.refl (s : State) : Frame s s := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem Frame.trans {s x y : State} (h1 : Frame s x) (h2 : Frame x y) : Frame s y := by
  obtain ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9⟩ := h1
  obtain ⟨b1, b2, b3, b4, b5, b6, b7, b8, b9⟩ := h2
  exact ⟨b1.trans a1, b2.trans a2, b3.trans a3, b4.trans a4, b5.trans a5, b6.trans a6, b7.trans a7, b8.trans a8,
    b9.trans a9⟩

/-- Proves `Frame x y` where `y` writes no field of it. -/
macro "frame_rfl" : tactic => `(tactic| exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)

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
  refine h.trans ⟨⟨f.1.generation, f.1.architect, f.1.attests, f.1.owed, f.1.openRuns, f.1.waiters, f.1.prState,
    f.1.prBase, f.1.closeHeld⟩, ?_, fun k => ?_⟩
  · have := congrArg List.length f.1.tasks
    simpa using this
  · obtain ⟨hid, hl, -, hat, hst, hw, hr, -⟩ := ProgressEntry.view_eq (ProgressEntry.view_getD f.1.tasks k)
    exact ⟨hid, hl, Or.inl ⟨hid, hl, hat, hst, hw, hr⟩⟩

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

/-- A task idle at a step whose start the write did not hand off: the task of its id in `s` was idle at that place,
so the history it carried carries over. -/
theorem carried_idle {s s' : State} {t' u : Task} (hF : Frame s s') (hi' : Idle t')
    (hs' : (stepAt t' t'.«at»).2 = true) (hid : t'.id = u.id) (hl : t'.line = u.line) (hat : t'.«at» = u.«at»)
    (hu : Idle u) (hC : Carried s u) : Carried s' t' := by
  obtain ⟨hg, -, -, ho, hr, -, hps, hpb, hc⟩ := hF
  obtain ⟨-, hM, hI, -⟩ := (carried_iff s u).1 hC
  have hph : phaseAt t' = phaseAt u := by unfold phaseAt; rw [stepAt_line hl, hat]
  have hp : t'.state ≠ TaskPassed := by rw [hi'.1]; decide
  have hwa : t'.wait ≠ WaitAttestation := by rw [hi'.2]; decide
  refine (carried_iff s' t').2 ⟨⟨Or.inl hi'.1, Or.inl hi'.2, fun _ => Or.inl hs', fun h => ?_, fun h => absurd h hp,
    fun h => absurd h hwa⟩, fun _ hm => ?_, fun _ => ?_, fun _ h => by rw [hi'.2] at h; exact absurd h (by decide)⟩
  · rcases h with h | h
    · exact absurd h hp
    · exact absurd h hwa
  · have := hM hu (hph.symm.trans hm)
    unfold MergeHeld at this ⊢
    rw [hps, hpb, hc]
    exact this
  · rcases hI hu with h | h | h | ⟨h1, h2, h3⟩ | h
    · exact Or.inl (startOwed_of ho hid hat h)
    · exact Or.inr (Or.inl (openRunAt_of (fun r hr' => by rw [hr]; exact hr') hg hid hat h))
    · exact Or.inr (Or.inr (Or.inl (hph.trans h)))
    · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hph.trans h1, by rw [hps]; exact h2, by rw [hpb]; exact h3⟩)))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (hat.trans h))))

/-- **A review write keeps every task's history, but the starts it hands off.** A task the write keeps field by field
carries what it carried; a settled one carries what it must in any state; one idle at a step is a start the write handed
off (`handedOff`), or was idle at that place in `s`, its task of that id there (distinct ids), and carries the history
it carried (`carried_idle`). -/
theorem ledger_moves {P E : List (String × Int64)} {s s' : State} (hN : (s.tasks.map (·.id)).Nodup)
    (hM : Moves s s') (hE : ∀ x, x ∉ E → x ∉ P ∧ x ∉ handedOff s s') (hL : Ledger P s) : Ledger E s' := by
  refine ledger_intro (fun u hu => ?_) (fun u hu hnot => ?_)
  · obtain ⟨k, hk, rfl⟩ := mem_getD hu
    have hkl : k < s.tasks.length := hM.len ▸ hk
    obtain ⟨-, -, hm⟩ := hM.tasks k
    rcases hm with hS | hS | ⟨hi, -⟩
    · exact (Ledger.passed hL (getD_mem hkl)).frame hS
    · exact hS.1.2.2.2.2.1
    · exact passedEnd_of_ne (by rw [hi.1]; decide)
  obtain ⟨k, hk, rfl⟩ := mem_getD hu
  have hkl : k < s.tasks.length := hM.len ▸ hk
  obtain ⟨hnP, hnH⟩ := hE _ hnot
  have hF := hM.frame
  obtain ⟨hg, ha, hat, ho, hr, hw, hps, hpb, hc⟩ := hM.frame
  obtain ⟨hid, hl, hm⟩ := hM.tasks k
  rcases hm with hS | hS | ⟨hi, hst⟩
  · rw [hS.1, hS.2.2.1] at hnP
    refine carried_keeps hg ha hat ho (run_kept (fun r hr' => by rw [hr]; exact hr') hg hS) hw
      (fun h1 h2 => ⟨hps.trans h1, hpb.trans h2⟩) (fun _ _ hmh => ?_) (C5Frames.taskIndex_ids hM.ids _) ?_ hS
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
    exact carried_idle hF hi hst hue.1.symm hl hue.2.symm ⟨hur, huw⟩ (Ledger.carried hL hus hnP)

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
  t' = t ∨ t.state = TaskPassed ∧ t'.state = TaskDone ∧ t'.wait = "" ∧ t'.id = t.id ∧ t'.line = t.line

structure Finish (s x : State) : Prop where
  frame : Frame s x
  len : x.tasks.length = s.tasks.length
  tasks : ∀ k, FinishTask (x.tasks.getD k default) (s.tasks.getD k default)

theorem Finish.refl (s : State) : Finish s s := ⟨Frame.refl s, rfl, fun _ => Or.inl rfl⟩

theorem FinishTask.trans {z y x : Task} (h1 : FinishTask z y) (h2 : FinishTask y x) : FinishTask z x := by
  rcases h1 with rfl | ⟨hp, hd, hw, hid, hl⟩
  · exact h2
  · rcases h2 with rfl | ⟨-, hd', -, hid', hl'⟩
    · exact Or.inr ⟨hp, hd, hw, hid, hl⟩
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
      refine Or.inr ⟨hp, rfl, rfl, ?_, ?_⟩
      · show (x.tasks.getD i default).id = (s.tasks.getD i default).id
        rcases hT with hT | hT
        · rw [hT]
        · exact hT.2.2.2.1
      · show (x.tasks.getD i default).line = (s.tasks.getD i default).line
        rcases hT with hT | hT
        · rw [hT]
        · exact hT.2.2.2.2
    · rw [getD_ge (by simp; omega), getD_ge (by omega)]
      exact Or.inl rfl
  · rw [getD_set_ne hik]
    exact h.tasks k

theorem Finish.moves {s x : State} (h : Finish s x) : Moves s x := by
  refine ⟨h.frame, h.len, fun k => ?_⟩
  rcases h.tasks k with hk | ⟨-, hd, hw, hid, hl⟩
  · rw [hk]; exact MovedTask.refl _ _
  · exact ⟨hid, hl, Or.inr (Or.inl (settled_finished (Or.inl hd) hw))⟩

/-- A tell of an input's head, under the engine's `keepCore`, writes the told marks alone. -/
theorem keepTell_eq (x : Stepping) (input source verdict head : String) :
    ∃ told, (keepCore x (tellInputHead x input source verdict head)).s = { x.s with told } := by
  obtain ⟨⟨told, L, he⟩, -⟩ := tellInputHead_state x input source verdict head
  refine ⟨told, ?_⟩
  unfold keepCore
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

theorem finish_finishPass {x : Stepping} : Opt (fun y => Finish x.s y.s) (engineFinishPass x) := by
  unfold engineFinishPass
  dsimp only
  refine opt_bind (J := fun y : Stepping => Finish x.s y.s)
    (opt_forIn _ _ _ _ (Finish.refl _) fun t _ b hb => ?_) fun y hy => ?_
  · split
    · exact opt_pure hb
    · refine opt_bind (J := fun y : Stepping => Finish x.s y.s)
        (opt_forIn _ _ _ _ hb fun a _ c hc => ?_) fun z hz => opt_pure hz
      split
      · exact opt_pure hc.keepTell
      · exact opt_pure hc
  · refine opt_bind (J := fun p : Stepping × Nat => Finish x.s p.1.s)
      (opt_forIn_count x.s.tasks y 0 _ (fun b : Stepping => Finish x.s b.s) hy fun j _ b hb => ?_)
      fun q hq => opt_pure hq
    simp only [Nat.zero_add]
    split
    · exact opt_pure ⟨b, rfl, hb⟩
    rename_i hnp
    have hp : (x.s.tasks.getD j default).state = TaskPassed := by simpa using hnp
    split
    · exact opt_failure_bind
    split
    · exact opt_pure ⟨b, rfl, hb⟩
    · exact opt_pure ⟨_, rfl, hb.done hp⟩

theorem finish_finishRounds : ∀ {n : Nat} {x : Stepping}, Opt (fun y => Finish x.s y.s) (engineFinishRounds n x)
  | 0, _ => opt_pure (Finish.refl _)
  | n + 1, x => by
    unfold engineFinishRounds
    refine opt_bind finish_finishPass fun y hy => ?_
    split
    · exact opt_pure hy
    · exact opt_mono finish_finishRounds fun z hz => hy.trans hz

theorem finish_mergeAttested {x : Stepping} {ti : Nat} :
    Opt (fun p : Bool × Stepping => Finish x.s p.2.s) (engineMergeAttested x ti) := by
  unfold engineMergeAttested
  dsimp only
  split
  · exact opt_pure (Finish.refl _)
  refine opt_bind (J := fun y : Stepping => Finish x.s y.s) finish_finishRounds fun y hy => ?_
  refine opt_bind (J := fun p : Option (Bool × Stepping) × Unit => ∀ r, p.1 = some r → Finish x.s r.2.s)
    (opt_forIn _ _ _ _ (fun r hr => by cases hr) fun u _ p _ => ?_) fun q hq => ?_
  · split
    · exact opt_pure fun r hr => by cases hr; exact hy
    · exact opt_pure fun r hr => by cases hr
  · split
    · rename_i r hr
      exact opt_pure (hq r hr)
    · repeat' (first | exact opt_failure_bind | exact opt_failure | exact opt_pure hy | split)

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
    | exact h.put (by frame_rfl) rfl ⟨rfl, rfl, Or.inr (Or.inl (settled_finished (Or.inr rfl) hw))⟩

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
  · exact h.put (by frame_rfl) rfl ⟨rfl, rfl, Or.inr (Or.inl (settled_waiting hr rfl hs ha hm))⟩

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
  refine ⟨h.put (by frame_rfl) rfl ⟨rfl, rfl, Or.inl ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩⟩, ?_, ?_, ?_, rfl⟩ <;>
    rw [hget]
  · exact hr
  · exact hs

/-- The engine's gate (`engineMergeAttested`) finishes passed tasks alone: the task at `ti`, running, stays. -/
theorem tail_gate {s : State} {x y : Stepping} {ti : Nat} (hT : Tail s x ti y) :
    Opt (fun p : Bool × Stepping => Tail s x ti p.2) (engineMergeAttested y ti) := by
  refine opt_mono finish_mergeAttested fun p hp => ?_
  obtain ⟨h, hr, hs, hl, ha⟩ := hT
  have hk : p.2.s.tasks.getD ti default = y.s.tasks.getD ti default := by
    rcases hp.tasks ti with hk | ⟨hpass, -⟩
    · exact hk
    · exact absurd (hr.symm.trans hpass) (by decide)
  refine ⟨h.trans hp.moves, ?_, ?_, ?_, hp.frame.2.2.1.trans ha⟩ <;> rw [hk]
  · exact hr
  · exact hs
  · exact hl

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
  refine Moves.arrived (h.put (by frame_rfl) rfl ⟨rfl, rfl, Or.inr (Or.inl ?_)⟩)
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
  refine moves_engineEnter (Moves.arrived (h.put (by frame_rfl) rfl ⟨rfl, rfl, Or.inr (Or.inr ⟨⟨hr, rfl⟩, hstep⟩)⟩))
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
    | with_reducible refine opt_bind (tail_gate T0) fun p hp => ?_
    | with_reducible refine opt_bind (tail_gate (T1 _ _)) fun p hp => ?_)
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

/-- The engine's rejection writes the evidence alone (`engineRejectedAttestation`). -/
theorem evidenceOnly_engineRejected (st : Stepping) (t : Task) (row : Row) :
    EvidenceOnly st (engineRejectedAttestation st t row).2 := by
  unfold engineRejectedAttestation
  simp only
  split
  · exact ⟨rfl, rfl⟩
  split
  · refine bind_forIn_opt (c := (false, st)) (init := (none, ()))
      (Q := fun d : Bool × Stepping => EvidenceOnly st d.2) _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
    · rintro p (hp | hp) <;> simp only [hp] <;> exact ⟨rfl, rfl⟩
  repeat' split
  all_goals exact ⟨rfl, rfl⟩

theorem fr_engineRejected (st : Stepping) (t : Task) (row : Row) :
    ProgressEntry.Fr st (engineRejectedAttestation st t row).2 :=
  ProgressReport.fr_evidenceOnly (evidenceOnly_engineRejected st t row)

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
    ⟨rfl, rfl, Or.inr (Or.inr ⟨⟨rfl, rfl⟩, hstep⟩)⟩)) ?_
  show ((b.s.tasks.set ii _).getD ii default).wait = ""
  by_cases hlt : ii < b.s.tasks.length
  · rw [C5Frames.getD_set_self hlt]
  · rw [getD_ge (by simp; omega)]
    rfl

/-- The engine's `returnAttested`, on the attester at `ti`, running at a step of a plan that attests, implementing
nothing: it waits for its attestation, tells the failed inputs' heads, and returns each failed input that passed to its
last implementation step, idle (`moves_return`). -/
theorem moves_engineReturnAttested {s : State} {y : Stepping} {ti : Nat} {row : Row} (h : Moves s y.s)
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (hr : (y.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true)
    (ha : y.s.attests = true) (hi : implements (y.s.tasks.getD ti default) = false) :
    Opt (fun z => Moves s z.s) (engineReturnAttested y ti row) := by
  unfold engineReturnAttested
  dsimp only
  split
  · exact opt_failure_bind
  refine opt_bind (J := fun z : Stepping => Moves s z.s)
    (opt_forIn _ _ _ _ (moves_engineWait h hr hs ha fun h' => absurd (hi.symm.trans h') (by decide))
      fun _ _ b hb => opt_pure hb.keepTell) fun z hz => ?_
  refine opt_bind (J := fun z : Stepping => Moves s z.s) (opt_forIn _ _ _ _ hz fun _ _ b hb => ?_)
    fun w hw => opt_pure hw
  split
  · exact opt_pure hb
  split
  · exact opt_failure_bind
  · rename_i h0
    exact opt_pure (moves_return hb hB h0)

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
      ⟨rfl, rfl, Or.inr (Or.inr ⟨⟨hr, rfl⟩, returnPlace_step hs⟩)⟩)) ?_)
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
    have he := evidenceOnly_engineRejected y (y.s.tasks.getD ti default) row
    have ht : (engineRejectedAttestation y (y.s.tasks.getD ti default) row).2.s.tasks = y.s.tasks := by rw [he.2]
    split
    · split
      · exact opt_pure (h.evidence he)
      · exact moves_engineReturnWork (h.evidence he) hB (by rw [ht]; exact hr) (by rw [ht]; exact hs)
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
    Moves s (Workflow.reviewHandler s «at» v).1 := by
  unfold Workflow.reviewHandler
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
    | (trace_state; sorry)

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

/-! ## Every write -/

end Writes

/-- **Each engine write keeps the invariant within a fact** (`WriteKeeps`): from `InvAt P s`, a write `EngineWrite s s'
Q R` after which the contract, the absence of holds and the running steps hold leaves `InvAt ((P ++ Q).filter (· ∉ R))
s'`. -/
theorem writeKeeps : WriteKeeps := by
  intro s s' P Q R hI hW hC' hN' hO'
  obtain ⟨hC, -, hL, -⟩ := hI
  refine ⟨hC', hN', ?_, hO'⟩
  have hN : (s.tasks.map (·.id)).Nodup := hC.1.1
  have hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62 := hC.1.2.2
  have hnil : ∀ {Q : List (String × Int64)} (x : String × Int64),
      x ∉ (P ++ Q).filter (fun p => p ∉ ([] : List (String × Int64))) → x ∉ P ∧ x ∉ ([] : List (String × Int64)) :=
    fun _ hx => ⟨(Writes.not_mem_append_filter hx).1, List.not_mem_nil⟩
  cases hW with
  | readAnswer i inputs _ => exact Writes.ledger_keeps (Writes.keeps_readAnswer _ i _) hnil hL
  | joinAnswer i head inputs hj => exact Writes.ledger_joinAnswer hN hj hL
  | startRun r hg hrun => exact Writes.ledger_startRun hg hrun hL
  | runEnd r _ hover =>
    exact Writes.ledger_mono (fun x hx => (Writes.not_mem_append_filter hx).1) (Writes.ledger_runEnd hover hL)
  | gitHub pr linked rows tasks hgh =>
    exact Writes.ledger_keeps (Writes.keeps_gitHub hgh) (fun _ hx => Writes.not_mem_append_filter hx) hL
  | snapshot ra _ => exact Writes.ledger_keeps (Writes.keeps_snapshot _ ra) hnil hL
  | readmit _ hre => exact Writes.ledger_readmit hre hL
  | readmitFresh _ hre => exact Writes.ledger_readmitFresh hre
  | ancestry tasks hanc => exact Writes.ledger_keeps (Writes.keeps_ancestry hanc) hnil hL
  | engineMove i t hi hid _ hcase => exact Writes.ledger_engineMove hN hi hid hcase hL
  | wanted out => exact Writes.ledger_keeps (Writes.keeps_wanted _ out) hnil hL
  | reviewHandler «at» v hl =>
    exact Writes.ledger_moves hN (Writes.moves_reviewHandler hB hl) (fun _ hx => Writes.not_mem_append_filter hx) hL
  | roundSettle «at» task before said answered hl =>
    exact Writes.ledger_moves hN (Writes.moves_roundSettle hB hl) (fun _ hx => Writes.not_mem_append_filter hx) hL

/-- info: 'Workflow.Progress.writeKeeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms writeKeeps

/-! ## The review writes' routes: a passed task's round, and the premise that the round's task is loaded -/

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
      Workflow.reviewHandler before 100 changes = ({ before with movedAt := 100 }, []) ∧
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

end Writes.ReviewRoutes

/--
info: 'Workflow.Progress.Writes.ReviewRoutes.passed_round_unjudged' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.passed_round_unjudged
/--
info: 'Workflow.Progress.Writes.ReviewRoutes.odd_round_breaks' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.odd_round_breaks
/--
info: 'Workflow.Progress.Writes.ReviewRoutes.odd_round_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.odd_round_refutes
/--
info: 'Workflow.Progress.Writes.ReviewRoutes.handoff_route_breaks' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.handoff_route_breaks
/--
info: 'Workflow.Progress.Writes.ReviewRoutes.handoff_route_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Writes.ReviewRoutes.handoff_route_refutes
/-- info: 'Workflow.Progress.Writes.moves_reviewHandler' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Writes.moves_reviewHandler
/-- info: 'Workflow.Progress.Writes.moves_roundSettle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Writes.moves_roundSettle

end Progress
end Workflow
