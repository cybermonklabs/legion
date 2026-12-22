import Cores.Workflow.Rows.Inputs
import Cores.Workflow.Rows.OpenSpec

/-!
# Entering a task, by its cause, and the return of an input, exactly

`enter_exact`: entering a task written at its index, moved back, at a step place that is neither its acceptance,
its retro nor its merge, by the cause that answers first: the wait on open children (`ChildrenHold`), the wait for a
busy agent (`Busy`), or the owed task. In every case the step adds one start of the task and none of another, that
start carries the spec of the rule, and every other task is unchanged. `ChildrenHold` and `Busy` state doc.go's
rules; `childrenHold_iff` and `busy_iff` prove them the copy's `childrenHold` and `agentBusy`. `returnInput_exact`
states one input's return as that entry of the input, its count raised and its round counted, its start marked with
why it failed; `returnInputs_exact` lifts it over `returnInputs` for distinct ids.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-! ## The causes, in doc.go's words -/

/-- doc.go 647: one of planning, implementing, testing, reviewing, step and accepting. -/
def HoldingPhase (p : Phase) : Prop :=
  p = Planning ∨ p = Implementing ∨ p = Testing ∨ p = Reviewing ∨ p = StepPhase ∨ p = Accepting

/-- doc.go 636-650, the second case of a move that holds the start of its place: `from` and the place's phase are
each one of planning, implementing, testing, reviewing, step and accepting (647-648); PullRequest has not merged as
the issue's own, merged and not MergedIntoIssueBase (648-649); ChildrenWait holds no start, its Start "" (649, 163);
Tasks holds one task (649); OpenChildren is not empty (649-650). `from` is the phase `t` stood at (636-637), the phase
of the move's phase-finished notice. -/
def ChildrenHold (s : State) (t : Task) («from» : Phase) : Prop :=
  HoldingPhase «from» ∧ HoldingPhase (stepAt t t.«at»).1.phase ∧
    ¬(s.pullRequest.state = PullRequestMerged ∧ s.pullRequest.mergedIntoIssueBase = false) ∧
    s.childrenWait.start = "" ∧ s.tasks.length = 1 ∧ s.openChildren ≠ []

/-- doc.go 84-85: the agents a step runs under, under `claim`: the plan's logical agent, and the agent of the claim
that runs it; where the step names no claim agent, the claim itself (no doc.go words; the copy's `agentOfStep`). -/
def agentOn (step : LineStep) (claim : String) : AgentIdentity :=
  { planned := step.agent, claim := if step.claimAgent = "" then claim else step.claimAgent }

/-- doc.go 603: `a` and `b` are either the same logical agent or the same claim agent; an empty agent is the same as
none (no doc.go words; the copy's `agentsMatch`). -/
def OneAgent (a b : AgentIdentity) : Prop :=
  a.planned ≠ "" ∧ a.planned = b.planned ∨ a.claim ≠ "" ∧ a.claim = b.claim

/-- The task with id `id`: the first one in `s.tasks`. -/
def firstWithId (s : State) (id : String) : Option Task := s.tasks.find? (·.id == id)

/-- `t` still waits for an agent at `place`, in a state that keeps a held start. -/
def WaitKept (t : Task) (place : Int64) : Prop :=
  t.wait = WaitAgent ∧ t.«at» = place ∧
    (t.state = TaskRunning ∨ t.state = TaskAwaitingChildren ∨ t.state = TaskHeldForChildren ∨ t.state = TaskHeld)

/-- `t`'s step at `w`'s place still wants `w`: its role and claim, and for a held start the agents and the start
`w` records. -/
def WaitWanted (s : State) (t : Task) (w : AgentWaiter) : Prop :=
  (stepAt t w.place).2 = true ∧ (stepAt t w.place).1.role = w.role ∧ claimOf s t w.place = w.claim ∧
    (w.episode ≠ 0 → w.agent = (agentOn (stepAt t w.place).1 w.claim).planned ∧
      w.claimAgent = (agentOn (stepAt t w.place).1 w.claim).claim ∧ w.start.task = w.task ∧
      w.start.place = w.place ∧ w.start.role = w.role ∧ w.start.claim = w.claim ∧
      w.start.phase = (stepAt t w.place).1.phase)

/-- doc.go 382-383 and 390-392: the held start `w` is still valid in `s`: of the current generation (a prior one moots
it by RunEnd), and the task with its id neither removed, nor superseded at its place, nor changed in its claim. A wait
of a member of a group of joined steps (R25) is not superseded while that member stands and the group has not taken
its report. Its task waits for nothing and stands at its group's first member. The exact conditions
(`WaitKept`, `WaitWanted`) have no doc.go words; `waitStale_eq` proves them the copy's `invalidAgentWait`. -/
def WaitValid (s : State) (w : AgentWaiter) : Prop :=
  w.generation = s.generation ∧ ∃ t, firstWithId s w.task = some t ∧
    tookReport t w.place = false ∧ (WaitKept t w.place ∨ memberStanding t w.place = true) ∧ WaitWanted s t w

/-- The place whose step `u` runs: its own, or, for a task held for its children at the merge outside its owner's
retro, its last implementing place (no doc.go words; doc.go 115-116 says only that a caller without RunningAgents
derives the reservations from Tasks). -/
def runAt (u : Task) : Int64 :=
  if (stepAt u u.«at»).2 = true ∧ u.state = TaskHeldForChildren ∧ (stepAt u u.«at»).1.phase = Merging ∧
      u.ownersRetro = false then lastImplementation u
  else u.«at»

/-- doc.go 602-603 and 112-116: a task other than `except` runs under the agent `a`: one of RunningAgents, where `s`
knows them, its start not held by children; else, derived from Tasks, a task running, held or held for its
children, waiting for nothing and not held by its children, at a step that is neither the owner's nor the merge. -/
def RunsAs (s : State) (except : String) (a : AgentIdentity) : Prop :=
  if s.runningAgentsKnown = true then
    ∃ o ∈ s.runningAgents, o.task ≠ except ∧ o.childrenHeld = false ∧ OneAgent a ⟨o.agent, o.claimAgent⟩
  else
    ∃ u ∈ s.tasks, (stepAt u (runAt u)).2 = true ∧ u.id ≠ except ∧
      (u.state = TaskRunning ∨ u.state = TaskHeld ∨ u.state = TaskHeldForChildren) ∧ u.wait = "" ∧
      u.agentHeldByChildren = false ∧ (stepAt u (runAt u)).1.owner = false ∧
      (stepAt u (runAt u)).1.phase ≠ Merging ∧
      OneAgent a (agentOn (stepAt u (runAt u)).1 (claimOf s u (runAt u)))

/-- doc.go 604 and 106-111, 385-386: a task other than `except` already waits for the agent `a`: where `s` knows
its running agents, a held start of AgentWaiters of the current generation, not held by children and still valid;
else, derived from Tasks, a running task whose Wait is "agent", not held by its children. -/
def WaitsAs (s : State) (except : String) (a : AgentIdentity) : Prop :=
  if s.runningAgentsKnown = true then
    ∃ w ∈ s.agentWaiters, w.task ≠ except ∧ w.generation = s.generation ∧ w.childrenHeld = false ∧
      WaitValid s w ∧ OneAgent a ⟨w.agent, w.claimAgent⟩
  else
    ∃ u ∈ s.tasks, u.id ≠ except ∧ (stepAt u u.«at»).2 = true ∧ u.state = TaskRunning ∧ u.wait = WaitAgent ∧
      u.agentHeldByChildren = false ∧ OneAgent a (agentOn (stepAt u u.«at»).1 (claimOf s u u.«at»))

/-- doc.go 602-604: the agent of the claim of `t`'s step is busy: the step, a step place (602, 90), is not the owner's
(602) and not the merge (602), of a task of a plan (602; 91: its ID is not ""), and names a claim (no doc.go words);
and another task runs under either the same logical agent or the same claim agent (602-603, `RunsAs`), or already
waits for one (604, `WaitsAs`). -/
def Busy (s : State) (t : Task) : Prop :=
  t.id ≠ "" ∧ (stepAt t t.«at»).1.claim ≠ "" ∧ (stepAt t t.«at»).1.phase ≠ Merging ∧
    (stepAt t t.«at»).1.owner = false ∧
    (RunsAs s t.id (agentOn (stepAt t t.«at»).1 (stepAt t t.«at»).1.claim) ∨
      WaitsAs s t.id (agentOn (stepAt t t.«at»).1 (stepAt t t.«at»).1.claim))

/-- doc.go 605-606, 619-620: the move's phase-finished notice `ended` follows, where the move has one. -/
def EndedTail (ended : Notice) (tail : List Effect) : Prop :=
  ended.kind = "" ∧ tail = [] ∨ ended.kind ≠ "" ∧ ∃ n, tail = [n] ∧ n.kind = EffectNotice ∧ n.notice = ended

/-- A withdrawal an entry of `t` at the step `step` may emit from `st` (doc.go 311-312, the moot), and no other:

* the moot of a task Owed holds for `t`'s place and `step`'s role, by EntrySuperseded (doc.go 617-618 and 393-394:
  every task still owed for that place and role is mooted as entry superseded), Kind "step", Subject
  "<issue>/<task>/<place>/<role>/<entry>" of its run and Episode its effect (doc.go 302-303, 104-105);
* the moot of a held start AgentWaiters holds for `t`, one with an Episode (doc.go 109, 396: its earlier waits
  withdrawn), Kind "start", Subject "<issue>/<task>/<place>/<role>/agent-wait" and Episode its Episode (doc.go
  304-305), by EntrySuperseded, or by RunEnd where its Generation is not `st`'s (doc.go 383: a prior generation moots
  it by RunEnd).

Every other field of the effect is its zero value. -/
def MootOf (st : Stepping) (t : Task) (step : LineStep) (x : Effect) : Prop :=
  (∃ o ∈ st.s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = step.role ∧
    x = { (default : Effect) with
      id := x.id, kind := EffectMoot,
      moot := { kind := ObligationStep,
                subject := st.s.issue ++ "/" ++ o.task ++ "/" ++ toString o.place ++ "/" ++ o.role ++ "/" ++
                  toString o.entry,
                episode := o.effect, by_ := Core.EntrySuperseded } }) ∨
  (∃ w ∈ st.s.agentWaiters, w.task = t.id ∧ w.episode ≠ 0 ∧
    x = { (default : Effect) with
      id := x.id, kind := EffectMoot,
      moot := { kind := "start",
                subject := st.s.issue ++ "/" ++ w.task ++ "/" ++ toString w.place ++ "/" ++ w.role ++ "/agent-wait",
                episode := w.episode,
                by_ := if w.generation = st.s.generation then Core.EntrySuperseded else Core.RunEnd } })

instance (st : Stepping) (t : Task) (step : LineStep) (x : Effect) : Decidable (MootOf st t step x) := by
  unfold MootOf; infer_instance

/-- The state contract on effect ids: every held start's Episode is at most LastEffect, the last id the subject
minted. It holds of every state the runner gives the core:

* a core-owned held start's Episode is the id of its `await_agent` effect, and the runner keeps that effect until its
  Close or Moot (doc.go 109-111), so the id stays among the ids the runner keeps in `core_effects`; a legacy start's
  Episode is 0;
* `TestAReloadsMintedIsNeverBelowTheHighestCommittedId` (`corerun/workflowcore/minted_test.go:10-34`) checks that a
  reload's minted id, State.LastEffect, is never below the highest effect id a committed store references: the ids
  kept in `core_effects`, and the episodes the obligation table and points hold; its planted fault lowers the loaded
  minted id and it then fails;
* `mintedInOrder` (`corerun/apply.go`: defined at 448-465 and called at 390-392 on every step at `b833e401`, the tip of
  `infra-3570/cutover-no-stop`; at 437-454 and 378-381 at `03e0ee33` and on this branch) refuses a step whose effect
  ids do not rise from the id the subject minted before it, or whose next state's last minted id is below one it
  emitted.

The statements that use it take, beside it, the Int64 bound of the ids they mint, as `AwaitAgentRepeat.lean` does:
for one entry, `0 ≤ LastEffect` and LastEffect plus the owed tasks plus the held starts below the largest Int64; for
the returns of a list of inputs, room for every return (`ReturnsBound`). -/
def IdsBelow (st : Stepping) : Prop := ∀ w ∈ st.s.agentWaiters, w.episode ≤ st.s.lastEffect

/-- The held starts of the task `x` have episodes at or below the last id: what a new held start of `x` needs to be put
beside them, the agent queue's order comparing Since, task and episode. -/
def IdsBelowOf (st : Stepping) (x : String) : Prop := ∀ w ∈ st.s.agentWaiters, w.task = x → w.episode ≤ st.s.lastEffect

theorem IdsBelow.of {st : Stepping} (h : IdsBelow st) (x : String) : IdsBelowOf st x := fun w hw _ => h w hw

/-- doc.go 650-652: the reason of the wait on open children: the reason of the notice the move would have told
(`replaced`) where it has one, else the review's approval or request for changes where the move left reviewing, else
the completion of `from` by the role it left, and the open children, each with the Status that holds it. -/
def childrenReason (issue : String) («from» : Phase) (role : String) (movedBack : Bool) («open» : List OpenChild)
    (replaced : String := "") : String :=
  (if replaced ≠ "" then replaced
    else if «from» = Reviewing then (if movedBack then "a review asked for changes" else "a review approved the head")
    else "the " ++ role ++ " completed " ++ «from») ++
    ", while these Dispatch children of " ++ issue ++ " were open: " ++
    ", ".intercalate («open».map fun child => child.key ++ " (" ++ child.status ++ ")")

/-! ## Each cause is the copy's reading -/

namespace EnterExact

instance (a b : AgentIdentity) : Decidable (OneAgent a b) := by unfold OneAgent; infer_instance

theorem agentOn_eq (step : LineStep) (claim : String) : agentOn step claim = agentOfStep step claim := by
  unfold agentOn agentOfStep
  by_cases h : step.claimAgent = "" <;> simp [h]

theorem oneAgent_iff (a b : AgentIdentity) : OneAgent a b ↔ agentsMatch a b = true := by
  unfold OneAgent agentsMatch
  simp [bne_iff_ne]

theorem holdingPhase_iff (p : Phase) : HoldingPhase p ↔ openChildHolds p = true := by
  unfold HoldingPhase openChildHolds
  simp [beq_iff_eq, or_assoc]

theorem childrenHold_iff (st : Stepping) (t : Task) («from» : Phase) (hl : 0 < st.s.tasks.length) :
    ChildrenHold st.s t «from» ↔ childrenHold st t «from» = true := by
  unfold ChildrenHold childrenHold
  simp only [holdingPhase_iff, Bool.and_eq_true, decide_eq_true_eq, Bool.not_eq_true', beq_iff_eq,
    Bool.and_eq_false_imp]
  constructor
  · rintro ⟨h1, h2, h3, h4, h5, h6⟩
    refine ⟨⟨⟨⟨⟨?_, h1⟩, h2⟩, ?_⟩, h4⟩, by omega⟩
    · cases h : st.s.openChildren with
      | nil => exact absurd h h6
      | cons _ _ => simp
    · intro hm
      by_cases hb : st.s.pullRequest.mergedIntoIssueBase = false
      · exact absurd ⟨hm, hb⟩ h3
      · simpa using hb
  · rintro ⟨⟨⟨⟨⟨h6, h1⟩, h2⟩, h3⟩, h4⟩, h5⟩
    refine ⟨h1, h2, fun ⟨hm, hb⟩ => ?_, h4, by omega, fun h => by simp [h] at h6⟩
    have := h3 hm
    rw [hb] at this
    exact absurd this (by decide)

instance (t : Task) (place : Int64) : Decidable (WaitKept t place) := by unfold WaitKept; infer_instance

instance (s : State) (t : Task) (w : AgentWaiter) : Decidable (WaitWanted s t w) := by
  unfold WaitWanted; infer_instance

/-- The withdrawal a held start that is not valid is stale by, `""` where it is valid. -/
def waitStale (s : State) (w : AgentWaiter) : Core.Withdrawal :=
  if w.generation ≠ s.generation then Core.RunEnd
  else match firstWithId s w.task with
    | none => Core.TaskWithdrawn
    | some t =>
      if tookReport t w.place = true ∨ ¬ (WaitKept t w.place ∨ memberStanding t w.place = true) then
        Core.EntrySuperseded
      else if ¬ WaitWanted s t w then Core.NoLongerWanted
      else ""

theorem waitValid_stale (s : State) (w : AgentWaiter) : WaitValid s w ↔ waitStale s w = "" := by
  unfold WaitValid waitStale
  by_cases hg : w.generation = s.generation
  · simp only [hg, ne_eq, not_true_eq_false, ↓reduceIte, true_and]
    cases firstWithId s w.task with
    | none => simp [Core.TaskWithdrawn]
    | some t =>
      by_cases ht : tookReport t w.place = true
      · simp [ht, Core.EntrySuperseded]
      have hTaken := Bool.eq_false_iff.mpr ht
      by_cases hk : WaitKept t w.place ∨ memberStanding t w.place = true
      · by_cases hw : WaitWanted s t w
        · rcases hk with hk | hk <;> simp [hTaken, hk, hw]
        · rcases hk with hk | hk <;> simp [hTaken, hk, hw, Core.NoLongerWanted]
      · have hk1 : ¬ WaitKept t w.place := fun h => hk (Or.inl h)
        have hk2 : memberStanding t w.place = false := by simpa using fun h => hk (Or.inr h)
        simp [hTaken, hk1, hk2, Core.EntrySuperseded]
  · simp [hg, Core.RunEnd]

theorem findIdx_loop (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  | [], k => rfl
  | a :: l, k => by
    rw [List.forIn_cons]
    by_cases ha : (a.id == id) = true
    · simp [ha, List.findIdx?_cons]
    · have := findIdx_loop id l (k + 1)
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this ⊢
      simp only [List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      refine this.trans ?_
      congr 1
      funext j
      simp only [Function.comp, Prod.mk.injEq, and_true]
      omega

theorem find?_findIdx? (id : String) : ∀ l : List Task,
    l.find? (·.id == id) = (l.findIdx? (fun t => t.id == id)).map (fun j => l.getD j default)
  | [] => rfl
  | a :: l => by
    by_cases ha : (a.id == id) = true
    · simp [List.findIdx?_cons, ha]
    · simp only [List.find?_cons, List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      rw [find?_findIdx? id l]
      congr 1

theorem forIn_any {α : Type} (c : α → Bool) (r : Bool) : ∀ l : List α,
    (forIn (m := Id) l ((none : Option Bool), ()) fun a _ =>
      if c a = true then pure (ForInStep.done (some r, ())) else pure (ForInStep.yield (none, ()))) =
      if l.any c = true then (some r, ()) else (none, ())
  | [] => rfl
  | a :: l => by
    rw [List.forIn_cons]
    by_cases h : c a = true
    · simp [h]; rfl
    · simp only [h, Bool.false_eq_true, ↓reduceIte, pure_bind, List.any_cons, Bool.false_or]
      exact forIn_any c r l

theorem forIn_congr {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a b, f a b = g a b) : forIn l init f = forIn l init g := by
  have hfg : f = g := funext fun a => funext fun b => h a b
  rw [hfg]

theorem firstWithId_eq (s : State) (id : String) :
    firstWithId s id = if (taskIndex s.tasks id).2 = true then some (s.tasks.getD (taskIndex s.tasks id).1 default)
      else none := by
  have h := findIdx_loop id s.tasks 0
  have hi : taskIndex s.tasks id = match s.tasks.findIdx? (fun t => t.id == id) with
      | some j => (j, true)
      | none => (0, false) := by
    unfold taskIndex
    simp only [Id.run_bind] at h ⊢
    rw [h]
    cases s.tasks.findIdx? (fun t => t.id == id) <;> simp
  unfold firstWithId
  rw [find?_findIdx?, hi]
  cases s.tasks.findIdx? (fun t => t.id == id) <;> simp

/-- The copy's `invalidAgentWait` answers `""` exactly where the held start is valid. -/
theorem waitStale_eq (s : State) (w : AgentWaiter) : waitStale s w = invalidAgentWait s w := by
  unfold waitStale invalidAgentWait invalidAgentWaitAt
  simp only [Id.run, firstWithId_eq]
  generalize taskIndex s.tasks w.task = p
  rcases p with ⟨ti, found⟩
  generalize s.tasks.getD ti default = t
  simp only [beq_iff_eq, bne_iff_ne, Bool.or_eq_true, Bool.and_eq_true, ne_eq, pure, Bool.not_eq_eq_eq_not,
    Bool.not_true, agentOn_eq]
  by_cases hg : w.generation = s.generation
  · cases found
    · simp [hg]
    · by_cases hTaken : tookReport t w.place = true
      · simp [hg, hTaken]
      have hUntaken := Bool.eq_false_iff.mpr hTaken
      simp only [hg, hTaken, hUntaken, Bool.false_eq_true, Bool.false_or, false_or, not_true_eq_false, ↓reduceIte]
      by_cases hm : memberStanding t w.place = true
      · -- A member's own wait (R25): the copy's place test passes for a standing member, as the rule's does.
        have hst : t.state = TaskRunning ∨ t.state = TaskHeld := by
          have h := hm
          unfold memberStanding at h
          simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at h
          exact h.1.1.1
        have hs : ¬ (((¬t.state = TaskRunning ∧ ¬t.state = TaskAwaitingChildren) ∧ ¬t.state = TaskHeldForChildren) ∧
            ¬t.state = TaskHeld) := by
          rcases hst with h | h <;> simp [h]
        simp only [hg, hm, hs, eq_self_iff_true, or_true, not_true_eq_false, ↓reduceIte, Bool.true_eq_false,
          Bool.false_eq_true, false_and, not_false_eq_true]
        by_cases hw : WaitWanted s t w
        · obtain ⟨hw1, hw2, hw3, hw4⟩ := hw
          simp only [agentOn_eq] at hw4
          simp only [hw1, hw2, hw3, WaitWanted, ne_eq, not_true_eq_false, ↓reduceIte, not_false_eq_true, true_and,
            and_self, or_self, Bool.true_eq_false, false_or, or_false, agentOn_eq]
          by_cases he : w.episode = 0
          · simp [he]
          · obtain ⟨a1, a2, a3, a4, a5, a6, a7⟩ := hw4 he
            simp [he, a1, a2, a3, a4, a5, a6, a7]
        · simp only [hw, not_false_eq_true, ↓reduceIte]
          unfold WaitWanted at hw
          simp only [agentOn_eq] at hw
          by_cases hA : (stepAt t w.place).snd = true
          · by_cases hB : (stepAt t w.place).fst.role = w.role
            · by_cases hC : claimOf s t w.place = w.claim
              · by_cases he : w.episode = 0
                · exact absurd ⟨hA, hB, hC, fun h => absurd he h⟩ hw
                · have hn := fun h => hw ⟨hA, hB, hC, fun _ => h⟩
                  simp only [hA, hB, hC, he, Bool.true_eq_false, not_true_eq_false, or_self, ↓reduceIte,
                    not_false_eq_true]
                  split
                  · rfl
                  · rename_i hx
                    simp only [not_or, Classical.not_not] at hx
                    exact absurd ⟨hx.1.1.1.1.1.1, hx.1.1.1.1.1.2, hx.1.1.1.1.2, hx.1.1.1.2, hx.1.1.2, hx.1.2,
                      hx.2⟩ hn
              · simp [hC]
            · simp [hB]
          · simp [hA]
      have hm' : memberStanding t w.place = false := by simpa using hm
      simp only [hm, hm', Bool.false_eq_true, or_false, eq_self_iff_true, true_and]
      by_cases hk : WaitKept t w.place
      · obtain ⟨hk1, hk2, hk3⟩ := hk
        have hs : ¬ (((¬t.state = TaskRunning ∧ ¬t.state = TaskAwaitingChildren) ∧ ¬t.state = TaskHeldForChildren) ∧
            ¬t.state = TaskHeld) := by
          rcases hk3 with h | h | h | h <;> simp [h]
        by_cases hw : WaitWanted s t w
        · obtain ⟨hw1, hw2, hw3, hw4⟩ := hw
          simp only [agentOn_eq] at hw4
          simp only [hg, hm, hk1, hk2, hk3, hs, hw1, hw2, hw3, WaitKept, WaitWanted, ne_eq, not_true_eq_false,
            ↓reduceIte, not_false_eq_true, true_and, and_self, or_self, Bool.true_eq_false, Bool.false_eq_true,
            true_or, false_or, or_false, agentOn_eq]
          by_cases he : w.episode = 0
          · simp [he, hm]
          · obtain ⟨a1, a2, a3, a4, a5, a6, a7⟩ := hw4 he
            simp [he, hm, a1, a2, a3, a4, a5, a6, a7]
        · have hkk : WaitKept t w.place := ⟨hk1, hk2, hk3⟩
          simp only [hg, hm, hkk, hw, hk1, hk2, hs, ne_eq, not_true_eq_false, ↓reduceIte, not_false_eq_true,
            Bool.true_eq_false, Bool.false_eq_true, not_true, true_or, or_self, false_or, or_false]
          unfold WaitWanted at hw
          simp only [agentOn_eq] at hw
          by_cases hA : (stepAt t w.place).snd = true
          · by_cases hB : (stepAt t w.place).fst.role = w.role
            · by_cases hC : claimOf s t w.place = w.claim
              · by_cases he : w.episode = 0
                · exact absurd ⟨hA, hB, hC, fun h => absurd he h⟩ hw
                · have hn := fun h => hw ⟨hA, hB, hC, fun _ => h⟩
                  simp only [hA, hB, hC, he, Bool.true_eq_false, not_true_eq_false, or_self, ↓reduceIte,
                    not_false_eq_true]
                  split
                  · rfl
                  · rename_i hx
                    simp only [not_or, Classical.not_not] at hx
                    exact absurd ⟨hx.1.1.1.1.1.1, hx.1.1.1.1.1.2, hx.1.1.1.1.2, hx.1.1.1.2, hx.1.1.2, hx.1.2,
                      hx.2⟩ hn
              · simp [hC]
            · simp [hB]
          · simp [hA]
      · have hkk := hk
        simp only [hg, hm, hkk, ne_eq, not_true_eq_false, ↓reduceIte, not_false_eq_true, or_false]
        unfold WaitKept at hk
        by_cases hw1 : t.wait = WaitAgent
        · by_cases ha : t.«at» = w.place
          · have hs : ¬ (t.state = TaskRunning ∨ t.state = TaskAwaitingChildren ∨ t.state = TaskHeldForChildren ∨
                t.state = TaskHeld) := fun h => hk ⟨hw1, ha, h⟩
            simp only [not_or] at hs
            simp [hw1, ha, hs, hm]
          · simp [ha, hm]
        · simp [hw1, hm]
  · simp [hg]

namespace StaleMember

/-- Task `a`: an implementation at 1, then a tester at 2 and a reviewer at 3 joined to it. `a` runs at its group's
first member, 2, and waits for nothing. -/
def memberTask : Task :=
  { (default : Task) with
    id := "a", «at» := 2, state := TaskRunning,
    line := [{ (default : LineStep) with phase := Implementing, role := Implementer, claim := "i" },
      { (default : LineStep) with phase := Testing, role := Tester, claim := "t" },
      { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", together := true }] }

def memberState : State := { (default : State) with issue := "LEG-7", generation := 1, tasks := [memberTask] }

/-- The reviewer's wait at its own place 3, which no held start holds yet. -/
def memberWait : AgentWaiter :=
  { (default : AgentWaiter) with task := "a", place := 3, role := Reviewer, claim := "v", generation := 1 }

/-- The control: the same task's wait at place 1, the implementation, no member of `a`'s group. -/
def otherWait : AgentWaiter := { memberWait with place := 1, role := Implementer, claim := "i" }

/-- The member branch of `WaitValid` and `waitStale` on a concrete state: the reviewer's wait is valid while its member
stands, as the copy's `invalidAgentWait` reads it, where the rule without that branch (`WaitKept` alone: the task waits
for its agent at the wait's place) read it superseded. The control: a wait of the same task at a place no member stands
at is still superseded, by both. -/
theorem waitStale_member :
    memberStanding memberTask 3 = true ∧ ¬ WaitKept memberTask 3 ∧
      invalidAgentWait memberState memberWait = "" ∧ waitStale memberState memberWait = "" ∧
      memberStanding memberTask 1 = false ∧ ¬ WaitKept memberTask 1 ∧
      invalidAgentWait memberState otherWait = Core.EntrySuperseded ∧
      waitStale memberState otherWait = Core.EntrySuperseded := by
  decide +kernel

end StaleMember

/-- info: 'Workflow.Rows.EnterExact.waitStale_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitStale_eq

/--
info: 'Workflow.Rows.EnterExact.StaleMember.waitStale_member' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms StaleMember.waitStale_member

theorem skip_or_done {β : Type} (k m : Bool) (y d : β) :
    (if k = true then pure (ForInStep.yield y) else if m = true then pure (ForInStep.done d)
      else pure (ForInStep.yield y) : Id (ForInStep β)) =
      if (!k && m) = true then pure (ForInStep.done d) else pure (ForInStep.yield y) := by
  cases k <;> cases m <;> rfl

/-- The running rule is the copy's `agentRunning`. -/
theorem runsAs_iff (s : State) (except : String) (a : AgentIdentity) :
    RunsAs s except a ↔ agentRunning s except a = true := by
  unfold RunsAs agentRunning
  simp only [agentOn_eq]
  by_cases hk : s.runningAgentsKnown = true
  · simp only [hk, ↓reduceIte, Id.run_bind]
    rw [forIn_any]
    by_cases hany : (s.runningAgents.any fun o =>
        o.task != except && !o.childrenHeld && agentsMatch a { planned := o.agent, claim := o.claimAgent }) = true
    · simp only [hany, ↓reduceIte]
      simp only [List.any_eq_true, Bool.and_eq_true, bne_iff_ne, Bool.not_eq_true'] at hany
      obtain ⟨o, ho, ⟨h1, h2⟩, h3⟩ := hany
      exact iff_of_true ⟨o, ho, h1, h2, (oneAgent_iff _ _).2 h3⟩ rfl
    · simp only [hany, Bool.false_eq_true, ↓reduceIte]
      refine iff_of_false ?_ (by intro h; cases h)
      rintro ⟨o, ho, h1, h2, h3⟩
      exact hany (List.any_eq_true.2 ⟨o, ho, by simp [h1, h2, (oneAgent_iff _ _).1 h3]⟩)
  · have hk' : s.runningAgentsKnown = false := by simpa using hk
    simp only [hk', Bool.false_eq_true, ↓reduceIte, Id.run_bind]
    let P := fun u : Task => (stepAt u (runAt u)).2 = true ∧ u.id ≠ except ∧
      (u.state = TaskRunning ∨ u.state = TaskHeld ∨ u.state = TaskHeldForChildren) ∧ u.wait = "" ∧
      u.agentHeldByChildren = false ∧ (stepAt u (runAt u)).1.owner = false ∧
      (stepAt u (runAt u)).1.phase ≠ Merging ∧
      OneAgent a (agentOfStep (stepAt u (runAt u)).1 (claimOf s u (runAt u)))
    rw [forIn_congr _ _ (g := fun u _ => if decide (P u) = true then pure (ForInStep.done (some true, ()))
      else pure (ForInStep.yield (none, ()))) ?_, forIn_any]
    · by_cases hany : (s.tasks.any fun u => decide (P u)) = true
      · simp only [hany, ↓reduceIte]
        obtain ⟨u, hu, hp⟩ := List.any_eq_true.1 hany
        exact iff_of_true ⟨u, hu, of_decide_eq_true hp⟩ rfl
      · simp only [hany, Bool.false_eq_true, ↓reduceIte]
        refine iff_of_false ?_ (by intro h; cases h)
        rintro ⟨u, hu, hp⟩
        exact hany (List.any_eq_true.2 ⟨u, hu, decide_eq_true hp⟩)
    · intro u b
      by_cases hm : ((stepAt u u.«at»).snd && u.state == TaskHeldForChildren &&
          (stepAt u u.«at»).fst.phase == Merging && !u.ownersRetro) = true
      · have hr : runAt u = lastImplementation u := by
          unfold runAt
          simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at hm
          simp [hm]
        simp only [hm, ↓reduceIte, P, hr]
        rw [skip_or_done]
        split <;> split <;> first | rfl | (exfalso; simp_all [oneAgent_iff, bne_iff_ne]; done)
      · have hr : runAt u = u.«at» := by
          unfold runAt
          rw [ite_eq_right]
          rintro ⟨h1, h2, h3, h4⟩
          exact hm (by simp [h1, h2, h3, h4])
        simp only [hm, Bool.false_eq_true, ↓reduceIte, P, hr]
        rw [skip_or_done]
        split <;> split <;> first | rfl | (exfalso; simp_all [oneAgent_iff, bne_iff_ne]; done)

/-- The busy rule is the copy's `agentBusy`, asked of `t`'s step under its own claim. -/
theorem busy_iff (s : State) (t : Task) :
    Busy s t ↔ agentBusy s t (stepAt t t.«at»).1 (stepAt t t.«at»).1.claim = true := by
  generalize hstep : (stepAt t t.«at»).1 = step
  unfold Busy agentBusy agentBusyUnder
  rw [hstep]
  simp only [agentOn_eq]
  generalize step.claim = claim
  by_cases hg : (t.id == "" || claim == "" || step.phase == Merging || step.owner) = true
  · simp only [hg, ↓reduceIte]
    refine iff_of_false ?_ (by intro h; cases h)
    rintro ⟨h1, h2, h3, h4, -⟩
    simp [h1, h2, h3, h4] at hg
  · have hg' := hg
    simp only [Bool.or_eq_true, beq_iff_eq, not_or, Bool.not_eq_true] at hg'
    obtain ⟨⟨⟨h1, h2⟩, h3⟩, h4⟩ := hg'
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    by_cases hr : agentRunning s t.id (agentOfStep step claim) = true
    · simp only [hr, ↓reduceIte]
      exact iff_of_true ⟨h1, h2, h3, h4, Or.inl ((runsAs_iff _ _ _).2 hr)⟩ rfl
    · have hnr : ¬ RunsAs s t.id (agentOfStep step claim) := fun h => hr ((runsAs_iff _ _ _).1 h)
      simp only [hr, Bool.false_eq_true, ↓reduceIte, h1, h2, h3, h4, hnr, false_or, true_and, ne_eq,
        not_false_eq_true]
      unfold WaitsAs
      simp only [agentOn_eq]
      by_cases hk : s.runningAgentsKnown = true
      · simp only [hk, ↓reduceIte, Id.run_bind]
        rw [forIn_any]
        by_cases hany : (s.agentWaiters.any fun w => w.task != t.id && w.generation == s.generation &&
            !w.childrenHeld && invalidAgentWait s w == "" &&
            agentsMatch (agentOfStep step claim) { planned := w.agent, claim := w.claimAgent }) = true
        · simp only [hany, ↓reduceIte]
          obtain ⟨w, hw, hc⟩ := List.any_eq_true.1 hany
          simp only [Bool.and_eq_true, bne_iff_ne, beq_iff_eq, Bool.not_eq_true'] at hc
          exact iff_of_true ⟨w, hw, hc.1.1.1.1, hc.1.1.1.2, hc.1.1.2,
            by rw [waitValid_stale, waitStale_eq]; exact hc.1.2, (oneAgent_iff _ _).2 hc.2⟩ rfl
        · simp only [hany, Bool.false_eq_true, ↓reduceIte]
          refine iff_of_false ?_ (by intro h; cases h)
          rintro ⟨w, hw, c1, c2, c3, c4, c5⟩
          rw [waitValid_stale, waitStale_eq] at c4
          exact hany (List.any_eq_true.2 ⟨w, hw, by simp [c1, c2, c3, c4, (oneAgent_iff _ _).1 c5]⟩)
      · have hk' : s.runningAgentsKnown = false := by simpa using hk
        simp only [hk', Bool.false_eq_true, ↓reduceIte, Id.run_bind]
        let Q := fun u : Task => u.id ≠ t.id ∧ (stepAt u u.«at»).2 = true ∧ u.state = TaskRunning ∧
          u.wait = WaitAgent ∧ u.agentHeldByChildren = false ∧
          OneAgent (agentOfStep step claim) (agentOfStep (stepAt u u.«at»).1 (claimOf s u u.«at»))
        rw [forIn_congr _ _ (g := fun u _ => if decide (Q u) = true then pure (ForInStep.done (some true, ()))
          else pure (ForInStep.yield (none, ()))) ?_, forIn_any]
        · by_cases hany : (s.tasks.any fun u => decide (Q u)) = true
          · simp only [hany, ↓reduceIte]
            obtain ⟨u, hu, hp⟩ := List.any_eq_true.1 hany
            exact iff_of_true ⟨u, hu, of_decide_eq_true hp⟩ rfl
          · simp only [hany, Bool.false_eq_true, ↓reduceIte]
            refine iff_of_false ?_ (by intro h; cases h)
            rintro ⟨u, hu, hp⟩
            exact hany (List.any_eq_true.2 ⟨u, hu, decide_eq_true hp⟩)
        · intro u b
          simp only [Q]
          split <;> split <;> first | rfl | (exfalso; simp_all [oneAgent_iff, bne_iff_ne]; done)

/-! ## What each function `enter` calls keeps -/

theorem forget_eq (q : Stepping) (task : String) :
    ∃ ra, forgetRunningAgent q task = { q with s.runningAgents := ra } ∧ (∀ o ∈ ra, o ∈ q.s.runningAgents) ∧
      (∀ o ∈ q.s.runningAgents, o.task ≠ task → o ∈ ra) := by
  unfold forgetRunningAgent
  split
  · exact ⟨q.s.runningAgents, rfl, fun o h => h, fun o h _ => h⟩
  · split
    · refine ⟨_, rfl, fun o ho => (List.mem_filter.1 ho).1, fun o ho hne => List.mem_filter.2 ⟨ho, ?_⟩⟩
      simpa [bne_iff_ne] using hne
    · exact ⟨q.s.runningAgents, rfl, fun o h => h, fun o h _ => h⟩

theorem remember_eq (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    ∃ ra, rememberRunningAgent q t step claim = { q with s.runningAgents := ra } := by
  unfold rememberRunningAgent
  split
  · exact ⟨q.s.runningAgents, rfl⟩
  · exact ⟨_, rfl⟩

theorem rememberHeld_eq (q : Stepping) (task : String) :
    ∃ ra, rememberHeldRetroAgent q task = { q with s.runningAgents := ra } := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first
    | exact ⟨q.s.runningAgents, rfl⟩
    | exact remember_eq _ _ _ _

theorem emit_moot {q X : Stepping} {E : Effect} {P : Effect → Prop} {ow : List Owed} {L : Core.EffectID}
    {ms : List Effect} (hE : P { E with id := L + 1 })
    (hX : X = { q with s.owed := ow, s.lastEffect := L, effects := q.effects ++ ms }) (hms : ∀ x ∈ ms, P x) :
    (emit X E).2 =
      { q with s.owed := ow, s.lastEffect := L + 1, effects := q.effects ++ (ms ++ [{ E with id := L + 1 }]) } ∧
    ∀ x ∈ ms ++ [{ E with id := L + 1 }], P x := by
  subst hX
  refine ⟨by simp only [emit, List.append_assoc], fun x hx => ?_⟩
  rcases List.mem_append.1 hx with hx | hx
  · exact hms x hx
  · rw [List.mem_singleton.1 hx]
    exact hE

/-- `mootOwed` withdraws only tasks `q` owes that `m` matches, each by `by_`, with the moot of its run. -/
theorem mootOwed_eq (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    ∃ ow L ms, mootOwed q m by_ = { q with s.owed := ow, s.lastEffect := L, effects := q.effects ++ ms } ∧
      ∀ x ∈ ms, ∃ o ∈ q.s.owed, m o = true ∧ x = { (default : Effect) with
        id := x.id, kind := EffectMoot,
        moot := { kind := ObligationStep, subject := subjectOf q.s.issue o.task o.place o.role o.entry,
                  episode := o.effect, by_ := by_ } } := by
  let Q : Effect → Prop := fun x => ∃ o ∈ q.s.owed, m o = true ∧ x = { (default : Effect) with
    id := x.id, kind := EffectMoot,
    moot := { kind := ObligationStep, subject := subjectOf q.s.issue o.task o.place o.role o.entry,
              episode := o.effect, by_ := by_ } }
  let P : Stepping × List Owed → Prop := fun r =>
    ∃ ow L ms, r.1 = { q with s.owed := ow, s.lastEffect := L, effects := q.effects ++ ms } ∧ ∀ x ∈ ms, Q x
  unfold mootOwed
  simp only [Id.run_bind]
  generalize hr : (forIn q.s.owed (q, ([] : List Owed)) _ : Id (Stepping × List Owed)) = r
  have hP : P r := by
    rw [← hr]
    refine forIn_inv_mem _ _ _ P ⟨q.s.owed, q.s.lastEffect, [], by simp, by simp⟩ ?_
    intro o ho b hb
    obtain ⟨b1, b2⟩ := b
    obtain ⟨ow, L, ms, hb1, hb2⟩ := hb
    simp only at hb1
    subst hb1
    split
    · exact ⟨ow, L, ms, rfl, hb2⟩
    · rename_i hm
      have hm' : m o = true := by simpa using hm
      have key := fun (E : Effect) (hE : Q { E with id := L + 1 }) =>
        emit_moot (q := q) (ow := ow) (L := L) (ms := ms) (P := Q) hE rfl hb2
      exact ⟨ow, _, _, key _ (by exact ⟨o, ho, hm', rfl⟩)⟩
  obtain ⟨ow, L, ms, h1, h2⟩ := hP
  revert h1
  rcases r with ⟨r1, r2⟩
  intro h1
  simp only at h1
  subst h1
  split
  · exact ⟨r2, L, ms, rfl, h2⟩
  · exact ⟨ow, L, ms, rfl, h2⟩

/-- The withdrawals of `task`'s held starts, numbered after `last`: one for each of its waits with an episode, in
order, by `by_`, or by `RunEnd` for a wait of another generation. -/
def startWithdrawals (issue : String) (generation : Int64) (task : String) (by_ : Core.Withdrawal) :
    Core.EffectID → List AgentWaiter → List Effect
  | _, [] => []
  | last, w :: ws =>
    if (w.task == task && w.episode != 0) = true then
      { (default : Effect) with
        id := last + 1, kind := EffectMoot,
        moot := { kind := "start", subject := agentWaitSubject issue w, episode := w.episode,
                  by_ := if w.generation != generation then Core.RunEnd else by_ } } ::
        startWithdrawals issue generation task by_ (last + 1) ws
    else startWithdrawals issue generation task by_ last ws

/-- Each withdrawal of `startWithdrawals` is the moot of a held start of `task` with an episode, of the list. -/
theorem startWithdrawals_spec (issue : String) (generation : Int64) (task : String) (by_ : Core.Withdrawal) :
    ∀ (last : Core.EffectID) (ws : List AgentWaiter), ∀ x ∈ startWithdrawals issue generation task by_ last ws,
      ∃ w ∈ ws, w.task = task ∧ w.episode ≠ 0 ∧ x = { (default : Effect) with
        id := x.id, kind := EffectMoot,
        moot := { kind := "start", subject := agentWaitSubject issue w, episode := w.episode,
                  by_ := if w.generation != generation then Core.RunEnd else by_ } }
  | _, [] => by simp [startWithdrawals]
  | last, w :: ws => by
    unfold startWithdrawals
    split
    · rename_i hc
      simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne] at hc
      intro x hx
      rcases List.mem_cons.1 hx with rfl | hx
      · exact ⟨w, List.mem_cons_self, hc.1, hc.2, rfl⟩
      · obtain ⟨w', hw', h⟩ := startWithdrawals_spec issue generation task by_ _ ws x hx
        exact ⟨w', List.mem_cons_of_mem _ hw', h⟩
    · intro x hx
      obtain ⟨w', hw', h⟩ := startWithdrawals_spec issue generation task by_ _ ws x hx
      exact ⟨w', List.mem_cons_of_mem _ hw', h⟩

theorem startWithdrawals_length (issue : String) (generation : Int64) (task : String) (by_ : Core.Withdrawal) :
    ∀ (last : Core.EffectID) (ws : List AgentWaiter), (startWithdrawals issue generation task by_ last ws).length ≤
      ws.length
  | _, [] => by simp [startWithdrawals]
  | last, w :: ws => by
    unfold startWithdrawals
    split
    · have := startWithdrawals_length issue generation task by_ (last + 1) ws
      simp only [List.length_cons]
      omega
    · have := startWithdrawals_length issue generation task by_ last ws
      simp only [List.length_cons]
      omega

/-- The withdrawals of the held starts `of` names, numbered after `last`: one for each such wait with an episode, in
order, by `by_`, or by `RunEnd` for a wait of another generation (`mootAgentWaits`). -/
def waitWithdrawals (issue : String) (generation : Int64) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    Core.EffectID → List AgentWaiter → List Effect
  | _, [] => []
  | last, w :: ws =>
    if (of w && w.episode != 0) = true then
      { (default : Effect) with
        id := last + 1, kind := EffectMoot,
        moot := { kind := "start", subject := agentWaitSubject issue w, episode := w.episode,
                  by_ := if w.generation != generation then Core.RunEnd else by_ } } ::
        waitWithdrawals issue generation of by_ (last + 1) ws
    else waitWithdrawals issue generation of by_ last ws

/-- Each withdrawal of `waitWithdrawals` is the moot of a held start `of` names, with an episode, of the list. -/
theorem waitWithdrawals_spec (issue : String) (generation : Int64) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    ∀ (last : Core.EffectID) (ws : List AgentWaiter), ∀ x ∈ waitWithdrawals issue generation of by_ last ws,
      ∃ w ∈ ws, of w = true ∧ w.episode ≠ 0 ∧ x = { (default : Effect) with
        id := x.id, kind := EffectMoot,
        moot := { kind := "start", subject := agentWaitSubject issue w, episode := w.episode,
                  by_ := if w.generation != generation then Core.RunEnd else by_ } }
  | _, [] => by simp [waitWithdrawals]
  | last, w :: ws => by
    unfold waitWithdrawals
    split
    · rename_i hc
      simp only [Bool.and_eq_true, bne_iff_ne] at hc
      intro x hx
      rcases List.mem_cons.1 hx with rfl | hx
      · exact ⟨w, List.mem_cons_self, hc.1, hc.2, rfl⟩
      · obtain ⟨w', hw', h⟩ := waitWithdrawals_spec issue generation of by_ _ ws x hx
        exact ⟨w', List.mem_cons_of_mem _ hw', h⟩
    · intro x hx
      obtain ⟨w', hw', h⟩ := waitWithdrawals_spec issue generation of by_ _ ws x hx
      exact ⟨w', List.mem_cons_of_mem _ hw', h⟩

theorem waitWithdrawals_length (issue : String) (generation : Int64) (of : AgentWaiter → Bool)
    (by_ : Core.Withdrawal) :
    ∀ (last : Core.EffectID) (ws : List AgentWaiter), (waitWithdrawals issue generation of by_ last ws).length ≤
      ws.length
  | _, [] => by simp [waitWithdrawals]
  | last, w :: ws => by
    unfold waitWithdrawals
    split
    · have := waitWithdrawals_length issue generation of by_ (last + 1) ws
      simp only [List.length_cons]
      omega
    · have := waitWithdrawals_length issue generation of by_ last ws
      simp only [List.length_cons]
      omega

theorem emit_count {q X : Stepping} {ms : List Effect} (E : Effect) (h1 : X.effects = q.effects ++ ms)
    (h2 : X.s.lastEffect = q.s.lastEffect + Int64.ofNat ms.length) :
    (emit X E).2.effects = q.effects ++ (ms ++ [{ E with id := X.s.lastEffect + 1 }]) ∧
    (emit X E).2.s.lastEffect = q.s.lastEffect + Int64.ofNat (ms ++ [{ E with id := X.s.lastEffect + 1 }]).length := by
  refine ⟨by simp only [emit, h1, List.append_assoc], ?_⟩
  simp only [emit, h2, List.length_append, List.length_singleton, Int64.ofNat_add, Int64.add_assoc]
  rfl

/-- `mootOwed` mints one id per withdrawal, at most one per task owed, keeps no more tasks owed than before (with its
withdrawals, no more than it owed), and leaves AgentWaiters as it was. -/
theorem mootOwed_ids (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    ∃ ms, (mootOwed q m by_).effects = q.effects ++ ms ∧
      (mootOwed q m by_).s.lastEffect = q.s.lastEffect + Int64.ofNat ms.length ∧ ms.length ≤ q.s.owed.length ∧
      (mootOwed q m by_).s.owed.length ≤ q.s.owed.length ∧
      (mootOwed q m by_).s.agentWaiters = q.s.agentWaiters ∧
      (mootOwed q m by_).s.owed.length + ms.length ≤ q.s.owed.length := by
  let P : List Owed → Stepping × List Owed → Prop := fun done r =>
    ∃ ms, r.1.effects = q.effects ++ ms ∧ r.1.s.lastEffect = q.s.lastEffect + Int64.ofNat ms.length ∧
      ms.length ≤ done.length ∧ r.1.s.owed = q.s.owed ∧ r.1.s.agentWaiters = q.s.agentWaiters ∧
      r.2.length + ms.length ≤ done.length
  unfold mootOwed
  simp only [Id.run_bind]
  generalize hr : (forIn q.s.owed (q, ([] : List Owed)) _ : Id (Stepping × List Owed)) = r
  have hP : P q.s.owed r := by
    rw [← hr]
    refine forIn_prefix _ _ _ P ⟨[], by simp, by simp, by simp, rfl, rfl, by simp⟩ ?_
    intro done o rest b _ hb
    obtain ⟨ms, h1, h2, h3, h4, h5, h6⟩ := hb
    split
    · exact ⟨_, rfl, ms, h1, h2, by simp only [List.length_append, List.length_singleton]; omega, h4, h5,
        by simp only [List.length_append, List.length_singleton]; omega⟩
    · exact ⟨_, rfl, _, (emit_count _ h1 h2).1, (emit_count _ h1 h2).2,
        by simp only [List.length_append, List.length_singleton]; omega, h4, h5,
        by simp only [List.length_append, List.length_singleton]; omega⟩
  obtain ⟨ms, h1, h2, h3, h4, h5, h6⟩ := hP
  split
  · exact ⟨ms, h1, h2, h3, Nat.le_trans (Nat.le_add_right _ _) h6, h5, h6⟩
  · rename_i hlen
    have hk : r.2.length = r.1.s.owed.length := by simp at hlen; exact hlen
    have h4' : r.1.s.owed.length = q.s.owed.length := congrArg List.length h4
    refine ⟨ms, h1, h2, h3, Nat.le_of_eq h4', h5, ?_⟩
    show r.1.s.owed.length + ms.length ≤ q.s.owed.length
    omega

/-- An id minted after `n` more ids, from a last id at or above 0 that does not wrap, is above the last id. -/
theorem toInt_after (L : Int64) (n : Nat) (h0 : 0 ≤ L.toInt) (h1 : L.toInt + n < 2 ^ 63 - 1) :
    L.toInt < (L + Int64.ofNat n + 1).toInt := by
  rw [Int64.toInt_add, Int64.toInt_add, Int64.toInt_ofNat_of_lt (by omega)]
  simp
  unfold Int.bmod
  dsimp only
  split <;> omega

theorem toInt_add_ofNat (L : Int64) (n : Nat) (h0 : 0 ≤ L.toInt) (h1 : L.toInt + n < 2 ^ 63) :
    (L + Int64.ofNat n).toInt = L.toInt + n := by
  rw [Int64.toInt_add, Int64.toInt_ofNat_of_lt (by omega)]
  unfold Int.bmod
  dsimp only
  split <;> omega

/-- Under `IdsBelow` and the Int64 bound, the id an entry gives its start after `n` withdrawals, at most one per task
owed and per held start, is no held start's Episode. -/
theorem fresh_after {st : Stepping} (hI : IdsBelow st)
    (hB : 0 ≤ st.s.lastEffect.toInt ∧ st.s.lastEffect.toInt + st.s.owed.length + st.s.agentWaiters.length < 2 ^ 63 - 1)
    {n : Nat} (hn : n ≤ st.s.owed.length + st.s.agentWaiters.length) :
    ∀ x ∈ st.s.agentWaiters, x.episode ≠ st.s.lastEffect + Int64.ofNat n + 1 := by
  intro x hx he
  have h1 := Int64.le_iff_toInt_le.1 (hI x hx)
  have h2 := toInt_after st.s.lastEffect n hB.1 (by omega)
  rw [he] at h1
  omega

theorem mootOf_owed {st : Stepping} {t : Task} {step : LineStep} {x : Effect} {o : Owed} (ho : o ∈ st.s.owed)
    (hm : (o.task == t.id && o.place == t.«at» && o.role == step.role) = true)
    (hx : x = { (default : Effect) with
      id := x.id, kind := EffectMoot,
      moot := { kind := ObligationStep, subject := subjectOf st.s.issue o.task o.place o.role o.entry,
                episode := o.effect, by_ := Core.EntrySuperseded } }) :
    MootOf st t step x := by
  simp only [Bool.and_eq_true, beq_iff_eq] at hm
  exact Or.inl ⟨o, ho, hm.1.1, hm.1.2, hm.2, hx⟩

theorem mootOf_wait {st : Stepping} {t : Task} {step : LineStep} {x : Effect} {w : AgentWaiter}
    (hw : w ∈ st.s.agentWaiters) (ht : w.task = t.id) (he : w.episode ≠ 0)
    (hx : x = { (default : Effect) with
      id := x.id, kind := EffectMoot,
      moot := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode,
                by_ := if w.generation != st.s.generation then Core.RunEnd else Core.EntrySuperseded } }) :
    MootOf st t step x := by
  have hb : (if (w.generation != st.s.generation) = true then Core.RunEnd else Core.EntrySuperseded) =
      (if w.generation = st.s.generation then Core.EntrySuperseded else Core.RunEnd) := by
    by_cases h : w.generation = st.s.generation <;> simp [h]
  rw [hb] at hx
  exact Or.inr ⟨w, hw, ht, he, hx⟩

abbrev agentTaskStep (task : String) (by_ : Core.Withdrawal) (_ : AgentWaiter) (p : Stepping × Nat) :
    Id (ForInStep (Stepping × Nat)) :=
  let w := p.1.s.agentWaiters.getD p.2 default
  if (w.task != task) = true then pure (ForInStep.yield (p.1, p.2 + 1))
  else if (w.episode == 0) = true then pure (ForInStep.yield (removeAgentWait p.1 p.2, p.2))
  else pure (ForInStep.yield
    (mootAgentWait p.1 p.2 (if (w.generation != p.1.s.generation) = true then Core.RunEnd else by_), p.2))

/-- `mootAgentTask`'s loop runs once per wait of the list it started on, whatever it iterates, and the index it
carries is the number of waits it kept. -/
theorem mootAgentTask_loop (task : String) (by_ : Core.Withdrawal) :
    ∀ (rest xs pre : List AgentWaiter) (q : Stepping), xs.length = rest.length → q.s.agentWaiters = pre ++ rest →
      let ms := startWithdrawals q.s.issue q.s.generation task by_ q.s.lastEffect rest
      (forIn (m := Id) xs (q, pre.length) (agentTaskStep task by_)).1 =
        { q with
          s.agentWaiters := pre ++ rest.filter (·.task != task),
          s.lastEffect := q.s.lastEffect + Int64.ofNat ms.length,
          effects := q.effects ++ ms }
  | [], xs, pre, q, hl, hq => by
    obtain rfl : xs = [] := List.length_eq_zero_iff.mp hl
    rcases q with ⟨qs, qe, qa⟩
    simp only at hq
    simp [startWithdrawals, ← hq]
    rfl
  | w :: rest, xs, pre, q, hl, hq => by
    obtain ⟨x, xs, rfl⟩ : ∃ x xs', xs = x :: xs' := List.exists_cons_of_length_eq_add_one hl
    simp only [List.length_cons, Nat.add_right_cancel_iff] at hl
    have hw : q.s.agentWaiters.getD pre.length default = w := by simp [hq]
    have hrm : q.s.agentWaiters.take pre.length ++ q.s.agentWaiters.drop (pre.length + 1) = pre ++ rest := by
      simp [hq]
    by_cases ht : (w.task != task) = true
    · have hs : agentTaskStep task by_ x (q, pre.length) = pure (ForInStep.yield (q, pre.length + 1)) := by
        simp only [agentTaskStep, hw, ht, ↓reduceIte]
      rw [List.forIn_cons, hs]
      simp only [pure_bind]
      have ih := mootAgentTask_loop task by_ rest xs (pre ++ [w]) q hl (by simp [hq])
      simp only [List.length_append, List.length_singleton] at ih
      rw [ih]
      have hc : (w.task == task && w.episode != 0) = false := by
        simp only [bne_iff_ne, ne_eq] at ht ⊢
        simp [ht]
      simp [startWithdrawals, hc, ht]
    · have ht' : w.task = task := by simpa using ht
      by_cases he : (w.episode == 0) = true
      · have hs : agentTaskStep task by_ x (q, pre.length) =
            pure (ForInStep.yield (removeAgentWait q pre.length, pre.length)) := by
          simp only [agentTaskStep, hw, ht, he, Bool.false_eq_true, ↓reduceIte]
        rw [List.forIn_cons, hs]
        simp only [pure_bind]
        have ih := mootAgentTask_loop task by_ rest xs pre (removeAgentWait q pre.length) hl
          (by simp only [removeAgentWait, hrm])
        rw [ih]
        have hc : (w.task == task && w.episode != 0) = false := by
          simp only [beq_iff_eq] at he
          simp [he]
        have hsw : startWithdrawals q.s.issue q.s.generation task by_ q.s.lastEffect (w :: rest) =
            startWithdrawals q.s.issue q.s.generation task by_ q.s.lastEffect rest := by
          rw [startWithdrawals, ite_eq_right (by simp [hc])]
        simp [hsw, ht', removeAgentWait]
      · have hs : agentTaskStep task by_ x (q, pre.length) =
            pure (ForInStep.yield (mootAgentWait q pre.length
              (if (w.generation != q.s.generation) = true then Core.RunEnd else by_), pre.length)) := by
          simp only [agentTaskStep, hw, ht, he, Bool.false_eq_true, ↓reduceIte]
        rw [List.forIn_cons, hs]
        simp only [pure_bind]
        have ih := mootAgentTask_loop task by_ rest xs pre
          (mootAgentWait q pre.length (if (w.generation != q.s.generation) = true then Core.RunEnd else by_)) hl
          (by simp only [mootAgentWait, removeAgentWait, emit, hw]; exact hrm)
        rw [ih]
        have hc : (w.task == task && w.episode != 0) = true := by
          simp only [beq_iff_eq] at he
          simp [he, ht']
        rw [startWithdrawals, ite_eq_left hc]
        simp only [List.length_cons, mootAgentWait, removeAgentWait, emit, hw,
          List.filter_cons, ht', bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, List.append_assoc,
          List.cons_append, List.nil_append, Int64.ofNat_add, Int64.add_assoc]
        rw [Int64.add_comm 1]
        rfl

/-- `mootAgentTask` drops every wait of `task` and withdraws, in order, the held start of each that has one. -/
theorem mootAgentTask_spec (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    let ms := startWithdrawals st.s.issue st.s.generation task by_ st.s.lastEffect st.s.agentWaiters
    mootAgentTask st task by_ = { st with
      s.agentWaiters := st.s.agentWaiters.filter (·.task != task),
      s.lastEffect := st.s.lastEffect + Int64.ofNat ms.length,
      effects := st.effects ++ ms } := by
  intro ms
  unfold mootAgentTask
  exact mootAgentTask_loop task by_ st.s.agentWaiters st.s.agentWaiters [] st rfl rfl

abbrev agentWaitsStep (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) (_ : AgentWaiter) (p : Stepping × Nat) :
    Id (ForInStep (Stepping × Nat)) :=
  let w := p.1.s.agentWaiters.getD p.2 default
  if (!of w) = true then pure (ForInStep.yield (p.1, p.2 + 1))
  else if (w.episode == 0) = true then pure (ForInStep.yield (removeAgentWait p.1 p.2, p.2))
  else pure (ForInStep.yield
    (mootAgentWait p.1 p.2 (if (w.generation != p.1.s.generation) = true then Core.RunEnd else by_), p.2))

/-- `mootAgentWaits`'s loop, as `mootAgentTask_loop` reads `mootAgentTask`'s. -/
theorem mootAgentWaits_loop (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    ∀ (rest xs pre : List AgentWaiter) (q : Stepping), xs.length = rest.length → q.s.agentWaiters = pre ++ rest →
      let ms := waitWithdrawals q.s.issue q.s.generation of by_ q.s.lastEffect rest
      (forIn (m := Id) xs (q, pre.length) (agentWaitsStep of by_)).1 =
        { q with
          s.agentWaiters := pre ++ rest.filter (fun w => !of w),
          s.lastEffect := q.s.lastEffect + Int64.ofNat ms.length,
          effects := q.effects ++ ms }
  | [], xs, pre, q, hl, hq => by
    obtain rfl : xs = [] := List.length_eq_zero_iff.mp hl
    rcases q with ⟨qs, qe, qa⟩
    simp only at hq
    simp [waitWithdrawals, ← hq]
    rfl
  | w :: rest, xs, pre, q, hl, hq => by
    obtain ⟨x, xs, rfl⟩ : ∃ x xs', xs = x :: xs' := List.exists_cons_of_length_eq_add_one hl
    simp only [List.length_cons, Nat.add_right_cancel_iff] at hl
    have hw : q.s.agentWaiters.getD pre.length default = w := by simp [hq]
    have hrm : q.s.agentWaiters.take pre.length ++ q.s.agentWaiters.drop (pre.length + 1) = pre ++ rest := by
      simp [hq]
    by_cases ht : (!of w) = true
    · have hf : of w = false := by simpa using ht
      have hs : agentWaitsStep of by_ x (q, pre.length) = pure (ForInStep.yield (q, pre.length + 1)) := by
        simp only [agentWaitsStep, hw, ht, ↓reduceIte]
      rw [List.forIn_cons, hs]
      simp only [pure_bind]
      have ih := mootAgentWaits_loop of by_ rest xs (pre ++ [w]) q hl (by simp [hq])
      simp only [List.length_append, List.length_singleton] at ih
      rw [ih]
      simp [waitWithdrawals, hf]
    · have ht' : of w = true := by simpa using ht
      by_cases he : (w.episode == 0) = true
      · have hs : agentWaitsStep of by_ x (q, pre.length) =
            pure (ForInStep.yield (removeAgentWait q pre.length, pre.length)) := by
          simp only [agentWaitsStep, hw, ht, he, Bool.false_eq_true, ↓reduceIte]
        rw [List.forIn_cons, hs]
        simp only [pure_bind]
        have ih := mootAgentWaits_loop of by_ rest xs pre (removeAgentWait q pre.length) hl
          (by simp only [removeAgentWait, hrm])
        rw [ih]
        have hc : (of w && w.episode != 0) = false := by
          simp only [beq_iff_eq] at he
          simp [he]
        have hsw : waitWithdrawals q.s.issue q.s.generation of by_ q.s.lastEffect (w :: rest) =
            waitWithdrawals q.s.issue q.s.generation of by_ q.s.lastEffect rest := by
          rw [waitWithdrawals, ite_eq_right (by simp [hc])]
        simp [hsw, ht', removeAgentWait]
      · have hs : agentWaitsStep of by_ x (q, pre.length) =
            pure (ForInStep.yield (mootAgentWait q pre.length
              (if (w.generation != q.s.generation) = true then Core.RunEnd else by_), pre.length)) := by
          simp only [agentWaitsStep, hw, ht, he, Bool.false_eq_true, ↓reduceIte]
        rw [List.forIn_cons, hs]
        simp only [pure_bind]
        have ih := mootAgentWaits_loop of by_ rest xs pre
          (mootAgentWait q pre.length (if (w.generation != q.s.generation) = true then Core.RunEnd else by_)) hl
          (by simp only [mootAgentWait, removeAgentWait, emit, hw]; exact hrm)
        rw [ih]
        have hc : (of w && w.episode != 0) = true := by
          simp only [beq_iff_eq] at he
          simp [he, ht']
        rw [waitWithdrawals, ite_eq_left hc]
        simp only [List.length_cons, mootAgentWait, removeAgentWait, emit, hw,
          List.filter_cons, ht', Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.append_assoc,
          List.cons_append, List.nil_append, Int64.ofNat_add, Int64.add_assoc]
        rw [Int64.add_comm 1]
        rfl

/-- `mootAgentWaits` drops every wait `of` names and withdraws, in order, the held start of each that has one. -/
theorem mootAgentWaits_spec (st : Stepping) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    let ms := waitWithdrawals st.s.issue st.s.generation of by_ st.s.lastEffect st.s.agentWaiters
    mootAgentWaits st of by_ = { st with
      s.agentWaiters := st.s.agentWaiters.filter (fun w => !of w),
      s.lastEffect := st.s.lastEffect + Int64.ofNat ms.length,
      effects := st.effects ++ ms } := by
  intro ms
  unfold mootAgentWaits
  exact mootAgentWaits_loop of by_ st.s.agentWaiters st.s.agentWaiters [] st rfl rfl

/-- `mootAgentMember` drops the waits of `task`'s member at `place` alone and withdraws, in order, the held start of
each that has one. -/
theorem mootAgentMember_spec (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    let ms := waitWithdrawals st.s.issue st.s.generation (fun w => w.task == task && w.place == place) by_
      st.s.lastEffect st.s.agentWaiters
    mootAgentMember st task place by_ = { st with
      s.agentWaiters := st.s.agentWaiters.filter (fun w => !(w.task == task && w.place == place)),
      s.lastEffect := st.s.lastEffect + Int64.ofNat ms.length,
      effects := st.effects ++ ms } :=
  mootAgentWaits_spec st (fun w => w.task == task && w.place == place) by_

theorem mem_put {α : Type} [Inhabited α] (l : List α) (v : α) (cmp : α → α → Ordering) :
    v ∈ put l v cmp ∧ ∀ x ∈ put l v cmp, x ∈ l ∨ x = v := by
  unfold put
  have hb : (binarySearchFunc l v cmp).2 = true → (binarySearchFunc l v cmp).1 < l.length := by
    unfold binarySearchFunc
    dsimp only [Id.run, bind, pure]
    intro h
    simp only [Bool.and_eq_true, decide_eq_true_eq] at h
    exact h.1
  generalize binarySearchFunc l v cmp = r at hb
  obtain ⟨i, found⟩ := r
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte]
    refine ⟨by simp, fun x hx => ?_⟩
    rcases List.mem_append.mp hx with hx | hx
    · exact Or.inl (List.mem_of_mem_take hx)
    · rcases List.mem_cons.mp hx with hx | hx
      · exact Or.inr hx
      · exact Or.inl (List.mem_of_mem_drop hx)
  · simp only [↓reduceIte]
    have hi := hb rfl
    refine ⟨List.mem_iff_getElem.mpr ⟨i, by simpa using hi, by simp⟩, fun x hx => ?_⟩
    rcases List.mem_or_eq_of_mem_set hx with hx | hx
    · exact Or.inl hx
    · exact Or.inr hx

theorem mem_put_of_ne [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering} (hy : y ∈ l)
    (hne : cmp y v ≠ .eq) : y ∈ put l v cmp := by
  have hf : (binarySearchFunc l v cmp).2 = true →
      (binarySearchFunc l v cmp).1 < l.length ∧ cmp (l.getD (binarySearchFunc l v cmp).1 default) v = .eq := by
    unfold binarySearchFunc
    simp only [Id.run_bind, Id.run_pure, Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq, imp_self]
  unfold put
  rcases hb : binarySearchFunc l v cmp with ⟨i, found⟩
  rw [hb] at hf
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.mem_append, List.mem_cons]
    rw [← List.take_append_drop i l, List.mem_append] at hy
    rcases hy with h | h
    · exact Or.inl h
    · exact Or.inr (Or.inr h)
  · simp only [forall_const] at hf
    simp only [↓reduceIte]
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.mp hy
    have hij : i ≠ j := by
      rintro rfl
      apply hne
      simpa [List.getD_eq_getElem?_getD, hj] using hf.2
    exact List.mem_iff_getElem.mpr ⟨j, by simpa using hj, by simp [hij]⟩

theorem waitAgent_shape (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    let out := waitAgent q t step start since
    ∃ ms aa op w cmp,
      out.effects = q.effects ++ ms ++ [aa] ++ [op] ∧
      (∀ x ∈ ms, ∃ w ∈ q.s.agentWaiters, w.task = t.id ∧ w.episode ≠ 0 ∧ x = { (default : Effect) with
        id := x.id, kind := EffectMoot,
        moot := { kind := "start", subject := agentWaitSubject q.s.issue w, episode := w.episode,
                  by_ := if w.generation != q.s.generation then Core.RunEnd else Core.EntrySuperseded } }) ∧
      aa.kind = EffectAwaitAgent ∧
      aa.owe = { (default : Owe) with
        claim := start.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
        movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed,
        groupReports := start.groupReports, fresh := start.fresh } ∧
      OpenRight q.s.issue q.s.owner aa op ∧
      out.s.agentWaiters = put (q.s.agentWaiters.filter (·.task != t.id)) w cmp ∧
      (∀ y : AgentWaiter, y.task ≠ t.id → cmp y w ≠ .eq) ∧
      w.start = aa.owe ∧ w.episode = aa.id ∧ w.task = t.id ∧ w.place = t.«at» ∧ w.role = step.role ∧
      w.claim = start.claim ∧ w.generation = q.s.generation ∧ w.since = since ∧ w.childrenHeld = false ∧
      w.agent = (agentOn step start.claim).planned ∧ w.claimAgent = (agentOn step start.claim).claim ∧
      out.s.tasks = putTask q.s.tasks (taskIndex q.s.tasks t.id).1 { t with wait := WaitAgent } ∧
      out.s.childrenWait = q.s.childrenWait ∧ out.s.issue = q.s.issue ∧ out.s.owner = q.s.owner ∧
      out.«at» = q.«at» ∧ out.s.runs = q.s.runs ∧ out.s.entries = q.s.entries := by
  intro out
  simp only [out]
  unfold waitAgent
  simp only [Id.run_pure]
  rw [mootAgentTask_spec]
  dsimp only [emit]
  refine ⟨_, _, _, _, _, rfl, startWithdrawals_spec _ _ _ _ _ _, rfl, rfl,
    ⟨rfl, rfl, rfl, rfl, fun hk => absurd hk (show EffectAwaitAgent ≠ EffectOweTask by decide),
      fun _ => ⟨rfl, rfl, rfl⟩⟩, rfl,
    fun y hy h => hy (Std.LawfulEqOrd.eq_of_compare (Ordering.then_eq_eq.1 (Ordering.then_eq_eq.1 h).2).1),
    rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    by rw [agentOn_eq], by rw [agentOn_eq], rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- A member's wait (`waitMember`), as `waitAgent_shape` reads a task's: the withdrawals of the member's own waits at
`place`, its `await_agent` at `place` and its open, and its place in the agent queue; it writes no task and owes
nothing. -/
theorem waitMember_shape (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    let out := waitMember q t place step start since
    ∃ ms aa op w cmp,
      out.effects = q.effects ++ ms ++ [aa] ++ [op] ∧
      (∀ x ∈ ms, ∃ w ∈ q.s.agentWaiters, (w.task == t.id && w.place == place) = true ∧ w.episode ≠ 0 ∧
        x = { (default : Effect) with
          id := x.id, kind := EffectMoot,
          moot := { kind := "start", subject := agentWaitSubject q.s.issue w, episode := w.episode,
                    by_ := if w.generation != q.s.generation then Core.RunEnd else Core.EntrySuperseded } }) ∧
      aa.kind = EffectAwaitAgent ∧
      aa.owe = { (default : Owe) with
        claim := start.claim, role := step.role, task := t.id, place, phase := step.phase,
        movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed,
        groupReports := start.groupReports, fresh := start.fresh } ∧
      OpenRight q.s.issue q.s.owner aa op ∧
      out.s.agentWaiters = put (q.s.agentWaiters.filter (fun w => !(w.task == t.id && w.place == place))) w cmp ∧
      (∀ y : AgentWaiter, y.task ≠ t.id → cmp y w ≠ .eq) ∧
      w.start = aa.owe ∧ w.episode = aa.id ∧ w.task = t.id ∧ w.place = place ∧ w.role = step.role ∧
      w.claim = start.claim ∧ w.generation = q.s.generation ∧ w.since = since ∧ w.childrenHeld = false ∧
      w.agent = (agentOn step start.claim).planned ∧ w.claimAgent = (agentOn step start.claim).claim ∧
      out.s.tasks = q.s.tasks ∧ out.s.owed = q.s.owed ∧
      out.s.childrenWait = q.s.childrenWait ∧ out.s.issue = q.s.issue ∧ out.s.owner = q.s.owner ∧
      out.«at» = q.«at» ∧ out.s.runs = q.s.runs ∧ out.s.entries = q.s.entries := by
  intro out
  simp only [out]
  unfold waitMember
  simp only [Id.run_pure]
  rw [mootAgentMember_spec]
  dsimp only [emit]
  refine ⟨_, _, _, _, _, rfl, waitWithdrawals_spec _ _ _ _ _ _, rfl, rfl,
    ⟨rfl, rfl, rfl, rfl, fun hk => absurd hk (show EffectAwaitAgent ≠ EffectOweTask by decide),
      fun _ => ⟨rfl, rfl, rfl⟩⟩, rfl,
    fun y hy h => hy (Std.LawfulEqOrd.eq_of_compare (Ordering.then_eq_eq.1 (Ordering.then_eq_eq.1 h).2).1),
    rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    by first | rfl | (rw [agentOn_eq]; rfl) | simp [waiterOfAwait, agentOn_eq],
    by first | rfl | (rw [agentOn_eq]; rfl) | simp [waiterOfAwait, agentOn_eq], rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- `waitMember` mints the withdrawals of the member's waits at its place, at most one per held start, then the
`await_agent`, whose id is the next one, and its open. -/
theorem waitMember_id (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ ms aa op, (waitMember q t place step start since).effects = q.effects ++ ms ++ [aa] ++ [op] ∧
      aa.id = q.s.lastEffect + Int64.ofNat ms.length + 1 ∧ ms.length ≤ q.s.agentWaiters.length ∧
      (waitMember q t place step start since).s.lastEffect = q.s.lastEffect + Int64.ofNat ms.length + 1 + 1 ∧
      (waitMember q t place step start since).s.owed = q.s.owed := by
  unfold waitMember
  simp only [Id.run_pure]
  rw [mootAgentMember_spec]
  dsimp only [emit]
  exact ⟨_, _, _, rfl, rfl, waitWithdrawals_length _ _ _ _ _ _, rfl, rfl⟩

/-- The row an entry writes at its place, as `enter` and `enterReady` write it. -/
def rowsIf (X : Stepping) (t : Task) (step : LineStep) : Stepping :=
  if (enteredRow X.s t step).2 = true then { X with s.rows := putRow X.s.rows (enteredRow X.s t step).1 } else X

theorem rowsIf_eq (X : Stepping) (t : Task) (step : LineStep) : ∃ rows, rowsIf X t step = { X with s.rows := rows } := by
  unfold rowsIf
  split
  · exact ⟨_, rfl⟩
  · exact ⟨X.s.rows, rfl⟩

/-- What `enterReady` does once the waits of the place are withdrawn: it keeps a run of the place (with the head a
member of a group starts on), drops the linked decisions at a reviewer's start, owes the task with its open (carrying
the reports a group's move carries), and tells the move's phase-finished notice. -/
def readyTail (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (fresh : Bool := false) : Stepping :=
  let entry := max (highestEntry X.s.runs step.role) (roleEntry X.s.entries step.role) + 1
  let X1 := { X with s.runs := putRun X.s.runs { (default : Run) with
    task := t.id, place := t.«at», role := step.role, claim, entry, movedBack := mb, given := true,
    startHead := if grouped t then c.head else "" } }
  let X2 := if step.role == Reviewer then { X1 with s.linked := withoutLinkedDecisions X1.s.linked } else X1
  tellEnded (rememberRunningAgent (owe X2 EffectOweTask { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack := mb,
    report := c, reason, failed := default, fromAgentWait := false, groupReports := X.carry, fresh }) t step claim) ended

private theorem enterReady_eq_withFresh (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) (hm : step.phase ≠ Merging) (fresh : Bool) :
    enterReady q t step claim mb c reason ended false default fresh =
      readyTail (mootOwed (rowsIf (if grouped t = true then mootAgentMember q t.id t.«at» Core.EntrySuperseded
          else mootAgentTask q t.id Core.EntrySuperseded) t step)
        (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded)
        t step claim mb c reason ended fresh := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  unfold enterReady readyTail rowsIf
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, hm', Bool.false_and, Bool.false_eq_true,
    ↓reduceIte, Bool.not_false]
  by_cases h : (enteredRow (if grouped t = true then mootAgentMember q t.id t.«at» Core.EntrySuperseded
      else mootAgentTask q t.id Core.EntrySuperseded).s t step).2 = true <;>
    by_cases hrv : (step.role == Reviewer) = true <;>
      simp only [h, hrv, Bool.false_eq_true, ↓reduceIte] <;> rfl

/-- `enterReady` from a move (no hand-off), exactly. Its withdrawal of held starts is Go's `enterReady`
(`core/workflow/step.go:473-479`): for an entry not from a wait, `if grouped(t) { st.mootAgentMember(t.ID, t.At, …) }
else { st.mootAgentTask(t.ID, …) }`. A task that stands in no group of joined steps loses every held start; a member of
a group loses only the wait at its own place.

This is not the withdrawal at a group's entry. A move into a group enters through `enterGroup` (`enter`'s group branch,
`Step.lean`; Go's `group.go:180-192`), which withdraws every held start of the task once (`mootAgentTask`, `group.go:184`)
and then enters each member in place order (`enterMember`). A member entered ready calls `enterReady` on its member view,
so it withdraws only its own place's wait: the wait an earlier member of the same loop opened just before (`waitMember`)
must stay. `rerunMembers` re-enters single members (`rerunEach`, `enterMember`) without `enterGroup`'s withdrawal, so the
other members' waits, which still stand, stay too.

A wait the member's entry keeps is not a leak. It is of the same task at another place, opened by `waitMember` for a
member of `groupOf t`, and it stays valid while that member stands, by `invalidAgentWait`'s member branch (Go's
`agent_wait.go:174`, `Step.lean`'s `invalidAgentWait`; `JoinRules.memberWait_valid`). A wait at a place where no member
stands is invalid (`EntrySuperseded`): `keptWait_stands_or_stale` below says one of the two holds of every wait of the
task at another place than its own. The next `agent_available` withdraws an invalid wait in its reconciling pass (the
first loop of `Step.lean`'s `agentAvailable`; `Proofs.lean`'s `reconciled` and `reconcile_loop`; the stated rule
`AgentWaitRules.staleWait_eq`). -/
theorem enterReady_eq (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (hm : step.phase ≠ Merging) :
    enterReady q t step claim mb c reason ended false default =
      readyTail (mootOwed (rowsIf (if grouped t = true then mootAgentMember q t.id t.«at» Core.EntrySuperseded
          else mootAgentTask q t.id Core.EntrySuperseded) t step)
        (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded)
        t step claim mb c reason ended :=
  enterReady_eq_withFresh q t step claim mb c reason ended hm false

/-- Of a wait of a task at another place than the task's own, either the member of the task's group at the wait's
place stands (`memberStanding`, so `JoinRules.memberWait_valid` reads the wait valid where it names that member's
start), or the wait is invalid (`invalidAgentWait` is not ""), and the next reconciling pass withdraws it. -/
theorem keptWait_stands_or_stale (s : State) (w : AgentWaiter) {j : Nat}
    (hti : taskIndex s.tasks w.task = (j, true)) (hp : w.place ≠ (s.tasks.getD j default).«at») :
    memberStanding (s.tasks.getD j default) w.place = true ∨ invalidAgentWait s w ≠ "" := by
  by_cases hms : memberStanding (s.tasks.getD j default) w.place = true
  · exact Or.inl hms
  · refine Or.inr ?_
    have hm' : memberStanding (s.tasks.getD j default) w.place = false := by simpa using hms
    have hp' : ((s.tasks.getD j default).«at» != w.place) = true := by
      simpa using fun h => hp h.symm
    unfold invalidAgentWait invalidAgentWaitAt
    simp only [hti, hm', hp', Bool.not_true, Bool.not_false, Bool.or_true, Bool.true_and, Bool.and_true,
      Bool.false_eq_true, eq_self_iff_true, ↓reduceIte, Id.run_pure, Id.run_bind]
    split <;> first
      | decide
      | simp [Core.RunEnd, Core.EntrySuperseded, Id.run]

theorem tellEnded_shape (Y : Stepping) (ended : Notice) :
    ∃ tail, (tellEnded Y ended).effects = Y.effects ++ tail ∧ EndedTail ended tail ∧ (tellEnded Y ended).s.tasks = Y.s.tasks ∧
      (tellEnded Y ended).s.agentWaiters = Y.s.agentWaiters ∧ (tellEnded Y ended).s.childrenWait = Y.s.childrenWait ∧
      (tellEnded Y ended).s.owed = Y.s.owed := by
  unfold tellEnded
  split
  · rename_i h
    exact ⟨_, rfl, Or.inr ⟨by simpa [bne_iff_ne] using h, _, rfl, rfl, rfl⟩, rfl, rfl, rfl, rfl⟩
  · rename_i h
    exact ⟨[], by simp, Or.inl ⟨by simpa [bne_iff_ne] using h, rfl⟩, rfl, rfl, rfl, rfl⟩

theorem oweTail_shape (Y : Stepping) (O : Owe) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    let out := tellEnded (rememberRunningAgent (owe Y EffectOweTask O) t step claim) ended
    ∃ ot op tail, out.effects = Y.effects ++ [ot] ++ [op] ++ tail ∧ ot.kind = EffectOweTask ∧ ot.owe = O ∧
      OpenRight Y.s.issue Y.s.owner ot op ∧ EndedTail ended tail ∧
      out.s.agentWaiters = Y.s.agentWaiters ∧ out.s.tasks = Y.s.tasks ∧ out.s.childrenWait = Y.s.childrenWait := by
  intro out
  obtain ⟨ra, hra⟩ := remember_eq (owe Y EffectOweTask O) t step claim
  obtain ⟨tail, h1, h2, h3, h4, h5, -⟩ := tellEnded_shape (rememberRunningAgent (owe Y EffectOweTask O) t step claim) ended
  simp only [out, h1, h3, h4, h5]
  rw [hra]
  exact ⟨_, _, tail, rfl, rfl, rfl,
    ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl⟩, fun hk => absurd hk (show EffectOweTask ≠ EffectAwaitAgent by decide)⟩,
    h2, rfl, rfl, rfl⟩

theorem readyTail_shape (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) :
    let out := readyTail X t step claim mb c reason ended
    ∃ ot op tail, out.effects = X.effects ++ [ot] ++ [op] ++ tail ∧ ot.kind = EffectOweTask ∧
      ot.owe = { (default : Owe) with
        claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
        entry := max (highestEntry X.s.runs step.role) (roleEntry X.s.entries step.role) + 1, movedBack := mb,
        report := c, reason, groupReports := X.carry } ∧
      OpenRight X.s.issue X.s.owner ot op ∧ EndedTail ended tail ∧
      out.s.agentWaiters = X.s.agentWaiters ∧ out.s.tasks = X.s.tasks ∧ out.s.childrenWait = X.s.childrenWait := by
  intro out
  simp only [out]
  unfold readyTail
  dsimp only
  split
  · exact oweTail_shape _ _ t step claim ended
  · exact oweTail_shape _ _ t step claim ended

/-- What a ready entry adds after its withdrawal of held starts, `ws`, which leaves the queue `F`: the moots of the
tasks owed at its place and role, the owed start with its open, and the move's phase-finished notice. -/
theorem readyAfter_shape (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (Y : Stepping) (F : List AgentWaiter) (ws : List Effect)
    (hY : Y = { q with
      s.agentWaiters := F, s.lastEffect := q.s.lastEffect + Int64.ofNat ws.length, effects := q.effects ++ ws })
    (hws : ∀ x ∈ ws, MootOf q t step x) :
    let out := readyTail (mootOwed (rowsIf Y t step)
      (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded)
      t step claim mb c reason ended
    ∃ ms ot op tail, out.effects = q.effects ++ ms ++ [ot] ++ [op] ++ tail ∧ (∀ x ∈ ms, MootOf q t step x) ∧
      ot.kind = EffectOweTask ∧
      ot.owe = { (default : Owe) with
        claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
        entry := nextEntry q.s step.role, movedBack := mb, report := c, reason, groupReports := q.carry } ∧
      OpenRight q.s.issue q.s.owner ot op ∧ EndedTail ended tail ∧
      out.s.agentWaiters = F ∧ out.s.tasks = q.s.tasks ∧ out.s.childrenWait = q.s.childrenWait := by
  intro out
  simp only [out]
  obtain ⟨rows, hR⟩ := rowsIf_eq Y t step
  rw [hR]
  obtain ⟨ow, L, ms2, hM, hms2⟩ := mootOwed_eq { Y with s.rows := rows }
    (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  rw [hM]
  subst hY
  obtain ⟨ot, op, tail, h1, h2, h3, h4, h5, h6, h7, h8⟩ := readyTail_shape
    { { { q with
          s.agentWaiters := F, s.lastEffect := q.s.lastEffect + Int64.ofNat ws.length, effects := q.effects ++ ws } with
        s.rows := rows } with
      s.owed := ow, s.lastEffect := L, effects := q.effects ++ ws ++ ms2 }
    t step claim mb c reason ended
  refine ⟨ws ++ ms2, ot, op, tail, h1.trans (by simp only [List.append_assoc]), fun x hx => ?_, h2, h3, h4, h5, h6,
    h7, h8⟩
  rcases List.mem_append.1 hx with hx | hx
  · exact hws x hx
  · obtain ⟨o, ho, hm, hxe⟩ := hms2 x hx
    exact mootOf_owed ho hm hxe

/-- `enterReady` from a move, field by field. Its withdrawal is `enterReady_eq`'s: a task in no group loses every held
start, a member of a group only the wait at its own place (Go's `core/workflow/step.go:473-479`); why that keeps the
other members' waits, and why each wait it keeps stands or goes at the next reconciling pass, is said there. -/
theorem enterReady_shape (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (hm : step.phase ≠ Merging) :
    let out := enterReady q t step claim mb c reason ended false default
    ∃ ms ot op tail, out.effects = q.effects ++ ms ++ [ot] ++ [op] ++ tail ∧ (∀ x ∈ ms, MootOf q t step x) ∧
      ot.kind = EffectOweTask ∧
      ot.owe = { (default : Owe) with
        claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
        entry := nextEntry q.s step.role, movedBack := mb, report := c, reason, groupReports := q.carry } ∧
      OpenRight q.s.issue q.s.owner ot op ∧ EndedTail ended tail ∧
      out.s.agentWaiters = (if grouped t = true then
          q.s.agentWaiters.filter (fun w => !(w.task == t.id && w.place == t.«at»))
        else q.s.agentWaiters.filter (·.task != t.id)) ∧ out.s.tasks = q.s.tasks ∧
      out.s.childrenWait = q.s.childrenWait := by
  intro out
  simp only [out]
  rw [enterReady_eq q t step claim mb c reason ended hm]
  by_cases hg : grouped t = true
  · simp only [hg, eq_self_iff_true, ↓reduceIte]
    rw [mootAgentMember_spec]
    refine readyAfter_shape q t step claim mb c reason ended _ _ _ rfl (fun x hx => ?_)
    obtain ⟨w, hw, ht, he, hxe⟩ := waitWithdrawals_spec _ _ _ _ _ _ x hx
    simp only [Bool.and_eq_true, beq_iff_eq] at ht
    exact mootOf_wait hw ht.1 he hxe
  · simp only [hg, Bool.false_eq_true, ↓reduceIte]
    rw [mootAgentTask_spec]
    refine readyAfter_shape q t step claim mb c reason ended _ _ _ rfl (fun x hx => ?_)
    obtain ⟨w, hw, ht, he, hxe⟩ := startWithdrawals_spec _ _ _ _ _ _ x hx
    exact mootOf_wait hw ht he hxe

theorem keys_loop : ∀ (l : List OpenChild) (acc : List String),
    Id.run (forIn (m := Id) l acc fun child (r : List String) =>
      if (!r.contains child.key) = true then pure (ForInStep.yield (r ++ [child.key])) else pure (ForInStep.yield r)) =
    acc ++ ((l.map (·.key)).filter (fun k => !acc.contains k)).eraseDups
  | [], acc => by simp [List.eraseDups_nil]
  | c :: l, acc => by
    rw [List.forIn_cons]
    by_cases h : acc.contains c.key = true
    · simp only [h, Bool.not_true, Bool.false_eq_true, ↓reduceIte, pure_bind]
      rw [keys_loop l acc]
      simp only [List.map_cons, List.filter_cons, h, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    · simp only [h, Bool.not_false, ↓reduceIte, pure_bind]
      rw [keys_loop l (acc ++ [c.key])]
      have h' : acc.contains c.key = false := by simpa using h
      have hp : (fun k => !(acc ++ [c.key]).contains k) = (fun a => !a == c.key && !acc.contains a) := by
        funext k
        simp only [List.contains_append, List.contains_cons, List.contains_nil, Bool.or_false, Bool.not_or,
          Bool.and_comm]
      simp only [List.map_cons, List.filter_cons, h', Bool.not_false, ↓reduceIte, List.eraseDups_cons,
        List.filter_filter, List.append_assoc, List.singleton_append, hp]

theorem map_beforeWait (runs : List Run) (h : ¬ (runs.any fun run => !run.beforeWait) = true) :
    runs = runs.map fun r => { r with beforeWait := true } := by
  simp only [List.any_eq_true, Bool.not_eq_true', not_exists, not_and, Bool.not_eq_false] at h
  refine ((List.map_id runs).symm).trans (List.map_congr_left ?_)
  intro r hr
  have := h r hr
  cases r
  simp_all

theorem awaitChildren_shape (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (r : String)
    (ended : Notice) :
    let out := awaitChildren st ti t mb c r ended
    out.s.tasks = putTask st.s.tasks ti { t with state := TaskAwaitingChildren } ∧
    out.s.childrenWait = { owner := t.id, start := (stepAt t t.«at»).1.phase,
                           reason := childrenWaitReason st.s.issue (heldCause ended.phase ended.role mb ended.why)
                             st.s.openChildren,
                           since := st.«at», children := (st.s.openChildren.map (·.key)).eraseDups } ∧
    out.s.childrenWaitedAt = st.«at» ∧
    out.s.runs = st.s.runs.map (fun r => { r with beforeWait := true }) ∧
    out.s.agentWaiters = st.s.agentWaiters ∧ out.s.owed = st.s.owed ∧
    ∃ aw n, out.effects = st.effects ++ [aw] ++ [n] ∧ aw.kind = EffectAwaitChildren ∧
      aw.owe = { (default : Owe) with
        claim := claimOf st.s t t.«at», role := (stepAt t t.«at»).1.role, task := t.id, place := t.«at»,
        phase := (stepAt t t.«at»).1.phase, movedBack := mb, report := c, reason := r,
        groupReports := st.carry } ∧
      aw.notice = { (default : Notice) with why := heldCause ended.phase ended.role mb ended.why } ∧
      n.kind = EffectNotice ∧ n.notice.kind = NoticeAwaitingChildren ∧ n.notice.to = st.s.owner := by
  intro out
  have hk := keys_loop st.s.openChildren []
  simp only [List.nil_append, List.contains_nil, Bool.not_false] at hk
  rw [List.filter_eq_self.2 (fun _ _ => rfl)] at hk
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind] at hk
  simp only [out]
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, hk]
  split
  · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, _, _, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · rename_i h
    exact ⟨rfl, rfl, rfl, map_beforeWait _ h, rfl, rfl, _, _, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- What `enter` does where the agent of the step is busy: the row of the place, the withdrawal of the tasks owed
there, the wait for the agent, and the move's phase-finished notice. -/
def busyBlock (st : Stepping) (t : Task) (step : LineStep) (c : Handoff) (reason : String) (ended : Notice) :
    Stepping :=
  let X := mootOwed (rowsIf st t step) (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role)
    Core.EntrySuperseded
  tellEnded (waitAgent X t step
    { (default : Owe) with claim := step.claim, movedBack := true, report := c, reason, groupReports := X.carry }
    X.«at») ended

theorem busyBlock_shape (st : Stepping) (t : Task) (step : LineStep) (c : Handoff) (reason : String)
    (ended : Notice) :
    let out := busyBlock st t step c reason ended
    ∃ ms aa op tail w cmp,
      out.effects = st.effects ++ ms ++ [aa] ++ [op] ++ tail ∧ (∀ x ∈ ms, MootOf st t step x) ∧
      aa.kind = EffectAwaitAgent ∧
      aa.owe = { (default : Owe) with
        claim := step.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
        movedBack := true, report := c, reason, groupReports := st.carry } ∧
      OpenRight st.s.issue st.s.owner aa op ∧ EndedTail ended tail ∧
      out.s.agentWaiters = put (st.s.agentWaiters.filter (·.task != t.id)) w cmp ∧
      (∀ y : AgentWaiter, y.task ≠ t.id → cmp y w ≠ .eq) ∧
      w.start = aa.owe ∧ w.episode = aa.id ∧ w.task = t.id ∧ w.place = t.«at» ∧ w.role = step.role ∧
      w.claim = step.claim ∧ w.generation = st.s.generation ∧ w.since = st.«at» ∧ w.childrenHeld = false ∧
      w.agent = (agentOn step step.claim).planned ∧ w.claimAgent = (agentOn step step.claim).claim ∧
      out.s.tasks = putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with wait := WaitAgent } ∧
      out.s.childrenWait = st.s.childrenWait := by
  intro out
  simp only [out]
  unfold busyBlock
  obtain ⟨rows, hR⟩ := rowsIf_eq st t step
  rw [hR]
  obtain ⟨ow, L, ms1, hM, hms1⟩ := mootOwed_eq { st with s.rows := rows }
    (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  rw [hM]
  obtain ⟨ms2, aa, op, w, cmp, e1, e2, e3, e4, e5, e6, e7, w1, w2, w3, w4, w5, w6, w7, w8, w9, w10, w11, f1, f2, -,
    -, -, -, -⟩ := waitAgent_shape { st with
      s.rows := rows, s.owed := ow, s.lastEffect := L, effects := st.effects ++ ms1 } t step
      { (default : Owe) with claim := step.claim, movedBack := true, report := c, reason, groupReports := st.carry }
      st.«at»
  obtain ⟨tail, t1, t2, t3, t4, t5, -⟩ := tellEnded_shape (waitAgent { st with
      s.rows := rows, s.owed := ow, s.lastEffect := L, effects := st.effects ++ ms1 } t step
      { (default : Owe) with claim := step.claim, movedBack := true, report := c, reason, groupReports := st.carry }
      st.«at») ended
  refine ⟨ms1 ++ ms2, aa, op, tail, w, cmp, ?_, fun x hx => ?_, e3, e4, e5, t2, ?_, e7, w1, w2, w3, w4, w5, w6, w7,
    w8, w9, w10, w11, ?_, ?_⟩
  · rw [t1, e1]
    simp only [List.append_assoc]
  · rcases List.mem_append.1 hx with hx | hx
    · obtain ⟨o, ho, hm, hxe⟩ := hms1 x hx
      exact mootOf_owed ho hm hxe
    · obtain ⟨w, hw, ht, he, hxe⟩ := e2 x hx
      exact mootOf_wait hw ht he hxe
  · rw [t4, e6]
  · rw [t3, f1]
  · rw [t5, f2]

/-- `waitAgent` mints the withdrawals of the task's held starts, at most one per held start, then the `await_agent`,
whose id is the next one. -/
theorem waitAgent_id (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ ms aa op, (waitAgent q t step start since).effects = q.effects ++ ms ++ [aa] ++ [op] ∧
      aa.id = q.s.lastEffect + Int64.ofNat ms.length + 1 ∧ ms.length ≤ q.s.agentWaiters.length ∧
      (waitAgent q t step start since).s.lastEffect = q.s.lastEffect + Int64.ofNat ms.length + 1 + 1 ∧
      (waitAgent q t step start since).s.owed = q.s.owed := by
  unfold waitAgent
  simp only [Id.run_pure]
  rw [mootAgentTask_spec]
  dsimp only [emit]
  exact ⟨_, _, _, rfl, rfl, startWithdrawals_length _ _ _ _ _ _, rfl, rfl⟩

/-- The `await_agent` of a busy entry has the id after the entry's withdrawals: at most one per task owed and one per
held start. -/
theorem busyBlock_id (st : Stepping) (t : Task) (step : LineStep) (c : Handoff) (reason : String) (ended : Notice) :
    ∃ ms1 ms2 aa op tail,
      (busyBlock st t step c reason ended).effects = st.effects ++ ms1 ++ ms2 ++ [aa] ++ [op] ++ tail ∧
      EndedTail ended tail ∧ aa.id = st.s.lastEffect + Int64.ofNat ms1.length + Int64.ofNat ms2.length + 1 ∧
      ms1.length ≤ st.s.owed.length ∧ ms2.length ≤ st.s.agentWaiters.length := by
  unfold busyBlock
  dsimp only
  obtain ⟨rows, hR⟩ := rowsIf_eq st t step
  obtain ⟨ms1, h1e, h1l, h1n, -, -⟩ := mootOwed_ids (rowsIf st t step)
    (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  obtain ⟨ow, L, ms', hM, -⟩ := mootOwed_eq (rowsIf st t step)
    (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  have hXw : (mootOwed (rowsIf st t step) (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role)
      Core.EntrySuperseded).s.agentWaiters = st.s.agentWaiters := by
    rw [hM, hR]
  generalize mootOwed (rowsIf st t step) (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role)
    Core.EntrySuperseded = X at h1e h1l hXw ⊢
  obtain ⟨tail, t1, t2, -⟩ := tellEnded_shape (waitAgent X t step
    { (default : Owe) with claim := step.claim, movedBack := true, report := c, reason, groupReports := X.carry }
    X.«at») ended
  obtain ⟨ms2, aa, op, w1, w2, w3, -, -⟩ := waitAgent_id X t step
    { (default : Owe) with claim := step.claim, movedBack := true, report := c, reason, groupReports := X.carry }
    X.«at»
  rw [hR] at h1e h1l h1n
  refine ⟨ms1, ms2, aa, op, tail, ?_, t2, ?_, h1n, by rw [hXw] at w3; exact w3⟩
  · rw [t1, w1, h1e]
  · rw [w2, h1l]

/-! ## Ids minted only through `emit` -/

/-- `y` follows `x` with its effects no fewer and LastEffect raised by as many as were added. -/
def Grows (x y : Stepping) : Prop :=
  x.effects.length ≤ y.effects.length ∧
    y.s.lastEffect = x.s.lastEffect + Int64.ofNat (y.effects.length - x.effects.length)

theorem grows_app {x y : Stepping} {ms : List Effect} (h1 : y.effects = x.effects ++ ms)
    (h2 : y.s.lastEffect = x.s.lastEffect + Int64.ofNat ms.length) : Grows x y := by
  refine ⟨by rw [h1]; simp, ?_⟩
  rw [h2, h1, List.length_append, Nat.add_sub_cancel_left]

theorem grows_same {x y : Stepping} (h1 : y.effects.length = x.effects.length) (h2 : y.s.lastEffect = x.s.lastEffect) :
    Grows x y := by
  refine ⟨by omega, ?_⟩
  rw [h2, h1, Nat.sub_self]
  exact (Int64.add_zero _).symm

theorem grows_trans {x y z : Stepping} (h : Grows x y) (h' : Grows y z) : Grows x z := by
  refine ⟨Nat.le_trans h.1 h'.1, ?_⟩
  rw [h'.2, h.2, Int64.add_assoc, ← Int64.ofNat_add]
  have e : y.effects.length - x.effects.length + (z.effects.length - y.effects.length) =
      z.effects.length - x.effects.length := by
    have := h.1
    have := h'.1
    omega
  rw [e]

theorem grows_emit (x : Stepping) (E : Effect) : Grows x (emit x E).2 :=
  grows_app (ms := [{ E with id := x.s.lastEffect + 1 }]) rfl rfl

theorem grows_tellEnded (Y : Stepping) (ended : Notice) : Grows Y (tellEnded Y ended) := by
  unfold tellEnded
  split
  · exact grows_emit _ _
  · exact grows_same rfl rfl

theorem grows_owe (Y : Stepping) (kind : EffectKind) (O : Owe) : Grows Y (owe Y kind O) := by
  unfold owe
  exact grows_trans (grows_emit Y _) (grows_trans (grows_emit _ _) (grows_same rfl rfl))

theorem owe_owed (Y : Stepping) (kind : EffectKind) (O : Owe) :
    (owe Y kind O).s.owed.length = Y.s.owed.length + 1 := by
  unfold owe
  simp [emit]

theorem grows_remember (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    Grows q (rememberRunningAgent q t step claim) := by
  obtain ⟨ra, h⟩ := remember_eq q t step claim
  rw [h]
  exact grows_same rfl rfl

theorem grows_mootOwed (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) : Grows q (mootOwed q m by_) := by
  obtain ⟨ms, h1, h2, -⟩ := mootOwed_ids q m by_
  exact grows_app h1 h2

theorem grows_mootAgentTask (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    Grows q (mootAgentTask q task by_) := by
  rw [mootAgentTask_spec]
  exact grows_app rfl rfl

theorem grows_mootAgentMember (q : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    Grows q (mootAgentMember q task place by_) := by
  rw [mootAgentMember_spec]
  exact grows_app rfl rfl

theorem grows_rowsIf (X : Stepping) (t : Task) (step : LineStep) : Grows X (rowsIf X t step) := by
  obtain ⟨rows, h⟩ := rowsIf_eq X t step
  rw [h]
  exact grows_same rfl rfl

theorem grows_oweTail (Y : Stepping) (O : Owe) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    Grows Y (tellEnded (rememberRunningAgent (owe Y EffectOweTask O) t step claim) ended) :=
  grows_trans (grows_owe Y EffectOweTask O) (grows_trans (grows_remember _ t step claim) (grows_tellEnded _ ended))

theorem oweTail_owed (Y : Stepping) (O : Owe) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    (tellEnded (rememberRunningAgent (owe Y EffectOweTask O) t step claim) ended).s.owed.length =
      Y.s.owed.length + 1 := by
  obtain ⟨-, -, -, -, -, -, h⟩ := tellEnded_shape (rememberRunningAgent (owe Y EffectOweTask O) t step claim) ended
  obtain ⟨ra, hra⟩ := remember_eq (owe Y EffectOweTask O) t step claim
  rw [h, hra]
  exact owe_owed Y EffectOweTask O

theorem grows_readyTail (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) : Grows X (readyTail X t step claim mb c reason ended) := by
  unfold readyTail
  dsimp only
  split
  · refine grows_trans ?_ (grows_oweTail _ _ t step claim ended)
    exact grows_same rfl rfl
  · refine grows_trans ?_ (grows_oweTail _ _ t step claim ended)
    exact grows_same rfl rfl

theorem readyTail_owed (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) :
    (readyTail X t step claim mb c reason ended).s.owed.length = X.s.owed.length + 1 := by
  unfold readyTail
  dsimp only
  split
  · exact oweTail_owed _ _ t step claim ended
  · exact oweTail_owed _ _ t step claim ended

theorem grows_waitMember (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) : Grows q (waitMember q t place step start since) := by
  obtain ⟨ms, aa, op, h1, -, -, h4, -⟩ := waitMember_id q t place step start since
  refine grows_app (ms := ms ++ [aa] ++ [op]) (by rw [h1]; simp only [List.append_assoc]) ?_
  rw [h4]
  simp only [List.length_append, List.length_singleton, Int64.ofNat_add, Int64.add_assoc]
  rfl

theorem grows_waitAgent (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    Grows q (waitAgent q t step start since) := by
  obtain ⟨ms, aa, op, h1, -, -, h4, -⟩ := waitAgent_id q t step start since
  refine grows_app (ms := ms ++ [aa] ++ [op]) (by rw [h1]; simp only [List.append_assoc]) ?_
  rw [h4]
  simp only [List.length_append, List.length_singleton, Int64.ofNat_add, Int64.add_assoc]
  rfl

theorem grows_busyBlock (st : Stepping) (t : Task) (step : LineStep) (c : Handoff) (reason : String)
    (ended : Notice) : Grows st (busyBlock st t step c reason ended) := by
  unfold busyBlock
  dsimp only
  exact grows_trans (grows_rowsIf st t step) (grows_trans (grows_mootOwed _ _ _)
    (grows_trans (grows_waitAgent _ _ _ _ _) (grows_tellEnded _ ended)))

theorem grows_enterReady (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (hm : step.phase ≠ Merging) :
    Grows q (enterReady q t step claim mb c reason ended false default) := by
  rw [enterReady_eq q t step claim mb c reason ended hm]
  refine grows_trans ?_ (grows_trans (grows_rowsIf _ t step)
    (grows_trans (grows_mootOwed _ _ _) (grows_readyTail _ t step claim mb c reason ended)))
  split
  · exact grows_mootAgentMember q t.id t.«at» _
  · exact grows_mootAgentTask q t.id _

theorem length_put {α : Type} [Inhabited α] (l : List α) (v : α) (cmp : α → α → Ordering) :
    (put l v cmp).length ≤ l.length + 1 := by
  unfold put
  generalize binarySearchFunc l v cmp = r
  obtain ⟨i, found⟩ := r
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.length_append, List.length_take, List.length_cons,
      List.length_drop]
    omega
  · simp

/-- A busy entry's counts: ids minted only through `emit`, at most one withdrawal per task owed and per held start,
then its start, its open and the move's phase-finished notice; no more tasks owed, and at most one held start more. -/
theorem busyBlock_counts (st : Stepping) (t : Task) (step : LineStep) (c : Handoff) (reason : String)
    (ended : Notice) :
    let out := busyBlock st t step c reason ended
    Grows st out ∧ out.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length + 3 ∧
      out.s.owed.length ≤ st.s.owed.length ∧ out.s.agentWaiters.length ≤ st.s.agentWaiters.length + 1 := by
  intro out
  obtain ⟨ms1, ms2, aa, op, tail, h1, h2, -, h4, h5⟩ := busyBlock_id st t step c reason ended
  obtain ⟨-, -, -, -, w, cmp, -, -, -, -, -, -, e7, -⟩ := busyBlock_shape st t step c reason ended
  have htl : tail.length ≤ 1 := by
    rcases h2 with ⟨-, rfl⟩ | ⟨-, n, rfl, -⟩ <;> simp
  refine ⟨grows_busyBlock st t step c reason ended, ?_, ?_, ?_⟩
  · show (busyBlock st t step c reason ended).effects.length ≤ _
    rw [h1]
    simp only [List.length_append, List.length_singleton]
    omega
  · show (busyBlock st t step c reason ended).s.owed.length ≤ _
    unfold busyBlock
    dsimp only
    obtain ⟨-, -, -, -, hmo, -⟩ := mootOwed_ids (rowsIf st t step)
      (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    obtain ⟨rows, hR⟩ := rowsIf_eq st t step
    rw [hR] at hmo
    rw [hR]
    generalize mootOwed { st with s.rows := rows }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded = X at hmo ⊢
    obtain ⟨-, -, -, -, -, -, ho⟩ := tellEnded_shape (waitAgent X t step
      { (default : Owe) with claim := step.claim, movedBack := true, report := c, reason, groupReports := X.carry }
      X.«at») ended
    obtain ⟨-, -, -, -, -, -, -, hw⟩ := waitAgent_id X t step
      { (default : Owe) with claim := step.claim, movedBack := true, report := c, reason, groupReports := X.carry }
      X.«at»
    rw [ho, hw]
    exact hmo
  · show (busyBlock st t step c reason ended).s.agentWaiters.length ≤ _
    rw [e7]
    exact Nat.le_trans (length_put _ _ _) (Nat.add_le_add_right (List.length_filter_le _ _) 1)

/-- A ready entry's counts after a withdrawal of held starts `ws` that leaves the queue `F`, no longer than it was. -/
theorem readyAfter_counts (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (Y : Stepping) (F : List AgentWaiter) (ws : List Effect)
    (hY : Y = { q with
      s.agentWaiters := F, s.lastEffect := q.s.lastEffect + Int64.ofNat ws.length, effects := q.effects ++ ws })
    (hws : ws.length ≤ q.s.agentWaiters.length) (hF : F.length ≤ q.s.agentWaiters.length) :
    let out := readyTail (mootOwed (rowsIf Y t step)
      (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded)
      t step claim mb c reason ended
    Grows q out ∧ out.effects.length ≤ q.effects.length + q.s.owed.length + q.s.agentWaiters.length + 3 ∧
      out.s.owed.length ≤ q.s.owed.length + 1 ∧ out.s.agentWaiters.length ≤ q.s.agentWaiters.length := by
  intro out
  simp only [out]
  refine ⟨grows_trans ?_ (grows_trans (grows_rowsIf _ t step)
    (grows_trans (grows_mootOwed _ _ _) (grows_readyTail _ t step claim mb c reason ended))), ?_, ?_, ?_⟩
  · subst hY
    exact grows_app rfl rfl
  · obtain ⟨rows, hR⟩ := rowsIf_eq Y t step
    rw [hR]
    obtain ⟨ms, h1, -, h3, -, -⟩ := mootOwed_ids { Y with s.rows := rows }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    generalize mootOwed _ _ _ = X at h1
    obtain ⟨ot, op, tail, r1, -, -, -, r5, -⟩ := readyTail_shape X t step claim mb c reason ended
    have htl : tail.length ≤ 1 := by
      rcases r5 with ⟨-, rfl⟩ | ⟨-, n, rfl, -⟩ <;> simp
    rw [r1, h1]
    subst hY
    simp only [List.length_append, List.length_singleton] at h3 ⊢
    omega
  · obtain ⟨-, -, -, -, hmo, -⟩ := mootOwed_ids (rowsIf Y t step)
      (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    obtain ⟨rows, hR⟩ := rowsIf_eq Y t step
    have e : (rowsIf Y t step).s.owed = q.s.owed := by rw [hR, hY]
    rw [readyTail_owed]
    exact Nat.add_le_add_right (Nat.le_trans hmo (Nat.le_of_eq (congrArg List.length e))) 1
  · obtain ⟨rows, hR⟩ := rowsIf_eq Y t step
    rw [hR]
    obtain ⟨ow, L, ms2, hM, -⟩ := mootOwed_eq { Y with s.rows := rows }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    generalize hX : mootOwed { Y with s.rows := rows }
      (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded = X
    obtain ⟨-, -, -, -, -, -, -, -, h6, -, -⟩ := readyTail_shape X t step claim mb c reason ended
    rw [h6]
    have hXw : X.s.agentWaiters = Y.s.agentWaiters := by rw [← hX, hM]
    rw [hXw, hY]
    exact hF

/-- A ready entry's counts: ids minted only through `emit`, at most one withdrawal per held start and per task owed,
then the owed task, its open and the move's phase-finished notice; one task owed more at most, no held start more. -/
theorem enterReady_counts (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (hm : step.phase ≠ Merging) :
    let out := enterReady q t step claim mb c reason ended false default
    Grows q out ∧ out.effects.length ≤ q.effects.length + q.s.owed.length + q.s.agentWaiters.length + 3 ∧
      out.s.owed.length ≤ q.s.owed.length + 1 ∧ out.s.agentWaiters.length ≤ q.s.agentWaiters.length := by
  intro out
  simp only [out]
  rw [enterReady_eq q t step claim mb c reason ended hm]
  by_cases hg : grouped t = true
  · simp only [hg, eq_self_iff_true, ↓reduceIte]
    rw [mootAgentMember_spec]
    exact readyAfter_counts q t step claim mb c reason ended _ _ _ rfl
      (waitWithdrawals_length _ _ _ _ _ _) (List.length_filter_le _ _)
  · simp only [hg, Bool.false_eq_true, ↓reduceIte]
    rw [mootAgentTask_spec]
    exact readyAfter_counts q t step claim mb c reason ended _ _ _ rfl
      (startWithdrawals_length _ _ _ _ _ _) (List.length_filter_le _ _)

theorem holdsStart_working (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (r : String) (ended : Notice)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    holdsStart st t mb c r ended = if childrenHold st t ended.phase = true
      then (true, awaitChildren st (taskIndex st.s.tasks t.id).1 t mb c r ended) else (false, st) := by
  have hheld : (heldBefore t).2 = false := by
    unfold heldBefore
    have hr' : ((stepAt t t.«at»).1.phase == Retro) = false := by simpa using hr
    have hm' : ((stepAt t t.«at»).1.phase == Merging) = false := by simpa using hm
    simp [hr', hm']
  have hretro : (retroHoldOf st.s t).2 = false := by
    unfold retroHoldOf
    simp [hheld]
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, hretro, Bool.false_eq_true, ↓reduceIte, hheld,
    Bool.false_and]

/-- Entering `t`, moved back, where it stands in a group of joined steps at a step place and no children hold its
start: the group branch on the stepping that left the task's occupants and cleared an earlier sign-off. -/
theorem enter_group_eq (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hget : st.s.tasks.getD k default = t)
    (hg : (grouped t && isStepPlace t t.«at») = true)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging)
    (hc : childrenHold (forgetRunningAgent st t.id) t ended.phase = false) :
    enter st t true c reason ended =
      enterGroup (clearSignOff (forgetRunningAgent st t.id) t) t true c reason ended := by
  let pre := clearSignOff (forgetRunningAgent st t.id) t
  have ht : pre.s.tasks = st.s.tasks := by dsimp only [pre]; rw [clearSignOff_tasks, forgetRunningAgent_tasks]
  have hidx : (taskIndex pre.s.tasks t.id).1 = k := by rw [ht, hkk]
  have hre : pre.s.tasks.getD (taskIndex pre.s.tasks t.id).1 default = t := by rw [hidx, ht, hget]
  have hc' : childrenHold pre t ended.phase = false := by
    obtain ⟨rows, hr⟩ := clearSignOff_eq (forgetRunningAgent st t.id) t
    change childrenHold (clearSignOff (forgetRunningAgent st t.id) t) t ended.phase = false
    rw [hr]
    exact hc
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  rw [show holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t true c reason ended = _ from
    holdsStart_working pre t true c reason ended hr hm, hidx]
  simp only [hc', Bool.false_eq_true, ↓reduceIte, hre, hg] <;> rfl

theorem enter_cases (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hget : st.s.tasks.getD k default = t) (hG : grouped t = false)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    enter st t true c reason ended =
      if childrenHold (forgetRunningAgent st t.id) t ended.phase = true then
        rememberHeldRetroAgent (awaitChildren (forgetRunningAgent st t.id) k t true c reason ended) t.id
      else if agentBusy (forgetRunningAgent st t.id).s t (stepAt t t.«at»).1 (stepAt t t.«at»).1.claim = true then
        busyBlock (forgetRunningAgent st t.id) t (stepAt t t.«at»).1 c reason ended
      else enterReady (forgetRunningAgent st t.id) t (stepAt t t.«at»).1 (stepAt t t.«at»).1.claim true c reason
        ended false default := by
  have hidx : (taskIndex (forgetRunningAgent st t.id).s.tasks t.id).1 = k := by rw [forgetRunningAgent_tasks, hkk]
  have hre : (forgetRunningAgent st t.id).s.tasks.getD (taskIndex (forgetRunningAgent st t.id).s.tasks t.id).1
      default = t := by rw [hidx, forgetRunningAgent_tasks, hget]
  have ha' : ((stepAt t t.«at»).1.phase == Accepting) = false := by simpa using ha
  have hcl := fun s => claimOf_working s t t.«at» hr
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  rw [clearSignOff_of_ne _ t ha, holdsStart_working _ t true c reason ended hr hm, hidx]
  split
  · rfl
  · simp only [Bool.false_eq_true, ↓reduceIte, hre, hcl, ha', hG, Bool.false_and]
    split
    · unfold busyBlock rowsIf
      by_cases h : (enteredRow (forgetRunningAgent st t.id).s t (stepAt t t.«at»).1).2 = true
      · simp only [h, ↓reduceIte] <;> rfl
      · simp only [h, Bool.false_eq_true, ↓reduceIte] <;> rfl
    · rfl

/-- The start a busy member's wait holds (`enterMember`'s second case): its claim at its place, moved back as the move
says, the report and reason it carries, the input a failure returned it for, the group's reports, and the request for
a fresh session. -/
def memberWaitOwe (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String) (fd : FailedInput)
    (carry : List GroupReport) (fresh : Bool := false) : Owe :=
  { (default : Owe) with
    claim := claimOf st.s (memberView t p) p, movedBack := mb, report := c, reason, failed := fd,
    groupReports := carry, fresh }

/-- A member's entry where its agent is busy (`enterMember`'s second case): the row of its place, the withdrawals of
the tasks owed there, the member's wait for its agent (`waitMember`), and the notice it is told. -/
def memberBusyBlock (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String) (told : Notice)
    (fd : FailedInput) (fresh : Bool := false) : Stepping :=
  let X := mootOwed (rowsIf st (memberView t p) (stepAt t p).1)
    (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
  tellEnded (waitMember X t p (stepAt t p).1 (memberWaitOwe st t p mb c reason fd X.carry fresh) X.«at») told

private abbrev acceptingPrefix (st : Stepping) (t : Task) (p : Int64) : Stepping :=
  mootOwed (mootAgentMember st t.id p Core.EntrySuperseded)
    (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded

private theorem acceptingPrefix_frame (st : Stepping) (t : Task) (p : Int64) :
    let B := acceptingPrefix st t p
    Grows st B ∧ B.s.owed.length ≤ st.s.owed.length ∧
      B.s.agentWaiters = st.s.agentWaiters.filter (fun w => !(w.task == t.id && w.place == p)) ∧
      ∃ extra, B.effects = st.effects ++ extra ∧ extra.length ≤ st.s.owed.length + st.s.agentWaiters.length ∧
        ∀ f ∈ extra, f.kind = EffectMoot := by
  let X := mootAgentMember st t.id p Core.EntrySuperseded
  let m := fun o : Owed => o.task == t.id && o.place == p
  let w := fun w : AgentWaiter => w.task == t.id && w.place == p
  let ms := waitWithdrawals st.s.issue st.s.generation w Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters
  have hx := mootAgentMember_spec st t.id p Core.EntrySuperseded
  have hxe : X.effects = st.effects ++ ms := congrArg Stepping.effects hx
  have hxo : X.s.owed = st.s.owed := congrArg (·.s.owed) hx
  have hxw : X.s.agentWaiters = st.s.agentWaiters.filter (fun y => !w y) := congrArg (·.s.agentWaiters) hx
  obtain ⟨extra, he, -, hl, ho, hw, -⟩ := mootOwed_ids X m Core.EntrySuperseded
  obtain ⟨ow, L, extra', hb, hk⟩ := mootOwed_eq X m Core.EntrySuperseded
  have heq : extra' = extra := by
    have hh := congrArg Stepping.effects hb
    exact List.append_cancel_left (hh.symm.trans he)
  change Grows _ (mootOwed X m _) ∧ _
  refine ⟨grows_trans (grows_mootAgentMember st t.id p _) (grows_mootOwed X m _),
    by rw [← hxo]; exact ho, hw.trans hxw, ms ++ extra, by rw [he, hxe, List.append_assoc], ?_, ?_⟩
  · have hh := waitWithdrawals_length st.s.issue st.s.generation w Core.EntrySuperseded st.s.lastEffect
      st.s.agentWaiters
    rw [hxo] at hl
    change ms.length ≤ _ at hh
    simp only [List.length_append]
    omega
  · intro f hf
    rcases List.mem_append.1 hf with hf | hf
    · obtain ⟨_, _, _, _, h⟩ := waitWithdrawals_spec _ _ w _ _ _ f hf
      rw [h]
    · rw [← heq] at hf
      obtain ⟨_, _, _, h⟩ := hk f hf
      rw [h]

/-- A member's entry by its cause: an accepting member gets its run and owner notice unless that hand-off already
put the run; a busy member waits (`memberBusyBlock`); any other member starts at its place (`enterReady`). -/
theorem enterMember_cases (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (fresh : Bool := false) :
    enterMember st t p mb c reason told fa fd fresh =
      if ((stepAt t p).1.phase == Accepting) = true then
        let B := acceptingPrefix st t p
        let run : Run := { (default : Run) with
          task := t.id, place := p, role := (stepAt t p).1.role, claim := claimOf st.s (memberView t p) p }
        if fa && decide (run ∈ B.s.runs) then tellEnded B told
        else
          let Q := clearSignOff B (memberView t p)
          let notice : Notice := { (default : Notice) with
            to := Q.s.owner, kind := "owner-step-start", task := t.id, place := p, role := (stepAt t p).1.role,
            phase := (stepAt t p).1.phase, why := reason }
          (emit (tellEnded { Q with s.runs := putRun Q.s.runs run } told)
            { (default : Effect) with kind := EffectNotice, notice := notice }).2
      else if memberBusy st.s (memberView t p) (stepAt t p).1 (claimOf st.s (memberView t p) p) = true then
        memberBusyBlock st t p mb c reason told fd fresh
      else enterReady st (memberView t p) (stepAt t p).1 (claimOf st.s (memberView t p) p) mb c reason told fa fd fresh := by
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  by_cases ha : ((stepAt t p).1.phase == Accepting) = true
  · simp only [ha, ↓reduceIte]
    split
    · rfl
    · have howner : ∀ (q : Stepping), (tellEnded q told).s.owner = q.s.owner := by
        intro q
        unfold tellEnded
        split <;> rfl
      simp only [howner]
  · simp only [ha, Bool.false_eq_true, ↓reduceIte]
    by_cases hb : memberBusy st.s (memberView t p) (stepAt t p).1 (claimOf st.s (memberView t p) p) = true
    · simp only [hb, ↓reduceIte]
      unfold memberBusyBlock memberWaitOwe rowsIf
      by_cases h : (enteredRow st.s (memberView t p) (stepAt t p).1).2 = true
      · simp only [h, ↓reduceIte]
      · simp only [h, Bool.false_eq_true, ↓reduceIte]
    · simp only [hb, Bool.false_eq_true, ↓reduceIte]

/-- A busy member's entry mints, in order: the withdrawals of the tasks owed at its place, those of its own waits
there, its `await_agent`, its open, and the notice it is told. -/
theorem memberBusyBlock_id (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) :
    ∃ ms1 ms2 aa op tail,
      (memberBusyBlock st t p mb c reason told fd).effects = st.effects ++ ms1 ++ ms2 ++ [aa] ++ [op] ++ tail ∧
      EndedTail told tail ∧ ms1.length ≤ st.s.owed.length ∧ ms2.length ≤ st.s.agentWaiters.length := by
  unfold memberBusyBlock
  dsimp only
  obtain ⟨rows, hR⟩ := rowsIf_eq st (memberView t p) (stepAt t p).1
  obtain ⟨ms1, h1e, -, h1n, -, -⟩ := mootOwed_ids (rowsIf st (memberView t p) (stepAt t p).1)
    (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
  obtain ⟨ow, L, ms', hM, -⟩ := mootOwed_eq (rowsIf st (memberView t p) (stepAt t p).1)
    (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
  have hXw : (mootOwed (rowsIf st (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p)
      Core.EntrySuperseded).s.agentWaiters = st.s.agentWaiters := by
    rw [hM, hR]
  generalize mootOwed (rowsIf st (memberView t p) (stepAt t p).1)
    (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded = X at h1e hXw ⊢
  obtain ⟨tail, t1, t2, -⟩ := tellEnded_shape (waitMember X t p (stepAt t p).1
    (memberWaitOwe st t p mb c reason fd X.carry) X.«at») told
  obtain ⟨ms2, aa, op, w1, -, w3, -, -⟩ := waitMember_id X t p (stepAt t p).1
    (memberWaitOwe st t p mb c reason fd X.carry) X.«at»
  rw [hR] at h1e h1n
  refine ⟨ms1, ms2, aa, op, tail, ?_, t2, h1n, by rw [hXw] at w3; exact w3⟩
  rw [t1, w1, h1e]

/-- A busy member's entry mints ids only through `emit`: at most one withdrawal per task owed and per held start, its
start, its open and its notice; no more tasks owed, and at most one held start more. -/
theorem memberBusyBlock_counts (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) :
    Grows st (memberBusyBlock st t p mb c reason told fd) ∧
      (memberBusyBlock st t p mb c reason told fd).effects.length ≤
        st.effects.length + st.s.owed.length + st.s.agentWaiters.length + 3 ∧
      (memberBusyBlock st t p mb c reason told fd).s.owed.length ≤ st.s.owed.length ∧
      (memberBusyBlock st t p mb c reason told fd).s.agentWaiters.length ≤ st.s.agentWaiters.length + 1 := by
  obtain ⟨ms1, ms2, aa, op, tail, h1, h2, h4, h5⟩ := memberBusyBlock_id st t p mb c reason told fd
  have htl : tail.length ≤ 1 := by
    rcases h2 with ⟨-, rfl⟩ | ⟨-, n, rfl, -⟩ <;> simp
  refine ⟨?_, ?_, ?_, ?_⟩
  · unfold memberBusyBlock
    dsimp only
    exact grows_trans (grows_rowsIf st _ _) (grows_trans (grows_mootOwed _ _ _)
      (grows_trans (grows_waitMember _ _ _ _ _ _) (grows_tellEnded _ told)))
  · rw [h1]
    simp only [List.length_append, List.length_singleton]
    omega
  · unfold memberBusyBlock
    dsimp only
    obtain ⟨-, -, -, -, hmo, -⟩ := mootOwed_ids (rowsIf st (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
    obtain ⟨rows, hR⟩ := rowsIf_eq st (memberView t p) (stepAt t p).1
    rw [hR] at hmo
    rw [hR]
    generalize mootOwed { st with s.rows := rows }
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded = X at hmo ⊢
    obtain ⟨-, -, -, -, -, -, ho⟩ := tellEnded_shape (waitMember X t p (stepAt t p).1
      (memberWaitOwe st t p mb c reason fd X.carry) X.«at») told
    obtain ⟨-, -, -, -, -, -, -, hw⟩ := waitMember_id X t p (stepAt t p).1
      (memberWaitOwe st t p mb c reason fd X.carry) X.«at»
    rw [ho, hw]
    exact hmo
  · unfold memberBusyBlock
    dsimp only
    obtain ⟨rows, hR⟩ := rowsIf_eq st (memberView t p) (stepAt t p).1
    obtain ⟨ow, L, ms', hM, -⟩ := mootOwed_eq (rowsIf st (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
    have hXw : (mootOwed (rowsIf st (memberView t p) (stepAt t p).1)
        (fun o => o.task == t.id && o.place == p)
        Core.EntrySuperseded).s.agentWaiters = st.s.agentWaiters := by
      rw [hM, hR]
    generalize mootOwed (rowsIf st (memberView t p) (stepAt t p).1)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded = X at hXw ⊢
    obtain ⟨-, -, -, -, t4, -⟩ := tellEnded_shape (waitMember X t p (stepAt t p).1
      (memberWaitOwe st t p mb c reason fd X.carry) X.«at») told
    obtain ⟨-, -, -, _w, _cmp, -, -, -, -, -, e6, -⟩ := waitMember_shape X t p (stepAt t p).1
      (memberWaitOwe st t p mb c reason fd X.carry) X.«at»
    rw [t4, e6]
    refine Nat.le_trans (length_put _ _ _) (Nat.add_le_add_right ?_ 1)
    rw [← hXw]
    exact List.length_filter_le _ _

/-- A busy member's entry, field by field: the withdrawals of the tasks owed at its place and of its own waits there,
its `await_agent` at its place, its open, and the notice it is told; its wait in the agent queue; no task written. -/
theorem memberBusyBlock_shape (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) (fresh : Bool := false) :
    let out := memberBusyBlock st t p mb c reason told fd fresh
    ∃ ms aa op tail w cmp,
      out.effects = st.effects ++ ms ++ [aa] ++ [op] ++ tail ∧
      (∀ x ∈ ms, ∃ role : String, MootOf st (memberView t p) { (stepAt t p).1 with role := role } x) ∧
      aa.kind = EffectAwaitAgent ∧
      aa.owe = { (default : Owe) with
        claim := claimOf st.s (memberView t p) p, role := (stepAt t p).1.role, task := t.id, place := p,
        phase := (stepAt t p).1.phase, movedBack := mb, report := c, reason, failed := fd,
        groupReports := st.carry, fresh } ∧
      OpenRight st.s.issue st.s.owner aa op ∧ EndedTail told tail ∧
      out.s.agentWaiters = put (st.s.agentWaiters.filter (fun w => !(w.task == t.id && w.place == p))) w cmp ∧
      (∀ y : AgentWaiter, y.task ≠ t.id → cmp y w ≠ .eq) ∧
      w.start = aa.owe ∧ w.episode = aa.id ∧ w.task = t.id ∧ w.place = p ∧
      out.s.tasks = st.s.tasks ∧ out.s.childrenWait = st.s.childrenWait := by
  intro out
  simp only [out]
  unfold memberBusyBlock
  obtain ⟨rows, hR⟩ := rowsIf_eq st (memberView t p) (stepAt t p).1
  rw [hR]
  obtain ⟨ow, L, ms1, hM, hms1⟩ := mootOwed_eq { st with s.rows := rows }
    (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
  rw [hM]
  obtain ⟨ms2, aa, op, w, cmp, e1, e2, e3, e4, e5, e6, hcmp, w1, w2, w3, w4, -, -, -, -, -, -, -, f1, -, f2, -⟩ :=
    waitMember_shape { st with
      s.rows := rows, s.owed := ow, s.lastEffect := L, effects := st.effects ++ ms1 } t p (stepAt t p).1
      (memberWaitOwe st t p mb c reason fd st.carry fresh) st.«at»
  obtain ⟨tail, t1, t2, t3, t4, t5, -⟩ := tellEnded_shape (waitMember { st with
      s.rows := rows, s.owed := ow, s.lastEffect := L, effects := st.effects ++ ms1 } t p (stepAt t p).1
      (memberWaitOwe st t p mb c reason fd st.carry fresh) st.«at») told
  refine ⟨ms1 ++ ms2, aa, op, tail, w, cmp, ?_, fun x hx => ?_, e3, ?_, e5, t2, ?_, hcmp, w1, w2, w3, w4, ?_, ?_⟩
  · rw [t1, e1]
    simp only [List.append_assoc]
  · rcases List.mem_append.1 hx with hx | hx
    · obtain ⟨o, ho, hm, hxe⟩ := hms1 x hx
      exact ⟨o.role, mootOf_owed ho (by simp only [Bool.and_eq_true] at hm ⊢; exact ⟨hm, beq_self_eq_true _⟩) hxe⟩
    · obtain ⟨w', hw', ht, he, hxe⟩ := e2 x hx
      simp only [Bool.and_eq_true, beq_iff_eq] at ht
      exact ⟨(stepAt t p).1.role, mootOf_wait hw' ht.1 he hxe⟩
  · rw [e4]
    rfl
  · rw [t4, e6]
  · rw [t3, f1]
  · rw [t5, f2]

/-- A withdrawal an entry may emit is a moot. -/
theorem MootOf.kind_eq {st : Stepping} {t : Task} {step : LineStep} {x : Effect} (h : MootOf st t step x) :
    x.kind = EffectMoot := by
  rcases h with ⟨o, -, -, -, -, hx⟩ | ⟨w, -, -, -, hx⟩ <;> rw [hx]

/-- An effect of one of these kinds owes or holds a start. -/
def IsStartKind (e : Effect) : Prop :=
  e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent ∨ e.kind = EffectAwaitChildren

theorem not_isStartKind_of_kind {e : Effect} {k : EffectKind} (hk : e.kind = k) (h1 : k ≠ EffectOweTask)
    (h2 : k ≠ EffectAwaitAgent) (h3 : k ≠ EffectAwaitChildren) : ¬ IsStartKind e := by
  rintro (h | h | h) <;> rw [hk] at h
  · exact h1 h
  · exact h2 h
  · exact h3 h

theorem endedTail_not_start {told : Notice} {tail : List Effect} (h : EndedTail told tail) :
    ∀ e ∈ tail, ¬ IsStartKind e := by
  intro e he
  rcases h with ⟨-, rfl⟩ | ⟨-, n, rfl, hn, -⟩
  · cases he
  · rw [List.mem_singleton.1 he]
    exact not_isStartKind_of_kind hn (by decide) (by decide) (by decide)

/-- A member's entry, at a step that is not the merge, appends starts only of its task at its own place. -/
theorem enterMember_starts_at (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (hm : (stepAt t p).1.phase ≠ Merging) :
    ∃ A, (enterMember st t p mb c reason told false default).effects = st.effects ++ A ∧
      ∀ e ∈ A, IsStartKind e → e.owe.task = t.id ∧ e.owe.place = p := by
  rw [enterMember_cases]
  by_cases ha : ((stepAt t p).1.phase == Accepting) = true
  · simp only [ha, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    let run : Run := { (default : Run) with
      task := t.id, place := p, role := (stepAt t p).1.role, claim := claimOf st.s (memberView t p) p }
    let B := acceptingPrefix st t p
    let C := clearSignOff B (memberView t p)
    let q : Stepping := { C with s.runs := putRun C.s.runs run }
    let f : Effect := { (default : Effect) with
      kind := EffectNotice
      notice := { (default : Notice) with
        to := C.s.owner, kind := "owner-step-start", task := t.id, place := p, role := (stepAt t p).1.role
        phase := (stepAt t p).1.phase, why := reason } }
    let f' : Effect := { f with id := (tellEnded q told).s.lastEffect + 1 }
    obtain ⟨tail, t1, t2, -⟩ := tellEnded_shape q told
    obtain ⟨-, -, -, extra, hb, -, hkind⟩ := acceptingPrefix_frame st t p
    refine ⟨extra ++ (tail ++ [f']), ?_, fun e he hs => ?_⟩
    · change (tellEnded q told).effects ++ [f'] = st.effects ++ (extra ++ (tail ++ [f']))
      have hq : q.effects = st.effects ++ extra := (clearSignOff_effects B (memberView t p)).trans hb
      rw [t1, hq]
      simp only [List.append_assoc]
    · rcases List.mem_append.mp he with he | he
      · exact absurd hs (not_isStartKind_of_kind (hkind e he) (by decide) (by decide) (by decide))
      · rcases List.mem_append.mp he with he | he
        · exact absurd hs (endedTail_not_start t2 e he)
        · obtain rfl := List.mem_singleton.mp he
          exact (not_isStartKind_of_kind (k := EffectNotice) rfl (by decide) (by decide) (by decide) hs).elim
  · simp only [ha, Bool.false_eq_true, ↓reduceIte]
    by_cases hb : memberBusy st.s (memberView t p) (stepAt t p).1 (claimOf st.s (memberView t p) p) = true
    · simp only [hb, ↓reduceIte]
      obtain ⟨ms, aa, op, tail, -, -, h1, hms, -, hao, hor, ht, -⟩ :=
        memberBusyBlock_shape st t p mb c reason told default
      refine ⟨ms ++ [aa] ++ [op] ++ tail, by rw [h1]; simp only [List.append_assoc], fun e he hs => ?_⟩
      simp only [List.mem_append, List.mem_singleton] at he
      rcases he with ((he | rfl) | rfl) | he
      · obtain ⟨_, he⟩ := hms e he
        exact absurd hs (not_isStartKind_of_kind (MootOf.kind_eq he) (by decide) (by decide) (by decide))
      · rw [hao]
        exact ⟨rfl, rfl⟩
      · exact absurd hs (not_isStartKind_of_kind hor.1 (by decide) (by decide) (by decide))
      · exact absurd hs (endedTail_not_start ht e he)
    · simp only [hb, Bool.false_eq_true, ↓reduceIte]
      obtain ⟨ms, ot, op, tail, h1, hms, -, hot, hor, ht, -⟩ := enterReady_shape st (memberView t p) (stepAt t p).1
        (claimOf st.s (memberView t p) p) mb c reason told hm
      refine ⟨ms ++ [ot] ++ [op] ++ tail, by rw [h1]; simp only [List.append_assoc], fun e he hs => ?_⟩
      simp only [List.mem_append, List.mem_singleton] at he
      rcases he with ((he | rfl) | rfl) | he
      · exact absurd hs (not_isStartKind_of_kind (MootOf.kind_eq (hms e he)) (by decide) (by decide) (by decide))
      · rw [hot]
        exact ⟨rfl, rfl⟩
      · exact absurd hs (not_isStartKind_of_kind hor.1 (by decide) (by decide) (by decide))
      · exact absurd hs (endedTail_not_start ht e he)

/-- The members' entries append starts only of the task, each at a place of `ps`. -/
theorem enterMembers_starts_at (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), (∀ q ∈ ps, (stepAt t q).1.phase ≠ Merging) →
      ∃ A, (enterMembers st t mb c reason ps told).effects = st.effects ++ A ∧
        ∀ e ∈ A, IsStartKind e → e.owe.task = t.id ∧ e.owe.place ∈ ps
  | [], st, _, _ => ⟨[], by simp [enterMembers], fun e he => by cases he⟩
  | p :: ps, st, told, hm => by
    simp only [enterMembers]
    obtain ⟨A1, h1, s1⟩ := enterMember_starts_at st t p mb c reason told (hm p List.mem_cons_self)
    obtain ⟨A2, h2, s2⟩ := enterMembers_starts_at t mb c reason ps
      (enterMember st t p mb c reason told false default) default (fun q hq => hm q (List.mem_cons_of_mem _ hq))
    refine ⟨A1 ++ A2, by rw [h2, h1, List.append_assoc], fun e he hs => ?_⟩
    rcases List.mem_append.1 he with he | he
    · obtain ⟨ht, hp⟩ := s1 e he hs
      exact ⟨ht, by rw [hp]; exact List.mem_cons_self⟩
    · obtain ⟨ht, hp⟩ := s2 e he hs
      exact ⟨ht, List.mem_cons_of_mem _ hp⟩

/-- A group's entry at a step place: the withdrawals of the task's held starts and its first member's entry, at the
task's own place, come first; after them, every start is of the task at a later member's place (`groupAfter`). -/
theorem enterGroup_effects (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hs : isStepPlace t t.«at» = true) :
    ∃ rest, (enterGroup st t mb c reason ended).effects =
        (let B := endGroupEntryRuns st t ((groupOf t).getLastD t.«at»)
         (enterMember (mootAgentTask { B with
            s.tasks := putTask B.s.tasks (taskIndex B.s.tasks t.id).1 { t with groupTaken := [], groupReturnTo := 0 } }
          t.id Core.EntrySuperseded) { t with groupTaken := [], groupReturnTo := 0 } t.«at» mb c reason ended false
          default).effects) ++ rest ∧
      ∀ e ∈ rest, IsStartKind e → e.owe.task = t.id ∧ e.owe.place ∈ groupAfter t t.«at» := by
  have hps : groupOf t = t.«at» :: groupAfter t t.«at» := by
    unfold groupOf
    simp only [hs, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  have hm : ∀ q ∈ groupAfter t t.«at», (stepAt { t with groupTaken := [], groupReturnTo := 0 } q).1.phase ≠ Merging :=
    fun q hq => (isStepPlace_eq_true
      (mem_groupOf_isStepPlace (t := t) hs (by rw [hps]; exact List.mem_cons_of_mem _ hq))).2.2
  unfold enterGroup
  dsimp only
  simp only [hps, enterMembers]
  exact enterMembers_starts_at { t with groupTaken := [], groupReturnTo := 0 } mb c reason
    (groupAfter t t.«at») _ default hm

private theorem acceptingTail_counts (B : Stepping) (rows : List Row) (runs : List Run) (told : Notice) (f : Effect) :
    let X : Stepping := (emit (tellEnded { B with s.rows := rows, s.runs := runs } told) f).2
    Grows B X ∧ X.effects.length ≤ B.effects.length + 2 ∧
      X.s.owed = B.s.owed ∧ X.s.agentWaiters = B.s.agentWaiters := by
  let Y : Stepping := { B with s.rows := rows, s.runs := runs }
  let Z := tellEnded Y told
  obtain ⟨tail, he, htail, _, hw, _, ho⟩ := tellEnded_shape Y told
  have hl : tail.length ≤ 1 := by
    rcases htail with ⟨-, rfl⟩ | ⟨-, n, rfl, -⟩ <;> simp
  have hZ : Z.effects.length ≤ B.effects.length + 1 := by
    change (tellEnded Y told).effects.length ≤ Y.effects.length + 1
    rw [he, List.length_append]
    exact Nat.add_le_add_left hl _
  refine ⟨grows_trans (grows_same (x := B) (y := Y) rfl rfl)
    (grows_trans (grows_tellEnded Y told) (grows_emit Z f)), ?_, ho, hw⟩
  change (Z.effects ++ [_]).length ≤ _
  rw [List.length_append, List.length_singleton]
  exact Nat.add_le_add_right hZ 1

private theorem acceptingTail_waiters (B : Stepping) (rows : List Row) (runs : List Run) (told : Notice) (f : Effect) :
    (emit (tellEnded { B with s.rows := rows, s.runs := runs } told) f).2.s.agentWaiters = B.s.agentWaiters :=
  (acceptingTail_counts B rows runs told f).2.2.2

private theorem acceptingEntry_counts (st : Stepping) (t : Task) (p : Int64)
    (rows : List Row) (runs : List Run) (told : Notice) (f : Effect) :
    let B := acceptingPrefix st t p
    let X := (emit (tellEnded { B with s.rows := rows, s.runs := runs } told) f).2
    Grows st X ∧ X.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length + 3 ∧
      X.s.owed.length ≤ st.s.owed.length + 1 ∧ X.s.agentWaiters.length ≤ st.s.agentWaiters.length + 1 := by
  let B := acceptingPrefix st t p
  obtain ⟨gb, hbo, hbw, extra, he, hle, -⟩ := acceptingPrefix_frame st t p
  obtain ⟨g, l, ho, hw⟩ := acceptingTail_counts B rows runs told f
  have hbLen : B.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length := by
    change (acceptingPrefix st t p).effects.length ≤ _
    rw [he, List.length_append]
    omega
  refine ⟨grows_trans gb g, Nat.le_trans l (by omega), ?_, ?_⟩
  · exact Nat.le_trans (Nat.le_of_eq (congrArg List.length ho)) (Nat.le_trans hbo (Nat.le_succ _))
  · have hbLe : B.s.agentWaiters.length ≤ st.s.agentWaiters.length := by
      change (acceptingPrefix st t p).s.agentWaiters.length ≤ _
      rw [hbw]
      exact List.length_filter_le _ _
    exact Nat.le_trans (Nat.le_of_eq (congrArg List.length hw)) (Nat.le_trans hbLe (Nat.le_succ _))

/-- A member's entry mints ids only through `emit`: at most one withdrawal per task owed and per held start, its start,
its open and its notice; one task owed more at most, and one held start more at most. -/
theorem enterMember_counts (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (hm : (stepAt t p).1.phase ≠ Merging) :
    Grows st (enterMember st t p mb c reason told false default) ∧
      (enterMember st t p mb c reason told false default).effects.length ≤
        st.effects.length + st.s.owed.length + st.s.agentWaiters.length + 3 ∧
      (enterMember st t p mb c reason told false default).s.owed.length ≤ st.s.owed.length + 1 ∧
      (enterMember st t p mb c reason told false default).s.agentWaiters.length ≤ st.s.agentWaiters.length + 1 := by
  rw [enterMember_cases]
  by_cases ha : ((stepAt t p).1.phase == Accepting) = true
  · rw [if_pos ha, if_neg (by simp), clearSignOff_s]
    exact acceptingEntry_counts st t p _ _ told _
  · simp only [ha, Bool.false_eq_true, ↓reduceIte]
    by_cases hb : memberBusy st.s (memberView t p) (stepAt t p).1 (claimOf st.s (memberView t p) p) = true
    · simp only [hb, ↓reduceIte]
      obtain ⟨g, l, o, w⟩ := memberBusyBlock_counts st t p mb c reason told default
      exact ⟨g, l, Nat.le_trans o (Nat.le_succ _), w⟩
    · simp only [hb, Bool.false_eq_true, ↓reduceIte]
      obtain ⟨g, l, o, w⟩ := enterReady_counts st (memberView t p) (stepAt t p).1 (claimOf st.s (memberView t p) p)
        mb c reason told hm
      exact ⟨g, l, o, Nat.le_trans w (Nat.le_succ _)⟩

/-- The members' entries mint ids only through `emit`: each member at most one withdrawal per task owed and per held
start then, its start, its open and its notice; one task owed more and one held start more at most per member. -/
theorem enterMembers_counts (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), (∀ q ∈ ps, (stepAt t q).1.phase ≠ Merging) →
      Grows st (enterMembers st t mb c reason ps told) ∧
      (enterMembers st t mb c reason ps told).effects.length ≤
        st.effects.length + ps.length * (st.s.owed.length + st.s.agentWaiters.length + 2 * ps.length + 3) ∧
      (enterMembers st t mb c reason ps told).s.owed.length ≤ st.s.owed.length + ps.length ∧
      (enterMembers st t mb c reason ps told).s.agentWaiters.length ≤ st.s.agentWaiters.length + ps.length
  | [], st, _, _ => ⟨grows_same rfl rfl, by simp [enterMembers], by simp [enterMembers], by simp [enterMembers]⟩
  | p :: ps, st, told, hm => by
    simp only [enterMembers]
    obtain ⟨g1, e1, o1, w1⟩ := enterMember_counts st t p mb c reason told (hm p List.mem_cons_self)
    generalize enterMember st t p mb c reason told false default = X at g1 e1 o1 w1 ⊢
    obtain ⟨g2, e2, o2, w2⟩ := enterMembers_counts t mb c reason ps X default
      (fun q hq => hm q (List.mem_cons_of_mem _ hq))
    generalize enterMembers X t mb c reason ps default = Y at g2 e2 o2 w2 ⊢
    simp only [List.length_cons]
    refine ⟨grows_trans g1 g2, ?_, by omega, by omega⟩
    have hmul : ps.length * (X.s.owed.length + X.s.agentWaiters.length + 2 * ps.length + 3) ≤
        ps.length * (st.s.owed.length + st.s.agentWaiters.length + 2 * ps.length + 5) :=
      Nat.mul_le_mul_left _ (by omega)
    have hK : st.s.owed.length + st.s.agentWaiters.length + 2 * (ps.length + 1) + 3 =
        st.s.owed.length + st.s.agentWaiters.length + 2 * ps.length + 5 := by omega
    rw [hK, Nat.add_mul, Nat.one_mul]
    generalize ps.length * (X.s.owed.length + X.s.agentWaiters.length + 2 * ps.length + 3) = A at hmul e2
    generalize ps.length * (st.s.owed.length + st.s.agentWaiters.length + 2 * ps.length + 5) = B at hmul ⊢
    omega

private theorem retirement_fold_counts (named : Nat) :
    ∀ (rs : List OpenRun) (st : Stepping),
      let out := rs.foldl (endUnnamedGroupRun named) st
      Grows st out ∧ out.s.owed.length ≤ st.s.owed.length ∧
        out.effects.length + out.s.owed.length ≤ st.effects.length + st.s.owed.length + rs.length := by
  have one (st : Stepping) (r : OpenRun) :
      let out := endUnnamedGroupRun named st r
      Grows st out ∧ out.s.owed.length ≤ st.s.owed.length ∧
        out.effects.length + out.s.owed.length ≤ st.effects.length + st.s.owed.length + 1 := by
    dsimp only
    unfold endUnnamedGroupRun
    split
    · exact ⟨grows_same rfl rfl, Nat.le_refl _, by omega⟩
    · unfold endRunStopped
      dsimp only
      split
      · let M := mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd
        obtain ⟨ms, he, hl, -, -, -, hm⟩ := mootOwed_ids st
          (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd
        have ho := (mootOwed_ids st
          (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd)
        obtain ⟨_, _, _, _, hlO, _, _⟩ := ho
        refine ⟨grows_trans (grows_app he hl) (grows_emit M _), hlO, ?_⟩
        change (M.effects ++ [_]).length + M.s.owed.length ≤ _
        change M.effects = st.effects ++ ms at he
        change M.s.owed.length + ms.length ≤ st.s.owed.length at hm
        rw [he]
        simp only [List.length_append, List.length_singleton]
        omega
      · refine ⟨grows_emit st _, Nat.le_refl _, ?_⟩
        simp only [emit, List.length_append, List.length_singleton]
        omega
  intro rs
  induction rs with
  | nil => exact fun st => ⟨grows_same rfl rfl, Nat.le_refl _, by simp⟩
  | cons r rs ih =>
    intro st
    let B := endUnnamedGroupRun named st r
    have ⟨g1, o1, l1⟩ := one st r
    have ⟨g2, o2, l2⟩ := ih B
    change Grows st (rs.foldl (endUnnamedGroupRun named) B) ∧ _
    refine ⟨grows_trans g1 g2, Nat.le_trans o2 o1, ?_⟩
    change (rs.foldl (endUnnamedGroupRun named) B).effects.length +
      (rs.foldl (endUnnamedGroupRun named) B).s.owed.length ≤ _
    change B.effects.length + B.s.owed.length ≤ _ at l1
    simp only [List.length_cons]
    omega

private def groupEntryRun (generation : Int64) (t : Task) (r : OpenRun) : Bool :=
  r.task == t.id && r.generation == generation && groupStart t ≤ r.place && r.place ≤ (groupOf t).getLastD t.«at»

private def groupEntryRunCount (s : State) (t : Task) : Nat :=
  (s.openRuns.filter (groupEntryRun s.generation t)).length

private theorem add_entry_count (n a b w E F R : Nat) (hn : 0 < n) (hab : a ≤ b)
    (he : E + a ≤ F + b + R) :
    E + n * (a + w) ≤ F + n * (b + w) + R := by
  cases n with
  | zero => omega
  | succ n =>
    have h := Nat.mul_le_mul_left n (show a + w ≤ b + w by omega)
    simp only [Nat.succ_mul]
    omega

/-- A group entry also stops its old destination runs. Earlier withdrawals only consume owed rows already
included in the member bound. Each ordinary member can add at most one owed row or held start. -/
theorem enterGroup_counts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hs : isStepPlace t t.«at» = true) :
    Grows st (enterGroup st t mb c reason ended) ∧
      (enterGroup st t mb c reason ended).effects.length ≤ st.effects.length + st.s.agentWaiters.length +
        (groupOf t).length * (st.s.owed.length + st.s.agentWaiters.length + 2 * (groupOf t).length + 3) +
        groupEntryRunCount st.s t ∧
      (enterGroup st t mb c reason ended).s.owed.length ≤ st.s.owed.length + (groupOf t).length ∧
      (enterGroup st t mb c reason ended).s.agentWaiters.length ≤
        st.s.agentWaiters.length + (groupOf t).length := by
  let N := (groupOf t).length
  let U := { t with groupTaken := [], groupReturnTo := 0 }
  let B := endGroupEntryRuns st t ((groupOf t).getLastD t.«at»)
  let P : Stepping := { B with s.tasks := putTask B.s.tasks (taskIndex B.s.tasks t.id).1 U }
  let X := mootAgentTask P t.id Core.EntrySuperseded
  let Y := enterMembers X U mb c reason (groupOf t) ended
  have hm : ∀ q ∈ groupOf t, (stepAt U q).1.phase ≠ Merging := fun q hq =>
    (isStepPlace_eq_true (mem_groupOf_isStepPlace (t := t) hs hq)).2.2
  have hret := retirement_fold_counts st.effects.length (st.s.openRuns.filter (groupEntryRun st.s.generation t)) st
  have gB : Grows st B := hret.1
  have hBlen : B.effects.length + B.s.owed.length ≤
      st.effects.length + st.s.owed.length + groupEntryRunCount st.s t := hret.2.2
  have hBo : B.s.owed.length ≤ st.s.owed.length := hret.2.1
  have hBwait : P.s.agentWaiters = st.s.agentWaiters :=
    congrArg (·.s.agentWaiters) (Rows.endGroupEntryRuns_frame st t _).stepping
  obtain ⟨g2, e2, o2, w2⟩ := enterMembers_counts U mb c reason (groupOf t) X ended hm
  have hx := mootAgentTask_spec P t.id Core.EntrySuperseded
  have hXe : X.effects.length ≤ B.effects.length + st.s.agentWaiters.length := by
    have hl := startWithdrawals_length P.s.issue P.s.generation t.id Core.EntrySuperseded P.s.lastEffect
      P.s.agentWaiters
    unfold X
    rw [hx]
    change (B.effects ++ _).length ≤ _
    simp only [List.length_append]
    rw [← hBwait]
    exact Nat.add_le_add_left hl _
  have hXo : X.s.owed = B.s.owed := congrArg (·.s.owed) hx
  have hXw : X.s.agentWaiters.length ≤ st.s.agentWaiters.length := by
    unfold X
    rw [hx]
    change (P.s.agentWaiters.filter (·.task != t.id)).length ≤ _
    rw [hBwait]
    exact List.length_filter_le _ _
  have hN : 0 < N := by obtain ⟨ps, hp⟩ := groupOf_head t; unfold N; rw [hp]; simp
  have hparts : N * (X.s.owed.length + X.s.agentWaiters.length + 2 * N + 3) ≤
      N * (B.s.owed.length + (st.s.agentWaiters.length + 2 * N + 3)) :=
    Nat.mul_le_mul_left _ (by rw [hXo]; omega)
  have htotal := add_entry_count N B.s.owed.length st.s.owed.length
    (st.s.agentWaiters.length + 2 * N + 3) B.effects.length st.effects.length
    (groupEntryRunCount st.s t) hN hBo hBlen
  change Grows st Y ∧ Y.effects.length ≤ st.effects.length + st.s.agentWaiters.length +
      N * (st.s.owed.length + st.s.agentWaiters.length + 2 * N + 3) + groupEntryRunCount st.s t ∧
    Y.s.owed.length ≤ st.s.owed.length + N ∧ Y.s.agentWaiters.length ≤ st.s.agentWaiters.length + N
  change Y.effects.length ≤ X.effects.length + N * (X.s.owed.length + X.s.agentWaiters.length + 2 * N + 3) at e2
  change Y.s.owed.length ≤ X.s.owed.length + N at o2
  change Y.s.agentWaiters.length ≤ X.s.agentWaiters.length + N at w2
  refine ⟨grows_trans (grows_trans gB (grows_same (x := B) (y := P) rfl rfl))
    (grows_trans (grows_mootAgentTask P t.id _) g2), ?_, ?_, Nat.le_trans w2 (Nat.add_le_add_right hXw _)⟩
  · have hright : B.effects.length + N * (B.s.owed.length + (st.s.agentWaiters.length + 2 * N + 3)) ≤
        st.effects.length + N * (st.s.owed.length + st.s.agentWaiters.length + 2 * N + 3) +
          groupEntryRunCount st.s t := by
      simpa only [Nat.add_assoc] using htotal
    omega
  · rw [hXo] at o2
    exact Nat.le_trans o2 (Nat.add_le_add_right hBo _)

theorem busy_forget (st : Stepping) (t : Task) : Busy (forgetRunningAgent st t.id).s t ↔ Busy st.s t := by
  obtain ⟨ra, hra, h1, h2⟩ := forget_eq st t.id
  rw [hra]
  show Busy { st.s with runningAgents := ra } t ↔ Busy st.s t
  have key : ∀ a : AgentIdentity, RunsAs { st.s with runningAgents := ra } t.id a ↔ RunsAs st.s t.id a := by
    intro a
    unfold RunsAs
    by_cases hk : st.s.runningAgentsKnown = true
    · rw [ite_eq_left hk, ite_eq_left hk]
      exact ⟨fun ⟨o, ho, hp⟩ => ⟨o, h1 o ho, hp⟩, fun ⟨o, ho, hp⟩ => ⟨o, h2 o ho hp.1, hp⟩⟩
    · rw [ite_eq_right hk, ite_eq_right hk]
      exact Iff.rfl
  have key2 : ∀ a : AgentIdentity, WaitsAs { st.s with runningAgents := ra } t.id a ↔ WaitsAs st.s t.id a :=
    fun _ => Iff.rfl
  unfold Busy
  rw [key, key2]

theorem childrenHold_forget (st : Stepping) (t : Task) («from» : Phase) :
    childrenHold (forgetRunningAgent st t.id) t «from» = childrenHold st t «from» := by
  obtain ⟨ra, hra, -, -⟩ := forget_eq st t.id
  rw [hra]
  rfl

theorem childrenReason_eq (issue : String) («from» : Phase) (role : String) (mb : Bool) («open» : List OpenChild)
    (replaced : String) :
    childrenWaitReason issue (heldCause «from» role mb replaced) «open» =
      childrenReason issue «from» role mb «open» replaced := by
  unfold childrenWaitReason heldCause childrenReason openChildNames
  by_cases hrp : replaced = ""
  · subst hrp
    by_cases h : «from» = Reviewing
    · cases mb <;> simp [h] <;> rfl
    · have h' : («from» == Reviewing) = false := by simpa using h
      simp only [h', bne_self_eq_false, ne_eq, eq_self_iff_true, not_true_eq_false, Bool.false_and,
        Bool.false_eq_true, ↓reduceIte, h]
      rfl
  · have hb : (replaced != "") = true := by simpa using hrp
    simp only [hb, ↓reduceIte, ne_eq, hrp, not_false_eq_true]
    rfl

end EnterExact

open EnterExact

/-! ## Entering a task, by its cause -/

/-- Entering `t`, written at its index `k`, moved back, at a step place that is neither its acceptance, its retro nor
its merge (doc.go 602-654), by the cause that answers first:

* the open children hold its start (`ChildrenHold`, doc.go 647-649): `t` is awaiting_children, with every other field
  of it kept; ChildrenWait is `t`'s, the place's phase, the reason (`childrenReason`, doc.go 650-652), the step's time
  and the children's keys, each once; ChildrenWaitedAt is that time and every run is BeforeWait (doc.go 652-653); the
  step emits exactly `await_children`, naming the start without an entry (doc.go 289-290), with the move's reason, and
  the wait's cause in its notice (`heldCause`), and the awaiting-children notice to the Owner in place of the move's
  phase-finished notice (doc.go 653-654); no agent wait and nothing owed;
* else the agent of its step's claim is busy (`Busy`, doc.go 602-604): `t` keeps its state and every field but its
  Wait, which is "agent"; the step emits withdrawals of `t`'s own owes and waits only (`MootOf`), then exactly one
  `await_agent`, the start without an entry
  (doc.go 283-284), followed by its open (`OpenRight`, doc.go 302-307), then the move's phase-finished notice
  (doc.go 605-606); AgentWaiters holds one wait of `t`, whose Start is that start and whose Episode is that effect's
  id, every other wait it holds was there before and is of another task (doc.go 396, its earlier waits withdrawn),
  and every wait of another task stays; ChildrenWait is kept;
* else `t` is unchanged; the step emits withdrawals of `t`'s own owes and waits only (`MootOf`), then exactly one
  `owe_task` carrying the role's next entry
  (doc.go 614-619), followed by its open, then the move's phase-finished notice; AgentWaiters loses `t`'s waits and
  gains none, and ChildrenWait is kept.

In every case the step adds exactly one start of `t` and none of another task, that start carries the spec of the
rule (`specOf`), and every other task is unchanged. -/
theorem enter_exact (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t)
    (hG : grouped t = false)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    let out := enter st t true c reason ended
    let step := (stepAt t t.«at»).1
    (∀ i, starts i out = starts i st + one t.id i) ∧
    count (wrongStart (specOf st.s t c reason)) out = count (wrongStart (specOf st.s t c reason)) st ∧
    out.s.tasks.length = st.s.tasks.length ∧
    (∀ j, j ≠ k → out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    (ChildrenHold st.s t ended.phase →
      out.s.tasks.getD k default = { t with state := TaskAwaitingChildren } ∧
      out.s.childrenWait = { owner := t.id, start := step.phase,
                             reason := childrenReason st.s.issue ended.phase ended.role true st.s.openChildren
                               ended.why,
                             since := st.«at», children := (st.s.openChildren.map (·.key)).eraseDups } ∧
      out.s.childrenWaitedAt = st.«at» ∧ out.s.runs = st.s.runs.map (fun r => { r with beforeWait := true }) ∧
      out.s.agentWaiters = st.s.agentWaiters ∧ out.s.owed = st.s.owed ∧
      ∃ aw n, out.effects = st.effects ++ [aw, n] ∧ aw.kind = EffectAwaitChildren ∧
        aw.owe = { (default : Owe) with
          claim := step.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
          movedBack := true, report := c, reason, groupReports := st.carry } ∧
        aw.notice = { (default : Notice) with why := heldCause ended.phase ended.role true ended.why } ∧
        n.kind = EffectNotice ∧ n.notice.kind = NoticeAwaitingChildren ∧ n.notice.to = st.s.owner) ∧
    (¬ ChildrenHold st.s t ended.phase → Busy st.s t →
      out.s.tasks.getD k default = { t with wait := WaitAgent } ∧
      ∃ ms aa op tail w, out.effects = st.effects ++ ms ++ [aa, op] ++ tail ∧ (∀ x ∈ ms, MootOf st t step x) ∧
        aa.kind = EffectAwaitAgent ∧
        aa.owe = { (default : Owe) with
          claim := step.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
          movedBack := true, report := c, reason, groupReports := st.carry } ∧
        OpenRight st.s.issue st.s.owner aa op ∧ EndedTail ended tail ∧
        w ∈ out.s.agentWaiters ∧ w.start = aa.owe ∧ w.episode = aa.id ∧ w.task = t.id ∧ w.place = t.«at» ∧
        w.role = step.role ∧ w.claim = step.claim ∧ w.generation = st.s.generation ∧ w.since = st.«at» ∧
        w.childrenHeld = false ∧ w.agent = (agentOn step step.claim).planned ∧
        w.claimAgent = (agentOn step step.claim).claim ∧
        (∀ x ∈ out.s.agentWaiters, x = w ∨ x ∈ st.s.agentWaiters ∧ x.task ≠ t.id) ∧
        (∀ x ∈ st.s.agentWaiters, x.task ≠ t.id → x ∈ out.s.agentWaiters) ∧
        out.s.childrenWait = st.s.childrenWait) ∧
    (¬ ChildrenHold st.s t ended.phase → ¬ Busy st.s t →
      out.s.tasks.getD k default = t ∧
      ∃ ms ot op tail, out.effects = st.effects ++ ms ++ [ot, op] ++ tail ∧ (∀ x ∈ ms, MootOf st t step x) ∧
        ot.kind = EffectOweTask ∧
        ot.owe = { (default : Owe) with
          claim := step.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
          entry := nextEntry st.s step.role, movedBack := true, report := c, reason, groupReports := st.carry } ∧
        OpenRight st.s.issue st.s.owner ot op ∧ EndedTail ended tail ∧
        out.s.agentWaiters = st.s.agentWaiters.filter (·.task != t.id) ∧
        out.s.childrenWait = st.s.childrenWait) := by
  intro out step
  have hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default) := by rw [hkk, hget]
  have hfr := enter_frame st t true c reason ended hk
  rw [hkk] at hfr
  have hch : ChildrenHold st.s t ended.phase ↔ childrenHold (forgetRunningAgent st t.id) t ended.phase = true := by
    rw [childrenHold_forget]
    exact childrenHold_iff st t ended.phase (by omega)
  have hbusy : Busy st.s t ↔ agentBusy (forgetRunningAgent st t.id).s t step step.claim = true :=
    (busy_forget st t).symm.trans (busy_iff _ t)
  have hcases := enter_cases st t c reason ended k hkk hget hG ha hr hm
  obtain ⟨ra, hra, -, -⟩ := forget_eq st t.id
  refine ⟨fun i => starts_enter_exact i st t true c reason ended hk hG ha hr hm,
    wrong_enter st t c reason ended hk hG ha hr hm, hfr.1, hfr.2.1, fun hc => ?_, fun hc hb => ?_, fun hc hb => ?_⟩
  · simp only [out]
    rw [hcases, ite_eq_left (hch.1 hc), hra]
    obtain ⟨rh, hrh⟩ := rememberHeld_eq (awaitChildren { st with s.runningAgents := ra } k t true c reason ended)
      t.id
    rw [hrh]
    let Q : Stepping := { st with s.runningAgents := ra }
    obtain ⟨htasks, hchildren, hat, hruns, hw, ho, hshape⟩ :=
      EnterExact.awaitChildren_shape Q k t true c reason ended
    obtain ⟨aw, n, hae, hak, hao, han, hnk, hnn, hnt⟩ := hshape
    have hAE : (awaitChildren Q k t true c reason ended).effects = st.effects ++ [aw, n] := by
      rw [hae, List.append_assoc] <;> rfl
    refine ⟨?_, ?_, hat, hruns, hw, ho, aw, n, hAE, hak, ?_, han, hnk, hnn, hnt⟩
    · show (awaitChildren _ k t true c reason ended).s.tasks.getD k default = _
      rw [htasks]
      exact putTask_getD_same hkl
    · show (awaitChildren _ k t true c reason ended).s.childrenWait = _
      rw [hchildren, childrenReason_eq]
    · rw [hao, claimOf_working _ _ _ hr]
  · simp only [out]
    rw [hcases, ite_eq_right (fun h => hc (hch.2 h)), ite_eq_left (hbusy.1 hb), hra]
    obtain ⟨ms, aa, op, tail, w, cmp, e1, e2, e3, e4, e5, e6, e7, e8, w1, w2, w3, w4, w5, w6, w7, w8, w9, w10, w11,
      f1, f2⟩ := busyBlock_shape { st with s.runningAgents := ra } t step c reason ended
    have hmem := mem_put (st.s.agentWaiters.filter (·.task != t.id)) w cmp
    rw [← e7] at hmem
    refine ⟨?_, ms, aa, op, tail, w, ?_, e2, e3, e4, e5, e6, hmem.1, w1, w2, w3, w4, w5, w6, w7, w8, w9, w10, w11,
      fun x hx => ?_, fun x hx hxt => ?_, f2⟩
    · rw [f1]
      show (putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with wait := WaitAgent }).getD k default = _
      rw [hkk]
      exact putTask_getD_same hkl
    · rw [e1]
      simp only [List.append_assoc, List.singleton_append]
    · rcases hmem.2 x hx with hx | hx
      · exact Or.inr ⟨(List.mem_filter.1 hx).1, by simpa using (List.mem_filter.1 hx).2⟩
      · exact Or.inl hx
    · rw [e7]
      exact mem_put_of_ne (List.mem_filter.2 ⟨hx, by simpa using hxt⟩) (e8 x hxt)
  · simp only [out]
    rw [hcases, ite_eq_right (fun h => hc (hch.2 h)), ite_eq_right (fun h => hb (hbusy.2 h)), hra]
    obtain ⟨ms, ot, op, tail, e1, e2, e3, e4, e5, e6, f1, f2, f3⟩ :=
      enterReady_shape { st with s.runningAgents := ra } t step step.claim true c reason ended hm
    refine ⟨?_, ms, ot, op, tail, ?_, e2, e3, e4, e5, e6,
      by simpa only [hG, Bool.false_eq_true, ↓reduceIte] using f1, f3⟩
    · rw [f2]
      exact hget
    · rw [e1]
      simp only [List.append_assoc, List.singleton_append]

/-- info: 'Workflow.Rows.enter_exact' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_exact

/-! ## `MootOf` refuses the moot of another task's owe

Task `b` is owed at place 1 for the implementer; task `a` enters place 1 of an implementer's step. The moot of `b`'s
owe, as `mootOwed` writes it, is a moot (the clause `x.kind = EffectMoot` takes it), and `MootOf` refuses it; the
same moot of an owe of `a` there passes. -/

def mootCtlOwed (task : String) : Owed :=
  { effect := 7, claim := "c", task, place := 1, role := "implementer", entry := 3 }

def mootCtlState (task : String) : Stepping :=
  { s := { (default : State) with issue := "I", owed := [mootCtlOwed task] }, effects := [], «at» := 0 }

def mootCtlTask : Task := { (default : Task) with id := "a", «at» := 1 }

def mootCtlStep : LineStep := { (default : LineStep) with role := "implementer" }

def mootCtlMoot (task : String) : Effect := { (default : Effect) with
  id := 8, kind := EffectMoot,
  moot := { kind := ObligationStep, subject := subjectOf "I" task 1 "implementer" 3, episode := 7,
            by_ := Core.EntrySuperseded } }

theorem mootCtl_kind : (mootCtlMoot "b").kind = EffectMoot := rfl

theorem mootCtl_refused : ¬ MootOf (mootCtlState "b") mootCtlTask mootCtlStep (mootCtlMoot "b") := by decide

theorem mootCtl_own : MootOf (mootCtlState "a") mootCtlTask mootCtlStep (mootCtlMoot "a") := by decide

namespace EnterExact

/-! ## What a return of an input adds to its entry -/

theorem countP_put (p : AgentWaiter → Bool) (l : List AgentWaiter) (v : AgentWaiter)
    (cmp : AgentWaiter → AgentWaiter → Ordering) (hne : ∀ y ∈ l, cmp y v = .eq → p y = false) :
    (put l v cmp).countP p = l.countP p + (if p v = true then 1 else 0) := by
  have hf : (binarySearchFunc l v cmp).2 = true →
      (binarySearchFunc l v cmp).1 < l.length ∧ cmp (l.getD (binarySearchFunc l v cmp).1 default) v = .eq := by
    unfold binarySearchFunc
    simp only [Id.run_bind, Id.run_pure, Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq, imp_self]
  unfold put
  rcases hb : binarySearchFunc l v cmp with ⟨i, found⟩
  rw [hb] at hf
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte]
    rw [List.countP_append, List.countP_cons, ← Nat.add_assoc, ← List.countP_append, List.take_append_drop]
  · simp only [forall_const] at hf
    simp only [↓reduceIte]
    obtain ⟨hi, hc⟩ := hf
    have hp : p l[i] = false := by
      have := hne (l.getD i default) (by simp [List.getD_eq_getElem?_getD, hi]) hc
      simpa [List.getD_eq_getElem?_getD, hi] using this
    rw [List.countP_set hi, hp]
    simp

theorem countP_filter_of {α : Type} (l : List α) (p q : α → Bool) (h : ∀ a, p a = true → q a = true) :
    (l.filter q).countP p = l.countP p := by
  rw [List.countP_filter]
  congr 1
  funext a
  cases hp : p a
  · rfl
  · simp [h a hp]

/-- A member's entry, at a step that is not the merge, keeps every wait of another task, and as many of each. -/
theorem enterMember_waiters (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (hm : (stepAt t p).1.phase ≠ Merging) :
    (∀ y ∈ st.s.agentWaiters, y.task ≠ t.id →
      y ∈ (enterMember st t p mb c reason told false default).s.agentWaiters) ∧
    ∀ T, T ≠ t.id → (enterMember st t p mb c reason told false default).s.agentWaiters.countP (·.task == T) =
      st.s.agentWaiters.countP (·.task == T) := by
  rw [enterMember_cases]
  by_cases ha : ((stepAt t p).1.phase == Accepting) = true
  · rw [if_pos ha, if_neg (by simp)]
    obtain ⟨-, -, hw, -⟩ := acceptingPrefix_frame st t p
    rw [clearSignOff_s, acceptingTail_waiters, hw]
    refine ⟨fun y hy hyt => List.mem_filter.2 ⟨hy, by simp [hyt]⟩, fun T hT => ?_⟩
    exact countP_filter_of _ _ _ (fun a ha => by simp only [beq_iff_eq] at ha; simp [ha, hT])
  · simp only [ha, Bool.false_eq_true, ↓reduceIte]
    by_cases hb : memberBusy st.s (memberView t p) (stepAt t p).1 (claimOf st.s (memberView t p) p) = true
    · simp only [hb, ↓reduceIte]
      obtain ⟨-, -, -, -, w, cmp, -, -, -, -, -, -, hw, hcmp, -, -, hwt, -⟩ :=
        memberBusyBlock_shape st t p mb c reason told default
      rw [hw]
      refine ⟨fun y hy hyt => mem_put_of_ne (List.mem_filter.2 ⟨hy, by simp [hyt]⟩) (hcmp y hyt), fun T hT => ?_⟩
      have hne : ∀ y ∈ st.s.agentWaiters.filter (fun w => !(w.task == t.id && w.place == p)),
          cmp y w = .eq → (y.task == T) = false := by
        intro y _ he
        by_cases hyt : y.task = t.id
        · simp [hyt, Ne.symm hT]
        · exact absurd he (hcmp y hyt)
      have hsub : ∀ a : AgentWaiter, (a.task == T) = true → (!(a.task == t.id && a.place == p)) = true := by
        intro a ha'
        simp only [beq_iff_eq] at ha'
        simp [ha', hT]
      rw [countP_put _ _ _ _ hne, countP_filter_of _ _ _ hsub]
      simp [hwt, Ne.symm hT]
    · simp only [hb, Bool.false_eq_true, ↓reduceIte]
      obtain ⟨-, -, -, -, -, -, -, -, -, -, hw, -⟩ := enterReady_shape st (memberView t p) (stepAt t p).1
        (claimOf st.s (memberView t p) p) mb c reason told hm
      rw [hw]
      split
      · refine ⟨fun y hy hyt => List.mem_filter.2 ⟨hy, by simp [memberView, hyt]⟩, fun T hT => ?_⟩
        refine countP_filter_of _ _ _ (fun a ha' => ?_)
        simp only [beq_iff_eq] at ha'
        simp [memberView, ha', hT]
      · refine ⟨fun y hy hyt => List.mem_filter.2 ⟨hy, by simp [memberView, hyt]⟩, fun T hT => ?_⟩
        refine countP_filter_of _ _ _ (fun a ha' => ?_)
        simp only [beq_iff_eq] at ha'
        simp [memberView, ha', hT]

/-- The members' entries keep every wait of another task, and as many of each. -/
theorem enterMembers_waiters (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), (∀ q ∈ ps, (stepAt t q).1.phase ≠ Merging) →
      (∀ y ∈ st.s.agentWaiters, y.task ≠ t.id → y ∈ (enterMembers st t mb c reason ps told).s.agentWaiters) ∧
      ∀ T, T ≠ t.id → (enterMembers st t mb c reason ps told).s.agentWaiters.countP (·.task == T) =
        st.s.agentWaiters.countP (·.task == T)
  | [], _, _, _ => ⟨fun y hy _ => hy, fun _ _ => rfl⟩
  | p :: ps, st, told, hm => by
    simp only [enterMembers]
    obtain ⟨m1, c1⟩ := enterMember_waiters st t p mb c reason told (hm p List.mem_cons_self)
    obtain ⟨m2, c2⟩ := enterMembers_waiters t mb c reason ps (enterMember st t p mb c reason told false default)
      default (fun q hq => hm q (List.mem_cons_of_mem _ hq))
    exact ⟨fun y hy hyt => m2 y (m1 y hy hyt) hyt, fun T hT => (c2 T hT).trans (c1 T hT)⟩

/-- A group's entry keeps every wait of another task, and as many of each: its withdrawals take the task's own waits
only, and so do its members' entries. -/
theorem enterGroup_waiters (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hs : isStepPlace t t.«at» = true) :
    (∀ y ∈ st.s.agentWaiters, y.task ≠ t.id → y ∈ (enterGroup st t mb c reason ended).s.agentWaiters) ∧
    ∀ T, T ≠ t.id → (enterGroup st t mb c reason ended).s.agentWaiters.countP (·.task == T) =
      st.s.agentWaiters.countP (·.task == T) := by
  let B := endGroupEntryRuns st t ((groupOf t).getLastD t.«at»)
  let U := { t with groupTaken := [], groupReturnTo := 0 }
  let P : Stepping := { B with s.tasks := putTask B.s.tasks (taskIndex B.s.tasks t.id).1 U }
  let X := mootAgentTask P t.id Core.EntrySuperseded
  have hw : P.s.agentWaiters = st.s.agentWaiters :=
    congrArg (·.s.agentWaiters) (Rows.endGroupEntryRuns_frame st t _).stepping
  have hm : ∀ q ∈ groupOf t, (stepAt U q).1.phase ≠ Merging :=
    fun q hq => (isStepPlace_eq_true (mem_groupOf_isStepPlace (t := t) hs hq)).2.2
  obtain ⟨m2, c2⟩ := enterMembers_waiters U mb c reason (groupOf t) X ended hm
  change (∀ y ∈ st.s.agentWaiters, y.task ≠ t.id →
    y ∈ (enterMembers X U mb c reason (groupOf t) ended).s.agentWaiters) ∧ _
  have hXw : X.s.agentWaiters = st.s.agentWaiters.filter (·.task != t.id) := by
    unfold X
    rw [mootAgentTask_spec]
    change P.s.agentWaiters.filter (·.task != t.id) = _
    rw [hw]
  refine ⟨fun y hy hyt => m2 y (by rw [hXw]; exact List.mem_filter.2 ⟨hy, by simpa using hyt⟩) hyt,
    fun T hT => (c2 T hT).trans ?_⟩
  rw [hXw]
  exact countP_filter_of _ _ _ (fun a ha => by simp only [beq_iff_eq] at ha; simp [ha, hT])

/-! ### What a step mints: its ids, and the episodes of its held starts

A grouped return mints its ids through `emit` as every step does, and gives each held start it opens the id of the
`await_agent` that opened it. `Mints` says so for a run of steps, so that `IdsBelow` holds after it (`idsBelow_mints`)
and no id it mints is the episode of a held start from before it (`fresh_mints`). -/

/-- The effects `m` are numbered one after another from `L`: the `j`-th has the id `L + (j + 1)`, as `emit` gives them
(doc.go:16-18). -/
def Numbered (L : Int64) (m : List Effect) : Prop := ∀ j, j < m.length → (m.getD j default).id = L + Int64.ofNat (j + 1)

theorem numbered_nil (L : Int64) : Numbered L [] := fun j hj => absurd hj (Nat.not_lt_zero j)

theorem numbered_singleton {L : Int64} {e : Effect} (h : e.id = L + 1) : Numbered L [e] := by
  intro j hj
  match j, hj with
  | 0, _ => exact h

theorem numbered_append {L : Int64} {m1 m2 : List Effect} (h1 : Numbered L m1)
    (h2 : Numbered (L + Int64.ofNat m1.length) m2) : Numbered L (m1 ++ m2) := by
  intro j hj
  rw [List.length_append] at hj
  rw [List.getD_eq_getElem?_getD]
  by_cases hj1 : j < m1.length
  · rw [List.getElem?_append_left hj1, ← List.getD_eq_getElem?_getD]
    exact h1 j hj1
  · rw [List.getElem?_append_right (by omega), ← List.getD_eq_getElem?_getD, h2 _ (by omega), Int64.add_assoc,
      ← Int64.ofNat_add, show m1.length + (j - m1.length + 1) = j + 1 by omega]

/-- Writing an effect of the same id at an index keeps the numbering. -/
theorem numbered_set {L : Int64} {m : List Effect} (h : Numbered L m) (k : Nat) {v : Effect}
    (hv : k < m.length → v.id = (m.getD k default).id) : Numbered L (m.set k v) := by
  intro j hj
  rw [List.length_set] at hj
  by_cases hjk : j = k
  · subst hjk
    rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hj, Option.getD_some, hv hj]
    exact h j hj
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hjk), ← List.getD_eq_getElem?_getD]
    exact h j hj

/-- Each effect of a numbered list has one of its ids. -/
theorem Numbered.ids {L : Int64} {m : List Effect} (h : Numbered L m) :
    ∀ e ∈ m, ∃ k, 1 ≤ k ∧ k ≤ m.length ∧ e.id = L + Int64.ofNat k := by
  intro e he
  obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 he
  refine ⟨j + 1, by omega, by omega, ?_⟩
  have := h j hj
  rwa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some] at this

theorem ofNat_succ_add (L : Int64) (n : Nat) : L + Int64.ofNat n + 1 = L + Int64.ofNat (n + 1) := by
  rw [Int64.ofNat_add, ← Int64.add_assoc]
  rfl

/-- Ids numbered one after another from a last id at or above 0 cannot wrap without passing an id at or below 0: where
every one is above 0, none wraps (CHECK's ruling of 2026-12-21 03:16Z, the episode wrap: a wrap needs about 2^64
withdrawals in one step; the store keeps only ids above 0, `IdsPositive`). -/
theorem room_of_positive {L : Int64} {m : List Effect} (h0 : 0 ≤ L.toInt) (h : Numbered L m)
    (hp : ∀ e ∈ m, 0 < e.id) : L.toInt + m.length ≤ 2 ^ 63 - 1 := by
  have hmax : Int64.maxValue.toInt = 2 ^ 63 - 1 := by decide
  have key : ∀ j, j ≤ m.length → L.toInt + j ≤ 2 ^ 63 - 1 := by
    intro j
    induction j with
    | zero => intro _; have := Int64.toInt_le L; omega
    | succ j ih =>
      intro hj
      have hj' := ih (by omega)
      by_cases hlt : L.toInt + j < 2 ^ 63 - 1
      · omega
      · exfalso
        have hmem : m.getD j default ∈ m := by
          rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by omega : j < m.length), Option.getD_some]
          exact List.getElem_mem _
        have hpos := hp _ hmem
        rw [h j (by omega), ← ofNat_succ_add] at hpos
        have hpos' := Int64.lt_iff_toInt_lt.1 hpos
        have h1 : (L + Int64.ofNat j).toInt = L.toInt + j := toInt_add_ofNat L j h0 (by omega)
        rcases toInt_add_one_cases (L + Int64.ofNat j) with h2 | ⟨-, h2⟩
        · have := Int64.toInt_le (L + Int64.ofNat j + 1)
          omega
        · rw [h2] at hpos'
          simp only [Int64.toInt_zero] at hpos'
          omega
  exact key m.length (Nat.le_refl _)

/-- What `b` mints beyond `a`: `a`'s effects with `more` appended and as many ids minted, the appended effects numbered
one after another from `a`'s last id (`Numbered`); and every held start of `b` has the episode of one of `a`'s, or one
of those ids. -/
def Mints (a b : Stepping) : Prop :=
  ∃ more : List Effect, b.effects = a.effects ++ more ∧ b.s.lastEffect = a.s.lastEffect + Int64.ofNat more.length ∧
    Numbered a.s.lastEffect more ∧
    ∀ w ∈ b.s.agentWaiters, (∃ w0 ∈ a.s.agentWaiters, w.episode = w0.episode) ∨
      ∃ k, 1 ≤ k ∧ k ≤ more.length ∧ w.episode = a.s.lastEffect + Int64.ofNat k

theorem mints_same {a b : Stepping} (he : b.effects = a.effects) (hl : b.s.lastEffect = a.s.lastEffect)
    (hw : ∀ w ∈ b.s.agentWaiters, ∃ w0 ∈ a.s.agentWaiters, w.episode = w0.episode) : Mints a b :=
  ⟨[], by rw [he, List.append_nil], by rw [hl, List.length_nil, show Int64.ofNat 0 = 0 from rfl, Int64.add_zero],
    numbered_nil _, fun w hw' => Or.inl (hw w hw')⟩

theorem mints_refl (a : Stepping) : Mints a a := mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩

theorem mints_trans {a b c : Stepping} (h1 : Mints a b) (h2 : Mints b c) : Mints a c := by
  obtain ⟨m1, e1, l1, i1, w1⟩ := h1
  obtain ⟨m2, e2, l2, i2, w2⟩ := h2
  have hk : ∀ k, b.s.lastEffect + Int64.ofNat k = a.s.lastEffect + Int64.ofNat (m1.length + k) := by
    intro k
    rw [l1, Int64.ofNat_add, Int64.add_assoc]
  refine ⟨m1 ++ m2, by rw [e2, e1, List.append_assoc], ?_, numbered_append i1 (by rw [← l1]; exact i2),
    fun w hw => ?_⟩
  · rw [l2, hk, List.length_append]
  · rcases w2 w hw with ⟨w0, hw0, he⟩ | ⟨k, k1, k2, hk'⟩
    · rcases w1 w0 hw0 with ⟨w1', hw1, he1⟩ | ⟨k, k1, k2, hk''⟩
      · exact Or.inl ⟨w1', hw1, he.trans he1⟩
      · exact Or.inr ⟨k, k1, by simp only [List.length_append]; omega, he.trans hk''⟩
    · exact Or.inr ⟨m1.length + k, by omega, by simp only [List.length_append]; omega, by rw [hk', hk]⟩

theorem mints_emit (st : Stepping) (e : Effect) : Mints st (emit st e).2 :=
  ⟨[{ e with id := st.s.lastEffect + 1 }], rfl, rfl, numbered_singleton rfl, fun w hw => Or.inl ⟨w, hw, rfl⟩⟩

/-- The minted ids of a run of steps that keeps every id above 0, from a last id at or above 0, do not wrap. -/
theorem Mints.room {a b : Stepping} (h : Mints a b) (h0 : 0 ≤ a.s.lastEffect.toInt)
    (hp : ∀ e ∈ b.effects.drop a.effects.length, 0 < e.id) :
    a.s.lastEffect.toInt + ((b.effects.length - a.effects.length : Nat) : Int) ≤ 2 ^ 63 - 1 := by
  obtain ⟨more, e1, -, i1, -⟩ := h
  have hd : b.effects.drop a.effects.length = more := by rw [e1, List.drop_left]
  have hlen : b.effects.length - a.effects.length = more.length := by rw [e1, List.length_append]; omega
  rw [hd] at hp
  rw [hlen]
  exact room_of_positive h0 i1 hp

theorem mints_tellEnded (Y : Stepping) (ended : Notice) : Mints Y (tellEnded Y ended) := by
  unfold tellEnded
  split
  · exact mints_emit _ _
  · exact mints_refl _

theorem mints_owe (Y : Stepping) (kind : EffectKind) (O : Owe) : Mints Y (owe Y kind O) := by
  unfold owe
  exact mints_trans (mints_emit Y _) (mints_trans (mints_emit _ _) (mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩))

theorem mints_remember (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    Mints q (rememberRunningAgent q t step claim) := by
  obtain ⟨ra, h⟩ := remember_eq q t step claim
  rw [h]
  exact mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩

theorem mints_rowsIf (X : Stepping) (t : Task) (step : LineStep) : Mints X (rowsIf X t step) := by
  obtain ⟨rows, h⟩ := rowsIf_eq X t step
  rw [h]
  exact mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩

theorem mints_forget (q : Stepping) (task : String) : Mints q (forgetRunningAgent q task) := by
  unfold forgetRunningAgent
  split
  · exact mints_refl _
  · split
    · exact mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩
    · exact mints_refl _

theorem mints_mootOwed (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) : Mints q (mootOwed q m by_) := by
  let P : List Owed → Stepping × List Owed → Prop := fun _ r => Mints q r.1
  unfold mootOwed
  simp only [Id.run_bind]
  generalize hr : (forIn q.s.owed (q, ([] : List Owed)) _ : Id (Stepping × List Owed)) = r
  have hP : P q.s.owed r := by
    rw [← hr]
    refine forIn_prefix _ _ _ P (mints_refl q) ?_
    intro done o rest b _ hb
    split
    · exact ⟨_, rfl, hb⟩
    · exact ⟨_, rfl, mints_trans hb (mints_emit _ _)⟩
  split <;> first | exact hP | exact mints_trans hP (mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩)

theorem mints_leftFrom (st : Stepping) (T : Task) (P : Int64) : Mints st (leftFrom st T P) := by
  unfold leftFrom
  split
  · exact mints_mootOwed _ _ _
  · exact mints_refl _

/-- An effect put before a list numbered from one past `last` makes a list numbered from `last`, where it has the id
`last + 1`. -/
theorem numbered_cons {last : Int64} {x : Effect} {rest : List Effect} (hx : x.id = last + 1)
    (h : Numbered (last + 1) rest) : Numbered last (x :: rest) := by
  intro j hj
  cases j with
  | zero => rw [List.getD_cons_zero, hx]; rfl
  | succ j =>
    rw [List.getD_cons_succ, h j (by simpa using hj)]
    generalize j + 1 = k
    rw [Int64.ofNat_add, Int64.add_assoc, Int64.add_comm (Int64.ofNat k)]
    rfl

theorem startWithdrawals_numbered (issue : String) (generation : Int64) (task : String) (by_ : Core.Withdrawal) :
    ∀ (last : Core.EffectID) (ws : List AgentWaiter), Numbered last (startWithdrawals issue generation task by_ last ws)
  | _, [] => by simp only [startWithdrawals]; exact numbered_nil _
  | last, w :: ws => by
    unfold startWithdrawals
    split
    · exact numbered_cons rfl (startWithdrawals_numbered issue generation task by_ (last + 1) ws)
    · exact startWithdrawals_numbered issue generation task by_ last ws

theorem waitWithdrawals_numbered (issue : String) (generation : Int64) (of : AgentWaiter → Bool)
    (by_ : Core.Withdrawal) :
    ∀ (last : Core.EffectID) (ws : List AgentWaiter), Numbered last (waitWithdrawals issue generation of by_ last ws)
  | _, [] => by simp only [waitWithdrawals]; exact numbered_nil _
  | last, w :: ws => by
    unfold waitWithdrawals
    split
    · exact numbered_cons rfl (waitWithdrawals_numbered issue generation of by_ (last + 1) ws)
    · exact waitWithdrawals_numbered issue generation of by_ last ws

theorem mints_mootAgentTask (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    Mints q (mootAgentTask q task by_) := by
  rw [mootAgentTask_spec]
  exact ⟨_, rfl, rfl, startWithdrawals_numbered _ _ _ _ _ _, fun w hw => Or.inl ⟨w, (List.mem_filter.1 hw).1, rfl⟩⟩

theorem mints_mootAgentMember (q : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    Mints q (mootAgentMember q task place by_) := by
  rw [mootAgentMember_spec]
  exact ⟨_, rfl, rfl, waitWithdrawals_numbered _ _ _ _ _ _, fun w hw => Or.inl ⟨w, (List.mem_filter.1 hw).1, rfl⟩⟩

theorem mints_oweTail (Y : Stepping) (O : Owe) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    Mints Y (tellEnded (rememberRunningAgent (owe Y EffectOweTask O) t step claim) ended) :=
  mints_trans (mints_owe Y EffectOweTask O) (mints_trans (mints_remember _ t step claim) (mints_tellEnded _ ended))

theorem mints_readyTail (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fresh : Bool := false) :
    Mints X (readyTail X t step claim mb c reason ended fresh) := by
  unfold readyTail
  dsimp only
  split
  · refine mints_trans ?_ (mints_oweTail _ _ t step claim ended)
    exact mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩
  · refine mints_trans ?_ (mints_oweTail _ _ t step claim ended)
    exact mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩

theorem mints_enterReady (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (hm : step.phase ≠ Merging) (fresh : Bool := false) :
    Mints q (enterReady q t step claim mb c reason ended false default fresh) := by
  rw [enterReady_eq_withFresh q t step claim mb c reason ended hm fresh]
  refine mints_trans ?_ (mints_trans (mints_rowsIf _ t step) (mints_trans (mints_mootOwed _ _ _)
    (mints_readyTail _ t step claim mb c reason ended fresh)))
  split
  · exact mints_mootAgentMember _ _ _ _
  · exact mints_mootAgentTask _ _ _

/-- `waitMember`'s ids: the withdrawals of the member's waits, numbered after the last id, then its `await_agent` and
its open; its wait, put in the queue, has the `await_agent`'s id. -/
theorem waitMember_mints (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    ∃ ms aa op w cmp, (waitMember q t place step start since).effects = q.effects ++ ms ++ [aa] ++ [op] ∧
      Numbered q.s.lastEffect ms ∧
      aa.id = q.s.lastEffect + Int64.ofNat ms.length + 1 ∧ op.id = q.s.lastEffect + Int64.ofNat ms.length + 1 + 1 ∧
      (waitMember q t place step start since).s.lastEffect = q.s.lastEffect + Int64.ofNat ms.length + 1 + 1 ∧
      (waitMember q t place step start since).s.agentWaiters =
        put (q.s.agentWaiters.filter (fun w => !(w.task == t.id && w.place == place))) w cmp ∧
      w.episode = aa.id := by
  unfold waitMember
  simp only [Id.run_pure]
  rw [mootAgentMember_spec]
  dsimp only [emit]
  exact ⟨_, _, _, _, _, rfl, waitWithdrawals_numbered _ _ _ _ _ _, rfl, rfl, rfl, rfl, rfl⟩

theorem mints_waitMember (q : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) : Mints q (waitMember q t place step start since) := by
  obtain ⟨ms, aa, op, w, cmp, h1, h2, h3, h4, h5, h6, h7⟩ := waitMember_mints q t place step start since
  have hlen : (ms ++ [aa] ++ [op]).length = ms.length + 1 + 1 := by simp
  have hlen1 : (ms ++ [aa]).length = ms.length + 1 := by simp
  refine ⟨ms ++ [aa] ++ [op], by rw [h1]; simp only [List.append_assoc], ?_,
    numbered_append (numbered_append h2 (numbered_singleton h3))
      (numbered_singleton (by rw [h4, hlen1, ← ofNat_succ_add])), fun y hy => ?_⟩
  · rw [h5, hlen, ofNat_succ_add, ofNat_succ_add]
  · rw [h6] at hy
    rcases (mem_put _ _ _).2 y hy with hy | rfl
    · exact Or.inl ⟨y, (List.mem_filter.1 hy).1, rfl⟩
    · exact Or.inr ⟨ms.length + 1, by omega, by omega, by rw [h7, h3, ofNat_succ_add]⟩

theorem mints_memberBusyBlock (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fd : FailedInput) (fresh : Bool := false) :
    Mints st (memberBusyBlock st t p mb c reason told fd fresh) := by
  unfold memberBusyBlock
  dsimp only
  exact mints_trans (mints_rowsIf st _ _) (mints_trans (mints_mootOwed _ _ _)
    (mints_trans (mints_waitMember _ _ _ _ _ _) (mints_tellEnded _ told)))

theorem mints_enterMember (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (hm : (stepAt t p).1.phase ≠ Merging) (fresh : Bool := false) :
    Mints st (enterMember st t p mb c reason told false default fresh) := by
  rw [enterMember_cases st t p mb c reason told false default fresh]
  split
  · simp only [Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    let run : Run := { (default : Run) with
      task := t.id, place := p, role := (stepAt t p).1.role, claim := claimOf st.s (memberView t p) p }
    let B := acceptingPrefix st t p
    let C := clearSignOff B (memberView t p)
    let q : Stepping := { C with s.runs := putRun C.s.runs run }
    have hB : Mints st B := mints_trans (mints_mootAgentMember st t.id p _) (mints_mootOwed _ _ _)
    have hq : Mints B q := by
      unfold q C
      rw [clearSignOff_s]
      exact mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩
    exact mints_trans hB (mints_trans (mints_trans hq (mints_tellEnded q told)) (mints_emit (tellEnded q told) _))
  · split
    · exact mints_memberBusyBlock _ _ _ _ _ _ _ _ fresh
    · exact mints_enterReady _ _ _ _ _ _ _ _ hm fresh

theorem mints_enterMembers (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), (∀ q ∈ ps, (stepAt t q).1.phase ≠ Merging) →
      (fresh : Bool := false) → Mints st (enterMembers st t mb c reason ps told fresh)
  | [], st, _, _, _ => by simp only [enterMembers]; exact mints_refl st
  | p :: ps, st, told, hm, fresh => by
    simp only [enterMembers]
    exact mints_trans (mints_enterMember st t p mb c reason told (hm p List.mem_cons_self) fresh)
      (mints_enterMembers t mb c reason ps _ default (fun q hq => hm q (List.mem_cons_of_mem _ hq)) fresh)

theorem mints_endGroupEntryRuns (st : Stepping) (t : Task) (last : Int64) :
    Mints st (endGroupEntryRuns st t last) := by
  have one (x : Stepping) (r : OpenRun) :
      Mints x (endUnnamedGroupRun st.effects.length x r) := by
    unfold endUnnamedGroupRun
    split
    · exact mints_refl _
    · unfold endRunStopped
      dsimp only
      split
      · exact mints_trans (mints_mootOwed x _ _) (mints_emit _ _)
      · exact mints_emit _ _
  have walk : ∀ (runs : List OpenRun) (x : Stepping),
      Mints x (runs.foldl (endUnnamedGroupRun st.effects.length) x) := by
    intro runs
    induction runs with
    | nil => exact mints_refl
    | cons r rs ih => exact fun x => mints_trans (one x r) (ih _)
  unfold endGroupEntryRuns
  dsimp only
  exact mints_trans (walk _ st) (mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩)

theorem mints_enterGroup (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hs : isStepPlace t t.«at» = true) : Mints st (enterGroup st t mb c reason ended) := by
  let U := { t with groupTaken := [], groupReturnTo := 0 }
  have hm : ∀ q ∈ groupOf t, (stepAt U q).1.phase ≠ Merging := fun q hq =>
    (isStepPlace_eq_true (mem_groupOf_isStepPlace (t := t) hs hq)).2.2
  unfold enterGroup
  dsimp only
  let B := endGroupEntryRuns st t ((groupOf t).getLastD t.«at»)
  let P : Stepping := { B with s.tasks := putTask B.s.tasks (taskIndex B.s.tasks t.id).1 U }
  have hP : Mints B P := mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩
  exact mints_trans (mints_endGroupEntryRuns st t ((groupOf t).getLastD t.«at»))
    (mints_trans hP (mints_trans (mints_mootAgentTask P t.id _)
      (mints_enterMembers U mb c reason (groupOf t) _ ended hm)))

/-- `oweFailedFrom` leaves the effects as they are, or marks the effect at one index at or past `from`. -/
theorem oweFailedFrom_cases (effects : List Effect) (from_ : Nat) (id : String) {place : Int64} (why : FailedInput) :
    oweFailedFrom effects from_ id place why = effects ∨
      ∃ i, from_ ≤ i ∧ oweFailedFrom effects from_ id place why =
        effects.set i { effects.getD i default with owe.failed := why } := by
  unfold oweFailedFrom
  simp only [Id.run_bind]
  have key : ∀ p : Option Nat × Nat, (p.1 = none ∨ ∃ i, p.1 = some i ∧ from_ ≤ i) →
      ((Id.run (forIn effects p fun e __s =>
          if (decide (__s.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id &&
              e.owe.place == place) = true then
            pure (ForInStep.yield (some __s.2, __s.2 + 1))
          else pure (ForInStep.yield (__s.1, __s.2 + 1))) : Option Nat × Nat).1 = none ∨
        ∃ i, (Id.run (forIn effects p fun e __s =>
          if (decide (__s.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id &&
              e.owe.place == place) = true then
            pure (ForInStep.yield (some __s.2, __s.2 + 1))
          else pure (ForInStep.yield (__s.1, __s.2 + 1))) : Option Nat × Nat).1 = some i ∧ from_ ≤ i) := by
    intro p hp
    refine forIn_inv effects p _ (fun q => q.1 = none ∨ ∃ i, q.1 = some i ∧ from_ ≤ i) hp ?_
    intro e q hq
    try dsimp only
    split
    · rename_i hc
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
      exact Or.inr ⟨q.2, rfl, hc.1.1.1⟩
    · exact hq
  have hk := key (none, 0) (Or.inl rfl)
  split
  · exact Or.inl rfl
  · rename_i at_ heq
    rcases hk with h | ⟨i, hi, hge⟩
    · rw [heq] at h
      cases h
    · rw [heq] at hi
      cases hi
      exact Or.inr ⟨at_, hge, rfl⟩

/-- Marking the start an entry owes failed (`oweFailedFrom`, from an index at or past `a`'s effects) keeps what `b`
mints beyond `a`: the marked effect keeps its id. -/
theorem mints_oweFailedFrom {a b : Stepping} (h : Mints a b) {n : Nat} (hn : a.effects.length ≤ n) (id : String)
    (place : Int64) (why : FailedInput) :
    Mints a { b with effects := oweFailedFrom b.effects n id place why } := by
  obtain ⟨more, e1, l1, i1, w1⟩ := h
  rcases oweFailedFrom_cases b.effects n id (place := place) why with he | ⟨i, hi, he⟩
  · exact ⟨more, by show oweFailedFrom b.effects n id place why = _; rw [he, e1], l1, i1, w1⟩
  · have hai : a.effects.length ≤ i := Nat.le_trans hn hi
    have hset : oweFailedFrom b.effects n id place why =
        a.effects ++ more.set (i - a.effects.length) { b.effects.getD i default with owe.failed := why } := by
      rw [he, e1, List.set_append_right _ _ hai]
    refine ⟨more.set (i - a.effects.length) { b.effects.getD i default with owe.failed := why }, hset,
      by rw [List.length_set]; exact l1, numbered_set i1 _ fun _ => ?_, by simp only [List.length_set]; exact w1⟩
    show (b.effects.getD i default).id = _
    rw [e1, List.getD_eq_getElem?_getD, List.getElem?_append_right hai, ← List.getD_eq_getElem?_getD]

/-- The held starts after a run of steps that mints ids only through `emit` have episodes at or below its last id,
where those before did and no id wraps. -/
theorem idsBelow_mints {a b : Stepping} (hI : IdsBelow a) (h : Mints a b) (h0 : 0 ≤ a.s.lastEffect.toInt)
    (hb : a.s.lastEffect.toInt + ((b.effects.length - a.effects.length : Nat) : Int) ≤ 2 ^ 63 - 1) : IdsBelow b := by
  obtain ⟨more, e1, l1, -, w1⟩ := h
  have hlen : b.effects.length - a.effects.length = more.length := by rw [e1, List.length_append]; omega
  rw [hlen] at hb
  have hl : b.s.lastEffect.toInt = a.s.lastEffect.toInt + more.length := by
    rw [l1]; exact toInt_add_ofNat _ _ h0 (by omega)
  intro w hw
  rw [Int64.le_iff_toInt_le, hl]
  rcases w1 w hw with ⟨w0, hw0, he⟩ | ⟨k, k1, k2, hk⟩
  · have := Int64.le_iff_toInt_le.1 (hI w0 hw0)
    rw [he]
    omega
  · rw [hk, toInt_add_ofNat _ _ h0 (by omega)]
    omega

/-- No id a run of steps mints is the episode of a held start from before it, where those held starts had episodes at
or below the last id and no id wraps. -/
theorem fresh_mints {a b : Stepping} (hI : IdsBelow a) {more : List Effect} (e1 : b.effects = a.effects ++ more)
    (i1 : ∀ e ∈ more, ∃ k, 1 ≤ k ∧ k ≤ more.length ∧ e.id = a.s.lastEffect + Int64.ofNat k)
    (h0 : 0 ≤ a.s.lastEffect.toInt) (hb : a.s.lastEffect.toInt + more.length ≤ 2 ^ 63 - 1) :
    ∀ e ∈ more, ∀ y ∈ a.s.agentWaiters, y.episode ≠ e.id := by
  intro e he y hy hye
  obtain ⟨k, k1, k2, hk⟩ := i1 e he
  have h1 := Int64.le_iff_toInt_le.1 (hI y hy)
  have h2 : e.id.toInt = a.s.lastEffect.toInt + k := by rw [hk]; exact toInt_add_ofNat _ _ h0 (by omega)
  rw [hye] at h1
  omega

theorem countP_set_le {α : Type} (p : α → Bool) :
    ∀ (l : List α) (j : Nat) (v : α), (l.set j v).countP p ≤ l.countP p + 1
  | [], _, _ => by simp
  | a :: l, 0, v => by
    simp only [List.set_cons_zero, List.countP_cons]
    split <;> split <;> omega
  | a :: l, j + 1, v => by
    simp only [List.set_cons_succ, List.countP_cons]
    have := countP_set_le p l j v
    split <;> omega

theorem countP_put_le {α : Type} [Inhabited α] (p : α → Bool) (l : List α) (v : α) (cmp : α → α → Ordering) :
    (put l v cmp).countP p ≤ l.countP p + 1 := by
  unfold put
  generalize binarySearchFunc l v cmp = r
  obtain ⟨i, found⟩ := r
  cases found
  · have e : l.countP p = (l.take i).countP p + (l.drop i).countP p := by
      rw [← List.countP_append, List.take_append_drop]
    simp only [Bool.false_eq_true, ↓reduceIte, List.countP_append, List.countP_cons]
    split <;> omega
  · simp only [↓reduceIte]
    exact countP_set_le p l i v

/-- A member's entry leaves at most one held start of its task more. -/
theorem enterMember_own (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (hm : (stepAt t p).1.phase ≠ Merging) :
    (enterMember st t p mb c reason told false default).s.agentWaiters.countP (·.task == t.id) ≤
      st.s.agentWaiters.countP (·.task == t.id) + 1 := by
  rw [enterMember_cases]
  by_cases ha : ((stepAt t p).1.phase == Accepting) = true
  · rw [if_pos ha, if_neg (by simp)]
    obtain ⟨-, -, hw, -⟩ := acceptingPrefix_frame st t p
    rw [clearSignOff_s, acceptingTail_waiters, hw]
    exact Nat.le_trans List.filter_sublist.countP_le (Nat.le_succ _)
  · simp only [ha, Bool.false_eq_true, ↓reduceIte]
    by_cases hb : memberBusy st.s (memberView t p) (stepAt t p).1 (claimOf st.s (memberView t p) p) = true
    · simp only [hb, ↓reduceIte]
      obtain ⟨-, -, -, -, w, cmp, -, -, -, -, -, -, hw, -⟩ := memberBusyBlock_shape st t p mb c reason told default
      rw [hw]
      exact Nat.le_trans (countP_put_le _ _ _ _) (Nat.add_le_add_right List.filter_sublist.countP_le 1)
    · simp only [hb, Bool.false_eq_true, ↓reduceIte]
      obtain ⟨-, -, -, -, -, -, -, -, -, -, hw, -⟩ := enterReady_shape st (memberView t p) (stepAt t p).1
        (claimOf st.s (memberView t p) p) mb c reason told hm
      rw [hw]
      split
      · exact Nat.le_trans List.filter_sublist.countP_le (Nat.le_succ _)
      · exact Nat.le_trans List.filter_sublist.countP_le (Nat.le_succ _)

/-- The members' entries leave at most one held start of the task more for each member. -/
theorem enterMembers_own (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), (∀ q ∈ ps, (stepAt t q).1.phase ≠ Merging) →
      (enterMembers st t mb c reason ps told).s.agentWaiters.countP (·.task == t.id) ≤
        st.s.agentWaiters.countP (·.task == t.id) + ps.length
  | [], st, _, _ => by simp [enterMembers]
  | p :: ps, st, told, hm => by
    simp only [enterMembers, List.length_cons]
    have h1 := enterMember_own st t p mb c reason told (hm p List.mem_cons_self)
    have h2 := enterMembers_own t mb c reason ps (enterMember st t p mb c reason told false default) default
      (fun q hq => hm q (List.mem_cons_of_mem _ hq))
    omega

/-- A group's entry leaves at most one held start of the task for each member: it withdraws them all first. -/
theorem enterGroup_own (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hs : isStepPlace t t.«at» = true) :
    (enterGroup st t mb c reason ended).s.agentWaiters.countP (·.task == t.id) ≤ (groupOf t).length := by
  let B := endGroupEntryRuns st t ((groupOf t).getLastD t.«at»)
  let U := { t with groupTaken := [], groupReturnTo := 0 }
  let P : Stepping := { B with s.tasks := putTask B.s.tasks (taskIndex B.s.tasks t.id).1 U }
  let X := mootAgentTask P t.id Core.EntrySuperseded
  have hm : ∀ q ∈ groupOf t, (stepAt U q).1.phase ≠ Merging := fun q hq =>
    (isStepPlace_eq_true (mem_groupOf_isStepPlace (t := t) hs hq)).2.2
  have h := enterMembers_own U mb c reason (groupOf t) X ended hm
  have h0 : X.s.agentWaiters.countP (·.task == t.id) = 0 := by
    unfold X
    rw [mootAgentTask_spec]
    exact List.countP_eq_zero.2 fun y hy => by simpa using (List.mem_filter.1 hy).2
  change (enterMembers X U mb c reason (groupOf t) ended).s.agentWaiters.countP (·.task == t.id) ≤ _
  simpa only [show U.id = t.id from rfl, h0, Nat.zero_add] using h

theorem nodup_length_le_of_lt : ∀ (L : Nat) (l : List Nat), l.Nodup → (∀ x ∈ l, x < L) → l.length ≤ L
  | 0, [], _, _ => Nat.le_refl _
  | 0, x :: _, _, h => absurd (h x List.mem_cons_self) (Nat.not_lt_zero _)
  | L + 1, l, hn, h => by
    have ih := nodup_length_le_of_lt L (l.erase L) (hn.erase L) fun x hx => by
      have hx' := (List.Nodup.mem_erase_iff hn).1 hx
      have := h x hx'.2
      omega
    by_cases hL : L ∈ l
    · have := List.length_erase_of_mem hL
      have := List.length_pos_of_mem hL
      omega
    · rw [List.erase_of_not_mem hL] at ih
      omega

/-- A task's active group, at a step place, has no more members than its line has steps: its members are distinct
step places (`groupOf_nodup`, `isStepPlace_toInt`). -/
theorem length_groupOf_le (t : Task) (hs : isStepPlace t t.«at» = true) (hN : t.line.length < 2 ^ 62) :
    (groupOf t).length ≤ t.line.length := by
  have hb : ∀ q ∈ groupOf t, 1 ≤ q.toInt ∧ q.toInt ≤ t.line.length := by
    intro q hq
    obtain ⟨h1, h2⟩ := isStepPlace_toInt (mem_groupOf_isStepPlace hs hq)
    rw [Int64.toInt_ofNat_of_lt (by omega)] at h2
    exact ⟨h1, h2⟩
  have hn : ((groupOf t).map fun q : Int64 => (q.toInt - 1).toNat).Nodup := by
    refine List.pairwise_map.2 ((groupOf_nodup t).imp_of_mem fun {x y} hx hy hne he => hne ?_)
    have hx' := hb x hx
    have hy' := hb y hy
    apply Int64.toInt_inj.1
    have he' : (x.toInt - 1).toNat = (y.toInt - 1).toNat := he
    omega
  have := nodup_length_le_of_lt t.line.length _ hn fun x hx => by
    obtain ⟨q, hq, rfl⟩ := List.mem_map.1 hx
    have := hb q hq
    omega
  simpa using this

theorem eq_of_countP_one {p : AgentWaiter → Bool} {l : List AgentWaiter} (h : l.countP p = 1) {a b : AgentWaiter}
    (ha : a ∈ l) (hpa : p a = true) (hb : b ∈ l) (hpb : p b = true) : a = b := by
  rw [List.countP_eq_length_filter] at h
  obtain ⟨c, hc⟩ := List.length_eq_one_iff.1 h
  have ha' : a ∈ l.filter p := List.mem_filter.2 ⟨ha, hpa⟩
  have hb' : b ∈ l.filter p := List.mem_filter.2 ⟨hb, hpb⟩
  rw [hc, List.mem_singleton] at ha' hb'
  rw [ha', hb']

theorem mem_set_cases {l : List AgentWaiter} {j : Nat} {v x : AgentWaiter} (h : x ∈ l.set j v) :
    x = v ∨ ∃ m, ∃ hm : m < l.length, m ≠ j ∧ l[m] = x := by
  obtain ⟨m, hm, rfl⟩ := List.mem_iff_getElem.1 h
  by_cases hmj : m = j
  · subst hmj
    exact Or.inl (List.getElem_set_self _)
  · exact Or.inr ⟨m, by simpa using hm, hmj, (List.getElem_set_ne (Ne.symm hmj) _).symm⟩

theorem mem_set_or {l : List AgentWaiter} {j : Nat} {v y : AgentWaiter} (hy : y ∈ l) :
    y ∈ l.set j v ∨ ∃ hj : j < l.length, l[j] = y := by
  obtain ⟨m, hm, rfl⟩ := List.mem_iff_getElem.1 hy
  by_cases hmj : m = j
  · subst hmj
    exact Or.inr ⟨hm, rfl⟩
  · exact Or.inl (List.mem_iff_getElem.2 ⟨m, by simpa using hm, List.getElem_set_ne (Ne.symm hmj) _⟩)

/-- Marking the start of a wait failed keeps every count of waits by task. -/
theorem countP_mark (l : List AgentWaiter) (j : Nat) (hj : j < l.length) (F : FailedInput) (T : String) :
    (l.set j { l[j] with start.failed := F }).countP (·.task == T) = l.countP (·.task == T) :=
  countP_set_same _ l j _ (by simp [List.getD_eq_getElem?_getD, hj])

/-- One pass of `setAgentWaitFailure`'s loop. -/
abbrev failureStep (q : Stepping) (ep : Core.EffectID) (f : FailedInput) (w : AgentWaiter)
    (p : Option Stepping × Nat) : Id (ForInStep (Option Stepping × Nat)) :=
  if (w.episode == ep) = true then
    pure (ForInStep.done (some { q with s.agentWaiters := q.s.agentWaiters.set p.2 { w with start.failed := f } }, p.2))
  else pure (ForInStep.yield (none, p.2 + 1))

theorem failure_loop (q : Stepping) (ep : Core.EffectID) (f : FailedInput) : ∀ (l : List AgentWaiter) (k : Nat),
    ((forIn (m := Id) l ((none : Option Stepping), k) (failureStep q ep f)).1 = none ∧ ∀ y ∈ l, y.episode ≠ ep) ∨
    ∃ j, ∃ hj : j < l.length, l[j].episode = ep ∧
      (forIn (m := Id) l ((none : Option Stepping), k) (failureStep q ep f)).1 =
        some { q with s.agentWaiters := q.s.agentWaiters.set (k + j) { l[j] with start.failed := f } }
  | [], _ => Or.inl ⟨rfl, fun _ h => absurd h List.not_mem_nil⟩
  | a :: l, k => by
    rw [List.forIn_cons]
    by_cases ha : (a.episode == ep) = true
    · right
      refine ⟨0, by simp, by simpa using ha, ?_⟩
      simp [failureStep, ha] <;> rfl
    · have hfs : failureStep q ep f a (none, k) = pure (ForInStep.yield (none, k + 1)) := by
        simp [failureStep, ha]
      rw [hfs]
      rcases failure_loop q ep f l (k + 1) with ⟨h1, h2⟩ | ⟨j, hj, he, h⟩
      · left
        refine ⟨h1, fun y hy => ?_⟩
        rcases List.mem_cons.1 hy with rfl | hy
        · simpa using ha
        · exact h2 y hy
      · right
        refine ⟨j + 1, by simpa using hj, by simpa using he, ?_⟩
        rw [show k + (j + 1) = k + 1 + j by omega]
        exact h

/-- `setAgentWaitFailure` changes nothing where no wait has the episode, else marks the start of one wait that has
it, at its index. -/
theorem setAgentWaitFailure_cases (q : Stepping) (ep : Core.EffectID) (f : FailedInput) :
    ((∀ y ∈ q.s.agentWaiters, y.episode ≠ ep) ∧ setAgentWaitFailure q ep f = q) ∨
    ∃ j, ∃ hj : j < q.s.agentWaiters.length, q.s.agentWaiters[j].episode = ep ∧
      setAgentWaitFailure q ep f =
        { q with s.agentWaiters := q.s.agentWaiters.set j { q.s.agentWaiters[j] with start.failed := f } } := by
  have h := failure_loop q ep f q.s.agentWaiters 0
  unfold setAgentWaitFailure
  simp only [Id.run_bind]
  generalize hr : (forIn q.s.agentWaiters ((none : Option Stepping), 0) _ : Id (Option Stepping × Nat)) = r
  have hr' : forIn (m := Id) q.s.agentWaiters ((none : Option Stepping), 0) (failureStep q ep f) = r := hr
  rw [hr'] at h
  rcases r with ⟨r1, r2⟩
  rcases h with ⟨h1, h2⟩ | ⟨j, hj, he, h⟩
  · simp only at h1
    subst h1
    exact Or.inl ⟨h2, rfl⟩
  · simp only [Nat.zero_add] at h
    subst h
    exact Or.inr ⟨j, hj, he, rfl⟩

/-- Marking the start of one wait failed keeps every effect, the last id, and every wait's episode. -/
theorem setAgentWaitFailure_episodes (q : Stepping) (ep : Core.EffectID) (f : FailedInput) :
    (setAgentWaitFailure q ep f).effects = q.effects ∧ (setAgentWaitFailure q ep f).s.lastEffect = q.s.lastEffect ∧
    ∀ w ∈ (setAgentWaitFailure q ep f).s.agentWaiters, ∃ w0 ∈ q.s.agentWaiters, w.episode = w0.episode := by
  rcases setAgentWaitFailure_cases q ep f with ⟨-, h⟩ | ⟨j, hj, -, h⟩
  · rw [h]
    exact ⟨rfl, rfl, fun w hw => ⟨w, hw, rfl⟩⟩
  · rw [h]
    refine ⟨rfl, rfl, fun w hw => ?_⟩
    rcases List.mem_or_eq_of_mem_set hw with hw | rfl
    · exact ⟨w, hw, rfl⟩
    · exact ⟨q.s.agentWaiters[j], List.getElem_mem hj, rfl⟩

/-- Marking a start failed keeps every wait of another episode. -/
theorem mem_setAgentWaitFailure_of_ne {q : Stepping} {ep : Core.EffectID} {f : FailedInput} {y : AgentWaiter}
    (hy : y ∈ q.s.agentWaiters) (hne : y.episode ≠ ep) : y ∈ (setAgentWaitFailure q ep f).s.agentWaiters := by
  rcases setAgentWaitFailure_cases q ep f with ⟨-, h⟩ | ⟨j, hj, hje, h⟩
  · rw [h]
    exact hy
  · rw [h]
    rcases mem_set_or (j := j) (v := { q.s.agentWaiters[j] with start.failed := f }) hy with h' | ⟨_, h'⟩
    · exact h'
    · exact absurd (by rw [← h']; exact hje) hne

theorem set_exists_iff {l : List Task} {k : Nat} {Y : Task} {id : String} (hX : (l.getD k default).id = id)
    (hY : Y.id = id) (Q : Task → Prop) (hQ : ∀ u, Q u → u.id ≠ id) :
    (∃ u ∈ l.set k Y, Q u) ↔ (∃ u ∈ l, Q u) := by
  constructor
  · rintro ⟨u, hu, hq⟩
    rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact ⟨u, hu, hq⟩
    · exact absurd hY (hQ _ hq)
  · rintro ⟨u, hu, hq⟩
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 hu
    refine ⟨l[j], ?_, hq⟩
    have hjk : k ≠ j := by
      rintro rfl
      apply hQ _ hq
      simpa [List.getD_eq_getElem?_getD, hj] using hX
    rw [List.mem_iff_getElem]
    exact ⟨j, by simpa using hj, List.getElem_set_ne hjk _⟩

theorem find?_set_ne (p : Task → Bool) : ∀ (l : List Task) (k : Nat) (Y : Task), p (l.getD k default) = false →
    p Y = false → (l.set k Y).find? p = l.find? p
  | [], _, _, _, _ => rfl
  | a :: l, 0, Y, hX, hY => by
    simp only [List.getD_cons_zero] at hX
    simp [List.find?_cons, hX, hY]
  | a :: l, k + 1, Y, hX, hY => by
    simp only [List.getD_cons_succ] at hX
    simp only [List.set_cons_succ, List.find?_cons]
    rw [find?_set_ne p l k Y hX hY]

/-- Writing a task back at its own index changes no answer of `Busy` about it. -/
theorem busy_put (s : State) (k : Nat) (Y : Task) (hX : (s.tasks.getD k default).id = Y.id) :
    Busy { s with tasks := putTask s.tasks k Y } Y ↔ Busy s Y := by
  have hv : ∀ w : AgentWaiter, w.task ≠ Y.id →
      (WaitValid { s with tasks := putTask s.tasks k Y } w ↔ WaitValid s w) := by
    intro w hw
    have hne : ∀ u : Task, u.id = Y.id → (u.id == w.task) = false := fun u hu => by
      rw [hu]; simpa using fun h => hw h.symm
    unfold WaitValid firstWithId
    show (_ ∧ ∃ t, (s.tasks.set k Y).find? (·.id == w.task) = some t ∧ _) ↔ _
    rw [find?_set_ne _ s.tasks k Y (hne _ hX) (hne _ rfl)]
    exact Iff.rfl
  have hR : ∀ a : AgentIdentity, RunsAs { s with tasks := putTask s.tasks k Y } Y.id a ↔ RunsAs s Y.id a := by
    intro a
    unfold RunsAs
    by_cases hk : s.runningAgentsKnown = true
    · rw [ite_eq_left hk, ite_eq_left hk]
    · rw [ite_eq_right hk, ite_eq_right hk]
      exact set_exists_iff hX rfl _ (fun u hu => hu.2.1)
  have hW : ∀ a : AgentIdentity, WaitsAs { s with tasks := putTask s.tasks k Y } Y.id a ↔ WaitsAs s Y.id a := by
    intro a
    unfold WaitsAs
    by_cases hk : s.runningAgentsKnown = true
    · rw [ite_eq_left hk, ite_eq_left hk]
      exact ⟨fun ⟨w, hw, h1, h2, h3, h4, h5⟩ => ⟨w, hw, h1, h2, h3, (hv w h1).1 h4, h5⟩,
        fun ⟨w, hw, h1, h2, h3, h4, h5⟩ => ⟨w, hw, h1, h2, h3, (hv w h1).2 h4, h5⟩⟩
    · rw [ite_eq_right hk, ite_eq_right hk]
      exact set_exists_iff hX rfl _ (fun u hu => hu.1)
  unfold Busy
  rw [hR, hW]

theorem forIn_yield_foldl {α β : Type} (l : List α) (init : β) (g : β → α → β) :
    (forIn (m := Id) l init fun a b => pure (ForInStep.yield (g b a))) = l.foldl g init := by
  induction l generalizing init with
  | nil => rfl
  | cons a l ih => rw [List.forIn_cons]; exact ih (g init a)

/-- The last start of `id` at `place` that `oweFailedFrom` marks, after an entry's withdrawals: its `owe_task` or
`await_agent`, followed by its open. -/
theorem oweFailedFrom_last (pre ms : List Effect) (s0 op : Effect) (id : String) {place : Int64} (why : FailedInput)
    (hs0 : (s0.kind == EffectOweTask || s0.kind == EffectAwaitAgent) = true) (ht : s0.owe.task = id)
    (hp : s0.owe.place = place) (hop : op.kind = EffectOpen) :
    oweFailedFrom (pre ++ ms ++ [s0, op]) pre.length id place why =
      pre ++ ms ++ [{ s0 with owe.failed := why }, op] := by
  let g : Option Nat × Nat → Effect → Option Nat × Nat := fun r e =>
    if (decide (r.2 ≥ pre.length) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id &&
        e.owe.place == place) = true then (some r.2, r.2 + 1) else (r.1, r.2 + 1)
  have hcount : ∀ (l : List Effect) (r : Option Nat × Nat), (l.foldl g r).2 = r.2 + l.length := by
    intro l
    induction l with
    | nil => intro r; rfl
    | cons e l ih =>
      intro r
      rw [List.foldl_cons, ih]
      simp only [g, List.length_cons]
      split <;> simp only <;> omega
  have hop' : (op.kind == EffectOweTask || op.kind == EffectAwaitAgent) = false := by
    rw [hop]; decide
  have hfold : ((pre ++ ms ++ [s0, op]).foldl g (none, 0)).1 = some (pre.length + ms.length) := by
    rw [List.foldl_append]
    have h2 := hcount (pre ++ ms) (none, 0)
    simp only [List.length_append, Nat.zero_add] at h2
    generalize (pre ++ ms).foldl g (none, 0) = r at h2
    simp only [List.foldl_cons, List.foldl_nil, g, h2, ge_iff_le, Nat.le_add_right, decide_true, hs0, ht, hp,
      beq_self_eq_true, Bool.and_self, Bool.true_and, ↓reduceIte, hop', Bool.and_false, Bool.false_and,
      Bool.false_eq_true]
  unfold oweFailedFrom
  simp only [Id.run_bind]
  rw [forIn_congr _ _ (g := fun e r => pure (ForInStep.yield (g r e))) (fun e r => by
    simp only [g]; split <;> rfl), forIn_yield_foldl]
  simp only [Id.run, hfold]
  have hlen : (pre ++ ms).length = pre.length + ms.length := List.length_append
  rw [show pre ++ ms ++ [s0, op] = (pre ++ ms) ++ [s0, op] from rfl, List.set_append_right _ _ (by omega),
    hlen, Nat.sub_self]
  simp [List.getD_eq_getElem?_getD, List.getElem?_append_right] <;> rfl

/-- As `oweFailedFrom_last`, where effects follow the open that are no start of `id` at `place`: a group's later
members, each at its own place (`enterGroup_effects`, `mem_groupAfter_ne`). -/
theorem oweFailedFrom_last_rest (pre ms rest : List Effect) (s0 op : Effect) (id : String) {place : Int64}
    (why : FailedInput) (hs0 : (s0.kind == EffectOweTask || s0.kind == EffectAwaitAgent) = true) (ht : s0.owe.task = id)
    (hp : s0.owe.place = place) (hop : op.kind = EffectOpen)
    (hrest : ∀ e ∈ rest,
      ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id && e.owe.place == place) = false) :
    oweFailedFrom (pre ++ ms ++ [s0, op] ++ rest) pre.length id place why =
      pre ++ ms ++ [{ s0 with owe.failed := why }, op] ++ rest := by
  let g : Option Nat × Nat → Effect → Option Nat × Nat := fun r e =>
    if (decide (r.2 ≥ pre.length) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id &&
        e.owe.place == place) = true then (some r.2, r.2 + 1) else (r.1, r.2 + 1)
  have hcount : ∀ (l : List Effect) (r : Option Nat × Nat), (l.foldl g r).2 = r.2 + l.length := by
    intro l
    induction l with
    | nil => intro r; rfl
    | cons e l ih =>
      intro r
      rw [List.foldl_cons, ih]
      simp only [g, List.length_cons]
      split <;> simp only <;> omega
  have hkeep : ∀ (l : List Effect) (r : Option Nat × Nat), (∀ e ∈ l,
      ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id && e.owe.place == place) = false) →
      (l.foldl g r).1 = r.1 := by
    intro l
    induction l with
    | nil => intro r _; rfl
    | cons e l ih =>
      intro r h
      rw [List.foldl_cons, ih _ (fun x hx => h x (List.mem_cons_of_mem _ hx))]
      have he := h e List.mem_cons_self
      have hc : (decide (r.2 ≥ pre.length) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) &&
          e.owe.task == id && e.owe.place == place) = false := by
        simp only [Bool.and_assoc] at he ⊢
        rw [he, Bool.and_false]
      simp only [g, hc, Bool.false_eq_true, ↓reduceIte]
  have hop' : (op.kind == EffectOweTask || op.kind == EffectAwaitAgent) = false := by
    rw [hop]; decide
  have hfold : ((pre ++ ms ++ [s0, op] ++ rest).foldl g (none, 0)).1 = some (pre.length + ms.length) := by
    rw [List.foldl_append, hkeep rest _ hrest, List.foldl_append]
    have h2 := hcount (pre ++ ms) (none, 0)
    simp only [List.length_append, Nat.zero_add] at h2
    generalize (pre ++ ms).foldl g (none, 0) = r at h2
    simp only [List.foldl_cons, List.foldl_nil, g, h2, ge_iff_le, Nat.le_add_right, decide_true, hs0, ht, hp,
      beq_self_eq_true, Bool.and_self, Bool.true_and, ↓reduceIte, hop', Bool.and_false, Bool.false_and,
      Bool.false_eq_true]
  unfold oweFailedFrom
  simp only [Id.run_bind]
  rw [forIn_congr _ _ (g := fun e r => pure (ForInStep.yield (g r e))) (fun e r => by
    simp only [g]; split <;> rfl), forIn_yield_foldl]
  simp only [Id.run, hfold]
  have hlen : (pre ++ ms).length = pre.length + ms.length := List.length_append
  rw [show pre ++ ms ++ [s0, op] ++ rest = (pre ++ ms) ++ ([s0, op] ++ rest) by simp only [List.append_assoc],
    List.set_append_right _ _ (by omega), hlen, Nat.sub_self]
  simp [List.getD_eq_getElem?_getD, List.getElem?_append_right] <;> rfl

theorem endedTail_default {tail : List Effect} (h : EndedTail default tail) : tail = [] := by
  rcases h with ⟨-, h⟩ | ⟨h, -⟩
  · exact h
  · exact absurd rfl h

/-- A member's entry with no notice to tell, at a step that is neither its acceptance nor its merge: its withdrawals,
then its start of the task at its place, then the start's open. -/
theorem enterMember_start (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (ha : (stepAt t p).1.phase ≠ Accepting) (hm : (stepAt t p).1.phase ≠ Merging) :
    ∃ ms s0 op, (enterMember st t p mb c reason default false default).effects = st.effects ++ ms ++ [s0, op] ∧
      (s0.kind == EffectOweTask || s0.kind == EffectAwaitAgent) = true ∧ s0.owe.task = t.id ∧ s0.owe.place = p ∧
      op.kind = EffectOpen := by
  have ha' : ((stepAt t p).1.phase == Accepting) = false := by simpa using ha
  rw [enterMember_cases]
  simp only [ha', Bool.false_eq_true, ↓reduceIte]
  by_cases hb : memberBusy st.s (memberView t p) (stepAt t p).1 (claimOf st.s (memberView t p) p) = true
  · simp only [hb, ↓reduceIte]
    obtain ⟨ms, aa, op, tail, -, -, h1, -, hak, hao, hor, ht, -⟩ :=
      memberBusyBlock_shape st t p mb c reason default default
    rw [endedTail_default ht] at h1
    refine ⟨ms, aa, op, by rw [h1]; simp, by rw [hak]; decide, by rw [hao]; try rfl, by rw [hao]; try rfl, hor.1⟩
  · simp only [hb, Bool.false_eq_true, ↓reduceIte]
    obtain ⟨ms, ot, op, tail, h1, -, hok, hot, hor, ht, -⟩ := enterReady_shape st (memberView t p) (stepAt t p).1
      (claimOf st.s (memberView t p) p) mb c reason default hm
    rw [endedTail_default ht] at h1
    refine ⟨ms, ot, op, by rw [h1]; simp, by rw [hok]; decide, by rw [hot]; try rfl, by rw [hot]; try rfl, hor.1⟩

/-- No children hold an entry whose move names no phase it left. -/
theorem not_childrenHold_default (s : State) (t : Task) : ¬ ChildrenHold s t (default : Notice).phase := by
  rintro ⟨h, -⟩
  revert h
  simp (config := { decide := true }) only [HoldingPhase, Planning, Implementing, Testing, Reviewing, StepPhase,
    Accepting]

/-- One input's tail (`inputTail`) where the input `Y` stands in a group of joined steps at a step place: the input
written at its index, its group's take cleared (Go's `enterGroup`, `group.go:182-183`); one start of it for each
member that is not its acceptance and none of another task (`starts_enterGroup_exact`); and the start at its own
place, the first member's, carries `why` (Go's `returnInput`, `attest.go:930-931`, 977ea3c3). -/
theorem inputTail_group (st : Stepping) (id : String) (Y : Task) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id) (hY : Y.id = id)
    (hg : (grouped Y && isStepPlace Y Y.«at») = true)
    (ha : (stepAt Y Y.«at»).1.phase ≠ Accepting) (hr : (stepAt Y Y.«at»).1.phase ≠ Retro)
    (hm : (stepAt Y Y.«at»).1.phase ≠ Merging) :
    let out := inputTail st id Y why carried
    out.s.tasks = putTask st.s.tasks k { Y with groupTaken := [], groupReturnTo := 0 } ∧
    (∀ i, starts i out = starts i st + (if id = i then activeMembers Y (groupOf Y) else 0)) ∧
    ∃ e ∈ out.effects, (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) = true ∧ e.owe.task = id ∧
      e.owe.place = Y.«at» ∧ e.owe.failed = why := by
  intro out
  have hs : isStepPlace Y Y.«at» = true := by
    simp only [Bool.and_eq_true] at hg
    exact hg.2
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks k Y }
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put (by rw [hid, hY])
  have hidx : (taskIndex st1.s.tasks Y.id).1 = k := by rw [taskIndex_of_ids _ hids, hY, hkk]
  have hget : st1.s.tasks.getD k default = Y := by
    show (putTask st.s.tasks k Y).getD k default = Y
    simp [putTask, List.getD_eq_getElem?_getD, hk]
  have hlen1 : 0 < st1.s.tasks.length := by
    show 0 < (putTask st.s.tasks k Y).length
    simp only [putTask, List.length_set]
    omega
  have hc : childrenHold (forgetRunningAgent st1 Y.id) Y (default : Notice).phase = false := by
    rw [childrenHold_forget]
    cases h : childrenHold st1 Y (default : Notice).phase
    · rfl
    · exact absurd ((childrenHold_iff st1 Y _ hlen1).2 h) (not_childrenHold_default st1.s Y)
  have hE := enter_group_eq st1 Y carried "" default k hidx hget hg hr hm hc
  obtain ⟨ra, hra, -, -⟩ := forget_eq st1 Y.id
  rw [clearSignOff_of_ne _ Y ha, hra] at hE
  let F : Stepping := { st1 with s.runningAgents := ra }
  let Y' : Task := { Y with groupTaken := [], groupReturnTo := 0 }
  let B := endGroupEntryRuns F Y ((groupOf Y).getLastD Y.«at»)
  let X0 := mootAgentTask { B with s.tasks := putTask B.s.tasks (taskIndex B.s.tasks Y.id).1 Y' } Y.id
    Core.EntrySuperseded
  have ha' : (stepAt Y' Y.«at»).1.phase ≠ Accepting := ha
  have hm' : (stepAt Y' Y.«at»).1.phase ≠ Merging := hm
  obtain ⟨rest, hrest1, hrestS⟩ := enterGroup_effects F Y true carried "" default hs
  obtain ⟨ms, s0, op, h1, hs0, hs0t, hs0p, hop⟩ := enterMember_start X0 Y' Y.«at» true carried "" ha' hm'
  obtain ⟨W, hW⟩ : ∃ W, X0.effects = st.effects ++ W := by
    obtain ⟨ends, he⟩ := (Rows.endGroupEntryRuns_frame F Y _).append
    refine ⟨ends ++ startWithdrawals B.s.issue B.s.generation Y.id Core.EntrySuperseded B.s.lastEffect B.s.agentWaiters, ?_⟩
    show (mootAgentTask _ Y.id Core.EntrySuperseded).effects = _
    rw [mootAgentTask_spec]
    change B.effects ++ _ = _
    rw [show B.effects = st.effects ++ ends from he, List.append_assoc]
  -- the entry's effects: the withdrawals and the first member's start and open, then the later members'
  have h2 : (enter st1 Y true carried "" default).effects = st.effects ++ (W ++ ms) ++ [s0, op] ++ rest := by
    rw [hE, hrest1]
    show (enterMember X0 Y' Y.«at» true carried "" default false default).effects ++ rest = _
    rw [h1, hW]
    simp only [List.append_assoc]
  have hrestB : ∀ e ∈ rest,
      ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id && e.owe.place == Y.«at») =
        false := by
    intro e he
    by_cases hk' : (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) = true
    · have hsk : IsStartKind e := by
        simp only [Bool.or_eq_true, beq_iff_eq] at hk'
        rcases hk' with h | h
        · exact Or.inl h
        · exact Or.inr (Or.inl h)
      have hne : e.owe.place ≠ Y.«at» := mem_groupAfter_ne (hrestS e he hsk).2
      have hne' : (e.owe.place == Y.«at») = false := by simpa using hne
      simp only [hne', Bool.and_false]
    · have hk'' : (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) = false := by simpa using hk'
      simp only [hk'', Bool.false_and]
  let st2 := enter st1 Y true carried "" default
  let st3 : Stepping := { st2 with effects := oweFailedFrom st2.effects st1.effects.length id Y.«at» why }
  have h3 : st3.effects = st.effects ++ (W ++ ms) ++ [{ s0 with owe.failed := why }, op] ++ rest := by
    show oweFailedFrom st2.effects st.effects.length id Y.«at» why = _
    rw [show st2.effects = st.effects ++ (W ++ ms) ++ [s0, op] ++ rest from h2]
    exact oweFailedFrom_last_rest st.effects (W ++ ms) rest s0 op id why hs0 (by rw [hs0t]; exact hY) hs0p hop
      hrestB
  let L := (st3.effects.drop st1.effects.length).reverse
  let f : Effect → Stepping → Id (ForInStep Stepping) := fun e r =>
    if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id && e.owe.place == Y.«at») =
        true then
      if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
      else pure (ForInStep.done r)
    else pure (ForInStep.yield r)
  have hout : out = Id.run (forIn L st3 f) := by
    simp only [out, inputTail, Id.run_bind, id_pure, id_run, id_bind, hkk]
    rfl
  have hf : ∀ e r, (ForInStep.val (f e r)).s.tasks = r.s.tasks ∧ (ForInStep.val (f e r)).effects = r.effects := by
    intro e r
    simp only [f]
    split
    · split
      · exact setAgentWaitFailure_tasks r e.id why
      · exact ⟨rfl, rfl⟩
    · exact ⟨rfl, rfl⟩
  have hX : (Id.run (forIn L st3 f)).s.tasks = st3.s.tasks ∧ (Id.run (forIn L st3 f)).effects = st3.effects :=
    forIn_inv (β := Stepping) L st3 f (fun r => r.s.tasks = st3.s.tasks ∧ r.effects = st3.effects) ⟨rfl, rfl⟩
      (fun e r hr => ⟨(hf e r).1.trans hr.1, (hf e r).2.trans hr.2⟩)
  rw [hout]
  generalize hXd : Id.run (forIn L st3 f) = X at hX ⊢
  obtain ⟨hXt, hXe⟩ := hX
  refine ⟨?_, fun i => ?_, ⟨{ s0 with owe.failed := why }, ?_, hs0,
    by show s0.owe.task = id; rw [hs0t]; exact hY, hs0p, rfl⟩⟩
  · -- the tasks: the group's entry writes the input, its take cleared, and its members write none
    rw [hXt]
    show (enter st1 Y true carried "" default).s.tasks = _
    rw [hE]
    rw [Rows.enterGroup_tasks _ _ _ _ _ _ hs]
    show putTask (putTask st.s.tasks k Y) (taskIndex (putTask st.s.tasks k Y) Y.id).1 Y' = _
    rw [show (taskIndex (putTask st.s.tasks k Y) Y.id).1 = k from hidx]
    simp only [putTask, List.set_set]
    rfl
  · -- the starts
    have hTs : starts i X = starts i st3 := by
      show X.effects.countP (isStart i) = _
      rw [hXe]
      rfl
    have h3s : starts i st3 = starts i st2 := countP_oweFailedFrom (isStart i) (isStart_failed i) _ _ _ _
    have h2s := starts_enterGroup_exact i F Y true carried "" default hs
    rw [hTs, h3s]
    show starts i (enter st1 Y true carried "" default) = _
    rw [hE, h2s, hY]
    rfl
  · rw [hXe, h3]
    simp

/-- One input's return where, at `place`, the input stands in a group of joined steps at a step place: it leaves its
place (`leftFrom`), then stands at `place`, running, its Pass raised and its group's take cleared; one start of it for
each member that is not its acceptance and none of another task; the start at `place` carries `why` (Go's
`returnInput`, `attest.go:919-933`, 977ea3c3, through `enterGroup`, `group.go:180-192`). -/
theorem returnInput_group (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id)
    (hg : (grouped { st.s.tasks.getD k default with «at» := place } &&
      isStepPlace (st.s.tasks.getD k default) place) = true)
    (ha : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Accepting)
    (hr : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Merging) :
    let out := returnInput st id place why carried
    let X := st.s.tasks.getD k default
    let R : Task := { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1 }
    out.s.tasks = putTask st.s.tasks k { R with groupTaken := [], groupReturnTo := 0 } ∧
    (∀ i, starts i out = starts i st + (if id = i then activeMembers R (groupOf R) else 0)) ∧
    ∃ e ∈ out.effects, (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) = true ∧ e.owe.task = id ∧
      e.owe.place = place ∧ e.owe.failed = why := by
  intro out X R
  have heq := returnInput_eq st id place why carried
  rw [hkk] at heq
  have hout : out = inputTail (leftFrom st X place) id R why carried := heq
  have hLt : (leftFrom st X place).s.tasks = st.s.tasks := leftFrom_tasks st X place
  have hLs : ∀ i, count (isStart i) (leftFrom st X place) = count (isStart i) st := fun i =>
    count_leftFrom _ (moot_not_start i) st X place
  generalize hLdef : leftFrom st X place = L at hout hLt hLs
  have hgR : (grouped R && isStepPlace R R.«at») = true := by
    rw [grouped_congr (u := R) (t := { X with «at» := place }) rfl rfl, isStepPlace_congr (u := R) (t := X) rfl]
    exact hg
  obtain ⟨hT, hS, hE⟩ := inputTail_group L id R why carried k (by rw [hLt]; exact hkk) (by rw [hLt]; exact hk)
    (by rw [hLt]; exact hid) hid hgR ha hr hm
  rw [hout]
  refine ⟨by rw [hT, hLt], fun i => ?_, hE⟩
  rw [hS i]
  simp only [starts] at hLs ⊢
  rw [hLs]

/-- A grouped input's tail appends effects only, keeps every wait of another task (its start marked failed at most,
where the mark's episode is that wait's), and keeps as many waits of each other task. -/
theorem inputTail_group_keeps (st : Stepping) (id : String) (Y : Task) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id) (hY : Y.id = id)
    (hg : (grouped Y && isStepPlace Y Y.«at») = true)
    (ha : (stepAt Y Y.«at»).1.phase ≠ Accepting) (hr : (stepAt Y Y.«at»).1.phase ≠ Retro)
    (hm : (stepAt Y Y.«at»).1.phase ≠ Merging) :
    let out := inputTail st id Y why carried
    (∃ more, out.effects = st.effects ++ more) ∧
    (∀ y ∈ st.s.agentWaiters, y.task ≠ id →
      y ∈ out.s.agentWaiters ∨ { y with start.failed := why } ∈ out.s.agentWaiters) ∧
    (∀ T, T ≠ id → out.s.agentWaiters.countP (·.task == T) = st.s.agentWaiters.countP (·.task == T)) ∧
    Mints st out ∧ out.s.agentWaiters.countP (·.task == id) ≤ (groupOf Y).length ∧
    ((∀ y ∈ st.s.agentWaiters, y.task ≠ id → ∀ k, 1 ≤ k → k ≤ out.effects.length - st.effects.length →
        y.episode ≠ st.s.lastEffect + Int64.ofNat k) →
      ∀ y ∈ st.s.agentWaiters, y.task ≠ id → y ∈ out.s.agentWaiters) := by
  intro out
  have hs : isStepPlace Y Y.«at» = true := by
    simp only [Bool.and_eq_true] at hg
    exact hg.2
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks k Y }
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put (by rw [hid, hY])
  have hidx : (taskIndex st1.s.tasks Y.id).1 = k := by rw [taskIndex_of_ids _ hids, hY, hkk]
  have hget : st1.s.tasks.getD k default = Y := by
    show (putTask st.s.tasks k Y).getD k default = Y
    simp [putTask, List.getD_eq_getElem?_getD, hk]
  have hlen1 : 0 < st1.s.tasks.length := by
    show 0 < (putTask st.s.tasks k Y).length
    simp only [putTask, List.length_set]
    omega
  have hc : childrenHold (forgetRunningAgent st1 Y.id) Y (default : Notice).phase = false := by
    rw [childrenHold_forget]
    cases h : childrenHold st1 Y (default : Notice).phase
    · rfl
    · exact absurd ((childrenHold_iff st1 Y _ hlen1).2 h) (not_childrenHold_default st1.s Y)
  have hE := enter_group_eq st1 Y carried "" default k hidx hget hg hr hm hc
  obtain ⟨ra, hra, -, -⟩ := forget_eq st1 Y.id
  rw [clearSignOff_of_ne _ Y ha, hra] at hE
  obtain ⟨gm, gc⟩ := enterGroup_waiters { st1 with s.runningAgents := ra } Y true carried "" default hs
  let st2 := enter st1 Y true carried "" default
  have h2w : (∀ y ∈ st.s.agentWaiters, y.task ≠ id → y ∈ st2.s.agentWaiters) ∧
      ∀ T, T ≠ id → st2.s.agentWaiters.countP (·.task == T) = st.s.agentWaiters.countP (·.task == T) := by
    show (∀ y ∈ st.s.agentWaiters, y.task ≠ id → y ∈ (enter st1 Y true carried "" default).s.agentWaiters) ∧
      ∀ T, T ≠ id → (enter st1 Y true carried "" default).s.agentWaiters.countP (·.task == T) =
        st.s.agentWaiters.countP (·.task == T)
    rw [hE, ← hY]
    exact ⟨gm, gc⟩
  have hM2 : Mints st st2 := by
    show Mints st (enter st1 Y true carried "" default)
    rw [hE]
    exact mints_trans (mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩) (mints_enterGroup _ Y true carried "" default hs)
  have hown2 : st2.s.agentWaiters.countP (·.task == id) ≤ (groupOf Y).length := by
    show (enter st1 Y true carried "" default).s.agentWaiters.countP (·.task == id) ≤ _
    rw [hE, ← hY]
    exact enterGroup_own _ Y true carried "" default hs
  let F : Stepping := { st1 with s.runningAgents := ra }
  let Y' : Task := { Y with groupTaken := [], groupReturnTo := 0 }
  let B := endGroupEntryRuns F Y ((groupOf Y).getLastD Y.«at»)
  let X0 := mootAgentTask { B with s.tasks := putTask B.s.tasks (taskIndex B.s.tasks Y.id).1 Y' } Y.id
    Core.EntrySuperseded
  have ha' : (stepAt Y' Y.«at»).1.phase ≠ Accepting := ha
  have hm' : (stepAt Y' Y.«at»).1.phase ≠ Merging := hm
  obtain ⟨rest, hrest1, hrestS⟩ := enterGroup_effects F Y true carried "" default hs
  obtain ⟨ms, s0, op, h1, hs0, hs0t, hs0p, hop⟩ := enterMember_start X0 Y' Y.«at» true carried "" ha' hm'
  obtain ⟨W, hW⟩ : ∃ W, X0.effects = st.effects ++ W := by
    obtain ⟨ends, he⟩ := (Rows.endGroupEntryRuns_frame F Y _).append
    refine ⟨ends ++ startWithdrawals B.s.issue B.s.generation Y.id Core.EntrySuperseded B.s.lastEffect B.s.agentWaiters, ?_⟩
    show (mootAgentTask _ Y.id Core.EntrySuperseded).effects = _
    rw [mootAgentTask_spec]
    change B.effects ++ _ = _
    rw [show B.effects = st.effects ++ ends from he, List.append_assoc]
  have h2 : (enter st1 Y true carried "" default).effects = st.effects ++ (W ++ ms) ++ [s0, op] ++ rest := by
    rw [hE, hrest1]
    show (enterMember X0 Y' Y.«at» true carried "" default false default).effects ++ rest = _
    rw [h1, hW]
    simp only [List.append_assoc]
  have hrestB : ∀ e ∈ rest,
      ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id && e.owe.place == Y.«at») =
        false := by
    intro e he
    by_cases hk' : (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) = true
    · have hsk : IsStartKind e := by
        simp only [Bool.or_eq_true, beq_iff_eq] at hk'
        rcases hk' with h | h
        · exact Or.inl h
        · exact Or.inr (Or.inl h)
      have hne : e.owe.place ≠ Y.«at» := mem_groupAfter_ne (hrestS e he hsk).2
      have hne' : (e.owe.place == Y.«at») = false := by simpa using hne
      simp only [hne', Bool.and_false]
    · have hk'' : (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) = false := by simpa using hk'
      simp only [hk'', Bool.false_and]
  let st3 : Stepping := { st2 with effects := oweFailedFrom st2.effects st1.effects.length id Y.«at» why }
  have h3 : st3.effects = st.effects ++ (W ++ ms) ++ [{ s0 with owe.failed := why }, op] ++ rest := by
    show oweFailedFrom st2.effects st.effects.length id Y.«at» why = _
    rw [show st2.effects = st.effects ++ (W ++ ms) ++ [s0, op] ++ rest from h2]
    exact oweFailedFrom_last_rest st.effects (W ++ ms) rest s0 op id why hs0 (by rw [hs0t]; exact hY) hs0p hop
      hrestB
  have h3e : ∃ more, st3.effects = st.effects ++ more :=
    ⟨(W ++ ms) ++ [{ s0 with owe.failed := why }, op] ++ rest, by rw [h3]; simp only [List.append_assoc]⟩
  have hM3 : Mints st st3 := mints_oweFailedFrom hM2 (Nat.le_refl _) id Y.«at» why
  obtain ⟨more3, e3, -, i3, -⟩ := (show Mints st st3 from hM3)
  let L := (st3.effects.drop st1.effects.length).reverse
  have hL : L = more3.reverse := by
    show (st3.effects.drop st.effects.length).reverse = _
    rw [e3, List.drop_left]
  let f : Effect → Stepping → Id (ForInStep Stepping) := fun e r =>
    if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id && e.owe.place == Y.«at») =
        true then
      if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
      else pure (ForInStep.done r)
    else pure (ForInStep.yield r)
  have hout : out = Id.run (forIn L st3 f) := by
    simp only [out, inputTail, Id.run_bind, id_pure, id_run, id_bind, hkk]
    rfl
  -- no id the entry mints is the episode of a wait of another task from before it
  let Hf3 : Prop := ∀ y ∈ st.s.agentWaiters, y.task ≠ id → ∀ k, 1 ≤ k → k ≤ st3.effects.length - st.effects.length →
    y.episode ≠ st.s.lastEffect + Int64.ofNat k
  -- the marking keeps the effects, each wait of another task (marked at most), the count of each task's waits, what
  -- the tail mints, the input's own waits, and, where no minted id is the episode of another task's wait, that wait
  let P : Stepping → Prop := fun r => r.effects = st3.effects ∧
    (∀ y ∈ st.s.agentWaiters, y.task ≠ id → y ∈ r.s.agentWaiters ∨ { y with start.failed := why } ∈ r.s.agentWaiters) ∧
    (∀ T, T ≠ id → r.s.agentWaiters.countP (·.task == T) = st.s.agentWaiters.countP (·.task == T)) ∧
    Mints st r ∧ r.s.agentWaiters.countP (·.task == id) ≤ (groupOf Y).length ∧
    (Hf3 → ∀ y ∈ st.s.agentWaiters, y.task ≠ id → y ∈ r.s.agentWaiters)
  have hmark : ∀ r e, e ∈ L → P r → P (setAgentWaitFailure r e.id why) := by
    intro r e heL hr'
    obtain ⟨he, hw, hc', hm', ho', hf'⟩ := hr'
    obtain ⟨hep1, hep2, hep3⟩ := setAgentWaitFailure_episodes r e.id why
    have hM' : Mints st (setAgentWaitFailure r e.id why) := mints_trans hm' (mints_same hep1 hep2 hep3)
    have hF' : Hf3 → ∀ y ∈ st.s.agentWaiters, y.task ≠ id → y ∈ (setAgentWaitFailure r e.id why).s.agentWaiters := by
      intro hf y hy hyt
      refine mem_setAgentWaitFailure_of_ne (hf' hf y hy hyt) ?_
      have he3 : e ∈ more3 := by
        rw [hL] at heL
        exact List.mem_reverse.1 heL
      obtain ⟨k, k1, k2, hk⟩ := i3.ids e he3
      rw [hk]
      exact hf y hy hyt k k1 (by rw [e3, List.length_append]; omega)
    rcases setAgentWaitFailure_cases r e.id why with ⟨-, heq⟩ | ⟨j, hj, -, heq⟩
    · exact ⟨by rw [heq]; exact he, by rw [heq]; exact hw, by rw [heq]; exact hc', hM', by rw [heq]; exact ho', hF'⟩
    · refine ⟨by rw [heq]; exact he, fun y hy hyt => ?_, fun T hT => by rw [heq, countP_mark _ _ hj]; exact hc' T hT,
        hM', by rw [heq, countP_mark _ _ hj]; exact ho', hF'⟩
      rw [heq]
      rcases hw y hy hyt with hy' | hy'
      · rcases mem_set_or (j := j) (v := { r.s.agentWaiters[j] with start.failed := why }) hy' with h' | ⟨_, h'⟩
        · exact Or.inl h'
        · right
          rw [← h']
          exact List.mem_iff_getElem.2 ⟨j, by simpa using hj, List.getElem_set_self _⟩
      · rcases mem_set_or (j := j) (v := { r.s.agentWaiters[j] with start.failed := why }) hy' with h' | ⟨_, h'⟩
        · exact Or.inr h'
        · right
          have : { r.s.agentWaiters[j] with start.failed := why } = { y with start.failed := why } := by rw [h']
          rw [← this]
          exact List.mem_iff_getElem.2 ⟨j, by simpa using hj, List.getElem_set_self _⟩
  have hX : P (Id.run (forIn L st3 f)) := by
    refine forIn_inv_mem (β := Stepping) L st3 f P ⟨rfl, fun y hy hyt => Or.inl (h2w.1 y hy hyt), h2w.2, hM3,
      hown2, fun _ y hy hyt => h2w.1 y hy hyt⟩ ?_
    intro e heL r hr'
    simp only [f]
    split
    · split
      · exact hmark r e heL hr'
      · exact hr'
    · exact hr'
  rw [hout]
  obtain ⟨hXe, hXw, hXc, hXm, hXo, hXf⟩ := hX
  obtain ⟨more, hmore⟩ := h3e
  exact ⟨⟨more, by rw [hXe, hmore]⟩, hXw, hXc, hXm, hXo,
    fun hf => hXf fun y hy hyt k k1 k2 => hf y hy hyt k k1 (by rw [hXe]; exact k2)⟩

/-- Where the agent of the step is busy, the entry leaves exactly one wait of the entered task, and as many waits of
each other task as before. -/
theorem enter_busy_counts (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t)
    (hG : grouped t = false)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) (hc : ¬ ChildrenHold st.s t ended.phase) (hb : Busy st.s t) :
    let out := enter st t true c reason ended
    out.s.agentWaiters.countP (·.task == t.id) = 1 ∧
    ∀ T, T ≠ t.id → out.s.agentWaiters.countP (·.task == T) = st.s.agentWaiters.countP (·.task == T) := by
  intro out
  have hch : ChildrenHold st.s t ended.phase ↔ childrenHold (forgetRunningAgent st t.id) t ended.phase = true := by
    rw [childrenHold_forget]
    exact childrenHold_iff st t ended.phase (by omega)
  have hbusy : Busy st.s t ↔ agentBusy (forgetRunningAgent st t.id).s t (stepAt t t.«at»).1
      (stepAt t t.«at»).1.claim = true :=
    (busy_forget st t).symm.trans (busy_iff _ t)
  have hcases := enter_cases st t c reason ended k hkk hget hG ha hr hm
  obtain ⟨ra, hra, -, -⟩ := forget_eq st t.id
  simp only [out]
  rw [hcases, ite_eq_right (fun h => hc (hch.2 h)), ite_eq_left (hbusy.1 hb), hra]
  obtain ⟨ms, aa, op, tail, w, cmp, -, -, -, -, -, -, e7, e8, -, -, w3, -⟩ :=
    busyBlock_shape { st with s.runningAgents := ra } t (stepAt t t.«at»).1 c reason ended
  rw [e7]
  refine ⟨?_, fun T hT => ?_⟩
  · rw [countP_put _ _ _ _ (fun y hy _ => by simpa using (List.mem_filter.1 hy).2), List.countP_filter,
      List.countP_eq_zero.2 (fun a _ => by simp)]
    simp [w3]
  · have hne : ∀ y ∈ st.s.agentWaiters.filter (·.task != t.id), cmp y w = .eq → (y.task == T) = false :=
      fun y hy hcm => absurd hcm (e8 y (by simpa using (List.mem_filter.1 hy).2))
    rw [countP_put _ _ _ _ hne, List.countP_filter]
    have hw : (w.task == T) = false := by rw [w3]; simpa using fun h => hT h.symm
    rw [hw]
    simp only [Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
    congr 1
    funext a
    by_cases h : a.task = T
    · simp [h, hT]
    · simp [h]

theorem endedTail_length {ended : Notice} {t1 t2 : List Effect} (h1 : EndedTail ended t1) (h2 : EndedTail ended t2) :
    t1.length = t2.length := by
  rcases h1 with ⟨e1, rfl⟩ | ⟨e1, n1, rfl, -⟩ <;> rcases h2 with ⟨e2, rfl⟩ | ⟨e2, n2, rfl, -⟩
  · rfl
  · exact absurd e1 e2
  · exact absurd e2 e1
  · rfl

/-- Where the agent of the step is busy, the `await_agent` of the entry has the id after its withdrawals, which are at
most one per task owed and one per held start. -/
theorem enter_busy_await_id (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t)
    (hG : grouped t = false)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) (hc : ¬ ChildrenHold st.s t ended.phase) (hb : Busy st.s t) :
    ∀ ms aa op tail, (enter st t true c reason ended).effects = st.effects ++ ms ++ [aa, op] ++ tail →
      EndedTail ended tail →
      aa.id = st.s.lastEffect + Int64.ofNat ms.length + 1 ∧ ms.length ≤ st.s.owed.length + st.s.agentWaiters.length := by
  intro ms aa op tail he het
  have hch : ChildrenHold st.s t ended.phase ↔ childrenHold (forgetRunningAgent st t.id) t ended.phase = true := by
    rw [childrenHold_forget]
    exact childrenHold_iff st t ended.phase (by omega)
  have hbusy : Busy st.s t ↔ agentBusy (forgetRunningAgent st t.id).s t (stepAt t t.«at»).1
      (stepAt t t.«at»).1.claim = true :=
    (busy_forget st t).symm.trans (busy_iff _ t)
  have hcases := enter_cases st t c reason ended k hkk hget hG ha hr hm
  obtain ⟨ra, hra, -, -⟩ := forget_eq st t.id
  rw [hcases, ite_eq_right (fun h => hc (hch.2 h)), ite_eq_left (hbusy.1 hb), hra] at he
  obtain ⟨ms1, ms2, aa', op', tail', h1, h2, h3, h4, h5⟩ :=
    busyBlock_id { st with s.runningAgents := ra } t (stepAt t t.«at»).1 c reason ended
  rw [h1] at he
  have hl := endedTail_length het h2
  have e1 : (st.effects ++ ms ++ [aa]) ++ ([op] ++ tail) = (st.effects ++ (ms1 ++ ms2) ++ [aa']) ++ ([op'] ++ tail') := by
    simp only [List.append_assoc, List.cons_append, List.nil_append] at he ⊢
    exact he.symm
  obtain ⟨e2, -⟩ := List.append_inj' e1 (by simp [hl])
  obtain ⟨e3, e4⟩ := List.append_inj' e2 rfl
  have hms : ms = ms1 ++ ms2 := List.append_cancel_left e3
  rw [List.singleton_inj] at e4
  subst e4 hms
  refine ⟨?_, by simp only [List.length_append]; exact Nat.add_le_add h4 h5⟩
  rw [h3, List.length_append, Int64.ofNat_add]
  show st.s.lastEffect + _ + _ + 1 = _
  rw [Int64.add_assoc st.s.lastEffect]

/-- An entry no children hold: ids minted only through `emit`, at most one withdrawal per task owed and per held
start, then its start, its open and the move's phase-finished notice; one task owed more at most, and one held start
more at most. -/
theorem enter_counts (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t)
    (hG : grouped t = false)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) (hc : ¬ ChildrenHold st.s t ended.phase) :
    let out := enter st t true c reason ended
    Grows st out ∧ out.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length + 3 ∧
      out.s.owed.length ≤ st.s.owed.length + 1 ∧ out.s.agentWaiters.length ≤ st.s.agentWaiters.length + 1 := by
  intro out
  have hch : ChildrenHold st.s t ended.phase ↔ childrenHold (forgetRunningAgent st t.id) t ended.phase = true := by
    rw [childrenHold_forget]
    exact childrenHold_iff st t ended.phase (by omega)
  have hcases := enter_cases st t c reason ended k hkk hget hG ha hr hm
  obtain ⟨ra, hra, -, -⟩ := forget_eq st t.id
  simp only [out]
  rw [hcases, ite_eq_right (fun h => hc (hch.2 h)), hra]
  by_cases hb : agentBusy { st with s.runningAgents := ra }.s t (stepAt t t.«at»).1 (stepAt t t.«at»).1.claim = true
  · rw [ite_eq_left hb]
    obtain ⟨g, l, o, w⟩ := busyBlock_counts { st with s.runningAgents := ra } t (stepAt t t.«at»).1 c reason ended
    exact ⟨g, l, Nat.le_trans o (Nat.le_succ _), w⟩
  · rw [ite_eq_right hb]
    obtain ⟨g, l, o, w⟩ := enterReady_counts { st with s.runningAgents := ra } t (stepAt t t.«at»).1
      (stepAt t t.«at»).1.claim true c reason ended hm
    exact ⟨g, l, o, Nat.le_trans w (Nat.le_succ _)⟩

theorem oweFailedFrom_length (effects : List Effect) («from» : Nat) (id : String) {place : Int64} (why : FailedInput) :
    (oweFailedFrom effects «from» id place why).length = effects.length := by
  unfold oweFailedFrom
  simp only [Id.run_bind]
  split <;> simp

/-- One input's tail mints ids only through `emit`: at most the entry's; one task owed more at most, and one held
start more at most. -/
theorem inputTail_counts (st : Stepping) (id : String) (Y : Task) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id) (hY : Y.id = id)
    (hG : grouped Y = false)
    (ha : (stepAt Y Y.«at»).1.phase ≠ Accepting) (hr : (stepAt Y Y.«at»).1.phase ≠ Retro)
    (hm : (stepAt Y Y.«at»).1.phase ≠ Merging) :
    let out := inputTail st id Y why carried
    Grows st out ∧
      out.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length + 3 ∧
      out.s.owed.length ≤ st.s.owed.length + 1 ∧ out.s.agentWaiters.length ≤ st.s.agentWaiters.length + 1 := by
  intro out
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks k Y }
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put (by rw [hid, hY])
  have hidx : (taskIndex st1.s.tasks Y.id).1 = k := by rw [taskIndex_of_ids _ hids, hY, hkk]
  have hget : st1.s.tasks.getD k default = Y := by
    show (putTask st.s.tasks k Y).getD k default = Y
    simp [putTask, List.getD_eq_getElem?_getD, hk]
  have hlen1 : k < st1.s.tasks.length := by
    show k < (putTask st.s.tasks k Y).length
    simp [putTask, hk]
  obtain ⟨g2, l2, o2, w2⟩ := enter_counts st1 Y carried "" default k hidx hlen1 hget hG ha hr hm
    (not_childrenHold_default st1.s Y)
  let st2 := enter st1 Y true carried "" default
  let st3 : Stepping := { st2 with effects := oweFailedFrom st2.effects st1.effects.length id Y.«at» why }
  let L := (st3.effects.drop st1.effects.length).reverse
  let f : Effect → Stepping → Id (ForInStep Stepping) := fun e r =>
    if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id && e.owe.place == Y.«at») =
        true then
      if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
      else pure (ForInStep.done r)
    else pure (ForInStep.yield r)
  have hout : out = Id.run (forIn L st3 f) := by
    simp only [out, inputTail, Id.run_bind, id_pure, id_run, id_bind, hkk]
    rfl
  have hf : ∀ e r, (ForInStep.val (f e r)).effects = r.effects ∧
      (ForInStep.val (f e r)).s.lastEffect = r.s.lastEffect ∧ (ForInStep.val (f e r)).s.owed = r.s.owed ∧
      (ForInStep.val (f e r)).s.agentWaiters.length = r.s.agentWaiters.length := by
    intro e r
    simp only [f]
    split
    · split
      · rcases setAgentWaitFailure_cases r e.id why with ⟨-, h⟩ | ⟨j, hj, -, h⟩
        · rw [h]
          exact ⟨rfl, rfl, rfl, rfl⟩
        · rw [h]
          exact ⟨rfl, rfl, rfl, List.length_set⟩
      · exact ⟨rfl, rfl, rfl, rfl⟩
    · exact ⟨rfl, rfl, rfl, rfl⟩
  have hX : (Id.run (forIn L st3 f)).effects = st3.effects ∧ (Id.run (forIn L st3 f)).s.lastEffect = st3.s.lastEffect ∧
      (Id.run (forIn L st3 f)).s.owed = st3.s.owed ∧
      (Id.run (forIn L st3 f)).s.agentWaiters.length = st3.s.agentWaiters.length :=
    forIn_inv (β := Stepping) L st3 f (fun r => r.effects = st3.effects ∧ r.s.lastEffect = st3.s.lastEffect ∧
      r.s.owed = st3.s.owed ∧ r.s.agentWaiters.length = st3.s.agentWaiters.length) ⟨rfl, rfl, rfl, rfl⟩
      (fun e r hr => ⟨(hf e r).1.trans hr.1, (hf e r).2.1.trans hr.2.1, (hf e r).2.2.1.trans hr.2.2.1,
        (hf e r).2.2.2.trans hr.2.2.2⟩)
  rw [hout]
  generalize Id.run (forIn L st3 f) = X at hX
  obtain ⟨hXe, hXl, hXo, hXw⟩ := hX
  have h3len : st3.effects.length = st2.effects.length := oweFailedFrom_length _ _ _ _
  have g3 : Grows st2 st3 := grows_same h3len rfl
  have gX : Grows st3 X := grows_same (by rw [hXe]) hXl
  have l2' : st2.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length + 3 := l2
  refine ⟨grows_trans (g2 : Grows st st2) (grows_trans g3 gX), ?_, ?_, ?_⟩
  · rw [hXe, h3len]
    omega
  · rw [hXo]
    exact o2
  · rw [hXw]
    exact w2

/-- A grouped input's tail mints ids only through `emit`: its group's entry's (`enterGroup_counts`), with `n` the
group's members; one task owed and one held start more at most for each member. -/
theorem inputTail_group_counts (st : Stepping) (id : String) (Y : Task) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id) (hY : Y.id = id)
    (hg : (grouped Y && isStepPlace Y Y.«at») = true)
    (hr : (stepAt Y Y.«at»).1.phase ≠ Retro) (hm : (stepAt Y Y.«at»).1.phase ≠ Merging) :
    let out := inputTail st id Y why carried
    let n := (groupOf Y).length
    Grows st out ∧
      out.effects.length ≤ st.effects.length + st.s.agentWaiters.length +
        n * (st.s.owed.length + st.s.agentWaiters.length + 2 * n + 3) + groupEntryRunCount st.s Y ∧
      out.s.owed.length ≤ st.s.owed.length + n ∧ out.s.agentWaiters.length ≤ st.s.agentWaiters.length + n := by
  intro out n
  have hs : isStepPlace Y Y.«at» = true := by
    simp only [Bool.and_eq_true] at hg
    exact hg.2
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks k Y }
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put (by rw [hid, hY])
  have hidx : (taskIndex st1.s.tasks Y.id).1 = k := by rw [taskIndex_of_ids _ hids, hY, hkk]
  have hget : st1.s.tasks.getD k default = Y := by
    show (putTask st.s.tasks k Y).getD k default = Y
    simp [putTask, List.getD_eq_getElem?_getD, hk]
  have hlen1 : 0 < st1.s.tasks.length := by
    show 0 < (putTask st.s.tasks k Y).length
    simp only [putTask, List.length_set]
    omega
  have hc : childrenHold (forgetRunningAgent st1 Y.id) Y (default : Notice).phase = false := by
    rw [childrenHold_forget]
    cases h : childrenHold st1 Y (default : Notice).phase
    · rfl
    · exact absurd ((childrenHold_iff st1 Y _ hlen1).2 h) (not_childrenHold_default st1.s Y)
  have hE := enter_group_eq st1 Y carried "" default k hidx hget hg hr hm hc
  obtain ⟨ra, rows, hpre⟩ := clearSignOff_forget_eq st1 Y
  rw [hpre] at hE
  obtain ⟨g2, l2, o2, w2⟩ := enterGroup_counts { st1 with s.runningAgents := ra, s.rows := rows }
    Y true carried "" default hs
  let st2 := enter st1 Y true carried "" default
  have g2' : Grows st st2 := by
    show Grows st (enter st1 Y true carried "" default)
    rw [hE]
    exact g2
  have l2' : st2.effects.length ≤ st.effects.length + st.s.agentWaiters.length +
      n * (st.s.owed.length + st.s.agentWaiters.length + 2 * n + 3) + groupEntryRunCount st.s Y := by
    show (enter st1 Y true carried "" default).effects.length ≤ _
    rw [hE]
    exact l2
  have o2' : st2.s.owed.length ≤ st.s.owed.length + n := by
    show (enter st1 Y true carried "" default).s.owed.length ≤ _
    rw [hE]
    exact o2
  have w2' : st2.s.agentWaiters.length ≤ st.s.agentWaiters.length + n := by
    show (enter st1 Y true carried "" default).s.agentWaiters.length ≤ _
    rw [hE]
    exact w2
  let st3 : Stepping := { st2 with effects := oweFailedFrom st2.effects st1.effects.length id Y.«at» why }
  let L := (st3.effects.drop st1.effects.length).reverse
  let f : Effect → Stepping → Id (ForInStep Stepping) := fun e r =>
    if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id && e.owe.place == Y.«at») =
        true then
      if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
      else pure (ForInStep.done r)
    else pure (ForInStep.yield r)
  have hout : out = Id.run (forIn L st3 f) := by
    simp only [out, inputTail, Id.run_bind, id_pure, id_run, id_bind, hkk]
    rfl
  have hf : ∀ e r, (ForInStep.val (f e r)).effects = r.effects ∧
      (ForInStep.val (f e r)).s.lastEffect = r.s.lastEffect ∧ (ForInStep.val (f e r)).s.owed = r.s.owed ∧
      (ForInStep.val (f e r)).s.agentWaiters.length = r.s.agentWaiters.length := by
    intro e r
    simp only [f]
    split
    · split
      · rcases setAgentWaitFailure_cases r e.id why with ⟨-, h⟩ | ⟨j, hj, -, h⟩
        · rw [h]
          exact ⟨rfl, rfl, rfl, rfl⟩
        · rw [h]
          exact ⟨rfl, rfl, rfl, List.length_set⟩
      · exact ⟨rfl, rfl, rfl, rfl⟩
    · exact ⟨rfl, rfl, rfl, rfl⟩
  have hX : (Id.run (forIn L st3 f)).effects = st3.effects ∧ (Id.run (forIn L st3 f)).s.lastEffect = st3.s.lastEffect ∧
      (Id.run (forIn L st3 f)).s.owed = st3.s.owed ∧
      (Id.run (forIn L st3 f)).s.agentWaiters.length = st3.s.agentWaiters.length :=
    forIn_inv (β := Stepping) L st3 f (fun r => r.effects = st3.effects ∧ r.s.lastEffect = st3.s.lastEffect ∧
      r.s.owed = st3.s.owed ∧ r.s.agentWaiters.length = st3.s.agentWaiters.length) ⟨rfl, rfl, rfl, rfl⟩
      (fun e r hr => ⟨(hf e r).1.trans hr.1, (hf e r).2.1.trans hr.2.1, (hf e r).2.2.1.trans hr.2.2.1,
        (hf e r).2.2.2.trans hr.2.2.2⟩)
  rw [hout]
  generalize Id.run (forIn L st3 f) = X at hX
  obtain ⟨hXe, hXl, hXo, hXw⟩ := hX
  have h3len : st3.effects.length = st2.effects.length := oweFailedFrom_length _ _ _ _
  have g3 : Grows st2 st3 := grows_same h3len rfl
  have gX : Grows st3 X := grows_same (by rw [hXe]) hXl
  refine ⟨grows_trans g2' (grows_trans g3 gX), ?_, ?_, ?_⟩
  · rw [hXe, h3len]
    exact l2'
  · rw [hXo]
    exact o2'
  · rw [hXw]
    exact w2'

/-- One input's tail (`inputTail`): the input `Y` written at its index and entered moved back with no
phase-finished notice, its start marked with `why`. Under `IdsBelow` and the Int64 bound, the start's id is no held
start's Episode, so the mark lands on the input's own wait. -/
theorem inputTail_exact (st : Stepping) (id : String) (Y : Task) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id) (hY : Y.id = id)
    (hG : grouped Y = false)
    (ha : (stepAt Y Y.«at»).1.phase ≠ Accepting) (hr : (stepAt Y Y.«at»).1.phase ≠ Retro)
    (hm : (stepAt Y Y.«at»).1.phase ≠ Merging) :
    let out := inputTail st id Y why carried
    let step := (stepAt Y Y.«at»).1
    out.s.tasks.length = st.s.tasks.length ∧
    (∀ j, j ≠ k → out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    (∀ i, starts i out = starts i st + one id i) ∧
    (Busy st.s Y →
      out.s.tasks.getD k default = { Y with wait := WaitAgent } ∧
      ∃ ms aa op, out.effects = st.effects ++ ms ++ [aa, op] ∧ (∀ x ∈ ms, MootOf st Y step x) ∧
        aa.kind = EffectAwaitAgent ∧
        aa.owe = { (default : Owe) with
          claim := step.claim, role := step.role, task := id, place := Y.«at», phase := step.phase,
          movedBack := true, report := carried, failed := why, groupReports := st.carry } ∧
        OpenRight st.s.issue st.s.owner aa op ∧ aa.id = st.s.lastEffect + Int64.ofNat ms.length + 1 ∧
        (∃ w ∈ out.s.agentWaiters, w.task = id ∧ w.episode = aa.id ∧ w.place = Y.«at» ∧ w.role = step.role ∧
          w.claim = step.claim ∧ w.generation = st.s.generation ∧ w.since = st.«at» ∧ w.childrenHeld = false ∧
          w.agent = (agentOn step step.claim).planned ∧ w.claimAgent = (agentOn step step.claim).claim ∧
          { w.start with failed := why } = aa.owe ∧ (∀ x ∈ out.s.agentWaiters, x.task = id → x = w) ∧
          (IdsBelow st → 0 ≤ st.s.lastEffect.toInt ∧
              st.s.lastEffect.toInt + st.s.owed.length + st.s.agentWaiters.length < 2 ^ 63 - 1 →
            w.start = aa.owe ∧ ∀ x ∈ out.s.agentWaiters, x = w ∨ x ∈ st.s.agentWaiters ∧ x.task ≠ id)) ∧
        (∀ x ∈ st.s.agentWaiters, x.task ≠ id →
          x ∈ out.s.agentWaiters ∨ { x with start.failed := why } ∈ out.s.agentWaiters) ∧
        (IdsBelow st → 0 ≤ st.s.lastEffect.toInt ∧
            st.s.lastEffect.toInt + st.s.owed.length + st.s.agentWaiters.length < 2 ^ 63 - 1 →
          ∀ x ∈ st.s.agentWaiters, x.task ≠ id → x ∈ out.s.agentWaiters) ∧
        out.s.agentWaiters.countP (·.task == id) = 1 ∧
        (∀ T, T ≠ id → out.s.agentWaiters.countP (·.task == T) = st.s.agentWaiters.countP (·.task == T))) ∧
    (¬ Busy st.s Y →
      out.s.tasks.getD k default = Y ∧
      ∃ ms ot op, out.effects = st.effects ++ ms ++ [ot, op] ∧ (∀ x ∈ ms, MootOf st Y step x) ∧
        ot.kind = EffectOweTask ∧
        ot.owe = { (default : Owe) with
          claim := step.claim, role := step.role, task := id, place := Y.«at», phase := step.phase,
          entry := nextEntry st.s step.role, movedBack := true, report := carried, failed := why,
          groupReports := st.carry } ∧
        OpenRight st.s.issue st.s.owner ot op ∧ out.s.agentWaiters = st.s.agentWaiters.filter (·.task != id)) := by
  intro out step
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks k Y }
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put (by rw [hid, hY])
  have hidx : (taskIndex st1.s.tasks Y.id).1 = k := by rw [taskIndex_of_ids _ hids, hY, hkk]
  have hget : st1.s.tasks.getD k default = Y := by
    show (putTask st.s.tasks k Y).getD k default = Y
    simp [putTask, List.getD_eq_getElem?_getD, hk]
  have hlen1 : k < st1.s.tasks.length := by
    show k < (putTask st.s.tasks k Y).length
    simp [putTask, hk]
  obtain ⟨hst, -, hlen, hoth, -, hB, hR⟩ := enter_exact st1 Y carried "" default k hidx hlen1 hget hG ha hr hm
  have hnc := not_childrenHold_default st1.s Y
  have hbp : Busy st1.s Y ↔ Busy st.s Y := busy_put st.s k Y (by rw [hid, hY])
  let st2 := enter st1 Y true carried "" default
  let st3 : Stepping := { st2 with effects := oweFailedFrom st2.effects st1.effects.length id Y.«at» why }
  let L := (st3.effects.drop st1.effects.length).reverse
  let f : Effect → Stepping → Id (ForInStep Stepping) := fun e r =>
    if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id && e.owe.place == Y.«at») =
        true then
      if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
      else pure (ForInStep.done r)
    else pure (ForInStep.yield r)
  have hout : out = Id.run (forIn L st3 f) := by
    simp only [out, inputTail, Id.run_bind, id_pure, id_run, id_bind, hkk]
    rfl
  have hf : ∀ e r, (ForInStep.val (f e r)).s.tasks = r.s.tasks ∧ (ForInStep.val (f e r)).effects = r.effects := by
    intro e r
    simp only [f]
    split
    · split
      · exact setAgentWaitFailure_tasks r e.id why
      · exact ⟨rfl, rfl⟩
    · exact ⟨rfl, rfl⟩
  have hX : (Id.run (forIn L st3 f)).s.tasks = st3.s.tasks ∧ (Id.run (forIn L st3 f)).effects = st3.effects :=
    forIn_inv (β := Stepping) L st3 f (fun r => r.s.tasks = st3.s.tasks ∧ r.effects = st3.effects) ⟨rfl, rfl⟩
      (fun e r hr => ⟨(hf e r).1.trans hr.1, (hf e r).2.trans hr.2⟩)
  rw [hout]
  generalize hXd : Id.run (forIn L st3 f) = X at hX ⊢
  obtain ⟨hXt, hXe⟩ := hX
  have hTs : ∀ i, starts i X = starts i st3 := by
    intro i
    show X.effects.countP (isStart i) = _
    rw [hXe]
    rfl
  have h3s : ∀ i, starts i st3 = starts i st2 := fun i => countP_oweFailedFrom (isStart i) (isStart_failed i) _ _ _ _
  have hY1 : st1.effects.length = st.effects.length := rfl
  refine ⟨?_, fun j hj => ?_, fun i => ?_, fun hb => ?_, fun hb => ?_⟩
  · rw [hXt]
    show st2.s.tasks.length = _
    rw [hlen]
    simp [st1, putTask]
  · rw [hXt]
    show st2.s.tasks.getD j default = _
    rw [hoth j hj]
    show (putTask st.s.tasks k Y).getD j default = _
    simp [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]
  · rw [hTs, h3s, hst, hY]
    rfl
  · obtain ⟨hT, ms, aa, op, tail, w, he, hms, hak, haw, hor, het, hwm, hws, hwe, hwt, hwp, hwr, hwc, hwg, hwsi, hwch,
      hwa, hwca, hwout, hwkeep, -⟩ := hB hnc (hbp.2 hb)
    obtain ⟨hc1, hcT⟩ := enter_busy_counts st1 Y carried "" default k hidx hlen1 hget hG ha hr hm hnc (hbp.2 hb)
    obtain ⟨hid1, hn1⟩ := enter_busy_await_id st1 Y carried "" default k hidx hlen1 hget hG ha hr hm hnc (hbp.2 hb)
      ms aa op tail he het
    have hfresh : IdsBelow st → 0 ≤ st.s.lastEffect.toInt ∧
        st.s.lastEffect.toInt + st.s.owed.length + st.s.agentWaiters.length < 2 ^ 63 - 1 →
        ∀ x ∈ st.s.agentWaiters, x.episode ≠ aa.id := by
      intro hI hBd
      rw [hid1]
      exact fresh_after hI hBd hn1
    rw [endedTail_default het, List.append_nil] at he
    have hst3 : st3.effects = st.effects ++ ms ++ [{ aa with owe.failed := why }, op] := by
      show oweFailedFrom st2.effects st1.effects.length id Y.«at» why = _
      rw [he, hY1]
      exact oweFailedFrom_last st.effects ms aa op id why (by rw [hak]; decide) (by rw [haw]; exact hY)
        (by rw [haw]) hor.1
    have hL : L = [op, { aa with owe.failed := why }] ++ ms.reverse := by
      show (st3.effects.drop st1.effects.length).reverse = _
      rw [hst3, hY1, List.append_assoc, List.drop_left' rfl]
      simp
    have hXv : X = setAgentWaitFailure st3 aa.id why := by
      have h1 : f op st3 = pure (ForInStep.yield st3) := by
        have : (op.kind == EffectOweTask || op.kind == EffectAwaitAgent) = false := by rw [hor.1]; decide
        simp only [f, this, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      have h2 : f { aa with owe.failed := why } st3 = pure (ForInStep.done (setAgentWaitFailure st3 aa.id why)) := by
        have hc1 : ((aa.kind == EffectOweTask || aa.kind == EffectAwaitAgent) && aa.owe.task == id &&
            aa.owe.place == Y.«at») = true := by
          rw [hak, haw]
          simp [hY]
        have hc2 : (aa.kind == EffectAwaitAgent) = true := by rw [hak]; decide
        exact (ite_eq_left hc1).trans (ite_eq_left hc2)
      rw [← hXd, hL]
      simp only [List.cons_append, List.forIn_cons, h1, h2, pure_bind, Id.run_pure]
    rcases setAgentWaitFailure_cases st3 aa.id why with ⟨hnone, -⟩ | ⟨j, hj, hje, hsv⟩
    · exact absurd hwe (hnone w hwm)
    have hTw : X.s.agentWaiters = st3.s.agentWaiters.set j { st3.s.agentWaiters[j] with start.failed := why } := by
      rw [hXv, hsv]
    generalize X = O at hTw hXt hXe ⊢
    have hcnt1 : O.s.agentWaiters.countP (·.task == id) = 1 := by
      rw [hTw, countP_mark _ j hj, ← hY]
      exact hc1
    have hjst : st3.s.agentWaiters[j].task ≠ id → st3.s.agentWaiters[j] ∈ st.s.agentWaiters := fun hjt => by
      rcases hwout _ (List.getElem_mem hj) with h | h
      · exact absurd (h ▸ hwt.trans hY) hjt
      · exact h.1
    have hK : ∀ x ∈ st.s.agentWaiters, x.task ≠ id →
        x ∈ O.s.agentWaiters ∨ { x with start.failed := why } ∈ O.s.agentWaiters := by
      intro x hx hxt
      rw [hTw]
      rcases mem_set_or (hwkeep x hx (by rw [hY]; exact hxt)) with h | ⟨_, h⟩
      · exact Or.inl h
      · right
        rw [← h]
        exact List.mem_set hj _
    have hKp : IdsBelow st → 0 ≤ st.s.lastEffect.toInt ∧
        st.s.lastEffect.toInt + st.s.owed.length + st.s.agentWaiters.length < 2 ^ 63 - 1 →
        ∀ x ∈ st.s.agentWaiters, x.task ≠ id → x ∈ O.s.agentWaiters := by
      intro hI hBd x hx hxt
      rw [hTw]
      rcases mem_set_or (hwkeep x hx (by rw [hY]; exact hxt)) with h | ⟨_, h⟩
      · exact h
      · exact absurd (h ▸ hje) (hfresh hI hBd x hx)
    have hcntT : ∀ T, T ≠ id → O.s.agentWaiters.countP (·.task == T) = st.s.agentWaiters.countP (·.task == T) := by
      intro T hT'
      rw [hTw, countP_mark _ j hj]
      exact hcT T (by rw [hY]; exact hT')
    have hW : ∃ w' ∈ O.s.agentWaiters, w'.task = id ∧ w'.episode = aa.id ∧ w'.place = Y.«at» ∧
        w'.role = step.role ∧ w'.claim = step.claim ∧ w'.generation = st.s.generation ∧ w'.since = st.«at» ∧
        w'.childrenHeld = false ∧ w'.agent = (agentOn step step.claim).planned ∧
        w'.claimAgent = (agentOn step step.claim).claim ∧
        { w'.start with failed := why } = ({ aa with owe.failed := why } : Effect).owe ∧
        (∀ x ∈ O.s.agentWaiters, x.task = id → x = w') ∧
        (IdsBelow st → 0 ≤ st.s.lastEffect.toInt ∧
            st.s.lastEffect.toInt + st.s.owed.length + st.s.agentWaiters.length < 2 ^ 63 - 1 →
          w'.start = ({ aa with owe.failed := why } : Effect).owe ∧
          ∀ x ∈ O.s.agentWaiters, x = w' ∨ x ∈ st.s.agentWaiters ∧ x.task ≠ id) := by
      by_cases hjt : st3.s.agentWaiters[j].task = id
      · have hjw : st3.s.agentWaiters[j] = w := by
          rcases hwout _ (List.getElem_mem hj) with h | h
          · exact h
          · exact absurd hjt (by rw [← hY]; exact h.2)
        have hmem : { w with start.failed := why } ∈ O.s.agentWaiters := by
          rw [hTw, ← hjw]
          exact List.mem_set hj _
        have huniq : ∀ x ∈ O.s.agentWaiters, x.task = id → x = { w with start.failed := why } := fun x hx hxt =>
          eq_of_countP_one hcnt1 hx (by simp [hxt]) hmem (by simp [hwt, hY])
        have hstart : { w with start.failed := why }.start = ({ aa with owe.failed := why } : Effect).owe := by
          show { w.start with failed := why } = { aa.owe with failed := why }
          rw [hws]
        refine ⟨_, hmem, hwt.trans hY, hwe, hwp, hwr, hwc, hwg, hwsi, hwch, hwa, hwca, by rw [hstart], huniq,
          fun _ _ => ⟨hstart, fun x hx => ?_⟩⟩
        by_cases hxt : x.task = id
        · exact Or.inl (huniq x hx hxt)
        · right
          rw [hTw] at hx
          rcases mem_set_cases hx with rfl | ⟨m, hm, -, rfl⟩
          · exact absurd (by rw [hjw]; exact hwt.trans hY) hxt
          · rcases hwout _ (List.getElem_mem hm) with h | h
            · exact absurd (by rw [h]; exact hwt.trans hY) hxt
            · exact ⟨h.1, hxt⟩
      · have hmem : w ∈ O.s.agentWaiters := by
          rw [hTw]
          rcases mem_set_or hwm with h | ⟨_, h⟩
          · exact h
          · exact absurd (by rw [h]; exact hwt.trans hY) hjt
        refine ⟨w, hmem, hwt.trans hY, hwe, hwp, hwr, hwc, hwg, hwsi, hwch, hwa, hwca, by rw [hws],
          fun x hx hxt => eq_of_countP_one hcnt1 hx (by simp [hxt]) hmem (by simp [hwt, hY]),
          fun hI hBd => absurd hje (hfresh hI hBd _ (hjst hjt))⟩
    refine ⟨by rw [hXt]; exact hT, ms, { aa with owe.failed := why }, op, ?_, hms, hak, ?_,
      openRight_congr hor ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ ⟨rfl, rfl⟩, hid1, hW, hK, hKp, hcnt1, hcntT⟩
    · rw [hXe, hst3]
    · show { aa.owe with failed := why } = _
      rw [haw, hY]
      rfl
  · obtain ⟨hT, ms, ot, op, tail, he, hms, hok, how, hor, het, hwf, -⟩ := hR hnc (fun h => hb (hbp.1 h))
    rw [endedTail_default het, List.append_nil] at he
    have hst3 : st3.effects = st.effects ++ ms ++ [{ ot with owe.failed := why }, op] := by
      show oweFailedFrom st2.effects st1.effects.length id Y.«at» why = _
      rw [he, hY1]
      exact oweFailedFrom_last st.effects ms ot op id why (by rw [hok]; decide) (by rw [how]; exact hY)
        (by rw [how]) hor.1
    have hL : L = [op, { ot with owe.failed := why }] ++ ms.reverse := by
      show (st3.effects.drop st1.effects.length).reverse = _
      rw [hst3, hY1, List.append_assoc, List.drop_left' rfl]
      simp
    have hXv : X = st3 := by
      have h1 : f op st3 = pure (ForInStep.yield st3) := by
        have : (op.kind == EffectOweTask || op.kind == EffectAwaitAgent) = false := by rw [hor.1]; decide
        simp only [f, this, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      have h2 : f { ot with owe.failed := why } st3 = pure (ForInStep.done st3) := by
        have hc1 : ((ot.kind == EffectOweTask || ot.kind == EffectAwaitAgent) && ot.owe.task == id &&
            ot.owe.place == Y.«at») = true := by
          rw [hok, how]
          simp [hY]
        have hc2 : (ot.kind == EffectAwaitAgent) = false := by rw [hok]; decide
        exact (ite_eq_left hc1).trans (ite_eq_right (by rw [hc2]; decide))
      rw [← hXd, hL]
      simp only [List.cons_append, List.forIn_cons, h1, h2, pure_bind, Id.run_pure]
    refine ⟨by rw [hXt]; exact hT, ms, { ot with owe.failed := why }, op, ?_, hms, hok, ?_,
      openRight_congr hor ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ ⟨rfl, rfl⟩, ?_⟩
    · rw [hXe, hst3]
    · show { ot.owe with failed := why } = _
      rw [how, hY]
      rfl
    · rw [hXv, ← hY]
      exact hwf

end EnterExact

/-! ## The place a return leaves -/

/-- doc.go's "To return" and "To return the inputs" (LEGION's decision of 2026-12-19 04:37:14Z, #10082 design row 3):
what a return of `T` to `d` adds first. To another place than `T`'s, the moot of starts `Owed` holds for `T` at its
place, each by `no_longer_wanted`, Kind "step", Subject "<issue>/<task>/<place>/<role>/<entry>" of its run and Episode
its effect; to `T`'s own place, nothing. -/
def LeftAs (st : Stepping) (T : Task) (d : Int64) (M : List Effect) : Prop :=
  (d = T.«at» → M = []) ∧
    ∀ x ∈ M, ∃ o ∈ st.s.owed, o.task = T.id ∧ o.place = T.«at» ∧
      x = { (default : Effect) with
        id := x.id, kind := EffectMoot,
        moot := { kind := ObligationStep, subject := subjectOf st.s.issue o.task o.place o.role o.entry,
                  episode := o.effect, by_ := Core.NoLongerWanted } }

/-- `mootOwed` keeps only tasks its input owed. -/
theorem mootOwed_owed_sub (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    ∀ o ∈ (mootOwed q m by_).s.owed, o ∈ q.s.owed := by
  let P : Stepping × List Owed → Prop := fun r => r.1.s.owed = q.s.owed ∧ ∀ o ∈ r.2, o ∈ q.s.owed
  unfold mootOwed
  simp only [Id.run_bind]
  generalize hr : (forIn q.s.owed (q, ([] : List Owed)) _ : Id (Stepping × List Owed)) = r
  have hP : P r := by
    rw [← hr]
    refine forIn_inv_mem _ _ _ P ⟨rfl, by simp⟩ ?_
    intro o ho b hb
    obtain ⟨b1, b2⟩ := b
    obtain ⟨hb1, hb2⟩ := hb
    split
    · refine ⟨hb1, fun x hx => ?_⟩
      rcases List.mem_append.1 hx with hx | hx
      · exact hb2 x hx
      · rw [List.mem_singleton.1 hx]; exact ho
    · exact ⟨hb1, hb2⟩
  obtain ⟨h1, h2⟩ := hP
  rcases r with ⟨r1, r2⟩
  split
  · exact h2
  · intro o ho; rw [← h1]; exact ho

/-- The stepping a withdrawal of `M` leaves from `st`: `owed` as `ow`, one id minted per withdrawal, `M` appended. -/
abbrev leftShape (st : Stepping) (ow : List Owed) (M : List Effect) : Stepping :=
  { st with s.owed := ow, s.lastEffect := st.s.lastEffect + Int64.ofNat M.length, effects := st.effects ++ M }

/-- What `leftFrom` leaves: only `owed`, `lastEffect` and the effects written, one id minted per withdrawal, every
task it keeps owed owed before and no more of them than its input owed less its withdrawals, and the withdrawals
`LeftAs` names. -/
theorem leftFrom_shape (st : Stepping) (T : Task) (P : Int64) :
    ∃ ow M, leftFrom st T P = leftShape st ow M ∧
      (∀ o ∈ ow, o ∈ st.s.owed) ∧ ow.length + M.length ≤ st.s.owed.length ∧ LeftAs st T P M := by
  unfold leftFrom
  by_cases hp : P = T.«at»
  · rw [if_neg (by simp [hp])]
    refine ⟨st.s.owed, [], ?_, fun _ h => h, by simp, fun _ => rfl, by simp⟩
    show st = leftShape st st.s.owed []
    unfold leftShape
    rw [List.append_nil, List.length_nil, show Int64.ofNat 0 = 0 from rfl, Int64.add_zero]
  · rw [if_pos (by simp [hp])]
    have hsub := mootOwed_owed_sub st (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    obtain ⟨ms', e1, e2, -, -, -, e6⟩ := mootOwed_ids st (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    obtain ⟨ow, L, ms, h1, h2⟩ := EnterExact.mootOwed_eq st (fun o => o.task == T.id && o.place == T.«at»)
      Core.NoLongerWanted
    rw [h1] at hsub e1 e2 e6
    dsimp only at hsub e1 e2 e6
    have hms : ms = ms' := List.append_cancel_left e1
    rw [← hms] at e2 e6
    refine ⟨ow, ms, by rw [h1, e2], hsub, e6, fun hP => absurd hP hp, fun x hx => ?_⟩
    obtain ⟨o, ho, hm, hx⟩ := h2 x hx
    simp only [Bool.and_eq_true, beq_iff_eq] at hm
    exact ⟨o, ho, hm.1, hm.2, hx⟩

/-- A grouped return appends effects only, keeps every wait of another task (its start marked failed at most), and
keeps as many waits of each other task: its leaving appends withdrawals of tasks owed (`leftFrom_shape`), and its tail
keeps them so (`inputTail_group_keeps`). -/
theorem returnInput_group_keeps (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id)
    (hg : (grouped { st.s.tasks.getD k default with «at» := place } &&
      isStepPlace (st.s.tasks.getD k default) place) = true)
    (ha : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Accepting)
    (hr : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Merging) :
    let out := returnInput st id place why carried
    (∃ more, out.effects = st.effects ++ more) ∧
    (∀ y ∈ st.s.agentWaiters, y.task ≠ id →
      y ∈ out.s.agentWaiters ∨ { y with start.failed := why } ∈ out.s.agentWaiters) ∧
    (∀ T, T ≠ id → out.s.agentWaiters.countP (·.task == T) = st.s.agentWaiters.countP (·.task == T)) ∧
    Mints st out ∧
    out.s.agentWaiters.countP (·.task == id) ≤ (groupOf { st.s.tasks.getD k default with «at» := place }).length ∧
    ((∀ y ∈ st.s.agentWaiters, y.task ≠ id → ∀ k, 1 ≤ k → k ≤ out.effects.length - st.effects.length →
        y.episode ≠ st.s.lastEffect + Int64.ofNat k) →
      ∀ y ∈ st.s.agentWaiters, y.task ≠ id → y ∈ out.s.agentWaiters) := by
  intro out
  let X := st.s.tasks.getD k default
  let R : Task := { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1 }
  have heq := returnInput_eq st id place why carried
  rw [hkk] at heq
  obtain ⟨ow, M, hL, -, -, -⟩ := leftFrom_shape st X place
  have hout0 : out = inputTail (leftFrom st X place) id R why carried := heq
  rw [hL] at hout0
  have hgR : (grouped R && isStepPlace R R.«at») = true := by
    rw [grouped_congr (u := R) (t := { X with «at» := place }) rfl rfl, isStepPlace_congr (u := R) (t := X) rfl]
    exact hg
  obtain ⟨⟨more, hmore⟩, hw, hc, hm', ho, hf⟩ :=
    inputTail_group_keeps (leftShape st ow M) id R why carried k hkk hk hid hid hgR ha hr hm
  have hML : Mints st (leftShape st ow M) := by rw [← hL]; exact mints_leftFrom st X place
  have hgo : groupOf R = groupOf { st.s.tasks.getD k default with «at» := place } := groupOf_congr rfl rfl
  have hLe : (leftShape st ow M).effects.length = st.effects.length + M.length := by
    simp only [leftShape, List.length_append]
  have hlen : (inputTail (leftShape st ow M) id R why carried).effects.length =
      st.effects.length + M.length + more.length := by
    rw [hmore, List.length_append, hLe]
  rw [hout0]
  refine ⟨⟨M ++ more, by rw [hmore]; simp [leftShape]⟩, hw, hc, mints_trans hML hm',
    Nat.le_trans ho (Nat.le_of_eq (congrArg List.length hgo)),
    fun hfs y hy hyt => hf (fun y' hy' hyt' k' k1 k2 => ?_) y hy hyt⟩
  rw [hlen, hLe] at k2
  have hne := hfs y' hy' hyt' (M.length + k') (by omega) (by rw [hlen]; omega)
  intro he
  apply hne
  rw [he]
  show st.s.lastEffect + Int64.ofNat M.length + Int64.ofNat k' = _
  rw [Int64.ofNat_add, Int64.add_assoc]

/-- A grouped return mints ids only through `emit`: its leaving's withdrawals, then its tail's
(`inputTail_group_counts`), with `n` the members of the group it enters; one task owed and one held start more at most
for each member. -/
theorem returnInput_group_counts (st : Stepping) (id : String) (place : Int64) (why : FailedInput)
    (carried : Handoff) (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id)
    (hg : (grouped { st.s.tasks.getD k default with «at» := place } &&
      isStepPlace (st.s.tasks.getD k default) place) = true)
    (hr : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Merging) :
    let out := returnInput st id place why carried
    let n := (groupOf { st.s.tasks.getD k default with «at» := place }).length
    Grows st out ∧
      out.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length +
        n * (st.s.owed.length + st.s.agentWaiters.length + 2 * n + 3) +
        groupEntryRunCount st.s { st.s.tasks.getD k default with «at» := place } ∧
      out.s.owed.length ≤ st.s.owed.length + n ∧ out.s.agentWaiters.length ≤ st.s.agentWaiters.length + n := by
  intro out n
  let X := st.s.tasks.getD k default
  let R : Task := { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1 }
  have heq := returnInput_eq st id place why carried
  rw [hkk] at heq
  obtain ⟨ow, M, hL, -, hlenL, -⟩ := leftFrom_shape st X place
  have hout0 : out = inputTail (leftFrom st X place) id R why carried := heq
  rw [hL] at hout0
  have hgR : (grouped R && isStepPlace R R.«at») = true := by
    rw [grouped_congr (u := R) (t := { X with «at» := place }) rfl rfl, isStepPlace_congr (u := R) (t := X) rfl]
    exact hg
  have hgo : (groupOf R).length = n := by
    show (groupOf R).length = (groupOf { X with «at» := place }).length
    rw [groupOf_congr (u := R) (t := { X with «at» := place }) rfl rfl]
  have hCount : groupEntryRunCount (leftShape st ow M).s R =
      groupEntryRunCount st.s { X with «at» := place } := by
    unfold groupEntryRunCount groupEntryRun
    simp only [R, groupStart_congr (u := R) (t := { X with «at» := place }) rfl rfl,
      groupOf_congr (u := R) (t := { X with «at» := place }) rfl rfl]
  obtain ⟨g, l, o, w⟩ := inputTail_group_counts (leftShape st ow M) id R why carried k hkk hk hid hid hgR hr hm
  rw [← hout0] at g l o w
  rw [hgo] at l o w
  rw [hCount] at l
  have hLe : (leftShape st ow M).effects.length = st.effects.length + M.length := by simp [leftShape]
  have hLw : (leftShape st ow M).s.agentWaiters = st.s.agentWaiters := rfl
  have hLo : (leftShape st ow M).s.owed = ow := rfl
  rw [hLe, hLw, hLo] at l
  rw [hLw] at w
  rw [hLo] at o
  have gL : Grows st (leftShape st ow M) := grows_app rfl rfl
  have hmul : n * (ow.length + st.s.agentWaiters.length + 2 * n + 3) ≤
      n * (st.s.owed.length + st.s.agentWaiters.length + 2 * n + 3) := Nat.mul_le_mul_left _ (by omega)
  let runs := groupEntryRunCount st.s { X with «at» := place }
  change out.effects.length ≤ st.effects.length + M.length + st.s.agentWaiters.length +
      n * (ow.length + st.s.agentWaiters.length + 2 * n + 3) + runs at l
  change Grows st out ∧ out.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length +
      n * (st.s.owed.length + st.s.agentWaiters.length + 2 * n + 3) + runs ∧
    out.s.owed.length ≤ st.s.owed.length + n ∧ out.s.agentWaiters.length ≤ st.s.agentWaiters.length + n
  refine ⟨grows_trans gL g, ?_, by omega, w⟩
  generalize n * (ow.length + st.s.agentWaiters.length + 2 * n + 3) = A at l hmul
  generalize n * (st.s.owed.length + st.s.agentWaiters.length + 2 * n + 3) = B at hmul ⊢
  omega

/-- The withdrawal an entry may emit from a stepping that owes less, and is the same but for `owed` and `lastEffect`,
it may emit from the stepping before. -/
theorem mootOf_owed_sub {X Y : Stepping} {t : Task} {step : LineStep} {x : Effect} {ow : List Owed}
    {L : Core.EffectID} (hS : Y.s = { X.s with owed := ow, lastEffect := L }) (hsub : ∀ o ∈ ow, o ∈ X.s.owed)
    (h : MootOf Y t step x) : MootOf X t step x := by
  unfold MootOf at h ⊢
  rw [hS] at h
  rcases h with ⟨o, ho, h1, h2, h3, h4⟩ | h
  · exact Or.inl ⟨o, hsub o ho, h1, h2, h3, h4⟩
  · exact Or.inr h

/-- The withdrawals of the place a return leaves keep the id contract and its Int64 bound: they mint one id each and
drop as many tasks owed. -/
theorem leftFrom_ids {st : Stepping} {ow : List Owed} {M : List Effect} (hlen : ow.length + M.length ≤ st.s.owed.length)
    (hI : IdsBelow st)
    (hB : 0 ≤ st.s.lastEffect.toInt ∧
      st.s.lastEffect.toInt + st.s.owed.length + st.s.agentWaiters.length < 2 ^ 63 - 1) :
    IdsBelow (leftShape st ow M) ∧
      0 ≤ (st.s.lastEffect + Int64.ofNat M.length).toInt ∧
      (st.s.lastEffect + Int64.ofNat M.length).toInt + ow.length + st.s.agentWaiters.length < 2 ^ 63 - 1 := by
  have ht := toInt_add_ofNat st.s.lastEffect M.length hB.1 (by omega)
  refine ⟨fun w hw => ?_, by rw [ht]; omega, by rw [ht]; omega⟩
  have h1 := Int64.le_iff_toInt_le.1 (hI w hw)
  exact Int64.le_iff_toInt_le.2 (by show w.episode.toInt ≤ (st.s.lastEffect + Int64.ofNat M.length).toInt; omega)

/-! ## A return of an input, exactly -/

/-- One input's return (doc.go 589-595): the input `X` at index `k` leaves its place, and where `place` is another
place each start still owed to it at its own is mooted first, by `no_longer_wanted` (`LeftAs`, LEGION 2026-12-19
04:37:14Z); it then stands at `place`, running, its Pass raised (`R`), and that place entered moved back with no
phase-finished notice, as `enter_exact` says of `R`. No children hold
that entry, since the move names no phase it left. So the input keeps its id, line, OwnersRetro, RetroHeldTold, Needs,
PassedHead, JoinedHead, JoinedInputs, JoinAttempt, JoinBlocked, JoinUnqueued, PullState, PullHead, PullMergeForward
and AgentHeldByChildren, and only its Wait follows the cause: "agent" where its agent is busy, "" otherwise. Its one
start carries the spec of the rule and why it failed (`why`), followed by its open, and nothing follows; every other
task is unchanged, and no task but the input gains a start.

Where the agent is busy, the `await_agent` has the id after the withdrawals, and AgentWaiters holds exactly
one wait of the input: of that episode, at its place, role and claim, of `st`'s generation and time, its Start that
start's owe up to why it failed. The copy marks why on the first wait of that episode (`setAgentWaitFailure`); under
`IdsBelow st` and, beside it, the Int64 bound of the ids one return mints, the episode is no held start's in `st`, so
that wait is the input's own: its Start is that start's owe, and every wait of another task stays as it was. Without
them, a wait of another task stays, or stays with its Start marked failed by `why`. As many waits of each other task
stay. Otherwise AgentWaiters loses the input's waits and gains none. -/
theorem returnInput_exact (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id)
    (hG : grouped { st.s.tasks.getD k default with «at» := place } = false)
    (ha : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Accepting)
    (hr : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Merging) :
    let out := returnInput st id place why carried
    let X := st.s.tasks.getD k default
    let R : Task := { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1 }
    let step := (stepAt X place).1
    out.s.tasks.length = st.s.tasks.length ∧
    (∀ j, j ≠ k → out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    (∀ i, starts i out = starts i st + one id i) ∧
    ∃ M, LeftAs st X place M ∧
    (Busy st.s R →
      out.s.tasks.getD k default =
        { X with «at» := place, state := TaskRunning, wait := WaitAgent, pass := X.pass + 1 } ∧
      ∃ ms aa op, out.effects = st.effects ++ M ++ ms ++ [aa, op] ∧ (∀ x ∈ ms, MootOf st R step x) ∧
        aa.kind = EffectAwaitAgent ∧
        aa.owe = { (default : Owe) with
          claim := step.claim, role := step.role, task := id, place, phase := step.phase, movedBack := true,
          report := carried, failed := why, groupReports := st.carry } ∧
        goodStart (specOf st.s R carried "") aa = true ∧ OpenRight st.s.issue st.s.owner aa op ∧
        aa.id = st.s.lastEffect + Int64.ofNat (M.length + ms.length) + 1 ∧
        (∃ w ∈ out.s.agentWaiters, w.task = id ∧ w.episode = aa.id ∧ w.place = place ∧ w.role = step.role ∧
          w.claim = step.claim ∧ w.generation = st.s.generation ∧ w.since = st.«at» ∧ w.childrenHeld = false ∧
          w.agent = (agentOn step step.claim).planned ∧ w.claimAgent = (agentOn step step.claim).claim ∧
          { w.start with failed := why } = aa.owe ∧ (∀ x ∈ out.s.agentWaiters, x.task = id → x = w) ∧
          (IdsBelow st → 0 ≤ st.s.lastEffect.toInt ∧
              st.s.lastEffect.toInt + st.s.owed.length + st.s.agentWaiters.length < 2 ^ 63 - 1 →
            w.start = aa.owe ∧ ∀ x ∈ out.s.agentWaiters, x = w ∨ x ∈ st.s.agentWaiters ∧ x.task ≠ id)) ∧
        (∀ x ∈ st.s.agentWaiters, x.task ≠ id →
          x ∈ out.s.agentWaiters ∨ { x with start.failed := why } ∈ out.s.agentWaiters) ∧
        (IdsBelow st → 0 ≤ st.s.lastEffect.toInt ∧
            st.s.lastEffect.toInt + st.s.owed.length + st.s.agentWaiters.length < 2 ^ 63 - 1 →
          ∀ x ∈ st.s.agentWaiters, x.task ≠ id → x ∈ out.s.agentWaiters) ∧
        out.s.agentWaiters.countP (·.task == id) = 1 ∧
        (∀ T, T ≠ id → out.s.agentWaiters.countP (·.task == T) = st.s.agentWaiters.countP (·.task == T))) ∧
    (¬ Busy st.s R →
      out.s.tasks.getD k default = { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1 } ∧
      ∃ ms ot op, out.effects = st.effects ++ M ++ ms ++ [ot, op] ∧ (∀ x ∈ ms, MootOf st R step x) ∧
        ot.kind = EffectOweTask ∧
        ot.owe = { (default : Owe) with
          claim := step.claim, role := step.role, task := id, place, phase := step.phase,
          entry := nextEntry st.s step.role, movedBack := true, report := carried, failed := why,
          groupReports := st.carry } ∧
        goodStart (specOf st.s R carried "") ot = true ∧ OpenRight st.s.issue st.s.owner ot op ∧
        out.s.agentWaiters = st.s.agentWaiters.filter (·.task != id)) := by
  intro out X R step
  have heq := returnInput_eq st id place why carried
  rw [hkk] at heq
  obtain ⟨ow, M, hL, hsub, hlenL, hM⟩ := leftFrom_shape st X place
  have hout0 : out = inputTail (leftFrom st X place) id R why carried := heq
  rw [hL] at hout0
  let L : Stepping := leftShape st ow M
  have hLs : L.s = { st.s with owed := ow, lastEffect := st.s.lastEffect + Int64.ofNat M.length } := rfl
  have hs : stepAt R R.«at» = stepAt X place := rfl
  have hout : out = inputTail L id R why carried := hout0
  obtain ⟨h1, h2, h3, hB, hN⟩ := inputTail_exact L id R why carried k hkk hk hid hid
    (by rw [grouped_congr (u := R) (t := { X with «at» := place }) rfl rfl]; exact hG)
    (by rw [hs]; exact ha) (by rw [hs]; exact hr) (by rw [hs]; exact hm)
  rw [← hout] at h1 h2 h3 hB hN
  have hMk : ∀ x ∈ M, x.kind = EffectMoot := fun x hx => by
    obtain ⟨o, -, -, -, hx'⟩ := hM.2 x hx
    rw [hx']
  have hcount : ∀ i, starts i L = starts i st := fun i => by
    show (st.effects ++ M).countP (isStart i) = st.effects.countP (isStart i)
    rw [List.countP_append, (List.countP_eq_zero (l := M)).2 fun x hx => by
      rw [moot_not_start i x (hMk x hx)]; decide, Nat.add_zero]
  refine ⟨h1, h2, fun i => by rw [h3 i, hcount i], M, hM, fun hb => ?_, fun hb => ?_⟩
  · obtain ⟨hT, ms, aa, op, he, hms, hak, haw, hor, hid1, hWb, hK, hKp, hc1, hcT⟩ := hB hb
    obtain ⟨w, hw, c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, c13⟩ := hWb
    refine ⟨hT, ms, aa, op, by rw [he], fun x hx => mootOf_owed_sub hLs hsub (hms x hx),
      hak, haw, ?_, hor, ?_, ⟨w, hw, c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, fun hI hB0 => ?_⟩, hK,
      fun hI hB0 => ?_, hc1, hcT⟩
    · simp [goodStart, specOf, hak, haw, step, R, EffectAwaitAgent, EffectOweTask, EffectAwaitChildren]
      rfl
    · rw [hid1]
      show st.s.lastEffect + Int64.ofNat M.length + Int64.ofNat ms.length + 1 = _
      rw [Int64.ofNat_add, Int64.add_assoc st.s.lastEffect]
    · obtain ⟨hI', hB1, hB2⟩ := leftFrom_ids hlenL hI hB0
      exact c13 hI' ⟨hB1, hB2⟩
    · obtain ⟨hI', hB1, hB2⟩ := leftFrom_ids hlenL hI hB0
      exact hKp hI' ⟨hB1, hB2⟩
  · obtain ⟨hT, ms, ot, op, he, hms, hok, how, hor, hwf⟩ := hN hb
    refine ⟨hT, ms, ot, op, by rw [he], fun x hx => mootOf_owed_sub hLs hsub (hms x hx),
      hok, how, ?_, hor, hwf⟩
    simp [goodStart, specOf, hok, how, step, R, L, leftShape, nextEntry, EffectAwaitAgent, EffectOweTask,
      EffectAwaitChildren]
    try rfl

/-- info: 'Workflow.Rows.returnInput_exact' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInput_exact

namespace EnterExact

/-! ## `IdsBelow` is needed: a held start above LastEffect takes the input's mark

Task `a` holds a start of Episode 1 while LastEffect is 0, so `IdsBelow` fails while the Int64 bound holds. Task
`t`'s agent is busy with task `u`, so its return emits an `await_agent` of id 1; the copy marks the first wait of
episode 1, which is `a`'s, and leaves `t`'s own wait unmarked. Without `IdsBelow`, `returnInput_exact` could not say
that the input's wait carries the start's owe. -/

def idsCtlStep : LineStep :=
  { (default : LineStep) with role := "implementer", claim := "c", agent := "A", phase := Implementing }

def idsCtlTask : Task := { (default : Task) with id := "t", line := [idsCtlStep], «at» := 1, state := TaskRunning }

def idsCtlState : Stepping :=
  { s := { (default : State) with
      issue := "I", tasks := [idsCtlTask], runningAgentsKnown := true,
      runningAgents := [{ (default : AgentOccupant) with task := "u", agent := "A" }],
      agentWaiters := [{ (default : AgentWaiter) with
        task := "a", place := 1, role := "implementer", claim := "c", episode := 1 }],
      lastEffect := 0 },
    effects := [], «at» := 0 }

def idsCtlWhy : FailedInput := { (default : FailedInput) with input := "t" }

theorem idsCtl_breaks : ¬ IdsBelow idsCtlState := by
  unfold IdsBelow
  decide

theorem idsCtl_busy : agentBusy idsCtlState.s idsCtlTask idsCtlStep "c" = true := by decide

/-- info: [("a", 1, "t"), ("t", 1, "")] -/
#guard_msgs in
#eval (returnInput idsCtlState "t" 1 idsCtlWhy default).s.agentWaiters.map
  fun w => (w.task, w.episode, w.start.failed.input)

/-- One input's return mints ids only through `emit`: at most one withdrawal per task owed and per held start, its
start and its open; one task owed more at most, and one held start more at most. -/
theorem returnInput_counts (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id)
    (hG : grouped { st.s.tasks.getD k default with «at» := place } = false)
    (ha : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Accepting)
    (hr : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Merging) :
    let out := returnInput st id place why carried
    Grows st out ∧
      out.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length + 5 +
        (st.s.tasks.getD k default).line.length ∧
      out.s.owed.length ≤ st.s.owed.length + 1 ∧ out.s.agentWaiters.length ≤ st.s.agentWaiters.length + 1 := by
  intro out
  let X := st.s.tasks.getD k default
  let R : Task := { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1 }
  have heq := returnInput_eq st id place why carried
  rw [hkk] at heq
  obtain ⟨ow, M, hL, -, hlenL, -⟩ := leftFrom_shape st X place
  have hout0 : out = inputTail (leftFrom st X place) id R why carried := heq
  rw [hL] at hout0
  let L : Stepping := leftShape st ow M
  have hs : stepAt R R.«at» = stepAt X place := rfl
  have hout : out = inputTail L id R why carried := hout0
  obtain ⟨g, l, o, w⟩ := inputTail_counts L id R why carried k hkk hk hid hid
    (by rw [grouped_congr (u := R) (t := { X with «at» := place }) rfl rfl]; exact hG)
    (by rw [hs]; exact ha) (by rw [hs]; exact hr) (by rw [hs]; exact hm)
  rw [← hout] at g l o w
  have gL : Grows st L := grows_app rfl rfl
  have l' : out.effects.length ≤ st.effects.length + M.length + ow.length + st.s.agentWaiters.length + 3 := by
    simpa [L, List.length_append, Nat.add_assoc] using l
  have o' : out.s.owed.length ≤ ow.length + 1 := o
  exact ⟨grows_trans gL g, by omega, by omega, w⟩

def returnRetirable (s : State) (r : OpenRun) : Bool :=
  r.generation == s.generation && s.tasks.any fun t =>
    let p := lastImplementation t
    let U := { t with «at» := p }
    r.task == t.id && revocable t && p != 0 && grouped U && isStepPlace U p &&
      groupStart U ≤ r.place && r.place ≤ (groupOf U).getLastD p

/-- Current-generation open runs in the joined destinations of revocable inputs. The loop visits distinct
task ids and the return path adds no open-run row, so each such run can be charged only once. -/
def returnRetirableRuns (s : State) : Nat := (s.openRuns.filter (returnRetirable s)).length

private def retirementBudgetFor (s : State) (ids : List String) : Nat :=
  (s.openRuns.filter fun r => returnRetirable s r && ids.contains r.task).length

private theorem retirementBudgetFor_le (s : State) (ids : List String) :
    retirementBudgetFor s ids ≤ returnRetirableRuns s := by
  unfold retirementBudgetFor returnRetirableRuns
  simpa only [List.filter_filter, Bool.and_comm] using
    (List.length_filter_le (fun r : OpenRun => ids.contains r.task) (s.openRuns.filter (returnRetirable s)))

private theorem retirementBudgetFor_append (s : State) (ids : List String) (id : String) (h : id ∉ ids) :
    retirementBudgetFor s (ids ++ [id]) = retirementBudgetFor s ids + retirementBudgetFor s [id] := by
  unfold retirementBudgetFor
  induction s.openRuns with
  | nil => rfl
  | cons r rs ih =>
    have hc : [id].contains r.task = (r.task == id) := by
      by_cases he : r.task = id <;> simp [he]
    rw [List.filter_cons, List.filter_cons, List.filter_cons]
    simp only [List.contains_append, hc]
    by_cases he : r.task = id
    · have hn : ids.contains r.task = false := by simpa [he] using h
      simp only [hn, he, beq_self_eq_true, Bool.false_or, Bool.and_true, Bool.and_false]
      cases returnRetirable s r <;> simp_all <;> omega
    · have hn : (r.task == id) = false := by simp [he]
      simp only [hn, Bool.or_false, Bool.and_false, Bool.false_eq_true, ↓reduceIte]
      split <;> simp_all <;> omega

private theorem groupEntryRunCount_le_budget {s x : State} {t : Task}
    (hx : x.openRuns.Sublist s.openRuns) (hxgen : x.generation = s.generation)
    (ht : t ∈ s.tasks) (hr : revocable t = true) (hp : lastImplementation t ≠ 0)
    (hg : (grouped { t with «at» := lastImplementation t } &&
      isStepPlace t (lastImplementation t)) = true) :
    groupEntryRunCount x { t with «at» := lastImplementation t } ≤ retirementBudgetFor s [t.id] := by
  rw [groupEntryRunCount, hxgen]
  refine Nat.le_trans (hx.filter _).length_le ?_
  unfold retirementBudgetFor
  generalize s.openRuns = runs
  have h (r : OpenRun) : groupEntryRun s.generation { t with «at» := lastImplementation t } r = true →
      (returnRetirable s r && [t.id].contains r.task) = true := by
    intro hb
    simp only [groupEntryRun, Bool.and_eq_true, beq_iff_eq] at hb
    obtain ⟨⟨⟨hid, hgen⟩, hfirst⟩, hlast⟩ := hb
    unfold returnRetirable
    simp only [Bool.and_eq_true, beq_iff_eq, List.any_eq_true]
    refine ⟨⟨hgen, t, ht, ?_⟩, by simp [hid]⟩
    simp only [isStepPlace_congr (u := { t with «at» := lastImplementation t }) (t := t) rfl,
      Bool.and_eq_true, beq_iff_eq, bne_iff_ne]
    have hg' := (Bool.and_eq_true _ _).mp hg
    exact ⟨⟨⟨⟨⟨⟨hid, hr⟩, hp⟩, hg'.1⟩, hg'.2⟩, hfirst⟩, hlast⟩
  induction runs with
  | nil => exact Nat.le_refl _
  | cons r rs ih =>
    simp only [List.filter_cons]
    split
    · rename_i hb
      rw [if_pos (h r hb)]
      simpa only [List.length_cons] using Nat.succ_le_succ ih
    · split
      · exact Nat.le_trans ih (Nat.le_succ _)
      · exact ih

/-- The Int64 bound of the ids the returns of `n` inputs mint from `st`: LastEffect at or above 0, and room below the
largest Int64 for `n + 1` times a bound on the ids one return mints. With `S` the steps of all the lines and
`T = 1 + S`: a return mints at most `B + S * (B + 2 * S + 3)` ids, `B` the tasks owed and held starts of the stepping it
starts from, since it enters a group of at most `S` members (`returnInput_counts`, `returnInput_group_counts`,
`length_groupOf_le`); each earlier return added at most `T` of each, so `B ≤ owed + waiters + 2 * n * T`.
that is at most `(owed + waiters + 2 * n + 5 + S) * T ^ 2` (`returns_arith`). Add the old destination runs once.
The returned ids are distinct, and `returnInput` starts work by emitting effects without adding open-run rows. -/
def ReturnsBound (st : Stepping) (n : Nat) : Prop :=
  0 ≤ st.s.lastEffect.toInt ∧
    st.s.lastEffect.toInt + (((n + 1) * (st.s.owed.length + st.s.agentWaiters.length + 2 * n + 5 +
      (st.s.tasks.map (·.line.length)).sum) * (1 + (st.s.tasks.map (·.line.length)).sum) ^ 2 +
      returnRetirableRuns st.s : Nat) : Int) <
      2 ^ 63 - 1

/-- The arithmetic of `ReturnsBound`, with `T = 1 + S` and `K = A + 2 * I + 5 + S`, for a return after `D < I`
earlier ones: an ungrouped return's ids, at most `A + 2 * D * T + 5 + S`, and a grouped return's, at most
`B + S * (B + 2 * S + 3)` with `B = A + 2 * D * T`, are each at most `K * T * T`. -/
theorem returns_arith (A I D S : Nat) (hD : D < I) :
    A + 2 * (D * (1 + S)) + 5 + S ≤ (A + 2 * I + 5 + S) * ((1 + S) * (1 + S)) ∧
    A + 2 * (D * (1 + S)) + S * (A + 2 * (D * (1 + S)) + 2 * S + 3) ≤
      (A + 2 * I + 5 + S) * ((1 + S) * (1 + S)) := by
  have hT : 0 < 1 + S := by omega
  have e1 : (A + 2 * I + 5 + S) * (1 + S) = A * (1 + S) + 2 * (I * (1 + S)) + 5 * (1 + S) + S * (1 + S) := by
    rw [Nat.add_mul, Nat.add_mul, Nat.add_mul, Nat.mul_assoc]
  have hA : A ≤ A * (1 + S) := Nat.le_mul_of_pos_right A hT
  have hI : D * (1 + S) ≤ I * (1 + S) := Nat.mul_le_mul_right (1 + S) (Nat.le_of_lt hD)
  have hS : S ≤ S * (1 + S) := Nat.le_mul_of_pos_right S hT
  have h1 : A + 2 * (D * (1 + S)) + 2 * S + 3 ≤ (A + 2 * I + 5 + S) * (1 + S) := by omega
  have h1' : A + 2 * (D * (1 + S)) + 5 + S ≤ (A + 2 * I + 5 + S) * (1 + S) := by omega
  have h2 : S * (A + 2 * (D * (1 + S)) + 2 * S + 3) ≤ S * ((A + 2 * I + 5 + S) * (1 + S)) :=
    Nat.mul_le_mul_left S h1
  have h4 : (A + 2 * I + 5 + S) * ((1 + S) * (1 + S)) =
      (A + 2 * I + 5 + S) * (1 + S) + S * ((A + 2 * I + 5 + S) * (1 + S)) := by
    rw [← Nat.mul_assoc, Nat.mul_add, Nat.mul_one, Nat.mul_comm _ S]
  constructor <;> omega

/-- The ids one grouped return mints, at most `K` when its counts and `returns_arith` say so. -/
theorem mint_le_group {g x o w p A D P2 K : Nat} (hl : g ≤ x + o + w + p) (hxb : o + w ≤ A + 2 * D)
    (hp : p ≤ P2) (har : A + 2 * D + P2 ≤ K) : g - x ≤ K := by
  omega

/-- The ids one ungrouped return mints, at most `K` when its counts and `returns_arith` say so. -/
theorem mint_le_one {g x o w L A D S K : Nat} (hl : g ≤ x + o + w + 5 + L) (hxb : o + w ≤ A + 2 * D)
    (hL : L ≤ S) (har : A + 2 * D + 5 + S ≤ K) : g - x ≤ K := by
  omega

/-- The room below the largest Int64 for a stepping's tasks owed and held starts, from the room for `K`. -/
theorem room_le_one {L : Int} {o w A D S K : Nat} (hr : L + (K : Int) < 2 ^ 63 - 1) (hxb : o + w ≤ A + 2 * D)
    (har : A + 2 * D + 5 + S ≤ K) : L + (o : Int) + (w : Int) < 2 ^ 63 - 1 := by
  omega

theorem le_sum_map {α : Type} (f : α → Nat) : ∀ {l : List α} {x : α}, x ∈ l → f x ≤ (l.map f).sum
  | a :: l, x, h => by
    rcases List.mem_cons.1 h with rfl | h
    · simp
    · have := le_sum_map f h
      simp only [List.map_cons, List.sum_cons]
      omega

theorem toInt_next (L : Int64) (n : Nat) (h0 : 0 ≤ L.toInt) (h1 : L.toInt + n < 2 ^ 63 - 1) :
    (L + Int64.ofNat n + 1).toInt = L.toInt + n + 1 := by
  rw [Int64.toInt_add, Int64.toInt_add, Int64.toInt_ofNat_of_lt (by omega)]
  simp
  unfold Int.bmod
  dsimp only
  split <;> omega

/-- `returnInputs`' loop, one input at a time. -/
def returnStep (base : FailedInput) (carried : Handoff) (b : Stepping) (id : String) : Stepping :=
  if ((!revocable (b.s.tasks.getD (taskIndex b.s.tasks id).1 default)) ||
      lastImplementation (b.s.tasks.getD (taskIndex b.s.tasks id).1 default) == 0) = true then b
  else returnInput b id (lastImplementation (b.s.tasks.getD (taskIndex b.s.tasks id).1 default))
    { base with input := id, head := (b.s.tasks.getD (taskIndex b.s.tasks id).1 default).passedHead } carried

theorem returnInputs_foldl (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff) :
    returnInputs st ids base carried = ids.foldl (returnStep base carried) st := by
  unfold returnInputs
  simp only [Id.run_bind]
  rw [forIn_congr _ _ (g := fun id b => pure (ForInStep.yield (returnStep base carried b id))) ?_,
    forIn_yield_foldl]
  · rfl
  · intro id b
    unfold returnStep
    split <;> rfl

theorem takeWhile_stop {p : String → Bool} : ∀ {l : List String} (r : List String), (∃ y ∈ l, p y = false) →
    (l ++ r).takeWhile p = l.takeWhile p
  | [], _, ⟨_, hy, _⟩ => absurd hy List.not_mem_nil
  | x :: l, r, ⟨y, hy, hpy⟩ => by
    simp only [List.cons_append, List.takeWhile_cons]
    by_cases hx : p x = true
    · simp only [hx, ↓reduceIte]
      rw [takeWhile_stop r ⟨y, ?_, hpy⟩]
      rcases List.mem_cons.1 hy with rfl | hy
      · rw [hx] at hpy
        cases hpy
      · exact hy
    · simp only [hx, Bool.false_eq_true, ↓reduceIte]

theorem takeWhile_all {p : String → Bool} : ∀ {l : List String} (r : List String), (∀ y ∈ l, p y = true) →
    (l ++ r).takeWhile p = l ++ r.takeWhile p
  | [], _, _ => rfl
  | x :: l, r, h => by
    simp only [List.cons_append, List.takeWhile_cons, h x List.mem_cons_self, ↓reduceIte]
    rw [takeWhile_all r (fun y hy => h y (List.mem_cons_of_mem _ hy))]

/-- The input `X` a return sends back from its place: `R` of `returnInput_exact`. -/
def liftR (X : Task) : Task :=
  { X with «at» := lastImplementation X, state := TaskRunning, wait := "", pass := X.pass + 1 }

/-- The returned input `X`, waiting for `w`. -/
def liftTask (X : Task) (w : String) : Task :=
  { X with «at» := lastImplementation X, state := TaskRunning, wait := w, pass := X.pass + 1 }

/-- The input `X` returns into a group of joined steps: its last implementation stands in one at a step place, the
condition `enter` takes for `enterGroup`. -/
def GroupedReturn (X : Task) : Prop :=
  (grouped { X with «at» := lastImplementation X } && isStepPlace X (lastImplementation X)) = true

instance (X : Task) : Decidable (GroupedReturn X) := by unfold GroupedReturn; infer_instance

theorem isStepPlace_of {t : Task} {p : Int64} (h1 : (stepAt t p).2 = true) (h2 : (stepAt t p).1.phase ≠ Retro)
    (h3 : (stepAt t p).1.phase ≠ Merging) : isStepPlace t p = true := by
  unfold isStepPlace
  revert h1 h2 h3
  generalize stepAt t p = q
  obtain ⟨s', ok⟩ := q
  intro h1 h2 h3
  simp only at h1 h2 h3 ⊢
  simp [h1, h2, h3]

/-- What the returns of the inputs `done` leave of the task at index `j` of `st`: an input that returned into no group
of joined steps as `returnInput_exact` says, one that returned into a group as `returnInput_group` says. -/
def Lifted (st : Stepping) (base : FailedInput) (carried : Handoff) (done : List String) (x : Stepping) (j : Nat) :
    Prop :=
  (¬ Goes done (st.s.tasks.getD j default) → x.s.tasks.getD j default = st.s.tasks.getD j default ∧
    starts (st.s.tasks.getD j default).id x = starts (st.s.tasks.getD j default).id st) ∧
  (Goes done (st.s.tasks.getD j default) → ¬ GroupedReturn (st.s.tasks.getD j default) →
    starts (st.s.tasks.getD j default).id x = starts (st.s.tasks.getD j default).id st + 1 ∧
    (Busy ((done.takeWhile (· != (st.s.tasks.getD j default).id)).foldl (returnStep base carried) st).s
        (liftR (st.s.tasks.getD j default)) →
      x.s.tasks.getD j default = liftTask (st.s.tasks.getD j default) WaitAgent) ∧
    (¬ Busy ((done.takeWhile (· != (st.s.tasks.getD j default).id)).foldl (returnStep base carried) st).s
        (liftR (st.s.tasks.getD j default)) →
      x.s.tasks.getD j default = liftTask (st.s.tasks.getD j default) "") ∧
    ∃ e ∈ x.effects, (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧
      e.owe.task = (st.s.tasks.getD j default).id ∧
      goodStart (specOf ((done.takeWhile (· != (st.s.tasks.getD j default).id)).foldl
        (returnStep base carried) st).s (liftR (st.s.tasks.getD j default)) carried "") e = true ∧
      e.owe.failed = { base with input := (st.s.tasks.getD j default).id,
                                 head := (st.s.tasks.getD j default).passedHead }) ∧
  (Goes done (st.s.tasks.getD j default) → GroupedReturn (st.s.tasks.getD j default) →
    starts (st.s.tasks.getD j default).id x = starts (st.s.tasks.getD j default).id st +
      activeMembers (liftR (st.s.tasks.getD j default)) (groupOf (liftR (st.s.tasks.getD j default))) ∧
    x.s.tasks.getD j default = { liftR (st.s.tasks.getD j default) with groupTaken := [], groupReturnTo := 0 } ∧
    ∃ e ∈ x.effects, (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧
      e.owe.task = (st.s.tasks.getD j default).id ∧ e.owe.place = lastImplementation (st.s.tasks.getD j default) ∧
      e.owe.failed = { base with input := (st.s.tasks.getD j default).id,
                                 head := (st.s.tasks.getD j default).passedHead })

theorem liftTask_id (X : Task) (w : String) : (liftTask X w).id = X.id := rfl

/-- What the returns of the inputs `done` leave of the start and wait of the input at index `j` of `st`: for an input
that returned into no group, by the cause its own return found, and where `H` holds, the wait's Start is exactly that
start's owe; for an input that returned into a group, at most one held start for each member. -/
def LiftedWait (H : Prop) (st : Stepping) (base : FailedInput) (carried : Handoff) (done : List String)
    (x : Stepping) (j : Nat) : Prop :=
  Goes done (st.s.tasks.getD j default) →
    let X := st.s.tasks.getD j default
    let b := (done.takeWhile (· != X.id)).foldl (returnStep base carried) st
    let stp := (stepAt X (lastImplementation X)).1
    (¬ GroupedReturn X → Busy b.s (liftR X) → ∃ e o pre post, x.effects = pre ++ [e, o] ++ post ∧
        e.kind = EffectAwaitAgent ∧ e.owe.task = X.id ∧ OpenRight b.s.issue b.s.owner e o ∧
        (∃ w ∈ x.s.agentWaiters, w.task = X.id ∧ w.episode = e.id ∧ w.place = lastImplementation X ∧
          w.role = stp.role ∧ w.claim = stp.claim ∧ w.generation = b.s.generation ∧ w.since = b.«at» ∧
          w.childrenHeld = false ∧ w.agent = (agentOn stp stp.claim).planned ∧
          w.claimAgent = (agentOn stp stp.claim).claim ∧ { w.start with failed := e.owe.failed } = e.owe ∧
          (H → w.start = e.owe)) ∧
        x.s.agentWaiters.countP (·.task == X.id) = 1) ∧
    (¬ GroupedReturn X → ¬ Busy b.s (liftR X) → ∃ e o pre post, x.effects = pre ++ [e, o] ++ post ∧
        e.kind = EffectOweTask ∧ e.owe.task = X.id ∧ OpenRight b.s.issue b.s.owner e o ∧
        x.s.agentWaiters.countP (·.task == X.id) = 0) ∧
    (GroupedReturn X → x.s.agentWaiters.countP (·.task == X.id) ≤ (groupOf (liftR X)).length)

theorem countP_filter_ne (l : List AgentWaiter) (a T : String) (h : T ≠ a) :
    (l.filter (·.task != a)).countP (·.task == T) = l.countP (·.task == T) := by
  rw [List.countP_filter]
  congr 1
  funext y
  by_cases hy : y.task = T
  · simp [hy, h]
  · simp [hy]

theorem countP_filter_self (l : List AgentWaiter) (a : String) :
    (l.filter (·.task != a)).countP (·.task == a) = 0 :=
  List.countP_eq_zero.2 (fun y hy => by simpa using (List.mem_filter.1 hy).2)

/-- A later return of another input keeps what `LiftedWait` says of an input already returned. -/
theorem liftedWait_keep {H : Prop} {st : Stepping} {base : FailedInput} {carried : Handoff}
    {done : List String} {a : String} {x x' : Stepping} {j : Nat}
    (h : LiftedWait H st base carried done x j)
    (hga : Goes (done ++ [a]) (st.s.tasks.getD j default) → Goes done (st.s.tasks.getD j default))
    (htw : Goes done (st.s.tasks.getD j default) →
      (done ++ [a]).takeWhile (· != (st.s.tasks.getD j default).id) =
        done.takeWhile (· != (st.s.tasks.getD j default).id))
    (hja : (st.s.tasks.getD j default).id ≠ a)
    (hE : ∃ more, x'.effects = x.effects ++ more)
    (hW : ∀ y ∈ x.s.agentWaiters, y.task ≠ a →
      y ∈ x'.s.agentWaiters ∨ ∃ F, { y with start.failed := F } ∈ x'.s.agentWaiters)
    (hWH : H → ∀ y ∈ x.s.agentWaiters, y.task ≠ a → y ∈ x'.s.agentWaiters)
    (hC : ∀ T, T ≠ a → x'.s.agentWaiters.countP (·.task == T) = x.s.agentWaiters.countP (·.task == T)) :
    LiftedWait H st base carried (done ++ [a]) x' j := by
  intro hg
  have hg' := hga hg
  have hb := htw hg'
  obtain ⟨more, hmore⟩ := hE
  obtain ⟨hB, hN, hGc⟩ := h hg'
  dsimp only at hB hN hGc ⊢
  rw [hb]
  refine ⟨fun hng hbz => ?_, fun hng hbz => ?_, fun hgr => by rw [hC _ hja]; exact hGc hgr⟩
  · obtain ⟨e, o, pre, post, he, hk, ht, hor, ⟨w, hw, w1, w2, w3, w4, w5, w6, w7, w8, w9, w10, w11, w12⟩, hc⟩ :=
      hB hng hbz
    refine ⟨e, o, pre, post ++ more, by rw [hmore, he]; simp, hk, ht, hor, ?_, by rw [hC _ hja]; exact hc⟩
    have hwa : w.task ≠ a := by rw [w1]; exact hja
    by_cases hk' : w ∈ x'.s.agentWaiters
    · exact ⟨w, hk', w1, w2, w3, w4, w5, w6, w7, w8, w9, w10, w11, w12⟩
    · rcases hW w hw hwa with h' | ⟨F, h'⟩
      · exact absurd h' hk'
      · exact ⟨_, h', w1, w2, w3, w4, w5, w6, w7, w8, w9, w10, w11,
          fun hH => absurd (hWH hH w hw hwa) hk'⟩
  · obtain ⟨e, o, pre, post, he, hk, ht, hor, hc⟩ := hN hng hbz
    exact ⟨e, o, pre, post ++ more, by rw [hmore, he]; simp, hk, ht, hor, by rw [hC _ hja]; exact hc⟩

private def runLedger (st : Stepping) : Int64 × List OpenRun := (st.s.generation, st.s.openRuns)

private theorem emit_runLedger (st : Stepping) (e : Effect) : runLedger (emit st e).2 = runLedger st := rfl

private theorem owe_runLedger (st : Stepping) (k : EffectKind) (o : Owe) :
    runLedger (owe st k o) = runLedger st := rfl

private theorem mootAgentTask_runLedger (st : Stepping) (id : String) (by_ : Core.Withdrawal) :
    runLedger (mootAgentTask st id by_) = runLedger st := by
  rw [mootAgentTask_spec]
  rfl

private theorem mootAgentMember_runLedger (st : Stepping) (id : String) (p : Int64) (by_ : Core.Withdrawal) :
    runLedger (mootAgentMember st id p by_) = runLedger st := by
  rw [mootAgentMember_spec]
  rfl

private theorem mootOwed_runLedger (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    runLedger (mootOwed st m by_) = runLedger st := by
  obtain ⟨_, _, _, h, _⟩ := mootOwed_eq st m by_
  rw [h]
  rfl

private theorem forget_runLedger (st : Stepping) (task : String) :
    runLedger (forgetRunningAgent st task) = runLedger st := by
  obtain ⟨_, h, _, _⟩ := forget_eq st task
  rw [h]
  rfl

private theorem remember_runLedger (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    runLedger (rememberRunningAgent st t step claim) = runLedger st := by
  obtain ⟨_, h⟩ := remember_eq st t step claim
  rw [h]
  rfl

private theorem tellEnded_runLedger (st : Stepping) (n : Notice) :
    runLedger (tellEnded st n) = runLedger st := by
  unfold tellEnded
  split <;> rfl

private theorem waitAgent_runLedger (st : Stepping) (t : Task) (step : LineStep) (ow : Owe) (since : Core.Time) :
    runLedger (waitAgent st t step ow since) = runLedger st := by
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, emit, mootAgentTask_spec]
  rfl

private theorem waitMember_runLedger (st : Stepping) (t : Task) (p : Int64) (step : LineStep)
    (ow : Owe) (since : Core.Time) : runLedger (waitMember st t p step ow since) = runLedger st := by
  unfold waitMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, emit, mootAgentMember_spec]
  rfl

private theorem rowsIf_runLedger (st : Stepping) (t : Task) (step : LineStep) :
    runLedger (rowsIf st t step) = runLedger st := by
  obtain ⟨_, h⟩ := rowsIf_eq st t step
  rw [h]
  rfl

private theorem readyTail_runLedger (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    runLedger (readyTail st t step claim mb c reason n) = runLedger st := by
  unfold readyTail
  dsimp only
  rw [tellEnded_runLedger, remember_runLedger, owe_runLedger]
  split <;> rfl

private theorem enterReady_runLedger (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (n : Notice) (hm : step.phase ≠ Merging) :
    runLedger (enterReady st t step claim mb c reason n false default) = runLedger st := by
  rw [enterReady_eq _ _ _ _ _ _ _ _ hm, readyTail_runLedger, mootOwed_runLedger, rowsIf_runLedger]
  split
  · exact mootAgentMember_runLedger _ _ _ _
  · exact mootAgentTask_runLedger _ _ _

private theorem busyBlock_runLedger (st : Stepping) (t : Task) (step : LineStep) (c : Handoff)
    (reason : String) (n : Notice) : runLedger (busyBlock st t step c reason n) = runLedger st := by
  unfold busyBlock
  dsimp only
  rw [tellEnded_runLedger, waitAgent_runLedger, mootOwed_runLedger, rowsIf_runLedger]

private theorem enterMember_runLedger (st : Stepping) (t : Task) (p : Int64) (mb : Bool)
    (c : Handoff) (reason : String) (n : Notice) (hm : (stepAt t p).1.phase ≠ Merging) :
    runLedger (enterMember st t p mb c reason n false default) = runLedger st := by
  rw [enterMember_cases]
  split
  · rw [if_neg (by simp), emit_runLedger, tellEnded_runLedger, clearSignOff_s]
    change runLedger (acceptingPrefix st t p) = runLedger st
    simp only [acceptingPrefix, mootOwed_runLedger, mootAgentMember_runLedger]
  · split
    · unfold memberBusyBlock
      dsimp only
      rw [tellEnded_runLedger, waitMember_runLedger, mootOwed_runLedger]
      obtain ⟨_, hr⟩ := rowsIf_eq st (memberView t p) (stepAt t p).1
      rw [hr]
      rfl
    · exact enterReady_runLedger _ _ _ _ _ _ _ _ hm

private theorem enterMembers_runLedger (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (n : Notice), (∀ p ∈ ps, (stepAt t p).1.phase ≠ Merging) →
      runLedger (enterMembers st t mb c reason ps n) = runLedger st
  | [], _, _, _ => rfl
  | p :: ps, st, n, hm => (enterMembers_runLedger t mb c reason ps _ _
      (fun q hq => hm q (List.mem_cons_of_mem _ hq))).trans
      (enterMember_runLedger st t p mb c reason n (hm p List.mem_cons_self))

private theorem endUnnamedGroupRun_runLedger (named : Nat) (st : Stepping) (r : OpenRun) :
    runLedger (endUnnamedGroupRun named st r) = runLedger st := by
  unfold endUnnamedGroupRun
  split
  · rfl
  · unfold endRunStopped
    dsimp only
    split
    · exact mootOwed_runLedger _ _ _
    · rfl

private theorem endGroupEntryRuns_runLedger (st : Stepping) (t : Task) (last : Int64) :
    runLedger (endGroupEntryRuns st t last) =
      (st.s.generation, st.s.openRuns.filter (fun r => !(r.task == t.id && r.generation == st.s.generation &&
        groupStart t ≤ r.place && r.place ≤ last))) := by
  have walk : ∀ (rs : List OpenRun) (x : Stepping),
      runLedger (rs.foldl (endUnnamedGroupRun st.effects.length) x) = runLedger x := by
    intro rs
    induction rs with
    | nil => exact fun _ => rfl
    | cons r rs ih =>
      intro x
      exact (ih _).trans (endUnnamedGroupRun_runLedger _ _ _)
  let rs := st.s.openRuns.filter (fun r =>
    r.task == t.id && r.generation == st.s.generation && groupStart t ≤ r.place && r.place ≤ last)
  have hgen : (rs.foldl (endUnnamedGroupRun st.effects.length) st).s.generation = st.s.generation :=
    congrArg Prod.fst (walk rs st)
  exact Prod.ext hgen rfl

private theorem enterGroup_runLedger (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (n : Notice) (hs : isStepPlace t t.«at» = true) :
    runLedger (enterGroup st t mb c reason n) =
      (st.s.generation, st.s.openRuns.filter (fun r => !groupEntryRun st.s.generation t r)) := by
  unfold enterGroup
  dsimp only
  have hm p (hp : p ∈ groupOf t) :
      (stepAt { t with groupTaken := [], groupReturnTo := 0 } p).1.phase ≠ Merging :=
    (isStepPlace_eq_true (mem_groupOf_isStepPlace hs hp)).2.2
  rw [enterMembers_runLedger _ _ _ _ _ _ _ hm, mootAgentTask_runLedger]
  exact endGroupEntryRuns_runLedger _ _ _

private theorem enter_runLedger (st : Stepping) (t : Task) (k : Nat) (c : Handoff)
    (hidx : (taskIndex st.s.tasks t.id).1 = k) (hget : st.s.tasks.getD k default = t)
    (hk : k < st.s.tasks.length) (hs : isStepPlace t t.«at» = true)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    let x := enter st t true c "" default
    x.s.generation = st.s.generation ∧ x.s.openRuns.Sublist st.s.openRuns := by
  let q := forgetRunningAgent st t.id
  have hforget : runLedger q = runLedger st := forget_runLedger st t.id
  have hchildren : childrenHold (forgetRunningAgent st t.id) t (default : Notice).phase = false := by
    rw [childrenHold_forget]
    cases h : childrenHold st t (default : Notice).phase
    · rfl
    · exact absurd ((childrenHold_iff st t _ (by omega)).2 h) (not_childrenHold_default st.s t)
  have frame (x : Stepping) (he : runLedger x = runLedger st) :
      x.s.generation = st.s.generation ∧ x.s.openRuns.Sublist st.s.openRuns :=
    ⟨congrArg Prod.fst he, by
      rw [show x.s.openRuns = st.s.openRuns from congrArg Prod.snd he]
      exact List.Sublist.refl _⟩
  dsimp only
  cases hg : grouped t
  · rw [enter_cases st t c "" default k hidx hget hg ha hr hm]
    simp only [hchildren, Bool.false_eq_true, ↓reduceIte]
    split
    · exact frame _ ((busyBlock_runLedger q t _ c "" default).trans hforget)
    · exact frame _ ((enterReady_runLedger q t _ _ true c "" default hm).trans hforget)
  · rw [enter_group_eq st t c "" default k hidx hget (by simp [hg, hs]) hr hm hchildren, clearSignOff_of_ne _ t ha]
    have he := enterGroup_runLedger q t true c "" default hs
    refine ⟨(congrArg Prod.fst he).trans (congrArg Prod.fst hforget), ?_⟩
    change (enterGroup q t true c "" default).s.openRuns.Sublist st.s.openRuns
    rw [show (enterGroup q t true c "" default).s.openRuns = _ from congrArg Prod.snd he,
      show q.s.openRuns = st.s.openRuns from congrArg Prod.snd hforget]
    exact List.filter_sublist

private theorem returnInput_runLedger (st : Stepping) (id : String) (p : Int64) (why : FailedInput)
    (c : Handoff) (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id)
    (hs : isStepPlace (st.s.tasks.getD k default) p = true)
    (ha : (stepAt (st.s.tasks.getD k default) p).1.phase ≠ Accepting)
    (hr : (stepAt (st.s.tasks.getD k default) p).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD k default) p).1.phase ≠ Merging) :
    let out := returnInput st id p why c
    out.s.generation = st.s.generation ∧ out.s.openRuns.Sublist st.s.openRuns := by
  let t := st.s.tasks.getD k default
  let R : Task := { t with «at» := p, state := TaskRunning, wait := "", pass := t.pass + 1 }
  obtain ⟨ow, ms, hL, -, -, -⟩ := leftFrom_shape st t p
  rw [returnInput_eq]
  dsimp only
  rw [hkk]
  change (inputTail (leftFrom st t p) id R why c).s.generation = st.s.generation ∧ _
  rw [hL]
  let B : Stepping := { leftShape st ow ms with s.tasks := putTask st.s.tasks k R }
  have hi : B.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put (k := k) (u := R) rfl
  have hidx : (taskIndex B.s.tasks R.id).1 = k := by
    rw [show R.id = id from hid, taskIndex_of_ids _ hi, hkk]
  have hget : B.s.tasks.getD k default = R := putTask_getD_same hk
  have hkB : k < B.s.tasks.length := by
    change k < (putTask st.s.tasks k R).length
    simpa only [putTask, List.length_set] using hk
  have hBR := enter_runLedger B R k c hidx hget hkB
    (by rw [isStepPlace_congr (u := R) (t := t) rfl]; exact hs) ha hr hm
  unfold inputTail
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  rw [show (taskIndex (leftShape st ow ms).s.tasks id).1 = k from hkk]
  refine forIn_inv _ _ _ (fun x : Stepping => x.s.generation = st.s.generation ∧ x.s.openRuns.Sublist st.s.openRuns)
    hBR ?_
  intro e x hx
  split
  · split
    · rcases setAgentWaitFailure_cases x e.id why with ⟨_, h⟩ | ⟨_, _, _, h⟩
      · rw [h]; exact hx
      · rw [h]; exact hx
    · exact hx
  · exact hx

theorem returnInputs_lifted (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff)
    (hc : Contract st.s) (hids : ids.Nodup) (hin : ∀ id ∈ ids, id ∈ st.s.tasks.map (·.id)) :
    let out := ids.foldl (returnStep base carried) st
    out.s.tasks.length = st.s.tasks.length ∧ (∀ j < st.s.tasks.length, Lifted st base carried ids out j) ∧
      (∀ i, i ∉ st.s.tasks.map (·.id) → starts i out = starts i st) ∧
      (∀ j < st.s.tasks.length,
        LiftedWait (IdsBelow st ∧ ReturnsBound st ids.length) st base carried ids out j) := by
  intro out
  obtain ⟨hnd, hsteps, hN⟩ := hc
  let G := returnStep base carried
  let H := IdsBelow st ∧ ReturnsBound st ids.length
  let S : Nat := (st.s.tasks.map (·.line.length)).sum
  let T : Nat := 1 + S
  let K : Nat := st.s.owed.length + st.s.agentWaiters.length + 2 * ids.length + 5 + S
  let K' : Nat := K * (T * T)
  let P : List String → Stepping → Prop := fun done x =>
    x = done.foldl G st ∧ x.s.tasks.length = st.s.tasks.length ∧
    (∀ j < st.s.tasks.length, (x.s.tasks.getD j default).id = (st.s.tasks.getD j default).id) ∧
    (∀ j < st.s.tasks.length, Lifted st base carried done x j) ∧
    (∀ i, i ∉ st.s.tasks.map (·.id) → starts i x = starts i st) ∧
    (∀ j < st.s.tasks.length, LiftedWait H st base carried done x j) ∧
    (x.s.generation = st.s.generation ∧ x.s.openRuns.Sublist st.s.openRuns) ∧
    (H → IdsBelow x ∧ (∃ E : Nat, x.s.lastEffect.toInt = st.s.lastEffect.toInt + E ∧
      E ≤ done.length * K' + retirementBudgetFor st.s done) ∧
      x.s.owed.length ≤ st.s.owed.length + done.length * T ∧
      x.s.agentWaiters.length ≤ st.s.agentWaiters.length + done.length * T)
  -- the bound `ReturnsBound` gives, as a product of `K'`
  have hHB : H → 0 ≤ st.s.lastEffect.toInt ∧
      st.s.lastEffect.toInt + (((ids.length + 1) * K' + returnRetirableRuns st.s : Nat) : Int) < 2 ^ 63 - 1 := by
    intro hH
    obtain ⟨hB0, hB1⟩ := hH.2
    refine ⟨hB0, ?_⟩
    have e : (ids.length + 1) * K' = (ids.length + 1) * (st.s.owed.length + st.s.agentWaiters.length +
        2 * ids.length + 5 + (st.s.tasks.map (·.line.length)).sum) *
        (1 + (st.s.tasks.map (·.line.length)).sum) ^ 2 := by
      show (ids.length + 1) * (K * (T * T)) = _
      rw [Nat.pow_two, ← Nat.mul_assoc]
      try rfl
    rw [e]
    exact hB1
  have h0 : P [] st :=
    ⟨rfl, rfl, fun _ _ => rfl, fun j _ => ⟨fun _ => ⟨rfl, rfl⟩, fun h => absurd h.1 (by simp),
      fun h => absurd h.1 (by simp)⟩, fun _ _ => rfl,
      fun _ _ h => absurd h.1 (by simp), ⟨rfl, List.Sublist.refl _⟩,
      fun hH => ⟨hH.1, ⟨0, by simp, Nat.zero_le _⟩, by simp, by simp⟩⟩
  have hfin : P ids (forIn (m := Id) ids st fun a b => pure (ForInStep.yield (G b a))) := by
    refine forIn_prefix ids st _ P h0 ?_
    intro done a rest x hl hx
    refine ⟨G x a, rfl, ?_⟩
    obtain ⟨hxf, hxlen, hxid, hxj, hxi, hxw, hxR, hxc⟩ := hx
    have hdm : done.length + 1 ≤ ids.length := by rw [hl]; simp
    have hnot : a ∉ done := by
      rw [hl] at hids
      exact fun hm => (List.nodup_append.mp hids).2.2 a hm a List.mem_cons_self rfl
    have hain : a ∈ st.s.tasks.map (·.id) := hin a (by rw [hl]; simp)
    obtain ⟨hj0, hX0⟩ := taskIndex_mem hain
    obtain ⟨j0, hj0eq⟩ : ∃ j0, (taskIndex st.s.tasks a).1 = j0 := ⟨_, rfl⟩
    rw [hj0eq] at hj0 hX0
    obtain ⟨X0, hX0eq⟩ : ∃ X0, st.s.tasks.getD j0 default = X0 := ⟨_, rfl⟩
    rw [hX0eq] at hX0
    have hfold : (done ++ [a]).foldl G st = G x a := by rw [List.foldl_append, ← hxf]; rfl
    have hids_x : x.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_of_getD hxlen (fun j hj => hxid j (by omega))
    have hidx : (taskIndex x.s.tasks a).1 = j0 := by rw [taskIndex_of_ids a hids_x, hj0eq]
    have hnotdone : ¬ Goes done X0 := fun h => hnot (hX0 ▸ h.1)
    have hxX0 : x.s.tasks.getD j0 default = X0 := by
      rw [((hxj j0 hj0).1 (by rw [hX0eq]; exact hnotdone)).1, hX0eq]
    have hxs0 : starts a x = starts a st := by
      have := ((hxj j0 hj0).1 (by rw [hX0eq]; exact hnotdone)).2
      rwa [hX0eq, hX0] at this
    have hidxu : ∀ j < st.s.tasks.length, (st.s.tasks.getD j default).id = a → j = j0 := fun j hj he => by
      have := taskIndex_nodup hnd hj
      rw [he, hj0eq] at this
      exact this.symm
    have hgoes : ∀ j < st.s.tasks.length, j ≠ j0 →
        (Goes (done ++ [a]) (st.s.tasks.getD j default) ↔ Goes done (st.s.tasks.getD j default)) := by
      intro j hj hne
      unfold Goes
      constructor
      · rintro ⟨hm, h2, h3⟩
        rcases List.mem_append.mp hm with hm | hm
        · exact ⟨hm, h2, h3⟩
        · exact absurd (hidxu j hj (List.mem_singleton.mp hm)) hne
      · rintro ⟨hm, h2, h3⟩
        exact ⟨List.mem_append_left _ hm, h2, h3⟩
    have htw : ∀ j < st.s.tasks.length, Goes done (st.s.tasks.getD j default) →
        (done ++ [a]).takeWhile (· != (st.s.tasks.getD j default).id) =
          done.takeWhile (· != (st.s.tasks.getD j default).id) :=
      fun j _ hg => takeWhile_stop _ ⟨_, hg.1, by simp⟩
    have htw0 : (done ++ [a]).takeWhile (· != a) = done := by
      rw [takeWhile_all _ (fun y hy => by
        have : y ≠ a := fun h => hnot (h ▸ hy)
        simpa using this)]
      simp
    have hG : G x a = if ((!revocable X0) || lastImplementation X0 == 0) = true then x
        else returnInput x a (lastImplementation X0) { base with input := a, head := X0.passedHead } carried := by
      show returnStep base carried x a = _
      unfold returnStep
      rw [hidx, hxX0]
    have hother : ∀ (x' : Stepping), x' = G x a →
        (∀ j, j ≠ j0 → x'.s.tasks.getD j default = x.s.tasks.getD j default) →
        (∀ i, i ≠ a → starts i x' = starts i x) → (∀ e ∈ x.effects, e ∈ x'.effects) →
        ∀ j < st.s.tasks.length, j ≠ j0 → Lifted st base carried (done ++ [a]) x' j := by
      intro x' _ hot hsi hef j hj hne
      obtain ⟨l1, l2, l3⟩ := hxj j hj
      have hja : (st.s.tasks.getD j default).id ≠ a := fun h => hne (hidxu j hj h)
      refine ⟨fun hg => ?_, fun hg hng => ?_, fun hg hgr => ?_⟩
      · obtain ⟨h1, h2⟩ := l1 (fun h => hg ((hgoes j hj hne).2 h))
        exact ⟨(hot j hne).trans h1, (hsi _ hja).trans h2⟩
      · have hg' := (hgoes j hj hne).1 hg
        rw [htw j hj hg']
        obtain ⟨m1, m2, m3, e, he, m4⟩ := l2 hg' hng
        exact ⟨(hsi _ hja).trans m1, fun h => (hot j hne).trans (m2 h), fun h => (hot j hne).trans (m3 h), e,
          hef e he, m4⟩
      · obtain ⟨g1, g2, e, he, g3⟩ := l3 ((hgoes j hj hne).1 hg) hgr
        exact ⟨(hsi _ hja).trans g1, (hot j hne).trans g2, e, hef e he, g3⟩
    have hk2 : (done ++ [a]).length * K' = done.length * K' + K' := by
      rw [List.length_append, List.length_singleton, Nat.succ_mul]
    have hTd : T = 1 + S := rfl
    have hspent := retirementBudgetFor_append st.s done a hnot
    have hlimit := retirementBudgetFor_le st.s (done ++ [a])
    by_cases hc : ((!revocable X0) || lastImplementation X0 == 0) = true
    · rw [ite_eq_left hc] at hG
      have hng : ¬ Goes (done ++ [a]) X0 := by
        rintro ⟨-, h2, h3⟩
        simp [h2, h3] at hc
      refine ⟨by rw [hfold, hG], by rw [hG]; exact hxlen, by rw [hG]; exact hxid, fun j hj => ?_, by rw [hG]; exact hxi,
        fun j hj => ?_, by rw [hG]; exact hxR, fun hH => ?_⟩
      · by_cases hjj : j = j0
        · subst hjj
          unfold Lifted
          rw [hX0eq, hG]
          exact ⟨fun _ => ⟨hxX0, by rw [hX0]; exact hxs0⟩, fun h => absurd h hng, fun h => absurd h hng⟩
        · exact hother (G x a) rfl (fun j _ => by rw [hG]) (fun i _ => by rw [hG]) (fun e he => by rw [hG]; exact he)
            j hj hjj
      · by_cases hjj : j = j0
        · subst hjj
          intro hg
          rw [hX0eq] at hg
          exact absurd hg hng
        · exact liftedWait_keep (hxw j hj) (hgoes j hj hjj).1 (htw j hj) (fun h => hjj (hidxu j hj h))
            ⟨[], by rw [hG]; simp⟩ (fun y hy _ => Or.inl (by rw [hG]; exact hy)) (fun _ y hy _ => by rw [hG]; exact hy)
            (fun T _ => by rw [hG])
      · obtain ⟨hIx, ⟨E, hE1, hE2⟩, hox, hwx⟩ := hxc hH
        rw [hG]
        refine ⟨hIx, ⟨E, hE1, by rw [hk2, hspent]; omega⟩, ?_, ?_⟩
        · simp only [List.length_append, List.length_singleton, Nat.succ_mul]
          omega
        · simp only [List.length_append, List.length_singleton, Nat.succ_mul]
          omega
    · rw [ite_eq_right hc] at hG
      have hc' : revocable X0 = true ∧ lastImplementation X0 ≠ 0 := by
        simpa using hc
      have hX0mem : X0 ∈ st.s.tasks := hX0eq ▸ getD_mem hj0
      obtain ⟨hok, himp⟩ := (lastImplementation_spec X0 (hN X0 hX0mem)).1 hc'.2
      obtain ⟨ha, hr, hm⟩ := hsteps X0 hX0mem _ (mem_of_stepAt himp) himp
      have hsp : isStepPlace X0 (lastImplementation X0) = true := isStepPlace_of hok hr hm
      have hgo : Goes (done ++ [a]) X0 := ⟨by rw [hX0]; simp, hc'.1, hc'.2⟩
      have hline : X0.line.length ≤ S := le_sum_map (·.line.length) hX0mem
      have hj0x : j0 < x.s.tasks.length := by rw [hxlen]; exact hj0
      have hNextR : (G x a).s.generation = st.s.generation ∧
          (G x a).s.openRuns.Sublist st.s.openRuns := by
        rw [hG]
        have hret := returnInput_runLedger x a (lastImplementation X0)
          { base with input := a, head := X0.passedHead } carried j0 hidx hj0x
          (by rw [hxX0, hX0]) (by rwa [hxX0]) (by rwa [hxX0]) (by rwa [hxX0]) (by rwa [hxX0])
        exact ⟨hret.1.trans hxR.1, hret.2.trans hxR.2⟩
      -- what the bound leaves after the returns so far
      have hroom (extra : Nat) (he : extra ≤ retirementBudgetFor st.s [a]) : H →
          IdsBelow x ∧ 0 ≤ x.s.lastEffect.toInt ∧
          x.s.lastEffect.toInt + ((K' + extra : Nat) : Int) < 2 ^ 63 - 1 ∧
          x.s.owed.length + x.s.agentWaiters.length ≤
            st.s.owed.length + st.s.agentWaiters.length + 2 * (done.length * T) := by
        intro hH
        obtain ⟨hIx, ⟨E, hE1, hE2⟩, hox, hwx⟩ := hxc hH
        obtain ⟨hB0, hB1⟩ := hHB hH
        have hk1 : done.length * K' + K' ≤ (ids.length + 1) * K' := by
          rw [Nat.succ_mul]
          exact Nat.add_le_add_right (Nat.mul_le_mul_right K' (by omega)) K'
        refine ⟨hIx, by omega, ?_, by omega⟩
        have hE : E + (K' + extra) ≤ (ids.length + 1) * K' + returnRetirableRuns st.s := by
          rw [hspent] at hlimit
          omega
        have hi : ((E + (K' + extra) : Nat) : Int) ≤
            (((ids.length + 1) * K' + returnRetirableRuns st.s : Nat) : Int) := Int.ofNat_le.mpr hE
        push_cast at hi hB1 ⊢
        omega
      obtain ⟨har1, har2⟩ := returns_arith (st.s.owed.length + st.s.agentWaiters.length) ids.length done.length S
        (by omega)
      have hK'e : K' = (st.s.owed.length + st.s.agentWaiters.length + 2 * ids.length + 5 + S) *
          ((1 + S) * (1 + S)) := rfl
      have hTe : done.length * T = done.length * (1 + S) := rfl
      by_cases hgr : GroupedReturn X0
      · -- the input returns into a group of joined steps
        have hgx : (grouped { x.s.tasks.getD j0 default with «at» := lastImplementation X0 } &&
            isStepPlace (x.s.tasks.getD j0 default) (lastImplementation X0)) = true := by rw [hxX0]; exact hgr
        obtain ⟨q1, q2, q3⟩ := returnInput_group x a (lastImplementation X0)
          { base with input := a, head := X0.passedHead } carried j0 hidx hj0x (by rw [hxX0, hX0]) hgx
          (by rw [hxX0]; exact ha) (by rw [hxX0]; exact hr) (by rw [hxX0]; exact hm)
        obtain ⟨⟨more, hmore⟩, kW, kC, kM, kO, kF⟩ := returnInput_group_keeps x a (lastImplementation X0)
          { base with input := a, head := X0.passedHead } carried j0 hidx hj0x (by rw [hxX0, hX0]) hgx
          (by rw [hxX0]; exact ha) (by rw [hxX0]; exact hr) (by rw [hxX0]; exact hm)
        obtain ⟨gG, lG, oG, wG⟩ := returnInput_group_counts x a (lastImplementation X0)
          { base with input := a, head := X0.passedHead } carried j0 hidx hj0x (by rw [hxX0, hX0]) hgx
          (by rw [hxX0]; exact hr) (by rw [hxX0]; exact hm)
        rw [← hG] at q1 q2 q3 hmore kW kC kM kO kF gG lG oG wG
        simp only [hxX0] at q1 q2 lG oG wG kO
        have hn : (groupOf { X0 with «at» := lastImplementation X0 }).length ≤ S := by
          have hsp' : isStepPlace { X0 with «at» := lastImplementation X0 }
              ({ X0 with «at» := lastImplementation X0 }).«at» = true := by
            rw [isStepPlace_congr (u := { X0 with «at» := lastImplementation X0 }) (t := X0) rfl]
            exact hsp
          exact Nat.le_trans (length_groupOf_le _ hsp' (hN X0 hX0mem)) hline
        have hgl : groupOf { X0 with «at» := lastImplementation X0 } = groupOf (liftR X0) := groupOf_congr rfl rfl
        let extra := retirementBudgetFor st.s [a]
        have hRuns : groupEntryRunCount x.s { X0 with «at» := lastImplementation X0 } ≤ extra := by
          unfold extra
          rw [← hX0]
          exact groupEntryRunCount_le_budget hxR.2 hxR.1 hX0mem hc'.1 hc'.2 hgr
        have hmint : H → (G x a).effects.length - x.effects.length ≤ K' + extra := by
          intro hH
          obtain ⟨-, -, -, hxb⟩ := hroom extra (Nat.le_refl _) hH
          have hxb' : x.s.owed.length + x.s.agentWaiters.length ≤
              st.s.owed.length + st.s.agentWaiters.length + 2 * (done.length * (1 + S)) := hxb
          have hmul : (groupOf { X0 with «at» := lastImplementation X0 }).length *
              (x.s.owed.length + x.s.agentWaiters.length +
                2 * (groupOf { X0 with «at» := lastImplementation X0 }).length + 3) ≤
              S * (st.s.owed.length + st.s.agentWaiters.length + 2 * (done.length * (1 + S)) + 2 * S + 3) :=
            Nat.mul_le_mul hn (by omega)
          omega
        have hpre : ∀ e ∈ x.effects, e ∈ (G x a).effects := fun e he => by
          rw [hmore]; exact List.mem_append_left _ he
        have hot : ∀ j, j ≠ j0 → (G x a).s.tasks.getD j default = x.s.tasks.getD j default := by
          intro j hj
          rw [q1]
          simp [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]
        have hsi : ∀ i, i ≠ a → starts i (G x a) = starts i x := by
          intro i hi
          rw [q2 i, if_neg (Ne.symm hi), Nat.add_zero]
        refine ⟨hfold.symm, by rw [q1]; simp [putTask]; exact hxlen, fun j hj => ?_, fun j hj => ?_,
          fun i hi => ?_, fun j hj => ?_, hNextR, fun hH => ?_⟩
        · by_cases hjj : j = j0
          · subst hjj
            rw [hX0eq, q1]
            simp [putTask, List.getD_eq_getElem?_getD, hj0x]
          · rw [hot j hjj]; exact hxid j hj
        · by_cases hjj : j = j0
          · subst hjj
            unfold Lifted
            rw [hX0eq]
            refine ⟨fun h => absurd hgo h, fun _ h => absurd hgr h, fun _ _ => ⟨?_, ?_, ?_⟩⟩
            · rw [hX0, q2 a, hxs0, if_pos rfl]
              rfl
            · rw [q1]
              simp [putTask, List.getD_eq_getElem?_getD, hj0x, liftR]
            · rw [hX0]
              obtain ⟨e, he, hk, ht, hp, hf⟩ := q3
              exact ⟨e, he, by simpa using hk, ht, hp, hf⟩
          · exact hother (G x a) rfl hot hsi hpre j hj hjj
        · rw [q2 i, hxi i hi]
          have : a ≠ i := fun h => hi (h ▸ hain)
          rw [if_neg this, Nat.add_zero]
        · by_cases hjj : j = j0
          · subst hjj
            intro _
            dsimp only
            rw [hX0eq]
            refine ⟨fun h => absurd hgr h, fun h => absurd hgr h, fun _ => ?_⟩
            rw [hX0]
            exact Nat.le_trans kO (Nat.le_of_eq (congrArg List.length hgl))
          · refine liftedWait_keep (hxw j hj) (hgoes j hj hjj).1 (htw j hj) (fun h => hjj (hidxu j hj h))
              ⟨more, hmore⟩ (fun y hy hya => ?_) (fun hH y hy hya => ?_) kC
            · rcases kW y hy hya with h | h
              · exact Or.inl h
              · exact Or.inr ⟨_, h⟩
            · obtain ⟨hIx, hx0, hxr, -⟩ := hroom extra (Nat.le_refl _) hH
              have hmi := hmint hH
              refine kF (fun y' hy' hya' k k1 k2 => ?_) y hy hya
              intro he
              have h1 := Int64.le_iff_toInt_le.1 (hIx y' hy')
              rw [he, toInt_add_ofNat _ _ hx0 (by omega)] at h1
              omega
        · obtain ⟨hIx, ⟨E, hE1, hE2⟩, hox, hwx⟩ := hxc hH
          obtain ⟨-, hx0, hxr, -⟩ := hroom extra (Nat.le_refl _) hH
          have hmi := hmint hH
          have hGx := gG.1
          have hlast : (G x a).s.lastEffect.toInt =
              x.s.lastEffect.toInt + (((G x a).effects.length - x.effects.length : Nat) : Int) := by
            rw [gG.2]
            exact toInt_add_ofNat _ _ hx0 (by omega)
          refine ⟨idsBelow_mints hIx kM hx0 (by omega),
            ⟨E + ((G x a).effects.length - x.effects.length), by rw [hlast, hE1]; push_cast; omega, by
              rw [hk2, hspent]; omega⟩, ?_, ?_⟩
          · simp only [List.length_append, List.length_singleton, Nat.succ_mul]
            omega
          · simp only [List.length_append, List.length_singleton, Nat.succ_mul]
            omega
      · -- the input returns into no group
        have hgX : grouped { X0 with «at» := lastImplementation X0 } = false := by
          have h := hgr
          unfold GroupedReturn at h
          simpa [hsp] using h
        obtain ⟨r1, r2, r3, M, -, rB, rN⟩ := returnInput_exact x a (lastImplementation X0)
          { base with input := a, head := X0.passedHead } carried j0 hidx
          (by rw [hxlen]; exact hj0) (by rw [hxX0, hX0]) (by rw [hxX0]; exact hgX) (by rw [hxX0]; exact ha)
          (by rw [hxX0]; exact hr) (by rw [hxX0]; exact hm)
        obtain ⟨gG, lG, oG, wG⟩ := returnInput_counts x a (lastImplementation X0)
          { base with input := a, head := X0.passedHead } carried j0 hidx
          (by rw [hxlen]; exact hj0) (by rw [hxX0, hX0]) (by rw [hxX0]; exact hgX) (by rw [hxX0]; exact ha)
          (by rw [hxX0]; exact hr) (by rw [hxX0]; exact hm)
        rw [← hG] at r1 r2 r3 rB rN gG lG oG wG
        simp only [hxX0] at rB rN lG
        have hmint : H → (G x a).effects.length - x.effects.length ≤ K' := by
          intro hH
          obtain ⟨-, -, -, hxb⟩ := hroom 0 (Nat.zero_le _) hH
          have hxb' : x.s.owed.length + x.s.agentWaiters.length ≤
              st.s.owed.length + st.s.agentWaiters.length + 2 * (done.length * (1 + S)) := hxb
          exact mint_le_one lG hxb' hline har1
        have hxH : H → IdsBelow x ∧ 0 ≤ x.s.lastEffect.toInt ∧
            x.s.lastEffect.toInt + x.s.owed.length + x.s.agentWaiters.length < 2 ^ 63 - 1 := by
          intro hH
          obtain ⟨hIx, hx0, hxr, hxb⟩ := hroom 0 (Nat.zero_le _) hH
          simp only [Nat.add_zero] at hxr
          have hxb' : x.s.owed.length + x.s.agentWaiters.length ≤
              st.s.owed.length + st.s.agentWaiters.length + 2 * (done.length * (1 + S)) := hxb
          exact ⟨hIx, hx0, room_le_one hxr hxb' har1⟩
        have hpre : ∀ e ∈ x.effects, e ∈ (G x a).effects := by
          intro e he
          by_cases hbz : Busy x.s (liftR X0)
          · obtain ⟨-, ms, aa, op, hef, -⟩ := rB hbz
            rw [hef]
            simp [he]
          · obtain ⟨-, ms, ot, op, hef, -⟩ := rN hbz
            rw [hef]
            simp [he]
        have hE : ∃ more, (G x a).effects = x.effects ++ more := by
          by_cases hbz : Busy x.s (liftR X0)
          · obtain ⟨-, ms, aa, op, hef, -⟩ := rB hbz
            exact ⟨M ++ ms ++ [aa, op], by rw [hef]; simp⟩
          · obtain ⟨-, ms, ot, op, hef, -⟩ := rN hbz
            exact ⟨M ++ ms ++ [ot, op], by rw [hef]; simp⟩
        have hW : ∀ y ∈ x.s.agentWaiters, y.task ≠ a →
            y ∈ (G x a).s.agentWaiters ∨ ∃ F, { y with start.failed := F } ∈ (G x a).s.agentWaiters := by
          intro y hy hya
          by_cases hbz : Busy x.s (liftR X0)
          · obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, hK, -⟩ := rB hbz
            rcases hK y hy hya with h | h
            · exact Or.inl h
            · exact Or.inr ⟨_, h⟩
          · obtain ⟨-, -, -, -, -, -, -, -, -, -, hwf⟩ := rN hbz
            exact Or.inl (by rw [hwf]; exact List.mem_filter.2 ⟨hy, by simpa using hya⟩)
        have hWH : H → ∀ y ∈ x.s.agentWaiters, y.task ≠ a → y ∈ (G x a).s.agentWaiters := by
          intro hH y hy hya
          obtain ⟨hIx, hb0, hb1⟩ := hxH hH
          by_cases hbz : Busy x.s (liftR X0)
          · obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, hKp, -⟩ := rB hbz
            exact hKp hIx ⟨hb0, hb1⟩ y hy hya
          · obtain ⟨-, -, -, -, -, -, -, -, -, -, hwf⟩ := rN hbz
            rw [hwf]
            exact List.mem_filter.2 ⟨hy, by simpa using hya⟩
        have hC : ∀ T, T ≠ a →
            (G x a).s.agentWaiters.countP (·.task == T) = x.s.agentWaiters.countP (·.task == T) := by
          intro T hT
          by_cases hbz : Busy x.s (liftR X0)
          · obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hcT⟩ := rB hbz
            exact hcT T hT
          · obtain ⟨-, -, -, -, -, -, -, -, -, -, hwf⟩ := rN hbz
            rw [hwf]
            exact countP_filter_ne _ _ _ hT
        refine ⟨hfold.symm, r1.trans hxlen, fun j hj => ?_, fun j hj => ?_, fun i hi => ?_, fun j hj => ?_,
          hNextR, fun hH => ?_⟩
        · by_cases hjj : j = j0
          · subst hjj
            rw [hX0eq]
            by_cases hbz : Busy x.s (liftR X0)
            · rw [(rB hbz).1]
            · rw [(rN hbz).1]
          · rw [r2 j hjj]; exact hxid j hj
        · by_cases hjj : j = j0
          · subst hjj
            have hb : (((done ++ [a]).takeWhile (· != X0.id)).foldl G st) = x := by rw [hX0, htw0, ← hxf]
            unfold Lifted
            rw [hX0eq]
            refine ⟨fun h => absurd hgo h, fun _ _ => ?_, fun _ h => absurd h hgr⟩
            show starts X0.id (G x a) = _ ∧ (Busy (((done ++ [a]).takeWhile (· != X0.id)).foldl G st).s _ → _) ∧
              (¬ Busy (((done ++ [a]).takeWhile (· != X0.id)).foldl G st).s _ → _) ∧ _
            rw [hb, hX0, r3, hxs0]
            refine ⟨by simp [one], fun hbz => ?_, fun hbz => ?_, ?_⟩
            · exact (rB hbz).1
            · exact (rN hbz).1
            · by_cases hbz : Busy x.s (liftR X0)
              · obtain ⟨-, ms, aa, op, hef, -, hak, haw, hgs, -⟩ := rB hbz
                refine ⟨aa, by rw [hef]; simp, Or.inr hak, by rw [haw], hgs, by rw [haw]⟩
              · obtain ⟨-, ms, ot, op, hef, -, hok, how, hgs, -⟩ := rN hbz
                refine ⟨ot, by rw [hef]; simp, Or.inl hok, by rw [how], hgs, by rw [how]⟩
          · exact hother (G x a) rfl r2 (fun i hi => by rw [r3]; simp [one, Ne.symm hi]) hpre j hj hjj
        · rw [r3, hxi i hi]
          have : a ≠ i := fun h => hi (h ▸ hain)
          simp [one, this]
        · by_cases hjj : j = j0
          · subst hjj
            intro _
            have hb : (((done ++ [a]).takeWhile (· != X0.id)).foldl G st) = x := by rw [hX0, htw0, ← hxf]
            dsimp only
            rw [hX0eq, hb]
            refine ⟨fun _ hbz => ?_, fun _ hbz => ?_, fun h => absurd h hgr⟩
            · obtain ⟨-, ms, aa, op, hef, -, hak, haw, -, hor, -,
                ⟨w, hw, w1, w2, w3, w4, w5, w6, w7, w8, w9, w10, w11, -, wc⟩, -, -, hc1, -⟩ := rB hbz
              have hfa : aa.owe.failed = { base with input := a, head := X0.passedHead } := by rw [haw]
              refine ⟨aa, op, x.effects ++ M ++ ms, [], by rw [hef]; simp, hak, by rw [haw, hX0], hor,
                ⟨w, hw, by rw [w1, hX0], w2, w3, w4, w5, w6, w7, w8, w9, w10, by rw [hfa]; exact w11,
                  fun hH => (wc (hxH hH).1 (hxH hH).2).1⟩,
                by rw [hX0]; exact hc1⟩
            · obtain ⟨-, ms, ot, op, hef, -, hok, how, -, hor, hwf⟩ := rN hbz
              refine ⟨ot, op, x.effects ++ M ++ ms, [], by rw [hef]; simp, hok, by rw [how, hX0], hor, ?_⟩
              rw [hwf, hX0]
              exact countP_filter_self _ _
          · exact liftedWait_keep (hxw j hj) (hgoes j hj hjj).1 (htw j hj) (fun h => hjj (hidxu j hj h)) hE hW hWH hC
        · obtain ⟨hIx, ⟨E, hE1, hE2⟩, hox, hwx⟩ := hxc hH
          obtain ⟨-, hx0, hxr, -⟩ := hroom 0 (Nat.zero_le _) hH
          simp only [Nat.add_zero] at hxr
          have hmi := hmint hH
          have hGx := gG.1
          have hlast : (G x a).s.lastEffect.toInt =
              x.s.lastEffect.toInt + (((G x a).effects.length - x.effects.length : Nat) : Int) := by
            rw [gG.2]
            exact toInt_add_ofNat _ _ hx0 (by omega)
          refine ⟨?_, ⟨E + ((G x a).effects.length - x.effects.length), by rw [hlast, hE1]; push_cast; omega, by
              rw [hk2, hspent]; omega⟩,
            by simp only [List.length_append, List.length_singleton, Nat.succ_mul]; omega,
            by simp only [List.length_append, List.length_singleton, Nat.succ_mul]; omega⟩
          intro y hy
          rw [Int64.le_iff_toInt_le, hlast]
          by_cases hbz : Busy x.s (liftR X0)
          · obtain ⟨-, ms, aa, op, hef, -, -, -, -, -, hid1,
              ⟨w, -, -, w2, -, -, -, -, -, -, -, -, -, -, wc⟩, -⟩ := rB hbz
            have hlen : (G x a).effects.length = x.effects.length + (M.length + ms.length) + 2 := by
              rw [hef]
              simp only [List.length_append, List.length_cons, List.length_nil]
              omega
            rcases (wc hIx (hxH hH).2).2 y hy with rfl | ⟨hy', -⟩
            · rw [w2, hid1, toInt_next _ _ hx0 (by omega)]
              omega
            · have := Int64.le_iff_toInt_le.1 (hIx y hy')
              omega
          · obtain ⟨-, -, -, -, -, -, -, -, -, -, hwf⟩ := rN hbz
            rw [hwf] at hy
            have := Int64.le_iff_toInt_le.1 (hIx y (List.mem_filter.1 hy).1)
            omega
  rw [forIn_yield_foldl] at hfin
  exact ⟨hfin.2.1, hfin.2.2.2.1, hfin.2.2.2.2.1, hfin.2.2.2.2.2.1⟩

end EnterExact

/-- `returnInputs` (doc.go 589-595), for distinct ids of tasks of the state under the rows' contract (`Contract`):
each input the list names that passed (`Goes`) is returned, from the stepping its own return starts from (`b`: the
returns of the inputs the list names before it), to its last implementing place `R`.

Where that place stands in no group of joined steps, the input is returned as `returnInput_exact` says: every field
kept but Place (its last implementing place), State (running), Wait and Pass (raised); its Wait "agent" where its
agent is busy in `b`, "" otherwise; exactly one start added for it, carrying the spec of the rule in `b` and why it
failed. That start is, by the cause: where the agent is busy in `b`, an `await_agent` followed by its open, and
AgentWaiters holds exactly one wait of the input, of that start's episode, its Start that start's owe up to why it
failed; under `IdsBelow st` and, beside it, the Int64 bound of the ids these returns mint (each return's start then
has an id no held start has, so no later return marks this wait), its Start is exactly that start's owe. Otherwise an
`owe_task` followed by its open, and AgentWaiters holds no wait of the input.

Where that place stands in a group (`GroupedReturn`), the return enters the group (Go's `enterGroup`,
`group.go:180-192`): the input stands at `R`, waits for nothing and its group's take is cleared; one start is added
for it for each member of the group that is not its acceptance; the start at `R` carries why it failed (Go's
977ea3c3); and AgentWaiters holds at most one wait of the input for each member.

Every other task is unchanged and gains no start, and an id of no task gains none. -/
theorem returnInputs_exact (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff)
    (hc : Contract st.s) (hids : ids.Nodup) (hin : ∀ id ∈ ids, id ∈ st.s.tasks.map (·.id)) :
    let out := returnInputs st ids base carried
    out.s.tasks.length = st.s.tasks.length ∧
    (∀ i, i ∉ st.s.tasks.map (·.id) → starts i out = starts i st) ∧
    ∀ j < st.s.tasks.length,
      let X := st.s.tasks.getD j default
      let b := returnInputs st (ids.takeWhile (· != X.id)) base carried
      let R : Task := { X with «at» := lastImplementation X, state := TaskRunning, wait := "", pass := X.pass + 1 }
      let stp := (stepAt X (lastImplementation X)).1
      (¬ Goes ids X → out.s.tasks.getD j default = X ∧ starts X.id out = starts X.id st) ∧
      (Goes ids X → ¬ GroupedReturn X →
        starts X.id out = starts X.id st + 1 ∧
        (Busy b.s R → out.s.tasks.getD j default =
          { X with «at» := lastImplementation X, state := TaskRunning, wait := WaitAgent, pass := X.pass + 1 }) ∧
        (¬ Busy b.s R → out.s.tasks.getD j default =
          { X with «at» := lastImplementation X, state := TaskRunning, wait := "", pass := X.pass + 1 }) ∧
        (∃ e ∈ out.effects, (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧ e.owe.task = X.id ∧
          goodStart (specOf b.s R carried "") e = true ∧
          e.owe.failed = { base with input := X.id, head := X.passedHead }) ∧
        (Busy b.s R → ∃ e o pre post, out.effects = pre ++ [e, o] ++ post ∧ e.kind = EffectAwaitAgent ∧
          e.owe.task = X.id ∧ OpenRight b.s.issue b.s.owner e o ∧
          ∃ w ∈ out.s.agentWaiters, w.task = X.id ∧ w.episode = e.id ∧ w.place = lastImplementation X ∧
            w.role = stp.role ∧ w.claim = stp.claim ∧ w.generation = b.s.generation ∧ w.since = b.«at» ∧
            w.childrenHeld = false ∧ w.agent = (agentOn stp stp.claim).planned ∧
            w.claimAgent = (agentOn stp stp.claim).claim ∧ { w.start with failed := e.owe.failed } = e.owe ∧
            (IdsBelow st → 0 ≤ st.s.lastEffect.toInt ∧
                st.s.lastEffect.toInt + (((ids.length + 1) * (st.s.owed.length + st.s.agentWaiters.length +
                  2 * ids.length + 5 + (st.s.tasks.map (·.line.length)).sum) *
                  (1 + (st.s.tasks.map (·.line.length)).sum) ^ 2 +
                  returnRetirableRuns st.s : Nat) : Int) < 2 ^ 63 - 1 →
              w.start = e.owe) ∧
            ∀ y ∈ out.s.agentWaiters, y.task = X.id → y = w) ∧
        (¬ Busy b.s R → ∃ e o pre post, out.effects = pre ++ [e, o] ++ post ∧ e.kind = EffectOweTask ∧
          e.owe.task = X.id ∧ OpenRight b.s.issue b.s.owner e o ∧ ∀ y ∈ out.s.agentWaiters, y.task ≠ X.id)) ∧
      (Goes ids X → GroupedReturn X →
        starts X.id out = starts X.id st + activeMembers R (groupOf R) ∧
        out.s.tasks.getD j default = { R with groupTaken := [], groupReturnTo := 0 } ∧
        (∃ e ∈ out.effects, (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧ e.owe.task = X.id ∧
          e.owe.place = lastImplementation X ∧ e.owe.failed = { base with input := X.id, head := X.passedHead }) ∧
        out.s.agentWaiters.countP (·.task == X.id) ≤ (groupOf R).length) := by
  intro out
  simp only [out, returnInputs_foldl]
  obtain ⟨h1, h2, h3, h4⟩ := returnInputs_lifted st ids base carried hc hids hin
  refine ⟨h1, h3, fun j hj => ⟨(h2 j hj).1, fun hg hng => ?_, fun hg hgr => ?_⟩⟩
  · obtain ⟨g1, g2, g3, g4⟩ := (h2 j hj).2.1 hg hng
    obtain ⟨k1, k2, -⟩ := h4 j hj hg
    refine ⟨g1, g2, g3, g4, fun hbz => ?_, fun hbz => ?_⟩
    · obtain ⟨e, o, pre, post, he, hk, ht, hor, ⟨w, hw, w1, w2, w3, w4, w5, w6, w7, w8, w9, w10, w11, w12⟩, hc1⟩ :=
        k1 hng hbz
      exact ⟨e, o, pre, post, he, hk, ht, hor, w, hw, w1, w2, w3, w4, w5, w6, w7, w8, w9, w10, w11,
        fun hI hBd => w12 ⟨hI, hBd⟩, fun y hy hyt => eq_of_countP_one hc1 hy (by simp [hyt]) hw (by simp [w1])⟩
    · obtain ⟨e, o, pre, post, he, hk, ht, hor, hc0⟩ := k2 hng hbz
      exact ⟨e, o, pre, post, he, hk, ht, hor, fun y hy hyt => by
        have := List.countP_eq_zero.1 hc0 y hy
        simp [hyt] at this⟩
  · obtain ⟨g1, g2, g3⟩ := (h2 j hj).2.2 hg hgr
    obtain ⟨-, -, k3⟩ := h4 j hj hg
    exact ⟨g1, g2, g3, k3 hgr⟩

/-- info: 'Workflow.Rows.returnInputs_exact' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInputs_exact

end Workflow.Rows
