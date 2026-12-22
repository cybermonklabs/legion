import Cores.ProgressLine.Workflow.Rows.Inputs
import Cores.ProgressLine.Workflow.Rows.OpenSpec

namespace ProgressLine
open _root_.Workflow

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
it by RunEnd), and the task with its id neither removed, nor superseded at its place, nor changed in its claim. The
exact conditions (`WaitKept`, `WaitWanted`) have no doc.go words; `waitStale_eq` proves them the copy's
`invalidAgentWait`. -/
def WaitValid (s : State) (w : AgentWaiter) : Prop :=
  w.generation = s.generation ∧ ∃ t, firstWithId s w.task = some t ∧ WaitKept t w.place ∧ WaitWanted s t w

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

/-- doc.go 650-652: the reason of the wait on open children: the review's approval or request for changes where the
move left reviewing, else the completion of `from` by the role it left, and the open children, each with the Status
that holds it. -/
def childrenReason (issue : String) («from» : Phase) (role : String) (movedBack : Bool) («open» : List OpenChild) :
    String :=
  (if «from» = Reviewing then (if movedBack then "a review asked for changes" else "a review approved the head")
    else "the " ++ role ++ " completed " ++ «from») ++
    ", while these Dispatch children of " ++ issue ++ " were open: " ++
    ", ".intercalate («open».map fun child => child.key ++ " (" ++ child.status ++ ")")

/-! ## Each cause is the copy's reading -/

namespace EnterExact

instance (a b : AgentIdentity) : Decidable (OneAgent a b) := by unfold OneAgent; infer_instance

theorem agentOn_eq (step : LineStep) (claim : String) : agentOn step claim = agentOfStep step claim := by sorry

theorem oneAgent_iff (a b : AgentIdentity) : OneAgent a b ↔ agentsMatch a b = true := by sorry

theorem holdingPhase_iff (p : Phase) : HoldingPhase p ↔ openChildHolds p = true := by sorry

theorem childrenHold_iff (st : Stepping) (t : Task) («from» : Phase) (hl : 0 < st.s.tasks.length) :
    ChildrenHold st.s t «from» ↔ childrenHold st t «from» = true := by sorry

instance (t : Task) (place : Int64) : Decidable (WaitKept t place) := by unfold WaitKept; infer_instance

instance (s : State) (t : Task) (w : AgentWaiter) : Decidable (WaitWanted s t w) := by
  unfold WaitWanted; infer_instance

/-- The withdrawal a held start that is not valid is stale by, `""` where it is valid. -/
def waitStale (s : State) (w : AgentWaiter) : Core.Withdrawal :=
  if w.generation ≠ s.generation then Core.RunEnd
  else match firstWithId s w.task with
    | none => Core.TaskWithdrawn
    | some t =>
      if ¬ WaitKept t w.place then Core.EntrySuperseded
      else if ¬ WaitWanted s t w then Core.NoLongerWanted
      else ""

theorem waitValid_stale (s : State) (w : AgentWaiter) : WaitValid s w ↔ waitStale s w = "" := by sorry

theorem findIdx_loop (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  := by sorry

theorem find?_findIdx? (id : String) : ∀ l : List Task,
    l.find? (·.id == id) = (l.findIdx? (fun t => t.id == id)).map (fun j => l.getD j default)
  := by sorry

theorem forIn_any {α : Type} (c : α → Bool) (r : Bool) : ∀ l : List α,
    (forIn (m := Id) l ((none : Option Bool), ()) fun a _ =>
      if c a = true then pure (ForInStep.done (some r, ())) else pure (ForInStep.yield (none, ()))) =
      if l.any c = true then (some r, ()) else (none, ())
  := by sorry

theorem forIn_congr {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a b, f a b = g a b) : forIn l init f = forIn l init g := by sorry

theorem firstWithId_eq (s : State) (id : String) :
    firstWithId s id = if (taskIndex s.tasks id).2 = true then some (s.tasks.getD (taskIndex s.tasks id).1 default)
      else none := by sorry

/-- The copy's `invalidAgentWait` answers `""` exactly where the held start is valid. -/
theorem waitStale_eq (s : State) (w : AgentWaiter) : waitStale s w = invalidAgentWait s w := by sorry

theorem skip_or_done {β : Type} (k m : Bool) (y d : β) :
    (if k = true then pure (ForInStep.yield y) else if m = true then pure (ForInStep.done d)
      else pure (ForInStep.yield y) : Id (ForInStep β)) =
      if (!k && m) = true then pure (ForInStep.done d) else pure (ForInStep.yield y) := by sorry

/-- The running rule is the copy's `agentRunning`. -/
theorem runsAs_iff (s : State) (except : String) (a : AgentIdentity) :
    RunsAs s except a ↔ agentRunning s except a = true := by sorry

/-- The busy rule is the copy's `agentBusy`, asked of `t`'s step under its own claim. -/
theorem busy_iff (s : State) (t : Task) :
    Busy s t ↔ agentBusy s t (stepAt t t.«at»).1 (stepAt t t.«at»).1.claim = true := by sorry

/-! ## What each function `enter` calls keeps -/

theorem forget_eq (q : Stepping) (task : String) :
    ∃ ra, forgetRunningAgent q task = { q with s.runningAgents := ra } ∧ (∀ o ∈ ra, o ∈ q.s.runningAgents) ∧
      (∀ o ∈ q.s.runningAgents, o.task ≠ task → o ∈ ra) := by sorry

theorem remember_eq (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    ∃ ra, rememberRunningAgent q t step claim = { q with s.runningAgents := ra } := by sorry

theorem rememberHeld_eq (q : Stepping) (task : String) :
    ∃ ra, rememberHeldRetroAgent q task = { q with s.runningAgents := ra } := by sorry

theorem emit_moot {q X : Stepping} {E : Effect} {P : Effect → Prop} {ow : List Owed} {L : Core.EffectID}
    {ms : List Effect} (hE : P { E with id := L + 1 })
    (hX : X = { q with s.owed := ow, s.lastEffect := L, effects := q.effects ++ ms }) (hms : ∀ x ∈ ms, P x) :
    (emit X E).2 =
      { q with s.owed := ow, s.lastEffect := L + 1, effects := q.effects ++ (ms ++ [{ E with id := L + 1 }]) } ∧
    ∀ x ∈ ms ++ [{ E with id := L + 1 }], P x := by sorry

/-- `mootOwed` withdraws only tasks `q` owes that `m` matches, each by `by_`, with the moot of its run. -/
theorem mootOwed_eq (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    ∃ ow L ms, mootOwed q m by_ = { q with s.owed := ow, s.lastEffect := L, effects := q.effects ++ ms } ∧
      ∀ x ∈ ms, ∃ o ∈ q.s.owed, m o = true ∧ x = { (default : Effect) with
        id := x.id, kind := EffectMoot,
        moot := { kind := ObligationStep, subject := subjectOf q.s.issue o.task o.place o.role o.entry,
                  episode := o.effect, by_ := by_ } } := by sorry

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
  := by sorry

theorem startWithdrawals_length (issue : String) (generation : Int64) (task : String) (by_ : Core.Withdrawal) :
    ∀ (last : Core.EffectID) (ws : List AgentWaiter), (startWithdrawals issue generation task by_ last ws).length ≤
      ws.length
  := by sorry

theorem emit_count {q X : Stepping} {ms : List Effect} (E : Effect) (h1 : X.effects = q.effects ++ ms)
    (h2 : X.s.lastEffect = q.s.lastEffect + Int64.ofNat ms.length) :
    (emit X E).2.effects = q.effects ++ (ms ++ [{ E with id := X.s.lastEffect + 1 }]) ∧
    (emit X E).2.s.lastEffect = q.s.lastEffect + Int64.ofNat (ms ++ [{ E with id := X.s.lastEffect + 1 }]).length := by sorry

/-- `mootOwed` mints one id per withdrawal, at most one per task owed, keeps no more tasks owed than before, and
leaves AgentWaiters as it was. -/
theorem mootOwed_ids (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    ∃ ms, (mootOwed q m by_).effects = q.effects ++ ms ∧
      (mootOwed q m by_).s.lastEffect = q.s.lastEffect + Int64.ofNat ms.length ∧ ms.length ≤ q.s.owed.length ∧
      (mootOwed q m by_).s.owed.length ≤ q.s.owed.length ∧
      (mootOwed q m by_).s.agentWaiters = q.s.agentWaiters := by sorry

/-- Withdrawals and retained obligations together do not exceed the obligations before the withdrawal. -/
private theorem mootOwed_ids_with_withdrawals (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    ∃ ms, (mootOwed q m by_).effects = q.effects ++ ms ∧
      (mootOwed q m by_).s.lastEffect = q.s.lastEffect + Int64.ofNat ms.length ∧ ms.length ≤ q.s.owed.length ∧
      (mootOwed q m by_).s.owed.length ≤ q.s.owed.length ∧
      (mootOwed q m by_).s.agentWaiters = q.s.agentWaiters ∧
      (mootOwed q m by_).s.owed.length + ms.length ≤ q.s.owed.length := by sorry

/-- An id minted after `n` more ids, from a last id at or above 0 that does not wrap, is above the last id. -/
theorem toInt_after (L : Int64) (n : Nat) (h0 : 0 ≤ L.toInt) (h1 : L.toInt + n < 2 ^ 63 - 1) :
    L.toInt < (L + Int64.ofNat n + 1).toInt := by sorry

theorem toInt_add_ofNat (L : Int64) (n : Nat) (h0 : 0 ≤ L.toInt) (h1 : L.toInt + n < 2 ^ 63) :
    (L + Int64.ofNat n).toInt = L.toInt + n := by sorry

/-- Under `IdsBelow` and the Int64 bound, the id an entry gives its start after `n` withdrawals, at most one per task
owed and per held start, is no held start's Episode. -/
theorem fresh_after {st : Stepping} (hI : IdsBelow st)
    (hB : 0 ≤ st.s.lastEffect.toInt ∧ st.s.lastEffect.toInt + st.s.owed.length + st.s.agentWaiters.length < 2 ^ 63 - 1)
    {n : Nat} (hn : n ≤ st.s.owed.length + st.s.agentWaiters.length) :
    ∀ x ∈ st.s.agentWaiters, x.episode ≠ st.s.lastEffect + Int64.ofNat n + 1 := by sorry

theorem mootOf_owed {st : Stepping} {t : Task} {step : LineStep} {x : Effect} {o : Owed} (ho : o ∈ st.s.owed)
    (hm : (o.task == t.id && o.place == t.«at» && o.role == step.role) = true)
    (hx : x = { (default : Effect) with
      id := x.id, kind := EffectMoot,
      moot := { kind := ObligationStep, subject := subjectOf st.s.issue o.task o.place o.role o.entry,
                episode := o.effect, by_ := Core.EntrySuperseded } }) :
    MootOf st t step x := by sorry

theorem mootOf_wait {st : Stepping} {t : Task} {step : LineStep} {x : Effect} {w : AgentWaiter}
    (hw : w ∈ st.s.agentWaiters) (ht : w.task = t.id) (he : w.episode ≠ 0)
    (hx : x = { (default : Effect) with
      id := x.id, kind := EffectMoot,
      moot := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode,
                by_ := if w.generation != st.s.generation then Core.RunEnd else Core.EntrySuperseded } }) :
    MootOf st t step x := by sorry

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
  := by sorry

/-- `mootAgentTask` drops every wait of `task` and withdraws, in order, the held start of each that has one. -/
theorem mootAgentTask_spec (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    let ms := startWithdrawals st.s.issue st.s.generation task by_ st.s.lastEffect st.s.agentWaiters
    mootAgentTask st task by_ = { st with
      s.agentWaiters := st.s.agentWaiters.filter (·.task != task),
      s.lastEffect := st.s.lastEffect + Int64.ofNat ms.length,
      effects := st.effects ++ ms } := by sorry

theorem mem_put {α : Type} [Inhabited α] (l : List α) (v : α) (cmp : α → α → Ordering) :
    v ∈ put l v cmp ∧ ∀ x ∈ put l v cmp, x ∈ l ∨ x = v := by sorry

theorem mem_put_of_ne [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering} (hy : y ∈ l)
    (hne : cmp y v ≠ .eq) : y ∈ put l v cmp := by sorry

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
        movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed } ∧
      OpenRight q.s.issue q.s.owner aa op ∧
      out.s.agentWaiters = put (q.s.agentWaiters.filter (·.task != t.id)) w cmp ∧
      (∀ y : AgentWaiter, y.task ≠ t.id → cmp y w ≠ .eq) ∧
      w.start = aa.owe ∧ w.episode = aa.id ∧ w.task = t.id ∧ w.place = t.«at» ∧ w.role = step.role ∧
      w.claim = start.claim ∧ w.generation = q.s.generation ∧ w.since = since ∧ w.childrenHeld = false ∧
      w.agent = (agentOn step start.claim).planned ∧ w.claimAgent = (agentOn step start.claim).claim ∧
      out.s.tasks = putTask q.s.tasks (taskIndex q.s.tasks t.id).1 { t with wait := WaitAgent } ∧
      out.s.childrenWait = q.s.childrenWait ∧ out.s.issue = q.s.issue ∧ out.s.owner = q.s.owner ∧
      out.«at» = q.«at» ∧ out.s.runs = q.s.runs ∧ out.s.entries = q.s.entries := by sorry

/-- The row an entry writes at its place, as `enter` and `enterReady` write it. -/
def rowsIf (X : Stepping) (t : Task) (step : LineStep) : Stepping :=
  if (enteredRow X.s t step).2 = true then { X with s.rows := putRow X.s.rows (enteredRow X.s t step).1 } else X

theorem rowsIf_eq (X : Stepping) (t : Task) (step : LineStep) : ∃ rows, rowsIf X t step = { X with s.rows := rows } := by sorry

/-- What `enterReady` does once the waits of the place are withdrawn: it keeps a run of the place, drops the linked
decisions at a reviewer's start, owes the task with its open, and tells the move's phase-finished notice. -/
def readyTail (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) : Stepping :=
  let entry := max (highestEntry X.s.runs step.role) (roleEntry X.s.entries step.role) + 1
  let X1 := { X with s.runs := putRun X.s.runs { (default : Run) with
    task := t.id, place := t.«at», role := step.role, claim, entry, movedBack := mb, given := true } }
  let X2 := if step.role == Reviewer then { X1 with s.linked := withoutLinkedDecisions X1.s.linked } else X1
  tellEnded (rememberRunningAgent (owe X2 EffectOweTask { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack := mb,
    report := c, reason, failed := default, fromAgentWait := false }) t step claim) ended

theorem enterReady_eq (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (hm : step.phase ≠ Merging) :
    enterReady q t step claim mb c reason ended false default =
      readyTail (mootOwed (rowsIf (mootAgentTask q t.id Core.EntrySuperseded) t step)
        (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded)
        t step claim mb c reason ended := by sorry

theorem tellEnded_shape (Y : Stepping) (ended : Notice) :
    ∃ tail, (tellEnded Y ended).effects = Y.effects ++ tail ∧ EndedTail ended tail ∧ (tellEnded Y ended).s.tasks = Y.s.tasks ∧
      (tellEnded Y ended).s.agentWaiters = Y.s.agentWaiters ∧ (tellEnded Y ended).s.childrenWait = Y.s.childrenWait ∧
      (tellEnded Y ended).s.owed = Y.s.owed := by sorry

theorem oweTail_shape (Y : Stepping) (O : Owe) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    let out := tellEnded (rememberRunningAgent (owe Y EffectOweTask O) t step claim) ended
    ∃ ot op tail, out.effects = Y.effects ++ [ot] ++ [op] ++ tail ∧ ot.kind = EffectOweTask ∧ ot.owe = O ∧
      OpenRight Y.s.issue Y.s.owner ot op ∧ EndedTail ended tail ∧
      out.s.agentWaiters = Y.s.agentWaiters ∧ out.s.tasks = Y.s.tasks ∧ out.s.childrenWait = Y.s.childrenWait := by sorry

theorem readyTail_shape (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) :
    let out := readyTail X t step claim mb c reason ended
    ∃ ot op tail, out.effects = X.effects ++ [ot] ++ [op] ++ tail ∧ ot.kind = EffectOweTask ∧
      ot.owe = { (default : Owe) with
        claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
        entry := max (highestEntry X.s.runs step.role) (roleEntry X.s.entries step.role) + 1, movedBack := mb,
        report := c, reason } ∧
      OpenRight X.s.issue X.s.owner ot op ∧ EndedTail ended tail ∧
      out.s.agentWaiters = X.s.agentWaiters ∧ out.s.tasks = X.s.tasks ∧ out.s.childrenWait = X.s.childrenWait := by sorry

theorem enterReady_shape (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (hm : step.phase ≠ Merging) :
    let out := enterReady q t step claim mb c reason ended false default
    ∃ ms ot op tail, out.effects = q.effects ++ ms ++ [ot] ++ [op] ++ tail ∧ (∀ x ∈ ms, MootOf q t step x) ∧
      ot.kind = EffectOweTask ∧
      ot.owe = { (default : Owe) with
        claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
        entry := nextEntry q.s step.role, movedBack := mb, report := c, reason } ∧
      OpenRight q.s.issue q.s.owner ot op ∧ EndedTail ended tail ∧
      out.s.agentWaiters = q.s.agentWaiters.filter (·.task != t.id) ∧ out.s.tasks = q.s.tasks ∧
      out.s.childrenWait = q.s.childrenWait := by sorry

theorem keys_loop : ∀ (l : List OpenChild) (acc : List String),
    Id.run (forIn (m := Id) l acc fun child (r : List String) =>
      if (!r.contains child.key) = true then pure (ForInStep.yield (r ++ [child.key])) else pure (ForInStep.yield r)) =
    acc ++ ((l.map (·.key)).filter (fun k => !acc.contains k)).eraseDups
  := by sorry

theorem map_beforeWait (runs : List Run) (h : ¬ (runs.any fun run => !run.beforeWait) = true) :
    runs = runs.map fun r => { r with beforeWait := true } := by sorry

theorem awaitChildren_shape (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    let out := awaitChildren st ti t mb c ended
    out.s.tasks = putTask st.s.tasks ti { t with state := TaskAwaitingChildren } ∧
    out.s.childrenWait = { owner := t.id, start := (stepAt t t.«at»).1.phase,
                           reason := childrenWaitReason st.s.issue (heldCause ended.phase ended.role mb)
                             st.s.openChildren,
                           since := st.«at», children := (st.s.openChildren.map (·.key)).eraseDups } ∧
    out.s.childrenWaitedAt = st.«at» ∧
    out.s.runs = st.s.runs.map (fun r => { r with beforeWait := true }) ∧
    out.s.agentWaiters = st.s.agentWaiters ∧ out.s.owed = st.s.owed ∧
    ∃ aw n, out.effects = st.effects ++ [aw] ++ [n] ∧ aw.kind = EffectAwaitChildren ∧
      aw.owe = { (default : Owe) with
        claim := claimOf st.s t t.«at», role := (stepAt t t.«at»).1.role, task := t.id, place := t.«at»,
        phase := (stepAt t t.«at»).1.phase, movedBack := mb, report := c } ∧
      n.kind = EffectNotice ∧ n.notice.kind = NoticeAwaitingChildren ∧ n.notice.to = st.s.owner := by sorry

/-- What `enter` does where the agent of the step is busy: the row of the place, the withdrawal of the tasks owed
there, the wait for the agent, and the move's phase-finished notice. -/
def busyBlock (st : Stepping) (t : Task) (step : LineStep) (c : Handoff) (reason : String) (ended : Notice) :
    Stepping :=
  let X := mootOwed (rowsIf st t step) (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role)
    Core.EntrySuperseded
  tellEnded (waitAgent X t step { (default : Owe) with claim := step.claim, movedBack := true, report := c, reason }
    X.«at») ended

theorem busyBlock_shape (st : Stepping) (t : Task) (step : LineStep) (c : Handoff) (reason : String)
    (ended : Notice) :
    let out := busyBlock st t step c reason ended
    ∃ ms aa op tail w cmp,
      out.effects = st.effects ++ ms ++ [aa] ++ [op] ++ tail ∧ (∀ x ∈ ms, MootOf st t step x) ∧
      aa.kind = EffectAwaitAgent ∧
      aa.owe = { (default : Owe) with
        claim := step.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
        movedBack := true, report := c, reason } ∧
      OpenRight st.s.issue st.s.owner aa op ∧ EndedTail ended tail ∧
      out.s.agentWaiters = put (st.s.agentWaiters.filter (·.task != t.id)) w cmp ∧
      (∀ y : AgentWaiter, y.task ≠ t.id → cmp y w ≠ .eq) ∧
      w.start = aa.owe ∧ w.episode = aa.id ∧ w.task = t.id ∧ w.place = t.«at» ∧ w.role = step.role ∧
      w.claim = step.claim ∧ w.generation = st.s.generation ∧ w.since = st.«at» ∧ w.childrenHeld = false ∧
      w.agent = (agentOn step step.claim).planned ∧ w.claimAgent = (agentOn step step.claim).claim ∧
      out.s.tasks = putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with wait := WaitAgent } ∧
      out.s.childrenWait = st.s.childrenWait := by sorry

/-- `waitAgent` mints the withdrawals of the task's held starts, at most one per held start, then the `await_agent`,
whose id is the next one. -/
theorem waitAgent_id (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ ms aa op, (waitAgent q t step start since).effects = q.effects ++ ms ++ [aa] ++ [op] ∧
      aa.id = q.s.lastEffect + Int64.ofNat ms.length + 1 ∧ ms.length ≤ q.s.agentWaiters.length ∧
      (waitAgent q t step start since).s.lastEffect = q.s.lastEffect + Int64.ofNat ms.length + 1 + 1 ∧
      (waitAgent q t step start since).s.owed = q.s.owed := by sorry

/-- The `await_agent` of a busy entry has the id after the entry's withdrawals: at most one per task owed and one per
held start. -/
theorem busyBlock_id (st : Stepping) (t : Task) (step : LineStep) (c : Handoff) (reason : String) (ended : Notice) :
    ∃ ms1 ms2 aa op tail,
      (busyBlock st t step c reason ended).effects = st.effects ++ ms1 ++ ms2 ++ [aa] ++ [op] ++ tail ∧
      EndedTail ended tail ∧ aa.id = st.s.lastEffect + Int64.ofNat ms1.length + Int64.ofNat ms2.length + 1 ∧
      ms1.length ≤ st.s.owed.length ∧ ms2.length ≤ st.s.agentWaiters.length := by sorry

/-! ## Ids minted only through `emit` -/

/-- `y` follows `x` with its effects no fewer and LastEffect raised by as many as were added. -/
def Grows (x y : Stepping) : Prop :=
  x.effects.length ≤ y.effects.length ∧
    y.s.lastEffect = x.s.lastEffect + Int64.ofNat (y.effects.length - x.effects.length)

theorem grows_app {x y : Stepping} {ms : List Effect} (h1 : y.effects = x.effects ++ ms)
    (h2 : y.s.lastEffect = x.s.lastEffect + Int64.ofNat ms.length) : Grows x y := by sorry

theorem grows_same {x y : Stepping} (h1 : y.effects.length = x.effects.length) (h2 : y.s.lastEffect = x.s.lastEffect) :
    Grows x y := by sorry

theorem grows_trans {x y z : Stepping} (h : Grows x y) (h' : Grows y z) : Grows x z := by sorry

theorem grows_emit (x : Stepping) (E : Effect) : Grows x (emit x E).2 := by sorry

theorem grows_tellEnded (Y : Stepping) (ended : Notice) : Grows Y (tellEnded Y ended) := by sorry

theorem grows_owe (Y : Stepping) (kind : EffectKind) (O : Owe) : Grows Y (owe Y kind O) := by sorry

theorem owe_owed (Y : Stepping) (kind : EffectKind) (O : Owe) :
    (owe Y kind O).s.owed.length = Y.s.owed.length + 1 := by sorry

theorem grows_remember (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    Grows q (rememberRunningAgent q t step claim) := by sorry

theorem grows_mootOwed (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) : Grows q (mootOwed q m by_) := by sorry

theorem grows_mootAgentTask (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    Grows q (mootAgentTask q task by_) := by sorry

theorem grows_rowsIf (X : Stepping) (t : Task) (step : LineStep) : Grows X (rowsIf X t step) := by sorry

theorem grows_oweTail (Y : Stepping) (O : Owe) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    Grows Y (tellEnded (rememberRunningAgent (owe Y EffectOweTask O) t step claim) ended) := by sorry

theorem oweTail_owed (Y : Stepping) (O : Owe) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    (tellEnded (rememberRunningAgent (owe Y EffectOweTask O) t step claim) ended).s.owed.length =
      Y.s.owed.length + 1 := by sorry

theorem grows_readyTail (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) : Grows X (readyTail X t step claim mb c reason ended) := by sorry

theorem readyTail_owed (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) :
    (readyTail X t step claim mb c reason ended).s.owed.length = X.s.owed.length + 1 := by sorry

theorem grows_waitAgent (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    Grows q (waitAgent q t step start since) := by sorry

theorem grows_busyBlock (st : Stepping) (t : Task) (step : LineStep) (c : Handoff) (reason : String)
    (ended : Notice) : Grows st (busyBlock st t step c reason ended) := by sorry

theorem grows_enterReady (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (hm : step.phase ≠ Merging) :
    Grows q (enterReady q t step claim mb c reason ended false default) := by sorry

theorem length_put {α : Type} [Inhabited α] (l : List α) (v : α) (cmp : α → α → Ordering) :
    (put l v cmp).length ≤ l.length + 1 := by sorry

/-- A busy entry's counts: ids minted only through `emit`, at most one withdrawal per task owed and per held start,
then its start, its open and the move's phase-finished notice; no more tasks owed, and at most one held start more. -/
theorem busyBlock_counts (st : Stepping) (t : Task) (step : LineStep) (c : Handoff) (reason : String)
    (ended : Notice) :
    let out := busyBlock st t step c reason ended
    Grows st out ∧ out.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length + 3 ∧
      out.s.owed.length ≤ st.s.owed.length ∧ out.s.agentWaiters.length ≤ st.s.agentWaiters.length + 1 := by sorry

/-- A ready entry's counts: ids minted only through `emit`, at most one withdrawal per held start and per task owed,
then the owed task, its open and the move's phase-finished notice; one task owed more at most, no held start more. -/
theorem enterReady_counts (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (hm : step.phase ≠ Merging) :
    let out := enterReady q t step claim mb c reason ended false default
    Grows q out ∧ out.effects.length ≤ q.effects.length + q.s.owed.length + q.s.agentWaiters.length + 3 ∧
      out.s.owed.length ≤ q.s.owed.length + 1 ∧ out.s.agentWaiters.length ≤ q.s.agentWaiters.length := by sorry

theorem holdsStart_working (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    holdsStart st t mb c ended = if childrenHold st t ended.phase = true
      then (true, awaitChildren st (taskIndex st.s.tasks t.id).1 t mb c ended) else (false, st) := by sorry

theorem enter_cases (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hget : st.s.tasks.getD k default = t)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    enter st t true c reason ended =
      if childrenHold (forgetRunningAgent st t.id) t ended.phase = true then
        rememberHeldRetroAgent (awaitChildren (forgetRunningAgent st t.id) k t true c ended) t.id
      else if agentBusy (forgetRunningAgent st t.id).s t (stepAt t t.«at»).1 (stepAt t t.«at»).1.claim = true then
        busyBlock (forgetRunningAgent st t.id) t (stepAt t t.«at»).1 c reason ended
      else enterReady (forgetRunningAgent st t.id) t (stepAt t t.«at»).1 (stepAt t t.«at»).1.claim true c reason
        ended false default := by sorry

theorem busy_forget (st : Stepping) (t : Task) : Busy (forgetRunningAgent st t.id).s t ↔ Busy st.s t := by sorry

theorem childrenHold_forget (st : Stepping) (t : Task) («from» : Phase) :
    childrenHold (forgetRunningAgent st t.id) t «from» = childrenHold st t «from» := by sorry

theorem childrenReason_eq (issue : String) («from» : Phase) (role : String) (mb : Bool) («open» : List OpenChild) :
    childrenWaitReason issue (heldCause «from» role mb) «open» = childrenReason issue «from» role mb «open» := by sorry

end EnterExact

open EnterExact

/-! ## Entering a task, by its cause -/

/-- Entering `t`, written at its index `k`, moved back, at a step place that is neither its acceptance, its retro nor
its merge (doc.go 602-654), by the cause that answers first:

* the open children hold its start (`ChildrenHold`, doc.go 647-649): `t` is awaiting_children, with every other field
  of it kept; ChildrenWait is `t`'s, the place's phase, the reason (`childrenReason`, doc.go 650-652), the step's time
  and the children's keys, each once; ChildrenWaitedAt is that time and every run is BeforeWait (doc.go 652-653); the
  step emits exactly `await_children`, naming the start without an entry (doc.go 289-290), and the awaiting-children
  notice to the Owner in place of the move's phase-finished notice (doc.go 653-654); no agent wait and nothing owed;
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
                             reason := childrenReason st.s.issue ended.phase ended.role true st.s.openChildren,
                             since := st.«at», children := (st.s.openChildren.map (·.key)).eraseDups } ∧
      out.s.childrenWaitedAt = st.«at» ∧ out.s.runs = st.s.runs.map (fun r => { r with beforeWait := true }) ∧
      out.s.agentWaiters = st.s.agentWaiters ∧ out.s.owed = st.s.owed ∧
      ∃ aw n, out.effects = st.effects ++ [aw, n] ∧ aw.kind = EffectAwaitChildren ∧
        aw.owe = { (default : Owe) with
          claim := step.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
          movedBack := true, report := c } ∧
        n.kind = EffectNotice ∧ n.notice.kind = NoticeAwaitingChildren ∧ n.notice.to = st.s.owner) ∧
    (¬ ChildrenHold st.s t ended.phase → Busy st.s t →
      out.s.tasks.getD k default = { t with wait := WaitAgent } ∧
      ∃ ms aa op tail w, out.effects = st.effects ++ ms ++ [aa, op] ++ tail ∧ (∀ x ∈ ms, MootOf st t step x) ∧
        aa.kind = EffectAwaitAgent ∧
        aa.owe = { (default : Owe) with
          claim := step.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
          movedBack := true, report := c, reason } ∧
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
          entry := nextEntry st.s step.role, movedBack := true, report := c, reason } ∧
        OpenRight st.s.issue st.s.owner ot op ∧ EndedTail ended tail ∧
        out.s.agentWaiters = st.s.agentWaiters.filter (·.task != t.id) ∧
        out.s.childrenWait = st.s.childrenWait) := by sorry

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

theorem mootCtl_kind : (mootCtlMoot "b").kind = EffectMoot := by sorry

theorem mootCtl_refused : ¬ MootOf (mootCtlState "b") mootCtlTask mootCtlStep (mootCtlMoot "b") := by sorry

theorem mootCtl_own : MootOf (mootCtlState "a") mootCtlTask mootCtlStep (mootCtlMoot "a") := by sorry

namespace EnterExact

/-! ## What a return of an input adds to its entry -/

theorem countP_put (p : AgentWaiter → Bool) (l : List AgentWaiter) (v : AgentWaiter)
    (cmp : AgentWaiter → AgentWaiter → Ordering) (hne : ∀ y ∈ l, cmp y v = .eq → p y = false) :
    (put l v cmp).countP p = l.countP p + (if p v = true then 1 else 0) := by sorry

theorem eq_of_countP_one {p : AgentWaiter → Bool} {l : List AgentWaiter} (h : l.countP p = 1) {a b : AgentWaiter}
    (ha : a ∈ l) (hpa : p a = true) (hb : b ∈ l) (hpb : p b = true) : a = b := by sorry

theorem mem_set_cases {l : List AgentWaiter} {j : Nat} {v x : AgentWaiter} (h : x ∈ l.set j v) :
    x = v ∨ ∃ m, ∃ hm : m < l.length, m ≠ j ∧ l[m] = x := by sorry

theorem mem_set_or {l : List AgentWaiter} {j : Nat} {v y : AgentWaiter} (hy : y ∈ l) :
    y ∈ l.set j v ∨ ∃ hj : j < l.length, l[j] = y := by sorry

/-- Marking the start of a wait failed keeps every count of waits by task. -/
theorem countP_mark (l : List AgentWaiter) (j : Nat) (hj : j < l.length) (F : FailedInput) (T : String) :
    (l.set j { l[j] with start.failed := F }).countP (·.task == T) = l.countP (·.task == T) := by sorry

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
  := by sorry

/-- `setAgentWaitFailure` changes nothing where no wait has the episode, else marks the start of one wait that has
it, at its index. -/
theorem setAgentWaitFailure_cases (q : Stepping) (ep : Core.EffectID) (f : FailedInput) :
    ((∀ y ∈ q.s.agentWaiters, y.episode ≠ ep) ∧ setAgentWaitFailure q ep f = q) ∨
    ∃ j, ∃ hj : j < q.s.agentWaiters.length, q.s.agentWaiters[j].episode = ep ∧
      setAgentWaitFailure q ep f =
        { q with s.agentWaiters := q.s.agentWaiters.set j { q.s.agentWaiters[j] with start.failed := f } } := by sorry

theorem set_exists_iff {l : List Task} {k : Nat} {Y : Task} {id : String} (hX : (l.getD k default).id = id)
    (hY : Y.id = id) (Q : Task → Prop) (hQ : ∀ u, Q u → u.id ≠ id) :
    (∃ u ∈ l.set k Y, Q u) ↔ (∃ u ∈ l, Q u) := by sorry

theorem find?_set_ne (p : Task → Bool) : ∀ (l : List Task) (k : Nat) (Y : Task), p (l.getD k default) = false →
    p Y = false → (l.set k Y).find? p = l.find? p
  := by sorry

/-- Writing a task back at its own index changes no answer of `Busy` about it. -/
theorem busy_put (s : State) (k : Nat) (Y : Task) (hX : (s.tasks.getD k default).id = Y.id) :
    Busy { s with tasks := putTask s.tasks k Y } Y ↔ Busy s Y := by sorry

theorem forIn_yield_foldl {α β : Type} (l : List α) (init : β) (g : β → α → β) :
    (forIn (m := Id) l init fun a b => pure (ForInStep.yield (g b a))) = l.foldl g init := by sorry

/-- The last start of `id` that `oweFailedFrom` marks, after an entry's withdrawals: its `owe_task` or
`await_agent`, followed by its open. -/
theorem oweFailedFrom_last (pre ms : List Effect) (s0 op : Effect) (id : String) (why : FailedInput)
    (hs0 : (s0.kind == EffectOweTask || s0.kind == EffectAwaitAgent) = true) (ht : s0.owe.task = id)
    (hop : op.kind = EffectOpen) :
    oweFailedFrom (pre ++ ms ++ [s0, op]) pre.length id why = pre ++ ms ++ [{ s0 with owe.failed := why }, op] := by sorry

theorem endedTail_default {tail : List Effect} (h : EndedTail default tail) : tail = [] := by sorry

/-- No children hold an entry whose move names no phase it left. -/
theorem not_childrenHold_default (s : State) (t : Task) : ¬ ChildrenHold s t (default : Notice).phase := by sorry

/-- Where the agent of the step is busy, the entry leaves exactly one wait of the entered task, and as many waits of
each other task as before. -/
theorem enter_busy_counts (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) (hc : ¬ ChildrenHold st.s t ended.phase) (hb : Busy st.s t) :
    let out := enter st t true c reason ended
    out.s.agentWaiters.countP (·.task == t.id) = 1 ∧
    ∀ T, T ≠ t.id → out.s.agentWaiters.countP (·.task == T) = st.s.agentWaiters.countP (·.task == T) := by sorry

theorem endedTail_length {ended : Notice} {t1 t2 : List Effect} (h1 : EndedTail ended t1) (h2 : EndedTail ended t2) :
    t1.length = t2.length := by sorry

/-- Where the agent of the step is busy, the `await_agent` of the entry has the id after its withdrawals, which are at
most one per task owed and one per held start. -/
theorem enter_busy_await_id (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) (hc : ¬ ChildrenHold st.s t ended.phase) (hb : Busy st.s t) :
    ∀ ms aa op tail, (enter st t true c reason ended).effects = st.effects ++ ms ++ [aa, op] ++ tail →
      EndedTail ended tail →
      aa.id = st.s.lastEffect + Int64.ofNat ms.length + 1 ∧ ms.length ≤ st.s.owed.length + st.s.agentWaiters.length := by sorry

/-- An entry no children hold: ids minted only through `emit`, at most one withdrawal per task owed and per held
start, then its start, its open and the move's phase-finished notice; one task owed more at most, and one held start
more at most. -/
theorem enter_counts (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) (hc : ¬ ChildrenHold st.s t ended.phase) :
    let out := enter st t true c reason ended
    Grows st out ∧ out.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length + 3 ∧
      out.s.owed.length ≤ st.s.owed.length + 1 ∧ out.s.agentWaiters.length ≤ st.s.agentWaiters.length + 1 := by sorry

theorem oweFailedFrom_length (effects : List Effect) («from» : Nat) (id : String) (why : FailedInput) :
    (oweFailedFrom effects «from» id why).length = effects.length := by sorry

/-- One input's tail mints ids only through `emit`: at most the entry's; one task owed more at most, and one held
start more at most. -/
theorem inputTail_counts (st : Stepping) (id : String) (Y : Task) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id) (hY : Y.id = id)
    (ha : (stepAt Y Y.«at»).1.phase ≠ Accepting) (hr : (stepAt Y Y.«at»).1.phase ≠ Retro)
    (hm : (stepAt Y Y.«at»).1.phase ≠ Merging) :
    let out := inputTail st id Y why carried
    Grows st out ∧
      out.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length + 3 ∧
      out.s.owed.length ≤ st.s.owed.length + 1 ∧ out.s.agentWaiters.length ≤ st.s.agentWaiters.length + 1 := by sorry

/-- One input's tail (`inputTail`): the input `Y` written at its index and entered moved back with no
phase-finished notice, its start marked with `why`. Under `IdsBelow` and the Int64 bound, the start's id is no held
start's Episode, so the mark lands on the input's own wait. -/
theorem inputTail_exact (st : Stepping) (id : String) (Y : Task) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id) (hY : Y.id = id)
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
          movedBack := true, report := carried, failed := why } ∧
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
          entry := nextEntry st.s step.role, movedBack := true, report := carried, failed := why } ∧
        OpenRight st.s.issue st.s.owner ot op ∧ out.s.agentWaiters = st.s.agentWaiters.filter (·.task != id)) := by sorry

end EnterExact

/-! ## The place a return leaves -/

/-- The withdrawals made when `T` leaves its old place for a different one. -/
def LeftAs (st : Stepping) (T : Task) (d : Int64) (M : List Effect) : Prop :=
  (d = T.«at» → M = []) ∧
    ∀ x ∈ M, ∃ o ∈ st.s.owed, o.task = T.id ∧ o.place = T.«at» ∧
      x = { (default : Effect) with
        id := x.id, kind := EffectMoot,
        moot := { kind := ObligationStep, subject := subjectOf st.s.issue o.task o.place o.role o.entry,
                  episode := o.effect, by_ := Core.NoLongerWanted } }

/-- `mootOwed` keeps only tasks its input owed. -/
theorem mootOwed_owed_sub (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    ∀ o ∈ (mootOwed q m by_).s.owed, o ∈ q.s.owed := by sorry

/-- The stepping left after the withdrawals `M`. -/
abbrev leftShape (st : Stepping) (ow : List Owed) (M : List Effect) : Stepping :=
  { st with s.owed := ow, s.lastEffect := st.s.lastEffect + Int64.ofNat M.length, effects := st.effects ++ M }

/-- A leave changes only obligations, the effect counter, and its appended withdrawals. -/
theorem leftFrom_shape (st : Stepping) (T : Task) (P : Int64) :
    ∃ ow M, leftFrom st T P = leftShape st ow M ∧
      (∀ o ∈ ow, o ∈ st.s.owed) ∧ ow.length + M.length ≤ st.s.owed.length ∧ LeftAs st T P M := by sorry

theorem mootOf_owed_sub {X Y : Stepping} {t : Task} {step : LineStep} {x : Effect} {ow : List Owed}
    {L : Core.EffectID} (hS : Y.s = { X.s with owed := ow, lastEffect := L }) (hsub : ∀ o ∈ ow, o ∈ X.s.owed)
    (h : MootOf Y t step x) : MootOf X t step x := by sorry

theorem leftFrom_ids {st : Stepping} {ow : List Owed} {M : List Effect} (hlen : ow.length + M.length ≤ st.s.owed.length)
    (hI : IdsBelow st)
    (hB : 0 ≤ st.s.lastEffect.toInt ∧
      st.s.lastEffect.toInt + st.s.owed.length + st.s.agentWaiters.length < 2 ^ 63 - 1) :
    IdsBelow (leftShape st ow M) ∧
      0 ≤ (st.s.lastEffect + Int64.ofNat M.length).toInt ∧
      (st.s.lastEffect + Int64.ofNat M.length).toInt + ow.length + st.s.agentWaiters.length < 2 ^ 63 - 1 := by sorry

/-! ## A return of an input, exactly -/

/-- One input's return first withdraws starts owed at the place it leaves when the destination differs,
then puts the input `X` at index `k` at `place`, running with its Pass raised (`R`), and enters it.
No children hold that entry, since the move names no phase it left. The input keeps its id, line, OwnersRetro, RetroHeldTold, Needs,
PassedHead, JoinedHead, JoinedInputs, JoinAttempt, JoinBlocked, JoinUnqueued, PullState, PullHead, PullMergeForward
and AgentHeldByChildren, and only its Wait follows the cause: "agent" where its agent is busy, "" otherwise. Its one
start carries the spec of the rule and why it failed (`why`), followed by its open, and nothing follows; every other
task is unchanged, and no task but the input gains a start.

Where the agent is busy, the `await_agent` has the id after the return's withdrawals, and AgentWaiters holds exactly
one wait of the input: of that episode, at its place, role and claim, of `st`'s generation and time, its Start that
start's owe up to why it failed. The copy marks why on the first wait of that episode (`setAgentWaitFailure`); under
`IdsBelow st` and, beside it, the Int64 bound of the ids one return mints, the episode is no held start's in `st`, so
that wait is the input's own: its Start is that start's owe, and every wait of another task stays as it was. Without
them, a wait of another task stays, or stays with its Start marked failed by `why`. As many waits of each other task
stay. Otherwise AgentWaiters loses the input's waits and gains none. -/
theorem returnInput_exact (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id)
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
          report := carried, failed := why } ∧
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
          entry := nextEntry st.s step.role, movedBack := true, report := carried, failed := why } ∧
        goodStart (specOf st.s R carried "") ot = true ∧ OpenRight st.s.issue st.s.owner ot op ∧
        out.s.agentWaiters = st.s.agentWaiters.filter (·.task != id)) := by sorry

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

theorem idsCtl_breaks : ¬ IdsBelow idsCtlState := by sorry

theorem idsCtl_busy : agentBusy idsCtlState.s idsCtlTask idsCtlStep "c" = true := by sorry

/-- info: [("a", 1, "t"), ("t", 1, "")] -/
#guard_msgs in
#eval (returnInput idsCtlState "t" 1 idsCtlWhy default).s.agentWaiters.map
  fun w => (w.task, w.episode, w.start.failed.input)

/-- One input's return mints ids only through `emit`: at most one withdrawal per task owed and per held start, its
start and its open; one task owed more at most, and one held start more at most. -/
theorem returnInput_counts (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id)
    (ha : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Accepting)
    (hr : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Merging) :
    let out := returnInput st id place why carried
    Grows st out ∧
      out.effects.length ≤ st.effects.length + st.s.owed.length + st.s.agentWaiters.length + 5 +
        (st.s.tasks.getD k default).line.length ∧
      out.s.owed.length ≤ st.s.owed.length + 1 ∧ out.s.agentWaiters.length ≤ st.s.agentWaiters.length + 1 := by sorry

/-- The Int64 bound of the ids the returns of `n` inputs mint from `st`: LastEffect at or above 0, and room below the
largest Int64 for `n + 1` times a bound on the ids one return mints (a withdrawal per task owed and per held start,
its start and its open, below `returnInput_counts`' bound), each return owing one task and holding one start more at
most. -/
def ReturnsBound (st : Stepping) (n : Nat) : Prop :=
  0 ≤ st.s.lastEffect.toInt ∧
    st.s.lastEffect.toInt + (((n + 1) * (st.s.owed.length + st.s.agentWaiters.length + 2 * n + 5 +
      (st.s.tasks.map (·.line.length)).sum) : Nat) : Int) < 2 ^ 63 - 1

theorem le_sum_map {α : Type} (f : α → Nat) : ∀ {l : List α} {x : α}, x ∈ l → f x ≤ (l.map f).sum
  := by sorry

theorem toInt_next (L : Int64) (n : Nat) (h0 : 0 ≤ L.toInt) (h1 : L.toInt + n < 2 ^ 63 - 1) :
    (L + Int64.ofNat n + 1).toInt = L.toInt + n + 1 := by sorry

/-- `returnInputs`' loop, one input at a time. -/
def returnStep (base : FailedInput) (carried : Handoff) (b : Stepping) (id : String) : Stepping :=
  if ((!revocable (b.s.tasks.getD (taskIndex b.s.tasks id).1 default)) ||
      lastImplementation (b.s.tasks.getD (taskIndex b.s.tasks id).1 default) == 0) = true then b
  else returnInput b id (lastImplementation (b.s.tasks.getD (taskIndex b.s.tasks id).1 default))
    { base with input := id, head := (b.s.tasks.getD (taskIndex b.s.tasks id).1 default).passedHead } carried

theorem returnInputs_foldl (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff) :
    returnInputs st ids base carried = ids.foldl (returnStep base carried) st := by sorry

theorem takeWhile_stop {p : String → Bool} : ∀ {l : List String} (r : List String), (∃ y ∈ l, p y = false) →
    (l ++ r).takeWhile p = l.takeWhile p
  := by sorry

theorem takeWhile_all {p : String → Bool} : ∀ {l : List String} (r : List String), (∀ y ∈ l, p y = true) →
    (l ++ r).takeWhile p = l ++ r.takeWhile p
  := by sorry

/-- The input `X` a return sends back from its place: `R` of `returnInput_exact`. -/
def liftR (X : Task) : Task :=
  { X with «at» := lastImplementation X, state := TaskRunning, wait := "", pass := X.pass + 1 }

/-- The returned input `X`, waiting for `w`. -/
def liftTask (X : Task) (w : String) : Task :=
  { X with «at» := lastImplementation X, state := TaskRunning, wait := w, pass := X.pass + 1 }

/-- What the returns of the inputs `done` leave of the task at index `j` of `st`. -/
def Lifted (st : Stepping) (base : FailedInput) (carried : Handoff) (done : List String) (x : Stepping) (j : Nat) :
    Prop :=
  (¬ Goes done (st.s.tasks.getD j default) → x.s.tasks.getD j default = st.s.tasks.getD j default ∧
    starts (st.s.tasks.getD j default).id x = starts (st.s.tasks.getD j default).id st) ∧
  (Goes done (st.s.tasks.getD j default) →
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
                                 head := (st.s.tasks.getD j default).passedHead })

theorem liftTask_id (X : Task) (w : String) : (liftTask X w).id = X.id := by sorry

/-- What the returns of the inputs `done` leave of the start and wait of the input at index `j` of `st`, by the
cause its own return found; where `H` holds, the wait's Start is exactly that start's owe. -/
def LiftedWait (H : Prop) (st : Stepping) (base : FailedInput) (carried : Handoff) (done : List String)
    (x : Stepping) (j : Nat) : Prop :=
  Goes done (st.s.tasks.getD j default) →
    let X := st.s.tasks.getD j default
    let b := (done.takeWhile (· != X.id)).foldl (returnStep base carried) st
    let stp := (stepAt X (lastImplementation X)).1
    (Busy b.s (liftR X) → ∃ e o pre post, x.effects = pre ++ [e, o] ++ post ∧ e.kind = EffectAwaitAgent ∧
        e.owe.task = X.id ∧ OpenRight b.s.issue b.s.owner e o ∧
        (∃ w ∈ x.s.agentWaiters, w.task = X.id ∧ w.episode = e.id ∧ w.place = lastImplementation X ∧
          w.role = stp.role ∧ w.claim = stp.claim ∧ w.generation = b.s.generation ∧ w.since = b.«at» ∧
          w.childrenHeld = false ∧ w.agent = (agentOn stp stp.claim).planned ∧
          w.claimAgent = (agentOn stp stp.claim).claim ∧ { w.start with failed := e.owe.failed } = e.owe ∧
          (H → w.start = e.owe)) ∧
        x.s.agentWaiters.countP (·.task == X.id) = 1) ∧
    (¬ Busy b.s (liftR X) → ∃ e o pre post, x.effects = pre ++ [e, o] ++ post ∧
        e.kind = EffectOweTask ∧ e.owe.task = X.id ∧ OpenRight b.s.issue b.s.owner e o ∧
        x.s.agentWaiters.countP (·.task == X.id) = 0)

theorem countP_filter_ne (l : List AgentWaiter) (a T : String) (h : T ≠ a) :
    (l.filter (·.task != a)).countP (·.task == T) = l.countP (·.task == T) := by sorry

theorem countP_filter_self (l : List AgentWaiter) (a : String) :
    (l.filter (·.task != a)).countP (·.task == a) = 0 := by sorry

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
    LiftedWait H st base carried (done ++ [a]) x' j := by sorry

theorem returnInputs_lifted (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff)
    (hc : Contract st.s) (hids : ids.Nodup) (hin : ∀ id ∈ ids, id ∈ st.s.tasks.map (·.id)) :
    let out := ids.foldl (returnStep base carried) st
    out.s.tasks.length = st.s.tasks.length ∧ (∀ j < st.s.tasks.length, Lifted st base carried ids out j) ∧
      (∀ i, i ∉ st.s.tasks.map (·.id) → starts i out = starts i st) ∧
      (∀ j < st.s.tasks.length,
        LiftedWait (IdsBelow st ∧ ReturnsBound st ids.length) st base carried ids out j) := by sorry

end EnterExact

/-- `returnInputs` (doc.go 589-595), for distinct ids of tasks of the state under the rows' contract (`Contract`):
each input the list names that passed (`Goes`) is returned as `returnInput_exact` says, from the stepping its own
return starts from (`b`: the returns of the inputs the list names before it): every field kept but Place (its last
implementing place), State (running), Wait and Pass (raised); its Wait "agent" where its agent is busy in `b`, ""
otherwise; exactly one start added for it, carrying the spec of the rule in `b` and why it failed. That start is, by
the cause: where the agent is busy in `b`, an `await_agent` followed by its open, and AgentWaiters holds exactly one
wait of the input, of that start's episode, its Start that start's owe up to why it failed; under `IdsBelow st` and,
beside it, the Int64 bound of the ids these returns mint (each return's start then has an id no held start has, so no
later return marks this wait), its Start is exactly that start's owe. Otherwise an `owe_task` followed by its open,
and AgentWaiters holds no wait of the input. Every other task is unchanged and gains no start, and an id of no task
gains none. -/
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
      (Goes ids X →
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
                  2 * ids.length + 5 + (st.s.tasks.map (·.line.length)).sum) : Nat) : Int) < 2 ^ 63 - 1 →
              w.start = e.owe) ∧
            ∀ y ∈ out.s.agentWaiters, y.task = X.id → y = w) ∧
        (¬ Busy b.s R → ∃ e o pre post, out.effects = pre ++ [e, o] ++ post ∧ e.kind = EffectOweTask ∧
          e.owe.task = X.id ∧ OpenRight b.s.issue b.s.owner e o ∧ ∀ y ∈ out.s.agentWaiters, y.task ≠ X.id)) := by sorry

end Workflow.Rows

end ProgressLine
