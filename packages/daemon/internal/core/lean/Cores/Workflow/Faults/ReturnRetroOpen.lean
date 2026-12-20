import Cores.Workflow.RetroStart

/-!
# A move back out of the merge with the retro left open: the registered writes refuse it (INFRA-6532)

Main's condition (2) of 2026-12-20 on the premise form of the engine's move (`EngineWrite.engineMove`, its last
premise): Go ends the open retro beside the merge in the transaction of a move of a task at its merge back into its
steps (`endRetroAtReturn`, `workflow/engine_transition.go:113-121` → `retro.go:803-817` at daemon-cutover 1f57adef,
`engine_transition.go:118` at #10082's head 73d2c816). The copy writes that end as its own write (`retroOpens` to
false) before the move.

The fixture: task `a` runs at its merge (place 2 of `[implementation, merge]`), waiting for nothing; its retro beside
the merge is open (place 0, the issue's generation 3, `retroOpen`). The fact returns `a` to its implementation (place 1)
and hands its start to the core.

- `premise_fails`: the move's last premise is false of the state before it: the retro of the generation is open.
- `no_write`: no registered write gives the moved state from `s0`, the retro still open: every other write keeps `a`'s
  place, or its premises are false of `s0` (the review handler and the round's settle keep the tasks, since no round
  of a task at its merge is open, `rh_tasks`, `rs_tasks`).
- `refuses`: the fact that moves `a` back with the retro open fails the registered contract (`FactActs`).
- `control`: the same fact with the retro's end written first (`ended_write`, `retroOpens` to false) meets it
  (`moved_write`: the engine's move, its last premise true).
-/

namespace Workflow.Faults.ReturnRetroOpen

open Workflow Workflow.Progress

/-- Unfold the parts of a statement that carry no `Decidable` instance, then decide. -/
local macro "kdecide" : tactic => `(tactic| (
  try unfold Rows.Contract
  try unfold Rows.ImplementsAtSteps
  try unfold OneMerge
  try unfold OwesApart
  try unfold EntriesBelow
  try unfold RunsApart
  try unfold NoHolds
  try unfold Occupants
  try unfold StartMatches
  try unfold IdsPositive
  repeat' apply And.intro
  all_goals decide +kernel))

/-! ## The fixture -/

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- Task `a` runs at its merge, place 2 of its line, waiting for nothing. -/
def mergeTask : Task :=
  { (default : Task) with id := "a", line := [implStep, mergeStep], «at» := 2, state := TaskRunning, wait := "" }

/-- `a`'s retro beside its merge, open: place 0, role `implementer`, entry 0, of the issue's generation. -/
def retroRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "a", place := 0, role := Implementer, claim := "r", entry := 0,
                             retroOpen := true }

def s0 : State :=
  { (default : State) with
    issue := "L-7", generation := 3, owner := "L-1/architect", runningAgentsKnown := true, lastEffect := 10,
    tasks := [mergeTask], openRuns := [retroRun] }

/-- `a` returned to its implementation, place 1. -/
def movedTask : Task := { mergeTask with «at» := 1 }

/-- The engine's move of `a` back, the retro still open. -/
def moved : State := { moveWrite s0 0 movedTask false with runningAgents := s0.runningAgents }

/-- The retro's end written first (`stopRetro`'s `EndRetroAfterClose`, read as no retro open). -/
def ended : State := { s0 with openRuns := [{ retroRun with retroOpen := false }] }

/-- The same move after the retro's end. -/
def movedE : State := { moveWrite ended 0 movedTask false with runningAgents := ended.runningAgents }

/-- The start of `a`'s implementation, as the engine hands it. -/
def startA : Owe :=
  { (default : Owe) with claim := "i", role := Implementer, task := "a", place := 1, phase := Implementing }

def hand : Event := NewAwaitAgent 290 startA

/-- The fact with the retro left open: the move, then the start handed. -/
def refusedActs : List Act := [.write moved, .event hand]

/-- The fact as Go runs it: the retro's end, the move, then the start handed. -/
def acts : List Act := [.write ended, .write movedE, .event hand]

/-! ## The refusal -/

/-- **The move's last premise is false of `s0`**: `a` stands at its merge, the move returns it running to place 1, and
the retro of the generation is open. -/
theorem premise_fails :
    ¬ (phaseAt (taskAt s0 0) = Merging → movedTask.state = TaskRunning → movedTask.«at» < (taskAt s0 0).«at» →
      ∀ r ∈ s0.openRuns, r.generation = s0.generation → r.retroOpen = false) := by
  decide +kernel

/-- `a`'s place, the part of a state the refusal reads. -/
def obs (z : State) : Int64 := (z.tasks.getD 0 default).«at»

theorem obs_s0 : obs s0 = 2 := by decide +kernel

theorem obs_moved : obs moved = 1 := by decide +kernel

theorem moved_task0 : moved.tasks.getD 0 default = movedTask := by decide +kernel

theorem wait_any (i : Nat) : (taskAt s0 i).wait = "" := by
  cases i with
  | zero => decide +kernel
  | succ n => show ([mergeTask].getD (n + 1) default).wait = ""; simp; rfl

theorem open_false (ti : Nat) : reviewRoundOpen (s0.tasks.getD ti default) = false := by
  cases ti with
  | zero => decide +kernel
  | succ n =>
    show reviewRoundOpen ([mergeTask].getD (n + 1) default) = false
    simp only [List.getD_cons_succ, List.getD_nil]
    decide +kernel

theorem clearHandoff_tasks (s : State) (i : Nat) : (clearHandoff s i).tasks = s.tasks := by
  unfold clearHandoff
  dsimp only
  split
  · rfl
  · split <;> rfl

theorem mWrite_tasks (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (moveWrite s i t merger).tasks = s.tasks.set i t := by
  unfold moveWrite
  dsimp only
  split
  · rw [clearHandoff_tasks]
    split <;> rfl
  · split <;> rfl

theorem seeReview_tasks (st : Stepping) (v : ReviewFact) : (seeReview st v).s.tasks = st.s.tasks := by
  unfold seeReview
  split <;> rfl

/-! The review writes over a state where no task's review round is open (`reviewRoundOpen`, `ReviewHandler.lean`):
the settle of a round reads the zero round and changes nothing, so neither write changes the tasks. The proof of the
handler follows `Writes.moves_reviewHandler` (`ProgressWrites.lean`), over the predicate `KeepsTasks`. -/

/-- `s'` holds the tasks of `s`. -/
def KeepsTasks (s s' : State) : Prop := s'.tasks = s.tasks

section
variable (s : State) (hs : ∀ ti, reviewRoundOpen (s.tasks.getD ti default) = false)
include hs

theorem settle_some (y : Stepping) (ti : Nat) (row : Row) (before : Round) (said : String) (answered : Bool)
    (ht : y.s.tasks = s.tasks) : engineSettleReview y ti row before said answered = some y := by
  have hr : engineReviewRound y.s (y.s.tasks.getD ti default) row y.«at» = default := by
    unfold engineReviewRound
    rw [ht, hs ti]
    rfl
  unfold engineSettleReview
  simp only [hr]
  rfl

theorem settle_tasks (y : Stepping) (ti : Nat) (row : Row) (before : Round) (said : String) (answered : Bool)
    (st : Stepping) (ht : y.s.tasks = s.tasks) (h : engineSettleReview y ti row before said answered = some st) :
    st.s.tasks = s.tasks := by
  rw [settle_some s hs y ti row before said answered ht] at h
  cases h
  exact ht

omit hs in
theorem keeps_refl : KeepsTasks s s := rfl

omit hs in
theorem keeps_fst_ite {c : Prop} [Decidable c] {a b : State × List Effect} (ha : KeepsTasks s a.1)
    (hb : KeepsTasks s b.1) : KeepsTasks s (if c then a else b).1 := by
  split
  · exact ha
  · exact hb

omit hs in
theorem keeps_settleMatch {o : Option Stepping} (h : ∀ st, o = some st → KeepsTasks s st.s) :
    KeepsTasks s (match o with
      | some settled => (settled.s, settled.effects)
      | none => ((s, []) : State × List Effect)).1 := by
  cases o with
  | none => rfl
  | some st => exact h st rfl

theorem keeps_settle (y : Stepping) (ti : Nat) (row : Row) (before : Round) (said : String) (answered : Bool)
    (st : Stepping) (ht : KeepsTasks s y.s) (h : engineSettleReview y ti row before said answered = some st) :
    KeepsTasks s st.s :=
  settle_tasks s hs y ti row before said answered st ht h

/-- **The review handler keeps the tasks**, whatever the review. -/
theorem rh_tasks_of (at_ : Core.Time) (v : ReviewFact) : (Workflow.reviewHandler s at_ v).1.tasks = s.tasks := by
  show KeepsTasks s (Workflow.reviewHandler s at_ v).1
  unfold Workflow.reviewHandler
  generalize taskIndex s.tasks v.task = x
  obtain ⟨ti, found⟩ := x
  generalize hb : ({ s := s, effects := [], «at» := at_ } : Stepping) = b
  have hK : KeepsTasks s b.s := by rw [← hb]; rfl
  dsimp only [Id.run, pure, bind]
  have hK2 : KeepsTasks s (seeReview b v).s := by
    show (seeReview b v).s.tasks = s.tasks
    rw [seeReview_tasks]; exact hK
  generalize seeReview b v = b2 at hK2
  generalize s.tasks.getD ti default = t
  generalize rowAt s.rows t.id (rolePlace t Reviewer) Reviewer = row0
  generalize (entryRun s.runs t.id (rolePlace t Reviewer) Reviewer).1 = en
  repeat' (first
    | with_reducible refine keeps_fst_ite s ?_ ?_
    | refine keeps_settleMatch s fun st hst => ?_)
  all_goals first
    | with_reducible exact keeps_refl s
    | with_reducible exact hK
    | with_reducible exact hK2
    | exact keeps_settle s hs _ _ _ _ _ _ _ (by first | exact hK | exact hK2) hst

/-- **The settle of a round keeps the tasks**, whatever the task named. -/
theorem rs_tasks_of (at_ : Core.Time) (task : String) (before : Round) (said : String) (answered : Bool) :
    (roundSettle s at_ task before said answered).1.tasks = s.tasks := by
  unfold roundSettle
  generalize taskIndex s.tasks task = x
  obtain ⟨ti, found⟩ := x
  dsimp only
  cases found
  · rfl
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split
    · rename_i st hst
      exact settle_tasks s hs _ _ _ _ _ _ _ rfl hst
    · rfl

end

/-- **The review handler keeps `s0`'s tasks**, whatever the review: no round of a task at its merge is open. -/
theorem rh_tasks (at_ : Core.Time) (v : ReviewFact) : (Workflow.reviewHandler s0 at_ v).1.tasks = s0.tasks :=
  rh_tasks_of s0 open_false at_ v

/-- **The settle of a round keeps `s0`'s tasks**, whatever the task named. -/
theorem rs_tasks (at_ : Core.Time) (task : String) (before : Round) (said : String) (answered : Bool) :
    (roundSettle s0 at_ task before said answered).1.tasks = s0.tasks :=
  rs_tasks_of s0 open_false at_ task before said answered

/-- **No registered write gives the moved state from `s0`**: the engine's move needs the retro's end first
(`premise_fails`); every other write keeps `a` at its merge or its premises are false of `s0`. -/
theorem no_write (s' : State) (Q R : List (String × Int64)) (h : EngineWrite s0 s' Q R) : s' ≠ moved := by
  cases h
  case engineMove i t merger ra h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11 h12 h13 h14 h15 h16 h17 =>
    intro hm
    have hl : s0.tasks.length = 1 := by decide +kernel
    have hi : i = 0 := by omega
    subst hi
    have ht : t = movedTask := by
      have := congrArg (fun z : State => z.tasks.getD 0 default) hm
      change (moveWrite s0 0 t merger).tasks.getD 0 default = moved.tasks.getD 0 default at this
      rw [mWrite_tasks, moved_task0] at this
      simpa [show s0.tasks = [mergeTask] by decide +kernel] using this
    subst ht
    exact absurd (h17 (by decide +kernel) (by decide +kernel) (by decide +kernel) retroRun (by decide +kernel)
      (by decide +kernel)) (by decide +kernel)
  case joinAnswer i head inputs blocked h1 h2 h3 =>
    exact absurd ((wait_any i).symm.trans h1) (by decide)
  case joinUnqueue i h1 h2 h3 =>
    exact absurd ((wait_any i).symm.trans h3) (by decide)
  case readyJoin i hR hV =>
    have hl : s0.tasks.length = 1 := by decide +kernel
    have hi : i = 0 := by have := hR.1; omega
    subst hi
    exact absurd hR.2.1 (by decide +kernel)
  case endTasks ts leave h1 h2 h3 =>
    intro hm
    have hts : ts = moved.tasks := congrArg State.tasks hm
    have h0 := h2 0 (by decide +kernel)
    rw [hts] at h0
    have hs := congrArg Task.state h0
    split at hs <;> exact absurd hs (by decide +kernel)
  case ancestry tasks hA =>
    intro hm
    have ht : tasks = moved.tasks := congrArg State.tasks hm
    subst ht
    exact absurd (congrArg Task.«at» (hA.2 0 (by decide +kernel)).1) (by decide +kernel)
  case replan tasks rows planRoles h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11 h12 =>
    intro hm
    have ht : tasks = moved.tasks := congrArg State.tasks hm
    subst ht
    obtain ⟨t', ht', he, -⟩ := h3 mergeTask (by decide +kernel) (by decide +kernel)
    rw [show moved.tasks = [movedTask] by decide +kernel, List.mem_singleton] at ht'
    subst ht'
    exact absurd (congrArg Task.«at» he) (by decide +kernel)
  case runStarted tasks h1 h2 h3 h4 h5 =>
    intro hm
    have ha := congrArg State.attests hm
    change true = moved.attests at ha
    exact absurd ha (by decide +kernel)
  case reviewHandler at_ v h1 h2 h3 =>
    intro hm
    have h := congrArg State.tasks hm
    rw [rh_tasks] at h
    exact absurd h (by decide +kernel)
  case roundSettle at_ task before said answered h1 h2 h3 =>
    intro hm
    have h := congrArg State.tasks hm
    rw [rs_tasks] at h
    exact absurd h (by decide +kernel)
  all_goals first
    | (intro hm
       have h := congrArg obs hm
       change obs s0 = obs moved at h
       rw [obs_s0, obs_moved] at h
       exact absurd h (by decide))
    | exact absurd ‹s0.attests = true› (by decide +kernel)
    | exact absurd ‹VersionRules.verifying s0 = true› (by decide +kernel)
    | exact absurd ‹s0.outOfWorkflow = true› (by decide +kernel)
    | (intro hm
       subst hm
       exact absurd (show moved.generation = s0.generation by decide +kernel) ‹moved.generation ≠ s0.generation›)
    | (intro hm
       subst hm
       exact absurd (congrArg Task.«at» ((‹GitHubWrite s0 moved›).2.2.2.1 0 (by decide +kernel)).1)
         (by decide +kernel))
    | (intro hm
       subst hm
       rcases (‹∀ k, k < s0.tasks.length → TaskPullCleared (taskAt s0 k) (taskAt moved k)›) 0 (by decide +kernel)
         with he | ⟨-, he⟩ <;> exact absurd (congrArg Task.«at» he) (by decide +kernel))

/-- **The fact that returns `a` from its merge with the retro open fails the registered contract.** -/
theorem refuses : ¬ FactActs step 300 [] [] s0 [] refusedActs := by
  rintro ⟨-, Q, R, hW, -⟩
  exact no_write moved Q R hW rfl

/-! ## The control: the retro's end first -/

/-- The retro's end, the registered write `retroOpens`: only the retro's run flips, of generation 3. -/
theorem ended_write : EngineWrite s0 ended [] [] :=
  EngineWrite.retroOpens s0 3 false ended.openRuns (by decide +kernel) (by decide +kernel)

/-- The move after it, the registered `engineMove`: its last premise holds, no retro of the generation open. -/
theorem moved_write :
    EngineWrite ended movedE [("a", 1)] [] := by
  have h := EngineWrite.engineMove ended 0 movedTask false ended.runningAgents (by decide +kernel) (by decide +kernel)
    (Or.inl rfl) (Or.inl rfl) (Or.inl (by decide +kernel)) (fun h => absurd h (by decide +kernel))
    (fun h => absurd h (by decide +kernel)) (fun h => absurd h (by decide +kernel))
    (fun h => absurd h (by decide +kernel)) (by decide +kernel)
    (Or.inr (Or.inl ⟨rfl, rfl, by decide +kernel⟩)) (fun h => absurd h (by decide)) (Or.inl rfl)
    (fun _ => Or.inl rfl) (by decide +kernel) (fun h => absurd h (by decide +kernel)) (by decide +kernel)
  have hq : (if movedTask.state = TaskRunning ∧ ¬ (phaseAt movedTask = Merging ∧
      ended.pullRequest.state = PullRequestMerged ∧ ended.pullRequest.mergedIntoIssueBase = true)
      then [(movedTask.id, movedTask.«at»)] else []) = [("a", 1)] := by decide +kernel
  have hr : (if isDone movedTask = true then [((taskAt ended 0).id, (taskAt ended 0).«at»)] else []) = [] := by
    decide +kernel
  rw [hq, hr] at h
  exact h

theorem hand_ok (s : State) (h : StartMatches s startA) : EventOK s hand := by
  refine ⟨fun _ => h, ?_, ?_, ?_, ?_, ?_, ?_⟩
  all_goals intro hk
  all_goals simp [hand, NewAwaitAgent, EventAwaitAgent, EventDelivered, EventReport, EventPullRequest] at hk

/-- **The control**: with the retro's end written first, the same move meets the registered contract. -/
theorem control : FactActs step 300 [] [] s0 [] acts := by
  refine ⟨trivial, [], [], ended_write, ?_, ?_, ?_, trivial, [("a", 1)], [], moved_write, ?_, ?_, ?_, trivial,
    hand_ok _ ?_, ?_, ?_, ?_, ?_, ?_, rfl, trivial⟩
  all_goals (repeat' apply And.intro)
  all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

/-- info: 'Workflow.Faults.ReturnRetroOpen.premise_fails' depends on axioms: [propext] -/
#guard_msgs in #print axioms premise_fails
/-- info: 'Workflow.Faults.ReturnRetroOpen.no_write' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_write
/-- info: 'Workflow.Faults.ReturnRetroOpen.refuses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refuses
/-- info: 'Workflow.Faults.ReturnRetroOpen.ended_write' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ended_write
/-- info: 'Workflow.Faults.ReturnRetroOpen.moved_write' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moved_write
/-- info: 'Workflow.Faults.ReturnRetroOpen.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ReturnRetroOpen
